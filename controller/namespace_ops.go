package controller

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
)

// 本文件仅为 namespace 控制器追加创建/删除 handler，不改动 namespace.go 的 GetNamespaces。

// CreateNamespace 创建命名空间（name 必填且须符合 RFC1123，labels 可选）
func (n *namespace) CreateNamespace(ctx *gin.Context) {
	params := new(struct {
		Cluster string            `json:"cluster"`
		Name    string            `json:"name"`
		Labels  map[string]string `json:"labels"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "cluster.namespace.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Namespace.CreateNamespace(client, params.Name, params.Labels); err != nil {
		if errors.Is(err, service.ErrInvalidNamespaceName) {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建命名空间成功", "data": nil})
}

// DeleteNamespace 删除命名空间（系统命名空间 kube-system/kube-public/kube-node-lease/default 保护性拒绝）
func (n *namespace) DeleteNamespace(ctx *gin.Context) {
	params := new(struct {
		Cluster string `json:"cluster"`
		Name    string `json:"name"`
	})
	//DELETE请求，绑定参数方法改为ctx.ShouldBindJSON
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "cluster.namespace.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Namespace.DeleteNamespace(client, params.Name); err != nil {
		if errors.Is(err, service.ErrProtectedNamespace) {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除命名空间成功", "data": nil})
}
