package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

type countingAgentRepo struct {
	store.AgentRepository
	mu              sync.Mutex
	sessions        map[string]*store.AgentSessionRecord
	getSessionCalls atomic.Int32
}

func (r *countingAgentRepo) GetSession(_ context.Context, id string) (*store.AgentSessionRecord, error) {
	r.getSessionCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *s
	return &cp, nil
}

func (r *countingAgentRepo) UpsertSession(_ context.Context, s *store.AgentSessionRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *s
	r.sessions[s.ID] = &cp
	return nil
}

func TestFilterRunningTurnsForCtx_ZeroPGAndFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &countingAgentRepo{
		sessions: map[string]*store.AgentSessionRecord{
			"s-alice": {ID: "s-alice", OwnerUserID: "u-alice"},
			"s-bob":   {ID: "s-bob", OwnerUserID: "u-bob"},
			"s-inv":   {ID: "s-inv", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: "TST-1"},
			"s-sched": {ID: "s-sched", OwnerUserID: "system:schedule", Kind: service.AgentSessionKindSchedule},
			"s-old":   {ID: "s-old", OwnerUserID: "u-bob"},
		},
	}

	prevRT := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(prevRT) })

	sessStore, err := service.NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatalf("NewAgentSessionStore failed: %v", err)
	}

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "alert.read"}},
	})
	schedViewer := &store.Principal{
		User:                store.UserSummary{ID: "u-sched", Username: "sched", Status: store.UserStatusActive},
		PlatformPermissions: []string{"agent.schedule.read"},
		ClusterGrants:       map[string]*store.ClusterGrant{},
	}
	schedViewer.Normalize()
	super := makeCtrlPrincipal("u-super", "super", true, nil)

	ctxWithPrincipal := func(p *store.Principal) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/agent/chat/running", nil)
		if p != nil {
			middle.SetPrincipal(c, p)
		}
		return c
	}

	items := []service.RunningTurn{
		{SessionID: "s-alice", OwnerUserID: "u-alice"},
		{SessionID: "s-bob", OwnerUserID: "u-bob"},
		{SessionID: "s-inv", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: "TST-1"},
		{SessionID: "s-sched", OwnerUserID: "system:schedule", Kind: service.AgentSessionKindSchedule},
	}

	repo.getSessionCalls.Store(0)
	gotAlice := FilterRunningTurnsForCtx(ctxWithPrincipal(alice), items, sessStore)
	if len(gotAlice) != 2 || gotAlice[0].SessionID != "s-alice" || gotAlice[1].SessionID != "s-inv" {
		t.Fatalf("unexpected turns for alice: %+v", gotAlice)
	}
	if calls := repo.getSessionCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 PG GetSession calls for alice, got %d", calls)
	}

	gotSched := FilterRunningTurnsForCtx(ctxWithPrincipal(schedViewer), items, sessStore)
	if len(gotSched) != 1 || gotSched[0].SessionID != "s-sched" {
		t.Fatalf("unexpected turns for schedViewer: %+v", gotSched)
	}
	if calls := repo.getSessionCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 PG GetSession calls for schedViewer, got %d", calls)
	}

	gotSuper := FilterRunningTurnsForCtx(ctxWithPrincipal(super), items, sessStore)
	if len(gotSuper) != 2 || gotSuper[0].SessionID != "s-inv" || gotSuper[1].SessionID != "s-sched" {
		t.Fatalf("expected only system turns (strict personal isolation) for superadmin, got %+v", gotSuper)
	}
	if calls := repo.getSessionCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 PG GetSession calls for superadmin, got %d", calls)
	}

	// Rolling-upgrade fallback: empty OwnerUserID && Kind falls back to sessions.Get(it.SessionID)
	legacyItems := []service.RunningTurn{
		{SessionID: "s-old"},
		{SessionID: "s-missing"},
	}
	gotLegacy := FilterRunningTurnsForCtx(ctxWithPrincipal(alice), legacyItems, sessStore)
	if len(gotLegacy) != 0 {
		t.Fatalf("expected rolling-upgrade fallback to filter out Bob's s-old and missing s-missing for Alice, got %+v", gotLegacy)
	}
	if calls := repo.getSessionCalls.Load(); calls != 2 {
		t.Fatalf("expected 2 fallback PG GetSession calls, got %d", calls)
	}
	gotLegacySuper := FilterRunningTurnsForCtx(ctxWithPrincipal(super), legacyItems, sessStore)
	if len(gotLegacySuper) != 0 {
		t.Fatalf("expected strict personal isolation to filter out Bob's legacy s-old and missing session for superadmin, got %+v", gotLegacySuper)
	}
	if gotNilSessionsAlice := FilterRunningTurnsForCtx(ctxWithPrincipal(alice), []service.RunningTurn{{SessionID: "s-old"}}, nil); len(gotNilSessionsAlice) != 0 {
		t.Fatalf("expected nil sessions to fail closed for Alice, got %+v", gotNilSessionsAlice)
	}
	if gotNilSessionsSuper := FilterRunningTurnsForCtx(ctxWithPrincipal(super), []service.RunningTurn{{SessionID: "s-old"}}, nil); len(gotNilSessionsSuper) != 0 {
		t.Fatalf("expected nil sessions to fail closed for superadmin as well, got %+v", gotNilSessionsSuper)
	}
}
