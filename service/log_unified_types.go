package service

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	LogStatusError = "error"
	LogStatusWarn  = "warn"
	LogStatusInfo  = "info"
	LogStatusDebug = "debug"
	LogStatusOK    = "ok"

	LogSourceKubernetes = "kubernetes"
	LogSourceMiddleware = "middleware"

	maxUnifiedFields        = 64
	maxUnifiedFieldValBytes = 512
	maxJSONFlattenDepth     = 3
)

// UnifiedLogEntry 跨后端、跨 K8s/中间件的统一日志条目。
type UnifiedLogEntry struct {
	Timestamp time.Time         `json:"timestamp"`
	Status    string            `json:"status"`
	Source    string            `json:"source"`
	Service   string            `json:"service"`
	Host      string            `json:"host"`
	Target    string            `json:"target"`
	Namespace string            `json:"namespace"`
	Pod       string            `json:"pod"`
	Container string            `json:"container"`
	Stream    string            `json:"stream"`
	LogType   string            `json:"log_type"`
	File      string            `json:"file"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields,omitempty"`
	TraceID   string            `json:"trace_id,omitempty"`
}

// UnifiedLogCapabilities 声明当前集群日志后端所支持的统一查询能力。
type UnifiedLogCapabilities struct {
	ExactFacets           bool `json:"exact_facets"`
	ExactHistogram        bool `json:"exact_histogram"`
	NativeTail            bool `json:"native_tail"`
	DynamicFieldAnalytics bool `json:"dynamic_field_analytics"`
	AINLQAvailable        bool `json:"ai_nlq_available"`
}

// UnifiedLogMeta 当前集群统一日志控制台的元信息与能力探测结果。
type UnifiedLogMeta struct {
	Cluster                 string                 `json:"cluster"`
	PrimaryBackend          string                 `json:"primary_backend"`
	MiddlewareVLogAvailable bool                   `json:"middleware_vlog_available"`
	Capabilities            UnifiedLogCapabilities `json:"capabilities"`
	Message                 string                 `json:"message,omitempty"`
}

// UnifiedQueryRequest 统一日志查询请求参数。
type UnifiedQueryRequest struct {
	Query       string           `json:"q" form:"q"`
	Start       time.Time        `json:"start"`
	End         time.Time        `json:"end"`
	Limit       int              `json:"limit"`
	Cursor      string           `json:"cursor"`
	ServicePort int              `json:"service_port"`
	KeywordExpr *KeywordExprNode `json:"keyword_expr,omitempty"`
	Excludes    []string         `json:"excludes,omitempty"`
}

// UnifiedQueryResponse 统一日志分页查询响应。
type UnifiedQueryResponse struct {
	Entries        []*UnifiedLogEntry `json:"entries"`
	Total          int                `json:"total"`
	HasMore        bool               `json:"has_more"`
	NextCursor     string             `json:"next_cursor"`
	Backend        string             `json:"backend"`
	SourcesQueried []string           `json:"sources_queried"`
	Warnings       []string           `json:"warnings"`
	TookMs         int64              `json:"took_ms"`
}

// HistogramBucket 时间分桶直方图的单个桶（按状态拆分）。
type HistogramBucket struct {
	Timestamp time.Time `json:"timestamp"`
	Total     int64     `json:"total"`
	Error     int64     `json:"error"`
	Warn      int64     `json:"warn"`
	Info      int64     `json:"info"`
}

// UnifiedHistogramResponse 统一日志时间分布直方图响应。
type UnifiedHistogramResponse struct {
	StepMs   int64             `json:"step_ms"`
	Buckets  []HistogramBucket `json:"buckets"`
	Total    int64             `json:"total"`
	Accuracy string            `json:"accuracy"`
}

// UnifiedFacetValue 单个分面维度下的候选值与命中次数。
type UnifiedFacetValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

// UnifiedFacetGroup 单个分面维度分组（如 service、status、pod 等）。
type UnifiedFacetGroup struct {
	Key    string              `json:"key"`
	Label  string              `json:"label"`
	Values []UnifiedFacetValue `json:"values"`
}

// OutlierInsight 错误归因异常聚簇洞察（当某维度占 ERROR 总量比例显著偏高时产出）。
type OutlierInsight struct {
	Dimension       string  `json:"dimension"`
	Value           string  `json:"value"`
	ErrorCount      int64   `json:"error_count"`
	TotalErrorCount int64   `json:"total_error_count"`
	Share           float64 `json:"share"`
	Message         string  `json:"message"`
}

// UnifiedFacetsResponse 统一日志左侧分面聚合与异常归因响应。
type UnifiedFacetsResponse struct {
	Accuracy   string              `json:"accuracy"`
	SampleSize int                 `json:"sample_size"`
	Total      int64               `json:"total"`
	Facets     []UnifiedFacetGroup `json:"facets"`
	Outliers   []OutlierInsight    `json:"outliers"`
}

// UnifiedFieldInfo 可用于自动补全与统计分析的日志字段元信息。
type UnifiedFieldInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Kind  string `json:"kind"` // "builtin" | "dynamic"
	Hits  int64  `json:"hits"`
}

// UnifiedFieldsResponse 统一日志可用字段及指定字段候选值响应。
type UnifiedFieldsResponse struct {
	Fields []UnifiedFieldInfo `json:"fields"`
	Values []FieldValueHit    `json:"values"`
}

var builtinUnifiedLogKeys = map[string]bool{
	"_msg": true, "_time": true, "_stream": true, "_stream_id": true,
	"message": true, "msg": true, "timestamp": true, "time": true, "@timestamp": true,
	"namespace": true, "pod": true, "container": true, "node": true, "node_name": true,
	"app": true, "app_kubernetes_io_name": true, "service": true, "host": true,
	"instance": true, "stream": true, "log_type": true, "file": true, "service_type": true,
	"kubernetes.pod_namespace": true, "kubernetes.pod_name": true,
	"kubernetes.container_name": true, "kubernetes.pod_node_name": true,
	"kubernetes.pod_labels.app": true, "kubernetes.pod_labels.app.kubernetes.io/name": true,
	"kubernetes.pod_labels.k8s-app": true,
}

var (
	reLineLevelPrefix  = regexp.MustCompile(`(?i)^(?:\d{4}[-/]\d{2}[-/]\d{2}[T\s]\d{2}:\d{2}:\d{2}[^\s]*\s+)?[\[\(]?(FATAL|PANIC|CRITICAL|CRIT|EMERG|ALERT|ERROR|ERR|WARN|WARNING|INFO|NOTICE|DEBUG|TRACE)[\]\):,\s]`)
	reKVLevelToken     = regexp.MustCompile(`(?i)\b(?:level|severity|log_level|lvl)\s*[=:]\s*["']?(fatal|panic|critical|crit|emerg|alert|error|err|warn|warning|info|notice|debug|trace)\b`)
	reNginxLevel       = regexp.MustCompile(`(?i)^\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+\[(emerg|alert|crit|error|warn|notice|info|debug)\]`)
	reErrorKeyword     = regexp.MustCompile(`(?:\b(?:ERROR|FATAL|PANIC|CRITICAL|OutOfMemoryError|OOMKilled|CrashLoopBackOff|SIGKILL)\b|[A-Za-z0-9_]*Exception\b|(?i)\[(?:error|err|fatal|crit|emerg|alert)\]|Traceback \(most recent call last\)|(?i)\bpanic:)`)
	reWarnKeyword      = regexp.MustCompile(`(?:\bWARN(?:ING)?\b|(?i)\[warn(?:ing)?\])`)
	reDebugKeyword     = regexp.MustCompile(`(?:\b(?:DEBUG|TRACE)\b|(?i)\[(?:debug|trace)\])`)
	reInfoKeyword      = regexp.MustCompile(`(?:\bINFO\b|(?i)\[(?:info|notice)\])`)
	reOKHealthKeyword  = regexp.MustCompile(`(?i)(?:(?:healthcheck|healthz|readyz|livez|actuator/health).*\b200\b|\bstatus[=:]\s*200\b)`)
	reMsgTraceID       = regexp.MustCompile(`(?i)(?:^|[\s,\[\(\{;"'])trace[-_.]?id["'=:\s]+([a-zA-Z0-9][a-zA-Z0-9_-]{7,63})`)
	traceIDFieldLookup = []string{"trace_id", "traceId", "traceID", "trace.id", "otel.trace_id", "x_trace_id", "x-trace-id", "dd.trace_id"}
)

// ExtractStructuredFields 从日志标签与 JSON 正文中提取非内置扩展字段（<=64 键、每值 <=512 字节）及 TraceID。
func ExtractStructuredFields(labels map[string]string, message string) (map[string]string, string) {
	jsonProps := extractJSONMessageProps(message)
	labelKeys := make([]string, 0, len(labels))
	for k, v := range labels {
		if k = strings.TrimSpace(k); k != "" && strings.TrimSpace(v) != "" && !builtinUnifiedLogKeys[k] {
			labelKeys = append(labelKeys, k)
		}
	}
	sort.Slice(labelKeys, func(i, j int) bool {
		ni, nj := strings.HasPrefix(labelKeys[i], "kubernetes.node_labels."), strings.HasPrefix(labelKeys[j], "kubernetes.node_labels.")
		if ni != nj {
			return !ni
		}
		return labelKeys[i] < labelKeys[j]
	})
	jsonKeys := make([]string, 0, len(jsonProps))
	for k := range jsonProps {
		if !builtinUnifiedLogKeys[k] {
			jsonKeys = append(jsonKeys, k)
		}
	}
	sort.Strings(jsonKeys)

	fields := make(map[string]string)
	addField := func(k, v string) {
		if len(fields) >= maxUnifiedFields {
			return
		}
		if _, exists := fields[k]; !exists {
			if val := truncateUTF8Bytes(strings.TrimSpace(v), maxUnifiedFieldValBytes); val != "" {
				fields[k] = val
			}
		}
	}
	for _, k := range jsonKeys {
		addField(k, jsonProps[k])
	}
	for _, k := range labelKeys {
		addField(k, labels[k])
	}
	traceID := firstNonEmptyString(ExtractTraceID(jsonProps, ""), ExtractTraceID(labels, ""), ExtractTraceID(fields, message))
	if len(fields) == 0 {
		return nil, traceID
	}
	return fields, traceID
}

// ExtractTraceID 从结构化字段或日志文本中提取分布式链路 TraceID。
func ExtractTraceID(fields map[string]string, message string) string {
	for _, key := range traceIDFieldLookup {
		if v := strings.TrimSpace(fields[key]); isValidTraceIDCandidate(v) {
			return truncateUTF8Bytes(v, 128)
		}
	}
	for k, v := range fields {
		if lower := strings.ToLower(strings.TrimSpace(k)); lower == "trace_id" || lower == "traceid" || lower == "trace.id" {
			if trimmed := strings.TrimSpace(v); isValidTraceIDCandidate(trimmed) {
				return truncateUTF8Bytes(trimmed, 128)
			}
		}
	}
	if m := reMsgTraceID.FindStringSubmatch(message); len(m) >= 2 && isValidTraceIDCandidate(m[1]) {
		return truncateUTF8Bytes(m[1], 128)
	}
	return ""
}

func isValidTraceIDCandidate(v string) bool {
	if len(v) < 8 || len(v) > 128 {
		return false
	}
	switch strings.ToLower(v) {
	case "null", "none", "undefined", "00000000", "0000000000000000", "00000000000000000000000000000000":
		return false
	}
	return true
}

// InferLogStatus 基于结构化 level/severity、行首级别前缀、异常关键词与 stderr 回退推断统一状态。
func InferLogStatus(msg, stream string, fields map[string]string) string {
	lookupLevel := func(m map[string]string) string {
		for _, key := range []string{"level", "severity", "log_level", "log.level", "lvl", "status"} {
			if mapped := mapLevelString(m[key]); mapped != "" {
				return mapped
			}
		}
		return ""
	}
	if mapped := lookupLevel(fields); mapped != "" {
		return mapped
	}
	if len(fields) == 0 && strings.HasPrefix(strings.TrimSpace(msg), "{") {
		if mapped := lookupLevel(extractJSONMessageProps(msg)); mapped != "" {
			return mapped
		}
	}
	head := msg
	if len(head) > 240 {
		head = head[:240]
	}
	for _, re := range []*regexp.Regexp{reNginxLevel, reLineLevelPrefix, reKVLevelToken} {
		if m := re.FindStringSubmatch(head); len(m) >= 2 {
			if mapped := mapLevelString(m[1]); mapped != "" {
				return mapped
			}
		}
	}
	switch {
	case reErrorKeyword.MatchString(msg):
		return LogStatusError
	case reWarnKeyword.MatchString(msg):
		return LogStatusWarn
	case reDebugKeyword.MatchString(msg):
		return LogStatusDebug
	case reInfoKeyword.MatchString(msg):
		return LogStatusInfo
	case reOKHealthKeyword.MatchString(msg):
		return LogStatusOK
	case strings.EqualFold(strings.TrimSpace(stream), "stderr"):
		return LogStatusWarn
	default:
		return LogStatusInfo
	}
}

func mapLevelString(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "error", "err", "fatal", "panic", "critical", "crit", "emerg", "emergency", "alert", "severe", "dpanic":
		return LogStatusError
	case "warn", "warning":
		return LogStatusWarn
	case "debug", "trace", "fine", "finer", "finest":
		return LogStatusDebug
	case "info", "information", "notice":
		return LogStatusInfo
	case "ok", "success", "passed":
		return LogStatusOK
	}
	return ""
}

func extractJSONMessageProps(message string) map[string]string {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || len(obj) == 0 {
		return nil
	}
	out := make(map[string]string)
	flattenJSONObject("", obj, 1, out)
	return out
}

func flattenJSONObject(prefix string, obj map[string]any, depth int, out map[string]string) {
	if len(out) >= maxUnifiedFields {
		return
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(out) >= maxUnifiedFields {
			return
		}
		v := obj[k]
		if v == nil {
			continue
		}
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok && depth < maxJSONFlattenDepth {
			flattenJSONObject(fullKey, sub, depth+1, out)
			continue
		}
		var str string
		switch tv := v.(type) {
		case string:
			str = strings.TrimSpace(tv)
		case json.Number:
			str = tv.String()
		case bool:
			str = strconv.FormatBool(tv)
		case map[string]any, []any:
			if raw, err := json.Marshal(tv); err == nil {
				str = string(raw)
			}
		default:
			str = fmt.Sprint(tv)
		}
		if val := truncateUTF8Bytes(str, maxUnifiedFieldValBytes); val != "" {
			out[fullKey] = val
		}
	}
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func formatUnifiedTarget(source, ns, pod, container, instance, host, service string) string {
	if source == LogSourceMiddleware {
		return firstNonEmptyString(instance, host)
	}
	if ns != "" && pod != "" {
		if container != "" {
			return ns + "/" + pod + "/" + container
		}
		return ns + "/" + pod
	}
	return firstNonEmptyString(pod, ns, service)
}

func regexUnionQuoted(vals []string) string {
	esc := make([]string, len(vals))
	for i, v := range vals {
		esc[i] = regexp.QuoteMeta(v)
	}
	return "^(?:" + strings.Join(esc, "|") + ")$"
}

func buildAttrRegex(attrKey, val string) string {
	qf, qv := regexp.QuoteMeta(attrKey), regexp.QuoteMeta(val)
	if !strings.Contains(attrKey, ".") {
		return fmt.Sprintf(`(?i)(?:"%s"\s*:\s*"?%s"?(?:[,}\s]|$)|\b%s="?%s"?(?:\s|$))`, qf, qv, qf, qv)
	}
	segs := strings.Split(attrKey, ".")
	return fmt.Sprintf(`(?i)(?:(?:"%s"|"%s"[^}]*"%s")\s*:\s*"?%s"?(?:[,}\s]|$)|\b%s="?%s"?(?:\s|$))`,
		qf, regexp.QuoteMeta(segs[0]), regexp.QuoteMeta(segs[len(segs)-1]), qv, qf, qv)
}

func normalizeTimeWindow(start, end time.Time, defSpan time.Duration) (time.Time, time.Time, error) {
	if end.IsZero() {
		end = time.Now().UTC()
	}
	if start.IsZero() {
		start = end.UTC().Add(-defSpan)
	}
	start, end = start.UTC(), end.UTC()
	if start.After(end) {
		return time.Time{}, time.Time{}, &KeywordValidationError{Msg: "start 时间不能晚于 end"}
	}
	return start, end, nil
}

func clampLimit(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func parseUnifiedCursor(raw string) (time.Time, int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, 0, nil
	}
	tsStr, skipStr, hasSkip := strings.Cut(trimmed, "|")
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(tsStr))
	if err != nil {
		return time.Time{}, 0, &KeywordValidationError{Msg: "cursor 时间格式无效，需为 RFC3339Nano"}
	}
	skip := 0
	if hasSkip {
		skip, err = strconv.Atoi(strings.TrimSpace(skipStr))
		if err != nil || skip < 0 {
			return time.Time{}, 0, &KeywordValidationError{Msg: "cursor 偏移量无效"}
		}
	}
	return ts.UTC(), skip, nil
}

func paginateUnifiedEntries(entries []*UnifiedLogEntry, cursorTs time.Time, cursorSkip, limit int) ([]*UnifiedLogEntry, bool, string) {
	if len(entries) == 0 {
		return make([]*UnifiedLogEntry, 0), false, ""
	}
	filtered := make([]*UnifiedLogEntry, 0, len(entries))
	skipped := 0
	for _, e := range entries {
		if e == nil {
			continue
		}
		if !cursorTs.IsZero() {
			if e.Timestamp.After(cursorTs) {
				continue
			}
			if e.Timestamp.Equal(cursorTs) && skipped < cursorSkip {
				skipped++
				continue
			}
		}
		filtered = append(filtered, e)
	}
	if len(filtered) <= limit {
		return filtered, false, ""
	}
	page := filtered[:limit]
	lastTs := page[len(page)-1].Timestamp
	if !filtered[limit].Timestamp.Equal(lastTs) {
		return page, true, lastTs.UTC().Format(time.RFC3339Nano)
	}
	sameCount := 0
	for i := len(page) - 1; i >= 0 && page[i].Timestamp.Equal(lastTs); i-- {
		sameCount++
	}
	if !cursorTs.IsZero() && lastTs.Equal(cursorTs) {
		sameCount += cursorSkip
	}
	return page, true, fmt.Sprintf("%s|%d", lastTs.UTC().Format(time.RFC3339Nano), sameCount)
}

func defaultUnifiedFieldCatalog() ([]UnifiedFieldInfo, map[string]int) {
	defs := [][2]string{
		{"source", "日志来源"}, {"status", "日志级别"}, {"service", "服务名"}, {"host", "节点 / 主机"},
		{"namespace", "命名空间"}, {"pod", "Pod"}, {"container", "容器"}, {"stream", "输出流"},
		{"log_type", "日志类型"}, {"instance", "实例"}, {"file", "日志文件"}, {"trace_id", "TraceID"},
	}
	fields := make([]UnifiedFieldInfo, len(defs))
	idx := make(map[string]int, len(defs))
	for i, d := range defs {
		fields[i] = UnifiedFieldInfo{Name: d[0], Label: d[1], Kind: "builtin"}
		idx[d[0]] = i
	}
	return fields, idx
}

func sortedFieldHitsFromMap(m map[string]int64, limit int) []FieldValueHit {
	out := make([]FieldValueHit, 0, len(m))
	for k, v := range m {
		if strings.TrimSpace(k) != "" {
			out = append(out, FieldValueHit{Value: k, Hits: v})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Hits != out[j].Hits {
			return out[i].Hits > out[j].Hits
		}
		return out[i].Value < out[j].Value
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func isBuiltinOrK8sMetaField(name string) bool {
	return builtinUnifiedLogKeys[name] || strings.HasPrefix(name, "kubernetes.") ||
		name == "level" || name == "severity" || name == "_stream" || name == "_time" || name == "_msg"
}

func extractEntryFieldValue(e *UnifiedLogEntry, cleanField string) string {
	switch cleanField {
	case "source":
		return e.Source
	case "status":
		return e.Status
	case "service":
		return e.Service
	case "host":
		return e.Host
	case "namespace", "ns":
		return e.Namespace
	case "pod":
		return e.Pod
	case "container":
		return e.Container
	case "stream":
		return e.Stream
	case "log_type":
		return e.LogType
	case "instance":
		if e.Source == LogSourceMiddleware && e.Target != "" {
			return e.Target
		}
		return e.Fields["instance"]
	case "file":
		return e.File
	case "trace_id":
		return e.TraceID
	default:
		return e.Fields[cleanField]
	}
}

func accumulateFieldCatalogHits(e *UnifiedLogEntry, fields []UnifiedFieldInfo, idx map[string]int, dyn map[string]int64) {
	if e == nil {
		return
	}
	for k, col := range idx {
		if k != "instance" && extractEntryFieldValue(e, k) != "" {
			fields[col].Hits++
		}
	}
	for k := range e.Fields {
		if !isBuiltinOrK8sMetaField(k) {
			dyn[k]++
		}
	}
}
