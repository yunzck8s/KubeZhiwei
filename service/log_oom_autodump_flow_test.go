package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newOOMTestPod(name string, owner *metav1.OwnerReference, startedAt time.Time) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "biz",
			UID:       types.UID("uid-" + name), ResourceVersion: "1",
			Labels: map[string]string{"app": "order", podTemplateHashLabel: "7d9f8c6b5"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "order"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "order",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(startedAt)}},
			}},
		},
	}
	if owner != nil {
		pod.OwnerReferences = []metav1.OwnerReference{*owner}
	}
	return pod
}

func controllerRef(kind, name string) *metav1.OwnerReference {
	isController := true
	return &metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: name, Controller: &isController}
}

func TestQuarantinePod_ReplicaSetPodIsReleased(t *testing.T) {
	pod := newOOMTestPod("order-1", controllerRef("ReplicaSet", "order-7d9f8c6b5"), time.Now())
	client := fake.NewSimpleClientset(pod)

	ok, err := quarantinePod(context.Background(), client, pod)
	if err != nil || !ok {
		t.Fatalf("quarantinePod() = %v, %v; want true, nil", ok, err)
	}

	got, _ := client.CoreV1().Pods("biz").Get(context.Background(), "order-1", metav1.GetOptions{})
	if h := got.Labels[podTemplateHashLabel]; h != "7d9f8c6b5-oomdump" {
		t.Errorf("pod-template-hash = %q, want 7d9f8c6b5-oomdump（RS 选择器不再匹配）", h)
	}
	if got.Labels[oomDumpQuarantineLabel] != oomDumpQuarantineValue {
		t.Errorf("缺少隔离标签: %v", got.Labels)
	}
	if got.Labels["app"] != "order" {
		t.Errorf("app 标签被改动: %v", got.Labels)
	}
	if got.Annotations[oomDumpAtAnnotation] == "" {
		t.Errorf("缺少隔离时间注解")
	}
}

func TestRestartOOMPod(t *testing.T) {
	ctx := context.Background()
	newPod := func() *corev1.Pod {
		return newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1")
	}

	pod := newPod()
	client := fake.NewSimpleClientset(pod)
	if err := restartOOMPod(ctx, client, pod); err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, err := client.CoreV1().Pods("biz").Get(ctx, "order-2", metav1.GetOptions{}); err == nil {
		t.Error("Pod 未被删除")
	}

	// 删除失败应返回错误
	pod = newPod()
	client = fake.NewSimpleClientset(pod)
	client.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	if err := restartOOMPod(ctx, client, pod); err == nil {
		t.Fatal("删除失败应返回错误")
	}
}

func readyPod(p *corev1.Pod) *corev1.Pod {
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return p
}

func TestAvailabilityBlockReason(t *testing.T) {
	self := readyPod(newWindowTestPod("order-1", "order-7d9f8c6b5", "v1"))
	self.UID = "u1"
	sibling := func(name string, mutate func(*corev1.Pod)) corev1.Pod {
		p := readyPod(newWindowTestPod(name, "order-7d9f8c6b5", "v1"))
		p.UID = types.UID(name)
		if mutate != nil {
			mutate(p)
		}
		return *p
	}
	now := metav1.Now()
	quarantined := func(p *corev1.Pod) { p.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue }

	cases := []struct {
		name    string
		pods    []corev1.Pod
		desired int32
		blocked bool
	}{
		{"3 副本其他都可用", []corev1.Pod{*self, sibling("order-2", nil), sibling("order-3", nil)}, 3, false},
		{"单副本：重启即无副本可用，不重启", []corev1.Pod{*self}, 1, true},
		{"单副本但有多出的就绪副本（滚动/扩容中）", []corev1.Pod{*self, sibling("order-2", nil)}, 1, false},
		{"2 副本同时 OOM：一个被隔离、替补未就绪", []corev1.Pod{sibling("order-0", quarantined), sibling("order-0b", func(p *corev1.Pod) { p.Status.Conditions = nil }), *self}, 2, true},
		{"有副本正在删除", []corev1.Pod{*self, sibling("order-2", func(p *corev1.Pod) { p.DeletionTimestamp = &now }), sibling("order-3", nil)}, 3, true},
		{"有副本未就绪（新副本启动中）", []corev1.Pod{*self, sibling("order-2", func(p *corev1.Pod) { p.Status.Conditions = nil }), sibling("order-3", nil)}, 3, true},
		// 实测场景：order-0 刚被隔离、RS 的替补尚未创建，列表里只有 3 个 Pod
		{"被隔离且替补未创建", []corev1.Pod{sibling("order-0", quarantined), *self, sibling("order-3", nil)}, 3, true},
		{"被隔离但替补已就绪", []corev1.Pod{sibling("order-0", quarantined), sibling("order-0b", nil), *self, sibling("order-3", nil)}, 3, false},
	}
	for _, c := range cases {
		if got := availabilityBlockReason(self, c.pods, c.desired); (got != "") != c.blocked {
			t.Errorf("%s: reason=%q, want blocked=%v", c.name, got, c.blocked)
		}
	}
}

func TestHandleOOMEntry_RestartGuards(t *testing.T) {
	oldDump := OOMDump
	t.Cleanup(func() { OOMDump = oldDump })
	ctx := context.Background()
	oomAt := time.Now()
	entry := func(pod string) *OOMLogEntry {
		return &OOMLogEntry{Namespace: "biz", PodName: pod, AppName: "order", Container: "order", Timestamp: oomAt}
	}
	isController := true
	replicas := int32(2)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "order", Namespace: "biz"},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, // 场景中的 order-2、order-3（order-1 的 dump 已结束）
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "order"}}},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "order-7d9f8c6b5", Namespace: "biz",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "order", Controller: &isController}}},
		Spec: appsv1.ReplicaSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "order"}}},
	}
	oomPod := func(name string) *corev1.Pod {
		p := readyPod(newOOMTestPod(name, controllerRef("ReplicaSet", "order-7d9f8c6b5"), oomAt.Add(-time.Hour)))
		p.UID = types.UID(name)
		p.Spec.Containers[0].Image = "order:v1"
		return p
	}
	// 每个场景：order-1 已 dump 开窗，order-2 再 OOM
	setup := func(order3Ready bool, activeDump bool) (*LogOOMAutoDumpService, *fake.Clientset) {
		order3 := oomPod("order-3")
		if !order3Ready {
			order3.Status.Conditions = nil
		}
		client := fake.NewSimpleClientset(dep, rs, oomPod("order-2"), order3)
		records := map[string]*model.DumpRecord{}
		if activeDump {
			records["d2"] = &model.DumpRecord{ID: "d2", Namespace: "biz", PodName: "order-2", Status: model.DumpStatusDumping}
		}
		OOMDump = &OOMDumpService{records: records, cancels: map[string]context.CancelFunc{}}
		s := &LogOOMAutoDumpService{
			deduplicator:    NewDumpDeduplicator(24*time.Hour, ""),
			pendingRestarts: map[string]*OOMLogEntry{},
		}
		s.deduplicator.RecordDump(oomPod("order-1"), entry("order-1"))
		return s, client
	}
	deleteCount := func(client *fake.Clientset) int {
		n := 0
		for _, a := range client.Actions() {
			if a.GetVerb() == "delete" {
				n++
			}
		}
		return n
	}
	deleted := func(client *fake.Clientset) bool { return deleteCount(client) > 0 }

	// 其他副本都就绪：重启
	s, client := setup(true, false)
	s.handleOOMEntry(ctx, client, entry("order-2"))
	if deleteCount(client) != 1 || s.stats.TotalRestarted != 1 {
		t.Errorf("就绪场景应删除一次: deletes=%d restarted=%d", deleteCount(client), s.stats.TotalRestarted)
	}

	// 有进行中的 dump（隔离失败的只读 dump / 手动 dump）：不动
	s, client = setup(true, true)
	s.handleOOMEntry(ctx, client, entry("order-2"))
	if deleted(client) || len(s.pendingRestarts) != 0 {
		t.Errorf("有进行中的 dump 不应重启: deleted=%v pending=%d", deleted(client), len(s.pendingRestarts))
	}

	// 其他副本未就绪：推迟，记入 pending；副本就绪后重试即重启
	s, client = setup(false, false)
	s.handleOOMEntry(ctx, client, entry("order-2"))
	if deleted(client) || s.pendingRestarts["biz/order-2"] == nil {
		t.Fatalf("副本未就绪应推迟: deleted=%v pending=%v", deleted(client), s.pendingRestarts)
	}
	order3, _ := client.CoreV1().Pods("biz").Get(ctx, "order-3", metav1.GetOptions{})
	client.CoreV1().Pods("biz").Update(ctx, readyPod(order3), metav1.UpdateOptions{})
	s.handleOOMEntry(ctx, client, s.pendingRestarts["biz/order-2"])
	if !deleted(client) || len(s.pendingRestarts) != 0 {
		t.Errorf("副本就绪后重试应重启并移出 pending: deleted=%v pending=%v", deleted(client), s.pendingRestarts)
	}
}

func TestQuarantinePod_NonReplicaSetPodSkipped(t *testing.T) {
	for _, owner := range []*metav1.OwnerReference{nil, controllerRef("StatefulSet", "order")} {
		pod := newOOMTestPod("order-0", owner, time.Now())
		client := fake.NewSimpleClientset(pod)

		ok, err := quarantinePod(context.Background(), client, pod)
		if err != nil || ok {
			t.Fatalf("owner=%v: quarantinePod() = %v, %v; want false, nil", owner, ok, err)
		}
		if n := len(client.Actions()); n != 0 {
			t.Fatalf("owner=%v: 非 RS Pod 不应发起任何写操作, got %d actions", owner, n)
		}
	}
}

func TestPodNotDumpableReason(t *testing.T) {
	oomAt := time.Now()
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", Container: "order", Timestamp: oomAt}
	rs := controllerRef("ReplicaSet", "order-7d9f8c6b5")

	deleting := newOOMTestPod("order-1", rs, oomAt.Add(-time.Hour))
	now := metav1.Now()
	deleting.DeletionTimestamp = &now

	quarantined := newOOMTestPod("order-1", rs, oomAt.Add(-time.Hour))
	quarantined.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue

	waiting := newOOMTestPod("order-1", rs, oomAt.Add(-time.Hour))
	waiting.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}

	cases := []struct {
		name     string
		pod      *corev1.Pod
		wantSkip bool
	}{
		{"正常：容器早于OOM启动", newOOMTestPod("order-1", rs, oomAt.Add(-time.Hour)), false},
		{"容器在OOM后已重启", newOOMTestPod("order-1", rs, oomAt.Add(30*time.Second)), true},
		{"Pod正在删除", deleting, true},
		{"Pod已隔离", quarantined, true},
		{"容器未运行", waiting, true},
	}
	for _, c := range cases {
		reason := podNotDumpableReason(c.pod, entry)
		if (reason != "") != c.wantSkip {
			t.Errorf("%s: reason=%q, wantSkip=%v", c.name, reason, c.wantSkip)
		}
	}
}

// 终态清理仅针对已确认停止的任务。超时仍在执行的任务必须保留 Pod。
func TestFinishDump_DeletesQuarantinedPodAndShrinksWindowOnFailure(t *testing.T) {
	oldDump, oldInterval, oldTimeout := OOMDump, autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() { OOMDump, autoDumpPollInterval, autoDumpWaitTimeout = oldDump, oldInterval, oldTimeout })
	autoDumpPollInterval = 5 * time.Millisecond
	autoDumpWaitTimeout = 100 * time.Millisecond

	cases := []struct {
		name       string
		status     model.DumpStatus
		wantFailed bool
	}{
		{"completed", model.DumpStatusCompleted, false},
		{"failed", model.DumpStatusFailed, true},
		{"timeout（一直 dumping）", model.DumpStatusDumping, true},
	}
	for _, c := range cases {
		OOMDump = &OOMDumpService{
			records: map[string]*model.DumpRecord{"d1": {ID: "d1", Status: c.status}},
			cancels: map[string]context.CancelFunc{},
		}
		pod := newOOMTestPod("order-1", nil, time.Now())
		pod.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue
		pod.Annotations = map[string]string{oomTaskAnnotation: "d1"}
		client := fake.NewSimpleClientset(pod)
		entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order"}
		s := &LogOOMAutoDumpService{deduplicator: NewDumpDeduplicator(24*time.Hour, "")}
		token := s.deduplicator.RecordDump(pod, entry)

		s.finishDump(client, pod, entry, "d1", token, true)

		if _, err := client.CoreV1().Pods("biz").Get(context.Background(), "order-1", metav1.GetOptions{}); (err == nil) != (c.status == model.DumpStatusDumping) {
			t.Errorf("%s: unexpected Pod state: %v", c.name, err)
		}
		if got := s.deduplicator.windows["biz/app/order"].Failed; got != c.wantFailed {
			t.Errorf("%s: 窗口 Failed = %v, want %v", c.name, got, c.wantFailed)
		}
		for _, a := range client.Actions() {
			if a.GetResource().Resource != "pods" {
				t.Errorf("%s: 不应操作 %s", c.name, a.GetResource().Resource)
			}
		}
	}
}

func TestCleanupQuarantinedPods_OnlyDeletesQuarantined(t *testing.T) {
	leftover := newOOMTestPod("order-old", nil, time.Now())
	leftover.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue
	leftover.Annotations = map[string]string{oomDumpAtAnnotation: time.Now().Add(-time.Hour).Format(time.RFC3339)}
	healthy := newOOMTestPod("order-new", controllerRef("ReplicaSet", "order-7d9f8c6b5"), time.Now())
	client := fake.NewSimpleClientset(leftover, healthy)

	cleanupQuarantinedPods(client, []string{"biz"})

	if _, err := client.CoreV1().Pods("biz").Get(context.Background(), "order-old", metav1.GetOptions{}); err == nil {
		t.Error("遗留的被隔离 Pod 未被清理")
	}
	if _, err := client.CoreV1().Pods("biz").Get(context.Background(), "order-new", metav1.GetOptions{}); err != nil {
		t.Errorf("健康 Pod 被误删: %v", err)
	}
}

// 入库延迟的日志：时间戳早于上一轮查询结束时间、但上一轮还查不到，本轮必须被处理且只处理一次
func TestFilterNewEntries_LateLogStillProcessedOnce(t *testing.T) {
	s := &LogOOMAutoDumpService{
		config: &config.LogOOMAutoDumpConfig{Query: config.OOMQueryConfig{LookbackWindow: 120}},
		seen:   map[string]time.Time{},
	}
	t0 := time.Now()
	e1 := &OOMLogEntry{Namespace: "biz", PodName: "order-1", Timestamp: t0.Add(-10 * time.Second)}

	if got := s.filterNewEntries([]*OOMLogEntry{e1}, t0); len(got) != 1 {
		t.Fatalf("第一轮 got %d entries, want 1", len(got))
	}

	// 第二轮：e1 重叠窗口再次出现；e2 时间戳早于第一轮的 end（t0），是迟到入库的日志
	late := &OOMLogEntry{Namespace: "biz", PodName: "order-2", Timestamp: t0.Add(-5 * time.Second)}
	got := s.filterNewEntries([]*OOMLogEntry{e1, late}, t0.Add(60*time.Second))
	if len(got) != 1 || got[0] != late {
		t.Fatalf("第二轮 got %v, want 仅迟到日志", got)
	}

	// 第三轮：都已处理过
	if got := s.filterNewEntries([]*OOMLogEntry{e1, late}, t0.Add(120*time.Second)); len(got) != 0 {
		t.Fatalf("第三轮 got %d entries, want 0", len(got))
	}

	// 过期记录被清理
	s.filterNewEntries(nil, t0.Add(10*time.Minute))
	if len(s.seen) != 0 {
		t.Fatalf("seen 未清理过期记录: %d", len(s.seen))
	}
}

func newWindowTestPod(name, rs, image string) *corev1.Pod {
	pod := newOOMTestPod(name, controllerRef("ReplicaSet", rs), time.Now())
	pod.Labels[podTemplateHashLabel] = rs[strings.LastIndex(rs, "-")+1:]
	pod.Spec.Containers[0].Image = image
	pod.CreationTimestamp = metav1.NewTime(time.Now().Add(time.Minute)) // 默认晚于测试中已记录的 dump
	return pod
}

func TestDedupKey(t *testing.T) {
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order-app"}

	if got := dedupKey(newWindowTestPod("order-1", "order-7d9f8c6b5", "v1"), entry); got != "biz/deployment/order" {
		t.Errorf("RS 托管 Pod: key = %q, want biz/deployment/order", got)
	}
	// 非 Deployment 托管退化为 app，再退化为 Pod
	sts := newOOMTestPod("order-0", controllerRef("StatefulSet", "order"), time.Now())
	if got := dedupKey(sts, entry); got != "biz/app/order-app" {
		t.Errorf("StatefulSet Pod: key = %q, want biz/app/order-app", got)
	}
	if got := dedupKey(sts, &OOMLogEntry{Namespace: "biz", PodName: "order-0"}); got != "biz/pod/order-0" {
		t.Errorf("缺 app: key = %q, want biz/pod/order-0", got)
	}
	// RS 名与 pod-template-hash 对不上（如被改写过 hash）时不猜 Deployment 名
	mismatch := newWindowTestPod("order-1", "order-7d9f8c6b5", "v1")
	mismatch.Labels[podTemplateHashLabel] = "7d9f8c6b5-oomdump"
	if got := dedupKey(mismatch, entry); got != "biz/app/order-app" {
		t.Errorf("hash 不匹配: key = %q, want biz/app/order-app", got)
	}
}

func TestDumpDeduplicator_Window(t *testing.T) {
	d := NewDumpDeduplicator(24*time.Hour, "")
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order"}

	d.RecordDump(newWindowTestPod("order-1", "order-7d9f8c6b5", "order:v1"), entry)

	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1"), entry); ok {
		t.Error("同一 Deployment 同一镜像应处于空窗期")
	}
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("pay-1", "pay-5c4b3a2", "pay:v1"), entry); !ok {
		t.Error("不同 Deployment 不应受影响")
	}
	// 发版：新 RS、新镜像
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-3", "order-6a5b4c3d2", "order:v2"), entry); !ok {
		t.Error("空窗期内镜像变化（发版）应放行")
	}
	// rollout restart：新 RS、镜像不变，不算发版
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-4", "order-6a5b4c3d2", "order:v1"), entry); ok {
		t.Error("镜像未变（仅重启）应仍在空窗期")
	}
	// 只有注入的 sidecar 变化，不算发版
	withSidecar := newWindowTestPod("order-4", "order-6a5b4c3d2", "order:v1")
	withSidecar.Spec.Containers = append(withSidecar.Spec.Containers, corev1.Container{Name: "istio-proxy", Image: "proxy:1.20"})
	if ok, _ := d.ShouldTriggerDump(withSidecar, entry); ok {
		t.Error("仅 sidecar 镜像变化应仍在空窗期")
	}

	// 发版 dump 后按新镜像重新计窗
	d.RecordDump(newWindowTestPod("order-3", "order-6a5b4c3d2", "order:v2"), entry)
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-5", "order-6a5b4c3d2", "order:v2"), entry); ok {
		t.Error("重新计窗后同版本应处于空窗期")
	}
	// 滚动发版中残留的旧版本 Pod（创建早于上次 dump）镜像不同也不放行，避免新旧交替来回 dump
	oldPod := newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1")
	oldPod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	if ok, _ := d.ShouldTriggerDump(oldPod, entry); ok {
		t.Error("早于上次 dump 创建的旧版本 Pod 应仍在空窗期")
	}
	// 回滚：新建的 v1 Pod 晚于上次 dump，镜像不同，放行
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-6", "order-7d9f8c6b5", "order:v1"), entry); !ok {
		t.Error("回滚产生的新 Pod 应放行")
	}

	// 空窗期过期放行，并被 cleanup 清理
	d.windows["biz/deployment/order"].DumpedAt = time.Now().Add(-25 * time.Hour)
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-5", "order-6a5b4c3d2", "order:v2"), entry); !ok {
		t.Error("空窗期过期应放行")
	}
	d.cleanup()
	if _, ok := d.windows["biz/deployment/order"]; ok {
		t.Error("过期记录应被清理")
	}
}

func TestDumpDeduplicator_NativeSidecarWindow(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	pod := newWindowTestPod("order-1", "order-7d9f8c6b5", "order:v1")
	pod.Spec.InitContainers = []corev1.Container{
		{Name: "custom-agent", Image: "agent:v1", RestartPolicy: &always},
		{Name: "istio-proxy", Image: "proxy:v1", RestartPolicy: &always},
		{Name: "migrate", Image: "migrate:v1"},
	}
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order", Container: "custom-agent"}
	d := NewDumpDeduplicator(24*time.Hour, "")
	dumpedAt := d.RecordDump(pod, entry)
	if got := d.windows[dedupKey(pod, entry)].Image; got != "custom-agent=agent:v1" {
		t.Errorf("原生 Sidecar 镜像指纹 = %q, want custom-agent=agent:v1", got)
	}

	for _, tc := range []struct {
		name     string
		update   func(*corev1.Pod)
		wantDump bool
	}{
		{name: "same image", update: func(p *corev1.Pod) { p.Spec.InitContainers[0].Image = "agent:v1" }},
		{name: "target sidecar upgrade", update: func(p *corev1.Pod) { p.Spec.InitContainers[0].Image = "agent:v2" }, wantDump: true},
		{name: "app upgrade only", update: func(p *corev1.Pod) { p.Spec.Containers[0].Image = "order:v2" }},
		{name: "other sidecar upgrade only", update: func(p *corev1.Pod) { p.Spec.InitContainers[1].Image = "proxy:v2" }},
		{name: "one-shot init upgrade only", update: func(p *corev1.Pod) { p.Spec.InitContainers[2].Image = "migrate:v2" }},
		{name: "different image on old pod", update: func(p *corev1.Pod) {
			p.Spec.InitContainers[0].Image = "agent:v2"
			p.CreationTimestamp = metav1.NewTime(dumpedAt.Add(-time.Minute))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := pod.DeepCopy()
			candidate.Name = "order-2"
			candidate.CreationTimestamp = metav1.NewTime(dumpedAt.Add(time.Minute))
			tc.update(candidate)
			if ok, reason := d.ShouldTriggerDump(candidate, entry); ok != tc.wantDump {
				t.Errorf("ShouldTriggerDump() = %v (%s), want %v", ok, reason, tc.wantDump)
			}
		})
	}

	upgraded := pod.DeepCopy()
	upgraded.Spec.InitContainers[0].Image = "agent:v2"
	d.RecordDump(upgraded, entry)
	upgraded.CreationTimestamp = metav1.NewTime(time.Now().Add(time.Minute))
	if ok, _ := d.ShouldTriggerDump(upgraded, entry); ok {
		t.Error("原生 Sidecar 升级后重新计窗，同版本应处于空窗期")
	}
}

func TestDumpDeduplicator_MarkFailed(t *testing.T) {
	d := NewDumpDeduplicator(24*time.Hour, "")
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order"}
	pod := newWindowTestPod("order-1", "order-7d9f8c6b5", "order:v1")
	key := "biz/deployment/order"

	token := d.RecordDump(pod, entry)
	d.MarkFailed(pod, entry, token)
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1"), entry); ok {
		t.Error("dump 失败后重试冷却内仍应跳过")
	}
	d.windows[key].DumpedAt = time.Now().Add(-dumpFailedRetryCooldown - time.Minute)
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1"), entry); !ok {
		t.Error("dump 失败后重试冷却过期应放行（而不是等满空窗期）")
	}
	d.cleanup()
	if _, ok := d.windows[key]; ok {
		t.Error("过期的失败窗口应被清理")
	}

	// 旧 dump 的失败结果不能覆盖之后新开的窗口
	stale := d.RecordDump(pod, entry)
	d.windows[key].DumpedAt = stale.Add(-time.Hour)
	stale = d.windows[key].DumpedAt
	d.RecordDump(pod, entry)
	d.MarkFailed(pod, entry, stale)
	if d.windows[key].Failed {
		t.Error("token 不符时不应修改窗口")
	}
}

func TestDumpDeduplicator_PersistAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "oom_dump_windows.json")
	entry := &OOMLogEntry{Namespace: "biz", PodName: "order-1", AppName: "order"}

	NewDumpDeduplicator(24*time.Hour, path).RecordDump(newWindowTestPod("order-1", "order-7d9f8c6b5", "order:v1"), entry)

	d := NewDumpDeduplicator(24*time.Hour, path)
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-2", "order-7d9f8c6b5", "order:v1"), entry); ok {
		t.Error("重启后空窗期应仍生效")
	}
	if ok, _ := d.ShouldTriggerDump(newWindowTestPod("order-3", "order-6a5b4c3d2", "order:v2"), entry); !ok {
		t.Error("重启后镜像变化应放行")
	}

	// 文件损坏：备份后从空启动
	if err := os.WriteFile(path, []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	d = NewDumpDeduplicator(24*time.Hour, path)
	if len(d.windows) != 0 {
		t.Errorf("损坏文件应从空启动, got %d", len(d.windows))
	}
	if matches, _ := filepath.Glob(path + ".corrupt-*"); len(matches) != 1 {
		t.Errorf("损坏文件应被备份, got %v", matches)
	}
}

func TestHandleOOMHook_ZeroTrustIPAndSidecarSafeDump(t *testing.T) {
	oldDump, oldInterval, oldTimeout := OOMDump, autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() { OOMDump, autoDumpPollInterval, autoDumpWaitTimeout = oldDump, oldInterval, oldTimeout })
	autoDumpPollInterval = 5 * time.Millisecond
	autoDumpWaitTimeout = 100 * time.Millisecond

	OOMDump = &OOMDumpService{
		records: map[string]*model.DumpRecord{
			"dump-order":      {ID: "dump-order", Status: model.DumpStatusCompleted},
			"dump-standalone": {ID: "dump-standalone", Status: model.DumpStatusCompleted},
		},
		cancels: map[string]context.CancelFunc{},
	}

	startedAt := time.Now().Add(-10 * time.Minute)
	// 模拟 OTel Collector 边车排在 Containers[0]、业务容器排在 Containers[1]
	orderPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "order-7d9f8c6b5-abcde",
			Namespace:       "biz",
			UID:             types.UID("uid-order-1"),
			ResourceVersion: "1",
			Labels:          map[string]string{"app": "order", podTemplateHashLabel: "7d9f8c6b5"},
			Annotations:     map[string]string{oomHookInjectedAnnotation: oomHookInjectedValue},
			OwnerReferences: []metav1.OwnerReference{*controllerRef("ReplicaSet", "order-7d9f8c6b5")},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "otc-container", Image: "otel/opentelemetry-collector-contrib:0.120.0"},
				{Name: "order", Image: "order:v1"},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.244.0.143",
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "otc-container", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(startedAt)}}},
				{Name: "order", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(startedAt)}}},
			},
		},
	}

	kubeaPod := newOOMTestPod("kubea-server-1", nil, startedAt)
	kubeaPod.UID = types.UID("uid-kubea-1")
	kubeaPod.Labels["app"] = "kubea"
	kubeaPod.Status.PodIP = "10.244.0.10"

	standalonePod := newOOMTestPod("billing-standalone", nil, startedAt)
	standalonePod.UID = types.UID("uid-billing-1")
	standalonePod.Labels = map[string]string{"app": "billing"}
	standalonePod.Spec.Containers[0].Name = "billing"
	standalonePod.Status.ContainerStatuses[0].Name = "billing"
	standalonePod.Status.PodIP = "10.244.0.144"

	client := fake.NewSimpleClientset(orderPod, kubeaPod, standalonePod)
	var triggeredReqs []*model.TriggerDumpRequest

	svc := &LogOOMAutoDumpService{
		deduplicator: NewDumpDeduplicator(24*time.Hour, ""),
		config: &config.LogOOMAutoDumpConfig{
			Enabled:     true,
			TriggerMode: config.OOMTriggerModeHybrid,
			Query: config.OOMQueryConfig{
				TargetNamespaces: []string{"biz"},
				ExcludeApps:      []string{"kubea"},
			},
			AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
		},
		pendingRestarts: map[string]*OOMLogEntry{},
		hookSeen:        map[string]time.Time{},
		dumpTrigger: func(_ context.Context, _ string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
			copied := *req
			triggeredReqs = append(triggeredReqs, &copied)
			if req.PodName == standalonePod.Name {
				return &model.TriggerDumpResponse{DumpID: "dump-standalone", Status: string(model.DumpStatusDumping)}, nil
			}
			return &model.TriggerDumpResponse{DumpID: "dump-order", Status: string(model.DumpStatusDumping)}, nil
		},
	}

	ctx := context.Background()

	// 1. 未知/外部伪造源 IP（如经 NodePort 30191 打入）必须 403 拒绝
	code, body := svc.HandleOOMHook(ctx, client, "192.168.1.99", "order", false)
	if code != 403 || body["status"] != "rejected" {
		t.Fatalf("未知IP应返回 403 rejected, got code=%d body=%v", code, body)
	}
	if len(triggeredReqs) != 0 {
		t.Fatalf("未知IP不应触发任何 dump, got %d", len(triggeredReqs))
	}

	// 2. 排除列表内的自身 Pod（kubea）应跳过
	code, body = svc.HandleOOMHook(ctx, client, "10.244.0.10", "", false)
	if code != 200 || body["status"] != "skipped" {
		t.Fatalf("排除应用应返回 200 skipped, got code=%d body=%v", code, body)
	}

	// 3. 真实业务 Pod IP 回调（即使误传边车名也必须自动矫正到业务主容器 order）
	code, body = svc.HandleOOMHook(ctx, client, "10.244.0.143", "otc-container", false)
	if code != 202 || body["container"] != "order" {
		t.Fatalf("合法Pod回调应返回 202 且锁定业务容器 order, got code=%d body=%v", code, body)
	}
	if len(triggeredReqs) != 1 || triggeredReqs[0].ContainerName != "order" || triggeredReqs[0].DumpType != model.DumpTypeAuto {
		t.Fatalf("应向业务容器 order 触发自动 dump, got %+v", triggeredReqs)
	}
	// 等待后台 finishDump 删除已隔离 Pod
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := client.CoreV1().Pods("biz").Get(ctx, orderPod.Name, metav1.GetOptions{}); err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := client.CoreV1().Pods("biz").Get(ctx, orderPod.Name, metav1.GetOptions{}); err == nil {
		t.Errorf("dump 完成后被隔离 Pod %s 应被自动删除", orderPod.Name)
	}

	// 4. 同一 Pod UID 5 分钟内重复回调幂等拦截
	code1, _ := svc.HandleOOMHook(ctx, client, "10.244.0.144", "billing", false)
	code2, body2 := svc.HandleOOMHook(ctx, client, "10.244.0.144", "billing", false)
	if code1 != 202 || code2 != 200 || body2["status"] != "duplicate" {
		t.Fatalf("同 Pod UID 二次回调应返回 200 duplicate, got code1=%d code2=%d body2=%v", code1, code2, body2)
	}
	if len(triggeredReqs) != 2 {
		t.Errorf("重复回调不应二次触发 dump, got %d triggers", len(triggeredReqs))
	}
	svc.finishWg.Wait()
}

func TestHandleOOMEntry_HybridModeSkipsInjectedPodFromLogs(t *testing.T) {
	oldDump, oldInterval, oldTimeout := OOMDump, autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() { OOMDump, autoDumpPollInterval, autoDumpWaitTimeout = oldDump, oldInterval, oldTimeout })
	autoDumpPollInterval = 5 * time.Millisecond
	autoDumpWaitTimeout = 50 * time.Millisecond
	OOMDump = &OOMDumpService{
		records: map[string]*model.DumpRecord{"d1": {ID: "d1", Status: model.DumpStatusCompleted}},
		cancels: map[string]context.CancelFunc{},
	}

	startedAt := time.Now().Add(-30 * time.Minute)
	injectedPod := newOOMTestPod("auth-injected-1", controllerRef("ReplicaSet", "auth-7d9f8c6b5"), startedAt)
	injectedPod.Labels["app"] = "auth"
	injectedPod.Annotations = map[string]string{oomHookInjectedAnnotation: oomHookInjectedValue}
	injectedPod.Status.PodIP = "10.244.0.21"

	legacyPod := newOOMTestPod("gateway-legacy-1", controllerRef("ReplicaSet", "gateway-7d9f8c6b5"), startedAt)
	legacyPod.Labels["app"] = "gateway"
	legacyPod.Status.PodIP = "10.244.0.22"

	client := fake.NewSimpleClientset(injectedPod, legacyPod)
	var dumpedPods []string
	svc := &LogOOMAutoDumpService{
		deduplicator: NewDumpDeduplicator(24*time.Hour, ""),
		config: &config.LogOOMAutoDumpConfig{
			Enabled:     true,
			TriggerMode: config.OOMTriggerModeHybrid,
			AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
		},
		pendingRestarts: map[string]*OOMLogEntry{},
		hookSeen:        map[string]time.Time{},
		dumpTrigger: func(_ context.Context, _ string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
			dumpedPods = append(dumpedPods, req.PodName)
			return &model.TriggerDumpResponse{DumpID: "d1", Status: string(model.DumpStatusDumping)}, nil
		},
	}

	ctx := context.Background()
	oomAt := time.Now()

	// 1. 已注入 /oom-hook 的 Pod：来自日志的候选（例如 DEBUG 打印下游 OOM 异常栈）必须完全跳过！
	svc.handleOOMEntry(ctx, client, &OOMLogEntry{
		Namespace: "biz",
		PodName:   injectedPod.Name,
		AppName:   "auth",
		Container: "order",
		Timestamp: oomAt,
		FromHook:  false,
	})
	if len(dumpedPods) != 0 || svc.stats.TotalSkipped != 1 {
		t.Fatalf("已注入 Pod 的日志 OOM 候选必须跳过: dumped=%v skipped=%d", dumpedPods, svc.stats.TotalSkipped)
	}
	gotInjected, _ := client.CoreV1().Pods("biz").Get(ctx, injectedPod.Name, metav1.GetOptions{})
	if gotInjected.Labels[oomDumpQuarantineLabel] != "" {
		t.Fatalf("被跳过的已注入 Pod 绝不应被隔离: labels=%v", gotInjected.Labels)
	}

	// 2. 尚未滚动重启的存量无注解 Pod：在 hybrid 模式下仍由日志兜底触发
	svc.handleOOMEntry(ctx, client, &OOMLogEntry{
		Namespace: "biz",
		PodName:   legacyPod.Name,
		AppName:   "gateway",
		Container: "order",
		Timestamp: oomAt,
		FromHook:  false,
	})
	if len(dumpedPods) != 1 || dumpedPods[0] != legacyPod.Name {
		t.Fatalf("未注入的存量 Pod 在 hybrid 模式下应由日志触发 dump, got %v", dumpedPods)
	}

	// 3. 已注入 Pod 收到真实 JVM 回调（FromHook=true）时正常触发
	svc.handleOOMEntry(ctx, client, &OOMLogEntry{
		Namespace: "biz",
		PodName:   injectedPod.Name,
		AppName:   "auth",
		Container: "order",
		Timestamp: oomAt,
		FromHook:  true,
	})
	if len(dumpedPods) != 2 || dumpedPods[1] != injectedPod.Name {
		t.Fatalf("已注入 Pod 收到真实回调应正常触发 dump, got %v", dumpedPods)
	}
	svc.finishWg.Wait()
}

func TestLogOOMAutoDumpService_HookOnlyModeStartsWithoutLogBackend(t *testing.T) {
	oldSvc := LogOOMAutoDump
	t.Cleanup(func() { LogOOMAutoDump = oldSvc })

	cfg := &config.LogOOMAutoDumpConfig{
		Enabled:     true,
		TriggerMode: config.OOMTriggerModeHook,
		Query: config.OOMQueryConfig{
			PollInterval:     1,
			TargetNamespaces: []string{"default"},
		},
		Dedup: config.DedupConfig{
			DumpWindowHours: 24,
			StateFile:       filepath.Join(t.TempDir(), "windows.json"),
		},
	}
	InitLogOOMAutoDumpService(cfg)
	if LogOOMAutoDump == nil {
		t.Fatal("InitLogOOMAutoDumpService 在 hook 模式下不应为 nil")
	}
	if err := LogOOMAutoDump.Start(); err != nil {
		t.Fatalf("hook 模式无日志后端时 Start() 应成功, got err=%v", err)
	}
	defer LogOOMAutoDump.Stop()

	status := LogOOMAutoDump.GetStatus()
	if status["trigger_mode"] != config.OOMTriggerModeHook || status["detection"] != "hook_only" {
		t.Errorf("status 不符合预期: %v", status)
	}
	if !LogOOMAutoDump.IsRunning() {
		t.Error("服务应处于运行态")
	}
}

func TestHandleOOMHook_ConcurrentCallbacksRespectDedupAndMaxUnavailable(t *testing.T) {
	oldDump, oldInterval, oldTimeout := OOMDump, autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() { OOMDump, autoDumpPollInterval, autoDumpWaitTimeout = oldDump, oldInterval, oldTimeout })
	autoDumpPollInterval = 10 * time.Millisecond
	autoDumpWaitTimeout = 200 * time.Millisecond

	OOMDump = &OOMDumpService{
		records: map[string]*model.DumpRecord{
			"d-concurrent": {ID: "d-concurrent", Status: model.DumpStatusCompleted},
		},
		cancels: map[string]context.CancelFunc{},
	}

	replicas := int32(2)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "order", Namespace: "biz"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "order"}},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "order-7d9f8c6b5",
			Namespace:       "biz",
			OwnerReferences: []metav1.OwnerReference{*controllerRef("Deployment", "order")},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "order", podTemplateHashLabel: "7d9f8c6b5"}},
		},
	}

	startedAt := time.Now().Add(-20 * time.Minute)
	makeReadyReplica := func(name, uid, ip string) *corev1.Pod {
		p := newWindowTestPod(name, "order-7d9f8c6b5", "order:v1")
		p.UID = types.UID(uid)
		p.Status.PodIP = ip
		p.Status.ContainerStatuses[0].ContainerID = "containerd://" + uid
		p.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(startedAt)
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		return p
	}
	pod1 := makeReadyReplica("order-1", "uid-1", "10.244.0.51")
	pod2 := makeReadyReplica("order-2", "uid-2", "10.244.0.52")
	hostNetPod := makeReadyReplica("node-agent", "uid-host", "10.0.0.155")
	hostNetPod.Labels = map[string]string{"app": "node-agent"}
	hostNetPod.Spec.HostNetwork = true

	client := fake.NewSimpleClientset(dep, rs, pod1, pod2, hostNetPod)

	var mu sync.Mutex
	var dumped []string
	svc := &LogOOMAutoDumpService{
		deduplicator: NewDumpDeduplicator(24*time.Hour, ""),
		config: &config.LogOOMAutoDumpConfig{
			Enabled:     true,
			TriggerMode: config.OOMTriggerModeHybrid,
			Query:       config.OOMQueryConfig{TargetNamespaces: []string{"biz"}},
			AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
		},
		running:         true,
		pendingRestarts: map[string]*OOMLogEntry{},
		hookSeen:        map[string]time.Time{},
		dumpTrigger: func(_ context.Context, _ string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
			// 模拟触发耗时，放大无锁时的并发窗口
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			dumped = append(dumped, req.PodName)
			mu.Unlock()
			return &model.TriggerDumpResponse{DumpID: "d-concurrent", Status: string(model.DumpStatusDumping)}, nil
		},
	}

	// 1. hostNetwork Pod 的源 IP 必须拒绝（防 NodePort SNAT 伪造）
	if code, _ := svc.HandleOOMHook(context.Background(), client, "10.0.0.155", "order", false); code != http.StatusForbidden {
		t.Fatalf("hostNetwork Pod IP 应返回 403 Forbidden, got %d", code)
	}

	// 2. 双副本同时触发 /oom-hook：只能隔离+Dump 其中 1 个副本，另 1 个必须因 maxUnavailable=1 推迟重启，绝不能造成双副本同时不可用
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		svc.HandleOOMHook(context.Background(), client, "10.244.0.51", "order", false)
	}()
	go func() {
		defer wg.Done()
		svc.HandleOOMHook(context.Background(), client, "10.244.0.52", "order", false)
	}()
	wg.Wait()

	mu.Lock()
	dumpCount := len(dumped)
	mu.Unlock()
	if dumpCount != 1 {
		t.Fatalf("并发 OOM 只应触发 1 次 dump，实际触发 %d 次 (%v)", dumpCount, dumped)
	}
	if svc.stats.TotalRestarted != 0 || len(svc.pendingRestarts) != 1 {
		t.Fatalf("第二个副本因无可用替补应推迟入队而非立即重启: restarted=%d pending=%d", svc.stats.TotalRestarted, len(svc.pendingRestarts))
	}
	svc.finishWg.Wait()

	// 3. 服务停止态（IsRunning=false）时 GinOOMHookHandler 必须忽略回调
	gin.SetMode(gin.TestMode)
	oldGlobal := LogOOMAutoDump
	t.Cleanup(func() { LogOOMAutoDump = oldGlobal })
	svc.running = false
	LogOOMAutoDump = svc

	r := gin.New()
	r.POST("/oom-hook/:container", GinOOMHookHandler())
	req := httptest.NewRequest(http.MethodPost, "/oom-hook/order", nil)
	req.RemoteAddr = "10.244.0.51:45678"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignored"`) {
		t.Fatalf("服务停止态时 /oom-hook 应返回 ignored, got code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleOOMEntry_HybridModeFallsBackToLogsForStaleCallbackPod(t *testing.T) {
	oldDump, oldInt, oldOut := OOMDump, autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() { OOMDump, autoDumpPollInterval, autoDumpWaitTimeout = oldDump, oldInt, oldOut })
	autoDumpPollInterval, autoDumpWaitTimeout = 5*time.Millisecond, 50*time.Millisecond
	OOMDump = &OOMDumpService{records: map[string]*model.DumpRecord{"d1": {ID: "d1", Status: model.DumpStatusCompleted}}, cancels: map[string]context.CancelFunc{}}
	const newCB = "http://kubea.kubea-system.svc:19191/oom-hook"
	mkPod := func(name, app, cbURL string) *corev1.Pod {
		p := newOOMTestPod(name, controllerRef("ReplicaSet", app+"-7d9f8c6b5"), time.Now().Add(-30*time.Minute))
		p.Labels["app"], p.Annotations = app, map[string]string{oomHookInjectedAnnotation: oomHookInjectedValue}
		p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: envJavaToolOptions, Value: "-XX:OnOutOfMemoryError='curl -X POST " + cbURL + "/order'"}}
		return p
	}
	stalePod, newPod := mkPod("order-stale-1", "order", "http://kubea-service.default.svc:19191/oom-hook"), mkPod("pay-new-1", "pay", newCB)
	var dumped []string
	svc := &LogOOMAutoDumpService{
		deduplicator:    NewDumpDeduplicator(24*time.Hour, ""),
		config:          &config.LogOOMAutoDumpConfig{Enabled: true, TriggerMode: config.OOMTriggerModeHybrid, AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"}, Webhook: config.OOMWebhookConfig{CallbackURL: newCB}},
		pendingRestarts: map[string]*OOMLogEntry{}, hookSeen: map[string]time.Time{},
		dumpTrigger: func(_ context.Context, _ string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
			dumped = append(dumped, req.PodName)
			return &model.TriggerDumpResponse{DumpID: "d1", Status: string(model.DumpStatusDumping)}, nil
		},
	}
	ctx, now, client := context.Background(), time.Now(), fake.NewSimpleClientset(stalePod, newPod)
	svc.handleOOMEntry(ctx, client, &OOMLogEntry{Namespace: "biz", PodName: stalePod.Name, AppName: "order", Container: "order", Timestamp: now})
	svc.handleOOMEntry(ctx, client, &OOMLogEntry{Namespace: "biz", PodName: newPod.Name, AppName: "pay", Container: "order", Timestamp: now})
	if len(dumped) != 1 || dumped[0] != stalePod.Name || svc.stats.TotalSkipped != 1 {
		t.Fatalf("旧回调 Pod 应回落日志触发 dump 且新回调 Pod 应跳过: dumped=%v skipped=%d", dumped, svc.stats.TotalSkipped)
	}
	svc.finishWg.Wait()
}

func TestHandleOOMHook_SkipsLegacyKubeaServerAndPartOfLabels(t *testing.T) {
	startedAt := time.Now().Add(-10 * time.Minute)
	legacyPod := newOOMTestPod("kubea-server-1", nil, startedAt)
	legacyPod.Namespace = "default"
	legacyPod.UID = types.UID("uid-legacy-kubea")
	legacyPod.Labels = map[string]string{"app": "kubea-server"}
	legacyPod.Status.PodIP = "10.244.0.21"

	sidecarPod := newOOMTestPod("kubea-agent-sidecar-0", nil, startedAt)
	sidecarPod.Namespace = "default"
	sidecarPod.UID = types.UID("uid-sidecar")
	sidecarPod.Labels = map[string]string{"app": "custom-sidecar", "app.kubernetes.io/part-of": "kubea"}
	sidecarPod.Status.PodIP = "10.244.0.22"

	client := fake.NewSimpleClientset(legacyPod, sidecarPod)
	triggered := 0
	svc := &LogOOMAutoDumpService{
		deduplicator: NewDumpDeduplicator(24*time.Hour, ""),
		config: &config.LogOOMAutoDumpConfig{
			Enabled:     true,
			TriggerMode: config.OOMTriggerModeHybrid,
			Query:       config.OOMQueryConfig{TargetNamespaces: []string{"default"}, ExcludeApps: []string{"kubea"}},
			AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
		},
		pendingRestarts: map[string]*OOMLogEntry{},
		hookSeen:        map[string]time.Time{},
		dumpTrigger: func(_ context.Context, _ string, _ *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
			triggered++
			return &model.TriggerDumpResponse{DumpID: "d-skip"}, nil
		},
	}

	for _, ip := range []string{"10.244.0.21", "10.244.0.22"} {
		code, body := svc.HandleOOMHook(context.Background(), client, ip, "", false)
		if code != http.StatusOK || body["status"] != "skipped" {
			t.Fatalf("ip=%s 应被跳过, got code=%d body=%v", ip, code, body)
		}
	}
	svc.processOOMEntry(&OOMLogEntry{Namespace: "default", PodName: "kubea-server-1", AppName: "kubea-server", Timestamp: time.Now()})
	if triggered != 0 || svc.stats.TotalSkipped != 3 {
		t.Fatalf("legacy kubea-server/part-of 不应触发 dump, triggered=%d skipped=%d", triggered, svc.stats.TotalSkipped)
	}
}
