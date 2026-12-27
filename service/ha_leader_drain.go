package service

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/utils"

	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

type haLeaderTerm struct {
	mu          sync.Mutex
	cancel      context.CancelFunc
	cancelRound context.CancelFunc
	startDone   chan struct{}
	drainDone   chan struct{}
	releaseCtx  context.Context
	resigned    bool

	// The startup callback registers the workers before closing startDone.
	stops   []func()
	workers sync.WaitGroup
}

func (m *HALeaderManager) installTerm(cancelRound context.CancelFunc) *haLeaderTerm {
	m.electorMu.Lock()
	defer m.electorMu.Unlock()
	if m.shuttingDown {
		return nil
	}
	m.term = &haLeaderTerm{cancelRound: cancelRound}
	return m.term
}

func (m *HALeaderManager) resignCurrentElection() {
	m.electorMu.Lock()
	term := m.term
	m.electorMu.Unlock()
	if term != nil {
		term.resign()
	}
}

func (t *haLeaderTerm) resign() {
	if t.cancelRound == nil {
		return
	}
	t.mu.Lock()
	t.resigned = true
	t.mu.Unlock()
	t.cancelRound()
}

func (t *haLeaderTerm) start(parent context.Context) (context.Context, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if parent.Err() != nil || t.drainDone != nil {
		return nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	t.cancel = cancel
	t.startDone = make(chan struct{})
	return ctx, true
}

func (t *haLeaderTerm) addStop(stop func()) {
	if stop != nil {
		t.stops = append(t.stops, stop)
	}
}

func (t *haLeaderTerm) goWorker(ctx context.Context, run func(context.Context)) {
	t.workers.Add(1)
	go func() {
		defer t.workers.Done()
		if ctx.Err() == nil {
			run(ctx)
		}
	}()
}

func (t *haLeaderTerm) allowLeaseRelease(ctx context.Context) {
	t.mu.Lock()
	t.releaseCtx = ctx
	t.mu.Unlock()
}

func (t *haLeaderTerm) releaseContext(ctx context.Context, shuttingDown bool) context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.releaseCtx == nil && t.resigned && !shuttingDown {
		return ctx
	}
	return t.releaseCtx
}

// WaitWithTimeout 等待 Leader 编排主循环退出，最多等待 timeout（timeout <= 0 时无限等待）。
func (m *HALeaderManager) WaitWithTimeout(timeout time.Duration) bool {
	if m == nil {
		return true
	}
	if timeout <= 0 {
		<-m.doneCh
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-m.doneCh:
		return true
	case <-timer.C:
		return false
	}
}

func (t *haLeaderTerm) beginDrain() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.drainDone != nil {
		return t.drainDone
	}
	done := make(chan struct{})
	t.drainDone = done
	if t.startDone == nil {
		close(done)
		return done
	}
	t.cancel()
	go func() {
		<-t.startDone
		var stopWg sync.WaitGroup
		for _, fn := range t.stops {
			stopWg.Add(1)
			go func() {
				defer stopWg.Done()
				fn()
			}()
		}
		stopWg.Wait()
		t.workers.Wait()
		close(done)
	}()
	return done
}

func (m *HALeaderManager) finishTerm(term *haLeaderTerm) bool {
	drained := term.beginDrain()
	wasLeader := m.isLeader.Swap(false)
	m.currentEpoch.Store(0)
	<-drained
	m.electorMu.Lock()
	m.term = nil
	shuttingDown := m.shuttingDown
	m.electorMu.Unlock()
	if wasLeader {
		logger.Info("[HA] Leader 单活后台工作器已全部停止")
	}
	return shuttingDown
}

func releaseLeaderLease(ctx context.Context, lock resourcelock.Interface, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	record, _, err := lock.Get(ctx)
	if err != nil {
		logger.Warn("[HA] 释放 Lease 前读取当前持有者失败: %v", err)
		return
	}
	if record.HolderIdentity != lock.Identity() {
		return
	}
	// LeaseLock.Update uses the resource version from Get as its write precondition.
	now := metav1.Now()
	err = lock.Update(ctx, resourcelock.LeaderElectionRecord{
		LeaderTransitions:    record.LeaderTransitions,
		LeaseDurationSeconds: 1,
		AcquireTime:          now,
		RenewTime:            now,
	})
	if err != nil {
		logger.Warn("[HA] 释放 Lease 失败: %v", err)
	}
}

func (m *HALeaderManager) runLeaderClickHouseWorkers(ctx context.Context) {
	var ch *ClickHouseService
	for {
		if ctx.Err() != nil {
			return
		}
		if ch = GetClickHouse(); ch != nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(haClickHousePollWait):
		}
	}
	if ctx.Err() != nil {
		return
	}
	schemaCtx, schemaCancel := context.WithTimeout(ctx, 2*time.Minute)
	err := ch.EnsureNginxAggSchema(schemaCtx, NginxAggBackfillDays)
	schemaCancel()
	if err != nil && ctx.Err() == nil {
		log.Printf("初始化 ClickHouse 预聚表失败，SLA 燃烧率看板不可用: %v", err)
	}
	if ctx.Err() != nil {
		return
	}

	if m.cfg.TrafficAlert.Enabled {
		tSvc := NewTrafficAlertService(ch, m.cfg, m.hooks.Notifiers, m.hooks.EnabledClients)
		tSvc.StartWithContext(ctx)
		defer tSvc.Stop()
		utils.Success("[Success]", "大流量告警服务启动成功")
	}
	nSvc := NewNginxMonitorAlertService(ch, m.cfg, m.hooks.Notifiers, m.hooks.EnabledClients)
	SetNginxAlert(nSvc)
	nSvc.StartWithContext(ctx)
	defer nSvc.Stop()
	defer SetNginxAlert(nil)
	if GlobalSLASettings().Get().AlertEnabled {
		utils.Success("[Success]", "Nginx 接口与服务 SLA 告警服务启动成功")
	}
	<-ctx.Done()
}

// StartWithContext 使用可取消上下文启动 Nginx SLA 告警服务（停机或退租时立即中止在途 ClickHouse 查询）。
func (n *NginxMonitorAlertService) StartWithContext(parent context.Context) {
	if n == nil || n.clickhouseService == nil {
		log.Println("ClickHouse 未就绪，Nginx SLA 告警服务不启动")
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	n.stateMu.Lock()
	if n.runDone != nil || parent.Err() != nil {
		n.stateMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	n.runCancel = cancel
	n.runDone = done
	n.stateMu.Unlock()

	schemaCtx, schemaCancel := context.WithTimeout(runCtx, 2*time.Minute)
	err := n.clickhouseService.EnsureNginxAggSchema(schemaCtx, NginxAggBackfillDays)
	schemaCancel()
	if err != nil || runCtx.Err() != nil {
		wasCancelled := runCtx.Err() != nil
		cancel()
		n.stateMu.Lock()
		if n.runDone == done {
			n.runCancel = nil
			n.runDone = nil
		}
		close(done)
		n.stateMu.Unlock()
		if err != nil && !wasCancelled {
			log.Printf("初始化 ClickHouse 预聚表失败，Nginx SLA 告警服务不启动: %v", err)
		}
		return
	}

	unsub := GlobalSLASettings().OnChange(func(_ MonitorSLASettings) { n.Wake() })
	go n.monitorLoop(runCtx, done, unsub)
	settings := n.currentSettings()
	log.Printf("启动 Nginx SLA 告警巡检协程（启用=%v，检测周期=%ds，短窗=%dm，长窗=%dm）",
		settings.AlertEnabled, settings.CheckIntervalSeconds, settings.ShortWindowMinutes, settings.LongWindowMinutes)
}

// Stop 停止 Nginx SLA 告警服务并立即取消在途 ClickHouse 查询。
func (n *NginxMonitorAlertService) Stop() {
	if n == nil {
		return
	}
	n.stateMu.Lock()
	cancel, done := n.runCancel, n.runDone
	n.stateMu.Unlock()
	if done == nil {
		return
	}
	cancel()
	log.Println("正在停止 Nginx SLA 告警服务...")
	<-done
	log.Println("Nginx SLA 告警服务已停止")
}
