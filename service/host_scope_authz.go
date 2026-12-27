package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// 主机敏感等级与 host_exec 策略常量
const (
	HostSensitivityStandard     = "standard"
	HostSensitivityControlPlane = "control_plane"
	HostSensitivityCritical     = "critical"

	HostExecPolicyNone     = "none"
	HostExecPolicyReadonly = "readonly"
	HostExecPolicyOperate  = "operate"

	maxHostScopeItemsPerField = 500
	maxHostScopeValueLen      = 128
)

// HostExecAuditMeta 承载 host_exec v2 的归因元数据与双凭据拨号上下文。
type HostExecAuditMeta struct {
	UserID                       string
	Actor                        string
	ActorType                    string
	ViaAgent                     bool
	Action                       string
	SessionID                    string
	TurnID                       string
	ToolUseID                    string
	ClientIP                     string
	RiskTier                     string
	ApprovalMode                 string
	Tier                         int
	Principal                    *store.Principal
	RequireNonRootForNormalUsers bool
}

// HostExecPolicyForPrincipal 计算主体在 AgentExecutionScope v2 中对应的 host_exec_policy（"none" | "readonly" | "operate"）。
func HostExecPolicyForPrincipal(p *store.Principal) string {
	if p == nil {
		return HostExecPolicyNone
	}
	if p.HasHostExecOperate() {
		return HostExecPolicyOperate
	}
	if p.HasHostExecReadonly() {
		return HostExecPolicyReadonly
	}
	return HostExecPolicyNone
}

// ValidateHostScope 校验并归一化角色绑定上的 HostScope 配置。
// 禁止在 host_ids / groups / tags / clusters 中传入通配符 "*"（须显式启用 all_hosts）。
func ValidateHostScope(scope *store.HostScope) (*store.HostScope, error) {
	if scope == nil || scope.IsZero() {
		return nil, nil
	}
	validateList := func(field string, items []string) ([]string, error) {
		if len(items) > maxHostScopeItemsPerField {
			return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("host_scope.%s 条目数超过上限 %d", field, maxHostScopeItemsPerField))
		}
		out := make([]string, 0, len(items))
		seen := make(map[string]struct{}, len(items))
		for _, raw := range items {
			v := strings.TrimSpace(raw)
			if v == "" {
				continue
			}
			if v == "*" {
				return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("host_scope.%s 不允许使用通配符 \"*\"，如需全主机授权请显式设置 all_hosts=true", field))
			}
			if len(v) > maxHostScopeValueLen {
				return nil, newIAMErr(http.StatusBadRequest, fmt.Sprintf("host_scope.%s 条目长度超过 %d 字符", field, maxHostScopeValueLen))
			}
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
		return out, nil
	}

	hostIDs, err := validateList("host_ids", scope.HostIDs)
	if err != nil {
		return nil, err
	}
	groups, err := validateList("groups", scope.Groups)
	if err != nil {
		return nil, err
	}
	tags, err := validateList("tags", scope.Tags)
	if err != nil {
		return nil, err
	}
	clusters, err := validateList("clusters", scope.Clusters)
	if err != nil {
		return nil, err
	}
	norm := store.HostScope{
		AllHosts:          scope.AllHosts,
		HostIDs:           hostIDs,
		Groups:            groups,
		Tags:              tags,
		Clusters:          clusters,
		AllowControlPlane: scope.AllowControlPlane,
	}.Normalize()
	if norm.IsZero() {
		return nil, nil
	}
	return &norm, nil
}

// PrincipalCanAccessHost 统一判定主体在指定主机权限下是否有权访问目标主机资产（Fail-Closed）。
// 覆盖 list_hosts / probe_host / host_exec / host_file_read：
// - super-admin / breakglass 始终放行；
// - host.exec.readonly 由 host.exec.readonly / host.exec.operate / host.ssh.exec 满足；
// - host.exec.operate 由 host.exec.operate / host.ssh.exec 满足；
// - 控制面节点（sensitivity == "control_plane" 或含 master/control-plane 节点角色标签）默认排除，除非显式开启 allow_control_plane；
// - 未配置 HostScope 且不含 legacy host.ssh.exec 的新 host.exec.* 授权默认 Fail-Closed 拒绝。
func PrincipalCanAccessHost(p *store.Principal, host *HostAsset, perm string) bool {
	if p == nil || host == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	wantPerm := strings.TrimSpace(perm)
	if !principalHasHostPerm(p, wantPerm) {
		return false
	}

	// 优先按绑定粒度 HostScopeGrants 精确校验，杜绝跨绑定将 A 绑定的权限与 B 绑定的主机范围混用
	if len(p.HostScopeGrants) > 0 {
		for _, grant := range p.HostScopeGrants {
			if !permSliceSatisfiesHostPerm(grant.Permissions, wantPerm) {
				continue
			}
			if hostMatchesScope(host, grant.HostScope) {
				return true
			}
		}
		return false
	}

	// 兼容直接构造 store.Principal{PlatformPermissions, HostScopes} 的调用方与单测
	if len(p.HostScopes) > 0 {
		for _, hs := range p.HostScopes {
			if hostMatchesScope(host, hs) {
				return true
			}
		}
		return false
	}

	// 无任何绑定 HostScope 且主体通过存量 host.ssh.exec 或非 host.exec.* 平台权限构造时保持兼容；
	// 仅持新增 host.exec.readonly / host.exec.operate 时严格 Fail-Closed。
	if p.HasPlatformPerm("host.ssh.exec") {
		return true
	}
	if wantPerm == "host.exec.readonly" || wantPerm == "host.exec.operate" {
		return false
	}
	if p.HasPlatformPerm("host.exec.readonly") || p.HasPlatformPerm("host.exec.operate") {
		return false
	}
	return true
}

// PrincipalHasAnyHostScope 判断主体在指定主机权限下是否至少拥有一条非空有效主机范围（含超管/存量兼容范围）。
func PrincipalHasAnyHostScope(p *store.Principal, perm string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	wantPerm := strings.TrimSpace(perm)
	if !principalHasHostPerm(p, wantPerm) {
		return false
	}
	if len(p.HostScopeGrants) > 0 {
		for _, g := range p.HostScopeGrants {
			if permSliceSatisfiesHostPerm(g.Permissions, wantPerm) && !g.HostScope.IsZero() {
				return true
			}
		}
		return false
	}
	for _, hs := range p.HostScopes {
		if !hs.IsZero() {
			return true
		}
	}
	return p.HasPlatformPerm("host.ssh.exec")
}

func principalHasHostPerm(p *store.Principal, perm string) bool {
	switch perm {
	case "":
		return p.HasPlatformPerm("host.read") ||
			p.HasPlatformPerm("host.write") ||
			p.HasPlatformPerm("host.ssh.exec") ||
			p.HasPlatformPerm("host.sftp.read") ||
			p.HasPlatformPerm("host.sftp.write") ||
			p.HasHostExecReadonly()
	case "host.exec.readonly":
		return p.HasHostExecReadonly()
	case "host.exec.operate":
		return p.HasHostExecOperate()
	default:
		return p.HasPlatformPerm(perm)
	}
}

func permSliceSatisfiesHostPerm(perms []string, want string) bool {
	has := func(code string) bool {
		for _, p := range perms {
			if p == "*" || p == code {
				return true
			}
		}
		return false
	}
	switch want {
	case "":
		return len(perms) > 0
	case "host.exec.readonly":
		return has("host.exec.readonly") || has("host.exec.operate") || has("host.ssh.exec")
	case "host.exec.operate":
		return has("host.exec.operate") || has("host.ssh.exec")
	default:
		return has(want)
	}
}

func isControlPlaneHost(h *HostAsset) bool {
	if h == nil {
		return false
	}
	sens := strings.ToLower(strings.TrimSpace(h.Sensitivity))
	if sens == HostSensitivityControlPlane {
		return true
	}
	// 兜底识别迁移 031 前已导入且尚未回填 sensitivity 的 K8s 控制面节点
	if sens == "" || sens == HostSensitivityStandard {
		for _, tag := range h.Tags {
			t := strings.ToLower(strings.TrimSpace(tag))
			if t == "control-plane" || t == "control_plane" || t == "master" {
				return true
			}
		}
	}
	return false
}

func hostMatchesScope(host *HostAsset, scope store.HostScope) bool {
	if host == nil || scope.IsZero() {
		return false
	}
	if isControlPlaneHost(host) && !scope.AllowControlPlane {
		return false
	}
	if scope.AllHosts {
		return true
	}
	hid := strings.TrimSpace(host.ID)
	for _, wantID := range scope.HostIDs {
		if hid != "" && strings.TrimSpace(wantID) == hid {
			return true
		}
	}
	hCluster := strings.TrimSpace(host.ClusterName)
	if hCluster != "" {
		for _, wantCluster := range scope.Clusters {
			if strings.EqualFold(strings.TrimSpace(wantCluster), hCluster) {
				return true
			}
		}
	}
	hGroup := strings.TrimSpace(host.Group)
	if hGroup != "" {
		for _, wantGroup := range scope.Groups {
			if strings.EqualFold(strings.TrimSpace(wantGroup), hGroup) {
				return true
			}
		}
	}
	if len(host.Tags) > 0 && len(scope.Tags) > 0 {
		for _, wantTag := range scope.Tags {
			wt := strings.TrimSpace(wantTag)
			if wt == "" {
				continue
			}
			for _, ht := range host.Tags {
				if strings.EqualFold(strings.TrimSpace(ht), wt) {
					return true
				}
			}
		}
	}
	return false
}

// ===== HostStore 作用域字段辅助与双凭据拨号（保持 service/host_store.go <= 1000 行） =====

func normalizeHostSensitivity(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return HostSensitivityStandard, nil
	}
	switch s {
	case HostSensitivityStandard, HostSensitivityControlPlane, HostSensitivityCritical:
		return s, nil
	default:
		return "", fmt.Errorf("不支持的主机敏感等级 sensitivity: %s（仅支持 standard / control_plane / critical）", raw)
	}
}

func normalizeHostScopingFields(in *HostAsset, cm map[string]HostCredential) error {
	in.ClusterName = strings.TrimSpace(in.ClusterName)
	sens, err := normalizeHostSensitivity(in.Sensitivity)
	if err != nil {
		return err
	}
	in.Sensitivity = sens
	in.ReadonlyCredentialID = strings.TrimSpace(in.ReadonlyCredentialID)
	if in.ReadonlyCredentialID != "" {
		if _, ok := cm[in.ReadonlyCredentialID]; !ok {
			return fmt.Errorf("所选只读凭据 (%s) 不存在", in.ReadonlyCredentialID)
		}
	}
	return nil
}

func preserveHostScopingOnUpdate(in *HostAsset, old HostAsset) {
	keepIfEmpty(&in.ClusterName, old.ClusterName, true)
	keepIfEmpty(&in.Sensitivity, old.Sensitivity, true)
}

func checkCredentialInUse(hosts []HostAsset, credID string) error {
	for _, h := range hosts {
		if (h.AuthMode == "credential" && h.CredentialID == credID) || h.ReadonlyCredentialID == credID {
			return fmt.Errorf("该凭据正被主机 %s (%s) 引用，请先解绑或删除关联主机", h.Name, h.IP)
		}
	}
	return nil
}

func (s *HostStore) credMapForHostAssetLocked(in HostAsset) map[string]HostCredential {
	cm := s.credMapForHostLocked(in.AuthMode, in.CredentialID)
	if roID := strings.TrimSpace(in.ReadonlyCredentialID); roID != "" {
		if _, ok := cm[roID]; !ok && s.reloadHostHALocked() {
			cm = s.credMapLocked()
		}
	}
	return cm
}

// UpsertK8sNodeHostWithMeta 从 K8s 节点幂等导入或更新主机，同时写入所属集群与敏感等级（control_plane 自动标注）。
func (s *HostStore) UpsertK8sNodeHostWithMeta(
	nodeName, ip string,
	port int,
	group, credentialID, clusterName, sensitivity string,
	sysInfo HostSystemInfo,
	tags []string,
) (*HostAsset, bool, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, false)()
	s.reloadHostHALocked()
	cm := s.credMapLocked()
	if _, ok := cm[credentialID]; !ok {
		return nil, false, fmt.Errorf("所选凭据 (%s) 不存在", credentialID)
	}
	if port <= 0 {
		port = 22
	}
	if strings.TrimSpace(group) == "" {
		group = "K8s 节点"
	}
	normCluster := strings.TrimSpace(clusterName)
	normSens, err := normalizeHostSensitivity(sensitivity)
	if err != nil {
		normSens = HostSensitivityStandard
	}
	now := time.Now().Format(time.RFC3339)
	for i := range s.data.Hosts {
		h := &s.data.Hosts[i]
		if h.IP == ip || (nodeName != "" && h.K8sNodeName == nodeName) {
			old := *h
			h.Name, h.IP, h.Port, h.Group, h.K8sNodeName = nodeName, ip, port, group, nodeName
			if normCluster != "" {
				h.ClusterName = normCluster
			}
			if normSens != HostSensitivityStandard || strings.TrimSpace(h.Sensitivity) == "" {
				h.Sensitivity = normSens
			}
			h.AuthMode, h.CredentialID, h.UpdatedAt = "credential", credentialID, now
			h.Version++
			if h.IP != old.IP || h.Port != old.Port {
				resetHostProbe(h)
			}
			if len(tags) > 0 {
				h.Tags = tags
			}
			mergeHostSysInfo(&h.SystemInfo, sysInfo)
			if err := s.persistHostLocked(h, &haChanged); err != nil {
				*h = old
				return nil, false, err
			}
			if err := s.commitLocalLocked(haChanged, func() { *h = old }); err != nil {
				return nil, false, err
			}
			s.lastMutatedAt = time.Now().UTC()
			m := h.Masked(cm)
			return &m, false, nil
		}
	}

	newHost := HostAsset{
		ID: "host-" + uuid.NewString()[:8], Name: nodeName, IP: ip, Port: port, Group: group,
		Tags: tags, Description: "从 K8s 节点自动同步导入", K8sNodeName: nodeName,
		ClusterName: normCluster, Sensitivity: normSens,
		AuthMode: "credential", CredentialID: credentialID, Status: "unknown", SystemInfo: sysInfo, Version: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.persistHostLocked(&newHost, &haChanged); err != nil {
		return nil, false, err
	}
	s.data.Hosts = append(s.data.Hosts, newHost)
	if err := s.commitLocalLocked(haChanged, func() {
		s.data.Hosts = s.data.Hosts[:len(s.data.Hosts)-1]
	}); err != nil {
		return nil, false, err
	}
	s.lastMutatedAt = time.Now().UTC()
	m := newHost.Masked(cm)
	return &m, true, nil
}

// ResolveHostAuthForTier 按命令风险等级与主体权限选择主凭据或只读凭据，并在严格模式下拦截普通用户使用 root 凭据。
func (s *HostStore) ResolveHostAuthForTier(
	idOrIPOrName string,
	tier int,
	p *store.Principal,
	requireNonRootForNormalUsers bool,
) (*ResolvedHostAuth, error) {
	var res *ResolvedHostAuth
	err := s.withHostForRead(idOrIPOrName, func(h *HostAsset, cm map[string]HostCredential) error {
		r := &ResolvedHostAuth{Host: h.Masked(cm)}
		isSuper := p != nil && (p.IsSuperAdmin || p.Breakglass)
		preferReadonly := tier <= 0 || (p != nil && !isSuper && !p.HasHostExecOperate())
		roID := strings.TrimSpace(h.ReadonlyCredentialID)
		if preferReadonly && roID != "" {
			cred, ok := cm[roID]
			if !ok {
				return fmt.Errorf("主机 %s 配置的只读凭据 (%s) 不存在，拒绝降级回退高权凭据", h.Name, roID)
			}
			r.Username, r.AuthType = cred.Username, cred.AuthType
			r.Password, r.PrivateKey, r.Passphrase = cred.Password, cred.PrivateKey, cred.Passphrase
		} else if h.AuthMode == "credential" {
			cred, ok := cm[h.CredentialID]
			if !ok {
				return fmt.Errorf("主机 %s 绑定的凭据 (%s) 不存在", h.Name, h.CredentialID)
			}
			r.Username, r.AuthType = cred.Username, cred.AuthType
			r.Password, r.PrivateKey, r.Passphrase = cred.Password, cred.PrivateKey, cred.Passphrase
		} else {
			r.Username = h.Username
			if r.Username == "" {
				r.Username = "root"
			}
			r.AuthType, r.Password, r.PrivateKey, r.Passphrase = h.AuthType, h.Password, h.PrivateKey, h.Passphrase
		}
		if strings.TrimSpace(r.Username) == "" {
			r.Username = "root"
		}
		if requireNonRootForNormalUsers && p != nil && !isSuper && strings.EqualFold(strings.TrimSpace(r.Username), "root") {
			return errors.New("安全策略禁止普通用户使用 root SSH 凭据执行命令，请为主机配置非 root 只读凭据")
		}
		res = r
		return nil
	})
	return res, err
}

// DialHostForTier 按命令风险等级与双凭据策略建立 SSH 连接。
func (s *HostSSHService) DialHostForTier(
	ctx context.Context,
	idOrIPOrName string,
	tier int,
	p *store.Principal,
	requireNonRootForNormalUsers bool,
) (*ssh.Client, *ResolvedHostAuth, int64, error) {
	if Hosts == nil {
		return nil, nil, 0, errors.New("主机资产存储尚未初始化")
	}
	resolved, err := Hosts.ResolveHostAuthForTier(idOrIPOrName, tier, p, requireNonRootForNormalUsers)
	if err != nil {
		return nil, nil, 0, err
	}
	cli, latency, err := s.DialWithAuth(
		ctx,
		resolved.Host.IP,
		resolved.Host.Port,
		resolved.Username,
		resolved.AuthType,
		resolved.Password,
		resolved.PrivateKey,
		resolved.Passphrase,
	)
	if err != nil {
		return nil, resolved, 0, err
	}
	return cli, resolved, latency, nil
}
