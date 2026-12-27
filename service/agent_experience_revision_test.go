package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestExperienceRevisionsProtectStandaloneReview(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.json")
	if err := os.WriteFile(path, []byte(`{"experiences":{"exp-legacy":{"id":"exp-legacy","title":"Original","symptoms":"Pod OOMKilled","root_cause":"Heap limit too small","resolution":"Raise memory limit","status":"draft","author_user_id":"alice"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	memory := NewAgentMemoryV2Service(nil, nil, path)
	draft, err := memory.GetExperience(ctx, "exp-legacy")
	if err != nil || draft.Revision != 1 {
		t.Fatalf("legacy draft = (%+v, %v)", draft, err)
	}
	changed := *draft
	changed.Title = "Updated"
	changed.Applicability, changed.VerificationSteps = "JVM 容器", "检查重启次数"
	if err := memory.IncrementExperienceHit(ctx, draft.ID); err != nil {
		t.Fatal(err)
	}
	edited, err := memory.UpdateExperience(ctx, changed)
	if err != nil || edited.Revision != 2 || edited.HitCount != 1 {
		t.Fatalf("edited draft = (%+v, %v)", edited, err)
	}
	if _, err := memory.PublishExperience(ctx, *draft); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale publish must conflict, got %v", err)
	}
	if err := memory.DeleteExperience(ctx, *draft); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale delete must conflict, got %v", err)
	}

	type mutationResult struct {
		published bool
		err       error
	}
	results := make(chan mutationResult, 2)
	go func() {
		_, err := memory.PublishExperience(ctx, *edited)
		results <- mutationResult{published: true, err: err}
	}()
	go func() {
		edit := *edited
		edit.Title = "Concurrent edit"
		_, err := memory.UpdateExperience(ctx, edit)
		results <- mutationResult{err: err}
	}()
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, store.ErrConflict) {
		t.Fatalf("only one mutation may succeed, got %+v and %+v", winner, loser)
	}
	saved, err := NewAgentMemoryV2Service(nil, nil, path).GetExperience(ctx, draft.ID)
	if err != nil || saved.Revision != 3 || (saved.Status == store.ExperienceStatusPublished) != winner.published {
		t.Fatalf("saved record = (%+v, %v), winner = %+v", saved, err, winner)
	}
}
