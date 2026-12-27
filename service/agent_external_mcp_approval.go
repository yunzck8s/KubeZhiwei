package service

import (
	"bytes"
	"context"
	"crypto/sha256"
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
)

const (
	ExternalMCPToolPrefix       = "mcp__ext__"
	ExtMCPApprovalTTL           = 5 * time.Minute
	ExtMCPPendingCaptureTimeout = 2 * time.Second
)

var (
	ErrExtMCPApprovalMissing  = errors.New("缺少有效的外部 MCP 审批票据（票据不存在、已消费或已过期）")
	ErrExtMCPApprovalMismatch = errors.New("外部 MCP 审批票据与目标服务器、工具名或参数哈希不匹配，拒绝执行")

	extMCPSegmentCleanRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

	extMCPClaimApprovalScript = redis.NewScript(`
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
)

// extMCPServerLookupFn 可在单测中覆盖外部 MCP 服务器查询入口（默认读取 Agent.ExternalMCP）。
var extMCPServerLookupFn func(ctx context.Context) ([]store.AgentExternalMCPServerRecord, error)

// IsExternalMCPTool 判断工具名是否为受管外部 MCP 工具（mcp__ext__*）。
func IsExternalMCPTool(toolName string) bool {
	return strings.HasPrefix(strings.TrimSpace(toolName), ExternalMCPToolPrefix)
}

// sanitizeExternalMCPSegment 与 Sidecar qualifyExternalMcpToolName 保持一致的名称段清洗规则。
func sanitizeExternalMCPSegment(raw string) string {
	cleaned := extMCPSegmentCleanRe.ReplaceAllString(strings.TrimSpace(raw), "_")
	cleaned = strings.Trim(cleaned, "_")
	if cleaned == "" {
		return "unknown"
	}
	return cleaned
}

// ComputeExtMCPArgsHash 对外部 MCP 工具入参执行规范 JSON（递归按键排序、nil/空值归一为 {}）的 SHA-256 哈希。
func ComputeExtMCPArgsHash(raw any) string {
	var rawBytes []byte
	switch v := raw.(type) {
	case nil:
		rawBytes = []byte("{}")
	case json.RawMessage:
		rawBytes = bytes.TrimSpace(v)
	case []byte:
		rawBytes = bytes.TrimSpace(v)
	case string:
		rawBytes = bytes.TrimSpace([]byte(v))
	default:
		if b, err := json.Marshal(v); err == nil {
			rawBytes = bytes.TrimSpace(b)
		}
	}
	if len(rawBytes) == 0 || bytes.Equal(rawBytes, []byte("null")) {
		rawBytes = []byte("{}")
	}

	var parsed any
	dec := json.NewDecoder(bytes.NewReader(rawBytes))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		if err != nil {
			sum := sha256.Sum256(rawBytes)
			return hex.EncodeToString(sum[:])
		}
		parsed = map[string]any{}
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		canonical = rawBytes
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// ExtMCPApprovalTicket 表示外部 MCP 未核准/写态工具的一次性防 TOCTOU 审批票据载荷。
type ExtMCPApprovalTicket struct {
	UserID     string `json:"user_id"`
	SessionID  string `json:"session_id"`
	TurnID     string `json:"turn_id"`
	ToolUseID  string `json:"tool_use_id"`
	ServerID   string `json:"server_id"`
	ToolName   string `json:"tool_name"`
	ArgsSHA256 string `json:"args_sha256"`
}

func (t ExtMCPApprovalTicket) normalized() ExtMCPApprovalTicket {
	tool := strings.TrimSpace(t.ToolName)
	if tool != "" {
		tool = sanitizeExternalMCPSegment(tool)
	}
	return ExtMCPApprovalTicket{
		UserID:     strings.TrimSpace(t.UserID),
		SessionID:  strings.TrimSpace(t.SessionID),
		TurnID:     strings.TrimSpace(t.TurnID),
		ToolUseID:  strings.TrimSpace(t.ToolUseID),
		ServerID:   strings.TrimSpace(t.ServerID),
		ToolName:   tool,
		ArgsSHA256: strings.TrimSpace(t.ArgsSHA256),
	}
}

func (t ExtMCPApprovalTicket) validate() error {
	if t.UserID == "" || t.SessionID == "" || t.TurnID == "" || t.ToolUseID == "" ||
		t.ServerID == "" || t.ToolName == "" || t.ArgsSHA256 == "" {
		return errors.New("外部 MCP 审批票据绑定字段不能为空")
	}
	return nil
}

// ExtMCPPendingMeta 承载 publishWithCursor 在持锁外解析的权威外部 MCP 待批元数据。
type ExtMCPPendingMeta struct {
	ServerID   string `json:"ext_server_id,omitempty"`
	ToolName   string `json:"ext_tool_name,omitempty"`
	ArgsSHA256 string `json:"ext_args_sha256,omitempty"`
}

type memExtMCPTicket struct {
	payload   string
	expiresAt time.Time
}

// ExtMCPApprovalStore 管理外部 MCP 一次性防 TOCTOU 审批票据（Valkey 优先，单机内存兜底）。
type ExtMCPApprovalStore struct {
	redisStore *store.RedisStore
	nowFn      func() time.Time

	mu      sync.Mutex
	tickets map[string]memExtMCPTicket
}

// ExtMCPApprovals 全局外部 MCP 审批票据存储单例。
var ExtMCPApprovals = NewExtMCPApprovalStore(nil)

// NewExtMCPApprovalStore 创建外部 MCP 审批票据存储实例。
func NewExtMCPApprovalStore(redisStore *store.RedisStore) *ExtMCPApprovalStore {
	return &ExtMCPApprovalStore{
		redisStore: redisStore,
		nowFn:      time.Now,
		tickets:    make(map[string]memExtMCPTicket),
	}
}

func (s *ExtMCPApprovalStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *ExtMCPApprovalStore) activeRedis() *store.RedisStore {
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

// MintApprovalTicket 签发 5 分钟有效的外部 MCP 一次性审批票据。
func (s *ExtMCPApprovalStore) MintApprovalTicket(ctx context.Context, ticket ExtMCPApprovalTicket) error {
	if s == nil {
		return errors.New("外部 MCP 审批存储未初始化")
	}
	norm := ticket.normalized()
	if err := norm.validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return fmt.Errorf("编码外部 MCP 审批票据失败: %w", err)
	}
	key := store.RedisKeyAgentExtMCPApproval(norm.SessionID, norm.TurnID, norm.ToolUseID)
	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := rs.Client().Set(opCtx, key, string(raw), ExtMCPApprovalTTL).Err(); err != nil {
			return fmt.Errorf("写入 Valkey 外部 MCP 审批票据失败: %w", err)
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickets[key] = memExtMCPTicket{
		payload:   string(raw),
		expiresAt: s.now().Add(ExtMCPApprovalTTL),
	}
	return nil
}

// DeleteApprovalTicket 删除指定外部 MCP 审批票据（ConfirmToolAt 失败时立即回滚）。
func (s *ExtMCPApprovalStore) DeleteApprovalTicket(ctx context.Context, sid, tid, toolUseID string) {
	if s == nil {
		return
	}
	sid = strings.TrimSpace(sid)
	tid = strings.TrimSpace(tid)
	toolUseID = strings.TrimSpace(toolUseID)
	if sid == "" || tid == "" || toolUseID == "" {
		return
	}
	key := store.RedisKeyAgentExtMCPApproval(sid, tid, toolUseID)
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

// ClaimApprovalTicket 原子校验外部 MCP 全部绑定字段并一次性消费票据（Valkey Lua CAS / 单机互斥锁 CAS）。
func (s *ExtMCPApprovalStore) ClaimApprovalTicket(ctx context.Context, expected ExtMCPApprovalTicket) error {
	if s == nil {
		return errors.New("外部 MCP 审批存储未初始化")
	}
	norm := expected.normalized()
	if err := norm.validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrExtMCPApprovalMissing, err)
	}
	wantBytes, err := json.Marshal(norm)
	if err != nil {
		return fmt.Errorf("编码外部 MCP 审批校验参数失败: %w", err)
	}
	want := string(wantBytes)
	key := store.RedisKeyAgentExtMCPApproval(norm.SessionID, norm.TurnID, norm.ToolUseID)

	if rs := s.activeRedis(); rs != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := extMCPClaimApprovalScript.Run(opCtx, rs.Client(), []string{key}, want).Result()
		cancel()
		if err != nil {
			return fmt.Errorf("校验 Valkey 外部 MCP 审批票据失败: %w", err)
		}
		arr, ok := res.([]interface{})
		if !ok || len(arr) != 2 {
			return ErrExtMCPApprovalMissing
		}
		switch toInt64(arr[0]) {
		case 1:
			return nil
		case -1:
			storedRaw, _ := arr[1].(string)
			return formatExtMCPTicketMismatch(norm, storedRaw)
		default:
			return ErrExtMCPApprovalMissing
		}
	}

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.tickets[key]
	if !exists {
		return ErrExtMCPApprovalMissing
	}
	if !entry.expiresAt.After(now) {
		delete(s.tickets, key)
		return ErrExtMCPApprovalMissing
	}
	if entry.payload != want {
		return formatExtMCPTicketMismatch(norm, entry.payload)
	}
	delete(s.tickets, key)
	return nil
}

func formatExtMCPTicketMismatch(expected ExtMCPApprovalTicket, storedJSON string) error {
	var stored ExtMCPApprovalTicket
	if json.Unmarshal([]byte(storedJSON), &stored) == nil {
		switch {
		case stored.UserID != expected.UserID:
			return fmt.Errorf("%w（操作者不匹配）", ErrExtMCPApprovalMismatch)
		case stored.ServerID != expected.ServerID:
			return fmt.Errorf("%w（目标外部 MCP 服务器已被篡改）", ErrExtMCPApprovalMismatch)
		case stored.ToolName != expected.ToolName:
			return fmt.Errorf("%w（目标外部 MCP 工具名已被篡改）", ErrExtMCPApprovalMismatch)
		case stored.ArgsSHA256 != expected.ArgsSHA256:
			return fmt.Errorf("%w（调用参数哈希已被篡改）", ErrExtMCPApprovalMismatch)
		}
	}
	return ErrExtMCPApprovalMismatch
}

func resolveExternalMCPServerAndTool(ctx context.Context, qualifiedToolName string) (serverID, toolName string) {
	if !IsExternalMCPTool(qualifiedToolName) {
		return "", ""
	}
	rest := strings.TrimPrefix(strings.TrimSpace(qualifiedToolName), ExternalMCPToolPrefix)
	if rest == "" {
		return "", ""
	}

	var recs []store.AgentExternalMCPServerRecord
	if extMCPServerLookupFn != nil {
		recs, _ = extMCPServerLookupFn(ctx)
	} else if Agent != nil && Agent.ExternalMCP != nil {
		recs, _ = Agent.ExternalMCP.loadAllRecords(ctx)
	}

	bestPrefixLen := -1
	for _, rec := range recs {
		for _, cand := range []string{sanitizeExternalMCPSegment(rec.Name), sanitizeExternalMCPSegment(rec.ID)} {
			prefix := cand + "__"
			if strings.HasPrefix(rest, prefix) && len(prefix) > bestPrefixLen {
				rem := strings.TrimPrefix(rest, prefix)
				if rem != "" {
					bestPrefixLen = len(prefix)
					serverID = strings.TrimSpace(rec.ID)
					toolName = rem
				}
			}
		}
	}
	if serverID != "" && toolName != "" {
		return serverID, sanitizeExternalMCPSegment(toolName)
	}
	if idx := strings.Index(rest, "__"); idx > 0 && idx+2 < len(rest) {
		return strings.TrimSpace(rest[:idx]), sanitizeExternalMCPSegment(rest[idx+2:])
	}
	return "", ""
}

// CaptureExtMCPPendingMeta 在无锁路径以有界超时解析外部 MCP server_id/tool_name 并计算规范参数 SHA-256。
func CaptureExtMCPPendingMeta(ctx context.Context, qualifiedToolName string, rawInput any) *ExtMCPPendingMeta {
	if !IsExternalMCPTool(qualifiedToolName) {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	capCtx, cancel := context.WithTimeout(ctx, ExtMCPPendingCaptureTimeout)
	defer cancel()
	if capCtx.Err() != nil {
		return nil
	}
	srvID, toolName := resolveExternalMCPServerAndTool(capCtx, qualifiedToolName)
	if srvID == "" || toolName == "" {
		return nil
	}
	return &ExtMCPPendingMeta{
		ServerID:   srvID,
		ToolName:   toolName,
		ArgsSHA256: ComputeExtMCPArgsHash(rawInput),
	}
}

type confirmPendingExtraMeta struct {
	hostExec *HostExecPendingMeta
	extMCP   *ExtMCPPendingMeta
}

func (t *LiveTurn) captureConfirmPendingMetaUnlocked(event string, data json.RawMessage) confirmPendingExtraMeta {
	if event != "tool_confirm_request" || len(data) == 0 {
		return confirmPendingExtraMeta{}
	}
	var d struct {
		Name     string          `json:"name"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}
	if json.Unmarshal(data, &d) != nil {
		return confirmPendingExtraMeta{}
	}
	toolName := firstNonEmptyTrimmed(d.Name, d.ToolName)
	if IsHostExecTool(toolName) {
		return confirmPendingExtraMeta{hostExec: t.captureHostExecPendingMetaUnlocked(event, data)}
	}
	if IsExternalMCPTool(toolName) {
		return confirmPendingExtraMeta{extMCP: CaptureExtMCPPendingMeta(context.Background(), toolName, d.Input)}
	}
	return confirmPendingExtraMeta{}
}

func applyConfirmPendingMeta(pendingMeta map[string]PendingConfirmMeta, event string, data json.RawMessage, extra confirmPendingExtraMeta) bool {
	changed := applyHostExecPendingMeta(pendingMeta, event, data, extra.hostExec)
	if extra.extMCP == nil || event != "tool_confirm_request" || pendingMeta == nil {
		return changed
	}
	var d struct {
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(data, &d) != nil || strings.TrimSpace(d.ToolUseID) == "" {
		return changed
	}
	tuID := strings.TrimSpace(d.ToolUseID)
	pm, ok := pendingMeta[tuID]
	if !ok {
		return changed
	}
	if pm.ExtServerID != extra.extMCP.ServerID || pm.ExtToolName != extra.extMCP.ToolName || pm.ExtArgsSHA256 != extra.extMCP.ArgsSHA256 {
		pm.ExtServerID = extra.extMCP.ServerID
		pm.ExtToolName = extra.extMCP.ToolName
		pm.ExtArgsSHA256 = extra.extMCP.ArgsSHA256
		pendingMeta[tuID] = pm
		return true
	}
	return changed
}

func validateExtMCPConfirmMeta(decision string, meta PendingConfirmMeta) error {
	if decision == "allow_always" {
		return newConfirmErr(http.StatusBadRequest, "ext_mcp_allow_always_forbidden", "外部 MCP 未核准工具仅支持单次确认，禁止会话级放行")
	}
	if strings.TrimSpace(meta.ExtServerID) == "" || strings.TrimSpace(meta.ExtToolName) == "" || strings.TrimSpace(meta.ExtArgsSHA256) == "" {
		return newConfirmErr(http.StatusConflict, "ext_mcp_meta_missing", "待确认外部 MCP 工具元数据不完整，请重新发起调用")
	}
	return nil
}

// MintToolApprovalForConfirm 在 confirmToolLocal 转发 Sidecar 前为 host_exec 或外部 MCP 工具签发一次性审批票据，
// 并返回用于 ConfirmToolAt 失败时立即清理票据的回滚函数。
func (b *agentTurnBroker) MintToolApprovalForConfirm(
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
	if IsHostExecTool(meta.ToolName) {
		return b.MintHostExecApprovalForConfirm(ctx, actorUserID, sessionID, turnID, toolUseID, decision)
	}
	if !IsExternalMCPTool(meta.ToolName) {
		return noop, nil
	}
	if err := validateExtMCPConfirmMeta(decision, meta); err != nil {
		return noop, err
	}
	if ExtMCPApprovals == nil {
		return noop, newConfirmErr(http.StatusServiceUnavailable, "ext_mcp_approval_unavailable", "外部 MCP 审批票据存储未初始化")
	}
	effUID := firstNonEmptyTrimmed(actorUserID, ownerUID)
	ticket := ExtMCPApprovalTicket{
		UserID:     effUID,
		SessionID:  strings.TrimSpace(sessionID),
		TurnID:     strings.TrimSpace(turnID),
		ToolUseID:  strings.TrimSpace(toolUseID),
		ServerID:   strings.TrimSpace(meta.ExtServerID),
		ToolName:   strings.TrimSpace(meta.ExtToolName),
		ArgsSHA256: strings.TrimSpace(meta.ExtArgsSHA256),
	}
	if err := ExtMCPApprovals.MintApprovalTicket(ctx, ticket); err != nil {
		return noop, newConfirmErr(http.StatusServiceUnavailable, "ext_mcp_ticket_mint_failed", "签发外部 MCP 审批票据失败，请稍后重试")
	}
	return func() {
		ExtMCPApprovals.DeleteApprovalTicket(context.Background(), ticket.SessionID, ticket.TurnID, ticket.ToolUseID)
	}, nil
}

func (s *AgentExternalMCPService) verifyExternalMCPInvokeApproval(
	ctx context.Context,
	scope *AgentExecutionScope,
	rec *store.AgentExternalMCPServerRecord,
	effUserID string,
	req ExternalMCPInvokeRequest,
) error {
	if scope == nil || !scope.IsV2() {
		if !req.SingleApproved {
			return fmt.Errorf("%w: 该工具需要单次审批", ErrExternalMCPForbidden)
		}
		return nil
	}
	toolUseID := firstNonEmptyTrimmed(MCPToolUseIDFromContext(ctx), req.ToolUseID)
	sid := strings.TrimSpace(scope.SessionID)
	tid := strings.TrimSpace(scope.TurnID)
	if sid == "" || tid == "" || toolUseID == "" {
		return fmt.Errorf("%w: 缺少外部 MCP 审批关联标识（session_id/turn_id/tool_use_id）", ErrExternalMCPForbidden)
	}
	if ExtMCPApprovals == nil {
		return fmt.Errorf("%w: 外部 MCP 审批票据存储未初始化", ErrExternalMCPForbidden)
	}
	expected := ExtMCPApprovalTicket{
		UserID:     strings.TrimSpace(effUserID),
		SessionID:  sid,
		TurnID:     tid,
		ToolUseID:  toolUseID,
		ServerID:   strings.TrimSpace(rec.ID),
		ToolName:   sanitizeExternalMCPSegment(req.ToolName),
		ArgsSHA256: ComputeExtMCPArgsHash(req.Arguments),
	}
	if err := ExtMCPApprovals.ClaimApprovalTicket(ctx, expected); err != nil {
		return fmt.Errorf("%w: %v", ErrExternalMCPForbidden, err)
	}
	return nil
}
