package middle

import (
	"crypto/subtle"
	"net/http"
	"sort"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// IsAPIPath 判断路径是否属于后端接口面（需要认证、404 应返回 JSON）。
//
// 这是「接口 vs 前端页面」的唯一判定处，同时被 TokenAuth 的放行规则与
// controller.RegisterUIRoutes 的 SPA 兜底复用。
//
// **新增接口一律挂在 /api/ 之下**：凡是不落在这里的路径都会被当作 SPA 页面，
// 未认证也能访问（拿到的是公开的前端外壳，不含数据）。
func IsAPIPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || p == "/api" ||
		p == "/ws" || strings.HasPrefix(p, "/ws/")
}

// publicPaths 精确匹配白名单：这些端点有自己的凭证体系或为探活/静态资源
var publicPaths = map[string]bool{
	"/api/login":                true,
	"/testapi":                  true, // 探活端点（Docker HEALTHCHECK 无 token）
	"/healthz":                  true, // K8s liveness 探活
	"/readyz":                   true, // K8s readiness 探活（PostgreSQL + Valkey + K8s）
	"/api/agent/internal/audit":                        true, // handler 内校验 sidecar 共享 token
	"/api/agent/internal/sessions/:sdkSessionID/entries": true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/artifacts":                    true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/artifacts/recall":             true, // handler 内校验 sidecar 共享 token + MCP Scope HMAC + 实时 IAM
	"/api/agent/internal/subagent-tasks":                   true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/evidence-reviews":                 true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/turns/step-commit":                true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/turns/takeover":                   true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/actions/prepare":                  true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/actions/:actionId/transition":     true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/actions":                          true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/checkpoints":                      true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/external-mcp/catalog":             true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/external-mcp/invoke":              true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/web-access/fetch":                 true, // handler 内 fail-closed 校验 sidecar 共享 token
	"/api/agent/internal/llm-router/:turnToken/*path": true, // handler 内 fail-closed 校验高熵 turnToken + routerToken
	"/api/agent/mcp":                                   true, // handler 内校验 MCP token
	"/api/v1/traces":            true, // handler 内校验 collector_token 或 AdminToken
	"/api/v1/profiles":          true, // handler 内校验 collector_token 或 AdminToken
}

// PublicAPIPaths 返回免 TokenAuth 校验的精确白名单路径（只读拷贝，供路由鉴权契约单测断言）
func PublicAPIPaths() []string {
	out := make([]string, 0, len(publicPaths))
	for p, ok := range publicPaths {
		if ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// TokenAuth 统一认证与 RBAC 路由授权中间件（保留零参签名）。
//
// HA/RBAC 启用时（service.GetHARuntime() != nil && IAM != nil）：
//   - 按 Authorization: Bearer <tok> -> ?ticket= (GETDEL 一次性路径绑定票据) -> ?token= (仅限 Break-glass) 顺序认证；
//   - 依次校验 Break-glass -> PAT (kubea_pat_) -> Session (Valkey + PostgreSQL 回落)；
//   - 注入 *store.Principal 并执行 RoutePolicies() 路由级 RBAC 拦截。
//
// 无数据库兼容模式（HARuntime == nil）：
//   - 支持 ?ticket= 内存一次性票据、Break-glass 令牌、config.AdminToken 与 config.ReadonlyToken()，
//     保持对现有单测的 100% 兼容。
func TokenAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		fullPath := c.FullPath()
		if publicPaths[p] || (fullPath != "" && publicPaths[fullPath]) || !IsAPIPath(p) {
			c.Next()
			return
		}

		principal, authErr, ok := authenticateRequest(c, p)
		if !ok {
			if authErr != nil && service.AuthErrorStatus(authErr) == http.StatusForbidden {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"code": "MUST_CHANGE_PASSWORD",
					"msg":  authErr.Error(),
					"data": nil,
				})
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{
				"msg":  "未登录或登录已失效",
				"data": nil,
			})
			c.Abort()
			return
		}
		SetPrincipal(c, principal)

		if !principal.Breakglass && principal.User.MustChangePassword {
			routePath := firstNonEmptyRoutePath(c.FullPath(), p)
			allowedSelfService := principal.AuthSource == "session" && ((c.Request.Method == http.MethodGet && routePath == "/api/auth/me") ||
				(c.Request.Method == http.MethodPut && routePath == "/api/auth/password") ||
				(c.Request.Method == http.MethodPost && routePath == "/api/auth/logout"))
			if !allowedSelfService {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"code": "MUST_CHANGE_PASSWORD",
					"msg":  "首次登录或密码已重置，请先修改密码",
					"data": nil,
				})
				return
			}
		}

		if principal.AuthSource == "legacy" && principal.CompatRole() == store.CompatRoleReadonly {
			policy, hasPolicy := LookupRoutePolicy(c.Request.Method, firstNonEmptyRoutePath(c.FullPath(), p))
			if !(hasPolicy && policy.Scope == PolicyScopeAuthenticated) && !readonlyAllowed(c.Request.Method, c.FullPath(), p) {
				c.JSON(http.StatusForbidden, gin.H{
					"msg":  "只读账号无权执行此操作",
					"data": nil,
				})
				c.Abort()
				return
			}
			c.Next()
			return
		}

		if !AuthorizeRoute(c, principal) {
			c.JSON(http.StatusForbidden, gin.H{
				"msg":  "无权访问该资源或执行此操作",
				"data": nil,
			})
			c.Abort()
			return
		}
		c.Next()
	}
}

func authenticateRequest(c *gin.Context, reqPath string) (*store.Principal, error, bool) {
	bearer := extractBearerToken(c)
	ticket := strings.TrimSpace(c.Query("ticket"))
	queryTok := strings.TrimSpace(c.Query("token"))

	rt := service.GetHARuntime()
	if rt != nil && rt.IAM != nil {
		if bearer != "" {
			p, err := service.AuthenticateToken(c.Request.Context(), bearer)
			return p, err, err == nil && p != nil
		}
		if ticket != "" {
			p, err := service.ConsumeAuthTicket(c.Request.Context(), ticket, reqPath)
			return p, err, err == nil && p != nil
		}
		if queryTok != "" {
			sec := service.EffectiveSecurityConfig()
			if tokenEqual(queryTok, sec.BreakglassToken) {
				return service.BuildBreakglassPrincipal(), nil, true
			}
		}
		return nil, nil, false
	}

	// 无数据库兼容模式
	if ticket != "" && bearer == "" {
		p, err := service.ConsumeAuthTicket(c.Request.Context(), ticket, reqPath)
		return p, err, err == nil && p != nil
	}
	tok := bearer
	if tok == "" {
		tok = queryTok
	}
	if tok == "" {
		return nil, nil, false
	}
	sec := service.EffectiveSecurityConfig()
	switch {
	case tokenEqual(tok, sec.BreakglassToken):
		return service.BuildBreakglassPrincipal(), nil, true
	case tokenEqual(tok, config.AdminToken):
		return service.BuildLegacyAdminPrincipal(), nil, true
	case tokenEqual(tok, config.ReadonlyToken()):
		return service.BuildLegacyReadonlyPrincipal(), nil, true
	default:
		return nil, nil, false
	}
}

func extractBearerToken(c *gin.Context) string {
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

func firstNonEmptyRoutePath(fullPath, rawPath string) string {
	if strings.TrimSpace(fullPath) != "" {
		return fullPath
	}
	return rawPath
}

// readonlyCtxKey TokenAuth 在只读账号请求上设置的上下文标记
const readonlyCtxKey = "kubea.readonly"

// IsReadonly 当前请求是否来自只读账号（供 handler 裁剪敏感字段）
func IsReadonly(c *gin.Context) bool {
	return c.GetBool(readonlyCtxKey)
}

// tokenEqual 常数时间比较；任一为空视为不匹配
func tokenEqual(got, want string) bool {
	return got != "" && want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// readonlyDeniedGET 只读账号禁止访问的 GET 端点（精确路径或 Gin 路由模板）：方法是 GET 但实际有副作用或暴露敏感数据
var readonlyDeniedGET = map[string]bool{
	"/ws":                                     true, // Pod 终端（exec 进容器）
	"/ws/ssh":                                 true, // 主机 SSH 终端
	"/api/k8s/pod/arthas/upload":              true, // 往 Pod 内推送 Arthas 包
	"/api/k8s/secret/value":                   true, // Secret 明文
	"/api/k8s/dump/download":                  true, // heap dump 可能含内存中的密码/token
	"/api/k8s/dump/url":                       true, // dump 预签名下载链接（同上）
	"/api/k8s/hosts/:id/sftp/list":            true, // 宿主机目录树遍历
	"/api/k8s/hosts/:id/sftp/download":        true, // 宿主机敏感文件下载
	"/api/k8s/hosts/:id/sftp/read":            true, // 宿主机敏感文件读取
	"/api/agent/files/read":                   true, // AI 会话工作区文本读取（可能含排障命令输出与配置）
	"/api/agent/files/download":               true, // AI 会话工作区文件/目录下载
	"/api/agent/files/raw":                    true, // AI 会话工作区原始文件直出
	"/api/agent/schedules/runs/:runId/report": true, // 定时巡检离线 HTML 报告（含集群运维详情，沙箱隔离返回）
}

// ReadonlyDeniedGETPaths 返回只读账号禁止访问的 GET 路径/路由模板（只读拷贝，供路由鉴权契约单测断言）
func ReadonlyDeniedGETPaths() []string {
	out := make([]string, 0, len(readonlyDeniedGET))
	for p, ok := range readonlyDeniedGET {
		if ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// readonlyAllowed 只读账号仅放行 GET/HEAD（排除 readonlyDeniedGET）；
// 一切 POST/PUT/DELETE 均拒绝，包括少数只读语义的 POST（如 AI 对话、节点退役预览），宁严勿宽
func readonlyAllowed(method, fullPath, rawPath string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if readonlyDeniedGET[rawPath] || (fullPath != "" && readonlyDeniedGET[fullPath]) {
		return false
	}
	if strings.HasPrefix(rawPath, "/api/k8s/hosts/") &&
		(strings.HasSuffix(rawPath, "/sftp/list") || strings.HasSuffix(rawPath, "/sftp/download") || strings.HasSuffix(rawPath, "/sftp/read")) {
		return false
	}
	if strings.HasPrefix(rawPath, "/api/agent/schedules/runs/") && strings.HasSuffix(rawPath, "/report") {
		return false
	}
	return true
}
