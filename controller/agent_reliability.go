package controller

import (
	"errors"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func registerAgentReliabilityRoutes(r *gin.Engine) {
	r.POST("/api/agent/internal/turns/step-commit", Agent.InternalCommitTurnStep)
	r.POST("/api/agent/internal/turns/takeover", Agent.InternalTakeoverTurn)
	r.POST("/api/agent/internal/actions/prepare", Agent.InternalPrepareExternalAction)
	r.POST("/api/agent/internal/actions/:actionId/transition", Agent.InternalTransitionExternalAction)
	r.GET("/api/agent/internal/actions", Agent.InternalListExternalActions)
}

func writeReliabilityError(ctx *gin.Context, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, store.ErrBranchConflict):
		ctx.JSON(http.StatusConflict, gin.H{"error": "branch_conflict", "msg": "会话分支已切换", "data": nil})
	case errors.Is(err, store.ErrStaleLeaseGeneration):
		ctx.JSON(http.StatusConflict, gin.H{"error": "stale_generation", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrStepPayloadConflict):
		ctx.JSON(http.StatusConflict, gin.H{"error": "step_payload_conflict", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrInvalidActionTransition):
		ctx.JSON(http.StatusConflict, gin.H{"error": "invalid_action_transition", "msg": err.Error(), "data": nil})
	case errors.Is(err, service.ErrApprovalRefAlreadyConsumed):
		ctx.JSON(http.StatusConflict, gin.H{"error": "approval_ref_consumed", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrConflict):
		ctx.JSON(http.StatusConflict, gin.H{"error": "conflict", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"error": "not_found", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "validation_error", "msg": err.Error(), "data": nil})
	case errors.Is(err, store.ErrSessionEntryOwnerMismatch):
		RespondForbidden(ctx, "会话条目归属用户不匹配")
	default:
		if status, code, ok := service.ConfirmErrorHTTPStatus(err); ok {
			ctx.JSON(status, gin.H{"error": code, "msg": err.Error(), "data": nil})
			return
		}
		logger.Error(fallbackMsg + ": " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fallbackMsg, "data": nil})
	}
}

// InternalCommitTurnStep sidecar → Go 步级幂等提交与租约代次围栏：POST /api/agent/internal/turns/step-commit
func (a *agentCtl) InternalCommitTurnStep(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.TurnTakeover == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "步级提交服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 4*1024*1024)
	var req service.TurnStepCommitRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	res, err := service.Agent.TurnTakeover.CommitTurnStep(ctx.Request.Context(), req)
	if err != nil {
		writeReliabilityError(ctx, err, "提交回合步骤失败")
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": res})
}

// InternalTakeoverTurn 内部触发回合属主接管（推进租约代次并从 Sidecar 重放补齐事件）：POST /api/agent/internal/turns/takeover
func (a *agentCtl) InternalTakeoverTurn(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.TurnTakeover == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "回合接管服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 64*1024)
	var req service.TurnTakeoverRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	res, err := service.Agent.TurnTakeover.TakeoverTurn(ctx.Request.Context(), req)
	if err != nil {
		writeReliabilityError(ctx, err, "回合属主接管失败")
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": res})
}

// AttachOrTakeoverTurn 为重连/接管提供统一入口：优先返回现有回合，当请求显式接管时先原子接管并追齐 Sidecar 重放事件。
func (a *agentCtl) AttachOrTakeoverTurn(ctx *gin.Context, sessionID, turnID string, forceTakeover bool) (*service.LiveTurn, *service.TurnTakeoverResult, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, nil, store.ErrValidation
	}
	var takeoverRes *service.TurnTakeoverResult
	if forceTakeover && service.Agent != nil && service.Agent.TurnTakeover != nil {
		res, err := service.Agent.TurnTakeover.TakeoverTurn(ctx.Request.Context(), service.TurnTakeoverRequest{
			SessionID:   sid,
			TurnID:      strings.TrimSpace(turnID),
			ActorUserID: principalUserID(ctx),
		})
		if err != nil {
			return nil, nil, err
		}
		takeoverRes = res
	}
	if service.Turns == nil {
		return nil, takeoverRes, store.ErrNotFound
	}
	if !forceTakeover && service.Agent != nil && service.Agent.TurnTakeover != nil {
		service.Agent.TurnTakeover.RecoverOnAttach(ctx.Request.Context(), sid)
	}
	turn := service.Turns.Get(sid)
	if turn == nil {
		return nil, takeoverRes, store.ErrNotFound
	}
	return turn, takeoverRes, nil
}

// InternalPrepareExternalAction sidecar/内部动作执行前登记账本：POST /api/agent/internal/actions/prepare
func (a *agentCtl) InternalPrepareExternalAction(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.ActionLedger == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部动作账本服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 128*1024)
	var req service.PrepareExternalActionInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	rec, created, err := service.Agent.ActionLedger.Prepare(ctx.Request.Context(), req)
	if err != nil {
		writeReliabilityError(ctx, err, "登记外部动作失败")
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": gin.H{
		"action":  rec,
		"created": created,
	}})
}

// InternalTransitionExternalAction 推进外部动作状态机（零明文回执）：POST /api/agent/internal/actions/:actionId/transition
func (a *agentCtl) InternalTransitionExternalAction(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.ActionLedger == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部动作账本服务未初始化", "data": nil})
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 128*1024)
	var req service.TransitionExternalActionInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			ctx.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "请求体超过大小限制", "data": nil})
			return
		}
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	req.ActionID = strings.TrimSpace(ctx.Param("actionId"))
	rec, err := service.Agent.ActionLedger.Transition(ctx.Request.Context(), req)
	if err != nil {
		writeReliabilityError(ctx, err, "更新外部动作状态失败")
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": rec})
}

// InternalListExternalActions 查询指定会话/回合的外部动作账本：GET /api/agent/internal/actions?session_id=&turn_id=&limit=
func (a *agentCtl) InternalListExternalActions(ctx *gin.Context) {
	if !a.authorizeInternalSidecar(ctx) {
		return
	}
	if service.Agent.ActionLedger == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "外部动作账本服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Query("session_id"))
	turnID := strings.TrimSpace(ctx.Query("turn_id"))
	limit := parseOptionalListLimit(ctx.Query("limit"), 100)
	items, err := service.Agent.ActionLedger.ListBySession(ctx.Request.Context(), sessionID, turnID, limit)
	if err != nil {
		writeReliabilityError(ctx, err, "读取外部动作账本失败")
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "ok", "data": gin.H{"items": items}})
}
