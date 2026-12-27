package service

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

type extraUsageReconcilersCtxKey struct{}
type extraUsageReconcilersErrCtxKey struct{}
type usageReconcileTargetsCtxKey struct{}

// WithUsageReconcileTarget 向 context 追加一个待与步级账本同事务写入 outbox 的持久化对账目标。
func WithUsageReconcileTarget(ctx context.Context, kind, id string) context.Context {
	k := strings.TrimSpace(kind)
	tid := strings.TrimSpace(id)
	if k == "" || tid == "" {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prev := UsageReconcileTargetsFromContext(ctx)
	for _, existing := range prev {
		if existing.Kind == k && existing.ID == tid {
			return ctx
		}
	}
	next := make([]store.AgentUsageReconcileTarget, len(prev)+1)
	copy(next, prev)
	next[len(prev)] = store.AgentUsageReconcileTarget{Kind: k, ID: tid}
	return context.WithValue(ctx, usageReconcileTargetsCtxKey{}, next)
}

// UsageReconcileTargetsFromContext 读取 context 中附加的持久化用量对账目标列表副本。
func UsageReconcileTargetsFromContext(ctx context.Context) []store.AgentUsageReconcileTarget {
	if ctx == nil {
		return nil
	}
	list, _ := ctx.Value(usageReconcileTargetsCtxKey{}).([]store.AgentUsageReconcileTarget)
	if len(list) == 0 {
		return nil
	}
	out := make([]store.AgentUsageReconcileTarget, len(list))
	copy(out, list)
	return out
}

func buildLLMRouterReconcileTargets(entry *LLMRouteEntry, ctx context.Context) []store.AgentUsageReconcileTarget {
	var out []store.AgentUsageReconcileTarget
	seen := make(map[string]struct{}, 4)
	add := func(kind, id string) {
		k := strings.TrimSpace(kind)
		tid := strings.TrimSpace(id)
		if k == "" || tid == "" {
			return
		}
		key := k + "\x00" + tid
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, store.AgentUsageReconcileTarget{Kind: k, ID: tid})
	}
	if entry != nil {
		if entry.SessionID != "" {
			add(store.AgentUsageTargetSession, entry.SessionID)
		}
		for _, t := range entry.ReconcileTargets {
			add(t.Kind, t.ID)
		}
	}
	for _, t := range UsageReconcileTargetsFromContext(ctx) {
		add(t.Kind, t.ID)
	}
	return out
}

// TurnUsageReconcilerErr 可返回错误的步级用量对账回调；仅在返回 nil 时标记步骤已对账，失败支持幂等重试。
type TurnUsageReconcilerErr func(turnID, ledgerID string, delta TurnUsageDelta, rec TurnStepRecord) error

type recordedUsageStep struct {
	turnID     string
	ledgerID   string
	delta      TurnUsageDelta
	rec        TurnStepRecord
	reconciled bool
}

// WithExtraUsageReconciler 向 context 追加额外的幂等用量对账回调（如告警报告、定时巡检运行记录）。
func WithExtraUsageReconciler(ctx context.Context, fn TurnUsageReconciler) context.Context {
	if fn == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prev := ExtraUsageReconcilersFromContext(ctx)
	next := make([]TurnUsageReconciler, len(prev)+1)
	copy(next, prev)
	next[len(prev)] = fn
	return context.WithValue(ctx, extraUsageReconcilersCtxKey{}, next)
}

// ExtraUsageReconcilersFromContext 读取 context 中附加的额外用量对账回调列表副本。
func ExtraUsageReconcilersFromContext(ctx context.Context) []TurnUsageReconciler {
	if ctx == nil {
		return nil
	}
	list, _ := ctx.Value(extraUsageReconcilersCtxKey{}).([]TurnUsageReconciler)
	if len(list) == 0 {
		return nil
	}
	out := make([]TurnUsageReconciler, len(list))
	copy(out, list)
	return out
}

// WithExtraUsageReconcilerErr 向 context 追加可返回错误的幂等用量对账回调；失败时保留未对账状态以支持重试。
func WithExtraUsageReconcilerErr(ctx context.Context, fn TurnUsageReconcilerErr) context.Context {
	if fn == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prev := ExtraUsageReconcilersErrFromContext(ctx)
	next := make([]TurnUsageReconcilerErr, len(prev)+1)
	copy(next, prev)
	next[len(prev)] = fn
	return context.WithValue(ctx, extraUsageReconcilersErrCtxKey{}, next)
}

// ExtraUsageReconcilersErrFromContext 读取 context 中附加的可返回错误的用量对账回调列表副本。
func ExtraUsageReconcilersErrFromContext(ctx context.Context) []TurnUsageReconcilerErr {
	if ctx == nil {
		return nil
	}
	list, _ := ctx.Value(extraUsageReconcilersErrCtxKey{}).([]TurnUsageReconcilerErr)
	if len(list) == 0 {
		return nil
	}
	out := make([]TurnUsageReconcilerErr, len(list))
	copy(out, list)
	return out
}

// AddReconciler 向累加器追加一个幂等对账回调（不影响既有 RegisterLateReconciler 主回调）。
func (a *TurnUsageAccumulator) AddReconciler(turnID string, fn TurnUsageReconciler) {
	if a == nil || fn == nil {
		return
	}
	a.mu.Lock()
	if strings.TrimSpace(turnID) != "" {
		a.turnID = strings.TrimSpace(turnID)
	}
	a.extraReconcilers = append(a.extraReconcilers, fn)
	if a.lateReconciledKeys == nil {
		a.lateReconciledKeys = make(map[string]struct{})
	}
	a.mu.Unlock()
}

// AddReconcilerWithError 追加可返回错误的幂等对账回调，失败时保留步骤未对账状态供重试。
func (a *TurnUsageAccumulator) AddReconcilerWithError(turnID string, fn TurnUsageReconcilerErr) {
	if a == nil || fn == nil {
		return
	}
	a.mu.Lock()
	if strings.TrimSpace(turnID) != "" {
		a.turnID = strings.TrimSpace(turnID)
	}
	a.errReconcilers = append(a.errReconcilers, fn)
	if a.lateReconciledKeys == nil {
		a.lateReconciledKeys = make(map[string]struct{})
	}
	a.mu.Unlock()
}

// ReconcileRecordedSteps 将所有已入账但尚未完成对账的步骤（含按时与迟到步）经同一组幂等回调执行对账；
// 仅当全部可报错回调返回 nil 时将步骤标记为 reconciled=true。返回仍失败的对账次数。
func (a *TurnUsageAccumulator) ReconcileRecordedSteps(ctx context.Context) int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	var (
		primary TurnUsageReconciler
		extras  []TurnUsageReconciler
		errFns  []TurnUsageReconcilerErr
		pending []int
		snaps   []recordedUsageStep
	)
	primary = a.reconciler
	if len(a.extraReconcilers) > 0 {
		extras = append([]TurnUsageReconciler(nil), a.extraReconcilers...)
	}
	if len(a.errReconcilers) > 0 {
		errFns = append([]TurnUsageReconcilerErr(nil), a.errReconcilers...)
	}
	if ctx != nil {
		if ctxErrs := ExtraUsageReconcilersErrFromContext(ctx); len(ctxErrs) > 0 {
			errFns = append(errFns, ctxErrs...)
		}
		if ctxExtras := ExtraUsageReconcilersFromContext(ctx); len(ctxExtras) > 0 {
			extras = append(extras, ctxExtras...)
		}
	}
	if primary == nil && len(extras) == 0 && len(errFns) == 0 {
		a.mu.Unlock()
		return 0
	}
	for i := range a.recordedSteps {
		if !a.recordedSteps[i].reconciled {
			pending = append(pending, i)
			snaps = append(snaps, a.recordedSteps[i])
		}
	}
	a.mu.Unlock()

	if len(pending) == 0 {
		return 0
	}
	failed := 0
	reconciledAny := false
	for k, idx := range pending {
		st := snaps[k]
		allOK := true
		for _, fn := range errFns {
			if err := fn(st.turnID, st.ledgerID, st.delta, st.rec); err != nil {
				allOK = false
				failed++
				logger.Warn("agent turn-usage: 步骤幂等对账失败，将在后续重试: " + err.Error())
			}
		}
		if primary != nil {
			primary(st.turnID, st.ledgerID, st.delta, st.rec)
		}
		for _, fn := range extras {
			fn(st.turnID, st.ledgerID, st.delta, st.rec)
		}
		if allOK {
			reconciledAny = true
			a.mu.Lock()
			if idx < len(a.recordedSteps) {
				a.recordedSteps[idx].reconciled = true
				rKey := TurnUsageReconcileKey(st.turnID, st.ledgerID)
				if a.lateReconciledKeys == nil {
					a.lateReconciledKeys = make(map[string]struct{})
				}
				a.lateReconciledKeys[rKey] = struct{}{}
			}
			a.mu.Unlock()
		}
	}
	if failed > 0 {
		a.MarkIncomplete()
	}
	if reconciledAny {
		a.mu.Lock()
		closed := a.closed
		cb := a.onCostReconciled
		snap := a.snapshotLocked()
		remPending := a.inFlight
		allRec := a.allStepsReconciledLocked()
		a.mu.Unlock()
		if closed && cb != nil {
			cb(snap, remPending, allRec)
		}
	}
	return failed
}

// NewSessionUsageReconcilerErr 构造带错误返回的会话步级用量幂等对账回调。
// HA 模式优先使用 PG 单事务 ApplyUsageLedgerDeltaTx（无 RMW 竞争、无无界内存去重表、失败可重试）；
// 单机模式仅在 touchAfterTurn 成功后才记录本地去重键。
func NewSessionUsageReconcilerErr(sessions *AgentSessionStore, sessionID string) TurnUsageReconcilerErr {
	var mu sync.Mutex
	seen := make(map[string]struct{})
	sid := strings.TrimSpace(sessionID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, _ TurnStepRecord) error {
		if sessions == nil || sid == "" || !delta.HasNewUsage {
			return nil
		}
		led := strings.TrimSpace(ledgerID)
		if rt := GetHARuntime(); rt != nil && rt.Agent != nil && led != "" {
			if recRepo, ok := rt.Agent.(store.AgentUsageReconcilerRepository); ok {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, err := recRepo.ApplyUsageLedgerDeltaTx(ctx, store.AgentUsageTargetSession, sid, turnID, led, delta.InputTokens, delta.OutputTokens, delta.CostUSD)
				return err
			}
		}
		var key string
		if led != "" {
			key = TurnUsageReconcileKey(turnID, led)
			mu.Lock()
			defer mu.Unlock()
			if _, dup := seen[key]; dup {
				return nil
			}
		}
		if err := sessions.touchAfterTurn(sid, "", "", "", "", "", delta.InputTokens, delta.OutputTokens, delta.CostUSD, nil); err != nil {
			return err
		}
		if key != "" {
			seen[key] = struct{}{}
		}
		return nil
	}
}

// NewSessionLateUsageReconciler 构造将步级增量幂等回填至会话的回调（不修改绑定，不扣配额，不写账本）。
func NewSessionLateUsageReconciler(sessions *AgentSessionStore, sessionID string) TurnUsageReconciler {
	fn := NewSessionUsageReconcilerErr(sessions, sessionID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, rec TurnStepRecord) {
		if err := fn(turnID, ledgerID, delta, rec); err != nil {
			logger.Warn("agent turn-usage: 迟到步用量对账写会话失败: " + err.Error())
		}
	}
}

// NewReportUsageReconcilerErr 构造带错误返回的分诊报告步级用量幂等对账回调。
func NewReportUsageReconcilerErr(reports *AgentAlertReportStore, reportID string) TurnUsageReconcilerErr {
	rid := strings.TrimSpace(reportID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, _ TurnStepRecord) error {
		if reports == nil || rid == "" || !delta.HasNewUsage {
			return nil
		}
		_, err := reports.AddLateUsage(rid, turnID, ledgerID, delta.InputTokens, delta.OutputTokens, delta.CostUSD)
		return err
	}
}

// NewReportLateUsageReconciler 构造将步级增量幂等回填至分诊报告的回调。
func NewReportLateUsageReconciler(reports *AgentAlertReportStore, reportID string) TurnUsageReconciler {
	fn := NewReportUsageReconcilerErr(reports, reportID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, rec TurnStepRecord) {
		if err := fn(turnID, ledgerID, delta, rec); err != nil {
			logger.Warn("agent report: 迟到步用量对账失败: " + err.Error())
		}
	}
}

// CompletePreservingUsage 标记完成并写入结论与元信息，但保留已由账本事务原子累加的用量字段。
func (s *AgentAlertReportStore) CompletePreservingUsage(id, sessionID, providerName, model, effort, reportMD string) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		finished := time.Now().UTC()
		if pres, ok := rt.Agent.(interface {
			UpdateReportPreservingUsage(context.Context, *store.AgentAlertReportRecord) error
		}); ok {
			return pres.UpdateReportPreservingUsage(ctx, &store.AgentAlertReportRecord{
				ID: id, Status: AlertReportDone, ReportMD: reportMD, SessionID: sessionID,
				ProviderName: providerName, Model: model, Effort: effort, Error: "", FinishedAt: &finished,
			})
		}
		rec, err := rt.Agent.GetReport(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return errString("分诊报告不存在: " + id)
			}
			return err
		}
		r := reportFromRecord(rec)
		r.Status, r.ReportMD, r.SessionID = AlertReportDone, reportMD, sessionID
		r.ProviderName, r.Model, r.Effort, r.Error = providerName, model, effort, ""
		r.FinishedAt = finished.Format(time.RFC3339)
		return rt.Agent.UpsertReport(ctx, reportToRecord(r))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.ID != id {
			continue
		}
		r.Status, r.ReportMD, r.SessionID = AlertReportDone, reportMD, sessionID
		r.ProviderName, r.Model, r.Effort, r.Error = providerName, model, effort, ""
		r.FinishedAt = time.Now().Format(time.RFC3339)
		return s.saveLocked()
	}
	return errString("分诊报告不存在: " + id)
}

// FailPreservingUsage 标记失败并更新元信息，但保留已由账本事务原子累加的用量字段。
func (s *AgentAlertReportStore) FailPreservingUsage(id, errMsg, sessionID, providerName, model, effort string) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		finished := time.Now().UTC()
		if pres, ok := rt.Agent.(interface {
			UpdateReportPreservingUsage(context.Context, *store.AgentAlertReportRecord) error
		}); ok {
			return pres.UpdateReportPreservingUsage(ctx, &store.AgentAlertReportRecord{
				ID: id, Status: AlertReportFailed, SessionID: sessionID,
				ProviderName: providerName, Model: model, Effort: effort, Error: errMsg, FinishedAt: &finished,
			})
		}
		return s.FailWithUsage(id, errMsg, sessionID, providerName, model, effort, 0, 0, 0)
	}
	return s.FailWithUsage(id, errMsg, sessionID, providerName, model, effort, 0, 0, 0)
}

// AddLateUsage 按 turnID+ledgerID 幂等累加步级 Token 与 USD 费用（绝不重复扣配额或重复写账本）。
// HA 模式使用 PostgreSQL ApplyUsageLedgerDeltaTx 单事务原子去重累加；单机模式仅在落盘成功后写入本地去重键。
func (s *AgentAlertReportStore) AddLateUsage(id, turnID, ledgerID string, inputTokens, outputTokens int64, costUSD float64) (bool, error) {
	rid := strings.TrimSpace(id)
	if s == nil || rid == "" {
		return false, nil
	}
	if inputTokens == 0 && outputTokens == 0 && costUSD == 0 {
		return false, nil
	}
	led := strings.TrimSpace(ledgerID)
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil && led != "" {
		if recRepo, ok := rt.Agent.(store.AgentUsageReconcilerRepository); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return recRepo.ApplyUsageLedgerDeltaTx(ctx, store.AgentUsageTargetReport, rid, turnID, led, inputTokens, outputTokens, costUSD)
		}
	}

	key := rid + "\x00" + TurnUsageReconcileKey(turnID, led)
	hasKey := led != ""

	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if hasKey && s.lateReconciled != nil {
			if _, dup := s.lateReconciled[key]; dup {
				return false, nil
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, err := rt.Agent.GetReport(ctx, rid)
		if err != nil {
			if err == store.ErrNotFound {
				return false, errString("分诊报告不存在: " + rid)
			}
			return false, err
		}
		r := reportFromRecord(rec)
		r.InputTokens += inputTokens
		r.OutputTokens += outputTokens
		r.CostUSD += costUSD
		if err := rt.Agent.UpsertReport(ctx, reportToRecord(r)); err != nil {
			return false, err
		}
		if hasKey {
			if s.lateReconciled == nil {
				s.lateReconciled = make(map[string]struct{})
			}
			s.lateReconciled[key] = struct{}{}
		}
		return true, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if hasKey && s.lateReconciled != nil {
		if _, dup := s.lateReconciled[key]; dup {
			return false, nil
		}
	}
	for _, r := range s.reports {
		if r.ID != rid {
			continue
		}
		prevIn, prevOut, prevCost := r.InputTokens, r.OutputTokens, r.CostUSD
		r.InputTokens += inputTokens
		r.OutputTokens += outputTokens
		r.CostUSD += costUSD
		if err := s.saveLocked(); err != nil {
			r.InputTokens, r.OutputTokens, r.CostUSD = prevIn, prevOut, prevCost
			return false, err
		}
		if hasKey {
			if s.lateReconciled == nil {
				s.lateReconciled = make(map[string]struct{})
			}
			s.lateReconciled[key] = struct{}{}
		}
		return true, nil
	}
	return false, errString("分诊报告不存在: " + rid)
}

var (
	standaloneSchedLateMu   sync.Mutex
	standaloneSchedLateSeen = map[string]struct{}{}
)

// AddLateRunUsage 按 turnID+ledgerID 幂等累加定时任务运行记录的步级用量（不重复扣配额或写账本）。
// HA 模式使用 PostgreSQL ApplyUsageLedgerDeltaTx 单事务原子去重累加；单机模式仅在落盘成功后写入本地去重键。
func (s *AgentScheduleStore) AddLateRunUsage(runID, turnID, ledgerID string, inputTokens, outputTokens int64, costUSD float64) (bool, error) {
	rid := strings.TrimSpace(runID)
	if s == nil || rid == "" {
		return false, nil
	}
	if inputTokens == 0 && outputTokens == 0 && costUSD == 0 {
		return false, nil
	}
	led := strings.TrimSpace(ledgerID)
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil && led != "" {
		if recRepo, ok := rt.Agent.(store.AgentUsageReconcilerRepository); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return recRepo.ApplyUsageLedgerDeltaTx(ctx, store.AgentUsageTargetScheduleRun, rid, turnID, led, inputTokens, outputTokens, costUSD)
		}
	}

	key := rid + "\x00" + TurnUsageReconcileKey(turnID, led)
	hasKey := led != ""
	standaloneSchedLateMu.Lock()
	defer standaloneSchedLateMu.Unlock()
	if hasKey {
		if _, dup := standaloneSchedLateSeen[key]; dup {
			return false, nil
		}
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cur, err := rt.Agent.GetScheduleRun(ctx, rid)
		if err != nil {
			if err == store.ErrNotFound {
				return false, errString("定时巡检运行记录不存在: " + rid)
			}
			return false, err
		}
		cur.InputTokens += inputTokens
		cur.OutputTokens += outputTokens
		cur.CostUSD += costUSD
		if err := rt.Agent.UpdateScheduleRun(ctx, cur); err != nil {
			return false, err
		}
		if hasKey {
			standaloneSchedLateSeen[key] = struct{}{}
		}
		return true, nil
	}
	s.mu.Lock()
	var target *AgentScheduleRun
	for _, r := range s.runs {
		if r.ID == rid {
			target = r
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return false, errString("定时巡检运行记录不存在: " + rid)
	}
	prevIn, prevOut, prevCost := target.InputTokens, target.OutputTokens, target.CostUSD
	target.InputTokens += inputTokens
	target.OutputTokens += outputTokens
	target.CostUSD += costUSD
	if err := s.saveRunsLocked(); err != nil {
		target.InputTokens, target.OutputTokens, target.CostUSD = prevIn, prevOut, prevCost
		s.mu.Unlock()
		return false, err
	}
	s.mu.Unlock()
	if hasKey {
		standaloneSchedLateSeen[key] = struct{}{}
	}
	return true, nil
}

// UpdateRunPreservingUsage 更新定时任务运行记录的状态与报告元数据，但保留已由账本事务原子累加的用量字段。
func (s *AgentScheduleStore) UpdateRunPreservingUsage(run *AgentScheduleRun) error {
	if run == nil {
		return errString("运行记录不能为空")
	}
	s.mu.Lock()
	if pending, ok := s.pendingReports[run.ID]; ok {
		delete(s.pendingReports, run.ID)
		if pending.objectKey != "" {
			run.ReportObjectKey = pending.objectKey
			run.ReportHTML = ""
		} else if pending.html != "" {
			run.ReportHTML = pending.html
		}
		run.HasHTMLReport = true
	}
	s.mu.Unlock()

	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		if run.OwnerPod == "" {
			run.OwnerPod = rt.PodName
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if pres, ok := rt.Agent.(interface {
			UpdateScheduleRunPreservingUsage(context.Context, *store.AgentScheduleRunRecord) error
		}); ok {
			return pres.UpdateScheduleRunPreservingUsage(ctx, scheduleRunToRecord(run))
		}
		if cur, err := rt.Agent.GetScheduleRun(ctx, run.ID); err == nil && cur != nil {
			run.InputTokens = cur.InputTokens
			run.OutputTokens = cur.OutputTokens
			run.CostUSD = cur.CostUSD
		}
		return rt.Agent.UpdateScheduleRun(ctx, scheduleRunToRecord(run))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.runs {
		if existing.ID == run.ID {
			if existing.Status == ScheduleRunStatusCanceled && run.Status != ScheduleRunStatusCanceled {
				return errString("任务已取消")
			}
			cp := cloneScheduleRun(run)
			cp.InputTokens = existing.InputTokens
			cp.OutputTokens = existing.OutputTokens
			cp.CostUSD = existing.CostUSD
			s.runs[i] = cp
			return s.saveRunsLocked()
		}
	}
	return errString("运行记录不存在: " + run.ID)
}

// NewScheduleUsageReconcilerErr 构造带错误返回的定时巡检运行记录步级用量幂等对账回调。
func NewScheduleUsageReconcilerErr(schedStore *AgentScheduleStore, runID string) TurnUsageReconcilerErr {
	rid := strings.TrimSpace(runID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, _ TurnStepRecord) error {
		if schedStore == nil || rid == "" || !delta.HasNewUsage {
			return nil
		}
		_, err := schedStore.AddLateRunUsage(rid, turnID, ledgerID, delta.InputTokens, delta.OutputTokens, delta.CostUSD)
		return err
	}
}

// NewScheduleLateUsageReconciler 构造将步级增量幂等回填至定时巡检运行记录的回调。
func NewScheduleLateUsageReconciler(schedStore *AgentScheduleStore, runID string) TurnUsageReconciler {
	fn := NewScheduleUsageReconcilerErr(schedStore, runID)
	return func(turnID, ledgerID string, delta TurnUsageDelta, rec TurnStepRecord) {
		if err := fn(turnID, ledgerID, delta, rec); err != nil {
			logger.Warn("agent scheduler: 迟到步用量对账失败: " + err.Error())
		}
	}
}
