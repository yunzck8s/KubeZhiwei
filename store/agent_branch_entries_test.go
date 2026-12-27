package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestIntegrationBranchAppendCAS(t *testing.T) {
	dsn := os.Getenv("KUBEA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if _, err = RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatal(err)
	}
	id, sdk := uuid.NewString(), uuid.NewString()
	if err = NewPostgresAgentRepo(pg, nil).UpsertSession(ctx, &AgentSessionRecord{ID: id, SdkSessionID: sdk, OwnerUserID: "alice"}); err != nil {
		t.Fatal(err)
	}
	entries := NewPostgresAgentSessionEntriesRepo(pg)
	tree := NewPostgresAgentSessionTreeRepo(pg)
	add := func(rows ...AgentSessionEntry) error { return entries.AppendEntries(ctx, sdk, "alice", rows) }
	row := func(id, parent string, seq int) AgentSessionEntry {
		return AgentSessionEntry{EntryID: id, ParentID: parent, Seq: seq, EntryType: "message"}
	}
	if err = add(row("root", "", 1), row("old", "root", 2)); err != nil {
		t.Fatal(err)
	}
	st, err := entries.BranchBySDKSession(ctx, sdk, "alice")
	if err != nil || st == nil {
		t.Fatal(st, err)
	}
	switched, err := tree.SwitchSessionBranchCAS(ctx, id, "", st.BranchRevision, "root")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		go func() { result <- add(row(id, "root", 2)) }()
	}
	wins, conflicts := 0, 0
	for range 2 {
		switch err := <-result; {
		case err == nil:
			wins++
		case errors.Is(err, ErrBranchConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatal(wins, conflicts)
	}
	st, err = entries.BranchBySDKSession(ctx, sdk, "alice")
	if err != nil || st == nil || st.BranchRevision != switched.BranchRevision+1 || st.ActiveLeafEntryID == "root" {
		t.Fatal(st, err)
	}
	if err = add(row(st.ActiveLeafEntryID, "root", 2)); err != nil {
		t.Fatal(err)
	}
	if err = add(row("c", st.ActiveLeafEntryID, 3), row("bad", "old", 4)); !errors.Is(err, ErrBranchConflict) {
		t.Fatal(err)
	}
	list, err := entries.ListEntries(ctx, sdk, "alice")
	if err != nil || len(list) != 3 || list[2].Seq != 3 || list[2].EntryID != st.ActiveLeafEntryID {
		t.Fatal(list, err)
	}
}
