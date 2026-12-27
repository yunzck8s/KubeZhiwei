package store

import (
	"sort"
	"strings"
	"time"
)

// 兼容旧版单角色常量（与 service.RoleAdmin / service.RoleReadonly 对齐）
const (
	CompatRoleAdmin    = "admin"
	CompatRoleReadonly = "readonly"
)

// UserSummary 平台用户信息摘要（绝不含 password_hash）
type UserSummary struct {
	ID                 string     `json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"display_name"`
	Email              string     `json:"email"`
	Status             string     `json:"status"` // active | disabled | locked
	IsSuperAdmin       bool       `json:"is_super_admin"`
	MustChangePassword bool       `json:"must_change_password"`
	TokenVersion       int64      `json:"token_version"`
	LastLoginAt        *time.Time `json:"last_login_at,omitempty"`
	LastLoginIP        string     `json:"last_login_ip,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// HostScope 描述角色绑定上的纳管主机访问范围约束（持久化于 user_role_bindings.host_scope_json）。
type HostScope struct {
	AllHosts          bool     `json:"all_hosts,omitempty"`
	HostIDs           []string `json:"host_ids,omitempty"`
	Groups            []string `json:"groups,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	Clusters          []string `json:"clusters,omitempty"`
	AllowControlPlane bool     `json:"allow_control_plane,omitempty"`
}

// IsZero 判断 HostScope 是否未配置任何主机范围字段。
func (h HostScope) IsZero() bool {
	return !h.AllHosts &&
		len(h.HostIDs) == 0 &&
		len(h.Groups) == 0 &&
		len(h.Tags) == 0 &&
		len(h.Clusters) == 0 &&
		!h.AllowControlPlane
}

// Normalize 返回去重、去空白并排序后的 HostScope 副本（空切片归一为 nil 以保持 JSON 精简）。
func (h HostScope) Normalize() HostScope {
	normList := func(in []string) []string {
		out := dedupeSortStrings(in)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return HostScope{
		AllHosts:          h.AllHosts,
		HostIDs:           normList(h.HostIDs),
		Groups:            normList(h.Groups),
		Tags:              normList(h.Tags),
		Clusters:          normList(h.Clusters),
		AllowControlPlane: h.AllowControlPlane,
	}
}

// Clone 深拷贝 HostScope。
func (h HostScope) Clone() HostScope {
	cloneList := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		out := make([]string, len(in))
		copy(out, in)
		return out
	}
	return HostScope{
		AllHosts:          h.AllHosts,
		HostIDs:           cloneList(h.HostIDs),
		Groups:            cloneList(h.Groups),
		Tags:              cloneList(h.Tags),
		Clusters:          cloneList(h.Clusters),
		AllowControlPlane: h.AllowControlPlane,
	}
}

// HostScopeGrant 记录单条角色绑定授予的主机权限及其关联的主机范围，防止多绑定权限与范围交叉组合越权。
type HostScopeGrant struct {
	Permissions []string  `json:"permissions"`
	HostScope   HostScope `json:"host_scope"`
}

// Clone 深拷贝 HostScopeGrant。
func (g HostScopeGrant) Clone() HostScopeGrant {
	return HostScopeGrant{
		Permissions: nonNilStrings(g.Permissions),
		HostScope:   g.HostScope.Clone(),
	}
}

// RoleBindingSummary 用户已绑定角色摘要（匹配 GET /api/auth/me 契约）
type RoleBindingSummary struct {
	BindingID     string     `json:"binding_id"`
	RoleID        string     `json:"role_id"`
	RoleCode      string     `json:"role_code"`
	RoleName      string     `json:"role_name"`
	ScopeType     string     `json:"scope_type"` // platform | cluster | namespace
	Cluster       string     `json:"cluster,omitempty"`
	AllNamespaces bool       `json:"all_namespaces"`
	Namespaces    []string   `json:"namespaces"`
	HostScope     *HostScope `json:"host_scope,omitempty"`
}

// ClusterGrant 单集群内合并计算后的有效权限视图
type ClusterGrant struct {
	ClusterPermissions      []string            `json:"cluster_permissions"`
	AllNamespaces           bool                `json:"all_namespaces"`
	AllNamespacePermissions []string            `json:"all_namespace_permissions"`
	NamespacePermissions    map[string][]string `json:"namespace_permissions"`

	clusterPermSet map[string]struct{}
	allNSPermSet   map[string]struct{}
	nsPermSets     map[string]map[string]struct{}
	frozen         bool
}

// Normalize 归一化切片与映射（保证全部非 nil 且去重排序）并构建内部索引
func (g *ClusterGrant) Normalize() {
	if g == nil || g.frozen {
		return
	}
	g.ClusterPermissions = dedupeSortStrings(g.ClusterPermissions)
	g.AllNamespacePermissions = dedupeSortStrings(g.AllNamespacePermissions)
	normNSPerms := make(map[string][]string, len(g.NamespacePermissions))
	normNSSets := make(map[string]map[string]struct{}, len(g.NamespacePermissions))
	for ns, perms := range g.NamespacePermissions {
		cleanNS := strings.TrimSpace(ns)
		if cleanNS == "" {
			continue
		}
		merged := dedupeSortStrings(append(normNSPerms[cleanNS], perms...))
		normNSPerms[cleanNS] = merged
		normNSSets[cleanNS] = sliceToSet(merged)
	}
	g.NamespacePermissions = normNSPerms
	g.clusterPermSet = sliceToSet(g.ClusterPermissions)
	g.allNSPermSet = sliceToSet(g.AllNamespacePermissions)
	g.nsPermSets = normNSSets
}

func (g *ClusterGrant) ensureIndexed() {
	if g == nil || g.frozen {
		return
	}
	if g.clusterPermSet == nil || g.allNSPermSet == nil || g.nsPermSets == nil {
		g.Normalize()
	}
}

// Principal 当前请求已认证主体及合并后的多集群/多命名空间权限视图
type Principal struct {
	User                UserSummary              `json:"user"`
	IsSuperAdmin        bool                     `json:"is_super_admin"`
	PlatformPermissions []string                 `json:"platform_permissions"`
	ClusterGrants       map[string]*ClusterGrant `json:"cluster_grants"`
	Roles               []RoleBindingSummary     `json:"roles"`
	HostScopes          []HostScope              `json:"host_scopes,omitempty"`
	HostScopeGrants     []HostScopeGrant         `json:"host_scope_grants,omitempty"`
	Breakglass          bool                     `json:"breakglass"`

	AuthSource      string `json:"-"` // session | pat | breakglass | legacy
	SessionID       string `json:"-"`
	APITokenID      string `json:"-"`
	platformPermSet map[string]struct{}
	frozen          bool
}

// Freeze 归一化主体及全部集群授权并冻结为只读快照，冻结后 Normalize/ensureIndexed 为只读无操作。
func (p *Principal) Freeze() {
	if p == nil || p.frozen {
		return
	}
	p.Normalize()
	for _, cg := range p.ClusterGrants {
		if cg != nil {
			cg.frozen = true
		}
	}
	p.frozen = true
}

// Clone 深拷贝当前 Principal（不修改源主体，返回的副本 frozen=false 且索引已重建，可安全读写或序列化）。
func (p *Principal) Clone() *Principal {
	if p == nil {
		return nil
	}
	userCopy := p.User
	if p.User.LastLoginAt != nil {
		t := *p.User.LastLoginAt
		userCopy.LastLoginAt = &t
	}
	rolesCopy := make([]RoleBindingSummary, len(p.Roles))
	for i, r := range p.Roles {
		r.Namespaces = nonNilStrings(r.Namespaces)
		if r.HostScope != nil {
			hs := r.HostScope.Clone()
			r.HostScope = &hs
		}
		rolesCopy[i] = r
	}
	var hostScopesCopy []HostScope
	if len(p.HostScopes) > 0 {
		hostScopesCopy = make([]HostScope, len(p.HostScopes))
		for i, hs := range p.HostScopes {
			hostScopesCopy[i] = hs.Clone()
		}
	}
	var hostScopeGrantsCopy []HostScopeGrant
	if len(p.HostScopeGrants) > 0 {
		hostScopeGrantsCopy = make([]HostScopeGrant, len(p.HostScopeGrants))
		for i, g := range p.HostScopeGrants {
			hostScopeGrantsCopy[i] = g.Clone()
		}
	}
	grantsCopy := make(map[string]*ClusterGrant, len(p.ClusterGrants))
	for cluster, cg := range p.ClusterGrants {
		if cg == nil {
			grantsCopy[cluster] = nil
			continue
		}
		nsPermsCopy := make(map[string][]string, len(cg.NamespacePermissions))
		for ns, perms := range cg.NamespacePermissions {
			nsPermsCopy[ns] = nonNilStrings(perms)
		}
		grantsCopy[cluster] = &ClusterGrant{
			ClusterPermissions:      nonNilStrings(cg.ClusterPermissions),
			AllNamespaces:           cg.AllNamespaces,
			AllNamespacePermissions: nonNilStrings(cg.AllNamespacePermissions),
			NamespacePermissions:    nsPermsCopy,
		}
	}
	cp := &Principal{
		User:                userCopy,
		IsSuperAdmin:        p.IsSuperAdmin,
		PlatformPermissions: nonNilStrings(p.PlatformPermissions),
		ClusterGrants:       grantsCopy,
		Roles:               rolesCopy,
		HostScopes:          hostScopesCopy,
		HostScopeGrants:     hostScopeGrantsCopy,
		Breakglass:          p.Breakglass,
		AuthSource:          p.AuthSource,
		SessionID:           p.SessionID,
		APITokenID:          p.APITokenID,
	}
	cp.Normalize()
	return cp
}

// Normalize 确保 Principal 全字段切片与 Map 非 nil 并刷新权限索引
func (p *Principal) Normalize() {
	if p == nil || p.frozen {
		return
	}
	if p.User.IsSuperAdmin {
		p.IsSuperAdmin = true
	}
	p.PlatformPermissions = dedupeSortStrings(p.PlatformPermissions)
	p.platformPermSet = sliceToSet(p.PlatformPermissions)
	if p.ClusterGrants == nil {
		p.ClusterGrants = make(map[string]*ClusterGrant)
	}
	for cluster, cg := range p.ClusterGrants {
		if cg == nil {
			cg = &ClusterGrant{}
			p.ClusterGrants[cluster] = cg
		}
		cg.Normalize()
	}
	if p.Roles == nil {
		p.Roles = []RoleBindingSummary{}
	} else {
		for i := range p.Roles {
			if p.Roles[i].Namespaces == nil {
				p.Roles[i].Namespaces = []string{}
			} else {
				p.Roles[i].Namespaces = dedupeSortStrings(p.Roles[i].Namespaces)
			}
			if p.Roles[i].HostScope != nil {
				norm := p.Roles[i].HostScope.Normalize()
				if norm.IsZero() {
					p.Roles[i].HostScope = nil
				} else {
					p.Roles[i].HostScope = &norm
				}
			}
		}
	}
	if len(p.HostScopes) > 0 {
		normScopes := make([]HostScope, 0, len(p.HostScopes))
		for _, hs := range p.HostScopes {
			n := hs.Normalize()
			if !n.IsZero() {
				normScopes = append(normScopes, n)
			}
		}
		p.HostScopes = normScopes
	}
	if len(p.HostScopeGrants) > 0 {
		normGrants := make([]HostScopeGrant, 0, len(p.HostScopeGrants))
		for _, g := range p.HostScopeGrants {
			perms := dedupeSortStrings(g.Permissions)
			if len(perms) == 0 {
				continue
			}
			normGrants = append(normGrants, HostScopeGrant{
				Permissions: perms,
				HostScope:   g.HostScope.Normalize(),
			})
		}
		p.HostScopeGrants = normGrants
	}
}

func (p *Principal) ensureIndexed() {
	if p == nil || p.frozen {
		return
	}
	if p.platformPermSet == nil {
		p.Normalize()
	}
}

// HasPlatformPerm 检查主体是否拥有指定平台级权限
func (p *Principal) HasPlatformPerm(perm string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	return setHasPerm(p.platformPermSet, perm)
}

// HasAnyAgentChatPerm 判断主体是否在平台、任意集群或任意命名空间具备 agent.chat 权限。
func (p *Principal) HasAnyAgentChatPerm() bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	if setHasPerm(p.platformPermSet, "agent.chat") {
		return true
	}
	for _, cg := range p.ClusterGrants {
		if cg == nil {
			continue
		}
		cg.ensureIndexed()
		if clusterGrantSatisfiesPerm(cg, "agent.chat") {
			return true
		}
	}
	return false
}

// HasAgentChatInCluster 判断主体是否具备平台级 agent.chat 或在指定集群（集群级或任一命名空间级）具备 agent.chat。
func (p *Principal) HasAgentChatInCluster(cluster string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	if setHasPerm(p.platformPermSet, "agent.chat") {
		return true
	}
	for _, key := range candidateClusterKeys(cluster) {
		if cg := p.ClusterGrants[key]; cg != nil {
			cg.ensureIndexed()
			if clusterGrantSatisfiesPerm(cg, "agent.chat") {
				return true
			}
		}
	}
	return false
}

// HasHostExecReadonly 判断主体是否具备主机只读诊断执行权限（host.exec.readonly / host.exec.operate / host.ssh.exec 均满足）。
func (p *Principal) HasHostExecReadonly() bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	return p.HasPlatformPerm("host.exec.readonly") ||
		p.HasPlatformPerm("host.exec.operate") ||
		p.HasPlatformPerm("host.ssh.exec")
}

// HasHostExecOperate 判断主体是否具备主机受控运维执行权限（host.exec.operate / host.ssh.exec 均满足）。
func (p *Principal) HasHostExecOperate() bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	return p.HasPlatformPerm("host.exec.operate") ||
		p.HasPlatformPerm("host.ssh.exec")
}

// HasClusterPerm 检查主体在指定集群是否拥有指定集群级权限
func (p *Principal) HasClusterPerm(cluster, perm string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	for _, key := range candidateClusterKeys(cluster) {
		if cg := p.ClusterGrants[key]; cg != nil {
			cg.ensureIndexed()
			if setHasPerm(cg.clusterPermSet, perm) {
				return true
			}
		}
	}
	return false
}

// HasNamespacePerm 检查主体在指定集群与命名空间是否拥有指定命名空间级权限
func (p *Principal) HasNamespacePerm(cluster, ns, perm string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	cleanNS := strings.TrimSpace(ns)
	for _, key := range candidateClusterKeys(cluster) {
		cg := p.ClusterGrants[key]
		if cg == nil {
			continue
		}
		cg.ensureIndexed()
		if cg.AllNamespaces && setHasPerm(cg.allNSPermSet, perm) {
			return true
		}
		if cleanNS != "" {
			if nsSet, ok := cg.nsPermSets[cleanNS]; ok && setHasPerm(nsSet, perm) {
				return true
			}
		}
	}
	return false
}

// AllClustersAllowed 判断是否全集群放行（超级管理员或 Break-glass）
func (p *Principal) AllClustersAllowed() bool {
	return p != nil && (p.IsSuperAdmin || p.Breakglass)
}

// AllowedClusters 返回在指定权限（空串表示任意权限）下显式授权的集群名列表（非 nil 切片，已排序）。
// 调用方对 IsSuperAdmin / Breakglass 应先通过 AllClustersAllowed() 放行全集群。
func (p *Principal) AllowedClusters(perm string) []string {
	if p == nil {
		return []string{}
	}
	p.ensureIndexed()
	perm = strings.TrimSpace(perm)
	out := make([]string, 0, len(p.ClusterGrants))
	for cluster, cg := range p.ClusterGrants {
		if cg == nil {
			continue
		}
		cg.ensureIndexed()
		if clusterGrantSatisfiesPerm(cg, perm) {
			out = append(out, cluster)
		}
	}
	sort.Strings(out)
	return out
}

// AllNamespacesAllowed 判断主体在指定集群下是否拥有全命名空间范围内的指定权限（空串表示任意命名空间权限）
func (p *Principal) AllNamespacesAllowed(cluster, perm string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	perm = strings.TrimSpace(perm)
	for _, key := range candidateClusterKeys(cluster) {
		cg := p.ClusterGrants[key]
		if cg == nil || !cg.AllNamespaces {
			continue
		}
		cg.ensureIndexed()
		if perm == "" {
			if len(cg.AllNamespacePermissions) > 0 || len(cg.ClusterPermissions) > 0 {
				return true
			}
			continue
		}
		if setHasPerm(cg.allNSPermSet, perm) {
			return true
		}
	}
	return false
}

// AllowedNamespaces 返回主体在指定集群和权限（空串表示任意）下显式授权的命名空间列表（非 nil 切片，已排序）。
// 若 AllNamespacesAllowed(cluster, perm) 为 true，则无需逐命名空间过滤。
func (p *Principal) AllowedNamespaces(cluster, perm string) []string {
	if p == nil {
		return []string{}
	}
	p.ensureIndexed()
	perm = strings.TrimSpace(perm)
	seen := make(map[string]struct{})
	for _, key := range candidateClusterKeys(cluster) {
		cg := p.ClusterGrants[key]
		if cg == nil {
			continue
		}
		cg.ensureIndexed()
		for ns, nsSet := range cg.nsPermSets {
			if perm == "" {
				if len(nsSet) > 0 {
					seen[ns] = struct{}{}
				}
				continue
			}
			if setHasPerm(nsSet, perm) {
				seen[ns] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for ns := range seen {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// IsClusterScopedOrSuper 判断主体是否为超管/Break-glass 或拥有指定集群的集群级（或全命名空间）授权；
// 当 cluster 为空时，只要在任意集群具备集群级或全命名空间授权即返回 true。
func (p *Principal) IsClusterScopedOrSuper(cluster string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	p.ensureIndexed()
	target := strings.TrimSpace(cluster)
	if target == "" {
		for _, cg := range p.ClusterGrants {
			if cg != nil && (len(cg.ClusterPermissions) > 0 || cg.AllNamespaces) {
				return true
			}
		}
		return false
	}
	for _, key := range candidateClusterKeys(target) {
		if cg := p.ClusterGrants[key]; cg != nil && (len(cg.ClusterPermissions) > 0 || cg.AllNamespaces) {
			return true
		}
	}
	return false
}

// CompatRole 将 RBAC 多权限主体映射为兼容旧接口/前端的 "admin" 或 "readonly"
func (p *Principal) CompatRole() string {
	if p == nil {
		return CompatRoleReadonly
	}
	if p.IsSuperAdmin || p.Breakglass {
		return CompatRoleAdmin
	}
	p.ensureIndexed()
	for _, perm := range p.PlatformPermissions {
		if isWritePerm(perm) {
			return CompatRoleAdmin
		}
	}
	for _, cg := range p.ClusterGrants {
		if cg == nil {
			continue
		}
		for _, perm := range cg.ClusterPermissions {
			if isWritePerm(perm) {
				return CompatRoleAdmin
			}
		}
		for _, perm := range cg.AllNamespacePermissions {
			if isWritePerm(perm) {
				return CompatRoleAdmin
			}
		}
		for _, perms := range cg.NamespacePermissions {
			for _, perm := range perms {
				if isWritePerm(perm) {
					return CompatRoleAdmin
				}
			}
		}
	}
	return CompatRoleReadonly
}

func isWritePerm(perm string) bool {
	p := strings.TrimSpace(perm)
	if p == "" {
		return false
	}
	// 纯只读语义但无 .read/.view 后缀的权限显式返回 false，避免静态 ReadonlyToken 与 viewer 角色被误判为可写
	switch p {
	case "agent.chat", "host.exec.readonly":
		return false
	// 高危/敏感读取同样不允许降级为只读角色（与 middle.readonlyDeniedGET 对齐）
	case "secret.value.read", "host.sftp.read", "oom.download", "pod.exec", "host.ssh.exec", "apply.yaml", "alert.remediate.approve", "agent.shell.exec", "host.exec.operate":
		return true
	}
	if p == "*" {
		return true
	}
	// 纯只读后缀统一映射为 readonly，其余写/执行/管理权限映射为 admin
	for _, roSuffix := range []string{".read", ".view", ".list", ".query"} {
		if strings.HasSuffix(p, roSuffix) {
			return false
		}
	}
	return true
}

func clusterGrantSatisfiesPerm(cg *ClusterGrant, perm string) bool {
	if perm == "" {
		return len(cg.ClusterPermissions) > 0 || cg.AllNamespaces || len(cg.NamespacePermissions) > 0
	}
	if setHasPerm(cg.clusterPermSet, perm) {
		return true
	}
	if cg.AllNamespaces && setHasPerm(cg.allNSPermSet, perm) {
		return true
	}
	for _, nsSet := range cg.nsPermSets {
		if setHasPerm(nsSet, perm) {
			return true
		}
	}
	return false
}

func candidateClusterKeys(cluster string) []string {
	c := strings.TrimSpace(cluster)
	if c == "" {
		return []string{"*"}
	}
	if c == "*" {
		return []string{"*"}
	}
	return []string{c, "*"}
}

func setHasPerm(set map[string]struct{}, perm string) bool {
	if len(set) == 0 {
		return false
	}
	if _, ok := set["*"]; ok {
		return true
	}
	_, ok := set[strings.TrimSpace(perm)]
	return ok
}

func sliceToSet(items []string) map[string]struct{} {
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		if s := strings.TrimSpace(item); s != "" {
			set[s] = struct{}{}
		}
	}
	return set
}

func dedupeSortStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
