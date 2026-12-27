package service

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestRBACCache_MissedPubSubVersionInvalidation(t *testing.T) {
	rt, iam, _ := setupTestHARuntime(t)
	ctx := context.Background()

	bob, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "bob-cache",
		DisplayName:        "Bob Cache",
		Password:           "BobCachePass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, bob.ID, []UserBindingInput{{
		RoleID:    "role-namespace-viewer",
		ScopeType: store.ScopeNamespace,
		Cluster:   "TST-1",
		Namespace: "ns-a",
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}

	// 1. Warm local + Redis caches on Replica B
	p1, err := ResolvePrincipalCached(ctx, bob.ID)
	if err != nil || !p1.HasNamespacePerm("TST-1", "ns-a", "pod.read") || p1.HasNamespacePerm("TST-1", "ns-b", "pod.read") {
		t.Fatalf("expected ns-a only before update, got %+v err=%v", p1, err)
	}

	rbacLocalMu.RLock()
	staleEnv := rbacLocalCache[bob.ID]
	rbacLocalMu.RUnlock()

	// 2. Simulate Replica A updating DB and calling InvalidateUserRBAC (increments rbac_ver),
	// while Replica B misses the Pub/Sub message and still holds the stale local + Redis snapshot.
	if err := iam.ReplaceUserBindings(ctx, bob.ID, []store.UserRoleBinding{{
		UserID:     bob.ID,
		RoleID:     "role-namespace-viewer",
		RoleCode:   "namespace-viewer",
		RoleName:   "命名空间只读观测员",
		ScopeType:  store.ScopeNamespace,
		Cluster:    "TST-1",
		Namespaces: []string{"ns-b"},
	}}); err != nil {
		t.Fatalf("ReplaceUserBindings failed: %v", err)
	}
	InvalidateUserRBAC(ctx, bob.ID)

	// Re-inject stale envelope into Replica B local cache and Redis with old UserVersion
	staleEnv.ExpiresAt = time.Now().Add(rbacLocalCacheTTL)
	rbacLocalMu.Lock()
	rbacLocalCache[bob.ID] = staleEnv
	rbacLocalMu.Unlock()
	if raw, merr := json.Marshal(staleEnv); merr == nil {
		_ = rt.Redis.Client().Set(ctx, store.RedisKeyAuthRBAC(bob.ID), string(raw), rbacRedisCacheTTL).Err()
	}

	// 3. Even with missed Pub/Sub, UserVersion mismatch invalidates stale local & Redis snapshots immediately
	p2, err := ResolvePrincipalCached(ctx, bob.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached after rbac_ver bump failed: %v", err)
	}
	if p2.HasNamespacePerm("TST-1", "ns-a", "pod.read") || !p2.HasNamespacePerm("TST-1", "ns-b", "pod.read") {
		t.Fatalf("stale grants survived rbac_ver invalidation! p2=%+v", p2)
	}
}

func TestRBACCache_LocalTTLExpiryAndRedisErrorBypass(t *testing.T) {
	rt, iam, mr := setupTestHARuntime(t)
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "ttl-user",
		DisplayName:        "TTL User",
		Password:           "TtlUserPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:    "role-namespace-viewer",
		ScopeType: store.ScopeNamespace,
		Cluster:   "TST-1",
		Namespace: "ns-init",
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}

	pInit, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil || !pInit.HasNamespacePerm("TST-1", "ns-init", "pod.read") {
		t.Fatalf("warm cache failed: %+v err=%v", pInit, err)
	}

	// Simulate DB update without invalidation, while local TTL expired and Redis entry missing
	if err := iam.ReplaceUserBindings(ctx, u.ID, []store.UserRoleBinding{{
		UserID:     u.ID,
		RoleID:     "role-namespace-viewer",
		RoleCode:   "namespace-viewer",
		RoleName:   "命名空间只读观测员",
		ScopeType:  store.ScopeNamespace,
		Cluster:    "TST-1",
		Namespaces: []string{"ns-ttl"},
	}}); err != nil {
		t.Fatalf("ReplaceUserBindings failed: %v", err)
	}
	_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthRBAC(u.ID)).Err()
	rbacLocalMu.Lock()
	env := rbacLocalCache[u.ID]
	env.ExpiresAt = time.Now().Add(-time.Second)
	rbacLocalCache[u.ID] = env
	rbacLocalMu.Unlock()

	pTTL, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil || !pTTL.HasNamespacePerm("TST-1", "ns-ttl", "pod.read") || pTTL.HasNamespacePerm("TST-1", "ns-init", "pod.read") {
		t.Fatalf("expected expired local TTL to refresh from MySQL, got %+v err=%v", pTTL, err)
	}

	// Simulate Redis outage (real error != redis.Nil) -> must bypass local cache and query MySQL directly
	if err := iam.ReplaceUserBindings(ctx, u.ID, []store.UserRoleBinding{{
		UserID:     u.ID,
		RoleID:     "role-namespace-viewer",
		RoleCode:   "namespace-viewer",
		RoleName:   "命名空间只读观测员",
		ScopeType:  store.ScopeNamespace,
		Cluster:    "TST-1",
		Namespaces: []string{"ns-direct-mysql"},
	}}); err != nil {
		t.Fatalf("ReplaceUserBindings failed: %v", err)
	}
	mr.Close()

	pBypass, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil || !pBypass.HasNamespacePerm("TST-1", "ns-direct-mysql", "pod.read") || pBypass.HasNamespacePerm("TST-1", "ns-ttl", "pod.read") {
		t.Fatalf("expected Redis error to bypass local cache and read MySQL directly, got %+v err=%v", pBypass, err)
	}
}

func TestRBACCache_ReconnectFlushesLocalCache(t *testing.T) {
	rt, _, _ := setupTestHARuntime(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub := subscribeRBACInvalidate(ctx, rt)
	if sub == nil {
		t.Fatal("expected initial Pub/Sub subscription to succeed")
	}

	rbacLocalMu.Lock()
	rbacLocalCache["u-stale-1"] = cachedPrincipalEnvelope{
		Epoch:       "0",
		UserVersion: "0",
		ExpiresAt:   time.Now().Add(time.Minute),
		Principal:   BuildLegacyAdminPrincipal(),
	}
	rbacLocalMu.Unlock()

	done := make(chan struct{})
	go func() {
		runRBACInvalidateLoop(ctx, rt, sub)
		close(done)
	}()

	// Closing sub triggers !ok -> immediate clear, backoff 1s, and reconnect flush
	_ = sub.Close()

	// Wait briefly for !ok flush, then inject a second stale entry during disconnect window
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		rbacLocalMu.RLock()
		n := len(rbacLocalCache)
		rbacLocalMu.RUnlock()
		if n == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rbacLocalMu.Lock()
	rbacLocalCache["u-stale-during-reconnect"] = cachedPrincipalEnvelope{
		Epoch:       "0",
		UserVersion: "0",
		ExpiresAt:   time.Now().Add(time.Minute),
		Principal:   BuildLegacyAdminPrincipal(),
	}
	rbacLocalMu.Unlock()

	// After 1s backoff + reconnect, needCacheFlush must clear local cache again
	reconnDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(reconnDeadline) {
		rbacLocalMu.RLock()
		n := len(rbacLocalCache)
		rbacLocalMu.RUnlock()
		if n == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	rbacLocalMu.RLock()
	remaining := len(rbacLocalCache)
	rbacLocalMu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected reconnect loop to flush local cache, remaining=%d", remaining)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runRBACInvalidateLoop did not exit on context cancel")
	}
}

func TestRBACCache_Concurrent50GoroutinesFreezeClone(t *testing.T) {
	_, _, _ = setupTestHARuntime(t)
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "race-user",
		DisplayName:        "Race User",
		Password:           "RaceUserPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:    "role-namespace-operator",
		ScopeType: store.ScopeNamespace,
		Cluster:   "TST-1",
		Namespace: "prod",
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}

	warm, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil || !warm.HasNamespacePerm("TST-1", "prod", "pod.write") {
		t.Fatalf("warm ResolvePrincipalCached failed: %+v err=%v", warm, err)
	}

	const workers = 50
	const iters = 40
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				p, perr := ResolvePrincipalCached(ctx, u.ID)
				if perr != nil {
					errs <- perr
					return
				}
				p.Normalize()
				p.AuthSource = "session"
				p.SessionID = "sess-conc"
				p.ClusterGrants["injected"] = &store.ClusterGrant{ClusterPermissions: []string{"*"}}
				p.PlatformPermissions = append(p.PlatformPermissions, "iam.write")
				_ = p.HasNamespacePerm("TST-1", "prod", "pod.write")
				_ = p.AllowedNamespaces("TST-1", "")
				_ = p.CompatRole()
				_ = p.Clone()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ResolvePrincipalCached failed: %v", err)
	}

	clean, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("post-concurrency ResolvePrincipalCached failed: %v", err)
	}
	if clean.HasPlatformPerm("iam.write") || clean.HasClusterPerm("injected", "cluster.read") || clean.SessionID != "" {
		t.Fatalf("cached principal was mutated across clones! clean=%+v", clean)
	}
}
