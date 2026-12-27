package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestIntegrationOOMQuarantineRecords(t *testing.T) {
	dsn := firstNonEmptyEnv("KUBEA_TEST_PG_DSN", "KUBEA_PG_DSN")
	if dsn == "" {
		t.Skip("PostgreSQL integration DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err = RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresOOMRepo(pg)
	id := uuid.NewString()
	now := time.Now().UTC()
	rec := &OOMDumpRecord{ID: id, Cluster: "TST-1", Namespace: "biz", PodName: "order-" + id, PodUID: uuid.NewString(), ContainerName: "order", ServiceName: "order", DumpType: "auto", Status: "pending", CreatedAt: now, HeartbeatAt: &now, OwnerPod: "holder"}
	if err = repo.CreateRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	defer repo.DeleteRecord(ctx, id)
	for _, state := range []string{"pending", "dumping", "uploading", "completed"} {
		if state != "pending" {
			rec.Status = state
			if err = repo.UpdateRecord(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := repo.QuarantineRecords(ctx, []string{"missing-" + id, rec.PodName})
		if err != nil || len(rows) != 1 || rows[0].Status != state || rows[0].ID != id || rows[0].PodUID != rec.PodUID {
			t.Fatalf("state=%s rows=%+v error=%v", state, rows, err)
		}
	}
}
