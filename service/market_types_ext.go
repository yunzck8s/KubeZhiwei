package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// MarketUploadPartInfo 分片上传单分片结果描述
type MarketUploadPartInfo struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
	Size       int64  `json:"size"`
	ObjectKey  string `json:"object_key"`
}

// MarketStatusResp 应用市场就绪状态
type MarketStatusResp struct {
	Ready         bool   `json:"ready"`
	PostgresReady bool   `json:"postgres_ready"`
	S3Ready       bool   `json:"s3_ready"`
	Bucket        string `json:"bucket"`
	Reason        string `json:"reason,omitempty"`
}

// MarketChunkInitRequest 初始化分片上传请求
type MarketChunkInitRequest struct {
	Filename     string `json:"filename"`
	FileName     string `json:"file_name"`
	TotalSize    int64  `json:"total_size"`
	FileSize     int64  `json:"file_size"`
	PartSize     int64  `json:"part_size"`
	SHA256       string `json:"sha256"`
	AppID        string `json:"app_id"`
	AppSlug      string `json:"app_slug"`
	DisplayName  string `json:"display_name"`
	Category     string `json:"category"`
	AppType      string `json:"app_type"`
	RuntimeType  string `json:"runtime_type"`
	Variant      string `json:"variant"`
	BundleVer    string `json:"bundle_version"`
	ChartPath    string `json:"chart_path"`
	Changelog    string `json:"changelog"`
	SourceSystem string `json:"source_system"`
}

// MarketUploadMetadata 上传元数据入参
type MarketUploadMetadata struct {
	AppID        string `json:"app_id"`
	AppSlug      string `json:"app_slug"`
	DisplayName  string `json:"display_name"`
	Category     string `json:"category"`
	AppType      string `json:"app_type"`
	RuntimeType  string `json:"runtime_type"`
	Variant      string `json:"variant"`
	BundleVer    string `json:"bundle_version"`
	ChartPath    string `json:"chart_path"`
	Changelog    string `json:"changelog"`
	SourceSystem string `json:"source_system"`
	SHA256       string `json:"sha256"`
	DryRun       bool   `json:"dry_run"`
}

// MarketUploadChartInfo 上传结果中的 Chart 摘要
type MarketUploadChartInfo struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	AppVersion string `json:"app_version"`
	ChartPath  string `json:"chart_path,omitempty"`
	Digest     string `json:"digest"`
}

// MarketUploadResult 单次/分片完成/详情接口统一返回的解析结果
type MarketUploadResult struct {
	BundleID       string                      `json:"bundle_id"`
	Status         string                      `json:"status"`
	Outcome        string                      `json:"outcome"`
	ChangeType     string                      `json:"change_type"`
	RuntimeType    string                      `json:"runtime_type"`
	PackageFormat  string                      `json:"package_format"`
	PackageKind    string                      `json:"package_kind,omitempty"`
	ParseStage     string                      `json:"parse_stage,omitempty"`
	ProgressPct    int                         `json:"progress_pct,omitempty"`
	ErrorText      string                      `json:"error_text,omitempty"`
	StackSpec      json.RawMessage             `json:"stack_spec,omitempty"`
	AppID          string                      `json:"app_id"`
	AppSlug        string                      `json:"app_slug"`
	FileName       string                      `json:"file_name,omitempty"`
	ChartVersion   string                      `json:"chart_version,omitempty"`
	AppVersion     string                      `json:"app_version,omitempty"`
	Chart          *MarketUploadChartInfo      `json:"chart,omitempty"`
	Variants       []MarketUploadVariantView   `json:"variants"`
	HooksDetected  *MarketBundleHooksSpec      `json:"hooks_detected,omitempty"`
	BinarySpec     *MarketBinaryMiddlewareSpec `json:"binary_spec,omitempty"`
	Images         []MarketImageArtifactView   `json:"images"`
	DeployDefaults map[string]interface{}      `json:"deploy_defaults"`
	DeployHints    map[string]interface{}      `json:"deploy_hints"`
	Warnings        []string                    `json:"warnings"`
	AlreadyExists   bool                        `json:"already_exists"`
	RehydratedCount int                         `json:"rehydrated_count,omitempty"`
	SHA256          string                      `json:"sha256,omitempty"`
	SizeBytes      int64                       `json:"size_bytes,omitempty"`
	CreatedAt      string                      `json:"created_at,omitempty"`
}

// MarketChartVersionView Chart 版本对外 DTO
type MarketChartVersionView struct {
	ID                string                      `json:"id"`
	AppID             string                      `json:"app_id"`
	Version           string                      `json:"version"`
	Variant           string                      `json:"variant"`
	VariantLabel      string                      `json:"variant_label,omitempty"`
	PackageFormat     string                      `json:"package_format,omitempty"`
	PackageKind       string                      `json:"package_kind,omitempty"`
	StackSpec         json.RawMessage             `json:"stack_spec,omitempty"`
	StackAssetsKey    string                      `json:"stack_assets_key,omitempty"`
	AppVersion        string                      `json:"app_version"`
	Description       string                      `json:"description"`
	Digest            string                      `json:"digest"`
	ChartSize         int64                       `json:"chart_size"`
	Status            string                      `json:"status"`
	ReadmeMD          string                      `json:"readme_md,omitempty"`
	DefaultValuesYAML string                      `json:"default_values_yaml"`
	ValuesYAML        string                      `json:"values_yaml"`
	ValuesSchemaJSON  string                      `json:"values_schema_json,omitempty"`
	QuestionsYAML     string                      `json:"questions_yaml,omitempty"`
	DeployDefaults    map[string]interface{}      `json:"deploy_defaults,omitempty"`
	HooksSpec         *MarketBundleHooksSpec      `json:"hooks_spec,omitempty"`
	BinarySpec        *MarketBinaryMiddlewareSpec `json:"binary_spec,omitempty"`
	PreflightSpec     *MarketBundlePreflightSpec  `json:"preflight_spec,omitempty"`
	SourceRegistries  []string                    `json:"source_registries"`
	NamespaceValueKey string                      `json:"namespace_value_key,omitempty"`
	Changelog         string                      `json:"changelog,omitempty"`
	CreatedBy         string                      `json:"created_by"`
	CreatedAt         string                      `json:"created_at"`
	UpdatedAt         string                      `json:"updated_at"`
}

// MarketImageArtifactView 镜像制品对外 DTO
type MarketImageArtifactView struct {
	ID             string                        `json:"id"`
	AppID          string                        `json:"app_id"`
	ChartVersionID string                        `json:"chart_version_id"`
	ChartVersion   string                        `json:"chart_version,omitempty"`
	SourceImage    string                        `json:"source_image"`
	Repository     string                        `json:"repository"`
	Tag            string                        `json:"tag"`
	ImageName      string                        `json:"image_name"`
	ImageTag       string                        `json:"image_tag"`
	RegistryRepo   string                        `json:"registry_repo"`
	Digest         string                        `json:"digest"`
	Arch           string                        `json:"arch"`
	OS             string                        `json:"os"`
	Size           int64                         `json:"size"`
	SizeBytes      int64                         `json:"size_bytes"`
	TarSize        int64                         `json:"tar_size"`
	TarObjectKey   string                        `json:"tar_object_key,omitempty"`
	TarStatus      string                        `json:"tar_status,omitempty"`
	TarEvictedAt   string                        `json:"tar_evicted_at,omitempty"`
	LastUsedAt     string                        `json:"last_used_at,omitempty"`
	ExpiresAt      string                        `json:"expires_at,omitempty"`
	SharedCount    int                           `json:"shared_count,omitempty"`
	IndexDigest    string                        `json:"index_digest,omitempty"`
	Status         string                        `json:"status"`
	SyncRecords    []store.MarketImageSyncRecord `json:"sync_records"`
	CreatedAt      string                        `json:"created_at"`
}

func toChartVersionView(cv store.MarketChartVersion) MarketChartVersionView {
	var cm ChartStoredMeta
	if len(cv.ChartMeta) > 0 {
		_ = json.Unmarshal(cv.ChartMeta, &cm)
	}
	variant := firstNonEmpty(strings.TrimSpace(cv.Variant), strings.TrimSpace(cm.Variant), "default")
	pkgKind := firstNonEmpty(strings.TrimSpace(cv.PackageKind), strings.TrimSpace(cm.PackageKind))
	if pkgKind == "" && strings.EqualFold(strings.TrimSpace(cm.PackageFormat), "stack") {
		pkgKind = "stack"
	}
	stackAssetsKey := firstNonEmpty(strings.TrimSpace(cv.StackAssetsKey), strings.TrimSpace(cm.StackAssetsKey))
	return MarketChartVersionView{
		ID: cv.ID, AppID: cv.AppID, Version: cv.Version, Variant: variant,
		VariantLabel:      firstNonEmpty(strings.TrimSpace(cm.VariantLabel), defaultVariantLabel(variant)),
		PackageFormat:     firstNonEmpty(strings.TrimSpace(cm.PackageFormat), "helm"),
		PackageKind:       pkgKind,
		StackSpec:         cv.StackSpec,
		StackAssetsKey:    stackAssetsKey,
		AppVersion:        cv.AppVersion,
		Description:       cv.Description,
		Digest:            cv.Digest,
		ChartSize:         cv.ChartSize,
		Status:            cv.Status,
		ReadmeMD:          cv.ReadmeMD,
		DefaultValuesYAML: cv.ValuesYAML,
		ValuesYAML:        cv.ValuesYAML,
		ValuesSchemaJSON:  cv.ValuesSchemaJSON,
		QuestionsYAML:     cm.QuestionsYAML,
		DeployDefaults:    cm.DeployDefaults,
		HooksSpec:         cm.HooksSpec,
		BinarySpec:        cm.BinarySpec,
		PreflightSpec:     cm.PreflightSpec,
		SourceRegistries:  nonNilStrings(cm.SourceRegistries),
		NamespaceValueKey: cm.NamespaceValueKey,
		Changelog:         cm.Changelog,
		CreatedBy:         cv.CreatedBy,
		CreatedAt:         cv.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:         cv.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func toImageArtifactView(art store.MarketImageArtifact, chartVersion string, syncs []store.MarketImageSyncRecord) MarketImageArtifactView {
	_, imgName, imgTag := SplitImageRef(art.SourceImage)
	if art.ImageTag != "" {
		imgTag = art.ImageTag
	}
	repo := firstNonEmpty(art.RegistryRepo, imgName)
	if syncs == nil {
		syncs = []store.MarketImageSyncRecord{}
	}
	tarStatus := firstNonEmpty(strings.TrimSpace(art.TarStatus), "stored")
	var tarEvictedAt, lastUsedAt string
	if art.TarEvictedAt != nil && !art.TarEvictedAt.IsZero() {
		tarEvictedAt = art.TarEvictedAt.UTC().Format(time.RFC3339)
	}
	if art.LastUsedAt != nil && !art.LastUsedAt.IsZero() {
		lastUsedAt = art.LastUsedAt.UTC().Format(time.RFC3339)
	}
	return MarketImageArtifactView{
		ID: art.ID, AppID: art.AppID, ChartVersionID: art.ChartVersionID, ChartVersion: chartVersion,
		SourceImage: art.SourceImage, Repository: repo, Tag: imgTag, ImageName: imgName, ImageTag: imgTag,
		RegistryRepo: repo, Digest: art.Digest, Arch: art.Arch, OS: art.OS,
		Size: art.TarSize, SizeBytes: art.TarSize, TarSize: art.TarSize,
		TarObjectKey: art.TarObjectKey, TarStatus: tarStatus, TarEvictedAt: tarEvictedAt,
		LastUsedAt: lastUsedAt, IndexDigest: art.IndexDigest,
		Status: art.Status, SyncRecords: syncs, CreatedAt: art.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// MarketUploadVariantView 描述单次上传或离线包详情中的单个 Chart 变体摘要。
type MarketUploadVariantView struct {
	Variant       string `json:"variant"`
	VariantLabel  string `json:"variant_label"`
	ChartVersion  string `json:"chart_version"`
	AppVersion    string `json:"app_version"`
	ChartPath     string `json:"chart_path,omitempty"`
	Digest        string `json:"digest"`
	PackageFormat string `json:"package_format"`
}

// ParsedChartVariant 描述离线包中解析出的单个 Chart 变体完整制品与元信息。
type ParsedChartVariant struct {
	Variant              string                     `json:"variant"`
	VariantLabel         string                     `json:"variant_label"`
	ChartName            string                     `json:"chart_name"`
	ChartVersion         string                     `json:"chart_version"`
	AppVersion           string                     `json:"app_version"`
	ChartPath            string                     `json:"chart_path"`
	Description          string                     `json:"description"`
	HomeURL              string                     `json:"home_url"`
	IconURL              string                     `json:"icon_url"`
	ChartTGZ             []byte                     `json:"-"`
	ChartContentSHA256   string                     `json:"chart_content_sha256"`
	TemplateDigest       string                     `json:"template_digest"`
	NonImageValuesDigest string                     `json:"non_image_values_digest"`
	DefaultValuesYAML    string                     `json:"default_values_yaml"`
	ValuesSchemaJSON     string                     `json:"values_schema_json"`
	QuestionsYAML        string                     `json:"questions_yaml"`
	ReadmeMD             string                     `json:"readme_md"`
	PackageFormat        string                     `json:"package_format"`
	PreflightSpec        *MarketBundlePreflightSpec `json:"preflight_spec,omitempty"`
	SourceRegistries     []string                   `json:"source_registries"`
	NamespaceValueKey    string                     `json:"namespace_value_key,omitempty"`
}

// MarketSyncAllImagesRequest 批量同步应用镜像请求体。
type MarketSyncAllImagesRequest struct {
	Cluster        string `json:"cluster"`
	ChartVersionID string `json:"chart_version_id"`
	Variant        string `json:"variant"`
}

// MarketBatchImageSyncResult 并发批量同步 Chart 镜像的汇总结果。
type MarketBatchImageSyncResult struct {
	Total   int                           `json:"total"`
	Synced  int                           `json:"synced"`
	Failed  int                           `json:"failed"`
	Records []store.MarketImageSyncRecord `json:"records"`
}

// MarketToolImageHint 描述应用市场中已入库的工具镜像（如 flyway）在目标集群的可用拉取引用。
type MarketToolImageHint struct {
	AppID       string `json:"app_id"`
	AppSlug     string `json:"app_slug"`
	ImageID     string `json:"image_id"`
	SourceImage string `json:"source_image"`
	TargetImage string `json:"target_image"`
	Tag         string `json:"tag"`
}

// MarketClusterEnvHints 汇总目标集群的存储类、节点标签、节点数、控制面 IP、Nacos 地址、工具镜像与拉取仓库提示。
type MarketClusterEnvHints struct {
	Cluster              string                `json:"cluster"`
	StorageClasses       []string              `json:"storage_classes"`
	DefaultStorageClass  string                `json:"default_storage_class"`
	NodeLabelKeys        []string              `json:"node_label_keys"`
	NodeCount            int                   `json:"node_count"`
	MasterIP             string                `json:"master_ip"`
	DetectedNacosServers []string              `json:"detected_nacos_servers"`
	ToolImages           []MarketToolImageHint `json:"tool_images"`
	PullRegistry         string                `json:"pull_registry"`
}

func (s *MarketService) enrichAppSummary(
	sum *MarketAppSummary,
	a store.MarketApp,
	cvs []store.MarketChartVersion,
	imgs []store.MarketImageArtifact,
	stackInstCount int,
	settings MarketStorageSettings,
) {
	if sum == nil {
		return
	}
	latestCV := pickLatestChartVersion(cvs)
	if latestCV != nil {
		pkgKind := strings.TrimSpace(latestCV.PackageKind)
		if cm := parseChartStoredMeta(latestCV); cm != nil {
			pkgKind = firstNonEmpty(pkgKind, strings.TrimSpace(cm.PackageKind), strings.TrimSpace(cm.PackageFormat))
		}
		if pkgKind == "" && isStackChartVersion(latestCV) {
			pkgKind = "stack"
		}
		sum.LatestPackageKind = firstNonEmpty(pkgKind, sum.AppType)
		if strings.EqualFold(sum.LatestPackageKind, "stack") {
			sum.AppType = "stack"
			if spec, serr := parseStackSpecFromChartVersion(latestCV); serr == nil && spec != nil {
				sum.StepCount = len(spec.Steps)
			}
		}
		vCount := 0
		for _, cv := range cvs {
			if cv.Version == latestCV.Version {
				vCount++
			}
		}
		if vCount == 0 && len(cvs) > 0 {
			vCount = 1
		}
		sum.VariantCount = vCount
	}
	sum.StackInstanceCount = stackInstCount

	var storageBytes int64
	for _, cv := range cvs {
		storageBytes += cv.ChartSize
	}
	seenTarSize := make(map[string]int64)
	pinnedTars, groupProtected := make(map[string]bool), make(map[string]bool)
	groupLastUsed := make(map[string]time.Time)
	isToolImg := settings.ProtectToolImages && strings.EqualFold(strings.TrimSpace(a.RuntimeType), "tool_image")
	for _, art := range imgs {
		st := firstNonEmpty(strings.ToLower(strings.TrimSpace(art.TarStatus)), "stored")
		if st == "evicted" {
			sum.EvictedImageCount++
			continue
		}
		key := firstNonEmpty(strings.TrimSpace(art.TarObjectKey), "__art__:"+art.ID)
		if art.TarSize > seenTarSize[key] {
			seenTarSize[key] = art.TarSize
		}
		if st == "pinned" {
			pinnedTars[key], groupProtected[key] = true, true
		}
		if isToolImg {
			groupProtected[key] = true
		}
		if ts := artifactClockTimestamp(art, settings.RetentionClockMode); ts.After(groupLastUsed[key]) {
			groupLastUsed[key] = ts
		}
	}
	for _, sz := range seenTarSize {
		storageBytes += sz
	}
	sum.StorageBytes = storageBytes
	sum.ImageArchiveCount = len(seenTarSize)
	sum.PinnedArchiveCount = len(pinnedTars)

	if settings.ImageRetentionDays > 0 {
		var soonest time.Time
		retention := time.Duration(settings.ImageRetentionDays) * 24 * time.Hour
		for key, lastUsed := range groupLastUsed {
			if groupProtected[key] || lastUsed.IsZero() {
				continue
			}
			if exp := lastUsed.Add(retention); soonest.IsZero() || exp.Before(soonest) {
				soonest = exp
			}
		}
		if !soonest.IsZero() {
			sum.SoonestExpireAt = soonest.UTC().Format(time.RFC3339)
		}
	}
}

func (s *MarketService) enrichImageArtifactViews(
	ctx context.Context,
	repo store.MarketRepository,
	app *store.MarketApp,
	views []MarketImageArtifactView,
	arts []store.MarketImageArtifact,
) []MarketImageArtifactView {
	if len(views) == 0 {
		return views
	}
	settings := s.GetEffectiveMarketStorageSettings(ctx)
	sharedByTar := make(map[string]int)
	groupLastUsed := make(map[string]time.Time)
	if repo != nil {
		if allArts, err := repo.ListAllImageArtifacts(ctx); err == nil {
			for _, a := range allArts {
				if k := strings.TrimSpace(a.TarObjectKey); k != "" {
					sharedByTar[k]++
					if ts := artifactClockTimestamp(a, settings.RetentionClockMode); ts.After(groupLastUsed[k]) {
						groupLastUsed[k] = ts
					}
				}
			}
		}
	}
	if app == nil && repo != nil && len(arts) > 0 && strings.TrimSpace(arts[0].AppID) != "" {
		app, _ = repo.GetApp(ctx, arts[0].AppID)
	}
	isToolImg := app != nil && settings.ProtectToolImages && strings.EqualFold(strings.TrimSpace(app.RuntimeType), "tool_image")
	artByID := make(map[string]store.MarketImageArtifact, len(arts))
	for _, a := range arts {
		artByID[a.ID] = a
		if k := strings.TrimSpace(a.TarObjectKey); k != "" {
			if sharedByTar[k] == 0 {
				sharedByTar[k] = 1
			}
			if ts := artifactClockTimestamp(a, settings.RetentionClockMode); ts.After(groupLastUsed[k]) {
				groupLastUsed[k] = ts
			}
		}
	}
	for i := range views {
		k := strings.TrimSpace(views[i].TarObjectKey)
		if k != "" {
			views[i].SharedCount = sharedByTar[k]
		} else {
			views[i].SharedCount = 1
		}
		st := firstNonEmpty(strings.ToLower(strings.TrimSpace(views[i].TarStatus)), "stored")
		if st == "stored" && settings.ImageRetentionDays > 0 && !isToolImg {
			var base time.Time
			if k != "" {
				base = groupLastUsed[k]
			}
			if base.IsZero() {
				if a, ok := artByID[views[i].ID]; ok {
					base = artifactClockTimestamp(a, settings.RetentionClockMode)
				}
			}
			if !base.IsZero() {
				views[i].ExpiresAt = base.Add(time.Duration(settings.ImageRetentionDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
			}
		}
	}
	return views
}
