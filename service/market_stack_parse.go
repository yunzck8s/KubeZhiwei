package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	stackAssetsSpecEntry       = "stack-spec.json"
	stackAssetsImageStepsEntry = "image-steps.json"
)

var reStackAppSlug = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// parseStackBundle 解析并校验 kind: stack 多组件离线包，将各步骤标准化资产打包为确定性 stack-assets.tar.gz。
func parseStackBundle(res *ParsedMarketBundle, rootDir, extractDir string, meta MarketUploadMetadata) error {
	spec, err := readStackSpecFromBundleDirs(rootDir, extractDir)
	if err != nil {
		return err
	}
	orderedSteps, err := validateStackSpec(spec)
	if err != nil {
		return err
	}

	assetsMap := make(map[string][]byte)
	regSet := make(map[string]struct{})
	if spec.Images != nil {
		for _, r := range spec.Images.SourceRegistries {
			if trimmed := strings.TrimSpace(r); trimmed != "" {
				regSet[trimmed] = struct{}{}
			}
		}
	}

	processedCharts := make(map[string]bool)
	for _, step := range orderedSteps {
		switch step.Type {
		case "helm":
			baseDir, cleanRel, isDir, perr := resolveSafeStackStepPath(rootDir, extractDir, step.ChartPath)
			if perr != nil {
				return fmt.Errorf("%w: 步骤 %s 的 chart_path 非法: %v", ErrBadRequest, step.ID, perr)
			}
			if processedCharts[cleanRel] {
				continue
			}
			absPath := filepath.Join(baseDir, filepath.FromSlash(cleanRel))
			var loaded *chart.Chart
			if isDir {
				if derr := DeduplicateSubchartsInDir(absPath); derr != nil {
					return derr
				}
				loaded, err = loader.LoadDir(absPath)
			} else {
				lower := strings.ToLower(absPath)
				if !strings.HasSuffix(lower, ".tgz") && !strings.HasSuffix(lower, ".tar.gz") {
					return fmt.Errorf("%w: 步骤 %s 的 chart_path %q 既不是目录也不是 .tgz 归档", ErrBadRequest, step.ID, step.ChartPath)
				}
				loaded, err = loadChartFromTGZSafe(absPath)
			}
			if err != nil {
				return fmt.Errorf("%w: 加载步骤 %s 的 Helm Chart 失败: %v", ErrBadRequest, step.ID, err)
			}
			cand := DiscoveredChartCandidate{
				Variant:      "default",
				VariantLabel: "默认",
				RelPath:      cleanRel,
			}
			if isDir {
				cand.ChartDir = absPath
			} else {
				cand.ChartTGZ = absPath
			}
			pv, verr := BuildParsedChartVariantWithOptions(cand, loaded, res.Images, nil, "helm", true, true)
			if verr != nil {
				return fmt.Errorf("%w: 步骤 %s Chart 校验失败: %v", ErrBadRequest, step.ID, verr)
			}
			assetsMap["charts/"+cleanRel+".tgz"] = pv.ChartTGZ
			for _, sr := range pv.SourceRegistries {
				if trimmed := strings.TrimSpace(sr); trimmed != "" {
					regSet[trimmed] = struct{}{}
				}
			}
			processedCharts[cleanRel] = true

		case "kustomize":
			baseDir, cleanRel, isDir, perr := resolveSafeStackStepPath(rootDir, extractDir, step.Path)
			if perr != nil {
				return fmt.Errorf("%w: 步骤 %s 的 path 非法: %v", ErrBadRequest, step.ID, perr)
			}
			if !isDir {
				return fmt.Errorf("%w: 步骤 %s 的 kustomize path %q 必须是目录", ErrBadRequest, step.ID, step.Path)
			}
			if !hasRegularKustomizationFile(filepath.Join(baseDir, filepath.FromSlash(cleanRel))) {
				return fmt.Errorf("%w: 步骤 %s 目录 %q 缺少 kustomization.yaml/kustomization.yml", ErrBadRequest, step.ID, cleanRel)
			}
			files, ferr := CollectDirFilesMap(baseDir, cleanRel)
			if ferr != nil {
				return fmt.Errorf("%w: 读取步骤 %s kustomize 目录失败: %v", ErrBadRequest, step.ID, ferr)
			}
			filtered := filterOutLifecycleScripts(files)
			if _, rerr := RenderKustomizeInMemory(filtered, cleanRel); rerr != nil {
				return fmt.Errorf("%w: 步骤 %s Kustomize 预渲染校验失败: %v", ErrBadRequest, step.ID, rerr)
			}
			for relFile, data := range filtered {
				assetsMap["files/"+relFile] = data
			}

		case "manifest":
			baseDir, cleanRel, isDir, perr := resolveSafeStackStepPath(rootDir, extractDir, step.Path)
			if perr != nil {
				return fmt.Errorf("%w: 步骤 %s 的 path 非法: %v", ErrBadRequest, step.ID, perr)
			}
			var files map[string][]byte
			if isDir {
				var ferr error
				files, ferr = CollectDirFilesMap(baseDir, cleanRel)
				if ferr != nil {
					return fmt.Errorf("%w: 读取步骤 %s manifest 目录失败: %v", ErrBadRequest, step.ID, ferr)
				}
			} else {
				absFile := filepath.Join(baseDir, filepath.FromSlash(cleanRel))
				raw, rerr := readRegularFileBounded(absFile, effectiveMaxBundleBytes())
				if rerr != nil {
					return fmt.Errorf("%w: 读取步骤 %s manifest 文件失败: %v", ErrBadRequest, step.ID, rerr)
				}
				files = map[string][]byte{cleanRel: raw}
			}
			filtered := filterOutLifecycleScripts(files)
			if verr := validateStackManifestFiles(step.ID, filtered); verr != nil {
				return verr
			}
			for relFile, data := range filtered {
				assetsMap["files/"+relFile] = data
			}
		}
	}

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("序列化 Stack 清单失败: %w", err)
	}
	assetsMap[stackAssetsSpecEntry] = specJSON

	imgStepMap := buildStackImageStepMap(rootDir, extractDir, res.Images, spec.Images)
	if len(imgStepMap) > 0 {
		if mapBytes, merr := json.Marshal(imgStepMap); merr == nil {
			assetsMap[stackAssetsImageStepsEntry] = mapBytes
		}
	}

	assetsTGZ, err := packDeterministicStackAssetsTGZ(assetsMap)
	if err != nil {
		return fmt.Errorf("打包 Stack 标准化资产失败: %w", err)
	}

	nonImageDigest, err := computeStackNonImageDigest(spec)
	if err != nil {
		return err
	}

	res.RuntimeType = firstNonEmpty(strings.TrimSpace(spec.RuntimeType), strings.TrimSpace(meta.RuntimeType), "k8s")
	res.PackageKind = "stack"
	res.PackageFormat = "stack"
	res.StackSpecRaw = json.RawMessage(specJSON)
	res.StackAssetsTGZ = assetsTGZ
	res.ChartName = spec.Metadata.AppSlug
	res.ChartVersion = spec.Metadata.Version
	res.AppVersion = spec.Metadata.AppVersion
	res.Description = firstNonEmpty(strings.TrimSpace(spec.Metadata.Description), res.Description)
	res.ChartContentSHA256 = sha256Prefixed(assetsTGZ)
	res.TemplateDigest = sha256Prefixed(assetsTGZ)
	res.NonImageValuesDigest = nonImageDigest
	res.SourceRegistries = sortedSetKeys(regSet)
	res.Variants = nil
	res.DeployDefaults = map[string]interface{}{
		"namespace":         strings.TrimSpace(spec.Metadata.DefaultNamespace),
		"default_namespace": strings.TrimSpace(spec.Metadata.DefaultNamespace),
	}
	res.BundleMeta.DisplayName = firstNonEmpty(strings.TrimSpace(spec.Metadata.DisplayName), spec.Metadata.AppSlug)
	res.BundleMeta.Category = firstNonEmpty(strings.TrimSpace(spec.Metadata.Category), "基础设施")
	res.BundleMeta.Changelog = strings.TrimSpace(spec.Metadata.Changelog)
	res.BundleMeta.Description = res.Description
	res.BundleMeta.AppType = "stack"
	return nil
}

func readStackSpecFromBundleDirs(rootDir, extractDir string) (*MarketStackSpec, error) {
	candidates := []string{"bundle.json", "bundle.yaml", "bundle.yml"}
	dirs := []string{rootDir}
	if extractDir != "" && extractDir != rootDir {
		dirs = append(dirs, extractDir)
	}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		for _, name := range candidates {
			p := filepath.Join(dir, name)
			info, err := os.Lstat(p)
			if err != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: 清单文件 %s 必须为常规非符号链接文件", ErrBadRequest, name)
			}
			raw, rerr := readRegularFileBounded(p, 4<<20)
			if rerr != nil {
				return nil, fmt.Errorf("%w: 读取 %s 失败: %v", ErrBadRequest, name, rerr)
			}
			var spec MarketStackSpec
			if strings.HasSuffix(name, ".json") {
				if jerr := json.Unmarshal(raw, &spec); jerr != nil {
					return nil, fmt.Errorf("%w: 解析 %s 失败: %v", ErrBadRequest, name, jerr)
				}
			} else {
				if yerr := yaml.Unmarshal(raw, &spec); yerr != nil {
					return nil, fmt.Errorf("%w: 解析 %s 失败: %v", ErrBadRequest, name, yerr)
				}
			}
			spec.EnsureNonNilSlices()
			return &spec, nil
		}
	}
	return nil, fmt.Errorf("%w: Stack 离线包缺少 bundle.yaml / bundle.yml / bundle.json", ErrBadRequest)
}

func validateStackSpec(spec *MarketStackSpec) ([]MarketStackStepSpec, error) {
	if spec == nil {
		return nil, fmt.Errorf("%w: Stack 清单不能为空", ErrBadRequest)
	}
	if sv := strings.TrimSpace(spec.SchemaVersion); sv != "" {
		v, err := semver.NewVersion(sv)
		if err != nil || v.Major() < 2 {
			return nil, fmt.Errorf("%w: Stack 清单 schema_version %q 无效（需 >= 2.0）", ErrBadRequest, sv)
		}
	}
	if !strings.EqualFold(strings.TrimSpace(spec.Kind), "stack") {
		return nil, fmt.Errorf("%w: Stack 清单 kind 必须为 stack，当前为 %q", ErrBadRequest, spec.Kind)
	}
	spec.Kind = "stack"

	slug := strings.TrimSpace(spec.Metadata.AppSlug)
	if !reStackAppSlug.MatchString(slug) {
		return nil, fmt.Errorf("%w: metadata.app_slug %q 必须为合法 DNS 小写标识", ErrBadRequest, spec.Metadata.AppSlug)
	}
	spec.Metadata.AppSlug = slug

	ver := strings.TrimSpace(spec.Metadata.Version)
	if _, err := semver.StrictNewVersion(ver); err != nil {
		return nil, fmt.Errorf("%w: metadata.version %q 不是合法 SemVer 2.0 版本号: %v", ErrBadRequest, spec.Metadata.Version, err)
	}
	spec.Metadata.Version = ver

	appVer := strings.TrimSpace(spec.Metadata.AppVersion)
	if appVer == "" {
		return nil, fmt.Errorf("%w: metadata.app_version 不能为空", ErrBadRequest)
	}
	spec.Metadata.AppVersion = appVer

	paramSeen := make(map[string]bool, len(spec.Parameters))
	for i := range spec.Parameters {
		p := &spec.Parameters[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || !isValidStackParamKey(p.Name) {
			return nil, fmt.Errorf("%w: 参数名称 %q 非法", ErrBadRequest, p.Name)
		}
		if paramSeen[p.Name] {
			return nil, fmt.Errorf("%w: 检测到重复的参数名 %q", ErrBadRequest, p.Name)
		}
		paramSeen[p.Name] = true
		pType := strings.ToLower(strings.TrimSpace(p.Type))
		if pType == "" {
			pType = "string"
		}
		switch pType {
		case "string", "boolean", "number", "storage_class", "secret":
			p.Type = pType
		default:
			return nil, fmt.Errorf("%w: 参数 %s 的类型 %q 不受支持", ErrBadRequest, p.Name, p.Type)
		}
		if err := validateStackBoolExprSyntax(p.When); err != nil {
			return nil, fmt.Errorf("%w: 参数 %s 的 when 表达式非法: %v", ErrBadRequest, p.Name, err)
		}
	}

	if len(spec.Steps) == 0 {
		return nil, fmt.Errorf("%w: Stack steps 不能为空", ErrBadRequest)
	}
	for i := range spec.Steps {
		s := &spec.Steps[i]
		s.ID = strings.TrimSpace(s.ID)
		s.Type = strings.ToLower(strings.TrimSpace(s.Type))
		if s.ID == "" {
			return nil, fmt.Errorf("%w: steps[%d].id 不能为空", ErrBadRequest, i)
		}
		switch s.Type {
		case "helm":
			if strings.TrimSpace(s.ReleaseName) == "" {
				return nil, fmt.Errorf("%w: Helm 步骤 %s 缺少 release_name", ErrBadRequest, s.ID)
			}
			if strings.TrimSpace(s.ChartPath) == "" {
				return nil, fmt.Errorf("%w: Helm 步骤 %s 缺少 chart_path", ErrBadRequest, s.ID)
			}
		case "kustomize", "manifest":
			if strings.TrimSpace(s.Path) == "" {
				return nil, fmt.Errorf("%w: %s 步骤 %s 缺少 path", ErrBadRequest, s.Type, s.ID)
			}
		default:
			return nil, fmt.Errorf("%w: 步骤 %s 的 type %q 不受支持（仅支持 helm/kustomize/manifest）", ErrBadRequest, s.ID, s.Type)
		}
		if err := validateStackBoolExprSyntax(s.EnabledWhen); err != nil {
			return nil, fmt.Errorf("%w: 步骤 %s 的 enabled_when 表达式非法: %v", ErrBadRequest, s.ID, err)
		}
		for _, cv := range s.ConditionalValues {
			if err := validateStackBoolExprSyntax(cv.When); err != nil {
				return nil, fmt.Errorf("%w: 步骤 %s 的 conditional_values.when 表达式非法: %v", ErrBadRequest, s.ID, err)
			}
		}
	}

	ordered, err := topoSortStackSteps(spec.Steps)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	return ordered, nil
}

func validateStackBoolExprSyntax(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	tokens, err := tokenizeStackExpr(expr)
	if err != nil {
		return err
	}
	parser := &stackExprParser{tokens: tokens}
	if _, err := parser.parseOr(); err != nil {
		return err
	}
	if parser.peek().kind != tokEOF {
		return fmt.Errorf("表达式存在多余符号 %q", parser.peek().text)
	}
	return nil
}

func resolveSafeStackStepPath(rootDir, extractDir, rawRel string) (baseDir, cleanRel string, isDir bool, err error) {
	cleanRel, err = sanitizeKustomizeRelPath(rawRel, false)
	if err != nil {
		return "", "", false, err
	}
	dirs := []string{rootDir}
	if extractDir != "" && extractDir != rootDir {
		dirs = append(dirs, extractDir)
	}
	for _, base := range dirs {
		if strings.TrimSpace(base) == "" {
			continue
		}
		cur := base
		ok := true
		var lastInfo os.FileInfo
		for _, seg := range strings.Split(cleanRel, "/") {
			cur = filepath.Join(cur, seg)
			info, lerr := os.Lstat(cur)
			if lerr != nil {
				ok = false
				break
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", "", false, fmt.Errorf("安全策略拒绝符号链接路径 %q", cur)
			}
			lastInfo = info
		}
		if ok && lastInfo != nil {
			if !lastInfo.IsDir() && !lastInfo.Mode().IsRegular() {
				return "", "", false, fmt.Errorf("路径 %q 不是有效目录或常规文件", cleanRel)
			}
			return base, cleanRel, lastInfo.IsDir(), nil
		}
	}
	return "", "", false, fmt.Errorf("路径 %q 在离线包中不存在", rawRel)
}

func hasRegularKustomizationFile(dir string) bool {
	for _, name := range []string{"kustomization.yaml", "kustomization.yml", "Kustomization"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func readRegularFileBounded(filePath string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("拒绝非常规或符号链接文件 %q", filePath)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("文件 %q 大小超出安全上限", filepath.Base(filePath))
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if maxBytes <= 0 {
		return io.ReadAll(f)
	}
	return io.ReadAll(io.LimitReader(f, maxBytes+1))
}

func filterOutLifecycleScripts(files map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for k, v := range files {
		if IsTopLevelBundleLifecycleScript(k) {
			continue
		}
		out[k] = v
	}
	return out
}

func validateStackManifestFiles(stepID string, files map[string][]byte) error {
	yamlCount := 0
	for rel, content := range files {
		if !isYAMLFileName(rel) {
			continue
		}
		yamlCount++
		if err := validateKustomizeResourceYAMLContent(rel, content); err != nil {
			return fmt.Errorf("%w: 步骤 %s 清单 %s 校验失败: %v", ErrBadRequest, stepID, rel, err)
		}
		docs := splitYAMLDocuments(string(content))
		for _, doc := range docs {
			var obj map[string]interface{}
			if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
				return fmt.Errorf("%w: 步骤 %s 清单 %s YAML 语法错误: %v", ErrBadRequest, stepID, rel, err)
			}
		}
	}
	if yamlCount == 0 {
		return fmt.Errorf("%w: 步骤 %s 的 manifest 目录未包含有效的 YAML 文件", ErrBadRequest, stepID)
	}
	return nil
}

func buildStackImageStepMap(rootDir, extractDir string, images []ParsedMarketImage, specImgs *MarketStackImagesSpec) map[string][]string {
	if specImgs == nil || len(specImgs.Archives) == 0 || len(images) == 0 {
		return nil
	}
	archiveStepsByRel := make(map[string][]string, len(specImgs.Archives))
	archiveStepsByBase := make(map[string][]string, len(specImgs.Archives))
	baseCounts := make(map[string]int, len(specImgs.Archives))
	for _, a := range specImgs.Archives {
		cleanFile := strings.TrimPrefix(path.Clean(strings.ReplaceAll(strings.TrimSpace(a.File), "\\", "/")), "./")
		if cleanFile == "" || cleanFile == "." {
			continue
		}
		steps := nonNilStrings(a.Steps)
		archiveStepsByRel[cleanFile] = steps
		base := path.Base(cleanFile)
		archiveStepsByBase[base] = steps
		baseCounts[base]++
	}

	out := make(map[string][]string)
	for _, img := range images {
		tarRel := computeArchiveRelPath(rootDir, extractDir, img.TarFilePath)
		var steps []string
		found := false
		if s, ok := archiveStepsByRel[tarRel]; ok {
			steps, found = s, true
		} else if base := path.Base(tarRel); baseCounts[base] == 1 {
			if s, ok := archiveStepsByBase[base]; ok {
				steps, found = s, true
			}
		}
		if !found {
			continue
		}
		// 空 steps 表示归档声明适用于所有步骤（不按步骤过滤），用空切片显式标记
		key := stackImageStepMapKey(img.SourceImage, img.Arch)
		out[key] = steps
	}
	return out
}

func computeArchiveRelPath(rootDir, extractDir, tarPath string) string {
	if strings.TrimSpace(tarPath) == "" {
		return ""
	}
	for _, base := range []string{rootDir, extractDir} {
		if strings.TrimSpace(base) == "" {
			continue
		}
		if rel, err := filepath.Rel(base, tarPath); err == nil {
			slash := filepath.ToSlash(rel)
			if slash != ".." && !strings.HasPrefix(slash, "../") {
				return strings.TrimPrefix(path.Clean(slash), "./")
			}
		}
	}
	return filepath.Base(tarPath)
}

func stackImageStepMapKey(sourceImage, arch string) string {
	return strings.ToLower(strings.TrimSpace(sourceImage) + "|" + strings.TrimSpace(arch))
}

func packDeterministicStackAssetsTGZ(files map[string][]byte) ([]byte, error) {
	keys := make([]string, 0, len(files))
	for k := range files {
		clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(k, "\\", "/")), "./")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "../") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	zeroTime := time.Unix(0, 0).UTC()
	gw.Header.ModTime = zeroTime
	gw.Header.OS = 255
	tw := tar.NewWriter(gw)

	for _, k := range keys {
		data := files[k]
		clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(k, "\\", "/")), "./")
		if err := tw.WriteHeader(&tar.Header{
			Name:     clean,
			Mode:     0o644,
			Size:     int64(len(data)),
			ModTime:  zeroTime,
			Typeflag: tar.TypeReg,
		}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func computeStackNonImageDigest(spec *MarketStackSpec) (string, error) {
	if spec == nil {
		return sha256Prefixed([]byte("{}")), nil
	}
	cp := *spec
	cp.Images = nil
	b, err := json.Marshal(cp)
	if err != nil {
		return "", err
	}
	return sha256Prefixed(b), nil
}

func (s *MarketService) saveUploadedStackChartVersion(
	ctx context.Context,
	appRec *store.MarketApp,
	existingCV *store.MarketChartVersion,
	parsed *ParsedMarketBundle,
	meta MarketUploadMetadata,
	bundleID, operator string,
) (*store.MarketChartVersion, []MarketUploadVariantView, *MarketBundleHooksSpec, error) {
	repo := s.repo()
	cvRec := existingCV
	if cvRec == nil {
		stackAssetsKey, err := BuildStackAssetsObjectKey(appRec.ID, parsed.ChartVersion)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		if len(parsed.StackAssetsTGZ) > 0 {
			_, actualSHA, perr := s.s3().PutObjectStreamWithSHA256(
				ctx, stackAssetsKey, bytes.NewReader(parsed.StackAssetsTGZ),
				int64(len(parsed.StackAssetsTGZ)), "application/gzip",
			)
			if perr != nil {
				return nil, nil, nil, perr
			}
			if want := normalizeSHA256Hex(parsed.ChartContentSHA256); want != "" && actualSHA != "" && !strings.EqualFold(want, actualSHA) {
				return nil, nil, nil, fmt.Errorf("Stack 资产包上传校验失败: 期望 %s, 实际 %s", want, actualSHA)
			}
		}
		metaJSON, _ := json.Marshal(ChartStoredMeta{
			TemplateDigest:       parsed.TemplateDigest,
			NonImageValuesDigest: parsed.NonImageValuesDigest,
			DeployDefaults:       parsed.DeployDefaults,
			Changelog:            firstNonEmpty(strings.TrimSpace(meta.Changelog), parsed.BundleMeta.Changelog),
			AppType:              "stack",
			PackageFormat:        "stack",
			PackageKind:          "stack",
			StackAssetsKey:       stackAssetsKey,
			Variant:              "default",
			VariantLabel:         "Stack 多组件套装",
			HooksSpec:            parsed.HooksSpec,
			SourceRegistries:     nonNilStrings(parsed.SourceRegistries),
		})
		srcRefs := make([]string, 0, len(parsed.Images))
		for _, img := range parsed.Images {
			srcRefs = append(srcRefs, img.SourceImage)
		}
		cvRec = &store.MarketChartVersion{
			ID:               newMarketID("mcv_", 12),
			AppID:            appRec.ID,
			Version:          parsed.ChartVersion,
			Variant:          "default",
			AppVersion:       parsed.AppVersion,
			Description:      parsed.Description,
			Digest:           parsed.ChartContentSHA256,
			ChartSize:        int64(len(parsed.StackAssetsTGZ)),
			ValuesYAML:       parsed.DefaultValuesYAML,
			ValuesSchemaJSON: parsed.ValuesSchemaJSON,
			ReadmeMD:         parsed.ReadmeMD,
			ChartMeta:        metaJSON,
			Images:           srcRefs,
			UploadBundleID:   bundleID,
			PackageKind:      "stack",
			StackSpec:        parsed.StackSpecRaw,
			StackAssetsKey:   stackAssetsKey,
			Status:           "active",
			CreatedBy:        operator,
		}
		if err := repo.UpsertChartVersion(ctx, cvRec); err != nil {
			return nil, nil, nil, err
		}
	} else {
		changed := false
		if parsed.AppVersion != "" && cvRec.AppVersion != parsed.AppVersion {
			cvRec.AppVersion = parsed.AppVersion
			changed = true
		}
		if cvRec.UploadBundleID != bundleID {
			cvRec.UploadBundleID = bundleID
			changed = true
		}
		if cvRec.PackageKind != "stack" {
			cvRec.PackageKind = "stack"
			changed = true
		}
		if len(parsed.StackSpecRaw) > 0 && len(cvRec.StackSpec) == 0 {
			cvRec.StackSpec = parsed.StackSpecRaw
			changed = true
		}
		if changed {
			if err := repo.UpsertChartVersion(ctx, cvRec); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	views := []MarketUploadVariantView{{
		Variant:       firstNonEmpty(cvRec.Variant, "default"),
		VariantLabel:  "Stack 多组件套装",
		ChartVersion:  cvRec.Version,
		AppVersion:    cvRec.AppVersion,
		Digest:        cvRec.Digest,
		PackageFormat: "stack",
	}}
	return cvRec, views, parsed.HooksSpec, nil
}
