package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	AgentScopeVersionV1 = 0
	AgentScopeVersionV2 = 2

	AgentAuthModeInteractive = "interactive"
	AgentAuthModeWatch       = "watch"
	AgentAuthModeInvestigate = "investigate"
	AgentAuthModeSchedule    = "schedule"

	// AgentScopeMaxHeaderBytes 单测与运行时约束：编码后 X-Kubea-MCP-Scope 头部不得超过 6 KiB。
	AgentScopeMaxHeaderBytes = 6 * 1024

	agentScopeCompactThresholdBytes = 5 * 1024
	agentScopeMCPPrefix             = "mcp__kubea__"
)

// AgentExecutionScope 描述单轮 AI 对话或无人值守任务携带的签名权限快照（Go BFF -> Sidecar -> MCP 回传校验）。
type AgentExecutionScope struct {
	MemoryDisabled           bool     `json:"memory_disabled,omitempty"`
	PersonalMemoryDisabled   bool     `json:"personal_memory_disabled,omitempty"`
	AutoMemoryEnabled        bool     `json:"auto_memory_enabled,omitempty"`
	MemoryWriteBlocked       bool     `json:"memory_write_blocked,omitempty"`
	MemoryPolicyRevision     int64    `json:"policy_revision,omitempty"`
	MemoryPreferenceRevision int64    `json:"preference_revision,omitempty"`
	MemoryNamespace          string   `json:"memory_namespace,omitempty"`
	UserID                   string   `json:"user_id,omitempty"`
	Actor                    string   `json:"actor,omitempty"`
	SessionID                string   `json:"session_id,omitempty"`
	TurnID                   string   `json:"turn_id,omitempty"`
	IsSuperAdmin             bool     `json:"is_super_admin,omitempty"`
	SystemKind               string   `json:"system_kind,omitempty"`
	TargetCluster            string   `json:"target_cluster,omitempty"`
	AllowedClusters          []string `json:"allowed_clusters,omitempty"`
	AllNamespaces            bool     `json:"all_namespaces,omitempty"`
	AllowedNamespaces        []string `json:"allowed_namespaces,omitempty"`
	AllowPlatformShell       bool     `json:"allow_platform_shell,omitempty"`
	AllowMemoryWrite         bool     `json:"allow_memory_write,omitempty"`
	AllowedMCPTools          []string `json:"allowed_mcp_tools,omitempty"`
	IssuedAt                 int64    `json:"issued_at,omitempty"`
	ExpiresAt                int64    `json:"expires_at,omitempty"`

	// --- v2 统一新增字段（审计归因 + Pi RBAC + host_exec 共享，全部 omitempty 兼容 R0<->R1 滚动升级） ---
	ScopeVersion        int    `json:"scope_version,omitempty"`          // 0=v1 兼容，2=v2
	AuthMode            string `json:"auth_mode,omitempty"`              // "interactive" | "watch" | "investigate" | "schedule"
	ReadOnlyCeiling     bool   `json:"read_only_ceiling,omitempty"`      // 在 isSuper 短路前强制拦截写工具
	HasAnyWriteTool     bool   `json:"has_any_write_tool,omitempty"`     // 驱动 Pi 动态提示词与 UI 选择器
	PermissionMode      string `json:"permission_mode,omitempty"`        // "auto" | "default" | "plan" | "bypassPermissions" | "dontAsk"
	HostExecPolicy      string `json:"host_exec_policy,omitempty"`       // ""(v1) | "none" | "readonly" | "operate"
	HostExecTier0Policy string `json:"host_exec_tier0_policy,omitempty"` // "" | "auto_approve" | "session_once" | "always_ask"
	ClientIP            string `json:"client_ip,omitempty"`              // 审计源 IP 关联
	WatchID             string `json:"watch_id,omitempty"`               // /watch 归因（UserID 仍为创建者，SystemKind 保持 ""）
	RBACVersion         string `json:"rbac_version,omitempty"`           // RBAC epoch/userver 快照

	HostExecTier0SessionGranted bool `json:"host_exec_tier0_session_granted,omitempty"`
}

// IsV2 判断作用域令牌是否由 R1+ 签发（携带完整 v2 归因与安全上限字段）。
func (s *AgentExecutionScope) IsV2() bool {
	return s != nil && s.ScopeVersion >= AgentScopeVersionV2
}

const defaultAgentScopeTokenTTLSeconds int64 = 3600

type mcpToolUseIDCtxKey struct{}

// WithMCPToolUseID 将 MCP 调用方传入的 X-Kubea-Tool-Use-Id 写入请求上下文。
func WithMCPToolUseID(ctx context.Context, toolUseID string) context.Context {
	tid := strings.TrimSpace(toolUseID)
	if tid == "" {
		return ctx
	}
	return context.WithValue(ctx, mcpToolUseIDCtxKey{}, tid)
}

// MCPToolUseIDFromContext 从 MCP 请求上下文提取 X-Kubea-Tool-Use-Id。
func MCPToolUseIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(mcpToolUseIDCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// SignAgentMCPScopeToken 使用 HMAC-SHA256 签发 base64url 编码的 MCP 执行作用域令牌。
func SignAgentMCPScopeToken(secret string, scope *AgentExecutionScope) (string, error) {
	trimmedSecret := strings.TrimSpace(secret)
	if trimmedSecret == "" {
		return "", errors.New("agent MCP scope signing secret is required")
	}
	if scope == nil {
		return "", errors.New("agent execution scope is required")
	}

	cp := *scope
	if cp.IssuedAt == 0 {
		cp.IssuedAt = time.Now().UTC().Unix()
	}
	if cp.ExpiresAt == 0 {
		cp.ExpiresAt = cp.IssuedAt + defaultAgentScopeTokenTTLSeconds
	}
	encode := func(in AgentExecutionScope) (string, error) {
		payloadBytes, err := json.Marshal(in)
		if err != nil {
			return "", fmt.Errorf("marshal agent execution scope failed: %w", err)
		}
		payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
		mac := computeAgentScopeMAC(trimmedSecret, payloadB64)
		sigB64 := base64.RawURLEncoding.EncodeToString(mac)
		return payloadB64 + "." + sigB64, nil
	}
	tok, err := encode(cp)
	if err != nil {
		return "", err
	}
	if len(tok) > agentScopeCompactThresholdBytes && cp.ScopeVersion >= AgentScopeVersionV2 && len(cp.AllowedMCPTools) > 0 {
		compactTools := make([]string, len(cp.AllowedMCPTools))
		changed := false
		for i, t := range cp.AllowedMCPTools {
			trimmed := strings.TrimPrefix(t, agentScopeMCPPrefix)
			if trimmed != t {
				changed = true
			}
			compactTools[i] = trimmed
		}
		if changed {
			cp.AllowedMCPTools = compactTools
			if compacted, cerr := encode(cp); cerr == nil && len(compacted) < len(tok) {
				tok = compacted
			}
		}
	}
	return tok, nil
}

// VerifyAgentMCPScopeToken 校验 HMAC-SHA256 签名与有效期并还原 AgentExecutionScope。
func VerifyAgentMCPScopeToken(secret, token string) (*AgentExecutionScope, error) {
	trimmedSecret := strings.TrimSpace(secret)
	if trimmedSecret == "" {
		return nil, errors.New("agent MCP scope signing secret is required")
	}
	trimmedToken := strings.TrimSpace(token)
	parts := strings.Split(trimmedToken, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, errors.New("invalid agent MCP scope token format")
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid agent MCP scope token signature encoding")
	}
	expectedMAC := computeAgentScopeMAC(trimmedSecret, parts[0])
	expectedSigB64 := base64.RawURLEncoding.EncodeToString(expectedMAC)
	if len(gotSig) != len(expectedMAC) ||
		subtle.ConstantTimeCompare(gotSig, expectedMAC) != 1 ||
		len(parts[1]) != len(expectedSigB64) ||
		subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedSigB64)) != 1 {
		return nil, errors.New("agent MCP scope token signature mismatch")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("invalid agent MCP scope token payload encoding")
	}
	var scope AgentExecutionScope
	if err := json.Unmarshal(payloadBytes, &scope); err != nil {
		return nil, fmt.Errorf("decode agent MCP scope token payload failed: %w", err)
	}
	now := time.Now().UTC().Unix()
	if scope.ExpiresAt <= 0 || now > scope.ExpiresAt {
		return nil, errors.New("agent MCP scope token expired")
	}
	return &scope, nil
}

func computeAgentScopeMAC(secret, payloadB64 string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payloadB64))
	return mac.Sum(nil)
}

func (s *AgentExecutionScope) boundSingleCluster() string {
	if s == nil {
		return ""
	}
	if c := strings.TrimSpace(s.TargetCluster); c != "" {
		return c
	}
	if len(s.AllowedClusters) == 1 {
		if c := strings.TrimSpace(s.AllowedClusters[0]); c != "" && c != "*" {
			return c
		}
	}
	return ""
}

func isRegisteredMCPCluster(cluster string) bool {
	trimmed := strings.TrimSpace(cluster)
	if trimmed == "" {
		return false
	}
	for name := range K8s.ClientMap {
		if strings.EqualFold(strings.TrimSpace(name), trimmed) {
			return true
		}
	}
	for name := range K8s.KubeConfMap {
		if strings.EqualFold(strings.TrimSpace(name), trimmed) {
			return true
		}
	}
	return false
}

func shouldTreatDefaultClusterAlias(scope *AgentExecutionScope, explicit string, isSuper bool) bool {
	if scope == nil || !strings.EqualFold(strings.TrimSpace(explicit), "default") || isRegisteredMCPCluster(explicit) {
		return false
	}
	if scope.boundSingleCluster() != "" {
		return true
	}
	return (isSuper || strings.TrimSpace(scope.SystemKind) != "") && NormalizeClusterForRBAC("") != ""
}

func formatUnauthorizedMCPClusterErr(scope *AgentExecutionScope, explicit string) error {
	if bound := scope.boundSingleCluster(); bound != "" && !strings.EqualFold(bound, explicit) {
		return fmt.Errorf("权限不足: 当前会话未授权访问集群 %s（当前会话已绑定集群 %s，请省略 cluster 参数或传入 %s）", explicit, bound, bound)
	} else if bound != "" && strings.EqualFold(bound, explicit) {
		return fmt.Errorf("权限不足: 当前会话未授权访问集群 %s", explicit)
	}
	return fmt.Errorf("权限不足: 当前会话未授权访问集群 %s（请省略 cluster 参数或指定已授权集群）", explicit)
}
