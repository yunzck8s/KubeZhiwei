package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

func TestAgentAudit018_DurationZeroVsMissingIsErrorAndSanitize(t *testing.T) {
	zero := int64(0)
	isErrTrue := true
	isErrFalse := false

	// 1. Real 0ms execution with is_error=true, parent_tool_use_id, audit_event_id and secret in Reason
	rowZero := agentEntryToStore(AgentAuditEntry{
		AuditEventID:    " ae-1 ",
		ParentToolUseID: " parent-1 ",
		SessionID:       "s-1",
		ToolName:        "Bash",
		DurationMs:      &zero,
		IsError:         &isErrTrue,
		Decision:        "deny",
		Reason:          "failed with Authorization: Bearer super-secret-tok-123",
	})
	if !rowZero.DurationRecorded || rowZero.DurationMs != 0 {
		t.Fatalf("real 0ms must set DurationRecorded=true and DurationMs=0, got %+v", rowZero)
	}
	if rowZero.IsError == nil || !*rowZero.IsError {
		t.Fatalf("expected IsError=true, got %+v", rowZero.IsError)
	}
	if rowZero.ParentToolUseID != "parent-1" || rowZero.AuditEventID != "ae-1" {
		t.Fatalf("correlation ids wrong: %+v", rowZero)
	}
	if strings.Contains(rowZero.Reason, "super-secret-tok-123") {
		t.Fatalf("Reason leaked secret: %q", rowZero.Reason)
	}
	if kind := auditAgentStreamKind(rowZero); kind != auditKindAgentV2 {
		t.Fatalf("v2 stream kind = %q, want %q", kind, auditKindAgentV2)
	}

	// 2. Unexecuted / missing duration_ms must set DurationRecorded=false (distinct from 0ms)
	rowMissing := agentEntryToStore(AgentAuditEntry{
		SessionID: "s-1",
		ToolName:  "Write",
		Decision:  "deny",
		Reason:    "blocked",
	})
	if rowMissing.DurationRecorded || rowMissing.DurationMs != 0 || rowMissing.IsError != nil {
		t.Fatalf("missing duration/is_error wrong: %+v", rowMissing)
	}
	if kind := auditAgentStreamKind(rowMissing); kind != auditKindAgent {
		t.Fatalf("v1 stream kind = %q, want %q", kind, auditKindAgent)
	}

	// 3. Local JSONL round-trip preserves 0ms vs nil, is_error=false, parent_tool_use_id, audit_event_id and sanitized Reason
	a := NewAgentAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	a.Append(AgentAuditEntry{
		AuditEventID:    "evt-zero",
		ParentToolUseID: "p-99",
		SessionID:       "s-rt",
		ToolName:        "k8s_get_pods",
		DurationMs:      &zero,
		IsError:         &isErrFalse,
		Reason:          "access_token=raw-secret-999 ok",
	})
	a.Append(AgentAuditEntry{
		SessionID: "s-rt",
		ToolName:  "k8s_delete_pod",
		Decision:  "deny",
		Reason:    "denied",
	})

	total, items := a.List("s-rt", "", "", 1, 10)
	if total != 2 || len(items) != 2 {
		t.Fatalf("expected 2 items, got total=%d len=%d", total, len(items))
	}
	// Newest first: deny (missing duration)
	if items[0].DurationMs != nil || items[0].IsError != nil {
		t.Fatalf("missing duration/is_error did not round-trip as nil: %+v", items[0])
	}
	// Older: real 0ms + is_error=false
	if items[1].DurationMs == nil || *items[1].DurationMs != 0 {
		t.Fatalf("real 0ms did not round-trip: %+v", items[1])
	}
	if items[1].IsError == nil || *items[1].IsError {
		t.Fatalf("is_error=false did not round-trip: %+v", items[1])
	}
	if items[1].ParentToolUseID != "p-99" || items[1].AuditEventID != "evt-zero" {
		t.Fatalf("correlation ids did not round-trip: %+v", items[1])
	}
	if strings.Contains(items[1].Reason, "raw-secret-999") {
		t.Fatalf("JSONL Reason leaked secret: %q", items[1].Reason)
	}
}

func TestAuditAsyncIngester_AcceptsV1AndV2AgentStreamPayloads(t *testing.T) {
	repo := &spyAsyncAuditRepo{}
	ing := &auditAsyncIngester{cfg: defaultAuditIngesterConfig()}

	isErr := true
	v2Raw, err := json.Marshal(store.AuditAgentLog{
		EventID:          "aa-v2",
		AuditEventID:     "ae-v2",
		Ts:               time.Now().UTC(),
		SessionID:        "s-v2",
		ParentToolUseID:  "parent-v2",
		ToolName:         "Bash",
		DurationMs:       0,
		DurationRecorded: true,
		IsError:          &isErr,
		Reason:           "password=topsecret-v2 boom",
	})
	if err != nil {
		t.Fatal(err)
	}
	v1Raw := `{"event_id":"aa-v1","session_id":"s-v1","tool_name":"Read","duration_ms":0,"reason":"legacy"}`

	msgs := []redis.XMessage{
		{ID: "1-0", Values: map[string]any{"type": auditKindAgent, "payload": v1Raw}},
		{ID: "2-0", Values: map[string]any{"type": auditKindAgentV2, "payload": string(v2Raw)}},
	}
	ing.flushRedisBatch(context.Background(), nil, repo, msgs)

	_, _, a := repo.counts()
	if a != 2 {
		t.Fatalf("expected 2 agent rows committed, got %d", a)
	}
	rows, _, _ := repo.ListAgentLogs(context.Background(), store.AuditAgentFilter{})
	var gotV1, gotV2 *store.AuditAgentLog
	for i := range rows {
		switch rows[i].EventID {
		case "aa-v1":
			gotV1 = &rows[i]
		case "aa-v2":
			gotV2 = &rows[i]
		}
	}
	if gotV1 == nil || gotV1.DurationRecorded || gotV1.IsError != nil {
		t.Fatalf("v1 legacy row wrong: %+v", gotV1)
	}
	if gotV2 == nil || !gotV2.DurationRecorded || gotV2.DurationMs != 0 || gotV2.IsError == nil || !*gotV2.IsError {
		t.Fatalf("v2 row wrong: %+v", gotV2)
	}
	if gotV2.AuditEventID != "ae-v2" || gotV2.ParentToolUseID != "parent-v2" {
		t.Fatalf("v2 correlation ids wrong: %+v", gotV2)
	}
	if strings.Contains(gotV2.Reason, "topsecret-v2") {
		t.Fatalf("v2 stream consumer leaked secret in Reason: %q", gotV2.Reason)
	}
}

func TestAgentAuditV2_IsolatedStreamR0NeverSeesEventsAndFallback(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	ctx := context.Background()
	client := rs.Client()

	StartAuditIngester(ctx)
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ShutdownAuditIngester(shutCtx)
		auditStreamMaxLenOverride.Store(0)
		lastAuditStreamV2PruneNs.Store(0)
	})

	longParentID := "parent-" + strings.Repeat("x", 220)
	isErr := false
	zero := int64(0)
	a := NewAgentAuditLog(filepath.Join(t.TempDir(), "unused.jsonl"))
	if ok := enqueueAgentAudit(a, AgentAuditEntry{
		EventID:         "aa-iso-1",
		AuditEventID:    "evt_" + strings.Repeat("a", 48),
		ParentToolUseID: longParentID,
		SessionID:       "s-iso",
		ToolName:        "Bash",
		DurationMs:      &zero,
		IsError:         &isErr,
		Reason:          "access_token=secret-iso-999",
	}); !ok {
		t.Fatal("expected enqueueAgentAudit to succeed")
	}

	// R0 old stream must stay completely empty: R0 never sees, DLQs, or ACKs v2 events
	if oldLen, err := client.XLen(ctx, store.RedisKeyAuditIngestStream).Result(); err != nil || oldLen != 0 {
		t.Fatalf("expected old v1 stream empty for agent_v2 event, got XLEN=%d err=%v", oldLen, err)
	}
	if oldDLQ, _ := client.LLen(ctx, store.RedisKeyAuditIngestDLQ).Result(); oldDLQ != 0 {
		t.Fatalf("expected old DLQ empty, got %d", oldDLQ)
	}

	// Wait for v2 consumer loop to commit the row to PG repo
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, _, _ := repo.ListAgentLogs(ctx, store.AuditAgentFilter{SessionID: "s-iso"})
		if len(rows) == 1 {
			if rows[0].ParentToolUseID != longParentID {
				t.Fatalf("long parent_tool_use_id truncated: len=%d want=%d", len(rows[0].ParentToolUseID), len(longParentID))
			}
			if !rows[0].DurationRecorded || rows[0].DurationMs != 0 || rows[0].IsError == nil || *rows[0].IsError {
				t.Fatalf("v2 fields lost: %+v", rows[0])
			}
			if strings.Contains(rows[0].Reason, "secret-iso-999") {
				t.Fatalf("v2 reason leaked secret: %q", rows[0].Reason)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	rows, _, _ := repo.ListAgentLogs(ctx, store.AuditAgentFilter{SessionID: "s-iso"})
	if len(rows) != 1 {
		t.Fatalf("expected v2 consumer to persist 1 row, got %d", len(rows))
	}

	// Sync PG fallback when v2 stream is full
	auditStreamMaxLenOverride.Store(1)
	if err := client.XAdd(ctx, &redis.XAddArgs{
		Stream: store.RedisKeyAuditStreamAgentV2,
		Values: map[string]any{"type": auditKindAgentV2, "payload": `{"event_id":"aa-full-blocker","session_id":"s-b","tool_name":"Read"}`},
	}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := xaddAgentAuditStream(client, auditKindAgentV2, []byte(`{"event_id":"aa-over","session_id":"s-over","tool_name":"Bash"}`)); err == nil {
		t.Fatal("expected v2 bounded XADD to fail when full")
	}
	// Trigger enqueueAgentAudit with stream unavailable/full (Wait: ingester may consume blocker fast, so close client check via direct XADD error)
	if ok := enqueueAgentAudit(a, AgentAuditEntry{
		EventID:      "aa-fallback-1",
		AuditEventID: "evt_" + strings.Repeat("b", 48),
		SessionID:    "s-fb",
		ToolName:     "Bash",
		DurationMs:   &zero,
	}); !ok {
		t.Fatal("expected enqueueAgentAudit to return true via stream or sync PG fallback")
	}
}

func TestAgentAuditListWithFilter_LegacyNonZeroDurationVsRealZeroVsNil(t *testing.T) {
	_, _, repo := setupAuditIngesterRedisEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, r := range []store.AuditAgentLog{
		{EventID: "r-legacy-nz", Ts: now, SessionID: "s-dur", ToolName: "Read", DurationMs: 42, DurationRecorded: false},
		{EventID: "r-real-zero", Ts: now.Add(-time.Second), SessionID: "s-dur", ToolName: "Bash", DurationMs: 0, DurationRecorded: true},
		{EventID: "r-unexec", Ts: now.Add(-2 * time.Second), SessionID: "s-dur", ToolName: "Write", DurationMs: 0, DurationRecorded: false},
	} {
		if err := repo.AppendAgentLog(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	a := NewAgentAuditLog(filepath.Join(t.TempDir(), "unused.jsonl"))
	total, items := a.ListWithFilter(store.AuditAgentFilter{SessionID: "s-dur", Page: 1, PageSize: 10})
	if total != 3 || len(items) != 3 {
		t.Fatalf("expected 3 items, got total=%d len=%d", total, len(items))
	}
	byTool := map[string]AgentAuditEntry{}
	for _, it := range items {
		byTool[it.ToolName] = it
	}
	if byTool["Read"].DurationMs == nil || *byTool["Read"].DurationMs != 42 {
		t.Fatalf("legacy non-zero duration must be surfaced: %+v", byTool["Read"])
	}
	if byTool["Bash"].DurationMs == nil || *byTool["Bash"].DurationMs != 0 {
		t.Fatalf("real 0ms duration must be surfaced: %+v", byTool["Bash"])
	}
	if byTool["Write"].DurationMs != nil {
		t.Fatalf("unexecuted/legacy-0 duration must be nil: %+v", byTool["Write"])
	}
}

func TestAgentAuditV3IsolatesAttributionAndDrainsV2(t *testing.T) {
	_, rs, repo := setupAuditIngesterRedisEnv(t)
	ctx := t.Context()
	client := rs.Client()
	legacy := store.AuditAgentLog{EventID: "before", ToolName: "Read", DurationRecorded: true}
	current := store.AuditAgentLog{EventID: "after", SessionID: "s", ToolName: "Read", DurationRecorded: true, ActorType: "human_via_ai", ViaAgent: true, TurnID: "turn", ToolUseID: "call", SourceIP: "127.0.0.1", Cluster: "c", TargetKind: "Pod", TargetNamespace: "ns", TargetName: "pod"}
	for _, row := range []store.AuditAgentLog{legacy, current} {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := xaddAgentAuditStream(client, auditAgentStreamKind(row), raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []auditStreamTarget{auditStreamTargetAgentV2, auditStreamTargetAgentV3} {
		msgs, err := client.XRange(ctx, target.stream, "-", "+").Result()
		if err != nil || len(msgs) != 1 {
			t.Fatalf("stream %s: count=%d err=%v", target.stream, len(msgs), err)
		}
		want := auditKindAgentV2
		if target.stream == store.RedisKeyAuditStreamAgentV3 {
			want = auditKindAgentV3
		}
		if msgs[0].Values["type"] != want {
			t.Fatalf("wrong version on %s", target.stream)
		}
	}
	StartAuditIngester(ctx)
	waitUntil(t, 4*time.Second, "both audit generations committed and acknowledged", func() bool {
		_, _, n := repo.counts()
		return n == 2 && client.XLen(ctx, store.RedisKeyAuditStreamAgentV2).Val() == 0 && client.XLen(ctx, store.RedisKeyAuditStreamAgentV3).Val() == 0
	})
	rows, _, err := repo.ListAgentLogs(ctx, store.AuditAgentFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.EventID == "after" && row.ActorType == current.ActorType && row.ViaAgent && row.TurnID == current.TurnID && row.ToolUseID == current.ToolUseID && row.SourceIP == current.SourceIP && row.Cluster == current.Cluster && row.TargetKind == current.TargetKind && row.TargetNamespace == current.TargetNamespace && row.TargetName == current.TargetName {
			return
		}
	}
	t.Fatalf("missing v3 attribution: %+v", rows)
}

func TestAgentAuditEachAttributionFieldRoutesToV3(t *testing.T) {
	for _, row := range []store.AuditAgentLog{{ActorType: "human"}, {ViaAgent: true}, {TurnID: "t"}, {ToolUseID: "tool"}, {SourceIP: "127.0.0.1"}, {Cluster: "c"}, {TargetKind: "Deployment"}, {TargetNamespace: "ns"}, {TargetName: "name"}} {
		if got := auditAgentStreamKind(row); got != auditKindAgentV3 {
			t.Errorf("%+v routed to %s", row, got)
		}
	}
}
