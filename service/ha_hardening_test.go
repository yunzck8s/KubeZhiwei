package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/alertmanager/template"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// ===== SecretKey 强制校验与存量迁移模式 =====

func TestHardening_SecretKeyEnforcementAndLegacyImportModes(t *testing.T) {
	t.Run("rejects empty short placeholder and admin token fallback", func(t *testing.T) {
		savedTok := config.AdminToken
		config.AdminToken = "static-admin-token-that-must-never-be-used-as-secret"
		t.Cleanup(func() { config.AdminToken = savedTok })

		for _, bad := range []string{"", "short-15-bytes!", "change-me", "changeme", "override-with-env", "replace-with-key-12345"} {
			cfg := &config.AppConfig{Security: config.SecurityConfig{SecretKey: bad}}
			if _, err := newHASecretCipher(cfg, nil); err == nil || !strings.Contains(err.Error(), "KUBEA_SECRET_KEY") {
				t.Fatalf("SecretKey=%q should fail with KUBEA_SECRET_KEY error, got: %v", bad, err)
			}
		}

		mr := miniredis.RunT(t)
		t.Setenv("KUBEA_SECRET_KEY", "")
		t.Setenv("KUBEA_PG_DSN", "postgres://user:pass@127.0.0.1:1/kubea?sslmode=disable")
		t.Setenv("KUBEA_VALKEY_ADDRS", mr.Addr())
		badCfg := &config.AppConfig{
			Postgres: config.PostgresConfig{DSN: "postgres://user:pass@127.0.0.1:1/kubea?sslmode=disable", AutoMigrate: new(bool)},
			Redis:    config.RedisConfig{Addrs: []string{mr.Addr()}},
			Security: config.SecurityConfig{SecretKey: ""},
		}
		// 即使 AdminToken 有效、SecretKey 为空必须在连接前/后禁止回退
		if _, err := newHASecretCipher(badCfg, nil); err == nil {
			t.Fatal("expected newHASecretCipher to fail when SecretKey is empty even with AdminToken set")
		}

		goodCfg := &config.AppConfig{
			HostsFile: filepath.Join(t.TempDir(), "hosts.json"),
			Security:  config.SecurityConfig{SecretKey: "valid-16byte-key-01"},
		}
		cipher, err := newHASecretCipher(goodCfg, nil)
		if err != nil || cipher == nil {
			t.Fatalf("expected valid >=16 byte key to succeed, err=%v", err)
		}
	})

	t.Run("legacy import mode skip strict auto", func(t *testing.T) {
		cipher, _ := store.NewSecretCipher("valid-16byte-key-01")
		missingDir := filepath.Join(t.TempDir(), "absent-data-dir")

		// 1) skip 模式：直接跳过，零 DB 查询
		dbSkip, mockSkip, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer dbSkip.Close()
		pgSkip := store.NewPostgresStoreFromDB(dbSkip, 5*time.Second)
		cfgSkip := &config.AppConfig{
			HA:        config.HAConfig{LegacyImportMode: "skip"},
			HostsFile: filepath.Join(missingDir, "hosts.json"),
		}
		if err := runStartupLegacyImport(context.Background(), pgSkip, cipher, cfgSkip, nil, "admin"); err != nil {
			t.Fatalf("skip mode should succeed without DB calls, got: %v", err)
		}
		if err := mockSkip.ExpectationsWereMet(); err != nil {
			t.Fatalf("skip mode unexpected DB queries: %v", err)
		}

		// 2) strict 模式 + 未完成本地步骤 + 目录缺失 -> 必须失败
		dbStrictFail, mockStrictFail, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer dbStrictFail.Close()
		pgStrictFail := store.NewPostgresStoreFromDB(dbStrictFail, 5*time.Second)
		mockStrictFail.ExpectQuery(`SELECT import_key FROM legacy_import_state`).
			WillReturnRows(sqlmock.NewRows([]string{"import_key"}))
		cfgStrict := &config.AppConfig{
			HA:        config.HAConfig{LegacyImportMode: "strict"},
			HostsFile: filepath.Join(missingDir, "hosts.json"),
		}
		if err := runStartupLegacyImport(context.Background(), pgStrictFail, cipher, cfgStrict, nil, "admin"); err == nil {
			t.Fatal("strict mode with uncompleted steps and missing DataDir must fail")
		}

		// 3) strict 模式 + 所有本地步骤已完成 + 目录缺失 -> 成功
		dbStrictOK, mockStrictOK, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer dbStrictOK.Close()
		pgStrictOK := store.NewPostgresStoreFromDB(dbStrictOK, 5*time.Second)
		doneRows := sqlmock.NewRows([]string{"import_key"})
		for _, k := range legacyLocalStepKeys {
			doneRows.AddRow(k)
		}
		mockStrictOK.ExpectQuery(`SELECT import_key FROM legacy_import_state`).WillReturnRows(doneRows)
		mockStrictOK.ExpectQuery(`SELECT pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(true))
		for range legacyLocalStepKeys {
			mockStrictOK.ExpectQuery(`SELECT status FROM legacy_import_state WHERE import_key = \$1`).
				WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("completed"))
		}
		mockStrictOK.ExpectExec(`SELECT pg_advisory_unlock`).WillReturnResult(sqlmock.NewResult(0, 1))
		if err := runStartupLegacyImport(context.Background(), pgStrictOK, cipher, cfgStrict, nil, "admin"); err != nil {
			t.Fatalf("strict mode when all steps completed should succeed, got: %v", err)
		}

		// 4) OOMWindowsFile wiring
		cfgOpts := &config.AppConfig{
			HostsFile: "/data/hosts.json",
			LogOOMAutoDump: config.LogOOMAutoDumpConfig{
				Dedup: config.DedupConfig{StateFile: "/data/custom_oom_windows.json"},
			},
		}
		opts := buildLegacyImportOptions(cfgOpts, nil, "u-admin")
		if opts.OOMWindowsFile != "/data/custom_oom_windows.json" {
			t.Fatalf("OOMWindowsFile = %q, want /data/custom_oom_windows.json", opts.OOMWindowsFile)
		}

		// 5) strict 模式 + 含割接完成哨兵 (__legacy_cutover_completed__) + 即使部分步骤未完成且目录缺失 -> 允许启动
		dbSentinel, mockSentinel, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer dbSentinel.Close()
		pgSentinel := store.NewPostgresStoreFromDB(dbSentinel, 5*time.Second)
		sentinelRows := sqlmock.NewRows([]string{"import_key"}).
			AddRow(store.LegacyImportSentinelKey).
			AddRow("hosts")
		mockSentinel.ExpectQuery(`SELECT import_key FROM legacy_import_state`).WillReturnRows(sentinelRows)
		mockSentinel.ExpectQuery(`SELECT pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(true))
		for range legacyLocalStepKeys {
			mockSentinel.ExpectQuery(`SELECT status FROM legacy_import_state WHERE import_key = \$1`).
				WillReturnRows(sqlmock.NewRows([]string{"status"}))
		}
		mockSentinel.ExpectExec(`SELECT pg_advisory_unlock`).WillReturnResult(sqlmock.NewResult(0, 1))
		if err := runStartupLegacyImport(context.Background(), pgSentinel, cipher, cfgStrict, nil, "admin"); err != nil {
			t.Fatalf("strict mode with cutover sentinel should succeed even with missing DataDir: %v", err)
		}
	})

	t.Run("ensureNonEmptyLegacyDataDir rejects empty and lost+found-only dirs", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent")
		if err := ensureNonEmptyLegacyDataDir(absent); err == nil {
			t.Fatal("expected error for missing directory")
		}
		emptyDir := t.TempDir()
		if err := ensureNonEmptyLegacyDataDir(emptyDir); err == nil || !strings.Contains(err.Error(), "为空") {
			t.Fatalf("expected empty directory error, got %v", err)
		}
		lostFoundOnly := t.TempDir()
		if err := os.MkdirAll(filepath.Join(lostFoundOnly, "lost+found"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := ensureNonEmptyLegacyDataDir(lostFoundOnly); err == nil || !strings.Contains(err.Error(), "为空") {
			t.Fatalf("expected lost+found-only directory error, got %v", err)
		}
		nonEmpty := t.TempDir()
		if err := os.WriteFile(filepath.Join(nonEmpty, "hosts.json"), []byte(`[]`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ensureNonEmptyLegacyDataDir(nonEmpty); err != nil {
			t.Fatalf("non-empty directory should pass, got %v", err)
		}
	})
}

// ===== Redis Streams 告警队列、XAUTOCLAIM 重试与 >=5 次转 DLQ =====

func TestHardening_AlertStreamRetryAndDLQ(t *testing.T) {
	h := newHATestHarness(t, "leader-pod", true)
	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true, PodName: "leader-pod"}}, nil, HALeaderHooks{})
	mgr.isLeader.Store(true)
	mgr.currentEpoch.Store(1)
	SetHALeader(mgr)
	defer SetHALeader(nil)

	var respStatus atomic.Int32
	respStatus.Store(http.StatusInternalServerError)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(respStatus.Load()))
		_, _ = w.Write([]byte(`{"errcode":500}`))
	}))
	defer srv.Close()

	savedPipe, savedNS := AlertPipe, NotifyStore
	NotifyStore = nil
	defer func() {
		if AlertPipe != nil {
			AlertPipe.Stop()
		}
		AlertPipe = savedPipe
		NotifyStore = savedNS
	}()

	cfg := &config.AppConfig{AlertPipeline: config.AlertPipelineConfig{RepeatInterval: "10m"}}
	if err := InitAlertPipeline(cfg); err != nil {
		t.Fatalf("InitAlertPipeline: %v", err)
	}
	notifiers := map[string][]string{"wechat": {srv.URL}}
	client := h.rt.Redis.Client()
	ctx := context.Background()

	// 验证 EnqueueWebhookAlert 写入 Stream 且启动排空 legacy List
	legacyRaw := []byte(`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"LegacyList","severity":"warning"},"fingerprint":"fp-legacy"}]}`)
	streamRaw := []byte(`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"StreamCrash","severity":"critical"},"fingerprint":"fp-crash"}]}`)
	if err := client.RPush(ctx, store.RedisKeyAlertIngestQueue, string(legacyRaw)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueWebhookAlert(ctx, streamRaw); err != nil {
		t.Fatalf("EnqueueWebhookAlert failed: %v", err)
	}
	if err := ensureAlertStreamGroup(ctx, client); err != nil {
		t.Fatalf("ensureAlertStreamGroup failed: %v", err)
	}
	drainLegacyAlertQueueToStream(ctx, client)
	if qlen, _ := client.LLen(ctx, store.RedisKeyAlertIngestQueue).Result(); qlen != 0 {
		t.Fatalf("legacy list should be drained, len=%d", qlen)
	}
	if slen, _ := client.XLen(ctx, store.RedisKeyAlertIngestStream).Result(); slen != 2 {
		t.Fatalf("expected 2 entries in stream, got %d", slen)
	}

	// 消费 2 条消息，均返回 500 -> 保留在 PEL（RetryCount=1），不得 ACK，不入 DLQ
	mockNow := time.Now().UTC()
	h.mr.SetTime(mockNow)
	streams, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: store.RedisAlertIngestGroup, Consumer: "crashed-pod",
		Streams: []string{store.RedisKeyAlertIngestStream, ">"}, Count: 10,
	}).Result()
	if err != nil || len(streams) == 0 || len(streams[0].Messages) != 2 {
		t.Fatalf("XReadGroup unexpected: err=%v streams=%+v", err, streams)
	}
	for _, m := range streams[0].Messages {
		handleAlertStreamMessage(ctx, client, m, notifiers, cfg)
	}
	if dlqLen, _ := client.LLen(ctx, store.RedisKeyAlertIngestDLQ).Result(); dlqLen != 0 {
		t.Fatalf("DLQ should stay empty after 1st failure, got %d", dlqLen)
	}

	// 推进时钟触发 XAUTOCLAIM 第 2、3、4 次失败，第 5 次转入 DLQ 并 ACK+XDEL
	for attempt := 2; attempt <= 4; attempt++ {
		mockNow = mockNow.Add(35 * time.Second)
		h.mr.SetTime(mockNow)
		reclaimAlertStreamPending(ctx, client, "leader-pod", notifiers, cfg)
		if dlqLen, _ := client.LLen(ctx, store.RedisKeyAlertIngestDLQ).Result(); dlqLen != 0 {
			t.Fatalf("attempt %d should remain in PEL, not DLQ (dlq=%d)", attempt, dlqLen)
		}
	}
	mockNow = mockNow.Add(35 * time.Second)
	h.mr.SetTime(mockNow)
	reclaimAlertStreamPending(ctx, client, "leader-pod", notifiers, cfg)

	if dlqLen, _ := client.LLen(ctx, store.RedisKeyAlertIngestDLQ).Result(); dlqLen != 2 {
		t.Fatalf("expected 2 entries in DLQ after 5 failures, got %d", dlqLen)
	}
	if pend, _ := client.XPending(ctx, store.RedisKeyAlertIngestStream, store.RedisAlertIngestGroup).Result(); pend.Count != 0 {
		t.Fatalf("expected 0 pending after DLQ ACK+XDEL, got %d", pend.Count)
	}

	// 验证 FlushStates 失败时即使 webhook=200 也不 ACK
	respStatus.Store(http.StatusOK)
	badRepo := &failingFlushAlertRepo{fakeAlertRepo: h.alerts}
	h.rt.Alerts = badRepo
	mgr.currentEpoch.Store(1)
	okPayload := []byte(`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"FlushFail","severity":"warning"},"fingerprint":"fp-flush"}]}`)
	if err := EnqueueWebhookAlert(ctx, okPayload); err != nil {
		t.Fatal(err)
	}
	st2, _ := client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: store.RedisAlertIngestGroup, Consumer: "leader-pod",
		Streams: []string{store.RedisKeyAlertIngestStream, ">"}, Count: 10,
	}).Result()
	if len(st2) == 0 || len(st2[0].Messages) != 1 {
		t.Fatalf("expected 1 new stream message, got %+v", st2)
	}
	handleAlertStreamMessage(ctx, client, st2[0].Messages[0], notifiers, cfg)
	if pend, _ := client.XPending(ctx, store.RedisKeyAlertIngestStream, store.RedisAlertIngestGroup).Result(); pend.Count != 1 {
		t.Fatalf("message must remain pending when FlushStates fails, pending=%d", pend.Count)
	}
}

type failingFlushAlertRepo struct {
	*fakeAlertRepo
}

func (f *failingFlushAlertRepo) ReplaceAlertStatesSnapshotFenced(context.Context, int64, []store.AlertStateRecord, []store.AlertCycleSetRecord) error {
	return errors.New("mysql snapshot flush error")
}

// ===== Follower 禁写、Fencing Epoch 拒写、Shutdown 先排空后放 Lease =====

type timelineLeaseLock struct {
	mu           sync.Mutex
	identity     string
	record       *resourcelock.LeaderElectionRecord
	events       []string
	onRelease    func()
	releasedOnce sync.Once
}

func (l *timelineLeaseLock) Get(context.Context) (*resourcelock.LeaderElectionRecord, []byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.record == nil {
		return nil, nil, apierrors.NewNotFound(schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}, "kubea-leader")
	}
	cp := *l.record
	raw, _ := json.Marshal(cp)
	return &cp, raw, nil
}
func (l *timelineLeaseLock) Create(_ context.Context, ler resourcelock.LeaderElectionRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := ler
	l.record = &cp
	return nil
}
func (l *timelineLeaseLock) Update(_ context.Context, ler resourcelock.LeaderElectionRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := ler
	l.record = &cp
	if ler.HolderIdentity == "" {
		l.releasedOnce.Do(func() {
			l.events = append(l.events, "lease_released")
			if l.onRelease != nil {
				l.onRelease()
			}
		})
	}
	return nil
}
func (l *timelineLeaseLock) RecordEvent(string) {}
func (l *timelineLeaseLock) Identity() string   { return l.identity }
func (l *timelineLeaseLock) Describe() string   { return "mock-lease/" + l.identity }

func TestHardening_HALeaderFencingFollowerIsolationAndDrain(t *testing.T) {
	h := newHATestHarness(t, "follower-pod", true)
	seedAlert := template.Alert{
		Status: "firing", Labels: template.KV{"alertname": "Seeded", "severity": "warning"},
		Fingerprint: "fp-seed", StartsAt: time.Now().Add(-time.Minute),
	}
	seedJSON, _ := jsonMarshalHelper(seedAlert)
	_ = h.alerts.ReplaceAlertStatesSnapshot(context.Background(), []store.AlertStateRecord{{
		Fingerprint: "am:fp-seed", AlertJSON: seedJSON, FirstSeen: time.Now().Add(-time.Minute), Notified: true,
	}}, nil)

	savedPipe := AlertPipe
	defer func() {
		if AlertPipe != nil {
			AlertPipe.Stop()
		}
		AlertPipe = savedPipe
	}()
	if err := InitAlertPipeline(&config.AppConfig{AlertPipeline: config.AlertPipelineConfig{RepeatInterval: "10m"}}); err != nil {
		t.Fatal(err)
	}

	// Follower 模式：ReplaceAlertStatesSnapshot* 不允许被调用
	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true, PodName: "follower-pod"}}, nil, HALeaderHooks{})
	SetHALeader(mgr)
	defer SetHALeader(nil)

	leaderOnlyJSON, _ := jsonMarshalHelper(template.Alert{
		Status: "firing", Labels: template.KV{"alertname": "LeaderOnly"}, Fingerprint: "fp-leader",
	})
	_ = h.alerts.ReplaceAlertStatesSnapshot(context.Background(), []store.AlertStateRecord{
		{Fingerprint: "am:fp-seed", AlertJSON: seedJSON, FirstSeen: time.Now().Add(-time.Minute), Notified: true},
		{Fingerprint: "am:fp-leader", AlertJSON: leaderOnlyJSON, FirstSeen: time.Now(), Notified: true},
	}, nil)
	baseCalls := atomic.LoadInt32(&h.alerts.replaceCalls)

	if !AlertPipe.ResolveByKey("fp-seed") {
		t.Fatal("Follower ResolveByKey(fp-seed) should return true")
	}
	if atomic.LoadInt32(&h.alerts.replaceCalls) != baseCalls {
		t.Fatal("Follower ResolveByKey must NOT call ReplaceAlertStatesSnapshot")
	}
	AlertPipe.Stop()
	if atomic.LoadInt32(&h.alerts.replaceCalls) != baseCalls {
		t.Fatal("Follower Stop() must NOT overwrite MySQL alert_states")
	}
	if cur, _ := h.alerts.ListAlertStates(context.Background()); len(cur) != 1 || cur[0].Fingerprint != "am:fp-leader" {
		t.Fatalf("expected am:fp-leader intact and am:fp-seed deleted, got %+v", cur)
	}

	// handleHAAlertResolve 仅更新内存，不触发 persistStatesLocked 或 ReplaceAlertStatesSnapshot
	mgr.isLeader.Store(true)
	mgr.currentEpoch.Store(2)
	AlertPipe.mu.Lock()
	AlertPipe.states["am:fp-seed"] = &alertState{alert: seedAlert, firstSeen: time.Now()}
	AlertPipe.dirty = false
	AlertPipe.mu.Unlock()
	handleHAAlertResolve("am:fp-seed")
	AlertPipe.mu.Lock()
	stillDirty := AlertPipe.dirty
	_, stillPresent := AlertPipe.states["am:fp-seed"]
	AlertPipe.mu.Unlock()
	if stillPresent || stillDirty || atomic.LoadInt32(&h.alerts.replaceCalls) != baseCalls {
		t.Fatalf("handleHAAlertResolve should update memory only: present=%v dirty=%v replaceCalls=%d",
			stillPresent, stillDirty, atomic.LoadInt32(&h.alerts.replaceCalls))
	}

	// Fencing Epoch 过期报错验证
	staleRepo := &staleFencingAlertRepo{fakeAlertRepo: h.alerts, minEpoch: 5}
	h.rt.Alerts = staleRepo
	mgr.currentEpoch.Store(2)
	if err := AlertPipe.FlushStatesErr(); !errors.Is(err, store.ErrFencingStale) {
		t.Fatalf("expected ErrFencingStale for stale epoch 2 < 5, got: %v", err)
	}
	h.rt.Alerts = h.alerts

	// Shutdown 先排空 workers 再释放 K8s Lease
	lock := &timelineLeaseLock{identity: "pod-drain"}
	var seqMu sync.Mutex
	var timeline []string
	recordEvent := func(ev string) {
		seqMu.Lock()
		timeline = append(timeline, ev)
		seqMu.Unlock()
	}
	lock.onRelease = func() { recordEvent("lease_released") }

	drainMgr := NewHALeaderManager(&config.AppConfig{
		HA: config.HAConfig{
			Enabled:              true,
			PodName:              "pod-drain",
			LeaseDurationSeconds: 5,
			RenewDeadlineSeconds: 3,
			RetryPeriodSeconds:   1,
		},
	}, nil, HALeaderHooks{
		Lock: lock,
		CustomWorkersStart: func(wctx context.Context) func() {
			return func() {
				recordEvent("worker_drain_start")
				time.Sleep(60 * time.Millisecond)
				recordEvent("worker_drain_done")
			}
		},
	})
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go drainMgr.Run(runCtx)
	waitCondition(t, 5*time.Second, "drainMgr leader", drainMgr.IsLeader)
	if drainMgr.CurrentFencingEpoch() <= 0 {
		t.Fatalf("expected positive fencing epoch on leader, got %d", drainMgr.CurrentFencingEpoch())
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	drainMgr.Shutdown(shutCtx)

	seqMu.Lock()
	gotTimeline := strings.Join(timeline, " -> ")
	seqMu.Unlock()
	wantIdxDone := strings.Index(gotTimeline, "worker_drain_done")
	wantIdxRel := strings.Index(gotTimeline, "lease_released")
	if wantIdxDone < 0 || wantIdxRel < 0 || wantIdxDone > wantIdxRel {
		t.Fatalf("expected worker_drain_done BEFORE lease_released, timeline=%s", gotTimeline)
	}
}

func TestHALeaderShutdown_RespectsTimeoutWithBlockingStopCallback(t *testing.T) {
	lock := &timelineLeaseLock{identity: "pod-stuck-stop"}
	stopEntered := make(chan struct{})
	releaseStop := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseStop:
		default:
			close(releaseStop)
		}
	})

	mgr := NewHALeaderManager(&config.AppConfig{
		HA: config.HAConfig{
			Enabled:              true,
			PodName:              "pod-stuck-stop",
			LeaseDurationSeconds: 5,
			RenewDeadlineSeconds: 3,
			RetryPeriodSeconds:   1,
		},
	}, nil, HALeaderHooks{
		Lock: lock,
		CustomWorkersStart: func(context.Context) func() {
			return func() {
				close(stopEntered)
				<-releaseStop
			}
		},
	})
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go mgr.Run(runCtx)
	waitCondition(t, 5*time.Second, "stuck-stop leader", mgr.IsLeader)

	start := time.Now()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer shutCancel()
	mgr.Shutdown(shutCtx)
	elapsed := time.Since(start)

	select {
	case <-stopEntered:
	default:
		t.Fatal("expected stop callback to be invoked")
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("expected bounded Shutdown despite blocking stop callback, took %v", elapsed)
	}
	if mgr.IsLeader() {
		t.Fatal("expected IsLeader=false after Shutdown")
	}
	if mgr.WaitWithTimeout(25 * time.Millisecond) {
		t.Fatal("manager exited before its blocked stop callback")
	}
	close(releaseStop)
	if !mgr.WaitWithTimeout(time.Second) {
		t.Fatal("manager did not exit after its stop callback finished")
	}
	record, _, err := lock.Get(context.Background())
	if err != nil || record.HolderIdentity != lock.identity {
		t.Fatalf("timed-out shutdown should leave its lease to expire: record=%+v err=%v", record, err)
	}
}

func TestHALeaderShutdown_WaitsForWorkerStillStarting(t *testing.T) {
	lock := &timelineLeaseLock{identity: "pod-starting"}
	started := make(chan struct{})
	stopped := make(chan struct{})
	lock.onRelease = func() {
		select {
		case <-stopped:
		default:
			t.Error("lease released before the starting worker registered and stopped")
		}
	}
	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true}}, nil, HALeaderHooks{
		Lock: lock,
		CustomWorkersStart: func(ctx context.Context) func() {
			close(started)
			<-ctx.Done()
			return func() { close(stopped) }
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	mgr.Shutdown(shutdownCtx)
	if !mgr.WaitWithTimeout(time.Second) {
		t.Fatal("manager did not finish draining")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("worker stop callback was lost")
	}
	rec, _, err := lock.Get(shutdownCtx)
	if err != nil || rec.HolderIdentity != "" {
		t.Fatalf("drained manager should release its lease: record=%+v err=%v", rec, err)
	}
}

func TestHALeaderResign_WaitsForWorkerToFinish(t *testing.T) {
	lock := &timelineLeaseLock{identity: "pod-resigning"}
	released := make(chan struct{})
	stopped := make(chan struct{})
	lock.onRelease = func() {
		select {
		case <-stopped:
		default:
			t.Error("lease released before the resigning worker stopped")
		}
		close(released)
	}
	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true}}, nil, HALeaderHooks{Lock: lock})
	mgr.hooks.CustomWorkersStart = func(ctx context.Context) func() {
		mgr.resignCurrentElection()
		<-ctx.Done()
		return func() { close(stopped) }
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("worker could not resign and release its lease")
	}
	cancel()
	if !mgr.WaitWithTimeout(time.Second) {
		t.Fatal("manager did not exit after resignation")
	}
}

type staleFencingAlertRepo struct {
	*fakeAlertRepo
	minEpoch int64
}

func (s *staleFencingAlertRepo) ReplaceAlertStatesSnapshotFenced(ctx context.Context, expectedEpoch int64, st []store.AlertStateRecord, cs []store.AlertCycleSetRecord) error {
	if expectedEpoch < s.minEpoch {
		return store.ErrFencingStale
	}
	return s.fakeAlertRepo.ReplaceAlertStatesSnapshotFenced(ctx, expectedEpoch, st, cs)
}

// ===== 自愈真集群提取、并发配额与状态机事务、分诊会话溯源 =====

type failingQuotaAgentRepo struct {
	*testMemAgentRepo
}

func (f *failingQuotaAgentRepo) TryReserveRemediationQuota(context.Context, string, string, string, int, time.Duration, time.Time) (int64, string, error) {
	return 0, "", errors.New("mysql unavailable")
}

func TestHardening_RemediationClusterQuotaAndStateMachine(t *testing.T) {
	rt, mr, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "rem-pod")
	defer mr.Close()

	// 1) 真实 cluster 提取与 Redis 锁 key 前缀校验
	provStore, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = provStore.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:              RemediationModeAuto,
			AllowedNamespaces: []string{"orders"},
			CooldownMinutes:   0,
			MaxActionsPerHour: 1,
		},
	})
	reports, err := NewAgentAlertReportStore(filepath.Join(t.TempDir(), "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessStore, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	agentSvc := &AgentService{
		ActionLedger: NewAgentActionLedgerService(nil),
		Providers:    provStore,
		Sessions:     sessStore,
		Audit:        NewAgentAuditLog(filepath.Join(t.TempDir(), "audit.jsonl")),
	}
	inv := NewAgentInvestigator(agentSvc, reports, time.Hour, 0)
	inv.channels = func() map[string][]string { return nil }
	inv.verifyTimeout = 30 * time.Millisecond
	inv.verifyPollInterval = 10 * time.Millisecond

	var seenClusters sync.Map
	d1, rs1, p1 := makeReadyDeploy("orders", "svc-1", "app:v1", 2, 1)
	d2, rs2, p2 := makeReadyDeploy("orders", "svc-2", "app:v1", 2, 1)
	d3, rs3, p3 := makeReadyDeploy("orders", "svc-3", "app:v1", 2, 1)
	d4, rs4, p4 := makeReadyDeploy("orders", "svc-4", "app:v1", 2, 1)
	d5, rs5, p5 := makeReadyDeploy("orders", "svc-5", "app:v1", 2, 1)
	d6, rs6, p6 := makeReadyDeploy("orders", "svc-6", "app:v1", 2, 1)
	d7, rs7, p7 := makeReadyDeploy("orders", "svc-7", "app:v1", 2, 1)
	cs := k8sfake.NewSimpleClientset(
		d1, rs1, p1, d2, rs2, p2, d3, rs3, p3, d4, rs4, p4, d5, rs5, p5, d6, rs6, p6, d7, rs7, p7,
	)
	inv.k8sClientByClusterFn = func(cluster string) (kubernetes.Interface, error) {
		seenClusters.Store(cluster, true)
		return cs, nil
	}

	startReport := func(fp string, al template.Alert) *AlertReport {
		rep, ok, rerr := reports.Start(fp, al.StartsAt.UTC().Format(time.RFC3339), al.Labels["alertname"], al.Labels["severity"], al.Labels, nil)
		if rerr != nil || !ok || rep == nil {
			t.Fatalf("reports.Start(%s) failed: ok=%v err=%v", fp, ok, rerr)
		}
		return rep
	}

	// 并发 5 个自动自愈请求（每小时上限=1） -> 仅允许 1 个执行，其余 4 个原子降级为 pending_approval
	reportIDs := make([]string, 5)
	toks := make([]string, 5)
	cancels := make([]func(), 5)
	for i := 0; i < 5; i++ {
		al := template.Alert{
			Status:      "firing",
			Fingerprint: fmt.Sprintf("fp-rem-%d", i),
			Labels:      template.KV{"alertname": "Crash", "cluster": "PROD-2", "namespace": "orders", "severity": "critical"},
			StartsAt:    time.Now(),
		}
		rep := startReport(al.Fingerprint, al)
		reportIDs[i] = rep.ID
		toks[i], cancels[i] = inv.registerRemediationRun(rep.ID, al, RemediationModeAuto)
	}
	defer func() {
		for _, c := range cancels {
			c()
		}
	}()

	var executedCount, pendingCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			reqCtx := withRemediationRunToken(context.Background(), toks[i])
			res, err := inv.HandleRemediationToolCall(reqCtx, remediationToolRequest{
				Tool: remediationToolDeletePod, Namespace: "orders",
				TargetName: fmt.Sprintf("svc-%d-pod-1", i+1), Reason: "oom restart",
			})
			if err != nil {
				t.Errorf("worker %d unexpected err: %v", i, err)
				return
			}
			st, _ := res["status"].(string)
			switch st {
			case RemediationStatusExecuted, RemediationStatusExecuting:
				executedCount.Add(1)
			case RemediationStatusPending:
				pendingCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if executedCount.Load() != 1 || pendingCount.Load() != 4 {
		t.Fatalf("expected 1 executed and 4 pending_approval under MaxActionsPerHour=1, got exec=%d pending=%d",
			executedCount.Load(), pendingCount.Load())
	}
	if _, ok := seenClusters.Load("PROD-2"); !ok {
		t.Fatal("expected k8sClientByClusterFn to receive real cluster PROD-2 from report.Labels")
	}

	// 2) TryReserveRemediationQuota 出错 fail-closed 降级为 pending_approval
	rt.Agent = &failingQuotaAgentRepo{testMemAgentRepo: agentRepo}
	alFail := template.Alert{
		Status: "firing", Fingerprint: "fp-fail-closed",
		Labels: template.KV{"alertname": "FailClosed", "cluster": "PROD-2", "namespace": "orders", "severity": "critical"}, StartsAt: time.Now(),
	}
	repFail := startReport(alFail.Fingerprint, alFail)
	tokFail, cancelFail := inv.registerRemediationRun(repFail.ID, alFail, RemediationModeAuto)
	defer cancelFail()
	resFail, err := inv.HandleRemediationToolCall(withRemediationRunToken(context.Background(), tokFail), remediationToolRequest{
		Tool: remediationToolDeletePod, Namespace: "orders", TargetName: "svc-6-pod-1", Reason: "db outage test",
	})
	if err != nil || resFail["status"] != RemediationStatusPending {
		t.Fatalf("quota DB failure must fail-closed to pending_approval, got res=%+v err=%v", resFail, err)
	}
	rt.Agent = agentRepo

	// 3) K8s 执行前校验中止（如告警已恢复导致 Append 失败）-> 调用 DeleteRemediationExecByID 释放预占配额
	agentRepo.mu.Lock()
	agentRepo.remedExecs = nil
	agentRepo.mu.Unlock()
	alRace := template.Alert{
		Status: "firing", Fingerprint: "fp-race-abort",
		Labels: template.KV{"alertname": "RaceAbort", "cluster": "PROD-2", "namespace": "orders", "severity": "critical"}, StartsAt: time.Now(),
	}
	repRace := startReport(alRace.Fingerprint, alRace)
	reservedID, _, qErr := agentRepo.TryReserveRemediationQuota(context.Background(), "orders/Deployment/svc-3", "PROD-2", "orders", 5, 0, time.Now())
	if qErr != nil || reservedID == 0 {
		t.Fatalf("TryReserveRemediationQuota failed: %v", qErr)
	}
	reports.MarkResolved(repRace.Fingerprint, repRace.StartsAt, time.Now().UTC().Format(time.RFC3339))
	if aErr := reports.appendRemediationAction(repRace.ID, RemediationAction{ID: "rem-abort", Status: RemediationStatusExecuting}, true, true); aErr == nil {
		t.Fatal("expected appendRemediationAction on resolved report to fail")
	} else {
		releaseReservedRemediationQuota(reservedID)
	}
	agentRepo.mu.Lock()
	leftExecs := len(agentRepo.remedExecs)
	agentRepo.mu.Unlock()
	if leftExecs != 0 {
		t.Fatalf("expected pre-K8s abort to rollback reserved quota via DeleteRemediationExecByID, left=%d", leftExecs)
	}

	// 4) UpdateReportTx 严格状态机：Approve vs Reject 并发互斥（Reject 绝不覆盖 executing，Approve 绝不执行 rejected）
	alRaceAR := template.Alert{
		Status: "firing", Fingerprint: "fp-approve-reject",
		Labels: template.KV{"alertname": "RaceAR", "cluster": "PROD-2", "namespace": "orders", "severity": "critical"}, StartsAt: time.Now(),
	}
	repAR := startReport(alRaceAR.Fingerprint, alRaceAR)
	pendingAct := RemediationAction{
		ID: "rem-ar-1", Tool: remediationToolDeletePod, RiskTier: remediationRiskL1,
		Namespace: "orders", TargetKind: "Pod", TargetName: "svc-7-pod-1", OwnerWorkload: "Deployment/svc-7",
		Reason: "race", Status: RemediationStatusPending, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	if err := reports.AppendRemediationAction(repAR.ID, pendingAct); err != nil {
		t.Fatal(err)
	}
	var approveErr, rejectErr error
	var raceWG sync.WaitGroup
	raceWG.Add(2)
	go func() {
		defer raceWG.Done()
		_, _, approveErr = inv.ApproveRemediationAction(context.Background(), repAR.ID, pendingAct.ID)
	}()
	go func() {
		defer raceWG.Done()
		_, _, rejectErr = inv.RejectRemediationAction(repAR.ID, pendingAct.ID, "rejected by ops")
	}()
	raceWG.Wait()
	if (approveErr == nil && rejectErr == nil) || (approveErr != nil && rejectErr != nil) {
		t.Fatalf("expected exactly one of Approve/Reject to win: approveErr=%v rejectErr=%v", approveErr, rejectErr)
	}
	finalAR := reports.Get(repAR.ID)
	if approveErr == nil && finalAR.RemediationActions[0].Status != RemediationStatusExecuted {
		t.Fatalf("Approve won so status must end executed, got %s", finalAR.RemediationActions[0].Status)
	}
	if rejectErr == nil && finalAR.RemediationActions[0].Status != RemediationStatusRejected {
		t.Fatalf("Reject won so status must end rejected, got %s", finalAR.RemediationActions[0].Status)
	}

	// 5) Investigate runOnce 会话溯源元数据与 ExecutionScope
	var capturedReq *AgentChatRequest
	inv.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		capturedReq = req
		r, _ := json.Marshal(map[string]any{"session_id": req.SessionID})
		emit("resolved", r)
		emit("message_delta", raw(map[string]any{"text": "root cause ok"}))
		b, _ := json.Marshal(map[string]any{"num_turns": 1})
		emit("done", b)
		return nil
	}
	job := investigateJob{
		reportID: repAR.ID,
		alert: template.Alert{
			Labels:   template.KV{"alertname": "OrderOOM", "cluster": "PROD-2", "namespace": "orders", "severity": "critical"},
			StartsAt: time.Now(),
		},
	}
	_, sessID, _, _, _, rErr := inv.runOnce(job, &AgentCredentials{ProviderID: "p1", ProviderName: "deepseek", Model: "ds-chat"}, RemediationModeApproval, "tok")
	if rErr != nil || capturedReq == nil || sessID == "" {
		t.Fatalf("runOnce failed: err=%v req=%+v sessID=%q", rErr, capturedReq, sessID)
	}
	if capturedReq.OwnerUserID != "system:investigate" || capturedReq.SourceCluster != "PROD-2" ||
		capturedReq.SourceNamespace != "orders" || capturedReq.SourceRef != repAR.ID {
		t.Fatalf("unexpected investigate request provenance: %+v", capturedReq)
	}
	if capturedReq.ExecutionScope == nil || capturedReq.ExecutionScope.SystemKind != AgentSessionKindInvestigate ||
		capturedReq.ExecutionScope.TargetCluster != "PROD-2" {
		t.Fatalf("unexpected investigate ExecutionScope: %+v", capturedReq.ExecutionScope)
	}
	createdSess := sessStore.Get(sessID)
	if createdSess == nil || createdSess.OwnerUserID != "system:investigate" || createdSess.SourceCluster != "PROD-2" ||
		createdSess.SourceNamespace != "orders" || createdSess.SourceRef != repAR.ID {
		t.Fatalf("unexpected persisted investigate session metadata: %+v", createdSess)
	}
}

// ===== Leader 定期 OOM 回收（即使禁用自动 Dump）与分页隔离 Pod 对账 =====

type paginatedOOMRepo struct {
	*fakeOOMRepo
	ordered []*store.OOMDumpRecord
	maxPage int
}

func (p *paginatedOOMRepo) ListRecords(_ context.Context, filter store.OOMDumpRecordFilter) ([]store.OOMDumpRecord, int, error) {
	if filter.Status != string(model.DumpStatusDumping) {
		return []store.OOMDumpRecord{}, 0, nil
	}
	if filter.Page > p.maxPage {
		p.maxPage = filter.Page
	}
	page := filter.Page
	if page < 1 {
		page = 1
	}
	size := filter.PageSize
	if size <= 0 {
		size = 50
	}
	start := (page - 1) * size
	if start >= len(p.ordered) {
		return []store.OOMDumpRecord{}, len(p.ordered), nil
	}
	end := start + size
	if end > len(p.ordered) {
		end = len(p.ordered)
	}
	out := make([]store.OOMDumpRecord, 0, end-start)
	for _, r := range p.ordered[start:end] {
		out = append(out, *r)
	}
	return out, len(p.ordered), nil
}

func TestHardening_OOMReclaimAndPaginatedQuarantineReconcile(t *testing.T) {
	h := newHATestHarness(t, "oom-leader", true)
	now := time.Now().UTC()

	// 1) Leader maintenance loop 在 AutoDump 禁用时依然执行 ReclaimStaleOOMRecords
	staleAt := now.Add(-5 * time.Minute)
	_ = h.oom.CreateRecord(context.Background(), &store.OOMDumpRecord{
		ID: "oom-stale-1", Namespace: "biz", PodName: "dead-pod", Status: string(model.DumpStatusDumping),
		HeartbeatAt: &staleAt, CreatedAt: staleAt,
	})
	savedLogOOM := LogOOMAutoDump
	LogOOMAutoDump = nil
	t.Cleanup(func() { LogOOMAutoDump = savedLogOOM })

	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: false}}, nil, HALeaderHooks{})
	mCtx, mCancel := context.WithCancel(context.Background())
	go mgr.runLeaderMaintenanceLoop(mCtx)
	waitCondition(t, 3*time.Second, "Leader loop ReclaimStaleOOMRecords", func() bool {
		rec, err := h.oom.GetRecord(context.Background(), "oom-stale-1")
		return err == nil && rec.Status == string(model.DumpStatusFailed)
	})
	mCancel()

	// 2) > 200 条活跃 record 时分页加载保护集合（第 2 页第 250 条 Pod 不得被误删）
	paged := &paginatedOOMRepo{fakeOOMRepo: h.oom}
	for i := 1; i <= 250; i++ {
		hb := now
		paged.ordered = append(paged.ordered, &store.OOMDumpRecord{
			ID: fmt.Sprintf("rec-%d", i), Namespace: "biz", PodName: fmt.Sprintf("pod-active-%d", i),
			Status: string(model.DumpStatusDumping), HeartbeatAt: &hb, CreatedAt: now,
		})
	}
	h.rt.OOM = paged

	cs := k8sfake.NewSimpleClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod-active-250", UID: "active", ResourceVersion: "1", Annotations: map[string]string{oomDumpAtAnnotation: staleAt.Format(time.RFC3339)}, Namespace: "biz", Labels: map[string]string{oomDumpQuarantineLabel: oomDumpQuarantineValue}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod-orphan-stale", UID: "orphan", ResourceVersion: "1", Annotations: map[string]string{oomDumpAtAnnotation: staleAt.Format(time.RFC3339)}, Namespace: "biz", Labels: map[string]string{oomDumpQuarantineLabel: oomDumpQuarantineValue}}},
	)
	cleanupQuarantinedPodsWithContext(context.Background(), cs, []string{"biz"})

	if paged.maxPage != 0 {
		t.Fatalf("cleanup used paginated reads: %d", paged.maxPage)
	}
	if _, err := cs.CoreV1().Pods("biz").Get(context.Background(), "pod-active-250", metav1.GetOptions{}); err != nil {
		t.Fatalf("page-2 active pod pod-active-250 must be protected, get err=%v", err)
	}
	if _, err := cs.CoreV1().Pods("biz").Get(context.Background(), "pod-orphan-stale", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("orphan quarantined pod should be deleted, got err=%v", err)
	}
}

// ===== TurnBroker Per-Turn 隔离、并发启动原子抢占与陈旧本地回合绕过 =====

func TestHardening_TurnBrokerPerTurnIsolationAndStaleLocal(t *testing.T) {
	origRT := GetHARuntime()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	t.Cleanup(func() {
		SetHARuntime(origRT)
		_ = rs.Close()
		mr.Close()
	})

	const sid = "sess-per-turn-1"
	turn2Release := make(chan struct{})
	turn2Stopped := make(chan struct{}, 1)

	brokerA := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			d, _ := json.Marshal(map[string]any{"text": "from-turn-1"})
			emit("message_delta", d)
			done, _ := json.Marshal(map[string]any{"num_turns": 1})
			emit("done", done)
			return nil
		},
		stopUpstream: func(string) error { return nil },
	}
	defer brokerA.Close()

	// Pod A 运行 Turn 1 并结束
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-a", HAEnabled: true})
	t1, err := brokerA.Start(&AgentChatRequest{SessionID: sid, Message: "first"}, "Turn1")
	if err != nil {
		t.Fatalf("Pod A Turn 1 Start failed: %v", err)
	}
	waitCondition(t, 3*time.Second, "Turn 1 done", t1.Done)
	t1ID := t1.TurnID()

	// Pod B 启动 Turn 2 并保持运行
	brokerB := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			d, _ := json.Marshal(map[string]any{"text": "from-turn-2"})
			emit("message_delta", d)
			<-turn2Release
			done, _ := json.Marshal(map[string]any{"num_turns": 1})
			emit("done", done)
			return nil
		},
		stopUpstream: func(s string) error {
			select {
			case turn2Stopped <- struct{}{}:
			default:
			}
			return nil
		},
	}
	defer brokerB.Close()

	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-b", HAEnabled: true})
	t2, err := brokerB.Start(&AgentChatRequest{SessionID: sid, Message: "second"}, "Turn2")
	if err != nil {
		t.Fatalf("Pod B Turn 2 Start failed: %v", err)
	}
	t2ID := t2.TurnID()
	if t2ID == "" || t2ID == t1ID {
		t.Fatalf("expected distinct turnIDs, t1=%q t2=%q", t1ID, t2ID)
	}

	// 验证隔离后的 Redis 事件 key 仅含本轮事件
	ev1Len, _ := rdb.LLen(context.Background(), store.RedisKeyAgentTurnEventsForTurn(sid, t1ID)).Result()
	ev2Len, _ := rdb.LLen(context.Background(), store.RedisKeyAgentTurnEventsForTurn(sid, t2ID)).Result()
	if ev1Len == 0 || ev2Len == 0 {
		t.Fatalf("expected isolated per-turn event lists, ev1=%d ev2=%d", ev1Len, ev2Len)
	}

	// 并发尝试对同一正在运行的 Turn 2 再次 Start -> 必须被 2-key Lua 锁拒绝
	if _, err := brokerA.Start(&AgentChatRequest{SessionID: sid, Message: "dup"}, "Dup"); err == nil {
		t.Fatal("expected concurrent Start on active session to fail via Lua active lock")
	}

	// Pod A 持有已结束的本地 Turn 1，调用 Get(sid) 必须绕过陈旧本地回合返回远端 Turn 2
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-a", HAEnabled: true})
	gotRemote := brokerA.Get(sid)
	if gotRemote == nil || gotRemote.TurnID() != t2ID || gotRemote.Done() {
		t.Fatalf("Pod A Get must return remote Turn 2 (%s), got %+v", t2ID, gotRemote)
	}
	backlog, subCh, unsub := gotRemote.Subscribe()
	defer unsub()
	for _, ev := range backlog {
		if strings.Contains(string(ev.Data), "from-turn-1") {
			t.Fatalf("Turn 2 backlog must NOT leak Turn 1 events: %s", ev.Data)
		}
	}
	// 注入一条来自 Turn 1 的旧 Pub/Sub 帧 -> 必须被 turnID 过滤丢弃
	stalePub, _ := json.Marshal(redisTurnPubEvent{TurnID: t1ID, Seq: 99, Event: "message_delta", Data: raw(map[string]any{"text": "stale-t1"})})
	_ = rs.Publish(context.Background(), store.RedisChannelAgentTurn(sid), string(stalePub))
	livePub, _ := json.Marshal(redisTurnPubEvent{TurnID: t2ID, Seq: 99, Event: "message_delta", Data: raw(map[string]any{"text": "live-t2"})})
	_ = rs.Publish(context.Background(), store.RedisChannelAgentTurn(sid), string(livePub))
	select {
	case ev := <-subCh:
		if !strings.Contains(string(ev.Data), "live-t2") {
			t.Fatalf("expected stale Turn 1 event filtered out, got: %s", ev.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for filtered live Turn 2 event")
	}

	// Pod A 调用 StopTurn(sid, t2ID) 必须经由 Redis 控制通道路由至 Pod B，而不是因本地 Turn 1 已结束报错
	if err := brokerA.StopTurn(sid, t2ID); err != nil {
		t.Fatalf("Pod A StopTurn(sid, t2ID) should relay to Pod B Turn 2, got err=%v", err)
	}
	select {
	case <-turn2Stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("expected Pod B stopUpstream to be triggered via cross-replica relay")
	}
	close(turn2Release)
	waitCondition(t, 3*time.Second, "Turn 2 finished", t2.Done)
}

// ===== 定时巡检原子 DB 并发拦截与系统会话溯源 =====

func TestHardening_ScheduleAtomicReservationAndProvenance(t *testing.T) {
	_, mr, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "sched-pod")
	defer mr.Close()

	schedStore, err := NewAgentScheduleStore(filepath.Join(t.TempDir(), "schedules.json"), filepath.Join(t.TempDir(), "runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := schedStore.CreateSchedule(AgentSchedule{
		Name: "Daily Check", Enabled: true, Cron: "* * * * *", Timezone: "UTC", Prompt: "inspect cluster",
	})
	if err != nil {
		t.Fatal(err)
	}

	provStore, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := createTestProvider(t, provStore, AgentTemplateDeepseek, "sk-12345")
	if err := provStore.UpdateSettings(AgentSceneSettings{
		Investigate: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatal(err)
	}
	sessStore, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	chatStarted := make(chan struct{}, 1)
	var capturedMu sync.Mutex
	var capturedReqs []*AgentChatRequest
	agentSvc := &AgentService{Providers: provStore, Sessions: sessStore}
	sA := NewAgentScheduler(agentSvc, schedStore)
	sB := NewAgentScheduler(agentSvc, schedStore)
	chatMock := func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		capturedMu.Lock()
		capturedReqs = append(capturedReqs, req)
		capturedMu.Unlock()
		select {
		case chatStarted <- struct{}{}:
		default:
		}
		<-gate
		b, _ := json.Marshal(map[string]any{"num_turns": 1})
		emit("done", b)
		return nil
	}
	sA.chatFn = chatMock
	sB.chatFn = chatMock

	// 1) 手动 TriggerNow 与 Cron enqueueRun 并发：原子 DB 占位只放行 1 个
	var wg sync.WaitGroup
	var okCnt, conflictCnt atomic.Int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := sA.TriggerNow(sched.ID); err == nil {
			okCnt.Add(1)
		} else if strings.Contains(err.Error(), "正在运行中") {
			conflictCnt.Add(1)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := sB.enqueueRun(sched, ScheduleTriggerCron); err == nil {
			okCnt.Add(1)
		} else if strings.Contains(err.Error(), "正在运行中") {
			conflictCnt.Add(1)
		}
	}()
	wg.Wait()
	if okCnt.Load() != 1 || conflictCnt.Load() != 1 {
		t.Fatalf("expected 1 allowed and 1 conflict between Manual and Cron, ok=%d conflict=%d", okCnt.Load(), conflictCnt.Load())
	}

	select {
	case <-chatStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for schedule chatMock to start")
	}

	close(gate)
	sA.Stop()
	sB.Stop()

	// 校验系统会话溯源与 ExecutionScope
	capturedMu.Lock()
	reqsCopy := append([]*AgentChatRequest(nil), capturedReqs...)
	capturedMu.Unlock()
	if len(reqsCopy) != 1 || reqsCopy[0].OwnerUserID != "system:schedule" || reqsCopy[0].SourceRef != sched.ID ||
		reqsCopy[0].ExecutionScope == nil || reqsCopy[0].ExecutionScope.SystemKind != AgentSessionKindSchedule {
		t.Fatalf("unexpected schedule provenance/ExecutionScope: %+v", reqsCopy)
	}
	allSessions := sessStore.ListForOwner("system:schedule")
	if len(allSessions) != 1 || allSessions[0].SourceRef != sched.ID || allSessions[0].Kind != AgentSessionKindSchedule {
		t.Fatalf("unexpected system:schedule session records: %+v", allSessions)
	}

	// 2) Redis 故障（mr.Close()）下双副本同时 tick() -> 依赖 DB 唯一运行约束仍最多只允许启动 1 次
	mr.Close()
	gate2 := make(chan struct{})
	sA2 := NewAgentScheduler(agentSvc, schedStore)
	sB2 := NewAgentScheduler(agentSvc, schedStore)
	sA2.chatFn = func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		<-gate2
		emit("done", raw(map[string]any{"num_turns": 1}))
		return nil
	}
	sB2.chatFn = sA2.chatFn

	nowTick := time.Now().UTC()
	var tickWG sync.WaitGroup
	tickWG.Add(2)
	go func() { defer tickWG.Done(); sA2.tick(nowTick) }()
	go func() { defer tickWG.Done(); sB2.tick(nowTick) }()
	tickWG.Wait()

	agentRepo.mu.Lock()
	runningCount := 0
	for _, r := range agentRepo.scheduleRuns {
		if r.ScheduleID == sched.ID && r.Status == ScheduleRunStatusRunning {
			runningCount++
		}
	}
	agentRepo.mu.Unlock()
	if runningCount != 1 {
		t.Fatalf("even when Redis is down, DB CreateRunIfIdle must allow at most 1 running run, got %d", runningCount)
	}
	close(gate2)
	sA2.Stop()
	sB2.Stop()
}

// ===== HostStore 按版本局部探测回写（绝不覆盖编辑或复活已删主机） =====

func TestHardening_HostProbeVersionCheckNoResurrect(t *testing.T) {
	h := newHATestHarness(t, "host-pod", true)
	now := time.Now().UTC().Format(time.RFC3339)
	_ = h.hosts.UpsertHost(context.Background(), &store.HostAsset{
		ID: "h-1", Name: "web-01", IP: "10.0.0.10", Port: 22, Version: 1, Status: "unknown", CreatedAt: now, UpdatedAt: now,
	})

	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Case A: 并发编辑把 Version 升至 2 -> 携带旧 Version=1 的探测回写被拒并刷新缓存
	_ = h.hosts.UpsertHost(context.Background(), &store.HostAsset{
		ID: "h-1", Name: "web-01-renamed", IP: "10.0.0.10", Port: 22, Version: 2, Status: "unknown", CreatedAt: now, UpdatedAt: now,
	})
	if _, err := hs.UpdateHostProbeResultWithVersion("h-1", 1, "online", 12, "", &HostSystemInfo{OSName: "Ubuntu"}); err == nil {
		t.Fatal("expected stale version 1 probe update to fail against version 2")
	}
	gotList := hs.ListHosts()
	if len(gotList) != 1 || gotList[0].Name != "web-01-renamed" || gotList[0].Version != 2 || gotList[0].Status != "unknown" {
		t.Fatalf("stale probe must not overwrite edited host and must reload cache, got %+v", gotList)
	}

	// Case B: 匹配 Version=2 -> 局部状态更新成功，且 sysInfo==nil 不清空硬件水位
	if updated, err := hs.UpdateHostProbeResultWithVersion("h-1", 2, "online", 8, "", &HostSystemInfo{OSName: "Ubuntu", CPUCores: 8}); err != nil || updated.Status != "online" {
		t.Fatalf("matching version 2 probe failed: updated=%+v err=%v", updated, err)
	}
	if updated2, err := hs.UpdateHostProbeResultWithVersion("h-1", 2, "offline", 0, "dial timeout", nil); err != nil || updated2.SystemInfo.CPUCores != 8 {
		t.Fatalf("sysInfo=nil failure probe must preserve existing SystemInfo, got %+v err=%v", updated2, err)
	}

	// Case C: 主机被删除后，陈旧探测不得复活它，且重刷缓存移除该主机
	_ = h.hosts.DeleteHost(context.Background(), "h-1")
	if _, err := hs.UpdateHostProbeResultWithVersion("h-1", 2, "online", 5, "", &HostSystemInfo{OSName: "Ubuntu"}); err == nil {
		t.Fatal("probe after host deletion must fail and not resurrect deleted host")
	}
	if listAfterDel := hs.ListHosts(); len(listAfterDel) != 0 {
		t.Fatalf("deleted host must not remain or be resurrected in cache, got %+v", listAfterDel)
	}
}

type failingAlertStatesRepo struct {
	*fakeAlertRepo
	failList    atomic.Bool
	failReplace atomic.Bool
}

func (r *failingAlertStatesRepo) ListAlertStates(ctx context.Context) ([]store.AlertStateRecord, error) {
	if r.failList.Load() {
		return nil, errors.New("simulated pg list failure")
	}
	return r.fakeAlertRepo.ListAlertStates(ctx)
}

func (r *failingAlertStatesRepo) ReplaceAlertStatesSnapshotFenced(ctx context.Context, epoch int64, states []store.AlertStateRecord, cycleSets []store.AlertCycleSetRecord) error {
	if r.failReplace.Load() {
		return errors.New("simulated transient pg write failure")
	}
	return r.fakeAlertRepo.ReplaceAlertStatesSnapshotFenced(ctx, epoch, states, cycleSets)
}

func TestHardening_HALeaderAlertPreloadResignShutdownFlushAndDirtyRetry(t *testing.T) {
	h := newHATestHarness(t, "leader-alert-sync", true)
	failRepo := &failingAlertStatesRepo{fakeAlertRepo: h.alerts}
	h.rt.Alerts = failRepo

	seedTime := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	seedAlert := template.Alert{
		Status:      "firing",
		Labels:      template.KV{"alertname": "接口P95错误率超标(P1)", "severity": "critical", "path": "/api/orders"},
		StartsAt:    seedTime,
		Fingerprint: "",
	}
	seedJSON, _ := jsonMarshalHelper(seedAlert)
	seedKey := alertKey(seedAlert)
	_ = h.alerts.ReplaceAlertStatesSnapshot(context.Background(), []store.AlertStateRecord{{
		Fingerprint: seedKey,
		AlertJSON:   seedJSON,
		FirstSeen:   seedTime,
		Notified:    true,
	}}, []store.AlertCycleSetRecord{{
		SourceKey:    "nginx",
		Fingerprints: []string{seedKey},
	}})

	savedPipe := AlertPipe
	defer func() {
		if AlertPipe != nil && AlertPipe != savedPipe {
			AlertPipe.Stop()
		}
		AlertPipe = savedPipe
	}()
	if err := InitAlertPipeline(&config.AppConfig{AlertPipeline: config.AlertPipelineConfig{RepeatInterval: "10m"}}); err != nil {
		t.Fatal(err)
	}

	// 1) Reload 失败时 HA Leader 必须放弃领导权而不覆盖 PG alert_states
	failRepo.failList.Store(true)
	AlertPipe.mu.Lock()
	AlertPipe.states = make(map[string]*alertState)
	AlertPipe.cycleSets = make(map[string]map[string]struct{})
	AlertPipe.mu.Unlock()

	resignedCh := make(chan struct{}, 1)
	mgrFail := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true, PodName: "pod-fail"}}, nil, HALeaderHooks{})
	termFail := mgrFail.installTerm(func() {
		select {
		case resignedCh <- struct{}{}:
		default:
		}
	})
	mgrFail.onStartedLeading(context.Background(), termFail)
	select {
	case <-resignedCh:
	case <-time.After(time.Second):
		t.Fatal("expected HA leader to resign when ReloadPipelineSnapshotFromHA fails")
	}
	if mgrFail.IsLeader() {
		t.Fatal("leader must not mark IsLeader=true after snapshot reload failure")
	}
	failRepo.failList.Store(false)
	if cur, _ := h.alerts.ListAlertStates(context.Background()); len(cur) != 1 || cur[0].Fingerprint != seedKey {
		t.Fatalf("PG alert_states must stay intact after failed leader preload, got %+v", cur)
	}

	// 2) Shutdown 在排空后、清零 fencing epoch 前强制将脏状态刷新到 PG；瞬时写失败保留 dirty=true
	lock := &timelineLeaseLock{identity: "pod-flush"}
	mgrOK := NewHALeaderManager(&config.AppConfig{
		HA: config.HAConfig{
			Enabled:              true,
			PodName:              "pod-flush",
			LeaseDurationSeconds: 5,
			RenewDeadlineSeconds: 3,
			RetryPeriodSeconds:   1,
		},
	}, nil, HALeaderHooks{
		Lock:               lock,
		CustomWorkersStart: func(context.Context) func() { return func() {} },
	})
	SetHALeader(mgrOK)
	defer SetHALeader(nil)

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go mgrOK.Run(runCtx)
	waitCondition(t, 5*time.Second, "mgrOK leader", mgrOK.IsLeader)

	// 预热应在 isLeader=true 前已完成
	if got := AlertPipe.CycleAlerts("nginx"); len(got) != 1 || !got[seedKey].StartsAt.Equal(seedTime) {
		t.Fatalf("expected CycleAlerts('nginx') preloaded with seedTime, got %+v", got)
	}

	// 瞬时 PG 写库失败时，flushPipelineStatesInternal 必须保留 dirty=true 以便重试
	failRepo.failReplace.Store(true)
	AlertPipe.mu.Lock()
	AlertPipe.dirty = true
	AlertPipe.mu.Unlock()
	if err := flushPipelineStatesInternal(AlertPipe, true); err == nil {
		t.Fatal("expected transient PG write error")
	}
	AlertPipe.mu.Lock()
	stillDirty := AlertPipe.dirty
	AlertPipe.mu.Unlock()
	if !stillDirty {
		t.Fatal("expected AlertPipe.dirty to stay true after transient HA write failure")
	}
	failRepo.failReplace.Store(false)

	// 注入新状态后立即 Shutdown，验证 Shutdown 在释放 Lease 前强制落盘
	newAlert := template.Alert{
		Status:      "firing",
		Labels:      template.KV{"alertname": "PostDrainAlert", "severity": "warning"},
		StartsAt:    seedTime.Add(5 * time.Minute),
		Fingerprint: "fp-post-drain",
	}
	AlertPipe.Process([]template.Alert{newAlert})
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	mgrOK.Shutdown(shutCtx)

	stored, err := h.alerts.ListAlertStates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	foundPostDrain := false
	for _, rec := range stored {
		if rec.Fingerprint == "am:fp-post-drain" {
			foundPostDrain = true
			break
		}
	}
	if !foundPostDrain {
		t.Fatalf("expected Shutdown to flush am:fp-post-drain before releasing Lease, got %+v", stored)
	}
}
