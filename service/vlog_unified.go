package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wonderivan/logger"
)

const vlogFacetMaxConcurrency = 4

// 使用 VictoriaLogs 倒排词索引与字段精确集合过滤（禁止在内置高频状态筛选项中使用 _msg:~ 全表正则）；各分级以同一套常量互相排斥
const (
	logsQLErrorLevels   = `"error","err","fatal","panic","critical","crit","emerg","alert","severe","emergency","dpanic","ERROR","ERR","FATAL","PANIC","CRITICAL","CRIT","EMERG","ALERT","SEVERE","EMERGENCY","DPANIC","Error","Err","Fatal","Panic","Critical","Crit","Emerg","Emergency","Alert","Severe","DPanic"`
	logsQLErrorMsgWords = `ERROR OR error OR Error OR FATAL OR fatal OR Fatal OR PANIC OR panic OR Panic OR CRITICAL OR critical OR Critical OR OutOfMemoryError OR OOMKilled OR CrashLoopBackOff OR SIGKILL OR Exception OR NullPointerException OR RuntimeException OR IOException OR TimeoutException OR SQLException OR IllegalStateException OR IllegalArgumentException OR ConnectException OR SocketTimeoutException OR EOFException OR FeignException OR ClassNotFoundException`

	logsQLWarnLevels   = `"warn","warning","WARN","WARNING","Warn","Warning"`
	logsQLWarnMsgWords = `WARN OR warn OR Warn OR WARNING OR warning OR Warning`

	logsQLDebugLevels   = `"debug","trace","fine","finer","finest","DEBUG","TRACE","FINE","FINER","FINEST","Debug","Trace"`
	logsQLDebugMsgWords = `DEBUG OR debug OR Debug OR TRACE OR trace OR Trace`

	logsQLInfoLevels   = `"info","information","notice","INFO","INFORMATION","NOTICE","Info","Information","Notice"`
	logsQLInfoMsgWords = `INFO OR info OR Info OR NOTICE OR notice OR Notice`

	logsQLOKLevels = `"ok","success","passed","OK","SUCCESS","PASSED","Ok","Success","Passed"`
)

var (
	logsQLErrorExpr    = `(level:in(` + logsQLErrorLevels + `) OR severity:in(` + logsQLErrorLevels + `) OR _msg:(` + logsQLErrorMsgWords + `))`
	logsQLWarnBaseExpr = `(level:in(` + logsQLWarnLevels + `) OR severity:in(` + logsQLWarnLevels + `) OR _msg:(` + logsQLWarnMsgWords + `))`
	logsQLDebugExpr    = `(level:in(` + logsQLDebugLevels + `) OR severity:in(` + logsQLDebugLevels + `) OR _msg:(` + logsQLDebugMsgWords + `))`
	logsQLInfoBaseExpr = `(level:in(` + logsQLInfoLevels + `) OR severity:in(` + logsQLInfoLevels + `) OR _msg:(` + logsQLInfoMsgWords + `))`

	logsQLStatusFilters = map[string]string{
		LogStatusError: logsQLErrorExpr,
		LogStatusWarn:  `((` + logsQLWarnBaseExpr + ` OR (stream:="stderr" AND NOT (` + logsQLInfoBaseExpr + ` OR ` + logsQLDebugExpr + `))) AND NOT ` + logsQLErrorExpr + `)`,
		LogStatusDebug: logsQLDebugExpr,
		LogStatusOK:    `(level:in(` + logsQLOKLevels + `) OR status:in("ok","OK","Ok") OR ((_msg:(healthcheck OR HEALTHCHECK OR healthz OR HEALTHZ OR readyz OR livez OR "actuator/health")) AND _msg:200) OR _msg:("status=200" OR "STATUS=200" OR "status:200" OR "status: 200"))`,
		LogStatusInfo:  `(` + logsQLInfoBaseExpr + ` OR (NOT stream:="stderr" AND NOT (` + logsQLErrorExpr + ` OR ` + logsQLWarnBaseExpr + ` OR ` + logsQLDebugExpr + `)))`,
	}
)

func joinOrGroup(parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func logsQLStreamFieldMatcher(field string, vals []string) string {
	if len(vals) == 1 {
		return fmt.Sprintf(`%s=%q`, field, vals[0])
	}
	return fmt.Sprintf(`%s=~%q`, field, regexUnionQuoted(vals))
}

func logsQLFieldOrFilter(field string, vals []string) string {
	qf := field
	if strings.ContainsAny(field, "/-") {
		qf = strconv.Quote(field)
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = fmt.Sprintf(`%s:=%q`, qf, v)
	}
	return joinOrGroup(parts)
}

func logsQLK8sServiceSingle(app string) string {
	return fmt.Sprintf(`(kubernetes.pod_labels.app:=%q OR "kubernetes.pod_labels.app.kubernetes.io/name":=%q OR "kubernetes.pod_labels.k8s-app":=%q OR kubernetes.pod_name:~%q)`,
		app, app, app, BuildK8sAppPodNameRegex(app))
}

func buildLogsQLStatusFilter(status string) string {
	if f, ok := logsQLStatusFilters[strings.ToLower(strings.TrimSpace(status))]; ok {
		return f
	}
	return logsQLStatusFilters[LogStatusInfo]
}

func (q *UnifiedParsedQuery) appendLogsQLShared(parts *[]string, incK8s, incMW bool) error {
	var excl [][2]string
	if incK8s {
		excl = append(excl, [2]string{"ns", "kubernetes.pod_namespace"}, [2]string{"pod", "kubernetes.pod_name"}, [2]string{"container", "kubernetes.container_name"})
	}
	excl = append(excl, [2]string{"stream", "stream"}, [2]string{"instance", "instance"})
	if incMW {
		excl = append(excl, [2]string{"log_type", "log_type"}, [2]string{"file", "file"})
	}
	for _, p := range excl {
		if vals := q.ExcludedFacets[p[0]]; len(vals) > 0 {
			*parts = append(*parts, "NOT "+logsQLFieldOrFilter(p[1], vals))
		}
	}
	emitMap := func(vals []string, fn func(string) string, neg bool) {
		if len(vals) == 0 {
			return
		}
		items := make([]string, len(vals))
		for i, v := range vals {
			items[i] = fn(v)
		}
		if neg {
			for _, it := range items {
				*parts = append(*parts, "NOT "+it)
			}
			return
		}
		*parts = append(*parts, joinOrGroup(items))
	}
	traceFn := func(t string) string {
		return fmt.Sprintf(`(trace_id:=%q OR traceId:=%q OR traceID:=%q OR _msg:*%s*)`, t, t, t, strconv.Quote(t))
	}
	emitMap(q.Facets["status"], buildLogsQLStatusFilter, false)
	emitMap(q.ExcludedFacets["status"], buildLogsQLStatusFilter, true)
	emitMap(q.Facets["trace_id"], traceFn, false)
	emitMap(q.ExcludedFacets["trace_id"], traceFn, true)
	for neg, m := range map[bool]map[string][]string{false: q.Attrs, true: q.ExcludedAttrs} {
		for k, vals := range m {
			emitMap(vals, func(v string) string {
				return fmt.Sprintf(`(%s:=%q OR _msg:~%q)`, strconv.Quote(k), v, buildAttrRegex(k, v))
			}, neg)
		}
	}
	kwFilter, err := CompileLogsQLFilter(q.KeywordExpr, q.Excludes, "", "")
	if err != nil {
		return err
	}
	if kwFilter != "" {
		*parts = append(*parts, kwFilter)
	}
	for _, exRe := range q.ExcludedRegexes {
		*parts = append(*parts, fmt.Sprintf(`NOT _msg:~%s`, strconv.Quote(exRe)))
	}
	return nil
}

// BuildK8sLogsQL 编译为仅匹配 Kubernetes 容器流的 LogsQL 查询语句。
func (q *UnifiedParsedQuery) BuildK8sLogsQL() (string, error) {
	if q == nil {
		return `NOT service_type:="middleware-binary"`, nil
	}
	var sel []string
	for _, p := range [][2]string{{"ns", "kubernetes.pod_namespace"}, {"pod", "kubernetes.pod_name"}, {"container", "kubernetes.container_name"}, {"host", "kubernetes.pod_node_name"}, {"stream", "stream"}} {
		if vals := q.Facets[p[0]]; len(vals) > 0 {
			sel = append(sel, logsQLStreamFieldMatcher(p[1], vals))
		}
	}
	parts := []string{`NOT service_type:="middleware-binary"`}
	if len(sel) > 0 {
		parts[0] = "{" + strings.Join(sel, ",") + "}"
	}
	if vals := q.Facets["instance"]; len(vals) > 0 {
		parts = append(parts, logsQLFieldOrFilter("instance", vals))
	}
	if vals := q.Facets["service"]; len(vals) > 0 {
		sp := make([]string, len(vals))
		for i, a := range vals {
			sp[i] = logsQLK8sServiceSingle(a)
		}
		parts = append(parts, joinOrGroup(sp))
	}
	for _, a := range q.ExcludedFacets["service"] {
		parts = append(parts, "NOT "+logsQLK8sServiceSingle(a))
	}
	if vals := q.ExcludedFacets["host"]; len(vals) > 0 {
		parts = append(parts, "NOT "+logsQLFieldOrFilter("kubernetes.pod_node_name", vals))
	}
	if err := q.appendLogsQLShared(&parts, true, false); err != nil {
		return "", err
	}
	return strings.Join(parts, " "), nil
}

// BuildMiddlewareLogsQL 编译为仅匹配宿主机二进制中间件流的 LogsQL 查询语句。
func (q *UnifiedParsedQuery) BuildMiddlewareLogsQL() (string, error) {
	if q == nil {
		return `{service_type="middleware-binary"}`, nil
	}
	sel := []string{`service_type="middleware-binary"`}
	for _, p := range [][2]string{{"service", "app"}, {"host", "host"}, {"instance", "instance"}, {"log_type", "log_type"}, {"file", "file"}} {
		if vals := q.Facets[p[0]]; len(vals) > 0 {
			sel = append(sel, logsQLStreamFieldMatcher(p[1], vals))
		}
	}
	parts := []string{"{" + strings.Join(sel, ",") + "}"}
	if vals := q.Facets["stream"]; len(vals) > 0 {
		parts = append(parts, logsQLFieldOrFilter("stream", vals))
	}
	for _, p := range [][2]string{{"service", "app"}, {"host", "host"}} {
		if vals := q.ExcludedFacets[p[0]]; len(vals) > 0 {
			parts = append(parts, "NOT "+logsQLFieldOrFilter(p[1], vals))
		}
	}
	err := q.appendLogsQLShared(&parts, false, true)
	return strings.Join(parts, " "), err
}

// BuildUnifiedVLogLogsQL 在 VictoriaLogs 上将允许的 K8s 与中间件流合成为单条 LogsQL 查询。
func (q *UnifiedParsedQuery) BuildUnifiedVLogLogsQL() (string, error) {
	if q == nil {
		return "*", nil
	}
	incK8s, incMW := q.IncludesKubernetes(), q.IncludesMiddleware()
	if incK8s && !incMW {
		return q.BuildK8sLogsQL()
	}
	if !incK8s && incMW {
		return q.BuildMiddlewareLogsQL()
	}
	if !incK8s && !incMW {
		return `service_type:="__kubea_never_match__"`, nil
	}
	var k8sC, mwC []string
	if vals := q.Facets["service"]; len(vals) > 0 {
		sp := make([]string, len(vals))
		for i, a := range vals {
			sp[i] = logsQLK8sServiceSingle(a)
		}
		k8sC = append(k8sC, joinOrGroup(sp))
		mwC = append(mwC, logsQLFieldOrFilter("app", vals))
	}
	for _, p := range [][3]string{{"host", "kubernetes.pod_node_name", "host"}, {"instance", "instance", "instance"}, {"stream", "stream", "stream"}} {
		if vals := q.Facets[p[0]]; len(vals) > 0 {
			k8sC = append(k8sC, logsQLFieldOrFilter(p[1], vals))
			mwC = append(mwC, logsQLFieldOrFilter(p[2], vals))
		}
	}
	var parts []string
	if len(k8sC) > 0 {
		ke := strings.Join(k8sC, " AND ")
		if len(k8sC) > 1 {
			ke = "(" + ke + ")"
		}
		parts = append(parts, fmt.Sprintf(`(%s OR (service_type:="middleware-binary" AND %s))`, ke, strings.Join(mwC, " AND ")))
	}
	for _, a := range q.ExcludedFacets["service"] {
		parts = append(parts, fmt.Sprintf(`NOT (%s OR (service_type:="middleware-binary" AND app:=%q))`, logsQLK8sServiceSingle(a), a))
	}
	if vals := q.ExcludedFacets["host"]; len(vals) > 0 {
		parts = append(parts, fmt.Sprintf(`NOT (%s OR (service_type:="middleware-binary" AND %s))`,
			logsQLFieldOrFilter("kubernetes.pod_node_name", vals), logsQLFieldOrFilter("host", vals)))
	}
	if err := q.appendLogsQLShared(&parts, true, true); err != nil {
		return "", err
	}
	if len(parts) == 0 {
		return "*", nil
	}
	return strings.Join(parts, " "), nil
}

// QueryUnified 执行统一 LogsQL 查询并将每条 NDJSON 解码为跨源 UnifiedLogEntry（提取扩展字段、TraceID 与状态）。
func (c *VLogClient) QueryUnified(ctx context.Context, query string, start, end time.Time, limit int) ([]*UnifiedLogEntry, error) {
	body, err := c.execQuery(ctx, query, start, end, limit)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return ParseVLogUnifiedLines(body)
}

// ParseVLogUnifiedLines 解析 VictoriaLogs /select/logsql/query 或 /select/logsql/tail 的按行 JSON 流。
func ParseVLogUnifiedLines(body io.Reader) ([]*UnifiedLogEntry, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	entries := make([]*UnifiedLogEntry, 0)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		entry, ok := ParseVLogUnifiedLine(line)
		if ok {
			entries = append(entries, entry)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取VLog响应失败: %w", err)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.After(entries[j].Timestamp)
	})
	return entries, nil
}

// ParseVLogUnifiedLine 将单行 VictoriaLogs JSON 解析为 UnifiedLogEntry。
func ParseVLogUnifiedLine(line string) (*UnifiedLogEntry, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || len(obj) == 0 {
		return nil, false
	}

	rawLabels := make(map[string]string, len(obj))
	for k, v := range obj {
		if v == nil {
			continue
		}
		switch tv := v.(type) {
		case string:
			rawLabels[k] = tv
		case json.Number:
			rawLabels[k] = tv.String()
		default:
			rawLabels[k] = fmt.Sprint(tv)
		}
	}
	tsRaw := firstNonEmptyString(rawLabels["_time"], rawLabels["timestamp"], rawLabels["@timestamp"])
	ts, err := time.Parse(time.RFC3339Nano, tsRaw)
	if err != nil {
		logger.Warn("解析VLog时间戳失败: %s, err: %v", tsRaw, err)
		return nil, false
	}
	msg, stream := firstNonEmptyString(rawLabels["_msg"], rawLabels["message"]), rawLabels["stream"]
	isMW := rawLabels["service_type"] == "middleware-binary" ||
		(rawLabels["kubernetes.pod_name"] == "" && rawLabels["kubernetes.pod_namespace"] == "" &&
			(rawLabels["log_type"] != "" || rawLabels["file"] != "" || (rawLabels["app"] != "" && rawLabels["host"] != "")))
	entry := &UnifiedLogEntry{Timestamp: ts.UTC(), Stream: stream, Message: msg}
	if isMW {
		entry.Source, entry.Service, entry.Host = LogSourceMiddleware, rawLabels["app"], rawLabels["host"]
		entry.LogType, entry.File = rawLabels["log_type"], rawLabels["file"]
		entry.Target = formatUnifiedTarget(LogSourceMiddleware, "", "", "", rawLabels["instance"], entry.Host, entry.Service)
	} else {
		entry.Source, entry.Namespace, entry.Pod = LogSourceKubernetes, rawLabels["kubernetes.pod_namespace"], rawLabels["kubernetes.pod_name"]
		entry.Container, entry.Host = rawLabels["kubernetes.container_name"], rawLabels["kubernetes.pod_node_name"]
		entry.Service = firstNonEmptyString(rawLabels["kubernetes.pod_labels.app"], rawLabels["kubernetes.pod_labels.app.kubernetes.io/name"], rawLabels["kubernetes.pod_labels.k8s-app"])
		entry.Target = formatUnifiedTarget(LogSourceKubernetes, entry.Namespace, entry.Pod, entry.Container, "", entry.Host, entry.Service)
	}
	entry.Fields, entry.TraceID = ExtractStructuredFields(rawLabels, msg)
	entry.Status = InferLogStatus(msg, stream, entry.Fields)
	return entry, true
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func formatVLogStep(step time.Duration) string {
	if step <= 0 {
		return "60s"
	}
	if step >= time.Second && step%time.Second == 0 {
		return fmt.Sprintf("%ds", int64(step.Seconds()))
	}
	ms := step.Milliseconds()
	if ms <= 0 {
		ms = 1000
	}
	return fmt.Sprintf("%dms", ms)
}

func ensureVLogStatsPipe(query string) string {
	if logsQLStatsPipeRegex.MatchString(query) {
		return query
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		trimmed = "*"
	}
	return trimmed + " | stats count() as hits"
}

func (c *VLogClient) openVLogPost(ctx context.Context, client *http.Client, path string, form url.Values) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("创建VLog请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c.setRequestHeaders(req)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求VLog %s 失败: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("VLog %s 返回错误: status=%d, body=%s", path, resp.StatusCode, string(body))
	}
	return resp.Body, nil
}

func (c *VLogClient) postVLogForm(ctx context.Context, path string, form url.Values) ([]byte, error) {
	body, err := c.openVLogPost(ctx, c.httpClient, path, form)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, 32<<20))
}

func setVLogFormTimeRange(form url.Values, start, end time.Time, includeTime bool) {
	if !start.IsZero() {
		form.Set("start", start.UTC().Format(time.RFC3339Nano))
	}
	if !end.IsZero() {
		ts := end.UTC().Format(time.RFC3339Nano)
		form.Set("end", ts)
		if includeTime {
			form.Set("time", ts)
		}
	}
}

// QueryStatsRange 调用 VictoriaLogs /select/logsql/stats_query_range 执行精确时间序列聚合（自动补全 | stats 管道）。
func (c *VLogClient) QueryStatsRange(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]LokiMatrixSeries, error) {
	form := url.Values{"query": {ensureVLogStatsPipe(query)}, "step": {formatVLogStep(step)}}
	setVLogFormTimeRange(form, start, end, false)
	logger.Debug("VLog stats_query_range step=%s", form.Get("step"))
	body, err := c.postVLogForm(ctx, "/select/logsql/stats_query_range", form)
	if err != nil {
		return nil, err
	}
	return parsePromMatrixBody(body)
}

// QueryStatsInstant 调用 VictoriaLogs /select/logsql/stats_query 返回即时统计向量。
func (c *VLogClient) QueryStatsInstant(ctx context.Context, query string, start, end time.Time) ([]LokiVectorSample, error) {
	form := url.Values{"query": {ensureVLogStatsPipe(query)}}
	setVLogFormTimeRange(form, start, end, true)
	logger.Debug("VLog stats_query")
	body, err := c.postVLogForm(ctx, "/select/logsql/stats_query", form)
	if err != nil {
		return nil, err
	}
	return parsePromVectorBody(body)
}

// QueryHits 查询指定时间步长下的精确分桶计数（返回对齐后的 Unix 毫秒时间戳 -> 命中数）。
func (c *VLogClient) QueryHits(ctx context.Context, query string, start, end time.Time, step time.Duration) (map[int64]int64, error) {
	series, err := c.QueryStatsRange(ctx, query, start, end, step)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64)
	stepMs := step.Milliseconds()
	for _, s := range series {
		for _, pt := range s.Values {
			tsMs := pt.Timestamp.UnixMilli()
			if stepMs > 0 {
				tsMs = (tsMs / stepMs) * stepMs
			}
			out[tsMs] += int64(math.Round(pt.Value))
		}
	}
	return out, nil
}

// GetFieldNames 查询指定 LogsQL 与时间窗下出现的全部字段名及命中行数。
func (c *VLogClient) GetFieldNames(ctx context.Context, query string, start, end time.Time) ([]FieldValueHit, error) {
	return c.postVLogFieldEndpoint(ctx, "/select/logsql/field_names", query, "", start, end, 0)
}

var vlogK8sServiceFields = []string{
	"kubernetes.pod_labels.app",
	"kubernetes.pod_labels.app.kubernetes.io/name",
	"kubernetes.pod_labels.k8s-app",
}

var logsQLReservedKeywords = map[string]struct{}{
	"and": {}, "or": {}, "not": {}, "in": {}, "if": {}, "as": {}, "by": {},
	"stats": {}, "sort": {}, "limit": {}, "offset": {}, "filter": {},
	"fields": {}, "keep": {}, "delete": {}, "copy": {}, "rename": {},
	"top": {}, "first": {}, "last": {}, "uniq": {}, "desc": {}, "asc": {},
}

func formatLogsQLFieldIdent(field string) string {
	if field == "" {
		return strconv.Quote(field)
	}
	if _, isKW := logsQLReservedKeywords[strings.ToLower(field)]; isKW {
		return strconv.Quote(field)
	}
	for i := 0; i < len(field); i++ {
		c := field[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.') {
			return strconv.Quote(field)
		}
	}
	return field
}

// GetFieldValuesWindow 查询指定时间窗与 LogsQL 下某字段的候选值及精确命中计数。
func (c *VLogClient) GetFieldValuesWindow(ctx context.Context, query, field string, start, end time.Time, limit int) ([]FieldValueHit, error) {
	return c.GetFieldValuesWindowSearch(ctx, query, field, "", start, end, limit)
}

// GetFieldValuesWindowSearch 通过 /select/logsql/stats_query 执行精确分组计数并支持大小写不敏感子串过滤。
func (c *VLogClient) GetFieldValuesWindowSearch(ctx context.Context, query, field, search string, start, end time.Time, limit int) ([]FieldValueHit, error) {
	if strings.TrimSpace(field) == "" {
		return make([]FieldValueHit, 0), nil
	}
	ident := formatLogsQLFieldIdent(field)
	base := firstNonEmptyString(strings.TrimSpace(query), "*")
	trimmedSearch := strings.TrimSpace(search)
	fieldCond := ident + ":*"
	if trimmedSearch != "" {
		fieldCond = fmt.Sprintf("%s:~%s", ident, strconv.Quote("(?i)"+regexp.QuoteMeta(trimmedSearch)))
	}
	statsQL := fmt.Sprintf("%s | stats by (%s) count() as hits", wrapLogsQLAnd(base, fieldCond), ident)
	if limit > 0 {
		statsQL += fmt.Sprintf(" | sort by (hits desc) limit %d", limit)
	}
	samples, err := c.QueryStatsInstant(ctx, statsQL, start, end)
	if err != nil {
		return nil, err
	}
	m := make(map[string]int64, len(samples))
	for _, sample := range samples {
		val, ok := sample.Metric[field]
		if !ok {
			var sole string
			count := 0
			for k, v := range sample.Metric {
				if k == "__name__" {
					continue
				}
				sole = v
				count++
			}
			if count == 1 {
				val = sole
			}
		}
		val = strings.TrimSpace(val)
		hits := int64(math.Round(sample.Value))
		if val == "" || hits <= 0 {
			continue
		}
		m[val] += hits
	}
	return sortedFieldHitsFromMap(m, limit), nil
}

func (c *VLogClient) postVLogFieldEndpoint(ctx context.Context, path, query, field string, start, end time.Time, limit int) ([]FieldValueHit, error) {
	form := url.Values{"query": {firstNonEmptyString(query, "*")}}
	if field != "" {
		form.Set("field", field)
	}
	if !start.IsZero() {
		form.Set("start", start.UTC().Format(time.RFC3339Nano))
	}
	if !end.IsZero() {
		form.Set("end", end.UTC().Format(time.RFC3339Nano))
	}
	if limit > 0 {
		form.Set("limit", strconv.Itoa(limit))
	}
	logger.Debug("VLog %s field=%s", path, field)
	body, err := c.postVLogForm(ctx, path, form)
	if err != nil {
		return nil, err
	}
	var result struct {
		Values []FieldValueHit `json:"values"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("解析VLog字段响应失败: %w", err)
	}
	hits := result.Values
	if hits == nil {
		hits = make([]FieldValueHit, 0)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Hits != hits[j].Hits {
			return hits[i].Hits > hits[j].Hits
		}
		return hits[i].Value < hits[j].Value
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func wrapLogsQLAnd(base, extra string) string {
	b := strings.TrimSpace(base)
	if b == "" || b == "*" {
		return extra
	}
	return fmt.Sprintf("(%s) AND (%s)", b, extra)
}

func queryVLogHistogramMaps(ctx context.Context, vc *VLogClient, baseQL string, start, end time.Time, step time.Duration, needErr, needWarn bool) (totMap, errMap, warnMap map[int64]int64, err error) {
	var totErr error
	tasks := []func(){func() { totMap, totErr = vc.QueryHits(ctx, baseQL, start, end, step) }}
	if needErr {
		tasks = append(tasks, func() {
			errMap, _ = vc.QueryHits(ctx, wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusError)), start, end, step)
		})
	}
	if needWarn {
		tasks = append(tasks, func() {
			warnMap, _ = vc.QueryHits(ctx, wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusWarn)), start, end, step)
		})
	}
	runConcurrent(tasks...)
	if totErr != nil {
		return nil, nil, nil, totErr
	}
	return totMap, errMap, warnMap, nil
}

func queryVLogInstantCount(ctx context.Context, vc *VLogClient, query string, start, end time.Time) (int64, error) {
	vec, err := vc.QueryStatsInstant(ctx, query, start, end)
	if err != nil {
		return 0, err
	}
	var sum float64
	for _, v := range vec {
		sum += v.Value
	}
	return int64(math.Round(sum)), nil
}

func runConcurrentWithSem(sem chan struct{}, tasks ...func()) {
	if sem == nil {
		runConcurrent(tasks...)
		return
	}
	if len(tasks) == 1 {
		if tasks[0] != nil {
			sem <- struct{}{}
			defer func() { <-sem }()
			tasks[0]()
		}
		return
	}
	var wg sync.WaitGroup
	for _, fn := range tasks {
		if fn == nil {
			continue
		}
		wg.Add(1)
		go func(f func()) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			f()
		}(fn)
	}
	wg.Wait()
}

func queryVLogSourceCounts(ctx context.Context, vc *VLogClient, baseQL string, incK8s, incMW bool, sem chan struct{}, start, end time.Time) (total, mw int64, err error) {
	if !incK8s && !incMW {
		return 0, 0, nil
	}
	var mwErr error
	tasks := []func(){func() { total, err = queryVLogInstantCount(ctx, vc, baseQL, start, end) }}
	if incK8s && incMW {
		tasks = append(tasks, func() {
			mw, mwErr = queryVLogInstantCount(ctx, vc, wrapLogsQLAnd(baseQL, `service_type:="middleware-binary"`), start, end)
		})
	}
	runConcurrentWithSem(sem, tasks...)
	if !incK8s {
		mw = total
	}
	return total, mw, errors.Join(err, mwErr)
}

type vlogStatusCounts struct{ total, mw, err, warn, dbg, ok int64 }

func queryVLogStatusCounts(ctx context.Context, vc *VLogClient, baseQL string, parsed *UnifiedParsedQuery, incK8s, incMW bool, sem chan struct{}, start, end time.Time) (vlogStatusCounts, error) {
	var c vlogStatusCounts
	if !incK8s && !incMW {
		return c, nil
	}

	// 若用户已精确限定单个 status 且无排除 status，仅需计算总量（与必要的中间件占比），无需再执行 4 档冗余状态统计
	if parsed != nil && len(parsed.Facets["status"]) == 1 && len(parsed.ExcludedFacets["status"]) == 0 {
		var err error
		c.total, c.mw, err = queryVLogSourceCounts(ctx, vc, baseQL, incK8s, incMW, sem, start, end)
		if err != nil {
			return vlogStatusCounts{}, err
		}
		switch strings.ToLower(strings.TrimSpace(parsed.Facets["status"][0])) {
		case LogStatusError:
			c.err = c.total
		case LogStatusWarn:
			c.warn = c.total
		case LogStatusDebug:
			c.dbg = c.total
		case LogStatusOK:
			c.ok = c.total
		}
		return c, nil
	}

	type countPair struct {
		q   string
		dst *int64
	}
	var pairs []countPair
	var pos, neg []string
	if parsed != nil {
		pos, neg = parsed.Facets["status"], parsed.ExcludedFacets["status"]
	}
	allowStatus := func(st string) bool {
		return (len(pos) == 0 || slices.Contains(pos, st)) && !slices.Contains(neg, st)
	}
	if allowStatus(LogStatusError) {
		pairs = append(pairs, countPair{wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusError)), &c.err})
	}
	if allowStatus(LogStatusWarn) {
		pairs = append(pairs, countPair{wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusWarn)), &c.warn})
	}
	if allowStatus(LogStatusDebug) {
		pairs = append(pairs, countPair{wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusDebug)), &c.dbg})
	}
	if allowStatus(LogStatusOK) {
		pairs = append(pairs, countPair{wrapLogsQLAnd(baseQL, buildLogsQLStatusFilter(LogStatusOK)), &c.ok})
	}

	// 来源预统计决定异常排名的参与分区，任何计数失败都不能按零处理。
	var sourceErr error
	statusErrs := make([]error, len(pairs))
	fns := make([]func(), len(pairs))
	for i, p := range pairs {
		fns[i] = func() { *p.dst, statusErrs[i] = queryVLogInstantCount(ctx, vc, p.q, start, end) }
	}
	runConcurrent(
		func() {
			c.total, c.mw, sourceErr = queryVLogSourceCounts(ctx, vc, baseQL, incK8s, incMW, sem, start, end)
		},
		func() { runConcurrentWithSem(sem, fns...) },
	)
	return c, errors.Join(append(statusErrs, sourceErr)...)
}

type vlogDimSpec struct {
	key       string
	k8sFields []string
	mwField   string
}

func fetchVLogDimMap(ctx context.Context, vc *VLogClient, query string, incK8s, incMW bool, sem chan struct{}, start, end time.Time, limit int, specs []vlogDimSpec) (map[string][]FieldValueHit, error) {
	return fetchVLogDimMapSearch(ctx, vc, query, incK8s, incMW, sem, start, end, limit, "", specs)
}

func fetchVLogDimMapSearch(ctx context.Context, vc *VLogClient, query string, incK8s, incMW bool, sem chan struct{}, start, end time.Time, limit int, search string, specs []vlogDimSpec) (map[string][]FieldValueHit, error) {
	k8sBase := query
	if incMW {
		k8sBase = wrapLogsQLAnd(query, `NOT service_type:="middleware-binary"`)
	}
	mwBase := query
	if incK8s {
		mwBase = wrapLogsQLAnd(query, `service_type:="middleware-binary"`)
	}

	results := make([][][]FieldValueHit, len(specs))
	var tasks []func()
	var errs []error
	for i, sp := range specs {
		subCount := 0
		if incK8s {
			subCount += len(sp.k8sFields)
		}
		if incMW && sp.mwField != "" {
			subCount++
		}
		if subCount == 0 {
			continue
		}
		subLimit := limit
		if subCount > 1 {
			// 同名服务或主机可能在每个分区都排在局部 Top-N 之外，必须先合并所有分组计数。
			subLimit = 0
		}
		results[i] = make([][]FieldValueHit, subCount)
		slot := 0
		addQuery := func(q, field string) {
			sIdx, taskIdx := slot, len(tasks)
			slot++
			errs = append(errs, nil)
			tasks = append(tasks, func() {
				results[i][sIdx], errs[taskIdx] = vc.GetFieldValuesWindowSearch(ctx, q, field, search, start, end, subLimit)
			})
		}
		if incK8s {
			for j, f := range sp.k8sFields {
				sliceQ := k8sBase
				for _, prev := range sp.k8sFields[:j] {
					sliceQ = wrapLogsQLAnd(sliceQ, formatLogsQLFieldIdent(prev)+`:""`)
				}
				addQuery(sliceQ, f)
			}
		}
		if incMW && sp.mwField != "" {
			addQuery(mwBase, sp.mwField)
		}
	}
	runConcurrentWithSem(sem, tasks...)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := make(map[string][]FieldValueHit, len(specs))
	for i, sp := range specs {
		out[sp.key] = mergeFieldValueHits(limit, results[i]...)
	}
	return out, nil
}

// OpenTailStream 打开 VictoriaLogs /select/logsql/tail 长连接实时流（无固定 HTTP 读超时，由 ctx 生命周期控制）。
func (c *VLogClient) OpenTailStream(ctx context.Context, query string) (io.ReadCloser, error) {
	logger.Debug("VLog open tail stream")
	return c.openVLogPost(ctx, &http.Client{Transport: c.httpClient.Transport}, "/select/logsql/tail", url.Values{"query": {firstNonEmptyString(query, "*")}})
}
