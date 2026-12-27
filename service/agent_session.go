package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 会话元数据存储（业务 session_id ↔ SDK sessionId 映射 + 用量累计）=====
// 消息正文在 sidecar 的 CLI transcript 里，这里只存元数据。

// AgentSessionKindInvestigate 告警分诊会话（AI 助手列表默认过滤，经「深入追问」深链打开）
const AgentSessionKindInvestigate = "investigate"

// AgentSessionKindSchedule 定时巡检会话（AI 助手列表按定时组过滤，可从报告深链追问）
const AgentSessionKindSchedule = "schedule"

// 会话标题来源标记（TitleSource 为空表示原始首句兜底、尚待智能总结）
const (
	AgentTitleSourceRule   = "rule"   // 规则提炼（终端直通命令 / 极短寒暄 / 告警分诊与定时巡检标题）
	AgentTitleSourceAI     = "ai"     // 大模型异步智能总结标题
	AgentTitleSourceManual = "manual" // 用户手动重命名标题（禁止自动覆盖）
)

// AgentSession 一条对话会话的元数据
type AgentSession struct {
	ID              string `json:"id"`
	OwnerUserID     string `json:"owner_user_id,omitempty"`
	SdkSessionID    string `json:"sdk_session_id"`         // 最近一次使用的 SDK sessionId（resume 凭据）
	Title           string `json:"title"`                  // 会话展示标题
	TitleSource     string `json:"title_source,omitempty"` // 空=待智能总结；rule/ai/manual
	Kind            string `json:"kind,omitempty"`         // 空=人工对话；investigate=告警分诊；schedule=定时巡检
	SourceCluster   string `json:"source_cluster,omitempty"`
	SourceNamespace string `json:"source_namespace,omitempty"`
	SourceRef       string `json:"source_ref,omitempty"`
	// WorkspaceID 会话工作目录 id（<data>/workspaces/<id>，sidecar 以其为 cwd 落文件）；旧会话为空
	WorkspaceID          string    `json:"workspace_id,omitempty"`
	ProviderID           string    `json:"provider_id"`
	ProviderName         string    `json:"provider_name"`
	ModelID              string    `json:"model_id"`
	Effort               string    `json:"effort"`
	SubagentProviderID   string    `json:"subagent_provider_id,omitempty"`
	SubagentProviderName string    `json:"subagent_provider_name,omitempty"`
	SubagentModelID      string    `json:"subagent_model_id,omitempty"`
	SubagentEffort       string    `json:"subagent_effort,omitempty"`
	SubagentEnabled      *bool     `json:"subagent_enabled,omitempty"`
	ProviderOwnerID      string    `json:"provider_owner_id,omitempty"`
	ModelLabel           string    `json:"model_label,omitempty"`
	ForkedFromSessionID  string    `json:"forked_from_session_id,omitempty"`
	CreatedAt            string    `json:"created_at"`
	UpdatedAt            string    `json:"updated_at"`
	UpdatedAtSortKey     string    `json:"updated_at_sort_key,omitempty"`
	UpdatedAtTime        time.Time `json:"-"`
	// 用量累计（每次 done 事件累加）
	TotalInputTokens  int64           `json:"total_input_tokens"`
	TotalOutputTokens int64           `json:"total_output_tokens"`
	TotalCostUSD      float64         `json:"total_cost_usd"`
	LastContextTokens int64           `json:"last_context_tokens,omitempty"`
	LastContextWindow int             `json:"last_context_window,omitempty"`
	LastContextUsage  json.RawMessage `json:"last_context_usage,omitempty"`
}

// AgentSessionStore 会话元数据存储（HA 使用 MySQL agent_sessions，本地回落 JSON 文件）
type AgentSessionStore struct {
	filePath  string
	mu        sync.RWMutex
	sessions  map[string]*AgentSession
	sidecarFS *SidecarFSClient
	onDelete  func(sessionID string)
}

// SetOnDelete 注册会话删除回调（用于级联吊销关联受管归档并触发异步清理）。
func (s *AgentSessionStore) SetOnDelete(fn func(sessionID string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onDelete = fn
	s.mu.Unlock()
}

// SetSidecarFS 注入远程 Sidecar FS 客户端，供删除会话时同步清理远程 workspace 目录
func (s *AgentSessionStore) SetSidecarFS(fsClient *SidecarFSClient) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sidecarFS = fsClient
	s.mu.Unlock()
}

func formatSessionSortKey(t time.Time, fallback string) string {
	if t.IsZero() {
		if strings.TrimSpace(fallback) == "" {
			return ""
		}
		parsed, err := parseFlexibleTime(fallback)
		if err != nil {
			return ""
		}
		t = parsed
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// IsSystemSession 判断会话是否为后台自动分诊/巡检或 system: 归属的系统会话，禁止被人工请求认领。
func IsSystemSession(sess *AgentSession) bool {
	if sess == nil {
		return false
	}
	if strings.TrimSpace(sess.Kind) != "" {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(sess.OwnerUserID), "system:")
}

// NewAgentSessionStore 加载或创建会话存储（HA 启用时直连 MySQL；文件损坏时备份并从空启动）
func NewAgentSessionStore(filePath string) (*AgentSessionStore, error) {
	s := &AgentSessionStore{filePath: filePath, sessions: map[string]*AgentSession{}}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		return s, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("读取 sessions 文件失败: %w", err)
	}
	if len(raw) == 0 {
		return s, nil
	}
	var list []*AgentSession
	if err := json.Unmarshal(raw, &list); err != nil {
		backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(filePath, backup); rerr != nil {
			return nil, fmt.Errorf("sessions 文件损坏且备份失败: %w（原始错误: %v）", rerr, err)
		}
		logger.Error("sessions 文件损坏，已备份到 " + backup + " 并从空启动")
		return s, nil
	}
	dirty := false
	for _, sess := range list {
		if sess.UpdatedAtSortKey != "" {
			if updatedAt, err := time.Parse(time.RFC3339Nano, sess.UpdatedAtSortKey); err == nil {
				sess.UpdatedAtTime = updatedAt.UTC()
			}
		}
		// 清洗尚未做智能总结的历史标题（多行模板截断残留、口语赘词、! 命令等；不改动 UpdatedAt，
		// 普通对话仍保持 TitleSource=="" 以便模型网络可达时异步升级为 AI 总结）
		if sess.TitleSource == "" && strings.TrimSpace(sess.Title) != "" {
			if strings.HasPrefix(strings.TrimSpace(sess.Title), "智能巡检解读：") {
				firstLine := collapseWhitespace(strings.SplitN(strings.TrimSpace(sess.Title), "\n", 2)[0])
				if firstLine != "" {
					next := truncateRunes(firstLine, 48)
					if sess.Title != next || sess.TitleSource != AgentTitleSourceRule {
						sess.Title = next
						sess.TitleSource = AgentTitleSourceRule
						dirty = true
					}
				}
			} else {
				cleaned, src := CleanInitialTitle(sess.Title, sess.Kind)
				if cleaned != "" && (sess.Title != cleaned || sess.TitleSource != src) {
					sess.Title = cleaned
					sess.TitleSource = src
					dirty = true
				}
			}
		}
		s.sessions[sess.ID] = sess
	}
	if dirty {
		_ = s.saveLocked()
	}
	return s, nil
}

func (s *AgentSessionStore) saveLocked() error {
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	list := make([]*AgentSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

// Get 取会话
func (s *AgentSessionStore) Get(id string) *AgentSession {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.Agent.GetSession(ctx, id)
		cancel()
		if err != nil {
			if err != store.ErrNotFound {
				logger.Warn("读取 MySQL session 失败: " + err.Error())
			}
			return nil
		}
		return sessionFromRecord(rec)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sess, ok := s.sessions[id]; ok {
		cp := *sess
		return &cp
	}
	return nil
}

// List 全部会话（按更新时间倒序）
func (s *AgentSessionStore) List() []*AgentSession {
	return s.ListForOwner("")
}

// ListForOwner 按归属用户列出会话（ownerUserID 为空返回全部；按 UpdatedAt 倒序，永不返回 nil 切片）
func (s *AgentSessionStore) ListForOwner(ownerUserID string) []*AgentSession {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recs, err := rt.Agent.ListSessions(ctx, ownerUserID)
		cancel()
		if err != nil {
			logger.Warn("列出 MySQL sessions 失败: " + err.Error())
			return []*AgentSession{}
		}
		out := make([]*AgentSession, 0, len(recs))
		for i := range recs {
			out = append(out, sessionFromRecord(&recs[i]))
		}
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]*AgentSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if ownerUserID != "" && sess.OwnerUserID != ownerUserID {
			continue
		}
		cp := *sess
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UpdatedAt > list[j].UpdatedAt })
	return list
}

func sessionUpdatedAtTime(sess *AgentSession) time.Time {
	if sess == nil {
		return time.Time{}
	}
	if !sess.UpdatedAtTime.IsZero() {
		return sess.UpdatedAtTime.UTC()
	}
	if t, err := parseFlexibleTime(sess.UpdatedAt); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func sessionMatchesListFilter(kind, ownerUserID, sourceCluster string, filter store.SessionListFilter) bool {
	k := strings.TrimSpace(kind)
	owner := strings.TrimSpace(ownerUserID)
	uid := strings.TrimSpace(filter.OwnerUserID)
	if !filter.EnforceRBACScope {
		if uid == "" {
			return true
		}
		isSys := k == AgentSessionKindSchedule || k == AgentSessionKindInvestigate
		return owner == uid || (filter.IncludeSystemKinds && isSys)
	}
	switch {
	case k == AgentSessionKindSchedule || owner == "system:schedule":
		return filter.AllowScheduleSessions
	case k == AgentSessionKindInvestigate || owner == "system:investigate":
		if filter.AllowAllInvestigate {
			return true
		}
		sc := strings.TrimSpace(sourceCluster)
		if sc == "" {
			return filter.IncludeEmptyInvestigate
		}
		for _, allowed := range filter.AllowedInvestigateClusters {
			if strings.TrimSpace(allowed) == sc {
				return true
			}
		}
		return false
	default:
		return k == "" && !strings.HasPrefix(owner, "system:") && uid != "" && owner == uid
	}
}

func hasAllowedSessionScopeBranch(filter store.SessionListFilter) bool {
	if !filter.EnforceRBACScope {
		return true
	}
	uid := strings.TrimSpace(filter.OwnerUserID)
	if (uid != "" && !strings.HasPrefix(uid, "system:")) || filter.AllowScheduleSessions || filter.AllowAllInvestigate || filter.IncludeEmptyInvestigate {
		return true
	}
	for _, c := range filter.AllowedInvestigateClusters {
		if strings.TrimSpace(c) != "" {
			return true
		}
	}
	return false
}

// ListPage 分页列出会话（支持 RBAC 范围下推、updated_at+id 复合游标与上限截断；数据库查询失败时透传错误以便客户端保留游标重试）。
func (s *AgentSessionStore) ListPage(filter store.SessionListFilter) ([]*AgentSession, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.ListPageContext(ctx, filter)
}

// ListPageContext 使用调用方的上下文与截止时间分页查询。
func (s *AgentSessionStore) ListPageContext(ctx context.Context, filter store.SessionListFilter) ([]*AgentSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if filter.Limit <= 0 {
		filter.Limit = 200
	} else if filter.Limit > 500 {
		filter.Limit = 500
	}
	if !hasAllowedSessionScopeBranch(filter) {
		return []*AgentSession{}, false, nil
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		recs, hasMore, err := rt.Agent.ListSessionsPage(ctx, filter)
		if err != nil {
			logger.Warn("分页查询 PostgreSQL sessions 失败: " + err.Error())
			return nil, false, err
		}
		out := make([]*AgentSession, 0, len(recs))
		for i := range recs {
			out = append(out, sessionFromRecord(&recs[i]))
		}
		return out, hasMore, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	beforeID := strings.TrimSpace(filter.BeforeID)
	list := make([]*AgentSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if !sessionMatchesListFilter(sess.Kind, sess.OwnerUserID, sess.SourceCluster, filter) {
			continue
		}
		if filter.Before != nil && !filter.Before.IsZero() {
			t := sessionUpdatedAtTime(sess)
			b := filter.Before.UTC()
			if beforeID != "" {
				if !(t.Before(b) || (t.Equal(b) && sess.ID > beforeID)) {
					continue
				}
			} else if !t.Before(b) {
				continue
			}
		}
		cp := *sess
		cp.UpdatedAtSortKey = formatSessionSortKey(cp.UpdatedAtTime, cp.UpdatedAt)
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		ti, tj := sessionUpdatedAtTime(list[i]), sessionUpdatedAtTime(list[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return list[i].ID < list[j].ID
	})
	hasMore := false
	if len(list) > filter.Limit {
		hasMore = true
		list = list[:filter.Limit]
	}
	return list, hasMore, nil
}

// DeleteExpiredSystemSessions 清理 updated_at 早于 cutoff 的 investigate/schedule 系统会话。
func (s *AgentSessionStore) DeleteExpiredSystemSessions(cutoff time.Time) int {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		n, err := rt.Agent.DeleteExpiredSystemSessions(ctx, cutoff)
		cancel()
		if err != nil {
			logger.Warn("清理过期系统会话失败: " + err.Error())
			return 0
		}
		return int(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	for id, sess := range s.sessions {
		if sess == nil || (sess.Kind != AgentSessionKindInvestigate && sess.Kind != AgentSessionKindSchedule) {
			continue
		}
		t, err := parseFlexibleTime(sess.UpdatedAt)
		if err == nil && t.Before(cutoff) {
			delete(s.sessions, id)
			removed++
		}
	}
	if removed > 0 {
		_ = s.saveLocked()
	}
	return removed
}

// Create 新建会话（首屏先走 CleanInitialTitle 规则清洗兜底，真实人工对话再异步升级为 AI 总结标题）
func (s *AgentSessionStore) Create(title, kind, providerID, providerName, modelID, effort string) *AgentSession {
	return s.CreateWithOwner("", title, kind, providerID, providerName, modelID, effort)
}

// CreateWithOwner 新建带归属用户的会话（支持多租户用户隔离）
func (s *AgentSessionStore) CreateWithOwner(ownerUserID, title, kind, providerID, providerName, modelID, effort string) *AgentSession {
	return s.CreateWithMeta(ownerUserID, title, kind, "", "", "", providerID, providerName, modelID, effort)
}

// CreateWithMeta 新建带归属用户与来源维度（集群/命名空间/关联对象）的会话
func (s *AgentSessionStore) CreateWithMeta(ownerUserID, title, kind, sourceCluster, sourceNamespace, sourceRef, providerID, providerName, modelID, effort string) *AgentSession {
	nowT := time.Now().UTC()
	now := nowT.Format(time.RFC3339)
	cleanTitle, titleSource := CleanInitialTitle(title, kind)
	sess := &AgentSession{
		ID:               "s-" + uuid.NewString()[:8],
		OwnerUserID:      strings.TrimSpace(ownerUserID),
		Title:            cleanTitle,
		TitleSource:      titleSource,
		Kind:             kind,
		SourceCluster:    strings.TrimSpace(sourceCluster),
		SourceNamespace:  strings.TrimSpace(sourceNamespace),
		SourceRef:        strings.TrimSpace(sourceRef),
		WorkspaceID:      newWorkspaceID(),
		ProviderID:       providerID,
		ProviderName:     providerName,
		ModelID:          modelID,
		Effort:           effort,
		CreatedAt:        now,
		UpdatedAt:        now,
		UpdatedAtSortKey: formatSessionSortKey(nowT, now),
		UpdatedAtTime:    nowT,
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpsertSession(ctx, sessionToRecord(sess))
		cancel()
		if err != nil {
			logger.Error("写入 MySQL session 失败: " + err.Error())
		}
		cp := *sess
		return &cp
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.ID] = sess
	if err := s.saveLocked(); err != nil {
		logger.Error("保存 sessions 失败: " + err.Error())
	}
	cp := *sess
	return &cp
}

// SetTitle 补写标题（清洗规则与 Create 一致）。用于预建会话在首轮消息到达时命名；
// 已有标题的会话不覆盖——重命名请用 Rename，智能总结请用 SetSmartTitle
func (s *AgentSessionStore) SetTitle(id, title string) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		sess := s.Get(id)
		if sess == nil || sess.Title != "" {
			return
		}
		cleanTitle, titleSource := CleanInitialTitle(title, sess.Kind)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpdateSessionTitle(ctx, id, cleanTitle, titleSource, true)
		cancel()
		if err != nil {
			logger.Error("更新 MySQL session 标题失败: " + err.Error())
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil || sess.Title != "" {
		return
	}
	cleanTitle, titleSource := CleanInitialTitle(title, sess.Kind)
	nowT := time.Now().UTC()
	sess.Title = cleanTitle
	sess.TitleSource = titleSource
	sess.UpdatedAt = nowT.Format(time.RFC3339)
	sess.UpdatedAtSortKey = formatSessionSortKey(nowT, "")
	sess.UpdatedAtTime = nowT
	if err := s.saveLocked(); err != nil {
		logger.Error("保存 sessions 失败: " + err.Error())
	}
}

// SetSmartTitle 写入规则或 AI 智能总结标题（绝不覆盖用户手动重命名，且不改动 UpdatedAt 以保护时间分组排序）
func (s *AgentSessionStore) SetSmartTitle(id, title, source string) bool {
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		sess := s.Get(id)
		if sess == nil || sess.TitleSource == AgentTitleSourceManual {
			return false
		}
		if sess.Title == title && sess.TitleSource == source {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpdateSessionTitle(ctx, id, title, source, false)
		cancel()
		if err != nil {
			logger.Error("写入 MySQL 智能标题失败: " + err.Error())
			return false
		}
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil || sess.TitleSource == AgentTitleSourceManual {
		return false
	}
	if sess.Title == title && sess.TitleSource == source {
		return false
	}
	sess.Title = title
	sess.TitleSource = source
	if err := s.saveLocked(); err != nil {
		logger.Error("保存 sessions 失败: " + err.Error())
	}
	return true
}

// Rename 用户手动重命名会话（标记 TitleSource = manual，不改动 UpdatedAt）
func (s *AgentSessionStore) Rename(id, title string) (*AgentSession, error) {
	cleaned := collapseWhitespace(title)
	if cleaned == "" {
		return nil, errString("会话标题不能为空")
	}
	if runes := []rune(cleaned); len(runes) > 60 {
		cleaned = string(runes[:60])
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		sess := s.Get(id)
		if sess == nil {
			return nil, errString("会话不存在: " + id)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpdateSessionTitle(ctx, id, cleaned, AgentTitleSourceManual, false)
		cancel()
		if err != nil {
			return nil, err
		}
		sess.Title = cleaned
		sess.TitleSource = AgentTitleSourceManual
		return sess, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil {
		return nil, errString("会话不存在: " + id)
	}
	sess.Title = cleaned
	sess.TitleSource = AgentTitleSourceManual
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	cp := *sess
	return &cp, nil
}

// PendingTitleSessions 返回尚未完成标题总结的人工对话会话（按 UpdatedAt 倒序，优先处理列表顶部可见会话）
func (s *AgentSessionStore) PendingTitleSessions(limit int) []*AgentSession {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		fetchLimit := limit
		if fetchLimit <= 0 {
			fetchLimit = 200
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recs, err := rt.Agent.ListPendingTitleSessions(ctx, fetchLimit)
		cancel()
		if err != nil {
			logger.Warn("查询待补齐标题会话失败: " + err.Error())
			return []*AgentSession{}
		}
		out := make([]*AgentSession, 0, len(recs))
		for i := range recs {
			sess := sessionFromRecord(&recs[i])
			if isHumanSummarizableSession(sess) {
				out = append(out, sess)
			}
		}
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return out
	}

	s.mu.RLock()
	all := make([]*AgentSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		cp := *sess
		all = append(all, &cp)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt > all[j].UpdatedAt })
	s.mu.RUnlock()

	out := make([]*AgentSession, 0)
	for _, sess := range all {
		if !isHumanSummarizableSession(sess) {
			continue
		}
		if strings.TrimSpace(sess.Title) == "" || sess.TitleSource != "" {
			continue
		}
		out = append(out, sess)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

var (
	agentAlertPromptPattern  = regexp.MustCompile(`(?:告警|alert)[^「"']*?[「"']([^」"'\n]{2,48})[」"']`)
	agentAlertBracketPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]+)\s*·\s*\[[^\]]+\]\s*(.+)$`)
	agentAlertPrefixPattern  = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]{3,})\s+(?:帮我)?(?:分析|排查|看|查)(?:一?下)?(?:这个)?告警.*$`)
	agentAlertSuffixPattern  = regexp.MustCompile(`^(?:请|麻烦|你)?(?:去|帮我)?(?:查|看|分析|排查)(?:一?下)?(?:这个)?告警[:：\s]*([A-Za-z][A-Za-z0-9_]{3,})$`)
)

// 口语前导赘词（按由长到短排列，仅在剥离后仍余 >=3 个字符时生效）
var agentColloquialPrefixes = []string{
	"你帮我看一下", "你帮我看下", "帮我看一下", "帮我看下",
	"帮我查一下", "帮我查下", "帮我排查一下", "帮我排查",
	"帮我分析一下", "帮我分析下", "帮我分析",
	"麻烦帮我看下", "麻烦看一下", "麻烦看下",
	"请帮我查看", "请帮我看下", "请帮我分析",
	"你去看一下", "你去看下", "去看一下", "去看下",
	"去查一下", "去查下", "看一下", "看下",
	"查看一下", "查看下", "查一下", "查下",
	"请问一下", "请问", "我有个", "目前有个", "现在有个",
}

func isHumanSummarizableSession(sess *AgentSession) bool {
	if sess == nil || sess.Kind != "" {
		return false
	}
	t := strings.TrimSpace(sess.Title)
	return !strings.HasPrefix(t, "告警分诊：") &&
		!strings.HasPrefix(t, "告警分诊:") &&
		!strings.HasPrefix(t, "定时巡检：") &&
		!strings.HasPrefix(t, "定时巡检:") &&
		!strings.HasPrefix(t, "智能巡检解读：")
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// isTrivialGreeting 判断是否为无需调用大模型总结的极短寒暄/探活词
func isTrivialGreeting(s string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsPunct(r) || unicode.IsSpace(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	core := b.String()
	if core == "" {
		return true
	}
	switch core {
	case "你好", "您好", "嗨", "哈喽", "早上好", "下午好", "晚上好",
		"hi", "hello", "hey", "ping", "test", "测试", "在吗", "在不在",
		"你是谁", "你叫什么", "介绍一下自己", "你能做什么":
		return true
	}
	return len([]rune(core)) <= 2 && !strings.ContainsAny(core, "0123456789")
}

// compactHumanPromptTitle 对人工提问做确定性零延迟提炼（离线/代理不可达时仍能给出紧凑标题）
func compactHumanPromptTitle(trimmed string) string {
	if strings.Contains(trimmed, "OOM自动Dump完成") {
		for _, line := range strings.Split(trimmed, "\n") {
			line = strings.TrimSpace(line)
			for _, p := range []string{"服务:", "服务："} {
				if strings.HasPrefix(line, p) {
					if svc := strings.TrimSpace(strings.TrimPrefix(line, p)); svc != "" {
						return truncateRunes("OOM Dump · "+svc, 30)
					}
				}
			}
		}
		return "OOM 自动 Dump 分析"
	}

	collapsed := collapseWhitespace(trimmed)
	switch strings.TrimRight(collapsed, "？?。！! ") {
	case "当前命名空间下哪些 Pod 在异常重启":
		return "异常重启 Pod 排查"
	case "最近 1 小时有哪些 Warning 级别的 K8s 事件":
		return "近 1 小时 Warning 事件排查"
	case "帮我排查接口延迟突然升高的问题":
		return "接口延迟升高排查"
	case "有没有容器发生过 OOM？帮我分析原因":
		return "容器 OOM 原因分析"
	case "有告警，你看下", "你去看下我当前的告警", "看下现在有哪些告警", "看下当前有哪些告警", "现在有哪些告警", "当前有哪些告警":
		return "当前活跃告警排查"
	}

	if strings.HasPrefix(collapsed, "http://") || strings.HasPrefix(collapsed, "https://") {
		noQuery := strings.SplitN(collapsed, "?", 2)[0]
		parts := strings.Split(strings.TrimRight(noQuery, "/"), "/")
		seg := parts[len(parts)-1]
		lower := strings.ToLower(noQuery)
		if strings.Contains(lower, "dump") || strings.Contains(lower, "hprof") {
			return truncateRunes("Heap Dump · "+seg, 28)
		}
		return truncateRunes("链接分析 · "+seg, 28)
	}

	if m := agentAlertBracketPattern.FindStringSubmatch(collapsed); len(m) == 3 {
		return truncateRunes(m[1]+" · "+strings.TrimSpace(m[2]), 30)
	}
	if m := agentAlertPrefixPattern.FindStringSubmatch(collapsed); len(m) == 2 {
		return truncateRunes(m[1]+" 告警分析", 30)
	}
	if m := agentAlertSuffixPattern.FindStringSubmatch(collapsed); len(m) == 2 {
		return truncateRunes(m[1]+" 告警分析", 30)
	}

	t := collapsed
	for pass := 0; pass < 2; pass++ {
		changed := false
		for _, p := range agentColloquialPrefixes {
			if strings.HasPrefix(t, p) {
				rest := strings.TrimLeft(strings.TrimPrefix(t, p), " ，,：:、\t")
				if len([]rune(rest)) >= 3 {
					t = rest
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}

	for _, suf := range []string{"，分析下原因", ",分析下原因", "，帮我分析原因", "，分析原因"} {
		if strings.HasSuffix(t, suf) {
			stem := strings.TrimSuffix(strings.TrimSuffix(t, suf), "的")
			stem = strings.ReplaceAll(stem, "的告警", "告警")
			if len([]rune(stem)) >= 3 {
				t = stem + "原因分析"
			}
			break
		}
	}
	for _, suf := range []string{"？给我判断依据", "?给我判断依据", "，给我判断依据", "，感觉有问题", "，什么功能", "，什么原因"} {
		if strings.HasSuffix(t, suf) {
			stem := strings.TrimSpace(strings.TrimSuffix(t, suf))
			if len([]rune(stem)) >= 5 {
				t = stem
			}
			break
		}
	}
	for _, sep := range []string{"，关于", "，我之前"} {
		if idx := strings.Index(t, sep); idx > 0 {
			head := strings.TrimSpace(t[:idx])
			if len([]rune(head)) >= 6 {
				t = head
				break
			}
		}
	}
	if len([]rune(t)) > 6 {
		t = strings.TrimRight(t, "？?。！! ")
	}
	return truncateRunes(t, 28)
}

// CleanInitialTitle 在不阻塞首屏的前提下清洗原始输入作为初始会话标题：
//   - 剥离附件尾注与换行空白
//   - 告警分诊会话仅保留首行「告警分诊：xxx」并标记 rule
//   - ! 直通命令格式化为「终端：<cmd>」并标记 rule
//   - 极短寒暄原样收敛并标记 rule
//   - 其余真实问题剥离口语赘词提炼紧凑标题且 source 留空，网络可达时再由异步大模型总结升级为 ai
func CleanInitialTitle(rawMsg, kind string) (title string, source string) {
	if strings.TrimSpace(rawMsg) == "" {
		return "", ""
	}
	msg := rawMsg
	if idx := strings.Index(msg, "[已上传附件至工作区："); idx >= 0 {
		msg = msg[:idx]
	}
	trimmed := strings.TrimSpace(msg)
	if trimmed == "" {
		return "附件诊断分析", ""
	}

	if kind == AgentSessionKindInvestigate || kind == AgentSessionKindSchedule ||
		strings.HasPrefix(trimmed, "告警分诊：") || strings.HasPrefix(trimmed, "告警分诊:") ||
		strings.HasPrefix(trimmed, "定时巡检：") || strings.HasPrefix(trimmed, "定时巡检:") {
		firstLine := collapseWhitespace(strings.SplitN(trimmed, "\n", 2)[0])
		return truncateRunes(firstLine, 48), AgentTitleSourceRule
	}

	if strings.HasPrefix(trimmed, "!") {
		firstLine := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(trimmed, "!")), "\n", 2)[0]
		cmd := collapseWhitespace(firstLine)
		if cmd == "" {
			return "终端命令", AgentTitleSourceRule
		}
		return "终端：" + truncateRunes(cmd, 26), AgentTitleSourceRule
	}

	if m := agentAlertPromptPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		alertName := collapseWhitespace(m[1])
		if alertName != "" {
			return truncateRunes(alertName+" 告警诊断", 32), ""
		}
	}

	collapsed := collapseWhitespace(trimmed)
	if isTrivialGreeting(collapsed) {
		return truncateRunes(collapsed, 16), AgentTitleSourceRule
	}
	return compactHumanPromptTitle(trimmed), ""
}

// TouchAfterTurn 每轮结束后更新：SDK sessionId、本次模型选择、用量累加
func (s *AgentSessionStore) TouchAfterTurn(id, sdkSessionID, providerID, providerName, modelID, effort string, inputTokens, outputTokens int64, costUSD float64) error {
	return s.touchAfterTurn(id, sdkSessionID, providerID, providerName, modelID, effort, inputTokens, outputTokens, costUSD, nil)
}

func (s *AgentSessionStore) touchAfterTurn(id, sdkSessionID, providerID, providerName, modelID, effort string, inputTokens, outputTokens int64, costUSD float64, sub *store.AgentSessionSubagentBinding) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if sub != nil {
			committer, ok := rt.Agent.(store.AgentSessionBindingCommitter)
			if !ok {
				return fmt.Errorf("会话仓储不支持原子模型绑定")
			}
			return committer.CommitSessionBinding(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inputTokens, outputTokens, costUSD, sub)
		}
		return rt.Agent.TouchSessionAfterTurn(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inputTokens, outputTokens, costUSD)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return store.ErrNotFound
	}
	previous := *sess
	if sdkSessionID != "" {
		sess.SdkSessionID = sdkSessionID
	}
	if providerID != "" {
		sess.ProviderID = providerID
		sess.ProviderName = providerName
		sess.ModelID = modelID
		sess.Effort = effort
	}
	if sub != nil {
		sess.SubagentProviderID = sub.ProviderID
		sess.SubagentProviderName = sub.ProviderName
		sess.SubagentModelID = sub.ModelID
		sess.SubagentEffort = sub.Effort
		if sub.Enabled != nil {
			v := *sub.Enabled
			sess.SubagentEnabled = &v
		}
		if sub.ClearMainProviderOwner {
			sess.ProviderOwnerID = ""
		} else if sub.MainProviderOwnerID != "" {
			sess.ProviderOwnerID = sub.MainProviderOwnerID
		}
		if sub.MainModelLabel != "" {
			sess.ModelLabel = sub.MainModelLabel
		}
	}
	sess.TotalInputTokens += inputTokens
	sess.TotalOutputTokens += outputTokens
	sess.TotalCostUSD += costUSD
	nowT := time.Now().UTC()
	sess.UpdatedAt = nowT.Format(time.RFC3339)
	sess.UpdatedAtSortKey = formatSessionSortKey(nowT, "")
	sess.UpdatedAtTime = nowT
	if err := s.saveLocked(); err != nil {
		*sess = previous
		return err
	}
	return nil
}

// newWorkspaceID 生成 8 位小写十六进制工作目录 id（crypto/rand；与 sidecar 校验规则 ^[a-zA-Z0-9-]+$ 兼容）
func newWorkspaceID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uuid.NewString()[:8] // 兜底：crypto/rand 理论上不会失败
	}
	return hex.EncodeToString(b[:])
}

// Delete 删除会话（级联清理工作目录 <data>/workspaces/<workspace_id> 或远程 sidecar workspace）
func (s *AgentSessionStore) Delete(id string) {
	var sess *AgentSession
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		sess = s.Get(id)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := rt.Agent.DeleteSession(ctx, id); err != nil && err != store.ErrNotFound {
			logger.Error("删除 MySQL session 失败: " + err.Error())
		}
		cancel()
	} else {
		s.mu.Lock()
		sess = s.sessions[id]
		delete(s.sessions, id)
		if err := s.saveLocked(); err != nil {
			logger.Error("保存 sessions 失败: " + err.Error())
		}
		s.mu.Unlock()
	}
	s.mu.RLock()
	fsClient := s.sidecarFS
	onDelete := s.onDelete
	s.mu.RUnlock()
	if onDelete != nil {
		onDelete(id)
	}
	// 级联删除工作目录；校验 id 形态，防手工篡改触发误删
	if sess != nil && agentWorkspaceIDPattern.MatchString(sess.WorkspaceID) {
		if fsClient != nil {
			ctx, cancel := context.WithTimeout(withSidecarUserID(context.Background(), sess.OwnerUserID), 10*time.Second)
			if err := fsClient.DeleteWorkspace(ctx, sess.WorkspaceID); err != nil {
				logger.Error("远程清理会话工作目录失败: " + err.Error())
			}
			cancel()
			return
		}
		wsBase := agentWorkspaceRoot(s.filePath)
		if err := os.RemoveAll(filepath.Join(wsBase, sess.WorkspaceID)); err != nil {
			logger.Error("清理会话工作目录失败: " + err.Error())
		}
		if safeUID := sanitizeAgentUserID(sess.OwnerUserID); safeUID != "" {
			if err := os.RemoveAll(filepath.Join(wsBase, "users", safeUID, sess.WorkspaceID)); err != nil {
				logger.Error("清理用户隔离会话工作目录失败: " + err.Error())
			}
		}
	}
}
