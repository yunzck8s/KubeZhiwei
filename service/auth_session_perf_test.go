package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

type redisPipelineRecorderHook struct {
	mu           sync.Mutex
	singleCmds   []string
	pipelineCmds [][]string
}

func (h *redisPipelineRecorderHook) reset() {
	h.mu.Lock()
	h.singleCmds = nil
	h.pipelineCmds = nil
	h.mu.Unlock()
}

func (h *redisPipelineRecorderHook) snapshot() (single []string, pipelines [][]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	single = append([]string(nil), h.singleCmds...)
	pipelines = make([][]string, len(h.pipelineCmds))
	for i, p := range h.pipelineCmds {
		pipelines[i] = append([]string(nil), p...)
	}
	return single, pipelines
}

func (h *redisPipelineRecorderHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *redisPipelineRecorderHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		h.singleCmds = append(h.singleCmds, cmd.FullName()+" "+cmdKeyArg(cmd))
		h.mu.Unlock()
		return next(ctx, cmd)
	}
}

func (h *redisPipelineRecorderHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		names := make([]string, 0, len(cmds))
		for _, c := range cmds {
			names = append(names, c.FullName()+" "+cmdKeyArg(c))
		}
		h.mu.Lock()
		h.pipelineCmds = append(h.pipelineCmds, names)
		h.mu.Unlock()
		return next(ctx, cmds)
	}
}

func cmdKeyArg(cmd redis.Cmder) string {
	args := cmd.Args()
	if len(args) > 1 {
		if s, ok := args[1].(string); ok {
			return s
		}
	}
	return ""
}

type instrumentedIAMRepo struct {
	*memIAMRepo
	getSessionByHashCalls atomic.Int32
	getUserByIDCalls      atomic.Int32
	getAPITokenHashCalls  atomic.Int32
	touchSessionCalls     atomic.Int32
	touchAPITokenCalls    atomic.Int32
	touchBlockCh          chan struct{}
}

func (r *instrumentedIAMRepo) GetSessionByTokenHash(ctx context.Context, tokenHash string) (*store.SessionRecord, error) {
	r.getSessionByHashCalls.Add(1)
	return r.memIAMRepo.GetSessionByTokenHash(ctx, tokenHash)
}

func (r *instrumentedIAMRepo) GetUserByID(ctx context.Context, id string) (*store.UserRecord, error) {
	r.getUserByIDCalls.Add(1)
	return r.memIAMRepo.GetUserByID(ctx, id)
}

func (r *instrumentedIAMRepo) GetAPITokenByHash(ctx context.Context, tokenHash string) (*store.APITokenRecord, error) {
	r.getAPITokenHashCalls.Add(1)
	return r.memIAMRepo.GetAPITokenByHash(ctx, tokenHash)
}

func (r *instrumentedIAMRepo) TouchSession(ctx context.Context, sessionID string, at time.Time) error {
	r.touchSessionCalls.Add(1)
	if r.touchBlockCh != nil {
		select {
		case <-r.touchBlockCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.memIAMRepo.TouchSession(ctx, sessionID, at)
}

func (r *instrumentedIAMRepo) TouchAPIToken(ctx context.Context, id string, at time.Time) error {
	r.touchAPITokenCalls.Add(1)
	if r.touchBlockCh != nil {
		select {
		case <-r.touchBlockCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.memIAMRepo.TouchAPIToken(ctx, id, at)
}

func resetAuthPerfStateForTest(t *testing.T) {
	t.Helper()
	clear := func() {
		sessionHintMu.Lock()
		sessionHintCache = make(map[string]sessionHintEntry)
		sessionHintMu.Unlock()
		patLocalRevokedMu.Lock()
		patLocalRevoked = make(map[string]time.Time)
		patLocalRevokedOwner = make(map[string]string)
		patLocalRevokedMu.Unlock()
		touchMu.Lock()
		touchLastAt = make(map[string]time.Time)
		touchInFlight = make(map[string]bool)
		touchMu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestAuthSessionCacheHit_SingleRTTPipeline(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, _ := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam

	hook := &redisPipelineRecorderHook{}
	rt.Redis.Client().AddHook(hook)
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "perf-sess-user",
		DisplayName:        "Perf Sess",
		Password:           "PerfSessPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:        "role-cluster-viewer",
		ScopeType:     store.ScopeCluster,
		Cluster:       "TST-1",
		AllNamespaces: true,
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}

	loginRes, err := Login.AuthWithContext(ctx, "perf-sess-user", "PerfSessPass1!", "10.0.0.1", "ua")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	// Warm RBAC local cache
	if _, err := ResolvePrincipalCached(ctx, u.ID); err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}

	// Steady-state session cache hit: must execute 1 Pipeline (1 RTT) with 5 commands and 0 PG reads
	iam.getSessionByHashCalls.Store(0)
	iam.getUserByIDCalls.Store(0)
	hook.reset()

	p, err := AuthenticateToken(ctx, loginRes.Token)
	if err != nil || p == nil || !p.HasClusterPerm("TST-1", "cluster.read") || !p.HasNamespacePerm("TST-1", "default", "pod.read") {
		t.Fatalf("AuthenticateToken failed: p=%+v err=%v", p, err)
	}
	single, pipelines := hook.snapshot()
	if len(single) != 0 {
		t.Fatalf("expected 0 standalone Redis commands on warm session hit, got %v", single)
	}
	if len(pipelines) != 1 {
		t.Fatalf("expected exactly 1 Redis Pipeline RTT on warm session hit, got %d (%v)", len(pipelines), pipelines)
	}
	if len(pipelines[0]) != 5 {
		t.Fatalf("expected 5 batched commands in 1-RTT pipeline, got %d (%v)", len(pipelines[0]), pipelines[0])
	}
	if iam.getSessionByHashCalls.Load() != 0 || iam.getUserByIDCalls.Load() != 0 {
		t.Fatalf("expected 0 PG reads on warm session hit, got sess=%d user=%d", iam.getSessionByHashCalls.Load(), iam.getUserByIDCalls.Load())
	}

	// Simulate cold replica (no local session hint) -> learns hint in 2 RTTs, then 3rd call is 1 RTT
	tokenHash := store.HashToken(loginRes.Token)
	forgetSessionHint(tokenHash)
	hook.reset()
	if _, err := AuthenticateToken(ctx, loginRes.Token); err != nil {
		t.Fatalf("cold replica AuthenticateToken failed: %v", err)
	}
	_, coldPipes := hook.snapshot()
	if len(coldPipes) != 2 {
		t.Fatalf("expected 2 pipeline RTTs on cold replica first hit, got %d", len(coldPipes))
	}
	hook.reset()
	if _, err := AuthenticateToken(ctx, loginRes.Token); err != nil {
		t.Fatalf("warmed replica AuthenticateToken failed: %v", err)
	}
	singleAfter, pipesAfter := hook.snapshot()
	if len(singleAfter) != 0 || len(pipesAfter) != 1 || len(pipesAfter[0]) != 5 {
		t.Fatalf("expected 1 RTT (5 cmds) after hint learned, single=%v pipes=%v", singleAfter, pipesAfter)
	}

	// Revocation must still immediately reject
	if err := RevokeSessionByID(ctx, p.SessionID, u.ID, loginRes.Token); err != nil {
		t.Fatalf("RevokeSessionByID failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, loginRes.Token); err == nil {
		t.Fatal("revoked session must be rejected immediately")
	}
}

func TestPATCache_HitSyncRevokeAndUserDisable(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	admin, err := EnsureBootstrapAdmin(ctx, nil)
	if err != nil {
		t.Fatalf("EnsureBootstrapAdmin failed: %v", err)
	}
	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "perf-pat-user",
		DisplayName:        "Perf PAT",
		Password:           "PerfPATPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:        "role-cluster-viewer",
		ScopeType:     store.ScopeCluster,
		Cluster:       "TST-1",
		AllNamespaces: true,
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}

	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}
	rawPAT, patRec, err := CreateMyToken(ctx, pUser, "ci-perf", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	tokenHash := store.HashToken(rawPAT)

	// 1st PAT auth populates Redis PAT + reverse lookup keys (DB hit = 1)
	p1, err := AuthenticateToken(ctx, rawPAT)
	if err != nil || p1.APITokenID != patRec.ID {
		t.Fatalf("1st PAT auth failed: p=%+v err=%v", p1, err)
	}
	if iam.getAPITokenHashCalls.Load() != 1 {
		t.Fatalf("expected 1 DB GetAPITokenByHash call on cold PAT, got %d", iam.getAPITokenHashCalls.Load())
	}
	if !mr.Exists(store.RedisKeyAuthPAT(tokenHash)) || !mr.Exists(store.RedisKeyAuthPAT("id:"+patRec.ID)) {
		t.Fatal("expected PAT cache and reverse id lookup keys in Redis")
	}

	// 2nd & 3rd PAT auth must hit Redis cache with 0 DB GetAPITokenByHash calls
	for i := 0; i < 2; i++ {
		pHit, err := AuthenticateToken(ctx, rawPAT)
		if err != nil || pHit.APITokenID != patRec.ID {
			t.Fatalf("cached PAT auth %d failed: %v", i, err)
		}
	}
	if iam.getAPITokenHashCalls.Load() != 1 {
		t.Fatalf("expected 0 extra DB GetAPITokenByHash calls on PAT cache hit, got %d", iam.getAPITokenHashCalls.Load())
	}

	// RevokeMyToken must synchronously DEL both PAT cache & reverse lookup keys
	if err := RevokeMyToken(ctx, pUser, patRec.ID); err != nil {
		t.Fatalf("RevokeMyToken failed: %v", err)
	}
	if mr.Exists(store.RedisKeyAuthPAT(tokenHash)) || mr.Exists(store.RedisKeyAuthPAT("id:"+patRec.ID)) {
		t.Fatal("expected RevokeMyToken to synchronously DEL PAT cache and id reverse lookup keys")
	}
	if _, err := AuthenticateToken(ctx, rawPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("revoked PAT must return 401, got %d (%v)", AuthErrorStatus(err), err)
	}

	// Cached PAT must immediately fail when user is disabled
	rawPAT2, _, err := CreateMyToken(ctx, pUser, "ci-disable", 30)
	if err != nil {
		t.Fatalf("CreateMyToken 2 failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT2); err != nil {
		t.Fatalf("warm PAT 2 failed: %v", err)
	}
	if _, err := UpdateIAMUserStatusWithActor(ctx, admin.ID, u.ID, store.UserStatusDisabled, true); err != nil {
		t.Fatalf("disable user failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT2); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("disabled user's cached PAT must fail immediately with 401, got %d (%v)", AuthErrorStatus(err), err)
	}

	// Re-enable, warm 3rd PAT, then delete user -> cached PAT must immediately fail
	if _, err := UpdateIAMUserStatusWithActor(ctx, admin.ID, u.ID, store.UserStatusActive, true); err != nil {
		t.Fatalf("re-enable user failed: %v", err)
	}
	rawPAT3, _, err := CreateMyToken(ctx, pUser, "ci-delete", 30)
	if err != nil {
		t.Fatalf("CreateMyToken 3 failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT3); err != nil {
		t.Fatalf("warm PAT 3 failed: %v", err)
	}
	if err := DeleteIAMUserWithActor(ctx, admin.ID, u.ID, true); err != nil {
		t.Fatalf("delete user failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT3); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("deleted user's cached PAT must fail immediately with 401, got %d (%v)", AuthErrorStatus(err), err)
	}
}

func TestAuthTouch_AsyncThrottledNonBlocking(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, _ := setupTestHARuntime(t)
	blockCh := make(chan struct{})
	iam := &instrumentedIAMRepo{
		memIAMRepo:   baseIAM,
		touchBlockCh: blockCh,
	}
	rt.IAM = iam
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "perf-touch-user",
		DisplayName:        "Perf Touch",
		Password:           "PerfTouch1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}

	// 1. Concurrent PAT hits with stale/nil LastUsedAt must not block on TouchAPIToken and must throttle to 1 call
	rawPAT, _, err := CreateMyToken(ctx, pUser, "async-touch-pat", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := AuthenticateToken(ctx, rawPAT); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent PAT auth failed: %v", e)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("expected non-blocking async TouchAPIToken, took %v", elapsed)
	}

	// 2. Session with stale LastSeenAt (>2m ago) must also trigger throttled async TouchSession without blocking
	rawSess, err := GenerateOpaqueToken(32)
	if err != nil {
		t.Fatalf("GenerateOpaqueToken failed: %v", err)
	}
	staleSeen := time.Now().UTC().Add(-5 * time.Minute)
	if err := iam.CreateSession(ctx, &store.SessionRecord{
		UserID:     u.ID,
		TokenHash:  store.HashToken(rawSess),
		ExpiresAt:  time.Now().UTC().Add(time.Hour),
		LastSeenAt: staleSeen,
		CreatedAt:  staleSeen,
	}); err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	startSess := time.Now()
	var wg2 sync.WaitGroup
	errs2 := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			if _, err := AuthenticateToken(ctx, rawSess); err != nil {
				errs2 <- err
			}
		}()
	}
	wg2.Wait()
	close(errs2)
	for e := range errs2 {
		t.Fatalf("concurrent session auth failed: %v", e)
	}
	if elapsed := time.Since(startSess); elapsed > 200*time.Millisecond {
		t.Fatalf("expected non-blocking async TouchSession, took %v", elapsed)
	}

	close(blockCh)
	waitFor(t, "async TouchAPIToken and TouchSession completion", func() bool {
		return iam.touchAPITokenCalls.Load() == 1 && iam.touchSessionCalls.Load() == 1
	})
	if got := iam.touchAPITokenCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 throttled TouchAPIToken call, got %d", got)
	}
	if got := iam.touchSessionCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 throttled TouchSession call, got %d", got)
	}
}

type faultInjectRedisHook struct {
	mu               sync.Mutex
	failCmdKeyPrefix string
	failErr          error
	active           atomic.Bool
}

func (h *faultInjectRedisHook) shouldFail(cmd redis.Cmder) bool {
	if !h.active.Load() || h.failErr == nil {
		return false
	}
	name := strings.ToLower(cmd.FullName())
	key := cmdKeyArg(cmd)
	h.mu.Lock()
	prefix := h.failCmdKeyPrefix
	h.mu.Unlock()
	if strings.HasPrefix(name+" "+key, prefix) {
		return true
	}
	if (name == "eval" || name == "evalsha") && strings.HasPrefix(prefix, "set ") {
		targetKey := strings.TrimPrefix(prefix, "set ")
		for _, a := range cmd.Args() {
			if s, ok := a.(string); ok && s == targetKey {
				return true
			}
		}
	}
	return false
}

func (h *faultInjectRedisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *faultInjectRedisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.shouldFail(cmd) {
			cmd.SetErr(h.failErr)
			return h.failErr
		}
		return next(ctx, cmd)
	}
}

func (h *faultInjectRedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := next(ctx, cmds)
		for _, c := range cmds {
			if h.shouldFail(c) {
				c.SetErr(h.failErr)
				if err == nil {
					err = h.failErr
				}
			}
		}
		return err
	}
}

func TestPATRevocation_ConcurrentPGReadAndLateBackfillReturns401(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-race-user",
		DisplayName:        "PAT Race",
		Password:           "PatRacePass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	if _, err := PutIAMUserBindingsWithActor(ctx, u.ID, []UserBindingInput{{
		RoleID:        "role-cluster-viewer",
		ScopeType:     store.ScopeCluster,
		Cluster:       "TST-1",
		AllNamespaces: true,
	}}, true); err != nil {
		t.Fatalf("PutIAMUserBindingsWithActor failed: %v", err)
	}
	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}

	rawPAT, patRec, err := CreateMyToken(ctx, pUser, "race-pat", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	tokenHash := store.HashToken(rawPAT)

	// Simulate concurrent PG read before RevokeMyToken commits
	staleRec, err := rt.IAM.GetAPITokenByHash(ctx, tokenHash)
	if err != nil || staleRec == nil || staleRec.RevokedAt != nil {
		t.Fatalf("expected non-revoked PG snapshot before revoke, got rec=%+v err=%v", staleRec, err)
	}

	// Revoke completes before late cachePATInRedis backfill runs
	if err := RevokeMyToken(ctx, pUser, patRec.ID); err != nil {
		t.Fatalf("RevokeMyToken failed: %v", err)
	}
	if !mr.Exists(store.RedisKeyAuthPAT("revoked:" + patRec.ID)) {
		t.Fatal("expected Redis PAT revocation marker key after RevokeMyToken")
	}

	// Late backfill on same replica must skip writing cache
	cachePATInRedis(ctx, rt, tokenHash, staleRec, pUser.User)
	if mr.Exists(store.RedisKeyAuthPAT(tokenHash)) || mr.Exists(store.RedisKeyAuthPAT("id:"+patRec.ID)) {
		t.Fatal("late cachePATInRedis must not backfill revoked PAT on same replica")
	}

	// Simulate another replica without local map entry: Redis revoked:<id> still blocks backfill
	patLocalRevokedMu.Lock()
	patLocalRevoked = make(map[string]time.Time)
	patLocalRevokedMu.Unlock()
	cachePATInRedis(ctx, rt, tokenHash, staleRec, pUser.User)
	if mr.Exists(store.RedisKeyAuthPAT(tokenHash)) || mr.Exists(store.RedisKeyAuthPAT("id:"+patRec.ID)) {
		t.Fatal("late cachePATInRedis must not backfill revoked PAT on remote replica when revoked:<id> exists")
	}

	// Even if a stale cache entry raced into Redis before revoked:<id> existed, auth must still return 401 and delete it
	rawStale, _ := json.Marshal(cachedPATEntry{
		TokenID:      patRec.ID,
		UserID:       u.ID,
		UserStatus:   store.UserStatusActive,
		TokenVersion: pUser.User.TokenVersion,
	})
	_ = mr.Set(store.RedisKeyAuthPAT(tokenHash), string(rawStale))
	if _, err := AuthenticateToken(ctx, rawPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked PAT with stale Redis entry, got %d (%v)", AuthErrorStatus(err), err)
	}
	if mr.Exists(store.RedisKeyAuthPAT(tokenHash)) {
		t.Fatal("expected stale cached PAT key to be deleted after revoked marker hit")
	}
}

func TestPATRevocation_RevokedCheckErrorFallsBackToPG(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-failclosed-user",
		DisplayName:        "PAT FailClosed",
		Password:           "PatFailClosed1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}

	rawPAT, patRec, err := CreateMyToken(ctx, pUser, "failclosed-pat", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	// Warm PAT cache in Redis
	if _, err := AuthenticateToken(ctx, rawPAT); err != nil {
		t.Fatalf("warm PAT auth failed: %v", err)
	}
	if !mr.Exists(store.RedisKeyAuthPAT(store.HashToken(rawPAT))) {
		t.Fatal("expected PAT cached in Redis")
	}

	// Revoke only in PG (simulating remote replica whose Redis write was missed/delayed)
	if err := iam.RevokeAPIToken(ctx, patRec.ID, u.ID); err != nil {
		t.Fatalf("PG RevokeAPIToken failed: %v", err)
	}

	// Inject error on EXISTS kubea:auth:pat:{revoked:<id>}
	hook := &faultInjectRedisHook{
		failCmdKeyPrefix: "exists " + store.RedisKeyAuthPAT("revoked:"+patRec.ID),
		failErr:          errors.New("injected valkey exists failure"),
	}
	hook.active.Store(true)
	rt.Redis.Client().AddHook(hook)

	beforePGCalls := iam.getAPITokenHashCalls.Load()
	if _, err := AuthenticateToken(ctx, rawPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 when revoked:<id> check fails and PG shows revoked, got %d (%v)", AuthErrorStatus(err), err)
	}
	if iam.getAPITokenHashCalls.Load() != beforePGCalls+1 {
		t.Fatalf("expected fail-closed fallback to PG GetAPITokenByHash, calls=%d before=%d", iam.getAPITokenHashCalls.Load(), beforePGCalls)
	}

	// Also verify finalizeRedisSessionAuth falls back to PG when session revoked:<id> EXISTS errors
	loginRes, err := Login.AuthWithContext(ctx, "pat-failclosed-user", "PatFailClosed1!", "10.0.0.2", "ua")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	pSess, err := AuthenticateToken(ctx, loginRes.Token)
	if err != nil {
		t.Fatalf("warm session auth failed: %v", err)
	}
	if err := iam.RevokeSession(ctx, pSess.SessionID, u.ID); err != nil {
		t.Fatalf("PG RevokeSession failed: %v", err)
	}
	hook.mu.Lock()
	hook.failCmdKeyPrefix = "exists " + store.RedisKeyAuthSession("revoked:"+pSess.SessionID)
	hook.mu.Unlock()
	beforeSessPGCalls := iam.getSessionByHashCalls.Load()
	if _, err := AuthenticateToken(ctx, loginRes.Token); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 when session revoked:<id> check fails and PG shows revoked, got %d (%v)", AuthErrorStatus(err), err)
	}
	if iam.getSessionByHashCalls.Load() != beforeSessPGCalls+1 {
		t.Fatalf("expected session fail-closed fallback to PG GetSessionByTokenHash, calls=%d before=%d", iam.getSessionByHashCalls.Load(), beforeSessPGCalls)
	}
}

func TestPATRevocation_ValkeyErrorLocalGuardAndIdempotentRetry(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-retry-user",
		DisplayName:        "PAT Retry",
		Password:           "PatRetryPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolvePrincipalCached failed: %v", err)
	}
	rawPAT, patRec, err := CreateMyToken(ctx, pUser, "retry-pat", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	tokenHash := store.HashToken(rawPAT)
	if _, err := AuthenticateToken(ctx, rawPAT); err != nil {
		t.Fatalf("warm PAT auth failed: %v", err)
	}

	hook := &faultInjectRedisHook{
		failCmdKeyPrefix: "set " + store.RedisKeyAuthPAT("revoked:"+patRec.ID),
		failErr:          errors.New("valkey set timeout"),
	}
	hook.active.Store(true)
	rt.Redis.Client().AddHook(hook)

	// Valkey SET error during RevokeMyToken returns 503 BEFORE committing PG revoke,
	// avoiding cross-replica split-brain while allowing idempotent retry once Valkey recovers.
	err = RevokeMyToken(ctx, pUser, patRec.ID)
	if AuthErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when Valkey revocation marker sync fails, got %d (%v)", AuthErrorStatus(err), err)
	}
	if curTok, gErr := iam.GetAPITokenByID(ctx, patRec.ID); gErr != nil || curTok == nil || curTok.RevokedAt != nil {
		t.Fatalf("expected PG token to remain unrevoked when Valkey marker sync fails, got tok=%+v err=%v", curTok, gErr)
	}
	if isLocallyRevokedPAT(patRec.ID, time.Now().UTC()) {
		t.Fatal("expected local revocation guard not to be set when Valkey pre-revoke failed")
	}

	// Valkey recovers; retrying RevokeMyToken succeeds, commits PG, and syncs marker
	hook.active.Store(false)
	if err := RevokeMyToken(ctx, pUser, patRec.ID); err != nil {
		t.Fatalf("idempotent retry RevokeMyToken after Valkey recovery failed: %v", err)
	}
	if curTok, gErr := iam.GetAPITokenByID(ctx, patRec.ID); gErr != nil || curTok == nil || curTok.RevokedAt == nil {
		t.Fatalf("expected PG token revoked after retry, got tok=%+v err=%v", curTok, gErr)
	}
	if !mr.Exists(store.RedisKeyAuthPAT("revoked:" + patRec.ID)) {
		t.Fatal("expected Redis PAT revocation marker key after retry")
	}
	if mr.Exists(store.RedisKeyAuthPAT(tokenHash)) || mr.Exists(store.RedisKeyAuthPAT("id:"+patRec.ID)) {
		t.Fatal("expected cached PAT keys to be deleted on retry")
	}

	// Another replica (empty local map) still rejects via Redis revocation marker
	patLocalRevokedMu.Lock()
	patLocalRevoked = make(map[string]time.Time)
	patLocalRevokedMu.Unlock()
	if _, err := AuthenticateToken(ctx, rawPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 after Valkey revocation sync on retry, got %d (%v)", AuthErrorStatus(err), err)
	}

	// Idempotent retry when PG is already revoked (e.g. concurrent revoke or prior crash) still returns 503 if Valkey fails, then 200 on recovery
	rawPAT2, patRec2, err := CreateMyToken(ctx, pUser, "retry-pat-2", 30)
	if err != nil {
		t.Fatalf("CreateMyToken #2 failed: %v", err)
	}
	if _, err := AuthenticateToken(ctx, rawPAT2); err != nil {
		t.Fatalf("warm PAT #2 auth failed: %v", err)
	}
	if err := iam.RevokeAPIToken(ctx, patRec2.ID, u.ID); err != nil {
		t.Fatalf("PG RevokeAPIToken #2 failed: %v", err)
	}
	hook.mu.Lock()
	hook.failCmdKeyPrefix = "set " + store.RedisKeyAuthPAT("revoked:"+patRec2.ID)
	hook.mu.Unlock()
	hook.active.Store(true)
	if err := RevokeMyToken(ctx, pUser, patRec2.ID); AuthErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on retry when PG already revoked and Valkey fails, got %d (%v)", AuthErrorStatus(err), err)
	}
	hook.active.Store(false)
	if err := RevokeMyToken(ctx, pUser, patRec2.ID); err != nil {
		t.Fatalf("expected retry after Valkey recovery to succeed, got %v", err)
	}
}

type failRevokeIAMRepo struct {
	*instrumentedIAMRepo
	revokeErr error
	getByIDFn func(ctx context.Context, id string) (*store.APITokenRecord, error)
}

func (r *failRevokeIAMRepo) RevokeAPIToken(_ context.Context, _, _ string) error {
	return r.revokeErr
}

func (r *failRevokeIAMRepo) GetAPITokenByID(ctx context.Context, id string) (*store.APITokenRecord, error) {
	if r.getByIDFn != nil {
		return r.getByIDFn(ctx, id)
	}
	return r.instrumentedIAMRepo.GetAPITokenByID(ctx, id)
}

func TestPATRevocation_NonOwnerDoesNotPoisonLocalGuardAndPGErrorRollsBack(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	victim, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-victim",
		DisplayName:        "Victim",
		Password:           "VictimPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor(victim) failed: %v", err)
	}
	attacker, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-attacker",
		DisplayName:        "Attacker",
		Password:           "AttackerPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor(attacker) failed: %v", err)
	}
	pVictim, err := ResolvePrincipalCached(ctx, victim.ID)
	if err != nil {
		t.Fatal(err)
	}
	pAttacker, err := ResolvePrincipalCached(ctx, attacker.ID)
	if err != nil {
		t.Fatal(err)
	}

	rawVictimPAT, victimRec, err := CreateMyToken(ctx, pVictim, "victim-pat", 30)
	if err != nil {
		t.Fatalf("CreateMyToken failed: %v", err)
	}
	victimHash := store.HashToken(rawVictimPAT)
	if _, err := AuthenticateToken(ctx, rawVictimPAT); err != nil {
		t.Fatalf("warm victim PAT auth failed: %v", err)
	}

	// 1. Attacker attempting to revoke victim's PAT must return 404 and MUST NOT poison local/Redis guards
	err = RevokeMyToken(ctx, pAttacker, victimRec.ID)
	if AuthErrorStatus(err) != http.StatusNotFound {
		t.Fatalf("expected 404 when non-owner revokes PAT, got %d (%v)", AuthErrorStatus(err), err)
	}
	if isLocallyRevokedPAT(victimRec.ID, time.Now().UTC()) {
		t.Fatal("non-owner revoke attempt must not mark victim PAT locally revoked")
	}
	if mr.Exists(store.RedisKeyAuthPAT("revoked:" + victimRec.ID)) {
		t.Fatal("non-owner revoke attempt must not set Redis revoked marker")
	}
	if !mr.Exists(store.RedisKeyAuthPAT(victimHash)) {
		t.Fatal("non-owner revoke attempt must not evict victim Redis PAT cache")
	}
	if _, err := AuthenticateToken(ctx, rawVictimPAT); err != nil {
		t.Fatalf("victim PAT must remain valid after non-owner revoke attempt: %v", err)
	}

	// 2. PG error after Redis marker write must roll back both Redis marker and local guard
	rt.IAM = &failRevokeIAMRepo{instrumentedIAMRepo: iam, revokeErr: store.ErrLockTimeout}
	err = RevokeMyToken(ctx, pVictim, victimRec.ID)
	if err == nil || AuthErrorStatus(err) != http.StatusInternalServerError {
		t.Fatalf("expected 500 on PG RevokeAPIToken error, got %v", err)
	}
	if isLocallyRevokedPAT(victimRec.ID, time.Now().UTC()) {
		t.Fatal("local guard must be rolled back on PG RevokeAPIToken failure")
	}
	if mr.Exists(store.RedisKeyAuthPAT("revoked:" + victimRec.ID)) {
		t.Fatal("Redis revoked marker must be rolled back on PG RevokeAPIToken failure")
	}
	rt.IAM = iam
	if _, err := AuthenticateToken(ctx, rawVictimPAT); err != nil {
		t.Fatalf("victim PAT must still authenticate after rolled-back revoke: %v", err)
	}

	// 3. Uncertain PG commit (RevokeAPIToken fails AND re-read GetAPITokenByID fails) must stay fail-closed
	var getCalls atomic.Int32
	rt.IAM = &failRevokeIAMRepo{
		instrumentedIAMRepo: iam,
		revokeErr:           errors.New("pg write timeout"),
		getByIDFn: func(ctx context.Context, id string) (*store.APITokenRecord, error) {
			if getCalls.Add(1) == 1 {
				return iam.GetAPITokenByID(ctx, id)
			}
			return nil, errors.New("pg read timeout")
		},
	}
	err = RevokeMyToken(ctx, pVictim, victimRec.ID)
	if err == nil {
		t.Fatal("expected error on uncertain PG RevokeAPIToken failure")
	}
	if !isLocallyRevokedPAT(victimRec.ID, time.Now().UTC()) {
		t.Fatal("local guard must remain set (fail-closed) when PG revocation outcome is uncertain")
	}
	if !mr.Exists(store.RedisKeyAuthPAT("revoked:" + victimRec.ID)) {
		t.Fatal("Redis revoked marker must remain set (fail-closed) when PG revocation outcome is uncertain")
	}
	rt.IAM = iam
	if _, err := AuthenticateToken(ctx, rawVictimPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 fail-closed while revoked marker remains intact, got %d (%v)", AuthErrorStatus(err), err)
	}
}

type scriptedRevokeIAMRepo struct {
	*instrumentedIAMRepo
	mu          sync.Mutex
	failNext    bool
	firstPaused chan struct{}
	releaseFail chan struct{}
}

func (r *scriptedRevokeIAMRepo) RevokeAPIToken(ctx context.Context, id, userID string) error {
	r.mu.Lock()
	shouldFail := r.failNext
	if shouldFail {
		r.failNext = false
	}
	r.mu.Unlock()
	if shouldFail {
		if r.firstPaused != nil {
			close(r.firstPaused)
		}
		if r.releaseFail != nil {
			<-r.releaseFail
		}
		return errors.New("transient pg write failure on request 1")
	}
	return r.instrumentedIAMRepo.RevokeAPIToken(ctx, id, userID)
}

func TestPATRevocation_ConcurrentRevokeFailureDoesNotClearWinnerMarker(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, baseIAM, mr := setupTestHARuntime(t)
	iam := &instrumentedIAMRepo{memIAMRepo: baseIAM}
	rt.IAM = iam
	ctx := context.Background()

	u, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username:           "pat-concurrent-user",
		DisplayName:        "PAT Concurrent",
		Password:           "PatConcPass1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatalf("CreateIAMUserWithActor failed: %v", err)
	}
	pUser, err := ResolvePrincipalCached(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawPAT, patRec, err := CreateMyToken(ctx, pUser, "conc-pat", 30)
	if err != nil {
		t.Fatal(err)
	}
	tokenHash := store.HashToken(rawPAT)
	if _, err := AuthenticateToken(ctx, rawPAT); err != nil {
		t.Fatalf("warm PAT auth failed: %v", err)
	}

	// 1. Concurrent RevokeMyToken on the same token: R1 fails PG while R2 queues behind per-token lock and succeeds PG.
	//    Serialized lock + CAS pending rollback ensures R2 cleanly promotes marker to committed "1".
	paused := make(chan struct{})
	release := make(chan struct{})
	scripted := &scriptedRevokeIAMRepo{
		instrumentedIAMRepo: iam,
		failNext:            true,
		firstPaused:         paused,
		releaseFail:         release,
	}
	rt.IAM = scripted

	err1Ch := make(chan error, 1)
	err2Ch := make(chan error, 1)
	go func() { err1Ch <- RevokeMyToken(ctx, pUser, patRec.ID) }()
	<-paused
	go func() { err2Ch <- RevokeMyToken(ctx, pUser, patRec.ID) }()
	// Let R2 start waiting on the per-token lock before R1 fails PG and rolls back.
	time.Sleep(40 * time.Millisecond)
	close(release)

	if err1 := <-err1Ch; err1 == nil {
		t.Fatal("expected R1 to return PG failure")
	}
	if err2 := <-err2Ch; err2 != nil {
		t.Fatalf("expected R2 to succeed after R1 rolled back, got %v", err2)
	}
	if got, err := mr.Get(store.RedisKeyAuthPAT("revoked:" + patRec.ID)); err != nil || got != "1" {
		t.Fatalf("expected committed Redis marker '1', got %q err=%v", got, err)
	}

	// 2. Stale delayed rollback (e.g. if R1's lock expired and R2 succeeded or holds a newer pending token)
	//    must NEVER delete the committed "1" marker, another op's pending marker, or the local guard.
	staleOp := "stale-op-after-lock-expiry"
	// Even if R1 holds a fresh lock token or no lock, CAS refuses to delete "1" or another opToken's marker.
	clearPATRevokedPendingInRedis(ctx, rt, patRec.ID, staleOp)
	forgetLocalRevokedPATIfOwned(patRec.ID, staleOp)
	if !mr.Exists(store.RedisKeyAuthPAT("revoked:" + patRec.ID)) {
		t.Fatal("stale rollback deleted committed Redis revocation marker")
	}
	if !isLocallyRevokedPAT(patRec.ID, time.Now().UTC()) {
		t.Fatal("stale rollback cleared committed local revocation guard")
	}

	// Also verify even when a stale caller acquired lock later while key holds pending:<otherOp>,
	// clearPATRevokedPendingInRedis refuses to delete pending:<otherOp>.
	owner2 := "winner-op-2"
	rel2, err := acquireRedisPATRevokeLock(ctx, rt, patRec.ID, owner2)
	if err != nil {
		t.Fatal(err)
	}
	_ = mr.Del(store.RedisKeyAuthPAT("revoked:" + patRec.ID))
	if err := markPATRevokedPendingInRedis(ctx, rt, patRec.ID, tokenHash, owner2); err != nil {
		t.Fatal(err)
	}
	rel2()
	relStale, err := acquireRedisPATRevokeLock(ctx, rt, patRec.ID, staleOp)
	if err != nil {
		t.Fatal(err)
	}
	clearPATRevokedPendingInRedis(ctx, rt, patRec.ID, staleOp)
	relStale()
	if got, gErr := mr.Get(store.RedisKeyAuthPAT("revoked:" + patRec.ID)); gErr != nil || got != "pending:"+owner2 {
		t.Fatalf("stale op must not clear winner pending marker, got %q err=%v", got, gErr)
	}

	// Simulate another replica with empty local guard & stale cached PAT: must reject with 401
	patLocalRevokedMu.Lock()
	patLocalRevoked = make(map[string]time.Time)
	patLocalRevokedOwner = make(map[string]string)
	patLocalRevokedMu.Unlock()
	rawStale, _ := json.Marshal(cachedPATEntry{
		TokenID:      patRec.ID,
		UserID:       u.ID,
		UserStatus:   store.UserStatusActive,
		TokenVersion: pUser.User.TokenVersion,
	})
	_ = mr.Set(store.RedisKeyAuthPAT(tokenHash), string(rawStale))
	rt.IAM = iam
	if _, err := AuthenticateToken(ctx, rawPAT); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 on remote replica with stale cache while marker intact, got %d (%v)", AuthErrorStatus(err), err)
	}
}
