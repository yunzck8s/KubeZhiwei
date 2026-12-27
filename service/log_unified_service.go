package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/config"

)

const (
	lokiFacetSampleLimit = 500
	lokiMWSampleLimit    = 200
	maxFieldSearchRunes  = 128
)

// LogUnified 全局跨引擎统一日志查询服务实例。
var LogUnified *LogUnifiedService

// LogUnifiedService 聚合 VictoriaLogs 与 Grafana Loki 的统一日志门面服务。
type LogUnifiedService struct {
	resolver         *LogBackendResolver
	mwVLog           *VLogClient
	aiChecker        func() bool
	mwProbeMu        sync.Mutex
	mwProbeAt        time.Time
	mwProbeAvailable bool
}

// InitLogUnifiedService 初始化全局统一日志服务（复用 LogQuery 的后端探测缓存与 VLog 中间件配置）。
func InitLogUnifiedService(cfg *config.LogOOMAutoDumpConfig) {
	var snapshot config.LogOOMAutoDumpConfig
	if cfg != nil {
		snapshot = *cfg
	}
	config.ApplyLogOOMAutoDumpDefaults(&snapshot)
	resolver := NewLogBackendResolver(&snapshot)
	if LogQuery != nil && LogQuery.Resolver() != nil {
		resolver = LogQuery.Resolver()
	}
	LogUnified = NewLogUnifiedService(resolver, nil)
}

// NewLogUnifiedService 创建可注入依赖的统一日志服务实例（便于单测传入 fake resolver 与桩服务）。
func NewLogUnifiedService(resolver *LogBackendResolver, mwVLog *VLogClient) *LogUnifiedService {
	return &LogUnifiedService{resolver: resolver, mwVLog: mwVLog, aiChecker: defaultHasAINLQ}
}

func defaultHasAINLQ() bool {
	return HasDirectLLMCredentials()
}

func runConcurrent(tasks ...func()) {
	var wg sync.WaitGroup
	for _, fn := range tasks {
		if fn != nil {
			wg.Add(1)
			go func(f func()) { defer wg.Done(); f() }(fn)
		}
	}
	wg.Wait()
}

func (s *LogUnifiedService) prepareRequest(ctx context.Context, cluster, q string, extraExpr *KeywordExprNode, extraExcludes []string, start, end time.Time) (*UnifiedParsedQuery, LogQueryBackend, time.Time, time.Time, error) {
	if s == nil || s.resolver == nil {
		return nil, nil, time.Time{}, time.Time{}, fmt.Errorf("统一日志服务未初始化")
	}
	parsed, err := ParseUnifiedLogDSL(q, extraExpr, extraExcludes)
	if err != nil {
		return nil, nil, time.Time{}, time.Time{}, err
	}
	sTime, eTime, err := normalizeTimeWindow(start, end, 15*time.Minute)
	if err != nil {
		return nil, nil, time.Time{}, time.Time{}, err
	}
	backend, err := s.resolver.ResolveForCluster(ctx, K8s.Normalize(strings.TrimSpace(cluster)))
	return parsed, backend, sTime, eTime, err
}

func (s *LogUnifiedService) probeMiddlewareVLog(ctx context.Context) bool {
	if s == nil || s.mwVLog == nil {
		return false
	}
	s.mwProbeMu.Lock()
	cached, prev := !s.mwProbeAt.IsZero() && time.Since(s.mwProbeAt) < 30*time.Second, s.mwProbeAvailable
	s.mwProbeMu.Unlock()
	if cached {
		return prev
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok := s.mwVLog.TestConnection(probeCtx) == nil
	s.mwProbeMu.Lock()
	s.mwProbeAt, s.mwProbeAvailable = time.Now(), ok
	s.mwProbeMu.Unlock()
	return ok
}

// GetMeta 查询指定集群的日志后端类型、中间件 VLog 可用性与统一查询能力矩阵。
func (s *LogUnifiedService) GetMeta(ctx context.Context, cluster string) (*UnifiedLogMeta, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("统一日志服务未初始化")
	}
	cluster = K8s.Normalize(strings.TrimSpace(cluster))
	backend, err := s.resolver.ResolveForCluster(ctx, cluster)
	if err != nil {
		return nil, err
	}
	isVLog := backend.Type() == BackendVLogCluster
	return &UnifiedLogMeta{
		Cluster: cluster, PrimaryBackend: string(backend.Type()), MiddlewareVLogAvailable: isVLog || s.probeMiddlewareVLog(ctx),
		Capabilities: UnifiedLogCapabilities{ExactFacets: isVLog, ExactHistogram: true, NativeTail: true, DynamicFieldAnalytics: isVLog, AINLQAvailable: s.aiChecker != nil && s.aiChecker()},
	}, nil
}

// Query 执行跨源、跨引擎统一日志检索与游标分页。
func (s *LogUnifiedService) Query(ctx context.Context, cluster string, req UnifiedQueryRequest) (*UnifiedQueryResponse, error) {
	started := time.Now()
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, req.Query, req.KeywordExpr, req.Excludes, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	limit := clampLimit(req.Limit, 200, 1000)
	cursorTs, cursorSkip, err := parseUnifiedCursor(req.Cursor)
	if err != nil {
		return nil, err
	}
	resp := &UnifiedQueryResponse{Entries: make([]*UnifiedLogEntry, 0), Backend: string(backend.Type()), SourcesQueried: make([]string, 0, 2), Warnings: make([]string, 0)}
	queryEnd, incK8s, incMW := end, parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if (!incK8s && !incMW) || (!cursorTs.IsZero() && cursorTs.Before(start)) {
		resp.TookMs = time.Since(started).Milliseconds()
		return resp, nil
	}
	if !cursorTs.IsZero() && cursorTs.Before(queryEnd) {
		queryEnd = cursorTs.Add(time.Nanosecond)
	}
	fetchLimit := limit + 1 + cursorSkip
	var entries []*UnifiedLogEntry
	switch b := backend.(type) {
	case *VLogClient:
		var logsQL string
		if logsQL, err = parsed.BuildUnifiedVLogLogsQL(); err != nil {
			return nil, err
		}
		if entries, err = b.QueryUnified(ctx, fmt.Sprintf("%s | sort by (_time) desc limit %d", logsQL, fetchLimit), start, queryEnd, fetchLimit); err != nil {
			return nil, err
		}
		if incK8s {
			resp.SourcesQueried = append(resp.SourcesQueried, LogSourceKubernetes)
		}
		if incMW {
			resp.SourcesQueried = append(resp.SourcesQueried, LogSourceMiddleware)
		}
	case *LokiClient:
		if entries, err = s.queryLokiWithMiddleware(ctx, b, parsed, start, queryEnd, fetchLimit, resp); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
	resp.Entries, resp.HasMore, resp.NextCursor = paginateUnifiedEntries(entries, cursorTs, cursorSkip, limit)
	resp.Total, resp.TookMs = len(resp.Entries), time.Since(started).Milliseconds()
	return resp, nil
}

func (s *LogUnifiedService) queryLokiWithMiddleware(ctx context.Context, loki *LokiClient, parsed *UnifiedParsedQuery, start, end time.Time, fetchLimit int, resp *UnifiedQueryResponse) ([]*UnifiedLogEntry, error) {
	var k8sEntries, mwEntries []*UnifiedLogEntry
	incK8s, incMW, mwErr, err := runDualLokiAndMW(parsed, s.mwVLog,
		func(lql string) (e error) {
			k8sEntries, e = loki.QueryUnifiedWithDir(ctx, lql, start, end, fetchLimit, "BACKWARD")
			return
		},
		func(mwQL string) (e error) {
			mwEntries, e = s.mwVLog.QueryUnified(ctx, fmt.Sprintf("%s | sort by (_time) desc limit %d", mwQL, fetchLimit), start, end, fetchLimit)
			return
		},
	)
	if err != nil {
		return nil, err
	}
	if incK8s {
		resp.SourcesQueried = append(resp.SourcesQueried, LogSourceKubernetes)
	}
	if incMW && s.mwVLog != nil {
		if mwErr != nil {
			resp.Warnings = append(resp.Warnings, "中间件日志引擎暂不可达，已降级仅展示 Kubernetes 日志")
		} else {
			resp.SourcesQueried = append(resp.SourcesQueried, LogSourceMiddleware)
		}
	}
	merged := append(append(make([]*UnifiedLogEntry, 0, len(k8sEntries)+len(mwEntries)), k8sEntries...), mwEntries...)
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Timestamp.After(merged[j].Timestamp) })
	return merged, nil
}

// Histogram 返回按对齐时间步长分桶的多状态时间分布直方图。
func (s *LogUnifiedService) Histogram(ctx context.Context, cluster, q string, start, end time.Time, buckets int) (*UnifiedHistogramResponse, error) {
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, q, nil, nil, start, end)
	if err != nil {
		return nil, err
	}
	step := computeHistogramStep(end.Sub(start), buckets)
	grid, pos, neg := buildHistogramGrid(start, end, step), parsed.Facets["status"], parsed.ExcludedFacets["status"]
	needErr := (len(pos) == 0 || slices.Contains(pos, LogStatusError)) && !slices.Contains(neg, LogStatusError)
	needWarn := (len(pos) == 0 || slices.Contains(pos, LogStatusWarn)) && !slices.Contains(neg, LogStatusWarn)
	totMap, errMap, warnMap := map[int64]int64{}, map[int64]int64{}, map[int64]int64{}

	switch b := backend.(type) {
	case *VLogClient:
		if parsed.IncludesKubernetes() || parsed.IncludesMiddleware() {
			var baseQL string
			if baseQL, err = parsed.BuildUnifiedVLogLogsQL(); err != nil {
				return nil, err
			}
			if totMap, errMap, warnMap, err = queryVLogHistogramMaps(ctx, b, baseQL, start, end, step, needErr, needWarn); err != nil {
				return nil, err
			}
		}
	case *LokiClient:
		var lTot, lErr, lWarn, mTot, mErr, mWarn map[int64]int64
		_, _, _, err = runDualLokiAndMW(parsed, s.mwVLog,
			func(_ string) (e error) {
				lTot, lErr, lWarn, e = queryLokiHistogramMaps(ctx, b, parsed, start, end, step, needErr, needWarn)
				return
			},
			func(mwQL string) (e error) {
				mTot, mErr, mWarn, e = queryVLogHistogramMaps(ctx, s.mwVLog, mwQL, start, end, step, needErr, needWarn)
				return
			},
		)
		if err != nil {
			return nil, err
		}
		for _, pair := range [][3]map[int64]int64{{totMap, lTot, mTot}, {errMap, lErr, mErr}, {warnMap, lWarn, mWarn}} {
			for _, src := range pair[1:] {
				for k, v := range src {
					pair[0][k] += v
				}
			}
		}
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
	outBuckets, grandTotal := make([]HistogramBucket, 0, len(grid)), int64(0)
	for _, ts := range grid {
		k := ts.UnixMilli()
		tot, ec, wc := totMap[k], errMap[k], warnMap[k]
		if !needErr && !needWarn && len(pos) == 0 {
			ec, wc = 0, 0
		} else if slices.Equal(pos, []string{LogStatusError}) {
			ec, wc = tot, 0
		} else if slices.Equal(pos, []string{LogStatusWarn}) {
			ec, wc = 0, tot
		}
		ec, wc = min(ec, tot), min(wc, tot-min(ec, tot))
		grandTotal += tot
		outBuckets = append(outBuckets, HistogramBucket{Timestamp: ts, Total: tot, Error: ec, Warn: wc, Info: tot - ec - wc})
	}
	return &UnifiedHistogramResponse{StepMs: step.Milliseconds(), Buckets: outBuckets, Total: grandTotal, Accuracy: "exact"}, nil
}

// Facets 返回左侧各维度候选计数（VictoriaLogs 精确统计；Loki 采样估算）及 ERROR 异常聚簇洞察。
func (s *LogUnifiedService) Facets(ctx context.Context, cluster, q string, start, end time.Time, limit int) (*UnifiedFacetsResponse, error) {
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, q, nil, nil, start, end)
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit, 10, 50)
	switch b := backend.(type) {
	case *VLogClient:
		return facetsVLog(ctx, b, parsed, start, end, limit)
	case *LokiClient:
		samples, lErr := queryLokiFacetSamples(ctx, b, s.mwVLog, parsed, start, end)
		if lErr != nil {
			return nil, lErr
		}
		return aggregateSampledFacets(samples, limit), nil
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
}

var (
	vlogFacetDimSpecs = []vlogDimSpec{
		{key: "pod", k8sFields: []string{"kubernetes.pod_name"}},
		{key: "service", k8sFields: vlogK8sServiceFields, mwField: "app"},
		{key: "host", k8sFields: []string{"kubernetes.pod_node_name"}, mwField: "host"},
		{key: "namespace", k8sFields: []string{"kubernetes.pod_namespace"}},
		{key: "container", k8sFields: []string{"kubernetes.container_name"}},
		{key: "log_type", mwField: "log_type"},
	}
	facetGroupMeta = [][2]string{
		{"source", "日志来源"}, {"status", "日志级别"}, {"service", "服务名"}, {"host", "节点 / 主机"},
		{"namespace", "命名空间"}, {"pod", "Pod"}, {"container", "容器"}, {"log_type", "日志类型"},
	}
)

func buildVLogStatusHits(c vlogStatusCounts) []FieldValueHit {
	out := make([]FieldValueHit, 0, 5)
	for _, h := range []FieldValueHit{
		{LogStatusError, c.err}, {LogStatusWarn, c.warn}, {LogStatusInfo, max(0, c.total-c.err-c.warn-c.dbg-c.ok)},
		{LogStatusDebug, c.dbg}, {LogStatusOK, c.ok},
	} {
		if h.Hits > 0 {
			out = append(out, h)
		}
	}
	return out
}

func facetsVLog(ctx context.Context, vc *VLogClient, parsed *UnifiedParsedQuery, start, end time.Time, limit int) (*UnifiedFacetsResponse, error) {
	resp := &UnifiedFacetsResponse{Accuracy: "exact", Facets: make([]UnifiedFacetGroup, 0), Outliers: make([]OutlierInsight, 0)}
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if !incK8s && !incMW {
		return resp, nil
	}
	baseQL, err := parsed.BuildUnifiedVLogLogsQL()
	if err != nil {
		return nil, err
	}
	sem := make(chan struct{}, vlogFacetMaxConcurrency)
	var counts vlogStatusCounts
	var countErr error
	var dimMap map[string][]FieldValueHit
	var fieldNames []FieldValueHit
	runConcurrent(
		func() {
			counts, countErr = queryVLogStatusCounts(ctx, vc, baseQL, parsed, incK8s, incMW, sem, start, end)
		},
		func() {
			dimMap, err = fetchVLogDimMap(ctx, vc, baseQL, incK8s, incMW, sem, start, end, limit, vlogFacetDimSpecs)
		},
		func() {
			runConcurrentWithSem(sem, func() { fieldNames, _ = vc.GetFieldNames(ctx, baseQL, start, end) })
		},
	)
	if err := errors.Join(countErr, err); err != nil {
		return nil, err
	}
	resp.Total = counts.total
	if incK8s && counts.total-counts.mw > 0 {
		dimMap["source"] = append(dimMap["source"], FieldValueHit{LogSourceKubernetes, counts.total - counts.mw})
	}
	if incMW && counts.mw > 0 {
		dimMap["source"] = append(dimMap["source"], FieldValueHit{LogSourceMiddleware, counts.mw})
	}
	dimMap["status"] = buildVLogStatusHits(counts)
	for _, g := range facetGroupMeta {
		resp.Facets = append(resp.Facets, buildFacetGroup(g[0], g[1], dimMap[g[0]]))
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var dynNames []string
	var dynTasks []func()
	dynHits := make([][]FieldValueHit, 0, 5)
	for _, fn := range fieldNames {
		if len(dynNames) >= 5 || isBuiltinOrK8sMetaField(fn.Value) {
			continue
		}
		idx, f := len(dynNames), fn.Value
		dynNames, dynHits = append(dynNames, f), append(dynHits, nil)
		dynTasks = append(dynTasks, func() { dynHits[idx], _ = vc.GetFieldValuesWindow(ctx, baseQL, f, start, end, limit) })
	}
	runConcurrentWithSem(sem, dynTasks...)
	for i, name := range dynNames {
		if g := buildFacetGroup("@"+name, name, dynHits[i]); len(g.Values) > 0 {
			resp.Facets = append(resp.Facets, g)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if counts.err >= 5 {
		var errDims map[string][]FieldValueHit
		if parsed != nil && slices.Equal(parsed.Facets["status"], []string{LogStatusError}) && len(parsed.ExcludedFacets["status"]) == 0 {
			errDims = dimMap
		} else {
			errIncK8s := incK8s && counts.total > counts.mw
			errIncMW := incMW && counts.mw > 0
			if !errIncK8s && !errIncMW {
				errIncK8s, errIncMW = incK8s, incMW
			}
			errDims, err = fetchVLogDimMap(ctx, vc, wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusError)), errIncK8s, errIncMW, sem, start, end, 5, vlogFacetDimSpecs[:4])
			if err != nil {
				return nil, err
			}
		}
		resp.Outliers = detectOutliersFromDimHits(counts.err, []dimHitsPair{
			{"pod", "Pod", errDims["pod"]}, {"service", "服务", errDims["service"]}, {"host", "节点", errDims["host"]}, {"namespace", "命名空间", errDims["namespace"]},
		})
	}
	return resp, nil
}

var vlogFieldToCatalogMap = map[string]string{
	"kubernetes.pod_namespace": "namespace", "kubernetes.pod_name": "pod", "kubernetes.container_name": "container",
	"kubernetes.pod_node_name": "host", "host": "host", "kubernetes.pod_labels.app": "service",
	"kubernetes.pod_labels.app.kubernetes.io/name": "service", "kubernetes.pod_labels.k8s-app": "service", "app": "service", "stream": "stream", "log_type": "log_type", "instance": "instance", "file": "file", "trace_id": "trace_id", "traceId": "trace_id", "traceID": "trace_id",
}

// Fields 返回统一查询可用字段目录及指定字段的候选取值。
func (s *LogUnifiedService) Fields(ctx context.Context, cluster, field, q string, start, end time.Time, limit int) (*UnifiedFieldsResponse, error) {
	return s.FieldsWithSearch(ctx, cluster, field, "", q, start, end, limit)
}

// FieldsWithSearch 返回统一查询可用字段目录及指定字段经大小写不敏感子串过滤后的候选取值。
func (s *LogUnifiedService) FieldsWithSearch(ctx context.Context, cluster, field, search, q string, start, end time.Time, limit int) (*UnifiedFieldsResponse, error) {
	trimmedSearch := strings.TrimSpace(search)
	if utf8.RuneCountInString(trimmedSearch) > maxFieldSearchRunes {
		return nil, newKeywordValidationErrorf("search 参数长度不能超过 %d 字符", maxFieldSearchRunes)
	}
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, q, nil, nil, start, end)
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit, 20, 200)
	cleanField := strings.TrimPrefix(strings.TrimSpace(field), "@")
	if canon, ok := canonicalFacetAliases[strings.ToLower(cleanField)]; ok {
		cleanField = map[bool]string{false: canon, true: "namespace"}[canon == "ns"]
	}
	switch b := backend.(type) {
	case *VLogClient:
		baseQL, err := parsed.BuildUnifiedVLogLogsQL()
		if err != nil {
			return nil, err
		}
		fields, values, err := queryVLogFields(ctx, b, baseQL, parsed, parsed.IncludesKubernetes(), parsed.IncludesMiddleware(), cleanField, trimmedSearch, start, end, limit)
		if err != nil {
			return nil, err
		}
		return &UnifiedFieldsResponse{Fields: fields, Values: values}, nil
	case *LokiClient:
		return s.fieldsForLokiCluster(ctx, b, parsed, cleanField, trimmedSearch, start, end, limit)
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
}

func queryVLogFields(ctx context.Context, vc *VLogClient, baseQL string, parsed *UnifiedParsedQuery, incK8s, incMW bool, cleanField, search string, start, end time.Time, limit int) ([]UnifiedFieldInfo, []FieldValueHit, error) {
	fields, hitIndex := defaultUnifiedFieldCatalog()
	if names, fErr := vc.GetFieldNames(ctx, baseQL, start, end); fErr == nil {
		for _, n := range names {
			if idx, ok := hitIndex[vlogFieldToCatalogMap[n.Value]]; ok {
				fields[idx].Hits += n.Hits
			} else if vlogFieldToCatalogMap[n.Value] == "" && !isBuiltinOrK8sMetaField(n.Value) {
				fields = append(fields, UnifiedFieldInfo{Name: "@" + n.Value, Label: n.Value, Kind: "dynamic", Hits: n.Hits})
			}
		}
	}
	values := make([]FieldValueHit, 0)
	if cleanField != "" {
		var err error
		if values, err = vlogFieldValuesForName(ctx, vc, baseQL, parsed, incK8s, incMW, cleanField, search, start, end, limit); err != nil {
			return nil, nil, err
		}
	}
	return fields, values, nil
}

func mergeUnifiedFieldCatalog(base, extra []UnifiedFieldInfo) []UnifiedFieldInfo {
	out := append([]UnifiedFieldInfo(nil), base...)
	idxByName := make(map[string]int, len(out))
	for i, f := range out {
		idxByName[f.Name] = i
	}
	for _, f := range extra {
		if idx, ok := idxByName[f.Name]; ok {
			out[idx].Hits += f.Hits
		} else {
			idxByName[f.Name] = len(out)
			out = append(out, f)
		}
	}
	return out
}

func (s *LogUnifiedService) fieldsForLokiCluster(ctx context.Context, lc *LokiClient, parsed *UnifiedParsedQuery, cleanField, search string, start, end time.Time, limit int) (*UnifiedFieldsResponse, error) {
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if !incK8s && !incMW {
		fields, _ := defaultUnifiedFieldCatalog()
		return &UnifiedFieldsResponse{Fields: fields, Values: make([]FieldValueHit, 0)}, nil
	}
	if !incK8s && incMW {
		if s.mwVLog == nil {
			fields, _ := defaultUnifiedFieldCatalog()
			return &UnifiedFieldsResponse{Fields: fields, Values: make([]FieldValueHit, 0)}, nil
		}
		mwQL, err := parsed.BuildMiddlewareLogsQL()
		if err != nil {
			return nil, err
		}
		fields, values, err := queryVLogFields(ctx, s.mwVLog, mwQL, parsed, false, true, cleanField, search, start, end, limit)
		if err != nil {
			return nil, err
		}
		return &UnifiedFieldsResponse{Fields: fields, Values: values}, nil
	}
	var lokiFields, mwFields []UnifiedFieldInfo
	var lokiVals, mwVals []FieldValueHit
	var lokiErr, mwErr error
	tasks := []func(){
		func() {
			lokiFields, lokiVals, lokiErr = queryLokiFieldsSample(ctx, lc, parsed, cleanField, search, start, end, limit)
		},
	}
	if incMW && s.mwVLog != nil {
		tasks = append(tasks, func() {
			mwQL, qErr := parsed.BuildMiddlewareLogsQL()
			if qErr != nil {
				mwErr = qErr
				return
			}
			mwFields, mwVals, mwErr = queryVLogFields(ctx, s.mwVLog, mwQL, parsed, false, true, cleanField, search, start, end, limit)
		})
	}
	runConcurrent(tasks...)
	if lokiErr != nil {
		return nil, lokiErr
	}
	if incMW && s.mwVLog != nil && mwErr == nil {
		lokiFields = mergeUnifiedFieldCatalog(lokiFields, mwFields)
		lokiVals = mergeFieldValueHits(limit, lokiVals, mwVals)
	}
	return &UnifiedFieldsResponse{Fields: lokiFields, Values: lokiVals}, nil
}


var histogramCleanSteps = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second, 20 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}

func computeHistogramStep(span time.Duration, requested int) time.Duration {
	if requested <= 0 {
		requested = 45
	}
	requested = min(max(requested, 10), 120)
	if span <= time.Second {
		return time.Second
	}
	target, fallback := span/time.Duration(requested), 24*time.Hour
	for _, s := range histogramCleanSteps {
		if s < target {
			continue
		}
		if fallback == 24*time.Hour {
			fallback = s
		}
		if int(span/s) <= requested {
			return s
		}
	}
	return fallback
}

func buildHistogramGrid(start, end time.Time, step time.Duration) (grid []time.Time) {
	for cur, e := start.UTC().Truncate(step), end.UTC().Truncate(step); !cur.After(e); cur = cur.Add(step) {
		grid = append(grid, cur)
	}
	return grid
}

type dimHitsPair struct {
	dim, label string
	hits       []FieldValueHit
}

func buildFacetGroup(key, label string, hits []FieldValueHit) UnifiedFacetGroup {
	vals := make([]UnifiedFacetValue, 0, len(hits))
	for _, h := range hits {
		if strings.TrimSpace(h.Value) != "" {
			vals = append(vals, UnifiedFacetValue{Value: h.Value, Count: h.Hits})
		}
	}
	return UnifiedFacetGroup{Key: key, Label: label, Values: vals}
}

func detectOutliersFromDimHits(totalErr int64, dims []dimHitsPair) []OutlierInsight {
	out := make([]OutlierInsight, 0)
	for _, d := range dims {
		if totalErr >= 5 && len(d.hits) > 0 && d.hits[0].Hits > 0 && d.hits[0].Value != "" {
			errCount := min(totalErr, d.hits[0].Hits)
			share := min(1.0, float64(errCount)/float64(totalErr))
			if share >= 0.50 {
				out = append(out, OutlierInsight{Dimension: d.dim, Value: d.hits[0].Value, ErrorCount: errCount, TotalErrorCount: totalErr, Share: math.Round(share*10000) / 10000, Message: fmt.Sprintf("%.0f%% 的 ERROR 来自 %s %s", share*100, d.label, d.hits[0].Value)})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Share > out[j].Share })
	return out
}

func mergeFieldValueHits(limit int, lists ...[]FieldValueHit) []FieldValueHit {
	m := map[string]int64{}
	for _, list := range lists {
		for _, h := range list {
			if strings.TrimSpace(h.Value) != "" {
				m[h.Value] += h.Hits
			}
		}
	}
	return sortedFieldHitsFromMap(m, limit)
}

func aggregateSampledFacets(samples []*UnifiedLogEntry, limit int) *UnifiedFacetsResponse {
	resp := &UnifiedFacetsResponse{Accuracy: "sampled", SampleSize: len(samples), Total: int64(len(samples)), Facets: make([]UnifiedFacetGroup, 0), Outliers: make([]OutlierInsight, 0)}
	dims, errDims, dynCounts, dynTotals := map[string]map[string]int64{}, map[string]map[string]int64{}, map[string]map[string]int64{}, map[string]int64{}
	var errTotal int64
	inc := func(m map[string]map[string]int64, dim, val string) {
		if val == "" {
			return
		}
		if m[dim] == nil {
			m[dim] = map[string]int64{}
		}
		m[dim][val]++
	}
	for _, e := range samples {
		if e == nil {
			continue
		}
		for _, g := range facetGroupMeta {
			inc(dims, g[0], extractEntryFieldValue(e, g[0]))
		}
		if e.Status == LogStatusError {
			errTotal++
			for _, d := range []string{"pod", "service", "host", "namespace"} {
				inc(errDims, d, extractEntryFieldValue(e, d))
			}
		}
		for k, v := range e.Fields {
			if !isBuiltinOrK8sMetaField(k) && v != "" {
				inc(dynCounts, k, v)
				dynTotals[k]++
			}
		}
	}
	for _, g := range facetGroupMeta {
		resp.Facets = append(resp.Facets, buildFacetGroup(g[0], g[1], sortedFieldHitsFromMap(dims[g[0]], limit)))
	}
	for _, d := range sortedFieldHitsFromMap(dynTotals, 5) {
		resp.Facets = append(resp.Facets, buildFacetGroup("@"+d.Value, d.Value, sortedFieldHitsFromMap(dynCounts[d.Value], limit)))
	}
	resp.Outliers = detectOutliersFromDimHits(errTotal, []dimHitsPair{
		{"pod", "Pod", sortedFieldHitsFromMap(errDims["pod"], 5)}, {"service", "服务", sortedFieldHitsFromMap(errDims["service"], 5)},
		{"host", "节点", sortedFieldHitsFromMap(errDims["host"], 5)}, {"namespace", "命名空间", sortedFieldHitsFromMap(errDims["namespace"], 5)},
	})
	return resp
}

func filterFieldHitsBySearch(hits []FieldValueHit, search string) []FieldValueHit {
	trimmed := strings.ToLower(strings.TrimSpace(search))
	if trimmed == "" || len(hits) == 0 {
		return hits
	}
	out := make([]FieldValueHit, 0, len(hits))
	for _, h := range hits {
		if strings.Contains(strings.ToLower(h.Value), trimmed) {
			out = append(out, h)
		}
	}
	return out
}

func vlogFieldValuesForName(ctx context.Context, vc *VLogClient, baseQL string, parsed *UnifiedParsedQuery, incK8s, incMW bool, cleanField, search string, start, end time.Time, limit int) ([]FieldValueHit, error) {
	if cleanField == "source" {
		tot, mw, err := queryVLogSourceCounts(ctx, vc, baseQL, incK8s, incMW, nil, start, end)
		if err != nil {
			return nil, err
		}
		hits := filterFieldHitsBySearch(sortedFieldHitsFromMap(map[string]int64{LogSourceKubernetes: max(0, tot-mw), LogSourceMiddleware: mw}, 0), search)
		if limit > 0 && len(hits) > limit {
			hits = hits[:limit]
		}
		return hits, nil
	}
	if cleanField == "status" {
		counts, err := queryVLogStatusCounts(ctx, vc, baseQL, parsed, incK8s, incMW, nil, start, end)
		if err != nil {
			return nil, err
		}
		hits := filterFieldHitsBySearch(mergeFieldValueHits(0, buildVLogStatusHits(counts)), search)
		if limit > 0 && len(hits) > limit {
			hits = hits[:limit]
		}
		return hits, nil
	}
	if idx := slices.IndexFunc(vlogFacetDimSpecs, func(sp vlogDimSpec) bool { return sp.key == cleanField }); idx >= 0 {
		sp := vlogFacetDimSpecs[idx]
		dims, err := fetchVLogDimMapSearch(ctx, vc, baseQL, incK8s, incMW, nil, start, end, limit, search, []vlogDimSpec{sp})
		if err != nil {
			return nil, err
		}
		return dims[cleanField], nil
	}
	return vc.GetFieldValuesWindowSearch(ctx, baseQL, cleanField, search, start, end, limit)
}
