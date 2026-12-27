package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func (s *AgentService) sessionMemorySummary(ctx context.Context, sess *AgentSession, principal *store.Principal, req AgentSessionCommandRequest) (*AgentSessionCommandResponse, error) {
	uid, _ := principalUserAndActor(principal)
	if uid == "" || uid != sess.OwnerUserID || s.MemoryInbox == nil || s.MemoryV2 == nil {
		return nil, errors.New("仅会话本人可读取已启用的个人记忆")
	}
	policy, err := s.MemoryInbox.SessionPolicy(ctx, uid, sess.ID, nil, 0)
	if err != nil || policy.Disabled || IsSystemSession(sess) {
		return nil, errors.New("当前会话未启用个人记忆")
	}
	memories, err := s.MemoryV2.ListPersonalMemoriesV4(ctx, uid, "", "all")
	if err != nil {
		return nil, err
	}
	active, conflicts := 0, 0
	for _, m := range memories {
		if store.PersonalMemoryUsable(m, time.Now()) {
			active++
		} else if m.Status == "contested" {
			conflicts++
		}
	}
	return &AgentSessionCommandResponse{SessionID: sess.ID, Command: "/memory", RequestID: strings.TrimSpace(req.RequestID), HandledBy: "go",
		Summary: fmt.Sprintf("生效记忆 %d 条，待核对 %d 条", active, conflicts), Data: map[string]any{"personal_count": active, "contested_count": conflicts, "source": "bff"}}, nil
}

// Idle commands only get a short-lived model route when required.
func (s *AgentService) prepareCommandContext(ctx context.Context, sess *AgentSession, principal *store.Principal, cmd string, body map[string]any) (func(), error) {
	var sc SidecarSettings
	if s.SidecarSettings != nil {
		sc = s.SidecarSettings.Get()
	}
	body["plugin_snapshot"] = s.buildChatPluginSnapshot(ctx, sc)
	var cmdScope *AgentExecutionScope
	if strings.TrimSpace(sess.Kind) != "" {
		cmdScope = BuildSystemAgentExecutionScope(sess.Kind, sess.SourceCluster, false, false)
	} else if principal != nil {
		cmdScope = BuildAgentExecutionScope(principal, sess.SourceCluster)
	} else {
		cmdScope = buildNonHAExecutionScope(nil, sess)
	}
	cmdScope.SessionID = sess.ID
	t := s.resolveTurnMemory(ctx, &AgentChatRequest{ExecutionScope: cmdScope}, sess, cmdScope.UserID)
	t.apply(cmdScope)
	if cmdScope.UserID == "" {
		cmdScope.UserID = sess.OwnerUserID
	}
	if cmdScope.HostExecTier0Policy == "" {
		cmdScope.HostExecTier0Policy = sc.EffectiveHostExecTier0Policy()
	}
	body["execution_scope"] = cmdScope
	if secret := AgentMCPScopeSigningSecret(s); secret != "" {
		if tok, serr := SignAgentMCPScopeToken(secret, cmdScope); serr == nil {
			body["mcp_scope_token"] = tok
		}
	}
	if cmd == "/context" {
		// Report the last active window even when the provider has since been disabled.
		window := sess.LastContextWindow
		meta := map[string]any{"model": sess.ModelID}
		if s.Providers != nil && sess.ProviderID != "" {
			if provider, err := s.Providers.Get(sess.ProviderID); err == nil {
				meta["api_protocol"] = NormalizeAgentAPIProtocol(provider.APIProtocol)
				if model := provider.FindModel(sess.ModelID); model != nil && window <= 0 {
					window = model.ContextWindow
				}
			}
		}
		if window > 0 {
			meta["context_window"] = window
		}
		body["model_info"] = meta
	}
	if cmd != "/compact" && cmd != "/review" {
		return func() {}, nil
	}
	uid, _ := principalUserAndActor(principal)
	if uid == "" || uid != sess.OwnerUserID || s.Providers == nil || s.LLMRouter == nil {
		return nil, errors.New("当前会话无可用模型路由")
	}
	creds, _, _, err := s.Providers.ResolveChatForUser(uid, AgentModelRef{ProviderID: sess.ProviderID, ModelID: sess.ModelID}, AgentModelRef{})
	if err != nil {
		return nil, err
	}
	if creds == nil || creds.ProviderID == "shell" {
		return nil, errors.New("当前会话未绑定可用模型")
	}
	tid := uuid.NewString()
	acc := NewTurnUsageAccumulator()
	if s.Quota != nil {
		if _, err = s.Quota.PreCheckAndReserve(ctx, ReserveQuotaRequest{ProviderID: creds.ProviderID, UserID: uid, TurnID: tid}); err != nil {
			return nil, err
		}
		acc.onMissingCost = s.Quota.trackMissingCost(sess.ID, tid)
	}
	release := func() {
		if s.Quota != nil {
			_ = s.Quota.ReleaseReservation(context.WithoutCancel(ctx), creds.ProviderID, uid, tid)
		}
	}
	attachChatUsageReconcilers(acc, ctx, s.Sessions, sess.ID, tid)
	token, auth, err := s.LLMRouter.RegisterTurn(&LLMRouteEntry{
		SessionID: sess.ID, TurnID: tid, UserID: uid, RoleKind: "main", MainCreds: creds, SubCreds: creds, UsageAcc: acc,
		SessionCommand: cmd,
	})
	if err != nil {
		release()
		return nil, err
	}
	body["credentials"] = sidecarCredential{APIProtocol: NormalizeAgentAPIProtocol(creds.APIProtocol), Model: creds.Model, ContextWindow: creds.ContextWindow}
	body["llm_router_url"] = s.buildLLMRouterURL(token)
	body["llm_router_token"] = auth
	return func() {
		s.LLMRouter.UnregisterTurn(token)
		settleAndReconcileTerminalUsage(acc, nil, "", true)
		release()
	}, nil
}

func (s *AgentService) forwardSessionCommandToSidecar(ctx context.Context, sess *AgentSession, principal *store.Principal, cmd string, req AgentSessionCommandRequest) (any, string, error) {
	if s == nil || s.cfg == nil || strings.TrimSpace(s.cfg.SidecarURL) == "" {
		return nil, "", errors.New("sidecar 未配置")
	}
	targetURL := ""
	if Turns != nil {
		if active := Turns.ActiveTurnID(sess.ID); active != "" {
			targetURL = Turns.OwnerSidecarURLForTurn(sess.ID, active)
		}
	}
	base, err := ValidateSidecarTargetURL(targetURL, s.cfg.SidecarURL)
	if err != nil {
		return nil, "", err
	}
	leaf, branched, err := s.SessionTree.BranchHead(ctx, sess.ID)
	if err != nil {
		return nil, "", err
	}
	body := map[string]any{
		"user_id":              sess.OwnerUserID,
		"sdk_session_id":       sess.SdkSessionID,
		"workspace_id":         sess.WorkspaceID,
		"active_leaf_entry_id": leaf,
		"branched":             branched,
		"command":              cmd,
		"args":                 strings.TrimSpace(req.Args),
		"request_id":           strings.TrimSpace(req.RequestID),
	}
	cleanup, err := s.prepareCommandContext(ctx, sess, principal, cmd, body)
	if err != nil {
		return nil, "", err
	}
	defer cleanup()
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	timeout := 15 * time.Second
	if cmd == "/compact" || cmd == "/review" {
		// Leave time for the verifier to persist its result within the 30s route TTL.
		timeout = 28 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpoint := base + "/session/" + url.PathEscape(sess.ID) + "/command"
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(s.cfg.SidecarToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode >= 300 {
		return nil, "", newSidecarHTTPError(resp.StatusCode, raw)
	}
	var parsed struct {
		Summary string `json:"summary"`
		Data    any    `json:"data"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return map[string]any{"raw": string(raw)}, "命令执行完成", nil
	}
	if parsed.Data == nil {
		var generic any
		_ = json.Unmarshal(raw, &generic)
		return generic, parsed.Summary, nil
	}
	return parsed.Data, parsed.Summary, nil
}
