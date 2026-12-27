package store

import (
	"context"
	"github.com/google/uuid"
	"github.com/yunzck8s/KubeZhiwei/config"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIntegrationMemoryV4Feedback(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err = RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	mem := NewPostgresAgentMemoryRepo(pg)
	a, b := NewPostgresAgentMemoryHybridRepo(pg), NewPostgresAgentMemoryHybridRepo(pg)
	id := "m08-" + uuid.NewString()
	d := AgentTroubleshootingExperienceRecord{ID: id, Title: "checkout-api", Category: "kubernetes", Symptoms: "timeout", RootCause: "limit", Resolution: "adjust", AuthorUserID: "m08", Applicability: "checkout", VerificationSteps: "verify", ClusterScope: "one", NamespaceScope: "ns"}
	if err = mem.CreateExperience(ctx, &d); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, q := range []string{"DELETE FROM agent_memory_reference_events WHERE experience_id=$1", "DELETE FROM agent_troubleshooting_experiences WHERE id=$1"} {
			if _, err := pg.DB().ExecContext(ctx, q, id); err != nil {
				t.Error(err)
			}
		}
	}()
	pub, err := mem.UpdateExperienceStatus(ctx, d, ExperienceStatusPublished)
	if err != nil {
		t.Fatal(err)
	}
	ev := ExperienceReferenceEvent{UserID: "owner", TurnID: "same", EventType: MemoryRefEventAdopt, Revision: pub.Revision, ExperienceID: id}
	var recorded, renewed atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			event := ev
			var changed bool
			event.Renewed = &changed
			r := a
			if i%2 == 1 {
				r = b
			}
			ok, e := r.RecordExperienceReferenceEvent(ctx, event)
			if e != nil {
				t.Error(e)
			}
			if ok {
				recorded.Add(1)
			}
			if changed {
				renewed.Add(1)
			}
		})
	}
	wg.Wait()
	if recorded.Load() != 1 || renewed.Load() != 1 {
		t.Fatalf("duplicate effects recorded=%d renewed=%d", recorded.Load(), renewed.Load())
	}
	after, err := mem.GetExperience(ctx, id)
	if err != nil || after.Revision != pub.Revision || after.HitCount != 1 {
		t.Fatal(after, err)
	}
	if _, err = pg.DB().ExecContext(ctx, `UPDATE agent_troubleshooting_experiences SET verification_steps='new' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	current, err := mem.GetExperience(ctx, id)
	if err != nil || current.Revision != pub.Revision+1 {
		t.Fatal(current, err)
	}
	checkNoRenew := func(turn string, rev int64, kind string) {
		t.Helper()
		before, e := mem.GetExperience(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		var changed bool
		event := ev
		event.TurnID = turn
		event.Revision = rev
		event.Renewed = &changed
		event.EventType = kind
		if ok, e := a.RecordExperienceReferenceEvent(ctx, event); e != nil || !ok || changed {
			t.Fatalf("%s recorded=%v renewed=%v err=%v", turn, ok, changed, e)
		}
		got, e := mem.GetExperience(ctx, id)
		if e != nil || got.ExpiresAt != before.ExpiresAt || got.VerifiedAt != before.VerifiedAt || got.HitCount != before.HitCount {
			t.Fatalf("%s modified validity %+v %v", turn, got, e)
		}
	}
	checkNoRenew("stale", pub.Revision, MemoryRefEventAdopt)
	checkNoRenew("legacy", 0, MemoryRefEventCite)
	checkNoRenew("negative", current.Revision, MemoryRefEventIrrelevant)
	after, err = mem.GetExperience(ctx, id)
	if err != nil || after.IrrelevantCount != 1 {
		t.Fatal(after, err)
	}
	if _, err = pg.DB().ExecContext(ctx, `UPDATE agent_troubleshooting_experiences SET expires_at=clock_timestamp() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	checkNoRenew("expired", current.Revision, MemoryRefEventCite)
	if _, err = pg.DB().ExecContext(ctx, `UPDATE agent_troubleshooting_experiences SET expires_at=NOW()+INTERVAL '1 day',status='quarantined' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	checkNoRenew("quarantined", current.Revision+1, MemoryRefEventAdopt)
}
