package service

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	grafanaCacheDomain      = "grafana"
	grafanaCacheMaxBytes    = 512 * 1024
	grafanaPanelMinTTL      = 15 * time.Second
	grafanaPanelMaxTTL      = 60 * time.Second
	grafanaVarValuesTTL     = 2 * time.Minute
	grafanaVarAlignBucket   = 2 * time.Minute
)

type grafanaNoCacheCtxKey struct{}

// WithGrafanaNoCache 返回携带强刷标记的上下文，供 Grafana 大盘编译与面板/变量缓存透传。
func WithGrafanaNoCache(ctx context.Context, noCache bool) context.Context {
	if !noCache {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, grafanaNoCacheCtxKey{}, true)
}

func isGrafanaNoCache(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(grafanaNoCacheCtxKey{}).(bool)
	return ok && v
}

func clampGrafanaPanelTTL(stepSec int64) time.Duration {
	d := time.Duration(stepSec) * time.Second
	if d < grafanaPanelMinTTL {
		return grafanaPanelMinTTL
	}
	if d > grafanaPanelMaxTTL {
		return grafanaPanelMaxTTL
	}
	return d
}

func alignGrafanaWindowToBucket(startSec, endSec int64, bucket time.Duration) (int64, int64) {
	if bucket <= 0 {
		return startSec, endSec
	}
	bucketSec := int64(bucket.Seconds())
	if bucketSec <= 0 {
		return startSec, endSec
	}
	alignedEnd := AlignTimeWindowEnd(time.Unix(endSec, 0).UTC(), bucket).Unix()
	alignedStart := AlignTimeWindowEnd(time.Unix(startSec, 0).UTC(), bucket).Unix()
	if alignedStart >= alignedEnd {
		if alignedEnd > bucketSec {
			alignedStart = alignedEnd - bucketSec
		} else {
			return startSec, endSec
		}
	}
	return alignedStart, alignedEnd
}

func extractGrafanaDashVersion(rawBody []byte, schemaVersion int) string {
	var env struct {
		Meta struct {
			Version int64 `json:"version"`
		} `json:"meta"`
		Dashboard struct {
			Version int64 `json:"version"`
		} `json:"dashboard"`
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal(rawBody, &env)
	ver := env.Dashboard.Version
	if ver <= 0 {
		ver = env.Version
	}
	if ver <= 0 {
		ver = env.Meta.Version
	}
	sum := sha1.Sum(rawBody)
	shortHash := hex.EncodeToString(sum[:6])
	return fmt.Sprintf("v%d-s%d-%s", ver, schemaVersion, shortHash)
}

func canonicalizeGrafanaVarsHash(vars map[string][]string) string {
	if len(vars) == 0 {
		return HashQueryParts()
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys)*3)
	for _, k := range keys {
		vals := vars[k]
		parts = append(parts, k, strconv.Itoa(len(vals)))
		parts = append(parts, vals...)
	}
	return HashQueryParts(parts...)
}

func extractGrafanaVarDepsHash(cv compiledVariable, effectiveVars map[string][]string) string {
	sources := []string{
		cv.RawQuery,
		cv.Metric,
		cv.LabelName,
		cv.Stream,
		cv.Field,
	}
	depSet := make(map[string]struct{})
	if rawVar := strings.TrimSpace(cv.Datasource.RawVar); rawVar != "" && !strings.HasPrefix(rawVar, "__") && rawVar != cv.Normalized.Name {
		depSet[rawVar] = struct{}{}
	}
	for _, src := range sources {
		if src == "" || (!strings.Contains(src, "$") && !strings.Contains(src, "[[")) {
			continue
		}
		matches := grafanaInterpolationRegex.FindAllStringSubmatch(src, -1)
		for _, m := range matches {
			var name string
			switch {
			case m[1] != "":
				name = m[1]
			case m[3] != "":
				name = m[3]
			case m[5] != "":
				name = m[5]
			}
			if name == "" || strings.HasPrefix(name, "__") || name == cv.Normalized.Name {
				continue
			}
			depSet[name] = struct{}{}
		}
	}
	if len(depSet) == 0 {
		return HashQueryParts()
	}
	depNames := make([]string, 0, len(depSet))
	for name := range depSet {
		depNames = append(depNames, name)
	}
	sort.Strings(depNames)

	parts := make([]string, 0, len(depNames)*3)
	for _, name := range depNames {
		vals := effectiveVars[name]
		parts = append(parts, name, strconv.Itoa(len(vals)))
		parts = append(parts, vals...)
	}
	return HashQueryParts(parts...)
}

// GetDashboardWithOptions 获取归一化大盘，支持 nocache=1 跳过本地编译缓存强刷。
func (s *GrafanaQueryService) GetDashboardWithOptions(ctx context.Context, clusterName, uid string, noCache bool) (*NormalizedDashboard, error) {
	if noCache {
		ctx = WithGrafanaNoCache(ctx, true)
	}
	return s.GetDashboard(ctx, clusterName, uid)
}

// ResolveVarValuesWithOptions 求值大盘模板变量候选列表，并按 (cluster, uid, varName, deps) 接入共享 Valkey 缓存。
func (s *GrafanaQueryService) ResolveVarValuesWithOptions(
	ctx context.Context,
	clusterName string,
	uid string,
	varName string,
	startSec int64,
	endSec int64,
	runtimeVars map[string][]string,
	noCache bool,
) (*GrafanaVarValuesResult, error) {
	if noCache {
		ctx = WithGrafanaNoCache(ctx, true)
	} else if isGrafanaNoCache(ctx) {
		noCache = true
	}

	varName = strings.TrimSpace(varName)
	if varName == "" {
		return nil, fmt.Errorf("var 参数不能为空")
	}

	backend, compiled, dashVersion, err := s.getCompiledDashboard(ctx, clusterName, uid)
	if err != nil {
		return nil, err
	}

	cv, ok := compiled.Variables[varName]
	if !ok {
		return &GrafanaVarValuesResult{
			Name:    varName,
			Options: []GrafanaVarOption{},
		}, nil
	}

	startSec, endSec, stepSec := normalizeQueryTimeWindow(s.now(), startSec, endSec, 0)
	effectiveVars := buildEffectiveVars(compiled, runtimeVars)

	// 静态与本地数据源枚举变量无需远程查询，直接返回
	if localRes, handled := resolveLocalGrafanaVarValues(varName, cv, backend); handled {
		return localRes, nil
	}

	ds, dsType, found := resolveClusterDatasource(cv.Datasource, backend.Datasources, compiled.Variables, effectiveVars)
	if !found || ds.UID == "" {
		opts := cv.Normalized.Options
		if opts == nil {
			opts = []GrafanaVarOption{}
		}
		return &GrafanaVarValuesResult{
			Name:    varName,
			Options: opts,
		}, nil
	}

	alignedStart, alignedEnd := alignGrafanaWindowToBucket(startSec, endSec, grafanaVarAlignBucket)
	normCluster := s.resolver.normalizeCluster(clusterName)
	depsHash := extractGrafanaVarDepsHash(cv, effectiveVars)
	cleanUID := compiled.Normalized.UID
	if cleanUID == "" {
		cleanUID = strings.TrimSpace(uid)
	}

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain: grafanaCacheDomain,
		Name:   "var_values",
		KeyParts: []string{
			normCluster,
			cleanUID,
			dashVersion,
			varName,
			ds.UID,
			dsType,
			strconv.FormatInt(alignedStart, 10),
			strconv.FormatInt(alignedEnd, 10),
			depsHash,
		},
		TTL:      grafanaVarValuesTTL,
		NoCache:  noCache,
		MaxBytes: grafanaCacheMaxBytes,
	}, func(cctx context.Context) (*GrafanaVarValuesResult, error) {
		return s.resolveRemoteGrafanaVarValues(cctx, clusterName, ds, dsType, cv, compiled, effectiveVars, alignedStart, alignedEnd, stepSec)
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &GrafanaVarValuesResult{Name: varName, Options: []GrafanaVarOption{}}, nil
	}
	if res.Options == nil {
		res.Options = []GrafanaVarOption{}
	}
	return res, nil
}

// QueryPanelWithOptions 执行面板查询并按 (cluster, uid, dashVersion, panelID, alignedStart, alignedEnd, stepSec, sha1(effectiveVars)) 共享缓存。
func (s *GrafanaQueryService) QueryPanelWithOptions(
	ctx context.Context,
	clusterName string,
	uid string,
	panelID int64,
	startSec int64,
	endSec int64,
	stepSec int64,
	runtimeVars map[string][]string,
	noCache bool,
) (*GrafanaPanelQueryResult, error) {
	if noCache {
		ctx = WithGrafanaNoCache(ctx, true)
	} else if isGrafanaNoCache(ctx) {
		noCache = true
	}

	backend, compiled, dashVersion, err := s.getCompiledDashboard(ctx, clusterName, uid)
	if err != nil {
		return nil, err
	}

	cp, exists := compiled.Panels[panelID]
	if !exists {
		return nil, fmt.Errorf("监控大盘 %s 中不存在 panel_id=%d", uid, panelID)
	}

	emptyRes := &GrafanaPanelQueryResult{
		PanelID:           panelID,
		Kind:              cp.Normalized.Type,
		Series:            []GrafanaSeries{},
		Table:             GrafanaTableData{Columns: []string{}, Rows: [][]any{}},
		Logs:              []GrafanaLogEntry{},
		UnsupportedReason: cp.Normalized.UnsupportedReason,
		Warnings:          []string{},
	}

	if cp.Normalized.Type == "text" || cp.Normalized.Type == "unsupported" {
		return emptyRes, nil
	}

	activeTargets := make([]compiledTarget, 0, len(cp.Targets))
	for _, t := range cp.Targets {
		if t.Hide || strings.TrimSpace(t.Expr) == "" {
			continue
		}
		activeTargets = append(activeTargets, t)
	}
	if len(activeTargets) == 0 {
		return emptyRes, nil
	}

	startSec, endSec, stepSec = normalizeQueryTimeWindow(s.now(), startSec, endSec, stepSec)
	alignedStart, alignedEnd := alignGrafanaWindowToBucket(startSec, endSec, time.Duration(stepSec)*time.Second)
	effectiveVars := buildEffectiveVars(compiled, runtimeVars)
	varsHash := canonicalizeGrafanaVarsHash(effectiveVars)
	normCluster := s.resolver.normalizeCluster(clusterName)
	cleanUID := compiled.Normalized.UID
	if cleanUID == "" {
		cleanUID = strings.TrimSpace(uid)
	}

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain: grafanaCacheDomain,
		Name:   "panel",
		KeyParts: []string{
			normCluster,
			cleanUID,
			dashVersion,
			strconv.FormatInt(panelID, 10),
			strconv.FormatInt(alignedStart, 10),
			strconv.FormatInt(alignedEnd, 10),
			strconv.FormatInt(stepSec, 10),
			varsHash,
		},
		TTL:      clampGrafanaPanelTTL(stepSec),
		NoCache:  noCache,
		MaxBytes: grafanaCacheMaxBytes,
	}, func(cctx context.Context) (*GrafanaPanelQueryResult, error) {
		return s.executePanelTargets(cctx, clusterName, backend, compiled, cp, panelID, activeTargets, effectiveVars, alignedStart, alignedEnd, stepSec)
	})
	if err != nil {
		return nil, err
	}
	return ensureGrafanaPanelNonNil(res, panelID, cp.Normalized.Type, cp.Normalized.UnsupportedReason), nil
}

func ensureGrafanaPanelNonNil(in *GrafanaPanelQueryResult, panelID int64, kind, unsupportedReason string) *GrafanaPanelQueryResult {
	if in == nil {
		return &GrafanaPanelQueryResult{
			PanelID:           panelID,
			Kind:              kind,
			Series:            []GrafanaSeries{},
			Table:             GrafanaTableData{Columns: []string{}, Rows: [][]any{}},
			Logs:              []GrafanaLogEntry{},
			UnsupportedReason: unsupportedReason,
			Warnings:          []string{},
		}
	}
	if in.Series == nil {
		in.Series = []GrafanaSeries{}
	}
	if in.Table.Columns == nil {
		in.Table.Columns = []string{}
	}
	if in.Table.Rows == nil {
		in.Table.Rows = [][]any{}
	}
	if in.Logs == nil {
		in.Logs = []GrafanaLogEntry{}
	}
	if in.Warnings == nil {
		in.Warnings = []string{}
	}
	return in
}
