package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// 模拟一次预算只能完成 30 个会话，最后一个提炼中断。换副本后应优先处理未完成项，
// 不能因前一个会话刚发生更新或列表顺序改变而重新从头开始。
func TestDreamProgressResumesAcrossReplicas(t *testing.T) {
	mr := miniredis.RunT(t)
	rs := store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), time.Second)
	t.Cleanup(func() { _ = rs.Close() })
	var sessions []DreamSessionCandidate
	newWorker := func() *AgentMemoryDreamWorker {
		w := NewAgentMemoryDreamWorker(nil, nil, nil, NewAgentMemoryInboxService(nil, nil), rs)
		for _, s := range sessions {
			allowSystemDream(w, s.SessionID)
		}
		return w
	}
	newRun := func() *store.AgentMemoryDreamRunRecord {
		return &store.AgentMemoryDreamRunRecord{Scope: store.DreamScopeSystem}
	}
	for i := 0; i < 31; i++ {
		sessions = append(sessions, DreamSessionCandidate{Kind: AgentSessionKindInvestigate, SessionID: fmt.Sprintf("private-session-%d", i), OwnerUserID: "alice", Title: "private-title", SummaryText: "first summary"})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var first []string
	err := newWorker().scanDreamSessions(ctx, newRun(), sessions, false, func(sess DreamSessionCandidate) (bool, error) {
		first = append(first, sess.SessionID)
		if len(first) == 31 {
			cancel()
		}
		return true, nil
	})
	if !errors.Is(err, context.Canceled) || len(first) != 31 {
		t.Fatalf("first run processed %d, err=%v", len(first), err)
	}
	if got := len(mr.Keys()); got != 31 {
		t.Fatalf("expected one cursor and 30 completed sessions, got %d keys", got)
	}
	for _, k := range mr.Keys() {
		value, err := mr.Get(k)
		if err != nil || mr.TTL(k) != dreamProgressTTL || strings.Contains(k+value, "private-") || strings.Contains(k+value, "alice") {
			t.Fatal("progress must expire and omit identifiers and content")
		}
	}
	slices.Reverse(sessions)
	for i := range sessions {
		if sessions[i].SessionID == first[0] {
			sessions[i].SummaryText = "new summary"
		}
	}
	var again []string
	visit := func(sess DreamSessionCandidate) (bool, error) {
		again = append(again, sess.SessionID)
		return true, nil
	}
	second := newRun()
	if err := newWorker().scanDreamSessions(t.Context(), second, sessions, false, visit); err != nil || !slices.Equal(again, []string{first[30], first[0]}) || second.DedupedCount != 29 {
		t.Fatalf("resume visited %v, deduped %d, err=%v", again, second.DedupedCount, err)
	}
	mr.FastForward(dreamProgressTTL + time.Second)
	again = nil
	if err := newWorker().scanDreamSessions(t.Context(), newRun(), sessions, false, visit); err != nil || len(again) != 31 {
		t.Fatalf("expired cache processed %d, err=%v", len(again), err)
	}
}

func TestDreamProgressResumesAfterUnchangedPrefix(t *testing.T) {
	mr := miniredis.RunT(t)
	rs := store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), time.Second)
	t.Cleanup(func() { _ = rs.Close() })
	worker := func() *AgentMemoryDreamWorker {
		w := NewAgentMemoryDreamWorker(nil, nil, nil, nil, rs)
		allowSystemDream(w, "a", "b", "c", "d")
		return w
	}
	run := func() *store.AgentMemoryDreamRunRecord {
		return &store.AgentMemoryDreamRunRecord{Scope: store.DreamScopeSystem}
	}
	var sessions []DreamSessionCandidate
	for _, id := range []string{"a", "b", "c", "d"} {
		sessions = append(sessions, DreamSessionCandidate{Kind: AgentSessionKindInvestigate, SessionID: id, OwnerUserID: "alice", Title: "original"})
	}
	var order []string
	visit := func(sess DreamSessionCandidate) (bool, error) {
		order = append(order, sess.SessionID)
		return true, nil
	}
	if err := worker().scanDreamSessions(t.Context(), run(), sessions, false, visit); err != nil || len(order) != 4 {
		t.Fatalf("initial scan: %v, err=%v", order, err)
	}
	// 本轮只能读完两个已整理的会话，下一项变更必须在新副本的首个时间片内得到处理。
	next := order[2]
	for i := range sessions {
		if sessions[i].SessionID == next {
			sessions[i].Title = "changed"
		}
	}
	order = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := worker()
	second := run()
	w.isActiveSession = func(id string) bool {
		if second.ScannedSessions == 2 {
			cancel()
			return true
		}
		return false
	}
	if err := w.scanDreamSessions(ctx, second, sessions, false, visit); !errors.Is(err, context.Canceled) || second.DedupedCount != 2 || len(order) != 0 {
		t.Fatalf("expected cancellation after two hits, err=%v, run=%+v", err, second)
	}
	third := run()
	if err := worker().scanDreamSessions(t.Context(), third, sessions, false, func(sess DreamSessionCandidate) (bool, error) {
		if third.ScannedSessions != 1 || sess.SessionID != next {
			t.Fatalf("re-read prefix before changed session: %d, %s", third.ScannedSessions, sess.SessionID)
		}
		return visit(sess)
	}); err != nil || !slices.Equal(order, []string{next}) {
		t.Fatalf("expected only changed session, got %v, err=%v", order, err)
	}
}

func TestDreamPersonalDoesNotReadSessionsOrUseModel(t *testing.T) {
	var calls atomic.Int32
	server := memoryLLMFixture(t, `{"items":[]}`, func() { calls.Add(1) })
	agent, _, _, _, _ := setupMemoryV3TestAgent(t, server.URL)
	agent.Sessions.SetSidecarFS(nil)
	session := agent.Sessions.CreateWithOwner("owner", "Please prefer short reports", "", "prov-mock-platform", "mock", "mock-model-1", "low")
	worker := agent.DreamWorker
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate {
		t.Fatal("personal hygiene scanned session metadata")
		return nil
	}
	for _, force := range []bool{true, false} {
		result, err := worker.RunPersonalWithOptions(t.Context(), "owner", "", force)
		if err != nil || result.Status != store.DreamStatusSkipped || result.ProposedCount != 0 || result.ScannedSessions != 0 || calls.Load() != 0 {
			t.Fatalf("result=%+v, calls=%d, err=%v", result, calls.Load(), err)
		}
		if _, err := worker.RunPersonalWithOptions(t.Context(), "owner", session.ID, force); !errors.Is(err, store.ErrValidation) || calls.Load() != 0 {
			t.Fatalf("targeted personal run must be refused, calls=%d, err=%v", calls.Load(), err)
		}
	}
}

func allowSystemDream(w *AgentMemoryDreamWorker, ids ...string) {
	if w.agent == nil {
		w.agent = &AgentService{}
	}
	if w.agent.MemoryRecalls == nil {
		w.agent.MemoryRecalls = NewAgentTurnMemoryRecallService(nil)
	}
	s := w.agent.MemoryRecalls
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		s.ensureSessionBucketLocked(id)["allowed"] = &store.AgentTurnMemoryRecallRecord{
			SessionID: id, TurnID: "allowed", Policy: store.TurnMemoryPolicy{AllowConsolidation: true, PolicyRevision: 1},
		}
	}
}

func seedDueNote(t *testing.T, mem *AgentMemoryV2Service, uid string) {
	t.Helper()
	m := v4PersonalFixture()
	m.OperationID = "expired-fixture"
	m.Record.ExpiresAt = "2001-01-01T00:00:00Z"
	if _, err := mem.MutatePersonalMemory(t.Context(), uid, m); err != nil {
		t.Fatal(err)
	}
}
func TestDreamProgressRetriesFailedItemsAndSeparatesOwners(t *testing.T) {
	worker := NewAgentMemoryDreamWorker(nil, nil, nil, nil, nil)
	allowSystemDream(worker, "same")
	candidate := DreamSessionCandidate{Kind: AgentSessionKindInvestigate, SessionID: "same", OwnerUserID: "Alice", Title: "test", SummaryText: "memory preference"}
	scans := 0
	failed := errors.New("save failed")
	scan := func() error {
		run := &store.AgentMemoryDreamRunRecord{Scope: store.DreamScopeSystem}
		return worker.scanDreamSessions(t.Context(), run, []DreamSessionCandidate{candidate}, false, func(DreamSessionCandidate) (bool, error) {
			scans++
			if scans == 1 {
				return false, failed
			}
			return true, nil
		})
	}
	if err := scan(); !errors.Is(err, failed) {
		t.Fatalf("missing write failure: %v", err)
	}
	for _, owner := range []string{"Alice", "Alice", "alice"} {
		candidate.OwnerUserID = owner
		if err := scan(); err != nil {
			t.Fatal(err)
		}
	}
	if scans != 3 {
		t.Fatalf("expected retry, unchanged skip and distinct owner, got %d", scans)
	}
}

type singleCreateDreamRepo struct {
	store.AgentMemoryHybridRepository
}

func (*singleCreateDreamRepo) ExperienceContentHashExists(context.Context, string) (bool, error) {
	return false, nil
}
func (*singleCreateDreamRepo) ListExperienceGovernanceCandidates(context.Context, time.Time, int) ([]store.ExperienceHybridCandidate, error) {
	return []store.ExperienceHybridCandidate{}, nil
}
func (*singleCreateDreamRepo) UpdateExperienceLifecycle(context.Context, string, *time.Time, *float64, string) error {
	return errors.New("unexpected second lifecycle write")
}

func TestDreamSystemCreatesWithLifecycleOnce(t *testing.T) {
	var calls atomic.Int32
	server := memoryLLMFixture(t, `{"title":"Check backend pools","category":"database","symptoms":"timeouts","root_cause":"insufficient connections","resolution":"tune pool","confidence":0.87}`, func() { calls.Add(1) })
	agent, mem, _, inbox, _ := setupMemoryV3TestAgent(t, server.URL)
	agent.Sessions.SetSidecarFS(nil)
	hybrid := NewAgentMemoryHybridService(mem, &singleCreateDreamRepo{})
	worker := NewAgentMemoryDreamWorker(agent, mem, hybrid, inbox, nil)
	sess := agent.Sessions.CreateWithMeta("system:investigate", "Investigate database connection pool", AgentSessionKindInvestigate, "", "", "", "", "", "", "")
	if denied, err := worker.RunSystem(t.Context()); err != nil || denied.ScannedSessions != 0 || calls.Load() != 0 {
		t.Fatalf("unverified source: %+v %v", denied, err)
	}
	allowSystemDream(worker, sess.ID)
	run, err := worker.RunSystem(t.Context())
	if err != nil || run.ProposedCount != 1 || run.Status != store.DreamStatusSucceeded {
		t.Fatalf("create run=%+v, err=%v", run, err)
	}
	drafts, err := mem.SearchExperiencesFiltered(t.Context(), store.ExperienceListFilter{Status: store.ExperienceStatusDraft, Limit: 10})
	if err != nil || len(drafts) != 1 || drafts[0].Confidence != 0.87 || drafts[0].SourceKind != store.MemorySourceKindDream {
		t.Fatalf("drafts=%+v, err=%v", drafts, err)
	}
	run, err = worker.RunSystem(t.Context())
	if err != nil || run.DedupedCount != 1 || run.ProposedCount != 0 || calls.Load() != 1 {
		t.Fatalf("repeated system dream run=%+v, calls=%d, err=%v", run, calls.Load(), err)
	}
}
