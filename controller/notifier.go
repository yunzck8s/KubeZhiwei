package controller

import (
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// NotifyCenter 通知渠道管理接口（配置文件地址为默认只读，平台可增删自定义地址）
var NotifyCenter notifyCenter

type notifyCenter struct{}

// ListNotifiers 全部通知地址（config 只读 + custom）：GET /api/notifiers
func (n *notifyCenter) ListNotifiers(ctx *gin.Context) {
	if service.NotifyStore == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "通知渠道存储未初始化", "data": nil})
		return
	}
	items := service.NotifyStore.List()
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取通知渠道成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// CreateNotifierRequest 添加通知地址请求体
type CreateNotifierRequest struct {
	Type   string `json:"type"`
	URL    string `json:"url"`
	Remark string `json:"remark"`
}

// CreateNotifier 平台手动添加地址：POST /api/notifiers
func (n *notifyCenter) CreateNotifier(ctx *gin.Context) {
	if service.NotifyStore == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "通知渠道存储未初始化", "data": nil})
		return
	}
	var req CreateNotifierRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "无效的请求体: " + err.Error(), "data": nil})
		return
	}
	e, err := service.NotifyStore.Add(req.Type, req.URL, req.Remark)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	// 回显掩码 URL（与列表一致，不外泄 key/token）
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "添加成功",
		"data": service.NotifierView{
			ID: e.ID, Type: e.Type, URL: service.MaskWebhookURL(e.URL),
			Remark: e.Remark, Source: "custom", Enabled: true, CreatedAt: e.CreatedAt,
		},
	})
}

// DeleteNotifier 删除平台添加的地址（配置文件的默认地址天然不在此接口范围内）：DELETE /api/notifiers/:id
func (n *notifyCenter) DeleteNotifier(ctx *gin.Context) {
	if service.NotifyStore == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "通知渠道存储未初始化", "data": nil})
		return
	}
	if err := service.NotifyStore.Delete(ctx.Param("id")); err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除成功", "data": nil})
}
