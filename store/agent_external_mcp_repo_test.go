package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPostgresAgentExternalMCPRepo_CRUDAndCAS(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentExternalMCPRepo(pg)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	cols := []string{
		"id", "name", "namespace", "transport", "endpoint_url", "command_template_id",
		"auth_secret_enc", "auth_header_name",
		"visible_users_json", "visible_clusters_json",
		"direct_tools_mode", "direct_tools_json", "approved_readonly_tools_json",
		"catalog_schema_sha256", "idle_timeout_sec", "enabled",
		"health_status", "health_error", "revision", "updated_by", "created_at", "updated_at",
	}

	// Empty list returns non-nil slice
	mock.ExpectQuery("SELECT id, name, namespace").
		WillReturnRows(sqlmock.NewRows(cols))
	list, err := repo.ListExternalMCPServers(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("ListExternalMCPServers empty = (%#v, %v)", list, err)
	}

	// Create trims CHAR(64) padding on scan
	paddedSHA := strings.Repeat(" ", 64)
	rec := AgentExternalMCPServerRecord{
		ID:                  "emcp-1",
		Name:                "cmdb",
		Namespace:           "ops",
		Transport:           "streamable_http",
		EndpointURL:         "https://cmdb.example.com/mcp",
		AuthSecretEnc:       "enc:v2:opaque",
		AuthHeaderName:      "Authorization",
		VisibleUsersJSON:    json.RawMessage(`["alice"]`),
		VisibleClustersJSON: json.RawMessage(`["c1"]`),
		DirectToolsMode:     "search",
		Enabled:             true,
		UpdatedBy:           "admin",
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	mock.ExpectQuery("INSERT INTO agent_external_mcp_servers").
		WillReturnRows(sqlmock.NewRows(cols).AddRow(
			rec.ID, rec.Name, rec.Namespace, rec.Transport, rec.EndpointURL, "",
			rec.AuthSecretEnc, "Authorization",
			`["alice"]`, `["c1"]`,
			"search", `[]`, `[]`,
			paddedSHA, 600, true,
			"unknown", "", int64(1), "admin", now, now,
		))
	created, err := repo.CreateExternalMCPServer(ctx, rec)
	if err != nil || created.Revision != 1 || created.CatalogSchemaSHA256 != "" {
		t.Fatalf("CreateExternalMCPServer = (%+v, %v)", created, err)
	}

	// CAS update conflict -> row exists => ErrConflict
	mock.ExpectQuery("UPDATE agent_external_mcp_servers").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT 1 FROM agent_external_mcp_servers WHERE id = \\$1").
		WithArgs("emcp-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	if _, err := repo.UpdateExternalMCPServerCAS(ctx, rec, 99); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale revision, got %v", err)
	}

	// CAS update missing -> row absent => ErrNotFound
	mock.ExpectQuery("UPDATE agent_external_mcp_servers").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT 1 FROM agent_external_mcp_servers WHERE id = \\$1").
		WithArgs("emcp-missing").
		WillReturnError(sql.ErrNoRows)
	missing := rec
	missing.ID = "emcp-missing"
	if _, err := repo.UpdateExternalMCPServerCAS(ctx, missing, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on missing server, got %v", err)
	}

	// Validation rejects non-array JSON
	bad := rec
	bad.VisibleUsersJSON = json.RawMessage(`{"not":"array"}`)
	if _, err := repo.CreateExternalMCPServer(ctx, bad); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for object visible_users_json, got %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet expectations: %v", err)
	}
}
