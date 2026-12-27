package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	PersonalMemoryActive      = "active"
	PersonalMemoryContested   = "contested"
	PersonalMemoryArchived    = "archived"
	PersonalMemoryInvalidated = "invalidated"
)

type PersonalMemoryConflict struct {
	ProposedAction  string   `json:"proposed_action"`
	ProposedTitle   string   `json:"proposed_title"`
	ProposedContent string   `json:"proposed_content"`
	ProposedTags    []string `json:"proposed_tags"`
	Reason          string   `json:"reason"`
	EvidenceSummary string   `json:"evidence_summary"`
	BaseRevision    int64    `json:"base_revision"`
	DetectedAt      string   `json:"detected_at"`
}

type PersonalMemoryRevision struct {
	MemoryID        string                     `json:"memory_id"`
	Revision        int64                      `json:"revision"`
	ParentRevision  int64                      `json:"parent_revision"`
	OperationID     string                     `json:"operation_id"`
	Op              string                     `json:"op"`
	ActorKind       string                     `json:"actor_kind"`
	Before          *AgentPersonalMemoryRecord `json:"before"`
	After           *AgentPersonalMemoryRecord `json:"after"`
	Reason          string                     `json:"reason"`
	EvidenceSummary string                     `json:"evidence_summary"`
	SessionID       string                     `json:"session_id,omitempty"`
	TurnID          string                     `json:"turn_id,omitempty"`
	CreatedAt       string                     `json:"created_at"`
}

// PersonalMemoryMutation 只能由服务端构造，ActorKind 和 UserConfirmed 不接受模型或客户端自报。
type PersonalMemoryMutation struct {
	Record                                               AgentPersonalMemoryRecord
	Action, ActorKind, OperationID                       string
	SessionID, TurnID, Reason, EvidenceSummary, Decision string
	ExpectedRevision, TargetRevision                     int64
	PolicyRevision, PreferenceRevision                   int64
	UserConfirmed                                        bool
	VerifiedByTool                                       bool
	HygieneGroup                                         []HygieneMember
}

type PersonalMemoryV4Repository interface {
	MutatePersonalMemory(context.Context, string, PersonalMemoryMutation) (*AgentPersonalMemoryRecord, error)
	ListPersonalMemoriesV4(context.Context, string, string, string) ([]AgentPersonalMemoryRecord, error)
	GetPersonalMemoryV4(context.Context, string, string) (*AgentPersonalMemoryRecord, error)
	ListPersonalMemoryRevisions(context.Context, string, string, int64, int) ([]PersonalMemoryRevision, error)
}

type PersonalMemoryReceipt struct {
	RequestHash string `json:"request_hash"`
	MemoryID    string `json:"memory_id"`
	Revision    int64  `json:"revision"`
	ResultCode  string `json:"result_code"`
}

func PersonalBaseline(old AgentPersonalMemoryRecord) PersonalMemoryRevision {
	return PersonalMemoryRevision{MemoryID: old.ID, Revision: old.Revision, After: &old, OperationID: "baseline-" + old.ID, Op: "baseline", ActorKind: "legacy", CreatedAt: old.UpdatedAt}
}

// 删除后只保留无法反推出原文的抑制信息。历史修订和待核对值也需要覆盖。
func PersonalDeletionMarkers(rec AgentPersonalMemoryRecord, history []PersonalMemoryRevision, now time.Time) []PersonalMemoryTombstone {
	seen := map[PersonalMemoryTombstone]bool{}
	stamp := now.UTC().Format(time.RFC3339Nano)
	add := func(r AgentPersonalMemoryRecord) {
		seen[r.Tombstone(stamp)] = true
		if c := r.ConflictNote; c != nil && c.ProposedContent != "" {
			r.Title, r.Content = c.ProposedTitle, c.ProposedContent
			seen[r.Tombstone(stamp)] = true
		}
	}
	add(rec)
	for _, h := range history {
		if h.Before != nil {
			add(*h.Before)
		}
		if h.After != nil {
			add(*h.After)
		}
	}
	out := make([]PersonalMemoryTombstone, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	return out
}

type PersonalMemoryTombstone struct {
	ClusterScope   string `json:"cluster_scope"`
	NamespaceScope string `json:"namespace_scope"`
	ContentHash    string `json:"content_hash"`
	EntityHash     string `json:"entity_hash"`
	SourceHash     string `json:"source_hash"`
	DeletedAt      string `json:"deleted_at"`
}

// PersonalDeadline 只在读取时计算复核截止日。不要把推导值写回显式过期时间。
func (r AgentPersonalMemoryRecord) PersonalDeadline() string {
	if r.Kind != PersonalMemoryKindNote || r.UserEdited || r.Status == "" {
		return r.ExpiresAt
	}
	at := r.LastVerifiedAt
	if at == "" {
		at = r.CreatedAt
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}.UTC().Format(time.RFC3339)
	}
	deadline := t.Add(90 * 24 * time.Hour)
	if r.ExpiresAt != "" {
		earlier, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
		if err != nil || !deadline.Before(earlier) {
			return r.ExpiresAt
		}
	}
	return deadline.UTC().Format(time.RFC3339Nano)
}

func PersonalMemoryUsable(r AgentPersonalMemoryRecord, now time.Time) bool {
	if r.Status != "" && r.Status != PersonalMemoryActive || r.ConflictNote != nil {
		return false
	}
	for _, raw := range []string{r.ValidTo, r.PersonalDeadline()} {
		if raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || !now.Before(t) {
			return false
		}
	}
	return true
}

func (m PersonalMemoryMutation) IsUser() bool {
	return m.ActorKind == "user" || m.ActorKind == MemorySourceKindAgentTool && m.UserConfirmed
}

func (m PersonalMemoryMutation) RequestHash() string {
	raw, _ := json.Marshal(m)
	return HashToken(string(raw))
}

// ValidFactScope shares scope checks between HTTP, automatic extraction and MCP.
// A manual legacy note may have no structured key or use an opaque application key.
func (r AgentPersonalMemoryRecord) ValidFactScope(strict bool) bool {
	key, _, _ := strings.Cut(r.EntityKey, "/")
	switch key {
	case "preference", "instruction", "workflow", "user", "style":
		return !strict || r.ClusterScope == "" && r.NamespaceScope == ""
	case "project", "alias", "glossary", "term":
		return r.NamespaceScope == "" || r.ClusterScope != ""
	case "cluster":
		return r.ClusterScope != ""
	case "service", "deployment", "statefulset", "daemonset", "job", "ingress", "pod", "workload", "namespace":
		return r.ClusterScope != "" && r.NamespaceScope != ""
	default:
		return !strict || r.ClusterScope != "" && r.NamespaceScope != ""
	}
}

// NormalizePersonalMutation 清除外部传入的归属、置信来源、锁与时间戳，仅保留允许提交的业务字段。
func NormalizePersonalMutation(uid string, m PersonalMemoryMutation) (PersonalMemoryMutation, error) {
	invalid := func(field string) (PersonalMemoryMutation, error) {
		return m, fmt.Errorf("%w: invalid %s", ErrValidation, field)
	}
	uid = strings.TrimSpace(uid)
	m.SessionID, m.TurnID = strings.TrimSpace(m.SessionID), strings.TrimSpace(m.TurnID)
	m.OperationID = strings.TrimSpace(m.OperationID)
	if uid == "" || len(uid) > 64 || len(m.SessionID) > 64 || len(m.TurnID) > 64 || (m.SessionID == "") != (m.TurnID == "") || len(m.OperationID) > 160 {
		return invalid("source")
	}
	r := m.Record
	m.Record = AgentPersonalMemoryRecord{
		ID: strings.TrimSpace(r.ID), UserID: uid, Kind: strings.TrimSpace(r.Kind),
		Title: strings.TrimSpace(r.Title), Content: strings.TrimSpace(r.Content), Tags: nonNilStrings(r.Tags),
		EntityKey: strings.ToLower(strings.Join(strings.Fields(r.EntityKey), " ")), ClusterScope: strings.TrimSpace(r.ClusterScope),
		NamespaceScope: strings.TrimSpace(r.NamespaceScope), Confidence: r.Confidence,
		ExpiresAt: strings.TrimSpace(r.ExpiresAt),
	}
	r = m.Record
	if (m.Action == "create" || m.Action == "user_edit" || m.Action == "correct" || m.Action == "extend") && !r.ValidFactScope(false) {
		return invalid("scope")
	}
	if len(r.ID) > 64 || utf8.RuneCountInString(r.Title) > 255 || utf8.RuneCountInString(r.EntityKey) > 160 || len(r.ClusterScope) > 128 || len(r.NamespaceScope) > 128 || (r.NamespaceScope != "" && r.ClusterScope == "") || !(r.Confidence >= 0 && r.Confidence <= 1) {
		return invalid("record")
	}
	if r.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, r.ExpiresAt); err != nil {
			return invalid("expires_at")
		}
	}
	switch m.ActorKind {
	case "user":
		switch m.Action {
		case "create", "user_edit", "delete", "resolve_conflict", "restore", "rollback", "undo":
		default:
			return invalid("action")
		}
	case MemorySourceKindAgentTool, MemorySourceKindAutoExtract:
		switch m.Action {
		case "create", "correct", "extend", "invalidate":
		default:
			return invalid("action")
		}
	case "hygiene":
		if m.Action != "hygiene_archive" && m.Action != "hygiene_merge" {
			return invalid("action")
		}
		if m.Action == "hygiene_merge" && (len(m.HygieneGroup) < 2 || m.OperationID != hygieneGroupID(m.HygieneGroup)) {
			return invalid("hygiene_group")
		}
	default:
		return invalid("actor")
	}
	if m.Action == "create" {
		if r.ID != "" || m.ExpectedRevision != 0 {
			return invalid("create")
		}
		if r.Kind == "" {
			m.Record.Kind = PersonalMemoryKindNote
		}
	} else if r.ID == "" || m.ExpectedRevision <= 0 {
		return invalid("expected_revision")
	}
	if m.Action == "rollback" && m.TargetRevision <= 0 || m.Action == "undo" && m.SessionID == "" {
		return invalid("revision")
	}
	switch m.Action {
	case "create", "user_edit", "correct", "extend":
		if r.Content == "" || r.Kind != "" && r.Kind != PersonalMemoryKindNote && r.Kind != PersonalMemoryKindInstruction {
			return invalid("content")
		}
	}
	if m.OperationID == "" {
		if m.SessionID != "" {
			m.OperationID = HashToken(fmt.Sprintf("%q/%q/%q/%q/%q/%q/%q/%d", m.SessionID, m.TurnID, m.Action, r.ClusterScope, r.NamespaceScope, r.EntityKey, r.ID, m.ExpectedRevision))
		} else {
			m.OperationID = uuid.NewString()
		}
	}
	return m, nil
}

func (r AgentPersonalMemoryRecord) Tombstone(at string) PersonalMemoryTombstone {
	t := PersonalMemoryTombstone{ClusterScope: r.ClusterScope, NamespaceScope: r.NamespaceScope, ContentHash: ComputeMemoryContentHash(r.Title, r.Content), DeletedAt: at}
	if r.EntityKey != "" {
		t.EntityHash = HashToken(r.EntityKey)
	}
	if r.SourceSessionID != "" && r.SourceTurnID != "" {
		t.SourceHash = HashToken(r.SourceSessionID + "\x00" + r.SourceTurnID)
	}
	return t
}

func (t PersonalMemoryTombstone) Suppresses(proposed PersonalMemoryTombstone) bool {
	if t.ClusterScope == "" && t.NamespaceScope == "" && t.EntityHash == "" && t.SourceHash == "" {
		return t.ContentHash == proposed.ContentHash
	}
	if t.ClusterScope != proposed.ClusterScope || t.NamespaceScope != proposed.NamespaceScope {
		return false
	}
	return t.ContentHash == proposed.ContentHash || t.EntityHash != "" && t.EntityHash == proposed.EntityHash || t.SourceHash != "" && t.SourceHash == proposed.SourceHash
}

func (m PersonalMemoryMutation) NewRevision(before, after *AgentPersonalMemoryRecord) PersonalMemoryRevision {
	h := PersonalMemoryRevision{MemoryID: after.ID, Revision: after.Revision, OperationID: m.OperationID, Op: after.Operation, ActorKind: m.ActorKind, Before: before, After: after, CreatedAt: after.UpdatedAt, Reason: m.Reason, EvidenceSummary: m.EvidenceSummary, SessionID: m.SessionID, TurnID: m.TurnID}
	if before != nil {
		h.ParentRevision = before.Revision
	}
	return h
}

// PersonalMemoryInput 只读快照。PG 在事务内收集，单机在同一临界区内收集。
type PersonalMemoryInput struct {
	Current        *AgentPersonalMemoryRecord
	SameFact       *AgentPersonalMemoryRecord
	Suppressed     bool
	AlreadyHandled bool
	PreviousChange bool
	Snapshot       *PersonalMemoryRevision
	LegacyCreation bool
}

func sameValue(x, y string) bool {
	return strings.Join(strings.Fields(x), " ") == strings.Join(strings.Fields(y), " ")
}

func (h PersonalMemoryRevision) AutomaticChangeSince(cutoff time.Time) bool {
	if h.ActorKind == "user" || h.Op != "correct" && h.Op != "extend" || h.Before == nil || h.After == nil || sameValue(h.Before.Content, h.After.Content) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, h.CreatedAt)
	return err == nil && !t.Before(cutoff)
}

func (m PersonalMemoryMutation) DesiredRecord(old *AgentPersonalMemoryRecord) AgentPersonalMemoryRecord {
	r := m.Record
	if old != nil {
		if r.Kind == "" {
			r.Kind = old.Kind
		}
		if r.EntityKey == "" && m.Action != "user_edit" {
			r.EntityKey = old.EntityKey
		}
		if r.ClusterScope == "" && r.NamespaceScope == "" && m.Action != "user_edit" {
			r.ClusterScope, r.NamespaceScope = old.ClusterScope, old.NamespaceScope
		}
	}
	r.SourceSessionID, r.SourceTurnID = m.SessionID, m.TurnID
	return r
}

func (r AgentPersonalMemoryRecord) SameFactKey(other AgentPersonalMemoryRecord) bool {
	if r.ClusterScope != other.ClusterScope || r.NamespaceScope != other.NamespaceScope {
		return false
	}
	if r.EntityKey != "" {
		return r.EntityKey == other.EntityKey
	}
	return other.EntityKey == "" && ComputeMemoryContentHash(r.Title, r.Content) == ComputeMemoryContentHash(other.Title, other.Content)
}

func (r AgentPersonalMemoryRecord) sameMemoryValue(other AgentPersonalMemoryRecord) bool {
	return r.Kind == other.Kind && r.Title == other.Title && sameValue(r.Content, other.Content) && slices.Equal(r.Tags, other.Tags)
}

func (m PersonalMemoryMutation) Next(v PersonalMemoryInput, now time.Time) (*AgentPersonalMemoryRecord, error) {
	r := m.DesiredRecord(v.Current)
	stamp := now.UTC().Format(time.RFC3339Nano)
	noop := func(item *AgentPersonalMemoryRecord) (*AgentPersonalMemoryRecord, error) {
		cp := *item
		cp.Operation = "noop"
		return &cp, nil
	}
	if m.Action == "create" {
		if v.Suppressed && !m.IsUser() {
			return nil, ErrConflict
		}
		if old := v.SameFact; old != nil {
			if old.Status == PersonalMemoryActive && (old.sameMemoryValue(r) || v.AlreadyHandled) {
				return noop(old)
			}
			return nil, ErrConflict
		}
		r.ID = "pm-" + uuid.NewString()
		r.Status, r.Operation, r.CreatedAt = PersonalMemoryActive, "create", stamp
	} else {
		if v.Current == nil {
			return nil, ErrNotFound
		}
		old := *v.Current
		if old.UserID != r.UserID || old.ID != r.ID {
			return nil, ErrNotFound
		}
		if old.Revision != m.ExpectedRevision {
			return nil, ErrConflict
		}
		if m.Action == "undo" && old.Status == PersonalMemoryActive && !PersonalMemoryUsable(old, now) {
			return nil, ErrConflict
		}
		if m.Action == "delete" || m.Action == "undo" && v.LegacyCreation {
			old.Operation = "delete"
			return &old, nil
		}
		if m.Action == "undo" || m.Action == "rollback" {
			h := v.Snapshot
			if h == nil || h.MemoryID != old.ID {
				return nil, ErrConflict
			}
			if m.Action == "undo" {
				if h.SessionID != m.SessionID || h.TurnID != m.TurnID || h.Revision != old.Revision {
					return nil, ErrConflict
				}
				switch h.Op {
				case "create":
					old.Operation = "delete"
					return &old, nil
				case "correct", "extend", "invalidate":
					if h.Before == nil {
						return nil, ErrConflict
					}
					r = *h.Before
				default:
					return nil, ErrConflict
				}
			} else {
				if h.Revision != m.TargetRevision || h.After == nil || h.After.Status == PersonalMemoryContested || old.Status == PersonalMemoryContested || h.After.Status == PersonalMemoryActive && !PersonalMemoryUsable(*h.After, now) {
					return nil, ErrConflict
				}
				r = *h.After
				r.UserEdited = true
			}
			if r.ID != old.ID || r.UserID != old.UserID || r.ClusterScope != old.ClusterScope || r.NamespaceScope != old.NamespaceScope {
				return nil, ErrConflict
			}
			r.Operation, r.UpdatedAt = m.Action, stamp
			return &r, nil
		}
		if m.Action == "resolve_conflict" {
			if old.Status != PersonalMemoryContested || old.ConflictNote == nil {
				return nil, ErrConflict
			}
			c := old.ConflictNote
			old.Status = PersonalMemoryActive
			switch m.Decision {
			case "keep_mine":
			case "accept_proposed":
				if c.ProposedAction == "invalidate" {
					old.Status, old.ValidTo = PersonalMemoryInvalidated, stamp
				} else {
					old.Title, old.Content, old.Tags = c.ProposedTitle, c.ProposedContent, c.ProposedTags
				}
			default:
				return nil, ErrValidation
			}
			old.ConflictNote, old.UserEdited, old.UpdatedAt, old.Operation = nil, true, stamp, "resolve_conflict"
			return &old, nil
		}
		if m.Action == "restore" {
			if old.Status != PersonalMemoryInvalidated && old.Status != PersonalMemoryArchived && !(old.Status == PersonalMemoryActive && !PersonalMemoryUsable(old, now)) {
				return nil, ErrConflict
			}
			old.Status, old.ValidTo, old.UserEdited = PersonalMemoryActive, "", true
			old.UpdatedAt, old.Operation, old.ExpiresAt = stamp, "restore", r.ExpiresAt
			if old.ExpiresAt == "" {
				old.ExpiresAt = now.UTC().Add(90 * 24 * time.Hour).Format(time.RFC3339Nano)
			}
			if !PersonalMemoryUsable(old, now) {
				return nil, ErrValidation
			}
			return &old, nil
		}
		if m.ActorKind == "hygiene" {
			if !old.HygieneEligible() || m.Action != "hygiene_archive" || PersonalMemoryUsable(old, now) {
				return nil, ErrConflict
			}
			old.Status, old.ValidTo, old.Operation, old.UpdatedAt = PersonalMemoryArchived, stamp, m.Action, stamp
			return &old, nil
		}
		if !PersonalMemoryUsable(old, now) {
			return nil, ErrConflict
		}
		if !m.IsUser() && (v.Suppressed || old.Kind != r.Kind || old.EntityKey != r.EntityKey || old.ClusterScope != r.ClusterScope || old.NamespaceScope != r.NamespaceScope) {
			return nil, ErrConflict
		}
		if v.AlreadyHandled || m.Action != "invalidate" && old.sameMemoryValue(r) && old.SameFactKey(r) && (!m.IsUser() || old.UserEdited) {
			return noop(&old)
		}
		if v.SameFact != nil {
			return nil, ErrConflict
		}
		if m.Action == "extend" && !strings.Contains(r.Content, old.Content) {
			return nil, ErrConflict
		}
		if !m.IsUser() && (old.UserEdited || v.PreviousChange && m.Action != "invalidate" && !sameValue(r.Content, old.Content)) {
			old.Status, old.UpdatedAt, old.Operation = PersonalMemoryContested, stamp, "conflict"
			old.ConflictNote = &PersonalMemoryConflict{ProposedAction: m.Action, ProposedTitle: r.Title, ProposedContent: r.Content, ProposedTags: r.Tags, BaseRevision: old.Revision, Reason: m.Reason, EvidenceSummary: m.EvidenceSummary, DetectedAt: stamp}
			return &old, nil
		}
		if m.Action == "invalidate" {
			old.Status, old.ValidTo, old.Operation, old.UpdatedAt = PersonalMemoryInvalidated, stamp, "invalidate", stamp
			return &old, nil
		}
		r.CreatedAt, r.LastReferencedAt, r.Status = old.CreatedAt, old.LastReferencedAt, PersonalMemoryActive
		if r.ExpiresAt == "" {
			r.ExpiresAt = old.ExpiresAt
		}
	}
	r.UserEdited = m.IsUser()
	r.Operation, r.UpdatedAt = m.Action, stamp
	if r.UserEdited {
		r.SourceKind = MemorySourceKindManual
		r.Confidence = 1
	} else {
		r.SourceKind = m.ActorKind
	}
	if m.VerifiedByTool && m.EvidenceSummary != "" && m.ActorKind == MemorySourceKindAgentTool {
		r.LastVerifiedAt = stamp
	}
	return &r, nil
}
