package service

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"
)

var (
	reExtractDirVerSuffix = regexp.MustCompile(`(?i)[-_]v?(\d+(?:\.\d+){1,4}(?:[-+][0-9A-Za-z.-]+)?)$`)
	reDigitsOnly          = regexp.MustCompile(`^\d+$`)
	reNonIdentChar        = regexp.MustCompile(`[^a-zA-Z0-9_]`)
	reNonDNSChar          = regexp.MustCompile(`[^a-z0-9-]`)
)

type synthK8sDoc struct {
	sourceFile string
	kind       string
	name       string
	obj        map[string]interface{}
}

type synthConfigMountRef struct {
	cmName    string
	subPaths  []string
	mountBase []string
}

// NormalizeToSemVer 将常见四段版本号（如 1.8.0.2）或两段/带 v 前缀版本规范化为合法 SemVer 2.0 字符串。
func NormalizeToSemVer(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if s == "" {
		return "0.1.0"
	}
	if v, err := semver.StrictNewVersion(s); err == nil {
		return v.String()
	}

	core, buildMeta := s, ""
	if plus := strings.Index(core, "+"); plus >= 0 {
		buildMeta = core[plus:]
		core = core[:plus]
	}
	pre := ""
	if dash := strings.Index(core, "-"); dash >= 0 {
		pre = core[dash+1:]
		core = core[:dash]
	}

	parts := strings.Split(core, ".")
	if len(parts) >= 4 && allNumericParts(parts[:3]) {
		maj, _ := strconv.Atoi(parts[0])
		min, _ := strconv.Atoi(parts[1])
		pat, _ := strconv.Atoi(parts[2])
		var preParts []string
		for _, p := range parts[3:] {
			if clean := sanitizeSemVerIdent(p); clean != "" {
				preParts = append(preParts, clean)
			}
		}
		if pre != "" {
			for _, p := range strings.Split(pre, ".") {
				if clean := sanitizeSemVerIdent(p); clean != "" {
					preParts = append(preParts, clean)
				}
			}
		}
		cand := fmt.Sprintf("%d.%d.%d", maj, min, pat)
		if len(preParts) > 0 {
			cand += "-" + strings.Join(preParts, ".")
		}
		cand += buildMeta
		if v, err := semver.StrictNewVersion(cand); err == nil {
			return v.String()
		}
	}

	if len(parts) == 2 && allNumericParts(parts) {
		maj, _ := strconv.Atoi(parts[0])
		min, _ := strconv.Atoi(parts[1])
		cand := fmt.Sprintf("%d.%d.0", maj, min)
		if pre != "" {
			cand += "-" + sanitizeSemVerIdent(pre)
		}
		cand += buildMeta
		if v, err := semver.StrictNewVersion(cand); err == nil {
			return v.String()
		}
	}

	if len(parts) == 1 && allNumericParts(parts) {
		maj, _ := strconv.Atoi(parts[0])
		cand := fmt.Sprintf("%d.0.0", maj)
		if v, err := semver.StrictNewVersion(cand); err == nil {
			return v.String()
		}
	}

	if v, err := semver.NewVersion(s); err == nil {
		cand := fmt.Sprintf("%d.%d.%d", v.Major(), v.Minor(), v.Patch())
		if v.Prerelease() != "" {
			cand += "-" + v.Prerelease()
		}
		if v.Metadata() != "" {
			cand += "+" + v.Metadata()
		}
		if sv, serr := semver.StrictNewVersion(cand); serr == nil {
			return sv.String()
		}
	}
	return "0.1.0"
}

func allNumericParts(parts []string) bool {
	for _, p := range parts {
		if !reDigitsOnly.MatchString(strings.TrimSpace(p)) {
			return false
		}
	}
	return len(parts) > 0
}

func sanitizeSemVerIdent(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if reDigitsOnly.MatchString(s) {
		n, err := strconv.Atoi(s)
		if err == nil {
			return strconv.Itoa(n)
		}
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// SynthesizeChartFromManifestDir 将非 Chart 的原生 K8s YAML 目录（如 seata-server.yaml + application.yml）合成为标准内存 Helm Chart。
// 当目录为 binary 运行时或未包含有效 K8s YAML 文档时返回 (nil, "", nil)。
func SynthesizeChartFromManifestDir(rootDir, extractDir, bundleFileName string, meta ParsedBundleMeta, images []ParsedMarketImage) (*chart.Chart, string, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, "", nil
	}
	if deployDefaults, err := loadOptionalJSONMapStrict(rootDir, extractDir, "deploy.json"); err == nil && deployDefaults != nil {
		if DetectBinaryMiddlewareSpec(rootDir, extractDir, deployDefaults) != nil {
			return nil, "", nil
		}
	}
	metaV2, err := LoadBundleMetaV2Strict(rootDir, extractDir)
	if err != nil {
		return nil, "", err
	}
	if strings.EqualFold(strings.TrimSpace(metaV2.RuntimeType), "binary") {
		return nil, "", nil
	}

	docs, err := scanSynthK8sDocuments(rootDir)
	if err != nil {
		return nil, "", err
	}
	if len(docs) == 0 {
		return nil, "", nil
	}

	appName := resolveSynthAppName(rootDir, bundleFileName, metaV2, docs)
	rawVersion := resolveSynthRawVersion(rootDir, bundleFileName, meta, metaV2, images, docs)
	chartVersion := NormalizeToSemVer(rawVersion)
	appVersion := rawVersion
	if metaV2.ManifestPackaging != nil && strings.TrimSpace(metaV2.ManifestPackaging.AppVersion) != "" {
		appVersion = strings.TrimSpace(metaV2.ManifestPackaging.AppVersion)
	}
	if strings.TrimSpace(appVersion) == "" {
		appVersion = chartVersion
	}

	values := make(map[string]interface{})
	cmTemplates, err := synthesizeMissingConfigMaps(rootDir, docs, metaV2, values)
	if err != nil {
		return nil, "", err
	}

	unquotedReplacements := make(map[string]string)
	parameterizeSynthDocs(docs, values, unquotedReplacements)

	buffered := make([]*loader.BufferedFile, 0, len(docs)+len(cmTemplates)+2)
	chartMeta := &chart.Metadata{
		APIVersion:  chart.APIVersionV2,
		Name:        appName,
		Version:     chartVersion,
		AppVersion:  appVersion,
		Description: firstNonEmpty(strings.TrimSpace(meta.Description), strings.TrimSpace(metaV2.Description), appName+" (synthesized from K8s manifests)"),
		Type:        "application",
	}
	chartMetaBytes, err := yaml.Marshal(chartMeta)
	if err != nil {
		return nil, "", fmt.Errorf("生成合成 Chart.yaml 失败: %w", err)
	}
	buffered = append(buffered, &loader.BufferedFile{Name: "Chart.yaml", Data: chartMetaBytes})

	valuesBytes, err := yaml.Marshal(values)
	if err != nil {
		return nil, "", fmt.Errorf("生成合成 values.yaml 失败: %w", err)
	}
	if len(values) == 0 {
		valuesBytes = []byte("{}\n")
	}
	buffered = append(buffered, &loader.BufferedFile{Name: "values.yaml", Data: valuesBytes})

	usedTplNames := make(map[string]int)
	for _, d := range docs {
		rawDoc, merr := yaml.Marshal(d.obj)
		if merr != nil {
			return nil, "", fmt.Errorf("序列化合成模板 %s/%s 失败: %w", d.kind, d.name, merr)
		}
		renderedTpl := applySynthPlaceholderReplacements(string(rawDoc), unquotedReplacements)
		tplName := uniqueSynthTemplatePath(d.kind, d.name, usedTplNames)
		buffered = append(buffered, &loader.BufferedFile{Name: tplName, Data: []byte(renderedTpl)})
	}
	for _, cm := range cmTemplates {
		buffered = append(buffered, cm)
	}

	ch, err := loader.LoadFiles(buffered)
	if err != nil {
		return nil, "", fmt.Errorf("%w: 合成 Helm Chart 加载校验失败: %v", ErrBadRequest, err)
	}
	return ch, computeRelPathOrDot(extractDir, rootDir), nil
}

func scanSynthK8sDocuments(rootDir string) ([]synthK8sDoc, error) {
	skipAnyDepth := map[string]bool{
		"images": true, "__macosx": true, "charts": true, "tmpcharts": true, ".git": true,
	}
	skipRootHooks := map[string]bool{
		"flyway": true, "nacos": true,
	}
	skipFiles := map[string]bool{
		"bundle.yaml": true, "bundle.yml": true, "chart.yaml": true,
		"values.yaml": true, "questions.yaml": true, "questions.yml": true,
	}
	var yamlFiles []string
	err := filepath.WalkDir(rootDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if p != rootDir {
				lower := strings.ToLower(d.Name())
				if skipAnyDepth[lower] || (filepath.Dir(p) == rootDir && skipRootHooks[lower]) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		lower := strings.ToLower(d.Name())
		if skipFiles[lower] {
			return nil
		}
		if strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml") {
			yamlFiles = append(yamlFiles, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(yamlFiles)

	var docs []synthK8sDoc
	for _, fp := range yamlFiles {
		raw, rerr := os.ReadFile(fp)
		if rerr != nil {
			return nil, rerr
		}
		for _, part := range splitYAMLDocuments(string(raw)) {
			var obj map[string]interface{}
			if uerr := yaml.Unmarshal([]byte(part), &obj); uerr != nil || obj == nil {
				continue
			}
			apiVer, _ := obj["apiVersion"].(string)
			kind, _ := obj["kind"].(string)
			if strings.TrimSpace(apiVer) == "" || strings.TrimSpace(kind) == "" {
				continue
			}
			name := ""
			if metaMap, ok := obj["metadata"].(map[string]interface{}); ok {
				name, _ = metaMap["name"].(string)
			}
			docs = append(docs, synthK8sDoc{
				sourceFile: fp,
				kind:       strings.TrimSpace(kind),
				name:       strings.TrimSpace(name),
				obj:        obj,
			})
		}
	}
	return docs, nil
}

func resolveSynthAppName(rootDir, bundleFileName string, metaV2 *ParsedBundleMetaV2, docs []synthK8sDoc) string {
	if metaV2 != nil && metaV2.ManifestPackaging != nil && strings.TrimSpace(metaV2.ManifestPackaging.AppName) != "" {
		if s := sanitizeChartName(metaV2.ManifestPackaging.AppName); s != "" {
			return s
		}
	}
	for _, prioKind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Service"} {
		for _, d := range docs {
			if strings.EqualFold(d.kind, prioKind) && d.name != "" {
				if s := sanitizeChartName(d.name); s != "" {
					return s
				}
			}
		}
	}
	for _, d := range docs {
		if d.name != "" {
			if s := sanitizeChartName(d.name); s != "" {
				return s
			}
		}
	}
	stem := strings.TrimSuffix(filepath.Base(bundleFileName), filepath.Ext(bundleFileName))
	stem = strings.TrimSuffix(stem, ".tar")
	cand := firstNonEmpty(stem, filepath.Base(rootDir))
	cand = reExtractDirVerSuffix.ReplaceAllString(cand, "")
	if s := sanitizeChartName(cand); s != "" {
		return s
	}
	return "synthesized-app"
}

func sanitizeChartName(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	cleaned := reNonDNSChar.ReplaceAllString(lower, "-")
	cleaned = strings.Trim(cleaned, "-")
	for strings.Contains(cleaned, "--") {
		cleaned = strings.ReplaceAll(cleaned, "--", "-")
	}
	if len(cleaned) > 53 {
		cleaned = strings.TrimRight(cleaned[:53], "-")
	}
	return cleaned
}

func resolveSynthRawVersion(rootDir, bundleFileName string, meta ParsedBundleMeta, metaV2 *ParsedBundleMetaV2, images []ParsedMarketImage, docs []synthK8sDoc) string {
	if v := strings.TrimSpace(meta.Version); v != "" {
		return v
	}
	if metaV2 != nil {
		if v := strings.TrimSpace(metaV2.Version); v != "" {
			return v
		}
		if metaV2.ManifestPackaging != nil && strings.TrimSpace(metaV2.ManifestPackaging.Version) != "" {
			return strings.TrimSpace(metaV2.ManifestPackaging.Version)
		}
	}
	for _, img := range images {
		if t := strings.TrimSpace(img.ImageTag); t != "" && !strings.EqualFold(t, "latest") {
			return t
		}
	}
	for _, d := range docs {
		for _, imgRef := range collectWorkloadImageRefs(d.obj) {
			_, _, tag := SplitImageRef(imgRef)
			if tag != "" && !strings.EqualFold(tag, "latest") {
				return tag
			}
		}
	}
	if m := reExtractDirVerSuffix.FindStringSubmatch(filepath.Base(rootDir)); len(m) == 2 {
		return m[1]
	}
	stem := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(bundleFileName), ".gz"), ".tgz")
	stem = strings.TrimSuffix(stem, ".tar")
	if m := reExtractDirVerSuffix.FindStringSubmatch(stem); len(m) == 2 {
		return m[1]
	}
	return "0.1.0"
}

func collectWorkloadImageRefs(obj map[string]interface{}) []string {
	podSpec := extractSynthPodSpec(obj)
	if podSpec == nil {
		return nil
	}
	var refs []string
	for _, key := range []string{"containers", "initContainers", "ephemeralContainers"} {
		arr, ok := podSpec[key].([]interface{})
		if !ok {
			continue
		}
		for _, item := range arr {
			if c, ok := item.(map[string]interface{}); ok {
				if img, ok := c["image"].(string); ok && strings.TrimSpace(img) != "" {
					refs = append(refs, strings.TrimSpace(img))
				}
			}
		}
	}
	return refs
}

func extractSynthPodSpec(obj map[string]interface{}) map[string]interface{} {
	kind, _ := obj["kind"].(string)
	spec, ok := obj["spec"].(map[string]interface{})
	if !ok {
		return nil
	}
	switch kind {
	case "Pod":
		return spec
	case "CronJob":
		if jt, ok := spec["jobTemplate"].(map[string]interface{}); ok {
			if jspec, ok := jt["spec"].(map[string]interface{}); ok {
				if tpl, ok := jspec["template"].(map[string]interface{}); ok {
					if ps, ok := tpl["spec"].(map[string]interface{}); ok {
						return ps
					}
				}
			}
		}
	default:
		if tpl, ok := spec["template"].(map[string]interface{}); ok {
			if ps, ok := tpl["spec"].(map[string]interface{}); ok {
				return ps
			}
		}
	}
	return nil
}

func synthesizeMissingConfigMaps(rootDir string, docs []synthK8sDoc, metaV2 *ParsedBundleMetaV2, values map[string]interface{}) ([]*loader.BufferedFile, error) {
	definedCMs := make(map[string]bool)
	for _, d := range docs {
		if strings.EqualFold(d.kind, "ConfigMap") && d.name != "" {
			definedCMs[d.name] = true
		}
	}

	refsByCM := make(map[string]*synthConfigMountRef)
	for _, d := range docs {
		ps := extractSynthPodSpec(d.obj)
		if ps == nil {
			continue
		}
		volToCM := make(map[string]string)
		if vols, ok := ps["volumes"].([]interface{}); ok {
			for _, item := range vols {
				vm, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				vName, _ := vm["name"].(string)
				cmObj, ok := vm["configMap"].(map[string]interface{})
				if !ok {
					continue
				}
				cmName, _ := cmObj["name"].(string)
				cmName = strings.TrimSpace(cmName)
				if cmName == "" || definedCMs[cmName] {
					continue
				}
				if vName != "" {
					volToCM[vName] = cmName
				}
				if refsByCM[cmName] == nil {
					refsByCM[cmName] = &synthConfigMountRef{cmName: cmName}
				}
			}
		}
		for _, cKey := range []string{"containers", "initContainers"} {
			arr, ok := ps[cKey].([]interface{})
			if !ok {
				continue
			}
			for _, item := range arr {
				c, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				mounts, ok := c["volumeMounts"].([]interface{})
				if !ok {
					continue
				}
				for _, mItem := range mounts {
					mMap, ok := mItem.(map[string]interface{})
					if !ok {
						continue
					}
					vName, _ := mMap["name"].(string)
					cmName := volToCM[vName]
					if cmName == "" {
						continue
					}
					if sp, _ := mMap["subPath"].(string); strings.TrimSpace(sp) != "" {
						refsByCM[cmName].subPaths = append(refsByCM[cmName].subPaths, strings.TrimSpace(sp))
					}
					if mp, _ := mMap["mountPath"].(string); strings.TrimSpace(mp) != "" {
						refsByCM[cmName].mountBase = append(refsByCM[cmName].mountBase, path.Base(strings.TrimSpace(mp)))
					}
				}
			}
		}
	}

	explicitSpecs := make(map[string]MarketManifestPackagingConfigMapSpec)
	if metaV2 != nil && metaV2.ManifestPackaging != nil {
		for _, spec := range metaV2.ManifestPackaging.ConfigMaps {
			if strings.TrimSpace(spec.Name) != "" {
				explicitSpecs[strings.TrimSpace(spec.Name)] = spec
				if !definedCMs[spec.Name] && refsByCM[spec.Name] == nil {
					refsByCM[spec.Name] = &synthConfigMountRef{cmName: spec.Name}
				}
			}
		}
	}
	if len(refsByCM) == 0 {
		return nil, nil
	}

	candidateFiles := listSynthCandidateConfigFiles(rootDir)
	cmNames := make([]string, 0, len(refsByCM))
	for cmName := range refsByCM {
		cmNames = append(cmNames, cmName)
	}
	sort.Strings(cmNames)

	configFilesVal := make(map[string]interface{})
	var cmTemplates []*loader.BufferedFile
	usedSafeKeys := make(map[string]bool)

	for _, cmName := range cmNames {
		ref := refsByCM[cmName]
		dataMap := resolveConfigMapFiles(rootDir, cmName, ref, explicitSpecs[cmName], candidateFiles, len(cmNames) == 1)
		if len(dataMap) == 0 {
			continue
		}
		safeKey := uniqueSafeKey(cmName, usedSafeKeys)
		valEntry := make(map[string]interface{}, len(dataMap))
		for k, v := range dataMap {
			valEntry[k] = v
		}
		configFilesVal[safeKey] = valEntry

		tplContent := fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n  namespace: {{ .Release.Namespace }}\ndata:\n{{- if .Values.configFiles.%s }}\n{{- toYaml .Values.configFiles.%s | nindent 2 }}\n{{- end }}\n",
			cmName, safeKey, safeKey)
		cmTemplates = append(cmTemplates, &loader.BufferedFile{
			Name: fmt.Sprintf("templates/configmap-%s.yaml", sanitizeChartName(cmName)),
			Data: []byte(tplContent),
		})
	}
	if len(configFilesVal) > 0 {
		values["configFiles"] = configFilesVal
	}
	return cmTemplates, nil
}

func listSynthCandidateConfigFiles(rootDir string) []string {
	skipAnyDepth := map[string]bool{
		"images": true, "__macosx": true, "charts": true, "tmpcharts": true, ".git": true,
	}
	skipRootHooks := map[string]bool{
		"flyway": true, "nacos": true,
	}
	skipNames := map[string]bool{
		"bundle.yaml": true, "bundle.yml": true, "bundle.json": true,
		"deploy.json": true, "chart.yaml": true, "values.yaml": true,
		"questions.yaml": true, "questions.yml": true,
	}
	var out []string
	_ = filepath.WalkDir(rootDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if p != rootDir {
				lower := strings.ToLower(d.Name())
				if skipAnyDepth[lower] || (filepath.Dir(p) == rootDir && skipRootHooks[lower]) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		lower := strings.ToLower(d.Name())
		if skipNames[lower] || strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".tar") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.gz") {
			return nil
		}
		out = append(out, p)
		return nil
	})
	sort.Strings(out)
	return out
}

func resolveConfigMapFiles(rootDir, cmName string, ref *synthConfigMountRef, explicit MarketManifestPackagingConfigMapSpec, candidateFiles []string, singleMissingCM bool) map[string]string {
	out := make(map[string]string)
	if len(explicit.Files) > 0 {
		for key, rel := range explicit.Files {
			if raw, ok := readSafeRelativeFile(rootDir, rel); ok {
				out[firstNonEmpty(key, filepath.Base(rel))] = raw
			}
		}
	}
	if explicit.FilePath != "" {
		if raw, ok := readSafeRelativeFile(rootDir, explicit.FilePath); ok {
			key := firstNonEmpty(explicit.Key, filepath.Base(explicit.FilePath))
			out[key] = raw
		}
	}
	if len(out) > 0 {
		return out
	}

	wantedNames := append([]string{}, ref.subPaths...)
	wantedNames = append(wantedNames, ref.mountBase...)
	for _, want := range wantedNames {
		wantBase := filepath.Base(want)
		for _, fp := range candidateFiles {
			if strings.EqualFold(filepath.Base(fp), wantBase) {
				if raw, err := os.ReadFile(fp); err == nil && !isK8sManifestFile(raw) {
					out[wantBase] = string(raw)
					break
				}
			}
		}
	}
	if len(out) > 0 {
		return out
	}

	cmLower := strings.ToLower(cmName)
	for _, fp := range candidateFiles {
		base := filepath.Base(fp)
		baseLower := strings.ToLower(base)
		stem := strings.TrimSuffix(baseLower, filepath.Ext(baseLower))
		if stem == cmLower || baseLower == cmLower {
			if raw, err := os.ReadFile(fp); err == nil && !isK8sManifestFile(raw) {
				out[base] = string(raw)
			}
		}
	}
	if len(out) > 0 {
		return out
	}

	if singleMissingCM {
		for _, common := range []string{"application.yml", "application.yaml", "application.properties", "config.yml", "config.yaml", "nginx.conf"} {
			for _, fp := range candidateFiles {
				if strings.EqualFold(filepath.Base(fp), common) {
					if raw, err := os.ReadFile(fp); err == nil && !isK8sManifestFile(raw) {
						out[filepath.Base(fp)] = string(raw)
						return out
					}
				}
			}
		}
	}
	return out
}

func readSafeRelativeFile(rootDir, rel string) (string, bool) {
	clean, err := sanitizeArchiveRelPath(rel)
	if err != nil {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(clean)))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func isK8sManifestFile(raw []byte) bool {
	for _, part := range splitYAMLDocuments(string(raw)) {
		var obj map[string]interface{}
		if yaml.Unmarshal([]byte(part), &obj) == nil && obj != nil {
			av, _ := obj["apiVersion"].(string)
			kd, _ := obj["kind"].(string)
			if strings.TrimSpace(av) != "" && strings.TrimSpace(kd) != "" {
				return true
			}
		}
	}
	return false
}

var clusterScopedSynthKinds = map[string]bool{
	"Namespace": true, "Node": true, "PersistentVolume": true,
	"StorageClass": true, "ClusterRole": true, "ClusterRoleBinding": true,
	"CustomResourceDefinition": true,
}

func parameterizeSynthDocs(docs []synthK8sDoc, values map[string]interface{}, unquoted map[string]string) {
	workloadWithReplicas := 0
	for _, d := range docs {
		if spec, ok := d.obj["spec"].(map[string]interface{}); ok {
			if _, hasRep := spec["replicas"]; hasRep {
				workloadWithReplicas++
			}
		}
	}

	serviceWithNodePort := 0
	for _, d := range docs {
		if strings.EqualFold(d.kind, "Service") {
			if spec, ok := d.obj["spec"].(map[string]interface{}); ok {
				if ports, ok := spec["ports"].([]interface{}); ok {
					for _, p := range ports {
						if pm, ok := p.(map[string]interface{}); ok {
							if _, hasNP := pm["nodePort"]; hasNP {
								serviceWithNodePort++
							}
						}
					}
				}
			}
		}
	}

	imagesMap := make(map[string]interface{})
	workloadsMap := make(map[string]interface{})
	serviceMap := make(map[string]interface{})
	usedImgKeys := make(map[string]bool)
	usedWorkloadKeys := make(map[string]bool)
	usedSvcKeys := make(map[string]bool)

	for _, d := range docs {
		if !clusterScopedSynthKinds[d.kind] {
			metaMap, ok := d.obj["metadata"].(map[string]interface{})
			if !ok {
				metaMap = make(map[string]interface{})
				d.obj["metadata"] = metaMap
			}
			metaMap["namespace"] = "{{ .Release.Namespace }}"
		}

		if spec, ok := d.obj["spec"].(map[string]interface{}); ok {
			if repVal, hasRep := spec["replicas"]; hasRep {
				if workloadWithReplicas == 1 {
					values["replicas"] = repVal
					token := "__KUBEA_TMPL_REPLICAS__"
					spec["replicas"] = token
					unquoted[token] = "{{ .Values.replicas }}"
				} else {
					wKey := uniqueSafeKey(firstNonEmpty(d.name, strings.ToLower(d.kind)), usedWorkloadKeys)
					workloadsMap[wKey] = map[string]interface{}{"replicas": repVal}
					token := "__KUBEA_TMPL_REP_" + wKey + "__"
					spec["replicas"] = token
					unquoted[token] = fmt.Sprintf("{{ .Values.workloads.%s.replicas }}", wKey)
				}
			}
			if strings.EqualFold(d.kind, "Service") {
				if ports, ok := spec["ports"].([]interface{}); ok {
					for idx, item := range ports {
						pm, ok := item.(map[string]interface{})
						if !ok {
							continue
						}
						npVal, hasNP := pm["nodePort"]
						if !hasNP {
							continue
						}
						if serviceWithNodePort == 1 {
							serviceMap["nodePort"] = npVal
							token := "__KUBEA_TMPL_SVC_NODEPORT__"
							pm["nodePort"] = token
							unquoted[token] = "{{ .Values.service.nodePort }}"
						} else {
							pName, _ := pm["name"].(string)
							rawKey := fmt.Sprintf("%s_%s", firstNonEmpty(d.name, "svc"), firstNonEmpty(pName, strconv.Itoa(idx)))
							sKey := uniqueSafeKey(rawKey, usedSvcKeys)
							serviceMap[sKey] = map[string]interface{}{"nodePort": npVal}
							token := "__KUBEA_TMPL_SVC_" + sKey + "__"
							pm["nodePort"] = token
							unquoted[token] = fmt.Sprintf("{{ .Values.service.%s.nodePort }}", sKey)
						}
					}
				}
			}
		}

		if ps := extractSynthPodSpec(d.obj); ps != nil {
			for _, cKey := range []string{"containers", "initContainers", "ephemeralContainers"} {
				arr, ok := ps[cKey].([]interface{})
				if !ok {
					continue
				}
				for _, item := range arr {
					c, ok := item.(map[string]interface{})
					if !ok {
						continue
					}
					imgStr, ok := c["image"].(string)
					if !ok || strings.TrimSpace(imgStr) == "" {
						continue
					}
					cName, _ := c["name"].(string)
					iKey := uniqueSafeKey(firstNonEmpty(cName, d.name, "app"), usedImgKeys)
					imagesMap[iKey] = strings.TrimSpace(imgStr)
					c["image"] = fmt.Sprintf("{{ .Values.images.%s }}", iKey)
				}
			}
		}
	}

	if len(imagesMap) > 0 {
		values["images"] = imagesMap
	}
	if len(workloadsMap) > 0 {
		values["workloads"] = workloadsMap
	}
	if len(serviceMap) > 0 {
		values["service"] = serviceMap
	}
}

func uniqueSafeKey(raw string, used map[string]bool) string {
	base := reNonIdentChar.ReplaceAllString(strings.TrimSpace(raw), "_")
	base = strings.Trim(base, "_")
	if base == "" {
		base = "item"
	}
	if base[0] >= '0' && base[0] <= '9' {
		base = "k_" + base
	}
	cand := base
	for i := 2; used[cand]; i++ {
		cand = fmt.Sprintf("%s_%d", base, i)
	}
	used[cand] = true
	return cand
}

func applySynthPlaceholderReplacements(yamlText string, unquoted map[string]string) string {
	out := yamlText
	for token, expr := range unquoted {
		out = strings.ReplaceAll(out, `"`+token+`"`, expr)
		out = strings.ReplaceAll(out, `'`+token+`'`, expr)
		out = strings.ReplaceAll(out, token, expr)
	}
	return out
}

func uniqueSynthTemplatePath(kind, name string, used map[string]int) string {
	kPart := firstNonEmpty(sanitizeChartName(kind), "resource")
	nPart := firstNonEmpty(sanitizeChartName(name), "item")
	base := fmt.Sprintf("templates/%s-%s", kPart, nPart)
	used[base]++
	if used[base] == 1 {
		return base + ".yaml"
	}
	return fmt.Sprintf("%s-%d.yaml", base, used[base])
}
