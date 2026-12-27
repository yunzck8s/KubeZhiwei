package service

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"helm.sh/helm/v3/pkg/release"
)

// nginxBaselineServerNamePrefix 基线渲染注入的临时 server_name 前缀，仅存在内存基线中，不进入用户 values。
const nginxBaselineServerNamePrefix = "kubea-baseline-"

var reNginxBaselineSiteName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// NginxChartDefaultLocation Chart 默认 Location 的无损映射：Rule 供表格/接管/表单使用，Raw 保留原始块文本。
type NginxChartDefaultLocation struct {
	Rule NginxLocationRule `json:"rule"`
	Raw  string            `json:"raw"`
}

// nginxConfToken 表示带原始偏移的 nginx 配置 token，支持块级 raw 文本无损回溯。
type nginxConfToken struct {
	text    string
	offset  int
	punct   byte // 非 0 表示标点（'{'、'}'、';'），此时 text 为空
	comment bool // true 表示 # 注释，text 为去掉 # 后首尾空白的注释内容
}

// nginxConfDirective 解析后的 nginx 指令；block 指令保留 children 与完整 raw 文本。
type nginxConfDirective struct {
	name    string
	args    []nginxConfArg
	raw     string
	block   []nginxConfDirective
	isBlock bool
	start   int // 指令名起始偏移
	open    int // 块指令 '{' 的偏移（仅 isBlock）
}

type nginxConfArg struct {
	text   string
	quoted bool
}

// nginxConfServer 解析后的 server 块摘要；commentSite 为相邻 `# 站点 <name>` 注释提取的站点名（可能为空）。
type nginxConfServer struct {
	serverNames []string
	commentSite string
	locations   []nginxConfDirective
}

// lexNginxConf 扫描 nginx 文本为 token 流，支持引号字符串与 # 注释；未闭合引号返回错误。
func lexNginxConf(conf string) ([]nginxConfToken, error) {
	var out []nginxConfToken
	i, n := 0, len(conf)
	for i < n {
		c := conf[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#':
			start := i
			for i < n && conf[i] != '\n' {
				i++
			}
			out = append(out, nginxConfToken{text: strings.TrimSpace(conf[start+1 : i]), offset: start, comment: true})
		case c == '{' || c == '}' || c == ';':
			out = append(out, nginxConfToken{offset: i, punct: c})
			i++
		case c == '"' || c == '\'':
			quote := c
			start := i
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if conf[i] == quote {
					closed = true
					i++
					break
				}
				if conf[i] == '\\' && i+1 < n {
					sb.WriteByte(conf[i])
					sb.WriteByte(conf[i+1])
					i += 2
					continue
				}
				sb.WriteByte(conf[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("nginx 配置解析失败：未闭合的引号（偏移 %d）", start)
			}
			out = append(out, nginxConfToken{text: sb.String(), offset: start})
		default:
			start := i
			for i < n && !strings.ContainsRune(" \t\r\n{};#'\"", rune(conf[i])) {
				i++
			}
			out = append(out, nginxConfToken{text: conf[start:i], offset: start})
		}
	}
	return out, nil
}

// parseNginxConfDirectives 递归解析 token 流为指令树。topLevel 为 true 时遇 '}' 报错（多余花括号）；
// 嵌套块未以 '}' 闭合即到达 EOF 时报错，分号不会被误认为块结束。
func parseNginxConfDirectives(conf string, tokens []nginxConfToken, pos int, topLevel bool) ([]nginxConfDirective, int, error) {
	var out []nginxConfDirective
	for pos < len(tokens) {
		tk := tokens[pos]
		if tk.comment {
			pos++
			continue
		}
		if tk.punct == '}' {
			if topLevel {
				return nil, pos, fmt.Errorf("nginx 配置解析失败：多余的 '}'（偏移 %d）", tk.offset)
			}
			return out, pos + 1, nil
		}
		if tk.punct == ';' {
			pos++
			continue
		}
		if tk.punct == '{' {
			return nil, pos, fmt.Errorf("nginx 配置解析失败：'{' 前缺少指令名（偏移 %d）", tk.offset)
		}
		d := nginxConfDirective{name: tk.text, start: tk.offset}
		pos++
		for pos < len(tokens) {
			atk := tokens[pos]
			if atk.comment {
				pos++
				continue
			}
			if atk.punct != 0 {
				break
			}
			d.args = append(d.args, nginxConfArg{text: atk.text, quoted: conf[atk.offset] == '"' || conf[atk.offset] == '\''})
			pos++
		}
		if pos >= len(tokens) {
			return nil, pos, fmt.Errorf("nginx 配置解析失败：指令 %s 未终止", d.name)
		}
		switch tokens[pos].punct {
		case ';':
			d.raw = strings.TrimSpace(conf[tk.offset : tokens[pos].offset+1])
			pos++
		case '{':
			var err error
			d.isBlock = true
			d.open = tokens[pos].offset
			d.block, pos, err = parseNginxConfDirectives(conf, tokens, pos+1, false)
			if err != nil {
				return nil, pos, err
			}
			d.raw = strings.TrimSpace(conf[tk.offset : tokens[pos-1].offset+1])
		default:
			return nil, pos, fmt.Errorf("nginx 配置解析失败：指令 %s 后出现非法标点", d.name)
		}
		out = append(out, d)
	}
	if !topLevel {
		return nil, pos, fmt.Errorf("nginx 配置解析失败：块缺少 '}'（未闭合）")
	}
	return out, pos, nil
}

// parseNginxConfServers 解析 default.conf 的 server 块列表（容忍 http {} 包裹），保持 Chart 原始顺序。
func parseNginxConfServers(conf string) ([]nginxConfServer, error) {
	tokens, lerr := lexNginxConf(conf)
	if lerr != nil {
		return nil, lerr
	}
	var comments []nginxConfToken
	for _, tk := range tokens {
		if tk.comment {
			comments = append(comments, tk)
		}
	}
	directives, _, err := parseNginxConfDirectives(conf, tokens, 0, true)
	if err != nil {
		return nil, err
	}
	var servers []nginxConfServer
	var walk func(ds []nginxConfDirective, containerOpen int) error
	walk = func(ds []nginxConfDirective, containerOpen int) error {
		prevEnd := containerOpen
		for _, d := range ds {
			seg := commentSiteInRange(comments, prevEnd, d.start)
			switch d.name {
			case "server":
				if !d.isBlock {
					return fmt.Errorf("nginx 配置解析失败：server 指令缺少块")
				}
				var srv nginxConfServer
				srv.commentSite = seg
				for _, sd := range d.block {
					switch sd.name {
					case "server_name":
						for _, a := range sd.args {
							srv.serverNames = append(srv.serverNames, a.text)
						}
					case "location":
						if !sd.isBlock {
							return fmt.Errorf("nginx 配置解析失败：location 指令缺少块")
						}
						srv.locations = append(srv.locations, sd)
					}
				}
				servers = append(servers, srv)
			case "http", "stream":
				if d.isBlock {
					if err := walk(d.block, d.open); err != nil {
						return err
					}
				}
			}
			prevEnd = d.start + len(d.raw)
		}
		return nil
	}
	if err := walk(directives, 0); err != nil {
		return nil, err
	}
	return servers, nil
}

var reNginxSiteComment = regexp.MustCompile(`^站点\s+([^\s#]+)`)

// commentSiteInRange 提取 (lo, hi) 区间内最后一个 `# 站点 <name>` 注释的站点名；
// 区间取相邻指令之间的注释段，避免把上一个 server 的注释错挂到下一个 server。
func commentSiteInRange(comments []nginxConfToken, lo, hi int) string {
	site := ""
	for _, c := range comments {
		if c.offset < lo || c.offset >= hi {
			continue
		}
		if m := reNginxSiteComment.FindStringSubmatch(c.text); m != nil {
			site = m[1]
		}
	}
	return site
}

func nginxBaselineServerName(siteName string) (string, bool) {
	if !reNginxBaselineSiteName.MatchString(siteName) {
		return "", false
	}
	return nginxBaselineServerNamePrefix + siteName, true
}

// buildNginxGatewayBaselineValues 由当前 Release Chart + 当前 effective values 构造纯内存基线 values：
// 强制每站点 defaultLocations=true、清空 extraConfig，并对禁用/无监听站点临时启用渲染所需开关；
// 每站点注入唯一临时 server_name 用于 server→站点映射。返回基线 values 与 站点→临时 server_name 映射。
func buildNginxGatewayBaselineValues(rel *release.Release) (map[string]interface{}, map[string]string, []string) {
	effective := CoalesceHelmValues(chartValuesOrEmpty(rel.Chart), rel.Config)
	baseline := deepCopyValuesMap(effective)
	warns := []string{}
	tempBySite := map[string]string{}
	sitesMap := readMapPath(baseline, "sites")
	for _, name := range sortedMapKeys(sitesMap) {
		siteObj, ok := sitesMap[name].(map[string]interface{})
		if !ok || siteObj == nil {
			continue
		}
		temp, ok := nginxBaselineServerName(name)
		if !ok {
			warns = append(warns, fmt.Sprintf("站点 %s 名称无法构造安全临时 server_name，已从 Chart 默认模板基线中省略", name))
			continue
		}
		siteObj["enabled"] = true
		siteObj["defaultLocations"] = true
		siteObj["extraConfig"] = ""
		siteObj["serverNames"] = []string{temp}
		tempBySite[name] = temp
		httpM, httpsM := ensureSubMap(siteObj, "http"), ensureSubMap(siteObj, "https")
		httpOn := readBoolPath(httpM, false, "enabled")
		httpsOn := readBoolPath(httpsM, false, "enabled")
		if !httpOn && !httpsOn {
			httpM["enabled"] = true
			httpOn = true
		}
		if httpOn && readIntPath(httpM, "port") <= 0 {
			httpM["port"] = 80
		}
		if httpsOn && readIntPath(httpsM, "port") <= 0 {
			httpsM["port"] = 443
		}
	}
	return baseline, tempBySite, warns
}

// mapBaselineServerToSite 将 server 块归属到站点：临时 server_name 精确映射优先，
// 其次回退到相邻 `# 站点 <name>` 注释（仅匹配 baseline 已知站点名）；
// 两者都无法唯一归属时返回 false（fail-closed）。
func mapBaselineServerToSite(srv nginxConfServer, siteByTemp map[string]string, knownSites map[string]bool) (string, bool) {
	match := ""
	for _, sn := range srv.serverNames {
		if site, ok := siteByTemp[sn]; ok {
			if match != "" && match != site {
				return "", false
			}
			match = site
		}
	}
	if match != "" {
		return match, true
	}
	if srv.commentSite != "" && knownSites[srv.commentSite] {
		return srv.commentSite, true
	}
	return "", false
}

func unescapeNginxReturnBody(s string) string {
	s = strings.ReplaceAll(s, `\"`, `"`)
	return strings.ReplaceAll(s, `\\`, `\`)
}

// mapParsedLocationToRule 将解析出的 location 块无损映射到 NginxLocationRule：
// WebSocket 三件套只映射为 websocket=true；未建模指令按原文进入 extra_directives。
func mapParsedLocationToRule(loc nginxConfDirective, upstreamNames map[string]bool) NginxLocationRule {
	rule := NginxLocationRule{}
	if len(loc.args) > 0 {
		if isLocationModifier(loc.args[0].text) {
			rule.Modifier = loc.args[0].text
			if len(loc.args) > 1 {
				rule.Path = loc.args[1].text
			}
		} else {
			rule.Path = loc.args[0].text
		}
	}
	var headers map[string]string
	wsVersion, wsUpgrade, wsConnection := false, false, false
	var extra []string
	for _, d := range loc.block {
		switch d.name {
		case "proxy_pass":
			if len(d.args) == 1 {
				mapProxyPassTarget(&rule, d.args[0].text, upstreamNames)
			} else {
				extra = append(extra, d.raw)
			}
		case "return":
			rule.TargetType = "return"
			if len(d.args) >= 1 {
				if code, err := strconv.Atoi(d.args[0].text); err == nil {
					rule.ReturnCode = code
				}
			}
			if len(d.args) >= 2 {
				body := d.args[1].text
				if d.args[1].quoted {
					body = unescapeNginxReturnBody(body)
				} else if len(d.args) > 2 {
					// 非引号多词 body（罕见但合法）按原样拼接保留
					parts := make([]string, 0, len(d.args)-1)
					for _, a := range d.args[1:] {
						parts = append(parts, a.text)
					}
					body = strings.Join(parts, " ")
				}
				rule.ReturnBody = body
			}
		case "proxy_http_version":
			if len(d.args) == 1 && d.args[0].text == "1.1" {
				wsVersion = true
			} else {
				extra = append(extra, d.raw)
			}
		case "proxy_set_header":
			if len(d.args) == 2 {
				key, val := d.args[0].text, d.args[1].text
				switch {
				case strings.EqualFold(key, "Upgrade") && val == "$http_upgrade":
					wsUpgrade = true
				case strings.EqualFold(key, "Connection") && val == "$connection_upgrade":
					wsConnection = true
				default:
					if headers == nil {
						headers = map[string]string{}
					}
					headers[key] = val
				}
			} else {
				extra = append(extra, d.raw)
			}
		case "client_max_body_size":
			if len(d.args) == 1 {
				rule.ClientMaxBodySize = d.args[0].text
			} else {
				extra = append(extra, d.raw)
			}
		case "proxy_read_timeout":
			if len(d.args) == 1 {
				rule.ProxyReadTimeout = d.args[0].text
			} else {
				extra = append(extra, d.raw)
			}
		case "proxy_connect_timeout":
			if len(d.args) == 1 {
				rule.ProxyConnectTimeout = d.args[0].text
			} else {
				extra = append(extra, d.raw)
			}
		case "proxy_send_timeout":
			if len(d.args) == 1 {
				rule.ProxySendTimeout = d.args[0].text
			} else {
				extra = append(extra, d.raw)
			}
		case "proxy_buffering":
			if len(d.args) == 1 && (d.args[0].text == "on" || d.args[0].text == "off") {
				b := d.args[0].text == "on"
				rule.Buffering = &b
			} else {
				extra = append(extra, d.raw)
			}
		default:
			extra = append(extra, d.raw)
		}
	}
	if wsVersion && wsUpgrade && wsConnection {
		rule.WebSocket = true
	} else {
		// 三件套不完整时按原文保留，避免丢失语义
		if wsVersion {
			extra = append(extra, "proxy_http_version 1.1;")
		}
		if wsUpgrade {
			extra = append(extra, "proxy_set_header Upgrade $http_upgrade;")
		}
		if wsConnection {
			extra = append(extra, "proxy_set_header Connection $connection_upgrade;")
		}
	}
	if len(headers) > 0 {
		rule.ProxySetHeaders = headers
	}
	if len(extra) > 0 {
		rule.ExtraDirectives = strings.Join(extra, "\n")
	}
	return rule
}

func isLocationModifier(s string) bool {
	switch s {
	case "=", "^~", "~", "~*":
		return true
	}
	return false
}

// mapProxyPassTarget 依据当前 upstream 名单精确区分 upstream_name + proxy_pass_path 与 proxy_url。
func mapProxyPassTarget(rule *NginxLocationRule, target string, upstreamNames map[string]bool) {
	const httpPrefix = "http://"
	if strings.HasPrefix(target, httpPrefix) {
		rest := target[len(httpPrefix):]
		host, path := rest, ""
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			host, path = rest[:idx], rest[idx:]
		}
		if upstreamNames[host] {
			rule.TargetType = "upstream"
			rule.UpstreamName = host
			rule.ProxyPassPath = path
			return
		}
	}
	rule.TargetType = "proxy_url"
	rule.ProxyURL = target
}

// renderNginxGatewayChartDefaultLocations 渲染当前 Release Chart + 当前 effective values 的纯内存基线，
// 解析 default.conf 得到各站点 Chart 默认 Location（无损映射 + 原始块）。失败返回错误，调用方不得回退硬编码。
func renderNginxGatewayChartDefaultLocations(cluster string, rel *release.Release) (map[string][]NginxChartDefaultLocation, []string, error) {
	baseline, tempBySite, warns := buildNginxGatewayBaselineValues(rel)
	siteByTemp := make(map[string]string, len(tempBySite))
	for site, temp := range tempBySite {
		siteByTemp[temp] = site
	}
	out := map[string][]NginxChartDefaultLocation{}
	manifest, _, err := renderNginxProxyUpgradeDryRun(cluster, rel.Namespace, rel.Name, rel, baseline)
	if err != nil {
		return nil, warns, fmt.Errorf("Chart 默认模板基线渲染失败: %w", err)
	}
	_, defaultConf := ExtractNginxConfsFromManifest(manifest)
	if strings.TrimSpace(defaultConf) == "" {
		return nil, warns, fmt.Errorf("Chart 默认模板基线渲染产物缺少 default.conf")
	}
	servers, perr := parseNginxConfServers(defaultConf)
	if perr != nil {
		return nil, warns, fmt.Errorf("解析基线 default.conf 失败: %w", perr)
	}
	if len(servers) == 0 {
		return nil, warns, fmt.Errorf("基线 default.conf 未解析到 server 块")
	}
	effective := CoalesceHelmValues(chartValuesOrEmpty(rel.Chart), rel.Config)
	upstreamNames := map[string]bool{}
	for name := range readMapPath(effective, "upstreams") {
		upstreamNames[name] = true
	}
	matched := 0
	seen := map[string]map[string]bool{}
	knownSites := map[string]bool{}
	for site := range tempBySite {
		knownSites[site] = true
	}
	for _, srv := range servers {
		siteName, ok := mapBaselineServerToSite(srv, siteByTemp, knownSites)
		if !ok {
			// 独立 health server（既无 server_name 也无站点注释）是预期块，静默跳过；
			// 有非空 server_name 或站点注释但无法唯一归属时才告警并省略（fail-closed）。
			if len(srv.serverNames) > 0 || srv.commentSite != "" {
				warns = append(warns, fmt.Sprintf("基线 server（server_name=%v 站点注释=%q）无法唯一归属到站点，已省略其 Location", srv.serverNames, srv.commentSite))
			}
			continue
		}
		matched++
		if seen[siteName] == nil {
			seen[siteName] = map[string]bool{}
		}
		for _, loc := range srv.locations {
			key := locModifierAndPath(loc)
			if seen[siteName][key] {
				continue
			}
			seen[siteName][key] = true
			out[siteName] = append(out[siteName], NginxChartDefaultLocation{
				Rule: mapParsedLocationToRule(loc, upstreamNames),
				Raw:  loc.raw,
			})
		}
	}
	if matched == 0 {
		return nil, warns, fmt.Errorf("未能将基线 server 归属到任何站点")
	}
	return out, warns, nil
}

func locModifierAndPath(loc nginxConfDirective) string {
	mod, path := "", ""
	if len(loc.args) > 0 {
		if isLocationModifier(loc.args[0].text) {
			mod = loc.args[0].text
			if len(loc.args) > 1 {
				path = loc.args[1].text
			}
		} else {
			path = loc.args[0].text
		}
	}
	return mod + " " + path
}
