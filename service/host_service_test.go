package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
)

type mockVFS struct {
	mu          sync.Mutex
	files       map[string]string
	disableStat bool
}

// startMockSSHServer 启动支持 Password + PublicKey 认证、exec 命令与虚拟文件系统的本地内存 SSH Server
func startMockSSHServer(t *testing.T, expectedUser, expectedPass string, authorizedPub ssh.PublicKey) (host string, port int, cleanup func()) {
	t.Helper()

	hostKeyPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate host rsa key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKeyPriv)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	serverCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == expectedUser && string(pass) == expectedPass {
				return nil, nil
			}
			return nil, fmt.Errorf("invalid password for %s", c.User())
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, pubKey ssh.PublicKey) (*ssh.Permissions, error) {
			if authorizedPub != nil && c.User() == expectedUser && bytes.Equal(pubKey.Marshal(), authorizedPub.Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("unauthorized public key")
		},
	}
	serverCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}

	vfs := &mockVFS{files: make(map[string]string)}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-done:
					return
				default:
					continue
				}
			}
			go handleMockSSHConn(conn, serverCfg, vfs)
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", tcpAddr.Port, func() {
		close(done)
		_ = ln.Close()
	}
}

func unescapeSingleQuotes(s string) string {
	return strings.ReplaceAll(s, `'\"'\"'`, `'`)
}

func handleMockSSHConn(netConn net.Conn, cfg *ssh.ServerConfig, vfs *mockVFS) {
	defer netConn.Close()
	_, chans, reqs, err := ssh.NewServerConn(netConn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func(in <-chan *ssh.Request) {
			for req := range in {
				switch req.Type {
				case "exec":
					if len(req.Payload) < 4 {
						_ = req.Reply(false, nil)
						continue
					}
					cmdLen := int(req.Payload[0])<<24 | int(req.Payload[1])<<16 | int(req.Payload[2])<<8 | int(req.Payload[3])
					cmd := string(req.Payload[4 : 4+cmdLen])
					_ = req.Reply(true, nil)

					var out string
					var exitCode uint32
					switch {
					case strings.Contains(cmd, "OS_NAME=") && strings.Contains(cmd, "KERNEL="):
						out = strings.Join([]string{
							"HOSTNAME=node-prod-01",
							"OS_NAME=Ubuntu 22.04.4 LTS",
							"KERNEL=5.15.0-105-generic",
							"ARCH=x86_64",
							"UPTIME=3628800",
							"CPU_CORES=8",
							"MEM_TOTAL=17179869184",
							"MEM_USED=6442450944",
							"MEM_PCT=37.5",
							"DISK_TOTAL=107374182400",
							"DISK_USED=48318382080",
							"DISK_PCT=45.0",
							"CPU_PCT=23.4",
						}, "\n") + "\n"
					case strings.Contains(cmd, "echo hello-kubea"):
						out = "hello-kubea\n"
					case strings.Contains(cmd, "emit-huge-output"):
						out = strings.Repeat("A", 80*1024)
					case strings.Contains(cmd, "toggle-disable-stat="):
						vfs.mu.Lock()
						vfs.disableStat = strings.HasSuffix(strings.TrimSpace(cmd), "true")
						vfs.mu.Unlock()
						out = "OK\n"
					case strings.HasPrefix(cmd, "cat > '"):
						p := unescapeSingleQuotes(strings.TrimSuffix(strings.TrimPrefix(cmd, "cat > '"), "'"))
						data, _ := io.ReadAll(ch)
						vfs.mu.Lock()
						vfs.files[p] = string(data)
						vfs.mu.Unlock()
					case strings.Contains(cmd, "wc -c < '"):
						idx := strings.LastIndex(cmd, "wc -c < '")
						p := unescapeSingleQuotes(strings.TrimSuffix(cmd[idx+len("wc -c < '"):], "'"))
						vfs.mu.Lock()
						content, ok := vfs.files[p]
						vfs.mu.Unlock()
						if !ok {
							out = "NOT_FOUND\n"
						} else {
							out = fmt.Sprintf("%d\n", len(content))
						}
					case strings.HasPrefix(cmd, "head -c "):
						// Format: head -c <N> < '<path>'
						idx := strings.Index(cmd, " < '")
						if idx > 0 {
							var n int
							_, _ = fmt.Sscanf(cmd, "head -c %d", &n)
							p := unescapeSingleQuotes(strings.TrimSuffix(cmd[idx+len(" < '"):], "'"))
							vfs.mu.Lock()
							content := vfs.files[p]
							vfs.mu.Unlock()
							if n > 0 && len(content) > n {
								out = content[:n]
							} else {
								out = content
							}
						}
					case strings.HasPrefix(cmd, "cat < '"):
						p := unescapeSingleQuotes(strings.TrimSuffix(strings.TrimPrefix(cmd, "cat < '"), "'"))
						vfs.mu.Lock()
						out = vfs.files[p]
						vfs.mu.Unlock()
					case strings.HasPrefix(cmd, "cat -- '"):
						p := unescapeSingleQuotes(strings.TrimSuffix(strings.TrimPrefix(cmd, "cat -- '"), "'"))
						vfs.mu.Lock()
						out = vfs.files[p]
						vfs.mu.Unlock()
					case strings.Contains(cmd, "stat -c"):
						vfs.mu.Lock()
						for k, v := range vfs.files {
							base := filepath.Base(k)
							if vfs.disableStat {
								// Simulate POSIX fallback branch (`echo "regular file|$sz|0|-rw-r--r--|$f"`)
								out += fmt.Sprintf("regular file|%d|0|-rw-r--r--|%s\n", len(v), base)
							} else {
								out += fmt.Sprintf("regular file|%d|1729500000|-rw-r--r--|%s\n", len(v), base)
							}
						}
						vfs.mu.Unlock()
					default:
						out = "executed: " + cmd + "\n"
					}
					_, _ = io.WriteString(ch, out)
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: exitCode}))
					_ = ch.Close()
				case "shell":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					go func() {
						_, _ = io.Copy(ch, ch)
						_ = ch.Close()
					}()
				default:
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
				}
			}
		}(requests)
	}
}

func TestHostStoreEncryptionAndCRUD(t *testing.T) {
	tmpDir := t.TempDir()
	storeFile := filepath.Join(tmpDir, "hosts.json")

	store, err := NewHostStore(storeFile)
	if err != nil {
		t.Fatalf("NewHostStore failed: %v", err)
	}

	// 1. 默认预置 8 条快捷排障命令
	qcs := store.ListQuickCommands()
	if len(qcs) < 8 {
		t.Fatalf("expected at least 8 default quick commands, got %d", len(qcs))
	}

	// 2. 创建凭据并验证落盘密文
	cred, err := store.CreateCredential(HostCredential{
		Name:       "Prod Root Password",
		Username:   "root",
		AuthType:   "password",
		Password:   "SuperSecret!2026",
		Passphrase: "KeyPass!2026",
	})
	if err != nil {
		t.Fatalf("CreateCredential failed: %v", err)
	}
	if cred.Password != "" || !cred.HasSecret {
		t.Fatalf("CreateCredential should return Masked credential, got %+v", cred)
	}

	// 检查磁盘文件内容：不得出现明文密码，必须包含 enc:v1:
	rawBytes, err := os.ReadFile(storeFile)
	if err != nil {
		t.Fatalf("read store file: %v", err)
	}
	rawStr := string(rawBytes)
	if strings.Contains(rawStr, "SuperSecret!2026") || strings.Contains(rawStr, "KeyPass!2026") {
		t.Fatalf("store file leaked plaintext secret: %s", rawStr)
	}
	if !strings.Contains(rawStr, "enc:v1:") {
		t.Fatalf("store file did not encrypt secrets with enc:v1: prefix")
	}

	// 3. 创建主机资产（绑定凭据）
	hostAsset, err := store.CreateHost(HostAsset{
		Name:         "node-prod-01",
		IP:           "10.0.0.11",
		Port:         22,
		Group:        "生产集群",
		AuthMode:     "credential",
		CredentialID: cred.ID,
		Tags:         []string{"master", "etcd"},
	})
	if err != nil {
		t.Fatalf("CreateHost failed: %v", err)
	}

	// 4. 重新加载 Store 验证解密还原
	reloaded, err := NewHostStore(storeFile)
	if err != nil {
		t.Fatalf("reload NewHostStore failed: %v", err)
	}
	auth, err := reloaded.ResolveHostAuth(hostAsset.ID)
	if err != nil {
		t.Fatalf("ResolveHostAuth failed: %v", err)
	}
	if auth.Username != "root" || auth.Password != "SuperSecret!2026" {
		t.Fatalf("unexpected resolved auth: %+v", auth)
	}

	// 5. 被主机引用的凭据禁止直接删除
	if err := reloaded.DeleteCredential(cred.ID); err == nil {
		t.Fatalf("expected error deleting credential referenced by host")
	}
}

func TestClassifyHostCommandRisk(t *testing.T) {
	blockedCases := []string{
		"rm -rf /",
		"sudo rm -rf /* --no-preserve-root",
		"mkfs.ext4 /dev/sdb1",
		"dd if=/dev/zero of=/dev/sda bs=1M",
		"shutdown -h now",
		"reboot",
		"iptables -F",
		":(){ :|:& };:",
	}
	for _, cmd := range blockedCases {
		level, reason, shouldBlock := ClassifyHostCommandRisk(cmd)
		if !shouldBlock || level != "high_risk_blocked" {
			t.Errorf("expected command %q to be blocked, got level=%q reason=%q shouldBlock=%v", cmd, level, reason, shouldBlock)
		}
	}

	warningCases := []string{
		"systemctl restart kubelet",
		"systemctl start containerd",
		"kill -9 12345",
		"rm -rf /var/log/old-app",
		"rm -f /tmp/test.lock",
		"sed -i 's/foo/bar/g' /etc/hosts",
	}
	for _, cmd := range warningCases {
		level, _, shouldBlock := ClassifyHostCommandRisk(cmd)
		if shouldBlock || level != "warning" {
			t.Errorf("expected command %q to be warning, got level=%q shouldBlock=%v", cmd, level, shouldBlock)
		}
	}

	safeCases := []string{
		"df -hT",
		"free -m",
		"systemctl status kubelet",
		"ps aux --sort=-%cpu | head -n 15",
		"journalctl -u kubelet -n 50 --no-pager",
	}
	for _, cmd := range safeCases {
		level, _, shouldBlock := ClassifyHostCommandRisk(cmd)
		if shouldBlock || level != "normal" {
			t.Errorf("expected command %q to be normal, got level=%q shouldBlock=%v", cmd, level, shouldBlock)
		}
	}
}

func TestHostSSHProbeExecSFTPAndMCP(t *testing.T) {
	tmpDir := t.TempDir()

	// 生成客户端 RSA 私钥用于测试私钥认证
	clientPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate client rsa key: %v", err)
	}
	clientPub, err := ssh.NewPublicKey(&clientPriv.PublicKey)
	if err != nil {
		t.Fatalf("new public key: %v", err)
	}
	privPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(clientPriv),
	})

	hostIP, port, cleanup := startMockSSHServer(t, "root", "pass123", clientPub)
	defer cleanup()

	store, err := NewHostStore(filepath.Join(tmpDir, "hosts.json"))
	if err != nil {
		t.Fatalf("NewHostStore: %v", err)
	}
	auditLog := NewHostAuditLog(filepath.Join(tmpDir, "host_audit.jsonl"))

	// 保存旧全局实例并在测试结束后恢复
	oldStore, oldAudit := Hosts, HostAudit
	Hosts = store
	HostAudit = auditLog
	defer func() {
		Hosts = oldStore
		HostAudit = oldAudit
	}()

	// 登记私钥凭据与主机
	cred, err := store.CreateCredential(HostCredential{
		Name:       "SSH Key Cred",
		Username:   "root",
		AuthType:   "private_key",
		PrivateKey: string(privPEM),
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	h, err := store.CreateHost(HostAsset{
		Name:         "node-prod-01",
		IP:           hostIP,
		Port:         port,
		Group:        "K8s 节点",
		AuthMode:     "credential",
		CredentialID: cred.ID,
	})
	if err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	// 1. 测试 ProbeHost
	probed, err := HostSSH.ProbeHost(context.Background(), h.ID)
	if err != nil {
		t.Fatalf("ProbeHost failed: %v", err)
	}
	if probed.Status != "online" {
		t.Fatalf("expected status online, got %s (%s)", probed.Status, probed.ErrorMsg)
	}
	if probed.SystemInfo.OSName != "Ubuntu 22.04.4 LTS" || probed.SystemInfo.CPUCores != 8 || probed.SystemInfo.DiskUsagePct != 45.0 {
		t.Fatalf("unexpected system fingerprint: %+v", probed.SystemInfo)
	}

	// 2. 测试 ExecCommand 及 64 KiB 输出截断保护
	res, err := HostSSH.ExecCommand(context.Background(), h.ID, "echo hello-kubea", "admin", "sess-1", "127.0.0.1", 0)
	if err != nil {
		t.Fatalf("ExecCommand failed: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "hello-kubea" || res.ExitCode != 0 {
		t.Fatalf("unexpected ExecCommand result: %+v", res)
	}
	hugeRes, err := HostSSH.ExecCommand(context.Background(), h.ID, "emit-huge-output", "admin", "sess-1", "127.0.0.1", 0)
	if err != nil {
		t.Fatalf("ExecCommand huge output failed: %v", err)
	}
	if !strings.Contains(hugeRes.Stdout, "truncated at 64 KiB") {
		t.Fatalf("expected ExecCommand output >64 KiB to be truncated, got len=%d", len(hugeRes.Stdout))
	}

	// 3. 测试 SFTP：WriteFile / ListDir (含特殊字符文件名与无 stat 降级) / ReadFile (含大文件截断) / Remove
	targetFile := "/opt/kubea/app.conf"
	if err := HostSFTP.WriteFile(context.Background(), h.ID, targetFile, "server_port=8080\n", "127.0.0.1"); err != nil {
		t.Fatalf("SFTP WriteFile failed: %v", err)
	}
	readRes, err := HostSFTP.ReadFile(context.Background(), h.ID, targetFile, 4096, 0)
	if err != nil {
		t.Fatalf("SFTP ReadFile failed: %v", err)
	}
	if readRes.Content != "server_port=8080\n" || readRes.Size != int64(len("server_port=8080\n")) || readRes.Truncated {
		t.Fatalf("unexpected SFTP ReadFile: %+v", readRes)
	}

	// 3b. 测试包含竖线 `|`、空格、中文的文件名与大文件截断预览
	specialFile := "/opt/kubea/日志 | pipe & space.log"
	largeContent := strings.Repeat("0123456789abcdef", 4096) // 64 KiB
	if err := HostSFTP.WriteFile(context.Background(), h.ID, specialFile, largeContent, "127.0.0.1"); err != nil {
		t.Fatalf("SFTP WriteFile special filename failed: %v", err)
	}
	truncRes, err := HostSFTP.ReadFile(context.Background(), h.ID, specialFile, 1024, 0)
	if err != nil {
		t.Fatalf("SFTP ReadFile on large file should truncate rather than error: %v", err)
	}
	if !truncRes.Truncated || len(truncRes.Content) != 1024 || truncRes.Size != int64(len(largeContent)) {
		t.Fatalf("expected truncated=true and len=1024, got truncated=%v len=%d size=%d", truncRes.Truncated, len(truncRes.Content), truncRes.Size)
	}

	listRes, err := HostSFTP.ListDir(context.Background(), h.ID, "/opt/kubea")
	if err != nil {
		t.Fatalf("SFTP ListDir failed: %v", err)
	}
	if len(listRes.Items) != 2 {
		t.Fatalf("expected 2 SFTP ListDir entries, got %+v", listRes.Items)
	}
	var foundSpecial bool
	for _, it := range listRes.Items {
		if it.Name == "日志 | pipe & space.log" && it.Size == int64(len(largeContent)) {
			foundSpecial = true
		}
	}
	if !foundSpecial {
		t.Fatalf("expected special filename with pipe and CJK to be preserved intact, got %+v", listRes.Items)
	}

	// 3c. 测试无 stat 环境的 POSIX fallback (ModTime == 0 时仍可正常列出文件)
	_, _ = HostSSH.ExecCommand(context.Background(), h.ID, "toggle-disable-stat=true", "admin", "", "", 0)
	fallbackList, err := HostSFTP.ListDir(context.Background(), h.ID, "/opt/kubea")
	_, _ = HostSSH.ExecCommand(context.Background(), h.ID, "toggle-disable-stat=false", "admin", "", "", 0)
	if err != nil || len(fallbackList.Items) != 2 {
		t.Fatalf("expected POSIX fallback ListDir to return 2 items, err=%v items=%+v", err, fallbackList)
	}

	// 禁止删除系统级关键目录
	if err := HostSFTP.Remove(context.Background(), h.ID, "/etc", "127.0.0.1"); err == nil {
		t.Fatalf("expected error when attempting to remove /etc via SFTP")
	}

	// 4. 测试 MCP 工具（零明文泄漏 + 高危拦截 + 大文件读取自动截断）
	agentSvc := &AgentService{ActionLedger: NewAgentActionLedgerService(nil)}
	listCall, _, err := agentSvc.toolListHosts(context.Background(), nil, agentListHostsInput{})
	if err != nil {
		t.Fatalf("toolListHosts failed: %v", err)
	}
	listText := listCall.Content[0].(*mcp.TextContent).Text
	if strings.Contains(listText, "PRIVATE KEY") {
		t.Fatalf("toolListHosts leaked private key")
	}
	if !strings.Contains(listText, "node-prod-01") {
		t.Fatalf("toolListHosts missing host node-prod-01: %s", listText)
	}

	// 无作用域（scope == nil）调用 host_exec / host_file_read 在非 HA 模式也必须 fail-closed 拒绝
	unscopedExec, _, err := agentSvc.toolHostExec(context.Background(), nil, agentHostExecInput{
		Host:    "node-prod-01",
		Command: "echo should-deny",
	})
	if err != nil || !strings.HasPrefix(unscopedExec.Content[0].(*mcp.TextContent).Text, "ERROR:") {
		t.Fatalf("expected unscoped toolHostExec denied in non-HA mode, got err=%v res=%+v", err, unscopedExec)
	}
	unscopedRead, _, err := agentSvc.toolHostFileRead(context.Background(), nil, agentHostFileReadInput{
		Host: "node-prod-01",
		Path: specialFile,
	})
	if err != nil || !strings.HasPrefix(unscopedRead.Content[0].(*mcp.TextContent).Text, "ERROR:") {
		t.Fatalf("expected unscoped toolHostFileRead denied in non-HA mode, got err=%v res=%+v", err, unscopedRead)
	}

	hostScopeCtx := withAgentExecutionScope(context.Background(), &AgentExecutionScope{
		UserID:             "u-ops-test",
		Actor:              "ops-test",
		IsSuperAdmin:       true,
		AllowPlatformShell: true,
		AllowedMCPTools:    []string{mcpToolPrefix + "host_exec", mcpToolPrefix + "host_file_read"},
	})
	execCall, _, err := agentSvc.toolHostExec(hostScopeCtx, nil, agentHostExecInput{
		Host:    "node-prod-01",
		Command: "echo hello-kubea",
	})
	if err != nil {
		t.Fatalf("toolHostExec failed: %v", err)
	}
	var execPayload map[string]any
	if err := json.Unmarshal([]byte(execCall.Content[0].(*mcp.TextContent).Text), &execPayload); err != nil {
		t.Fatalf("unmarshal toolHostExec output: %v", err)
	}
	if strings.TrimSpace(fmt.Sprint(execPayload["stdout"])) != "hello-kubea" {
		t.Fatalf("unexpected toolHostExec output: %+v", execPayload)
	}

	readCall, _, err := agentSvc.toolHostFileRead(hostScopeCtx, nil, agentHostFileReadInput{
		Host: "node-prod-01",
		Path: specialFile,
	})
	if err != nil {
		t.Fatalf("toolHostFileRead on 64KiB file failed: %v", err)
	}
	if !strings.Contains(readCall.Content[0].(*mcp.TextContent).Text, `"truncated":true`) {
		t.Fatalf("expected toolHostFileRead on 64KiB file to succeed with truncated:true, got: %s", readCall.Content[0].(*mcp.TextContent).Text)
	}

	// 高危命令在 MCP 层直接拒绝并写入审计
	blockedCall, _, _ := agentSvc.toolHostExec(hostScopeCtx, nil, agentHostExecInput{
		Host:    "node-prod-01",
		Command: "rm -rf /",
	})
	blockedText := blockedCall.Content[0].(*mcp.TextContent).Text
	if !strings.HasPrefix(blockedText, "ERROR:") {
		t.Fatalf("expected high-risk MCP host_exec to return ERROR:, got %s", blockedText)
	}

	// 验证带 ExecutionScope 的 toolHostExec 在放行与拦截路径均记录真实 UserID / Actor 与 ai_exec 动作
	scopedCtx := withAgentExecutionScope(context.Background(), &AgentExecutionScope{
		UserID:             "u-ops-host",
		Actor:              "ops-alice",
		IsSuperAdmin:       true,
		AllowPlatformShell: true,
		AllowedMCPTools:    []string{mcpToolPrefix + "host_exec"},
	})
	if _, _, err := agentSvc.toolHostExec(scopedCtx, nil, agentHostExecInput{
		Host:    "node-prod-01",
		Command: "echo scoped-audit",
	}); err != nil {
		t.Fatalf("scoped toolHostExec allowed command failed: %v", err)
	}
	_, _, _ = agentSvc.toolHostExec(scopedCtx, nil, agentHostExecInput{
		Host:    "node-prod-01",
		Command: "rm -rf /",
	})

	// 验证审计日志已记录
	total, audits := auditLog.List("", h.ID, "", "", 1, 20)
	if total < 5 || len(audits) < 5 {
		t.Fatalf("expected at least 5 audit entries, got total=%d len=%d", total, len(audits))
	}
	var sawScopedAllowed, sawScopedBlocked bool
	for _, entry := range audits {
		if entry.Command == "echo scoped-audit" && entry.UserID == "u-ops-host" && entry.Actor == "ops-alice" && entry.Action == "ai_exec" {
			sawScopedAllowed = true
		}
		if entry.Command == "rm -rf /" && entry.UserID == "u-ops-host" && entry.Actor == "ops-alice" && entry.Action == "ai_exec" && entry.RiskLevel == "high_risk_blocked" {
			sawScopedBlocked = true
		}
	}
	if !sawScopedAllowed || !sawScopedBlocked {
		t.Fatalf("expected scoped host_exec allowed and blocked audit entries with UserID/Actor/ai_exec, got %+v", audits)
	}
}

func TestHostTerminalWsAndHighRiskGate(t *testing.T) {
	tmpDir := t.TempDir()

	hostIP, port, cleanup := startMockSSHServer(t, "root", "pass123", nil)
	defer cleanup()

	store, err := NewHostStore(filepath.Join(tmpDir, "hosts.json"))
	if err != nil {
		t.Fatalf("NewHostStore: %v", err)
	}
	auditLog := NewHostAuditLog(filepath.Join(tmpDir, "host_audit.jsonl"))

	oldStore, oldAudit := Hosts, HostAudit
	Hosts = store
	HostAudit = auditLog
	defer func() {
		Hosts = oldStore
		HostAudit = oldAudit
	}()

	h, err := store.CreateHost(HostAsset{
		Name:     "ws-node-01",
		IP:       hostIP,
		Port:     port,
		Group:    "生产集群",
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
		Password: "pass123",
	})
	if err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(HostTerminal.WsHandler))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/ssh?host_id=" + h.ID
	wsConn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("websocket dial: %v (resp=%+v)", err, resp)
	}
	defer wsConn.Close()

	readNextFrame := func(expectOp string) HostTerminalMessage {
		t.Helper()
		_ = wsConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			_, raw, err := wsConn.ReadMessage()
			if err != nil {
				t.Fatalf("read ws frame (waiting for %s): %v", expectOp, err)
			}
			var msg HostTerminalMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("unmarshal ws frame: %v", err)
			}
			if expectOp == "" || msg.Operation == expectOp {
				return msg
			}
		}
	}

	// 1. 首帧应为 meta
	metaMsg := readNextFrame("meta")
	if got, err := store.GetHostMasked(h.ID); err != nil || got.LastCheckedAt != "" {
		t.Fatal("terminal handshake must not refresh the system sample timestamp")
	}
	if metaMsg.HostName != "ws-node-01" || metaMsg.HostIP != hostIP || metaMsg.HostID != h.ID {
		t.Fatalf("unexpected meta frame: %+v", metaMsg)
	}

	// 2. 活跃会话数应 > 0
	if HostTerminal.ActiveSessions() == 0 {
		t.Fatalf("expected active session in HostTerminal.ActiveSessions()")
	}

	// 3. 发送高危命令 rm -rf /\r -> 应在回车送达远端前触发 cmd_blocked 帧
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "stdin", Data: "rm -rf /\r"}); err != nil {
		t.Fatalf("write stdin rm -rf /: %v", err)
	}
	blockedMsg := readNextFrame("cmd_blocked")
	if blockedMsg.Command != "rm -rf /" || blockedMsg.Reason == "" {
		t.Fatalf("unexpected cmd_blocked frame: %+v", blockedMsg)
	}

	// 4. 发送 cancel_cmd 取消高危命令
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "cancel_cmd"}); err != nil {
		t.Fatalf("write cancel_cmd: %v", err)
	}

	// 5. 发送高危命令 reboot\r 并发送 confirm_cmd 放行
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "stdin", Data: "reboot\r"}); err != nil {
		t.Fatalf("write stdin reboot: %v", err)
	}
	blockedMsg2 := readNextFrame("cmd_blocked")
	if blockedMsg2.Command != "reboot" {
		t.Fatalf("expected reboot to be blocked, got %+v", blockedMsg2)
	}
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "confirm_cmd"}); err != nil {
		t.Fatalf("write confirm_cmd: %v", err)
	}
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "ping"}); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	_ = readNextFrame("pong")

	// 验证审计日志中包含 high_risk_blocked 与 high_risk_confirmed
	_, entries := auditLog.List("", h.ID, "", "", 1, 20)
	var sawBlocked, sawConfirmed bool
	for _, e := range entries {
		if e.RiskLevel == "high_risk_blocked" && e.Command == "rm -rf /" {
			sawBlocked = true
		}
		if e.RiskLevel == "high_risk_confirmed" && e.Command == "reboot" {
			sawConfirmed = true
		}
	}
	if !sawBlocked || !sawConfirmed {
		t.Fatalf("expected both high_risk_blocked and high_risk_confirmed in audit log, got: %+v", entries)
	}
}

func TestHostWebSSHAndSFTPAuditRealActor(t *testing.T) {
	savedHosts := Hosts
	savedAudit := HostAudit
	t.Cleanup(func() {
		Hosts = savedHosts
		HostAudit = savedAudit
	})

	hostIP, port, cleanup := startMockSSHServer(t, "root", "pass123", nil)
	defer cleanup()

	tmpDir := t.TempDir()
	store, err := NewHostStore(filepath.Join(tmpDir, "hosts.json"))
	if err != nil {
		t.Fatalf("NewHostStore: %v", err)
	}
	auditLog := NewHostAuditLog(filepath.Join(tmpDir, "host_audit.jsonl"))
	Hosts = store
	HostAudit = auditLog

	h, err := store.CreateHost(HostAsset{
		Name:     "audit-node-01",
		IP:       hostIP,
		Port:     port,
		Group:    "生产集群",
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
		Password: "pass123",
	})
	if err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	// 1. Web SSH terminal with explicit userID/actor propagates identity to ssh_connect and ssh_cmd
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HostTerminal.WsHandlerWithActor(w, r, "u-ops-99", "ops-alice")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/ssh?host_id=" + h.ID
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("websocket dial: %v", err)
	}
	_ = wsConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, raw, rerr := wsConn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read ws frame: %v", rerr)
		}
		var msg HostTerminalMessage
		if err := json.Unmarshal(raw, &msg); err == nil && msg.Operation == "meta" {
			break
		}
	}
	if err := wsConn.WriteJSON(HostTerminalMessage{Operation: "stdin", Data: "rm -rf /\r"}); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	for {
		_, raw, rerr := wsConn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read cmd_blocked frame: %v", rerr)
		}
		var msg HostTerminalMessage
		if err := json.Unmarshal(raw, &msg); err == nil && msg.Operation == "cmd_blocked" {
			break
		}
	}
	_ = wsConn.Close()

	// 2. SFTP *WithActor operations propagate real UserID/Actor; legacy helpers default to admin
	if err := HostSFTP.MkdirWithActor(context.Background(), h.ID, "/opt/auditdir", "u-ops-99", "ops-alice", "10.1.1.2"); err != nil {
		t.Fatalf("MkdirWithActor: %v", err)
	}
	if err := HostSFTP.WriteFileWithActor(context.Background(), h.ID, "/opt/auditdir/a.txt", "abc", "u-ops-99", "ops-alice", "10.1.1.2"); err != nil {
		t.Fatalf("WriteFileWithActor: %v", err)
	}
	if _, err := HostSFTP.UploadFileWithActor(context.Background(), h.ID, "/opt/auditdir", "b.txt", strings.NewReader("xyz"), 3, "u-ops-99", "ops-alice", "10.1.1.2"); err != nil {
		t.Fatalf("UploadFileWithActor: %v", err)
	}
	if err := HostSFTP.RenameWithActor(context.Background(), h.ID, "/opt/auditdir/a.txt", "/opt/auditdir/a2.txt", "u-ops-99", "ops-alice", "10.1.1.2"); err != nil {
		t.Fatalf("RenameWithActor: %v", err)
	}
	if err := HostSFTP.RemoveWithActor(context.Background(), h.ID, "/opt/auditdir/b.txt", "u-ops-99", "ops-alice", "10.1.1.2"); err != nil {
		t.Fatalf("RemoveWithActor: %v", err)
	}
	if err := HostSFTP.WriteFile(context.Background(), h.ID, "/opt/auditdir/legacy.txt", "ok", "10.1.1.2"); err != nil {
		t.Fatalf("legacy WriteFile: %v", err)
	}

	_, entries := auditLog.List("", h.ID, "", "", 1, 50)
	seen := make(map[string]HostAuditEntry)
	var sawLegacyAdmin bool
	for _, e := range entries {
		if e.Command == "write /opt/auditdir/legacy.txt (2 bytes)" {
			if e.UserID == "" && e.Actor == "admin" {
				sawLegacyAdmin = true
			}
			continue
		}
		if e.UserID != "u-ops-99" || e.Actor != "ops-alice" {
			t.Fatalf("expected audit entry UserID=u-ops-99 Actor=ops-alice, got: %+v", e)
		}
		seen[e.Action] = e
	}
	for _, reqAct := range []string{"ssh_connect", "ssh_cmd", "sftp_mkdir", "sftp_write", "sftp_upload", "sftp_rename", "sftp_delete"} {
		if _, ok := seen[reqAct]; !ok {
			t.Fatalf("missing audited action %q in %+v", reqAct, entries)
		}
	}
	if !sawLegacyAdmin {
		t.Fatalf("expected legacy SFTP WriteFile fallback actor=admin in %+v", entries)
	}
}
