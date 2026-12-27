package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/prometheus/alertmanager/template"
	"github.com/wonderivan/logger"
	"k8s.io/client-go/kubernetes"
)

// ===== P2 告警自动分诊执行器 =====
// 链路：alert_pipeline 首次实际通知钩子 → 开关/冷却闸口 → 串行队列 →
// ResolveInvestigate 凭据链逐尝试 → AgentService.Chat 编排（无人值守，写确认自动 deny）→
// 报告落库 + 企微推送。手动触发（告警中心「AI 分析」按钮）走同一队列，不受开关限制。

// investigateQueueSize 分诊队列容量，满则丢弃新任务
const investigateQueueSize = 20

// investigateRunTimeout 单次分诊（单个凭据尝试）的超时
const investigateRunTimeout = 10 * time.Minute

// AgentInvest 全局告警分诊执行器单例（agent 启用且报告存储就绪时初始化）
var AgentInvest *AgentInvestigator

// AgentInvestigator 告警分诊执行器
type AgentInvestigator struct {
	agent     *AgentService
	reports   *AgentAlertReportStore
	cooldown  time.Duration
	retention time.Duration // 报告保留时长（TTL 清扫用）
	queue     chan investigateJob

	lastMu sync.Mutex
	last   map[string]time.Time // alertname → 上次自动分诊入队时间（同名冷却用）

	workerOnce  sync.Once
	sweepMu     sync.Mutex
	sweepCancel context.CancelFunc
	sweepWg     sync.WaitGroup

	// 受控自愈运行态与熔断互斥锁
	remediateMu        sync.Mutex
	remediateRuns      *remediationRunRegistry
	verifyTimeout      time.Duration
	verifyPollInterval time.Duration

	// 依赖注入点（单测替换；生产为真实实现）
	chatFn               func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error
	confirmFn            func(ctx context.Context, sessionID, toolUseID, decision, reason string) error
	sendFn               func(client, webhookURL string, message interface{}) error
	sendWeComPDFFn       func(ctx context.Context, webhookURL, filename string, pdfBytes []byte, optionalCardMd string) error
	pdfRenderFn          func(ctx context.Context, htmlContent string) ([]byte, error)
	channels             func() map[string][]string // 通知渠道合并视图（配置文件 + 平台添加）
	k8sClientFn          func() (kubernetes.Interface, error)
	k8sClientByClusterFn func(string) (kubernetes.Interface, error)
}

type investigateJob struct {
	reportID string
	alert    template.Alert
	manual   bool
}

// NewAgentInvestigator 构建执行器；cooldown<=0 时用默认 2h（同名冷却窗），retention<=0 时用默认 30 天
func NewAgentInvestigator(agent *AgentService, reports *AgentAlertReportStore, cooldown, retention time.Duration) *AgentInvestigator {
	if cooldown <= 0 {
		cooldown = config.AgentDefaultInvestigateNameCooldown
	}
	if retention <= 0 {
		retention = config.AgentDefaultInvestigateReportRetention
	}
	inv := &AgentInvestigator{
		agent:              agent,
		reports:            reports,
		cooldown:           cooldown,
		retention:          retention,
		queue:              make(chan investigateJob, investigateQueueSize),
		last:               make(map[string]time.Time),
		remediateRuns:      newRemediationRunRegistry(),
		verifyTimeout:      defaultRemediationVerifyTimeout,
		verifyPollInterval: defaultRemediationVerifyPollInterval,
	}
	inv.chatFn = agent.Chat
	inv.confirmFn = agent.ConfirmTool
	inv.sendFn = SendAlert
	inv.sendWeComPDFFn = WeChatFileSender.SendPDFReportWithContext
	inv.pdfRenderFn = func(ctx context.Context, htmlContent string) ([]byte, error) {
		if agent == nil || agent.cfg == nil || strings.TrimSpace(agent.cfg.SidecarURL) == "" {
			return nil, errString("sidecar_url 未配置，无法渲染 PDF")
		}
		return RenderHTMLToPDFViaSidecar(ctx, agent.cfg.SidecarURL, agent.cfg.SidecarToken, htmlContent)
	}
	inv.channels = func() map[string][]string {
		if NotifyStore != nil {
			return NotifyStore.Merged()
		}
		if nc := config.GetNotificationConfig(); nc != nil {
			out := make(map[string][]string)
			enabled := make(map[string]bool, len(nc.EnabledClients))
			for _, c := range nc.EnabledClients {
				enabled[c] = true
			}
			for client, urls := range nc.Notifiers {
				if enabled[client] {
					out[client] = append(out[client], urls...)
				}
			}
			return out
		}
		return nil
	}
	return inv
}

func currentPodName() string {
	if rt := GetHARuntime(); rt != nil && strings.TrimSpace(rt.PodName) != "" {
		return rt.PodName
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return h
	}
	return "kubea-local"
}

// EnsureWorker 幂等启动分诊队列消费协程（供非 Leader 副本仍可承接人工触发的告警分析）
func (inv *AgentInvestigator) EnsureWorker() {
	if inv == nil {
		return
	}
	inv.workerOnce.Do(func() {
		go func() {
			for job := range inv.queue {
				inv.run(job)
			}
		}()
	})
}

func (inv *AgentInvestigator) ensureWorker() {
	inv.EnsureWorker()
}

// Start 启动分诊队列消费协程与 Leader 后台清扫（保留兼容接口）
func (inv *AgentInvestigator) Start() {
	inv.StartWithContext(context.Background())
}

// StartWithContext 启动（或恢复）队列消费协程，并在 Leader ctx 有效期间运行 TTL 与心跳僵尸回收任务；
// 严禁在启动时无条件把所有 running 报告或 executing 自愈动作标为 failed，避免误杀其他活跃副本任务。
func (inv *AgentInvestigator) StartWithContext(ctx context.Context) {
	if inv == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	inv.ensureWorker()

	inv.sweepMu.Lock()
	if inv.sweepCancel != nil {
		inv.sweepCancel()
	}
	inv.sweepMu.Unlock()
	inv.sweepWg.Wait()

	inv.sweep()
	inv.ReclaimStaleOrphans(time.Now().Add(-2 * time.Minute))

	inv.sweepMu.Lock()
	sweepCtx, cancel := context.WithCancel(ctx)
	inv.sweepCancel = cancel
	inv.sweepWg.Add(1)
	inv.sweepMu.Unlock()

	go func() {
		defer inv.sweepWg.Done()
		ttlTicker := time.NewTicker(time.Hour)
		reclaimTicker := time.NewTicker(30 * time.Second)
		defer ttlTicker.Stop()
		defer reclaimTicker.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-ttlTicker.C:
				inv.sweep()
			case <-reclaimTicker.C:
				inv.ReclaimStaleOrphans(time.Now().Add(-2 * time.Minute))
			}
		}
	}()
}

// StopSweeps 停止后台 TTL 与僵尸回收循环并等待其退出（Leader 失去租约时调用，不影响人工触发消费队列）
func (inv *AgentInvestigator) StopSweeps() {
	if inv == nil {
		return
	}
	inv.sweepMu.Lock()
	cancel := inv.sweepCancel
	inv.sweepCancel = nil
	inv.sweepMu.Unlock()
	if cancel != nil {
		cancel()
	}
	inv.sweepWg.Wait()
}

// ReclaimStaleOrphans 回收超过心跳宽限期（默认 2m）的僵尸分诊报告与超时孤儿 executing 动作
func (inv *AgentInvestigator) ReclaimStaleOrphans(staleBefore time.Time) int {
	if inv == nil || inv.reports == nil {
		return 0
	}
	if n := inv.reports.ReclaimStaleRunning(staleBefore); n > 0 {
		logger.Warn(fmt.Sprintf("分诊/自愈心跳回收：将 %d 条超时僵尸任务收敛为 failed", n))
		return n
	}
	return 0
}

// sweep 清理超过保留期的终态报告
func (inv *AgentInvestigator) sweep() {
	if n := inv.reports.SweepOlderThan(time.Now().Add(-inv.retention)); n > 0 {
		logger.Info(fmt.Sprintf("分诊报告 TTL 清扫：清理 %d 条（保留期 %s）", n, inv.retention))
	}
}

// Retention 报告保留时长（API 展示用）
func (inv *AgentInvestigator) Retention() time.Duration {
	return inv.retention
}

// Reports 暴露报告存储（REST API 用）
func (inv *AgentInvestigator) Reports() *AgentAlertReportStore {
	return inv.reports
}

// AttachPipeline 把自动分诊与恢复标记钩子挂到告警管道（钩子持锁内调用，本方法保证非阻塞）
func (inv *AgentInvestigator) AttachPipeline(p *AlertPipeline) {
	p.SetOnNewFiring(inv.OnNewFiring)
	p.SetOnResolved(inv.OnResolved)
	p.SetOnUnnotifiedResolved(inv.OnResolved)
}

// OnNewFiring 自动分诊入口：级别门禁（仅 P0/P1/P2，跳过 info/P3）→ 开关 → 凭据可用性 → 同名冷却 → 入队。必须非阻塞。
// 同名冷却是 alertname 级：窗内同名告警只诊断一次，被挡的触发在最近一份同名报告上累加发生次数。
func (inv *AgentInvestigator) OnNewFiring(a template.Alert) {
	sev := strings.ToLower(strings.TrimSpace(a.Labels["severity"]))
	if sev == "info" || sev == "p3" || sev == "none" {
		return
	}
	if inv.agent.Providers == nil || !inv.agent.Providers.Settings().InvestigateEnabled {
		return
	}
	if _, err := inv.agent.Providers.ResolveInvestigate(); err != nil {
		// 未配置自动诊断模型：静默跳过（debug 级，告警刷屏时也不打爆日志）
		logger.Debug("自动分诊跳过: " + err.Error())
		return
	}
	alertname := a.Labels["alertname"]
	if !inv.claimAutoTriageCooldown(alertname) {
		startsAt := a.StartsAt
		if startsAt.IsZero() {
			startsAt = time.Now()
		}
		inv.reports.AddOccurrence(alertname, startsAt.UTC().Format(time.RFC3339))
		return
	}
	fpStr := alertKey(a)
	if _, err := inv.enqueue(a, fpStr, false); err != nil {
		logger.Error("自动分诊入队失败: " + err.Error())
	}
}

// OnResolved 告警恢复入口（管道钩子，锁内调用，必须非阻塞）：按告警键给报告标「已恢复」
func (inv *AgentInvestigator) OnResolved(a template.Alert) {
	fpStr := alertKey(a)
	endsAt := a.EndsAt
	if endsAt.IsZero() {
		endsAt = time.Now()
	}
	inv.reports.MarkResolved(fpStr, a.StartsAt.UTC().Format(time.RFC3339), endsAt.UTC().Format(time.RFC3339))
}

// InvestigateManual 手动触发分诊（告警中心「AI 分析/重新分析」）；不受开关与冷却限制。
// 返回（可能复用的）报告；同键已有 running 任务时直接返回该报告，不重复执行。
func (inv *AgentInvestigator) InvestigateManual(a template.Alert) (*AlertReport, error) {
	if inv.agent.Providers == nil {
		return nil, errString("供应商存储未初始化")
	}
	if _, err := inv.agent.Providers.ResolveInvestigate(); err != nil {
		return nil, err
	}
	fpStr := alertKey(a)
	return inv.enqueue(a, fpStr, true)
}

// kvClone 复制标签/注解 map（template.KV 转换不拷贝底层 map）
func kvClone(kv template.KV) map[string]string {
	if kv == nil {
		return nil
	}
	out := make(map[string]string, len(kv))
	for k, v := range kv {
		out[k] = v
	}
	return out
}

// enqueue 建报告（或复用 running 报告）并塞队列；队列满则把报告标记失败
func (inv *AgentInvestigator) enqueue(a template.Alert, fpStr string, manual bool) (*AlertReport, error) {
	startsAt := a.StartsAt
	if startsAt.IsZero() {
		startsAt = time.Now()
	}
	r, shouldRun, err := inv.reports.Start(fpStr, startsAt.UTC().Format(time.RFC3339),
		a.Labels["alertname"], a.Labels["severity"],
		kvClone(a.Labels), kvClone(a.Annotations))
	if err != nil {
		return nil, err
	}
	if !shouldRun {
		return r, nil
	}
	select {
	case inv.queue <- investigateJob{reportID: r.ID, alert: a, manual: manual}:
	default:
		_ = inv.reports.Fail(r.ID, "分诊队列已满，任务被丢弃")
		logger.Warn("分诊队列已满，丢弃任务: " + r.AlertName)
	}
	return r, nil
}

func (inv *AgentInvestigator) claimAutoTriageCooldown(alertname string) bool {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && strings.TrimSpace(alertname) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		claimed, err := rt.Redis.AcquireLock(ctx, store.RedisKeyAgentTriageCooldown(alertname), currentPodName(), inv.cooldown)
		cancel()
		if err == nil {
			return claimed
		}
		logger.Warn("Redis 自动分诊冷却锁操作失败，回退本地冷却: " + err.Error())
	}
	inv.lastMu.Lock()
	defer inv.lastMu.Unlock()
	if t, ok := inv.last[alertname]; ok && time.Since(t) < inv.cooldown {
		return false
	}
	inv.last[alertname] = time.Now()
	return true
}

// run 执行一个分诊任务：按凭据链逐尝试，任一成功即完成；执行期间每 30s 刷新 heartbeat_at
func (inv *AgentInvestigator) run(job investigateJob) {
	hbCtx, hbCancel := context.WithCancel(context.Background())
	defer hbCancel()
	if inv.reports != nil {
		pod := currentPodName()
		_ = inv.reports.HeartbeatRunning(job.reportID, pod)
		go func(reportID, ownerPod string) {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-hbCtx.Done():
					return
				case <-ticker.C:
					_ = inv.reports.HeartbeatRunning(reportID, ownerPod)
				}
			}
		}(job.reportID, pod)
	}
	chain, err := inv.agent.Providers.ResolveInvestigate()
	if err != nil {
		_ = inv.reports.Fail(job.reportID, err.Error())
		return
	}

	effMode := RemediationModeOff
	if inv.agent != nil && inv.agent.Providers != nil {
		effMode = effectiveRemediationMode(inv.agent.Providers.Settings(), job.manual)
	}
	var runTok string
	if effMode != RemediationModeOff {
		var cleanup func()
		runTok, cleanup = inv.registerRemediationRun(job.reportID, job.alert, effMode)
		defer cleanup()
	}

	var (
		lastErr          error
		lastSessionID    string
		lastProviderName string
		lastModel        string
		lastEffort       string
		totalInTok       int64
		totalOutTok      int64
		totalCostUSD     float64
		anyReconciled    bool
	)
	for _, creds := range chain {
		md, sessionID, u, err := inv.runOnceWithUsage(job, creds, effMode, runTok)
		totalInTok += u.totalInputTokens()
		totalOutTok += u.OutputTokens
		totalCostUSD += u.CostUSD
		if u.Reconciled || (inv.agent != nil && inv.agent.LLMRouter != nil && creds.ProviderID != "shell") {
			anyReconciled = true
		}
		if sessionID != "" {
			lastSessionID = sessionID
		}
		lastProviderName = creds.ProviderName
		lastModel = creds.Model
		lastEffort = creds.Effort
		if err == nil {
			var completeErr error
			if anyReconciled {
				completeErr = inv.reports.CompletePreservingUsage(job.reportID, sessionID, creds.ProviderName, creds.Model, creds.Effort, md)
			} else {
				completeErr = inv.reports.Complete(job.reportID, sessionID, creds.ProviderName, creds.Model, creds.Effort, md, totalInTok, totalOutTok, totalCostUSD)
			}
			if completeErr != nil {
				logger.Error("分诊报告落库失败: " + completeErr.Error())
				return
			}
			logger.Info(fmt.Sprintf("告警分诊完成: %s（provider=%s model=%s）", job.alert.Labels["alertname"], creds.ProviderName, creds.Model))
			if r := inv.reports.Get(job.reportID); r != nil {
				inv.pushReport(r)
			}
			return
		}
		lastErr = err
		logger.Warn(fmt.Sprintf("分诊尝试失败（provider=%s），按降级链继续: %v", creds.ProviderName, err))
	}
	if lastErr == nil {
		lastErr = errString("凭据链为空")
	}
	if anyReconciled {
		_ = inv.reports.FailPreservingUsage(job.reportID, lastErr.Error(), lastSessionID, lastProviderName, lastModel, lastEffort)
	} else {
		_ = inv.reports.FailWithUsage(job.reportID, lastErr.Error(), lastSessionID, lastProviderName, lastModel, lastEffort, totalInTok, totalOutTok, totalCostUSD)
	}
	// 若首轮/途中模型已自动执行或触发了受控自愈（executed/failed），随后整条降级链耗尽导致报告最终失败，仍须补发执行回执确保管理员知情
	if r := inv.reports.Get(job.reportID); r != nil {
		for i := len(r.RemediationActions) - 1; i >= 0; i-- {
			act := r.RemediationActions[i]
			if act.Status == RemediationStatusExecuted || act.Status == RemediationStatusFailed {
				inv.pushRemediationReceipt(r, &act)
				break
			}
		}
	}
}

// runOnce 用单个凭据跑一轮分诊对话：构造分诊请求后走包级共享的无人值守对话核心
func (inv *AgentInvestigator) runOnce(job investigateJob, creds *AgentCredentials, effMode, runTok string) (md, sessionID string, inputTokens, outputTokens int64, costUSD float64, err error) {
	md, sessionID, u, err := inv.runOnceWithUsage(job, creds, effMode, runTok)
	return md, sessionID, u.totalInputTokens(), u.OutputTokens, u.CostUSD, err
}

func (inv *AgentInvestigator) runOnceWithUsage(job investigateJob, creds *AgentCredentials, effMode, runTok string) (md, sessionID string, usage unattendedChatUsage, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), investigateRunTimeout)
	defer cancel()
	if inv.reports != nil && strings.TrimSpace(job.reportID) != "" {
		ctx = WithExtraUsageReconcilerErr(ctx, NewReportUsageReconcilerErr(inv.reports, job.reportID))
		ctx = WithUsageReconcileTarget(ctx, store.AgentUsageTargetReport, job.reportID)
	}

	a := job.alert
	startsAt := a.StartsAt
	if startsAt.IsZero() {
		startsAt = time.Now()
	}

	targetCluster := resolveRemediationTargetCluster(a.Labels)
	targetNS := strings.TrimSpace(a.Labels["namespace"])
	var sessID string
	if inv.agent != nil && inv.agent.Sessions != nil {
		alertTitle := strings.TrimSpace(a.Labels["alertname"])
		if alertTitle != "" {
			alertTitle = "告警分诊：" + alertTitle
		} else {
			alertTitle = "告警分诊"
		}
		if sess := inv.agent.Sessions.CreateWithMeta(
			"system:investigate",
			alertTitle,
			AgentSessionKindInvestigate,
			targetCluster,
			targetNS,
			job.reportID,
			creds.ProviderID,
			creds.ProviderName,
			creds.Model,
			creds.Effort,
		); sess != nil {
			sessID = sess.ID
		}
	}

	req := &AgentChatRequest{
		SessionID:           sessID,
		Message:             buildInvestigateMessage(a, startsAt, effMode),
		ProviderID:          creds.ProviderID,
		ModelID:             creds.Model,
		Effort:              creds.Effort,
		PermissionMode:      agentUnattendedPermissionMode,
		Kind:                AgentSessionKindInvestigate,
		RemediationRunToken: runTok,
		OwnerUserID:         "system:investigate",
		SourceCluster:       targetCluster,
		SourceNamespace:     targetNS,
		SourceRef:           job.reportID,
		ExecutionScope:      buildSystemExecutionScope(AgentSessionKindInvestigate, targetCluster),
		Context: &AgentChatContext{
			Cluster:   targetCluster,
			Namespace: a.Labels["namespace"],
			Alert: map[string]any{
				"alertname":   a.Labels["alertname"],
				"severity":    a.Labels["severity"],
				"status":      "firing",
				"labels":      kvClone(a.Labels),
				"annotations": kvClone(a.Annotations),
				"starts_at":   startsAt.UTC().Format(time.RFC3339),
			},
		},
	}
	return runUnattendedChatWithUsage(ctx, inv.chatFn, inv.confirmFn, req)
}

// buildInvestigateMessage 预填分诊指令（配合 skills/alert-triage 手册）。
// 首行同时用作会话标题（会话 store 截前 50 字符），保持短而可读。
func buildInvestigateMessage(a template.Alert, startsAt time.Time, remediationMode string) string {
	ann := a.Annotations
	target := strings.TrimSpace(strings.Join([]string{a.Labels["namespace"], a.Labels["instance"], a.Labels["path"]}, " "))
	if target == "" {
		target = "—"
	}
	var extraCtx strings.Builder
	for _, kv := range [][2]string{
		{"alert_type", a.Labels["alert_type"]},
		{"service", firstNonEmpty(a.Labels["service"], ann["service"])},
		{"path", a.Labels["path"]},
		{"interface_url", ann["interface_url"]},
		{"entrances", ann["entrances"]},
		{"release_summary", ann["release_summary"]},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			extraCtx.WriteString(fmt.Sprintf("\n- %s：%s", kv[0], v))
		}
	}
	remediationRule := "4. 全程只读，不要执行任何写操作。"
	if remediationMode == RemediationModeApproval || remediationMode == RemediationModeAuto {
		modeHint := "当前处于「拟定待批」模式：调用后将生成待批动作卡交由值班人员审批，不会直接改动集群。"
		if remediationMode == RemediationModeAuto {
			modeHint = "当前处于「受控自愈」模式：L1（单 Pod 重建 / Deployment 滚动重启）经策略与熔断检查通过后将自动执行并完成 45s 就绪复核；L2（扩容 / 回滚）或触发熔断将转为待批动作卡。"
		}
		remediationRule = fmt.Sprintf(`4. 受控自愈边界：%s
   - 先用只读工具查清根因；若根因属外部依赖故障、客户端 4xx、已知噪声或证据不足，严禁调用任何 remediate_* 工具；
   - 仅当根因证据确凿且高度匹配以下场景之一时，最多调用 1 次最匹配的工具：
     * remediate_delete_pod（L1，单副本异常卡死/探针持续失败）
     * remediate_rollout_restart（L1，无状态 Deployment 需平滑轮换副本）
     * remediate_scale_deployment（L2，高并发积压需受限扩容，单次最多 +2）
     * remediate_rollback_deployment（L2，近期发版引入严重回归需回滚至上一版本）
   - 严禁尝试绕过命名空间白名单、KubeZhiwei 自保护或 StatefulSet/PVC 硬限制；若工具返回执行结果或待批预案，请在报告中如实汇总。`, modeHint)
	}
	return fmt.Sprintf(`告警分诊：%s（%s，%s）

请先通过 Skill 工具加载 alert-triage 手册，再按分流加载对应专项诊断手册，对这条 firing 告警做根因闭环分析。
- severity=%s
- 开始时间：%s%s
- 摘要：%s
- 描述：%s

要求：
1. 按告警类型切入：K8s 负载告警先调 get_alert_context；网关/SLA 告警优先用 get_sla_error_details 看状态码分布、Referer、UA 与客户端 IP 样本，并用 list_active_alerts 核对同时间窗伴随告警；
2. 禁止停留在表象即标「不确定」：必须按 five whys 提出假说并用只读工具穷尽证伪，包括但不限于——去掉 keyword 限制按同一客户端/IP/时间窗做前后 ±30s 上下文关联 query_logs（捕获降级调用链）、用 http_probe_readonly(search=...) 核验告警 Referer 指向的静态页面/JS 配置、用 get_k8s_resource 核验 Ingress/Service/Deployment（含 ReplicaSet 变更）/ConfigMap、用 get_pod_logs_k8s(previous=true) 抓崩溃前日志、用 get_inspection_snapshot(domains=["sla_apm"]) 或 list_hosts/probe_host 核查拓扑与节点；若仅因权限或工具边界无法核验，必须明确区分为「受限未验证」并给出进入「深入追问」后待核查的精确 URL/资源/命令；
3. 排查调用工具期间不要输出过渡旁白（如「我正在核对…」「下一步核对…」），仅在证据收敛后一次性输出结构清晰的正式 Markdown 报告；报告包含：结论（区分「已确认事实」「推断」「受限未验证」）、影响面（单 Pod/单服务/全集群/具体入口）、处置建议（止血在前、长期修复在后，按风险从低到高）；
%s`,
		a.Labels["alertname"], a.Labels["severity"], target,
		a.Labels["severity"],
		startsAt.Format("2006-01-02 15:04:05"),
		extraCtx.String(),
		ann["summary"], ann["description"],
		remediationRule)
}

// pushReport 报告完成后自动扇出到企微/钉钉/飞书全部地址；发送失败只记日志，不影响报告状态
func (inv *AgentInvestigator) pushReport(r *AlertReport) {
	for _, channel := range []string{"wechat", "dingtalk", "feishu"} {
		results, err := inv.PushReport(r, channel)
		if err != nil {
			continue
		}
		for _, res := range results {
			if !res.OK {
				logger.Error("分诊报告" + channel + " 推送失败(" + res.URL + "): " + res.Error)
			}
		}
	}
}

// PushResult 单地址推送结果（URL 已掩码，不含 key/token）
type PushResult struct {
	URL   string `json:"url"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// fanoutPushResults 向渠道全部地址投递，并对失败错误进行 Webhook 凭证脱敏
func fanoutPushResults(urls []string, send func(webhookURL string) error) []PushResult {
	results := make([]PushResult, 0, len(urls))
	for _, u := range urls {
		res := PushResult{URL: MaskWebhookURL(u)}
		if err := send(u); err != nil {
			res.Error = sanitizeWeComNotifyError(err, []WeComTarget{{URL: u}})
		} else {
			res.OK = true
		}
		results = append(results, res)
	}
	return results
}

// PushReport 把报告推送到指定渠道的全部地址（配置文件 + 平台添加）；无地址时返回空切片
func (inv *AgentInvestigator) PushReport(r *AlertReport, channel string) ([]PushResult, error) {
	if r == nil {
		return nil, errString("报告不存在")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := inv.agent.verifyReportDelivery(ctx, r.SessionID, "", "unattended_report", r.ReportMD); err != nil {
		return nil, err
	}
	switch channel {
	case "wechat", "dingtalk", "feishu":
	default:
		return nil, errString("报告推送暂不支持渠道: " + channel)
	}
	var urls []string
	if inv.channels != nil {
		urls = inv.channels()[channel]
	}
	if len(urls) == 0 {
		return []PushResult{}, nil
	}

	consoleURL := ""
	if inv.agent != nil && inv.agent.Providers != nil {
		consoleURL = inv.agent.Providers.Settings().Remediation.ExternalConsoleURL
	}
	if channel == "wechat" {
		pdfCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		pdfBytes, filename, pdfErr := inv.ExportReportPDF(pdfCtx, r, true)
		if pdfErr == nil && inv.sendWeComPDFFn != nil {
			cardMd := formatPendingRemediationWeComNotice(r, consoleURL)
			return fanoutPushResults(urls, func(u string) error {
				return inv.sendWeComPDFFn(pdfCtx, u, filename, pdfBytes, cardMd)
			}), nil
		}
		if pdfErr != nil {
			logger.Warn("分诊报告 PDF 渲染失败，回退企微文本推送: " + pdfErr.Error())
		}
	}

	msg, err := reportChannelMessage(channel, r, consoleURL)
	if err != nil {
		return nil, err
	}
	return fanoutPushResults(urls, func(u string) error {
		return inv.sendFn(channel, u, msg)
	}), nil
}

// reportChannelMessage 按渠道格式化报告推送消息
func reportChannelMessage(channel string, r *AlertReport, consoleURL string) (interface{}, error) {
	switch channel {
	case "wechat":
		return WeChatMessage{MsgType: "markdown", Markdown: MarkdownMessage{Content: formatInvestigateWeComWithURL(r, consoleURL)}}, nil
	case "dingtalk":
		return DingTalkMessage{
			MsgType:  "markdown",
			Markdown: DingTalkMarkdown{Title: "[AI 分诊] " + r.AlertName, Text: formatInvestigateDingTalkWithURL(r, consoleURL)},
		}, nil
	case "feishu":
		return FeishuMessage{
			MsgType: "text",
			Content: FeishuContent{Text: formatInvestigateFeishuWithURL(r, consoleURL)},
		}, nil
	default:
		return nil, errString("报告推送暂不支持渠道: " + channel)
	}
}

// reportTarget 报告对象描述（namespace instance path）
func reportTarget(labels map[string]string) string {
	target := strings.Join([]string{labels["namespace"], labels["instance"], labels["path"]}, " ")
	if strings.TrimSpace(target) == "" {
		return "—"
	}
	return target
}

func formatRemediationNoticeLine(r *AlertReport) string {
	if r == nil || len(r.RemediationActions) == 0 {
		return ""
	}
	act := r.RemediationActions[len(r.RemediationActions)-1]
	switch act.Status {
	case RemediationStatusExecuted:
		ver := "已下发"
		if act.Verification != nil {
			if act.Verification.Passed {
				ver = "45s 复核通过（" + act.Verification.Detail + "）"
			} else {
				ver = "45s 复核待观察（" + act.Verification.Detail + "）"
			}
		}
		return fmt.Sprintf("🛠️ 受控自愈：已自动执行「%s」｜%s", act.Summary, ver)
	case RemediationStatusPending:
		extra := ""
		if act.DegradedReason != "" {
			extra = "；" + act.DegradedReason
		}
		return fmt.Sprintf("⏳ 自愈预案：已生成待批动作「%s」（2h 内有效，告警恢复自动失效%s）", act.Summary, extra)
	case RemediationStatusFailed:
		return fmt.Sprintf("⚠️ 自愈失败：「%s」执行异常：%s", act.Summary, act.Error)
	default:
		return ""
	}
}

// formatInvestigateDingTalk 钉钉 markdown 文案（不支持 font 颜色标签）
func formatInvestigateDingTalk(r *AlertReport) string {
	return formatInvestigateDingTalkWithURL(r, "")
}

func formatInvestigateDingTalkWithURL(r *AlertReport, consoleURL string) string {
	remLine := formatRemediationNoticeLine(r)
	if remLine != "" {
		remLine = "\n\n" + remLine
	}
	tail := "完整报告与深入追问请前往控制台「告警中心 → AI 分诊」。"
	if link := buildConsoleReportURL(consoleURL, r.ID); link != "" {
		tail = fmt.Sprintf("[前往控制台查看报告 / 审批自愈](%s)", link)
	}
	return fmt.Sprintf(`**[AI 分诊] %s**

- 严重度：%s
- 对象：%s
- 开始时间：%s

%s%s

%s`,
		r.AlertName, r.Severity, reportTarget(r.Labels), r.StartsAt, reportSummary(r.ReportMD, 500), remLine, tail)
}

func formatInvestigateFeishuWithURL(r *AlertReport, consoleURL string) string {
	remLine := formatRemediationNoticeLine(r)
	if remLine != "" {
		remLine = "\n\n" + remLine
	}
	tail := "完整报告与深入追问请前往控制台「告警中心 → AI 分诊」。"
	if link := buildConsoleReportURL(consoleURL, r.ID); link != "" {
		tail = "控制台查看与审批链接：" + link
	}
	return fmt.Sprintf(`[AI 分诊] %s
严重度：%s
对象：%s
开始时间：%s

%s%s

%s`,
		r.AlertName, r.Severity, reportTarget(r.Labels), r.StartsAt, reportSummary(r.ReportMD, 500), remLine, tail)
}

// formatInvestigateWeCom 企微 markdown 文案：元信息 + 结论摘要 + 控制台指引
func formatInvestigateWeCom(r *AlertReport) string {
	return formatInvestigateWeComWithURL(r, "")
}

func formatInvestigateWeComWithURL(r *AlertReport, consoleURL string) string {
	remLine := formatRemediationNoticeLine(r)
	if remLine != "" {
		remLine = "\n> " + remLine
	}
	tail := "完整报告与深入追问请前往控制台「告警中心 → AI 分诊」。"
	if link := buildConsoleReportURL(consoleURL, r.ID); link != "" {
		tail = fmt.Sprintf("[前往控制台查看报告 / 审批自愈](%s)", link)
	}
	return fmt.Sprintf(`**[AI 分诊] %s**
> 严重度：<font color="%s">%s</font>
> 对象：%s
> 开始时间：%s%s

%s

%s`,
		r.AlertName, weComSeverityColor(r.Severity), r.Severity, reportTarget(r.Labels), r.StartsAt, remLine, reportSummary(r.ReportMD, 500), tail)
}

// weComSeverityColor 企微 markdown 支持的字体颜色
func weComSeverityColor(sev string) string {
	switch sev {
	case "critical":
		return "warning" // 企微红色
	case "warning":
		return "comment" // 企微灰色偏黄不可选，用 comment
	default:
		return "info" // 企微绿色
	}
}

// reportSummary 提取报告摘要：跳过 # 标题、【小节】标记与围栏代码块（含未闭合尾部代码块），按行累积正文至 maxRunes 截断
func reportSummary(md string, maxRunes int) string {
	var parts []string
	total := 0
	inFence := false
	fenceLen := 0
	for _, ln := range strings.Split(md, "\n") {
		t := strings.TrimSpace(ln)
		if !inFence {
			if n := countLeadingBackticks(t); n >= 3 && !strings.Contains(t[n:], "`") {
				inFence = true
				fenceLen = n
				continue
			}
		} else {
			if n := countLeadingBackticks(t); n >= fenceLen && strings.TrimSpace(t[n:]) == "" {
				inFence = false
				fenceLen = 0
			}
			continue
		}
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		// 跳过「【结论】」式小节标记（无正文的短行）
		if strings.HasPrefix(t, "【") && strings.HasSuffix(t, "】") && len([]rune(t)) <= 12 {
			continue
		}
		parts = append(parts, t)
		total += len([]rune(t))
		if total >= maxRunes {
			break
		}
	}
	s := strings.Join(parts, " ")
	if s == "" {
		return "（报告为空）"
	}
	rs := []rune(s)
	if len(rs) > maxRunes {
		s = string(rs[:maxRunes]) + "…"
	}
	return s
}

func countLeadingBackticks(s string) int {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return n
}
