package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== BFF 编排：对话请求 → 路由解析凭据 → sidecar → SSE 事件代理 =====

// AgentChatContext 对话上下文（前端当前选中的集群/命名空间/告警）
type AgentChatContext struct {
	Cluster   string `json:"cluster,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Alert     any    `json:"alert,omitempty"`
}

// AgentChatRequest 对话请求（前端 → Go BFF）
type AgentChatRequest struct {
	memory                *turnMemoryPolicy
	SessionID             string            `json:"session_id,omitempty"` // 空 = 新会话
	Message               string            `json:"message"`
	ProviderID            string            `json:"provider_id,omitempty"` // 空 = 用户偏好默认
	ModelID               string            `json:"model_id,omitempty"`
	Effort                string            `json:"effort,omitempty"`
	SubagentProviderID    string            `json:"subagent_provider_id,omitempty"`
	SubagentModelID       string            `json:"subagent_model_id,omitempty"`
	SubagentEffort        string            `json:"subagent_effort,omitempty"`
	SubagentEnabled       *bool             `json:"subagent_enabled,omitempty"`
	SubagentFollowMain    bool              `json:"subagent_follow_main,omitempty"`
	ContinueTurns         bool              `json:"continue_turns,omitempty"`
	ContinueFromMaxTurns  bool              `json:"continue_from_max_turns,omitempty"`
	AllowModelSwitch      bool              `json:"allow_model_switch,omitempty"`
	MemoryDisabled        bool              `json:"memory_disabled,omitempty"`
	SkipForkParentContext bool              `json:"-"`
	PermissionMode        string            `json:"permission_mode,omitempty"` // SDK 原生 permissionMode，直传 sidecar 不做校验；缺省 auto
	Kind                  string            `json:"kind,omitempty"`            // 空=人工对话；investigate=告警分诊（AI 助手列表过滤用）
	Context               *AgentChatContext `json:"context,omitempty"`
	// Attachments 本轮随消息上传到会话工作目录的文件（前端已先调 /api/agent/files/upload 落盘，
	// 这里只带清单）。sidecar 把它拼成 prompt 末尾的一段说明，模型按需用 Read 自取
	Attachments []AgentAttachment `json:"attachments,omitempty"`
	// RemediationRunToken 仅 Go 后台告警分诊签发的一次性自愈令牌（禁止外部 JSON 反序列化注入）
	RemediationRunToken string `json:"-"`
	// MaxTurns / SystemPromptExtra / ScheduleNotifyToken / OwnerUserID 仅由 Go 内部编排或认证上下文注入（禁止外部 JSON 传入）
	MaxTurns            int                                      `json:"-"`
	SystemPromptExtra   string                                   `json:"-"`
	ScheduleNotifyToken string                                   `json:"-"`
	OwnerUserID         string                                   `json:"-"`
	TurnID              string                                   `json:"-"`
	EmitLive            func(event string, data json.RawMessage) `json:"-"`
	ExecutionScope      *AgentExecutionScope                     `json:"-"`
	SourceCluster       string                                   `json:"-"`
	SourceNamespace     string                                   `json:"-"`
	SourceRef           string                                   `json:"-"`
}

// SidecarSubagentConfig 下发给 sidecar 的子代理模型配置（对齐 agent-sidecar/src/subagents.ts）。
type SidecarSubagentConfig struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	APIProtocol       string `json:"api_protocol,omitempty"`
	ContextWindow     int    `json:"context_window,omitempty"`
	ModelLabel        string `json:"model_label,omitempty"`
	Effort            string `json:"effort,omitempty"`
	FallbackReason    string `json:"fallback_reason,omitempty"`
	IsNativeAnthropic *bool  `json:"is_native_anthropic,omitempty"`
}

// AgentAttachment 工作目录内的附件描述（路径相对会话工作区根）
type AgentAttachment struct {
	Path string `json:"path"`
	Size int64  `json:"size,omitempty"`
	Mime string `json:"mime,omitempty"`
}

// sidecarChatPayload 发往 sidecar 的请求体（对应 agent-sidecar/src/harness/types.ts 的 ChatRequest）
type sidecarChatPayload struct {
	Traceparent       string                 `json:"traceparent,omitempty"`
	LeaseGeneration   int64                  `json:"lease_generation,omitempty"`
	ActiveLeafEntryID string                 `json:"active_leaf_entry_id,omitempty"`
	Branched          bool                   `json:"branched,omitempty"`
	SessionID         string                 `json:"session_id"`
	TurnID            string                 `json:"turn_id,omitempty"`
	SdkSessionID      string                 `json:"sdk_session_id,omitempty"`
	WorkspaceID       string                 `json:"workspace_id,omitempty"` // 会话工作目录 id（sidecar 以其为 cwd）；旧会话为空则省略
	UserID            string                 `json:"user_id,omitempty"`
	Message           string                 `json:"message"`
	Credentials       sidecarCredential      `json:"credentials"`
	LLMRouterURL      string                 `json:"llm_router_url,omitempty"`
	LLMRouterToken    string                 `json:"llm_router_token,omitempty"`
	SubagentConfig    *SidecarSubagentConfig `json:"subagent_config,omitempty"`
	Effort            string                 `json:"effort,omitempty"`
	PermissionMode    string                 `json:"permission_mode,omitempty"`
	Context           *AgentChatContext      `json:"context,omitempty"`
	Attachments       []AgentAttachment      `json:"attachments,omitempty"`
	SystemPromptExtra string                 `json:"system_prompt_extra,omitempty"`
	// Skills 启用中的 skill 名单 → sidecar 的 options.skills（SDK 原生 skill 机制）。
	// nil 代表无治理配置，空数组代表禁用全部技能。
	Skills []string `json:"skills"`
	// Settings sidecar 运行时参数（全量 15 键，未设置为 null；sidecar 收到 null 清除覆盖回落 env/默认）
	Settings map[string]any `json:"settings,omitempty"`
	// RemediationRunToken 后台告警分诊签发的一次性受控自愈令牌（sidecar 据此透传至 MCP 请求头并开放 4 个自愈工具）
	RemediationRunToken string `json:"remediation_run_token,omitempty"`
	// MaxTurns / ScheduleNotifyToken / ExecutionScope / MCPScopeToken 定时巡检轮次上限、企微推送令牌与签名执行作用域
	MaxTurns            int                                 `json:"max_turns,omitempty"`
	ScheduleNotifyToken string                              `json:"schedule_notify_token,omitempty"`
	ExecutionScope      *AgentExecutionScope                `json:"execution_scope,omitempty"`
	MCPScopeToken       string                              `json:"mcp_scope_token,omitempty"`
	PluginSnapshot      map[string]AgentPluginSnapshotEntry `json:"plugin_snapshot,omitempty"`
}

type sidecarCredential struct {
	BaseURL           string `json:"base_url"`
	APIProtocol       string `json:"api_protocol"`
	AuthStyle         string `json:"auth_style"`
	APIKey            string `json:"api_key"`
	Model             string `json:"model"`
	ContextWindow     int    `json:"context_window,omitempty"`
	IsNativeAnthropic *bool  `json:"is_native_anthropic,omitempty"`
}

// Chat 执行一轮对话：解析凭据 → 建/取会话 → 调 sidecar → 逐事件回调。
// emit 收到的是与 sidecar 相同的 SSE 事件（init/message_delta/thinking_delta/tool_call_*/done/error/resolved）。
// 本函数只嗅探 init/message_delta/done 做记账，其余原样透传；thinking_delta 不计入 roundText——
// 思考不是回答，不能进会话标题与无人值守报告正文。
func (s *AgentService) Chat(ctx context.Context, req *AgentChatRequest, emit func(event string, data json.RawMessage)) error {
	if s.Providers == nil {
		return fmt.Errorf("供应商存储未初始化")
	}
	if s.Sessions == nil {
		return fmt.Errorf("session store 未初始化")
	}
	if strings.TrimSpace(s.cfg.SidecarURL) == "" {
		return fmt.Errorf("未配置 agent.sidecar_url（Node sidecar 地址）")
	}
	isContinue := req.ContinueTurns || req.ContinueFromMaxTurns
	if isContinue && strings.TrimSpace(req.Message) == "" {
		req.Message = "请继续排查，完成剩余分析并输出最终结论。"
	}
	if strings.TrimSpace(req.Message) == "" {
		return fmt.Errorf("message 不能为空")
	}

	isShellMode := strings.HasPrefix(strings.TrimSpace(req.Message), "!")
	userID := strings.TrimSpace(req.OwnerUserID)
	if userID == "" && req.ExecutionScope != nil {
		userID = strings.TrimSpace(req.ExecutionScope.UserID)
	}

	// 1. 若命中已有会话，先校验会话绑定（拒绝存量只读 UUID / 非法绑定）并锁定主/子模型
	var existingSess *AgentSession
	if req.SessionID != "" {
		existingSess = s.Sessions.Get(req.SessionID)
		if existingSess == nil {
			return fmt.Errorf("会话不存在: %s", req.SessionID)
		}
		if aerr := ValidateSessionSendAllowed(existingSess); aerr != nil {
			return aerr
		}
	}

	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		turnID = uuid.NewString()
	}

	// 包装 emit 以串行化主事件流与异步 title_updated / step_usage / quota_exhausted 推送，并在 Chat 返回前封口防止向已关闭回调写入
	var emitMu sync.Mutex
	turnActive := true
	safeEmit := func(event string, data json.RawMessage) {
		emitMu.Lock()
		defer emitMu.Unlock()
		if !turnActive {
			return
		}
		if emit != nil {
			emit(event, data)
		} else if req.EmitLive != nil {
			req.EmitLive(event, data)
		}
	}
	defer func() {
		emitMu.Lock()
		turnActive = false
		emitMu.Unlock()
	}()

	var userPrefs *store.UserAIPreferencesRecord
	if !isShellMode && s.Prefs != nil && userID != "" {
		if prefs, perr := s.Prefs.Get(ctx, userID); perr == nil && prefs != nil {
			userPrefs = prefs
		}
	}

	effectiveSubagentEnabled := true
	if userPrefs != nil {
		effectiveSubagentEnabled = userPrefs.SubagentEnabled
	}
	if existingSess != nil && existingSess.SubagentEnabled != nil {
		effectiveSubagentEnabled = *existingSess.SubagentEnabled
	}
	if req.SubagentEnabled != nil {
		effectiveSubagentEnabled = *req.SubagentEnabled
	}

	mainRef := AgentModelRef{ProviderID: req.ProviderID, ModelID: req.ModelID, Effort: req.Effort}
	subRef := AgentModelRef{ProviderID: req.SubagentProviderID, ModelID: req.SubagentModelID, Effort: req.SubagentEffort}
	if !isShellMode && existingSess != nil && existingSess.ProviderID != "" && existingSess.ProviderID != "shell" && existingSess.ModelID != "" {
		if req.AllowModelSwitch {
			if mainRef.ProviderID == "" && mainRef.ModelID == "" {
				mainRef.ProviderID = existingSess.ProviderID
				mainRef.ModelID = existingSess.ModelID
			} else if mainRef.ProviderID == "" && mainRef.ModelID != "" {
				mainRef.ProviderID = existingSess.ProviderID
			}
			if mainRef.Effort == "" {
				mainRef.Effort = existingSess.Effort
			}
			if !req.SubagentFollowMain && existingSess.SubagentProviderID != "" && existingSess.SubagentModelID != "" && subRef.ProviderID == "" && subRef.ModelID == "" {
				subRef.ProviderID = existingSess.SubagentProviderID
				subRef.ModelID = existingSess.SubagentModelID
				if subRef.Effort == "" {
					subRef.Effort = existingSess.SubagentEffort
				}
			}
		} else {
			if (mainRef.ProviderID != "" && mainRef.ProviderID != existingSess.ProviderID) ||
				(mainRef.ModelID != "" && mainRef.ModelID != existingSess.ModelID) {
				return fmt.Errorf("当前会话已绑定模型 %s / %s，请先在模型选择器中解锁切换", existingSess.ProviderID, existingSess.ModelID)
			}
			mainRef.ProviderID = existingSess.ProviderID
			mainRef.ModelID = existingSess.ModelID
			if mainRef.Effort == "" {
				mainRef.Effort = existingSess.Effort
			}
			if existingSess.SubagentProviderID != "" && existingSess.SubagentModelID != "" {
				if req.SubagentFollowMain ||
					(subRef.ProviderID != "" && subRef.ProviderID != existingSess.SubagentProviderID) ||
					(subRef.ModelID != "" && subRef.ModelID != existingSess.SubagentModelID) {
					return fmt.Errorf("当前会话已绑定子模型 %s / %s，请先解锁切换", existingSess.SubagentProviderID, existingSess.SubagentModelID)
				}
				subRef.ProviderID = existingSess.SubagentProviderID
				subRef.ModelID = existingSess.SubagentModelID
				if subRef.Effort == "" {
					subRef.Effort = existingSess.SubagentEffort
				}
			}
		}
	}

	if !isShellMode && userPrefs != nil {
		if mainRef.ProviderID == "" && mainRef.ModelID == "" && userPrefs.LastProviderID != "" && userPrefs.LastModelID != "" {
			mainRef.ProviderID = userPrefs.LastProviderID
			mainRef.ModelID = userPrefs.LastModelID
			if mainRef.Effort == "" {
				mainRef.Effort = userPrefs.LastEffort
			}
		}
		if !req.SubagentFollowMain && (existingSess == nil || existingSess.SubagentProviderID == "") &&
			subRef.ProviderID == "" && subRef.ModelID == "" &&
			userPrefs.SubagentProviderID != "" && userPrefs.SubagentModelID != "" {
			subRef.ProviderID = userPrefs.SubagentProviderID
			subRef.ModelID = userPrefs.SubagentModelID
			if subRef.Effort == "" {
				subRef.Effort = userPrefs.SubagentEffort
			}
		}
	}

	if !effectiveSubagentEnabled {
		subRef = AgentModelRef{}
	}
	explicitSubRequested := effectiveSubagentEnabled && strings.TrimSpace(subRef.ProviderID) != "" && strings.TrimSpace(subRef.ModelID) != ""
	if explicitSubRequested && strings.TrimSpace(subRef.Effort) == "" {
		subRef.Effort = AgentEffortLow
	}

	sessionKind := strings.TrimSpace(req.Kind)
	if sessionKind == "" && existingSess != nil {
		sessionKind = existingSess.Kind
	}
	isSystemActor := strings.HasPrefix(userID, "system:") || (userID == "" && IsSystemSessionKind(sessionKind))

	var creds, subCreds *AgentCredentials
	var subFallbackReason string
	var subTransientFallback bool
	var err error
	if isShellMode {
		// 直通命令不解析供应商，避免把真实凭据送进无需模型的回合。
		creds = &AgentCredentials{ProviderID: "shell", ProviderName: "Shell", Model: "bash"}
	} else if userID != "" && !isSystemActor {
		creds, subCreds, subFallbackReason, err = s.Providers.ResolveChatForUser(userID, mainRef, subRef)
		if subFallbackReason != "" {
			subTransientFallback = true
		}
	} else {
		creds, err = s.Providers.ResolveChat(mainRef)
		if err == nil && explicitSubRequested {
			var subErr error
			subCreds, subErr = s.Providers.ResolveChat(subRef)
			if subErr != nil {
				subCreds = creds
				subTransientFallback = true
				subFallbackReason = "子模型凭据解析失败，已回退主模型: " + subErr.Error()
			}
		}
	}
	if err != nil {
		if errors.Is(err, ErrQuotaExceeded) && s.Quota != nil && userID != "" {
			st, _ := s.Quota.GetUserQuotaStatus(ctx, mainRef.ProviderID, userID)
			sessHint := ""
			if existingSess != nil {
				sessHint = existingSess.ID
			}
			emitPreTurnQuotaExhausted(sessHint, turnID, mainRef.ProviderID, "", "", st, safeEmit)
		}
		return err
	}

	// 1.5 并发准入与配额预占（按交互池 / 后台自动化池隔离）
	if s.Concurrency != nil {
		pool := AgentConcurrencyPoolInteractive
		if isSystemActor {
			pool = AgentConcurrencyPoolBackground
		}
		lease, cerr := s.Concurrency.Acquire(ctx, ConcurrencyAcquireRequest{
			Pool:   pool,
			UserID: userID,
			TurnID: turnID,
		})
		if cerr != nil {
			return cerr
		}
		defer lease.Release()
	}

	if s.Quota != nil && !isShellMode && userID != "" && creds.ProviderID != "" && creds.ProviderID != "shell" {
		if qRes, qerr := s.Quota.PreCheckAndReserve(ctx, ReserveQuotaRequest{
			ProviderID: creds.ProviderID,
			UserID:     userID,
			TurnID:     turnID,
		}); qerr != nil {
			if errors.Is(qerr, ErrQuotaExceeded) {
				sessHint := ""
				if existingSess != nil {
					sessHint = existingSess.ID
				}
				var st *UserQuotaStatus
				reason := ""
				if qRes != nil {
					st = qRes.UserStatus
					reason = qRes.Reason
				}
				emitPreTurnQuotaExhausted(sessHint, turnID, creds.ProviderID, creds.ProviderName, reason, st, safeEmit)
			}
			return qerr
		}
		defer func() {
			_ = s.Quota.ReleaseReservation(context.Background(), creds.ProviderID, userID, turnID)
		}()
		if effectiveSubagentEnabled && subCreds != nil && subCreds.ProviderID != "" && subCreds.ProviderID != creds.ProviderID {
			subTurnID := quotaReservationID(turnID, creds.ProviderID, subCreds.ProviderID)
			if _, sqErr := s.Quota.PreCheckAndReserve(ctx, ReserveQuotaRequest{
				ProviderID: subCreds.ProviderID,
				UserID:     userID,
				TurnID:     subTurnID,
			}); sqErr != nil {
				subCreds = creds
				subTransientFallback = true
				subFallbackReason = "子模型供应商配额不足，已自动回退主模型"
			} else {
				subReservedProviderID := subCreds.ProviderID
				defer func() {
					_ = s.Quota.ReleaseReservation(context.Background(), subReservedProviderID, userID, subTurnID)
				}()
			}
		}
	}

	// 2. 会话：新建或复用（新建时先不锁定模型，待首轮成功后提交绑定）
	wasUnbound := existingSess == nil || existingSess.ProviderID == "" || existingSess.ProviderID == "shell" || existingSess.ModelID == ""
	sess := existingSess
	if sess == nil {
		sess = s.Sessions.CreateWithMeta(req.OwnerUserID, req.Message, req.Kind, req.SourceCluster, req.SourceNamespace, req.SourceRef, "", "", "", "")
	} else {
		// 预建会话（CreateSession，为附件上传先拿 workspace）标题为空，由首轮消息补写
		if strings.TrimSpace(sess.Title) == "" {
			s.Sessions.SetTitle(sess.ID, req.Message)
			if updated := s.Sessions.Get(sess.ID); updated != nil {
				sess = updated
			}
		}
	}
	switchBinding := req.AllowModelSwitch && existingSess != nil && !isShellMode

	req.memory = s.resolveTurnMemory(ctx, req, sess, userID)
	req.MemoryDisabled = req.memory.session.Disabled
	execScope, scopeTok, scopeErr := s.prepareTurnExecutionScope(ctx, req, sess, turnID)
	if req.memory.endEvidence != nil {
		defer req.memory.endEvidence()
	}
	if scopeErr != nil {
		return scopeErr
	}
	defaultCluster := resolveChatDefaultCluster(req, sess, execScope)
	if Turns != nil && defaultCluster != "" {
		Turns.SetTurnDefaultCluster(sess.ID, turnID, defaultCluster)
	}
	turnStartedAt := time.Now().UTC()
	if err := markSessionActiveTurn(ctx, sess.ID, turnID, turnStartedAt); err != nil {
		logger.Error("标记会话活跃回合失败 session=" + sess.ID + " turn=" + turnID + ": " + err.Error())
		errData, _ := json.Marshal(map[string]string{"code": "turn_fence_error", "message": "无法登记当前会话回合，请稍后重试"})
		safeEmit("error", errData)
		return fmt.Errorf("无法登记当前会话回合，请稍后重试")
	}
	s.ClearPromptSuggestion(ctx, sess.ID, userID)

	var memPrompt string
	var recallFrame json.RawMessage
	if s.MemoryV2 != nil && !isShellMode {
		memPrompt = s.turnMemoryPrompt(ctx, req.memory, execScope, defaultCluster, req.Message, func(_ string, raw json.RawMessage) { recallFrame = raw })
	}

	// 告知前端实际生效的 provider/模型/档位（降级说明一并透出）
	resolved, _ := json.Marshal(map[string]any{
		"turn_id": turnID, "memory_disabled": req.MemoryDisabled, "policy_revision": req.memory.session.Revision, "memory_warning": req.memory.warning,
		"session_id":    sess.ID,
		"provider_id":   creds.ProviderID,
		"provider_name": creds.ProviderName,
		"model":         creds.Model,
		"effort":        creds.Effort,
		"effort_note":   creds.EffortNote,
	})
	safeEmit("resolved", resolved)
	if len(recallFrame) > 0 {
		safeEmit("memory_recalled", recallFrame)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if Turns != nil && defaultCluster != "" {
		Turns.SetTurnDefaultCluster(sess.ID, turnID, defaultCluster)
	}

	// 异步触发大模型标题总结（仅针对人工对话且尚未定稿为 ai/manual 的会话；排除 ! 命令与极短寒暄）
	cleanUserPrompt := collapseWhitespace(stripAttachmentNote(req.Message))
	needSmartTitle := !isShellMode &&
		isHumanSummarizableSession(sess) &&
		sess.TitleSource != AgentTitleSourceManual &&
		sess.TitleSource != AgentTitleSourceAI &&
		!isTrivialGreeting(cleanUserPrompt)
	immediateSummaryFired := false
	if needSmartTitle && s.titleSummarizer != nil && len([]rune(cleanUserPrompt)) >= 6 {
		immediateSummaryFired = true
		go s.summarizeSessionAsync(sess.ID, creds, req.Message, "", safeEmit)
	}

	// 3. 组装 sidecar 请求（三层记忆注入 + 零翻译 LLM 路由 + 子代理配置 + 运行时参数）
	systemPromptExtra := req.SystemPromptExtra
	if memPrompt != "" {
		if strings.TrimSpace(systemPromptExtra) != "" {
			systemPromptExtra += "\n\n"
		}
		systemPromptExtra += memPrompt
	}
	if hostHint := buildHostInventoryRefreshHint(sess, execScope); hostHint != "" {
		if strings.TrimSpace(systemPromptExtra) != "" {
			systemPromptExtra = systemPromptExtra + "\n\n" + hostHint
		} else {
			systemPromptExtra = hostHint
		}
	}
	if !isShellMode && !req.MemoryDisabled && !req.SkipForkParentContext && existingSess != nil && existingSess.ForkedFromSessionID != "" && existingSess.SdkSessionID == "" {
		if forkSummary := s.buildForkedParentContextPrompt(ctx, existingSess.ForkedFromSessionID); forkSummary != "" {
			if strings.TrimSpace(systemPromptExtra) != "" {
				systemPromptExtra = systemPromptExtra + "\n\n" + forkSummary
			} else {
				systemPromptExtra = forkSummary
			}
		}
	}

	subagentCfg := buildSidecarSubagentConfig(isShellMode, effectiveSubagentEnabled, subCreds, subFallbackReason)
	sidecarSettings, serr := resolveChatSidecarSettings(ctx, s.SidecarSettings)
	if serr != nil {
		logger.Error("冷副本读取 sidecar 运行时配置失败 session=" + sess.ID + " turn=" + turnID + ": " + serr.Error())
		errData, _ := json.Marshal(map[string]string{"code": "settings_unavailable", "message": "无法读取运行时配置，请稍后重试"})
		safeEmit("error", errData)
		return fmt.Errorf("无法读取运行时配置，请稍后重试")
	}

	effectiveMaxTurns := req.MaxTurns
	if isContinue {
		baseTurns := effectiveMaxTurns
		if baseTurns <= 0 {
			if s.SidecarSettings != nil {
				baseTurns = sidecarSettings.EffectiveAgentMaxTurns(s.cfg)
			} else {
				baseTurns = config.AgentDefaultAgentMaxTurns
			}
		}
		effectiveMaxTurns = baseTurns + 50
	}

	isNativeAnthropic := isNativeAnthropicEndpoint(creds.BaseURL, creds.Template)
	var leaf string
	var branched bool
	if s.SessionTree != nil && sess.SdkSessionID != "" {
		var headErr error
		leaf, branched, headErr = s.SessionTree.BranchHead(ctx, sess.ID)
		if headErr != nil {
			return fmt.Errorf("无法读取当前会话分支: %w", headErr)
		}
	}
	payload := sidecarChatPayload{
		Traceparent:       newTurnTraceparent(ctx, turnID),
		LeaseGeneration:   getLocalTurnLeaseGen(sess.ID, turnID),
		ActiveLeafEntryID: leaf,
		Branched:          branched,
		SessionID:         sess.ID,
		TurnID:            turnID,
		SdkSessionID:      sess.SdkSessionID,
		WorkspaceID:       sess.WorkspaceID,
		UserID:            userID,
		Message:           req.Message,
		Credentials: sidecarCredential{
			APIProtocol:       NormalizeAgentAPIProtocol(creds.APIProtocol),
			BaseURL:           creds.BaseURL,
			AuthStyle:         creds.AuthStyle,
			APIKey:            creds.APIKey,
			Model:             creds.Model,
			ContextWindow:     creds.ContextWindow,
			IsNativeAnthropic: &isNativeAnthropic,
		},
		SubagentConfig: subagentCfg,
		Effort:         creds.Effort,
		PermissionMode: req.PermissionMode,
		Context:        req.Context,
		Attachments:    req.Attachments,
		// skill 改走 SDK 原生机制（文件已同步至 user 级目录）；无人值守链路同样经本函数获取启用名单
		Skills:              s.enabledSkills(),
		SystemPromptExtra:   systemPromptExtra,
		RemediationRunToken: req.RemediationRunToken,
		MaxTurns:            effectiveMaxTurns,
		ScheduleNotifyToken: req.ScheduleNotifyToken,
		ExecutionScope:      execScope,
		MCPScopeToken:       scopeTok,
	}
	usageAcc := NewTurnUsageAccumulator()
	usageAcc.onMissingCost = s.Quota.trackMissingCost(sess.ID, turnID)
	attachChatUsageReconcilers(usageAcc, ctx, s.Sessions, sess.ID, turnID)
	attachChatTurnCostReconciledPublisher(usageAcc, s.UserEvents, sess, turnID)
	usingLLMRouter := false
	if s.LLMRouter != nil && !isShellMode && creds.ProviderID != "shell" {
		roleKind := "main"
		if IsSystemSessionKind(sess.Kind) {
			roleKind = sess.Kind
		}
		turnToken, routerToken, rerr := s.LLMRouter.RegisterTurn(&LLMRouteEntry{
			SessionID:        sess.ID,
			TurnID:           turnID,
			UserID:           userID,
			RoleKind:         roleKind,
			MainCreds:        creds,
			SubCreds:         subCreds,
			Emit:             safeEmit,
			UsageAcc:         usageAcc,
			ReconcileTargets: UsageReconcileTargetsFromContext(ctx),
		})
		if rerr != nil {
			return fmt.Errorf("注册内部 LLM 路由失败: %w", rerr)
		}
		defer s.LLMRouter.unregisterOwnedTurn(turnToken, sess.ID, turnID, payload.LeaseGeneration)
		usingLLMRouter = true
		payload.LLMRouterURL = s.buildLLMRouterURL(turnToken)
		payload.LLMRouterToken = routerToken
		// 真实 API Key 与上游 BaseURL 绝不进入 sidecar 子进程
		payload.Credentials.APIKey = ""
		payload.Credentials.BaseURL = ""
	}
	// 注入 UI 配置的 sidecar 运行时参数（全量 15 键含 null，store 未初始化时才省略 settings 键）
	if s.SidecarSettings != nil {
		payload.Settings = sidecarSettings.Payload()
	}
	payload.PluginSnapshot = s.buildChatPluginSnapshot(ctx, sidecarSettings)

	// 4. 通过 AgentRunner 执行对话流，拦截 init/context_usage/done/max_turns_paused 维护会话与用户状态
	var sdkSessionID string
	var usage struct {
		InputTokens  int64
		OutputTokens int64
		CostUSD      float64
	}
	var latestContextUsage json.RawMessage
	var latestContextTokens int64
	var latestContextWindow int
	// roundText 累积本轮助手文本（investigate 会话用于回写报告跟进记录）
	var roundText strings.Builder
	var suggCollector promptSuggestionCollector
	var switchTerminal *AgentSSEEvent
	var turnFailed, initRejected, terminalSettled bool
	var turnDurationMs int64
	applyUsageDelta := func(delta TurnUsageDelta) {
		if delta.HasNewUsage {
			usage.InputTokens += delta.InputTokens
			usage.OutputTokens += delta.OutputTokens
			usage.CostUSD += delta.CostUSD
		}
	}
	runner := s.activeRunner()
	runCtx := s.observeSidecarURLContext(ctx, sess.ID, turnID)
	if !execScope.MemoryDisabled && execScope.MemoryPolicyRevision > 0 && !s.memoryPolicyCurrent(ctx, execScope) {
		return fmt.Errorf("记忆设置已变化，请重试本轮对话")
	}
	if err := runner.RunChatStream(runCtx, payload, func(ev AgentSSEEvent) error {
		evName := ev.Event
		data := ev.Data
		if usingLLMRouter && evName == "step_usage" {
			// 本轮走 Go LLMRouter 时，丢弃 Sidecar 发出的无费率 step_usage，仅保留 LLMRouter 实时推送的精确计费 step_usage
			return nil
		}
		suggCollector.ObserveSSE(evName, data)
		switch evName {
		case "init":
			id, valid, rejectReason := s.handleInitEventStrictForTurn(sess, turnID, data, &sdkSessionID, isShellMode)
			if !valid {
				turnFailed = true
				initRejected = true
				errData, _ := json.Marshal(map[string]string{
					"code":    rejectReason,
					"message": "拒绝非法的会话 init 绑定事件",
				})
				safeEmit("error", errData)
				_ = s.stopSidecarSessionTurn(sess.ID, turnID)
				return errInitBindingRejected
			}
			if id != "" {
				sdkSessionID = id
			}
		case "message_delta":
			if text, ok := ShouldAccumulateRoundText(data); ok {
				roundText.WriteString(text)
			}
		case "context_usage":
			if toks, win, raw := parseContextUsageSnapshot(data, creds.ContextWindow); toks > 0 {
				latestContextTokens, latestContextWindow, latestContextUsage = toks, win, raw
			} else if win > 0 && latestContextWindow <= 0 {
				latestContextWindow = win
			}
		case "max_turns_paused":
			if usingLLMRouter {
				delta := settleAndReconcileTerminalUsage(usageAcc, &ev, evName, usingLLMRouter)
				data = ev.Data
				applyUsageDelta(delta)
				terminalSettled = true
			}
			if s.UserEvents != nil {
				s.UserEvents.PublishRunEvent(ctx, "run_updated", AgentRunSummary{
					SessionID:   sess.ID,
					TurnID:      turnID,
					Title:       sess.Title,
					Status:      "paused",
					StartedAt:   turnStartedAt.Format(time.RFC3339),
					Kind:        sess.Kind,
					ProviderID:  creds.ProviderID,
					ModelID:     creds.Model,
					OwnerUserID: sess.OwnerUserID,
					Cluster:     sess.SourceCluster,
				})
			}
		case "done":
			delta := settleAndReconcileTerminalUsage(usageAcc, &ev, evName, usingLLMRouter)
			data = ev.Data
			terminalSettled = true
			if usingLLMRouter && delta.HasNewUsage {
				applyUsageDelta(delta)
			}
			var done struct {
				Usage struct {
					InputTokens              int64 `json:"input_tokens"`
					CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
					OutputTokens             int64 `json:"output_tokens"`
				} `json:"usage"`
				ContextUsage json.RawMessage `json:"context_usage"`
				TotalCostUSD float64         `json:"total_cost_usd"`
				DurationMs   int64           `json:"duration_ms"`
			}
			if json.Unmarshal(data, &done) == nil {
				turnDurationMs = done.DurationMs
				if !ShouldSkipPiDoneUsageFallback(usingLLMRouter) {
					usage.InputTokens = done.Usage.InputTokens + done.Usage.CacheReadInputTokens + done.Usage.CacheCreationInputTokens
					usage.OutputTokens = done.Usage.OutputTokens
					usage.CostUSD = done.TotalCostUSD
				}
				if toks, win, raw := parseContextUsageSnapshot(done.ContextUsage, creds.ContextWindow); toks > 0 {
					latestContextTokens, latestContextWindow, latestContextUsage = toks, win, raw
				} else if win > 0 && latestContextWindow <= 0 {
					latestContextWindow = win
				}
			}
		}
		if evName == "error" || evName == "stopped" || evName == "session_storage_failed" {
			turnFailed = true
			if usingLLMRouter {
				applyUsageDelta(settleAndReconcileTerminalUsage(usageAcc, nil, evName, usingLLMRouter))
				terminalSettled = true
			}
		}
		if switchBinding {
			switch evName {
			case "done", "max_turns_paused":
				switchTerminal = &ev
				return nil
			}
		}
		safeEmit(evName, data)
		return nil
	}); err != nil {
		isInitReject := errors.Is(err, errInitBindingRejected) || initRejected
		if usingLLMRouter {
			applyUsageDelta(settleAndReconcileTerminalUsage(usageAcc, nil, "error", usingLLMRouter))
			if !isInitReject && !isTurnLeaseLostOrSuperseded(sess.ID, turnID) && (usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.CostUSD > 0) {
				pID, pName, mod, eff := "", "", "", ""
				if !wasUnbound && !switchBinding {
					pID, pName, mod, eff = creds.ProviderID, creds.ProviderName, creds.Model, creds.Effort
				}
				_, _ = touchSessionAfterTurnIfOwned(s.Sessions, sess.ID, sdkSessionID, pID, pName, mod, eff, 0, 0, 0, nil, turnID)
			}
		}
		if isInitReject {
			return nil
		}
		return fmt.Errorf("调用 sidecar 失败: %w", err)
	}
	if usingLLMRouter {
		if !terminalSettled {
			applyUsageDelta(settleAndReconcileTerminalUsage(usageAcc, nil, "", usingLLMRouter))
		} else {
			applyUsageDelta(usageAcc.ClaimUnappliedDelta())
			if failed := usageAcc.ReconcileRecordedSteps(context.Background()); failed > 0 {
				usageAcc.MarkIncomplete()
			}
		}
	}

	// 回合耗时只来自 done 事件；刷新后的消息页脚据此还原（Quota 为 nil 或耗时为 0 时不写）。
	s.Quota.RecordTurnDuration(sess.ID, turnID, turnDurationMs)

	// 5. 轮次结束：更新会话元数据与用量（Shell 直通兜底与失败首轮不覆盖已有真实绑定）
	touchProviderID, touchProviderName, touchModel, touchEffort := creds.ProviderID, creds.ProviderName, creds.Model, creds.Effort
	if isShellMode && creds.ProviderID == "shell" && sess.ProviderID != "" && sess.ProviderID != "shell" {
		touchProviderID, touchProviderName, touchModel, touchEffort = sess.ProviderID, sess.ProviderName, sess.ModelID, sess.Effort
	}
	commitSwitch := switchBinding && switchTerminal != nil && !turnFailed
	if switchBinding && !commitSwitch {
		touchProviderID, touchProviderName, touchModel, touchEffort = "", "", "", ""
	}
	if !switchBinding && wasUnbound && turnFailed {
		touchProviderID, touchProviderName, touchModel, touchEffort = "", "", "", ""
	}

	var subBinding *store.AgentSessionSubagentBinding
	if !isShellMode && !turnFailed && touchProviderID != "" && touchProviderID != "shell" && (commitSwitch || !switchBinding) {
		enabledVal := effectiveSubagentEnabled
		b := &store.AgentSessionSubagentBinding{
			Enabled:                &enabledVal,
			MainProviderOwnerID:    creds.OwnerUserID,
			ClearMainProviderOwner: creds.OwnerScope == AgentProviderOwnerScopePlatform,
			MainModelLabel:         creds.ModelLabel,
		}
		switch {
		case !effectiveSubagentEnabled || (explicitSubRequested && subTransientFallback):
			b.ProviderID = sess.SubagentProviderID
			b.ProviderName = sess.SubagentProviderName
			b.ModelID = sess.SubagentModelID
			b.Effort = sess.SubagentEffort
		case explicitSubRequested && subCreds != nil && subCreds.ProviderID != "":
			b.ProviderID = subCreds.ProviderID
			b.ProviderName = subCreds.ProviderName
			b.ModelID = subCreds.Model
			b.Effort = subCreds.Effort
		}
		subBinding = b
	}
	touchIn, touchOut, touchCost := usage.InputTokens, usage.OutputTokens, usage.CostUSD
	if usingLLMRouter {
		touchIn, touchOut, touchCost = 0, 0, 0
	}
	leaseLost := isTurnLeaseLostOrSuperseded(sess.ID, turnID)
	owned := false
	if !leaseLost {
		var touchErr error
		owned, touchErr = touchSessionAfterTurnIfOwned(s.Sessions, sess.ID, sdkSessionID, touchProviderID, touchProviderName, touchModel, touchEffort, touchIn, touchOut, touchCost, subBinding, turnID)
		if touchErr != nil {
			logger.Error("更新会话模型绑定和用量失败: " + touchErr.Error())
			if commitSwitch {
				return fmt.Errorf("无法保存会话模型切换，请重试")
			}
		}
	}
	if !leaseLost && owned {
		if commitSwitch {
			emitCommittedModelBinding(sess, creds, subBinding, subagentCfg, safeEmit)
			safeEmit(switchTerminal.Event, switchTerminal.Data)
		}
		if latestContextTokens > 0 {
			s.Sessions.UpdateLastContextUsage(sess.ID, latestContextTokens, latestContextWindow, latestContextUsage)
		}
		if s.Prefs != nil && wasUnbound && !turnFailed && !isShellMode && !req.AllowModelSwitch && userID != "" && creds.ProviderID != "" && creds.ProviderID != "shell" && !IsSystemSessionKind(sess.Kind) {
			_ = s.Prefs.UpdateLastModel(context.Background(), userID, creds.ProviderID, creds.Model, creds.Effort)
		}
		if needSmartTitle && !immediateSummaryFired && s.titleSummarizer != nil && roundText.Len() > 0 {
			go s.summarizeSessionAsync(sess.ID, creds, req.Message, roundText.String(), nil)
		}
		if !turnFailed && !isShellMode && execScope.AutoMemoryEnabled && canExtractTurnMemory(req, execScope, sess, userID) {
			snapshot := memoryExtractionSession(sess, creds)
			go s.extractTurnV4(snapshot, *execScope, req.Message, defaultCluster)
		}
		if !turnFailed && !isShellMode && s.promptSuggester != nil && roundText.Len() > 0 && userID != "" && !strings.HasPrefix(userID, "system:") {
			go s.generatePostTurnPromptSuggestionAsync(suggCollector.Build(sess, turnID, userID, req, defaultCluster, execScope, roundText.String()), creds, subCreds, effectiveSubagentEnabled)
		}
		if !isShellMode && roundText.Len() > 0 {
			isInvestigate := sess.Kind == AgentSessionKindInvestigate || (sess.Kind == "" && strings.HasPrefix(sess.Title, "告警分诊："))
			if isInvestigate && AgentInvest != nil {
				AgentInvest.Reports().AddFollowUp(sess.ID, roundText.String())
			}
		}
	}
	return nil
}

// enabledSkills 启用中的 skill 名单；store 未初始化时返回 nil（走 CLI 默认发现）
func (s *AgentService) enabledSkills() []string {
	if s.Skills == nil {
		return nil
	}
	// 已配置治理时，全部禁用或读取失败都必须传 []，避免触发默认发现。
	if names := s.Skills.EnabledNames(); names != nil {
		return names
	}
	return []string{}
}

// SessionMessages 通过 sidecar 读取会话消息历史（默认不授予 legacy root 回退权限）。
func (s *AgentService) SessionMessages(ctx context.Context, sessionID string) (json.RawMessage, error) {
	return s.SessionMessagesAuthorized(ctx, sessionID, SessionMessagesAuth{})
}

const defaultSidecarConfirmTimeout = 10 * time.Second

var errInitBindingRejected = errors.New("init_binding_rejected")

// ConfirmTool 转发前端的工具确认决策给 sidecar（sidecar 挂起的写工具调用据此放行/拒绝）
func (s *AgentService) ConfirmTool(ctx context.Context, sessionID, toolUseID, decision, reason string) error {
	return s.ConfirmToolWithAnswers(ctx, sessionID, toolUseID, decision, reason, nil)
}

// ConfirmToolWithAnswers 转发工具确认决策及可选的交互式提问回答映射给 sidecar。
func (s *AgentService) ConfirmToolWithAnswers(ctx context.Context, sessionID, toolUseID, decision, reason string, answers map[string]string) error {
	return s.ConfirmToolWithAnswersForActor(ctx, targetActorUserIDFromContext(ctx), sessionID, targetTurnIDFromContext(ctx), toolUseID, decision, reason, answers)
}

// ConfirmToolWithAnswersForActor 在 Valkey 中继或转发 Sidecar 前校验待批工具、回合 ID 与 OOB 票据；
// answers 为显式空 map 时仍保留 "answers": {}，用于 AskUserQuestion 的「跳过提问」语义。
func (s *AgentService) ConfirmToolWithAnswersForActor(ctx context.Context, actorUserID, sessionID, expectedTurnID, toolUseID, decision, reason string, answers map[string]string) error {
	cleanReason, filteredAnswers, activeTurnID, verr := Turns.ValidateConfirmForTurn(ctx, actorUserID, sessionID, expectedTurnID, toolUseID, decision, reason, answers)
	if verr != nil {
		if decision == "allow" && len(answers) == 0 {
			if owner := Turns.legacyConfirmOwner(ctx, actorUserID, sessionID, expectedTurnID, toolUseID, verr); owner != "" {
				return Turns.RelayConfirmForTurn(WithTargetActorUserID(ctx, actorUserID), owner, sessionID, expectedTurnID, toolUseID, decision, sanitizeControlText(reason, maxConfirmReasonBytes), nil)
			}
		}
		return verr
	}
	actorCtx := WithTargetActorUserID(ctx, actorUserID)
	if Turns != nil {
		if ownerPod := Turns.OwnerPod(sessionID); ownerPod != "" && ownerPod != currentPodName() {
			return Turns.RelayConfirmForTurn(actorCtx, ownerPod, sessionID, activeTurnID, toolUseID, decision, cleanReason, filteredAnswers)
		}
	}
	return s.confirmToolLocal(WithTargetTurnID(actorCtx, firstNonEmptyTrimmed(activeTurnID, expectedTurnID)), sessionID, toolUseID, decision, cleanReason, filteredAnswers)
}

func (s *AgentService) confirmToolLocal(ctx context.Context, sessionID, toolUseID, decision, reason string, answers map[string]string) error {
	sess := s.Sessions.Get(sessionID)
	if sess == nil {
		return newConfirmErr(http.StatusNotFound, "session_not_found", fmt.Sprintf("会话不存在: %s", sessionID))
	}
	expectedTurnID := targetTurnIDFromContext(ctx)
	actorUserID := targetActorUserIDFromContext(ctx)
	cleanReason, filteredAnswers, activeTurnID, verr := Turns.ValidateConfirmForTurn(ctx, actorUserID, sessionID, expectedTurnID, toolUseID, decision, reason, answers)
	if verr != nil {
		return verr
	}
	payload := map[string]any{
		"tool_use_id": toolUseID,
		"decision":    decision,
		"turn_id":     activeTurnID,
	}
	if cleanReason != "" {
		payload["reason"] = cleanReason
	}
	if filteredAnswers != nil {
		payload["answers"] = filteredAnswers
	}
	body, _ := json.Marshal(payload)

	targetURL := ""
	turnID := activeTurnID
	fromOwner := false
	if Turns != nil && activeTurnID != "" {
		targetURL = Turns.OwnerSidecarURLForTurn(sessionID, activeTurnID)
		fromOwner = targetURL != ""
	}
	resolvedURL, err := ValidateSidecarTargetURL(targetURL, s.cfg.SidecarURL)
	if err != nil {
		if fromOwner {
			return newConfirmErr(http.StatusServiceUnavailable, "owner_invalid", "无法确认执行实例，已拒绝控制请求")
		}
		if err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	var rollbackApproval func()
	if Turns != nil {
		var merr error
		rollbackApproval, merr = Turns.MintToolApprovalForConfirm(ctx, actorUserID, sessionID, firstNonEmptyTrimmed(activeTurnID, expectedTurnID), toolUseID, decision)
		if merr != nil {
			return merr
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultSidecarConfirmTimeout)
	defer cancel()
	runner := s.targetedSidecarRunner()
	status, cerr := runner.ConfirmToolAt(reqCtx, sessionID, resolvedURL, body)
	if cerr != nil {
		if rollbackApproval != nil {
			rollbackApproval()
		}
		if errors.Is(cerr, context.Canceled) {
			return cerr
		}
		if IsSidecarUnreachableError(cerr) && fromOwner && Turns != nil {
			logger.Warn(fmt.Sprintf("ConfirmTool 目标 sidecar 不可达 url=%s session=%s turn=%s: %v", resolvedURL, sessionID, turnID, cerr))
			return newConfirmErr(http.StatusBadGateway, "sidecar_unreachable", "无法连接 AI 执行服务，请稍后重试")
		}
		logger.Warn(fmt.Sprintf("ConfirmTool 调用 sidecar 失败 url=%s session=%s turn=%s status=%d: %v", resolvedURL, sessionID, turnID, status, cerr))
		if status > 0 {
			return fmt.Errorf("调用 AI 执行服务失败 (HTTP %d)", status)
		}
		return newConfirmErr(http.StatusBadGateway, "sidecar_confirm_failed", "调用 AI 执行服务失败，请稍后重试")
	}
	return nil
}

// agentSidecarHTTPClient 与 sidecar 通信的 HTTP client（长连接复用；无超时——由 ctx 控制）
var agentSidecarHTTPClient = &http.Client{
	Timeout: 0,
	Transport: &http.Transport{
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	},
}

func (s *AgentService) activeRunner() AgentRunner {
	sidecarURL := ""
	sidecarTok := ""
	if s != nil && s.cfg != nil {
		sidecarURL = strings.TrimRight(strings.TrimSpace(s.cfg.SidecarURL), "/")
		sidecarTok = strings.TrimSpace(s.cfg.SidecarToken)
	}
	if s != nil && s.Runner != nil {
		if cr, ok := s.Runner.(*ClaudeSidecarRunner); ok {
			cr.SetEndpoint(sidecarURL, sidecarTok)
		}
		return s.Runner
	}
	return NewClaudeSidecarRunner(sidecarURL, sidecarTok)
}
