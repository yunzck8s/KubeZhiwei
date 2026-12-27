package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

func logTestService(namespace, name string, port int32) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: corev1.ServiceSpec{
		Ports: []corev1.ServicePort{{Port: port, Protocol: corev1.ProtocolTCP}},
	}}
}

func logTestResolver(cfg *config.LogOOMAutoDumpConfig, client kubernetes.Interface) *LogBackendResolver {
	r := NewLogBackendResolver(cfg)
	r.getClient = func(string) (kubernetes.Interface, error) { return client, nil }
	return r
}

func TestLogBackendResolver_DetectServicesWithoutVersion(t *testing.T) {
	cases := []struct {
		namespace, name string
		port            int32
		kind            BackendType
		endpoint        string
	}{
		{"prometheus", "loki", 3100, BackendLokiStandalone, config.DefaultLokiStandaloneEndpoint},
		{"prometheus", "loki-distributed-gateway", 80, BackendLokiCluster, config.DefaultLokiClusterEndpoint},
		{"vmks", "vlc-victoria-logs-cluster-vlselect", 9471, BackendVLogCluster, config.DefaultVLogClusterEndpoint},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			client := fake.NewSimpleClientset(logTestService(tc.namespace, tc.name, tc.port))
			r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
			backend, err := r.ResolveForCluster(context.Background(), "test")
			if err != nil {
				t.Fatal(err)
			}
			if backend.Type() != tc.kind || r.cache["test"].endpoint != tc.endpoint {
				t.Fatalf("resolved = %#v, want %s %s", r.cache["test"], tc.kind, tc.endpoint)
			}
			if len(client.Actions()) != 3 {
				t.Fatalf("actions = %v, want exactly three Service gets", client.Actions())
			}
			for _, action := range client.Actions() {
				if !action.Matches("get", "services") {
					t.Errorf("unexpected discovery action: %v", action)
				}
			}
		})
	}
}

func TestLogBackendResolver_DiscoveryErrors(t *testing.T) {
	wrongPort := logTestService("prometheus", "loki", 9095)
	wrongProtocol := logTestService("prometheus", "loki", 3100)
	wrongProtocol.Spec.Ports[0].Protocol = corev1.ProtocolUDP
	cases := []struct {
		name    string
		objects []runtime.Object
		apiErr  error
		want    string
	}{
		{name: "missing", want: "未发现支持的日志组件"},
		{name: "ambiguous", objects: []runtime.Object{logTestService("prometheus", "loki", 3100), logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)}, want: "多个日志组件"},
		{name: "port", objects: []runtime.Object{wrongPort}, want: "缺少 TCP 3100"},
		{name: "protocol", objects: []runtime.Object{wrongProtocol}, want: "缺少 TCP 3100"},
		{name: "forbidden", apiErr: apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "loki", errors.New("denied")), want: "forbidden"},
		{name: "api_timeout", apiErr: context.DeadlineExceeded, want: "deadline exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(tc.objects...)
			if tc.apiErr != nil {
				client.PrependReactor("get", "services", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, tc.apiErr })
			}
			r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
			if _, err := r.ResolveForCluster(context.Background(), "test"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if len(r.cache) != 0 {
				t.Fatal("failed discovery must not be cached")
			}
		})
	}
}

func TestLogBackendResolver_ForceSkipsDiscoveryAndPreservesConfig(t *testing.T) {
	for _, kind := range []BackendType{BackendLokiStandalone, BackendLokiCluster, BackendVLogCluster} {
		t.Run(string(kind), func(t *testing.T) {
			ep := config.LogBackendEndpointConfig{Endpoint: "http://custom-backend", Timeout: 7, TenantID: "custom-tenant", AuthToken: "custom-token"}
			r := NewLogBackendResolver(&config.LogOOMAutoDumpConfig{ForceBackend: string(kind), Backends: config.LogBackendsConfig{LokiStandalone: ep, LokiCluster: ep, VLogCluster: ep}})
			r.getClient = func(string) (kubernetes.Interface, error) {
				t.Fatal("forced backend accessed Kubernetes")
				return nil, nil
			}
			b, err := r.ResolveForCluster(context.Background(), "unregistered")
			if err != nil {
				t.Fatal(err)
			}
			if b.Type() != kind || r.cache["unregistered"].endpoint != ep.Endpoint {
				t.Fatalf("wrong forced result: %#v", r.cache)
			}
			switch c := b.(type) {
			case *LokiClient:
				if c.timeout != 7*time.Second || (kind == BackendLokiCluster && c.tenantID != ep.TenantID) {
					t.Fatal("Loki settings not preserved")
				}
			case *VLogClient:
				if c.timeout != 7*time.Second || c.authToken != ep.AuthToken {
					t.Fatal("VLog settings not preserved")
				}
			}
		})
	}
	r := NewLogBackendResolver(&config.LogOOMAutoDumpConfig{ForceBackend: "invalid"})
	if _, err := r.ResolveForCluster(context.Background(), "test"); err == nil {
		t.Fatal("invalid force_backend accepted")
	}
}

func TestLogBackendResolver_CacheAndRetry(t *testing.T) {
	client := fake.NewSimpleClientset()
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
	ctx := context.Background()
	if _, err := r.ResolveForCluster(ctx, "test"); err == nil {
		t.Fatal("missing backend should fail")
	}
	serviceResource := corev1.SchemeGroupVersion.WithResource("services")
	if err := client.Tracker().Create(serviceResource, logTestService("prometheus", "loki", 3100), "prometheus"); err != nil {
		t.Fatal(err)
	}
	first, err := r.ResolveForCluster(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Tracker().Delete(serviceResource, "prometheus", "loki"); err != nil {
		t.Fatal(err)
	}
	if err := client.Tracker().Create(serviceResource, logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471), "vmks"); err != nil {
		t.Fatal(err)
	}
	actions := len(client.Actions())
	second, err := r.ResolveForCluster(ctx, "test")
	if err != nil || first != second || len(client.Actions()) != actions {
		t.Fatalf("cache miss: %v, actions=%d", err, len(client.Actions()))
	}
	cached := r.cache["test"]
	cached.expiresAt = time.Now().Add(-time.Second)
	r.cache["test"] = cached
	third, err := r.ResolveForCluster(ctx, "test")
	if err != nil || third.Type() != BackendVLogCluster || len(client.Actions()) != actions+3 {
		t.Fatalf("expired cache not refreshed: backend=%v, err=%v", third, err)
	}
}

func TestLogBackendResolver_ConcurrentResultsShareClient(t *testing.T) {
	client := fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
	const n = 8
	results := make(chan LogQueryBackend, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			backend, err := r.ResolveForCluster(context.Background(), "test")
			if err != nil {
				t.Error(err)
				return
			}
			results <- backend
		}()
	}
	wg.Wait()
	close(results)
	for backend := range results {
		if backend != r.cache["test"].backend {
			t.Fatal("concurrent callers received different clients")
		}
	}
}

func TestLogBackendResolver_NormalizedClusterSharesCache(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"test": {}}, defaultCluster: "test"}
	client := fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
	for _, name := range []string{"", "legacy-name", "test"} {
		if _, err := r.ResolveForCluster(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.cache) != 1 || len(client.Actions()) != 3 {
		t.Fatalf("normalized cluster should share cache: caches=%d, actions=%d", len(r.cache), len(client.Actions()))
	}
}

func TestLogBackendResolver_ParallelRequestsRespectCancellation(t *testing.T) {
	started := make(chan struct{}, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, client)
	done := make(chan error, 1)
	go func() { _, err := r.ResolveForCluster(ctx, "test"); done <- err }()
	for i := 0; i < 3; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("the three Service requests did not start concurrently")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("discovery did not respect cancellation")
	}
	if len(r.cache) != 0 {
		t.Fatal("canceled discovery cached a backend")
	}
}
