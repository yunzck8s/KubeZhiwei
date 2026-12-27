package service

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ===== 受控只读 HTTP 静态资源/入口探针（严格 Fail-Closed 白名单 + 拨号期防重绑定） =====

const (
	httpProbeMaxBodyBytes      int64 = 2 << 20 // 2 MiB
	httpProbeDefaultSliceBytes       = 4096
	httpProbeMaxSliceBytes           = 6144
	httpProbeSearchMaxLen            = 256
	httpProbeSearchMaxMatches        = 15
	httpProbeSearchContextRune       = 200
	httpProbeMaxRedirects            = 3
)

// 仅限单元测试放行 127.0.0.1/::1 本地回环 mock server，生产恒为 false。
var httpProbeAllowLoopbackForTest bool

var httpProbeBlockedPorts = map[int]bool{
	19090: true, 19191: true, 19192: true, 19443: true,
	6443: true, 2379: true, 2380: true, 10250: true, 10255: true,
	5432: true, 6379: true, 8123: true, 9000: true, 9001: true,
}

var httpProbeResponseHeaderAllowlist = []string{
	"Content-Type",
	"Server",
	"Location",
	"Last-Modified",
	"ETag",
	"Cache-Control",
	"Content-Length",
}

type agentHTTPProbeInput struct {
	Cluster        string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	URL            string `json:"url" jsonschema:"目标 http/https URL（必填，仅放行平台已登记入口/告警域名/授权 Ingress/非系统集群 Service）"`
	Method         string `json:"method,omitempty" jsonschema:"HTTP 方法：GET（默认）或 HEAD"`
	Search         string `json:"search,omitempty" jsonschema:"可选：正则或关键字（最长 256 字符），用于在大型 HTML/JS/JSON 响应中提取最多 15 个上下文片段"`
	Offset         int    `json:"offset,omitempty" jsonschema:"无 search 时正文顺序翻页字节偏移，默认 0"`
	MaxBytes       int    `json:"max_bytes,omitempty" jsonschema:"无 search 时返回最大正文字节数，默认 4096，最大 6144"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"请求超时（秒），默认 5，最大 8"`
	InsecureTLS    bool   `json:"insecure_tls,omitempty" jsonschema:"仅在已过白名单的内网自签 HTTPS 入口报证书错误时设为 true"`
}

func (s *AgentService) registerHTTPProbeTool() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "http_probe_readonly",
		Description: "受控只读 HTTP GET/HEAD 探针（仅放行平台已知网关入口/活跃告警关联入口/授权 Ingress Host/非系统业务 Service DNS，阻断云元数据与敏感端口）。" +
			"排查 404/前端配置错误时用于拉取告警 Referer 页面或静态 JS，配合 search 参数可在大体积 JS 中精准检索控件配置与请求路径。",
	}, s.toolHTTPProbeReadonly)
}

func (s *AgentService) toolHTTPProbeReadonly(ctx context.Context, _ *mcp.CallToolRequest, in agentHTTPProbeInput) (*mcp.CallToolResult, any, error) {
	startedAt := time.Now()
	dec, authErr := authorizeMCPTool(ctx, "http_probe_readonly", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}

	rawURL := strings.TrimSpace(in.URL)
	if rawURL == "" {
		return agentToolError("url 不能为空")
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodHead {
		return agentToolError("仅支持只读 GET 或 HEAD 方法，拒绝 %q", in.Method)
	}
	search := strings.TrimSpace(in.Search)
	if len([]rune(search)) > httpProbeSearchMaxLen {
		return agentToolError("search 长度不能超过 %d 字符", httpProbeSearchMaxLen)
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		return agentToolError("URL 解析失败: %v", err)
	}
	if err := validateHTTPProbeTarget(ctx, dec, parsed); err != nil {
		return agentToolError("%s", err.Error())
	}

	timeoutSec := in.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	if timeoutSec > 8 {
		timeoutSec = 8
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	client := buildHTTPProbeClient(probeCtx, dec, in.InsecureTLS, time.Duration(timeoutSec)*time.Second)
	req, err := http.NewRequestWithContext(probeCtx, method, parsed.String(), nil)
	if err != nil {
		return agentToolError("构造探测请求失败: %v", err)
	}
	req.Header.Set("User-Agent", "Kubea-Agent-Readonly-Probe/1.0")
	req.Header.Set("Accept", "text/html,application/javascript,application/json,text/plain,*/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return agentToolError("HTTP 只读探测失败: %v", err)
	}
	defer resp.Body.Close()

	headers := make(map[string]string)
	for _, h := range httpProbeResponseHeaderAllowlist {
		if v := strings.TrimSpace(resp.Header.Get(h)); v != "" {
			headers[strings.ToLower(h)] = v
		}
	}
	finalURL := parsed.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	payload := map[string]any{
		"url":         rawURL,
		"final_url":   finalURL,
		"method":      method,
		"status_code": resp.StatusCode,
		"headers":     headers,
	}

	if method == http.MethodGet {
		bodyBytes, rErr := io.ReadAll(io.LimitReader(resp.Body, httpProbeMaxBodyBytes+1))
		if rErr != nil {
			return agentToolError("读取 HTTP 响应体失败: %v", rErr)
		}
		bodyTruncated2M := int64(len(bodyBytes)) > httpProbeMaxBodyBytes
		if bodyTruncated2M {
			bodyBytes = bodyBytes[:httpProbeMaxBodyBytes]
		}
		payload["body_bytes"] = len(bodyBytes)
		payload["body_capped_2mb"] = bodyTruncated2M

		ct := resp.Header.Get("Content-Type")
		if !isProbeTextContent(ct, bodyBytes) {
			payload["binary_omitted"] = true
			payload["note"] = fmt.Sprintf("非文本响应 (%s)，已省略正文", ct)
		} else {
			text := string(bodyBytes)
			if search != "" {
				matches, totalMatches := searchProbeTextSnippets(text, search)
				payload["search"] = search
				payload["total_matches"] = totalMatches
				payload["matches"] = matches
			} else {
				offset := in.Offset
				if offset < 0 {
					offset = 0
				}
				maxBytes := in.MaxBytes
				if maxBytes <= 0 {
					maxBytes = httpProbeDefaultSliceBytes
				}
				if maxBytes > httpProbeMaxSliceBytes {
					maxBytes = httpProbeMaxSliceBytes
				}
				slice, nextOffset, hasMore := sliceUTF8ByBytes(text, offset, maxBytes)
				payload["offset"] = offset
				payload["next_offset"] = nextOffset
				payload["has_more"] = hasMore
				payload["body"] = slice
			}
		}
	}

	if s != nil && s.Audit != nil {
		sessionID := ""
		turnID := ""
		sourceIP := ""
		actorType := AuditActorTypeHumanViaAI
		if dec != nil && dec.Scope != nil {
			sessionID = strings.TrimSpace(dec.Scope.SessionID)
			turnID = strings.TrimSpace(dec.Scope.TurnID)
			sourceIP = strings.TrimSpace(dec.Scope.ClientIP)
			if strings.TrimSpace(dec.Scope.SystemKind) != "" {
				actorType = AuditActorTypeSystem
				if sessionID == "" {
					sessionID = "system:" + strings.TrimSpace(dec.Scope.SystemKind)
				}
			}
		}
		if sessionID == "" {
			sessionID = "mcp-http-probe"
		}
		dur := time.Since(startedAt).Milliseconds()
		s.Audit.Append(AgentAuditEntry{
			UserID:     dec.UserID,
			Actor:      dec.Actor,
			ActorType:  actorType,
			ViaAgent:   true,
			SessionID:  sessionID,
			TurnID:     turnID,
			ToolUseID:  MCPToolUseIDFromContext(ctx),
			SourceIP:   sourceIP,
			Cluster:    dec.EffCluster,
			TargetKind: "HTTP",
			TargetName: finalURL,
			ToolName:   "mcp__kubea__http_probe_readonly",
			ToolInput: map[string]any{
				"url":         rawURL,
				"final_url":   finalURL,
				"method":      method,
				"status_code": resp.StatusCode,
			},
			DurationMs: &dur,
		})
	}

	return s.toolResult(payload)
}

func buildHTTPProbeClient(ctx context.Context, dec *mcpAuthzDecision, insecureTLS bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 15 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			return validateHTTPProbeDialIP(net.ParseIP(strings.Trim(host, "[]")))
		},
	}
	var tlsCfg *tls.Config
	if insecureTLS {
		tlsCfg = &tls.Config{InsecureSkipVerify: true}
	}
	tr := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSClientConfig:     tlsCfg,
		TLSHandshakeTimeout: 5 * time.Second,
		DisableKeepAlives:   true,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		Jar:       nil,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= httpProbeMaxRedirects {
				return fmt.Errorf("重定向次数超过限制 (%d)", httpProbeMaxRedirects)
			}
			if err := validateHTTPProbeTarget(ctx, dec, req.URL); err != nil {
				return fmt.Errorf("重定向目标被安全策略拦截: %w", err)
			}
			return nil
		},
	}
}

func validateHTTPProbeTarget(ctx context.Context, dec *mcpAuthzDecision, u *url.URL) error {
	if u == nil {
		return errors.New("无效 URL")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("安全策略拦截：仅支持 http/https 协议，拒绝 %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("安全策略拦截：禁止在 URL 中携带 userinfo 凭据")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("无效 URL：缺少主机名")
	}
	port := 80
	if scheme == "https" {
		port = 443
	}
	if pStr := strings.TrimSpace(u.Port()); pStr != "" {
		p, err := strconv.Atoi(pStr)
		if err != nil || p <= 0 || p > 65535 {
			return fmt.Errorf("无效端口号 %q", pStr)
		}
		port = p
	}
	if httpProbeBlockedPorts[port] {
		return fmt.Errorf("安全策略拦截：禁止探测平台/基础设施敏感端口 %d", port)
	}
	if err := validateHTTPProbeHostBlocklist(host); err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := validateHTTPProbeDialIP(ip); err != nil {
			return err
		}
	}
	if !isHTTPProbeHostAllowlisted(ctx, dec, host) {
		return fmt.Errorf("安全策略拦截：目标主机 %q 不在平台已知入口/活跃告警/授权 Ingress/非系统 Service 白名单内", host)
	}
	return nil
}

func validateHTTPProbeHostBlocklist(host string) error {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		h == "metadata" || h == "metadata.google.internal" ||
		h == "kubea" || strings.HasPrefix(h, "kubea.") || strings.HasPrefix(h, "kubea-") {
		return fmt.Errorf("安全策略拦截：禁止探测保留主机名 %q", host)
	}
	return nil
}

func validateHTTPProbeDialIP(ip net.IP) error {
	if ip == nil {
		return errors.New("安全策略拦截：无法解析目标 IP")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() {
		if httpProbeAllowLoopbackForTest {
			return nil
		}
		return fmt.Errorf("安全策略拦截：禁止探测回环地址 %s", ip.String())
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return fmt.Errorf("安全策略拦截：禁止探测链路本地/元数据/组播/未指定地址 %s", ip.String())
	}
	// AWS/GCP/阿里云 IPv6 元数据地址 fd00:ec2::254 及阿里云 ECS 元数据 IPv4 地址 100.100.100.200
	if strings.EqualFold(ip.String(), "fd00:ec2::254") || ip.String() == "100.100.100.200" {
		return fmt.Errorf("安全策略拦截：禁止探测云元数据地址 %s", ip.String())
	}
	return nil
}

func isHTTPProbeHostAllowlisted(ctx context.Context, dec *mcpAuthzDecision, host string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	allowSLAMeta := dec == nil || dec.IsSuperAdmin || dec.isSystem()
	if !allowSLAMeta && dec != nil {
		def := NormalizeClusterForRBAC("")
		if (def == "" || dec.EffCluster == "" || SameRBACCluster(dec.EffCluster, def)) &&
			PrincipalHasClusterPerm(dec.Principal, dec.EffCluster, "monitor.sla.read") {
			allowSLAMeta = true
		}
	}

	// 1. 平台已知 SLA / 监控域名白名单与 ClickHouse 已采集入口
	if allowSLAMeta {
		if cfg := config.GetWebhookConfig(); cfg != nil {
			for _, pat := range cfg.Monitor.DomainAllowlist {
				if matchAllowlistDomain(host, pat) {
					return true
				}
			}
		}
		if ch := GetClickHouse(); ch != nil {
			if ch.config != nil {
				for _, pat := range ch.config.Monitor.DomainAllowlist {
					if matchAllowlistDomain(host, pat) {
						return true
					}
				}
			}
			dCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			domains, err := ch.GetMonitorDomainsContext(dCtx)
			cancel()
			if err == nil {
				for _, d := range domains {
					if strings.EqualFold(extractHostnameFromEntry(d), host) {
						return true
					}
				}
			}
		}
	}

	// 2. 当前可见活跃告警里提取的入口/域名/IP
	if AlertPipe != nil {
		alerts := AlertPipe.ActiveAlerts()
		if dec != nil {
			alerts = dec.FilterAlerts(alerts)
		}
		for _, a := range alerts {
			for _, candidate := range []string{a.Labels["instance"], a.Labels["domain"], a.Annotations["interface_url"]} {
				if h := extractHostnameFromEntry(candidate); h != "" && strings.EqualFold(h, host) {
					return true
				}
			}
			for _, ent := range strings.FieldsFunc(a.Annotations["entrances"], func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
				if h := extractHostnameFromEntry(ent); h != "" && strings.EqualFold(h, host) {
					return true
				}
			}
		}
	}

	// 3. 集群内部非系统业务 Service DNS（仅当操作默认集群/本集群时）
	if svc, ns, ok := parseClusterServiceDNS(host); ok {
		def := NormalizeClusterForRBAC("")
		sameDefault := dec == nil || dec.EffCluster == "" || def == "" || SameRBACCluster(dec.EffCluster, def)
		if sameDefault && !IsSystemProtectedNamespace(ns) && !strings.HasPrefix(strings.ToLower(svc), "kubea") {
			if dec == nil || dec.IsSuperAdmin || dec.isSystem() ||
				dec.CanNamespacePerm(ns, "service.read") || dec.CanNamespacePerm(ns, "pod.read") {
				return true
			}
		}
	}

	// 4. 目标集群授权命名空间 Ingress Host
	if dec != nil {
		if client, err := dec.k8sClient(); err == nil && client != nil {
			iCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			ings, lErr := client.NetworkingV1().Ingresses("").List(iCtx, metav1.ListOptions{})
			cancel()
			if lErr == nil {
				for _, ing := range ings.Items {
					if !dec.IsSuperAdmin && !dec.isSystem() && !dec.CanNamespacePerm(ing.Namespace, "service.read") {
						continue
					}
					for _, rule := range ing.Spec.Rules {
						if h := extractHostnameFromEntry(rule.Host); h != "" && strings.EqualFold(h, host) {
							return true
						}
					}
				}
			}
		}
	}

	return false
}

func matchAllowlistDomain(host, pattern string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" || strings.Contains(p, "*") {
		return false
	}
	if strings.EqualFold(host, p) {
		return true
	}
	return strings.HasSuffix(host, "."+p)
}

func extractHostnameFromEntry(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return strings.ToLower(strings.TrimSpace(u.Hostname()))
		}
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), "[]"))
}

func parseClusterServiceDNS(host string) (svc, ns string, ok bool) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	h = strings.TrimSuffix(h, ".cluster.local")
	if !strings.HasSuffix(h, ".svc") {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(h, ".svc"), ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func isProbeTextContent(contentType string, sample []byte) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	if ct != "" {
		if strings.HasPrefix(ct, "text/") ||
			strings.Contains(ct, "javascript") ||
			strings.Contains(ct, "ecmascript") ||
			ct == "application/json" ||
			ct == "application/xml" ||
			ct == "application/xhtml+xml" ||
			ct == "application/yaml" ||
			ct == "application/x-yaml" {
			return true
		}
		return false
	}
	if len(sample) == 0 {
		return true
	}
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if !utf8.Valid(sample) {
		return false
	}
	printable := 0
	total := 0
	for _, r := range string(sample) {
		total++
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsPrint(r) {
			printable++
		}
	}
	return total > 0 && printable*100/total >= 85
}

type probeMatchSnippet struct {
	Offset  int    `json:"offset"`
	Match   string `json:"match"`
	Snippet string `json:"snippet"`
}

func searchProbeTextSnippets(text, pattern string) ([]probeMatchSnippet, int) {
	re, err := regexp.Compile("(?i)(?:" + pattern + ")")
	if err != nil {
		re = regexp.MustCompile("(?i)" + regexp.QuoteMeta(pattern))
	}
	locs := re.FindAllStringIndex(text, 200)
	total := len(locs)
	if total == 0 {
		return []probeMatchSnippet{}, 0
	}
	runes := []rune(text)
	// 建立字节偏移到 rune 下标映射（仅扫一遍）
	byteToRune := make([]int, len(text)+1)
	rIdx := 0
	for bIdx := range text {
		byteToRune[bIdx] = rIdx
		rIdx++
	}
	byteToRune[len(text)] = len(runes)

	out := make([]probeMatchSnippet, 0, httpProbeSearchMaxMatches)
	lastEndRune := -1
	for _, loc := range locs {
		if len(out) >= httpProbeSearchMaxMatches {
			break
		}
		sRune := byteToRune[loc[0]]
		eRune := byteToRune[loc[1]]
		winStart := sRune - httpProbeSearchContextRune
		if winStart < 0 {
			winStart = 0
		}
		winEnd := eRune + httpProbeSearchContextRune
		if winEnd > len(runes) {
			winEnd = len(runes)
		}
		if winStart < lastEndRune {
			continue
		}
		lastEndRune = winEnd
		out = append(out, probeMatchSnippet{
			Offset:  loc[0],
			Match:   text[loc[0]:loc[1]],
			Snippet: string(runes[winStart:winEnd]),
		})
	}
	return out, total
}

func sliceUTF8ByBytes(text string, offset, maxBytes int) (slice string, nextOffset int, hasMore bool) {
	if offset >= len(text) {
		return "", len(text), false
	}
	for offset < len(text) && (text[offset]&0xC0) == 0x80 {
		offset++
	}
	end := offset + maxBytes
	if end >= len(text) {
		return text[offset:], len(text), false
	}
	for end > offset && (text[end]&0xC0) == 0x80 {
		end--
	}
	return text[offset:end], end, true
}
