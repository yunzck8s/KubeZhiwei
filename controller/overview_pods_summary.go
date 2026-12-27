package controller

import (
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

var OverviewPodsSummary overviewPodsSummary

type overviewPodsSummary struct{}

// GetOverviewPodsSummary 总览页 Pod 统计摘要：GET /api/k8s/overview/pods-summary
func (*overviewPodsSummary) GetOverviewPodsSummary(ctx *gin.Context) {
	cluster := strings.TrimSpace(ctx.Query("cluster"))
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, cluster, "", "pod.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, cluster)
	if !ok {
		return
	}
	data, err := service.OverviewPods.GetSummary(ctx.Request.Context(), client, cluster, allowed, restrict)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod总览统计成功",
		"data": data,
	})
}
