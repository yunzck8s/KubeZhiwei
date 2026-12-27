package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestAgentArtifactConcurrentQuota(t *testing.T) {
	s, _ := newArtifactStorageTest(t)
	checkConcurrentArtifactQuota(t, s, s)
}

func TestIntegrationHAArtifactConcurrentQuota(t *testing.T) {
	dsn, _ := requireLiveHAEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pg, err := store.OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	if _, err := store.RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	replica := func() *AgentArtifactService {
		return NewAgentArtifactService(nil, store.NewPostgresAgentArtifactRepo(pg), nil, t.TempDir())
	}
	checkConcurrentArtifactQuota(t, replica(), replica())
}

func checkConcurrentArtifactQuota(t *testing.T, a, b *AgentArtifactService) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session := generateArtifactRefID()
	now := time.Now().UTC().Add(-time.Minute)
	record := func(i int) store.AgentArtifactRefRecord {
		id := fmt.Sprintf("%s_%d", session, i)
		return store.AgentArtifactRefRecord{
			RefID: id, SessionID: session, SourceTool: "export_logs", Kind: AgentArtifactKindLogExport,
			CreatedAt: now.Add(time.Duration(i) * time.Second), ExpiresAt: now.Add(time.Hour),
			StorageKey: id, SHA256: strings.Repeat("a", 64), ArchivedBytes: 32 << 20,
		}
	}
	if repo := a.activeRepo(); repo != nil {
		defer func() {
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			for i := 0; i <= 7; i++ {
				if err := repo.DeleteArtifactRef(cleanup, record(i).RefID); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	// 同会话 160 MiB 快照和独立的普通工具归档。
	for i := 0; i <= 5; i++ {
		ref := record(i)
		if i == 0 {
			ref.Kind, ref.SourceTool, ref.ArchivedBytes = "tool_output", "query_logs", 16<<20
		}
		if err := a.createRefRecord(ctx, &ref); err != nil {
			t.Fatal(err)
		}
	}
	start, done := make(chan struct{}), make(chan error, 2)
	for i, s := range []*AgentArtifactService{a, b} {
		go func() {
			ref := record(i + 6)
			<-start
			done <- s.createRefRecord(ctx, &ref)
		}()
	}
	close(start)
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	assertQuota := func() {
		t.Helper()
		for i := 0; i <= 7; i++ {
			ref, err := a.getRefRecord(ctx, record(i).RefID)
			if err != nil || (ref.RevokedAt != nil) != (i == 1) {
				t.Fatalf("expected only the oldest log export revoked: i=%d ref=%+v err=%v", i, ref, err)
			}
		}
	}
	assertQuota()
	// 插入失败时必须回滚淘汰，不能丢失先前有效的归档。
	incoming := record(7)
	if a.activeRepo() == nil {
		incoming = record(8)
		blocked := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocked, []byte("blocked"), 0600); err != nil {
			t.Fatal(err)
		}
		a.indexFile = filepath.Join(blocked, "index.json")
	}
	if err := b.createRefRecord(ctx, &incoming); err == nil {
		t.Fatal("expected duplicate key or standalone persistence failure")
	}
	assertQuota()
	if a.activeRepo() == nil {
		if _, err := a.getRefRecord(ctx, incoming.RefID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("failed registration left an index entry: %v", err)
		}
	}
}
