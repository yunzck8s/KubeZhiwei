package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

func TestPaginate_OutOfRangePageReturnsEmptyWithoutPanic(t *testing.T) {
	now := time.Now()
	makeCells := func(n int) []DataCell {
		out := make([]DataCell, n)
		for i := 0; i < n; i++ {
			out[i] = deploymentCell(appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "dep-" + string(rune('a'+i)),
					CreationTimestamp: metav1.NewTime(now.Add(time.Duration(i) * time.Second)),
				},
			})
		}
		return out
	}

	t.Run("page_beyond_total_returns_empty_slice", func(t *testing.T) {
		ds := &dataSelector{
			GenericDataList: makeCells(5),
			dataSelectQuery: &DataSelectQuery{
				PaginateQuery: &PaginateQuery{Limit: 10, Page: 3},
			},
		}
		got := ds.Paginate()
		if len(got.GenericDataList) != 0 {
			t.Fatalf("len = %d, want 0", len(got.GenericDataList))
		}
	})

	t.Run("exact_boundary_startIndex_equals_len", func(t *testing.T) {
		ds := &dataSelector{
			GenericDataList: makeCells(10),
			dataSelectQuery: &DataSelectQuery{
				PaginateQuery: &PaginateQuery{Limit: 5, Page: 3}, // startIndex = 10 == len
			},
		}
		got := ds.Paginate()
		if len(got.GenericDataList) != 0 {
			t.Fatalf("len = %d, want 0", len(got.GenericDataList))
		}
	})

	t.Run("empty_list_page_2", func(t *testing.T) {
		ds := &dataSelector{
			GenericDataList: []DataCell{},
			dataSelectQuery: &DataSelectQuery{
				PaginateQuery: &PaginateQuery{Limit: 20, Page: 2},
			},
		}
		got := ds.Paginate()
		if len(got.GenericDataList) != 0 {
			t.Fatalf("len = %d, want 0", len(got.GenericDataList))
		}
	})

	t.Run("limit_zero_returns_all", func(t *testing.T) {
		ds := &dataSelector{
			GenericDataList: makeCells(4),
			dataSelectQuery: &DataSelectQuery{
				PaginateQuery: &PaginateQuery{Limit: 0, Page: 1},
			},
		}
		got := ds.Paginate()
		if len(got.GenericDataList) != 4 {
			t.Fatalf("len = %d, want 4", len(got.GenericDataList))
		}
	})
}

func makeTestPod(ns, name, node string, createdAt time.Time) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         ns,
			Name:              name,
			CreationTimestamp: metav1.NewTime(createdAt),
		},
		Spec: corev1.PodSpec{
			NodeName: node,
		},
	}
}

func podNames(items []corev1.Pod) []string {
	out := make([]string, len(items))
	for i, p := range items {
		out[i] = p.Namespace + "/" + p.Name
	}
	return out
}

func TestFilterSortAndPaginatePods_CpuAndMemorySortAndMissingPinnedBottom(t *testing.T) {
	base := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	pods := []corev1.Pod{
		makeTestPod("ns1", "pod-completed-older", "node-1", base.Add(1*time.Minute)),
		makeTestPod("ns1", "pod-zero-cpu", "node-1", base.Add(2*time.Minute)),
		makeTestPod("ns1", "pod-mid", "node-1", base.Add(3*time.Minute)),
		makeTestPod("ns1", "pod-high", "node-1", base.Add(4*time.Minute)),
		makeTestPod("ns1", "pod-pending-newer", "node-1", base.Add(5*time.Minute)),
		makeTestPod("ns2", "pod-tie-b", "node-1", base.Add(6*time.Minute)),
		makeTestPod("ns1", "pod-tie-a", "node-1", base.Add(6*time.Minute)),
		makeTestPod("ns1", "pod-other-node", "node-2", base.Add(7*time.Minute)),
	}

	metrics := map[string]PodMetric{
		"ns1/pod-zero-cpu":  {Namespace: "ns1", Name: "pod-zero-cpu", CPUUsageMilli: 0, MemUsageBytes: 64 * 1024 * 1024},
		"ns1/pod-mid":       {Namespace: "ns1", Name: "pod-mid", CPUUsageMilli: 250, MemUsageBytes: 512 * 1024 * 1024},
		"ns1/pod-high":      {Namespace: "ns1", Name: "pod-high", CPUUsageMilli: 1200, MemUsageBytes: 128 * 1024 * 1024},
		"ns1/pod-tie-a":     {Namespace: "ns1", Name: "pod-tie-a", CPUUsageMilli: 500, MemUsageBytes: 256 * 1024 * 1024},
		"ns2/pod-tie-b":     {Namespace: "ns2", Name: "pod-tie-b", CPUUsageMilli: 500, MemUsageBytes: 256 * 1024 * 1024},
		"ns1/pod-other-node": {Namespace: "ns1", Name: "pod-other-node", CPUUsageMilli: 9999, MemUsageBytes: 9999 * 1024 * 1024},
	}

	t.Run("cpu_desc_filters_node_and_pins_missing_at_bottom", func(t *testing.T) {
		resp := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "cpu",
			SortOrder: "desc",
			Limit:     0,
			Page:      1,
		}, metrics)
		if resp.Total != 7 {
			t.Fatalf("Total = %d, want 7", resp.Total)
		}
		want := []string{
			"ns1/pod-high",            // 1200m
			"ns1/pod-tie-a",           // 500m (same timestamp as ns2/pod-tie-b, ns1 < ns2)
			"ns2/pod-tie-b",           // 500m
			"ns1/pod-mid",             // 250m
			"ns1/pod-zero-cpu",        // 0m (present in metrics, BEFORE missing!)
			"ns1/pod-pending-newer",   // missing metric, newer creation time first
			"ns1/pod-completed-older", // missing metric, older creation time second
		}
		if got := podNames(resp.Items); !reflect.DeepEqual(got, want) {
			t.Fatalf("cpu desc got = %v, want %v", got, want)
		}
	})

	t.Run("cpu_asc_keeps_0m_first_and_missing_still_pinned_at_bottom", func(t *testing.T) {
		resp := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "cpu",
			SortOrder: "asc",
			Limit:     0,
			Page:      1,
		}, metrics)
		want := []string{
			"ns1/pod-zero-cpu",        // 0m MUST be first on asc
			"ns1/pod-mid",             // 250m
			"ns1/pod-tie-a",           // 500m
			"ns2/pod-tie-b",           // 500m
			"ns1/pod-high",            // 1200m
			"ns1/pod-pending-newer",   // missing metric STILL at bottom on asc!
			"ns1/pod-completed-older", // missing metric STILL at bottom on asc!
		}
		if got := podNames(resp.Items); !reflect.DeepEqual(got, want) {
			t.Fatalf("cpu asc got = %v, want %v", got, want)
		}
	})

	t.Run("memory_desc_global_sort_before_pagination", func(t *testing.T) {
		page1 := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "memory",
			SortOrder: "desc",
			Limit:     3,
			Page:      1,
		}, metrics)
		page2 := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "memory",
			SortOrder: "desc",
			Limit:     3,
			Page:      2,
		}, metrics)
		page3 := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "memory",
			SortOrder: "desc",
			Limit:     3,
			Page:      3,
		}, metrics)
		page4 := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:  "node-1",
			SortBy:    "memory",
			SortOrder: "desc",
			Limit:     3,
			Page:      4,
		}, metrics)

		if page1.Total != 7 || page4.Total != 7 {
			t.Fatalf("unexpected totals: page1=%d page4=%d", page1.Total, page4.Total)
		}
		if got := podNames(page1.Items); !reflect.DeepEqual(got, []string{"ns1/pod-mid", "ns1/pod-tie-a", "ns2/pod-tie-b"}) {
			t.Fatalf("page1 = %v", got)
		}
		if got := podNames(page2.Items); !reflect.DeepEqual(got, []string{"ns1/pod-high", "ns1/pod-zero-cpu", "ns1/pod-pending-newer"}) {
			t.Fatalf("page2 = %v", got)
		}
		if got := podNames(page3.Items); !reflect.DeepEqual(got, []string{"ns1/pod-completed-older"}) {
			t.Fatalf("page3 = %v", got)
		}
		if len(page4.Items) != 0 {
			t.Fatalf("page4 should be empty, got %v", podNames(page4.Items))
		}
	})

	t.Run("fallback_to_creation_desc_when_metrics_nil_or_empty", func(t *testing.T) {
		resp := filterSortAndPaginatePods(pods, PodListOptions{
			NodeName:   "node-1",
			FilterName: "pod-",
			SortBy:     "cpu",
			SortOrder:  "desc",
			Limit:      0,
			Page:       1,
		}, nil)
		want := []string{
			"ns1/pod-tie-a",
			"ns2/pod-tie-b",
			"ns1/pod-pending-newer",
			"ns1/pod-high",
			"ns1/pod-mid",
			"ns1/pod-zero-cpu",
			"ns1/pod-completed-older",
		}
		if got := podNames(resp.Items); !reflect.DeepEqual(got, want) {
			t.Fatalf("fallback got = %v, want %v", got, want)
		}
	})
}

func TestGetPodsWithOptions_EndToEndMockAPIServer(t *testing.T) {
	base := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	var metricsShouldFail bool
	var lastFieldSelector string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/pods":
			lastFieldSelector = r.URL.Query().Get("fieldSelector")
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items: []corev1.Pod{
					makeTestPod("default", "p-low", "worker-1", base.Add(1*time.Minute)),
					makeTestPod("default", "p-high", "worker-1", base.Add(2*time.Minute)),
					makeTestPod("default", "p-done", "worker-1", base.Add(3*time.Minute)),
				},
			})
		case "/apis/metrics.k8s.io/v1beta1/pods":
			if metricsShouldFail {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"status":"Failure","message":"metrics-server unavailable"}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"items": [
					{"metadata":{"name":"p-low","namespace":"default"},"containers":[{"usage":{"cpu":"50m","memory":"64Mi"}}]},
					{"metadata":{"name":"p-high","namespace":"default"},"containers":[{"usage":{"cpu":"800m","memory":"512Mi"}}]}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig error = %v", err)
	}

	// 1. 正常指标排序 + 节点 FieldSelector 下推
	resp, err := Pod.GetPodsWithOptions(cs, PodListOptions{
		NodeName:  "worker-1",
		SortBy:    "cpu",
		SortOrder: "desc",
		Limit:     10,
		Page:      1,
	})
	if err != nil {
		t.Fatalf("GetPodsWithOptions() error = %v", err)
	}
	if lastFieldSelector != "spec.nodeName=worker-1" {
		t.Fatalf("fieldSelector = %q, want spec.nodeName=worker-1", lastFieldSelector)
	}
	if got := podNames(resp.Items); !reflect.DeepEqual(got, []string{"default/p-high", "default/p-low", "default/p-done"}) {
		t.Fatalf("sorted items = %v", got)
	}

	// 2. metrics-server 故障时优雅降级按创建时间倒序，不返回 error
	metricsShouldFail = true
	respFallback, err := Pod.GetPodsWithOptions(cs, PodListOptions{
		NodeName:  "worker-1",
		SortBy:    "cpu",
		SortOrder: "desc",
		Limit:     10,
		Page:      1,
	})
	if err != nil {
		t.Fatalf("GetPodsWithOptions(metrics down) unexpected error = %v", err)
	}
	if got := podNames(respFallback.Items); !reflect.DeepEqual(got, []string{"default/p-done", "default/p-high", "default/p-low"}) {
		t.Fatalf("fallback items = %v", got)
	}
}

func TestGetPodsWithOptions_InformerListerPathFiltersNodeAndSortsMetrics(t *testing.T) {
	base := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	var podsAPICalled bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/pods":
			podsAPICalled = true
			w.WriteHeader(http.StatusInternalServerError)
		case "/apis/metrics.k8s.io/v1beta1/pods":
			_, _ = w.Write([]byte(`{
				"items": [
					{"metadata":{"name":"app-a","namespace":"ns1"},"containers":[{"usage":{"cpu":"120m","memory":"128Mi"}}]},
					{"metadata":{"name":"app-b","namespace":"ns2"},"containers":[{"usage":{"cpu":"750m","memory":"64Mi"}}]},
					{"metadata":{"name":"other-node-hot","namespace":"ns1"},"containers":[{"usage":{"cpu":"4000m","memory":"8Gi"}}]}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig error = %v", err)
	}

	const clusterName = "informer-lister-test"
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	cachedPods := []corev1.Pod{
		makeTestPod("ns1", "app-a", "node-target", base.Add(1*time.Minute)),
		makeTestPod("ns2", "app-b", "node-target", base.Add(2*time.Minute)),
		makeTestPod("ns1", "app-completed", "node-target", base.Add(3*time.Minute)),
		makeTestPod("ns1", "other-node-hot", "node-other", base.Add(4*time.Minute)),
	}
	for i := range cachedPods {
		p := cachedPods[i]
		if err := indexer.Add(&p); err != nil {
			t.Fatalf("indexer.Add error = %v", err)
		}
	}

	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	InformerMgr.mu.Lock()
	InformerMgr.listers[clusterName] = &ClusterListers{
		Pods:      corelisters.NewPodLister(indexer),
		HasSynced: func() bool { return true },
	}
	InformerMgr.mu.Unlock()
	t.Cleanup(func() {
		K8s.ClientMap = savedClients
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, clusterName)
		InformerMgr.mu.Unlock()
	})

	resp, err := Pod.GetPodsWithOptions(cs, PodListOptions{
		NodeName:  "node-target",
		SortBy:    "cpu",
		SortOrder: "desc",
		Limit:     0,
		Page:      1,
	})
	if err != nil {
		t.Fatalf("GetPodsWithOptions(Informer) error = %v", err)
	}
	if podsAPICalled {
		t.Fatal("expected Informer Lister cache hit, but /api/v1/pods REST endpoint was called")
	}
	if resp.Total != 3 {
		t.Fatalf("Total = %d, want 3 (other-node-hot must be excluded)", resp.Total)
	}
	want := []string{"ns2/app-b", "ns1/app-a", "ns1/app-completed"}
	if got := podNames(resp.Items); !reflect.DeepEqual(got, want) {
		t.Fatalf("Informer sorted items = %v, want %v", got, want)
	}
}

