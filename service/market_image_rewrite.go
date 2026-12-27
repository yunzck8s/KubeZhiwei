package service

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/postrender"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const defaultHarborProject = "kubernetes"

// workloadKinds 列出包含 PodTemplateSpec 或直接 PodSpec 的 K8s 工作负载资源类型。
var workloadKinds = map[string]bool{
	"Deployment":            true,
	"StatefulSet":           true,
	"DaemonSet":             true,
	"ReplicaSet":            true,
	"ReplicationController": true,
	"Job":                   true,
	"CronJob":               true,
	"Pod":                   true,
}

// explicitImageCRDKinds 列出已知包含特定镜像字段的 VictoriaMetrics 与 OpenTelemetry CRD 类型。
var explicitImageCRDKinds = map[string]bool{
	"VMAgent":                true,
	"VMCluster":              true,
	"VMAlert":                true,
	"VMAlertmanager":         true,
	"VMAuth":                 true,
	"VMSingle":               true,
	"OpenTelemetryCollector": true,
	"Instrumentation":        true,
}

// ignoredCRDWalkKinds 列出不应遍历 spec 改写镜像的元数据定义资源。
var ignoredCRDWalkKinds = map[string]bool{
	"CustomResourceDefinition": true,
}

// MarketResolvedImage 描述单容器镜像在渲染后重写管线中的解析与改写结果。
type MarketResolvedImage struct {
	SourceImage   string `json:"source_image"`
	TargetImage   string `json:"target_image"`
	Workload      string `json:"workload"`
	Container     string `json:"container"`
	Rewritten     bool   `json:"rewritten"`
	MatchedBy     string `json:"matched_by"`               // "artifact" | "override" | "registry_prefix" | "unchanged"
	SyncSource    string `json:"sync_source,omitempty"`    // "target_cached" | "s3_archive" | "registry_copy" | "evicted_unavailable"
	SourceCluster string `json:"source_cluster,omitempty"` // sync_source == "registry_copy" 时的来源集群
}

// MarketImageRewritePostRenderer 实现 Helm postrender.PostRenderer，
// 按 ImageOverrides -> Artifacts -> SourceRegistries 优先级重写渲染产物中的容器镜像地址，
// 并支持通过 Next 串联下游 PostRenderer（如安全护栏 helmGuardPostRenderer）。
type MarketImageRewritePostRenderer struct {
	PullRegistry     string
	ProjectPrefix    string
	SourceRegistries []string
	Artifacts        []store.MarketImageArtifact
	ImageOverrides   map[string]string
	Next             postrender.PostRenderer
	Resolved         []MarketResolvedImage
	RewrittenCount   int
}

// BuildTargetImageRefSmart 解析源镜像引用并保留原始 project/path 层级（单段名补默认 projectPrefix），
// 返回推送地址 pushRef、拉取地址 pullRef、仓库路径 repoPath 与 Harbor 项目名 harborProject。
func BuildTargetImageRefSmart(pushEndpoint, pullRegistry, projectPrefix, sourceImage, overrideTag string) (pushRef, pullRef, repoPath, harborProject string) {
	_, imgName, imgTag := SplitImageRef(sourceImage)
	if t := strings.TrimSpace(overrideTag); t != "" {
		imgTag = t
	}
	cleanName := strings.Trim(strings.TrimSpace(imgName), "/")
	if cleanName == "" {
		return "", "", "", ""
	}
	if idx := strings.Index(cleanName, "/"); idx > 0 {
		repoPath = cleanName
		harborProject = cleanName[:idx]
	} else {
		prefix := strings.Trim(strings.TrimSpace(projectPrefix), "/")
		if prefix == "" {
			prefix = defaultHarborProject
		}
		repoPath = prefix + "/" + cleanName
		harborProject = prefix
	}
	pushBase := trimRegistryBase(pushEndpoint)
	pullBase := firstNonEmpty(trimRegistryBase(pullRegistry), pushBase)
	pushRef = joinRegistryImageRef(pushBase, repoPath, imgTag)
	pullRef = joinRegistryImageRef(pullBase, repoPath, imgTag)
	return pushRef, pullRef, repoPath, harborProject
}

// RewriteManifestImages 对多文档 YAML 清单执行容器与 CRD 镜像重写（供 Helm 之外的 Kustomize / 原生清单步骤复用）。
func RewriteManifestImages(rawManifest string, pullRegistry, projectPrefix string, sourceRegistries []string, artifacts []store.MarketImageArtifact, imageOverrides map[string]string) (rewrittenYAML string, resolved []MarketResolvedImage, count int, err error) {
	pr := &MarketImageRewritePostRenderer{
		PullRegistry:     pullRegistry,
		ProjectPrefix:    projectPrefix,
		SourceRegistries: sourceRegistries,
		Artifacts:        artifacts,
		ImageOverrides:   imageOverrides,
		Resolved:         make([]MarketResolvedImage, 0),
	}
	outBuf, runErr := pr.Run(bytes.NewBufferString(rawManifest))
	if runErr != nil {
		return "", nil, 0, runErr
	}
	return outBuf.String(), pr.Resolved, pr.RewrittenCount, nil
}

// Run 遍历 Helm 渲染后的多文档 YAML，重写工作负载与 CRD 资源容器镜像并记录解析明细。
func (r *MarketImageRewritePostRenderer) Run(rendered *bytes.Buffer) (*bytes.Buffer, error) {
	if r.Resolved == nil {
		r.Resolved = make([]MarketResolvedImage, 0)
	}
	if rendered == nil {
		if r.Next != nil {
			return r.Next.Run(&bytes.Buffer{})
		}
		return &bytes.Buffer{}, nil
	}
	rawManifest := rendered.String()
	docs := splitYAMLDocuments(rawManifest)
	if len(docs) == 0 {
		if r.Next != nil {
			return r.Next.Run(bytes.NewBufferString(rawManifest))
		}
		return bytes.NewBufferString(rawManifest), nil
	}

	sourceRegs := normalizeSourceRegistries(r.SourceRegistries)
	outDocs := make([]string, 0, len(docs))
	for _, doc := range docs {
		var obj map[string]interface{}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || len(obj) == 0 {
			outDocs = append(outDocs, doc)
			continue
		}
		kind, _ := obj["kind"].(string)
		workload := formatWorkloadRef(kind, obj)
		modified := false
		if workloadKinds[kind] {
			if podSpec := extractPodSpec(kind, obj); podSpec != nil {
				modified = r.rewritePodSpecImages(workload, podSpec, sourceRegs)
			}
		} else if !ignoredCRDWalkKinds[kind] {
			if spec, ok := obj["spec"].(map[string]interface{}); ok && spec != nil {
				modified = r.rewriteCRDImages(kind, workload, spec, sourceRegs)
			}
		}
		if modified {
			marshaled, err := yaml.Marshal(obj)
			if err != nil {
				return nil, err
			}
			outDocs = append(outDocs, strings.TrimSpace(string(marshaled)))
		} else {
			outDocs = append(outDocs, doc)
		}
	}

	outBuf := bytes.NewBufferString(strings.Join(outDocs, "\n---\n") + "\n")
	if r.Next != nil {
		return r.Next.Run(outBuf)
	}
	return outBuf, nil
}

func (r *MarketImageRewritePostRenderer) rewriteCRDImages(kind, workload string, spec map[string]interface{}, sourceRegs []string) bool {
	return r.rewriteCRDMap(workload, "", spec, sourceRegs, explicitImageCRDKinds[kind])
}

func (r *MarketImageRewritePostRenderer) rewriteCRDMap(workload, prefix string, m map[string]interface{}, sourceRegs []string, explicitCRD bool) bool {
	modified := r.rewritePodSpecImages(workload, m, sourceRegs)
	keys := make([]string, 0, len(m))
	for k := range m {
		if k == "containers" || k == "initContainers" || k == "ephemeralContainers" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		v := m[k]
		fieldPath := k
		if prefix != "" {
			fieldPath = prefix + "." + k
		}
		if k == "image" || k == "configReloaderImage" {
			switch tv := v.(type) {
			case string:
				if r.rewriteCRDStringImage(workload, fieldPath, tv, m, k, sourceRegs, explicitCRD) {
					modified = true
				}
			case map[string]interface{}:
				if _, hasRepo := tv["repository"].(string); hasRepo {
					if r.rewriteCRDRepoTagImage(workload, fieldPath, tv, sourceRegs, explicitCRD) {
						modified = true
					}
				} else if r.rewriteCRDMap(workload, fieldPath, tv, sourceRegs, explicitCRD) {
					modified = true
				}
			case []interface{}:
				if r.rewriteCRDSlice(workload, fieldPath, tv, sourceRegs, explicitCRD) {
					modified = true
				}
			}
			continue
		}
		switch tv := v.(type) {
		case map[string]interface{}:
			if r.rewriteCRDMap(workload, fieldPath, tv, sourceRegs, explicitCRD) {
				modified = true
			}
		case []interface{}:
			if r.rewriteCRDSlice(workload, fieldPath, tv, sourceRegs, explicitCRD) {
				modified = true
			}
		}
	}
	return modified
}

func (r *MarketImageRewritePostRenderer) rewriteCRDSlice(workload, prefix string, s []interface{}, sourceRegs []string, explicitCRD bool) bool {
	modified := false
	for i, item := range s {
		elemPath := fmt.Sprintf("%s[%d]", prefix, i)
		switch tv := item.(type) {
		case map[string]interface{}:
			if r.rewriteCRDMap(workload, elemPath, tv, sourceRegs, explicitCRD) {
				modified = true
			}
		case []interface{}:
			if r.rewriteCRDSlice(workload, elemPath, tv, sourceRegs, explicitCRD) {
				modified = true
			}
		}
	}
	return modified
}

func (r *MarketImageRewritePostRenderer) rewriteCRDStringImage(workload, containerLabel, rawImg string, holder map[string]interface{}, key string, sourceRegs []string, recordUnchanged bool) bool {
	srcImg := strings.TrimSpace(rawImg)
	if srcImg == "" {
		return false
	}
	targetImg, matchedBy := r.resolveContainerImage(srcImg, sourceRegs)
	rewritten := targetImg != "" && targetImg != srcImg
	if !rewritten && !recordUnchanged && !r.matchesAnySource(srcImg, sourceRegs) {
		return false
	}
	if rewritten {
		holder[key] = targetImg
		r.RewrittenCount++
	} else if targetImg == "" {
		targetImg = srcImg
	}
	r.Resolved = append(r.Resolved, MarketResolvedImage{
		SourceImage: srcImg,
		TargetImage: targetImg,
		Workload:    workload,
		Container:   containerLabel,
		Rewritten:   rewritten,
		MatchedBy:   matchedBy,
	})
	return rewritten
}

func (r *MarketImageRewritePostRenderer) rewriteCRDRepoTagImage(workload, containerLabel string, imgMap map[string]interface{}, sourceRegs []string, recordUnchanged bool) bool {
	rawRepo, _ := imgMap["repository"].(string)
	repo := strings.TrimSpace(rawRepo)
	if repo == "" {
		return false
	}
	rawTag, hasTagField := imgMap["tag"].(string)
	tag := strings.TrimSpace(rawTag)
	srcImg := repo
	if tag != "" {
		srcImg = repo + ":" + tag
	}
	targetImg, matchedBy := r.resolveContainerImage(srcImg, sourceRegs)
	rewritten := targetImg != "" && targetImg != srcImg
	if !rewritten && !recordUnchanged && !r.matchesAnySource(srcImg, sourceRegs) {
		return false
	}
	if rewritten {
		newRepo, newTag, hasExplicitTag := splitImageRepoAndTag(targetImg)
		if tag != "" {
			if newRepo != "" && newRepo != repo {
				imgMap["repository"] = newRepo
			}
			if hasExplicitTag && newTag != "" && newTag != tag {
				imgMap["tag"] = newTag
			}
		} else {
			_, _, repoHadTag := splitImageRepoAndTag(repo)
			if repoHadTag {
				imgMap["repository"] = targetImg
			} else if newRepo != "" && newRepo != repo {
				imgMap["repository"] = newRepo
			}
			if hasTagField && hasExplicitTag && newTag != "" && rawTag == "" && matchedBy == "override" {
				imgMap["tag"] = newTag
			}
		}
		r.RewrittenCount++
	} else if targetImg == "" {
		targetImg = srcImg
	}
	r.Resolved = append(r.Resolved, MarketResolvedImage{
		SourceImage: srcImg,
		TargetImage: targetImg,
		Workload:    workload,
		Container:   containerLabel,
		Rewritten:   rewritten,
		MatchedBy:   matchedBy,
	})
	return rewritten
}

func (r *MarketImageRewritePostRenderer) matchesAnySource(srcImg string, sourceRegs []string) bool {
	if _, ok := matchImageOverride(srcImg, r.ImageOverrides); ok {
		return true
	}
	if _, ok := matchMarketArtifact(srcImg, r.Artifacts); ok {
		return true
	}
	return matchSourceRegistryHost(srcImg, sourceRegs)
}

func splitImageRepoAndTag(ref string) (repo, tag string, hasExplicitTag bool) {
	s := strings.TrimSpace(ref)
	if atIdx := strings.Index(s, "@"); atIdx > 0 {
		s = s[:atIdx]
	}
	lastSlash, lastColon := strings.LastIndex(s, "/"), strings.LastIndex(s, ":")
	if lastColon > lastSlash {
		return s[:lastColon], s[lastColon+1:], true
	}
	return s, "", false
}

func (r *MarketImageRewritePostRenderer) rewritePodSpecImages(workload string, podSpec map[string]interface{}, sourceRegs []string) bool {
	modified := false
	for _, field := range []string{"containers", "initContainers", "ephemeralContainers"} {
		list, ok := podSpec[field].([]interface{})
		if !ok {
			continue
		}
		for _, item := range list {
			cMap, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			srcImg, ok := cMap["image"].(string)
			if !ok || strings.TrimSpace(srcImg) == "" {
				continue
			}
			srcImg = strings.TrimSpace(srcImg)
			cName, _ := cMap["name"].(string)
			targetImg, matchedBy := r.resolveContainerImage(srcImg, sourceRegs)
			rewritten := targetImg != "" && targetImg != srcImg
			if rewritten {
				cMap["image"] = targetImg
				r.RewrittenCount++
				modified = true
			} else if targetImg == "" {
				targetImg = srcImg
			}
			r.Resolved = append(r.Resolved, MarketResolvedImage{
				SourceImage: srcImg,
				TargetImage: targetImg,
				Workload:    workload,
				Container:   cName,
				Rewritten:   rewritten,
				MatchedBy:   matchedBy,
			})
		}
	}
	return modified
}

func (r *MarketImageRewritePostRenderer) resolveContainerImage(srcImg string, sourceRegs []string) (target, matchedBy string) {
	if overrideTarget, ok := matchImageOverride(srcImg, r.ImageOverrides); ok {
		if overrideTarget == srcImg {
			return overrideTarget, "unchanged"
		}
		return overrideTarget, "override"
	}
	pullReg := trimRegistryBase(r.PullRegistry)
	if pullReg != "" {
		if art, ok := matchMarketArtifact(srcImg, r.Artifacts); ok {
			_, pullRef, _, _ := BuildTargetImageRefSmart("", pullReg, r.ProjectPrefix, art.SourceImage, art.ImageTag)
			if pullRef != "" {
				if pullRef == srcImg {
					return pullRef, "unchanged"
				}
				return pullRef, "artifact"
			}
		}
		if matchSourceRegistryHost(srcImg, sourceRegs) {
			_, pullRef, _, _ := BuildTargetImageRefSmart("", pullReg, r.ProjectPrefix, srcImg, "")
			if pullRef != "" {
				if pullRef == srcImg {
					return pullRef, "unchanged"
				}
				return pullRef, "registry_prefix"
			}
		}
	}
	return srcImg, "unchanged"
}

func extractPodSpec(kind string, obj map[string]interface{}) map[string]interface{} {
	spec, _ := obj["spec"].(map[string]interface{})
	if spec == nil {
		return nil
	}
	switch kind {
	case "Pod":
		return spec
	case "CronJob":
		jt, _ := spec["jobTemplate"].(map[string]interface{})
		if jt == nil {
			return nil
		}
		jtSpec, _ := jt["spec"].(map[string]interface{})
		if jtSpec == nil {
			return nil
		}
		tpl, _ := jtSpec["template"].(map[string]interface{})
		if tpl == nil {
			return nil
		}
		podSpec, _ := tpl["spec"].(map[string]interface{})
		return podSpec
	default:
		tpl, _ := spec["template"].(map[string]interface{})
		if tpl == nil {
			return nil
		}
		podSpec, _ := tpl["spec"].(map[string]interface{})
		return podSpec
	}
}

func formatWorkloadRef(kind string, obj map[string]interface{}) string {
	meta, _ := obj["metadata"].(map[string]interface{})
	if meta != nil {
		if name, ok := meta["name"].(string); ok && strings.TrimSpace(name) != "" {
			return kind + "/" + strings.TrimSpace(name)
		}
	}
	return kind
}

func matchImageOverride(srcImg string, overrides map[string]string) (string, bool) {
	if len(overrides) == 0 {
		return "", false
	}
	_, srcName, srcTag := SplitImageRef(srcImg)
	candidates := []string{
		srcImg,
		srcName + ":" + srcTag,
		srcName,
	}
	if strings.HasPrefix(srcName, "library/") {
		shortName := strings.TrimPrefix(srcName, "library/")
		candidates = append(candidates, shortName+":"+srcTag, shortName)
	}
	for _, key := range candidates {
		if val, ok := overrides[key]; ok {
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				return trimmed, true
			}
		}
	}
	return "", false
}

func matchMarketArtifact(srcImg string, artifacts []store.MarketImageArtifact) (store.MarketImageArtifact, bool) {
	if len(artifacts) == 0 {
		return store.MarketImageArtifact{}, false
	}
	for _, art := range artifacts {
		if strings.TrimSpace(art.SourceImage) == srcImg {
			return art, true
		}
	}
	_, srcName, srcTag := SplitImageRef(srcImg)
	srcNameTag := srcName + ":" + srcTag
	for _, art := range artifacts {
		artName, artTag := imageArtifactNameTag(art)
		_, rawName, rawTag := SplitImageRef(art.SourceImage)
		if artName+":"+artTag == srcNameTag || rawName+":"+rawTag == srcNameTag {
			return art, true
		}
	}
	var uniqueMatch *store.MarketImageArtifact
	matchCount := 0
	for i := range artifacts {
		artName, _ := imageArtifactNameTag(artifacts[i])
		_, rawName, _ := SplitImageRef(artifacts[i].SourceImage)
		if artName == srcName || rawName == srcName {
			uniqueMatch = &artifacts[i]
			matchCount++
		}
	}
	if matchCount == 1 && uniqueMatch != nil {
		return *uniqueMatch, true
	}
	return store.MarketImageArtifact{}, false
}

func matchSourceRegistryHost(srcImg string, sourceRegs []string) bool {
	registryRepo, _, _ := SplitImageRef(srcImg)
	idx := strings.Index(registryRepo, "/")
	if idx <= 0 {
		return false
	}
	host := registryRepo[:idx]
	lowerRepo := strings.ToLower(registryRepo)
	for _, sr := range sourceRegs {
		if strings.Contains(sr, "/") {
			if strings.HasPrefix(lowerRepo+"/", strings.ToLower(sr)+"/") {
				return true
			}
			continue
		}
		if strings.EqualFold(host, sr) {
			return true
		}
	}
	return false
}

func normalizeSourceRegistries(regs []string) []string {
	out := make([]string, 0, len(regs))
	seen := make(map[string]bool)
	for _, r := range regs {
		norm := trimRegistryBase(r)
		if norm == "" {
			continue
		}
		key := strings.ToLower(norm)
		if !seen[key] {
			seen[key] = true
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return []string{defaultHarborDomain}
	}
	return out
}

func trimRegistryBase(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return strings.TrimRight(s, "/")
}

func joinRegistryImageRef(base, repoPath, tag string) string {
	if base != "" {
		return base + "/" + repoPath + ":" + tag
	}
	return repoPath + ":" + tag
}

func (e *MarketHelmEngine) resolveRegistryPullCoords(ctx context.Context, cluster string) (pullRegistry, projectPrefix string) {
	if e == nil || e.registry == nil {
		return "", ""
	}
	if reg, err := e.registry.ResolveRegistry(ctx, cluster); err == nil && reg != nil {
		return firstNonEmpty(reg.PullRegistry, reg.PushEndpoint), reg.ProjectPrefix
	}
	return "", ""
}

func resolveChartAlignmentHints(ch *chart.Chart, meta *ChartStoredMeta) (nsValueKey string, sourceRegs []string) {
	if meta != nil {
		nsValueKey = strings.TrimSpace(meta.NamespaceValueKey)
		sourceRegs = append(sourceRegs, meta.SourceRegistries...)
	}
	if ch != nil && (nsValueKey == "" || len(sourceRegs) == 0) {
		sniffNS, sniffRegs, _, _, _ := SniffChartEnvMetadata(ch)
		if nsValueKey == "" {
			nsValueKey = sniffNS
		}
		if len(sourceRegs) == 0 {
			sourceRegs = sniffRegs
		}
	}
	return nsValueKey, sourceRegs
}

func (e *MarketHelmEngine) buildImageRewritePostRenderer(
	ctx context.Context,
	cluster string,
	ch *chart.Chart,
	meta *ChartStoredMeta,
	artifacts []store.MarketImageArtifact,
	targetArt *store.MarketImageArtifact,
	imageOverrides map[string]string,
	next postrender.PostRenderer,
) *MarketImageRewritePostRenderer {
	pullReg, projPrefix := e.resolveRegistryPullCoords(ctx, cluster)
	_, sourceRegs := resolveChartAlignmentHints(ch, meta)
	effArts := make([]store.MarketImageArtifact, 0, len(artifacts)+1)
	effArts = append(effArts, artifacts...)
	if len(effArts) == 0 && targetArt != nil {
		effArts = append(effArts, *targetArt)
	}
	return &MarketImageRewritePostRenderer{
		PullRegistry:     pullReg,
		ProjectPrefix:    projPrefix,
		SourceRegistries: sourceRegs,
		Artifacts:        effArts,
		ImageOverrides:   imageOverrides,
		Next:             next,
		Resolved:         make([]MarketResolvedImage, 0),
	}
}

func extractRequiredNodeLabels(meta *ChartStoredMeta) []string {
	if meta != nil && meta.PreflightSpec != nil {
		return meta.PreflightSpec.RequiredNodeLabels
	}
	return nil
}

type stackImageSyncLookup struct {
	normCluster string
	targetRegID string
	artifacts   []store.MarketImageArtifact
	syncByArtID map[string][]store.MarketImageSyncRecord
}

func (s *MarketService) buildStackImageSyncLookup(ctx context.Context, normCluster, cvID string, arts []store.MarketImageArtifact) *stackImageSyncLookup {
	lookup := &stackImageSyncLookup{
		normCluster: normCluster,
		artifacts:   arts,
		syncByArtID: make(map[string][]store.MarketImageSyncRecord),
	}
	if reg, rerr := s.RegSvc().ResolveRegistry(ctx, normCluster); rerr == nil && reg != nil {
		lookup.targetRegID = strings.TrimSpace(reg.ID)
	}
	repo := s.repo()
	if repo == nil {
		return lookup
	}
	seenRec := make(map[string]bool)
	appendRecs := func(recs []store.MarketImageSyncRecord) {
		for _, rec := range recs {
			key := rec.ID
			if key == "" {
				key = rec.ArtifactID + "|" + rec.RegistryID + "|" + rec.Cluster
			}
			if seenRec[key] {
				continue
			}
			seenRec[key] = true
			lookup.syncByArtID[rec.ArtifactID] = append(lookup.syncByArtID[rec.ArtifactID], rec)
		}
	}
	if cvID != "" {
		if syncs, serr := repo.ListImageSyncRecords(ctx, cvID, ""); serr == nil {
			appendRecs(syncs)
		}
	}
	for _, art := range arts {
		if len(lookup.syncByArtID[art.ID]) == 0 || strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted") {
			if extra, serr := repo.ListImageSyncRecordsByArtifact(ctx, art.ID); serr == nil {
				appendRecs(extra)
			}
		}
	}
	return lookup
}

func annotateStackResolvedImages(imgs []MarketResolvedImage, lookup *stackImageSyncLookup) {
	if lookup == nil || len(imgs) == 0 {
		return
	}
	for i := range imgs {
		art, ok := matchMarketArtifact(imgs[i].SourceImage, lookup.artifacts)
		if !ok {
			continue
		}
		recs := lookup.syncByArtID[art.ID]
		cached := false
		for _, rec := range recs {
			if rec.Status != "synced" {
				continue
			}
			if rec.Cluster == lookup.normCluster || (lookup.targetRegID != "" && rec.RegistryID == lookup.targetRegID) {
				cached = true
				break
			}
		}
		if cached {
			imgs[i].SyncSource = "target_cached"
			imgs[i].SourceCluster = ""
			continue
		}
		if strings.EqualFold(strings.TrimSpace(art.TarStatus), "evicted") {
			sourceCluster := ""
			for _, rec := range recs {
				if rec.Status == "synced" && strings.TrimSpace(rec.Cluster) != "" && rec.Cluster != lookup.normCluster {
					sourceCluster = strings.TrimSpace(rec.Cluster)
					break
				}
			}
			if sourceCluster != "" {
				imgs[i].SyncSource = "registry_copy"
				imgs[i].SourceCluster = sourceCluster
			} else {
				imgs[i].SyncSource = "evicted_unavailable"
				imgs[i].SourceCluster = ""
			}
			continue
		}
		if strings.TrimSpace(art.TarObjectKey) != "" {
			imgs[i].SyncSource = "s3_archive"
			imgs[i].SourceCluster = ""
		}
	}
}
