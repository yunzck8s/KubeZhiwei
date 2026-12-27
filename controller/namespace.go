package controller

import (
	"fmt"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
)

// Namespace 命名空间列表控制器（仅新增）
var Namespace namespace

type namespace struct{}

// GetNamespaces 获取命名空间列表
func (n *namespace) GetNamespaces(ctx *gin.Context) {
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
	p := middle.GetPrincipal(ctx)
	restrict := p != nil && !service.PrincipalAllNamespacesAllowed(p, params.Cluster, "")
	var allowed []string
	if restrict {
		allowed = service.PrincipalAllowedNamespaces(p, params.Cluster, "")
		if len(allowed) == 0 {
			RespondForbidden(ctx, "当前用户在目标集群无任何命名空间授权")
			return
		}
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	qLimit, qPage := params.Limit, params.Page
	if restrict {
		qLimit, qPage = 0, 0
	}
	data, err := service.Namespace.GetNamespaces(client, params.FilterName, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(ns corev1.Namespace) string { return ns.Name }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取命名空间列表成功", "data": data})
}
