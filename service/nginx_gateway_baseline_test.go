package service

import (
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
)

// buildBaselineTestChart 渲染接近实机的 default.conf：独立 health server、
// 多站点 HTTP/HTTPS server、defaultLocations 开启时的 /healthz、/、/office-config/ 与 proxy_url 默认块。
func buildBaselineTestChart() *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "nginx-proxy", Version: "0.5.1", AppVersion: "1.31.9"},
		Values: map[string]interface{}{
			"healthPort": float64(8080),
			"service":    map[string]interface{}{"type": "ClusterIP"},
			"sites": map[string]interface{}{
				"main": map[string]interface{}{
					"enabled": true, "defaultLocations": true,
					"serverNames": []interface{}{"app.example.com"},
					"http":        map[string]interface{}{"enabled": true, "port": float64(80)},
					"https":       map[string]interface{}{"enabled": true, "port": float64(443), "secretName": ""},
					"extraConfig": "",
				},
				"intranet": map[string]interface{}{
					"enabled": true, "defaultLocations": false,
					"http":        map[string]interface{}{"enabled": true, "port": float64(8080)},
					"https":       map[string]interface{}{"enabled": false, "port": float64(8443), "secretName": ""},
					"extraConfig": "location /custom/ {\n    return 200;\n}",
				},
				"disabled": map[string]interface{}{
					"enabled": false, "defaultLocations": true,
					"http":        map[string]interface{}{"enabled": false, "port": float64(9090)},
					"https":       map[string]interface{}{"enabled": false, "port": float64(0), "secretName": ""},
					"extraConfig": "",
				},
				"nolisten": map[string]interface{}{
					"enabled": true, "defaultLocations": true,
					"http":        map[string]interface{}{"enabled": false, "port": float64(80)},
					"https":       map[string]interface{}{"enabled": false, "port": float64(443), "secretName": ""},
					"extraConfig": "",
				},
			},
			"upstreams": map[string]interface{}{
				"backend":    map[string]interface{}{"service": "app-backend", "namespace": "default", "port": float64(8080)},
				"onlyoffice": map[string]interface{}{"service": "onlyoffice", "namespace": "middle", "port": float64(80)},
			},
			"nginx": map[string]interface{}{"worker": map[string]interface{}{"processes": float64(1)}},
		},
		Templates: []*chart.File{
			{
				Name: "templates/configmap.yaml",
				Data: []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}-config
  namespace: {{ .Release.Namespace }}
data:
  default.conf: |
    server {
        listen {{ .Values.healthPort }};
        location = /healthz {
            return 200 "ok";
        }
    }
{{- range $name, $site := .Values.sites }}
{{- if and $site $site.enabled }}
    server {
        listen {{ $site.http.port }};
        server_name {{ join " " $site.serverNames }};
{{- if $site.defaultLocations }}
        location /healthz {
            return 200 "ok";
        }
        location / {
            proxy_pass http://backend;
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection $connection_upgrade;
            proxy_set_header Host $host;
            proxy_set_header X-Real-IP $remote_addr;
            proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
            proxy_set_header X-Forwarded-Proto $scheme;
            add_header Access-Control-Allow-Origin * always;
            add_header Access-Control-Allow-Methods "GET, POST, OPTIONS" always;
            proxy_connect_timeout 5s;
            proxy_send_timeout 300s;
            proxy_read_timeout 300s;
            proxy_max_temp_file_size 0;
            client_max_body_size 1024m;
        }
        location /office-config/ {
            proxy_pass http://onlyoffice/;
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection $connection_upgrade;
            proxy_set_header Host $host;
            proxy_set_header X-Forwarded-Proto $scheme;
            client_max_body_size 1024m;
            proxy_buffering off;
        }
        location /ext/ {
            proxy_pass https://external.example.com/;
        }
{{- end }}
{{ $site.extraConfig | indent 8 }}
    }
{{- if $site.https.enabled }}
    server {
        listen {{ $site.https.port }} ssl;
        server_name {{ join " " $site.serverNames }};
{{- if $site.defaultLocations }}
        location / {
            proxy_pass http://backend;
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection $connection_upgrade;
            proxy_set_header Host $host;
            proxy_set_header X-Real-IP $remote_addr;
            proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
            proxy_set_header X-Forwarded-Proto $scheme;
            add_header Access-Control-Allow-Origin * always;
            add_header Access-Control-Allow-Methods "GET, POST, OPTIONS" always;
            proxy_connect_timeout 5s;
            proxy_send_timeout 300s;
            proxy_read_timeout 300s;
            proxy_max_temp_file_size 0;
            client_max_body_size 1024m;
        }
{{- end }}
    }
{{- end }}
{{- end }}
{{- end }}
`),
			},
		},
	}
}

func baselineTestRelease(overrides map[string]interface{}) *release.Release {
	return &release.Release{
		Name:      "nginx-proxy",
		Namespace: "middle",
		Version:   3,
		Info:      &release.Info{Status: release.StatusDeployed},
		Chart:     buildBaselineTestChart(),
		Config:    overrides,
	}
}

func findBaselineLocation(t *testing.T, locs []NginxChartDefaultLocation, path string) NginxChartDefaultLocation {
	t.Helper()
	for _, l := range locs {
		if l.Rule.Path == path {
			return l
		}
	}
	t.Fatalf("location %s not found in %+v", path, locs)
	return NginxChartDefaultLocation{}
}

func TestNginxGatewayBaseline_LosslessParseOfRealMachineEquivalent(t *testing.T) {
	got, warns, err := renderNginxGatewayChartDefaultLocations("TST-1", baselineTestRelease(nil))
	if err != nil {
		t.Fatalf("renderNginxGatewayChartDefaultLocations failed: %v (warns=%v)", err, warns)
	}
	main := got["main"]
	if len(main) != 4 {
		t.Fatalf("expected 4 default locations for main, got %d: %+v", len(main), main)
	}

	// Chart 原始顺序必须保留：/healthz、/、/office-config/、/ext/
	wantOrder := []string{"/healthz", "/", "/office-config/", "/ext/"}
	for i, w := range wantOrder {
		if main[i].Rule.Path != w {
			t.Fatalf("expected location order %v, got %+v", wantOrder, main)
		}
	}

	// / 与 /office-config/ 完整字段无损
	root := findBaselineLocation(t, main, "/").Rule
	if root.TargetType != "upstream" || root.UpstreamName != "backend" || root.ProxyPassPath != "" {
		t.Fatalf("unexpected root proxy mapping: %+v", root)
	}
	if !root.WebSocket {
		t.Fatalf("expected websocket=true for root: %+v", root)
	}
	if root.ClientMaxBodySize != "1024m" || root.ProxyConnectTimeout != "5s" || root.ProxySendTimeout != "300s" || root.ProxyReadTimeout != "300s" {
		t.Fatalf("expected body/timeouts preserved, got %+v", root)
	}
	for _, hk := range []string{"Host", "X-Real-IP", "X-Forwarded-For", "X-Forwarded-Proto"} {
		if root.ProxySetHeaders[hk] == "" {
			t.Fatalf("expected header %s preserved, got %+v", hk, root.ProxySetHeaders)
		}
	}
	// WS 三件套不得重复进入 Header 或 extra_directives
	for _, dup := range []string{"Upgrade", "Connection"} {
		if _, ok := root.ProxySetHeaders[dup]; ok {
			t.Fatalf("WS header %s must not be duplicated into ProxySetHeaders: %+v", dup, root.ProxySetHeaders)
		}
	}
	if strings.Contains(root.ExtraDirectives, "proxy_http_version") || strings.Contains(root.ExtraDirectives, "Upgrade") || strings.Contains(root.ExtraDirectives, "Connection") {
		t.Fatalf("WS trio must not appear in extra_directives: %q", root.ExtraDirectives)
	}
	for _, want := range []string{"add_header Access-Control-Allow-Origin * always;", `add_header Access-Control-Allow-Methods "GET, POST, OPTIONS" always;`, "proxy_max_temp_file_size 0;"} {
		if !strings.Contains(root.ExtraDirectives, want) {
			t.Fatalf("expected %q in root extra_directives: %q", want, root.ExtraDirectives)
		}
	}
	raw := findBaselineLocation(t, main, "/").Raw
	if !strings.Contains(raw, "location / {") || !strings.Contains(raw, "client_max_body_size 1024m;") || !strings.Contains(raw, "}") {
		t.Fatalf("raw block must keep the original location text:\n%s", raw)
	}

	office := findBaselineLocation(t, main, "/office-config/").Rule
	if office.TargetType != "upstream" || office.UpstreamName != "onlyoffice" || office.ProxyPassPath != "/" {
		t.Fatalf("unexpected office proxy mapping: %+v", office)
	}
	if !office.WebSocket {
		t.Fatalf("expected websocket=true for office: %+v", office)
	}
	if office.ClientMaxBodySize != "1024m" {
		t.Fatalf("expected office body size preserved: %+v", office)
	}
	if office.Buffering == nil || *office.Buffering {
		t.Fatalf("expected proxy_buffering off -> Buffering=false: %+v", office.Buffering)
	}

	healthz := findBaselineLocation(t, main, "/healthz").Rule
	if healthz.Modifier != "" || healthz.TargetType != "return" || healthz.ReturnCode != 200 || healthz.ReturnBody != "ok" {
		t.Fatalf("unexpected healthz mapping: %+v", healthz)
	}

	ext := findBaselineLocation(t, main, "/ext/").Rule
	if ext.TargetType != "proxy_url" || ext.ProxyURL != "https://external.example.com/" {
		t.Fatalf("expected proxy_url classification for unknown host, got %+v", ext)
	}
}

func TestNginxGatewayBaseline_MultiSiteMappingAndDedup(t *testing.T) {
	got, warns, err := renderNginxGatewayChartDefaultLocations("TST-1", baselineTestRelease(nil))
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	// 独立 health server（无 server_name）是预期块，不得产生“无法归属”警告
	if len(warns) != 0 {
		t.Fatalf("expected no attribution warnings (health server is expected), got %v", warns)
	}
	// 独立 health server 无 server_name，不得归属到任何站点
	if len(got) != 4 {
		t.Fatalf("expected exactly 4 sites (health server excluded), got %d: %v", len(got), siteKeys(got))
	}
	// 禁用站点与无监听站点也必须拿到模板（基线强制 enabled/监听仅用于渲染）
	for _, site := range []string{"main", "intranet", "disabled", "nolisten"} {
		if len(got[site]) == 0 {
			t.Fatalf("expected baseline template for site %s, got %v", site, siteKeys(got))
		}
	}
	// intranet 用户值 defaultLocations=false，但基线仍返回 Chart 原始默认模板
	if findBaselineLocation(t, got["intranet"], "/").Rule.ClientMaxBodySize != "1024m" {
		t.Fatalf("expected intranet baseline to render chart defaults despite defaultLocations=false: %+v", got["intranet"])
	}
	// main 的 HTTP 与 HTTPS server 重复渲染同一 / 块，必须去重
	rootCount := 0
	for _, l := range got["main"] {
		if l.Rule.Path == "/" {
			rootCount++
		}
	}
	if rootCount != 1 {
		t.Fatalf("expected HTTP/HTTPS dedup to keep a single / rule, got %d", rootCount)
	}
}

func TestNginxGatewayBaseline_StableUnderTakeoverAndCustomExtraConfig(t *testing.T) {
	overrides := map[string]interface{}{
		"sites": map[string]interface{}{
			"main": map[string]interface{}{
				"defaultLocations": false,
				"extraConfig":      "# >>> kubea-managed:begin v1\nlocation / {\n    proxy_pass http://backend;\n}\n# <<< kubea-managed:end",
			},
		},
	}
	got, _, err := renderNginxGatewayChartDefaultLocations("TST-1", baselineTestRelease(overrides))
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	root := findBaselineLocation(t, got["main"], "/").Rule
	// 即使站点已接管、编辑并携带自定义 extraConfig，基线仍返回原始 Chart 默认模板
	if root.ClientMaxBodySize != "1024m" || !root.WebSocket || root.ProxyConnectTimeout != "5s" {
		t.Fatalf("expected original chart default template after takeover, got %+v", root)
	}
	if !strings.Contains(findBaselineLocation(t, got["main"], "/").Raw, "add_header Access-Control-Allow-Origin * always;") {
		t.Fatalf("expected raw baseline to keep CORS directives")
	}
}

func TestNginxGatewayBaseline_FailClosedOnUnattributableServers(t *testing.T) {
	// Chart 不渲染 server_name，基线 server 无法归属到站点时必须失败而非错挂
	rel := baselineTestRelease(nil)
	rel.Chart.Templates[0].Data = []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}-config
data:
  default.conf: |
    server {
        listen 80;
        location / {
            proxy_pass http://backend;
        }
    }
`)
	if _, _, err := renderNginxGatewayChartDefaultLocations("TST-1", rel); err == nil {
		t.Fatalf("expected fail-closed error when servers cannot be attributed to sites")
	}
}

func TestNginxGatewayBaseline_TakeoverRoundTripNoDirectiveLoss(t *testing.T) {
	got, _, err := renderNginxGatewayChartDefaultLocations("TST-1", baselineTestRelease(nil))
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	// 接管：把 Chart 默认规则追加为受管规则并关闭 default_locations
	site := NginxSiteConfig{
		Name: "main", Enabled: true, DefaultLocations: false,
		HTTP: NginxSiteEndpointPort{Enabled: true, Port: 80},
		Locations: []NginxLocationRule{
			{Modifier: "^~", Path: "/api/", TargetType: "upstream", UpstreamName: "backend"},
		},
		CustomExtraConfig: "add_header X-Custom-Tag kubea;",
	}
	for _, l := range got["main"] {
		site.Locations = append(site.Locations, l.Rule)
	}
	if err := ValidateStructuredConfigSpec(&NginxGatewayConfigSpec{
		Params: NginxGlobalParams{HealthPort: 8080, ServiceType: "ClusterIP"},
		Sites:  []NginxSiteConfig{site},
	}); err != nil {
		t.Fatalf("baseline rules must pass structured validation: %v", err)
	}
	rendered, err := RenderSiteManagedExtraConfig(site, "ClusterIP")
	if err != nil {
		t.Fatalf("RenderSiteManagedExtraConfig failed: %v", err)
	}
	// 接管前 default.conf 中的每条指令语义都必须仍在，且 WS 三件套不得重复
	for _, want := range []string{
		"location /healthz {", `return 200 "ok";`,
		"location / {", "location /office-config/ {",
		"proxy_pass http://backend;", "proxy_pass http://onlyoffice/;",
		"proxy_http_version 1.1;", "proxy_set_header Upgrade $http_upgrade;", "proxy_set_header Connection $connection_upgrade;",
		`add_header Access-Control-Allow-Origin * always;`, "proxy_max_temp_file_size 0;", "client_max_body_size 1024m;",
		"proxy_connect_timeout 5s;", "proxy_send_timeout 300s;", "proxy_read_timeout 300s;", "proxy_buffering off;",
		"add_header X-Custom-Tag kubea;",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("takeover lost directive %q:\n%s", want, rendered)
		}
	}
	if strings.Count(rendered, "proxy_http_version 1.1;") != 2 || strings.Count(rendered, "proxy_set_header Upgrade $http_upgrade;") != 2 {
		t.Fatalf("WS trio must render exactly once per WS location (root + office):\n%s", rendered)
	}
	if strings.Count(rendered, "proxy_set_header Host $host;") != 2 {
		t.Fatalf("duplicate WS detection must not swallow normal Host headers:\n%s", rendered)
	}
	if !strings.Contains(rendered, "location ^~ /api/ {") {
		t.Fatalf("existing custom rule must survive takeover:\n%s", rendered)
	}

	// 走完真实核心链路：编码 → 纯内存 Helm Dry-Run 渲染 → 受管块仍在产物中
	rel := baselineTestRelease(nil)
	chartDefaults := chartValuesOrEmpty(rel.Chart)
	spec := NginxGatewayConfigSpec{
		Params: NginxGlobalParams{HealthPort: 8080, ServiceType: "ClusterIP"},
		Sites:  []NginxSiteConfig{site},
	}
	overrides, err := EncodeNginxGatewayOverrides(chartDefaults, rel.Config, spec)
	if err != nil {
		t.Fatalf("EncodeNginxGatewayOverrides failed: %v", err)
	}
	manifest, _, err := renderNginxProxyUpgradeDryRun("TST-1", rel.Namespace, rel.Name, rel, overrides)
	if err != nil {
		t.Fatalf("dry-run render failed: %v", err)
	}
	_, defaultConf := ExtractNginxConfsFromManifest(manifest)
	for _, want := range []string{"client_max_body_size 1024m;", "proxy_buffering off;", "add_header Access-Control-Allow-Origin * always;"} {
		if !strings.Contains(defaultConf, want) {
			t.Fatalf("rendered default.conf lost %q:\n%s", want, defaultConf)
		}
	}
}

func siteKeys(m map[string][]NginxChartDefaultLocation) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestNginxGatewayBaseline_UnmatchedNamedServerWarnsButKeepsResult(t *testing.T) {
	// 非空 server_name 无法唯一归属：必须告警，但已归属站点的结果仍返回
	rel := baselineTestRelease(nil)
	extra := `    server {
        listen 9090;
        server_name legacy.example.com;
        location /legacy/ {
            proxy_pass http://backend;
        }
    }
`
	tpl := string(rel.Chart.Templates[0].Data)
	rel.Chart.Templates[0].Data = []byte(strings.Replace(tpl, "data:\n  default.conf: |\n", "data:\n  default.conf: |\n"+extra, 1))
	got, warns, err := renderNginxGatewayChartDefaultLocations("TST-1", rel)
	if err != nil {
		t.Fatalf("expected result with warning, got error: %v", err)
	}
	if len(warns) == 0 || !strings.Contains(strings.Join(warns, "\n"), "legacy.example.com") {
		t.Fatalf("expected attribution warning for unmatched server_name, got %v", warns)
	}
	if len(got["main"]) == 0 {
		t.Fatalf("expected main site template preserved alongside warning: %v", siteKeys(got))
	}
	if len(got["legacy.example.com"]) != 0 {
		t.Fatalf("unmatched server must not be attributed to any site: %v", siteKeys(got))
	}
}

func TestNginxGatewayBaseline_ParserRejectsMalformedInput(t *testing.T) {
	cases := map[string]string{
		"unterminated quote":  "server {\n  set $x \"abc;\n}\n",
		"unclosed block":      "server {\n  listen 80;\n  location / {\n    proxy_pass http://backend;\n",
		"stray closing brace": "server {\n  listen 80;\n}\n}\n",
		"semicolon not brace": "server {\n  listen 80;\n  location / {\n    proxy_pass http://backend;\n  ;\n",
	}
	for name, conf := range cases {
		if _, err := parseNginxConfServers(conf); err == nil {
			t.Fatalf("%s: expected parse error, got nil", name)
		}
	}
}

func TestNginxGatewayBaseline_ReturnBodyVariantsPreserved(t *testing.T) {
	conf := `server {
    listen 80;
    server_name kubea-baseline-main;
    location /healthz {
        return 200 "ok";
    }
    location /ping {
        return 200 pong;
    }
    location /empty {
        return 204;
    }
    location /quoted {
        return 200 "say \"hi\"\ok";
    }
}`
	servers, err := parseNginxConfServers(conf)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(servers) != 1 || len(servers[0].locations) != 4 {
		t.Fatalf("unexpected parse result: %+v", servers)
	}
	upstreams := map[string]bool{}
	rules := map[string]NginxLocationRule{}
	for _, l := range servers[0].locations {
		rules[l.args[len(l.args)-1].text] = mapParsedLocationToRule(l, upstreams)
	}
	if r := rules["/healthz"]; r.TargetType != "return" || r.ReturnCode != 200 || r.ReturnBody != "ok" {
		t.Fatalf("quoted body lost: %+v", r)
	}
	if r := rules["/ping"]; r.ReturnCode != 200 || r.ReturnBody != "pong" {
		t.Fatalf("non-quoted body must be preserved: %+v", r)
	}
	if r := rules["/empty"]; r.ReturnCode != 204 || r.ReturnBody != "" {
		t.Fatalf("empty body mismatch: %+v", r)
	}
	if r := rules["/quoted"]; r.ReturnBody != `say "hi"\ok` {
		t.Fatalf("quoted body must be symmetrically unescaped, got %q", r.ReturnBody)
	}
	// 渲染回 nginx 指令时转义对称
	rendered := renderLocationBlock(rules["/quoted"])
	if len(rendered) != 3 || !strings.Contains(rendered[1], `return 200 "say \"hi\"\\ok";`) {
		t.Fatalf("render escape not symmetric: %v", rendered)
	}
}

// buildCommentOnlyBaselineChart 模拟真实 nginx-proxy 0.5.1 Chart：完全忽略 serverNames values，
// 不输出 server_name 指令，仅在每个站点 server 块前输出 `# 站点 <name>` 注释（health server 无注释）。
// HTTP 与 HTTPS server 均带注释，且 HTTPS 块含独占 location /tls-only/ 用于证明第二个 server 确实归属。
func buildCommentOnlyBaselineChart(withGhost bool) *chart.Chart {
	ch := buildBaselineTestChart()
	tpl := string(ch.Templates[0].Data)
	tpl = strings.ReplaceAll(tpl, "    server {\n        listen {{ $site.http.port }};\n        server_name {{ join \" \" $site.serverNames }};\n",
		"    # 站点 {{ $name }}\n    server {\n        listen {{ $site.http.port }};\n")
	tpl = strings.ReplaceAll(tpl, "{{- if $site.https.enabled }}\n    server {\n        listen {{ $site.https.port }} ssl;\n",
		"{{- if $site.https.enabled }}\n    # 站点 {{ $name }}\n    server {\n        listen {{ $site.https.port }} ssl;\n        location /tls-only/ {\n            return 200 \"tls\";\n        }\n")
	tpl = strings.ReplaceAll(tpl, "        server_name {{ join \" \" $site.serverNames }};\n", "")
	if withGhost {
		ghost := "    # 站点 ghost\n    server {\n        listen 9090;\n        location /ghost/ {\n            proxy_pass http://backend;\n        }\n    }\n"
		tpl = strings.Replace(tpl, "data:\n  default.conf: |\n", "data:\n  default.conf: |\n"+ghost, 1)
	}
	ch.Templates[0].Data = []byte(tpl)
	return ch
}

func TestNginxGatewayBaseline_CommentFallbackMapping(t *testing.T) {
	rel := baselineTestRelease(nil)
	rel.Chart = buildCommentOnlyBaselineChart(false)
	got, warns, err := renderNginxGatewayChartDefaultLocations("TST-1", rel)
	if err != nil {
		t.Fatalf("comment fallback mapping failed: %v (warns=%v)", err, warns)
	}
	// health server 无注释仍静默跳过；4 个站点全部通过 `# 站点 <name>` 注释归属
	if len(warns) != 0 {
		t.Fatalf("expected no warnings, got %v", warns)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 sites via comment fallback, got %v", siteKeys(got))
	}
	main := got["main"]
	root := findBaselineLocation(t, main, "/").Rule
	// 真实空 modifier 配置完整保留
	if root.Modifier != "" || root.TargetType != "upstream" || root.UpstreamName != "backend" {
		t.Fatalf("unexpected root mapping: %+v", root)
	}
	if !root.WebSocket || root.ClientMaxBodySize != "1024m" || root.ProxyConnectTimeout != "5s" || root.ProxySendTimeout != "300s" || root.ProxyReadTimeout != "300s" {
		t.Fatalf("root advanced config lost: %+v", root)
	}
	if !strings.Contains(root.ExtraDirectives, "add_header Access-Control-Allow-Origin * always;") || !strings.Contains(root.ExtraDirectives, "proxy_max_temp_file_size 0;") {
		t.Fatalf("root CORS/temp_file lost: %q", root.ExtraDirectives)
	}
	for _, hk := range []string{"Host", "X-Real-IP", "X-Forwarded-For", "X-Forwarded-Proto"} {
		if root.ProxySetHeaders[hk] == "" {
			t.Fatalf("root header %s lost: %+v", hk, root.ProxySetHeaders)
		}
	}
	office := findBaselineLocation(t, main, "/office-config/").Rule
	if office.Modifier != "" || office.ProxyPassPath != "/" || office.Buffering == nil || *office.Buffering {
		t.Fatalf("office config lost: %+v", office)
	}
	// HTTP/HTTPS 同站点去重仍生效；HTTPS server 带注释且含独占 /tls-only/，
	// 其出现在结果中证明第二个 server 确实归属而非被当 health server 静默跳过
	rootCount := 0
	for _, l := range main {
		if l.Rule.Path == "/" {
			rootCount++
		}
	}
	if rootCount != 1 {
		t.Fatalf("expected single / rule after HTTP/HTTPS dedup, got %d", rootCount)
	}
	tlsOnly := findBaselineLocation(t, main, "/tls-only/").Rule
	if tlsOnly.TargetType != "return" || tlsOnly.ReturnCode != 200 || tlsOnly.ReturnBody != "tls" {
		t.Fatalf("HTTPS-only location must be attributed via comment: %+v", tlsOnly)
	}
}

func TestNginxGatewayBaseline_CommentFallbackFailClosedOnUnknownSite(t *testing.T) {
	rel := baselineTestRelease(nil)
	rel.Chart = buildCommentOnlyBaselineChart(true)
	got, warns, err := renderNginxGatewayChartDefaultLocations("TST-1", rel)
	if err != nil {
		t.Fatalf("expected result with warning, got error: %v", err)
	}
	if len(warns) == 0 || !strings.Contains(strings.Join(warns, "\n"), "ghost") {
		t.Fatalf("expected fail-closed warning for unknown comment site, got %v", warns)
	}
	if len(got) != 4 || len(got["ghost"]) != 0 {
		t.Fatalf("ghost server must not be attributed to any site: %v", siteKeys(got))
	}
	if len(got["main"]) == 0 {
		t.Fatalf("main site must still be mapped via comment")
	}
}

func TestNginxGatewayBaseline_CommentsBetweenArgsAndTerminator(t *testing.T) {
	// 注释夹在指令参数与终止符/块括号之间时不得破坏指令解析
	conf := `server {
    listen 80;
    server_name kubea-baseline-main;
    # 整行注释
    location / { # 块括号前注释
        proxy_set_header Host $host; # 行尾注释
        return 200 # 参数与终止符之间夹注释
            "ok";
    }
    location /two {
        proxy_pass http://backend
            # 参数与分号之间夹注释
            ;
    }
}`
	servers, err := parseNginxConfServers(conf)
	if err != nil {
		t.Fatalf("comments between args and terminator must not break parsing: %v", err)
	}
	if len(servers) != 1 || len(servers[0].locations) != 2 {
		t.Fatalf("unexpected parse result: %+v", servers)
	}
	rules := map[string]NginxLocationRule{}
	for _, l := range servers[0].locations {
		rules[l.args[len(l.args)-1].text] = mapParsedLocationToRule(l, nil)
	}
	if r := rules["/"]; r.ReturnCode != 200 || r.ReturnBody != "ok" {
		t.Fatalf("return with interleaved comment lost body: %+v", r)
	}
	if r := rules["/two"]; r.TargetType != "proxy_url" || r.ProxyURL != "http://backend" {
		t.Fatalf("proxy_pass with interleaved comment misparsed: %+v", r)
	}
}
