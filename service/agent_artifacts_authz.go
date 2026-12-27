package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// RecallArtifactForPrincipal 为公共 HTTP 入口执行会话归属 + 实时 Principal 源工具 RBAC 复核并裁剪返回 <= 8 KiB。
func (s *AgentArtifactService) RecallArtifactForPrincipal(ctx context.Context, sessionID string, principal *store.Principal, req ArtifactRecallRequest) (*ArtifactRecallResponse, error) {
	ref, err := s.lookupValidRef(ctx, sessionID, req.RefID)
	if err != nil {
		return nil, err
	}
	if s.agent != nil && s.agent.Sessions != nil {
		sess := s.agent.Sessions.Get(ref.SessionID)
		if sess == nil {
			return nil, ErrArtifactGone
		}
		if principal != nil && !CanPrincipalReadSessionStrict(sess, principal) {
			return nil, ErrArtifactForbidden
		}
	}
	if err := authorizeArtifactSourceTool(ctx, ref, principal, nil); err != nil {
		return nil, err
	}
	return s.projectArtifact(ctx, ref, req)
}

// logExportScopeMeta 记录日志导出快照的授权与下载元数据（存入 scope_json 供下载时实时复核 RBAC）。
type logExportScopeMeta struct {
	Source             string   `json:"source"`                        // "unified" | "k8s_pod"
	Cluster            string   `json:"cluster,omitempty"`             // 规范集群名
	Namespace          string   `json:"namespace,omitempty"`           // k8s_pod 目标命名空间
	Namespaces         []string `json:"namespaces,omitempty"`          // unified 导出覆盖的命名空间列表
	AllNamespaces      bool     `json:"all_namespaces,omitempty"`      // unified 导出是否覆盖全部命名空间
	MiddlewareIncluded bool     `json:"middleware_included,omitempty"` // unified 导出是否包含中间件源日志
	Query              string   `json:"query,omitempty"`               // unified 实际生效的 DSL（含命名空间约束）
	Pod                string   `json:"pod,omitempty"`
	Container          string   `json:"container,omitempty"`
	Filename           string   `json:"filename,omitempty"`
	Format             string   `json:"format,omitempty"`
	ContentType        string   `json:"content_type,omitempty"`
	Rows               int      `json:"rows,omitempty"`
	Redacted           bool     `json:"redacted,omitempty"`
}

// AuthorizeLogExportDownload 实时校验当前主体是否有权下载指定日志导出快照。
// 强制校验 ref.Kind == "log_export"（严禁用于下载原始 tool_output/Bash 归档），
// 并依据 scope_json 复核实时 log.read（多命名空间与中间件守卫）或 pod.log.read。
func AuthorizeLogExportDownload(_ context.Context, p *store.Principal, ref *store.AgentArtifactRefRecord) error {
	if ref == nil {
		return ErrArtifactNotFound
	}
	if !isLogExportArtifactKind(ref.Kind) {
		return ErrArtifactForbidden
	}
	if p == nil {
		return ErrArtifactForbidden
	}
	if st := strings.TrimSpace(p.User.Status); st != "" && st != "active" {
		return ErrArtifactForbidden
	}
	if p.User.MustChangePassword {
		return ErrArtifactForbidden
	}

	var meta logExportScopeMeta
	if len(bytes.TrimSpace(ref.ScopeJSON)) == 0 || json.Unmarshal(ref.ScopeJSON, &meta) != nil {
		return ErrArtifactForbidden
	}
	if !meta.Redacted && ForceAgentLogExportRedaction() {
		return fmt.Errorf("%w: 已启用强制脱敏，请重新导出", ErrArtifactForbidden)
	}
	if p.IsSuperAdmin || p.Breakglass {
		return nil
	}

	cluster := ResolveExplicitOrDefaultCluster(meta.Cluster)
	switch strings.TrimSpace(meta.Source) {
	case "unified":
		hasObs := PrincipalHasClusterPerm(p, cluster, "monitor.observability.read")
		if meta.MiddlewareIncluded && !hasObs {
			return fmt.Errorf("%w: 当前用户缺少 monitor.observability.read 权限", ErrArtifactForbidden)
		}
		if _, err := AuthorizeAndScopeLogDSL(cluster, meta.Query, p); err != nil {
			return fmt.Errorf("%w: %s", ErrArtifactForbidden, err.Error())
		}
		if meta.AllNamespaces {
			if !PrincipalAllNamespacesAllowed(p, cluster, "log.read") {
				return fmt.Errorf("%w: 当前用户已不再具备全部命名空间 log.read 权限", ErrArtifactForbidden)
			}
			return nil
		}
		if len(meta.Namespaces) > 0 && !PrincipalAllNamespacesAllowed(p, cluster, "log.read") {
			for _, ns := range meta.Namespaces {
				if !PrincipalHasNamespacePerm(p, cluster, strings.TrimSpace(ns), "log.read") {
					return fmt.Errorf("%w: 缺少命名空间 %s 的 log.read 权限", ErrArtifactForbidden, ns)
				}
			}
		}
		return nil
	case "k8s_pod":
		ns := strings.TrimSpace(meta.Namespace)
		if ns == "" {
			return ErrArtifactForbidden
		}
		if !PrincipalHasNamespacePerm(p, cluster, ns, "pod.log.read") {
			return fmt.Errorf("%w: 缺少集群 %s 命名空间 %s 的 pod.log.read 权限", ErrArtifactForbidden, cluster, ns)
		}
		return nil
	default:
		return ErrArtifactForbidden
	}
}

// RecallArtifactForScope 为内部 MCP/Sidecar 入口校验 HMAC 作用域与实时 IAM 主体对源工具的访问权。
func (s *AgentArtifactService) RecallArtifactForScope(ctx context.Context, scope *AgentExecutionScope, req ArtifactRecallRequest) (*ArtifactRecallResponse, error) {
	if scope == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			return nil, ErrArtifactForbidden
		}
	} else if strings.TrimSpace(scope.SessionID) == "" {
		// Fail-closed: 内部作用域令牌必须显式绑定 session_id，禁止跨会话召回。
		return nil, ErrArtifactForbidden
	}

	sessionID := ""
	if scope != nil {
		sessionID = strings.TrimSpace(scope.SessionID)
	}
	ref, err := s.lookupValidRef(ctx, sessionID, req.RefID)
	if err != nil {
		return nil, err
	}

	var liveP *store.Principal
	if scope != nil && scope.SystemKind == "" && strings.TrimSpace(scope.UserID) != "" {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			p, perr := rt.IAM.ResolvePrincipal(ctx, scope.UserID)
			if perr != nil || p == nil {
				return nil, ErrArtifactForbidden
			}
			if st := strings.TrimSpace(p.User.Status); st != "" && st != "active" {
				return nil, ErrArtifactForbidden
			}
			if p.User.MustChangePassword {
				return nil, ErrArtifactForbidden
			}
			liveP = p
		}
	}

	if s.agent != nil && s.agent.Sessions != nil {
		sess := s.agent.Sessions.Get(ref.SessionID)
		if sess == nil {
			return nil, ErrArtifactGone
		}
		if liveP != nil {
			if !CanPrincipalReadSessionStrict(sess, liveP) {
				return nil, ErrArtifactForbidden
			}
		} else if scope != nil && scope.SystemKind == "" {
			if ref.OwnerUserID != "" && strings.TrimSpace(scope.UserID) != "" && ref.OwnerUserID != strings.TrimSpace(scope.UserID) {
				return nil, ErrArtifactForbidden
			}
			if !scope.IsSuperAdmin && strings.TrimSpace(sess.OwnerUserID) == "" && !IsSystemSession(sess) {
				return nil, ErrArtifactForbidden
			}
			if sess.OwnerUserID != "" && strings.TrimSpace(scope.UserID) != "" && sess.OwnerUserID != strings.TrimSpace(scope.UserID) {
				return nil, ErrArtifactForbidden
			}
		}
	}

	if err := authorizeArtifactSourceTool(ctx, ref, liveP, scope); err != nil {
		return nil, err
	}
	return s.projectArtifact(ctx, ref, req)
}

func (s *AgentArtifactService) lookupValidRef(ctx context.Context, sessionID, rawRefID string) (*store.AgentArtifactRefRecord, error) {
	if s == nil {
		return nil, errors.New("归档服务未初始化")
	}
	refID := strings.TrimSpace(rawRefID)
	if !artifactRefIDPattern.MatchString(refID) {
		return nil, fmt.Errorf("%w: 非法 ref_id", ErrArtifactValidation)
	}
	ref, err := s.getRefRecord(ctx, refID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrArtifactNotFound
		}
		return nil, err
	}
	if sid := strings.TrimSpace(sessionID); sid != "" && ref.SessionID != sid {
		return nil, ErrArtifactNotFound
	}
	now := s.nowFn()
	if ref.RevokedAt != nil || !ref.ExpiresAt.After(now) {
		return nil, ErrArtifactGone
	}
	return ref, nil
}

func authorizeArtifactSourceTool(ctx context.Context, ref *store.AgentArtifactRefRecord, p *store.Principal, scope *AgentExecutionScope) error {
	if ref == nil {
		return ErrArtifactNotFound
	}
	// 归档召回也须执行当前的日志脱敏策略，包括超级管理员和系统作用域。
	if isLogExportArtifactKind(ref.Kind) && ForceAgentLogExportRedaction() {
		var meta logExportScopeMeta
		if json.Unmarshal(ref.ScopeJSON, &meta) != nil || !meta.Redacted {
			return ErrArtifactForbidden
		}
	}
	rawTool := strings.TrimSpace(ref.SourceTool)
	isShellOrHostK8s := strings.EqualFold(rawTool, "Bash") || strings.HasPrefix(rawTool, "mcp__kubernetes__")

	// 系统会话（investigate/schedule）在作用域内仅允许读取自己产出的非 Shell/宿主 K8s 归档
	if scope != nil && scope.SystemKind != "" {
		if isShellOrHostK8s {
			return ErrArtifactForbidden
		}
		if ref.OwnerUserID != "system:"+scope.SystemKind && ref.OwnerUserID != "" {
			return ErrArtifactForbidden
		}
		return nil
	}
	if p == nil && scope == nil {
		// 非 HA 单测兼容模式
		return nil
	}
	if p != nil && (p.IsSuperAdmin || p.Breakglass) {
		return nil
	}
	if p == nil && scope != nil && scope.IsSuperAdmin && scope.AllowPlatformShell {
		return nil
	}
	if p == nil && scope != nil && scope.IsSuperAdmin && !isShellOrHostK8s {
		return nil
	}

	// log_export 快照统一复用下载鉴权规则（多命名空间 DSL / 中间件 / pod.log.read）。
	if isLogExportArtifactKind(ref.Kind) {
		if p != nil {
			return AuthorizeLogExportDownload(ctx, p, ref)
		}
		return ErrArtifactForbidden
	}

	// KubeZhiwei 契约（service/agent_tools_authz.go）：Bash 与 mcp__kubernetes__* 仅允许 super-admin/breakglass（AllowPlatformShell）。
	if isShellOrHostK8s {
		return ErrArtifactForbidden
	}

	var meta artifactScopeMeta
	if len(bytes.TrimSpace(ref.ScopeJSON)) > 0 {
		if err := json.Unmarshal(ref.ScopeJSON, &meta); err != nil {
			return ErrArtifactForbidden
		}
	}
	cluster := ResolveExplicitOrDefaultCluster(meta.Cluster)
	if cluster == "" && scope != nil {
		cluster = ResolveExplicitOrDefaultCluster(scope.TargetCluster)
	}
	ns := strings.TrimSpace(meta.Namespace)

	tool := strings.TrimPrefix(rawTool, mcpToolPrefix)
	if !strings.HasPrefix(rawTool, mcpToolPrefix) && !isKnownGoMCPToolName(tool) {
		return ErrArtifactForbidden
	}
	if scope == nil && p != nil {
		scope = BuildAgentExecutionScope(p, cluster)
	}
	dec := &mcpAuthzDecision{Scope: scope, Principal: p, EffCluster: cluster}
	if err := checkMCPToolPolicy(ctx, dec, tool, ns); err != nil {
		return fmt.Errorf("%w: %s", ErrArtifactForbidden, err.Error())
	}
	return nil
}

func isKnownGoMCPToolName(name string) bool {
	switch strings.TrimSpace(name) {
	case "get_events", "query_logs", "query_metrics",
		"list_active_alerts", "get_alert_context",
		"get_pod_metrics", "get_node_metrics", "get_pod_detail", "get_workload_topology",
		"get_slo_status", "list_oom_dumps",
		"list_hosts", "probe_host", "host_exec", "host_file_read",
		"list_crds", "get_custom_resource",
		"list_wecom_targets", "send_wecom_notification",
		"get_inspection_snapshot",
		"get_sla_error_details", "get_pod_logs_k8s", "get_k8s_resource", "http_probe_readonly",
		"get_secret_metadata", "export_logs",
		"list_namespaces", "query_namespace_metrics", "k8s_helm_list", "k8s_velero_list",
		"k8s_delete_resource", "k8s_node_operate", "k8s_helm_rollback", "k8s_velero_backup",
		"personal_memory_list", "personal_memory_read", "search_troubleshooting_experience":
		return true
	}
	return false
}

func (s *AgentArtifactService) projectArtifact(ctx context.Context, ref *store.AgentArtifactRefRecord, req ArtifactRecallRequest) (*ArtifactRecallResponse, error) {
	data, err := s.verifiedArtifact(ctx, ref)
	if err != nil {
		return nil, err
	}
	return projectArtifactBytes(data, ref, req), nil
}

func (s *AgentArtifactService) verifiedArtifact(ctx context.Context, ref *store.AgentArtifactRefRecord) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, LogExportTimeout)
	defer cancel()
	bs, err := s.refBlobStore(ctx, ref)
	if err != nil {
		return nil, err
	}
	data, err := bs.Get(ctx, ref.StorageKey)
	if err != nil {
		if errors.Is(err, ErrArtifactGone) {
			return nil, ErrArtifactGone
		}
		return nil, err
	}
	sum := sha256.Sum256(data)
	gotSHA := hex.EncodeToString(sum[:])
	if gotSHA != ref.SHA256 {
		return nil, ErrArtifactCorrupted
	}
	return data, nil
}

func projectArtifactBytes(data []byte, ref *store.AgentArtifactRefRecord, req ArtifactRecallRequest) *ArtifactRecallResponse {
	projected := string(data)
	if kw := strings.TrimSpace(req.Keyword); kw != "" {
		projected = filterArtifactLinesByKeyword(projected, kw)
	}

	totalBytes := len(projected)
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > totalBytes {
		offset = totalBytes
	}
	for offset < totalBytes && !utf8StartByte(projected[offset]) {
		offset++
	}

	limit := req.Limit
	if limit <= 0 {
		limit = DefaultAgentArtifactRecallBytes
	}
	if limit > MaxAgentArtifactRecallBytes {
		limit = MaxAgentArtifactRecallBytes
	}

	slice, _ := TruncateUTF8Bytes(projected[offset:], limit)
	end := offset + len(slice)
	var nextOffset *int
	if end < totalBytes {
		n := end
		nextOffset = &n
	}
	return &ArtifactRecallResponse{
		RefID:           ref.RefID,
		SourceTool:      ref.SourceTool,
		Kind:            ref.Kind,
		Content:         slice,
		Offset:          offset,
		NextOffset:      nextOffset,
		ReturnedBytes:   len(slice),
		TotalBytes:      totalBytes,
		SourceTruncated: ref.SourceTruncated,
		SHA256:          ref.SHA256,
		ExpiresAt:       ref.ExpiresAt.UTC().Format(time.RFC3339),
	}
}

func utf8StartByte(b byte) bool {
	return b&0xC0 != 0x80
}

func filterArtifactLinesByKeyword(text, keyword string) string {
	kwLower := strings.ToLower(keyword)
	lines := strings.Split(text, "\n")
	var matched []string
	for i, line := range lines {
		if strings.Contains(strings.ToLower(line), kwLower) {
			matched = append(matched, fmt.Sprintf("[L%d] %s", i+1, line))
		}
	}
	return strings.Join(matched, "\n")
}
