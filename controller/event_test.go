package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestControllerGetEvents_MultiNamespaceReadsSyncedListerWithoutAPICall(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var afterSyncAPICalled atomic.Bool
	var ready atomic.Bool
	stopWatch := make(chan struct{})

	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	seedEvents := corev1.EventList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "EventList"},
		ListMeta: metav1.ListMeta{ResourceVersion: "1"},
		Items: []corev1.Event{
			{
				ObjectMeta:     metav1.ObjectMeta{Name: "e1", Namespace: "ns-a"},
				Type:           "Warning",
				Reason:         "BackOff",
				LastTimestamp:  metav1.NewTime(base.Add(2 * time.Minute)),
				InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p1", Namespace: "ns-a"},
			},
			{
				ObjectMeta:     metav1.ObjectMeta{Name: "e2", Namespace: "ns-b"},
				Type:           "Normal",
				Reason:         "Pulled",
				LastTimestamp:  metav1.NewTime(base.Add(3 * time.Minute)),
				InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p2", Namespace: "ns-b"},
			},
			{
				ObjectMeta:     metav1.ObjectMeta{Name: "e3", Namespace: "ns-secret"},
				Type:           "Warning",
				Reason:         "Forbidden",
				LastTimestamp:  metav1.NewTime(base.Add(4 * time.Minute)),
				InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p3", Namespace: "ns-secret"},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ready.Load() && r.URL.Query().Get("watch") != "true" && strings.HasSuffix(r.URL.Path, "/events") {
			afterSyncAPICalled.Store(true)
			http.Error(w, "unexpected apiserver call after sync", http.StatusInternalServerError)
			return
		}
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
		if r.URL.Path == "/api/v1/events" {
			_ = json.NewEncoder(w).Encode(seedEvents)
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"1"},"items":[]}`))
	}))

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		close(stopWatch)
		srv.Close()
		t.Fatalf("NewForConfig error = %v", err)
	}

	clusterName := "ctrl-ev-cluster"
	savedClients := service.K8s.ClientMap
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	defer func() {
		service.InformerMgr.StopCluster(clusterName)
		close(stopWatch)
		srv.Close()
		service.K8s.ClientMap = savedClients
	}()

	if err := service.InformerMgr.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !service.InformerMgr.IsResourceSynced(clusterName, service.InformerEvents) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for InformerEvents sync")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ready.Store(true)

	roleMap := make(map[string][]string)
	for _, s := range store.BuiltinRoleCatalog() {
		roleMap[s.ID] = s.Permissions
	}
	principal := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ns", Username: "ns-user", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{
			ID:         "b1",
			RoleID:     "role-namespace-viewer",
			ScopeType:  store.ScopeNamespace,
			Cluster:    clusterName,
			Namespaces: []string{"ns-a", "ns-b"},
		}},
		roleMap,
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/events?cluster="+clusterName+"&limit=10", nil)
	middle.SetPrincipal(c, principal)

	Event.GetEvents(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if afterSyncAPICalled.Load() {
		t.Fatal("expected multi-namespace GetEvents to use Events Lister without apiserver calls")
	}
	var resp struct {
		Data service.EventsResp `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal error = %v", err)
	}
	if resp.Data.Total != 2 || len(resp.Data.Items) != 2 {
		t.Fatalf("expected 2 events from ns-a & ns-b only, got %+v", resp.Data)
	}
	if resp.Data.Items[0].Namespace != "ns-b" || resp.Data.Items[1].Namespace != "ns-a" {
		t.Fatalf("unexpected order or namespace leak: %+v", resp.Data.Items)
	}
}
