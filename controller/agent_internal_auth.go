package controller

import (
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// verifiedInternalScope 承载经服务端 HMAC 验签与实时 IAM 解析后的 Sidecar 内部回调身份。
type verifiedInternalScope struct {
	Scope         *service.AgentExecutionScope
	Principal     *store.Principal
	UserID        string
	Actor         string
	ActorType     string
	ViaAgent      bool
	SessionID     string
	TurnID        string
	ToolUseID     string
	ClientIP      string
	TargetCluster string
}

// verifyInternalMCPScope 校验 Sidecar 内部回调携带的 X-Kubea-MCP-Scope HMAC 签名与实时 IAM 主体状态。
// 当 requireScope=true 或 HA/IAM 启用时缺失令牌将 fail-closed 返回 HTTP 403。
func (a *agentCtl) verifyInternalMCPScope(ctx *gin.Context, requireScope bool) (*verifiedInternalScope, bool) {
	scopeTok := strings.TrimSpace(ctx.GetHeader("X-Kubea-MCP-Scope"))
	if scopeTok == "" {
		if requireScope {
			RespondForbidden(ctx, "missing X-Kubea-MCP-Scope")
			return nil, false
		}
		if rt := service.GetHARuntime(); rt != nil && rt.IAM != nil {
			RespondForbidden(ctx, "missing X-Kubea-MCP-Scope")
			return nil, false
		}
		return nil, true
	}

	verified, err := service.VerifyAgentMCPScopeToken(service.AgentMCPScopeSigningSecret(service.Agent), scopeTok)
	if err != nil || verified == nil {
		RespondForbidden(ctx, "invalid or expired X-Kubea-MCP-Scope")
		return nil, false
	}

	res := &verifiedInternalScope{
		Scope:         verified,
		ViaAgent:      true,
		SessionID:     strings.TrimSpace(verified.SessionID),
		TurnID:        strings.TrimSpace(verified.TurnID),
		ToolUseID:     strings.TrimSpace(ctx.GetHeader("X-Kubea-Tool-Use-Id")),
		ClientIP:      strings.TrimSpace(verified.ClientIP),
		TargetCluster: strings.TrimSpace(verified.TargetCluster),
	}
	if res.ClientIP == "" {
		res.ClientIP = ctx.ClientIP()
	}

	sysKind := strings.TrimSpace(verified.SystemKind)
	if sysKind != "" {
		res.UserID = strings.TrimSpace(verified.UserID)
		if res.UserID == "" {
			res.UserID = "system:" + sysKind
		}
		res.Actor = strings.TrimSpace(verified.Actor)
		if res.Actor == "" {
			res.Actor = "system:" + sysKind
		}
		res.ActorType = service.AuditActorTypeSystem
		return res, true
	}

	uid := strings.TrimSpace(verified.UserID)
	if rt := service.GetHARuntime(); rt != nil && rt.IAM != nil {
		if uid == "" {
			RespondForbidden(ctx, "X-Kubea-MCP-Scope missing user_id")
			return nil, false
		}
		liveP, perr := service.ResolvePrincipalCached(ctx.Request.Context(), uid)
		if perr != nil || liveP == nil {
			RespondForbidden(ctx, "无法验证用户实时权限，请重新发起对话")
			return nil, false
		}
		if st := strings.TrimSpace(liveP.User.Status); st != "" && st != store.UserStatusActive {
			RespondForbidden(ctx, "当前账号已被禁用或锁定")
			return nil, false
		}
		if liveP.User.MustChangePassword {
			RespondForbidden(ctx, "当前账号需先完成密码重置")
			return nil, false
		}
		if !liveP.HasAnyAgentChatPerm() {
			RespondForbidden(ctx, "当前账号缺少 AI 诊断对话权限: agent.chat")
			return nil, false
		}
		res.Principal = liveP
		res.UserID = strings.TrimSpace(liveP.User.ID)
		res.Actor = strings.TrimSpace(liveP.User.Username)
		if res.Actor == "" {
			res.Actor = strings.TrimSpace(liveP.User.DisplayName)
		}
		if res.Actor == "" {
			res.Actor = res.UserID
		}
	} else {
		res.UserID = uid
		res.Actor = strings.TrimSpace(verified.Actor)
		if res.Actor == "" {
			res.Actor = uid
		}
	}
	res.ActorType = service.AuditActorTypeHumanViaAI
	return res, true
}

// handleInternalAudit 处理 POST /api/agent/internal/audit：验签 X-Kubea-MCP-Scope 并覆盖自报身份，绝不采信请求体中的 user_id/actor。
func (a *agentCtl) handleInternalAudit(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	entry := new(service.AgentAuditEntry)
	if err := ctx.ShouldBindJSON(entry); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}

	// 永远忽略请求体自报的身份，强制由签名作用域或服务端会话表回填
	entry.UserID = ""
	entry.Actor = ""
	entry.ActorType = ""
	entry.ViaAgent = true

	if strings.TrimSpace(ctx.GetHeader("X-Kubea-MCP-Scope")) != "" {
		verified, ok := a.verifyInternalMCPScope(ctx, true)
		if !ok {
			return
		}
		entry.UserID = verified.UserID
		entry.Actor = verified.Actor
		entry.ActorType = verified.ActorType
		entry.ViaAgent = true
		if verified.SessionID != "" {
			entry.SessionID = verified.SessionID
		}
		if verified.TurnID != "" {
			entry.TurnID = verified.TurnID
		}
		if verified.ToolUseID != "" && strings.TrimSpace(entry.ToolUseID) == "" {
			entry.ToolUseID = verified.ToolUseID
		}
		if verified.ClientIP != "" && strings.TrimSpace(entry.SourceIP) == "" {
			entry.SourceIP = verified.ClientIP
		}
		if verified.TargetCluster != "" && strings.TrimSpace(entry.Cluster) == "" {
			entry.Cluster = verified.TargetCluster
		}
	} else {
		// R0 滚动兼容：按 session_id 回查服务端会话表确定真实归属人
		service.EnrichAgentAuditEntry(service.Agent.Sessions, entry)
		if strings.TrimSpace(entry.Actor) == "" {
			entry.Actor = "service:unattributed"
			entry.ActorType = service.AuditActorTypeService
		}
	}

	if service.Agent.Audit != nil {
		service.Agent.Audit.Append(*entry)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": nil})
}

// resolveInternalSessionEntriesUserID 校验可选 X-Kubea-MCP-Scope 并确保内部会话条目访问的 user_id 与签名作用域一致。
func (a *agentCtl) resolveInternalSessionEntriesUserID(ctx *gin.Context, reqUserID string) (string, bool) {
	if strings.TrimSpace(ctx.GetHeader("X-Kubea-MCP-Scope")) == "" {
		return strings.TrimSpace(reqUserID), true
	}
	verified, ok := a.verifyInternalMCPScope(ctx, true)
	if !ok {
		return "", false
	}
	cleanReq := strings.TrimSpace(reqUserID)
	if cleanReq != "" && verified.UserID != "" && cleanReq != verified.UserID {
		RespondForbidden(ctx, "会话条目 user_id 与签名作用域不匹配")
		return "", false
	}
	if verified.UserID != "" {
		return verified.UserID, true
	}
	return cleanReq, true
}

// enforceChatRequestScopeV2 为交互式 Chat 请求应用 v2 作用域（ClientIP、权限模式天花板与 ! 直通 Shell 门禁）。
func (a *agentCtl) enforceChatRequestScopeV2(ctx *gin.Context, req *service.AgentChatRequest) bool {
	if err := service.EnforceChatScopeV2AndPermissionCeiling(middle.GetPrincipal(ctx), req, ctx.ClientIP()); err != nil {
		RespondForbidden(ctx, err.Error())
		return false
	}
	return true
}

func recordInternalGatewayPlatformAudit(verified *verifiedInternalScope, method, path, action, kind, toolName, targetName string, status int, startedAt time.Time) {
	actor := "service:unattributed"
	actorType := service.AuditActorTypeService
	userID := ""
	sessionID := ""
	turnID := ""
	toolUseID := ""
	clientIP := ""
	cluster := ""
	viaAgent := true
	if verified != nil {
		userID = verified.UserID
		if verified.Actor != "" {
			actor = verified.Actor
		} else if verified.UserID != "" {
			actor = verified.UserID
		}
		if verified.ActorType != "" {
			actorType = verified.ActorType
		}
		sessionID = verified.SessionID
		turnID = verified.TurnID
		toolUseID = verified.ToolUseID
		clientIP = verified.ClientIP
		cluster = verified.TargetCluster
		viaAgent = verified.ViaAgent
	}
	entry := service.PlatformAuditEntry{
		Ts:         time.Now().UTC().Format(time.RFC3339),
		UserID:     userID,
		Actor:      actor,
		ActorType:  actorType,
		ViaAgent:   viaAgent,
		SessionID:  sessionID,
		TurnID:     turnID,
		ToolUseID:  toolUseID,
		ToolName:   strings.TrimSpace(toolName),
		ClientIP:   clientIP,
		Method:     method,
		Path:       path,
		Action:     action,
		Cluster:    cluster,
		Kind:       kind,
		Name:       strings.TrimSpace(targetName),
		Status:     status,
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
	if service.PlatformAudit != nil {
		service.PlatformAudit.Append(entry)
		return
	}
	service.AppendPlatformAuditAsync(entry)
}
