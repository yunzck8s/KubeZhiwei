package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func scanChartVersion(s rowScanner) (*MarketChartVersion, error) {
	var cv MarketChartVersion
	var metaRaw, imagesRaw, stackSpecRaw string
	if err := s.Scan(&cv.ID, &cv.AppID, &cv.Version, &cv.Variant, &cv.AppVersion, &cv.Description, &cv.Digest, &cv.ChartObjectKey, &cv.ChartSize, &cv.ValuesYAML, &cv.ValuesSchemaJSON, &cv.ReadmeMD, &metaRaw, &imagesRaw, &cv.UploadBundleID, &cv.PackageKind, &stackSpecRaw, &cv.StackAssetsKey, &cv.Status, &cv.CreatedBy, &cv.CreatedAt, &cv.UpdatedAt); err != nil {
		return nil, wrapDBError(err)
	}
	cv.Variant = defaultString(cv.Variant, "default")
	cv.PackageKind = defaultString(cv.PackageKind, "helm")
	cv.ChartMeta = defaultJSONObject(json.RawMessage(metaRaw))
	cv.StackSpec = defaultJSONObject(json.RawMessage(stackSpecRaw))
	if err := decodeJSONStringSlice(imagesRaw, "images_json", &cv.Images); err != nil {
		return nil, err
	}
	return &cv, nil
}

// UpsertChartVersion 创建或更新 Chart 版本记录（按 variant 默认值规范化为 default）
func (r *PostgresMarketRepo) UpsertChartVersion(ctx context.Context, cv *MarketChartVersion) error {
	if cv == nil || strings.TrimSpace(cv.AppID) == "" || strings.TrimSpace(cv.Version) == "" {
		return fmt.Errorf("%w: app_id and version are required", ErrValidation)
	}
	initMarketIDAndTimes(&cv.ID, "mcv", &cv.CreatedAt, &cv.UpdatedAt)
	cv.Variant = defaultString(cv.Variant, "default")
	cv.PackageKind = defaultString(cv.PackageKind, "helm")
	cv.Status = defaultString(cv.Status, "ready")
	cv.ChartMeta = defaultJSONObject(cv.ChartMeta)
	cv.StackSpec = defaultJSONObject(cv.StackSpec)
	if cv.Images == nil {
		cv.Images = []string{}
	}
	imagesBytes, err := json.Marshal(cv.Images)
	if err != nil {
		return fmt.Errorf("%w: invalid images list: %v", ErrValidation, err)
	}
	return r.execMarket(ctx, false,
		`INSERT INTO market_chart_versions (`+colsChartVersions+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)
		 ON CONFLICT (id) DO UPDATE SET variant=EXCLUDED.variant, app_version=EXCLUDED.app_version, description=EXCLUDED.description, digest=EXCLUDED.digest, chart_object_key=EXCLUDED.chart_object_key, chart_size=EXCLUDED.chart_size, values_yaml=EXCLUDED.values_yaml, values_schema_json=EXCLUDED.values_schema_json, readme_md=EXCLUDED.readme_md, chart_meta_json=EXCLUDED.chart_meta_json, images_json=EXCLUDED.images_json, upload_bundle_id=EXCLUDED.upload_bundle_id, package_kind=EXCLUDED.package_kind, stack_spec_json=EXCLUDED.stack_spec_json, stack_assets_key=EXCLUDED.stack_assets_key, status=EXCLUDED.status, updated_at=EXCLUDED.updated_at`,
		cv.ID, strings.TrimSpace(cv.AppID), strings.TrimSpace(cv.Version), cv.Variant, strings.TrimSpace(cv.AppVersion), cv.Description, strings.TrimSpace(cv.Digest), strings.TrimSpace(cv.ChartObjectKey), cv.ChartSize, cv.ValuesYAML, cv.ValuesSchemaJSON, cv.ReadmeMD, string(cv.ChartMeta), string(imagesBytes), strings.TrimSpace(cv.UploadBundleID), cv.PackageKind, string(cv.StackSpec), strings.TrimSpace(cv.StackAssetsKey), cv.Status, strings.TrimSpace(cv.CreatedBy), cv.CreatedAt.UTC(), cv.UpdatedAt.UTC(),
	)
}

// GetChartVersionByAppAndVersion 向后兼容查询应用指定 Chart 版本（优先返回 default 变体）
func (r *PostgresMarketRepo) GetChartVersionByAppAndVersion(ctx context.Context, appID, version string) (*MarketChartVersion, error) {
	return queryMarketOne(
		ctx,
		r,
		"SELECT "+colsChartVersions+" FROM market_chart_versions WHERE app_id = $1 AND version = $2 ORDER BY CASE WHEN variant = 'default' THEN 0 ELSE 1 END, variant ASC LIMIT 1",
		[]any{strings.TrimSpace(appID), strings.TrimSpace(version)},
		scanChartVersion,
	)
}

// GetChartVersionByAppVersionVariant 按应用 ID、Chart 版本号与变体（空值回落 default）精确查询 Chart 版本记录
func (r *PostgresMarketRepo) GetChartVersionByAppVersionVariant(ctx context.Context, appID, version, variant string) (*MarketChartVersion, error) {
	v := defaultString(variant, "default")
	return queryMarketOne(
		ctx,
		r,
		"SELECT "+colsChartVersions+" FROM market_chart_versions WHERE app_id = $1 AND version = $2 AND variant = $3",
		[]any{strings.TrimSpace(appID), strings.TrimSpace(version), v},
		scanChartVersion,
	)
}

// ListChartVersionsByAppAndVersion 按应用 ID 与 Chart 版本号列出全部变体记录（default 变体优先，其余按变体名升序）
func (r *PostgresMarketRepo) ListChartVersionsByAppAndVersion(ctx context.Context, appID, version string) ([]MarketChartVersion, error) {
	return queryMarketList(
		ctx,
		r,
		"SELECT "+colsChartVersions+" FROM market_chart_versions WHERE app_id = $1 AND version = $2 ORDER BY CASE WHEN variant = 'default' THEN 0 ELSE 1 END, variant ASC, id ASC",
		[]any{strings.TrimSpace(appID), strings.TrimSpace(version)},
		scanChartVersion,
	)
}
