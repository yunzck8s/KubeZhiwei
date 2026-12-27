package controller

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
)

// PV / PVC 列表控制器（仅新增）
var (
	PV  pvCtl
	PVC pvcCtl
)

type pvCtl struct{}
type pvcCtl struct{}

// GetPVs 获取 PersistentVolume 列表（集群级）
func (p *pvCtl) GetPVs(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.storage.read")
	if !ok {
		return
	}
	data, err := service.PV.GetPVs(client, params.FilterName, params.Limit, params.Page)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取PV列表成功", "data": data})
}

// GetPVCs 获取 PersistentVolumeClaim 列表（按命名空间）
func (p *pvcCtl) GetPVCs(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "pvc.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	qLimit, qPage := params.Limit, params.Page
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS, qLimit, qPage = "", 0, 0
		}
	}
	data, err := service.PVC.GetPVCs(client, params.FilterName, queryNS, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(it corev1.PersistentVolumeClaim) string { return it.Namespace }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取PVC列表成功", "data": data})
}

// GetPVDetail 获取单个 PV 详情
func (p *pvCtl) GetPVDetail(ctx *gin.Context) {
	params := new(struct {
		PVName  string `form:"pv_name"`
		Name    string `form:"name"`
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	pvName := strings.TrimSpace(params.PVName)
	if pvName == "" {
		pvName = strings.TrimSpace(params.Name)
	}
	if pvName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "pv_name 不能为空", "data": nil})
		return
	}
	client, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.storage.read")
	if !ok {
		return
	}
	data, err := service.PV.GetPVDetail(client, pvName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取PV详情成功", "data": data})
}

// DeletePV 删除指定 PV（Bound 状态禁止删除）
func (p *pvCtl) DeletePV(ctx *gin.Context) {
	params := new(struct {
		PVName  string `json:"pv_name"`
		Name    string `json:"name"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	pvName := strings.TrimSpace(params.PVName)
	if pvName == "" {
		pvName = strings.TrimSpace(params.Name)
	}
	if pvName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "pv_name 不能为空", "data": nil})
		return
	}
	client, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.storage.write")
	if !ok {
		return
	}
	if err := service.PV.DeletePV(client, pvName); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除PV成功", "data": nil})
}

// GetPVCDetail 获取单个 PVC 详情及挂载它的 Pod 列表
func (p *pvcCtl) GetPVCDetail(ctx *gin.Context) {
	params := new(struct {
		PVCName   string `form:"pvc_name"`
		Name      string `form:"name"`
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	pvcName := strings.TrimSpace(params.PVCName)
	if pvcName == "" {
		pvcName = strings.TrimSpace(params.Name)
	}
	if pvcName == "" || strings.TrimSpace(params.Namespace) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "pvc_name 与 namespace 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pvc.read")
	if !ok {
		return
	}
	data, err := service.PVC.GetPVCDetail(client, pvcName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取PVC详情成功", "data": data})
}

// DeletePVC 删除指定 PVC
func (p *pvcCtl) DeletePVC(ctx *gin.Context) {
	params := new(struct {
		PVCName   string `json:"pvc_name"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	pvcName := strings.TrimSpace(params.PVCName)
	if pvcName == "" {
		pvcName = strings.TrimSpace(params.Name)
	}
	if pvcName == "" || strings.TrimSpace(params.Namespace) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "pvc_name 与 namespace 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pvc.write")
	if !ok {
		return
	}
	if err := service.PVC.DeletePVC(client, pvcName, params.Namespace); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除PVC成功", "data": nil})
}

// ExpandPVC 扩容 PVC
func (p *pvcCtl) ExpandPVC(ctx *gin.Context) {
	params := new(struct {
		PVCName    string `json:"pvc_name"`
		Name       string `json:"name"`
		Namespace  string `json:"namespace"`
		Storage    string `json:"storage"`
		NewStorage string `json:"new_storage"`
		Cluster    string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	pvcName := strings.TrimSpace(params.PVCName)
	if pvcName == "" {
		pvcName = strings.TrimSpace(params.Name)
	}
	storage := strings.TrimSpace(params.Storage)
	if storage == "" {
		storage = strings.TrimSpace(params.NewStorage)
	}
	if pvcName == "" || strings.TrimSpace(params.Namespace) == "" || storage == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "pvc_name、namespace 与 storage 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pvc.write")
	if !ok {
		return
	}
	if err := service.PVC.ExpandPVC(client, pvcName, params.Namespace, storage); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "扩容PVC成功", "data": nil})
}
