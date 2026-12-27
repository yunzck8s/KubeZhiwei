package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const defaultMaxStandaloneRecallSessions = 500

// AgentTurnMemoryRecallService 管理回合级记忆召回与保存溯源（PG 持久化 + 单机有界内存回退）。
type AgentTurnMemoryRecallService struct {
	repo        store.AgentTurnMemoryRecallRepository
	maxSessions int

	mu      sync.RWMutex
	records map[string]map[string]*store.AgentTurnMemoryRecallRecord // sessionID -> turnID -> record
	order   []string                                                 // FIFO session eviction order
}

// NewAgentTurnMemoryRecallService 创建回合记忆溯源服务。
func NewAgentTurnMemoryRecallService(repo store.AgentTurnMemoryRecallRepository) *AgentTurnMemoryRecallService {
	return &AgentTurnMemoryRecallService{
		repo:        repo,
		maxSessions: defaultMaxStandaloneRecallSessions,
		records:     make(map[string]map[string]*store.AgentTurnMemoryRecallRecord),
		order:       make([]string, 0),
	}
}

func (s *AgentTurnMemoryRecallService) activeRepo() store.AgentTurnMemoryRecallRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentTurnMemoryRecallRepo(rt.Postgres)
	}
	return nil
}

func cloneTurnRecallRecord(in *store.AgentTurnMemoryRecallRecord) *store.AgentTurnMemoryRecallRecord {
	if in == nil {
		return nil
	}
	cp := *in
	if in.Recalls != nil {
		cp.Recalls = make([]store.TurnMemoryRecallItem, len(in.Recalls))
		for i, item := range in.Recalls {
			item.Tags = append([]string(nil), item.Tags...)
			cp.Recalls[i] = item
		}
	} else {
		cp.Recalls = []store.TurnMemoryRecallItem{}
	}
	cp.Saved = append([]store.TurnMemorySavedItem{}, in.Saved...)
	return &cp
}

func (s *AgentTurnMemoryRecallService) ensureSessionBucketLocked(sid string) map[string]*store.AgentTurnMemoryRecallRecord {
	bucket, ok := s.records[sid]
	if ok {
		return bucket
	}
	maxSess := s.maxSessions
	if maxSess <= 0 {
		maxSess = defaultMaxStandaloneRecallSessions
	}
	for len(s.order) >= maxSess {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.records, oldest)
	}
	bucket = make(map[string]*store.AgentTurnMemoryRecallRecord)
	s.records[sid] = bucket
	s.order = append(s.order, sid)
	return bucket
}

// UpsertTurnRecalls 幂等写入指定回合的召回条目，保留已追加的 saved 列表。
func (s *AgentTurnMemoryRecallService) UpsertTurnRecalls(ctx context.Context, sessionID, turnID, userID string, recalls []store.TurnMemoryRecallItem) error {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return fmt.Errorf("%w: session_id and turn_id are required", store.ErrValidation)
	}
	if recalls == nil {
		recalls = []store.TurnMemoryRecallItem{}
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.UpsertTurnRecalls(ctx, sid, tid, userID, recalls)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.ensureSessionBucketLocked(sid)
	cur, ok := bucket[tid]
	if !ok {
		cur = &store.AgentTurnMemoryRecallRecord{
			SessionID: sid,
			TurnID:    tid,
			UserID:    strings.TrimSpace(userID),
			Saved:     []store.TurnMemorySavedItem{},
		}
		bucket[tid] = cur
	} else if cur.UserID != strings.TrimSpace(userID) {
		return store.ErrNotFound
	}
	copied := make([]store.TurnMemoryRecallItem, len(recalls))
	for i, item := range recalls {
		item.Tags = append([]string(nil), item.Tags...)
		copied[i] = item
	}
	cur.Recalls = copied
	return nil
}

// AppendTurnSaved 追加单条记忆保存摘要至指定回合的 saved 列表。
func (s *AgentTurnMemoryRecallService) AppendTurnSaved(ctx context.Context, sessionID, turnID, userID string, item store.TurnMemorySavedItem) error {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return fmt.Errorf("%w: session_id and turn_id are required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.AppendTurnSaved(ctx, sid, tid, userID, item)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.ensureSessionBucketLocked(sid)
	cur, ok := bucket[tid]
	if !ok {
		cur = &store.AgentTurnMemoryRecallRecord{
			SessionID: sid,
			TurnID:    tid,
			UserID:    strings.TrimSpace(userID),
			Recalls:   []store.TurnMemoryRecallItem{},
			Saved:     []store.TurnMemorySavedItem{},
		}
		bucket[tid] = cur
	} else if cur.UserID != strings.TrimSpace(userID) {
		return store.ErrNotFound
	}
	cur.Saved = append(cur.Saved, item)
	return nil
}

// ListSessionTurnRecalls 返回指定会话所有回合的召回与保存溯源映射（永不返回 nil）。
func (s *AgentTurnMemoryRecallService) ListSessionTurnRecalls(ctx context.Context, sessionID string) (map[string]*store.AgentTurnMemoryRecallRecord, error) {
	out := make(map[string]*store.AgentTurnMemoryRecallRecord)
	if s == nil {
		return out, nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return out, nil
	}
	if repo := s.activeRepo(); repo != nil {
		res, err := repo.ListSessionTurnRecalls(ctx, sid)
		if res == nil {
			res = make(map[string]*store.AgentTurnMemoryRecallRecord)
		}
		return res, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	bucket := s.records[sid]
	for tid, rec := range bucket {
		out[tid] = cloneTurnRecallRecord(rec)
	}
	return out, nil
}

// DeleteSessionTurnRecalls 清理指定会话下的全部回合记忆溯源记录。
func (s *AgentTurnMemoryRecallService) DeleteSessionTurnRecalls(ctx context.Context, sessionID string) error {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.DeleteSessionTurnRecalls(ctx, sid)
	}
	s.mu.Lock()
	delete(s.records, sid)
	for i, id := range s.order {
		if id == sid {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	return nil
}

// GetSessionTurnMemoryRecalls 读取指定会话全部回合的记忆召回与保存溯源记录（turn_id -> record）。
func (s *AgentService) GetSessionTurnMemoryRecalls(ctx context.Context, sessionID string) (map[string]*store.AgentTurnMemoryRecallRecord, error) {
	if s == nil || s.MemoryRecalls == nil {
		return map[string]*store.AgentTurnMemoryRecallRecord{}, nil
	}
	return s.MemoryRecalls.ListSessionTurnRecalls(ctx, sessionID)
}

// PublicMemoryRecalls 供共享会话的实时事件和详情复用。未知层级默认不公开。
func PublicMemoryRecalls(items []store.TurnMemoryRecallItem) []store.TurnMemoryRecallItem {
	out := make([]store.TurnMemoryRecallItem, 0, len(items))
	for _, item := range items {
		if item.Layer == "experience" {
			out = append(out, item)
		}
	}
	return out
}

// GetSessionTurnMemoryRecallsForUser 只向明确的回合本人返回私有召回和仍有效的保存项。
func (s *AgentService) GetSessionTurnMemoryRecallsForUser(ctx context.Context, sessionID, callerUID string, principal ...*store.Principal) (map[string]*store.AgentTurnMemoryRecallRecord, error) {
	if strings.TrimSpace(callerUID) == "" {
		return map[string]*store.AgentTurnMemoryRecallRecord{}, nil
	}
	raw, err := s.GetSessionTurnMemoryRecalls(ctx, sessionID)
	if err != nil || len(raw) == 0 {
		return raw, err
	}
	uid := strings.TrimSpace(callerUID)
	out := make(map[string]*store.AgentTurnMemoryRecallRecord, len(raw))
	for tid, rec := range raw {
		if rec == nil {
			continue
		}
		if rec.UserID != "" && rec.UserID == uid && (s.Sessions == nil || !IsSystemSession(s.Sessions.Get(sessionID))) {
			out[tid] = rec
			continue
		}
		rec.Recalls = PublicMemoryRecalls(rec.Recalls)
		rec.Saved = []store.TurnMemorySavedItem{}
		if len(rec.Recalls) > 0 {
			out[tid] = rec
		}
	}
	s.filterCurrentRecalls(ctx, uid, out, principal...)
	if err := s.filterCurrentSaved(ctx, uid, maps.Values(out), principal...); err != nil {
		return map[string]*store.AgentTurnMemoryRecallRecord{}, err
	}
	return out, nil
}

// buildTurnMemoryPromptAndEmitRecalls 构建本回合记忆注入提示词并上报/持久化实际注入的召回条目。
// memoryDisabled 为 true 时仅保留 Layer 1 CLAUDE.md 平台硬规则，跳过 Layer 2/3 并静默不发出 memory_recalled。
func (s *AgentService) buildTurnMemoryPromptAndEmitRecalls(
	ctx context.Context,
	userID, cluster, message, sessionID, turnID string,
	memoryDisabled bool,
	emitFn func(event string, data json.RawMessage),
) string {
	if s == nil || s.MemoryV2 == nil {
		return ""
	}
	policy, _ := s.MemoryV2.ReadPlatformPolicy()
	return s.selectedMemoryPrompt(ctx, userID, cluster, "", message, sessionID, turnID, memoryDisabled, false, &turnMemoryPolicy{platform: PlatformPolicySnapshot{Content: policy}}, emitFn)
}

func (s *AgentService) selectedMemoryPrompt(ctx context.Context, userID, cluster, ns, message, sessionID, turnID string, memoryDisabled, noPersonal bool, turn *turnMemoryPolicy, emitFn func(string, json.RawMessage)) string {
	start := time.Now()
	memCtx := &ThreeLayerMemoryContext{PlatformPolicy: turn.platform.Content}
	if memoryDisabled {
		memoryStats.disabled.Add(1)
		return formatThreeLayerMemoryPrompt(memCtx)
	}
	if userID != "" && !noPersonal {
		rows, err := s.MemoryV2.ListPersonalMemoriesV4(ctx, userID, "", "active")
		if err == nil {
			selectPersonal(personalForScope(rows, cluster, ns, time.Now()), message, memCtx)
		} else {
			turn.warn("本轮未能读取个人记忆")
		}
	}
	scoreMap := make(map[string]ScoredExperience)
	if strings.TrimSpace(message) != "" {
		hybrid := s.MemoryHybrid
		if hybrid == nil {
			hybrid = NewAgentMemoryHybridService(s.MemoryV2, nil)
		}
		scored, err := hybrid.SearchExperiencesHybridScored(ctx, store.ExperienceListFilter{
			Status:            store.ExperienceStatusPublished,
			Keyword:           message,
			ClusterScope:      strings.TrimSpace(cluster),
			EnforceVisibility: true,
			Limit:             50, Diagnostic: true, NamespaceScope: ns,
		})
		if err != nil {
			turn.warn("本轮未能检索团队经验")
		} else if len(scored) > 0 {
			exps := make([]store.AgentTroubleshootingExperienceRecord, 0, len(scored))
			for _, item := range scored {
				exps = append(exps, item.Record)
				scoreMap[item.Record.ID] = item
			}
			memCtx.Experiences = exps
		}
	}

	prompt, items := formatThreeLayerMemoryPromptWithRecalls(memCtx, scoreMap)
	observeRecall(start, prompt, items)
	if len(items) > 0 {
		sid := strings.TrimSpace(sessionID)
		tid := strings.TrimSpace(turnID)
		if emitFn != nil {
			if raw, err := json.Marshal(map[string]any{
				"session_id": sid,
				"turn_id":    tid,
				"items":      items,
			}); err == nil {
				emitFn("memory_recalled", raw)
			}
		}
		if s.MemoryRecalls != nil && sid != "" && tid != "" {
			if err := s.MemoryRecalls.UpsertTurnRecalls(ctx, sid, tid, userID, items); err != nil {
				turn.warn("本轮召回记录未能保存")
				logger.Warn("记录回合记忆召回溯源失败")
			}
		}
	}
	return prompt
}

// recordAndEmitTurnMemorySaved 记录回合记忆保存溯源并向本人推送 UserEvents（emitLive=true 时同步发出回合 SSE memory_saved）。
func (s *AgentService) recordAndEmitTurnMemorySaved(ctx context.Context, sessionID, turnID, userID string, item store.TurnMemorySavedItem, emitLive bool) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	uid := strings.TrimSpace(userID)
	// 正式写入已经提交。溯源追加失败时仍通知本人，但不能给出无法校验的撤销入口。
	recorded := false
	if s.MemoryRecalls != nil && sid != "" && tid != "" && uid != "" {
		if err := s.MemoryRecalls.AppendTurnSaved(ctx, sid, tid, uid, item); err != nil {
			logger.Warn("记录回合记忆保存溯源失败: " + err.Error())
		} else {
			recorded = true
		}
	}
	if !recorded {
		item.Operation = ""
	}
	items := []store.TurnMemorySavedItem{item}
	if s.UserEvents != nil && uid != "" {
		s.UserEvents.PublishMemorySaved(ctx, uid, AgentMemorySavedEvent{
			SessionID: sid,
			TurnID:    tid,
			Items:     items,
		})
	}
	if emitLive && s.Broker != nil && sid != "" && tid != "" {
		if raw, err := json.Marshal(map[string]any{
			"session_id": sid,
			"turn_id":    tid,
			"items":      items,
		}); err == nil {
			s.Broker.PublishEvent(ctx, sid, tid, "memory_saved", raw)
		}
	}
}
