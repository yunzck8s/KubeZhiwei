package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	nwv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
)

func strPtr(s string) *string { return &s }

type listerTestSeed struct {
	pods        []corev1.Pod
	nodes       []corev1.Node
	namespaces  []corev1.Namespace
	services    []corev1.Service
	configMaps  []corev1.ConfigMap
	secrets     []corev1.Secret
	pvs         []corev1.PersistentVolume
	deployments []appsv1.Deployment
	stateful    []appsv1.StatefulSet
	daemonSets  []appsv1.DaemonSet
	replicaSets []appsv1.ReplicaSet
	ingresses   []nwv1.Ingress
}

func startSeedAPIServer(t *testing.T, seed listerTestSeed) (*httptest.Server, *kubernetes.Clientset, *atomic.Bool, *[]string, *sync.Mutex, func()) {
	t.Helper()
	var ready atomic.Bool
	var mu sync.Mutex
	var afterSyncPaths []string
	stopWatch := make(chan struct{})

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
			afterSyncPaths = append(afterSyncPaths, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/pods", "/api/v1/namespaces/default/pods":
			items := seed.pods
			if r.URL.Path == "/api/v1/namespaces/default/pods" {
				items = filterByNS(seed.pods, "default", func(p corev1.Pod) string { return p.Namespace })
			}
			_ = json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: items})
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(corev1.NodeList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.nodes})
		case "/api/v1/namespaces":
			_ = json.NewEncoder(w).Encode(corev1.NamespaceList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NamespaceList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.namespaces})
		case "/api/v1/services", "/api/v1/namespaces/prod/services":
			_ = json.NewEncoder(w).Encode(corev1.ServiceList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.services})
		case "/api/v1/configmaps":
			_ = json.NewEncoder(w).Encode(corev1.ConfigMapList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMapList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.configMaps})
		case "/api/v1/namespaces/prod/configmaps":
			items := filterByNS(seed.configMaps, "prod", func(cm corev1.ConfigMap) string { return cm.Namespace })
			_ = json.NewEncoder(w).Encode(corev1.ConfigMapList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMapList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: items})
		case "/api/v1/namespaces/prod/configmaps/app-cm":
			_ = json.NewEncoder(w).Encode(seed.configMaps[0])
		case "/api/v1/namespaces/default/configmaps/nacos-config":
			for _, cm := range seed.configMaps {
				if cm.Namespace == "default" && cm.Name == "nacos-config" {
					_ = json.NewEncoder(w).Encode(cm)
					return
				}
			}
			http.NotFound(w, r)
		case "/api/v1/secrets", "/api/v1/namespaces/prod/secrets":
			_ = json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.secrets})
		case "/api/v1/namespaces/prod/secrets/app-sec":
			_ = json.NewEncoder(w).Encode(seed.secrets[0])
		case "/api/v1/persistentvolumes":
			_ = json.NewEncoder(w).Encode(corev1.PersistentVolumeList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.pvs})
		case "/api/v1/persistentvolumes/pv-1":
			_ = json.NewEncoder(w).Encode(seed.pvs[0])
		case "/apis/apps/v1/deployments", "/apis/apps/v1/namespaces/prod/deployments":
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DeploymentList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.deployments})
		case "/apis/apps/v1/namespaces/default/deployments":
			items := filterByNS(seed.deployments, "default", func(d appsv1.Deployment) string { return d.Namespace })
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DeploymentList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: items})
		case "/apis/apps/v1/statefulsets", "/apis/apps/v1/namespaces/prod/statefulsets":
			_ = json.NewEncoder(w).Encode(appsv1.StatefulSetList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSetList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.stateful})
		case "/apis/apps/v1/namespaces/prod/statefulsets/sts-1":
			_ = json.NewEncoder(w).Encode(seed.stateful[0])
		case "/apis/apps/v1/daemonsets", "/apis/apps/v1/namespaces/prod/daemonsets":
			_ = json.NewEncoder(w).Encode(appsv1.DaemonSetList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DaemonSetList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.daemonSets})
		case "/apis/apps/v1/namespaces/prod/daemonsets/ds-1":
			_ = json.NewEncoder(w).Encode(seed.daemonSets[0])
		case "/apis/apps/v1/replicasets", "/apis/apps/v1/namespaces/prod/replicasets":
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSetList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.replicaSets})
		case "/apis/networking.k8s.io/v1/ingresses", "/apis/networking.k8s.io/v1/namespaces/prod/ingresses":
			_ = json.NewEncoder(w).Encode(nwv1.IngressList{TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "IngressList"}, ListMeta: metav1.ListMeta{ResourceVersion: "1"}, Items: seed.ingresses})
		case "/apis/networking.k8s.io/v1/namespaces/prod/ingresses/ing-1":
			_ = json.NewEncoder(w).Encode(seed.ingresses[0])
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
	cleanup := func() {
		close(stopWatch)
		srv.Close()
	}
	return srv, cs, &ready, &afterSyncPaths, &mu, cleanup
}

func filterByNS[T any](items []T, ns string, nsFn func(T) string) []T {
	out := make([]T, 0)
	for _, it := range items {
		if nsFn(it) == ns {
			out = append(out, it)
		}
	}
	return out
}

func buildTestSeed() listerTestSeed {
	now := metav1.NewTime(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
	depUID := types.UID("dep-uid-1")
	isCtrl := true
	return listerTestSeed{
		pods: []corev1.Pod{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "orders-pod-1",
					Namespace:         "default",
					CreationTimestamp: now,
					OwnerReferences:   []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "orders-rs-2", Controller: &isCtrl}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.1.10"},
			},
		},
		nodes: []corev1.Node{
			{ObjectMeta: metav1.ObjectMeta{Name: "node-ready", CreationTimestamp: now}},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "node-tainted", CreationTimestamp: now},
				Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "dedicated", Effect: corev1.TaintEffectNoSchedule}}},
			},
		},
		namespaces: []corev1.Namespace{
			{ObjectMeta: metav1.ObjectMeta{Name: "prod", CreationTimestamp: now}},
			{ObjectMeta: metav1.ObjectMeta{Name: "default", CreationTimestamp: now}},
		},
		services: []corev1.Service{
			{ObjectMeta: metav1.ObjectMeta{Name: "svc-1", Namespace: "prod", CreationTimestamp: now}},
		},
		configMaps: []corev1.ConfigMap{
			{ObjectMeta: metav1.ObjectMeta{Name: "app-cm", Namespace: "prod", CreationTimestamp: now}, Data: map[string]string{"k": "v"}},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "nacos-config", Namespace: "default", CreationTimestamp: now},
				Data: map[string]string{
					nacosCMURLKey:  "127.0.0.1:8848",
					nacosCMUserKey: "nacos",
					nacosCMPassKey: "pwd",
				},
			},
		},
		secrets: []corev1.Secret{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "app-sec",
					Namespace:         "prod",
					CreationTimestamp: now,
					Labels:            map[string]string{"env": "prod"},
					Annotations:       map[string]string{"note": "tls"},
					ManagedFields:     []metav1.ManagedFieldsEntry{{Manager: "kubectl"}},
				},
				Type: corev1.SecretTypeTLS,
				Data: map[string][]byte{
					"tls.crt": []byte("secret-cert"),
					"tls.key": []byte("secret-key"),
				},
			},
		},
		pvs: []corev1.PersistentVolume{
			{ObjectMeta: metav1.ObjectMeta{Name: "pv-1", CreationTimestamp: now}},
		},
		deployments: []appsv1.Deployment{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "orders",
					Namespace:         "prod",
					UID:               depUID,
					CreationTimestamp: now,
					Annotations:       map[string]string{"deployment.kubernetes.io/revision": "2"},
				},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "orders"}},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "orders-api",
					Namespace:         "default",
					CreationTimestamp: now,
				},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "orders-api"}},
				},
			},
		},
		stateful: []appsv1.StatefulSet{
			{ObjectMeta: metav1.ObjectMeta{Name: "sts-1", Namespace: "prod", CreationTimestamp: now}},
		},
		daemonSets: []appsv1.DaemonSet{
			{ObjectMeta: metav1.ObjectMeta{Name: "ds-1", Namespace: "prod", CreationTimestamp: now}},
		},
		replicaSets: []appsv1.ReplicaSet{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "orders-rs-1",
					Namespace:         "prod",
					CreationTimestamp: now,
					Annotations:       map[string]string{"deployment.kubernetes.io/revision": "1"},
					OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "orders", UID: depUID, Controller: &isCtrl}},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "orders-rs-2",
					Namespace:         "prod",
					CreationTimestamp: now,
					Annotations:       map[string]string{"deployment.kubernetes.io/revision": "2"},
					OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "orders", UID: depUID, Controller: &isCtrl}},
				},
			},
		},
		ingresses: []nwv1.Ingress{
			{ObjectMeta: metav1.ObjectMeta{Name: "ing-1", Namespace: "prod", CreationTimestamp: now}},
		},
	}
}

func assertAllServiceReads(t *testing.T, cs *kubernetes.Clientset, clusterName string, seed listerTestSeed) {
	t.Helper()

	if stsResp, err := StatefulSet.GetStatefulSets(cs, "", "prod", 0, 0); err != nil || stsResp.Total != 1 || stsResp.Items[0].Name != "sts-1" {
		t.Fatalf("GetStatefulSets = %+v, err=%v", stsResp, err)
	}
	if stsDet, err := StatefulSet.GetStatefulSetDetail(cs, "sts-1", "prod"); err != nil || stsDet.Name != "sts-1" {
		t.Fatalf("GetStatefulSetDetail = %+v, err=%v", stsDet, err)
	}
	if dsResp, err := DaemonSet.GetDaemonSets(cs, "", "prod", 0, 0); err != nil || dsResp.Total != 1 || dsResp.Items[0].Name != "ds-1" {
		t.Fatalf("GetDaemonSets = %+v, err=%v", dsResp, err)
	}
	if dsDet, err := DaemonSet.GetDaemonSetDetail(cs, "ds-1", "prod"); err != nil || dsDet.Name != "ds-1" {
		t.Fatalf("GetDaemonSetDetail = %+v, err=%v", dsDet, err)
	}
	if svcResp, err := Servicev1.GetServices(cs, "", "prod", 0, 0); err != nil || svcResp.Total != 1 || svcResp.Items[0].Name != "svc-1" {
		t.Fatalf("GetServices = %+v, err=%v", svcResp, err)
	}
	if cmResp, err := ConfigMap.GetConfigMaps(cs, "", "prod", 0, 0); err != nil || cmResp.Total != 1 || cmResp.Items[0].Name != "app-cm" {
		t.Fatalf("GetConfigMaps = %+v, err=%v", cmResp, err)
	}
	if cmDet, err := ConfigMap.GetConfigMapDetail(cs, "app-cm", "prod"); err != nil || cmDet.Data["k"] != "v" {
		t.Fatalf("GetConfigMapDetail = %+v, err=%v", cmDet, err)
	}

	secResp, err := Secret.GetSecrets(cs, "", "prod", 0, 0)
	if err != nil || secResp.Total != 1 {
		t.Fatalf("GetSecrets = %+v, err=%v", secResp, err)
	}
	wantKeys := []string{"tls.crt", "tls.key"}
	if !reflect.DeepEqual(secResp.Items[0].Keys, wantKeys) || secResp.Items[0].Type != string(corev1.SecretTypeTLS) {
		t.Fatalf("GetSecrets SecretInfo = %+v, want keys=%v type=%s", secResp.Items[0], wantKeys, corev1.SecretTypeTLS)
	}
	secDet, err := Secret.GetSecretDetail(cs, "app-sec", "prod")
	if err != nil || !reflect.DeepEqual(secDet.Keys, wantKeys) || secDet.Type != string(corev1.SecretTypeTLS) {
		t.Fatalf("GetSecretDetail = %+v, err=%v", secDet, err)
	}

	if nsResp, err := Namespace.GetNamespaces(cs, "", 0, 0); err != nil || nsResp.Total != 2 {
		t.Fatalf("GetNamespaces = %+v, err=%v", nsResp, err)
	}
	if ingResp, err := Ingress.GetIngresses(cs, "", "prod", 0, 0); err != nil || ingResp.Total != 1 || ingResp.Items[0].Name != "ing-1" {
		t.Fatalf("GetIngresses = %+v, err=%v", ingResp, err)
	}
	if ingDet, err := Ingress.GetIngressDetail(cs, "ing-1", "prod"); err != nil || ingDet.Name != "ing-1" {
		t.Fatalf("GetIngressDetail = %+v, err=%v", ingDet, err)
	}
	if pvResp, err := PV.GetPVs(cs, "", 0, 0); err != nil || pvResp.Total != 1 || pvResp.Items[0].Name != "pv-1" {
		t.Fatalf("GetPVs = %+v, err=%v", pvResp, err)
	}
	if pvDet, err := PV.GetPVDetail(cs, "pv-1"); err != nil || pvDet.Name != "pv-1" {
		t.Fatalf("GetPVDetail = %+v, err=%v", pvDet, err)
	}
	if nodes, err := Deployment.GetSchedulableNodes(cs); err != nil || !reflect.DeepEqual(nodes, []string{"node-ready"}) {
		t.Fatalf("GetSchedulableNodes = %v, err=%v", nodes, err)
	}
	if summary, err := OverviewPods.GetSummary(context.Background(), cs, clusterName, nil, false); err != nil || summary.Total != 1 {
		t.Fatalf("OverviewPods.GetSummary = %+v, err=%v", summary, err)
	}

	t.Setenv("KUBEA_NACOS_CONFIGMAP_NAMESPACE", "")
	t.Setenv("KUBEA_NACOS_CONFIGMAP_NAME", "")
	t.Setenv("KUBEA_APP_NAMESPACE", "")
	if nacosCfg, err := loadNacosConfigFromClient(context.Background(), cs); err != nil || nacosCfg.Username != "nacos" || !reflect.DeepEqual(nacosCfg.Servers, []string{"127.0.0.1:8848"}) {
		t.Fatalf("loadNacosConfigFromClient = %+v, err=%v", nacosCfg, err)
	}

	resolver := NewSLAServiceResolver(nil, nil, func() (kubernetes.Interface, error) { return cs, nil })
	if dep, ok := resolver.ResolveDeployment(context.Background(), "orders-api"); !ok || dep.Namespace != "default" {
		t.Fatalf("ResolveDeployment = %+v, ok=%v", dep, ok)
	}

	if rsItems, err := ListReplicaSetsPreferLister(context.Background(), "", cs, "prod"); err != nil || len(rsItems) != len(seed.replicaSets) {
		t.Fatalf("ListReplicaSetsPreferLister = %d items, err=%v", len(rsItems), err)
	}
}

func TestListerReads_SyncedListerHitAndSecretKeysPreserved(t *testing.T) {
	seed := buildTestSeed()
	_, cs, ready, afterSyncPaths, mu, cleanup := startSeedAPIServer(t, seed)
	defer cleanup()

	clusterName := "lister-hit-cluster"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	defer func() {
		InformerMgr.StopCluster(clusterName)
		K8s.ClientMap = savedClients
	}()

	if err := InformerMgr.InitClusterInformers(clusterName, cs); err != nil {
		t.Fatalf("InitClusterInformers error = %v", err)
	}
	if !InformerMgr.WaitForCacheSync(clusterName) {
		t.Fatal("WaitForCacheSync returned false")
	}
	ready.Store(true)

	assertAllServiceReads(t, cs, clusterName, seed)

	mu.Lock()
	called := append([]string(nil), *afterSyncPaths...)
	mu.Unlock()
	if len(called) != 0 {
		t.Fatalf("expected 0 apiserver calls when informers are synced, got %v", called)
	}
}

func TestListerReads_FallbackWhenResourceUnsynced(t *testing.T) {
	seed := buildTestSeed()
	_, cs, ready, afterSyncPaths, mu, cleanup := startSeedAPIServer(t, seed)
	defer cleanup()

	clusterName := "lister-fallback-cluster"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	defer func() { K8s.ClientMap = savedClients }()

	// Leave InformerMgr unsynced for this cluster to exercise apiserver fallback
	ready.Store(true)
	assertAllServiceReads(t, cs, clusterName, seed)

	mu.Lock()
	called := append([]string(nil), *afterSyncPaths...)
	mu.Unlock()
	if len(called) < 10 {
		t.Fatalf("expected apiserver fallback calls when unsynced, got %v", called)
	}
}

func TestOverviewPods_UsesPerResourcePodSyncIsolation(t *testing.T) {
	_, cs, ready, afterSyncPaths, mu, cleanup := startSeedAPIServer(t, listerTestSeed{})
	defer cleanup()

	clusterName := "pods-only-synced"
	savedClients := K8s.ClientMap
	K8s.ClientMap = map[string]*kubernetes.Clientset{clusterName: cs}
	InformerMgr.mu.Lock()
	InformerMgr.listers[clusterName] = &ClusterListers{
		Pods: corelisters.NewPodLister(newTestIndexer(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "prod"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		})),
		// Legacy HasSynced is false, only InformerPods is synced
		HasSynced: func() bool { return false },
		syncedFuncs: map[InformerResource]func() bool{
			InformerPods:    func() bool { return true },
			InformerSecrets: func() bool { return false },
		},
	}
	InformerMgr.mu.Unlock()
	t.Cleanup(func() {
		K8s.ClientMap = savedClients
		InformerMgr.mu.Lock()
		delete(InformerMgr.listers, clusterName)
		InformerMgr.mu.Unlock()
	})

	ready.Store(true)
	summary, err := OverviewPods.GetSummary(context.Background(), cs, clusterName, nil, false)
	if err != nil {
		t.Fatalf("GetSummary error = %v", err)
	}
	if summary.Total != 1 {
		t.Fatalf("summary.Total = %d, want 1", summary.Total)
	}
	mu.Lock()
	called := append([]string(nil), *afterSyncPaths...)
	mu.Unlock()
	if len(called) != 0 {
		t.Fatalf("expected 0 apiserver calls when InformerPods is synced, got %v", called)
	}
}
