package service

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type turnPolicyStore interface {
	SaveMemoryPolicy(context.Context, string, string, string, store.TurnMemoryPolicy) error
	SessionAllowsConsolidation(context.Context, string) bool
}

func (s *AgentTurnMemoryRecallService) SessionAllowsConsolidation(ctx context.Context, sid string) bool {
	if s == nil || sid == "" {
		return false
	}
	if r := s.activeRepo(); r != nil {
		db, ok := r.(turnPolicyStore)
		return ok && db.SessionAllowsConsolidation(ctx, sid)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.records[sid] {
		if r.Policy.Disabled || !r.Policy.AllowConsolidation {
			return false
		}
	}
	return len(s.records[sid]) > 0
}

func (s *AgentTurnMemoryRecallService) saveTurnPolicy(ctx context.Context, sc *AgentExecutionScope, t *turnMemoryPolicy) error {
	if s == nil {
		return nil
	}
	p := store.TurnMemoryPolicy{PolicyRevision: sc.MemoryPolicyRevision, PreferenceRevision: sc.MemoryPreferenceRevision, PlatformRevision: t.platform.EffectiveRevision, Disabled: sc.MemoryDisabled,
		AllowConsolidation: !sc.MemoryDisabled && !t.platform.Degraded && sc.SystemKind != ""}
	if r := s.activeRepo(); r != nil {
		if db, ok := r.(turnPolicyStore); ok {
			return db.SaveMemoryPolicy(ctx, sc.SessionID, sc.TurnID, sc.UserID, p)
		}
		return store.ErrConflict
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.ensureSessionBucketLocked(sc.SessionID)
	if cur := b[sc.TurnID]; cur != nil {
		if cur.UserID != sc.UserID {
			return store.ErrConflict
		}
		cur.Policy.AllowConsolidation = cur.Policy.AllowConsolidation && p.AllowConsolidation
		cur.Policy.Disabled = cur.Policy.Disabled || p.Disabled
	} else {
		b[sc.TurnID] = &store.AgentTurnMemoryRecallRecord{SessionID: sc.SessionID, TurnID: sc.TurnID, UserID: sc.UserID, Policy: p, Recalls: []store.TurnMemoryRecallItem{}, Saved: []store.TurnMemorySavedItem{}}
	}
	return nil
}

func memoryScopeMatches(c, n, cluster, namespace string) bool {
	return (c == "" || c == cluster) && (n == "" || c != "" && n == namespace)
}
func experienceApplicable(e store.AgentTroubleshootingExperienceRecord, cluster, namespace string, now time.Time) bool {
	if e.Status != store.ExperienceStatusPublished || !memoryScopeMatches(e.ClusterScope, e.NamespaceScope, cluster, namespace) {
		return false
	}
	if e.ExpiresAt == "" {
		return false
	}
	when, err := time.Parse(time.RFC3339Nano, e.ExpiresAt)
	return err == nil && when.After(now)
}

func memoryScope(sc *AgentExecutionScope, live *store.Principal, cluster string) (string, string) {
	if sc == nil {
		return "", ""
	}
	cluster = firstNonEmptyTrimmed(StripDefaultClusterAlias(sc.TargetCluster), StripDefaultClusterAlias(cluster), sc.boundSingleCluster())
	super := sc.IsSuperAdmin && (live == nil || live.IsSuperAdmin || live.Breakglass)
	if cluster == "" || !scopeAllowsExplicitCluster(sc, live, cluster, super) {
		return "", ""
	}
	ns := sc.MemoryNamespace
	if !sc.IsSuperAdmin && sc.SystemKind == "" && !sc.AllNamespaces && !stringSliceContains(sc.AllowedNamespaces, ns) {
		ns = ""
	}
	if live != nil && !live.IsSuperAdmin && !live.Breakglass && !PrincipalAllNamespacesAllowed(live, cluster, "") && !stringSliceContains(PrincipalAllowedNamespaces(live, cluster, ""), ns) {
		ns = ""
	}
	return cluster, ns
}

func personalForScope(rows []store.AgentPersonalMemoryRecord, cluster, ns string, now time.Time) []store.AgentPersonalMemoryRecord {
	out := make([]store.AgentPersonalMemoryRecord, 0, len(rows))
	for _, r := range rows {
		if store.PersonalMemoryUsable(r, now) && memoryScopeMatches(r.ClusterScope, r.NamespaceScope, cluster, ns) {
			out = append(out, r)
		}
	}
	return out
}

func selectPersonal(rows []store.AgentPersonalMemoryRecord, message string, m *ThreeLayerMemoryContext) {
	q := strings.ToLower(message)
	terms := NormalizeExplicitMemoryQuery(q).Terms
	scores := map[string]int{}
	for _, r := range rows {
		if r.Kind == store.PersonalMemoryKindInstruction {
			m.PersonalInstructions = append(m.PersonalInstructions, r)
			continue
		}
		if q == "" {
			continue
		}
		title := strings.ToLower(r.Title)
		body := strings.ToLower(r.Content + " " + r.EntityKey)
		score := 0
		for _, v := range append([]string{title}, r.Tags...) {
			v = strings.ToLower(strings.TrimSpace(v))
			if utf8.RuneCountInString(v) >= 2 && strings.Contains(q, v) {
				score += 8
			}
		}
		for _, v := range terms {
			token := strings.ToLower(v)
			if strings.Contains(title, token) {
				score += 4
			}
			if strings.Contains(body, token) {
				score += 2
			}
		}
		if score > 0 {
			scores[r.ID] = score
			m.PersonalNotes = append(m.PersonalNotes, r)
		}
	}
	sort.SliceStable(m.PersonalNotes, func(i, j int) bool {
		a, b := m.PersonalNotes[i], m.PersonalNotes[j]
		if scores[a.ID] != scores[b.ID] {
			return scores[a.ID] > scores[b.ID]
		}
		if (a.NamespaceScope != "") != (b.NamespaceScope != "") {
			return a.NamespaceScope != ""
		}
		if (a.ClusterScope != "") != (b.ClusterScope != "") {
			return a.ClusterScope != ""
		}
		if a.LastVerifiedAt != b.LastVerifiedAt {
			return a.LastVerifiedAt > b.LastVerifiedAt
		}
		return a.ID < b.ID
	})
}

func (s *AgentService) turnMemoryPrompt(ctx context.Context, t *turnMemoryPolicy, sc *AgentExecutionScope, cluster, message string, emit func(string, json.RawMessage)) string {
	if !sc.MemoryDisabled && sc.MemoryPolicyRevision != 0 && !s.memoryPolicyCurrent(ctx, sc) {
		return formatThreeLayerMemoryPrompt(&ThreeLayerMemoryContext{PlatformPolicy: t.platform.Content})
	}
	cluster, ns := memoryScope(sc, nil, cluster)
	return s.selectedMemoryPrompt(ctx, sc.UserID, cluster, ns, message, sc.SessionID, sc.TurnID, sc.MemoryDisabled, sc.PersonalMemoryDisabled, t, emit)
}

func (t *turnMemoryPolicy) warn(reason string) {
	if t.warning != "" {
		t.warning += "。"
	}
	t.warning += reason
}
