package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	patRedisCacheTTL          = 60 * time.Second
	patRevokedMarkerTTL       = 5 * time.Minute
	patRevokeLockTTL          = 30 * time.Second
	patRevokeWorkTimeout      = patRevokeLockTTL - 5*time.Second
	patRevokeLockWait         = 2 * time.Second
	patRevokeLockRetryStep    = 25 * time.Millisecond
	touchSessionInterval      = 2 * time.Minute
	touchAPITokenInterval     = time.Minute
	asyncTouchTimeout         = 3 * time.Second
	maxConcurrentAsyncTouches = 64
	maxSessionHints           = 4096
	maxLocalRevokedPATs       = 4096
)

var (
	patMarkPendingRevokedScript = redis.NewScript(`
if redis.call("GET", KEYS[2]) ~= ARGV[3] then
	return 0
end
if redis.call("PEXPIRE", KEYS[1], ARGV[2]) == 0 then
	redis.call("SET", KEYS[1], ARGV[1], "PX", ARGV[2])
end
return 1
`)

	patClearPendingRevokedScript = redis.NewScript(`
if redis.call("GET", KEYS[2]) ~= ARGV[2] then
	return 0
end
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)
)

type cachedSessionEntry struct {
	SessionID    string    `json:"session_id"`
	UserID       string    `json:"user_id"`
	TokenVersion int64     `json:"token_version"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type cachedPATEntry struct {
	TokenID            string     `json:"token_id"`
	UserID             string     `json:"user_id"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	Revoked            bool       `json:"revoked"`
	UserStatus         string     `json:"user_status"`
	TokenVersion       int64      `json:"token_version"`
	MustChangePassword bool       `json:"must_change_password,omitempty"`
	LastUsedAt         *time.Time `json:"last_used_at,omitempty"`
}

type sessionHintEntry struct {
	SessionID string
	UserID    string
	ExpiresAt time.Time
}

type patTokenLockEntry struct {
	held chan struct{}
	refs int
}

var (
	sessionHintMu    sync.RWMutex
	sessionHintCache = make(map[string]sessionHintEntry)

	patLocalRevokedMu    sync.RWMutex
	patLocalRevokedRT    *HARuntime
	patLocalRevoked      = make(map[string]time.Time)
	patLocalRevokedOwner = make(map[string]string)

	patRevokeLocalMu    sync.Mutex
	patRevokeTokenLocks = make(map[string]*patTokenLockEntry)

	touchMu       sync.Mutex
	touchLastAt   = make(map[string]time.Time)
	touchInFlight = make(map[string]bool)
	asyncTouchSem = make(chan struct{}, maxConcurrentAsyncTouches)
)

func authenticatePATFromRedis(ctx context.Context, rt *HARuntime, tokenHash string, now time.Time) (*store.Principal, error, bool) {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return nil, nil, false
	}
	raw, err := rt.Redis.Client().Get(ctx, store.RedisKeyAuthPAT(tokenHash)).Result()
	if err != nil || raw == "" {
		return nil, nil, false
	}
	var entry cachedPATEntry
	if json.Unmarshal([]byte(raw), &entry) != nil || entry.TokenID == "" || entry.UserID == "" {
		return nil, nil, false
	}
	if isLocallyRevokedPAT(entry.TokenID, now) {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌已过期或已吊销"), true
	}
	if entry.Revoked || (entry.ExpiresAt != nil && now.After(*entry.ExpiresAt)) {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌已过期或已吊销"), true
	}
	if entry.UserStatus != store.UserStatusActive {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, newAuthErr(http.StatusUnauthorized, "所属账号已禁用或不存在"), true
	}

	needRedisRBAC := !hasValidLocalRBAC(entry.UserID, time.Now())
	pipe := rt.Redis.Client().Pipeline()
	revokedCmd := pipe.Exists(ctx, store.RedisKeyAuthPAT("revoked:"+entry.TokenID))
	userVerCmd := pipe.Get(ctx, store.RedisKeyAuthUserVersion(entry.UserID))
	epochCmd := pipe.Get(ctx, store.RedisKeyAuthRBAC("epoch"))
	rbacVerCmd := pipe.Get(ctx, store.RedisKeyAuthRBACVersion(entry.UserID))
	var rbacCmd *redis.StringCmd
	if needRedisRBAC {
		rbacCmd = pipe.Get(ctx, store.RedisKeyAuthRBAC(entry.UserID))
	}
	_, _ = pipe.Exec(ctx)

	if revokedCmd == nil || revokedCmd.Err() != nil {
		return nil, nil, false
	}
	if revokedCmd.Val() > 0 {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, newAuthErr(http.StatusUnauthorized, "访问令牌已过期或已吊销"), true
	}

	cachedVer, hasVer := parseRedisInt64Cmd(userVerCmd)
	if !hasVer || cachedVer != entry.TokenVersion {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, nil, false
	}

	epoch, rbacErr := parseRBACVersionCmd(epochCmd)
	var rbacVer string
	if rbacErr == nil {
		rbacVer, rbacErr = parseRBACVersionCmd(rbacVerCmd)
	}
	rbacRaw, hasRBACRaw, rbacErr := readRBACPayloadCmd(rbacCmd, rbacErr)

	p, perr := resolvePrincipalFromSnapshot(ctx, rt, entry.UserID, epoch, rbacVer, rbacRaw, hasRBACRaw, true, rbacErr)
	if perr != nil || p == nil || p.User.Status != store.UserStatusActive {
		deleteCachedPATFromRedis(ctx, rt, tokenHash, entry.TokenID)
		return nil, newAuthErr(http.StatusUnauthorized, "所属账号已禁用或不存在"), true
	}
	if p.User.MustChangePassword {
		return nil, newAuthErr(http.StatusForbidden, "首次登录或密码已重置，请先修改密码"), true
	}
	if entry.LastUsedAt == nil || now.Sub(*entry.LastUsedAt) > touchAPITokenInterval {
		scheduleAsyncTouchPAT(rt.IAM, entry.TokenID, now)
	} else {
		seedAsyncTouch("pat:"+entry.TokenID, *entry.LastUsedAt)
	}
	out := p.Clone()
	out.AuthSource = "pat"
	out.SessionID = ""
	out.APITokenID = entry.TokenID
	return out, nil, true
}

func authenticateSessionFromRedis(ctx context.Context, rt *HARuntime, tokenHash string, now time.Time) (string, *store.Principal, error, bool) {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return "", nil, nil, false
	}

	if hint, hasHint := getSessionHint(tokenHash); hasHint {
		needRedisRBAC := !hasValidLocalRBAC(hint.UserID, time.Now())
		pipe := rt.Redis.Client().Pipeline()
		sessCmd := pipe.Get(ctx, store.RedisKeyAuthSession(tokenHash))
		revokedCmd := pipe.Exists(ctx, store.RedisKeyAuthSession("revoked:"+hint.SessionID))
		userVerCmd := pipe.Get(ctx, store.RedisKeyAuthUserVersion(hint.UserID))
		epochCmd := pipe.Get(ctx, store.RedisKeyAuthRBAC("epoch"))
		rbacVerCmd := pipe.Get(ctx, store.RedisKeyAuthRBACVersion(hint.UserID))
		var rbacCmd *redis.StringCmd
		if needRedisRBAC {
			rbacCmd = pipe.Get(ctx, store.RedisKeyAuthRBAC(hint.UserID))
		}
		_, _ = pipe.Exec(ctx)

		entry, ok := parseCachedSessionCmd(sessCmd)
		if !ok {
			if errors.Is(sessCmd.Err(), redis.Nil) {
				forgetSessionHint(tokenHash)
			}
			return "", nil, nil, false
		}
		if entry.SessionID == hint.SessionID && entry.UserID == hint.UserID {
			return finalizeRedisSessionAuth(ctx, rt, tokenHash, entry, now, revokedCmd, userVerCmd, epochCmd, rbacVerCmd, rbacCmd)
		}
		rememberSessionHint(tokenHash, entry.SessionID, entry.UserID, entry.ExpiresAt)
		return verifyRedisSessionDetails(ctx, rt, tokenHash, entry, now, epochCmd)
	}

	pipe := rt.Redis.Client().Pipeline()
	sessCmd := pipe.Get(ctx, store.RedisKeyAuthSession(tokenHash))
	epochCmd := pipe.Get(ctx, store.RedisKeyAuthRBAC("epoch"))
	_, _ = pipe.Exec(ctx)

	entry, ok := parseCachedSessionCmd(sessCmd)
	if !ok {
		return "", nil, nil, false
	}
	if now.After(entry.ExpiresAt) {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, entry.SessionID)
		return "", nil, newAuthErr(http.StatusUnauthorized, "会话已过期或已注销"), true
	}
	rememberSessionHint(tokenHash, entry.SessionID, entry.UserID, entry.ExpiresAt)
	return verifyRedisSessionDetails(ctx, rt, tokenHash, entry, now, epochCmd)
}

func verifyRedisSessionDetails(
	ctx context.Context,
	rt *HARuntime,
	tokenHash string,
	entry cachedSessionEntry,
	now time.Time,
	epochCmd *redis.StringCmd,
) (string, *store.Principal, error, bool) {
	needRedisRBAC := !hasValidLocalRBAC(entry.UserID, time.Now())
	pipe := rt.Redis.Client().Pipeline()
	revokedCmd := pipe.Exists(ctx, store.RedisKeyAuthSession("revoked:"+entry.SessionID))
	userVerCmd := pipe.Get(ctx, store.RedisKeyAuthUserVersion(entry.UserID))
	rbacVerCmd := pipe.Get(ctx, store.RedisKeyAuthRBACVersion(entry.UserID))
	var rbacCmd *redis.StringCmd
	if needRedisRBAC {
		rbacCmd = pipe.Get(ctx, store.RedisKeyAuthRBAC(entry.UserID))
	}
	_, _ = pipe.Exec(ctx)
	return finalizeRedisSessionAuth(ctx, rt, tokenHash, entry, now, revokedCmd, userVerCmd, epochCmd, rbacVerCmd, rbacCmd)
}

func finalizeRedisSessionAuth(
	ctx context.Context,
	rt *HARuntime,
	tokenHash string,
	entry cachedSessionEntry,
	now time.Time,
	revokedCmd *redis.IntCmd,
	userVerCmd, epochCmd, rbacVerCmd, rbacCmd *redis.StringCmd,
) (string, *store.Principal, error, bool) {
	if revokedCmd == nil || revokedCmd.Err() != nil {
		return "", nil, nil, false
	}
	if now.After(entry.ExpiresAt) || revokedCmd.Val() > 0 {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, entry.SessionID)
		return "", nil, newAuthErr(http.StatusUnauthorized, "会话已过期或已注销"), true
	}
	cachedVer, hasVer := parseRedisInt64Cmd(userVerCmd)
	if !hasVer || cachedVer != entry.TokenVersion {
		return "", nil, nil, false
	}

	epoch, rbacErr := parseRBACVersionCmd(epochCmd)
	var rbacVer string
	if rbacErr == nil {
		rbacVer, rbacErr = parseRBACVersionCmd(rbacVerCmd)
	}
	rbacRaw, hasRBACRaw, rbacErr := readRBACPayloadCmd(rbacCmd, rbacErr)

	p, perr := resolvePrincipalFromSnapshot(ctx, rt, entry.UserID, epoch, rbacVer, rbacRaw, hasRBACRaw, true, rbacErr)
	if perr != nil || p == nil || p.User.Status != store.UserStatusActive {
		deleteCachedSessionFromRedis(ctx, rt, tokenHash, entry.SessionID)
		return "", nil, newAuthErr(http.StatusUnauthorized, "账号不可用或已被禁用"), true
	}
	scheduleAsyncTouchSession(rt.IAM, entry.SessionID, now)
	return entry.SessionID, p, nil, true
}

func parseCachedSessionCmd(cmd *redis.StringCmd) (cachedSessionEntry, bool) {
	if cmd == nil {
		return cachedSessionEntry{}, false
	}
	val, err := cmd.Result()
	if err != nil || val == "" {
		return cachedSessionEntry{}, false
	}
	var entry cachedSessionEntry
	if json.Unmarshal([]byte(val), &entry) != nil || entry.UserID == "" {
		return cachedSessionEntry{}, false
	}
	return entry, true
}

func parseRedisInt64Cmd(cmd *redis.StringCmd) (int64, bool) {
	if cmd == nil {
		return 0, false
	}
	val, err := cmd.Result()
	if err != nil {
		return 0, false
	}
	v, perr := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
	if perr != nil {
		return 0, false
	}
	return v, true
}

func readRBACPayloadCmd(cmd *redis.StringCmd, priorErr error) (string, bool, error) {
	if priorErr != nil || cmd == nil {
		return "", false, priorErr
	}
	raw, err := cmd.Result()
	if err == nil {
		return raw, true, nil
	}
	if errors.Is(err, redis.Nil) {
		return "", true, nil
	}
	return "", false, err
}

func cacheSessionInRedis(ctx context.Context, tokenHash, sessionID, userID string, tokenVersion int64, expiresAt time.Time) {
	rememberSessionHint(tokenHash, sessionID, userID, expiresAt)
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return
	}
	raw, err := json.Marshal(cachedSessionEntry{
		SessionID:    sessionID,
		UserID:       userID,
		TokenVersion: tokenVersion,
		ExpiresAt:    expiresAt.UTC(),
	})
	if err != nil {
		return
	}
	if err := rt.Redis.Client().Set(ctx, store.RedisKeyAuthSession(tokenHash), string(raw), ttl).Err(); err != nil {
		logger.Warn("[Auth] 写入 Redis 会话缓存失败: %v", err)
	}
	if sessionID != "" {
		_ = rt.Redis.Client().Set(ctx, store.RedisKeyAuthSession("sid:"+sessionID), tokenHash, ttl).Err()
	}
}

func deleteCachedSessionFromRedis(ctx context.Context, rt *HARuntime, tokenHash, sessionID string) {
	if tokenHash != "" {
		forgetSessionHint(tokenHash)
	}
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}
	if tokenHash != "" {
		_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthSession(tokenHash)).Err()
	}
	if sessionID != "" {
		_ = rt.Redis.Client().Del(ctx, store.RedisKeyAuthSession("sid:"+sessionID)).Err()
	}
}

func isSessionMarkedRevokedInRedis(ctx context.Context, rt *HARuntime, sessionID string) bool {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil || sessionID == "" {
		return false
	}
	n, err := rt.Redis.Client().Exists(ctx, store.RedisKeyAuthSession("revoked:"+sessionID)).Result()
	return err == nil && n > 0
}

func isPATMarkedRevokedInRedis(ctx context.Context, rt *HARuntime, tokenID string) (bool, error) {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return false, nil
	}
	n, err := rt.Redis.Client().Exists(ctx, store.RedisKeyAuthPAT("revoked:"+tokenID)).Result()
	return n > 0, err
}

// cachePATInRedis 返回本地或共享吊销标记是否禁止本次认证。共享标记不可读时，由调用者已校验的 PostgreSQL 记录决定鉴权且跳过缓存回填。
func cachePATInRedis(ctx context.Context, rt *HARuntime, tokenHash string, rec *store.APITokenRecord, u store.UserSummary) (revoked bool) {
	if rec == nil || tokenHash == "" {
		return false
	}
	tid := strings.TrimSpace(rec.ID)
	if tid == "" {
		return false
	}
	if rec.RevokedAt != nil || isLocallyRevokedPAT(tid, time.Now().UTC()) {
		return true
	}
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return false
	}
	if marked, err := isPATMarkedRevokedInRedis(ctx, rt, tid); err != nil || marked {
		return marked
	}
	ttl := patRedisCacheTTL
	if rec.ExpiresAt != nil {
		rem := time.Until(*rec.ExpiresAt)
		if rem <= 0 {
			return false
		}
		if rem < ttl {
			ttl = rem
		}
	}
	raw, err := json.Marshal(cachedPATEntry{
		TokenID:            tid,
		UserID:             rec.UserID,
		ExpiresAt:          rec.ExpiresAt,
		Revoked:            rec.RevokedAt != nil,
		UserStatus:         u.Status,
		TokenVersion:       u.TokenVersion,
		MustChangePassword: u.MustChangePassword,
		LastUsedAt:         rec.LastUsedAt,
	})
	if err != nil {
		return false
	}
	pipe := rt.Redis.Client().Pipeline()
	pipe.Set(ctx, store.RedisKeyAuthPAT(tokenHash), string(raw), ttl)
	pipe.Set(ctx, store.RedisKeyAuthPAT("id:"+tid), tokenHash, ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		logger.Warn("[Auth] 写入 Redis PAT 缓存失败: %v", err)
	}
	return false
}

func acquireLocalPATRevokeLock(ctx context.Context, tokenID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	patRevokeLocalMu.Lock()
	ent := patRevokeTokenLocks[tokenID]
	if ent == nil {
		ent = &patTokenLockEntry{held: make(chan struct{}, 1)}
		patRevokeTokenLocks[tokenID] = ent
	}
	ent.refs++
	patRevokeLocalMu.Unlock()

	dropRef := func() {
		patRevokeLocalMu.Lock()
		ent.refs--
		if ent.refs == 0 {
			delete(patRevokeTokenLocks, tokenID)
		}
		patRevokeLocalMu.Unlock()
	}
	select {
	case <-ctx.Done():
		dropRef()
		return nil, ctx.Err()
	case ent.held <- struct{}{}:
		// Cancellation can race with the lock becoming available.
		if err := ctx.Err(); err != nil {
			<-ent.held
			dropRef()
			return nil, err
		}
	}
	return sync.OnceFunc(func() {
		<-ent.held
		dropRef()
	}), nil
}

func acquireRedisPATRevokeLock(ctx context.Context, rt *HARuntime, tokenID, owner string) (func(), error) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return func() {}, nil
	}
	lockKey := store.RedisKeyAuthPATRevokeLock(tid)
	waitCtx, cancel := context.WithTimeout(ctx, patRevokeLockWait)
	defer cancel()
	for waitCtx.Err() == nil {
		acquired, err := rt.Redis.AcquireLock(waitCtx, lockKey, owner, patRevokeLockTTL)
		if err != nil {
			break
		}
		if acquired {
			var once sync.Once
			return func() {
				once.Do(func() {
					relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
					_, _ = rt.Redis.ReleaseLock(relCtx, lockKey, owner)
					relCancel()
				})
			}, nil
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(patRevokeLockRetryStep):
		}
	}
	return nil, newAuthErr(http.StatusServiceUnavailable, "同步吊销状态到缓存失败，请重试")
}

func markPATRevokedInRedis(ctx context.Context, rt *HARuntime, tokenID, tokenHash string) error {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return nil
	}
	revokedKey := store.RedisKeyAuthPAT("revoked:" + tid)
	var setErr error
	for attempt := 0; attempt < 2; attempt++ {
		baseCtx := context.Background()
		if attempt == 0 && ctx != nil && ctx.Err() == nil {
			baseCtx = ctx
		}
		opCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		setErr = rt.Redis.Client().Set(opCtx, revokedKey, "1", patRevokedMarkerTTL).Err()
		cancel()
		if setErr == nil {
			break
		}
		if attempt == 0 {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if setErr != nil {
		return newAuthErr(http.StatusServiceUnavailable, "同步吊销状态到缓存失败，请重试")
	}
	deleteCachedPATBestEffort(ctx, rt, tokenHash, tid)
	return nil
}

func markPATRevokedPendingInRedis(ctx context.Context, rt *HARuntime, tokenID, tokenHash, opToken string) error {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return nil
	}
	revokedKey := store.RedisKeyAuthPAT("revoked:" + tid)
	lockKey := store.RedisKeyAuthPATRevokeLock(tid)
	pendingVal := "pending:" + opToken
	for attempt := 0; attempt < 2 && ctx.Err() == nil; attempt++ {
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		applied, err := patMarkPendingRevokedScript.Run(opCtx, rt.Redis.Client(), []string{revokedKey, lockKey}, pendingVal, patRevokedMarkerTTL.Milliseconds(), opToken).Int()
		cancel()
		if err == nil && applied == 1 {
			deleteCachedPATBestEffort(ctx, rt, tokenHash, tid)
			return nil
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return newAuthErr(http.StatusServiceUnavailable, "同步吊销状态到缓存失败，请重试")
}

func deleteCachedPATBestEffort(ctx context.Context, rt *HARuntime, tokenHash, tokenID string) {
	tid := strings.TrimSpace(tokenID)
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	invCtx, invCancel := context.WithTimeout(ctx, 2*time.Second)
	defer invCancel()
	if strings.TrimSpace(tokenHash) != "" || tid != "" {
		deleteCachedPATFromRedis(invCtx, rt, strings.TrimSpace(tokenHash), tid)
	}
	if tid != "" {
		invalidateCachedPATByID(invCtx, rt, tid)
	}
}

func clearPATRevokedPendingInRedis(ctx context.Context, rt *HARuntime, tokenID, opToken string) bool {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || strings.TrimSpace(opToken) == "" || ctx.Err() != nil {
		return false
	}
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return true
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	removed, err := patClearPendingRevokedScript.Run(
		opCtx,
		rt.Redis.Client(),
		[]string{store.RedisKeyAuthPAT("revoked:" + tid), store.RedisKeyAuthPATRevokeLock(tid)},
		"pending:"+opToken,
		opToken,
	).Int()
	return err == nil && removed == 1
}

func syncLocalRevokedPATRuntimeLocked() {
	rt := GetHARuntime()
	if rt != nil && patLocalRevokedRT != rt {
		if patLocalRevokedRT != nil {
			patLocalRevoked = make(map[string]time.Time)
			patLocalRevokedOwner = make(map[string]string)
		}
		patLocalRevokedRT = rt
	}
}

func evictExpiredAndCapLocalRevokedLocked(now time.Time) {
	for k, v := range patLocalRevoked {
		if now.After(v) {
			delete(patLocalRevoked, k)
			delete(patLocalRevokedOwner, k)
		}
	}
	for len(patLocalRevoked) >= maxLocalRevokedPATs {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range patLocalRevoked {
			if oldestKey == "" || v.Before(oldestExp) {
				oldestKey = k
				oldestExp = v
			}
		}
		if oldestKey == "" {
			break
		}
		delete(patLocalRevoked, oldestKey)
		delete(patLocalRevokedOwner, oldestKey)
	}
}

func rememberLocalRevokedPAT(tokenID string, ttl time.Duration) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || ttl <= 0 {
		return
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)
	patLocalRevokedMu.Lock()
	syncLocalRevokedPATRuntimeLocked()
	evictExpiredAndCapLocalRevokedLocked(now)
	patLocalRevoked[tid] = exp
	patLocalRevokedOwner[tid] = ""
	patLocalRevokedMu.Unlock()
}

func rememberLocalPendingRevokedPAT(tokenID, opToken string, ttl time.Duration) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || ttl <= 0 {
		return
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)
	patLocalRevokedMu.Lock()
	syncLocalRevokedPATRuntimeLocked()
	evictExpiredAndCapLocalRevokedLocked(now)
	if prevExp, exists := patLocalRevoked[tid]; exists && !now.After(prevExp) {
		if exp.After(prevExp) {
			patLocalRevoked[tid] = exp
		}
		patLocalRevokedMu.Unlock()
		return
	}
	patLocalRevoked[tid] = exp
	patLocalRevokedOwner[tid] = opToken
	patLocalRevokedMu.Unlock()
}

func forgetLocalRevokedPAT(tokenID string) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" {
		return
	}
	patLocalRevokedMu.Lock()
	delete(patLocalRevoked, tid)
	delete(patLocalRevokedOwner, tid)
	patLocalRevokedMu.Unlock()
}

func forgetLocalRevokedPATIfOwned(tokenID, opToken string) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || strings.TrimSpace(opToken) == "" {
		return
	}
	patLocalRevokedMu.Lock()
	if patLocalRevokedOwner[tid] == opToken {
		delete(patLocalRevoked, tid)
		delete(patLocalRevokedOwner, tid)
	}
	patLocalRevokedMu.Unlock()
}

func isLocallyRevokedPAT(tokenID string, now time.Time) bool {
	tid := strings.TrimSpace(tokenID)
	if tid == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rt := GetHARuntime()
	patLocalRevokedMu.RLock()
	if rt != nil && patLocalRevokedRT != nil && patLocalRevokedRT != rt {
		patLocalRevokedMu.RUnlock()
		return false
	}
	exp, ok := patLocalRevoked[tid]
	patLocalRevokedMu.RUnlock()
	return ok && !now.After(exp)
}

func deleteCachedPATFromRedis(ctx context.Context, rt *HARuntime, tokenHash, tokenID string) {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}
	pipe := rt.Redis.Client().Pipeline()
	hasCmd := false
	if tokenHash != "" {
		pipe.Del(ctx, store.RedisKeyAuthPAT(tokenHash))
		hasCmd = true
	}
	if tokenID != "" {
		pipe.Del(ctx, store.RedisKeyAuthPAT("id:"+tokenID))
		hasCmd = true
	}
	if hasCmd {
		_, _ = pipe.Exec(ctx)
	}
}

func invalidateCachedPATByID(ctx context.Context, rt *HARuntime, tokenID string) {
	tid := strings.TrimSpace(tokenID)
	if tid == "" || rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return
	}
	idKey := store.RedisKeyAuthPAT("id:" + tid)
	tokenHash, err := rt.Redis.Client().Get(ctx, idKey).Result()
	if err == nil && strings.TrimSpace(tokenHash) != "" {
		pipe := rt.Redis.Client().Pipeline()
		pipe.Del(ctx, store.RedisKeyAuthPAT(strings.TrimSpace(tokenHash)))
		pipe.Del(ctx, idKey)
		_, _ = pipe.Exec(ctx)
		return
	}
	_ = rt.Redis.Client().Del(ctx, idKey).Err()
}

func getSessionHint(tokenHash string) (sessionHintEntry, bool) {
	if tokenHash == "" {
		return sessionHintEntry{}, false
	}
	sessionHintMu.RLock()
	h, ok := sessionHintCache[tokenHash]
	sessionHintMu.RUnlock()
	if !ok || time.Now().UTC().After(h.ExpiresAt) {
		return sessionHintEntry{}, false
	}
	return h, true
}

func rememberSessionHint(tokenHash, sessionID, userID string, expiresAt time.Time) {
	if tokenHash == "" || sessionID == "" || userID == "" {
		return
	}
	sessionHintMu.Lock()
	if len(sessionHintCache) >= maxSessionHints {
		now := time.Now().UTC()
		for k, v := range sessionHintCache {
			if now.After(v.ExpiresAt) {
				delete(sessionHintCache, k)
			}
		}
		if len(sessionHintCache) >= maxSessionHints {
			sessionHintCache = make(map[string]sessionHintEntry)
		}
	}
	sessionHintCache[tokenHash] = sessionHintEntry{
		SessionID: sessionID,
		UserID:    userID,
		ExpiresAt: expiresAt.UTC(),
	}
	sessionHintMu.Unlock()
}

func forgetSessionHint(tokenHash string) {
	if tokenHash == "" {
		return
	}
	sessionHintMu.Lock()
	delete(sessionHintCache, tokenHash)
	sessionHintMu.Unlock()
}

func seedAsyncTouch(key string, at time.Time) {
	if key == "" || at.IsZero() {
		return
	}
	touchMu.Lock()
	if prev, ok := touchLastAt[key]; !ok || at.After(prev) {
		touchLastAt[key] = at
	}
	touchMu.Unlock()
}

func scheduleAsyncTouchSession(iam store.IAMRepository, sessionID string, now time.Time) {
	if iam == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	scheduleAsyncTouch("sess:"+sessionID, touchSessionInterval, now, func(tCtx context.Context) error {
		return iam.TouchSession(tCtx, sessionID, now)
	})
}

func scheduleAsyncTouchPAT(iam store.IAMRepository, tokenID string, now time.Time) {
	if iam == nil || strings.TrimSpace(tokenID) == "" {
		return
	}
	scheduleAsyncTouch("pat:"+tokenID, touchAPITokenInterval, now, func(tCtx context.Context) error {
		return iam.TouchAPIToken(tCtx, tokenID, now)
	})
}

func scheduleAsyncTouch(key string, interval time.Duration, now time.Time, fn func(context.Context) error) {
	touchMu.Lock()
	if touchInFlight[key] {
		touchMu.Unlock()
		return
	}
	if last, ok := touchLastAt[key]; ok && now.Sub(last) < interval {
		touchMu.Unlock()
		return
	}
	select {
	case asyncTouchSem <- struct{}{}:
	default:
		touchMu.Unlock()
		return
	}
	if len(touchLastAt) >= maxSessionHints*2 {
		cutoff := now.Add(-10 * time.Minute)
		for k, v := range touchLastAt {
			if v.Before(cutoff) {
				delete(touchLastAt, k)
			}
		}
		if len(touchLastAt) >= maxSessionHints*2 {
			touchLastAt = make(map[string]time.Time)
		}
	}
	touchInFlight[key] = true
	touchLastAt[key] = now
	touchMu.Unlock()

	go func() {
		defer func() {
			<-asyncTouchSem
			touchMu.Lock()
			delete(touchInFlight, key)
			touchMu.Unlock()
		}()
		tCtx, cancel := context.WithTimeout(context.Background(), asyncTouchTimeout)
		defer cancel()
		if err := fn(tCtx); err != nil {
			logger.Debug("[Auth] 异步更新活跃时间失败 (%s): %v", key, err)
		}
	}()
}

// SetUserVersionCache 写入 Redis 用户令牌版本号
func SetUserVersionCache(ctx context.Context, userID string, version int64, ttl time.Duration) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil || strings.TrimSpace(userID) == "" {
		return
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	_ = rt.Redis.Client().Set(ctx, store.RedisKeyAuthUserVersion(userID), strconv.FormatInt(version, 10), ttl).Err()
}
