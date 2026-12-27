package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

const (
	haDefaultLeaseDuration   = 15 * time.Second
	haDefaultRenewDeadline   = 10 * time.Second
	haDefaultRetryPeriod     = 2 * time.Second
	haMaintenanceInterval    = 10 * time.Minute
	haOOMMaintenanceInterval = 30 * time.Second
	haClickHousePollWait     = 2 * time.Second
	haSessionRevokeRetain    = 24 * time.Hour
)

// HALeaderHooks 允许单测注入或定制 Leader 启停钩子，生产默认直连 15 个单活后台工作器
type HALeaderHooks struct {
	Lock                resourcelock.Interface
	Notifiers           map[string][]string
	EnabledClients      []string
	StartupTestNotifyFn func()
	CustomWorkersStart  func(leaderCtx context.Context) (stopFn func())
}

// HALeaderManager 基于 K8s coordination.k8s.io/v1 Lease 的单活后台工作器编排器；
// 非 HA 模式下直接退化为单机启动全部后台循环并在 ctx 取消时优雅停止。
type HALeaderManager struct {
	cfg        *config.AppConfig
	kubeClient kubernetes.Interface
	hooks      HALeaderHooks

	started         atomic.Bool
	isLeader        atomic.Bool
	currentEpoch    atomic.Int64
	startupTestOnce sync.Once
	doneCh          chan struct{}

	electorMu     sync.Mutex
	electorCancel context.CancelFunc
	shuttingDown  bool
	term          *haLeaderTerm
}

var (
	haLeaderMu     sync.RWMutex
	globalHALeader *HALeaderManager
)

// SetHALeader 注册全局 Leader 编排器实例
func SetHALeader(mgr *HALeaderManager) {
	haLeaderMu.Lock()
	globalHALeader = mgr
	haLeaderMu.Unlock()
}

// GetHALeader 获取全局 Leader 编排器实例
func GetHALeader() *HALeaderManager {
	haLeaderMu.RLock()
	defer haLeaderMu.RUnlock()
	return globalHALeader
}

// NewHALeaderManager 创建 HA Leader 编排器
func NewHALeaderManager(cfg *config.AppConfig, kubeClient kubernetes.Interface, hooks HALeaderHooks) *HALeaderManager {
	if cfg == nil {
		cfg = &config.AppConfig{}
	}
	return &HALeaderManager{
		cfg:        cfg,
		kubeClient: kubeClient,
		hooks:      hooks,
		doneCh:     make(chan struct{}),
	}
}

// IsLeader 当前副本是否持有主节点领导权（非 HA 单机模式启动后恒为 true）
func (m *HALeaderManager) IsLeader() bool {
	return m != nil && m.isLeader.Load()
}

// CurrentFencingEpoch 返回当前任期持有的 PostgreSQL Fencing Epoch（非 Leader 时返回 0）
func (m *HALeaderManager) CurrentFencingEpoch() int64 {
	if m == nil {
		return 0
	}
	return m.currentEpoch.Load()
}

// Shutdown 在预算内排空本任期工作器并释放 Lease。超时则停止续约，由 Lease 自然过期。
func (m *HALeaderManager) Shutdown(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	m.electorMu.Lock()
	alreadyStopping := m.shuttingDown
	m.shuttingDown = true
	term, cancelElection := m.term, m.electorCancel
	m.electorMu.Unlock()

	if !alreadyStopping {
		if term != nil {
			select {
			case <-term.beginDrain():
				if m.isLeader.Load() && AlertPipe != nil {
					if err := AlertPipe.FlushStatesErr(); err != nil {
						logger.Warn("[HA] Leader 停机最终刷新告警状态快照失败: %v", err)
					}
				}
				if ctx.Err() == nil {
					term.allowLeaseRelease(ctx)
				}
			case <-ctx.Done():
				logger.Warn("[HA] 等待 Leader 后台工作器退出超时: %v", ctx.Err())
			}
		}
		m.isLeader.Store(false)
		m.currentEpoch.Store(0)
		if cancelElection != nil {
			cancelElection()
		}
	}

	if m.started.Load() {
		select {
		case <-m.doneCh:
		case <-ctx.Done():
		}
	}
}

// Wait 阻塞至 Leader 编排主循环及全部已启动工作器退出
func (m *HALeaderManager) Wait() {
	if m == nil {
		return
	}
	<-m.doneCh
}

// Run 阻塞运行：HA 关闭时直接单机运行；HA 开启时竞争 K8s Lease 并在主备切换时启停全部单活循环
func (m *HALeaderManager) Run(ctx context.Context) {
	if m == nil || !m.started.CompareAndSwap(false, true) {
		return
	}
	defer close(m.doneCh)
	if ctx == nil {
		ctx = context.Background()
	}
	electorCtx, electorCancel := context.WithCancel(ctx)
	defer electorCancel()
	m.electorMu.Lock()
	if m.shuttingDown {
		m.electorMu.Unlock()
		return
	}
	m.electorCancel = electorCancel
	m.electorMu.Unlock()
	defer func() {
		m.electorMu.Lock()
		m.electorCancel = nil
		m.electorMu.Unlock()
	}()

	if !m.cfg.HA.Enabled {
		m.runStandalone(electorCtx)
		return
	}
	m.runLeaseElection(electorCtx)
}

func (m *HALeaderManager) runStandalone(ctx context.Context) {
	logger.Info("[HA] 未开启集群 HA 模式，以单节点模式启动全部后台任务")
	if ctx.Err() != nil {
		return
	}
	term := m.installTerm(nil)
	if term == nil {
		return
	}
	m.onStartedLeading(ctx, term)
	<-ctx.Done()
	m.finishTerm(term)
}

func (m *HALeaderManager) runLeaseElection(ctx context.Context) {
	identity := strings.TrimSpace(m.cfg.HA.EffectivePodIdentity())
	namespace := strings.TrimSpace(m.cfg.HA.EffectivePodNamespace())
	if rt := GetHARuntime(); rt != nil {
		if strings.TrimSpace(rt.PodName) != "" {
			identity = rt.PodName
		}
		if strings.TrimSpace(rt.PodNamespace) != "" {
			namespace = rt.PodNamespace
		}
	}
	leaseName := strings.TrimSpace(m.cfg.HA.LeaseName)
	if leaseName == "" {
		leaseName = config.DefaultHALeaseName
	}

	leaseDur := time.Duration(m.cfg.HA.LeaseDurationSeconds) * time.Second
	if leaseDur <= 0 {
		leaseDur = haDefaultLeaseDuration
	}
	renewDead := time.Duration(m.cfg.HA.RenewDeadlineSeconds) * time.Second
	if renewDead <= 0 || renewDead >= leaseDur {
		renewDead = haDefaultRenewDeadline
		if renewDead >= leaseDur {
			renewDead = leaseDur * 2 / 3
		}
	}
	retryPer := time.Duration(m.cfg.HA.RetryPeriodSeconds) * time.Second
	if retryPer <= 0 || retryPer >= renewDead {
		retryPer = haDefaultRetryPeriod
		if retryPer >= renewDead {
			retryPer = renewDead / 3
			if retryPer <= 0 {
				retryPer = 500 * time.Millisecond
			}
		}
	}

	lock := m.hooks.Lock
	if lock == nil {
		if m.kubeClient == nil {
			logger.Error("[HA] Lease Leader Election 缺少 kubeClient，回退单机启动")
			m.runStandalone(ctx)
			return
		}
		lock = &resourcelock.LeaseLock{
			LeaseMeta: metav1.ObjectMeta{
				Name:      leaseName,
				Namespace: namespace,
			},
			Client: m.kubeClient.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{
				Identity: identity,
			},
		}
	}

	logger.Info("[HA] 启动 K8s Lease Leader Election: lease=%s/%s identity=%s", namespace, leaseName, identity)

	for ctx.Err() == nil {
		roundCtx, roundCancel := context.WithCancel(ctx)
		term := m.installTerm(roundCancel)
		if term == nil {
			roundCancel()
			return
		}
		elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
			Lock:          lock,
			LeaseDuration: leaseDur,
			RenewDeadline: renewDead,
			RetryPeriod:   retryPer,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(leaderCtx context.Context) { m.onStartedLeading(leaderCtx, term) },
				OnStoppedLeading: func() {},
				OnNewLeader: func(newLeader string) {
					if newLeader == identity {
						logger.Info("[HA] 本副本已当选 Leader: %s", identity)
						return
					}
					logger.Info("[HA] 当前集群 Leader 为: %s（本副本: %s）", newLeader, identity)
				},
			},
		})
		if err != nil {
			roundCancel()
			m.finishTerm(term)
			logger.Error("[HA] 创建 LeaderElector 失败: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryPer):
				continue
			}
		}
		elector.Run(roundCtx)
		roundCancel()
		shuttingDown := m.finishTerm(term)
		// client-go 完成续约循环后，本任期才可使用 LeaseLock 更新租约。
		if releaseCtx := term.releaseContext(ctx, shuttingDown); releaseCtx != nil && elector.IsLeader() {
			releaseLeaderLease(releaseCtx, lock, renewDead)
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (m *HALeaderManager) onStartedLeading(parentCtx context.Context, term *haLeaderTerm) {
	leaderCtx, started := term.start(parentCtx)
	if !started {
		return
	}
	defer close(term.startDone)

	var epoch int64 = 1
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil && rt.HAEnabled {
		identity := strings.TrimSpace(m.cfg.HA.EffectivePodIdentity())
		if strings.TrimSpace(rt.PodName) != "" {
			identity = rt.PodName
		}
		epCtx, epCancel := context.WithTimeout(leaderCtx, 5*time.Second)
		acquired, err := rt.Alerts.AcquireFencingEpoch(epCtx, "leader", identity)
		epCancel()
		if err != nil || acquired <= 0 {
			logger.Error("[HA] 获取 Leader Fencing Epoch 失败，放弃本次领导权并触发重选: %v", err)
			term.resign()
			return
		}
		epoch = acquired
		logger.Info("[HA] 已获取 Leader Fencing Epoch=%d (identity=%s)", epoch, identity)
	}
	alertSnapshotPreloaded := false
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil && AlertPipe != nil {
		if err := ReloadPipelineSnapshotFromHA(AlertPipe); err != nil {
			if rt.HAEnabled {
				logger.Error("[HA] Leader 加载告警管道状态快照失败，放弃本次领导权并触发重选: %v", err)
				term.resign()
				return
			}
			logger.Warn("[HA] Leader 启动加载告警管道状态快照失败: %v", err)
		} else {
			alertSnapshotPreloaded = true
		}
		if silences := AlertPipe.Silences(); silences != nil {
			if err := silences.ReloadFromHA(); err != nil {
				logger.Warn("[HA] Leader 启动加载静默规则失败: %v", err)
			}
		}
	}
	term.mu.Lock()
	if leaderCtx.Err() != nil {
		term.mu.Unlock()
		return
	}
	m.currentEpoch.Store(epoch)
	m.isLeader.Store(true)
	term.mu.Unlock()
	logger.Info("[HA] 开始运行 15 项 Leader 单活后台工作器")

	// 启动通知测试：仅在显式开启 startup_test_notify 且处于主节点时执行一次
	if m.cfg.HA.StartupTestNotify && m.hooks.StartupTestNotifyFn != nil {
		m.startupTestOnce.Do(func() {
			term.goWorker(leaderCtx, func(context.Context) { m.hooks.StartupTestNotifyFn() })
		})
	}

	if m.hooks.CustomWorkersStart != nil {
		term.addStop(m.hooks.CustomWorkersStart(leaderCtx))
		return
	}

	// 两个任务均由任期托管，卸任时等待在途执行和有界结算结束。
	if Agent != nil && Agent.cfg != nil && Agent.Enabled() {
		if Agent.Watches != nil {
			term.goWorker(leaderCtx, Agent.Watches.run)
		}
		if Agent.DreamWorker != nil {
			term.goWorker(leaderCtx, Agent.DreamWorker.run)
		}
	}

	// 1) K8s Event OOMKilled 监听（支持 ctx 取消优雅停止 Informer）
	if m.kubeClient != nil {
		evSvc := NewEventService(m.kubeClient)
		term.goWorker(leaderCtx, evSvc.RunWithContext)
	}

	// 2) LogOOMAutoDump + 安全隔离 Pod 对账清理
	if leaderCtx.Err() == nil && LogOOMAutoDump != nil && m.cfg.LogOOMAutoDump.Enabled {
		if err := LogOOMAutoDump.Start(); err != nil {
			logger.Error("日志OOM自动Dump服务启动失败: %v", err)
		} else {
			term.addStop(LogOOMAutoDump.Stop)
		}
	}

	// 3) Redis 告警通知消费者队列（Leader 单活消费组）
	alertConsumerCtx := leaderCtx
	if alertSnapshotPreloaded {
		alertConsumerCtx = withAlertSnapshotPreloaded(leaderCtx)
	}
	term.goWorker(alertConsumerCtx, func(ctx context.Context) {
		StartAlertQueueConsumerIfRegistered(ctx, m.hooks.Notifiers, m.cfg)
	})

	// 6) Alertmanager 定期对账（阻塞循环纳入 activeWg，确保退租前退出）
	if AlertPipe != nil && m.cfg.Alertmanager.APIURL != "" && m.cfg.Alertmanager.APIURL != "off" {
		term.goWorker(leaderCtx, func(ctx context.Context) {
			RunAlertmanagerReconcile(
				ctx,
				AlertPipe,
				m.cfg.Alertmanager.APIURL,
				m.cfg.Alertmanager.ReconcileInterval,
				m.cfg,
			)
		})
	}

	// 7) PulseHub 中心告警上报（阻塞接入与排空纳入 activeWg，确保退租前持久化 Redis 状态）
	if phCfg := m.cfg.PulseHub; phCfg.URL != "" {
		resolveAM := func(c context.Context) string {
			amCtx, amCancel := context.WithTimeout(c, 10*time.Second)
			defer amCancel()
			amAPI, amErr := ResolveAlertmanagerAPIURL(amCtx, m.cfg.Alertmanager.APIURL, m.cfg)
			if amErr != nil {
				logger.Warn("PulseHub 解析 Alertmanager 地址失败（将在快照周期重试）: %v", amErr)
				return ""
			}
			return amAPI
		}
		var rdb = getHARedisStore()
		term.goWorker(leaderCtx, func(ctx context.Context) {
			pulsehub.RunWithRetry(ctx, pulsehub.Config{
				URL:                    phCfg.URL,
				EnrollmentKey:          phCfg.EnrollmentKey,
				SecretName:             phCfg.SecretName,
				Namespace:              pulsehub.SelfNamespace(),
				AgentVersion:           os.Getenv("KUBEA_VERSION"),
				AlertmanagerAPI:        resolveAM(ctx),
				ResolveAlertmanagerAPI: resolveAM,
				Redis:                  rdb,
			}, m.kubeClient, func() string {
				return ProjectName()
			}, func(forwarder *pulsehub.Forwarder) {
				forwarder.SetOnDegrade(func() {
					if AlertPipe != nil {
						AlertPipe.ExpireRepeatWindows()
					}
				})
				forwarder.SetRedirect(RedirectAlertmanagerPayload(m.hooks.Notifiers, m.cfg))
			})
		})
	}

	// 8) ClickHouse 预聚表 DDL + 大流量/SLA 告警服务（非 Leader 副本保持只读 ClickHouse 连接）
	if m.cfg.ClickHouse.Host != "" {
		term.goWorker(leaderCtx, m.runLeaderClickHouseWorkers)
	}

	// 9) AgentScheduler Cron 调度循环（手动触发与跨副本取消保持所有副本可用）
	if leaderCtx.Err() == nil && AgentSched != nil {
		AgentSched.StartWithContext(leaderCtx)
		term.addStop(AgentSched.StopCron)
	}

	// 10) AgentInvestigator TTL/孤儿心跳回收 + 过期会话/PAT 清理（队列消费器保证全副本可处理人工分诊）
	if leaderCtx.Err() == nil && AgentInvest != nil {
		AgentInvest.StartWithContext(leaderCtx)
		term.addStop(AgentInvest.StopSweeps)
	}

	// 11) AgentService.TriggerTitleBackfill + 远程内置 Skills 重试同步 + SilenceStore GC + 会话/PAT 清理
	term.goWorker(leaderCtx, m.runLeaderMaintenanceLoop)

	// 12) Nginx 网关 cert-manager TLS 证书轮换监听器
	term.goWorker(leaderCtx, RunNginxGatewayCertWatcher)

	// 13) 纳管主机定时探测，随任期停止入队并排空连接。
	if Hosts != nil {
		term.goWorker(leaderCtx, runHostRefresh)
	}
}

func getHARedisStore() *store.RedisStore {
	if rt := GetHARuntime(); rt != nil {
		return rt.Redis
	}
	return nil
}

func (m *HALeaderManager) runLeaderMaintenanceLoop(ctx context.Context) {
	runOOMOnce := func() {
		if ctx.Err() != nil {
			return
		}
		// 即使未开启自动 dump，Leader 仍周期回收失联 Pod 的僵死记录；开启或存在实例时再清理孤儿隔离 Pod
		_, _ = ReclaimStaleOOMRecords(ctx, oomStaleRecordTimeout)
		if LogOOMAutoDump != nil {
			LogOOMAutoDump.ReconcileQuarantinedOnce(ctx)
		}
		if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
			if sweeper, ok := rt.Agent.(store.AgentUsageOutboxSweeperRepository); ok {
				if applied, failed, err := sweeper.SweepPendingUsageReconciliations(ctx, 100); err != nil {
					logger.Warn("[Leader] 待对账用量 outbox 扫描失败: %v", err)
				} else if applied > 0 || failed > 0 {
					logger.Info("[Leader] 待对账用量 outbox 扫描完成: applied=%d failed=%d", applied, failed)
				}
			}
		}
	}
	runOnce := func() {
		if ctx.Err() != nil {
			return
		}
		if Agent != nil && Agent.Skills != nil {
			syncRemoteSkillsWithRetry(ctx, Agent.Skills.SyncRemoteBuiltin, 10*time.Second, 6)
		}
		if Agent != nil && m.cfg.Agent.Enabled {
			Agent.TriggerTitleBackfill(false)
		}
		if AlertPipe != nil && AlertPipe.Silences() != nil {
			AlertPipe.Silences().GC(haSessionRevokeRetain)
		}
		cleanupExpiredSessionsAndTokens(ctx, GetHARuntime())
		if Agent != nil && Agent.Artifacts != nil {
			gcCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			cleaned, err := Agent.Artifacts.GCExpiredAndRevoked(gcCtx, 200)
			cancel()
			if err != nil {
				logger.Warn("[Leader] 归档清理部分失败，已清理 %d 项: %v", cleaned, err)
			}
		}
		runDailyObjectStorageRetention(ctx)
		if err := GetMarketService().RunPeriodicMarketStorageGC(ctx); err != nil {
			logger.Warn("[Leader] 应用市场周期存储 GC 失败: %v", err)
		}
		if err := runDailyAuditRetention(ctx, m.cfg); err != nil {
			logger.Warn("[Leader] 每日审计与系统会话过期清理失败: %v", err)
		}
	}

	runOOMOnce()
	runOnce()
	oomTicker := time.NewTicker(haOOMMaintenanceInterval)
	defer oomTicker.Stop()
	ticker := time.NewTicker(haMaintenanceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-oomTicker.C:
			runOOMOnce()
		case <-ticker.C:
			runOnce()
		}
	}
}

// syncRemoteSkillsWithRetry 立即同步一次远程内置 skills；若因 sidecar 滚动重建尚未就绪而失败，
// 在后台按固定间隔做有限次快速重试，避免等待 10m 维护周期才刷新内置技能列表。
func syncRemoteSkillsWithRetry(ctx context.Context, syncFn func(context.Context) error, interval time.Duration, maxRetries int) {
	if syncFn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tryOnce := func() error {
		sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return syncFn(sCtx)
	}
	if err := tryOnce(); err == nil || maxRetries <= 0 || ctx.Err() != nil {
		if err != nil {
			logger.Debug("Leader 同步远程内置 skills 暂未成功: " + err.Error())
		}
		return
	} else {
		logger.Debug("Leader 同步远程内置 skills 暂未成功，将在后台快速重试: " + err.Error())
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for attempt := 1; attempt <= maxRetries; attempt++ {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := tryOnce(); err == nil {
					logger.Info(fmt.Sprintf("[Leader] 远程内置 skills 重试同步成功（第 %d/%d 次）", attempt, maxRetries))
					return
				} else if attempt == maxRetries {
					logger.Warn(fmt.Sprintf("[Leader] 远程内置 skills 快速重试耗尽（%d 次），等待常规维护周期重试: %v", maxRetries, err))
				}
			}
		}
	}()
}

func cleanupExpiredSessionsAndTokens(ctx context.Context, rt *HARuntime) {
	if rt == nil || rt.IAM == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	revokedCutoff := now.Add(-haSessionRevokeRetain)
	if _, err := rt.IAM.DeleteExpiredSessions(ctx, now, revokedCutoff); err != nil {
		logger.Debug("清理过期 sessions 跳过/失败: " + err.Error())
	}
	if _, err := rt.IAM.DeleteExpiredAPITokens(ctx, now, revokedCutoff); err != nil {
		logger.Debug("清理过期 api_tokens 跳过/失败: " + err.Error())
	}
}

func scheduleToRecord(in *AgentSchedule) *store.AgentScheduleRecord {
	if in == nil {
		return nil
	}
	targets := make([]string, len(in.WeComTargets))
	copy(targets, in.WeComTargets)
	return &store.AgentScheduleRecord{
		ID:                 in.ID,
		Name:               in.Name,
		Description:        in.Description,
		Builtin:            in.Builtin,
		Enabled:            in.Enabled,
		Cron:               in.Cron,
		Timezone:           in.Timezone,
		Prompt:             in.Prompt,
		ProviderID:         in.ProviderID,
		ModelID:            in.ModelID,
		Effort:             in.Effort,
		GenerateHTMLReport: in.GenerateHTMLReport,
		NotifyMode:         in.NotifyMode,
		WeComTargets:       targets,
		AllowWeComTool:     in.AllowWeComTool,
		MaxTurns:           in.MaxTurns,
		TimeoutMinutes:     in.TimeoutMinutes,
		CreatedAt:          in.CreatedAt,
		UpdatedAt:          in.UpdatedAt,
	}
}

func scheduleFromRecord(rec *store.AgentScheduleRecord) *AgentSchedule {
	if rec == nil {
		return nil
	}
	targets := make([]string, len(rec.WeComTargets))
	copy(targets, rec.WeComTargets)
	return &AgentSchedule{
		ID:                 rec.ID,
		Name:               rec.Name,
		Description:        rec.Description,
		Builtin:            rec.Builtin,
		Enabled:            rec.Enabled,
		Cron:               rec.Cron,
		Timezone:           rec.Timezone,
		Prompt:             rec.Prompt,
		ProviderID:         rec.ProviderID,
		ModelID:            rec.ModelID,
		Effort:             rec.Effort,
		GenerateHTMLReport: rec.GenerateHTMLReport,
		NotifyMode:         rec.NotifyMode,
		WeComTargets:       targets,
		AllowWeComTool:     rec.AllowWeComTool,
		MaxTurns:           rec.MaxTurns,
		TimeoutMinutes:     rec.TimeoutMinutes,
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
	}
}

func scheduleRunToRecord(run *AgentScheduleRun) *store.AgentScheduleRunRecord {
	if run == nil {
		return nil
	}
	startedAt := time.Now().UTC()
	if run.StartedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, run.StartedAt); err == nil {
			startedAt = t.UTC()
		} else if t, err := time.Parse(time.RFC3339, run.StartedAt); err == nil {
			startedAt = t.UTC()
		}
	}
	var finishedAt *time.Time
	if run.FinishedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, run.FinishedAt); err == nil {
			u := t.UTC()
			finishedAt = &u
		} else if t, err := time.Parse(time.RFC3339, run.FinishedAt); err == nil {
			u := t.UTC()
			finishedAt = &u
		}
	}
	return &store.AgentScheduleRunRecord{
		ID:              run.ID,
		ScheduleID:      run.ScheduleID,
		ScheduleName:    run.ScheduleName,
		Trigger:         run.Trigger,
		Status:          run.Status,
		HealthLevel:     run.HealthLevel,
		SessionID:       run.SessionID,
		ReportFile:      run.ReportFile,
		ReportObjectKey: run.ReportObjectKey,
		ReportHTML:      run.ReportHTML,
		HasHTMLReport:   run.HasHTMLReport,
		SummaryMarkdown: run.SummaryMarkdown,
		WeComStatus:     run.WeComStatus,
		WeComDetail:     run.WeComDetail,
		ProviderName:    run.ProviderName,
		ModelID:         run.ModelID,
		InputTokens:     run.InputTokens,
		OutputTokens:    run.OutputTokens,
		CostUSD:         run.CostUSD,
		Error:           run.Error,
		OwnerPod:        run.OwnerPod,
		HeartbeatAt:     run.HeartbeatAt,
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		DurationMs:      run.DurationMs,
	}
}

func scheduleRunFromRecord(rec *store.AgentScheduleRunRecord) *AgentScheduleRun {
	if rec == nil {
		return nil
	}
	run := &AgentScheduleRun{
		ID:              rec.ID,
		ScheduleID:      rec.ScheduleID,
		ScheduleName:    rec.ScheduleName,
		Trigger:         rec.Trigger,
		Status:          rec.Status,
		HealthLevel:     rec.HealthLevel,
		SessionID:       rec.SessionID,
		ReportFile:      rec.ReportFile,
		ReportObjectKey: rec.ReportObjectKey,
		ReportHTML:      rec.ReportHTML,
		HasHTMLReport:   rec.HasHTMLReport || rec.ReportObjectKey != "" || rec.ReportHTML != "",
		SummaryMarkdown: rec.SummaryMarkdown,
		WeComStatus:     rec.WeComStatus,
		WeComDetail:     rec.WeComDetail,
		ProviderName:    rec.ProviderName,
		ModelID:         rec.ModelID,
		InputTokens:     rec.InputTokens,
		OutputTokens:    rec.OutputTokens,
		CostUSD:         rec.CostUSD,
		Error:           rec.Error,
		StartedAt:       rec.StartedAt.UTC().Format(time.RFC3339),
		DurationMs:      rec.DurationMs,
		OwnerPod:        rec.OwnerPod,
		HeartbeatAt:     rec.HeartbeatAt,
	}
	if rec.FinishedAt != nil && !rec.FinishedAt.IsZero() {
		run.FinishedAt = rec.FinishedAt.UTC().Format(time.RFC3339)
	}
	return run
}

func scheduleReportObjectKey(runID string) string {
	return "schedule_reports/" + runID + ".html"
}

// SaveReportHTML 保存离线 HTML 报告：优先上传对象存储，失败或未配置对象存储时 HA 降级存入 PostgreSQL report_html，非 HA 原子写本地磁盘
func (s *AgentScheduleStore) SaveReportHTML(runID, htmlContent string) (string, error) {
	if !scheduleIDPattern.MatchString(runID) {
		return "", errString("运行 ID 非法，无法保存报告")
	}
	filename := runID + ".html"
	objKey := scheduleReportObjectKey(runID)
	if MinIO != nil && MinIO.IsConfigured() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, err := MinIO.UploadDump(
			ctx,
			objKey,
			strings.NewReader(htmlContent),
			int64(len(htmlContent)),
			map[string]string{"Content-Type": "text/html; charset=utf-8"},
		)
		cancel()
		if err == nil {
			s.mu.Lock()
			if s.pendingReports == nil {
				s.pendingReports = make(map[string]pendingScheduleReport)
			}
			s.pendingReports[runID] = pendingScheduleReport{objectKey: objKey}
			s.mu.Unlock()
			return filename, nil
		}
		logger.Warn("定时巡检 HTML 报告上传对象存储失败，降级 DB/本地存储 (" + runID + "): " + err.Error())
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		s.mu.Lock()
		if s.pendingReports == nil {
			s.pendingReports = make(map[string]pendingScheduleReport)
		}
		s.pendingReports[runID] = pendingScheduleReport{html: htmlContent}
		s.mu.Unlock()
		return filename, nil
	}
	p := s.ReportPath(runID)
	if err := os.MkdirAll(s.reportsDir, 0755); err != nil {
		return "", fmt.Errorf("创建报告目录失败: %w", err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(htmlContent), 0600); err != nil {
		return "", fmt.Errorf("写入报告临时文件失败: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	return filepath.Base(p), nil
}

func readScheduleReportFromS3(objectKey string) ([]byte, bool) {
	if objectKey == "" || MinIO == nil || !MinIO.IsConfigured() {
		return nil, false
	}
	dCtx, dCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer dCancel()
	rc, _, dErr := MinIO.DownloadDump(dCtx, objectKey)
	if dErr != nil || rc == nil {
		return nil, false
	}
	defer rc.Close()
	data, rErr := io.ReadAll(io.LimitReader(rc, 32<<20))
	if rErr != nil {
		return nil, false
	}
	return data, true
}

// ReadReportHTML 读取归档 HTML 报告内容（HA 模式按对象存储 report_object_key -> PostgreSQL report_html -> 本地文件顺序兜底）
func (s *AgentScheduleStore) ReadReportHTML(runID string) ([]byte, error) {
	if !scheduleIDPattern.MatchString(runID) {
		return nil, errString("运行 ID 非法")
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		rec, err := rt.Agent.GetScheduleRun(ctx, runID)
		cancel()
		if err == nil && rec != nil {
			if data, ok := readScheduleReportFromS3(rec.ReportObjectKey); ok {
				return data, nil
			}
			if rec.ReportObjectKey == "" && rec.HasHTMLReport && rec.ReportHTML == "" {
				if data, ok := readScheduleReportFromS3(scheduleReportObjectKey(runID)); ok {
					return data, nil
				}
			}
			if rec.ReportHTML != "" {
				return []byte(rec.ReportHTML), nil
			}
		}
	} else if MinIO != nil && MinIO.IsConfigured() {
		if p := s.ReportPath(runID); p != "" {
			if data, err := os.ReadFile(p); err == nil {
				return data, nil
			}
		}
		if data, ok := readScheduleReportFromS3(scheduleReportObjectKey(runID)); ok {
			return data, nil
		}
	}
	p := s.ReportPath(runID)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// HeartbeatRun 刷新运行中定时巡检任务的 owner_pod 与心跳时间戳（执行期每 30s 续期）
func (s *AgentScheduleStore) HeartbeatRun(runID, ownerPod string) error {
	now := time.Now().UTC()
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return rt.Agent.UpdateScheduleRunHeartbeat(ctx, runID, ownerPod, now)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.ID == runID && r.Status == ScheduleRunStatusRunning {
			r.OwnerPod = ownerPod
			hb := now
			r.HeartbeatAt = &hb
			return nil
		}
	}
	return nil
}

// ReclaimStaleRuns 由 Leader 回收心跳早于 staleBefore（默认 2m）的僵尸 running 任务，绝不误杀其他活跃副本任务
func (s *AgentScheduleStore) ReclaimStaleRuns(staleBefore time.Time) int {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		n, err := rt.Agent.ReclaimStaleScheduleRuns(ctx, staleBefore.UTC(), "执行副本心跳超时，巡检中断")
		cancel()
		if err != nil {
			logger.Warn("PostgreSQL 回收僵尸定时巡检运行记录失败: " + err.Error())
			return 0
		}
		return int(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	reclaimed := 0
	for _, r := range s.runs {
		if r.Status != ScheduleRunStatusRunning {
			continue
		}
		if r.HeartbeatAt == nil || r.HeartbeatAt.Before(staleBefore) {
			r.Status = ScheduleRunStatusFailed
			r.Error = "执行副本心跳超时，巡检中断"
			r.FinishedAt = nowStr
			if started, err := time.Parse(time.RFC3339, r.StartedAt); err == nil {
				r.DurationMs = now.Sub(started).Milliseconds()
			}
			reclaimed++
		}
	}
	if reclaimed > 0 {
		_ = s.saveRunsLocked()
	}
	return reclaimed
}
