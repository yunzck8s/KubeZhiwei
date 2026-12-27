package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type memTreeRepo struct {
	mu          sync.Mutex
	states      map[string]*store.AgentSessionBranchState
	checkpoints map[string][]*store.AgentWorkspaceCheckpointRecord
}

func newMemTreeRepo() *memTreeRepo {
	return &memTreeRepo{
		states:      make(map[string]*store.AgentSessionBranchState),
		checkpoints: make(map[string][]*store.AgentWorkspaceCheckpointRecord),
	}
}

func (m *memTreeRepo) GetSessionBranchState(_ context.Context, sessionID string) (*store.AgentSessionBranchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[sessionID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *st
	return &cp, nil
}

func (m *memTreeRepo) SwitchSessionBranchCAS(_ context.Context, sessionID, expectedLeaf string, expectedRevision int64, targetLeaf string) (*store.AgentSessionBranchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[sessionID]
	if !ok {
		st = &store.AgentSessionBranchState{SessionID: sessionID, ActiveLeafEntryID: "", BranchRevision: 1, Branched: false}
		m.states[sessionID] = st
	}
	if st.BranchRevision != expectedRevision || st.ActiveLeafEntryID != expectedLeaf {
		return nil, store.ErrBranchConflict
	}
	st.ActiveLeafEntryID = targetLeaf
	st.BranchRevision++
	st.Branched = true
	cp := *st
	return &cp, nil
}

func (m *memTreeRepo) CreateCheckpoint(_ context.Context, rec *store.AgentWorkspaceCheckpointRecord) (*store.AgentWorkspaceCheckpointRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneCheckpointRecord(*rec)
	m.checkpoints[cp.SessionID] = append([]*store.AgentWorkspaceCheckpointRecord{&cp}, m.checkpoints[cp.SessionID]...)
	out := cloneCheckpointRecord(cp)
	return &out, nil
}

func (m *memTreeRepo) GetCheckpoint(_ context.Context, sessionID, checkpointID string) (*store.AgentWorkspaceCheckpointRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.checkpoints[sessionID] {
		if r.CheckpointID == checkpointID {
			out := cloneCheckpointRecord(*r)
			return &out, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *memTreeRepo) ListCheckpointsBySession(_ context.Context, sessionID string, limit int) ([]store.AgentWorkspaceCheckpointRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.checkpoints[sessionID]
	out := make([]store.AgentWorkspaceCheckpointRecord, 0, len(list))
	for _, r := range list {
		out = append(out, cloneCheckpointRecord(*r))
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *memTreeRepo) PruneCheckpoints(_ context.Context, sessionID string, maxCount int, maxBytes int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.checkpoints[sessionID]
	var kept []*store.AgentWorkspaceCheckpointRecord
	var evicted []string
	var keptBytes int64
	for _, it := range list {
		if len(kept) == 0 {
			kept = append(kept, it)
			keptBytes += it.TotalBytes
			continue
		}
		if len(kept) >= maxCount || keptBytes+it.TotalBytes > maxBytes {
			evicted = append(evicted, it.CheckpointID)
			continue
		}
		kept = append(kept, it)
		keptBytes += it.TotalBytes
	}
	m.checkpoints[sessionID] = kept
	return evicted, nil
}

func testPrincipal(id, username string, cluster string) *store.Principal {
	return &store.Principal{
		User: store.UserSummary{ID: id, Username: username, Status: "active"},
		ClusterGrants: map[string]*store.ClusterGrant{
			cluster: {ClusterPermissions: []string{"agent.chat", "pod.read", "pod.write"}},
		},
	}
}

func newTestSessionStore(t *testing.T) *AgentSessionStore {
	t.Helper()
	ss, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

func seedPiSession(ss *AgentSessionStore, owner, sdkID, cluster string) *AgentSession {
	sess := ss.CreateWithMeta(owner, "pi test", "", cluster, "default", "", "prov", "Prov", "model", "")
	ss.mu.Lock()
	ss.sessions[sess.ID].SdkSessionID = sdkID
	cp := *ss.sessions[sess.ID]
	ss.mu.Unlock()
	return &cp
}

func TestSessionTreeBranchingRules(t *testing.T) {
	ctx := context.Background()
	ss := newTestSessionStore(t)
	entries := store.NewFileAgentSessionEntriesRepo(filepath.Join(t.TempDir(), "entries"))
	treeRepo := newMemTreeRepo()
	svc := NewAgentSessionTreeService(treeRepo, ss, entries)
	alice := testPrincipal("u-alice", "alice", "c1")
	bob := testPrincipal("u-bob", "bob", "c1")

	// 1. Reject system session & legacy Claude session
	sysSess := ss.CreateWithMeta("system:investigate", "alert", AgentSessionKindInvestigate, "c1", "", "", "", "", "", "")
	if _, err := svc.GetSessionTree(ctx, sysSess, alice); !errors.Is(err, ErrSystemSessionUseFork) {
		t.Fatalf("expected ErrSystemSessionUseFork, got %v", err)
	}
	legacySess := seedPiSession(ss, "u-alice", "claude-uuid-123", "c1")
	if _, err := svc.GetSessionTree(ctx, legacySess, alice); !errors.Is(err, ErrLegacySessionReadonly) {
		t.Fatalf("expected ErrLegacySessionReadonly, got %v", err)
	}

	// 2. Seed Pi session with parallel tool call batch (c1, c2) answered by r1 then r2
	piSess := seedPiSession(ss, "u-alice", "pi:src-1", "c1")
	if err := entries.AppendEntries(ctx, piSess.SdkSessionID, "u-alice", []store.AgentSessionEntry{
		{EntryID: "e1", ParentID: "", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","turn_id":"t1","text":"hi"}`)},
		{EntryID: "e2", ParentID: "e1", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","turn_id":"t1","tool_calls":[{"id":"c1"},{"id":"c2"}]}`)},
		{EntryID: "e3", ParentID: "e2", Seq: 3, EntryType: "message", Payload: json.RawMessage(`{"role":"tool","turn_id":"t1","tool_call_id":"c1","content":"ok1"}`)},
		{EntryID: "e4", ParentID: "e3", Seq: 4, EntryType: "message", Payload: json.RawMessage(`{"role":"tool","turn_id":"t1","tool_call_id":"c2","content":"ok2"}`)},
		{EntryID: "e5", ParentID: "e4", Seq: 5, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","turn_id":"t1","text":"done"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	treeRepo.states[piSess.ID] = &store.AgentSessionBranchState{SessionID: piSess.ID, ActiveLeafEntryID: "e5", BranchRevision: 1, Branched: false}

	// Owner isolation
	if _, err := svc.GetSessionTree(ctx, piSess, bob); !errors.Is(err, store.ErrSessionEntryOwnerMismatch) {
		t.Fatalf("expected owner mismatch for bob, got %v", err)
	}

	// GET tree
	tree, err := svc.GetSessionTree(ctx, piSess, alice)
	if err != nil {
		t.Fatalf("GetSessionTree failed: %v", err)
	}
	if len(tree.Nodes) != 5 || tree.ActiveLeafEntryID != "e5" || tree.BranchRevision != 1 || len(tree.ActiveAncestorIDs) != 5 {
		t.Fatalf("unexpected tree response: %+v", tree)
	}

	// Reject splitting tool batch at e2 or e3
	if _, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "fork", EntryID: "e2"}); !errors.Is(err, ErrBranchToolBatchSplit) {
		t.Fatalf("expected tool_batch_split at e2, got %v", err)
	}
	if _, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "fork", EntryID: "e3"}); !errors.Is(err, ErrBranchToolBatchSplit) {
		t.Fatalf("expected tool_batch_split at e3, got %v", err)
	}

	// mode=fork at e4 succeeds, creates new pi:<uuid> session, remaps IDs & keeps original untouched
	forkAny, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "fork", EntryID: "e4"})
	if err != nil {
		t.Fatalf("fork failed: %v", err)
	}
	forkResp := forkAny.(*SessionBranchForkResponse)
	if !strings.HasPrefix(forkResp.SdkSessionID, "pi:") || forkResp.SdkSessionID == piSess.SdkSessionID {
		t.Fatalf("expected new pi: sdk session id, got %q", forkResp.SdkSessionID)
	}
	if forkResp.CopiedEntries != 4 || forkResp.Session.ForkedFromSessionID != piSess.ID || forkResp.NewSessionID != forkResp.Session.ID || forkResp.NewSessionID == "" {
		t.Fatalf("unexpected fork resp: %+v", forkResp)
	}
	copied, err := entries.ListEntries(ctx, forkResp.SdkSessionID, "u-alice")
	if err != nil || len(copied) != 4 || copied[0].EntryID == "e1" || copied[1].ParentID != copied[0].EntryID || copied[3].Seq != 4 {
		t.Fatalf("unexpected copied entries: %+v err=%v", copied, err)
	}

	// mode=switch rejects active turn
	savedTurns := Turns
	broker := newAgentTurnBroker(nil, nil)
	broker.turns[piSess.ID] = &LiveTurn{sessionID: piSess.ID, done: false}
	Turns = broker
	rev1 := int64(1)
	if _, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "e4", ExpectedLeaf: "e5", Revision: &rev1}); !errors.Is(err, ErrBranchTurnActive) {
		Turns = savedTurns
		t.Fatalf("expected turn_active, got %v", err)
	}
	// Completed turn sitting in replay buffer must NOT block switch
	broker.turns[piSess.ID] = &LiveTurn{sessionID: piSess.ID, done: true}
	if _, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "e4", ExpectedLeaf: "wrong", Revision: &rev1}); !errors.Is(err, ErrBranchConflict) {
		Turns = savedTurns
		t.Fatalf("expected completed turn not to block switch (want branch_conflict), got %v", err)
	}
	Turns = savedTurns

	// mode=switch rejects standalone (nil repo)
	standaloneSvc := NewAgentSessionTreeService(nil, ss, entries)
	if _, err := standaloneSvc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "e4", ExpectedLeaf: "e5", Revision: &rev1}); !errors.Is(err, ErrBranchSwitchRequiresPG) {
		t.Fatalf("expected switch_requires_pg, got %v", err)
	}

	// mode=switch CAS conflict
	if _, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "e4", ExpectedLeaf: "wrong", Revision: &rev1}); !errors.Is(err, ErrBranchConflict) {
		t.Fatalf("expected branch_conflict, got %v", err)
	}

	// mode=switch success
	swAny, err := svc.BranchSession(ctx, piSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "e4", ExpectedLeaf: "e5", Revision: &rev1})
	if err != nil {
		t.Fatalf("switch failed: %v", err)
	}
	swResp := swAny.(*SessionBranchSwitchResponse)
	if swResp.ActiveLeafEntryID != "e4" || swResp.BranchRevision != 2 || !swResp.Branched {
		t.Fatalf("unexpected switch resp: %+v", swResp)
	}

	// First switch on a brand-new linear Pi session (DB active_leaf_entry_id == "" / NULL)
	linearSess := seedPiSession(ss, "u-alice", "pi:linear-1", "c1")
	if err := entries.AppendEntries(ctx, linearSess.SdkSessionID, "u-alice", []store.AgentSessionEntry{
		{EntryID: "l1", ParentID: "", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","text":"one"}`)},
		{EntryID: "l2", ParentID: "l1", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","text":"two"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	treeRepo.states[linearSess.ID] = &store.AgentSessionBranchState{SessionID: linearSess.ID, ActiveLeafEntryID: "", BranchRevision: 1, Branched: false}
	linTree, err := svc.GetSessionTree(ctx, linearSess, alice)
	if err != nil || linTree.ActiveLeafEntryID != "l2" {
		t.Fatalf("expected synthesized leaf l2, got %+v err=%v", linTree, err)
	}
	// Wrong expected_leaf must still 409 branch_conflict
	if _, err := svc.BranchSession(ctx, linearSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "l1", ExpectedLeaf: "l1", Revision: &rev1}); !errors.Is(err, ErrBranchConflict) {
		t.Fatalf("expected branch_conflict for mismatched expected_leaf on linear session, got %v", err)
	}
	// Passing synthesized leaf l2 succeeds and advances revision to 2
	linSwAny, err := svc.BranchSession(ctx, linearSess, alice, SessionBranchRequest{Mode: "switch", EntryID: "l1", ExpectedLeaf: linTree.ActiveLeafEntryID, Revision: &rev1})
	if err != nil {
		t.Fatalf("first switch with synthesized leaf failed: %v", err)
	}
	linSw := linSwAny.(*SessionBranchSwitchResponse)
	if linSw.ActiveLeafEntryID != "l1" || linSw.BranchRevision != 2 || !linSw.Branched {
		t.Fatalf("unexpected linear first switch resp: %+v", linSw)
	}

	// Cycle detection
	cycSess := seedPiSession(ss, "u-alice", "pi:cyc-1", "c1")
	_ = entries.AppendEntries(ctx, cycSess.SdkSessionID, "u-alice", []store.AgentSessionEntry{
		{EntryID: "a", ParentID: "b", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user"}`)},
		{EntryID: "b", ParentID: "a", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant"}`)},
	})
	if _, err := svc.BranchSession(ctx, cycSess, alice, SessionBranchRequest{Mode: "fork", EntryID: "b"}); !errors.Is(err, ErrBranchValidation) {
		t.Fatalf("expected cycle validation error, got %v", err)
	}
}

func TestWorkspaceCheckpointsRetentionDiffAndRestore(t *testing.T) {
	ctx := context.Background()
	ss := newTestSessionStore(t)
	sess := seedPiSession(ss, "u-alice", "pi:ck-1", "c1")
	repo := newMemTreeRepo()

	var restoreSawPreSnapshot atomic.Bool
	var sawSnapshotPath, sawDiffPath, sawRestorePath atomic.Bool
	var sawSnapshotUser, sawDiffUser, sawRestoreUser atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		hasOwner := body["user_id"] == "u-alice" && body["owner_user_id"] == "u-alice"
		switch {
		case strings.HasSuffix(r.URL.Path, "/checkpoints/snapshot"):
			sawSnapshotPath.Store(true)
			sawSnapshotUser.Store(hasOwner)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"checkpoint_id":"ck-snap","partial":true,"skipped":[{"path":"node_modules","reason":"excluded"}],"manifest":[{"path":"deploy.yaml","sha256":"s1","size_bytes":10}],"total_bytes":10}`))
		case strings.HasSuffix(r.URL.Path, "/checkpoints/diff"):
			sawDiffPath.Store(true)
			sawDiffUser.Store(hasOwner)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"files":[{"path":"deploy.yaml","diff":"+api_key=sk-1234567890abcdef"},{"path":".env","diff":"DB_PASS=secret123"}],"expected_hashes":{"deploy.yaml":"s1"},"partial":true,"skipped":[{"path":"big.bin","reason":"size_limit"}]}`))
		case strings.HasSuffix(r.URL.Path, "/checkpoints/restore"):
			sawRestorePath.Store(true)
			sawRestoreUser.Store(hasOwner)
			if v, ok := body["take_pre_restore_snapshot"].(bool); ok && v {
				restoreSawPreSnapshot.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"restored":["deploy.yaml"],"protection_checkpoint_id":"ck-prot-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	svc := NewAgentCheckpointService(repo, ss, &config.AgentConfig{SidecarURL: ts.URL, SidecarToken: "tok"})

	// Cross-tenant internal registration rejected
	if _, err := svc.RegisterInternalCheckpoint(ctx, CheckpointInternalRequest{SessionID: sess.ID, OwnerUserID: "u-bob", TotalBytes: 10}); !errors.Is(err, store.ErrSessionEntryOwnerMismatch) {
		t.Fatalf("expected owner mismatch, got %v", err)
	}
	// Single checkpoint over 256 MiB rejected
	if _, err := svc.RegisterInternalCheckpoint(ctx, CheckpointInternalRequest{SessionID: sess.ID, OwnerUserID: "u-alice", TotalBytes: MaxSessionCheckpointBytes + 1}); !errors.Is(err, ErrCheckpointQuotaExceeded) {
		t.Fatalf("expected quota exceeded, got %v", err)
	}

	// Explicit snapshot calls /checkpoints/snapshot and stores structured skipped[]
	snapCk, err := svc.CreateCheckpoint(ctx, sess, "u-alice", CheckpointCreateRequest{SourceTool: "manual"})
	if err != nil || !sawSnapshotPath.Load() || !snapCk.Partial || !strings.Contains(string(snapCk.SkippedJSON), "node_modules") {
		t.Fatalf("CreateCheckpoint snapshot failed: ck=%+v err=%v sawPath=%v", snapCk, err, sawSnapshotPath.Load())
	}

	// Register 32 checkpoints -> pruned to 30
	var lastID string
	for i := 0; i < 32; i++ {
		res, err := svc.RegisterInternalCheckpoint(ctx, CheckpointInternalRequest{
			SessionID: sess.ID, OwnerUserID: "u-alice", SourceTool: "write", TotalBytes: 1024,
			Skipped: json.RawMessage(`[{"path":".cache","reason":"excluded"}]`),
		})
		if err != nil {
			t.Fatalf("register %d failed: %v", i, err)
		}
		lastID = res.Checkpoint.CheckpointID
	}
	items, err := svc.ListCheckpoints(ctx, sess.ID, 50)
	if err != nil || len(items) != MaxSessionCheckpoints {
		t.Fatalf("expected %d retained checkpoints, got %d err=%v", MaxSessionCheckpoints, len(items), err)
	}

	// Diff redacts sensitive paths & credential patterns, and forwards expected_hashes/skipped/partial
	diffResp, err := svc.DiffCheckpoint(ctx, sess, lastID, CheckpointDiffRequest{})
	if err != nil {
		t.Fatalf("DiffCheckpoint failed: %v", err)
	}
	if !sawDiffPath.Load() || !diffResp.Redacted || !diffResp.Partial || diffResp.ExpectedHashes["deploy.yaml"] != "s1" ||
		!strings.Contains(string(diffResp.Skipped), "big.bin") ||
		!strings.Contains(diffResp.Files[0]["diff"].(string), "[REDACTED]") ||
		!strings.Contains(diffResp.Files[1]["diff"].(string), "sensitive file path") {
		t.Fatalf("expected redacted diff with forwarded fields, got %+v", diffResp)
	}

	// Restore validation guards
	if _, err := svc.RestoreCheckpoint(ctx, sess, lastID, CheckpointRestoreRequest{Confirm: false, ExpectedHashes: map[string]string{"deploy.yaml": "abc"}}); !errors.Is(err, ErrCheckpointConfirmRequired) {
		t.Fatalf("expected confirm_required, got %v", err)
	}
	if _, err := svc.RestoreCheckpoint(ctx, sess, lastID, CheckpointRestoreRequest{Confirm: true}); !errors.Is(err, ErrCheckpointExpectedHashesRequired) {
		t.Fatalf("expected expected_hashes_required, got %v", err)
	}

	// Restore success records protection_checkpoint_id & flags external ops not rolled back
	restResp, err := svc.RestoreCheckpoint(ctx, sess, lastID, CheckpointRestoreRequest{Confirm: true, ExpectedHashes: map[string]string{"deploy.yaml": "abc"}})
	if err != nil {
		t.Fatalf("RestoreCheckpoint failed: %v", err)
	}
	if !sawRestorePath.Load() || !restoreSawPreSnapshot.Load() || !restResp.ExternalOpsNotRolledBack ||
		!sawSnapshotUser.Load() || !sawDiffUser.Load() || !sawRestoreUser.Load() ||
		len(restResp.RestoredPaths) != 1 || restResp.RestoredPaths[0] != "deploy.yaml" ||
		restResp.PreRestoreCheckpoint == nil || restResp.PreRestoreCheckpoint.CheckpointID != "ck-prot-1" {
		t.Fatalf("unexpected restore response or missing user_id/owner_user_id (snap=%v diff=%v restore=%v): %+v",
			sawSnapshotUser.Load(), sawDiffUser.Load(), sawRestoreUser.Load(), restResp)
	}
}

func TestBoundedWatchLifecycleAndSecurity(t *testing.T) {
	ctx := context.Background()
	ss := newTestSessionStore(t)
	sess := seedPiSession(ss, "u-alice", "pi:wt-1", "c1")
	alice := testPrincipal("u-alice", "alice", "c1")
	bob := testPrincipal("u-bob", "bob", "c1")

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	curNow := now
	isLeader := false
	turnBusy := false
	livePrincipal := alice

	svc := NewAgentWatchService(nil, ss, nil)
	svc.nowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return curNow }
	svc.isLeaderFn = func() bool { mu.Lock(); defer mu.Unlock(); return isLeader }
	svc.isTurnBusyFn = func(string) bool { mu.Lock(); defer mu.Unlock(); return turnBusy }
	svc.resolvePrincipalFn = func(context.Context, string) (*store.Principal, error) {
		mu.Lock()
		defer mu.Unlock()
		return livePrincipal, nil
	}
	var executedScope *AgentExecutionScope
	var execCount int
	svc.roundExecFn = func(_ context.Context, _ *store.AgentSessionWatchRecord, _ *AgentSession, _ *store.Principal, scope *AgentExecutionScope, _ int) WatchRoundOutcome {
		mu.Lock()
		executedScope = scope
		execCount++
		mu.Unlock()
		return WatchRoundOutcome{Summary: "pods healthy", CostUSD: 0.4, StopMet: false}
	}

	// Creator-only and validation caps
	if _, err := svc.CreateWatch(ctx, sess, bob, WatchCreateRequest{Prompt: "hi"}); !errors.Is(err, ErrWatchForbidden) {
		t.Fatalf("expected ErrWatchForbidden for bob, got %v", err)
	}
	if _, err := svc.CreateWatch(ctx, sess, alice, WatchCreateRequest{Prompt: "hi", IntervalSec: 5}); !errors.Is(err, ErrWatchValidation) {
		t.Fatalf("expected ErrWatchValidation for too-short interval, got %v", err)
	}
	if _, err := svc.CreateWatch(ctx, sess, alice, WatchCreateRequest{Prompt: "hi", MaxRounds: 99}); !errors.Is(err, ErrWatchValidation) {
		t.Fatalf("expected ErrWatchValidation for max_rounds > 20, got %v", err)
	}

	// Create with defaults + budget cap 0.7
	w, err := svc.CreateWatch(ctx, sess, alice, WatchCreateRequest{Prompt: "watch pod restarts", MaxCostUSD: 0.7})
	if err != nil {
		t.Fatalf("CreateWatch failed: %v", err)
	}
	if w.IntervalSec != DefaultWatchIntervalSec || w.MaxRounds != DefaultWatchMaxRounds {
		t.Fatalf("unexpected defaults: %+v", w)
	}

	// Non-leader follower does not run
	mu.Lock()
	curNow = now.Add(130 * time.Second)
	isLeader = false
	mu.Unlock()
	svc.Tick(ctx)
	if execCount != 0 {
		t.Fatalf("follower should not execute watch, count=%d", execCount)
	}

	// Leader with busy turn records skipped_busy without backlog catch-up
	mu.Lock()
	isLeader = true
	turnBusy = true
	mu.Unlock()
	svc.Tick(ctx)
	list, _ := svc.ListWatches(ctx, sess, alice, 10)
	if len(list[0].Rounds) != 1 || list[0].Rounds[0].Status != store.WatchRoundSkippedBusy || list[0].CompletedRounds != 0 {
		t.Fatalf("expected skipped_busy round without incrementing completed_rounds, got %+v", list[0])
	}

	// Leader executes round 1 with strictly read-only scope (no system:schedule, no write/remediate/notify)
	mu.Lock()
	turnBusy = false
	curNow = curNow.Add(130 * time.Second)
	mu.Unlock()
	svc.Tick(ctx)
	if execCount != 1 || executedScope == nil || executedScope.SystemKind != "" || executedScope.AllowPlatformShell || executedScope.AllowMemoryWrite {
		t.Fatalf("expected read-only non-system scope, got exec=%d scope=%+v", execCount, executedScope)
	}
	for _, tool := range executedScope.AllowedMCPTools {
		if !isWatchAllowedReadOnlyTool(tool) {
			t.Fatalf("non-allowlisted tool %q leaked into /watch read-only scope", tool)
		}
	}

	// SuperAdmin watch scope must strictly exclude mutating, proposing, host exec/probe, notify, k8s_*, and remediate_* tools
	superAdmin := &store.Principal{User: store.UserSummary{ID: "u-root", Username: "root", Status: "active"}, IsSuperAdmin: true}
	saScope := BuildWatchReadOnlyScope(superAdmin, sess, "wt-sa", 1)
	if saScope.IsSuperAdmin || saScope.SystemKind != "" || saScope.AllowPlatformShell || saScope.AllowMemoryWrite {
		t.Fatalf("unexpected privileged flags on SuperAdmin watch scope: %+v", saScope)
	}
	for _, tool := range saScope.AllowedMCPTools {
		base := strings.TrimPrefix(tool, mcpToolPrefix)
		switch base {
		case "propose_troubleshooting_experience", "personal_memory_write", "personal_memory_delete",
			"send_wecom_notification", "list_wecom_targets", "host_exec", "host_file_read", "probe_host":
			t.Fatalf("forbidden tool %q leaked into SuperAdmin /watch scope", tool)
		}
		if strings.HasPrefix(base, "k8s_") || strings.HasPrefix(base, "remediate_") {
			t.Fatalf("write/remediate tool %q leaked into SuperAdmin /watch scope", tool)
		}
	}

	// SSE parser handles message_delta (excluding subagent parent_id) and done{total_cost_usd}
	var sb strings.Builder
	var parsedCost float64
	parseWatchRoundSSE("message_delta", json.RawMessage(`{"text":"main ok"}`), &sb, &parsedCost)
	parseWatchRoundSSE("message_delta", json.RawMessage(`{"text":"subagent noise","parent_id":"sub-1"}`), &sb, &parsedCost)
	parseWatchRoundSSE("done", json.RawMessage(`{"total_cost_usd":0.33}`), &sb, &parsedCost)
	if sb.String() != "main ok" || parsedCost != 0.33 {
		t.Fatalf("parseWatchRoundSSE = (%q, %v), want (%q, 0.33)", sb.String(), parsedCost, "main ok")
	}

	// Round 2 hits budget cap 0.7 (0.4 + 0.4 = 0.8 >= 0.7) -> stopped_budget
	mu.Lock()
	curNow = curNow.Add(130 * time.Second)
	mu.Unlock()
	svc.Tick(ctx)
	list, _ = svc.ListWatches(ctx, sess, alice, 10)
	if list[0].Status != store.WatchStatusStoppedBudget || list[0].CompletedRounds != 2 || list[0].SpentCostUSD < 0.79 {
		t.Fatalf("expected stopped_budget after 2 rounds, got %+v", list[0])
	}

	// Revoked principal stops active watch immediately
	w2, err := svc.CreateWatch(ctx, sess, alice, WatchCreateRequest{Prompt: "watch cpu"})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	livePrincipal = &store.Principal{User: store.UserSummary{ID: "u-alice", Status: "disabled"}}
	curNow = curNow.Add(130 * time.Second)
	mu.Unlock()
	svc.Tick(ctx)
	gotW2, _ := svc.getWatchRecord(ctx, w2.WatchID)
	if gotW2.Status != store.WatchStatusStoppedRevoked {
		t.Fatalf("expected stopped_revoked for disabled user, got %+v", gotW2)
	}

	// Idempotent cancel propagates to in-flight round
	mu.Lock()
	livePrincipal = alice
	mu.Unlock()
	w3, err := svc.CreateWatch(ctx, sess, alice, WatchCreateRequest{Prompt: "watch slow"})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	cancelled := make(chan struct{})
	svc.roundExecFn = func(rctx context.Context, _ *store.AgentSessionWatchRecord, _ *AgentSession, _ *store.Principal, _ *AgentExecutionScope, _ int) WatchRoundOutcome {
		close(started)
		<-rctx.Done()
		close(cancelled)
		return WatchRoundOutcome{Err: rctx.Err()}
	}
	mu.Lock()
	curNow = curNow.Add(130 * time.Second)
	mu.Unlock()
	done := make(chan struct{})
	go func() {
		svc.Tick(ctx)
		close(done)
	}()
	<-started
	c1, err := svc.CancelWatch(ctx, sess, alice, w3.WatchID)
	if err != nil || c1.Status != store.WatchStatusCancelled {
		t.Fatalf("CancelWatch = (%+v, %v)", c1, err)
	}
	c2, err := svc.CancelWatch(ctx, sess, alice, w3.WatchID)
	if err != nil || c2.Status != store.WatchStatusCancelled {
		t.Fatalf("idempotent CancelWatch failed: (%+v, %v)", c2, err)
	}
	<-cancelled
	<-done
}

func TestP3SlashCommandsExposedAndHandled(t *testing.T) {
	ctx := context.Background()
	ss := newTestSessionStore(t)
	sess := seedPiSession(ss, "u-alice", "pi:cmd-1", "c1")
	alice := testPrincipal("u-alice", "alice", "c1")
	entries := store.NewFileAgentSessionEntriesRepo(filepath.Join(t.TempDir(), "entries"))
	_ = entries.AppendEntries(ctx, sess.SdkSessionID, "u-alice", []store.AgentSessionEntry{
		{EntryID: "e1", ParentID: "", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","text":"hello"}`)},
	})

	agent := &AgentService{
		Sessions:    ss,
		SessionTree: NewAgentSessionTreeService(nil, ss, entries),
		Checkpoints: NewAgentCheckpointService(nil, ss, &config.AgentConfig{}),
		Watches:     NewAgentWatchService(nil, ss, nil),
	}
	caps, err := agent.SessionCapabilities(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, sc := range caps.SlashCommands {
		if sc.Available {
			seen[sc.Name] = true
		}
	}
	for _, want := range []string{"/tree", "/checkpoint", "/rewind", "/watch"} {
		if !seen[want] {
			t.Fatalf("expected slash command %s to be available", want)
		}
		resp, err := agent.ExecuteSessionCommand(ctx, sess, alice, AgentSessionCommandRequest{Command: want})
		if err != nil || resp.HandledBy != "go" {
			t.Fatalf("command %s failed: resp=%+v err=%v", want, resp, err)
		}
	}
}

type watchReplicaRepo struct {
	store.AgentWatchRepository
	record    store.AgentSessionWatchRecord
	cancelled atomic.Bool
	result    store.WatchRoundSettlement
	failure   error
}

func (r *watchReplicaRepo) ListDueWatches(context.Context, time.Time, int) ([]store.AgentSessionWatchRecord, error) {
	return []store.AgentSessionWatchRecord{r.record}, nil
}
func (r *watchReplicaRepo) GetWatch(context.Context, string) (*store.AgentSessionWatchRecord, error) {
	w := r.record
	if r.cancelled.Load() {
		w.Status = store.WatchStatusCancelled
	}
	return &w, nil
}
func (r *watchReplicaRepo) CancelWatch(ctx context.Context, id, uid, reason string, now time.Time) (*store.AgentSessionWatchRecord, error) {
	r.cancelled.Store(true)
	return r.GetWatch(ctx, id)
}
func (r *watchReplicaRepo) ClaimWatchRound(context.Context, string, int, string, time.Time, time.Time) (bool, error) {
	return true, nil
}
func (r *watchReplicaRepo) SettleWatchRound(ctx context.Context, result store.WatchRoundSettlement) error {
	r.result = result
	return errors.Join(ctx.Err(), r.failure)
}

func TestWatchRemoteCancelAndLeaderDrain(t *testing.T) {
	for _, remote := range []bool{true, false} {
		ss := newTestSessionStore(t)
		sess := seedPiSession(ss, "u-alice", "pi:watch-ha", "c1")
		alice := testPrincipal("u-alice", "alice", "c1")
		now := time.Now().UTC()
		repo := &watchReplicaRepo{failure: errors.New("settlement failed"), record: store.AgentSessionWatchRecord{WatchID: "w1", SessionID: sess.ID, OwnerUserID: "u-alice", Status: store.WatchStatusActive, Cluster: "c1", MaxRounds: 5, NextRunAt: now, CreatedAt: now.Add(-120 * time.Second), ExpiresAt: now.Add(time.Hour)}}
		svc := NewAgentWatchService(repo, ss, nil)
		svc.isLeaderFn = func() bool { return true }
		svc.isTurnBusyFn = func(string) bool { return false }
		svc.resolvePrincipalFn = func(context.Context, string) (*store.Principal, error) { return alice, nil }
		started := make(chan struct{})
		svc.roundExecFn = func(ctx context.Context, _ *store.AgentSessionWatchRecord, _ *AgentSession, _ *store.Principal, _ *AgentExecutionScope, _ int) WatchRoundOutcome {
			close(started)
			<-ctx.Done()
			return WatchRoundOutcome{Err: ctx.Err(), CostUSD: 0.1}
		}
		term := &haLeaderTerm{}
		ctx, _ := term.start(t.Context())
		done := make(chan error, 1)
		term.goWorker(ctx, func(ctx context.Context) { done <- svc.Tick(ctx) })
		close(term.startDone)
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("watch not started")
		}
		if remote {
			other := NewAgentWatchService(repo, ss, nil)
			if _, err := other.CancelWatch(t.Context(), sess, alice, "w1"); err != nil {
				t.Fatal(err)
			}
		} else {
			term.beginDrain()
		}
		select {
		case err := <-done:
			if !errors.Is(err, repo.failure) || repo.result.RoundStatus != store.WatchRoundCancelled || repo.result.CostUSD != 0.1 {
				t.Fatalf("unexpected settlement %+v, err %v", repo.result, err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("inflight watch not cancelled")
		}
		<-term.beginDrain()
	}
}
