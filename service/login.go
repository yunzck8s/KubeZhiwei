package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	"golang.org/x/crypto/bcrypt"
)

var Login login

type login struct{}

// 账号角色：admin 全权限；readonly 只能查看（兼容旧版二元角色标识）
const (
	RoleAdmin    = "admin"
	RoleReadonly = "readonly"
)

// dummyBcryptHash 用于账号不存在时对齐耗时，避免用户名枚举时序侧信道
var dummyBcryptHash = "$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5E0k5j6k6fI2/8C9e0p9p0p0p0p0u"

// LoginResult 登录成功响应体所需的结构化结果
type LoginResult struct {
	Token              string           `json:"token"`
	ExpiresAt          string           `json:"expires_at,omitempty"`
	Role               string           `json:"role"`
	MustChangePassword bool             `json:"must_change_password"`
	User               UserDTO          `json:"user"`
	Principal          *store.Principal `json:"-"`
}

// Auth 验证账号密码（保留旧签名兼容现有单测）；优先委托 HA/RBAC 登录流程
func (l *login) Auth(username, password string) (token, role string, err error) {
	res, err := l.AuthWithContext(context.Background(), username, password, "", "")
	if err != nil {
		return "", "", err
	}
	return res.Token, res.Role, nil
}

// AuthWithContext 验证用户名与密码，支持 HA/RBAC（限流锁定 + bcrypt + Opaque 会话）与无数据库兼容模式
func (l *login) AuthWithContext(ctx context.Context, username, password, clientIP, userAgent string) (*LoginResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uname := strings.TrimSpace(username)
	if uname == "" || password == "" {
		return nil, newAuthErr(http.StatusUnauthorized, "登录失败, 用户名或密码不能为空")
	}

	rt := GetHARuntime()
	if rt != nil && rt.IAM != nil {
		return l.authWithIAM(ctx, rt, uname, password, clientIP, userAgent)
	}
	return l.authLegacy(uname, password)
}

func (l *login) authLegacy(username, password string) (*LoginResult, error) {
	if constantTimeStrEqual(username, config.AdminUser) && constantTimeStrEqual(password, config.AdminPwd) {
		p := BuildLegacyAdminPrincipal()
		return &LoginResult{
			Token:              config.AdminToken,
			Role:               RoleAdmin,
			MustChangePassword: false,
			User:               ToUserDTO(p.User, nil),
			Principal:          p,
		}, nil
	}
	if config.ReadonlyUser != "" && config.ReadonlyPwd != "" && constantTimeStrEqual(username, config.ReadonlyUser) && constantTimeStrEqual(password, config.ReadonlyPwd) {
		p := BuildLegacyReadonlyPrincipal()
		return &LoginResult{
			Token:              config.ReadonlyToken(),
			Role:               RoleReadonly,
			MustChangePassword: false,
			User:               ToUserDTO(p.User, nil),
			Principal:          p,
		}, nil
	}
	logger.Error("登录失败, 用户名或密码错误")
	return nil, newAuthErr(http.StatusUnauthorized, "登录失败, 用户名或密码错误")
}

func (l *login) authWithIAM(ctx context.Context, rt *HARuntime, username, password, clientIP, userAgent string) (*LoginResult, error) {
	sec := EffectiveSecurityConfig()
	maxAttempts := sec.LoginMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = config.DefaultLoginMaxAttempts
	}
	lockMinutes := sec.LoginLockoutMinutes
	if lockMinutes <= 0 {
		lockMinutes = config.DefaultLoginLockoutMinutes
	}
	lockDur := time.Duration(lockMinutes) * time.Minute
	now := time.Now().UTC()

	ipKey := strings.TrimSpace(clientIP)
	if ipKey == "" {
		ipKey = "unknown"
	}
	rlKey := store.RedisKeyAuthRateLimit("login:" + ipKey + ":" + username)

	// 1. 先检查 Redis 滑动窗口限流（拦截对不存在用户名的爆破与单 IP 高频试探）
	if rt.Redis != nil && rt.Redis.Client() != nil {
		allowed, _, retryAfter, rerr := rt.Redis.AllowSlidingWindow(
			ctx,
			rlKey,
			int64(maxAttempts),
			lockDur,
			fmt.Sprintf("%d-%s", now.UnixNano(), ipKey),
		)
		if rerr == nil && !allowed {
			remMin := int(math.Ceil(retryAfter.Minutes()))
			if remMin < 1 {
				remMin = lockMinutes
			}
			return nil, newAuthErr(http.StatusTooManyRequests, fmt.Sprintf("登录尝试过于频繁，请 %d 分钟后再试", remMin))
		}
	}

	// 2. 查询用户与数据库级锁定状态（跨 IP 防止分布式爆破同一账号）
	u, err := rt.IAM.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			_ = bcrypt.CompareHashAndPassword([]byte(dummyBcryptHash), []byte(password))
			logger.Error("登录失败, 用户名或密码错误")
			return nil, newAuthErr(http.StatusUnauthorized, "登录失败, 用户名或密码错误")
		}
		return nil, err
	}

	if u.Status == store.UserStatusDisabled {
		return nil, newAuthErr(http.StatusForbidden, "账号已被禁用，请联系管理员")
	}
	if u.LockedUntil != nil && u.LockedUntil.After(now) {
		remMin := int(math.Ceil(u.LockedUntil.Sub(now).Minutes()))
		if remMin < 1 {
			remMin = 1
		}
		return nil, newAuthErr(http.StatusTooManyRequests, fmt.Sprintf("登录失败次数过多，账号已锁定，请 %d 分钟后再试", remMin))
	}

	// 3. 校验 bcrypt 密码摘要
	if !VerifyPassword(u.PasswordHash, password) {
		failCount, lockedUntil, ferr := rt.IAM.RecordLoginFailure(ctx, u.ID, maxAttempts, lockDur, now)
		if ferr == nil && lockedUntil != nil {
			remMin := int(math.Ceil(lockedUntil.Sub(now).Minutes()))
			if remMin < 1 {
				remMin = lockMinutes
			}
			return nil, newAuthErr(http.StatusTooManyRequests, fmt.Sprintf("连续登录失败 %d 次，账号已锁定，请 %d 分钟后再试", failCount, remMin))
		}
		logger.Error("登录失败, 用户名或密码错误")
		return nil, newAuthErr(http.StatusUnauthorized, "登录失败, 用户名或密码错误")
	}

	// 4. 登录成功：清理 Redis 限流窗口并恢复锁定过期账号状态
	if rt.Redis != nil && rt.Redis.Client() != nil {
		_ = rt.Redis.Client().Del(ctx, rlKey).Err()
	}
	if err := rt.IAM.RecordLoginSuccess(ctx, u.ID, ipKey, now); err != nil {
		return nil, err
	}
	if u.Status == store.UserStatusLocked {
		if err := rt.IAM.UpdateUserStatus(ctx, u.ID, store.UserStatusActive); err != nil {
			return nil, err
		}
		u.Status = store.UserStatusActive
		u.LockedUntil = nil
		u.FailedLoginCount = 0
		InvalidateUserRBAC(ctx, u.ID)
	}

	// 5. 签发 32 字节 Opaque 会话令牌并解析完整 RBAC Principal
	rawToken, sess, err := CreateSessionForUser(ctx, u, ipKey, userAgent)
	if err != nil {
		return nil, err
	}
	p, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	p.AuthSource = "session"
	p.SessionID = sess.ID

	bindings, _ := rt.IAM.ListUserBindings(ctx, u.ID)
	return &LoginResult{
		Token:              rawToken,
		ExpiresAt:          sess.ExpiresAt.UTC().Format(time.RFC3339),
		Role:               p.CompatRole(),
		MustChangePassword: u.MustChangePassword,
		User:               ToUserDTO(p.User, bindings),
		Principal:          p,
	}, nil
}

func constantTimeStrEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
