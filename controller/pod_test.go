package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func setupMockK8sForPodDetail(t *testing.T, handler http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig() error = %v", err)
	}

	savedMap := service.K8s.ClientMap
	t.Cleanup(func() { service.K8s.ClientMap = savedMap })
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{
		"test-cluster": cs,
	}
	return &hits
}

func callGetPodDetail(t *testing.T, target string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, target, nil)

	Pod.GetPodDetail(ctx)

	var env struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not valid JSON (%d): %v, body=%q", rec.Code, err, rec.Body.String())
	}
	return rec, env.Msg
}

func TestGetPodDetail_ValidationRejectsMissingOrInvalidParams(t *testing.T) {
	hits := setupMockK8sForPodDetail(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	cases := []struct {
		name     string
		query    string
		wantSub1 string
		wantSub2 string
	}{
		{
			name:     "missing_both",
			query:    "?cluster=test-cluster",
			wantSub1: "pod_name",
			wantSub2: "namespace",
		},
		{
			name:     "wrong_field_name_instead_of_pod_name",
			query:    "?cluster=test-cluster&namespace=default&name=demo-pod",
			wantSub1: "pod_name",
			wantSub2: "Pod 名称",
		},
		{
			name:     "whitespace_namespace",
			query:    "?cluster=test-cluster&pod_name=demo-pod&namespace=%20%20",
			wantSub1: "namespace",
			wantSub2: "命名空间",
		},
		{
			name:     "invalid_namespace",
			query:    "?cluster=test-cluster&pod_name=demo-pod&namespace=BAD_NS",
			wantSub1: "namespace",
		},
		{
			name:     "invalid_pod_name",
			query:    "?cluster=test-cluster&pod_name=BAD_POD/1&namespace=default",
			wantSub1: "pod_name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			rec, msg := callGetPodDetail(t, "/api/k8s/pod/detail"+tc.query)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if !strings.Contains(msg, tc.wantSub1) {
				t.Errorf("msg = %q, want substring %q", msg, tc.wantSub1)
			}
			if tc.wantSub2 != "" && !strings.Contains(msg, tc.wantSub2) {
				t.Errorf("msg = %q, want substring %q", msg, tc.wantSub2)
			}
			if gotHits := hits.Load() - before; gotHits != 0 {
				t.Errorf("k8s API hits = %d, want 0 (invalid input must not hit apiserver)", gotHits)
			}
		})
	}
}

func TestGetPodDetail_NotFoundReturns404InsteadOf500(t *testing.T) {
	setupMockK8sForPodDetail(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure,
			Message:  `pods "ghost-pod" not found`,
			Reason:   metav1.StatusReasonNotFound,
			Code:     http.StatusNotFound,
		})
	})

	rec, msg := callGetPodDetail(t, "/api/k8s/pod/detail?cluster=test-cluster&namespace=default&pod_name=ghost-pod")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(msg, "ghost-pod") {
		t.Errorf("msg = %q, want pod name mentioned", msg)
	}
}

func TestGetPodDetail_SuccessIncludesStaticPodSubdomainName(t *testing.T) {
	setupMockK8sForPodDetail(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(corev1.Pod{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-10.0.0.155", Namespace: "kube-system"},
		})
	})

	rec, _ := callGetPodDetail(t, "/api/k8s/pod/detail?cluster=test-cluster&namespace=kube-system&pod_name=kube-apiserver-10.0.0.155")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestGetPods_NodeFilterMetricSortAndMetricsDownFallback(t *testing.T) {
	var metricsDown atomic.Bool
	setupMockK8sForPodDetail(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:              "pod-small",
							Namespace:         "default",
							CreationTimestamp: metav1.Unix(100, 0),
						},
						Spec: corev1.PodSpec{NodeName: "node-a"},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:              "pod-big",
							Namespace:         "default",
							CreationTimestamp: metav1.Unix(200, 0),
						},
						Spec: corev1.PodSpec{NodeName: "node-a"},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:              "pod-completed",
							Namespace:         "default",
							CreationTimestamp: metav1.Unix(300, 0),
						},
						Spec: corev1.PodSpec{NodeName: "node-a"},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:              "pod-other-node",
							Namespace:         "default",
							CreationTimestamp: metav1.Unix(400, 0),
						},
						Spec: corev1.PodSpec{NodeName: "node-b"},
					},
				},
			})
		case "/apis/metrics.k8s.io/v1beta1/pods":
			if metricsDown.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"status":"Failure","message":"metrics API not found"}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"items": [
					{"metadata":{"name":"pod-small","namespace":"default"},"containers":[{"usage":{"cpu":"10m","memory":"32Mi"}}]},
					{"metadata":{"name":"pod-big","namespace":"default"},"containers":[{"usage":{"cpu":"900m","memory":"1Gi"}}]}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	callGetPods := func(query string) (int, []string, int) {
		t.Helper()
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/pods"+query, nil)
		Pod.GetPods(ctx)

		var env struct {
			Msg  string            `json:"msg"`
			Data *service.PodsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("invalid JSON (%d): %v", rec.Code, err)
		}
		var names []string
		total := 0
		if env.Data != nil {
			total = env.Data.Total
			for _, it := range env.Data.Items {
				names = append(names, it.Name)
			}
		}
		return rec.Code, names, total
	}

	code, names, total := callGetPods("?cluster=test-cluster&node_name=node-a&sort_by=memory&sort_order=asc&limit=0&page=1")
	if code != http.StatusOK || total != 3 {
		t.Fatalf("code=%d total=%d, want 200 and 3", code, total)
	}
	wantAsc := []string{"pod-small", "pod-big", "pod-completed"}
	if strings.Join(names, ",") != strings.Join(wantAsc, ",") {
		t.Fatalf("memory asc names = %v, want %v", names, wantAsc)
	}

	metricsDown.Store(true)
	code2, names2, total2 := callGetPods("?cluster=test-cluster&node_name=node-a&sort_by=cpu&sort_order=desc&limit=2&page=1")
	if code2 != http.StatusOK || total2 != 3 {
		t.Fatalf("metrics-down code=%d total=%d, want 200 and 3", code2, total2)
	}
	wantFallback := []string{"pod-completed", "pod-big"}
	if strings.Join(names2, ",") != strings.Join(wantFallback, ",") {
		t.Fatalf("fallback names = %v, want %v", names2, wantFallback)
	}
}

