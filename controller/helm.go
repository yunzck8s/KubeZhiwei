package controller

import (
	"context"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strings"
)

var Helm helmAPI

type helmAPI struct{}

// GetReleaseControllers 解析 deployed Helm release manifest，返回控制器 kind+name。
// GET /api/k8s/helm/release/controllers?cluster&namespace&release_name
func (h *helmAPI) GetReleaseControllers(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `form:"cluster"`
		Namespace   string `form:"namespace"`
		ReleaseName string `form:"release_name"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	if !RequireNamespaceAnyPerm(ctx, params.Cluster, params.Namespace, "helm.read", "workload.read") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Helm.ListReleaseControllers(client, params.Namespace, params.ReleaseName)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, service.ErrHelmReleaseNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, service.ErrBadRequest) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Helm 控制器列表成功", "data": data})
}

// GetWorkloadPods 按控制器完整 selector 返回 Pod 表格 DTO。
// GET /api/k8s/helm/workload/pods?cluster&namespace&kind&name
func (h *helmAPI) GetWorkloadPods(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster"`
		Namespace string `form:"namespace"`
		Kind      string `form:"kind"`
		Name      string `form:"name"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	if !RequireNamespaceAnyPerm(ctx, params.Cluster, params.Namespace, "helm.read", "workload.read") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Helm.ListWorkloadPods(client, params.Namespace, params.Kind, params.Name)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, service.ErrWorkloadNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, service.ErrBadRequest) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取工作负载 Pod 列表成功", "data": data})
}

// ListReleases 获取 Helm Release 列表
// GET /api/k8s/helm/releases?cluster=&namespace=&filter_name=
func (h *helmAPI) ListReleases(ctx *gin.Context) {
	params := new(struct {
		Cluster    string `form:"cluster"`
		Namespace  string `form:"namespace"`
		FilterName string `form:"filter_name"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "helm.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
		}
	}
	items, err := service.Helm.ListReleases(client, queryNS, params.FilterName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 {
		allowSet := NamespaceListSet(allowed)
		filtered := make([]service.HelmReleaseSummary, 0, len(items))
		for _, it := range items {
			if allowSet[it.Namespace] {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Helm Release 列表成功", "data": gin.H{"items": items, "total": len(items)}})
}

// GetReleaseDetail 获取单个 Helm Release 详情
// GET /api/k8s/helm/release/detail?cluster=&namespace=&release_name=
func (h *helmAPI) GetReleaseDetail(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `form:"cluster"`
		Namespace   string `form:"namespace"`
		ReleaseName string `form:"release_name"`
		Name        string `form:"name"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	relName := strings.TrimSpace(params.ReleaseName)
	if relName == "" {
		relName = strings.TrimSpace(params.Name)
	}
	if strings.TrimSpace(params.Namespace) == "" || relName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "namespace 与 release_name 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "helm.read")
	if !ok {
		return
	}
	data, err := service.Helm.GetReleaseDetail(client, params.Namespace, relName)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, service.ErrHelmReleaseNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, service.ErrBadRequest) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Helm Release 详情成功", "data": data})
}

// RollbackRelease 回滚 Helm Release 到指定 revision
// POST /api/k8s/helm/release/rollback
func (h *helmAPI) RollbackRelease(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		ReleaseName string `json:"release_name"`
		Name        string `json:"name"`
		Revision    int    `json:"revision"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	relName := strings.TrimSpace(params.ReleaseName)
	if relName == "" {
		relName = strings.TrimSpace(params.Name)
	}
	if strings.TrimSpace(params.Namespace) == "" || relName == "" || params.Revision <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "namespace、release_name 必填且 revision > 0", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "helm.write")
	if !ok {
		return
	}
	dyn, mapper, err := service.Helm.GetDynamicAndMapper(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if err := service.Helm.RollbackRelease(ctx.Request.Context(), client, dyn, mapper, params.Cluster, params.Namespace, relName, params.Revision, ctx.ClientIP()); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": fmt.Sprintf("已回滚 %s 到版本 v%d", relName, params.Revision), "data": nil})
}

// UninstallRelease 卸载 Helm Release
// DELETE /api/k8s/helm/release/uninstall
func (h *helmAPI) UninstallRelease(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		ReleaseName string `json:"release_name"`
		Name        string `json:"name"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	relName := strings.TrimSpace(params.ReleaseName)
	if relName == "" {
		relName = strings.TrimSpace(params.Name)
	}
	if strings.TrimSpace(params.Namespace) == "" || relName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "namespace 与 release_name 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "helm.write")
	if !ok {
		return
	}
	dyn, mapper, _ := service.Helm.GetDynamicAndMapper(params.Cluster)
	removed, err := service.Helm.UninstallRelease(context.TODO(), client, dyn, mapper, params.Namespace, relName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "卸载 Helm Release 成功", "data": gin.H{"removed": removed}})
}
