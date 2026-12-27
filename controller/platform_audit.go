package controller

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// AuditCenter 平台操作审计控制器
var AuditCenter auditCenter

type auditCenter struct{}

func parseAuditSourceFilters(rawSource, rawActorType, rawViaAgent string) (source, actorType string, viaAgent *bool) {
	source = store.NormalizeAuditSource(rawSource)
	actorType = strings.TrimSpace(rawActorType)
	if v := strings.ToLower(strings.TrimSpace(rawViaAgent)); v == "true" || v == "1" {
		b := true
		viaAgent = &b
	} else if v == "false" || v == "0" {
		b := false
		viaAgent = &b
	}
	return source, actorType, viaAgent
}

func buildAgentAuditFilter(ctx *gin.Context, page, pageSize int) store.AuditAgentFilter {
	source, actorType, viaAgent := parseAuditSourceFilters(ctx.Query("source"), ctx.Query("actor_type"), ctx.Query("via_agent"))
	return store.AuditAgentFilter{
		SessionID: ctx.Query("session_id"),
		TurnID:    ctx.Query("turn_id"),
		ToolUseID: ctx.Query("tool_use_id"),
		Actor:     ctx.Query("actor"),
		ActorType: actorType,
		ViaAgent:  viaAgent,
		Source:    source,
		Cluster:   ctx.Query("cluster"),
		ToolName:  ctx.Query("tool_name"),
		Decision:  ctx.Query("decision"),
		Keyword:   ctx.Query("keyword"),
		Page:      page,
		PageSize:  pageSize,
	}
}

// ListPlatformAudit 查询平台人工写操作与敏感读取审计记录
// GET /api/audit/platform?keyword=&method=&kind=&actor=&cluster=&source=&session_id=&turn_id=&tool_use_id=&tool_name=&page=&page_size=
func (a *auditCenter) ListPlatformAudit(c *gin.Context) {
	keyword := c.Query("keyword")
	method := c.Query("method")
	kind := c.Query("kind")
	actor := c.Query("actor")
	cluster := c.Query("cluster")
	source, actorType, viaAgent := parseAuditSourceFilters(c.Query("source"), c.Query("actor_type"), c.Query("via_agent"))
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("page_size"))

	if service.PlatformAudit == nil {
		c.JSON(http.StatusOK, gin.H{
			"msg": "ok",
			"data": gin.H{
				"total": 0,
				"items": []service.PlatformAuditEntry{},
			},
		})
		return
	}

	total, items := service.PlatformAudit.ListWithFilter(store.AuditPlatformFilter{
		Keyword:   keyword,
		Method:    method,
		Kind:      kind,
		Actor:     actor,
		ActorType: actorType,
		ViaAgent:  viaAgent,
		Source:    source,
		SessionID: c.Query("session_id"),
		TurnID:    c.Query("turn_id"),
		ToolUseID: c.Query("tool_use_id"),
		ToolName:  c.Query("tool_name"),
		Cluster:   cluster,
		Page:      page,
		PageSize:  pageSize,
	})
	c.JSON(http.StatusOK, gin.H{
		"msg": "ok",
		"data": gin.H{
			"total": total,
			"items": items,
		},
	})
}
