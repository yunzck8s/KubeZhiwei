package controller

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
)

// 本文件仅为 servicev1 控制器追加详情/删除 handler，不改动 service.go 的 CreateService 与 service_list.go 的 GetServices。

// GetServiceDetail 获取 Service 详情（原始 Service 对象 + 同名 Endpoints，无 Endpoints 时为 null）
func (s *servicev1) GetServiceDetail(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `form:"cluster"`
		Namespace   string `form:"namespace"`
		ServiceName string `form:"service_name"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "service.read") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Servicev1.GetServiceDetail(client, params.Namespace, params.ServiceName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Service详情成功", "data": data})
}

// DeleteService 删除 Service
func (s *servicev1) DeleteService(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		ServiceName string `json:"service_name"`
	})
	//DELETE请求，绑定参数方法改为ctx.ShouldBindJSON
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "service.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Servicev1.DeleteService(client, params.Namespace, params.ServiceName); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除Service成功", "data": nil})
}
