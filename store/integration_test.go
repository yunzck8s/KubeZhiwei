package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func TestIntegrationPostgresMigrationsAndRepos(t *testing.T) {
	dsn := firstNonEmptyEnv("KUBEA_TEST_PG_DSN", "KUBEA_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set; skipping real PostgreSQL 18 integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatalf("OpenPostgres failed: %v", err)
	}
	defer pg.Close()

	if err := pg.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}
	if _, err := RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatalf("RunMigrations (1st) failed: %v", err)
	}
	applied2, err := RunMigrations(ctx, pg.DB())
	if err != nil {
		t.Fatalf("RunMigrations (2nd idempotent) failed: %v", err)
	}
	if len(applied2) != 0 {
		t.Fatalf("expected 0 migrations on 2nd run, got %v", applied2)
	}

	t.Run("ExperienceReviewRevision", func(t *testing.T) {
		runExperienceReviewPGCheck(t, ctx, pg)
	})

	iamRepo := NewPostgresIAMRepo(pg)
	if err := iamRepo.EnsureBuiltinCatalog(ctx); err != nil {
		t.Fatalf("EnsureBuiltinCatalog failed: %v", err)
	}
	roles, err := iamRepo.ListRoles(ctx)
	if err != nil || len(roles) < 8 {
		t.Fatalf("ListRoles = (%d, %v)", len(roles), err)
	}

	// Verify agent schedule run pruning works cleanly on real PostgreSQL 18
	cipher, err := NewSecretCipher("integration-test-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("HostProbeTargetVersion", func(t *testing.T) {
		repo := NewPostgresHostRepo(pg, cipher)
		host := &HostAsset{Name: "test-probe", IP: "192.0.2.1"}
		if err := repo.UpsertHost(ctx, host); err != nil {
			t.Fatal(err)
		}
		defer repo.DeleteHost(ctx, host.ID)
		before := host.Version
		host.IP = "192.0.2.2"
		if err := repo.UpsertHost(ctx, host); err != nil || before != 1 || host.Version != before+1 {
			t.Fatalf("host version %d -> %d, err=%v", before, host.Version, err)
		}
		now := time.Now()
		if ok, err := repo.UpdateHostProbeStatus(ctx, host.ID, before, "online", &now, 1, "", "{}"); err != nil || ok {
			t.Fatalf("stale target write, accepted=%v err=%v", ok, err)
		}
		if ok, err := repo.UpdateHostProbeStatus(ctx, host.ID, host.Version, "online", &now, 1, "", "{}"); err != nil || !ok {
			t.Fatalf("current target write, accepted=%v err=%v", ok, err)
		}
	})
	agentRepo := NewPostgresAgentRepo(pg, cipher)
	schedID := fmt.Sprintf("sched-it-%d", time.Now().UnixNano())
	if err := agentRepo.UpsertSchedule(ctx, &AgentScheduleRecord{
		ID: schedID, Name: "it-sched", Cron: "0 9 * * *", Prompt: "check",
	}); err != nil {
		t.Fatalf("UpsertSchedule failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.DB().ExecContext(context.Background(), `DELETE FROM agent_schedule_runs WHERE schedule_id = $1`, schedID)
		_ = agentRepo.DeleteSchedule(context.Background(), schedID)
	})

	for i := 0; i < 3; i++ {
		st := "success"
		if i == 2 {
			st = "running"
		}
		if err := agentRepo.CreateScheduleRun(ctx, &AgentScheduleRunRecord{
			ID:         fmt.Sprintf("sr-it-%d-%d", time.Now().UnixNano(), i),
			ScheduleID: schedID, ScheduleName: "it-sched", Trigger: "manual", Status: st,
			ReportHTML: "<html>ok</html>", HasHTMLReport: true, OwnerPod: "kubea-0",
		}); err != nil {
			t.Fatalf("CreateScheduleRun failed: %v", err)
		}
	}
	if _, err := agentRepo.PruneScheduleRunsKeep(ctx, 200); err != nil {
		t.Fatalf("PruneScheduleRunsKeep failed: %v", err)
	}

	// Verify idempotent legacy import with enc:v1: -> enc:v2: re-encryption
	runLegacyIntegrationCheck(t, ctx, pg.DB(), pg, cipher)

	// Verify schema, unique indexes, atomic schedule reservation, report tx, quota & fencing epoch
	runReviewHardeningPGCheck(t, ctx, pg.DB(), pg, cipher)
}

func runExperienceReviewPGCheck(t *testing.T, ctx context.Context, pg *PostgresStore) {
	t.Helper()
	repo := NewPostgresAgentMemoryRepo(pg)
	draft := AgentTroubleshootingExperienceRecord{
		ID: fmt.Sprintf("exp-it-%d", time.Now().UnixNano()), Title: "Original draft", AuthorUserID: "alice",
	}
	if err := repo.CreateExperience(ctx, &draft); err != nil || draft.Revision != 1 {
		t.Fatalf("CreateExperience = (%+v, %v)", draft, err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pg.DB().ExecContext(cleanup, `DELETE FROM agent_troubleshooting_experiences WHERE id = $1`, draft.ID)
	})

	// Older binaries update the content without writing the revision column.
	if _, err := pg.DB().ExecContext(ctx, `UPDATE agent_troubleshooting_experiences SET title = $1 WHERE id = $2`, "Changed draft", draft.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateExperienceStatus(ctx, draft, ExperienceStatusPublished); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale publish must conflict, got %v", err)
	}
	updated, err := repo.GetExperience(ctx, draft.ID)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("updated draft = (%+v, %v)", updated, err)
	}
	updated.Resolution = "Reviewed resolution"
	updated, err = repo.UpdateExperience(ctx, *updated)
	if err != nil || updated.Revision != 3 || updated.Resolution != "Reviewed resolution" {
		t.Fatalf("saved draft = (%+v, %v)", updated, err)
	}
	if err := repo.IncrementExperienceHit(ctx, draft.ID); err != nil {
		t.Fatal(err)
	}
	published, err := repo.UpdateExperienceStatus(ctx, *updated, ExperienceStatusPublished)
	if err != nil || published.Revision != 4 || published.Status != ExperienceStatusPublished || published.HitCount != 1 {
		t.Fatalf("published draft = (%+v, %v)", published, err)
	}
	if err := repo.DeleteExperience(ctx, *updated); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete must conflict, got %v", err)
	}
	if _, err := repo.UpdateExperience(ctx, *updated); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit must conflict, got %v", err)
	}
	if err := repo.DeleteExperience(ctx, *published); err != nil {
		t.Fatal(err)
	}
}

func runReviewHardeningPGCheck(t *testing.T, ctx context.Context, db *sql.DB, pg *PostgresStore, cipher *SecretCipher) {
	t.Helper()

	var mig001 int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = '001_initial_schema.sql'`).Scan(&mig001); err != nil || mig001 != 1 {
		t.Fatalf("expected 001_initial_schema.sql in schema_migrations, got count=%d err=%v", mig001, err)
	}
	var tableCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name <> 'schema_migrations'`).Scan(&tableCount); err != nil || tableCount < 28 {
		t.Fatalf("expected >= 28 DDL tables after 001_initial_schema.sql, got %d err=%v", tableCount, err)
	}
	for _, q := range []struct {
		name string
		sql  string
	}{
		{"ha_fencing_epochs table", `SELECT COUNT(1) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'ha_fencing_epochs'`},
		{"agent_sessions.source_cluster", `SELECT COUNT(1) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'agent_sessions' AND column_name = 'source_cluster'`},
		{"host_assets.version", `SELECT COUNT(1) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'host_assets' AND column_name = 'version'`},
		{"users.uniq_users_username_lower", `SELECT COUNT(1) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'users' AND indexname = 'uniq_users_username_lower'`},
		{"agent_schedule_runs.uniq_srun_active_sched", `SELECT COUNT(1) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'agent_schedule_runs' AND indexname = 'uniq_srun_active_sched'`},
	} {
		var cnt int
		if err := db.QueryRowContext(ctx, q.sql).Scan(&cnt); err != nil || cnt == 0 {
			t.Fatalf("schema check %s failed: cnt=%d err=%v", q.name, cnt, err)
		}
	}

	tag := fmt.Sprintf("rh-%d", time.Now().UnixNano())
	agentRepo := NewPostgresAgentRepo(pg, cipher)
	schedID := "sched-" + tag
	if err := agentRepo.UpsertSchedule(ctx, &AgentScheduleRecord{
		ID: schedID, Name: "it-idle-check", Cron: "*/5 * * * *", Prompt: "check",
	}); err != nil {
		t.Fatalf("UpsertSchedule failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM agent_schedule_runs WHERE schedule_id = $1`, schedID)
		_ = agentRepo.DeleteSchedule(context.Background(), schedID)
	})

	run1 := &AgentScheduleRunRecord{
		ID: "sr1-" + tag, ScheduleID: schedID, ScheduleName: "it-idle-check",
		Trigger: "cron", Status: "running", OwnerPod: "pod-a",
	}
	if err := agentRepo.CreateScheduleRunIfIdle(ctx, run1); err != nil {
		t.Fatalf("1st CreateScheduleRunIfIdle failed: %v", err)
	}
	run2 := &AgentScheduleRunRecord{
		ID: "sr2-" + tag, ScheduleID: schedID, ScheduleName: "it-idle-check",
		Trigger: "manual", Status: "running", OwnerPod: "pod-b",
	}
	if err := agentRepo.CreateScheduleRunIfIdle(ctx, run2); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on concurrent CreateScheduleRunIfIdle, got %v", err)
	}
	now := time.Now().UTC()
	run1.Status = "success"
	run1.FinishedAt = &now
	if err := agentRepo.UpdateScheduleRun(ctx, run1); err != nil {
		t.Fatalf("UpdateScheduleRun failed: %v", err)
	}
	if err := agentRepo.CreateScheduleRunIfIdle(ctx, run2); err != nil {
		t.Fatalf("CreateScheduleRunIfIdle after run1 finished failed: %v", err)
	}

	// UpdateReportTx FOR UPDATE + TryReserveRemediationQuota + DeleteRemediationExecByID
	repID := "ar-" + tag
	rep := &AgentAlertReportRecord{
		ID: repID, Fingerprint: "fp-" + tag, StartsAt: "2026-11-24T00:00:00Z",
		AlertName: "ItAlert", Severity: "critical", Cluster: "TST-1", Namespace: "prod",
		Status: "running", OwnerPod: "pod-a",
	}
	if err := agentRepo.UpsertReport(ctx, rep); err != nil {
		t.Fatalf("UpsertReport failed: %v", err)
	}
	t.Cleanup(func() { _ = agentRepo.DeleteReport(context.Background(), repID) })

	updatedRep, err := agentRepo.UpdateReportTx(ctx, repID, func(rec *AgentAlertReportRecord) error {
		rec.Status = "done"
		rec.ReportMD = "root cause verified"
		rec.RemediationActions = json.RawMessage(`[{"id":"act-1","status":"executing"}]`)
		return nil
	})
	if err != nil || updatedRep == nil || updatedRep.Status != "done" || !strings.Contains(string(updatedRep.RemediationActions), `"executing"`) {
		t.Fatalf("UpdateReportTx mismatch: rep=%+v err=%v", updatedRep, err)
	}

	ownerKey := "Deployment/it-" + tag
	execID, reason, err := agentRepo.TryReserveRemediationQuota(ctx, ownerKey, "TST-1", "prod", 100, time.Minute, now)
	if err != nil || execID <= 0 || reason != "" {
		t.Fatalf("1st TryReserveRemediationQuota failed: id=%d reason=%q err=%v", execID, reason, err)
	}
	t.Cleanup(func() { _ = agentRepo.DeleteRemediationExecByID(context.Background(), execID) })
	execID2, reason2, err := agentRepo.TryReserveRemediationQuota(ctx, ownerKey, "TST-1", "prod", 100, time.Minute, now.Add(time.Second))
	if err != nil || execID2 != 0 || reason2 != "workload_cooldown" {
		t.Fatalf("expected workload_cooldown on 2nd TryReserveRemediationQuota, got id=%d reason=%q err=%v", execID2, reason2, err)
	}
	if err := agentRepo.DeleteRemediationExecByID(ctx, execID); err != nil {
		t.Fatalf("DeleteRemediationExecByID failed: %v", err)
	}

	// AcquireFencingEpoch + ReplaceAlertStatesSnapshotFenced ErrFencingStale
	alertRepo := NewPostgresAlertRepo(pg, cipher)
	ep1, err := alertRepo.AcquireFencingEpoch(ctx, "leader", "pod-it-1")
	if err != nil || ep1 <= 0 {
		t.Fatalf("1st AcquireFencingEpoch failed: ep=%d err=%v", ep1, err)
	}
	ep2, err := alertRepo.AcquireFencingEpoch(ctx, "leader", "pod-it-2")
	if err != nil || ep2 <= ep1 {
		t.Fatalf("2nd AcquireFencingEpoch expected > %d, got %d err=%v", ep1, ep2, err)
	}
	fp := "fp-fence-" + tag
	snap := []AlertStateRecord{{
		Fingerprint: fp, AlertJSON: `{"status":"firing"}`, FirstSeen: now, LastNotified: now, Notified: true,
	}}
	if err := alertRepo.ReplaceAlertStatesSnapshotFenced(ctx, ep1, snap, nil); !errors.Is(err, ErrFencingStale) {
		t.Fatalf("expected ErrFencingStale for stale epoch %d (< %d), got %v", ep1, ep2, err)
	}
	if err := alertRepo.ReplaceAlertStatesSnapshotFenced(ctx, ep2, snap, nil); err != nil {
		t.Fatalf("ReplaceAlertStatesSnapshotFenced with active epoch %d failed: %v", ep2, err)
	}
	t.Cleanup(func() {
		_ = alertRepo.DeleteAlertStateByKey(context.Background(), fp)
		_, _ = db.ExecContext(context.Background(), `DELETE FROM ha_fencing_epochs WHERE scope = 'leader'`)
	})
}

func runLegacyIntegrationCheck(t *testing.T, ctx context.Context, db *sql.DB, pg *PostgresStore, cipher *SecretCipher) {
	t.Helper()
	_, _ = db.ExecContext(ctx, `DELETE FROM legacy_import_state WHERE import_key IN ('hosts', 'notifiers')`)

	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	_ = os.MkdirAll(dataDir, 0o755)
	_ = os.MkdirAll(workDir, 0o755)

	v1Key := "it-legacy-host-key"
	v1Enc, err := EncryptLegacyV1ForTest(v1Key, "it-ssh-password")
	if err != nil {
		t.Fatal(err)
	}
	credID := fmt.Sprintf("hc-it-%d", time.Now().UnixNano())
	rawHosts, _ := json.Marshal(map[string]any{
		"credentials": []map[string]any{{
			"id": credID, "name": "it-cred", "username": "ops", "auth_type": "password", "password": v1Enc,
		}},
	})
	_ = os.WriteFile(filepath.Join(dataDir, "hosts.json"), rawHosts, 0o600)
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM host_credentials WHERE id = $1`, credID)
	})

	kube := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "kubea-runtime-state", Namespace: "default"},
		Data:       map[string]string{"host_master_key": v1Key},
	})
	res1, err := RunLegacyImport(ctx, pg, cipher, LegacyImportOptions{
		DataDir: dataDir, WorkDir: workDir, KubeClient: kube, Namespace: "default",
	})
	if err != nil {
		t.Fatalf("RunLegacyImport (1st) failed: %v", err)
	}
	if res1.Imported["hosts"] < 1 {
		t.Fatalf("expected hosts imported >= 1, got %+v", res1.Imported)
	}

	var storedEnc string
	if err := db.QueryRowContext(ctx, `SELECT password_enc FROM host_credentials WHERE id = $1`, credID).Scan(&storedEnc); err != nil {
		t.Fatalf("query stored password_enc failed: %v", err)
	}
	if !strings.HasPrefix(storedEnc, EncPrefixV2) {
		t.Fatalf("expected enc:v2: stored in PostgreSQL, got %q", storedEnc)
	}

	res2, err := RunLegacyImport(ctx, pg, cipher, LegacyImportOptions{
		DataDir: dataDir, WorkDir: workDir, KubeClient: kube, Namespace: "default",
	})
	if err != nil {
		t.Fatalf("RunLegacyImport (2nd) failed: %v", err)
	}
	if _, reimported := res2.Imported["hosts"]; reimported {
		t.Fatalf("expected hosts to be skipped on 2nd import, got %+v", res2)
	}
}

func TestIntegrationValkeyZeroCrossSlot(t *testing.T) {
	rawAddrs := firstNonEmptyEnv("KUBEA_TEST_VALKEY_ADDRS", "KUBEA_TEST_REDIS_ADDRS")
	if rawAddrs == "" {
		t.Skip("KUBEA_TEST_VALKEY_ADDRS not set; skipping real Valkey/Redis integration test")
	}
	addrs := strings.Split(rawAddrs, ",")
	for i := range addrs {
		addrs[i] = strings.TrimSpace(addrs[i])
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rs, err := NewRedisStore(ctx, config.RedisConfig{
		Addrs:    addrs,
		Password: firstNonEmptyEnv("KUBEA_TEST_VALKEY_PASSWORD", "KUBEA_TEST_REDIS_PASSWORD"),
	})
	if err != nil {
		t.Fatalf("NewRedisStore failed: %v", err)
	}
	defer rs.Close()

	if err := rs.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	// Same {sid} hash tag multi-key pipeline & Lua Turn 1 / Turn 2 lock must execute on same Redis Cluster slot with zero CROSSSLOT
	sid := fmt.Sprintf("it-%d", time.Now().UnixNano())
	activeKey := RedisKeyAgentTurnActive(sid)
	metaKey := RedisKeyAgentTurnMeta(sid)
	evKey := RedisKeyAgentTurnEvents(sid)
	evT1Key := RedisKeyAgentTurnEventsForTurn(sid, "t1")
	evT2Key := RedisKeyAgentTurnEventsForTurn(sid, "t2")
	turnClaimLua := redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 1 then
	return 0
end
redis.call("SET", KEYS[1], ARGV[1], "PX", 30000)
redis.call("SET", KEYS[2], ARGV[2], "PX", 30000)
return 1
`)
	if res, err := turnClaimLua.Run(ctx, rs.Client(), []string{activeKey, metaKey}, "t1", `{"turn_id":"t1"}`).Int64(); err != nil || res != 1 {
		t.Fatalf("Turn 1 Lua claim failed (CROSSSLOT?): res=%d err=%v", res, err)
	}
	pipe := rs.Client().TxPipeline()
	pipe.Set(ctx, metaKey, `{"status":"running","turn_id":"t1"}`, time.Minute)
	pipe.RPush(ctx, evKey, `{"type":"delta"}`)
	pipe.RPush(ctx, evT1Key, `{"turn_id":"t1","seq":0}`)
	pipe.RPush(ctx, evT2Key, `{"turn_id":"t2","seq":0}`)
	pipe.Expire(ctx, evKey, time.Minute)
	pipe.Expire(ctx, evT1Key, time.Minute)
	pipe.Expire(ctx, evT2Key, time.Minute)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("TxPipeline across turn meta/active/events failed (CROSSSLOT?): %v", err)
	}
	_, _ = rs.Client().Del(ctx, activeKey, metaKey, evKey, evT1Key, evT2Key).Result()

	// Redis Streams {ingest} XGroupCreateMkStream / XAdd / XReadGroup / XPendingExt / XAutoClaim / XAck / XDel + DLQ zero-CROSSSLOT
	if err := rs.Client().XGroupCreateMkStream(ctx, RedisKeyAlertIngestStream, RedisAlertIngestGroup, "0").Err(); err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		t.Fatalf("XGroupCreateMkStream failed: %v", err)
	}
	streamMsgID, err := rs.Client().XAdd(ctx, &redis.XAddArgs{
		Stream: RedisKeyAlertIngestStream,
		MaxLen: 1000,
		Approx: true,
		Values: map[string]any{"payload": `{"status":"firing"}`, "enqueued_at": time.Now().UTC().Format(time.RFC3339)},
	}).Result()
	if err != nil {
		t.Fatalf("XAdd alert stream failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = rs.Client().XAck(context.Background(), RedisKeyAlertIngestStream, RedisAlertIngestGroup, streamMsgID).Result()
		_, _ = rs.Client().XDel(context.Background(), RedisKeyAlertIngestStream, streamMsgID).Result()
		_, _ = rs.Client().Del(context.Background(), RedisKeyAlertIngestDLQ).Result()
	})
	readStreams, err := rs.Client().XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    RedisAlertIngestGroup,
		Consumer: "it-pod-1",
		Streams:  []string{RedisKeyAlertIngestStream, ">"},
		Count:    10,
		Block:    time.Second,
	}).Result()
	if err != nil || len(readStreams) == 0 {
		t.Fatalf("XReadGroup failed: streams=%d err=%v", len(readStreams), err)
	}
	pend, err := rs.Client().XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: RedisKeyAlertIngestStream,
		Group:  RedisAlertIngestGroup,
		Start:  streamMsgID,
		End:    streamMsgID,
		Count:  1,
	}).Result()
	if err != nil || len(pend) != 1 {
		t.Fatalf("XPendingExt failed: pend=%+v err=%v", pend, err)
	}
	time.Sleep(15 * time.Millisecond)
	claimed, _, err := rs.Client().XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   RedisKeyAlertIngestStream,
		Group:    RedisAlertIngestGroup,
		Consumer: "it-pod-2",
		MinIdle:  5 * time.Millisecond,
		Start:    "0-0",
		Count:    10,
	}).Result()
	if err != nil || len(claimed) == 0 {
		t.Fatalf("XAutoClaim failed: claimed=%d err=%v", len(claimed), err)
	}
	if err := rs.Client().RPush(ctx, RedisKeyAlertIngestDLQ, `{"stream_id":"`+streamMsgID+`"}`).Err(); err != nil {
		t.Fatalf("RPush alert DLQ failed: %v", err)
	}
	if err := rs.Client().LTrim(ctx, RedisKeyAlertIngestDLQ, -100, -1).Err(); err != nil {
		t.Fatalf("LTrim alert DLQ failed: %v", err)
	}
	if err := rs.Client().XAck(ctx, RedisKeyAlertIngestStream, RedisAlertIngestGroup, streamMsgID).Err(); err != nil {
		t.Fatalf("XAck alert stream failed: %v", err)
	}
	if err := rs.Client().XDel(ctx, RedisKeyAlertIngestStream, streamMsgID).Err(); err != nil {
		t.Fatalf("XDel alert stream failed: %v", err)
	}

	// Cross-shard ScanKeys + MGetClusterSafe across 12 distinct {sid} hash tags spanning all 3 masters
	scanPrefix := fmt.Sprintf("kubea:agent:turn:scanit-%d-", time.Now().UnixNano())
	scanKeys := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		k := fmt.Sprintf("%s{%d}:meta", scanPrefix, i)
		scanKeys = append(scanKeys, k)
		if err := rs.Client().Set(ctx, k, fmt.Sprintf("v-%d", i), time.Minute).Err(); err != nil {
			t.Fatalf("Set multi-shard test key failed: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, k := range scanKeys {
			_ = rs.Client().Del(context.Background(), k).Err()
		}
	})
	foundKeys, err := rs.ScanKeys(ctx, scanPrefix+"*:meta", 50)
	if err != nil {
		t.Fatalf("ScanKeys across cluster failed: %v", err)
	}
	if len(foundKeys) != len(scanKeys) {
		t.Fatalf("ScanKeys across 3 masters found %d keys, want %d", len(foundKeys), len(scanKeys))
	}
	valsMap, err := rs.MGetClusterSafe(ctx, foundKeys)
	if err != nil {
		t.Fatalf("MGetClusterSafe failed (CROSSSLOT?): %v", err)
	}
	if len(valsMap) != len(scanKeys) {
		t.Fatalf("MGetClusterSafe returned %d entries, want %d", len(valsMap), len(scanKeys))
	}

	// Lock + Lua Release
	lockKey := RedisKeyAgentRemediateLock("TST-1", "prod", "Deployment", sid)
	ok, err := rs.AcquireLock(ctx, lockKey, "pod-a", 15*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	if rel, err := rs.ReleaseLock(ctx, lockKey, "pod-a"); err != nil || !rel {
		t.Fatalf("ReleaseLock failed: rel=%v err=%v", rel, err)
	}

	// GETDEL ticket consume
	tKey := RedisKeyAuthTicket(sid)
	if err := rs.IssueTicket(ctx, tKey, "user-1", 30*time.Second); err != nil {
		t.Fatalf("IssueTicket failed: %v", err)
	}
	v, err := rs.ConsumeTicket(ctx, tKey)
	if err != nil || v != "user-1" {
		t.Fatalf("ConsumeTicket = (%q, %v)", v, err)
	}
	if _, err := rs.ConsumeTicket(ctx, tKey); !errors.Is(err, ErrRedisTicketNotFound) && !errors.Is(err, redis.Nil) {
		t.Fatalf("expected ErrRedisTicketNotFound after GETDEL, got %v", err)
	}

	// PubSub across cluster
	chName := RedisChannelAgentTurn(sid)
	ps := rs.Subscribe(ctx, chName)
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		t.Fatalf("PubSub subscribe failed: %v", err)
	}
	if err := rs.Publish(ctx, chName, "ping"); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	select {
	case msg := <-ps.Channel():
		if msg.Payload != "ping" {
			t.Fatalf("unexpected PubSub msg: %q", msg.Payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PubSub receive timeout")
	}
}
