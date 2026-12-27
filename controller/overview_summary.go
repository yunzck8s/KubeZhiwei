package controller

import (
	"errors"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

var OverviewSummary overviewSummary

type overviewSummary struct{}

// GetOverviewSummary 总览大盘态势带：GET /api/k8s/overview/summary
//
// 六格数字来自六个互不相干的模块，各自独立取数、独立 TTL 缓存、独立失败。
// 支持 cluster 参数与 RBAC 裁剪：无 cluster.read 时仅保留已授权分项；在目标集群无授权返回 403。
func (*overviewSummary) GetOverviewSummary(ctx *gin.Context) {
	cluster := ctx.Query("cluster")
	data, err := service.OverviewSummary.SummaryForClusterAndPrincipal(cluster, middle.GetPrincipal(ctx))
	if err != nil {
		if errors.Is(err, service.ErrOverviewForbidden) {
			RespondForbidden(ctx, err.Error())
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取总览态势成功",
		"data": data,
	})
}
