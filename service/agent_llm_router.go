package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

const (
	// LLMRouterMainSentinel sidecar 发往 Go 零翻译路由的主模型哨兵名（对齐 userConfigDir.ts）。
	LLMRouterMainSentinel = "__kubea_main__"
	// LLMRouterSubSentinel sidecar 发往 Go 零翻译路由的子模型哨兵名（对齐 userConfigDir.ts）。
	LLMRouterSubSentinel = "__kubea_sub__"
)

// LLMRouteEntry 单轮对话在 Go 零翻译 LLM 路由上的鉴权与路由绑定记录。
type LLMRouteEntry struct {
	TurnToken       string
	RouterAuthToken string
	SessionID       string
	TurnID          string
	UserID          string
	RoleKind        string // main | investigate | schedule
	SessionCommand  string // 仅由 Go 为独立的 /compact、/review 请求指定
	MainCreds       *AgentCredentials
	SubCreds        *AgentCredentials
	MainAPIProtocol string
	SubAPIProtocol  string
	Emit             func(event string, data json.RawMessage)
	UsageAcc         *TurnUsageAccumulator
	ReconcileTargets []store.AgentUsageReconcileTarget
	LeaseGeneration  int64
	ExpiresAt        time.Time
	CreatedAt        time.Time

	exhaustedProviders sync.Map // map[string]bool 按供应商隔离耗尽状态，避免子模型耗尽毒化主模型
	stepSeq            atomic.Int64
	subFallbackLogged  atomic.Bool
	subagentFailed     atomic.Bool
}

func (e *LLMRouteEntry) isProviderExhausted(providerID string) bool {
	if e == nil || strings.TrimSpace(providerID) == "" {
		return false
	}
	v, ok := e.exhaustedProviders.Load(strings.TrimSpace(providerID))
	return ok && v == true
}

func (e *LLMRouteEntry) markProviderExhausted(providerID string) {
	if e == nil || strings.TrimSpace(providerID) == "" {
		return
	}
	e.exhaustedProviders.Store(strings.TrimSpace(providerID), true)
}

// AgentLLMRouter Go 零翻译 Anthropic 协议透传路由（真实 API Key 仅存于 Go 内存，绝不进入 sidecar 子进程）。
type AgentLLMRouter struct {
	providers      *AgentProviderStore
	quota          *AgentQuotaService
	userEvents     *AgentUserEventsHub
	client         *http.Client
	personalClient *http.Client
	ollamaClient   *http.Client
	subagentTasks  *AgentSubagentTaskService
	valkey         *llmRouterValkeyState

	mu     sync.RWMutex
	routes map[string]*LLMRouteEntry
}

func newLLMRouterHTTPClient(ownerScope, template string) *http.Client {
	return newAgentHTTPClientForProvider(ownerScope, template, 120*time.Second, func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	})
}

// NewAgentLLMRouter 创建 Go 零翻译 LLM 路由管理器。
func NewAgentLLMRouter(providers *AgentProviderStore, quota *AgentQuotaService, userEvents *AgentUserEventsHub) *AgentLLMRouter {
	return &AgentLLMRouter{
		providers:      providers,
		quota:          quota,
		userEvents:     userEvents,
		client:         newLLMRouterHTTPClient(AgentProviderOwnerScopePlatform, ""),
		personalClient: newLLMRouterHTTPClient(AgentProviderOwnerScopePersonal, ""),
		ollamaClient:   newLLMRouterHTTPClient(AgentProviderOwnerScopePlatform, AgentTemplateOllama),
		routes:         make(map[string]*LLMRouteEntry),
	}
}

func (r *AgentLLMRouter) httpClientForCreds(creds *AgentCredentials) *http.Client {
	if creds != nil && strings.TrimSpace(creds.OwnerScope) == AgentProviderOwnerScopePersonal {
		if r.personalClient != nil {
			return r.personalClient
		}
		return newLLMRouterHTTPClient(AgentProviderOwnerScopePersonal, "")
	}
	if creds != nil && strings.TrimSpace(creds.Template) == AgentTemplateOllama && strings.TrimSpace(creds.OwnerScope) != AgentProviderOwnerScopePersonal {
		if r.ollamaClient != nil {
			return r.ollamaClient
		}
	}
	if r.client != nil {
		return r.client
	}
	return http.DefaultClient
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// RegisterTurn 为当前回合登记高熵路由令牌与内部请求鉴权令牌。
func (r *AgentLLMRouter) RegisterTurn(entry *LLMRouteEntry) (string, string, error) {
	if r == nil || entry == nil || entry.MainCreds == nil {
		return "", "", errors.New("llm router or main credentials not initialized")
	}
	if entry.SessionCommand != "" && !validSessionCommandRoute(entry.SessionCommand, entry.SessionID, entry.TurnID, entry.UserID) {
		return "", "", errors.New("invalid session command route")
	}
	turnToken, err := randomHexToken(24)
	if err != nil {
		return "", "", err
	}
	authToken, err := randomHexToken(24)
	if err != nil {
		return "", "", err
	}
	cp := &LLMRouteEntry{
		TurnToken:       turnToken,
		RouterAuthToken: authToken,
		SessionID:       entry.SessionID,
		TurnID:          entry.TurnID,
		UserID:          entry.UserID,
		RoleKind:        entry.RoleKind,
		SessionCommand:  entry.SessionCommand,
		MainCreds:       entry.MainCreds,
		SubCreds:        entry.SubCreds,
		MainAPIProtocol: entry.MainAPIProtocol,
		SubAPIProtocol:  entry.SubAPIProtocol,
		Emit:             entry.Emit,
		UsageAcc:         entry.UsageAcc,
		ReconcileTargets: append([]store.AgentUsageReconcileTarget(nil), entry.ReconcileTargets...),
		CreatedAt:        entry.CreatedAt,
	}
	if cp.UsageAcc == nil {
		cp.UsageAcc = NewTurnUsageAccumulator()
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now()
	}

	r.syncRegisterTurnValkey(cp, entry)
	r.mu.Lock()
	r.routes[turnToken] = cp
	r.mu.Unlock()
	return turnToken, authToken, nil
}

// UnregisterTurn 注销已结束回合的路由令牌。
func (r *AgentLLMRouter) UnregisterTurn(turnToken string) {
	tt := strings.TrimSpace(turnToken)
	if r == nil || tt == "" {
		return
	}
	r.mu.Lock()
	entry := r.routes[tt]
	delete(r.routes, tt)
	r.mu.Unlock()
	r.syncUnregisterTurnValkey(tt, entry)
}

// ValidateToken 对 turnToken 与内部请求令牌执行 fail-closed 常量时间校验（支持 Valkey 跨副本无状态恢复）。
func (r *AgentLLMRouter) ValidateToken(turnToken, callerToken string) (*LLMRouteEntry, bool) {
	return r.validateTokenStateless(turnToken, callerToken)
}

func (e *LLMRouteEntry) protocolFor(creds *AgentCredentials, isSub bool) string {
	if e != nil {
		if isSub && strings.TrimSpace(e.SubAPIProtocol) != "" {
			return NormalizeAgentAPIProtocol(e.SubAPIProtocol)
		}
		if !isSub && strings.TrimSpace(e.MainAPIProtocol) != "" {
			return NormalizeAgentAPIProtocol(e.MainAPIProtocol)
		}
	}
	if creds != nil && strings.TrimSpace(creds.APIProtocol) != "" {
		return NormalizeAgentAPIProtocol(creds.APIProtocol)
	}
	return AgentAPIProtocolAnthropicMessages
}

func extractCallerRouterToken(req *http.Request) string {
	if req == nil {
		return ""
	}
	if auth := strings.TrimSpace(req.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			return strings.TrimSpace(auth[7:])
		}
		return auth
	}
	if key := strings.TrimSpace(req.Header.Get("x-api-key")); key != "" {
		return key
	}
	if key := strings.TrimSpace(req.Header.Get("x-goog-api-key")); key != "" {
		return key
	}
	return strings.TrimSpace(req.Header.Get("X-Kubea-Router-Token"))
}

func writeAnthropicJSONError(w http.ResponseWriter, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errType,
			"message": msg,
		},
	})
}

// ServeHTTPProxy 执行多协议 LLM 透传代理、哨兵模型改写、子模型失败回退、步前配额预检与归一化步级记账。
func (r *AgentLLMRouter) ServeHTTPProxy(w http.ResponseWriter, req *http.Request, turnToken, subPath string) {
	entry, ok := r.ValidateToken(turnToken, extractCallerRouterToken(req))
	if !ok {
		writeAnthropicJSONError(w, http.StatusUnauthorized, "authentication_error", "invalid internal llm router token")
		return
	}
	canonPath, pathProto, badStatus, badType, badMsg := classifyLLMRouterEndpoint(req, subPath)
	if badStatus != 0 {
		writeAnthropicJSONError(w, badStatus, badType, badMsg)
		return
	}
	taskID, taskStatus, taskErrType, taskErrMsg := r.validateSubagentTaskIDHeader(req, entry)
	if taskStatus != 0 {
		writeAnthropicJSONError(w, taskStatus, taskErrType, taskErrMsg)
		return
	}
	reqCtx := WithTargetTaskID(req.Context(), taskID)

	rawBody, err := io.ReadAll(io.LimitReader(req.Body, 32*1024*1024))
	if err != nil {
		writeAnthropicJSONError(w, http.StatusBadRequest, "invalid_request_error", "failed to read request body")
		return
	}

	targetCreds, isSub, requestedSub, outPath, outBody, bodyMap := r.resolveTargetAndRewriteModel(entry, pathProto, canonPath, rawBody)
	if targetCreds == nil || strings.TrimSpace(targetCreds.BaseURL) == "" {
		writeAnthropicJSONError(w, http.StatusBadGateway, "api_error", "upstream provider credentials unavailable")
		return
	}
	targetProto := entry.protocolFor(targetCreds, isSub)
	if targetProto != pathProto {
		writeAnthropicJSONError(w, http.StatusNotFound, "not_found_error", "endpoint does not match provider protocol")
		return
	}
	var p3OK bool
	if reqCtx, p3OK = r.prepareP3RequestOrWriteErr(w, reqCtx, req, subPath, entry, targetCreds, isSub, taskID); !p3OK {
		return
	}

	var fallbackFromModel string
	if requestedSub && entry.SubCreds != nil {
		fallbackFromModel = entry.SubCreds.Model
	}
	if exhaustedMsg, st := r.checkPreStepQuota(req.Context(), entry, targetCreds); exhaustedMsg != "" {
		canFallback := isSub && entry.MainCreds != nil && strings.TrimSpace(entry.MainCreds.BaseURL) != "" &&
			entry.MainCreds.ProviderID != targetCreds.ProviderID && entry.protocolFor(entry.MainCreds, false) == pathProto &&
			(st == nil || !isPlatformPermissionDenialReason(st.Reason))
		if canFallback {
			r.emitSubagentFallback(entry, exhaustedMsg)
			targetCreds = entry.MainCreds
			isSub = false
			if pathProto == AgentAPIProtocolGoogleGenerativeAI {
				outPath = rewriteGeminiModelPath(canonPath, entry.MainCreds.Model)
			} else if bodyMap != nil {
				bodyMap["model"] = entry.MainCreds.Model
				if b, merr := json.Marshal(bodyMap); merr == nil {
					outBody = b
				}
			}
			if mainMsg, mainSt := r.checkPreStepQuota(req.Context(), entry, targetCreds); mainMsg != "" {
				r.emitQuotaExhausted(req.Context(), entry, targetCreds.ProviderID, mainMsg, mainSt)
				writeAnthropicJSONError(w, http.StatusTooManyRequests, "rate_limit_error", mainMsg)
				return
			}
		} else if r.tryCrossProtocolQuotaFallback(w, req, entry, targetCreds, taskID, isSub, pathProto, exhaustedMsg, st) {
			return
		} else {
			r.emitQuotaExhausted(req.Context(), entry, targetCreds.ProviderID, exhaustedMsg, st)
			writeAnthropicJSONError(w, http.StatusTooManyRequests, "rate_limit_error", exhaustedMsg)
			return
		}
	}

	resp, usedCreds, usedSub, err := r.forwardWithSubFallback(req, entry, targetCreds, isSub, pathProto, outPath, outBody, bodyMap)
	if r.maybeSignalCrossProtocolUpstreamFallback(w, req, entry, usedSub, pathProto, taskID, resp, err) {
		return
	}
	if err != nil {
		r.markModelRequestFailed(reqCtx, llmRequestIDFromContext(reqCtx))
		var qErr *llmRouterQuotaBlockedError
		if errors.As(err, &qErr) {
			r.emitQuotaExhausted(req.Context(), entry, qErr.ProviderID, qErr.Message, qErr.Status)
			writeAnthropicJSONError(w, http.StatusTooManyRequests, "rate_limit_error", qErr.Message)
			return
		}
		logger.Warn("agent llm-router: 上游请求失败: " + err.Error())
		if errors.Is(err, errAgentSSRFBlocked) {
			writeAnthropicJSONError(w, http.StatusForbidden, "permission_error", err.Error())
			return
		}
		writeAnthropicJSONError(w, http.StatusBadGateway, "api_error", "upstream request failed")
		return
	}
	defer resp.Body.Close()

	copyHTTPHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	fallbackFromSub := requestedSub && !usedSub
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		r.streamSSEAndRecordUsage(reqCtx, w, resp.Body, entry, usedCreds, usedSub, fallbackFromSub, fallbackFromModel, pathProto)
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && strings.Contains(ct, "application/json") {
		// StepStart 必须在写回/Flush 之前登记，defer 覆盖全部退出路径以消除最后一笔费用竞态。
		finishStep, registered := entry.UsageAcc.BeginStep()
		defer finishStep()
		respBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if len(respBytes) > 0 {
			_, _ = w.Write(respBytes)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if rerr == nil {
			r.recordNonStreamJSONUsage(reqCtx, entry, usedCreds, usedSub, fallbackFromSub, fallbackFromModel, pathProto, respBytes, !registered)
		}
		return
	}

	if resp.StatusCode >= 400 {
		r.markModelRequestFailed(reqCtx, llmRequestIDFromContext(reqCtx))
	}
	_, _ = io.Copy(w, resp.Body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *AgentLLMRouter) resolveTargetAndRewriteModel(entry *LLMRouteEntry, pathProto, canonPath string, rawBody []byte) (*AgentCredentials, bool, bool, string, []byte, map[string]any) {
	if pathProto == AgentAPIProtocolGoogleGenerativeAI {
		rest := strings.TrimPrefix(canonPath, "/v1beta/models/")
		rawModel := rest
		if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			rawModel = rest[:idx]
		}
		rawModel = strings.TrimSpace(rawModel)
		requestedSub := rawModel == LLMRouterSubSentinel
		target, isSub := selectRouteTarget(entry, rawModel)
		return target, isSub, requestedSub, rewriteGeminiModelPath(canonPath, target.Model), rawBody, nil
	}
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return entry.MainCreds, false, false, canonPath, rawBody, nil
	}
	var bodyMap map[string]any
	if err := json.Unmarshal(rawBody, &bodyMap); err != nil {
		return entry.MainCreds, false, false, canonPath, rawBody, nil
	}
	rawModel, _ := bodyMap["model"].(string)
	trimmedModel := strings.TrimSpace(rawModel)
	requestedSub := trimmedModel == LLMRouterSubSentinel
	target, isSub := selectRouteTarget(entry, trimmedModel)
	bodyMap["model"] = target.Model
	if pathProto == AgentAPIProtocolOpenAICompletions {
		ensureOpenAIStreamIncludeUsage(bodyMap)
	}
	rewritten, err := json.Marshal(bodyMap)
	if err != nil {
		return target, isSub, requestedSub, canonPath, rawBody, bodyMap
	}
	return target, isSub, requestedSub, canonPath, rewritten, bodyMap
}

func selectRouteTarget(entry *LLMRouteEntry, rawModel string) (*AgentCredentials, bool) {
	if rawModel == LLMRouterSubSentinel && !entry.subagentFailed.Load() && entry.SubCreds != nil && strings.TrimSpace(entry.SubCreds.Model) != "" && strings.TrimSpace(entry.SubCreds.BaseURL) != "" {
		return entry.SubCreds, true
	}
	return entry.MainCreds, false
}

type llmRouterQuotaBlockedError struct {
	ProviderID string
	Message    string
	Status     *UserQuotaStatus
}

func (e *llmRouterQuotaBlockedError) Error() string { return e.Message }

func shouldBlockPreStepQuota(entry *LLMRouteEntry, st *UserQuotaStatus) bool {
	if st == nil || st.Unlimited {
		return false
	}
	if !st.Allowed {
		switch st.Reason {
		case "provider_disabled", "provider_private", "not_shared_with_user", "share_disabled_for_user", "personal_provider_forbidden", "model_not_shared":
			return true
		}
		if st.PoolExhausted && (st.PoolQuotaMode != store.AgentQuotaModeTurns || st.PoolUsed > st.PoolLimit) {
			return true
		}
		userBlocked := st.Limit > 0 && !st.UserAllowed && (st.QuotaMode != store.AgentQuotaModeTurns || st.Used > st.Limit)
		if userBlocked {
			return true
		}
		poolTurnsOK := st.PoolExhausted && st.PoolQuotaMode == store.AgentQuotaModeTurns && st.PoolLimit > 0 && st.PoolUsed <= st.PoolLimit
		userTurnsOK := st.QuotaMode == store.AgentQuotaModeTurns && st.Limit > 0 && st.Used <= st.Limit
		if entry != nil && entry.TurnID != "" && (userTurnsOK || poolTurnsOK) {
			return false
		}
		return true
	}
	if st.Limit > 0 && st.QuotaMode != store.AgentQuotaModeTurns && st.Used >= st.Limit-1e-9 {
		return true
	}
	return false
}

func quotaReservationID(turnID, primaryProviderID, providerID string) string {
	if turnID != "" && primaryProviderID != "" && providerID != primaryProviderID {
		return turnID + ":sub"
	}
	return turnID
}

func (e *LLMRouteEntry) reservationID(providerID string) string {
	if e.MainCreds == nil {
		return e.TurnID
	}
	return quotaReservationID(e.TurnID, strings.TrimSpace(e.MainCreds.ProviderID), providerID)
}

func (r *AgentLLMRouter) checkPreStepQuota(ctx context.Context, entry *LLMRouteEntry, creds *AgentCredentials) (string, *UserQuotaStatus) {
	if r.quota == nil || entry == nil || creds == nil {
		return "", nil
	}
	uid := strings.TrimSpace(entry.UserID)
	pid := strings.TrimSpace(creds.ProviderID)
	if uid == "" || pid == "" {
		return "", nil
	}
	reservationID := entry.reservationID(pid)
	if entry.isProviderExhausted(pid) {
		st, _ := r.quota.GetUserQuotaStatusExcludingTurn(ctx, pid, uid, reservationID)
		return "当前供应商配额已在回合执行过程中耗尽，请切换模型或联系管理员调整配额", st
	}
	st, err := r.quota.GetUserQuotaStatusExcludingTurn(ctx, pid, uid, reservationID)
	if err != nil || st == nil {
		return "配额状态校验失败，已停止继续调用模型", nil
	}
	if shouldBlockPreStepQuota(entry, st) {
		entry.markProviderExhausted(pid)
		reason := st.Reason
		if reason == "" {
			reason = "quota_exceeded"
		}
		return "配额不足（" + reason + "），已停止继续调用模型", st
	}
	return "", nil
}

func (r *AgentLLMRouter) emitSubagentFallback(entry *LLMRouteEntry, reason string) {
	if entry == nil || entry.MainCreds == nil {
		return
	}
	if !entry.subFallbackLogged.CompareAndSwap(false, true) {
		return
	}
	logger.Warn("agent llm-router: " + reason)
	if entry.Emit != nil {
		if raw, merr := json.Marshal(map[string]any{
			"subagent_status":   "fallback",
			"subagent_model":    entry.MainCreds.Model,
			"subagent_provider": entry.MainCreds.ProviderID,
			"reason":            reason,
		}); merr == nil {
			entry.Emit("subagent_fallback", raw)
		}
	}
}

func buildQuotaAlertPayload(entry *LLMRouteEntry, providerID, msg string, st *UserQuotaStatus) map[string]any {
	payload := map[string]any{
		"provider_id": providerID,
		"code":        "quota_exhausted",
		"message":     msg,
	}
	if entry != nil {
		if entry.SessionID != "" {
			payload["session_id"] = entry.SessionID
		}
		if entry.TurnID != "" {
			payload["turn_id"] = entry.TurnID
		}
	}
	if st != nil {
		payload["reason"] = st.Reason
		payload["quota_mode"] = st.QuotaMode
		payload["quota_limit"] = st.Limit
		payload["quota_used"] = st.Used
		payload["remaining"] = st.Remaining
		payload["percent_used"] = st.PercentUsed
		payload["currency"] = st.Currency
		payload["reset_at"] = st.ResetAt
		payload["pool_limit"] = st.PoolLimit
		payload["pool_used"] = st.PoolUsed
		if st.PoolExhausted {
			payload["quota_scope"] = "pool"
		} else {
			payload["quota_scope"] = "user"
		}
	}
	return payload
}

func (r *AgentLLMRouter) emitQuotaExhausted(ctx context.Context, entry *LLMRouteEntry, providerID, msg string, st *UserQuotaStatus) {
	payload := buildQuotaAlertPayload(entry, providerID, msg, st)
	if entry.Emit != nil {
		if raw, err := json.Marshal(payload); err == nil {
			entry.Emit("quota_exhausted", raw)
		}
	}
	if r.userEvents != nil && strings.TrimSpace(entry.UserID) != "" {
		r.userEvents.PublishQuotaAlert(ctx, entry.UserID, payload)
	}
}

func isSubagentFallbackStatus(status int) bool {
	return status == http.StatusUnauthorized ||
		status == http.StatusForbidden ||
		status == http.StatusNotFound ||
		status == http.StatusTooManyRequests ||
		status >= 500
}

func (r *AgentLLMRouter) forwardWithSubFallback(
	inReq *http.Request,
	entry *LLMRouteEntry,
	creds *AgentCredentials,
	isSub bool,
	pathProto string,
	subPath string,
	outBody []byte,
	bodyMap map[string]any,
) (*http.Response, *AgentCredentials, bool, error) {
	resp, err := r.doUpstreamRequest(inReq, creds, pathProto, subPath, outBody)
	if !isSub || entry.MainCreds == nil || strings.TrimSpace(entry.MainCreds.BaseURL) == "" || entry.protocolFor(entry.MainCreds, false) != pathProto {
		return resp, creds, isSub, err
	}
	needFallback := err != nil || (resp != nil && isSubagentFallbackStatus(resp.StatusCode))
	if !needFallback {
		return resp, creds, isSub, err
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
		_ = resp.Body.Close()
	}

	entry.subagentFailed.Store(true)
	fallbackPath := subPath
	fallbackBody := outBody
	if pathProto == AgentAPIProtocolGoogleGenerativeAI {
		fallbackPath = rewriteGeminiModelPath(subPath, entry.MainCreds.Model)
	} else if bodyMap != nil {
		bodyMap["model"] = entry.MainCreds.Model
		if b, merr := json.Marshal(bodyMap); merr == nil {
			fallbackBody = b
		}
	}
	reason := fmt.Sprintf("子模型调用异常（HTTP %d），已自动回退主模型 %s", status, entry.MainCreds.Model)
	if err != nil {
		reason = fmt.Sprintf("子模型调用失败（%v），已自动回退主模型 %s", err, entry.MainCreds.Model)
	}
	r.emitSubagentFallback(entry, reason)
	if mainMsg, mainSt := r.checkPreStepQuota(inReq.Context(), entry, entry.MainCreds); mainMsg != "" {
		return nil, entry.MainCreds, false, &llmRouterQuotaBlockedError{
			ProviderID: entry.MainCreds.ProviderID,
			Message:    mainMsg,
			Status:     mainSt,
		}
	}

	resp2, err2 := r.doUpstreamRequest(inReq, entry.MainCreds, pathProto, fallbackPath, fallbackBody)
	return resp2, entry.MainCreds, false, err2
}

func (r *AgentLLMRouter) doUpstreamRequest(inReq *http.Request, creds *AgentCredentials, protocol, subPath string, bodyBytes []byte) (*http.Response, error) {
	if err := validateAgentProviderBaseURL(creds.BaseURL); err != nil {
		return nil, fmt.Errorf("%w: %v", errAgentSSRFBlocked, err)
	}
	baseU, err := url.Parse(strings.TrimRight(strings.TrimSpace(creds.BaseURL), "/"))
	if err != nil {
		return nil, err
	}
	p := strings.TrimSpace(subPath)
	if p == "" {
		p = "/"
	} else if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	basePath := strings.TrimRight(baseU.Path, "/")
	if strings.HasSuffix(basePath, "/v1") && strings.HasPrefix(p, "/v1/") {
		basePath = strings.TrimSuffix(basePath, "/v1")
	} else if strings.HasSuffix(basePath, "/v1beta") && strings.HasPrefix(p, "/v1beta/") {
		basePath = strings.TrimSuffix(basePath, "/v1beta")
	}
	baseU.Path = basePath + p
	baseU.RawPath = ""
	if inReq.URL != nil && inReq.URL.RawQuery != "" {
		baseU.RawQuery = inReq.URL.RawQuery
	}
	targetURL := baseU.String()

	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	upReq, err := http.NewRequestWithContext(inReq.Context(), inReq.Method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}

	copyHTTPHeaders(upReq.Header, inReq.Header)
	setLLMUpstreamAuth(upReq.Header, protocol, creds)
	if len(bodyBytes) > 0 {
		upReq.ContentLength = int64(len(bodyBytes))
	}
	return r.httpClientForCreds(creds).Do(upReq)
}

// 路由令牌只能在 Sidecar 与 Go 之间使用，发往上游时按协议替换。
func setLLMUpstreamAuth(header http.Header, protocol string, creds *AgentCredentials) {
	header.Del("Authorization")
	header.Del("x-api-key")
	header.Del("x-goog-api-key")
	header.Del("X-Kubea-Router-Token")
	header.Del(SubagentTaskIDHeader)
	header.Del(LLMRouterRequestIDHeader)
	if creds.APIKey == "" {
		return
	}
	switch {
	case creds.AuthStyle == AgentAuthAuthToken || protocol == AgentAPIProtocolOpenAICompletions || protocol == AgentAPIProtocolOpenAIResponses:
		header.Set("Authorization", "Bearer "+creds.APIKey)
	case protocol == AgentAPIProtocolGoogleGenerativeAI:
		header.Set("x-goog-api-key", creds.APIKey)
	default:
		header.Set("x-api-key", creds.APIKey)
	}
}

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailers":            true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
	"Host":                true,
	"Content-Length":      true,
	"Accept-Encoding":     true,
	"Content-Encoding":    true,
}

func copyHTTPHeaders(dst, src http.Header) {
	for k, vals := range src {
		canon := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[canon] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

type anthropicUsagePayload struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

func (u *anthropicUsagePayload) mergeMax(other anthropicUsagePayload) {
	if other.InputTokens > u.InputTokens {
		u.InputTokens = other.InputTokens
	}
	if other.CacheCreationInputTokens > u.CacheCreationInputTokens {
		u.CacheCreationInputTokens = other.CacheCreationInputTokens
	}
	if other.CacheReadInputTokens > u.CacheReadInputTokens {
		u.CacheReadInputTokens = other.CacheReadInputTokens
	}
	if other.OutputTokens > u.OutputTokens {
		u.OutputTokens = other.OutputTokens
	}
}

func (u anthropicUsagePayload) hasAny() bool {
	return u.InputTokens > 0 || u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 || u.OutputTokens > 0
}

func (r *AgentLLMRouter) streamSSEAndRecordUsage(ctx context.Context, w http.ResponseWriter, body io.Reader, entry *LLMRouteEntry, creds *AgentCredentials, isSub, fallbackFromSub bool, fallbackFromModel, protocol string) {
	// StepStart 必须在任何响应写入/Flush 之前登记，defer 确保全部退出路径释放计数。
	finishStep, registered := entry.UsageAcc.BeginStep()
	defer finishStep()

	flusher, _ := w.(http.Flusher)
	reader := bufio.NewReaderSize(body, 32*1024)

	var eventName, msgID, msgModel string
	var accUsage anthropicUsagePayload
	recorded := false

	flushUsage := func() {
		if recorded || !accUsage.hasAny() {
			return
		}
		recorded = true
		r.recordAndEmitStepUsageWithFallback(ctx, entry, creds, isSub, fallbackFromSub, fallbackFromModel, msgID, msgModel, accUsage, !registered)
	}

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = w.Write(line)
			if flusher != nil {
				flusher.Flush()
			}
			trimmed := strings.TrimSpace(string(line))
			if trimmed == "" {
				if eventName == "message_stop" || eventName == "response.completed" {
					flushUsage()
				}
				eventName = ""
			} else if strings.HasPrefix(trimmed, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") {
				raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if raw == "[DONE]" {
					flushUsage()
				} else if raw != "" {
					id, model, u, term := parseProtocolUsagePacket(protocol, eventName, []byte(raw))
					if id != "" {
						msgID = id
					}
					if model != "" {
						msgModel = model
					}
					accUsage.mergeMax(u)
					if term {
						flushUsage()
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	flushUsage()
}

func (r *AgentLLMRouter) recordNonStreamJSONUsage(ctx context.Context, entry *LLMRouteEntry, creds *AgentCredentials, isSub, fallbackFromSub bool, fallbackFromModel, protocol string, raw []byte, lateAfterClose bool) {
	id, model, usage, _ := parseProtocolUsagePacket(protocol, "", raw)
	if !usage.hasAny() {
		return
	}
	r.recordAndEmitStepUsageWithFallback(ctx, entry, creds, isSub, fallbackFromSub, fallbackFromModel, id, model, usage, lateAfterClose)
}

func (r *AgentLLMRouter) isRouteCredsPriced(creds *AgentCredentials, usedModel string) bool {
	if creds == nil {
		return false
	}
	tpl := strings.TrimSpace(creds.Template)
	var customPricing map[string]AgentModelPrice
	if r.quota != nil && r.quota.providers != nil && strings.TrimSpace(creds.ProviderID) != "" {
		if prov, err := r.quota.providers.Get(strings.TrimSpace(creds.ProviderID)); err == nil && prov != nil {
			tpl = prov.Template
			customPricing = prov.ModelPricing
		}
	}
	pricingModel := selectPricingModelID(tpl, customPricing, creds.Model, usedModel)
	_, ok := ResolveModelPrice(tpl, pricingModel, customPricing)
	return ok
}

func (r *AgentLLMRouter) recordAndEmitStepUsage(ctx context.Context, entry *LLMRouteEntry, creds *AgentCredentials, isSub bool, msgID, msgModel string, u anthropicUsagePayload) {
	r.recordAndEmitStepUsageWithFallback(ctx, entry, creds, isSub, false, "", msgID, msgModel, u, false)
}

// buildBoundedStepID 生成稳定、有界（<=64 字符，适配 agent_usage_ledger.id VARCHAR(64)）且绝不包含 TurnToken 路由凭据的步骤 ID。
func buildBoundedStepID(turnID string, seq int64, rawMsgID string) string {
	tid := strings.TrimSpace(turnID)
	mid := strings.TrimSpace(rawMsgID)
	var canonical string
	switch {
	case mid != "" && tid != "":
		canonical = fmt.Sprintf("%s:%d:%s", tid, seq, mid)
	case mid != "":
		canonical = mid
	case tid != "":
		canonical = fmt.Sprintf("%s:step:%d", tid, seq)
	default:
		canonical = fmt.Sprintf("step:%d", seq)
	}
	if len(canonical) <= 64 {
		return canonical
	}
	sum := sha256.Sum256([]byte(canonical))
	return "stp_" + hex.EncodeToString(sum[:24])
}

func (r *AgentLLMRouter) recordAndEmitStepUsageWithFallback(ctx context.Context, entry *LLMRouteEntry, creds *AgentCredentials, isSub, fallbackFromSub bool, fallbackFromModel, msgID, msgModel string, u anthropicUsagePayload, lateAfterClose bool) {
	if entry == nil || creds == nil {
		return
	}
	seq := entry.stepSeq.Add(1)
	stepID := r.resolveStepIDForUsage(ctx, entry, seq, msgID)
	usedModel := strings.TrimSpace(msgModel)
	if usedModel == "" {
		usedModel = creds.Model
	}
	// 子代理回退主凭据时：计价按实际 usedCreds，角色归属保留 subagent 并显式标记 fallback。
	taskID := targetTaskIDFromContext(ctx)
	roleKind := strings.TrimSpace(entry.RoleKind)
	if isSub || fallbackFromSub || taskID != "" {
		roleKind = "subagent"
	} else if roleKind == "" {
		roleKind = "main"
	}

	var weighted float64
	var costAmt float64
	var costCur string
	var ledgerID string
	var inserted bool
	var writeFailed bool
	priced := r.isRouteCredsPriced(creds, usedModel)
	quotaAttempted := r.quota != nil && strings.TrimSpace(creds.ProviderID) != ""
	if quotaAttempted {
		// 传非可取消的短超时 ctx，保证客户端断开时已完成步仍然入账
		recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		res, err := r.quota.RecordStepUsage(recCtx, StepUsageInput{
			StepID:           stepID,
			ProviderID:       creds.ProviderID,
			CallerUserID:     entry.UserID,
			SessionID:        entry.SessionID,
			TurnID:           entry.TurnID,
			TaskID:           taskID,
			ReservationID:    entry.reservationID(strings.TrimSpace(creds.ProviderID)),
			RoleKind:         roleKind,
			ModelID:          usedModel,
			PricingModelID:   creds.Model,
			InputTokens:      u.InputTokens,
			CacheWriteTokens: u.CacheCreationInputTokens,
			CacheReadTokens:  u.CacheReadInputTokens,
			OutputTokens:     u.OutputTokens,
			StepCount:        1,
			ReconcileTargets: buildLLMRouterReconcileTargets(entry, ctx),
		})
		if err != nil {
			writeFailed = true
			logger.Warn("agent llm-router: 记录步级用量失败: " + err.Error())
		} else if res != nil {
			inserted = res.Inserted
			ledgerID = strings.TrimSpace(res.Ledger.ID)
			if ledgerID == "" {
				ledgerID = stepID
			}
			weighted = res.Ledger.WeightedTokens
			costAmt = res.Ledger.CostAmount
			costCur = res.Ledger.CostCurrency
			if res.QuotaExceeded && res.UserStatus != nil {
				poolBlocked := res.UserStatus.PoolExhausted && res.UserStatus.PoolQuotaMode != store.AgentQuotaModeTurns
				userBlocked := res.UserStatus.Limit > 0 && !res.UserStatus.UserAllowed && res.UserStatus.QuotaMode != store.AgentQuotaModeTurns
				if poolBlocked || userBlocked {
					entry.markProviderExhausted(creds.ProviderID)
					if r.userEvents != nil && strings.TrimSpace(entry.UserID) != "" {
						msg := "当前供应商配额已耗尽，请切换模型或联系管理员调整配额"
						r.userEvents.PublishQuotaAlert(recCtx, entry.UserID, buildQuotaAlertPayload(entry, creds.ProviderID, msg, res.UserStatus))
					}
				}
			}
		}
		entry.UsageAcc.RecordStepResult(TurnStepRecord{
			TurnID:            entry.TurnID,
			LedgerID:          ledgerID,
			StepKey:           stepID,
			ProviderID:        creds.ProviderID,
			ModelID:           usedModel,
			RoleKind:          roleKind,
			SubagentFallback:  fallbackFromSub,
			FallbackFromModel: fallbackFromModel,
			InputTokens:       u.InputTokens,
			CacheReadTokens:   u.CacheReadInputTokens,
			CacheWriteTokens:  u.CacheCreationInputTokens,
			OutputTokens:      u.OutputTokens,
			WeightedTokens:    weighted,
			CostAmount:        costAmt,
			CostCurrency:      costCur,
			Inserted:          inserted,
			Priced:            priced,
			WriteFailed:       writeFailed,
			Late:              lateAfterClose,
		})
	}

	firstSettle := r.settleModelRequestUsage(context.WithoutCancel(ctx), llmRequestIDFromContext(ctx), usedModel, u, costAmt, costCur, priced, writeFailed)
	// 账本启用时严格抑制重复入账（Inserted==false）或重复 request_id 结算的 step_usage 事件，避免前端/无人值守重复累计。
	if entry.Emit != nil && firstSettle && (!quotaAttempted || (inserted && !writeFailed)) {
		payload := map[string]any{
			"turn_id":                     entry.TurnID,
			"step_id":                     stepID,
			"recorded":                    quotaAttempted && inserted,
			"inserted":                    inserted,
			"role_kind":                   roleKind,
			"provider_id":                 creds.ProviderID,
			"model":                       usedModel,
			"input_tokens":                u.InputTokens,
			"cache_read_input_tokens":     u.CacheReadInputTokens,
			"cache_creation_input_tokens": u.CacheCreationInputTokens,
			"output_tokens":               u.OutputTokens,
			"weighted_tokens":             weighted,
			"cost_amount":                 nil,
			"cost_currency":               costCur,
			"cost_usd":                    nil,
			"priced":                      priced,
			"write_failed":                false,
			"step_count":                  1,
		}
		if priced {
			payload["cost_amount"] = costAmt
			payload["cost_usd"] = ConvertCurrency(costAmt, costCur, store.AgentQuotaCurrencyUSD)
		}
		if ledgerID != "" {
			payload["ledger_id"] = ledgerID
		}
		if taskID != "" {
			payload["task_id"] = taskID
		}
		if fallbackFromSub {
			payload["subagent_fallback"] = true
			if fallbackFromModel != "" {
				payload["fallback_from_model"] = fallbackFromModel
			}
		}
		if raw, err := json.Marshal(payload); err == nil {
			entry.Emit("step_usage", raw)
		}
	}
}
