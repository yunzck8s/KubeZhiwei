package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ErrIAMForbidden 表示当前操作需要超级管理员权限或违反系统超级管理员保护约束。
var ErrIAMForbidden = errors.New("forbidden")

// SuperAdminOnlyPermissionAgentShellExec 表示仅超级管理员允许分配的高危侧车 Shell 权限。
const SuperAdminOnlyPermissionAgentShellExec = "agent.shell.exec"

func hasSuperAdminOnlyPerm(perms []string) bool {
	for _, p := range perms {
		if strings.TrimSpace(p) == SuperAdminOnlyPermissionAgentShellExec {
			return true
		}
	}
	return false
}

func guardSuperAdminOnlyPermsMutation(perms []string, actorIsSuperAdmin bool) error {
	if actorIsSuperAdmin {
		return nil
	}
	if hasSuperAdminOnlyPerm(perms) {
		return fmt.Errorf("%w: 仅超级管理员可分配或变更包含 %s 权限的角色", ErrIAMForbidden, SuperAdminOnlyPermissionAgentShellExec)
	}
	return nil
}

func cloneHostScopePtr(hs *store.HostScope) *store.HostScope {
	if hs == nil || hs.IsZero() {
		return nil
	}
	cp := hs.Normalize()
	return &cp
}

func validateBindingHostScope(scopeType string, hs *store.HostScope) (*store.HostScope, error) {
	if hs == nil || hs.IsZero() {
		return nil, nil
	}
	if scopeType != store.ScopePlatform {
		return nil, newIAMErr(http.StatusBadRequest, "仅平台级（platform）角色绑定支持配置 host_scope")
	}
	return ValidateHostScope(hs)
}

func isSuperAdminRoleRef(roleID, roleCode string) bool {
	if strings.TrimSpace(roleID) == "role-super-admin" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(roleCode), "super-admin")
}

// hasSuperAdminRoleBinding 判断绑定集合中是否包含 super-admin 系统角色。
func hasSuperAdminRoleBinding(bindings []store.UserRoleBinding, roleMap map[string]store.Role) bool {
	for _, b := range bindings {
		if isSuperAdminRoleRef(b.RoleID, b.RoleCode) {
			return true
		}
		if roleMap != nil {
			if rl, ok := roleMap[strings.TrimSpace(b.RoleID)]; ok && isSuperAdminRoleRef(rl.ID, rl.Code) {
				return true
			}
		}
	}
	return false
}

func loadIAMRoleMap(ctx context.Context, iam store.IAMRepository) map[string]store.Role {
	out := make(map[string]store.Role)
	if iam == nil {
		return out
	}
	roles, err := iam.ListRoles(ctx)
	if err != nil {
		return out
	}
	for _, r := range roles {
		out[r.ID] = r
	}
	return out
}

// isEffectiveSuperAdmin 判断用户是否通过 is_super_admin 标志或 super-admin 角色绑定拥有超级管理员权限。
func isEffectiveSuperAdmin(ctx context.Context, iam store.IAMRepository, user *store.UserRecord) (bool, error) {
	if user == nil {
		return false, nil
	}
	if user.IsSuperAdmin {
		return true, nil
	}
	if iam == nil {
		return false, nil
	}
	bindings, err := iam.ListUserBindings(ctx, user.ID)
	if err != nil {
		return false, err
	}
	if hasSuperAdminRoleBinding(bindings, nil) {
		return true, nil
	}
	for _, b := range bindings {
		if strings.TrimSpace(b.RoleCode) == "" && strings.TrimSpace(b.RoleID) != "" {
			if rl, rerr := iam.GetRoleByID(ctx, b.RoleID); rerr == nil && rl != nil && isSuperAdminRoleRef(rl.ID, rl.Code) {
				return true, nil
			}
		}
	}
	return false, nil
}

func guardTargetSuperAdminMutation(ctx context.Context, iam store.IAMRepository, target *store.UserRecord, actorIsSuperAdmin bool) error {
	if actorIsSuperAdmin {
		return nil
	}
	isSuper, err := isEffectiveSuperAdmin(ctx, iam, target)
	if err != nil {
		return err
	}
	if isSuper {
		return fmt.Errorf("%w: 仅超级管理员可操作超级管理员账号", ErrIAMForbidden)
	}
	return nil
}

func guardDisableOrDeleteUser(ctx context.Context, iam store.IAMRepository, actorID string, target *store.UserRecord, opName string) error {
	if actorID != "" && actorID == target.ID {
		return newIAMErr(http.StatusBadRequest, "不能"+opName+"当前正在登录的账号")
	}
	if IsBuiltinUsername(target.Username) {
		return newIAMErr(http.StatusForbidden, "系统内置初始管理员受保护，不可"+opName)
	}
	isSuper, err := isEffectiveSuperAdmin(ctx, iam, target)
	if err != nil {
		return err
	}
	if isSuper && target.Status == store.UserStatusActive {
		return ensureAnotherActiveSuperAdminExists(ctx, iam, target.ID)
	}
	return nil
}

func ensureAnotherActiveSuperAdminExists(ctx context.Context, iam store.IAMRepository, excludeID string) error {
	roleMap := loadIAMRoleMap(ctx, iam)
	for page := 1; ; page++ {
		users, total, err := iam.ListUsers(ctx, store.UserFilter{Status: store.UserStatusActive, Page: page, PageSize: 200})
		if err != nil {
			return err
		}
		for _, u := range users {
			if u.ID == excludeID {
				continue
			}
			if u.IsSuperAdmin {
				return nil
			}
			bindings, berr := iam.ListUserBindings(ctx, u.ID)
			if berr != nil {
				return berr
			}
			if hasSuperAdminRoleBinding(bindings, roleMap) {
				return nil
			}
		}
		if page*200 >= total || len(users) == 0 {
			break
		}
	}
	return newIAMErr(http.StatusBadRequest, "系统至少需保留一位活跃的超级管理员")
}

func mergeNamespaceInputs(singular string, list []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(list)+1)
	add := func(v string) {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return
		}
		if _, ok := seen[trimmed]; !ok {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	if strings.TrimSpace(singular) != "" {
		for _, part := range strings.Split(singular, ",") {
			add(part)
		}
	}
	for _, item := range list {
		add(item)
	}
	return out
}
