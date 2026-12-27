package controller

import (
	"errors"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// AgentK8sOps AI 会话内 K8s 变更预检与带外零明文 Secret 操作控制器
var AgentK8sOps agentK8sOpsCtl

type agentK8sOpsCtl struct{}

func respondK8sOpsError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrTurnIDRequired):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "turn_id_required", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrK8sOpsForbidden):
		RespondForbidden(ctx, err.Error())
	case errors.Is(err, service.ErrK8sOpsNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrK8sOpsConflict):
		ctx.JSON(http.StatusConflict, gin.H{"msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrK8sOpsBadRequest):
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
	default:
		logger.Error("agent k8s ops internal error: %v", err)
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "操作处理失败，请稍后重试或查看服务端日志", "data": nil})
	}
}

// Preview 生成交互式工具的 Dry-Run Diff、系统命名空间与 Helm/ArgoCD/Flux 漂移风险预览：POST /api/agent/k8s/preview
func (a *agentK8sOpsCtl) Preview(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "智能诊断功能未启用（agent.enabled=false）", "data": nil})
		return
	}
	req := new(service.K8sToolPreviewRequest)
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.ToolName) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "tool_name 不能为空", "data": nil})
		return
	}
	if strings.TrimSpace(req.SessionID) != "" {
		if _, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID); !ok {
			return
		}
	}
	p := middle.GetPrincipal(ctx)
	resp, err := service.BuildK8sToolPreview(ctx.Request.Context(), p, *req)
	if err != nil {
		respondK8sOpsError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "生成工具变更预览成功", "data": resp})
}

// PrepareSecretChange 校验 secret.write 并签发 10 分钟一次性带外 Secret 变更票据：POST /api/agent/k8s/secret-changes/prepare
func (a *agentK8sOpsCtl) PrepareSecretChange(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "智能诊断功能未启用（agent.enabled=false）", "data": nil})
		return
	}
	req := new(service.PrepareSecretChangeRequest)
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.SessionID) != "" {
		if _, ok := RequireAgentSessionChat(ctx, service.Agent.Sessions, req.SessionID); !ok {
			return
		}
	}
	p := middle.GetPrincipal(ctx)
	resp, err := service.AgentSecretOOB.PrepareSecretChange(ctx.Request.Context(), p, *req)
	if err != nil {
		respondK8sOpsError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已生成带外 Secret 变更票据", "data": resp})
}

// CommitSecretChange 消费一次性票据并直写 K8s Secret（零明文回传/零明文审计）：POST /api/agent/k8s/secret-changes/:ticketId/commit
func (a *agentK8sOpsCtl) CommitSecretChange(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "智能诊断功能未启用（agent.enabled=false）", "data": nil})
		return
	}
	ticketID := strings.TrimSpace(ctx.Param("ticketId"))
	req := new(service.CommitSecretChangeRequest)
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败", "data": nil})
		return
	}
	p := middle.GetPrincipal(ctx)
	resp, err := service.AgentSecretOOB.CommitSecretChange(ctx.Request.Context(), p, ticketID, *req)
	if err != nil {
		respondK8sOpsError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "Secret 已通过带外安全通道更新", "data": resp})
}
