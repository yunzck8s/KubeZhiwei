package controller

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func registerAgentExternalMCPRoutes(r *gin.Engine) {
	// P4-2: Managed External MCP Server Registry (admin CRUD)
	r.GET("/api/agent/external-mcp-servers", Agent.ListExternalMCPServers)
	r.POST("/api/agent/external-mcp-servers", Agent.CreateExternalMCPServer)
	r.PUT("/api/agent/external-mcp-servers/:id", Agent.UpdateExternalMCPServer)

	// P4-2 & P4-4: Internal Sidecar gateways (fail-closed SIDECAR_TOKEN Bearer auth)
	r.GET("/api/agent/internal/external-mcp/catalog", Agent.InternalExternalMCPCatalog)
	r.POST("/api/agent/internal/external-mcp/invoke", Agent.InternalExternalMCPInvoke)
	r.POST("/api/agent/internal/web-access/fetch", Agent.InternalWebAccessFetch)
}

func currentPrincipalActor(ctx *gin.Context) string {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		return ""
	}
	if u := strings.TrimSpace(p.User.Username); u != "" {
		return u
	}
	return strings.TrimSpace(p.User.ID)
}

func writeExternalMCPError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrExternalMCPNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrExternalMCPConflict):
		ctx.JSON(http.StatusConflict, gin.H{"error": "external_mcp_conflict", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrExternalMCPValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrExternalMCPForbidden):
		RespondForbidden(ctx, err.Error())
	case errors.Is(err, service.ErrExternalMCPGateway):
		ctx.JSON(http.StatusBadGateway, gin.H{"msg": err.Error(), "data": nil})
	default:
		logger.Error("外部 MCP 操作失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "外部 MCP 操作失败", "data": nil})
	}
}

// ListExternalMCPServers 查询受管外部 MCP 服务器列表（脱敏，仅返回 has_secret）：GET /api/agent/external-mcp-servers
func (a *agentCtl) ListExternalMCPServers(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.ExternalMCP == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部 MCP 服务未初始化", "data": nil})
		return
	}
	items, err := service.Agent.ExternalMCP.ListServers(ctx.Request.Context())
	if err != nil {
		writeExternalMCPError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取外部 MCP 服务器列表成功", "data": gin.H{"servers": items}})
}

// CreateExternalMCPServer 新增受管外部 MCP 服务器：POST /api/agent/external-mcp-servers
func (a *agentCtl) CreateExternalMCPServer(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.ExternalMCP == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部 MCP 服务未初始化", "data": nil})
		return
	}
	var req service.ExternalMCPCreateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	created, err := service.Agent.ExternalMCP.CreateServer(ctx.Request.Context(), req, currentPrincipalActor(ctx), ctx.ClientIP())
	if err != nil {
		writeExternalMCPError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "外部 MCP 服务器已创建", "data": created})
}

// UpdateExternalMCPServer 更新受管外部 MCP 服务器（CAS expected_revision）：PUT /api/agent/external-mcp-servers/:id
func (a *agentCtl) UpdateExternalMCPServer(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.ExternalMCP == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部 MCP 服务未初始化", "data": nil})
		return
	}
	serverID := strings.TrimSpace(ctx.Param("id"))
	if serverID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "服务器 ID 不能为空", "data": nil})
		return
	}
	var req service.ExternalMCPUpdateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	updated, err := service.Agent.ExternalMCP.UpdateServer(ctx.Request.Context(), serverID, req, currentPrincipalActor(ctx), ctx.ClientIP())
	if err != nil {
		writeExternalMCPError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "外部 MCP 服务器已更新", "data": updated})
}

// InternalExternalMCPCatalog Sidecar 获取对签名作用域内主体可见的外部 MCP 脱敏目录：GET /api/agent/internal/external-mcp/catalog
func (a *agentCtl) InternalExternalMCPCatalog(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	verified, ok := a.verifyInternalMCPScope(ctx, true)
	if !ok {
		return
	}
	if service.Agent.ExternalMCP == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部 MCP 服务未初始化", "data": nil})
		return
	}
	resp, err := service.Agent.ExternalMCP.GetCatalogForPrincipal(ctx.Request.Context(), verified.Scope, verified.Principal)
	if err != nil {
		writeExternalMCPError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": resp})
}

// InternalExternalMCPInvoke Sidecar 经 Go SSRF 网关调用外部 MCP 工具：POST /api/agent/internal/external-mcp/invoke
func (a *agentCtl) InternalExternalMCPInvoke(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	verified, ok := a.verifyInternalMCPScope(ctx, true)
	if !ok {
		return
	}
	if service.Agent.ExternalMCP == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部 MCP 服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 256*1024)
	var req service.ExternalMCPInvokeRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	req.UserID = verified.UserID
	req.Cluster = verified.TargetCluster
	toolLabel := "mcp__ext__" + strings.TrimSpace(req.ServerID) + "__" + strings.TrimSpace(req.ToolName)
	targetLabel := strings.TrimSpace(req.ServerID) + "/" + strings.TrimSpace(req.ToolName)
	startedAt := time.Now()
	hdrToolUseID := strings.TrimSpace(ctx.GetHeader("X-Kubea-Tool-Use-Id"))
	bodyToolUseID := strings.TrimSpace(req.ToolUseID)
	if hdrToolUseID != "" && bodyToolUseID != "" && hdrToolUseID != bodyToolUseID {
		recordInternalGatewayPlatformAudit(verified, http.MethodPost, "/api/agent/internal/external-mcp/invoke", "AI 调用外部 MCP 工具", "AgentExternalMCP", toolLabel, targetLabel, http.StatusForbidden, startedAt)
		RespondForbidden(ctx, "X-Kubea-Tool-Use-Id 与请求体 tool_use_id 不一致")
		return
	}
	if hdrToolUseID != "" {
		req.ToolUseID = hdrToolUseID
	} else {
		req.ToolUseID = bodyToolUseID
	}
	invokeCtx := service.WithMCPToolUseID(ctx.Request.Context(), req.ToolUseID)
	resp, err := service.Agent.ExternalMCP.InvokeForScope(invokeCtx, verified.Scope, verified.Principal, req)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, service.ErrExternalMCPNotFound):
			status = http.StatusNotFound
		case errors.Is(err, service.ErrExternalMCPConflict):
			status = http.StatusConflict
		case errors.Is(err, service.ErrExternalMCPValidation):
			status = http.StatusBadRequest
		case errors.Is(err, service.ErrExternalMCPForbidden):
			status = http.StatusForbidden
		case errors.Is(err, service.ErrExternalMCPGateway):
			status = http.StatusBadGateway
		}
		recordInternalGatewayPlatformAudit(verified, http.MethodPost, "/api/agent/internal/external-mcp/invoke", "AI 调用外部 MCP 工具", "AgentExternalMCP", toolLabel, targetLabel, status, startedAt)
		writeExternalMCPError(ctx, err)
		return
	}
	recordInternalGatewayPlatformAudit(verified, http.MethodPost, "/api/agent/internal/external-mcp/invoke", "AI 调用外部 MCP 工具", "AgentExternalMCP", toolLabel, targetLabel, http.StatusOK, startedAt)
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": resp})
}

// InternalWebAccessFetch Sidecar 经 Go 只读 Web 网关抓取白名单网页：POST /api/agent/internal/web-access/fetch
func (a *agentCtl) InternalWebAccessFetch(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	verified, ok := a.verifyInternalMCPScope(ctx, true)
	if !ok {
		return
	}
	if service.Agent.WebAccess == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "Web 访问网关服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 64*1024)
	var req service.WebAccessFetchRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	startedAt := time.Now()
	resp, err := service.Agent.WebAccess.FetchForScope(ctx.Request.Context(), verified.Scope, req)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, service.ErrWebAccessForbidden):
			status = http.StatusForbidden
			RespondForbidden(ctx, err.Error())
		case errors.Is(err, service.ErrWebAccessValidation):
			status = http.StatusBadRequest
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrWebAccessGateway):
			status = http.StatusBadGateway
			ctx.JSON(http.StatusBadGateway, gin.H{"msg": err.Error(), "data": nil})
		default:
			logger.Error("Web 访问抓取失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "Web 访问抓取失败", "data": nil})
		}
		recordInternalGatewayPlatformAudit(verified, http.MethodPost, "/api/agent/internal/web-access/fetch", "AI 只读 Web 抓取", "AgentWebAccess", "web_fetch_readonly", req.URL, status, startedAt)
		return
	}
	recordInternalGatewayPlatformAudit(verified, http.MethodPost, "/api/agent/internal/web-access/fetch", "AI 只读 Web 抓取", "AgentWebAccess", "web_fetch_readonly", resp.FinalURL, http.StatusOK, startedAt)
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": resp})
}
