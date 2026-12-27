package controller

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// ListPlugins 获取内置插件目录与生效态：GET /api/agent/plugins
func (a *agentCtl) ListPlugins(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.PluginSettings == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "插件设置服务未初始化", "data": nil})
		return
	}
	resp, err := service.Agent.PluginSettings.ListPlugins(ctx.Request.Context())
	if err != nil {
		logger.Error("获取插件列表失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "获取插件列表失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取插件列表成功", "data": resp})
}

// UpdatePlugin 更新内置插件启停与非密配置（CAS 乐观锁）：PUT /api/agent/plugins/:id
func (a *agentCtl) UpdatePlugin(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.PluginSettings == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "插件设置服务未初始化", "data": nil})
		return
	}
	pluginID := strings.TrimSpace(ctx.Param("id"))
	if pluginID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "插件 ID 不能为空", "data": nil})
		return
	}
	var req service.AgentPluginUpdateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	actor := ""
	if p := middle.GetPrincipal(ctx); p != nil {
		actor = strings.TrimSpace(p.User.Username)
		if actor == "" {
			actor = strings.TrimSpace(p.User.ID)
		}
	}
	updated, err := service.Agent.PluginSettings.UpdatePlugin(ctx.Request.Context(), pluginID, req, actor)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrPluginNotFound):
			ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrPluginRevisionConflict):
			ctx.JSON(http.StatusConflict, gin.H{"error": "plugin_revision_conflict", "msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrPluginLocked):
			ctx.JSON(http.StatusConflict, gin.H{"error": "plugin_locked", "msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrPluginValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		default:
			logger.Error("更新插件配置失败 plugin=" + pluginID + ": " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "保存插件配置失败", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "插件配置已保存", "data": updated})
}

// GetCapabilities 获取当前用户与目标集群的 AI 能力投影（无需先创建会话）：GET /api/agent/capabilities?cluster=
func (a *agentCtl) GetCapabilities(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	targetCluster := strings.TrimSpace(ctx.Query("cluster"))
	sess := &service.AgentSession{ID: "default", SourceCluster: targetCluster}
	caps, err := service.Agent.SessionCapabilitiesForPrincipal(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), targetCluster)
	if err != nil {
		logger.Error("获取 AI 能力失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "获取 AI 能力失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 AI 能力成功", "data": caps})
}

// GetSessionCapabilities 获取会话已授权斜杠命令、用户可见插件与当前用户 RBAC 能力投影：GET /api/agent/sessions/:id/capabilities?cluster=
func (a *agentCtl) GetSessionCapabilities(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	targetCluster := strings.TrimSpace(ctx.Query("cluster"))
	var sess *service.AgentSession
	if sessionID == "default" || sessionID == "new" || sessionID == "_default" {
		sess = &service.AgentSession{ID: sessionID, SourceCluster: targetCluster}
	} else {
		var ok bool
		sess, ok = RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID)
		if !ok {
			return
		}
	}
	caps, err := service.Agent.SessionCapabilitiesForPrincipal(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), targetCluster)
	if err != nil {
		logger.Error("获取会话能力失败 session=" + sessionID + ": " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "获取会话能力失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话能力成功", "data": caps})
}

// ExecuteSessionCommand 执行或转发会话斜杠命令：POST /api/agent/sessions/:id/commands
func (a *agentCtl) ExecuteSessionCommand(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	var req service.AgentSessionCommandRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	resp, err := service.Agent.ExecuteSessionCommand(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), req)
	if err != nil {
		if errors.Is(err, service.ErrPluginValidation) {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		if status, code, ok := service.SidecarStatusCode(err); ok {
			ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
			return
		}
		logger.Error("执行会话命令失败 session=" + sessionID + ": " + err.Error())
		ctx.JSON(http.StatusBadGateway, gin.H{"msg": "执行会话命令失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "命令执行完成", "data": resp})
}

// InternalPutArtifact sidecar → Go 受管归档写入：POST /api/agent/internal/artifacts
func (a *agentCtl) InternalPutArtifact(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.Artifacts == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "归档服务未初始化", "data": nil})
		return
	}
	verified, ok := a.verifyInternalMCPScope(ctx, false)
	if !ok {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, service.MaxAgentArtifactSingleBytes+(1<<20))
	var req service.ArtifactPutRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "归档内容超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	if verified != nil {
		reqSID := strings.TrimSpace(req.SessionID)
		if verified.SessionID != "" && reqSID != "" && reqSID != verified.SessionID {
			RespondForbidden(ctx, "归档 session_id 与签名作用域不匹配")
			return
		}
		if reqSID == "" && verified.SessionID != "" {
			req.SessionID = verified.SessionID
		}
		reqOwner := strings.TrimSpace(req.OwnerUserID)
		if verified.UserID != "" && reqOwner != "" && reqOwner != verified.UserID {
			RespondForbidden(ctx, "归档 owner_user_id 与签名作用域不匹配")
			return
		}
		if verified.UserID != "" {
			req.OwnerUserID = verified.UserID
		}
		if verified.TurnID != "" && strings.TrimSpace(req.TurnID) == "" {
			req.TurnID = verified.TurnID
		}
	}
	resp, err := service.Agent.Artifacts.PutArtifact(ctx.Request.Context(), req)
	if err != nil {
		writeArtifactError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "归档成功", "data": resp})
}

// RecallSessionArchive 公共受限归档读取：POST /api/agent/sessions/:id/archives/recall
func (a *agentCtl) RecallSessionArchive(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Artifacts == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "归档服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID); !ok {
		return
	}
	var req service.ArtifactRecallRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	resp, err := service.Agent.Artifacts.RecallArtifactForPrincipal(ctx.Request.Context(), sessionID, middle.GetPrincipal(ctx), req)
	if err != nil {
		writeArtifactError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "读取归档成功", "data": resp})
}

// InternalRecallArtifact sidecar/MCP 受限归档读取：POST /api/agent/internal/artifacts/recall
// 校验 SIDECAR_TOKEN Bearer + X-Kubea-MCP-Scope HMAC 签名 + 实时 IAM 源工具权限。
func (a *agentCtl) InternalRecallArtifact(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.Artifacts == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "归档服务未初始化", "data": nil})
		return
	}
	var scope *service.AgentExecutionScope
	if scopeTok := strings.TrimSpace(ctx.GetHeader("X-Kubea-MCP-Scope")); scopeTok != "" {
		verified, err := service.VerifyAgentMCPScopeToken(service.AgentMCPScopeSigningSecret(service.Agent), scopeTok)
		if err != nil {
			RespondForbidden(ctx, "invalid or expired X-Kubea-MCP-Scope")
			return
		}
		scope = verified
	} else if rt := service.GetHARuntime(); rt != nil && rt.IAM != nil {
		RespondForbidden(ctx, "missing X-Kubea-MCP-Scope")
		return
	}
	var req service.ArtifactRecallRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	resp, err := service.Agent.Artifacts.RecallArtifactForScope(ctx.Request.Context(), scope, req)
	if err != nil {
		writeArtifactError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "读取归档成功", "data": resp})
}

func writeArtifactError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrArtifactStorageUnavailable):
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": service.ErrArtifactStorageUnavailable.Error(), "data": nil})
	case errors.Is(err, context.DeadlineExceeded):
		ctx.JSON(http.StatusGatewayTimeout, gin.H{"msg": "归档操作超时，请稍后重试", "data": nil})
	case errors.Is(err, service.ErrArtifactNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrArtifactGone):
		ctx.JSON(http.StatusGone, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrArtifactForbidden):
		RespondForbidden(ctx, err.Error())
	case errors.Is(err, service.ErrArtifactValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrArtifactQuotaExceeded):
		ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrArtifactCorrupted):
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
	default:
		logger.Error("归档操作失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "归档操作失败", "data": nil})
	}
}
