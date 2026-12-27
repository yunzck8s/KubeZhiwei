package middle

import (
	"bytes"
	"io"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

const auditBodySnapshotLimit = 256 * 1024

type limitedBodyReader struct {
	io.Reader
	io.Closer
}

// PlatformAuditMiddleware 拦截人工写操作与敏感读取接口并写入平台操作审计日志
func PlatformAuditMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/agent/internal/llm-router/") {
			c.Next()
			return
		}
		var snapshot []byte
		contentType := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
		skipBodySnapshot := strings.HasPrefix(c.Request.URL.Path, "/api/agent/memories/") ||
			strings.HasPrefix(c.Request.URL.Path, "/api/agent/memory/") ||
			strings.HasPrefix(c.Request.URL.Path, "/api/agent/experiences") ||
			strings.HasPrefix(contentType, "multipart/form-data") ||
			strings.HasPrefix(contentType, "application/octet-stream") ||
			(strings.Contains(c.Request.URL.Path, "/api/market/packages/uploads/") && strings.Contains(c.Request.URL.Path, "/parts/"))
		if c.Request.Body != nil && !skipBodySnapshot &&
			(c.Request.Method == "POST" || c.Request.Method == "PUT" || c.Request.Method == "DELETE") {
			origBody := c.Request.Body
			raw, err := io.ReadAll(io.LimitReader(origBody, auditBodySnapshotLimit))
			if err == nil {
				snapshot = raw
				c.Request.Body = limitedBodyReader{
					Reader: io.MultiReader(bytes.NewReader(raw), origBody),
					Closer: origBody,
				}
			}
		}

		// 短时 WS/SSE 票据签发属于高频无状态凭证派生，不记入人工变更审计（实际连接目标如 /ws、/ws/ssh 已单独审计）
		if c.Request.URL.Path == "/api/auth/ticket" {
			c.Next()
			return
		}

		fullPath := c.FullPath()
		action, kind, ns, name, shouldAudit := service.ClassifyAuditRequestWithRoute(
			c.Request.Method,
			fullPath,
			c.Request.URL.Path,
			c.Request.URL.Query(),
			snapshot,
		)
		if !shouldAudit {
			c.Next()
			return
		}

		start := time.Now()
		c.Next()

		if fullPath == "" && c.Writer.Status() == 404 {
			return
		}

		userID, actor := PrincipalActor(c)
		actorType := ""
		viaAgent := false
		sessionID := ""
		turnID := ""
		toolUseID := ""
		if actor != "" {
			actorType = service.AuditActorTypeHuman
		}
		if actor == "" && c.Request.URL.Path == "/api/login" {
			actor = service.ExtractJSONFieldString(snapshot, "username", "UserName")
			if actor != "" {
				actorType = service.AuditActorTypeHuman
			}
		}
		isInternalAgentPath := strings.HasPrefix(c.Request.URL.Path, "/api/agent/internal/") || c.Request.URL.Path == "/api/agent/mcp"
		if actor == "" && isInternalAgentPath {
			if scopeTok := strings.TrimSpace(c.GetHeader("X-Kubea-MCP-Scope")); scopeTok != "" {
				if verified, verr := service.VerifyAgentMCPScopeToken(service.AgentMCPScopeSigningSecret(service.Agent), scopeTok); verr == nil && verified != nil {
					userID = strings.TrimSpace(verified.UserID)
					actor = strings.TrimSpace(verified.Actor)
					if actor == "" {
						actor = userID
					}
					sessionID = strings.TrimSpace(verified.SessionID)
					turnID = strings.TrimSpace(verified.TurnID)
					toolUseID = strings.TrimSpace(c.GetHeader("X-Kubea-Tool-Use-Id"))
					viaAgent = true
					if strings.TrimSpace(verified.SystemKind) != "" {
						actorType = service.AuditActorTypeSystem
						if actor == "" {
							actor = "system:" + strings.TrimSpace(verified.SystemKind)
						}
					} else {
						actorType = service.AuditActorTypeHumanViaAI
					}
				}
			}
			if actor == "" {
				actor = "service:unattributed"
				actorType = service.AuditActorTypeService
				viaAgent = false
			}
		}
		if actor == "" {
			token := extractBearerToken(c)
			if token == "" {
				token = strings.TrimSpace(c.Query("token"))
			}
			switch {
			case tokenEqual(token, config.ReadonlyToken()):
				actor = "readonly"
				actorType = service.AuditActorTypeHuman
			case tokenEqual(token, config.AdminToken):
				actor = "admin"
				actorType = service.AuditActorTypeHuman
			default:
				actor = "anonymous"
				actorType = service.AuditActorTypeHuman
			}
		}

		rawCluster, _ := service.ExtractClusterAndNamespace(c.Request.URL.Query(), snapshot)
		cluster := strings.TrimSpace(rawCluster)
		if sessionID == "" {
			if fullPath == "/api/agent/sessions/:id/log-exports/:refId/download" {
				sessionID = strings.TrimSpace(c.Param("id"))
			} else if strings.HasPrefix(c.Request.URL.Path, "/api/agent/sessions/") &&
				strings.Contains(c.Request.URL.Path, "/log-exports/") &&
				strings.HasSuffix(c.Request.URL.Path, "/download") {
				rest := strings.TrimPrefix(c.Request.URL.Path, "/api/agent/sessions/")
				if idx := strings.IndexByte(rest, '/'); idx > 0 {
					sessionID = strings.TrimSpace(rest[:idx])
				}
			}
		}
		durationMs := time.Since(start).Milliseconds()

		entry := service.PlatformAuditEntry{
			Ts:         start.UTC().Format(time.RFC3339),
			UserID:     userID,
			Actor:      actor,
			ActorType:  actorType,
			ViaAgent:   viaAgent,
			SessionID:  sessionID,
			TurnID:     turnID,
			ToolUseID:  toolUseID,
			ClientIP:   c.ClientIP(),
			Method:     c.Request.Method,
			Path:       c.Request.URL.Path,
			Action:     action,
			Cluster:    cluster,
			Kind:       kind,
			Namespace:  ns,
			Name:       name,
			Status:     c.Writer.Status(),
			DurationMs: durationMs,
		}

		if service.PlatformAudit != nil {
			service.PlatformAudit.Append(entry)
			return
		}
		service.AppendPlatformAuditAsync(entry)
	}
}
