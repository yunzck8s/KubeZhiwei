package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestAuditRepo_LowercaseNormalizationAndIndexFriendlyWhere(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAuditRepo(pg)
	ctx := context.Background()
	ts := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	// 1. AppendPlatformLog preserves actor casing, normalizes kind to lowercase, and writes 031 attribution columns
	mock.ExpectExec("INSERT INTO audit_platform_logs .* ON CONFLICT \\(event_id\\) DO NOTHING").
		WithArgs(ts, "u-1", "Alice", "human_via_ai", true, "s-1", "t-1", "tu-1", "k8s_delete_pod", "10.0.0.1", "POST", "/api/k8s/pod", "delete", "TST-1", "deployment", "prod", "web", 200, int64(15), nil).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.AppendPlatformLog(ctx, AuditPlatformLog{
		Ts: ts, UserID: " u-1 ", Actor: " Alice ", ActorType: "human_via_ai", ViaAgent: true,
		SessionID: "s-1", TurnID: "t-1", ToolUseID: "tu-1", ToolName: "k8s_delete_pod",
		ClientIP: " 10.0.0.1 ", Method: "post", Path: "/api/k8s/pod", Action: "delete", Cluster: " TST-1 ",
		Kind: " Deployment ", Namespace: " prod ", Name: " web ", Status: 200, DurationMs: 15,
	}); err != nil {
		t.Fatalf("AppendPlatformLog failed: %v", err)
	}

	// 2. AppendHostLog preserves actor casing (does NOT force lowercase) and writes 031 attribution columns
	mock.ExpectExec("INSERT INTO audit_host_logs .* ON CONFLICT \\(id\\) DO NOTHING").
		WithArgs("ha-1", ts, "u-2", "Bob", "human_via_ai", true, "sess-1", "turn-1", "tu-2", "10.0.0.2", "h-1", "node-1", "10.1.1.1", "ops-ro", "ai_exec", "df -h", "normal", "tier0", "auto_approve", 0, int64(5)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.AppendHostLog(ctx, AuditHostLog{
		ID: "ha-1", Ts: ts, UserID: " u-2 ", Actor: " Bob ", ActorType: "human_via_ai", ViaAgent: true,
		SessionID: "sess-1", TurnID: "turn-1", ToolUseID: "tu-2", ClientIP: "10.0.0.2",
		HostID: "h-1", HostName: "node-1", HostIP: "10.1.1.1", SSHUser: "ops-ro",
		Action: "ai_exec", Command: "df -h", RiskLevel: "normal", RiskTier: "tier0", ApprovalMode: "auto_approve", DurationMs: 5,
	}); err != nil {
		t.Fatalf("AppendHostLog failed: %v", err)
	}

	// 2b. Empty AI host actor stays empty (NEVER silently defaulted to "admin")
	mock.ExpectExec("INSERT INTO audit_host_logs .* ON CONFLICT \\(id\\) DO NOTHING").
		WithArgs("ha-2", ts, "", "", "system", true, "sess-2", "", "", "", "h-1", "node-1", "10.1.1.1", "root", "ai_exec", "uptime", "normal", "", "", 0, int64(3)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.AppendHostLog(ctx, AuditHostLog{
		ID: "ha-2", Ts: ts, Actor: "", ActorType: "system", ViaAgent: true, SessionID: "sess-2",
		HostID: "h-1", HostName: "node-1", HostIP: "10.1.1.1", SSHUser: "root", Action: "ai_exec", Command: "uptime", DurationMs: 3,
	}); err != nil {
		t.Fatalf("AppendHostLog empty actor failed: %v", err)
	}

	// 3. WHERE builders match actor case-insensitively with LOWER(actor) = LOWER($n) while keeping kind index-friendly
	platWhere, platArgs := buildPlatformAuditWhere(AuditPlatformFilter{
		UserID: "u-1", Actor: " Alice ", Method: "post", Kind: " Deployment ",
	})
	if platWhere != " WHERE user_id = $1 AND LOWER(actor) = LOWER($2) AND method = $3 AND kind = $4" {
		t.Fatalf("unexpected platWhere: %s", platWhere)
	}
	if len(platArgs) != 4 || platArgs[0] != "u-1" || platArgs[1] != "Alice" || platArgs[2] != "POST" || platArgs[3] != "deployment" {
		t.Fatalf("unexpected platArgs: %#v", platArgs)
	}

	hostWhere, hostArgs := buildHostAuditWhere(AuditHostFilter{
		UserID: "u-2", Actor: " Bob ",
	})
	if hostWhere != " WHERE user_id = $1 AND LOWER(actor) = LOWER($2)" {
		t.Fatalf("unexpected hostWhere: %s", hostWhere)
	}
	if len(hostArgs) != 2 || hostArgs[0] != "u-2" || hostArgs[1] != "Bob" {
		t.Fatalf("unexpected hostArgs: %#v", hostArgs)
	}

	agentWhere, agentArgs := buildAgentAuditWhere(AuditAgentFilter{
		Actor: " Carol ", TurnID: "turn-9",
	})
	if agentWhere != " WHERE turn_id = $1 AND LOWER(actor) = LOWER($2)" {
		t.Fatalf("unexpected agentWhere: %s", agentWhere)
	}
	if len(agentArgs) != 2 || agentArgs[0] != "turn-9" || agentArgs[1] != "Carol" {
		t.Fatalf("unexpected agentArgs: %#v", agentArgs)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAuditRepo_BatchInsertPruneAndHostSummary(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAuditRepo(pg)
	ctx := context.Background()
	ts := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	// Empty batches do not touch DB
	if n, err := repo.AppendPlatformLogsBatch(ctx, nil); err != nil || n != 0 {
		t.Fatalf("empty AppendPlatformLogsBatch = (%d, %v)", n, err)
	}
	if n, err := repo.AppendHostLogsBatch(ctx, nil); err != nil || n != 0 {
		t.Fatalf("empty AppendHostLogsBatch = (%d, %v)", n, err)
	}
	if n, err := repo.AppendAgentLogsBatch(ctx, nil); err != nil || n != 0 {
		t.Fatalf("empty AppendAgentLogsBatch = (%d, %v)", n, err)
	}

	// Non-empty batch inserts preserve actor casing, normalize kind, and include 031 columns + ON CONFLICT clauses
	mock.ExpectExec("INSERT INTO audit_platform_logs .* ON CONFLICT \\(event_id\\) DO NOTHING").
		WithArgs(ts, "u-1", "alice", "", false, "", "", "", "", "10.0.0.1", "POST", "/api/p1", "create", "TST-1", "service", "default", "svc1", 200, int64(3), "pa-evt-1").
		WillReturnResult(sqlmock.NewResult(1, 1))
	if n, err := repo.AppendPlatformLogsBatch(ctx, []AuditPlatformLog{{
		EventID: " pa-evt-1 ", Ts: ts, UserID: "u-1", Actor: "alice", ClientIP: "10.0.0.1", Method: "post", Path: "/api/p1", Action: "create", Cluster: "TST-1", Kind: "Service", Namespace: "default", Name: "svc1", Status: 200, DurationMs: 3,
	}}); err != nil || n != 1 {
		t.Fatalf("AppendPlatformLogsBatch = (%d, %v)", n, err)
	}

	mock.ExpectExec("INSERT INTO audit_host_logs .* ON CONFLICT \\(id\\) DO NOTHING").
		WithArgs("ha-b1", ts, "u-2", "Alice", "", false, "s-1", "", "", "10.0.0.2", "h-1", "node-1", "10.1.1.1", "root", "ssh_cmd", "ls", "normal", "", "", 0, int64(2)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if n, err := repo.AppendHostLogsBatch(ctx, []AuditHostLog{{
		ID: "ha-b1", Ts: ts, UserID: "u-2", Actor: "Alice", SessionID: "s-1", ClientIP: "10.0.0.2", HostID: "h-1", HostName: "node-1", HostIP: "10.1.1.1", SSHUser: "root", Action: "ssh_cmd", Command: "ls", RiskLevel: "normal", DurationMs: 2,
	}}); err != nil || n != 1 {
		t.Fatalf("AppendHostLogsBatch = (%d, %v)", n, err)
	}

	mock.ExpectExec("INSERT INTO audit_agent_logs .* ON CONFLICT DO NOTHING").
		WithArgs(ts, "u-3", "carol", "", true, "as-1", "sdk-1", "", "", "", "", "", "", "", "k8s_get_pods", `{}`, int64(9), true, nil, "", "allow", "ok", "aa-evt-1", "").
		WillReturnResult(sqlmock.NewResult(1, 1))
	if n, err := repo.AppendAgentLogsBatch(ctx, []AuditAgentLog{{
		EventID: " aa-evt-1 ", Ts: ts, UserID: "u-3", Actor: "carol", SessionID: "as-1", SdkSessionID: "sdk-1", ToolName: "k8s_get_pods", ToolInputJSON: `{}`, DurationMs: 9, DurationRecorded: true, Decision: "allow", Reason: "ok",
	}}); err != nil || n != 1 {
		t.Fatalf("AppendAgentLogsBatch = (%d, %v)", n, err)
	}

	// Pruning methods
	cutoff := ts.Add(-90 * 24 * time.Hour)
	mock.ExpectExec("DELETE FROM audit_platform_logs WHERE ts < \\$1").WithArgs(cutoff).WillReturnResult(sqlmock.NewResult(0, 12))
	if n, err := repo.PrunePlatformLogsBefore(ctx, cutoff); err != nil || n != 12 {
		t.Fatalf("PrunePlatformLogsBefore = (%d, %v)", n, err)
	}
	mock.ExpectExec("DELETE FROM audit_host_logs WHERE ts < \\$1").WithArgs(cutoff).WillReturnResult(sqlmock.NewResult(0, 7))
	if n, err := repo.PruneHostLogsBefore(ctx, cutoff); err != nil || n != 7 {
		t.Fatalf("PruneHostLogsBefore = (%d, %v)", n, err)
	}
	mock.ExpectExec("DELETE FROM audit_agent_logs WHERE ts < \\$1").WithArgs(cutoff).WillReturnResult(sqlmock.NewResult(0, 3))
	if n, err := repo.PruneAgentLogsBefore(ctx, cutoff); err != nil || n != 3 {
		t.Fatalf("PruneAgentLogsBefore = (%d, %v)", n, err)
	}

	// CountHostLogsSummary (all time + since)
	mock.ExpectQuery(`SELECT COUNT\(1\), COALESCE\(SUM\(CASE WHEN risk_level IN \('high_risk_blocked', 'high_risk_confirmed', 'warning'\) THEN 1 ELSE 0 END\), 0\) FROM audit_host_logs$`).
		WillReturnRows(sqlmock.NewRows([]string{"total", "high_risk"}).AddRow(42, 5))
	total, highRisk, err := repo.CountHostLogsSummary(ctx, time.Time{})
	if err != nil || total != 42 || highRisk != 5 {
		t.Fatalf("CountHostLogsSummary(zero) = (%d, %d, %v)", total, highRisk, err)
	}

	since := ts.Add(-24 * time.Hour)
	mock.ExpectQuery(`SELECT COUNT\(1\), COALESCE\(SUM\(CASE WHEN risk_level IN \('high_risk_blocked', 'high_risk_confirmed', 'warning'\) THEN 1 ELSE 0 END\), 0\) FROM audit_host_logs WHERE ts >= \$1$`).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"total", "high_risk"}).AddRow(10, 2))
	total, highRisk, err = repo.CountHostLogsSummary(ctx, since)
	if err != nil || total != 10 || highRisk != 2 {
		t.Fatalf("CountHostLogsSummary(since) = (%d, %d, %v)", total, highRisk, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAuditRepo_IdempotentEventIDAndNullableConversion(t *testing.T) {
	if got := nullableAuditEventID(""); got != nil {
		t.Fatalf("nullableAuditEventID(\"\") = %#v, want nil", got)
	}
	if got := nullableAuditEventID("   "); got != nil {
		t.Fatalf("nullableAuditEventID(\"   \") = %#v, want nil", got)
	}
	if got := nullableAuditEventID(" pa-123 "); got != "pa-123" {
		t.Fatalf("nullableAuditEventID(\" pa-123 \") = %#v, want \"pa-123\"", got)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAuditRepo(pg)
	ctx := context.Background()
	ts := time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)

	mock.ExpectExec("INSERT INTO audit_platform_logs .* ON CONFLICT \\(event_id\\) DO NOTHING").
		WithArgs(ts, "u-1", "alice", "", false, "", "", "", "", "10.0.0.1", "POST", "/api/p1", "create", "", "", "", "", 200, int64(4), "pa-dup").
		WillReturnResult(sqlmock.NewResult(0, 0))
	if err := repo.AppendPlatformLog(ctx, AuditPlatformLog{
		EventID: "pa-dup", Ts: ts, UserID: "u-1", Actor: "alice", ClientIP: "10.0.0.1", Method: "POST", Path: "/api/p1", Action: "create", Status: 200, DurationMs: 4,
	}); err != nil {
		t.Fatalf("AppendPlatformLog duplicate event_id failed: %v", err)
	}

	mock.ExpectExec("INSERT INTO audit_agent_logs .* ON CONFLICT DO NOTHING").
		WithArgs(ts, "u-3", "carol", "", true, "as-1", "sdk-1", "", "", "", "", "", "", "", "get_pods", `{}`, int64(7), true, nil, "", "", "", nil, "").
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.AppendAgentLog(ctx, AuditAgentLog{
		EventID: " ", Ts: ts, UserID: "u-3", Actor: "carol", SessionID: "as-1", SdkSessionID: "sdk-1", ToolName: "get_pods", ToolInputJSON: `{}`, DurationMs: 7, DurationRecorded: true,
	}); err != nil {
		t.Fatalf("AppendAgentLog blank event_id failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAuditRepo_PreservesLongParentToolUseID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAuditRepo(pg)
	ctx := context.Background()
	ts := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	longParent := "parent-" + strings.Repeat("p", 200)
	boundedEvt := "evt_" + strings.Repeat("a", 48) // 52 chars

	mock.ExpectExec("INSERT INTO audit_agent_logs .* ON CONFLICT DO NOTHING").
		WithArgs(ts, "u-1", "alice", "", true, "s-1", "pi:1", "", "", "", "", "", "", "", "Bash", `{}`, int64(0), true, nil, longParent, "allow", "ok", "aa-long", boundedEvt).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.AppendAgentLog(ctx, AuditAgentLog{
		EventID: "aa-long", AuditEventID: boundedEvt, Ts: ts, UserID: "u-1", Actor: "alice",
		SessionID: "s-1", SdkSessionID: "pi:1", ParentToolUseID: longParent, ToolName: "Bash",
		ToolInputJSON: `{}`, DurationMs: 0, DurationRecorded: true, Decision: "allow", Reason: "ok",
	}); err != nil {
		t.Fatalf("AppendAgentLog with long parent_tool_use_id failed: %v", err)
	}

	mock.ExpectExec("INSERT INTO audit_agent_logs .* ON CONFLICT DO NOTHING").
		WithArgs(ts, "u-1", "alice", "", true, "s-1", "pi:1", "", "", "", "", "", "", "", "Bash", `{}`, int64(12), true, nil, longParent, "allow", "ok", "aa-long-b", boundedEvt).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if n, err := repo.AppendAgentLogsBatch(ctx, []AuditAgentLog{{
		EventID: "aa-long-b", AuditEventID: boundedEvt, Ts: ts, UserID: "u-1", Actor: "alice",
		SessionID: "s-1", SdkSessionID: "pi:1", ParentToolUseID: longParent, ToolName: "Bash",
		ToolInputJSON: `{}`, DurationMs: 12, DurationRecorded: true, Decision: "allow", Reason: "ok",
	}}); err != nil || n != 1 {
		t.Fatalf("AppendAgentLogsBatch with long parent_tool_use_id = (%d, %v)", n, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAuditRepo_SourceFilterSQLAndMatcher(t *testing.T) {
	// Platform / Host / Agent SQL WHERE clauses for system / ai / human
	for _, src := range []string{"system", "ai", "human"} {
		pw, _ := buildPlatformAuditWhere(AuditPlatformFilter{Source: src})
		hw, _ := buildHostAuditWhere(AuditHostFilter{Source: src})
		aw, _ := buildAgentAuditWhere(AuditAgentFilter{Source: src})
		if pw == "" || hw == "" || aw == "" {
			t.Fatalf("source=%s produced empty WHERE clause: plat=%q host=%q agent=%q", src, pw, hw, aw)
		}
		if src == "system" {
			if !strings.Contains(pw, "actor_type IN ('system', 'service')") || !strings.Contains(aw, "actor_type IN ('system', 'service')") {
				t.Fatalf("system source must filter actor_type IN ('system', 'service'): plat=%q agent=%q", pw, aw)
			}
		}
		if src == "ai" {
			if !strings.Contains(pw, "actor_type NOT IN ('system', 'service')") || !strings.Contains(hw, "ai\\_%") {
				t.Fatalf("ai source must exclude system/service and host must include ai_ prefix: plat=%q host=%q", pw, hw)
			}
		}
		if src == "human" {
			if !strings.Contains(pw, "via_agent = FALSE") || !strings.Contains(pw, "actor_type NOT IN ('human_via_ai', 'system', 'service')") {
				t.Fatalf("human source must require via_agent=FALSE and exclude system/service/human_via_ai: plat=%q", pw)
			}
		}
	}

	// Mutually exclusive and exhaustive partitioning in MatchesAuditSource
	rows := []struct {
		name      string
		actor     string
		actorType string
		viaAgent  bool
		action    string
		want      string
	}{
		{"direct_human", "alice", "human", false, "ssh_cmd", "human"},
		{"legacy_human", "admin", "", false, "ssh_cmd", "human"},
		{"human_via_ai", "alice", "human_via_ai", true, "ai_exec", "ai"},
		{"legacy_ai_actor", "ai-agent", "", false, "ai_exec", "ai"},
		{"legacy_ai_action", "ops", "", false, "ai_probe", "ai"},
		{"system_investigate", "system:investigate", "system", true, "ai_exec", "system"},
		{"service_unattributed", "service:unattributed", "service", false, "", "system"},
		{"legacy_anonymous", "anonymous", "human", false, "", "system"},
		{"system_prefix_legacy", "system:schedule", "", true, "", "system"},
	}
	for _, tc := range rows {
		matched := []string{}
		for _, src := range []string{"human", "ai", "system"} {
			if MatchesAuditSource(src, tc.actor, tc.actorType, tc.viaAgent, tc.action) {
				matched = append(matched, src)
			}
		}
		if len(matched) != 1 || matched[0] != tc.want {
			t.Fatalf("row %s matched %v, want [%s]", tc.name, matched, tc.want)
		}
		if !MatchesAuditSource("all", tc.actor, tc.actorType, tc.viaAgent, tc.action) {
			t.Fatalf("row %s must match source=all", tc.name)
		}
	}
}
