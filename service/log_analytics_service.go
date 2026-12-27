package service

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wonderivan/logger"
)

const (
	analyticsChartTimeseries = "timeseries"
	analyticsChartToplist    = "toplist"
	analyticsChartTable      = "table"
	analyticsMetricCount     = "count"
	analyticsMetricUniq      = "uniq"
	defaultAnalyticsLimit    = 10
	maxAnalyticsLimit        = 50
	maxAnalyticsGroupBy      = 6
)

// UnifiedAnalyticsRequest 统一日志多维分组统计请求参数。
type UnifiedAnalyticsRequest struct {
	Query       string    `json:"q" form:"q"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	ChartType   string    `json:"chart_type"`
	GroupBy     []string  `json:"group_by"`
	Metric      string    `json:"metric"`
	MetricField string    `json:"metric_field"`
	Step        string    `json:"step"`
	Limit       int       `json:"limit"`
}

// LogAnalyticsPoint 时序聚合曲线中的单个采样点（断采空桶 Value 为 nil -> JSON null）。
type LogAnalyticsPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Value     *float64  `json:"value"`
}

// LogAnalyticsSeries 单条多维分组时序曲线及其维度标签。
type LogAnalyticsSeries struct {
	Key    string              `json:"key"`
	Labels map[string]string   `json:"labels"`
	Total  float64             `json:"total"`
	Points []LogAnalyticsPoint `json:"points"`
}

// LogAnalyticsRow Top List 与 Table 模式下的单条分组聚合记录。
type LogAnalyticsRow struct {
	Key        string            `json:"key"`
	Dimensions map[string]string `json:"dimensions"`
	Value      float64           `json:"value"`
	Ratio      float64           `json:"ratio"`
}

// UnifiedAnalyticsResponse 统一日志多维统计分析响应。
type UnifiedAnalyticsResponse struct {
	ChartType           string               `json:"chart_type"`
	Metric              string               `json:"metric"`
	GroupBy             []string             `json:"group_by"`
	StepMs              int64                `json:"step_ms"`
	Series              []LogAnalyticsSeries `json:"series"`
	Rows                []LogAnalyticsRow    `json:"rows"`
	Total               float64              `json:"total"`
	Limited             bool                 `json:"limited"`
	LimitationReason    string               `json:"limitation_reason,omitempty"`
	SupportedDimensions []string             `json:"supported_dimensions"`
}

var (
	reSafeAnalyticsField = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	reAnalyticsDayStep   = regexp.MustCompile(`^(\d+)d$`)

	analyticsDimCanonical = map[string]string{
		"source": "source", "status": "status", "level": "status", "service": "service", "app": "service", "mw_app": "service",
		"host": "host", "node": "host", "namespace": "namespace", "ns": "namespace", "pod": "pod", "container": "container",
		"log_type": "log_type", "stream": "stream", "instance": "instance", "file": "file", "trace_id": "trace_id", "traceid": "trace_id",
	}
	vlogBaseSupportedDimensions = []string{"source", "status", "service", "host", "namespace", "pod", "container", "log_type", "stream", "instance", "file", "trace_id"}
	lokiSupportedDimensions     = []string{"namespace", "pod", "container", "service", "host", "stream"}
	lokiLabelByAnalyticsDim     = map[string]string{"namespace": "namespace", "pod": "pod", "container": "container", "service": "app", "host": "node_name", "stream": "stream"}
	vlogStaticDimFields         = map[string]string{"namespace": "kubernetes.pod_namespace", "pod": "kubernetes.pod_name", "container": "kubernetes.container_name", "stream": "stream", "log_type": "log_type", "instance": "instance", "file": "file", "trace_id": "trace_id"}
)

// Analytics 在 VictoriaLogs（精确 LogsQL | stats）或 Loki（流标签 count_over_time）上执行多维统计分析。
func (s *LogUnifiedService) Analytics(ctx context.Context, cluster string, req UnifiedAnalyticsRequest) (*UnifiedAnalyticsResponse, error) {
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, req.Query, nil, nil, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	normReq, step, err := normalizeAnalyticsRequest(req, start, end)
	if err != nil {
		return nil, err
	}
	logger.Debug("Unified logs analytics cluster=%s chart=%s metric=%s dims=%d", cluster, normReq.ChartType, normReq.Metric, len(normReq.GroupBy))

	stepMs := map[bool]int64{true: step.Milliseconds()}[normReq.ChartType == analyticsChartTimeseries]
	resp := &UnifiedAnalyticsResponse{
		ChartType: normReq.ChartType, Metric: normReq.Metric, GroupBy: normReq.GroupBy, StepMs: stepMs,
		Series: make([]LogAnalyticsSeries, 0), Rows: make([]LogAnalyticsRow, 0), SupportedDimensions: make([]string, 0),
	}
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if !incK8s && !incMW {
		return resp, nil
	}
	switch b := backend.(type) {
	case *VLogClient:
		resp.SupportedDimensions = append([]string(nil), vlogBaseSupportedDimensions...)
		return resp, s.runVLogAnalytics(ctx, b, parsed, normReq, start, end, step, resp)
	case *LokiClient:
		if !incK8s && incMW {
			if s.mwVLog == nil {
				return nil, fmt.Errorf("当前集群未配置中间件 VictoriaLogs 后端")
			}
			resp.SupportedDimensions = append([]string(nil), vlogBaseSupportedDimensions...)
			return resp, s.runVLogAnalytics(ctx, s.mwVLog, parsed, normReq, start, end, step, resp)
		}
		resp.SupportedDimensions = append([]string(nil), lokiSupportedDimensions...)
		return resp, s.runLokiAnalytics(ctx, b, parsed, normReq, start, end, step, resp)
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
}

func normalizeAnalyticsRequest(req UnifiedAnalyticsRequest, start, end time.Time) (UnifiedAnalyticsRequest, time.Duration, error) {
	chartType := firstNonEmptyString(strings.ToLower(strings.TrimSpace(req.ChartType)), analyticsChartTimeseries)
	if chartType != analyticsChartTimeseries && chartType != analyticsChartToplist && chartType != analyticsChartTable {
		return UnifiedAnalyticsRequest{}, 0, newKeywordValidationErrorf("不支持的 chart_type: %q", req.ChartType)
	}
	metric := firstNonEmptyString(strings.ToLower(strings.TrimSpace(req.Metric)), analyticsMetricCount)
	if metric != analyticsMetricCount && metric != analyticsMetricUniq {
		return UnifiedAnalyticsRequest{}, 0, newKeywordValidationErrorf("不支持的 metric: %q", req.Metric)
	}
	metricField := ""
	if metric == analyticsMetricUniq {
		var err error
		if metricField, err = normalizeAnalyticsDimName(req.MetricField); err != nil || metricField == "" {
			return UnifiedAnalyticsRequest{}, 0, newKeywordValidationErrorf("metric=uniq 时必须提供合法的 metric_field")
		}
	}
	groupBy := make([]string, 0, len(req.GroupBy))
	for _, rawDim := range req.GroupBy {
		dim, err := normalizeAnalyticsDimName(rawDim)
		if err != nil {
			return UnifiedAnalyticsRequest{}, 0, err
		}
		if dim != "" && !slices.Contains(groupBy, dim) {
			groupBy = append(groupBy, dim)
			if len(groupBy) > maxAnalyticsGroupBy {
				return UnifiedAnalyticsRequest{}, 0, newKeywordValidationErrorf("group_by 维度数量不能超过 %d 个", maxAnalyticsGroupBy)
			}
		}
	}
	step, err := resolveAnalyticsStep(req.Step, start, end)
	if err != nil {
		return UnifiedAnalyticsRequest{}, 0, err
	}
	return UnifiedAnalyticsRequest{
		Query: req.Query, Start: start, End: end, ChartType: chartType, GroupBy: groupBy,
		Metric: metric, MetricField: metricField, Step: req.Step,
		Limit: clampLimit(req.Limit, defaultAnalyticsLimit, maxAnalyticsLimit),
	}, step, nil
}

func normalizeAnalyticsDimName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasPrefix(trimmed, "@") {
		field := strings.TrimSpace(trimmed[1:])
		if field == "" || !reSafeAnalyticsField.MatchString(field) {
			return "", newKeywordValidationErrorf("动态分析字段名 %q 无效", raw)
		}
		return "@" + field, nil
	}
	if canon, ok := analyticsDimCanonical[strings.ToLower(trimmed)]; ok {
		return canon, nil
	}
	if !reSafeAnalyticsField.MatchString(trimmed) {
		return "", newKeywordValidationErrorf("分析维度名 %q 无效", raw)
	}
	return map[bool]string{false: trimmed, true: "@" + trimmed}[strings.Contains(trimmed, ".")], nil
}

func resolveAnalyticsStep(rawStep string, start, end time.Time) (time.Duration, error) {
	span, trimmed := end.Sub(start), strings.ToLower(strings.TrimSpace(rawStep))
	if trimmed == "" {
		return computeHistogramStep(span, 45), nil
	}
	var dur time.Duration
	var err error
	if m := reAnalyticsDayStep.FindStringSubmatch(trimmed); len(m) == 2 {
		var days int
		if days, err = strconv.Atoi(m[1]); err == nil && days > 0 {
			dur = time.Duration(days) * 24 * time.Hour
		}
	} else {
		dur, err = time.ParseDuration(trimmed)
	}
	if err != nil || dur <= 0 {
		return 0, newKeywordValidationErrorf("step 参数无效: %q", rawStep)
	}
	dur = max(dur, time.Second)
	if span > 0 && span/dur > 240 {
		dur = computeHistogramStep(span, 120)
	}
	return dur, nil
}

type analyticsStatsSlice struct {
	baseQL       string
	fixedDims    map[string]string
	isMW         bool
	isLoki       bool
	serviceField string
}
type analyticsTagged[T any] struct {
	item  T
	slice analyticsStatsSlice
}

func (s *LogUnifiedService) runVLogAnalytics(
	ctx context.Context, vc *VLogClient, parsed *UnifiedParsedQuery, req UnifiedAnalyticsRequest,
	start, end time.Time, step time.Duration, resp *UnifiedAnalyticsResponse,
) error {
	unifiedQL, err := parsed.BuildUnifiedVLogLogsQL()
	if err != nil {
		return err
	}
	slicesToRun, err := buildVLogAnalyticsSlices(parsed, req)
	if err != nil {
		return err
	}
	var dynFields []FieldValueHit
	var matOut []analyticsTagged[LokiMatrixSeries]
	var vecOut []analyticsTagged[LokiVectorSample]
	var runErr error
	runConcurrent(
		func() { dynFields, _ = vc.GetFieldNames(ctx, unifiedQL, start, end) },
		func() {
			if req.ChartType == analyticsChartTimeseries {
				matOut, runErr = execAnalyticsSlices(slicesToRun, func(sl analyticsStatsSlice) ([]LokiMatrixSeries, error) {
					return vc.QueryStatsRange(ctx, buildVLogStatsQuery(sl, req), start, end, step)
				})
			} else {
				vecOut, runErr = execAnalyticsSlices(slicesToRun, func(sl analyticsStatsSlice) ([]LokiVectorSample, error) {
					return vc.QueryStatsInstant(ctx, buildVLogStatsQuery(sl, req), start, end)
				})
			}
		},
	)
	if runErr != nil {
		return runErr
	}
	resp.SupportedDimensions = appendDynamicVLogDimensions(resp.SupportedDimensions, dynFields, 15)
	if req.ChartType == analyticsChartTimeseries {
		resp.Series, resp.Total = aggregateAnalyticsMatrix(matOut, req.GroupBy, buildHistogramGrid(start, end, step), step, req.Limit)
	} else {
		resp.Rows, resp.Total = aggregateAnalyticsVector(vecOut, req.GroupBy, req.Limit)
	}
	return nil
}

func execAnalyticsSlices[T any](slicesList []analyticsStatsSlice, fn func(analyticsStatsSlice) ([]T, error)) ([]analyticsTagged[T], error) {
	if len(slicesList) == 0 {
		return nil, nil
	}
	perSlice, errs, tasks := make([][]T, len(slicesList)), make([]error, len(slicesList)), make([]func(), len(slicesList))
	for i, sl := range slicesList {
		idx, item := i, sl
		tasks[i] = func() { perSlice[idx], errs[idx] = fn(item) }
	}
	runConcurrent(tasks...)
	var out []analyticsTagged[T]
	for i, err := range errs {
		if err != nil {
			return nil, err
		}
		for _, v := range perSlice[i] {
			out = append(out, analyticsTagged[T]{item: v, slice: slicesList[i]})
		}
	}
	return out, nil
}

func appendDynamicVLogDimensions(base []string, fieldNames []FieldValueHit, maxDyn int) []string {
	out, added := append([]string(nil), base...), 0
	for _, f := range fieldNames {
		if added >= maxDyn {
			break
		}
		if !isBuiltinOrK8sMetaField(f.Value) && vlogFieldToCatalogMap[f.Value] == "" {
			if dim := "@" + f.Value; !slices.Contains(out, dim) {
				out, added = append(out, dim), added+1
			}
		}
	}
	return out
}

func buildVLogAnalyticsSlices(parsed *UnifiedParsedQuery, req UnifiedAnalyticsRequest) ([]analyticsStatsSlice, error) {
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	needSplit := incK8s && incMW && (slices.Contains(req.GroupBy, "source") ||
		slices.Contains(req.GroupBy, "service") || slices.Contains(req.GroupBy, "host") ||
		(req.Metric == analyticsMetricUniq && (req.MetricField == "service" || req.MetricField == "host")))
	var sourceSlices []analyticsStatsSlice
	if needSplit || (incK8s && !incMW) || (!incK8s && incMW) {
		if incK8s {
			ql, err := parsed.BuildK8sLogsQL()
			if err != nil {
				return nil, err
			}
			sourceSlices = append(sourceSlices, analyticsStatsSlice{baseQL: ql, fixedDims: map[string]string{"source": LogSourceKubernetes}})
		}
		if incMW {
			ql, err := parsed.BuildMiddlewareLogsQL()
			if err != nil {
				return nil, err
			}
			sourceSlices = append(sourceSlices, analyticsStatsSlice{baseQL: ql, fixedDims: map[string]string{"source": LogSourceMiddleware}, isMW: true})
		}
	} else {
		ql, err := parsed.BuildUnifiedVLogLogsQL()
		if err != nil {
			return nil, err
		}
		sourceSlices = append(sourceSlices, analyticsStatsSlice{baseQL: ql, fixedDims: map[string]string{}})
	}
	if slices.Contains(req.GroupBy, "service") && req.Metric != analyticsMetricUniq {
		svcExpanded := make([]analyticsStatsSlice, 0, len(sourceSlices)*len(vlogK8sServiceFields))
		for _, sl := range sourceSlices {
			if sl.isMW {
				svcExpanded = append(svcExpanded, sl)
				continue
			}
			for j, f := range vlogK8sServiceFields {
				sliceQ := sl.baseQL
				for _, prev := range vlogK8sServiceFields[:j] {
					sliceQ = wrapLogsQLAnd(sliceQ, formatLogsQLFieldIdent(prev)+`:""`)
				}
				if j < len(vlogK8sServiceFields)-1 {
					sliceQ = wrapLogsQLAnd(sliceQ, formatLogsQLFieldIdent(f)+`:*`)
				}
				svcExpanded = append(svcExpanded, analyticsStatsSlice{
					baseQL:       sliceQ,
					fixedDims:    maps.Clone(sl.fixedDims),
					isMW:         sl.isMW,
					isLoki:       sl.isLoki,
					serviceField: f,
				})
			}
		}
		sourceSlices = svcExpanded
	}
	if !slices.Contains(req.GroupBy, "status") {
		return sourceSlices, nil
	}
	pos, neg := parsed.Facets["status"], parsed.ExcludedFacets["status"]
	var statuses []string
	for _, st := range []string{LogStatusError, LogStatusWarn, LogStatusInfo, LogStatusDebug, LogStatusOK} {
		if (len(pos) == 0 || slices.Contains(pos, st)) && !slices.Contains(neg, st) {
			statuses = append(statuses, st)
		}
	}
	expanded := make([]analyticsStatsSlice, 0, len(sourceSlices)*len(statuses))
	for _, sl := range sourceSlices {
		for _, st := range statuses {
			fixed := maps.Clone(sl.fixedDims)
			if fixed == nil {
				fixed = make(map[string]string, 1)
			}
			fixed["status"] = st
			expanded = append(expanded, analyticsStatsSlice{
				baseQL:       wrapLogsQLAnd(sl.baseQL, vlogStatusPartitionFilter(st)),
				fixedDims:    fixed,
				isMW:         sl.isMW,
				isLoki:       sl.isLoki,
				serviceField: sl.serviceField,
			})
		}
	}
	return expanded, nil
}

func vlogStatusPartitionFilter(status string) string {
	errF, warnF := buildLogsQLStatusFilter(LogStatusError), buildLogsQLStatusFilter(LogStatusWarn)
	dbgF, okF := buildLogsQLStatusFilter(LogStatusDebug), buildLogsQLStatusFilter(LogStatusOK)
	infoF := fmt.Sprintf("NOT ((%s) OR (%s) OR (%s) OR (%s))", errF, warnF, dbgF, okF)
	if f := map[string]string{
		LogStatusError: errF, LogStatusWarn: fmt.Sprintf("(%s) AND NOT (%s)", warnF, errF),
		LogStatusDebug: fmt.Sprintf("(%s) AND NOT (%s) AND NOT (%s)", dbgF, errF, warnF),
		LogStatusOK:    fmt.Sprintf("(%s) AND NOT (%s) AND NOT (%s)", okF, errF, warnF),
		LogStatusInfo:  infoF,
	}[status]; f != "" {
		return f
	}
	return infoF
}

func vlogFieldForDim(dim string, isMW bool, serviceField string) string {
	switch dim {
	case "source", "status":
		return ""
	case "service":
		if isMW {
			return "app"
		}
		return firstNonEmptyString(serviceField, "kubernetes.pod_labels.app")
	case "host":
		return map[bool]string{false: "kubernetes.pod_node_name", true: "host"}[isMW]
	default:
		if f, ok := vlogStaticDimFields[dim]; ok {
			return f
		}
		return strings.TrimPrefix(dim, "@")
	}
}

func buildVLogStatsQuery(sl analyticsStatsSlice, req UnifiedAnalyticsRequest) string {
	var byFields []string
	for _, dim := range req.GroupBy {
		if f := vlogFieldForDim(dim, sl.isMW, sl.serviceField); f != "" {
			if ident := formatLogsQLFieldIdent(f); !slices.Contains(byFields, ident) {
				byFields = append(byFields, ident)
			}
		}
	}
	agg := "count() as hits"
	if req.Metric == analyticsMetricUniq {
		mf := firstNonEmptyString(vlogFieldForDim(req.MetricField, sl.isMW, sl.serviceField), strings.TrimPrefix(req.MetricField, "@"))
		agg = fmt.Sprintf("count_uniq(%s) as hits", formatLogsQLFieldIdent(mf))
	}
	base := firstNonEmptyString(strings.TrimSpace(sl.baseQL), "*")
	if len(byFields) == 0 {
		return fmt.Sprintf("%s | stats %s", base, agg)
	}
	return fmt.Sprintf("%s | stats by (%s) %s", base, strings.Join(byFields, ", "), agg)
}

func (s *LogUnifiedService) runLokiAnalytics(
	ctx context.Context, lc *LokiClient, parsed *UnifiedParsedQuery, req UnifiedAnalyticsRequest,
	start, end time.Time, step time.Duration, resp *UnifiedAnalyticsResponse,
) error {
	if req.Metric == analyticsMetricUniq {
		resp.Limited, resp.LimitationReason = true, "Loki 后端仅支持日志条数计数（count），不支持跨字段全量去重（uniq）；请切换为 count 指标或使用 VictoriaLogs 集群"
		return nil
	}
	var unsupported, lokiLabels []string
	for _, dim := range req.GroupBy {
		if lbl, ok := lokiLabelByAnalyticsDim[dim]; ok {
			lokiLabels = append(lokiLabels, lbl)
		} else {
			unsupported = append(unsupported, dim)
		}
	}
	if len(unsupported) > 0 {
		resp.Limited = true
		resp.LimitationReason = fmt.Sprintf("Loki 后端仅原生支持对已索引流标签（namespace、pod、container、service/app、host/node_name、stream）分组聚合，不支持 %s；请改用支持维度或切换 VictoriaLogs 集群", strings.Join(unsupported, "、"))
		return nil
	}
	baseLQL, err := parsed.BuildK8sLogQL()
	if err != nil {
		return err
	}
	var mwSlices []analyticsStatsSlice
	if parsed.IncludesMiddleware() && s.mwVLog != nil {
		if mwQL, mErr := parsed.BuildMiddlewareLogsQL(); mErr == nil {
			mwSlices = []analyticsStatsSlice{{baseQL: mwQL, fixedDims: map[string]string{"source": LogSourceMiddleware}, isMW: true}}
		}
	}
	lokiSlice := analyticsStatsSlice{fixedDims: map[string]string{"source": LogSourceKubernetes}, isLoki: true}
	if req.ChartType == analyticsChartTimeseries {
		logql := buildLokiAnalyticsLogQL(baseLQL, lokiLabels, formatVLogStep(step), req.Limit)
		tagged, err := runDualLokiTagged(
			func() ([]LokiMatrixSeries, error) { return lc.QueryMetricRange(ctx, logql, start, end, step) },
			lokiSlice, mwSlices,
			func(sl analyticsStatsSlice) ([]LokiMatrixSeries, error) {
				return s.mwVLog.QueryStatsRange(ctx, buildVLogStatsQuery(sl, req), start, end, step)
			}, resp,
		)
		if err != nil {
			return err
		}
		resp.Series, resp.Total = aggregateAnalyticsMatrix(tagged, req.GroupBy, buildHistogramGrid(start, end, step), step, req.Limit)
		return nil
	}
	logql := buildLokiAnalyticsLogQL(baseLQL, lokiLabels, formatVLogStep(max(end.Sub(start), time.Minute)), req.Limit)
	tagged, err := runDualLokiTagged(
		func() ([]LokiVectorSample, error) { return lc.QueryMetricInstant(ctx, logql, end) },
		lokiSlice, mwSlices,
		func(sl analyticsStatsSlice) ([]LokiVectorSample, error) {
			return s.mwVLog.QueryStatsInstant(ctx, buildVLogStatsQuery(sl, req), start, end)
		}, resp,
	)
	if err != nil {
		return err
	}
	resp.Rows, resp.Total = aggregateAnalyticsVector(tagged, req.GroupBy, req.Limit)
	return nil
}

func runDualLokiTagged[T any](
	lokiFn func() ([]T, error), lokiSlice analyticsStatsSlice, mwSlices []analyticsStatsSlice,
	mwFn func(analyticsStatsSlice) ([]T, error), resp *UnifiedAnalyticsResponse,
) ([]analyticsTagged[T], error) {
	var lOut []T
	var mOut []analyticsTagged[T]
	var lErr, mErr error
	runConcurrent(
		func() { lOut, lErr = lokiFn() },
		func() {
			if len(mwSlices) > 0 {
				mOut, mErr = execAnalyticsSlices(mwSlices, mwFn)
			}
		},
	)
	if lErr != nil {
		return nil, lErr
	}
	out := make([]analyticsTagged[T], 0, len(lOut)+len(mOut))
	for _, it := range lOut {
		out = append(out, analyticsTagged[T]{item: it, slice: lokiSlice})
	}
	if len(mwSlices) > 0 && mErr != nil {
		resp.Limited, resp.LimitationReason = true, "中间件日志引擎暂不可达，当前仅展示 Kubernetes 日志聚合结果"
		return out, nil
	}
	return append(out, mOut...), nil
}

func buildLokiAnalyticsLogQL(baseLQL string, lokiLabels []string, rangeStr string, limit int) string {
	core := fmt.Sprintf("count_over_time(%s [%s])", baseLQL, rangeStr)
	if len(lokiLabels) == 0 {
		return fmt.Sprintf("sum(%s)", core)
	}
	return fmt.Sprintf("topk(%d, sum by (%s) (%s))", limit, strings.Join(lokiLabels, ", "), core)
}

func extractCanonicalDims(metric map[string]string, groupBy []string, slice analyticsStatsSlice) map[string]string {
	dims := make(map[string]string, len(groupBy))
	for _, dim := range groupBy {
		if v, ok := slice.fixedDims[dim]; ok {
			dims[dim] = v
		} else if slice.isLoki {
			if lbl, ok := lokiLabelByAnalyticsDim[dim]; ok {
				dims[dim] = strings.TrimSpace(metric[lbl])
			}
		} else if f := vlogFieldForDim(dim, slice.isMW, slice.serviceField); f != "" {
			dims[dim] = strings.TrimSpace(metric[f])
		}
	}
	return dims
}

func canonicalAnalyticsKey(groupBy []string, dims map[string]string) string {
	if len(groupBy) == 0 {
		return "全部"
	}
	parts := make([]string, len(groupBy))
	for i, dim := range groupBy {
		parts[i] = dim + "=" + dims[dim]
	}
	return strings.Join(parts, "|")
}

type analyticsAcc struct {
	key   string
	dims  map[string]string
	vals  map[int64]float64
	seen  map[int64]bool
	score float64
}

func upsertAnalyticsAcc(byKey map[string]*analyticsAcc, metric map[string]string, groupBy []string, slice analyticsStatsSlice, withGrid bool) *analyticsAcc {
	dims := extractCanonicalDims(metric, groupBy, slice)
	key := canonicalAnalyticsKey(groupBy, dims)
	entry := byKey[key]
	if entry == nil {
		entry = &analyticsAcc{key: key, dims: dims}
		if withGrid {
			entry.vals, entry.seen = make(map[int64]float64), make(map[int64]bool)
		}
		byKey[key] = entry
	}
	return entry
}

func sortAnalyticsAcc(byKey map[string]*analyticsAcc, limit int) []*analyticsAcc {
	sorted := make([]*analyticsAcc, 0, len(byKey))
	for _, a := range byKey {
		sorted = append(sorted, a)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].score != sorted[j].score {
			return sorted[i].score > sorted[j].score
		}
		return sorted[i].key < sorted[j].key
	})
	if limit > 0 && len(sorted) > limit {
		return sorted[:limit]
	}
	return sorted
}

func aggregateAnalyticsMatrix(
	items []analyticsTagged[LokiMatrixSeries], groupBy []string, grid []time.Time, step time.Duration, limit int,
) ([]LogAnalyticsSeries, float64) {
	gridSet := make(map[int64]bool, len(grid))
	for _, ts := range grid {
		gridSet[ts.UnixMilli()] = true
	}
	byKey, grandTotal := make(map[string]*analyticsAcc), 0.0
	for _, item := range items {
		entry := upsertAnalyticsAcc(byKey, item.item.Metric, groupBy, item.slice, true)
		for _, pt := range item.item.Values {
			bucketMs := pt.Timestamp.UTC().Truncate(step).UnixMilli()
			if len(gridSet) > 0 && !gridSet[bucketMs] {
				continue
			}
			entry.vals[bucketMs] += pt.Value
			entry.seen[bucketMs] = true
			entry.score += pt.Value
			grandTotal += pt.Value
		}
	}
	sorted := sortAnalyticsAcc(byKey, limit)
	out := make([]LogAnalyticsSeries, 0, len(sorted))
	for _, a := range sorted {
		pts := make([]LogAnalyticsPoint, 0, len(grid))
		for _, ts := range grid {
			if ms := ts.UnixMilli(); a.seen[ms] {
				v := a.vals[ms]
				pts = append(pts, LogAnalyticsPoint{Timestamp: ts, Value: &v})
			} else {
				pts = append(pts, LogAnalyticsPoint{Timestamp: ts, Value: nil})
			}
		}
		out = append(out, LogAnalyticsSeries{Key: a.key, Labels: a.dims, Total: a.score, Points: pts})
	}
	return out, grandTotal
}

func aggregateAnalyticsVector(items []analyticsTagged[LokiVectorSample], groupBy []string, limit int) ([]LogAnalyticsRow, float64) {
	byKey, grandTotal := make(map[string]*analyticsAcc), 0.0
	for _, item := range items {
		entry := upsertAnalyticsAcc(byKey, item.item.Metric, groupBy, item.slice, false)
		entry.score += item.item.Value
		grandTotal += item.item.Value
	}
	sorted := sortAnalyticsAcc(byKey, limit)
	rows := make([]LogAnalyticsRow, 0, len(sorted))
	for _, a := range sorted {
		ratio := 0.0
		if grandTotal > 0 {
			ratio = a.score / grandTotal
		}
		rows = append(rows, LogAnalyticsRow{Key: a.key, Dimensions: a.dims, Value: a.score, Ratio: ratio})
	}
	return rows, grandTotal
}
