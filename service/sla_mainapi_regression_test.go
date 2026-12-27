package service

import (
	"github.com/yunzck8s/KubeZhiwei/config"
	"testing"
	"time"
)

func TestSLAServiceResolverMainAPIBusinessService(t *testing.T) {
	resolver := NewSLAServiceResolver(nil, nil, nil)
	for _, tc := range []struct {
		path string
		want string
	}{
		{path: "/mainApi/app-system-pf/cache/param-value", want: "app-system-pf"},
		{path: "/mainapi/app-system-pf/cache/param-value", want: "app-system-pf"},
		{path: "/MAINAPI/app-system-pf/cache/param-value", want: "app-system-pf"},
		{path: "/api/v1/mainApi/app-system-org/users?page=1", want: "app-system-org"},
		{path: "/mainApi/v1/orders/create", want: "orders"},
		{path: "/orders/mainApi/items", want: "orders"},
		{path: "/mainApiOther/orders", want: "mainapiother"},
		{path: "/mainApi", want: ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			attr, ok := resolver.ResolvePath(t.Context(), tc.path)
			if ok != (tc.want != "") || attr.Service != tc.want {
				t.Fatalf("应跳过通用 mainApi 前缀并识别实际服务 %q，实际 ok=%v attr=%+v", tc.want, ok, attr)
			}
		})
	}
}

func TestSLAServiceResolverMainAPINacosAndExplicitMappings(t *testing.T) {
	const reqPath = "/mainApi/app-system-pf/cache/param-value"
	for _, tc := range []struct {
		name    string
		custom  []config.ServiceRouteMappingConfig
		routes  []GatewayRouteRule
		service string
		source  string
	}{
		{name: "nacos", service: "app-system-pf", source: "nacos"},
		{
			name: "gateway",
			routes: []GatewayRouteRule{
				{PathPrefix: "/mainApi/app-system-pf", Service: "routed-pf"},
			},
			service: "routed-pf", source: "gateway",
		},
		{
			name: "custom overrides gateway",
			custom: []config.ServiceRouteMappingConfig{
				{PathPrefix: "/mainApi", Service: "custom-pf", Deployment: "custom-pf-deploy"},
			},
			routes: []GatewayRouteRule{
				{PathPrefix: "/mainApi/app-system-pf", Service: "routed-pf"},
			},
			service: "custom-pf", source: "custom",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := DefaultMonitorSLASettings(nil)
			settings.ServiceMappings = tc.custom
			resolver := NewSLAServiceResolver(func() MonitorSLASettings { return settings }, nil, nil)
			resolver.snap = &resolverSnapshot{
				fetchedAt:       time.Now(),
				gatewayRoutes:   tc.routes,
				nacosTokenIndex: buildNacosServiceTokenIndex([]string{"mainapi", "app-system-pf"}),
				deployments: map[string]ResolvedDeployment{
					tc.service: {Namespace: "backend", Deployment: tc.service + "-deploy"},
				},
			}
			attr, ok := resolver.ResolvePath(t.Context(), reqPath)
			if !ok || attr.Service != tc.service || attr.Source != tc.source || attr.Namespace != "backend" || attr.Deployment != tc.service+"-deploy" {
				t.Fatalf("实际服务归属与映射优先级错误: %+v", attr)
			}
		})
	}
}

func TestMainAPIGatewayCatchallDoesNotHijackServices(t *testing.T) {
	routes := ParseGatewayRoutes(`[
		{"id":"catchall","uri":"lb://entry-router","predicates":["Path=/mainApi/**"]},
		{"id":"parameterized","uri":"lb://other-router","predicates":["Path=/MAINAPI/{service}/**"]},
		{"id":"pf","uri":"lb://app-system-pf","predicates":["Path=/mainApi/app-system-pf/**"]}
	]`)
	if len(routes) != 1 || routes[0].PathPrefix != "/mainApi/app-system-pf" || routes[0].Service != "app-system-pf" {
		t.Fatalf("mainApi 通用网关前缀不应劫持业务服务，实际路由: %+v", routes)
	}
}
