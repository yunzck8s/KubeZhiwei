package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	// AgentPluginIDExpertRegistry 声明式只读专家注册与 DAG 编排插件 ID。
	AgentPluginIDExpertRegistry = "expert-registry"
	// AgentPluginIDEvidenceVerifier 证据核验评审与提交门禁插件 ID。
	AgentPluginIDEvidenceVerifier = "evidence-verifier"
	// AgentPluginIDGrayzoneClassifier 灰区命令安全分类器插件 ID。
	AgentPluginIDGrayzoneClassifier = "grayzone-classifier"

	// SubagentTaskIDHeader Sidecar 透传给 Go LLMRouter 的子代理任务 ID 请求头。
	SubagentTaskIDHeader = "X-Kubea-Subagent-Task-Id"
	// LLMFallbackHeader Go LLMRouter 跨协议子代理回退信号响应头。
	LLMFallbackHeader = "X-Kubea-Fallback"
	// ProtocolMismatchFallbackCode 跨协议子代理回退结构化错误码。
	ProtocolMismatchFallbackCode = "protocol_mismatch_fallback"
)

var (
	subagentTaskIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
	// ErrSubagentTaskValidation 表示子代理任务参数非法（HTTP 400）。
	ErrSubagentTaskValidation = errors.New("子代理任务参数无效")
	// ErrSubagentTaskConflict 表示子代理任务归属冲突或与活跃回合不匹配（HTTP 409）。
	ErrSubagentTaskConflict = errors.New("子代理任务归属冲突")
)

var validSubagentTaskStatuses = map[string]bool{
	"queued":    true,
	"running":   true,
	"verifying": true,
	"fallback":  true,
	"completed": true,
	"failed":    true,
	"cancelled": true,
}

type targetTaskIDCtxKey struct{}

// WithTargetTaskID 将可选的 target_task_id 写入请求上下文，供定向 steer 透传与中继。
func WithTargetTaskID(ctx context.Context, taskID string) context.Context {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return ctx
	}
	return context.WithValue(ctx, targetTaskIDCtxKey{}, tid)
}

// targetTaskIDFromContext 从上下文提取可选的 target_task_id。
func targetTaskIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(targetTaskIDCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// ValidateSubagentTaskID 校验子代理 task_id 格式（^[a-zA-Z0-9._:-]{1,128}$）。
func ValidateSubagentTaskID(raw string) (string, bool) {
	tid := strings.TrimSpace(raw)
	if !subagentTaskIDPattern.MatchString(tid) {
		return "", false
	}
	return tid, true
}

func p2BuiltinAgentPluginCatalog() []AgentPluginMeta {
	return []AgentPluginMeta{
		{
			PluginID:          AgentPluginIDExpertRegistry,
			DisplayName:       "专家注册与 DAG 编排",
			Description:       "启用声明式只读运维专家、DAG 依赖白板与跨协议子代理回退。",
			Category:          "experts",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{"/agents"},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"max_concurrent_experts", "default_timeout_ms"},
		},
		{
			PluginID:          AgentPluginIDEvidenceVerifier,
			DisplayName:       "证据核验与提交门禁",
			Description:       "在发送企微通知、报告或修复提案前执行只读证据核验；开启 mandatory 后未通过 fail-closed 拦截。",
			Category:          "verification",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{"/review"},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"mandatory", "require_refs"},
		},
		{
			PluginID:          AgentPluginIDGrayzoneClassifier,
			DisplayName:       "灰区命令安全分类器",
			Description:       "仅在交互 auto 模式下对 AST 灰区命令调用小模型二次判定，仅可维持 ask 或升级为 deny。",
			Category:          "verification",
			DefaultEnabled:    true,
			UserVisible:       true,
			SlashCommands:     []string{},
			SidecarMinVersion: AgentPluginSidecarMinVersion,
			AllowedConfigKeys: []string{"confidence_threshold"},
		},
	}
}

func p2SessionSlashCommands(enabledByID map[string]bool) []AgentSlashCommandInfo {
	commandsOn := enabledByID[AgentPluginIDCommands]
	return []AgentSlashCommandInfo{
		{Name: "/agents", Usage: "/agents", Description: "查看当前授权的只读运维专家与 DAG 状态", Available: commandsOn && enabledByID[AgentPluginIDExpertRegistry]},
		{Name: "/review", Usage: "/review", Description: "对当前结论触发只读证据核验评审", Available: commandsOn && enabledByID[AgentPluginIDEvidenceVerifier]},
		{Name: "/memory", Usage: "/memory", Description: "查看个人记忆摘要与待处理建议数量", Available: commandsOn},
	}
}

// SubagentTaskUpsertRequest 是 POST /api/agent/internal/subagent-tasks 的请求体。
type SubagentTaskUpsertRequest struct {
	TaskID       string          `json:"task_id"`
	SessionID    string          `json:"session_id"`
	TurnID       string          `json:"turn_id"`
	ParentTaskID string          `json:"parent_task_id,omitempty"`
	OwnerUserID  string          `json:"owner_user_id,omitempty"`
	SubagentType string          `json:"subagent_type"`
	DependsOn    []string        `json:"depends_on,omitempty"`
	Status       string          `json:"status"`
	EvidenceRefs []string        `json:"evidence_refs,omitempty"`
	Usage        json.RawMessage `json:"usage,omitempty"`
	ArtifactKey  string          `json:"artifact_key,omitempty"`
	ErrorMsg     string          `json:"error_msg,omitempty"`
}

// AgentSubagentTaskService 管理子代理 DAG 任务状态持久化（PG 主存储 + standalone JSON 回落）。
type AgentSubagentTaskService struct {
	repo     store.AgentSubagentTasksRepository
	sessions *AgentSessionStore
	filePath string
	nowFn    func() time.Time

	mu      sync.RWMutex
	tasks   map[string]store.AgentSubagentTaskRecord
	reviews []store.AgentEvidenceReviewRecord
}

// NewAgentSubagentTaskService 创建子代理任务服务实例。
func NewAgentSubagentTaskService(repo store.AgentSubagentTasksRepository, sessions *AgentSessionStore, standaloneFile string) *AgentSubagentTaskService {
	svc := &AgentSubagentTaskService{
		repo:     repo,
		sessions: sessions,
		filePath: strings.TrimSpace(standaloneFile),
		nowFn:    func() time.Time { return time.Now().UTC() },
		tasks:    make(map[string]store.AgentSubagentTaskRecord),
		reviews:  make([]store.AgentEvidenceReviewRecord, 0),
	}
	if svc.filePath != "" && svc.activeRepo() == nil {
		svc.loadStandaloneFile()
	}
	return svc
}

func (s *AgentSubagentTaskService) activeRepo() store.AgentSubagentTasksRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentSubagentTasksRepo(rt.Postgres)
	}
	return nil
}

type standaloneSubagentState struct {
	Tasks   map[string]store.AgentSubagentTaskRecord `json:"tasks"`
	Reviews []store.AgentEvidenceReviewRecord        `json:"reviews"`
}

func (s *AgentSubagentTaskService) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var st standaloneSubagentState
	if err := json.Unmarshal(raw, &st); err != nil {
		logger.Warn("读取 standalone agent_subagent_tasks 文件失败，已忽略: " + err.Error())
		return
	}
	if st.Tasks != nil {
		s.tasks = st.Tasks
	}
	if st.Reviews != nil {
		s.reviews = st.Reviews
	}
}

func (s *AgentSubagentTaskService) saveStandaloneLocked() error {
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(standaloneSubagentState{Tasks: s.tasks, Reviews: s.reviews}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func sanitizeStringList(in []string, maxItems, maxItemLen int) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if len(item) > maxItemLen {
			item = item[:maxItemLen]
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
		if len(out) >= maxItems {
			break
		}
	}
	return out
}

// UpsertTask 校验并幂等写入子代理任务状态（校验回合归属并拒绝跨 session/turn/owner 覆盖）。
func (s *AgentSubagentTaskService) UpsertTask(ctx context.Context, req SubagentTaskUpsertRequest) (*store.AgentSubagentTaskRecord, error) {
	if s == nil {
		return nil, errors.New("子代理任务服务未初始化")
	}
	taskID, ok := ValidateSubagentTaskID(req.TaskID)
	if !ok {
		return nil, fmt.Errorf("%w: 非法 task_id", ErrSubagentTaskValidation)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	turnID := strings.TrimSpace(req.TurnID)
	subType := strings.TrimSpace(req.SubagentType)
	if sessionID == "" || turnID == "" || subType == "" {
		return nil, fmt.Errorf("%w: session_id、turn_id 与 subagent_type 不能为空", ErrSubagentTaskValidation)
	}
	if len(sessionID) > 128 || len(turnID) > 128 || len(subType) > 64 {
		return nil, fmt.Errorf("%w: 字段长度超出限制", ErrSubagentTaskValidation)
	}
	parentID := strings.TrimSpace(req.ParentTaskID)
	if parentID != "" {
		if _, vok := ValidateSubagentTaskID(parentID); !vok || parentID == taskID {
			return nil, fmt.Errorf("%w: 非法 parent_task_id", ErrSubagentTaskValidation)
		}
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status == "" {
		status = "queued"
	}
	if !validSubagentTaskStatuses[status] {
		return nil, fmt.Errorf("%w: 不支持的任务状态 %q", ErrSubagentTaskValidation, req.Status)
	}
	if len(req.DependsOn) > 16 {
		return nil, fmt.Errorf("%w: depends_on 最多允许 16 项", ErrSubagentTaskValidation)
	}
	deps := sanitizeStringList(req.DependsOn, 16, 128)
	for _, dep := range deps {
		if dep == taskID {
			return nil, fmt.Errorf("%w: depends_on 不能引用自身", ErrSubagentTaskValidation)
		}
	}
	refs := sanitizeStringList(req.EvidenceRefs, 64, 128)
	artifactKey := strings.TrimSpace(req.ArtifactKey)
	if len(artifactKey) > 128 {
		return nil, fmt.Errorf("%w: artifact_key 超过 128 字符", ErrSubagentTaskValidation)
	}
	usageRaw := req.Usage
	if len(strings.TrimSpace(string(usageRaw))) == 0 || string(usageRaw) == "null" {
		usageRaw = json.RawMessage("{}")
	} else if !json.Valid(usageRaw) || strings.TrimSpace(string(usageRaw))[0] != '{' {
		return nil, fmt.Errorf("%w: usage 必须是 JSON 对象", ErrSubagentTaskValidation)
	}
	ownerUserID := strings.TrimSpace(req.OwnerUserID)
	if s.sessions != nil {
		if sess := s.sessions.Get(sessionID); sess != nil {
			if sessOwner := strings.TrimSpace(sess.OwnerUserID); sessOwner != "" {
				if ownerUserID != "" && ownerUserID != sessOwner {
					return nil, fmt.Errorf("%w: owner_user_id 与会话归属不一致", ErrSubagentTaskConflict)
				}
				ownerUserID = sessOwner
			}
		}
	}
	// 若当前会话存在活跃回合，拒绝伪造其他 turn_id 写入（允许已结束回合的异步终态补报）。
	if Turns != nil {
		if live := Turns.Get(sessionID); live != nil && !live.Done() {
			if liveTID := strings.TrimSpace(live.TurnID()); liveTID != "" && liveTID != turnID {
				return nil, fmt.Errorf("%w: turn_id 与当前活跃回合不匹配", ErrSubagentTaskConflict)
			}
		}
	}

	depsJSON, _ := json.Marshal(deps)
	refsJSON, _ := json.Marshal(refs)
	now := s.nowFn()
	rec := store.AgentSubagentTaskRecord{
		TaskID:           taskID,
		SessionID:        sessionID,
		TurnID:           turnID,
		ParentTaskID:     parentID,
		OwnerUserID:      ownerUserID,
		SubagentType:     subType,
		DependsOnJSON:    depsJSON,
		Status:           status,
		EvidenceRefsJSON: refsJSON,
		UsageJSON:        usageRaw,
		ArtifactKey:      artifactKey,
		ErrorMsg:         SanitizeAuditText(req.ErrorMsg),
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	if repo := s.activeRepo(); repo != nil {
		saved, err := repo.UpsertSubagentTask(ctx, &rec)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return nil, ErrSubagentTaskConflict
			}
			return nil, err
		}
		return saved, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, exists := s.tasks[taskID]; exists {
		// Match the PG conflict guard. A late progress report cannot reopen a terminal task.
		switch cur.Status {
		case "completed", "failed", "cancelled":
			return nil, ErrSubagentTaskConflict
		}
		if cur.SessionID != rec.SessionID || cur.TurnID != rec.TurnID || cur.OwnerUserID != rec.OwnerUserID {
			return nil, ErrSubagentTaskConflict
		}
		rec.CreatedAt = cur.CreatedAt
		if rec.ParentTaskID == "" {
			rec.ParentTaskID = cur.ParentTaskID
		}
		if rec.ArtifactKey == "" {
			rec.ArtifactKey = cur.ArtifactKey
		}
	}
	prev, hadPrev := s.tasks[taskID]
	s.tasks[taskID] = rec
	if err := s.saveStandaloneLocked(); err != nil {
		if hadPrev {
			s.tasks[taskID] = prev
		} else {
			delete(s.tasks, taskID)
		}
		return nil, err
	}
	cp := rec
	return &cp, nil
}

// GetTask 查询单个子代理任务记录。
func (s *AgentSubagentTaskService) GetTask(ctx context.Context, taskID string) (*store.AgentSubagentTaskRecord, error) {
	if s == nil {
		return nil, store.ErrNotFound
	}
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return nil, store.ErrNotFound
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.GetSubagentTask(ctx, tid)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.tasks[tid]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	return &cp, nil
}

// ValidateTaskBoundToTurn 若 task_id 已登记则强制校验其归属当前 session_id 与 turn_id；尚未落库时放行合法格式 task_id。
func (s *AgentSubagentTaskService) ValidateTaskBoundToTurn(ctx context.Context, taskID, sessionID, turnID string) error {
	if s == nil {
		return nil
	}
	rec, err := s.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if rec.SessionID != strings.TrimSpace(sessionID) || rec.TurnID != strings.TrimSpace(turnID) {
		return fmt.Errorf("%w: task_id %s 不属于当前回合", ErrSubagentTaskConflict, taskID)
	}
	return nil
}

// ListTasksForSession 按会话（及可选 turn_id）列出子代理任务。
func (s *AgentSubagentTaskService) ListTasksForSession(ctx context.Context, sessionID, turnID string, limit int) ([]store.AgentSubagentTaskRecord, error) {
	if s == nil {
		return []store.AgentSubagentTaskRecord{}, nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []store.AgentSubagentTaskRecord{}, fmt.Errorf("%w: session_id 不能为空", ErrSubagentTaskValidation)
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.ListSubagentTasksBySession(ctx, sid, turnID, limit)
	}
	tid := strings.TrimSpace(turnID)
	s.mu.RLock()
	out := make([]store.AgentSubagentTaskRecord, 0)
	for _, rec := range s.tasks {
		if rec.SessionID != sid {
			continue
		}
		if tid != "" && rec.TurnID != tid {
			continue
		}
		out = append(out, rec)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].TaskID < out[j].TaskID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
