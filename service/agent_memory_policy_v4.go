package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/store"
	"maps"
	"os"
	"strings"
	"time"
)

type sessionPolicyRepo interface {
	MemoryPolicy(context.Context, string, string, *bool, int64) (store.MemorySessionPolicy, error)
}

func (s *AgentMemoryInboxService) loadSessionPolicies() error {
	data, err := os.ReadFile(s.prefsFile + ".sessions")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &s.policies); err != nil {
		return err
	}
	if s.policies == nil {
		return store.ErrValidation
	}
	return nil
}

// SessionPolicy reads when disabled=nil. Only an explicit CAS may re-enable memory.
func (s *AgentMemoryInboxService) SessionPolicy(ctx context.Context, uid, sid string, disabled *bool, expected int64) (store.MemorySessionPolicy, error) {
	closed := store.MemorySessionPolicy{Disabled: true}
	if s == nil || uid == "" || sid == "" || disabled != nil && !*disabled && expected < 1 {
		return closed, store.ErrValidation
	}
	if repo := s.activeRepo(); repo != nil {
		if pg, ok := repo.(sessionPolicyRepo); ok {
			return pg.MemoryPolicy(ctx, uid, sid, disabled, expected)
		}
		return closed, store.ErrConflict
	}
	if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
		return closed, store.ErrConflict
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policyLoadErr != nil {
		return closed, s.policyLoadErr
	}
	p := s.policies[sid][uid]
	if p.Revision == 0 {
		p.Revision = 1
	}
	if expected > 0 && p.Revision != expected {
		return p, store.ErrConflict
	}
	if disabled == nil || p.Disabled == *disabled {
		return p, nil
	}
	p.Disabled = *disabled
	p.Revision++
	next := maps.Clone(s.policies)
	if next == nil {
		next = map[string]map[string]store.MemorySessionPolicy{}
	}
	next[sid] = maps.Clone(next[sid])
	if next[sid] == nil {
		next[sid] = map[string]store.MemorySessionPolicy{}
	}
	next[sid][uid] = p
	if s.prefsFile != "" {
		if err := writeAtomicJSON0600(s.prefsFile+".sessions", next); err != nil {
			return closed, err
		}
	}
	s.policies = next
	return p, nil
}

func (s *AgentMemoryInboxService) forgetSessionPolicy(sid string) error {
	if s == nil || s.activeRepo() != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.policies[sid]; !ok {
		return nil
	}
	next := maps.Clone(s.policies)
	delete(next, sid)
	if s.prefsFile != "" {
		if err := writeAtomicJSON0600(s.prefsFile+".sessions", next); err != nil {
			return err
		}
	}
	s.policies = next
	return nil
}

type turnMemoryPolicy struct {
	endEvidence func()
	blockWrites bool
	platform    PlatformPolicySnapshot
	session     store.MemorySessionPolicy
	prefs       store.PersonalMemoryPreferences
	namespace   string
	shared      bool
	warning     string
}

func (s *AgentService) resolveTurnMemory(ctx context.Context, req *AgentChatRequest, sess *AgentSession, uid string) *turnMemoryPolicy {
	t := &turnMemoryPolicy{session: store.MemorySessionPolicy{Disabled: true}, shared: IsSystemSession(sess) || uid != sess.OwnerUserID, namespace: sess.SourceNamespace}
	if req.Context != nil && req.Context.Namespace != "" {
		t.namespace = strings.TrimSpace(req.Context.Namespace)
	}
	if s.MemoryV2 != nil {
		t.platform = s.EffectivePlatformPolicy(ctx)
		t.warning = t.platform.Warning
	}
	if req.ExecutionScope == nil && IsSystemSession(sess) && uid == "" {
		t.session.Disabled = req.MemoryDisabled
		return t
	}
	if uid == "" || s.MemoryInbox == nil || req.ExecutionScope == nil || req.ExecutionScope.UserID != uid {
		return t
	}
	var disable *bool
	if req.MemoryDisabled {
		v := true
		disable = &v
	}
	policy, err := s.MemoryInbox.SessionPolicy(ctx, uid, sess.ID, disable, 0)
	if err == nil {
		t.prefs, err = s.MemoryInbox.GetUserMemoryPreferences(ctx, uid)
	}
	if err != nil {
		t.warning = "记忆设置不可用，本轮已停用记忆，请重试"
		return t
	}
	t.session = policy
	return t
}

func (t *turnMemoryPolicy) apply(sc *AgentExecutionScope) {
	if t == nil || sc == nil {
		return
	}
	sc.MemoryDisabled = t.session.Disabled
	sc.MemoryPolicyRevision = t.session.Revision
	sc.MemoryPreferenceRevision = t.prefs.Revision
	sc.MemoryNamespace = t.namespace
	sc.PersonalMemoryDisabled = t.shared || sc.MemoryDisabled || isUnattendedExecutionScope(sc) || sc.SystemKind != "" || sc.UserID == ""
	sc.MemoryWriteBlocked = t.blockWrites || sc.PersonalMemoryDisabled || MemoryV4ReadOnly() || t.platform.Degraded || sc.PermissionMode == "plan"
	sc.AutoMemoryEnabled = t.prefs.AutoMemoryEnabled && !sc.MemoryWriteBlocked
	if sc.MemoryWriteBlocked {
		sc.AllowMemoryWrite = false
	}
	tools := make([]string, 0, len(sc.AllowedMCPTools))
	for _, name := range sc.AllowedMCPTools {
		if memoryToolAllowed(sc, name) {
			tools = append(tools, name)
		}
	}
	sc.AllowedMCPTools = tools
}

func memoryToolAllowed(sc *AgentExecutionScope, name string) bool {
	n := stripMCPToolPrefix(name)
	if !isMemoryMCPTool(n) {
		return true
	}
	if sc == nil || sc.MemoryDisabled {
		return false
	}
	shared := sc.PersonalMemoryDisabled || isUnattendedExecutionScope(sc) || sc.SystemKind != ""
	if strings.HasPrefix(n, "personal_memory_") && (shared || sc.UserID == "") {
		return false
	}
	return !isMemoryWriteMCPTool(n) || (!shared && !sc.MemoryWriteBlocked && sc.PermissionMode != "plan")
}

func (s *AgentService) memoryPolicyCurrent(ctx context.Context, sc *AgentExecutionScope) bool {
	if sc == nil || sc.MemoryDisabled {
		return false
	}
	if sc.MemoryPolicyRevision == 0 {
		return sc.SystemKind != ""
	}
	if s == nil || s.MemoryInbox == nil {
		return false
	}
	p, err := s.MemoryInbox.SessionPolicy(ctx, sc.UserID, sc.SessionID, nil, 0)
	if err != nil || p.Disabled || p.Revision != sc.MemoryPolicyRevision {
		return false
	}
	pref, err := s.MemoryInbox.GetUserMemoryPreferences(ctx, sc.UserID)
	return err == nil && pref.Revision == sc.MemoryPreferenceRevision
}

// Legacy user turns do not carry the policy revision required to read or write memory.
func memoryToolPolicyCurrent(ctx context.Context, sc *AgentExecutionScope) bool {
	if sc.MemoryPolicyRevision == 0 && sc.SessionID == "" {
		return true
	}
	return Agent.memoryPolicyCurrent(ctx, sc)
}

// Keep standalone preference updates outside the final write's critical section.
func (s *AgentService) mutateTurnMemory(ctx context.Context, sc *AgentExecutionScope, m store.PersonalMemoryMutation) (*store.AgentPersonalMemoryRecord, error) {
	if !s.memoryPolicyCurrent(ctx, sc) || sc.MemoryWriteBlocked || sc.PersonalMemoryDisabled {
		return nil, store.ErrConflict
	}
	m.PolicyRevision = sc.MemoryPolicyRevision
	m.PreferenceRevision = sc.MemoryPreferenceRevision
	m.SessionID = sc.SessionID
	m.TurnID = sc.TurnID
	if MemoryV4ReadOnly() {
		return nil, store.ErrConflict
	}
	return s.MemoryV2.MutatePersonalMemory(ctx, sc.UserID, m)
}

// A database-wide gate allows operators to drain old writers before enabling V4.
// The local switch may only reduce access.
func MemoryV4ReadOnly() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUBEA_MEMORY_V4_MODE"))) {
	case "", "active":
	default:
		return true
	}
	rt := GetHARuntime()
	if rt == nil || !rt.HAEnabled && rt.Postgres == nil {
		return false
	}
	if rt.Postgres == nil || rt.Postgres.DB() == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var mode string
	return rt.Postgres.DB().QueryRowContext(ctx, `SELECT mode FROM agent_memory_rollout WHERE singleton`).Scan(&mode) != nil || mode != "active"
}
