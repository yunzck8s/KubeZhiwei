package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/wonderivan/logger"
)

// SetSubagentTasks 挂载子代理任务服务，用于校验 X-Kubea-Subagent-Task-Id 与活跃回合绑定关系。
func (r *AgentLLMRouter) SetSubagentTasks(tasks *AgentSubagentTaskService) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.subagentTasks = tasks
	r.mu.Unlock()
}

func (r *AgentLLMRouter) validateSubagentTaskIDHeader(req *http.Request, entry *LLMRouteEntry) (string, int, string, string) {
	if req == nil {
		return "", 0, "", ""
	}
	raw := strings.TrimSpace(req.Header.Get(SubagentTaskIDHeader))
	if raw == "" {
		return "", 0, "", ""
	}
	taskID, ok := ValidateSubagentTaskID(raw)
	if !ok {
		return "", http.StatusBadRequest, "invalid_request_error", "invalid X-Kubea-Subagent-Task-Id header"
	}
	r.mu.RLock()
	tasks := r.subagentTasks
	r.mu.RUnlock()
	if tasks != nil && entry != nil {
		if err := tasks.ValidateTaskBoundToTurn(req.Context(), taskID, entry.SessionID, entry.TurnID); err != nil {
			if errors.Is(err, ErrSubagentTaskConflict) {
				return "", http.StatusForbidden, "permission_error", "subagent task does not belong to active turn"
			}
			logger.Warn("agent llm-router: 校验子代理任务归属失败: " + err.Error())
		}
	}
	return taskID, 0, "", ""
}

func isPlatformPermissionDenialReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "provider_disabled", "provider_private", "not_shared_with_user",
		"share_disabled_for_user", "personal_provider_forbidden", "model_not_shared":
		return true
	default:
		return false
	}
}

func canCrossProtocolFallback(entry *LLMRouteEntry, isSub bool, pathProto string) bool {
	return isSub && entry != nil && entry.MainCreds != nil &&
		strings.TrimSpace(entry.MainCreds.BaseURL) != "" &&
		entry.protocolFor(entry.MainCreds, false) != pathProto
}

func isEligibleCrossProtocolUpstreamFailure(resp *http.Response, err error) bool {
	if err != nil {
		if errors.Is(err, errAgentSSRFBlocked) || errors.Is(err, context.Canceled) {
			return false
		}
		return true
	}
	if resp == nil {
		return false
	}
	// 上游供应商返回的 401/403/404 与 429/5xx 均属于供应商侧异常（平台鉴权与 SSRF 已在请求前独立拦截）。
	return isSubagentFallbackStatus(resp.StatusCode)
}

func (r *AgentLLMRouter) writeProtocolMismatchFallback(w http.ResponseWriter, entry *LLMRouteEntry, taskID, reason string) {
	targetProto := entry.protocolFor(entry.MainCreds, false)
	targetModel := ""
	if entry != nil && entry.MainCreds != nil {
		targetModel = entry.MainCreds.Model
	}
	logger.Warn("agent llm-router: protocol_mismatch_fallback: " + reason)
	if entry != nil && entry.Emit != nil {
		ev := map[string]any{
			"subagent_status": "fallback",
			"fallback_type":   ProtocolMismatchFallbackCode,
			"target_protocol": targetProto,
			"subagent_model":  targetModel,
			"reason":          reason,
		}
		if entry.MainCreds != nil {
			ev["subagent_provider"] = entry.MainCreds.ProviderID
		}
		if taskID != "" {
			ev["task_id"] = taskID
		}
		if raw, merr := json.Marshal(ev); merr == nil {
			entry.Emit("subagent_fallback", raw)
		}
	}
	w.Header().Set(LLMFallbackHeader, ProtocolMismatchFallbackCode)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusFailedDependency)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":           ProtocolMismatchFallbackCode,
		"target_protocol": targetProto,
		"target_model":    targetModel,
		"reason":          reason,
	})
}

func (r *AgentLLMRouter) tryCrossProtocolQuotaFallback(
	w http.ResponseWriter,
	req *http.Request,
	entry *LLMRouteEntry,
	targetCreds *AgentCredentials,
	taskID string,
	isSub bool,
	pathProto string,
	exhaustedMsg string,
	st *UserQuotaStatus,
) bool {
	if !canCrossProtocolFallback(entry, isSub, pathProto) {
		return false
	}
	if targetCreds == nil || entry.MainCreds.ProviderID == targetCreds.ProviderID {
		return false
	}
	// 平台级共享/禁用/私密权限拒绝绝不允许通过回退绕过。
	if st != nil && isPlatformPermissionDenialReason(st.Reason) {
		return false
	}
	if mainMsg, mainSt := r.checkPreStepQuota(req.Context(), entry, entry.MainCreds); mainMsg != "" {
		r.emitQuotaExhausted(req.Context(), entry, entry.MainCreds.ProviderID, mainMsg, mainSt)
		writeAnthropicJSONError(w, http.StatusTooManyRequests, "rate_limit_error", mainMsg)
		return true
	}
	reason := fmt.Sprintf("子模型配额不可用（%s），请使用主协议 %s / %s 重试", exhaustedMsg, entry.protocolFor(entry.MainCreds, false), entry.MainCreds.Model)
	r.writeProtocolMismatchFallback(w, entry, taskID, reason)
	return true
}

func (r *AgentLLMRouter) maybeSignalCrossProtocolUpstreamFallback(
	w http.ResponseWriter,
	req *http.Request,
	entry *LLMRouteEntry,
	isSub bool,
	pathProto string,
	taskID string,
	resp *http.Response,
	err error,
) bool {
	if !canCrossProtocolFallback(entry, isSub, pathProto) {
		return false
	}
	if !isEligibleCrossProtocolUpstreamFailure(resp, err) {
		return false
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
		_ = resp.Body.Close()
	}
	if mainMsg, mainSt := r.checkPreStepQuota(req.Context(), entry, entry.MainCreds); mainMsg != "" {
		r.emitQuotaExhausted(req.Context(), entry, entry.MainCreds.ProviderID, mainMsg, mainSt)
		writeAnthropicJSONError(w, http.StatusTooManyRequests, "rate_limit_error", mainMsg)
		return true
	}
	reason := fmt.Sprintf("子模型跨协议调用异常（HTTP %d），请使用主协议 %s / %s 重试", status, entry.protocolFor(entry.MainCreds, false), entry.MainCreds.Model)
	if err != nil {
		reason = fmt.Sprintf("子模型跨协议调用失败（%v），请使用主协议 %s / %s 重试", err, entry.protocolFor(entry.MainCreds, false), entry.MainCreds.Model)
	}
	r.writeProtocolMismatchFallback(w, entry, taskID, reason)
	return true
}
