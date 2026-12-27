package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	HostExecApprovalTTL           = 5 * time.Minute
	HostExecTier0SessionTTL       = 12 * time.Hour
	HostExecRateLimitPerMin       = 20
	HostExecMaxConcurrency        = 2
	HostExecConcLeaseTTL          = 5 * time.Minute
	HostExecPendingCaptureTimeout = 2 * time.Second
)

var (
	ErrHostExecApprovalMissing  = errors.New("缺少有效的审批票据（票据不存在、已消费或已过期）")
	ErrHostExecApprovalMismatch = errors.New("审批票据与目标主机或命令哈希不匹配，拒绝执行")
	ErrHostExecRateLimited      = errors.New("主机命令调用频率超限（每分钟上限 20 次），请稍后重试")
	ErrHostExecConcExceeded     = errors.New("当前用户并发执行中的主机命令已达上限（最多 2 路），请等待前序命令完成")
)

// HostExecApprovalTicket 表示 host_exec 一次性审批票据的 6 元组绑定载荷（全量参与 Valkey 原子 CAS 校验）。
type HostExecApprovalTicket struct {
	UserID        string `json:"user_id"`
	SessionID     string `json:"session_id"`
	TurnID        string `json:"turn_id"`
	ToolUseID     string `json:"tool_use_id"`
	HostID        string `json:"host_id"`
	CommandSHA256 string `json:"command_sha256"`
}

func (t HostExecApprovalTicket) normalized() HostExecApprovalTicket {
	return HostExecApprovalTicket{
		UserID:        strings.TrimSpace(t.UserID),
		SessionID:     strings.TrimSpace(t.SessionID),
		TurnID:        strings.TrimSpace(t.TurnID),
		ToolUseID:     strings.TrimSpace(t.ToolUseID),
		HostID:        strings.TrimSpace(t.HostID),
		CommandSHA256: strings.TrimSpace(t.CommandSHA256),
	}
}

func (t HostExecApprovalTicket) validate() error {
	if t.UserID == "" || t.SessionID == "" || t.TurnID == "" || t.ToolUseID == "" || t.HostID == "" || t.CommandSHA256 == "" {
		return errors.New("host_exec 审批票据 6 元组字段不能为空")
	}
	return nil
}

// HostExecPendingMeta 承载 publishWithCursor 在持锁外解析的权威主机执行待批元数据。
type HostExecPendingMeta struct {
	HostID        string `json:"host_id,omitempty"`
	CommandSHA256 string `json:"command_sha256,omitempty"`
	CommandTier   int    `json:"command_tier"`
	SSHUser       string `json:"ssh_user,omitempty"`
}

// ComputeHostExecCommandHash 计算防 TOCTOU 绑定哈希：sha256(hostID + "\x00" + strings.TrimSpace(cmd))。
func ComputeHostExecCommandHash(hostID, cmd string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(hostID) + "\x00" + strings.TrimSpace(cmd)))
	return hex.EncodeToString(sum[:])
}

var (
	hostExecClaimApprovalScript = redis.NewScript(`
local v = redis.call("GET", KEYS[1])
if not v then
	return {0, ""}
end
if v ~= ARGV[1] then
	return {-1, v}
end
redis.call("DEL", KEYS[1])
return {1, v}
`)

	hostExecConcAcquireScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local exp = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local member = ARGV[4]
local ttlMs = tonumber(ARGV[5])
redis.call("ZREMRANGEBYSCORE", key, "-inf", now)
if redis.call("ZCARD", key) >= limit then
	return 0
end
redis.call("ZADD", key, exp, member)
redis.call("PEXPIRE", key, ttlMs)
return 1
`)
)

type memHostExecTicket struct {
	payload   string
	expiresAt time.Time
}

// HostExecApprovalStore 管理 host_exec 一次性审批票据、会话级 Tier 0 放行、频控与并发槽位（Valkey 优先，单机内存兜底）。
type HostExecApprovalStore struct {
	redisStore *store.RedisStore
	nowFn      func() time.Time

	mu      sync.Mutex
	tickets map[string]memHostExecTicket
	tier0   map[string]time.Time
	rates   map[string][]time.Time
	conc    map[string]map[string]time.Time
}

// HostExecApprovals 全局 host_exec 审批票据与限流并发存储单例。
var HostExecApprovals = NewHostExecApprovalStore(nil)

// NewHostExecApprovalStore 创建 HostExecApprovalStore（redisStore 为 nil 时自动复用全局 HARuntime.Redis，否则回落单机内存）。
func NewHostExecApprovalStore(redisStore *store.RedisStore) *HostExecApprovalStore {
	return &HostExecApprovalStore{
		redisStore: redisStore,
		nowFn:      time.Now,
		tickets:    make(map[string]memHostExecTicket),
		tier0:      make(map[string]time.Time),
		rates:      make(map[string][]time.Time),
		conc:       make(map[string]map[string]time.Time),
	}
}

func (s *HostExecApprovalStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *HostExecApprovalStore) activeRedis() *store.RedisStore {
	if s == nil {
		return nil
	}
	if s.redisStore != nil && s.redisStore.Client() != nil {
		return s.redisStore
	}
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		return rt.Redis
	}
	return nil
}

// MintApprovalTicket 签发 5 分钟有效的 6 元组一次性审批票据。
func (s *HostExecApprovalStore) MintApprovalTicket(ctx context.Context, ticket HostExecApprovalTicket) error {
	if s == nil {
		return errors.New("host_exec 审批存储未初始化")
	}
	norm := ticket.normalized()
	if err := norm.validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return fmt.Errorf("编码 host_exec 审批票据失败: %w", err)
	}
	key := store.RedisKeyAgentHostExecApproval(norm.SessionID, norm.TurnID, norm.ToolUseID)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := rs.Client().Set(opCtx, key, string(raw), HostExecApprovalTTL).Err(); err != nil {
			return fmt.Errorf("写入 Valkey host_exec 审批票据失败: %w", err)
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickets[key] = memHostExecTicket{
		payload:   string(raw),
		expiresAt: s.now().Add(HostExecApprovalTTL),
	}
	return nil
}

// DeleteApprovalTicket 删除指定审批票据（用于 ConfirmToolAt 失败时立即回滚）。
func (s *HostExecApprovalStore) DeleteApprovalTicket(ctx context.Context, sid, tid, toolUseID string) {
	if s == nil {
		return
	}
	sid = strings.TrimSpace(sid)
	tid = strings.TrimSpace(tid)
	toolUseID = strings.TrimSpace(toolUseID)
	if sid == "" || tid == "" || toolUseID == "" {
		return
	}
	key := store.RedisKeyAgentHostExecApproval(sid, tid, toolUseID)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = rs.Client().Del(opCtx, key).Err()
		cancel()
	}
	s.mu.Lock()
	delete(s.tickets, key)
	s.mu.Unlock()
}

// ClaimApprovalTicket 原子校验全部 6 元组字段并一次性消费审批票据（Valkey Lua CAS / 单机互斥锁 CAS）。
func (s *HostExecApprovalStore) ClaimApprovalTicket(ctx context.Context, expected HostExecApprovalTicket) error {
	if s == nil {
		return errors.New("host_exec 审批存储未初始化")
	}
	norm := expected.normalized()
	if err := norm.validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrHostExecApprovalMissing, err)
	}
	wantBytes, err := json.Marshal(norm)
	if err != nil {
		return fmt.Errorf("编码审批校验参数失败: %w", err)
	}
	want := string(wantBytes)
	key := store.RedisKeyAgentHostExecApproval(norm.SessionID, norm.TurnID, norm.ToolUseID)

	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := hostExecClaimApprovalScript.Run(opCtx, rs.Client(), []string{key}, want).Result()
		cancel()
		if err != nil {
			return fmt.Errorf("校验 Valkey host_exec 审批票据失败: %w", err)
		}
		arr, ok := res.([]interface{})
		if !ok || len(arr) != 2 {
			return ErrHostExecApprovalMissing
		}
		code := toInt64(arr[0])
		switch code {
		case 1:
			return nil
		case -1:
			storedRaw, _ := arr[1].(string)
			return formatHostExecTicketMismatch(norm, storedRaw)
		default:
			return ErrHostExecApprovalMissing
		}
	}

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.tickets[key]
	if !exists {
		return ErrHostExecApprovalMissing
	}
	if !entry.expiresAt.After(now) {
		delete(s.tickets, key)
		return ErrHostExecApprovalMissing
	}
	if entry.payload != want {
		return formatHostExecTicketMismatch(norm, entry.payload)
	}
	delete(s.tickets, key)
	return nil
}

func formatHostExecTicketMismatch(expected HostExecApprovalTicket, storedJSON string) error {
	var stored HostExecApprovalTicket
	if json.Unmarshal([]byte(storedJSON), &stored) == nil {
		switch {
		case stored.UserID != expected.UserID:
			return fmt.Errorf("%w（操作者不匹配）", ErrHostExecApprovalMismatch)
		case stored.HostID != expected.HostID:
			return fmt.Errorf("%w（目标主机已被篡改）", ErrHostExecApprovalMismatch)
		case stored.CommandSHA256 != expected.CommandSHA256:
			return fmt.Errorf("%w（执行命令哈希已被篡改）", ErrHostExecApprovalMismatch)
		}
	}
	return ErrHostExecApprovalMismatch
}

// GrantTier0Session 授予指定会话内当前用户的 Tier 0 只读主机诊断放行标记（session_once 策略）。
func (s *HostExecApprovalStore) GrantTier0Session(ctx context.Context, sid, uid string) error {
	if s == nil {
		return errors.New("host_exec 审批存储未初始化")
	}
	sid = strings.TrimSpace(sid)
	uid = strings.TrimSpace(uid)
	if sid == "" || uid == "" {
		return errors.New("GrantTier0Session 缺少有效的 session_id 或 user_id")
	}
	key := store.RedisKeyAgentHostExecTier0Session(sid, uid)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return rs.Client().Set(opCtx, key, "1", HostExecTier0SessionTTL).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tier0[key] = s.now().Add(HostExecTier0SessionTTL)
	return nil
}

// DeleteTier0SessionGrant 删除指定会话内当前用户的 Tier 0 放行标记（用于 ConfirmToolAt 失败时回滚本次新建的会话授权）。
func (s *HostExecApprovalStore) DeleteTier0SessionGrant(ctx context.Context, sid, uid string) {
	if s == nil {
		return
	}
	sid = strings.TrimSpace(sid)
	uid = strings.TrimSpace(uid)
	if sid == "" || uid == "" {
		return
	}
	key := store.RedisKeyAgentHostExecTier0Session(sid, uid)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = rs.Client().Del(opCtx, key).Err()
		cancel()
	}
	s.mu.Lock()
	delete(s.tier0, key)
	s.mu.Unlock()
}

// HasTier0SessionGrant 检查指定会话内当前用户是否已获得 Tier 0 会话级放行。
func (s *HostExecApprovalStore) HasTier0SessionGrant(ctx context.Context, sid, uid string) bool {
	if s == nil {
		return false
	}
	sid = strings.TrimSpace(sid)
	uid = strings.TrimSpace(uid)
	if sid == "" || uid == "" {
		return false
	}
	key := store.RedisKeyAgentHostExecTier0Session(sid, uid)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		val, err := rs.Client().Get(opCtx, key).Result()
		cancel()
		return err == nil && strings.TrimSpace(val) == "1"
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tier0[key]
	if !ok {
		return false
	}
	if !exp.After(now) {
		delete(s.tier0, key)
		return false
	}
	return true
}

// CheckAndRecordRateLimit 执行单用户 host_exec 滑动窗口频控（20 次/分钟）。
func (s *HostExecApprovalStore) CheckAndRecordRateLimit(ctx context.Context, uid string) error {
	if s == nil {
		return nil
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil
	}
	key := store.RedisKeyAuthRateLimit("host_exec:" + uid)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		allowed, _, _, err := rs.AllowSlidingWindow(opCtx, key, HostExecRateLimitPerMin, time.Minute, uuid.NewString())
		cancel()
		if err != nil {
			return fmt.Errorf("校验主机命令频控失败: %w", err)
		}
		if !allowed {
			return ErrHostExecRateLimited
		}
		return nil
	}

	now := s.now()
	cutoff := now.Add(-time.Minute)
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.rates[uid]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= HostExecRateLimitPerMin {
		s.rates[uid] = kept
		return ErrHostExecRateLimited
	}
	s.rates[uid] = append(kept, now)
	return nil
}

// AcquireConcurrencySlot 申请单用户 host_exec 并发执行槽位（上限 2），返回幂等释放函数。
func (s *HostExecApprovalStore) AcquireConcurrencySlot(ctx context.Context, uid string) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return func() {}, nil
	}
	member := uuid.NewString()
	now := s.now()
	exp := now.Add(HostExecConcLeaseTTL)
	key := store.RedisKeyAgentHostExecConc(uid)

	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		code, err := hostExecConcAcquireScript.Run(
			opCtx,
			rs.Client(),
			[]string{key},
			now.UnixMilli(),
			exp.UnixMilli(),
			HostExecMaxConcurrency,
			member,
			HostExecConcLeaseTTL.Milliseconds(),
		).Int()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("申请主机命令并发槽位失败: %w", err)
		}
		if code != 1 {
			return nil, ErrHostExecConcExceeded
		}
		var once sync.Once
		return func() {
			once.Do(func() {
				relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = rs.Client().ZRem(relCtx, key, member).Err()
				relCancel()
			})
		}, nil
	}

	s.mu.Lock()
	bucket := s.conc[uid]
	if bucket == nil {
		bucket = make(map[string]time.Time)
		s.conc[uid] = bucket
	}
	for k, v := range bucket {
		if !v.After(now) {
			delete(bucket, k)
		}
	}
	if len(bucket) >= HostExecMaxConcurrency {
		s.mu.Unlock()
		return nil, ErrHostExecConcExceeded
	}
	bucket[member] = exp
	s.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if b := s.conc[uid]; b != nil {
				delete(b, member)
				if len(b) == 0 {
					delete(s.conc, uid)
				}
			}
			s.mu.Unlock()
		})
	}, nil
}

func principalAllowAllNamespacesForHost(p *store.Principal, host *HostAsset) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	if host != nil && strings.TrimSpace(host.ClusterName) != "" {
		return PrincipalAllNamespacesAllowed(p, host.ClusterName, "")
	}
	if g := p.ClusterGrants["*"]; g != nil && g.AllNamespaces {
		return true
	}
	return false
}

// CaptureHostExecPendingMeta 在无锁路径以 2s 有界超时解析规范 host.ID、运行 Go AST 分类并计算 CommandSHA256。
func CaptureHostExecPendingMeta(ctx context.Context, rawInput map[string]any, p *store.Principal) *HostExecPendingMeta {
	if rawInput == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	capCtx, cancel := context.WithTimeout(ctx, HostExecPendingCaptureTimeout)
	defer cancel()
	if capCtx.Err() != nil {
		return nil
	}

	hostRef := getInputString(rawInput, "host")
	cmd := getInputString(rawInput, "command")
	if hostRef == "" || cmd == "" {
		return nil
	}

	var host *HostAsset
	if Hosts != nil {
		if h, err := Hosts.GetHostMasked(hostRef); err == nil && h != nil {
			host = h
		}
	}
	isSuper := p != nil && (p.IsSuperAdmin || p.Breakglass)
	allowAllNS := principalAllowAllNamespacesForHost(p, host)
	report := ClassifyShellCommand(cmd, ShellGuardOptions{
		Target:             ShellTargetHostExec,
		IsSuperAdmin:       isSuper,
		AllowAllNamespaces: allowAllNS,
	})

	hostID := ""
	sshUser := ""
	if Hosts != nil {
		if resolved, err := Hosts.ResolveHostAuthForTier(hostRef, report.Tier, p, false); err == nil && resolved != nil {
			hostID = strings.TrimSpace(resolved.Host.ID)
			sshUser = strings.TrimSpace(resolved.Username)
		} else if host != nil {
			hostID = strings.TrimSpace(host.ID)
			sshUser = strings.TrimSpace(host.Username)
		}
	}
	if sshUser == "" && hostID != "" {
		sshUser = "root"
	}
	cmdHash := ""
	if hostID != "" {
		cmdHash = ComputeHostExecCommandHash(hostID, cmd)
	}
	return &HostExecPendingMeta{
		HostID:        hostID,
		CommandSHA256: cmdHash,
		CommandTier:   report.Tier,
		SSHUser:       sshUser,
	}
}

func resolveHostExecConfirmPrincipal(ctx context.Context, actorUserID string) (*store.Principal, bool, error) {
	if hostExecConfirmPrincipalResolver != nil {
		p, err := hostExecConfirmPrincipalResolver(ctx, actorUserID)
		return p, true, err
	}
	if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
		p, err := ResolvePrincipalCached(ctx, actorUserID)
		return p, true, err
	}
	return nil, false, nil
}

func hostExecMaxTierForPrincipal(p *store.Principal) int {
	if p == nil {
		return -1
	}
	if p.IsSuperAdmin || p.Breakglass || p.HasHostExecOperate() {
		return 2
	}
	if p.HasHostExecReadonly() {
		return 0
	}
	return -1
}

func validateHostExecConfirmMeta(ctx context.Context, actorUserID, decision string, meta PendingConfirmMeta) error {
	if meta.CommandTier == 3 {
		return newConfirmErr(http.StatusBadRequest, "host_exec_hard_blocked", "该命令属于 Tier 3 硬拦截等级，禁止审批放行")
	}
	if decision == "allow_always" && meta.CommandTier > 0 {
		return newConfirmErr(http.StatusBadRequest, "host_exec_allow_always_forbidden", "仅 Tier 0 只读主机诊断允许会话级放行，Tier 1/2 命令必须单次确认")
	}
	if strings.TrimSpace(meta.HostID) == "" || strings.TrimSpace(meta.CommandSHA256) == "" {
		return newConfirmErr(http.StatusConflict, "host_exec_meta_missing", "待确认主机命令元数据不完整或目标主机不可用，请重新发起执行")
	}
	p, iamActive, err := resolveHostExecConfirmPrincipal(ctx, actorUserID)
	if !iamActive {
		return nil
	}
	if err != nil || p == nil {
		return newConfirmErr(http.StatusForbidden, "host_exec_principal_unavailable", "无法验证操作者实时权限，请重新登录后重试")
	}
	if st := strings.TrimSpace(p.User.Status); st != "" && st != "active" {
		return newConfirmErr(http.StatusForbidden, "host_exec_account_inactive", "当前账号已被禁用或锁定")
	}
	if p.User.MustChangePassword {
		return newConfirmErr(http.StatusForbidden, "host_exec_password_reset_required", "当前账号需先完成密码重置")
	}
	maxTier := hostExecMaxTierForPrincipal(p)
	if maxTier < 0 || meta.CommandTier > maxTier {
		return newConfirmErr(http.StatusForbidden, "host_exec_tier_forbidden", fmt.Sprintf("权限不足: 当前账号最高仅允许审批执行 Tier %d 主机命令", maxTier))
	}
	if !p.IsSuperAdmin && !p.Breakglass {
		if Hosts == nil {
			return newConfirmErr(http.StatusServiceUnavailable, "host_store_unavailable", "主机资产存储尚未初始化")
		}
		host, herr := Hosts.GetHostMasked(meta.HostID)
		if herr != nil || host == nil {
			return newConfirmErr(http.StatusForbidden, "host_scope_forbidden", "目标主机不存在或无权访问")
		}
		reqPerm := "host.exec.readonly"
		if meta.CommandTier > 0 {
			reqPerm = "host.exec.operate"
		}
		if !PrincipalCanAccessHost(p, host, reqPerm) {
			return newConfirmErr(http.StatusForbidden, "host_scope_forbidden", "目标主机不存在或无权访问")
		}
	}
	return nil
}

// MintHostExecApprovalForConfirm 在 confirmToolLocal 转发 Sidecar 前为已通过校验的 host_exec 签发一次性 Valkey 票据（或 Tier 0 会话级放行），
// 并返回用于 ConfirmToolAt 失败时立即清理票据的回滚函数。
func (b *agentTurnBroker) MintHostExecApprovalForConfirm(
	ctx context.Context,
	actorUserID, sessionID, turnID, toolUseID, decision string,
) (func(), error) {
	noop := func() {}
	if decision != "allow" && decision != "allow_always" {
		return noop, nil
	}
	meta, ownerUID, err := b.LookupActivePendingForTurn(ctx, sessionID, turnID, toolUseID)
	if err != nil {
		return noop, err
	}
	if !IsHostExecTool(meta.ToolName) {
		return noop, nil
	}
	effUID := firstNonEmptyTrimmed(actorUserID, ownerUID)
	if err := validateHostExecConfirmMeta(ctx, effUID, decision, meta); err != nil {
		return noop, err
	}
	if HostExecApprovals == nil {
		return noop, newConfirmErr(http.StatusServiceUnavailable, "host_exec_approval_unavailable", "主机审批票据存储未初始化")
	}
	ticket := HostExecApprovalTicket{
		UserID:        effUID,
		SessionID:     strings.TrimSpace(sessionID),
		TurnID:        strings.TrimSpace(turnID),
		ToolUseID:     strings.TrimSpace(toolUseID),
		HostID:        strings.TrimSpace(meta.HostID),
		CommandSHA256: strings.TrimSpace(meta.CommandSHA256),
	}
	if err := HostExecApprovals.MintApprovalTicket(ctx, ticket); err != nil {
		return noop, newConfirmErr(http.StatusServiceUnavailable, "host_exec_ticket_mint_failed", "签发主机执行审批票据失败，请稍后重试")
	}
	newlyGrantedTier0 := false
	if decision == "allow_always" && meta.CommandTier == 0 {
		existed := HostExecApprovals.HasTier0SessionGrant(ctx, ticket.SessionID, ticket.UserID)
		if err := HostExecApprovals.GrantTier0Session(ctx, ticket.SessionID, ticket.UserID); err != nil {
			HostExecApprovals.DeleteApprovalTicket(ctx, ticket.SessionID, ticket.TurnID, ticket.ToolUseID)
			return noop, newConfirmErr(http.StatusServiceUnavailable, "host_exec_tier0_grant_failed", "写入会话级 Tier 0 放行失败，请稍后重试")
		}
		newlyGrantedTier0 = !existed
	}
	return func() {
		HostExecApprovals.DeleteApprovalTicket(context.Background(), ticket.SessionID, ticket.TurnID, ticket.ToolUseID)
		if newlyGrantedTier0 {
			HostExecApprovals.DeleteTier0SessionGrant(context.Background(), ticket.SessionID, ticket.UserID)
		}
	}, nil
}

func (t *LiveTurn) captureHostExecPendingMetaUnlocked(event string, data json.RawMessage) *HostExecPendingMeta {
	if event != "tool_confirm_request" || len(data) == 0 {
		return nil
	}
	var d struct {
		Name     string         `json:"name"`
		ToolName string         `json:"tool_name"`
		Input    map[string]any `json:"input"`
	}
	if json.Unmarshal(data, &d) != nil || !IsHostExecTool(firstNonEmptyTrimmed(d.Name, d.ToolName)) {
		return nil
	}
	t.mu.Lock()
	actorUID := firstNonEmptyTrimmed(t.actorUserID, t.ownerUserID)
	turnIsSuper := t.isSuperAdmin
	t.mu.Unlock()

	capCtx, cancel := context.WithTimeout(context.Background(), HostExecPendingCaptureTimeout)
	defer cancel()
	var p *store.Principal
	if actorUID != "" {
		if resolvedP, iamActive, err := resolveHostExecConfirmPrincipal(capCtx, actorUID); iamActive && err == nil {
			p = resolvedP
		}
	}
	if p == nil && turnIsSuper {
		p = &store.Principal{IsSuperAdmin: true}
	}
	return CaptureHostExecPendingMeta(capCtx, d.Input, p)
}

func applyHostExecPendingMeta(pendingMeta map[string]PendingConfirmMeta, event string, data json.RawMessage, hm *HostExecPendingMeta) bool {
	if hm == nil || event != "tool_confirm_request" || pendingMeta == nil {
		return false
	}
	var d struct {
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(data, &d) != nil || strings.TrimSpace(d.ToolUseID) == "" {
		return false
	}
	tuID := strings.TrimSpace(d.ToolUseID)
	pm, ok := pendingMeta[tuID]
	if !ok {
		return false
	}
	changed := pm.HostID != hm.HostID || pm.CommandSHA256 != hm.CommandSHA256 || pm.CommandTier != hm.CommandTier || pm.SSHUser != hm.SSHUser
	pm.HostID = hm.HostID
	pm.CommandSHA256 = hm.CommandSHA256
	pm.CommandTier = hm.CommandTier
	pm.SSHUser = hm.SSHUser
	pendingMeta[tuID] = pm
	return changed
}
