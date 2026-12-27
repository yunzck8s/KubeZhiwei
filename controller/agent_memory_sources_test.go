package controller

import (
	"database/sql/driver"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4SourceLinks(t *testing.T) {
	_, mem, _ := setupMemoryInboxTestRouter(t)
	const uid, path = "alice", "/api/agent/memories/personal"
	r := makePrincipalGin(&store.Principal{User: store.UserSummary{ID: uid, Status: store.UserStatusActive}, IsSuperAdmin: true})
	r.GET(path, Agent.ListPersonalMemories)
	r.GET(path+"/:id/revisions", Agent.MemoryRevisions)
	r.POST(path+"/:id/rollback", Agent.RollbackMemory)
	sessions := service.Agent.Sessions
	sessions.SetSidecarFS(nil)
	old := sessions.CreateWithOwner(uid, "旧来源", "", "", "", "", "")
	current := sessions.CreateWithOwner(uid, "新来源", "", "", "", "", "")
	other := sessions.CreateWithOwner("bob", "他人私聊", "", "", "", "", "")
	visible := sessions.ReadableMemorySources(t.Context(), uid, map[string]bool{old.ID: true, other.ID: true})
	if !visible[old.ID] || visible[other.ID] {
		t.Fatal("personal source visibility must be owner-scoped")
	}

	first, err := mem.MutatePersonalMemory(t.Context(), uid, store.PersonalMemoryMutation{
		Action: "create", ActorKind: store.MemorySourceKindAutoExtract, SessionID: old.ID, TurnID: "old-turn",
		Record: store.AgentPersonalMemoryRecord{Kind: "note", Title: "报告", Content: "每周一汇总", EntityKey: "workflow/report"},
	})
	if err != nil {
		t.Fatal(err)
	}
	item := path + "/" + first.ID
	call := func(method, target, body string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, target, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if response := call("GET", path, ""); !strings.Contains(response, old.ID) || !strings.Contains(response, "old-turn") {
		t.Fatalf("missing live source: %s", response)
	}
	edit := *first
	edit.Content = "每周二汇总"
	second, err := mem.MutatePersonalMemory(t.Context(), uid, store.PersonalMemoryMutation{
		Action: "correct", ActorKind: store.MemorySourceKindAutoExtract, SessionID: current.ID, TurnID: "new-turn",
		Record: edit, ExpectedRevision: first.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions.Delete(old.ID)
	history := call("GET", item+"/revisions", "")
	if !strings.Contains(history, current.ID) || !strings.Contains(history, "new-turn") {
		t.Fatal("deleted source hid the surviving link")
	}
	rollback := call("POST", item+"/rollback", fmt.Sprintf(`{"expected_revision":%d,"target_revision":%d}`, second.Revision, first.Revision))
	for _, body := range []string{history, rollback, call("GET", path, ""), call("GET", item+"/revisions", "")} {
		if strings.Contains(body, old.ID) || strings.Contains(body, "old-turn") || !strings.Contains(body, first.Content) {
			t.Fatalf("unexpected source projection: %s", body)
		}
	}
	row, err := mem.GetPersonalMemoryV4(t.Context(), uid, first.ID)
	if err != nil || row.SourceSessionID != old.ID || row.SourceTurnID != "old-turn" {
		t.Fatalf("projection changed stored provenance: %v %v", row, err)
	}
	raw, err := mem.ListPersonalMemoryRevisions(t.Context(), uid, first.ID, 0, 50)
	if err != nil || len(raw) != 3 || raw[1].Before.SourceSessionID != old.ID || raw[2].SessionID != old.ID {
		t.Fatalf("projection changed stored revisions: %v %v", raw, err)
	}
}

type sourceIDConverter struct{}

func (sourceIDConverter) ConvertValue(v any) (driver.Value, error) {
	if ids, ok := v.([]string); ok {
		slices.Sort(ids)
		return ids, nil
	}
	return driver.DefaultParameterConverter.ConvertValue(v)
}

func TestMemoryV4SourceLinksOneQuery(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.ValueConverterOption(sourceIDConverter{}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := service.GetHARuntime()
	defer service.SetHARuntime(old)
	service.SetHARuntime(&service.HARuntime{Postgres: store.NewPostgresStoreFromDB(db, time.Second), HAEnabled: true})
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id FROM agent_sessions WHERE owner_user_id=$1 AND kind='' AND id=ANY($2::text[])`)).
		WithArgs("alice", []string{"s1", "s2"}).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("s1"))
	visible := new(service.AgentSessionStore).ReadableMemorySources(t.Context(), "alice", map[string]bool{"s1": true, "s2": true})
	if !visible["s1"] || visible["s2"] {
		t.Fatalf("unexpected session visibility: %v", visible)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
