package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 告警 AI 分诊报告的 JSON 文件持久化 =====
// 沿用 agent_provider_store 的原子写先例（tmp + rename）。报告不含密钥，但保持 0600 一致。

// 分诊报告状态
const (
	AlertReportRunning = "running"
	AlertReportDone    = "done"
	AlertReportFailed  = "failed"
)

// 受控自愈动作状态与待批过期时间
const (
	RemediationPendingTTL = 2 * time.Hour

	RemediationStatusPending   = "pending_approval"
	RemediationStatusExecuting = "executing"
	RemediationStatusExecuted  = "executed"
	RemediationStatusFailed    = "failed"
	RemediationStatusRejected  = "rejected"
	RemediationStatusExpired   = "expired"

	RemediationTriggerAuto          = "auto"
	RemediationTriggerHumanApproved = "human_approved"

	autoRemediationLogRetention = 25 * time.Hour
)

// RemediationVerification 45 秒就绪复核结果
type RemediationVerification struct {
	Passed     bool   `json:"passed"`
	Detail     string `json:"detail"`
	CheckedAt  string `json:"checked_at"`
	DurationMs int64  `json:"duration_ms"`
}

// RemediationAction 一次告警分诊触发的受控自愈动作（或人工待批动作卡）
type RemediationAction struct {
	ID             string                   `json:"id"`
	Tool           string                   `json:"tool"`
	RiskTier       string                   `json:"risk_tier"` // "L1" | "L2"
	Namespace      string                   `json:"namespace"`
	TargetKind     string                   `json:"target_kind"` // "Pod" | "Deployment"
	TargetName     string                   `json:"target_name"`
	OwnerWorkload  string                   `json:"owner_workload,omitempty"` // 如 "Deployment/order-svc" 或 "DaemonSet/agent"
	Summary        string                   `json:"summary"`
	Reason         string                   `json:"reason"`
	FromReplicas   *int32                   `json:"from_replicas,omitempty"`
	ToReplicas     *int32                   `json:"to_replicas,omitempty"`
	FromImage      string                   `json:"from_image,omitempty"`
	ToImage        string                   `json:"to_image,omitempty"`
	TargetRevision int64                    `json:"target_revision,omitempty"`
	Status         string                   `json:"status"`
	TriggerSource  string                   `json:"trigger_source,omitempty"` // "auto" | "human_approved"
	DegradedReason string                   `json:"degraded_reason,omitempty"`
	Error          string                   `json:"error,omitempty"`
	Verification   *RemediationVerification `json:"verification,omitempty"`
	CreatedAt      string                   `json:"created_at"`
	ExpiresAt      string                   `json:"expires_at,omitempty"`
	DecidedAt      string                   `json:"decided_at,omitempty"`
	RejectReason   string                   `json:"reject_reason,omitempty"`
}

// RemediationSummary 报告列表中展示的自愈摘要（由最新一条动作投影）
type RemediationSummary struct {
	ActionID  string `json:"action_id"`
	Status    string `json:"status"`
	RiskTier  string `json:"risk_tier"`
	Summary   string `json:"summary"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// alertReportMaxKeep 报告容量上限，超出淘汰最旧
const alertReportMaxKeep = 500

// AlertReportMaxKeep 报告容量上限（API 展示用）
const AlertReportMaxKeep = alertReportMaxKeep

// AlertReport 一条告警一次 firing 的分诊报告；键 = Fingerprint + StartsAt（UTC RFC3339 归一）
type AlertReport struct {
	ID           string            `json:"id"`
	Fingerprint  string            `json:"fingerprint"`
	StartsAt     string            `json:"starts_at"`
	AlertName    string            `json:"alertname"`
	Severity     string            `json:"severity"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	Status       string            `json:"status"` // running / done / failed
	ReportMD     string            `json:"report_md,omitempty"`
	SessionID    string            `json:"session_id,omitempty"`
	ProviderName string            `json:"provider_name,omitempty"`
	Model        string            `json:"model,omitempty"`
	Effort       string            `json:"effort,omitempty"`
	InputTokens  int64             `json:"input_tokens,omitempty"`
	OutputTokens int64             `json:"output_tokens,omitempty"`
	CostUSD      float64           `json:"cost_usd,omitempty"`
	Error        string            `json:"error,omitempty"`
	CreatedAt    string            `json:"created_at"`
	FinishedAt   string            `json:"finished_at,omitempty"`
	// Occurrences 同名告警发生次数（含首发；冷却窗内被挡的触发在最近一份同名报告上累加）
	Occurrences int `json:"occurrences"`
	// LastOccurAt 最近一次发生时间（RFC3339）
	LastOccurAt string `json:"last_occur_at,omitempty"`
	// ResolvedAt 告警恢复时间（RFC3339）；空 = 仍 firing 或未收到 resolved
	ResolvedAt string `json:"resolved_at,omitempty"`
	// FollowUps 「深入追问」轮次结论（每轮截取前 followUpMaxRunes 字符；仅详情返回，列表给 FollowUpCount）
	FollowUps []FollowUp `json:"follow_ups,omitempty"`
	// FollowUpCount 跟进记录条数（仅 List 摘要填充）
	FollowUpCount int `json:"follow_up_count,omitempty"`
	// RemediationActions 受控自愈动作（或待批动作卡；列表剥离明细只留 RemediationSummary）
	RemediationActions []RemediationAction `json:"remediation_actions,omitempty"`
	// RemediationSummary 最新自愈动作的投影摘要（含惰性过期态）
	RemediationSummary *RemediationSummary `json:"remediation_summary,omitempty"`
	// OwnerPod / HeartbeatAt 执行副本标识与心跳时间（用于 HA 安全僵尸回收）
	OwnerPod    string     `json:"owner_pod,omitempty"`
	HeartbeatAt *time.Time `json:"heartbeat_at,omitempty"`
}

// FollowUp 一轮「深入追问」的结论
type FollowUp struct {
	Ts   string `json:"ts"`
	Text string `json:"text"`
}

const (
	// followUpMaxRunes 单条跟进记录最大字符数
	followUpMaxRunes = 2000
	// followUpMaxKeep 跟进记录保留条数上限，超出淘汰最旧
	followUpMaxKeep = 20
)

// NormalizeAlertStartsAt 把告警 starts_at 归一为 UTC RFC3339，作为报告键的一部分；
// 解析失败时返回原串（兜底，不阻断）
func NormalizeAlertStartsAt(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return s
}

// agentAlertReportFile 持久化文件结构
// AutoRemediationLogEntry 独立持久化的 L1 自动自愈执行日志（不受报告删除、重建或上限裁剪影响）
type AutoRemediationLogEntry struct {
	OwnerKey   string `json:"owner_key"`
	ExecutedAt string `json:"executed_at"`
}

type agentAlertReportFile struct {
	Reports          []*AlertReport            `json:"reports"`
	AutoExecutionLog []AutoRemediationLogEntry `json:"auto_execution_log,omitempty"`
}

// AgentAlertReportStore 分诊报告存储（线程安全；列表新→旧）
type AgentAlertReportStore struct {
	filePath    string
	mu          sync.RWMutex
	reports        []*AlertReport // 新→旧
	autoExecLog    []AutoRemediationLogEntry
	lateReconciled map[string]struct{}
}

// NewAgentAlertReportStore 加载或创建 store；HA 模式直连 MySQL，文件损坏时备份为 .corrupt-<ts> 并从空启动
func NewAgentAlertReportStore(filePath string) (*AgentAlertReportStore, error) {
	s := &AgentAlertReportStore{filePath: filePath}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		return s, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("读取分诊报告文件失败: %w", err)
	}
	if len(raw) == 0 {
		return s, nil
	}
	var f agentAlertReportFile
	if err := json.Unmarshal(raw, &f); err != nil {
		backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(filePath, backup); rerr != nil {
			return nil, fmt.Errorf("分诊报告文件损坏且备份失败: %w（原始错误: %v）", rerr, err)
		}
		logger.Error("分诊报告文件损坏，已备份到 " + backup + " 并从空启动")
		return s, nil
	}
	s.reports = f.Reports
	now := time.Now()
	if len(f.AutoExecutionLog) > 0 {
		s.autoExecLog = f.AutoExecutionLog
		s.pruneAutoExecLogLocked(now)
	} else {
		s.backfillAutoExecLogLocked(now)
	}
	return s, nil
}

func (s *AgentAlertReportStore) pruneAutoExecLogLocked(now time.Time) {
	if len(s.autoExecLog) == 0 {
		return
	}
	cutoff := now.Add(-autoRemediationLogRetention)
	kept := s.autoExecLog[:0]
	for _, entry := range s.autoExecLog {
		if t, err := time.Parse(time.RFC3339, entry.ExecutedAt); err == nil && !t.Before(cutoff) {
			kept = append(kept, entry)
		}
	}
	s.autoExecLog = kept
}

func (s *AgentAlertReportStore) backfillAutoExecLogLocked(now time.Time) {
	cutoff := now.Add(-autoRemediationLogRetention)
	for _, r := range s.reports {
		for _, a := range r.RemediationActions {
			if a.TriggerSource != RemediationTriggerAuto {
				continue
			}
			if a.Status != RemediationStatusExecuted && a.Status != RemediationStatusFailed {
				continue
			}
			tsStr := a.DecidedAt
			if tsStr == "" {
				tsStr = a.CreatedAt
			}
			t, err := time.Parse(time.RFC3339, tsStr)
			if err != nil || t.Before(cutoff) {
				continue
			}
			s.autoExecLog = append(s.autoExecLog, AutoRemediationLogEntry{
				OwnerKey:   a.Namespace + "/" + a.OwnerWorkload,
				ExecutedAt: t.UTC().Format(time.RFC3339),
			})
		}
	}
}

// saveLocked 原子落盘（调用方须持写锁）
func (s *AgentAlertReportStore) saveLocked() error {
	s.pruneAutoExecLogLocked(time.Now())
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(agentAlertReportFile{
		Reports:          s.reports,
		AutoExecutionLog: s.autoExecLog,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return os.Rename(tmp, s.filePath)
}

// findLocked 按键定位报告下标（未找到返回 -1）
func (s *AgentAlertReportStore) findLocked(fingerprint, startsAt string) int {
	for i, r := range s.reports {
		if r.Fingerprint == fingerprint && r.StartsAt == startsAt {
			return i
		}
	}
	return -1
}

func effectiveRemediationStatus(a RemediationAction, resolvedAt string, now time.Time) string {
	if a.Status == RemediationStatusPending {
		if resolvedAt != "" {
			return RemediationStatusExpired
		}
		if a.ExpiresAt != "" {
			if exp, err := time.Parse(time.RFC3339, a.ExpiresAt); err == nil && now.After(exp) {
				return RemediationStatusExpired
			}
		}
	}
	return a.Status
}

func cloneRemediationAction(a RemediationAction) RemediationAction {
	if a.FromReplicas != nil {
		v := *a.FromReplicas
		a.FromReplicas = &v
	}
	if a.ToReplicas != nil {
		v := *a.ToReplicas
		a.ToReplicas = &v
	}
	if a.Verification != nil {
		v := *a.Verification
		a.Verification = &v
	}
	return a
}

func cloneAlertReport(r *AlertReport, now time.Time) *AlertReport {
	if r == nil {
		return nil
	}
	cp := *r
	if len(r.FollowUps) > 0 {
		cp.FollowUps = append([]FollowUp(nil), r.FollowUps...)
	}
	if len(r.RemediationActions) > 0 {
		cp.RemediationActions = make([]RemediationAction, len(r.RemediationActions))
		for i, a := range r.RemediationActions {
			a = cloneRemediationAction(a)
			a.Status = effectiveRemediationStatus(a, r.ResolvedAt, now)
			cp.RemediationActions[i] = a
		}
		last := cp.RemediationActions[len(cp.RemediationActions)-1]
		cp.RemediationSummary = &RemediationSummary{
			ActionID:  last.ID,
			Status:    last.Status,
			RiskTier:  last.RiskTier,
			Summary:   last.Summary,
			ExpiresAt: last.ExpiresAt,
		}
	} else {
		cp.RemediationSummary = nil
	}
	return &cp
}

// Start 创建（或重置为 running）一条报告。
// shouldRun=false 表示同键已有 running 任务，调用方无需重复执行（去重）。
func (s *AgentAlertReportStore) Start(fingerprint, startsAt, alertname, severity string, labels, annotations map[string]string) (r *AlertReport, shouldRun bool, err error) {
	startsAt = NormalizeAlertStartsAt(startsAt)
	nowT := time.Now().UTC()
	now := nowT.Format(time.RFC3339)
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		exRec, gErr := rt.Agent.GetReportByKey(ctx, fingerprint, startsAt)
		if gErr != nil && gErr != store.ErrNotFound {
			return nil, false, gErr
		}
		if gErr == nil && exRec != nil {
			ex := reportFromRecord(exRec)
			if ex.Status == AlertReportRunning || hasExecutingRemediation(ex) {
				return cloneAlertReport(ex, time.Now()), false, nil
			}
			ex.Status = AlertReportRunning
			ex.ReportMD = ""
			ex.Error = ""
			ex.SessionID = ""
			ex.CreatedAt = now
			ex.FinishedAt = ""
			ex.RemediationActions = nil
			ex.RemediationSummary = nil
			ex.OwnerPod = rt.PodName
			ex.HeartbeatAt = &nowT
			if uErr := rt.Agent.UpsertReport(ctx, reportToRecord(ex)); uErr != nil {
				return nil, false, uErr
			}
			return cloneAlertReport(ex, time.Now()), true, nil
		}
		nr := &AlertReport{
			ID:          "r-" + uuid.NewString()[:8],
			Fingerprint: fingerprint,
			StartsAt:    startsAt,
			AlertName:   alertname,
			Severity:    severity,
			Labels:      labels,
			Annotations: annotations,
			Status:      AlertReportRunning,
			CreatedAt:   now,
			Occurrences: 1,
			LastOccurAt: startsAt,
			OwnerPod:    rt.PodName,
			HeartbeatAt: &nowT,
		}
		if uErr := rt.Agent.UpsertReport(ctx, reportToRecord(nr)); uErr != nil {
			return nil, false, uErr
		}
		return cloneAlertReport(nr, time.Now()), true, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(fingerprint, startsAt); i >= 0 {
		ex := s.reports[i]
		if ex.Status == AlertReportRunning || hasExecutingRemediation(ex) {
			return cloneAlertReport(ex, time.Now()), false, nil
		}
		// 重新分析：重置为 running，清空上次结果与旧自愈动作
		ex.Status = AlertReportRunning
		ex.ReportMD = ""
		ex.Error = ""
		ex.SessionID = ""
		ex.CreatedAt = now
		ex.FinishedAt = ""
		ex.RemediationActions = nil
		ex.RemediationSummary = nil
		ex.HeartbeatAt = &nowT
		if err := s.saveLocked(); err != nil {
			return nil, false, err
		}
		return cloneAlertReport(ex, time.Now()), true, nil
	}
	nr := &AlertReport{
		ID:          "r-" + uuid.NewString()[:8],
		Fingerprint: fingerprint,
		StartsAt:    startsAt,
		AlertName:   alertname,
		Severity:    severity,
		Labels:      labels,
		Annotations: annotations,
		Status:      AlertReportRunning,
		CreatedAt:   now,
		Occurrences: 1,
		LastOccurAt: startsAt,
		HeartbeatAt: &nowT,
	}
	s.reports = append([]*AlertReport{nr}, s.reports...)
	if len(s.reports) > alertReportMaxKeep {
		s.reports = s.reports[:alertReportMaxKeep]
	}
	if err := s.saveLocked(); err != nil {
		return nil, false, err
	}
	return cloneAlertReport(nr, time.Now()), true, nil
}

// Complete 标记完成并写入结论文本与用量
func (s *AgentAlertReportStore) Complete(id, sessionID, providerName, model, effort, reportMD string, inputTokens, outputTokens int64, costUSD float64) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReport(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return errString("分诊报告不存在: " + id)
			}
			return err
		}
		r := reportFromRecord(rec)
		r.Status = AlertReportDone
		r.ReportMD = reportMD
		r.SessionID = sessionID
		r.ProviderName = providerName
		r.Model = model
		r.Effort = effort
		r.InputTokens = inputTokens
		r.OutputTokens = outputTokens
		r.CostUSD = costUSD
		r.Error = ""
		r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		return rt.Agent.UpsertReport(ctx, reportToRecord(r))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.ID != id {
			continue
		}
		r.Status = AlertReportDone
		r.ReportMD = reportMD
		r.SessionID = sessionID
		r.ProviderName = providerName
		r.Model = model
		r.Effort = effort
		r.InputTokens = inputTokens
		r.OutputTokens = outputTokens
		r.CostUSD = costUSD
		r.Error = ""
		r.FinishedAt = time.Now().Format(time.RFC3339)
		return s.saveLocked()
	}
	return errString("分诊报告不存在: " + id)
}

// Fail 标记失败
func (s *AgentAlertReportStore) Fail(id, errMsg string) error {
	return s.FailWithUsage(id, errMsg, "", "", "", "", 0, 0, 0)
}

// FailWithUsage 标记失败并持久化失败/降级重试期间已累计的 Token 与 USD 费用。
func (s *AgentAlertReportStore) FailWithUsage(id, errMsg, sessionID, providerName, model, effort string, inputTokens, outputTokens int64, costUSD float64) error {
	applyUsage := func(r *AlertReport) {
		r.Status = AlertReportFailed
		r.Error = errMsg
		if sessionID != "" {
			r.SessionID = sessionID
		}
		if providerName != "" {
			r.ProviderName = providerName
		}
		if model != "" {
			r.Model = model
		}
		if effort != "" {
			r.Effort = effort
		}
		if inputTokens > 0 || outputTokens > 0 || costUSD > 0 {
			r.InputTokens = inputTokens
			r.OutputTokens = outputTokens
			r.CostUSD = costUSD
		}
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReport(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return errString("分诊报告不存在: " + id)
			}
			return err
		}
		r := reportFromRecord(rec)
		applyUsage(r)
		r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		return rt.Agent.UpsertReport(ctx, reportToRecord(r))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.ID != id {
			continue
		}
		applyUsage(r)
		r.FinishedAt = time.Now().Format(time.RFC3339)
		return s.saveLocked()
	}
	return errString("分诊报告不存在: " + id)
}

// AddOccurrence 在最近一份同名报告上累加发生次数（同名冷却窗内被挡的触发用）；
// 列表即新→旧顺序，首个同名命中即最新；无同名报告时静默返回
func (s *AgentAlertReportStore) AddOccurrence(alertname, startsAt string) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetLatestReportByAlertName(ctx, alertname)
		if err != nil {
			if err != store.ErrNotFound {
				logger.Error("查询 MySQL 最新同名告警报告失败: " + err.Error())
			}
			return
		}
		if uErr := rt.Agent.IncrementReportOccurrence(ctx, rec.ID, NormalizeAlertStartsAt(startsAt)); uErr != nil {
			logger.Error("累加 MySQL 告警发生次数失败: " + uErr.Error())
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.AlertName != alertname {
			continue
		}
		r.Occurrences++
		r.LastOccurAt = NormalizeAlertStartsAt(startsAt)
		if err := s.saveLocked(); err != nil {
			logger.Error("累加告警发生次数落盘失败: " + err.Error())
		}
		return
	}
}

// MarkResolved 按告警键（fingerprint+startsAt）标记恢复时间；已标记过的幂等跳过，键不符静默返回
func (s *AgentAlertReportStore) MarkResolved(fingerprint, startsAt, endsAt string) {
	startsAt = NormalizeAlertStartsAt(startsAt)
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReportByKey(ctx, fingerprint, startsAt)
		if err != nil || rec == nil || rec.ResolvedAt != "" {
			return
		}
		if _, uErr := rt.Agent.UpdateReportTx(ctx, rec.ID, func(txRec *store.AgentAlertReportRecord) error {
			if txRec.ResolvedAt != "" {
				return nil
			}
			txRec.ResolvedAt = endsAt
			return nil
		}); uErr != nil {
			logger.Error("标记 MySQL 报告已恢复失败: " + uErr.Error())
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(fingerprint, startsAt); i >= 0 && s.reports[i].ResolvedAt == "" {
		s.reports[i].ResolvedAt = endsAt
		if err := s.saveLocked(); err != nil {
			logger.Error("标记报告已恢复落盘失败: " + err.Error())
		}
	}
}

// AddFollowUp 把一轮「深入追问」的结论按 SessionID 追加到关联报告；
// 无匹配报告（如首轮分诊 done 时报告尚未写 session_id）返回 false
func (s *AgentAlertReportStore) AddFollowUp(sessionID, text string) bool {
	text = strings.TrimSpace(text)
	if sessionID == "" || text == "" {
		return false
	}
	rs := []rune(text)
	if len(rs) > followUpMaxRunes {
		text = string(rs[:followUpMaxRunes]) + "…"
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReportBySessionID(ctx, sessionID)
		if err != nil || rec == nil {
			return false
		}
		if _, uErr := rt.Agent.UpdateReportTx(ctx, rec.ID, func(txRec *store.AgentAlertReportRecord) error {
			txRec.FollowUps = append(txRec.FollowUps, store.AgentFollowUp{
				Ts:   time.Now().UTC().Format(time.RFC3339),
				Text: text,
			})
			if len(txRec.FollowUps) > followUpMaxKeep {
				txRec.FollowUps = txRec.FollowUps[len(txRec.FollowUps)-followUpMaxKeep:]
			}
			return nil
		}); uErr != nil {
			if uErr == store.ErrNotFound {
				return false
			}
			logger.Error("写入 MySQL 追问跟进记录失败: " + uErr.Error())
		}
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.SessionID != sessionID {
			continue
		}
		r.FollowUps = append(r.FollowUps, FollowUp{Ts: time.Now().Format(time.RFC3339), Text: text})
		if len(r.FollowUps) > followUpMaxKeep {
			r.FollowUps = r.FollowUps[len(r.FollowUps)-followUpMaxKeep:]
		}
		if err := s.saveLocked(); err != nil {
			logger.Error("写入追问跟进记录落盘失败: " + err.Error())
		}
		return true
	}
	return false
}

func projectAlertReportSummary(r *AlertReport, now time.Time) AlertReport {
	cp := cloneAlertReport(r, now)
	cp.ReportMD = ""
	if len(r.FollowUps) > 0 {
		cp.FollowUpCount = len(r.FollowUps)
	} else {
		cp.FollowUpCount = r.FollowUpCount
	}
	cp.FollowUps = nil
	cp.RemediationActions = nil
	return *cp
}

func listAlertReportSummariesFromPG(filter store.ReportSummaryFilter) []AlertReport {
	rt := GetHARuntime()
	if rt == nil || rt.Agent == nil {
		return []AlertReport{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	recs, err := rt.Agent.ListReportSummaries(ctx, filter)
	cancel()
	if err != nil {
		logger.Warn("读取 MySQL 分诊报告列表失败: " + err.Error())
		return []AlertReport{}
	}
	now := time.Now()
	out := make([]AlertReport, 0, len(recs))
	for i := range recs {
		out = append(out, projectAlertReportSummary(reportFromRecord(&recs[i]), now))
	}
	return out
}

// List 返回摘要列表（剥离 report_md、follow_ups 与动作明细正文，保留 remediation_summary），新→旧；status 空 = 全部；limit<=0 = 不限
func (s *AgentAlertReportStore) List(status string, limit int) []AlertReport {
	return s.ListForCluster(status, "", limit)
}

// ListForCluster 按可选状态与集群过滤返回摘要列表（HA 模式将 status/cluster/limit 下推至 PostgreSQL）。
func (s *AgentAlertReportStore) ListForCluster(status, cluster string, limit int) []AlertReport {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		filter := store.ReportSummaryFilter{
			Status: status,
			Limit:  limit,
		}
		if c := strings.TrimSpace(cluster); c != "" {
			norm := ResolveExplicitOrDefaultCluster(c)
			filter.Cluster = norm
			filter.IncludeEmptyCluster = SameRBACCluster(norm, ResolveExplicitOrDefaultCluster(""))
		}
		return listAlertReportSummariesFromPG(filter)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	reqCluster := strings.TrimSpace(cluster)
	out := make([]AlertReport, 0, len(s.reports))
	for _, r := range s.reports {
		if status != "" && r.Status != status {
			continue
		}
		if reqCluster != "" && !SameRBACCluster(ResolveAlertCluster(r.Labels), reqCluster) {
			continue
		}
		out = append(out, projectAlertReportSummary(r, now))
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// ListForAllowedClusters 按允许集群白名单与空集群策略过滤返回摘要列表（支持 PostgreSQL 下推与内存回退）。
func (s *AgentAlertReportStore) ListForAllowedClusters(status string, allowedClusters []string, includeEmpty bool, limit int) []AlertReport {
	allowedSet := make(map[string]struct{}, len(allowedClusters))
	cleanClusters := make([]string, 0, len(allowedClusters))
	for _, raw := range allowedClusters {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		norm := ResolveExplicitOrDefaultCluster(t)
		if _, ok := allowedSet[norm]; !ok {
			allowedSet[norm] = struct{}{}
			cleanClusters = append(cleanClusters, norm)
		}
	}
	if len(cleanClusters) == 0 && !includeEmpty {
		return []AlertReport{}
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		return listAlertReportSummariesFromPG(store.ReportSummaryFilter{
			Status:              status,
			RestrictClusters:    true,
			AllowedClusters:     cleanClusters,
			IncludeEmptyCluster: includeEmpty,
			Limit:               limit,
		})
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	out := make([]AlertReport, 0, len(s.reports))
	for _, r := range s.reports {
		if status != "" && r.Status != status {
			continue
		}
		rawCluster := ""
		if r.Labels != nil {
			rawCluster = strings.TrimSpace(r.Labels["cluster"])
		}
		if rawCluster == "" {
			if !includeEmpty {
				continue
			}
		} else {
			if _, ok := allowedSet[ResolveExplicitOrDefaultCluster(rawCluster)]; !ok {
				continue
			}
		}
		out = append(out, projectAlertReportSummary(r, now))
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Get 按 id 返回完整报告（含 report_md 与惰性过期投影后的自愈动作）；未找到返回 nil
func (s *AgentAlertReportStore) Get(id string) *AlertReport {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.Agent.GetReport(ctx, id)
		cancel()
		if err != nil || rec == nil {
			return nil
		}
		return cloneAlertReport(reportFromRecord(rec), time.Now())
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	for _, r := range s.reports {
		if r.ID == id {
			return cloneAlertReport(r, now)
		}
	}
	return nil
}

// Lookup 按告警键返回完整报告；startsAt 会先归一化再匹配；未找到返回 nil
func (s *AgentAlertReportStore) Lookup(fingerprint, startsAt string) *AlertReport {
	startsAt = NormalizeAlertStartsAt(startsAt)
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.Agent.GetReportByKey(ctx, fingerprint, startsAt)
		cancel()
		if err != nil || rec == nil {
			return nil
		}
		return cloneAlertReport(reportFromRecord(rec), time.Now())
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := s.findLocked(fingerprint, startsAt); i >= 0 {
		return cloneAlertReport(s.reports[i], time.Now())
	}
	return nil
}

// Delete 删除单条报告；running 状态或存在 executing 自愈动作时禁止删除（防止 45s 复核回写悬空）
func (s *AgentAlertReportStore) Delete(id string) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReport(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return errString("分诊报告不存在: " + id)
			}
			return err
		}
		r := reportFromRecord(rec)
		if r.Status == AlertReportRunning {
			return errString("报告正在分析中，不能删除")
		}
		if hasExecutingRemediation(r) {
			return errString("报告存在执行中的受控自愈动作，请等待就绪复核完成后再删除")
		}
		return rt.Agent.DeleteReport(ctx, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.reports {
		if r.ID != id {
			continue
		}
		if r.Status == AlertReportRunning {
			return errString("报告正在分析中，不能删除")
		}
		if hasExecutingRemediation(r) {
			return errString("报告存在执行中的受控自愈动作，请等待就绪复核完成后再删除")
		}
		s.reports = append(s.reports[:i], s.reports[i+1:]...)
		return s.saveLocked()
	}
	return errString("分诊报告不存在: " + id)
}

// DeleteByStatus 按状态批量删除（running 或含 executing 自愈动作永不可删）；status 空 = 删除全部非 running；返回删除条数
func (s *AgentAlertReportStore) DeleteByStatus(status string) int {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		n, err := rt.Agent.DeleteReportsByStatusSQL(ctx, status)
		if err != nil {
			logger.Error("批量删除 MySQL 分诊报告失败: " + err.Error())
			return 0
		}
		return int(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.reports[:0]
	removed := 0
	for _, r := range s.reports {
		if r.Status == AlertReportRunning || hasExecutingRemediation(r) || (status != "" && r.Status != status) {
			kept = append(kept, r)
			continue
		}
		removed++
	}
	if removed == 0 {
		return 0
	}
	s.reports = kept
	if err := s.saveLocked(); err != nil {
		logger.Error("批量删除分诊报告落盘失败: " + err.Error())
	}
	return removed
}

// SweepOlderThan 生命周期清扫：删除 finished_at 早于 cutoff 的终态报告（跳过 running 与含 executing 动作的报告）；返回清理条数
func (s *AgentAlertReportStore) SweepOlderThan(cutoff time.Time) int {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = rt.Agent.PruneRemediationExecBefore(ctx, time.Now().UTC().Add(-autoRemediationLogRetention))
		n, err := rt.Agent.SweepExpiredReportsSQL(ctx, cutoff)
		if err != nil {
			logger.Error("TTL 清扫 MySQL 分诊报告失败: " + err.Error())
			return 0
		}
		return int(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.reports[:0]
	removed := 0
	for _, r := range s.reports {
		if r.Status == AlertReportRunning || hasExecutingRemediation(r) {
			kept = append(kept, r)
			continue
		}
		// 终态时间解析失败的报告不参与 TTL（保守保留）
		t, err := time.Parse(time.RFC3339, r.FinishedAt)
		if err != nil || t.After(cutoff) {
			kept = append(kept, r)
			continue
		}
		removed++
	}
	if removed == 0 {
		return 0
	}
	s.reports = kept
	if err := s.saveLocked(); err != nil {
		logger.Error("TTL 清扫分诊报告落盘失败: " + err.Error())
	}
	return removed
}
