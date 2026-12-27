package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/service"
)

func setupBatchAndWorkloadServer(t *testing.T) (*kubernetes.Clientset, *atomic.Bool, *[]string, *sync.Mutex, func()) {
	t.Helper()
	var ready atomic.Bool
	var mu sync.Mutex
	var afterSyncPaths []string
	stopWatch := make(chan struct{})

	now := metav1.NewTime(time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC))
	depUID := types.UID("ctrl-dep-uid")
	isCtrl := true

	nodes := []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "node-1", CreationTimestamp: now}}}
	jobs := []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "prod", CreationTimestamp: now}}}
	cronJobs := []batchv1.CronJob{{ObjectMeta: metav1.ObjectMeta{Name: "cj-1", Namespace: "prod", CreationTimestamp: now}}}
	deps := []appsv1.Deployment{{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "web",
			Namespace:   "prod",
			UID:         depUID,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
	}}
	rss := []appsv1.ReplicaSet{{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web-rs-2",
			Namespace:         "prod",
			CreationTimestamp: now,
			Annotations:       map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID, Controller: &isCtrl}},
		},
	}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("watch") == "true" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-stopWatch:
			}
			return
		}
		if ready.Load() {
			mu.Lock()
			afterSyncPaths = append(afterSyncPaths, r.URL.Path)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(corev1.NodeList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: nodes})
		case "/apis/batch/v1/jobs", "/apis/batch/v1/namespaces/prod/jobs":
			_ = json.NewEncoder(w).Encode(batchv1.JobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "JobList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: jobs})
		case "/apis/batch/v1/cronjobs", "/apis/batch/v1/namespaces/prod/cronjobs":
			_ = json.NewEncoder(w).Encode(batchv1.CronJobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJobList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: cronJobs})
		case "/apis/apps/v1/deployments":
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DeploymentList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: deps})
		case "/apis/apps/v1/namespaces/prod/deployments/web":
			_ = json.NewEncoder(w).Encode(deps[0])
		case "/apis/apps/v1/replicasets", "/apis/apps/v1/namespaces/prod/replicasets":
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSetList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: rss})
		default:
			_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"1"},"items":[]}`))
		}
	}))

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		close(stopWatch)
		srv.Close()
		t.Fatalf("NewForConfig error = %v", err)
	}
	return cs, &ready, &afterSyncPaths, &mu, func() {
		close(stopWatch)
		srv.Close()
	}
}

func callControllerGET(t *testing.T, url string, handler gin.HandlerFunc) int {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, url, nil)
	handler(c)
	return w.Code
}

func TestControllerListerReads_HitAndFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cs, ready, afterSyncPaths, mu, cleanup := setupBatchAndWorkloadServer(t)
	defer cleanup()

	clusterName := "ctrl-lister-cluster"
	savedClients := service.K8s.ClientMap
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	defer func() {
		service.InformerMgr.StopCluster(clusterName)
		service.K8s.ClientMap = savedClients
	}()

	if err := service.InformerMgr.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}
	if !service.InformerMgr.WaitForCacheSync(clusterName) {
		t.Fatal("WaitForCacheSync returned false")
	}

	ready.Store(true)
	for _, tc := range []struct {
		url     string
		handler gin.HandlerFunc
	}{
		{"/api/k8s/jobs?namespace=prod&cluster=" + clusterName, Batch.GetJobs},
		{"/api/k8s/cronjobs?namespace=prod&cluster=" + clusterName, Batch.GetCronJobs},
		{"/api/k8s/node/all?cluster=" + clusterName, Deployment.GetAllNodes},
		{"/api/k8s/deployment/revisions?name=web&namespace=prod&cluster=" + clusterName, Workload.GetDeploymentRevisions},
	} {
		if code := callControllerGET(t, tc.url, tc.handler); code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", tc.url, code)
		}
	}

	mu.Lock()
	hitPaths := append([]string(nil), *afterSyncPaths...)
	*afterSyncPaths = nil
	mu.Unlock()
	if len(hitPaths) != 0 {
		t.Fatalf("expected 0 apiserver calls on synced lister hit, got %v", hitPaths)
	}

	// Stop informers to verify apiserver fallback
	service.InformerMgr.StopCluster(clusterName)
	for _, tc := range []struct {
		url     string
		handler gin.HandlerFunc
	}{
		{"/api/k8s/jobs?namespace=prod&cluster=" + clusterName, Batch.GetJobs},
		{"/api/k8s/cronjobs?namespace=prod&cluster=" + clusterName, Batch.GetCronJobs},
		{"/api/k8s/node/all?cluster=" + clusterName, Deployment.GetAllNodes},
		{"/api/k8s/deployment/revisions?name=web&namespace=prod&cluster=" + clusterName, Workload.GetDeploymentRevisions},
	} {
		if code := callControllerGET(t, tc.url, tc.handler); code != http.StatusOK {
			t.Fatalf("fallback GET %s status = %d, want 200", tc.url, code)
		}
	}

	mu.Lock()
	fbPaths := append([]string(nil), *afterSyncPaths...)
	mu.Unlock()
	if len(fbPaths) != 5 {
		t.Fatalf("expected 5 fallback apiserver calls (jobs, cronjobs, nodes, deployment, replicasets), got %v", fbPaths)
	}
}
