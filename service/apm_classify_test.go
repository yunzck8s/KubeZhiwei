package service

import (
	"bytes"
	"context"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApmClassify_CanonicalIconsWordBoundariesAndCategorySeparation(t *testing.T) {
	cases := []struct {
		ns       string
		kind     string
		name     string
		images   []string
		external bool
		wantCat  string
		wantTier string
		wantIcon string
		wantSrc  string
	}{
		{"external", "ExternalService", "api.openai.com", nil, true, "external", "external", "external", "external"},
		{"prod", "StatefulSet", "mongodb", []string{"mongo:7.0"}, false, "application", "datastore", "mongodb", "k8s"},
		{"argocd", "Deployment", "argocd-server", []string{"quay.io/argoproj/argocd:v2.11"}, false, "control-plane", "infra", "kubernetes", "k8s"},
		{"monitoring", "DaemonSet", "node-exporter", []string{"prom/node-exporter:v1.7"}, false, "monitoring", "infra", "prometheus", "k8s"},
		{"prod", "Deployment", "upgrade-svc", []string{"registry.local/biz/upgrade:v1"}, false, "application", "application", "service", "k8s"},
		{"prod", "StatefulSet", "rustfs", []string{"rustfs/rustfs:latest"}, false, "application", "datastore", "minio", "k8s"},
		{"middle", "StatefulSet", "valkey", []string{"valkey/valkey:8.0"}, false, "application", "datastore", "valkey", "k8s"},
		{"middle", "StatefulSet", "nacos", []string{"nacos/nacos-server:v2.3"}, false, "application", "application", "nacos", "k8s"},
		{"kubea-system", "Deployment", "kubea-agent-sidecar", []string{"kubea/sidecar:v1"}, false, "control-plane", "infra", "kubernetes", "k8s"},
		{"vmks", "StatefulSet", "vmstorage", []string{"victoriametrics/vmstorage:v1"}, false, "monitoring", "infra", "victoriametrics", "k8s"},
		{"vmks", "Deployment", "vlc-victoria-logs", []string{"victoriametrics/victoria-logs:v1"}, false, "monitoring", "infra", "victorialogs", "k8s"},
		{"vmks", "DaemonSet", "coroot-node-agent", []string{"ghcr.io/coroot/coroot-node-agent:v1"}, false, "monitoring", "infra", "coroot", "k8s"},
		{"ingress-nginx", "DaemonSet", "ingress-nginx-controller", []string{"registry.k8s.io/ingress-nginx/controller:v1.10"}, false, "control-plane", "ingress", "nginx", "k8s"},
		{"prod", "Deployment", "web-bff", []string{"docker.io/library/node:20-alpine"}, false, "application", "application", "nodejs", "k8s"},
		{"prod", "Deployment", "billing-api", []string{"golang:1.23-alpine"}, false, "application", "application", "go", "k8s"},
		{"_", "HostService", "crond", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "watchdog", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "zabbix-agent", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "keepalived", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "firewalld", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "iscsid", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "kdump", nil, false, "host-system", "infra", "systemd", "host"},
		{"_", "HostService", "postfix", nil, false, "host-system", "infra", "systemd", "host"},
	}

	for _, tc := range cases {
		cat, tier, icon, _ := classifyAppCategoryAndTier(tc.ns, tc.kind, tc.name, tc.images, tc.external)
		src := resolveAppSourceKind(tc.kind, tc.external)
		if cat != tc.wantCat || tier != tc.wantTier || icon != tc.wantIcon || src != tc.wantSrc {
			t.Errorf("%s/%s/%s: got (%s,%s,%s,%s), want (%s,%s,%s,%s)",
				tc.ns, tc.kind, tc.name, cat, tier, icon, src,
				tc.wantCat, tc.wantTier, tc.wantIcon, tc.wantSrc)
		}
	}

	// 验证 runtime metrics 与 container_application_type 升级通用 service 图标（不误覆写已有中间件如 kafka）
	bizApp := &ApmAppSnapshot{Category: "application", TierHint: "application", Icon: "service", TechName: "systemd"}
	upgradeAppTechFromRuntimeMetric(bizApp, "go", "", "go", "Go")
	if bizApp.Icon != "go" || bizApp.TechName != "Go" {
		t.Fatalf("runtime metric 应升级通用图标: %+v", bizApp)
	}
	upgradeAppTechFromAppType(bizApp, "golang")
	if bizApp.Icon != "go" || bizApp.TechSource != "app_type" {
		t.Fatalf("container_application_type 应锁定规范图标: %+v", bizApp)
	}
	kafkaApp := &ApmAppSnapshot{Category: "application", TierHint: "messaging", Icon: "kafka", TechName: "Kafka"}
	upgradeAppTechFromRuntimeMetric(kafkaApp, "jvm", "17", "java", "JVM")
	if kafkaApp.Icon != "kafka" || kafkaApp.RuntimeKind != "jvm" {
		t.Fatalf("中间件保留原图标同时应记录 JVM RuntimeKind: %+v", kafkaApp)
	}
}

func TestApmWorldBuilder_ListerLiteModeLastSeenPodIPAndNoiseFiltering(t *testing.T) {
	replicas1 := int32(1)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{
			NodeInfo:  corev1.NodeSystemInfo{MachineID: "mid-n1"},
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.10"}},
		},
	}
	appDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "biz", Name: "order-api"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas1},
	}
	appPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "biz", Name: "order-api-abc",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "order-api"}},
		},
		Spec:   corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "api", Image: "biz/order-api:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.9.10", ContainerStatuses: []corev1.ContainerStatus{{Name: "api", Ready: true}}},
	}
	payDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "biz", Name: "pay-svc"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas1},
	}
	payPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "biz", Name: "pay-svc-01",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "pay-svc"}},
		},
		Spec:   corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "pay", Image: "biz/pay-svc:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.9.20", ContainerStatuses: []corev1.ContainerStatus{{Name: "pay", Ready: true}}},
	}
	vmPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "vmks", Name: "vmagent-0"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "vmagent", Image: "victoriametrics/vmagent:v1"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.9.30", ContainerStatuses: []corev1.ContainerStatus{{Name: "vmagent", Ready: true}}},
	}

	// 验证 InformerMgr Lister 命中路径（不依赖 K8s API client List）
	cs1 := fake.NewSimpleClientset(node, appDep, appPod, payDep, payPod, vmPod)
	cluster := "TST-LISTER"
	if err := InformerMgr.InitClusterInformers(cluster, cs1); err != nil {
		t.Fatalf("InitClusterInformers 失败: %v", err)
	}
	defer InformerMgr.StopCluster(cluster)
	if !InformerMgr.WaitForCacheSync(cluster) {
		t.Fatalf("InformerMgr 未完成缓存同步")
	}

	var seenLiteQueries atomic.Int32
	var sawHeavyInLite atomic.Bool
	var apiListCalls atomic.Int32
	var podGone atomic.Bool

	dsStore := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = dsStore.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8428"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, dsStore, func(string) (kubernetes.Interface, error) {
		apiListCalls.Add(1)
		return cs1, nil
	})
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query().Get("query")
			if strings.Contains(q, "container_log_messages_total") ||
				strings.Contains(q, "container_net_tcp_retransmits_total") ||
				strings.Contains(q, "container_jvm_heap_used_bytes") ||
				strings.Contains(q, "container_go_alloc_bytes_total") {
				sawHeavyInLite.Store(true)
			}
			seenLiteQueries.Add(1)
			mkVec := func(items string) (*http.Response, error) {
				body := `{"status":"success","data":{"resultType":"vector","result":[` + items + `]}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(body)),
					Request:    req,
				}, nil
			}
			switch {
			case q == "container_application_type":
				return mkVec(`{"metric":{"machine_id":"mid-n1","container_id":"/k8s/biz/order-api-abc/api","application_type":"golang"},"value":[1700000000,"1"]}`)
			case strings.Contains(q, "container_http_requests_total"):
				return mkVec(
					`{"metric":{"proto":"http","app_id":"/k8s/biz/order-api","destination":"10.244.9.20:8080","actual_destination":"10.244.9.20:8080","status":"200"},"value":[1700000000,"5.0"]},` +
						// Cilium health :4240 与 vmagent 抓取 :9100 噪音必须剔除
						`{"metric":{"proto":"http","app_id":"/k8s/biz/order-api","destination":"10.244.9.99:4240","actual_destination":"10.244.9.99:4240","status":"200"},"value":[1700000000,"2.0"]},` +
						`{"metric":{"proto":"http","app_id":"/k8s/vmks/vmagent-0","destination":"10.244.9.10:9100","actual_destination":"10.244.9.10:9100","status":"200"},"value":[1700000000,"1.0"]}`,
				)
			case strings.Contains(q, "container_net_tcp_successful_connects_total"):
				// 极低 keepalive 噪音（0.001 < 0.005），不应生成 ExternalService 节点或 TCP 孤边
				return mkVec(`{"metric":{"app_id":"/k8s/biz/order-api","destination":"8.8.8.8:443","actual_destination":"8.8.8.8:443"},"value":[1700000000,"0.001"]}`)
			default:
				return mkVec("")
			}
		}),
	})

	now := time.Unix(1700000000, 0)
	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) {
		if podGone.Load() {
			return fake.NewSimpleClientset(node, appDep, appPod, payDep, vmPod), nil
		}
		return cs1, nil
	})
	wb.nowFn = func() time.Time { return now }

	// 1. 验证 BuildWorldLite 使用 Lister、跳过高基数详情 PromQL，并过滤 Cilium/Scraper/极低 TCP 噪音
	wLite, err := wb.BuildWorldLite(context.Background(), cluster, "now-1h", "now", false)
	if err != nil {
		t.Fatalf("BuildWorldLite 失败: %v", err)
	}
	if sawHeavyInLite.Load() {
		t.Fatal("BuildWorldLite 不应下发 logErrors / tcpRetrans / jvmHeap / goAlloc 详情重查询")
	}
	orderApp := wLite.Apps[cluster+":biz:Deployment:order-api"]
	if orderApp == nil || orderApp.Icon != "go" || orderApp.TechName != "Go" {
		t.Fatalf("container_application_type=golang 应设置 go 图标: %+v", orderApp)
	}
	if _, hasCilium := wLite.Apps["external:external:ExternalService:10.244.9.99:4240"]; hasCilium {
		t.Fatal("Cilium health :4240 不应生成 ExternalService")
	}
	if _, hasLowTCP := wLite.Apps["external:external:ExternalService:8.8.8.8:443"]; hasLowTCP {
		t.Fatal("低于最小阈值的 TCP keepalive 不应生成 ExternalService")
	}
	if _, hasScraper := wLite.Edges[cluster+":vmks:Pod:vmagent-0->"+cluster+":biz:Deployment:order-api"]; hasScraper {
		t.Fatal("vmagent 抓取 :9100 噪音边应被剔除")
	}

	// 2. 验证 lastSeenPodIP (15m TTL)：当 pay-svc Pod 瞬时删除重建且停止 Informer 时，10.244.9.20 仍映射至 pay-svc
	InformerMgr.StopCluster(cluster)
	podGone.Store(true)
	now = now.Add(5 * time.Minute)
	wAfterDelete, err := wb.BuildWorldLite(context.Background(), cluster, "now-1h", "now", true)
	if err != nil {
		t.Fatalf("重建窗口 BuildWorldLite 失败: %v", err)
	}
	if _, leakedExt := wAfterDelete.Apps["external:external:ExternalService:10.244.9.20:8080"]; leakedExt {
		t.Fatal("15m 内刚终止的 Pod IP 10.244.9.20 不应退化为 ExternalService")
	}
	if wAfterDelete.Edges[cluster+":biz:Deployment:order-api->"+cluster+":biz:Deployment:pay-svc"] == nil {
		t.Fatal("15m lastSeenPodIP 缓存应继续关联 order-api -> pay-svc 调用边")
	}
}

func TestApmService_ValkeyQueryCacheAndNoCacheBypass(t *testing.T) {
	setupQueryCacheTestRedis(t)

	var promHits atomic.Int32
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}})
	dsStore := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = dsStore.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8428"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, dsStore, func(string) (kubernetes.Interface, error) { return cs, nil })
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			promHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status":"success","data":{"resultType":"vector","result":[]}}`)),
				Request:    req,
			}, nil
		}),
	})
	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	svc := NewApmService(&config.ApmConfig{}, dsStore, mr, nil, wb)
	defer svc.Close()

	if _, err := svc.GetApplications(context.Background(), "TST-QC", "now-1h", "now"); err != nil {
		t.Fatalf("GetApplications 失败: %v", err)
	}
	hits1 := promHits.Load()

	// 清空本地 worldBuilder 缓存，验证第二次 GetApplications 命中 Valkey QueryCache（PromQL 调用不增加）
	wb.InvalidateAll()
	if _, err := svc.GetApplications(context.Background(), "TST-QC", "now-1h", "now"); err != nil {
		t.Fatalf("第二次 GetApplications 失败: %v", err)
	}
	if promHits.Load() != hits1 {
		t.Fatalf("第二次 GetApplications 应命中 Valkey QueryCache: hits1=%d hits2=%d", hits1, promHits.Load())
	}

	// 验证 nocache=1 上下文同时穿透 Valkey QueryCache 与本地 30s worldBuilder 缓存（无需提前 InvalidateAll）
	if _, err := svc.GetApplications(WithApmNoCache(context.Background(), true), "TST-QC", "now-1h", "now"); err != nil {
		t.Fatalf("nocache GetApplications 失败: %v", err)
	}
	if promHits.Load() <= hits1 {
		t.Fatalf("nocache=1 应穿透 Valkey QueryCache 并重新拉取指标: hits1=%d after=%d", hits1, promHits.Load())
	}
	hits2 := promHits.Load()
	if _, err := svc.GetApplications(WithApmNoCache(context.Background(), true), "TST-QC", "now-1h", "now"); err != nil {
		t.Fatalf("第二次 nocache GetApplications 失败: %v", err)
	}
	if promHits.Load() <= hits2 {
		t.Fatalf("nocache=1 应同时穿透本地 worldBuilder 缓存: hits2=%d after=%d", hits2, promHits.Load())
	}

	// 验证 {apm} hash_tag 键存在
	if gotKey := store.RedisKeyApmQueryCache("applications", "0", "abc"); !strings.Contains(gotKey, "{apm}") {
		t.Fatalf("APM 缓存键必须包含 {apm} hash_tag: %s", gotKey)
	}
}
