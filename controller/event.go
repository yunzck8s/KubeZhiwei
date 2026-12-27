package controller

import (
	"context"
	"fmt"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// Event 集群事件列表控制器（只读，仅新增）
var Event event

type event struct{}

// GetEvents 获取事件列表（按最近时间倒序）
func (e *event) GetEvents(ctx *gin.Context) {
	params := new(struct {
		Namespace string `form:"namespace"`
		Limit     int    `form:"limit"`
		Cluster   string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "event.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	reqCtx := context.Background()
	if ctx.Request != nil {
		reqCtx = ctx.Request.Context()
	}
	if restrict && len(allowed) > 1 {
		data, err := service.Event.GetEventsWithFilter(reqCtx, client, service.EventListFilter{
			AllowedNamespaces: allowed,
			Limit:             params.Limit,
		})
		if err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "获取事件列表成功", "data": data})
		return
	}
	queryNS := params.Namespace
	if restrict && len(allowed) == 1 {
		queryNS = allowed[0]
	}
	data, err := service.Event.GetEventsContext(reqCtx, client, queryNS, params.Limit)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取事件列表成功", "data": data})
}
