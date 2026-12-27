package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// stackExecOverride 仅用于服务包内单元测试注入模拟集群执行器，生产默认 nil（使用 realStackClusterExecutor）。
var stackExecOverride stackClusterExecutor

func getStackClusterExecutor() stackClusterExecutor {
	if stackExecOverride != nil {
		return stackExecOverride
	}
	return realStackClusterExecutor{}
}

func isStackChartVersion(cv *store.MarketChartVersion) bool {
	if cv == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(cv.PackageKind), "stack") {
		return true
	}
	var cm ChartStoredMeta
	if len(cv.ChartMeta) > 0 && json.Unmarshal(cv.ChartMeta, &cm) == nil {
		return strings.EqualFold(strings.TrimSpace(cm.PackageKind), "stack") ||
			strings.EqualFold(strings.TrimSpace(cm.PackageFormat), "stack")
	}
	return false
}

func parseStackSpecFromChartVersion(cv *store.MarketChartVersion) (*MarketStackSpec, error) {
	if cv == nil || !isStackChartVersion(cv) {
		return nil, fmt.Errorf("%w: 目标版本不是 Stack 多组件套装", ErrBadRequest)
	}
	raw := []byte(strings.TrimSpace(string(cv.StackSpec)))
	if len(raw) == 0 || string(raw) == "{}" {
		return nil, fmt.Errorf("%w: Chart 版本 %s 缺少 stack_spec 定义", ErrBadRequest, cv.Version)
	}
	var spec MarketStackSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("%w: 解析 stack_spec 失败: %v", ErrBadRequest, err)
	}
	spec.EnsureNonNilSlices()
	return &spec, nil
}

func parseChartStoredMeta(cv *store.MarketChartVersion) *ChartStoredMeta {
	if cv == nil || len(cv.ChartMeta) == 0 {
		return nil
	}
	var cm ChartStoredMeta
	if json.Unmarshal(cv.ChartMeta, &cm) == nil {
		return &cm
	}
	return nil
}

func (s *MarketService) loadStackAssets(ctx context.Context, cv *store.MarketChartVersion) (map[string][]byte, error) {
	key := strings.TrimSpace(cv.StackAssetsKey)
	if key == "" {
		if cm := parseChartStoredMeta(cv); cm != nil {
			key = strings.TrimSpace(cm.StackAssetsKey)
		}
	}
	if key == "" {
		return nil, fmt.Errorf("%w: Stack 版本 %s 缺少资产对象键 (stack_assets_key)", ErrBadRequest, cv.Version)
	}
	rc, _, err := s.s3().GetObject(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("从 S3 读取 Stack 资产失败: %w", err)
	}
	defer rc.Close()
	maxBytes := effectiveMaxBundleBytes()
	raw, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("%w: Stack 资产大小超出安全上限", ErrBadRequest)
	}
	return extractStackAssetsMap(raw)
}

func (s *MarketService) resolveStackAppAndChart(ctx context.Context, appIDOrSlug, chartVersionID string) (*store.MarketApp, *store.MarketChartVersion, error) {
	repo := s.repo()
	cvID := strings.TrimSpace(chartVersionID)
	var cv *store.MarketChartVersion
	var app *store.MarketApp
	if cvID != "" {
		foundCV, err := repo.GetChartVersion(ctx, cvID)
		if err != nil {
			return nil, nil, wrapMarketNotFound(err, fmt.Sprintf("Stack 版本 %s 不存在", cvID))
		}
		cv = foundCV
	}
	if strings.TrimSpace(appIDOrSlug) != "" {
		var err error
		app, err = s.resolveApp(ctx, appIDOrSlug)
		if err != nil {
			return nil, nil, err
		}
		if cv != nil && cv.AppID != app.ID {
			return nil, nil, fmt.Errorf("%w: chart_version_id %s 不属于应用 %s", ErrBadRequest, cv.ID, app.Slug)
		}
	} else if cv != nil {
		foundApp, err := repo.GetApp(ctx, cv.AppID)
		if err != nil {
			return nil, nil, wrapMarketNotFound(err, fmt.Sprintf("应用 %s 不存在", cv.AppID))
		}
		app = foundApp
	} else {
		return nil, nil, fmt.Errorf("%w: app_id 或 chart_version_id 不能为空", ErrBadRequest)
	}

	if cv == nil {
		if ver := strings.TrimSpace(app.LatestVersion); ver != "" {
			if foundCV, err := repo.GetChartVersionByAppAndVersion(ctx, app.ID, ver); err == nil && foundCV != nil {
				cv = foundCV
			}
		}
		if cv == nil {
			cvs, err := repo.ListChartVersions(ctx, app.ID)
			if err != nil {
				return nil, nil, err
			}
			cv = pickLatestChartVersion(cvs)
		}
	}
	if cv == nil {
		return nil, nil, fmt.Errorf("%w: 未找到应用 %s 的可用版本", ErrMarketNotFound, app.Slug)
	}
	return app, cv, nil
}

func collectStackSourceRegistries(spec *MarketStackSpec, cv *store.MarketChartVersion) []string {
	set := make(map[string]struct{})
	if spec != nil && spec.Images != nil {
		for _, r := range spec.Images.SourceRegistries {
			if t := strings.TrimSpace(r); t != "" {
				set[t] = struct{}{}
			}
		}
	}
	if cm := parseChartStoredMeta(cv); cm != nil {
		for _, r := range cm.SourceRegistries {
			if t := strings.TrimSpace(r); t != "" {
				set[t] = struct{}{}
			}
		}
	}
	return sortedSetKeys(set)
}

func (s *MarketService) collectEnvHintsWithExecutor(ctx context.Context, cluster string) (*MarketClusterEnvHints, kubernetes.Interface) {
	hints, _ := s.GetClusterEnvHints(ctx, cluster)
	if hints == nil {
		hints = &MarketClusterEnvHints{
			Cluster: cluster, StorageClasses: []string{}, NodeLabelKeys: []string{},
			DetectedNacosServers: []string{}, ToolImages: []MarketToolImageHint{},
		}
	}
	kubeClient, _ := getStackClusterExecutor().GetKubeClient(cluster)
	if kubeClient != nil && hints.NodeCount == 0 && hints.MasterIP == "" && len(hints.StorageClasses) == 0 {
		collectKubeEnvHints(ctx, kubeClient, hints)
	}
	return hints, kubeClient
}

func (s *MarketService) resolveClusterPullRegistry(ctx context.Context, cluster, fallbackPull string) (pullRegistry, projectPrefix string) {
	pullRegistry, projectPrefix = fallbackPull, defaultHarborProject
	if reg, err := s.RegSvc().ResolveRegistry(ctx, cluster); err == nil && reg != nil {
		pullRegistry = firstNonEmpty(reg.PullRegistry, reg.PushEndpoint, pullRegistry)
		projectPrefix = firstNonEmpty(reg.ProjectPrefix, projectPrefix)
	}
	return pullRegistry, projectPrefix
}

// PreviewStack 执行 Stack 多组件套装 Dry-Run 预览，完成参数合并、节点与冲突预检、
// 按启用步骤过滤镜像、各步骤渲染与镜像重写、RBAC 安全护栏校验与 Secret 脱敏。
func (s *MarketService) PreviewStack(ctx context.Context, req MarketStackPreviewRequest, principal *store.Principal) (*MarketStackPreviewResponse, error) {
	if _, err := s.readyRepo(); err != nil {
		return nil, err
	}
	_, cv, err := s.resolveStackAppAndChart(ctx, req.AppID, req.ChartVersionID)
	if err != nil {
		return nil, err
	}
	spec, err := parseStackSpecFromChartVersion(cv)
	if err != nil {
		return nil, err
	}
	orderedSteps, err := topoSortStackSteps(spec.Steps)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	assetsMap, err := s.loadStackAssets(ctx, cv)
	if err != nil {
		return nil, err
	}

	normCluster := normalizeMarketClusterForReleaseList(req.Cluster)
	targetNS := firstNonEmpty(strings.TrimSpace(req.Namespace), strings.TrimSpace(spec.Metadata.DefaultNamespace), "default")
	if principal == nil {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			return nil, fmt.Errorf("%w: 未认证主体禁止预览 Stack 部署", ErrMarketForbidden)
		}
	} else if !principal.IsSuperAdmin && !principal.Breakglass && !PrincipalHasNamespacePerm(principal, normCluster, targetNS, "helm.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, targetNS)
	}
	hints, kubeClient := s.collectEnvHintsWithExecutor(ctx, normCluster)
	_, evalCtx, secretVals, err := resolveStackParamsAndEvalContext(spec, req.Params, hints, targetNS)
	if err != nil {
		return nil, err
	}

	resp := &MarketStackPreviewResponse{EnvHints: hints}
	resp.EnsureNonNilSlices()

	pfChecks, pfConflicts, pfBlocked, _ := evaluateStackSpecPreflight(ctx, kubeClient, spec, hints, principal, true)
	resp.PreflightChecks = append(resp.PreflightChecks, pfChecks...)
	resp.Conflicts = append(resp.Conflicts, pfConflicts...)
	if pfBlocked {
		resp.Blocked = true
	}

	enabledMap, stepNSMap, err := evaluateStackStepSchedule(orderedSteps, evalCtx, targetNS)
	if err != nil {
		return nil, redactStackError(err, secretVals)
	}
	allArts := s.listImageArtifactsForChartVersion(ctx, cv)
	filteredArts := filterStackImageArtifacts(spec, assetsMap, allArts, enabledMap)
	sourceRegistries := collectStackSourceRegistries(spec, cv)
	pullRegistry, projectPrefix := s.resolveClusterPullRegistry(ctx, normCluster, hints.PullRegistry)
	cm := parseChartStoredMeta(cv)
	imgSyncLookup := s.buildStackImageSyncLookup(ctx, normCluster, cv.ID, filteredArts)

	var reqNodeLabels []string
	if spec.Preflight != nil {
		reqNodeLabels = spec.Preflight.RequiredNodeLabels
	}

	rbacSet := make(map[string]struct{})
	resolvedImgSet := make(map[string]MarketResolvedImage)
	var discoveredConflicts []MarketStackConflictMatch
	for idx, step := range orderedSteps {
		sp, stepExtChecks, stepConflicts, serr := s.previewSingleStackStep(ctx, stackStepRenderInput{
			Cluster: normCluster, Step: step, StepOrder: idx + 1, Enabled: enabledMap[step.ID],
			StepNS: stepNSMap[step.ID], AssetsMap: assetsMap, EvalCtx: evalCtx, KubeClient: kubeClient,
			ChartMeta: cm, FilteredArts: filteredArts, SourceRegistries: sourceRegistries,
			PullRegistry: pullRegistry, ProjectPrefix: projectPrefix, RequiredNodeLabels: reqNodeLabels,
			ValuesOverride: req.ValuesOverrides[step.ID], ImageOverrides: req.ImageOverrides,
			SecretVals: secretVals, Principal: principal,
		})
		if serr != nil {
			return nil, redactStackError(serr, secretVals)
		}
		for i := range stepConflicts {
			stepConflicts[i].Message = RedactSecretValues(stepConflicts[i].Message, secretVals...)
		}
		discoveredConflicts = append(discoveredConflicts, stepConflicts...)
		annotateStackResolvedImages(sp.ResolvedImages, imgSyncLookup)
		for _, r := range sp.RequiredRBACResources {
			rbacSet[r] = struct{}{}
		}
		for _, img := range sp.ResolvedImages {
			key := img.Workload + "|" + img.Container + "|" + img.SourceImage + "|" + img.TargetImage
			resolvedImgSet[key] = img
		}
		for _, chk := range stepExtChecks {
			if chk.Status == "warn" {
				sp.Warnings = append(sp.Warnings, RedactSecretValues(chk.Message, secretVals...))
			} else if chk.Status == "fail" {
				resp.Blocked = true
				resp.PreflightChecks = append(resp.PreflightChecks, MarketPreflightCheck{
					Name: step.ID + ":" + chk.Name, Status: chk.Status, Message: RedactSecretValues(chk.Message, secretVals...),
				})
			}
		}
		resp.Steps = append(resp.Steps, sp)
	}
	resp.Conflicts = mergeStackConflictMatches(resp.Conflicts, discoveredConflicts)

	if len(resolvedImgSet) == 0 {
		for _, art := range filteredArts {
			targetRef := art.SourceImage
			if pullRegistry != "" {
				if _, pullRef, _, _ := BuildTargetImageRefSmart(pullRegistry, pullRegistry, projectPrefix, art.SourceImage, art.ImageTag); pullRef != "" {
					targetRef = pullRef
				}
			}
			resolvedImgSet[art.ID+"|"+art.SourceImage] = MarketResolvedImage{
				SourceImage: art.SourceImage, TargetImage: targetRef, Workload: "archive",
				Rewritten: targetRef != art.SourceImage, MatchedBy: "artifact",
			}
		}
	}

	resp.RequiredRBACResources = sortedSetKeys(rbacSet)
	for _, k := range sortedJSONMapKeys(resolvedImgSet) {
		resp.ResolvedImages = append(resp.ResolvedImages, resolvedImgSet[k])
	}
	annotateStackResolvedImages(resp.ResolvedImages, imgSyncLookup)
	for _, img := range resp.ResolvedImages {
		if img.SyncSource == "evicted_unavailable" {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("镜像 %s 离线归档已被清理且其他集群无可用副本，同步可能失败", img.SourceImage))
		}
	}
	for i := range resp.PreflightChecks {
		resp.PreflightChecks[i].Message = RedactSecretValues(resp.PreflightChecks[i].Message, secretVals...)
		if resp.PreflightChecks[i].Status == "fail" {
			resp.Blocked = true
		} else if resp.PreflightChecks[i].Status == "warn" {
			resp.Warnings = append(resp.Warnings, resp.PreflightChecks[i].Message)
		}
	}
	resp.EnsureNonNilSlices()
	return resp, nil
}

func evaluateStackStepSchedule(orderedSteps []MarketStackStepSpec, evalCtx StackEvalContext, fallbackNS string) (map[string]bool, map[string]string, error) {
	enabledMap := make(map[string]bool, len(orderedSteps))
	stepNSMap := make(map[string]string, len(orderedSteps))
	for _, step := range orderedSteps {
		en, err := EvalStackBoolExpr(step.EnabledWhen, evalCtx)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: 步骤 %s enabled_when 求值失败: %v", ErrBadRequest, step.ID, err)
		}
		enabledMap[step.ID] = en
		stepNS, err := resolveStackStepNamespace(step, evalCtx, fallbackNS)
		if err != nil {
			return nil, nil, err
		}
		stepNSMap[step.ID] = stepNS
	}
	return enabledMap, stepNSMap, nil
}

// UninstallStackInstance 校验全部目标命名空间写权限后，按逆拓扑序删除 SSA 清单对象并卸载 Helm Releases，最后删除实例记录。
func (s *MarketService) UninstallStackInstance(ctx context.Context, instanceID string, principal *store.Principal, operatorID, operatorName string) error {
	_, _ = operatorID, operatorName
	repo, err := s.readyRepo()
	if err != nil {
		return err
	}
	inst, err := repo.GetStackInstance(ctx, strings.TrimSpace(instanceID))
	if err != nil {
		return wrapMarketNotFound(err, fmt.Sprintf("Stack 实例 %s 不存在", instanceID))
	}
	if inst.Status == "installing" || inst.Status == "upgrading" || inst.Status == "uninstalling" {
		return fmt.Errorf("%w: Stack 实例 %s 当前处于 %s 状态，禁止并发卸载", ErrMarketConflict, inst.InstanceName, inst.Status)
	}
	stepRuns, err := repo.ListStackStepRuns(ctx, inst.ID)
	if err != nil {
		return err
	}

	if principal == nil {
		return fmt.Errorf("%w: 未认证主体禁止卸载 Stack 实例", ErrMarketForbidden)
	}
	exec := getStackClusterExecutor()
	if !principal.IsSuperAdmin && !principal.Breakglass {
		if !PrincipalHasNamespacePerm(principal, inst.Cluster, inst.Namespace, "helm.write") {
			return fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, inst.Namespace)
		}
		for _, sr := range stepRuns {
			ns := firstNonEmpty(strings.TrimSpace(sr.TargetNamespace), inst.Namespace)
			if !PrincipalHasNamespacePerm(principal, inst.Cluster, ns, "helm.write") {
				return fmt.Errorf("%w: 缺少步骤 %s 命名空间 %s 的 helm.write 权限", ErrMarketForbidden, sr.StepID, ns)
			}
			var objs []MarketStackAppliedObject
			if len(sr.AppliedObjects) > 0 {
				_ = json.Unmarshal(sr.AppliedObjects, &objs)
			}
			for _, o := range objs {
				gvk := schema.FromAPIVersionAndKind(o.APIVersion, o.Kind)
				if isForbiddenApplyGVK(gvk) {
					return fmt.Errorf("%w: 安全策略拦截，禁止非超管卸载高危控制面或提权资源 (%s)", ErrMarketForbidden, gvk.String())
				}
				if strings.TrimSpace(o.Namespace) == "" && !PrincipalHasClusterPerm(principal, inst.Cluster, "cluster.crd.write") {
					return fmt.Errorf("%w: 清理集群级资源 %s/%s 需要 cluster.crd.write 权限", ErrMarketForbidden, o.Kind, o.Name)
				}
			}
			if sr.StepType == "helm" && strings.TrimSpace(sr.ReleaseName) != "" && sr.Status != "skipped" && sr.Status != "pending" {
				if rel, gerr := exec.GetHelmRelease(inst.Cluster, ns, sr.ReleaseName); gerr == nil && rel != nil {
					if rerr := validateHelmRenderedManifest(inst.Cluster, principal, ns, combineManifestAndHooks(rel.Manifest, rel.Hooks)); rerr != nil {
						return rerr
					}
				}
			}
		}
	}

	releaseLock, err := acquireMarketStackLock(ctx, inst.Cluster, inst.Namespace, inst.InstanceName)
	if err != nil {
		return err
	}
	defer releaseLock()

	inst.Status = "uninstalling"
	_ = repo.UpsertStackInstance(ctx, inst)

	sort.Slice(stepRuns, func(i, j int) bool {
		if stepRuns[i].StepOrder != stepRuns[j].StepOrder {
			return stepRuns[i].StepOrder > stepRuns[j].StepOrder
		}
		return stepRuns[i].StepID > stepRuns[j].StepID
	})

	for _, sr := range stepRuns {
		ns := firstNonEmpty(strings.TrimSpace(sr.TargetNamespace), inst.Namespace)
		if sr.StepType == "helm" && strings.TrimSpace(sr.ReleaseName) != "" && sr.Status != "skipped" && sr.Status != "pending" {
			if uerr := exec.UninstallHelmRelease(ctx, inst.Cluster, ns, sr.ReleaseName); uerr != nil && !errors.Is(uerr, ErrHelmReleaseNotFound) {
				inst.Status, inst.LastError = "failed", uerr.Error()
				_ = repo.UpsertStackInstance(ctx, inst)
				return uerr
			}
			if b, berr := repo.GetReleaseBindingByKey(ctx, inst.Cluster, ns, sr.ReleaseName); berr == nil && b != nil {
				_ = repo.DeleteReleaseBinding(ctx, b.ID)
			}
		}
		var objs []MarketStackAppliedObject
		if len(sr.AppliedObjects) > 0 {
			_ = json.Unmarshal(sr.AppliedObjects, &objs)
		}
		if len(objs) > 0 {
			dyn, mapper, derr := exec.GetDynamicAndMapper(inst.Cluster)
			if derr != nil {
				inst.Status, inst.LastError = "failed", derr.Error()
				_ = repo.UpsertStackInstance(ctx, inst)
				return derr
			}
			if rerr := deleteStackAppliedObjectsReverse(ctx, dyn, mapper, ns, inst.ID, objs); rerr != nil {
				inst.Status, inst.LastError = "failed", rerr.Error()
				_ = repo.UpsertStackInstance(ctx, inst)
				return rerr
			}
		}
	}
	return repo.DeleteStackInstance(ctx, inst.ID)
}

// CleanupStackConflicts 按 bundle.yaml 声明的 allow_guided_cleanup 白名单受控卸载冲突 Helm Release，并轮询等待关联 Pod 终止。
func (s *MarketService) CleanupStackConflicts(
	ctx context.Context,
	req MarketStackConflictCleanupRequest,
	principal *store.Principal,
	operatorID, operatorName string,
) (*MarketStackConflictCleanupResult, error) {
	_, _ = operatorID, operatorName
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	if !req.Confirm {
		return nil, fmt.Errorf("%w: 冲突清理必须显式确认 (confirm=true)", ErrBadRequest)
	}
	cleanNS := strings.TrimSpace(req.Namespace)
	if cleanNS == "" {
		return nil, fmt.Errorf("%w: namespace 不能为空", ErrBadRequest)
	}
	if principal == nil {
		return nil, fmt.Errorf("%w: 未认证主体禁止执行冲突清理", ErrMarketForbidden)
	}
	normCluster := normalizeMarketClusterForReleaseList(req.Cluster)
	if !principal.IsSuperAdmin && !principal.Breakglass {
		if !PrincipalHasNamespacePerm(principal, normCluster, cleanNS, "helm.write") {
			return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, cleanNS)
		}
	}

	_, cv, err := s.resolveStackAppAndChart(ctx, req.AppID, req.ChartVersionID)
	if err != nil {
		return nil, err
	}
	spec, err := parseStackSpecFromChartVersion(cv)
	if err != nil {
		return nil, err
	}

	allowedSet := make(map[string]struct{})
	if spec.Preflight != nil {
		for _, c := range spec.Preflight.Conflicts {
			if !strings.EqualFold(strings.TrimSpace(c.Type), "helm_release") || !c.AllowGuidedCleanup {
				continue
			}
			if strings.TrimSpace(c.Namespace) != cleanNS {
				continue
			}
			for _, rn := range c.ReleaseNames {
				if trimmed := strings.TrimSpace(rn); trimmed != "" {
					allowedSet[trimmed] = struct{}{}
				}
			}
		}
	}
	if len(allowedSet) == 0 {
		return nil, fmt.Errorf("%w: 命名空间 %s 未声明允许引导清理的冲突 Release", ErrBadRequest, cleanNS)
	}

	var targets []string
	if len(req.ReleaseNames) > 0 {
		seen := make(map[string]bool, len(req.ReleaseNames))
		for _, raw := range req.ReleaseNames {
			rn := strings.TrimSpace(raw)
			if rn == "" {
				continue
			}
			if _, ok := allowedSet[rn]; !ok {
				return nil, fmt.Errorf("%w: Release %s/%s 未在允许引导清理的冲突白名单中", ErrBadRequest, cleanNS, rn)
			}
			if !seen[rn] {
				seen[rn] = true
				targets = append(targets, rn)
			}
		}
		if len(targets) == 0 {
			return nil, fmt.Errorf("%w: release_names 不能为空", ErrBadRequest)
		}
	} else {
		targets = sortedSetKeys(allowedSet)
	}

	exec := getStackClusterExecutor()
	kubeClient, _ := exec.GetKubeClient(normCluster)
	existingMap := make(map[string]bool)
	if !isNilK8sClient(kubeClient) {
		if rels, lerr := Helm.ListReleases(kubeClient, cleanNS, ""); lerr == nil {
			for _, r := range rels {
				existingMap[r.Name] = true
			}
		}
	}
	for _, rn := range targets {
		if !existingMap[rn] {
			if rel, gerr := exec.GetHelmRelease(normCluster, cleanNS, rn); gerr == nil && rel != nil {
				existingMap[rn] = true
			}
		}
	}

	res := &MarketStackConflictCleanupResult{}
	res.EnsureNonNilSlices()
	for _, rn := range targets {
		if !existingMap[rn] {
			res.Skipped = append(res.Skipped, rn)
			continue
		}
		if !principal.IsSuperAdmin && !principal.Breakglass {
			if rel, gerr := exec.GetHelmRelease(normCluster, cleanNS, rn); gerr == nil && rel != nil {
				if rerr := validateHelmRenderedManifest(normCluster, principal, cleanNS, combineManifestAndHooks(rel.Manifest, rel.Hooks)); rerr != nil {
					return nil, rerr
				}
			}
		}
		if uerr := exec.UninstallHelmRelease(ctx, normCluster, cleanNS, rn); uerr != nil && !errors.Is(uerr, ErrHelmReleaseNotFound) {
			return nil, uerr
		}
		if b, berr := repo.GetReleaseBindingByKey(ctx, normCluster, cleanNS, rn); berr == nil && b != nil {
			_ = repo.DeleteReleaseBinding(ctx, b.ID)
		}
		res.Cleaned = append(res.Cleaned, rn)
		res.Deleted = append(res.Deleted, rn)
	}

	if len(res.Cleaned) > 0 && !isNilK8sClient(kubeClient) {
		if werr := waitConflictReleasePodsTerminated(ctx, kubeClient, cleanNS, res.Cleaned); werr != nil {
			return nil, werr
		}
	}

	if len(res.Cleaned) > 0 {
		res.Message = fmt.Sprintf("已在命名空间 %s 卸载冲突 Release (%s)", cleanNS, strings.Join(res.Cleaned, ", "))
	} else {
		res.Message = fmt.Sprintf("命名空间 %s 中未发现待清理的冲突 Release", cleanNS)
	}
	logger.Info("[MarketStack] 引导清理冲突 Release 完成 (cluster=%s ns=%s cleaned=%v skipped=%v operator=%s)",
		normCluster, cleanNS, res.Cleaned, res.Skipped, operatorName)
	return res, nil
}

// ListStackInstancesScoped 按主体命名空间 helm.read 权限过滤列出 Stack 实例。
func (s *MarketService) ListStackInstancesScoped(ctx context.Context, cluster, namespace, appID string, principal *store.Principal) ([]MarketStackInstanceView, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return []MarketStackInstanceView{}, err
	}
	resolvedAppID := strings.TrimSpace(appID)
	if resolvedAppID != "" {
		if app, resolveErr := s.resolveApp(ctx, resolvedAppID); resolveErr == nil && app != nil && strings.TrimSpace(app.ID) != "" {
			resolvedAppID = app.ID
		}
	}
	insts, err := repo.ListStackInstances(ctx, normalizeMarketClusterFilter(cluster), strings.TrimSpace(namespace), resolvedAppID)
	if err != nil {
		return []MarketStackInstanceView{}, err
	}
	appCache := make(map[string]*store.MarketApp)
	specCache := make(map[string]*MarketStackSpec)
	out := make([]MarketStackInstanceView, 0, len(insts))
	for _, inst := range insts {
		if strings.TrimSpace(inst.Cluster) == "" {
			inst.Cluster = NormalizeClusterForRBAC("")
		}
		if !principalCanReadRelease(principal, inst.Cluster, inst.Namespace) {
			continue
		}
		app := s.cachedLookupApp(ctx, appCache, inst.AppID)
		spec := s.cachedLookupStackSpec(ctx, specCache, inst.ChartVersionID, inst.AppID, inst.ChartVersion)
		runs, _ := repo.ListStackStepRuns(ctx, inst.ID)
		out = append(out, toStackInstanceView(inst, app, spec, runs))
	}
	return out, nil
}

// GetStackInstanceScoped 校验主体对目标实例真实 (cluster, namespace) 的 helm.read 权限后返回脱敏详情。
func (s *MarketService) GetStackInstanceScoped(ctx context.Context, instanceID string, principal *store.Principal) (*MarketStackInstanceView, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}
	inst, err := repo.GetStackInstance(ctx, strings.TrimSpace(instanceID))
	if err != nil {
		return nil, wrapMarketNotFound(err, fmt.Sprintf("Stack 实例 %s 不存在", instanceID))
	}
	if !principalCanReadRelease(principal, inst.Cluster, inst.Namespace) {
		return nil, fmt.Errorf("%w: 无权查看命名空间 %s 的 Stack 实例", ErrMarketForbidden, inst.Namespace)
	}
	app, _ := repo.GetApp(ctx, inst.AppID)
	spec := s.cachedLookupStackSpec(ctx, map[string]*MarketStackSpec{}, inst.ChartVersionID, inst.AppID, inst.ChartVersion)
	runs, err := repo.ListStackStepRuns(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	view := toStackInstanceView(*inst, app, spec, runs)
	return &view, nil
}

func (s *MarketService) cachedLookupApp(ctx context.Context, cache map[string]*store.MarketApp, appID string) *store.MarketApp {
	if app, ok := cache[appID]; ok {
		return app
	}
	app, err := s.repo().GetApp(ctx, appID)
	if err == nil {
		cache[appID] = app
		return app
	}
	cache[appID] = nil
	return nil
}

func (s *MarketService) cachedLookupStackSpec(ctx context.Context, cache map[string]*MarketStackSpec, cvID, appID, chartVer string) *MarketStackSpec {
	cacheKey := firstNonEmpty(strings.TrimSpace(cvID), strings.TrimSpace(appID)+"@"+strings.TrimSpace(chartVer))
	if cacheKey == "" || cacheKey == "@" {
		return nil
	}
	if sp, ok := cache[cacheKey]; ok {
		return sp
	}
	var cv *store.MarketChartVersion
	if strings.TrimSpace(cvID) != "" {
		cv, _ = s.repo().GetChartVersion(ctx, cvID)
	}
	if cv == nil && strings.TrimSpace(appID) != "" && strings.TrimSpace(chartVer) != "" {
		cv, _ = s.repo().GetChartVersionByAppAndVersion(ctx, appID, chartVer)
	}
	if cv != nil {
		if sp, err := parseStackSpecFromChartVersion(cv); err == nil {
			cache[cacheKey] = sp
			return sp
		}
	}
	cache[cacheKey] = nil
	return nil
}

func toStackInstanceView(inst store.MarketStackInstance, app *store.MarketApp, spec *MarketStackSpec, runs []store.MarketStackStepRun) MarketStackInstanceView {
	redactedParams := RedactStackParams(spec, decryptStackParamsFromStore(spec, inst.Params))
	stepViews := make([]MarketStackStepRunView, 0, len(runs))
	for _, r := range runs {
		var objs []MarketStackAppliedObject
		if len(r.AppliedObjects) > 0 {
			_ = json.Unmarshal(r.AppliedObjects, &objs)
		}
		sv := MarketStackStepRunView{
			ID: r.ID, InstanceID: r.InstanceID, TaskID: r.TaskID, StepID: r.StepID, StepOrder: r.StepOrder,
			StepType: r.StepType, TargetNamespace: r.TargetNamespace, ReleaseName: r.ReleaseName,
			Revision: r.Revision, Status: r.Status, AppliedObjects: objs, LogText: r.LogText, ErrorText: r.ErrorText,
			CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if r.StartedAt != nil {
			sv.StartedAt = r.StartedAt.UTC().Format(time.RFC3339)
		}
		if r.FinishedAt != nil {
			sv.FinishedAt = r.FinishedAt.UTC().Format(time.RFC3339)
		}
		sv.EnsureNonNilSlices()
		stepViews = append(stepViews, sv)
	}
	view := MarketStackInstanceView{
		ID: inst.ID, Cluster: inst.Cluster, Namespace: inst.Namespace, InstanceName: inst.InstanceName,
		AppID: inst.AppID, ChartVersionID: inst.ChartVersionID, ChartVersion: inst.ChartVersion,
		Params: redactedParams, Status: inst.Status, CurrentStep: inst.CurrentStep,
		LastTaskID: inst.LastTaskID, LastError: inst.LastError, CreatedBy: inst.CreatedBy,
		CreatedAt: inst.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: inst.UpdatedAt.UTC().Format(time.RFC3339),
		Steps: stepViews,
	}
	if app != nil {
		view.AppSlug = app.Slug
		view.DisplayName = firstNonEmpty(app.DisplayName, app.Name)
	}
	view.EnsureNonNilSlices()
	return view
}

func encryptStackParamsForStore(spec *MarketStackSpec, params map[string]interface{}) (json.RawMessage, error) {
	if len(params) == 0 {
		return json.RawMessage(`{}`), nil
	}
	cp := make(map[string]interface{}, len(params))
	for k, v := range params {
		cp[k] = v
	}
	if rt := GetHARuntime(); rt != nil && rt.Cipher != nil && spec != nil {
		for _, p := range spec.Parameters {
			if strings.EqualFold(p.Type, "secret") {
				if rawVal := strings.TrimSpace(formatStackScalar(cp[p.Name])); rawVal != "" && rawVal != RedactedSecretPlaceholder {
					enc, err := rt.Cipher.EncryptIfPlain(rawVal)
					if err != nil {
						return nil, fmt.Errorf("加密敏感参数 %s 失败: %w", p.Name, err)
					}
					cp[p.Name] = enc
				}
			}
		}
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func decryptStackParamsFromStore(spec *MarketStackSpec, raw json.RawMessage) map[string]interface{} {
	out := make(map[string]interface{})
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if rt := GetHARuntime(); rt != nil && rt.Cipher != nil && spec != nil {
		for _, p := range spec.Parameters {
			if strings.EqualFold(p.Type, "secret") {
				if s, ok := out[p.Name].(string); ok && strings.HasPrefix(s, "enc:") {
					if pt, _, err := rt.Cipher.DecryptCompat(s); err == nil {
						out[p.Name] = pt
					}
				}
			}
		}
	}
	return out
}

type redactedStackError struct {
	msg  string
	orig error
}

func (e *redactedStackError) Error() string { return e.msg }
func (e *redactedStackError) Is(target error) bool {
	return errors.Is(e.orig, target)
}

func redactStackError(err error, secretVals []string) error {
	if err == nil || len(secretVals) == 0 {
		return err
	}
	safe := RedactSecretValues(err.Error(), secretVals...)
	if safe == err.Error() {
		return err
	}
	return &redactedStackError{msg: safe, orig: err}
}

func mergeRetryOrUpgradeStackParams(spec *MarketStackSpec, prevRaw json.RawMessage, incoming map[string]interface{}) map[string]interface{} {
	merged := decryptStackParamsFromStore(spec, prevRaw)
	secretKeys := make(map[string]bool)
	if spec != nil {
		for _, p := range spec.Parameters {
			if strings.EqualFold(p.Type, "secret") {
				secretKeys[p.Name] = true
			}
		}
	}
	for k, v := range incoming {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && s == RedactedSecretPlaceholder {
			continue
		}
		if secretKeys[k] && strings.TrimSpace(formatStackScalar(v)) == "" {
			continue
		}
		merged[k] = v
	}
	return merged
}

func acquireMarketStackLock(ctx context.Context, cluster, ns, instanceName string) (func(), error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return func() {}, nil
	}
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	cleanNS, cleanInst := strings.TrimSpace(ns), strings.TrimSpace(instanceName)
	lockKey, token := store.RedisKeyMarketStackLock(normCluster, cleanNS, cleanInst), uuid.NewString()
	acquired, err := rt.Redis.AcquireLock(ctx, lockKey, token, marketReleaseLockTTL)
	if err != nil {
		return nil, fmt.Errorf("获取 Stack 分布式锁失败: %w", err)
	}
	if !acquired {
		return nil, fmt.Errorf("%w: Stack 实例 %s/%s 正在执行另一项编排任务，请稍后重试", ErrMarketConflict, cleanNS, cleanInst)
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
	return func() {
		hbCancel()
		<-hbDone
		relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = rt.Redis.ReleaseLock(relCtx, lockKey, token)
	}, nil
}
