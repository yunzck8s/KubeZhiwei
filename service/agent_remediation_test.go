package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestRemediationEnv(t *testing.T, mode string, objs ...runtime.Object) (*AgentInvestigator, *AgentAlertReportStore, *AgentProviderStore, *fake.Clientset) {
	t.Helper()
	providers := newTestProviderStore(t)
	p := createTestProvider(t, providers, AgentTemplateDeepseek, "sk-rem-key")
	if err := providers.UpdateSettings(AgentSceneSettings{
		Investigate:        AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
		InvestigateEnabled: true,
		Remediation: AgentRemediationSettings{
			Mode:               mode,
			AllowedNamespaces:  []string{"default"},
			ExcludedWorkloads:  []string{"app-gateway"},
			CooldownMinutes:    60,
			MaxActionsPerHour:  2,
			ExternalConsoleURL: "https://kubea.example.com",
		},
	}); err != nil {
		t.Fatalf("UpdateSettings 失败: %v", err)
	}
	reports := newTestReportStore(t)
	audit := NewAgentAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	agent := &AgentService{Providers: providers, Audit: audit, ActionLedger: NewAgentActionLedgerService(nil)}
	inv := NewAgentInvestigator(agent, reports, time.Hour, 0)
	inv.channels = func() map[string][]string { return nil }
	inv.verifyTimeout = 50 * time.Millisecond
	inv.verifyPollInterval = 10 * time.Millisecond

	cs := fake.NewSimpleClientset(objs...)
	inv.k8sClientFn = func() (kubernetes.Interface, error) { return cs, nil }
	return inv, reports, providers, cs
}

func makeReadyDeploy(ns, name, image string, replicas, rev int32) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
	lbls := map[string]string{"app": name}
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   ns,
			UID:         types.UID("uid-deploy-" + name),
			Generation:  1,
			Labels:      lbls,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": string(rune('0' + rev))},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: lbls},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbls},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main-app", Image: image}},
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Replicas:           replicas,
			UpdatedReplicas:    replicas,
			AvailableReplicas:  replicas,
			ReadyReplicas:      replicas,
		},
	}
	if rev >= 10 {
		deploy.Annotations["deployment.kubernetes.io/revision"] = "2"
	}
	isCtrl := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name + "-rs-cur",
			Namespace:   ns,
			UID:         types.UID("uid-rs-" + name),
			Annotations: map[string]string{"deployment.kubernetes.io/revision": deploy.Annotations["deployment.kubernetes.io/revision"]},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       name,
				UID:        deploy.UID,
				Controller: &isCtrl,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: deploy.Spec.Template,
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-pod-1",
			Namespace: ns,
			UID:       types.UID("uid-pod-" + name),
			Labels:    lbls,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       rs.Name,
				UID:        rs.UID,
				Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main-app", Image: image}},
		},
	}
	return deploy, rs, pod
}

func TestAgentRemediationPolicyGateHardBlocks(t *testing.T) {
	dOrder, rsOrder, pOrder := makeReadyDeploy("default", "order-svc", "reg/order:v2", 2, 2)
	dKubea, rsKubea, pKubea := makeReadyDeploy("default", "kubea", "reg/kubea:v1", 1, 1)
	dExcl, rsExcl, pExcl := makeReadyDeploy("default", "app-gateway", "reg/gw:v1", 1, 1)
	dPVC, _, _ := makeReadyDeploy("default", "redis-pvc", "redis:7", 1, 1)
	dPVC.Spec.Template.Spec.Volumes = []corev1.Volume{{
		Name:         "data",
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc-1"}},
	}}
	dUnlisted, _, _ := makeReadyDeploy("other-biz", "pay-svc", "reg/pay:v1", 1, 1)
	dSys, _, _ := makeReadyDeploy("kube-system", "coredns", "coredns:1", 2, 1)

	isCtrl := true
	pOOM := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "order-svc-oom",
			Namespace: "default",
			Labels:    map[string]string{oomDumpQuarantineLabel: "quarantined"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rsOrder.Name, UID: rsOrder.UID, Controller: &isCtrl,
			}},
		},
	}
	pBare := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bare-pod", Namespace: "default"}}
	pSTS := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mysql-0",
			Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "StatefulSet", Name: "mysql", UID: "uid-sts", Controller: &isCtrl,
			}},
		},
	}

	inv, reports, _, _ := newTestRemediationEnv(t, RemediationModeAuto,
		dOrder, rsOrder, pOrder,
		dKubea, rsKubea, pKubea,
		dExcl, rsExcl, pExcl,
		dPVC, dUnlisted, dSys, pOOM, pBare, pSTS,
	)

	alert := mkAlert(map[string]string{"alertname": "PodCrash", "namespace": "default", "severity": "critical"})
	r, _, err := reports.Start("fp-gate", "2026-08-19T01:00:00Z", "PodCrash", "critical", alert.Labels, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 无运行令牌应被拒绝
	if _, err := inv.HandleRemediationToolCall(context.Background(), remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "default", TargetName: pOrder.Name, Reason: "test",
	}); err == nil {
		t.Fatal("缺少一次性运行令牌必须被拒绝")
	}

	tok, cleanup := inv.registerRemediationRun(r.ID, alert, RemediationModeAuto)
	defer cleanup()
	ctx := withRemediationRunToken(context.Background(), tok)

	cases := []struct {
		name string
		req  remediationToolRequest
		want string
	}{
		{"系统命名空间拦截", remediationToolRequest{Tool: remediationToolRolloutRestart, Namespace: "kube-system", TargetName: "coredns", Reason: "x"}, "系统受保护命名空间"},
		{"未入选白名单命名空间拦截", remediationToolRequest{Tool: remediationToolRolloutRestart, Namespace: "other-biz", TargetName: "pay-svc", Reason: "x"}, "白名单"},
		{"KubeZhiwei 自保护 Deployment", remediationToolRequest{Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "kubea", Reason: "x"}, "自保护"},
		{"KubeZhiwei 自保护 Pod", remediationToolRequest{Tool: remediationToolDeletePod, Namespace: "default", TargetName: pKubea.Name, Reason: "x"}, "自保护"},
		{"排除工作负载拦截", remediationToolRequest{Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "app-gateway", Reason: "x"}, "排除名单"},
		{"挂载 PVC 拦截", remediationToolRequest{Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "redis-pvc", Reason: "x"}, "PVC"},
		{"OOM 隔离抓包 Pod 拦截", remediationToolRequest{Tool: remediationToolDeletePod, Namespace: "default", TargetName: "order-svc-oom", Reason: "x"}, "OOM"},
		{"裸 Pod 拦截", remediationToolRequest{Tool: remediationToolDeletePod, Namespace: "default", TargetName: "bare-pod", Reason: "x"}, "无控制器"},
		{"StatefulSet Pod 拦截", remediationToolRequest{Tool: remediationToolDeletePod, Namespace: "default", TargetName: "mysql-0", Reason: "x"}, "StatefulSet"},
	}

	for _, tc := range cases {
		// 每个子用例重设 rejectCount 以避免达到 3 次上限提前短路
		inv.remediateRuns.lookup(tok).rejectCount.Store(0)
		_, err := inv.HandleRemediationToolCall(ctx, tc.req)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("[%s] 期望错误包含 %q，实际: %v", tc.name, tc.want, err)
		}
	}

	// 跨命名空间拦截（当告警带 namespace 标签且目标不一致）
	inv.agent.Providers.mu.Lock()
	inv.agent.Providers.data.Settings.Remediation.AllowedNamespaces = []string{"default", "other-biz"}
	inv.agent.Providers.mu.Unlock()
	inv.remediateRuns.lookup(tok).rejectCount.Store(0)
	if _, err := inv.HandleRemediationToolCall(ctx, remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "other-biz", TargetName: "pay-svc", Reason: "cross-ns",
	}); err == nil || !strings.Contains(err.Error(), "跨命名空间") {
		t.Fatalf("跨命名空间操作应被拒绝，实际: %v", err)
	}

	// 告警恢复后拦截
	reports.MarkResolved("fp-gate", "2026-08-19T01:00:00Z", time.Now().UTC().Format(time.RFC3339))
	inv.remediateRuns.lookup(tok).rejectCount.Store(0)
	if _, err := inv.HandleRemediationToolCall(ctx, remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "default", TargetName: pOrder.Name, Reason: "resolved",
	}); err == nil || !strings.Contains(err.Error(), "已恢复") {
		t.Fatalf("已恢复告警应拒绝自愈，实际: %v", err)
	}
}

func TestAgentRemediationAutoL1AndBreaker(t *testing.T) {
	d1, rs1, p1 := makeReadyDeploy("default", "order-svc", "reg/order:v2", 2, 2)
	d2, rs2, p2 := makeReadyDeploy("default", "user-svc", "reg/user:v1", 2, 1)
	d3, rs3, p3 := makeReadyDeploy("default", "bill-svc", "reg/bill:v1", 2, 1)

	inv, reports, _, cs := newTestRemediationEnv(t, RemediationModeAuto,
		d1, rs1, p1, d2, rs2, p2, d3, rs3, p3,
	)

	// 1. L1 删除异常 Pod（自动执行 + 45s 复核通过 + 单分诊限 1 次）
	a1 := mkAlert(map[string]string{"alertname": "Crash1", "namespace": "default"})
	r1, _, _ := reports.Start("fp-1", "2026-08-19T01:00:00Z", "Crash1", "critical", a1.Labels, nil)
	tok1, clean1 := inv.registerRemediationRun(r1.ID, a1, RemediationModeAuto)
	defer clean1()
	ctx1 := withRemediationRunToken(context.Background(), tok1)

	res1, err := inv.HandleRemediationToolCall(ctx1, remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "default", TargetName: p1.Name, Reason: "单副本卡死",
	})
	if err != nil {
		t.Fatalf("L1 单 Pod 重建应成功: %v", err)
	}
	if res1["status"] != RemediationStatusExecuted {
		t.Fatalf("预期自动执行，实际: %+v", res1)
	}
	// Pod 应已被删除
	if _, err := cs.CoreV1().Pods("default").Get(context.Background(), p1.Name, metav1.GetOptions{}); err == nil {
		t.Fatal("目标 Pod 应已被删除")
	}
	// 同一分诊不可触发第二次动作
	if _, err := inv.HandleRemediationToolCall(ctx1, remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "user-svc", Reason: "second",
	}); err == nil || !strings.Contains(err.Error(), "最多只允许") {
		t.Fatalf("单分诊应限制最多 1 个动作，实际: %v", err)
	}

	// 2. 同父工作负载 order-svc 滚动重启应命中 60m 单负载冷却并自动降级为 pending_approval
	a1b := mkAlert(map[string]string{"alertname": "Crash1b", "namespace": "default"})
	r1b, _, _ := reports.Start("fp-1b", "2026-08-19T01:05:00Z", "Crash1b", "critical", a1b.Labels, nil)
	tok1b, clean1b := inv.registerRemediationRun(r1b.ID, a1b, RemediationModeAuto)
	defer clean1b()
	res1b, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok1b), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "再次告警",
	})
	if err != nil {
		t.Fatalf("冷却降级不应报错: %v", err)
	}
	if res1b["status"] != RemediationStatusPending || !strings.Contains(res1b["degraded_reason"].(string), "冷却") {
		t.Fatalf("同负载冷却期应降级待批: %+v", res1b)
	}

	// 3. 另一负载 user-svc 滚动重启成功（全集群计数达到上限 2）
	a2 := mkAlert(map[string]string{"alertname": "Leak2", "namespace": "default"})
	r2, _, _ := reports.Start("fp-2", "2026-08-19T01:10:00Z", "Leak2", "critical", a2.Labels, nil)
	tok2, clean2 := inv.registerRemediationRun(r2.ID, a2, RemediationModeAuto)
	defer clean2()
	res2, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok2), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "user-svc", Reason: "内存泄漏",
	})
	if err != nil || res2["status"] != RemediationStatusExecuted {
		t.Fatalf("user-svc 滚动重启应自动执行，实际: %+v, err=%v", res2, err)
	}
	// 验证 Deployment 注入了标准 restartedAt 注解（不依赖容器名=Deployment 名）
	gotD2, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "user-svc", metav1.GetOptions{})
	if gotD2.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Fatalf("滚动重启应写入标准 restartedAt 注解: %+v", gotD2.Spec.Template.Annotations)
	}

	// 4. 第三个负载 bill-svc 应命中全集群每小时上限 2 次，自动降级待批
	a3 := mkAlert(map[string]string{"alertname": "Leak3", "namespace": "default"})
	r3, _, _ := reports.Start("fp-3", "2026-08-19T01:15:00Z", "Leak3", "critical", a3.Labels, nil)
	tok3, clean3 := inv.registerRemediationRun(r3.ID, a3, RemediationModeAuto)
	defer clean3()
	res3, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok3), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "bill-svc", Reason: "连接池打满",
	})
	if err != nil || res3["status"] != RemediationStatusPending || !strings.Contains(res3["degraded_reason"].(string), "每小时") {
		t.Fatalf("命中全集群小时上限应降级待批: %+v, err=%v", res3, err)
	}
}

func TestAgentRemediationManualDegradeScaleRollbackAndApproveReceipt(t *testing.T) {
	d, rsCur, p := makeReadyDeploy("default", "pay-svc", "reg/pay:v2-bad", 2, 2)
	isCtrl := true
	rsPrev := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "pay-svc-rs-prev",
			Namespace:   "default",
			UID:         types.UID("uid-rs-prev"),
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "pay-svc", UID: d.UID, Controller: &isCtrl,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "pay-svc", "pod-template-hash": "oldhash"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main-app", Image: "reg/pay:v1-good"}},
				},
			},
		},
	}

	inv, reports, providers, cs := newTestRemediationEnv(t, RemediationModeAuto, d, rsCur, rsPrev, p)

	var receiptChannels []string
	var receiptBody string
	inv.channels = func() map[string][]string {
		return map[string][]string{
			"wechat": {"https://wecom.example/hook?key=secret"},
			"feishu": {"https://feishu.example/hook/secret"},
		}
	}
	inv.sendFn = func(client, url string, msg interface{}) error {
		receiptChannels = append(receiptChannels, client)
		b, _ := json.Marshal(msg)
		receiptBody = string(b)
		return nil
	}

	// 1. 手动分诊即使在全局 mode=auto 下也必须降级为 approval
	if gotMode := effectiveRemediationMode(providers.Settings(), true); gotMode != RemediationModeApproval {
		t.Fatalf("手动分析必须降级为 approval，实际: %s", gotMode)
	}

	// 2. L2 扩容校验：缩容与超步长被拒，+2 合法在 auto 模式下仍强制生成 pending_approval
	alert := mkAlert(map[string]string{"alertname": "HighQPS", "namespace": "default"})
	rScale, _, _ := reports.Start("fp-scale", "2026-08-19T02:00:00Z", "HighQPS", "warning", alert.Labels, nil)
	tokS, cleanS := inv.registerRemediationRun(rScale.ID, alert, RemediationModeAuto)
	defer cleanS()
	ctxS := withRemediationRunToken(context.Background(), tokS)

	if _, err := inv.HandleRemediationToolCall(ctxS, remediationToolRequest{
		Tool: remediationToolScaleDeploy, Namespace: "default", TargetName: "pay-svc", TargetReplicas: 1, Reason: "缩容",
	}); err == nil {
		t.Fatal("受控扩容禁止缩容")
	}
	if _, err := inv.HandleRemediationToolCall(ctxS, remediationToolRequest{
		Tool: remediationToolScaleDeploy, Namespace: "default", TargetName: "pay-svc", TargetReplicas: 6, Reason: "一次+4",
	}); err == nil {
		t.Fatal("单次扩容超 +2 应被拒")
	}
	if _, err := inv.HandleRemediationToolCall(ctxS, remediationToolRequest{
		Tool: remediationToolScaleDeploy, Namespace: "default", TargetName: "pay-svc", TargetReplicas: 4, Reason: "QPS 翻倍",
	}); err != nil {
		t.Fatalf("合法 L2 扩容预案应生成待批卡: %v", err)
	}
	repS := reports.Get(rScale.ID)
	if len(repS.RemediationActions) != 1 || repS.RemediationActions[0].Status != RemediationStatusPending {
		t.Fatalf("L2 动作必须挂起待批: %+v", repS.RemediationActions)
	}

	// 人工批准扩容 → 更新副本数为 4 并推送回执
	repAfterScale, actAfterScale, err := inv.ApproveRemediationAction(context.Background(), rScale.ID, repS.RemediationActions[0].ID)
	if err != nil {
		t.Fatalf("人工批准扩容失败: %v", err)
	}
	if actAfterScale.Status != RemediationStatusExecuted || actAfterScale.TriggerSource != "human_approved" {
		t.Fatalf("批准后状态不符: %+v", actAfterScale)
	}
	gotD, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "pay-svc", metav1.GetOptions{})
	if *gotD.Spec.Replicas != 4 {
		t.Fatalf("Deployment 副本应已扩至 4，实际 %d", *gotD.Spec.Replicas)
	}
	unescapedBody := strings.ReplaceAll(receiptBody, `\u0026`, "&")
	if len(receiptChannels) != 2 || !strings.Contains(unescapedBody, "https://kubea.example.com/alerts?tab=reports&report="+repAfterScale.ID) {
		t.Fatalf("批准执行后应向渠道推送含深链的回执，channels=%v body=%s", receiptChannels, receiptBody)
	}

	// 3. L2 回滚预案提取前后镜像对比并批准回滚
	rRb, _, _ := reports.Start("fp-rb", "2026-08-19T02:30:00Z", "BadRelease", "critical", alert.Labels, nil)
	tokRb, cleanRb := inv.registerRemediationRun(rRb.ID, alert, RemediationModeAuto)
	defer cleanRb()
	_, err = inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokRb), remediationToolRequest{
		Tool: remediationToolRollbackDeploy, Namespace: "default", TargetName: "pay-svc", Reason: "新版本 Crash",
	})
	if err != nil {
		t.Fatalf("L2 回滚预案生成失败: %v", err)
	}
	repRb := reports.Get(rRb.ID)
	actRb := repRb.RemediationActions[0]
	if actRb.FromImage != "reg/pay:v2-bad" || actRb.ToImage != "reg/pay:v1-good" || actRb.TargetRevision != 1 {
		t.Fatalf("回滚镜像快照不符: %+v", actRb)
	}
	if _, _, err := inv.ApproveRemediationAction(context.Background(), rRb.ID, actRb.ID); err != nil {
		t.Fatalf("批准回滚失败: %v", err)
	}
	gotD2, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "pay-svc", metav1.GetOptions{})
	if gotD2.Spec.Template.Spec.Containers[0].Image != "reg/pay:v1-good" {
		t.Fatalf("回滚后镜像应恢复为 reg/pay:v1-good，实际 %s", gotD2.Spec.Template.Spec.Containers[0].Image)
	}
	if _, hasHash := gotD2.Spec.Template.Labels["pod-template-hash"]; hasHash {
		t.Fatal("回滚写入模板应剥离 pod-template-hash")
	}

	// 4. 拒绝待批动作
	rRej, _, _ := reports.Start("fp-rej", "2026-08-19T03:00:00Z", "HighQPS", "warning", alert.Labels, nil)
	_ = reports.AppendRemediationAction(rRej.ID, RemediationAction{
		ID: "act-rej", Tool: remediationToolRolloutRestart, RiskTier: "L1", Namespace: "default",
		TargetKind: "Deployment", TargetName: "pay-svc", OwnerWorkload: "Deployment/pay-svc",
		Status: RemediationStatusPending, CreatedAt: time.Now().UTC().Format(time.RFC3339),
		ExpiresAt: time.Now().Add(RemediationPendingTTL).UTC().Format(time.RFC3339),
	})
	_, rejAct, err := inv.RejectRemediationAction(rRej.ID, "act-rej", "人工观察中暂不重启")
	if err != nil || rejAct.Status != RemediationStatusRejected {
		t.Fatalf("拒绝待批动作失败: %+v, err=%v", rejAct, err)
	}
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h *headerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	for k, v := range h.headers {
		clone.Header.Set(k, v)
	}
	return h.base.RoundTrip(clone)
}

func TestAgentRemediationMCPHeaderGate(t *testing.T) {
	d, rs, p := makeReadyDeploy("default", "order-svc", "reg/order:v1", 1, 1)
	inv, reports, providers, _ := newTestRemediationEnv(t, RemediationModeAuto, d, rs, p)
	origInv := AgentInvest
	AgentInvest = inv
	t.Cleanup(func() { AgentInvest = origInv })

	initIsolatedAgentTestService(t, &config.AgentConfig{Enabled: true, MCPToken: "rem-mcp-tok"})
	Agent.Providers = providers
	srv := httptest.NewServer(Agent.MCPHandler())
	t.Cleanup(srv.Close)

	// 1. 不带 X-Kubea-Remediation-Run 请求头且无作用域调用 remediate_delete_pod 必须报错
	sessNoTok, err := connectAgentMCPWithHeaders(t, srv.URL, map[string]string{
		"Authorization": "Bearer rem-mcp-tok",
	})
	if err != nil {
		t.Fatalf("MCP 连接失败: %v", err)
	}
	defer sessNoTok.Close()
	outNoTok := callToolText(t, sessNoTok, remediationToolDeletePod, map[string]any{
		"namespace": "default",
		"pod":       p.Name,
		"reason":    "unauthorized",
	})
	if !strings.HasPrefix(outNoTok, "ERROR:") {
		t.Fatalf("未携带运行令牌通过 MCP 调用自愈工具必须报错，实际: %s", outNoTok)
	}

	// 2. 携带合法 X-Kubea-Remediation-Run 与签名系统作用域请求头调用必须成功穿透 StreamableHTTPHandler 并执行自愈
	alert := mkAlert(map[string]string{"alertname": "Crash", "namespace": "default"})
	r, _, _ := reports.Start("fp-mcp", "2026-08-19T04:00:00Z", "Crash", "critical", alert.Labels, nil)
	tok, cleanup := inv.registerRemediationRun(r.ID, alert, RemediationModeAuto)
	defer cleanup()

	remScope := BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "", true, false)
	remScopeTok, err := SignAgentMCPScopeToken("rem-mcp-tok", remScope)
	if err != nil {
		t.Fatalf("签发 investigate 测试作用域令牌失败: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	httpClient := &http.Client{
		Transport: &headerRoundTripper{
			base: http.DefaultTransport,
			headers: map[string]string{
				"Authorization":           "Bearer rem-mcp-tok",
				"X-Kubea-MCP-Scope":       remScopeTok,
				"X-Kubea-Remediation-Run": tok,
			},
		},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-test-rem", Version: "v0"}, nil)
	sessWithTok, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		t.Fatalf("MCP 连接失败: %v", err)
	}
	defer sessWithTok.Close()

	outWithTok := callToolText(t, sessWithTok, remediationToolDeletePod, map[string]any{
		"namespace": "default",
		"pod":       p.Name,
		"reason":    "mcp header verified",
	})
	if strings.HasPrefix(outWithTok, "ERROR:") || !strings.Contains(outWithTok, "executed") {
		t.Fatalf("携带合法运行令牌通过 MCP 调用 L1 自愈应成功执行，实际: %s", outWithTok)
	}
}

func TestAgentRemediationApproveConcurrentResolveAndReceipts(t *testing.T) {
	// Subcase A: 45s 复核窗口内并发 MarkResolved，仍应成功回写 executed 并发送 ✅ 回执
	d, rs, p := makeReadyDeploy("default", "order-svc", "reg/order:v1", 2, 1)
	d.Status.ReadyReplicas = 1
	d.Status.AvailableReplicas = 1

	dUnready, rsUnready, pUnready := makeReadyDeploy("default", "slow-svc", "reg/slow:v1", 2, 1)
	dUnready.Status.ReadyReplicas = 0
	dUnready.Status.AvailableReplicas = 0

	inv, reports, _, cs := newTestRemediationEnv(t, RemediationModeApproval, d, rs, p, dUnready, rsUnready, pUnready)
	inv.verifyTimeout = 180 * time.Millisecond
	inv.verifyPollInterval = 20 * time.Millisecond

	var receiptMu sync.Mutex
	var receipts []string
	inv.channels = func() map[string][]string {
		return map[string][]string{"wechat": {"https://wecom.example/hook?key=k"}}
	}
	inv.sendFn = func(client, url string, msg interface{}) error {
		b, _ := json.Marshal(msg)
		receiptMu.Lock()
		receipts = append(receipts, string(b))
		receiptMu.Unlock()
		return nil
	}

	startsAt := "2026-08-19T05:00:00Z"
	alert := mkAlert(map[string]string{"alertname": "PodCrash", "namespace": "default"})
	r, _, err := reports.Start("fp-conc", startsAt, "PodCrash", "critical", alert.Labels, nil)
	if err != nil {
		t.Fatal(err)
	}
	tok, clean := inv.registerRemediationRun(r.ID, alert, RemediationModeApproval)
	defer clean()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "并发恢复竞争回归",
	}); err != nil {
		t.Fatalf("生成待批动作失败: %v", err)
	}
	actID := reports.Get(r.ID).RemediationActions[0].ID

	type approveRes struct {
		rep *AlertReport
		act *RemediationAction
		err error
	}
	ch := make(chan approveRes, 1)
	go func() {
		rep, act, aerr := inv.ApproveRemediationAction(context.Background(), r.ID, actID)
		ch <- approveRes{rep: rep, act: act, err: aerr}
	}()

	// 等待进入 executing / 45s 复核阶段后并发触发告警恢复，随后将 Deployment 置回 Ready
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur := reports.Get(r.ID); cur != nil && len(cur.RemediationActions) > 0 && cur.RemediationActions[0].Status == RemediationStatusExecuting {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	reports.MarkResolved("fp-conc", startsAt, time.Now().UTC().Format(time.RFC3339))
	curD, err := cs.AppsV1().Deployments("default").Get(context.Background(), "order-svc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	curD.Status.ReadyReplicas = 2
	curD.Status.AvailableReplicas = 2
	if _, err := cs.AppsV1().Deployments("default").Update(context.Background(), curD, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	res := <-ch
	if res.err != nil {
		t.Fatalf("executing 占位期间即使并发告警恢复也不应失败丢失结果: %v", res.err)
	}
	if res.act.Status != RemediationStatusExecuted || res.act.Verification == nil || !res.act.Verification.Passed {
		t.Fatalf("并发恢复场景应写回 executed 且通过复核: %+v", res.act)
	}
	if persisted := reports.Get(r.ID); persisted == nil || persisted.RemediationActions[0].Status != RemediationStatusExecuted {
		t.Fatalf("持久化报告应保留 executed 状态，防止被误写为 expired: %+v", persisted)
	}
	receiptMu.Lock()
	firstReceipt := receipts[0]
	receiptMu.Unlock()
	if !strings.Contains(firstReceipt, "✅ 自愈执行回执") || !strings.Contains(firstReceipt, "人工在控制台批准执行") {
		t.Fatalf("通过复核回执应含 ✅ 标记与触发来源: %s", firstReceipt)
	}

	// Subcase B: 就绪复核未通过时，回执头部必须为 ⚠️ 而非 ✅
	inv.verifyTimeout = 40 * time.Millisecond
	r2, _, _ := reports.Start("fp-unready", "2026-08-19T05:10:00Z", "SlowStart", "warning", alert.Labels, nil)
	tok2, clean2 := inv.registerRemediationRun(r2.ID, alert, RemediationModeApproval)
	defer clean2()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok2), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "slow-svc", Reason: "验证失败回执图标",
	}); err != nil {
		t.Fatal(err)
	}
	act2ID := reports.Get(r2.ID).RemediationActions[0].ID
	_, act2, err := inv.ApproveRemediationAction(context.Background(), r2.ID, act2ID)
	if err != nil {
		t.Fatalf("复核超时场景下执行动作本身已提交，应返回 executed + passed=false，实际 err=%v", err)
	}
	if act2.Verification == nil || act2.Verification.Passed {
		t.Fatalf("持续未就绪应记录 passed=false: %+v", act2.Verification)
	}
	receiptMu.Lock()
	secondReceipt := receipts[len(receipts)-1]
	receiptMu.Unlock()
	if !strings.Contains(secondReceipt, "⚠️ 自愈执行回执") || strings.Contains(secondReceipt, "✅ 自愈执行回执") {
		t.Fatalf("复核未通过时回执必须使用 ⚠️ 标题而非 ✅: %s", secondReceipt)
	}
}

func TestAgentRemediationApproveModeOffAndAllowlistRevalidation(t *testing.T) {
	d, rs, p := makeReadyDeploy("default", "order-svc", "reg/order:v1", 1, 1)
	inv, reports, providers, cs := newTestRemediationEnv(t, RemediationModeApproval, d, rs, p)

	alert := mkAlert(map[string]string{"alertname": "Crash", "namespace": "default"})
	r, _, _ := reports.Start("fp-off", "2026-08-19T06:00:00Z", "Crash", "critical", alert.Labels, nil)
	tok, clean := inv.registerRemediationRun(r.ID, alert, RemediationModeApproval)
	defer clean()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "待批关闭测试",
	}); err != nil {
		t.Fatal(err)
	}
	actID := reports.Get(r.ID).RemediationActions[0].ID

	// 1. 管理员把模式改为 off 时，Approve 必须直接拒绝
	cur := providers.Settings()
	cur.Remediation.Mode = RemediationModeOff
	if err := providers.UpdateSettings(cur); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inv.ApproveRemediationAction(context.Background(), r.ID, actID); err == nil || !strings.Contains(err.Error(), "已关闭") {
		t.Fatalf("mode=off 时必须禁止批准执行，实际: %v", err)
	}

	// 2. 改回 approval 但将 AllowedNamespaces 清为仅含其他命名空间时，Approve 必须按白名单拦截
	cur.Remediation.Mode = RemediationModeApproval
	cur.Remediation.AllowedNamespaces = []string{"other-ns"}
	if err := providers.UpdateSettings(cur); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inv.ApproveRemediationAction(context.Background(), r.ID, actID); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("目标命名空间移出白名单后必须禁止批准执行，实际: %v", err)
	}

	gotD, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "order-svc", metav1.GetOptions{})
	if gotD.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] != "" {
		t.Fatal("被策略拒绝后不应变更 Deployment")
	}
}

func TestAgentRemediationPersistentAutoExecLogSurvivesStartAndDelete(t *testing.T) {
	d1, rs1, p1 := makeReadyDeploy("default", "order-svc", "reg/order:v1", 1, 1)
	d2, rs2, p2 := makeReadyDeploy("default", "user-svc", "reg/user:v1", 1, 1)
	d3, rs3, p3 := makeReadyDeploy("default", "bill-svc", "reg/bill:v1", 1, 1)

	reportFile := filepath.Join(t.TempDir(), "reports.json")
	store1, err := NewAgentAlertReportStore(reportFile)
	if err != nil {
		t.Fatal(err)
	}
	inv, _, _, _ := newTestRemediationEnv(t, RemediationModeAuto, d1, rs1, p1, d2, rs2, p2, d3, rs3, p3)
	inv.reports = store1

	// 1. 首次自动删除 order-svc Pod（计入 order-svc 冷却 + 全集群第 1/2 次）
	startsAt1 := "2026-08-19T07:00:00Z"
	a1 := mkAlert(map[string]string{"alertname": "Crash1", "namespace": "default"})
	r1, _, _ := store1.Start("fp-p1", startsAt1, "Crash1", "critical", a1.Labels, nil)
	tok1, clean1 := inv.registerRemediationRun(r1.ID, a1, RemediationModeAuto)
	defer clean1()
	res1, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok1), remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "default", TargetName: p1.Name, Reason: "p1",
	})
	if err != nil || res1["status"] != RemediationStatusExecuted {
		t.Fatalf("首次 L1 自动自愈应成功: %+v err=%v", res1, err)
	}

	// 2. 使用同一键重新 Start（清空原报告 RemediationActions）、Complete 并 Delete 该报告
	_, _, _ = store1.Start("fp-p1", startsAt1, "Crash1", "critical", a1.Labels, nil)
	_ = store1.Complete(r1.ID, "s-1", "deepseek", "deepseek-v4", "high", "done", 1, 1, 0)
	if err := store1.Delete(r1.ID); err != nil {
		t.Fatalf("删除报告失败: %v", err)
	}

	// 3. 从磁盘重新加载 store，并断言同负载冷却依然拦截 order-svc 滚动重启
	store2, err := NewAgentAlertReportStore(reportFile)
	if err != nil {
		t.Fatal(err)
	}
	inv.reports = store2
	a1b := mkAlert(map[string]string{"alertname": "Crash1b", "namespace": "default"})
	r1b, _, _ := store2.Start("fp-p1b", "2026-08-19T07:05:00Z", "Crash1b", "critical", a1b.Labels, nil)
	tok1b, clean1b := inv.registerRemediationRun(r1b.ID, a1b, RemediationModeAuto)
	defer clean1b()
	res1b, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok1b), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "冷却不可绕过",
	})
	if err != nil || res1b["status"] != RemediationStatusPending || !strings.Contains(res1b["degraded_reason"].(string), "冷却") {
		t.Fatalf("报告重置/删除后重开 store 仍须命中单负载冷却，实际: %+v err=%v", res1b, err)
	}

	// 4. 第二负载 user-svc 自动重启达到全集群 2 次上限后也删除其报告，第三负载 bill-svc 仍须命中全集群每小时上限
	a2 := mkAlert(map[string]string{"alertname": "Crash2", "namespace": "default"})
	r2, _, _ := store2.Start("fp-p2", "2026-08-19T07:10:00Z", "Crash2", "critical", a2.Labels, nil)
	tok2, clean2 := inv.registerRemediationRun(r2.ID, a2, RemediationModeAuto)
	defer clean2()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok2), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "user-svc", Reason: "p2",
	}); err != nil {
		t.Fatal(err)
	}
	_ = store2.Complete(r2.ID, "s-2", "deepseek", "deepseek-v4", "high", "done", 1, 1, 0)
	_ = store2.Delete(r2.ID)

	a3 := mkAlert(map[string]string{"alertname": "Crash3", "namespace": "default"})
	r3, _, _ := store2.Start("fp-p3", "2026-08-19T07:15:00Z", "Crash3", "critical", a3.Labels, nil)
	tok3, clean3 := inv.registerRemediationRun(r3.ID, a3, RemediationModeAuto)
	defer clean3()
	res3, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok3), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "bill-svc", Reason: "每小时上限不可绕过",
	})
	if err != nil || res3["status"] != RemediationStatusPending || !strings.Contains(res3["degraded_reason"].(string), "每小时") {
		t.Fatalf("删除前面报告后全集群小时熔断仍须生效，实际: %+v err=%v", res3, err)
	}

	// 5. 历史报告无 auto_execution_log 字段时，重启回填应自动导入 25h 内记录
	legacyPath := filepath.Join(t.TempDir(), "legacy.json")
	legacyData := agentAlertReportFile{
		Reports: []*AlertReport{{
			ID: "rep-legacy",
			RemediationActions: []RemediationAction{{
				ID:            "rem-leg",
				Namespace:     "default",
				OwnerWorkload: "Deployment/legacy-svc",
				Status:        RemediationStatusExecuted,
				TriggerSource: RemediationTriggerAuto,
				CreatedAt:     time.Now().Add(-15 * time.Minute).UTC().Format(time.RFC3339),
				DecidedAt:     time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
			}},
		}},
	}
	raw, _ := json.Marshal(legacyData)
	if err := os.WriteFile(legacyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	backfilled, err := NewAgentAlertReportStore(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := backfilled.CountAutoExecutionsSince(time.Now().Add(-time.Hour), "default/Deployment/legacy-svc"); n != 1 {
		t.Fatalf("旧格式 reports.json 加载时应回填 auto_execution_log，实际计数=%d", n)
	}
}

func TestAgentRemediationMissingNamespaceConcurrencyAndFallbackChain(t *testing.T) {
	d1, rs1, p1 := makeReadyDeploy("default", "order-svc", "reg/order:v1", 1, 1)
	d2, rs2, p2 := makeReadyDeploy("default", "user-svc", "reg/user:v1", 1, 1)
	d3, rs3, p3 := makeReadyDeploy("default", "bill-svc", "reg/bill:v1", 1, 1)

	inv, reports, providers, cs := newTestRemediationEnv(t, RemediationModeAuto, d1, rs1, p1, d2, rs2, p2, d3, rs3, p3)

	// 1. 缺少 namespace 标签的告警即使处于 auto 模式也强制降级 pending_approval
	noNSAlert := mkAlert(map[string]string{"alertname": "HostHighCPU", "instance": "10.0.0.1", "severity": "critical"})
	rNoNS, _, _ := reports.Start("fp-nons", "2026-08-19T08:00:00Z", "HostHighCPU", "critical", noNSAlert.Labels, nil)
	tokNoNS, cleanNoNS := inv.registerRemediationRun(rNoNS.ID, noNSAlert, RemediationModeAuto)
	defer cleanNoNS()
	resNoNS, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokNoNS), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "跨实体缺 namespace 标签测试",
	})
	if err != nil {
		t.Fatalf("缺 namespace 降级不应返回 error: %v", err)
	}
	if resNoNS["status"] != RemediationStatusPending || !strings.Contains(resNoNS["degraded_reason"].(string), "namespace") {
		t.Fatalf("缺少 namespace 标签必须降级 pending_approval 并说明原因: %+v", resNoNS)
	}
	gotOrder, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "order-svc", metav1.GetOptions{})
	if gotOrder.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] != "" {
		t.Fatal("降级待批不应修改 Deployment")
	}

	// 2. 并发：同一 runTok 并发 5 个 goroutine，仅允许 1 个成功
	alert := mkAlert(map[string]string{"alertname": "PodCrash", "namespace": "default", "severity": "critical"})
	rConc, _, _ := reports.Start("fp-race", "2026-08-19T08:05:00Z", "PodCrash", "critical", alert.Labels, nil)
	tokRace, cleanRace := inv.registerRemediationRun(rConc.ID, alert, RemediationModeAuto)
	defer cleanRace()

	var wg sync.WaitGroup
	results := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, cerr := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokRace), remediationToolRequest{
				Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "user-svc", Reason: fmt.Sprintf("race-%d", idx),
			})
			results <- cerr
		}(i)
	}
	wg.Wait()
	close(results)
	successes, failures := 0, 0
	for cerr := range results {
		if cerr == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 4 {
		t.Fatalf("并发 5 协程仅应有 1 次成功、4 次拒绝，实际 ok=%d err=%d", successes, failures)
	}
	if len(reports.Get(rConc.ID).RemediationActions) != 1 {
		t.Fatalf("报告动作数应为 1，实际 %d", len(reports.Get(rConc.ID).RemediationActions))
	}

	// 3. 降级链跨模型重试仅共享 1 枚令牌，且全链失败后补发自动自愈回执
	pFallback := createTestProvider(t, providers, AgentTemplateDeepseek, "sk-fallback-key")
	curSet := providers.Settings()
	curSet.Remediation.CooldownMinutes = 5
	curSet.Remediation.MaxActionsPerHour = 10
	curSet.InvestigateFallbacks = []AgentModelRef{{ProviderID: pFallback.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh}}
	if err := providers.UpdateSettings(curSet); err != nil {
		t.Fatal(err)
	}

	var receiptMsgs []string
	inv.channels = func() map[string][]string {
		return map[string][]string{"wechat": {"https://wecom.example/hook?key=k"}}
	}
	inv.sendFn = func(client, url string, msg interface{}) error {
		b, _ := json.Marshal(msg)
		receiptMsgs = append(receiptMsgs, string(b))
		return nil
	}

	rChain, _, _ := reports.Start("fp-chain", "2026-08-19T08:10:00Z", "ChainCrash", "critical", alert.Labels, nil)
	attempt := 0
	var secondAttemptErr error
	inv.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		attempt++
		toolCtx := withRemediationRunToken(ctx, req.RemediationRunToken)
		if attempt == 1 {
			_, herr := inv.HandleRemediationToolCall(toolCtx, remediationToolRequest{
				Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "bill-svc", Reason: "主模型触发自愈",
			})
			if herr != nil {
				return fmt.Errorf("首轮不应失败: %v", herr)
			}
			return errString("primary llm timeout")
		}
		_, secondAttemptErr = inv.HandleRemediationToolCall(toolCtx, remediationToolRequest{
			Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "order-svc", Reason: "降级模型不得重复触发",
		})
		return errString("fallback llm error")
	}

	inv.run(investigateJob{reportID: rChain.ID, alert: alert, manual: false})

	if attempt != 2 {
		t.Fatalf("应尝试主模型与降级模型共 2 次，实际 %d", attempt)
	}
	if secondAttemptErr == nil || !strings.Contains(secondAttemptErr.Error(), "最多") {
		t.Fatalf("降级模型沿用同一令牌与报告后必须被单次上限拒绝，实际: %v", secondAttemptErr)
	}
	finalRep := reports.Get(rChain.ID)
	if finalRep.Status != AlertReportFailed || len(finalRep.RemediationActions) != 1 || finalRep.RemediationActions[0].Status != RemediationStatusExecuted {
		t.Fatalf("降级链耗尽后报告应为 failed 且仅保留 1 条已执行自愈动作: %+v", finalRep)
	}
	if len(receiptMsgs) == 0 || !strings.Contains(receiptMsgs[0], "自愈执行回执") || !strings.Contains(receiptMsgs[0], "后台自动自愈") {
		t.Fatalf("整条模型链失败但已有已执行自动自愈时，必须补发回执，实际: %+v", receiptMsgs)
	}
}

func TestAgentRemediationK8sHardeningPausedMultiImageDaemonSetInitContainer(t *testing.T) {
	isCtrl := true
	dPaused, rsPaused, pPaused := makeReadyDeploy("default", "paused-svc", "reg/paused:v1", 1, 1)
	dPaused.Spec.Paused = true

	// 多容器 + InitContainer 回滚目标
	dMulti, rsMultiCur, pMulti := makeReadyDeploy("default", "multi-svc", "reg/app:v2", 1, 2)
	dMulti.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "migrate", Image: "reg/init:v2"}}
	rsMultiPrev := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "multi-svc-rs-1",
			Namespace:   "default",
			UID:         types.UID("uid-rs-multi-1"),
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "multi-svc", UID: dMulti.UID, Controller: &isCtrl,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "multi-svc"}},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "migrate", Image: "reg/init:v1"}},
					Containers:     []corev1.Container{{Name: "main-app", Image: "reg/app:v1"}},
				},
			},
		},
	}

	// DaemonSet + Pod
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "log-agent", Namespace: "default", UID: "uid-ds-1"},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "log-agent"}},
		},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, NumberReady: 2},
	}
	dsPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "log-agent-node1",
			Namespace: "default",
			UID:       "uid-ds-pod-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "DaemonSet", Name: "log-agent", UID: ds.UID, Controller: &isCtrl,
			}},
		},
	}

	inv, reports, _, cs := newTestRemediationEnv(t, RemediationModeAuto,
		dPaused, rsPaused, pPaused,
		dMulti, rsMultiCur, rsMultiPrev, pMulti,
		ds, dsPod,
	)
	alert := mkAlert(map[string]string{"alertname": "K8sTest", "namespace": "default"})

	// 1. Paused Deployment 拦截
	rP, _, _ := reports.Start("fp-paused", "2026-08-19T09:00:00Z", "Paused", "warning", alert.Labels, nil)
	tokP, cleanP := inv.registerRemediationRun(rP.ID, alert, RemediationModeAuto)
	defer cleanP()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokP), remediationToolRequest{
		Tool: remediationToolRolloutRestart, Namespace: "default", TargetName: "paused-svc", Reason: "paused test",
	}); err == nil || !strings.Contains(err.Error(), "暂停") {
		t.Fatalf("paused Deployment 应被拒绝，实际: %v", err)
	}

	// 2. 多容器/InitContainer 镜像 diff 与 TargetRevision 锁定（批准前新增 rev #3 不应影响回滚到 #1）
	rM, _, _ := reports.Start("fp-multi", "2026-08-19T09:05:00Z", "BadMulti", "critical", alert.Labels, nil)
	tokM, cleanM := inv.registerRemediationRun(rM.ID, alert, RemediationModeAuto)
	defer cleanM()
	if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokM), remediationToolRequest{
		Tool: remediationToolRollbackDeploy, Namespace: "default", TargetName: "multi-svc", Reason: "init+app回滚",
	}); err != nil {
		t.Fatalf("生成多容器回滚预案失败: %v", err)
	}
	actM := reports.Get(rM.ID).RemediationActions[0]
	if !strings.Contains(actM.FromImage, "init:migrate=reg/init:v2") || !strings.Contains(actM.ToImage, "init:migrate=reg/init:v1") || !strings.Contains(actM.ToImage, "main-app=reg/app:v1") {
		t.Fatalf("应记录 InitContainer 与主容器镜像差异，实际 from=%q to=%q", actM.FromImage, actM.ToImage)
	}
	if actM.TargetRevision != 1 {
		t.Fatalf("目标版本应为 1，实际 %d", actM.TargetRevision)
	}
	// 插入干扰 ReplicaSet rev #3
	rsRev3 := rsMultiPrev.DeepCopy()
	rsRev3.Name = "multi-svc-rs-3"
	rsRev3.UID = "uid-rs-multi-3"
	rsRev3.Annotations["deployment.kubernetes.io/revision"] = "3"
	rsRev3.Spec.Template.Spec.Containers[0].Image = "reg/app:v3"
	if _, err := cs.AppsV1().ReplicaSets("default").Create(context.Background(), rsRev3, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inv.ApproveRemediationAction(context.Background(), rM.ID, actM.ID); err != nil {
		t.Fatalf("锁定 revision 回滚批准失败: %v", err)
	}
	gotMulti, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "multi-svc", metav1.GetOptions{})
	if gotMulti.Spec.Template.Spec.Containers[0].Image != "reg/app:v1" || gotMulti.Spec.Template.Spec.InitContainers[0].Image != "reg/init:v1" {
		t.Fatalf("应精确回滚至 revision #1（v1），实际 app=%s init=%s",
			gotMulti.Spec.Template.Spec.Containers[0].Image, gotMulti.Spec.Template.Spec.InitContainers[0].Image)
	}

	// 3. DaemonSet Pod 重建
	rDS, _, _ := reports.Start("fp-ds", "2026-08-19T09:10:00Z", "DSPod", "critical", alert.Labels, nil)
	tokDS, cleanDS := inv.registerRemediationRun(rDS.ID, alert, RemediationModeAuto)
	defer cleanDS()
	resDS, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokDS), remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "default", TargetName: "log-agent-node1", Reason: "DaemonSet 单 Pod 卡死",
	})
	if err != nil || resDS["status"] != RemediationStatusExecuted {
		t.Fatalf("DaemonSet Pod 自动重建应成功: %+v err=%v", resDS, err)
	}
	actDS := reports.Get(rDS.ID).RemediationActions[0]
	if actDS.OwnerWorkload != "DaemonSet/log-agent" || actDS.Verification == nil || !actDS.Verification.Passed {
		t.Fatalf("DaemonSet 复核与归属异常: %+v", actDS)
	}

	// 4. InitContainerStatuses Waiting 异常检查
	dInit, _, pInit := makeReadyDeploy("default", "init-err-svc", "reg/app:v1", 1, 1)
	pInit.Status.InitContainerStatuses = []corev1.ContainerStatus{{
		Name: "init-db",
		State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"},
		},
	}}
	_, _, _, csInit := newTestRemediationEnv(t, RemediationModeAuto, dInit, pInit)
	ok, detail := checkWorkloadReadyOnce(context.Background(), csInit, RemediationAction{
		Namespace:     "default",
		OwnerWorkload: "Deployment/init-err-svc",
	}, "")
	if ok || !strings.Contains(detail, "init-db") || !strings.Contains(detail, "ImagePullBackOff") {
		t.Fatalf("InitContainer 处于 ImagePullBackOff 时复核必须判失败，实际 ok=%v detail=%q", ok, detail)
	}
}

func TestAgentRemediationExecutingLifecycleProtectionAndStartupRecovery(t *testing.T) {
	reports := newTestReportStore(t)
	startsAt := "2026-08-19T10:00:00Z"
	alert := mkAlert(map[string]string{"alertname": "CrashExec", "namespace": "default"})
	r, _, err := reports.Start("fp-exec", startsAt, "CrashExec", "critical", alert.Labels, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reports.Complete(r.ID, "s-exec", "deepseek", "deepseek-v4", "high", "done", 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := reports.AppendRemediationAction(r.ID, RemediationAction{
		ID:            "rem-exec-1",
		Tool:          remediationToolRolloutRestart,
		RiskTier:      remediationRiskL1,
		Namespace:     "default",
		TargetKind:    "Deployment",
		TargetName:    "order-svc",
		OwnerWorkload: "Deployment/order-svc",
		Status:        RemediationStatusExecuting,
		TriggerSource: RemediationTriggerHumanApproved,
		CreatedAt:     time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. executing 期间：Start 重分析应去重返回 shouldRun=false，Delete / DeleteByStatus / SweepOlderThan 均应跳过保护
	_, shouldRun, err := reports.Start("fp-exec", startsAt, "CrashExec", "critical", alert.Labels, nil)
	if err != nil || shouldRun {
		t.Fatalf("含 executing 动作的报告 Start 重分析应返回 shouldRun=false，实际 shouldRun=%v err=%v", shouldRun, err)
	}
	if err := reports.Delete(r.ID); err == nil || !strings.Contains(err.Error(), "执行中") {
		t.Fatalf("含 executing 动作的报告 Delete 必须被拒，实际: %v", err)
	}
	if removed := reports.DeleteByStatus(""); removed != 0 {
		t.Fatalf("含 executing 动作的报告 DeleteByStatus 不得删除，实际 deleted=%d", removed)
	}
	if swept := reports.SweepOlderThan(time.Now().Add(time.Hour)); swept != 0 {
		t.Fatalf("含 executing 动作的报告 SweepOlderThan 不得清理，实际 swept=%d", swept)
	}

	// 2. RecoverInterruptedRemediations 将僵尸 executing 收敛为 failed，此后报告可正常删除/重分析
	if n := reports.RecoverInterruptedRemediations(); n != 1 {
		t.Fatalf("期望恢复 1 条中断 executing 动作，实际 %d", n)
	}
	after := reports.Get(r.ID)
	if after.RemediationActions[0].Status != RemediationStatusFailed || !strings.Contains(after.RemediationActions[0].Error, "服务重启") {
		t.Fatalf("恢复后动作应变为 failed 并标明服务重启中断: %+v", after.RemediationActions[0])
	}
	if err := reports.Delete(r.ID); err != nil {
		t.Fatalf("收敛为 failed 后应允许正常删除，实际: %v", err)
	}
}

type failTxAgentRepo struct {
	*testMemAgentRepo
}

func (f *failTxAgentRepo) UpdateReportTx(_ context.Context, _ string, _ func(*store.AgentAlertReportRecord) error) (*store.AgentAlertReportRecord, error) {
	return nil, fmt.Errorf("injected tx failure")
}

func TestReclaimOrphanRemediationsHACountsOncePerCommittedTx(t *testing.T) {
	repo := newTestMemAgentRepo()
	staleStart := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	rep := &AlertReport{
		ID:          "rep-orphan-count",
		Fingerprint: "fp-orphan",
		StartsAt:    staleStart,
		AlertName:   "StaleExec",
		Status:      "done",
		RemediationActions: []RemediationAction{
			{ID: "act-1", Tool: remediationToolRolloutRestart, Namespace: "prod", TargetName: "app", Status: RemediationStatusExecuting, CreatedAt: staleStart},
			{ID: "act-2", Tool: remediationToolDeletePod, Namespace: "prod", TargetName: "pod-1", Status: RemediationStatusExecuting, CreatedAt: staleStart},
			{ID: "act-3", Tool: remediationToolDeletePod, Namespace: "prod", TargetName: "pod-2", Status: RemediationStatusExecuted, CreatedAt: staleStart},
		},
	}
	if err := repo.UpsertReport(context.Background(), reportToRecord(rep)); err != nil {
		t.Fatal(err)
	}

	rt := &HARuntime{Agent: repo, HAEnabled: true}
	storeInst := &AgentAlertReportStore{}

	// 1. Committed TX returns exact action count (2, never double-counted as 4)
	n := storeInst.reclaimOrphanRemediationsHA(rt, time.Now().Add(-10*time.Minute))
	if n != 2 {
		t.Fatalf("reclaimOrphanRemediationsHA returned %d, want 2 (no double-count)", n)
	}
	updated, err := repo.GetReport(context.Background(), rep.ID)
	if err != nil {
		t.Fatal(err)
	}
	parsed := reportFromRecord(updated)
	if parsed.RemediationActions[0].Status != RemediationStatusFailed ||
		parsed.RemediationActions[1].Status != RemediationStatusFailed ||
		parsed.RemediationActions[2].Status != RemediationStatusExecuted {
		t.Fatalf("unexpected reclaimed action statuses: %+v", parsed.RemediationActions)
	}

	// 2. Failed UpdateReportTx must count 0
	repFail := &AlertReport{
		ID:          "rep-orphan-failtx",
		Fingerprint: "fp-orphan-fail",
		StartsAt:    staleStart,
		AlertName:   "StaleExecFail",
		Status:      "done",
		RemediationActions: []RemediationAction{
			{ID: "act-f1", Tool: remediationToolRolloutRestart, Namespace: "prod", TargetName: "app", Status: RemediationStatusExecuting, CreatedAt: staleStart},
		},
	}
	_ = repo.UpsertReport(context.Background(), reportToRecord(repFail))
	failRT := &HARuntime{Agent: &failTxAgentRepo{testMemAgentRepo: repo}, HAEnabled: true}
	if got := storeInst.reclaimOrphanRemediationsHA(failRT, time.Now().Add(-10*time.Minute)); got != 0 {
		t.Fatalf("failed UpdateReportTx must contribute 0 reclaimed count, got %d", got)
	}
}

func TestAgentRemediationRollbackVerifiesLiveReplicaSet(t *testing.T) {
	isCtrl := true
	newRollbackRS := func(d *appsv1.Deployment, uid types.UID, ownerUID types.UID) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:        d.Name + "-rs-prev",
				Namespace:   d.Namespace,
				UID:         uid,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "Deployment", Name: d.Name, UID: ownerUID, Controller: &isCtrl,
				}},
			},
			Spec: appsv1.ReplicaSetSpec{
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": d.Name}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main-app", Image: "reg/pay:v1-good"}}},
				},
			},
		}
	}

	t.Run("pruned ReplicaSet fails cleanly", func(t *testing.T) {
		d, rsCur, p := makeReadyDeploy("default", "pay-svc", "reg/pay:v2-bad", 2, 2)
		rsPrev := newRollbackRS(d, "uid-rs-prev", d.UID)
		inv, reports, _, cs := newTestRemediationEnv(t, RemediationModeAuto, d, rsCur, rsPrev, p)

		alert := mkAlert(map[string]string{"alertname": "BadRelease", "namespace": "default"})
		r, _, _ := reports.Start("fp-rb-pruned", "2026-08-19T06:00:00Z", "BadRelease", "critical", alert.Labels, nil)
		tok, clean := inv.registerRemediationRun(r.ID, alert, RemediationModeAuto)
		defer clean()

		if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok), remediationToolRequest{
			Tool: remediationToolRollbackDeploy, Namespace: "default", TargetName: "pay-svc", Reason: "rollback test",
		}); err != nil {
			t.Fatalf("prepare rollback failed: %v", err)
		}
		actID := reports.Get(r.ID).RemediationActions[0].ID

		// Simulate RS pruned before approval
		if err := cs.AppsV1().ReplicaSets("default").Delete(context.Background(), rsPrev.Name, metav1.DeleteOptions{}); err != nil {
			t.Fatalf("delete rsPrev failed: %v", err)
		}
		if _, _, err := inv.ApproveRemediationAction(context.Background(), r.ID, actID); err == nil {
			t.Fatal("expected ApproveRemediationAction to fail when target ReplicaSet was pruned")
		}
		gotD, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "pay-svc", metav1.GetOptions{})
		if gotD.Spec.Template.Spec.Containers[0].Image != "reg/pay:v2-bad" {
			t.Fatalf("Deployment image must stay unchanged when RS pruned, got %s", gotD.Spec.Template.Spec.Containers[0].Image)
		}
	})

	t.Run("unowned or replaced ReplicaSet fails cleanly", func(t *testing.T) {
		d, rsCur, p := makeReadyDeploy("default", "pay-svc", "reg/pay:v2-bad", 2, 2)
		rsPrev := newRollbackRS(d, "uid-rs-prev", d.UID)
		inv, reports, providers, cs := newTestRemediationEnv(t, RemediationModeAuto, d, rsCur, rsPrev, p)

		alert := mkAlert(map[string]string{"alertname": "BadRelease", "namespace": "default"})
		r, _, _ := reports.Start("fp-rb-unowned", "2026-08-19T06:05:00Z", "BadRelease", "critical", alert.Labels, nil)
		tok, clean := inv.registerRemediationRun(r.ID, alert, RemediationModeAuto)
		defer clean()

		if _, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tok), remediationToolRequest{
			Tool: remediationToolRollbackDeploy, Namespace: "default", TargetName: "pay-svc", Reason: "rollback test",
		}); err != nil {
			t.Fatalf("prepare rollback failed: %v", err)
		}
		act := reports.Get(r.ID).RemediationActions[0]

		// Prepare target snapshot while RS is still owned, then simulate mid-flight ownership change before executePreparedAction
		prep, err := inv.prepareAndValidateTargetForApproval(context.Background(), cs, remediationToolRequest{
			Tool: remediationToolRollbackDeploy, Namespace: act.Namespace, TargetName: act.TargetName, Reason: act.Reason,
		}, providers.Settings().Remediation, alert, &act)
		if err != nil {
			t.Fatalf("prepareAndValidateTargetForApproval failed: %v", err)
		}

		rsPrevCopy := rsPrev.DeepCopy()
		rsPrevCopy.OwnerReferences[0].UID = "uid-other-deploy"
		if _, err := cs.AppsV1().ReplicaSets("default").Update(context.Background(), rsPrevCopy, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("update rsPrev failed: %v", err)
		}
		if err := inv.executePreparedAction(context.Background(), cs, prep); err == nil || !strings.Contains(err.Error(), "不再归属") {
			t.Fatalf("expected ownership verification error in executePreparedAction, got: %v", err)
		}

		// Also verify deleted RS in executePreparedAction fails cleanly
		if err := cs.AppsV1().ReplicaSets("default").Delete(context.Background(), rsPrev.Name, metav1.DeleteOptions{}); err != nil {
			t.Fatalf("delete rsPrev failed: %v", err)
		}
		if err := inv.executePreparedAction(context.Background(), cs, prep); err == nil || !strings.Contains(err.Error(), "获取历史版本 ReplicaSet") {
			t.Fatalf("expected get ReplicaSet error in executePreparedAction, got: %v", err)
		}

		// ApproveRemediationAction after RS is unowned/pruned also fails cleanly without modifying Deployment
		if _, _, err := inv.ApproveRemediationAction(context.Background(), r.ID, act.ID); err == nil {
			t.Fatal("expected ApproveRemediationAction to fail when target RS is unowned/pruned")
		}
		gotD, _ := cs.AppsV1().Deployments("default").Get(context.Background(), "pay-svc", metav1.GetOptions{})
		if gotD.Spec.Template.Spec.Containers[0].Image != "reg/pay:v2-bad" {
			t.Fatalf("Deployment image must stay unchanged when RS ownership mismatches, got %s", gotD.Spec.Template.Spec.Containers[0].Image)
		}
	})
}

func TestIsSystemProtectedNamespaceAndSelfWorkload(t *testing.T) {
	if !IsSystemProtectedNamespace("kubea-system") {
		t.Fatal("kubea-system 应在系统保护禁区中")
	}
	t.Setenv("POD_NAMESPACE", "kubea-prod")
	if !IsSystemProtectedNamespace("kubea-prod") {
		t.Fatal("自定义独立 POD_NAMESPACE=kubea-prod 应受动态禁区保护")
	}
	if IsSystemProtectedNamespace("default") {
		t.Fatal("POD_NAMESPACE=kubea-prod 时业务命名空间 default 不应被误拦截")
	}
	t.Setenv("POD_NAMESPACE", "default")
	if IsSystemProtectedNamespace("default") {
		t.Fatal("旧同命名空间模式 POD_NAMESPACE=default 不应阻断业务命名空间自愈")
	}
	if !isKubeaSelfWorkload("custom-release-pg", map[string]string{"app.kubernetes.io/part-of": "kubea"}) {
		t.Fatal("携带 app.kubernetes.io/part-of=kubea 的负载应被识别为 KubeZhiwei 自身组件")
	}
	if !isKubeaSelfWorkload("kubea-server", map[string]string{"app": "kubea-server"}) {
		t.Fatal("legacy kubea-server 应被识别为 KubeZhiwei 自身组件")
	}
}
