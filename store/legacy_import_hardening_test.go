package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestLegacyImport_RequireDataDirValidation(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-reqdir-key")
	if err != nil {
		t.Fatal(err)
	}

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir:        missingDir,
		WorkDir:        t.TempDir(),
		RequireDataDir: true,
	}); err == nil || !strings.Contains(err.Error(), "require_data_dir=true") {
		t.Fatalf("expected require_data_dir missing error, got %v", err)
	}

	regularFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir:        regularFile,
		WorkDir:        t.TempDir(),
		RequireDataDir: true,
	}); err == nil || !strings.Contains(err.Error(), "require_data_dir=true") {
		t.Fatalf("expected require_data_dir non-dir error, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unexpected DB calls on RequireDataDir failure: %v", err)
	}
}

func TestLegacyImport_StepTransactionRollsBackWithoutMarkingDone(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "notifiers.json"), []byte(`{"entries":[{"id":"n-1","type":"wechat","url":"https://example.com/hook"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-rollback-key")
	if err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
		WithArgs("hosts").
		WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("completed"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
		WithArgs("notifiers").
		WillReturnRows(sqlmock.NewRows([]string{"status"}))
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO notifiers").
		WillReturnError(errors.New("injected write error"))
	mock.ExpectRollback()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if _, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir: dataDir,
		WorkDir: tmpDir,
	}); err == nil || !strings.Contains(err.Error(), "notifiers") {
		t.Fatalf("expected failure on notifiers step, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations (expected rollback without markImportDoneTx): %v", err)
	}
}

func TestLegacyImport_AuditJSONLBatchingHostIDAndReportSameTx(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// agent_alert_reports.json: 1 running report (converges to failed) + 1 auto execution log
	reportsPayload := map[string]any{
		"reports": []map[string]any{{
			"id":          "rep-1",
			"fingerprint": "fp-1",
			"starts_at":   "2026-11-23T00:00:00Z",
			"alertname":   "PodCrashLooping",
			"severity":    "critical",
			"labels":      map[string]string{"cluster": "TST-1", "namespace": "prod"},
			"status":      "running",
			"created_at":  "2026-11-23T00:00:01Z",
		}},
		"auto_execution_log": []map[string]any{{
			"owner_key":   "Deployment/prod/web",
			"cluster":     "TST-1",
			"namespace":   "prod",
			"executed_at": "2026-11-23T00:02:00Z",
		}},
	}
	repRaw, _ := json.Marshal(reportsPayload)
	if err := os.WriteFile(filepath.Join(dataDir, "agent_alert_reports.json"), repRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// platform_audit.jsonl: preserves user_id, actor, cluster
	if err := os.WriteFile(filepath.Join(dataDir, "platform_audit.jsonl"),
		[]byte(`{"ts":"2026-11-23T01:00:00Z","user_id":"u-1","actor":"alice","client_ip":"10.0.0.5","method":"POST","path":"/api/pods","action":"delete","cluster":"PROD-1","kind":"Pod","namespace":"ns1","name":"p1","status":200,"duration_ms":12}`+"\n"),
		0o644); err != nil {
		t.Fatal(err)
	}

	// host_audit.jsonl: 205 rows (tests batchSize=200 -> 2 ON CONFLICT DO NOTHING batches + deterministic ID on empty id)
	var hostLines strings.Builder
	firstHostLine := `{"ts":"2026-11-23T01:01:00Z","user_id":"u-2","actor":"bob","session_id":"hs-1","client_ip":"10.0.0.6","host_id":"h-1","host_name":"node1","host_ip":"10.1.1.1","ssh_user":"root","action":"exec","command":"uptime","risk_level":"low","exit_code":0,"duration_ms":5}`
	expectedDeterministicID := "legacy-ha-" + sha256Hex([]byte(firstHostLine))[:20]
	hostLines.WriteString(firstHostLine + "\n")
	for i := 1; i < 205; i++ {
		hostLines.WriteString(fmt.Sprintf(`{"id":"ha-explicit-%d","ts":"2026-11-23T01:01:00Z","user_id":"u-2","actor":"bob","session_id":"hs-%d","host_id":"h-1","action":"exec","command":"ls","exit_code":0,"duration_ms":1}`+"\n", i, i))
	}
	if err := os.WriteFile(filepath.Join(dataDir, "host_audit.jsonl"), []byte(hostLines.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// agent_audit.jsonl: preserves user_id, actor
	if err := os.WriteFile(filepath.Join(dataDir, "agent_audit.jsonl"),
		[]byte(`{"ts":"2026-11-23T01:02:00Z","user_id":"u-3","actor":"carol","session_id":"as-1","sdk_session_id":"sdk-1","tool_name":"k8s_get_pods","tool_input":{"ns":"prod"},"duration_ms":42,"decision":"allow","reason":"ok"}`+"\n"),
		0o644); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-batch-key")
	if err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))

	allKeys := []string{
		"hosts", "notifiers", "log_saved_views", "alert_silences", "alert_states",
		"monitor_slo", "monitor_sla_settings", "oom_dump_windows",
		"agent_providers", "agent_sidecar_settings", "agent_skills", "agent_sessions",
		"agent_alert_reports", "agent_schedules", "agent_schedule_runs", "apm_datasources",
		"audit_platform_logs", "audit_host_logs", "audit_agent_logs",
	}
	for _, k := range allKeys {
		switch k {
		case "agent_alert_reports":
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
			mock.ExpectBegin()
			mock.ExpectQuery("INSERT INTO agent_alert_reports").
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("rep-1"))
			mock.ExpectExec("INSERT INTO agent_remediation_exec_log").
				WithArgs("Deployment/prod/web", "TST-1", "prod", sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), 2, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		case "audit_platform_logs":
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
			mock.ExpectBegin()
			mock.ExpectExec("INSERT INTO audit_platform_logs .* ON CONFLICT \\(event_id\\) DO NOTHING").
				WithArgs(sqlmock.AnyArg(), "u-1", "alice", "", false, "", "", "", "", "10.0.0.5", "POST", "/api/pods", "delete", "PROD-1", "pod", "ns1", "p1", 200, int64(12), nil).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), 1, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		case "audit_host_logs":
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
			mock.ExpectBegin()
			// Batch 1: 200 rows; verify first row carries deterministic legacy-ha-... ID and user_id/actor
			batch1Args := make([]driver.Value, 200*21)
			for i := range batch1Args {
				batch1Args[i] = sqlmock.AnyArg()
			}
			batch1Args[0] = expectedDeterministicID
			batch1Args[2] = "u-2"
			batch1Args[3] = "bob"
			mock.ExpectExec("INSERT INTO audit_host_logs .* ON CONFLICT \\(id\\) DO NOTHING").
				WithArgs(batch1Args...).
				WillReturnResult(sqlmock.NewResult(1, 200))
			// Batch 2: remaining 5 rows
			batch2Args := make([]driver.Value, 5*21)
			for i := range batch2Args {
				batch2Args[i] = sqlmock.AnyArg()
			}
			batch2Args[0] = "ha-explicit-200"
			batch2Args[2] = "u-2"
			batch2Args[3] = "bob"
			mock.ExpectExec("INSERT INTO audit_host_logs .* ON CONFLICT \\(id\\) DO NOTHING").
				WithArgs(batch2Args...).
				WillReturnResult(sqlmock.NewResult(201, 5))
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), 205, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		case "audit_agent_logs":
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
			mock.ExpectBegin()
			mock.ExpectExec("INSERT INTO audit_agent_logs .* ON CONFLICT DO NOTHING").
				WithArgs(sqlmock.AnyArg(), "u-3", "carol", "", true, "as-1", "sdk-1", "", "", "", "", "", "", "", "k8s_get_pods", `{"ns":"prod"}`, int64(42), true, nil, "", "allow", "ok", nil, "").
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), 1, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		default:
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
		}
	}
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	res, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir:        dataDir,
		WorkDir:        workDir,
		RequireDataDir: true,
	})
	if err != nil {
		t.Fatalf("RunLegacyImport failed: %v", err)
	}
	if res.Imported["agent_alert_reports"] != 2 || res.Imported["audit_host_logs"] != 205 || res.Imported["audit_platform_logs"] != 1 || res.Imported["audit_agent_logs"] != 1 {
		t.Fatalf("unexpected import counts: %+v", res.Imported)
	}
	if m := res.StepMetrics["agent_alert_reports"]; m.SourceCount != 2 || m.ImportedCount != 2 || m.Status != "completed" {
		t.Fatalf("unexpected StepMetrics[agent_alert_reports]: %+v", m)
	}
	if m := res.StepMetrics["audit_host_logs"]; m.SourceCount != 205 || m.ImportedCount != 205 || m.Status != "completed" {
		t.Fatalf("unexpected StepMetrics[audit_host_logs]: %+v", m)
	}
	if m := res.StepMetrics["hosts"]; m.Status != "skipped" {
		t.Fatalf("expected hosts step skipped, got %+v", m)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestLegacyImport_RecordCutoverSentinel(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-sentinel-key")
	if err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))

	allKeys := []string{
		"hosts", "notifiers", "log_saved_views", "alert_silences", "alert_states",
		"monitor_slo", "monitor_sla_settings", "oom_dump_windows",
		"agent_providers", "agent_sidecar_settings", "agent_skills", "agent_sessions",
		"agent_alert_reports", "agent_schedules", "agent_schedule_runs", "apm_datasources",
		"audit_platform_logs", "audit_host_logs", "audit_agent_logs",
	}
	for _, k := range allKeys {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
			WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
	}
	mock.ExpectExec("INSERT INTO legacy_import_state").
		WithArgs(LegacyImportSentinelKey, "datadir:"+dataDir, 0, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if _, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir:               dataDir,
		WorkDir:               workDir,
		RequireDataDir:        true,
		RecordCutoverSentinel: true,
	}); err != nil {
		t.Fatalf("RunLegacyImport failed: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}


func TestLegacyImport_ScheduleRunsPreservesReportObjectKey(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runsPayload := map[string]any{
		"runs": []map[string]any{{
			"id":                "run-s3-1",
			"schedule_id":       "sched-1",
			"schedule_name":     "daily-inspect",
			"trigger":           "cron",
			"status":            "completed",
			"health_level":      "healthy",
			"report_file":       "run-s3-1.html",
			"report_object_key": "schedule_reports/run-s3-1.html",
			"has_html_report":   true,
			"started_at":        "2026-11-24T01:00:00Z",
			"finished_at":       "2026-11-24T01:01:00Z",
			"duration_ms":       60000,
		}},
	}
	raw, _ := json.Marshal(runsPayload)
	if err := os.WriteFile(filepath.Join(dataDir, "agent_schedule_runs.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-s3-key")
	if err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))

	allKeys := []string{
		"hosts", "notifiers", "log_saved_views", "alert_silences", "alert_states",
		"monitor_slo", "monitor_sla_settings", "oom_dump_windows",
		"agent_providers", "agent_sidecar_settings", "agent_skills", "agent_sessions",
		"agent_alert_reports", "agent_schedules", "agent_schedule_runs", "apm_datasources",
		"audit_platform_logs", "audit_host_logs", "audit_agent_logs",
	}
	for _, k := range allKeys {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
			WithArgs(k).WillReturnRows(sqlmock.NewRows([]string{"status"}))
		if k == "agent_schedule_runs" {
			mock.ExpectBegin()
			mock.ExpectExec("INSERT INTO agent_schedule_runs").
				WithArgs(
					"run-s3-1", "sched-1", "daily-inspect", "cron", "completed", "healthy",
					"", "run-s3-1.html", "schedule_reports/run-s3-1.html", "", true,
					sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
					sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
					sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), int64(60000),
				).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), 1, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		}
	}
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	res, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir: dataDir,
		WorkDir: workDir,
	})
	if err != nil {
		t.Fatalf("RunLegacyImport failed: %v", err)
	}
	if res.Imported["agent_schedule_runs"] != 1 {
		t.Fatalf("expected agent_schedule_runs=1, got %+v", res.Imported)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestLegacyImport_LockConnDropAbortsImmediatelyWithoutPoolFallback(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "notifiers.json"), []byte(`{"entries":[{"id":"n-1","type":"wechat","url":"https://example.com/hook"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("legacy-import-lockdrop-key")
	if err != nil {
		t.Fatal(err)
	}

	// 单连接持有锁；在查询 notifiers 状态时模拟连接断开 (ErrBadConn)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
		WithArgs("hosts").
		WillReturnRows(sqlmock.NewRows([]string{"status"}))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
		WithArgs("notifiers").
		WillReturnError(driver.ErrBadConn)

	_, err = RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir: dataDir,
		WorkDir: workDir,
	})
	if !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("expected driver.ErrBadConn abort on dropped lockConn, got %v", err)
	}
	// 关键断言：绝不能再走主连接池开启任何事务或写库
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations (must not fallback to pool): %v", err)
	}
}
