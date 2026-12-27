package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

const (
	// DefaultWatchIntervalSec /watch 默认轮询间隔（秒）。
	DefaultWatchIntervalSec = 120
	// MinWatchIntervalSec /watch 允许的最小轮询间隔（秒）。
	MinWatchIntervalSec = 30
	// MaxWatchIntervalSec /watch 允许的最大轮询间隔（秒）。
	MaxWatchIntervalSec = 3600
	// DefaultWatchMaxRounds /watch 默认最大执行轮数。
	DefaultWatchMaxRounds = 5
	// MaxWatchMaxRounds /watch 允许的最大执行轮数。
	MaxWatchMaxRounds = 20
	// MaxWatchDuration /watch 允许的最长存活时长。
	MaxWatchDuration = 24 * time.Hour
	// MaxActiveWatchesPerUser 单用户允许的最大活跃 /watch 数量。
	MaxActiveWatchesPerUser = 10
	// DefaultWatchTickInterval /watch 调度循环扫描周期。
	DefaultWatchTickInterval = 15 * time.Second
)

var (
	// ErrWatchValidation 表示 /watch 参数不合法（HTTP 400）。
	ErrWatchValidation = errors.New("watch_validation_error")
	// ErrWatchNotFound 表示监测任务不存在或不属于当前用户（HTTP 404）。
	ErrWatchNotFound = errors.New("watch_not_found")
	// ErrWatchForbidden 表示非创建者或系统会话禁止操作 /watch（HTTP 403）。
	ErrWatchForbidden = errors.New("watch_forbidden")
	// ErrWatchLimitReached 表示用户活跃 /watch 数量达到上限（HTTP 429）。
	ErrWatchLimitReached = errors.New("watch_limit_reached")
)

// WatchCreateRequest 是 POST /api/agent/sessions/:id/watches 的请求体。
type WatchCreateRequest struct {
	Prompt        string  `json:"prompt"`
	IntervalSec   int     `json:"interval_sec,omitempty"`
	MaxRounds     int     `json:"max_rounds,omitempty"`
	MaxCostUSD    float64 `json:"max_cost_usd,omitempty"`
	ExpiresAt     string  `json:"expires_at,omitempty"`
	DurationSec   int     `json:"duration_sec,omitempty"`
	StopCondition string  `json:"stop_condition,omitempty"`
}

// WatchView 是返回给前端的监测任务视图（包含最近执行轮次明细）。
type WatchView struct {
	store.AgentSessionWatchRecord
	Rounds []store.AgentSessionWatchRoundRecord `json:"rounds"`
}

// WatchRoundOutcome 表示单轮只读监测执行结果。
type WatchRoundOutcome struct {
	Summary string
	CostUSD float64
	StopMet bool
	Err     error
}

// WatchRoundExecutor 定义单轮只读监测执行器（绝不携带 system:schedule / remediation / wecom notify 令牌）。
type WatchRoundExecutor func(ctx context.Context, watch *store.AgentSessionWatchRecord, sess *AgentSession, principal *store.Principal, scope *AgentExecutionScope, roundNo int) WatchRoundOutcome

// AgentWatchService 管理有界 /watch 只读监测任务与 HA Leader 单活调度循环。
type AgentWatchService struct {
	repo               store.AgentWatchRepository
	sessions           *AgentSessionStore
	agent              *AgentService
	podName            string
	tickInterval       time.Duration
	nowFn              func() time.Time
	isLeaderFn         func() bool
	isTurnBusyFn       func(sessionID string) bool
	resolvePrincipalFn func(ctx context.Context, userID string) (*store.Principal, error)
	checkQuotaFn       func(ctx context.Context, principal *store.Principal, sess *AgentSession) error
	roundExecFn        WatchRoundExecutor

	stopMu   sync.Mutex
	inflight map[string]context.CancelFunc

	memMu     sync.Mutex
	memWatch  map[string]*store.AgentSessionWatchRecord
	memRounds map[string][]store.AgentSessionWatchRoundRecord
}

// NewAgentWatchService 创建 /watch 监测服务实例。
func NewAgentWatchService(repo store.AgentWatchRepository, sessions *AgentSessionStore, agent *AgentService) *AgentWatchService {
	pod, _ := os.Hostname()
	svc := &AgentWatchService{
		repo:         repo,
		sessions:     sessions,
		agent:        agent,
		podName:      firstNonEmptyAnyString(pod, "kubea"),
		tickInterval: DefaultWatchTickInterval,
		nowFn:        func() time.Time { return time.Now().UTC() },
		isLeaderFn: func() bool {
			if ldr := GetHALeader(); ldr != nil {
				return ldr.IsLeader()
			}
			return true
		},
		isTurnBusyFn:       isSessionTurnActive,
		resolvePrincipalFn: defaultResolveLiveWatchPrincipal,
		inflight:           make(map[string]context.CancelFunc),
		memWatch:           make(map[string]*store.AgentSessionWatchRecord),
		memRounds:          make(map[string][]store.AgentSessionWatchRoundRecord),
	}
	svc.roundExecFn = svc.defaultExecuteWatchRound
	return svc
}

func defaultResolveLiveWatchPrincipal(ctx context.Context, userID string) (*store.Principal, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" || strings.HasPrefix(uid, "system:") {
		return nil, errors.New("invalid watch owner identity")
	}
	if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
		// 直查 IAM 仓储以实时感知用户禁用、权限收回与会话吊销，绝不使用过期缓存或 system:schedule。
		return rt.IAM.ResolvePrincipal(ctx, uid)
	}
	return nil, errors.New("iam runtime unavailable")
}

func (s *AgentWatchService) activeRepo() store.AgentWatchRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentWatchRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentWatchService) run(ctx context.Context) {
	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
				logger.Warn("监测任务调度失败: " + err.Error())
			}
		}
	}
}

func requireWatchCreator(sess *AgentSession, principal *store.Principal) (string, error) {
	if sess == nil {
		return "", ErrSessionNotFound
	}
	if IsSystemSession(sess) {
		return "", fmt.Errorf("%w: 系统会话不支持创建或管理 /watch", ErrWatchForbidden)
	}
	owner := strings.TrimSpace(sess.OwnerUserID)
	if owner == "" || strings.HasPrefix(owner, "system:") {
		return "", fmt.Errorf("%w: 无效的会话归属", ErrWatchForbidden)
	}
	if principal == nil {
		return "", fmt.Errorf("%w: 缺少认证主体", ErrWatchForbidden)
	}
	uid := strings.TrimSpace(principal.User.ID)
	if uid == "" || uid != owner {
		return "", fmt.Errorf("%w: 仅会话创建者可管理 /watch 监测任务", ErrWatchForbidden)
	}
	return uid, nil
}

// CreateWatch 为个人会话创建有界只读监测任务。
func (s *AgentWatchService) CreateWatch(ctx context.Context, sess *AgentSession, principal *store.Principal, req WatchCreateRequest) (*WatchView, error) {
	ownerUID, err := requireWatchCreator(sess, principal)
	if err != nil {
		return nil, err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, fmt.Errorf("%w: prompt 不能为空", ErrWatchValidation)
	}
	if len(prompt) > 4000 {
		return nil, fmt.Errorf("%w: prompt 不能超过 4000 字符", ErrWatchValidation)
	}
	intervalSec := req.IntervalSec
	if intervalSec == 0 {
		intervalSec = DefaultWatchIntervalSec
	}
	if intervalSec < MinWatchIntervalSec || intervalSec > MaxWatchIntervalSec {
		return nil, fmt.Errorf("%w: interval_sec 必须在 [%d, %d] 范围内", ErrWatchValidation, MinWatchIntervalSec, MaxWatchIntervalSec)
	}
	maxRounds := req.MaxRounds
	if maxRounds == 0 {
		maxRounds = DefaultWatchMaxRounds
	}
	if maxRounds < 1 || maxRounds > MaxWatchMaxRounds {
		return nil, fmt.Errorf("%w: max_rounds 必须在 [1, %d] 范围内", ErrWatchValidation, MaxWatchMaxRounds)
	}
	if req.MaxCostUSD < 0 {
		return nil, fmt.Errorf("%w: max_cost_usd 不能为负数", ErrWatchValidation)
	}
	stopCond := strings.TrimSpace(req.StopCondition)
	if len(stopCond) > 1000 {
		return nil, fmt.Errorf("%w: stop_condition 不能超过 1000 字符", ErrWatchValidation)
	}

	now := s.nowFn().UTC()
	var expiresAt time.Time
	if rawExp := strings.TrimSpace(req.ExpiresAt); rawExp != "" {
		parsed, perr := time.Parse(time.RFC3339, rawExp)
		if perr != nil {
			return nil, fmt.Errorf("%w: expires_at 必须是 RFC3339 格式", ErrWatchValidation)
		}
		expiresAt = parsed.UTC()
	} else if req.DurationSec > 0 {
		expiresAt = now.Add(time.Duration(req.DurationSec) * time.Second)
	} else {
		expiresAt = now.Add(time.Duration(intervalSec*maxRounds+60) * time.Second)
	}
	if !expiresAt.After(now) {
		return nil, fmt.Errorf("%w: expires_at 必须晚于当前时间", ErrWatchValidation)
	}
	if expiresAt.After(now.Add(MaxWatchDuration)) {
		return nil, fmt.Errorf("%w: expires_at 最长不能超过 24 小时", ErrWatchValidation)
	}

	activeCount, err := s.countActiveByOwner(ctx, ownerUID)
	if err != nil {
		return nil, err
	}
	if activeCount >= MaxActiveWatchesPerUser {
		return nil, fmt.Errorf("%w: 当前活跃监测任务已达上限 (%d)", ErrWatchLimitReached, MaxActiveWatchesPerUser)
	}

	rec := &store.AgentSessionWatchRecord{
		WatchID:         "wt-" + uuid.NewString()[:12],
		SessionID:       sess.ID,
		OwnerUserID:     ownerUID,
		Cluster:         strings.TrimSpace(sess.SourceCluster),
		Prompt:          prompt,
		IntervalSec:     intervalSec,
		MaxRounds:       maxRounds,
		CompletedRounds: 0,
		MaxCostUSD:      req.MaxCostUSD,
		SpentCostUSD:    0,
		StopCondition:   stopCond,
		Status:          store.WatchStatusActive,
		ExpiresAt:       expiresAt,
		NextRunAt:       now.Add(time.Duration(intervalSec) * time.Second),
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	saved, err := s.createWatchRecord(ctx, rec)
	if err != nil {
		return nil, err
	}
	return &WatchView{
		AgentSessionWatchRecord: *saved,
		Rounds:                  []store.AgentSessionWatchRoundRecord{},
	}, nil
}

// ListWatches 列出会话的 /watch 任务及轮次摘要（仅创建者可见）。
func (s *AgentWatchService) ListWatches(ctx context.Context, sess *AgentSession, principal *store.Principal, limit int) ([]WatchView, error) {
	ownerUID, err := requireWatchCreator(sess, principal)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var records []store.AgentSessionWatchRecord
	if repo := s.activeRepo(); repo != nil {
		records, err = repo.ListWatchesBySession(ctx, sess.ID, ownerUID, limit)
		if err != nil {
			return nil, err
		}
	} else {
		s.memMu.Lock()
		for _, rec := range s.memWatch {
			if rec.SessionID == sess.ID && rec.OwnerUserID == ownerUID {
				records = append(records, *rec)
			}
		}
		s.memMu.Unlock()
		sort.Slice(records, func(i, j int) bool {
			if !records[i].CreatedAt.Equal(records[j].CreatedAt) {
				return records[i].CreatedAt.After(records[j].CreatedAt)
			}
			return records[i].WatchID > records[j].WatchID
		})
		if len(records) > limit {
			records = records[:limit]
		}
	}
	views := make([]WatchView, 0, len(records))
	for _, r := range records {
		rounds, _ := s.listRounds(ctx, r.WatchID, 20)
		if rounds == nil {
			rounds = []store.AgentSessionWatchRoundRecord{}
		}
		views = append(views, WatchView{
			AgentSessionWatchRecord: r,
			Rounds:                  rounds,
		})
	}
	return views, nil
}

// CancelWatch 幂等取消监测任务（仅创建者），并立即取消正在执行中的轮次上下文。
func (s *AgentWatchService) CancelWatch(ctx context.Context, sess *AgentSession, principal *store.Principal, watchID string) (*store.AgentSessionWatchRecord, error) {
	ownerUID, err := requireWatchCreator(sess, principal)
	if err != nil {
		return nil, err
	}
	wid := strings.TrimSpace(watchID)
	if wid == "" {
		return nil, fmt.Errorf("%w: watch_id 不能为空", ErrWatchValidation)
	}
	existing, err := s.getWatchRecord(ctx, wid)
	if err != nil {
		return nil, err
	}
	if existing.SessionID != sess.ID || existing.OwnerUserID != ownerUID {
		return nil, ErrWatchNotFound
	}
	updated, err := s.cancelWatchRecord(ctx, wid, ownerUID, "cancelled_by_user", s.nowFn().UTC())
	if err != nil {
		return nil, err
	}
	// 立即向本副本正在运行的轮次传播取消信号。
	s.stopMu.Lock()
	cancelFn := s.inflight[wid]
	s.stopMu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	return updated, nil
}

// Tick 执行一次到期 /watch 扫描；非 HA Leader 副本直接跳过。
func (s *AgentWatchService) Tick(ctx context.Context) error {
	if s == nil || (s.isLeaderFn != nil && !s.isLeaderFn()) {
		return nil
	}
	due, err := s.listDueWatches(ctx, s.nowFn().UTC(), 20)
	if err != nil {
		return err
	}
	var errs []error
	for i := range due {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if err := s.processDueWatch(ctx, &due[i], s.nowFn().UTC()); err != nil {
			errs = append(errs, fmt.Errorf("watch %s: %w", due[i].WatchID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *AgentWatchService) processDueWatch(parentCtx context.Context, w *store.AgentSessionWatchRecord, now time.Time) error {
	if w == nil || w.Status != store.WatchStatusActive {
		return nil
	}
	if !now.Before(w.ExpiresAt) {
		_, err := s.advanceWatch(parentCtx, w.WatchID, 0, 0, w.NextRunAt, store.WatchStatusExpired, "expired", now)
		return err
	}
	if w.CompletedRounds >= w.MaxRounds {
		_, err := s.advanceWatch(parentCtx, w.WatchID, 0, 0, w.NextRunAt, store.WatchStatusCompleted, "max_rounds_reached", now)
		return err
	}
	if w.MaxCostUSD > 0 && w.SpentCostUSD >= w.MaxCostUSD {
		_, err := s.advanceWatch(parentCtx, w.WatchID, 0, 0, w.NextRunAt, store.WatchStatusStoppedBudget, "max_cost_reached", now)
		return err
	}
	// 严禁以 system:schedule 身份运行 /watch。
	if strings.TrimSpace(w.OwnerUserID) == "" || strings.HasPrefix(strings.TrimSpace(w.OwnerUserID), "system:") {
		_, err := s.advanceWatch(parentCtx, w.WatchID, 0, 0, w.NextRunAt, store.WatchStatusStoppedRevoked, "invalid_owner", now)
		return err
	}

	// 计算确定性轮次槽位：多副本竞态看到同一个 next_run_at 时产生相同 round_no，由 (watch_id, round_no) 主键确保零重叠。
	interval := int64(w.IntervalSec)
	if interval <= 0 {
		interval = DefaultWatchIntervalSec
	}
	roundNo := int((w.NextRunAt.Unix() - w.CreatedAt.Unix()) / interval)
	if roundNo < 1 {
		roundNo = 1
	}
	// 每次认领使用新标识，旧任期即使在同一 Pod 重启也不能覆盖新结果。
	owner := s.podName + "-" + uuid.NewString()
	roundCtx, cancel := context.WithTimeout(parentCtx, min(w.ExpiresAt.Sub(now), store.WatchRoundLeaseTTL-30*time.Second))
	defer cancel()
	claimed, err := s.claimWatchRound(roundCtx, w.WatchID, roundNo, owner, w.NextRunAt, now)
	if err != nil || !claimed {
		return err
	}

	nextRunAt := now.Add(time.Duration(interval) * time.Second)
	if minNext := w.NextRunAt.Add(time.Duration(interval) * time.Second); nextRunAt.Before(minNext) {
		nextRunAt = minNext
	}

	finish := func(status, summary string, cost float64, nextStatus, reason string) error {
		ctx, stop := context.WithTimeout(context.WithoutCancel(parentCtx), 5*time.Second)
		defer stop()
		if roundCtx.Err() != nil {
			status, summary, nextStatus, reason = store.WatchRoundCancelled, "监测轮次已被取消", store.WatchStatusActive, ""
		}
		finishedAt := s.nowFn().UTC()
		if !finishedAt.Before(w.ExpiresAt) && nextStatus == store.WatchStatusActive {
			nextStatus, reason = store.WatchStatusExpired, "expired"
		}
		return s.settleWatchRound(ctx, store.WatchRoundSettlement{
			WatchID: w.WatchID, RoundNo: roundNo, LeaseOwner: owner, RoundStatus: status, Summary: summary, CostUSD: cost,
			FinishedAt: finishedAt, NextRunAt: nextRunAt, NextStatus: nextStatus, StopReason: reason,
		})
	}

	// 1. 检查会话是否仍存在且归属未变
	var sess *AgentSession
	if s.sessions != nil {
		sess = s.sessions.Get(w.SessionID)
	}
	if sess == nil || IsSystemSession(sess) || strings.TrimSpace(sess.OwnerUserID) != strings.TrimSpace(w.OwnerUserID) {
		return finish(store.WatchRoundFailed, "会话已删除或归属变更，监测已终止", 0, store.WatchStatusStoppedRevoked, "session_deleted_or_changed")
	}

	// 2. 每轮重建创建者实时只读 IAM 主体并复核权限（吊销/禁用立即终止）
	if s.resolvePrincipalFn == nil {
		return finish(store.WatchRoundFailed, "IAM 主体解析器未配置", 0, store.WatchStatusStoppedRevoked, "principal_resolver_missing")
	}
	principal, perr := s.resolvePrincipalFn(roundCtx, w.OwnerUserID)
	if perr != nil || principal == nil || !strings.EqualFold(strings.TrimSpace(principal.User.Status), "active") && strings.TrimSpace(principal.User.Status) != "" {
		return finish(store.WatchRoundFailed, "创建者账号已禁用或失效，监测已终止", 0, store.WatchStatusStoppedRevoked, "owner_disabled_or_revoked")
	}
	if !watchPrincipalHasChatAccess(principal, w.Cluster) {
		return finish(store.WatchRoundFailed, "创建者已失去 AI 对话权限，监测已终止", 0, store.WatchStatusStoppedRevoked, "owner_permission_revoked")
	}

	// 3. 每轮复核配额
	if s.checkQuotaFn != nil {
		if qerr := s.checkQuotaFn(roundCtx, principal, sess); qerr != nil {
			return finish(store.WatchRoundFailed, "配额已耗尽，监测已终止", 0, store.WatchStatusStoppedBudget, "quota_exceeded")
		}
	}

	// 4. 若会话存在活跃交互回合，本轮记录 skipped_busy，直接推进至 now + interval，绝不积压补跑
	if s.isTurnBusyFn != nil && s.isTurnBusyFn(w.SessionID) {
		return finish(store.WatchRoundSkippedBusy, "会话存在活跃交互回合，已跳过本轮（不积压补跑）", 0, store.WatchStatusActive, "")
	}

	// 5. 构建严格只读执行作用域（零自愈、零企微通知、零平台 Shell、零记忆写入）
	readOnlyScope := BuildWatchReadOnlyScope(principal, sess, w.WatchID, roundNo)

	s.stopMu.Lock()
	s.inflight[w.WatchID] = cancel
	s.stopMu.Unlock()
	defer func() {
		s.stopMu.Lock()
		delete(s.inflight, w.WatchID)
		s.stopMu.Unlock()
		cancel()
	}()

	// 入队后再次读取，覆盖其他副本及轮次登记前的取消。执行中持续检查，不依赖请求亲和性。
	current, err := s.getWatchRecord(roundCtx, w.WatchID)
	if err != nil || current.Status != store.WatchStatusActive || roundCtx.Err() != nil {
		cancel()
		return errors.Join(err, finish(store.WatchRoundCancelled, "", 0, store.WatchStatusActive, ""))
	}
	if repo := s.activeRepo(); repo != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-roundCtx.Done():
					return
				case <-ticker.C:
					rec, err := repo.GetWatch(roundCtx, w.WatchID)
					if err != nil || rec.Status != store.WatchStatusActive {
						if err != nil && roundCtx.Err() == nil {
							logger.Warn("读取 /watch 状态失败，取消本轮: " + err.Error())
						}
						cancel()
						return
					}
				}
			}
		}()
		defer func() { cancel(); <-done }()
	}
	execFn := s.roundExecFn
	if execFn == nil {
		execFn = s.defaultExecuteWatchRound
	}
	outcome := execFn(roundCtx, w, sess, principal, readOnlyScope, roundNo)
	finishedAt := s.nowFn().UTC()

	if outcome.Err != nil {
		return finish(store.WatchRoundFailed, "监测执行失败", outcome.CostUSD, store.WatchStatusStoppedError, "round_error")
	}

	projectedRounds := w.CompletedRounds + 1
	projectedCost := w.SpentCostUSD + outcome.CostUSD
	nextStatus := store.WatchStatusActive
	stopReason := ""
	switch {
	case w.MaxCostUSD > 0 && projectedCost >= w.MaxCostUSD:
		nextStatus = store.WatchStatusStoppedBudget
		stopReason = "max_cost_reached"
	case outcome.StopMet:
		nextStatus = store.WatchStatusCompleted
		stopReason = "stop_condition_met"
	case projectedRounds >= w.MaxRounds:
		nextStatus = store.WatchStatusCompleted
		stopReason = "max_rounds_reached"
	case !finishedAt.Before(w.ExpiresAt):
		nextStatus = store.WatchStatusExpired
		stopReason = "expired"
	}

	return finish(store.WatchRoundCompleted, outcome.Summary, outcome.CostUSD, nextStatus, stopReason)
}

func watchPrincipalHasChatAccess(p *store.Principal, cluster string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if c := strings.TrimSpace(cluster); c != "" {
		return HasExplicitClusterAgentChatPerm(p, c)
	}
	return HasClusterOrAnyPerm(p, "", "agent.chat", true)
}

// watchAllowedReadOnlyTools 为 /watch 专用只读诊断工具白名单（fail-closed：未列出的工具一律禁止）。
// 显式排除 propose_troubleshooting_experience、personal_memory_{write,delete}、send_wecom_notification、
// list_wecom_targets、probe_host、host_exec、host_file_read、remediate_* 及所有 k8s_* 写工具。
var watchAllowedReadOnlyTools = map[string]bool{
	"get_events":                        true,
	"query_logs":                        true,
	"query_metrics":                     true,
	"list_active_alerts":                true,
	"get_alert_context":                 true,
	"get_pod_metrics":                   true,
	"get_node_metrics":                  true,
	"get_pod_detail":                    true,
	"get_workload_topology":             true,
	"get_slo_status":                    true,
	"list_oom_dumps":                    true,
	"list_crds":                         true,
	"get_custom_resource":               true,
	"get_inspection_snapshot":           true,
	"list_hosts":                        true,
	"get_sla_error_details":             true,
	"get_pod_logs_k8s":                  true,
	"get_k8s_resource":                  true,
	"http_probe_readonly":               true,
	"get_secret_metadata":               true,
	"personal_memory_list":              true,
	"personal_memory_read":              true,
	"search_troubleshooting_experience": true,
}

func isWatchAllowedReadOnlyTool(name string) bool {
	n := strings.TrimSpace(name)
	n = strings.TrimPrefix(n, mcpToolPrefix)
	return watchAllowedReadOnlyTools[n]
}

// BuildWatchReadOnlyScope 构造 /watch 专用的只读执行作用域：
// 显式按白名单裁剪工具（剥离自愈、写操作、体验提案、企微通知、Host Exec/Probe 与记忆写入），
// 且绝不签发 RemediationRunToken / ScheduleNotifyToken 或使用 system:schedule 身份。
func BuildWatchReadOnlyScope(principal *store.Principal, sess *AgentSession, watchID string, roundNo int) *AgentExecutionScope {
	cluster := ""
	if sess != nil {
		cluster = strings.TrimSpace(sess.SourceCluster)
	}
	effCluster := normalizeExplicitCluster(cluster)
	allTools := ComputeAllowedMCPTools(principal, effCluster, "", false, false)
	readOnlyTools := make([]string, 0, len(allTools))
	for _, tool := range allTools {
		if !isWatchAllowedReadOnlyTool(tool) {
			continue
		}
		readOnlyTools = append(readOnlyTools, tool)
	}
	sort.Strings(readOnlyTools)

	var allowedClusters []string
	var allNS bool
	var allowedNS []string
	if effCluster != "" {
		allowedClusters = []string{effCluster}
	} else if principal != nil && (principal.IsSuperAdmin || principal.Breakglass || principal.AllClustersAllowed()) {
		allowedClusters = []string{"*"}
	} else if principal != nil {
		allowedClusters = authorizedAgentChatClusters(principal)
	}
	if principal != nil {
		if principal.IsSuperAdmin || principal.Breakglass {
			allNS = true
		} else if effCluster != "" {
			allNS = PrincipalAllNamespacesAllowed(principal, effCluster, "")
			allowedNS = PrincipalAllowedNamespaces(principal, effCluster, "")
		} else if len(allowedClusters) == 1 && allowedClusters[0] != "*" {
			allNS = PrincipalAllNamespacesAllowed(principal, allowedClusters[0], "")
			allowedNS = PrincipalAllowedNamespaces(principal, allowedClusters[0], "")
		}
	}

	return &AgentExecutionScope{
		UserID:              strings.TrimSpace(principal.User.ID),
		Actor:               firstNonEmptyAnyString(principal.User.Username, principal.User.ID),
		SessionID:           sess.ID,
		TurnID:              fmt.Sprintf("watch-%s-r%d", watchID, roundNo),
		IsSuperAdmin:        false,
		SystemKind:          "", // 绝不使用 system:schedule 或任何无人值守系统身份
		TargetCluster:       effCluster,
		AllowedClusters:     allowedClusters,
		AllNamespaces:       allNS,
		AllowedNamespaces:   allowedNS,
		AllowPlatformShell:  false,
		AllowMemoryWrite:    false,
		AllowedMCPTools:     readOnlyTools,
		ScopeVersion:        AgentScopeVersionV2,
		AuthMode:            AgentAuthModeWatch,
		ReadOnlyCeiling:     true,
		HasAnyWriteTool:     false,
		PermissionMode:      agentUnattendedPermissionMode,
		HostExecPolicy:      HostExecPolicyNone,
		HostExecTier0Policy: EffectiveAgentHostExecTier0Policy(),
		WatchID:             strings.TrimSpace(watchID),
		RBACVersion:         CurrentRBACVersionSnapshot(principal),
	}
}

func parseWatchRoundSSE(event string, data json.RawMessage, summaryBuf *strings.Builder, costUSD *float64) {
	switch event {
	case "message_delta":
		if summaryBuf.Len() < 2000 {
			if txt, ok := ShouldAccumulateRoundText(data); ok {
				summaryBuf.WriteString(txt)
			}
		}
	case "text":
		if summaryBuf.Len() < 2000 {
			var txt string
			if json.Unmarshal(data, &txt) == nil {
				summaryBuf.WriteString(txt)
			} else {
				var obj struct {
					Text  string `json:"text"`
					Delta string `json:"delta"`
				}
				if json.Unmarshal(data, &obj) == nil {
					summaryBuf.WriteString(firstNonEmptyAnyString(obj.Text, obj.Delta))
				}
			}
		}
	case "done":
		var m struct {
			TotalCostUSD float64 `json:"total_cost_usd"`
			CostUSD      float64 `json:"cost_usd"`
		}
		if json.Unmarshal(data, &m) == nil {
			if m.TotalCostUSD > 0 {
				*costUSD = m.TotalCostUSD
			} else if m.CostUSD > 0 {
				*costUSD = m.CostUSD
			}
		}
	}
}

func (s *AgentWatchService) defaultExecuteWatchRound(ctx context.Context, watch *store.AgentSessionWatchRecord, sess *AgentSession, principal *store.Principal, scope *AgentExecutionScope, roundNo int) WatchRoundOutcome {
	if s.agent == nil {
		return WatchRoundOutcome{Err: errors.New("agent service 未初始化")}
	}
	var summaryBuf strings.Builder
	var costUSD float64
	req := &AgentChatRequest{
		SessionID:           sess.ID,
		Message:             watch.Prompt,
		OwnerUserID:         watch.OwnerUserID,
		TurnID:              scope.TurnID,
		PermissionMode:      agentUnattendedPermissionMode,
		ExecutionScope:      scope,
		MaxTurns:            4,
		RemediationRunToken: "", // 硬清空
		ScheduleNotifyToken: "", // 硬清空
		EmitLive:            nil,
	}
	if err := ctx.Err(); err != nil {
		return WatchRoundOutcome{Err: err}
	}
	// 默认执行通过 Chat 完成（仅在有 Sidecar 且非单测 stub 时调用）
	if s.agent.cfg == nil || strings.TrimSpace(s.agent.cfg.SidecarURL) == "" {
		return WatchRoundOutcome{Err: errors.New("sidecar 未配置")}
	}
	if err := s.agent.Chat(ctx, req, func(event string, data json.RawMessage) {
		parseWatchRoundSSE(event, data, &summaryBuf, &costUSD)
	}); err != nil {
		return WatchRoundOutcome{CostUSD: costUSD, Err: err}
	}
	summary := strings.TrimSpace(summaryBuf.String())
	stopMet := false
	if sc := strings.TrimSpace(watch.StopCondition); sc != "" && summary != "" {
		if strings.Contains(strings.ToLower(summary), strings.ToLower(sc)) {
			stopMet = true
		}
	}
	return WatchRoundOutcome{Summary: summary, CostUSD: costUSD, StopMet: stopMet}
}

func (s *AgentWatchService) countActiveByOwner(ctx context.Context, ownerUID string) (int, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.CountActiveWatchesByOwner(ctx, ownerUID)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	cnt := 0
	for _, w := range s.memWatch {
		if w.OwnerUserID == ownerUID && w.Status == store.WatchStatusActive {
			cnt++
		}
	}
	return cnt, nil
}

func (s *AgentWatchService) createWatchRecord(ctx context.Context, rec *store.AgentSessionWatchRecord) (*store.AgentSessionWatchRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.CreateWatch(ctx, rec)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	cp := *rec
	s.memWatch[cp.WatchID] = &cp
	out := cp
	return &out, nil
}

func (s *AgentWatchService) getWatchRecord(ctx context.Context, watchID string) (*store.AgentSessionWatchRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		rec, err := repo.GetWatch(ctx, watchID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrWatchNotFound
		}
		return rec, err
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	rec, ok := s.memWatch[watchID]
	if !ok {
		return nil, ErrWatchNotFound
	}
	cp := *rec
	return &cp, nil
}

func (s *AgentWatchService) listDueWatches(ctx context.Context, now time.Time, limit int) ([]store.AgentSessionWatchRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ListDueWatches(ctx, now, limit)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	out := make([]store.AgentSessionWatchRecord, 0)
	for _, w := range s.memWatch {
		if w.Status == store.WatchStatusActive && (!w.NextRunAt.After(now) || !w.ExpiresAt.After(now)) {
			out = append(out, *w)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].NextRunAt.Equal(out[j].NextRunAt) {
			return out[i].NextRunAt.Before(out[j].NextRunAt)
		}
		return out[i].WatchID < out[j].WatchID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *AgentWatchService) claimWatchRound(ctx context.Context, watchID string, roundNo int, leaseOwner string, scheduledAt, now time.Time) (bool, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ClaimWatchRound(ctx, watchID, roundNo, leaseOwner, scheduledAt, now)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	w := s.memWatch[watchID]
	if w == nil || w.Status != store.WatchStatusActive || !w.NextRunAt.Equal(scheduledAt) || w.NextRunAt.After(now) || !w.ExpiresAt.After(now) {
		return false, nil
	}
	for _, r := range s.memRounds[watchID] {
		if r.RoundNo == roundNo {
			return false, nil
		}
	}
	s.memRounds[watchID] = append(s.memRounds[watchID], store.AgentSessionWatchRoundRecord{
		WatchID:    watchID,
		RoundNo:    roundNo,
		LeaseOwner: leaseOwner,
		Status:     store.WatchRoundRunning,
		SampledAt:  now,
		CreatedAt:  now,
	})
	return true, nil
}

func (s *AgentWatchService) settleWatchRound(ctx context.Context, result store.WatchRoundSettlement) error {
	if repo := s.activeRepo(); repo != nil {
		return repo.SettleWatchRound(ctx, result)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	list := s.memRounds[result.WatchID]
	for i := range list {
		r := &list[i]
		if r.RoundNo != result.RoundNo || r.LeaseOwner != result.LeaseOwner || r.Status != store.WatchRoundRunning {
			continue
		}
		_, err := s.advanceWatchLocked(result.WatchID, result.CompletedDelta(), result.CostUSD, result.NextRunAt, result.NextStatus, result.StopReason, result.FinishedAt)
		if err != nil {
			return err
		}
		r.Status, r.Summary, r.CostUSD, r.FinishedAt = result.RoundStatus, result.Summary, result.CostUSD, &result.FinishedAt
		return nil
	}
	return store.ErrConflict
}

func (s *AgentWatchService) advanceWatch(ctx context.Context, watchID string, completedDelta int, costDelta float64, nextRunAt time.Time, nextStatus, stopReason string, updatedAt time.Time) (*store.AgentSessionWatchRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.AdvanceWatchAfterRound(ctx, watchID, completedDelta, costDelta, nextRunAt, nextStatus, stopReason, updatedAt)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	return s.advanceWatchLocked(watchID, completedDelta, costDelta, nextRunAt, nextStatus, stopReason, updatedAt)
}

func (s *AgentWatchService) advanceWatchLocked(watchID string, completedDelta int, costDelta float64, nextRunAt time.Time, nextStatus, stopReason string, updatedAt time.Time) (*store.AgentSessionWatchRecord, error) {
	w, ok := s.memWatch[watchID]
	if !ok {
		return nil, ErrWatchNotFound
	}
	w.CompletedRounds += completedDelta
	w.SpentCostUSD += costDelta
	if w.Status == store.WatchStatusActive {
		w.NextRunAt = nextRunAt.UTC()
		if nextStatus != "" {
			w.Status = nextStatus
		}
		if stopReason != "" {
			w.StopReason = stopReason
		}
	}
	w.UpdatedAt = updatedAt.UTC()
	cp := *w
	return &cp, nil
}

func (s *AgentWatchService) cancelWatchRecord(ctx context.Context, watchID, ownerUID, reason string, now time.Time) (*store.AgentSessionWatchRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		rec, err := repo.CancelWatch(ctx, watchID, ownerUID, reason, now)
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrWatchNotFound
		}
		return rec, err
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	w, ok := s.memWatch[watchID]
	if !ok || w.OwnerUserID != ownerUID {
		return nil, ErrWatchNotFound
	}
	if w.Status == store.WatchStatusActive {
		w.Status = store.WatchStatusCancelled
		w.StopReason = reason
		w.UpdatedAt = now.UTC()
	}
	cp := *w
	return &cp, nil
}

func (s *AgentWatchService) listRounds(ctx context.Context, watchID string, limit int) ([]store.AgentSessionWatchRoundRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ListWatchRounds(ctx, watchID, limit)
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	src := s.memRounds[watchID]
	out := make([]store.AgentSessionWatchRoundRecord, len(src))
	copy(out, src)
	sort.Slice(out, func(i, j int) bool { return out[i].RoundNo > out[j].RoundNo })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
