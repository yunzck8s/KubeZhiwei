package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

const (
	defaultTurnLeaseRenewInterval = turnActiveTTL / 3
	maxConfirmReasonBytes         = 512
	secretOOBToolName             = "k8s_prepare_secret_update"
	secretOOBMCPToolName          = "mcp__kubea__k8s_prepare_secret_update"
	askUserQuestionToolName       = "AskUserQuestion"
	secretOOBSafeReasonAllow      = "secret_oob_approved"
	secretOOBSafeReasonDeny       = "secret_oob_denied"
)

// PendingConfirmMeta 记录挂起 tool_use_id 的可信工具身份与目标元数据（供入口与 owner 双重校验）。
type PendingConfirmMeta struct {
	ToolName      string `json:"tool_name,omitempty"`
	Cluster       string `json:"cluster,omitempty"`
	Namespace     string `json:"namespace,omitempty"`
	SecretName    string `json:"secret_name,omitempty"`
	HostID        string `json:"host_id,omitempty"`
	CommandSHA256 string `json:"command_sha256,omitempty"`
	CommandTier   int    `json:"command_tier,omitempty"`
	SSHUser       string `json:"ssh_user,omitempty"`
	ExtServerID   string `json:"ext_server_id,omitempty"`
	ExtToolName   string `json:"ext_tool_name,omitempty"`
	ExtArgsSHA256 string `json:"ext_args_sha256,omitempty"`
}

// hostExecConfirmPrincipalResolver 可在单测中注入主体解析器（生产默认走 ResolvePrincipalCached）。
var hostExecConfirmPrincipalResolver func(ctx context.Context, userID string) (*store.Principal, error)

// IsHostExecTool 判断工具名是否为宿主机命令执行 MCP 工具。
func IsHostExecTool(toolName string) bool {
	return stripMCPToolPrefix(toolName) == "host_exec"
}

type targetActorUserIDKey struct{}

// WithTargetActorUserID 在 context 中附带已认证操作者 user_id，供 owner 侧确认复核使用。
func WithTargetActorUserID(ctx context.Context, userID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		return context.WithValue(ctx, targetActorUserIDKey{}, uid)
	}
	return ctx
}

func targetActorUserIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(targetActorUserIDKey{}).(string)
	return strings.TrimSpace(v)
}

var (
	turnActiveRenewScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
if KEYS[5] and KEYS[5] ~= "" and ARGV[4] and tonumber(ARGV[4]) and tonumber(ARGV[4]) > 0 then
	local curGen = tonumber(redis.call("GET", KEYS[5]) or "0") or 0
	if curGen > tonumber(ARGV[4]) then
		return -1
	end
end
redis.call("PEXPIRE", KEYS[1], tonumber(ARGV[2]))
redis.call("PEXPIRE", KEYS[2], tonumber(ARGV[3]))
redis.call("PEXPIRE", KEYS[6], tonumber(ARGV[3]))
if KEYS[4] then redis.call("PEXPIRE", KEYS[4], tonumber(ARGV[3])) end
if KEYS[3] and KEYS[3] ~= "" then
	redis.call("PEXPIRE", KEYS[3], tonumber(ARGV[3]))
end
return 1
`)

	turnMetaUpdateIfOwnedScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
redis.call("SET", KEYS[2], ARGV[2], "PX", tonumber(ARGV[3]))
if KEYS[3] then redis.call("SET", KEYS[3], ARGV[4], "PX", tonumber(ARGV[3])) end
return 1
`)

	turnFinishIfOwnedScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
if KEYS[4] and KEYS[4] ~= "" and ARGV[5] and tonumber(ARGV[5]) and tonumber(ARGV[5]) > 0 then
	local curGen = tonumber(redis.call("GET", KEYS[4]) or "0") or 0
	if curGen > tonumber(ARGV[5]) then
		return 0
	end
end
redis.call("SET", KEYS[2], ARGV[2], "PX", tonumber(ARGV[3]))
redis.call("SET", KEYS[5], ARGV[6], "PX", tonumber(ARGV[3]))
if ARGV[4] ~= "" then
	redis.call("RPUSH", KEYS[3], ARGV[4])
end
if KEYS[3] and KEYS[3] ~= "" then
	redis.call("PEXPIRE", KEYS[3], tonumber(ARGV[3]))
end
redis.call("DEL", KEYS[1])
return 1
`)

	turnRekeyIfOwnedScript = redis.NewScript(`
local cur = redis.call("GET", KEYS[1])
if (cur and cur ~= ARGV[1]) or (KEYS[4] and redis.call("EXISTS", KEYS[4]) == 1) then
	return 0
end
local gen = 1
if KEYS[5] then
	gen = redis.call("INCR", KEYS[5])
	redis.call("PEXPIRE", KEYS[5], 86400000)
end
redis.call("SET", KEYS[1], ARGV[1], "PX", tonumber(ARGV[2]))
redis.call("SET", KEYS[2], ARGV[3], "PX", tonumber(ARGV[4]))
redis.call("SET", KEYS[6], ARGV[7], "PX", tonumber(ARGV[4]))
if ARGV[6] == "1" then
	redis.call("DEL", KEYS[3])
	for i = 8, #ARGV do
		redis.call("RPUSH", KEYS[3], ARGV[i])
	end
end
redis.call("PEXPIRE", KEYS[3], tonumber(ARGV[5]))
return gen
`)
)

// ConfirmValidationError 描述工具确认阶段的客户端/状态错误，供 HTTP 层精确映射 400/403/404/409 而非统一 502。
type ConfirmValidationError struct {
	Status int
	Code   string
	Msg    string
	Err    error
}

func (e *ConfirmValidationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Msg
}

func (e *ConfirmValidationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func newConfirmErr(status int, code, msg string) *ConfirmValidationError {
	return &ConfirmValidationError{Status: status, Code: code, Msg: msg}
}

// ConfirmErrorHTTPStatus 提取确认错误对应的 HTTP 状态码（未知/传输错误返回 0）。
func ConfirmErrorHTTPStatus(err error) (status int, code string, ok bool) {
	if err == nil {
		return 0, "", false
	}
	var ce *ConfirmValidationError
	if errors.As(err, &ce) && ce != nil && ce.Status > 0 {
		return ce.Status, ce.Code, true
	}
	if errors.Is(err, ErrTurnIDRequired) {
		return http.StatusBadRequest, "turn_id_required", true
	}
	if errors.Is(err, ErrK8sOpsForbidden) || IsForbiddenError(err) {
		return http.StatusForbidden, "forbidden", true
	}
	if errors.Is(err, ErrK8sOpsNotFound) || errors.Is(err, store.ErrNotFound) {
		return http.StatusNotFound, "not_found", true
	}
	if errors.Is(err, store.ErrStaleLeaseGeneration) {
		return http.StatusConflict, "stale_generation", true
	}
	if errors.Is(err, store.ErrStepPayloadConflict) {
		return http.StatusConflict, "step_payload_conflict", true
	}
	if errors.Is(err, ErrK8sOpsConflict) {
		return http.StatusConflict, "conflict", true
	}
	if errors.Is(err, ErrK8sOpsBadRequest) || errors.Is(err, store.ErrValidation) {
		return http.StatusBadRequest, "bad_request", true
	}
	if s, c, found := SidecarStatusCode(err); found {
		return s, c, true
	}
	return 0, "", false
}

// IsSecretOOBTool 判断工具名是否为带外 Secret 变更工具。
func IsSecretOOBTool(toolName string) bool {
	n := strings.TrimSpace(toolName)
	return n == secretOOBToolName || n == secretOOBMCPToolName
}

// IsAskUserQuestionTool 判断工具名是否为交互式提问工具。
func IsAskUserQuestionTool(toolName string) bool {
	return strings.TrimSpace(toolName) == askUserQuestionToolName
}

func clonePendingToolNames(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func restorePendingToolNames(meta redisTurnMeta) map[string]string {
	out := make(map[string]string, len(meta.PendingToolNames)+len(meta.PendingTools))
	for _, id := range meta.PendingTools {
		if id != "" {
			out[id] = ""
		}
	}
	for id, name := range meta.PendingToolNames {
		if id != "" {
			out[id] = name
		}
	}
	return out
}

func clonePendingToolMeta(src map[string]PendingConfirmMeta) map[string]PendingConfirmMeta {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]PendingConfirmMeta, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func restorePendingToolMeta(meta redisTurnMeta) map[string]PendingConfirmMeta {
	out := make(map[string]PendingConfirmMeta, len(meta.PendingToolMeta)+len(meta.PendingToolNames)+len(meta.PendingTools))
	for _, id := range meta.PendingTools {
		if id != "" {
			out[id] = PendingConfirmMeta{}
		}
	}
	for id, name := range meta.PendingToolNames {
		if id != "" {
			pm := out[id]
			pm.ToolName = name
			out[id] = pm
		}
	}
	for id, pm := range meta.PendingToolMeta {
		if id != "" {
			cur := out[id]
			if pm.ToolName != "" {
				cur.ToolName = pm.ToolName
			}
			if pm.Cluster != "" {
				cur.Cluster = pm.Cluster
			}
			if pm.Namespace != "" {
				cur.Namespace = pm.Namespace
			}
			if pm.SecretName != "" {
				cur.SecretName = pm.SecretName
			}
			if pm.HostID != "" {
				cur.HostID = pm.HostID
			}
			if pm.CommandSHA256 != "" {
				cur.CommandSHA256 = pm.CommandSHA256
			}
			if pm.CommandTier > 0 {
				cur.CommandTier = pm.CommandTier
			}
			if pm.SSHUser != "" {
				cur.SSHUser = pm.SSHUser
			}
			if pm.ExtServerID != "" {
				cur.ExtServerID = pm.ExtServerID
			}
			if pm.ExtToolName != "" {
				cur.ExtToolName = pm.ExtToolName
			}
			if pm.ExtArgsSHA256 != "" {
				cur.ExtArgsSHA256 = pm.ExtArgsSHA256
			}
			out[id] = cur
		}
	}
	return out
}

func pendingCountFromMeta(meta redisTurnMeta) int {
	if len(meta.PendingToolNames) == 0 && len(meta.PendingToolMeta) == 0 {
		return len(meta.PendingTools)
	}
	seen := make(map[string]struct{}, len(meta.PendingTools)+len(meta.PendingToolNames)+len(meta.PendingToolMeta))
	for _, id := range meta.PendingTools {
		if id != "" {
			seen[id] = struct{}{}
		}
	}
	for id := range meta.PendingToolNames {
		if id != "" {
			seen[id] = struct{}{}
		}
	}
	for id := range meta.PendingToolMeta {
		if id != "" {
			seen[id] = struct{}{}
		}
	}
	return len(seen)
}

func extractPendingConfirmMeta(data json.RawMessage) PendingConfirmMeta {
	var d struct {
		Name       string `json:"name"`
		ToolName   string `json:"tool_name"`
		Cluster    string `json:"cluster"`
		Namespace  string `json:"namespace"`
		SecretName string `json:"secret_name"`
		Input      struct {
			Cluster    string `json:"cluster"`
			Namespace  string `json:"namespace"`
			Name       string `json:"name"`
			SecretName string `json:"secret_name"`
		} `json:"input"`
	}
	if json.Unmarshal(data, &d) != nil {
		return PendingConfirmMeta{}
	}
	return PendingConfirmMeta{
		ToolName:   firstNonEmptyTrimmed(d.Name, d.ToolName),
		Cluster:    firstNonEmptyTrimmed(d.Input.Cluster, d.Cluster),
		Namespace:  firstNonEmptyTrimmed(d.Input.Namespace, d.Namespace),
		SecretName: firstNonEmptyTrimmed(d.Input.SecretName, d.Input.Name, d.SecretName),
	}
}

func parsePendingToolEvent(event string, data json.RawMessage) (string, PendingConfirmMeta, bool) {
	if event != "tool_confirm_request" && event != "tool_confirm_resolved" && event != "tool_permission_denied" {
		return "", PendingConfirmMeta{}, false
	}
	var d struct {
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(data, &d) != nil || d.ToolUseID == "" {
		return "", PendingConfirmMeta{}, false
	}
	if event != "tool_confirm_request" {
		return d.ToolUseID, PendingConfirmMeta{}, true
	}
	return d.ToolUseID, extractPendingConfirmMeta(data), true
}

func extractConfirmToolName(data json.RawMessage) string {
	return extractPendingConfirmMeta(data).ToolName
}

// isInteractiveWriteMCPTool 判断是否为交互式写工具（需校验活跃回合租约与归属）。
func isInteractiveWriteMCPTool(toolName string) bool {
	clean := stripMCPToolPrefix(toolName)
	if isInteractiveK8sWriteMCPTool(clean) {
		return true
	}
	return clean == "host_exec" || clean == "send_wecom_notification"
}

func verifyInteractiveWriteTurnLease(ctx context.Context, scope *AgentExecutionScope, toolName string) error {
	if scope == nil || strings.TrimSpace(scope.SystemKind) != "" || !isInteractiveWriteMCPTool(toolName) {
		return nil
	}
	sid := strings.TrimSpace(scope.SessionID)
	tid := strings.TrimSpace(scope.TurnID)
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		if sid == "" || tid == "" || Turns == nil {
			return newTurnIDRequiredErr("HA 模式下交互式写工具要求有效的 session_id 与 turn_id")
		}
	}
	if sid != "" && tid != "" && Turns != nil {
		return Turns.VerifyActiveTurnOwnership(ctx, sid, tid)
	}
	return nil
}

// ResolveAuthoritativeTurnCluster 统一解析并授权 AI 回合/OOB Secret/MCP 工具的目标集群。
func ResolveAuthoritativeTurnCluster(scope *AgentExecutionScope, p *store.Principal, explicitCluster, sessionCluster string) (string, error) {
	isSuper := false
	isSystem := scope != nil && strings.TrimSpace(scope.SystemKind) != ""
	if p != nil && !isSystem {
		isSuper = p.IsSuperAdmin || p.Breakglass
	} else if scope != nil && !isSystem {
		isSuper = scope.IsSuperAdmin
	}

	stripAlias := func(raw string) string {
		cl := normalizeExplicitCluster(raw)
		if cl == "" {
			return ""
		}
		if scope != nil {
			if shouldTreatDefaultClusterAlias(scope, cl, isSuper) {
				return ""
			}
			return cl
		}
		if strings.EqualFold(cl, "default") && !isRegisteredMCPCluster(cl) {
			return ""
		}
		return cl
	}

	checkAuthorized := func(cl string) error {
		if cl == "" || isSuper {
			return nil
		}
		if scope != nil {
			if !scopeAllowsExplicitCluster(scope, p, cl, isSuper) {
				return formatUnauthorizedMCPClusterErr(scope, cl)
			}
			return nil
		}
		if p != nil && !HasExplicitClusterAgentChatPerm(p, cl) {
			return fmt.Errorf("%w: 缺少目标集群 %s 的 agent.chat 权限", ErrK8sOpsForbidden, cl)
		}
		return nil
	}

	if explicit := stripAlias(explicitCluster); explicit != "" {
		if err := checkAuthorized(explicit); err != nil {
			return "", err
		}
		return explicit, nil
	}
	if scope != nil {
		if target := stripAlias(scope.TargetCluster); target != "" {
			if !isSuper && !isSystem && p != nil && !principalHasAgentChatInCluster(p, target) {
				return "", fmt.Errorf("%w: 缺少目标集群 %s 的 AI 对话权限", ErrK8sOpsForbidden, target)
			}
			return target, nil
		}
		if len(scope.AllowedClusters) == 1 && scope.AllowedClusters[0] != "*" {
			if sole := stripAlias(scope.AllowedClusters[0]); sole != "" {
				if !isSuper && !isSystem && p != nil && !principalHasAgentChatInCluster(p, sole) {
					return "", fmt.Errorf("%w: 缺少目标集群 %s 的 AI 对话权限", ErrK8sOpsForbidden, sole)
				}
				return sole, nil
			}
		}
	}
	if sessCl := stripAlias(sessionCluster); sessCl != "" {
		if err := checkAuthorized(sessCl); err != nil {
			return "", err
		}
		return sessCl, nil
	}
	if p != nil && !isSystem {
		if def := resolveDefaultAuthorizedCluster(p); def != "" {
			return def, nil
		}
		if scope != nil && !isSuper && len(scope.AllowedClusters) > 1 {
			return "", errors.New("参数缺失: 当前账户跨多集群授权且未绑定会话目标集群，请显式指定 cluster")
		}
		return "", nil
	}
	def := NormalizeClusterForRBAC("")
	if def != "" && (isSuper || isSystem || scope == nil || scopeAllowsExplicitCluster(scope, p, def, isSuper)) {
		return def, nil
	}
	if !isSuper && !isSystem && scope != nil && len(scope.AllowedClusters) > 1 {
		return "", errors.New("参数缺失: 当前账户跨多集群授权且未绑定会话目标集群，请显式指定 cluster")
	}
	return def, nil
}

// LookupPendingTool 查询活跃回合中指定 tool_use_id 对应的回合 ID 与工具名（深拷贝快照）。
func (b *agentTurnBroker) LookupPendingTool(sessionID, toolUseID string) (turnID, toolName string, found, hasActiveTurn bool) {
	var meta PendingConfirmMeta
	turnID, meta, _, found, hasActiveTurn = b.LookupPendingToolMeta(sessionID, toolUseID)
	return turnID, meta.ToolName, found, hasActiveTurn
}

// LookupPendingToolMeta 查询活跃回合中指定 tool_use_id 的回合 ID、可信工具元数据与操作者用户 ID（actor_user_id 优先，回落 owner_user_id）。
func (b *agentTurnBroker) LookupPendingToolMeta(sessionID, toolUseID string) (turnID string, meta PendingConfirmMeta, actorUserID string, found, hasActiveTurn bool) {
	return b.lookupPendingToolMetaCtx(context.Background(), sessionID, toolUseID, "")
}

// LookupActivePendingForTurn 按权威 activeKey + meta 原子校验并查询指定回合的挂起工具元数据。
func (b *agentTurnBroker) LookupActivePendingForTurn(ctx context.Context, sessionID, expectedTurnID, toolUseID string) (PendingConfirmMeta, string, error) {
	if b == nil {
		return PendingConfirmMeta{}, "", newConfirmErr(http.StatusConflict, "turn_broker_unavailable", "回合代理未初始化")
	}
	sid := strings.TrimSpace(sessionID)
	expTurn := strings.TrimSpace(expectedTurnID)
	tuID := strings.TrimSpace(toolUseID)
	if sid == "" || expTurn == "" {
		return PendingConfirmMeta{}, "", newTurnIDRequiredErr("session_id 与 turn_id 不能为空")
	}
	if ctx != nil && ctx.Err() != nil {
		return PendingConfirmMeta{}, "", fmt.Errorf("%w: 请求已取消或超时", ErrK8sOpsConflict)
	}
	activeTurnID, meta, actorUserID, found, hasActiveTurn := b.lookupPendingToolMetaCtx(ctx, sid, tuID, expTurn)
	if !hasActiveTurn || strings.TrimSpace(activeTurnID) == "" || activeTurnID != expTurn {
		return PendingConfirmMeta{}, "", fmt.Errorf("%w: 对应回合已结束、停止或失租", ErrK8sOpsConflict)
	}
	if !found {
		return PendingConfirmMeta{}, actorUserID, fmt.Errorf("%w: 未找到对应的待确认工具调用", ErrK8sOpsConflict)
	}
	return meta, actorUserID, nil
}

func (b *agentTurnBroker) lookupPendingToolMetaCtx(ctx context.Context, sessionID, toolUseID, expectedTurnID string) (turnID string, meta PendingConfirmMeta, actorUserID string, found, hasActiveTurn bool) {
	if b == nil || strings.TrimSpace(sessionID) == "" {
		return "", PendingConfirmMeta{}, "", false, false
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(toolUseID)
	expTurn := strings.TrimSpace(expectedTurnID)
	b.mu.Lock()
	local := b.turns[sid]
	b.mu.Unlock()
	var inactiveLocalTurnID string
	if local != nil {
		local.mu.Lock()
		inactive := local.isInactiveLocked()
		localTID := strings.TrimSpace(local.turnID)
		if !inactive {
			turnID = localTID
			actorUserID = firstNonEmptyTrimmed(local.actorUserID, local.ownerUserID)
			hasActiveTurn = true
			if tid != "" {
				if pm, ok := local.pendingMeta[tid]; ok {
					meta = pm
					found = true
				}
				if name, ok := local.pending[tid]; ok {
					found = true
					if meta.ToolName == "" {
						meta.ToolName = name
					}
				}
			}
			local.mu.Unlock()
			if !b.hasRemoteAuthority() {
				return turnID, meta, actorUserID, found, hasActiveTurn
			}
		} else {
			inactiveLocalTurnID = localTID
			local.mu.Unlock()
		}
	}
	if rmeta, _, ok, err := b.loadActiveRemoteTurnMetaChecked(ctx, sid, expTurn); err == nil && ok && rmeta != nil {
		// 严禁陈旧远端 meta 复活本地已停止/停止中/失租的同一回合
		if inactiveLocalTurnID != "" && rmeta.TurnID == inactiveLocalTurnID {
			return "", PendingConfirmMeta{}, "", false, false
		}
		pending := restorePendingToolMeta(*rmeta)
		if tid != "" {
			meta, found = pending[tid]
		}
		return rmeta.TurnID, meta, firstNonEmptyTrimmed(rmeta.ActorUserID, rmeta.OwnerUserID), found, true
	}
	return "", PendingConfirmMeta{}, "", false, false
}

// ValidateConfirmForTurn 在进入 Valkey 中继、owner 分发及转发 Sidecar 前严格校验活跃回合、归属主体、挂起工具身份与 OOB 票据。
func (b *agentTurnBroker) ValidateConfirmForTurn(
	ctx context.Context,
	actorUserID, sessionID, expectedTurnID, toolUseID, decision, reason string,
	answers map[string]string,
) (sanitizedReason string, filteredAnswers map[string]string, activeTurnID string, err error) {
	sanitizedReason = sanitizeControlText(reason, maxConfirmReasonBytes)
	sid := strings.TrimSpace(sessionID)
	tuID := strings.TrimSpace(toolUseID)
	expTurn := strings.TrimSpace(expectedTurnID)
	actor := strings.TrimSpace(actorUserID)
	if expTurn == "" {
		return "", nil, "", newTurnIDRequiredErr("确认请求必须提供有效的 turn_id")
	}

	var meta PendingConfirmMeta
	var ownerUserID string
	var found, hasActiveTurn bool
	if b != nil {
		activeTurnID, meta, ownerUserID, found, hasActiveTurn = b.LookupPendingToolMeta(sid, tuID)
	}
	if !hasActiveTurn || strings.TrimSpace(activeTurnID) == "" {
		return "", nil, "", newConfirmErr(http.StatusConflict, "confirm_no_active_turn", "当前会话没有活跃回合")
	}
	if activeTurnID != expTurn {
		return "", nil, activeTurnID, newConfirmErr(http.StatusConflict, "turn_mismatch", "确认请求对应的回合已过期")
	}
	if !found {
		return "", nil, activeTurnID, newConfirmErr(http.StatusConflict, "confirm_not_pending", "未找到对应的待确认工具调用")
	}
	if ownerUserID != "" && (actor == "" || actor != ownerUserID) {
		return "", nil, activeTurnID, newConfirmErr(http.StatusForbidden, "confirm_actor_mismatch", "当前用户无权确认该回合的工具调用")
	}
	toolName := strings.TrimSpace(meta.ToolName)
	if toolName == "" {
		return "", nil, activeTurnID, newConfirmErr(http.StatusConflict, "confirm_tool_unknown", "待确认工具身份未知，已拒绝放行")
	}

	// Secret OOB 确认原因固定替换为安全常量，杜绝敏感文本进入 Valkey / Sidecar / SSE / 审计。
	if IsSecretOOBTool(toolName) {
		safeReason := secretOOBSafeReasonAllow
		if decision == "deny" {
			return secretOOBSafeReasonDeny, nil, activeTurnID, nil
		}
		if len(answers) == 0 {
			return "", nil, activeTurnID, newConfirmErr(http.StatusBadRequest, "missing_ticket_id", "Secret 变更审批缺少 ticket_id")
		}
		if len(answers) != 1 {
			return "", nil, activeTurnID, newConfirmErr(http.StatusBadRequest, "invalid_confirm_answers", "Secret 变更审批仅允许提交 ticket_id 字段")
		}
		ticketID, ok := answers["ticket_id"]
		ticketID = strings.TrimSpace(ticketID)
		if !ok || ticketID == "" {
			return "", nil, activeTurnID, newConfirmErr(http.StatusBadRequest, "invalid_ticket_id", "Secret 变更审批 ticket_id 无效")
		}
		if AgentSecretOOB == nil {
			return "", nil, activeTurnID, newConfirmErr(http.StatusServiceUnavailable, "oob_unavailable", "带外 Secret 存储未初始化")
		}
		effCluster := strings.TrimSpace(meta.Cluster)
		if effCluster == "" && b != nil {
			effCluster = b.resolveTurnDefaultCluster(sid, activeTurnID)
		}
		if _, verr := AgentSecretOOB.VerifyCommittedReceipt(ctx, ticketID, actor, sid, activeTurnID, tuID, effCluster, meta.Namespace, meta.SecretName); verr != nil {
			if errors.Is(verr, ErrK8sOpsForbidden) {
				return "", nil, activeTurnID, newConfirmErr(http.StatusForbidden, "oob_ticket_forbidden", verr.Error())
			}
			return "", nil, activeTurnID, newConfirmErr(http.StatusBadRequest, "oob_ticket_invalid", verr.Error())
		}
		return safeReason, map[string]string{"ticket_id": ticketID}, activeTurnID, nil
	}

	if decision == "deny" {
		return sanitizedReason, nil, activeTurnID, nil
	}

	if IsAskUserQuestionTool(toolName) {
		if answers == nil {
			return sanitizedReason, nil, activeTurnID, nil
		}
		cp := make(map[string]string, len(answers))
		for k, v := range answers {
			cp[k] = v
		}
		return sanitizedReason, cp, activeTurnID, nil
	}

	if len(answers) > 0 {
		return "", nil, activeTurnID, newConfirmErr(http.StatusBadRequest, "unexpected_confirm_answers", "该工具不接受 answers 参数")
	}
	if IsHostExecTool(toolName) {
		if err := validateHostExecConfirmMeta(ctx, actor, decision, meta); err != nil {
			return "", nil, activeTurnID, err
		}
	}
	if IsExternalMCPTool(toolName) {
		if err := validateExtMCPConfirmMeta(decision, meta); err != nil {
			return "", nil, activeTurnID, err
		}
	}
	return sanitizedReason, nil, activeTurnID, nil
}

func sanitizeControlText(raw string, maxBytes int) string {
	var b strings.Builder
	for _, r := range raw {
		if r == '\r' || r == '\n' || (r >= 0 && r < 0x20) || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
		if maxBytes > 0 && b.Len() >= maxBytes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// startLeaseRenewer 在 HA Redis 启用期间对活跃回合执行条件续租（仅当 key 值等于本 turnID 才续期），
// 覆盖长审批/长工具/子代理静默等待；一旦发现租约被抢占或丢失则立即取消回合执行。
func (t *LiveTurn) startLeaseRenewer(cancelTurn context.CancelFunc) {
	if t == nil || t.remote {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return
	}
	interval := t.leaseRenewInterval
	if interval <= 0 {
		interval = defaultTurnLeaseRenewInterval
	}
	t.mu.Lock()
	if t.leaseStopCh == nil {
		t.leaseStopCh = make(chan struct{})
	}
	if cancelTurn != nil {
		t.cancelTurnFn = cancelTurn
	}
	stopCh := t.leaseStopCh
	t.mu.Unlock()

	if t.broker != nil {
		t.broker.wg.Add(1)
	}
	go func() {
		if t.broker != nil {
			defer t.broker.wg.Done()
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var brokerCloseCh <-chan struct{}
		if t.broker != nil {
			brokerCloseCh = t.broker.closeCh
		}
		lastOK := time.Now()
		for {
			select {
			case <-stopCh:
				return
			case <-brokerCloseCh:
				t.mu.Lock()
				sid, tid := t.sessionID, t.turnID
				t.mu.Unlock()
				clearLocalTurnLeaseGen(sid, tid)
				return
			case <-ticker.C:
				t.mu.Lock()
				sid := t.sessionID
				tid := t.turnID
				done := t.done
				t.mu.Unlock()
				if done {
					return
				}
				if sid == "" || tid == "" {
					lastOK = time.Now()
					continue
				}
				ok, lost, superseded := t.renewLeaseOnceDetailed(sid, tid)
				if ok {
					lastOK = time.Now()
					continue
				}
				if superseded {
					t.triggerGenerationSuperseded()
					return
				}
				if lost || time.Since(lastOK) >= turnActiveTTL {
					t.triggerLeaseLost()
					return
				}
			}
		}
	}()
}

func (t *LiveTurn) renewLeaseOnce(sessionID, turnID string) (renewed, lost bool) {
	renewed, lost, superseded := t.renewLeaseOnceDetailed(sessionID, turnID)
	return renewed, lost || superseded
}

func (t *LiveTurn) renewLeaseOnceDetailed(sessionID, turnID string) (renewed, lost, superseded bool) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true, false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnRedisOpTimeout)
	defer cancel()
	res, err := turnActiveRenewScript.Run(
		ctx,
		rt.Redis.Client(),
		[]string{
			store.RedisKeyAgentTurnActive(sessionID),
			store.RedisKeyAgentTurnMeta(sessionID),
			turnEventsRedisKey(sessionID, turnID),
			store.RedisKeyAgentTurnSecretWrites(sessionID, turnID),
			store.RedisKeyAgentTurnLeaseGen(sessionID),
			store.RedisKeyAgentTurnMetaV3(sessionID),
		},
		turnID,
		strconv.FormatInt(turnActiveTTL.Milliseconds(), 10),
		strconv.FormatInt(turnRetain.Milliseconds(), 10),
		strconv.FormatInt(getLocalTurnLeaseGen(sessionID, turnID), 10),
	).Int64()
	if err != nil {
		return false, false, false
	}
	if res == -1 {
		return false, false, true
	}
	if res != 1 {
		return false, true, false
	}
	return true, false, false
}

func (t *LiveTurn) stopLeaseRenewer() {
	if t == nil {
		return
	}
	t.leaseStopOnce.Do(func() {
		t.mu.Lock()
		ch := t.leaseStopCh
		t.mu.Unlock()
		if ch != nil {
			close(ch)
		}
	})
}

// LeaseLost 返回本回合是否因丢失 HA 所有权租约而被终止。
func (t *LiveTurn) LeaseLost() bool {
	if t == nil {
		return false
	}
	return t.leaseLost.Load()
}

// triggerGenerationSuperseded 在同回合被更高 lease_generation 新属主接管时静默让出本地所有权：
// 立即停止本副本写入/续租并取消本地上下文，绝不调用 stopUpstream 误杀新属主正在运行的 Sidecar 回合。
func (t *LiveTurn) triggerGenerationSuperseded() {
	if t == nil {
		return
	}
	t.leaseLost.Store(true)
	t.stopLeaseRenewer()
	t.onLeaseLostOnce.Do(func() {
		t.mu.Lock()
		sid, tid, cancelFn := t.sessionID, t.turnID, t.cancelTurnFn
		t.mu.Unlock()
		clearLocalTurnLeaseGen(sid, tid)
		if cancelFn != nil {
			cancelFn()
		}
		if t.broker != nil && sid != "" {
			t.broker.mu.Lock()
			if t.broker.turns[sid] == t {
				delete(t.broker.turns, sid)
			}
			t.broker.mu.Unlock()
		}
	})
}

func (b *agentTurnBroker) dispatchCtrlCommand(cmd redisCtrlCommand) error {
	if cmd.LeaseGeneration > 0 && strings.TrimSpace(cmd.SessionID) != "" && strings.TrimSpace(cmd.TurnID) != "" {
		if err := VerifyTurnLeaseGeneration(context.Background(), cmd.SessionID, cmd.TurnID, cmd.LeaseGeneration); err != nil {
			return newConfirmErr(http.StatusConflict, "stale_generation", "控制指令携带过期租约代次，已拒绝执行")
		}
	}
	switch cmd.Kind {
	case "stop_turn":
		if strings.TrimSpace(cmd.TurnID) == "" {
			return newTurnIDRequiredErr("停止中继缺少权威 turn_id，已拒绝执行")
		}
		return b.stopLocal(cmd.SessionID, cmd.TurnID)
	case "confirm_tool":
		if b.confirmRemote == nil {
			return errString("确认处理器未注册")
		}
		if strings.TrimSpace(cmd.TurnID) == "" {
			return newTurnIDRequiredErr("确认中继缺少权威 turn_id，已拒绝执行")
		}
		ctx, cancel := context.WithTimeout(WithTargetActorUserID(WithTargetTurnID(context.Background(), cmd.TurnID), cmd.ActorUserID), defaultSidecarConfirmTimeout)
		defer cancel()
		cleanReason, filteredAnswers, activeTurnID, verr := b.ValidateConfirmForTurn(ctx, cmd.ActorUserID, cmd.SessionID, cmd.TurnID, cmd.ToolUseID, cmd.Decision, cmd.Reason, cmd.Answers)
		if verr != nil {
			return verr
		}
		return b.confirmRemote(WithTargetTurnID(ctx, activeTurnID), cmd.SessionID, cmd.ToolUseID, cmd.Decision, cleanReason, filteredAnswers)
	case "steer_turn":
		if b.steerRemote == nil {
			return errString("steer 处理器未注册")
		}
		if strings.TrimSpace(cmd.TurnID) == "" {
			return newTurnIDRequiredErr("插话中继缺少权威 turn_id，已拒绝执行")
		}
		if activeTurnID, _, _, has := b.LookupPendingTool(cmd.SessionID, ""); !has || activeTurnID == "" || activeTurnID != cmd.TurnID {
			return newConfirmErr(http.StatusConflict, "turn_mismatch", "插话请求对应的回合已过期")
		}
		ctx, cancel := context.WithTimeout(WithTargetTaskID(WithTargetTurnID(context.Background(), cmd.TurnID), cmd.TargetTaskID), turnCtrlRelayTimeout)
		defer cancel()
		if err := b.verifySteerActor(cmd.SessionID, cmd.TurnID, cmd.ActorUserID); err != nil {
			return err
		}
		return b.steerRemote(WithTargetActorUserID(ctx, cmd.ActorUserID), cmd.SessionID, cmd.Message, cmd.Mode)
	case "schedule_cancel":
		schedCancelMu.RLock()
		fn := schedCancelHandler
		schedCancelMu.RUnlock()
		if fn == nil {
			return errString("定时任务取消处理器未注册")
		}
		return fn(cmd.RunID)
	case publishTurnEventCommand, publishMemoryEventCommand:
		if cmd.Kind != turnEventCommand(cmd.Event) {
			return errString("事件与中继命令版本不匹配")
		}
		if strings.TrimSpace(cmd.TurnID) == "" {
			return errString("回合 ID 不能为空")
		}
		if strings.TrimSpace(cmd.Event) == "" {
			return errString("事件名不能为空")
		}
		if !b.publishLocalEvent(cmd.SessionID, cmd.TurnID, cmd.Event, cmd.EventData) {
			return errString("目标回合不存在或已结束")
		}
		return nil
	default:
		return errString("未知控制指令: " + cmd.Kind)
	}
}
