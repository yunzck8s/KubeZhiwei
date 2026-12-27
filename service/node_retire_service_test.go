package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

var retireTrue = true

func retireTestNode() *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "node1",
			Labels: map[string]string{corev1.LabelHostname: "node1"},
		},
	}
}

func retirePod(ns, name string, mods ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{
			NodeName:   "node1",
			Containers: []corev1.Container{{Name: "c"}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	for _, m := range mods {
		m(p)
	}
	return p
}

// nacosFixtures 模拟 OpenEBS hostpath 钉死的 nacos：Pod→PVC→PV(nodeAffinity=node1)→StatefulSet(1 副本)
func nacosFixtures() []runtime.Object {
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-nacos"},
		Spec: corev1.PersistentVolumeSpec{
			NodeAffinity: &corev1.VolumeNodeAffinity{
				Required: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{{
						MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key:      corev1.LabelHostname,
							Operator: corev1.NodeSelectorOpIn,
							Values:   []string{"node1"},
						}},
					}},
				},
			},
		},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "data-nacos-0"},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: "pvc-nacos"},
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nacos"},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &[]int32{1}[0],
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "nacos"}}},
			},
		},
	}
	pod := retirePod("default", "nacos-0", func(p *corev1.Pod) {
		p.OwnerReferences = []metav1.OwnerReference{{
			Kind: "StatefulSet", Name: "nacos", Controller: &retireTrue,
		}}
		p.Spec.Volumes = []corev1.Volume{{
			Name: "data",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-nacos-0"},
			},
		}}
	})
	return []runtime.Object{pv, pvc, sts, pod}
}

// businessFixtures 普通业务 Pod：RS→Deployment 归属，可被驱逐
func businessFixtures() []runtime.Object {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "shop"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &[]int32{3}[0],
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "shop"}}},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "shop-abc",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "shop", Controller: &retireTrue}},
		},
	}
	pod := retirePod("default", "shop-abc-1", func(p *corev1.Pod) {
		p.Labels = map[string]string{"app": "shop"}
		p.OwnerReferences = []metav1.OwnerReference{{
			Kind: "ReplicaSet", Name: "shop-abc", Controller: &retireTrue,
		}}
	})
	return []runtime.Object{dep, rs, pod}
}

// allowEviction 让 fake clientset 的 Evict 正常返回（可选 err 模拟 PDB 阻塞）
func allowEviction(client *fake.Clientset, err error) {
	client.Fake.PrependReactor("create", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, err
	})
}

func TestBuildRetirePlanClassifiesGroups(t *testing.T) {
	objs := []runtime.Object{retireTestNode()}
	objs = append(objs, nacosFixtures()...)
	objs = append(objs, businessFixtures()...)
	objs = append(objs,
		// DaemonSet 节点代理 → keep
		retirePod("vmks", "node-exporter-x", func(p *corev1.Pod) {
			p.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "node-exporter", Controller: &retireTrue}}
		}),
		// 镜像 Pod → keep
		retirePod("kube-system", "kube-apiserver-node1", func(p *corev1.Pod) {
			p.Annotations = map[string]string{"kubernetes.io/config.mirror": "x"}
		}),
		// 白名单命名空间（CoreDNS 是 Deployment 也得留）→ keep
		retirePod("kube-system", "coredns-1"),
		// kubea 自身 → keep
		retirePod("default", "kubea-server-1", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "kubea"}
		}),
		// 已结束 → keep
		retirePod("default", "job-done", func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodSucceeded
		}),
		// 裸 Pod 钉死（nodeSelector）→ manual
		retirePod("default", "bare-pinned", func(p *corev1.Pod) {
			p.Spec.NodeSelector = map[string]string{corev1.LabelHostname: "node1"}
		}),
		// 其他节点上的 Pod 不参与（fake 不过滤 fieldSelector，检验防御性过滤）
		retirePod("default", "other-node-pod", func(p *corev1.Pod) {
			p.Spec.NodeName = "node2"
		}),
		// PDB 保护的业务 Pod → evict + warning
		retirePod("default", "web-1", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "web"}
		}),
		&policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-pdb"},
			Spec: policyv1.PodDisruptionBudgetSpec{
				MinAvailable: &intstr.IntOrString{IntVal: 1},
				Selector:     &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			},
		},
	)
	client := fake.NewSimpleClientset(objs...)

	plan, err := BuildRetirePlan(client, "node1")
	if err != nil {
		t.Fatalf("BuildRetirePlan() error = %v", err)
	}
	if plan.TaintPresent {
		t.Errorf("TaintPresent = true, want false（节点尚未打污点）")
	}

	find := func(list []RetirePodItem, name string) *RetirePodItem {
		for i := range list {
			if list[i].Name == name {
				return &list[i]
			}
		}
		return nil
	}
	for _, name := range []string{"node-exporter-x", "kube-apiserver-node1", "coredns-1", "kubea-server-1", "job-done"} {
		if find(plan.Keep, name) == nil {
			t.Errorf("Pod %s 应在 keep 组", name)
		}
	}
	if find(plan.Evict, "shop-abc-1") == nil {
		t.Errorf("shop-abc-1 应在 evict 组")
	}
	web := find(plan.Evict, "web-1")
	if web == nil || len(web.Warnings) == 0 || !strings.Contains(web.Warnings[0], "web-pdb") {
		t.Errorf("web-1 应在 evict 组且带 PDB 预警, got %+v", web)
	}
	nacos := find(plan.Pinned, "nacos-0")
	if nacos == nil {
		t.Fatalf("nacos-0 应在 pinned 组")
	}
	if nacos.OwnerKind != "StatefulSet" || nacos.OwnerName != "nacos" {
		t.Errorf("nacos-0 Owner 解析错误: %+v", nacos)
	}
	if nacos.DefaultAction != RetireActionAddToleration {
		t.Errorf("nacos-0 默认动作应为 add_toleration, got %s", nacos.DefaultAction)
	}
	if nacos.TolerationPresent {
		t.Errorf("nacos-0 不应已有容忍")
	}
	if len(nacos.Warnings) == 0 || !strings.Contains(nacos.Warnings[len(nacos.Warnings)-1], "单副本") {
		t.Errorf("nacos-0 应有单副本预警, got %v", nacos.Warnings)
	}
	if find(plan.Manual, "bare-pinned") == nil {
		t.Errorf("bare-pinned（裸 Pod 钉死）应在 manual 组")
	}
	for _, g := range [][]RetirePodItem{plan.Evict, plan.Keep, plan.Pinned, plan.Manual} {
		if find(g, "other-node-pod") != nil {
			t.Errorf("other-node-pod 不应出现在任何分组")
		}
	}
}

func TestExecuteRetireTaintAndTolerationIdempotent(t *testing.T) {
	objs := append([]runtime.Object{retireTestNode()}, nacosFixtures()...)
	client := fake.NewSimpleClientset(objs...)
	ctx := context.TODO()

	res, err := ExecuteRetire(client, "node1", false, false, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire() error = %v", err)
	}
	if !res.TaintEnsured {
		t.Errorf("TaintEnsured = false")
	}
	if len(res.TolerationsAdded) != 1 || res.TolerationsAdded[0] != "default/StatefulSet/nacos" {
		t.Errorf("TolerationsAdded = %v, want [default/StatefulSet/nacos]", res.TolerationsAdded)
	}

	node, _ := client.CoreV1().Nodes().Get(ctx, "node1", metav1.GetOptions{})
	if !nodeTaintPresent(node) {
		t.Errorf("节点未打上退役污点")
	}
	sts, _ := client.AppsV1().StatefulSets("default").Get(ctx, "nacos", metav1.GetOptions{})
	if !tolerationCoversRetire(sts.Spec.Template.Spec.Tolerations) {
		t.Errorf("nacos 模板未注入退役容忍")
	}

	// 第二次执行：污点和容忍都应幂等
	res2, err := ExecuteRetire(client, "node1", false, false, nil)
	if err != nil {
		t.Fatalf("第二次 ExecuteRetire() error = %v", err)
	}
	if len(res2.TolerationsAdded) != 0 {
		t.Errorf("第二次执行不应重复补容忍, got %v", res2.TolerationsAdded)
	}
	node2, _ := client.CoreV1().Nodes().Get(ctx, "node1", metav1.GetOptions{})
	count := 0
	for _, tt := range node2.Spec.Taints {
		if tt.Key == RetireTaintKey {
			count++
		}
	}
	if count != 1 {
		t.Errorf("退役污点重复了: %d 个", count)
	}
}

func TestExecuteRetirePinnedOverrideEvict(t *testing.T) {
	objs := append([]runtime.Object{retireTestNode()}, nacosFixtures()...)
	client := fake.NewSimpleClientset(objs...)
	allowEviction(client, nil)

	res, err := ExecuteRetire(client, "node1", false, false, []RetirePinnedOverride{{
		Namespace: "default", Pod: "nacos-0", Action: RetireActionEvict,
	}})
	if err != nil {
		t.Fatalf("ExecuteRetire() error = %v", err)
	}
	if len(res.Evicted) != 1 || res.Evicted[0] != "default/nacos-0" {
		t.Errorf("override=evict 的钉死 Pod 应被驱逐（即使全局 evict=false）, got %v", res.Evicted)
	}
	if len(res.TolerationsAdded) != 0 {
		t.Errorf("override=evict 时不应补容忍, got %v", res.TolerationsAdded)
	}
}

func TestExecuteRetireEvictModes(t *testing.T) {
	newClient := func() *fake.Clientset {
		objs := append([]runtime.Object{retireTestNode()}, businessFixtures()...)
		return fake.NewSimpleClientset(objs...)
	}
	ctx := context.TODO()

	// 重启后再离开：evict=false 不驱逐任何 Pod
	c1 := newClient()
	allowEviction(c1, nil)
	res, err := ExecuteRetire(c1, "node1", false, false, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire(evict=false) error = %v", err)
	}
	if len(res.Evicted) != 0 {
		t.Errorf("evict=false 不应驱逐, got %v", res.Evicted)
	}
	if _, err := c1.CoreV1().Pods("default").Get(ctx, "shop-abc-1", metav1.GetOptions{}); err != nil {
		t.Errorf("evict=false 后 Pod 应仍存在: %v", err)
	}

	// 立即驱逐：evict=true 驱逐业务 Pod
	c2 := newClient()
	allowEviction(c2, nil)
	res2, err := ExecuteRetire(c2, "node1", true, false, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire(evict=true) error = %v", err)
	}
	if len(res2.Evicted) != 1 || res2.Evicted[0] != "default/shop-abc-1" {
		t.Errorf("evict=true 应驱逐业务 Pod, got %v", res2.Evicted)
	}

	// PDB 阻塞且 force=false → 失败清单；force=true → 退化为删除
	pdbErr := errors.New("Cannot evict pod as it would violate the pod's disruption budget")
	c3 := newClient()
	allowEviction(c3, pdbErr)
	res3, err := ExecuteRetire(c3, "node1", true, false, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire(pdb 阻塞) error = %v", err)
	}
	if len(res3.Failed) != 1 || !strings.Contains(res3.Failed[0].Reason, "disruption budget") {
		t.Errorf("PDB 阻塞应进失败清单, got %+v", res3.Failed)
	}

	c4 := newClient()
	allowEviction(c4, pdbErr)
	res4, err := ExecuteRetire(c4, "node1", true, true, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire(force) error = %v", err)
	}
	if len(res4.Evicted) != 1 || !strings.Contains(res4.Evicted[0], "强制删除") {
		t.Errorf("force 应退化为直接删除, got %v", res4.Evicted)
	}
	if _, err := c4.CoreV1().Pods("default").Get(ctx, "shop-abc-1", metav1.GetOptions{}); err == nil {
		t.Errorf("force 后 Pod 应已删除")
	}
}

func TestExecuteRetireSkipsToleratedPinned(t *testing.T) {
	objs := append([]runtime.Object{retireTestNode()}, nacosFixtures()...)
	// 预先给 nacos 模板加上退役容忍
	for _, o := range objs {
		if sts, ok := o.(*appsv1.StatefulSet); ok {
			sts.Spec.Template.Spec.Tolerations = []corev1.Toleration{retireToleration}
		}
	}
	client := fake.NewSimpleClientset(objs...)

	res, err := ExecuteRetire(client, "node1", false, false, nil)
	if err != nil {
		t.Fatalf("ExecuteRetire() error = %v", err)
	}
	if len(res.TolerationsAdded) != 0 {
		t.Errorf("已有容忍时不应重复注入, got %v", res.TolerationsAdded)
	}
	if len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "已有容忍") {
		t.Errorf("已有容忍应进 skipped, got %v", res.Skipped)
	}
}

func TestGetRetireStatus(t *testing.T) {
	objs := append([]runtime.Object{retireTestNode()}, nacosFixtures()...)
	objs = append(objs, businessFixtures()...)
	client := fake.NewSimpleClientset(objs...)

	st, err := GetRetireStatus(client, "node1")
	if err != nil {
		t.Fatalf("GetRetireStatus() error = %v", err)
	}
	if st.TaintPresent {
		t.Errorf("未打污点时 TaintPresent 应为 false")
	}
	if len(st.RemainingEvictable) != 1 || len(st.Pinned) != 1 {
		t.Errorf("status 应列出 1 个残留业务 Pod + 1 个钉死 Pod, got %+v", st)
	}

	if _, err := ExecuteRetire(client, "node1", false, false, nil); err != nil {
		t.Fatalf("ExecuteRetire() error = %v", err)
	}
	st2, _ := GetRetireStatus(client, "node1")
	if !st2.TaintPresent {
		t.Errorf("执行后 TaintPresent 应为 true")
	}
	if len(st2.Pinned) != 1 || !st2.Pinned[0].TolerationPresent {
		t.Errorf("执行后钉死 Pod 应显示容忍已覆盖, got %+v", st2.Pinned)
	}
}

func TestClassifyRetirePod_ProtectsKubeaPartOfAndSidecar(t *testing.T) {
	node := retireTestNode()
	objs := []runtime.Object{
		node,
		retirePod("kubea-system", "kubea-agent-sidecar-0", func(p *corev1.Pod) {
			p.Labels = map[string]string{
				"app":                        "kubea-agent-sidecar",
				"app.kubernetes.io/name":     "kubea",
				"app.kubernetes.io/part-of":  "kubea",
			}
		}),
		retirePod("kubea-system", "kubea-postgresql-0", func(p *corev1.Pod) {
			p.Labels = map[string]string{
				"app.kubernetes.io/name":    "postgresql",
				"app.kubernetes.io/part-of": "kubea",
			}
		}),
		retirePod("default", "biz-app-1", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "biz-app"}
		}),
	}
	client := fake.NewSimpleClientset(objs...)
	plan, err := BuildRetirePlan(client, "node1")
	if err != nil {
		t.Fatalf("BuildRetirePlan() error = %v", err)
	}
	keepNames := map[string]string{}
	for _, it := range plan.Keep {
		keepNames[it.Name] = it.Reason
	}
	for _, wantKeep := range []string{"kubea-agent-sidecar-0", "kubea-postgresql-0"} {
		if reason, ok := keepNames[wantKeep]; !ok || reason != "kubea 自身组件" {
			t.Errorf("%s 应按 kubea 自身组件保留在 keep 组, got keep=%+v", wantKeep, plan.Keep)
		}
	}
	if len(plan.Evict) != 1 || plan.Evict[0].Name != "biz-app-1" {
		t.Errorf("普通业务 Pod biz-app-1 应留在 evict 组, got evict=%+v", plan.Evict)
	}
}

func TestClassifyRetirePod_KeepsKubeaSystemAndLegacyKubeaServer(t *testing.T) {
	t.Setenv("KUBEA_RETIRE_KEEP_NAMESPACES", "")
	t.Setenv("POD_NAMESPACE", "kubea-ops")

	node := retireTestNode()
	objs := []runtime.Object{
		node,
		retirePod("kubea-system", "helm-hook-helper", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "helm-hook"}
		}),
		retirePod("kubea-ops", "custom-ns-helper", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "custom-helper"}
		}),
		retirePod("default", "kubea-server-0", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "kubea-server"}
		}),
		retirePod("default", "biz-order-0", func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "order"}
		}),
	}
	client := fake.NewSimpleClientset(objs...)
	plan, err := BuildRetirePlan(client, "node1")
	if err != nil {
		t.Fatalf("BuildRetirePlan() error = %v", err)
	}
	keepReasons := map[string]string{}
	for _, it := range plan.Keep {
		keepReasons[it.Name] = it.Reason
	}
	if _, ok := keepReasons["helm-hook-helper"]; !ok {
		t.Errorf("kubea-system Pod 应在 keep 组, got keep=%+v", plan.Keep)
	}
	if _, ok := keepReasons["custom-ns-helper"]; !ok {
		t.Errorf("POD_NAMESPACE=kubea-ops Pod 应在 keep 组, got keep=%+v", plan.Keep)
	}
	if reason := keepReasons["kubea-server-0"]; reason != "kubea 自身组件" {
		t.Errorf("default legacy kubea-server 应按 kubea 自身组件保留, got %q", reason)
	}
	if len(plan.Evict) != 1 || plan.Evict[0].Name != "biz-order-0" {
		t.Errorf("仅业务 Pod 应在 evict 组, got evict=%+v", plan.Evict)
	}
}
