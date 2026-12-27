package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	rbacRedisCacheTTL = 15 * time.Minute
	rbacLocalCacheTTL = 30 * time.Second
)

type cachedPrincipalEnvelope struct {
	Epoch       string           `json:"epoch"`
	UserVersion string           `json:"user_version"`
	ExpiresAt   time.Time        `json:"expires_at"`
	Principal   *store.Principal `json:"principal"`
}

var (
	rbacLocalMu    sync.RWMutex
	rbacLocalCache = make(map[string]cachedPrincipalEnvelope)
)

func init() {
	RegisterHACacheSyncStarter(startRBACInvalidateListener)
}

func clearRBACLocalCache() {
	rbacLocalMu.Lock()
	rbacLocalCache = make(map[string]cachedPrincipalEnvelope)
	rbacLocalMu.Unlock()
}

func startRBACInvalidateListener(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return
	}
	sub := subscribeRBACInvalidate(ctx, rt)
	go runRBACInvalidateLoop(ctx, rt, sub)
}

func subscribeRBACInvalidate(ctx context.Context, rt *HARuntime) *redis.PubSub {
	if rt == nil || rt.Redis == nil {
		return nil
	}
	sub := rt.Redis.Subscribe(ctx, store.RedisChannelInvalidate)
	if sub == nil {
		return nil
	}
	subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := sub.Receive(subCtx); err != nil {
		_ = sub.Close()
		return nil
	}
	return sub
}

func runRBACInvalidateLoop(ctx context.Context, rt *HARuntime, sub *redis.PubSub) {
	defer func() {
		if sub != nil {
			_ = sub.Close()
		}
	}()
	backoff := time.Second
	const maxBackoff = 15 * time.Second
	needCacheFlush := sub == nil

	for {
		if ctx.Err() != nil {
			return
		}
		if sub == nil {
			if !waitBackoffOrCancel(ctx, backoff) {
				return
			}
			sub = subscribeRBACInvalidate(ctx, rt)
			if sub == nil {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				needCacheFlush = true
				continue
			}
			backoff = time.Second
			if needCacheFlush {
				clearRBACLocalCache()
				needCacheFlush = false
			}
		}

		ch := sub.Channel()
	readLoop:
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					_ = sub.Close()
					sub = nil
					needCacheFlush = true
					clearRBACLocalCache()
					break readLoop
				}
				var payload struct {
					Topic string `json:"topic"`
				}
				if json.Unmarshal([]byte(msg.Payload), &payload) != nil {
					continue
				}
				handleRBACInvalidateTopic(payload.Topic)
			}
		}
	}
}

func handleRBACInvalidateTopic(topic string) {
	t := strings.TrimSpace(topic)
	if t == "" {
		return
	}
	rbacLocalMu.Lock()
	defer rbacLocalMu.Unlock()
	if t == "rbac:all" || t == "*" {
		rbacLocalCache = make(map[string]cachedPrincipalEnvelope)
		return
	}
	if uid, ok := strings.CutPrefix(t, "rbac:"); ok && uid != "" {
		delete(rbacLocalCache, uid)
	}
}

// ResolvePrincipalCached 读取并缓存用户合并后的 RBAC Principal（优先本地/Redis，回落 MySQL）
func ResolvePrincipalCached(ctx context.Context, userID string) (*store.Principal, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, store.ErrNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil, store.ErrNotFound
	}

	hasRedis := rt.Redis != nil && rt.Redis.Client() != nil
	if !hasRedis {
		return resolvePrincipalFromSnapshot(ctx, rt, uid, "", "", "", false, false, nil)
	}

	needRedisRBAC := !hasValidLocalRBAC(uid, time.Now())
	pipe := rt.Redis.Client().Pipeline()
	epochCmd := pipe.Get(ctx, store.RedisKeyAuthRBAC("epoch"))
	verCmd := pipe.Get(ctx, store.RedisKeyAuthRBACVersion(uid))
	var rbacCmd *redis.StringCmd
	if needRedisRBAC {
		rbacCmd = pipe.Get(ctx, store.RedisKeyAuthRBAC(uid))
	}
	_, _ = pipe.Exec(ctx)

	epoch, redisErr := parseRBACVersionCmd(epochCmd)
	var userVer string
	if redisErr == nil {
		userVer, redisErr = parseRBACVersionCmd(verCmd)
	}
	var (
		rbacRaw    string
		hasRBACRaw bool
	)
	if redisErr == nil && rbacCmd != nil {
		hasRBACRaw = true
		raw, err := rbacCmd.Result()
		if err == nil {
			rbacRaw = raw
		} else if !errors.Is(err, redis.Nil) {
			redisErr = err
			hasRBACRaw = false
		}
	}
	return resolvePrincipalFromSnapshot(ctx, rt, uid, epoch, userVer, rbacRaw, hasRBACRaw, true, redisErr)
}

func hasValidLocalRBAC(uid string, now time.Time) bool {
	rbacLocalMu.RLock()
	local, hasLocal := rbacLocalCache[uid]
	rbacLocalMu.RUnlock()
	return hasLocal && local.Principal != nil && now.Before(local.ExpiresAt)
}

func parseRBACVersionCmd(cmd *redis.StringCmd) (string, error) {
	if cmd == nil {
		return "0", nil
	}
	val, err := cmd.Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return "0", nil
		}
		return "", err
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return "0", nil
	}
	return trimmed, nil
}

func resolvePrincipalFromSnapshot(
	ctx context.Context,
	rt *HARuntime,
	uid, epoch, userVer, rbacRaw string,
	hasRBACRaw, hasRedis bool,
	redisErr error,
) (*store.Principal, error) {
	if hasRedis && redisErr == nil {
		now := time.Now()
		rbacLocalMu.RLock()
		local, hasLocal := rbacLocalCache[uid]
		rbacLocalMu.RUnlock()
		if hasLocal && local.Principal != nil && now.Before(local.ExpiresAt) && local.Epoch == epoch && local.UserVersion == userVer {
			return local.Principal.Clone(), nil
		}

		if !hasRBACRaw && rt.Redis != nil && rt.Redis.Client() != nil {
			if raw, err := rt.Redis.Client().Get(ctx, store.RedisKeyAuthRBAC(uid)).Result(); err == nil {
				rbacRaw = raw
				hasRBACRaw = true
			}
		}
		if hasRBACRaw && rbacRaw != "" {
			var env cachedPrincipalEnvelope
			if json.Unmarshal([]byte(rbacRaw), &env) == nil && env.Principal != nil && env.Epoch == epoch && env.UserVersion == userVer {
				env.Principal.Freeze()
				env.ExpiresAt = time.Now().Add(rbacLocalCacheTTL)
				rbacLocalMu.Lock()
				rbacLocalCache[uid] = env
				rbacLocalMu.Unlock()
				return env.Principal.Clone(), nil
			}
		}
	}

	p, err := rt.IAM.ResolvePrincipal(ctx, uid)
	if err != nil || p == nil {
		return nil, err
	}
	p.Freeze()
	if hasRedis && redisErr == nil {
		env := cachedPrincipalEnvelope{
			Epoch:       epoch,
			UserVersion: userVer,
			ExpiresAt:   time.Now().Add(rbacLocalCacheTTL),
			Principal:   p,
		}
		if encoded, merr := json.Marshal(env); merr == nil {
			_ = rt.Redis.Client().Set(ctx, store.RedisKeyAuthRBAC(uid), string(encoded), rbacRedisCacheTTL).Err()
		}
		rbacLocalMu.Lock()
		rbacLocalCache[uid] = env
		rbacLocalMu.Unlock()
	}
	return p.Clone(), nil
}

// InvalidateUserRBAC 清除指定用户的 RBAC 缓存，递增个人版本号并广播失效通知
func InvalidateUserRBAC(ctx context.Context, userID string) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rbacLocalMu.Lock()
	delete(rbacLocalCache, uid)
	rbacLocalMu.Unlock()

	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		if _, err := rt.Redis.Client().Incr(ctx, store.RedisKeyAuthRBACVersion(uid)).Result(); err != nil {
			logger.Warn("[RBAC] 递增用户 RBAC 版本失败 (%s): %v", uid, err)
		}
		_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthRBAC(uid)).Err()
		PublishInvalidate(ctx, "rbac:"+uid)
	}
}

// BumpRBACEpoch 递增全局 RBAC 角色版本并广播失效（角色权限变更时使所有关联主体立即失效）
func BumpRBACEpoch(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	clearRBACLocalCache()

	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		if _, err := rt.Redis.Client().Incr(ctx, store.RedisKeyAuthRBAC("epoch")).Result(); err != nil {
			logger.Warn("[RBAC] 递增 Redis RBAC epoch 失败: %v", err)
		}
		PublishInvalidate(ctx, "rbac:all")
	}
}

// EnsureBuiltinCatalogAndSyncRBAC 幂等刷新内置角色权限目录并广播 BumpRBACEpoch 使缓存主体立即感知变更。
func EnsureBuiltinCatalogAndSyncRBAC(ctx context.Context) error {
	rt := GetHARuntime()
	if rt == nil || rt.IAM == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := rt.IAM.EnsureBuiltinCatalog(ctx); err != nil {
		return err
	}
	BumpRBACEpoch(ctx)
	return nil
}

func allPlatformPerms() []string {
	catalog := store.BuiltinPermissionCatalog()
	out := make([]string, 0, 20)
	for _, m := range catalog {
		if m.AllowsScope(store.ScopePlatform) {
			out = append(out, m.Code)
		}
	}
	return out
}

// BuildBreakglassPrincipal 构造应急 Break-glass 超级管理员主体
func BuildBreakglassPrincipal() *store.Principal {
	p := &store.Principal{
		User: store.UserSummary{
			ID:           "breakglass",
			Username:     "breakglass-admin",
			DisplayName:  "Break-glass Admin",
			Status:       store.UserStatusActive,
			IsSuperAdmin: true,
		},
		IsSuperAdmin:        true,
		PlatformPermissions: allPlatformPerms(),
		ClusterGrants:       make(map[string]*store.ClusterGrant),
		Roles:               []store.RoleBindingSummary{},
		Breakglass:          true,
		AuthSource:          "breakglass",
	}
	p.Normalize()
	return p
}

// BuildLegacyAdminPrincipal 构造无数据库兼容模式下静态 AdminToken 对应的超级管理员主体
func BuildLegacyAdminPrincipal() *store.Principal {
	uname := strings.TrimSpace(config.AdminUser)
	if uname == "" {
		uname = "admin"
	}
	p := &store.Principal{
		User: store.UserSummary{
			ID:           "legacy-admin",
			Username:     uname,
			DisplayName:  "System Admin",
			Status:       store.UserStatusActive,
			IsSuperAdmin: true,
		},
		IsSuperAdmin:        true,
		PlatformPermissions: allPlatformPerms(),
		ClusterGrants:       make(map[string]*store.ClusterGrant),
		Roles:               []store.RoleBindingSummary{},
		AuthSource:          "legacy",
	}
	p.Normalize()
	return p
}

// BuildLegacyReadonlyPrincipal 构造无数据库兼容模式下静态 ReadonlyToken 对应的只读观测主体（cluster-viewer）
func BuildLegacyReadonlyPrincipal() *store.Principal {
	uname := strings.TrimSpace(config.ReadonlyUser)
	if uname == "" {
		uname = "readonly"
	}
	var roSpec store.BuiltinRoleSpec
	for _, rl := range store.BuiltinRoleCatalog() {
		if rl.Code == "cluster-viewer" {
			roSpec = rl
			break
		}
	}
	rolePerms := map[string][]string{roSpec.ID: roSpec.Permissions}
	bindings := []store.UserRoleBinding{
		{
			ID:            "legacy-ro-binding",
			UserID:        "legacy-readonly",
			RoleID:        roSpec.ID,
			RoleCode:      roSpec.Code,
			RoleName:      roSpec.Name,
			ScopeType:     store.ScopeCluster,
			Cluster:       "*",
			AllNamespaces: true,
			Namespaces:    []string{},
		},
	}
	p := store.BuildPrincipalFromBindings(store.UserSummary{
		ID:          "legacy-readonly",
		Username:    uname,
		DisplayName: "只读观测员",
		Status:      store.UserStatusActive,
	}, bindings, rolePerms)
	p.AuthSource = "legacy"
	return p
}
