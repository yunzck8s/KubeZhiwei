package controller

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// AlertSilence 告警静默管理接口
var AlertSilence alertSilence

type alertSilence struct{}

func authorizeSilenceWrite(ctx *gin.Context, matchers []*service.LabelMatcher) bool {
	p := middle.GetPrincipal(ctx)
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	silCluster, hasExact := service.ResolveSilenceCluster(matchers)
	qCluster := strings.TrimSpace(ctx.Query("cluster"))
	if hasExact {
		if qCluster != "" && !service.SameRBACCluster(qCluster, silCluster) {
			RespondForbidden(ctx, "请求 cluster 与静默规则 cluster 匹配器不一致")
			return false
		}
		return requireExactClusterPerm(ctx, silCluster, "alert.write")
	}
	defaultCluster := service.NormalizeClusterForRBAC("")
	if qCluster != "" && !service.SameRBACCluster(qCluster, defaultCluster) {
		RespondForbidden(ctx, "通配静默规则必须绑定精确 cluster 匹配器")
		return false
	}
	if !service.PrincipalHasExactClusterPerm(p, defaultCluster, "alert.write") {
		RespondForbidden(ctx, "创建或变更通配静默规则需要默认集群 alert.write 权限或精确指定 cluster=<授权集群>")
		return false
	}
	return true
}

// applySilenceDuration 统一 Create/Update 的 duration 计算，保留预约静默的原 StartsAt。
func applySilenceDuration(sil, existing *service.Silence, duration string, now time.Time) error {
	if duration == "" {
		return nil
	}
	d, err := time.ParseDuration(duration)
	if err != nil || d <= 0 {
		return fmt.Errorf("duration 格式无效: %s", duration)
	}
	if existing != nil && sil.StartsAt.IsZero() {
		sil.StartsAt = existing.StartsAt
		if !existing.StartsAt.IsZero() && existing.StartsAt.Before(now) {
			sil.EndsAt = now.Add(d)
		} else {
			sil.EndsAt = existing.StartsAt.Add(d)
		}
		return nil
	}
	start := sil.StartsAt
	if start.IsZero() {
		start = now
		sil.StartsAt = start
	}
	sil.EndsAt = start.Add(d)
	return nil
}

// MatchedAlertSummary 命中静默的触发中告警摘要
type MatchedAlertSummary struct {
	Fingerprint string            `json:"fingerprint"`
	AlertName   string            `json:"alertname"`
	Severity    string            `json:"severity"`
	StartsAt    time.Time         `json:"starts_at"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Summary     string            `json:"summary,omitempty"`
}

func buildMatchedAlertSummary(act service.ActiveAlertView) MatchedAlertSummary {
	summary := act.Annotations["summary"]
	if summary == "" {
		summary = act.Annotations["description"]
	}
	var annotations map[string]string
	if len(act.Annotations) > 0 {
		annotations = make(map[string]string, len(act.Annotations))
		for k, v := range act.Annotations {
			annotations[k] = v
		}
	}
	return MatchedAlertSummary{
		Fingerprint: act.Fingerprint,
		AlertName:   act.Labels["alertname"],
		Severity:    act.Labels["severity"],
		StartsAt:    act.StartsAt,
		Labels:      act.Labels,
		Annotations: annotations,
		Summary:     summary,
	}
}

// silenceView 列表返回项（附带计算的生效状态及命中的触发中告警数）
type silenceView struct {
	*service.Silence
	Status        string                `json:"status"` // pending / active / expired
	MatchedCount  int                   `json:"matched_count"`
	MatchedAlerts []MatchedAlertSummary `json:"matched_alerts,omitempty"`
}

// ListSilences 列出全部静默：GET /api/alerts/silences
func (a *alertSilence) ListSilences(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	reqCluster := strings.TrimSpace(ctx.Query("cluster"))
	if reqCluster != "" && !requireExactClusterPerm(ctx, reqCluster, "alert.read") {
		return
	}
	now := time.Now()
	list := service.AlertPipe.Silences().List()
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })

	p := middle.GetPrincipal(ctx)
	defaultCluster := service.NormalizeClusterForRBAC("")

	var activeAlerts []service.ActiveAlertView
	if service.AlertPipe != nil {
		for _, act := range service.AlertPipe.ActiveAlerts() {
			ac := service.ResolveAlertCluster(act.Labels)
			if reqCluster != "" && !service.SameRBACCluster(ac, reqCluster) {
				continue
			}
			if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, ac, "alert.read") {
				continue
			}
			activeAlerts = append(activeAlerts, act)
		}
	}

	views := make([]silenceView, 0, len(list))
	for _, s := range list {
		silCluster, hasExact := service.ResolveSilenceCluster(s.Matchers)
		if hasExact {
			if reqCluster != "" && !service.SameRBACCluster(silCluster, reqCluster) {
				continue
			}
			if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, silCluster, "alert.read") {
				continue
			}
		} else {
			if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, defaultCluster, "alert.read") {
				continue
			}
		}
		status := "active"
		if now.Before(s.StartsAt) {
			status = "pending"
		} else if !now.Before(s.EndsAt) {
			status = "expired"
		}

		matchedAlerts := make([]MatchedAlertSummary, 0)
		for _, act := range activeAlerts {
			if s.MatchesAlertData(act.Labels, act.Annotations) {
				matchedAlerts = append(matchedAlerts, buildMatchedAlertSummary(act))
			}
		}

		views = append(views, silenceView{
			Silence:       s,
			Status:        status,
			MatchedCount:  len(matchedAlerts),
			MatchedAlerts: matchedAlerts,
		})
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取静默列表成功",
		"data": gin.H{"items": views, "total": len(views)},
	})
}

// CreateSilence 创建静默：POST /api/alerts/silences
// body: {"id": "...", "matchers":[{"name":"path","value":"/api/foo","is_regex":false,"is_equal":true}],
//
//	"duration":"2h", "starts_at":"...", "ends_at":"...", "created_by":"...", "comment":"发版静默"}
//
// duration 与 ends_at 二选一，duration 优先从 starts_at（缺省为当前时间）起算。若提供 id 则执行更新。
func (a *alertSilence) CreateSilence(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	params := new(struct {
		ID        string                  `json:"id"`
		Matchers  []*service.LabelMatcher `json:"matchers"`
		Duration  string                  `json:"duration"`
		StartsAt  time.Time               `json:"starts_at"`
		EndsAt    time.Time               `json:"ends_at"`
		CreatedBy string                  `json:"created_by"`
		Comment   string                  `json:"comment"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}

	var existing *service.Silence
	if params.ID != "" {
		ext, ok := service.AlertPipe.Silences().Get(params.ID)
		if !ok {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": "静默不存在: " + params.ID, "data": nil})
			return
		}
		if !authorizeSilenceWrite(ctx, ext.Matchers) {
			return
		}
		existing = ext
	}
	if !authorizeSilenceWrite(ctx, params.Matchers) {
		return
	}

	sil := &service.Silence{
		ID:        params.ID,
		Matchers:  params.Matchers,
		StartsAt:  params.StartsAt,
		EndsAt:    params.EndsAt,
		CreatedBy: params.CreatedBy,
		Comment:   params.Comment,
	}
	if err := applySilenceDuration(sil, existing, params.Duration, time.Now()); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}

	if sil.ID != "" {
		if err := service.AlertPipe.Silences().Update(sil); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "更新静默失败: " + err.Error(), "data": nil})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "更新静默成功", "data": gin.H{"id": sil.ID}})
		return
	}

	id, err := service.AlertPipe.Silences().Add(sil)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "创建静默失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建静默成功", "data": gin.H{"id": id}})
}

// UpdateSilence 更新已有静默：PUT /api/alerts/silences/:id
func (a *alertSilence) UpdateSilence(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	id := ctx.Param("id")
	if id == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "id 不能为空", "data": nil})
		return
	}
	existing, ok := service.AlertPipe.Silences().Get(id)
	if !ok {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "静默不存在: " + id, "data": nil})
		return
	}

	params := new(struct {
		Matchers  []*service.LabelMatcher `json:"matchers"`
		Duration  string                  `json:"duration"`
		StartsAt  time.Time               `json:"starts_at"`
		EndsAt    time.Time               `json:"ends_at"`
		CreatedBy string                  `json:"created_by"`
		Comment   string                  `json:"comment"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if !authorizeSilenceWrite(ctx, existing.Matchers) || !authorizeSilenceWrite(ctx, params.Matchers) {
		return
	}

	sil := &service.Silence{
		ID:        id,
		Matchers:  params.Matchers,
		StartsAt:  params.StartsAt,
		EndsAt:    params.EndsAt,
		CreatedBy: params.CreatedBy,
		Comment:   params.Comment,
	}
	if err := applySilenceDuration(sil, existing, params.Duration, time.Now()); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}

	if err := service.AlertPipe.Silences().Update(sil); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "更新静默失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新静默成功", "data": gin.H{"id": id}})
}

// PreviewSilence 实时预览当前匹配器命中的触发中告警：POST /api/alerts/silences/preview
func (a *alertSilence) PreviewSilence(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	params := new(struct {
		Matchers []*service.LabelMatcher `json:"matchers"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	dummySil := &service.Silence{Matchers: params.Matchers}
	if err := dummySil.InitMatchers(); len(params.Matchers) > 0 && err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "匹配器无效: " + err.Error(), "data": nil})
		return
	}

	p := middle.GetPrincipal(ctx)
	if p != nil && !p.AllClustersAllowed() {
		if silCluster, hasExact := service.ResolveSilenceCluster(params.Matchers); hasExact {
			if !requireExactClusterPerm(ctx, silCluster, "alert.read") {
				return
			}
		}
	}

	activeAlerts := service.AlertPipe.ActiveAlerts()
	matchedAlerts := make([]MatchedAlertSummary, 0)
	for _, act := range activeAlerts {
		if p != nil && !p.AllClustersAllowed() && !service.PrincipalHasExactClusterPerm(p, service.ResolveAlertCluster(act.Labels), "alert.read") {
			continue
		}
		if dummySil.MatchesAlertData(act.Labels, act.Annotations) {
			matchedAlerts = append(matchedAlerts, buildMatchedAlertSummary(act))
		}
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "预览成功",
		"data": gin.H{
			"matched_count": len(matchedAlerts),
			"items":         matchedAlerts,
		},
	})
}

// ListServiceTargets 获取服务静默候选目标：GET /api/alerts/silences/service-targets
func (a *alertSilence) ListServiceTargets(ctx *gin.Context) {
	reqCluster := strings.TrimSpace(ctx.Query("cluster"))
	if reqCluster != "" {
		if !requireExactClusterPerm(ctx, reqCluster, "alert.read") {
			return
		}
	} else if p := middle.GetPrincipal(ctx); p != nil && !p.AllClustersAllowed() {
		if !requireExactClusterPerm(ctx, service.NormalizeClusterForRBAC(""), "alert.read") {
			return
		}
	}
	// Deployment 与 Nacos 清单按 workload.read 收敛，alert.read 只覆盖告警里已出现的目标。
	var canViewWorkloads func(string) bool
	if p := middle.GetPrincipal(ctx); p != nil {
		canViewWorkloads = func(ns string) bool {
			return service.PrincipalHasExactNamespacePerm(p, reqCluster, ns, "workload.read")
		}
	}
	resolvedCluster, items := service.ListServiceSilenceTargets(ctx.Request.Context(), reqCluster, canViewWorkloads)
	if items == nil {
		items = []service.ServiceSilenceTargetOption{}
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取服务静默候选成功",
		"data": gin.H{
			"cluster": resolvedCluster,
			"items":   items,
		},
	})
}

// DeleteSilence 删除（提前解除）静默：DELETE /api/alerts/silences/:id
func (a *alertSilence) DeleteSilence(ctx *gin.Context) {
	if service.AlertPipe == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "告警管道未初始化", "data": nil})
		return
	}
	id := ctx.Param("id")
	existing, ok := service.AlertPipe.Silences().Get(id)
	if !ok {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "删除静默失败: 静默 " + id + " 不存在", "data": nil})
		return
	}
	if !authorizeSilenceWrite(ctx, existing.Matchers) {
		return
	}
	if err := service.AlertPipe.Silences().Delete(id); err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": "删除静默失败: " + err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除静默成功", "data": nil})
}
