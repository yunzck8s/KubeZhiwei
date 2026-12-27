package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

func TestCRDCatalogCache_ClientReuseValkeyAndInvalidation(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	var (
		mu             sync.Mutex
		crdListCalls   atomic.Int32
		metaListCalls  atomic.Int32
		crItemListCall atomic.Int32
		items          = map[string]unstructured.Unstructured{
			"default/w1": {
				Object: map[string]interface{}{
					"apiVersion": "demo.io/v1",
					"kind":       "Widget",
					"metadata": map[string]interface{}{
						"name":            "w1",
						"namespace":       "default",
						"generation":      int64(1),
						"resourceVersion": "1",
					},
					"spec": map[string]interface{}{"size": "small"},
				},
			},
		}
	)

	widgetCRD := makeTestCRD(
		"widgets.demo.io",
		"demo.io",
		"Widget",
		"WidgetList",
		"widgets",
		"widget",
		"Namespaced",
		[]map[string]interface{}{{"name": "v1", "served": true, "storage": true}},
		[]string{"wg"},
		nil,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions" && r.Method == http.MethodGet:
			crdListCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinitionList",
				"items":      []interface{}{widgetCRD.Object},
			})
		case p == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.demo.io" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(widgetCRD.Object)
		case p == "/apis/demo.io/v1/widgets" || p == "/apis/demo.io/v1/namespaces/default/widgets":
			// PartialObjectMetadataList vs full ListCRItems
			if stringsContainsMetadataAccept(r.Header.Get("Accept")) && r.Method == http.MethodGet {
				metaListCalls.Add(1)
				mu.Lock()
				metaItems := make([]metav1.PartialObjectMetadata, 0, len(items))
				for _, it := range items {
					metaItems = append(metaItems, metav1.PartialObjectMetadata{
						TypeMeta:   metav1.TypeMeta{APIVersion: "demo.io/v1", Kind: "Widget"},
						ObjectMeta: metav1.ObjectMeta{Name: it.GetName(), Namespace: it.GetNamespace()},
					})
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(metav1.PartialObjectMetadataList{
					TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadataList"},
					Items:    metaItems,
				})
				return
			}
			switch r.Method {
			case http.MethodGet:
				crItemListCall.Add(1)
				mu.Lock()
				rawItems := make([]interface{}, 0, len(items))
				for _, it := range items {
					rawItems = append(rawItems, it.Object)
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"apiVersion": "demo.io/v1",
					"kind":       "WidgetList",
					"items":      rawItems,
				})
			case http.MethodPost:
				var obj unstructured.Unstructured
				if err := json.NewDecoder(r.Body).Decode(&obj.Object); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				obj.SetGeneration(1)
				obj.SetResourceVersion("2")
				mu.Lock()
				items[obj.GetNamespace()+"/"+obj.GetName()] = obj
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(obj.Object)
			}
		case p == "/apis/demo.io/v1/namespaces/default/widgets/w2":
			switch r.Method {
			case http.MethodGet:
				mu.Lock()
				obj, ok := items["default/w2"]
				mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(obj.Object)
			case http.MethodPut:
				var obj unstructured.Unstructured
				if err := json.NewDecoder(r.Body).Decode(&obj.Object); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				obj.SetResourceVersion("3")
				mu.Lock()
				items["default/w2"] = obj
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(obj.Object)
			case http.MethodDelete:
				mu.Lock()
				delete(items, "default/w2")
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "Success"})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	K8s.SetDefaultClusterForTest("TST-1")
	CRD.invalidateClientCache("")
	CRD.clearLocalCountCache("")
	t.Cleanup(func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
		CRD.invalidateClientCache("")
		CRD.clearLocalCountCache("")
	})

	// 1. Per-cluster dynamic & metadata client caching (reused across calls, invalidated on restCfg swap)
	dyn1, meta1, err := CRD.getClients("TST-1")
	if err != nil {
		t.Fatalf("getClients #1 failed: %v", err)
	}
	dyn2, meta2, err := CRD.getClients("TST-1")
	if err != nil {
		t.Fatalf("getClients #2 failed: %v", err)
	}
	if dyn1 != dyn2 || meta1 != meta2 {
		t.Fatal("expected dynamic and metadata clients to be cached and reused for identical restCfg")
	}
	K8s.RestConfigMap["TST-1"] = &rest.Config{Host: srv.URL}
	dyn3, _, err := CRD.getClients("TST-1")
	if err != nil {
		t.Fatalf("getClients #3 failed: %v", err)
	}
	if dyn3 == dyn1 {
		t.Fatal("expected client cache to rebuild when *rest.Config pointer changes")
	}

	// 2. ListCRDs populates local + Valkey (Domain="crd", TTL=60s)
	list1, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #1 failed: %v", err)
	}
	if len(list1) != 1 || list1[0].InstanceCount != 1 {
		t.Fatalf("expected 1 CRD with count=1, got %+v", list1)
	}
	if crdListCalls.Load() != 1 || metaListCalls.Load() != 1 {
		t.Fatalf("expected 1 CRD list & 1 metadata list, got %d / %d", crdListCalls.Load(), metaListCalls.Load())
	}

	// Simulate cold Replica 2 (clear local countCache, keep Valkey)
	CRD.clearLocalCountCache("")
	list2, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #2 (Valkey hit) failed: %v", err)
	}
	if len(list2) != 1 || list2[0].InstanceCount != 1 {
		t.Fatalf("expected Valkey hit with count=1, got %+v", list2)
	}
	if crdListCalls.Load() != 1 || metaListCalls.Load() != 1 {
		t.Fatalf("expected Valkey cache hit with 0 new apiserver calls, got %d / %d", crdListCalls.Load(), metaListCalls.Load())
	}

	// 3. ListCRItems stays live (never cached)
	if _, err := CRD.ListCRItems("TST-1", "widgets.demo.io", "default", "", "", 1, 20); err != nil {
		t.Fatalf("ListCRItems #1 failed: %v", err)
	}
	if _, err := CRD.ListCRItems("TST-1", "widgets.demo.io", "default", "", "", 1, 20); err != nil {
		t.Fatalf("ListCRItems #2 failed: %v", err)
	}
	if crItemListCall.Load() != 2 {
		t.Fatalf("expected ListCRItems to remain live (2 calls), got %d", crItemListCall.Load())
	}

	// 4. CreateCRItem invalidates local cache and bumps Valkey crd domain version
	verBefore, _ := mr.Get("kubea:qc:{crd}:ver")
	createYAML := "apiVersion: demo.io/v1\nkind: Widget\nmetadata:\n  name: w2\n  namespace: default\nspec:\n  size: large\n"
	if _, err := CRD.CreateCRItem("TST-1", "widgets.demo.io", "default", createYAML); err != nil {
		t.Fatalf("CreateCRItem failed: %v", err)
	}
	verAfterCreate, err := mr.Get("kubea:qc:{crd}:ver")
	if err != nil || verAfterCreate == verBefore {
		t.Fatalf("expected crd domain version bump after create, before=%q after=%q err=%v", verBefore, verAfterCreate, err)
	}

	// Replica 2 receives qc:crd (simulated via ClearQueryCacheDomainVersionLocal) and sees updated count=2
	ClearQueryCacheDomainVersionLocal("crd")
	list3, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #3 failed: %v", err)
	}
	if len(list3) != 1 || list3[0].InstanceCount != 2 {
		t.Fatalf("expected count=2 after create invalidation, got %+v", list3)
	}

	// 5. UpdateCRItem & UpdateCRItemMetadata also invalidate local + Valkey
	if _, err := CRD.UpdateCRItem("TST-1", "widgets.demo.io", "default", "w2", createYAML, 1, "2"); err != nil {
		t.Fatalf("UpdateCRItem failed: %v", err)
	}
	verAfterUpdate, _ := mr.Get("kubea:qc:{crd}:ver")
	if verAfterUpdate == verAfterCreate {
		t.Fatalf("expected crd domain version bump after UpdateCRItem, still %q", verAfterUpdate)
	}

	if _, err := CRD.UpdateCRItemMetadata("TST-1", "widgets.demo.io", "default", "w2", map[string]string{"env": "prod"}, nil); err != nil {
		t.Fatalf("UpdateCRItemMetadata failed: %v", err)
	}
	verAfterMeta, _ := mr.Get("kubea:qc:{crd}:ver")
	if verAfterMeta == verAfterUpdate {
		t.Fatalf("expected crd domain version bump after UpdateCRItemMetadata, still %q", verAfterMeta)
	}

	// 6. DeleteCRItem invalidates local + Valkey -> ListCRDs returns count=1
	if err := CRD.DeleteCRItem("TST-1", "widgets.demo.io", "default", "w2"); err != nil {
		t.Fatalf("DeleteCRItem failed: %v", err)
	}
	verAfterDelete, _ := mr.Get("kubea:qc:{crd}:ver")
	if verAfterDelete == verAfterMeta {
		t.Fatalf("expected crd domain version bump after DeleteCRItem, still %q", verAfterDelete)
	}
	list4, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #4 failed: %v", err)
	}
	if len(list4) != 1 || list4[0].InstanceCount != 1 {
		t.Fatalf("expected count=1 after delete invalidation, got %+v", list4)
	}
}

func stringsContainsMetadataAccept(accept string) bool {
	return strings.Contains(accept, "PartialObjectMetadata") || strings.Contains(accept, "meta.k8s.io")
}

func TestCRDCatalogCache_StaleComputeDoesNotPoisonNewVersion(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	var (
		mu           sync.Mutex
		crdListCalls atomic.Int32
		items        = []string{"w1"}
	)

	widgetCRD := makeTestCRD(
		"widgets.demo.io",
		"demo.io",
		"Widget",
		"WidgetList",
		"widgets",
		"widget",
		"Namespaced",
		[]map[string]interface{}{{"name": "v1", "served": true, "storage": true}},
		[]string{"wg"},
		nil,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			call := crdListCalls.Add(1)
			if call == 1 {
				// Simulate a CR mutation invalidating the cache mid-flight after version "0" was captured
				mu.Lock()
				items = append(items, "w2")
				mu.Unlock()
				CRD.invalidateClusterCache("TST-1")
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinitionList",
				"items":      []interface{}{widgetCRD.Object},
			})
		case "/apis/demo.io/v1/namespaces/default/widgets":
			mu.Lock()
			metaItems := make([]metav1.PartialObjectMetadata, 0, len(items))
			for _, name := range items {
				metaItems = append(metaItems, metav1.PartialObjectMetadata{
					TypeMeta:   metav1.TypeMeta{APIVersion: "demo.io/v1", Kind: "Widget"},
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(metav1.PartialObjectMetadataList{
				TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadataList"},
				Items:    metaItems,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	K8s.SetDefaultClusterForTest("TST-1")
	CRD.invalidateClientCache("")
	CRD.clearLocalCountCache("")
	t.Cleanup(func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
		CRD.invalidateClientCache("")
		CRD.clearLocalCountCache("")
	})

	// 1st ListCRDs: mid-flight invalidation bumps version to 1; stale compute result must NOT backfill countCache under version 1
	list1, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #1 failed: %v", err)
	}
	if len(list1) != 1 {
		t.Fatalf("expected 1 CRD in list1, got %+v", list1)
	}
	verAfter, err := mr.Get("kubea:qc:{crd}:ver")
	if err != nil || verAfter != "1" {
		t.Fatalf("expected crd domain version=1 after mid-flight invalidation, got %q err=%v", verAfter, err)
	}
	CRD.cacheMu.RLock()
	_, cached := CRD.countCache["TST-1|default"]
	CRD.cacheMu.RUnlock()
	if cached {
		t.Fatal("stale ListCRDs result must not backfill local countCache after version changed mid-flight")
	}

	// 2nd ListCRDs: must recompute fresh results (count=2) and now cache under version 1
	list2, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #2 failed: %v", err)
	}
	if crdListCalls.Load() != 2 {
		t.Fatalf("expected 2nd ListCRDs to recompute from apiserver, crdListCalls=%d", crdListCalls.Load())
	}
	if len(list2) != 1 || list2[0].InstanceCount != 2 {
		t.Fatalf("expected fresh InstanceCount=2, got %+v", list2)
	}
	CRD.cacheMu.RLock()
	entry, ok := CRD.countCache["TST-1|default"]
	CRD.cacheMu.RUnlock()
	if !ok || entry.ver != "1" || len(entry.items) != 1 || entry.items[0].InstanceCount != 2 {
		t.Fatalf("expected countCache populated under ver=1 with count=2, got ok=%v entry=%+v", ok, entry)
	}
}

func TestCRDCatalogCache_NoValkeyStaleComputeDoesNotCoalesceOrPoisonLocalCache(t *testing.T) {
	prevRT := GetHARuntime()
	SetHARuntime(nil)
	ClearQueryCacheDomainVersionLocal("*")
	t.Cleanup(func() {
		SetHARuntime(prevRT)
		ClearQueryCacheDomainVersionLocal("*")
	})

	var (
		mu              sync.Mutex
		items           = []string{"w1"}
		crdListCalls    atomic.Int32
		req1Entered     = make(chan struct{})
		releaseReq1Once sync.Once
		releaseReq1     = make(chan struct{})
	)
	defer releaseReq1Once.Do(func() { close(releaseReq1) })

	widgetCRD := makeTestCRD(
		"widgets.demo.io",
		"demo.io",
		"Widget",
		"WidgetList",
		"widgets",
		"widget",
		"Namespaced",
		[]map[string]interface{}{{"name": "v1", "served": true, "storage": true}},
		[]string{"wg"},
		nil,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			crdListCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinitionList",
				"items":      []interface{}{widgetCRD.Object},
			})
		case "/apis/demo.io/v1/namespaces/default/widgets":
			mu.Lock()
			metaItems := make([]metav1.PartialObjectMetadata, 0, len(items))
			for _, name := range items {
				metaItems = append(metaItems, metav1.PartialObjectMetadata{
					TypeMeta:   metav1.TypeMeta{APIVersion: "demo.io/v1", Kind: "Widget"},
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				})
			}
			isFirst := len(metaItems) == 1
			mu.Unlock()
			if isFirst {
				close(req1Entered)
				<-releaseReq1
			}
			_ = json.NewEncoder(w).Encode(metav1.PartialObjectMetadataList{
				TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadataList"},
				Items:    metaItems,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	K8s.SetDefaultClusterForTest("TST-1")
	CRD.invalidateClientCache("")
	CRD.clearLocalCountCache("")
	t.Cleanup(func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
		CRD.invalidateClientCache("")
		CRD.clearLocalCountCache("")
	})

	type listRes struct {
		items []CRDSummary
		err   error
	}
	req1Done := make(chan listRes, 1)
	go func() {
		res, err := CRD.ListCRDs("TST-1", "default")
		req1Done <- listRes{items: res, err: err}
	}()

	<-req1Entered
	mu.Lock()
	items = append(items, "w2")
	mu.Unlock()
	CRD.invalidateClusterCache("TST-1")

	// Request 2 starts after invalidation while request 1 is still in flight:
	// even without Valkey (ver == "0"), localGen separates singleflight and returns fresh count=2.
	list2, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #2 failed: %v", err)
	}
	if len(list2) != 1 || list2[0].InstanceCount != 2 {
		t.Fatalf("expected request 2 to bypass stale singleflight and return count=2, got %+v", list2)
	}

	releaseReq1Once.Do(func() { close(releaseReq1) })
	r1 := <-req1Done
	if r1.err != nil {
		t.Fatalf("ListCRDs #1 failed: %v", r1.err)
	}
	if len(r1.items) != 1 || r1.items[0].InstanceCount != 1 {
		t.Fatalf("expected in-flight request 1 to finish with its own snapshot count=1, got %+v", r1.items)
	}

	// Request 3 must read cached fresh count=2 (stale request 1 must NOT overwrite local countCache).
	callsBefore3 := crdListCalls.Load()
	list3, err := CRD.ListCRDs("TST-1", "default")
	if err != nil {
		t.Fatalf("ListCRDs #3 failed: %v", err)
	}
	if crdListCalls.Load() != callsBefore3 {
		t.Fatalf("expected request 3 to hit fresh local countCache without APIServer call, calls %d -> %d", callsBefore3, crdListCalls.Load())
	}
	if len(list3) != 1 || list3[0].InstanceCount != 2 {
		t.Fatalf("expected request 3 to retain fresh count=2, got %+v", list3)
	}
}

func TestCRDCatalogCache_ValkeyVersionIncrFailureBypassesStaleAndCompensatesOnRecovery(t *testing.T) {
	rt, mr := setupQueryCacheTestRedis(t)

	var (
		mu       sync.Mutex
		items    = []string{"w1"}
		crdCalls atomic.Int32
	)
	widgetCRD := makeTestCRD(
		"widgets.demo.io",
		"demo.io",
		"Widget",
		"WidgetList",
		"widgets",
		"widget",
		"Namespaced",
		[]map[string]interface{}{{"name": "v1", "served": true, "storage": true}},
		[]string{"wg"},
		nil,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			crdCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinitionList",
				"items":      []interface{}{widgetCRD.Object},
			})
		case "/apis/demo.io/v1/namespaces/default/widgets":
			mu.Lock()
			metaItems := make([]metav1.PartialObjectMetadata, 0, len(items))
			for _, name := range items {
				metaItems = append(metaItems, metav1.PartialObjectMetadata{
					TypeMeta:   metav1.TypeMeta{APIVersion: "demo.io/v1", Kind: "Widget"},
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(metav1.PartialObjectMetadataList{
				TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadataList"},
				Items:    metaItems,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origRest := K8s.RestConfigMap
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: srv.URL}}
	K8s.SetDefaultClusterForTest("TST-1")
	CRD.invalidateClientCache("")
	CRD.clearLocalCountCache("")
	t.Cleanup(func() {
		K8s.RestConfigMap = origRest
		K8s.SetDefaultClusterForTest("")
		CRD.invalidateClientCache("")
		CRD.clearLocalCountCache("")
	})

	// 1. Warm Valkey shared cache under v0 (InstanceCount=1)
	list1, err := CRD.ListCRDs("TST-1", "default")
	if err != nil || len(list1) != 1 || list1[0].InstanceCount != 1 {
		t.Fatalf("warm ListCRDs = (%+v, %v)", list1, err)
	}

	// 2. Inject Valkey INCR failure on kubea:qc:{crd}:ver during invalidation
	hook := &faultInjectRedisHook{
		failCmdKeyPrefix: "incr " + store.RedisKeyQueryCacheVer(crdCacheDomain),
		failErr:          errors.New("valkey incr timeout"),
	}
	hook.active.Store(true)
	rt.Redis.Client().AddHook(hook)

	mu.Lock()
	items = append(items, "w2")
	mu.Unlock()
	CRD.invalidateClusterCache("TST-1")

	// 3. While INCR still fails: ListCRDs must bypass stale Valkey v0 (count=1), return fresh count=2,
	//    and refuse to backfill local countCache under stale v0.
	list2, err := CRD.ListCRDs("TST-1", "default")
	if err != nil || len(list2) != 1 || list2[0].InstanceCount != 2 {
		t.Fatalf("ListCRDs during pending bump = (%+v, %v), want count=2", list2, err)
	}
	CRD.cacheMu.RLock()
	_, localCached := CRD.countCache["TST-1|default"]
	CRD.cacheMu.RUnlock()
	if localCached {
		t.Fatal("must not backfill local countCache while domain version bump is pending")
	}

	// The writing replica retries without triggering a catalog read.
	retryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	ps := rt.Redis.Subscribe(retryCtx, store.RedisChannelInvalidate)
	defer ps.Close()
	if _, err := ps.Receive(retryCtx); err != nil {
		cancel()
		t.Fatal(err)
	}
	hook.active.Store(false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runQueryCacheBumpRetryLoop(retryCtx, rt.Redis.Client())
	}()
	defer func() { cancel(); <-done }()

	select {
	case msg := <-ps.Channel():
		if !strings.Contains(msg.Payload, "qc:crd") {
			t.Fatalf("expected qc:crd invalidation broadcast, got %q", msg.Payload)
		}
	case <-retryCtx.Done():
		t.Fatal("timed out waiting for background qc:crd compensation")
	}
	list3, err := CRD.ListCRDs("TST-1", "default")
	if err != nil || len(list3) != 1 || list3[0].InstanceCount != 2 {
		t.Fatalf("ListCRDs after recovery = (%+v, %v), want count=2", list3, err)
	}
	if ver, gErr := mr.Get(store.RedisKeyQueryCacheVer(crdCacheDomain)); gErr != nil || ver != "1" {
		t.Fatalf("expected compensated domain version=1, got %q err=%v", ver, gErr)
	}
	CRD.cacheMu.RLock()
	ent, ok := CRD.countCache["TST-1|default"]
	CRD.cacheMu.RUnlock()
	if !ok || ent.ver != "1" || len(ent.items) != 1 || ent.items[0].InstanceCount != 2 {
		t.Fatalf("expected local countCache populated under ver=1, got ok=%v ent=%+v", ok, ent)
	}
}
