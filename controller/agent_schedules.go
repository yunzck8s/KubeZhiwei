package controller

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// AgentSchedules AI 定时巡检任务与运行历史接口
var AgentSchedules agentSchedulesCtl

type agentSchedulesCtl struct{}

func (a *agentSchedulesCtl) agentEnabled(ctx *gin.Context) bool {
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "智能诊断功能未启用（agent.enabled=false）", "data": nil})
		return false
	}
	return true
}

func (a *agentSchedulesCtl) available(ctx *gin.Context) bool {
	if !a.agentEnabled(ctx) {
		return false
	}
	if service.AgentSched == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "定时任务调度器未初始化", "data": nil})
		return false
	}
	return true
}

func scheduleErrStatus(err error) int {
	if err != nil && strings.Contains(err.Error(), "不存在") {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// List 获取全部定时任务视图与可用企微机器人清单：GET /api/agent/schedules
func (a *agentSchedulesCtl) List(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.read") {
		return
	}
	if !a.available(ctx) {
		return
	}
	schedules := service.AgentSched.ListViews()
	if schedules == nil {
		schedules = make([]*service.AgentScheduleView, 0)
	}
	wecomTargets := make([]service.WeComTarget, 0)
	if service.NotifyStore != nil {
		if list := service.NotifyStore.WeComTargets(); list != nil {
			wecomTargets = list
		}
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取定时任务列表成功",
		"data": gin.H{
			"schedules":     schedules,
			"wecom_targets": wecomTargets,
		},
	})
}

// Create 新建定时任务：POST /api/agent/schedules
func (a *agentSchedulesCtl) Create(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	var in service.AgentSchedule
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	view, err := service.AgentSched.CreateSchedule(in)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "定时任务已创建", "data": view})
}

// Update 更新定时任务：PUT /api/agent/schedules/:id
func (a *agentSchedulesCtl) Update(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	var in service.AgentSchedule
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	view, err := service.AgentSched.UpdateSchedule(ctx.Param("id"), in)
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "定时任务已更新", "data": view})
}

// Delete 删除定时任务：DELETE /api/agent/schedules/:id
func (a *agentSchedulesCtl) Delete(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	if err := service.AgentSched.DeleteSchedule(ctx.Param("id")); err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "定时任务已删除", "data": gin.H{"deleted": true}})
}

// Toggle 启停定时任务：POST /api/agent/schedules/:id/toggle
func (a *agentSchedulesCtl) Toggle(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	view, err := service.AgentSched.ToggleSchedule(ctx.Param("id"), req.Enabled)
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "定时任务状态已更新", "data": view})
}

// RunNow 立即手动触发一次定时任务：POST /api/agent/schedules/:id/run
func (a *agentSchedulesCtl) RunNow(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	run, err := service.AgentSched.TriggerNow(ctx.Param("id"))
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已触发立即执行", "data": run})
}

// Reset 重置内置巡检任务为系统默认配置：POST /api/agent/schedules/:id/reset
func (a *agentSchedulesCtl) Reset(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	view, err := service.AgentSched.ResetBuiltinSchedule(ctx.Param("id"))
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已恢复默认配置", "data": view})
}

// PreviewCron 校验 Cron 表达式并计算未来多次触发时间：POST /api/agent/schedules/preview-cron
func (a *agentSchedulesCtl) PreviewCron(ctx *gin.Context) {
	if !RequirePlatformAnyPerm(ctx, "agent.schedule.read", "agent.schedule.write") {
		return
	}
	if !a.agentEnabled(ctx) {
		return
	}
	var req struct {
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
		Count    int    `json:"count"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	runs, effZone, err := service.PreviewCronRuns(req.Cron, req.Timezone, time.Now(), req.Count)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	nextRuns := make([]string, 0, len(runs))
	for _, t := range runs {
		nextRuns = append(nextRuns, t.Format(time.RFC3339))
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "Cron 表达式解析成功",
		"data": gin.H{
			"valid":     true,
			"timezone":  effZone,
			"next_runs": nextRuns,
		},
	})
}

// ListRuns 查询定时任务运行历史：GET /api/agent/schedules/runs
func (a *agentSchedulesCtl) ListRuns(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.read") {
		return
	}
	if !a.available(ctx) {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(ctx.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 1 {
				limit = 1
			} else if n > 200 {
				limit = 200
			} else {
				limit = n
			}
		}
	}
	runs := service.AgentSched.ListRuns(strings.TrimSpace(ctx.Query("schedule_id")), strings.TrimSpace(ctx.Query("status")), limit)
	if runs == nil {
		runs = make([]*service.AgentScheduleRun, 0)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取运行历史成功",
		"data": gin.H{"runs": runs},
	})
}

// CancelRun 取消运行中的定时任务实例：POST /api/agent/schedules/runs/:runId/cancel
func (a *agentSchedulesCtl) CancelRun(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	run, err := service.AgentSched.CancelRun(ctx.Param("runId"))
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已取消运行", "data": run})
}

// PushRun 手动补推指定运行记录至企业微信：POST /api/agent/schedules/runs/:runId/push
func (a *agentSchedulesCtl) PushRun(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.write") {
		return
	}
	if !a.available(ctx) {
		return
	}
	var req struct {
		Targets []string `json:"targets"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	res, err := service.AgentSched.PushRunToWeCom(ctx.Param("runId"), req.Targets)
	if err != nil {
		ctx.JSON(scheduleErrStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "企微推送完成", "data": res})
}

// GetReportHTML 在不透明沙箱域返回离线 HTML 报告或触发附件下载：GET /api/agent/schedules/runs/:runId/report
func (a *agentSchedulesCtl) GetReportHTML(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.schedule.read") {
		return
	}
	if !a.available(ctx) {
		return
	}
	runID := ctx.Param("runId")
	htmlBytes, err := service.AgentSched.ReadRunReportHTML(runID)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.Header("Content-Type", "text/html; charset=utf-8")
	ctx.Header("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-modals")
	ctx.Header("X-Content-Type-Options", "nosniff")
	ctx.Header("Cache-Control", "no-store")
	if ctx.Query("download") == "1" {
		rawTitle := "schedule-report-" + runID
		if run := service.AgentSched.GetRun(runID); run != nil && strings.TrimSpace(run.ScheduleName) != "" {
			rawTitle = run.ScheduleName + "-" + runID
		}
		safeUTF8 := service.SanitizeReportFilename(rawTitle)
		asciiName := sanitizeASCIIAttachmentFilename(safeUTF8, "schedule-report-"+sanitizeASCIIToken(runID, "report")+".html")
		ctx.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiName, url.PathEscape(safeUTF8)))
	}
	ctx.Data(http.StatusOK, "text/html; charset=utf-8", htmlBytes)
}

func sanitizeASCIIToken(s, fallback string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func sanitizeASCIIAttachmentFilename(utf8Name, fallback string) string {
	for _, r := range utf8Name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return fallback
		}
	}
	if utf8Name == "" {
		return fallback
	}
	return utf8Name
}
