package controller

import (
	"errors"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// UndoTurnMemory 撤销本人指定回合新建的正式记忆。收件箱条目继续通过 decision 处理。
func (a *agentCtl) UndoTurnMemory(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	uid, ok := requirePrincipalUserID(ctx)
	if !ok {
		return
	}
	if service.Agent.MemoryV2 == nil || service.Agent.MemoryRecalls == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "个人记忆服务未初始化", "data": nil})
		return
	}
	var req store.MemoryUndoRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "撤销参数无效", "data": nil})
		return
	}
	if err := service.Agent.UndoTurnMemory(ctx.Request.Context(), uid, req); err != nil {
		switch {
		case errors.Is(err, store.ErrValidation):
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请提供会话、回合、记忆 ID 和有效版本", "data": nil})
		case errors.Is(err, store.ErrNotFound):
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "未找到对应的回合或记忆", "data": nil})
		case errors.Is(err, store.ErrConflict):
			ctx.JSON(http.StatusConflict, gin.H{"msg": "此记忆已变化或不支持撤销，请刷新后查看", "data": nil})
		default:
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "撤销个人记忆失败，请稍后重试", "data": nil})
		}
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已撤销个人记忆", "data": gin.H{"undone": true}})
}
