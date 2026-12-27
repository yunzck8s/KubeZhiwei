package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

func newEventIndexer(events ...*corev1.Event) cache.Indexer {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, ev := range events {
		_ = indexer.Add(ev)
	}
	return indexer
}

func makeTestEvent(ns, name, evType, kind, objName, reason string, ts time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
		},
		Type:          evType,
		Reason:        reason,
		Message:       reason + " message",
		Count:         1,
		LastTimestamp: metav1.NewTime(ts),
		InvolvedObject: corev1.ObjectReference{
			Kind:      kind,
			Name:      objName,
			Namespace: ns,
		},
	}
}

func TestGetEvents_ReadsFromListerWhenSyncedWithoutHittingAPIServer(t *testing.T) {
	var apiCalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalled.Store(true)
		http.Error(w, "unexpected apiserver call", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("NewForConfig error = %v", err)
	}

	clusterName := "test-events-lister"
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	indexer := newEventIndexer(
		makeTestEvent("ns-a", "ev-1", "Normal", "Pod", "web-1", "Scheduled", base.Add(1*time.Minute)),
		makeTestEvent("ns-a", "ev-2", "Warning", "Pod", "web-1", "BackOff", base.Add(3*time.Minute)),
		makeTestEvent("ns-b", "ev-3", "Warning", "Pod", "api-1", "Failed", base.Add(2*time.Minute)),
		makeTestEvent("ns-c", "ev-4", "Warning", "Deployment", "web", "ScalingReplicaSet", base.Add(4*time.Minute)),
	)

	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	InformerMgr.mu.Lock()
	InformerMgr.listers[clusterName] = &ClusterListers{
		Events: corelisters.NewEventLister(indexer),
		syncedFuncs: map[InformerResource]func() bool{
			InformerEvents: func() bool { return true },
		},
	}
	InformerMgr.mu.Unlock()
	t.Cleanup(func() {
		K8s.ClientMap = savedClients
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, clusterName)
		InformerMgr.mu.Unlock()
	})

	// 1. Cluster-wide query sorted newest-first
	resp, err := Event.GetEvents(cs, "", 10)
	if err != nil {
		t.Fatalf("GetEvents error = %v", err)
	}
	if apiCalled.Load() {
		t.Fatal("expected Events Lister cache hit, but apiserver was called")
	}
	if resp.Total != 4 || len(resp.Items) != 4 {
		t.Fatalf("Total=%d len=%d, want 4/4", resp.Total, len(resp.Items))
	}
	if resp.Items[0].Reason != "ScalingReplicaSet" || resp.Items[1].Reason != "BackOff" {
		t.Fatalf("unexpected sort order: %+v", resp.Items)
	}

	// 2. Single-namespace query with limit truncation preserves Total
	nsResp, err := Event.GetEventsContext(context.Background(), cs, "ns-a", 1)
	if err != nil {
		t.Fatalf("GetEventsContext(ns-a) error = %v", err)
	}
	if nsResp.Total != 2 || len(nsResp.Items) != 1 || nsResp.Items[0].Reason != "BackOff" {
		t.Fatalf("unexpected ns-a resp: %+v", nsResp)
	}

	// 3. Multi-namespace + Type + InvolvedObject filter
	filtResp, err := Event.GetEventsWithFilter(context.Background(), cs, EventListFilter{
		AllowedNamespaces:  []string{"ns-a", "ns-b"},
		Type:               "Warning",
		InvolvedObjectKind: "Pod",
		InvolvedObjectName: "web-1",
		Limit:              5,
	})
	if err != nil {
		t.Fatalf("GetEventsWithFilter error = %v", err)
	}
	if filtResp.Total != 1 || len(filtResp.Items) != 1 || filtResp.Items[0].Namespace != "ns-a" || filtResp.Items[0].Object != "Pod/web-1" {
		t.Fatalf("unexpected filtered resp: %+v", filtResp)
	}
	if apiCalled.Load() {
		t.Fatal("expected zero apiserver calls across all lister queries")
	}
}

func TestGetEvents_FallsBackToAPIServerWhenUnsynced(t *testing.T) {
	var (
		mu       sync.Mutex
		reqPaths []string
	)
	base := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	eventsByNS := map[string][]corev1.Event{
		"ns-a": {*makeTestEvent("ns-a", "ev-a", "Warning", "Pod", "p-a", "OOMKilling", base.Add(2*time.Minute))},
		"ns-b": {*makeTestEvent("ns-b", "ev-b", "Normal", "Pod", "p-b", "Started", base.Add(1*time.Minute))},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqPaths = append(reqPaths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		list := corev1.EventList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "EventList"}}
		switch r.URL.Path {
		case "/api/v1/events":
			list.Items = append(eventsByNS["ns-a"], eventsByNS["ns-b"]...)
		case "/api/v1/namespaces/ns-a/events":
			list.Items = eventsByNS["ns-a"]
		case "/api/v1/namespaces/ns-b/events":
			list.Items = eventsByNS["ns-b"]
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("NewForConfig error = %v", err)
	}

	clusterName := "test-events-unsynced"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	InformerMgr.mu.Lock()
	InformerMgr.listers[clusterName] = &ClusterListers{
		Events: corelisters.NewEventLister(newEventIndexer()),
		syncedFuncs: map[InformerResource]func() bool{
			InformerPods:   func() bool { return true },
			InformerEvents: func() bool { return false }, // unsynced
		},
	}
	InformerMgr.mu.Unlock()
	t.Cleanup(func() {
		K8s.ClientMap = savedClients
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, clusterName)
		InformerMgr.mu.Unlock()
	})

	resp, err := Event.GetEventsWithFilter(context.Background(), cs, EventListFilter{
		AllowedNamespaces: []string{"ns-a", "ns-b"},
		Limit:             1,
	})
	if err != nil {
		t.Fatalf("GetEventsWithFilter fallback error = %v", err)
	}
	if resp.Total != 2 || len(resp.Items) != 1 || resp.Items[0].Reason != "OOMKilling" {
		t.Fatalf("unexpected fallback resp: %+v", resp)
	}
	mu.Lock()
	calledCount := len(reqPaths)
	mu.Unlock()
	if calledCount != 2 {
		t.Fatalf("expected 2 namespace fallback API calls, got %d (%v)", calledCount, reqPaths)
	}
}

func TestEventService_UsesSharedInformerAndCleansUpHandler(t *testing.T) {
	var (
		eventsListCalls atomic.Int32
		podGetMu        sync.Mutex
		podGets         []string
	)
	watchCh := make(chan *corev1.Event, 4)
	stopWatch := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/events" && r.URL.Query().Get("watch") == "true":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case <-stopWatch:
					return
				case ev := <-watchCh:
					raw, _ := json.Marshal(ev)
					we := metav1.WatchEvent{
						Type:   string(watch.Added),
						Object: runtime.RawExtension{Raw: raw},
					}
					b, _ := json.Marshal(we)
					_, _ = w.Write(append(b, '\n'))
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
				}
			}
		case r.URL.Path == "/api/v1/events":
			eventsListCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.EventList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "EventList"},
				ListMeta: metav1.ListMeta{ResourceVersion: "1"},
			})
		case len(r.URL.Path) > len("/api/v1/namespaces/default/pods/") &&
			r.URL.Path[:len("/api/v1/namespaces/default/pods/")] == "/api/v1/namespaces/default/pods/":
			podGetMu.Lock()
			podGets = append(podGets, r.URL.Path)
			podGetMu.Unlock()
			http.NotFound(w, r) // return 404 so handleOOMEvent exits before touching disk
		default:
			// Serve empty list+watch for all other informers started by InitClusterInformers
			if r.URL.Query().Get("watch") == "true" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				select {
				case <-r.Context().Done():
				case <-stopWatch:
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"1"},"items":[]}`))
		}
	}))

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		close(stopWatch)
		srv.Close()
		t.Fatalf("NewForConfig error = %v", err)
	}

	clusterName := "shared-ev-cluster"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	defer func() {
		InformerMgr.StopCluster(clusterName)
		close(stopWatch)
		srv.Close()
		K8s.ClientMap = savedClients
	}()

	if err := InformerMgr.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for !InformerMgr.IsResourceSynced(clusterName, InformerEvents) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for InformerEvents sync")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := eventsListCalls.Load(); got != 1 {
		t.Fatalf("initial events list calls = %d, want 1", got)
	}

	sharedInf, ok := InformerMgr.GetEventInformer(clusterName)
	if !ok || sharedInf == nil {
		t.Fatal("expected GetEventInformer to return shared informer")
	}
	observerCh := make(chan string, 4)
	obsReg, err := sharedInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			if ev, ok := obj.(*corev1.Event); ok {
				observerCh <- ev.Name
			}
		},
	})
	if err != nil {
		t.Fatalf("observer AddEventHandler error = %v", err)
	}
	defer func() { _ = sharedInf.RemoveEventHandler(obsReg) }()

	ctx, cancel := context.WithCancel(context.Background())
	evSvc := NewEventService(cs)
	done := make(chan struct{})
	go func() {
		defer close(done)
		evSvc.RunWithContext(ctx)
	}()

	// Give RunWithContext a moment to attach its handler, then emit first OOM event
	time.Sleep(50 * time.Millisecond)
	watchCh <- &corev1.Event{
		TypeMeta:       metav1.TypeMeta{APIVersion: "v1", Kind: "Event"},
		ObjectMeta:     metav1.ObjectMeta{Name: "oom-1", Namespace: "default", ResourceVersion: "2"},
		Reason:         "OOMKilled",
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "pod-1", Namespace: "default"},
	}

	select {
	case name := <-observerCh:
		if name != "oom-1" {
			t.Fatalf("observer got %q, want oom-1", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for observer to see oom-1")
	}

	// Wait for EventService handler to invoke Pod.Get for pod-1
	deadline = time.Now().Add(2 * time.Second)
	for {
		podGetMu.Lock()
		n := len(podGets)
		podGetMu.Unlock()
		if n >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for EventService to process oom-1")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Cancel EventService context; handler must be removed while shared informer keeps running
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("EventService.RunWithContext did not exit on ctx cancel")
	}

	// Emit second OOM event; observer must still receive it, EventService must NOT
	watchCh <- &corev1.Event{
		TypeMeta:       metav1.TypeMeta{APIVersion: "v1", Kind: "Event"},
		ObjectMeta:     metav1.ObjectMeta{Name: "oom-2", Namespace: "default", ResourceVersion: "3"},
		Reason:         "OOMKilled",
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "pod-2", Namespace: "default"},
	}
	select {
	case name := <-observerCh:
		if name != "oom-2" {
			t.Fatalf("observer got %q, want oom-2", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared informer stopped after EventService ctx cancellation")
	}

	time.Sleep(80 * time.Millisecond)
	podGetMu.Lock()
	gotPodGets := append([]string(nil), podGets...)
	podGetMu.Unlock()
	if len(gotPodGets) != 1 {
		t.Fatalf("expected EventService handler removed after cancel (podGets=%v, want only pod-1)", gotPodGets)
	}
	if got := eventsListCalls.Load(); got != 1 {
		t.Fatalf("expected no duplicate Events informer factory (list calls=%d, want 1)", got)
	}
}
