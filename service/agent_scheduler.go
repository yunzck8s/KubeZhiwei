package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// ===== AI 定时任务后台调度引擎与运行编排 =====

const (
	defaultScheduleTickInterval = 15 * time.Second
	scheduleGlobalConcurrency   = 2
	maxScheduleNotifyPerRun     = 5
	scheduleWeComDeliverTimeout = 30 * time.Second
)

// AgentSched 全局 AI 定时任务调度器单例
var AgentSched *AgentScheduler

// InitAgentScheduler 初始化全局 AI 定时任务调度器、绑定企微限额令牌核销回调并启动调度循环
func InitAgentScheduler(agent *AgentService, cfg *config.AgentConfig) error {
	if err := InitAgentSchedulerWithoutStart(agent, cfg); err != nil {
		return err
	}
	AgentSched.Start()
	return nil
}

// InitAgentSchedulerWithoutStart 初始化全局 AI 定时任务调度器但不立即启动 Cron 轮询（由 HA Leader 统一编排启停）
func InitAgentSchedulerWithoutStart(agent *AgentService, cfg *config.AgentConfig) error {
	if agent == nil || cfg == nil {
		return errString("AI Agent 服务或配置未就绪")
	}
	config.ApplyAgentDefaults(cfg)
	store, err := NewAgentScheduleStore(cfg.SchedulesFile, cfg.ScheduleRunsFile)
	if err != nil {
		return err
	}
	s := NewAgentScheduler(agent, store)
	AgentSched = s
	scheduleNotifyTokenConsumer = s.ConsumeNotifyToken
	return nil
}

// ScheduleHTMLReportInput HTML 报告编译器元信息入参
type ScheduleHTMLReportInput struct {
	Title, Subtitle, Cluster, GeneratedAt, HealthLevel, DurationText, ConsoleURL, SessionURL string
	InspectionSnapshot                                                                       *inspectionSnapshotResponse
}

// SchedulePushResult 手动补推企微的结果视图
type SchedulePushResult struct {
	Run    *AgentScheduleRun `json:"run"`
	Sent   int               `json:"sent"`
	Failed int               `json:"failed"`
	Detail string            `json:"detail"`
}

type activeScheduleRun struct {
	runID, scheduleID string
	cancel            context.CancelFunc
	finishedCh        chan struct{}
	finalized         atomic.Bool
}

type scheduleNotifyTokenEntry struct {
	runID       string
	used, limit int
}

// AgentScheduler AI 定时巡检调度引擎
type AgentScheduler struct {
	agent        *AgentService
	store        *AgentScheduleStore
	sem          chan struct{}
	tickInterval time.Duration
	nowFn        func() time.Time

	mu          sync.Mutex
	started     bool
	stopped     bool
	stopCh      chan struct{}
	cronCancel  context.CancelFunc
	cronDoneCh  chan struct{}
	wg          sync.WaitGroup
	active      map[string]*activeScheduleRun // scheduleID -> active run
	activeByRun map[string]*activeScheduleRun // runID -> active run
	lastSlot    map[string]string             // scheduleID -> "2006-01-02 15:04"

	notifyMu     sync.Mutex
	notifyTokens map[string]*scheduleNotifyTokenEntry

	// 可插拔编排/编译/投递钩子（默认绑定正式实现，单测可注入替换）
	chatFn                func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error
	confirmFn             func(ctx context.Context, sessionID, toolUseID, decision, reason string) error
	compileReportHTML     func(in ScheduleHTMLReportInput, md string) string
	deliverWeComReport    func(ctx context.Context, targets []string, title, summaryMd, htmlContent, filename string) (status, detail string)
	attachScheduleChatReq func(req *AgentChatRequest, notifyToken, systemPromptExtra string)
	collectSnapshot       func(ctx context.Context, targetCluster, window string) *inspectionSnapshotResponse
}

// NewAgentScheduler 构建 AI 定时任务调度器
func NewAgentScheduler(agent *AgentService, store *AgentScheduleStore) *AgentScheduler {
	s := &AgentScheduler{
		agent: agent, store: store,
		sem:          make(chan struct{}, scheduleGlobalConcurrency),
		tickInterval: defaultScheduleTickInterval,
		nowFn:        time.Now,
		stopCh:       make(chan struct{}),
		active:       make(map[string]*activeScheduleRun),
		activeByRun:  make(map[string]*activeScheduleRun),
		lastSlot:     make(map[string]string),
		notifyTokens: make(map[string]*scheduleNotifyTokenEntry),
	}
	if agent != nil {
		s.chatFn = agent.Chat
		s.confirmFn = agent.ConfirmTool
	}
	s.compileReportHTML = func(in ScheduleHTMLReportInput, md string) string {
		return HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
			Title: in.Title, Subtitle: in.Subtitle, Cluster: in.Cluster,
			GeneratedAt: in.GeneratedAt, HealthLevel: in.HealthLevel, DurationText: in.DurationText,
			ConsoleURL: in.ConsoleURL, SessionURL: in.SessionURL,
			InspectionSnapshot: in.InspectionSnapshot,
		}, md)
	}
	s.deliverWeComReport = defaultScheduleWeComDeliver
	s.attachScheduleChatReq = func(req *AgentChatRequest, notifyToken, systemPromptExtra string) {
		if req != nil {
			req.ScheduleNotifyToken = notifyToken
			req.SystemPromptExtra = systemPromptExtra
		}
	}
	s.collectSnapshot = defaultScheduleCollectSnapshot
	registerScheduleCancelHandler(s.cancelLocalRun)
	return s
}

func defaultScheduleCollectSnapshot(ctx context.Context, targetCluster, window string) *inspectionSnapshotResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	snapCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	dec := &mcpAuthzDecision{
		SystemKind: AgentSessionKindSchedule,
		EffCluster: targetCluster,
		Scope:      buildSystemExecutionScope(AgentSessionKindSchedule, targetCluster),
	}
	resp, err := collectInspectionSnapshotData(withMCPAuthzDecision(snapCtx, dec), agentGetInspectionSnapshotInput{
		Cluster: targetCluster,
		Window:  firstNonEmptyTrimmed(window, defaultInspectionWindow),
	}, defaultInspectionDeps())
	if err != nil {
		return nil
	}
	return resp
}

func defaultScheduleWeComDeliver(ctx context.Context, targets []string, title, summaryMd, htmlContent, filename string) (string, string) {
	if NotifyStore == nil {
		return ScheduleWeComSkipped, "通知配置存储未初始化"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := NotifyStore.ResolveWeComTargets(targets)
	if err != nil {
		if len(NotifyStore.WeComTargets()) == 0 {
			return ScheduleWeComSkipped, "未配置企微群机器人"
		}
		return ScheduleWeComFailed, sanitizeWeComNotifyError(err, nil)
	}
	var sent, failed int
	var errs []string
	for _, t := range resolved {
		var sendErr error
		if strings.TrimSpace(htmlContent) != "" {
			sendErr = WeChatFileSender.SendHTMLReportWithContext(ctx, t.URL, title, summaryMd, htmlContent, filename)
		} else {
			content := TruncateByBytes(summaryMd, MaxWeChatMessageBytes-64)
			if strings.TrimSpace(content) == "" {
				content = "**" + title + "**"
			}
			sendErr = SendAlertWithContext(ctx, "wechat", t.URL, WeChatMessage{MsgType: "markdown", Markdown: MarkdownMessage{Content: content}})
		}
		if sendErr != nil {
			failed++
			errs = append(errs, fmt.Sprintf("%s(%s): %s", t.ID, t.MaskedURL, sanitizeWeComNotifyError(sendErr, resolved)))
		} else {
			sent++
		}
	}
	switch {
	case sent > 0 && failed == 0:
		return ScheduleWeComSent, fmt.Sprintf("已推送 %d 个企微机器人", sent)
	case sent > 0 && failed > 0:
		return ScheduleWeComPartial, fmt.Sprintf("成功 %d 个，失败 %d 个（%s）", sent, failed, strings.Join(errs, "; "))
	default:
		return ScheduleWeComFailed, fmt.Sprintf("全部 %d 个推送失败（%s）", failed, strings.Join(errs, "; "))
	}
}

func (s *AgentScheduler) requireStore() error {
	if s == nil || s.store == nil {
		return errString("定时任务调度器未初始化")
	}
	return nil
}

// Start 启动 15s 调度轮询协程（幂等）
func (s *AgentScheduler) Start() {
	s.StartWithContext(context.Background())
}

// StartWithContext 在 Leader ctx 有效期间运行 Cron 调度轮询与 30s 僵尸巡检回收；
// 失去 Leader 时仅退出 Cron 循环，保持手动 TriggerNow 与 CancelRun 跨副本可用。
func (s *AgentScheduler) StartWithContext(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.started = true
	interval := s.tickInterval
	if interval <= 0 {
		interval = defaultScheduleTickInterval
	}
	stopCh := s.stopCh
	cronCtx, cronCancel := context.WithCancel(ctx)
	cronDone := make(chan struct{})
	s.cronCancel = cronCancel
	s.cronDoneCh = cronDone
	s.wg.Add(1)
	s.mu.Unlock()

	if s.store != nil {
		s.store.ReclaimStaleRuns(s.nowFn().Add(-2 * time.Minute))
	}

	go func() {
		defer s.wg.Done()
		defer close(cronDone)
		defer func() {
			cronCancel()
			s.mu.Lock()
			s.started = false
			s.cronCancel = nil
			s.cronDoneCh = nil
			s.mu.Unlock()
		}()
		ticker := time.NewTicker(interval)
		reclaimTicker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		defer reclaimTicker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-cronCtx.Done():
				return
			case <-reclaimTicker.C:
				if s.store != nil {
					s.store.ReclaimStaleRuns(s.nowFn().Add(-2 * time.Minute))
				}
			case <-ticker.C:
				s.tick(s.nowFn())
			}
		}
	}()
	logger.Info("AI 定时任务调度器已启动")
}

// StopCron 仅停止 Cron 轮询循环（Leader 失去租约时调用，允许已触发的手工任务继续收尾）
func (s *AgentScheduler) StopCron() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel := s.cronCancel
	done := s.cronDoneCh
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Stop 优雅停止调度器：停止轮询、取消全部运行中任务并等待收敛完成
func (s *AgentScheduler) Stop() {
	if s == nil {
		return
	}
	s.StopCron()
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stopCh)
	for _, act := range s.active {
		act.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
	logger.Info("AI 定时任务调度器已停止")
}

// tick 单轮调度检查：按任务时区匹配分钟槽并去重，不阻塞 ticker 协程
func (s *AgentScheduler) tick(now time.Time) {
	if s.requireStore() != nil {
		return
	}
	for _, sched := range s.store.ListSchedules() {
		if !sched.Enabled {
			continue
		}
		cronSched, err := ParseCron(sched.Cron)
		if err != nil {
			continue
		}
		loc, err := LoadScheduleLocation(sched.Timezone)
		if err != nil {
			continue
		}
		localNow := now.In(cronSched.effectiveLocation(loc))
		if !cronSched.Matches(localNow) {
			continue
		}
		slotKey := localNow.Format("2006-01-02 15:04")

		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		if s.lastSlot[sched.ID] == slotKey {
			s.mu.Unlock()
			continue
		}
		s.lastSlot[sched.ID] = slotKey
		_, busy := s.active[sched.ID]
		s.mu.Unlock()
		if busy {
			logger.Warn("定时任务仍在运行，跳过本次 Cron 触发: " + sched.ID)
			continue
		}
		if len(s.store.ListRuns(sched.ID, ScheduleRunStatusRunning, 1)) > 0 {
			logger.Warn("定时任务在其他副本仍在运行，跳过本次 Cron 触发: " + sched.ID)
			continue
		}
		if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
			slotLockKey := store.RedisKeyAgentSchedSlot(sched.ID, slotKey)
			lCtx, lCancel := context.WithTimeout(context.Background(), 2*time.Second)
			claimed, lErr := rt.Redis.AcquireLock(lCtx, slotLockKey, currentPodName(), 90*time.Second)
			lCancel()
			if lErr != nil {
				logger.Warn("获取定时任务 Redis 槽位锁失败（转由 DB 原子空闲占位拦截并发）: " + sched.ID + ": " + lErr.Error())
			} else if !claimed {
				continue
			}
		}
		if _, err := s.enqueueRun(sched, ScheduleTriggerCron); err != nil {
			logger.Warn("定时任务 Cron 触发入队失败 (" + sched.ID + "): " + err.Error())
		}
	}
}

// TriggerNow 立即手动触发一次定时任务
func (s *AgentScheduler) TriggerNow(scheduleID string) (*AgentScheduleRun, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	sched := s.store.GetSchedule(scheduleID)
	if sched == nil {
		return nil, errString("定时任务不存在: " + scheduleID)
	}
	return s.enqueueRun(sched, ScheduleTriggerManual)
}

func (s *AgentScheduler) enqueueRun(sched *AgentSchedule, trigger string) (*AgentScheduleRun, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, errString("调度器正在停止，无法启动新任务")
	}
	if _, busy := s.active[sched.ID]; busy {
		s.mu.Unlock()
		return nil, errString("该定时任务正在运行中，请等待完成或先取消")
	}
	run, err := s.store.CreateRunIfIdle(sched, trigger)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	act := &activeScheduleRun{runID: run.ID, scheduleID: sched.ID, cancel: cancel, finishedCh: make(chan struct{})}
	s.active[sched.ID] = act
	s.activeByRun[run.ID] = act
	s.wg.Add(1)
	stopCh := s.stopCh
	s.mu.Unlock()

	go s.runWorkerWithHeartbeat(runCtx, stopCh, act, cloneSchedule(sched), run)
	return run, nil
}

func (s *AgentScheduler) runWorkerWithHeartbeat(runCtx context.Context, stopCh <-chan struct{}, act *activeScheduleRun, sched *AgentSchedule, run *AgentScheduleRun) {
	hbCtx, hbCancel := context.WithCancel(context.Background())
	defer hbCancel()
	if s.store != nil && run != nil {
		pod := currentPodName()
		_ = s.store.HeartbeatRun(run.ID, pod)
		go func(runID, ownerPod string) {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-hbCtx.Done():
					return
				case <-ticker.C:
					_ = s.store.HeartbeatRun(runID, ownerPod)
				}
			}
		}(run.ID, pod)
	}
	s.runWorker(runCtx, stopCh, act, sched, run)
}

func (s *AgentScheduler) unregisterActive(act *activeScheduleRun) {
	s.mu.Lock()
	if cur, ok := s.active[act.scheduleID]; ok && cur == act {
		delete(s.active, act.scheduleID)
	}
	if cur, ok := s.activeByRun[act.runID]; ok && cur == act {
		delete(s.activeByRun, act.runID)
	}
	s.mu.Unlock()
	close(act.finishedCh)
}

func (s *AgentScheduler) runWorker(runCtx context.Context, stopCh <-chan struct{}, act *activeScheduleRun, sched *AgentSchedule, run *AgentScheduleRun) {
	defer s.wg.Done()
	defer act.cancel()
	defer s.unregisterActive(act)

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-runCtx.Done():
		s.finalizeFailureOrCancel(act, run, ScheduleRunStatusCanceled, "任务已取消")
		return
	case <-stopCh:
		s.finalizeFailureOrCancel(act, run, ScheduleRunStatusCanceled, "服务停止，任务已取消")
		return
	}
	s.executeRun(runCtx, act, sched, run)
}

func (s *AgentScheduler) executeRun(runCtx context.Context, act *activeScheduleRun, sched *AgentSchedule, run *AgentScheduleRun) {
	if s.chatFn == nil {
		s.finalizeFailureOrCancel(act, run, ScheduleRunStatusFailed, "Agent Chat 执行函数未绑定")
		return
	}
	creds, err := s.resolveScheduleCredentials(sched)
	if err != nil {
		s.finalizeFailureOrCancel(act, run, ScheduleRunStatusFailed, err.Error())
		return
	}

	targetCluster := K8s.Normalize("")
	var sess *AgentSession
	if s.agent != nil && s.agent.Sessions != nil {
		sess = s.agent.Sessions.CreateWithMeta(
			"system:schedule",
			"定时巡检："+sched.Name,
			AgentSessionKindSchedule,
			targetCluster,
			"",
			sched.ID,
			creds.ProviderID,
			creds.ProviderName,
			creds.Model,
			creds.Effort,
		)
		if sess != nil {
			run.SessionID, run.ProviderName, run.ModelID = sess.ID, creds.ProviderName, creds.Model
			_ = s.store.UpdateRun(run)
		}
	}

	var notifyToken string
	if sched.NotifyMode == ScheduleNotifyModeAgentTool || (sched.NotifyMode == ScheduleNotifyModeAutoReport && sched.AllowWeComTool) {
		notifyToken = s.IssueNotifyToken(run.ID)
		defer s.RevokeNotifyToken(notifyToken)
	}

	timeoutMin := sched.TimeoutMinutes
	if timeoutMin <= 0 {
		timeoutMin = defaultScheduleTimeout
	}
	execCtx, cancel := context.WithTimeout(runCtx, time.Duration(timeoutMin)*time.Minute)
	defer cancel()

	req := &AgentChatRequest{
		Message: sched.Prompt, ProviderID: creds.ProviderID, ModelID: creds.Model,
		Effort: creds.Effort, PermissionMode: agentUnattendedPermissionMode, Kind: AgentSessionKindSchedule,
		OwnerUserID: "system:schedule", SourceCluster: targetCluster, SourceRef: sched.ID, Context: systemChatContext(targetCluster),
		ExecutionScope: buildSystemExecutionScope(AgentSessionKindSchedule, targetCluster),
	}
	if sched.MaxTurns > 0 {
		req.MaxTurns = sched.MaxTurns
	}
	if sess != nil {
		req.SessionID = sess.ID
	}
	if s.attachScheduleChatReq != nil {
		s.attachScheduleChatReq(req, notifyToken, buildScheduleSystemPromptExtra(sched))
	}

	if s.store != nil && strings.TrimSpace(run.ID) != "" {
		execCtx = WithExtraUsageReconcilerErr(execCtx, NewScheduleUsageReconcilerErr(s.store, run.ID))
		execCtx = WithUsageReconcileTarget(execCtx, store.AgentUsageTargetScheduleRun, run.ID)
	}
	md, chatSessID, usage, chatErr := runUnattendedChatWithUsage(execCtx, s.chatFn, s.confirmFn, req)
	preserveUsage := usage.Reconciled || (s.agent != nil && s.agent.LLMRouter != nil && creds.ProviderID != "shell")
	if usage.CostIncomplete {
		logger.Warn(fmt.Sprintf("定时巡检 %s (%s) 本轮费用汇总未完成（存在迟到/超时/写账失败步）", sched.Name, run.ID))
	}
	inTok, outTok, cost := usage.totalInputTokens(), usage.OutputTokens, usage.CostUSD
	if chatSessID != "" && run.SessionID == "" {
		run.SessionID = chatSessID
	}
	if runCtx.Err() != nil || errors.Is(chatErr, context.Canceled) {
		run.ProviderName, run.ModelID = firstNonEmpty(run.ProviderName, creds.ProviderName), firstNonEmpty(run.ModelID, creds.Model)
		if !preserveUsage {
			run.InputTokens, run.OutputTokens, run.CostUSD = inTok, outTok, cost
		}
		s.finalizeFailureOrCancelWithUsageMode(act, run, ScheduleRunStatusCanceled, "任务已手动取消", preserveUsage)
		return
	}
	if chatErr != nil {
		errMsg := chatErr.Error()
		if errors.Is(chatErr, context.DeadlineExceeded) || execCtx.Err() == context.DeadlineExceeded {
			errMsg = fmt.Sprintf("执行超时（超过 %d 分钟）: %s", timeoutMin, errMsg)
		}
		run.ProviderName, run.ModelID = firstNonEmpty(run.ProviderName, creds.ProviderName), firstNonEmpty(run.ModelID, creds.Model)
		if !preserveUsage {
			run.InputTokens, run.OutputTokens, run.CostUSD = inTok, outTok, cost
		}
		s.finalizeFailureOrCancelWithUsageMode(act, run, ScheduleRunStatusFailed, errMsg, preserveUsage)
		return
	}

	finishedAt := s.nowFn().UTC()
	durationMs := computeDurationMs(run.StartedAt, finishedAt)
	healthLevel := extractScheduleHealthLevel(md)
	summaryMd := StripFencesForWeComSummary(md, 1500)
	loc, lerr := LoadScheduleLocation(sched.Timezone)
	if lerr != nil {
		loc, _ = LoadScheduleLocation("")
	}
	localFinished := finishedAt.In(loc)
	consoleBase := s.externalConsoleURL()
	sessionLink := buildScheduleConsoleSessionURL(consoleBase, run.SessionID)

	var htmlContent, reportFilename string
	if sched.GenerateHTMLReport && s.compileReportHTML != nil {
		if runCtx.Err() != nil {
			run.ProviderName, run.ModelID = firstNonEmpty(run.ProviderName, creds.ProviderName), firstNonEmpty(run.ModelID, creds.Model)
			if !preserveUsage {
				run.InputTokens, run.OutputTokens, run.CostUSD = inTok, outTok, cost
			}
			s.finalizeFailureOrCancelWithUsageMode(act, run, ScheduleRunStatusCanceled, "任务已手动取消", preserveUsage)
			return
		}
		var snapshot *inspectionSnapshotResponse
		if s.collectSnapshot != nil && shouldAttachInspectionSnapshot(sched) {
			snapshot = s.collectSnapshot(runCtx, targetCluster, defaultInspectionWindow)
			if healthLevel == ScheduleHealthUnknown && snapshot != nil {
				if derived := deriveScheduleHealthFromSnapshot(snapshot); derived != "" {
					healthLevel = derived
				}
			}
		}
		meta := s.buildHTMLReportMeta(sched.Name, healthLevel, localFinished.Format("2006-01-02 15:04:05"), durationMs, consoleBase, sessionLink)
		meta.InspectionSnapshot = snapshot
		htmlContent = s.compileReportHTML(meta, md)
		if htmlContent != "" {
			reportFilename = fmt.Sprintf("%s-%s.html", sched.Name, localFinished.Format("20060102-150405"))
		}
		if savedName, serr := s.store.SaveReportHTML(run.ID, htmlContent); serr != nil {
			logger.Error("保存定时巡检归档 HTML 报告失败 (" + run.ID + "): " + serr.Error())
		} else {
			run.ReportFile, run.HasHTMLReport = savedName, true
		}
		if sess != nil {
			s.copyHTMLToSessionWorkspace(sess, htmlContent, localFinished)
		}
	}

	if runCtx.Err() != nil {
		run.ProviderName, run.ModelID = firstNonEmpty(run.ProviderName, creds.ProviderName), firstNonEmpty(run.ModelID, creds.Model)
		if !preserveUsage {
			run.InputTokens, run.OutputTokens, run.CostUSD = inTok, outTok, cost
		}
		s.finalizeFailureOrCancelWithUsageMode(act, run, ScheduleRunStatusCanceled, "任务已手动取消", preserveUsage)
		return
	}
	reviewErr := s.agent.authorizeScheduleReport(runCtx, run.SessionID, req.TurnID, md, sched.Name, summaryMd, htmlContent)
	if reviewErr != nil {
		run.WeComStatus, run.WeComDetail = ScheduleWeComSkipped, reviewErr.Error()
	} else if sched.NotifyMode == ScheduleNotifyModeAutoReport && s.deliverWeComReport != nil {
		cardMd := buildScheduleWeComCard(sched.Name, healthLevel, localFinished, durationMs, summaryMd, sessionLink)
		deliverCtx, dCancel := context.WithTimeout(runCtx, scheduleWeComDeliverTimeout)
		run.WeComStatus, run.WeComDetail = s.deliverWeComReport(deliverCtx, sched.WeComTargets, sched.Name, cardMd, htmlContent, reportFilename)
		dCancel()
	} else {
		run.WeComStatus = ScheduleWeComSkipped
		if sched.NotifyMode == ScheduleNotifyModeAgentTool {
			run.WeComDetail = "由智能体按需工具触发"
		} else {
			run.WeComDetail = "未开启自动企微通知"
		}
	}

	if !act.finalized.CompareAndSwap(false, true) {
		return
	}
	run.Status, run.HealthLevel, run.SummaryMarkdown = ScheduleRunStatusSucceeded, healthLevel, summaryMd
	run.ProviderName, run.ModelID = creds.ProviderName, creds.Model
	run.Error, run.FinishedAt, run.DurationMs = "", finishedAt.Format(time.RFC3339), durationMs
	var uerr error
	if preserveUsage {
		uerr = s.store.UpdateRunPreservingUsage(run)
	} else {
		run.InputTokens, run.OutputTokens, run.CostUSD = inTok, outTok, cost
		uerr = s.store.UpdateRun(run)
	}
	if uerr != nil {
		logger.Error("更新定时巡检成功记录失败: " + uerr.Error())
	}
}

func (s *AgentScheduler) buildHTMLReportMeta(title, healthLevel, generatedAt string, durationMs int64, consoleURL, sessionURL string) ScheduleHTMLReportInput {
	return ScheduleHTMLReportInput{
		Title: title, Subtitle: fmt.Sprintf("定时巡检 · %s", scheduleHealthLabel(healthLevel)),
		Cluster: currentScheduleClusterName(), GeneratedAt: generatedAt, HealthLevel: healthLevel,
		DurationText: formatScheduleDuration(durationMs), ConsoleURL: consoleURL, SessionURL: sessionURL,
	}
}

func (s *AgentScheduler) finalizeFailureOrCancel(act *activeScheduleRun, run *AgentScheduleRun, status, errMsg string) {
	s.finalizeFailureOrCancelWithUsageMode(act, run, status, errMsg, false)
}

func (s *AgentScheduler) finalizeFailureOrCancelWithUsageMode(act *activeScheduleRun, run *AgentScheduleRun, status, errMsg string, preserveUsage bool) {
	if act != nil && !act.finalized.CompareAndSwap(false, true) {
		return
	}
	finishedAt := s.nowFn().UTC()
	run.Status, run.Error = status, errMsg
	run.FinishedAt, run.DurationMs = finishedAt.Format(time.RFC3339), computeDurationMs(run.StartedAt, finishedAt)
	var uerr error
	if preserveUsage {
		uerr = s.store.UpdateRunPreservingUsage(run)
	} else {
		uerr = s.store.UpdateRun(run)
	}
	if uerr != nil {
		logger.Error("更新定时巡检终态记录失败: " + uerr.Error())
	}
}

// AddLateRunUsage 按 turnID+ledgerID 幂等累加定时任务运行记录的迟到步用量（委派至 AgentScheduleStore）。
func (s *AgentScheduler) AddLateRunUsage(runID, turnID, ledgerID string, inputTokens, outputTokens int64, costUSD float64) (bool, error) {
	if s == nil || s.store == nil {
		return false, nil
	}
	return s.store.AddLateRunUsage(runID, turnID, ledgerID, inputTokens, outputTokens, costUSD)
}

func (s *AgentScheduler) resolveScheduleCredentials(sched *AgentSchedule) (*AgentCredentials, error) {
	if s.agent == nil || s.agent.Providers == nil {
		return nil, errString("供应商存储未初始化")
	}
	if strings.TrimSpace(sched.ProviderID) != "" {
		if p, err := s.agent.Providers.Get(sched.ProviderID); err != nil {
			return nil, err
		} else if p.OwnerScope == AgentProviderOwnerScopePersonal {
			return nil, errString("定时巡检任务禁止调用个人供应商: " + p.Name)
		}
		return s.agent.Providers.ResolveChat(AgentModelRef{
			ProviderID: sched.ProviderID, ModelID: sched.ModelID, Effort: sched.Effort,
		})
	}
	if chain, err := s.agent.Providers.ResolveInvestigate(); err == nil && len(chain) > 0 {
		for _, item := range chain {
			if item == nil {
				continue
			}
			creds := *item
			if creds.OwnerScope == AgentProviderOwnerScopePersonal {
				continue
			}
			if sched.Effort != "" {
				if p, perr := s.agent.Providers.Get(creds.ProviderID); perr == nil && p != nil {
					if m := p.FindModel(creds.Model); m != nil {
						eff, note := nearestAgentEffort(m.EffortLevels, sched.Effort)
						creds.Effort = eff
						creds.EffortNote = note
					}
				}
			}
			return &creds, nil
		}
	}
	for _, p := range s.agent.Providers.List() {
		if !p.Enabled || p.OwnerScope == AgentProviderOwnerScopePersonal {
			continue
		}
		modelID := ""
		for _, m := range p.Models {
			if !m.DefaultDisabled && strings.TrimSpace(m.ID) != "" {
				modelID = m.ID
				break
			}
		}
		if modelID == "" && len(p.Models) > 0 {
			modelID = p.Models[0].ID
		}
		if modelID == "" {
			continue
		}
		if creds, err := s.agent.Providers.ResolveChat(AgentModelRef{
			ProviderID: p.ID, ModelID: modelID, Effort: sched.Effort,
		}); err == nil {
			return creds, nil
		}
	}
	return nil, errString("未配置可用大模型供应商（既未指定任务模型，也未配置自动诊断或可用平台模型）")
}

func (s *AgentScheduler) copyHTMLToSessionWorkspace(sess *AgentSession, htmlContent string, localFinished time.Time) {
	if s.agent == nil || s.agent.cfg == nil {
		return
	}
	if sess == nil || !agentWorkspaceIDPattern.MatchString(sess.WorkspaceID) {
		return
	}
	filename := fmt.Sprintf("inspection-report-%s.html", localFinished.Format("20060102-150405"))
	if fsClient := s.agent.remoteSidecarFS(); fsClient != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := fsClient.WriteWorkspace(ctx, sess.WorkspaceID, filename, htmlContent)
		cancel()
		if err != nil {
			logger.Warn("写入远程定时巡检工作区报告副本失败: " + err.Error())
		}
		return
	}
	if strings.TrimSpace(s.agent.cfg.SessionsFile) == "" {
		return
	}
	wsDir := filepath.Join(filepath.Dir(s.agent.cfg.SessionsFile), "workspaces", sess.WorkspaceID)
	if err := os.MkdirAll(wsDir, 0755); err != nil {
		logger.Warn("创建定时巡检工作区目录失败: " + err.Error())
		return
	}
	dest := filepath.Join(wsDir, filename)
	if err := os.WriteFile(dest, []byte(htmlContent), 0644); err != nil {
		logger.Warn("写入定时巡检工作区报告副本失败: " + err.Error())
	}
}

func (s *AgentScheduler) externalConsoleURL() string {
	if s.agent == nil || s.agent.Providers == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(s.agent.Providers.Settings().Remediation.ExternalConsoleURL), "/")
}

func buildScheduleConsoleSessionURL(baseURL, sessionID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	return base + "/ai-assistant?session=" + sessionID
}

func buildScheduleSystemPromptExtra(sched *AgentSchedule) string {
	targetHint := ""
	if len(sched.WeComTargets) > 0 {
		targetHint = "（指定企微目标：" + strings.Join(sched.WeComTargets, ", ") + "，调用工具时请传入 targets）"
	}
	notifyRule := "通知策略：本次禁止调用 send_wecom_notification。"
	switch sched.NotifyMode {
	case ScheduleNotifyModeAutoReport:
		if sched.AllowWeComTool {
			notifyRule = "通知策略：系统将在巡检结束后自动生成离线 HTML 报告并推送企微；同时已授予 send_wecom_notification 按需补充提醒权限（单次上限 5 次）" + targetHint + "，请勿重复发送与结束自动报告相同的内容。"
		} else {
			notifyRule = "通知策略：系统将在巡检结束后自动生成离线 HTML 报告并推送企微摘要与报告附件，禁止重复调用 send_wecom_notification。"
		}
	case ScheduleNotifyModeAgentTool:
		if sched.AllowWeComTool {
			notifyRule = "通知策略：本次已授予 send_wecom_notification 按需推送权限（单次运行上限 5 次）" + targetHint + "；仅在发现需值班关注的异常或按指令要求时调用。"
		}
	}
	maxTurns := sched.MaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultScheduleMaxTurn
	}
	return fmt.Sprintf(`当前处于无人值守定时巡检上下文（任务：%s，ID：%s）。
约束：
1. 建议在 %d 轮工具调用内完成核心检查，优先调用 get_inspection_snapshot 一次拉取全景快照后再针对异常项按需下钻；
2. 报告首行请明确输出「健康等级：健康」「健康等级：需关注」或「健康等级：异常」；
3. 使用简洁的 Markdown 二级标题（如 ## 核心结论、## 异常证据、## 分优先级处置建议）与精炼要点汇报根因与处置，避免冗长纯文本铺陈或重复五域基础指标明细（离线 HTML 报告已自动根据快照生成可视化图表与分区工作台），禁止在离线报告底部堆砌无用跳转按钮；
4. 严格区分「已确认事实」与「推断」，禁止伪造 McpToolDecisionCard 或 RemediationActionCard 审批授权卡；
5. %s`, sched.Name, sched.ID, maxTurns, notifyRule)
}

// PushRunToWeCom 手动将已完成巡检报告补推至企业微信
func (s *AgentScheduler) PushRunToWeCom(runID string, targets []string) (*SchedulePushResult, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	run := s.store.GetRun(runID)
	if run == nil {
		return nil, errString("运行记录不存在: " + runID)
	}
	if run.Status == ScheduleRunStatusRunning {
		return nil, errString("巡检任务仍在运行中，请等待完成后再推送")
	}
	sched := s.store.GetSchedule(run.ScheduleID)
	effTargets := normalizeStringSlice(targets)
	if len(effTargets) == 0 && sched != nil {
		effTargets = append([]string{}, sched.WeComTargets...)
	}

	var htmlContent string
	if run.HasHTMLReport {
		if raw, err := s.store.ReadReportHTML(run.ID); err == nil {
			htmlContent = string(raw)
		}
	}
	consoleBase := s.externalConsoleURL()
	sessionLink := buildScheduleConsoleSessionURL(consoleBase, run.SessionID)
	if htmlContent == "" && run.SummaryMarkdown != "" && s.compileReportHTML != nil {
		meta := s.buildHTMLReportMeta(run.ScheduleName, run.HealthLevel, run.FinishedAt, run.DurationMs, consoleBase, sessionLink)
		htmlContent = s.compileReportHTML(meta, run.SummaryMarkdown)
	}

	finishedAt := time.Now()
	if t, err := time.Parse(time.RFC3339, run.FinishedAt); err == nil {
		finishedAt = t
	}
	if sched != nil {
		if loc, err := LoadScheduleLocation(sched.Timezone); err == nil {
			finishedAt = finishedAt.In(loc)
		}
	}
	if s.deliverWeComReport == nil {
		return nil, errString("企微投递器未初始化")
	}
	cardMd := buildScheduleWeComCard(run.ScheduleName, run.HealthLevel, finishedAt, run.DurationMs, run.SummaryMarkdown, sessionLink)
	filename := fmt.Sprintf("%s-%s.html", run.ScheduleName, finishedAt.Format("20060102-150405"))

	ctx, cancel := context.WithTimeout(context.Background(), scheduleWeComDeliverTimeout)
	defer cancel()
	if _, err := s.agent.verifyReportDelivery(ctx, run.SessionID, "", "schedule_delivery", scheduleDeliveryContent(run.ScheduleName, run.SummaryMarkdown, htmlContent)); err != nil {
		return nil, err
	}
	run.WeComStatus, run.WeComDetail = s.deliverWeComReport(ctx, effTargets, run.ScheduleName, cardMd, htmlContent, filename)
	if err := s.store.UpdateRunPreservingUsage(run); err != nil {
		return nil, err
	}
	sent, failed := inferWeComPushCounts(run.WeComStatus, run.WeComDetail, len(effTargets))
	return &SchedulePushResult{Run: run, Sent: sent, Failed: failed, Detail: run.WeComDetail}, nil
}

func inferWeComPushCounts(status, detail string, targetCount int) (sent, failed int) {
	if _, err := fmt.Sscanf(detail, "成功 %d 个，失败 %d 个", &sent, &failed); err == nil {
		return sent, failed
	}
	if _, err := fmt.Sscanf(detail, "已推送 %d 个", &sent); err == nil {
		return sent, 0
	}
	if _, err := fmt.Sscanf(detail, "全部 %d 个推送失败", &failed); err == nil {
		return 0, failed
	}
	n := targetCount
	if n <= 0 {
		n = 1
	}
	switch status {
	case ScheduleWeComSent:
		return n, 0
	case ScheduleWeComPartial:
		if n < 2 {
			return 1, 1
		}
		return 1, n - 1
	case ScheduleWeComFailed:
		return 0, n
	default:
		return 0, 0
	}
}
