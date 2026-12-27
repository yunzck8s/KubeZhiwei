package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pmezard/go-difflib/difflib"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const marketReleaseLockTTL = 2 * time.Minute

var marketReleaseLockRenewInterval = 30 * time.Second

// ErrMarketForbidden 表示当前主体无权执行目标 Helm 或应用市场操作（HTTP 403）。
var ErrMarketForbidden = errors.New("当前用户无权执行该 Helm 或应用市场操作")

// withMarketReleaseLock 以统一分布式锁（kubea:market:release_lock:{cluster:ns:release}）串行化 Release 变更，
// 并在长耗时操作期间后台周期续约，防止跨实例并发覆盖或锁提前过期。
func withMarketReleaseLock(
	ctx context.Context,
	cluster, ns, releaseName string,
	fn func() (*release.Release, error),
) (*release.Release, error) {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil {
		normCluster := K8s.Normalize(strings.TrimSpace(cluster))
		cleanNS, cleanRel := strings.TrimSpace(ns), strings.TrimSpace(releaseName)
		lockKey, token := store.RedisKeyMarketReleaseLock(normCluster, cleanNS, cleanRel), uuid.NewString()
		acquired, err := rt.Redis.AcquireLock(ctx, lockKey, token, marketReleaseLockTTL)
		if err != nil {
			return nil, fmt.Errorf("获取 Release 分布式锁失败: %w", err)
		}
		if !acquired {
			return nil, fmt.Errorf("%w: Release %s/%s 正在执行另一项变更任务，请稍后重试", ErrMarketConflict, cleanNS, cleanRel)
		}

		renewEvery := marketReleaseLockRenewInterval
		if renewEvery <= 0 {
			renewEvery = 30 * time.Second
		}
		hbCtx, hbCancel := context.WithCancel(context.Background())
		hbDone := make(chan struct{})
		go func() {
			defer close(hbDone)
			ticker := time.NewTicker(renewEvery)
			defer ticker.Stop()
			for {
				select {
				case <-hbCtx.Done():
					return
				case <-ticker.C:
					rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
					_, _ = rt.Redis.RenewLock(rCtx, lockKey, token, marketReleaseLockTTL)
					rCancel()
				}
			}
		}()

		defer func() {
			hbCancel()
			<-hbDone
			relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = rt.Redis.ReleaseLock(relCtx, lockKey, token)
		}()
	}
	return fn()
}

func withVoidMarketReleaseLock(ctx context.Context, cluster, ns, releaseName string, fn func() error) error {
	_, err := withMarketReleaseLock(ctx, cluster, ns, releaseName, func() (*release.Release, error) {
		return nil, fn()
	})
	return err
}

type helmGuardPostRenderer struct {
	ctx       context.Context
	cluster   string
	principal *store.Principal
	targetNS  string
}

func (p *helmGuardPostRenderer) Run(rendered *bytes.Buffer) (*bytes.Buffer, error) {
	if rendered == nil {
		return &bytes.Buffer{}, nil
	}
	manifest := rendered.String()
	if err := validateHelmChartAndManifest(p.ctx, p.cluster, p.principal, p.targetNS, nil, manifest, false); err != nil {
		return nil, err
	}
	return bytes.NewBufferString(manifest), nil
}

// validateHelmChartAndManifest 在 Helm 预览、安装、升级或回滚前校验主体对 Chart CRDs、目标命名空间、
// 自动建 Namespace 及全部渲染产物的最小充分授权，对非超管阻断高危控制面组别、未授权集群级资源与跨命名空间写入。
func validateHelmChartAndManifest(
	ctx context.Context,
	cluster string,
	principal *store.Principal,
	targetNS string,
	ch *chart.Chart,
	renderedYAML string,
	createNS bool,
) error {
	return validateHelmChartAndManifestWithOptions(ctx, cluster, principal, targetNS, ch, renderedYAML, createNS, false)
}

func validateHelmChartAndManifestWithOptions(
	ctx context.Context,
	cluster string,
	principal *store.Principal,
	targetNS string,
	ch *chart.Chart,
	renderedYAML string,
	createNS, upgradeCRDs bool,
) error {
	ns := strings.TrimSpace(targetNS)
	if ns == "" {
		return fmt.Errorf("%w: target namespace 不能为空", ErrBadRequest)
	}
	if principal == nil {
		return fmt.Errorf("%w: 未认证主体禁止执行 Helm 操作", ErrMarketForbidden)
	}
	if principal.IsSuperAdmin || principal.Breakglass {
		return nil
	}

	normCluster := NormalizeClusterForRBAC(cluster)
	if !PrincipalHasNamespacePerm(principal, normCluster, ns, "helm.write") {
		return fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, ns)
	}
	if upgradeCRDs && !PrincipalHasClusterPerm(principal, normCluster, "cluster.crd.write") {
		return fmt.Errorf("%w: 启用 upgrade_crds 需要 cluster.crd.write 权限", ErrMarketForbidden)
	}

	if err := validateHelmChartCRDs(normCluster, principal, ch); err != nil {
		return err
	}
	if createNS {
		if err := validateHelmCreateNamespace(ctx, normCluster, principal, ns); err != nil {
			return err
		}
	}
	return validateHelmRenderedManifest(normCluster, principal, ns, renderedYAML)
}

func validateHelmChartCRDs(normCluster string, principal *store.Principal, ch *chart.Chart) error {
	if ch == nil {
		return nil
	}
	crds := ch.CRDObjects()
	if len(crds) == 0 {
		return nil
	}
	var allCRDObjects []*unstructured.Unstructured
	for _, c := range crds {
		if c.File == nil || strings.TrimSpace(string(c.File.Data)) == "" {
			continue
		}
		docs, err := parseApplyDocsStrict(string(c.File.Data))
		if err != nil {
			return fmt.Errorf("%w: 解析 Chart crds/ 文件 %s 失败: %v", ErrMarketForbidden, c.Name, err)
		}
		allCRDObjects = append(allCRDObjects, docs...)
	}
	if len(allCRDObjects) == 0 {
		return nil
	}
	if !PrincipalHasClusterPerm(principal, normCluster, "cluster.crd.write") {
		return fmt.Errorf("%w: Chart 包含 CRD 定义，需要 cluster.crd.write 权限", ErrMarketForbidden)
	}
	for _, obj := range allCRDObjects {
		if obj == nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if !strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") || gvk.Kind != "CustomResourceDefinition" {
			return fmt.Errorf("%w: Chart crds/ 目录仅允许 CustomResourceDefinition，禁止夹带 %s", ErrMarketForbidden, gvk.String())
		}
		if isSelfProtectedKubeaObject(obj) {
			return fmt.Errorf("%w: 禁止操作带 kubea 自保护标签的平台资源", ErrMarketForbidden)
		}
	}
	return nil
}

func validateHelmCreateNamespace(ctx context.Context, normCluster string, principal *store.Principal, ns string) error {
	if PrincipalHasClusterPerm(principal, normCluster, "cluster.namespace.write") {
		return nil
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil || client == nil {
		return fmt.Errorf("%w: 无法确认命名空间 %s 是否存在，且缺少 cluster.namespace.write 权限", ErrMarketForbidden, ns)
	}
	cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, gerr := client.CoreV1().Namespaces().Get(cCtx, ns, metav1.GetOptions{}); gerr != nil {
		return fmt.Errorf("%w: 命名空间 %s 不存在或不可访问，自动创建需要 cluster.namespace.write 权限", ErrMarketForbidden, ns)
	}
	return nil
}

func validateHelmRenderedManifest(normCluster string, principal *store.Principal, targetNS, renderedYAML string) error {
	if strings.TrimSpace(renderedYAML) == "" {
		return nil
	}
	docs, err := parseApplyDocsStrict(renderedYAML)
	if err != nil {
		return fmt.Errorf("%w: 解析 Helm 渲染产物失败: %v", ErrMarketForbidden, err)
	}
	if len(docs) == 0 {
		return nil
	}
	var mapper meta.RESTMapper
	if _, m, merr := Helm.GetDynamicAndMapper(normCluster); merr == nil {
		mapper = m
	} else if K8s.RestConfigMap != nil && K8s.RestConfigMap[normCluster] != nil {
		return fmt.Errorf("无法获取集群 RESTMapper 以校验资源作用域: %w", merr)
	}
	for _, obj := range docs {
		if obj == nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if gvk.Kind == "" {
			return fmt.Errorf("%w: 渲染产物存在缺少 kind 的资源文档", ErrBadRequest)
		}
		if isForbiddenApplyGVK(gvk) {
			return fmt.Errorf("%w: 安全策略拦截，禁止非超管部署高危控制面或提权资源 (%s)", ErrMarketForbidden, gvk.String())
		}
		if isSelfProtectedKubeaObject(obj) {
			return fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的平台资源", ErrMarketForbidden)
		}
		if isApplyDocClusterScoped(obj, mapper) {
			if !PrincipalHasClusterPerm(principal, normCluster, "cluster.crd.write") {
				return fmt.Errorf("%w: 集群级资源 (%s/%s) 需要 cluster.crd.write 权限", ErrMarketForbidden, gvk.Kind, obj.GetName())
			}
			continue
		}
		docNS := strings.TrimSpace(obj.GetNamespace())
		if docNS != "" && docNS != targetNS {
			return fmt.Errorf("%w: 禁止跨命名空间部署资源 (%s/%s 目标命名空间 %s != %s)", ErrMarketForbidden, gvk.Kind, obj.GetName(), docNS, targetNS)
		}
	}
	return nil
}

func shouldCreateNamespaceForInstall(cluster string, principal *store.Principal, targetNS string) bool {
	if principal == nil {
		return false
	}
	if principal.IsSuperAdmin || principal.Breakglass {
		return true
	}
	normCluster := NormalizeClusterForRBAC(cluster)
	return PrincipalHasClusterPerm(principal, normCluster, "cluster.namespace.write")
}

func combineManifestAndHooks(manifest string, hooks []*release.Hook) string {
	var b strings.Builder
	if trimmed := strings.TrimSpace(manifest); trimmed != "" {
		b.WriteString(trimmed)
	}
	for _, h := range hooks {
		if h == nil || strings.TrimSpace(h.Manifest) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n---\n")
		}
		b.WriteString(strings.TrimSpace(h.Manifest))
	}
	return b.String()
}

func deleteManifestResourcesReverse(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, namespace, manifest string) int {
	removed := 0
	docs := splitYAMLDocuments(manifest)
	for i := len(docs) - 1; i >= 0; i-- {
		jsonBytes, err := yaml.YAMLToJSON([]byte(docs[i]))
		if err != nil || string(jsonBytes) == "null" {
			continue
		}
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(jsonBytes); err != nil || obj.GetName() == "" || obj.GroupVersionKind().Kind == "" {
			continue
		}
		gvk := obj.GroupVersionKind()
		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			continue
		}
		var resClient dynamic.ResourceInterface = dyn.Resource(mapping.Resource)
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			resClient = dyn.Resource(mapping.Resource).Namespace(firstNonEmpty(obj.GetNamespace(), namespace))
		}
		if err := resClient.Delete(ctx, obj.GetName(), metav1.DeleteOptions{}); err == nil {
			removed++
		}
	}
	return removed
}

func PatchValuesImageRef(values map[string]interface{}, repo, tag string) {
	patchEffectiveImageRef(values, nil, repo, tag)
}

func patchEffectiveImageRef(values, defaults map[string]interface{}, repo, tag string) {
	if values == nil {
		return
	}
	patchNode := func(parent, defParent map[string]interface{}) bool {
		curVal, hasCur := parent["image"]
		var defVal interface{}
		if defParent != nil {
			defVal = defParent["image"]
		}
		shape := curVal
		if !hasCur || shape == nil {
			shape = defVal
		}
		switch img := shape.(type) {
		case map[string]interface{}:
			m, ok := curVal.(map[string]interface{})
			if !ok || m == nil {
				m = map[string]interface{}{}
				if defMap, ok := defVal.(map[string]interface{}); ok {
					for k, v := range defMap {
						m[k] = v
					}
				}
				parent["image"] = m
			}
			if repo != "" {
				m["repository"] = repo
			}
			if tag != "" {
				m["tag"] = tag
			}
			return true
		case string:
			oldRepo, _, oldTag := SplitImageRef(img)
			nextRepo, nextTag := firstNonEmpty(repo, oldRepo), firstNonEmpty(tag, oldTag)
			if nextRepo != "" && nextTag != "" {
				parent["image"] = nextRepo + ":" + nextTag
				return true
			}
			if nextRepo != "" {
				parent["image"] = nextRepo
				return true
			}
		}
		return false
	}

	patched := patchNode(values, defaults)
	var defGlobal map[string]interface{}
	if defaults != nil {
		defGlobal, _ = defaults["global"].(map[string]interface{})
	}
	curGlobal, hasGlobal := values["global"].(map[string]interface{})
	if hasGlobal && patchNode(curGlobal, defGlobal) {
		patched = true
	} else if !hasGlobal && defGlobal != nil {
		if _, hasDefGlobalImg := defGlobal["image"]; hasDefGlobalImg {
			ng := map[string]interface{}{}
			if patchNode(ng, defGlobal) {
				values["global"] = ng
				patched = true
			}
		}
	}
	if !patched {
		m := map[string]interface{}{}
		if repo != "" {
			m["repository"] = repo
		}
		if tag != "" {
			m["tag"] = tag
		}
		values["image"] = m
	}
}

func ExtractValuesImageRef(values map[string]interface{}) (repo, tag string) {
	return extractEffectiveImageRef(values, nil)
}

func extractEffectiveImageRef(values, defaults map[string]interface{}) (repo, tag string) {
	readFrom := func(m map[string]interface{}) (string, string) {
		if m == nil {
			return "", ""
		}
		switch v := m["image"].(type) {
		case map[string]interface{}:
			r, _ := v["repository"].(string)
			t, _ := v["tag"].(string)
			return strings.TrimSpace(r), strings.TrimSpace(t)
		case string:
			r, _, t := SplitImageRef(v)
			return r, t
		}
		return "", ""
	}
	if r, t := readFrom(values); r != "" || t != "" {
		return r, t
	}
	if values != nil {
		if global, ok := values["global"].(map[string]interface{}); ok {
			if r, t := readFrom(global); r != "" || t != "" {
				return r, t
			}
		}
	}
	if defaults != nil {
		if r, t := readFrom(defaults); r != "" || t != "" {
			return r, t
		}
		if global, ok := defaults["global"].(map[string]interface{}); ok {
			return readFrom(global)
		}
	}
	return "", ""
}

func UnifiedTextDiff(fromFile, toFile, before, after string) string {
	if before == after {
		return ""
	}
	text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: difflib.SplitLines(before), B: difflib.SplitLines(after), FromFile: fromFile, ToFile: toFile, Context: 3})
	return text
}

func parseYAMLValuesMap(raw string) (map[string]interface{}, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]interface{}{}, nil
	}
	var m map[string]interface{}
	if err := yaml.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return nonNilValuesMap(m), nil
}

func marshalYAMLOrEmpty(m map[string]interface{}) string {
	if len(m) == 0 {
		return ""
	}
	b, _ := yaml.Marshal(m)
	return string(b)
}

func nonNilValuesMap(m map[string]interface{}) map[string]interface{} {
	if m == nil {
		return map[string]interface{}{}
	}
	return m
}

func deepCopyMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		return nil
	}
	var out map[string]interface{}
	_ = json.Unmarshal(b, &out)
	return out
}

func mergeMaps(dst, src map[string]interface{}) map[string]interface{} {
	dst = nonNilValuesMap(dst)
	for k, v := range src {
		if sm, ok := v.(map[string]interface{}); ok {
			if dm, ok2 := dst[k].(map[string]interface{}); ok2 {
				dst[k] = mergeMaps(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
	return dst
}

func coalesceMapsForSchema(defaults, overrides map[string]interface{}) map[string]interface{} {
	return mergeMaps(nonNilValuesMap(deepCopyMap(defaults)), overrides)
}

func toInt32(v interface{}) (int32, bool) {
	switch n := v.(type) {
	case int:
		return int32(n), true
	case int64:
		return int32(n), true
	case float64:
		return int32(n), true
	}
	return 0, false
}

