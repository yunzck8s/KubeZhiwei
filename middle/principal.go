package middle

import (
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

const principalCtxKey = "kubea.principal"

// SetPrincipal 将当前请求的已认证 RBAC 主体写入 Gin 上下文，并同步兼容旧版 readonly 标记
func SetPrincipal(c *gin.Context, p *store.Principal) {
	if c == nil {
		return
	}
	if p == nil {
		c.Set(principalCtxKey, nil)
		c.Set(readonlyCtxKey, false)
		return
	}
	p.Normalize()
	c.Set(principalCtxKey, p)
	c.Set(readonlyCtxKey, p.CompatRole() == store.CompatRoleReadonly)
}

// GetPrincipal 从 Gin 上下文提取当前请求的已认证 RBAC 主体（未认证时返回 nil）
func GetPrincipal(c *gin.Context) *store.Principal {
	if c == nil {
		return nil
	}
	v, ok := c.Get(principalCtxKey)
	if !ok || v == nil {
		return nil
	}
	p, _ := v.(*store.Principal)
	return p
}

// HasPrincipal 判断当前请求是否已注入非空 RBAC 主体
func HasPrincipal(c *gin.Context) bool {
	return GetPrincipal(c) != nil
}

// PrincipalActor 返回审计落库所需的用户 ID 与用户名；未注入主体时返回空与匿名标识
func PrincipalActor(c *gin.Context) (userID, actor string) {
	p := GetPrincipal(c)
	if p == nil {
		return "", ""
	}
	if p.Breakglass {
		id := p.User.ID
		if id == "" {
			id = "breakglass"
		}
		name := p.User.Username
		if name == "" {
			name = "breakglass-admin"
		}
		return id, name
	}
	return p.User.ID, p.User.Username
}
