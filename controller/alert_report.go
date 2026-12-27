package controller

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/alertmanager/template"
)

// AlertReports 告警 AI 分诊报告接口（P2）
var AlertReports alertReports

type alertReports struct{}

// ListReports 报告列表（摘要，新→旧）：GET /api/alerts/reports?status=&limit=
func (a *alertReports) ListReports(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	status := ctx.Query("status")
	limit, _ := strconv.Atoi(ctx.Query("limit"))
	reqCluster := strings.TrimSpace(ctx.Query("cluster"))
	if reqCluster != "" && !requireExactClusterPerm(ctx, reqCluster, "alert.read") {
		return
	}
	p := middle.GetPrincipal(ctx)
	var items []service.AlertReport
	if reqCluster != "" {
		all := service.AgentInvest.Reports().ListForCluster(status, reqCluster, limit)
		items = filterAlertReportsForCtx(p, reqCluster, limit, all)
	} else if p != nil && !p.AllClustersAllowed() {
		allAllowed, allowedClusters, includeEmpty := service.PrincipalAllowedClustersForPerm(p, "alert.read")
		var all []service.AlertReport
		if allAllowed {
			all = service.AgentInvest.Reports().ListForCluster(status, "", limit)
		} else {
			all = service.AgentInvest.Reports().ListForAllowedClusters(status, allowedClusters, includeEmpty, limit)
		}
		items = filterAlertReportsForCtx(p, "", limit, all)
	} else {
		items = service.AgentInvest.Reports().ListForCluster(status, "", limit)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取分诊报告列表成功",
		"data": gin.H{
			"items":           items,
			"total":           len(items),
			"retention_hours": int(service.AgentInvest.Retention().Hours()),
			"max_keep":        service.AlertReportMaxKeep,
		},
	})
}

func filterAlertReportsForCtx(p *store.Principal, reqCluster string, limit int, all []service.AlertReport) []service.AlertReport {
	items := make([]service.AlertReport, 0, len(all))
	for _, r := range all {
		c := service.ResolveAlertCluster(r.Labels)
		if reqCluster != "" && !service.SameRBACCluster(c, reqCluster) {
			continue
		}
		if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, c, "alert.read") {
			continue
		}
		items = append(items, r)
		if limit > 0 && len(items) >= limit {
			break
		}
	}
	return items
}

// GetReport 报告详情（含 report_md）：GET /api/alerts/reports/:id
func (a *alertReports) GetReport(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	r := service.AgentInvest.Reports().Get(ctx.Param("id"))
	if r == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "报告不存在", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(r.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.read") {
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取分诊报告成功", "data": r})
}

// DownloadReportPDF 导出告警 AI 分诊报告 PDF：GET /api/alerts/reports/:id/pdf
func (a *alertReports) DownloadReportPDF(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	r := service.AgentInvest.Reports().Get(ctx.Param("id"))
	if r == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "报告不存在", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(r.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.read") {
		return
	}
	if r.Status != service.AlertReportDone {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "报告尚未完成，暂不支持导出 PDF", "data": nil})
		return
	}
	includeFollowUps := true
	if q := strings.ToLower(strings.TrimSpace(ctx.Query("include_followups"))); q == "0" || q == "false" {
		includeFollowUps = false
	}
	pdfBytes, filename, err := service.AgentInvest.ExportReportPDF(ctx.Request.Context(), r, includeFollowUps)
	if err != nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "生成 PDF 报告失败: " + err.Error(), "data": nil})
		return
	}
	filename = strings.NewReplacer("\r", "", "\n", "", "\"", "", ";", "").Replace(strings.TrimSpace(filename))
	if filename == "" {
		filename = "alert-report.pdf"
	}
	ctx.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"alert-report.pdf\"; filename*=UTF-8''%s", url.PathEscape(filename)))
	ctx.Header("Content-Type", "application/pdf")
	ctx.Header("X-Content-Type-Options", "nosniff")
	ctx.Header("Cache-Control", "no-store")
	ctx.Data(http.StatusOK, "application/pdf", pdfBytes)
}

// LookupReport 按告警键查报告（告警抽屉用）：GET /api/alerts/reports/lookup?fingerprint=&starts_at=
func (a *alertReports) LookupReport(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	fp, startsAt := ctx.Query("fingerprint"), ctx.Query("starts_at")
	if fp == "" || startsAt == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "fingerprint 与 starts_at 不能为空", "data": nil})
		return
	}
	r := service.AgentInvest.Reports().Lookup(fp, startsAt)
	qCluster := strings.TrimSpace(ctx.Query("cluster"))
	if r != nil {
		realCluster := service.ResolveAlertCluster(r.Labels)
		if qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
			RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
			return
		}
		if !requireExactClusterPerm(ctx, realCluster, "alert.read") {
			return
		}
	} else if qCluster != "" && !requireExactClusterPerm(ctx, qCluster, "alert.read") {
		return
	}
	// 无报告时 data 为 null，前端据此展示「AI 分析」按钮
	ctx.JSON(http.StatusOK, gin.H{"msg": "查询成功", "data": r})
}

// CreateReportRequest 手动触发分诊的请求体（fingerprint 为管道视图键 am:/lh: 前缀串，服务端还原后重算，保证与管道一致）
type CreateReportRequest struct {
	Fingerprint string            `json:"fingerprint"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    string            `json:"starts_at"`
}

// CreateReport 手动触发/重新分析：POST /api/alerts/reports
func (a *alertReports) CreateReport(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	var req CreateReportRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "无效的请求体: " + err.Error(), "data": nil})
		return
	}
	if len(req.Labels) == 0 || req.Labels["alertname"] == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "labels.alertname 不能为空", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(req.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与告警标签所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.write") {
		return
	}
	startsAt := time.Now()
	if req.StartsAt != "" {
		t, err := time.Parse(time.RFC3339Nano, req.StartsAt)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "starts_at 格式非法（需 RFC3339）", "data": nil})
			return
		}
		startsAt = t
	}
	alert := template.Alert{
		Status:      "firing",
		Labels:      template.KV(req.Labels),
		Annotations: template.KV(req.Annotations),
		StartsAt:    startsAt,
	}
	// 前端透传的管道视图键（am:xxx）还原为 AM 原始 fingerprint，使分诊报告键与管道状态键一致
	if fp, isAM := strings.CutPrefix(req.Fingerprint, "am:"); isAM {
		alert.Fingerprint = fp
	}
	r, err := service.AgentInvest.InvestigateManual(alert)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "触发分诊失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已触发分诊", "data": r})
}

// PushReportRequest 报告推送请求体
type PushReportRequest struct {
	Channel string `json:"channel"` // wechat / dingtalk
}

// PushReport 手动把报告推送到指定渠道的全部地址：POST /api/alerts/reports/:id/push
func (a *alertReports) PushReport(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	r := service.AgentInvest.Reports().Get(ctx.Param("id"))
	if r == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "报告不存在", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(r.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.write") {
		return
	}
	if r.Status != service.AlertReportDone {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "报告尚未完成，不能推送", "data": nil})
		return
	}
	var req PushReportRequest
	if err := ctx.ShouldBindJSON(&req); err != nil || req.Channel == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "channel 不能为空（wechat/dingtalk）", "data": nil})
		return
	}
	results, err := service.AgentInvest.PushReport(r, req.Channel)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if len(results) == 0 {
		ctx.JSON(http.StatusOK, gin.H{"msg": "该渠道未配置任何地址", "data": gin.H{"results": results}})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "推送完成", "data": gin.H{"results": results}})
}

// DeleteReport 删除单条报告（running 不可删）：DELETE /api/alerts/reports/:id
func (a *alertReports) DeleteReport(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	id := ctx.Param("id")
	if r := service.AgentInvest.Reports().Get(id); r != nil {
		realCluster := service.ResolveAlertCluster(r.Labels)
		if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
			RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
			return
		}
		if !requireExactClusterPerm(ctx, realCluster, "alert.write") {
			return
		}
	} else if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" {
		if !requireExactClusterPerm(ctx, qCluster, "alert.write") {
			return
		}
	}
	if err := service.AgentInvest.Reports().Delete(id); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除成功", "data": nil})
}

// DeleteReports 批量删除报告：DELETE /api/alerts/reports?status=failed（status 空 = 全部非 running）
func (a *alertReports) DeleteReports(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	status := ctx.Query("status")
	if status != "" && status != service.AlertReportDone && status != service.AlertReportFailed {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "status 仅支持 done/failed（分析中的报告不可删除）", "data": nil})
		return
	}
	reqCluster := strings.TrimSpace(ctx.Query("cluster"))
	if reqCluster != "" && !requireExactClusterPerm(ctx, reqCluster, "alert.write") {
		return
	}
	p := middle.GetPrincipal(ctx)
	var removed int
	if (p != nil && !p.AllClustersAllowed()) || reqCluster != "" {
		all := service.AgentInvest.Reports().ListForCluster(status, reqCluster, 0)
		for _, r := range all {
			if r.Status == service.AlertReportRunning {
				continue
			}
			if r.RemediationSummary != nil && r.RemediationSummary.Status == service.RemediationStatusExecuting {
				continue
			}
			c := service.ResolveAlertCluster(r.Labels)
			if reqCluster != "" && !service.SameRBACCluster(c, reqCluster) {
				continue
			}
			if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, c, "alert.write") {
				continue
			}
			if err := service.AgentInvest.Reports().Delete(r.ID); err == nil {
				removed++
			}
		}
	} else {
		removed = service.AgentInvest.Reports().DeleteByStatus(status)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除成功", "data": gin.H{"removed": removed}})
}

// ApproveRemediationAction 管理员一键批准并执行待批自愈动作：POST /api/alerts/reports/:id/actions/:actionId/approve
func (a *alertReports) ApproveRemediationAction(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	reportID := ctx.Param("id")
	report := service.AgentInvest.Reports().Get(reportID)
	if report == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "报告不存在", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(report.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.remediate.approve") {
		return
	}
	r, act, err := service.AgentInvest.ApproveRemediationAction(ctx.Request.Context(), reportID, ctx.Param("actionId"))
	if err != nil {
		var data any
		if r != nil || act != nil {
			data = gin.H{"report": r, "action": act}
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": data})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "自愈动作已执行", "data": gin.H{"report": r, "action": act}})
}

// RejectRemediationRequest 拒绝待批自愈动作可选理由
type RejectRemediationRequest struct {
	Reason string `json:"reason"`
}

// RejectRemediationAction 管理员拒绝待批自愈动作：POST /api/alerts/reports/:id/actions/:actionId/reject
func (a *alertReports) RejectRemediationAction(ctx *gin.Context) {
	if service.AgentInvest == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "分诊执行器未初始化", "data": nil})
		return
	}
	reportID := ctx.Param("id")
	report := service.AgentInvest.Reports().Get(reportID)
	if report == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "报告不存在", "data": nil})
		return
	}
	realCluster := service.ResolveAlertCluster(report.Labels)
	if qCluster := strings.TrimSpace(ctx.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, realCluster) {
		RespondForbidden(ctx, "请求 cluster 与分诊报告所属集群不一致")
		return
	}
	if !requireExactClusterPerm(ctx, realCluster, "alert.remediate.approve") {
		return
	}
	var req RejectRemediationRequest
	_ = ctx.ShouldBindJSON(&req)
	r, act, err := service.AgentInvest.RejectRemediationAction(reportID, ctx.Param("actionId"), req.Reason)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已拒绝该自愈动作", "data": gin.H{"report": r, "action": act}})
}
