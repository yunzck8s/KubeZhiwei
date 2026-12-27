package service

import (
	"github.com/wonderivan/logger"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

var (
	usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{2,64}$`)
	roleCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,63}$`)
)

// IAMError 带 HTTP 状态码的 IAM 业务错误
type IAMError struct {
	Status int
	Msg    string
}

func (e *IAMError) Error() string {
	return e.Msg
}

func newIAMErr(status int, msg string) error {
	return &IAMError{Status: status, Msg: msg}
}

// RoleBindingDTO 角色绑定视图对象（同时提供 namespace 单值与 namespaces 切片以对齐前端与存储契约）
type RoleBindingDTO struct {
	ID            string           `json:"id"`
	BindingID     string           `json:"binding_id,omitempty"`
	UserID        string           `json:"user_id,omitempty"`
	RoleID        string           `json:"role_id"`
	RoleCode      string           `json:"role_code"`
	RoleName      string           `json:"role_name"`
	ScopeType     string           `json:"scope_type"`
	Cluster       string           `json:"cluster,omitempty"`
	Namespace     string           `json:"namespace,omitempty"`
	Namespaces    []string         `json:"namespaces"`
	AllNamespaces bool             `json:"all_namespaces"`
	HostScope     *store.HostScope `json:"host_scope,omitempty"`
	CreatedAt     string           `json:"created_at,omitempty"`
}

// UserDTO 平台用户对外响应视图
type UserDTO struct {
	store.UserSummary
	IsBuiltin     bool             `json:"is_builtin"`
	Roles         []RoleBindingDTO `json:"roles"`
	BindingsCount int              `json:"bindings_count"`
}

// AuthMeDTO 当前认证主体完整信息（对齐 web/src/lib/rbac.ts AuthMeResponse）
type AuthMeDTO struct {
	User                UserDTO                        `json:"user"`
	IsSuperAdmin        bool                           `json:"is_super_admin"`
	PlatformPermissions []string                       `json:"platform_permissions"`
	ClusterGrants       map[string]*store.ClusterGrant `json:"cluster_grants"`
	Roles               []RoleBindingDTO               `json:"roles"`
	HostScopes          []store.HostScope              `json:"host_scopes,omitempty"`
	Breakglass          bool                           `json:"breakglass"`
}

// RoleDTO 角色对外响应视图（显式输出 is_builtin）
type RoleDTO struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ScopeLevel  string    `json:"scope_level"`
	Builtin     bool      `json:"builtin"`
	IsBuiltin   bool      `json:"is_builtin"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CreateUserInput 新建用户请求参数
type CreateUserInput struct {
	Username           string `json:"username"`
	DisplayName        string `json:"display_name"`
	Email              string `json:"email"`
	Password           string `json:"password"`
	MustChangePassword *bool  `json:"must_change_password"`
	Status             string `json:"status"`
	IsSuperAdmin       bool   `json:"is_super_admin"`
}

// UpdateUserInput 编辑用户请求参数（指针字段支持局部更新）
type UpdateUserInput struct {
	DisplayName        *string `json:"display_name"`
	Email              *string `json:"email"`
	Status             *string `json:"status"`
	IsSuperAdmin       *bool   `json:"is_super_admin"`
	MustChangePassword *bool   `json:"must_change_password"`
}

// UserBindingInput 角色绑定写入条目
type UserBindingInput struct {
	RoleID        string           `json:"role_id"`
	RoleCode      string           `json:"role_code"`
	ScopeType     string           `json:"scope_type"`
	Cluster       string           `json:"cluster"`
	Namespace     string           `json:"namespace"`
	Namespaces    []string         `json:"namespaces"`
	AllNamespaces bool             `json:"all_namespaces"`
	HostScope     *store.HostScope `json:"host_scope,omitempty"`
}

func effectiveBootstrapAdminUsername(cfg *config.AppConfig) string {
	if envUser := strings.TrimSpace(os.Getenv("KUBEA_ADMIN_USER")); envUser != "" {
		return envUser
	}
	uname := strings.TrimSpace(config.AdminUser)
	if cfg != nil && strings.TrimSpace(cfg.Auth.Username) != "" && !config.IsPlaceholderSecret(cfg.Auth.Username) {
		uname = strings.TrimSpace(cfg.Auth.Username)
	}
	if uname == "" {
		return "admin"
	}
	return uname
}

// IsBuiltinUsername 判断用户名是否为系统初始引导管理员或内置只读占位名
func IsBuiltinUsername(username string) bool {
	u := strings.TrimSpace(username)
	if u == "" {
		return false
	}
	return strings.EqualFold(u, effectiveBootstrapAdminUsername(nil))
}

// EnsureBootstrapAdmin 幂等创建或校准初始超级管理员（HA 模式首次初始化强密码门禁，非 HA 允许默认兜底）
func EnsureBootstrapAdmin(ctx context.Context, cfg *config.AppConfig) (*store.UserRecord, error) {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil, nil
	}
	return ensureBootstrapAdminOnIAM(ctx, rt.IAM, cfg)
}

func ensureBootstrapAdminOnIAM(ctx context.Context, iam store.IAMRepository, cfg *config.AppConfig) (*store.UserRecord, error) {
	if iam == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	username := effectiveBootstrapAdminUsername(cfg)
	password := config.AdminPwd
	if envPwd := os.Getenv("KUBEA_ADMIN_PWD"); envPwd != "" {
		password = envPwd
	} else if cfg != nil && cfg.Auth.Password != "" && !config.IsPlaceholderSecret(cfg.Auth.Password) {
		password = cfg.Auth.Password
	}

	secCfg := EffectiveSecurityConfig()
	haEnabled := cfg != nil && cfg.HA.Enabled
	if cfg != nil {
		tmp := config.AppConfig{Security: cfg.Security}
		config.ApplyHARBACDefaultsAndEnv(&tmp)
		secCfg = tmp.Security
	}
	if !haEnabled {
		if rt := GetHARuntime(); rt != nil && rt.HAEnabled {
			haEnabled = true
		}
	}

	_, totalUsers, err := iam.ListUsers(ctx, store.UserFilter{Page: 1, PageSize: 1})
	if err != nil {
		return nil, err
	}
	if totalUsers > 0 {
		if config.AdminPwdAutoGenerated {
			logger.Warn("数据库中已有账号，启动日志里本次随机生成的管理员密码不生效，请使用首次启动时的密码或已修改的密码")
		}
		existing, gerr := iam.GetUserByUsername(ctx, username)
		if errors.Is(gerr, store.ErrNotFound) {
			return nil, nil
		}
		if gerr != nil || existing == nil {
			return nil, gerr
		}
		if !existing.IsSuperAdmin {
			if uerr := iam.UpdateUser(ctx, existing.ID, existing.DisplayName, existing.Email, existing.Status, true, existing.MustChangePassword); uerr != nil {
				return nil, uerr
			}
			existing.IsSuperAdmin = true
		}
		return existing, nil
	}

	if haEnabled {
		if !config.AdminPwdExplicit || len(password) < 8 || password == "123456" || config.IsPlaceholderSecret(password) {
			return nil, fmt.Errorf("HA 高可用模式下首次启动必须在数据库无管理员时显式配置强管理员密码：请设置 KUBEA_ADMIN_PWD 环境变量（长度至少 8 位且禁止使用 123456 或占位符）")
		}
	} else if password == "" {
		password = "123456"
	}

	hash, err := HashBootstrapPassword(password)
	if err != nil {
		return nil, err
	}
	u, created, err := iam.EnsureInitialAdmin(ctx, username, hash)
	if err != nil || u == nil {
		return u, err
	}

	needMustChange := password == "123456" && secCfg.ShouldRequirePasswordChange()
	if created {
		if u.MustChangePassword != needMustChange || !u.IsSuperAdmin {
			if uerr := iam.UpdateUser(ctx, u.ID, u.DisplayName, u.Email, u.Status, true, needMustChange); uerr != nil {
				return nil, uerr
			}
			u.IsSuperAdmin = true
			u.MustChangePassword = needMustChange
		}
		return u, nil
	}
	if !u.IsSuperAdmin {
		if uerr := iam.UpdateUser(ctx, u.ID, u.DisplayName, u.Email, u.Status, true, u.MustChangePassword); uerr != nil {
			return nil, uerr
		}
		u.IsSuperAdmin = true
	}
	return u, nil
}

// ToUserDTO 将 UserSummary 与绑定关系组装为前端消费的 UserDTO
func ToUserDTO(u store.UserSummary, bindings []store.UserRoleBinding) UserDTO {
	roles := SerializeBindings(bindings)
	return UserDTO{
		UserSummary:   u,
		IsBuiltin:     IsBuiltinUsername(u.Username) || u.ID == "legacy-admin" || u.ID == "legacy-readonly",
		Roles:         roles,
		BindingsCount: len(roles),
	}
}

// BuildAuthMeDTO 从 *store.Principal 构造 GET /api/auth/me 响应载荷
func BuildAuthMeDTO(p *store.Principal) *AuthMeDTO {
	if p == nil {
		return nil
	}
	p.Normalize()
	roles := serializePrincipalRoles(p.Roles)
	platPerms := p.PlatformPermissions
	if p.IsSuperAdmin || p.Breakglass {
		platPerms = allPlatformPerms()
	}
	if platPerms == nil {
		platPerms = []string{}
	}
	grants := p.ClusterGrants
	if grants == nil {
		grants = make(map[string]*store.ClusterGrant)
	}
	userDTO := UserDTO{
		UserSummary:   p.User,
		IsBuiltin:     IsBuiltinUsername(p.User.Username) || p.User.ID == "legacy-admin" || p.User.ID == "legacy-readonly",
		Roles:         roles,
		BindingsCount: len(roles),
	}
	return &AuthMeDTO{
		User:                userDTO,
		IsSuperAdmin:        p.IsSuperAdmin || p.Breakglass,
		PlatformPermissions: platPerms,
		ClusterGrants:       grants,
		Roles:               roles,
		HostScopes:          p.HostScopes,
		Breakglass:          p.Breakglass,
	}
}

// SerializeBindings 将存储层角色绑定按命名空间展开并补齐 namespace 单值字段
func SerializeBindings(bindings []store.UserRoleBinding) []RoleBindingDTO {
	out := make([]RoleBindingDTO, 0, len(bindings))
	for _, b := range bindings {
		nsList := nonNilCopy(b.Namespaces)
		createdAt := ""
		if !b.CreatedAt.IsZero() {
			createdAt = b.CreatedAt.UTC().Format(time.RFC3339)
		}
		if b.ScopeType == store.ScopeNamespace && !b.AllNamespaces && len(nsList) > 1 {
			for _, ns := range nsList {
				out = append(out, RoleBindingDTO{
					ID:            b.ID,
					BindingID:     b.ID,
					UserID:        b.UserID,
					RoleID:        b.RoleID,
					RoleCode:      b.RoleCode,
					RoleName:      b.RoleName,
					ScopeType:     b.ScopeType,
					Cluster:       b.Cluster,
					Namespace:     ns,
					Namespaces:    []string{ns},
					AllNamespaces: false,
					CreatedAt:     createdAt,
				})
			}
			continue
		}
		out = append(out, RoleBindingDTO{
			ID:            b.ID,
			BindingID:     b.ID,
			UserID:        b.UserID,
			RoleID:        b.RoleID,
			RoleCode:      b.RoleCode,
			RoleName:      b.RoleName,
			ScopeType:     b.ScopeType,
			Cluster:       b.Cluster,
			Namespace:     strings.Join(nsList, ","),
			Namespaces:    nsList,
			AllNamespaces: b.AllNamespaces,
			HostScope:     cloneHostScopePtr(b.HostScope),
			CreatedAt:     createdAt,
		})
	}
	return out
}

func serializePrincipalRoles(roles []store.RoleBindingSummary) []RoleBindingDTO {
	out := make([]RoleBindingDTO, 0, len(roles))
	for _, r := range roles {
		nsList := nonNilCopy(r.Namespaces)
		if r.ScopeType == store.ScopeNamespace && !r.AllNamespaces && len(nsList) > 1 {
			for _, ns := range nsList {
				out = append(out, RoleBindingDTO{
					ID:            r.BindingID,
					BindingID:     r.BindingID,
					RoleID:        r.RoleID,
					RoleCode:      r.RoleCode,
					RoleName:      r.RoleName,
					ScopeType:     r.ScopeType,
					Cluster:       r.Cluster,
					Namespace:     ns,
					Namespaces:    []string{ns},
					AllNamespaces: false,
				})
			}
			continue
		}
		out = append(out, RoleBindingDTO{
			ID:            r.BindingID,
			BindingID:     r.BindingID,
			RoleID:        r.RoleID,
			RoleCode:      r.RoleCode,
			RoleName:      r.RoleName,
			ScopeType:     r.ScopeType,
			Cluster:       r.Cluster,
			Namespace:     strings.Join(nsList, ","),
			Namespaces:    nsList,
			AllNamespaces: r.AllNamespaces,
			HostScope:     cloneHostScopePtr(r.HostScope),
		})
	}
	return out
}

func toRoleDTO(r store.Role) RoleDTO {
	perms := nonNilCopy(r.Permissions)
	return RoleDTO{
		ID:          r.ID,
		Code:        r.Code,
		Name:        r.Name,
		Description: r.Description,
		ScopeLevel:  r.ScopeLevel,
		Builtin:     r.Builtin,
		IsBuiltin:   r.Builtin,
		Permissions: perms,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

// ListIAMRoles 列出系统内置与自定义角色
func ListIAMRoles(ctx context.Context) ([]RoleDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	roles, err := rt.IAM.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RoleDTO, 0, len(roles))
	for _, r := range roles {
		out = append(out, toRoleDTO(r))
	}
	return out, nil
}

// CreateIAMRole 创建自定义角色（默认按非超级管理员操作者执行越权保护）
func CreateIAMRole(ctx context.Context, code, name, scopeLevel, description string, perms []string) (*RoleDTO, error) {
	return CreateIAMRoleWithActor(ctx, code, name, scopeLevel, description, perms, false)
}

// CreateIAMRoleWithActor 创建自定义角色（校验编码、作用域、AllowedScopes 与 agent.shell.exec 仅超管保护）
func CreateIAMRoleWithActor(ctx context.Context, code, name, scopeLevel, description string, perms []string, actorIsSuperAdmin bool) (*RoleDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	cleanCode := strings.TrimSpace(code)
	cleanName := strings.TrimSpace(name)
	cleanScope := strings.TrimSpace(scopeLevel)
	if !roleCodePattern.MatchString(cleanCode) {
		return nil, newIAMErr(http.StatusBadRequest, "角色编码须以小写字母开头，由 2~64 位小写字母、数字、- 或 _ 组成")
	}
	if cleanName == "" || len(cleanName) > 128 {
		return nil, newIAMErr(http.StatusBadRequest, "角色名称不能为空且不超过 128 字符")
	}
	validPerms, err := validateRoleScopeAndPerms(cleanScope, perms)
	if err != nil {
		return nil, err
	}
	if err := guardSuperAdminOnlyPermsMutation(validPerms, actorIsSuperAdmin); err != nil {
		return nil, err
	}
	role := &store.Role{
		Code:        cleanCode,
		Name:        cleanName,
		Description: strings.TrimSpace(description),
		ScopeLevel:  cleanScope,
		Builtin:     false,
		Permissions: validPerms,
	}
	if err := rt.IAM.CreateRole(ctx, role); err != nil {
		return nil, err
	}
	dto := toRoleDTO(*role)
	return &dto, nil
}

// UpdateIAMRole 更新自定义角色（默认按非超级管理员操作者执行越权保护）
func UpdateIAMRole(ctx context.Context, id, name, scopeLevel, description string, perms []string) (*RoleDTO, error) {
	return UpdateIAMRoleWithActor(ctx, id, name, scopeLevel, description, perms, false)
}

// UpdateIAMRoleWithActor 更新自定义角色（禁止修改内置角色及非超管变更 agent.shell.exec 角色）
func UpdateIAMRoleWithActor(ctx context.Context, id, name, scopeLevel, description string, perms []string, actorIsSuperAdmin bool) (*RoleDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	existing, err := rt.IAM.GetRoleByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if existing.Builtin {
		return nil, newIAMErr(http.StatusForbidden, "系统内置角色受保护，不可修改")
	}
	if err := guardSuperAdminOnlyPermsMutation(existing.Permissions, actorIsSuperAdmin); err != nil {
		return nil, err
	}
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || len(cleanName) > 128 {
		return nil, newIAMErr(http.StatusBadRequest, "角色名称不能为空且不超过 128 字符")
	}
	cleanScope := strings.TrimSpace(scopeLevel)
	if cleanScope != "" && cleanScope != existing.ScopeLevel {
		return nil, newIAMErr(http.StatusBadRequest, "自定义角色的作用域不可修改，请删除后重新创建")
	}
	cleanScope = existing.ScopeLevel
	validPerms, err := validateRoleScopeAndPerms(cleanScope, perms)
	if err != nil {
		return nil, err
	}
	if err := guardSuperAdminOnlyPermsMutation(validPerms, actorIsSuperAdmin); err != nil {
		return nil, err
	}
	if err := rt.IAM.UpdateRole(ctx, existing.ID, cleanName, strings.TrimSpace(description), cleanScope, validPerms); err != nil {
		return nil, err
	}
	BumpRBACEpoch(ctx)
	updated, err := rt.IAM.GetRoleByID(ctx, existing.ID)
	if err != nil {
		return nil, err
	}
	dto := toRoleDTO(*updated)
	return &dto, nil
}

// DeleteIAMRole 删除自定义角色（默认按非超级管理员操作者执行越权保护）
func DeleteIAMRole(ctx context.Context, id string) error {
	return DeleteIAMRoleWithActor(ctx, id, false)
}

// DeleteIAMRoleWithActor 删除自定义角色（禁止删除系统内置角色或非超管删除含 agent.shell.exec 角色）
func DeleteIAMRoleWithActor(ctx context.Context, id string, actorIsSuperAdmin bool) error {
	rt, err := requireIAMRuntime()
	if err != nil {
		return err
	}
	existing, err := rt.IAM.GetRoleByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if existing.Builtin {
		return newIAMErr(http.StatusForbidden, "系统内置角色受保护，不可删除")
	}
	if err := guardSuperAdminOnlyPermsMutation(existing.Permissions, actorIsSuperAdmin); err != nil {
		return err
	}
	if err := rt.IAM.DeleteRole(ctx, existing.ID); err != nil {
		return err
	}
	BumpRBACEpoch(ctx)
	return nil
}

// ListIAMUsers 分页查询平台用户及其角色绑定摘要
func ListIAMUsers(ctx context.Context, filter store.UserFilter) ([]UserDTO, int, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, 0, err
	}
	users, total, err := rt.IAM.ListUsers(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	out := make([]UserDTO, 0, len(users))
	for _, u := range users {
		bindings, _ := rt.IAM.ListUserBindings(ctx, u.ID)
		out = append(out, ToUserDTO(u, bindings))
	}
	return out, total, nil
}

// CreateIAMUser 创建平台用户（默认按非超级管理员操作者执行越权保护）
func CreateIAMUser(ctx context.Context, in CreateUserInput) (*UserDTO, error) {
	return CreateIAMUserWithActor(ctx, in, false)
}

// CreateIAMUserWithActor 创建平台用户并校验超级管理员授予权限
func CreateIAMUserWithActor(ctx context.Context, in CreateUserInput, actorIsSuperAdmin bool) (*UserDTO, error) {
	if in.IsSuperAdmin && !actorIsSuperAdmin {
		return nil, fmt.Errorf("%w: 仅超级管理员可创建超级管理员账号", ErrIAMForbidden)
	}
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	uname := strings.TrimSpace(in.Username)
	if !usernamePattern.MatchString(uname) {
		return nil, newIAMErr(http.StatusBadRequest, "用户名须由 2~64 位字母、数字、点、下划线或连字符组成")
	}
	dname := strings.TrimSpace(in.DisplayName)
	if dname == "" {
		dname = uname
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = store.UserStatusActive
	}
	if status != store.UserStatusActive && status != store.UserStatusDisabled {
		return nil, newIAMErr(http.StatusBadRequest, "用户初始状态仅支持 active 或 disabled")
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	mustChange := true
	if in.MustChangePassword != nil {
		mustChange = *in.MustChangePassword
	}
	rec := &store.UserRecord{
		UserSummary: store.UserSummary{
			Username:           uname,
			DisplayName:        dname,
			Email:              strings.TrimSpace(in.Email),
			Status:             status,
			IsSuperAdmin:       in.IsSuperAdmin,
			MustChangePassword: mustChange,
			TokenVersion:       1,
		},
		PasswordHash: hash,
	}
	if err := rt.IAM.CreateUser(ctx, rec); err != nil {
		return nil, err
	}
	dto := ToUserDTO(rec.UserSummary, nil)
	return &dto, nil
}

// UpdateIAMUser 更新用户资料与安全标志（默认按非超级管理员操作者执行越权保护）
func UpdateIAMUser(ctx context.Context, actorID, id string, in UpdateUserInput) (*UserDTO, error) {
	return UpdateIAMUserWithActor(ctx, actorID, id, in, false)
}

// UpdateIAMUserWithActor 更新用户资料与安全标志并校验超级管理员操作边界
func UpdateIAMUserWithActor(ctx context.Context, actorID, id string, in UpdateUserInput, actorIsSuperAdmin bool) (*UserDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	targetID := strings.TrimSpace(id)
	existing, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, existing, actorIsSuperAdmin); err != nil {
		return nil, err
	}
	if in.IsSuperAdmin != nil && *in.IsSuperAdmin != existing.IsSuperAdmin && !actorIsSuperAdmin {
		return nil, fmt.Errorf("%w: 仅超级管理员可变更超级管理员权限标志", ErrIAMForbidden)
	}
	dname := existing.DisplayName
	if in.DisplayName != nil {
		dname = strings.TrimSpace(*in.DisplayName)
		if dname == "" {
			return nil, newIAMErr(http.StatusBadRequest, "显示名称不能为空")
		}
	}
	email := existing.Email
	if in.Email != nil {
		email = strings.TrimSpace(*in.Email)
	}
	status := existing.Status
	if in.Status != nil {
		status = strings.TrimSpace(*in.Status)
		if status != store.UserStatusActive && status != store.UserStatusDisabled {
			return nil, newIAMErr(http.StatusBadRequest, "用户状态仅支持 active 或 disabled")
		}
	}
	isSuper := existing.IsSuperAdmin
	if in.IsSuperAdmin != nil {
		isSuper = *in.IsSuperAdmin
	}
	mustChange := existing.MustChangePassword
	if in.MustChangePassword != nil {
		mustChange = *in.MustChangePassword
	}

	if existing.IsSuperAdmin && !isSuper {
		if IsBuiltinUsername(existing.Username) {
			return nil, newIAMErr(http.StatusForbidden, "系统内置初始管理员不可取消超管权限")
		}
		if actorID != "" && actorID == targetID {
			return nil, newIAMErr(http.StatusBadRequest, "不能取消当前登录账号自身的超管权限")
		}
		if err := ensureAnotherActiveSuperAdminExists(ctx, rt.IAM, targetID); err != nil {
			return nil, err
		}
	}
	if status == store.UserStatusDisabled && existing.Status != store.UserStatusDisabled {
		if err := guardDisableOrDeleteUser(ctx, rt.IAM, actorID, existing, "禁用"); err != nil {
			return nil, err
		}
	}

	if err := rt.IAM.UpdateUser(ctx, targetID, dname, email, status, isSuper, mustChange); err != nil {
		return nil, err
	}
	if status == store.UserStatusDisabled {
		_, _ = RevokeAllUserSessions(ctx, targetID)
	} else {
		InvalidateUserRBAC(ctx, targetID)
	}
	updated, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return nil, err
	}
	bindings, _ := rt.IAM.ListUserBindings(ctx, targetID)
	dto := ToUserDTO(updated.UserSummary, bindings)
	return &dto, nil
}

// UpdateIAMUserStatus 启用或禁用用户（默认按非超级管理员操作者执行越权保护）
func UpdateIAMUserStatus(ctx context.Context, actorID, id, status string) (*UserDTO, error) {
	return UpdateIAMUserStatusWithActor(ctx, actorID, id, status, false)
}

// UpdateIAMUserStatusWithActor 启用或禁用用户（禁用时立即吊销全部会话与刷新令牌版本）
func UpdateIAMUserStatusWithActor(ctx context.Context, actorID, id, status string, actorIsSuperAdmin bool) (*UserDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	targetID := strings.TrimSpace(id)
	st := strings.TrimSpace(status)
	if st != store.UserStatusActive && st != store.UserStatusDisabled {
		return nil, newIAMErr(http.StatusBadRequest, "status 仅支持 active 或 disabled")
	}
	existing, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, existing, actorIsSuperAdmin); err != nil {
		return nil, err
	}
	if st == store.UserStatusDisabled {
		if err := guardDisableOrDeleteUser(ctx, rt.IAM, actorID, existing, "禁用"); err != nil {
			return nil, err
		}
	}
	if err := rt.IAM.UpdateUserStatus(ctx, targetID, st); err != nil {
		return nil, err
	}
	if st == store.UserStatusDisabled {
		_, _ = RevokeAllUserSessions(ctx, targetID)
	} else {
		InvalidateUserRBAC(ctx, targetID)
	}
	updated, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return nil, err
	}
	bindings, _ := rt.IAM.ListUserBindings(ctx, targetID)
	dto := ToUserDTO(updated.UserSummary, bindings)
	return &dto, nil
}

// ResetIAMUserPassword 管理员重置用户密码并踢出所有现有会话（默认按非超级管理员操作者执行越权保护）
func ResetIAMUserPassword(ctx context.Context, id, newPassword string, mustChange bool) error {
	return ResetIAMUserPasswordWithActor(ctx, id, newPassword, mustChange, false)
}

// ResetIAMUserPasswordWithActor 管理员重置用户密码并踢出所有现有会话
func ResetIAMUserPasswordWithActor(ctx context.Context, id, newPassword string, mustChange, actorIsSuperAdmin bool) error {
	rt, err := requireIAMRuntime()
	if err != nil {
		return err
	}
	targetID := strings.TrimSpace(id)
	existing, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, existing, actorIsSuperAdmin); err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := rt.IAM.UpdateUserPassword(ctx, targetID, hash, mustChange, true); err != nil {
		return err
	}
	_, _ = RevokeAllUserSessions(ctx, targetID)
	return nil
}

// KickIAMUserSessions 强制下线目标用户的全部活跃会话（默认按非超级管理员操作者执行越权保护）
func KickIAMUserSessions(ctx context.Context, id string) (int, error) {
	return KickIAMUserSessionsWithActor(ctx, id, false)
}

// KickIAMUserSessionsWithActor 强制下线目标用户的全部活跃会话
func KickIAMUserSessionsWithActor(ctx context.Context, id string, actorIsSuperAdmin bool) (int, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return 0, err
	}
	targetID := strings.TrimSpace(id)
	existing, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return 0, err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, existing, actorIsSuperAdmin); err != nil {
		return 0, err
	}
	return RevokeAllUserSessions(ctx, targetID)
}

// DeleteIAMUser 删除用户（默认按非超级管理员操作者执行越权保护）
func DeleteIAMUser(ctx context.Context, actorID, id string) error {
	return DeleteIAMUserWithActor(ctx, actorID, id, false)
}

// DeleteIAMUserWithActor 删除用户（禁止删除自己、初始内置管理员或最后一个活跃超级管理员）
func DeleteIAMUserWithActor(ctx context.Context, actorID, id string, actorIsSuperAdmin bool) error {
	rt, err := requireIAMRuntime()
	if err != nil {
		return err
	}
	targetID := strings.TrimSpace(id)
	existing, err := rt.IAM.GetUserByID(ctx, targetID)
	if err != nil {
		return err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, existing, actorIsSuperAdmin); err != nil {
		return err
	}
	if err := guardDisableOrDeleteUser(ctx, rt.IAM, actorID, existing, "删除"); err != nil {
		return err
	}
	_, _ = RevokeAllUserSessions(ctx, targetID)
	if err := rt.IAM.DeleteUser(ctx, targetID); err != nil {
		return err
	}
	if rt.Redis != nil && rt.Redis.Client() != nil {
		_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthUserVersion(targetID)).Err()
	}
	InvalidateUserRBAC(ctx, targetID)
	return nil
}

// GetIAMUserBindings 查询指定用户的授权绑定列表
func GetIAMUserBindings(ctx context.Context, userID string) ([]RoleBindingDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(userID)
	if _, err := rt.IAM.GetUserByID(ctx, uid); err != nil {
		return nil, err
	}
	bindings, err := rt.IAM.ListUserBindings(ctx, uid)
	if err != nil {
		return nil, err
	}
	return SerializeBindings(bindings), nil
}

// PutIAMUserBindings 全量替换用户角色授权绑定并刷新 RBAC 缓存（默认按非超级管理员操作者执行越权保护）
func PutIAMUserBindings(ctx context.Context, userID string, inputs []UserBindingInput) ([]RoleBindingDTO, error) {
	return PutIAMUserBindingsWithActor(ctx, userID, inputs, false)
}

// PutIAMUserBindingsWithActor 全量替换用户角色授权绑定并校验超级管理员角色授予与保底约束
func PutIAMUserBindingsWithActor(ctx context.Context, userID string, inputs []UserBindingInput, actorIsSuperAdmin bool) ([]RoleBindingDTO, error) {
	rt, err := requireIAMRuntime()
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(userID)
	targetUser, err := rt.IAM.GetUserByID(ctx, uid)
	if err != nil {
		return nil, err
	}
	if err := guardTargetSuperAdminMutation(ctx, rt.IAM, targetUser, actorIsSuperAdmin); err != nil {
		return nil, err
	}

	normalized := make([]store.UserRoleBinding, 0, len(inputs))
	for i, in := range inputs {
		roleRef := firstNonEmpty(strings.TrimSpace(in.RoleID), strings.TrimSpace(in.RoleCode))
		if roleRef == "" {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条绑定缺少 role_id", i+1))
		}
		role, rerr := rt.IAM.GetRoleByID(ctx, roleRef)
		if rerr != nil {
			role, rerr = rt.IAM.GetRoleByCode(ctx, roleRef)
		}
		if rerr != nil || role == nil {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条绑定的角色 %q 不存在", i+1, roleRef))
		}
		if isSuperAdminRoleRef(role.ID, role.Code) && !actorIsSuperAdmin {
			return nil, fmt.Errorf("%w: 仅超级管理员可分配 super-admin 角色", ErrIAMForbidden)
		}
		if err := guardSuperAdminOnlyPermsMutation(role.Permissions, actorIsSuperAdmin); err != nil {
			return nil, err
		}
		scope := strings.TrimSpace(in.ScopeType)
		if scope == "" {
			scope = role.ScopeLevel
		}
		if scope != store.ScopePlatform && scope != store.ScopeCluster && scope != store.ScopeNamespace {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条绑定作用域 %q 非法", i+1, scope))
		}
		if scope != role.ScopeLevel {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("角色 %s 作用域为 %s，不能绑定到 %s", role.Code, role.ScopeLevel, scope))
		}
		validHostScope, herr := validateBindingHostScope(scope, in.HostScope)
		if herr != nil {
			return nil, herr
		}

		b := store.UserRoleBinding{
			UserID:        uid,
			RoleID:        role.ID,
			RoleCode:      role.Code,
			RoleName:      role.Name,
			ScopeType:     scope,
			Cluster:       strings.TrimSpace(in.Cluster),
			AllNamespaces: in.AllNamespaces,
			Namespaces:    []string{},
			HostScope:     validHostScope,
		}
		switch scope {
		case store.ScopePlatform:
			b.Cluster = ""
			b.AllNamespaces = false
		case store.ScopeCluster:
			if b.Cluster == "" {
				return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条集群级绑定必须指定 cluster", i+1))
			}
		case store.ScopeNamespace:
			if b.Cluster == "" {
				return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条命名空间级绑定必须指定 cluster", i+1))
			}
			nsList := mergeNamespaceInputs(in.Namespace, in.Namespaces)
			if !b.AllNamespaces && len(nsList) == 0 {
				return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("第 %d 条命名空间级绑定必须指定至少一个命名空间", i+1))
			}
			if b.AllNamespaces {
				nsList = []string{}
			}
			b.Namespaces = nsList
		}
		normalized = append(normalized, b)
	}

	existingBindings, berr := rt.IAM.ListUserBindings(ctx, uid)
	if berr != nil {
		return nil, berr
	}
	roleMap := loadIAMRoleMap(ctx, rt.IAM)
	if targetUser.Status == store.UserStatusActive && hasSuperAdminRoleBinding(existingBindings, roleMap) && !hasSuperAdminRoleBinding(normalized, roleMap) {
		if err := ensureAnotherActiveSuperAdminExists(ctx, rt.IAM, uid); err != nil {
			return nil, err
		}
	}

	if err := rt.IAM.ReplaceUserBindings(ctx, uid, normalized); err != nil {
		return nil, err
	}
	if updated, uerr := rt.IAM.GetUserByID(ctx, uid); uerr == nil && updated != nil {
		SetUserVersionCache(ctx, uid, updated.TokenVersion, EffectiveSecurityConfig().SessionTTL())
	}
	InvalidateUserRBAC(ctx, uid)
	saved, err := rt.IAM.ListUserBindings(ctx, uid)
	if err != nil {
		return nil, err
	}
	return SerializeBindings(saved), nil
}

func requireIAMRuntime() (*HARuntime, error) {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil, newIAMErr(http.StatusServiceUnavailable, "IAM 存储尚未启用（需要 PostgreSQL + Valkey 运行时）")
	}
	return rt, nil
}

func validateRoleScopeAndPerms(scopeLevel string, perms []string) ([]string, error) {
	if scopeLevel != store.ScopePlatform && scopeLevel != store.ScopeCluster && scopeLevel != store.ScopeNamespace {
		return nil, newIAMErr(http.StatusBadRequest, "scope_level 仅支持 platform、cluster 或 namespace")
	}
	if len(perms) == 0 {
		return nil, newIAMErr(http.StatusBadRequest, "请至少勾选一项权限")
	}
	seen := make(map[string]struct{}, len(perms))
	out := make([]string, 0, len(perms))
	for _, raw := range perms {
		code := strings.TrimSpace(raw)
		if code == "" {
			continue
		}
		meta, ok := store.LookupPermissionMeta(code)
		if !ok {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("未知的权限码: %s", code))
		}
		allowed := meta.AllowsScope(scopeLevel) ||
			(scopeLevel == store.ScopeCluster && meta.AllowsScope(store.ScopeNamespace))
		if !allowed {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("权限 %s（%s 级）不能分配给 %s 级角色", code, meta.ScopeLevel, scopeLevel))
		}
		if _, dup := seen[code]; !dup {
			seen[code] = struct{}{}
			out = append(out, code)
		}
	}
	if len(out) == 0 {
		return nil, newIAMErr(http.StatusBadRequest, "有效权限列表不能为空")
	}
	return out, nil
}

func nonNilCopy(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
