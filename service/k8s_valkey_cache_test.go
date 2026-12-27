package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

func TestPodMetrics_SharedClusterSnapshotAndNamespaceFilter(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	var metricsHits atomic.Int32
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/metrics.k8s.io/v1beta1/pods":
			metricsHits.Add(1)
			_, _ = w.Write([]byte(`{
				"items": [
					{"metadata":{"name":"a-low","namespace":"ns1"},"containers":[{"usage":{"cpu":"50m","memory":"64Mi"}}]},
					{"metadata":{"name":"a-high","namespace":"ns1"},"containers":[{"usage":{"cpu":"500m","memory":"256Mi"}}]},
					{"metadata":{"name":"b-only","namespace":"ns2"},"containers":[{"usage":{"cpu":"300m","memory":"128Mi"}}]}
				]
			}`))
		case "/api/v1/namespaces/ns1/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items: []corev1.Pod{
					makeTestPod("ns1", "a-low", "node-1", base.Add(1*time.Minute)),
					makeTestPod("ns1", "a-high", "node-1", base.Add(2*time.Minute)),
				},
			})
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
	defer func() {
		K8s.ClientMap = origClients
		K8s.SetDefaultClusterForTest("")
	}()

	// 1. Query ns1 -> fetches cluster-wide snapshot once and filters ns1 in memory
	ns1Metrics, err := PodMetrics.GetPodMetrics(cs, "ns1")
	if err != nil {
		t.Fatalf("GetPodMetrics(ns1) failed: %v", err)
	}
	if len(ns1Metrics) != 2 || metricsHits.Load() != 1 {
		t.Fatalf("expected 2 ns1 metrics and 1 cluster fetch, got len=%d hits=%d", len(ns1Metrics), metricsHits.Load())
	}
	key := store.RedisKeyK8sPodMetrics(cluster)
	if !mr.Exists(key) {
		t.Fatalf("expected Valkey key %s", key)
	}
	if ttl := mr.TTL(key); ttl <= 0 || ttl > 12*time.Second {
		t.Fatalf("expected TTL within (0, 12s], got %v", ttl)
	}

	// 2. Query ns2 -> hits shared Valkey snapshot (0 additional metrics-server hits)
	ns2Metrics, err := PodMetrics.GetPodMetrics(cs, "ns2")
	if err != nil {
		t.Fatalf("GetPodMetrics(ns2) failed: %v", err)
	}
	if len(ns2Metrics) != 1 || ns2Metrics[0].Name != "b-only" || metricsHits.Load() != 1 {
		t.Fatalf("expected 1 ns2 metric from shared snapshot, got %+v hits=%d", ns2Metrics, metricsHits.Load())
	}

	// 3. GetPodsWithOptions sort_by=cpu shares the exact same Valkey snapshot
	resp, err := Pod.GetPodsWithOptions(cs, PodListOptions{
		Namespace: "ns1",
		SortBy:    "cpu",
		SortOrder: "desc",
	})
	if err != nil {
		t.Fatalf("GetPodsWithOptions failed: %v", err)
	}
	if metricsHits.Load() != 1 {
		t.Fatalf("expected GetPodsWithOptions to reuse cached pod metrics snapshot, hits=%d", metricsHits.Load())
	}
	if got := podNames(resp.Items); !reflect.DeepEqual(got, []string{"ns1/a-high", "ns1/a-low"}) {
		t.Fatalf("sorted pods = %v, want [ns1/a-high ns1/a-low]", got)
	}

	// 4. Unmatched namespace returns non-nil empty slice
	emptyMetrics, err := PodMetrics.GetPodMetrics(cs, "non-existent-ns")
	if err != nil || emptyMetrics == nil || len(emptyMetrics) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v err=%v", emptyMetrics, err)
	}
}

func TestNodeMetrics_ValkeySnapshotAndInformerLister(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	var metricsHits, nodeAPICalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/metrics.k8s.io/v1beta1/nodes":
			hit := metricsHits.Add(1)
			sampled := time.Date(2026, 12, 21, 7, 18, int(hit), 0, time.UTC)
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
				"metadata": map[string]string{"name": "node-1"}, "timestamp": sampled,
				"usage": map[string]string{"cpu": "500m", "memory": "1Gi"},
			}}})
		case "/api/v1/nodes":
			nodeAPICalls.Add(1)
			_ = json.NewEncoder(w).Encode(corev1.NodeList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"},
				Items: []corev1.Node{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
						Status: corev1.NodeStatus{
							Capacity: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("2"),
								corev1.ResourceMemory: resource.MustParse("4Gi"),
							},
						},
					},
				},
			})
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
	defer func() {
		K8s.ClientMap = origClients
		K8s.SetDefaultClusterForTest("")
	}()

	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	_ = indexer.Add(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("4"),
				corev1.ResourceMemory: resource.MustParse("8Gi"),
			},
		},
	})

	syncedFlag := true
	InformerMgr.mu.Lock()
	InformerMgr.listers[cluster] = &ClusterListers{
		Nodes: corelisters.NewNodeLister(indexer),
		syncedFuncs: map[InformerResource]func() bool{
			InformerNodes: func() bool { return syncedFlag },
		},
	}
	InformerMgr.mu.Unlock()
	t.Cleanup(func() {
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, cluster)
		InformerMgr.mu.Unlock()
	})

	// 1. Synced Nodes lister + Valkey write
	nm1, err := NodeMetrics.GetNodeMetrics(cs)
	if err != nil {
		t.Fatalf("GetNodeMetrics failed: %v", err)
	}
	if len(nm1) != 1 || nm1[0].CPUCapMilli != 4000 || nm1[0].CPUPercent != 12 {
		t.Fatalf("unexpected lister-backed node metrics: %+v", nm1)
	}
	if nodeAPICalls.Load() != 0 {
		t.Fatalf("expected 0 /api/v1/nodes calls when InformerNodes synced, got %d", nodeAPICalls.Load())
	}
	key := store.RedisKeyK8sNodeMetrics(cluster)
	if !mr.Exists(key) {
		t.Fatalf("expected Valkey key %s", key)
	}

	// 2. Valkey cache hit
	nm2, err := NodeMetrics.GetNodeMetricsContext(context.Background(), cs)
	if err != nil || len(nm2) != 1 || metricsHits.Load() != 1 {
		t.Fatalf("expected Valkey cache hit, len=%d hits=%d err=%v", len(nm2), metricsHits.Load(), err)
	}
	if nm1[0].Timestamp != "2026-12-21T07:18:01Z" || nm2[0].Timestamp != nm1[0].Timestamp {
		t.Fatalf("cache hit must retain source timestamp: %v / %v", nm1, nm2)
	}
	mr.FastForward(metricsSnapshotCacheTTL + time.Second)
	fresh, err := NodeMetrics.GetNodeMetrics(cs)
	if err != nil || len(fresh) != 1 || fresh[0].Timestamp != "2026-12-21T07:18:02Z" {
		t.Fatalf("expired snapshot must be refreshed: %v, err=%v", fresh, err)
	}

	// 3. After DEL and unsynced InformerNodes, falls back to /api/v1/nodes
	mr.Del(key)
	syncedFlag = false
	nm3, err := NodeMetrics.GetNodeMetrics(cs)
	if err != nil {
		t.Fatalf("unsynced GetNodeMetrics failed: %v", err)
	}
	if nodeAPICalls.Load() != 1 || len(nm3) != 1 || nm3[0].CPUCapMilli != 2000 {
		t.Fatalf("expected apiserver fallback with 2000m cap, apiCalls=%d got=%+v", nodeAPICalls.Load(), nm3)
	}

	// 4. Verify fake.NewSimpleClientset nil-safe guard
	_ = fake.NewSimpleClientset()
	if _, err := NodeMetrics.GetNodeMetrics(nil); err == nil {
		t.Fatal("expected error for nil client")
	}
}

func TestOverviewSummary_SingleflightWithoutCancelAndValkeySections(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	origClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil}
	K8s.SetDefaultClusterForTest("TST-1")
	defer func() {
		K8s.ClientMap = origClients
		K8s.SetDefaultClusterForTest("")
	}()

	slaStarted := make(chan struct{})
	slaRelease := make(chan struct{})
	var slaCalls atomic.Int32
	var workCtxCancelled atomic.Bool

	svc := testSummaryService(map[string]func() (any, error){
		"meta":   func() (any, error) { return OverviewMeta{Cluster: "TST-1", K8sVersion: "v1.31.0"}, nil },
		"alerts": func() (any, error) { return OverviewAlerts{Firing: 2}, nil },
		"oom":    func() (any, error) { return OverviewOOM{Running: true}, nil },
		"backup": func() (any, error) { return OverviewBackup{TotalSchedules: 3}, nil },
		"sla": func() (any, error) {
			slaCalls.Add(1)
			close(slaStarted)
			<-slaRelease
			return OverviewSLA{Availability: 99.95, TotalRequests: 1200}, nil
		},
	})
	svc.workCtxObserver = func(workCtx context.Context, cluster, section string) {
		if section == "sla" {
			go func() {
				<-slaRelease
				if workCtx.Err() != nil {
					workCtxCancelled.Store(true)
				}
			}()
		}
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var out2 map[string]SectionEnvelope

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = svc.SummaryForClusterContext(ctx1, "TST-1")
	}()

	<-slaStarted
	wg.Add(1)
	go func() {
		defer wg.Done()
		out2 = svc.SummaryForClusterContext(context.Background(), "TST-1")
	}()

	time.Sleep(40 * time.Millisecond)
	cancel1()
	time.Sleep(40 * time.Millisecond)
	close(slaRelease)
	wg.Wait()

	if slaCalls.Load() != 1 {
		t.Fatalf("expected singleflight to deduplicate sla compute to 1 call, got %d", slaCalls.Load())
	}
	if workCtxCancelled.Load() {
		t.Fatal("expected workCtx derived via context.WithoutCancel to survive caller cancel")
	}
	if got, ok := out2["sla"].Data.(OverviewSLA); !ok || got.TotalRequests != 1200 {
		t.Fatalf("caller 2 expected OverviewSLA{TotalRequests:1200}, got %#v", out2["sla"])
	}

	// Verify Valkey holds sla, meta (with original TTLs) and NOT alerts/oom/backup
	for _, sec := range []string{"sla", "meta"} {
		k := store.RedisKeyK8sOverviewSection("TST-1", sec)
		if !mr.Exists(k) {
			t.Fatalf("expected Valkey key %s to exist", k)
		}
	}
	for _, sec := range []string{"alerts", "oom", "backup"} {
		k := store.RedisKeyK8sOverviewSection("TST-1", sec)
		if mr.Exists(k) {
			t.Fatalf("did not expect non-Valkey section %s in Valkey", k)
		}
	}
	if ttl := mr.TTL(store.RedisKeyK8sOverviewSection("TST-1", "sla")); ttl <= overviewTTLMid || ttl > overviewTTLSlow {
		t.Fatalf("sla TTL = %v, want in (%v, %v]", ttl, overviewTTLMid, overviewTTLSlow)
	}

	// Simulate Replica 2 (cold local cache, failing computers) reading Valkey with stored At timestamp
	svcReplica := testSummaryService(map[string]func() (any, error){
		"meta":   func() (any, error) { return nil, errors.New("should hit valkey") },
		"sla":    func() (any, error) { return nil, errors.New("should hit valkey") },
		"alerts": func() (any, error) { return OverviewAlerts{}, nil },
		"oom":    func() (any, error) { return OverviewOOM{}, nil },
		"backup": func() (any, error) { return OverviewBackup{}, nil },
	})
	repOut := svcReplica.SummaryForCluster("TST-1")
	if !repOut["sla"].At.Equal(out2["sla"].At) {
		t.Fatalf("replica At = %v, want stored At %v", repOut["sla"].At, out2["sla"].At)
	}
	if got, ok := repOut["meta"].Data.(OverviewMeta); !ok || got.K8sVersion != "v1.31.0" {
		t.Fatalf("replica meta = %#v", repOut["meta"])
	}

	// Stored Stale=true & At in Valkey must be preserved verbatim
	pastAt := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	QueryCacheWriteRaw(context.Background(), store.RedisKeyK8sOverviewSection("TST-1", "sla"), 30*time.Second, 0, SectionEnvelope{
		Data:  OverviewSLA{Availability: 98.2},
		At:    pastAt,
		Stale: true,
		Error: "cached stale warning",
	})
	svcStale := testSummaryService(map[string]func() (any, error){
		"sla":    func() (any, error) { return nil, errors.New("should hit valkey stale") },
		"meta":   func() (any, error) { return OverviewMeta{Cluster: "TST-1"}, nil },
		"alerts": func() (any, error) { return OverviewAlerts{}, nil },
		"oom":    func() (any, error) { return OverviewOOM{}, nil },
		"backup": func() (any, error) { return OverviewBackup{}, nil },
	})
	staleOut := svcStale.SummaryForCluster("TST-1")["sla"]
	if !staleOut.Stale || !staleOut.At.Equal(pastAt) || staleOut.Error != "cached stale warning" {
		t.Fatalf("expected stored At/Stale/Error preserved, got %+v", staleOut)
	}
	if got, ok := staleOut.Data.(OverviewSLA); !ok || got.Availability != 98.2 {
		t.Fatalf("expected OverviewSLA{Availability:98.2}, got %#v", staleOut.Data)
	}
}
