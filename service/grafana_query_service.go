package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultCompiledDashboardTTL = 1 * time.Minute
	defaultPanelLogLimit        = 200
	maxPanelLogLimit            = 500
)

// GrafanaVarValuesResult GET /api/k8s/grafana/var-values 响应载荷
type GrafanaVarValuesResult struct {
	Name    string             `json:"name"`
	Options []GrafanaVarOption `json:"options"`
}

// GrafanaSeriesStats 单条序列预聚合统计值
type GrafanaSeriesStats struct {
	Min         *float64 `json:"min"`
	Max         *float64 `json:"max"`
	Mean        *float64 `json:"mean"`
	Last        *float64 `json:"last"`
	LastNotNull *float64 `json:"lastNotNull"`
	Sum         *float64 `json:"sum"`
}

// GrafanaSeries 单条时序/即时数值序列
type GrafanaSeries struct {
	Name      string             `json:"name"`
	RefID     string             `json:"refId"`
	Labels    map[string]string  `json:"labels"`
	Points    [][2]any           `json:"points"`
	Stats     GrafanaSeriesStats `json:"stats"`
	TextValue string             `json:"textValue"`
}

// GrafanaTableData 表格面板归一化数据帧
type GrafanaTableData struct {
	Columns      []string `json:"columns"`
	ColumnRefIDs []string `json:"columnRefIds,omitempty"`
	Rows         [][]any  `json:"rows"`
}

// GrafanaLogEntry 日志面板单行条目
type GrafanaLogEntry struct {
	Timestamp string            `json:"timestamp"`
	Line      string            `json:"line"`
	Level     string            `json:"level,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// GrafanaPanelQueryResult GET /api/k8s/grafana/panel-query 响应载荷
type GrafanaPanelQueryResult struct {
	PanelID           int64             `json:"panelId"`
	Kind              string            `json:"kind"`
	Series            []GrafanaSeries   `json:"series"`
	Table             GrafanaTableData  `json:"table"`
	Logs              []GrafanaLogEntry `json:"logs"`
	UnsupportedReason string            `json:"unsupportedReason"`
	Warnings          []string          `json:"warnings"`
}

type compiledDashboardCacheEntry struct {
	compiled    *compiledDashboard
	dashVersion string
	expiresAt   time.Time
}

// GrafanaQueryService 负责多集群 Grafana 状态探测、目录聚合、Dashboard 归一化、变量求值与单面板代理查询。
// 所有数据源代理请求强制走 /api/datasources/proxy/uid/<uid>/...（兼容 Grafana 9.4.7 / 11.1.5 / 13.0.1）。
type GrafanaQueryService struct {
	resolver *GrafanaBackendResolver
	dashTTL  time.Duration
	now      func() time.Time

	mu        sync.RWMutex
	dashCache map[string]compiledDashboardCacheEntry
}

// NewGrafanaQueryService 创建 Grafana 查询与归一化服务
func NewGrafanaQueryService(resolver *GrafanaBackendResolver) *GrafanaQueryService {
	if resolver == nil {
		resolver = GetGrafanaBackendResolver()
	}
	return &GrafanaQueryService{
		resolver:  resolver,
		dashTTL:   defaultCompiledDashboardTTL,
		now:       time.Now,
		dashCache: make(map[string]compiledDashboardCacheEntry),
	}
}

var (
	grafanaSvcMu sync.RWMutex
	GrafanaSvc   *GrafanaQueryService
)

// InitGrafanaService 初始化全局 Grafana 后端自动识别器与查询服务
func InitGrafanaService(cfg *config.GrafanaConfig) *GrafanaQueryService {
	resolver := InitGrafanaBackendResolver(cfg)
	svc := NewGrafanaQueryService(resolver)
	grafanaSvcMu.Lock()
	GrafanaSvc = svc
	grafanaSvcMu.Unlock()
	return svc
}

// GetGrafanaService 获取全局 Grafana 查询服务（懒初始化兜底）
func GetGrafanaService() *GrafanaQueryService {
	grafanaSvcMu.RLock()
	svc := GrafanaSvc
	grafanaSvcMu.RUnlock()
	if svc != nil {
		return svc
	}
	var cfg *config.GrafanaConfig
	if wh := config.GetWebhookConfig(); wh != nil {
		cfg = &wh.Grafana
	}
	return InitGrafanaService(cfg)
}

// GetStatus 获取指定集群 Grafana 连接健康态与数据源摘要（未安装或不可达时返回 connected=false 而非报错）
func (s *GrafanaQueryService) GetStatus(ctx context.Context, clusterName string) *GrafanaStatus {
	backend, err := s.resolver.ResolveForCluster(ctx, clusterName)
	if err != nil {
		return &GrafanaStatus{
			Connected:   false,
			Datasources: []GrafanaDatasourceSummary{},
			Error:       err.Error(),
		}
	}

	dashCount := 0
	q := url.Values{
		"type":  {"dash-db"},
		"limit": {"5000"},
	}
	if _, body, status, sErr := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, "/api/search", q, nil, ""); sErr == nil && status == http.StatusOK {
		var items []struct {
			UID string `json:"uid"`
		}
		if json.Unmarshal(body, &items) == nil {
			dashCount = len(items)
		}
	}

	return &GrafanaStatus{
		Connected:      true,
		BackendType:    string(backend.BackendType),
		Version:        backend.Version,
		Service:        backend.Service,
		Detection:      backend.Detection,
		ExternalURL:    backend.ExternalURL,
		DashboardCount: dashCount,
		Datasources:    backend.DatasourceSummaries(),
		Error:          "",
	}
}

// GetCatalog 获取指定集群的文件夹与监控大盘目录列表
func (s *GrafanaQueryService) GetCatalog(ctx context.Context, clusterName string) (*GrafanaCatalog, error) {
	q := url.Values{"limit": {"5000"}}
	backend, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, "/api/search", q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("查询 Grafana 大盘目录失败: HTTP %d", status)
	}
	return NormalizeGrafanaCatalog(body, string(backend.BackendType), backend.Version, backend.ExternalURL)
}

// GetDashboard 按 UID 获取跨版本归一化后的大盘模型
func (s *GrafanaQueryService) GetDashboard(ctx context.Context, clusterName, uid string) (*NormalizedDashboard, error) {
	_, compiled, _, err := s.getCompiledDashboard(ctx, clusterName, uid)
	if err != nil {
		return nil, err
	}
	return &compiled.Normalized, nil
}

func validateSafeGrafanaUID(uid string) (string, error) {
	u := strings.TrimSpace(uid)
	if u == "" {
		return "", fmt.Errorf("uid 不能为空")
	}
	if strings.Contains(u, "/") || strings.Contains(u, "\\") || strings.Contains(u, "..") {
		return "", fmt.Errorf("非法的 uid 参数: %q", uid)
	}
	return u, nil
}

func (s *GrafanaQueryService) getCompiledDashboard(
	ctx context.Context,
	clusterName string,
	uid string,
) (*ResolvedGrafanaBackend, *compiledDashboard, string, error) {
	cleanUID, err := validateSafeGrafanaUID(uid)
	if err != nil {
		return nil, nil, "", err
	}
	backend, err := s.resolver.ResolveForCluster(ctx, clusterName)
	if err != nil {
		return nil, nil, "", err
	}

	normCluster := s.resolver.normalizeCluster(clusterName)
	cacheKey := fmt.Sprintf("%s|%s|%s|%s", normCluster, cleanUID, backend.BaseURL, backend.ExternalURL)
	now := s.now()

	if !isGrafanaNoCache(ctx) {
		s.mu.RLock()
		if entry, ok := s.dashCache[cacheKey]; ok && now.Before(entry.expiresAt) {
			s.mu.RUnlock()
			return backend, entry.compiled, entry.dashVersion, nil
		}
		s.mu.RUnlock()
	}

	apiPath := "/api/dashboards/uid/" + url.PathEscape(cleanUID)
	backend, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, apiPath, nil, nil, "")
	if err != nil {
		return nil, nil, "", err
	}
	if status == http.StatusNotFound {
		return nil, nil, "", fmt.Errorf("未找到监控大盘 uid=%s", cleanUID)
	}
	if status != http.StatusOK {
		return nil, nil, "", fmt.Errorf("获取监控大盘 %s 失败: HTTP %d", cleanUID, status)
	}

	compiled, err := CompileGrafanaDashboard(body, backend.Datasources, backend.ExternalURL)
	if err != nil {
		return nil, nil, "", err
	}
	dashVersion := extractGrafanaDashVersion(body, compiled.Normalized.SchemaVersion)

	s.mu.Lock()
	s.dashCache[cacheKey] = compiledDashboardCacheEntry{
		compiled:    compiled,
		dashVersion: dashVersion,
		expiresAt:   s.now().Add(s.dashTTL),
	}
	s.mu.Unlock()

	return backend, compiled, dashVersion, nil
}

// ==================== 模板变量求值（GET /api/k8s/grafana/var-values） ====================

// ResolveVarValues 求值指定大盘内单个模板变量的下拉候选列表
func (s *GrafanaQueryService) ResolveVarValues(
	ctx context.Context,
	clusterName string,
	uid string,
	varName string,
	startSec int64,
	endSec int64,
	runtimeVars map[string][]string,
) (*GrafanaVarValuesResult, error) {
	return s.ResolveVarValuesWithOptions(ctx, clusterName, uid, varName, startSec, endSec, runtimeVars, false)
}

func resolveLocalGrafanaVarValues(varName string, cv compiledVariable, backend *ResolvedGrafanaBackend) (*GrafanaVarValuesResult, bool) {
	switch cv.Normalized.Type {
	case "constant", "custom", "interval", "textbox":
		opts := cv.Normalized.Options
		if cv.Normalized.IncludeAll {
			opts = ensureAllOptionFirst(opts)
		}
		return &GrafanaVarValuesResult{Name: varName, Options: opts}, true

	case "datasource":
		var reFilter *regexp.Regexp
		if strings.TrimSpace(cv.Regex) != "" {
			reFilter, _ = compileGrafanaRegex(cv.Regex)
		}
		opts := buildDatasourceVarOptions(backend.Datasources, normalizeDatasourcePluginType(cv.RawQuery), reFilter)
		if cv.Normalized.IncludeAll {
			opts = ensureAllOptionFirst(opts)
		}
		return &GrafanaVarValuesResult{Name: varName, Options: opts}, true
	}
	return nil, false
}

func (s *GrafanaQueryService) resolveRemoteGrafanaVarValues(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	dsType string,
	cv compiledVariable,
	compiled *compiledDashboard,
	effectiveVars map[string][]string,
	startSec, endSec, stepSec int64,
) (*GrafanaVarValuesResult, error) {
	var (
		rawCandidates []GrafanaVarOption
		err           error
	)
	switch {
	case isPrometheusCompatibleType(dsType):
		rawCandidates, err = s.queryPrometheusVarValues(ctx, clusterName, ds, cv, compiled, effectiveVars, startSec, endSec, stepSec)
	case dsType == "victoriametrics-logs-datasource":
		rawCandidates, err = s.queryVictoriaLogsVarValues(ctx, clusterName, ds, cv, compiled, effectiveVars, startSec, endSec, stepSec)
	case dsType == "loki":
		rawCandidates, err = s.queryLokiVarValues(ctx, clusterName, ds, cv, compiled, effectiveVars, startSec, endSec, stepSec)
	default:
		rawCandidates = cv.Normalized.Options
	}
	if err != nil {
		return nil, err
	}

	filtered := filterAndSortVarOptions(rawCandidates, cv.Regex, cv.Sort)
	if cv.Normalized.IncludeAll {
		filtered = ensureAllOptionFirst(filtered)
	}
	return &GrafanaVarValuesResult{
		Name:    cv.Normalized.Name,
		Options: filtered,
	}, nil
}

func (s *GrafanaQueryService) queryPrometheusVarValues(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cv compiledVariable,
	compiled *compiledDashboard,
	effectiveVars map[string][]string,
	startSec, endSec, stepSec int64,
) ([]GrafanaVarOption, error) {
	rawQ := InterpolateGrafanaExpr(cv.RawQuery, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	metricSel := InterpolateGrafanaExpr(cv.Metric, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	labelName := InterpolateGrafanaExpr(cv.LabelName, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	apiBase := prometheusAPIPrefix(ds)

	// 1. 结构化 qryType 优先识别
	if cv.QryType == 0 || strings.EqualFold(strings.TrimSpace(rawQ), "label_names()") {
		vals, err := s.fetchPromStringArray(ctx, clusterName, ds, apiBase+"/labels", url.Values{
			"start": {strconv.FormatInt(startSec, 10)},
			"end":   {strconv.FormatInt(endSec, 10)},
		})
		if err != nil {
			return nil, err
		}
		return stringsToVarOptions(vals), nil
	}

	if cv.QryType == 1 && labelName != "" {
		vals, err := s.fetchPromLabelValues(ctx, clusterName, ds, apiBase, metricSel, labelName, startSec, endSec)
		if err != nil {
			return nil, err
		}
		return stringsToVarOptions(vals), nil
	}

	if cv.QryType == 2 && metricSel != "" {
		return s.fetchPromMetricsByPattern(ctx, clusterName, ds, apiBase, metricSel, startSec, endSec)
	}

	if cv.QryType == 5 && rawQ != "" {
		return s.fetchPromSeriesStrings(ctx, clusterName, ds, apiBase, rawQ, startSec, endSec)
	}

	// 2. 经典函数字符串语法: label_values(...) / metrics(...) / query_result(...)
	trimmed := strings.TrimSpace(rawQ)
	if inner, ok := unwrapFuncCall(trimmed, "label_values"); ok {
		mSel, lbl := parseLabelValuesArgs(inner)
		vals, err := s.fetchPromLabelValues(ctx, clusterName, ds, apiBase, mSel, lbl, startSec, endSec)
		if err != nil {
			return nil, err
		}
		return stringsToVarOptions(vals), nil
	}

	if inner, ok := unwrapFuncCall(trimmed, "label_names"); ok {
		q := url.Values{
			"start": {strconv.FormatInt(startSec, 10)},
			"end":   {strconv.FormatInt(endSec, 10)},
		}
		if strings.TrimSpace(inner) != "" {
			q.Set("match[]", strings.TrimSpace(inner))
		}
		vals, err := s.fetchPromStringArray(ctx, clusterName, ds, apiBase+"/labels", q)
		if err != nil {
			return nil, err
		}
		return stringsToVarOptions(vals), nil
	}

	if inner, ok := unwrapFuncCall(trimmed, "metrics"); ok {
		return s.fetchPromMetricsByPattern(ctx, clusterName, ds, apiBase, inner, startSec, endSec)
	}

	if inner, ok := unwrapFuncCall(trimmed, "query_result"); ok {
		return s.fetchPromQueryResultOptions(ctx, clusterName, ds, apiBase, inner, endSec)
	}

	if trimmed != "" {
		return s.fetchPromQueryResultOptions(ctx, clusterName, ds, apiBase, trimmed, endSec)
	}

	return []GrafanaVarOption{}, nil
}

func (s *GrafanaQueryService) fetchPromLabelValues(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	apiBase string,
	metricSelector string,
	labelName string,
	startSec, endSec int64,
) ([]string, error) {
	labelName = strings.TrimSpace(labelName)
	metricSelector = strings.TrimSpace(metricSelector)
	if labelName == "" {
		return []string{}, nil
	}

	q := url.Values{
		"start": {strconv.FormatInt(startSec, 10)},
		"end":   {strconv.FormatInt(endSec, 10)},
	}
	if metricSelector != "" {
		q.Add("match[]", metricSelector)
	}

	subpath := fmt.Sprintf("%s/label/%s/values", apiBase, url.PathEscape(labelName))
	vals, err := s.fetchPromStringArray(ctx, clusterName, ds, subpath, q)
	if err == nil && (len(vals) > 0 || metricSelector == "") {
		return vals, nil
	}

	// 兼容旧版 Prometheus（部分老版本 /label/<name>/values 不支持复杂 match[]，回退 /series?match[]= 提取标签）
	if metricSelector != "" {
		seriesPath := buildDatasourceProxyPath(ds, apiBase+"/series")
		sq := url.Values{
			"match[]": {metricSelector},
			"start":   {strconv.FormatInt(startSec, 10)},
			"end":     {strconv.FormatInt(endSec, 10)},
		}
		_, body, status, sErr := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, seriesPath, sq, nil, "")
		if sErr == nil && status == http.StatusOK {
			var resp struct {
				Status string              `json:"status"`
				Data   []map[string]string `json:"data"`
			}
			if json.Unmarshal(body, &resp) == nil && resp.Status == "success" {
				seen := make(map[string]bool)
				out := make([]string, 0, len(resp.Data))
				for _, m := range resp.Data {
					if v := m[labelName]; v != "" && !seen[v] {
						seen[v] = true
						out = append(out, v)
					}
				}
				return out, nil
			}
		}
	}

	if err != nil {
		return nil, err
	}
	return []string{}, nil
}

func (s *GrafanaQueryService) fetchPromMetricsByPattern(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	apiBase string,
	pattern string,
	startSec, endSec int64,
) ([]GrafanaVarOption, error) {
	vals, err := s.fetchPromStringArray(ctx, clusterName, ds, apiBase+"/label/__name__/values", url.Values{
		"start": {strconv.FormatInt(startSec, 10)},
		"end":   {strconv.FormatInt(endSec, 10)},
	})
	if err != nil {
		return nil, err
	}
	re, rErr := compileGrafanaRegex(pattern)
	if rErr != nil || re == nil {
		return stringsToVarOptions(vals), nil
	}
	out := make([]GrafanaVarOption, 0, len(vals))
	for _, v := range vals {
		if re.MatchString(v) {
			out = append(out, GrafanaVarOption{Text: v, Value: v})
		}
	}
	return out, nil
}

func (s *GrafanaQueryService) fetchPromQueryResultOptions(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	apiBase string,
	promQL string,
	evalSec int64,
) ([]GrafanaVarOption, error) {
	proxyPath := buildDatasourceProxyPath(ds, apiBase+"/query")
	q := url.Values{
		"query": {promQL},
		"time":  {strconv.FormatInt(evalSec, 10)},
	}
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Prometheus query_result 请求失败: HTTP %d", status)
	}

	var resp promHTTPResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("解析 Prometheus query_result 失败: %w", err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("Prometheus query_result 错误: %s", resp.Error)
	}

	var vec []promVectorSample
	if err := json.Unmarshal(resp.Data.Result, &vec); err != nil {
		return []GrafanaVarOption{}, nil
	}
	out := make([]GrafanaVarOption, 0, len(vec))
	for _, sample := range vec {
		line := formatPromMetricWithSample(sample.Metric, sample.Value)
		if line != "" {
			out = append(out, GrafanaVarOption{Text: line, Value: line})
		}
	}
	return out, nil
}

func (s *GrafanaQueryService) fetchPromSeriesStrings(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	apiBase string,
	selector string,
	startSec, endSec int64,
) ([]GrafanaVarOption, error) {
	proxyPath := buildDatasourceProxyPath(ds, apiBase+"/series")
	q := url.Values{
		"match[]": {selector},
		"start":   {strconv.FormatInt(startSec, 10)},
		"end":     {strconv.FormatInt(endSec, 10)},
	}
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil || status != http.StatusOK {
		return []GrafanaVarOption{}, err
	}
	var resp struct {
		Status string              `json:"status"`
		Data   []map[string]string `json:"data"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return []GrafanaVarOption{}, nil
	}
	out := make([]GrafanaVarOption, 0, len(resp.Data))
	for _, m := range resp.Data {
		txt := formatPromMetricSelector(m)
		if txt != "" {
			out = append(out, GrafanaVarOption{Text: txt, Value: txt})
		}
	}
	return out, nil
}

func (s *GrafanaQueryService) fetchPromStringArray(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	subpath string,
	q url.Values,
) ([]string, error) {
	proxyPath := buildDatasourceProxyPath(ds, subpath)
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Prometheus 元数据查询 (%s) 返回 HTTP %d", subpath, status)
	}
	var resp struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
		Error  string   `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("解析 Prometheus 标签响应失败: %w", err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("Prometheus 标签查询错误: %s", resp.Error)
	}
	return resp.Data, nil
}

func (s *GrafanaQueryService) queryVictoriaLogsVarValues(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cv compiledVariable,
	compiled *compiledDashboard,
	effectiveVars map[string][]string,
	startSec, endSec, stepSec int64,
) ([]GrafanaVarOption, error) {
	rawQ := InterpolateGrafanaExpr(cv.RawQuery, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	field := InterpolateGrafanaExpr(cv.Field, compiled.Variables, effectiveVars, startSec, endSec, stepSec)

	// 兼容 label_values(query, field) 或 label_values(field) 写法
	if field == "" {
		if inner, ok := unwrapFuncCall(strings.TrimSpace(rawQ), "label_values"); ok {
			qPart, fPart := parseLabelValuesArgs(inner)
			field = fPart
			rawQ = qPart
		}
	}
	if strings.TrimSpace(rawQ) == "" {
		rawQ = "*"
	}

	q := url.Values{
		"query": {rawQ},
		"start": {strconv.FormatInt(startSec, 10)},
		"end":   {strconv.FormatInt(endSec, 10)},
	}

	subpath := "/select/logsql/field_names"
	if cv.QryType != 100 && field != "" {
		subpath = "/select/logsql/field_values"
		q.Set("field", field)
		q.Set("limit", "1000")
	}

	proxyPath := buildDatasourceProxyPath(ds, subpath)
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return []GrafanaVarOption{}, nil
	}

	var resp struct {
		Values []struct {
			Value string `json:"value"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return []GrafanaVarOption{}, nil
	}
	out := make([]GrafanaVarOption, 0, len(resp.Values))
	for _, item := range resp.Values {
		if item.Value != "" {
			out = append(out, GrafanaVarOption{Text: item.Value, Value: item.Value})
		}
	}
	return out, nil
}

func (s *GrafanaQueryService) queryLokiVarValues(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cv compiledVariable,
	compiled *compiledDashboard,
	effectiveVars map[string][]string,
	startSec, endSec, stepSec int64,
) ([]GrafanaVarOption, error) {
	rawQ := InterpolateGrafanaExpr(cv.RawQuery, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	labelName := InterpolateGrafanaExpr(cv.LabelName, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
	streamSel := InterpolateGrafanaExpr(cv.Stream, compiled.Variables, effectiveVars, startSec, endSec, stepSec)

	if labelName == "" {
		if inner, ok := unwrapFuncCall(strings.TrimSpace(rawQ), "label_values"); ok {
			st, lbl := parseLabelValuesArgs(inner)
			labelName = lbl
			if streamSel == "" {
				streamSel = st
			}
		}
	}

	q := url.Values{
		"start": {strconv.FormatInt(startSec*1e9, 10)},
		"end":   {strconv.FormatInt(endSec*1e9, 10)},
	}
	subpath := "/loki/api/v1/labels"
	if cv.QryType != 0 && labelName != "" {
		subpath = fmt.Sprintf("/loki/api/v1/label/%s/values", url.PathEscape(labelName))
		if strings.TrimSpace(streamSel) != "" {
			q.Set("query", strings.TrimSpace(streamSel))
		}
	}

	proxyPath := buildDatasourceProxyPath(ds, subpath)
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return []GrafanaVarOption{}, nil
	}

	var resp struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return []GrafanaVarOption{}, nil
	}
	return stringsToVarOptions(resp.Data), nil
}

// ==================== 单面板受控代理查询（GET /api/k8s/grafana/panel-query） ====================

// QueryPanel 按 uid + panel_id 执行变量展开与多数据源查询归一化
func (s *GrafanaQueryService) QueryPanel(
	ctx context.Context,
	clusterName string,
	uid string,
	panelID int64,
	startSec int64,
	endSec int64,
	stepSec int64,
	runtimeVars map[string][]string,
) (*GrafanaPanelQueryResult, error) {
	return s.QueryPanelWithOptions(ctx, clusterName, uid, panelID, startSec, endSec, stepSec, runtimeVars, false)
}

func (s *GrafanaQueryService) executePanelTargets(
	ctx context.Context,
	clusterName string,
	backend *ResolvedGrafanaBackend,
	compiled *compiledDashboard,
	cp compiledPanel,
	panelID int64,
	activeTargets []compiledTarget,
	effectiveVars map[string][]string,
	startSec int64,
	endSec int64,
	stepSec int64,
) (*GrafanaPanelQueryResult, error) {
	res := &GrafanaPanelQueryResult{
		PanelID:           panelID,
		Kind:              cp.Normalized.Type,
		Series:            []GrafanaSeries{},
		Table:             GrafanaTableData{Columns: []string{}, Rows: [][]any{}},
		Logs:              []GrafanaLogEntry{},
		UnsupportedReason: cp.Normalized.UnsupportedReason,
		Warnings:          []string{},
	}

	// 判断是否为多目标表格面板（例如 k8s_views_pods / Namespace (Pods) 多指标按标签外连接成宽表）
	isTableQuery := cp.Normalized.Type == "table" || allTargetsFormatTable(activeTargets)
	if isTableQuery && allTargetsPrometheus(activeTargets, backend.Datasources, compiled.Variables, effectiveVars) {
		tableData, warnings := s.executePromTableTargets(ctx, clusterName, backend, compiled, cp, activeTargets, effectiveVars, startSec, endSec, stepSec)
		res.Table = tableData
		res.Warnings = warnings
		applyGrafanaPanelTransformations(res, cp.Normalized)
		return res, nil
	}

	type targetExecOutput struct {
		series  []GrafanaSeries
		logs    []GrafanaLogEntry
		table   *GrafanaTableData
		warning string
	}
	outputs := make([]targetExecOutput, len(activeTargets))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup

	for i, target := range activeTargets {
		wg.Add(1)
		go func(idx int, t compiledTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outputs[idx] = targetExecOutput{warning: ctx.Err().Error()}
				return
			}

			ds, dsType, found := resolveClusterDatasource(t.Datasource, backend.Datasources, compiled.Variables, effectiveVars)
			if !found || ds.UID == "" {
				outputs[idx] = targetExecOutput{
					warning: fmt.Sprintf("目标 %s 未能匹配可用数据源 (%s)", t.RefID, dsType),
				}
				return
			}

			expr := InterpolateGrafanaExpr(t.Expr, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
			legendTpl := InterpolateGrafanaExpr(t.LegendFormat, compiled.Variables, effectiveVars, startSec, endSec, stepSec)

			switch {
			case isPrometheusCompatibleType(dsType):
				ser, wErr := s.executePromTarget(ctx, clusterName, ds, cp, t, expr, legendTpl, startSec, endSec, stepSec)
				if wErr != nil {
					outputs[idx] = targetExecOutput{warning: fmt.Sprintf("%s: %v", t.RefID, wErr)}
				} else {
					outputs[idx] = targetExecOutput{series: ser}
				}

			case dsType == "victoriametrics-logs-datasource":
				ser, logs, tbl, wErr := s.executeVictoriaLogsTarget(ctx, clusterName, ds, cp, t, expr, legendTpl, startSec, endSec, stepSec)
				if wErr != nil {
					outputs[idx] = targetExecOutput{warning: fmt.Sprintf("%s: %v", t.RefID, wErr)}
				} else {
					outputs[idx] = targetExecOutput{series: ser, logs: logs, table: tbl}
				}

			case dsType == "loki":
				ser, logs, wErr := s.executeLokiTarget(ctx, clusterName, ds, cp, t, expr, legendTpl, startSec, endSec, stepSec)
				if wErr != nil {
					outputs[idx] = targetExecOutput{warning: fmt.Sprintf("%s: %v", t.RefID, wErr)}
				} else {
					outputs[idx] = targetExecOutput{series: ser, logs: logs}
				}

			default:
				outputs[idx] = targetExecOutput{
					warning: fmt.Sprintf("目标 %s 的数据源类型 %s 暂不支持代理", t.RefID, dsType),
				}
			}
		}(i, target)
	}
	wg.Wait()

	var tablesToMerge []GrafanaTableData
	for _, out := range outputs {
		if len(out.series) > 0 {
			res.Series = append(res.Series, out.series...)
		}
		if len(out.logs) > 0 {
			res.Logs = append(res.Logs, out.logs...)
		}
		if out.table != nil && len(out.table.Columns) > 0 {
			tablesToMerge = append(tablesToMerge, *out.table)
		}
		if out.warning != "" {
			res.Warnings = append(res.Warnings, out.warning)
		}
	}
	if len(tablesToMerge) > 0 {
		res.Table = applyGrafanaTableMerge(tablesToMerge, cp.Normalized)
	}

	if isTableQuery && len(res.Table.Columns) == 0 {
		if len(res.Series) > 0 {
			res.Table = seriesSliceToTableData(res.Series)
		} else if len(res.Logs) > 0 {
			res.Table = logEntriesToTableData(res.Logs)
		}
	}
	applyGrafanaPanelTransformations(res, cp.Normalized)

	if len(res.Logs) > 1 {
		sort.SliceStable(res.Logs, func(i, j int) bool {
			return res.Logs[i].Timestamp > res.Logs[j].Timestamp
		})
		if len(res.Logs) > maxPanelLogLimit {
			res.Logs = res.Logs[:maxPanelLogLimit]
		}
	}

	return res, nil
}

// ==================== Prometheus / VictoriaMetrics 执行引擎 ====================

type promHTTPResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	} `json:"data"`
}

type promVectorSample struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

type promMatrixSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

func (s *GrafanaQueryService) executePromTarget(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cp compiledPanel,
	t compiledTarget,
	expr string,
	legendTpl string,
	startSec, endSec, stepSec int64,
) ([]GrafanaSeries, error) {
	apiBase := prometheusAPIPrefix(ds)

	useInstant := false
	if t.Instant && !t.Range {
		useInstant = true
	} else if t.InstantSet && t.Instant {
		switch cp.Normalized.Type {
		case "stat", "gauge", "bargauge", "piechart", "barchart":
			if !cp.Normalized.Sparkline {
				useInstant = true
			}
		}
	}

	if useInstant {
		proxyPath := buildDatasourceProxyPath(ds, apiBase+"/query")
		q := url.Values{
			"query": {expr},
			"time":  {strconv.FormatInt(endSec, 10)},
		}
		_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d: %s", status, truncateErrBody(body))
		}
		return parsePromQueryResponse(body, cp, t, legendTpl, endSec)
	}

	effStep := stepSec
	if parsedStep := parsePromDurationToSeconds(t.Step); parsedStep > effStep {
		effStep = parsedStep
	}
	// 防止超长时间窗采样点过多超过 Prometheus 11,000 点限制
	if span := endSec - startSec; span > 0 && span/effStep > 1500 {
		effStep = (span / 1500) + 1
	}

	proxyPath := buildDatasourceProxyPath(ds, apiBase+"/query_range")
	q := url.Values{
		"query": {expr},
		"start": {strconv.FormatInt(startSec, 10)},
		"end":   {strconv.FormatInt(endSec, 10)},
		"step":  {strconv.FormatInt(effStep, 10)},
	}
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", status, truncateErrBody(body))
	}
	return parsePromQueryResponse(body, cp, t, legendTpl, endSec)
}

func parsePromQueryResponse(
	body []byte,
	cp compiledPanel,
	t compiledTarget,
	legendTpl string,
	fallbackTs int64,
) ([]GrafanaSeries, error) {
	var resp promHTTPResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("解析 Prometheus 响应失败: %w", err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("PromQL 错误: %s", resp.Error)
	}

	switch resp.Data.ResultType {
	case "matrix":
		var matrix []promMatrixSeries
		if err := json.Unmarshal(resp.Data.Result, &matrix); err != nil {
			return nil, err
		}
		out := make([]GrafanaSeries, 0, len(matrix))
		for _, item := range matrix {
			pts := convertRawPairsToPoints(item.Values)
			if len(pts) == 0 {
				continue
			}
			labels := copyLabelsWithoutName(item.Metric)
			name := formatPrometheusLegend(legendTpl, item.Metric, t.RefID)
			textVal := ""
			if cp.StatTextFromName && name != "" {
				textVal = name
			}
			out = append(out, GrafanaSeries{
				Name:      name,
				RefID:     t.RefID,
				Labels:    labels,
				Points:    pts,
				Stats:     computeSeriesStats(pts),
				TextValue: textVal,
			})
		}
		return out, nil

	case "vector":
		var vec []promVectorSample
		if err := json.Unmarshal(resp.Data.Result, &vec); err != nil {
			return nil, err
		}
		out := make([]GrafanaSeries, 0, len(vec))
		for _, item := range vec {
			pts := convertRawPairsToPoints([][2]any{item.Value})
			labels := copyLabelsWithoutName(item.Metric)
			name := formatPrometheusLegend(legendTpl, item.Metric, t.RefID)

			textVal := ""
			if cp.StatTextFromName && name != "" {
				textVal = name
			} else if cp.Normalized.Type == "stat" && t.Instant && strings.Contains(legendTpl, "{{") &&
				(strings.HasSuffix(item.Metric["__name__"], "_info") || strings.HasSuffix(item.Metric["__name__"], "_labels")) &&
				(cp.Normalized.Unit == "" || cp.Normalized.Unit == "none" || cp.Normalized.Unit == "string") {
				textVal = name
			}

			out = append(out, GrafanaSeries{
				Name:      name,
				RefID:     t.RefID,
				Labels:    labels,
				Points:    pts,
				Stats:     computeSeriesStats(pts),
				TextValue: textVal,
			})
		}
		return out, nil

	case "scalar", "string":
		var pair [2]any
		if err := json.Unmarshal(resp.Data.Result, &pair); err != nil {
			return []GrafanaSeries{}, nil
		}
		if resp.Data.ResultType == "string" {
			strVal := fmt.Sprint(pair[1])
			return []GrafanaSeries{
				{
					Name:      firstNonEmptyTrimmed(legendTpl, t.RefID, "Value"),
					RefID:     t.RefID,
					Labels:    map[string]string{},
					Points:    [][2]any{{fallbackTs, nil}},
					TextValue: strVal,
				},
			}, nil
		}
		pts := convertRawPairsToPoints([][2]any{pair})
		return []GrafanaSeries{
			{
				Name:   firstNonEmptyTrimmed(legendTpl, t.RefID, "Value"),
				RefID:  t.RefID,
				Labels: map[string]string{},
				Points: pts,
				Stats:  computeSeriesStats(pts),
			},
		}, nil
	}
	return []GrafanaSeries{}, nil
}

// executePromTableTargets 执行表格面板的多目标即时查询并按共享标签外连接成整洁宽表
func (s *GrafanaQueryService) executePromTableTargets(
	ctx context.Context,
	clusterName string,
	backend *ResolvedGrafanaBackend,
	compiled *compiledDashboard,
	cp compiledPanel,
	targets []compiledTarget,
	effectiveVars map[string][]string,
	startSec, endSec, stepSec int64,
) (GrafanaTableData, []string) {
	type tableTargetResult struct {
		refID   string
		colName string
		samples []promVectorSample
		warning string
	}

	results := make([]tableTargetResult, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, t compiledTarget) {
			defer wg.Done()
			ds, _, _ := resolveClusterDatasource(t.Datasource, backend.Datasources, compiled.Variables, effectiveVars)
			apiBase := prometheusAPIPrefix(ds)
			expr := InterpolateGrafanaExpr(t.Expr, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
			legendTpl := InterpolateGrafanaExpr(t.LegendFormat, compiled.Variables, effectiveVars, startSec, endSec, stepSec)
			colName := strings.TrimSpace(legendTpl)
			if colName == "" || colName == "__auto" || strings.Contains(colName, "{{") {
				if len(targets) == 1 {
					colName = "Value"
				} else {
					colName = "Value #" + t.RefID
				}
			}

			proxyPath := buildDatasourceProxyPath(ds, apiBase+"/query")
			q := url.Values{
				"query": {expr},
				"time":  {strconv.FormatInt(endSec, 10)},
			}
			_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
			if err != nil {
				results[idx] = tableTargetResult{refID: t.RefID, colName: colName, warning: err.Error()}
				return
			}
			if status != http.StatusOK {
				results[idx] = tableTargetResult{refID: t.RefID, colName: colName, warning: fmt.Sprintf("HTTP %d", status)}
				return
			}
			var resp promHTTPResponse
			if json.Unmarshal(body, &resp) != nil || resp.Status != "success" {
				results[idx] = tableTargetResult{refID: t.RefID, colName: colName, warning: resp.Error}
				return
			}
			if resp.Data.ResultType == "vector" {
				var vec []promVectorSample
				_ = json.Unmarshal(resp.Data.Result, &vec)
				results[idx] = tableTargetResult{refID: t.RefID, colName: colName, samples: vec}
			} else if resp.Data.ResultType == "matrix" {
				var mat []promMatrixSeries
				if json.Unmarshal(resp.Data.Result, &mat) == nil {
					vec := make([]promVectorSample, 0, len(mat))
					for _, ms := range mat {
						if len(ms.Values) > 0 {
							vec = append(vec, promVectorSample{Metric: ms.Metric, Value: ms.Values[len(ms.Values)-1]})
						}
					}
					results[idx] = tableTargetResult{refID: t.RefID, colName: colName, samples: vec}
				}
			}
		}(i, target)
	}
	wg.Wait()

	warnings := make([]string, 0)
	labelKeySet := make(map[string]bool)
	for _, r := range results {
		if r.warning != "" {
			warnings = append(warnings, fmt.Sprintf("%s: %s", r.refID, r.warning))
		}
		for _, sm := range r.samples {
			for k := range sm.Metric {
				if k != "__name__" {
					labelKeySet[k] = true
				}
			}
		}
	}

	labelKeys := make([]string, 0, len(labelKeySet))
	for k := range labelKeySet {
		labelKeys = append(labelKeys, k)
	}
	sort.Strings(labelKeys)

	// 单目标且无标签时包含 Time 列，多目标或带标签时按标签键聚合行
	if len(labelKeys) == 0 && len(results) == 1 && len(results[0].samples) > 0 {
		rows := make([][]any, 0, len(results[0].samples))
		for _, sm := range results[0].samples {
			ts, val := parsePromPair(sm.Value)
			rows = append(rows, []any{ts, val})
		}
		return GrafanaTableData{
			Columns:      []string{"Time", results[0].colName},
			ColumnRefIDs: []string{"", results[0].refID},
			Rows:         rows,
		}, warnings
	}

	type joinedRow struct {
		labels map[string]string
		values []any
	}
	rowIndex := make(map[string]*joinedRow)
	rowOrder := make([]string, 0)

	for tIdx, r := range results {
		for _, sm := range r.samples {
			var keyBuilder strings.Builder
			for _, lk := range labelKeys {
				keyBuilder.WriteString(lk)
				keyBuilder.WriteByte('=')
				keyBuilder.WriteString(sm.Metric[lk])
				keyBuilder.WriteByte('\x00')
			}
			rk := keyBuilder.String()
			jr, exists := rowIndex[rk]
			if !exists {
				jr = &joinedRow{
					labels: sm.Metric,
					values: make([]any, len(results)),
				}
				rowIndex[rk] = jr
				rowOrder = append(rowOrder, rk)
			}
			_, val := parsePromPair(sm.Value)
			jr.values[tIdx] = val
		}
	}

	if len(rowOrder) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}, warnings
	}

	columns := make([]string, 0, len(labelKeys)+len(results))
	columnRefIDs := make([]string, 0, len(labelKeys)+len(results))
	columns = append(columns, labelKeys...)
	for range labelKeys {
		columnRefIDs = append(columnRefIDs, "")
	}
	for _, r := range results {
		columns = append(columns, r.colName)
		columnRefIDs = append(columnRefIDs, r.refID)
	}

	rows := make([][]any, 0, len(rowOrder))
	for _, rk := range rowOrder {
		jr := rowIndex[rk]
		cells := make([]any, 0, len(columns))
		for _, lk := range labelKeys {
			cells = append(cells, jr.labels[lk])
		}
		cells = append(cells, jr.values...)
		rows = append(rows, cells)
	}

	_ = cp
	return GrafanaTableData{
		Columns:      columns,
		ColumnRefIDs: columnRefIDs,
		Rows:         rows,
	}, warnings
}

// ==================== VictoriaLogs & Loki 代理执行引擎 ====================

var logsQLStatsPipeRegex = regexp.MustCompile(`(?i)\|\s*stats\b`)

func (s *GrafanaQueryService) executeVictoriaLogsTarget(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cp compiledPanel,
	t compiledTarget,
	expr string,
	legendTpl string,
	startSec, endSec, stepSec int64,
) ([]GrafanaSeries, []GrafanaLogEntry, *GrafanaTableData, error) {
	qType := strings.ToLower(strings.TrimSpace(t.QueryType))
	hasStatsPipe := logsQLStatsPipeRegex.MatchString(expr)
	isTablePanel := cp.Normalized.Type == "table" || t.Format == "table"

	// 1. 日志明细流或非 | stats 管道查询（如 | facets / | collapse_nums / | uniq）：
	// VictoriaLogs 的 stats_query / stats_query_range 强制要求包含 '| stats ...'，否则返回 HTTP 422。
	if cp.Normalized.Type == "logs" || !hasStatsPipe {
		limit := t.MaxLines
		if limit <= 0 {
			limit = defaultPanelLogLimit
		}
		if limit > maxPanelLogLimit {
			limit = maxPanelLogLimit
		}

		form := url.Values{
			"query": {expr},
			"start": {time.Unix(startSec, 0).UTC().Format(time.RFC3339)},
			"end":   {time.Unix(endSec, 0).UTC().Format(time.RFC3339)},
			"limit": {strconv.Itoa(limit)},
		}
		proxyPath := buildDatasourceProxyPath(ds, "/select/logsql/query")
		_, body, status, err := s.resolver.DoRequest(
			ctx,
			clusterName,
			http.MethodPost,
			proxyPath,
			nil,
			[]byte(form.Encode()),
			"application/x-www-form-urlencoded",
		)
		if err != nil {
			return nil, nil, nil, err
		}
		if status != http.StatusOK {
			return nil, nil, nil, fmt.Errorf("VictoriaLogs 查询 HTTP %d: %s", status, truncateErrBody(body))
		}
		if isTablePanel && cp.Normalized.Type != "logs" {
			tbl := parseVictoriaLogsNDJSONTable(body)
			return nil, nil, &tbl, nil
		}
		return nil, parseVictoriaLogsNDJSON(body), nil, nil
	}

	// 2. 即时统计查询 (/select/logsql/stats_query 返回标准 Prometheus vector JSON)
	isInstantStats := qType == "stats" || qType == "instant" ||
		((cp.Normalized.Type == "stat" || cp.Normalized.Type == "gauge" || cp.Normalized.Type == "bargauge" || cp.Normalized.Type == "piechart" || isTablePanel) && qType != "statsrange")

	if isInstantStats {
		proxyPath := buildDatasourceProxyPath(ds, "/select/logsql/stats_query")
		q := url.Values{
			"query": {expr},
			"time":  {strconv.FormatInt(endSec, 10)},
		}
		_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
		if err != nil {
			return nil, nil, nil, err
		}
		if status != http.StatusOK {
			return nil, nil, nil, fmt.Errorf("VictoriaLogs stats_query HTTP %d: %s", status, truncateErrBody(body))
		}
		ser, err := parsePromQueryResponse(body, cp, t, legendTpl, endSec)
		if err != nil {
			return nil, nil, nil, err
		}
		if isTablePanel {
			tbl := parsePromStatsBodyToTable(body, ser)
			return ser, nil, &tbl, nil
		}
		return ser, nil, nil, nil
	}

	// 3. 区间统计查询 (/select/logsql/stats_query_range 返回标准 Prometheus matrix JSON)
	proxyPath := buildDatasourceProxyPath(ds, "/select/logsql/stats_query_range")
	q := url.Values{
		"query": {expr},
		"start": {strconv.FormatInt(startSec, 10)},
		"end":   {strconv.FormatInt(endSec, 10)},
		"step":  {fmt.Sprintf("%ds", stepSec)},
	}
	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, nil, nil, err
	}
	if status != http.StatusOK {
		return nil, nil, nil, fmt.Errorf("VictoriaLogs stats_query_range HTTP %d: %s", status, truncateErrBody(body))
	}
	ser, err := parsePromQueryResponse(body, cp, t, legendTpl, endSec)
	if err != nil {
		return nil, nil, nil, err
	}
	if isTablePanel {
		tbl := parsePromStatsBodyToTable(body, ser)
		return ser, nil, &tbl, nil
	}
	return ser, nil, nil, nil
}

var victoriaLogsMetricColSet = map[string]bool{
	"hits": true, "count": true, "total": true, "sum": true,
	"avg": true, "min": true, "max": true,
	"p50": true, "p90": true, "p95": true, "p99": true,
	"bytes": true, "duration": true,
}

func parseVictoriaLogsNDJSONTable(body []byte) GrafanaTableData {
	rawRows := make([]map[string]any, 0)
	keySeen := make(map[string]bool)
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		var obj map[string]any
		if dec.Decode(&obj) != nil || len(obj) == 0 {
			continue
		}
		for k := range obj {
			if k == "_stream_id" && len(obj) > 1 {
				continue
			}
			keySeen[k] = true
		}
		rawRows = append(rawRows, obj)
		if len(rawRows) >= maxPanelLogLimit {
			break
		}
	}

	if len(rawRows) == 0 || len(keySeen) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}
	}

	frontPriority := []string{"_time", "timestamp", "field_name", "field_value", "_stream"}
	msgPriority := []string{"_msg", "message"}
	metricPriority := []string{"hits", "count", "total", "sum", "avg", "min", "max", "p50", "p90", "p95", "p99", "bytes", "duration"}

	placed := make(map[string]bool, len(keySeen))
	columns := make([]string, 0, len(keySeen))
	for _, k := range frontPriority {
		if keySeen[k] && !placed[k] {
			placed[k] = true
			columns = append(columns, k)
		}
	}

	var middle []string
	for k := range keySeen {
		if placed[k] || victoriaLogsMetricColSet[strings.ToLower(k)] || k == "_msg" || k == "message" {
			continue
		}
		middle = append(middle, k)
	}
	sort.Strings(middle)
	for _, k := range middle {
		placed[k] = true
		columns = append(columns, k)
	}

	for _, k := range msgPriority {
		if keySeen[k] && !placed[k] {
			placed[k] = true
			columns = append(columns, k)
		}
	}

	var metricTail []string
	for _, k := range metricPriority {
		if keySeen[k] && !placed[k] {
			placed[k] = true
			columns = append(columns, k)
		}
	}
	for k := range keySeen {
		if !placed[k] {
			metricTail = append(metricTail, k)
		}
	}
	sort.Strings(metricTail)
	columns = append(columns, metricTail...)

	rows := make([][]any, 0, len(rawRows))
	for _, obj := range rawRows {
		cells := make([]any, len(columns))
		for i, col := range columns {
			cells[i] = normalizeVictoriaLogsTableCell(col, obj[col])
		}
		rows = append(rows, cells)
	}
	return GrafanaTableData{Columns: columns, Rows: rows}
}

func normalizeVictoriaLogsTableCell(col string, val any) any {
	if val == nil {
		return ""
	}
	switch tv := val.(type) {
	case json.Number:
		if f, err := tv.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		return tv.String()
	case float64:
		return tv
	case string:
		if victoriaLogsMetricColSet[strings.ToLower(col)] {
			if f, err := strconv.ParseFloat(strings.TrimSpace(tv), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f
			}
		}
		return tv
	default:
		return fmt.Sprint(tv)
	}
}

func parsePromStatsBodyToTable(body []byte, fallbackSeries []GrafanaSeries) GrafanaTableData {
	var resp promHTTPResponse
	if json.Unmarshal(body, &resp) != nil || resp.Status != "success" {
		return seriesSliceToTableData(fallbackSeries)
	}

	var samples []promVectorSample
	switch resp.Data.ResultType {
	case "vector":
		_ = json.Unmarshal(resp.Data.Result, &samples)
	case "matrix":
		var mat []promMatrixSeries
		if json.Unmarshal(resp.Data.Result, &mat) == nil {
			for _, ms := range mat {
				if len(ms.Values) > 0 {
					samples = append(samples, promVectorSample{Metric: ms.Metric, Value: ms.Values[len(ms.Values)-1]})
				}
			}
		}
	}
	if len(samples) == 0 {
		return seriesSliceToTableData(fallbackSeries)
	}

	labelSet := make(map[string]bool)
	var metricNames []string
	metricIndex := make(map[string]int)
	for _, s := range samples {
		mName := s.Metric["__name__"]
		if mName == "" {
			mName = "Value"
		}
		if _, exists := metricIndex[mName]; !exists {
			metricIndex[mName] = len(metricNames)
			metricNames = append(metricNames, mName)
		}
		for k := range s.Metric {
			if k != "__name__" {
				labelSet[k] = true
			}
		}
	}

	labelKeys := make([]string, 0, len(labelSet))
	for k := range labelSet {
		labelKeys = append(labelKeys, k)
	}
	sort.Strings(labelKeys)

	type statsRow struct {
		labels map[string]string
		vals   []any
	}
	rowMap := make(map[string]*statsRow)
	var rowOrder []string

	for _, s := range samples {
		var kb strings.Builder
		for _, lk := range labelKeys {
			kb.WriteString(lk)
			kb.WriteByte('=')
			kb.WriteString(s.Metric[lk])
			kb.WriteByte(0)
		}
		rk := kb.String()
		sr, ok := rowMap[rk]
		if !ok {
			sr = &statsRow{
				labels: copyLabelsWithoutName(s.Metric),
				vals:   make([]any, len(metricNames)),
			}
			rowMap[rk] = sr
			rowOrder = append(rowOrder, rk)
		}
		mName := s.Metric["__name__"]
		if mName == "" {
			mName = "Value"
		}
		if _, fVal := parsePromPair(s.Value); fVal != nil {
			sr.vals[metricIndex[mName]] = *fVal
		}
	}

	columns := make([]string, 0, len(labelKeys)+len(metricNames))
	columns = append(columns, labelKeys...)
	columns = append(columns, metricNames...)

	rows := make([][]any, 0, len(rowOrder))
	for _, rk := range rowOrder {
		sr := rowMap[rk]
		cells := make([]any, 0, len(columns))
		for _, lk := range labelKeys {
			cells = append(cells, sr.labels[lk])
		}
		cells = append(cells, sr.vals...)
		rows = append(rows, cells)
	}
	return GrafanaTableData{Columns: columns, Rows: rows}
}

func seriesSliceToTableData(series []GrafanaSeries) GrafanaTableData {
	if len(series) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}
	}
	labelSet := make(map[string]bool)
	for _, s := range series {
		for k := range s.Labels {
			labelSet[k] = true
		}
	}
	labelKeys := make([]string, 0, len(labelSet))
	for k := range labelSet {
		labelKeys = append(labelKeys, k)
	}
	sort.Strings(labelKeys)

	columns := make([]string, 0, len(labelKeys)+2)
	if len(labelKeys) == 0 {
		columns = append(columns, "Name")
	} else {
		columns = append(columns, labelKeys...)
	}
	columns = append(columns, "Value")

	rows := make([][]any, 0, len(series))
	for _, s := range series {
		cells := make([]any, 0, len(columns))
		if len(labelKeys) == 0 {
			cells = append(cells, s.Name)
		} else {
			for _, lk := range labelKeys {
				cells = append(cells, s.Labels[lk])
			}
		}
		if s.Stats.LastNotNull != nil {
			cells = append(cells, *s.Stats.LastNotNull)
		} else if s.TextValue != "" {
			cells = append(cells, s.TextValue)
		} else {
			cells = append(cells, nil)
		}
		rows = append(rows, cells)
	}
	return GrafanaTableData{Columns: columns, Rows: rows}
}

func logEntriesToTableData(logs []GrafanaLogEntry) GrafanaTableData {
	if len(logs) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}
	}
	rows := make([][]any, 0, len(logs))
	for _, item := range logs {
		rows = append(rows, []any{item.Timestamp, item.Level, item.Line})
	}
	return GrafanaTableData{
		Columns: []string{"Time", "Level", "Message"},
		Rows:    rows,
	}
}

func parseVictoriaLogsNDJSON(body []byte) []GrafanaLogEntry {
	entries := make([]GrafanaLogEntry, 0)
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		ts := fmt.Sprint(firstNonNil(obj["_time"], obj["timestamp"], ""))
		msg := fmt.Sprint(firstNonNil(obj["_msg"], obj["message"], line))
		lvl := fmt.Sprint(firstNonNil(obj["level"], obj["severity"], ""))
		labels := make(map[string]string)
		for k, v := range obj {
			if k == "_time" || k == "_msg" || k == "_stream_id" || v == nil {
				continue
			}
			labels[k] = fmt.Sprint(v)
		}
		entries = append(entries, GrafanaLogEntry{
			Timestamp: ts,
			Line:      msg,
			Level:     strings.ToLower(strings.TrimSpace(lvl)),
			Labels:    labels,
		})
		if len(entries) >= maxPanelLogLimit {
			break
		}
	}
	return entries
}

func (s *GrafanaQueryService) executeLokiTarget(
	ctx context.Context,
	clusterName string,
	ds GrafanaDatasourceInfo,
	cp compiledPanel,
	t compiledTarget,
	expr string,
	legendTpl string,
	startSec, endSec, stepSec int64,
) ([]GrafanaSeries, []GrafanaLogEntry, error) {
	limit := t.MaxLines
	if limit <= 0 {
		limit = defaultPanelLogLimit
	}
	if limit > maxPanelLogLimit {
		limit = maxPanelLogLimit
	}

	proxyPath := buildDatasourceProxyPath(ds, "/loki/api/v1/query_range")
	q := url.Values{
		"query": {expr},
		"start": {strconv.FormatInt(startSec*1e9, 10)},
		"end":   {strconv.FormatInt(endSec*1e9, 10)},
		"step":  {strconv.FormatInt(stepSec, 10)},
		"limit": {strconv.Itoa(limit)},
	}

	_, body, status, err := s.resolver.DoRequest(ctx, clusterName, http.MethodGet, proxyPath, q, nil, "")
	if err != nil {
		return nil, nil, err
	}
	if status != http.StatusOK {
		return nil, nil, fmt.Errorf("Loki query_range HTTP %d: %s", status, truncateErrBody(body))
	}

	var resp promHTTPResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, nil, fmt.Errorf("解析 Loki 响应失败: %w", err)
	}
	if resp.Status != "success" {
		return nil, nil, fmt.Errorf("Loki 查询错误: %s", resp.Error)
	}

	if resp.Data.ResultType == "streams" {
		var streams []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		}
		if err := json.Unmarshal(resp.Data.Result, &streams); err != nil {
			return nil, nil, err
		}
		logs := make([]GrafanaLogEntry, 0)
		for _, st := range streams {
			for _, pair := range st.Values {
				tsStr := pair[0]
				if ns, pErr := strconv.ParseInt(pair[0], 10, 64); pErr == nil && ns > 0 {
					tsStr = time.Unix(0, ns).UTC().Format(time.RFC3339Nano)
				}
				logs = append(logs, GrafanaLogEntry{
					Timestamp: tsStr,
					Line:      pair[1],
					Level:     strings.ToLower(st.Stream["level"]),
					Labels:    copyLabelsWithoutName(st.Stream),
				})
			}
		}
		return nil, logs, nil
	}

	ser, err := parsePromQueryResponse(body, cp, t, legendTpl, endSec)
	return ser, nil, err
}

// ==================== 宏与多选变量插值引擎 ====================

var grafanaInterpolationRegex = regexp.MustCompile(`(?:\$\{([A-Za-z0-9_]+)(?::([A-Za-z0-9_:.-]+))?\}|\[\[([A-Za-z0-9_]+)(?::([A-Za-z0-9_:.-]+))?\]\]|\$([A-Za-z0-9_]+))`)

// InterpolateGrafanaExpr 展开内置时间宏（$__rate_interval / $__interval / $__range）与看板模板变量（含多选正则并集与 __all__ 哨兵）
func InterpolateGrafanaExpr(
	rawExpr string,
	declaredVars map[string]compiledVariable,
	effectiveVars map[string][]string,
	startSec int64,
	endSec int64,
	stepSec int64,
) string {
	if rawExpr == "" || (!strings.Contains(rawExpr, "$") && !strings.Contains(rawExpr, "[[")) {
		return rawExpr
	}

	if stepSec <= 0 {
		stepSec = 60
	}
	rangeSec := endSec - startSec
	if rangeSec < 60 {
		rangeSec = 60
	}
	// Grafana Prometheus 官方公式: max($__interval + scrape_interval(15s), 4 * scrape_interval(60s))
	rateIntervalSec := stepSec + 15
	if rateIntervalSec < 60 {
		rateIntervalSec = 60
	}

	matches := grafanaInterpolationRegex.FindAllStringSubmatchIndex(rawExpr, -1)
	if len(matches) == 0 {
		return rawExpr
	}

	var b strings.Builder
	b.Grow(len(rawExpr) + 32)
	lastIdx := 0

	for _, loc := range matches {
		fullStart, fullEnd := loc[0], loc[1]
		b.WriteString(rawExpr[lastIdx:fullStart])

		var name, formatMod string
		switch {
		case loc[2] != -1: // ${name:fmt}
			name = rawExpr[loc[2]:loc[3]]
			if loc[4] != -1 {
				formatMod = rawExpr[loc[4]:loc[5]]
			}
		case loc[6] != -1: // [[name:fmt]]
			name = rawExpr[loc[6]:loc[7]]
			if loc[8] != -1 {
				formatMod = rawExpr[loc[8]:loc[9]]
			}
		case loc[10] != -1: // $name
			name = rawExpr[loc[10]:loc[11]]
		}

		if macroVal, isMacro := resolveBuiltinGrafanaMacro(name, formatMod, startSec, endSec, stepSec, rangeSec, rateIntervalSec); isMacro {
			b.WriteString(macroVal)
			lastIdx = fullEnd
			continue
		}

		vals, exists := effectiveVars[name]
		cv, hasDecl := declaredVars[name]
		if !exists && !hasDecl {
			// 未声明的占位符保持原样（如正则末尾的 $ 不会命中此正则，因需紧跟字母数字下划线）
			b.WriteString(rawExpr[fullStart:fullEnd])
			lastIdx = fullEnd
			continue
		}

		isRegexCtx := isPrecededByRegexMatcher(rawExpr[:fullStart])
		isInClauseCtx := isPrecededByLogsQLInClause(rawExpr[:fullStart])
		b.WriteString(formatInterpolatedVarValues(vals, cv, hasDecl, formatMod, isRegexCtx, isInClauseCtx))
		lastIdx = fullEnd
	}
	b.WriteString(rawExpr[lastIdx:])
	return b.String()
}

func resolveBuiltinGrafanaMacro(
	name string,
	formatMod string,
	startSec, endSec, stepSec, rangeSec, rateIntervalSec int64,
) (string, bool) {
	switch name {
	case "__rate_interval":
		return formatPromDurationSeconds(rateIntervalSec), true
	case "__interval", "__auto_interval":
		return formatPromDurationSeconds(stepSec), true
	case "__interval_ms":
		return strconv.FormatInt(stepSec*1000, 10), true
	case "__range":
		return formatPromDurationSeconds(rangeSec), true
	case "__range_s":
		return strconv.FormatInt(rangeSec, 10), true
	case "__range_ms":
		return strconv.FormatInt(rangeSec*1000, 10), true
	case "__from":
		if strings.Contains(strings.ToLower(formatMod), "seconds") {
			return strconv.FormatInt(startSec, 10), true
		}
		return strconv.FormatInt(startSec*1000, 10), true
	case "__to":
		if strings.Contains(strings.ToLower(formatMod), "seconds") {
			return strconv.FormatInt(endSec, 10), true
		}
		return strconv.FormatInt(endSec*1000, 10), true
	default:
		if strings.HasPrefix(name, "__auto_interval_") {
			return formatPromDurationSeconds(stepSec), true
		}
		return "", false
	}
}

var logsQLInClausePrefixRegex = regexp.MustCompile(`(?i)(?::|\b)in\s*\([^)]*$`)

func isPrecededByLogsQLInClause(prefix string) bool {
	return logsQLInClausePrefixRegex.MatchString(prefix)
}

func isPrecededByRegexMatcher(prefix string) bool {
	// 检查当前引号或最近操作符是否为 =~ / !~ / :~
	lookback := prefix
	if len(lookback) > 48 {
		lookback = lookback[len(lookback)-48:]
	}
	lastTilde := strings.LastIndex(lookback, "~")
	if lastTilde < 0 {
		return false
	}
	if lastTilde > 0 {
		op := lookback[lastTilde-1]
		if op != '=' && op != '!' && op != ':' {
			return false
		}
	}
	// 确保 ~ 与当前变量之间未跨出闭合花括号或逗号分隔的另一个标签匹配器
	between := lookback[lastTilde+1:]
	return !strings.ContainsAny(between, ",}")
}

func formatInterpolatedVarValues(
	vals []string,
	cv compiledVariable,
	hasDecl bool,
	formatMod string,
	isRegexCtx bool,
	isInClauseCtx bool,
) string {
	isAll := len(vals) == 0
	for _, v := range vals {
		if v == GrafanaSelectAllSentinel || v == "$__all" {
			isAll = true
			break
		}
	}

	// LogsQL :in($var) / in($var) 括号内语法适配：
	// 全选（即使 allValue 为 ".*"）必须展开为 "*"，单/多具体值展开为逗号分隔双引号字面量。
	if isInClauseCtx && formatMod == "" {
		if isAll {
			return "*"
		}
		cleanIn := make([]string, 0, len(vals))
		for _, v := range vals {
			if v != GrafanaSelectAllSentinel && v != "$__all" {
				cleanIn = append(cleanIn, v)
			}
		}
		if len(cleanIn) == 0 {
			return "*"
		}
		quoted := make([]string, len(cleanIn))
		for i, v := range cleanIn {
			quoted[i] = strconv.Quote(v)
		}
		return strings.Join(quoted, ",")
	}

	if isAll {
		if hasDecl && cv.Normalized.AllValue != "" {
			return cv.Normalized.AllValue
		}
		switch strings.ToLower(formatMod) {
		case "glob":
			return "*"
		default:
			return ".*"
		}
	}

	clean := make([]string, 0, len(vals))
	for _, v := range vals {
		if v != GrafanaSelectAllSentinel && v != "$__all" {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 {
		return ".*"
	}

	switch strings.ToLower(formatMod) {
	case "raw":
		return strings.Join(clean, ",")
	case "csv":
		return strings.Join(clean, ",")
	case "pipe":
		return strings.Join(clean, "|")
	case "glob":
		if len(clean) == 1 {
			return clean[0]
		}
		return "{" + strings.Join(clean, ",") + "}"
	case "doublequote":
		quoted := make([]string, len(clean))
		for i, v := range clean {
			quoted[i] = strconv.Quote(v)
		}
		return strings.Join(quoted, ",")
	case "singlequote":
		quoted := make([]string, len(clean))
		for i, v := range clean {
			quoted[i] = "'" + strings.ReplaceAll(v, "'", "\\'") + "'"
		}
		return strings.Join(quoted, ",")
	case "regex":
		escaped := make([]string, len(clean))
		for i, v := range clean {
			escaped[i] = regexp.QuoteMeta(v)
		}
		if len(escaped) == 1 {
			return escaped[0]
		}
		return "(" + strings.Join(escaped, "|") + ")"
	}

	// 未显式指定 format 修饰符
	if len(clean) == 1 {
		val := clean[0]
		if hasDecl && cv.Normalized.Type == "constant" {
			return val
		}
		if isRegexCtx && hasDecl && (cv.Normalized.Multi || cv.Normalized.IncludeAll) {
			return regexp.QuoteMeta(val)
		}
		return val
	}

	// 多值默认按 PromQL / LogQL 安全正则并集拼装
	escaped := make([]string, len(clean))
	for i, v := range clean {
		escaped[i] = regexp.QuoteMeta(v)
	}
	return "(" + strings.Join(escaped, "|") + ")"
}

// ==================== 辅助工具函数 ====================

func buildDatasourceProxyPath(ds GrafanaDatasourceInfo, subpath string) string {
	return fmt.Sprintf("/api/datasources/proxy/uid/%s/%s",
		url.PathEscape(ds.UID),
		strings.TrimLeft(subpath, "/"))
}

func prometheusAPIPrefix(ds GrafanaDatasourceInfo) string {
	if normalizeDatasourcePluginType(ds.Type) == "victoriametrics-metrics-datasource" &&
		strings.Contains(ds.URL, ":8481") &&
		!strings.Contains(ds.URL, "/prometheus") {
		return "/select/0/prometheus/api/v1"
	}
	return "/api/v1"
}

func normalizeQueryTimeWindow(now time.Time, startSec, endSec, stepSec int64) (int64, int64, int64) {
	if endSec <= 0 {
		endSec = now.Unix()
	}
	if startSec <= 0 || startSec >= endSec {
		startSec = endSec - 3600
	}
	if stepSec <= 0 {
		span := endSec - startSec
		raw := (span + 219) / 220
		steps := []int64{15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200}
		stepSec = 7200
		for _, c := range steps {
			if c >= raw {
				stepSec = c
				break
			}
		}
	}
	return startSec, endSec, stepSec
}

func buildEffectiveVars(compiled *compiledDashboard, runtimeVars map[string][]string) map[string][]string {
	out := make(map[string][]string, len(compiled.Variables)+len(runtimeVars))
	for name, cv := range compiled.Variables {
		if len(cv.Normalized.Current) > 0 {
			cpSlice := make([]string, len(cv.Normalized.Current))
			copy(cpSlice, cv.Normalized.Current)
			out[name] = cpSlice
		} else if cv.Normalized.IncludeAll {
			out[name] = []string{GrafanaSelectAllSentinel}
		}
	}
	for name, vals := range runtimeVars {
		// constant (hide=2) 固定上下文常量优先尊重显式传参，空切片不覆盖默认常量
		if len(vals) == 0 {
			if cv, ok := compiled.Variables[name]; ok && cv.Normalized.Type == "constant" && len(cv.Normalized.Current) > 0 {
				continue
			}
		}
		out[name] = vals
	}
	return out
}

func formatPromDurationSeconds(sec int64) string {
	if sec <= 0 {
		return "15s"
	}
	if sec%3600 == 0 {
		return fmt.Sprintf("%dh", sec/3600)
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%dm", sec/60)
	}
	if sec > 60 {
		m := sec / 60
		rem := sec % 60
		return fmt.Sprintf("%dm%ds", m, rem)
	}
	return fmt.Sprintf("%ds", sec)
}

func parsePromDurationToSeconds(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "$") {
		return 0
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil && sec > 0 {
		return sec
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return int64(d.Seconds())
	}
	if strings.HasSuffix(s, "d") {
		if days, err := strconv.ParseInt(strings.TrimSuffix(s, "d"), 10, 64); err == nil && days > 0 {
			return days * 86400
		}
	}
	return 0
}

func unwrapFuncCall(expr, fnName string) (string, bool) {
	if len(expr) < len(fnName)+2 {
		return "", false
	}
	if !strings.EqualFold(expr[:len(fnName)], fnName) {
		return "", false
	}
	rest := strings.TrimSpace(expr[len(fnName):])
	if !strings.HasPrefix(rest, "(") || !strings.HasSuffix(rest, ")") {
		return "", false
	}
	return strings.TrimSpace(rest[1 : len(rest)-1]), true
}

// parseLabelValuesArgs 解析 label_values(metricSelector, label) 与 label_values(label)，忽略花括号/引号内的逗号
func parseLabelValuesArgs(inner string) (metricSelector string, labelName string) {
	braceDepth := 0
	parenDepth := 0
	inQuote := byte(0)
	escaped := false
	lastComma := -1

	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && inQuote != 0 {
			escaped = true
			continue
		}
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'', '`':
			inQuote = ch
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case ',':
			if braceDepth == 0 && parenDepth == 0 {
				lastComma = i
			}
		}
	}

	if lastComma < 0 {
		return "", strings.TrimSpace(inner)
	}
	return strings.TrimSpace(inner[:lastComma]), strings.TrimSpace(inner[lastComma+1:])
}

func filterAndSortVarOptions(rawOpts []GrafanaVarOption, rawRegex string, sortMode int) []GrafanaVarOption {
	re, _ := compileGrafanaRegex(rawRegex)
	seen := make(map[string]bool, len(rawOpts))
	out := make([]GrafanaVarOption, 0, len(rawOpts))

	textGroupIdx := -1
	valGroupIdx := -1
	if re != nil {
		for idx, name := range re.SubexpNames() {
			if strings.EqualFold(name, "text") {
				textGroupIdx = idx
			} else if strings.EqualFold(name, "value") {
				valGroupIdx = idx
			}
		}
	}

	for _, opt := range rawOpts {
		txt := opt.Text
		val := opt.Value
		if val == "" {
			val = txt
		}
		if re != nil {
			sub := re.FindStringSubmatch(val)
			if len(sub) == 0 {
				sub = re.FindStringSubmatch(txt)
			}
			if len(sub) == 0 {
				continue
			}
			if valGroupIdx > 0 && valGroupIdx < len(sub) {
				val = sub[valGroupIdx]
			} else if len(sub) > 1 {
				val = sub[1]
			}
			if textGroupIdx > 0 && textGroupIdx < len(sub) {
				txt = sub[textGroupIdx]
			} else {
				txt = val
			}
		}
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		if txt == "" {
			txt = val
		}
		out = append(out, GrafanaVarOption{Text: txt, Value: val})
	}

	switch sortMode {
	case 1, 5: // Alphabetical asc (1=case-sensitive, 5=case-insensitive)
		ci := sortMode == 5
		sort.Slice(out, func(i, j int) bool {
			a, b := out[i].Text, out[j].Text
			if ci {
				a, b = strings.ToLower(a), strings.ToLower(b)
			}
			return a < b
		})
	case 2, 6: // Alphabetical desc
		ci := sortMode == 6
		sort.Slice(out, func(i, j int) bool {
			a, b := out[i].Text, out[j].Text
			if ci {
				a, b = strings.ToLower(a), strings.ToLower(b)
			}
			return a > b
		})
	case 3, 7: // Numerical asc
		sort.Slice(out, func(i, j int) bool {
			fa, ea := strconv.ParseFloat(out[i].Text, 64)
			fb, eb := strconv.ParseFloat(out[j].Text, 64)
			if ea == nil && eb == nil {
				return fa < fb
			}
			return out[i].Text < out[j].Text
		})
	case 4, 8: // Numerical desc
		sort.Slice(out, func(i, j int) bool {
			fa, ea := strconv.ParseFloat(out[i].Text, 64)
			fb, eb := strconv.ParseFloat(out[j].Text, 64)
			if ea == nil && eb == nil {
				return fa > fb
			}
			return out[i].Text > out[j].Text
		})
	default:
		// Sort=0 时对普通标签列表若未指定顺序保持返回顺序（Prometheus /values 本身已字典序）
	}
	return out
}

func stringsToVarOptions(vals []string) []GrafanaVarOption {
	out := make([]GrafanaVarOption, 0, len(vals))
	for _, v := range vals {
		if v != "" {
			out = append(out, GrafanaVarOption{Text: v, Value: v})
		}
	}
	return out
}

func formatPromMetricSelector(metric map[string]string) string {
	name := metric["__name__"]
	keys := make([]string, 0, len(metric))
	for k := range metric {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return name
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%q", k, metric[k]))
	}
	return fmt.Sprintf("%s{%s}", name, strings.Join(parts, ","))
}

func formatPromMetricWithSample(metric map[string]string, sample [2]any) string {
	ts, val := parsePromPair(sample)
	sel := formatPromMetricSelector(metric)
	if sel == "" {
		sel = "{}"
	}
	if val == nil {
		return fmt.Sprintf("%s NaN %d", sel, ts*1000)
	}
	return fmt.Sprintf("%s %v %d", sel, *val, ts*1000)
}

var legendPlaceholderRegex = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

func formatPrometheusLegend(legendFormat string, metric map[string]string, refID string) string {
	tpl := strings.TrimSpace(legendFormat)
	if tpl != "" && tpl != "__auto" {
		expanded := legendPlaceholderRegex.ReplaceAllStringFunc(tpl, func(match string) string {
			sub := legendPlaceholderRegex.FindStringSubmatch(match)
			if len(sub) < 2 {
				return ""
			}
			return metric[sub[1]]
		})
		expanded = strings.TrimSpace(expanded)
		if expanded != "" {
			return expanded
		}
	}

	// 自动提取最简可读标签名（与 Grafana __auto 体验一致）
	keys := make([]string, 0, len(metric))
	for k := range metric {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	if len(keys) == 1 {
		return metric[keys[0]]
	}
	if len(keys) > 1 {
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, metric[k]))
		}
		if name := metric["__name__"]; name != "" {
			return fmt.Sprintf("%s{%s}", name, strings.Join(parts, ", "))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if name := metric["__name__"]; name != "" {
		return name
	}
	if refID != "" {
		return refID
	}
	return "Value"
}

func copyLabelsWithoutName(metric map[string]string) map[string]string {
	out := make(map[string]string, len(metric))
	for k, v := range metric {
		if k == "__name__" {
			continue
		}
		out[k] = v
	}
	return out
}

func convertRawPairsToPoints(pairs [][2]any) [][2]any {
	pts := make([][2]any, 0, len(pairs))
	for _, p := range pairs {
		ts, val := parsePromPair(p)
		if ts <= 0 {
			continue
		}
		if val == nil {
			pts = append(pts, [2]any{ts, nil})
		} else {
			pts = append(pts, [2]any{ts, *val})
		}
	}
	return pts
}

func parsePromPair(pair [2]any) (int64, *float64) {
	var ts int64
	switch t := pair[0].(type) {
	case float64:
		ts = int64(math.Round(t))
	case int64:
		ts = t
	case json.Number:
		if f, err := t.Float64(); err == nil {
			ts = int64(math.Round(f))
		}
	case string:
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			ts = int64(math.Round(f))
		}
	}

	var fVal float64
	var ok bool
	switch v := pair[1].(type) {
	case string:
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			fVal = parsed
			ok = true
		}
	case float64:
		fVal = v
		ok = true
	case json.Number:
		if parsed, err := v.Float64(); err == nil {
			fVal = parsed
			ok = true
		}
	}
	if !ok || math.IsNaN(fVal) || math.IsInf(fVal, 0) {
		return ts, nil
	}
	return ts, &fVal
}

func computeSeriesStats(points [][2]any) GrafanaSeriesStats {
	if len(points) == 0 {
		return GrafanaSeriesStats{}
	}
	var (
		minV        float64
		maxV        float64
		sumV        float64
		lastNotNull float64
		count       int
		lastPtr     *float64
	)

	for i, pt := range points {
		v, isFloat := pt[1].(float64)
		if i == len(points)-1 && isFloat && !math.IsNaN(v) && !math.IsInf(v, 0) {
			cp := v
			lastPtr = &cp
		}
		if !isFloat || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if count == 0 || v < minV {
			minV = v
		}
		if count == 0 || v > maxV {
			maxV = v
		}
		sumV += v
		lastNotNull = v
		count++
	}

	if count == 0 {
		return GrafanaSeriesStats{}
	}
	meanV := sumV / float64(count)
	return GrafanaSeriesStats{
		Min:         &minV,
		Max:         &maxV,
		Mean:        &meanV,
		Last:        lastPtr,
		LastNotNull: &lastNotNull,
		Sum:         &sumV,
	}
}

func allTargetsFormatTable(targets []compiledTarget) bool {
	if len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		if t.Format != "table" {
			return false
		}
	}
	return true
}

func allTargetsPrometheus(
	targets []compiledTarget,
	datasources []GrafanaDatasourceInfo,
	varMap map[string]compiledVariable,
	effectiveVars map[string][]string,
) bool {
	for _, t := range targets {
		_, dsType, ok := resolveClusterDatasource(t.Datasource, datasources, varMap, effectiveVars)
		if !ok || !isPrometheusCompatibleType(dsType) {
			return false
		}
	}
	return true
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil && fmt.Sprint(v) != "" {
			return v
		}
	}
	return ""
}

func truncateErrBody(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}
