package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/wonderivan/logger"
	"golang.org/x/crypto/ssh"
)

// HostTerminal 全局 WebSocket SSH 终端服务（对标 JumpServer KoKo）
var HostTerminal = &HostTerminalService{}

type HostTerminalService struct {
	activeCount int64
}

// ActiveSessions 返回当前活跃的 Web SSH 终端连接数
func (t *HostTerminalService) ActiveSessions() int {
	return int(atomic.LoadInt64(&t.activeCount))
}

// HostTerminalMessage Web SSH 终端上下行 JSON 帧结构
type HostTerminalMessage struct {
	Operation string `json:"operation"` // stdin | resize | ping | pong | confirm_cmd | cancel_cmd | stdout | meta | cmd_blocked | error
	Data      string `json:"data,omitempty"`
	Rows      uint16 `json:"rows,omitempty"`
	Cols      uint16 `json:"cols,omitempty"`
	Command   string `json:"command,omitempty"`
	Reason    string `json:"reason,omitempty"`
	HostID    string `json:"host_id,omitempty"`
	HostName  string `json:"host_name,omitempty"`
	HostIP    string `json:"host_ip,omitempty"`
	SSHUser   string `json:"ssh_user,omitempty"`
	OSName    string `json:"os_name,omitempty"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
}

// WsHandler 处理 /ws/ssh WebSocket 升级与交互式 PTY 会话（兼容未显式传入操作者上下文的调用方）
func (t *HostTerminalService) WsHandler(w http.ResponseWriter, r *http.Request) {
	t.WsHandlerWithActor(w, r, "", "")
}

// WsHandlerWithActor 处理 /ws/ssh WebSocket 升级并将真实操作者标识写入命令级主机审计
func (t *HostTerminalService) WsHandlerWithActor(w http.ResponseWriter, r *http.Request, userID, actor string) {
	auditUserID, auditActor := normalizeHostAuditActor(userID, actor)
	if err := r.ParseForm(); err != nil {
		return
	}
	hostKey := strings.TrimSpace(r.Form.Get("host_id"))
	if hostKey == "" {
		hostKey = strings.TrimSpace(r.Form.Get("ip"))
	}
	cols := 120
	rows := 36
	if c, err := strconv.Atoi(r.Form.Get("cols")); err == nil && c > 10 && c <= 500 {
		cols = c
	}
	if rw, err := strconv.Atoi(r.Form.Get("rows")); err == nil && rw > 5 && rw <= 300 {
		rows = rw
	}

	wsConn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error("升级 SSH WebSocket 失败: %v", err)
		return
	}
	defer wsConn.Close()

	var writeMu sync.Mutex
	sendJSON := func(msg HostTerminalMessage) error {
		payload, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = wsConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return wsConn.WriteMessage(websocket.TextMessage, payload)
	}
	sendStdout := func(text string) {
		_ = sendJSON(HostTerminalMessage{Operation: "stdout", Data: text})
	}

	if hostKey == "" {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "缺少 host_id 参数"})
		sendStdout("\r\n\x1b[31m● 错误：缺少主机标识参数 (host_id)\x1b[0m\r\n")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	sshClient, resolved, latencyMs, err := HostSSH.DialHost(dialCtx, hostKey)
	dialCancel()
	if err != nil {
		errMsg := fmt.Sprintf("SSH 拨号连接失败: %v", err)
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: errMsg})
		sendStdout(fmt.Sprintf("\r\n\x1b[31m● %s\x1b[0m\r\n", errMsg))
		return
	}
	defer sshClient.Close()

	sess, err := sshClient.NewSession()
	if err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "创建 SSH Session 失败: " + err.Error()})
		return
	}
	defer sess.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "请求 PTY 失败: " + err.Error()})
		return
	}

	stdinPipe, err := sess.StdinPipe()
	if err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "获取 StdinPipe 失败: " + err.Error()})
		return
	}
	stdoutPipe, err := sess.StdoutPipe()
	if err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "获取 StdoutPipe 失败: " + err.Error()})
		return
	}
	stderrPipe, err := sess.StderrPipe()
	if err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "获取 StderrPipe 失败: " + err.Error()})
		return
	}

	if err := sess.Shell(); err != nil {
		_ = sendJSON(HostTerminalMessage{Operation: "error", Data: "启动远端 Shell 失败: " + err.Error()})
		return
	}

	atomic.AddInt64(&t.activeCount, 1)
	defer atomic.AddInt64(&t.activeCount, -1)

	sessionID := "ssh-" + uuid.NewString()[:8]
	clientIP := r.RemoteAddr
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		clientIP = strings.TrimSpace(strings.Split(xff, ",")[0])
	}

	// 终端握手没有采集系统水位，不能刷新资产探测时间。
	if HostAudit != nil {
		HostAudit.Append(HostAuditEntry{
			UserID:    auditUserID,
			Actor:     auditActor,
			SessionID: sessionID,
			ClientIP:  clientIP,
			HostID:    resolved.Host.ID,
			HostName:  resolved.Host.Name,
			HostIP:    resolved.Host.IP,
			SSHUser:   resolved.Username,
			Action:    "ssh_connect",
			Command:   fmt.Sprintf("ssh %s@%s -p %d", resolved.Username, resolved.Host.IP, resolved.Host.Port),
			RiskLevel: "normal",
		})
	}

	_ = sendJSON(HostTerminalMessage{
		Operation: "meta",
		HostID:    resolved.Host.ID,
		HostName:  resolved.Host.Name,
		HostIP:    resolved.Host.IP,
		SSHUser:   resolved.Username,
		OSName:    resolved.Host.SystemInfo.OSName,
		LatencyMs: latencyMs,
	})

	banner := fmt.Sprintf(
		"\x1b[38;2;217;119;87m● KubeZhiwei Web SSH 工作台\x1b[0m — 已连接 \x1b[1m%s\x1b[0m (\x1b[36m%s@%s:%d\x1b[0m · 握手延迟 %dms · 命令级审计与高危防护已开启)\r\n",
		resolved.Host.Name, resolved.Username, resolved.Host.IP, resolved.Host.Port, latencyMs,
	)
	sendStdout(banner)

	doneChan := make(chan struct{})
	var closeOnce sync.Once
	markDone := func() {
		closeOnce.Do(func() {
			close(doneChan)
		})
	}

	altTracker := &altScreenTracker{}

	// 转发远端 stdout / stderr 到 WebSocket
	pipeReader := func(rd io.Reader, trackAlt bool) {
		buf := make([]byte, 8192)
		for {
			n, rerr := rd.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				if trackAlt {
					altTracker.FeedStdout(chunk)
				}
				if werr := sendJSON(HostTerminalMessage{
					Operation: "stdout",
					Data:      chunk,
				}); werr != nil {
					markDone()
					return
				}
			}
			if rerr != nil {
				markDone()
				return
			}
		}
	}
	go pipeReader(stdoutPipe, true)
	go pipeReader(stderrPipe, false)
	go func() {
		_ = sess.Wait()
		markDone()
	}()

	// 命令行输入追踪缓冲（用于提取回车提交的命令并做高危拦截与审计；在 vi/vim 等全屏编辑态下自动旁路并整块原子写入）
	inputProc := newHostInputProcessor(altTracker, func(cmdStr, risk, reason string, shouldBlock bool) {
		if shouldBlock {
			sendStdout(fmt.Sprintf("\r\n\x1b[41;97m [高危命令已拦截] \x1b[0m \x1b[31m%s\x1b[0m\r\n", reason))
			_ = sendJSON(HostTerminalMessage{
				Operation: "cmd_blocked",
				Command:   cmdStr,
				Reason:    reason,
			})
			if HostAudit != nil {
				HostAudit.Append(HostAuditEntry{
					UserID:    auditUserID,
					Actor:     auditActor,
					SessionID: sessionID,
					ClientIP:  clientIP,
					HostID:    resolved.Host.ID,
					HostName:  resolved.Host.Name,
					HostIP:    resolved.Host.IP,
					SSHUser:   resolved.Username,
					Action:    "ssh_cmd",
					Command:   cmdStr,
					RiskLevel: "high_risk_blocked",
				})
			}
			return
		}
		if HostAudit != nil {
			HostAudit.Append(HostAuditEntry{
				UserID:    auditUserID,
				Actor:     auditActor,
				SessionID: sessionID,
				ClientIP:  clientIP,
				HostID:    resolved.Host.ID,
				HostName:  resolved.Host.Name,
				HostIP:    resolved.Host.IP,
				SSHUser:   resolved.Username,
				Action:    "ssh_cmd",
				Command:   cmdStr,
				RiskLevel: risk,
			})
		}
	})

	// 读取客户端 WebSocket 消息
	go func() {
		defer markDone()
		for {
			_, rawMsg, rerr := wsConn.ReadMessage()
			if rerr != nil {
				return
			}
			var msg HostTerminalMessage
			if err := json.Unmarshal(rawMsg, &msg); err != nil {
				continue
			}
			switch msg.Operation {
			case "stdin":
				if out := inputProc.ProcessChunk(msg.Data); len(out) > 0 {
					_, _ = stdinPipe.Write(out)
				}
			case "confirm_cmd":
				// 用户在前端二次确认放行被拦截的高危命令
				cmd := strings.TrimSpace(msg.Command)
				if cmd == "" {
					cmd = strings.TrimSpace(msg.Data)
				}
				if cmd == "" {
					cmd = inputProc.TakeLastBlockedCmd()
				} else {
					_ = inputProc.TakeLastBlockedCmd()
				}
				if cmd != "" {
					inputProc.ResetBuffer()
					if HostAudit != nil {
						HostAudit.Append(HostAuditEntry{
							UserID:    auditUserID,
							Actor:     auditActor,
							SessionID: sessionID,
							ClientIP:  clientIP,
							HostID:    resolved.Host.ID,
							HostName:  resolved.Host.Name,
							HostIP:    resolved.Host.IP,
							SSHUser:   resolved.Username,
							Action:    "ssh_cmd",
							Command:   cmd,
							RiskLevel: "high_risk_confirmed",
						})
					}
					sendStdout(fmt.Sprintf("\r\n\x1b[43;30m [高危命令已二次确认放行] \x1b[0m %s\r\n", cmd))
					_, _ = stdinPipe.Write([]byte(cmd + "\r"))
				}
			case "cancel_cmd":
				_ = inputProc.TakeLastBlockedCmd()
				inputProc.ResetBuffer()
				_, _ = stdinPipe.Write([]byte{0x03})
			case "resize":
				if msg.Rows > 0 && msg.Cols > 0 {
					_ = sess.WindowChange(int(msg.Rows), int(msg.Cols))
				}
			case "ping":
				_ = sendJSON(HostTerminalMessage{Operation: "pong"})
			}
		}
	}()

	<-doneChan
}

// altScreenTracker 跟踪远端 PTY 是否处于 Alternate Screen Buffer（如 vi/vim/nano/less/htop/tmux）
type altScreenTracker struct {
	mu     sync.Mutex
	active atomic.Bool
	tail   string
}

func (t *altScreenTracker) Active() bool {
	if t == nil {
		return false
	}
	return t.active.Load()
}

func (t *altScreenTracker) FeedStdout(chunk string) {
	if t == nil || chunk == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	combined := t.tail + chunk
	next := scanAltScreenTransitions(combined, t.active.Load())
	t.active.Store(next)
	if len(combined) > 24 {
		t.tail = combined[len(combined)-24:]
	} else {
		t.tail = combined
	}
}

// scanAltScreenTransitions 解析 DEC Private Mode Set/Reset (\x1b[?1049h/l, \x1b[?47h/l, \x1b[?1047h/l)
func scanAltScreenTransitions(s string, current bool) bool {
	state := current
	for i := 0; i+3 < len(s); i++ {
		if s[i] != 0x1b || s[i+1] != '[' || s[i+2] != '?' {
			continue
		}
		j := i + 3
		for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';') {
			j++
		}
		if j >= len(s) {
			break
		}
		modeChar := s[j]
		if modeChar == 'h' || modeChar == 'l' {
			params := strings.Split(s[i+3:j], ";")
			for _, p := range params {
				if p == "1049" || p == "47" || p == "1047" {
					state = (modeChar == 'h')
				}
			}
		}
		i = j
	}
	return state
}

// hostInputProcessor 处理终端上行输入：支持整块原子写入、Alternate Screen 编辑态直通与高危命令拦截
type hostInputProcessor struct {
	cmdBuf           []rune
	lastBlockedCmd   string
	inBracketedPaste bool
	altTracker       *altScreenTracker
	onCommand        func(cmdStr, risk, reason string, shouldBlock bool)
}

func newHostInputProcessor(
	altTracker *altScreenTracker,
	onCommand func(cmdStr, risk, reason string, shouldBlock bool),
) *hostInputProcessor {
	return &hostInputProcessor{
		altTracker: altTracker,
		onCommand:  onCommand,
	}
}

func (p *hostInputProcessor) ResetBuffer() {
	p.cmdBuf = p.cmdBuf[:0]
	p.inBracketedPaste = false
}

func (p *hostInputProcessor) TakeLastBlockedCmd() string {
	cmd := p.lastBlockedCmd
	p.lastBlockedCmd = ""
	return cmd
}

func (p *hostInputProcessor) ProcessChunk(raw string) []byte {
	if raw == "" {
		return nil
	}

	// 若当前处于 vi/vim/nano/less 等 Alternate Screen 编辑态：
	// 不进行 Shell 命令行拆分与高危拦截（防止粘贴文本误触发 Ctrl+C），归一化 \r\n 后整块原子写入 PTY
	if p.altTracker != nil && p.altTracker.Active() {
		p.cmdBuf = p.cmdBuf[:0]
		if strings.Contains(raw, "\x1b[200~") {
			p.inBracketedPaste = true
		}
		if strings.Contains(raw, "\x1b[201~") {
			p.inBracketedPaste = false
		}
		normalized := strings.ReplaceAll(raw, "\r\n", "\r")
		return []byte(normalized)
	}

	var outBuf bytes.Buffer
	outBuf.Grow(len(raw))

	i := 0
	for i < len(raw) {
		ch := raw[i]
		// 处理 ANSI 控制与括号粘贴转义序列（ESC [ A/B/C/D、ESC [ 200 ~ 等）：直接写入缓冲，不拼入命令文本
		if ch == 0x1b {
			end := i + 1
			if end < len(raw) && (raw[end] == '[' || raw[end] == 'O') {
				end++
				for end < len(raw) && ((raw[end] >= '0' && raw[end] <= '9') || raw[end] == ';' || raw[end] == '?') {
					end++
				}
				if end < len(raw) {
					end++
				}
			}
			seq := raw[i:end]
			if seq == "\x1b[200~" {
				p.inBracketedPaste = true
			} else if seq == "\x1b[201~" {
				p.inBracketedPaste = false
			}
			outBuf.WriteString(seq)
			i = end
			continue
		}

		switch ch {
		case '\r', '\n':
			// 若紧跟 \r\n 组合，合并为一次回车处理
			if ch == '\r' && i+1 < len(raw) && raw[i+1] == '\n' {
				i++
			}
			cmdStr := strings.TrimSpace(string(p.cmdBuf))
			p.cmdBuf = p.cmdBuf[:0]
			if cmdStr != "" {
				risk, reason, shouldBlock := ClassifyHostCommandRisk(cmdStr)
				if shouldBlock {
					p.lastBlockedCmd = cmdStr
					// 发送 Ctrl+C 中止远端当前行输入，拒绝执行回车
					outBuf.WriteByte(0x03)
					if p.onCommand != nil {
						p.onCommand(cmdStr, risk, reason, true)
					}
					i++
					continue
				}
				if p.onCommand != nil {
					p.onCommand(cmdStr, risk, reason, false)
				}
			}
			outBuf.WriteByte('\r')
		case 0x7f, 0x08: // Backspace
			if len(p.cmdBuf) > 0 {
				p.cmdBuf = p.cmdBuf[:len(p.cmdBuf)-1]
			}
			outBuf.WriteByte(ch)
		case 0x03, 0x15: // Ctrl+C / Ctrl+U 清空当前行缓冲
			p.cmdBuf = p.cmdBuf[:0]
			p.inBracketedPaste = false
			outBuf.WriteByte(ch)
		default:
			r, width := decodeFirstRune(raw[i:])
			if r >= 32 && r != 0x7f {
				p.cmdBuf = append(p.cmdBuf, r)
			}
			outBuf.WriteString(raw[i : i+width])
			i += width
			continue
		}
		i++
	}

	return outBuf.Bytes()
}

func decodeFirstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 1
}
