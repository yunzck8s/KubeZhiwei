package service

import (
	"context"
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestIsStaticOrNoisePath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/", true},
		{"", true},
		{"/static/app.js", true},
		{"/assets/logo.png", true},
		{"/favicon.ico", true},
		{"/.env", true},
		{"/.git/config", true},
		{"/wp-admin/install.php", true},
		{"/index.html?v=1", true},
		// 正常微服务接口不能被误判为静态资源
		{"/api/v1/orders", false},
		{"/pay/create", false},
		{"/user/profile.json", false},
	}
	for _, tc := range cases {
		if got := IsStaticOrNoisePath(tc.path); got != tc.want {
			t.Errorf("IsStaticOrNoisePath(%q) = %v, 期望 %v", tc.path, got, tc.want)
		}
	}
}

func TestParseGatewayRoutesYAMLJSONActuatorAndExcludesWS(t *testing.T) {
	yamlContent := `
spring:
  cloud:
    gateway:
      routes:
        - id: order-route
          uri: lb://order-service
          predicates:
            - Path=/api/order/**,/v2/orders/**
        - id: ws-route
          uri: lb:ws://notify-service
          predicates:
            - Path=/api/ws/**
`
	yamlRoutes := ParseGatewayRoutes(yamlContent)
	if len(yamlRoutes) != 2 {
		t.Fatalf("YAML 网关路由应解析出 2 条 HTTP 规则（并忽略 lb:ws://），实际 %d: %+v", len(yamlRoutes), yamlRoutes)
	}
	if yamlRoutes[0].Service != "order-service" {
		t.Errorf("解析出的服务名错误: %+v", yamlRoutes)
	}

	jsonContent := `[
		{"id":"pay-route","uri":"lb://payment-service","predicates":[{"name":"Path","args":{"_genkey_0":"/pay/**"}}]},
		{"route_id":"auth-actuator","uri":"lb://auth-service","predicate":"Paths: [/oauth/**, /auth/token/**], match trailing slash: true"},
		{"id":"ws-json","uri":"ws://10.0.0.5:9000","predicates":["Path=/realtime/**"]}
	]`
	jsonRoutes := ParseGatewayRoutes(jsonContent)
	if len(jsonRoutes) != 3 {
		t.Fatalf("JSON/Actuator 网关路由应解析出 3 条前缀规则（排除 ws://），实际 %d: %+v", len(jsonRoutes), jsonRoutes)
	}
}

func TestSLAServiceResolverFourTierPriorityAndNacosIPToDeployment(t *testing.T) {
	// 1. Mock Nacos Open API Server（含登录、网关动态路由配置、服务列表、实例 IP 列表）
	nacosSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"accessToken": "tok-1", "tokenTtl": 18000})
		case "/nacos/v1/cs/configs":
			if r.URL.Query().Get("search") == "blur" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"pageItems": []map[string]string{
						{"dataId": "gateway-routes.json", "group": "DEFAULT_GROUP"},
					},
				})
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":"pay","uri":"lb://pay-service","predicates":["Path=/pay/**"]}]`))
		case "/nacos/v1/ns/service/list":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"count": 3,
				"doms":  []string{"pay-service", "inventory-service", "custom-order-svc"},
			})
		case "/nacos/v1/ns/instance/list":
			svc := r.URL.Query().Get("serviceName")
			switch svc {
			case "pay-service":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"hosts": []map[string]interface{}{
						{"ip": "10.244.1.10", "healthy": true, "enabled": true},
					},
				})
			case "inventory-service":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"hosts": []map[string]interface{}{
						{"ip": "10.244.1.20", "healthy": true, "enabled": true},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"hosts": []interface{}{}})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer nacosSrv.Close()

	u, err := url.Parse(nacosSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	nc := newNacosClient(NacosConfig{
		Servers:  []string{u.Host},
		Username: "nacos",
		Password: "secret",
	})

	// 2. Fake K8s Client：构造 Pod(10.244.1.10) -> ReplicaSet(pay-deploy-6f8b) -> Deployment(pay-deploy)
	isController := true
	fakeK8s := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "pay-deploy", Namespace: "default"},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pay-deploy-6f8b",
				Namespace: "default",
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "Deployment", Name: "pay-deploy", Controller: &isController},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pay-deploy-6f8b-abcde",
				Namespace: "default",
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "pay-deploy-6f8b", Controller: &isController},
				},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: "10.244.1.10",
			},
		},
	)

	settings := DefaultMonitorSLASettings(nil)
	settings.ServiceMappings = []config.ServiceRouteMappingConfig{
		// 自定义映射优先级最高：覆盖 /pay/vip 子路径到 vip-pay-service
		{PathPrefix: "/pay/vip", Service: "vip-pay-service", Deployment: "vip-pay-deploy"},
	}

	resolver := NewSLAServiceResolver(
		func() MonitorSLASettings { return settings },
		func(ctx context.Context) (*nacosClient, error) { return nc, nil },
		func() (kubernetes.Interface, error) { return fakeK8s, nil },
	)

	paths := []string{
		"/pay/vip/checkout",        // Tier 1: custom 映射
		"/pay/create",              // Tier 2: 网关路由 (/pay/** -> pay-service) + Nacos IP 反查 pay-deploy
		"/payment/callback",        // 边界测试：/payment 不得误命中 /pay 前缀！应走 Tier 4 URL 前缀兜底 -> payment
		"/api/v1/inventory/stock",  // Tier 3: Nacos 服务名无歧义词根匹配 -> inventory-service
		"/api/v2/shipping/quote",   // Tier 4: URL 业务首段兜底 -> shipping
		"/api/ws/live",             // WebSocket 路径：应被过滤，不归属任何微服务
		"/static/vendor.js",        // 静态资源：应被排除
	}

	got := resolver.ResolvePaths(context.Background(), paths)

	if attr, ok := got["/pay/vip/checkout"]; !ok || attr.Service != "vip-pay-service" || attr.Source != "custom" {
		t.Errorf("Tier 1 自定义映射不符: %+v", attr)
	}
	if attr, ok := got["/pay/create"]; !ok || attr.Service != "pay-service" || attr.Source != "gateway" || attr.Deployment != "pay-deploy" || attr.Namespace != "default" {
		t.Errorf("Tier 2 网关路由 + Nacos IP 反查 Deployment 不符: %+v", attr)
	}
	if attr, ok := got["/payment/callback"]; !ok || attr.Service != "payment" {
		t.Errorf("/payment/callback 不应误命中 /pay，期望归属 payment，得到: %+v", attr)
	}
	if attr, ok := got["/api/v1/inventory/stock"]; !ok || attr.Service != "inventory-service" || attr.Source != "nacos" {
		t.Errorf("Tier 3 Nacos 服务词根匹配不符: %+v", attr)
	}
	if attr, ok := got["/api/v2/shipping/quote"]; !ok || attr.Service != "shipping" || attr.Source != "prefix" {
		t.Errorf("Tier 4 URL 业务前缀兜底不符: %+v", attr)
	}
	if _, exists := got["/api/ws/live"]; exists {
		t.Errorf("WebSocket 路径不应被归属到微服务")
	}
	if _, exists := got["/static/vendor.js"]; exists {
		t.Errorf("静态资源不应被归属到微服务")
	}
}

func TestGatewayParameterizedRouteDoesNotHijackGenericAPIPrefix(t *testing.T) {
	gwYAML := `
spring:
  cloud:
    gateway:
      routes:
        - id: versioned-order
          uri: lb://order-service
          predicates:
            - Path=/api/{version}/order/**
        - id: catchall-api
          uri: lb://legacy-gateway-fallback
          predicates:
            - Path=/api/**
        - id: exact-pay
          uri: lb://pay-service
          predicates:
            - Path=/api/v1/pay/**
`
	routes := ParseGatewayRoutes(gwYAML)
	if len(routes) != 1 || routes[0].Service != "pay-service" || routes[0].PathPrefix != "/api/v1/pay" {
		t.Fatalf("截断后仅剩 /api 的参数化或通配路由不应生成劫持全站的 /api 前缀规则，实际解析结果: %+v", routes)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"accessToken": "tok-1", "tokenTtl": 18000})
		case "/nacos/v1/cs/configs":
			if r.URL.Query().Get("search") == "blur" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"pageItems": []map[string]string{
						{"dataId": "gateway-routes.yml", "group": "DEFAULT_GROUP"},
					},
				})
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(gwYAML))
		case "/nacos/v1/ns/service/list":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"count": 3,
				"doms":  []string{"order-service", "payment-service", "pay-service"},
			})
		case "/nacos/v1/ns/instance/list":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"hosts": []interface{}{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	nc := newNacosClient(NacosConfig{
		Servers: []string{u.Host},
	})
	resolver := NewSLAServiceResolver(
		func() MonitorSLASettings { return DefaultMonitorSLASettings(nil) },
		func(ctx context.Context) (*nacosClient, error) { return nc, nil },
		nil,
	)

	got := resolver.ResolvePaths(context.Background(), []string{
		"/api/v1/payment/charge",
		"/api/v2/order/submit",
		"/api/v1/pay/refund",
	})
	if got["/api/v1/payment/charge"].Service != "payment-service" {
		t.Fatalf("/api/v1/payment/charge 不应被 /api/{version}/order/** 截断劫持，期望 payment-service，实际 %+v", got["/api/v1/payment/charge"])
	}
	if got["/api/v2/order/submit"].Service != "order-service" {
		t.Fatalf("/api/v2/order/submit 期望通过 Nacos 业务段归属 order-service，实际 %+v", got["/api/v2/order/submit"])
	}
	if got["/api/v1/pay/refund"].Service != "pay-service" || got["/api/v1/pay/refund"].Source != "gateway" {
		t.Fatalf("/api/v1/pay/refund 期望命中网关精确前缀 pay-service，实际 %+v", got["/api/v1/pay/refund"])
	}
}

func TestSLAServiceResolver_ExcludesKubeaSelfWorkloadsCrossNamespace(t *testing.T) {
	fakeK8s := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kubea",
				Namespace: "kubea-system",
				Labels:    map[string]string{"app.kubernetes.io/name": "kubea", "app.kubernetes.io/part-of": "kubea"},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kubea-server",
				Namespace: "default",
				Labels:    map[string]string{"app": "kubea-server"},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "order-service",
				Namespace: "default",
				Labels:    map[string]string{"app": "order-service"},
			},
		},
	)
	resolver := NewSLAServiceResolver(
		func() MonitorSLASettings { return DefaultMonitorSLASettings(nil) },
		nil,
		func() (kubernetes.Interface, error) { return fakeK8s, nil },
	)
	if dep, ok := resolver.ResolveDeployment(context.Background(), "kubea"); ok {
		t.Fatalf("kubea-system 中的 kubea 不应被归属为业务 Deployment: %+v", dep)
	}
	if dep, ok := resolver.ResolveDeployment(context.Background(), "kubea-server"); ok {
		t.Fatalf("default 中的 legacy kubea-server 不应被归属为业务 Deployment: %+v", dep)
	}
	if dep, ok := resolver.ResolveDeployment(context.Background(), "order-service"); !ok || dep.Namespace != "default" {
		t.Fatalf("业务服务 order-service 应正常解析至 default, got ok=%v dep=%+v", ok, dep)
	}
}
