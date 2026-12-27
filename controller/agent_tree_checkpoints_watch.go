package controller

import (
	"errors"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func registerAgentTreeCheckpointsWatchRoutes(r *gin.Engine) {
	// P3-4: Pi session tree & branching
	r.GET("/api/agent/sessions/:id/tree", Agent.GetSessionTree)
	r.POST("/api/agent/sessions/:id/branch", Agent.BranchSession)

	// P3-5: Workspace file checkpoints
	r.GET("/api/agent/sessions/:id/checkpoints", Agent.ListSessionCheckpoints)
	r.POST("/api/agent/sessions/:id/checkpoints", Agent.CreateSessionCheckpoint)
	r.POST("/api/agent/sessions/:id/checkpoints/:cid/diff", Agent.DiffSessionCheckpoint)
	r.POST("/api/agent/sessions/:id/checkpoints/:cid/restore", Agent.RestoreSessionCheckpoint)
	r.POST("/api/agent/internal/checkpoints", Agent.InternalRegisterCheckpoint)

	// P3-6: Bounded /watch monitor
	r.GET("/api/agent/sessions/:id/watches", Agent.ListSessionWatches)
	r.POST("/api/agent/sessions/:id/watches", Agent.CreateSessionWatch)
	r.POST("/api/agent/sessions/:id/watches/:wid/cancel", Agent.CancelSessionWatch)
}

func respondTreeBranchError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrSessionNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrSessionEntryOwnerMismatch):
		RespondForbidden(ctx, "无权操作其他用户的会话树")
	case errors.Is(err, service.ErrLegacySessionReadonly):
		ctx.JSON(http.StatusConflict, gin.H{"error": "legacy_session_readonly", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrSystemSessionUseFork):
		ctx.JSON(http.StatusConflict, gin.H{"error": "system_session_use_fork", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrBranchTurnActive):
		ctx.JSON(http.StatusConflict, gin.H{"error": "turn_active", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrBranchSwitchRequiresPG):
		ctx.JSON(http.StatusConflict, gin.H{"error": "switch_requires_pg", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrBranchConflict):
		ctx.JSON(http.StatusConflict, gin.H{"error": "branch_conflict", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrBranchToolBatchSplit):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "tool_batch_split", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrBranchValidation), errors.Is(err, store.ErrValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "branch_validation_error", "msg": err.Error(), "data": nil})
	default:
		logger.Error("会话树操作失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "会话树操作失败", "data": nil})
	}
}

func respondCheckpointError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrSessionNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrCheckpointNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "checkpoint_not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrSessionEntryOwnerMismatch):
		RespondForbidden(ctx, "快照归属用户与会话不匹配")
	case errors.Is(err, service.ErrBranchTurnActive):
		ctx.JSON(http.StatusConflict, gin.H{"error": "turn_active", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrCheckpointConfirmRequired):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "confirm_required", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrCheckpointExpectedHashesRequired):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "expected_hashes_required", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrCheckpointQuotaExceeded):
		ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "checkpoint_quota_exceeded", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrCheckpointValidation), errors.Is(err, store.ErrValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "checkpoint_validation_error", "msg": err.Error(), "data": nil})
	default:
		if status, code, ok := service.SidecarStatusCode(err); ok {
			ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
			return
		}
		logger.Error("快照操作失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "快照操作失败", "data": nil})
	}
}

func respondWatchError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrSessionNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrWatchNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "watch_not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrWatchForbidden):
		RespondForbidden(ctx, err.Error())
	case errors.Is(err, service.ErrWatchLimitReached):
		ctx.JSON(http.StatusTooManyRequests, gin.H{"error": "watch_limit_reached", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrWatchValidation), errors.Is(err, store.ErrValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "watch_validation_error", "msg": err.Error(), "data": nil})
	default:
		logger.Error("监测任务操作失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "监测任务操作失败", "data": nil})
	}
}

// GetSessionTree 获取 Pi 个人会话的树状节点与活跃分支头：GET /api/agent/sessions/:id/tree
func (a *agentCtl) GetSessionTree(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.SessionTree == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "会话树服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	resp, err := service.Agent.SessionTree.GetSessionTree(ctx.Request.Context(), sess, middle.GetPrincipal(ctx))
	if err != nil {
		respondTreeBranchError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取会话树成功", "data": resp})
}

// BranchSession 分叉或切换个人 Pi 会话分支头：POST /api/agent/sessions/:id/branch
func (a *agentCtl) BranchSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.SessionTree == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "会话树服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	var req service.SessionBranchRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	resp, err := service.Agent.SessionTree.BranchSession(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), req)
	if err != nil {
		respondTreeBranchError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "会话分支操作成功", "data": resp})
}

// ListSessionCheckpoints 列出工作区文件快照：GET /api/agent/sessions/:id/checkpoints
func (a *agentCtl) ListSessionCheckpoints(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Checkpoints == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "快照服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	limit := parseOptionalListLimit(ctx.Query("limit"), service.MaxSessionCheckpoints)
	items, err := service.Agent.Checkpoints.ListCheckpoints(ctx.Request.Context(), sess.ID, limit)
	if err != nil {
		respondCheckpointError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取快照列表成功", "data": gin.H{"items": items}})
}

// CreateSessionCheckpoint 显式创建工作区快照：POST /api/agent/sessions/:id/checkpoints
func (a *agentCtl) CreateSessionCheckpoint(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Checkpoints == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "快照服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	var req service.CheckpointCreateRequest
	if ctx.Request.Body != nil && ctx.Request.ContentLength > 0 {
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
			return
		}
	}
	ck, err := service.Agent.Checkpoints.CreateCheckpoint(ctx.Request.Context(), sess, principalUserID(ctx), req)
	if err != nil {
		respondCheckpointError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建快照成功", "data": ck})
}

// DiffSessionCheckpoint 预览工作区快照与当前目录差异（含敏感内容脱敏）：POST /api/agent/sessions/:id/checkpoints/:cid/diff
func (a *agentCtl) DiffSessionCheckpoint(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Checkpoints == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "快照服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	var req service.CheckpointDiffRequest
	if ctx.Request.Body != nil && ctx.Request.ContentLength > 0 {
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
			return
		}
	}
	resp, err := service.Agent.Checkpoints.DiffCheckpoint(ctx.Request.Context(), sess, strings.TrimSpace(ctx.Param("cid")), req)
	if err != nil {
		respondCheckpointError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取快照差异成功", "data": resp})
}

// RestoreSessionCheckpoint 恢复工作区快照：POST /api/agent/sessions/:id/checkpoints/:cid/restore
func (a *agentCtl) RestoreSessionCheckpoint(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Checkpoints == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "快照服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	var req service.CheckpointRestoreRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	resp, err := service.Agent.Checkpoints.RestoreCheckpoint(ctx.Request.Context(), sess, strings.TrimSpace(ctx.Param("cid")), req)
	if err != nil {
		respondCheckpointError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "工作区快照已恢复", "data": resp})
}

// InternalRegisterCheckpoint sidecar → Go 登记快照元数据：POST /api/agent/internal/checkpoints
func (a *agentCtl) InternalRegisterCheckpoint(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	verified, ok := a.verifyInternalMCPScope(ctx, true)
	if !ok {
		return
	}
	if service.Agent.Checkpoints == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "快照服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 1<<20)
	var req service.CheckpointInternalRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	if verified.SessionID != "" {
		if strings.TrimSpace(req.SessionID) != "" && strings.TrimSpace(req.SessionID) != verified.SessionID {
			RespondForbidden(ctx, "快照 session_id 与签名作用域不匹配")
			return
		}
		req.SessionID = verified.SessionID
	}
	req.OwnerUserID = verified.UserID
	res, err := service.Agent.Checkpoints.RegisterInternalCheckpoint(ctx.Request.Context(), req)
	if err != nil {
		respondCheckpointError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": res})
}

// ListSessionWatches 列出个人会话的 /watch 监测任务：GET /api/agent/sessions/:id/watches
func (a *agentCtl) ListSessionWatches(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Watches == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "监测服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	limit := parseOptionalListLimit(ctx.Query("limit"), 50)
	items, err := service.Agent.Watches.ListWatches(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), limit)
	if err != nil {
		respondWatchError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取监测任务列表成功", "data": gin.H{"items": items}})
}

// CreateSessionWatch 创建有界只读 /watch 监测任务：POST /api/agent/sessions/:id/watches
func (a *agentCtl) CreateSessionWatch(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Watches == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "监测服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	var req service.WatchCreateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	created, err := service.Agent.Watches.CreateWatch(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), req)
	if err != nil {
		respondWatchError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建监测任务成功", "data": created})
}

// CancelSessionWatch 幂等取消 /watch 监测任务：POST /api/agent/sessions/:id/watches/:wid/cancel
func (a *agentCtl) CancelSessionWatch(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Watches == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "监测服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessionID)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "session_not_found", "msg": "会话不存在", "data": nil})
		return
	}
	updated, err := service.Agent.Watches.CancelWatch(ctx.Request.Context(), sess, middle.GetPrincipal(ctx), strings.TrimSpace(ctx.Param("wid")))
	if err != nil {
		respondWatchError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "监测任务已取消", "data": updated})
}
