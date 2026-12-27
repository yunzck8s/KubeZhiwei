package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func TestAgentListSessionsPaginationAndHeaders(t *testing.T) {
	_, _, sessStore, _ := setupChatSecurityEnv(t)

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "alert.read"}},
	})
	alice.PlatformPermissions = []string{"agent.schedule.read"}
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})

	s1 := sessStore.CreateWithOwner("u-alice", "first", "", "", "", "", "")
	time.Sleep(1100 * time.Millisecond)
	s2 := sessStore.CreateWithOwner("u-alice", "second", "", "", "", "", "")
	sessStore.CreateWithOwner("u-bob", "bob-secret", "", "", "", "", "")
	time.Sleep(1100 * time.Millisecond)
	sSys := sessStore.CreateWithMeta("system:schedule", "定时巡检：Daily", service.AgentSessionKindSchedule, "", "", "", "", "", "", "")

	// 1. limit=2 returns newest 2 visible sessions for alice with X-Has-More: true and flat JSON array
	w1 := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=2", "", Agent.ListSessions)
	if w1.Code != http.StatusOK {
		t.Fatalf("ListSessions want 200, got %d body=%s", w1.Code, w1.Body.String())
	}
	if got := w1.Header().Get("X-Has-More"); got != "true" {
		t.Fatalf("expected X-Has-More=true, got %q", got)
	}
	var resp1 struct {
		Data []service.AgentSession `json:"data"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if len(resp1.Data) != 2 || resp1.Data[0].ID != sSys.ID || resp1.Data[1].ID != s2.ID {
		t.Fatalf("unexpected page1 sessions: %+v", resp1.Data)
	}
	if strings.Contains(w1.Body.String(), "bob-secret") {
		t.Fatalf("alice ListSessions leaked bob's session: %s", w1.Body.String())
	}

	// 2. ?before=<s2.UpdatedAt>&limit=2 returns s1 with X-Has-More: false
	w2 := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=2&before="+url.QueryEscape(s2.UpdatedAt), "", Agent.ListSessions)
	if w2.Code != http.StatusOK {
		t.Fatalf("ListSessions page2 want 200, got %d body=%s", w2.Code, w2.Body.String())
	}
	if got := w2.Header().Get("X-Has-More"); got != "false" {
		t.Fatalf("expected X-Has-More=false on last page, got %q", got)
	}
	var resp2 struct {
		Data []service.AgentSession `json:"data"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal page2 failed: %v", err)
	}
	if len(resp2.Data) != 1 || resp2.Data[0].ID != s1.ID {
		t.Fatalf("unexpected page2 sessions: %+v", resp2.Data)
	}

	// 3. Bob has no schedule perm, so system:schedule session is filtered out by second-stage RBAC
	wBob := performRBACRequest(bob, false, http.MethodGet, "/api/agent/sessions", "", Agent.ListSessions)
	if wBob.Code != http.StatusOK || strings.Contains(wBob.Body.String(), sSys.ID) || !strings.Contains(wBob.Body.String(), "bob-secret") {
		t.Fatalf("unexpected bob ListSessions: code=%d body=%s", wBob.Code, wBob.Body.String())
	}

	// 4. Invalid before timestamp -> 400
	if wBad := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?before=not-a-time", "", Agent.ListSessions); wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid before, got %d", wBad.Code)
	}
}

func TestAlertReportsControllerListFilterAndRBAC(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	savedInvest := service.AgentInvest
	t.Cleanup(func() { service.AgentInvest = savedInvest })

	tmpDir := t.TempDir()
	providers, err := service.NewAgentProviderStore(filepath.Join(tmpDir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := service.NewAgentAlertReportStore(filepath.Join(tmpDir, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.AgentInvest = service.NewAgentInvestigator(&service.AgentService{Providers: providers}, reports, time.Minute, 0)

	rDef, _, _ := reports.Start("fp-def", "2026-11-25T01:00:00Z", "DefAlert", "warning", map[string]string{"alertname": "DefAlert"}, nil)
	rDev, _, _ := reports.Start("fp-dev", "2026-11-25T02:00:00Z", "DevAlert", "critical", map[string]string{"cluster": "DEV", "alertname": "DevAlert"}, nil)
	_ = reports.Complete(rDef.ID, "s-1", "ds", "m", "high", "secret-md", 1, 1, 0)
	_ = reports.Complete(rDev.ID, "s-2", "ds", "m", "high", "dev-md", 1, 1, 0)

	super := makeCtrlPrincipal("u-super", "super", true, nil)
	wSuperDef := performRBACRequest(super, false, http.MethodGet, "/api/alerts/reports?cluster=TST-1&status=done", "", AlertReports.ListReports)
	if wSuperDef.Code != http.StatusOK || !strings.Contains(wSuperDef.Body.String(), rDef.ID) || strings.Contains(wSuperDef.Body.String(), rDev.ID) || strings.Contains(wSuperDef.Body.String(), "secret-md") {
		t.Fatalf("ListReports ?cluster=TST-1 mismatch: code=%d body=%s", wSuperDef.Code, wSuperDef.Body.String())
	}
}

type ctrlPerfAgentRepo struct {
	store.AgentRepository
	mu               sync.Mutex
	sessions         []store.AgentSessionRecord
	listSessErr      error
	reports          []store.AgentAlertReportRecord
	lastSessFilter   store.SessionListFilter
	lastReportFilter store.ReportSummaryFilter
}

func (r *ctrlPerfAgentRepo) ListProviders(_ context.Context) ([]store.AgentProviderRecord, error) {
	return nil, nil
}

func (r *ctrlPerfAgentRepo) ListPendingTitleSessions(_ context.Context, _ int) ([]store.AgentSessionRecord, error) {
	return nil, nil
}

func (r *ctrlPerfAgentRepo) ListSessionsPage(_ context.Context, filter store.SessionListFilter) ([]store.AgentSessionRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSessFilter = filter
	if r.listSessErr != nil {
		return nil, false, r.listSessErr
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 500 {
		limit = 500
	}
	beforeID := strings.TrimSpace(filter.BeforeID)
	out := make([]store.AgentSessionRecord, 0, len(r.sessions))
	for _, s := range r.sessions {
		if filter.EnforceRBACScope {
			k := strings.TrimSpace(s.Kind)
			owner := strings.TrimSpace(s.OwnerUserID)
			switch {
			case k == service.AgentSessionKindSchedule || owner == "system:schedule":
				if !filter.AllowScheduleSessions {
					continue
				}
			case k == service.AgentSessionKindInvestigate || owner == "system:investigate":
				if !filter.AllowAllInvestigate {
					sc := strings.TrimSpace(s.SourceCluster)
					matched := false
					if sc == "" {
						matched = filter.IncludeEmptyInvestigate
					} else {
						normSC := service.ResolveExplicitOrDefaultCluster(sc)
						for _, ac := range filter.AllowedInvestigateClusters {
							if service.ResolveExplicitOrDefaultCluster(ac) == normSC {
								matched = true
								break
							}
						}
					}
					if !matched {
						continue
					}
				}
			case k == "" && !strings.HasPrefix(owner, "system:"):
				if filter.OwnerUserID == "" || owner != filter.OwnerUserID {
					continue
				}
			default:
				continue
			}
		}
		if filter.Before != nil && !filter.Before.IsZero() {
			t := s.UpdatedAtTime.UTC()
			b := filter.Before.UTC()
			if beforeID != "" {
				if !(t.Before(b) || (t.Equal(b) && s.ID > beforeID)) {
					continue
				}
			} else if !t.Before(b) {
				continue
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAtTime.Equal(out[j].UpdatedAtTime) {
			return out[i].UpdatedAtTime.After(out[j].UpdatedAtTime)
		}
		return out[i].ID < out[j].ID
	})
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	return out, hasMore, nil
}

func (r *ctrlPerfAgentRepo) ListReportSummaries(_ context.Context, filter store.ReportSummaryFilter) ([]store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastReportFilter = filter
	allowed := make(map[string]struct{}, len(filter.AllowedClusters))
	for _, c := range filter.AllowedClusters {
		if t := strings.TrimSpace(c); t != "" {
			allowed[t] = struct{}{}
		}
	}
	if filter.Cluster == "" && filter.RestrictClusters && len(allowed) == 0 && !filter.IncludeEmptyCluster {
		return []store.AgentAlertReportRecord{}, nil
	}
	out := make([]store.AgentAlertReportRecord, 0, len(r.reports))
	for _, rep := range r.reports {
		if filter.Status != "" && rep.Status != filter.Status {
			continue
		}
		if filter.Cluster != "" {
			rc := strings.TrimSpace(rep.Cluster)
			if rc != filter.Cluster && !(filter.IncludeEmptyCluster && rc == "") {
				continue
			}
		} else if filter.RestrictClusters {
			rc := strings.TrimSpace(rep.Cluster)
			if rc == "" {
				if !filter.IncludeEmptyCluster {
					continue
				}
			} else if _, ok := allowed[rc]; !ok {
				continue
			}
		}
		out = append(out, rep)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func TestAgentListSessions_RBACPushdownSameSecondCursorAndLimitCap(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")
	_, _, _, _ = setupChatSecurityEnv(t)

	repo := &ctrlPerfAgentRepo{}
	prevRT := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(prevRT) })

	sessStore, err := service.NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Agent.Sessions = sessStore

	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	// 250 newer unauthorized system sessions (schedule + investigate on PROD-2)
	for i := 0; i < 250; i++ {
		ts := base.Add(time.Duration(i+10) * time.Second)
		kind := service.AgentSessionKindSchedule
		owner := "system:schedule"
		cluster := ""
		if i%2 == 1 {
			kind = service.AgentSessionKindInvestigate
			owner = "system:investigate"
			cluster = "PROD-2"
		}
		repo.sessions = append(repo.sessions, store.AgentSessionRecord{
			ID: fmt.Sprintf("s-sys-%03d", i), OwnerUserID: owner, Kind: kind, SourceCluster: cluster,
			Title: "sys", CreatedAt: ts.Format(time.RFC3339), UpdatedAt: ts.Format(time.RFC3339), UpdatedAtTime: ts,
		})
	}
	// 3 older human sessions for alice sharing the exact same second:
	// two share identical 500ms timestamp (s-a, s-b) and one has 200ms (s-c).
	tsSame := base.Add(500 * time.Millisecond)
	tsSub := base.Add(200 * time.Millisecond)
	for _, rec := range []store.AgentSessionRecord{
		{ID: "s-a", OwnerUserID: "u-alice", Title: "A", CreatedAt: tsSame.Format(time.RFC3339), UpdatedAt: tsSame.Format(time.RFC3339), UpdatedAtTime: tsSame},
		{ID: "s-b", OwnerUserID: "u-alice", Title: "B", CreatedAt: tsSame.Format(time.RFC3339), UpdatedAt: tsSame.Format(time.RFC3339), UpdatedAtTime: tsSame},
		{ID: "s-c", OwnerUserID: "u-alice", Title: "C", CreatedAt: tsSub.Format(time.RFC3339), UpdatedAt: tsSub.Format(time.RFC3339), UpdatedAtTime: tsSub},
	} {
		repo.sessions = append(repo.sessions, rec)
	}

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})

	// (a) + (b) Page 1 with limit=2 skips all 250 newer unauthorized system sessions and returns [s-a, s-b].
	w1 := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=2", "", Agent.ListSessions)
	if w1.Code != http.StatusOK {
		t.Fatalf("page1 code=%d body=%s", w1.Code, w1.Body.String())
	}
	if w1.Header().Get("X-Has-More") != "true" {
		t.Fatalf("expected X-Has-More=true, got %q", w1.Header().Get("X-Has-More"))
	}
	nextBefore := w1.Header().Get("X-Next-Before")
	nextBeforeID := w1.Header().Get("X-Next-Before-Id")
	if nextBefore != tsSame.Format(time.RFC3339Nano) || nextBeforeID != "s-b" {
		t.Fatalf("unexpected cursor headers: X-Next-Before=%q X-Next-Before-Id=%q", nextBefore, nextBeforeID)
	}
	var resp1 struct {
		Data []service.AgentSession `json:"data"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if len(resp1.Data) != 2 || resp1.Data[0].ID != "s-a" || resp1.Data[1].ID != "s-b" {
		t.Fatalf("page1 data = %+v, want [s-a s-b]", resp1.Data)
	}

	// Page 2 using composite cursor returns s-c (0 lost, 0 duplicates).
	w2 := performRBACRequest(alice, false, http.MethodGet,
		"/api/agent/sessions?limit=2&before="+url.QueryEscape(nextBefore)+"&before_id="+url.QueryEscape(nextBeforeID),
		"", Agent.ListSessions)
	if w2.Code != http.StatusOK {
		t.Fatalf("page2 code=%d body=%s", w2.Code, w2.Body.String())
	}
	if w2.Header().Get("X-Has-More") != "false" {
		t.Fatalf("expected X-Has-More=false on page2, got %q", w2.Header().Get("X-Has-More"))
	}
	var resp2 struct {
		Data []service.AgentSession `json:"data"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if len(resp2.Data) != 1 || resp2.Data[0].ID != "s-c" {
		t.Fatalf("page2 data = %+v, want [s-c]", resp2.Data)
	}

	// Cross-page boundary with identical timestamp: limit=1 returns [s-a], cursor fetches [s-b] on page 2.
	w1Single := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=1", "", Agent.ListSessions)
	w2Single := performRBACRequest(alice, false, http.MethodGet,
		"/api/agent/sessions?limit=1&before="+url.QueryEscape(w1Single.Header().Get("X-Next-Before"))+"&before_id="+url.QueryEscape(w1Single.Header().Get("X-Next-Before-Id")),
		"", Agent.ListSessions)
	var respSingle struct {
		Data []service.AgentSession `json:"data"`
	}
	_ = json.Unmarshal(w2Single.Body.Bytes(), &respSingle)
	if len(respSingle.Data) != 1 || respSingle.Data[0].ID != "s-b" || w2Single.Header().Get("X-Has-More") != "true" {
		t.Fatalf("same-second cursor split failed: code=%d hasMore=%q data=%+v", w2Single.Code, w2Single.Header().Get("X-Has-More"), respSingle.Data)
	}

	// (c) limit=9999 is capped at 500.
	for i := 0; i < 550; i++ {
		ts := base.Add(-time.Duration(i+1) * time.Second)
		repo.sessions = append(repo.sessions, store.AgentSessionRecord{
			ID: fmt.Sprintf("s-cap-%03d", i), OwnerUserID: "u-alice", Title: "cap",
			CreatedAt: ts.Format(time.RFC3339), UpdatedAt: ts.Format(time.RFC3339), UpdatedAtTime: ts,
		})
	}
	wCap := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=9999", "", Agent.ListSessions)
	if wCap.Code != http.StatusOK {
		t.Fatalf("limit=9999 code=%d body=%s", wCap.Code, wCap.Body.String())
	}
	var respCap struct {
		Data []service.AgentSession `json:"data"`
	}
	_ = json.Unmarshal(wCap.Body.Bytes(), &respCap)
	if len(respCap.Data) != 500 || wCap.Header().Get("X-Has-More") != "true" || repo.lastSessFilter.Limit != 500 {
		t.Fatalf("limit=9999 cap failed: len=%d hasMore=%q filterLimit=%d", len(respCap.Data), wCap.Header().Get("X-Has-More"), repo.lastSessFilter.Limit)
	}

	// (d) updated_at_sort_key preserves full sub-second server sort key in JSON while updated_at remains RFC3339 seconds
	if resp1.Data[0].UpdatedAtSortKey != tsSame.UTC().Format("2006-01-02T15:04:05.000000000Z") {
		t.Fatalf("unexpected updated_at_sort_key=%q want=%q", resp1.Data[0].UpdatedAtSortKey, tsSame.UTC().Format("2006-01-02T15:04:05.000000000Z"))
	}

	// (e) transient DB failure returns 500 instead of 200 + X-Has-More=false
	repo.mu.Lock()
	repo.listSessErr = fmt.Errorf("transient pg connection failure")
	repo.mu.Unlock()
	wErr := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=2", "", Agent.ListSessions)
	repo.mu.Lock()
	repo.listSessErr = nil
	repo.mu.Unlock()
	if wErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on ListSessionsPage DB error, got %d body=%s", wErr.Code, wErr.Body.String())
	}
	var failed struct {
		Message string                 `json:"msg"`
		Data    []service.AgentSession `json:"data"`
	}
	if err := json.Unmarshal(wErr.Body.Bytes(), &failed); err != nil {
		t.Fatal(err)
	}
	if failed.Message != "获取会话列表失败" || failed.Data != nil || wErr.Header().Get("X-Has-More") != "" {
		t.Fatalf("expected a generic list error without pagination, got %s", wErr.Body.String())
	}
}

// sessionPageCandidates supplies a synthetic page independent of the repository scope filter.
type sessionPageCandidates struct {
	ctrlPerfAgentRepo
	pages    [][]store.AgentSessionRecord
	filters  []store.SessionListFilter
	contexts []context.Context
}

func (r *sessionPageCandidates) ListSessionsPage(ctx context.Context, filter store.SessionListFilter) ([]store.AgentSessionRecord, bool, error) {
	index := min(len(r.filters), len(r.pages)-1)
	r.filters = append(r.filters, filter)
	r.contexts = append(r.contexts, ctx)
	return r.pages[index], true, nil
}

func TestAgentListSessionsCursorUsesAuthorizedPage(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1")
	setupChatSecurityEnv(t)

	repo := &sessionPageCandidates{}
	previous := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(previous) })
	p := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	base := time.Date(2026, 11, 26, 9, 0, 0, 123_000_000, time.UTC)
	visible := store.AgentSessionRecord{ID: "visible", OwnerUserID: "u-alice", UpdatedAtTime: base}
	outOfScope := store.AgentSessionRecord{ID: "out-of-scope", OwnerUserID: "u-bob", UpdatedAtTime: base.Add(-time.Second)}
	laterVisible := store.AgentSessionRecord{ID: "visible-after", OwnerUserID: "u-alice", UpdatedAtTime: outOfScope.UpdatedAtTime}
	newerRejected := store.AgentSessionRecord{ID: "newer-out-of-scope", OwnerUserID: "u-bob", UpdatedAtTime: base}
	budgetPages := make([][]store.AgentSessionRecord, 0, maxAgentSessionCandidatePages+1)
	for i := range maxAgentSessionCandidatePages {
		row := outOfScope
		row.UpdatedAtTime = base.Add(-time.Duration(i) * time.Second)
		budgetPages = append(budgetPages, []store.AgentSessionRecord{row})
	}
	budgetVisible := laterVisible
	budgetVisible.UpdatedAtTime = base.Add(-time.Duration(maxAgentSessionCandidatePages+1) * time.Second)
	changedScope := store.AgentSessionRecord{ID: "schedule-after", OwnerUserID: "system:schedule", Kind: "schedule", UpdatedAtTime: base.Add(-time.Duration(maxAgentSessionCandidatePages) * time.Second)}
	budgetPages = append(budgetPages, []store.AgentSessionRecord{changedScope}, []store.AgentSessionRecord{budgetVisible})
	for _, tc := range []struct {
		name       string
		pages      [][]store.AgentSessionRecord
		wantCalls  int
		wantMore   string
		wantBefore string
		wantID     string
		wantOpaque bool
	}{
		{name: "partial page anchors on the returned row", pages: [][]store.AgentSessionRecord{{visible, outOfScope}}, wantCalls: 1, wantMore: "true", wantBefore: base.Format(time.RFC3339Nano), wantID: visible.ID},
		{name: "scan finds a visible row after a fully filtered page", pages: [][]store.AgentSessionRecord{{newerRejected, outOfScope}, {laterVisible}}, wantCalls: 2, wantMore: "true", wantBefore: laterVisible.UpdatedAtTime.Format(time.RFC3339Nano), wantID: laterVisible.ID},
		{name: "non-advancing cursor is terminal", pages: [][]store.AgentSessionRecord{{outOfScope}}, wantCalls: 2, wantMore: "false"},
		{name: "attempt budget returns encrypted continuation", pages: budgetPages, wantCalls: maxAgentSessionCandidatePages, wantMore: "true", wantOpaque: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo.pages, repo.filters, repo.contexts = tc.pages, nil, nil
			firstPrincipal := p
			if tc.wantOpaque {
				firstPrincipal = p.Clone()
				firstPrincipal.PlatformPermissions = []string{"agent.schedule.read"}
				firstPrincipal.Normalize()
			}
			w := performRBACRequest(firstPrincipal, false, http.MethodGet, "/api/agent/sessions?limit=2", "", Agent.ListSessions)
			if w.Code != http.StatusOK {
				t.Fatalf("ListSessions status = %d, body = %s", w.Code, w.Body.String())
			}
			if len(repo.filters) != tc.wantCalls {
				t.Fatalf("candidate queries = %d, want %d", len(repo.filters), tc.wantCalls)
			}
			if _, ok := repo.contexts[0].Deadline(); !ok {
				t.Fatal("candidate query must have a deadline")
			}
			for i := 1; i < len(repo.filters); i++ {
				if repo.contexts[i] != repo.contexts[0] {
					t.Fatal("all candidate queries must share one context")
				}
				previousPage := tc.pages[i-1]
				anchor := previousPage[len(previousPage)-1]
				f := repo.filters[i]
				if f.Before == nil || !f.Before.Equal(anchor.UpdatedAtTime) || f.BeforeID != anchor.ID {
					t.Fatalf("query %d cursor = (%v, %q), want (%v, %q)", i+1, f.Before, f.BeforeID, anchor.UpdatedAtTime, anchor.ID)
				}
			}
			if got := w.Header().Get("X-Has-More"); got != tc.wantMore {
				t.Fatalf("X-Has-More = %q, want %q", got, tc.wantMore)
			}
			nextBefore := w.Header().Get("X-Next-Before")
			if tc.wantOpaque {
				if !strings.HasPrefix(nextBefore, agentSessionOpaqueCursorPrefix) || len(nextBefore) > maxAgentSessionCursorBytes {
					t.Fatal("empty capped page requires a bounded encrypted continuation")
				}
				if strings.ContainsAny(nextBefore, "+/=") || strings.Contains(nextBefore, store.EncPrefixV2) {
					t.Fatalf("opaque cursor must use URL-safe encoding without enc:v2 prefix, got %q", nextBefore)
				}
				anchor := tc.pages[maxAgentSessionCandidatePages-1][0]
				if strings.Contains(nextBefore, anchor.ID) || strings.Contains(nextBefore, anchor.UpdatedAtTime.Format(time.RFC3339Nano)) {
					t.Fatal("opaque continuation contains a raw candidate anchor")
				}
			} else if nextBefore != tc.wantBefore {
				t.Fatalf("X-Next-Before = %q, want %q", nextBefore, tc.wantBefore)
			}
			if got := w.Header().Get("X-Next-Before-Id"); got != tc.wantID {
				t.Fatalf("X-Next-Before-Id = %q, want %q", got, tc.wantID)
			}
			var body struct {
				Data []service.AgentSession `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if tc.wantID == "" {
				if body.Data == nil || len(body.Data) != 0 {
					t.Fatalf("empty page must contain an empty array, got %s", w.Body.String())
				}
			} else if len(body.Data) != 1 || body.Data[0].ID != tc.wantID {
				t.Fatalf("partial page must contain only its authorized anchor, got %s", w.Body.String())
			}
			if tc.wantOpaque {
				wNext := performRBACRequest(p, false, http.MethodGet, "/api/agent/sessions?limit=2&before="+nextBefore, "", Agent.ListSessions)
				if wNext.Code != http.StatusOK {
					t.Fatalf("opaque continuation status = %d, body = %s", wNext.Code, wNext.Body.String())
				}
				if err := json.Unmarshal(wNext.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if len(body.Data) != 1 || body.Data[0].ID != budgetVisible.ID {
					t.Fatalf("resumed page must contain the later visible row, got %s", wNext.Body.String())
				}
				if len(repo.filters) != maxAgentSessionCandidatePages+2 {
					t.Fatalf("resumed page must recheck the changed scope, got %d queries", len(repo.filters))
				}
				anchor := tc.pages[maxAgentSessionCandidatePages-1][0]
				resumed := repo.filters[maxAgentSessionCandidatePages]
				if resumed.Before == nil || !resumed.Before.Equal(anchor.UpdatedAtTime) || resumed.BeforeID != anchor.ID || resumed.Limit != 2 {
					t.Fatalf("resumed query did not retain its encrypted anchor and limit: %+v", resumed)
				}
				if !repo.filters[0].AllowScheduleSessions || resumed.AllowScheduleSessions || !resumed.EnforceRBACScope || resumed.OwnerUserID != "u-alice" {
					t.Fatal("resumed query must use the current caller's scope")
				}
				if wNext.Header().Get("X-Next-Before-Id") != budgetVisible.ID || wNext.Header().Get("X-Next-Before") != budgetVisible.UpdatedAtTime.Format(time.RFC3339Nano) {
					t.Fatal("resumed visible page must use ordinary visible-anchor headers")
				}
			}
		})
	}
}

type sessionPageTimeoutRepo struct {
	ctrlPerfAgentRepo
	pages   [][]store.AgentSessionRecord
	failAt  int
	failErr error
	calls   int
}

func (r *sessionPageTimeoutRepo) ListSessionsPage(ctx context.Context, filter store.SessionListFilter) ([]store.AgentSessionRecord, bool, error) {
	idx := r.calls
	r.calls++
	if idx == r.failAt {
		<-ctx.Done()
		return nil, false, r.failErr
	}
	pageIdx := min(idx, len(r.pages)-1)
	return r.pages[pageIdx], true, nil
}

func TestAgentSessionOpaqueCursorSecurityAndTimeouts(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1")
	setupChatSecurityEnv(t)

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	alice.PlatformPermissions = []string{"agent.schedule.read"}
	alice.Normalize()
	bob := makeCtrlPrincipal("u-bob", "bob", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})

	base := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	outOfScope := store.AgentSessionRecord{ID: "out-1", OwnerUserID: "u-bob", UpdatedAtTime: base}
	budgetPages := make([][]store.AgentSessionRecord, 0, maxAgentSessionCandidatePages)
	for i := range maxAgentSessionCandidatePages {
		row := outOfScope
		row.UpdatedAtTime = base.Add(-time.Duration(i) * time.Second)
		budgetPages = append(budgetPages, []store.AgentSessionRecord{row})
	}

	repo := &sessionPageCandidates{pages: budgetPages}
	prevRT := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(prevRT) })

	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	origNow := nowAgentSessionCursor
	nowAgentSessionCursor = func() time.Time { return now }
	t.Cleanup(func() { nowAgentSessionCursor = origNow })

	w := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=1", "", Agent.ListSessions)
	if w.Code != http.StatusOK {
		t.Fatalf("unexpected ListSessions code=%d body=%s", w.Code, w.Body.String())
	}
	cursor := w.Header().Get("X-Next-Before")
	if !strings.HasPrefix(cursor, agentSessionOpaqueCursorPrefix) {
		t.Fatalf("expected opaque cursor, got %q", cursor)
	}

	// (a) Cross-user replay must be rejected with 400.
	wBob := performRBACRequest(bob, false, http.MethodGet, "/api/agent/sessions?limit=1&before="+url.QueryEscape(cursor), "", Agent.ListSessions)
	if wBob.Code != http.StatusBadRequest {
		t.Fatalf("cross-user opaque cursor status = %d, want 400", wBob.Code)
	}

	// (b) Tampered, oversized, and expired cursors must return 400.
	tampered := cursor[:len(cursor)-1] + "A"
	if tampered == cursor {
		tampered = cursor[:len(cursor)-1] + "B"
	}
	if wTamper := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?before="+url.QueryEscape(tampered), "", Agent.ListSessions); wTamper.Code != http.StatusBadRequest {
		t.Fatalf("tampered cursor status = %d, want 400", wTamper.Code)
	}
	oversized := agentSessionOpaqueCursorPrefix + strings.Repeat("a", maxAgentSessionCursorBytes)
	if wLarge := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?before="+url.QueryEscape(oversized), "", Agent.ListSessions); wLarge.Code != http.StatusBadRequest {
		t.Fatalf("oversized cursor status = %d, want 400", wLarge.Code)
	}
	now = now.Add(agentSessionCursorTTL + time.Second)
	if wExp := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?before="+url.QueryEscape(cursor), "", Agent.ListSessions); wExp.Code != http.StatusBadRequest {
		t.Fatalf("expired cursor status = %d, want 400", wExp.Code)
	}
	now = now.Add(-(agentSessionCursorTTL + time.Second))

	// (c) HA mode without Cipher must fail closed (500) rather than falling back to ephemeral/admin keys.
	repo.filters = nil
	service.SetHARuntime(&service.HARuntime{Agent: repo, HAEnabled: true, Cipher: nil})
	if wHA := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=1", "", Agent.ListSessions); wHA.Code != http.StatusInternalServerError {
		t.Fatalf("HA without Cipher status = %d, want 500", wHA.Code)
	}

	// (d) Scan-budget deadline expiry on attempt > 0 emits an opaque continuation even when wrapped as ErrLockTimeout,
	// whereas attempt == 0 expiry fails closed with 500.
	cipher, err := store.NewSecretCipher("test-secret-key-at-least-16-bytes")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		failAt  int
		failErr error
		wantErr bool
	}{
		{name: "attempt0_deadline_fails", failAt: 0, failErr: context.DeadlineExceeded, wantErr: true},
		{name: "attempt1_deadline_continues", failAt: 1, failErr: context.DeadlineExceeded},
		{name: "attempt1_pg_57014_continues", failAt: 1, failErr: fmt.Errorf("%w: canceling statement due to statement timeout (57014)", store.ErrLockTimeout)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tRepo := &sessionPageTimeoutRepo{
				pages:   budgetPages,
				failAt:  tc.failAt,
				failErr: tc.failErr,
			}
			service.SetHARuntime(&service.HARuntime{Agent: tRepo, HAEnabled: true, Cipher: cipher})
			wRec := performRBACRequest(alice, false, http.MethodGet, "/api/agent/sessions?limit=1", "", func(c *gin.Context) {
				items, hasMore, nextBefore, lErr := listVisibleAgentSessionsWithBudget(c, store.SessionListFilter{
					EnforceRBACScope: true,
					OwnerUserID:      "u-alice",
					Limit:            1,
				}, 15*time.Millisecond)
				if lErr != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"msg": "获取会话列表失败"})
					return
				}
				c.Header("X-Has-More", fmt.Sprintf("%t", hasMore && nextBefore != ""))
				if hasMore && nextBefore != "" {
					c.Header("X-Next-Before", nextBefore)
				}
				c.JSON(http.StatusOK, gin.H{"data": items})
			})
			if tc.wantErr {
				if wRec.Code != http.StatusInternalServerError {
					t.Fatalf("expected 500, got %d body=%s", wRec.Code, wRec.Body.String())
				}
				return
			}
			if wRec.Code != http.StatusOK || wRec.Header().Get("X-Has-More") != "true" || !strings.HasPrefix(wRec.Header().Get("X-Next-Before"), agentSessionOpaqueCursorPrefix) {
				t.Fatalf("expected 200 with opaque cursor, got code=%d hasMore=%q nextBefore=%q", wRec.Code, wRec.Header().Get("X-Has-More"), wRec.Header().Get("X-Next-Before"))
			}
		})
	}
}

func TestAlertReportsControllerList_RBACPushdown600Unauthorized(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	savedInvest := service.AgentInvest
	t.Cleanup(func() { service.AgentInvest = savedInvest })

	repo := &ctrlPerfAgentRepo{}
	prevRT := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(prevRT) })

	tmpDir := t.TempDir()
	providers, err := service.NewAgentProviderStore(filepath.Join(tmpDir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := service.NewAgentAlertReportStore(filepath.Join(tmpDir, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.AgentInvest = service.NewAgentInvestigator(&service.AgentService{Providers: providers}, reports, time.Minute, 0)

	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 600; i++ {
		repo.reports = append(repo.reports, store.AgentAlertReportRecord{
			ID: fmt.Sprintf("rep-prod2-%03d", i), Fingerprint: fmt.Sprintf("fp-p-%d", i),
			StartsAt: "2026-11-25T10:00:00Z", AlertName: "Prod2Alert", Severity: "critical",
			Cluster: "PROD-2", Labels: map[string]string{"cluster": "PROD-2", "alertname": "Prod2Alert"},
			Status: service.AlertReportDone, CreatedAt: base.Add(time.Duration(i+10) * time.Second),
		})
	}
	repo.reports = append(repo.reports,
		store.AgentAlertReportRecord{
			ID: "rep-tst-1", Fingerprint: "fp-t-1", StartsAt: "2026-11-25T09:00:00Z",
			AlertName: "TstAlert1", Severity: "warning", Cluster: "TST-1",
			Labels: map[string]string{"cluster": "TST-1", "alertname": "TstAlert1"},
			Status: service.AlertReportDone, CreatedAt: base.Add(2 * time.Second),
		},
		store.AgentAlertReportRecord{
			ID: "rep-tst-2", Fingerprint: "fp-t-2", StartsAt: "2026-11-25T08:00:00Z",
			AlertName: "TstAlert2", Severity: "warning", Cluster: "",
			Labels: map[string]string{"alertname": "TstAlert2"},
			Status: service.AlertReportDone, CreatedAt: base.Add(1 * time.Second),
		},
	)

	alice := makeCtrlPrincipal("u-alice", "alice", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.read"}},
	})
	w := performRBACRequest(alice, false, http.MethodGet, "/api/alerts/reports?limit=10", "", AlertReports.ListReports)
	if w.Code != http.StatusOK {
		t.Fatalf("ListReports code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Items []service.AlertReport `json:"items"`
			Total int                   `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Total != 2 || len(resp.Data.Items) != 2 || resp.Data.Items[0].ID != "rep-tst-1" || resp.Data.Items[1].ID != "rep-tst-2" {
		t.Fatalf("expected 2 TST-1 reports despite 600 newer PROD-2 reports, got %+v", resp.Data)
	}
	if !repo.lastReportFilter.RestrictClusters || repo.lastReportFilter.Limit != 10 {
		t.Fatalf("expected SQL pushdown RestrictClusters=true Limit=10, got %+v", repo.lastReportFilter)
	}
}

func TestAgentListSessionsAndAlertReports_RetiredAndWhitespaceClusterAlignment(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV")
	_, _, _, _ = setupChatSecurityEnv(t)

	savedInvest := service.AgentInvest
	t.Cleanup(func() { service.AgentInvest = savedInvest })

	repo := &ctrlPerfAgentRepo{}
	prevRT := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{Agent: repo})
	t.Cleanup(func() { service.SetHARuntime(prevRT) })

	tmpDir := t.TempDir()
	providers, _ := service.NewAgentProviderStore(filepath.Join(tmpDir, "providers.json"))
	reports, _ := service.NewAgentAlertReportStore(filepath.Join(tmpDir, "reports.json"))
	service.AgentInvest = service.NewAgentInvestigator(&service.AgentService{Providers: providers}, reports, time.Minute, 0)
	sessStore, err := service.NewAgentSessionStore(filepath.Join(tmpDir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Agent.Sessions = sessStore

	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	repo.sessions = []store.AgentSessionRecord{
		{ID: "s-ret", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: "RETIRED-PROD", Title: "retired", UpdatedAt: now.Format(time.RFC3339), UpdatedAtTime: now},
		{ID: "s-ws", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: " TST-1 ", Title: "ws", UpdatedAt: now.Add(-time.Second).Format(time.RFC3339), UpdatedAtTime: now.Add(-time.Second)},
		{ID: "s-blank", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: "   ", Title: "blank", UpdatedAt: now.Add(-2 * time.Second).Format(time.RFC3339), UpdatedAtTime: now.Add(-2 * time.Second)},
	}
	repo.reports = []store.AgentAlertReportRecord{
		{ID: "rep-ws", Fingerprint: "fp-ws", StartsAt: "2026-11-26T08:00:00Z", AlertName: "WsAlert", Cluster: " TST-1 ", Labels: map[string]string{"cluster": " TST-1 ", "alertname": "WsAlert"}, Status: service.AlertReportDone, CreatedAt: now},
		{ID: "rep-blank", Fingerprint: "fp-blank", StartsAt: "2026-11-26T07:59:00Z", AlertName: "BlankAlert", Cluster: "   ", Labels: map[string]string{"cluster": "   ", "alertname": "BlankAlert"}, Status: service.AlertReportDone, CreatedAt: now.Add(-time.Second)},
	}

	// 1. Default cluster user sees whitespace TST-1 and blank, but NOT RETIRED-PROD (consistent across list & detail)
	tstUser := makeCtrlPrincipal("u-tst", "tst", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat", "alert.read"}},
	})
	wTst := performRBACRequest(tstUser, false, http.MethodGet, "/api/agent/sessions?limit=10", "", Agent.ListSessions)
	if wTst.Code != http.StatusOK || strings.Contains(wTst.Body.String(), "s-ret") || !strings.Contains(wTst.Body.String(), "s-ws") || !strings.Contains(wTst.Body.String(), "s-blank") {
		t.Fatalf("unexpected tstUser ListSessions: code=%d body=%s", wTst.Code, wTst.Body.String())
	}
	if service.CanPrincipalReadSession(&service.AgentSession{ID: "s-ret", OwnerUserID: "system:investigate", Kind: service.AgentSessionKindInvestigate, SourceCluster: "RETIRED-PROD"}, tstUser) {
		t.Fatal("tstUser detail check must also deny RETIRED-PROD")
	}

	// 2. Retired-cluster user (active agent.chat on DEV + alert.read on RETIRED-PROD, no TST-1 alert.read) sees s-ret in ListSessions (no silent drop in second-stage FilterAgentSessionsForCtx)
	retUser := makeCtrlPrincipal("u-ret", "ret", false, map[string]*store.ClusterGrant{
		"DEV":          {ClusterPermissions: []string{"agent.chat"}},
		"RETIRED-PROD": {ClusterPermissions: []string{"alert.read"}},
	})
	wRet := performRBACRequest(retUser, false, http.MethodGet, "/api/agent/sessions?limit=10", "", Agent.ListSessions)
	if wRet.Code != http.StatusOK || !strings.Contains(wRet.Body.String(), "s-ret") || strings.Contains(wRet.Body.String(), "s-ws") {
		t.Fatalf("unexpected retUser ListSessions: code=%d body=%s", wRet.Code, wRet.Body.String())
	}

	// 3. Alert reports list returns whitespace-padded TST-1 and blank-whitespace clusters consistently with GetReport
	wRep := performRBACRequest(tstUser, false, http.MethodGet, "/api/alerts/reports?limit=10", "", AlertReports.ListReports)
	if wRep.Code != http.StatusOK || !strings.Contains(wRep.Body.String(), "rep-ws") || !strings.Contains(wRep.Body.String(), "rep-blank") {
		t.Fatalf("expected whitespace/blank cluster reports visible in ListReports, got code=%d body=%s", wRep.Code, wRep.Body.String())
	}
}
