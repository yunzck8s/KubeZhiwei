package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPostgresAgentPluginSettingsRepoSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentPluginSettingsRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. ListPluginSettings returns non-nil empty slice
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT plugin_id, enabled, config_json::text, revision, updated_by, updated_at`)).
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}))
	list, err := repo.ListPluginSettings(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("ListPluginSettings empty = (%#v, %v)", list, err)
	}

	// 2. CAS insert expected_revision=0 succeeds then conflicts
	rev0 := int64(0)
	mock.ExpectQuery("INSERT INTO agent_plugin_settings .* ON CONFLICT \\(plugin_id\\) DO NOTHING").
		WithArgs("tool-search", true, `{"core_tool_limit":16}`, "admin", now).
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}).
			AddRow("tool-search", true, `{"core_tool_limit":16}`, int64(1), "admin", now))
	saved, err := repo.UpsertPluginSettingCAS(ctx, AgentPluginSettingRecord{
		PluginID: "tool-search", Enabled: true, ConfigJSON: json.RawMessage(`{"core_tool_limit":16}`),
		UpdatedBy: "admin", UpdatedAt: now,
	}, &rev0)
	if err != nil || saved.Revision != 1 || !saved.Enabled {
		t.Fatalf("CAS insert = (%+v, %v)", saved, err)
	}

	mock.ExpectQuery("INSERT INTO agent_plugin_settings .* ON CONFLICT \\(plugin_id\\) DO NOTHING").
		WithArgs("tool-search", false, `{}`, "admin", now).
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}))
	if _, err := repo.UpsertPluginSettingCAS(ctx, AgentPluginSettingRecord{
		PluginID: "tool-search", Enabled: false, UpdatedBy: "admin", UpdatedAt: now,
	}, &rev0); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate CAS insert, got %v", err)
	}

	// 3. CAS update expected_revision=1 succeeds; stale expected_revision=1 returns ErrConflict
	rev1 := int64(1)
	mock.ExpectQuery("UPDATE agent_plugin_settings .* WHERE plugin_id = \\$1 AND revision = \\$6").
		WithArgs("tool-search", false, `{}`, "admin", now, int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}).
			AddRow("tool-search", false, `{}`, int64(2), "admin", now))
	upd, err := repo.UpsertPluginSettingCAS(ctx, AgentPluginSettingRecord{
		PluginID: "tool-search", Enabled: false, UpdatedBy: "admin", UpdatedAt: now,
	}, &rev1)
	if err != nil || upd.Revision != 2 {
		t.Fatalf("CAS update = (%+v, %v)", upd, err)
	}

	mock.ExpectQuery("UPDATE agent_plugin_settings .* WHERE plugin_id = \\$1 AND revision = \\$6").
		WithArgs("tool-search", true, `{}`, "admin", now, int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}))
	if _, err := repo.UpsertPluginSettingCAS(ctx, AgentPluginSettingRecord{
		PluginID: "tool-search", Enabled: true, UpdatedBy: "admin", UpdatedAt: now,
	}, &rev1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale CAS update, got %v", err)
	}

	// 4. GetPluginSetting ErrNotFound
	mock.ExpectQuery("SELECT plugin_id, enabled, config_json::text, revision, updated_by, updated_at").
		WithArgs("missing").
		WillReturnRows(sqlmock.NewRows([]string{"plugin_id", "enabled", "config_json", "revision", "updated_by", "updated_at"}))
	if _, err := repo.GetPluginSetting(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestPostgresAgentArtifactRepoSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentArtifactRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()
	exp := now.Add(7 * 24 * time.Hour)
	sha := strings.Repeat("a", 64)
	orig := int64(20000)

	// 1. CreateArtifactRef
	mock.ExpectExec("INSERT INTO agent_artifact_refs").
		WithArgs("art_1234", "u-1", "s-1", "", "t-1", "", "query_logs", "tool_output",
			"agent-artifacts/s-1/art_1234.txt", sha, int64(1024), orig, true, `{"cluster":"TST-1"}`, exp, nil, now).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.CreateArtifactRef(ctx, &AgentArtifactRefRecord{
		RefID: "art_1234", OwnerUserID: "u-1", SessionID: "s-1", TurnID: "t-1",
		SourceTool: "query_logs", StorageKey: "agent-artifacts/s-1/art_1234.txt",
		SHA256: sha, ArchivedBytes: 1024, OriginalBytes: &orig, SourceTruncated: true,
		ScopeJSON: json.RawMessage(`{"cluster":"TST-1"}`), ExpiresAt: exp, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateArtifactRef failed: %v", err)
	}

	// 2. GetArtifactRef returns storage key internally while json:"-" omits it from serialization
	cols := []string{"ref_id", "owner_user_id", "session_id", "branch_id", "turn_id", "task_id",
		"source_tool", "kind", "storage_key", "sha256", "archived_bytes", "original_bytes",
		"source_truncated", "scope_json", "expires_at", "revoked_at", "created_at"}
	mock.ExpectQuery("SELECT ref_id, owner_user_id, session_id").
		WithArgs("art_1234").
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow("art_1234", "u-1", "s-1", "", "t-1", "", "query_logs", "tool_output",
				"agent-artifacts/s-1/art_1234.txt", sha, int64(1024), orig, true, `{"cluster":"TST-1"}`, exp, nil, now))
	got, err := repo.GetArtifactRef(ctx, "art_1234")
	if err != nil || got.StorageKey != "agent-artifacts/s-1/art_1234.txt" || got.OriginalBytes == nil || *got.OriginalBytes != 20000 {
		t.Fatalf("GetArtifactRef = (%+v, %v)", got, err)
	}
	rawJSON, _ := json.Marshal(got)
	if strings.Contains(string(rawJSON), "storage_key") || strings.Contains(string(rawJSON), "agent-artifacts/") {
		t.Fatalf("AgentArtifactRefRecord JSON must never expose storage_key: %s", string(rawJSON))
	}

	// 3. SessionArtifactBytes
	mock.ExpectQuery("SELECT COALESCE\\(SUM\\(archived_bytes\\), 0\\) FROM agent_artifact_refs").
		WithArgs("s-1", now).
		WillReturnRows(sqlmock.NewRows([]string{"sum"}).AddRow(int64(4096)))
	total, err := repo.SessionArtifactBytes(ctx, "s-1", now)
	if err != nil || total != 4096 {
		t.Fatalf("SessionArtifactBytes = (%d, %v)", total, err)
	}

	// 4. RevokeSessionArtifacts returns revoked records for async blob cleanup
	mock.ExpectQuery("UPDATE agent_artifact_refs SET revoked_at = \\$2").
		WithArgs("s-1", now).
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow("art_1234", "u-1", "s-1", "", "t-1", "", "query_logs", "tool_output",
				"agent-artifacts/s-1/art_1234.txt", sha, int64(1024), orig, true, `{}`, exp, now, now))
	revoked, err := repo.RevokeSessionArtifacts(ctx, "s-1", now)
	if err != nil || len(revoked) != 1 || revoked[0].RevokedAt == nil {
		t.Fatalf("RevokeSessionArtifacts = (%+v, %v)", revoked, err)
	}

	// 5. DeleteArtifactRef
	mock.ExpectExec("DELETE FROM agent_artifact_refs WHERE ref_id = \\$1").
		WithArgs("art_1234").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteArtifactRef(ctx, "art_1234"); err != nil {
		t.Fatalf("DeleteArtifactRef failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
