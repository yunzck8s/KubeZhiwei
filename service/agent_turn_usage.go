package service

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	// DefaultTurnUsageWaitTimeout 回合终态等待在途步级入账的默认上限（与 LLMRouter 单步 DB 写超时 5s 对齐）。
	DefaultTurnUsageWaitTimeout = 5 * time.Second
	// TurnUsageFXRateUSDTOCNY 与 ConvertCurrency 一致的固定 USD/CNY 折算汇率。
	TurnUsageFXRateUSDTOCNY = 7.2

	TurnCostStatusNone        = "none"
	TurnCostStatusPriced      = "priced"
	TurnCostStatusFree        = "free"
	TurnCostStatusUnpriced    = "unpriced"
	TurnCostStatusIncomplete  = "incomplete"
	TurnCostStatusWriteFailed = "write_failed"
)

// TurnStepRecord 单步 LLM 调用在 Go 侧账本落库后的汇总输入。
// 严格遵循 res.Inserted 幂等结果：重复记录或写失败记录绝不计入可计费总量。
type TurnStepRecord struct {
	TurnID            string
	LedgerID          string
	StepKey           string
	ProviderID        string
	ModelID           string
	RoleKind          string
	SubagentFallback  bool
	FallbackFromModel string
	InputTokens       int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	OutputTokens      int64
	WeightedTokens    float64
	CostAmount        float64
	CostCurrency      string
	Inserted          bool
	Priced            bool
	WriteFailed       bool
	Late              bool
}

// TurnUsageReconciler 迟到步级入账的幂等对账回调，由 turnID + ledgerID 唯一去重。
// 仅同步会话/报告/定时任务用量统计，绝不重复扣配额或重复写账本。
type TurnUsageReconciler func(turnID, ledgerID string, delta TurnUsageDelta, rec TurnStepRecord)

// TurnUsageReconcileKey 返回 turnID + ledgerID 的归一化幂等对账键。
func TurnUsageReconcileKey(turnID, ledgerID string) string {
	return strings.TrimSpace(turnID) + "\x00" + strings.TrimSpace(ledgerID)
}

// TurnUsageSnapshot 回合级费用与 Token 汇总只读快照。
type TurnUsageSnapshot struct {
	InputTokens             int64              `json:"input_tokens"`
	CacheReadTokens         int64              `json:"cache_read_input_tokens"`
	CacheWriteTokens        int64              `json:"cache_creation_input_tokens"`
	OutputTokens            int64              `json:"output_tokens"`
	WeightedTokens          float64            `json:"weighted_tokens"`
	TotalCostUSD            float64            `json:"total_cost_usd"`
	CostByCurrency          map[string]float64 `json:"costs_by_currency,omitempty"`
	MainCostUSD             float64            `json:"main_cost_usd"`
	SubagentCostUSD         float64            `json:"subagent_cost_usd"`
	MainCostsByCurrency     map[string]float64 `json:"main_costs_by_currency,omitempty"`
	SubagentCostsByCurrency map[string]float64 `json:"subagent_costs_by_currency,omitempty"`
	TotalSteps              int                `json:"total_steps"`
	PricedSteps             int                `json:"priced_steps"`
	FreeSteps               int                `json:"free_steps"`
	UnpricedSteps           int                `json:"unpriced_steps"`
	WriteFailedSteps        int                `json:"write_failed_steps"`
	DuplicateSteps          int                `json:"duplicate_steps"`
	LateSteps               int                `json:"late_steps"`
	PendingSteps            int                `json:"pending_steps"`
	Closed                  bool               `json:"closed"`
	Incomplete              bool               `json:"incomplete"`
	CostStatus              string             `json:"cost_status"`
}

// TotalInputTokens 返回含缓存读写在内的总输入 Token 数（与 agent_chat.go touchAfterTurn 口径一致）。
func (s TurnUsageSnapshot) TotalInputTokens() int64 {
	return s.InputTokens + s.CacheReadTokens + s.CacheWriteTokens
}

// TurnUsageDelta 自上次结算以来新增的未应用增量（幂等补偿用，防止重复累加 touchAfterTurn）。
type TurnUsageDelta struct {
	HasNewUsage      bool
	InputTokens      int64 // 已含 cache_read + cache_write，可直接传入 touchAfterTurn
	RawInputTokens   int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	OutputTokens     int64
	CostUSD          float64
	NewSteps         int
	Snapshot         TurnUsageSnapshot
}

// TurnUsageAccumulator 回合级步级费用汇总器，与 LLMRouteEntry 共享同一指针引用。
// 该模块仅做内存聚合与幂等对账，绝不再次扣配额或重复写账本。
type TurnUsageAccumulator struct {
	mu                      sync.Mutex
	draining                bool
	closed                  bool
	timedOut                bool
	incomplete              bool
	inFlight                int
	drainedCh               chan struct{}
	seenSteps               map[string]struct{}
	inputTokens             int64
	cacheReadTokens         int64
	cacheWriteTokens        int64
	outputTokens            int64
	weightedTokens          float64
	totalCostUSD            float64
	costByCurrency          map[string]float64
	mainCostUSD             float64
	subagentCostUSD         float64
	mainCostsByCurrency     map[string]float64
	subagentCostsByCurrency map[string]float64
	totalSteps              int
	pricedSteps             int
	freeSteps               int
	unpricedSteps           int
	writeFailedSteps        int
	duplicateSteps          int
	lateSteps               int

	// 已通过 ClaimUnappliedDelta 应用到会话汇总的基线，确保对账/重复调用幂等。
	appliedSteps      int
	appliedInput      int64
	appliedCacheRead  int64
	appliedCacheWrite int64
	appliedOutput     int64
	appliedCostUSD    float64

	turnID             string
	reconciler         TurnUsageReconciler
	extraReconcilers   []TurnUsageReconciler
	errReconcilers     []TurnUsageReconcilerErr
	recordedSteps      []recordedUsageStep
	lateReconciledKeys map[string]struct{}
	onCostReconciled   func(snap TurnUsageSnapshot, remainingPending int, allReconciled bool)
	onMissingCost      func(expectedSteps int, writeFailed bool)
}

// NewTurnUsageAccumulator 创建新的回合级费用汇总器。
func NewTurnUsageAccumulator() *TurnUsageAccumulator {
	return &TurnUsageAccumulator{
		seenSteps:               make(map[string]struct{}),
		costByCurrency:          make(map[string]float64),
		mainCostsByCurrency:     make(map[string]float64),
		subagentCostsByCurrency: make(map[string]float64),
		lateReconciledKeys:      make(map[string]struct{}),
	}
}

// RegisterLateReconciler 注册封口后迟到步（含 CloseAndWait 超时或 BeginStep()==false）的幂等对账回调。
// 回调按 turnID+ledgerID 去重，在释放内部锁后执行，绝不重复扣配额或重复写账本。
func (a *TurnUsageAccumulator) RegisterLateReconciler(turnID string, fn TurnUsageReconciler) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if strings.TrimSpace(turnID) != "" {
		a.turnID = strings.TrimSpace(turnID)
	}
	a.reconciler = fn
	if a.lateReconciledKeys == nil {
		a.lateReconciledKeys = make(map[string]struct{})
	}
	a.mu.Unlock()
}

// MarkIncomplete 显式将回合费用累加器标记为未完成（如 ReconcileRecordedSteps 出现失败或终态缺步）。
func (a *TurnUsageAccumulator) MarkIncomplete() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.incomplete = true
	a.mu.Unlock()
}

// SetOnCostReconciled 注册迟到步或重试对账成功后的通知回调（锁外调用）。
func (a *TurnUsageAccumulator) SetOnCostReconciled(fn func(snap TurnUsageSnapshot, remainingPending int, allReconciled bool)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.onCostReconciled = fn
	a.mu.Unlock()
}

func (a *TurnUsageAccumulator) allStepsReconciledLocked() bool {
	for i := range a.recordedSteps {
		if !a.recordedSteps[i].reconciled {
			return false
		}
	}
	return true
}

// StepStart 在响应写回/Flush 之前登记一个在途步级记账操作。
// 若回合已进入排空或终态关闭登记，标记 Incomplete=true 并返回 false。
func (a *TurnUsageAccumulator) StepStart() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.draining || a.closed {
		a.incomplete = true
		return false
	}
	a.inFlight++
	return true
}

// StepDone 释放一个在途步级记账计数；全部在途步完成后唤醒等待中的 CloseAndWait。
func (a *TurnUsageAccumulator) StepDone() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.inFlight > 0 {
		a.inFlight--
		if a.inFlight == 0 && a.drainedCh != nil {
			close(a.drainedCh)
			a.drainedCh = nil
		}
	}
	a.mu.Unlock()
}

// BeginStep 登记在途步并返回幂等（sync.Once）的释放函数，供 defer 在全部退出路径上安全调用。
func (a *TurnUsageAccumulator) BeginStep() (func(), bool) {
	if !a.StepStart() {
		return func() {}, false
	}
	var once sync.Once
	return func() {
		once.Do(a.StepDone)
	}, true
}

// RecordStepResult 记录单步入账结果（严格遵守 Inserted 幂等与未定价/免费/写失败区分）。
// 对封口后迟到步（CloseAndWait 超时或 BeginStep()==false）在注册了 late reconciler 时于锁外执行一次按 turnID+ledgerID 去重的对账回调。
func (a *TurnUsageAccumulator) RecordStepResult(rec TurnStepRecord) {
	if a == nil {
		return
	}
	var (
		reconcileFn       TurnUsageReconciler
		reconcileExtras   []TurnUsageReconciler
		reconcileErrFns   []TurnUsageReconcilerErr
		reconcileTurnID   string
		reconcileLedgerID string
		reconcileDelta    TurnUsageDelta
		onCostReconciled  func(snap TurnUsageSnapshot, remainingPending int, allReconciled bool)
		recordedIdx       int = -1
	)

	a.mu.Lock()
	if rec.WriteFailed {
		a.writeFailedSteps++
		a.incomplete = true
		late, steps, record := a.closed, a.totalSteps, a.onMissingCost
		a.mu.Unlock()
		if late && record != nil {
			record(steps, true)
		}
		return
	}
	if !rec.Inserted {
		a.duplicateSteps++
		a.mu.Unlock()
		return
	}
	if a.seenSteps == nil {
		a.seenSteps = make(map[string]struct{})
	}
	key := strings.TrimSpace(rec.StepKey)
	if key != "" {
		if _, dup := a.seenSteps[key]; dup {
			a.duplicateSteps++
			a.mu.Unlock()
			return
		}
		a.seenSteps[key] = struct{}{}
	}
	isLate := a.closed || rec.Late
	if isLate {
		a.lateSteps++
		a.incomplete = true
	}
	a.totalSteps++
	a.inputTokens += rec.InputTokens
	a.cacheReadTokens += rec.CacheReadTokens
	a.cacheWriteTokens += rec.CacheWriteTokens
	a.outputTokens += rec.OutputTokens
	a.weightedTokens += rec.WeightedTokens

	cur := strings.ToUpper(strings.TrimSpace(rec.CostCurrency))
	if cur == "" {
		cur = store.AgentQuotaCurrencyCNY
	}
	usd := ConvertCurrency(rec.CostAmount, cur, store.AgentQuotaCurrencyUSD)
	a.totalCostUSD += usd
	if rec.Priced {
		a.costByCurrency[cur] += rec.CostAmount
	}

	isSubRole := strings.TrimSpace(rec.RoleKind) == "subagent" || rec.SubagentFallback
	if isSubRole {
		a.subagentCostUSD += usd
		if rec.Priced {
			a.subagentCostsByCurrency[cur] += rec.CostAmount
		}
	} else {
		a.mainCostUSD += usd
		if rec.Priced {
			a.mainCostsByCurrency[cur] += rec.CostAmount
		}
	}

	switch {
	case !rec.Priced:
		a.unpricedSteps++
	case rec.CostAmount == 0:
		a.freeSteps++
	default:
		a.pricedSteps++
	}

	tid := strings.TrimSpace(rec.TurnID)
	if tid == "" {
		tid = a.turnID
	}
	lid := strings.TrimSpace(rec.LedgerID)
	if lid == "" {
		lid = key
	}
	stepDelta := TurnUsageDelta{
		HasNewUsage:      true,
		InputTokens:      rec.InputTokens + rec.CacheReadTokens + rec.CacheWriteTokens,
		RawInputTokens:   rec.InputTokens,
		CacheReadTokens:  rec.CacheReadTokens,
		CacheWriteTokens: rec.CacheWriteTokens,
		OutputTokens:     rec.OutputTokens,
		CostUSD:          usd,
		NewSteps:         1,
		Snapshot:         a.snapshotLocked(),
	}
	recordedIdx = len(a.recordedSteps)
	a.recordedSteps = append(a.recordedSteps, recordedUsageStep{
		turnID:   tid,
		ledgerID: lid,
		delta:    stepDelta,
		rec:      rec,
	})

	if isLate && (a.reconciler != nil || len(a.extraReconcilers) > 0 || len(a.errReconcilers) > 0) {
		if a.lateReconciledKeys == nil {
			a.lateReconciledKeys = make(map[string]struct{})
		}
		rKey := TurnUsageReconcileKey(tid, lid)
		if _, already := a.lateReconciledKeys[rKey]; !already {
			reconcileFn = a.reconciler
			if len(a.extraReconcilers) > 0 {
				reconcileExtras = append([]TurnUsageReconciler(nil), a.extraReconcilers...)
			}
			if len(a.errReconcilers) > 0 {
				reconcileErrFns = append([]TurnUsageReconcilerErr(nil), a.errReconcilers...)
			}
			reconcileTurnID = tid
			reconcileLedgerID = lid
			reconcileDelta = stepDelta
			onCostReconciled = a.onCostReconciled
			// 无可报错回调时按原语义立即推进基线；存在可报错回调时仅在全部返回 nil 后才推进。
			if len(reconcileErrFns) == 0 {
				a.lateReconciledKeys[rKey] = struct{}{}
				a.recordedSteps[recordedIdx].reconciled = true
				a.appliedSteps++
				a.appliedInput += rec.InputTokens
				a.appliedCacheRead += rec.CacheReadTokens
				a.appliedCacheWrite += rec.CacheWriteTokens
				a.appliedOutput += rec.OutputTokens
				a.appliedCostUSD += usd
			}
		}
	}
	a.mu.Unlock()

	if reconcileFn != nil || len(reconcileExtras) > 0 || len(reconcileErrFns) > 0 {
		allOK := true
		for _, fn := range reconcileErrFns {
			if err := fn(reconcileTurnID, reconcileLedgerID, reconcileDelta, rec); err != nil {
				allOK = false
				logger.Warn("agent turn-usage: 迟到步用量对账失败，保留未对账状态供重试: " + err.Error())
			}
		}
		if reconcileFn != nil {
			reconcileFn(reconcileTurnID, reconcileLedgerID, reconcileDelta, rec)
		}
		for _, fn := range reconcileExtras {
			fn(reconcileTurnID, reconcileLedgerID, reconcileDelta, rec)
		}
		if len(reconcileErrFns) > 0 && allOK {
			a.mu.Lock()
			rKey := TurnUsageReconcileKey(reconcileTurnID, reconcileLedgerID)
			if a.lateReconciledKeys == nil {
				a.lateReconciledKeys = make(map[string]struct{})
			}
			if _, already := a.lateReconciledKeys[rKey]; !already {
				a.lateReconciledKeys[rKey] = struct{}{}
				if recordedIdx >= 0 && recordedIdx < len(a.recordedSteps) {
					a.recordedSteps[recordedIdx].reconciled = true
				}
				a.appliedSteps++
				a.appliedInput += rec.InputTokens
				a.appliedCacheRead += rec.CacheReadTokens
				a.appliedCacheWrite += rec.CacheWriteTokens
				a.appliedOutput += rec.OutputTokens
				a.appliedCostUSD += usd
			}
			a.mu.Unlock()
		}
		if allOK && onCostReconciled != nil {
			a.mu.Lock()
			snap := a.snapshotLocked()
			remPending := a.inFlight
			if !rec.Late && remPending > 0 {
				remPending--
			}
			allRec := a.allStepsReconciledLocked()
			cb := a.onCostReconciled
			a.mu.Unlock()
			if cb != nil {
				cb(snap, remPending, allRec)
			}
		}
	}
}

// CloseAndWait 进入排空态拒绝新步骤登记，并在有界时间内等待已开始的在途步完成；
// 排空窗口内按时完成的在途步不会误标为 incomplete，等待结束或超时后才置 closed=true。
// timeout <= 0 时使用 DefaultTurnUsageWaitTimeout（5s，与单步 DB 写超时一致）。
// 超时后显式标记 Incomplete=true，后续迟到完成步仍可经 RecordStepResult + ClaimUnappliedDelta 幂等对账。
func (a *TurnUsageAccumulator) CloseAndWait(timeout time.Duration) TurnUsageSnapshot {
	if a == nil {
		return TurnUsageSnapshot{CostStatus: TurnCostStatusNone}
	}
	if timeout <= 0 {
		timeout = DefaultTurnUsageWaitTimeout
	}
	a.mu.Lock()
	a.draining = true
	if a.inFlight == 0 {
		a.draining = false
		a.closed = true
		snap := a.snapshotLocked()
		a.mu.Unlock()
		return snap
	}
	if a.drainedCh == nil {
		a.drainedCh = make(chan struct{})
	}
	ch := a.drainedCh
	a.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		a.mu.Lock()
		a.draining = false
		a.closed = true
		snap := a.snapshotLocked()
		a.mu.Unlock()
		return snap
	case <-timer.C:
		a.mu.Lock()
		a.draining = false
		a.closed = true
		if a.inFlight > 0 {
			a.timedOut = true
			a.incomplete = true
		}
		snap := a.snapshotLocked()
		a.mu.Unlock()
		return snap
	}
}

// Snapshot 返回当前汇总快照的深拷贝。
func (a *TurnUsageAccumulator) Snapshot() TurnUsageSnapshot {
	if a == nil {
		return TurnUsageSnapshot{CostStatus: TurnCostStatusNone}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshotLocked()
}

// ClaimUnappliedDelta 计算并原子认领自上次结算以来的新增用量差值，保证 touchAfterTurn 不重复累加。
func (a *TurnUsageAccumulator) ClaimUnappliedDelta() TurnUsageDelta {
	if a == nil {
		return TurnUsageDelta{Snapshot: TurnUsageSnapshot{CostStatus: TurnCostStatusNone}}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	snap := a.snapshotLocked()
	newSteps := a.totalSteps - a.appliedSteps
	if newSteps <= 0 {
		return TurnUsageDelta{HasNewUsage: false, Snapshot: snap}
	}
	rawIn := a.inputTokens - a.appliedInput
	cacheRead := a.cacheReadTokens - a.appliedCacheRead
	cacheWrite := a.cacheWriteTokens - a.appliedCacheWrite
	out := a.outputTokens - a.appliedOutput
	costUSD := a.totalCostUSD - a.appliedCostUSD

	a.appliedSteps = a.totalSteps
	a.appliedInput = a.inputTokens
	a.appliedCacheRead = a.cacheReadTokens
	a.appliedCacheWrite = a.cacheWriteTokens
	a.appliedOutput = a.outputTokens
	a.appliedCostUSD = a.totalCostUSD

	return TurnUsageDelta{
		HasNewUsage:      true,
		InputTokens:      rawIn + cacheRead + cacheWrite,
		RawInputTokens:   rawIn,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		OutputTokens:     out,
		CostUSD:          costUSD,
		NewSteps:         newSteps,
		Snapshot:         snap,
	}
}

// ReconcileDelta 为迟到步对账提供幂等增量认领入口（与 ClaimUnappliedDelta 等价）。
func (a *TurnUsageAccumulator) ReconcileDelta() TurnUsageDelta {
	return a.ClaimUnappliedDelta()
}

func (a *TurnUsageAccumulator) snapshotLocked() TurnUsageSnapshot {
	snap := TurnUsageSnapshot{
		InputTokens:             a.inputTokens,
		CacheReadTokens:         a.cacheReadTokens,
		CacheWriteTokens:        a.cacheWriteTokens,
		OutputTokens:            a.outputTokens,
		WeightedTokens:          a.weightedTokens,
		TotalCostUSD:            a.totalCostUSD,
		CostByCurrency:          cloneFloatMap(a.costByCurrency),
		MainCostUSD:             a.mainCostUSD,
		SubagentCostUSD:         a.subagentCostUSD,
		MainCostsByCurrency:     cloneFloatMap(a.mainCostsByCurrency),
		SubagentCostsByCurrency: cloneFloatMap(a.subagentCostsByCurrency),
		TotalSteps:              a.totalSteps,
		PricedSteps:             a.pricedSteps,
		FreeSteps:               a.freeSteps,
		UnpricedSteps:           a.unpricedSteps,
		WriteFailedSteps:        a.writeFailedSteps,
		DuplicateSteps:          a.duplicateSteps,
		LateSteps:               a.lateSteps,
		PendingSteps:            a.inFlight,
		Closed:                  a.closed,
		Incomplete:              a.incomplete,
	}
	snap.CostStatus = deriveTurnCostStatus(snap)
	return snap
}

func deriveTurnCostStatus(s TurnUsageSnapshot) string {
	switch {
	case s.WriteFailedSteps > 0:
		return TurnCostStatusWriteFailed
	case s.Incomplete:
		return TurnCostStatusIncomplete
	case s.UnpricedSteps > 0:
		return TurnCostStatusUnpriced
	case s.PricedSteps > 0 || s.TotalCostUSD > 0:
		return TurnCostStatusPriced
	case s.FreeSteps > 0:
		return TurnCostStatusFree
	default:
		return TurnCostStatusNone
	}
}

func cloneFloatMap(src map[string]float64) map[string]float64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]float64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// PatchTerminalUsageEvent 在 switchTerminal 捕获之前原地回填 done / max_turns_paused 事件的完整 ev.Data。
// 保留一切未知字段；对 error / stopped / session_storage_failed 永不修改且永不伪造 done 事件。
// 当 usingLLMRouter 且事件自身已有正 total_cost_usd 时（混跑旧引擎），保持原值绝不重复累计。
func PatchTerminalUsageEvent(ev *AgentSSEEvent, snap TurnUsageSnapshot, usingLLMRouter bool) (inTok, outTok int64, costUSD float64) {
	if ev == nil || (ev.Event != "done" && ev.Event != "max_turns_paused") {
		if usingLLMRouter {
			return snap.TotalInputTokens(), snap.OutputTokens, snap.TotalCostUSD
		}
		return 0, 0, 0
	}

	var dataMap map[string]any
	trimmed := strings.TrimSpace(string(ev.Data))
	if trimmed != "" && trimmed != "null" {
		_ = json.Unmarshal([]byte(trimmed), &dataMap)
	}
	if dataMap == nil {
		dataMap = make(map[string]any)
	}

	existingCost, hasExistingCost := jsonNumberFloat(dataMap["total_cost_usd"])
	var existingIn, existingCacheRead, existingCacheWrite, existingOut int64
	usageMap, _ := dataMap["usage"].(map[string]any)
	if usageMap != nil {
		existingIn, _ = jsonNumberInt64(usageMap["input_tokens"])
		existingCacheRead, _ = jsonNumberInt64(usageMap["cache_read_input_tokens"])
		existingCacheWrite, _ = jsonNumberInt64(usageMap["cache_creation_input_tokens"])
		existingOut, _ = jsonNumberInt64(usageMap["output_tokens"])
	}
	existingTotalIn := existingIn + existingCacheRead + existingCacheWrite

	if !usingLLMRouter {
		return existingTotalIn, existingOut, existingCost
	}
	dataMap["cost_version"] = snap.TotalSteps
	if hasExistingCost && existingCost > 0 {
		// 混跑旧引擎时保留原正费用与 token，但绝不吞掉费用不完整/未定价/写账失败状态标记。
		if snap.Incomplete || snap.UnpricedSteps > 0 || snap.WriteFailedSteps > 0 {
			dataMap["cost_status"] = snap.CostStatus
			if snap.Incomplete {
				dataMap["cost_incomplete"] = true
			}
			if snap.UnpricedSteps > 0 {
				dataMap["unpriced_steps"] = snap.UnpricedSteps
			}
			if snap.WriteFailedSteps > 0 {
				dataMap["write_failed_steps"] = snap.WriteFailedSteps
			}
		}
		if patched, err := json.Marshal(dataMap); err == nil {
			ev.Data = patched
		}
		return existingTotalIn, existingOut, existingCost
	}

	if snap.TotalSteps > 0 || snap.TotalCostUSD > 0 || snap.WriteFailedSteps > 0 || snap.Incomplete {
		dataMap["total_cost_usd"] = snap.TotalCostUSD
		if usageMap == nil {
			usageMap = make(map[string]any)
		}
		if snap.TotalSteps > 0 {
			usageMap["input_tokens"] = snap.InputTokens
			usageMap["cache_read_input_tokens"] = snap.CacheReadTokens
			usageMap["cache_creation_input_tokens"] = snap.CacheWriteTokens
			usageMap["output_tokens"] = snap.OutputTokens
		}
		dataMap["usage"] = usageMap
		dataMap["cost_status"] = snap.CostStatus
		dataMap["cost_fx_rate_usd_cny"] = TurnUsageFXRateUSDTOCNY
		if snap.Incomplete {
			dataMap["cost_incomplete"] = true
		}
		if len(snap.CostByCurrency) > 0 {
			dataMap["costs_by_currency"] = snap.CostByCurrency
		}
		if snap.UnpricedSteps > 0 {
			dataMap["unpriced_steps"] = snap.UnpricedSteps
		}
		if snap.WriteFailedSteps > 0 {
			dataMap["write_failed_steps"] = snap.WriteFailedSteps
		}
		if snap.MainCostUSD > 0 || len(snap.MainCostsByCurrency) > 0 {
			dataMap["main_cost_usd"] = snap.MainCostUSD
		}
		if snap.SubagentCostUSD > 0 || len(snap.SubagentCostsByCurrency) > 0 {
			dataMap["subagent_cost_usd"] = snap.SubagentCostUSD
		}
		if patched, err := json.Marshal(dataMap); err == nil {
			ev.Data = patched
		}
	}

	if snap.TotalSteps > 0 {
		return snap.TotalInputTokens(), snap.OutputTokens, snap.TotalCostUSD
	}
	return existingTotalIn, existingOut, snap.TotalCostUSD
}

// ShouldSkipPiDoneUsageFallback 指示走 Go LLMRouter 时是否忽略 Pi 终态 done.Usage 的临时估算回退。
func ShouldSkipPiDoneUsageFallback(usingLLMRouter bool) bool {
	return usingLLMRouter
}

func hasNonZeroTerminalUsage(ev *AgentSSEEvent) bool {
	if ev == nil || len(ev.Data) == 0 {
		return false
	}
	var m map[string]any
	if json.Unmarshal(ev.Data, &m) != nil {
		return false
	}
	if c, ok := jsonNumberFloat(m["total_cost_usd"]); ok && c > 0 {
		return true
	}
	if um, ok := m["usage"].(map[string]any); ok {
		for _, k := range []string{"input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "output_tokens"} {
			if v, ok := jsonNumberInt64(um[k]); ok && v > 0 {
				return true
			}
		}
	}
	return false
}

// SettleTerminalUsage 统一执行回合终态结算（done / max_turns_paused / stopped / error / session_storage_failed）：
// 先关闭登记并有界等待在途步完成，仅在真实收到 done / max_turns_paused 时原地补全 ev.Data，
// 当 usingLLMRouter 且仍有在途步或零已入账步但伴随非零临时 done 用量时，显式标记 cost_status=incomplete 与 cost_incomplete=true，
// 绝不为失败/取消/存储失败伪造 done 事件，并返回幂等可应用的用量增量。
func SettleTerminalUsage(acc *TurnUsageAccumulator, ev *AgentSSEEvent, terminalEvent string, usingLLMRouter bool, timeout time.Duration) (TurnUsageSnapshot, TurnUsageDelta) {
	snap := acc.CloseAndWait(timeout)
	if usingLLMRouter && (terminalEvent == "done" || terminalEvent == "max_turns_paused") {
		if snap.PendingSteps > 0 || (snap.TotalSteps == 0 && hasNonZeroTerminalUsage(ev)) {
			acc.MarkIncomplete()
			snap.Incomplete = true
			if snap.WriteFailedSteps == 0 {
				snap.CostStatus = TurnCostStatusIncomplete
			}
		}
	}
	if usingLLMRouter && acc != nil && acc.onMissingCost != nil && (snap.PendingSteps > 0 || snap.WriteFailedSteps > 0 || (snap.TotalSteps == 0 && snap.Incomplete)) {
		acc.onMissingCost(max(1, snap.TotalSteps+snap.PendingSteps), snap.WriteFailedSteps > 0)
	}
	if ev != nil && (terminalEvent == "done" || terminalEvent == "max_turns_paused") {
		PatchTerminalUsageEvent(ev, snap, usingLLMRouter)
	}
	return snap, acc.ClaimUnappliedDelta()
}

func jsonNumberFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	case json.Number:
		f, err := n.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func jsonNumberInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return i, true
	default:
		return 0, false
	}
}

// unattendedChatUsage 汇总无人值守对话累计用量（含 cache 读写；step_usage 与 done/max_turns_paused 严禁相加）。
type unattendedChatUsage struct {
	InputTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	OutputTokens     int64
	CostUSD          float64
	CostIncomplete   bool
	Reconciled       bool
}

func (u unattendedChatUsage) totalInputTokens() int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

type unattendedUsageTracker struct {
	stepAcc          unattendedChatUsage
	termUsage        unattendedChatUsage
	sawTerminalUsage bool
	seenSteps        map[string]struct{}
}

func newUnattendedUsageTracker() *unattendedUsageTracker {
	return &unattendedUsageTracker{seenSteps: make(map[string]struct{})}
}

func (t *unattendedUsageTracker) observeStepAndReconcile(data json.RawMessage, extras []TurnUsageReconciler) {
	t.observeStepAndReconcileErr(data, extras, nil)
}

func (t *unattendedUsageTracker) observeStepAndReconcileErr(data json.RawMessage, extras []TurnUsageReconciler, errExtras []TurnUsageReconcilerErr) {
	var d struct {
		TurnID                   string  `json:"turn_id"`
		StepID                   string  `json:"step_id"`
		LedgerID                 string  `json:"ledger_id"`
		Inserted                 *bool   `json:"inserted"`
		Recorded                 *bool   `json:"recorded"`
		WriteFailed              bool    `json:"write_failed"`
		InputTokens              int64   `json:"input_tokens"`
		CacheReadInputTokens     int64   `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64   `json:"cache_creation_input_tokens"`
		OutputTokens             int64   `json:"output_tokens"`
		CostAmount               float64 `json:"cost_amount"`
		CostCurrency             string  `json:"cost_currency"`
		CostUSD                  float64 `json:"cost_usd"`
		Priced                   *bool   `json:"priced"`
		RoleKind                 string  `json:"role_kind"`
	}
	if json.Unmarshal(data, &d) != nil {
		return
	}
	if d.WriteFailed {
		t.stepAcc.CostIncomplete = true
		return
	}
	if (d.Inserted != nil && !*d.Inserted) || (d.Recorded != nil && !*d.Recorded) {
		return
	}
	sid := strings.TrimSpace(d.LedgerID)
	if sid == "" {
		sid = strings.TrimSpace(d.StepID)
	}
	if sid != "" {
		if _, dup := t.seenSteps[sid]; dup {
			return
		}
		t.seenSteps[sid] = struct{}{}
	}
	stepCostUSD := 0.0
	if d.CostUSD > 0 {
		stepCostUSD = d.CostUSD
	} else if d.CostAmount > 0 {
		stepCostUSD = ConvertCurrency(d.CostAmount, d.CostCurrency, store.AgentQuotaCurrencyUSD)
	}
	t.stepAcc.InputTokens += d.InputTokens
	t.stepAcc.CacheReadTokens += d.CacheReadInputTokens
	t.stepAcc.CacheWriteTokens += d.CacheCreationInputTokens
	t.stepAcc.OutputTokens += d.OutputTokens
	t.stepAcc.CostUSD += stepCostUSD

	if (len(extras) > 0 || len(errExtras) > 0) && d.Recorded != nil && *d.Recorded && sid != "" {
		priced := d.Priced != nil && *d.Priced
		delta := TurnUsageDelta{
			HasNewUsage:      true,
			InputTokens:      d.InputTokens + d.CacheReadInputTokens + d.CacheCreationInputTokens,
			RawInputTokens:   d.InputTokens,
			CacheReadTokens:  d.CacheReadInputTokens,
			CacheWriteTokens: d.CacheCreationInputTokens,
			OutputTokens:     d.OutputTokens,
			CostUSD:          stepCostUSD,
			NewSteps:         1,
		}
		rec := TurnStepRecord{
			TurnID:           d.TurnID,
			LedgerID:         sid,
			StepKey:          d.StepID,
			RoleKind:         d.RoleKind,
			InputTokens:      d.InputTokens,
			CacheReadTokens:  d.CacheReadInputTokens,
			CacheWriteTokens: d.CacheCreationInputTokens,
			OutputTokens:     d.OutputTokens,
			CostAmount:       d.CostAmount,
			CostCurrency:     d.CostCurrency,
			Inserted:         true,
			Priced:           priced,
		}
		allOK := true
		for _, fn := range errExtras {
			if err := fn(d.TurnID, sid, delta, rec); err != nil {
				allOK = false
				t.stepAcc.CostIncomplete = true
				logger.Warn("agent unattended: 步级用量对账失败: " + err.Error())
			}
		}
		for _, fn := range extras {
			fn(d.TurnID, sid, delta, rec)
		}
		if allOK {
			t.stepAcc.Reconciled = true
		}
	}
}

func (t *unattendedUsageTracker) observeTerminal(data json.RawMessage) {
	var d struct {
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
		} `json:"usage"`
		TotalCostUSD   float64 `json:"total_cost_usd"`
		CostIncomplete bool    `json:"cost_incomplete"`
		CostStatus     string  `json:"cost_status"`
	}
	if json.Unmarshal(data, &d) == nil {
		t.sawTerminalUsage = true
		t.termUsage.InputTokens = d.Usage.InputTokens
		t.termUsage.CacheReadTokens = d.Usage.CacheReadInputTokens
		t.termUsage.CacheWriteTokens = d.Usage.CacheCreationInputTokens
		t.termUsage.OutputTokens = d.Usage.OutputTokens
		t.termUsage.CostUSD = d.TotalCostUSD
		t.termUsage.CostIncomplete = d.CostIncomplete || d.CostStatus == TurnCostStatusIncomplete || d.CostStatus == TurnCostStatusWriteFailed
	}
}

func (t *unattendedUsageTracker) resolve() unattendedChatUsage {
	if !t.sawTerminalUsage {
		return t.stepAcc
	}
	out := t.termUsage
	if t.stepAcc.CostIncomplete {
		out.CostIncomplete = true
	}
	if t.stepAcc.Reconciled {
		out.Reconciled = true
	}
	// 仅在终态缺项且 step_usage 已累计到更完整数据时回填，绝不将 step_usage 与 done 相加两次。
	if out.totalInputTokens() == 0 && t.stepAcc.totalInputTokens() > 0 {
		out.InputTokens = t.stepAcc.InputTokens
		out.CacheReadTokens = t.stepAcc.CacheReadTokens
		out.CacheWriteTokens = t.stepAcc.CacheWriteTokens
	}
	if out.OutputTokens == 0 && t.stepAcc.OutputTokens > 0 {
		out.OutputTokens = t.stepAcc.OutputTokens
	}
	if out.CostUSD <= 0 && t.stepAcc.CostUSD > 0 {
		out.CostUSD = t.stepAcc.CostUSD
	}
	return out
}
