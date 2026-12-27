package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/client-go/kubernetes"
)

// RespondForbidden 返回标准 403 响应并中止后续处理器执行。
func RespondForbidden(c *gin.Context, msg string) {
	if strings.TrimSpace(msg) == "" {
		msg = "当前用户无权执行该操作"
	}
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"msg":  msg,
		"data": nil,
	})
}

// FirstNonEmptyTrimmed 返回首个非空白（TrimSpace）字符串。
func FirstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// NormalizeClusterForRBAC 复用服务层集群名归一化规则。
func NormalizeClusterForRBAC(cluster string) string {
	return service.NormalizeClusterForRBAC(cluster)
}

// MustClusterClient 获取目标集群 Clientset，失败时返回 500 响应。
func MustClusterClient(c *gin.Context, cluster string) (*kubernetes.Clientset, bool) {
	client, err := service.K8s.GetClient(strings.TrimSpace(cluster))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return nil, false
	}
	return client, true
}

// RequirePlatformPerm 校验平台级权限；p == nil 时兼容放行。
func RequirePlatformPerm(c *gin.Context, perm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	if !p.HasPlatformPerm(perm) {
		RespondForbidden(c, "当前用户缺少平台权限: "+perm)
		return false
	}
	return true
}

// RequirePlatformAnyPerm 校验主体是否拥有候选平台权限中的任一项；p == nil 时兼容放行。
func RequirePlatformAnyPerm(c *gin.Context, perms ...string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	for _, perm := range perms {
		if p.HasPlatformPerm(perm) {
			return true
		}
	}
	RespondForbidden(c, "当前用户缺少所需平台权限")
	return false
}

// RequireClusterPerm 校验集群级权限；p == nil 时兼容放行。
func RequireClusterPerm(c *gin.Context, cluster, perm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if !service.PrincipalHasClusterPerm(p, norm, perm) {
		RespondForbidden(c, "当前用户缺少集群权限: "+perm)
		return false
	}
	return true
}

// RequireClusterAnyPerm 校验主体在目标集群是否拥有候选集群级权限中的任一项。
func RequireClusterAnyPerm(c *gin.Context, cluster string, perms ...string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	for _, perm := range perms {
		if service.PrincipalHasClusterPerm(p, norm, perm) {
			return true
		}
	}
	RespondForbidden(c, "当前用户缺少所需集群权限")
	return false
}

// RequireNamespacePerm 校验命名空间级权限；p == nil 时兼容放行。
func RequireNamespacePerm(c *gin.Context, cluster, ns, perm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if !service.PrincipalHasNamespacePerm(p, norm, ns, perm) {
		RespondForbidden(c, "当前用户无权对目标命名空间执行操作: "+perm)
		return false
	}
	return true
}

// RequireClusterOrNamespacePerm 满足集群级权限或目标命名空间权限之一即放行。
func RequireClusterOrNamespacePerm(c *gin.Context, cluster, clusterPerm, ns, nsPerm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, clusterPerm) {
		return true
	}
	if strings.TrimSpace(ns) != "" && service.PrincipalHasNamespacePerm(p, norm, ns, nsPerm) {
		return true
	}
	RespondForbidden(c, "当前用户缺少监控或对应命名空间权限")
	return false
}

// ResolveAllowedNamespaces 计算命名空间受限请求的目标范围：
// - 若显式指定 requestedNS，校验当前主体在 (cluster, requestedNS) 持有 perm，拒绝时直接返回 403；
// - 若未指定 requestedNS 且主体未覆盖全命名空间，则计算允许命名空间列表，为空返回 403，否则 restrict=true。
func ResolveAllowedNamespaces(c *gin.Context, cluster, requestedNS, perm string) (allowedNS []string, restrict bool, ok bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return nil, false, true
	}
	norm := NormalizeClusterForRBAC(cluster)
	reqNS := strings.TrimSpace(requestedNS)
	if reqNS != "" {
		if !service.PrincipalHasNamespacePerm(p, norm, reqNS, perm) {
			RespondForbidden(c, "当前用户无权访问命名空间 "+reqNS+" ("+perm+")")
			return nil, false, false
		}
		return nil, false, true
	}
	if service.PrincipalAllNamespacesAllowed(p, norm, perm) {
		return nil, false, true
	}
	allowed := service.PrincipalAllowedNamespaces(p, norm, perm)
	if len(allowed) == 0 {
		RespondForbidden(c, "当前用户在集群中缺少权限: "+perm)
		return nil, false, false
	}
	return allowed, true, true
}

// ResolveAllowedNamespacesOrClusterPerm 先校验集群级权限 clusterPerm（持有即不限制命名空间），
// 否则按命名空间权限 nsPerm 收窄或返回 403。
func ResolveAllowedNamespacesOrClusterPerm(c *gin.Context, cluster, requestedNS, clusterPerm, nsPerm string) ([]string, bool, bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return nil, false, true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, clusterPerm) {
		return nil, false, true
	}
	return ResolveAllowedNamespaces(c, norm, requestedNS, nsPerm)
}

// FilterAndPaginateItems 按允许命名空间过滤列表并精确重算 total 与分页窗口（始终返回非 nil 切片）。
func FilterAndPaginateItems[T any](
	items []T,
	allowedNS []string,
	getNS func(T) string,
	page, limit int,
) ([]T, int) {
	allow := make(map[string]bool, len(allowedNS))
	for _, ns := range allowedNS {
		if trimmed := strings.TrimSpace(ns); trimmed != "" {
			allow[trimmed] = true
		}
	}
	filtered := make([]T, 0, len(items))
	for _, item := range items {
		if allow[strings.TrimSpace(getNS(item))] {
			filtered = append(filtered, item)
		}
	}
	total := len(filtered)
	if limit <= 0 || page <= 0 {
		return filtered, total
	}
	start := limit * (page - 1)
	if start < 0 || start >= total {
		return make([]T, 0), total
	}
	end := start + limit
	if end > total {
		end = total
	}
	out := make([]T, end-start)
	copy(out, filtered[start:end])
	return out, total
}

// FetchNamespacedListWithRBAC 封装「RBAC 解析 -> 单命名空间直查 / 多命名空间精确分页过滤」通用查询流程。
func FetchNamespacedListWithRBAC[T any](
	ctx *gin.Context,
	cluster, requestedNS, perm string,
	limit, page int,
	listFn func(ns string, qLimit, qPage int) ([]T, int, error),
	getNS func(T) string,
) ([]T, int, bool) {
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, cluster, requestedNS, perm)
	if !ok {
		return nil, 0, false
	}
	queryNS := strings.TrimSpace(requestedNS)
	qLimit, qPage := limit, page
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
			qLimit, qPage = 0, 0
		}
	}
	items, total, err := listFn(queryNS, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return nil, 0, false
	}
	if items == nil {
		items = make([]T, 0)
	}
	if restrict && len(allowed) > 1 {
		items, total = FilterAndPaginateItems(items, allowed, getNS, page, limit)
	}
	return items, total, true
}

// NamespaceListSet 将字符串列表转为查表 map。
func NamespaceListSet(allowedNS []string) map[string]bool {
	set := make(map[string]bool, len(allowedNS))
	for _, ns := range allowedNS {
		if trimmed := strings.TrimSpace(ns); trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}

// ServeDeploymentsWithRBAC 供 deployment 控制器复用的带 RBAC 分页列表处理器（控制单文件行数）。
func ServeDeploymentsWithRBAC(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "绑定参数失败, " + err.Error(),
			"data": nil,
		})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := strings.TrimSpace(params.Namespace)
	qLimit, qPage := params.Limit, params.Page
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
			qLimit, qPage = 0, 0
		}
	}
	data, err := service.Deployment.GetDeployments(client, params.FilterName, queryNS, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(d appsv1.Deployment) string { return d.Namespace }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Deployment列表成功",
		"data": data,
	})
}

type updateDeployImageParams struct {
	DeploymentName string `form:"deploymentName" json:"deploymentName"`
	Namespace      string `form:"namespace" json:"namespace"`
	Cluster        string `form:"cluster" json:"cluster"`
	ImageTag       string `form:"imageTag" json:"imageTag"`
}

// BindUpdateDeployImageReq 兼容 query string 与 JSON body 参数绑定并归一化字段空白。
func BindUpdateDeployImageReq(ctx *gin.Context) (updateDeployImageParams, bool) {
	var params updateDeployImageParams
	if err := ctx.ShouldBindQuery(&params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "绑定参数失败, " + err.Error(),
			"data": nil,
		})
		return params, false
	}
	if ctx.Request != nil && ctx.Request.Body != nil && ctx.Request.ContentLength != 0 {
		var bodyParams updateDeployImageParams
		if err := ctx.ShouldBindJSON(&bodyParams); err != nil && !errors.Is(err, io.EOF) {
			ctx.JSON(http.StatusBadRequest, gin.H{
				"msg":  "绑定参数失败, " + err.Error(),
				"data": nil,
			})
			return params, false
		}
		params.DeploymentName = FirstNonEmptyTrimmed(params.DeploymentName, bodyParams.DeploymentName)
		params.Namespace = FirstNonEmptyTrimmed(params.Namespace, bodyParams.Namespace)
		params.Cluster = FirstNonEmptyTrimmed(params.Cluster, bodyParams.Cluster)
		params.ImageTag = FirstNonEmptyTrimmed(params.ImageTag, bodyParams.ImageTag)
	}
	params.DeploymentName = strings.TrimSpace(params.DeploymentName)
	params.Namespace = strings.TrimSpace(params.Namespace)
	params.Cluster = strings.TrimSpace(params.Cluster)
	params.ImageTag = strings.TrimSpace(params.ImageTag)
	return params, true
}

// CanDownloadOOM 判断当前请求是否允许获取或下载指定命名空间的 OOM Dump 预签名地址。
func CanDownloadOOM(c *gin.Context, cluster, ns string) bool {
	if middle.IsReadonly(c) {
		return false
	}
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	targetNS := strings.TrimSpace(ns)
	if targetNS == "" {
		return service.PrincipalHasClusterPerm(p, norm, "oom.download") ||
			service.PrincipalAllNamespacesAllowed(p, norm, "oom.download")
	}
	return service.PrincipalHasNamespacePerm(p, norm, targetNS, "oom.download")
}

// NamespaceFromDumpObjectName 从 MinIO OOM Dump 对象路径（<namespace>/<service>/<pod>/<file>）提取命名空间。
func NamespaceFromDumpObjectName(objectName string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(objectName), "/")
	idx := strings.IndexByte(trimmed, '/')
	if idx <= 0 {
		return ""
	}
	return strings.TrimSpace(trimmed[:idx])
}

func peekAgentChatTargetCluster(c *gin.Context) string {
	if reqCluster := strings.TrimSpace(c.Query("cluster")); reqCluster != "" {
		return reqCluster
	}
	if c.Request == nil || c.Request.Body == nil || c.Request.Method != http.MethodPost {
		return ""
	}
	if !strings.Contains(strings.ToLower(c.ContentType()), "json") {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 2<<20))
	if err != nil {
		return ""
	}
	c.Request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), c.Request.Body))
	var probe struct {
		Context *struct {
			Cluster string `json:"cluster"`
		} `json:"context"`
	}
	if json.Unmarshal(raw, &probe) == nil && probe.Context != nil {
		return strings.TrimSpace(probe.Context.Cluster)
	}
	return ""
}

// RequireAgentChatPerm 校验 AI Agent 对话权限（接受平台级、目标集群级或目标集群下命名空间级的 agent.chat）。
func RequireAgentChatPerm(c *gin.Context) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if reqCluster := peekAgentChatTargetCluster(c); reqCluster != "" {
		if service.HasExplicitClusterOrScopedAgentChatPerm(p, reqCluster) {
			return true
		}
		RespondForbidden(c, "当前用户缺少目标集群 AI 对话权限: agent.chat")
		return false
	}
	if service.HasAnyAgentChatPerm(p) {
		return true
	}
	RespondForbidden(c, "当前用户缺少 AI 诊断对话权限: agent.chat")
	return false
}

// ValidateAgentChatPermissionMode 校验对话请求的 permission_mode（普通用户仅允许 auto/ask/default/acceptEdits/plan；禁止 dontAsk）。
func ValidateAgentChatPermissionMode(c *gin.Context, rawMode string) bool {
	mode := strings.TrimSpace(rawMode)
	switch mode {
	case "", "auto", "ask", "default", "acceptEdits", "plan":
		return true
	case "bypassPermissions":
		if p := middle.GetPrincipal(c); p != nil && !p.IsSuperAdmin && !p.Breakglass {
			RespondForbidden(c, "仅超级管理员允许启用 bypassPermissions 模式")
			return false
		}
		return true
	case "dontAsk":
		RespondForbidden(c, "禁止通过对话接口使用 dontAsk 权限模式")
		return false
	default:
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"msg": "不支持的 permission_mode: " + mode, "data": nil})
		return false
	}
}

// RequireAgentSettingsOrChatPerm 校验 AI Agent 设置或模型列表读取权限（agent.settings.manage 平台权限或集群级 agent.chat）。
func RequireAgentSettingsOrChatPerm(c *gin.Context) bool {
	p := middle.GetPrincipal(c)
	if p == nil || p.HasPlatformPerm("agent.settings.manage") {
		return true
	}
	return RequireAgentChatPerm(c)
}

// RequireOwnedAgentSession 校验只读会话访问权限（兼容旧调用方，等价于 RequireAgentSessionRead）。
func RequireOwnedAgentSession(c *gin.Context, sessions *service.AgentSessionStore, sessionID string) (*service.AgentSession, bool) {
	return RequireAgentSessionRead(c, sessions, sessionID)
}

// RequireAgentSessionRead 校验会话读取权限（元数据、历史消息与只读工作区文件）。
func RequireAgentSessionRead(c *gin.Context, sessions *service.AgentSessionStore, sessionID string) (*service.AgentSession, bool) {
	return requireAgentSessionAction(c, sessions, sessionID, service.CanPrincipalReadSession, "当前用户无权查看该 AI 会话")
}

// RequireAgentSessionChat 校验会话续聊/附加/停机/工具确认权限。
func RequireAgentSessionChat(c *gin.Context, sessions *service.AgentSessionStore, sessionID string) (*service.AgentSession, bool) {
	return requireAgentSessionAction(c, sessions, sessionID, service.CanPrincipalChatOnSession, "当前用户无权在该 AI 会话继续对话或操作")
}

// RequireAgentSessionMutate 校验会话修改权限（重命名、删除及工作区文件写入/上传/删除）。
func RequireAgentSessionMutate(c *gin.Context, sessions *service.AgentSessionStore, sessionID string) (*service.AgentSession, bool) {
	return requireAgentSessionAction(c, sessions, sessionID, service.CanPrincipalMutateSession, "当前用户无权修改该 AI 会话或工作区")
}

func requireAgentSessionAction(
	c *gin.Context,
	sessions *service.AgentSessionStore,
	sessionID string,
	check func(*service.AgentSession, *store.Principal) bool,
	denyMsg string,
) (*service.AgentSession, bool) {
	trimmedID := strings.TrimSpace(sessionID)
	if sessions == nil || trimmedID == "" {
		return nil, true
	}
	p := middle.GetPrincipal(c)
	sess := sessions.Get(trimmedID)
	if sess == nil {
		if service.Turns != nil {
			if turn := service.Turns.Get(trimmedID); turn != nil {
				ownerID, kind, cluster := turn.OwnershipSnapshot()
				synthetic := &service.AgentSession{
					ID:            trimmedID,
					OwnerUserID:   ownerID,
					Kind:          kind,
					SourceCluster: cluster,
				}
				if !check(synthetic, p) {
					RespondForbidden(c, denyMsg)
					return nil, false
				}
			}
		}
		return nil, true
	}
	if !check(sess, p) {
		RespondForbidden(c, denyMsg)
		return nil, false
	}
	return sess, true
}

// MustClusterPermClient 先校验集群级权限（失败返回 403），再获取目标集群 Clientset（失败返回 500）。
func MustClusterPermClient(c *gin.Context, cluster, perm string) (*kubernetes.Clientset, bool) {
	norm := FirstNonEmptyTrimmed(cluster)
	if !RequireClusterPerm(c, norm, perm) {
		return nil, false
	}
	return MustClusterClient(c, norm)
}

// MustNamespaceClient 先校验命名空间级权限（失败返回 403），再获取目标集群 Clientset（失败返回 500）。
func MustNamespaceClient(c *gin.Context, cluster, ns, perm string) (*kubernetes.Clientset, bool) {
	cl := strings.TrimSpace(cluster)
	targetNS := strings.TrimSpace(ns)
	if !RequireNamespacePerm(c, cl, targetNS, perm) {
		return nil, false
	}
	return MustClusterClient(c, cl)
}

// RequireNamespaceAnyPerm 校验主体在目标 (cluster, ns) 是否持有候选命名空间权限中的任一项。
func RequireNamespaceAnyPerm(c *gin.Context, cluster, ns string, perms ...string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	for _, perm := range perms {
		if service.PrincipalHasNamespacePerm(p, norm, ns, perm) {
			return true
		}
	}
	RespondForbidden(c, "当前用户缺少目标命名空间权限")
	return false
}

// authorizeLogDSLOrRespond 对统一日志浏览器 DSL 执行 RBAC 校对与自动注入，403/400 时直接响应。
func authorizeLogDSLOrRespond(c *gin.Context, cluster, rawQuery string) (string, bool) {
	p := middle.GetPrincipal(c)
	scoped, err := service.AuthorizeAndScopeLogDSL(cluster, rawQuery, p)
	if err != nil {
		if errors.Is(err, service.ErrLogExplorerForbidden) {
			RespondForbidden(c, err.Error())
			return "", false
		}
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return "", false
	}
	return scoped, true
}

func requireLogExplorerAnyRead(c *gin.Context, cluster string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, "monitor.observability.read") ||
		service.PrincipalAllNamespacesAllowed(p, norm, "log.read") ||
		len(service.PrincipalAllowedNamespaces(p, norm, "log.read")) > 0 {
		return true
	}
	if strings.TrimSpace(cluster) == "" {
		for cl := range p.ClusterGrants {
			if service.PrincipalHasClusterPerm(p, cl, "monitor.observability.read") ||
				service.PrincipalAllNamespacesAllowed(p, cl, "log.read") ||
				len(service.PrincipalAllowedNamespaces(p, cl, "log.read")) > 0 {
				return true
			}
		}
	}
	RespondForbidden(c, "当前用户缺少日志浏览或观测读取权限")
	return false
}

func requireLogViewWrite(c *gin.Context, cluster string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, "log.view.write") ||
		service.PrincipalAllNamespacesAllowed(p, norm, "log.view.write") ||
		len(service.PrincipalAllowedNamespaces(p, norm, "log.view.write")) > 0 {
		return true
	}
	if strings.TrimSpace(cluster) == "" {
		for cl := range p.ClusterGrants {
			if service.PrincipalHasClusterPerm(p, cl, "log.view.write") ||
				service.PrincipalAllNamespacesAllowed(p, cl, "log.view.write") ||
				len(service.PrincipalAllowedNamespaces(p, cl, "log.view.write")) > 0 {
				return true
			}
		}
	}
	RespondForbidden(c, "当前用户缺少日志保存视图管理权限: log.view.write")
	return false
}

// RequireVeleroAnyAccess 校验 Velero 读或写权限（集群级或任意命名空间授权）。
func RequireVeleroAnyAccess(c *gin.Context, cluster, perm string) ([]string, bool, bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return nil, false, true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, perm) || service.PrincipalAllNamespacesAllowed(p, norm, perm) {
		return nil, false, true
	}
	allowed := service.PrincipalAllowedNamespaces(p, norm, perm)
	if len(allowed) == 0 {
		RespondForbidden(c, "当前用户在目标集群缺少权限: "+perm)
		return nil, false, false
	}
	return allowed, true, true
}

// CanAccessVeleroNamespaces 判断一组命名空间是否均满足目标 Velero 权限（空列表视为集群全命名空间，受限用户拒绝）。
func CanAccessVeleroNamespaces(c *gin.Context, cluster, perm string, includedNS []string, nsMapping map[string]string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	norm := NormalizeClusterForRBAC(cluster)
	if service.PrincipalHasClusterPerm(p, norm, perm) || service.PrincipalAllNamespacesAllowed(p, norm, perm) {
		return true
	}
	if len(includedNS) == 0 && len(nsMapping) == 0 {
		return false
	}
	for _, ns := range includedNS {
		trimmed := strings.TrimSpace(ns)
		if trimmed == "" || trimmed == "*" || !service.PrincipalHasNamespacePerm(p, norm, trimmed, perm) {
			return false
		}
	}
	for _, targetNS := range nsMapping {
		trimmed := strings.TrimSpace(targetNS)
		if trimmed == "" || trimmed == "*" || !service.PrincipalHasNamespacePerm(p, norm, trimmed, perm) {
			return false
		}
	}
	return true
}

// VeleroIncludedNamespacesFromSpec 从 Velero Unstructured/Map 对象提取 spec.includedNamespaces（Schedule/Backup/Restore 通用）。
func VeleroIncludedNamespacesFromSpec(obj map[string]interface{}) ([]string, map[string]string) {
	if obj == nil {
		return nil, nil
	}
	spec, _ := obj["spec"].(map[string]interface{})
	if spec == nil {
		if tpl, ok := obj["template"].(map[string]interface{}); ok {
			spec = tpl
		}
	}
	if spec == nil {
		return nil, nil
	}
	if tpl, ok := spec["template"].(map[string]interface{}); ok {
		spec = tpl
	}
	var included []string
	if rawList, ok := spec["includedNamespaces"].([]interface{}); ok {
		for _, item := range rawList {
			if s, ok := item.(string); ok {
				included = append(included, s)
			}
		}
	}
	var mapping map[string]string
	if rawMap, ok := spec["namespaceMapping"].(map[string]interface{}); ok {
		mapping = make(map[string]string, len(rawMap))
		for k, v := range rawMap {
			if vs, ok := v.(string); ok {
				mapping[k] = vs
			}
		}
	}
	return included, mapping
}

// AssignAgentSessionOwnerFromCtx 若当前请求带有已认证主体，则将所属用户 ID 写入空 owner 的会话。
func AssignAgentSessionOwnerFromCtx(c *gin.Context, sessions *service.AgentSessionStore, sessionID string) {
	if p := middle.GetPrincipal(c); p != nil {
		sessions.SetOwnerUserIDIfEmpty(sessionID, p.User.ID)
	}
}

// EnsureAgentTurnOwnerFromCtx 在聊天回合启动后把新/已有会话的 OwnerUserID 绑定为当前登录用户。
func EnsureAgentTurnOwnerFromCtx(c *gin.Context, turn *service.LiveTurn, sessions *service.AgentSessionStore) {
	if p := middle.GetPrincipal(c); p != nil {
		service.EnsureChatTurnOwner(turn, sessions, p.User.ID)
	}
}

// FilterRunningTurnsForCtx 按会话归属权限过滤运行中的 Agent 回合。
func FilterRunningTurnsForCtx(c *gin.Context, items []service.RunningTurn, sessions *service.AgentSessionStore) []service.RunningTurn {
	p := middle.GetPrincipal(c)
	if p == nil {
		if items == nil {
			return make([]service.RunningTurn, 0)
		}
		return items
	}
	out := make([]service.RunningTurn, 0, len(items))
	for _, it := range items {
		if it.OwnerUserID != "" || it.Kind != "" {
			if !service.CanPrincipalReadSession(&service.AgentSession{
				ID:            it.SessionID,
				OwnerUserID:   it.OwnerUserID,
				Kind:          it.Kind,
				SourceCluster: it.SourceCluster,
			}, p) {
				continue
			}
			out = append(out, it)
			continue
		}
		// Rolling-upgrade fallback: old Redis turn meta lacks OwnerUserID/Kind.
		if sessions == nil {
			continue
		}
		sess := sessions.Get(it.SessionID)
		if sess == nil || !service.CanPrincipalReadSession(sess, p) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// FilterAgentSessionsForCtx 按当前主体过滤 AI 会话列表。
func FilterAgentSessionsForCtx(c *gin.Context, items []*service.AgentSession) []*service.AgentSession {
	return service.FilterAgentSessionsForPrincipal(items, middle.GetPrincipal(c))
}
