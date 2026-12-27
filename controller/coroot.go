package controller

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// Coroot 原生多集群 APM 应用全景、服务地图、双通道链路追踪、持续剖析与数据源设置控制器
// 同时挂载于主路由 `/api/k8s/apm/*` 与兼容别名 `/api/k8s/coroot/*`
var Coroot corootController

type corootController struct{}

func parseNamespaceFromApmAppID(appID string) (cluster, ns string) {
	parts := strings.Split(strings.TrimSpace(appID), ":")
	if len(parts) >= 2 {
		return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	}
	return "", ""
}

func resolveApmAppTargetCluster(rawQueryCluster, appCluster string) string {
	if trimmed := strings.TrimSpace(appCluster); trimmed != "" {
		return service.ResolveExplicitOrDefaultCluster(trimmed)
	}
	return service.ResolveExplicitOrDefaultCluster(rawQueryCluster)
}

func canAccessDefaultApmScope(p *store.Principal, write bool) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if p.HasPlatformPerm("agent.settings.manage") {
		return true
	}
	perm := "monitor.observability.read"
	if write {
		perm = "monitor.observability.write"
	}
	if grant, ok := p.ClusterGrants["*"]; ok && grant != nil {
		for _, gPerm := range grant.ClusterPermissions {
			if gPerm == perm || gPerm == "*" {
				return true
			}
		}
	}
	return p.HasClusterPerm("*", perm)
}

func canReadApmCluster(p *store.Principal, cluster string) bool {
	return service.PrincipalHasExactClusterPerm(p, cluster, "monitor.observability.read")
}

func authorizeApmScope(ctx *gin.Context, rawScope, rawCluster string, write bool) (normScope, normCluster string, ok bool) {
	normScope, err := service.NormalizeApmScope(rawScope)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return "", "", false
	}
	p := middle.GetPrincipal(ctx)
	if normScope == "default" {
		if !canAccessDefaultApmScope(p, write) {
			RespondForbidden(ctx, "仅超级管理员或全局观测设置管理员可操作全局默认 APM 数据源")
			return "", "", false
		}
		return "default", "", true
	}
	trimmedCluster := strings.TrimSpace(rawCluster)
	if trimmedCluster == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "scope=cluster 时必须指定目标集群名称",
			"data": nil,
		})
		return "", "", false
	}
	normCluster = service.ResolveExplicitOrDefaultCluster(trimmedCluster)
	perm := "monitor.observability.read"
	if write {
		perm = "monitor.observability.write"
	}
	if !requireExactClusterPerm(ctx, normCluster, perm) {
		return "", "", false
	}
	return "cluster", normCluster, true
}

func filterApmSettingsResponseForPrincipal(p *store.Principal, resp service.ApmSettingsResponse) service.ApmSettingsResponse {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return resp
	}
	filteredClusters := make([]service.ApmDatasourceView, 0, len(resp.Clusters))
	for _, item := range resp.Clusters {
		if canReadApmCluster(p, item.Cluster) {
			filteredClusters = append(filteredClusters, item)
		}
	}
	resp.Clusters = filteredClusters
	if !canAccessDefaultApmScope(p, false) {
		resp.Default = service.ApmDatasourceView{}
		resp.EnvFallback = service.ApmDatasourceView{}
	}
	return resp
}

// GetSettings GET /api/k8s/apm/settings
func (c *corootController) GetSettings(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	cluster := service.ResolveExplicitOrDefaultCluster(rawCluster)
	p := middle.GetPrincipal(ctx)
	if rawCluster == "" && canAccessDefaultApmScope(p, false) {
		// 全局设置管理员/超管在未指定 cluster 时可读取默认视角设置
	} else if !requireExactClusterPerm(ctx, cluster, "monitor.observability.read") {
		return
	}
	data := service.GetApmService().GetSettings(ctx.Request.Context(), cluster)
	data = filterApmSettingsResponseForPrincipal(p, data)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 APM 数据源设置成功",
		"data": data,
	})
}

// UpsertSettings PUT /api/k8s/apm/settings
func (c *corootController) UpsertSettings(ctx *gin.Context) {
	var req service.UpsertApmDatasourceInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "请求参数格式无效: " + err.Error(),
			"data": nil,
		})
		return
	}
	rawStatusCluster := strings.TrimSpace(ctx.Query("cluster"))
	normScope, normCluster, ok := authorizeApmScope(ctx, req.Scope, req.Cluster, true)
	if !ok {
		return
	}
	req.Scope = normScope
	if normCluster != "" {
		req.Cluster = normCluster
	}
	statusCluster := normCluster
	if rawStatusCluster != "" {
		statusCluster = service.ResolveExplicitOrDefaultCluster(rawStatusCluster)
		if statusCluster != normCluster && !requireExactClusterPerm(ctx, statusCluster, "monitor.observability.read") {
			return
		}
	}
	data, err := service.GetApmService().UpsertSettings(ctx.Request.Context(), req, statusCluster)
	if err != nil {
		code := http.StatusInternalServerError
		msg := err.Error()
		if strings.Contains(msg, "无效的 scope") ||
			strings.Contains(msg, "必须") ||
			strings.Contains(msg, "不能为空") ||
			strings.Contains(msg, "至少填写") ||
			strings.Contains(msg, "格式无效") {
			code = http.StatusBadRequest
		}
		ctx.JSON(code, gin.H{
			"msg":  msg,
			"data": nil,
		})
		return
	}
	data = filterApmSettingsResponseForPrincipal(middle.GetPrincipal(ctx), data)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "保存 APM 数据源设置成功",
		"data": data,
	})
}

// DeleteSettings DELETE /api/k8s/apm/settings
func (c *corootController) DeleteSettings(ctx *gin.Context) {
	rawScope := strings.TrimSpace(ctx.Query("scope"))
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	rawStatusCluster := strings.TrimSpace(ctx.Query("status_cluster"))
	normScope, normCluster, ok := authorizeApmScope(ctx, rawScope, rawCluster, true)
	if !ok {
		return
	}
	statusCluster := normCluster
	if rawStatusCluster != "" {
		statusCluster = service.ResolveExplicitOrDefaultCluster(rawStatusCluster)
		if !requireExactClusterPerm(ctx, statusCluster, "monitor.observability.read") {
			return
		}
	} else if normScope == "default" {
		statusCluster = service.ResolveExplicitOrDefaultCluster("")
		if p := middle.GetPrincipal(ctx); p != nil && !canAccessDefaultApmScope(p, false) {
			if !requireExactClusterPerm(ctx, statusCluster, "monitor.observability.read") {
				return
			}
		}
	}

	data, err := service.GetApmService().DeleteSettings(ctx.Request.Context(), normScope, normCluster, statusCluster)
	if err != nil {
		code := http.StatusInternalServerError
		msg := err.Error()
		if strings.Contains(msg, "无效的 scope") || strings.Contains(msg, "必须") || strings.Contains(msg, "不能为空") {
			code = http.StatusBadRequest
		} else if strings.Contains(msg, "未找到集群") {
			code = http.StatusNotFound
		}
		ctx.JSON(code, gin.H{
			"msg":  msg,
			"data": nil,
		})
		return
	}
	data = filterApmSettingsResponseForPrincipal(middle.GetPrincipal(ctx), data)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "清除 APM 数据源设置成功",
		"data": data,
	})
}

// TestSettings POST /api/k8s/apm/settings/test
func (c *corootController) TestSettings(ctx *gin.Context) {
	var req service.TestApmDatasourceInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "请求参数格式无效: " + err.Error(),
			"data": nil,
		})
		return
	}
	queryClusterRaw := strings.TrimSpace(ctx.Query("cluster"))
	bodyClusterRaw := strings.TrimSpace(req.Cluster)
	bodyTargetRaw := strings.TrimSpace(req.TargetCluster)
	if queryClusterRaw != "" && bodyTargetRaw != "" && !service.SameRBACCluster(queryClusterRaw, bodyTargetRaw) {
		RespondForbidden(ctx, "请求参数 cluster 与 targetCluster 不一致")
		return
	}
	normScope, err := service.NormalizeApmScope(req.Scope)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	if normScope == "cluster" {
		if queryClusterRaw != "" && bodyClusterRaw != "" && !service.SameRBACCluster(queryClusterRaw, bodyClusterRaw) {
			RespondForbidden(ctx, "请求参数 cluster 与请求体 cluster 不一致")
			return
		}
		if bodyClusterRaw != "" && bodyTargetRaw != "" && !service.SameRBACCluster(bodyClusterRaw, bodyTargetRaw) {
			RespondForbidden(ctx, "请求体 cluster 与 targetCluster 不一致")
			return
		}
		scopeClusterRaw := FirstNonEmptyTrimmed(bodyClusterRaw, bodyTargetRaw, queryClusterRaw)
		var normCluster string
		var ok bool
		normScope, normCluster, ok = authorizeApmScope(ctx, normScope, scopeClusterRaw, true)
		if !ok {
			return
		}
		if bodyClusterRaw == "" {
			req.Cluster = normCluster
		}
		if bodyTargetRaw == "" {
			req.TargetCluster = normCluster
		}
	} else {
		var ok bool
		normScope, _, ok = authorizeApmScope(ctx, normScope, "", true)
		if !ok {
			return
		}
		probeRaw := FirstNonEmptyTrimmed(bodyTargetRaw, queryClusterRaw)
		if probeRaw != "" {
			probeCluster := service.ResolveExplicitOrDefaultCluster(probeRaw)
			if p := middle.GetPrincipal(ctx); p != nil && !canAccessDefaultApmScope(p, true) {
				if !requireExactClusterPerm(ctx, probeCluster, "monitor.observability.write") {
					return
				}
			}
			if bodyTargetRaw == "" {
				req.TargetCluster = probeCluster
			}
		} else if p := middle.GetPrincipal(ctx); p != nil && !canAccessDefaultApmScope(p, true) {
			if !requireExactClusterPerm(ctx, service.ResolveExplicitOrDefaultCluster(""), "monitor.observability.write") {
				return
			}
		}
	}
	req.Scope = normScope

	status, err := service.GetApmService().TestSettings(ctx.Request.Context(), req)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "测试 APM 数据源连通性完成",
		"data": status,
	})
}

// Status GET /api/k8s/apm/status
func (c *corootController) Status(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	if _, _, ok := resolveExactAllowedNamespacesOrClusterPerm(ctx, cluster, "", "monitor.observability.read", "workload.read"); !ok {
		return
	}
	status := service.GetApmService().GetStatus(ctx.Request.Context(), cluster)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 APM 状态成功",
		"data": status,
	})
}

// Applications GET /api/k8s/apm/applications
func (c *corootController) Applications(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	allowed, restrict, ok := resolveExactAllowedNamespacesOrClusterPerm(ctx, cluster, "", "monitor.observability.read", "workload.read")
	if !ok {
		return
	}
	from := strings.TrimSpace(ctx.Query("from"))
	to := strings.TrimSpace(ctx.Query("to"))
	refresh, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("refresh")))
	nocache, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("nocache")))
	reqCtx := ctx.Request.Context()
	if nocache {
		reqCtx = service.WithApmNoCache(reqCtx, true)
	}

	data, err := service.GetApmService().GetApplications(reqCtx, cluster, from, to, refresh)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取应用全景数据失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	if restrict {
		data = service.FilterApmApplicationsByNamespaces(data, allowed)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取应用全景数据成功",
		"data": data,
	})
}

func authorizeApmAppAccess(ctx *gin.Context, effCluster, appNS string) (map[string]struct{}, bool, bool) {
	p := middle.GetPrincipal(ctx)
	if p == nil || service.PrincipalHasExactClusterPerm(p, effCluster, "monitor.observability.read") {
		return nil, false, true
	}
	targetNS := strings.TrimSpace(appNS)
	if targetNS == "" {
		RespondForbidden(ctx, "受限账号访问应用详情必须指定含命名空间的 app_id")
		return nil, false, false
	}
	if !requireExactNamespacePerm(ctx, effCluster, targetNS, "workload.read") {
		return nil, false, false
	}
	if service.PrincipalAllNamespacesAllowedExact(p, effCluster, "workload.read") {
		return nil, false, true
	}
	allowedList := service.PrincipalAllowedNamespacesExact(p, effCluster, "workload.read")
	allowed := make(map[string]struct{}, len(allowedList))
	for _, ns := range allowedList {
		if s := strings.TrimSpace(ns); s != "" {
			allowed[s] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		allowed[targetNS] = struct{}{}
	}
	return allowed, true, true
}

// ApplicationDetail GET /api/k8s/apm/application
func (c *corootController) ApplicationDetail(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	appID := firstNonEmptyTrimmed(ctx.Query("app_id"), ctx.Query("id"))
	if appID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "app_id 参数不能为空",
			"data": nil,
		})
		return
	}
	appCluster, appNS := parseNamespaceFromApmAppID(appID)
	if rawCluster != "" && appCluster != "" && !service.SameRBACCluster(rawCluster, appCluster) {
		RespondForbidden(ctx, "请求 cluster 与 app_id 所属集群不一致")
		return
	}
	effCluster := resolveApmAppTargetCluster(rawCluster, appCluster)
	allowed, restrict, ok := authorizeApmAppAccess(ctx, effCluster, appNS)
	if !ok {
		return
	}
	from := strings.TrimSpace(ctx.Query("from"))
	to := strings.TrimSpace(ctx.Query("to"))
	refresh, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("refresh")))

	data, err := service.GetApmService().GetApplicationDetail(ctx.Request.Context(), effCluster, appID, from, to, refresh)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "非法的 app_id") {
			code = http.StatusBadRequest
		} else if strings.Contains(err.Error(), "未找到目标") || strings.Contains(err.Error(), "未找到应用") {
			code = http.StatusNotFound
		}
		ctx.JSON(code, gin.H{
			"msg":  "获取单应用诊断详情失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	if restrict {
		service.FilterApmApplicationDetailByNamespaces(&data, allowed)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取单应用诊断详情成功",
		"data": data,
	})
}

// ApplicationProfiling GET /api/k8s/apm/application/profiling
func (c *corootController) ApplicationProfiling(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	appID := firstNonEmptyTrimmed(ctx.Query("app_id"), ctx.Query("id"))
	if appID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "app_id 参数不能为空",
			"data": nil,
		})
		return
	}
	appCluster, appNS := parseNamespaceFromApmAppID(appID)
	if rawCluster != "" && appCluster != "" && !service.SameRBACCluster(rawCluster, appCluster) {
		RespondForbidden(ctx, "请求 cluster 与 app_id 所属集群不一致")
		return
	}
	effCluster := resolveApmAppTargetCluster(rawCluster, appCluster)
	if _, _, ok := authorizeApmAppAccess(ctx, effCluster, appNS); !ok {
		return
	}
	profType := strings.TrimSpace(ctx.Query("type"))
	instance := strings.TrimSpace(ctx.Query("instance"))
	from := strings.TrimSpace(ctx.Query("from"))
	to := strings.TrimSpace(ctx.Query("to"))
	diff, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("diff")))

	var zoomFromMs, zoomToMs int64
	if rawZF := firstNonEmptyTrimmed(ctx.Query("zoom_from"), ctx.Query("ts_from")); rawZF != "" {
		v, err := strconv.ParseInt(rawZF, 10, 64)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "zoom_from 参数格式无效: " + err.Error(), "data": nil})
			return
		}
		zoomFromMs = v
	}
	if rawZT := firstNonEmptyTrimmed(ctx.Query("zoom_to"), ctx.Query("ts_to")); rawZT != "" {
		v, err := strconv.ParseInt(rawZT, 10, 64)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "zoom_to 参数格式无效: " + err.Error(), "data": nil})
			return
		}
		zoomToMs = v
	}

	data, err := service.GetApmService().GetApplicationProfiling(
		ctx.Request.Context(),
		effCluster,
		appID,
		profType,
		instance,
		from,
		to,
		zoomFromMs,
		zoomToMs,
		diff,
	)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "非法的 app_id") {
			code = http.StatusBadRequest
		}
		ctx.JSON(code, gin.H{
			"msg":  "获取应用持续剖析火焰图失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取应用持续剖析火焰图成功",
		"data": data,
	})
}

// ApplicationTracing GET /api/k8s/apm/application/tracing
func (c *corootController) ApplicationTracing(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	appID := firstNonEmptyTrimmed(ctx.Query("app_id"), ctx.Query("id"))
	if appID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "app_id 参数不能为空",
			"data": nil,
		})
		return
	}
	appCluster, appNS := parseNamespaceFromApmAppID(appID)
	if rawCluster != "" && appCluster != "" && !service.SameRBACCluster(rawCluster, appCluster) {
		RespondForbidden(ctx, "请求 cluster 与 app_id 所属集群不一致")
		return
	}
	effCluster := resolveApmAppTargetCluster(rawCluster, appCluster)
	allowed, restrict, ok := authorizeApmAppAccess(ctx, effCluster, appNS)
	if !ok {
		return
	}
	opts, err := parseCorootTraceQueryOptions(ctx)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	data, err := service.GetApmService().GetApplicationTracing(ctx.Request.Context(), effCluster, appID, opts)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "非法的 app_id") {
			code = http.StatusBadRequest
		}
		ctx.JSON(code, gin.H{
			"msg":  "获取单应用链路追踪失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	if restrict {
		service.FilterApmTracingByNamespaces(&data, appNS, allowed)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取单应用链路追踪成功",
		"data": data,
	})
}

// ApplicationTraceDetail GET /api/k8s/apm/application/tracing/detail
func (c *corootController) ApplicationTraceDetail(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	appID := firstNonEmptyTrimmed(ctx.Query("app_id"), ctx.Query("id"))
	appCluster, appNS := parseNamespaceFromApmAppID(appID)
	if rawCluster != "" && appCluster != "" && !service.SameRBACCluster(rawCluster, appCluster) {
		RespondForbidden(ctx, "请求 cluster 与 app_id 所属集群不一致")
		return
	}
	effCluster := resolveApmAppTargetCluster(rawCluster, appCluster)
	allowed, restrict, ok := authorizeApmAppAccess(ctx, effCluster, appNS)
	if !ok {
		return
	}
	c.serveTraceDetail(ctx, effCluster, allowed, restrict)
}

// ServiceMap GET /api/k8s/apm/map
func (c *corootController) ServiceMap(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	allowed, restrict, ok := resolveExactAllowedNamespacesOrClusterPerm(ctx, cluster, "", "monitor.observability.read", "workload.read")
	if !ok {
		return
	}
	from := strings.TrimSpace(ctx.Query("from"))
	to := strings.TrimSpace(ctx.Query("to"))
	refresh, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("refresh")))
	nocache, _ := strconv.ParseBool(strings.TrimSpace(ctx.Query("nocache")))
	reqCtx := ctx.Request.Context()
	if nocache {
		reqCtx = service.WithApmNoCache(reqCtx, true)
	}

	data, err := service.GetApmService().GetServiceMap(reqCtx, cluster, from, to, refresh)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取服务地图拓扑失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	if restrict {
		data = service.FilterApmServiceMapByNamespaces(data, allowed)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取服务地图拓扑成功",
		"data": data,
	})
}

// TracesOverview GET /api/k8s/apm/traces/overview
func (c *corootController) TracesOverview(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	if !requireExactClusterPerm(ctx, cluster, "monitor.observability.read") {
		return
	}
	opts, err := parseCorootTraceQueryOptions(ctx)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	data, err := service.GetApmService().GetTracesOverview(ctx.Request.Context(), cluster, opts)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取链路概览与热力图失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取链路概览与热力图成功",
		"data": data,
	})
}

// TracesList GET /api/k8s/apm/traces/list
func (c *corootController) TracesList(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	if !requireExactClusterPerm(ctx, cluster, "monitor.observability.read") {
		return
	}
	opts, err := parseCorootTraceQueryOptions(ctx)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	data, err := service.GetApmService().GetTracesList(ctx.Request.Context(), cluster, opts)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取调用链列表失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取调用链列表成功",
		"data": data,
	})
}

// TraceDetail GET /api/k8s/apm/traces/detail
func (c *corootController) TraceDetail(ctx *gin.Context) {
	cluster := service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	if !requireExactClusterPerm(ctx, cluster, "monitor.observability.read") {
		return
	}
	c.serveTraceDetail(ctx, cluster, nil, false)
}

func (c *corootController) serveTraceDetail(ctx *gin.Context, targetCluster string, allowedNS map[string]struct{}, restrict bool) {
	cluster := targetCluster
	if strings.TrimSpace(cluster) == "" {
		cluster = service.ResolveExplicitOrDefaultCluster(ctx.Query("cluster"))
	}
	traceID := strings.TrimSpace(ctx.Query("trace_id"))
	if traceID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "trace_id 参数不能为空",
			"data": nil,
		})
		return
	}
	from := strings.TrimSpace(ctx.Query("from"))
	to := strings.TrimSpace(ctx.Query("to"))

	data, err := service.GetApmService().GetTraceDetail(ctx.Request.Context(), cluster, traceID, from, to)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "非法的 trace_id") || strings.Contains(err.Error(), "trace_id 参数不能为空") {
			code = http.StatusBadRequest
		}
		ctx.JSON(code, gin.H{
			"msg":  "获取调用链瀑布详情失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	if restrict && len(data.Spans) > 0 {
		filtered, ok := service.FilterTraceDetailByNamespaces(&data, allowedNS)
		if !ok || filtered == nil {
			RespondForbidden(ctx, "当前用户无权查看其他命名空间的调用链详情")
			return
		}
		data = *filtered
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取调用链瀑布详情成功",
		"data": data,
	})
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseCorootTraceQueryOptions(ctx *gin.Context) (service.CorootTraceQueryOptions, error) {
	opts := service.CorootTraceQueryOptions{
		From:       strings.TrimSpace(ctx.Query("from")),
		To:         strings.TrimSpace(ctx.Query("to")),
		Source:     strings.TrimSpace(ctx.Query("source")),
		Sort:       strings.TrimSpace(ctx.Query("sort")),
		ExcludeAux: true,
	}

	if rawPage := strings.TrimSpace(ctx.Query("page")); rawPage != "" {
		v, err := strconv.Atoi(rawPage)
		if err != nil {
			return opts, err
		}
		opts.Page = v
	}
	if rawPS := firstNonEmptyTrimmed(ctx.Query("page_size"), ctx.Query("limit")); rawPS != "" {
		v, err := strconv.Atoi(rawPS)
		if err != nil {
			return opts, err
		}
		opts.PageSize = v
	}

	if rawEx := strings.TrimSpace(ctx.Query("exclude_aux")); rawEx != "" {
		b, err := strconv.ParseBool(rawEx)
		if err != nil {
			return opts, err
		}
		opts.ExcludeAux = b
	}
	if rawErr := strings.TrimSpace(ctx.Query("errors")); rawErr != "" {
		b, err := strconv.ParseBool(rawErr)
		if err != nil {
			return opts, err
		}
		opts.ErrorsOnly = b
	}
	if rawTsFrom := strings.TrimSpace(ctx.Query("ts_from")); rawTsFrom != "" {
		v, err := strconv.ParseInt(rawTsFrom, 10, 64)
		if err != nil {
			return opts, err
		}
		opts.TsFromMs = v
	}
	if rawTsTo := strings.TrimSpace(ctx.Query("ts_to")); rawTsTo != "" {
		v, err := strconv.ParseInt(rawTsTo, 10, 64)
		if err != nil {
			return opts, err
		}
		opts.TsToMs = v
	}
	if rawDurFrom := strings.TrimSpace(ctx.Query("dur_from_ms")); rawDurFrom != "" {
		v, err := strconv.ParseFloat(rawDurFrom, 64)
		if err != nil {
			return opts, err
		}
		opts.DurFromMs = &v
	}
	if rawDurTo := strings.TrimSpace(ctx.Query("dur_to_ms")); rawDurTo != "" {
		v, err := strconv.ParseFloat(rawDurTo, 64)
		if err != nil {
			return opts, err
		}
		opts.DurToMs = &v
	}

	// 支持快捷参数 service / span_name / trace_id 及通用 JSON filters
	if svc := strings.TrimSpace(ctx.Query("service")); svc != "" {
		op := strings.TrimSpace(ctx.Query("service_op"))
		opts.Filters = append(opts.Filters, service.CorootTraceFilter{
			Field: "ServiceName",
			Op:    op,
			Value: svc,
		})
	}
	if sp := strings.TrimSpace(ctx.Query("span_name")); sp != "" {
		op := strings.TrimSpace(ctx.Query("span_op"))
		opts.Filters = append(opts.Filters, service.CorootTraceFilter{
			Field: "SpanName",
			Op:    op,
			Value: sp,
		})
	}
	if tid := strings.TrimSpace(ctx.Query("trace_id")); tid != "" {
		opts.Filters = append(opts.Filters, service.CorootTraceFilter{
			Field: "TraceId",
			Op:    "=",
			Value: tid,
		})
	}

	if rawFilters := strings.TrimSpace(ctx.Query("filters")); rawFilters != "" {
		var extra []service.CorootTraceFilter
		if err := json.Unmarshal([]byte(rawFilters), &extra); err != nil {
			return opts, err
		}
		opts.Filters = append(opts.Filters, extra...)
	}

	return opts, nil
}
