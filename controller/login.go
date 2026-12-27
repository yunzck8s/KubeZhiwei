package controller

import (
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

var Login login

type login struct{}

// Auth 验证账号密码，签发会话令牌并返回主体摘要
func (l *login) Auth(ctx *gin.Context) {
	params := new(struct {
		UserName string `json:"username"`
		Password string `json:"password"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "请求参数格式无效: " + err.Error(),
			"data": nil,
		})
		return
	}

	res, err := service.Login.AuthWithContext(
		ctx.Request.Context(),
		params.UserName,
		params.Password,
		ctx.ClientIP(),
		ctx.GetHeader("User-Agent"),
	)
	if err != nil {
		status := service.AuthErrorStatus(err)
		if status == http.StatusInternalServerError {
			status = http.StatusUnauthorized
		}
		ctx.JSON(status, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	if res.Principal != nil {
		middle.SetPrincipal(ctx, res.Principal)
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg": "登录成功",
		"data": gin.H{
			"token":                res.Token,
			"expires_at":           res.ExpiresAt,
			"role":                 res.Role,
			"must_change_password": res.MustChangePassword,
			"user":                 res.User,
		},
	})
}
