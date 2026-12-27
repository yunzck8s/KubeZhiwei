package controller

import (
	"errors"
	"github.com/gin-gonic/gin"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
	"strconv"
	"strings"
)

func memoryFailure(c *gin.Context, err error) {
	code, msg := 503, "记忆服务暂不可用，请稍后重试"
	switch {
	case errors.Is(err, store.ErrValidation):
		code, msg = 400, "请检查记忆参数和版本"
	case errors.Is(err, store.ErrNotFound):
		code, msg = 404, "记忆不存在"
	case errors.Is(err, store.ErrConflict):
		code, msg = 409, "记录或设置已变化，请刷新后核对"
	}
	c.JSON(code, gin.H{"msg": msg, "data": nil})
}

func (a *agentCtl) PutSessionMemory(c *gin.Context) {
	if !RequireAgentChatPerm(c) || !a.available(c) {
		return
	}
	uid, ok := resolveSelfUserID(c)
	if !ok {
		return
	}
	sid := c.Param("id")
	sess := service.Agent.Sessions.Get(sid)
	if sess == nil || !service.IsSystemSession(sess) && sess.OwnerUserID != uid {
		memoryFailure(c, store.ErrNotFound)
		return
	}
	if _, ok := RequireAgentSessionRead(c, service.Agent.Sessions, sid); !ok {
		return
	}
	var body struct {
		Disabled *bool `json:"memory_disabled"`
		Expected int64 `json:"expected_revision"`
	}
	if c.ShouldBindJSON(&body) != nil || body.Disabled == nil || body.Expected < 1 {
		memoryFailure(c, store.ErrValidation)
		return
	}
	p, err := service.Agent.MemoryInbox.SessionPolicy(c.Request.Context(), uid, sid, body.Disabled, body.Expected)
	if err != nil {
		memoryFailure(c, err)
		return
	}
	c.JSON(200, gin.H{"msg": "会话记忆设置已保存", "data": p})
}

func (a *agentCtl) memoryOwner(c *gin.Context) (string, bool) {
	if !RequireAgentChatPerm(c) || !a.available(c) {
		return "", false
	}
	if service.Agent.MemoryV2 == nil {
		memoryFailure(c, nil)
		return "", false
	}
	return requirePrincipalUserID(c)
}

// 只在响应副本上断开失效的跳转，修订和删除抑制仍需原始来源。
type memorySourceLink struct {
	session, turn *string
}

type memorySourceLinks []memorySourceLink

func (links *memorySourceLinks) add(session, turn *string) {
	if *session == "" {
		*turn = ""
		return
	}
	*links = append(*links, memorySourceLink{session, turn})
}

func (links *memorySourceLinks) addRecord(r *store.AgentPersonalMemoryRecord) {
	if r != nil {
		links.add(&r.SourceSessionID, &r.SourceTurnID)
	}
}

func (links memorySourceLinks) filter(c *gin.Context, uid string) {
	if len(links) == 0 {
		return
	}
	requested := make(map[string]bool)
	for _, link := range links {
		requested[*link.session] = true
	}
	visible := service.Agent.Sessions.ReadableMemorySources(c.Request.Context(), uid, requested)
	for _, link := range links {
		if !visible[*link.session] {
			*link.session, *link.turn = "", ""
		}
	}
}

func (a *agentCtl) MemoryRevisions(c *gin.Context) {
	uid, ok := a.memoryOwner(c)
	if !ok {
		return
	}
	before, e1 := strconv.ParseInt(c.DefaultQuery("before_revision", "0"), 10, 64)
	limit, e2 := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if e1 != nil || e2 != nil || before < 0 || limit < 1 || limit > 50 {
		memoryFailure(c, store.ErrValidation)
		return
	}
	rows, err := service.Agent.MemoryV2.ListPersonalMemoryRevisions(c.Request.Context(), uid, c.Param("id"), before, limit)
	if err != nil {
		memoryFailure(c, err)
		return
	}
	if rows == nil {
		rows = []store.PersonalMemoryRevision{}
	}
	var sources memorySourceLinks
	for i := range rows {
		row := &rows[i]
		sources.add(&row.SessionID, &row.TurnID)
		sources.addRecord(row.Before)
		sources.addRecord(row.After)
	}
	sources.filter(c, uid)
	c.JSON(200, gin.H{"msg": "个人记忆修订历史", "data": rows})
}

type memoryChange struct {
	Kind        string   `json:"kind"`
	Title       *string  `json:"title"`
	Content     *string  `json:"content"`
	Tags        []string `json:"tags"`
	Cluster     *string  `json:"cluster_scope"`
	Namespace   *string  `json:"namespace_scope"`
	Entity      *string  `json:"entity_key"`
	Expected    int64    `json:"expected_revision"`
	Target      int64    `json:"target_revision"`
	Decision    string   `json:"decision"`
	OperationID string   `json:"operation_id"`
	Confirm     bool     `json:"confirm_content"`
	ExpiresAt   string   `json:"expires_at"`
}

func (a *agentCtl) changeMemory(c *gin.Context, action string) {
	uid, ok := a.memoryOwner(c)
	if !ok {
		return
	}
	var body memoryChange
	if action == "delete" {
		body.Expected, _ = strconv.ParseInt(c.Query("expected_revision"), 10, 64)
	} else if c.ShouldBindJSON(&body) != nil {
		memoryFailure(c, store.ErrValidation)
		return
	}
	if action == "create" && (strings.TrimSpace(body.Kind) == "" || body.Title == nil || strings.TrimSpace(*body.Title) == "" || body.Content == nil || strings.TrimSpace(*body.Content) == "") {
		memoryFailure(c, store.ErrValidation)
		return
	}
	if action != "create" && body.Expected < 1 {
		if _, e := service.Agent.MemoryV2.GetPersonalMemoryV4(c.Request.Context(), uid, c.Param("id")); e != nil {
			memoryFailure(c, e)
			return
		}
		memoryFailure(c, store.ErrValidation)
		return
	}
	ctx := c.Request.Context()
	rec := store.AgentPersonalMemoryRecord{ID: strings.TrimSpace(c.Param("id"))}
	if action == "user_edit" {
		existing, err := service.Agent.MemoryV2.GetPersonalMemoryV4(ctx, uid, rec.ID)
		if err != nil {
			memoryFailure(c, err)
			return
		}
		if existing == nil {
			memoryFailure(c, store.ErrNotFound)
			return
		}
		rec = *existing
	}
	if action == "create" || action == "user_edit" {
		if body.Kind != "" {
			rec.Kind = body.Kind
		}
		if body.Title != nil {
			rec.Title = *body.Title
		}
		if body.Content != nil {
			rec.Content = *body.Content
		}
		if body.Tags != nil {
			rec.Tags = body.Tags
		}
		if body.Cluster != nil {
			rec.ClusterScope = *body.Cluster
		}
		if body.Namespace != nil {
			rec.NamespaceScope = *body.Namespace
		}
		if body.Entity != nil {
			rec.EntityKey = *body.Entity
		}
	}
	if action == "restore" {
		if !body.Confirm {
			memoryFailure(c, store.ErrValidation)
			return
		}
		rec.ExpiresAt = body.ExpiresAt
	}
	op := strings.TrimSpace(body.OperationID)
	if op == "" {
		op = strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	}
	if op != "" {
		op = "http:" + op
	}
	saved, err := service.Agent.MemoryV2.MutatePersonalMemory(ctx, uid, store.PersonalMemoryMutation{
		Record: rec, Action: action, ActorKind: "user", UserConfirmed: true, ExpectedRevision: body.Expected, TargetRevision: body.Target, Decision: body.Decision, OperationID: op,
	})
	if err != nil {
		memoryFailure(c, err)
		return
	}
	if action == "delete" {
		saved = nil
	} else if saved != nil {
		var sources memorySourceLinks
		sources.addRecord(saved)
		sources.filter(c, uid)
	}
	c.JSON(200, gin.H{"msg": "个人记忆已更新", "data": saved})
}

func (a *agentCtl) CreatePersonalMemory(c *gin.Context)  { a.changeMemory(c, "create") }
func (a *agentCtl) UpdatePersonalMemory(c *gin.Context)  { a.changeMemory(c, "user_edit") }
func (a *agentCtl) DeletePersonalMemory(c *gin.Context)  { a.changeMemory(c, "delete") }
func (a *agentCtl) RestoreMemory(c *gin.Context)         { a.changeMemory(c, "restore") }
func (a *agentCtl) RollbackMemory(c *gin.Context)        { a.changeMemory(c, "rollback") }
func (a *agentCtl) ResolveMemoryConflict(c *gin.Context) { a.changeMemory(c, "resolve_conflict") }
