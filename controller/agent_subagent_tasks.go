package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func registerAgentSubagentTaskRoutes(r *gin.Engine) {
	r.GET("/api/agent/sessions/:id/tasks", Agent.ListSessionSubagentTasks)
	r.GET("/api/agent/sessions/:id/reviews", Agent.ListSessionEvidenceReviews)
	r.POST("/api/agent/internal/subagent-tasks", Agent.InternalUpsertSubagentTask)
	r.POST("/api/agent/internal/evidence-reviews", Agent.InternalCreateEvidenceReview)
}

func parseOptionalListLimit(raw string, def int) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return def
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil || v <= 0 {
		return def
	}
	if v > 500 {
		return 500
	}
	return v
}

// InternalUpsertSubagentTask sidecar → Go 子代理 DAG 任务状态上报：POST /api/agent/internal/subagent-tasks
func (a *agentCtl) InternalUpsertSubagentTask(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.SubagentTasks == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "子代理任务服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 256*1024)
	var req service.SubagentTaskUpsertRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	saved, err := service.Agent.SubagentTasks.UpsertTask(ctx.Request.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrSubagentTaskValidation), errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrSubagentTaskConflict), errors.Is(err, store.ErrConflict):
			ctx.JSON(http.StatusConflict, gin.H{"error": "task_conflict", "msg": err.Error(), "data": nil})
		default:
			logger.Error("写入子代理任务失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "保存子代理任务失败", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": saved})
}

// InternalCreateEvidenceReview sidecar → Go 证据核验评审记录写入：POST /api/agent/internal/evidence-reviews
func (a *agentCtl) InternalCreateEvidenceReview(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.EvidenceReviews == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "证据核验服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 256*1024)
	var req service.EvidenceReviewCreateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	saved, err := service.Agent.EvidenceReviews.RecordReview(ctx.Request.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrEvidenceReviewValidation), errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		case errors.Is(err, service.ErrSubagentTaskConflict), errors.Is(err, store.ErrConflict):
			ctx.JSON(http.StatusConflict, gin.H{"error": "review_conflict", "msg": err.Error(), "data": nil})
		default:
			logger.Error("写入证据核验评审失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "保存证据核验评审失败", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": saved})
}

// ListSessionSubagentTasks 用户查看会话子代理 DAG 任务列表：GET /api/agent/sessions/:id/tasks?turn_id=&limit=
func (a *agentCtl) ListSessionSubagentTasks(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.SubagentTasks == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "子代理任务服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID); !ok {
		return
	}
	turnID := strings.TrimSpace(ctx.Query("turn_id"))
	limit := parseOptionalListLimit(ctx.Query("limit"), 100)
	items, err := service.Agent.SubagentTasks.ListTasksForSession(ctx.Request.Context(), sessionID, turnID, limit)
	if err != nil {
		logger.Error("读取子代理任务列表失败 session=" + sessionID + ": " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取子代理任务列表失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取子代理任务成功", "data": gin.H{"items": items}})
}

// ListSessionEvidenceReviews 用户查看会话证据核验评审列表：GET /api/agent/sessions/:id/reviews?turn_id=&limit=
func (a *agentCtl) ListSessionEvidenceReviews(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.EvidenceReviews == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "证据核验服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID); !ok {
		return
	}
	turnID := strings.TrimSpace(ctx.Query("turn_id"))
	limit := parseOptionalListLimit(ctx.Query("limit"), 100)
	items, err := service.Agent.EvidenceReviews.ListReviewsForSession(ctx.Request.Context(), sessionID, turnID, limit)
	if err != nil {
		logger.Error("读取证据核验评审列表失败 session=" + sessionID + ": " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取证据核验评审列表失败", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取证据核验评审成功", "data": gin.H{"items": items}})
}
