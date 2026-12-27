package controller

import (
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// AlertCenter 告警中心接口
var AlertCenter alertCenter

type alertCenter struct{}

// ListActiveAlerts 列出当前 firing 告警：GET /api/alerts/active
func (a *alertCenter) ListActiveAlerts(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	reqCluster := strings.TrimSpace(ctx.Query("cluster"))
	if reqCluster != "" && !requireExactClusterPerm(ctx, reqCluster, "alert.read") {
		return
	}
	items := service.AlertPipe.ActiveAlerts()
	p := middle.GetPrincipal(ctx)
	filtered := make([]service.ActiveAlertView, 0, len(items))
	for _, item := range items {
		alertCluster := service.ResolveAlertCluster(item.Labels)
		if reqCluster != "" && !service.SameRBACCluster(alertCluster, reqCluster) {
			continue
		}
		if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, alertCluster, "alert.read") {
			continue
		}
		filtered = append(filtered, item)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取触发中告警成功",
		"data": gin.H{"items": filtered, "total": len(filtered)},
	})
}

// ResolveAlert 手动恢复一条或批量触发中告警：POST /api/alerts/resolve
// body: {"fingerprint": "..."} 或 {"fingerprints": ["...", "..."]}
// 用于 resolved 推送丢失时的运维兜底；只清理管道状态并标记分诊报告已恢复，不发渠道通知。
func (a *alertCenter) ResolveAlert(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	var body struct {
		Fingerprint  string   `json:"fingerprint"`
		Fingerprints []string `json:"fingerprints"`
	}
	if err := ctx.ShouldBindJSON(&body); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "参数无效: " + err.Error(), "data": nil})
		return
	}

	fps := body.Fingerprints
	if body.Fingerprint != "" {
		fps = append(fps, body.Fingerprint)
	}
	if len(fps) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "fingerprint 或 fingerprints 不能为空", "data": nil})
		return
	}

	activeByFP := make(map[string]service.ActiveAlertView)
	for _, act := range service.AlertPipe.ActiveAlerts() {
		activeByFP[act.Fingerprint] = act
		if trimmed, ok := strings.CutPrefix(act.Fingerprint, "am:"); ok {
			activeByFP[trimmed] = act
		}
	}
	p := middle.GetPrincipal(ctx)
	qCluster := strings.TrimSpace(ctx.Query("cluster"))
	for _, fp := range fps {
		if act, ok := activeByFP[fp]; ok {
			realCluster := service.ResolveAlertCluster(act.Labels)
			if qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
				RespondForbidden(ctx, "请求 cluster 与告警所属集群不一致")
				return
			}
			if !requireExactClusterPerm(ctx, realCluster, "alert.write") {
				return
			}
			continue
		}
		if p != nil && !p.AllClustersAllowed() {
			fallbackCluster := service.ResolveExplicitOrDefaultCluster(qCluster)
			if !requireExactClusterPerm(ctx, fallbackCluster, "alert.write") {
				return
			}
		}
	}

	if len(fps) == 1 && len(body.Fingerprints) == 0 {
		if !service.AlertPipe.ResolveByKey(fps[0]) {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "告警不存在或已恢复", "data": nil})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "已恢复", "data": nil})
		return
	}

	resolved, notFound := service.AlertPipe.ResolveByKeys(fps)
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "批量恢复完成",
		"data": gin.H{
			"resolved":  resolved,
			"not_found": notFound,
			"total":     len(fps),
		},
	})
}
