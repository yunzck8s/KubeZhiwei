package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/prometheus/alertmanager/template"
	"github.com/wonderivan/logger"
	"k8s.io/client-go/kubernetes"
)

const (
	remediationTokenRedisTTL   = 30 * time.Minute
	remediationLockTTL         = 2 * time.Minute
	remediationLockWaitTimeout = 5 * time.Second
	remediationRedisOpTimeout  = 2 * time.Second
)

type remediationRunState struct {
	reportID      string
	alert         template.Alert
	effectiveMode string // "approval" | "auto"
	actionUsed    atomic.Bool
	rejectCount   atomic.Int32
}

type haRemediationRunRecord struct {
	ReportID      string         `json:"report_id"`
	Alert         template.Alert `json:"alert"`
	EffectiveMode string         `json:"effective_mode"`
}

type remediationRunRegistry struct {
	mu   sync.Mutex
	runs map[string]*remediationRunState
}

func newRemediationRunRegistry() *remediationRunRegistry {
	return &remediationRunRegistry{runs: make(map[string]*remediationRunState)}
}

func remediationTokenUsedKey(tok string) string {
	return store.RedisKeyAgentRemediateToken(tok) + ":used"
}

func remediationTokenRejectsKey(tok string) string {
	return store.RedisKeyAgentRemediateToken(tok) + ":rejects"
}

func (reg *remediationRunRegistry) register(reportID string, alert template.Alert, effectiveMode string) (string, func()) {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)

	reg.mu.Lock()
	reg.runs[tok] = &remediationRunState{
		reportID:      reportID,
		alert:         alert,
		effectiveMode: effectiveMode,
	}
	reg.mu.Unlock()

	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		if payload, err := json.Marshal(haRemediationRunRecord{
			ReportID:      reportID,
			Alert:         alert,
			EffectiveMode: effectiveMode,
		}); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
			if err := rt.Redis.IssueTicket(ctx, store.RedisKeyAgentRemediateToken(tok), string(payload), remediationTokenRedisTTL); err != nil {
				logger.Warn("写入 Redis 自愈一次性令牌失败: " + err.Error())
			}
			cancel()
		}
	}

	cleanup := func() {
		reg.mu.Lock()
		delete(reg.runs, tok)
		reg.mu.Unlock()
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
			_, _ = rt.Redis.ConsumeTicket(ctx, store.RedisKeyAgentRemediateToken(tok))
			_ = rt.Redis.Client().Del(ctx, remediationTokenUsedKey(tok), remediationTokenRejectsKey(tok)).Err()
			cancel()
		}
	}
	return tok, cleanup
}

func (reg *remediationRunRegistry) lookup(token string) *remediationRunState {
	if token == "" {
		return nil
	}
	reg.mu.Lock()
	local := reg.runs[token]
	reg.mu.Unlock()
	if local != nil {
		return local
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
	defer cancel()
	raw, err := rt.Redis.Client().Get(ctx, store.RedisKeyAgentRemediateToken(token)).Result()
	if err != nil || raw == "" {
		return nil
	}
	var rec haRemediationRunRecord
	if json.Unmarshal([]byte(raw), &rec) != nil {
		return nil
	}
	st := &remediationRunState{
		reportID:      rec.ReportID,
		alert:         rec.Alert,
		effectiveMode: rec.EffectiveMode,
	}
	if exists, err := rt.Redis.Client().Exists(ctx, remediationTokenUsedKey(token)).Result(); err == nil && exists > 0 {
		st.actionUsed.Store(true)
	}
	if rejRaw, err := rt.Redis.Client().Get(ctx, remediationTokenRejectsKey(token)).Result(); err == nil {
		if n, perr := strconv.Atoi(rejRaw); perr == nil && n > 0 {
			st.rejectCount.Store(int32(n))
		}
	}
	return st
}

func (reg *remediationRunRegistry) isActionUsed(token string, run *remediationRunState) bool {
	if run != nil && run.actionUsed.Load() {
		return true
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || token == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
	exists, err := rt.Redis.Client().Exists(ctx, remediationTokenUsedKey(token)).Result()
	cancel()
	return err == nil && exists > 0
}

func (reg *remediationRunRegistry) rejectCount(token string, run *remediationRunState) int32 {
	var n int32
	if run != nil {
		n = run.rejectCount.Load()
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || token == "" {
		return n
	}
	ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
	raw, err := rt.Redis.Client().Get(ctx, remediationTokenRejectsKey(token)).Result()
	cancel()
	if err == nil {
		if rn, perr := strconv.Atoi(raw); perr == nil && int32(rn) > n {
			return int32(rn)
		}
	}
	return n
}

func (reg *remediationRunRegistry) incrementReject(token string, run *remediationRunState) {
	if run != nil {
		run.rejectCount.Add(1)
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
	_ = rt.Redis.Client().Incr(ctx, remediationTokenRejectsKey(token)).Err()
	_ = rt.Redis.Client().Expire(ctx, remediationTokenRejectsKey(token), remediationTokenRedisTTL).Err()
	cancel()
}

func (reg *remediationRunRegistry) tryClaimAction(token string, run *remediationRunState) bool {
	if run != nil && !run.actionUsed.CompareAndSwap(false, true) {
		return false
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || token == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
	ok, err := rt.Redis.AcquireLock(ctx, remediationTokenUsedKey(token), "1", remediationTokenRedisTTL)
	cancel()
	if err != nil {
		logger.Warn("Redis 占位自愈动作次数锁失败（降级放行）: " + err.Error())
		return true
	}
	return ok
}

func workloadLockTarget(act RemediationAction) (kind, name string) {
	if strings.TrimSpace(act.OwnerWorkload) != "" {
		if parts := strings.SplitN(act.OwnerWorkload, "/", 2); len(parts) == 2 {
			return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
		return strings.TrimSpace(act.TargetKind), strings.TrimSpace(act.OwnerWorkload)
	}
	return strings.TrimSpace(act.TargetKind), strings.TrimSpace(act.TargetName)
}

func resolveRemediationTargetCluster(labels map[string]string) string {
	if labels != nil {
		if c := strings.TrimSpace(labels["cluster"]); c != "" {
			return K8s.Normalize(c)
		}
	}
	return K8s.Normalize("")
}

func (inv *AgentInvestigator) getK8sClientForCluster(cluster string) (kubernetes.Interface, error) {
	if inv.k8sClientByClusterFn != nil {
		return inv.k8sClientByClusterFn(cluster)
	}
	if inv.k8sClientFn != nil {
		return inv.k8sClientFn()
	}
	return K8s.GetClient(cluster)
}

func formatRemediationQuotaDenyReason(denyReason string, settings AgentRemediationSettings, err error) string {
	switch denyReason {
	case "workload_cooldown":
		return fmt.Sprintf("命中单工作负载 %d 分钟冷却保护，已自动转为人工待批", settings.CooldownMinutes)
	case "hourly_limit":
		return fmt.Sprintf("命中全集群每小时 %d 次自动自愈熔断上限，已自动转为人工待批", settings.MaxActionsPerHour)
	default:
		if err != nil {
			return "自愈冷却/限流配额校验失败，出于安全防线已降级为人工待批"
		}
		return denyReason
	}
}

func (inv *AgentInvestigator) tryReserveAutoRemediationQuota(
	ctx context.Context,
	act RemediationAction,
	cluster string,
	settings AgentRemediationSettings,
	now time.Time,
) (execID int64, needApproval bool, degradedReason string) {
	ownerKey := act.Namespace + "/" + act.OwnerWorkload
	cooldownDur := time.Duration(settings.CooldownMinutes) * time.Minute
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		id, denyReason, err := rt.Agent.TryReserveRemediationQuota(qCtx, ownerKey, cluster, act.Namespace, settings.MaxActionsPerHour, cooldownDur, now)
		cancel()
		if err != nil {
			logger.Warn("原子预占自愈配额失败（fail-closed 降级为人工待批）: " + err.Error())
			return 0, true, formatRemediationQuotaDenyReason("", settings, err)
		}
		if denyReason != "" {
			return 0, true, formatRemediationQuotaDenyReason(denyReason, settings, nil)
		}
		return id, false, ""
	}
	if inv.reports.CountAutoExecutionsSince(now.Add(-cooldownDur), ownerKey) > 0 {
		return 0, true, fmt.Sprintf("命中单工作负载 %d 分钟冷却保护，已自动转为人工待批", settings.CooldownMinutes)
	}
	if inv.reports.CountAutoExecutionsSince(now.Add(-time.Hour), "") >= settings.MaxActionsPerHour {
		return 0, true, fmt.Sprintf("命中全集群每小时 %d 次自动自愈熔断上限，已自动转为人工待批", settings.MaxActionsPerHour)
	}
	return 0, false, ""
}

func releaseReservedRemediationQuota(execID int64) {
	if execID <= 0 {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Agent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rt.Agent.DeleteRemediationExecByID(ctx, execID); err != nil {
		logger.Warn(fmt.Sprintf("回滚已占用的自愈配额记录 (%d) 失败: %v", execID, err))
	}
}

func (inv *AgentInvestigator) acquireRemediationWorkloadLock(ctx context.Context, cluster string, act RemediationAction) (func(), error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return func() {}, nil
	}
	clusterName := strings.TrimSpace(cluster)
	if clusterName == "" {
		clusterName = "default"
	}
	kind, name := workloadLockTarget(act)
	key := store.RedisKeyAgentRemediateLock(clusterName, act.Namespace, kind, name)
	token := uuid.NewString()
	deadline := time.Now().Add(remediationLockWaitTimeout)
	for {
		cctx, cancel := context.WithTimeout(ctx, remediationRedisOpTimeout)
		ok, err := rt.Redis.AcquireLock(cctx, key, token, remediationLockTTL)
		cancel()
		if err != nil {
			logger.Warn("获取 Redis 自愈工作负载锁失败（降级继续）: " + err.Error())
			return func() {}, nil
		}
		if ok {
			var once sync.Once
			return func() {
				once.Do(func() {
					rctx, rcancel := context.WithTimeout(context.Background(), remediationRedisOpTimeout)
					_, _ = rt.Redis.ReleaseLock(rctx, key, token)
					rcancel()
				})
			}, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, errString("目标工作负载正在由其他副本执行受控自愈，请稍后重试")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func reportToRecord(r *AlertReport) *store.AgentAlertReportRecord {
	if r == nil {
		return nil
	}
	createdAt := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil {
		createdAt = t.UTC()
	} else if t, err := time.Parse(time.RFC3339, r.CreatedAt); err == nil {
		createdAt = t.UTC()
	}
	var finishedAt *time.Time
	if strings.TrimSpace(r.FinishedAt) != "" {
		if t, err := time.Parse(time.RFC3339Nano, r.FinishedAt); err == nil {
			u := t.UTC()
			finishedAt = &u
		} else if t, err := time.Parse(time.RFC3339, r.FinishedAt); err == nil {
			u := t.UTC()
			finishedAt = &u
		}
	}
	followUps := make([]store.AgentFollowUp, 0, len(r.FollowUps))
	for _, fu := range r.FollowUps {
		followUps = append(followUps, store.AgentFollowUp{Ts: fu.Ts, Text: fu.Text})
	}
	remedRaw := json.RawMessage("[]")
	if len(r.RemediationActions) > 0 {
		if b, err := json.Marshal(r.RemediationActions); err == nil {
			remedRaw = b
		}
	}
	labels := r.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	anns := r.Annotations
	if anns == nil {
		anns = map[string]string{}
	}
	return &store.AgentAlertReportRecord{
		ID:                 r.ID,
		Fingerprint:        r.Fingerprint,
		StartsAt:           r.StartsAt,
		AlertName:          r.AlertName,
		Severity:           r.Severity,
		Cluster:            strings.TrimSpace(labels["cluster"]),
		Namespace:          strings.TrimSpace(labels["namespace"]),
		Labels:             labels,
		Annotations:        anns,
		Status:             r.Status,
		ReportMD:           r.ReportMD,
		SessionID:          r.SessionID,
		ProviderName:       r.ProviderName,
		Model:              r.Model,
		Effort:             r.Effort,
		InputTokens:        r.InputTokens,
		OutputTokens:       r.OutputTokens,
		CostUSD:            r.CostUSD,
		Error:              r.Error,
		Occurrences:        r.Occurrences,
		LastOccurAt:        r.LastOccurAt,
		ResolvedAt:         r.ResolvedAt,
		FollowUps:          followUps,
		RemediationActions: remedRaw,
		OwnerPod:           r.OwnerPod,
		HeartbeatAt:        r.HeartbeatAt,
		CreatedAt:          createdAt,
		FinishedAt:         finishedAt,
	}
}

func reportFromRecord(rec *store.AgentAlertReportRecord) *AlertReport {
	if rec == nil {
		return nil
	}
	r := &AlertReport{
		ID:           rec.ID,
		Fingerprint:  rec.Fingerprint,
		StartsAt:     rec.StartsAt,
		AlertName:    rec.AlertName,
		Severity:     rec.Severity,
		Labels:       rec.Labels,
		Annotations:  rec.Annotations,
		Status:       rec.Status,
		ReportMD:     rec.ReportMD,
		SessionID:    rec.SessionID,
		ProviderName: rec.ProviderName,
		Model:        rec.Model,
		Effort:       rec.Effort,
		InputTokens:  rec.InputTokens,
		OutputTokens: rec.OutputTokens,
		CostUSD:      rec.CostUSD,
		Error:        rec.Error,
		Occurrences:  rec.Occurrences,
		LastOccurAt:  rec.LastOccurAt,
		ResolvedAt:   rec.ResolvedAt,
		CreatedAt:    rec.CreatedAt.UTC().Format(time.RFC3339),
		OwnerPod:     rec.OwnerPod,
		HeartbeatAt:  rec.HeartbeatAt,
	}
	if rec.FinishedAt != nil && !rec.FinishedAt.IsZero() {
		r.FinishedAt = rec.FinishedAt.UTC().Format(time.RFC3339)
	}
	if len(rec.FollowUps) > 0 {
		r.FollowUps = make([]FollowUp, 0, len(rec.FollowUps))
		for _, fu := range rec.FollowUps {
			r.FollowUps = append(r.FollowUps, FollowUp{Ts: fu.Ts, Text: fu.Text})
		}
		r.FollowUpCount = len(rec.FollowUps)
	} else if rec.FollowUpCount > 0 {
		r.FollowUpCount = rec.FollowUpCount
	}
	if len(rec.RemediationActions) > 0 {
		var acts []RemediationAction
		if json.Unmarshal(rec.RemediationActions, &acts) == nil && len(acts) > 0 {
			r.RemediationActions = acts
		}
	}
	return r
}

// HeartbeatRunning 刷新运行中分诊报告的 owner_pod 与心跳时间（供执行 goroutine 每 30s 续期）
func (s *AgentAlertReportStore) HeartbeatRunning(id, ownerPod string) error {
	now := time.Now().UTC()
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return rt.Agent.UpdateReportHeartbeat(ctx, id, ownerPod, now)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.ID == id && r.Status == AlertReportRunning {
			r.OwnerPod = ownerPod
			hb := now
			r.HeartbeatAt = &hb
			return nil
		}
	}
	return nil
}

// ReclaimStaleRunning 将心跳早于 staleBefore 的遗留 running 报告与超时孤儿 executing 自愈动作收敛为 failed
func (s *AgentAlertReportStore) ReclaimStaleRunning(staleBefore time.Time) int {
	reclaimed := 0
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		n, err := rt.Agent.ReclaimStaleRunningReports(ctx, staleBefore.UTC(), "执行副本心跳超时，分析中断")
		cancel()
		if err == nil {
			reclaimed += int(n)
		} else {
			logger.Warn("MySQL 回收僵尸 running 分诊报告失败: " + err.Error())
		}
		reclaimed += s.reclaimOrphanRemediationsHA(rt, staleBefore)
		return reclaimed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	dirty := false
	for _, r := range s.reports {
		if r.Status == AlertReportRunning && (r.HeartbeatAt == nil || r.HeartbeatAt.Before(staleBefore)) {
			r.Status = AlertReportFailed
			r.Error = "执行副本心跳超时，分析中断"
			r.FinishedAt = nowStr
			reclaimed++
			dirty = true
		}
		for i := range r.RemediationActions {
			if r.RemediationActions[i].Status == RemediationStatusExecuting && remediationActionStartedBefore(&r.RemediationActions[i], staleBefore) {
				r.RemediationActions[i].Status = RemediationStatusFailed
				r.RemediationActions[i].Error = "执行副本失联，自愈执行或就绪复核超时中断"
				if r.RemediationActions[i].DecidedAt == "" {
					r.RemediationActions[i].DecidedAt = nowStr
				}
				reclaimed++
				dirty = true
			}
		}
	}
	if dirty {
		if err := s.saveLocked(); err != nil {
			logger.Error("回收僵尸分诊/自愈状态落盘失败: " + err.Error())
		}
	}
	return reclaimed
}

func remediationActionStartedBefore(a *RemediationAction, staleBefore time.Time) bool {
	if a == nil {
		return false
	}
	ts := a.DecidedAt
	if ts == "" {
		ts = a.CreatedAt
	}
	if ts == "" {
		return true
	}
	t, err := parseFlexibleTime(ts)
	if err != nil {
		return true
	}
	return t.Before(staleBefore)
}

func parseFlexibleTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func (s *AgentAlertReportStore) reclaimOrphanRemediationsHA(rt *HARuntime, staleBefore time.Time) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	recs, err := rt.Agent.ListReportSummaries(ctx, store.ReportSummaryFilter{
		OnlyExecutingRemediation: true,
		Limit:                    200,
	})
	cancel()
	if err != nil {
		return 0
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	reclaimed := 0
	for i := range recs {
		r := reportFromRecord(&recs[i])
		if r == nil || !hasExecutingRemediation(r) {
			continue
		}
		needsReclaim := false
		for j := range r.RemediationActions {
			if r.RemediationActions[j].Status == RemediationStatusExecuting && remediationActionStartedBefore(&r.RemediationActions[j], staleBefore) {
				needsReclaim = true
				break
			}
		}
		if needsReclaim {
			uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
			txReclaimed := 0
			_, txErr := rt.Agent.UpdateReportTx(uCtx, recs[i].ID, func(txRec *store.AgentAlertReportRecord) error {
				cur := reportFromRecord(txRec)
				if cur == nil || !hasExecutingRemediation(cur) {
					return nil
				}
				txReclaimed = 0
				for j := range cur.RemediationActions {
					if cur.RemediationActions[j].Status == RemediationStatusExecuting && remediationActionStartedBefore(&cur.RemediationActions[j], staleBefore) {
						cur.RemediationActions[j].Status = RemediationStatusFailed
						cur.RemediationActions[j].Error = "执行副本失联，自愈执行或就绪复核超时中断"
						if cur.RemediationActions[j].DecidedAt == "" {
							cur.RemediationActions[j].DecidedAt = nowStr
						}
						txReclaimed++
					}
				}
				if txReclaimed == 0 {
					return nil
				}
				updated := reportToRecord(cur)
				*txRec = *updated
				return nil
			})
			uCancel()
			if txErr != nil {
				logger.Warn("TX 回收超时自愈动作失败: " + txErr.Error())
			} else {
				reclaimed += txReclaimed
			}
		}
	}
	return reclaimed
}

// AppendRemediationAction 向指定报告追加一条受控自愈动作并落盘
func (s *AgentAlertReportStore) AppendRemediationAction(reportID string, act RemediationAction) error {
	return s.appendRemediationAction(reportID, act, false, false)
}

func (s *AgentAlertReportStore) appendRemediationAction(reportID string, act RemediationAction, quotaAlreadyReserved, enforceSingleAndActive bool) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var targetCluster string
		_, err := rt.Agent.UpdateReportTx(ctx, reportID, func(rec *store.AgentAlertReportRecord) error {
			r := reportFromRecord(rec)
			if enforceSingleAndActive {
				if r.ResolvedAt != "" {
					return errString("关联告警已恢复，终止自愈动作")
				}
				if len(r.RemediationActions) > 0 {
					return errString("该分诊报告已存在自愈动作，单次分诊最多只允许生成或执行 1 个自愈动作")
				}
			}
			targetCluster = r.Labels["cluster"]
			r.RemediationActions = append(r.RemediationActions, act)
			updated := reportToRecord(r)
			*rec = *updated
			return nil
		})
		if err != nil {
			if err == store.ErrNotFound {
				return errString("分诊报告不存在: " + reportID)
			}
			return err
		}
		if !quotaAlreadyReserved && act.TriggerSource == RemediationTriggerAuto &&
			(act.Status == RemediationStatusExecuting || act.Status == RemediationStatusExecuted || act.Status == RemediationStatusFailed) {
			execAt := time.Now().UTC()
			if tsStr := act.DecidedAt; tsStr != "" {
				if parsed, pErr := parseFlexibleTime(tsStr); pErr == nil {
					execAt = parsed.UTC()
				}
			} else if act.CreatedAt != "" {
				if parsed, pErr := parseFlexibleTime(act.CreatedAt); pErr == nil {
					execAt = parsed.UTC()
				}
			}
			_ = rt.Agent.RecordRemediationExec(ctx, store.AgentRemediationExecRecord{
				OwnerKey:   act.Namespace + "/" + act.OwnerWorkload,
				Cluster:    targetCluster,
				Namespace:  act.Namespace,
				ExecutedAt: execAt,
			})
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.ID != reportID {
			continue
		}
		if enforceSingleAndActive {
			if r.ResolvedAt != "" {
				return errString("关联告警已恢复，终止自愈动作")
			}
			if len(r.RemediationActions) > 0 {
				return errString("该分诊报告已存在自愈动作，单次分诊最多只允许生成或执行 1 个自愈动作")
			}
		}
		r.RemediationActions = append(r.RemediationActions, act)
		if !quotaAlreadyReserved && act.TriggerSource == RemediationTriggerAuto &&
			(act.Status == RemediationStatusExecuting || act.Status == RemediationStatusExecuted || act.Status == RemediationStatusFailed) {
			tsStr := act.DecidedAt
			if tsStr == "" {
				tsStr = act.CreatedAt
			}
			if tsStr == "" {
				tsStr = time.Now().UTC().Format(time.RFC3339)
			}
			s.autoExecLog = append(s.autoExecLog, AutoRemediationLogEntry{
				OwnerKey:   act.Namespace + "/" + act.OwnerWorkload,
				ExecutedAt: tsStr,
			})
		}
		return s.saveLocked()
	}
	return errString("分诊报告不存在: " + reportID)
}

// UpdateRemediationAction 在行锁/写锁下原子校验并更新某条自愈动作（传入实时投影状态），返回更新后的报告与动作副本
func (s *AgentAlertReportStore) UpdateRemediationAction(reportID, actionID string, mutate func(r *AlertReport, a *RemediationAction) error) (*AlertReport, *RemediationAction, error) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		now := time.Now()
		var updatedReport *AlertReport
		var updatedAct RemediationAction
		_, err := rt.Agent.UpdateReportTx(ctx, reportID, func(rec *store.AgentAlertReportRecord) error {
			r := reportFromRecord(rec)
			idx := -1
			for i := range r.RemediationActions {
				if r.RemediationActions[i].ID == actionID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return errString("自愈动作不存在: " + actionID)
			}
			cand := cloneRemediationAction(r.RemediationActions[idx])
			cand.Status = effectiveRemediationStatus(cand, r.ResolvedAt, now)
			if err := mutate(r, &cand); err != nil {
				return err
			}
			r.RemediationActions[idx] = cand
			nextRec := reportToRecord(r)
			*rec = *nextRec
			updatedReport = cloneAlertReport(r, time.Now())
			updatedAct = updatedReport.RemediationActions[idx]
			return nil
		})
		if err != nil {
			if err == store.ErrNotFound {
				return nil, nil, errString("分诊报告不存在: " + reportID)
			}
			return nil, nil, err
		}
		return updatedReport, &updatedAct, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, r := range s.reports {
		if r.ID != reportID {
			continue
		}
		for i := range r.RemediationActions {
			if r.RemediationActions[i].ID != actionID {
				continue
			}
			cand := cloneRemediationAction(r.RemediationActions[i])
			cand.Status = effectiveRemediationStatus(cand, r.ResolvedAt, now)
			if err := mutate(r, &cand); err != nil {
				return nil, nil, err
			}
			r.RemediationActions[i] = cand
			if err := s.saveLocked(); err != nil {
				return nil, nil, err
			}
			cp := cloneAlertReport(r, time.Now())
			actCopy := cp.RemediationActions[i]
			return cp, &actCopy, nil
		}
		return nil, nil, errString("自愈动作不存在: " + actionID)
	}
	return nil, nil, errString("分诊报告不存在: " + reportID)
}

// RecordAutoExecution 记录一次后台自动自愈执行到持久化冷却/限流日志中
func (s *AgentAlertReportStore) RecordAutoExecution(ownerKey string, at time.Time) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ns := ""
		if parts := strings.SplitN(ownerKey, "/", 2); len(parts) > 0 {
			ns = parts[0]
		}
		return rt.Agent.RecordRemediationExec(ctx, store.AgentRemediationExecRecord{
			OwnerKey:   ownerKey,
			Namespace:  ns,
			ExecutedAt: at.UTC(),
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autoExecLog = append(s.autoExecLog, AutoRemediationLogEntry{
		OwnerKey:   ownerKey,
		ExecutedAt: at.UTC().Format(time.RFC3339),
	})
	return s.saveLocked()
}

// CountAutoExecutionsSince 统计 since 之后后台自动执行（TriggerSource=="auto"）的次数。
// 数据读取独立持久化的 autoExecLog，避免报告重新分诊、删除或上限淘汰导致冷却与限流被重置。
// ownerKey 非空时仅统计匹配的 "namespace/OwnerWorkload"（如 "default/Deployment/order-svc"），为空时统计全集群。
func (s *AgentAlertReportStore) CountAutoExecutionsSince(since time.Time, ownerKey string) int {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, err := rt.Agent.ListRemediationExecSince(ctx, since.UTC())
		cancel()
		if err != nil {
			logger.Warn("读取 MySQL 自动自愈限流计数失败: " + err.Error())
			return 0
		}
		count := 0
		for _, row := range rows {
			if ownerKey != "" && row.OwnerKey != ownerKey {
				continue
			}
			count++
		}
		return count
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := 0
	for _, entry := range s.autoExecLog {
		if ownerKey != "" && entry.OwnerKey != ownerKey {
			continue
		}
		if t, err := time.Parse(time.RFC3339, entry.ExecutedAt); err == nil && !t.Before(since) {
			count++
		}
	}
	return count
}

func hasExecutingRemediation(r *AlertReport) bool {
	if r == nil {
		return false
	}
	for _, a := range r.RemediationActions {
		if a.Status == RemediationStatusExecuting {
			return true
		}
	}
	return false
}

// RecoverInterruptedRemediations 将进程重启前遗留的 executing 自愈动作统一收敛为 failed，避免卡片永久卡在执行中
func (s *AgentAlertReportStore) RecoverInterruptedRemediations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := time.Now().UTC().Format(time.RFC3339)
	recovered := 0
	for _, r := range s.reports {
		for i := range r.RemediationActions {
			if r.RemediationActions[i].Status == RemediationStatusExecuting {
				r.RemediationActions[i].Status = RemediationStatusFailed
				r.RemediationActions[i].Error = "服务重启，自愈执行或就绪复核中断"
				if r.RemediationActions[i].DecidedAt == "" {
					r.RemediationActions[i].DecidedAt = nowStr
				}
				recovered++
			}
		}
	}
	if recovered > 0 {
		if err := s.saveLocked(); err != nil {
			logger.Error("恢复中断自愈动作落盘失败: " + err.Error())
		}
	}
	return recovered
}
