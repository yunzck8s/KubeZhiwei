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
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/prometheus/alertmanager/template"
	"k8s.io/client-go/kubernetes/fake"
)

func firstTestEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func requireLiveHAEnv(t *testing.T) (string, []string) {
	t.Helper()
	dsn := firstTestEnv("KUBEA_TEST_PG_DSN", "KUBEA_PG_DSN")
	rawAddrs := firstTestEnv("KUBEA_TEST_VALKEY_ADDRS", "KUBEA_TEST_REDIS_ADDRS")
	if dsn == "" || rawAddrs == "" {
		t.Skip("KUBEA_TEST_PG_DSN / KUBEA_TEST_VALKEY_ADDRS not set; skipping live HA integration test")
	}
	var addrs []string
	for _, part := range strings.Split(rawAddrs, ",") {
		if s := strings.TrimSpace(part); s != "" {
			addrs = append(addrs, s)
		}
	}
	if len(addrs) == 0 {
		t.Skip("KUBEA_TEST_VALKEY_ADDRS empty; skipping live HA integration test")
	}
	return dsn, addrs
}

func mustNoErr(t *testing.T, err error, label string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s failed: %v", label, err)
	}
}

func buildIntegrationHAConfig(t *testing.T, dsn string, addrs []string, adminPass string) *config.AppConfig {
	t.Helper()
	tmp := t.TempDir()
	p := func(name string) string { return filepath.Join(tmp, name) }
	valkeyPass := firstTestEnv("KUBEA_TEST_VALKEY_PASSWORD", "KUBEA_TEST_REDIS_PASSWORD")
	t.Setenv("KUBEA_PG_DSN", dsn)
	t.Setenv("KUBEA_VALKEY_ADDRS", strings.Join(addrs, ","))
	t.Setenv("KUBEA_VALKEY_PASSWORD", valkeyPass)
	t.Setenv("KUBEA_SECRET_KEY", "it-secret-key-32-bytes-minimum!!")
	t.Setenv("KUBEA_ADMIN_PWD", adminPass)
	t.Setenv("KUBEA_HA_ENABLED", "false")
	savedUser, savedPwd, savedExplicit := config.AdminUser, config.AdminPwd, config.AdminPwdExplicit
	t.Cleanup(func() {
		config.AdminUser, config.AdminPwd, config.AdminPwdExplicit = savedUser, savedPwd, savedExplicit
	})
	cfg := &config.AppConfig{
		Auth:     config.AuthConfig{Username: "admin", Password: adminPass},
		Postgres: config.PostgresConfig{DSN: dsn},
		Redis:    config.RedisConfig{Addrs: addrs, Password: valkeyPass},
		Security: config.SecurityConfig{
			SecretKey: "it-secret-key-32-bytes-minimum!!", LoginMaxAttempts: 5, LoginLockoutMinutes: 15, SessionTTLHours: 24, PasswordMinLength: 8,
		},
		Alertmanager: config.AlertmanagerConfig{APIURL: "off"}, HostsFile: p("hosts.json"),
		HostAuditFile: p("host_audit.jsonl"), PlatformAuditFile: p("platform_audit.jsonl"), NotifiersFile: p("notifiers.json"),
		AlertPipeline: config.AlertPipelineConfig{SilencesFile: p("silences.json"), StatesFile: p("alert_states.json")},
		Monitor:       config.MonitorConfig{SLASettingsFile: p("monitor_sla_settings.json")},
		Agent: config.AgentConfig{
			SkillsStateFile: p("agent_skills.json"), ProvidersFile: p("agent_providers.json"),
			SidecarSettingsFile: p("agent_sidecar_settings.json"), SessionsFile: p("agent_sessions.json"),
			AuditFile: p("agent_audit.jsonl"), InvestigateReportsFile: p("agent_alert_reports.json"),
			SchedulesFile: p("agent_schedules.json"), ScheduleRunsFile: p("agent_schedule_runs.json"),
		},
	}
	config.ApplyAuthConfig(cfg.Auth)
	return cfg
}

func setupIntegrationHAReset(t *testing.T, cfg *config.AppConfig, testUser, roleCode, provID, expSessID string) {
	t.Helper()
	prevRT, prevWH := GetHARuntime(), config.GetWebhookConfig()
	config.SetWebhookConfig(cfg)
	t.Cleanup(func() {
		_ = CloseHARuntime()
		SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		rbacLocalMu.Lock()
		rbacLocalCache = make(map[string]cachedPrincipalEnvelope)
		rbacLocalMu.Unlock()
		cCtx, cCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cCancel()
		if pg, err := store.OpenPostgres(cCtx, cfg.Postgres); err == nil {
			defer pg.Close()
			for _, q := range [][2]string{
				{`DELETE FROM sessions WHERE id = $1`, expSessID},
				{`DELETE FROM roles WHERE code = $1`, roleCode},
				{`DELETE FROM agent_providers WHERE id = $1`, provID},
			} {
				if q[1] != "" {
					_, _ = pg.DB().ExecContext(cCtx, q[0], q[1])
				}
			}
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM users WHERE username IN ($1, 'admin')`, testUser)
			if provID != "" {
				_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM legacy_import_state WHERE import_key = 'agent_providers'`)
			}
		}
	})
}

func TestIntegrationHARuntimeAndAuthRBACE2E(t *testing.T) {
	dsn, addrs := requireLiveHAEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminPass := "ItBootstrapPass1!"
	cfg := buildIntegrationHAConfig(t, dsn, addrs, adminPass)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	provID, testUser, roleCode := "prov-it-"+tag, "it-ops-"+tag, "it_pod_reader_"+tag
	setupIntegrationHAReset(t, cfg, testUser, roleCode, provID, "")

	provPayload, _ := json.Marshal(map[string]any{
		"providers": []map[string]any{{
			"id": provID, "name": "it-provider", "template": "deepseek",
			"base_url": "https://api.deepseek.com/anthropic", "auth_style": "x-api-key",
			"api_key": "sk-it-live-secret", "enabled": true, "models": []any{},
		}},
	})
	mustNoErr(t, os.WriteFile(cfg.Agent.ProvidersFile, provPayload, 0o600), "write providers fixture")
	if prePG, err := store.OpenPostgres(ctx, cfg.Postgres); err == nil {
		_, _ = prePG.DB().ExecContext(ctx, `DELETE FROM legacy_import_state WHERE import_key = 'agent_providers'`)
		_ = prePG.Close()
	}

	rt, err := InitHARuntime(ctx, cfg, fake.NewSimpleClientset())
	mustNoErr(t, err, "InitHARuntime (1st)")

	var migCount int
	if err := rt.Postgres.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations`).Scan(&migCount); err != nil || migCount < 1 {
		t.Fatalf("schema_migrations count=(%d, %v), want >=1", migCount, err)
	}
	var rawAPIKeyEnc string
	mustNoErr(t, rt.Postgres.DB().QueryRowContext(ctx, `SELECT api_key_enc FROM agent_providers WHERE id = $1`, provID).Scan(&rawAPIKeyEnc), "query imported provider")
	if !strings.HasPrefix(rawAPIKeyEnc, store.EncPrefixV2) {
		t.Fatalf("expected enc:v2: ciphertext in PostgreSQL, got %q", rawAPIKeyEnc)
	}
	if provRec, err := rt.Agent.GetProvider(ctx, provID); err != nil || provRec.APIKey != "sk-it-live-secret" {
		t.Fatalf("GetProvider decrypt failed: rec=%+v err=%v", provRec, err)
	}
	mustNoErr(t, CloseHARuntime(), "CloseHARuntime (1st)")
	_, err = InitHARuntime(ctx, cfg, fake.NewSimpleClientset())
	mustNoErr(t, err, "InitHARuntime (2nd idempotent)")

	adminLogin, err := Login.AuthWithContext(ctx, "admin", adminPass, "127.0.0.1", "it-agent")
	if err != nil || adminLogin.Token == "" || !adminLogin.User.IsSuperAdmin {
		t.Fatalf("bootstrap admin login failed: res=%+v err=%v", adminLogin, err)
	}
	if pAdmin, err := AuthenticateToken(ctx, adminLogin.Token); err != nil || !pAdmin.IsSuperAdmin {
		t.Fatalf("admin AuthenticateToken failed: p=%+v err=%v", pAdmin, err)
	}

	roleDTO, err := CreateIAMRole(ctx, roleCode, "IT Pod Reader", store.ScopeNamespace, "integration test", []string{"pod.read"})
	mustNoErr(t, err, "CreateIAMRole")
	userDTO, err := CreateIAMUser(ctx, CreateUserInput{
		Username: testUser, DisplayName: "IT Ops", Password: "OpsPassword1!", MustChangePassword: new(bool),
	})
	mustNoErr(t, err, "CreateIAMUser")
	_, err = PutIAMUserBindings(ctx, userDTO.ID, []UserBindingInput{{
		RoleID: roleDTO.ID, ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespace: "payments",
	}})
	mustNoErr(t, err, "PutIAMUserBindings")

	userLogin, err := Login.AuthWithContext(ctx, testUser, "OpsPassword1!", "127.0.0.2", "it-agent")
	mustNoErr(t, err, "test user login")
	pUser, err := AuthenticateToken(ctx, userLogin.Token)
	mustNoErr(t, err, "test user AuthenticateToken")
	if !PrincipalHasNamespacePerm(pUser, "TST-1", "payments", "pod.read") ||
		PrincipalHasNamespacePerm(pUser, "TST-1", "kube-system", "pod.read") ||
		pUser.HasPlatformPerm("iam.write") {
		t.Fatalf("RBAC permission check mismatch: %+v", pUser)
	}

	tk, expSec, err := IssueAuthTicket(ctx, pUser, "/ws/log")
	if err != nil || expSec != 30 {
		t.Fatalf("IssueAuthTicket failed: exp=%d err=%v", expSec, err)
	}
	if pTk, err := ConsumeAuthTicket(ctx, tk, "/ws/log"); err != nil || pTk.User.ID != userDTO.ID {
		t.Fatalf("ConsumeAuthTicket failed: p=%+v err=%v", pTk, err)
	}
	if _, err := ConsumeAuthTicket(ctx, tk, "/ws/log"); err == nil {
		t.Fatal("expected single-use Redis GETDEL ticket replay to fail")
	}

	mustNoErr(t, RevokeSessionByID(ctx, pUser.SessionID, userDTO.ID, userLogin.Token), "RevokeSessionByID")
	if _, err := AuthenticateToken(ctx, userLogin.Token); err == nil {
		t.Fatal("revoked opaque session token must be rejected")
	}
	mustNoErr(t, CloseHARuntime(), "CloseHARuntime (2nd)")
}

func TestIntegrationHALeaderStandaloneAndCleanup(t *testing.T) {
	dsn, addrs := requireLiveHAEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cfg := buildIntegrationHAConfig(t, dsn, addrs, "ItLeaderPass1!")
	tag := fmt.Sprintf("ldr-%d", time.Now().UnixNano())
	expSessID, testUser := "sess-exp-"+tag, "it-ldr-"+tag
	setupIntegrationHAReset(t, cfg, testUser, "", "", expSessID)

	savedAlert, savedAgent, savedOOM := AlertPipe, Agent, LogOOMAutoDump
	savedSched, savedInvest := AgentSched, AgentInvest
	AlertPipe, Agent, LogOOMAutoDump, AgentSched, AgentInvest = nil, nil, nil, nil, nil
	t.Cleanup(func() {
		AlertPipe, Agent, LogOOMAutoDump = savedAlert, savedAgent, savedOOM
		AgentSched, AgentInvest = savedSched, savedInvest
	})

	rt, err := InitHARuntime(ctx, cfg, fake.NewSimpleClientset())
	mustNoErr(t, err, "InitHARuntime")
	allowed, _, _, err := rt.Redis.AllowSlidingWindow(ctx, store.RedisKeyAuthRateLimit("it:"+tag), 3, time.Minute, "m1")
	if err != nil || !allowed {
		t.Fatalf("AllowSlidingWindow failed: allowed=%v err=%v", allowed, err)
	}
	_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthRateLimit("it:"+tag)).Err()

	u, err := CreateIAMUser(ctx, CreateUserInput{Username: testUser, DisplayName: "Leader Smoke", Password: "OpsPassword1!"})
	mustNoErr(t, err, "CreateIAMUser")
	expiredAt := time.Now().UTC().Add(-2 * time.Hour)
	mustNoErr(t, rt.IAM.CreateSession(ctx, &store.SessionRecord{
		ID: expSessID, UserID: u.ID, TokenHash: store.HashToken("tok-" + tag),
		ExpiresAt: expiredAt, LastSeenAt: expiredAt, CreatedAt: expiredAt,
	}), "CreateSession expired")

	leaderCtx, leaderCancel := context.WithCancel(ctx)
	mgr := NewHALeaderManager(cfg, fake.NewSimpleClientset(), HALeaderHooks{})
	go mgr.Run(leaderCtx)

	deadline, remaining := time.Now().Add(8*time.Second), -1
	for time.Now().Before(deadline) {
		if mgr.IsLeader() {
			if err := rt.Postgres.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM sessions WHERE id = $1`, expSessID).Scan(&remaining); err == nil && remaining == 0 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	leaderCancel()
	mgr.Wait()

	if remaining != 0 {
		t.Fatalf("expected HALeaderManager cleanup to delete expired session %s, remaining=%d", expSessID, remaining)
	}
	mustNoErr(t, CloseHARuntime(), "CloseHARuntime")
}

func TestIntegrationHATurnBrokerAlertStreamAndFencingE2E(t *testing.T) {
	dsn, addrs := requireLiveHAEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cfg := buildIntegrationHAConfig(t, dsn, addrs, "ItHardeningPass1!")
	tag := fmt.Sprintf("ha2-%d", time.Now().UnixNano())
	setupIntegrationHAReset(t, cfg, "it-ha2-"+tag, "", "", "")

	rt, err := InitHARuntime(ctx, cfg, fake.NewSimpleClientset())
	mustNoErr(t, err, "InitHARuntime")
	defer func() { _ = CloseHARuntime() }()

	// 1. Live PostgreSQL: CreateScheduleRunIfIdle, UpdateReportTx, TryReserveRemediationQuota
	schedID := "sched-" + tag
	repID := "ar-" + tag
	ownerKey := "Deployment/it-" + tag
	t.Cleanup(func() {
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		if pg, merr := store.OpenPostgres(cCtx, cfg.Postgres); merr == nil {
			defer pg.Close()
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM agent_schedule_runs WHERE schedule_id = $1`, schedID)
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM agent_schedules WHERE id = $1`, schedID)
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM agent_alert_reports WHERE id = $1`, repID)
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM agent_remediation_exec_log WHERE owner_key = $1`, ownerKey)
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM ha_fencing_epochs WHERE scope = 'leader'`)
			_, _ = pg.DB().ExecContext(cCtx, `DELETE FROM alert_states WHERE fingerprint = $1`, "am:fp-"+tag)
		}
	})

	mustNoErr(t, rt.Agent.UpsertSchedule(ctx, &store.AgentScheduleRecord{
		ID: schedID, Name: "it-ha-sched", Cron: "0 * * * *", Prompt: "check",
	}), "UpsertSchedule")
	mustNoErr(t, rt.Agent.CreateScheduleRunIfIdle(ctx, &store.AgentScheduleRunRecord{
		ID: "sr1-" + tag, ScheduleID: schedID, ScheduleName: "it-ha-sched", Trigger: "cron", Status: "running", OwnerPod: "pod-a",
	}), "1st CreateScheduleRunIfIdle")
	if err := rt.Agent.CreateScheduleRunIfIdle(ctx, &store.AgentScheduleRunRecord{
		ID: "sr2-" + tag, ScheduleID: schedID, ScheduleName: "it-ha-sched", Trigger: "manual", Status: "running", OwnerPod: "pod-b",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected store.ErrConflict on concurrent schedule run, got %v", err)
	}

	mustNoErr(t, rt.Agent.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: repID, Fingerprint: "fp-" + tag, StartsAt: "2026-11-24T01:00:00Z",
		AlertName: "ItHAAlert", Severity: "critical", Cluster: "TST-1", Namespace: "prod", Status: "running",
	}), "UpsertReport")
	txRep, err := rt.Agent.UpdateReportTx(ctx, repID, func(rec *store.AgentAlertReportRecord) error {
		rec.Status = "done"
		rec.ReportMD = "verified"
		return nil
	})
	mustNoErr(t, err, "UpdateReportTx")
	if txRep.Status != "done" {
		t.Fatalf("UpdateReportTx status = %q, want done", txRep.Status)
	}
	execID, reason, err := rt.Agent.TryReserveRemediationQuota(ctx, ownerKey, "TST-1", "prod", 10, time.Minute, time.Now().UTC())
	if err != nil || execID <= 0 || reason != "" {
		t.Fatalf("TryReserveRemediationQuota failed: id=%d reason=%q err=%v", execID, reason, err)
	}
	_ = rt.Agent.DeleteRemediationExecByID(ctx, execID)

	// 2. Live 3-Master Redis Cluster: Turn Broker Turn 1 + Turn 2 zero-CROSSSLOT & cross-replica Get/Stop
	sid := "it-turn-" + tag
	t.Cleanup(func() {
		keys, _ := rt.Redis.ScanKeys(context.Background(), "kubea:agent:turn:*"+tag+"*", 50)
		for _, k := range keys {
			_ = rt.Redis.Client().Del(context.Background(), k).Err()
		}
	})
	turn2Gate := make(chan struct{})
	turn2Stopped := make(chan struct{}, 1)
	rt.PodName = "pod-a"
	brokerA := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			d, _ := json.Marshal(map[string]any{"text": "turn1-live"})
			emit("message_delta", d)
			emit("done", json.RawMessage(`{"num_turns":1}`))
			return nil
		},
		stopUpstream: func(string) error { return nil },
	}
	defer brokerA.Close()
	t1, err := brokerA.Start(&AgentChatRequest{SessionID: sid, Message: "one"}, "T1")
	mustNoErr(t, err, "brokerA Start Turn 1")
	waitCondition(t, 5*time.Second, "Turn 1 done", t1.Done)

	rt.PodName = "pod-b"
	brokerB := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		chat: func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
			d, _ := json.Marshal(map[string]any{"text": "turn2-live"})
			emit("message_delta", d)
			<-turn2Gate
			emit("done", json.RawMessage(`{"num_turns":1}`))
			return nil
		},
		stopUpstream: func(string) error {
			select {
			case turn2Stopped <- struct{}{}:
			default:
			}
			return nil
		},
	}
	defer brokerB.Close()
	t2, err := brokerB.Start(&AgentChatRequest{SessionID: sid, Message: "two"}, "T2")
	mustNoErr(t, err, "brokerB Start Turn 2")

	// Concurrent Start while active must fail via 2-key Lua on Redis Cluster
	if _, err := brokerA.Start(&AgentChatRequest{SessionID: sid, Message: "dup"}, "Dup"); err == nil {
		t.Fatal("expected concurrent Start to fail against active Redis Turn 2")
	}

	// Pod A Get bypasses stale finished Turn 1 and replays Turn 2 cleanly
	rt.PodName = "pod-a"
	remoteT2 := brokerA.Get(sid)
	if remoteT2 == nil || remoteT2.TurnID() != t2.TurnID() || remoteT2.Done() {
		t.Fatalf("expected Pod A Get to return live Turn 2 (%s), got %+v", t2.TurnID(), remoteT2)
	}
	backlog, _, unsub := remoteT2.Subscribe()
	unsub()
	var sawT1, sawT2 bool
	for _, ev := range backlog {
		if strings.Contains(string(ev.Data), "turn1-live") {
			sawT1 = true
		}
		if strings.Contains(string(ev.Data), "turn2-live") {
			sawT2 = true
		}
	}
	if sawT1 || !sawT2 {
		t.Fatalf("Turn 2 backlog mismatch: sawT1=%v sawT2=%v backlog=%+v", sawT1, sawT2, backlog)
	}
	if err := brokerA.StopTurn(sid, t2.TurnID()); err != nil {
		t.Fatalf("cross-replica StopTurn failed: %v", err)
	}
	select {
	case <-turn2Stopped:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Stop relay on Pod B")
	}
	close(turn2Gate)
	waitCondition(t, 5*time.Second, "Turn 2 done", t2.Done)

	// 3. Live Redis Streams {ingest} + HALeaderManager Fencing Epoch + Shutdown drain
	var webhookHits atomic.Int32
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	savedPipe, savedLeader, savedNS := AlertPipe, GetHALeader(), NotifyStore
	NotifyStore = nil
	t.Cleanup(func() {
		if AlertPipe != nil && AlertPipe != savedPipe {
			AlertPipe.Stop()
		}
		AlertPipe = savedPipe
		SetHALeader(savedLeader)
		NotifyStore = savedNS
	})
	mustNoErr(t, InitAlertPipeline(&config.AppConfig{AlertPipeline: config.AlertPipelineConfig{RepeatInterval: "10m"}}), "InitAlertPipeline")

	mgr := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: false, PodName: "pod-ldr-" + tag}}, nil, HALeaderHooks{
		CustomWorkersStart: func(leaderCtx context.Context) func() {
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				StartAlertQueueConsumer(leaderCtx, map[string][]string{"wechat": {hookSrv.URL}}, &config.AppConfig{})
			}()
			return wg.Wait
		},
	})
	rt.HAEnabled = true
	// A new database starts at epoch 1. Epoch 0 denotes a follower, so acquire
	// both leases to exercise a real stale leader even on the first test run.
	staleEpoch, err := rt.Alerts.AcquireFencingEpoch(ctx, "leader", "pod-old-"+tag)
	if err != nil || staleEpoch <= 0 {
		t.Fatalf("acquiring previous leader epoch: %d %v", staleEpoch, err)
	}
	ep, err := rt.Alerts.AcquireFencingEpoch(ctx, "leader", "pod-ldr-"+tag)
	if err != nil || ep <= staleEpoch {
		t.Fatalf("AcquireFencingEpoch failed: %d %v", ep, err)
	}
	if err := rt.Alerts.ReplaceAlertStatesSnapshotFenced(ctx, staleEpoch, nil, nil); !errors.Is(err, store.ErrFencingStale) {
		t.Fatalf("expected ErrFencingStale for epoch %d, got %v", staleEpoch, err)
	}
	SetHALeader(mgr)
	mgr.isLeader.Store(true)
	mgr.currentEpoch.Store(staleEpoch)
	if err := AlertPipe.FlushStatesErr(); !errors.Is(err, store.ErrFencingStale) {
		t.Fatalf("expected AlertPipe.FlushStatesErr to fail with ErrFencingStale, got %v", err)
	}
	mgr.currentEpoch.Store(ep)
	mustNoErr(t, AlertPipe.FlushStatesErr(), "AlertPipe.FlushStatesErr with active epoch")

	rt.HAEnabled = false
	go mgr.Run(ctx)
	waitCondition(t, 5*time.Second, "alert stream consumer active", isAlertQueueConsumerActive)

	payload, _ := json.Marshal(map[string]any{
		"status": "firing",
		"alerts": []template.Alert{{
			Status: "firing", Fingerprint: "fp-" + tag,
			Labels: template.KV{"alertname": "LiveStreamAlert", "severity": "critical"},
		}},
	})
	mustNoErr(t, EnqueueWebhookAlert(ctx, payload), "EnqueueWebhookAlert")
	waitCondition(t, 8*time.Second, "webhook delivered via Redis Stream", func() bool { return webhookHits.Load() >= 1 })

	mgr.Shutdown(ctx)
	if isAlertQueueConsumerActive() {
		t.Fatal("expected alert stream consumer drained on Shutdown")
	}
	_ = rt.Redis.Client().Del(context.Background(), store.RedisKeyAlertIngestStream, store.RedisKeyAlertIngestDLQ).Err()
}
