package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/yunzck8s/KubeZhiwei/service"
)

// ListStacks GET /api/market/stacks
func (m *marketAPI) ListStacks(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cluster, ns, appID := ctx.Query("cluster"), ctx.Query("namespace"), ctx.Query("app_id")
	if _, _, ok := ResolveAllowedNamespaces(ctx, cluster, ns, "helm.read"); !ok {
		return
	}
	items, err := service.GetMarketService().ListStackInstancesScoped(ctx.Request.Context(), cluster, ns, appID, p)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Stack 实例列表成功", "data": gin.H{"items": items, "total": len(items)}})
}

// GetStack GET /api/market/stacks/:instanceId
func (m *marketAPI) GetStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	view, err := service.GetMarketService().GetStackInstanceScoped(ctx.Request.Context(), ctx.Param("instanceId"), p)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Stack 实例详情成功", "data": view})
}

// PreviewStack POST /api/market/stacks/preview
func (m *marketAPI) PreviewStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketStackPreviewRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	res, err := service.GetMarketService().PreviewStack(ctx.Request.Context(), req, p)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "生成 Stack 变更预览成功", "data": res})
}

// InstallStack POST /api/market/stacks/install
func (m *marketAPI) InstallStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketStackDeployRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	uid, actor := marketActorInfo(ctx)
	view, err := service.GetMarketService().StartStackDeploy(ctx.Request.Context(), req, p, uid, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已提交 Stack 部署任务", "data": view})
}

// UpgradeStack POST /api/market/stacks/:instanceId/upgrade
func (m *marketAPI) UpgradeStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketStackDeployRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	uid, actor := marketActorInfo(ctx)
	view, err := service.GetMarketService().StartStackUpgrade(ctx.Request.Context(), ctx.Param("instanceId"), req, p, uid, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已提交 Stack 升级任务", "data": view})
}

// RetryStack POST /api/market/stacks/:instanceId/retry
func (m *marketAPI) RetryStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketStackRetryRequest
	if !bindMarketJSON(ctx, &req, true) {
		return
	}
	uid, actor := marketActorInfo(ctx)
	view, err := service.GetMarketService().RetryStackInstance(ctx.Request.Context(), ctx.Param("instanceId"), req, p, uid, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已提交 Stack 断点续装任务", "data": view})
}

// UninstallStack DELETE /api/market/stacks/:instanceId
func (m *marketAPI) UninstallStack(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	uid, actor := marketActorInfo(ctx)
	instanceID := ctx.Param("instanceId")
	if err := service.GetMarketService().UninstallStackInstance(ctx.Request.Context(), instanceID, p, uid, actor); err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "Stack 实例卸载成功", "data": gin.H{"uninstalled": true, "instance_id": instanceID}})
}

// CleanupStackConflicts POST /api/market/stacks/conflicts/cleanup
func (m *marketAPI) CleanupStackConflicts(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.MarketStackConflictCleanupRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "helm.write") {
		return
	}
	uid, actor := marketActorInfo(ctx)
	res, err := service.GetMarketService().CleanupStackConflicts(ctx.Request.Context(), req, p, uid, actor)
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "清理 Stack 冲突 Release 成功", "data": res})
}
