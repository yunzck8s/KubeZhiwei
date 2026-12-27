package service

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	// AgentPluginIDCodemode P4 代码模式批量只读编排插件 ID。
	AgentPluginIDCodemode = "codemode"
	// AgentPluginIDExternalMCP P4 受管外部 MCP 服务器注册与 SSRF 出站网关插件 ID。
	AgentPluginIDExternalMCP = "external-mcp"
	// AgentPluginIDExtCompat P4 扩展兼容隔离层插件 ID。
	AgentPluginIDExtCompat = "ext-compat"
	// AgentPluginIDWebAccess P4 可选只读 Web 访问网关插件 ID。
	AgentPluginIDWebAccess = "web-access"
)

// p4BuiltinAgentPluginCatalog 返回 P4 阶段的内置插件目录元数据。
func p4BuiltinAgentPluginCatalog() []AgentPluginMeta {
	return []AgentPluginMeta{
		{
			PluginID:          AgentPluginIDCodemode,
			DisplayName:       "代码模式工具编排 (Codemode)",
			Description:       "允许在受限只读沙箱内组合多次只读工具查询以减少往返开销。",
			Category:          "tools",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"max_code_bytes", "timeout_ms", "max_tool_calls"},
		},
		{
			PluginID:          AgentPluginIDExternalMCP,
			DisplayName:       "受管外部 MCP 网关",
			Description:       "接入管理员登记的外部 MCP 服务器，统一经 Go 拨号期 SSRF 防护网关代理并剥离内部凭证头。",
			Category:          "tools",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"max_servers", "max_invoke_timeout_ms", "default_direct_tools_mode"},
		},
		{
			PluginID:          AgentPluginIDExtCompat,
			DisplayName:       "扩展兼容层 (Ext-Compat)",
			Description:       "隔离兼容外部扩展描述规范，按受控策略加载适配逻辑。",
			Category:          "extensions",
			DefaultEnabled:    true,
			UserVisible:       false,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"allow_legacy_skills", "strict_sandbox"},
		},
		{
			PluginID:          AgentPluginIDWebAccess,
			DisplayName:       "只读 Web 访问网关",
			Description:       "仅允许对 allowed_domains 精确白名单域名发起只读 GET 抓取，强制执行 SSRF 防护、逐跳重定向校验与 64 KiB 文本脱敏裁剪。",
			Category:          "tools",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"allowed_domains", "timeout_ms", "max_bytes"},
		},
	}
}

func validateExternalEndpointURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: endpoint_url 不能为空", ErrExternalMCPValidation)
	}
	if strings.ContainsAny(trimmed, "{}\r\n\x00") {
		return nil, fmt.Errorf("%w: endpoint_url 包含非法字符或占位符", ErrExternalMCPValidation)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: endpoint_url 无法解析", ErrExternalMCPValidation)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: endpoint_url 仅支持 http:// 或 https://", ErrExternalMCPValidation)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: endpoint_url 禁止携带 userinfo 凭据", ErrExternalMCPValidation)
	}
	if u.Fragment != "" {
		return nil, fmt.Errorf("%w: endpoint_url 禁止包含锚点 #", ErrExternalMCPValidation)
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "" {
		return nil, fmt.Errorf("%w: endpoint_url 缺少有效主机名", ErrExternalMCPValidation)
	}
	if isBlockedExternalHost(host) {
		return nil, fmt.Errorf("%w: %w: 禁止访问本机或元数据域名 %s", ErrExternalMCPValidation, errAgentSSRFBlocked, host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := validateAgentDialIP(ip, false, externalMCPLoopbackAllowed()); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrExternalMCPValidation, err)
		}
	}
	return u, nil
}

func validateExternalMCPTransport(transport, endpointURL, commandTemplateID string) (string, string, string, error) {
	t := strings.ToLower(strings.TrimSpace(transport))
	ep := strings.TrimSpace(endpointURL)
	tpl := strings.TrimSpace(commandTemplateID)
	switch t {
	case ExternalMCPTransportStreamableHTTP, ExternalMCPTransportSSE:
		if tpl != "" {
			return "", "", "", fmt.Errorf("%w: %s 传输不允许设置 command_template_id", ErrExternalMCPValidation, t)
		}
		u, err := validateExternalEndpointURL(ep)
		if err != nil {
			return "", "", "", err
		}
		return t, u.String(), "", nil
	case ExternalMCPTransportStdio:
		if ep != "" {
			return "", "", "", fmt.Errorf("%w: stdio 传输不允许设置 endpoint_url", ErrExternalMCPValidation)
		}
		if tpl == "" || strings.ContainsAny(tpl, externalMCPStdioMetaChars) || strings.Contains(tpl, "/") {
			return "", "", "", fmt.Errorf("%w: stdio 仅允许白名单 command_template_id，禁止任意命令或元字符", ErrExternalMCPValidation)
		}
		if _, ok := AllowedExternalMCPStdioTemplates[tpl]; !ok {
			return "", "", "", fmt.Errorf("%w: 未在白名单内的 stdio command_template_id: %q", ErrExternalMCPValidation, tpl)
		}
		return t, "", tpl, nil
	default:
		return "", "", "", fmt.Errorf("%w: transport 仅支持 streamable_http|sse|stdio", ErrExternalMCPValidation)
	}
}

func validateExternalMCPDirectToolsMode(mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return ExternalMCPDirectToolsSearch, nil
	}
	switch m {
	case ExternalMCPDirectToolsSearch, ExternalMCPDirectToolsFalse, ExternalMCPDirectToolsAllowlist, ExternalMCPDirectToolsTrue:
		return m, nil
	default:
		return "", fmt.Errorf("%w: direct_tools_mode 仅支持 search|false|allowlist|true", ErrExternalMCPValidation)
	}
}

func validateExternalMCPAuthHeaderName(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "Authorization", nil
	}
	if !externalMCPHeaderNameRegex.MatchString(h) {
		return "", fmt.Errorf("%w: auth_header_name 格式无效", ErrExternalMCPValidation)
	}
	if forbiddenExternalMCPAuthHeaders[strings.ToLower(h)] {
		return "", fmt.Errorf("%w: auth_header_name 不允许使用保留或内部请求头 %q", ErrExternalMCPValidation, h)
	}
	return h, nil
}

func normalizeExternalMCPSHA256(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !externalMCPSHA256Regex.MatchString(s) {
		return "", fmt.Errorf("%w: catalog_schema_sha256 必须为空或 64 位十六进制 SHA-256", ErrExternalMCPValidation)
	}
	return strings.ToLower(s), nil
}

func normalizeExternalMCPStringList(items []string, field string) ([]string, error) {
	if len(items) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if len(v) > 256 || strings.ContainsAny(v, "\r\n\x00") {
			return nil, fmt.Errorf("%w: %s 包含非法或过长条目", ErrExternalMCPValidation, field)
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
		if len(out) > maxExternalMCPListItems {
			return nil, fmt.Errorf("%w: %s 条目数量不能超过 %d", ErrExternalMCPValidation, field, maxExternalMCPListItems)
		}
	}
	return out, nil
}

func marshalStringListJSON(items []string) json.RawMessage {
	if len(items) == 0 {
		return json.RawMessage("[]")
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return json.RawMessage("[]")
	}
	return json.RawMessage(raw)
}

func unmarshalStringListJSON(raw json.RawMessage) []string {
	var out []string
	if len(raw) == 0 || json.Unmarshal(raw, &out) != nil || out == nil {
		return []string{}
	}
	return out
}

func applyOptionalStringList(dst *json.RawMessage, src *[]string, field string) error {
	if src == nil {
		return nil
	}
	norm, err := normalizeExternalMCPStringList(*src, field)
	if err != nil {
		return err
	}
	*dst = marshalStringListJSON(norm)
	return nil
}

func normalizeExternalMCPIdleTimeout(sec int) (int, error) {
	if sec == 0 {
		return defaultExternalMCPIdleSec, nil
	}
	if sec < minExternalMCPIdleSec || sec > maxExternalMCPIdleSec {
		return 0, fmt.Errorf("%w: idle_timeout_sec 须在 %d..%d 秒之间", ErrExternalMCPValidation, minExternalMCPIdleSec, maxExternalMCPIdleSec)
	}
	return sec, nil
}

func generateExternalMCPID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "emcp-" + hex.EncodeToString(b[:])
}
