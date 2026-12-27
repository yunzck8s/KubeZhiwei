package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *AgentService) registerMemoryTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "personal_memory_list",
		Description: "列出当前用户私有记忆（Layer 3）。可按 kind（instruction/note）、keyword 关键词与 tags 标签过滤。",
	}, s.toolPersonalMemoryList)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "personal_memory_read",
		Description: "读取当前用户的单条私有记忆详情（需提供 memory_id）。",
	}, s.toolPersonalMemoryRead)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "search_troubleshooting_experience",
		Description: "检索团队排障经验库（Layer 2，默认检索已发布经验）。支持按关键词与分类筛选，或传入 experience_id 读取单条详情并记录显式引用事件。",
	}, s.toolSearchTroubleshootingExperience)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "personal_memory_write",
		Description: "仅凭本轮用户原话 evidence_quote 或实际核验结果 evidence_tool_use_id 创建、纠正或补充个人记忆。content 必须与 evidence_quote 逐字一致，不得改写；entity_key 用斜杠分段路径（如 preference/属性、workflow/属性、project/标识/alias、service/服务名/alias），不得含值。更新需 expected_revision 和 reason，版本冲突请用户核对，不能换 ID 重建。",
	}, s.toolPersonalMemoryWrite)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "personal_memory_delete",
		Description: "按本人明确请求软失效一条记忆，需要当前版本、原因和本轮用户原话，不永久删除。",
	}, s.toolPersonalMemoryDelete)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name:        "propose_troubleshooting_experience",
		Description: "将排障结论沉淀为团队经验草稿（draft）并自动脱敏凭据后通知前端审阅发布（仅交互会话可用）。",
	}, s.toolProposeTroubleshootingExperience)
}

type agentPersonalMemoryListInput struct {
	Kind    string   `json:"kind,omitempty" jsonschema:"可选分类：instruction | note"`
	Keyword string   `json:"keyword,omitempty" jsonschema:"可选关键词过滤（匹配标题/正文/标签）"`
	Tags    []string `json:"tags,omitempty" jsonschema:"可选标签过滤（需同时命中全部指定标签）"`
}

type agentPersonalMemoryReadInput struct {
	MemoryID string `json:"memory_id" jsonschema:"个人记忆 ID，必填"`
}

type agentSearchExperienceInput struct {
	ExperienceID string `json:"experience_id,omitempty" jsonschema:"可选单条经验 ID；传入时执行精确详情读取并幂等记录引用事件"`
	Keyword      string `json:"keyword,omitempty" jsonschema:"关键词过滤（匹配标题/现象/根因/方案）"`
	Category     string `json:"category,omitempty" jsonschema:"可选分类过滤"`
	Status       string `json:"status,omitempty" jsonschema:"状态过滤，默认 published"`
	Limit        int    `json:"limit,omitempty" jsonschema:"返回数量上限，默认 20，最大 50"`
}

type agentPersonalMemoryWriteInput struct {
	Action            string   `json:"action,omitempty" jsonschema:"create、correct 或 extend"`
	EntityKey         string   `json:"entity_key,omitempty" jsonschema:"稳定事实键（斜杠分段，不得含值）：全局偏好/约定用 preference/<属性> 或 workflow/<属性>（cluster_scope/namespace_scope 留空）；项目/业务别名用 project/<标识>/alias 或 alias/<标识>；K8s 服务别名用 service/<服务名>/alias（须带 cluster_scope 与 namespace_scope）"`
	ClusterScope      string   `json:"cluster_scope,omitempty" jsonschema:"适用集群名；全局偏好/约定和未指定集群的项目别名必须留空"`
	NamespaceScope    string   `json:"namespace_scope,omitempty" jsonschema:"适用命名空间；仅当原文明确指定时填写，且必须同时填写 cluster_scope"`
	EvidenceQuote     string   `json:"evidence_quote,omitempty" jsonschema:"本轮用户逐字原话（完整事实子句，含否定/对象/数字/单位），须与 content 一致"`
	EvidenceToolUseID string   `json:"evidence_tool_use_id,omitempty"`
	ExpectedRevision  int64    `json:"expected_revision,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	ID                string   `json:"id,omitempty" jsonschema:"更新已有记忆时填写 ID，新建留空"`
	Kind              string   `json:"kind,omitempty" jsonschema:"分类：instruction | note，默认 note"`
	Title             string   `json:"title" jsonschema:"记忆标题，必填"`
	Content           string   `json:"content" jsonschema:"记忆正文，必填；须与 evidence_quote 逐字一致，直接复制本轮用户原话，不得改写或总结"`
	Tags              []string `json:"tags,omitempty" jsonschema:"可选标签列表"`
}

type agentPersonalMemoryDeleteInput struct {
	ExpectedRevision int64  `json:"expected_revision"`
	EvidenceQuote    string `json:"evidence_quote"`
	Reason           string `json:"reason"`
	MemoryID         string `json:"memory_id" jsonschema:"要删除的个人记忆 ID，必填"`
}

type agentProposeExperienceInput struct {
	Title        string   `json:"title" jsonschema:"排障经验标题，必填"`
	Category     string   `json:"category,omitempty" jsonschema:"分类，如 kubernetes / network / database / middleware"`
	Symptoms     string   `json:"symptoms" jsonschema:"故障现象与关键报错，必填"`
	RootCause    string   `json:"root_cause" jsonschema:"根因定位结论，必填"`
	Resolution   string   `json:"resolution" jsonschema:"标准处置步骤与验证方案，必填"`
	ClusterScope string   `json:"cluster_scope,omitempty" jsonschema:"适用集群范围，留空表示通用"`
	Tags         []string `json:"tags,omitempty" jsonschema:"可选标签列表"`
}

func (s *AgentService) toolPersonalMemoryList(ctx context.Context, _ *mcp.CallToolRequest, in agentPersonalMemoryListInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "personal_memory_list", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	if strings.TrimSpace(dec.UserID) == "" || dec.isSystem() {
		return s.toolResult(map[string]any{"items": []any{}, "total": 0})
	}
	items, err := s.MemoryV2.ListPersonalMemoriesV4(ctx, dec.UserID, in.Kind, "active")
	if err != nil {
		return agentToolError("查询个人记忆失败: %v", err)
	}
	cluster, ns := memoryScope(dec.Scope, dec.Principal, "")
	items = FilterPersonalMemories(personalForScope(items, cluster, ns, time.Now()), in.Keyword, in.Tags)
	for i := range items {
		items[i].SourceSessionID, items[i].SourceTurnID = "", ""
	}
	return s.toolResult(map[string]any{"items": items, "total": len(items)})
}

func (s *AgentService) toolPersonalMemoryRead(ctx context.Context, _ *mcp.CallToolRequest, in agentPersonalMemoryReadInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "personal_memory_read", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return agentToolError("memory_id 不能为空")
	}
	if strings.TrimSpace(dec.UserID) == "" || dec.isSystem() {
		return agentToolError("当前会话无个人记忆归属")
	}
	item, err := s.MemoryV2.GetPersonalMemoryV4(ctx, dec.UserID, in.MemoryID)
	cluster, ns := memoryScope(dec.Scope, dec.Principal, "")
	if err != nil || item == nil || !store.PersonalMemoryUsable(*item, time.Now()) || !memoryScopeMatches(item.ClusterScope, item.NamespaceScope, cluster, ns) {
		return agentToolError("记忆不存在或已失效")
	}
	out := *item
	out.SourceSessionID, out.SourceTurnID = "", ""
	return s.toolResult(&out)
}

func (s *AgentService) toolSearchTroubleshootingExperience(ctx context.Context, _ *mcp.CallToolRequest, in agentSearchExperienceInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "search_troubleshooting_experience", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = store.ExperienceStatusPublished
	}
	if status != store.ExperienceStatusPublished {
		return agentToolError("仅允许检索已发布且适用的经验")
	}
	cluster, ns := memoryScope(dec.Scope, dec.Principal, "")
	if eid := strings.TrimSpace(in.ExperienceID); eid != "" {
		rec, err := s.MemoryV2.GetExperience(ctx, eid)
		if err != nil || rec == nil {
			return agentToolError("读取排障经验详情失败: %v", err)
		}
		if !experienceApplicable(*rec, cluster, ns, time.Now()) {
			return agentToolError("该经验已失效或不适用")
		}
		sessionID, turnID := "", ""
		if dec.Scope != nil {
			sessionID = strings.TrimSpace(dec.Scope.SessionID)
			turnID = strings.TrimSpace(dec.Scope.TurnID)
		}
		refUID := strings.TrimSpace(dec.UserID)
		if refUID == "" {
			refUID = "system"
		}
		if s.MemoryHybrid != nil {
			_, _ = s.MemoryHybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
				ExperienceID: rec.ID, Revision: rec.Revision,
				UserID:    refUID,
				SessionID: sessionID,
				TurnID:    turnID,
				EventType: store.MemoryRefEventDetailRead,
			})
		} else {
			_, _ = s.MemoryV2.RecordExperienceReference(ctx, store.ExperienceReferenceEvent{
				ExperienceID: rec.ID, Revision: rec.Revision,
				UserID:    refUID,
				SessionID: sessionID,
				TurnID:    turnID,
				EventType: store.MemoryRefEventDetailRead,
			})
		}
		return s.toolResult(map[string]any{"experience": rec, "referenced": true})
	}
	limit := in.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	filter := store.ExperienceListFilter{
		Status: status, Diagnostic: true, ClusterScope: cluster, NamespaceScope: ns,
		Category:          in.Category,
		Keyword:           in.Keyword,
		EnforceVisibility: true,
		ViewerUserID:      strings.TrimSpace(dec.UserID),
		Limit:             limit,
	}
	var items []store.AgentTroubleshootingExperienceRecord
	var err error
	if strings.TrimSpace(in.Keyword) != "" && s.MemoryHybrid != nil {
		items, err = s.MemoryHybrid.SearchExperiencesHybridExplicit(ctx, filter)
	} else {
		items, err = s.MemoryV2.SearchExperiencesFiltered(ctx, filter)
	}
	if err != nil {
		return agentToolError("检索排障经验失败: %v", err)
	}
	return s.toolResult(map[string]any{"items": items, "total": len(items)})
}

func (s *AgentService) toolPersonalMemoryWrite(ctx context.Context, _ *mcp.CallToolRequest, in agentPersonalMemoryWriteInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "personal_memory_write", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if dec.isSystem() {
		return agentToolError("权限不足: 无人值守系统会话禁止写入个人记忆")
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	uid := strings.TrimSpace(dec.UserID)
	if uid == "" {
		return agentToolError("缺少当前用户身份，无法写入个人记忆")
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Content) == "" {
		return agentToolError("title 与 content 均不能为空")
	}
	return s.applyToolMemory(ctx, dec, in)
}

func (s *AgentService) toolPersonalMemoryDelete(ctx context.Context, _ *mcp.CallToolRequest, in agentPersonalMemoryDeleteInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "personal_memory_delete", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if dec.isSystem() {
		return agentToolError("权限不足: 无人值守系统会话禁止删除个人记忆")
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	uid := strings.TrimSpace(dec.UserID)
	if uid == "" {
		return agentToolError("缺少当前用户身份，无法删除个人记忆")
	}
	if strings.TrimSpace(in.MemoryID) == "" {
		return agentToolError("memory_id 不能为空")
	}
	return s.applyToolMemory(ctx, dec, agentPersonalMemoryWriteInput{Action: "invalidate", ID: in.MemoryID, ExpectedRevision: in.ExpectedRevision, Reason: in.Reason, EvidenceQuote: in.EvidenceQuote})
}

func (s *AgentService) toolProposeTroubleshootingExperience(ctx context.Context, _ *mcp.CallToolRequest, in agentProposeExperienceInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "propose_troubleshooting_experience", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if dec.isSystem() {
		return agentToolError("权限不足: 无人值守系统会话禁止提交经验提案")
	}
	if s.MemoryV2 == nil {
		return agentToolError("MemoryV2 服务未初始化")
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Symptoms) == "" ||
		strings.TrimSpace(in.RootCause) == "" || strings.TrimSpace(in.Resolution) == "" {
		return agentToolError("title、symptoms、root_cause、resolution 均不能为空")
	}
	sessionID := ""
	turnID := ""
	if dec.Scope != nil {
		sessionID = strings.TrimSpace(dec.Scope.SessionID)
		turnID = strings.TrimSpace(dec.Scope.TurnID)
	}
	created, err := s.MemoryV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title:           strings.TrimSpace(in.Title),
		Category:        strings.TrimSpace(in.Category),
		Symptoms:        in.Symptoms,
		RootCause:       in.RootCause,
		Resolution:      in.Resolution,
		ClusterScope:    strings.TrimSpace(in.ClusterScope),
		Tags:            in.Tags,
		Status:          store.ExperienceStatusDraft,
		AuthorUserID:    strings.TrimSpace(dec.UserID),
		AuthorName:      strings.TrimSpace(dec.Actor),
		SourceSessionID: sessionID,
		SourceKind:      store.MemorySourceKindAgentPropose,
	})
	if err != nil {
		return agentToolError("提交排障经验草稿失败: %v", err)
	}

	if s.Broker != nil && sessionID != "" && turnID != "" {
		if raw, merr := json.Marshal(map[string]any{
			"experience_id": created.ID,
			"experience":    created,
		}); merr == nil {
			s.Broker.PublishEvent(ctx, sessionID, turnID, "experience_proposed", raw)
		}
	}

	return s.toolResult(map[string]any{
		"proposed":      true,
		"experience_id": created.ID,
		"status":        created.Status,
		"experience":    created,
	})
}
