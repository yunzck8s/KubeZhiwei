package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func grafanaJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func makeGrafanaSvcWithNodePort(namespace, name string, port, nodePort int32) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeNodePort,
			Ports: []corev1.ServicePort{
				{
					Port:     port,
					NodePort: nodePort,
					Protocol: corev1.ProtocolTCP,
				},
			},
		},
	}
}

func makeGrafanaSecret(namespace, name, user, pass string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Data: map[string][]byte{
			"admin-user":     []byte(user),
			"admin-password": []byte(pass),
		},
	}
}

func makeGrafanaNode(name, ip string, ready bool) *corev1.Node {
	condStatus := corev1.ConditionFalse
	if ready {
		condStatus = corev1.ConditionTrue
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeInternalIP, Address: ip},
			},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: condStatus},
			},
		},
	}
}

func resetGrafanaOverrideEnv(t *testing.T) {
	t.Helper()
	origForce := config.GrafanaBackendForce
	origEP := config.GrafanaEndpoint
	origExt := config.GrafanaExternalURL
	origInCluster := config.InClusterMode
	origWH := config.GetWebhookConfig()

	t.Setenv("GRAFANA_BACKEND_FORCE", "")
	t.Setenv("GRAFANA_ENDPOINT", "")
	t.Setenv("GRAFANA_EXTERNAL_URL", "")
	config.GrafanaBackendForce = ""
	config.GrafanaEndpoint = ""
	config.GrafanaExternalURL = ""
	config.SetWebhookConfig(&config.AppConfig{})

	t.Cleanup(func() {
		config.GrafanaBackendForce = origForce
		config.GrafanaEndpoint = origEP
		config.GrafanaExternalURL = origExt
		config.InClusterMode = origInCluster
		config.SetWebhookConfig(origWH)
	})
}

func TestGrafanaBackendResolver_ThreeClustersAutoDiscoveryAndDistractorSkip(t *testing.T) {
	resetGrafanaOverrideEnv(t)

	tests := []struct {
		name         string
		cluster      string
		inCluster    bool
		objects      []corev1.Service
		extraObjects []corev1.Secret
		nodes        []*corev1.Node
		version      string
		datasources  string
		wantType     GrafanaBackendType
		wantBaseURL  string
		wantExtURL   string
		wantService  string
	}{
		{
			name:      "devtest in-cluster Service DNS + NodePort ExternalURL (v9.4.7)",
			cluster:   "devtest",
			inCluster: true,
			objects: []corev1.Service{
				*makeGrafanaSvcWithNodePort("prometheus", "prom-grafana", 80, 30090),
			},
			extraObjects: []corev1.Secret{
				*makeGrafanaSecret("prometheus", "prom-grafana", "admin", "secret-101"),
			},
			nodes: []*corev1.Node{
				makeGrafanaNode("node-not-ready", "10.0.12.100", false),
				makeGrafanaNode("node-ready", "10.0.12.101", true),
			},
			version:     "9.4.7",
			datasources: `[{"id":1,"uid":"prometheus","name":"Prometheus","type":"prometheus","isDefault":true}]`,
			wantType:    GrafanaBackendProm,
			wantBaseURL: "http://prom-grafana.prometheus:80",
			wantExtURL:  "http://10.0.12.101:30090",
			wantService: "prometheus/prom-grafana",
		},
		{
			name:      "qatest out-of-cluster NodePort fallback + skips deepflow-grafana distractor (v11.1.5)",
			cluster:   "qatest",
			inCluster: false,
			objects: []corev1.Service{
				*makeGrafanaSvcWithNodePort("prometheus", "vm-grafana", 80, 30090),
				*makeGrafanaSvcWithNodePort("deepflow", "deepflow-grafana", 80, 30236),
			},
			extraObjects: []corev1.Secret{
				*makeGrafanaSecret("prometheus", "vm-grafana", "admin", "secret-82"),
			},
			nodes: []*corev1.Node{
				makeGrafanaNode("node-82", "10.0.12.82", true),
			},
			version:     "11.1.5",
			datasources: `[{"id":1,"uid":"P4169E866C3094E38","name":"VictoriaMetrics","type":"prometheus","isDefault":true}]`,
			wantType:    GrafanaBackendVM,
			wantBaseURL: "http://10.0.12.82:30090",
			wantExtURL:  "http://10.0.12.82:30090",
			wantService: "prometheus/vm-grafana",
		},
		{
			name:      "ms out-of-cluster restHost fallback + 64-bit datasource metadata (v13.0.1)",
			cluster:   "ms",
			inCluster: false,
			objects: []corev1.Service{
				*makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30090),
			},
			extraObjects: []corev1.Secret{
				*makeGrafanaSecret("vmks", "vmks-grafana", "admin", "secret-ms"),
			},
			nodes:       nil, // 模拟无节点列表时回退解析 restConfig.Host IP
			version:     "13.0.1",
			datasources: `[{"id":3241617147052032,"uid":"PCE552EACBA88D9CD","name":"VictoriaLogs","type":"victoriametrics-logs-datasource","isDefault":false}]`,
			wantType:    GrafanaBackendVMKS,
			wantBaseURL: "http://10.0.3.43:30090",
			wantExtURL:  "http://10.0.3.43:30090",
			wantService: "vmks/vmks-grafana",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cs := fake.NewSimpleClientset()
			for i := range tc.objects {
				_, _ = cs.CoreV1().Services(tc.objects[i].Namespace).Create(context.Background(), &tc.objects[i], metav1.CreateOptions{})
			}
			for i := range tc.extraObjects {
				_, _ = cs.CoreV1().Secrets(tc.extraObjects[i].Namespace).Create(context.Background(), &tc.extraObjects[i], metav1.CreateOptions{})
			}
			for _, n := range tc.nodes {
				_, _ = cs.CoreV1().Nodes().Create(context.Background(), n, metav1.CreateOptions{})
			}

			expectedPass := string(tc.extraObjects[0].Data["admin-password"])
			r := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(cluster string) (kubernetes.Interface, error) {
				return cs, nil
			})
			r.inCluster = func() bool { return tc.inCluster }
			r.getRestHost = func(cluster string) string { return "https://10.0.3.43:6443" }
			r.httpClient = &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					user, pass, hasBasic := req.BasicAuth()
					switch req.URL.Path {
					case "/api/datasources":
						if !hasBasic || user != "admin" || pass != expectedPass {
							return grafanaJSONResponse(http.StatusUnauthorized, `{"message":"Unauthorized"}`), nil
						}
						return grafanaJSONResponse(http.StatusOK, tc.datasources), nil
					case "/api/health":
						return grafanaJSONResponse(http.StatusOK, fmt.Sprintf(`{"database":"ok","version":%q}`, tc.version)), nil
					default:
						return grafanaJSONResponse(http.StatusNotFound, `{}`), nil
					}
				}),
			}

			got, err := r.ResolveForCluster(context.Background(), tc.cluster)
			if err != nil {
				t.Fatalf("ResolveForCluster 失败: %v", err)
			}
			if got.BackendType != tc.wantType {
				t.Fatalf("BackendType = %q, want %q", got.BackendType, tc.wantType)
			}
			if got.BaseURL != tc.wantBaseURL {
				t.Fatalf("BaseURL = %q, want %q", got.BaseURL, tc.wantBaseURL)
			}
			if got.ExternalURL != tc.wantExtURL {
				t.Fatalf("ExternalURL = %q, want %q", got.ExternalURL, tc.wantExtURL)
			}
			if got.Version != tc.version {
				t.Fatalf("Version = %q, want %q", got.Version, tc.version)
			}
			if got.Service != tc.wantService {
				t.Fatalf("Service = %q, want %q", got.Service, tc.wantService)
			}

			// 校验凭据绝不外泄到序列化摘要中
			rawJSON, _ := json.Marshal(got.DatasourceSummaries())
			if strings.Contains(string(rawJSON), expectedPass) {
				t.Fatalf("凭据泄漏进 DatasourceSummaries JSON: %s", string(rawJSON))
			}
		})
	}
}

func TestGrafanaBackendResolver_CacheTTL_NoCacheOnFailure_AndSecretRotationRetry(t *testing.T) {
	resetGrafanaOverrideEnv(t)

	svc := makeGrafanaSvcWithNodePort("prometheus", "prom-grafana", 80, 30090)
	sec := makeGrafanaSecret("prometheus", "prom-grafana", "admin", "pwd-v1")
	node := makeGrafanaNode("node-1", "10.0.12.101", true)
	cs := fake.NewSimpleClientset(svc, sec, node)

	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	var failNetwork atomic.Bool
	failNetwork.Store(true)
	var activePwd atomic.Value
	activePwd.Store("pwd-v1")
	var dsCalls atomic.Int32

	r := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	r.inCluster = func() bool { return true }
	r.now = func() time.Time { return now }
	r.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if failNetwork.Load() {
				return nil, fmt.Errorf("dial tcp timeout")
			}
			_, pass, ok := req.BasicAuth()
			want := activePwd.Load().(string)
			switch req.URL.Path {
			case "/api/datasources":
				dsCalls.Add(1)
				if !ok || pass != want {
					return grafanaJSONResponse(http.StatusUnauthorized, `{"message":"Unauthorized"}`), nil
				}
				return grafanaJSONResponse(http.StatusOK, `[{"uid":"prometheus","name":"Prometheus","type":"prometheus","isDefault":true}]`), nil
			case "/api/health":
				return grafanaJSONResponse(http.StatusOK, `{"version":"9.4.7"}`), nil
			case "/api/search":
				if !ok || pass != want {
					return grafanaJSONResponse(http.StatusUnauthorized, `{"message":"Invalid password"}`), nil
				}
				return grafanaJSONResponse(http.StatusOK, `[]`), nil
			default:
				return grafanaJSONResponse(http.StatusNotFound, `{}`), nil
			}
		}),
	}

	// 1. 探测失败绝不缓存：恢复网络后下一次调用立即成功
	if _, err := r.ResolveForCluster(context.Background(), "devtest"); err == nil {
		t.Fatal("网络故障时应返回错误")
	}
	failNetwork.Store(false)
	b1, err := r.ResolveForCluster(context.Background(), "devtest")
	if err != nil {
		t.Fatalf("网络恢复后应立即探测成功（失败不缓存）: %v", err)
	}
	callsAfterFirst := dsCalls.Load()

	// 2. 10m TTL 内直接命中缓存
	now = now.Add(5 * time.Minute)
	b2, err := r.ResolveForCluster(context.Background(), "devtest")
	if err != nil || b2 != b1 {
		t.Fatalf("10m TTL 内应命中同一缓存指针: err=%v", err)
	}
	if dsCalls.Load() != callsAfterFirst {
		t.Fatalf("缓存命中期间不应重复请求 /api/datasources: got %d, want %d", dsCalls.Load(), callsAfterFirst)
	}

	// 3. 运行时 Secret 密码轮转导致 401 时，DoRequest 自动失效缓存并重读新 Secret 重试成功
	activePwd.Store("pwd-v2")
	updatedSec := makeGrafanaSecret("prometheus", "prom-grafana", "admin", "pwd-v2")
	_, err = cs.CoreV1().Secrets("prometheus").Update(context.Background(), updatedSec, metav1.UpdateOptions{})
	if err != nil {
		t.Fatalf("更新测试 Secret 失败: %v", err)
	}

	_, _, status, err := r.DoRequest(context.Background(), "devtest", http.MethodGet, "/api/search", nil, nil, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("Secret 密码轮转后 DoRequest 应自动重刷凭据并成功: status=%d, err=%v", status, err)
	}
}

func TestGrafanaBackendResolver_AmbiguityAndIngressAndForceOverride(t *testing.T) {
	resetGrafanaOverrideEnv(t)

	// 1. 同时存在两个候选 Service 时必须报歧义错误
	csAmbig := fake.NewSimpleClientset(
		makeGrafanaSvcWithNodePort("prometheus", "prom-grafana", 80, 30090),
		makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30091),
	)
	rAmbig := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return csAmbig, nil
	})
	if _, err := rAmbig.ResolveForCluster(context.Background(), "ambig"); err == nil || !strings.Contains(err.Error(), "同时存在多个 Grafana Service") {
		t.Fatalf("多候选共存应报明确歧义错误，实际: %v", err)
	}

	// 2. 配置 force_backend + Ingress 自动推断 https ExternalURL
	pathType := networkingv1.PathTypePrefix
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Namespace: "vmks", Name: "vmks-grafana-ing"},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"grafana.ms.internal"}}},
			Rules: []networkingv1.IngressRule{
				{
					Host: "grafana.ms.internal",
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/",
									PathType: &pathType,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: "vmks-grafana",
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	csIng := fake.NewSimpleClientset(
		makeGrafanaSvcWithNodePort("prometheus", "prom-grafana", 80, 30090),
		makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30091),
		ing,
	)
	rForce := NewGrafanaBackendResolver(&config.GrafanaConfig{
		ForceBackend: "vmks_grafana",
		APIToken:     "glsa_tok",
	}, func(string) (kubernetes.Interface, error) {
		return csIng, nil
	})
	rForce.inCluster = func() bool { return true }
	rForce.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") != "Bearer glsa_tok" {
				return grafanaJSONResponse(http.StatusUnauthorized, `{}`), nil
			}
			if req.URL.Path == "/api/health" {
				return grafanaJSONResponse(http.StatusOK, `{"version":"13.0.1"}`), nil
			}
			return grafanaJSONResponse(http.StatusOK, `[]`), nil
		}),
	}

	got, err := rForce.ResolveForCluster(context.Background(), "ambig")
	if err != nil {
		t.Fatalf("force_backend 应消除歧义并成功解析: %v", err)
	}
	if got.BackendType != GrafanaBackendVMKS || got.Detection != "force" {
		t.Fatalf("BackendType/Detection 不符: %+v", got)
	}
	if got.ExternalURL != "https://grafana.ms.internal" {
		t.Fatalf("Ingress ExternalURL 推断不符: got %q, want https://grafana.ms.internal", got.ExternalURL)
	}
}
