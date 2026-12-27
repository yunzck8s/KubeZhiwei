package service

import (
	"context"
	"encoding/json"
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
	"time"

	"github.com/wonderivan/logger"
)

// LokiMetricSample Prometheus/Loki 矩阵或向量中的单点样本。
type LokiMetricSample struct {
	Timestamp time.Time `json:"timestamp"`
	Value     float64   `json:"value"`
}

// LokiMatrixSeries Loki /loki/api/v1/query_range 返回的 matrix 时间序列。
type LokiMatrixSeries struct {
	Metric map[string]string  `json:"metric"`
	Values []LokiMetricSample `json:"values"`
}

// LokiVectorSample Loki /loki/api/v1/query 返回的 vector 即时样本。
type LokiVectorSample struct {
	Metric    map[string]string `json:"metric"`
	Timestamp time.Time         `json:"timestamp"`
	Value     float64           `json:"value"`
}

var logQLStatusRegexes = map[string]string{
	LogStatusError: `(?i)(?:"(?:level|severity|log_level|lvl)"\s*:\s*"?(?:error|err|fatal|panic|critical|crit|emerg|alert|severe)\b|\b(?:level|severity|lvl)=(?:error|err|fatal|panic|critical|crit)\b|\[(?:error|err|fatal|crit|emerg|alert)\]|\b(?:ERROR|FATAL|PANIC|CRITICAL|OutOfMemoryError|OOMKilled|CrashLoopBackOff|SIGKILL)\b|Exception\b)`,
	LogStatusWarn:  `(?i)(?:"(?:level|severity|log_level|lvl)"\s*:\s*"?warn(?:ing)?\b|\b(?:level|severity|lvl)=warn(?:ing)?\b|\[warn(?:ing)?\]|\bWARN(?:ING)?\b)`,
	LogStatusDebug: `(?i)(?:"(?:level|severity|log_level|lvl)"\s*:\s*"?(?:debug|trace)\b|\b(?:level|severity|lvl)=(?:debug|trace)\b|\[(?:debug|trace)\]|\b(?:DEBUG|TRACE)\b)`,
	LogStatusOK:    `(?i)(?:"(?:level|status)"\s*:\s*"?(?:ok|success)\b|(?:healthcheck|healthz|readyz|livez|actuator/health).*\b200\b|\bstatus[=:]\s*200\b)`,
	LogStatusInfo:  `(?i)(?:"(?:level|severity|log_level|lvl)"\s*:\s*"?(?:info|information|notice)\b|\b(?:level|severity|lvl)=(?:info|notice)\b|\[(?:info|notice)\]|\bINFO\b)`,
}

func logQLSelectorMatcher(label string, vals []string, negate bool) string {
	if len(vals) == 1 {
		op := "="
		if negate {
			op = "!="
		}
		return fmt.Sprintf(`%s%s%q`, label, op, vals[0])
	}
	op := "=~"
	if negate {
		op = "!~"
	}
	return fmt.Sprintf(`%s%s%q`, label, op, regexUnionQuoted(vals))
}

func buildLogQLStatusRegex(status string) string {
	if r, ok := logQLStatusRegexes[strings.ToLower(strings.TrimSpace(status))]; ok {
		return r
	}
	return logQLStatusRegexes[LogStatusInfo]
}

// BuildK8sLogQL 编译为合法的非空选择器 + 管线过滤的 Loki LogQL 查询语句。
func (q *UnifiedParsedQuery) BuildK8sLogQL() (string, error) {
	return q.BuildK8sLogQLWithExtra()
}

// BuildK8sLokiStreamSelector 编译仅含流标签的 Loki 选择器（用于 query_range 与 label values 命名空间作用域约束）。
func (q *UnifiedParsedQuery) BuildK8sLokiStreamSelector() string {
	sel := []string{`namespace=~".+"`}
	if q != nil && len(q.Facets["ns"]) > 0 {
		sel[0] = logQLSelectorMatcher("namespace", q.Facets["ns"], false)
	}
	if q != nil {
		for _, p := range [][2]string{{"ns", "namespace"}, {"pod", "pod"}, {"container", "container"}, {"stream", "stream"}} {
			if p[0] != "ns" && len(q.Facets[p[0]]) > 0 {
				sel = append(sel, logQLSelectorMatcher(p[1], q.Facets[p[0]], false))
			}
			if len(q.ExcludedFacets[p[0]]) > 0 {
				sel = append(sel, logQLSelectorMatcher(p[1], q.ExcludedFacets[p[0]], true))
			}
		}
	}
	return "{" + strings.Join(sel, ",") + "}"
}

// BuildK8sLogQLWithExtra 编译 Loki LogQL 并在行过滤阶段追加额外 RE2 过滤子句。
func (q *UnifiedParsedQuery) BuildK8sLogQLWithExtra(extraLineFilters ...string) (string, error) {
	var sb strings.Builder
	sb.WriteString(q.BuildK8sLokiStreamSelector())
	if q != nil {
		kwPipe, err := CompileLogQLPipeline(q.KeywordExpr, q.Excludes, "", "")
		if err != nil {
			return "", err
		}
		sb.WriteString(kwPipe)
		for _, exRe := range q.ExcludedRegexes {
			sb.WriteString(fmt.Sprintf(` !~ %s`, strconv.Quote(exRe)))
		}
		appendLineOR := func(vals []string, fn func(string) string) {
			if len(vals) == 0 {
				return
			}
			res := make([]string, len(vals))
			for i, v := range vals {
				res[i] = fn(v)
			}
			pat := res[0]
			if len(res) > 1 {
				pat = "(?:" + strings.Join(res, "|") + ")"
			}
			sb.WriteString(fmt.Sprintf(` |~ %s`, strconv.Quote(pat)))
		}
		appendLineOR(q.Facets["status"], buildLogQLStatusRegex)
		for _, st := range q.ExcludedFacets["status"] {
			sb.WriteString(fmt.Sprintf(` !~ %s`, strconv.Quote(buildLogQLStatusRegex(st))))
		}
		appendLineOR(q.Facets["trace_id"], func(t string) string { return "(?i)" + regexp.QuoteMeta(t) })
		for _, tid := range q.ExcludedFacets["trace_id"] {
			sb.WriteString(fmt.Sprintf(` !~ %s`, strconv.Quote("(?i)"+regexp.QuoteMeta(tid))))
		}
		for k, vals := range q.Attrs {
			appendLineOR(vals, func(v string) string { return buildAttrRegex(k, v) })
		}
		for k, vals := range q.ExcludedAttrs {
			for _, v := range vals {
				sb.WriteString(fmt.Sprintf(` !~ %s`, strconv.Quote(buildAttrRegex(k, v))))
			}
		}
	}
	for _, lf := range extraLineFilters {
		if t := strings.TrimSpace(lf); t != "" {
			sb.WriteString(" " + t)
		}
	}
	if q != nil {
		if vals := q.Facets["service"]; len(vals) > 0 {
			cl := make([]string, len(vals))
			for i, a := range vals {
				re := BuildK8sAppPodNameRegex(a)
				cl[i] = fmt.Sprintf(`app=%q or app_kubernetes_io_name=%q or pod=~%q or instance=~%q`, a, a, re, re)
			}
			sb.WriteString(" | (" + strings.Join(cl, " or ") + ")")
		}
		for _, a := range q.ExcludedFacets["service"] {
			re := BuildK8sAppPodNameRegex(a)
			sb.WriteString(fmt.Sprintf(` | app!=%q, app_kubernetes_io_name!=%q, pod!~%q, instance!~%q`, a, a, re, re))
		}
		if vals := q.Facets["host"]; len(vals) > 0 {
			cl := make([]string, len(vals))
			for i, h := range vals {
				cl[i] = fmt.Sprintf(`node_name=%q or node=%q`, h, h)
			}
			sb.WriteString(" | (" + strings.Join(cl, " or ") + ")")
		}
		if vals := q.ExcludedFacets["host"]; len(vals) > 0 {
			sb.WriteString(" | " + logQLSelectorMatcher("node_name", vals, true) + ", " + logQLSelectorMatcher("node", vals, true))
		}
		if vals := q.Facets["instance"]; len(vals) > 0 {
			sb.WriteString(" | " + logQLSelectorMatcher("instance", vals, false))
		}
		if vals := q.ExcludedFacets["instance"]; len(vals) > 0 {
			sb.WriteString(" | " + logQLSelectorMatcher("instance", vals, true))
		}
	}
	return sb.String(), nil
}

// Endpoint 返回清理尾斜杠后的 Loki 服务端点。
func (c *LokiClient) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.endpoint
}

// TenantHeader 在微服务多租户模式下返回 Loki 租户请求头键值。
func (c *LokiClient) TenantHeader() (string, string) {
	if c == nil || c.mode != lokiModeMicroservice || c.tenantID == "" {
		return "", ""
	}
	return "X-Scope-OrgID", c.tenantID
}

// QueryUnifiedWithDir 执行 Loki query_range 并转换为含非内置字段与状态推断的 UnifiedLogEntry。
func (c *LokiClient) QueryUnifiedWithDir(ctx context.Context, logql string, start, end time.Time, limit int, direction string) ([]*UnifiedLogEntry, error) {
	resp, err := c.queryRangeWithDirection(ctx, logql, start, end, limit, direction)
	if err != nil {
		return nil, err
	}
	entries := c.parseUnifiedLokiEntries(resp)
	if strings.EqualFold(strings.TrimSpace(direction), "FORWARD") {
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].Timestamp.Before(entries[j].Timestamp)
		})
	} else {
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].Timestamp.After(entries[j].Timestamp)
		})
	}
	return entries, nil
}

func (c *LokiClient) parseUnifiedLokiEntries(resp *LokiQueryResponse) []*UnifiedLogEntry {
	entries := make([]*UnifiedLogEntry, 0)
	if resp == nil {
		return entries
	}
	for _, res := range resp.Data.Result {
		stream := res.Stream
		ns := stream["namespace"]
		pod := firstNonEmptyString(stream["pod"], stream["instance"])
		host := firstNonEmptyString(stream["node_name"], stream["node"])
		svc := firstNonEmptyString(stream["app"], stream["app_kubernetes_io_name"])
		if svc == "" {
			if job := stream["job"]; job != "" {
				if parts := strings.SplitN(job, "/", 2); len(parts) == 2 {
					svc = parts[1]
				} else {
					svc = job
				}
			}
		}
		container := stream["container"]
		streamType := stream["stream"]
		target := formatUnifiedTarget(LogSourceKubernetes, ns, pod, container, "", host, svc)

		for _, v := range res.Values {
			if len(v) < 2 {
				continue
			}
			tsNano, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				logger.Warn("解析Loki时间戳失败: %s, err: %v", v[0], err)
				continue
			}
			fields, traceID := ExtractStructuredFields(stream, v[1])
			entries = append(entries, &UnifiedLogEntry{
				Timestamp: time.Unix(0, tsNano).UTC(),
				Status:    InferLogStatus(v[1], streamType, fields),
				Source:    LogSourceKubernetes,
				Service:   svc,
				Host:      host,
				Target:    target,
				Namespace: ns,
				Pod:       pod,
				Container: container,
				Stream:    streamType,
				Message:   v[1],
				Fields:    fields,
				TraceID:   traceID,
			})
		}
	}
	return entries
}

func (c *LokiClient) getLokiRaw(ctx context.Context, path string, params url.Values) ([]byte, error) {
	reqURL := c.endpoint + path
	if encoded := params.Encode(); encoded != "" {
		reqURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建Loki请求失败: %w", err)
	}
	c.setRequestHeaders(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求Loki失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("读取Loki响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Loki返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}
	return body, nil
}

// GetLabelValues 查询 Loki 指定标签在给定时间窗与流选择器下的候选值列表。
func (c *LokiClient) GetLabelValues(ctx context.Context, label, query string, start, end time.Time) ([]string, error) {
	params := url.Values{}
	if strings.TrimSpace(query) != "" {
		params.Set("query", query)
	}
	if !start.IsZero() {
		params.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	}
	if !end.IsZero() {
		params.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	}
	logger.Debug("Loki label values label=%s", label)
	body, err := c.getLokiRaw(ctx, fmt.Sprintf("/loki/api/v1/label/%s/values", url.PathEscape(label)), params)
	if err != nil {
		return nil, err
	}
	var out struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("解析Loki label values响应失败: %w", err)
	}
	if out.Status != "success" {
		return nil, fmt.Errorf("Loki label values查询失败: status=%s", out.Status)
	}
	if out.Data == nil {
		return make([]string, 0), nil
	}
	return out.Data, nil
}

// QueryMetricRange 执行 LogQL 指标范围查询（如 sum(count_over_time(...))），返回 matrix 序列。
func (c *LokiClient) QueryMetricRange(ctx context.Context, logql string, start, end time.Time, step time.Duration) ([]LokiMatrixSeries, error) {
	params := url.Values{"query": {logql}, "step": {formatVLogStep(step)}}
	if !start.IsZero() {
		params.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	}
	if !end.IsZero() {
		params.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	}
	logger.Debug("Loki metric query_range step=%s", params.Get("step"))
	body, err := c.getLokiRaw(ctx, "/loki/api/v1/query_range", params)
	if err != nil {
		return nil, err
	}
	return parsePromMatrixBody(body)
}

// QueryMetricInstant 执行 LogQL 即时指标查询（/loki/api/v1/query），返回 vector 样本。
func (c *LokiClient) QueryMetricInstant(ctx context.Context, logql string, at time.Time) ([]LokiVectorSample, error) {
	params := url.Values{"query": {logql}}
	if !at.IsZero() {
		params.Set("time", strconv.FormatInt(at.UnixNano(), 10))
	}
	logger.Debug("Loki metric instant query")
	body, err := c.getLokiRaw(ctx, "/loki/api/v1/query", params)
	if err != nil {
		return nil, err
	}
	return parsePromVectorBody(body)
}

func queryLokiHistogramMaps(ctx context.Context, lc *LokiClient, parsed *UnifiedParsedQuery, start, end time.Time, step time.Duration, needErr, needWarn bool) (totMap, errMap, warnMap map[int64]int64, err error) {
	stepStr := formatVLogStep(step)
	baseLQL, err := parsed.BuildK8sLogQL()
	if err != nil {
		return nil, nil, nil, err
	}
	type task struct {
		logql string
		dst   *map[int64]int64
	}
	tasks := []task{{fmt.Sprintf("sum(count_over_time(%s [%s]))", baseLQL, stepStr), &totMap}}
	if needErr {
		if eql, eErr := parsed.BuildK8sLogQLWithExtra(fmt.Sprintf("|~ %q", buildLogQLStatusRegex(LogStatusError))); eErr == nil {
			tasks = append(tasks, task{fmt.Sprintf("sum(count_over_time(%s [%s]))", eql, stepStr), &errMap})
		}
	}
	if needWarn {
		if wql, wErr := parsed.BuildK8sLogQLWithExtra(fmt.Sprintf("|~ %q", buildLogQLStatusRegex(LogStatusWarn)), fmt.Sprintf("!~ %q", buildLogQLStatusRegex(LogStatusError))); wErr == nil {
			tasks = append(tasks, task{fmt.Sprintf("sum(count_over_time(%s [%s]))", wql, stepStr), &warnMap})
		}
	}
	errs := make([]error, len(tasks))
	done := make(chan int, len(tasks))
	stepMs := step.Milliseconds()
	for i, tk := range tasks {
		go func(idx int, expr string, dst *map[int64]int64) {
			series, qErr := lc.QueryMetricRange(ctx, expr, start, end, step)
			if qErr == nil {
				m := make(map[int64]int64)
				for _, s := range series {
					for _, pt := range s.Values {
						tsMs := pt.Timestamp.UnixMilli()
						if stepMs > 0 {
							tsMs = (tsMs / stepMs) * stepMs
						}
						m[tsMs] += int64(math.Round(pt.Value))
					}
				}
				*dst = m
			}
			errs[idx] = qErr
			done <- idx
		}(i, tk.logql, tk.dst)
	}
	for range tasks {
		<-done
	}
	if errs[0] != nil {
		return nil, nil, nil, errs[0]
	}
	return totMap, errMap, warnMap, nil
}

func parsePromMatrixBody(body []byte) ([]LokiMatrixSeries, error) {
	var env struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("解析指标响应失败: %w", err)
	}
	if env.Status != "success" {
		return nil, fmt.Errorf("指标查询失败: %s %s", env.Status, env.Error)
	}
	out := make([]LokiMatrixSeries, 0, len(env.Data.Result))
	for _, raw := range env.Data.Result {
		pts := make([]LokiMetricSample, 0, len(raw.Values))
		for _, pair := range raw.Values {
			if pt, ok := parsePromSamplePair(pair); ok {
				pts = append(pts, pt)
			}
		}
		out = append(out, LokiMatrixSeries{Metric: raw.Metric, Values: pts})
	}
	return out, nil
}

func parsePromVectorBody(body []byte) ([]LokiVectorSample, error) {
	var env struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("解析向量响应失败: %w", err)
	}
	if env.Status != "success" {
		return nil, fmt.Errorf("向量查询失败: %s %s", env.Status, env.Error)
	}
	out := make([]LokiVectorSample, 0, len(env.Data.Result))
	for _, raw := range env.Data.Result {
		if pt, ok := parsePromSamplePair(raw.Value); ok {
			out = append(out, LokiVectorSample{
				Metric:    raw.Metric,
				Timestamp: pt.Timestamp,
				Value:     pt.Value,
			})
		}
	}
	return out, nil
}

func parsePromSamplePair(pair [2]any) (LokiMetricSample, bool) {
	tsFloat, ok := pair[0].(float64)
	if !ok || math.IsNaN(tsFloat) || math.IsInf(tsFloat, 0) {
		return LokiMetricSample{}, false
	}
	var val float64
	switch v := pair[1].(type) {
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return LokiMetricSample{}, false
		}
		val = parsed
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return LokiMetricSample{}, false
		}
		val = v
	default:
		return LokiMetricSample{}, false
	}
	tsMs := int64(math.Round(tsFloat * 1000))
	return LokiMetricSample{
		Timestamp: time.UnixMilli(tsMs).UTC(),
		Value:     val,
	}, true
}

var lokiLabelByUnifiedField = map[string]string{
	"namespace": "namespace",
	"ns":        "namespace",
	"pod":       "pod",
	"container": "container",
	"stream":    "stream",
	"service":   "app",
	"host":      "node_name",
}

func queryLokiFieldsSample(ctx context.Context, lc *LokiClient, parsed *UnifiedParsedQuery, cleanField, search string, start, end time.Time, limit int) ([]UnifiedFieldInfo, []FieldValueHit, error) {
	lql, err := parsed.BuildK8sLogQL()
	if err != nil {
		return nil, nil, err
	}
	samples, err := lc.QueryUnifiedWithDir(ctx, lql, start, end, lokiMWSampleLimit, "BACKWARD")
	if err != nil {
		return nil, nil, err
	}
	fields, hitIndex := defaultUnifiedFieldCatalog()
	dynHits, valHits := map[string]int64{}, map[string]int64{}
	for _, e := range samples {
		accumulateFieldCatalogHits(e, fields, hitIndex, dynHits)
		if cleanField != "" {
			if val := extractEntryFieldValue(e, cleanField); val != "" {
				valHits[val]++
			}
		}
	}
	for k, h := range dynHits {
		fields = append(fields, UnifiedFieldInfo{Name: "@" + k, Label: k, Kind: "dynamic", Hits: h})
	}
	values := make([]FieldValueHit, 0)
	if cleanField != "" {
		if lbl := lokiLabelByUnifiedField[cleanField]; lbl != "" {
			streamSel := parsed.BuildK8sLokiStreamSelector()
			labelsToQuery := []string{lbl}
			if cleanField == "service" {
				labelsToQuery = append(labelsToQuery, "app_kubernetes_io_name")
			}
			for _, l := range labelsToQuery {
				if lblVals, lErr := lc.GetLabelValues(ctx, l, streamSel, start, end); lErr == nil {
					for _, lv := range lblVals {
						if cleanField == "namespace" && parsed != nil {
							if len(parsed.Facets["ns"]) > 0 && !slices.Contains(parsed.Facets["ns"], lv) {
								continue
							}
							if slices.Contains(parsed.ExcludedFacets["ns"], lv) {
								continue
							}
						}
						if _, ok := valHits[lv]; !ok {
							valHits[lv] = 0
						}
					}
				}
			}
		}
		if trimmedSearch := strings.ToLower(strings.TrimSpace(search)); trimmedSearch != "" {
			for k := range valHits {
				if !strings.Contains(strings.ToLower(k), trimmedSearch) {
					delete(valHits, k)
				}
			}
		}
		values = sortedFieldHitsFromMap(valHits, limit)
	}
	return fields, values, nil
}

func runDualLokiAndMW(
	parsed *UnifiedParsedQuery, mwClient *VLogClient,
	k8sFn func(logql string) error, mwFn func(mwQL string) error,
) (incK8s, incMW bool, mwErr, err error) {
	incK8s, incMW = parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if incMW && !incK8s && mwClient == nil {
		return incK8s, incMW, nil, fmt.Errorf("当前集群未配置中间件 VictoriaLogs 后端")
	}
	var k8sErr error
	var tasks []func()
	if incK8s && k8sFn != nil {
		tasks = append(tasks, func() {
			if lql, lErr := parsed.BuildK8sLogQL(); lErr != nil {
				k8sErr = lErr
			} else {
				k8sErr = k8sFn(lql)
			}
		})
	}
	if incMW && mwClient != nil && mwFn != nil {
		tasks = append(tasks, func() {
			if mwQL, mErr := parsed.BuildMiddlewareLogsQL(); mErr != nil {
				mwErr = mErr
			} else {
				mwErr = mwFn(mwQL)
			}
		})
	}
	runConcurrent(tasks...)
	if incK8s && k8sErr != nil {
		return incK8s, incMW, mwErr, k8sErr
	}
	if incMW && !incK8s && mwErr != nil {
		return incK8s, incMW, mwErr, mwErr
	}
	return incK8s, incMW, mwErr, nil
}

func queryLokiFacetSamples(ctx context.Context, lc *LokiClient, mwVLog *VLogClient, parsed *UnifiedParsedQuery, start, end time.Time) ([]*UnifiedLogEntry, error) {
	var k8sEntries, mwEntries []*UnifiedLogEntry
	_, _, mwErr, err := runDualLokiAndMW(parsed, mwVLog,
		func(lql string) error {
			var qErr error
			k8sEntries, qErr = lc.QueryUnifiedWithDir(ctx, lql, start, end, lokiFacetSampleLimit, "BACKWARD")
			return qErr
		},
		func(mwQL string) error {
			var qErr error
			mwEntries, qErr = mwVLog.QueryUnified(ctx, fmt.Sprintf("%s | sort by (_time) desc limit %d", mwQL, lokiMWSampleLimit), start, end, lokiMWSampleLimit)
			return qErr
		},
	)
	if err != nil {
		return nil, err
	}
	samples := append([]*UnifiedLogEntry{}, k8sEntries...)
	if mwErr == nil {
		samples = append(samples, mwEntries...)
	}
	return samples, nil
}
