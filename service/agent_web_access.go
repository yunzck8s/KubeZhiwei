package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	defaultWebAccessTimeoutMs = 10000
	minWebAccessTimeoutMs     = 1000
	maxWebAccessTimeoutMs     = 30000

	defaultWebAccessMaxBytes = 64 << 10 // 64 KiB
	minWebAccessMaxBytes     = 1024
	maxWebAccessMaxBytes     = 64 << 10 // 64 KiB
)

var (
	// externalMCPAllowLoopbackInTest 仅用于单元测试显式访问 httptest.NewServer 回环地址；默认 false（fail-closed）。
	externalMCPAllowLoopbackInTest = false

	// kubeaInternalOutboundHeaders 是所有受管出站网关（外部 MCP / Web Access）严禁透传的内部请求头。
	kubeaInternalOutboundHeaders = []string{
		"Authorization",
		"X-Kubea-MCP-Scope",
		"X-Kubea-Tool-Use-Id",
		"X-Kubea-Remediation-Run",
		"X-Kubea-Schedule-Notify-Run",
		"X-Kubea-Subagent-Task-Id",
	}

	// ErrWebAccessForbidden 表示 web-access 插件未启用、域名不在精确白名单或触发 SSRF/重定向拦截（HTTP 403）。
	ErrWebAccessForbidden = errors.New("只读 Web 访问被安全策略拒绝")
	// ErrWebAccessValidation 表示请求 URL 或参数无效（HTTP 400）。
	ErrWebAccessValidation = errors.New("只读 Web 访问参数无效")
	// ErrWebAccessGateway 表示远端抓取失败或超时（HTTP 502）。
	ErrWebAccessGateway = errors.New("只读 Web 抓取失败")

	webScriptTagRe = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	webStyleTagRe  = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	webHTMLTagRe   = regexp.MustCompile(`(?s)<[^>]+>`)
	webMultiSpace  = regexp.MustCompile(`[ \t]{2,}`)
	webMultiLines  = regexp.MustCompile(`\n{3,}`)
)

func externalMCPLoopbackAllowed() bool {
	return testing.Testing() && externalMCPAllowLoopbackInTest
}

func isBlockedExternalHost(host string) bool {
	if externalMCPLoopbackAllowed() {
		return false
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || host == "metadata.google.internal"
}

func newExternalSafeHTTPTransport(responseHeaderTimeout time.Duration) *http.Transport {
	// Strict SSRF guard: allowPrivate=false and Proxy=nil so neither cluster-internal IPs
	// nor forward proxies can bypass dial-time IP validation.
	t := newAgentSafeHTTPTransport(false, externalMCPLoopbackAllowed, responseHeaderTimeout)
	t.Proxy = nil
	return t
}

func stripKubeaOutboundHeaders(h http.Header) {
	for _, key := range kubeaInternalOutboundHeaders {
		h.Del(key)
	}
}

// WebAccessFetchRequest 是 POST /api/agent/internal/web-access/fetch 的请求体。
type WebAccessFetchRequest struct {
	URL string `json:"url"`
}

// WebAccessFetchResponse 是 POST /api/agent/internal/web-access/fetch 的响应体。
type WebAccessFetchResponse struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type"`
	Content     string `json:"content"`
	Bytes       int    `json:"bytes"`
	Truncated   bool   `json:"truncated"`
}

// AgentWebAccessService 提供域名精确白名单受控的只读 Web 抓取网关。
type AgentWebAccessService struct {
	plugins *AgentPluginSettingsService
}

// NewAgentWebAccessService 创建只读 Web 访问网关服务实例。
func NewAgentWebAccessService(plugins *AgentPluginSettingsService) *AgentWebAccessService {
	return &AgentWebAccessService{plugins: plugins}
}

type webAccessPolicy struct {
	enabled        bool
	allowedDomains map[string]struct{}
	timeout        time.Duration
	maxBytes       int
}

func (s *AgentWebAccessService) loadPolicy(ctx context.Context) webAccessPolicy {
	p := webAccessPolicy{
		enabled:        false,
		allowedDomains: make(map[string]struct{}),
		timeout:        defaultWebAccessTimeoutMs * time.Millisecond,
		maxBytes:       defaultWebAccessMaxBytes,
	}
	if s == nil || s.plugins == nil {
		return p
	}
	list, err := s.plugins.ListPlugins(ctx)
	if err != nil || list == nil {
		return p
	}
	for _, pv := range list.Plugins {
		if pv.PluginID != AgentPluginIDWebAccess {
			continue
		}
		p.enabled = pv.Enabled
		if rawDomains, ok := pv.Config["allowed_domains"]; ok {
			for _, d := range normalizeWebAccessAllowedDomains(rawDomains) {
				p.allowedDomains[d] = struct{}{}
			}
		}
		if ms, ok := parseConfigPositiveInt(pv.Config["timeout_ms"]); ok {
			if ms < minWebAccessTimeoutMs {
				ms = minWebAccessTimeoutMs
			}
			if ms > maxWebAccessTimeoutMs {
				ms = maxWebAccessTimeoutMs
			}
			p.timeout = time.Duration(ms) * time.Millisecond
		}
		if mb, ok := parseConfigPositiveInt(pv.Config["max_bytes"]); ok {
			if mb < minWebAccessMaxBytes {
				mb = minWebAccessMaxBytes
			}
			if mb > maxWebAccessMaxBytes {
				mb = maxWebAccessMaxBytes
			}
			p.maxBytes = mb
		}
		break
	}
	return p
}

func normalizeWebAccessAllowedDomains(raw any) []string {
	var candidates []string
	switch v := raw.(type) {
	case []string:
		candidates = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				candidates = append(candidates, s)
			}
		}
	case string:
		candidates = strings.Split(v, ",")
	}
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		d := strings.ToLower(strings.TrimSpace(c))
		if d == "" || strings.ContainsAny(d, "*/\\:@?# \t\r\n\x00") {
			continue
		}
		d = strings.Trim(d, "[]")
		if d == "" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func parseConfigPositiveInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, v > 0
	case int64:
		return int(v), v > 0
	case float64:
		iv := int(v)
		return iv, iv > 0
	case string:
		iv, err := strconv.Atoi(strings.TrimSpace(v))
		return iv, err == nil && iv > 0
	default:
		return 0, false
	}
}

func validateWebAccessURL(raw string, allowedDomains map[string]struct{}) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: url 不能为空", ErrWebAccessValidation)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, fmt.Errorf("%w: url 包含控制字符", ErrWebAccessValidation)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: url 无法解析", ErrWebAccessValidation)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: 仅支持 http:// 或 https:// URL", ErrWebAccessValidation)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: 禁止包含 userinfo 凭据的 URL", ErrWebAccessValidation)
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "" {
		return nil, fmt.Errorf("%w: url 缺少有效主机名", ErrWebAccessValidation)
	}
	if _, ok := allowedDomains[host]; !ok {
		return nil, fmt.Errorf("%w: 域名 %q 不在 web-access 精确白名单 allowed_domains 内", ErrWebAccessForbidden, host)
	}
	if isBlockedExternalHost(host) {
		return nil, fmt.Errorf("%w: %w: 禁止访问本机或元数据域名", ErrWebAccessForbidden, errAgentSSRFBlocked)
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := validateAgentDialIP(ip, false, externalMCPLoopbackAllowed()); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrWebAccessForbidden, err)
		}
	}
	u.Fragment = ""
	return u, nil
}

// FetchForScope 基于已验签作用域校验交互式权限（拦截无人值守模式）后执行只读 Web 抓取。
func (s *AgentWebAccessService) FetchForScope(ctx context.Context, scope *AgentExecutionScope, req WebAccessFetchRequest) (*WebAccessFetchResponse, error) {
	if scope != nil && isUnattendedExecutionScope(scope) {
		return nil, fmt.Errorf("%w: 无人值守模式禁止调用只读 Web 访问工具", ErrWebAccessForbidden)
	}
	return s.Fetch(ctx, req)
}

// Fetch 执行受控只读 GET 网页抓取：
// - web-access 插件未启用或 allowed_domains 为空时 fail-closed (403)；
// - 强制精确域名白名单匹配、拨号期 SSRF 检查、逐跳重定向白名单与 SSRF 检查；
// - 仅允许 GET，零 KubeZhiwei 内部请求头，响应体限制 <= 64 KiB 并执行文本脱敏。
func (s *AgentWebAccessService) Fetch(ctx context.Context, req WebAccessFetchRequest) (*WebAccessFetchResponse, error) {
	policy := s.loadPolicy(ctx)
	if !policy.enabled {
		return nil, fmt.Errorf("%w: web-access 插件未启用", ErrWebAccessForbidden)
	}
	if len(policy.allowedDomains) == 0 {
		return nil, fmt.Errorf("%w: allowed_domains 为空，拒绝所有出站 Web 访问", ErrWebAccessForbidden)
	}
	targetURL, err := validateWebAccessURL(req.URL, policy.allowedDomains)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, policy.timeout)
	defer cancel()

	outReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: 构造请求失败", ErrWebAccessGateway)
	}
	stripKubeaOutboundHeaders(outReq.Header)
	outReq.Header.Del("Cookie")
	outReq.Header.Set("User-Agent", "Kubea-WebAccess/1.0")
	outReq.Header.Set("Accept", "text/html, text/plain, application/json, application/xml;q=0.9")

	targetScheme := strings.ToLower(targetURL.Scheme)
	client := &http.Client{
		Transport: newExternalSafeHTTPTransport(policy.timeout),
		Timeout:   policy.timeout,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: 重定向次数超过上限", errAgentRedirectBlocked)
			}
			stripKubeaOutboundHeaders(r.Header)
			r.Header.Del("Cookie")
			if r.URL == nil || r.URL.User != nil {
				return fmt.Errorf("%w: 禁止包含凭据的重定向目标", errAgentRedirectBlocked)
			}
			nextScheme := strings.ToLower(strings.TrimSpace(r.URL.Scheme))
			if nextScheme != "http" && nextScheme != "https" {
				return fmt.Errorf("%w: 不支持的重定向协议 %s", errAgentRedirectBlocked, r.URL.Scheme)
			}
			if targetScheme == "https" && nextScheme != "https" {
				return fmt.Errorf("%w: 禁止 HTTPS 降级重定向", errAgentRedirectBlocked)
			}
			if _, verr := validateWebAccessURL(r.URL.String(), policy.allowedDomains); verr != nil {
				return verr
			}
			return nil
		},
	}
	defer client.CloseIdleConnections()

	resp, err := client.Do(outReq)
	if err != nil {
		var ue *url.Error
		if errors.Is(err, ErrWebAccessForbidden) || errors.Is(err, errAgentSSRFBlocked) || errors.Is(err, errAgentRedirectBlocked) {
			if errors.As(err, &ue) && ue.Err != nil {
				return nil, fmt.Errorf("%w: %v", ErrWebAccessForbidden, ue.Err)
			}
			return nil, fmt.Errorf("%w: %v", ErrWebAccessForbidden, err)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: 抓取超时", ErrWebAccessGateway)
		}
		return nil, fmt.Errorf("%w: 请求远端站点失败", ErrWebAccessGateway)
	}
	defer resp.Body.Close()

	body, rerr := io.ReadAll(io.LimitReader(resp.Body, int64(policy.maxBytes)+1))
	if rerr != nil {
		return nil, fmt.Errorf("%w: 读取响应体失败", ErrWebAccessGateway)
	}
	truncated := false
	if len(body) > policy.maxBytes {
		body = body[:policy.maxBytes]
		truncated = true
	}

	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	sanitized := sanitizeWebAccessText(string(body), ct)
	if len(sanitized) > maxWebAccessMaxBytes {
		sanitized = sanitized[:maxWebAccessMaxBytes]
		truncated = true
	}

	finalURL := targetURL.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &WebAccessFetchResponse{
		URL:         targetURL.String(),
		FinalURL:    finalURL,
		StatusCode:  resp.StatusCode,
		ContentType: ct,
		Content:     sanitized,
		Bytes:       len(sanitized),
		Truncated:   truncated,
	}, nil
}

func sanitizeWebAccessText(raw, contentType string) string {
	text := raw
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") || strings.Contains(strings.ToLower(raw), "<html") {
		text = webScriptTagRe.ReplaceAllString(text, " ")
		text = webStyleTagRe.ReplaceAllString(text, " ")
		text = webHTMLTagRe.ReplaceAllString(text, " ")
		text = html.UnescapeString(text)
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\r' || (r < 0x20 && r != '\n' && r != '\t') {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := webMultiSpace.ReplaceAllString(b.String(), " ")
	cleaned = webMultiLines.ReplaceAllString(cleaned, "\n\n")
	return SanitizeAuditText(strings.TrimSpace(cleaned))
}
