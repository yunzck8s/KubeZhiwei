package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	stackFieldManager       = "kubea-market-stack"
	stackLabelInstance      = "kubea.io/stack-instance"
	stackLabelStep          = "kubea.io/stack-step"
	stackDefaultStepTimeout = 5 * time.Minute
)

// stackClusterExecutor 抽象集群侧 Helm / SSA / Wait 执行能力，默认绑定真实集群客户端，便于单测注入打桩。
type stackClusterExecutor interface {
	GetKubeClient(cluster string) (kubernetes.Interface, error)
	GetDynamicAndMapper(cluster string) (dynamic.Interface, meta.RESTMapper, error)
	GetHelmRelease(cluster, namespace, releaseName string) (*release.Release, error)
	InstallHelmChart(ctx context.Context, eng *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error)
	UpgradeHelmChart(ctx context.Context, eng *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error)
	UninstallHelmRelease(ctx context.Context, cluster, namespace, releaseName string) error
	WaitConditions(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, mapper meta.RESTMapper, defaultNS string, spec *MarketStackWaitSpec, logFn func(string)) error
}

type realStackClusterExecutor struct{}

func (realStackClusterExecutor) GetKubeClient(cluster string) (kubernetes.Interface, error) {
	c, err := K8s.GetClient(cluster)
	if err != nil || c == nil {
		return nil, fmt.Errorf("获取集群 %s 客户端失败: %v", cluster, err)
	}
	return c, nil
}

func (realStackClusterExecutor) GetDynamicAndMapper(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
	return Helm.GetDynamicAndMapper(cluster)
}

func (realStackClusterExecutor) GetHelmRelease(cluster, namespace, releaseName string) (*release.Release, error) {
	cfg, err := NewHelmActionConfigForCluster(cluster, namespace, nil)
	if err != nil {
		return nil, err
	}
	return action.NewGet(cfg).Run(releaseName)
}

func (realStackClusterExecutor) InstallHelmChart(ctx context.Context, eng *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error) {
	return eng.InstallRelease(ctx, req, ch, nil, logFn)
}

func (realStackClusterExecutor) UpgradeHelmChart(ctx context.Context, eng *MarketHelmEngine, req MarketDeployRequest, ch *chart.Chart, logFn func(string)) (*release.Release, error) {
	return eng.UpgradeChart(ctx, req, ch, nil, logFn)
}

func (realStackClusterExecutor) UninstallHelmRelease(ctx context.Context, cluster, namespace, releaseName string) error {
	client, err := K8s.GetClient(cluster)
	if err != nil || client == nil {
		return fmt.Errorf("获取集群 %s 客户端失败: %v", cluster, err)
	}
	dyn, mapper, _ := Helm.GetDynamicAndMapper(cluster)
	_, err = Helm.UninstallRelease(ctx, client, dyn, mapper, namespace, releaseName)
	return err
}

func (realStackClusterExecutor) WaitConditions(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, mapper meta.RESTMapper, defaultNS string, spec *MarketStackWaitSpec, logFn func(string)) error {
	return WaitStackConditions(ctx, client, dyn, mapper, defaultNS, spec, logFn)
}

func topoSortStackSteps(steps []MarketStackStepSpec) ([]MarketStackStepSpec, error) {
	if len(steps) == 0 {
		return nil, errors.New("steps 不能为空")
	}
	idxByID := make(map[string]int, len(steps))
	for i, s := range steps {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			return nil, fmt.Errorf("steps[%d].id 不能为空", i)
		}
		if _, dup := idxByID[id]; dup {
			return nil, fmt.Errorf("存在重复的步骤 id %q", id)
		}
		idxByID[id] = i
	}

	// DFS 环检测与未定义依赖校验
	state := make([]int, len(steps)) // 0=unvisited, 1=visiting, 2=visited
	var dfs func(idx int) error
	dfs = func(idx int) error {
		state[idx] = 1
		for _, rawDep := range steps[idx].DependsOn {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			depIdx, ok := idxByID[dep]
			if !ok {
				return fmt.Errorf("步骤 %s 的 depends_on 引用了不存在的步骤 %q", steps[idx].ID, dep)
			}
			if depIdx == idx {
				return fmt.Errorf("步骤 %s 不能依赖自身", steps[idx].ID)
			}
			if state[depIdx] == 1 {
				return fmt.Errorf("检测到步骤依赖环路（涉及 %s -> %s）", steps[idx].ID, dep)
			}
			if state[depIdx] == 0 {
				if err := dfs(depIdx); err != nil {
					return err
				}
			}
		}
		state[idx] = 2
		return nil
	}
	for i := range steps {
		if state[i] == 0 {
			if err := dfs(i); err != nil {
				return nil, err
			}
		}
	}

	// Kahn 拓扑排序（保持原始声明顺序作为同层优先级）
	inDeg := make([]int, len(steps))
	dependents := make([][]int, len(steps))
	for i, s := range steps {
		seenDep := make(map[int]bool)
		for _, rawDep := range s.DependsOn {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			depIdx := idxByID[dep]
			if !seenDep[depIdx] {
				seenDep[depIdx] = true
				inDeg[i]++
				dependents[depIdx] = append(dependents[depIdx], i)
			}
		}
	}

	var ready []int
	for i, d := range inDeg {
		if d == 0 {
			ready = append(ready, i)
		}
	}
	ordered := make([]MarketStackStepSpec, 0, len(steps))
	for len(ready) > 0 {
		sort.Ints(ready)
		cur := ready[0]
		ready = ready[1:]
		ordered = append(ordered, steps[cur])
		for _, nxt := range dependents[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				ready = append(ready, nxt)
			}
		}
	}
	if len(ordered) != len(steps) {
		return nil, errors.New("步骤依赖存在环路，无法完成拓扑排序")
	}
	return ordered, nil
}

func reverseStackSteps(steps []MarketStackStepSpec) []MarketStackStepSpec {
	out := make([]MarketStackStepSpec, len(steps))
	for i := range steps {
		out[i] = steps[len(steps)-1-i]
	}
	return out
}

func extractStackAssetsMap(tgzBytes []byte) (map[string][]byte, error) {
	if len(tgzBytes) == 0 {
		return nil, fmt.Errorf("%w: Stack 资产归档为空", ErrBadRequest)
	}
	gz, err := gzip.NewReader(bytes.NewReader(tgzBytes))
	if err != nil {
		return nil, fmt.Errorf("解压 Stack 资产归档失败: %w", err)
	}
	defer gz.Close()

	maxBytes := effectiveMaxBundleBytes()
	maxFiles := effectiveMaxBundleFileCount()
	tr := tar.NewReader(io.LimitReader(gz, maxBytes+1))
	out := make(map[string][]byte)
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 Stack 资产条目失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if len(out) >= maxFiles {
			return nil, fmt.Errorf("%w: Stack 资产文件数量超出上限", ErrBadRequest)
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./"))
		if clean == "." || clean == "" || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("%w: Stack 资产包含非法路径 %q", ErrBadRequest, hdr.Name)
		}
		if hdr.Size < 0 || totalBytes+hdr.Size > maxBytes {
			return nil, fmt.Errorf("%w: Stack 资产总大小超出安全上限", ErrBadRequest)
		}
		data, rerr := io.ReadAll(io.LimitReader(tr, maxBytes-totalBytes+1))
		if rerr != nil {
			return nil, rerr
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBytes {
			return nil, fmt.Errorf("%w: Stack 资产总大小超出安全上限", ErrBadRequest)
		}
		out[clean] = data
	}
	return out, nil
}

func loadHelmChartFromStackAssets(assets map[string][]byte, chartPath string) (*chart.Chart, error) {
	cleanRel, err := sanitizeKustomizeRelPath(chartPath, false)
	if err != nil {
		return nil, err
	}
	key := "charts/" + cleanRel + ".tgz"
	raw, ok := assets[key]
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("Stack 资产中缺少 Helm Chart %q (%s)", chartPath, key)
	}
	return LoadChartFromTGZBytes(raw)
}

func collectFilesFromStackAssets(assets map[string][]byte, relPath string) (map[string][]byte, error) {
	cleanRel, err := sanitizeKustomizeRelPath(relPath, false)
	if err != nil {
		return nil, err
	}
	dirPrefix := "files/" + cleanRel + "/"
	exactFile := "files/" + cleanRel
	out := make(map[string][]byte)
	for k, v := range assets {
		if strings.HasPrefix(k, dirPrefix) || k == exactFile {
			out[strings.TrimPrefix(k, "files/")] = v
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Stack 资产中缺少路径 %q", relPath)
	}
	return out, nil
}

func collectManifestYAMLFromStackAssets(assets map[string][]byte, relPath string) (string, error) {
	files, err := collectFilesFromStackAssets(assets, relPath)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		if isYAMLFileName(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "", fmt.Errorf("manifest 路径 %q 下未找到 YAML 文件", relPath)
	}
	docs := make([]string, 0, len(keys))
	for _, k := range keys {
		if s := strings.TrimSpace(string(files[k])); s != "" {
			docs = append(docs, s)
		}
	}
	return strings.Join(docs, "\n---\n"), nil
}

func resolveStackParamsAndEvalContext(
	spec *MarketStackSpec,
	userParams map[string]interface{},
	hints *MarketClusterEnvHints,
	targetNS string,
) (map[string]interface{}, StackEvalContext, []string, error) {
	evalCtx := StackEvalContext{
		ReleaseNamespace: strings.TrimSpace(targetNS),
		Params:           map[string]interface{}{},
	}
	if hints != nil {
		evalCtx.NodeCount = hints.NodeCount
		evalCtx.MasterIP = strings.TrimSpace(hints.MasterIP)
		evalCtx.DefaultStorageClass = strings.TrimSpace(hints.DefaultStorageClass)
		evalCtx.PullRegistry = strings.TrimSpace(hints.PullRegistry)
	}
	if evalCtx.ReleaseNamespace == "" && spec != nil {
		evalCtx.ReleaseNamespace = firstNonEmpty(strings.TrimSpace(spec.Metadata.DefaultNamespace), "default")
	}

	resolved := make(map[string]interface{})
	paramSpecMap := make(map[string]MarketStackParamSpec)
	if spec != nil {
		for _, p := range spec.Parameters {
			paramSpecMap[p.Name] = p
			if p.Default != nil {
				if s, ok := p.Default.(string); ok {
					val, err := EvalStackTemplateString(s, evalCtx)
					if err != nil {
						return nil, evalCtx, nil, fmt.Errorf("%w: 解析参数 %s 默认值失败: %v", ErrBadRequest, p.Name, err)
					}
					resolved[p.Name] = val
				} else {
					resolved[p.Name] = p.Default
				}
			}
		}
	}

	for k, v := range userParams {
		if v == nil {
			continue
		}
		if ps, exists := paramSpecMap[k]; exists {
			coerced, cerr := coerceStackParamValue(ps, v)
			if cerr != nil {
				return nil, evalCtx, nil, cerr
			}
			resolved[k] = coerced
		} else {
			resolved[k] = v
		}
	}
	evalCtx.Params = resolved

	var secretVals []string
	if spec != nil {
		for _, p := range spec.Parameters {
			if strings.EqualFold(p.Type, "secret") {
				if sv := strings.TrimSpace(formatStackScalar(resolved[p.Name])); sv != "" && sv != RedactedSecretPlaceholder {
					secretVals = append(secretVals, sv)
				}
			}
			visible, err := EvalStackBoolExpr(p.When, evalCtx)
			if err != nil {
				return nil, evalCtx, secretVals, fmt.Errorf("%w: 求值参数 %s 可见性条件失败: %v", ErrBadRequest, p.Name, err)
			}
			if !visible || !p.Required {
				continue
			}
			val, exists := resolved[p.Name]
			if !exists || val == nil || strings.TrimSpace(formatStackScalar(val)) == "" {
				return nil, evalCtx, secretVals, fmt.Errorf("%w: 必填参数 %s (%s) 不能为空", ErrBadRequest, p.Name, firstNonEmpty(p.Label, p.Name))
			}
		}
	}
	return resolved, evalCtx, secretVals, nil
}

func coerceStackParamValue(p MarketStackParamSpec, v interface{}) (interface{}, error) {
	switch strings.ToLower(strings.TrimSpace(p.Type)) {
	case "boolean":
		switch tv := v.(type) {
		case bool:
			return tv, nil
		case string:
			parsed, err := strconv.ParseBool(strings.TrimSpace(tv))
			if err != nil {
				return nil, fmt.Errorf("%w: 参数 %s 需要布尔值，收到 %q", ErrBadRequest, p.Name, tv)
			}
			return parsed, nil
		}
	case "number":
		switch tv := v.(type) {
		case int, int32, int64, float32, float64:
			return tv, nil
		case string:
			parsed, err := strconv.ParseFloat(strings.TrimSpace(tv), 64)
			if err != nil {
				return nil, fmt.Errorf("%w: 参数 %s 需要数值，收到 %q", ErrBadRequest, p.Name, tv)
			}
			return parsed, nil
		}
	}
	return v, nil
}

func resolveStackStepNamespace(step MarketStackStepSpec, evalCtx StackEvalContext, fallbackNS string) (string, error) {
	raw := strings.TrimSpace(step.Namespace)
	if raw == "" {
		return fallbackNS, nil
	}
	val, err := EvalStackTemplateString(raw, evalCtx)
	if err != nil {
		return "", fmt.Errorf("%w: 解析步骤 %s namespace 失败: %v", ErrBadRequest, step.ID, err)
	}
	ns := strings.TrimSpace(formatStackScalar(val))
	if ns == "" {
		return fallbackNS, nil
	}
	return ns, nil
}

func buildStackStepHelmValues(step MarketStackStepSpec, evalCtx StackEvalContext, overrideYAML string) (map[string]interface{}, string, error) {
	vals := make(map[string]interface{})
	for _, cv := range step.ConditionalValues {
		matched, err := EvalStackBoolExpr(cv.When, evalCtx)
		if err != nil {
			return nil, "", fmt.Errorf("%w: 步骤 %s conditional_values.when 求值失败: %v", ErrBadRequest, step.ID, err)
		}
		if !matched {
			continue
		}
		for _, k := range sortedJSONMapKeys(cv.Set) {
			rawVal := cv.Set[k]
			if s, ok := rawVal.(string); ok {
				resolved, serr := EvalStackTemplateString(s, evalCtx)
				if serr != nil {
					return nil, "", fmt.Errorf("%w: 步骤 %s conditional_values[%s] 模板求值失败: %v", ErrBadRequest, step.ID, k, serr)
				}
				rawVal = resolved
			}
			ApplyStackDottedSet(vals, k, rawVal)
		}
	}
	for _, k := range sortedJSONMapKeys(step.ValueBindings) {
		rawExpr := step.ValueBindings[k]
		resolved, err := EvalStackTemplateString(rawExpr, evalCtx)
		if err != nil {
			return nil, "", fmt.Errorf("%w: 步骤 %s value_bindings[%s] 模板求值失败: %v", ErrBadRequest, step.ID, k, err)
		}
		if s, ok := resolved.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		ApplyStackDottedSet(vals, k, resolved)
	}
	if strings.TrimSpace(overrideYAML) != "" {
		userMap, err := parseYAMLValuesMap(overrideYAML)
		if err != nil {
			return nil, "", fmt.Errorf("%w: 步骤 %s values_overrides 解析失败: %v", ErrBadRequest, step.ID, err)
		}
		vals = mergeMaps(vals, userMap)
	}
	return vals, marshalYAMLOrEmpty(vals), nil
}

func buildStackStepTemplateVars(step MarketStackStepSpec, evalCtx StackEvalContext) (map[string]string, error) {
	if len(step.TemplateVars) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(step.TemplateVars))
	for _, k := range sortedJSONMapKeys(step.TemplateVars) {
		resolved, err := EvalStackTemplateString(step.TemplateVars[k], evalCtx)
		if err != nil {
			return nil, fmt.Errorf("%w: 步骤 %s template_vars[%s] 求值失败: %v", ErrBadRequest, step.ID, k, err)
		}
		out[k] = formatStackScalar(resolved)
	}
	return out, nil
}

func filterStackImageArtifacts(spec *MarketStackSpec, assets map[string][]byte, allArts []store.MarketImageArtifact, enabledStepIDs map[string]bool) []store.MarketImageArtifact {
	if len(allArts) == 0 {
		return []store.MarketImageArtifact{}
	}
	if spec == nil || spec.Images == nil || len(spec.Images.Archives) == 0 {
		return append([]store.MarketImageArtifact(nil), allArts...)
	}

	var imgStepMap map[string][]string
	if raw, ok := assets[stackAssetsImageStepsEntry]; ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &imgStepMap)
	}
	unscopedFallback := false
	for _, arch := range spec.Images.Archives {
		if len(arch.Steps) == 0 {
			unscopedFallback = true
			break
		}
	}

	out := make([]store.MarketImageArtifact, 0, len(allArts))
	for _, art := range allArts {
		if len(imgStepMap) == 0 {
			out = append(out, art)
			continue
		}
		steps, found := imgStepMap[stackImageStepMapKey(art.SourceImage, art.Arch)]
		if !found {
			// 未在映射表中显式归属到特定步骤的镜像按需保留，避免漏同步
			if unscopedFallback || !hasAnyArchStepMatch(imgStepMap, art.SourceImage) {
				out = append(out, art)
			} else if steps, ok := findAnyArchStepMatch(imgStepMap, art.SourceImage); ok && stepsIntersectEnabled(steps, enabledStepIDs) {
				out = append(out, art)
			}
			continue
		}
		if len(steps) == 0 || stepsIntersectEnabled(steps, enabledStepIDs) {
			out = append(out, art)
		}
	}
	return out
}

func hasAnyArchStepMatch(m map[string][]string, sourceImage string) bool {
	prefix := strings.ToLower(strings.TrimSpace(sourceImage)) + "|"
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func findAnyArchStepMatch(m map[string][]string, sourceImage string) ([]string, bool) {
	prefix := strings.ToLower(strings.TrimSpace(sourceImage)) + "|"
	for k, v := range m {
		if strings.HasPrefix(k, prefix) {
			return v, true
		}
	}
	return nil, false
}

func stepsIntersectEnabled(steps []string, enabledStepIDs map[string]bool) bool {
	for _, s := range steps {
		if enabledStepIDs[strings.TrimSpace(s)] {
			return true
		}
	}
	return false
}

func validateStackNonHelmStepRBAC(
	ctx context.Context,
	normCluster string,
	principal *store.Principal,
	targetNS, manifestYAML string,
	createNS bool,
) error {
	if strings.TrimSpace(targetNS) == "" {
		return fmt.Errorf("%w: target namespace 不能为空", ErrBadRequest)
	}
	if principal == nil {
		return fmt.Errorf("%w: 未认证主体禁止执行 Stack 部署操作", ErrMarketForbidden)
	}
	if principal.IsSuperAdmin || principal.Breakglass {
		return nil
	}
	if !PrincipalHasNamespacePerm(principal, normCluster, targetNS, "helm.write") {
		return fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, targetNS)
	}
	if createNS {
		if err := validateHelmCreateNamespace(ctx, normCluster, principal, targetNS); err != nil {
			return err
		}
	}
	return validateHelmRenderedManifest(normCluster, principal, targetNS, manifestYAML)
}

func parseStepTimeout(raw string) time.Duration {
	if s := strings.TrimSpace(raw); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return stackDefaultStepTimeout
}

func renderStackNonHelmBaseManifest(step MarketStackStepSpec, assetsMap map[string][]byte, evalCtx StackEvalContext) (string, error) {
	var baseYAML string
	if step.Type == "kustomize" {
		files, err := collectFilesFromStackAssets(assetsMap, step.Path)
		if err != nil {
			return "", err
		}
		cleanRel, err := sanitizeKustomizeRelPath(step.Path, false)
		if err != nil {
			return "", err
		}
		baseYAML, err = RenderKustomizeInMemory(files, cleanRel)
		if err != nil {
			return "", err
		}
	} else {
		var err error
		baseYAML, err = collectManifestYAMLFromStackAssets(assetsMap, step.Path)
		if err != nil {
			return "", err
		}
	}
	tVars, err := buildStackStepTemplateVars(step, evalCtx)
	if err != nil {
		return "", err
	}
	return ApplyStackManifestTemplateVars(baseYAML, tVars), nil
}

func isNeverDeployedFailedHelmRelease(cluster, ns, relName string, rel *release.Release) bool {
	if rel == nil || rel.Info == nil {
		return false
	}
	if rel.Info.Status != release.StatusFailed && rel.Info.Status != release.StatusPendingInstall {
		return false
	}
	if rel.Version <= 1 {
		return true
	}
	cfg, err := NewHelmActionConfigForCluster(cluster, ns, nil)
	if err != nil {
		return false
	}
	hist, err := action.NewHistory(cfg).Run(relName)
	if err != nil || len(hist) == 0 {
		return false
	}
	for _, item := range hist {
		if item == nil || item.Info == nil {
			continue
		}
		if item.Info.Status == release.StatusDeployed || item.Info.Status == release.StatusSuperseded {
			return false
		}
	}
	return true
}

type stackStepRenderInput struct {
	Cluster            string
	Step               MarketStackStepSpec
	StepOrder          int
	Enabled            bool
	StepNS             string
	AssetsMap          map[string][]byte
	EvalCtx            StackEvalContext
	KubeClient         kubernetes.Interface
	ChartMeta          *ChartStoredMeta
	FilteredArts       []store.MarketImageArtifact
	SourceRegistries   []string
	PullRegistry       string
	ProjectPrefix      string
	RequiredNodeLabels []string
	ValuesOverride     string
	ImageOverrides     map[string]string
	SecretVals         []string
	Principal          *store.Principal
}

func (s *MarketService) previewSingleStackStep(ctx context.Context, in stackStepRenderInput) (MarketStackStepPreview, []MarketPreflightCheck, []MarketStackConflictMatch, error) {
	sp := MarketStackStepPreview{
		StepID:          in.Step.ID,
		StepOrder:       in.StepOrder,
		StepType:        in.Step.Type,
		Enabled:         in.Enabled,
		DependsOn:       nonNilStrings(in.Step.DependsOn),
		TargetNamespace: in.StepNS,
		ReleaseName:     in.Step.ReleaseName,
		ChartPath:       in.Step.ChartPath,
		Path:            in.Step.Path,
	}
	sp.EnsureNonNilSlices()
	if !in.Enabled {
		return sp, nil, nil, nil
	}

	eng := s.helmEngine()
	var renderedYAML, prevManifest string
	var stepExtChecks []MarketPreflightCheck
	var stepConflicts []MarketStackConflictMatch

	switch in.Step.Type {
	case "helm":
		ch, err := loadHelmChartFromStackAssets(in.AssetsMap, in.Step.ChartPath)
		if err != nil {
			return sp, nil, nil, err
		}
		effVals, effValsYAML, err := buildStackStepHelmValues(in.Step, in.EvalCtx, in.ValuesOverride)
		if err != nil {
			return sp, nil, nil, err
		}
		effVals, _ = eng.alignChartValuesForCluster(ctx, in.Cluster, in.StepNS, ch, in.ChartMeta, effVals, nil)
		if alignedYAML := marshalYAMLOrEmpty(effVals); alignedYAML != "" {
			effValsYAML = alignedYAML
		}
		sp.EffectiveValuesYAML = RedactSecretValues(effValsYAML, in.SecretVals...)

		rewritePR := &MarketImageRewritePostRenderer{
			PullRegistry:     in.PullRegistry,
			ProjectPrefix:    in.ProjectPrefix,
			SourceRegistries: in.SourceRegistries,
			Artifacts:        in.FilteredArts,
			ImageOverrides:   in.ImageOverrides,
			Resolved:         make([]MarketResolvedImage, 0),
		}
		mode := "install"
		actionCfg, _ := NewHelmActionConfigForCluster(in.Cluster, in.StepNS, nil)
		if existingRel, gerr := getStackClusterExecutor().GetHelmRelease(in.Cluster, in.StepNS, in.Step.ReleaseName); gerr == nil && existingRel != nil {
			if !isNeverDeployedFailedHelmRelease(in.Cluster, in.StepNS, in.Step.ReleaseName, existingRel) {
				mode = "upgrade_chart"
				prevManifest = existingRel.Manifest
			}
		}
		manifest, fullWithHooks, dryErr := eng.renderDryRunManifestWithHooks(actionCfg, in.Cluster, mode, in.StepNS, in.Step.ReleaseName, ch, effVals, rewritePR)
		if dryErr != nil {
			return sp, nil, nil, redactStackError(fmt.Errorf("步骤 %s Helm Dry-Run 失败: %w", in.Step.ID, dryErr), in.SecretVals)
		}
		if rerr := validateHelmChartAndManifestWithOptions(ctx, in.Cluster, in.Principal, in.StepNS, ch, fullWithHooks, in.Step.CreateNamespace, in.Step.UpgradeCRDs); rerr != nil {
			return sp, nil, nil, rerr
		}
		renderedYAML = manifest
		sp.ResolvedImages = rewritePR.Resolved
		extRes := RunExtendedPreflightChecks(ctx, in.KubeClient, in.StepNS, in.Step.ReleaseName, fullWithHooks, in.RequiredNodeLabels)
		sp.RequiredRBACResources = extRes.RequiredRBACResources
		stepExtChecks = extRes.Checks
		if dyn, mapper, derr := getStackClusterExecutor().GetDynamicAndMapper(in.Cluster); derr == nil && dyn != nil && mapper != nil {
			if ownChk, ownConflicts := checkHelmManifestOwnershipConflicts(ctx, in.KubeClient, dyn, mapper, mode, in.StepNS, in.Step.ReleaseName, manifest, ch); ownChk != nil {
				stepExtChecks = append(stepExtChecks, *ownChk)
				stepConflicts = append(stepConflicts, ownConflicts...)
			}
			if !in.Step.UpgradeCRDs && len(ch.CRDObjects()) > 0 {
				if crdChk := buildStaleCRDPreflightCheck(computeChartCRDDiffs(ctx, dyn, mapper, ch), false); crdChk != nil {
					stepExtChecks = append(stepExtChecks, *crdChk)
				}
			}
		}

	case "kustomize", "manifest":
		templated, err := renderStackNonHelmBaseManifest(in.Step, in.AssetsMap, in.EvalCtx)
		if err != nil {
			return sp, nil, nil, err
		}
		rewritten, resolvedImgs, _, rwErr := RewriteManifestImages(templated, in.PullRegistry, in.ProjectPrefix, in.SourceRegistries, in.FilteredArts, in.ImageOverrides)
		if rwErr != nil {
			return sp, nil, nil, rwErr
		}
		if rerr := validateStackNonHelmStepRBAC(ctx, in.Cluster, in.Principal, in.StepNS, rewritten, in.Step.CreateNamespace); rerr != nil {
			return sp, nil, nil, rerr
		}
		renderedYAML = rewritten
		sp.ResolvedImages = resolvedImgs
		extRes := RunExtendedPreflightChecks(ctx, in.KubeClient, in.StepNS, in.Step.ID, rewritten, in.RequiredNodeLabels)
		sp.RequiredRBACResources = extRes.RequiredRBACResources
		stepExtChecks = extRes.Checks
	}

	safeRendered := RedactSecretValues(RedactManifestSecrets(renderedYAML), in.SecretVals...)
	safePrev := RedactSecretValues(RedactManifestSecrets(prevManifest), in.SecretVals...)
	sp.RenderedManifest = safeRendered
	sp.ManifestDiff = UnifiedTextDiff("current-manifest.yaml", "target-manifest.yaml", safePrev, safeRendered)
	sp.EnsureNonNilSlices()
	return sp, stepExtChecks, stepConflicts, nil
}

func (s *MarketService) executeSingleStackStep(
	stepCtx context.Context,
	exec stackClusterExecutor,
	inst *store.MarketStackInstance,
	task *store.MarketReleaseTask,
	app *store.MarketApp,
	cv *store.MarketChartVersion,
	step MarketStackStepSpec,
	stepNS string,
	stepRun *store.MarketStackStepRun,
	assetsMap map[string][]byte,
	evalCtx StackEvalContext,
	cm *ChartStoredMeta,
	syncTargets []store.MarketImageArtifact,
	sourceRegistries []string,
	pullRegistry, projectPrefix string,
	valuesOverrides, imageOverrides map[string]string,
	secretVals []string,
	principal *store.Principal,
	operatorName string,
	stepLogFn func(string),
) error {
	repo := s.repo()
	eng := s.helmEngine()
	var stepErr error

	switch step.Type {
	case "helm":
		stepLogFn(fmt.Sprintf("开始部署 Helm Release %s/%s", stepNS, step.ReleaseName))
		ch, cerr := loadHelmChartFromStackAssets(assetsMap, step.ChartPath)
		if cerr != nil {
			stepErr = cerr
			break
		}
		_, effValsYAML, verr := buildStackStepHelmValues(step, evalCtx, valuesOverrides[step.ID])
		if verr != nil {
			stepErr = verr
			break
		}
		deployReq := MarketDeployRequest{
			Cluster: inst.Cluster, Namespace: stepNS, ReleaseName: step.ReleaseName,
			AppID: app.ID, ChartVersion: cv.Version, ImageOverrides: imageOverrides,
			ValuesYAML: effValsYAML, UpgradeCRDs: step.UpgradeCRDs, Principal: principal,
			Artifacts: syncTargets, ChartStoredMeta: cm,
		}
		var rel *release.Release
		if exRel, gerr := exec.GetHelmRelease(inst.Cluster, stepNS, step.ReleaseName); gerr == nil && exRel != nil {
			if isNeverDeployedFailedHelmRelease(inst.Cluster, stepNS, step.ReleaseName, exRel) {
				stepLogFn(fmt.Sprintf("检测到首次安装失败的残留 Helm Release %s/%s (rev=%d status=%s)，先自动清理后重新安装", stepNS, step.ReleaseName, exRel.Version, exRel.Info.Status))
				if uerr := exec.UninstallHelmRelease(stepCtx, inst.Cluster, stepNS, step.ReleaseName); uerr != nil &&
					!errors.Is(uerr, ErrHelmReleaseNotFound) && !errors.Is(uerr, driver.ErrReleaseNotFound) {
					stepErr = fmt.Errorf("清理首次安装失败的 Helm Release %s/%s 失败: %w", stepNS, step.ReleaseName, uerr)
					break
				}
				rel, stepErr = exec.InstallHelmChart(stepCtx, eng, deployReq, ch, stepLogFn)
			} else {
				rel, stepErr = exec.UpgradeHelmChart(stepCtx, eng, deployReq, ch, stepLogFn)
			}
		} else {
			rel, stepErr = exec.InstallHelmChart(stepCtx, eng, deployReq, ch, stepLogFn)
		}
		if stepErr == nil {
			if rel != nil {
				stepRun.Revision = rel.Version
			} else if stepRun.Revision == 0 {
				stepRun.Revision = 1
			}
			var exBind *store.MarketReleaseBinding
			if b, berr := repo.GetReleaseBindingByKey(stepCtx, inst.Cluster, stepNS, step.ReleaseName); berr == nil {
				exBind = b
			}
			binding, _ := s.buildUpdatedReleaseBinding(stepCtx, repo, "", task.ID, exBind, app, cv, deployReq, "install", operatorName, rel)
			binding.ValuesYAML = RedactSecretValues(binding.ValuesYAML, secretVals...)
			_ = repo.UpsertReleaseBinding(stepCtx, binding)
		}

	case "kustomize", "manifest":
		stepLogFn(fmt.Sprintf("开始应用 %s 清单到命名空间 %s", step.Type, stepNS))
		templated, terr := renderStackNonHelmBaseManifest(step, assetsMap, evalCtx)
		if terr != nil {
			stepErr = terr
			break
		}
		rewritten, _, _, rwErr := RewriteManifestImages(templated, pullRegistry, projectPrefix, sourceRegistries, syncTargets, imageOverrides)
		if rwErr != nil {
			stepErr = rwErr
			break
		}
		kubeClient, _ := exec.GetKubeClient(inst.Cluster)
		dyn, mapper, derr := exec.GetDynamicAndMapper(inst.Cluster)
		if derr != nil {
			stepErr = derr
			break
		}
		applied, aerr := applyStackManifestSSA(stepCtx, dyn, mapper, kubeClient, principal, inst.Cluster, stepNS, inst.ID, step.ID, rewritten, step.CreateNamespace)
		if len(applied) > 0 {
			var prev []MarketStackAppliedObject
			if len(stepRun.AppliedObjects) > 0 {
				_ = json.Unmarshal(stepRun.AppliedObjects, &prev)
			}
			merged := mergeStackAppliedObjects(prev, applied)
			if b, merr := json.Marshal(merged); merr == nil {
				stepRun.AppliedObjects = b
			}
		}
		if aerr != nil {
			stepErr = aerr
			break
		}
		stepLogFn(fmt.Sprintf("SSA 应用完成（共 %d 个对象）", len(applied)))
	}

	if stepErr == nil && step.Wait != nil && len(step.Wait.Conditions) > 0 {
		stepLogFn("等待步骤就绪门控...")
		kubeClient, _ := exec.GetKubeClient(inst.Cluster)
		dyn, mapper, _ := exec.GetDynamicAndMapper(inst.Cluster)
		stepErr = exec.WaitConditions(stepCtx, kubeClient, dyn, mapper, stepNS, step.Wait, stepLogFn)
	}
	return stepErr
}
