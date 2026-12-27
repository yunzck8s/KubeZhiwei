package service

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"go.opentelemetry.io/otel/trace"
)

func TestTurnTraceParent(t *testing.T) {
	ctx := context.Background()
	parent := newTurnTraceparent(ctx, "t1")
	if !regexp.MustCompile("^00-[a-f0-9]{32}-[a-f0-9]{16}-01$").MatchString(parent) || parent == newTurnTraceparent(ctx, "t2") {
		t.Fatalf("invalid or shared traceparent %q", parent)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
	if got := newTurnTraceparent(trace.ContextWithSpanContext(ctx, sc), "t1"); got != "00-"+sc.TraceID().String()+"-"+sc.SpanID().String()+"-01" {
		t.Fatalf("lost current span: %q", got)
	}
}

func TestInterruptedTurnSendsOneTerminalToLocalAndReplay(t *testing.T) {
	live := &LiveTurn{subs: make(map[int]chan TurnEvent)}
	_, ch, unsub := live.Subscribe()
	defer unsub()
	data := json.RawMessage(`{"code":"turn_interrupted"}`)
	live.finishInterrupted(data, time.Now())
	live.finishInterrupted(data, time.Now())
	if ev, ok := <-ch; !ok || ev.Event != "error" || string(ev.Data) != string(data) {
		t.Fatalf("missing interruption: %+v", ev)
	}
	if _, ok := <-ch; ok {
		t.Fatal("duplicate terminal")
	}
	history, stream, release := live.Subscribe()
	defer release()
	if stream != nil || len(history) != 1 || history[0].Event != "error" {
		t.Fatal("terminal not replayable")
	}
	if _, tid := extractEntryRoleAndTurn(json.RawMessage(`{"_kubea_turn_id":"pi-turn"}`)); tid != "pi-turn" {
		t.Fatal("missing Pi turn provenance")
	}
}

func TestIndeterminateRekeyCancelsBeforeDispatch(t *testing.T) {
	mr, rs := setupP3Miniredis(t)
	prev := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-step"})
	t.Cleanup(func() { SetHARuntime(prev) })
	mr.SetError("ERR cannot confirm claim")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	live := &LiveTurn{sessionID: "uncertain", turnID: "rekey", cancelTurnFn: cancel}
	b := &agentTurnBroker{turns: map[string]*LiveTurn{"pending": live}}
	b.rekey("pending", live.sessionID, live)
	if !live.leaseLost.Load() || ctx.Err() == nil || getLocalTurnLeaseGen(live.sessionID, live.turnID) != 0 {
		t.Fatal("unconfirmed lease must stop the chat before dispatch")
	}
}

func TestTurnRekeyAndFencedStepHistory(t *testing.T) {
	mr, rs := setupP3Miniredis(t)
	prev := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-step"})
	t.Cleanup(func() { SetHARuntime(prev) })
	b := newAgentTurnBroker(nil, nil)
	defer b.Close()
	const sid, tid = "s-step-rekey", "t-step-rekey"
	defer clearLocalTurnLeaseGen(sid, tid)
	live := &LiveTurn{sessionID: sid, turnID: tid, broker: b}
	legacyMeta := "kubea:agent:turn:{" + sid + "}:meta:v2"
	_ = mr.Set(legacyMeta, "legacy")
	for _, key := range []string{store.RedisKeyAgentTurnActiveV1(sid), store.RedisKeyAgentTurnActive(sid)} {
		_ = mr.Set(key, "other")
		if claimed, err := b.tryClaimRemoteTurnStart(live); err != nil || claimed {
			t.Fatalf("old lock %s ignored: %v", key, err)
		}
		mr.Del(key)
	}
	live.mirrorRekeySnapshot(sid)
	if gen := getLocalTurnLeaseGen(sid, tid); gen != 1 {
		t.Fatalf("new session generation=%d", gen)
	}
	if old, _ := mr.Get(legacyMeta); old != "legacy" || !mr.Exists(store.RedisKeyAgentTurnMeta(sid)) {
		t.Fatal("legacy metadata was modified or versioned record missing")
	}
	history := store.NewFileAgentSessionEntriesRepo(t.TempDir())
	svc := NewAgentTurnTakeoverService(&AgentService{Broker: b, SessionEntries: history}, nil, rs)
	ctx := context.Background()
	req := TurnStepCommitRequest{SessionID: sid, TurnID: tid, StepID: "s1", SdkSessionID: "pi:step", OwnerUserID: "alice",
		Entries: []store.AgentSessionEntry{{EntryID: "e1", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user"}`)}}}
	for _, generation := range []int64{0, 1, 3} {
		_ = mr.Set(store.RedisKeyAgentTurnLeaseGen(sid), "2")
		req.LeaseGeneration = generation
		if _, err := svc.CommitTurnStep(ctx, req); !errors.Is(err, store.ErrStaleLeaseGeneration) {
			t.Fatalf("generation %d accepted: %v", generation, err)
		}
	}
	if entries, err := history.ListEntries(ctx, req.SdkSessionID, "alice"); err != nil || len(entries) != 0 {
		t.Fatalf("stale write leaked: %+v %v", entries, err)
	}
	req.LeaseGeneration = 2
	if _, err := svc.CommitTurnStep(ctx, req); err != nil {
		t.Fatal(err)
	}
	if entries, err := history.ListEntries(ctx, req.SdkSessionID, "alice"); err != nil || len(entries) != 1 {
		t.Fatalf("valid write missing: %+v %v", entries, err)
	}
}

func TestTurnRecoverOnAttachFollowsUntilDone(t *testing.T) {
	mr, rs := setupP3Miniredis(t)
	prev := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs, PodName: "pod-recover"})
	t.Cleanup(func() { SetHARuntime(prev) })
	b := newAgentTurnBroker(nil, nil)
	defer b.Close()
	const sid, tid = "s-attach-live", "t-attach-live"
	const base = "http://127.0.0.1:19192"
	defer clearLocalTurnLeaseGen(sid, tid)
	live := &LiveTurn{sessionID: sid, turnID: tid, broker: b, ownerSidecarURL: base}
	if claimed, err := b.tryClaimRemoteTurnStart(live); err != nil || !claimed {
		t.Fatalf("claim=%v err=%v", claimed, err)
	}
	live.publish("message_delta", json.RawMessage(`{"text":"start","_kubea_replay_seq":1}`))
	history := store.NewFileAgentSessionEntriesRepo(t.TempDir())
	svc := NewAgentTurnTakeoverService(&AgentService{Broker: b, SessionEntries: history, cfg: &config.AgentConfig{SidecarURL: base}}, nil, rs)
	var calls atomic.Int32
	svc.replayFetch = func(ctx context.Context, _, s, id string, after int, gen int64) (*SidecarReplayResponse, error) {
		n := int(calls.Add(1))
		if s != sid || id != tid || after != n || gen != 2 {
			t.Errorf("replay %d session=%s turn=%s cursor=%d gen=%d", n, s, id, after, gen)
		}
		event := "message_delta"
		if n == 2 {
			_, err := svc.CommitTurnStep(ctx, TurnStepCommitRequest{
				SessionID: sid, TurnID: tid, StepID: "terminal", LeaseGeneration: gen, OwnerUserID: "alice", SdkSessionID: "pi:recovered",
				Status: store.AgentTurnStepStatusFinal, LastEntrySeq: 2, FinalEntryID: "e1",
				Entries: []store.AgentSessionEntry{
					{EntryID: "e1", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","content":"continued"}`)},
					{EntryID: "e2", Seq: 2, ParentID: "e1", EntryType: "turn_terminal", Payload: json.RawMessage(`{"status":"completed","final_entry_id":"e1"}`)},
				},
			})
			if err != nil {
				t.Errorf("step commit after takeover: %v", err)
				return nil, err
			}
			event = "done"
		}
		return &SidecarReplayResponse{SessionID: sid, TurnID: tid, OldestSeq: 1, LatestSeq: n + 1, Events: []SidecarReplayEvent{
			{Seq: n, TurnID: tid, Event: "message_delta", Data: json.RawMessage(`{"text":"duplicate"}`)},
			{Seq: n + 1, TurnID: tid, Event: event, Data: json.RawMessage(`{"text":"continued"}`)},
		}}, nil
	}
	svc.RecoverOnAttach(context.Background(), sid)
	if calls.Load() != 0 {
		t.Fatal("healthy owner was evicted")
	}
	mr.FastForward(85 * time.Second)
	svc.RecoverOnAttach(context.Background(), sid)
	if calls.Load() != 1 {
		t.Fatalf("expected immediate replay on reconnect, got %d", calls.Load())
	}
	deadline := time.Now().Add(4 * time.Second)
	for mr.Exists(store.RedisKeyAgentTurnActive(sid)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	meta := b.loadRemoteTurnMeta(sid)
	if meta == nil || !meta.Done || meta.Interrupted || meta.ReplaySeq != 3 || calls.Load() != 2 || mr.Exists(store.RedisKeyAgentTurnActive(sid)) {
		t.Fatalf("terminal metadata=%+v calls=%d", meta, calls.Load())
	}
	events, err := mr.List(turnEventsRedisKey(sid, tid))
	if err != nil || len(events) != 4 {
		t.Fatalf("wanted 3 frames + done marker: %+v, %v", events, err)
	}
	entries, err := history.ListEntries(context.Background(), "pi:recovered", "alice")
	if err != nil || len(entries) != 2 || entries[1].EntryType != "turn_terminal" {
		t.Fatalf("recovered history=%v err=%v", entries, err)
	}
	svc.mu.Lock()
	record := svc.standaloneSteps[turnGenMapKey(sid, tid)+"\x00terminal"]
	svc.mu.Unlock()
	if record == nil || record.Status != store.AgentTurnStepStatusFinal || record.LeaseGeneration != 2 {
		t.Fatalf("missing final step: %+v", record)
	}
}
