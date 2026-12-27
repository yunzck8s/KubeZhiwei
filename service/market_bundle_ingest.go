package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ParseUploadedBundleWithOptions 解析离线包、多变体 Chart、原生 K8s YAML 合成 Chart、binary 中间件包或 tool_image 工具镜像。
func ParseUploadedBundleWithOptions(archivePath, separateChartPath string, separateImagePaths []string, meta MarketUploadMetadata) (*ParsedMarketBundle, error) {
	tmpDir, err := os.MkdirTemp("", "kubea-market-bundle-*")
	if err != nil {
		return nil, fmt.Errorf("创建临时解包目录失败: %w", err)
	}
	res := &ParsedMarketBundle{
		TempDir:          tmpDir,
		RuntimeType:      "k8s",
		PackageFormat:    "helm",
		Variants:         make([]ParsedChartVariant, 0),
		SourceRegistries: make([]string, 0),
		Images:           make([]ParsedMarketImage, 0),
		Warnings:         make([]string, 0),
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			res.Cleanup()
		}
	}()

	var imageTarPaths []string
	var singleChartTGZ string
	if strings.TrimSpace(archivePath) != "" {
		if isDockerOrOCITar(archivePath) {
			imgs, perr := ParseImageTar(archivePath)
			if perr != nil {
				return nil, fmt.Errorf("%w: 解析镜像归档失败: %v", ErrBadRequest, perr)
			}
			res.Images = append(res.Images, imgs...)
			res.IsImageOnly = true
			if shouldTreatAsToolImage(meta, nil) {
				populateToolImageBundle(res, meta, archivePath)
			} else {
				res.PackageFormat = "image_only"
			}
			cleanupOnErr = false
			return res, nil
		}
		extractDir := filepath.Join(tmpDir, "extracted")
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return nil, err
		}
		if err := extractBundleSafe(archivePath, extractDir); err != nil {
			return nil, err
		}
		rootDir := unwrapSingleTopDir(extractDir)
		if err := parseExtractedArchiveBundle(res, rootDir, extractDir, archivePath, meta); err != nil {
			return nil, err
		}
	} else {
		if strings.TrimSpace(separateChartPath) != "" {
			if !isGzipArchiveFile(separateChartPath) && !strings.HasSuffix(strings.ToLower(separateChartPath), ".tgz") {
				return nil, fmt.Errorf("%w: 分离上传的 Chart 仅支持 .tgz/.tar.gz 格式", ErrBadRequest)
			}
			singleChartTGZ = separateChartPath
		}
		imageTarPaths = append(imageTarPaths, separateImagePaths...)
		if err := parseImageTarsIntoBundle(res, imageTarPaths); err != nil {
			return nil, err
		}
		if singleChartTGZ == "" {
			if len(res.Images) == 0 {
				return nil, fmt.Errorf("%w: 离线包中未发现有效的 Helm Chart (Chart.yaml) 或镜像归档 (.tar)", ErrBadRequest)
			}
			res.IsImageOnly = true
			if shouldTreatAsToolImage(meta, nil) {
				populateToolImageBundle(res, meta, "")
			} else {
				res.PackageFormat = "image_only"
			}
		} else {
			loaded, lerr := loadChartFromTGZSafe(singleChartTGZ)
			if lerr != nil {
				return nil, fmt.Errorf("%w: 加载 Helm Chart 失败: %v", ErrBadRequest, lerr)
			}
			vName := firstNonEmpty(strings.ToLower(strings.TrimSpace(meta.Variant)), "default")
			v, verr := buildParsedChartVariant(DiscoveredChartCandidate{
				Variant: vName, VariantLabel: defaultVariantLabel(vName), ChartTGZ: singleChartTGZ,
			}, loaded, res.Images, nil, "helm", true)
			if verr != nil {
				return nil, verr
			}
			res.Variants = append(res.Variants, v)
			mirrorPrimaryVariantToBundle(res)
		}
	}

	if err := validateBundleManifestConsistency(res, singleChartTGZ); err != nil {
		return nil, err
	}
	appendSingleImageAppVersionWarning(res)
	cleanupOnErr = false
	return res, nil
}

func parseExtractedArchiveBundle(res *ParsedMarketBundle, rootDir, extractDir, archivePath string, meta MarketUploadMetadata) error {
	var err error
	if res.DeployDefaults, err = loadOptionalJSONMapStrict(rootDir, extractDir, "deploy.json"); err != nil {
		return err
	}
	metaV2, err := LoadBundleMetaV2Strict(rootDir, extractDir)
	if err != nil {
		return err
	}
	res.BundleMetaV2 = metaV2
	res.BundleMeta = metaV2.ParsedBundleMeta

	hooksDir := rootDir
	hooksSpec := DiscoverBundleHooks(rootDir)
	if hooksSpec == nil && rootDir != extractDir {
		if alt := DiscoverBundleHooks(extractDir); alt != nil {
			hooksSpec = alt
			hooksDir = extractDir
		}
	}
	if hooksSpec != nil {
		tgz, perr := PackHooksArchive(hooksDir, hooksSpec)
		if perr != nil {
			return perr
		}
		res.HooksSpec = hooksSpec
		res.HooksArchiveTGZ = tgz
	}

	if err := parseImageTarsIntoBundle(res, discoverImageTars(rootDir, extractDir)); err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(metaV2.Kind), "stack") {
		return parseStackBundle(res, rootDir, extractDir, meta)
	}

	binSpec := DetectBinaryMiddlewareSpec(rootDir, extractDir, res.DeployDefaults)
	if binSpec != nil || strings.EqualFold(strings.TrimSpace(metaV2.RuntimeType), "binary") || strings.EqualFold(strings.TrimSpace(meta.RuntimeType), "binary") {
		if binSpec == nil {
			binSpec = &MarketBinaryMiddlewareSpec{
				MiddlewareType: normalizeBinaryMiddlewareType(firstNonEmpty(metaV2.DisplayName, filepath.Base(rootDir))),
				ServicePorts:   []int{},
				RestartUnits:   []string{},
			}
		}
		populateBinaryBundle(res, rootDir, archivePath, meta, metaV2, binSpec)
		return nil
	}

	effChartPath := firstNonEmpty(strings.TrimSpace(meta.ChartPath), strings.TrimSpace(res.BundleMeta.ChartPath))
	candidates, err := DiscoverAllChartsInDir(rootDir, extractDir, effChartPath, metaV2.Variants)
	if err != nil {
		return err
	}
	if len(candidates) > 0 {
		res.RuntimeType = "k8s"
		res.PackageFormat = "helm"
		for _, cand := range candidates {
			if len(candidates) == 1 && cand.Variant == "default" && strings.TrimSpace(meta.Variant) != "" {
				cand.Variant = strings.ToLower(strings.TrimSpace(meta.Variant))
				cand.VariantLabel = defaultVariantLabel(cand.Variant)
			}
			if cand.ChartDir != "" {
				if derr := DeduplicateSubchartsInDir(cand.ChartDir); derr != nil {
					return derr
				}
			}
			var loaded *chart.Chart
			if cand.ChartDir != "" {
				loaded, err = loader.LoadDir(cand.ChartDir)
			} else {
				loaded, err = loadChartFromTGZSafe(cand.ChartTGZ)
			}
			if err != nil {
				return fmt.Errorf("%w: 加载 Helm Chart (%s) 失败: %v", ErrBadRequest, cand.Variant, err)
			}
			v, verr := buildParsedChartVariant(cand, loaded, res.Images, metaV2.Preflight, "helm", true)
			if verr != nil {
				return verr
			}
			res.Variants = append(res.Variants, v)
		}
		mirrorPrimaryVariantToBundle(res)
		return nil
	}

	synthCh, synthRelPath, synthErr := SynthesizeChartFromManifestDir(rootDir, extractDir, filepath.Base(archivePath), res.BundleMeta, res.Images)
	if synthErr != nil {
		return synthErr
	}
	if synthCh != nil {
		res.RuntimeType = "k8s"
		res.PackageFormat = "manifest_synth"
		vName := firstNonEmpty(strings.ToLower(strings.TrimSpace(meta.Variant)), "default")
		v, verr := buildParsedChartVariant(DiscoveredChartCandidate{
			Variant: vName, VariantLabel: defaultVariantLabel(vName), RelPath: synthRelPath,
		}, synthCh, res.Images, metaV2.Preflight, "manifest_synth", false)
		if verr != nil {
			return verr
		}
		res.Variants = append(res.Variants, v)
		mirrorPrimaryVariantToBundle(res)
		return nil
	}

	if len(res.Images) > 0 {
		res.IsImageOnly = true
		if shouldTreatAsToolImage(meta, metaV2) {
			populateToolImageBundle(res, meta, archivePath)
		} else {
			res.PackageFormat = "image_only"
		}
		return nil
	}

	return fmt.Errorf("%w: 离线包中未发现有效的 Helm Chart (Chart.yaml)、K8s YAML 清单或镜像归档 (.tar)", ErrBadRequest)
}

func parseImageTarsIntoBundle(res *ParsedMarketBundle, imageTarPaths []string) error {
	seenImg := make(map[string]ParsedMarketImage)
	for _, imgTar := range imageTarPaths {
		imgs, err := ParseImageTar(imgTar)
		if err != nil {
			return fmt.Errorf("%w: 解析镜像包 %s 失败: %v", ErrBadRequest, filepath.Base(imgTar), err)
		}
		for _, img := range imgs {
			key := strings.ToLower(img.ImageName + ":" + img.ImageTag + "|" + img.Arch)
			if prev, dup := seenImg[key]; dup {
				if prev.Digest != "" && img.Digest != "" && prev.Digest != img.Digest {
					return fmt.Errorf("%w: 离线包内存在同 Tag 同架构但摘要冲突的镜像 %s:%s (%s)", ErrMarketConflict, img.ImageName, img.ImageTag, img.Arch)
				}
				continue
			}
			seenImg[key] = img
			res.Images = append(res.Images, img)
		}
	}
	return nil
}

// NormalizeStackChartVersion 校验并规范化 Stack 子 Chart 版本号（允许前导 v/V 前缀如 v1.18.6 -> 1.18.6，仍要求主体符合严格 SemVer 2.0）。
func NormalizeStackChartVersion(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if _, err := semver.StrictNewVersion(s); err == nil {
		return s, true
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if trimmed == "" || trimmed == s {
		return "", false
	}
	if _, err := semver.StrictNewVersion(trimmed); err == nil {
		return trimmed, true
	}
	return "", false
}

func buildParsedChartVariant(
	cand DiscoveredChartCandidate,
	ch *chart.Chart,
	images []ParsedMarketImage,
	declaredPreflight *MarketBundlePreflightSpec,
	pkgFormat string,
	strictAppVersion bool,
) (ParsedChartVariant, error) {
	return BuildParsedChartVariantWithOptions(cand, ch, images, declaredPreflight, pkgFormat, strictAppVersion, false)
}

// BuildParsedChartVariantWithOptions 解析并打包单个 Chart 变体，allowVPrefix=true 时允许 Stack 子 Chart 携带前导 v（如 v1.18.6）并归一化为标准 SemVer 2.0。
func BuildParsedChartVariantWithOptions(
	cand DiscoveredChartCandidate,
	ch *chart.Chart,
	images []ParsedMarketImage,
	declaredPreflight *MarketBundlePreflightSpec,
	pkgFormat string,
	strictAppVersion bool,
	allowVPrefix bool,
) (ParsedChartVariant, error) {
	if ch == nil || ch.Metadata == nil {
		return ParsedChartVariant{}, fmt.Errorf("%w: Chart.yaml 元数据缺失", ErrBadRequest)
	}
	chartName := strings.TrimSpace(ch.Metadata.Name)
	chartVer := strings.TrimSpace(ch.Metadata.Version)
	appVer := strings.TrimSpace(ch.Metadata.AppVersion)
	if appVer == "" && (!strictAppVersion || len(images) > 0) {
		appVer = ResolveEffectiveAppVersion(ch.Metadata, images)
	}
	if chartName == "" || chartVer == "" || appVer == "" {
		return ParsedChartVariant{}, fmt.Errorf("%w: Chart.yaml 的 name、version 与 appVersion 均不能为空", ErrBadRequest)
	}
	if strings.ContainsAny(chartName, "/\\ \t\r\n") || chartName == "." || chartName == ".." {
		return ParsedChartVariant{}, fmt.Errorf("%w: Chart.yaml name %q 非法", ErrBadRequest, chartName)
	}
	if allowVPrefix {
		normVer, ok := NormalizeStackChartVersion(chartVer)
		if !ok {
			return ParsedChartVariant{}, fmt.Errorf("%w: Chart.yaml version %q 不是合法的 SemVer 2.0 版本号", ErrBadRequest, chartVer)
		}
		chartVer = normVer
	} else if _, err := semver.StrictNewVersion(chartVer); err != nil {
		return ParsedChartVariant{}, fmt.Errorf("%w: Chart.yaml version %q 不是合法的 SemVer 2.0 版本号: %v", ErrBadRequest, chartVer, err)
	}

	var defaultVals, schemaJSON, questionsYAML, readmeMD string
	for _, rf := range ch.Raw {
		if rf == nil {
			continue
		}
		switch strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(rf.Name, "\\", "/")), "./")) {
		case "values.yaml":
			defaultVals = string(rf.Data)
		case "values.schema.json":
			schemaJSON = string(rf.Data)
		case "questions.yaml", "questions.yml":
			questionsYAML = string(rf.Data)
		case "readme.md":
			readmeMD = string(rf.Data)
		}
	}
	if defaultVals == "" && len(ch.Values) > 0 {
		if b, err := yaml.Marshal(ch.Values); err == nil {
			defaultVals = string(b)
		}
	}
	if schemaJSON == "" && len(ch.Schema) > 0 {
		schemaJSON = string(ch.Schema)
	}
	if strings.TrimSpace(schemaJSON) != "" {
		var schemaObj map[string]interface{}
		if err := json.Unmarshal([]byte(schemaJSON), &schemaObj); err != nil || schemaObj == nil {
			return ParsedChartVariant{}, fmt.Errorf("%w: values.schema.json 必须是合法的 JSON 对象", ErrBadRequest)
		}
	}
	tgz, err := NormalizeChartToDeterministicTGZFull(ch, true)
	if err != nil {
		return ParsedChartVariant{}, fmt.Errorf("标准化打包 Helm Chart 失败: %w", err)
	}
	nsKey, srcRegs, scs, nodeLabels, rbacRes := SniffChartEnvMetadata(ch)
	preflight := mergePreflightSpecs(declaredPreflight, scs, nodeLabels, rbacRes)
	variantName := firstNonEmpty(strings.TrimSpace(cand.Variant), "default")
	return ParsedChartVariant{
		Variant:              variantName,
		VariantLabel:         firstNonEmpty(strings.TrimSpace(cand.VariantLabel), defaultVariantLabel(variantName)),
		ChartName:            chartName,
		ChartVersion:         chartVer,
		AppVersion:           appVer,
		ChartPath:            cand.RelPath,
		Description:          ch.Metadata.Description,
		HomeURL:              ch.Metadata.Home,
		IconURL:              ch.Metadata.Icon,
		ChartTGZ:             tgz,
		ChartContentSHA256:   sha256Prefixed(tgz),
		TemplateDigest:       ComputeChartTemplateDigestFull(ch),
		NonImageValuesDigest: ComputeNonImageValuesDigest(defaultVals),
		DefaultValuesYAML:    defaultVals,
		ValuesSchemaJSON:     schemaJSON,
		QuestionsYAML:        questionsYAML,
		ReadmeMD:             readmeMD,
		PackageFormat:        pkgFormat,
		PreflightSpec:        preflight,
		SourceRegistries:     nonNilStrings(srcRegs),
		NamespaceValueKey:    nsKey,
	}, nil
}

func mergePreflightSpecs(declared *MarketBundlePreflightSpec, scs, labels, rbac []string) *MarketBundlePreflightSpec {
	var declLabels, declSCs, declRBAC []string
	if declared != nil {
		declLabels = declared.RequiredNodeLabels
		declSCs = declared.DetectedStorageClasses
		declRBAC = declared.DetectedRBACResources
	}
	mergedLabels := appendDeduplicatedServers(declLabels, labels)
	mergedSCs := appendDeduplicatedServers(declSCs, scs)
	mergedRBAC := appendDeduplicatedServers(declRBAC, rbac)
	if len(mergedLabels) == 0 && len(mergedSCs) == 0 && len(mergedRBAC) == 0 && declared == nil {
		return nil
	}
	return &MarketBundlePreflightSpec{
		RequiredNodeLabels:     nonNilStrings(mergedLabels),
		DetectedStorageClasses: nonNilStrings(mergedSCs),
		DetectedRBACResources:  nonNilStrings(mergedRBAC),
	}
}

func mirrorPrimaryVariantToBundle(res *ParsedMarketBundle) {
	if res == nil || len(res.Variants) == 0 {
		return
	}
	primary := res.Variants[0]
	for _, v := range res.Variants {
		if v.Variant == "default" {
			primary = v
			break
		}
		if v.Variant == "single" && primary.Variant != "default" {
			primary = v
		}
	}
	res.ChartName = primary.ChartName
	res.ChartVersion = primary.ChartVersion
	res.AppVersion = primary.AppVersion
	res.ChartPath = primary.ChartPath
	res.Description = primary.Description
	res.HomeURL = primary.HomeURL
	res.IconURL = primary.IconURL
	res.ChartTGZ = primary.ChartTGZ
	res.ChartContentSHA256 = primary.ChartContentSHA256
	res.TemplateDigest = primary.TemplateDigest
	res.NonImageValuesDigest = primary.NonImageValuesDigest
	res.DefaultValuesYAML = primary.DefaultValuesYAML
	res.ValuesSchemaJSON = primary.ValuesSchemaJSON
	res.QuestionsYAML = primary.QuestionsYAML
	res.ReadmeMD = primary.ReadmeMD
	res.PreflightSpec = primary.PreflightSpec
	res.SourceRegistries = nonNilStrings(primary.SourceRegistries)
	res.NamespaceValueKey = primary.NamespaceValueKey
}

func shouldTreatAsToolImage(meta MarketUploadMetadata, metaV2 *ParsedBundleMetaV2) bool {
	if strings.EqualFold(strings.TrimSpace(meta.RuntimeType), "tool_image") || strings.EqualFold(strings.TrimSpace(meta.AppType), "tool_image") {
		return true
	}
	if metaV2 != nil && strings.EqualFold(strings.TrimSpace(metaV2.RuntimeType), "tool_image") {
		return true
	}
	return strings.TrimSpace(meta.AppID) == "" && strings.TrimSpace(meta.AppSlug) == "" && strings.TrimSpace(meta.BundleVer) == ""
}

func populateToolImageBundle(res *ParsedMarketBundle, meta MarketUploadMetadata, archivePath string) {
	res.RuntimeType = "tool_image"
	res.PackageFormat = "tool_image"
	appName := firstNonEmpty(strings.TrimSpace(meta.AppSlug), strings.TrimSpace(meta.AppID))
	var rawTag string
	if len(res.Images) > 0 {
		if appName == "" {
			appName = path.Base(strings.Trim(res.Images[0].ImageName, "/"))
		}
		rawTag = res.Images[0].ImageTag
	}
	if appName == "" && archivePath != "" {
		appName = strings.TrimSuffix(filepath.Base(archivePath), filepath.Ext(archivePath))
	}
	appName = firstNonEmpty(sanitizeDNSLikeName(appName), "tool-image")
	chartVer := "0.0.0-tool"
	if bv := strings.TrimSpace(meta.BundleVer); bv != "" {
		chartVer = NormalizeToSemVer(bv)
	} else if rawTag != "" && !strings.EqualFold(rawTag, "latest") {
		chartVer = NormalizeToSemVer(rawTag)
	}
	appVer := firstNonEmpty(rawTag, chartVer)
	res.ChartName = appName
	res.ChartVersion = chartVer
	res.AppVersion = appVer
	res.Description = firstNonEmpty(res.Description, "离线工具镜像")
	res.TemplateDigest = sha256Prefixed([]byte("tool_image:" + appName + ":" + chartVer))
	res.NonImageValuesDigest = sha256Prefixed([]byte("{}"))
	vName := firstNonEmpty(strings.ToLower(strings.TrimSpace(meta.Variant)), "tool")
	res.Variants = []ParsedChartVariant{{
		Variant:              vName,
		VariantLabel:         firstNonEmpty(defaultVariantLabel(vName), "工具镜像"),
		ChartName:            appName,
		ChartVersion:         chartVer,
		AppVersion:           appVer,
		Description:          res.Description,
		ChartContentSHA256:   res.TemplateDigest,
		TemplateDigest:       res.TemplateDigest,
		NonImageValuesDigest: res.NonImageValuesDigest,
		PackageFormat:        "tool_image",
		SourceRegistries:     []string{},
	}}
}

func populateBinaryBundle(res *ParsedMarketBundle, rootDir, archivePath string, meta MarketUploadMetadata, metaV2 *ParsedBundleMetaV2, binSpec *MarketBinaryMiddlewareSpec) {
	res.RuntimeType = "binary"
	res.PackageFormat = "binary"
	res.BinarySpec = binSpec
	nameCand := firstNonEmpty(strings.TrimSpace(meta.AppSlug), strings.TrimSpace(metaV2.DisplayName), binSpec.MiddlewareType, filepath.Base(rootDir))
	chartName := firstNonEmpty(sanitizeDNSLikeName(nameCand), "binary-middleware")
	rawVer := firstNonEmpty(strings.TrimSpace(meta.BundleVer), strings.TrimSpace(metaV2.Version))
	if rawVer == "" {
		if m := reExtractDirVerSuffix.FindStringSubmatch(filepath.Base(rootDir)); len(m) > 1 {
			rawVer = m[1]
		} else if archivePath != "" {
			stem := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(archivePath), ".gz"), ".tar")
			if m2 := reExtractDirVerSuffix.FindStringSubmatch(stem); len(m2) > 1 {
				rawVer = m2[1]
			}
		}
	}
	chartVer := NormalizeToSemVer(rawVer)
	appVer := firstNonEmpty(rawVer, chartVer)
	res.ChartName = chartName
	res.ChartVersion = chartVer
	res.AppVersion = appVer
	res.Description = firstNonEmpty(metaV2.Description, "宿主机二进制中间件 ("+binSpec.MiddlewareType+")")
	deployBytes, _ := json.Marshal(res.DeployDefaults)
	res.TemplateDigest = sha256Prefixed(append([]byte("binary:"), deployBytes...))
	res.NonImageValuesDigest = ComputeNonImageValuesDigest("")
	vName := firstNonEmpty(strings.ToLower(strings.TrimSpace(meta.Variant)), "binary")
	res.Variants = []ParsedChartVariant{{
		Variant:              vName,
		VariantLabel:         firstNonEmpty(defaultVariantLabel(vName), "二进制中间件"),
		ChartName:            chartName,
		ChartVersion:         chartVer,
		AppVersion:           appVer,
		Description:          res.Description,
		ChartContentSHA256:   res.TemplateDigest,
		TemplateDigest:       res.TemplateDigest,
		NonImageValuesDigest: res.NonImageValuesDigest,
		PackageFormat:        "binary",
		SourceRegistries:     []string{},
	}}
}

func sanitizeDNSLikeName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = reNonDNSChar.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

func validateBundleManifestConsistency(res *ParsedMarketBundle, chartTGZ string) error {
	if sv := strings.TrimSpace(res.BundleMeta.SchemaVersion); sv != "" && sv != "1" && sv != "v1" && sv != "1.0" && sv != "1.1" {
		if _, err := semver.NewVersion(sv); err != nil {
			return fmt.Errorf("%w: bundle 清单 schema_version %q 非法", ErrBadRequest, sv)
		}
	}
	if bv := strings.TrimSpace(res.BundleMeta.Version); bv != "" {
		if res.PackageFormat == "helm" {
			if _, err := semver.StrictNewVersion(bv); err != nil {
				return fmt.Errorf("%w: bundle 清单 version %q 不是合法 SemVer 2.0 版本号: %v", ErrBadRequest, bv, err)
			}
			if !res.IsImageOnly && res.ChartVersion != "" && bv != res.ChartVersion {
				return fmt.Errorf("%w: bundle 清单 version (%s) 与 Chart.yaml version (%s) 不一致", ErrBadRequest, bv, res.ChartVersion)
			}
		} else if !res.IsImageOnly && res.ChartVersion != "" && NormalizeToSemVer(bv) != res.ChartVersion {
			return fmt.Errorf("%w: bundle 清单 version (%s) 与规范化版本 (%s) 不一致", ErrBadRequest, bv, res.ChartVersion)
		}
	}
	if wantSHA := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(res.BundleMeta.ChartSHA256)), "sha256:"); wantSHA != "" && !res.IsImageOnly && res.PackageFormat == "helm" {
		matched := wantSHA == strings.TrimPrefix(strings.ToLower(res.ChartContentSHA256), "sha256:")
		for _, v := range res.Variants {
			if wantSHA == strings.TrimPrefix(strings.ToLower(v.ChartContentSHA256), "sha256:") {
				matched = true
				break
			}
		}
		if !matched && chartTGZ != "" {
			if raw, err := os.ReadFile(chartTGZ); err == nil {
				matched = wantSHA == strings.TrimPrefix(sha256Prefixed(raw), "sha256:")
			}
		}
		if !matched {
			return fmt.Errorf("%w: bundle 清单声明的 chart_sha256 校验不匹配", ErrBadRequest)
		}
	}
	for _, decl := range res.BundleMeta.Images {
		if err := verifyManifestImageDecl(res.Images, decl); err != nil {
			return err
		}
	}
	return nil
}

func buildDuplicateUploadResult(app *store.MarketApp, cv *store.MarketChartVersion, allCVs []store.MarketChartVersion, imgs []store.MarketImageArtifact, cls *BundleClassificationResult, fname, sha string, size int64) *MarketUploadResult {
	views := make([]MarketImageArtifactView, 0, len(imgs))
	for _, art := range imgs {
		views = append(views, toImageArtifactView(art, cv.Version, nil))
	}
	var cm ChartStoredMeta
	if len(cv.ChartMeta) > 0 {
		_ = json.Unmarshal(cv.ChartMeta, &cm)
	}
	variants := make([]MarketUploadVariantView, 0, len(allCVs))
	for _, item := range allCVs {
		var itemMeta ChartStoredMeta
		if len(item.ChartMeta) > 0 {
			_ = json.Unmarshal(item.ChartMeta, &itemMeta)
		}
		vName := firstNonEmpty(item.Variant, itemMeta.Variant, "default")
		variants = append(variants, MarketUploadVariantView{
			Variant:       vName,
			VariantLabel:  firstNonEmpty(itemMeta.VariantLabel, defaultVariantLabel(vName)),
			ChartVersion:  item.Version,
			AppVersion:    item.AppVersion,
			ChartPath:     itemMeta.ChartPath,
			Digest:        item.Digest,
			PackageFormat: firstNonEmpty(itemMeta.PackageFormat, "helm"),
		})
	}
	return &MarketUploadResult{
		BundleID: cv.UploadBundleID, Status: "ready", Outcome: cls.Outcome, ChangeType: cls.ChangeType,
		RuntimeType: firstNonEmpty(app.RuntimeType, "k8s"), PackageFormat: firstNonEmpty(cm.PackageFormat, "helm"),
		PackageKind: firstNonEmpty(cv.PackageKind, cm.PackageKind), StackSpec: cv.StackSpec,
		AppID: app.ID, AppSlug: app.Slug, FileName: fname, ChartVersion: cv.Version, AppVersion: cv.AppVersion,
		Chart:         &MarketUploadChartInfo{Name: app.Name, Version: cv.Version, AppVersion: cv.AppVersion, ChartPath: cm.ChartPath, Digest: cv.Digest},
		Variants:      variants,
		HooksDetected: cm.HooksSpec, BinarySpec: cm.BinarySpec,
		Images: views, DeployDefaults: cm.DeployDefaults, DeployHints: cm.DeployDefaults,
		Warnings: nonNilStrings(cls.Warnings), AlreadyExists: true, SHA256: sha, SizeBytes: size,
		CreatedAt: cv.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func buildDryRunUploadResult(targetKey string, existingApp *store.MarketApp, parsed *ParsedMarketBundle, cls *BundleClassificationResult) *MarketUploadResult {
	appID := targetKey
	if existingApp != nil {
		appID = existingApp.ID
	}
	imgs := make([]MarketImageArtifactView, 0, len(parsed.Images))
	for _, img := range parsed.Images {
		imgs = append(imgs, MarketImageArtifactView{
			SourceImage: img.SourceImage, Repository: img.RegistryRepo, Tag: img.ImageTag,
			ImageName: img.ImageName, ImageTag: img.ImageTag, RegistryRepo: img.RegistryRepo,
			Digest: img.Digest, Arch: img.Arch, OS: img.OS, Size: img.TarSize, SizeBytes: img.TarSize, TarSize: img.TarSize,
			SyncRecords: []store.MarketImageSyncRecord{},
		})
	}
	variants := make([]MarketUploadVariantView, 0, len(parsed.Variants))
	for _, v := range parsed.Variants {
		variants = append(variants, MarketUploadVariantView{
			Variant:       v.Variant,
			VariantLabel:  v.VariantLabel,
			ChartVersion:  v.ChartVersion,
			AppVersion:    v.AppVersion,
			ChartPath:     v.ChartPath,
			Digest:        v.ChartContentSHA256,
			PackageFormat: v.PackageFormat,
		})
	}
	return &MarketUploadResult{
		BundleID: "dry-run", Status: "dry_run", Outcome: cls.Outcome, ChangeType: cls.ChangeType,
		RuntimeType: firstNonEmpty(parsed.RuntimeType, "k8s"), PackageFormat: firstNonEmpty(parsed.PackageFormat, "helm"),
		PackageKind: parsed.PackageKind, StackSpec: parsed.StackSpecRaw,
		AppID: appID, AppSlug: targetKey, ChartVersion: parsed.ChartVersion, AppVersion: parsed.AppVersion,
		Variants: variants, HooksDetected: parsed.HooksSpec, BinarySpec: parsed.BinarySpec,
		Images: imgs, DeployDefaults: parsed.DeployDefaults, DeployHints: parsed.DeployDefaults,
		Warnings: nonNilStrings(cls.Warnings),
	}
}

// ClassifyBundleUploadWithVariants 针对单/多变体离线包与非 Helm 运行时执行分类与不可变性冲突检查。
func ClassifyBundleUploadWithVariants(
	ctx context.Context,
	repo store.MarketRepository,
	existingApp *store.MarketApp,
	existingAppImages []store.MarketImageArtifact,
	parsed *ParsedMarketBundle,
	bundleVerHint string,
) (*BundleClassificationResult, *store.MarketChartVersion, []store.MarketImageArtifact, []store.MarketChartVersion, error) {
	if existingApp == nil || len(parsed.Variants) <= 1 {
		var existingCV *store.MarketChartVersion
		var existingCVImgs []store.MarketImageArtifact
		var existingSiblingCVs []store.MarketChartVersion
		if existingApp != nil {
			ver := parsed.ChartVersion
			if parsed.IsImageOnly && parsed.RuntimeType != "tool_image" {
				ver = firstNonEmpty(strings.TrimSpace(bundleVerHint), existingApp.LatestVersion)
			}
			if ver != "" {
				variant := ""
				if len(parsed.Variants) == 1 {
					variant = parsed.Variants[0].Variant
				}
				var cv *store.MarketChartVersion
				var cerr error
				if variant != "" {
					cv, cerr = repo.GetChartVersionByAppVersionVariant(ctx, existingApp.ID, ver, variant)
				} else {
					cv, cerr = repo.GetChartVersionByAppAndVersion(ctx, existingApp.ID, ver)
				}
				if cerr == nil && cv != nil {
					existingCV = cv
					existingSiblingCVs, _ = repo.ListChartVersionsByAppAndVersion(ctx, existingApp.ID, ver)
					existingCVImgs = collectImagesAcrossVariants(ctx, repo, existingSiblingCVs, cv.ID)
				}
			}
		}
		cls, err := ClassifyBundleUpload(existingApp, existingCV, existingAppImages, existingCVImgs, parsed)
		return cls, existingCV, existingCVImgs, existingSiblingCVs, err
	}

	// 多变体包判定
	res := &BundleClassificationResult{Warnings: nonNilStrings(append([]string{}, parsed.Warnings...))}
	for _, inc := range parsed.Images {
		for _, ex := range existingAppImages {
			exName, exTag := imageArtifactNameTag(ex)
			if exName == inc.ImageName && exTag == inc.ImageTag && strings.EqualFold(ex.Arch, inc.Arch) && ex.Digest != "" && inc.Digest != "" && ex.Digest != inc.Digest {
				return nil, nil, nil, nil, fmt.Errorf("%w: 镜像 %s:%s (%s) 摘要冲突（已有 %s，新包 %s），IfNotPresent 策略下禁止覆盖同 Tag 镜像", ErrMarketConflict, inc.ImageName, inc.ImageTag, inc.Arch, ex.Digest, inc.Digest)
			}
		}
	}

	siblingCVs, _ := repo.ListChartVersionsByAppAndVersion(ctx, existingApp.ID, parsed.ChartVersion)
	existingCVImgs := collectImagesAcrossVariants(ctx, repo, siblingCVs, "")
	var primaryCV *store.MarketChartVersion
	allExist := true
	allAppVerSame := true
	for _, v := range parsed.Variants {
		exCV, cerr := repo.GetChartVersionByAppVersionVariant(ctx, existingApp.ID, v.ChartVersion, v.Variant)
		if cerr != nil || exCV == nil {
			allExist = false
			continue
		}
		if primaryCV == nil || v.Variant == "single" || v.Variant == "default" {
			primaryCV = exCV
		}
		var storedMeta ChartStoredMeta
		if len(exCV.ChartMeta) > 0 {
			_ = json.Unmarshal(exCV.ChartMeta, &storedMeta)
		}
		if storedMeta.TemplateDigest != v.TemplateDigest || storedMeta.NonImageValuesDigest != v.NonImageValuesDigest {
			return nil, nil, nil, nil, fmt.Errorf("%w: Chart 版本 %s (variant=%s) 的模板或非镜像 values 已变更，请先递增 version 后再上传", ErrMarketConflict, exCV.Version, v.Variant)
		}
		if strings.TrimSpace(exCV.AppVersion) != strings.TrimSpace(v.AppVersion) {
			allAppVerSame = false
		}
	}
	if !allExist {
		res.ChangeType, res.Outcome = "chart_upgrade", "chart_upgrade"
		return res, primaryCV, existingCVImgs, siblingCVs, nil
	}
	res.ExistingChartVersion = parsed.ChartVersion
	if allAppVerSame && allImagesExistWithSameDigest(existingCVImgs, parsed.Images) {
		if hasEvictedMatchingImage(existingCVImgs, parsed.Images) {
			res.ChangeType, res.Outcome, res.AlreadyExists = "rehydrate", "rehydrated", false
			return res, primaryCV, existingCVImgs, siblingCVs, nil
		}
		res.ChangeType, res.Outcome, res.AlreadyExists = "duplicate", "duplicate", true
		return res, primaryCV, existingCVImgs, siblingCVs, nil
	}
	res.ChangeType, res.Outcome = "image_only", "image_only"
	return res, primaryCV, existingCVImgs, siblingCVs, nil
}

func collectImagesAcrossVariants(ctx context.Context, repo store.MarketRepository, cvs []store.MarketChartVersion, fallbackCVID string) []store.MarketImageArtifact {
	if repo == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []store.MarketImageArtifact
	addFromCV := func(cvID string) {
		if cvID == "" {
			return
		}
		arts, _ := repo.ListImageArtifacts(ctx, cvID)
		for _, a := range arts {
			if !seen[a.ID] {
				seen[a.ID] = true
				out = append(out, a)
			}
		}
	}
	addFromCV(fallbackCVID)
	for _, cv := range cvs {
		addFromCV(cv.ID)
	}
	return out
}

func (s *MarketService) listImageArtifactsForChartVersion(ctx context.Context, cv *store.MarketChartVersion) []store.MarketImageArtifact {
	if cv == nil || s.repo() == nil {
		return nil
	}
	arts, _ := s.repo().ListImageArtifacts(ctx, cv.ID)
	if len(arts) > 0 {
		return arts
	}
	siblings, _ := s.repo().ListChartVersionsByAppAndVersion(ctx, cv.AppID, cv.Version)
	return collectImagesAcrossVariants(ctx, s.repo(), siblings, cv.ID)
}

func (s *MarketService) buildImageViewsForChartWithArts(ctx context.Context, cv store.MarketChartVersion, arts []store.MarketImageArtifact) []MarketImageArtifactView {
	syncs, _ := s.repo().ListImageSyncRecords(ctx, cv.ID, "")
	if len(syncs) == 0 && len(arts) > 0 && arts[0].ChartVersionID != "" && arts[0].ChartVersionID != cv.ID {
		syncs, _ = s.repo().ListImageSyncRecords(ctx, arts[0].ChartVersionID, "")
	}
	syncByArt := make(map[string][]store.MarketImageSyncRecord)
	for _, rec := range syncs {
		syncByArt[rec.ArtifactID] = append(syncByArt[rec.ArtifactID], rec)
	}
	out := make([]MarketImageArtifactView, 0, len(arts))
	for _, art := range arts {
		out = append(out, toImageArtifactView(art, cv.Version, syncByArt[art.ID]))
	}
	return s.enrichImageArtifactViews(ctx, s.repo(), nil, out, arts)
}

func (s *MarketService) saveUploadedChartVariants(
	ctx context.Context,
	appRec *store.MarketApp,
	existingCV *store.MarketChartVersion,
	parsed *ParsedMarketBundle,
	meta MarketUploadMetadata,
	bundleID, operator string,
) (primaryCV *store.MarketChartVersion, variantViews []MarketUploadVariantView, uploadedHooksSpec *MarketBundleHooksSpec, err error) {
	if parsed.PackageKind == "stack" {
		return s.saveUploadedStackChartVersion(ctx, appRec, existingCV, parsed, meta, bundleID, operator)
	}
	variantViews = make([]MarketUploadVariantView, 0, len(parsed.Variants))
	if len(parsed.Variants) == 0 {
		cvRec, serr := s.saveUploadedChartVersion(ctx, appRec, existingCV, parsed, meta, bundleID, operator)
		if serr != nil {
			return nil, variantViews, nil, serr
		}
		return cvRec, variantViews, parsed.HooksSpec, nil
	}

	repo := s.repo()
	for _, v := range parsed.Variants {
		exVar, _ := repo.GetChartVersionByAppVersionVariant(ctx, appRec.ID, v.ChartVersion, v.Variant)
		var hooksForVariant *MarketBundleHooksSpec
		if parsed.HooksSpec != nil {
			cp := *parsed.HooksSpec
			if len(parsed.HooksArchiveTGZ) > 0 && (exVar == nil || cp.HooksObjectKey == "") {
				hKey, kerr := BuildHooksObjectKey(appRec.ID, v.ChartVersion, v.Variant)
				if kerr != nil {
					return nil, variantViews, nil, fmt.Errorf("%w: %v", ErrBadRequest, kerr)
				}
				if _, _, perr := s.s3().PutObjectStreamWithSHA256(ctx, hKey, bytes.NewReader(parsed.HooksArchiveTGZ), int64(len(parsed.HooksArchiveTGZ)), "application/gzip"); perr != nil {
					return nil, variantViews, nil, perr
				}
				cp.HooksObjectKey = hKey
			}
			hooksForVariant = &cp
			if uploadedHooksSpec == nil {
				uploadedHooksSpec = hooksForVariant
			}
		}

		cvRec := exVar
		if cvRec == nil {
			var chartObjKey string
			if len(v.ChartTGZ) > 0 {
				var kerr error
				chartObjKey, kerr = BuildChartVariantObjectKey(appRec.ID, v.ChartName, v.ChartVersion, v.Variant)
				if kerr != nil {
					return nil, variantViews, nil, fmt.Errorf("%w: %v", ErrBadRequest, kerr)
				}
				_, actualSHA, perr := s.s3().PutObjectStreamWithSHA256(ctx, chartObjKey, bytes.NewReader(v.ChartTGZ), int64(len(v.ChartTGZ)), "application/gzip")
				if perr != nil {
					return nil, variantViews, nil, perr
				}
				if want := normalizeSHA256Hex(v.ChartContentSHA256); want != "" && actualSHA != "" && !strings.EqualFold(want, actualSHA) {
					return nil, variantViews, nil, fmt.Errorf("Chart 包上传校验失败: 期望 %s, 实际 %s", want, actualSHA)
				}
			}
			appType := firstNonEmpty(strings.TrimSpace(meta.AppType), parsed.BundleMeta.AppType)
			if appType == "" {
				switch parsed.RuntimeType {
				case "binary":
					appType = "binary"
				case "tool_image":
					appType = "tool_image"
				default:
					appType = "bundle"
				}
			}
			metaJSON, _ := json.Marshal(ChartStoredMeta{
				TemplateDigest:       v.TemplateDigest,
				NonImageValuesDigest: v.NonImageValuesDigest,
				ChartPath:            v.ChartPath,
				QuestionsYAML:        v.QuestionsYAML,
				DeployDefaults:       parsed.DeployDefaults,
				Changelog:            firstNonEmpty(strings.TrimSpace(meta.Changelog), parsed.BundleMeta.Changelog),
				AppType:              appType,
				PackageFormat:        v.PackageFormat,
				PackageKind:          parsed.PackageKind,
				Variant:              v.Variant,
				VariantLabel:         v.VariantLabel,
				HooksSpec:            hooksForVariant,
				BinarySpec:           parsed.BinarySpec,
				PreflightSpec:        v.PreflightSpec,
				SourceRegistries:     nonNilStrings(v.SourceRegistries),
				NamespaceValueKey:    v.NamespaceValueKey,
			})
			srcRefs := make([]string, 0, len(parsed.Images))
			for _, img := range parsed.Images {
				srcRefs = append(srcRefs, img.SourceImage)
			}
			cvRec = &store.MarketChartVersion{
				ID:               newMarketID("mcv_", 12),
				AppID:            appRec.ID,
				Version:          v.ChartVersion,
				Variant:          v.Variant,
				AppVersion:       v.AppVersion,
				Description:      v.Description,
				Digest:           v.ChartContentSHA256,
				ChartObjectKey:   chartObjKey,
				ChartSize:        int64(len(v.ChartTGZ)),
				ValuesYAML:       v.DefaultValuesYAML,
				ValuesSchemaJSON: v.ValuesSchemaJSON,
				ReadmeMD:         v.ReadmeMD,
				ChartMeta:        metaJSON,
				Images:           srcRefs,
				UploadBundleID:   bundleID,
				Status:           "active",
				CreatedBy:        operator,
			}
			if uerr := repo.UpsertChartVersion(ctx, cvRec); uerr != nil {
				return nil, variantViews, nil, uerr
			}
		} else {
			changed := false
			if v.AppVersion != "" && cvRec.AppVersion != v.AppVersion {
				cvRec.AppVersion = v.AppVersion
				changed = true
			}
			if cvRec.UploadBundleID != bundleID {
				cvRec.UploadBundleID = bundleID
				changed = true
			}
			if changed {
				if uerr := repo.UpsertChartVersion(ctx, cvRec); uerr != nil {
					return nil, variantViews, nil, uerr
				}
			}
		}

		if primaryCV == nil || v.Variant == "default" || (v.Variant == "single" && primaryCV.Variant != "default") {
			primaryCV = cvRec
		}
		variantViews = append(variantViews, MarketUploadVariantView{
			Variant:       v.Variant,
			VariantLabel:  v.VariantLabel,
			ChartVersion:  cvRec.Version,
			AppVersion:    cvRec.AppVersion,
			ChartPath:     v.ChartPath,
			Digest:        cvRec.Digest,
			PackageFormat: v.PackageFormat,
		})
	}
	return primaryCV, variantViews, uploadedHooksSpec, nil
}
