package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sampleNginxProxyChartDefaults() map[string]interface{} {
	return map[string]interface{}{
		"image":        map[string]interface{}{"repository": "harbor.local/nginx-proxy", "tag": "1.31.9"},
		"nodeSelector": map[string]interface{}{"node-role": "gateway"},
		"tolerations":  []interface{}{map[string]interface{}{"key": "gateway", "operator": "Exists"}},
		"healthPort":   float64(8080),
		"service":      map[string]interface{}{"type": "NodePort"},
		"sites": map[string]interface{}{
			"main": map[string]interface{}{
				"enabled":          true,
				"defaultLocations": true,
				"http":             map[string]interface{}{"enabled": true, "port": float64(80), "nodePort": float64(30080)},
				"https":            map[string]interface{}{"enabled": true, "port": float64(443), "nodePort": float64(30443), "secretName": "gateway-tls"},
				"extraConfig":      "",
			},
			"zot": map[string]interface{}{
				"enabled":          true,
				"defaultLocations": false,
				"http":             map[string]interface{}{"enabled": true, "port": float64(5000), "nodePort": float64(30500)},
				"https":            map[string]interface{}{"enabled": false, "port": float64(5443), "nodePort": float64(0), "secretName": ""},
				"extraConfig":      "",
			},
		},
		"upstreams": map[string]interface{}{
			"backend": map[string]interface{}{
				"service": "app-backend", "namespace": "default", "port": float64(8080),
				"zoneSize": "64k", "lbMethod": "least_conn", "maxFails": float64(3), "failTimeout": "10s",
				"keepalive": map[string]interface{}{"connections": float64(32), "requests": float64(100), "timeout": "60s"},
			},
			"onlyoffice": map[string]interface{}{
				"service": "onlyoffice", "namespace": "middle", "port": float64(80),
				"zoneSize": "32k", "lbMethod": "round_robin", "maxFails": float64(2), "failTimeout": "10s",
			},
		},
		"nginx": map[string]interface{}{
			"worker":          map[string]interface{}{"processes": float64(2), "connections": float64(2048)},
			"gzip":            map[string]interface{}{"enabled": true, "compLevel": float64(5), "minLength": float64(1024), "types": "text/plain application/json"},
			"extraHttpConfig": "map $http_x $y { default 1; }",
		},
	}
}

func TestNginxGatewayCodec_DeepMergeAndDeletion(t *testing.T) {
	defaults := sampleNginxProxyChartDefaults()
	prevOverrides := map[string]interface{}{
		"nodeSelector": map[string]interface{}{"zone": "cn-east"},
		"image":        map[string]interface{}{"tag": "1.31.9-custom"},
	}

	effective := CoalesceHelmValues(defaults, prevOverrides)
	spec := DecodeNginxGatewayConfig(effective)
	if len(spec.Sites) != 2 || len(spec.Upstreams) != 2 {
		t.Fatalf("expected 2 sites and 2 upstreams, got sites=%d upstreams=%d", len(spec.Sites), len(spec.Upstreams))
	}

	// Delete default site "zot" and default upstream "onlyoffice", and set explicit false/0/""
	spec.Sites = []NginxSiteConfig{spec.Sites[0]} // keep only "main"
	spec.Sites[0].HTTP.Enabled = false
	spec.Sites[0].HTTP.NodePort = 0
	spec.Upstreams = []NginxUpstreamConfig{spec.Upstreams[0]} // keep only "backend"
	spec.Upstreams[0].MaxFails = 0
	spec.Params.Gzip.Enabled = false
	spec.Params.ExtraHTTPConfig = ""

	overrides, err := EncodeNginxGatewayOverrides(defaults, prevOverrides, spec)
	if err != nil {
		t.Fatalf("EncodeNginxGatewayOverrides failed: %v", err)
	}

	sitesMap, _ := overrides["sites"].(map[string]interface{})
	if val, exists := sitesMap["zot"]; !exists || val != nil {
		t.Fatalf("expected deleted default site zot to be explicit nil in overrides, exists=%v val=%v", exists, val)
	}
	upsMap, _ := overrides["upstreams"].(map[string]interface{})
	if val, exists := upsMap["onlyoffice"]; !exists || val != nil {
		t.Fatalf("expected deleted default upstream onlyoffice to be explicit nil in overrides, exists=%v val=%v", exists, val)
	}
	if ns, ok := overrides["nodeSelector"].(map[string]interface{}); !ok || ns["zone"] != "cn-east" {
		t.Fatalf("expected untouched nodeSelector preserved, got %#v", overrides["nodeSelector"])
	}
	if img, ok := overrides["image"].(map[string]interface{}); !ok || img["tag"] != "1.31.9-custom" {
		t.Fatalf("expected untouched image preserved, got %#v", overrides["image"])
	}

	coalesced := CoalesceHelmValues(defaults, overrides)
	redecoded := DecodeNginxGatewayConfig(coalesced)
	if len(redecoded.Sites) != 1 || redecoded.Sites[0].Name != "main" {
		t.Fatalf("expected only site main after coalesce, got %+v", redecoded.Sites)
	}
	if redecoded.Sites[0].HTTP.Enabled {
		t.Fatalf("expected explicit false preserved for main.http.enabled")
	}
	if redecoded.Sites[0].HTTP.NodePort != 0 {
		t.Fatalf("expected explicit 0 preserved for main.http.node_port, got %d", redecoded.Sites[0].HTTP.NodePort)
	}
	if len(redecoded.Upstreams) != 1 || redecoded.Upstreams[0].MaxFails != 0 {
		t.Fatalf("expected only upstream backend with max_fails=0, got %+v", redecoded.Upstreams)
	}
	if redecoded.Params.Gzip.Enabled || redecoded.Params.ExtraHTTPConfig != "" {
		t.Fatalf("expected gzip.enabled=false and extra_http_config=\"\", got gzip=%v extra=%q", redecoded.Params.Gzip.Enabled, redecoded.Params.ExtraHTTPConfig)
	}

	// FlexString handles both string and numeric JSON values
	var p NginxGlobalParams
	if err := json.Unmarshal([]byte(`{"worker":{"processes":4}}`), &p); err != nil || p.Worker.Processes != "4" {
		t.Fatalf("FlexString numeric unmarshal failed: val=%q err=%v", p.Worker.Processes, err)
	}
	if err := json.Unmarshal([]byte(`{"worker":{"processes":"auto"}}`), &p); err != nil || p.Worker.Processes != "auto" {
		t.Fatalf("FlexString string unmarshal failed: val=%q err=%v", p.Worker.Processes, err)
	}
}

func TestNginxGatewayCodec_ManagedExtraConfigAndDrift(t *testing.T) {
	site := NginxSiteConfig{
		Name: "main", Enabled: true, DefaultLocations: false,
		HTTP:               NginxSiteEndpointPort{Enabled: true, Port: 80, NodePort: 30080},
		HTTPS:              NginxSiteEndpointPort{Enabled: true, Port: 443, NodePort: 30443, SecretName: "gw-tls"},
		ForceHTTPSRedirect: true, HSTSEnabled: true, HSTSMaxAge: 31536000, HSTSIncludeSubdomains: true,
		Locations: []NginxLocationRule{
			{Modifier: "^~", Path: "/api/", TargetType: "upstream", UpstreamName: "backend", WebSocket: true, ClientMaxBodySize: "50m"},
		},
		CustomExtraConfig: "add_header X-Custom-Tag kubea;",
	}

	// NodePort mode uses nodePort 30443 in redirect URL
	renderedNP, err := RenderSiteManagedExtraConfig(site, "NodePort")
	if err != nil {
		t.Fatalf("RenderSiteManagedExtraConfig failed: %v", err)
	}
	for _, want := range []string{
		nginxGatewayManagedBeginLine,
		"$kubea_https_redirect",
		`^/healthz(\?.*)?$`,
		"https://$host:30443$request_uri",
		`Strict-Transport-Security "max-age=31536000; includeSubDomains" always;`,
		"location ^~ /api/ {",
		"proxy_pass http://backend;",
		"add_header X-Custom-Tag kubea;",
		nginxGatewayManagedEndLine,
	} {
		if !strings.Contains(renderedNP, want) {
			t.Fatalf("expected %q in rendered extraConfig:\n%s", want, renderedNP)
		}
	}

	// ClusterIP mode with port 443 omits :443
	renderedCIP, err := RenderSiteManagedExtraConfig(site, "ClusterIP")
	if err != nil {
		t.Fatalf("RenderSiteManagedExtraConfig ClusterIP failed: %v", err)
	}
	if !strings.Contains(renderedCIP, "https://$host$request_uri;") || strings.Contains(renderedCIP, ":443") {
		t.Fatalf("expected :443 omitted in ClusterIP redirect:\n%s", renderedCIP)
	}

	// Round-trip decode with no drift
	parsed, custom, drifted := parseManagedExtraConfig(renderedNP)
	if drifted {
		t.Fatalf("expected managed_block_drifted=false on clean block")
	}
	if custom != "add_header X-Custom-Tag kubea;" {
		t.Fatalf("expected custom_extra_config preserved, got %q", custom)
	}
	if !parsed.ForceHTTPSRedirect || !parsed.HSTSEnabled || len(parsed.Locations) != 1 || parsed.Locations[0].Path != "/api/" {
		t.Fatalf("round-trip parsed spec mismatch: %+v", parsed)
	}

	// Tamper inside managed block -> drift detected
	tampered := strings.Replace(renderedNP, "client_max_body_size 50m;", "client_max_body_size 100m;", 1)
	_, custom2, drifted2 := parseManagedExtraConfig(tampered)
	if !drifted2 {
		t.Fatalf("expected managed_block_drifted=true after external edit")
	}
	if custom2 != "add_header X-Custom-Tag kubea;" {
		t.Fatalf("expected custom_extra_config still preserved on drift, got %q", custom2)
	}
}

func TestNginxGatewayCodec_InjectionGuardAndValidation(t *testing.T) {
	base := NginxGatewayConfigSpec{
		Params: NginxGlobalParams{HealthPort: 8080, ServiceType: "ClusterIP"},
		Sites: []NginxSiteConfig{{
			Name: "main", Enabled: true,
			HTTP: NginxSiteEndpointPort{Enabled: true, Port: 80},
			Locations: []NginxLocationRule{
				{Modifier: "=", Path: "/ok", TargetType: "return", ReturnCode: 200, ReturnBody: "ok"},
			},
		}},
	}
	if err := ValidateStructuredConfigSpec(&base); err != nil {
		t.Fatalf("expected valid spec to pass, got %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*NginxGatewayConfigSpec)
	}{
		{"semicolon in path", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].Path = "/ok; return 200;" }},
		{"newline in return_body", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].ReturnBody = "ok\nserver {}" }},
		{"brace in upstream_name", func(s *NginxGatewayConfigSpec) {
			s.Sites[0].Locations[0] = NginxLocationRule{Path: "/", TargetType: "upstream", UpstreamName: "b { }"}
		}},
		{"invalid modifier", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].Modifier = "!~" }},
		{"invalid target_type", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].TargetType = "cgi" }},
		{"return code too low", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].ReturnCode = 99 }},
		{"return code too high", func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].ReturnCode = 600 }},
		{"managed marker in custom", func(s *NginxGatewayConfigSpec) {
			s.Sites[0].CustomExtraConfig = nginxGatewayManagedBeginLine + "\nfoo;"
		}},
	}
	for _, tc := range cases {
		c := base
		c.Sites = append([]NginxSiteConfig{}, base.Sites...)
		c.Sites[0].Locations = append([]NginxLocationRule{}, base.Sites[0].Locations...)
		tc.mutate(&c)
		err := ValidateStructuredConfigSpec(&c)
		if !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest, got %v", tc.name, err)
		}
	}
}

func TestNginxGatewayCodec_RealNginxProxy051Defaults(t *testing.T) {
	realDefaults := map[string]interface{}{
		"healthPort": float64(8080),
		"service":    map[string]interface{}{"type": "NodePort"},
		"upstreamDefaults": map[string]interface{}{
			"port": float64(80), "zoneSize": "64k", "maxFails": float64(3), "failTimeout": "10s",
			"keepalive": map[string]interface{}{"connections": float64(32), "timeout": "60s"},
		},
		"upstreams": map[string]interface{}{
			"backend": map[string]interface{}{"service": "app-backend", "namespace": "default"}, // omits port
		},
		"sites": map[string]interface{}{
			"main": map[string]interface{}{
				"enabled": true, "defaultLocations": true,
				"http":  map[string]interface{}{"enabled": true, "port": float64(80), "nodePort": float64(30080)},
				"https": map[string]interface{}{"enabled": false, "port": float64(443), "nodePort": float64(0), "secretName": ""},
			},
		},
		"nginx": map[string]interface{}{
			"accessLog": "/dev/stdout",
			"errorLog":  "/dev/stderr",
		},
		"resolver": map[string]interface{}{
			"address": "kube-dns.kube-system.svc.cluster.local",
			"valid":   "30s",
		},
		"otel": map[string]interface{}{
			"enabled":     true,
			"serviceName": "nginx-proxy",
			"exporter":    map[string]interface{}{"endpoint": "otel-collector.monitoring.svc:4317"},
			"sample":      map[string]interface{}{"ratio": "1.0"},
		},
	}

	spec := DecodeNginxGatewayConfig(realDefaults)
	if len(spec.Upstreams) != 1 || spec.Upstreams[0].Port != 80 || spec.Upstreams[0].ZoneSize != "64k" {
		t.Fatalf("expected upstream backend to inherit port=80 and zoneSize=64k, got %+v", spec.Upstreams)
	}
	if err := ValidateStructuredConfigSpec(&spec); err != nil {
		t.Fatalf("ValidateStructuredConfigSpec failed on inherited port: %v", err)
	}
	if !spec.Params.AccessLog.Enabled || spec.Params.AccessLog.Path != "/dev/stdout" || spec.Params.ErrorLog.Path != "/dev/stderr" {
		t.Fatalf("unexpected accessLog/errorLog decode: al=%+v el=%+v", spec.Params.AccessLog, spec.Params.ErrorLog)
	}
	if !spec.Params.Resolver.Enabled || len(spec.Params.Resolver.Addresses) != 1 || spec.Params.Resolver.Addresses[0] != "kube-dns.kube-system.svc.cluster.local" {
		t.Fatalf("unexpected resolver decode: %+v", spec.Params.Resolver)
	}
	if !spec.Params.Otel.Enabled || spec.Params.Otel.Endpoint != "otel-collector.monitoring.svc:4317" || spec.Params.Otel.Ratio != 1.0 {
		t.Fatalf("unexpected otel decode: %+v", spec.Params.Otel)
	}

	// Mutate and encode back preserving 0.5.1 shapes
	spec.Params.AccessLog.Enabled = false
	spec.Params.ErrorLog.Level = "warn"
	spec.Params.Resolver.Addresses = []string{"10.96.0.10"}
	spec.Params.Otel.Ratio = 0.5
	overrides, err := EncodeNginxGatewayOverrides(realDefaults, map[string]interface{}{}, spec)
	if err != nil {
		t.Fatalf("EncodeNginxGatewayOverrides failed: %v", err)
	}

	nx := overrides["nginx"].(map[string]interface{})
	if nx["accessLog"] != "/dev/null" {
		t.Fatalf("expected string accessLog=\"/dev/null\", got %#v", nx["accessLog"])
	}
	if nx["errorLog"] != "/dev/stderr" {
		t.Fatalf("expected string errorLog=\"/dev/stderr\", got %#v", nx["errorLog"])
	}
	rs := overrides["resolver"].(map[string]interface{})
	if rs["address"] != "10.96.0.10" {
		t.Fatalf("expected resolver.address=\"10.96.0.10\", got %#v", rs)
	}
	if _, hasEn := rs["enabled"]; hasEn {
		t.Fatalf("must not inject resolver.enabled into 0.5.1 schema: %#v", rs)
	}
	if _, hasIPv6 := rs["ipv6"]; hasIPv6 {
		t.Fatalf("must not inject resolver.ipv6 into 0.5.1 schema: %#v", rs)
	}
	ot := overrides["otel"].(map[string]interface{})
	if readStringPath(ot, "exporter", "endpoint") != "otel-collector.monitoring.svc:4317" || readStringPath(ot, "sample", "ratio") != "0.5" {
		t.Fatalf("expected nested otel exporter/sample preserved, got %#v", ot)
	}
	up := readMapPath(overrides, "upstreams", "backend")
	ka := readMapPath(up, "keepalive")
	if _, hasReq := ka["requests"]; hasReq {
		t.Fatalf("must not write zero keepalive.requests: %#v", ka)
	}
}

func TestNginxGatewayCodec_HardeningRegressions(t *testing.T) {
	// 1. Omitted defaultLocations defaults to true on Decode
	decoded := DecodeNginxGatewayConfig(map[string]interface{}{
		"sites": map[string]interface{}{"main": map[string]interface{}{"enabled": true}},
	})
	if len(decoded.Sites) != 1 || !decoded.Sites[0].DefaultLocations {
		t.Fatalf("expected omitted defaultLocations to default to true, got %+v", decoded.Sites)
	}

	// 2. Managed marker smuggling in ExtraDirectives, # injection, invalid Params
	base := NginxGatewayConfigSpec{
		Params: NginxGlobalParams{HealthPort: 8080, ServiceType: "ClusterIP"},
		Sites: []NginxSiteConfig{{
			Name: "main", Enabled: true, HTTP: NginxSiteEndpointPort{Enabled: true, Port: 80},
			Locations: []NginxLocationRule{{Path: "/ok", TargetType: "return", ReturnCode: 200, ReturnBody: `say "hi"\ok`}},
		}},
	}
	rendered, err := RenderSiteManagedExtraConfig(base.Sites[0], "ClusterIP")
	if err != nil {
		t.Fatalf("RenderSiteManagedExtraConfig failed: %v", err)
	}
	if !strings.Contains(rendered, `return 200 "say \"hi\"\\ok";`) {
		t.Fatalf("expected escaped quotes and backslashes in return directive:\n%s", rendered)
	}

	wsSite := NginxSiteConfig{
		Name: "ws", Enabled: true, HTTP: NginxSiteEndpointPort{Enabled: true, Port: 80},
		Locations: []NginxLocationRule{{Path: "/ws", TargetType: "upstream", UpstreamName: "api", WebSocket: true}},
	}
	if wsRendered, wErr := RenderSiteManagedExtraConfig(wsSite, "ClusterIP"); wErr != nil || !strings.Contains(wsRendered, "proxy_set_header Connection $connection_upgrade;") {
		t.Fatalf("expected Connection $connection_upgrade in WebSocket block (err=%v):\n%s", wErr, wsRendered)
	}

	for _, mutate := range []func(*NginxGatewayConfigSpec){
		func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].ExtraDirectives = nginxGatewayManagedEndLine },
		func(s *NginxGatewayConfigSpec) { s.Sites[0].Locations[0].Path = "/ok # comment" },
		func(s *NginxGatewayConfigSpec) { s.Sites[0].ServerNames = []string{"a.com # evil"} },
		func(s *NginxGatewayConfigSpec) { s.Params.HealthPort = 70000 },
		func(s *NginxGatewayConfigSpec) { s.Params.Otel.Endpoint = "bad;endpoint" },
	} {
		c := base
		c.Sites = append([]NginxSiteConfig{}, base.Sites...)
		c.Sites[0].Locations = append([]NginxLocationRule{}, base.Sites[0].Locations...)
		mutate(&c)
		if err := ValidateStructuredConfigSpec(&c); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest on mutated spec, got %v", err)
		}
	}

	// 3. encodeSelectorValue: empty -> nil; non-empty replaces removed keys with nil
	if got := encodeSelectorValue("  ", map[string]interface{}{"app": "old"}, map[string]interface{}{"role": "edge"}); got != nil {
		t.Fatalf("expected nil selector when cleared, got %#v", got)
	}
	selMap, ok := encodeSelectorValue("app=api,tier=blue", map[string]interface{}{"old": "1"}, map[string]interface{}{"def": "x"}).(map[string]interface{})
	if !ok || selMap["app"] != "api" || selMap["tier"] != "blue" || selMap["old"] != nil || selMap["def"] != nil {
		t.Fatalf("unexpected encoded selector map: %#v", selMap)
	}
}
