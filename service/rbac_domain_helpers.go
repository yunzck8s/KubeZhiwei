package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	syaml "sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

var (
	// ErrApplyForbidden 表示当前主体无权执行 Batch Apply 中的部分或全部资源。
	ErrApplyForbidden = errors.New("当前用户无权应用目标命名空间或集群级资源")
	// ErrLogExplorerForbidden 表示当前主体无权查询指定命名空间或中间件日志。
	ErrLogExplorerForbidden = errors.New("当前用户无权查询所请求的命名空间或日志源")
	// ErrOverviewForbidden 表示当前主体在目标集群无任何概览访问授权。
	ErrOverviewForbidden = errors.New("当前用户无权访问该集群的概览信息")
)

const rbacEmptyClusterSentinel = "__default_cluster__"

// knownClusterScopedGVKs 兜底记录常见集群级 GVK，用于在无法获取 RESTMapper 时判定作用域。
var knownClusterScopedGVKs = map[string]bool{
	"/Namespace":                            true,
	"/Node":                                 true,
	"/PersistentVolume":                     true,
	"/ComponentStatus":                      true,
	"rbac.authorization.k8s.io/ClusterRole": true,
	"rbac.authorization.k8s.io/ClusterRoleBinding":                  true,
	"apiextensions.k8s.io/CustomResourceDefinition":                 true,
	"admissionregistration.k8s.io/MutatingWebhookConfiguration":     true,
	"admissionregistration.k8s.io/ValidatingWebhookConfiguration":   true,
	"admissionregistration.k8s.io/ValidatingAdmissionPolicy":        true,
	"admissionregistration.k8s.io/ValidatingAdmissionPolicyBinding": true,
	"apiregistration.k8s.io/APIService":                             true,
	"storage.k8s.io/StorageClass":                                   true,
	"storage.k8s.io/CSIDriver":                                      true,
	"storage.k8s.io/CSINode":                                        true,
	"storage.k8s.io/VolumeAttachment":                               true,
	"scheduling.k8s.io/PriorityClass":                               true,
	"networking.k8s.io/IngressClass":                                true,
	"node.k8s.io/RuntimeClass":                                      true,
	"certificates.k8s.io/CertificateSigningRequest":                 true,
	"flowcontrol.apiserver.k8s.io/FlowSchema":                       true,
	"flowcontrol.apiserver.k8s.io/PriorityLevelConfiguration":       true,
	"cert-manager.io/ClusterIssuer":                                 true,
	"external-secrets.io/ClusterSecretStore":                        true,
	"kyverno.io/ClusterPolicy":                                      true,
}

func isKnownClusterScopedGVK(gvk schema.GroupVersionKind) bool {
	return knownClusterScopedGVKs[gvk.Group+"/"+gvk.Kind]
}

// NormalizeClusterForRBAC 将请求中的集群标识归一化为 RBAC 判定键；
// 若 DefaultCluster 未初始化且仅存在单个已注册集群，则返回该唯一集群名。
func NormalizeClusterForRBAC(cluster string) string {
	trimmed := strings.TrimSpace(cluster)
	norm := K8s.Normalize(trimmed)
	if norm == "" && trimmed == "" {
		if len(K8s.ClientMap) == 1 {
			for k := range K8s.ClientMap {
				return k
			}
		}
		if len(K8s.KubeConfMap) == 1 {
			for k := range K8s.KubeConfMap {
				return k
			}
		}
	}
	return norm
}

// resolvePrincipalClusterView 处理空集群名默认映射，确保 ClusterGrants[""] 能复用 store.Principal 原生判定。
func resolvePrincipalClusterView(p *store.Principal, cluster string) (*store.Principal, string) {
	norm := NormalizeClusterForRBAC(cluster)
	if p == nil || p.IsSuperAdmin {
		return p, norm
	}
	defaultNorm := NormalizeClusterForRBAC("")
	targetKey := norm
	if targetKey == "" {
		targetKey = rbacEmptyClusterSentinel
	}
	if gEmpty := p.ClusterGrants[""]; gEmpty != nil && norm == defaultNorm {
		if _, exists := p.ClusterGrants[targetKey]; !exists {
			cloned := *p
			grants := make(map[string]*store.ClusterGrant, len(p.ClusterGrants)+1)
			for k, v := range p.ClusterGrants {
				grants[k] = v
			}
			grants[targetKey] = gEmpty
			cloned.ClusterGrants = grants
			return &cloned, targetKey
		}
	}
	return p, targetKey
}

func grantHasAnyPerm(g *store.ClusterGrant) bool {
	if g == nil {
		return false
	}
	if len(g.ClusterPermissions) > 0 || len(g.AllNamespacePermissions) > 0 {
		return true
	}
	for _, perms := range g.NamespacePermissions {
		if len(perms) > 0 {
			return true
		}
	}
	return false
}

// PrincipalHasClusterPerm 判断主体在指定集群是否拥有目标集群级权限；p == nil 时兼容放行。
func PrincipalHasClusterPerm(p *store.Principal, cluster, perm string) bool {
	if p == nil {
		return true
	}
	view, key := resolvePrincipalClusterView(p, cluster)
	return view.HasClusterPerm(key, perm)
}

// PrincipalHasNamespacePerm 判断主体在指定集群与命名空间是否拥有目标权限；p == nil 时兼容放行。
func PrincipalHasNamespacePerm(p *store.Principal, cluster, ns, perm string) bool {
	if p == nil {
		return true
	}
	view, key := resolvePrincipalClusterView(p, cluster)
	return view.HasNamespacePerm(key, strings.TrimSpace(ns), perm)
}

// PrincipalAllNamespacesAllowed 判断主体是否在目标集群对指定权限覆盖全命名空间；p == nil 时兼容放行。
func PrincipalAllNamespacesAllowed(p *store.Principal, cluster, perm string) bool {
	if p == nil {
		return true
	}
	view, key := resolvePrincipalClusterView(p, cluster)
	return view.AllNamespacesAllowed(key, perm)
}

// PrincipalAllowedNamespaces 返回主体在目标集群拥有指定权限（为空表示任意权限）的命名空间列表。
func PrincipalAllowedNamespaces(p *store.Principal, cluster, perm string) []string {
	if p == nil {
		return nil
	}
	view, key := resolvePrincipalClusterView(p, cluster)
	out := view.AllowedNamespaces(key, perm)
	sort.Strings(out)
	return out
}

// PrincipalAllowedNamespacesAnyPerm 返回主体在目标集群持有任一候选权限的去重有序命名空间列表。
func PrincipalAllowedNamespacesAnyPerm(p *store.Principal, cluster string, perms ...string) []string {
	if p == nil || len(perms) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, perm := range perms {
		for _, ns := range PrincipalAllowedNamespaces(p, cluster, perm) {
			if _, ok := seen[ns]; ok {
				continue
			}
			seen[ns] = struct{}{}
			out = append(out, ns)
		}
	}
	sort.Strings(out)
	return out
}

// PrincipalHasAnyClusterGrant 判断主体是否在指定集群拥有任意集群或命名空间授权。
func PrincipalHasAnyClusterGrant(p *store.Principal, cluster string) bool {
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	view, key := resolvePrincipalClusterView(p, cluster)
	if grantHasAnyPerm(view.ClusterGrants["*"]) {
		return true
	}
	if grantHasAnyPerm(view.ClusterGrants[key]) {
		return true
	}
	return len(view.AllowedNamespaces(key, "")) > 0
}

// FilterClustersForPrincipal 按主体授权过滤集群列表，并保留 "" / "*" 对默认集群的授权映射。
func FilterClustersForPrincipal(clusters []string, p *store.Principal) []string {
	if p == nil || p.AllClustersAllowed() {
		out := make([]string, len(clusters))
		copy(out, clusters)
		return out
	}
	out := make([]string, 0, len(clusters))
	for _, cl := range clusters {
		if PrincipalHasAnyClusterGrant(p, cl) {
			out = append(out, cl)
		}
	}
	return out
}

// ---------- Batch YAML Apply 整批预解析鉴权 ----------

// parseApplyDocsStrict 预解析全部 --- YAML 文档；任一非空文档解析失败则整批拒绝，避免绕过 RBAC。
func parseApplyDocsStrict(yamlText string) ([]*unstructured.Unstructured, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(yamlText)))
	docs := make([]*unstructured.Unstructured, 0)
	for {
		raw, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 YAML 文档失败: %w", err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		jsonBytes, err := syaml.YAMLToJSON(trimmed)
		if err != nil {
			return nil, fmt.Errorf("YAML 转 JSON 失败: %w", err)
		}
		if string(bytes.TrimSpace(jsonBytes)) == "null" {
			continue
		}
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(jsonBytes); err != nil {
			return nil, fmt.Errorf("解析资源对象失败: %w", err)
		}
		docs = append(docs, obj)
	}
	return docs, nil
}

func isApplyDocClusterScoped(obj *unstructured.Unstructured, mapper meta.RESTMapper) bool {
	if obj == nil {
		return false
	}
	gvk := obj.GroupVersionKind()
	if mapper != nil && gvk.Kind != "" {
		if mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err == nil {
			return mapping.Scope.Name() == meta.RESTScopeNameRoot
		}
	}
	return isKnownClusterScopedGVK(gvk)
}

// AuthorizeApplyDocs 对预先解析出的全部 YAML 文档逐一校验写权限；任一文档未授权即返回 ErrApplyForbidden。
func AuthorizeApplyDocs(cluster string, docs []*unstructured.Unstructured, mapper meta.RESTMapper, defaultNS string, p *store.Principal) error {
	if p == nil {
		return nil
	}
	fallbackNS := strings.TrimSpace(defaultNS)
	if fallbackNS == "" {
		fallbackNS = "default"
	}
	for idx, obj := range docs {
		if obj == nil {
			continue
		}
		if isApplyDocClusterScoped(obj, mapper) {
			allowed := PrincipalHasClusterPerm(p, cluster, "cluster.crd.write") ||
				PrincipalHasClusterPerm(p, cluster, "cluster.node.write")
			if !allowed {
				return fmt.Errorf("%w: 第 %d 个集群级资源 (%s/%s) 需要 cluster.crd.write 或 cluster.node.write 权限",
					ErrApplyForbidden, idx+1, obj.GetKind(), obj.GetName())
			}
			continue
		}
		targetNS := strings.TrimSpace(obj.GetNamespace())
		if targetNS == "" {
			targetNS = fallbackNS
		}
		if !PrincipalHasNamespacePerm(p, cluster, targetNS, "apply.yaml") {
			return fmt.Errorf("%w: 第 %d 个资源 (%s/%s) 目标命名空间 %s 需要 apply.yaml 权限",
				ErrApplyForbidden, idx+1, obj.GetKind(), obj.GetName(), targetNS)
		}
	}
	return nil
}

// ApplyYamlWithAuth 在执行任意 K8s 写入前整批预解析所有 YAML 文档并完成 RBAC 校验。
func (s *applyService) ApplyYamlWithAuth(cluster, yamlText, defaultNS, clientIP string, p *store.Principal) ([]ApplyResult, error) {
	if p == nil {
		return s.ApplyYaml(cluster, yamlText, defaultNS, clientIP)
	}
	docs, err := parseApplyDocsStrict(yamlText)
	if err != nil {
		return nil, err
	}
	// 先用离线已知集群级 GVK 判定预检，确保未初始化集群配置的单测环境下也能准确返回 403。
	if err := AuthorizeApplyDocs(cluster, docs, nil, defaultNS, p); err != nil {
		return nil, err
	}
	dyn, mapper, err := s.newApplyClients(cluster)
	if err != nil {
		return nil, err
	}
	// 再使用集群实时 RESTMapper 校对自定义资源作用域，全部通过后才应用首条文档。
	if err := AuthorizeApplyDocs(cluster, docs, mapper, defaultNS, p); err != nil {
		return nil, err
	}
	fallbackNS := strings.TrimSpace(defaultNS)
	if fallbackNS == "" {
		fallbackNS = "default"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.ApplyDocs(ctx, dyn, mapper, cluster, clientIP, yamlText, fallbackNS), nil
}

// ---------- CRD 作用域与命名空间 RBAC ----------

func hasAnyCRDReadAccess(p *store.Principal, cluster string) bool {
	if p == nil {
		return true
	}
	if PrincipalHasClusterPerm(p, cluster, "cluster.crd.read") {
		return true
	}
	return PrincipalAllNamespacesAllowed(p, cluster, "cluster.crd.read") ||
		PrincipalAllNamespacesAllowed(p, cluster, "apply.yaml") ||
		len(PrincipalAllowedNamespacesAnyPerm(p, cluster, "cluster.crd.read", "apply.yaml")) > 0
}

func hasAnyCRDWriteAccess(p *store.Principal, cluster string) bool {
	if p == nil {
		return true
	}
	if PrincipalHasClusterPerm(p, cluster, "cluster.crd.write") {
		return true
	}
	return PrincipalAllNamespacesAllowed(p, cluster, "cluster.crd.write") ||
		PrincipalAllNamespacesAllowed(p, cluster, "apply.yaml") ||
		len(PrincipalAllowedNamespacesAnyPerm(p, cluster, "cluster.crd.write", "apply.yaml")) > 0
}

func canAccessCRDByScope(p *store.Principal, cluster, scope, namespace string, write bool) bool {
	if p == nil {
		return true
	}
	clusterPerm := "cluster.crd.read"
	nsPerms := []string{"cluster.crd.read", "apply.yaml"}
	if write {
		clusterPerm = "cluster.crd.write"
		nsPerms = []string{"cluster.crd.write", "apply.yaml"}
	}
	if scope == "Cluster" {
		return PrincipalHasClusterPerm(p, cluster, clusterPerm)
	}
	if PrincipalHasClusterPerm(p, cluster, clusterPerm) {
		return true
	}
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		return false
	}
	for _, perm := range nsPerms {
		if PrincipalHasNamespacePerm(p, cluster, ns, perm) {
			return true
		}
	}
	return false
}

// ListCRDsWithAuth 按主体 CRD/命名空间权限返回 CRD 列表；无集群级 cluster.crd.read 时仅保留 Namespaced CRD。
func (s *crdService) ListCRDsWithAuth(cluster, namespace string, p *store.Principal) ([]CRDSummary, error) {
	if p == nil {
		return s.ListCRDs(cluster, namespace)
	}
	if !hasAnyCRDReadAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.read 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, false) {
		return nil, fmt.Errorf("%w: 无权查看命名空间 %s 的 CRD 列表", ErrCRDForbidden, ns)
	}
	items, err := s.ListCRDs(cluster, namespace)
	if err != nil {
		return nil, err
	}
	if PrincipalHasClusterPerm(p, cluster, "cluster.crd.read") {
		return items, nil
	}
	allNS := PrincipalAllNamespacesAllowed(p, cluster, "cluster.crd.read") ||
		PrincipalAllNamespacesAllowed(p, cluster, "apply.yaml")
	filtered := make([]CRDSummary, 0, len(items))
	for _, item := range items {
		if item.Scope != "Namespaced" {
			continue
		}
		// 无集群级 cluster.crd.read 且未指定具体命名空间时，禁止泄漏跨未授权命名空间的全集群 InstanceCount。
		if ns == "" && !allNS {
			item.InstanceCount = 0
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// GetCRDDetailWithAuth 校验 CRD 作用域后返回详情。
func (s *crdService) GetCRDDetailWithAuth(cluster, crdName string, p *store.Principal) (*CRDDetail, error) {
	if p == nil {
		return s.GetCRDDetail(cluster, crdName)
	}
	if !hasAnyCRDReadAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.read 或 apply.yaml 权限", ErrCRDForbidden)
	}
	detail, err := s.GetCRDDetail(cluster, crdName)
	if err != nil {
		return nil, err
	}
	if detail.Scope == "Cluster" && !PrincipalHasClusterPerm(p, cluster, "cluster.crd.read") {
		return nil, fmt.Errorf("%w: 查看集群级 CRD 详情需要 cluster.crd.read 权限", ErrCRDForbidden)
	}
	return detail, nil
}

// ListCRItemsWithAuth 基于 CRD 作用域与命名空间授权查询并精准分页 CR 实例。
func (s *crdService) ListCRItemsWithAuth(
	cluster, crdName, namespace, keyword, statusFilter string,
	page, limit int,
	p *store.Principal,
) (*CRItemListResp, error) {
	if p == nil {
		return s.ListCRItems(cluster, crdName, namespace, keyword, statusFilter, page, limit)
	}
	if !hasAnyCRDReadAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.read 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, false) {
		return nil, fmt.Errorf("%w: 无权查看命名空间 %s 下的自定义资源", ErrCRDForbidden, ns)
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	if parsed.Summary.Scope == "Cluster" {
		if !PrincipalHasClusterPerm(p, cluster, "cluster.crd.read") {
			return nil, fmt.Errorf("%w: 查看集群级自定义资源需要 cluster.crd.read 权限", ErrCRDForbidden)
		}
		return s.listCRItemsWithClient(ctx, dyn, crdName, "", keyword, statusFilter, page, limit)
	}
	if ns != "" || PrincipalHasClusterPerm(p, cluster, "cluster.crd.read") ||
		PrincipalAllNamespacesAllowed(p, cluster, "cluster.crd.read") ||
		PrincipalAllNamespacesAllowed(p, cluster, "apply.yaml") {
		return s.listCRItemsWithClient(ctx, dyn, crdName, ns, keyword, statusFilter, page, limit)
	}
	allowed := PrincipalAllowedNamespacesAnyPerm(p, cluster, "cluster.crd.read", "apply.yaml")
	if len(allowed) == 0 {
		return nil, fmt.Errorf("%w: 缺少可访问命名空间下的自定义资源权限", ErrCRDForbidden)
	}
	if len(allowed) == 1 {
		return s.listCRItemsWithClient(ctx, dyn, crdName, allowed[0], keyword, statusFilter, page, limit)
	}
	return s.listCRItemsAcrossAllowedNamespaces(ctx, dyn, parsed.Summary, crdName, allowed, keyword, statusFilter, page, limit)
}

func (s *crdService) listCRItemsAcrossAllowedNamespaces(
	ctx context.Context,
	dyn dynamic.Interface,
	summary CRDSummary,
	crdName string,
	allowed []string,
	keyword, statusFilter string,
	page, limit int,
) (*CRItemListResp, error) {
	allItems := make([]CRItemSummary, 0)
	var counts CRStatusCounts
	for _, ns := range allowed {
		sub, err := s.listCRItemsWithClient(ctx, dyn, crdName, ns, keyword, statusFilter, 1, 100000)
		if err != nil {
			return nil, err
		}
		allItems = append(allItems, sub.Items...)
		counts.All += sub.StatusCounts.All
		counts.Ok += sub.StatusCounts.Ok
		counts.Warn += sub.StatusCounts.Warn
		counts.Err += sub.StatusCounts.Err
		counts.Other += sub.StatusCounts.Other
	}
	sort.Slice(allItems, func(i, j int) bool {
		if allItems[i].CreationTimestamp != allItems[j].CreationTimestamp {
			return allItems[i].CreationTimestamp > allItems[j].CreationTimestamp
		}
		if allItems[i].Namespace != allItems[j].Namespace {
			return allItems[i].Namespace < allItems[j].Namespace
		}
		return allItems[i].Name < allItems[j].Name
	})
	total := len(allItems)
	paged := sliceCRItemsPage(allItems, page, limit)
	return &CRItemListResp{
		CRD:          summary,
		Items:        paged,
		Total:        total,
		StatusCounts: counts,
	}, nil
}

func sliceCRItemsPage(items []CRItemSummary, page, limit int) []CRItemSummary {
	if limit <= 0 {
		if items == nil {
			return make([]CRItemSummary, 0)
		}
		return items
	}
	if page <= 0 {
		page = 1
	}
	start := (page - 1) * limit
	if start >= len(items) {
		return make([]CRItemSummary, 0)
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	out := make([]CRItemSummary, end-start)
	copy(out, items[start:end])
	return out
}

// GetCRItemDetailWithAuth 校验 CRD 作用域后返回 CR 实例详情（由调用方按 secret.value.read 决定脱敏）。
func (s *crdService) GetCRItemDetailWithAuth(cluster, crdName, namespace, name string, p *store.Principal) (*CRItemDetail, error) {
	if p == nil {
		return s.GetCRItemDetail(cluster, crdName, namespace, name)
	}
	if !hasAnyCRDReadAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.read 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, false) {
		return nil, fmt.Errorf("%w: 无权读取命名空间 %s 的自定义资源详情", ErrCRDForbidden, ns)
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	if !canAccessCRDByScope(p, cluster, parsed.Summary.Scope, ns, false) {
		return nil, fmt.Errorf("%w: 无权查看该作用域下的自定义资源详情", ErrCRDForbidden)
	}
	return s.getCRItemDetailWithClient(ctx, dyn, crdName, ns, name)
}

// CreateCRItemWithAuth 在创建 CR 前预解析 YAML 命名空间与 CRD 作用域并校验写权限。
func (s *crdService) CreateCRItemWithAuth(cluster, crdName, defaultNS, yamlText string, p *store.Principal) (*CRItemSummary, error) {
	if p == nil {
		return s.CreateCRItem(cluster, crdName, defaultNS, yamlText)
	}
	if !hasAnyCRDWriteAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.write 或 apply.yaml 权限", ErrCRDForbidden)
	}
	obj, err := parseSingleYAMLUnstructured(yamlText)
	if err != nil {
		return nil, err
	}
	targetNS := strings.TrimSpace(obj.GetNamespace())
	if targetNS == "" {
		targetNS = strings.TrimSpace(defaultNS)
	}
	if targetNS != "" && !canAccessCRDByScope(p, cluster, "Namespaced", targetNS, true) {
		return nil, fmt.Errorf("%w: 无权在命名空间 %s 创建自定义资源", ErrCRDForbidden, targetNS)
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	if !canAccessCRDByScope(p, cluster, parsed.Summary.Scope, targetNS, true) {
		return nil, fmt.Errorf("%w: 无权创建该作用域下的自定义资源", ErrCRDForbidden)
	}
	return s.createCRItemWithClient(ctx, dyn, crdName, defaultNS, yamlText)
}

// UpdateCRItemWithAuth 校验 CRD 作用域及 YAML 目标命名空间后执行更新。
func (s *crdService) UpdateCRItemWithAuth(
	cluster, crdName, namespace, name, yamlText string,
	baseGeneration int64,
	baseResourceVersion string,
	p *store.Principal,
) (*CRItemSummary, error) {
	if p == nil {
		return s.UpdateCRItem(cluster, crdName, namespace, name, yamlText, baseGeneration, baseResourceVersion)
	}
	if !hasAnyCRDWriteAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.write 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, true) {
		return nil, fmt.Errorf("%w: 无权更新命名空间 %s 下的自定义资源", ErrCRDForbidden, ns)
	}
	if obj, parseErr := parseSingleYAMLUnstructured(yamlText); parseErr == nil {
		yamlNS := strings.TrimSpace(obj.GetNamespace())
		if yamlNS != "" && !canAccessCRDByScope(p, cluster, "Namespaced", yamlNS, true) {
			return nil, fmt.Errorf("%w: YAML 目标命名空间 %s 未授权", ErrCRDForbidden, yamlNS)
		}
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	if !canAccessCRDByScope(p, cluster, parsed.Summary.Scope, ns, true) {
		return nil, fmt.Errorf("%w: 无权更新该作用域下的自定义资源", ErrCRDForbidden)
	}
	return s.updateCRItemWithClient(ctx, dyn, crdName, namespace, name, yamlText, baseGeneration, baseResourceVersion)
}

// UpdateCRItemMetadataWithAuth 校验 CRD 作用域后更新标签/注解。
func (s *crdService) UpdateCRItemMetadataWithAuth(
	cluster, crdName, namespace, name string,
	labels, annotations map[string]string,
	p *store.Principal,
) (*CRItemSummary, error) {
	if p == nil {
		return s.UpdateCRItemMetadata(cluster, crdName, namespace, name, labels, annotations)
	}
	if !hasAnyCRDWriteAccess(p, cluster) {
		return nil, fmt.Errorf("%w: 缺少 cluster.crd.write 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, true) {
		return nil, fmt.Errorf("%w: 无权修改命名空间 %s 下的自定义资源元数据", ErrCRDForbidden, ns)
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	if !canAccessCRDByScope(p, cluster, parsed.Summary.Scope, ns, true) {
		return nil, fmt.Errorf("%w: 无权修改该作用域下的自定义资源元数据", ErrCRDForbidden)
	}
	return s.updateCRItemMetadataWithClient(ctx, dyn, crdName, namespace, name, labels, annotations)
}

// DeleteCRItemWithAuth 校验 CRD 作用域后删除自定义资源实例。
func (s *crdService) DeleteCRItemWithAuth(cluster, crdName, namespace, name string, p *store.Principal) error {
	if p == nil {
		return s.DeleteCRItem(cluster, crdName, namespace, name)
	}
	if !hasAnyCRDWriteAccess(p, cluster) {
		return fmt.Errorf("%w: 缺少 cluster.crd.write 或 apply.yaml 权限", ErrCRDForbidden)
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" && !canAccessCRDByScope(p, cluster, "Namespaced", ns, true) {
		return fmt.Errorf("%w: 无权删除命名空间 %s 下的自定义资源", ErrCRDForbidden, ns)
	}
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return err
	}
	if !canAccessCRDByScope(p, cluster, parsed.Summary.Scope, ns, true) {
		return fmt.Errorf("%w: 无权删除该作用域下的自定义资源", ErrCRDForbidden)
	}
	return s.deleteCRItemWithClient(ctx, dyn, crdName, namespace, name)
}

// ---------- Agent Session Owner 校验与绑定 ----------

// SetOwnerUserIDIfEmpty 在人工会话尚无归属用户时写入 OwnerUserID 并持久化（系统会话严禁认领）。
func (s *AgentSessionStore) SetOwnerUserIDIfEmpty(id, userID string) {
	if s == nil {
		return
	}
	trimmedID := strings.TrimSpace(id)
	trimmedUser := strings.TrimSpace(userID)
	if trimmedID == "" || trimmedUser == "" {
		return
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if rec, err := rt.Agent.GetSession(ctx, trimmedID); err == nil && rec != nil && IsSystemSession(sessionFromRecord(rec)) {
			cancel()
			return
		}
		_ = rt.Agent.UpdateSessionOwnerIfEmpty(ctx, trimmedID, trimmedUser)
		cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[trimmedID]
	if !ok || sess == nil || IsSystemSession(sess) {
		return
	}
	if strings.TrimSpace(sess.OwnerUserID) != "" {
		return
	}
	sess.OwnerUserID = trimmedUser
	_ = s.saveLocked()
}

// CanPrincipalAccessSession 判断当前主体是否有权读取指定会话（委托至 CanPrincipalReadSession 实施系统来源与归属隔离）。
func CanPrincipalAccessSession(sess *AgentSession, p *store.Principal) bool {
	return CanPrincipalReadSession(sess, p)
}

// FilterAgentSessionsForPrincipal 按归属权限过滤会话列表，保持非 nil 切片契约。
func FilterAgentSessionsForPrincipal(items []*AgentSession, p *store.Principal) []*AgentSession {
	if p == nil {
		if items == nil {
			return make([]*AgentSession, 0)
		}
		return items
	}
	out := make([]*AgentSession, 0, len(items))
	for _, sess := range items {
		if CanPrincipalReadSession(sess, p) {
			out = append(out, sess)
		}
	}
	return out
}

// AssignChatTurnOwnerFromResolvedEvent 解析 Turn resolved 事件中的 session_id 并补全 OwnerUserID。
func AssignChatTurnOwnerFromResolvedEvent(sessions *AgentSessionStore, ev TurnEvent, userID string) string {
	if sessions == nil || ev.Event != "resolved" || strings.TrimSpace(userID) == "" {
		return ""
	}
	var payload struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		return ""
	}
	if sid := strings.TrimSpace(payload.SessionID); sid != "" {
		sessions.SetOwnerUserIDIfEmpty(sid, userID)
		return sid
	}
	return ""
}

// EnsureChatTurnOwner 在新建或续聊 Turn 启动后监听 resolved 事件并回填会话 OwnerUserID。
func EnsureChatTurnOwner(turn *LiveTurn, sessions *AgentSessionStore, userID string) {
	if turn == nil || sessions == nil || strings.TrimSpace(userID) == "" {
		return
	}
	backlog, ch, unsub := turn.Subscribe()
	for _, ev := range backlog {
		if AssignChatTurnOwnerFromResolvedEvent(sessions, ev, userID) != "" {
			unsub()
			return
		}
	}
	if turn.Done() {
		unsub()
		return
	}
	go func() {
		defer unsub()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for {
			select {
			case ev, ok := <-ch:
				if !ok {
					return
				}
				if AssignChatTurnOwnerFromResolvedEvent(sessions, ev, userID) != "" {
					return
				}
			case <-timer.C:
				return
			}
		}
	}()
}

// unused metav1 guard kept for future namespace checks
var _ = metav1.ListOptions{}

// ---------- 统一日志浏览器 DSL 命名空间与中间件源 RBAC ----------

// AuthorizeAndScopeLogDSL 校验并改写统一日志 DSL：
// 1) 无 monitor.observability.read 时显式查询中间件源直接拒绝，否则自动追加 -source:mw；
// 2) 非全命名空间授权用户若指定未授权 ns 返回 ErrLogExplorerForbidden，未指定 ns 则自动注入允许命名空间列表。
func AuthorizeAndScopeLogDSL(cluster, rawQuery string, p *store.Principal) (string, error) {
	if p == nil {
		return rawQuery, nil
	}
	parsed, err := ParseUnifiedLogDSL(rawQuery, nil, nil)
	if err != nil {
		return rawQuery, err
	}
	hasObs := PrincipalHasClusterPerm(p, cluster, "monitor.observability.read")
	if !hasObs && parsed.IncludesExplicitMiddlewareFilter() {
		return "", fmt.Errorf("%w: 查询中间件日志需要 monitor.observability.read 权限", ErrLogExplorerForbidden)
	}
	excludeMW := !hasObs && parsed.IncludesMiddleware()

	// 若仅查纯中间件源且拥有观测权限，直接放行无需强制持有 k8s log.read
	if !parsed.IncludesKubernetes() && hasObs {
		return rawQuery, nil
	}

	if PrincipalAllNamespacesAllowed(p, cluster, "log.read") {
		return BuildScopedLogDSL(rawQuery, nil, false, excludeMW), nil
	}

	allowed := PrincipalAllowedNamespaces(p, cluster, "log.read")
	if len(allowed) == 0 {
		return "", fmt.Errorf("%w: 缺少集群 %s 下的 log.read 权限", ErrLogExplorerForbidden, cluster)
	}
	requestedNS := parsed.Facets["ns"]
	if len(requestedNS) > 0 {
		for _, ns := range requestedNS {
			if !PrincipalHasNamespacePerm(p, cluster, ns, "log.read") {
				return "", fmt.Errorf("%w: 无权查询命名空间 %s 的日志", ErrLogExplorerForbidden, ns)
			}
		}
		return BuildScopedLogDSL(rawQuery, nil, false, excludeMW), nil
	}
	return BuildScopedLogDSL(rawQuery, allowed, true, excludeMW), nil
}

// ---------- 总览态势带多集群 RBAC 过滤 ----------

// SummaryForClusterAndPrincipal 按集群与主体授权返回态势带摘要：
// - 持有 cluster.read 返回全部分项；
// - 在目标集群仅持有命名空间/局部授权时，仅保留授权范围内的分项；
// - 在目标集群无任何授权时返回 ErrOverviewForbidden。
func (s *OverviewSummaryService) SummaryForClusterAndPrincipal(cluster string, p *store.Principal) (map[string]SectionEnvelope, error) {
	if s == nil {
		return nil, fmt.Errorf("总览服务未初始化")
	}
	norm := NormalizeClusterForRBAC(cluster)
	if p == nil || PrincipalHasClusterPerm(p, norm, "cluster.read") {
		return s.SummaryForCluster(norm), nil
	}
	if !PrincipalHasAnyClusterGrant(p, norm) {
		return nil, fmt.Errorf("%w: 集群 %s 缺少 cluster.read 或命名空间授权", ErrOverviewForbidden, norm)
	}
	raw := s.SummaryForCluster(norm)
	out := make(map[string]SectionEnvelope, len(raw))
	if env, ok := raw["meta"]; ok {
		out["meta"] = env
	}
	sectionAllowed := map[string]bool{
		"sla":    PrincipalHasClusterPerm(p, norm, "monitor.sla.read"),
		"alerts": PrincipalHasClusterPerm(p, norm, "alert.read") || len(PrincipalAllowedNamespaces(p, norm, "alert.read")) > 0,
		"oom":    PrincipalHasClusterPerm(p, norm, "oom.read") || len(PrincipalAllowedNamespaces(p, norm, "oom.read")) > 0,
		"backup": PrincipalHasClusterPerm(p, norm, "velero.read") || len(PrincipalAllowedNamespaces(p, norm, "velero.read")) > 0,
	}
	for name, allowed := range sectionAllowed {
		if !allowed {
			continue
		}
		if env, ok := raw[name]; ok {
			out[name] = env
		}
	}
	return out, nil
}
