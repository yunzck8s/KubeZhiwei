package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	kubeaSpecPrefix = "# kubea-spec: "
	kubeaHashPrefix = "# kubea-sha256: "
)

var (
	validLocationModifiers = map[string]bool{"": true, "=": true, "^~": true, "~": true, "~*": true}
	validLocationTargets   = map[string]bool{"upstream": true, "proxy_url": true, "return": true}
	validServiceTypes      = map[string]bool{"": true, "ClusterIP": true, "NodePort": true, "LoadBalancer": true}
	reDNS1123Subdomain     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	reNginxSiteName        = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// UnmarshalJSON 解析 JSON 字符串或数字为 FlexString。
func (f *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*f = FlexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err == nil {
		*f = FlexString(n.String())
		return nil
	}
	return json.Unmarshal(data, &s)
}

type managedSiteSpec struct {
	ForceHTTPSRedirect    bool                `json:"force_https_redirect,omitempty"`
	HSTSEnabled           bool                `json:"hsts_enabled,omitempty"`
	HSTSMaxAge            int                 `json:"hsts_max_age,omitempty"`
	HSTSIncludeSubdomains bool                `json:"hsts_include_subdomains,omitempty"`
	Locations             []NginxLocationRule `json:"locations"`
}

// CoalesceHelmValues 按 Helm v3 语义合并 chart 默认值与用户覆盖（nil 显式删除默认键，保留 false/0/""）。
func CoalesceHelmValues(defaults, overrides map[string]interface{}) map[string]interface{} {
	base := deepCopyValuesMap(defaults)
	applyHelmOverrideLayer(base, overrides)
	return base
}

func deepCopyValuesMap(src map[string]interface{}) map[string]interface{} {
	if len(src) == 0 {
		return map[string]interface{}{}
	}
	b, err := json.Marshal(src)
	if err != nil {
		return map[string]interface{}{}
	}
	var out map[string]interface{}
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return map[string]interface{}{}
	}
	return out
}

func applyHelmOverrideLayer(dst, src map[string]interface{}) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if sm, ok := v.(map[string]interface{}); ok {
			if dm, ok2 := dst[k].(map[string]interface{}); ok2 {
				applyHelmOverrideLayer(dm, sm)
				continue
			}
			copied := map[string]interface{}{}
			applyHelmOverrideLayer(copied, sm)
			dst[k] = copied
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			dst[k] = v
			continue
		}
		var cloned interface{}
		if json.Unmarshal(b, &cloned) == nil {
			dst[k] = cloned
		} else {
			dst[k] = v
		}
	}
}

// DecodeNginxGatewayConfig 将合并后的 nginx-proxy values 解析为结构化配置模型。
func DecodeNginxGatewayConfig(effective map[string]interface{}) NginxGatewayConfigSpec {
	var spec NginxGatewayConfigSpec
	spec.Params.ServiceType = firstNonEmpty(readStringPath(effective, "service", "type"), "ClusterIP")
	spec.Params.HealthPort = readIntPath(effective, "healthPort")
	if spec.Params.HealthPort <= 0 {
		spec.Params.HealthPort = 8080
	}

	sitesMap := readMapPath(effective, "sites")
	spec.Sites = make([]NginxSiteConfig, 0, len(sitesMap))
	for _, name := range sortedMapKeys(sitesMap) {
		rawSite, ok := sitesMap[name].(map[string]interface{})
		if !ok || rawSite == nil {
			continue
		}
		rawExtra := readStringPath(rawSite, "extraConfig")
		managed, custom, drifted := parseManagedExtraConfig(rawExtra)
		site := NginxSiteConfig{
			Name: name, Enabled: readBoolPath(rawSite, true, "enabled"), DefaultLocations: readBoolPath(rawSite, true, "defaultLocations"),
			HTTP: decodeSitePort(readMapPath(rawSite, "http"), false), HTTPS: decodeSitePort(readMapPath(rawSite, "https"), true),
			ForceHTTPSRedirect: managed.ForceHTTPSRedirect, HSTSEnabled: managed.HSTSEnabled,
			HSTSMaxAge: managed.HSTSMaxAge, HSTSIncludeSubdomains: managed.HSTSIncludeSubdomains,
			Locations: nonNilLocations(managed.Locations), CustomExtraConfig: custom, RawExtraConfig: rawExtra, ManagedBlockDrifted: drifted,
		}
		if sn := readStringSlicePath(rawSite, "serverNames"); len(sn) > 0 {
			site.ServerNames = sn
		}
		spec.Sites = append(spec.Sites, site)
	}

	defUp := readMapPath(effective, "upstreamDefaults")
	defPort := readIntPath(defUp, "port")
	if defPort <= 0 {
		defPort = 80
	}
	defKA := readMapPath(defUp, "keepalive")

	upMap := readMapPath(effective, "upstreams")
	spec.Upstreams = make([]NginxUpstreamConfig, 0, len(upMap))
	for _, name := range sortedMapKeys(upMap) {
		rawUp, ok := upMap[name].(map[string]interface{})
		if !ok || rawUp == nil {
			continue
		}
		port := readIntPath(rawUp, "port")
		if port <= 0 {
			port = defPort
		}
		maxFails := readIntPath(rawUp, "maxFails")
		if _, hasMF := rawUp["maxFails"]; !hasMF && maxFails == 0 {
			maxFails = readIntPath(defUp, "maxFails")
		}
		up := NginxUpstreamConfig{
			Name: name, Service: readStringPath(rawUp, "service"), Namespace: readStringPath(rawUp, "namespace"),
			Port: port, Selector: formatSelectorString(rawUp["selector"]),
			ZoneSize:    firstNonEmpty(readStringPath(rawUp, "zoneSize"), readStringPath(defUp, "zoneSize")),
			LBMethod:    firstNonEmpty(readStringPath(rawUp, "lbMethod"), readStringPath(defUp, "lbMethod")),
			MaxFails:    maxFails,
			FailTimeout: firstNonEmpty(readStringPath(rawUp, "failTimeout"), readStringPath(defUp, "failTimeout")),
		}
		ka := readMapPath(rawUp, "keepalive")
		if len(ka) == 0 {
			ka = defKA
		}
		if len(ka) > 0 {
			up.Keepalive = &NginxUpstreamKeepalive{Connections: readIntPath(ka, "connections"), Requests: readIntPath(ka, "requests"), Timeout: readStringPath(ka, "timeout")}
		}
		spec.Upstreams = append(spec.Upstreams, up)
	}

	syncGlobalParams(nil, effective, &spec.Params, false)
	normalizeNginxGatewayConfigSpec(&spec)
	return spec
}

func decodeSitePort(m map[string]interface{}, isHTTPS bool) NginxSiteEndpointPort {
	out := NginxSiteEndpointPort{Enabled: readBoolPath(m, false, "enabled"), Port: readIntPath(m, "port"), NodePort: readIntPath(m, "nodePort")}
	if isHTTPS {
		out.SecretName = readStringPath(m, "secretName")
	}
	return out
}

// ValidateNginxDirectiveValue 校验单值指令不包含换行、分号、花括号或注释符，防止 Nginx 配置注入。
func ValidateNginxDirectiveValue(field, val string) error {
	if strings.ContainsAny(val, "\r\n;{}#") {
		return fmt.Errorf("%w: 字段 %s 包含非法 Nginx 控制字符 (\\r, \\n, ;, {, }, #)", ErrBadRequest, field)
	}
	return nil
}

func validateSingleTokenDirective(field, val string) error {
	if err := ValidateNginxDirectiveValue(field, val); err != nil {
		return err
	}
	if strings.ContainsAny(val, " \t\"'") {
		return fmt.Errorf("%w: 字段 %s 不允许包含空白或引号", ErrBadRequest, field)
	}
	return nil
}

func containsManagedMarkers(raw string) bool {
	for _, marker := range []string{nginxGatewayManagedBeginLine, nginxGatewayManagedEndLine, kubeaSpecPrefix, kubeaHashPrefix} {
		if strings.Contains(raw, marker) {
			return true
		}
	}
	return false
}

func validateDNS1123Subdomain(field, val string) error {
	trimmed := strings.TrimSpace(val)
	if len(trimmed) > 253 || !reDNS1123Subdomain.MatchString(trimmed) {
		return fmt.Errorf("%w: 字段 %s=%q 不符合 Kubernetes DNS-1123 命名规范", ErrBadRequest, field, val)
	}
	return nil
}

func validatePortRange(field string, port int, allowZero bool) error {
	if allowZero && port == 0 {
		return nil
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("%w: %s=%d 必须在 [1, 65535] 范围内", ErrBadRequest, field, port)
	}
	return nil
}

func validateNodePortRange(field string, np int) error {
	if np == 0 {
		return nil
	}
	if np < 30000 || np > 32767 {
		return fmt.Errorf("%w: %s=%d 必须为 0 或在 [30000, 32767] 范围内", ErrBadRequest, field, np)
	}
	return nil
}

// ValidateStructuredConfigSpec 校验结构化站点、Location、Upstream、全局参数与注入边界。
func ValidateStructuredConfigSpec(spec *NginxGatewayConfigSpec) error {
	if spec == nil {
		return fmt.Errorf("%w: config 不能为空", ErrBadRequest)
	}
	if err := validatePortRange("params.health_port", spec.Params.HealthPort, true); err != nil {
		return err
	}
	if !validServiceTypes[strings.TrimSpace(spec.Params.ServiceType)] {
		return fmt.Errorf("%w: params.service_type=%q 非法", ErrBadRequest, spec.Params.ServiceType)
	}
	for _, s := range spec.Sites {
		if strings.TrimSpace(s.Name) == "" || !reNginxSiteName.MatchString(strings.TrimSpace(s.Name)) {
			return fmt.Errorf("%w: site.name=%q 不能为空且仅支持字母、数字、- 与 _", ErrBadRequest, s.Name)
		}
		if s.Enabled && s.HTTP.Enabled {
			if err := validatePortRange("site."+s.Name+".http.port", s.HTTP.Port, false); err != nil {
				return err
			}
			if err := validateNodePortRange("site."+s.Name+".http.node_port", s.HTTP.NodePort); err != nil {
				return err
			}
		}
		if s.Enabled && s.HTTPS.Enabled {
			if err := validatePortRange("site."+s.Name+".https.port", s.HTTPS.Port, false); err != nil {
				return err
			}
			if err := validateNodePortRange("site."+s.Name+".https.node_port", s.HTTPS.NodePort); err != nil {
				return err
			}
		}
		if sn := strings.TrimSpace(s.HTTPS.SecretName); sn != "" {
			if err := validateDNS1123Subdomain("site.https.secret_name", sn); err != nil {
				return err
			}
		}
		for _, srvName := range s.ServerNames {
			if err := validateSingleTokenDirective("site.server_names", srvName); err != nil {
				return err
			}
		}
		if containsManagedMarkers(s.CustomExtraConfig) {
			return fmt.Errorf("%w: custom_extra_config 禁止包含 kubea-managed 标记", ErrBadRequest)
		}
		for idx, loc := range s.Locations {
			if err := validateLocationRule(s.Name, idx, loc); err != nil {
				return err
			}
		}
	}
	for _, u := range spec.Upstreams {
		if strings.TrimSpace(u.Name) == "" || strings.TrimSpace(u.Service) == "" || strings.TrimSpace(u.Namespace) == "" || u.Port <= 0 || u.Port > 65535 {
			return fmt.Errorf("%w: upstream %q 的 name/service/namespace/port 无效", ErrBadRequest, u.Name)
		}
		for _, pair := range [][2]string{{"upstream.name", u.Name}, {"upstream.service", u.Service}, {"upstream.namespace", u.Namespace}} {
			if err := validateSingleTokenDirective(pair[0], pair[1]); err != nil {
				return err
			}
		}
		if err := validateDNS1123Subdomain("upstream.service", u.Service); err != nil {
			return err
		}
		if err := validateDNS1123Subdomain("upstream.namespace", u.Namespace); err != nil {
			return err
		}
		for k, v := range map[string]string{"upstream.zone_size": u.ZoneSize, "upstream.lb_method": u.LBMethod, "upstream.fail_timeout": u.FailTimeout} {
			if err := ValidateNginxDirectiveValue(k, v); err != nil {
				return err
			}
		}
		if u.Keepalive != nil {
			if err := ValidateNginxDirectiveValue("upstream.keepalive.timeout", u.Keepalive.Timeout); err != nil {
				return err
			}
		}
	}
	if err := validateGlobalParams(&spec.Params); err != nil {
		return err
	}
	return nil
}

func validateGlobalParams(p *NginxGlobalParams) error {
	if p == nil {
		return nil
	}
	singleTokens := [][2]string{
		{"params.worker.processes", string(p.Worker.Processes)},
		{"params.worker.shutdown_timeout", p.Worker.ShutdownTimeout},
		{"params.client.max_body_size", p.Client.MaxBodySize},
		{"params.client.header_buffer_size", p.Client.HeaderBufferSize},
		{"params.client.body_timeout", p.Client.BodyTimeout},
		{"params.client.header_timeout", p.Client.HeaderTimeout},
		{"params.client.keepalive_timeout", p.Client.KeepaliveTimeout},
		{"params.proxy.connect_timeout", p.Proxy.ConnectTimeout},
		{"params.proxy.send_timeout", p.Proxy.SendTimeout},
		{"params.proxy.read_timeout", p.Proxy.ReadTimeout},
		{"params.proxy.buffer_size", p.Proxy.BufferSize},
		{"params.open_file_cache.inactive", p.OpenFileCache.Inactive},
		{"params.open_file_cache.valid", p.OpenFileCache.Valid},
		{"params.access_log.path", p.AccessLog.Path},
		{"params.error_log.path", p.ErrorLog.Path},
		{"params.error_log.level", p.ErrorLog.Level},
		{"params.resolver.valid", p.Resolver.Valid},
		{"params.resolver.timeout", p.Resolver.Timeout},
		{"params.otel.endpoint", p.Otel.Endpoint},
		{"params.otel.service_name", p.Otel.ServiceName},
		{"params.upstream_defaults.zone_size", p.UpstreamDefaults.ZoneSize},
		{"params.upstream_defaults.fail_timeout", p.UpstreamDefaults.FailTimeout},
		{"params.upstream_defaults.keepalive_timeout", p.UpstreamDefaults.KeepaliveTimeout},
		{"params.resources_nginx.requests_cpu", p.ResourcesNginx.RequestsCPU},
		{"params.resources_nginx.requests_memory", p.ResourcesNginx.RequestsMemory},
		{"params.resources_nginx.limits_cpu", p.ResourcesNginx.LimitsCPU},
		{"params.resources_nginx.limits_memory", p.ResourcesNginx.LimitsMemory},
	}
	for _, pair := range singleTokens {
		if strings.TrimSpace(pair[1]) != "" {
			if err := validateSingleTokenDirective(pair[0], pair[1]); err != nil {
				return err
			}
		}
	}
	multiTokens := [][2]string{
		{"params.client.large_client_header_buffers", p.Client.LargeClientHeaderBuffers},
		{"params.proxy.buffers", p.Proxy.Buffers},
		{"params.proxy.busy_buffers_size", p.Proxy.BusyBuffersSize},
		{"params.proxy.next_upstream", p.Proxy.NextUpstream},
		{"params.gzip.types", p.Gzip.Types},
		{"params.ssl.protocols", p.SSL.Protocols},
		{"params.ssl.ciphers", p.SSL.Ciphers},
		{"params.ssl.session_cache", p.SSL.SessionCache},
		{"params.ssl.session_timeout", p.SSL.SessionTimeout},
		{"params.access_log.format", p.AccessLog.Format},
	}
	for _, pair := range multiTokens {
		if err := ValidateNginxDirectiveValue(pair[0], pair[1]); err != nil {
			return err
		}
	}
	for _, addr := range p.Resolver.Addresses {
		if err := validateSingleTokenDirective("params.resolver.addresses", addr); err != nil {
			return err
		}
	}
	return nil
}

func validateLocationRule(siteName string, idx int, loc NginxLocationRule) error {
	if !validLocationModifiers[loc.Modifier] {
		return fmt.Errorf("%w: 站点 %s 第 %d 条规则 modifier=%q 非法", ErrBadRequest, siteName, idx+1, loc.Modifier)
	}
	if strings.TrimSpace(loc.Path) == "" {
		return fmt.Errorf("%w: 站点 %s 第 %d 条规则 path 不能为空", ErrBadRequest, siteName, idx+1)
	}
	if !validLocationTargets[loc.TargetType] {
		return fmt.Errorf("%w: 站点 %s 第 %d 条规则 target_type=%q 非法", ErrBadRequest, siteName, idx+1, loc.TargetType)
	}
	switch loc.TargetType {
	case "upstream":
		if strings.TrimSpace(loc.UpstreamName) == "" {
			return fmt.Errorf("%w: 站点 %s 第 %d 条规则缺少 upstream_name", ErrBadRequest, siteName, idx+1)
		}
	case "proxy_url":
		if strings.TrimSpace(loc.ProxyURL) == "" {
			return fmt.Errorf("%w: 站点 %s 第 %d 条规则缺少 proxy_url", ErrBadRequest, siteName, idx+1)
		}
	case "return":
		if loc.ReturnCode < 100 || loc.ReturnCode > 599 {
			return fmt.Errorf("%w: 站点 %s 第 %d 条规则 return_code=%d 必须在 [100,599]", ErrBadRequest, siteName, idx+1, loc.ReturnCode)
		}
	}
	for _, pair := range [][2]string{
		{"path", loc.Path}, {"upstream_name", loc.UpstreamName}, {"proxy_url", loc.ProxyURL}, {"proxy_pass_path", loc.ProxyPassPath},
		{"client_max_body_size", loc.ClientMaxBodySize}, {"proxy_read_timeout", loc.ProxyReadTimeout},
		{"proxy_connect_timeout", loc.ProxyConnectTimeout}, {"proxy_send_timeout", loc.ProxySendTimeout},
	} {
		if strings.TrimSpace(pair[1]) != "" {
			if err := validateSingleTokenDirective(pair[0], pair[1]); err != nil {
				return err
			}
		}
	}
	if err := ValidateNginxDirectiveValue("return_body", loc.ReturnBody); err != nil {
		return err
	}
	if containsManagedMarkers(loc.ExtraDirectives) {
		return fmt.Errorf("%w: 站点 %s 第 %d 条规则 extra_directives 禁止包含 kubea-managed 标记", ErrBadRequest, siteName, idx+1)
	}
	for hk, hv := range loc.ProxySetHeaders {
		if err := validateSingleTokenDirective("header.key", hk); err != nil {
			return err
		}
		if err := ValidateNginxDirectiveValue("header.value", hv); err != nil {
			return err
		}
	}
	return nil
}

// RenderSiteManagedExtraConfig 渲染包含 kubea-spec 与 SHA-256 的受管 extraConfig 块并拼接 custom_extra_config。
func RenderSiteManagedExtraConfig(site NginxSiteConfig, serviceType string) (string, error) {
	spec := managedSiteSpec{
		ForceHTTPSRedirect: site.ForceHTTPSRedirect, HSTSEnabled: site.HSTSEnabled,
		HSTSMaxAge: site.HSTSMaxAge, HSTSIncludeSubdomains: site.HSTSIncludeSubdomains, Locations: nonNilLocations(site.Locations),
	}
	custom := strings.TrimSpace(site.CustomExtraConfig)
	if !spec.ForceHTTPSRedirect && !spec.HSTSEnabled && len(spec.Locations) == 0 {
		return custom, nil
	}
	directives := renderManagedDirectives(site, spec, serviceType)
	specBytes, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(directives))
	var b strings.Builder
	b.WriteString(nginxGatewayManagedBeginLine + "\n")
	b.WriteString(kubeaSpecPrefix + base64.StdEncoding.EncodeToString(specBytes) + "\n")
	b.WriteString(kubeaHashPrefix + hex.EncodeToString(sum[:]) + "\n")
	if directives != "" {
		b.WriteString(directives + "\n")
	}
	b.WriteString(nginxGatewayManagedEndLine)
	if custom != "" {
		b.WriteString("\n" + custom)
	}
	return b.String(), nil
}

func renderManagedDirectives(site NginxSiteConfig, spec managedSiteSpec, serviceType string) string {
	var lines []string
	if spec.ForceHTTPSRedirect && site.HTTPS.Enabled {
		extPort := site.HTTPS.Port
		if strings.EqualFold(strings.TrimSpace(serviceType), "NodePort") && site.HTTPS.NodePort > 0 {
			extPort = site.HTTPS.NodePort
		}
		targetHost := "$host"
		if extPort > 0 && extPort != 443 {
			targetHost = fmt.Sprintf("$host:%d", extPort)
		}
		lines = append(lines,
			"set $kubea_https_redirect 0;",
			`if ($scheme = "http") { set $kubea_https_redirect 1; }`,
			`if ($request_uri ~* "^/healthz(\?.*)?$") { set $kubea_https_redirect 0; }`,
			fmt.Sprintf("if ($kubea_https_redirect = 1) { return 301 https://%s$request_uri; }", targetHost),
		)
	}
	if spec.HSTSEnabled && site.HTTPS.Enabled {
		age := spec.HSTSMaxAge
		if age <= 0 {
			age = 31536000
		}
		hsts := fmt.Sprintf("max-age=%d", age)
		if spec.HSTSIncludeSubdomains {
			hsts += "; includeSubDomains"
		}
		lines = append(lines, fmt.Sprintf(`add_header Strict-Transport-Security "%s" always;`, hsts))
	}
	for _, loc := range spec.Locations {
		lines = append(lines, renderLocationBlock(loc)...)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func renderLocationBlock(loc NginxLocationRule) []string {
	header := "location "
	if loc.Modifier != "" {
		header += loc.Modifier + " "
	}
	out := []string{header + loc.Path + " {"}
	switch loc.TargetType {
	case "return":
		if strings.TrimSpace(loc.ReturnBody) != "" {
			escapedBody := strings.ReplaceAll(strings.ReplaceAll(loc.ReturnBody, `\`, `\\`), `"`, `\"`)
			out = append(out, fmt.Sprintf(`    return %d "%s";`, loc.ReturnCode, escapedBody))
		} else {
			out = append(out, fmt.Sprintf("    return %d;", loc.ReturnCode))
		}
	case "upstream":
		target := "http://" + loc.UpstreamName
		if p := strings.TrimSpace(loc.ProxyPassPath); p != "" {
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			target += p
		}
		out = append(out, fmt.Sprintf("    proxy_pass %s;", target))
	case "proxy_url":
		out = append(out, fmt.Sprintf("    proxy_pass %s;", loc.ProxyURL))
	}
	if loc.WebSocket {
		out = append(out, "    proxy_http_version 1.1;", "    proxy_set_header Upgrade $http_upgrade;", "    proxy_set_header Connection $connection_upgrade;")
	}
	if loc.Buffering != nil {
		state := "off"
		if *loc.Buffering {
			state = "on"
		}
		out = append(out, fmt.Sprintf("    proxy_buffering %s;", state))
	}
	for _, pair := range [][2]string{
		{"client_max_body_size", loc.ClientMaxBodySize}, {"proxy_read_timeout", loc.ProxyReadTimeout},
		{"proxy_connect_timeout", loc.ProxyConnectTimeout}, {"proxy_send_timeout", loc.ProxySendTimeout},
	} {
		if strings.TrimSpace(pair[1]) != "" {
			out = append(out, fmt.Sprintf("    %s %s;", pair[0], strings.TrimSpace(pair[1])))
		}
	}
	for _, hk := range sortedStringKeys(loc.ProxySetHeaders) {
		out = append(out, fmt.Sprintf("    proxy_set_header %s %s;", hk, loc.ProxySetHeaders[hk]))
	}
	if extra := strings.TrimSpace(loc.ExtraDirectives); extra != "" {
		for _, l := range strings.Split(strings.ReplaceAll(extra, "\r\n", "\n"), "\n") {
			if t := strings.TrimSpace(l); t != "" {
				out = append(out, "    "+t)
			}
		}
	}
	return append(out, "}")
}

func parseManagedExtraConfig(raw string) (managedSiteSpec, string, bool) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	beginIdx, endIdx, beginCount, endCount := -1, -1, 0, 0
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case nginxGatewayManagedBeginLine:
			beginCount++
			if beginIdx == -1 {
				beginIdx = i
			}
		case nginxGatewayManagedEndLine:
			endCount++
			if beginIdx != -1 && endIdx == -1 {
				endIdx = i
			}
		}
	}
	if beginIdx == -1 || endIdx == -1 || endIdx <= beginIdx {
		return managedSiteSpec{Locations: []NginxLocationRule{}}, strings.TrimSpace(strings.Join(lines, "\n")), false
	}
	var customParts []string
	if before := strings.TrimSpace(strings.Join(lines[:beginIdx], "\n")); before != "" {
		customParts = append(customParts, before)
	}
	if after := strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n")); after != "" {
		customParts = append(customParts, after)
	}
	var spec managedSiteSpec
	var recordedHash string
	var dirLines []string
	specFound, hashFound, inHeader := false, false, true
	for _, l := range lines[beginIdx+1 : endIdx] {
		t := strings.TrimSpace(l)
		if inHeader && !specFound && strings.HasPrefix(t, kubeaSpecPrefix) {
			if rawJSON, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(t, kubeaSpecPrefix))); err == nil && json.Unmarshal(rawJSON, &spec) == nil {
				specFound = true
			}
			continue
		}
		if inHeader && !hashFound && strings.HasPrefix(t, kubeaHashPrefix) {
			recordedHash = strings.TrimSpace(strings.TrimPrefix(t, kubeaHashPrefix))
			hashFound = true
			continue
		}
		inHeader = false
		dirLines = append(dirLines, l)
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(strings.Join(dirLines, "\n"))))
	drifted := beginCount != 1 || endCount != 1 || !specFound || recordedHash == "" || recordedHash != hex.EncodeToString(sum[:])
	spec.Locations = nonNilLocations(spec.Locations)
	return spec, strings.Join(customParts, "\n"), drifted
}

// EncodeNginxGatewayOverrides 将结构化配置编码为增量 Helm Values 覆盖层，保留未触及键并将被删除的默认 site/upstream 设为 nil。
func EncodeNginxGatewayOverrides(chartDefaults, prevOverrides map[string]interface{}, spec NginxGatewayConfigSpec) (map[string]interface{}, error) {
	if err := ValidateStructuredConfigSpec(&spec); err != nil {
		return nil, err
	}
	out := deepCopyValuesMap(prevOverrides)
	if spec.Params.HealthPort > 0 {
		out["healthPort"] = spec.Params.HealthPort
	}
	if strings.TrimSpace(spec.Params.ServiceType) != "" {
		ensureSubMap(out, "service")["type"] = strings.TrimSpace(spec.Params.ServiceType)
	}

	defSites, prevSites := readMapPath(chartDefaults, "sites"), readMapPath(prevOverrides, "sites")
	nextSites, desiredSites := make(map[string]interface{}, len(spec.Sites)), make(map[string]bool, len(spec.Sites))
	for _, s := range spec.Sites {
		desiredSites[s.Name] = true
		siteObj := deepCopyValuesMap(readMapPath(prevSites, s.Name))
		siteObj["enabled"], siteObj["defaultLocations"] = s.Enabled, s.DefaultLocations
		if len(s.ServerNames) > 0 {
			siteObj["serverNames"] = append([]string{}, s.ServerNames...)
		} else if readAnyPath(defSites, s.Name, "serverNames") != nil {
			siteObj["serverNames"] = nil
		} else {
			delete(siteObj, "serverNames")
		}
		siteObj["http"] = map[string]interface{}{"enabled": s.HTTP.Enabled, "port": s.HTTP.Port, "nodePort": s.HTTP.NodePort}
		siteObj["https"] = map[string]interface{}{"enabled": s.HTTPS.Enabled, "port": s.HTTPS.Port, "nodePort": s.HTTPS.NodePort, "secretName": s.HTTPS.SecretName}
		extraCfg, err := RenderSiteManagedExtraConfig(s, spec.Params.ServiceType)
		if err != nil {
			return nil, err
		}
		siteObj["extraConfig"] = extraCfg
		nextSites[s.Name] = siteObj
	}
	for defName := range defSites {
		if !desiredSites[defName] {
			nextSites[defName] = nil
		}
	}
	out["sites"] = nextSites

	defUps, prevUps := readMapPath(chartDefaults, "upstreams"), readMapPath(prevOverrides, "upstreams")
	defUpDefaults := readMapPath(chartDefaults, "upstreamDefaults")
	defDefaultKA := readMapPath(defUpDefaults, "keepalive")
	nextUps, desiredUps := make(map[string]interface{}, len(spec.Upstreams)), make(map[string]bool, len(spec.Upstreams))
	for _, u := range spec.Upstreams {
		desiredUps[u.Name] = true
		defU := readMapPath(defUps, u.Name)
		upObj := deepCopyValuesMap(readMapPath(prevUps, u.Name))
		upObj["service"], upObj["namespace"], upObj["port"] = u.Service, u.Namespace, u.Port
		if u.Selector != "" || upObj["selector"] != nil || defU["selector"] != nil {
			if selVal := encodeSelectorValue(u.Selector, upObj["selector"], defU["selector"]); selVal != nil || defU["selector"] != nil {
				upObj["selector"] = selVal
			} else {
				delete(upObj, "selector")
			}
		}
		if zs := strings.TrimSpace(u.ZoneSize); zs != "" {
			upObj["zoneSize"] = zs
		} else {
			delete(upObj, "zoneSize")
		}
		if lb := strings.TrimSpace(u.LBMethod); lb != "" {
			upObj["lbMethod"] = lb
		} else if defU["lbMethod"] != nil {
			upObj["lbMethod"] = ""
		} else {
			delete(upObj, "lbMethod")
		}
		if u.MaxFails > 0 || upObj["maxFails"] != nil || defU["maxFails"] != nil || defUpDefaults["maxFails"] != nil {
			upObj["maxFails"] = u.MaxFails
		}
		if ft := strings.TrimSpace(u.FailTimeout); ft != "" {
			upObj["failTimeout"] = ft
		} else {
			delete(upObj, "failTimeout")
		}
		if u.Keepalive != nil {
			defUKA := readMapPath(defU, "keepalive")
			prevUKA := readMapPath(upObj, "keepalive")
			kaMap := map[string]interface{}{}
			if u.Keepalive.Connections > 0 || prevUKA["connections"] != nil || defUKA["connections"] != nil || defDefaultKA["connections"] != nil {
				kaMap["connections"] = u.Keepalive.Connections
			}
			if u.Keepalive.Requests > 0 {
				kaMap["requests"] = u.Keepalive.Requests
			}
			if strings.TrimSpace(u.Keepalive.Timeout) != "" {
				kaMap["timeout"] = strings.TrimSpace(u.Keepalive.Timeout)
			}
			if len(kaMap) > 0 {
				upObj["keepalive"] = kaMap
			} else if defUKA != nil && len(defUKA) > 0 {
				upObj["keepalive"] = nil
			} else {
				delete(upObj, "keepalive")
			}
		} else if len(readMapPath(defU, "keepalive")) > 0 {
			upObj["keepalive"] = nil
		} else {
			delete(upObj, "keepalive")
		}
		nextUps[u.Name] = upObj
	}
	for defName := range defUps {
		if !desiredUps[defName] {
			nextUps[defName] = nil
		}
	}
	out["upstreams"] = nextUps

	if err := syncGlobalParams(chartDefaults, out, &spec.Params, true); err != nil {
		return nil, err
	}
	return out, nil
}

// ExtractNginxConfsFromManifest 从渲染后的 Helm Manifest ConfigMap 中提取 nginx.conf 与 default.conf 内容。
func ExtractNginxConfsFromManifest(manifest string) (nginxConf, defaultConf string) {
	for _, doc := range splitYAMLDocuments(manifest) {
		var obj map[string]interface{}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || obj == nil || obj["kind"] != "ConfigMap" {
			continue
		}
		data, _ := obj["data"].(map[string]interface{})
		for k, v := range data {
			s, _ := v.(string)
			if k == "nginx.conf" {
				nginxConf = s
			} else if k == "default.conf" || k == "conf.d/default.conf" {
				defaultConf = s
			}
		}
	}
	return nginxConf, defaultConf
}

func normalizeNginxGatewayConfigSpec(spec *NginxGatewayConfigSpec) {
	if spec == nil {
		return
	}
	if spec.Sites == nil {
		spec.Sites = []NginxSiteConfig{}
	}
	for i := range spec.Sites {
		spec.Sites[i].Locations = nonNilLocations(spec.Sites[i].Locations)
	}
	if spec.Upstreams == nil {
		spec.Upstreams = []NginxUpstreamConfig{}
	}
	if spec.Params.Resolver.Addresses == nil {
		spec.Params.Resolver.Addresses = []string{}
	}
}

func nonNilLocations(in []NginxLocationRule) []NginxLocationRule {
	if in == nil {
		return []NginxLocationRule{}
	}
	return in
}
