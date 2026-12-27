package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

var (
	// ErrLegacySessionReadonly 表示旧版 Claude 会话不支持 Pi 树状分支操作（HTTP 409）。
	ErrLegacySessionReadonly = errors.New("legacy_session_readonly")
	// ErrSystemSessionUseFork 表示系统会话须继续沿用 /api/agent/sessions/:id/fork 语义（HTTP 409）。
	ErrSystemSessionUseFork = errors.New("system_session_use_fork")
	// ErrBranchValidation 表示分支目标非法、存在环路或会截断 tool_call/tool_result 批次（HTTP 400）。
	ErrBranchValidation = errors.New("branch_validation_error")
	// ErrBranchToolBatchSplit 表示分支目标会将成对的工具调用与结果截断（HTTP 400）。
	ErrBranchToolBatchSplit = errors.New("tool_batch_split")
	// ErrBranchTurnActive 表示会话存在活跃运行回合，禁止切换分支头或恢复快照（HTTP 409）。
	ErrBranchTurnActive = errors.New("turn_active")
	// ErrBranchSwitchRequiresPG 表示单机无事务模式不支持原子 switch 分支切换（HTTP 409）。
	ErrBranchSwitchRequiresPG = errors.New("switch_requires_pg")
	// ErrBranchConflict 表示分支头或 revision CAS 校验失败（HTTP 409）。
	ErrBranchConflict = errors.New("branch_conflict")
	// ErrSessionNotFound 表示目标会话不存在（HTTP 404）。
	ErrSessionNotFound = errors.New("session_not_found")
)

// p3SessionSlashCommands 返回 P3 阶段挂载的会话斜杠命令元数据。
func p3SessionSlashCommands(enabledByID map[string]bool) []AgentSlashCommandInfo {
	commandsOn := enabledByID[AgentPluginIDCommands]
	return []AgentSlashCommandInfo{
		{Name: "/tree", Usage: "/tree", Description: "查看当前 Pi 会话的树状节点与活跃分支头", Available: commandsOn},
		{Name: "/checkpoint", Usage: "/checkpoint [save]", Description: "查看或创建当前会话工作区文件快照", Available: commandsOn},
		{Name: "/rewind", Usage: "/rewind", Description: "查看可回退的工作区快照与确认恢复说明", Available: commandsOn},
		{Name: "/watch", Usage: "/watch", Description: "查看当前会话的有界只读监测任务状态", Available: commandsOn},
	}
}

func isP3SessionCommand(cmd string) bool {
	switch cmd {
	case "/tree", "/checkpoint", "/rewind", "/watch":
		return true
	}
	return false
}

func (s *AgentService) handleP3SessionCommand(ctx context.Context, sess *AgentSession, principal *store.Principal, cmd string, req AgentSessionCommandRequest) (*AgentSessionCommandResponse, bool, error) {
	if !isP3SessionCommand(cmd) {
		return nil, false, nil
	}
	reqID := strings.TrimSpace(req.RequestID)
	switch cmd {
	case "/tree":
		if s.SessionTree == nil {
			return nil, true, errors.New("会话树服务未初始化")
		}
		tree, err := s.SessionTree.GetSessionTree(ctx, sess, principal)
		if err != nil {
			return nil, true, err
		}
		summary := fmt.Sprintf("会话树共 %d 个节点，revision=%d，branched=%v", len(tree.Nodes), tree.BranchRevision, tree.Branched)
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: reqID,
			HandledBy: "go", Summary: summary, Data: tree,
		}, true, nil

	case "/checkpoint":
		if s.Checkpoints == nil {
			return nil, true, errors.New("快照服务未初始化")
		}
		args := strings.ToLower(strings.TrimSpace(req.Args))
		if args == "save" || args == "create" {
			owner := ""
			if principal != nil {
				owner = strings.TrimSpace(principal.User.ID)
			}
			ck, err := s.Checkpoints.CreateCheckpoint(ctx, sess, owner, CheckpointCreateRequest{
				SourceTool: "slash_checkpoint",
			})
			if err != nil {
				return nil, true, err
			}
			summary := fmt.Sprintf("已创建工作区快照 %s（%d 字节）", ck.CheckpointID, ck.TotalBytes)
			return &AgentSessionCommandResponse{
				SessionID: sess.ID, Command: cmd, RequestID: reqID,
				HandledBy: "go", Summary: summary, Data: ck,
			}, true, nil
		}
		items, err := s.Checkpoints.ListCheckpoints(ctx, sess.ID, 30)
		if err != nil {
			return nil, true, err
		}
		summary := fmt.Sprintf("当前会话共有 %d 个工作区快照", len(items))
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: reqID,
			HandledBy: "go", Summary: summary, Data: map[string]any{"items": items},
		}, true, nil

	case "/rewind":
		if s.Checkpoints == nil {
			return nil, true, errors.New("快照服务未初始化")
		}
		items, err := s.Checkpoints.ListCheckpoints(ctx, sess.ID, 10)
		if err != nil {
			return nil, true, err
		}
		summary := fmt.Sprintf("共 %d 个可预览/恢复的快照；请先预览 diff 再通过 confirm=true 与 expected_hashes 执行恢复（外部操作不会回滚）", len(items))
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: reqID,
			HandledBy: "go", Summary: summary,
			Data: map[string]any{
				"items":                        items,
				"external_ops_not_rolled_back": true,
				"requires_explicit_confirm":    true,
			},
		}, true, nil

	case "/watch":
		if s.Watches == nil {
			return nil, true, errors.New("监测服务未初始化")
		}
		items, err := s.Watches.ListWatches(ctx, sess, principal, 20)
		if err != nil {
			return nil, true, err
		}
		activeCount := 0
		for _, it := range items {
			if it.Status == store.WatchStatusActive {
				activeCount++
			}
		}
		summary := fmt.Sprintf("当前会话共 %d 个监测任务（活跃 %d 个）", len(items), activeCount)
		return &AgentSessionCommandResponse{
			SessionID: sess.ID, Command: cmd, RequestID: reqID,
			HandledBy: "go", Summary: summary, Data: map[string]any{"items": items},
		}, true, nil
	}
	return nil, false, nil
}

// SessionTreeNode 描述返回给前端/Sidecar 的会话树节点摘要（不泄露原始完整载荷）。
type SessionTreeNode struct {
	EntryID   string `json:"entry_id"`
	ParentID  string `json:"parent_id,omitempty"`
	Seq       int    `json:"seq"`
	EntryType string `json:"entry_type"`
	Role      string `json:"role,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// SessionTreeResponse 是 GET /api/agent/sessions/:id/tree 的响应数据。
type SessionTreeResponse struct {
	SessionID         string            `json:"session_id"`
	SdkSessionID      string            `json:"sdk_session_id"`
	ActiveLeafEntryID string            `json:"active_leaf_entry_id,omitempty"`
	BranchRevision    int64             `json:"branch_revision"`
	Branched          bool              `json:"branched"`
	ActiveAncestorIDs []string          `json:"active_ancestor_ids"`
	Nodes             []SessionTreeNode `json:"nodes"`
}

// SessionBranchRequest 是 POST /api/agent/sessions/:id/branch 的请求体。
type SessionBranchRequest struct {
	Mode         string `json:"mode"`
	EntryID      string `json:"entry_id"`
	ExpectedLeaf string `json:"expected_leaf,omitempty"`
	Revision     *int64 `json:"revision,omitempty"`
}

// SessionBranchForkResponse 是 mode="fork" 的响应数据。
type SessionBranchForkResponse struct {
	Mode            string        `json:"mode"`
	SourceSessionID string        `json:"source_session_id"`
	SourceEntryID   string        `json:"source_entry_id"`
	NewSessionID    string        `json:"new_session_id"`
	SdkSessionID    string        `json:"sdk_session_id"`
	CopiedEntries   int           `json:"copied_entries"`
	Session         *AgentSession `json:"session"`
}

// SessionBranchSwitchResponse 是 mode="switch" 的响应数据。
type SessionBranchSwitchResponse struct {
	Mode              string   `json:"mode"`
	SessionID         string   `json:"session_id"`
	ActiveLeafEntryID string   `json:"active_leaf_entry_id"`
	BranchRevision    int64    `json:"branch_revision"`
	Branched          bool     `json:"branched"`
	ActiveAncestorIDs []string `json:"active_ancestor_ids"`
}

// AgentSessionTreeService 提供 Pi 个人会话的树查询与安全分支（fork / CAS switch）能力。
type AgentSessionTreeService struct {
	repo     store.AgentSessionTreeRepository
	sessions *AgentSessionStore
	entries  store.AgentSessionEntriesRepository
}

// NewAgentSessionTreeService 创建会话树服务实例。
func NewAgentSessionTreeService(repo store.AgentSessionTreeRepository, sessions *AgentSessionStore, entries store.AgentSessionEntriesRepository) *AgentSessionTreeService {
	return &AgentSessionTreeService{
		repo:     repo,
		sessions: sessions,
		entries:  entries,
	}
}

func (s *AgentSessionTreeService) activeRepo() store.AgentSessionTreeRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentSessionTreeRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentSessionTreeService) activeEntries() store.AgentSessionEntriesRepository {
	if s == nil {
		return nil
	}
	return s.entries
}

// validatePersonalPiSession 严格校验会话归属与 Pi 会话前缀；系统会话与旧版 Claude 会话拒绝树分支操作。
func validatePersonalPiSession(sess *AgentSession, principal *store.Principal) error {
	if sess == nil {
		return ErrSessionNotFound
	}
	if IsSystemSession(sess) {
		return fmt.Errorf("%w: 系统会话请使用 POST /api/agent/sessions/%s/fork", ErrSystemSessionUseFork, sess.ID)
	}
	owner := strings.TrimSpace(sess.OwnerUserID)
	if owner == "" {
		return ErrSessionEntryOwnerMismatchCompat
	}
	if principal != nil {
		uid := strings.TrimSpace(principal.User.ID)
		if uid == "" || uid != owner {
			return ErrSessionEntryOwnerMismatchCompat
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(sess.SdkSessionID), "pi:") {
		return fmt.Errorf("%w: 仅个人 Pi 会话支持树状分支操作", ErrLegacySessionReadonly)
	}
	return nil
}

// ErrSessionEntryOwnerMismatchCompat 暴露归属不匹配语义供控制器映射 HTTP 403。
var ErrSessionEntryOwnerMismatchCompat = store.ErrSessionEntryOwnerMismatch

// BranchHead 在组装模型请求和空闲命令时读取同一份分支头。读取失败不能退回全量历史。
func (s *AgentSessionTreeService) BranchHead(ctx context.Context, sessionID string) (string, bool, error) {
	if s == nil || sessionID == "" {
		return "", false, nil
	}
	repo := s.activeRepo()
	if repo == nil {
		return "", false, nil
	}
	st, err := repo.GetSessionBranchState(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	if st == nil || st.Branched && st.ActiveLeafEntryID == "" {
		return "", false, store.ErrBranchConflict
	}
	return st.ActiveLeafEntryID, st.Branched, nil
}

// GetSessionTree 查询指定个人 Pi 会话的树状节点、分支头与活跃祖先链。
func (s *AgentSessionTreeService) GetSessionTree(ctx context.Context, sess *AgentSession, principal *store.Principal) (*SessionTreeResponse, error) {
	if err := validatePersonalPiSession(sess, principal); err != nil {
		return nil, err
	}
	entriesRepo := s.activeEntries()
	if entriesRepo == nil {
		return nil, errors.New("会话条目仓储未初始化")
	}
	owner := strings.TrimSpace(sess.OwnerUserID)
	entries, err := entriesRepo.ListEntries(ctx, sess.SdkSessionID, owner)
	if err != nil {
		return nil, err
	}

	nodes := make([]SessionTreeNode, 0, len(entries))
	byID := make(map[string]store.AgentSessionEntry, len(entries))
	for _, e := range entries {
		byID[e.EntryID] = e
		role, turnID := extractEntryRoleAndTurn(e.Payload)
		nodes = append(nodes, SessionTreeNode{
			EntryID:   e.EntryID,
			ParentID:  e.ParentID,
			Seq:       e.Seq,
			EntryType: e.EntryType,
			Role:      role,
			TurnID:    turnID,
			CreatedAt: e.CreatedAt,
		})
	}

	var activeLeaf string
	var revision int64 = 1
	var branched bool
	if repo := s.activeRepo(); repo != nil {
		st, err := repo.GetSessionBranchState(ctx, sess.ID)
		if err == nil && st != nil {
			activeLeaf = strings.TrimSpace(st.ActiveLeafEntryID)
			revision = st.BranchRevision
			if revision <= 0 {
				revision = 1
			}
			branched = st.Branched
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if activeLeaf == "" && len(entries) > 0 {
		activeLeaf = entries[len(entries)-1].EntryID
	}

	ancestors := make([]string, 0)
	if activeLeaf != "" {
		if chain, cerr := computeAncestorChain(byID, activeLeaf); cerr == nil {
			for _, e := range chain {
				ancestors = append(ancestors, e.EntryID)
			}
		}
	}

	return &SessionTreeResponse{
		SessionID:         sess.ID,
		SdkSessionID:      sess.SdkSessionID,
		ActiveLeafEntryID: activeLeaf,
		BranchRevision:    revision,
		Branched:          branched,
		ActiveAncestorIDs: ancestors,
		Nodes:             nodes,
	}, nil
}

// BranchSession 对个人 Pi 会话执行 fork（克隆新会话，原会话不变）或 switch（原子 CAS 切换活跃分支头）。
func (s *AgentSessionTreeService) BranchSession(ctx context.Context, sess *AgentSession, principal *store.Principal, req SessionBranchRequest) (any, error) {
	if err := validatePersonalPiSession(sess, principal); err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "fork" && mode != "switch" {
		return nil, fmt.Errorf("%w: mode 必须为 fork 或 switch", ErrBranchValidation)
	}
	targetID := strings.TrimSpace(req.EntryID)
	if targetID == "" {
		return nil, fmt.Errorf("%w: entry_id 不能为空", ErrBranchValidation)
	}
	if mode == "switch" {
		if isSessionTurnActive(sess.ID) {
			return nil, fmt.Errorf("%w: 当前会话有正在执行的回合，禁止切换分支头", ErrBranchTurnActive)
		}
		if s.activeRepo() == nil {
			return nil, fmt.Errorf("%w: 当前单机无事务模式不支持原子 switch，请使用 mode=fork", ErrBranchSwitchRequiresPG)
		}
		if req.Revision == nil || *req.Revision < 1 {
			return nil, fmt.Errorf("%w: switch 模式必须提供有效的 revision (>= 1)", ErrBranchValidation)
		}
	}

	entriesRepo := s.activeEntries()
	if entriesRepo == nil {
		return nil, errors.New("会话条目仓储未初始化")
	}
	owner := strings.TrimSpace(sess.OwnerUserID)
	entries, err := entriesRepo.ListEntries(ctx, sess.SdkSessionID, owner)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.AgentSessionEntry, len(entries))
	for _, e := range entries {
		if _, dup := byID[e.EntryID]; dup {
			return nil, fmt.Errorf("%w: 会话树存在重复节点 %s", ErrBranchValidation, e.EntryID)
		}
		byID[e.EntryID] = e
	}
	chain, err := computeAncestorChain(byID, targetID)
	if err != nil {
		return nil, err
	}
	if reason, split := wouldSplitToolBatch(chain, entries); split {
		return nil, fmt.Errorf("%w: %s", ErrBranchToolBatchSplit, reason)
	}

	if mode == "fork" {
		return s.forkPiBranch(ctx, sess, owner, targetID, chain)
	}

	repo := s.activeRepo()
	casExpectedLeaf := strings.TrimSpace(req.ExpectedLeaf)
	if len(entries) > 0 {
		if st, serr := repo.GetSessionBranchState(ctx, sess.ID); serr == nil && st != nil && strings.TrimSpace(st.ActiveLeafEntryID) == "" {
			// 新建线性 Pi 会话在 DB 中 active_leaf_entry_id 为 NULL/""，GetSessionTree 合成返回 entries[last].EntryID；
			// 首次切换时允许调用方传入 "" 或合成叶子 ID，均映射为 DB 真实空值执行 CAS（同时仍严格校验 revision）。
			latestID := entries[len(entries)-1].EntryID
			if casExpectedLeaf == latestID {
				casExpectedLeaf = ""
			}
		}
	}
	updated, err := repo.SwitchSessionBranchCAS(ctx, sess.ID, casExpectedLeaf, *req.Revision, targetID)
	if err != nil {
		if errors.Is(err, store.ErrBranchConflict) {
			return nil, fmt.Errorf("%w: 会话分支头或版本已变更，请刷新会话树后重试", ErrBranchConflict)
		}
		return nil, err
	}
	ancestors := make([]string, 0, len(chain))
	for _, e := range chain {
		ancestors = append(ancestors, e.EntryID)
	}
	return &SessionBranchSwitchResponse{
		Mode:              "switch",
		SessionID:         sess.ID,
		ActiveLeafEntryID: updated.ActiveLeafEntryID,
		BranchRevision:    updated.BranchRevision,
		Branched:          updated.Branched,
		ActiveAncestorIDs: ancestors,
	}, nil
}

func (s *AgentSessionTreeService) forkPiBranch(ctx context.Context, src *AgentSession, owner, sourceEntryID string, chain []store.AgentSessionEntry) (*SessionBranchForkResponse, error) {
	if s.sessions == nil {
		return nil, errors.New("会话存储未初始化")
	}
	newSdkID := "pi:" + uuid.NewString()
	nowT := time.Now().UTC()
	nowStr := nowT.Format(time.RFC3339)

	title := strings.TrimSpace(src.Title)
	if title == "" {
		title = "分支会话"
	} else if !strings.HasPrefix(title, "分支：") {
		title = truncateRunes("分支："+title, 48)
	}

	forked := &AgentSession{
		ID:                  "s-" + uuid.NewString()[:8],
		OwnerUserID:         owner,
		SdkSessionID:        newSdkID,
		Title:               title,
		TitleSource:         AgentTitleSourceRule,
		Kind:                "",
		SourceCluster:       strings.TrimSpace(src.SourceCluster),
		SourceNamespace:     strings.TrimSpace(src.SourceNamespace),
		SourceRef:           strings.TrimSpace(src.SourceRef),
		WorkspaceID:         newWorkspaceID(),
		ProviderID:          src.ProviderID,
		ProviderName:        src.ProviderName,
		ModelID:             src.ModelID,
		Effort:              src.Effort,
		ForkedFromSessionID: src.ID,
		CreatedAt:           nowStr,
		UpdatedAt:           nowStr,
		UpdatedAtSortKey:    formatSessionSortKey(nowT, nowStr),
		UpdatedAtTime:       nowT,
	}

	idMap := make(map[string]string, len(chain))
	copied := make([]store.AgentSessionEntry, 0, len(chain))
	for i, e := range chain {
		newEntryID := "e-" + uuid.NewString()
		idMap[e.EntryID] = newEntryID
		newParentID := ""
		if strings.TrimSpace(e.ParentID) != "" {
			newParentID = idMap[e.ParentID]
		}
		payload := append(json.RawMessage(nil), e.Payload...)
		if len(payload) == 0 {
			payload = json.RawMessage(`{}`)
		}
		copied = append(copied, store.AgentSessionEntry{
			SessionID: newSdkID,
			UserID:    owner,
			EntryID:   newEntryID,
			ParentID:  newParentID,
			Seq:       i + 1,
			EntryType: e.EntryType,
			Payload:   payload,
			CreatedAt: e.CreatedAt,
		})
	}

	// 先持久化新会话条目，再写入会话元数据，避免出现有元数据却无条目的悬空分支会话。
	if err := s.entries.AppendEntries(ctx, newSdkID, owner, copied); err != nil {
		return nil, err
	}
	if err := s.persistForkedSession(ctx, forked); err != nil {
		return nil, err
	}
	return &SessionBranchForkResponse{
		Mode:            "fork",
		SourceSessionID: src.ID,
		SourceEntryID:   sourceEntryID,
		NewSessionID:    forked.ID,
		SdkSessionID:    newSdkID,
		CopiedEntries:   len(copied),
		Session:         forked,
	}, nil
}

func (s *AgentSessionTreeService) persistForkedSession(ctx context.Context, forked *AgentSession) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return rt.Agent.UpsertSession(qCtx, sessionToRecord(forked))
	}
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	cp := *forked
	s.sessions.sessions[cp.ID] = &cp
	if s.sessions.filePath != "" {
		if err := s.sessions.saveLocked(); err != nil {
			logger.Error("保存 fork 分支会话失败: " + err.Error())
			delete(s.sessions.sessions, cp.ID)
			return err
		}
	}
	return nil
}

// computeAncestorChain 从 leafID 沿 parent_id 向上回溯并检测缺失父节点与环路，返回 root -> leaf 顺序。
func computeAncestorChain(byID map[string]store.AgentSessionEntry, leafID string) ([]store.AgentSessionEntry, error) {
	if _, ok := byID[leafID]; !ok {
		return nil, fmt.Errorf("%w: 目标节点 %s 不存在", ErrBranchValidation, leafID)
	}
	visited := make(map[string]bool)
	rev := make([]store.AgentSessionEntry, 0)
	cur := leafID
	for cur != "" {
		if visited[cur] {
			return nil, fmt.Errorf("%w: 会话树存在环路（节点 %s）", ErrBranchValidation, cur)
		}
		e, ok := byID[cur]
		if !ok {
			return nil, fmt.Errorf("%w: 会话树父节点 %s 缺失", ErrBranchValidation, cur)
		}
		visited[cur] = true
		rev = append(rev, e)
		cur = strings.TrimSpace(e.ParentID)
	}
	// 反转得到 root -> leaf
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

// wouldSplitToolBatch 检测目标祖先链是否截断了一组 tool_call / tool_result 批次：
//  1. 祖先链中出现未配对的 tool_result（缺少对应的前置 tool_call）；
//  2. 祖先链中存在未拿到结果的 tool_call，且整棵树中已存在对应 tool_result。
func wouldSplitToolBatch(chain []store.AgentSessionEntry, allEntries []store.AgentSessionEntry) (string, bool) {
	calledOnChain := make(map[string]struct{})
	answeredOnChain := make(map[string]struct{})

	for _, e := range chain {
		calls, results := extractEntryToolCallAndResultIDs(e.Payload)
		for _, rid := range results {
			if _, hasCall := calledOnChain[rid]; !hasCall {
				return fmt.Sprintf("节点 %s 所在路径包含未配对的 tool_result (%s)", e.EntryID, rid), true
			}
			answeredOnChain[rid] = struct{}{}
		}
		for _, cid := range calls {
			calledOnChain[cid] = struct{}{}
		}
	}

	unanswered := make(map[string]struct{})
	for cid := range calledOnChain {
		if _, ok := answeredOnChain[cid]; !ok {
			unanswered[cid] = struct{}{}
		}
	}
	if len(unanswered) == 0 {
		return "", false
	}

	for _, e := range allEntries {
		_, results := extractEntryToolCallAndResultIDs(e.Payload)
		for _, rid := range results {
			if _, pending := unanswered[rid]; pending {
				return fmt.Sprintf("分支点会截断 tool_call (%s) 与其 tool_result", rid), true
			}
		}
	}
	return "", false
}

func extractEntryRoleAndTurn(raw json.RawMessage) (role string, turnID string) {
	if len(raw) == 0 {
		return "", ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return "", ""
	}
	role = firstNonEmptyAnyString(m["role"])
	if role == "" {
		if msg, ok := m["message"].(map[string]any); ok {
			role = firstNonEmptyAnyString(msg["role"])
		}
	}
	turnID = firstNonEmptyAnyString(m["_kubea_turn_id"], m["turn_id"], m["turnId"])
	return role, turnID
}

func extractEntryToolCallAndResultIDs(raw json.RawMessage) (calls []string, results []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, nil
	}
	// Pi/OpenAI/Anthropic 兼容：同时支持顶层字段与 payload.message 内嵌字段
	target := m
	if msg, ok := m["message"].(map[string]any); ok {
		target = msg
	}
	role := strings.ToLower(firstNonEmptyAnyString(target["role"], m["role"]))
	if role == "tool" || role == "toolresult" || role == "tool_result" {
		if id := firstNonEmptyAnyString(target["tool_call_id"], target["toolCallId"], m["tool_call_id"], m["toolCallId"]); id != "" {
			results = append(results, id)
		}
	}
	for _, key := range []string{"tool_calls", "toolCalls"} {
		if arr, ok := target[key].([]any); ok {
			for _, item := range arr {
				if obj, ok := item.(map[string]any); ok {
					if id := firstNonEmptyAnyString(obj["id"], obj["tool_call_id"], obj["toolCallId"]); id != "" {
						calls = append(calls, id)
					}
				}
			}
		}
	}
	if content, ok := target["content"].([]any); ok {
		for _, item := range content {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.ToLower(firstNonEmptyAnyString(obj["type"]))
			switch typ {
			case "tool_use", "toolcall", "tool_call":
				if id := firstNonEmptyAnyString(obj["id"], obj["tool_call_id"], obj["toolCallId"]); id != "" {
					calls = append(calls, id)
				}
			case "tool_result", "toolresult":
				if id := firstNonEmptyAnyString(obj["tool_use_id"], obj["toolUseId"], obj["tool_call_id"], obj["toolCallId"]); id != "" {
					results = append(results, id)
				}
			}
		}
	}
	return calls, results
}

func isSessionTurnActive(sessionID string) bool {
	if Turns == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	lt := Turns.Get(sessionID)
	return lt != nil && !lt.Done()
}

func firstNonEmptyAnyString(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok {
			if tr := strings.TrimSpace(s); tr != "" {
				return tr
			}
		}
	}
	return ""
}
