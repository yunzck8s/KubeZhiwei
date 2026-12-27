package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestIntegrationHAArtifactGCAdvancesPastUnavailablePage(t *testing.T) {
	dsn, _ := requireLiveHAEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pg, err := store.OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	db := pg.DB()
	if _, err := store.RunMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Keep the fixture and all GC queries on one connection, isolated from application rows.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "CREATE TEMP TABLE agent_artifact_refs (LIKE public.agent_artifact_refs INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_artifact_refs
		(ref_id, session_id, source_tool, kind, storage_key, sha256, scope_json, expires_at)
		SELECT 'art_' || lpad(i::text, 3, '0'), 'gc-test', 'export_logs', 'log_export',
		       'agent-artifacts/gc-test/' || i || '.log', repeat('a',64),
		       jsonb_build_object('_artifact_backend', CASE WHEN i<=200 THEN 's3:offline' ELSE 'local' END),
		       now() - interval '1 hour' + CASE WHEN i<=200 THEN interval '0 seconds' ELSE interval '1 second' END
		  FROM generate_series(1,201) AS i`); err != nil {
		t.Fatal(err)
	}
	s, _ := newArtifactStorageTest(t)
	s.repo = store.NewPostgresAgentArtifactRepo(pg)
	if n, err := s.GCExpiredAndRevoked(ctx, 200); n != 0 || !errors.Is(err, ErrArtifactStorageUnavailable) {
		t.Fatalf("first page: cleaned %d, error %v", n, err)
	}
	if n, err := s.GCExpiredAndRevoked(ctx, 200); n != 1 || err != nil {
		t.Fatalf("available object behind 200 offline references was not collected, cleaned=%d", n)
	}
	if _, err := db.ExecContext(ctx, `UPDATE pg_temp.agent_artifact_refs SET scope_json='{"_artifact_backend":"local"}'`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.GCExpiredAndRevoked(ctx, 200); n != 200 || err != nil {
		t.Fatalf("failed to revisit restored backend: cleaned=%d err=%v", n, err)
	}
}
