package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	appslisters "k8s.io/client-go/listers/apps/v1"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	networkinglisters "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

func newTestInformerManager() *InformerManager {
	return &InformerManager{
		factories: make(map[string]informers.SharedInformerFactory),
		listers:   make(map[string]*ClusterListers),
		stopChs:   make(map[string]chan struct{}),
	}
}

func newTestIndexer(objs ...interface{}) cache.Indexer {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, obj := range objs {
		_ = indexer.Add(obj)
	}
	return indexer
}

func TestStripInformerObject_StripsManagedFieldsAndSecretValuesPreservingKeys(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-1",
			Namespace: "prod",
			ManagedFields: []metav1.ManagedFieldsEntry{
				{Manager: "kubectl", Operation: metav1.ManagedFieldsOperationApply},
			},
		},
	}
	gotPodObj, err := stripInformerObject(pod)
	if err != nil {
		t.Fatalf("stripInformerObject(pod) error = %v", err)
	}
	gotPod := gotPodObj.(*corev1.Pod)
	if len(gotPod.ManagedFields) != 0 {
		t.Fatalf("expected pod ManagedFields stripped, got %v", gotPod.ManagedFields)
	}

	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tls-cert",
			Namespace: "prod",
			ManagedFields: []metav1.ManagedFieldsEntry{
				{Manager: "cert-manager", Operation: metav1.ManagedFieldsOperationUpdate},
			},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			"tls.crt": []byte("super-secret-cert"),
			"tls.key": []byte("super-secret-key"),
		},
		StringData: map[string]string{
			"token": "plain-token",
		},
	}
	gotSecObj, err := stripInformerObject(sec)
	if err != nil {
		t.Fatalf("stripInformerObject(secret) error = %v", err)
	}
	gotSec := gotSecObj.(*corev1.Secret)
	if len(gotSec.ManagedFields) != 0 {
		t.Fatalf("expected secret ManagedFields stripped, got %v", gotSec.ManagedFields)
	}
	if gotSec.Type != corev1.SecretTypeTLS {
		t.Fatalf("secret Type = %q, want %q", gotSec.Type, corev1.SecretTypeTLS)
	}
	if gotSec.StringData != nil {
		t.Fatalf("expected secret StringData nil, got %v", gotSec.StringData)
	}
	if len(gotSec.Data) != 2 {
		t.Fatalf("len(secret.Data) = %d, want 2 keys preserved", len(gotSec.Data))
	}
	for _, k := range []string{"tls.crt", "tls.key"} {
		val, exists := gotSec.Data[k]
		if !exists {
			t.Fatalf("expected key %q preserved in secret.Data", k)
		}
		if val != nil {
			t.Fatalf("expected secret.Data[%q] value stripped to nil, got %v", k, val)
		}
	}

	// End-to-end check through InitClusterInformers WithTransform
	cs := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "p1",
				Namespace: "ns1",
				ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: "kube-controller", Operation: metav1.ManagedFieldsOperationUpdate},
				},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "s1",
				Namespace: "ns1",
				ManagedFields: []metav1.ManagedFieldsEntry{
					{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply},
				},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"username": []byte("admin"),
				"password": []byte("hunter2"),
			},
		},
	)
	im := newTestInformerManager()
	clusterName := "strip-e2e"
	t.Cleanup(func() { im.StopAll() })
	if err := im.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}
	if !im.WaitForCacheSync(clusterName) {
		t.Fatal("WaitForCacheSync returned false")
	}

	listers, err := im.GetListers(clusterName)
	if err != nil {
		t.Fatalf("GetListers error = %v", err)
	}
	cachedPod, err := listers.Pods.Pods("ns1").Get("p1")
	if err != nil {
		t.Fatalf("Pods.Get error = %v", err)
	}
	if len(cachedPod.ManagedFields) != 0 {
		t.Fatalf("expected cached pod ManagedFields nil, got %v", cachedPod.ManagedFields)
	}
	cachedSec, err := listers.Secrets.Secrets("ns1").Get("s1")
	if err != nil {
		t.Fatalf("Secrets.Get error = %v", err)
	}
	if len(cachedSec.ManagedFields) != 0 {
		t.Fatalf("expected cached secret ManagedFields nil, got %v", cachedSec.ManagedFields)
	}
	if cachedSec.Type != corev1.SecretTypeOpaque || len(cachedSec.Data) != 2 {
		t.Fatalf("expected secret type & 2 keys preserved, got type=%q data=%v", cachedSec.Type, cachedSec.Data)
	}
	for _, k := range []string{"username", "password"} {
		v, ok := cachedSec.Data[k]
		if !ok || v != nil {
			t.Fatalf("expected key %q preserved with nil value, ok=%v val=%v", k, ok, v)
		}
	}
}

func TestInformerManager_PerResourceSyncIsolation(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "default"}},
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e1", Namespace: "default"}, Reason: "Started"},
	)
	// Simulate RBAC Forbidden on secrets list & watch while all other resources succeed
	cs.PrependReactor("list", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", nil)
	})
	cs.PrependWatchReactor("secrets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", nil)
	})

	im := newTestInformerManager()
	clusterName := "rbac-partial"
	t.Cleanup(func() { im.StopAll() })
	if err := im.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for !(im.IsResourceSynced(clusterName, InformerPods) &&
		im.IsResourceSynced(clusterName, InformerEvents) &&
		im.IsSynced(clusterName)) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for non-denied resources to sync (pods=%v events=%v core=%v)",
				im.IsResourceSynced(clusterName, InformerPods),
				im.IsResourceSynced(clusterName, InformerEvents),
				im.IsSynced(clusterName))
		}
		time.Sleep(10 * time.Millisecond)
	}

	if im.IsResourceSynced(clusterName, InformerSecrets) {
		t.Fatal("expected RBAC-denied InformerSecrets to remain unsynced")
	}
	if !im.IsResourceSynced(clusterName, InformerPods) {
		t.Fatal("expected InformerPods to be synced despite InformerSecrets failure")
	}
	if !im.IsResourceSynced(clusterName, InformerEvents) {
		t.Fatal("expected InformerEvents to be synced despite InformerSecrets failure")
	}
	if evInf, ok := im.GetEventInformer(clusterName); !ok || evInf == nil {
		t.Fatal("expected GetEventInformer to return shared informer")
	}
	if _, ok := im.GetEventInformer("non-existent"); ok {
		t.Fatal("expected GetEventInformer to return false for unknown cluster")
	}
}

func TestAllResCache_PerResourceFallbackWithoutStampede(t *testing.T) {
	var (
		mu       sync.Mutex
		reqPaths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqPaths = append(reqPaths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/secrets" {
			_ = json.NewEncoder(w).Encode(corev1.SecretList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
				Items: []corev1.Secret{
					{ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "default"}},
					{ObjectMeta: metav1.ObjectMeta{Name: "s2", Namespace: "default"}},
				},
			})
			return
		}
		http.Error(w, "unexpected full-cluster list on synced resource: "+r.URL.Path, http.StatusInternalServerError)
	}))
	defer srv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatalf("NewForConfig error = %v", err)
	}

	clusterName := "allres-partial"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}

	InformerMgr.mu.Lock()
	InformerMgr.listers[clusterName] = &ClusterListers{
		Nodes:        corelisters.NewNodeLister(newTestIndexer(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})),
		Namespaces:   corelisters.NewNamespaceLister(newTestIndexer(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}})),
		Pods:         corelisters.NewPodLister(newTestIndexer(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "default"}}, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p2", Namespace: "default"}}, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p3", Namespace: "default"}})),
		Deployments:  appslisters.NewDeploymentLister(newTestIndexer(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "d1", Namespace: "default"}})),
		StatefulSets: appslisters.NewStatefulSetLister(newTestIndexer()),
		DaemonSets:   appslisters.NewDaemonSetLister(newTestIndexer(&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "ds1", Namespace: "kube-system"}})),
		Services:     corelisters.NewServiceLister(newTestIndexer(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "svc1", Namespace: "default"}})),
		ConfigMaps:   corelisters.NewConfigMapLister(newTestIndexer(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm1", Namespace: "default"}})),
		Secrets:      corelisters.NewSecretLister(newTestIndexer()),
		PVs:          corelisters.NewPersistentVolumeLister(newTestIndexer()),
		Jobs:         batchlisters.NewJobLister(newTestIndexer(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j1", Namespace: "default"}})),
		Ingresses:    networkinglisters.NewIngressLister(newTestIndexer(&networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "ing1", Namespace: "default"}})),
		syncedFuncs: map[InformerResource]func() bool{
			InformerNodes:        func() bool { return true },
			InformerNamespaces:   func() bool { return true },
			InformerPods:         func() bool { return true },
			InformerDeployments:  func() bool { return true },
			InformerStatefulSets: func() bool { return true },
			InformerDaemonSets:   func() bool { return true },
			InformerServices:     func() bool { return true },
			InformerConfigMaps:   func() bool { return true },
			InformerSecrets:      func() bool { return false }, // only Secrets unsynced
			InformerPVs:          func() bool { return true },
			InformerJobs:         func() bool { return true },
			InformerIngresses:    func() bool { return true },
		},
		HasSynced: func() bool { return true },
	}
	InformerMgr.mu.Unlock()
	AllResCache.InvalidateCache(clusterName)
	t.Cleanup(func() {
		AllResCache.InvalidateCache(clusterName)
		K8s.ClientMap = savedClients
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, clusterName)
		InformerMgr.mu.Unlock()
	})

	counts, err := AllResCache.GetAllNumCached(clusterName)
	if err != nil {
		t.Fatalf("GetAllNumCached error = %v", err)
	}
	want := map[string]int{
		"Nodes":        1,
		"Namespaces":   2,
		"Pods":         3,
		"Deployments":  1,
		"StatefulSets": 0,
		"DaemonSets":   1,
		"Services":     1,
		"ConfigMaps":   1,
		"Secrets":      2,
		"PVs":          0,
		"Jobs":         1,
		"Ingresses":    1,
	}
	for k, w := range want {
		if counts[k] != w {
			t.Fatalf("counts[%q] = %d, want %d", k, counts[k], w)
		}
	}

	mu.Lock()
	gotPaths := append([]string(nil), reqPaths...)
	mu.Unlock()
	if len(gotPaths) != 1 || gotPaths[0] != "/api/v1/secrets" {
		t.Fatalf("expected only [/api/v1/secrets] fallback request, got %v", gotPaths)
	}

	// Second call within TTL must hit cache without calling apiserver again
	counts2, err := AllResCache.GetAllNumCached(clusterName)
	if err != nil {
		t.Fatalf("second GetAllNumCached error = %v", err)
	}
	if counts2["Secrets"] != 2 || counts2["Pods"] != 3 {
		t.Fatalf("unexpected cached counts: %v", counts2)
	}
	mu.Lock()
	totalCalls := len(reqPaths)
	mu.Unlock()
	if totalCalls != 1 {
		t.Fatalf("expected 1 total apiserver call after cached read, got %d", totalCalls)
	}
}
