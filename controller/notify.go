package controller

import (
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/third"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
)

var Notify notify

type notify struct{}

type wecomNotifyRequest struct {
	Content string `json:"content" binding:"required"`
}

// SendWecom 发送企业微信 markdown 消息
func (*notify) SendWecom(c *gin.Context) {
	var req wecomNotifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "content 不能为空"})
		return
	}

	webhookURL := third.GlobalConfig.CloudWebhookURL
	if webhookURL == "" {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cloud_webhook_url 未配置"})
		return
	}

	msg := service.WeChatMessage{
		MsgType: "markdown",
		Markdown: service.MarkdownMessage{
			Content: req.Content,
		},
	}

	if err := service.SendAlert("wechat", webhookURL, msg); err != nil {
		log.Printf("[notify] 发送企业微信消息失败: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "发送成功"})
}
