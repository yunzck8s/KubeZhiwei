package store

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/DATA-DOG/go-sqlmock"
)

func testAgentSessionColumns() []string {
	return []string{
		"id", "owner_user_id", "sdk_session_id", "title", "title_source", "kind",
		"source_cluster", "source_namespace", "source_ref", "workspace_id",
		"provider_id", "provider_name", "model_id", "effort",
		"subagent_enabled", "subagent_provider_id", "subagent_provider_name", "subagent_model_id", "subagent_effort",
		"provider_owner_id", "model_label", "forked_from_session_id",
		"total_input_tokens", "total_output_tokens", "total_cost_usd", "created_at", "updated_at",
	}
}

func TestPostgresAgentRepo_ListSessionsPage_RBACPushdownAndCompositeCursor(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentRepo(pg, nil)
	ctx := context.Background()

	// 1. EnforceRBACScope with zero allowed branches short-circuits without querying PostgreSQL.
	emptyPage, hasMore, err := repo.ListSessionsPage(ctx, SessionListFilter{
		EnforceRBACScope: true,
		Limit:            20,
	})
	if err != nil || hasMore || len(emptyPage) != 0 {
		t.Fatalf("empty scope branch = (%d, hasMore=%v, err=%v), want (0, false, nil)", len(emptyPage), hasMore, err)
	}

	// The human branch trims both stored fields before LIMIT. UpdatedAtTime retains database precision.
	owner := pgTrimSQL("owner_user_id")
	kind := pgTrimSQL("kind")
	human := `(` + kind + ` = '' AND ` + owner + ` = $1)`
	schedule := `(` + kind + ` = 'schedule' OR ` + owner + ` = 'system:schedule')`
	investigate := `(` + kind + ` = 'investigate' OR ` + owner + ` = 'system:investigate') AND NOT ` + schedule
	tsMilli := time.Date(2026, 11, 25, 10, 0, 0, 500_000_000, time.UTC)
	tsOlder := time.Date(2026, 11, 25, 9, 59, 59, 100_000_000, time.UTC)
	sessCols := testAgentSessionColumns()
	mock.ExpectQuery(regexp.QuoteMeta(
		agentSessionSelectColumns+` WHERE (`+human+`) ORDER BY updated_at DESC, id ASC LIMIT $2`,
	)).
		WithArgs("u-alice", 3).
		WillReturnRows(sqlmock.NewRows(sessCols).
			AddRow("s-1", "u-alice", "sdk-1", "t1", "", "", "", "", "", "w1", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, tsMilli, tsMilli).
			AddRow("s-2", "u-alice", "sdk-2", "t2", "", "", "", "", "", "w2", "p1", "DS", "m", "high", true, "", "", "", "", "", "", "", 1, 2, 0.0, tsMilli, tsMilli).
			AddRow("s-3", "u-alice", "sdk-3", "t3", "", "", "", "", "", "w3", "p1", "DS", "m", "high", false, "", "", "", "", "", "", "", 1, 2, 0.0, tsOlder, tsOlder))

	page1, hasMore1, err := repo.ListSessionsPage(ctx, SessionListFilter{
		EnforceRBACScope: true,
		OwnerUserID:      " u-alice　",
		Limit:            2,
	})
	if err != nil || !hasMore1 || len(page1) != 2 {
		t.Fatalf("human-only page1 = (%d, hasMore=%v, err=%v)", len(page1), hasMore1, err)
	}
	if !page1[0].UpdatedAtTime.Equal(tsMilli) || page1[0].UpdatedAt != "2026-11-25T10:00:00Z" {
		t.Fatalf("unexpected timestamps: UpdatedAt=%q UpdatedAtTime=%v", page1[0].UpdatedAt, page1[0].UpdatedAtTime)
	}
	rawJSON, err := json.Marshal(page1[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "UpdatedAtTime") {
		t.Fatalf("UpdatedAtTime must be omitted from JSON: %s", string(rawJSON))
	}

	// 3. Human + schedule + cluster-restricted investigate + composite cursor + limit=9999 capped at 500 (LIMIT 501).
	mock.ExpectQuery(regexp.QuoteMeta(
		agentSessionSelectColumns+
			` WHERE (`+human+` OR `+schedule+` OR (`+investigate+` AND (`+pgTrimSQL(`source_cluster`)+` IN ($2,$3) OR `+pgTrimSQL(`source_cluster`)+` = ''))) AND (updated_at < $4 OR (updated_at = $4 AND id > $5)) ORDER BY updated_at DESC, id ASC LIMIT $6`,
	)).
		WithArgs("u-alice", "TST-1", "DEV", tsMilli, "s-2", 501).
		WillReturnRows(sqlmock.NewRows(sessCols).
			AddRow("s-3", "u-alice", "sdk-3", "t3", "", "", "", "", "", "w3", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, tsOlder, tsOlder))

	page2, hasMore2, err := repo.ListSessionsPage(ctx, SessionListFilter{
		EnforceRBACScope:           true,
		OwnerUserID:                "u-alice",
		AllowScheduleSessions:      true,
		AllowedInvestigateClusters: []string{"TST-1", " DEV ", "TST-1", ""},
		IncludeEmptyInvestigate:    true,
		Before:                     &tsMilli,
		BeforeID:                   "s-2",
		Limit:                      9999,
	})
	if err != nil || hasMore2 || len(page2) != 1 || page2[0].ID != "s-3" {
		t.Fatalf("composite cursor page2 = (%+v, hasMore=%v, err=%v)", page2, hasMore2, err)
	}

	// Investigate-only scopes exclude all rows classified as schedule.
	mock.ExpectQuery(regexp.QuoteMeta(
		agentSessionSelectColumns + ` WHERE ((` + investigate + `)) ORDER BY updated_at DESC, id ASC LIMIT $1`,
	)).
		WithArgs(201).
		WillReturnRows(sqlmock.NewRows(sessCols))
	if _, _, err := repo.ListSessionsPage(ctx, SessionListFilter{
		EnforceRBACScope:    true,
		AllowAllInvestigate: true,
	}); err != nil {
		t.Fatalf("AllowAllInvestigate query failed: %v", err)
	}

	mock.ExpectQuery(regexp.QuoteMeta(
		agentSessionSelectColumns + ` WHERE ((` + investigate + ` AND ` + pgTrimSQL(`source_cluster`) + ` = '')) ORDER BY updated_at DESC, id ASC LIMIT $1`,
	)).
		WithArgs(11).
		WillReturnRows(sqlmock.NewRows(sessCols))
	if _, _, err := repo.ListSessionsPage(ctx, SessionListFilter{
		EnforceRBACScope:        true,
		IncludeEmptyInvestigate: true,
		Limit:                   10,
	}); err != nil {
		t.Fatalf("IncludeEmptyInvestigate-only query failed: %v", err)
	}

	page, more, err := repo.ListSessionsPage(ctx, SessionListFilter{EnforceRBACScope: true, OwnerUserID: " system:other "})
	if err != nil || more || len(page) != 0 {
		t.Fatalf("system owner without a system permission = (%v, %v, %v)", page, more, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestPostgresAgentRepo_ListReportSummaries_ClusterRBACPushdown(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentRepo(pg, nil)
	ctx := context.Background()

	repCols := []string{
		"id", "fingerprint", "starts_at", "alertname", "severity", "cluster", "namespace",
		"labels_json", "annotations_json", "status", "session_id", "provider_name", "model", "effort",
		"input_tokens", "output_tokens", "cost_usd", "error_text", "occurrences", "last_occur_at", "resolved_at",
		"follow_up_count", "remediation_actions_json", "owner_pod", "heartbeat_at", "created_at", "finished_at",
	}

	// 1. RestrictClusters with no allowed clusters and !IncludeEmptyCluster returns empty immediately.
	empty, err := repo.ListReportSummaries(ctx, ReportSummaryFilter{
		RestrictClusters: true,
		Limit:            10,
	})
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty restricted report summaries = (%d, %v), want (0, nil)", len(empty), err)
	}

	// 2. AllowedClusters + IncludeEmptyCluster pushes BTRIM(cluster) IN (...) OR BTRIM(cluster) = '' before ORDER BY / LIMIT.
	now := time.Now().UTC()
	mock.ExpectQuery(regexp.QuoteMeta(
		reportSummarySelectColumns+` WHERE status = $1 AND (`+pgTrimSQL(`cluster`)+` IN ($2,$3) OR `+pgTrimSQL(`cluster`)+` = '') ORDER BY created_at DESC, id ASC LIMIT $4`,
	)).
		WithArgs("done", "TST-1", "DEV", 10).
		WillReturnRows(sqlmock.NewRows(repCols).
			AddRow("r-1", "fp-1", "2026-11-25T00:00:00Z", "HighCPU", "warning", "TST-1", "default",
				`{"alertname":"HighCPU"}`, `{}`, "done", "s-1", "ds", "m", "high", int64(1), int64(2), 0.0, "", 1, "", "", 0, "[]", "", nil, now, nil))

	got, err := repo.ListReportSummaries(ctx, ReportSummaryFilter{
		Status:              "done",
		RestrictClusters:    true,
		AllowedClusters:     []string{"TST-1", " DEV ", "TST-1"},
		IncludeEmptyCluster: true,
		Limit:               10,
	})
	if err != nil || len(got) != 1 || got[0].ID != "r-1" {
		t.Fatalf("ListReportSummaries restricted = (%+v, %v)", got, err)
	}

	// 3. AllowedClusters without IncludeEmptyCluster omits OR BTRIM(cluster) = ''.
	mock.ExpectQuery(regexp.QuoteMeta(
		reportSummarySelectColumns+` WHERE `+pgTrimSQL(`cluster`)+` IN ($1) ORDER BY created_at DESC, id ASC LIMIT $2`,
	)).
		WithArgs("PROD-2", 10).
		WillReturnRows(sqlmock.NewRows(repCols))
	if _, err := repo.ListReportSummaries(ctx, ReportSummaryFilter{
		RestrictClusters:    true,
		AllowedClusters:     []string{"PROD-2"},
		IncludeEmptyCluster: false,
		Limit:               10,
	}); err != nil {
		t.Fatalf("ListReportSummaries PROD-2 failed: %v", err)
	}

	// 4. Empty AllowedClusters with IncludeEmptyCluster = true queries BTRIM(cluster) = ''.
	mock.ExpectQuery(regexp.QuoteMeta(
		reportSummarySelectColumns + ` WHERE ` + pgTrimSQL(`cluster`) + ` = '' ORDER BY created_at DESC, id ASC LIMIT $1`,
	)).
		WithArgs(10).
		WillReturnRows(sqlmock.NewRows(repCols))
	if _, err := repo.ListReportSummaries(ctx, ReportSummaryFilter{
		RestrictClusters:    true,
		IncludeEmptyCluster: true,
		Limit:               10,
	}); err != nil {
		t.Fatalf("ListReportSummaries empty-cluster-only failed: %v", err)
	}

	// 5. UpsertReport trims leading/trailing whitespace from Cluster and Namespace before persistence.
	repTrim := &AgentAlertReportRecord{
		ID: "r-trim", Fingerprint: "fp-trim", StartsAt: "2026-11-26T00:00:00Z",
		AlertName: "TrimAlert", Severity: "warning", Cluster: " TST-1 ", Namespace: " prod ",
		Status: "done", CreatedAt: now,
	}
	mock.ExpectQuery(regexp.QuoteMeta(`INSERT INTO agent_alert_reports`)).
		WithArgs(
			"r-trim", "fp-trim", "2026-11-26T00:00:00Z", "TrimAlert", "warning", "TST-1", "prod",
			sqlmock.AnyArg(), sqlmock.AnyArg(), "done", "", "", "", "", "",
			int64(0), int64(0), 0.0, "", 1, "", "", sqlmock.AnyArg(), "[]", "", nil, now, nil,
		).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("r-trim"))
	if err := repo.UpsertReport(ctx, repTrim); err != nil {
		t.Fatalf("UpsertReport trim failed: %v", err)
	}
	if repTrim.Cluster != "TST-1" || repTrim.Namespace != "prod" {
		t.Fatalf("expected UpsertReport to trim Cluster/Namespace in-place, got (%q, %q)", repTrim.Cluster, repTrim.Namespace)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestPGUnicodeTrimCharsMatchesGoUnicodeIsSpace(t *testing.T) {
	want := make(map[rune]bool)
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			want[r] = true
		}
	}
	re := regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)
	matches := re.FindAllStringSubmatch(pgUnicodeTrimChars, -1)
	if len(matches) != len(want) {
		t.Fatalf("pgUnicodeTrimChars has %d code points, Go unicode.IsSpace has %d", len(matches), len(want))
	}
	got := make(map[rune]bool, len(matches))
	for _, m := range matches {
		v, err := strconv.ParseUint(m[1], 16, 32)
		if err != nil {
			t.Fatalf("invalid escape %q: %v", m[0], err)
		}
		r := rune(v)
		if !want[r] {
			t.Fatalf("unexpected non-space rune U+%04X in pgUnicodeTrimChars", r)
		}
		got[r] = true
	}
	for r := range want {
		if !got[r] {
			t.Fatalf("missing Go unicode.IsSpace rune U+%04X from pgUnicodeTrimChars", r)
		}
	}
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var normalizationSQL, scopeIndexSQL string
	for _, m := range migs {
		switch m.Version {
		case "005_trim_agent_cluster_unicode.sql":
			normalizationSQL = m.SQL
		case "006_index_agent_session_owner_scope.sql":
			scopeIndexSQL = m.SQL
		}
	}
	if !strings.Contains(normalizationSQL, pgUnicodeTrimChars) {
		t.Fatalf("005_trim_agent_cluster_unicode.sql must embed identical pgUnicodeTrimChars literal")
	}
	if !strings.Contains(scopeIndexSQL, "("+pgTrimSQL("owner_user_id")+", updated_at DESC, id ASC)") ||
		!strings.Contains(scopeIndexSQL, "WHERE "+pgTrimSQL("kind")+" = ''") {
		t.Fatal("session pagination index must match the normalized human scope and sort order")
	}
}
