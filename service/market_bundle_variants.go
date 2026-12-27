package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// MarketBundleVariantSpec 描述 bundle.yaml/bundle.json v1.1 中声明的单个 Chart 变体入口。
type MarketBundleVariantSpec struct {
	Name      string `json:"name" yaml:"name"`
	Label     string `json:"label,omitempty" yaml:"label,omitempty"`
	ChartPath string `json:"chart_path" yaml:"chart_path"`
}

// MarketBundlePreflightSpec 描述离线包声明或嗅探出的部署前预检约束（所有切片非 nil）。
type MarketBundlePreflightSpec struct {
	RequiredNodeLabels     []string `json:"required_node_labels,omitempty" yaml:"required_node_labels,omitempty"`
	DetectedStorageClasses []string `json:"detected_storage_classes,omitempty" yaml:"detected_storage_classes,omitempty"`
	DetectedRBACResources  []string `json:"detected_rbac_resources,omitempty" yaml:"detected_rbac_resources,omitempty"`
}

// MarketBinaryMiddlewareSpec 描述非 K8s 二进制/主机部署中间件包（deploy.json runtimeType="binary"）。
type MarketBinaryMiddlewareSpec struct {
	MiddlewareType string   `json:"middleware_type" yaml:"middleware_type"`
	ServicePorts   []int    `json:"service_ports" yaml:"service_ports"`
	RestartMode    string   `json:"restart_mode,omitempty" yaml:"restart_mode,omitempty"`
	RestartUnits   []string `json:"restart_units,omitempty" yaml:"restart_units,omitempty"`
}

// MarketManifestPackagingConfigMapSpec 描述原生 K8s YAML 合成 Chart 时的外置配置文件映射。
type MarketManifestPackagingConfigMapSpec struct {
	Name     string            `json:"name" yaml:"name"`
	Key      string            `json:"key,omitempty" yaml:"key,omitempty"`
	FilePath string            `json:"file_path,omitempty" yaml:"file_path,omitempty"`
	Files    map[string]string `json:"files,omitempty" yaml:"files,omitempty"`
}

// MarketManifestPackagingSpec 描述原生 K8s YAML 合成 Chart 的扩展打包提示。
type MarketManifestPackagingSpec struct {
	Mode       string                                 `json:"mode,omitempty" yaml:"mode,omitempty"`
	AppName    string                                 `json:"app_name,omitempty" yaml:"app_name,omitempty"`
	Version    string                                 `json:"version,omitempty" yaml:"version,omitempty"`
	AppVersion string                                 `json:"app_version,omitempty" yaml:"app_version,omitempty"`
	ConfigMaps []MarketManifestPackagingConfigMapSpec `json:"configmaps,omitempty" yaml:"configmaps,omitempty"`
}

// UnmarshalJSON 兼容 list 与 map 两种 manifest_packaging.configmaps 声明格式。
func (m *MarketManifestPackagingSpec) UnmarshalJSON(data []byte) error {
	var raw struct {
		Mode       string          `json:"mode,omitempty"`
		AppName    string          `json:"app_name,omitempty"`
		Version    string          `json:"version,omitempty"`
		AppVersion string          `json:"app_version,omitempty"`
		ConfigMaps json.RawMessage `json:"configmaps,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Mode, m.AppName, m.Version, m.AppVersion, m.ConfigMaps = raw.Mode, raw.AppName, raw.Version, raw.AppVersion, nil
	trimmed := bytes.TrimSpace(raw.ConfigMaps)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if trimmed[0] == '[' {
		return json.Unmarshal(trimmed, &m.ConfigMaps)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("manifest_packaging.configmaps 格式非法")
	}
	var cmMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &cmMap); err != nil {
		return err
	}
	for _, k := range sortedJSONMapKeys(cmMap) {
		vb := bytes.TrimSpace(cmMap[k])
		spec := MarketManifestPackagingConfigMapSpec{Name: k}
		if len(vb) > 0 && vb[0] == '"' {
			_ = json.Unmarshal(vb, &spec.FilePath)
		} else if len(vb) > 0 && vb[0] == '{' {
			var sub MarketManifestPackagingConfigMapSpec
			if json.Unmarshal(vb, &sub) == nil && (sub.FilePath != "" || len(sub.Files) > 0 || sub.Key != "") {
				spec = sub
				spec.Name = firstNonEmpty(spec.Name, k)
			} else {
				_ = json.Unmarshal(vb, &spec.Files)
			}
		}
		m.ConfigMaps = append(m.ConfigMaps, spec)
	}
	return nil
}

// ParsedBundleMetaV2 在 ParsedBundleMeta 基础上向后兼容解析 bundle.yaml/bundle.json v1.1 与 v2.0 扩展字段。
type ParsedBundleMetaV2 struct {
	ParsedBundleMeta
	Kind              string                       `json:"kind,omitempty" yaml:"kind,omitempty"`
	RuntimeType       string                       `json:"runtime_type,omitempty" yaml:"runtime_type,omitempty"`
	Variants          []MarketBundleVariantSpec    `json:"variants,omitempty" yaml:"variants,omitempty"`
	ManifestPackaging *MarketManifestPackagingSpec `json:"manifest_packaging,omitempty" yaml:"manifest_packaging,omitempty"`
	Preflight         *MarketBundlePreflightSpec   `json:"preflight,omitempty" yaml:"preflight,omitempty"`
	ImagesRaw         json.RawMessage              `json:"images,omitempty" yaml:"images,omitempty"`
}

// DiscoveredChartCandidate 表示在离线包目录中发现的一个可用 Helm Chart 候选（含变体信息）。
type DiscoveredChartCandidate struct {
	Variant      string `json:"variant"`
	VariantLabel string `json:"variant_label"`
	ChartDir     string `json:"-"`
	ChartTGZ     string `json:"-"`
	RelPath      string `json:"rel_path"`
}

// LoadBundleMetaV2Strict 按 bundle.json -> bundle.yaml -> bundle.yml 优先级严格解析 v1.1/v2.0 扩展清单。
func LoadBundleMetaV2Strict(primaryDir, fallbackDir string) (*ParsedBundleMetaV2, error) {
	out := &ParsedBundleMetaV2{}
	if raw := loadOptionalJSONBytes(primaryDir, fallbackDir, "bundle.json"); len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("%w: bundle.json 格式非法: %v", ErrBadRequest, err)
		}
	} else {
		for _, name := range []string{"bundle.yaml", "bundle.yml"} {
			if raw := loadOptionalJSONBytes(primaryDir, fallbackDir, name); len(bytes.TrimSpace(raw)) > 0 {
				if err := yaml.Unmarshal(raw, out); err != nil {
					return nil, fmt.Errorf("%w: %s 格式非法: %v", ErrBadRequest, name, err)
				}
				break
			}
		}
	}
	if rawImgs := bytes.TrimSpace(out.ImagesRaw); len(rawImgs) > 0 && rawImgs[0] == '[' {
		var imgs []BundleManifestImage
		if err := json.Unmarshal(rawImgs, &imgs); err != nil {
			return nil, fmt.Errorf("%w: bundle 清单 images 格式非法: %v", ErrBadRequest, err)
		}
		out.ParsedBundleMeta.Images = imgs
	}
	if out.Variants == nil {
		out.Variants = []MarketBundleVariantSpec{}
	}
	if out.Preflight != nil {
		out.Preflight.RequiredNodeLabels = nonNilStrings(out.Preflight.RequiredNodeLabels)
		out.Preflight.DetectedStorageClasses = nonNilStrings(out.Preflight.DetectedStorageClasses)
		out.Preflight.DetectedRBACResources = nonNilStrings(out.Preflight.DetectedRBACResources)
	}
	return out, nil
}

func defaultVariantLabel(variant string) string {
	switch strings.ToLower(strings.TrimSpace(variant)) {
	case "", "default":
		return "默认"
	case "single":
		return "单机模式"
	case "cluster":
		return "高可用集群"
	default:
		return variant
	}
}

func resolveChartCandidateAtRelPath(rootDir, extractDir, rawRelPath string) (chartDir, chartTGZ, cleanRel string, err error) {
	cleanRel, err = sanitizeArchiveRelPath(rawRelPath)
	if err != nil {
		return "", "", "", err
	}
	for _, base := range []string{rootDir, extractDir} {
		if strings.TrimSpace(base) == "" {
			continue
		}
		cand := filepath.Join(base, filepath.FromSlash(cleanRel))
		if st, serr := os.Stat(filepath.Join(cand, "Chart.yaml")); serr == nil && !st.IsDir() {
			return cand, "", cleanRel, nil
		}
		if st, serr := os.Stat(cand); serr == nil && !st.IsDir() {
			lower := strings.ToLower(cand)
			if strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.gz") {
				return "", cand, cleanRel, nil
			}
		}
	}
	return "", "", "", fmt.Errorf("%w: 指定的 chart_path %q 在离线包中不存在", ErrBadRequest, rawRelPath)
}

// DiscoverAllChartsInDir 发现离线包中的单个或多个 Chart 变体（如 single/ 与 cluster/），支持显式指定与声明式变体。
func DiscoverAllChartsInDir(rootDir, extractDir, requestedChartPath string, declaredVariants []MarketBundleVariantSpec) ([]DiscoveredChartCandidate, error) {
	if reqPath := strings.TrimSpace(requestedChartPath); reqPath != "" {
		dir, tgz, cleanRel, err := resolveChartCandidateAtRelPath(rootDir, extractDir, reqPath)
		if err != nil {
			return nil, err
		}
		variant, label := "default", defaultVariantLabel("default")
		for _, v := range declaredVariants {
			if vClean, verr := sanitizeArchiveRelPath(v.ChartPath); verr == nil && vClean == cleanRel {
				variant = firstNonEmpty(strings.ToLower(strings.TrimSpace(v.Name)), variant)
				label = firstNonEmpty(strings.TrimSpace(v.Label), defaultVariantLabel(variant))
				break
			}
		}
		return []DiscoveredChartCandidate{{Variant: variant, VariantLabel: label, ChartDir: dir, ChartTGZ: tgz, RelPath: cleanRel}}, nil
	}

	if len(declaredVariants) > 0 {
		out, seen := make([]DiscoveredChartCandidate, 0, len(declaredVariants)), make(map[string]bool, len(declaredVariants))
		for _, v := range declaredVariants {
			dir, tgz, cleanRel, err := resolveChartCandidateAtRelPath(rootDir, extractDir, v.ChartPath)
			if err != nil {
				return nil, err
			}
			vName := firstNonEmpty(strings.ToLower(strings.TrimSpace(v.Name)), deriveVariantFromRelPath(cleanRel))
			if seen[vName] {
				return nil, fmt.Errorf("%w: bundle 清单声明了重复的 Chart 变体名称 %q", ErrBadRequest, vName)
			}
			seen[vName] = true
			out = append(out, DiscoveredChartCandidate{
				Variant: vName, VariantLabel: firstNonEmpty(strings.TrimSpace(v.Label), defaultVariantLabel(vName)),
				ChartDir: dir, ChartTGZ: tgz, RelPath: cleanRel,
			})
		}
		return out, nil
	}

	if st, serr := os.Stat(filepath.Join(rootDir, "Chart.yaml")); serr == nil && !st.IsDir() {
		return []DiscoveredChartCandidate{{
			Variant: "default", VariantLabel: defaultVariantLabel("default"), ChartDir: rootDir, RelPath: computeRelPathOrDot(extractDir, rootDir),
		}}, nil
	}

	chartDirs := walkChartDirs(rootDir)
	if len(chartDirs) == 1 {
		return []DiscoveredChartCandidate{{
			Variant: "default", VariantLabel: defaultVariantLabel("default"), ChartDir: chartDirs[0], RelPath: computeRelPathOrDot(extractDir, chartDirs[0]),
		}}, nil
	}
	if len(chartDirs) >= 2 {
		return buildVariantCandidatesFromPaths(rootDir, extractDir, chartDirs, false)
	}

	var tgzFiles []string
	if entries, rerr := os.ReadDir(rootDir); rerr == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".tgz") {
				if p := filepath.Join(rootDir, e.Name()); !isDockerOrOCITar(p) {
					tgzFiles = append(tgzFiles, p)
				}
			}
		}
	}
	sort.Strings(tgzFiles)
	if len(tgzFiles) == 1 {
		return []DiscoveredChartCandidate{{
			Variant: "default", VariantLabel: defaultVariantLabel("default"), ChartTGZ: tgzFiles[0], RelPath: computeRelPathOrDot(extractDir, tgzFiles[0]),
		}}, nil
	}
	if len(tgzFiles) >= 2 {
		return buildVariantCandidatesFromPaths(rootDir, extractDir, tgzFiles, true)
	}
	return []DiscoveredChartCandidate{}, nil
}

func walkChartDirs(rootDir string) []string {
	skipAnyDepth := map[string]bool{
		"charts": true, "tmpcharts": true, "images": true, "__macosx": true,
	}
	skipRootHooks := map[string]bool{
		"flyway": true, "nacos": true,
	}
	var chartDirs []string
	_ = filepath.WalkDir(rootDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || !d.IsDir() {
			return nil
		}
		if p != rootDir {
			lower := strings.ToLower(d.Name())
			if skipAnyDepth[lower] || (filepath.Dir(p) == rootDir && skipRootHooks[lower]) {
				return filepath.SkipDir
			}
			if st, serr := os.Stat(filepath.Join(p, "Chart.yaml")); serr == nil && !st.IsDir() {
				chartDirs = append(chartDirs, p)
				return filepath.SkipDir
			}
		}
		return nil
	})
	sort.Strings(chartDirs)
	return chartDirs
}

func buildVariantCandidatesFromPaths(rootDir, extractDir string, paths []string, isTGZ bool) ([]DiscoveredChartCandidate, error) {
	out, seen := make([]DiscoveredChartCandidate, 0, len(paths)), make(map[string]bool, len(paths))
	for _, p := range paths {
		var vName string
		if isTGZ {
			stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
			vName = firstNonEmpty(strings.ToLower(strings.TrimSpace(stem)), "default")
		} else {
			relToRoot, _ := filepath.Rel(rootDir, p)
			vName = deriveVariantFromRelPath(filepath.ToSlash(relToRoot))
		}
		if seen[vName] {
			return nil, fmt.Errorf("%w: 检测到重复的 Chart 变体名称 %q", ErrBadRequest, vName)
		}
		seen[vName] = true
		cand := DiscoveredChartCandidate{Variant: vName, VariantLabel: defaultVariantLabel(vName), RelPath: computeRelPathOrDot(extractDir, p)}
		if isTGZ {
			cand.ChartTGZ = p
		} else {
			cand.ChartDir = p
		}
		out = append(out, cand)
	}
	return out, nil
}

func deriveVariantFromRelPath(relSlash string) string {
	cleaned := strings.Trim(path.Clean(strings.TrimPrefix(relSlash, "./")), "/")
	if cleaned == "" || cleaned == "." {
		return "default"
	}
	segs := strings.Split(cleaned, "/")
	v := strings.ToLower(strings.TrimSpace(segs[0]))
	if len(segs) >= 2 && (v == "variants" || v == "charts") {
		v = strings.ToLower(strings.TrimSpace(segs[1]))
	}
	if v == "" || v == "." {
		return "default"
	}
	return v
}

func computeRelPathOrDot(baseDir, target string) string {
	if strings.TrimSpace(baseDir) == "" {
		return filepath.ToSlash(filepath.Base(target))
	}
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return filepath.ToSlash(filepath.Base(target))
	}
	return firstNonEmpty(strings.TrimPrefix(filepath.ToSlash(rel), "./"), ".")
}

// DeduplicateSubchartsInDir 清理 chartDir 中可能触发 Helm loader.LoadDir 冲突的 tmpcharts/ 与重复子 Chart（目录与同名 .tgz 共存）。
func DeduplicateSubchartsInDir(chartDir string) error {
	if strings.TrimSpace(chartDir) == "" {
		return nil
	}
	for _, tmp := range []string{filepath.Join(chartDir, "tmpcharts"), filepath.Join(chartDir, "charts", "tmpcharts")} {
		if _, err := os.Stat(tmp); err == nil {
			if rerr := os.RemoveAll(tmp); rerr != nil {
				return fmt.Errorf("清理临时子 Chart 目录 %s 失败: %w", tmp, rerr)
			}
		}
	}
	chartsDir := filepath.Join(chartDir, "charts")
	entries, err := os.ReadDir(chartsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	unpackedNames := make(map[string]bool)
	var subDirs, tgzFiles []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(chartsDir, name)
		if e.IsDir() {
			subDirs = append(subDirs, full)
			unpackedNames[strings.ToLower(name)] = true
			if cn := readChartYAMLName(filepath.Join(full, "Chart.yaml")); cn != "" {
				unpackedNames[strings.ToLower(cn)] = true
			}
		} else if strings.HasSuffix(strings.ToLower(name), ".tgz") {
			tgzFiles = append(tgzFiles, full)
		}
	}
	for _, tgzPath := range tgzFiles {
		if matchesUnpackedSubchart(tgzPath, unpackedNames) {
			if rerr := os.Remove(tgzPath); rerr != nil && !os.IsNotExist(rerr) {
				return fmt.Errorf("移除重复子 Chart 归档 %s 失败: %w", tgzPath, rerr)
			}
		}
	}
	for _, sd := range subDirs {
		if err := DeduplicateSubchartsInDir(sd); err != nil {
			return err
		}
	}
	return nil
}

func readChartYAMLName(chartYAMLPath string) string {
	raw, err := os.ReadFile(chartYAMLPath)
	if err != nil {
		return ""
	}
	var meta struct {
		Name string `json:"name"`
	}
	if yaml.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return strings.TrimSpace(meta.Name)
}

func matchesUnpackedSubchart(tgzPath string, unpackedNames map[string]bool) bool {
	if len(unpackedNames) == 0 {
		return false
	}
	if cn := readChartNameFromTGZ(tgzPath); cn != "" && unpackedNames[strings.ToLower(cn)] {
		return true
	}
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(tgzPath), ".tgz"))
	for name := range unpackedNames {
		if stem == name {
			return true
		}
		if strings.HasPrefix(stem, name+"-") {
			rest := stem[len(name)+1:]
			if len(rest) > 0 && ((rest[0] >= '0' && rest[0] <= '9') || (rest[0] == 'v' && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9')) {
				return true
			}
		}
	}
	return false
}

func readChartNameFromTGZ(tgzPath string) string {
	f, err := os.Open(tgzPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return ""
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, 16<<20))
	for {
		hdr, err := tr.Next()
		if err != nil {
			return ""
		}
		parts := strings.Split(path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./")), "/")
		if len(parts) == 2 && parts[1] == "Chart.yaml" {
			raw, rerr := io.ReadAll(io.LimitReader(tr, 256*1024))
			if rerr != nil {
				return ""
			}
			var meta struct {
				Name string `json:"name"`
			}
			if yaml.Unmarshal(raw, &meta) == nil {
				return strings.TrimSpace(meta.Name)
			}
			return ""
		}
	}
}

// ComputeChartTemplateDigestFull 递归计算根 Chart 及所有子 Chart（ch.Dependencies()）的模板、CRD 与 schema 确定性摘要。
func ComputeChartTemplateDigestFull(ch *chart.Chart) string {
	h := sha256.New()
	hashChartTemplateNode(h, ch, "")
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func hashChartTemplateNode(h hash.Hash, ch *chart.Chart, prefix string) {
	if ch == nil {
		return
	}
	if prefix != "" {
		h.Write([]byte(prefix))
		h.Write([]byte{0})
	}
	if ch.Metadata != nil {
		mc := *ch.Metadata
		mc.AppVersion = ""
		if b, err := json.Marshal(mc); err == nil {
			h.Write(b)
		}
	}
	var files []*chart.File
	for _, rf := range ch.Raw {
		if rf == nil {
			continue
		}
		norm := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rf.Name, "\\", "/"), "./"))
		if strings.HasPrefix(norm, "templates/") || strings.HasPrefix(norm, "crds/") || norm == "values.schema.json" {
			files = append(files, &chart.File{Name: norm, Data: rf.Data})
		}
	}
	if len(files) == 0 {
		files = append(files, ch.Templates...)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		h.Write([]byte(f.Name))
		h.Write([]byte{0})
		h.Write(f.Data)
	}
	deps := append([]*chart.Chart(nil), ch.Dependencies()...)
	sort.Slice(deps, func(i, j int) bool {
		ni, nj := chartDepSortKey(deps[i]), chartDepSortKey(deps[j])
		if ni != nj {
			return ni < nj
		}
		return deps[i].ChartPath() < deps[j].ChartPath()
	})
	for _, dep := range deps {
		hashChartTemplateNode(h, dep, prefix+"/charts/"+chartDepSortKey(dep))
	}
}

func chartDepSortKey(ch *chart.Chart) string {
	if ch == nil || ch.Metadata == nil {
		return ""
	}
	return ch.Metadata.Name + "@" + ch.Metadata.Version
}

// IsTopLevelBundleLifecycleScript 判断路径是否为离线包顶层（或单层包裹目录下）的运维生命周期脚本。
// Chart 内部目录（如 files/*.sh、charts/*/files/*.sh、templates/*.sh）一律返回 false 以免误伤内部配置脚本。
func IsTopLevelBundleLifecycleScript(relPath string) bool {
	clean := strings.TrimPrefix(path.Clean(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"), "./")), "/")
	if clean == "" || clean == "." {
		return false
	}
	segs := strings.Split(clean, "/")
	if len(segs) > 2 {
		return false
	}
	if len(segs) == 2 {
		switch strings.ToLower(segs[0]) {
		case "files", "templates", "charts", "crds", "scripts", "bin":
			return false
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	if !strings.HasSuffix(base, ".sh") {
		return false
	}
	return strings.HasPrefix(base, "install") || strings.HasPrefix(base, "uninstall") ||
		base == "restart.sh" || base == "status.sh" || base == "podlist.sh" ||
		base == "log.sh" || base == "logs.sh" || base == "deploy.sh"
}

// NormalizeChartToDeterministicTGZFull 将 Helm Chart 规范化打包为确定性 .tgz，保留 charts/ 子图与 Chart 内部 files/*.sh。
func NormalizeChartToDeterministicTGZFull(ch *chart.Chart, skipTopLevelScripts bool) ([]byte, error) {
	if ch == nil || ch.Metadata == nil || strings.TrimSpace(ch.Metadata.Name) == "" {
		return nil, errors.New("chart metadata is incomplete")
	}
	root := strings.TrimSpace(ch.Metadata.Name)
	files, seen := make([]*chart.File, 0, len(ch.Raw)), make(map[string]bool)
	for _, f := range ch.Raw {
		if f == nil {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./"))
		if clean == "." || clean == "" || (skipTopLevelScripts && IsTopLevelBundleLifecycleScript(clean)) || seen[clean] {
			continue
		}
		seen[clean] = true
		files = append(files, &chart.File{Name: clean, Data: f.Data})
	}
	if len(files) == 0 {
		collectSyntheticChartFiles(ch, "", skipTopLevelScripts, seen, &files)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	zeroTime := time.Unix(0, 0).UTC()
	gw.Header.ModTime, gw.Header.OS = zeroTime, 255
	tw := tar.NewWriter(gw)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: root + "/" + f.Name, Mode: 0o644, Size: int64(len(f.Data)), ModTime: zeroTime, Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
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

func collectSyntheticChartFiles(ch *chart.Chart, prefix string, skipTopLevel bool, seen map[string]bool, out *[]*chart.File) {
	add := func(rel string, data []byte) {
		full := rel
		if prefix != "" {
			full = prefix + "/" + rel
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(full, "\\", "/"), "./"))
		if clean == "." || clean == "" || seen[clean] || (skipTopLevel && prefix == "" && IsTopLevelBundleLifecycleScript(clean)) {
			return
		}
		seen[clean] = true
		*out = append(*out, &chart.File{Name: clean, Data: data})
	}
	if mb, err := yaml.Marshal(ch.Metadata); err == nil {
		add("Chart.yaml", mb)
	}
	if len(ch.Values) > 0 {
		if vb, err := yaml.Marshal(ch.Values); err == nil {
			add("values.yaml", vb)
		}
	}
	if len(ch.Schema) > 0 {
		add("values.schema.json", ch.Schema)
	}
	for _, t := range ch.Templates {
		if t != nil {
			add(t.Name, t.Data)
		}
	}
	for _, f := range ch.Files {
		if f != nil {
			add(f.Name, f.Data)
		}
	}
	for _, dep := range ch.Dependencies() {
		if dep != nil && dep.Metadata != nil && dep.Metadata.Name != "" {
			subPrefix := "charts/" + dep.Metadata.Name
			if prefix != "" {
				subPrefix = prefix + "/" + subPrefix
			}
			collectSyntheticChartFiles(dep, subPrefix, false, seen, out)
		}
	}
}

// DetectBinaryMiddlewareSpec 识别 deploy.json 中的 runtimeType="binary" 中间件包描述符。
func DetectBinaryMiddlewareSpec(rootDir, extractDir string, deployDefaults map[string]interface{}) *MarketBinaryMiddlewareSpec {
	if deployDefaults == nil {
		if loaded, err := loadOptionalJSONMapStrict(rootDir, extractDir, "deploy.json"); err == nil {
			deployDefaults = loaded
		}
	}
	if len(deployDefaults) == 0 || !strings.EqualFold(firstMapString(deployDefaults, "runtimeType", "runtime_type"), "binary") {
		return nil
	}
	candidate := firstMapString(deployDefaults, "middlewareType", "middleware_type")
	if candidate == "" {
		if list, ok := deployDefaults["deploymentNames"].([]interface{}); ok && len(list) > 0 {
			switch item := list[0].(type) {
			case map[string]interface{}:
				candidate = firstMapString(item, "deploymentName", "name")
			case string:
				candidate = strings.TrimSpace(item)
			}
		}
	}
	if candidate == "" && strings.TrimSpace(rootDir) != "" {
		candidate = filepath.Base(rootDir)
	}
	var restartMode string
	restartUnits := []string{}
	if rm, ok := deployDefaults["restart"].(map[string]interface{}); ok {
		restartMode = firstMapString(rm, "mode")
		if units, ok := rm["units"].([]interface{}); ok {
			for _, u := range units {
				if s := strings.TrimSpace(fmt.Sprint(u)); s != "" && s != "<nil>" {
					restartUnits = append(restartUnits, s)
				}
			}
		}
	}
	return &MarketBinaryMiddlewareSpec{
		MiddlewareType: normalizeBinaryMiddlewareType(candidate),
		ServicePorts:   extractIntSlice(deployDefaults["servicePorts"]),
		RestartMode:    restartMode,
		RestartUnits:   restartUnits,
	}
}

func firstMapString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func extractIntSlice(raw interface{}) []int {
	out := []int{}
	arr, ok := raw.([]interface{})
	if !ok {
		return out
	}
	for _, item := range arr {
		switch v := item.(type) {
		case float64:
			out = append(out, int(v))
		case int:
			out = append(out, v)
		case int64:
			out = append(out, int(v))
		case json.Number:
			if n, err := v.Int64(); err == nil {
				out = append(out, int(n))
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

func normalizeBinaryMiddlewareType(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"redis", "mysql", "minio", "rabbitmq", "influxdb", "mongodb"} {
		if strings.HasPrefix(lower, prefix) {
			return prefix
		}
	}
	return lower
}

var (
	reValuesNamespaceLine = regexp.MustCompile(`(?m)^\s*namespace\s*:\s*.*\{\{-?\s*\.Values\.namespace\b`)
	reTemplateImageHost   = regexp.MustCompile(`(?i)image\s*:\s*["']?([a-zA-Z0-9.-]+(?:\.[a-zA-Z]{2,}|:\d+))/[^\s"'{}]+`)
	reTemplateSC          = regexp.MustCompile(`(?m)storageClassName\s*:\s*["']?([^"'\s{}#]+)`)
	reTemplateSCDefault   = regexp.MustCompile(`storageClass[^\n]*default\s+"([^"{}]+)"`)
	reTemplateRBAC        = regexp.MustCompile(`(?m)^\s*kind\s*:\s*["']?(Role|RoleBinding|ClusterRole|ClusterRoleBinding)["']?\s*(?:#.*)?$`)
)

// SniffChartEnvMetadata 从 Chart 的 values.yaml 与 templates 中嗅探命名空间键、源仓库、StorageClass、节点标签及 RBAC 资源。
func SniffChartEnvMetadata(ch *chart.Chart) (namespaceValueKey string, sourceRegistries []string, storageClasses []string, requiredNodeLabels []string, rbacResources []string) {
	regSet, scSet, lblSet, rbacSet := make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{})
	if ch != nil {
		sniffChartNodeMetadata(ch, &namespaceValueKey, regSet, scSet, lblSet, rbacSet)
	}
	return namespaceValueKey, sortedSetKeys(regSet), sortedSetKeys(scSet), sortedSetKeys(lblSet), sortedSetKeys(rbacSet)
}

func sniffChartNodeMetadata(ch *chart.Chart, nsKey *string, regSet, scSet, lblSet, rbacSet map[string]struct{}) {
	if ch == nil {
		return
	}
	vals := ch.Values
	if len(vals) == 0 {
		for _, rf := range ch.Raw {
			if rf != nil && strings.EqualFold(path.Base(rf.Name), "values.yaml") {
				_ = yaml.Unmarshal(rf.Data, &vals)
				break
			}
		}
	}
	sniffValuesMap(vals, regSet, scSet, lblSet)
	for _, t := range ch.Templates {
		if t == nil || len(t.Data) == 0 {
			continue
		}
		txt := string(t.Data)
		if *nsKey == "" && reValuesNamespaceLine.MatchString(txt) {
			*nsKey = "namespace"
		}
		for _, m := range reTemplateImageHost.FindAllStringSubmatch(txt, -1) {
			if host := normalizeRegistryHostCandidate(m[1]); host != "" {
				regSet[host] = struct{}{}
			}
		}
		for _, re := range []*regexp.Regexp{reTemplateSC, reTemplateSCDefault} {
			for _, m := range re.FindAllStringSubmatch(txt, -1) {
				if sc := strings.TrimSpace(m[1]); sc != "" && sc != "-" && sc != "null" && !strings.Contains(sc, "{{") {
					scSet[sc] = struct{}{}
				}
			}
		}
		for _, m := range reTemplateRBAC.FindAllStringSubmatch(txt, -1) {
			rbacSet[strings.TrimSpace(m[1])] = struct{}{}
		}
		extractTemplateNodeSelectors(txt, lblSet)
	}
	for _, dep := range ch.Dependencies() {
		sniffChartNodeMetadata(dep, nsKey, regSet, scSet, lblSet, rbacSet)
	}
}

func sniffValuesMap(v interface{}, regSet, scSet, lblSet map[string]struct{}) {
	switch val := v.(type) {
	case []interface{}:
		for _, item := range val {
			sniffValuesMap(item, regSet, scSet, lblSet)
		}
	case map[string]interface{}:
		for k, sub := range val {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "nodeselector" {
				if nm, ok := sub.(map[string]interface{}); ok {
					for nk, nv := range nm {
						if nk = strings.TrimSpace(nk); nk == "" {
							continue
						}
						vs := strings.TrimSpace(fmt.Sprint(nv))
						if nv == nil || vs == "" || vs == "<nil>" {
							lblSet[nk] = struct{}{}
						} else if !strings.Contains(vs, "{{") {
							lblSet[nk+"="+vs] = struct{}{}
						}
					}
				}
				continue
			}
			if s, ok := sub.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" && !strings.Contains(s, "{{") {
					if strings.Contains(lk, "storageclass") && s != "-" && s != "null" {
						scSet[s] = struct{}{}
					} else if lk == "registry" || lk == "imageprefix" || lk == "imageregistry" || lk == "registryhost" || lk == "hub" {
						if host := normalizeRegistryHostCandidate(s); host != "" {
							regSet[host] = struct{}{}
						}
					} else if (lk == "repository" || lk == "image") && strings.Contains(s, "/") {
						if host := normalizeRegistryHostCandidate(s[:strings.Index(s, "/")]); host != "" {
							regSet[host] = struct{}{}
						}
					}
				}
			}
			sniffValuesMap(sub, regSet, scSet, lblSet)
		}
	}
}

func normalizeRegistryHostCandidate(raw string) string {
	s := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "https://"), "http://")
	if idx := strings.Index(s, "/"); idx > 0 {
		s = s[:idx]
	}
	s = strings.Trim(s, "/")
	if s != "" && !strings.ContainsAny(s, " \t\r\n{}") && (strings.ContainsAny(s, ".:") || s == "localhost") {
		return strings.ToLower(s)
	}
	return ""
}

func extractTemplateNodeSelectors(txt string, lblSet map[string]struct{}) {
	inBlock, baseIndent := false, 0
	for _, line := range strings.Split(txt, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if !inBlock || indent <= baseIndent {
			inBlock = strings.HasPrefix(trimmed, "nodeSelector:") && strings.TrimSpace(strings.TrimPrefix(trimmed, "nodeSelector:")) == ""
			if inBlock {
				baseIndent = indent
			}
			continue
		}
		if strings.Contains(trimmed, "{{") {
			continue
		}
		if colon := strings.Index(trimmed, ":"); colon > 0 {
			k := strings.TrimSpace(trimmed[:colon])
			v := strings.Trim(strings.TrimSpace(trimmed[colon+1:]), `"'`)
			if k != "" && !strings.ContainsAny(k, "{}") {
				if v == "" {
					lblSet[k] = struct{}{}
				} else {
					lblSet[k+"="+v] = struct{}{}
				}
			}
		}
	}
}

func sortedSetKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedJSONMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResolveEffectiveAppVersion 当 Chart.yaml 的 appVersion 为空时，依次回退至主镜像 Tag 与 Chart Version。
func ResolveEffectiveAppVersion(meta *chart.Metadata, images []ParsedMarketImage) string {
	if meta != nil && strings.TrimSpace(meta.AppVersion) != "" {
		return strings.TrimSpace(meta.AppVersion)
	}
	for _, img := range images {
		if tag := strings.TrimSpace(img.ImageTag); tag != "" && !strings.EqualFold(tag, "latest") {
			return tag
		}
	}
	for _, img := range images {
		if tag := strings.TrimSpace(img.ImageTag); tag != "" {
			return tag
		}
	}
	if meta != nil && strings.TrimSpace(meta.Version) != "" {
		return strings.TrimSpace(meta.Version)
	}
	return ""
}
