package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SidecarURLHeader Sidecar 在 POST /chat 响应头中上报的可直连副本地址。
const SidecarURLHeader = "X-Kubea-Sidecar-Url"

// AgentSSEEvent 单条 SSE 事件帧（由 AgentRunner 产出并透传给编排层）。
type AgentSSEEvent struct {
	Event string
	Data  json.RawMessage
}

// AgentRunner 抽象 AI 诊断会话运行时（解耦 Go 控制面与底层 CLI/Sidecar 传输）。
type AgentRunner interface {
	Name() string
	RunChatStream(ctx context.Context, payload any, onEvent func(AgentSSEEvent) error) error
	AbortTurn(ctx context.Context, sessionID, turnID string) error
}

// TargetedSidecarRunner 可选扩展接口：向指定的 Sidecar 副本地址发送控制指令（confirm/abort/steer）。
// 返回 HTTP 状态码以便上层精确透传 409 harness_unsupported 或 404。
type TargetedSidecarRunner interface {
	ConfirmToolAt(ctx context.Context, sessionID, targetURL string, body []byte) (int, error)
	AbortTurnAt(ctx context.Context, sessionID, targetURL, turnID string) (int, error)
	SteerTurnAt(ctx context.Context, sessionID, targetURL, message, mode string) (int, error)
}

// SidecarHTTPError 表示 Sidecar 返回了非 2xx HTTP 状态。
type SidecarHTTPError struct {
	StatusCode int
	Body       string
	Code       string
}

func (e *SidecarHTTPError) Error() string {
	if e == nil {
		return ""
	}
	if e.Body != "" {
		return fmt.Sprintf("sidecar HTTP %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("sidecar HTTP %d", e.StatusCode)
}

func newSidecarHTTPError(statusCode int, raw []byte) *SidecarHTTPError {
	body := strings.TrimSpace(string(raw))
	var parsed struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	code := ""
	if json.Unmarshal(raw, &parsed) == nil {
		if strings.TrimSpace(parsed.Error) != "" {
			code = strings.TrimSpace(parsed.Error)
		} else if strings.TrimSpace(parsed.Code) != "" {
			code = strings.TrimSpace(parsed.Code)
		}
	}
	return &SidecarHTTPError{
		StatusCode: statusCode,
		Body:       body,
		Code:       code,
	}
}

// SidecarStatusCode 提取错误中的 Sidecar HTTP 状态码及错误代码。
func SidecarStatusCode(err error) (status int, code string, ok bool) {
	var he *SidecarHTTPError
	if errors.As(err, &he) && he != nil && he.StatusCode > 0 {
		return he.StatusCode, he.Code, true
	}
	return 0, "", false
}

// IsSidecarUnreachableError 判断错误是否源于 Sidecar 副本网络不可达（而非业务 HTTP 状态或调用方取消）。
func IsSidecarUnreachableError(err error) bool {
	if err == nil {
		return false
	}
	var he *SidecarHTTPError
	if errors.As(err, &he) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil && !errors.Is(urlErr.Err, context.Canceled) {
		return true
	}
	return false
}

type targetTurnIDKey struct{}

// WithTargetTurnID 在 context 中附带预期 turn_id，供控制指令（abort/steer）透传给 sidecar 做回合身份校验。
func WithTargetTurnID(ctx context.Context, turnID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if tid := strings.TrimSpace(turnID); tid != "" {
		return context.WithValue(ctx, targetTurnIDKey{}, tid)
	}
	return ctx
}

func targetTurnIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(targetTurnIDKey{}).(string)
	return strings.TrimSpace(v)
}

type sidecarURLObserverKey struct{}

// WithSidecarURLObserver 在 context 上挂载回调，供 RunChatStream 捕获 X-Kubea-Sidecar-Url 响应头。
func WithSidecarURLObserver(ctx context.Context, fn func(sidecarURL string)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, sidecarURLObserverKey{}, fn)
}

func notifySidecarURLObserver(ctx context.Context, sidecarURL string) {
	if ctx == nil || sidecarURL == "" {
		return
	}
	if fn, ok := ctx.Value(sidecarURLObserverKey{}).(func(string)); ok && fn != nil {
		fn(sidecarURL)
	}
}

func urlEffectivePort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

// ValidateSidecarTargetURL 校验动态 owner_sidecar_url，防止 SSRF：
// 仅允许 http/https、无 userinfo/query/fragment，且目标主机须为：
// 1. 与 configuredBaseURL 相同的主机名；或
// 2. 本机回环地址（127.0.0.1 / ::1 / localhost）；或
// 3. 集群内私网 IP（RFC1918/RFC4193）且端口与 configuredBaseURL 一致。
// 明确拒绝 link-local（如云元数据 169.254.169.254）、公网 IP 与任意外部域名。
func ValidateSidecarTargetURL(targetURL, configuredBaseURL string) (string, error) {
	cfgTrim := strings.TrimRight(strings.TrimSpace(configuredBaseURL), "/")
	raw := strings.TrimRight(strings.TrimSpace(targetURL), "/")
	if raw == "" {
		if cfgTrim == "" {
			return "", errors.New("agent sidecar url 未配置")
		}
		return cfgTrim, nil
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("非法 sidecar_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("非法 sidecar_url 协议: %q", u.Scheme)
	}
	if u.User != nil {
		return "", errors.New("sidecar_url 不允许包含用户信息")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("sidecar_url 不允许包含 query 或 fragment")
	}
	targetHost := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if targetHost == "" {
		return "", errors.New("sidecar_url 缺少主机名")
	}
	if u.Path != "" && u.Path != "/" {
		if cfgTrim == "" || raw != cfgTrim {
			return "", fmt.Errorf("sidecar_url 不允许携带子路径: %q", u.Path)
		}
	}

	var cfgHost, cfgPort string
	if cfgTrim != "" {
		if cu, cerr := url.Parse(cfgTrim); cerr == nil {
			cfgHost = strings.ToLower(strings.TrimSpace(cu.Hostname()))
			cfgPort = urlEffectivePort(cu)
		}
	}

	allowed := false
	switch {
	case cfgHost != "" && targetHost == cfgHost:
		allowed = true
	case targetHost == "localhost":
		allowed = true
	default:
		if ip := net.ParseIP(targetHost); ip != nil {
			if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
				return "", fmt.Errorf("拒绝访问受保护地址: %s", targetHost)
			}
			if ip.IsLoopback() {
				allowed = true
			} else if ip.IsPrivate() {
				targetPort := urlEffectivePort(u)
				if cfgPort == "" || targetPort == cfgPort {
					allowed = true
				} else {
					return "", fmt.Errorf("私网 sidecar_url 端口 %s 与配置端口 %s 不一致", targetPort, cfgPort)
				}
			}
		}
	}
	if !allowed {
		return "", fmt.Errorf("拒绝非法的 sidecar_url 主机: %s", targetHost)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// ClaudeSidecarRunner 基于 HTTP+SSE 的 Node Claude Agent SDK sidecar 运行时实现。
type ClaudeSidecarRunner struct {
	baseURL      string
	token        string
	streamClient *http.Client
	shortClient  *http.Client
}

// NewClaudeSidecarRunner 构建 sidecar runner。
// 流式客户端不设总超时，由上层 context 控制回合生命周期与取消。
func NewClaudeSidecarRunner(baseURL, token string) *ClaudeSidecarRunner {
	return &ClaudeSidecarRunner{
		baseURL:      strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:        strings.TrimSpace(token),
		streamClient: agentSidecarHTTPClient,
		shortClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (r *ClaudeSidecarRunner) Name() string { return "claude-sidecar" }

// SetEndpoint 运行时更新 sidecar 地址与认证 token（测试或动态重配使用）。
func (r *ClaudeSidecarRunner) SetEndpoint(baseURL, token string) {
	if r == nil {
		return
	}
	r.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	r.token = strings.TrimSpace(token)
}

func (r *ClaudeSidecarRunner) applyAuth(req *http.Request) {
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
}

// RunChatStream POST /chat 并将 sidecar SSE 帧逐条回调给 onEvent。
func (r *ClaudeSidecarRunner) RunChatStream(ctx context.Context, payload any, onEvent func(AgentSSEEvent) error) error {
	if r == nil || r.baseURL == "" {
		return errors.New("agent sidecar url 未配置")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("序列化 sidecar 请求失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/chat", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	r.applyAuth(req)

	resp, err := r.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return newSidecarHTTPError(resp.StatusCode, body)
	}

	if scURL := strings.TrimSpace(resp.Header.Get(SidecarURLHeader)); scURL != "" {
		notifySidecarURLObserver(ctx, scURL)
	}

	return scanSidecarSSE(resp.Body, onEvent)
}

// AbortTurn 通知 sidecar 中止指定会话或回合（对应 sidecar DELETE /session/:id）。
func (r *ClaudeSidecarRunner) AbortTurn(ctx context.Context, sessionID, turnID string) error {
	_, err := r.AbortTurnAt(ctx, sessionID, "", turnID)
	return err
}

// ConfirmToolAt 向指定 sidecar 副本提交工具确认决策（POST /session/:id/confirm）。
func (r *ClaudeSidecarRunner) ConfirmToolAt(ctx context.Context, sessionID, targetURL string, body []byte) (int, error) {
	if r == nil {
		return 0, errors.New("agent sidecar runner 未初始化")
	}
	base, err := ValidateSidecarTargetURL(targetURL, r.baseURL)
	if err != nil {
		return 0, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, errors.New("session_id 不能为空")
	}
	reqURL := base + "/session/" + url.PathEscape(sid) + "/confirm"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	r.applyAuth(req)
	resp, err := r.shortClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, newSidecarHTTPError(resp.StatusCode, msg)
	}
	return resp.StatusCode, nil
}

// AbortTurnAt 向指定 sidecar 副本中止会话或回合（DELETE /session/:id）。
func (r *ClaudeSidecarRunner) AbortTurnAt(ctx context.Context, sessionID, targetURL, turnID string) (int, error) {
	if r == nil {
		return 0, errors.New("agent sidecar runner 未初始化")
	}
	base, err := ValidateSidecarTargetURL(targetURL, r.baseURL)
	if err != nil {
		return 0, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, errors.New("session_id 不能为空")
	}
	reqURL := base + "/session/" + url.PathEscape(sid)
	if tid := strings.TrimSpace(turnID); tid != "" {
		reqURL += "?turn_id=" + url.QueryEscape(tid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
	if err != nil {
		return 0, err
	}
	r.applyAuth(req)
	resp, err := r.shortClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return resp.StatusCode, newSidecarHTTPError(resp.StatusCode, msg)
	}
	return resp.StatusCode, nil
}

// SteerTurnAt 向指定 sidecar 副本发送运行中纠偏/排队指令（POST /session/:id/steer）。
// 非 2xx 响应返回精确 HTTP 状态码与 *SidecarHTTPError（例如 409 harness_unsupported）。
func (r *ClaudeSidecarRunner) SteerTurnAt(ctx context.Context, sessionID, targetURL, message, mode string) (int, error) {
	if r == nil {
		return 0, errors.New("agent sidecar runner 未初始化")
	}
	base, err := ValidateSidecarTargetURL(targetURL, r.baseURL)
	if err != nil {
		return 0, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, errors.New("session_id 不能为空")
	}
	payload := map[string]string{
		"message": message,
		"mode":    mode,
	}
	if tid := targetTurnIDFromContext(ctx); tid != "" {
		payload["turn_id"] = tid
	}
	if taskID := targetTaskIDFromContext(ctx); taskID != "" {
		payload["target_task_id"] = taskID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	reqURL := base + "/session/" + url.PathEscape(sid) + "/steer"
	if tid := targetTurnIDFromContext(ctx); tid != "" {
		reqURL += "?turn_id=" + url.QueryEscape(tid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	r.applyAuth(req)
	resp, err := r.shortClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, newSidecarHTTPError(resp.StatusCode, msg)
	}
	return resp.StatusCode, nil
}

// scanSidecarSSE 解析标准 SSE 流（event/data/空行分隔），逐帧投递到 onEvent。
func scanSidecarSSE(body io.Reader, onEvent func(AgentSSEEvent) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var eventName string
	var dataLines []string
	flush := func() error {
		if eventName == "" && len(dataLines) == 0 {
			return nil
		}
		ev := AgentSSEEvent{
			Event: eventName,
			Data:  json.RawMessage(strings.Join(dataLines, "\n")),
		}
		eventName = ""
		dataLines = dataLines[:0]
		if ev.Event == "" {
			ev.Event = "message"
		}
		if onEvent != nil {
			return onEvent(ev)
		}
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return flush()
}
