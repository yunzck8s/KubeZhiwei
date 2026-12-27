package controller

import (
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// Agent AI agent 管理接口（provider registry 与场景设置）
var Agent agentCtl

type agentCtl struct{}

// available 检查智能诊断服务可用性；不可用时已写响应，返回 false
func (a *agentCtl) available(ctx *gin.Context) bool {
	if service.Agent == nil || !service.Agent.Enabled() {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "智能诊断功能未启用（agent.enabled=false）", "data": nil})
		return false
	}
	if service.Agent.Providers == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "供应商存储未初始化", "data": nil})
		return false
	}
	return true
}

// ListProviders 获取供应商列表（密钥掩码/非归属脱敏回显）+ 内置模板：GET /api/agent/providers
// view=chat（默认）：仅返回当前用户真实有权对话的可见供应商（不泄露 disabled/private/未共享模型）
// view=manage（scope=platform 时默认）：仅平台知微管理员可见，返回全量平台供应商及共享/总池摘要（不含误导性个人 my_quota）
func (a *agentCtl) ListProviders(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	p := middle.GetPrincipal(ctx)
	includePlatform := strings.ToLower(strings.TrimSpace(ctx.Query("include_platform"))) != "false"
	scopeFilter := strings.ToLower(strings.TrimSpace(ctx.Query("scope")))
	view := strings.ToLower(strings.TrimSpace(ctx.Query("view")))
	if view == "" {
		if scopeFilter == "platform" {
			view = "manage"
		} else {
			view = "chat"
		}
	}
	if view != "chat" && view != "manage" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "无效的 view 参数（仅支持 chat 或 manage）", "data": nil})
		return
	}

	if view == "manage" {
		if !isAgentPlatformAdmin(ctx) {
			RespondForbidden(ctx, "仅知微管理员可查看平台治理供应商清单")
			return
		}
		all := service.Agent.Providers.List()
		visible := make([]service.VisibleAgentProvider, 0, len(all))
		for _, item := range all {
			if item.OwnerScope == service.AgentProviderOwnerScopePersonal {
				continue
			}
			var summary *service.ProviderShareSummary
			if service.Agent.Quota != nil {
				summary = service.Agent.Quota.BuildProviderShareSummary(ctx.Request.Context(), &item)
			}
			visible = append(visible, service.VisibleAgentProvider{
				AgentProvider: item,
				Ownership:     "platform",
				OwnerName:     service.ResolveOwnerDisplayName(item.OwnerUserID),
				ShareSummary:  summary,
			})
		}
		ctx.JSON(http.StatusOK, gin.H{
			"msg": "获取供应商列表成功",
			"data": gin.H{
				"providers": visible,
				"templates": service.AgentProviderTemplates(),
			},
		})
		return
	}

	if p == nil {
		all := service.Agent.Providers.List()
		visible := make([]service.VisibleAgentProvider, 0, len(all))
		for _, item := range all {
			if !item.Enabled {
				continue
			}
			ownership := "platform"
			if item.OwnerScope == service.AgentProviderOwnerScopePersonal {
				ownership = "mine"
			} else {
				if !includePlatform || strings.TrimSpace(item.ShareMode) == service.AgentProviderShareModePrivate {
					continue
				}
			}
			visible = append(visible, service.VisibleAgentProvider{
				AgentProvider: item.Masked(),
				Ownership:     ownership,
				OwnerName:     service.ResolveOwnerDisplayName(item.OwnerUserID),
			})
		}
		visible = filterVisibleProvidersByScope(visible, scopeFilter)
		ctx.JSON(http.StatusOK, gin.H{
			"msg": "获取供应商列表成功",
			"data": gin.H{
				"providers": visible,
				"templates": service.AgentProviderTemplates(),
			},
		})
		return
	}
	uid := strings.TrimSpace(p.User.ID)
	visible := service.Agent.Providers.ListVisibleForUser(uid, includePlatform)
	visible = filterVisibleProvidersByScope(visible, scopeFilter)
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取供应商列表成功",
		"data": gin.H{
			"providers": visible,
			"templates": service.AgentProviderTemplates(),
		},
	})
}

func filterVisibleProvidersByScope(items []service.VisibleAgentProvider, scopeFilter string) []service.VisibleAgentProvider {
	if scopeFilter != "personal" && scopeFilter != "mine" && scopeFilter != "platform" {
		return items
	}
	out := make([]service.VisibleAgentProvider, 0, len(items))
	for _, item := range items {
		switch scopeFilter {
		case "personal", "mine":
			if item.Ownership == "mine" {
				out = append(out, item)
			}
		case "platform":
			if item.Ownership == "platform" {
				out = append(out, item)
			}
		}
	}
	return out
}

// CreateProvider 新建供应商（管理员建平台/个人供应商，普通 agent.chat 用户建本人个人供应商）：POST /api/agent/providers
func (a *agentCtl) CreateProvider(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	in := new(service.AgentProvider)
	if err := ctx.ShouldBindJSON(in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	uid := principalUserID(ctx)
	if !isAgentPlatformAdmin(ctx) {
		in.OwnerScope = service.AgentProviderOwnerScopePersonal
		in.OwnerUserID = uid
		if strings.TrimSpace(in.ShareMode) == "" {
			in.ShareMode = service.AgentProviderShareModePrivate
		}
	} else {
		scope := strings.ToLower(strings.TrimSpace(in.OwnerScope))
		if scope == service.AgentProviderOwnerScopePersonal {
			in.OwnerScope = service.AgentProviderOwnerScopePersonal
			in.OwnerUserID = uid
		} else {
			in.OwnerScope = service.AgentProviderOwnerScopePlatform
			in.OwnerUserID = ""
		}
	}
	p, err := service.Agent.Providers.Create(*in)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "创建供应商失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "供应商已创建", "data": p.Masked()})
}

// UpdateProvider 更新供应商：PUT /api/agent/providers?id=p-xxx
// api_key 传空表示保持不变；普通用户仅允许更新本人拥有的个人供应商且禁止提升归属范围。
func (a *agentCtl) UpdateProvider(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	id := ctx.Query("id")
	old, err := service.Agent.Providers.Get(id)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + id, "data": nil})
		return
	}
	if !isProviderOwnerOrAdmin(ctx, old) {
		RespondForbidden(ctx, "仅供应商归属者或管理员可更新该供应商")
		return
	}
	var in struct {
		Name         string                              `json:"name"`
		Template     string                              `json:"template"`
		Logo         string                              `json:"logo"`
		BaseURL      string                              `json:"base_url"`
		APIProtocol  string                              `json:"api_protocol"`
		AuthStyle    string                              `json:"auth_style"`
		APIKey       string                              `json:"api_key"`
		Models       *[]service.AgentModel               `json:"models"`
		Enabled      *bool                               `json:"enabled"`
		ShareMode    *string                             `json:"share_mode"`
		SharedModels *[]string                           `json:"shared_models"`
		ModelPricing *map[string]service.AgentModelPrice `json:"model_pricing"`
	}
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	p, err := service.Agent.Providers.Patch(id, service.AgentProviderPatch{
		Name:         in.Name,
		Template:     in.Template,
		Logo:         in.Logo,
		BaseURL:      in.BaseURL,
		APIProtocol:  in.APIProtocol,
		AuthStyle:    in.AuthStyle,
		APIKey:       in.APIKey,
		Models:       in.Models,
		Enabled:      in.Enabled,
		ShareMode:    in.ShareMode,
		SharedModels: in.SharedModels,
		ModelPricing: in.ModelPricing,
	})
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "更新供应商失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "供应商已更新", "data": p.Masked()})
}

// DeleteProvider 删除供应商：DELETE /api/agent/providers?id=p-xxx
func (a *agentCtl) DeleteProvider(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	id := ctx.Query("id")
	old, err := service.Agent.Providers.Get(id)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + id, "data": nil})
		return
	}
	if !isProviderOwnerOrAdmin(ctx, old) {
		RespondForbidden(ctx, "仅供应商归属者或管理员可删除该供应商")
		return
	}
	if err := service.Agent.Providers.Delete(id); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "删除供应商失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "供应商已删除", "data": nil})
}

// FetchProviderModels 一键获取模型列表：POST /api/agent/providers/fetch-models
// body 为供应商表单当前值 {"id":"p-xxx(可选)", "template":"...", "base_url":"...", "auth_style":"...", "api_key":"..."}；
// 编辑已有供应商且 api_key 留空时，自动安全复用已保存的接口密钥（须通过归属权或管理员校验）。
func (a *agentCtl) FetchProviderModels(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	in := new(service.AgentProvider)
	if err := ctx.ShouldBindJSON(in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(in.ID) != "" {
		old, err := service.Agent.Providers.Get(strings.TrimSpace(in.ID))
		if err != nil {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + in.ID, "data": nil})
			return
		}
		if !isProviderOwnerOrAdmin(ctx, old) {
			RespondForbidden(ctx, "无权使用他人供应商凭据探测模型列表")
			return
		}
		in.OwnerScope = old.OwnerScope
	} else if !isAgentPlatformAdmin(ctx) {
		in.OwnerScope = service.AgentProviderOwnerScopePersonal
	} else if strings.ToLower(strings.TrimSpace(in.OwnerScope)) == service.AgentProviderOwnerScopePersonal {
		in.OwnerScope = service.AgentProviderOwnerScopePersonal
	} else {
		in.OwnerScope = service.AgentProviderOwnerScopePlatform
	}
	resolved, err := service.Agent.Providers.ResolveForModelFetch(*in)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "获取模型列表失败: " + err.Error(), "data": nil})
		return
	}
	models, err := service.FetchAgentProviderModels(resolved)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "获取模型列表失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取模型列表成功", "data": gin.H{"models": models}})
}

// GetSettings 获取场景设置：GET /api/agent/settings
func (a *agentCtl) GetSettings(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取场景设置成功", "data": service.Agent.Providers.Settings()})
}

// UpdateSettings 更新场景设置：PUT /api/agent/settings
// body: {"investigate":{...}, "investigate_fallbacks":[...], "investigate_enabled":..., "remediation":{...}}
func (a *agentCtl) UpdateSettings(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") {
		return
	}
	if !a.available(ctx) {
		return
	}
	in := new(service.AgentSceneSettings)
	if err := ctx.ShouldBindJSON(in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if err := service.Agent.Providers.UpdateSettings(*in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "更新场景设置失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "场景设置已更新", "data": service.Agent.Providers.Settings()})
}
