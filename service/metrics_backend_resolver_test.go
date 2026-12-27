package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func makeSvc(namespace, name string, port int32, proto corev1.Protocol) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{{Port: port, Protocol: proto}},
		},
	}
}

func resetMetricsOverrideEnv(t *testing.T) {
	t.Helper()
	oldEP := config.VMSelectEndpoint
	oldForce := config.MetricsBackendForce
	oldTenant := config.VMSelectTenant
	oldWH := config.GetWebhookConfig()
	t.Setenv("VMSELECT_ENDPOINT", "")
	t.Setenv("METRICS_BACKEND_FORCE", "")
	t.Setenv("ALERTMANAGER_API_URL", "")
	config.VMSelectEndpoint = config.DefaultLegacyVMSelectEndpoint
	config.MetricsBackendForce = ""
	config.VMSelectTenant = config.DefaultVMSelectTenantID
	config.SetWebhookConfig(&config.AppConfig{})
	t.Cleanup(func() {
		config.VMSelectEndpoint = oldEP
		config.MetricsBackendForce = oldForce
		config.VMSelectTenant = oldTenant
		config.SetWebhookConfig(oldWH)
	})
}

func TestMetricsBackendResolverDetectsThreeClusterServices(t *testing.T) {
	resetMetricsOverrideEnv(t)

	start := time.Unix(1700000000, 0)
	end := time.Unix(1700000600, 0)

	tests := []struct {
		name            string
		cluster         string
		metricsSvc      *corev1.Service
		amSvc           *corev1.Service
		wantType        MetricsBackendType
		wantBaseURL     string
		wantAMURL       string
		wantQueryPrefix string
		wantRangePrefix string
	}{
		{
			name:        "devtest native prometheus + alertmanager",
			cluster:     "devtest",
			metricsSvc:  makeSvc("prometheus", "prom-kube-prometheus-stack-prometheus", 9090, corev1.ProtocolTCP),
			amSvc:       makeSvc("prometheus", "prom-kube-prometheus-stack-alertmanager", 9093, corev1.ProtocolTCP),
			wantType:    MetricsBackendPrometheus,
			wantBaseURL: "http://prom-kube-prometheus-stack-prometheus.prometheus:9090",
			wantAMURL:   "http://prom-kube-prometheus-stack-alertmanager.prometheus:9093",
			wantQueryPrefix: "http://prom-kube-prometheus-stack-prometheus.prometheus:9090/api/v1/query?query=",
			wantRangePrefix: "http://prom-kube-prometheus-stack-prometheus.prometheus:9090/api/v1/query_range?query=",
		},
		{
			name:        "qatest vmselect + vmalertmanager in prometheus namespace",
			cluster:     "qatest",
			metricsSvc:  makeSvc("prometheus", "vmselect-vm-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP),
			amSvc:       makeSvc("prometheus", "vmalertmanager-vm-victoria-metrics-k8s-stack", 9093, corev1.ProtocolTCP),
			wantType:    MetricsBackendVMPrometheus,
			wantBaseURL: "http://vmselect-vm-victoria-metrics-k8s-stack.prometheus:8481",
			wantAMURL:   "http://vmalertmanager-vm-victoria-metrics-k8s-stack.prometheus:9093",
			wantQueryPrefix: "http://vmselect-vm-victoria-metrics-k8s-stack.prometheus:8481/select/0/prometheus/api/v1/query?query=",
			wantRangePrefix: "http://vmselect-vm-victoria-metrics-k8s-stack.prometheus:8481/select/0/prometheus/api/v1/query_range?query=",
		},
		{
			name:        "ms vmselect + vmalertmanager in vmks namespace",
			cluster:     "ms",
			metricsSvc:  makeSvc("vmks", "vmselect-vmks-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP),
			amSvc:       makeSvc("vmks", "vmalertmanager-vmks-victoria-metrics-k8s-stack", 9093, corev1.ProtocolTCP),
			wantType:    MetricsBackendVMKS,
			wantBaseURL: "http://vmselect-vmks-victoria-metrics-k8s-stack.vmks:8481",
			wantAMURL:   "http://vmalertmanager-vmks-victoria-metrics-k8s-stack.vmks:9093",
			wantQueryPrefix: "http://vmselect-vmks-victoria-metrics-k8s-stack.vmks:8481/select/0/prometheus/api/v1/query?query=",
			wantRangePrefix: "http://vmselect-vmks-victoria-metrics-k8s-stack.vmks:8481/select/0/prometheus/api/v1/query_range?query=",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cs := fake.NewSimpleClientset(tc.metricsSvc, tc.amSvc)
			r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(cluster string) (kubernetes.Interface, error) {
				if cluster != tc.cluster {
					return nil, fmt.Errorf("unexpected cluster: %s", cluster)
				}
				return cs, nil
			})

			b, err := r.ResolveForCluster(context.Background(), tc.cluster)
			if err != nil {
				t.Fatalf("ResolveForCluster failed: %v", err)
			}
			if b.Type() != tc.wantType {
				t.Fatalf("got backend type %s, want %s", b.Type(), tc.wantType)
			}
			if b.BaseURL != tc.wantBaseURL {
				t.Fatalf("got BaseURL %s, want %s", b.BaseURL, tc.wantBaseURL)
			}
			if b.AlertmanagerURL != tc.wantAMURL {
				t.Fatalf("got AlertmanagerURL %s, want %s", b.AlertmanagerURL, tc.wantAMURL)
			}

			qURL := b.QueryURL("up")
			if !strings.HasPrefix(qURL, tc.wantQueryPrefix) {
				t.Fatalf("QueryURL = %s, want prefix %s", qURL, tc.wantQueryPrefix)
			}
			rURL := b.QueryRangeURL("up", start, end, 60)
			if !strings.HasPrefix(rURL, tc.wantRangePrefix) {
				t.Fatalf("QueryRangeURL = %s, want prefix %s", rURL, tc.wantRangePrefix)
			}

			amURL, err := r.ResolveAlertmanagerForCluster(context.Background(), tc.cluster)
			if err != nil {
				t.Fatalf("ResolveAlertmanagerForCluster failed: %v", err)
			}
			if amURL != tc.wantAMURL {
				t.Fatalf("got resolved Alertmanager URL %s, want %s", amURL, tc.wantAMURL)
			}
		})
	}
}

func TestMetricsBackendResolverCacheAndRetry(t *testing.T) {
	resetMetricsOverrideEnv(t)

	var metricsCalls atomic.Int32
	var amCalls atomic.Int32
	cs := fake.NewSimpleClientset(
		makeSvc("prometheus", "prom-kube-prometheus-stack-prometheus", 9090, corev1.ProtocolTCP),
		makeSvc("prometheus", "prom-kube-prometheus-stack-alertmanager", 9093, corev1.ProtocolTCP),
	)
	cs.PrependReactor("get", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
		getAction := action.(k8stesting.GetAction)
		if strings.Contains(getAction.GetName(), "alertmanager") {
			amCalls.Add(1)
		} else {
			metricsCalls.Add(1)
		}
		return false, nil, nil
	})

	now := time.Now()
	r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	r.now = func() time.Time { return now }

	if _, err := r.ResolveForCluster(context.Background(), "devtest"); err != nil {
		t.Fatalf("first ResolveForCluster failed: %v", err)
	}
	firstCount := metricsCalls.Load()
	if firstCount == 0 {
		t.Fatal("expected K8s service get calls on first resolve")
	}

	// 10 分钟 TTL 内应命中缓存
	now = now.Add(5 * time.Minute)
	if _, err := r.ResolveForCluster(context.Background(), "devtest"); err != nil {
		t.Fatalf("cached ResolveForCluster failed: %v", err)
	}
	if metricsCalls.Load() != firstCount {
		t.Fatalf("expected cache hit with %d calls, got %d", firstCount, metricsCalls.Load())
	}

	// Alertmanager 同样在 10 分钟 TTL 内命中缓存
	if _, err := r.ResolveAlertmanagerForCluster(context.Background(), "devtest"); err != nil {
		t.Fatalf("first ResolveAlertmanagerForCluster failed: %v", err)
	}
	firstAMCount := amCalls.Load()
	if _, err := r.ResolveAlertmanagerForCluster(context.Background(), "devtest"); err != nil {
		t.Fatalf("cached ResolveAlertmanagerForCluster failed: %v", err)
	}
	if amCalls.Load() != firstAMCount {
		t.Fatalf("expected AM cache hit with %d calls, got %d", firstAMCount, amCalls.Load())
	}

	// 超过 10 分钟 TTL 后重新探测
	now = now.Add(6 * time.Minute)
	if _, err := r.ResolveForCluster(context.Background(), "devtest"); err != nil {
		t.Fatalf("post-TTL ResolveForCluster failed: %v", err)
	}
	if metricsCalls.Load() <= firstCount {
		t.Fatal("expected re-probe after cache expiration")
	}
}

func TestMetricsBackendResolverConcurrentCallersShareCachedResult(t *testing.T) {
	resetMetricsOverrideEnv(t)

	cs := fake.NewSimpleClientset(makeSvc("vmks", "vmselect-vmks-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP))
	r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})

	if _, err := r.ResolveForCluster(context.Background(), "ms"); err != nil {
		t.Fatalf("warm cache failed: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := r.ResolveForCluster(context.Background(), "ms")
			if err != nil {
				errs <- err
				return
			}
			if b.Type() != MetricsBackendVMKS {
				errs <- fmt.Errorf("unexpected backend %s", b.Type())
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent resolve error: %v", err)
	}
}

func TestMetricsBackendResolverNormalizedClusterSharesCache(t *testing.T) {
	resetMetricsOverrideEnv(t)

	var getCalls atomic.Int32
	cs := fake.NewSimpleClientset(makeSvc("prometheus", "vmselect-vm-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP))
	cs.PrependReactor("get", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
		getCalls.Add(1)
		return false, nil, nil
	})

	r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})

	defaultCluster := K8s.Normalize("")
	if _, err := r.ResolveForCluster(context.Background(), ""); err != nil {
		t.Fatalf("ResolveForCluster empty failed: %v", err)
	}
	countAfterFirst := getCalls.Load()

	for _, alias := range []string{"   ", defaultCluster, " " + defaultCluster + " "} {
		if _, err := r.ResolveForCluster(context.Background(), alias); err != nil {
			t.Fatalf("ResolveForCluster(%q) failed: %v", alias, err)
		}
	}
	if getCalls.Load() != countAfterFirst {
		t.Fatalf("normalized cluster names should share cache: got %d calls, want %d", getCalls.Load(), countAfterFirst)
	}
}

func TestMetricsBackendResolverHonorsCanceledCallerContext(t *testing.T) {
	resetMetricsOverrideEnv(t)

	var clientCalled atomic.Int32
	cs := fake.NewSimpleClientset(makeSvc("vmks", "vmselect-vmks-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP))
	r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
		clientCalled.Add(1)
		return cs, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := r.ResolveForCluster(ctx, "ms"); err == nil {
		t.Fatal("expected error for pre-canceled context")
	}
	if clientCalled.Load() != 0 {
		t.Fatalf("expected 0 client calls for pre-canceled context, got %d", clientCalled.Load())
	}
}

func TestMetricsBackendResolverDiscoveryErrorsNotCached(t *testing.T) {
	resetMetricsOverrideEnv(t)

	t.Run("no matching service then recovers", func(t *testing.T) {
		emptyCS := fake.NewSimpleClientset()
		validCS := fake.NewSimpleClientset(makeSvc("prometheus", "prom-kube-prometheus-stack-prometheus", 9090, corev1.ProtocolTCP))
		var useValid atomic.Bool

		r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
			if useValid.Load() {
				return validCS, nil
			}
			return emptyCS, nil
		})

		if _, err := r.ResolveForCluster(context.Background(), "devtest"); err == nil {
			t.Fatal("expected error when no metrics service exists")
		}

		useValid.Store(true)
		b, err := r.ResolveForCluster(context.Background(), "devtest")
		if err != nil {
			t.Fatalf("expected immediate retry to succeed when error is not cached: %v", err)
		}
		if b.Type() != MetricsBackendPrometheus {
			t.Fatalf("got %s, want %s", b.Type(), MetricsBackendPrometheus)
		}
	})

	t.Run("multiple matching services rejected", func(t *testing.T) {
		cs := fake.NewSimpleClientset(
			makeSvc("prometheus", "prom-kube-prometheus-stack-prometheus", 9090, corev1.ProtocolTCP),
			makeSvc("vmks", "vmselect-vmks-victoria-metrics-k8s-stack", 8481, corev1.ProtocolTCP),
		)
		r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
			return cs, nil
		})
		_, err := r.ResolveForCluster(context.Background(), "ambiguous")
		if err == nil || !strings.Contains(err.Error(), "同时存在多个") {
			t.Fatalf("expected multiple-match error, got %v", err)
		}
	})

	t.Run("wrong port or UDP protocol rejected", func(t *testing.T) {
		cs := fake.NewSimpleClientset(
			makeSvc("prometheus", "prom-kube-prometheus-stack-prometheus", 9099, corev1.ProtocolTCP),
			makeSvc("vmks", "vmselect-vmks-victoria-metrics-k8s-stack", 8481, corev1.ProtocolUDP),
		)
		r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
			return cs, nil
		})
		_, err := r.ResolveForCluster(context.Background(), "bad-port")
		if err == nil || !strings.Contains(err.Error(), "端口校验未通过") {
			t.Fatalf("expected port mismatch error, got %v", err)
		}
	})

	t.Run("non-NotFound RBAC Forbidden error propagated", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "prom-kube-prometheus-stack-prometheus", fmt.Errorf("rbac denied"))
		})
		r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
			return cs, nil
		})
		_, err := r.ResolveForCluster(context.Background(), "devtest")
		if err == nil || !strings.Contains(err.Error(), "rbac denied") {
			t.Fatalf("expected forbidden error to propagate, got %v", err)
		}
	})

	t.Run("discovery timeout enforced", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
			time.Sleep(80 * time.Millisecond)
			return true, nil, context.DeadlineExceeded
		})
		r := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
			return cs, nil
		})
		r.discoveryTimeout = 20 * time.Millisecond
		_, err := r.ResolveForCluster(context.Background(), "slow")
		if err == nil {
			t.Fatal("expected discovery timeout error")
		}
	})
}

func TestMetricsBackendResolverForceBackendAndExplicitOverrides(t *testing.T) {
	resetMetricsOverrideEnv(t)

	// 1. force_backend 无需访问 K8s client 即可直接返回对应后端与配套 Alertmanager
	r := NewMetricsBackendResolver(&config.MetricsBackendConfig{
		ForceBackend: "vm_prometheus",
	}, func(string) (kubernetes.Interface, error) {
		return nil, fmt.Errorf("should not call k8s client when force_backend is set")
	})

	b, err := r.ResolveForCluster(context.Background(), "qatest")
	if err != nil {
		t.Fatalf("force_backend ResolveForCluster failed: %v", err)
	}
	if b.Type() != MetricsBackendVMPrometheus || b.BaseURL != config.DefaultVMPrometheusEndpoint {
		t.Fatalf("unexpected forced backend: %+v", b)
	}
	amURL, err := r.ResolveAlertmanagerForCluster(context.Background(), "qatest")
	if err != nil || amURL != config.DefaultAlertmanagerVMPrometheusEndpoint {
		t.Fatalf("unexpected forced Alertmanager URL: %q err=%v", amURL, err)
	}

	// 2. 非法 force_backend 报错
	badResolver := NewMetricsBackendResolver(&config.MetricsBackendConfig{
		ForceBackend: "invalid_backend",
	}, nil)
	if _, err := badResolver.ResolveForCluster(context.Background(), "any"); err == nil {
		t.Fatal("expected error for invalid force_backend")
	}

	// 3. 显式覆写 config.VMSelectEndpoint 和 config.GetWebhookConfig().Alertmanager.APIURL 优先
	config.VMSelectEndpoint = "http://127.0.0.1:18481"
	config.GetWebhookConfig().Alertmanager.APIURL = "http://127.0.0.1:19093"

	autoResolver := NewMetricsBackendResolver(&config.MetricsBackendConfig{}, func(string) (kubernetes.Interface, error) {
		return nil, fmt.Errorf("should not call k8s client when explicit endpoint is set")
	})
	eb, err := autoResolver.ResolveForCluster(context.Background(), "any")
	if err != nil {
		t.Fatalf("explicit VMSelectEndpoint resolve failed: %v", err)
	}
	if eb.BaseURL != "http://127.0.0.1:18481" || eb.AlertmanagerURL != "http://127.0.0.1:19093" {
		t.Fatalf("explicit override mismatch: %+v", eb)
	}

	resolvedAM, err := ResolveAlertmanagerAPIURL(context.Background(), "auto")
	if err != nil || resolvedAM != "http://127.0.0.1:19093" {
		t.Fatalf("ResolveAlertmanagerAPIURL should honor GetWebhookConfig().Alertmanager.APIURL, got %q err=%v", resolvedAM, err)
	}

	// 4. "off" 显式禁用 Alertmanager 对账
	offAM, err := ResolveAlertmanagerAPIURL(context.Background(), "off")
	if err != nil || offAM != "" {
		t.Fatalf("ResolveAlertmanagerAPIURL(\"off\") should return empty string without error, got %q err=%v", offAM, err)
	}

	// 5. 本地端口转发 Prometheus (http://127.0.0.1:9090) 即使未设 METRICS_BACKEND_FORCE 也能识别为 prometheus 后端
	config.MetricsBackendForce = ""
	config.VMSelectEndpoint = "http://127.0.0.1:9090"
	pb, err := autoResolver.ResolveForCluster(context.Background(), "devtest")
	if err != nil || pb.Type() != MetricsBackendPrometheus || pb.QueryURL("up") != "http://127.0.0.1:9090/api/v1/query?query=up" {
		t.Fatalf("expected 127.0.0.1:9090 to resolve as prometheus, got %+v url=%q err=%v", pb, pb.QueryURL("up"), err)
	}

	// 6. 自定义 Endpoint 已包含 /api/v1 或 /select/0/prometheus 时不重复拼接前缀
	config.VMSelectEndpoint = "http://127.0.0.1:19090/api/v1"
	pb2, err := autoResolver.ResolveForCluster(context.Background(), "devtest")
	if err != nil || pb2.QueryURL("up") != "http://127.0.0.1:19090/api/v1/query?query=up" {
		t.Fatalf("expected /api/v1 suffix deduplication, got %q err=%v", pb2.QueryURL("up"), err)
	}
	config.VMSelectEndpoint = "http://127.0.0.1:18481/select/0/prometheus"
	vmb2, err := autoResolver.ResolveForCluster(context.Background(), "ms")
	if err != nil || vmb2.QueryURL("up") != "http://127.0.0.1:18481/select/0/prometheus/api/v1/query?query=up" {
		t.Fatalf("expected /select/0/prometheus suffix deduplication, got %q err=%v", vmb2.QueryURL("up"), err)
	}
}

func TestReconcileAMOnceUsesAutoDiscoveredAlertmanager(t *testing.T) {
	resetMetricsOverrideEnv(t)

	var hitCount atomic.Int32
	amSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/alerts" {
			hitCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"fingerprint":"fp-auto-1","labels":{"alertname":"NodeHighCPU","severity":"critical"},"annotations":{"summary":"cpu high"},"startsAt":"2026-11-10T00:00:00Z","status":{"state":"active"}}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer amSrv.Close()

	cs := fake.NewSimpleClientset(
		makeSvc("prometheus", "prom-kube-prometheus-stack-alertmanager", 9093, corev1.ProtocolTCP),
	)
	cfg := &config.MetricsBackendConfig{}
	cfg.ApplyMetricsBackendDefaults()
	cfg.Backends.Prometheus.AlertmanagerURL = amSrv.URL

	oldResolver := MetricsResolver
	MetricsResolver = NewMetricsBackendResolver(cfg, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	t.Cleanup(func() {
		MetricsResolver = oldResolver
	})

	p := newTestPipeline(t, time.Hour, nil)
	reconcileAMOnce(p, "auto", amSrv.Client(), time.Minute, &config.AppConfig{})

	if hitCount.Load() != 1 {
		t.Fatalf("expected auto-discovered Alertmanager to be queried once, got %d", hitCount.Load())
	}
}
