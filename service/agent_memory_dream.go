package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	"k8s.io/utils/lru"
)

const (
	defaultDreamInterval   = 6 * time.Hour
	defaultDreamStaleAfter = 90 * 24 * time.Hour
	defaultDreamLockTTL    = 5 * time.Minute
	dreamSystemAuthorID    = "system:dream"
	dreamSystemAuthorName  = "Dream Consolidator"
)

// 单机回合许可仅保存在当前进程。重启前的会话即使又有获准新回合，也不能拼接旧历史。
var standaloneDreamEpoch = time.Now().UTC().Truncate(time.Second)

// AgentMemoryInboxService 管理 Layer 3 个人记忆收件箱（严格用户隔离，仅 accept 晋升为正式记忆）。
type AgentMemoryInboxService struct {
	repo  store.AgentMemoryInboxRepository
	memV2 *AgentMemoryV2Service
	nowFn func() time.Time

	mu            sync.RWMutex
	items         map[string]store.AgentPersonalMemoryInboxRecord
	byUserHash    map[string]string
	policies      map[string]map[string]store.MemorySessionPolicy
	policyLoadErr error
	prefsFile     string
	prefsLoadErr  error
	prefs         map[string]store.PersonalMemoryPreferences
	runs          []store.AgentMemoryDreamRunRecord
	runsLoadErr   error
}

// NewAgentMemoryInboxService 创建个人记忆收件箱与梦境运行状态服务。
func NewAgentMemoryInboxService(repo store.AgentMemoryInboxRepository, memV2 *AgentMemoryV2Service) *AgentMemoryInboxService {
	s := &AgentMemoryInboxService{
		repo:       repo,
		memV2:      memV2,
		nowFn:      func() time.Time { return time.Now().UTC() },
		items:      make(map[string]store.AgentPersonalMemoryInboxRecord),
		byUserHash: make(map[string]string),
		prefs:      make(map[string]store.PersonalMemoryPreferences),
		runs:       make([]store.AgentMemoryDreamRunRecord, 0),
	}
	if memV2 != nil && memV2.filePath != "" && s.activeRepo() == nil {
		s.prefsFile = memV2.filePath + ".preferences.json"
		s.prefsLoadErr = s.loadStandalonePreferences()
		s.policyLoadErr = s.loadSessionPolicies()
		s.runsLoadErr = s.loadDreamHistory()
	}
	return s
}

func (s *AgentMemoryInboxService) activeRepo() store.AgentMemoryInboxRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentMemoryInboxRepo(rt.Postgres)
	}
	return nil
}

// ProposeItem 以 (user_id, content_hash) 去重写入收件箱；已存在（含 rejected/deleted 墓碑）则跳过并返回 false。
func (s *AgentMemoryInboxService) ProposeItem(ctx context.Context, rec *store.AgentPersonalMemoryInboxRecord) (bool, error) {
	if s == nil || rec == nil {
		return false, fmt.Errorf("%w: inbox record is required", store.ErrValidation)
	}
	clean := *rec
	clean.UserID = strings.TrimSpace(clean.UserID)
	clean.Title = strings.TrimSpace(SanitizeAuditText(clean.Title))
	clean.Content = strings.TrimSpace(SanitizeAuditText(clean.Content))
	clean.Tags = normalizeStringSlice(clean.Tags)
	for i, t := range clean.Tags {
		clean.Tags[i] = strings.TrimSpace(SanitizeAuditText(t))
	}
	if clean.Kind == "" {
		clean.Kind = store.PersonalMemoryKindNote
	}
	clean.ContentHash = store.ComputeMemoryContentHash(clean.Title, clean.Content)
	if clean.SourceKind == "" {
		clean.SourceKind = store.MemorySourceKindDream
	}
	if clean.UserID == "" || clean.Title == "" || clean.Content == "" {
		return false, fmt.Errorf("%w: user_id, title, and content are required", store.ErrValidation)
	}
	if clean.Confidence <= 0 {
		clean.Confidence = 0.7
	}
	if repo := s.activeRepo(); repo != nil {
		inserted, err := repo.ProposeInboxItem(ctx, &clean)
		*rec = clean
		return inserted, err
	}

	key := clean.UserID + "\x00" + clean.ContentHash
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, dup := s.byUserHash[key]; dup {
		return false, nil
	}
	if s.memV2 != nil {
		s.memV2.mu.RLock()
		defer s.memV2.mu.RUnlock()
		if s.memV2.blocksPersonalMemoryLocked(clean.UserID, clean.ContentHash) {
			return false, nil
		}
	}
	now := s.nowFn().Format(time.RFC3339)
	if clean.ID == "" {
		clean.ID = "pmi-" + uuid.NewString()[:10]
	}
	clean.Status = store.MemoryInboxStatusPending
	clean.Revision = 1
	clean.CreatedAt = now
	clean.UpdatedAt = now
	s.items[clean.ID] = clean
	s.byUserHash[key] = clean.ID
	*rec = clean
	return true, nil
}

// ListItems 仅返回当前用户的收件箱条目（永不返回 nil 切片）。
func (s *AgentMemoryInboxService) ListItems(ctx context.Context, userID, status string, limit int) ([]store.AgentPersonalMemoryInboxRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return []store.AgentPersonalMemoryInboxRecord{}, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.ListInboxItems(ctx, uid, status, limit)
	}
	stFilter := strings.TrimSpace(status)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.RLock()
	out := make([]store.AgentPersonalMemoryInboxRecord, 0)
	for _, it := range s.items {
		if it.UserID != uid {
			continue
		}
		if stFilter != "" && it.Status != stFilter {
			continue
		}
		cp := it
		cp.Tags = append([]string{}, it.Tags...)
		out = append(out, cp)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DecideItem 执行本人审批（accept/reject）并强制 expected_revision 乐观锁；仅 accept 晋升为正式个人记忆。
func (s *AgentMemoryInboxService) DecideItem(ctx context.Context, userID, id, decision string, expectedRevision int64) (*store.AgentPersonalMemoryInboxRecord, *store.AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	iid := strings.TrimSpace(id)
	dec := strings.ToLower(strings.TrimSpace(decision))
	if dec != "accept" && dec != "reject" {
		return nil, nil, fmt.Errorf("%w: decision must be accept or reject", store.ErrValidation)
	}
	if expectedRevision <= 0 {
		return nil, nil, fmt.Errorf("%w: expected_revision must be > 0", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.DecideInboxItem(ctx, uid, iid, dec, expectedRevision)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.items[iid]
	if !ok || cur.UserID != uid {
		return nil, nil, store.ErrNotFound
	}
	if cur.Status != store.MemoryInboxStatusPending || cur.Revision != expectedRevision {
		return nil, nil, store.ErrConflict
	}
	var promoted *store.AgentPersonalMemoryRecord
	if dec == "accept" {
		if s.memV2 == nil {
			return nil, nil, errors.New("个人记忆服务未初始化")
		}
		s.memV2.mu.Lock()
		defer s.memV2.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		promoted = s.memV2.personalMemoryByHashLocked(uid, cur.ContentHash)
		if promoted == nil {
			var err error
			promoted, err = s.memV2.writePersonalMemoryLocked(uid, store.AgentPersonalMemoryRecord{
				Kind: cur.Kind, Title: cur.Title, Content: cur.Content, Tags: cur.Tags,
				Status: store.PersonalMemoryActive, UserEdited: true,
				Confidence: cur.Confidence, SourceKind: cur.SourceKind,
			}, false)
			if err != nil {
				return nil, nil, err
			}
		}
		cur.Status = store.MemoryInboxStatusAccepted
	} else {
		if err := s.persistRejectionLocked(uid, cur.ContentHash); err != nil {
			return nil, nil, err
		}
		cur.Status = store.MemoryInboxStatusRejected
	}
	cur.Revision++
	cur.UpdatedAt = s.nowFn().Format(time.RFC3339)
	s.items[iid] = cur
	cp := cur
	cp.Tags = append([]string{}, cur.Tags...)
	return &cp, promoted, nil
}

// SuppressDeletedMemoryHash 将被用户删除的个人记忆哈希标记为 rejected 墓碑，防止后续梦境整理重新提议。
func (s *AgentMemoryInboxService) SuppressDeletedMemoryHash(ctx context.Context, userID, title, content string) error {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil
	}
	hash := store.ComputeMemoryContentHash(title, content)
	if repo := s.activeRepo(); repo != nil {
		return repo.SuppressPersonalMemoryHash(ctx, uid, hash, title)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persistRejectionLocked(uid, hash); err != nil {
		return err
	}
	s.suppressDeletedMemoryHashLocked(uid, hash, title)
	return nil
}

func (s *AgentMemoryInboxService) suppressDeletedMemoryHashLocked(uid, hash, title string) {
	key := uid + "\x00" + hash
	now := s.nowFn().Format(time.RFC3339)
	if id, ok := s.byUserHash[key]; ok {
		rec := s.items[id]
		rec.Status = store.MemoryInboxStatusRejected
		rec.Revision++
		rec.UpdatedAt = now
		s.items[id] = rec
		return
	}
	id := "pmi-tomb-" + uuid.NewString()[:8]
	s.items[id] = store.AgentPersonalMemoryInboxRecord{
		ID:          id,
		UserID:      uid,
		Kind:        store.PersonalMemoryKindNote,
		Title:       strings.TrimSpace(title),
		Content:     "",
		Tags:        []string{},
		ContentHash: hash,
		SourceKind:  store.MemorySourceKindDream,
		Status:      store.MemoryInboxStatusRejected,
		Revision:    1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	s.byUserHash[key] = id
}

// ListDreamEnabledUsers 返回所有显式开启个人梦境整理的用户 ID。
func (s *AgentMemoryInboxService) ListDreamEnabledUsers(ctx context.Context) ([]string, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ListDreamEnabledUsers(ctx)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0)
	if s.prefsLoadErr != nil {
		return out, s.prefsLoadErr
	}
	for uid, prefs := range s.prefs {
		if prefs.HygieneEnabled {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out, nil
}

// IsUserDreamEnabled 返回指定用户是否显式开启 dream_enabled（默认 false）。
func (s *AgentMemoryInboxService) IsUserDreamEnabled(ctx context.Context, userID string) (bool, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return false, nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.IsUserDreamEnabled(ctx, uid)
	}
	prefs, err := s.GetUserMemoryPreferences(ctx, uid)
	return prefs.DreamEnabled, err
}

// SetUserDreamEnabled 切换用户的个人梦境整理开关（opt-in）。
func (s *AgentMemoryInboxService) SetUserDreamEnabled(ctx context.Context, userID string, enabled bool) error {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.SetUserDreamEnabled(ctx, uid, enabled)
	}
	_, err := s.PatchUserMemoryPreferences(ctx, uid, store.PersonalMemoryPreferencesPatch{DreamEnabled: &enabled})
	return err
}

func (s *AgentMemoryInboxService) recordRunStart(ctx context.Context, run *store.AgentMemoryDreamRunRecord) error {
	if run.RunID == "" {
		run.RunID = "dr-" + uuid.NewString()[:12]
	}
	if run.GovernanceSuggestions == nil {
		run.GovernanceSuggestions = []store.DreamGovernanceSuggestion{}
	}
	if run.StartedAt == "" {
		run.StartedAt = s.nowFn().Format(time.RFC3339)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.CreateDreamRun(ctx, run)
	}
	s.mu.Lock()
	if s.runsLoadErr != nil {
		s.mu.Unlock()
		return s.runsLoadErr
	}
	s.runs = append([]store.AgentMemoryDreamRunRecord{*run}, s.runs...)
	if len(s.runs) > 200 {
		s.runs = s.runs[:200]
	}
	s.mu.Unlock()
	return nil
}

func (s *AgentMemoryInboxService) recordRunFinish(ctx context.Context, run *store.AgentMemoryDreamRunRecord) error {
	run.FinishedAt = s.nowFn().Format(time.RFC3339)
	if run.GovernanceSuggestions == nil {
		run.GovernanceSuggestions = []store.DreamGovernanceSuggestion{}
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.FinishDreamRun(ctx, run)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.runs {
		if s.runs[i].RunID == run.RunID {
			s.runs[i] = *run
			break
		}
	}
	return s.persistDreamHistory()
}

// ListDreamRuns 按 scope 与 user_id 列出梦境整理运行历史。
func (s *AgentMemoryInboxService) ListDreamRuns(ctx context.Context, scope, userID string, limit int) ([]store.AgentMemoryDreamRunRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.ListDreamRuns(ctx, scope, userID, limit)
	}
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	scFilter := strings.TrimSpace(scope)
	uidFilter := strings.TrimSpace(userID)
	s.mu.RLock()
	if s.runsLoadErr != nil {
		s.mu.RUnlock()
		return nil, s.runsLoadErr
	}
	out := make([]store.AgentMemoryDreamRunRecord, 0)
	for _, r := range s.runs {
		if scFilter != "" && r.Scope != scFilter {
			continue
		}
		if scFilter == store.DreamScopePersonal && r.UserID != uidFilter {
			continue
		}
		if scFilter == "" && uidFilter != "" && r.UserID != uidFilter {
			continue
		}
		cp := r
		cp.GovernanceSuggestions = append([]store.DreamGovernanceSuggestion{}, r.GovernanceSuggestions...)
		out = append(out, cp)
		if len(out) >= limit {
			break
		}
	}
	s.mu.RUnlock()
	return out, nil
}

// DreamSessionCandidate 提供梦境整理扫描的最小只读会话摘要视图。
type DreamSessionCandidate struct {
	SessionID     string
	OwnerUserID   string
	Kind          string
	Title         string
	SourceCluster string
	SummaryText   string
	UpdatedAt     time.Time
	entryKey      string
}

// AgentMemoryDreamWorker 负责 HA Leader 周期性与手动触发的记忆梦境整理（Valkey 分布式锁防重复执行）。
type AgentMemoryDreamWorker struct {
	agent           *AgentService
	memV2           *AgentMemoryV2Service
	hybrid          *AgentMemoryHybridService
	inbox           *AgentMemoryInboxService
	redis           *store.RedisStore
	interval        time.Duration
	staleAfter      time.Duration
	lockTTL         time.Duration
	nowFn           func() time.Time
	isActiveSession func(sessionID string) bool
	sessionsFn      func(ctx context.Context) []DreamSessionCandidate
	localProgress   *lru.Cache
	localLock       sync.Mutex
}

// NewAgentMemoryDreamWorker 创建记忆梦境整理工作器。
func NewAgentMemoryDreamWorker(agent *AgentService, memV2 *AgentMemoryV2Service, hybrid *AgentMemoryHybridService, inbox *AgentMemoryInboxService, rdb *store.RedisStore) *AgentMemoryDreamWorker {
	return &AgentMemoryDreamWorker{
		agent:         agent,
		memV2:         memV2,
		hybrid:        hybrid,
		inbox:         inbox,
		redis:         rdb,
		interval:      defaultDreamInterval,
		staleAfter:    defaultDreamStaleAfter,
		lockTTL:       defaultDreamLockTTL,
		localProgress: lru.New(4096),
		nowFn:         func() time.Time { return time.Now().UTC() },
		isActiveSession: func(sessionID string) bool {
			sid := strings.TrimSpace(sessionID)
			if sid == "" {
				return false
			}
			// Get 也会返回已结束的缓冲回合；只排除仍然活跃的回合。
			if agent != nil && agent.Broker != nil {
				return agent.Broker.ActiveTurnID(sid) != ""
			}
			return Turns.ActiveTurnID(sid) != ""
		},
	}
}

func (w *AgentMemoryDreamWorker) run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := w.RunSystem(ctx); err != nil {
				logger.Warn("[DreamWorker] 周期系统经验整理失败: " + err.Error())
			}
			if ctx.Err() != nil {
				return
			}
			if w.inbox != nil {
				users, err := w.inbox.ListDreamEnabledUsers(ctx)
				if err != nil {
					logger.Warn("[DreamWorker] 查询定期整理用户失败: " + err.Error())
					continue
				}
				for _, uid := range users {
					if ctx.Err() != nil {
						return
					}
					if _, err := w.RunPersonal(ctx, uid); err != nil {
						logger.Warn("[DreamWorker] 周期个人记忆整理失败 user=" + uid + ": " + err.Error())
					}
				}
			}
		}
	}
}

func (w *AgentMemoryDreamWorker) activeRedis() *store.RedisStore {
	if w == nil {
		return nil
	}
	if w.redis != nil {
		return w.redis
	}
	if rt := GetHARuntime(); rt != nil {
		return rt.Redis
	}
	return nil
}

type dreamLockKey struct{}

func (w *AgentMemoryDreamWorker) acquireLock(ctx context.Context) (context.Context, func(), error) {
	rdb := w.activeRedis()
	if rdb == nil {
		if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
			return ctx, nil, errors.New("整理锁不可用")
		}
		if !w.localLock.TryLock() {
			return ctx, nil, nil
		}
		return ctx, w.localLock.Unlock, nil
	}
	key, token := store.RedisKeyAgentMemoryDreamLock(), "dream-"+uuid.NewString()
	ok, err := rdb.AcquireLock(ctx, key, token, w.lockTTL)
	if err != nil || !ok {
		return ctx, nil, err
	}
	return context.WithValue(ctx, dreamLockKey{}, token), func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = rdb.ReleaseLock(releaseCtx, key, token)
	}, nil
}

func (w *AgentMemoryDreamWorker) checkDreamLock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if MemoryV4ReadOnly() {
		return store.ErrConflict
	}
	if token, ok := ctx.Value(dreamLockKey{}).(string); ok {
		rs := w.activeRedis()
		if rs == nil {
			return store.ErrConflict
		}
		active, err := rs.Client().Get(ctx, store.RedisKeyAgentMemoryDreamLock()).Result()
		if err != nil {
			return err
		}
		if active != token {
			return store.ErrConflict
		}
	}
	return nil
}
func (w *AgentMemoryDreamWorker) sessionIsActive(sessionID string) bool {
	return w != nil && w.isActiveSession != nil && w.isActiveSession(sessionID)
}

func (w *AgentMemoryDreamWorker) listSessions(ctx context.Context, run *store.AgentMemoryDreamRunRecord, target *AgentSession) ([]DreamSessionCandidate, error) {
	if target == nil && w.sessionsFn != nil {
		return w.sessionsFn(ctx), nil
	}
	if w.agent == nil || w.agent.Sessions == nil {
		return nil, nil
	}
	var all []*AgentSession
	if target != nil {
		all = []*AgentSession{target}
	} else if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		records, err := rt.Agent.ListSessions(ctx, run.UserID)
		if err != nil {
			return nil, err
		}
		for i := range records {
			all = append(all, sessionFromRecord(&records[i]))
		}
	} else {
		all = w.agent.Sessions.ListForOwner(run.UserID)
	}
	out := make([]DreamSessionCandidate, 0, len(all))
	durable := w.agent.MemoryRecalls.activeRepo() != nil
	for _, s := range all {
		if s == nil || !dreamMatchesScope(run, s.Kind, s.OwnerUserID) {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
		if s.ForkedFromSessionID != "" || !durable && (err != nil || created.Before(standaloneDreamEpoch)) {
			run.SkippedCount++
			continue
		}
		out = append(out, DreamSessionCandidate{
			SessionID:     s.ID,
			OwnerUserID:   strings.TrimSpace(s.OwnerUserID),
			Kind:          strings.TrimSpace(s.Kind),
			Title:         strings.TrimSpace(s.Title),
			SourceCluster: strings.TrimSpace(s.SourceCluster),
			UpdatedAt:     sessionUpdatedAtTime(s),
			entryKey:      firstNonEmptyTrimmed(s.SdkSessionID, s.ID),
		})
	}
	return out, nil
}

// 按扫描进度逐个读正文，避免全量拉取会话历史占满本轮预算后无法保存任何进度。
func (w *AgentMemoryDreamWorker) dreamSummary(ctx context.Context, sess DreamSessionCandidate) (string, error) {
	if sess.entryKey == "" {
		return sess.SummaryText, nil
	}
	if w.agent == nil || w.agent.SessionEntries == nil {
		return sess.Title, nil
	}
	entries, err := w.agent.SessionEntries.ListEntries(ctx, sess.entryKey, sess.OwnerUserID)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString(sess.Title)
	for _, e := range entries {
		if sb.Len() > 8192 {
			break
		}
		if e.EntryType != "" && e.EntryType != "message" {
			continue
		}
		if text := extractEntryText(e.Payload); text != "" {
			sb.WriteByte('\n')
			sb.WriteString(text)
		}
	}
	return sb.String(), nil
}

func extractEntryText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Role        string          `json:"role"`
		Text        string          `json:"text"`
		Content     json.RawMessage `json:"content"`
		ToolCallID  string          `json:"toolCallId"`
		ToolName    string          `json:"toolName"`
		Synthetic   bool            `json:"synthetic"`
		KubeaSystem bool            `json:"_kubea_synthetic_tool_system"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	role := strings.ToLower(strings.TrimSpace(obj.Role))
	if obj.Synthetic || obj.KubeaSystem || role == "tool" || role == "toolresult" || role == "system" || strings.TrimSpace(obj.ToolCallID) != "" {
		return ""
	}
	if s := strings.TrimSpace(obj.Text); s != "" {
		return s
	}
	contentRaw := strings.TrimSpace(string(obj.Content))
	if contentRaw == "" || contentRaw == "null" {
		return ""
	}
	var strContent string
	if json.Unmarshal(obj.Content, &strContent) == nil {
		return strings.TrimSpace(strContent)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(obj.Content, &blocks) == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			if strings.EqualFold(strings.TrimSpace(b.Type), "text") {
				if t := strings.TrimSpace(b.Text); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// RunSystem 执行系统范围梦境整理：仅扫描 investigate/schedule 会话，脱敏后产出 Layer 2 draft 经验与治理建议（绝不自动发布或自动删除）。
func (w *AgentMemoryDreamWorker) RunSystem(ctx context.Context) (*store.AgentMemoryDreamRunRecord, error) {
	return w.runDream(ctx, store.DreamScopeSystem, "", nil, false)
}

func (w *AgentMemoryDreamWorker) RunPersonal(ctx context.Context, userID string) (*store.AgentMemoryDreamRunRecord, error) {
	return w.RunPersonalWithOptions(ctx, userID, "", false)
}

// RunPersonalSession 保留旧入口并明确拒绝会话定向整理。
func (w *AgentMemoryDreamWorker) RunPersonalSession(ctx context.Context, userID, sessionID string) (*store.AgentMemoryDreamRunRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, store.ErrValidation
	}
	return w.RunPersonalWithOptions(ctx, userID, sessionID, false)
}

// 手动和定时整理共享同一把锁与运行历史。只将可公开的失败提示写入用户可见记录。
func (w *AgentMemoryDreamWorker) runDream(ctx context.Context, scope, uid string, target *AgentSession, force bool) (*store.AgentMemoryDreamRunRecord, error) {
	if w == nil || w.inbox == nil {
		return nil, errors.New("dream worker 或 inbox 服务未初始化")
	}
	run := &store.AgentMemoryDreamRunRecord{
		RunID: "dr-" + uuid.NewString()[:12], Scope: scope, UserID: uid, Status: store.DreamStatusRunning,
		StartedAt: w.nowFn().Format(time.RFC3339),
	}
	if err := w.inbox.recordRunStart(ctx, run); err != nil {
		return nil, err
	}
	start := time.Now()
	err := w.consolidate(ctx, run, target, force)
	run.ElapsedMS = time.Since(start).Milliseconds()
	if err != nil {
		run.FailedCount = max(run.FailedCount, 1)
		run.Status = store.DreamStatusFailed
		run.ErrorMsg = "记忆整理未完整执行"
	} else if run.Status == store.DreamStatusRunning {
		run.Status = store.DreamStatusSucceeded
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if finishErr := w.inbox.recordRunFinish(finishCtx, run); finishErr != nil {
		run.Status = store.DreamStatusFailed
		run.ErrorMsg = "记忆整理运行记录保存失败"
		return run, errors.Join(err, finishErr)
	}
	return run, err
}

func (w *AgentMemoryDreamWorker) consolidate(ctx context.Context, run *store.AgentMemoryDreamRunRecord, target *AgentSession, force bool) error {
	if MemoryV4ReadOnly() {
		return skipDreamRun(run, "兼容或暂停期间不执行整理")
	}
	ctx, cancel := context.WithTimeout(ctx, w.lockTTL)
	defer cancel()
	ctx, release, err := w.acquireLock(ctx)
	if err != nil {
		return err
	}
	if release == nil {
		return skipDreamRun(run, "已有整理任务运行中")
	}
	defer release()
	if run.Scope == store.DreamScopePersonal {
		if target != nil {
			return store.ErrValidation
		}
		return w.organizePersonal(ctx, run, force)
	}
	sessions, scanErr := w.listSessions(ctx, run, target)
	if ctx.Err() != nil {
		return errors.Join(scanErr, ctx.Err())
	}
	return errors.Join(scanErr, w.proposeSystem(ctx, run, sessions))
}

func (w *AgentMemoryDreamWorker) canConsolidate(ctx context.Context, sid string) bool {
	return w.agent != nil && w.agent.MemoryRecalls.SessionAllowsConsolidation(ctx, sid)
}
func (w *AgentMemoryDreamWorker) proposeSystem(ctx context.Context, run *store.AgentMemoryDreamRunRecord, sessions []DreamSessionCandidate) error {
	seenHashes := make(map[string]struct{})
	if w.memV2 != nil {
		if existing, err := w.memV2.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Limit: 500}); err != nil {
			return err
		} else {
			for _, exp := range existing {
				h := store.ComputeMemoryContentHash(exp.Title, exp.Symptoms, exp.RootCause, exp.Resolution)
				seenHashes[h] = struct{}{}
			}
		}
	}

	scanErr := w.scanDreamSessions(ctx, run, sessions, false, func(sess DreamSessionCandidate) (bool, error) {
		if sess.Title == "" || len(sess.SummaryText) < 16 {
			return true, nil
		}
		draft, ok := buildSystemDreamDraft(ctx, w, sess, sess.Title, sess.SummaryText)
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !ok {
			return true, nil
		}
		hash := store.ComputeMemoryContentHash(draft.Title, draft.Symptoms, draft.RootCause, draft.Resolution)
		if _, dup := seenHashes[hash]; dup {
			run.DedupedCount++
			return true, nil
		}
		if repo := w.hybrid.activeRepo(); repo != nil {
			if exists, err := repo.ExperienceContentHashExists(ctx, hash); err != nil {
				return false, err
			} else if exists {
				seenHashes[hash] = struct{}{}
				run.DedupedCount++
				return true, nil
			}
		}
		if w.memV2 == nil || w.sessionIsActive(sess.SessionID) || !w.canConsolidate(ctx, sess.SessionID) {
			run.SkippedCount++
			return false, nil
		}
		if w.agent != nil && w.agent.Sessions != nil {
			current := w.agent.Sessions.Get(sess.SessionID)
			if current == nil || !dreamMatchesScope(run, current.Kind, current.OwnerUserID) || current.Kind != sess.Kind ||
				sess.OwnerUserID != "" && current.OwnerUserID != sess.OwnerUserID ||
				sess.entryKey != "" && (!sessionUpdatedAtTime(current).Equal(sess.UpdatedAt) || firstNonEmptyTrimmed(current.SdkSessionID, current.ID) != sess.entryKey) {
				run.SkippedCount++
				return false, nil
			}
		}
		// 草稿创建已同时持久化置信度与来源，禁止另一次生命周期更新。
		if err := w.checkDreamLock(ctx); err != nil {
			return false, err
		}
		if _, err := w.memV2.ProposeExperience(ctx, draft); err != nil {
			return false, err
		}
		seenHashes[hash] = struct{}{}
		run.ProposedCount++
		return true, nil
	})
	if ctx.Err() != nil {
		return errors.Join(scanErr, ctx.Err())
	}
	var err error
	run.GovernanceSuggestions, err = w.buildGovernanceSuggestions(ctx)
	return errors.Join(scanErr, err)
}

func lastExperienceActivity(referenced, updated string) time.Time {
	ref, edit := parseTimeFallback(referenced, ""), parseTimeFallback(updated, "")
	if ref.After(edit) {
		return ref
	}
	return edit
}

func (w *AgentMemoryDreamWorker) buildGovernanceSuggestions(ctx context.Context) ([]store.DreamGovernanceSuggestion, error) {
	suggestions := make([]store.DreamGovernanceSuggestion, 0)
	now := w.nowFn()
	staleCutoff := now.Add(-w.staleAfter)
	seenByHash := make(map[string]string)

	if repo := w.hybrid.activeRepo(); repo != nil {
		cands, err := repo.ListExperienceGovernanceCandidates(ctx, staleCutoff, 200)
		if err != nil {
			return suggestions, err
		}
		for _, c := range cands {
			if c.ExpiresAt != "" {
				if expTime := parseTimeFallback(c.ExpiresAt, ""); !expTime.IsZero() && !expTime.After(now) {
					suggestions = append(suggestions, store.DreamGovernanceSuggestion{
						Kind:         "expired",
						ExperienceID: c.Record.ID,
						Title:        c.Record.Title,
						Reason:       "经验已过期（expires_at <= now），建议人工审阅后废弃或续期",
					})
				}
			}
			lastTouch := lastExperienceActivity(c.LastReferencedAt, c.Record.UpdatedAt)
			if !lastTouch.IsZero() && lastTouch.Before(staleCutoff) {
				suggestions = append(suggestions, store.DreamGovernanceSuggestion{
					Kind:         "stale",
					ExperienceID: c.Record.ID,
					Title:        c.Record.Title,
					Reason:       fmt.Sprintf("超过 %d 天未引用或更新，建议复核有效性", int(w.staleAfter/(24*time.Hour))),
				})
			}
			h := c.ContentHash
			if h == "" {
				h = store.ComputeMemoryContentHash(c.Record.Title, c.Record.Symptoms, c.Record.RootCause, c.Record.Resolution)
			}
			if prevID, dup := seenByHash[h]; dup {
				suggestions = append(suggestions, store.DreamGovernanceSuggestion{
					Kind:                "duplicate",
					ExperienceID:        c.Record.ID,
					RelatedExperienceID: prevID,
					Title:               c.Record.Title,
					Reason:              "与已发布经验内容哈希重复，建议人工合并",
				})
			} else {
				seenByHash[h] = c.Record.ID
			}
		}
		return suggestions, nil
	}

	if w.memV2 == nil {
		return suggestions, nil
	}
	pub, err := w.memV2.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished,
		Limit:  200,
	})
	if err != nil {
		return suggestions, err
	}
	for _, exp := range pub {
		lastTouch := lastExperienceActivity(exp.LastReferencedAt, exp.UpdatedAt)
		if !lastTouch.IsZero() && lastTouch.Before(staleCutoff) {
			suggestions = append(suggestions, store.DreamGovernanceSuggestion{
				Kind:         "stale",
				ExperienceID: exp.ID,
				Title:        exp.Title,
				Reason:       fmt.Sprintf("超过 %d 天未引用或更新，建议复核有效性", int(w.staleAfter/(24*time.Hour))),
			})
		}
		h := store.ComputeMemoryContentHash(exp.Title, exp.Symptoms, exp.RootCause, exp.Resolution)
		if prevID, dup := seenByHash[h]; dup {
			suggestions = append(suggestions, store.DreamGovernanceSuggestion{
				Kind:                "duplicate",
				ExperienceID:        exp.ID,
				RelatedExperienceID: prevID,
				Title:               exp.Title,
				Reason:              "与已发布经验内容哈希重复，建议人工合并",
			})
		} else {
			seenByHash[h] = exp.ID
		}
	}
	return suggestions, nil
}

func inferExperienceCategory(terms []string) string {
	for _, t := range terms {
		lt := strings.ToLower(t)
		switch {
		case strings.Contains(lt, "oom") || strings.Contains(lt, "crashloop") || strings.Contains(lt, "pod") || strings.Contains(lt, "evicted") || strings.Contains(lt, "内存溢出"):
			return "kubernetes"
		case strings.Contains(lt, "mysql") || strings.Contains(lt, "postgres") || strings.Contains(lt, "redis") || strings.Contains(lt, "慢查询") || strings.Contains(lt, "连接池"):
			return "database"
		case strings.Contains(lt, "502") || strings.Contains(lt, "504") || strings.Contains(lt, "499") || strings.Contains(lt, "nginx") || strings.Contains(lt, "网关") || strings.Contains(lt, "dns") || strings.Contains(lt, "tls"):
			return "network"
		}
	}
	return "operations"
}
