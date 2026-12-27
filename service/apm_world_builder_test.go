package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApmWorldBuilder_SynthesizesK8sHostServiceAndExternalEdgesWithCache(t *testing.T) {
	replicas2 := int32(2)
	alwaysPolicy := corev1.ContainerRestartPolicyAlways
	startedTrue := true

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			NodeInfo: corev1.NodeSystemInfo{MachineID: "mid-node-1", SystemUUID: "uuid-1"},
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeInternalIP, Address: "10.0.0.111"},
			},
			Capacity: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("8"),
				corev1.ResourceMemory: resource.MustParse("16Gi"),
			},
		},
	}

	gwDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-gateway", Labels: map[string]string{"app": "api-gateway"}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas2,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "nginx", Image: "nginx:1.25"}}},
			},
		},
	}
	gwRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-gateway-7f8d9c",
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "Deployment", Name: "api-gateway"},
			},
		},
	}
	gwPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-gateway-7f8d9c-abc",
			Labels:    map[string]string{"app": "api-gateway"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: "api-gateway-7f8d9c"},
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			InitContainers: []corev1.Container{
				{Name: "envoy-sidecar", Image: "envoy:v1", RestartPolicy: &alwaysPolicy},
			},
			Containers: []corev1.Container{
				{Name: "nginx", Image: "nginx:1.25"},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.244.1.10",
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "envoy-sidecar", Ready: true, Started: &startedTrue, RestartCount: 1},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "nginx", Ready: true, RestartCount: 0},
			},
		},
	}

	orderDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "order-svc", Labels: map[string]string{"app": "order-svc"}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas2,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "order", Image: "order:v1"}}},
			},
		},
	}
	orderPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "order-svc-5b6c7d-xyz",
			Labels:    map[string]string{"app": "order-svc"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: "order-svc-5b6c7d"},
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			Containers: []corev1.Container{
				{Name: "order", Image: "order:v1", Ports: []corev1.ContainerPort{{ContainerPort: 8080}}},
			},
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			PodIP:             "10.244.1.20",
			ContainerStatuses: []corev1.ContainerStatus{{Name: "order", Ready: true}},
		},
	}

	orderSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "order-svc"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "10.96.10.20",
			Selector:  map[string]string{"app": "order-svc"},
			Ports:     []corev1.ServicePort{{Port: 80, TargetPort: intOrStrPort(8080)}},
		},
	}
	orderSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "order-svc-slice",
			Labels:    map[string]string{discoveryv1.LabelServiceName: "order-svc"},
		},
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.244.1.20"}}},
	}

	isolatedCron := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "nightly-cleanup"},
	}
	isolatedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "prod",
			Name:            "nightly-cleanup-101",
			OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly-cleanup"}},
		},
	}
	isolatedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "prod",
			Name:            "nightly-cleanup-101-pod",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "nightly-cleanup-101"}},
		},
		Spec:   corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "job", Image: "alpine:3"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.1.99", ContainerStatuses: []corev1.ContainerStatus{{Name: "job", Ready: true}}},
	}

	cs := fake.NewSimpleClientset(node, gwDeploy, gwRS, gwPod, orderDeploy, orderPod, orderSvc, orderSlice, isolatedCron, isolatedJob, isolatedPod)

	var promCalls atomic.Int32
	store := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = store.Upsert(UpsertApmDatasourceInput{
		Scope:           "default",
		MetricsEndpoint: "http://vm.local:8428",
	})
	mr := NewApmMetricsResolver(
		&config.ApmConfig{},
		store,
		func(string) (kubernetes.Interface, error) { return cs, nil },
	)
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			promCalls.Add(1)
			q := req.URL.Query().Get("query")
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
			case q == "node_agent_info":
				return mkVec(`{"metric":{"machine_id":"mid-node-1","version":"1.22"},"value":[1700000000,"1"]}`)
			case strings.Contains(q, "ip_to_fqdn"):
				return mkVec(`{"metric":{"ip":"93.184.216.34","fqdn":"api.stripe.com."},"value":[1700000000,"1"]}`)
			case q == "container_info":
				return mkVec(
					`{"metric":{"machine_id":"mid-node-1","container_id":"/k8s/prod/api-gateway-7f8d9c-abc/nginx","image":"nginx:1.25"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-node-1","container_id":"/k8s/prod/order-svc-5b6c7d-xyz/order","image":"order:v1"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-node-1","container_id":"/system.slice/mysqld.service"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-node-1","container_id":"/system.slice/sshd.service"},"value":[1700000000,"1"]}`,
				)
			case q == "container_net_tcp_listen_info":
				return mkVec(`{"metric":{"machine_id":"mid-node-1","container_id":"/system.slice/mysqld.service","listen_addr":"0.0.0.0:3306"},"value":[1700000000,"1"]}`)
			case strings.Contains(q, "container_http_requests_total") && strings.Contains(q, "container_mysql_queries_total"):
				return mkVec(
					`{"metric":{"proto":"http","machine_id":"mid-node-1","container_id":"/k8s/prod/api-gateway-7f8d9c-abc/nginx","destination":"10.96.10.20:80","actual_destination":"","status":"200"},"value":[1700000000,"12.5"]},` +
						`{"metric":{"proto":"mysql","machine_id":"mid-node-1","container_id":"/k8s/prod/order-svc-5b6c7d-xyz/order","destination":"10.0.0.111:3306","actual_destination":"10.0.0.111:3306","status":"ok"},"value":[1700000000,"30.0"]},` +
						`{"metric":{"proto":"http","machine_id":"mid-node-1","container_id":"/k8s/prod/order-svc-5b6c7d-xyz/order","destination":"93.184.216.34:443","actual_destination":"93.184.216.34:443","status":"500"},"value":[1700000000,"1.2"]}`,
				)
			default:
				return mkVec("")
			}
		}),
	})

	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	now := time.Unix(1700000000, 0)
	wb.nowFn = func() time.Time { return now }

	world, err := wb.BuildWorld(context.Background(), "TST-1", "now-1h", "now", false)
	if err != nil {
		t.Fatalf("BuildWorld 失败: %v", err)
	}
	if !world.MetricsReady || world.NodeAgentNodes != 1 {
		t.Fatalf("MetricsReady / NodeAgentNodes 异常: ready=%v nodes=%d", world.MetricsReady, world.NodeAgentNodes)
	}

	gwApp := world.Apps["TST-1:prod:Deployment:api-gateway"]
	if gwApp == nil || gwApp.ReadyInstances != 1 || gwApp.DesiredReplicas != 2 || gwApp.TierHint != "ingress" {
		t.Fatalf("api-gateway 合成不符（原生 Sidecar 就绪统计或 TierHint 错误）: %+v", gwApp)
	}
	if len(gwApp.Instances) != 1 || gwApp.Instances[0].Restarts != 1 {
		t.Fatalf("原生 Sidecar 重启次数未汇总: %+v", gwApp.Instances)
	}

	mysqlApp := world.Apps["TST-1:_:HostService:mysqld"]
	if mysqlApp == nil || mysqlApp.Category != "application" || mysqlApp.TierHint != "datastore" {
		t.Fatalf("宿主机 mysqld 未识别为业务 datastore: %+v", mysqlApp)
	}
	if _, noisyExists := world.Apps["TST-1:_:HostService:sshd"]; noisyExists {
		t.Fatal("系统噪音 sshd.service 不应混入应用拓扑")
	}

	stripeApp := world.Apps["external:external:ExternalService:api.stripe.com"]
	if stripeApp == nil || !stripeApp.External || stripeApp.TierHint != "external" {
		t.Fatalf("ip_to_fqdn 外部域名合成失败: %+v", stripeApp)
	}

	cronApp := world.Apps["TST-1:prod:CronJob:nightly-cleanup"]
	if cronApp == nil || !cronApp.IsBatchIsolated {
		t.Fatalf("孤立 CronJob 应标记 IsBatchIsolated: %+v", cronApp)
	}

	// 验证 VIP -> Deployment、0.0.0.0:3306 -> HostService、公网 IP -> FQDN 三条调用边
	ed1 := world.Edges["TST-1:prod:Deployment:api-gateway->TST-1:prod:Deployment:order-svc"]
	ed2 := world.Edges["TST-1:prod:Deployment:order-svc->TST-1:_:HostService:mysqld"]
	ed3 := world.Edges["TST-1:prod:Deployment:order-svc->external:external:ExternalService:api.stripe.com"]
	if ed1 == nil || ed1.TotalRPS != 12.5 || ed2 == nil || ed2.TotalRPS != 30.0 || ed3 == nil || ed3.ErrorRPS != 1.2 {
		t.Fatalf("拓扑边合成结果不符: ed1=%+v ed2=%+v ed3=%+v", ed1, ed2, ed3)
	}

	// 验证 30s 缓存命中零重复 PromQL 请求（推进 20s 仍应命中）
	now = now.Add(20 * time.Second)
	beforeCalls := promCalls.Load()
	worldCached, err := wb.BuildWorld(context.Background(), "TST-1", "now-1h", "now", false)
	if err != nil || worldCached != world || promCalls.Load() != beforeCalls {
		t.Fatalf("30s 缓存未命中: before=%d after=%d", beforeCalls, promCalls.Load())
	}

	var rawCheck map[string]any
	bJSON, _ := json.Marshal(AuditWorldServiceMap(world, true))
	if err := json.Unmarshal(bJSON, &rawCheck); err != nil {
		t.Fatalf("序列化 ServiceMap 失败: %v", err)
	}
}

func intOrStrPort(p int) intstr.IntOrString {
	return intstr.FromInt(p)
}

func TestApmWorldBuilder_HostNetworkPodCadvisorMetricsAndListenFallback(t *testing.T) {
	replicas1 := int32(1)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "192.168.1.21"}},
		},
	}
	ingDS := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ingress-nginx", Name: "ingress-nginx-controller"},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: replicas1},
	}
	ingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "ingress-nginx",
			Name:            "ingress-nginx-controller-hk9",
			OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "ingress-nginx-controller"}},
		},
		Spec: corev1.PodSpec{
			NodeName:    "node-1",
			HostNetwork: true,
			Containers: []corev1.Container{
				{
					Name:  "controller",
					Image: "registry.k8s.io/ingress-nginx/controller:v1.10.0",
					Ports: []corev1.ContainerPort{{ContainerPort: 443}},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			PodIP:             "192.168.1.21",
			ContainerStatuses: []corev1.ContainerStatus{{Name: "controller", Ready: true}},
		},
	}

	cs := fake.NewSimpleClientset(node, ingDS, ingPod)
	store := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = store.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8428"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, store, func(string) (kubernetes.Interface, error) { return cs, nil })
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query().Get("query")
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
			case strings.Contains(q, "container_cpu_usage_seconds_total"):
				return mkVec(`{"metric":{"namespace":"ingress-nginx","pod":"ingress-nginx-controller-hk9"},"value":[1700000000,"0.35"]}`)
			case strings.Contains(q, "container_memory_working_set_bytes"):
				return mkVec(`{"metric":{"namespace":"ingress-nginx","pod":"ingress-nginx-controller-hk9"},"value":[1700000000,"268435456"]}`)
			default:
				return mkVec("")
			}
		}),
	})

	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	w, err := wb.BuildWorld(context.Background(), "TST-1", "now-1h", "now", true)
	if err != nil {
		t.Fatalf("BuildWorld 失败: %v", err)
	}
	appID := "TST-1:ingress-nginx:DaemonSet:ingress-nginx-controller"
	app := w.Apps[appID]
	if app == nil || !app.HasMetrics {
		t.Fatalf("hostNetwork Pod 回退 cAdvisor 时必须标记 HasMetrics=true: %+v", app)
	}
	if got := w.ListenToAppID[ApmListenAddr{IP: "192.168.1.21", Port: "443"}]; got != appID {
		t.Fatalf("hostNetwork Pod containerPort 未注册到节点 IP ListenToAppID: got %q, want %q", got, appID)
	}
}

func TestApmWorldBuilder_RedisHostServicePrimaryIPDockerIsolationHeadlessAndNoiseClassification(t *testing.T) {
	replicas2 := int32(2)
	masterNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "master1"},
		Status: corev1.NodeStatus{
			NodeInfo: corev1.NodeSystemInfo{MachineID: "mid-master1", SystemUUID: "uuid-master1"},
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeInternalIP, Address: "10.0.0.155"},
			},
		},
	}

	redisSTS := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "middle", Name: "redis-cluster", Labels: map[string]string{"app": "redis-cluster"}},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &replicas2,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "redis", Image: "redis:7.2"}}},
			},
		},
	}
	redisPod0 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "middle",
			Name:            "redis-cluster-0",
			Labels:          map[string]string{"app": "redis-cluster"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "redis-cluster"}},
		},
		Spec:   corev1.PodSpec{NodeName: "master1", Containers: []corev1.Container{{Name: "redis", Image: "redis:7.2"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.112", ContainerStatuses: []corev1.ContainerStatus{{Name: "redis", Ready: true}}},
	}
	redisPod1 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "middle",
			Name:            "redis-cluster-1",
			Labels:          map[string]string{"app": "redis-cluster"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "redis-cluster"}},
		},
		Spec:   corev1.PodSpec{NodeName: "master1", Containers: []corev1.Container{{Name: "redis", Image: "redis:7.2"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.113", ContainerStatuses: []corev1.ContainerStatus{{Name: "redis", Ready: true}}},
	}
	headlessSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "middle", Name: "redis-cluster-headless"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "None",
			Selector:  map[string]string{"app": "redis-cluster"},
			Ports:     []corev1.ServicePort{{Name: "redis", Port: 6379, TargetPort: intOrStrPort(6379)}},
		},
	}

	cs := fake.NewSimpleClientset(masterNode, redisSTS, redisPod0, redisPod1, headlessSvc)
	store := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = store.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8428"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, store, func(string) (kubernetes.Interface, error) { return cs, nil })
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query().Get("query")
			mkVec := func(items string) (*http.Response, error) {
				body := `{"status":"success","data":{"resultType":"vector","result":[` + items + `]}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(body)),
					Request:    req,
				}, nil
			}
			switch q {
			case "node_info":
				return mkVec(
					`{"metric":{"machine_id":"mid-master1","hostname":"master1"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-standalone","hostname":"standalone-db"},"value":[1700000000,"1"]}`,
				)
			case "node_net_interface_ip":
				return mkVec(
					`{"metric":{"machine_id":"mid-master1","interface":"cni0","ip":"10.244.0.1"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","interface":"eno4.442","ip":"10.0.2.180"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","interface":"eno1","ip":"10.0.0.155"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-standalone","interface":"cni0","ip":"10.244.9.1"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-standalone","interface":"eno4.442","ip":"10.0.2.99"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-standalone","interface":"eno1","ip":"192.168.2.50"},"value":[1700000000,"1"]}`,
				)
			case "container_info":
				return mkVec(
					`{"metric":{"machine_id":"mid-master1","container_id":"/system.slice/redis-6379.service"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/system.slice/redis_exporter-6379.service"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/system.slice/atd.service"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/docker/111111111111abcdef","image":"custom-bridge:v1"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/docker/222222222222abcdef","image":"custom-hostnet:v1"},"value":[1700000000,"1"]}`,
				)
			case "container_net_tcp_listen_info":
				return mkVec(
					`{"metric":{"machine_id":"mid-master1","container_id":"/system.slice/redis-6379.service","listen_addr":"0.0.0.0:16379"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/system.slice/redis-6379.service","listen_addr":"0.0.0.0:6379"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/docker/111111111111abcdef","listen_addr":"172.17.0.5:8080"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-master1","container_id":"/docker/222222222222abcdef","listen_addr":"0.0.0.0:9099"},"value":[1700000000,"1"]}`,
				)
			default:
				return mkVec("")
			}
		}),
	})

	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	w, err := wb.BuildWorld(context.Background(), "TST-1", "now-1h", "now", true)
	if err != nil {
		t.Fatalf("BuildWorld 失败: %v", err)
	}

	// 1. 验证 K8s 节点与非 K8s 独立宿主机的 PrimaryIP 选择（忽略 cni0 与 VLAN 子接口干扰）
	if got := w.Nodes["master1"].PrimaryIP; got != "10.0.0.155" {
		t.Fatalf("master1 PrimaryIP 期望 10.0.0.155，实际 %q", got)
	}
	if got := w.Nodes["standalone-db"].PrimaryIP; got != "192.168.2.50" {
		t.Fatalf("standalone-db PrimaryIP 期望物理网卡 192.168.2.50，实际 %q", got)
	}

	// 2. 验证宿主机 HostService redis-6379 回填真实节点 IP 且主端点剥离 16379 总线端口
	redisHost := w.Apps["TST-1:_:HostService:redis-6379"]
	if redisHost == nil || len(redisHost.Instances) != 1 {
		t.Fatalf("redis-6379 HostService 缺失: %+v", redisHost)
	}
	if redisHost.Instances[0].PodIP != "10.0.0.155" || !redisHost.Instances[0].HostNetwork {
		t.Fatalf("redis-6379 实例 IP 或 HostNetwork 不符: %+v", redisHost.Instances[0])
	}
	if owner := w.PodIPToAppID["10.0.0.155"]; owner != "" {
		t.Fatalf("宿主机 IP 10.0.0.155 绝不可污染 PodIPToAppID，实际被绑定至 %q", owner)
	}
	redisMapNode := buildMapNode(redisHost, nil)
	if redisMapNode.PrimaryEndpoint != "10.0.0.155:6379" {
		t.Fatalf("redis-6379 PrimaryEndpoint 期望 10.0.0.155:6379，实际 %q", redisMapNode.PrimaryEndpoint)
	}

	// 3. 验证 DockerContainer 独立网桥 IP (HostNetwork=false) 与宿主机网络回退 (HostNetwork=true) 隔离语义
	bridgeDocker := w.Apps["TST-1:_:DockerContainer:111111111111"]
	if bridgeDocker == nil || bridgeDocker.Instances[0].PodIP != "172.17.0.5" || bridgeDocker.Instances[0].HostNetwork {
		t.Fatalf("独立网桥 DockerContainer 应保持 HostNetwork=false 且 PodIP=172.17.0.5: %+v", bridgeDocker)
	}
	if w.PodIPToAppID["172.17.0.5"] != bridgeDocker.ID {
		t.Fatalf("独立网桥 DockerContainer IP 应注册至 PodIPToAppID，实际 %q", w.PodIPToAppID["172.17.0.5"])
	}
	hostDocker := w.Apps["TST-1:_:DockerContainer:222222222222"]
	if hostDocker == nil || hostDocker.Instances[0].PodIP != "10.0.0.155" || !hostDocker.Instances[0].HostNetwork {
		t.Fatalf("宿主机网络 DockerContainer 应同步置 HostNetwork=true 且回填 10.0.0.155: %+v", hostDocker)
	}

	// 4. 验证 K8s Headless Service (ClusterIP: None) 补齐 ListenPorts 与多副本端点展示
	headlessApp := w.Apps["TST-1:middle:StatefulSet:redis-cluster"]
	if headlessApp == nil || !containsStr(headlessApp.ListenPorts, "6379") {
		t.Fatalf("Headless Service 未向目标 StatefulSet 补充 6379 ListenPorts: %+v", headlessApp)
	}
	headlessNode := buildMapNode(headlessApp, nil)
	if headlessNode.PrimaryEndpoint != "10.244.0.112:6379 (+1)" {
		t.Fatalf("多副本 Headless StatefulSet PrimaryEndpoint 期望 '10.244.0.112:6379 (+1)'，实际 %q", headlessNode.PrimaryEndpoint)
	}

	// 5. 验证监控/系统守护进程减噪与存储组件识别
	expApp := w.Apps["TST-1:_:HostService:redis_exporter-6379"]
	if expApp == nil || expApp.Category != "monitoring" || expApp.TierHint != "infra" {
		t.Fatalf("redis_exporter-6379 必须归入 monitoring/infra（防止误判为 Redis 数据库）: %+v", expApp)
	}
	atdApp := w.Apps["TST-1:_:HostService:atd"]
	if atdApp == nil || atdApp.Category != "control-plane" || atdApp.TierHint != "infra" {
		t.Fatalf("atd 守护进程应归入 control-plane/infra: %+v", atdApp)
	}
	cat, tier, icon, tech := classifyAppCategoryAndTier("vmks", "DaemonSet", "coroot-node-agent", nil, false)
	if cat != "monitoring" || tier != "infra" {
		t.Fatalf("coroot-node-agent 分类错误: %s/%s/%s/%s", cat, tier, icon, tech)
	}
	cat, tier, icon, tech = classifyAppCategoryAndTier("middle", "StatefulSet", "influxdb", nil, false)
	if cat != "application" || tier != "datastore" || icon != "influxdb" || tech != "InfluxDB" {
		t.Fatalf("influxdb 分类错误: %s/%s/%s/%s", cat, tier, icon, tech)
	}
	cat, tier, icon, tech = classifyAppCategoryAndTier("_", "HostService", "rustfs", nil, false)
	if cat != "application" || tier != "datastore" || icon != "minio" || tech != "RustFS" {
		t.Fatalf("rustfs 分类错误: %s/%s/%s/%s", cat, tier, icon, tech)
	}
}

func TestApmWorldBuilder_MetricDiscoveryPrunesQueriesSplitsHttpP95AndCapsConcurrency(t *testing.T) {
	replicas1 := int32(1)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker1"},
		Status: corev1.NodeStatus{
			NodeInfo:  corev1.NodeSystemInfo{MachineID: "mid-w1", SystemUUID: "uuid-w1"},
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.8.10"}},
		},
	}
	makeDeployPod := func(name, podIP string) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{"app": name}},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas1,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: name + ":v1"}}}},
			},
		}
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       "default",
				Name:            name + "-rs1",
				OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: name}},
			},
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       "default",
				Name:            name + "-rs1-p1",
				Labels:          map[string]string{"app": name},
				OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: name + "-rs1"}},
			},
			Spec: corev1.PodSpec{
				NodeName:   "worker1",
				Containers: []corev1.Container{{Name: "app", Image: name + ":v1", Ports: []corev1.ContainerPort{{ContainerPort: 8080}}}},
			},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				PodIP:             podIP,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
			},
		}
		return dep, rs, pod
	}

	shopDep, shopRS, shopPod := makeDeployPod("app-business-shop", "10.244.1.10")
	compDep, compRS, compPod := makeDeployPod("app-business-shop-compute", "10.244.1.20")
	// 同前缀前缀回退验证：仅有 worker-a / worker-b，无精确 worker
	waDep, waRS, waPod := makeDeployPod("app-worker-a", "10.244.1.30")
	wbDep, wbRS, wbPod := makeDeployPod("app-worker-b", "10.244.1.31")

	compSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "app-business-shop-compute"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "10.96.1.20",
			Selector:  map[string]string{"app": "app-business-shop-compute"},
			Ports:     []corev1.ServicePort{{Port: 8080, TargetPort: intOrStrPort(8080)}},
		},
	}
	compSlice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "app-business-shop-compute-slice",
			Labels:    map[string]string{discoveryv1.LabelServiceName: "app-business-shop-compute"},
		},
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.244.1.20"}}},
	}

	cs := fake.NewSimpleClientset(
		node,
		shopDep, shopRS, shopPod,
		compDep, compRS, compPod,
		waDep, waRS, waPod,
		wbDep, wbRS, wbPod,
		compSvc, compSlice,
	)

	store := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = store.Upsert(UpsertApmDatasourceInput{Scope: "default", MetricsEndpoint: "http://vm.local:8481"})
	mr := NewApmMetricsResolver(&config.ApmConfig{}, store, func(string) (kubernetes.Interface, error) { return cs, nil })

	var inFlight, maxInFlight atomic.Int32
	var queriesMu sync.Mutex
	var seenQueries []string

	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/select/0/prometheus/api/v1/label/__name__/values" {
				body := `{"status":"success","data":["node_agent_info","node_info","node_net_interface_ip","container_info","container_resources_cpu_usage_seconds_total","container_resources_memory_rss_bytes","container_cpu_usage_seconds_total","container_memory_working_set_bytes","container_http_requests_total","container_http_requests_duration_seconds_total_bucket","container_redis_queries_duration_seconds_total_bucket","container_http_inbound_requests_total"]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}

			q := req.URL.Query().Get("query")
			isBatchQuery := q != `count(node_info) or count(container_info) or vector(0)` && q != `count(container_info)` && q != `count(node_info)`
			if isBatchQuery {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				time.Sleep(5 * time.Millisecond)

				queriesMu.Lock()
				seenQueries = append(seenQueries, q)
				queriesMu.Unlock()
			}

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
			case q == "node_info":
				return mkVec(`{"metric":{"machine_id":"mid-w1","hostname":"worker1"},"value":[1700000000,"1"]}`)
			case q == "container_info":
				return mkVec(
					`{"metric":{"machine_id":"mid-w1","container_id":"/k8s/default/app-business-shop-rs1-p1/app"},"value":[1700000000,"1"]},` +
						`{"metric":{"machine_id":"mid-w1","container_id":"/system.slice/nginx.service"},"value":[1700000000,"1"]}`,
				)
			case strings.Contains(q, "container_resources_cpu_usage_seconds_total"):
				return mkVec(`{"metric":{"machine_id":"mid-w1","container_id":"/k8s/default/app-business-shop-rs1-p1/app"},"value":[1700000000,"0.25"]}`)
			case strings.Contains(q, "container_resources_memory_rss_bytes"):
				return mkVec(`{"metric":{"machine_id":"mid-w1","container_id":"/k8s/default/app-business-shop-rs1-p1/app"},"value":[1700000000,"134217728"]}`)
			case strings.Contains(q, "container_http_requests_total"):
				return mkVec(
					`{"metric":{"proto":"http","app_id":"/k8s/default/app-business-shop","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080","status":"200"},"value":[1700000000,"10"]},` +
						`{"metric":{"proto":"http","app_id":"/k8s/default/app-business-shop-rs1-p1","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080","status":"200"},"value":[1700000000,"3"]},` +
						`{"metric":{"proto":"http","app_id":"/system.slice/nginx.service","machine_id":"mid-w1","container_id":"/system.slice/nginx.service","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080","status":"200"},"value":[1700000000,"5"]},` +
						`{"metric":{"proto":"http","app_id":"/k8s/default/app-worker","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080","status":"200"},"value":[1700000000,"2"]},` +
						`{"metric":{"proto":"http","app_id":"/k8s/default/app-worker-b-7f8d9c6b5","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080","status":"200"},"value":[1700000000,"4"]}`,
				)
			case strings.Contains(q, `container_http_requests_duration_seconds_total_bucket{app_id=~"/k8s(-cronjob)?/.*"}`):
				return mkVec(`{"metric":{"proto":"http","app_id":"/k8s/default/app-business-shop","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080"},"value":[1700000000,"0.250"]}`)
			case strings.Contains(q, `container_http_requests_duration_seconds_total_bucket{app_id!~"/k8s(-cronjob)?/.*"}`):
				return mkVec(`{"metric":{"proto":"http","app_id":"/system.slice/nginx.service","machine_id":"mid-w1","container_id":"/system.slice/nginx.service","destination":"10.96.1.20:8080","actual_destination":"10.244.1.20:8080"},"value":[1700000000,"0.120"]}`)
			default:
				return mkVec("")
			}
		}),
	})

	wb := NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return cs, nil })
	w, err := wb.BuildWorld(context.Background(), "TST-1", "now-1h", "now", true)
	if err != nil {
		t.Fatalf("BuildWorld failed: %v", err)
	}

	// 1. 并发峰值 <= 3
	if peak := maxInFlight.Load(); peak > apmPromBatchConcurrency {
		t.Fatalf("PromQL batch concurrency peak = %d, want <= %d", peak, apmPromBatchConcurrency)
	}

	// 2. 不存在的指标 & 有 coroot-node-agent CPU/Mem 时的 cAdvisor 回退查询均不得下发
	for _, q := range seenQueries {
		for _, forbidden := range []string{
			"container_dotnet_info",
			"container_log_messages_total",
			"container_oom_kills_total",
			"container_kafka_requests_total",
			"container_postgres_queries_duration_seconds_total_bucket",
			"container_cpu_usage_seconds_total",
			"container_memory_working_set_bytes",
		} {
			if strings.Contains(q, forbidden) {
				t.Fatalf("unexpected query for pruned/unneeded metric %s: %s", forbidden, q)
			}
		}
	}

	// 3. 验证拆分后的 HTTP P95 在 K8s 与带 app_id 的 HostService 边上均生效；精确名、Pod 级与 stripReplicaSetHash 回退均正确归属
	edK8s := w.Edges["TST-1:default:Deployment:app-business-shop->TST-1:default:Deployment:app-business-shop-compute"]
	if edK8s == nil || edK8s.P95LatencyMs != 250 || edK8s.TotalRPS != 13 {
		t.Fatalf("K8s split HTTP P95 / Pod app_id edge mismatch: %+v", edK8s)
	}
	edHost := w.Edges["TST-1:_:HostService:nginx->TST-1:default:Deployment:app-business-shop-compute"]
	if edHost == nil || edHost.P95LatencyMs != 120 {
		t.Fatalf("HostService split HTTP P95 edge mismatch: %+v", edHost)
	}
	// 前缀回退确定性选中字典序最小 app-worker-a；ReplicaSet 哈希剥离精确命中 app-worker-b
	if edPref := w.Edges["TST-1:default:Deployment:app-worker-a->TST-1:default:Deployment:app-business-shop-compute"]; edPref == nil {
		t.Fatalf("expected deterministic prefix fallback edge from app-worker-a, edges=%+v", w.Edges)
	}
	if edRS := w.Edges["TST-1:default:Deployment:app-worker-b->TST-1:default:Deployment:app-business-shop-compute"]; edRS == nil || edRS.TotalRPS != 4 {
		t.Fatalf("expected stripReplicaSetHash fallback edge from app-worker-b, got=%+v", edRS)
	}

	// 4. 验证 HTTP P95 按 K8s/非K8s app_id 正则拆分、redis 独立 P95、postgres+mysql 合并 P95
	p95s := buildL7OutboundP95PromQLs("5m", map[string]struct{}{
		"container_http_requests_duration_seconds_total_bucket":    {},
		"container_redis_queries_duration_seconds_total_bucket":    {},
		"container_postgres_queries_duration_seconds_total_bucket": {},
		"container_mysql_queries_duration_seconds_total_bucket":    {},
	})
	if len(p95s) != 4 {
		t.Fatalf("expected 4 L7 outbound P95 PromQL batches, got %d: %v", len(p95s), p95s)
	}
	if !strings.Contains(p95s[0], `app_id=~"/k8s(-cronjob)?/.*"`) || !strings.Contains(p95s[1], `app_id!~"/k8s(-cronjob)?/.*"`) {
		t.Fatalf("unexpected HTTP P95 split selectors: %v", p95s[:2])
	}
	if !strings.Contains(p95s[2], "container_redis_queries_duration_seconds_total_bucket") || strings.Contains(p95s[2], " or ") {
		t.Fatalf("expected redis solo P95 query without 'or': %s", p95s[2])
	}
	if !strings.Contains(p95s[3], "container_postgres_queries_duration_seconds_total_bucket") || !strings.Contains(p95s[3], "container_mysql_queries_duration_seconds_total_bucket") || !strings.Contains(p95s[3], " or ") {
		t.Fatalf("expected merged postgres/mysql P95 query: %s", p95s[3])
	}
}
