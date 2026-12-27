package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	// LLMRouterRequestIDHeader Sidecar 每次 LLM 请求携带的稳定去重标识头（并发子任务与重试各不相同）。
	LLMRouterRequestIDHeader = "X-Kubea-Request-Id"

	defaultLLMRouteTTL = 30 * time.Minute
	maxLLMRouteTTL     = 2 * time.Hour
	llmRouteRedisOpTTL = 2 * time.Second
)

var (
	llmRequestIDPattern      = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	forbiddenUpstreamHeaders = []string{
		"X-Kubea-Upstream-Url",
		"X-Upstream-Url",
		"X-Target-Url",
		"X-Base-Url",
		"X-Upstream-Base-Url",
		"X-Provider-Base-Url",
	}
	forbiddenUpstreamQueryParams = []string{
		"upstream_url",
		"target_url",
		"base_url",
		"upstream_base_url",
		"provider_base_url",
	}
)

type llmRequestIDCtxKey struct{}

// WithLLMRequestID 将经过校验的 X-Kubea-Request-Id 写入请求上下文。
func WithLLMRequestID(ctx context.Context, reqID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if id := strings.TrimSpace(reqID); id != "" {
		return context.WithValue(ctx, llmRequestIDCtxKey{}, id)
	}
	return ctx
}

func llmRequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(llmRequestIDCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// valkeyLLMRouteMeta 写入 Valkey kubea:agent:llm_route:{<turnToken>}:v1 的零密钥路由元数据。
// 严禁包含任何 api_key 明文或 Sidecar 提供的上游 URL。
type valkeyLLMRouteMeta struct {
	TokenSHA256      string                            `json:"token_sha256"`
	AuthTokenSHA256  string                            `json:"auth_token_sha256"`
	UserID           string                            `json:"user_id"`
	SessionID        string                            `json:"session_id"`
	TurnID           string                            `json:"turn_id"`
	RoleKind         string                            `json:"role_kind,omitempty"`
	SessionCommand   string                            `json:"session_command,omitempty"`
	MainProviderID   string                            `json:"main_provider_id"`
	MainModel        string                            `json:"main_model"`
	MainProtocol     string                            `json:"main_protocol"`
	SubProviderID    string                            `json:"sub_provider_id,omitempty"`
	SubModel         string                            `json:"sub_model,omitempty"`
	SubProtocol      string                            `json:"sub_protocol,omitempty"`
	OwnerScope       string                            `json:"owner_scope,omitempty"`
	LeaseGeneration  int64                             `json:"lease_generation"`
	ExpiresAt        int64                             `json:"expires_at"`
	ReconcileTargets []store.AgentUsageReconcileTarget `json:"reconcile_targets,omitempty"`
}

type llmRouterValkeyState struct {
	mu             sync.RWMutex
	redis          *store.RedisStore
	reliability    store.AgentReliabilityRepository
	routeTTL       time.Duration
	standaloneReqs map[string]*store.AgentModelRequestRecord
}

func (r *AgentLLMRouter) ensureValkeyState() *llmRouterValkeyState {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.valkey == nil {
		r.valkey = &llmRouterValkeyState{
			routeTTL:       defaultLLMRouteTTL,
			standaloneReqs: make(map[string]*store.AgentModelRequestRecord),
		}
	}
	return r.valkey
}

// SetRedisStore 挂载 Valkey 存储（单测或显式初始化调用；未挂载时自动回落 GetHARuntime().Redis）。
func (r *AgentLLMRouter) SetRedisStore(rs *store.RedisStore) {
	st := r.ensureValkeyState()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.redis = rs
	st.mu.Unlock()
}

// SetReliabilityRepo 挂载 P3 可靠性仓储（用于 agent_model_requests 请求级计费去重）。
func (r *AgentLLMRouter) SetReliabilityRepo(repo store.AgentReliabilityRepository) {
	st := r.ensureValkeyState()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.reliability = repo
	st.mu.Unlock()
}

// SetRouteTTL 设置 Valkey 路由元数据 TTL（严格封顶于 maxLLMRouteTTL）。
func (r *AgentLLMRouter) SetRouteTTL(ttl time.Duration) {
	st := r.ensureValkeyState()
	if st == nil {
		return
	}
	if ttl <= 0 {
		ttl = defaultLLMRouteTTL
	}
	if ttl > maxLLMRouteTTL {
		ttl = maxLLMRouteTTL
	}
	st.mu.Lock()
	st.routeTTL = ttl
	st.mu.Unlock()
}

func (r *AgentLLMRouter) activeRedis() *store.RedisStore {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	st := r.valkey
	r.mu.RUnlock()
	if st != nil {
		st.mu.RLock()
		rs := st.redis
		st.mu.RUnlock()
		if rs != nil {
			return rs
		}
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		return rt.Redis
	}
	return nil
}

func (r *AgentLLMRouter) activeReliabilityRepo() store.AgentReliabilityRepository {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	st := r.valkey
	r.mu.RUnlock()
	if st != nil {
		st.mu.RLock()
		repo := st.reliability
		st.mu.RUnlock()
		if repo != nil {
			return repo
		}
	}
	if Agent != nil && Agent.ReliabilityRepo != nil {
		return Agent.ReliabilityRepo
	}
	return nil
}

func (r *AgentLLMRouter) effectiveRouteTTL() time.Duration {
	if r == nil {
		return defaultLLMRouteTTL
	}
	r.mu.RLock()
	st := r.valkey
	r.mu.RUnlock()
	ttl := defaultLLMRouteTTL
	if st != nil {
		st.mu.RLock()
		if st.routeTTL > 0 {
			ttl = st.routeTTL
		}
		st.mu.RUnlock()
	}
	if ttl > maxLLMRouteTTL {
		ttl = maxLLMRouteTTL
	}
	return ttl
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func constantTimeHexEqual(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// syncRegisterTurnValkey 在 RegisterTurn 后将零密钥路由元数据写入 Valkey {<turnToken>} 键，
// 并在独立的 {<sid>} 键写入 turnToken 索引以支持跨副本结束/取消时主动 DEL（严禁跨槽 Lua）。
func (r *AgentLLMRouter) syncRegisterTurnValkey(cp, src *LLMRouteEntry) {
	if r == nil || cp == nil || cp.MainCreds == nil {
		return
	}
	if src != nil {
		cp.LeaseGeneration = src.LeaseGeneration
		cp.ExpiresAt = src.ExpiresAt
	}
	ttl := r.effectiveRouteTTL()
	if cp.SessionCommand != "" {
		ttl = min(ttl, 30*time.Second)
		if bound := cp.CreatedAt.Add(ttl); cp.ExpiresAt.IsZero() || cp.ExpiresAt.After(bound) {
			cp.ExpiresAt = bound
		}
	}
	if cp.ExpiresAt.IsZero() {
		cp.ExpiresAt = cp.CreatedAt.Add(ttl)
	} else if maxExp := cp.CreatedAt.Add(maxLLMRouteTTL); cp.ExpiresAt.After(maxExp) {
		cp.ExpiresAt = maxExp
	}
	if cp.LeaseGeneration <= 0 {
		if gen := getLocalTurnLeaseGen(cp.SessionID, cp.TurnID); gen > 0 {
			cp.LeaseGeneration = gen
		} else {
			cp.LeaseGeneration = 1
		}
	}

	rs := r.activeRedis()
	if rs == nil {
		return
	}
	rem := time.Until(cp.ExpiresAt)
	if rem <= 0 {
		rem = ttl
	}
	if rem > maxLLMRouteTTL {
		rem = maxLLMRouteTTL
	}

	meta := valkeyLLMRouteMeta{
		TokenSHA256:      sha256HexString(cp.TurnToken),
		AuthTokenSHA256:  sha256HexString(cp.RouterAuthToken),
		UserID:           strings.TrimSpace(cp.UserID),
		SessionID:        strings.TrimSpace(cp.SessionID),
		TurnID:           strings.TrimSpace(cp.TurnID),
		RoleKind:         strings.TrimSpace(cp.RoleKind),
		SessionCommand:   cp.SessionCommand,
		MainProviderID:   strings.TrimSpace(cp.MainCreds.ProviderID),
		MainModel:        strings.TrimSpace(cp.MainCreds.Model),
		MainProtocol:     cp.protocolFor(cp.MainCreds, false),
		OwnerScope:       strings.TrimSpace(cp.MainCreds.OwnerScope),
		LeaseGeneration:  cp.LeaseGeneration,
		ExpiresAt:        cp.ExpiresAt.UTC().UnixMilli(),
		ReconcileTargets: append([]store.AgentUsageReconcileTarget(nil), cp.ReconcileTargets...),
	}
	if cp.SubCreds != nil && strings.TrimSpace(cp.SubCreds.ProviderID) != "" {
		meta.SubProviderID = strings.TrimSpace(cp.SubCreds.ProviderID)
		meta.SubModel = strings.TrimSpace(cp.SubCreds.Model)
		meta.SubProtocol = cp.protocolFor(cp.SubCreds, true)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		logger.Warn("agent llm-router: 序列化 Valkey 路由元数据失败: " + err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), llmRouteRedisOpTTL)
	defer cancel()
	// 纯单键写入 {<turnToken>}，与 {<sid>} 完全隔离（严禁跨槽 Lua）
	if err := rs.Client().Set(ctx, store.RedisKeyAgentLLMRoute(cp.TurnToken), string(raw), rem).Err(); err != nil {
		logger.Warn("agent llm-router: 写入 Valkey 路由元数据失败: " + err.Error())
	}
	if meta.SessionID != "" && meta.TurnID != "" {
		_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLLMToken(meta.SessionID, meta.TurnID), cp.TurnToken, rem).Err()
	}
}

// syncUnregisterTurnValkey 主动 DEL Valkey 中的 {<turnToken>} 路由键及独立 {<sid>} 反向索引键。
func (r *AgentLLMRouter) syncUnregisterTurnValkey(turnToken string, entry *LLMRouteEntry) {
	rs := r.activeRedis()
	if rs == nil || strings.TrimSpace(turnToken) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), llmRouteRedisOpTTL)
	defer cancel()
	_ = rs.Client().Del(ctx, store.RedisKeyAgentLLMRoute(turnToken)).Err()
	if entry != nil && strings.TrimSpace(entry.SessionID) != "" && strings.TrimSpace(entry.TurnID) != "" {
		_ = rs.Client().Del(ctx, store.RedisKeyAgentTurnLLMToken(entry.SessionID, entry.TurnID)).Err()
	}
}

// RevokeTurnRoute 在回合取消/结束/中断时主动清除本地与 Valkey 中关联的 {<turnToken>} 路由键（两次独立单键操作，无跨槽 Lua）。
func (r *AgentLLMRouter) RevokeTurnRoute(ctx context.Context, sessionID, turnID string) {
	if r == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return
	}

	var localTokens []string
	r.mu.Lock()
	for tok, e := range r.routes {
		if e != nil && strings.TrimSpace(e.SessionID) == sid && strings.TrimSpace(e.TurnID) == tid {
			localTokens = append(localTokens, tok)
			delete(r.routes, tok)
		}
	}
	r.mu.Unlock()

	rs := r.activeRedis()
	if rs == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, llmRouteRedisOpTTL)
	defer cancel()
	idxKey := store.RedisKeyAgentTurnLLMToken(sid, tid)
	if tok, err := rs.Client().Get(opCtx, idxKey).Result(); err == nil && strings.TrimSpace(tok) != "" {
		localTokens = append(localTokens, strings.TrimSpace(tok))
	}
	_ = rs.Client().Del(opCtx, idxKey).Err()
	seen := make(map[string]struct{}, len(localTokens))
	for _, tok := range localTokens {
		if _, dup := seen[tok]; dup || tok == "" {
			continue
		}
		seen[tok] = struct{}{}
		_ = rs.Client().Del(opCtx, store.RedisKeyAgentLLMRoute(tok)).Err()
	}
}

// RefreshTurnRouteLeaseGeneration 在新属主接管回合后推进 {<turnToken>} 元数据的 lease_generation（两次独立单槽读写）。
func (r *AgentLLMRouter) RefreshTurnRouteLeaseGeneration(ctx context.Context, sessionID, turnID string, newGen int64) {
	if r == nil || newGen <= 0 {
		return
	}
	sid := strings.TrimSpace(sessionID)
	tid := strings.TrimSpace(turnID)
	if sid == "" || tid == "" {
		return
	}

	var token string
	r.mu.Lock()
	for tok, e := range r.routes {
		if e != nil && strings.TrimSpace(e.SessionID) == sid && strings.TrimSpace(e.TurnID) == tid {
			if newGen > e.LeaseGeneration {
				e.LeaseGeneration = newGen
			}
			token = tok
		}
	}
	r.mu.Unlock()

	rs := r.activeRedis()
	if rs == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, llmRouteRedisOpTTL)
	defer cancel()
	if token == "" {
		if tok, err := rs.Client().Get(opCtx, store.RedisKeyAgentTurnLLMToken(sid, tid)).Result(); err == nil {
			token = strings.TrimSpace(tok)
		}
	}
	if token == "" {
		return
	}
	routeKey := store.RedisKeyAgentLLMRoute(token)
	raw, err := rs.Client().Get(opCtx, routeKey).Bytes()
	if err != nil {
		return
	}
	var meta valkeyLLMRouteMeta
	if json.Unmarshal(raw, &meta) != nil {
		return
	}
	if newGen <= meta.LeaseGeneration {
		return
	}
	meta.LeaseGeneration = newGen
	pttl, perr := rs.Client().PTTL(opCtx, routeKey).Result()
	if perr != nil || pttl <= 0 {
		pttl = time.Until(time.UnixMilli(meta.ExpiresAt))
	}
	if pttl <= 0 {
		return
	}
	if updated, merr := json.Marshal(meta); merr == nil {
		_ = rs.Client().Set(opCtx, routeKey, string(updated), pttl).Err()
	}
}

func revokeLLMRouteForTurn(ctx context.Context, sessionID, turnID string) {
	if Agent != nil && Agent.LLMRouter != nil {
		Agent.LLMRouter.RevokeTurnRoute(ctx, sessionID, turnID)
	}
}

func validSessionCommandRoute(cmd, sid, tid, uid string) bool {
	return (cmd == "/review" || cmd == "/compact") &&
		strings.TrimSpace(sid) != "" && strings.TrimSpace(tid) != "" && strings.TrimSpace(uid) != ""
}

// verifyValkeyRouteLease 按路由元数据中的 session_id 另行查询 {<sid>} 槽位校验租约、停止与代次状态。
func verifyValkeyRouteLease(ctx context.Context, rs *store.RedisStore, meta *valkeyLLMRouteMeta) bool {
	if rs == nil || meta == nil {
		return false
	}
	sid := strings.TrimSpace(meta.SessionID)
	tid := strings.TrimSpace(meta.TurnID)
	if meta.SessionCommand != "" {
		// 空闲命令不占聊天回合的 active 键。其独立的短期反向索引必须仍指向这次命令的路由。
		if !validSessionCommandRoute(meta.SessionCommand, sid, tid, meta.UserID) {
			return false
		}
		opCtx, cancel := context.WithTimeout(ctx, llmRouteRedisOpTTL)
		defer cancel()
		token, err := rs.Client().Get(opCtx, store.RedisKeyAgentTurnLLMToken(sid, tid)).Result()
		return err == nil && token != "" && constantTimeHexEqual(sha256HexString(token), meta.TokenSHA256)
	}
	if sid == "" || tid == "" {
		return true
	}
	opCtx, cancel := context.WithTimeout(ctx, llmRouteRedisOpTTL)
	defer cancel()

	// 独立查询 {<sid>} 槽位（绝不与 {<turnToken>} 做跨槽 Lua）
	active, aerr := rs.Client().Get(opCtx, store.RedisKeyAgentTurnActive(sid)).Result()
	if aerr != nil || strings.TrimSpace(active) != tid {
		return false
	}
	if stopping, serr := rs.Client().Get(opCtx, store.RedisKeyAgentTurnStopping(sid)).Result(); serr == nil && strings.TrimSpace(stopping) == tid {
		return false
	}
	if genVal, gerr := rs.Client().Get(opCtx, store.RedisKeyAgentTurnLeaseGen(sid)).Int64(); gerr == nil && genVal > 0 && meta.LeaseGeneration > 0 && meta.LeaseGeneration < genVal {
		return false
	}
	return true
}

// validateLocalEntryAgainstValkey 检查本地缓存命中时，是否已被跨副本撤销/过期/失租。
func (r *AgentLLMRouter) validateLocalEntryAgainstValkey(entry *LLMRouteEntry, turnToken string) bool {
	if entry == nil {
		return false
	}
	if !entry.ExpiresAt.IsZero() && time.Now().After(entry.ExpiresAt) {
		r.UnregisterTurn(turnToken)
		return false
	}
	rs := r.activeRedis()
	if rs == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), llmRouteRedisOpTTL)
	defer cancel()
	raw, err := rs.Client().Get(ctx, store.RedisKeyAgentLLMRoute(turnToken)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			r.mu.Lock()
			delete(r.routes, turnToken)
			r.mu.Unlock()
			return false
		}
		return false
	}
	var meta valkeyLLMRouteMeta
	if json.Unmarshal(raw, &meta) != nil {
		return false
	}
	if meta.ExpiresAt > 0 && time.Now().UTC().UnixMilli() >= meta.ExpiresAt {
		r.UnregisterTurn(turnToken)
		return false
	}
	if entry.SessionCommand != "" || meta.SessionCommand != "" {
		return entry.SessionCommand == meta.SessionCommand && entry.SessionID == meta.SessionID &&
			entry.TurnID == meta.TurnID && entry.UserID == meta.UserID &&
			constantTimeHexEqual(sha256HexString(turnToken), meta.TokenSHA256) && verifyValkeyRouteLease(ctx, rs, &meta)
	}
	if meta.SessionID != "" && meta.TurnID != "" {
		// 仅当 Valkey 中已有 active 键/停止键/代次键时校验；若单测直接 RegisterTurn 未建 TurnBroker，则不误伤非 TurnBroker 测试
		if hasSessionLeaseState(ctx, rs, meta.SessionID) && !verifyValkeyRouteLease(ctx, rs, &meta) {
			return false
		}
	}
	if meta.LeaseGeneration > entry.LeaseGeneration {
		entry.LeaseGeneration = meta.LeaseGeneration
	}
	return true
}

func hasSessionLeaseState(ctx context.Context, rs *store.RedisStore, sid string) bool {
	if rs == nil || strings.TrimSpace(sid) == "" {
		return false
	}
	n, err := rs.Client().Exists(ctx,
		store.RedisKeyAgentTurnActive(sid),
		store.RedisKeyAgentTurnMeta(sid),
		store.RedisKeyAgentTurnMetaV3(sid),
		store.RedisKeyAgentTurnStopping(sid),
		store.RedisKeyAgentTurnLeaseGen(sid),
	).Result()
	return err == nil && n > 0
}

// loadCrossPodRouteFromValkey 在本地缓存未命中（跨 Pod ClusterIP 路由）时，从 Valkey 读取零密钥元数据、
// 独立校验 {<sid>} 租约与撤销状态，并在本进程内从供应商存储按需重载与解密 enc:v2: 凭据。
func (r *AgentLLMRouter) loadCrossPodRouteFromValkey(turnToken, callerToken string) (*LLMRouteEntry, bool) {
	rs := r.activeRedis()
	if rs == nil || r.providers == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	raw, err := rs.Client().Get(ctx, store.RedisKeyAgentLLMRoute(turnToken)).Bytes()
	if err != nil {
		return nil, false
	}
	var meta valkeyLLMRouteMeta
	if json.Unmarshal(raw, &meta) != nil {
		return nil, false
	}
	if !constantTimeHexEqual(sha256HexString(turnToken), meta.TokenSHA256) ||
		!constantTimeHexEqual(sha256HexString(callerToken), meta.AuthTokenSHA256) {
		return nil, false
	}
	if meta.ExpiresAt <= 0 || time.Now().UTC().UnixMilli() >= meta.ExpiresAt {
		_ = rs.Client().Del(ctx, store.RedisKeyAgentLLMRoute(turnToken)).Err()
		return nil, false
	}
	// 跨 Pod 命中必须严格执行独立 {<sid>} 租约与撤销检查（Fail-Closed）
	if !verifyValkeyRouteLease(ctx, rs, &meta) {
		return nil, false
	}

	mainCreds, err := r.reloadProviderCredsInProcess(ctx, meta.UserID, meta.RoleKind, meta.MainProviderID, meta.MainModel, meta.MainProtocol)
	if err != nil || mainCreds == nil {
		logger.Warn(fmt.Sprintf("agent llm-router: 跨副本重载主模型凭据失败 session=%s turn=%s provider=%s: %v", meta.SessionID, meta.TurnID, meta.MainProviderID, err))
		return nil, false
	}
	var subCreds *AgentCredentials
	if strings.TrimSpace(meta.SubProviderID) != "" && strings.TrimSpace(meta.SubModel) != "" {
		if sc, serr := r.reloadProviderCredsInProcess(ctx, meta.UserID, meta.RoleKind, meta.SubProviderID, meta.SubModel, meta.SubProtocol); serr == nil && sc != nil {
			subCreds = sc
		}
	}

	sid, tid := meta.SessionID, meta.TurnID
	entry := &LLMRouteEntry{
		TurnToken:        turnToken,
		RouterAuthToken:  callerToken,
		SessionID:        sid,
		TurnID:           tid,
		UserID:           meta.UserID,
		RoleKind:         meta.RoleKind,
		SessionCommand:   meta.SessionCommand,
		MainCreds:        mainCreds,
		SubCreds:         subCreds,
		MainAPIProtocol:  meta.MainProtocol,
		SubAPIProtocol:   meta.SubProtocol,
		LeaseGeneration:  meta.LeaseGeneration,
		ExpiresAt:        time.UnixMilli(meta.ExpiresAt),
		UsageAcc:         NewTurnUsageAccumulator(),
		ReconcileTargets: append([]store.AgentUsageReconcileTarget(nil), meta.ReconcileTargets...),
		CreatedAt:        time.Now(),
	}
	if Turns != nil && sid != "" && tid != "" && meta.SessionCommand == "" {
		entry.Emit = func(event string, data json.RawMessage) {
			Turns.PublishEvent(context.Background(), sid, tid, event, data)
		}
	}
	return entry, true
}

// reloadProviderCredsInProcess 在当前 Go 进程内重新读取并解密供应商 enc:v2: 密钥，校验实时启用/共享授权与 BaseURL。
func (r *AgentLLMRouter) reloadProviderCredsInProcess(ctx context.Context, userID, roleKind, providerID, modelID, expectedProto string) (*AgentCredentials, error) {
	pid := strings.TrimSpace(providerID)
	mid := strings.TrimSpace(modelID)
	if pid == "" || mid == "" {
		return nil, errors.New("provider_id and model are required")
	}

	var prov *AgentProvider
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		rec, err := rt.Agent.GetProvider(ctx, pid)
		if err != nil {
			return nil, err
		}
		p := providerFromRecord(*rec, haAgentCipher(rt))
		prov = &p
	} else if r.providers != nil {
		p, err := r.providers.Get(pid)
		if err != nil {
			return nil, err
		}
		prov = p
	}
	if prov == nil {
		return nil, errors.New("provider not found")
	}
	if !prov.Enabled {
		return nil, errors.New("provider disabled")
	}
	if strings.TrimSpace(prov.APIKey) == "" {
		return nil, errors.New("provider api key unavailable")
	}
	if strings.HasPrefix(prov.APIKey, store.EncPrefixV2) || strings.HasPrefix(prov.APIKey, store.EncPrefixV1) {
		return nil, errors.New("provider api key decryption failed")
	}
	if err := validateAgentProviderBaseURL(prov.BaseURL); err != nil {
		return nil, err
	}

	// 实时复核调用方对该供应商和模型的授权（避免供应商撤销共享或禁用后仍被跨副本放行）
	actor := NewProviderAccessActor(userID)
	if !actor.IsSystemBackground && IsSystemSessionKind(roleKind) && strings.TrimSpace(userID) == "" {
		actor.IsSystemBackground = true
	}
	if strings.TrimSpace(userID) != "" || actor.IsSystemBackground {
		dec, err := EvaluateProviderAccess(ctx, r.quota, prov, actor, mid)
		if err != nil {
			return nil, err
		}
		if !dec.Allowed {
			return nil, providerAccessDenyError(prov, dec, mid)
		}
	}

	proto := NormalizeAgentAPIProtocol(prov.APIProtocol)
	if strings.TrimSpace(expectedProto) != "" && proto != NormalizeAgentAPIProtocol(expectedProto) {
		return nil, fmt.Errorf("provider protocol changed (%s != %s)", proto, expectedProto)
	}
	var ctxWin int
	modelLabel := mid
	if m := prov.FindModel(mid); m != nil {
		ctxWin = m.ContextWindow
		if m.Label != "" {
			modelLabel = m.Label
		}
	}
	return &AgentCredentials{
		ProviderID:    prov.ID,
		ProviderName:  prov.Name,
		OwnerUserID:   prov.OwnerUserID,
		OwnerScope:    prov.OwnerScope,
		Template:      prov.Template,
		BaseURL:       prov.BaseURL,
		APIProtocol:   proto,
		AuthStyle:     prov.AuthStyle,
		APIKey:        prov.APIKey,
		Model:         mid,
		ModelLabel:    modelLabel,
		ContextWindow: ctxWin,
	}, nil
}

// rejectSidecarUpstreamOverride 严禁 Sidecar 通过请求头、查询参数或路径覆盖上游供应商 URL。
func rejectSidecarUpstreamOverride(req *http.Request, subPath string) (int, string, string) {
	if req == nil {
		return 0, "", ""
	}
	for _, h := range forbiddenUpstreamHeaders {
		if strings.TrimSpace(req.Header.Get(h)) != "" {
			return http.StatusBadRequest, "invalid_request_error", "sidecar-supplied upstream URL override is forbidden"
		}
	}
	if req.URL != nil {
		q := req.URL.Query()
		for _, p := range forbiddenUpstreamQueryParams {
			if strings.TrimSpace(q.Get(p)) != "" {
				return http.StatusBadRequest, "invalid_request_error", "sidecar-supplied upstream URL override is forbidden"
			}
		}
	}
	if strings.Contains(subPath, "://") {
		return http.StatusBadRequest, "invalid_request_error", "sidecar-supplied upstream URL override is forbidden"
	}
	return 0, "", ""
}

// validateTokenStateless 对 turnToken 与内部请求令牌执行 fail-closed 常量时间校验；
// 本地缓存未命中时自动回落 Valkey {<turnToken>} 无状态路由恢复（独立校验 {<sid>} 租约并在本进程解密供应商密钥）。
func (r *AgentLLMRouter) validateTokenStateless(turnToken, callerToken string) (*LLMRouteEntry, bool) {
	if r == nil {
		return nil, false
	}
	tt := strings.TrimSpace(turnToken)
	ct := strings.TrimSpace(callerToken)
	if tt == "" || ct == "" {
		return nil, false
	}
	r.mu.RLock()
	entry := r.routes[tt]
	r.mu.RUnlock()
	if entry == nil {
		return r.loadCrossPodRouteFromValkey(tt, ct)
	}
	if entry.RouterAuthToken == "" {
		return nil, false
	}
	h1 := sha256.Sum256([]byte(ct))
	h2 := sha256.Sum256([]byte(entry.RouterAuthToken))
	if subtle.ConstantTimeCompare(h1[:], h2[:]) != 1 {
		return nil, false
	}
	if !r.validateLocalEntryAgainstValkey(entry, tt) {
		return nil, false
	}
	return entry, true
}

// prepareP3RequestOrWriteErr 执行 P3 上游覆盖拦截与请求级去重登记；若拒绝则写回 JSON 错误并返回 false。
func (r *AgentLLMRouter) prepareP3RequestOrWriteErr(
	w http.ResponseWriter,
	reqCtx context.Context,
	req *http.Request,
	subPath string,
	entry *LLMRouteEntry,
	targetCreds *AgentCredentials,
	isSub bool,
	taskID string,
) (context.Context, bool) {
	nextCtx, status, etype, msg := r.prepareP3Request(reqCtx, req, subPath, entry, targetCreds, isSub, taskID)
	if status != 0 {
		writeAnthropicJSONError(w, status, etype, msg)
		return nextCtx, false
	}
	return nextCtx, true
}

// prepareP3Request 校验并登记 X-Kubea-Request-Id（防跨 Pod 重复计费）并拒绝任何 Sidecar 上游 URL 覆盖。
func (r *AgentLLMRouter) prepareP3Request(
	reqCtx context.Context,
	req *http.Request,
	subPath string,
	entry *LLMRouteEntry,
	targetCreds *AgentCredentials,
	isSub bool,
	taskID string,
) (context.Context, int, string, string) {
	if status, etype, msg := rejectSidecarUpstreamOverride(req, subPath); status != 0 {
		return reqCtx, status, etype, msg
	}
	if req == nil {
		return reqCtx, 0, "", ""
	}
	rawReqID := strings.TrimSpace(req.Header.Get(LLMRouterRequestIDHeader))
	if rawReqID == "" {
		return reqCtx, 0, "", ""
	}
	if !llmRequestIDPattern.MatchString(rawReqID) {
		return reqCtx, http.StatusBadRequest, "invalid_request_error", "invalid X-Kubea-Request-Id header"
	}
	roleKind := strings.TrimSpace(entry.RoleKind)
	if isSub || taskID != "" {
		roleKind = "subagent"
	} else if roleKind == "" {
		roleKind = "main"
	}
	provID, modelID := "", ""
	if targetCreds != nil {
		provID = strings.TrimSpace(targetCreds.ProviderID)
		modelID = strings.TrimSpace(targetCreds.Model)
	}
	rec := &store.AgentModelRequestRecord{
		RequestID:  rawReqID,
		SessionID:  strings.TrimSpace(entry.SessionID),
		TurnID:     strings.TrimSpace(entry.TurnID),
		TaskID:     strings.TrimSpace(taskID),
		RoleKind:   roleKind,
		ProviderID: provID,
		Model:      modelID,
		Status:     store.AgentModelRequestStatusPending,
		UsageJSON:  json.RawMessage(`{}`),
	}
	if err := r.registerModelRequest(reqCtx, rec); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return reqCtx, http.StatusConflict, "conflict_error", "X-Kubea-Request-Id already bound to another session or turn"
		}
		logger.Warn("agent llm-router: 登记 agent_model_requests 失败: " + err.Error())
	}
	return WithLLMRequestID(reqCtx, rawReqID), 0, "", ""
}

func (r *AgentLLMRouter) registerModelRequest(ctx context.Context, rec *store.AgentModelRequestRecord) error {
	if repo := r.activeReliabilityRepo(); repo != nil {
		_, _, err := repo.CreateModelRequestIfAbsent(ctx, rec)
		return err
	}
	st := r.ensureValkeyState()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if existing, ok := st.standaloneReqs[rec.RequestID]; ok {
		if existing.SessionID != rec.SessionID || existing.TurnID != rec.TurnID {
			return store.ErrConflict
		}
		return nil
	}
	cp := *rec
	cp.CreatedAt = time.Now().UTC()
	cp.UpdatedAt = cp.CreatedAt
	st.standaloneReqs[rec.RequestID] = &cp
	return nil
}

// buildBoundedRequestStepID 基于稳定 request_id 构造 <=64 字符的跨 Pod 确定性账本 ID（不依赖单 Pod stepSeq，不含 turnToken）。
func buildBoundedRequestStepID(turnID, requestID string) string {
	reqID := strings.TrimSpace(requestID)
	canonical := strings.TrimSpace(turnID) + ":req:" + reqID
	if len(canonical) <= 64 && strings.TrimSpace(turnID) != "" {
		return canonical
	}
	sum := sha256.Sum256([]byte(canonical))
	return "req_" + hex.EncodeToString(sum[:24])
}

func (r *AgentLLMRouter) resolveStepIDForUsage(ctx context.Context, entry *LLMRouteEntry, seq int64, rawMsgID string) string {
	if reqID := llmRequestIDFromContext(ctx); reqID != "" {
		return buildBoundedRequestStepID(entry.TurnID, reqID)
	}
	return buildBoundedStepID(entry.TurnID, seq, rawMsgID)
}

// settleModelRequestUsage 原子结算 agent_model_requests，返回是否为该 request_id 的首次结算（防跨 Pod 重试重复计费与重复 SSE）。
func (r *AgentLLMRouter) settleModelRequestUsage(
	ctx context.Context,
	reqID string,
	usedModel string,
	u anthropicUsagePayload,
	costAmt float64,
	costCur string,
	priced bool,
	writeFailed bool,
) (firstSettlement bool) {
	id := strings.TrimSpace(reqID)
	if id == "" || writeFailed {
		return true
	}
	usagePayload := map[string]any{
		"model":                       usedModel,
		"input_tokens":                u.InputTokens,
		"cache_read_input_tokens":     u.CacheReadInputTokens,
		"cache_creation_input_tokens": u.CacheCreationInputTokens,
		"output_tokens":               u.OutputTokens,
		"priced":                      priced,
	}
	if priced {
		usagePayload["cost_amount"] = costAmt
		usagePayload["cost_currency"] = costCur
	}
	usageRaw, _ := json.Marshal(usagePayload)

	if repo := r.activeReliabilityRepo(); repo != nil {
		_, transitioned, err := repo.SettleModelRequest(ctx, id, store.AgentModelRequestStatusSettled, usageRaw)
		if err != nil {
			logger.Warn("agent llm-router: 结算 agent_model_requests 失败: " + err.Error())
			return true
		}
		return transitioned
	}
	st := r.ensureValkeyState()
	if st == nil {
		return true
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	existing, ok := st.standaloneReqs[id]
	if !ok {
		return true
	}
	if existing.Status != store.AgentModelRequestStatusPending {
		return false
	}
	existing.Status = store.AgentModelRequestStatusSettled
	existing.UsageJSON = usageRaw
	existing.UpdatedAt = time.Now().UTC()
	return true
}

func (r *AgentLLMRouter) markModelRequestFailed(ctx context.Context, reqID string) {
	id := strings.TrimSpace(reqID)
	if id == "" {
		return
	}
	if repo := r.activeReliabilityRepo(); repo != nil {
		fCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _, _ = repo.SettleModelRequest(fCtx, id, store.AgentModelRequestStatusFailed, json.RawMessage(`{}`))
		return
	}
	st := r.ensureValkeyState()
	if st == nil {
		return
	}
	st.mu.Lock()
	if existing, ok := st.standaloneReqs[id]; ok && existing.Status == store.AgentModelRequestStatusPending {
		existing.Status = store.AgentModelRequestStatusFailed
		existing.UpdatedAt = time.Now().UTC()
	}
	st.mu.Unlock()
}
