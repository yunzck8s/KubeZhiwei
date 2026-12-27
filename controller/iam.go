package controller

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IAM 平台用户、角色、权限矩阵与授权绑定控制器（/api/iam/*）
var IAM iamController

type iamController struct{}

func iamActor(ctx *gin.Context) (actorID string, isSuperAdmin bool) {
	actorID, _ = middle.PrincipalActor(ctx)
	if p := middle.GetPrincipal(ctx); p != nil {
		isSuperAdmin = p.IsSuperAdmin || p.Breakglass
	}
	return actorID, isSuperAdmin
}

func respondIAMError(ctx *gin.Context, err error) {
	status := service.AuthErrorStatus(err)
	if errors.Is(err, service.ErrIAMForbidden) {
		status = http.StatusForbidden
	}
	ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
}

// ListPermissions 返回全站 61 项权限矩阵字典：GET /api/iam/permissions
func (i *iamController) ListPermissions(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	items := store.BuiltinPermissionCatalog()
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取权限字典成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// ListClusters 返回未按当前主体裁剪的全量集群目录（供 IAM 授权抽屉选择）：GET /api/iam/clusters
func (i *iamController) ListClusters(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	seen := make(map[string]struct{}, len(service.K8s.ClientMap))
	items := make([]string, 0, len(service.K8s.ClientMap))
	for key := range service.K8s.ClientMap {
		name := strings.TrimSpace(key)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			items = append(items, name)
		}
	}
	if len(items) == 0 {
		for _, key := range service.K8s.GetClusters() {
			name := strings.TrimSpace(key)
			if name == "" {
				continue
			}
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				items = append(items, name)
			}
		}
	}
	sort.Strings(items)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取集群目录成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// ListNamespaces 返回指定集群未裁剪的全量命名空间名称目录（供 IAM 授权抽屉选择）：GET /api/iam/namespaces
func (i *iamController) ListNamespaces(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	cluster := strings.TrimSpace(ctx.Query("cluster"))
	if cluster == "" && service.K8s.Normalize("") == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "cluster 参数不能为空", "data": nil})
		return
	}
	client, ok := MustClusterClient(ctx, cluster)
	if !ok {
		return
	}
	qCtx, cancel := context.WithTimeout(ctx.Request.Context(), 10*time.Second)
	defer cancel()
	nsList, err := client.CoreV1().Namespaces().List(qCtx, metav1.ListOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "获取命名空间目录失败: " + err.Error(), "data": nil})
		return
	}
	seen := make(map[string]struct{}, len(nsList.Items))
	items := make([]string, 0, len(nsList.Items))
	for _, ns := range nsList.Items {
		name := strings.TrimSpace(ns.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			items = append(items, name)
		}
	}
	sort.Strings(items)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取命名空间目录成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// ListRoles 列出系统内置与自定义角色：GET /api/iam/roles
func (i *iamController) ListRoles(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	items, err := service.ListIAMRoles(ctx.Request.Context())
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取角色列表成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// CreateRole 创建自定义角色：POST /api/iam/roles
func (i *iamController) CreateRole(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req struct {
		Code        string   `json:"code"`
		Name        string   `json:"name"`
		ScopeLevel  string   `json:"scope_level"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	_, isSuper := iamActor(ctx)
	dto, err := service.CreateIAMRoleWithActor(ctx.Request.Context(), req.Code, req.Name, req.ScopeLevel, req.Description, req.Permissions, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建角色成功", "data": dto})
}

// UpdateRole 更新自定义角色：PUT /api/iam/roles/:id
func (i *iamController) UpdateRole(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req struct {
		Name        string   `json:"name"`
		ScopeLevel  string   `json:"scope_level"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	_, isSuper := iamActor(ctx)
	dto, err := service.UpdateIAMRoleWithActor(ctx.Request.Context(), ctx.Param("id"), req.Name, req.ScopeLevel, req.Description, req.Permissions, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新角色成功", "data": dto})
}

// DeleteRole 删除自定义角色：DELETE /api/iam/roles/:id
func (i *iamController) DeleteRole(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	_, isSuper := iamActor(ctx)
	if err := service.DeleteIAMRoleWithActor(ctx.Request.Context(), ctx.Param("id"), isSuper); err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除角色成功", "data": gin.H{"deleted": true}})
}

// ListUsers 分页检索平台用户及其绑定角色：GET /api/iam/users
func (i *iamController) ListUsers(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	page, _ := strconv.Atoi(ctx.Query("page"))
	pageSize, _ := strconv.Atoi(ctx.Query("page_size"))
	items, total, err := service.ListIAMUsers(ctx.Request.Context(), store.UserFilter{
		Keyword:  strings.TrimSpace(ctx.Query("keyword")),
		Status:   strings.TrimSpace(ctx.Query("status")),
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg": "获取用户列表成功",
		"data": gin.H{
			"items": items,
			"total": total,
		},
	})
}

// CreateUser 创建平台用户：POST /api/iam/users
func (i *iamController) CreateUser(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req service.CreateUserInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	_, isSuper := iamActor(ctx)
	dto, err := service.CreateIAMUserWithActor(ctx.Request.Context(), req, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建用户成功", "data": dto})
}

// UpdateUser 更新用户基础资料：PUT /api/iam/users/:id
func (i *iamController) UpdateUser(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req service.UpdateUserInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	actorID, isSuper := iamActor(ctx)
	dto, err := service.UpdateIAMUserWithActor(ctx.Request.Context(), actorID, ctx.Param("id"), req, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新用户成功", "data": dto})
}

// DeleteUser 删除用户账号：DELETE /api/iam/users/:id
func (i *iamController) DeleteUser(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	actorID, isSuper := iamActor(ctx)
	if err := service.DeleteIAMUserWithActor(ctx.Request.Context(), actorID, ctx.Param("id"), isSuper); err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除用户成功", "data": gin.H{"deleted": true}})
}

// UpdateUserStatus 启用或禁用用户：POST /api/iam/users/:id/status
func (i *iamController) UpdateUserStatus(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	actorID, isSuper := iamActor(ctx)
	dto, err := service.UpdateIAMUserStatusWithActor(ctx.Request.Context(), actorID, ctx.Param("id"), req.Status, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新用户状态成功", "data": dto})
}

// ResetUserPassword 管理员重置用户密码并强制下线其历史会话：POST /api/iam/users/:id/reset-password
func (i *iamController) ResetUserPassword(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req struct {
		Password           string `json:"password"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	_, isSuper := iamActor(ctx)
	if err := service.ResetIAMUserPasswordWithActor(ctx.Request.Context(), ctx.Param("id"), req.Password, req.MustChangePassword, isSuper); err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "重置密码成功", "data": gin.H{"ok": true}})
}

// KickUserSessions 强制下线目标用户全部会话：POST /api/iam/users/:id/kick
func (i *iamController) KickUserSessions(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	_, isSuper := iamActor(ctx)
	kicked, err := service.KickIAMUserSessionsWithActor(ctx.Request.Context(), ctx.Param("id"), isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已强制下线用户会话", "data": gin.H{"kicked": kicked}})
}

// GetUserBindings 获取用户当前授权绑定清单：GET /api/iam/users/:id/bindings
func (i *iamController) GetUserBindings(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.read") {
		return
	}
	items, err := service.GetIAMUserBindings(ctx.Request.Context(), ctx.Param("id"))
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取用户角色绑定成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// PutUserBindings 全量替换用户角色授权绑定：PUT /api/iam/users/:id/bindings
func (i *iamController) PutUserBindings(ctx *gin.Context) {
	if !RequirePlatformPerm(ctx, "iam.write") {
		return
	}
	var req struct {
		Bindings []service.UserBindingInput `json:"bindings"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效: " + err.Error(), "data": nil})
		return
	}
	_, isSuper := iamActor(ctx)
	items, err := service.PutIAMUserBindingsWithActor(ctx.Request.Context(), ctx.Param("id"), req.Bindings, isSuper)
	if err != nil {
		respondIAMError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "保存用户角色绑定成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}
