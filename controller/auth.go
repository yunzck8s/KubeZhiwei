package controller

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// Auth 认证与当前用户自服务控制器（/api/auth/* 与 /readyz）
var Auth authController

type authController struct{}

// Readyz K8s 就绪探针：校验 PostgreSQL、Valkey/Redis 与 K8s 客户端连通性
func (a *authController) Readyz(ctx *gin.Context) {
	rCtx, cancel := context.WithTimeout(ctx.Request.Context(), 2*time.Second)
	defer cancel()

	checks := make(map[string]string)
	errs := make(map[string]string)
	ready := true

	if _, err := service.K8s.GetClient(""); err != nil {
		checks["kubernetes"] = "error"
		errs["kubernetes"] = err.Error()
		ready = false
	} else {
		checks["kubernetes"] = "ok"
	}

	if rt := service.GetHARuntime(); rt != nil {
		if rt.Postgres != nil {
			if err := rt.Postgres.Ping(rCtx); err != nil {
				checks["postgres"] = "error"
				errs["postgres"] = err.Error()
				ready = false
			} else {
				checks["postgres"] = "ok"
			}
		}
		if rt.Redis != nil {
			if err := rt.Redis.HealthCheck(rCtx); err != nil {
				checks["redis"] = "error"
				errs["redis"] = err.Error()
				ready = false
			} else {
				checks["redis"] = "ok"
			}
		}
	}

	if !ready {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{
			"status": "not_ready",
			"checks": checks,
			"errors": errs,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status": "ready",
		"checks": checks,
	})
}

// Me 获取当前已认证主体、角色绑定与多集群权限快照：GET /api/auth/me
func (a *authController) Me(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录或登录已失效", "data": nil})
		return
	}
	dto := service.BuildAuthMeDTO(p)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取当前用户信息成功",
		"data": dto,
	})
}

// Logout 注销当前登录会话：POST /api/auth/logout
func (a *authController) Logout(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	rawToken := extractBearerTokenHeader(ctx)
	if p != nil && p.AuthSource == "session" {
		_ = service.RevokeSessionByID(ctx.Request.Context(), p.SessionID, p.User.ID, rawToken)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "退出登录成功",
		"data": gin.H{"ok": true},
	})
}

// ChangePassword 当前用户修改登录密码：PUT /api/auth/password
func (a *authController) ChangePassword(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	if err := service.UpdateUserPasswordSelf(
		ctx.Request.Context(),
		p,
		extractBearerTokenHeader(ctx),
		req.OldPassword,
		req.NewPassword,
	); err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "密码修改成功",
		"data": gin.H{"ok": true},
	})
}

// IssueTicket 签发 WS/SSE 一次性短时票据（30s TTL）：POST /api/auth/ticket
func (a *authController) IssueTicket(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	ticket, expiresIn, err := service.IssueAuthTicket(ctx.Request.Context(), p, req.Path)
	if err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "签发短时票据成功",
		"data": gin.H{
			"ticket":     ticket,
			"expires_in": expiresIn,
		},
	})
}

// ListSessions 列出当前用户的活跃登录会话：GET /api/auth/sessions
func (a *authController) ListSessions(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	items, err := service.ListMySessions(ctx.Request.Context(), p)
	if err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取会话列表成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// RevokeSession 吊销当前用户指定的登录会话：DELETE /api/auth/sessions/:id
func (a *authController) RevokeSession(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	sid := strings.TrimSpace(ctx.Param("id"))
	if sid == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "会话 ID 不能为空", "data": nil})
		return
	}
	rawToken := ""
	if p.SessionID == sid {
		rawToken = extractBearerTokenHeader(ctx)
	}
	if err := service.RevokeSessionByID(ctx.Request.Context(), sid, p.User.ID, rawToken); err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "已吊销登录会话",
		"data": gin.H{"deleted": true},
	})
}

// ListTokens 列出当前用户的个人访问令牌（PAT）：GET /api/auth/tokens
func (a *authController) ListTokens(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	items, err := service.ListMyTokens(ctx.Request.Context(), p)
	if err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取访问令牌列表成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// CreateToken 为当前用户签发个人访问令牌：POST /api/auth/tokens
func (a *authController) CreateToken(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	var req struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"expires_in_days"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	rawToken, rec, err := service.CreateMyToken(ctx.Request.Context(), p, req.Name, req.ExpiresInDays)
	if err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "创建个人访问令牌成功",
		"data": gin.H{
			"token": rawToken,
			"item":  rec,
		},
	})
}

// RevokeToken 吊销当前用户的个人访问令牌：DELETE /api/auth/tokens/:id
func (a *authController) RevokeToken(ctx *gin.Context) {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录", "data": nil})
		return
	}
	tid := strings.TrimSpace(ctx.Param("id"))
	if tid == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "令牌 ID 不能为空", "data": nil})
		return
	}
	if err := service.RevokeMyToken(ctx.Request.Context(), p, tid); err != nil {
		ctx.JSON(service.AuthErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "已吊销个人访问令牌",
		"data": gin.H{"deleted": true},
	})
}

func extractBearerTokenHeader(ctx *gin.Context) string {
	auth := strings.TrimSpace(ctx.GetHeader("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}
