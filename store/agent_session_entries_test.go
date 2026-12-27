package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestFileAgentSessionEntriesRepo_RoundTripIdempotentOrderingAndIsolation(t *testing.T) {
	repo := NewFileAgentSessionEntriesRepo(t.TempDir())
	ctx := context.Background()
	sid := "pi:550e8400-e29b-41d4-a716-446655440000"

	// Empty session returns empty slice
	got, err := repo.ListEntries(ctx, sid, "u-alice")
	if err != nil {
		t.Fatalf("ListEntries on empty session failed: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 entries, got %d", len(got))
	}

	// Append out-of-order entries
	err = repo.AppendEntries(ctx, sid, "u-alice", []AgentSessionEntry{
		{EntryID: "e-2", ParentID: "e-1", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","text":"hi"}`)},
		{EntryID: "e-1", ParentID: "", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","text":"hello"}`)},
	})
	if err != nil {
		t.Fatalf("AppendEntries failed: %v", err)
	}

	// Idempotent duplicate append mixed with a new entry
	err = repo.AppendEntries(ctx, sid, "u-alice", []AgentSessionEntry{
		{EntryID: "e-1", ParentID: "", Seq: 99, EntryType: "message", Payload: json.RawMessage(`{"role":"user","text":"overwritten"}`)},
		{EntryID: "e-3", ParentID: "e-2", Seq: 3, EntryType: "tool_result", Payload: json.RawMessage(`{"ok":true}`)},
	})
	if err != nil {
		t.Fatalf("idempotent AppendEntries failed: %v", err)
	}

	// Ordered by seq ASC and duplicate ignored
	got, err = repo.ListEntries(ctx, sid, "u-alice")
	if err != nil {
		t.Fatalf("ListEntries failed: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(got))
	}
	if got[0].EntryID != "e-1" || got[0].Seq != 1 || string(got[0].Payload) != `{"role":"user","text":"hello"}` {
		t.Fatalf("unexpected first entry: %+v", got[0])
	}
	if got[1].EntryID != "e-2" || got[1].Seq != 2 {
		t.Fatalf("unexpected second entry: %+v", got[1])
	}
	if got[2].EntryID != "e-3" || got[2].Seq != 3 {
		t.Fatalf("unexpected third entry: %+v", got[2])
	}

	// Duplicate entry within same AppendEntries batch
	if err := repo.AppendEntries(ctx, sid, "u-alice", []AgentSessionEntry{
		{EntryID: "e-4", Seq: 4, EntryType: "message", Payload: json.RawMessage(`{"n":1}`)},
		{EntryID: "e-4", Seq: 5, EntryType: "message", Payload: json.RawMessage(`{"n":2}`)},
	}); err != nil {
		t.Fatalf("batch duplicate AppendEntries failed: %v", err)
	}
	got, err = repo.ListEntries(ctx, sid, "u-alice")
	if err != nil || len(got) != 4 || got[3].Seq != 4 {
		t.Fatalf("expected batch dedupe keeping seq 4, got len=%d err=%v entry=%+v", len(got), err, got[len(got)-1])
	}

	// User isolation on read and write
	if _, err := repo.ListEntries(ctx, sid, "u-bob"); !errors.Is(err, ErrSessionEntryOwnerMismatch) {
		t.Fatalf("expected ErrSessionEntryOwnerMismatch for bob read, got %v", err)
	}
	if err := repo.AppendEntries(ctx, sid, "u-bob", []AgentSessionEntry{
		{EntryID: "e-evil", Seq: 10, EntryType: "message", Payload: json.RawMessage(`{"bad":true}`)},
	}); !errors.Is(err, ErrSessionEntryOwnerMismatch) {
		t.Fatalf("expected ErrSessionEntryOwnerMismatch for bob write, got %v", err)
	}
	// Empty user_id cannot read/write a user-owned session
	if _, err := repo.ListEntries(ctx, sid, ""); !errors.Is(err, ErrSessionEntryOwnerMismatch) {
		t.Fatalf("expected ErrSessionEntryOwnerMismatch for empty user read, got %v", err)
	}

	// Validation guards
	if err := repo.AppendEntries(ctx, sid, "u-alice", []AgentSessionEntry{
		{EntryID: "e-bad", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{invalid}`)},
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid JSON payload, got %v", err)
	}
	if _, err := repo.ListEntries(ctx, "", "u-alice"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for empty session_id, got %v", err)
	}
}
