package controller

import (
	"fmt"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
)

// 本文件仅为 servicev1 控制器追加 GetServices，不改动 service.go 的 CreateService。

// GetServices 获取 service 列表
func (s *servicev1) GetServices(ctx *gin.Context) {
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
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "service.read")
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
	data, err := service.Servicev1.GetServices(client, params.FilterName, queryNS, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(it corev1.Service) string { return it.Namespace }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Service列表成功", "data": data})
}
