package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

const (
	// ErrCodeLegacySessionReadonly 存量 Claude UUID 会话只读拒发错误码。
	ErrCodeLegacySessionReadonly = "legacy_session_readonly"
	// ErrCodeInvalidSessionBinding 非法或未知的 sdk_session_id 绑定错误码。
	ErrCodeInvalidSessionBinding = "invalid_session_binding"
	// ShellOnlySessionSentinel 纯 Shell 会话历史读取哨兵（禁止持久化与发送）。
	ShellOnlySessionSentinel = "_shell_only_"

	maxSessionMessagesResponseBytes = 4 << 20
)

var safePiSessionSuffixRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,123}$`)

// SessionMessagesAuth 显式承载会话历史读取的授权身份与内部用途。
type SessionMessagesAuth struct {
	Principal       *store.Principal
	InternalPurpose string // "fork_parent_context" | "title_backfill"
}

// SessionHistoryError 描述会话历史读取失败的结构化错误（避免前端静默显示为空历史）。
type SessionHistoryError struct {
	Code      string
	Message   string
	Truncated bool
	Status    int
}

func (e *SessionHistoryError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// ChatAdmissionError 描述对话发送前置准入拦截错误（携带稳定 SSE error code）。
type ChatAdmissionError struct {
	Code    string
	Message string
}

func (e *ChatAdmissionError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// IsChatAdmissionError 提取前置准入错误码与提示语。
func IsChatAdmissionError(err error) (code, msg string, ok bool) {
	var ae *ChatAdmissionError
	if errors.As(err, &ae) && ae != nil {
		return ae.Code, ae.Message, true
	}
	return "", "", false
}

func isValidPiSessionID(raw string) bool {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "pi:") {
		return false
	}
	suffix := strings.TrimPrefix(s, "pi:")
	if suffix == "" || strings.Contains(suffix, "..") {
		return false
	}
	return safePiSessionSuffixRe.MatchString(suffix)
}

func isLegacyClaudeUUID(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) != 36 || strings.HasPrefix(s, "pi:") || s == ShellOnlySessionSentinel {
		return false
	}
	parsed, err := uuid.Parse(s)
	return err == nil && parsed.String() == strings.ToLower(s)
}

// ValidateSessionSendAllowed 在分配 owner、预留配额、启动回合或调用 sidecar 前核验会话绑定是否可发送。
func ValidateSessionSendAllowed(sess *AgentSession) error {
	if sess == nil {
		return nil
	}
	sid := strings.TrimSpace(sess.SdkSessionID)
	if sid == "" {
		return nil
	}
	if isValidPiSessionID(sid) {
		return nil
	}
	if isLegacyClaudeUUID(sid) {
		return &ChatAdmissionError{
			Code:    ErrCodeLegacySessionReadonly,
			Message: "该会话为存量 Claude 历史会话，已转为只读存档，请新建对话继续排查",
		}
	}
	return &ChatAdmissionError{
		Code:    ErrCodeInvalidSessionBinding,
		Message: "会话绑定标识无效，已拒绝发送",
	}
}

func shouldAllowLegacyRoot(sess *AgentSession, auth SessionMessagesAuth) bool {
	if sess == nil {
		return false
	}
	if strings.TrimSpace(sess.WorkspaceID) == "" || !isLegacyClaudeUUID(sess.SdkSessionID) {
		return false
	}
	if auth.Principal != nil {
		return CanPrincipalReadSessionStrict(sess, auth.Principal)
	}
	switch strings.TrimSpace(auth.InternalPurpose) {
	case "fork_parent_context":
		return IsSystemSession(sess)
	case "title_backfill":
		return isHumanSummarizableSession(sess) && strings.TrimSpace(sess.OwnerUserID) != ""
	default:
		return false
	}
}

// SessionMessagesAuthorized 读取会话消息历史，仅在 RBAC/内部用途核验通过 + 合法旧 Claude UUID + 非空 WorkspaceID 时传递 allow_legacy_root=1。
// 响应读取采用 LimitReader(limit+1) 检测超限截断，避免静默截断或返回空数组。
func (s *AgentService) SessionMessagesAuthorized(ctx context.Context, sessionID string, auth SessionMessagesAuth) (json.RawMessage, error) {
	sess := s.Sessions.Get(sessionID)
	if sess == nil {
		return nil, fmt.Errorf("会话不存在: %s", sessionID)
	}
	if sess.SdkSessionID == "" && sess.WorkspaceID == "" {
		return json.RawMessage(`{"messages":[]}`), nil
	}
	sdkID := sess.SdkSessionID
	if sdkID == "" {
		if strings.TrimSpace(s.cfg.SidecarURL) == "" {
			return json.RawMessage(`{"messages":[]}`), nil
		}
		sdkID = ShellOnlySessionSentinel
	}
	reqURL := fmt.Sprintf("%s/session/%s/messages", strings.TrimSuffix(s.cfg.SidecarURL, "/"), url.PathEscape(sdkID))
	q := url.Values{}
	if sess.WorkspaceID != "" {
		q.Set("workspace_id", sess.WorkspaceID)
	}
	if ownerUID := strings.TrimSpace(sess.OwnerUserID); ownerUID != "" {
		q.Set("user_id", ownerUID)
	}
	if shouldAllowLegacyRoot(sess, auth) {
		q.Set("allow_legacy_root", "1")
	}
	if enc := q.Encode(); enc != "" {
		reqURL += "?" + enc
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		logger.Warn("SessionMessagesAuthorized 构造请求失败: " + err.Error())
		return nil, &SessionHistoryError{Code: "sidecar_unreachable", Message: "无法连接 AI 执行服务读取会话历史"}
	}
	if s.cfg.SidecarToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.SidecarToken)
	}
	resp, err := agentSidecarHTTPClient.Do(req)
	if err != nil {
		logger.Warn(fmt.Sprintf("SessionMessagesAuthorized 调用 sidecar 失败 url=%s session=%s: %v", reqURL, sessionID, err))
		return nil, &SessionHistoryError{Code: "sidecar_unreachable", Message: "无法连接 AI 执行服务读取会话历史"}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSessionMessagesResponseBytes+1))
	if err != nil {
		logger.Warn(fmt.Sprintf("SessionMessagesAuthorized 读取响应失败 session=%s: %v", sessionID, err))
		return nil, &SessionHistoryError{Code: "history_read_failed", Message: "读取会话历史失败，请稍后重试"}
	}
	if len(data) > maxSessionMessagesResponseBytes {
		return nil, &SessionHistoryError{
			Code:      "history_too_large",
			Message:   "会话历史超过 4 MiB 读取上限，无法完整加载",
			Truncated: true,
			Status:    resp.StatusCode,
		}
	}
	if resp.StatusCode != http.StatusOK {
		code := "history_http_error"
		if resp.StatusCode == http.StatusForbidden {
			code = "history_forbidden"
		} else if resp.StatusCode == http.StatusNotFound {
			code = "history_not_found"
		}
		msg := fmt.Sprintf("sidecar 返回 %d", resp.StatusCode)
		if detail := sanitizeSidecarHistoryError(data); detail != "" {
			msg = fmt.Sprintf("sidecar 返回 %d: %s", resp.StatusCode, detail)
		}
		return nil, &SessionHistoryError{
			Code:    code,
			Message: msg,
			Status:  resp.StatusCode,
		}
	}
	return redactMemoryHistory(data)
}

func sanitizeSidecarHistoryError(raw []byte) string {
	var parsed struct {
		HistoryError string `json:"history_error"`
		Error        string `json:"error"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return ""
	}
	candidate := firstNonEmptyTrimmed(parsed.HistoryError, parsed.Error)
	if candidate == "" {
		return ""
	}
	return sanitizeControlText(candidate, 240)
}

// ExtractSessionMessagesMeta 解包 sidecar 历史响应并透传 history_error / messages_truncated，
// 缺失 messages、messages:null、非数组载荷及错误/截断状态一律拒绝静默回退为空数组。
func ExtractSessionMessagesMeta(raw json.RawMessage) (msgArr json.RawMessage, historyErr string, truncated bool) {
	return ExtractSessionMessagesMetaForSession(raw, true)
}

// ExtractSessionMessagesMetaForSession 解包 sidecar 历史响应：
// isBound=true 时 status=not_found 显式视为 history_not_found；未绑定空会话仅在合法 messages:[] 且无错误时视为有效空历史。
func ExtractSessionMessagesMetaForSession(raw json.RawMessage, isBound bool) (msgArr json.RawMessage, historyErr string, truncated bool) {
	msgArr, historyErr, truncated, _, _ = ExtractSessionMessagesDetails(raw, isBound, false)
	return msgArr, historyErr, truncated
}

// ExtractSessionMessagesDetails 完整解包 sidecar 历史响应并透传 status / history_error / truncated / corrupt_lines。
// 区分三态：未绑定空会话 (isBound=false) 与活跃首轮预刷盘 (hasActiveFirstTurn=true) 的 status=not_found 返回空数组且无错误；
// 已绑定会话 (isBound=true && !hasActiveFirstTurn) 的 status=not_found 显式返回 history_not_found。
func ExtractSessionMessagesDetails(raw json.RawMessage, isBound, hasActiveFirstTurn bool) (msgArr json.RawMessage, historyErr string, truncated bool, status string, corruptLines int) {
	msgArr = json.RawMessage(`[]`)
	var payload struct {
		Messages              json.RawMessage `json:"messages"`
		Status                string          `json:"status"`
		Error                 string          `json:"error"`
		HistoryError          string          `json:"history_error"`
		Truncated             bool            `json:"truncated"`
		MessagesTruncated     bool            `json:"messages_truncated"`
		CorruptLines          int             `json:"corrupt_lines"`
		RecoveredTrailingLine bool            `json:"recovered_trailing_line"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return msgArr, "invalid_history_payload: " + err.Error(), false, "error", 0
	}
	status = strings.TrimSpace(payload.Status)
	corruptLines = payload.CorruptLines
	truncated = payload.Truncated || payload.MessagesTruncated || status == "truncated"
	switch {
	case strings.TrimSpace(payload.HistoryError) != "":
		historyErr = strings.TrimSpace(payload.HistoryError)
	case strings.TrimSpace(payload.Error) != "":
		historyErr = strings.TrimSpace(payload.Error)
	case status == "forbidden" || status == "corrupt" || status == "truncated":
		historyErr = status
	case status == "not_found" && isBound && !hasActiveFirstTurn:
		historyErr = "history_not_found"
	case corruptLines > 0 && !(status == "ok" && payload.RecoveredTrailingLine):
		historyErr = fmt.Sprintf("history_corrupt_lines: %d", corruptLines)
	}
	trimmedMsgs := strings.TrimSpace(string(payload.Messages))
	if trimmedMsgs == "" || trimmedMsgs == "null" {
		if historyErr == "" {
			historyErr = "invalid_history_payload: missing or null messages"
		}
		return msgArr, historyErr, truncated, status, corruptLines
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(payload.Messages, &arr); err != nil || arr == nil {
		if historyErr == "" {
			historyErr = "invalid_history_payload: messages is not an array"
		}
		return msgArr, historyErr, truncated, status, corruptLines
	}
	if len(arr) > 0 {
		if b, merr := json.Marshal(arr); merr == nil {
			msgArr = b
		}
	}
	return msgArr, historyErr, truncated, status, corruptLines
}

// nonHAReadonlyDiagnosticMCPTools 非 HA / 无 IAM 单机模式下的最小只读诊断 Go MCP 白名单。
// 严格排除所有写操作、受控自愈、通知发送、Secret 写入、主机 SSH 写/执行与记忆写入工具。
var nonHAReadonlyDiagnosticMCPTools = []string{
	mcpToolPrefix + "get_alert_context",
	mcpToolPrefix + "get_custom_resource",
	mcpToolPrefix + "get_events",
	mcpToolPrefix + "get_inspection_snapshot",
	mcpToolPrefix + "get_k8s_resource",
	mcpToolPrefix + "get_node_metrics",
	mcpToolPrefix + "get_pod_detail",
	mcpToolPrefix + "get_pod_logs_k8s",
	mcpToolPrefix + "get_pod_metrics",
	mcpToolPrefix + "get_secret_metadata",
	mcpToolPrefix + "get_sla_error_details",
	mcpToolPrefix + "get_slo_status",
	mcpToolPrefix + "get_workload_topology",
	mcpToolPrefix + "http_probe_readonly",
	mcpToolPrefix + "list_active_alerts",
	mcpToolPrefix + "list_crds",
	mcpToolPrefix + "list_hosts",
	mcpToolPrefix + "list_namespaces",
	mcpToolPrefix + "list_oom_dumps",
	mcpToolPrefix + "k8s_helm_list",
	mcpToolPrefix + "k8s_velero_list",
	mcpToolPrefix + "query_logs",
	mcpToolPrefix + "query_metrics",
	mcpToolPrefix + "query_namespace_metrics",
}

// IsNonHAReadonlyDiagnosticMCPTool 判断工具名是否属于非 HA / 无 IAM 单机模式允许的最小只读诊断白名单。
func IsNonHAReadonlyDiagnosticMCPTool(toolName string) bool {
	n := strings.TrimSpace(toolName)
	if n == "" {
		return false
	}
	if !strings.HasPrefix(n, mcpToolPrefix) {
		n = mcpToolPrefix + n
	}
	for _, allowed := range nonHAReadonlyDiagnosticMCPTools {
		if n == allowed {
			return true
		}
	}
	return false
}

func buildNonHAExecutionScope(req *AgentChatRequest, sess *AgentSession) *AgentExecutionScope {
	targetCluster := ""
	userID := ""
	if req != nil {
		targetCluster = strings.TrimSpace(req.SourceCluster)
		if targetCluster == "" && req.Context != nil {
			targetCluster = strings.TrimSpace(req.Context.Cluster)
		}
		userID = strings.TrimSpace(req.OwnerUserID)
	}
	if sess != nil {
		if targetCluster == "" {
			targetCluster = strings.TrimSpace(sess.SourceCluster)
		}
		if userID == "" {
			userID = strings.TrimSpace(sess.OwnerUserID)
		}
	}
	targetCluster = normalizeExplicitCluster(targetCluster)
	allowedClusters := []string{"*"}
	if targetCluster != "" {
		allowedClusters = []string{targetCluster}
	}
	actor := firstNonEmptyTrimmed(userID, "local")
	return &AgentExecutionScope{
		UserID:             actor,
		Actor:              actor,
		IsSuperAdmin:       false,
		TargetCluster:      targetCluster,
		AllowedClusters:    allowedClusters,
		AllNamespaces:      true,
		AllowPlatformShell: false,
		AllowMemoryWrite:   false,
		AllowedMCPTools:    append([]string(nil), nonHAReadonlyDiagnosticMCPTools...),
	}
}

func (s *AgentService) prepareTurnExecutionScope(ctx context.Context, req *AgentChatRequest, sess *AgentSession, turnID string) (*AgentExecutionScope, string, error) {
	var execScope *AgentExecutionScope
	if req != nil && req.ExecutionScope != nil {
		cp := *req.ExecutionScope
		execScope = &cp
	} else if req != nil {
		kind := strings.TrimSpace(req.Kind)
		if (kind == AgentSessionKindInvestigate || kind == AgentSessionKindSchedule) && (sess == nil || sess.Kind == kind) {
			targetCluster := strings.TrimSpace(req.SourceCluster)
			if targetCluster == "" && req.Context != nil {
				targetCluster = strings.TrimSpace(req.Context.Cluster)
			}
			if targetCluster == "" && sess != nil {
				targetCluster = strings.TrimSpace(sess.SourceCluster)
			}
			execScope = BuildSystemAgentExecutionScope(kind, targetCluster, req.RemediationRunToken != "", req.ScheduleNotifyToken != "")
		}
	}

	isNonHAFallback := false
	if execScope == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			return nil, "", fmt.Errorf("缺少执行作用域，拒绝发起 AI 对话")
		}
		execScope = buildNonHAExecutionScope(req, sess)
		isNonHAFallback = true
	}

	if execScope.SystemKind != "" && len(execScope.AllowedMCPTools) == 0 {
		hasRem := req != nil && strings.TrimSpace(req.RemediationRunToken) != ""
		hasNotify := req != nil && strings.TrimSpace(req.ScheduleNotifyToken) != ""
		execScope.AllowedMCPTools = ComputeAllowedMCPTools(nil, execScope.TargetCluster, execScope.SystemKind, hasRem, hasNotify)
	}

	if sess != nil && strings.TrimSpace(sess.ID) != "" {
		execScope.SessionID = sess.ID
	}
	execScope.TurnID = turnID
	if s != nil && s.SidecarSettings != nil {
		execScope.HostExecTier0Policy = s.SidecarSettings.Get().EffectiveHostExecTier0Policy()
	}
	if !isNonHAFallback {
		finalizeTurnExecutionScopeV2(req, execScope)
		if err := ValidateTurnBangShellAllowed(req, execScope); err != nil {
			return nil, "", err
		}
	} else {
		if execScope.ScopeVersion < AgentScopeVersionV2 {
			execScope.ScopeVersion = AgentScopeVersionV2
		}
		if execScope.AuthMode == "" {
			execScope.AuthMode = AgentAuthModeInteractive
		}
	}

	if req != nil {
		req.memory.apply(execScope)
		if req.memory != nil && s.MemoryV2 != nil {
			if err := s.MemoryRecalls.saveTurnPolicy(ctx, execScope, req.memory); err != nil {
				req.memory.session.Disabled, req.memory.session.Revision, req.MemoryDisabled = true, 0, true
				req.memory.warning = "记忆策略快照不可用，本轮已停用记忆"
				req.memory.apply(execScope)
			}
			if !execScope.MemoryWriteBlocked {
				end, err := s.beginTurnEvidence(ctx, execScope, strings.TrimSpace(stripAttachmentNote(req.Message)))
				if err != nil {
					req.memory.warning = "本轮记忆依据暂不可用，已暂停记忆写入"
					req.memory.blockWrites = true
					req.memory.apply(execScope)
				} else {
					req.memory.endEvidence = end
				}
			}
		}
	}
	// Pi 每回合用此快照决定是否弹窗。Go MCP 执行时仍须复查实时授权。
	execScope.HostExecTier0SessionGranted = execScope.HostExecTier0Policy == HostExecTier0PolicySessionOnce &&
		execScope.AuthMode == AgentAuthModeInteractive && !isUnattendedExecutionScope(execScope) &&
		(execScope.HostExecPolicy == HostExecPolicyReadonly || execScope.HostExecPolicy == HostExecPolicyOperate) &&
		HostExecApprovals.HasTier0SessionGrant(ctx, execScope.SessionID, execScope.UserID)
	secret := AgentMCPScopeSigningSecret(s)
	tok, err := SignAgentMCPScopeToken(secret, execScope)
	if err != nil {
		return nil, "", fmt.Errorf("签发 MCP 执行作用域令牌失败: %w", err)
	}
	return execScope, tok, nil
}

func resolveChatDefaultCluster(req *AgentChatRequest, sess *AgentSession, execScope *AgentExecutionScope) string {
	var reqCtxCluster, reqSrcCluster, sessCluster string
	if req != nil {
		if req.Context != nil {
			reqCtxCluster = req.Context.Cluster
		}
		reqSrcCluster = req.SourceCluster
	}
	if sess != nil {
		sessCluster = sess.SourceCluster
	}
	if execScope != nil {
		if target := StripDefaultClusterAlias(execScope.TargetCluster); target != "" {
			return target
		}
	}
	cl, err := ResolveAuthoritativeTurnCluster(execScope, nil, firstNonEmptyTrimmed(StripDefaultClusterAlias(reqCtxCluster), StripDefaultClusterAlias(reqSrcCluster)), sessCluster)
	if err != nil || cl == "" {
		return ""
	}
	return cl
}

func markSessionActiveTurn(ctx context.Context, sessionID, turnID string, startedAt time.Time) error {
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.Agent == nil {
		return nil
	}
	fencer, ok := rt.Agent.(store.AgentSessionTurnFencer)
	if !ok {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return fencer.MarkSessionActiveTurn(fctx, sid, tid, startedAt.UTC())
}

func isTurnLeaseLostOrSuperseded(sessionID, turnID string) bool {
	if Turns == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	Turns.mu.Lock()
	local := Turns.turns[strings.TrimSpace(sessionID)]
	Turns.mu.Unlock()
	if local == nil {
		return false
	}
	if tid := strings.TrimSpace(turnID); tid != "" && local.TurnID() != "" && local.TurnID() != tid {
		return true
	}
	return local.LeaseLost()
}

func touchSessionAfterTurnIfOwned(
	sessions *AgentSessionStore,
	id, sdkSessionID, providerID, providerName, modelID, effort string,
	inTok, outTok int64,
	cost float64,
	sub *store.AgentSessionSubagentBinding,
	expectedTurnID string,
) (bool, error) {
	if sessions == nil {
		return false, store.ErrNotFound
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		if fencer, ok := rt.Agent.(store.AgentSessionTurnFencer); ok && strings.TrimSpace(expectedTurnID) != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if sub != nil {
				return fencer.CommitSessionBindingIfOwned(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, sub, expectedTurnID)
			}
			return fencer.TouchSessionAfterTurnIfOwned(ctx, id, sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, expectedTurnID)
		}
	}
	return true, sessions.touchAfterTurn(id, sdkSessionID, providerID, providerName, modelID, effort, inTok, outTok, cost, sub)
}

func parseContextUsageSnapshot(raw json.RawMessage, fallbackWin int) (int64, int, json.RawMessage) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, 0, nil
	}
	var cu struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		TotalContextTokens       int64 `json:"total_context_tokens"`
		ContextWindow            int   `json:"context_window"`
	}
	if json.Unmarshal([]byte(trimmed), &cu) != nil {
		return 0, 0, nil
	}
	toks := cu.TotalContextTokens
	if toks <= 0 {
		toks = cu.InputTokens + cu.CacheReadInputTokens + cu.CacheCreationInputTokens + cu.OutputTokens
	}
	win := cu.ContextWindow
	if win <= 0 {
		win = fallbackWin
	}
	return toks, win, json.RawMessage(trimmed)
}

func attachChatUsageReconcilers(usageAcc *TurnUsageAccumulator, ctx context.Context, sessions *AgentSessionStore, sessionID, turnID string) {
	if usageAcc == nil {
		return
	}
	usageAcc.AddReconcilerWithError(turnID, NewSessionUsageReconcilerErr(sessions, sessionID))
	for _, extra := range ExtraUsageReconcilersErrFromContext(ctx) {
		usageAcc.AddReconcilerWithError(turnID, extra)
	}
	for _, extra := range ExtraUsageReconcilersFromContext(ctx) {
		usageAcc.AddReconciler(turnID, extra)
	}
}

func resolveChatSidecarSettings(ctx context.Context, settingsStore *AgentSidecarSettingsStore) (SidecarSettings, error) {
	if settingsStore == nil {
		return SidecarSettings{}, nil
	}
	return settingsStore.GetStrict(ctx)
}

func settleAndReconcileTerminalUsage(usageAcc *TurnUsageAccumulator, ev *AgentSSEEvent, evName string, usingLLMRouter bool) TurnUsageDelta {
	_, delta := SettleTerminalUsage(usageAcc, ev, evName, usingLLMRouter, DefaultTurnUsageWaitTimeout)
	if usingLLMRouter && usageAcc != nil {
		if failed := usageAcc.ReconcileRecordedSteps(context.Background()); failed > 0 {
			usageAcc.MarkIncomplete()
			if ev != nil && (evName == "done" || evName == "max_turns_paused") {
				PatchTerminalUsageEvent(ev, usageAcc.Snapshot(), usingLLMRouter)
			}
		}
	}
	return delta
}

func attachChatTurnCostReconciledPublisher(usageAcc *TurnUsageAccumulator, userEvents *AgentUserEventsHub, sess *AgentSession, turnID string) {
	if usageAcc == nil || userEvents == nil || sess == nil || strings.TrimSpace(sess.ID) == "" || strings.TrimSpace(turnID) == "" {
		return
	}
	sessID, ownerUID, kind, cluster := sess.ID, sess.OwnerUserID, sess.Kind, sess.SourceCluster
	tid := strings.TrimSpace(turnID)
	usageAcc.SetOnCostReconciled(func(snap TurnUsageSnapshot, remainingPending int, allReconciled bool) {
		incomplete := remainingPending > 0 || !allReconciled || snap.WriteFailedSteps > 0
		statusSnap := snap
		statusSnap.Incomplete = incomplete
		ev := TurnCostReconciledEvent{
			CostVersion:      snap.TotalSteps,
			SessionID:        sessID,
			TurnID:           tid,
			OwnerUserID:      ownerUID,
			Kind:             kind,
			Cluster:          cluster,
			InputTokens:      snap.TotalInputTokens(),
			OutputTokens:     snap.OutputTokens,
			TotalCostUSD:     snap.TotalCostUSD,
			CostUSD:          snap.TotalCostUSD,
			CostStatus:       deriveTurnCostStatus(statusSnap),
			CostIncomplete:   incomplete,
			UnpricedSteps:    snap.UnpricedSteps,
			WriteFailedSteps: snap.WriteFailedSteps,
			CostsByCurrency:  cloneFloatMap(snap.CostByCurrency),
			Usage: &TurnCostReconciledUsage{
				InputTokens:              snap.InputTokens,
				CacheReadInputTokens:     snap.CacheReadTokens,
				CacheCreationInputTokens: snap.CacheWriteTokens,
				OutputTokens:             snap.OutputTokens,
			},
		}
		userEvents.PublishTurnCostReconciled(context.Background(), ev)
	})
}

func buildSidecarSubagentConfig(isShellMode, effectiveSubagentEnabled bool, subCreds *AgentCredentials, subFallbackReason string) *SidecarSubagentConfig {
	if isShellMode {
		return nil
	}
	enabledVal := effectiveSubagentEnabled
	cfgItem := &SidecarSubagentConfig{Enabled: &enabledVal}
	if effectiveSubagentEnabled && subCreds != nil {
		subIsNative := isNativeAnthropicEndpoint(subCreds.BaseURL, subCreds.Template)
		cfgItem.APIProtocol = NormalizeAgentAPIProtocol(subCreds.APIProtocol)
		cfgItem.ContextWindow = subCreds.ContextWindow
		cfgItem.ModelLabel = subCreds.Model
		cfgItem.Effort = subCreds.Effort
		cfgItem.IsNativeAnthropic = &subIsNative
	}
	if effectiveSubagentEnabled && subFallbackReason != "" {
		cfgItem.FallbackReason = subFallbackReason
	}
	return cfgItem
}
