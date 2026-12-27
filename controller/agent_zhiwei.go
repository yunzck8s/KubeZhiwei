package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

func principalUserID(ctx *gin.Context) string {
	if p := middle.GetPrincipal(ctx); p != nil {
		return strings.TrimSpace(p.User.ID)
	}
	return ""
}

func requirePrincipalUserID(ctx *gin.Context) (string, bool) {
	uid := principalUserID(ctx)
	if uid == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"msg": "未登录或无法识别当前用户身份", "data": nil})
		return "", false
	}
	return uid, true
}

func principalActorName(ctx *gin.Context) string {
	if p := middle.GetPrincipal(ctx); p != nil {
		if name := strings.TrimSpace(p.User.DisplayName); name != "" {
			return name
		}
		if name := strings.TrimSpace(p.User.Username); name != "" {
			return name
		}
		return strings.TrimSpace(p.User.ID)
	}
	return ""
}

func isAgentPlatformAdmin(ctx *gin.Context) bool {
	p := middle.GetPrincipal(ctx)
	if p == nil {
		return true
	}
	return p.IsSuperAdmin || p.Breakglass || p.HasPlatformPerm("agent.settings.manage")
}

func isProviderOwnerOrAdmin(ctx *gin.Context, prov *service.AgentProvider) bool {
	if prov == nil {
		return false
	}
	p := middle.GetPrincipal(ctx)
	if p == nil {
		return true
	}
	uid := strings.TrimSpace(p.User.ID)
	if prov.OwnerScope == service.AgentProviderOwnerScopePersonal {
		// 个人供应商严格私有：即使 super_admin / breakglass / agent.settings.manage 也不得越权访问或篡改他人个人供应商
		return uid != "" && prov.OwnerUserID == uid
	}
	return p.IsSuperAdmin || p.Breakglass || p.HasPlatformPerm("agent.settings.manage")
}

// InternalLLMRouter Go 零翻译 Anthropic LLM 协议透传路由：ANY /api/agent/internal/llm-router/:turnToken/*path
func (a *agentCtl) InternalLLMRouter(ctx *gin.Context) {
	if service.Agent == nil || !service.Agent.Enabled() || service.Agent.LLMRouter == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "authentication_error",
				"message": "internal llm router unavailable",
			},
		})
		return
	}
	service.Agent.LLMRouter.ServeHTTPProxy(ctx.Writer, ctx.Request, ctx.Param("turnToken"), ctx.Param("path"))
}

// GetProviderSharing 获取供应商共享与配额池配置：GET /api/agent/providers/:id/sharing
func (a *agentCtl) GetProviderSharing(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	prov, err := service.Agent.Providers.Get(id)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + id, "data": nil})
		return
	}
	if !isProviderOwnerOrAdmin(ctx, prov) {
		RespondForbidden(ctx, "仅供应商归属者或管理员可查看共享配置")
		return
	}
	var pool *store.AgentProviderQuotaPoolRecord
	type providerShareDTO struct {
		store.AgentProviderShareRecord
		TargetUserName string `json:"target_user_name,omitempty"`
	}
	shares := make([]providerShareDTO, 0)
	if service.Agent.Quota != nil {
		pool, _ = service.Agent.Quota.GetQuotaPool(ctx.Request.Context(), id)
		if list, lerr := service.Agent.Quota.ListProviderShares(ctx.Request.Context(), id); lerr == nil {
			for i := range list {
				shares = append(shares, providerShareDTO{
					AgentProviderShareRecord: list[i],
					TargetUserName:           service.ResolveOwnerDisplayName(list[i].TargetUserID),
				})
			}
		}
	}
	sharedModels := prov.SharedModels
	if sharedModels == nil {
		sharedModels = []string{}
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取供应商共享配置成功",
		"data": gin.H{
			"share_mode":    prov.ShareMode,
			"shared_models": sharedModels,
			"pool":          pool,
			"shares":        shares,
		},
	})
}

type putProviderSharingPayload struct {
	ShareMode    string                              `json:"share_mode"`
	SharedModels *[]string                           `json:"shared_models"`
	Pool         *store.AgentProviderQuotaPoolRecord `json:"pool"`
	Shares       []store.AgentProviderShareRecord    `json:"shares"`
}

// PutProviderSharing 更新供应商共享与配额配置：PUT /api/agent/providers/:id/sharing
func (a *agentCtl) PutProviderSharing(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	prov, err := service.Agent.Providers.Get(id)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + id, "data": nil})
		return
	}
	if !isProviderOwnerOrAdmin(ctx, prov) {
		RespondForbidden(ctx, "仅供应商归属者或管理员可修改共享配置")
		return
	}
	var in putProviderSharingPayload
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	targetMode := strings.ToLower(strings.TrimSpace(in.ShareMode))
	if targetMode == "" {
		targetMode = strings.TrimSpace(prov.ShareMode)
		if targetMode == "" {
			if prov.OwnerScope == service.AgentProviderOwnerScopePersonal {
				targetMode = service.AgentProviderShareModePrivate
			} else {
				targetMode = service.AgentProviderShareModeAllUsers
			}
		}
	}
	switch targetMode {
	case service.AgentProviderShareModePrivate, service.AgentProviderShareModeSpecificUsers, service.AgentProviderShareModeAllUsers:
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "无效的共享模式: " + targetMode, "data": nil})
		return
	}

	replaceShares := in.Shares != nil
	var filteredShares []store.AgentProviderShareRecord
	if replaceShares {
		filteredShares = make([]store.AgentProviderShareRecord, 0, len(in.Shares))
		for _, sh := range in.Shares {
			targetUID := strings.TrimSpace(sh.TargetUserID)
			if prov.OwnerScope == service.AgentProviderOwnerScopePersonal && prov.OwnerUserID != "" && targetUID == prov.OwnerUserID {
				ctx.JSON(http.StatusBadRequest, gin.H{"msg": "个人供应商归属者本人不占共享配额，无需添加到共享规则列表", "data": nil})
				return
			}
			if (targetMode == service.AgentProviderShareModePrivate || targetMode == service.AgentProviderShareModeSpecificUsers) && targetUID == "*" {
				continue
			}
			sh.TargetUserID = targetUID
			filteredShares = append(filteredShares, sh)
		}
	} else if (targetMode == service.AgentProviderShareModePrivate || targetMode == service.AgentProviderShareModeSpecificUsers) && service.Agent.Quota != nil {
		// 切换至私有/指定成员但未显式传入 shares 时，主动剔除遗留 "*" 全员通配规则
		if existing, lerr := service.Agent.Quota.ListProviderShares(ctx.Request.Context(), id); lerr == nil {
			hasWildcard := false
			kept := make([]store.AgentProviderShareRecord, 0, len(existing))
			for _, old := range existing {
				if old.TargetUserID == "*" {
					hasWildcard = true
					continue
				}
				kept = append(kept, old)
			}
			if hasWildcard {
				replaceShares = true
				filteredShares = kept
			}
		}
	}

	var savedPool *store.AgentProviderQuotaPoolRecord
	type providerShareDTO struct {
		store.AgentProviderShareRecord
		TargetUserName string `json:"target_user_name,omitempty"`
	}
	savedShares := make([]providerShareDTO, 0)
	if service.Agent.Quota != nil && (in.Pool != nil || replaceShares) {
		var savedList []store.AgentProviderShareRecord
		savedPool, savedList, err = service.Agent.Quota.ReplaceProviderSharing(ctx.Request.Context(), id, in.Pool, replaceShares, filteredShares)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "保存共享配额配置失败: " + err.Error(), "data": nil})
			return
		}
		for i := range savedList {
			savedShares = append(savedShares, providerShareDTO{
				AgentProviderShareRecord: savedList[i],
				TargetUserName:           service.ResolveOwnerDisplayName(savedList[i].TargetUserID),
			})
		}
	} else if service.Agent.Quota != nil {
		savedPool, _ = service.Agent.Quota.GetQuotaPool(ctx.Request.Context(), id)
		if list, lerr := service.Agent.Quota.ListProviderShares(ctx.Request.Context(), id); lerr == nil {
			for i := range list {
				savedShares = append(savedShares, providerShareDTO{
					AgentProviderShareRecord: list[i],
					TargetUserName:           service.ResolveOwnerDisplayName(list[i].TargetUserID),
				})
			}
		}
	}

	updatedProv, err := service.Agent.Providers.Patch(id, service.AgentProviderPatch{
		ShareMode:    &targetMode,
		SharedModels: in.SharedModels,
	})
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "更新共享范围失败: " + err.Error(), "data": nil})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg": "供应商共享配置已更新",
		"data": gin.H{
			"share_mode":    updatedProv.ShareMode,
			"shared_models": updatedProv.SharedModels,
			"pool":          savedPool,
			"shares":        savedShares,
		},
	})
}

// GetProviderUsageAnalytics 获取供应商共享用量分析：GET /api/agent/providers/:id/usage
func (a *agentCtl) GetProviderUsageAnalytics(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	prov, err := service.Agent.Providers.Get(id)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "供应商不存在: " + id, "data": nil})
		return
	}
	if !isProviderOwnerOrAdmin(ctx, prov) {
		RespondForbidden(ctx, "仅供应商归属者或管理员可查看用量分析")
		return
	}
	if service.Agent.Quota == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "Quota 服务未初始化", "data": nil})
		return
	}
	var since *time.Time
	period := strings.TrimSpace(ctx.Query("period"))
	rawDays := strings.TrimSpace(ctx.Query("days"))
	if period != "" {
		since = service.QuotaPeriodStart(period, time.Now().UTC())
	} else if rawDays != "" {
		if days, derr := strconv.Atoi(rawDays); derr == nil && days > 0 {
			t := time.Now().UTC().AddDate(0, 0, -days)
			since = &t
			period = fmt.Sprintf("%dd", days)
		}
	}
	analytics, err := service.Agent.Quota.GetOwnerShareAnalytics(ctx.Request.Context(), id, since)
	if err != nil {
		logger.Warn("查询供应商用量分析失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "查询用量分析失败，请稍后重试", "data": nil})
		return
	}
	if period == "" {
		if analytics.Pool != nil && analytics.Pool.Enabled && analytics.Pool.Period != "" {
			period = analytics.Pool.Period
		} else {
			period = store.AgentQuotaPeriodTotal
		}
	}
	currency := analytics.Total.CostCurrency
	if currency == "" {
		currency = store.AgentQuotaCurrencyCNY
	}
	users := make([]gin.H, 0, len(analytics.Users))
	for _, u := range analytics.Users {
		users = append(users, gin.H{
			"user_id":            u.UserID,
			"username":           u.UserName,
			"display_name":       u.UserName,
			"input_tokens":       u.InputTokens,
			"cache_read_tokens":  u.CacheReadTokens,
			"cache_write_tokens": u.CacheWriteTokens,
			"output_tokens":      u.OutputTokens,
			"weighted_tokens":    u.WeightedTokens,
			"cost_amount":        u.CostAmount,
			"cost_currency":      u.CostCurrency,
			"turns":              u.TurnCount,
			"steps":              u.StepCount,
			"quota_status":       u.QuotaStatus,
		})
	}
	poolQuotaMode := ""
	poolCurrency := ""
	if analytics.Pool != nil {
		poolQuotaMode = analytics.Pool.QuotaMode
		poolCurrency = analytics.Pool.Currency
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取供应商用量分析成功",
		"data": gin.H{
			"provider_id":           id,
			"provider_name":         prov.Name,
			"period":                period,
			"total_cost":            analytics.Total.CostAmount,
			"cost_currency":         currency,
			"total_weighted_tokens": analytics.Total.WeightedTokens,
			"total_turns":           analytics.Total.TurnCount,
			"total_steps":           analytics.Total.StepCount,
			"pool":                  analytics.Pool,
			"pool_used":             analytics.PoolUsed,
			"pool_limit":            analytics.PoolLimit,
			"pool_period":           analytics.PoolPeriod,
			"pool_quota_mode":       poolQuotaMode,
			"pool_currency":         poolCurrency,
			"users":                 users,
		},
	})
}

// ListProviderShareCandidates 检索可共享的非敏感活跃用户清单：GET /api/agent/providers/share-candidates?q=xxx
func (a *agentCtl) ListProviderShareCandidates(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	q := strings.TrimSpace(ctx.Query("q"))
	excludeOwnerID := ""
	if pid := strings.TrimSpace(ctx.Query("provider_id")); pid != "" {
		if prov, err := service.Agent.Providers.Get(pid); err == nil && prov != nil {
			excludeOwnerID = strings.TrimSpace(prov.OwnerUserID)
		}
	}
	items := make([]gin.H, 0)
	if rt := service.GetHARuntime(); rt != nil && rt.IAM != nil {
		users, _, err := rt.IAM.ListUsers(ctx.Request.Context(), store.UserFilter{
			Keyword:  q,
			Status:   store.UserStatusActive,
			Page:     1,
			PageSize: 50,
		})
		if err != nil {
			logger.Warn("查询可共享用户清单失败: " + err.Error())
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "查询用户清单失败，请稍后重试", "data": nil})
			return
		}
		for _, u := range users {
			if excludeOwnerID != "" && u.ID == excludeOwnerID {
				continue
			}
			items = append(items, gin.H{
				"id":           u.ID,
				"user_id":      u.ID,
				"username":     u.Username,
				"display_name": u.DisplayName,
				"status":       u.Status,
			})
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取可共享用户列表成功", "data": items})
}

// GetPreferences 获取当前用户个人 AI 偏好设置：GET /api/agent/preferences
func (a *agentCtl) GetPreferences(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Prefs == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "Prefs 服务未初始化", "data": nil})
		return
	}
	uid, ok := requirePrincipalUserID(ctx)
	if !ok {
		return
	}
	rec, err := service.Agent.Prefs.Get(ctx.Request.Context(), uid)
	if err != nil {
		logger.Warn("读取个人偏好失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "读取个人偏好失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取个人偏好成功", "data": rec})
}

// PutPreferences 更新当前用户个人 AI 偏好设置：PUT /api/agent/preferences
func (a *agentCtl) PutPreferences(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.Prefs == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "Prefs 服务未初始化", "data": nil})
		return
	}
	var in service.UserAIPreferencesPatch
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	uid, ok := requirePrincipalUserID(ctx)
	if !ok {
		return
	}
	saved, err := service.Agent.Prefs.Patch(ctx.Request.Context(), uid, in)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "保存个人偏好失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "个人偏好已保存", "data": saved})
}

// ForkSession 将系统自动化会话（investigate/schedule）派生为个人私有会话：POST /api/agent/sessions/:id/fork
func (a *agentCtl) ForkSession(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	sess, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, id)
	if !ok {
		return
	}
	if sess == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "会话不存在: " + id, "data": nil})
		return
	}
	if !service.IsSystemSession(sess) {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "仅允许基于告警分诊或定时巡检系统会话派生个人会话", "data": nil})
		return
	}
	if sc := strings.TrimSpace(sess.SourceCluster); sc != "" {
		if !service.HasExplicitClusterAgentChatPerm(middle.GetPrincipal(ctx), sc) {
			RespondForbidden(ctx, "当前用户缺少源集群 "+sc+" 的 AI 对话权限，无法基于该系统会话发起追问")
			return
		}
	}
	uid, ok := requirePrincipalUserID(ctx)
	if !ok {
		return
	}
	forked, err := service.Agent.Sessions.ForkSystemSessionForUser(sess, uid)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "派生个人会话失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已派生个人会话", "data": forked})
}

// ListPersonalMemories 获取当前用户个人长期记忆（Layer 3）：GET /api/agent/memories/personal
func (a *agentCtl) ListPersonalMemories(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	uid, ok := requirePrincipalUserID(ctx)
	if !ok {
		return
	}
	items, err := service.Agent.MemoryV2.ListPersonalMemoriesV4(ctx.Request.Context(), uid, ctx.Query("kind"), ctx.Query("status"))
	if err != nil {
		memoryFailure(ctx, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(ctx.Query("q")))
	filtered := items[:0]
	for _, it := range items {
		if (ctx.Query("source_kind") == "" || ctx.Query("source_kind") == it.SourceKind) && (ctx.Query("cluster_scope") == "" || ctx.Query("cluster_scope") == it.ClusterScope) && (ctx.Query("namespace_scope") == "" || ctx.Query("namespace_scope") == it.NamespaceScope) && strings.Contains(strings.ToLower(it.Title+"\n"+it.Content+"\n"+strings.Join(it.Tags, " ")), q) {
			filtered = append(filtered, it)
		}
	}
	var sources memorySourceLinks
	for i := range filtered {
		sources.addRecord(&filtered[i])
	}
	sources.filter(ctx, uid)
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取个人记忆成功", "data": filtered})
}

// ListExperiences 检索团队排障经验库（Layer 2）：GET /api/agent/experiences
func (a *agentCtl) ListExperiences(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	statusFilter := strings.TrimSpace(ctx.Query("status"))
	category := strings.TrimSpace(ctx.Query("category"))
	q := strings.TrimSpace(ctx.Query("q"))
	uid := principalUserID(ctx)
	visibility := service.CurrentExperienceVisibility(ctx.Request.Context(), uid, true, middle.GetPrincipal(ctx))
	items, err := service.Agent.MemoryV2.SearchExperiencesFiltered(ctx.Request.Context(), store.ExperienceListFilter{
		Status:            statusFilter,
		Category:          category,
		Keyword:           q,
		ClusterScope:      strings.TrimSpace(ctx.Query("cluster_scope")),
		NamespaceScope:    strings.TrimSpace(ctx.Query("namespace_scope")),
		EnforceVisibility: visibility != nil,
		Visibility:        visibility,
		ViewerUserID:      uid,
		Limit:             200,
	})
	if err != nil {
		logger.Warn("查询排障经验失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "查询排障经验失败，请稍后重试", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取排障经验成功", "data": items})
}

// CreateExperience 提案或创建团队排障经验：POST /api/agent/experiences
func (a *agentCtl) CreateExperience(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	var in experienceContent
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	record := in.mergeInto(store.AgentTroubleshootingExperienceRecord{
		AuthorUserID: principalUserID(ctx),
		AuthorName:   principalActorName(ctx),
	})
	saved, err := service.Agent.MemoryV2.ProposeExperience(ctx.Request.Context(), record)
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "排障经验已创建", "data": saved})
}

type experienceContent struct {
	Title             *string  `json:"title"`
	Category          *string  `json:"category"`
	Symptoms          *string  `json:"symptoms"`
	RootCause         *string  `json:"root_cause"`
	Resolution        *string  `json:"resolution"`
	ClusterScope      *string  `json:"cluster_scope"`
	NamespaceScope    *string  `json:"namespace_scope"`
	Applicability     *string  `json:"applicability"`
	VerificationSteps *string  `json:"verification_steps"`
	Tags              []string `json:"tags"`
}

func (in experienceContent) mergeInto(merged store.AgentTroubleshootingExperienceRecord) store.AgentTroubleshootingExperienceRecord {
	if in.Title != nil {
		merged.Title = *in.Title
	}
	if in.Category != nil {
		merged.Category = strings.TrimSpace(*in.Category)
	}
	if in.Symptoms != nil {
		merged.Symptoms = *in.Symptoms
	}
	if in.RootCause != nil {
		merged.RootCause = *in.RootCause
	}
	if in.Resolution != nil {
		merged.Resolution = *in.Resolution
	}
	if in.ClusterScope != nil {
		merged.ClusterScope = strings.TrimSpace(*in.ClusterScope)
	}
	if in.NamespaceScope != nil {
		merged.NamespaceScope = strings.TrimSpace(*in.NamespaceScope)
	}
	if in.Applicability != nil {
		merged.Applicability = strings.TrimSpace(*in.Applicability)
	}
	if in.VerificationSteps != nil {
		merged.VerificationSteps = strings.TrimSpace(*in.VerificationSteps)
	}
	if in.Tags != nil {
		merged.Tags = in.Tags
	}
	return merged
}

type experienceRevisionInput struct {
	ExpectedRevision int64 `json:"expected_revision"`
}

func respondExperienceMutationError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "排障经验不存在", "data": nil})
	case errors.Is(err, store.ErrConflict):
		ctx.JSON(http.StatusConflict, gin.H{"msg": "排障经验的版本或状态已变化，请刷新后重新审阅", "data": nil})
	case errors.Is(err, store.ErrValidation):
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "排障经验参数无效", "data": nil})
	default:
		logger.Warn("写入排障经验失败: " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "写入排障经验失败，请稍后重试", "data": nil})
	}
}

func loadExperienceForMutation(ctx *gin.Context, revision int64, action string) *store.AgentTroubleshootingExperienceRecord {
	if revision < 1 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "expected_revision 必须为正整数", "data": nil})
		return nil
	}
	id := strings.TrimSpace(ctx.Param("id"))
	existing, err := service.Agent.MemoryV2.GetExperience(ctx.Request.Context(), id)
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return nil
	}
	isAdmin := isAgentPlatformAdmin(ctx)
	uid := principalUserID(ctx)
	if !isAdmin && (uid == "" || existing.AuthorUserID != uid) {
		RespondForbidden(ctx, "仅管理员或作者本人可"+action+"排障经验")
		return nil
	}
	if !isAdmin && existing.Status != store.ExperienceStatusDraft {
		RespondForbidden(ctx, "作者仅可"+action+"本人的草稿")
		return nil
	}
	if existing.Revision != revision {
		respondExperienceMutationError(ctx, store.ErrConflict)
		return nil
	}
	return existing
}

// UpdateExperience 更新团队排障经验：PUT /api/agent/experiences/:id
func (a *agentCtl) UpdateExperience(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	var in struct {
		experienceContent
		experienceRevisionInput
	}
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	existing := loadExperienceForMutation(ctx, in.ExpectedRevision, "修改")
	if existing == nil {
		return
	}
	saved, err := service.Agent.MemoryV2.UpdateExperience(ctx.Request.Context(), in.mergeInto(*existing))
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "排障经验已更新", "data": saved})
}

// PublishExperience 管理员发布、恢复或复核过期经验：POST /api/agent/experiences/:id/publish
func (a *agentCtl) PublishExperience(ctx *gin.Context) {
	a.transitionExperience(ctx, store.ExperienceStatusPublished)
}

// DeprecateExperience 废弃排障经验（仅管理员）：POST /api/agent/experiences/:id/deprecate
func (a *agentCtl) DeprecateExperience(ctx *gin.Context) {
	a.transitionExperience(ctx, store.ExperienceStatusDeprecated)
}

func (a *agentCtl) transitionExperience(ctx *gin.Context, status string) {
	if !RequirePlatformPerm(ctx, "agent.settings.manage") || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	var in experienceRevisionInput
	if err := ctx.ShouldBindJSON(&in); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求必须包含 expected_revision", "data": nil})
		return
	}
	action := "发布"
	if status == store.ExperienceStatusDeprecated {
		action = "废弃"
	}
	existing := loadExperienceForMutation(ctx, in.ExpectedRevision, action)
	if existing == nil {
		return
	}
	var saved *store.AgentTroubleshootingExperienceRecord
	var err error
	msg := "排障经验已发布"
	if status == store.ExperienceStatusPublished {
		saved, err = service.Agent.MemoryV2.PublishExperience(ctx.Request.Context(), *existing)
	} else {
		saved, err = service.Agent.MemoryV2.DeprecateExperience(ctx.Request.Context(), *existing)
		msg = "排障经验已废弃"
	}
	if err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": msg, "data": saved})
}

// DeleteExperience 删除排障经验：DELETE /api/agent/experiences/:id
func (a *agentCtl) DeleteExperience(ctx *gin.Context) {
	if !RequireAgentSettingsOrChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.MemoryV2 == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "MemoryV2 服务未初始化", "data": nil})
		return
	}
	revision, err := strconv.ParseInt(ctx.Query("expected_revision"), 10, 64)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "expected_revision 必须为正整数", "data": nil})
		return
	}
	existing := loadExperienceForMutation(ctx, revision, "删除")
	if existing == nil {
		return
	}
	if err := service.Agent.MemoryV2.DeleteExperience(ctx.Request.Context(), *existing); err != nil {
		respondExperienceMutationError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "排障经验已删除", "data": nil})
}

// StreamUserEvents 用户级全局知微台运行事件 SSE：GET /api/agent/events
func (a *agentCtl) StreamUserEvents(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) || !a.available(ctx) {
		return
	}
	if service.Agent.UserEvents == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "UserEvents 服务未初始化", "data": nil})
		return
	}
	flusher, ok := ctx.Writer.(http.Flusher)
	if !ok {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "当前响应器不支持 SSE 流", "data": nil})
		return
	}

	ctx.Header("Content-Type", "text/event-stream; charset=utf-8")
	ctx.Header("Cache-Control", "no-cache, no-transform")
	ctx.Header("Connection", "keep-alive")
	ctx.Header("X-Accel-Buffering", "no")

	snap, ch, cancel := service.Agent.UserEvents.Subscribe(middle.GetPrincipal(ctx))
	defer cancel()
	if snap == nil {
		snap = []service.AgentRunSummary{}
	}
	sort.Slice(snap, func(i, j int) bool { return snap[i].StartedAt > snap[j].StartedAt })

	writeFrame := func(event string, data any, ts int64) {
		raw, _ := json.Marshal(data)
		if ts > 0 {
			fmt.Fprintf(ctx.Writer, "id: %d\n", ts)
		}
		fmt.Fprintf(ctx.Writer, "event: %s\ndata: %s\n\n", event, raw)
		flusher.Flush()
	}

	writeFrame("runs_snapshot", gin.H{"runs": snap}, time.Now().UnixMilli())

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	reqDone := ctx.Request.Context().Done()
	streamStop := service.StreamShutdownChan()

	for {
		select {
		case ev, open := <-ch:
			if !open {
				return
			}
			if ev.Type == "quota_alert" {
				frame := gin.H{"quota_alert": ev.QuotaAlert}
				if m, ok := ev.QuotaAlert.(map[string]any); ok {
					for k, v := range m {
						if k != "quota_alert" {
							frame[k] = v
						}
					}
				}
				writeFrame("quota_alert", frame, ev.TS)
			} else if ev.Type == "turn_cost_reconciled" && ev.TurnCostReconciled != nil {
				writeFrame("turn_cost_reconciled", ev.TurnCostReconciled, ev.TS)
			} else if ev.Type == "memory_saved" && ev.MemorySaved != nil {
				writeFrame("memory_saved", gin.H{"type": "memory_saved", "ts": ev.TS, "memory_saved": ev.MemorySaved}, ev.TS)
			} else if ev.Type == "prompt_suggestion" && ev.PromptSuggestion != nil {
				writeFrame("prompt_suggestion", gin.H{"type": "prompt_suggestion", "ts": ev.TS, "prompt_suggestion": ev.PromptSuggestion}, ev.TS)
			} else {
				evName := ev.Type
				if evName == "run_finished" {
					evName = "run_done"
				}
				writeFrame(evName, gin.H{"run": ev.Run}, ev.TS)
			}
		case <-ticker.C:
			fmt.Fprint(ctx.Writer, ": keepalive\n\n")
			flusher.Flush()
		case <-reqDone:
			return
		case <-streamStop:
			return
		}
	}
}
