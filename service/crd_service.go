package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/util/jsonpath"
	syaml "sigs.k8s.io/yaml"
)

// CRD 自定义资源（CRD / CR）发现与全生命周期管理服务。
// 所有操作强制先向集群 apiextensions.k8s.io/v1 核验目标确实是已注册的真实 CRD，
// 并硬拦截核心/敏感内置 API Group 与 app=kubea 自保护对象。
var CRD crdService

var crdDefinitionGVR = schema.GroupVersionResource{
	Group:    "apiextensions.k8s.io",
	Version:  "v1",
	Resource: "customresourcedefinitions",
}

// ErrCRConflict 表示 CR 的 spec.generation 已被他人并发修改（区别于 Operator 后台心跳刷新 status）
var ErrCRConflict = errors.New("资源规格已被其他操作并发修改（generation 已变更），请刷新后重新编辑")

// ErrCRDForbidden 表示目标不属于允许操作的自定义资源或受平台自保护
var ErrCRDForbidden = errors.New("禁止通过自定义资源接口访问核心或系统敏感资源")

// ErrCRDValidation 表示自定义资源请求参数或 YAML 校验未通过
var ErrCRDValidation = errors.New("自定义资源参数或 YAML 校验未通过")

type crdService struct {
	cacheMu     sync.RWMutex
	countCache  map[string]crdCountCacheEntry
	localGen    atomic.Uint64
	clientsMu   sync.RWMutex
	clientCache map[string]crdClusterClientsEntry
}

// forbiddenNonCRDExactGroups 硬编码拒绝的内置核心/高危系统组（精确匹配；gateway.networking.k8s.io 等子域合法 CRD 不受影响）
var forbiddenNonCRDExactGroups = map[string]bool{
	"":                             true,
	"apps":                         true,
	"batch":                        true,
	"rbac.authorization.k8s.io":    true,
	"apiextensions.k8s.io":         true,
	"admissionregistration.k8s.io": true,
	"authentication.k8s.io":        true,
	"authorization.k8s.io":         true,
	"certificates.k8s.io":          true,
	"coordination.k8s.io":          true,
	"node.k8s.io":                  true,
	"policy":                       true,
	"scheduling.k8s.io":            true,
	"storage.k8s.io":               true,
	"networking.k8s.io":            true,
	"discovery.k8s.io":             true,
	"autoscaling":                  true,
	"events.k8s.io":                true,
	"metrics.k8s.io":               true,
	"apiregistration.k8s.io":       true,
	"flowcontrol.apiserver.k8s.io": true,
}

func isForbiddenNonCRDGroup(group string) bool {
	return forbiddenNonCRDExactGroups[strings.ToLower(strings.TrimSpace(group))]
}

// CRDPrinterColumn 对应 CRD additionalPrinterColumns 定义
type CRDPrinterColumn struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	JSONPath    string `json:"json_path"`
	Description string `json:"description,omitempty"`
	Priority    int64  `json:"priority"`
}

// CRDSummary 自定义资源定义（CRD）目录摘要
type CRDSummary struct {
	Name                 string             `json:"name"`
	Group                string             `json:"group"`
	Kind                 string             `json:"kind"`
	ListKind             string             `json:"list_kind"`
	Plural               string             `json:"plural"`
	Singular             string             `json:"singular"`
	ShortNames           []string           `json:"short_names"`
	Categories           []string           `json:"categories"`
	Scope                string             `json:"scope"`
	StorageVersion       string             `json:"storage_version"`
	ServedVersions       []string           `json:"served_versions"`
	PrinterColumns       []CRDPrinterColumn `json:"printer_columns"`
	HasStatusSubresource bool               `json:"has_status_subresource"`
	Ecosystem            string             `json:"ecosystem"`
	BrandKey             string             `json:"brand_key"`
	InstanceCount        int                `json:"instance_count"`
	Authorized           bool               `json:"authorized"`
	CreationTimestamp    string             `json:"creation_timestamp"`
}

// CRDDetail 含 OpenAPI v3 Schema 与自动生成骨架 YAML
type CRDDetail struct {
	CRDSummary
	OpenAPIV3Schema map[string]interface{} `json:"open_api_v3_schema"`
	SampleYAML      string                 `json:"sample_yaml"`
}

// CRStatusSummary 归一化后的 CR 实例状态（供列表灯色与顶部筛选胶囊消费）
type CRStatusSummary struct {
	Label   string `json:"label"`
	Tone    string `json:"tone"` // ok | warn | err | info | muted
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// CRStatusCounts 全量数据集的状态分布统计
type CRStatusCounts struct {
	All   int `json:"all"`
	Ok    int `json:"ok"`
	Warn  int `json:"warn"`
	Err   int `json:"err"`
	Other int `json:"other"`
}

// CRItemSummary 单个 CR 实例列表项
type CRItemSummary struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	APIVersion        string            `json:"api_version"`
	Kind              string            `json:"kind"`
	CreationTimestamp string            `json:"creation_timestamp"`
	Generation        int64             `json:"generation"`
	ResourceVersion   string            `json:"resource_version"`
	Labels            map[string]string `json:"labels"`
	Columns           map[string]string `json:"columns"`
	Status            CRStatusSummary   `json:"status"`
}

// CRItemListResp CR 实例列表响应
type CRItemListResp struct {
	CRD          CRDSummary      `json:"crd"`
	Items        []CRItemSummary `json:"items"`
	Total        int             `json:"total"`
	StatusCounts CRStatusCounts  `json:"status_counts"`
}

// CRConditionItem 解析后的 status.conditions 条目
type CRConditionItem struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"last_transition_time,omitempty"`
}

// CRItemDetail 单个 CR 实例详情（含剥离 managedFields 的清晰 YAML 与原始 YAML）
type CRItemDetail struct {
	CRD               CRDSummary        `json:"crd"`
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	APIVersion        string            `json:"api_version"`
	Kind              string            `json:"kind"`
	UID               string            `json:"uid"`
	CreationTimestamp string            `json:"creation_timestamp"`
	Generation        int64             `json:"generation"`
	ResourceVersion   string            `json:"resource_version"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
	Columns           map[string]string `json:"columns"`
	Status            CRStatusSummary   `json:"status"`
	Conditions        []CRConditionItem `json:"conditions"`
	CleanYAML         string            `json:"clean_yaml"`
	RawYAML           string            `json:"raw_yaml"`
}

// parsedCRD 内部解析结果，附带 OpenAPIV3Schema
type parsedCRD struct {
	Summary CRDSummary
	Schema  map[string]interface{}
}

func (s *crdService) listCRDsWithClients(ctx context.Context, dyn dynamic.Interface, metaClient metadata.Interface, namespace string) ([]CRDSummary, error) {
	list, err := dyn.Resource(crdDefinitionGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("查询 CRD 列表失败: %w", err)
	}

	parsed := make([]CRDSummary, 0, len(list.Items))
	for i := range list.Items {
		p, ok := parseCRDObject(&list.Items[i])
		if !ok {
			continue
		}
		parsed = append(parsed, p.Summary)
	}

	// 并发拉取轻量 PartialObjectMetadataList 计数，单个资源无权限或超时不阻塞整体目录
	if metaClient != nil && len(parsed) > 0 {
		ns := strings.TrimSpace(namespace)
		eg, egCtx := errgroup.WithContext(ctx)
		eg.SetLimit(8)
		for i := range parsed {
			idx := i
			eg.Go(func() error {
				item := &parsed[idx]
				if item.StorageVersion == "" || item.Plural == "" {
					return nil
				}
				gvr := schema.GroupVersionResource{
					Group:    item.Group,
					Version:  item.StorageVersion,
					Resource: item.Plural,
				}
				var countList *metav1.PartialObjectMetadataList
				var listErr error
				if item.Scope == "Namespaced" && ns != "" {
					countList, listErr = metaClient.Resource(gvr).Namespace(ns).List(egCtx, metav1.ListOptions{})
				} else {
					countList, listErr = metaClient.Resource(gvr).List(egCtx, metav1.ListOptions{})
				}
				if listErr != nil {
					if apierrors.IsForbidden(listErr) || apierrors.IsUnauthorized(listErr) {
						item.Authorized = false
						item.InstanceCount = -1
					}
					return nil
				}
				item.Authorized = true
				item.InstanceCount = len(countList.Items)
				return nil
			})
		}
		_ = eg.Wait()
	}

	sort.Slice(parsed, func(i, j int) bool {
		if parsed[i].Group != parsed[j].Group {
			return parsed[i].Group < parsed[j].Group
		}
		return parsed[i].Kind < parsed[j].Kind
	})
	return parsed, nil
}

// GetCRDDetail 获取单个 CRD 的详情、OpenAPIV3Schema 与默认骨架 YAML
func (s *crdService) GetCRDDetail(cluster, crdName string) (*CRDDetail, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	return s.getCRDDetailWithClient(ctx, dyn, crdName)
}

func (s *crdService) getCRDDetailWithClient(ctx context.Context, dyn dynamic.Interface, crdName string) (*CRDDetail, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	schemaMap := parsed.Schema
	if schemaMap == nil {
		schemaMap = map[string]interface{}{}
	}
	return &CRDDetail{
		CRDSummary:      parsed.Summary,
		OpenAPIV3Schema: schemaMap,
		SampleYAML:      buildCRSampleYAML(parsed.Summary, schemaMap),
	}, nil
}

// ListCRItems 列出某 CRD 下的实例，计算动态 printer columns 与全量状态计数
func (s *crdService) ListCRItems(cluster, crdName, namespace, keyword, statusFilter string, page, limit int) (*CRItemListResp, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return s.listCRItemsWithClient(ctx, dyn, crdName, namespace, keyword, statusFilter, page, limit)
}

func (s *crdService) listCRItemsWithClient(
	ctx context.Context,
	dyn dynamic.Interface,
	crdName, namespace, keyword, statusFilter string,
	page, limit int,
) (*CRItemListResp, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	crd := parsed.Summary
	gvr := schema.GroupVersionResource{
		Group:    crd.Group,
		Version:  crd.StorageVersion,
		Resource: crd.Plural,
	}

	ns := strings.TrimSpace(namespace)
	var rawList *unstructured.UnstructuredList
	if crd.Scope == "Namespaced" && ns != "" {
		rawList, err = dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{})
	} else {
		rawList, err = dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("查询 %s 实例列表失败: %w", crd.Kind, err)
	}

	summaries := make([]CRItemSummary, 0, len(rawList.Items))
	counts := CRStatusCounts{All: len(rawList.Items)}
	for i := range rawList.Items {
		item := toCRItemSummary(&rawList.Items[i], crd.PrinterColumns)
		switch item.Status.Tone {
		case "ok":
			counts.Ok++
		case "warn":
			counts.Warn++
		case "err":
			counts.Err++
		default:
			counts.Other++
		}
		summaries = append(summaries, item)
	}

	kw := strings.ToLower(strings.TrimSpace(keyword))
	st := strings.ToLower(strings.TrimSpace(statusFilter))
	filtered := make([]CRItemSummary, 0, len(summaries))
	for _, it := range summaries {
		if kw != "" {
			matched := strings.Contains(strings.ToLower(it.Name), kw) ||
				strings.Contains(strings.ToLower(it.Namespace), kw) ||
				strings.Contains(strings.ToLower(it.Status.Label), kw)
			if !matched {
				for _, val := range it.Columns {
					if strings.Contains(strings.ToLower(val), kw) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		if st != "" && st != "all" {
			switch st {
			case "ok", "warn", "err":
				if it.Status.Tone != st {
					continue
				}
			case "other":
				if it.Status.Tone == "ok" || it.Status.Tone == "warn" || it.Status.Tone == "err" {
					continue
				}
			}
		}
		filtered = append(filtered, it)
	}

	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].Namespace != filtered[j].Namespace {
			return filtered[i].Namespace < filtered[j].Namespace
		}
		return filtered[i].Name < filtered[j].Name
	})

	total := len(filtered)
	if limit > 0 {
		if page < 1 {
			page = 1
		}
		start := (page - 1) * limit
		if start >= total {
			filtered = make([]CRItemSummary, 0)
		} else {
			end := start + limit
			if end > total {
				end = total
			}
			filtered = filtered[start:end]
		}
	}

	return &CRItemListResp{
		CRD:          crd,
		Items:        filtered,
		Total:        total,
		StatusCounts: counts,
	}, nil
}

// GetCRItemDetail 获取单个 CR 实例详情（包含剥离 managedFields 的 CleanYAML 与完整 RawYAML）
func (s *crdService) GetCRItemDetail(cluster, crdName, namespace, name string) (*CRItemDetail, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	return s.getCRItemDetailWithClient(ctx, dyn, crdName, namespace, name)
}

func (s *crdService) getCRItemDetailWithClient(ctx context.Context, dyn dynamic.Interface, crdName, namespace, name string) (*CRItemDetail, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	crd := parsed.Summary
	ri, err := resourceInterfaceForCR(dyn, crd, namespace)
	if err != nil {
		return nil, err
	}
	obj, err := ri.Get(ctx, strings.TrimSpace(name), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取 %s/%s 失败: %w", crd.Kind, name, err)
	}
	return toCRItemDetail(obj, crd), nil
}

// CreateCRItem 基于单文档 YAML 创建 CR 实例
func (s *crdService) CreateCRItem(cluster, crdName, defaultNS, yamlText string) (*CRItemSummary, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithWriteTimeout()
	defer cancel()
	return s.createCRItemWithClient(ctx, dyn, crdName, defaultNS, yamlText)
}

func (s *crdService) createCRItemWithClient(ctx context.Context, dyn dynamic.Interface, crdName, defaultNS, yamlText string) (*CRItemSummary, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	crd := parsed.Summary

	obj, err := parseSingleYAMLUnstructured(yamlText)
	if err != nil {
		return nil, err
	}
	if err := validateCRIdentity(obj, crd, "", ""); err != nil {
		return nil, err
	}
	if isSelfProtectedKubeaObject(obj) {
		return nil, fmt.Errorf("%w: 不允许操作带 app=kubea 标签的平台受保护对象", ErrCRDForbidden)
	}

	targetNS := ""
	if crd.Scope == "Namespaced" {
		targetNS = strings.TrimSpace(obj.GetNamespace())
		if targetNS == "" {
			targetNS = strings.TrimSpace(defaultNS)
		}
		if targetNS == "" {
			return nil, fmt.Errorf("%w: 命名空间作用域资源必须指定 metadata.namespace", ErrCRDValidation)
		}
		obj.SetNamespace(targetNS)
	} else {
		obj.SetNamespace("")
	}

	gvr := schema.GroupVersionResource{
		Group:    crd.Group,
		Version:  obj.GroupVersionKind().Version,
		Resource: crd.Plural,
	}
	var ri dynamic.ResourceInterface
	if crd.Scope == "Namespaced" {
		ri = dyn.Resource(gvr).Namespace(targetNS)
	} else {
		ri = dyn.Resource(gvr)
	}

	created, err := ri.Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("创建 %s/%s 失败: %w", crd.Kind, obj.GetName(), err)
	}
	s.invalidateCatalogForClient(dyn)
	summary := toCRItemSummary(created, crd.PrinterColumns)
	return &summary, nil
}

// UpdateCRItem 使用 generation 感知的乐观锁更新 CR 实例（避免 Operator 刷 status 触发假 409 冲突）
func (s *crdService) UpdateCRItem(cluster, crdName, namespace, name, yamlText string, baseGeneration int64, baseResourceVersion string) (*CRItemSummary, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithWriteTimeout()
	defer cancel()
	return s.updateCRItemWithClient(ctx, dyn, crdName, namespace, name, yamlText, baseGeneration, baseResourceVersion)
}

func (s *crdService) updateCRItemWithClient(
	ctx context.Context,
	dyn dynamic.Interface,
	crdName, namespace, name, yamlText string,
	baseGeneration int64,
	baseResourceVersion string,
) (*CRItemSummary, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	crd := parsed.Summary

	obj, err := parseSingleYAMLUnstructured(yamlText)
	if err != nil {
		return nil, err
	}
	if err := validateCRIdentity(obj, crd, namespace, name); err != nil {
		return nil, err
	}

	targetNS := ""
	if crd.Scope == "Namespaced" {
		targetNS = strings.TrimSpace(namespace)
		if targetNS == "" {
			targetNS = strings.TrimSpace(obj.GetNamespace())
		}
		if targetNS == "" {
			return nil, fmt.Errorf("%w: 命名空间作用域资源缺少 namespace", ErrCRDValidation)
		}
		obj.SetNamespace(targetNS)
	} else {
		obj.SetNamespace("")
	}

	gvr := schema.GroupVersionResource{
		Group:    crd.Group,
		Version:  obj.GroupVersionKind().Version,
		Resource: crd.Plural,
	}
	var ri dynamic.ResourceInterface
	if crd.Scope == "Namespaced" {
		ri = dyn.Resource(gvr).Namespace(targetNS)
	} else {
		ri = dyn.Resource(gvr)
	}

	for attempt := 0; attempt < 2; attempt++ {
		existing, err := ri.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("读取最新资源 %s/%s 失败: %w", crd.Kind, name, err)
		}
		if isSelfProtectedKubeaObject(existing) || isSelfProtectedKubeaObject(obj) {
			return nil, fmt.Errorf("%w: 不允许修改带 app=kubea 标签的平台受保护对象", ErrCRDForbidden)
		}

		if baseGeneration > 0 && existing.GetGeneration() > 0 {
			if existing.GetGeneration() != baseGeneration {
				return nil, ErrCRConflict
			}
		} else if baseResourceVersion != "" && existing.GetResourceVersion() != baseResourceVersion {
			return nil, ErrCRConflict
		}

		// 剥离只读/系统受管字段并继承最新 resourceVersion 与现状 status，保证删除任意 spec 字段精确生效
		candidate := obj.DeepCopy()
		unstructured.RemoveNestedField(candidate.Object, "metadata", "managedFields")
		candidate.SetResourceVersion(existing.GetResourceVersion())
		if existing.GetUID() != "" {
			candidate.SetUID(existing.GetUID())
		}
		if ts := existing.GetCreationTimestamp(); !ts.IsZero() {
			candidate.SetCreationTimestamp(ts)
		}
		// 仅当后台控制器推进过 RV 时，若提交文本未显式包含 finalizers / ownerReferences，保留集群现行值避免误清除；
		// 当 baseResourceVersion == existing.RV 时保留管理员对这些元数据字段的显式修改/清空能力。
		if baseResourceVersion != "" && existing.GetResourceVersion() != baseResourceVersion {
			if _, hasFin, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", "finalizers"); !hasFin && len(existing.GetFinalizers()) > 0 {
				candidate.SetFinalizers(existing.GetFinalizers())
			}
			if _, hasOwners, _ := unstructured.NestedFieldNoCopy(obj.Object, "metadata", "ownerReferences"); !hasOwners && len(existing.GetOwnerReferences()) > 0 {
				candidate.SetOwnerReferences(existing.GetOwnerReferences())
			}
		}
		if crd.HasStatusSubresource {
			if statusVal, found := existing.Object["status"]; found {
				candidate.Object["status"] = statusVal
			} else {
				delete(candidate.Object, "status")
			}
		}

		updated, updateErr := ri.Update(ctx, candidate, metav1.UpdateOptions{})
		if updateErr == nil {
			s.invalidateCatalogForClient(dyn)
			summary := toCRItemSummary(updated, crd.PrinterColumns)
			return &summary, nil
		}
		if apierrors.IsConflict(updateErr) && attempt == 0 {
			// 重试一次：如果是 Operator 在 Get->Update 瞬间刷新了 status，下一轮循环若 generation 仍一致则无缝继承最新 RV
			continue
		}
		if apierrors.IsConflict(updateErr) {
			return nil, ErrCRConflict
		}
		return nil, fmt.Errorf("更新 %s/%s 失败: %w", crd.Kind, name, updateErr)
	}
	return nil, ErrCRConflict
}

// UpdateCRItemMetadata 可视化快捷修改实例的 Labels 与 Annotations
func (s *crdService) UpdateCRItemMetadata(
	cluster, crdName, namespace, name string,
	labels, annotations map[string]string,
) (*CRItemSummary, error) {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ContextHelper.WithWriteTimeout()
	defer cancel()
	return s.updateCRItemMetadataWithClient(ctx, dyn, crdName, namespace, name, labels, annotations)
}

func (s *crdService) updateCRItemMetadataWithClient(
	ctx context.Context,
	dyn dynamic.Interface,
	crdName, namespace, name string,
	labels, annotations map[string]string,
) (*CRItemSummary, error) {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return nil, err
	}
	crd := parsed.Summary
	ri, err := resourceInterfaceForCR(dyn, crd, namespace)
	if err != nil {
		return nil, err
	}

	for attempt := 0; attempt < 2; attempt++ {
		existing, err := ri.Get(ctx, strings.TrimSpace(name), metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("获取 %s/%s 失败: %w", crd.Kind, name, err)
		}
		if isSelfProtectedKubeaObject(existing) {
			return nil, fmt.Errorf("%w: 不允许修改带 kubea 自保护标签的平台受保护对象", ErrCRDForbidden)
		}
		if isProtectedKubeaLabels(labels) {
			return nil, fmt.Errorf("%w: 禁止注入 kubea 自保护标签", ErrCRDForbidden)
		}

		updatedObj := existing.DeepCopy()
		if labels != nil {
			updatedObj.SetLabels(cleanStringMap(labels))
		}
		if annotations != nil {
			updatedObj.SetAnnotations(cleanStringMap(annotations))
		}
		res, updateErr := ri.Update(ctx, updatedObj, metav1.UpdateOptions{})
		if updateErr == nil {
			s.invalidateCatalogForClient(dyn)
			summary := toCRItemSummary(res, crd.PrinterColumns)
			return &summary, nil
		}
		if apierrors.IsConflict(updateErr) && attempt == 0 {
			continue
		}
		return nil, fmt.Errorf("更新元数据失败: %w", updateErr)
	}
	return nil, ErrCRConflict
}

// DeleteCRItem 删除单个 CR 实例（非 CRD 定义本身）
func (s *crdService) DeleteCRItem(cluster, crdName, namespace, name string) error {
	dyn, _, err := s.getClients(cluster)
	if err != nil {
		return err
	}
	ctx, cancel := ContextHelper.WithWriteTimeout()
	defer cancel()
	return s.deleteCRItemWithClient(ctx, dyn, crdName, namespace, name)
}

func (s *crdService) deleteCRItemWithClient(ctx context.Context, dyn dynamic.Interface, crdName, namespace, name string) error {
	parsed, err := s.fetchAndVerifyCRD(ctx, dyn, crdName)
	if err != nil {
		return err
	}
	crd := parsed.Summary
	ri, err := resourceInterfaceForCR(dyn, crd, namespace)
	if err != nil {
		return err
	}

	existing, err := ri.Get(ctx, strings.TrimSpace(name), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("读取待删除资源 %s/%s 失败: %w", crd.Kind, name, err)
	}
	if isSelfProtectedKubeaObject(existing) {
		return fmt.Errorf("%w: 不允许删除带 app=kubea 标签的平台受保护对象", ErrCRDForbidden)
	}

	if err := ri.Delete(ctx, strings.TrimSpace(name), metav1.DeleteOptions{}); err != nil {
		return fmt.Errorf("删除 %s/%s 失败: %w", crd.Kind, name, err)
	}
	s.invalidateCatalogForClient(dyn)
	return nil
}

// ---------- 内部解析与守卫工具 ----------

func (s *crdService) fetchAndVerifyCRD(ctx context.Context, dyn dynamic.Interface, crdName string) (parsedCRD, error) {
	trimmed := strings.TrimSpace(crdName)
	if trimmed == "" {
		return parsedCRD{}, fmt.Errorf("%w: crd 参数不能为空", ErrCRDValidation)
	}
	crdObj, err := dyn.Resource(crdDefinitionGVR).Get(ctx, trimmed, metav1.GetOptions{})
	if err != nil {
		return parsedCRD{}, fmt.Errorf("获取 CRD %s 失败: %w", trimmed, err)
	}
	parsed, ok := parseCRDObject(crdObj)
	if !ok {
		return parsedCRD{}, fmt.Errorf("%w: %s", ErrCRDForbidden, trimmed)
	}
	return parsed, nil
}

func parseCRDObject(obj *unstructured.Unstructured) (parsedCRD, bool) {
	if obj == nil {
		return parsedCRD{}, false
	}
	group, _, _ := unstructured.NestedString(obj.Object, "spec", "group")
	if isForbiddenNonCRDGroup(group) {
		return parsedCRD{}, false
	}
	scope, _, _ := unstructured.NestedString(obj.Object, "spec", "scope")
	if scope != "Cluster" {
		scope = "Namespaced"
	}
	kind, _, _ := unstructured.NestedString(obj.Object, "spec", "names", "kind")
	listKind, _, _ := unstructured.NestedString(obj.Object, "spec", "names", "listKind")
	plural, _, _ := unstructured.NestedString(obj.Object, "spec", "names", "plural")
	singular, _, _ := unstructured.NestedString(obj.Object, "spec", "names", "singular")
	shortNames, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "names", "shortNames")
	categories, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "names", "categories")
	if shortNames == nil {
		shortNames = make([]string, 0)
	}
	if categories == nil {
		categories = make([]string, 0)
	}

	versionsRaw, _, _ := unstructured.NestedSlice(obj.Object, "spec", "versions")
	servedVersions := make([]string, 0, len(versionsRaw))
	storageVersion := ""
	var storageCols []CRDPrinterColumn
	var fallbackCols []CRDPrinterColumn
	var storageSchema map[string]interface{}
	var fallbackSchema map[string]interface{}
	hasStatus := false
	fallbackStatus := false

	for _, item := range versionsRaw {
		vm, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		vName, _ := vm["name"].(string)
		if vName == "" {
			continue
		}
		served := true
		if sv, exists := vm["served"].(bool); exists {
			served = sv
		}
		if served {
			servedVersions = append(servedVersions, vName)
		}
		isStorage, _ := vm["storage"].(bool)
		cols := parsePrinterColumns(vm["additionalPrinterColumns"])
		var schemaMap map[string]interface{}
		if sWrap, ok := vm["schema"].(map[string]interface{}); ok {
			if oav3, ok := sWrap["openAPIV3Schema"].(map[string]interface{}); ok {
				schemaMap = oav3
			}
		}
		statusSub := false
		if sub, ok := vm["subresources"].(map[string]interface{}); ok {
			if _, exists := sub["status"]; exists {
				statusSub = true
			}
		}

		if isStorage {
			storageVersion = vName
			storageCols = cols
			storageSchema = schemaMap
			hasStatus = statusSub
		} else if len(fallbackCols) == 0 || fallbackSchema == nil {
			if len(fallbackCols) == 0 {
				fallbackCols = cols
			}
			if fallbackSchema == nil {
				fallbackSchema = schemaMap
			}
			fallbackStatus = fallbackStatus || statusSub
		}
	}

	if storageVersion == "" && len(servedVersions) > 0 {
		storageVersion = servedVersions[0]
		storageCols = fallbackCols
		storageSchema = fallbackSchema
		hasStatus = fallbackStatus
	}
	if storageCols == nil {
		storageCols = make([]CRDPrinterColumn, 0)
	}
	if len(servedVersions) == 0 && storageVersion != "" {
		servedVersions = []string{storageVersion}
	}

	eco, brand := ClassifyCRDEcosystem(group, kind, categories)
	created := ""
	if ts := obj.GetCreationTimestamp(); !ts.IsZero() {
		created = ts.UTC().Format(time.RFC3339)
	}

	summary := CRDSummary{
		Name:                 obj.GetName(),
		Group:                group,
		Kind:                 kind,
		ListKind:             listKind,
		Plural:               plural,
		Singular:             singular,
		ShortNames:           shortNames,
		Categories:           categories,
		Scope:                scope,
		StorageVersion:       storageVersion,
		ServedVersions:       servedVersions,
		PrinterColumns:       storageCols,
		HasStatusSubresource: hasStatus,
		Ecosystem:            eco,
		BrandKey:             brand,
		InstanceCount:        0,
		Authorized:           true,
		CreationTimestamp:    created,
	}
	return parsedCRD{Summary: summary, Schema: storageSchema}, true
}

func parsePrinterColumns(raw interface{}) []CRDPrinterColumn {
	slice, ok := raw.([]interface{})
	if !ok {
		return make([]CRDPrinterColumn, 0)
	}
	out := make([]CRDPrinterColumn, 0, len(slice))
	for _, it := range slice {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		colType, _ := m["type"].(string)
		jp, _ := m["jsonPath"].(string)
		desc, _ := m["description"].(string)
		if name == "" || jp == "" {
			continue
		}
		// 跳过内建 Age 列，前端统一渲染 <AgeCell>
		if strings.TrimSpace(jp) == ".metadata.creationTimestamp" || strings.EqualFold(strings.TrimSpace(name), "age") {
			continue
		}
		var priority int64
		switch p := m["priority"].(type) {
		case int64:
			priority = p
		case int:
			priority = int64(p)
		case float64:
			priority = int64(p)
		}
		out = append(out, CRDPrinterColumn{
			Name:        name,
			Type:        colType,
			JSONPath:    jp,
			Description: desc,
			Priority:    priority,
		})
	}
	return out
}

func resourceInterfaceForCR(dyn dynamic.Interface, crd CRDSummary, namespace string) (dynamic.ResourceInterface, error) {
	gvr := schema.GroupVersionResource{
		Group:    crd.Group,
		Version:  crd.StorageVersion,
		Resource: crd.Plural,
	}
	if crd.Scope == "Namespaced" {
		ns := strings.TrimSpace(namespace)
		if ns == "" {
			return nil, fmt.Errorf("%w: 命名空间作用域资源必须提供 namespace", ErrCRDValidation)
		}
		return dyn.Resource(gvr).Namespace(ns), nil
	}
	return dyn.Resource(gvr), nil
}

func isProtectedKubeaLabels(labels map[string]string) bool {
	if labels == nil {
		return false
	}
	for _, k := range []string{"app", "app.kubernetes.io/name", "app.kubernetes.io/part-of"} {
		if strings.EqualFold(strings.TrimSpace(labels[k]), "kubea") {
			return true
		}
	}
	return false
}

func isSelfProtectedKubeaObject(obj *unstructured.Unstructured) bool {
	return isSelfProtectedKubeaObjectWithTemplates(obj)
}

func parseSingleYAMLUnstructured(yamlText string) (*unstructured.Unstructured, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(yamlText)))
	var found *unstructured.Unstructured
	for {
		doc, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: 解析 YAML 失败: %v", ErrCRDValidation, err)
		}
		trimmed := bytes.TrimSpace(doc)
		if len(trimmed) == 0 {
			continue
		}
		jsonBytes, err := syaml.YAMLToJSON(trimmed)
		if err != nil {
			return nil, fmt.Errorf("%w: 解析 YAML 失败: %v", ErrCRDValidation, err)
		}
		if string(bytes.TrimSpace(jsonBytes)) == "null" {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%w: 仅支持单文档 YAML 编辑，请移除多余的 --- 文档分隔", ErrCRDValidation)
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(jsonBytes); err != nil {
			return nil, fmt.Errorf("%w: 反序列化资源对象失败: %v", ErrCRDValidation, err)
		}
		found = u
	}
	if found == nil {
		return nil, fmt.Errorf("%w: YAML 内容为空", ErrCRDValidation)
	}
	return found, nil
}

func validateCRIdentity(obj *unstructured.Unstructured, crd CRDSummary, expectedNS, expectedName string) error {
	gvk := obj.GroupVersionKind()
	if gvk.Kind != crd.Kind {
		return fmt.Errorf("%w: YAML kind (%s) 与当前资源类型 (%s) 不一致", ErrCRDValidation, gvk.Kind, crd.Kind)
	}
	if gvk.Group != crd.Group {
		return fmt.Errorf("%w: YAML apiVersion 组 (%s) 与当前 CRD 组 (%s) 不一致", ErrCRDValidation, gvk.Group, crd.Group)
	}
	versionAllowed := false
	for _, sv := range crd.ServedVersions {
		if sv == gvk.Version {
			versionAllowed = true
			break
		}
	}
	if !versionAllowed {
		return fmt.Errorf("%w: YAML apiVersion 版本 (%s) 不在 CRD 已启用版本列表 %v 中", ErrCRDValidation, gvk.Version, crd.ServedVersions)
	}
	if strings.TrimSpace(obj.GetName()) == "" {
		return fmt.Errorf("%w: metadata.name 不能为空", ErrCRDValidation)
	}
	if expectedName != "" && obj.GetName() != expectedName {
		return fmt.Errorf("%w: 禁止修改 metadata.name（期望 %s，实际 %s）", ErrCRDValidation, expectedName, obj.GetName())
	}
	if expectedNS != "" && crd.Scope == "Namespaced" && obj.GetNamespace() != "" && obj.GetNamespace() != expectedNS {
		return fmt.Errorf("%w: 禁止修改 metadata.namespace（期望 %s，实际 %s）", ErrCRDValidation, expectedNS, obj.GetNamespace())
	}
	return nil
}

func cleanStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		kk := strings.TrimSpace(k)
		if kk == "" {
			continue
		}
		out[kk] = v
	}
	return out
}

func toCRItemSummary(obj *unstructured.Unstructured, cols []CRDPrinterColumn) CRItemSummary {
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	created := ""
	if ts := obj.GetCreationTimestamp(); !ts.IsZero() {
		created = ts.UTC().Format(time.RFC3339)
	}
	return CRItemSummary{
		Name:              obj.GetName(),
		Namespace:         obj.GetNamespace(),
		APIVersion:        obj.GetAPIVersion(),
		Kind:              obj.GetKind(),
		CreationTimestamp: created,
		Generation:        obj.GetGeneration(),
		ResourceVersion:   obj.GetResourceVersion(),
		Labels:            labels,
		Columns:           evalPrinterColumns(obj, cols),
		Status:            normalizeCRStatus(obj),
	}
}

func toCRItemDetail(obj *unstructured.Unstructured, crd CRDSummary) *CRItemDetail {
	summary := toCRItemSummary(obj, crd.PrinterColumns)
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	conditions := extractCRConditions(obj)

	cleanObj := obj.DeepCopy()
	unstructured.RemoveNestedField(cleanObj.Object, "metadata", "managedFields")

	cleanYAMLBytes, err := syaml.Marshal(cleanObj.Object)
	cleanYAML := ""
	if err == nil {
		cleanYAML = string(cleanYAMLBytes)
	}
	rawYAMLBytes, err := syaml.Marshal(obj.Object)
	rawYAML := ""
	if err == nil {
		rawYAML = string(rawYAMLBytes)
	}

	return &CRItemDetail{
		CRD:               crd,
		Name:              summary.Name,
		Namespace:         summary.Namespace,
		APIVersion:        summary.APIVersion,
		Kind:              summary.Kind,
		UID:               string(obj.GetUID()),
		CreationTimestamp: summary.CreationTimestamp,
		Generation:        summary.Generation,
		ResourceVersion:   summary.ResourceVersion,
		Labels:            summary.Labels,
		Annotations:       annotations,
		Columns:           summary.Columns,
		Status:            summary.Status,
		Conditions:        conditions,
		CleanYAML:         cleanYAML,
		RawYAML:           rawYAML,
	}
}

func evalPrinterColumns(obj *unstructured.Unstructured, cols []CRDPrinterColumn) map[string]string {
	out := make(map[string]string, len(cols))
	if obj == nil || len(cols) == 0 {
		return out
	}
	for _, col := range cols {
		val := evalSingleJSONPath(obj.Object, col.Name, col.JSONPath)
		if val != "" {
			out[col.Name] = val
		}
	}
	return out
}

func evalSingleJSONPath(data map[string]interface{}, colName, exprRaw string) string {
	expr := strings.TrimSpace(exprRaw)
	if expr == "" {
		return ""
	}
	if !strings.HasPrefix(expr, "{") {
		expr = "{" + expr + "}"
	}
	jp := jsonpath.New(colName)
	jp.AllowMissingKeys(true)
	if err := jp.Parse(expr); err != nil {
		return ""
	}
	results, err := jp.FindResults(data)
	if err != nil || len(results) == 0 {
		return ""
	}
	parts := make([]string, 0, len(results[0]))
	for _, val := range results[0] {
		s := formatReflectValue(val)
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

func formatReflectValue(v reflect.Value) string {
	if !v.IsValid() {
		return ""
	}
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.String:
		return v.String()
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'f', -1, 64)
	case reflect.Slice, reflect.Array:
		items := make([]string, 0, v.Len())
		for i := 0; i < v.Len(); i++ {
			s := formatReflectValue(v.Index(i))
			if s != "" {
				items = append(items, s)
			}
		}
		return strings.Join(items, ", ")
	case reflect.Map:
		b, err := json.Marshal(v.Interface())
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return fmt.Sprint(v.Interface())
	}
}

func extractCRConditions(obj *unstructured.Unstructured) []CRConditionItem {
	rawConds, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !found || len(rawConds) == 0 {
		return make([]CRConditionItem, 0)
	}
	out := make([]CRConditionItem, 0, len(rawConds))
	for _, c := range rawConds {
		m, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		t, _ := m["type"].(string)
		s, _ := m["status"].(string)
		r, _ := m["reason"].(string)
		msg, _ := m["message"].(string)
		ltt, _ := m["lastTransitionTime"].(string)
		if t == "" && s == "" {
			continue
		}
		out = append(out, CRConditionItem{
			Type:               t,
			Status:             s,
			Reason:             r,
			Message:            msg,
			LastTransitionTime: ltt,
		})
	}
	return out
}

func normalizeCRStatus(obj *unstructured.Unstructured) CRStatusSummary {
	if obj == nil {
		return CRStatusSummary{Label: "未知", Tone: "muted"}
	}
	// 1. 优先检查标量 status.phase / status.updateStatus / status.state / status.status
	for _, key := range []string{"phase", "updateStatus", "state", "status"} {
		if raw, ok, _ := unstructured.NestedString(obj.Object, "status", key); ok && strings.TrimSpace(raw) != "" {
			tone := classifyStatusWord(raw)
			msg, _, _ := unstructured.NestedString(obj.Object, "status", "message")
			reason, _, _ := unstructured.NestedString(obj.Object, "status", "reason")
			return CRStatusSummary{Label: raw, Tone: tone, Reason: reason, Message: msg}
		}
	}

	// 2. 退化检查 status.conditions[]，优先选核心就绪条件
	conds := extractCRConditions(obj)
	if len(conds) > 0 {
		priority := []string{"Ready", "Synced", "Healthy", "Available", "Valid", "Established", "Reconciled"}
		chosen := conds[0]
		matched := false
		for _, want := range priority {
			for _, c := range conds {
				if strings.EqualFold(c.Type, want) {
					chosen = c
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		// 若存在明确 False 的任意条件（如 Degraded=True / Error=True / Ready=False），优先暴露异常
		for _, c := range conds {
			if strings.EqualFold(c.Type, "Degraded") || strings.EqualFold(c.Type, "Stalled") || strings.EqualFold(c.Type, "Error") {
				if strings.EqualFold(c.Status, "True") {
					return CRStatusSummary{Label: c.Type, Tone: "err", Reason: c.Reason, Message: c.Message}
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(chosen.Status)) {
		case "true":
			return CRStatusSummary{Label: chosen.Type, Tone: "ok", Reason: chosen.Reason, Message: chosen.Message}
		case "false":
			return CRStatusSummary{Label: chosen.Type + " (False)", Tone: "err", Reason: chosen.Reason, Message: chosen.Message}
		default:
			return CRStatusSummary{Label: chosen.Type + " (" + chosen.Status + ")", Tone: "warn", Reason: chosen.Reason, Message: chosen.Message}
		}
	}

	return CRStatusSummary{Label: "已定义", Tone: "muted"}
}

func classifyStatusWord(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == "operational" || s == "ready" || s == "running" || s == "active" || s == "succeeded" || s == "completed" || s == "healthy" || s == "bound" || s == "synced" || s == "ok" || s == "valid" || s == "established":
		return "ok"
	case strings.Contains(s, "fail") || strings.Contains(s, "err") || strings.Contains(s, "crash") || strings.Contains(s, "invalid") || strings.Contains(s, "unhealthy") || strings.Contains(s, "degrad"):
		return "err"
	case strings.Contains(s, "pend") || strings.Contains(s, "progress") || strings.Contains(s, "wait") || strings.Contains(s, "updating") || strings.Contains(s, "init") || strings.Contains(s, "partial") || strings.Contains(s, "warn"):
		return "warn"
	default:
		return "info"
	}
}

func buildCRSampleYAML(crd CRDSummary, schemaMap map[string]interface{}) string {
	var b strings.Builder
	apiVer := crd.StorageVersion
	if crd.Group != "" {
		apiVer = crd.Group + "/" + crd.StorageVersion
	}
	singular := crd.Singular
	if singular == "" {
		singular = strings.ToLower(crd.Kind)
	}
	b.WriteString(fmt.Sprintf("# %s (%s)\n", crd.Kind, crd.Name))
	b.WriteString(fmt.Sprintf("apiVersion: %s\n", apiVer))
	b.WriteString(fmt.Sprintf("kind: %s\n", crd.Kind))
	b.WriteString("metadata:\n")
	b.WriteString(fmt.Sprintf("  name: example-%s\n", singular))
	if crd.Scope == "Namespaced" {
		b.WriteString("  namespace: default\n")
	}

	specMap, _ := getMapPath(schemaMap, "properties", "spec", "properties")
	if len(specMap) > 0 {
		b.WriteString("spec:\n")
		reqSet := map[string]bool{}
		if reqSlice, ok := getSlicePath(schemaMap, "properties", "spec", "required"); ok {
			for _, r := range reqSlice {
				if rs, ok := r.(string); ok {
					reqSet[rs] = true
				}
			}
		}
		keys := make([]string, 0, len(specMap))
		for k := range specMap {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ri, rj := reqSet[keys[i]], reqSet[keys[j]]
			if ri != rj {
				return ri
			}
			return keys[i] < keys[j]
		})
		limit := len(keys)
		if limit > 8 {
			limit = 8
		}
		for _, k := range keys[:limit] {
			prop, _ := specMap[k].(map[string]interface{})
			desc, _ := prop["description"].(string)
			if desc != "" {
				firstLine := strings.SplitN(strings.TrimSpace(desc), "\n", 2)[0]
				if len(firstLine) > 72 {
					firstLine = firstLine[:72] + "..."
				}
				b.WriteString(fmt.Sprintf("  # %s\n", firstLine))
			}
			t, _ := prop["type"].(string)
			switch t {
			case "object":
				b.WriteString(fmt.Sprintf("  %s: {}\n", k))
			case "array":
				b.WriteString(fmt.Sprintf("  %s: []\n", k))
			case "boolean":
				b.WriteString(fmt.Sprintf("  %s: false\n", k))
			case "integer", "number":
				b.WriteString(fmt.Sprintf("  %s: 1\n", k))
			default:
				if enums, ok := prop["enum"].([]interface{}); ok && len(enums) > 0 {
					b.WriteString(fmt.Sprintf("  %s: %v\n", k, enums[0]))
				} else {
					b.WriteString(fmt.Sprintf("  %s: \"\"\n", k))
				}
			}
		}
	} else {
		b.WriteString("spec: {}\n")
	}
	return b.String()
}

func getMapPath(root map[string]interface{}, path ...string) (map[string]interface{}, bool) {
	curr := root
	for _, p := range path {
		if curr == nil {
			return nil, false
		}
		next, ok := curr[p].(map[string]interface{})
		if !ok {
			return nil, false
		}
		curr = next
	}
	return curr, true
}

func getSlicePath(root map[string]interface{}, path ...string) ([]interface{}, bool) {
	if len(path) == 0 || root == nil {
		return nil, false
	}
	curr := root
	for _, p := range path[:len(path)-1] {
		next, ok := curr[p].(map[string]interface{})
		if !ok {
			return nil, false
		}
		curr = next
	}
	sl, ok := curr[path[len(path)-1]].([]interface{})
	return sl, ok
}
