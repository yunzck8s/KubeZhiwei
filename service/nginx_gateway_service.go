package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func getNginxGatewaySingleton() *NginxGatewayService {
	nginxGatewayMu.Lock()
	defer nginxGatewayMu.Unlock()
	return NginxGateway
}

// ListInstances 扫描目标集群全命名空间的 nginx-proxy Helm Release，按主体 helm.read 权限过滤。
func (s *NginxGatewayService) ListInstances(ctx context.Context, cluster string, principal *store.Principal) ([]NginxGatewayInstanceSummary, error) {
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	releases, err := s.listNginxProxyReleasesInNamespace(ctx, normCluster, "")
	if err != nil {
		return nil, err
	}
	dsByNS := listDaemonSetsByNamespace(ctx, client)
	items := make([]NginxGatewayInstanceSummary, 0, len(releases))
	for _, rel := range releases {
		if !principalCanReadNginxGateway(principal, normCluster, rel.Namespace) {
			continue
		}
		items = append(items, buildNginxGatewaySummary(ctx, client, normCluster, rel, dsByNS[rel.Namespace]))
	}
	return items, nil
}

// GetDetail 获取单个 nginx-proxy 实例的完整结构化配置、渲染结果、TLS 同步状态与漂移告警。
func (s *NginxGatewayService) GetDetail(ctx context.Context, cluster, namespace, releaseName string, principal *store.Principal) (*NginxGatewayDetail, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(cluster)), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanReadNginxGateway(principal, normCluster, ns) {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.read 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	rel, err := getNginxProxyRelease(ctx, client, ns, relName)
	if err != nil {
		return nil, err
	}
	chartDefaults := map[string]interface{}{}
	if rel.Chart != nil && rel.Chart.Values != nil {
		chartDefaults = rel.Chart.Values
	}
	effective := CoalesceHelmValues(chartDefaults, rel.Config)
	spec := DecodeNginxGatewayConfig(effective)
	normalizeNginxGatewayConfigSpec(&spec)

	ds, _ := findNginxProxyDaemonSet(ctx, client, ns, relName)
	var dsList []appsv1.DaemonSet
	if ds != nil {
		dsList = []appsv1.DaemonSet{*ds}
	}
	summary := buildNginxGatewaySummary(ctx, client, normCluster, rel, dsList)
	var tlsStatus NginxTLSSyncStatus
	if summary.TLSSyncStatus != nil {
		tlsStatus = *summary.TLSSyncStatus
	}
	nginxConf, defaultConf := ExtractNginxConfsFromManifest(rel.Manifest)

	driftWarnings := []string{}
	if dyn, mapper, merr := Helm.GetDynamicAndMapper(normCluster); merr == nil && dyn != nil && mapper != nil && rel.Manifest != "" {
		driftWarnings = detectManifestLiveDrift(ctx, dyn, mapper, ns, rel.Manifest)
	}
	if driftWarnings == nil {
		driftWarnings = []string{}
	}
	chartDefaultLocations := map[string][]NginxChartDefaultLocation{}
	chartDefaultLocationsError := ""
	chartDefaultLocationsWarnings := []string{}
	locations, baselineWarns, baseErr := renderNginxGatewayChartDefaultLocations(normCluster, rel)
	if baseErr != nil {
		chartDefaultLocationsError = baseErr.Error()
		chartDefaultLocationsWarnings = nonNilStrings(baselineWarns)
	} else {
		chartDefaultLocations = locations
		// 基线归属告警独立于 drift_warnings 透出，避免被误读为外部手工漂移
		chartDefaultLocationsWarnings = nonNilStrings(baselineWarns)
	}
	return &NginxGatewayDetail{
		Summary:                       summary,
		Config:                        spec,
		ValuesYAML:                    marshalYAMLOrEmpty(rel.Config),
		DefaultValuesYAML:             marshalYAMLOrEmpty(chartDefaults),
		RenderedNginxConf:             nginxConf,
		RenderedDefaultConf:           defaultConf,
		RenderedManifest:              RedactManifestSecrets(rel.Manifest),
		TLSSyncStatus:                 tlsStatus,
		DriftWarnings:                 driftWarnings,
		CanWrite:                      principalCanWriteNginxGateway(principal, normCluster, ns, "helm.write"),
		ChartDefaultLocations:         chartDefaultLocations,
		ChartDefaultLocationsError:    chartDefaultLocationsError,
		ChartDefaultLocationsWarnings: chartDefaultLocationsWarnings,
	}, nil
}

// Preview 执行结构化或 Raw Values 变更的 Helm Dry-Run 预览、配置 Diff、预检及 Pod 沙箱 nginx -t 校验。
func (s *NginxGatewayService) Preview(ctx context.Context, req NginxGatewayPreviewRequest) (*NginxGatewayPreviewResponse, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanWriteNginxGateway(req.Principal, normCluster, ns, "helm.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	existingRel, err := getNginxProxyRelease(ctx, client, ns, relName)
	if err != nil {
		return nil, err
	}
	if err := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); err != nil {
		return nil, err
	}

	nextOverrides, effectiveVals, spec, err := resolveDesiredNginxValues(existingRel, req.Mode, req.Config, req.ValuesYAML)
	if err != nil {
		return nil, err
	}
	renderedManifest, renderedWithHooks, dryErr := renderNginxProxyUpgradeDryRun(normCluster, ns, relName, existingRel, nextOverrides)
	if dryErr == nil {
		if err := validateNginxGatewayManifest(ctx, normCluster, req.Principal, ns, renderedWithHooks); err != nil {
			return nil, err
		}
	}

	prevNginxConf, prevDefaultConf := ExtractNginxConfsFromManifest(existingRel.Manifest)
	nextNginxConf, nextDefaultConf := ExtractNginxConfsFromManifest(renderedManifest)
	checks := runNginxGatewayPreflight(ctx, client, ns, relName, spec)
	if dryErr != nil {
		checks = append(checks, NginxPreflightItem{Name: "helm_dry_run", Status: "fail", Category: "helm", Message: dryErr.Error()})
	} else {
		checks = append(checks, NginxPreflightItem{Name: "helm_dry_run", Status: "pass", Category: "helm", Message: "Helm Dry-Run 渲染通过"})
	}

	var sandboxRes *NginxPreflightItem
	if !req.SkipSandboxTest && dryErr == nil {
		restCfg, _ := K8s.GetRestConfig(normCluster)
		sb := s.runSandboxNginxTest(ctx, client, restCfg, normCluster, ns, relName, nextNginxConf, nextDefaultConf)
		sandboxRes = &sb
	}

	driftWarnings := []string{}
	if dyn, mapper, merr := Helm.GetDynamicAndMapper(normCluster); merr == nil && dyn != nil && mapper != nil && existingRel.Manifest != "" {
		driftWarnings = detectManifestLiveDrift(ctx, dyn, mapper, ns, existingRel.Manifest)
	}

	canApply := dryErr == nil
	for _, c := range checks {
		if c.Status == "fail" {
			canApply = false
		}
	}
	if sandboxRes != nil && sandboxRes.Status == "fail" {
		canApply = false
	}
	return &NginxGatewayPreviewResponse{
		ValuesDiff:          UnifiedTextDiff("current-values.yaml", "target-values.yaml", marshalYAMLOrEmpty(existingRel.Config), marshalYAMLOrEmpty(nextOverrides)),
		NginxConfDiff:       UnifiedTextDiff("current/nginx.conf", "target/nginx.conf", prevNginxConf, nextNginxConf),
		DefaultConfDiff:     UnifiedTextDiff("current/default.conf", "target/default.conf", prevDefaultConf, nextDefaultConf),
		ManifestDiff:        UnifiedTextDiff("current-manifest.yaml", "target-manifest.yaml", RedactManifestSecrets(existingRel.Manifest), RedactManifestSecrets(renderedManifest)),
		EffectiveValuesYAML: marshalYAMLOrEmpty(effectiveVals),
		RenderedNginxConf:   nextNginxConf,
		RenderedDefaultConf: nextDefaultConf,
		PreflightChecks:     checks,
		DriftWarnings:       nonNilStrings(driftWarnings),
		SandboxNginxTest:    sandboxRes,
		CanApply:            canApply,
	}, nil
}

// Apply 在持 Release 分布式锁与预检/沙箱校验通过后提交 Helm 升级，并按需滚动重载 DaemonSet。
func (s *NginxGatewayService) Apply(ctx context.Context, req NginxGatewayApplyRequest) (*NginxGatewayApplyResponse, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanWriteNginxGateway(req.Principal, normCluster, ns, "helm.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}

	var specOut, prevSpecOut NginxGatewayConfigSpec
	var warnings []string
	upgradedRel, err := withMarketReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		existingRel, gerr := getNginxProxyRelease(ctx, client, ns, relName)
		if gerr != nil {
			return nil, gerr
		}
		if cerr := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); cerr != nil {
			return nil, cerr
		}
		prevSpecOut = DecodeNginxGatewayConfig(CoalesceHelmValues(chartValuesOrEmpty(existingRel.Chart), existingRel.Config))
		nextOverrides, _, spec, rerr := resolveDesiredNginxValues(existingRel, req.Mode, req.Config, req.ValuesYAML)
		if rerr != nil {
			return nil, rerr
		}
		specOut = spec
		renderedManifest, renderedWithHooks, dryErr := renderNginxProxyUpgradeDryRun(normCluster, ns, relName, existingRel, nextOverrides)
		if dryErr != nil {
			return nil, fmt.Errorf("%w: Helm 模板渲染失败: %v", ErrBadRequest, dryErr)
		}
		if verr := validateNginxGatewayManifest(ctx, normCluster, req.Principal, ns, renderedWithHooks); verr != nil {
			return nil, verr
		}
		for _, c := range runNginxGatewayPreflight(ctx, client, ns, relName, spec) {
			if c.Status == "fail" {
				return nil, fmt.Errorf("%w: 预检失败 (%s): %s", ErrBadRequest, c.Name, c.Message)
			}
			if c.Status == "warn" {
				warnings = append(warnings, c.Message)
			}
		}
		if !req.SkipSandboxTest {
			nextNginxConf, nextDefaultConf := ExtractNginxConfsFromManifest(renderedManifest)
			restCfg, _ := K8s.GetRestConfig(normCluster)
			sb := s.runSandboxNginxTest(ctx, client, restCfg, normCluster, ns, relName, nextNginxConf, nextDefaultConf)
			if sb.Status == "fail" {
				return nil, fmt.Errorf("%w: 沙箱 nginx -t 校验失败: %s", ErrBadRequest, sb.Message)
			}
			if sb.Status == "warn" {
				warnings = append(warnings, sb.Message)
			}
		}
		cfg, cfgErr := NewHelmActionConfigForCluster(normCluster, ns, nil)
		if cfgErr != nil {
			return nil, cfgErr
		}
		upg := action.NewUpgrade(cfg)
		upg.Namespace, upg.Timeout = ns, marketHelmTimeout
		upg.ResetValues, upg.ReuseValues, upg.ResetThenReuseValues = true, false, false
		upg.PostRenderer = &nginxGatewayPostRenderer{ctx: ctx, cluster: normCluster, principal: req.Principal, targetNS: ns}
		return upg.RunWithContext(ctx, relName, existingRel.Chart, nextOverrides)
	})
	if err != nil {
		return nil, err
	}

	reloaded := false
	prevBound := ExtractBoundSecretNames(CollectSiteCertBindings(ns, relName, prevSpecOut.Sites, true))
	nextBound := ExtractBoundSecretNames(CollectSiteCertBindings(ns, relName, specOut.Sites, true))
	if req.ReloadDaemonSet {
		fp, _, _ := ComputeBoundCertsFingerprint(ctx, client, ns, nextBound)
		if _, rerr := s.reloadDaemonSetInternal(ctx, normCluster, ns, relName, fp); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("配置已应用，但滚动重启 DaemonSet 失败: %v", rerr))
		} else {
			reloaded = true
		}
	} else if !equalStringSlices(prevBound, nextBound) {
		syncObservedFingerprintAfterReleaseChange(ctx, client, ns, relName, nextBound)
	}
	status := "deployed"
	if upgradedRel.Info != nil && upgradedRel.Info.Status != "" {
		status = upgradedRel.Info.Status.String()
	}
	return &NginxGatewayApplyResponse{
		Revision: upgradedRel.Version, Status: status, Reloaded: reloaded, Warnings: nonNilStrings(warnings),
	}, nil
}

// GetHistory 查询指定 nginx-proxy Release 的全部 Helm 历史版本。
func (s *NginxGatewayService) GetHistory(ctx context.Context, cluster, namespace, releaseName string, principal *store.Principal) ([]HelmReleaseSummary, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(cluster)), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanReadNginxGateway(principal, normCluster, ns) {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.read 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	if _, err := getNginxProxyRelease(ctx, client, ns, relName); err != nil {
		return nil, err
	}
	detail, err := Helm.GetReleaseDetail(client, ns, relName)
	if err != nil {
		return nil, err
	}
	if detail.History == nil {
		return []HelmReleaseSummary{}, nil
	}
	return detail.History, nil
}

// Rollback 将 nginx-proxy Release 回滚至指定历史修订版本（校验预期修订号与目标 Manifest 安全边界）。
func (s *NginxGatewayService) Rollback(ctx context.Context, req NginxGatewayRollbackRequest) (*NginxGatewayApplyResponse, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(req.Cluster)), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.ReleaseName)
	if ns == "" || relName == "" || req.Revision <= 0 {
		return nil, fmt.Errorf("%w: namespace、release_name 与 revision 必填", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanWriteNginxGateway(req.Principal, normCluster, ns, "helm.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	var prevBound []string
	rel, err := withMarketReleaseLock(ctx, normCluster, ns, relName, func() (*release.Release, error) {
		existingRel, gerr := getNginxProxyRelease(ctx, client, ns, relName)
		if gerr != nil {
			return nil, gerr
		}
		if cerr := checkExpectedRevision(existingRel, req.ExpectedRevision, ns, relName); cerr != nil {
			return nil, cerr
		}
		prevSpec := DecodeNginxGatewayConfig(CoalesceHelmValues(chartValuesOrEmpty(existingRel.Chart), existingRel.Config))
		prevBound = ExtractBoundSecretNames(CollectSiteCertBindings(ns, relName, prevSpec.Sites, true))
		targetRel, terr := getNginxProxyReleaseRevision(ctx, client, ns, relName, req.Revision)
		if terr != nil {
			return nil, terr
		}
		if verr := validateNginxGatewayManifest(ctx, normCluster, req.Principal, ns, combineManifestAndHooks(targetRel.Manifest, targetRel.Hooks)); verr != nil {
			return nil, verr
		}
		restCfg, rerr := K8s.GetRestConfig(normCluster)
		if rerr != nil || restCfg == nil {
			return nil, fmt.Errorf("获取集群 RestConfig 失败: %w", rerr)
		}
		if err := helmSDKRollbackWithConfig(restCfg, ns, relName, req.Revision); err != nil {
			return nil, err
		}
		return getNginxProxyRelease(ctx, client, ns, relName)
	})
	if err != nil {
		return nil, err
	}
	if rel != nil {
		nextSpec := DecodeNginxGatewayConfig(CoalesceHelmValues(chartValuesOrEmpty(rel.Chart), rel.Config))
		nextBound := ExtractBoundSecretNames(CollectSiteCertBindings(ns, relName, nextSpec.Sites, true))
		if !equalStringSlices(prevBound, nextBound) {
			syncObservedFingerprintAfterReleaseChange(ctx, client, ns, relName, nextBound)
		}
	}
	status := "deployed"
	if rel != nil && rel.Info != nil && rel.Info.Status != "" {
		status = rel.Info.Status.String()
	}
	rev := req.Revision
	if rel != nil {
		rev = rel.Version
	}
	return &NginxGatewayApplyResponse{Revision: rev, Status: status, Reloaded: false, Warnings: []string{}}, nil
}

// ReloadDaemonSet 手动触发 nginx-proxy DaemonSet 零中断滚动重载并刷新 TLS 指纹注解。
func (s *NginxGatewayService) ReloadDaemonSet(ctx context.Context, cluster, namespace, releaseName string, principal *store.Principal) (*NginxGatewayReloadResponse, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(cluster)), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	if ns == "" || relName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return nil, err
	}
	if !principalCanWriteNginxGateway(principal, normCluster, ns, "helm.write", "workload.write") {
		return nil, fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 或 workload.write 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	rel, err := getNginxProxyRelease(ctx, client, ns, relName)
	if err != nil {
		return nil, err
	}
	spec := DecodeNginxGatewayConfig(CoalesceHelmValues(chartValuesOrEmpty(rel.Chart), rel.Config))
	bound := ExtractBoundSecretNames(CollectSiteCertBindings(ns, relName, spec.Sites, true))
	fp, _, _ := ComputeBoundCertsFingerprint(ctx, client, ns, bound)
	restartedAt, err := s.reloadDaemonSetInternal(ctx, normCluster, ns, relName, fp)
	if err != nil {
		return nil, err
	}
	ds, _ := findNginxProxyDaemonSet(ctx, client, ns, relName)
	dsName := relName
	if ds != nil {
		dsName = ds.Name
	}
	return &NginxGatewayReloadResponse{RestartedAt: restartedAt, TLSFingerprint: fp, DaemonSetName: dsName}, nil
}

// SetAutoReload 切换 nginx-proxy DaemonSet 上的 kubea.io/tls-auto-reload 注解。
func (s *NginxGatewayService) SetAutoReload(ctx context.Context, cluster, namespace, releaseName string, enabled bool, principal *store.Principal) error {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(cluster)), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	if ns == "" || relName == "" {
		return fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	if err := validateReleaseTargetName(relName); err != nil {
		return err
	}
	if !principalCanWriteNginxGateway(principal, normCluster, ns, "helm.write", "workload.write") {
		return fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 或 workload.write 权限", ErrMarketForbidden, ns)
	}
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return errors.New("获取集群客户端失败: client 不可用")
	}
	if _, err := getNginxProxyRelease(ctx, client, ns, relName); err != nil {
		return err
	}
	ds, err := findNginxProxyDaemonSet(ctx, client, ns, relName)
	if err != nil {
		return err
	}
	if isProtectedKubeaLabels(ds.Labels) && (principal == nil || (!principal.IsSuperAdmin && !principal.Breakglass)) {
		return fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的 DaemonSet", ErrMarketForbidden)
	}
	val := "true"
	if !enabled {
		val = "false"
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{
			"annotations": map[string]string{NginxTLSAutoReloadAnnotation: val},
		},
	})
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = client.AppsV1().DaemonSets(ns).Patch(pCtx, ds.Name, types.StrategicMergePatchType, payload, metav1.PatchOptions{})
	return err
}

func (s *NginxGatewayService) reloadDaemonSetInternal(ctx context.Context, cluster, namespace, releaseName, tlsFingerprint string) (string, error) {
	normCluster, ns, relName := K8s.Normalize(strings.TrimSpace(cluster)), strings.TrimSpace(namespace), strings.TrimSpace(releaseName)
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return "", fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return "", errors.New("获取集群客户端失败: client 不可用")
	}
	ds, err := findNginxProxyDaemonSet(ctx, client, ns, relName)
	if err != nil {
		return "", err
	}
	if isProtectedKubeaLabels(ds.Labels) {
		return "", fmt.Errorf("%w: 禁止重载带 kubea 自保护标签的 DaemonSet", ErrMarketForbidden)
	}
	restartedAt := time.Now().UTC().Format(time.RFC3339)
	tmplAnns := map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt}
	metaAnns := map[string]string{}
	if strings.TrimSpace(tlsFingerprint) != "" {
		tmplAnns[NginxTLSFingerprintAnnotation] = tlsFingerprint
		metaAnns[NginxTLSObservedFingerprintAnnotation] = tlsFingerprint
	}
	patchBody := map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"annotations": tmplAnns},
			},
		},
	}
	if len(metaAnns) > 0 {
		patchBody["metadata"] = map[string]interface{}{"annotations": metaAnns}
	}
	payload, _ := json.Marshal(patchBody)
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := client.AppsV1().DaemonSets(ns).Patch(pCtx, ds.Name, types.StrategicMergePatchType, payload, metav1.PatchOptions{}); err != nil {
		return "", fmt.Errorf("滚动重启 DaemonSet %s/%s 失败: %w", ns, ds.Name, err)
	}
	return restartedAt, nil
}

func (s *NginxGatewayService) listNginxProxyReleasesInNamespace(ctx context.Context, cluster, namespace string) ([]*release.Release, error) {
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	client, err := K8s.GetClient(normCluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %w", err)
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	lCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := client.CoreV1().Secrets(strings.TrimSpace(namespace)).List(lCtx, metav1.ListOptions{LabelSelector: "owner=helm"})
	if err != nil {
		return nil, fmt.Errorf("查询 Helm Release Secret 失败: %w", err)
	}
	grouped := make(map[string][]corev1.Secret)
	for _, sec := range list.Items {
		name := sec.Labels["name"]
		if name == "" {
			continue
		}
		key := sec.Namespace + "/" + name
		grouped[key] = append(grouped[key], sec)
	}
	out := make([]*release.Release, 0, len(grouped))
	for _, secs := range grouped {
		best := pickBestHelmSecret(secs)
		if best == nil {
			continue
		}
		rel, derr := decodeHelmSecretToRelease(best)
		if derr != nil || rel == nil || rel.Chart == nil || rel.Chart.Metadata == nil {
			continue
		}
		if rel.Chart.Metadata.Name == nginxProxyChartName {
			out = append(out, rel)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

type nginxGatewayPostRenderer struct {
	ctx       context.Context
	cluster   string
	principal *store.Principal
	targetNS  string
}

func (p *nginxGatewayPostRenderer) Run(rendered *bytes.Buffer) (*bytes.Buffer, error) {
	if rendered == nil {
		return &bytes.Buffer{}, nil
	}
	manifest := rendered.String()
	if err := validateNginxGatewayManifest(p.ctx, p.cluster, p.principal, p.targetNS, manifest); err != nil {
		return nil, err
	}
	return bytes.NewBufferString(manifest), nil
}

// validateNginxGatewayManifest 复用 Market 安全边界：阻断高危 GVK、自保护对象、未授权集群级资源，
// 非超管仅允许在其具备 service.write 或 helm.write 的目标命名空间部署跨命名空间 core/v1 Service，禁止其他跨命名空间资源。
func validateNginxGatewayManifest(ctx context.Context, cluster string, principal *store.Principal, targetNS, renderedYAML string) error {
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
	if strings.TrimSpace(renderedYAML) == "" {
		return nil
	}
	docs, err := parseApplyDocsStrict(renderedYAML)
	if err != nil {
		return fmt.Errorf("%w: 解析 Helm 渲染产物失败: %v", ErrMarketForbidden, err)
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
		if docNS != "" && docNS != ns {
			if isCoreV1HeadlessService(gvk, obj) && (PrincipalHasNamespacePerm(principal, normCluster, docNS, "service.write") || PrincipalHasNamespacePerm(principal, normCluster, docNS, "helm.write")) {
				continue
			}
			return fmt.Errorf("%w: 禁止跨命名空间部署资源 (%s/%s 目标命名空间 %s != %s)", ErrMarketForbidden, gvk.Kind, obj.GetName(), docNS, ns)
		}
	}
	return nil
}

func isCoreV1HeadlessService(gvk schema.GroupVersionKind, obj *unstructured.Unstructured) bool {
	if gvk.Group != "" || (gvk.Version != "" && gvk.Version != "v1") || gvk.Kind != "Service" || obj == nil {
		return false
	}
	clusterIP, _, _ := unstructured.NestedString(obj.Object, "spec", "clusterIP")
	return strings.EqualFold(strings.TrimSpace(clusterIP), "None")
}

func principalCanReadNginxGateway(p *store.Principal, cluster, ns string) bool {
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	return PrincipalHasNamespacePerm(p, cluster, ns, "helm.read")
}

func principalCanWriteNginxGateway(p *store.Principal, cluster, ns string, perms ...string) bool {
	if p == nil {
		return false
	}
	if p.IsSuperAdmin || p.Breakglass {
		return true
	}
	for _, perm := range perms {
		if PrincipalHasNamespacePerm(p, cluster, ns, perm) {
			return true
		}
	}
	return false
}

func resolveDesiredNginxValues(existingRel *release.Release, mode string, cfg *NginxGatewayConfigSpec, rawYAML string) (overrides, effective map[string]interface{}, spec NginxGatewayConfigSpec, err error) {
	chartDefaults := chartValuesOrEmpty(existingRel.Chart)
	if strings.TrimSpace(mode) == "raw_values" {
		parsed, perr := parseYAMLValuesMap(rawYAML)
		if perr != nil {
			return nil, nil, spec, fmt.Errorf("%w: values_yaml 解析失败: %v", ErrBadRequest, perr)
		}
		overrides = parsed
		effective = CoalesceHelmValues(chartDefaults, overrides)
		spec = DecodeNginxGatewayConfig(effective)
		normalizeNginxGatewayConfigSpec(&spec)
		return overrides, effective, spec, nil
	}
	if cfg == nil {
		return nil, nil, spec, fmt.Errorf("%w: structured 模式必须提供 config", ErrBadRequest)
	}
	spec = *cfg
	normalizeNginxGatewayConfigSpec(&spec)
	overrides, err = EncodeNginxGatewayOverrides(chartDefaults, existingRel.Config, spec)
	if err != nil {
		return nil, nil, spec, err
	}
	effective = CoalesceHelmValues(chartDefaults, overrides)
	return overrides, effective, spec, nil
}

func renderNginxProxyUpgradeDryRun(cluster, ns, relName string, existingRel *release.Release, vals map[string]interface{}) (manifest, fullWithHooks string, err error) {
	memDriver := driver.NewMemory()
	relCopy := *existingRel
	relCopy.Info = &release.Info{Status: release.StatusDeployed}
	_ = memDriver.Create(fmt.Sprintf("%s.v%d", relName, existingRel.Version), &relCopy)
	cfg := &action.Configuration{
		Releases:     storage.Init(memDriver),
		KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
		Capabilities: resolveClusterHelmCapabilities(cluster, nil),
		Log:          func(string, ...interface{}) {},
	}
	upg := action.NewUpgrade(cfg)
	upg.Namespace, upg.DryRun, upg.DryRunOption = ns, true, "client"
	upg.ResetValues, upg.ReuseValues, upg.ResetThenReuseValues = true, false, false
	rel, uerr := upg.Run(relName, existingRel.Chart, vals)
	if uerr != nil {
		return "", "", uerr
	}
	return rel.Manifest, combineManifestAndHooks(rel.Manifest, rel.Hooks), nil
}

func buildNginxGatewaySummary(ctx context.Context, client kubernetes.Interface, cluster string, rel *release.Release, nsDS []appsv1.DaemonSet) NginxGatewayInstanceSummary {
	effective := CoalesceHelmValues(chartValuesOrEmpty(rel.Chart), rel.Config)
	spec := DecodeNginxGatewayConfig(effective)
	chartName, chartVer, appVer := nginxProxyChartName, "", ""
	if rel.Chart != nil && rel.Chart.Metadata != nil {
		chartName = firstNonEmpty(rel.Chart.Metadata.Name, chartName)
		chartVer, appVer = rel.Chart.Metadata.Version, rel.Chart.Metadata.AppVersion
	}
	status, updated := "", ""
	if rel.Info != nil {
		status = rel.Info.Status.String()
		if !rel.Info.LastDeployed.IsZero() {
			updated = rel.Info.LastDeployed.UTC().Format(time.RFC3339)
		}
	}
	dsName, img := rel.Name, ""
	var desired, ready, available int32
	var matchedDS *appsv1.DaemonSet
	autoReload := true
	for i := range nsDS {
		d := &nsDS[i]
		if d.Labels["app.kubernetes.io/instance"] == rel.Name || d.Name == rel.Name {
			matchedDS = d
			dsName = d.Name
			desired, ready, available = d.Status.DesiredNumberScheduled, d.Status.NumberReady, d.Status.NumberAvailable
			if d.Annotations != nil && d.Annotations[NginxTLSAutoReloadAnnotation] == "false" {
				autoReload = false
			}
			if len(d.Spec.Template.Spec.Containers) > 0 {
				img = d.Spec.Template.Spec.Containers[0].Image
			}
			break
		}
	}
	bound := ExtractBoundSecretNames(CollectSiteCertBindings(rel.Namespace, rel.Name, spec.Sites, true))
	tlsSync := EvaluateTLSSyncStatusWithDS(ctx, client, rel.Namespace, rel.Name, bound, matchedDS)
	return NginxGatewayInstanceSummary{
		Cluster: cluster, Namespace: rel.Namespace, ReleaseName: rel.Name,
		Chart: chartName, ChartVersion: chartVer, AppVersion: appVer, Revision: rel.Version,
		Status: status, Updated: updated, DaemonSetName: dsName,
		DesiredPods: desired, ReadyPods: ready, AvailablePods: available,
		AutoReloadEnabled: autoReload, ServiceType: spec.Params.ServiceType, HealthPort: spec.Params.HealthPort,
		SiteCount: len(spec.Sites), UpstreamCount: len(spec.Upstreams), TLSSyncStatus: &tlsSync,
		Image: img, Warnings: []string{},
	}
}

func validateReleaseTargetName(relName string) error {
	trimmed := strings.TrimSpace(relName)
	if len(trimmed) > 53 || !reDNS1123Subdomain.MatchString(trimmed) {
		return fmt.Errorf("%w: release_name=%q 非法（须符合 DNS-1123 且长度不超过 53）", ErrBadRequest, relName)
	}
	return nil
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func syncObservedFingerprintAfterReleaseChange(ctx context.Context, client kubernetes.Interface, ns, relName string, nextBound []string) {
	ds, err := findNginxProxyDaemonSet(ctx, client, ns, relName)
	if err != nil || ds == nil {
		return
	}
	fp := ""
	if len(nextBound) > 0 {
		var fpErr error
		fp, _, fpErr = ComputeBoundCertsFingerprint(ctx, client, ns, nextBound)
		if fpErr != nil || fp == "" {
			return
		}
	}
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = seedDaemonSetObservedFingerprint(sCtx, client, ns, ds.Name, fp)
}

func getNginxProxyRelease(ctx context.Context, client kubernetes.Interface, ns, relName string) (*release.Release, error) {
	lCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sel := labels.SelectorFromSet(labels.Set{"owner": "helm", "name": relName}).String()
	list, err := client.CoreV1().Secrets(ns).List(lCtx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, fmt.Errorf("获取 Helm Release 失败: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, ErrHelmReleaseNotFound
	}
	best := pickBestHelmSecret(list.Items)
	rel, err := decodeHelmSecretToRelease(best)
	if err != nil || rel == nil {
		return nil, fmt.Errorf("解析 Helm Release %s/%s 失败: %v", ns, relName, err)
	}
	if rel.Chart == nil || rel.Chart.Metadata == nil || rel.Chart.Metadata.Name != nginxProxyChartName {
		return nil, fmt.Errorf("%w: Release %s/%s 不是 %s 实例", ErrBadRequest, ns, relName, nginxProxyChartName)
	}
	return rel, nil
}

func getNginxProxyReleaseRevision(ctx context.Context, client kubernetes.Interface, ns, relName string, rev int) (*release.Release, error) {
	lCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sel := labels.SelectorFromSet(labels.Set{"owner": "helm", "name": relName}).String()
	list, err := client.CoreV1().Secrets(ns).List(lCtx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		rel, derr := decodeHelmSecretToRelease(&list.Items[i])
		if derr == nil && rel != nil && rel.Version == rev {
			return rel, nil
		}
	}
	return nil, fmt.Errorf("%w: 未找到 Release %s/%s 的历史版本 v%d", ErrMarketNotFound, ns, relName, rev)
}

func decodeHelmSecretToRelease(sec *corev1.Secret) (*release.Release, error) {
	if sec == nil {
		return nil, errors.New("helm secret nil")
	}
	raw, ok := sec.Data["release"]
	if !ok || len(raw) == 0 {
		return nil, errors.New("helm secret missing release data")
	}
	decMap, err := decodeHelmReleaseData(string(raw))
	if err != nil {
		return nil, err
	}
	jb, err := json.Marshal(decMap)
	if err != nil {
		return nil, err
	}
	var rel release.Release
	if err := json.Unmarshal(jb, &rel); err != nil {
		return nil, err
	}
	if rel.Namespace == "" {
		rel.Namespace = sec.Namespace
	}
	return &rel, nil
}

func listDaemonSetsByNamespace(ctx context.Context, client kubernetes.Interface) map[string][]appsv1.DaemonSet {
	dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res := make(map[string][]appsv1.DaemonSet)
	list, err := client.AppsV1().DaemonSets("").List(dCtx, metav1.ListOptions{})
	if err != nil {
		return res
	}
	for _, ds := range list.Items {
		res[ds.Namespace] = append(res[ds.Namespace], ds)
	}
	return res
}

func findNginxProxyDaemonSet(ctx context.Context, client kubernetes.Interface, ns, releaseName string) (*appsv1.DaemonSet, error) {
	dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, selSet := range []labels.Set{
		{"app.kubernetes.io/name": nginxProxyChartName, "app.kubernetes.io/instance": releaseName},
		{"app.kubernetes.io/instance": releaseName},
	} {
		list, err := client.AppsV1().DaemonSets(ns).List(dCtx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(selSet).String()})
		if err == nil && len(list.Items) > 0 {
			return &list.Items[0], nil
		}
	}
	ds, err := client.AppsV1().DaemonSets(ns).Get(dCtx, releaseName, metav1.GetOptions{})
	if err == nil && ds != nil {
		return ds, nil
	}
	return nil, fmt.Errorf("%w: 未找到 DaemonSet %s/%s", ErrWorkloadNotFound, ns, releaseName)
}

func chartValuesOrEmpty(ch *chart.Chart) map[string]interface{} {
	if ch != nil && ch.Values != nil {
		return ch.Values
	}
	return map[string]interface{}{}
}
