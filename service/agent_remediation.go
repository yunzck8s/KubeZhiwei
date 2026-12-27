package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/alertmanager/template"
	"github.com/wonderivan/logger"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// ===== 告警受控自愈（Guarded Auto-Remediation）核心引擎 =====
// 四层硬护栏：
//   1. 能力沙箱：仅开放 4 个窄接口 MCP 工具（L1 单Pod重建/滚动重启，L2 受限扩容/回滚），且须携带分诊一次性令牌；
//   2. 范围硬边界：显式业务命名空间白名单 + 硬拦截系统禁区、app=kubea、StatefulSet、PVC 负载、OOM 隔离 Pod 与跨命名空间目标；
//   3. 双重熔断器：单分诊最多 1 个动作；后台自动执行受单工作负载冷却窗（默认 60m）+ 全集群每小时上限（默认 5 次）保护，超限自动降级待批；
//   4. 复核与防误触：45s Ready 轮询复核；手动分析强制降级待批；待批卡 2h 或告警恢复即失效；人工批准后推送群回执。

const (
	remediationToolDeletePod      = "remediate_delete_pod"
	remediationToolRolloutRestart = "remediate_rollout_restart"
	remediationToolScaleDeploy    = "remediate_scale_deployment"
	remediationToolRollbackDeploy = "remediate_rollback_deployment"

	remediationRiskL1 = "L1"
	remediationRiskL2 = "L2"

	defaultRemediationVerifyTimeout      = 45 * time.Second
	defaultRemediationVerifyPollInterval = 3 * time.Second
	defaultRemediationK8sTimeout         = 15 * time.Second
	defaultRemediationApproveTimeout     = 65 * time.Second

	maxScaleStepPerAction = int32(2)
	maxScaleHardCap       = int32(20)
	maxRejectedPerRun     = 3
)

func withK8sCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, defaultRemediationK8sTimeout)
}

type remediationRunTokenCtxKey struct{}

// withRemediationRunToken 将当次分诊的一次性自愈令牌写入请求 context
func withRemediationRunToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, remediationRunTokenCtxKey{}, token)
}

// remediationRunTokenFromContext 从请求 context 提取一次性自愈令牌
func remediationRunTokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(remediationRunTokenCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// effectiveRemediationMode 计算本次分诊实际生效的自愈模式。
// 手动触发一律降级为 approval（仅拟定待批动作卡，不在后台静默执行）。
func effectiveRemediationMode(settings AgentSceneSettings, manual bool) string {
	mode := strings.TrimSpace(settings.Remediation.Mode)
	if mode == "" || mode == RemediationModeOff {
		return RemediationModeOff
	}
	if manual {
		return RemediationModeApproval
	}
	if mode != RemediationModeApproval && mode != RemediationModeAuto {
		return RemediationModeOff
	}
	return mode
}

// registerRemediationRun 为一次非 off 的分诊会话签发一次性自愈令牌
func (inv *AgentInvestigator) registerRemediationRun(reportID string, alert template.Alert, effectiveMode string) (string, func()) {
	if inv.remediateRuns == nil {
		inv.remediateRuns = newRemediationRunRegistry()
	}
	return inv.remediateRuns.register(reportID, alert, effectiveMode)
}

func (inv *AgentInvestigator) getK8sClient() (kubernetes.Interface, error) {
	return inv.getK8sClientForCluster("")
}

func (inv *AgentInvestigator) getVerifyTiming() (time.Duration, time.Duration) {
	timeout := inv.verifyTimeout
	if timeout <= 0 {
		timeout = defaultRemediationVerifyTimeout
	}
	interval := inv.verifyPollInterval
	if interval <= 0 {
		interval = defaultRemediationVerifyPollInterval
	}
	if interval > timeout {
		interval = timeout
	}
	return timeout, interval
}

type remediationToolRequest struct {
	Tool           string
	Namespace      string
	TargetName     string
	TargetReplicas int32
	Reason         string
}

type remediationPreparedTarget struct {
	Action        RemediationAction
	PreviousRS    *appsv1.ReplicaSet // 仅回滚时填充
	DeletedPodUID types.UID          // 仅删 Pod 复核用
}

// HandleRemediationToolCall 处理 MCP 自愈工具调用：校验令牌 → 策略门禁 → 单次上限 → 风险分级/熔断 → 执行或挂起待批。
func (inv *AgentInvestigator) HandleRemediationToolCall(ctx context.Context, req remediationToolRequest) (map[string]any, error) {
	tok := remediationRunTokenFromContext(ctx)
	if inv.remediateRuns == nil {
		return nil, errString("受控自愈工具仅限告警分诊受控流水线内部调用")
	}
	run := inv.remediateRuns.lookup(tok)
	if run == nil {
		return nil, errString("受控自愈工具仅限告警分诊受控流水线内部调用（无效或已过期的运行令牌）")
	}
	if run.effectiveMode == RemediationModeOff {
		return nil, errString("当前自愈档位为「仅分诊」，禁止调用自愈工具")
	}
	if inv.remediateRuns.isActionUsed(tok, run) {
		return nil, errString("单次告警分诊最多只允许生成或执行 1 个自愈动作")
	}
	if inv.remediateRuns.rejectCount(tok, run) >= maxRejectedPerRun {
		return nil, errString("本次分诊自愈校验失败次数已达上限，请停止尝试并在报告中给出建议")
	}

	req.Namespace = strings.TrimSpace(req.Namespace)
	req.TargetName = strings.TrimSpace(req.TargetName)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Namespace == "" || req.TargetName == "" {
		return nil, errString("namespace 与目标资源名不能为空")
	}
	if req.Reason == "" {
		return nil, errString("reason（触发自愈的根因依据）不能为空")
	}

	if inv.agent == nil || inv.agent.Providers == nil {
		return nil, errString("平台配置尚未就绪")
	}
	settings := inv.agent.Providers.Settings().Remediation

	inv.remediateMu.Lock()
	if inv.remediateRuns.isActionUsed(tok, run) {
		inv.remediateMu.Unlock()
		return nil, errString("单次告警分诊最多只允许生成或执行 1 个自愈动作")
	}

	report := inv.reports.Get(run.reportID)
	if report == nil {
		inv.remediateMu.Unlock()
		return nil, errString("关联分诊报告不存在")
	}
	if report.ResolvedAt != "" {
		inv.remediateMu.Unlock()
		return nil, errString("关联告警已恢复，终止自愈动作")
	}
	if len(report.RemediationActions) > 0 {
		inv.remediateMu.Unlock()
		return nil, errString("该分诊报告已存在自愈动作，单次分诊最多只允许生成或执行 1 个自愈动作")
	}

	targetCluster := resolveRemediationTargetCluster(report.Labels)
	if targetCluster == "" {
		targetCluster = resolveRemediationTargetCluster(run.alert.Labels)
	}
	client, err := inv.getK8sClientForCluster(targetCluster)
	if err != nil {
		inv.remediateMu.Unlock()
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}

	prepared, err := inv.prepareAndValidateTarget(ctx, client, req, settings, run.alert)
	if err != nil {
		inv.remediateRuns.incrementReject(tok, run)
		inv.recordRemediationAudit(run.reportID, req.Tool, map[string]any{
			"namespace": req.Namespace,
			"target":    req.TargetName,
			"reason":    req.Reason,
		}, "deny", err.Error(), 0)
		inv.remediateMu.Unlock()
		return nil, err
	}

	releaseWLock, werr := inv.acquireRemediationWorkloadLock(ctx, targetCluster, prepared.Action)
	if werr != nil {
		inv.remediateMu.Unlock()
		return nil, werr
	}
	if !inv.remediateRuns.tryClaimAction(tok, run) {
		inv.remediateMu.Unlock()
		releaseWLock()
		return nil, errString("单次告警分诊最多只允许生成或执行 1 个自愈动作")
	}

	act := prepared.Action
	now := time.Now()
	act.ID = "rem-" + uuid.NewString()[:8]
	act.CreatedAt = now.UTC().Format(time.RFC3339)

	// 决定立即执行（L1 且处于 auto 模式、命名空间明确且未命中熔断）还是生成待批卡
	var reservedExecID int64
	needApproval := act.RiskTier != remediationRiskL1 || run.effectiveMode != RemediationModeAuto
	if !needApproval && strings.TrimSpace(run.alert.Labels["namespace"]) == "" {
		needApproval = true
		act.DegradedReason = "告警缺少 namespace 标签，跨命名空间防线强制降级为人工待批"
	}
	if !needApproval {
		var reason string
		reservedExecID, needApproval, reason = inv.tryReserveAutoRemediationQuota(ctx, act, targetCluster, settings, now)
		if reason != "" {
			act.DegradedReason = reason
		}
	}

	if needApproval {
		act.Status = RemediationStatusPending
		act.ExpiresAt = now.Add(RemediationPendingTTL).UTC().Format(time.RFC3339)
		err := inv.reports.appendRemediationAction(run.reportID, act, false, true)
		inv.remediateMu.Unlock()
		releaseWLock()
		if err != nil {
			return nil, fmt.Errorf("保存待批自愈动作失败: %w", err)
		}
		inv.recordRemediationAudit(run.reportID, req.Tool, act, RemediationStatusPending, act.DegradedReason, 0)
		return map[string]any{
			"status":          act.Status,
			"action_id":       act.ID,
			"risk_tier":       act.RiskTier,
			"summary":         act.Summary,
			"expires_at":      act.ExpiresAt,
			"degraded_reason": act.DegradedReason,
			"message":         "已生成待批自愈动作卡（2小时内有效，告警恢复自动失效），请提醒值班运维前往控制台告警中心批准执行。",
		}, nil
	}

	// L1 + auto 且未命中熔断：先在锁内原子的占位 executing（已通过 TryReserveRemediationQuota 占位配额），再释放锁执行 K8s 动作与 45s 就绪复核
	act.Status = RemediationStatusExecuting
	act.TriggerSource = RemediationTriggerAuto
	act.DecidedAt = now.UTC().Format(time.RFC3339)
	if err := inv.reports.appendRemediationAction(run.reportID, act, reservedExecID > 0, true); err != nil {
		inv.remediateMu.Unlock()
		releaseWLock()
		releaseReservedRemediationQuota(reservedExecID)
		return nil, fmt.Errorf("保存自愈执行占位状态失败: %w", err)
	}
	inv.remediateMu.Unlock()
	defer releaseWLock()

	start := time.Now()
	execErr := inv.executeTrackedRemediation(ctx, run.reportID, act.ID, req, client, prepared)
	if execErr != nil {
		_, _, _ = inv.reports.UpdateRemediationAction(run.reportID, act.ID, func(r *AlertReport, a *RemediationAction) error {
			if a.Status != RemediationStatusExecuting {
				return errString("自愈动作状态已变更，无法回写失败结果: " + a.Status)
			}
			a.Status = RemediationStatusFailed
			a.Error = execErr.Error()
			a.DecidedAt = time.Now().UTC().Format(time.RFC3339)
			return nil
		})
		inv.recordRemediationAudit(run.reportID, req.Tool, act, "error", execErr.Error(), time.Since(start).Milliseconds())
		return nil, fmt.Errorf("自愈动作执行失败: %w", execErr)
	}

	ver := inv.verifyRemediationReadiness(ctx, client, act, prepared.DeletedPodUID)
	_, updatedAct, uerr := inv.reports.UpdateRemediationAction(run.reportID, act.ID, func(r *AlertReport, a *RemediationAction) error {
		if a.Status != RemediationStatusExecuting {
			return errString("自愈动作状态已变更，无法回写执行结果: " + a.Status)
		}
		a.Status = RemediationStatusExecuted
		a.Error = ""
		a.Verification = ver
		return nil
	})
	if uerr != nil {
		return nil, fmt.Errorf("保存自愈执行结果失败: %w", uerr)
	}
	inv.recordRemediationAudit(run.reportID, req.Tool, updatedAct, "auto_allow", updatedAct.Summary, time.Since(start).Milliseconds())

	return map[string]any{
		"status":       updatedAct.Status,
		"action_id":    updatedAct.ID,
		"risk_tier":    updatedAct.RiskTier,
		"summary":      updatedAct.Summary,
		"verification": ver,
		"message":      "已自动执行受控自愈并完成就绪复核。",
	}, nil
}

// ApproveRemediationAction 管理员在告警中心一键批准并执行待批动作卡
func (inv *AgentInvestigator) ApproveRemediationAction(_ context.Context, reportID, actionID string) (*AlertReport, *RemediationAction, error) {
	// 脱离 HTTP 请求可取消 context，防止用户刷新页面打断 45s 复核并将结果回写丢弃
	execCtx, cancel := context.WithTimeout(context.Background(), defaultRemediationApproveTimeout)
	defer cancel()

	inv.remediateMu.Lock()
	if inv.reports == nil {
		inv.remediateMu.Unlock()
		return nil, nil, errString("报告存储未初始化")
	}
	if inv.agent == nil || inv.agent.Providers == nil {
		inv.remediateMu.Unlock()
		return nil, nil, errString("平台配置尚未就绪")
	}
	settings := inv.agent.Providers.Settings().Remediation
	if settings.Mode == RemediationModeOff {
		inv.remediateMu.Unlock()
		return nil, nil, errString("当前受控自愈开关已关闭（仅分诊模式），禁止批准执行自愈动作")
	}

	report := inv.reports.Get(reportID)
	if report == nil {
		inv.remediateMu.Unlock()
		return nil, nil, errString("分诊报告不存在")
	}
	var targetAct *RemediationAction
	for i := range report.RemediationActions {
		if report.RemediationActions[i].ID == actionID {
			cp := report.RemediationActions[i]
			targetAct = &cp
			break
		}
	}
	if targetAct == nil {
		inv.remediateMu.Unlock()
		return nil, nil, errString("自愈动作不存在")
	}
	if targetAct.Status == RemediationStatusExpired {
		inv.remediateMu.Unlock()
		return nil, nil, errString("该待批动作已随告警恢复或超过 2 小时有效期自动失效，请重新发起分析")
	}
	if targetAct.Status != RemediationStatusPending {
		inv.remediateMu.Unlock()
		return nil, nil, errString("该自愈动作当前状态不可批准: " + targetAct.Status)
	}

	targetCluster := resolveRemediationTargetCluster(report.Labels)
	client, err := inv.getK8sClientForCluster(targetCluster)
	if err != nil {
		inv.remediateMu.Unlock()
		return nil, nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}

	req := remediationToolRequest{
		Tool:       targetAct.Tool,
		Namespace:  targetAct.Namespace,
		TargetName: targetAct.TargetName,
		Reason:     targetAct.Reason,
	}
	if targetAct.ToReplicas != nil {
		req.TargetReplicas = *targetAct.ToReplicas
	}

	alert := template.Alert{
		Labels: template.KV(report.Labels),
	}
	prepared, err := inv.prepareAndValidateTargetForApproval(execCtx, client, req, settings, alert, targetAct)
	if err != nil {
		inv.recordRemediationAudit(reportID, targetAct.Tool, targetAct, "deny", "人工批准复检拦截: "+err.Error(), 0)
		inv.remediateMu.Unlock()
		return nil, nil, err
	}
	releaseWLock, werr := inv.acquireRemediationWorkloadLock(execCtx, targetCluster, prepared.Action)
	if werr != nil {
		inv.remediateMu.Unlock()
		return nil, nil, werr
	}

	// 执行 K8s 变更前先原子占用 pending -> executing（防止后续 45s 复核期间 MarkResolved/TTL 使写回被 400 拒绝）
	nowStr := time.Now().UTC().Format(time.RFC3339)
	_, _, reserveErr := inv.reports.UpdateRemediationAction(reportID, actionID, func(r *AlertReport, a *RemediationAction) error {
		if a.Status == RemediationStatusExpired {
			return errString("该待批动作已随告警恢复或超过 2 小时有效期自动失效，请重新发起分析")
		}
		if a.Status != RemediationStatusPending {
			return errString("该自愈动作当前状态不可批准: " + a.Status)
		}
		a.Status = RemediationStatusExecuting
		a.TriggerSource = RemediationTriggerHumanApproved
		a.DecidedAt = nowStr
		a.Error = ""
		return nil
	})
	inv.remediateMu.Unlock()
	if reserveErr != nil {
		releaseWLock()
		return nil, nil, reserveErr
	}
	defer releaseWLock()

	start := time.Now()
	execErr := inv.executeTrackedRemediation(execCtx, reportID, actionID, req, client, prepared)
	if execErr != nil {
		updatedReport, updatedAct, uerr := inv.reports.UpdateRemediationAction(reportID, actionID, func(r *AlertReport, a *RemediationAction) error {
			if a.Status != RemediationStatusExecuting {
				return errString("自愈动作状态已变更，无法回写失败结果: " + a.Status)
			}
			a.Status = RemediationStatusFailed
			a.DecidedAt = time.Now().UTC().Format(time.RFC3339)
			a.Error = execErr.Error()
			return nil
		})
		inv.recordRemediationAudit(reportID, targetAct.Tool, targetAct, "error", execErr.Error(), time.Since(start).Milliseconds())
		if uerr != nil {
			return nil, nil, uerr
		}
		return updatedReport, updatedAct, fmt.Errorf("执行自愈动作失败: %w", execErr)
	}

	ver := inv.verifyRemediationReadiness(execCtx, client, prepared.Action, prepared.DeletedPodUID)
	updatedReport, updatedAct, uerr := inv.reports.UpdateRemediationAction(reportID, actionID, func(r *AlertReport, a *RemediationAction) error {
		if a.Status != RemediationStatusExecuting {
			return errString("自愈动作状态已变更，无法回写执行结果: " + a.Status)
		}
		a.Status = RemediationStatusExecuted
		a.Error = ""
		a.Verification = ver
		return nil
	})
	if uerr != nil {
		return nil, nil, uerr
	}
	inv.recordRemediationAudit(reportID, targetAct.Tool, updatedAct, "allow", "告警中心人工批准执行", time.Since(start).Milliseconds())
	inv.pushRemediationReceipt(updatedReport, updatedAct)
	return updatedReport, updatedAct, nil
}

// RejectRemediationAction 管理员在告警中心拒绝待批动作卡
func (inv *AgentInvestigator) RejectRemediationAction(reportID, actionID, reason string) (*AlertReport, *RemediationAction, error) {
	if inv.reports == nil {
		return nil, nil, errString("报告存储未初始化")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "运维人员手动拒绝执行"
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	updatedReport, updatedAct, err := inv.reports.UpdateRemediationAction(reportID, actionID, func(r *AlertReport, a *RemediationAction) error {
		if a.Status == RemediationStatusExpired {
			return errString("该待批动作已过期失效")
		}
		if a.Status != RemediationStatusPending {
			return errString("该自愈动作当前状态不可拒绝: " + a.Status)
		}
		a.Status = RemediationStatusRejected
		a.DecidedAt = nowStr
		a.RejectReason = reason
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	inv.recordRemediationAudit(reportID, updatedAct.Tool, updatedAct, "deny", reason, 0)
	return updatedReport, updatedAct, nil
}

// ----- 硬策略门禁（Policy Gate） -----

func (inv *AgentInvestigator) prepareAndValidateTarget(ctx context.Context, client kubernetes.Interface, req remediationToolRequest, settings AgentRemediationSettings, alert template.Alert) (*remediationPreparedTarget, error) {
	if err := validateNamespaceAndAlert(req.Namespace, settings, alert, true); err != nil {
		return nil, err
	}
	return inv.prepareTargetAction(ctx, client, req, settings, nil)
}

func (inv *AgentInvestigator) prepareAndValidateTargetForApproval(ctx context.Context, client kubernetes.Interface, req remediationToolRequest, settings AgentRemediationSettings, alert template.Alert, saved *RemediationAction) (*remediationPreparedTarget, error) {
	// 人工批准同样必须强制校验系统禁区、显式业务白名单与跨命名空间拦截
	if err := validateNamespaceAndAlert(req.Namespace, settings, alert, true); err != nil {
		return nil, err
	}
	return inv.prepareTargetAction(ctx, client, req, settings, saved)
}

func validateNamespaceAndAlert(ns string, settings AgentRemediationSettings, alert template.Alert, requireAllowlist bool) error {
	if IsSystemProtectedNamespace(ns) {
		return errString("系统受保护命名空间禁止自愈操作: " + ns)
	}
	if requireAllowlist && !containsString(settings.AllowedNamespaces, ns) {
		return errString("命名空间未入选自愈白名单: " + ns)
	}
	if alertNS := strings.TrimSpace(alert.Labels["namespace"]); alertNS != "" && alertNS != ns {
		return errString("跨命名空间拦截：告警归属 " + alertNS + "，禁止操作 " + ns)
	}
	return nil
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func isWorkloadExcluded(ns, name string, excluded []string) bool {
	full := ns + "/" + name
	for _, item := range excluded {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if v == full || v == name {
			return true
		}
	}
	return false
}

func isKubeaSelfWorkload(name string, labels ...map[string]string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "kubea" || n == "kubea-server" || n == "kubea-agent-sidecar" {
		return true
	}
	for _, lbl := range labels {
		if isProtectedKubeaLabels(lbl) {
			return true
		}
	}
	return false
}

func hasPVCVolume(spec corev1.PodSpec) bool {
	for _, v := range spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			return true
		}
	}
	return false
}

func validateDeploymentObj(deploy *appsv1.Deployment, excluded []string) error {
	if isKubeaSelfWorkload(deploy.Name, deploy.Labels, deploy.Spec.Template.Labels) {
		return errString("受自保护规则拦截：禁止操作 KubeZhiwei 自身组件")
	}
	if isWorkloadExcluded(deploy.Namespace, deploy.Name, excluded) {
		return errString("该工作负载已在排除名单中: " + deploy.Namespace + "/" + deploy.Name)
	}
	if deploy.Spec.Paused {
		return errString("目标 Deployment 当前处于暂停（paused）发布状态，禁止自动自愈")
	}
	if hasPVCVolume(deploy.Spec.Template.Spec) {
		return errString("有状态负载保护：禁止对挂载 PVC 的 Deployment 执行自动自愈")
	}
	if deploy.Spec.Replicas != nil && *deploy.Spec.Replicas == 0 {
		return errString("目标 Deployment 当前副本数为 0，跳过自愈")
	}
	return nil
}

func getDeploymentWithTimeout(ctx context.Context, client kubernetes.Interface, ns, name string) (*appsv1.Deployment, error) {
	kctx, cancel := withK8sCallTimeout(ctx)
	defer cancel()
	return client.AppsV1().Deployments(ns).Get(kctx, name, metav1.GetOptions{})
}

func (inv *AgentInvestigator) prepareTargetAction(ctx context.Context, client kubernetes.Interface, req remediationToolRequest, settings AgentRemediationSettings, saved *RemediationAction) (*remediationPreparedTarget, error) {
	switch req.Tool {
	case remediationToolDeletePod:
		pod, ownerWorkload, err := inv.validatePodTarget(ctx, client, req.Namespace, req.TargetName, settings.ExcludedWorkloads)
		if err != nil {
			return nil, err
		}
		return &remediationPreparedTarget{
			DeletedPodUID: pod.UID,
			Action: RemediationAction{
				Tool:          req.Tool,
				RiskTier:      remediationRiskL1,
				Namespace:     req.Namespace,
				TargetKind:    "Pod",
				TargetName:    pod.Name,
				OwnerWorkload: ownerWorkload,
				Summary:       fmt.Sprintf("重建异常 Pod %s/%s（归属 %s）", req.Namespace, pod.Name, ownerWorkload),
				Reason:        req.Reason,
			},
		}, nil

	case remediationToolRolloutRestart:
		deploy, err := getDeploymentWithTimeout(ctx, client, req.Namespace, req.TargetName)
		if err != nil {
			return nil, fmt.Errorf("未找到目标 Deployment %s/%s: %w", req.Namespace, req.TargetName, err)
		}
		if err := validateDeploymentObj(deploy, settings.ExcludedWorkloads); err != nil {
			return nil, err
		}
		return &remediationPreparedTarget{
			Action: RemediationAction{
				Tool:          req.Tool,
				RiskTier:      remediationRiskL1,
				Namespace:     req.Namespace,
				TargetKind:    "Deployment",
				TargetName:    deploy.Name,
				OwnerWorkload: "Deployment/" + deploy.Name,
				Summary:       fmt.Sprintf("滚动重启 Deployment %s/%s", req.Namespace, deploy.Name),
				Reason:        req.Reason,
			},
		}, nil

	case remediationToolScaleDeploy:
		deploy, err := getDeploymentWithTimeout(ctx, client, req.Namespace, req.TargetName)
		if err != nil {
			return nil, fmt.Errorf("未找到目标 Deployment %s/%s: %w", req.Namespace, req.TargetName, err)
		}
		if err := validateDeploymentObj(deploy, settings.ExcludedWorkloads); err != nil {
			return nil, err
		}
		cur := int32(1)
		if deploy.Spec.Replicas != nil {
			cur = *deploy.Spec.Replicas
		}
		target := req.TargetReplicas
		if target <= cur {
			return nil, fmt.Errorf("受控扩容仅允许增加副本，禁止缩容或无效操作（当前 %d，目标 %d）", cur, target)
		}
		if target-cur > maxScaleStepPerAction {
			return nil, fmt.Errorf("单次受控扩容最多增加 %d 个副本（当前 %d，目标 %d）", maxScaleStepPerAction, cur, target)
		}
		if target > maxScaleHardCap {
			return nil, fmt.Errorf("受控扩容目标副本数不得超过上限 %d", maxScaleHardCap)
		}
		fromCopy, toCopy := cur, target
		return &remediationPreparedTarget{
			Action: RemediationAction{
				Tool:          req.Tool,
				RiskTier:      remediationRiskL2,
				Namespace:     req.Namespace,
				TargetKind:    "Deployment",
				TargetName:    deploy.Name,
				OwnerWorkload: "Deployment/" + deploy.Name,
				Summary:       fmt.Sprintf("扩容 Deployment %s/%s（副本 %d → %d）", req.Namespace, deploy.Name, cur, target),
				Reason:        req.Reason,
				FromReplicas:  &fromCopy,
				ToReplicas:    &toCopy,
			},
		}, nil

	case remediationToolRollbackDeploy:
		deploy, err := getDeploymentWithTimeout(ctx, client, req.Namespace, req.TargetName)
		if err != nil {
			return nil, fmt.Errorf("未找到目标 Deployment %s/%s: %w", req.Namespace, req.TargetName, err)
		}
		if err := validateDeploymentObj(deploy, settings.ExcludedWorkloads); err != nil {
			return nil, err
		}
		var wantRev int64
		if saved != nil {
			wantRev = saved.TargetRevision
		}
		prevRS, prevRev, err := findPreviousReplicaSet(ctx, client, deploy, wantRev)
		if err != nil {
			return nil, err
		}
		fromImg, toImg := diffPodTemplateImages(deploy.Spec.Template.Spec, prevRS.Spec.Template.Spec)
		return &remediationPreparedTarget{
			PreviousRS: prevRS,
			Action: RemediationAction{
				Tool:           req.Tool,
				RiskTier:       remediationRiskL2,
				Namespace:      req.Namespace,
				TargetKind:     "Deployment",
				TargetName:     deploy.Name,
				OwnerWorkload:  "Deployment/" + deploy.Name,
				Summary:        fmt.Sprintf("回滚 Deployment %s/%s 至历史版本 #%d", req.Namespace, deploy.Name, prevRev),
				Reason:         req.Reason,
				FromImage:      fromImg,
				ToImage:        toImg,
				TargetRevision: prevRev,
			},
		}, nil

	default:
		return nil, errString("不支持的自愈工具: " + req.Tool)
	}
}

func (inv *AgentInvestigator) validatePodTarget(ctx context.Context, client kubernetes.Interface, ns, podName string, excluded []string) (*corev1.Pod, string, error) {
	podCtx, podCancel := withK8sCallTimeout(ctx)
	pod, err := client.CoreV1().Pods(ns).Get(podCtx, podName, metav1.GetOptions{})
	podCancel()
	if err != nil {
		return nil, "", fmt.Errorf("未找到目标 Pod %s/%s: %w", ns, podName, err)
	}
	if pod.DeletionTimestamp != nil {
		return nil, "", errString("目标 Pod 正在终止中，无需重复删除")
	}
	if pod.Annotations["kubernetes.io/config.mirror"] != "" {
		return nil, "", errString("静态镜像 Pod 受系统保护，禁止自动删除")
	}
	if pod.Labels[oomDumpQuarantineLabel] == oomDumpQuarantineValue {
		return nil, "", errString("目标 Pod 正在执行 OOM 隔离抓包，禁止中断清理")
	}
	if isKubeaSelfWorkload(pod.Name, pod.Labels) {
		return nil, "", errString("受自保护规则拦截：禁止操作 KubeZhiwei 自身 Pod")
	}
	if hasPVCVolume(pod.Spec) {
		return nil, "", errString("有状态负载保护：禁止删除挂载 PVC 的 Pod")
	}

	ctrl := metav1.GetControllerOf(pod)
	if ctrl == nil {
		return nil, "", errString("禁止重建无控制器的裸 Pod（删除后无法自动拉起）")
	}
	switch ctrl.Kind {
	case "StatefulSet":
		return nil, "", errString("有状态负载保护：禁止自动操作 StatefulSet Pod")
	case "Job":
		return nil, "", errString("批处理任务保护：禁止自动删除 Job Pod")
	case "ReplicaSet":
		rsCtx, rsCancel := withK8sCallTimeout(ctx)
		rs, err := client.AppsV1().ReplicaSets(ns).Get(rsCtx, ctrl.Name, metav1.GetOptions{})
		rsCancel()
		if err != nil {
			return nil, "", fmt.Errorf("查询 Pod 所属 ReplicaSet 失败: %w", err)
		}
		rsCtrl := metav1.GetControllerOf(rs)
		if rsCtrl == nil || rsCtrl.Kind != "Deployment" {
			return nil, "", errString("仅支持重建归属 Deployment 的无状态 Pod")
		}
		deploy, err := getDeploymentWithTimeout(ctx, client, ns, rsCtrl.Name)
		if err != nil {
			return nil, "", fmt.Errorf("查询 Pod 所属 Deployment 失败: %w", err)
		}
		if err := validateDeploymentObj(deploy, excluded); err != nil {
			return nil, "", err
		}
		return pod, "Deployment/" + deploy.Name, nil
	case "DaemonSet":
		dsCtx, dsCancel := withK8sCallTimeout(ctx)
		ds, err := client.AppsV1().DaemonSets(ns).Get(dsCtx, ctrl.Name, metav1.GetOptions{})
		dsCancel()
		if err != nil {
			return nil, "", fmt.Errorf("查询 Pod 所属 DaemonSet 失败: %w", err)
		}
		if isKubeaSelfWorkload(ds.Name, ds.Labels, ds.Spec.Template.Labels) {
			return nil, "", errString("受自保护规则拦截：禁止操作 KubeZhiwei 自身组件")
		}
		if isWorkloadExcluded(ns, ds.Name, excluded) {
			return nil, "", errString("该 DaemonSet 已在排除名单中: " + ns + "/" + ds.Name)
		}
		if hasPVCVolume(ds.Spec.Template.Spec) {
			return nil, "", errString("有状态负载保护：禁止操作挂载 PVC 的 DaemonSet")
		}
		return pod, "DaemonSet/" + ds.Name, nil
	default:
		return nil, "", errString("不支持自动重建该控制器类型的 Pod: " + ctrl.Kind)
	}
}

func findPreviousReplicaSet(ctx context.Context, client kubernetes.Interface, deploy *appsv1.Deployment, wantRevision int64) (*appsv1.ReplicaSet, int64, error) {
	listCtx, listCancel := withK8sCallTimeout(ctx)
	rsList, err := client.AppsV1().ReplicaSets(deploy.Namespace).List(listCtx, metav1.ListOptions{})
	listCancel()
	if err != nil {
		return nil, 0, fmt.Errorf("枚举 ReplicaSet 失败: %w", err)
	}
	var rsItems []appsv1.ReplicaSet
	if rsList != nil {
		rsItems = rsList.Items
	}
	type revRS struct {
		rev int64
		rs  *appsv1.ReplicaSet
	}
	var owned []revRS
	for i := range rsItems {
		rs := &rsItems[i]
		if !metav1.IsControlledBy(rs, deploy) {
			continue
		}
		revStr := rs.Annotations["deployment.kubernetes.io/revision"]
		rev, err := strconv.ParseInt(strings.TrimSpace(revStr), 10, 64)
		if err != nil || rev <= 0 {
			continue
		}
		owned = append(owned, revRS{rev: rev, rs: rs})
	}
	if len(owned) < 2 && wantRevision == 0 {
		return nil, 0, errString("未找到可回滚的上一历史版本 ReplicaSet")
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].rev > owned[j].rev })

	if wantRevision > 0 {
		for _, item := range owned {
			if item.rev == wantRevision {
				return item.rs, item.rev, nil
			}
		}
		return nil, 0, fmt.Errorf("未找到目标回滚版本 #%d 的历史 ReplicaSet", wantRevision)
	}

	curRev, _ := strconv.ParseInt(strings.TrimSpace(deploy.Annotations["deployment.kubernetes.io/revision"]), 10, 64)
	if curRev == 0 {
		curRev = owned[0].rev
	}
	for _, item := range owned {
		if item.rev < curRev {
			return item.rs, item.rev, nil
		}
	}
	return nil, 0, errString("未找到版本号低于当前的上一历史版本 ReplicaSet")
}

func collectPodTemplateImages(spec corev1.PodSpec) (orderedNames []string, byName map[string]string) {
	byName = make(map[string]string, len(spec.InitContainers)+len(spec.Containers))
	for _, c := range spec.InitContainers {
		key := "init:" + c.Name
		orderedNames = append(orderedNames, key)
		byName[key] = c.Image
	}
	for _, c := range spec.Containers {
		orderedNames = append(orderedNames, c.Name)
		byName[c.Name] = c.Image
	}
	return orderedNames, byName
}

func diffPodTemplateImages(curSpec, prevSpec corev1.PodSpec) (string, string) {
	curOrder, curMap := collectPodTemplateImages(curSpec)
	prevOrder, prevMap := collectPodTemplateImages(prevSpec)

	seen := make(map[string]bool, len(curOrder)+len(prevOrder))
	var names []string
	for _, n := range curOrder {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, n := range prevOrder {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}

	var changed []string
	for _, n := range names {
		if curMap[n] != prevMap[n] {
			changed = append(changed, n)
		}
	}
	if len(changed) == 0 {
		return primaryContainerImage(curSpec.Containers), primaryContainerImage(prevSpec.Containers)
	}
	if len(changed) == 1 && !strings.HasPrefix(changed[0], "init:") && len(curSpec.Containers) == 1 && len(curSpec.InitContainers) == 0 && len(prevSpec.InitContainers) == 0 {
		return curMap[changed[0]], prevMap[changed[0]]
	}
	fromParts := make([]string, 0, len(changed))
	toParts := make([]string, 0, len(changed))
	for _, n := range changed {
		fromVal := curMap[n]
		if fromVal == "" {
			fromVal = "<none>"
		}
		toVal := prevMap[n]
		if toVal == "" {
			toVal = "<none>"
		}
		fromParts = append(fromParts, n+"="+fromVal)
		toParts = append(toParts, n+"="+toVal)
	}
	return strings.Join(fromParts, ", "), strings.Join(toParts, ", ")
}

func primaryContainerImage(containers []corev1.Container) string {
	if len(containers) == 0 {
		return ""
	}
	return containers[0].Image
}

// ----- K8s 动作执行与 45s 就绪复核 -----

func (inv *AgentInvestigator) executePreparedAction(ctx context.Context, client kubernetes.Interface, prep *remediationPreparedTarget) error {
	act := prep.Action
	switch act.Tool {
	case remediationToolDeletePod:
		opts := metav1.DeleteOptions{}
		if prep.DeletedPodUID != "" {
			uid := prep.DeletedPodUID
			opts.Preconditions = &metav1.Preconditions{UID: &uid}
		}
		kctx, cancel := withK8sCallTimeout(ctx)
		defer cancel()
		return client.CoreV1().Pods(act.Namespace).Delete(kctx, act.TargetName, opts)

	case remediationToolRolloutRestart:
		patch := map[string]any{
			"spec": map[string]any{
				"template": map[string]any{
					"metadata": map[string]any{
						"annotations": map[string]string{
							"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339),
						},
					},
				},
			},
		}
		b, err := json.Marshal(patch)
		if err != nil {
			return err
		}
		kctx, cancel := withK8sCallTimeout(ctx)
		defer cancel()
		_, err = client.AppsV1().Deployments(act.Namespace).Patch(kctx, act.TargetName, types.StrategicMergePatchType, b, metav1.PatchOptions{})
		return err

	case remediationToolScaleDeploy:
		if act.ToReplicas == nil {
			return errString("缺少目标副本数")
		}
		patch := map[string]any{
			"spec": map[string]any{
				"replicas": *act.ToReplicas,
			},
		}
		b, err := json.Marshal(patch)
		if err != nil {
			return err
		}
		kctx, cancel := withK8sCallTimeout(ctx)
		defer cancel()
		_, err = client.AppsV1().Deployments(act.Namespace).Patch(kctx, act.TargetName, types.StrategicMergePatchType, b, metav1.PatchOptions{})
		return err

	case remediationToolRollbackDeploy:
		if prep.PreviousRS == nil {
			return errString("缺少历史版本 ReplicaSet 快照")
		}
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			deploy, err := getDeploymentWithTimeout(ctx, client, act.Namespace, act.TargetName)
			if err != nil {
				return err
			}
			rsCtx, rsCancel := withK8sCallTimeout(ctx)
			liveRS, err := client.AppsV1().ReplicaSets(act.Namespace).Get(rsCtx, prep.PreviousRS.Name, metav1.GetOptions{})
			rsCancel()
			if err != nil {
				return fmt.Errorf("获取历史版本 ReplicaSet %s 失败: %w", prep.PreviousRS.Name, err)
			}
			if !metav1.IsControlledBy(liveRS, deploy) || (prep.PreviousRS.UID != "" && liveRS.UID != prep.PreviousRS.UID) {
				return errString("历史版本 ReplicaSet 已不再归属目标 Deployment: " + prep.PreviousRS.Name)
			}
			tpl := *liveRS.Spec.Template.DeepCopy()
			if tpl.Labels != nil {
				delete(tpl.Labels, "pod-template-hash")
			}
			deploy.Spec.Template = tpl
			uCtx, uCancel := withK8sCallTimeout(ctx)
			defer uCancel()
			_, err = client.AppsV1().Deployments(act.Namespace).Update(uCtx, deploy, metav1.UpdateOptions{})
			return err
		})

	default:
		return errString("未知自愈动作: " + act.Tool)
	}
}

func (inv *AgentInvestigator) verifyRemediationReadiness(ctx context.Context, client kubernetes.Interface, act RemediationAction, deletedPodUID types.UID) *RemediationVerification {
	timeout, interval := inv.getVerifyTiming()
	start := time.Now()
	deadline := start.Add(timeout)

	lastDetail := "工作负载滚动更新中"
	for {
		passed, detail := checkWorkloadReadyOnce(ctx, client, act, deletedPodUID)
		lastDetail = detail
		if passed {
			return &RemediationVerification{
				Passed:     true,
				Detail:     detail,
				CheckedAt:  time.Now().UTC().Format(time.RFC3339),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return &RemediationVerification{
				Passed:     false,
				Detail:     "复核被取消: " + lastDetail,
				CheckedAt:  time.Now().UTC().Format(time.RFC3339),
				DurationMs: time.Since(start).Milliseconds(),
			}
		case <-time.After(interval):
		}
	}
	return &RemediationVerification{
		Passed:     false,
		Detail:     fmt.Sprintf("%ds 内工作负载尚未完全就绪（%s），请结合事件日志进一步观察", int(timeout.Seconds()), lastDetail),
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func checkWorkloadReadyOnce(ctx context.Context, client kubernetes.Interface, act RemediationAction, deletedPodUID types.UID) (bool, string) {
	if act.Tool == remediationToolDeletePod {
		podCtx, podCancel := withK8sCallTimeout(ctx)
		curPod, err := client.CoreV1().Pods(act.Namespace).Get(podCtx, act.TargetName, metav1.GetOptions{})
		podCancel()
		if err == nil && curPod.UID == deletedPodUID && curPod.DeletionTimestamp == nil {
			return false, "旧 Pod 尚未进入终止态"
		}
	}

	kind, name, _ := strings.Cut(act.OwnerWorkload, "/")
	switch kind {
	case "Deployment":
		deploy, err := getDeploymentWithTimeout(ctx, client, act.Namespace, name)
		if err != nil {
			return false, "读取 Deployment 状态失败: " + err.Error()
		}
		desired := int32(1)
		if deploy.Spec.Replicas != nil {
			desired = *deploy.Spec.Replicas
		}
		if deploy.Status.ObservedGeneration < deploy.Generation {
			return false, fmt.Sprintf("控制器尚未同步最新代次 (obs=%d < gen=%d)", deploy.Status.ObservedGeneration, deploy.Generation)
		}
		if deploy.Status.UpdatedReplicas < desired ||
			deploy.Status.AvailableReplicas < desired ||
			deploy.Status.ReadyReplicas < desired ||
			deploy.Status.Replicas != desired {
			return false, fmt.Sprintf("就绪副本 %d/%d（可用 %d，已更新 %d，总副本 %d）",
				deploy.Status.ReadyReplicas, desired, deploy.Status.AvailableReplicas, deploy.Status.UpdatedReplicas, deploy.Status.Replicas)
		}
		if badReason := findUnhealthyPodReason(ctx, client, act.Namespace, deploy.Spec.Selector); badReason != "" {
			return false, badReason
		}
		return true, fmt.Sprintf("Deployment %s/%s 已全量就绪（%d/%d 可用）", act.Namespace, name, deploy.Status.AvailableReplicas, desired)

	case "DaemonSet":
		dsCtx, dsCancel := withK8sCallTimeout(ctx)
		ds, err := client.AppsV1().DaemonSets(act.Namespace).Get(dsCtx, name, metav1.GetOptions{})
		dsCancel()
		if err != nil {
			return false, "读取 DaemonSet 状态失败: " + err.Error()
		}
		if ds.Status.DesiredNumberScheduled == 0 || ds.Status.NumberReady < ds.Status.DesiredNumberScheduled {
			return false, fmt.Sprintf("DaemonSet 就绪 %d/%d", ds.Status.NumberReady, ds.Status.DesiredNumberScheduled)
		}
		if badReason := findUnhealthyPodReason(ctx, client, act.Namespace, ds.Spec.Selector); badReason != "" {
			return false, badReason
		}
		return true, fmt.Sprintf("DaemonSet %s/%s 已全量就绪（%d/%d）", act.Namespace, name, ds.Status.NumberReady, ds.Status.DesiredNumberScheduled)

	default:
		return false, "未知父控制器类型: " + act.OwnerWorkload
	}
}

func checkPodContainersUnhealthy(podName string, statuses []corev1.ContainerStatus) string {
	for _, cs := range statuses {
		if cs.State.Waiting != nil {
			switch cs.State.Waiting.Reason {
			case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError":
				return fmt.Sprintf("Pod %s 容器 %s 异常: %s", podName, cs.Name, cs.State.Waiting.Reason)
			}
		}
		if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled" && !cs.Ready {
			return fmt.Sprintf("Pod %s 容器 %s 重建后再次 OOMKilled", podName, cs.Name)
		}
	}
	return ""
}

func findUnhealthyPodReason(ctx context.Context, client kubernetes.Interface, ns string, sel *metav1.LabelSelector) string {
	if sel == nil {
		return ""
	}
	listCtx, listCancel := withK8sCallTimeout(ctx)
	pods, err := client.CoreV1().Pods(ns).List(listCtx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(sel)})
	listCancel()
	if err != nil {
		return ""
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		if reason := checkPodContainersUnhealthy(p.Name, p.Status.InitContainerStatuses); reason != "" {
			return reason
		}
		if reason := checkPodContainersUnhealthy(p.Name, p.Status.ContainerStatuses); reason != "" {
			return reason
		}
	}
	return ""
}

func (inv *AgentInvestigator) recordRemediationAudit(reportID, toolName string, input any, decision, reason string, durationMs int64) {
	entry := buildRemediationAgentAuditEntry(reportID, toolName, input, decision, reason, durationMs)
	if inv.agent != nil && inv.agent.Audit != nil {
		inv.agent.Audit.Append(entry)
	}
	recordRemediationPlatformAudit(reportID, toolName, entry, durationMs)
}

// pushRemediationReceipt 在受控自愈执行完毕后，向全部通知渠道推送闭环回执（区分自动执行/人工批准与复核成功/未完全就绪/失败）
func (inv *AgentInvestigator) pushRemediationReceipt(r *AlertReport, act *RemediationAction) {
	if r == nil || act == nil || inv.channels == nil || inv.sendFn == nil {
		return
	}
	consoleURL := ""
	if inv.agent != nil && inv.agent.Providers != nil {
		consoleURL = inv.agent.Providers.Settings().Remediation.ExternalConsoleURL
	}
	reportLink := buildConsoleReportURL(consoleURL, r.ID)

	headerTag := "⚠️ 自愈执行回执"
	if act.Status == RemediationStatusExecuted && act.Verification != nil && act.Verification.Passed {
		headerTag = "✅ 自愈执行回执"
	}

	triggerText := "受控自愈执行"
	switch act.TriggerSource {
	case RemediationTriggerHumanApproved:
		triggerText = "人工在控制台批准执行"
	case RemediationTriggerAuto:
		triggerText = "后台自动自愈（L1 受控执行）"
	}

	verText := "未执行复核"
	if act.Status == RemediationStatusFailed {
		verText = "❌ 执行失败（" + act.Error + "）"
	} else if act.Verification != nil {
		if act.Verification.Passed {
			verText = "✅ 已通过（" + act.Verification.Detail + "）"
		} else {
			verText = "⚠️ 待观察（" + act.Verification.Detail + "）"
		}
	}

	channels := inv.channels()
	for _, ch := range []string{"wechat", "dingtalk", "feishu"} {
		urls := channels[ch]
		if len(urls) == 0 {
			continue
		}
		var msg any
		switch ch {
		case "wechat":
			linkLine := "\n请前往控制台「告警中心 → AI 分诊」查看详情。"
			if reportLink != "" {
				linkLine = fmt.Sprintf("\n[前往控制台查看报告](%s)", reportLink)
			}
			content := fmt.Sprintf("**[%s] %s**\n> 触发来源：%s\n> 动作摘要：%s\n> 45s 就绪复核：%s%s",
				headerTag, r.AlertName, triggerText, act.Summary, verText, linkLine)
			msg = WeChatMessage{MsgType: "markdown", Markdown: MarkdownMessage{Content: content}}
		case "dingtalk":
			linkLine := "\n请前往控制台「告警中心 → AI 分诊」查看详情。"
			if reportLink != "" {
				linkLine = fmt.Sprintf("\n[前往控制台查看报告](%s)", reportLink)
			}
			text := fmt.Sprintf("**[%s] %s**\n\n- 触发来源：%s\n- 动作摘要：%s\n- 45s 就绪复核：%s%s",
				headerTag, r.AlertName, triggerText, act.Summary, verText, linkLine)
			msg = DingTalkMessage{MsgType: "markdown", Markdown: DingTalkMarkdown{Title: "[自愈回执] " + r.AlertName, Text: text}}
		case "feishu":
			linkLine := "\n详情请前往控制台「告警中心 → AI 分诊」。"
			if reportLink != "" {
				linkLine = "\n报告直达链接：" + reportLink
			}
			text := fmt.Sprintf("[%s] %s\n触发来源：%s\n动作摘要：%s\n45s 就绪复核：%s%s",
				headerTag, r.AlertName, triggerText, act.Summary, verText, linkLine)
			msg = FeishuMessage{MsgType: "text", Content: FeishuContent{Text: text}}
		default:
			continue
		}
		for _, u := range urls {
			if err := inv.sendFn(ch, u, msg); err != nil {
				logger.Error("自愈回执 " + ch + " 推送失败(" + MaskWebhookURL(u) + "): " + err.Error())
			}
		}
	}
}

func buildConsoleReportURL(baseURL, reportID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || reportID == "" {
		return ""
	}
	return base + "/alerts?tab=reports&report=" + reportID
}
