package service

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestPodMetrics_ForbiddenFallbackToNamespaceEndpoint(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	var clusterHits, nsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/metrics.k8s.io/v1beta1/pods":
			clusterHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"pods.metrics.k8s.io is forbidden","reason":"Forbidden","code":403}`))
		case "/apis/metrics.k8s.io/v1beta1/namespaces/prod/pods":
			nsHits.Add(1)
			_, _ = w.Write([]byte(`{
				"items": [
					{"metadata":{"name":"api-1","namespace":"prod"},"containers":[{"usage":{"cpu":"250m","memory":"128Mi"}}]}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}

	const cluster = "TST-1"
	origClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{cluster: cs}
	K8s.SetDefaultClusterForTest(cluster)
	t.Cleanup(func() {
		K8s.ClientMap = origClients
		K8s.SetDefaultClusterForTest("")
	})

	// 1. Cluster-wide call with empty namespace still returns 403 error without namespace fallback
	if _, err := PodMetrics.GetPodMetrics(cs, ""); !isPodMetricsForbiddenError(err) {
		t.Fatalf("expected forbidden error when namespace is empty, got: %v", err)
	}
	if nsHits.Load() != 0 {
		t.Fatalf("expected 0 namespace fallback hits when namespace is empty, got %d", nsHits.Load())
	}

	// 2. Namespace-scoped call falls back on 403 and caches under TST-1:ns:prod
	metrics, err := PodMetrics.GetPodMetrics(cs, "prod")
	if err != nil {
		t.Fatalf("GetPodMetrics(prod) fallback failed: %v", err)
	}
	if len(metrics) != 1 || metrics[0].Name != "api-1" || metrics[0].Namespace != "prod" || metrics[0].CPUUsageMilli != 250 {
		t.Fatalf("unexpected fallback metrics: %+v", metrics)
	}
	if nsHits.Load() != 1 {
		t.Fatalf("expected 1 namespace metrics hit, got %d", nsHits.Load())
	}
	nsKey := store.RedisKeyK8sPodMetrics("TST-1:ns:prod")
	if !mr.Exists(nsKey) {
		t.Fatalf("expected fallback metrics cached under %s", nsKey)
	}

	// 3. Subsequent call hits cached namespace snapshot
	metrics2, err := PodMetrics.GetPodMetrics(cs, "prod")
	if err != nil || len(metrics2) != 1 || nsHits.Load() != 1 {
		t.Fatalf("expected Valkey cache hit for namespace fallback, len=%d hits=%d err=%v", len(metrics2), nsHits.Load(), err)
	}

	// 4. Direct fallback when cluster is unknown (not in K8s.ClientMap)
	K8s.ClientMap = map[string]*kubernetes.Clientset{}
	metrics3, err := PodMetrics.GetPodMetrics(cs, "prod")
	if err != nil || len(metrics3) != 1 || nsHits.Load() != 2 {
		t.Fatalf("expected direct namespace fallback when cluster unknown, len=%d hits=%d err=%v", len(metrics3), nsHits.Load(), err)
	}
}
