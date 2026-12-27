package service

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wonderivan/logger"
)

const (
	LogExportFormatTXT   = "txt"
	LogExportFormatLog   = "log"
	LogExportFormatCSV   = "csv"
	LogExportFormatJSONL = "jsonl"

	LogExportOrderAsc  = "asc"
	LogExportOrderDesc = "desc"

	LogExportDefaultLimit    = 10000
	LogExportMaxLimit        = 100000
	LogExportBatchSize       = 2500
	LogExportTimeout         = 3 * time.Minute
	maxExportSameTimestampSk = 5000
	lokiExportMaxFetchLimit  = 5000
	lokiMaxSameTimestampSkip = 2499
)

var maxLokiExportRespBytes int64 = 32 << 20

var defaultCSVExportColumns = []string{
	"timestamp", "status", "source", "service", "namespace", "pod",
	"container", "host", "target", "log_type", "file", "trace_id", "message",
}

// LogExportRequest 统一日志流式导出请求参数。
type LogExportRequest struct {
	Redact      bool
	Cluster     string
	Query       string
	Start       time.Time
	End         time.Time
	Format      string
	Order       string
	Limit       int
	Fields      []string
	Filename    string
	ServicePort int
}

// PreparedLogExport 校验并解析后端后可直接开始流式写出的导出计划。
type PreparedLogExport struct {
	Redact        bool
	Cluster       string
	Format        string
	Order         string
	Limit         int
	Fields        []string
	Filename      string
	Start         time.Time
	End           time.Time
	Parsed        *UnifiedParsedQuery
	Backend       LogQueryBackend
	MWVLog        *VLogClient
	IncludeK8s    bool
	IncludeMW     bool
	UnifiedVLogQL string
	K8sLogQL      string
	MWLogsQL      string
}

// LogExportResult 描述一次流式导出的实际写出统计。
type LogExportResult struct {
	Exported  int
	Truncated bool
	Warnings  []string
}

// ParseLogExportFormat 校验导出格式（默认 txt）。
func ParseLogExportFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, ".")))
	if f == "" {
		return LogExportFormatTXT, nil
	}
	switch f {
	case LogExportFormatTXT, LogExportFormatLog, LogExportFormatCSV, LogExportFormatJSONL:
		return f, nil
	default:
		return "", &KeywordValidationError{Msg: fmt.Sprintf("不支持的导出格式 %q，仅支持 txt、log、csv、jsonl", raw)}
	}
}

// ParseLogExportOrder 校验导出排序方向（默认 asc）。
func ParseLogExportOrder(raw string) (string, error) {
	o := strings.ToLower(strings.TrimSpace(raw))
	if o == "" {
		return LogExportOrderAsc, nil
	}
	switch o {
	case LogExportOrderAsc, LogExportOrderDesc:
		return o, nil
	default:
		return "", &KeywordValidationError{Msg: fmt.Sprintf("不支持的排序方式 %q，仅支持 asc 或 desc", raw)}
	}
}

// NormalizeLogExportLimit 校验并归一化导出条数上限（默认 10,000，硬上限 100,000）。
func NormalizeLogExportLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, &KeywordValidationError{Msg: "limit 不能为负数"}
	}
	if limit == 0 {
		return LogExportDefaultLimit, nil
	}
	if limit > LogExportMaxLimit {
		return LogExportMaxLimit, nil
	}
	return limit, nil
}

// ParseLogExportFields 解析逗号分隔的自定义导出字段列表。
func ParseLogExportFields(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, part := range strings.Split(raw, ",") {
		f := strings.TrimSpace(part)
		if f == "" {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

// ResolveLogExportFilename 清洗自定义文件名并补齐目标格式后缀。
func ResolveLogExportFilename(raw, cluster, format string, now time.Time) string {
	ext := format
	if ext == "" {
		ext = LogExportFormatTXT
	}
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return '-'
		}
		return r
	}, strings.TrimSpace(raw))
	clean = strings.ReplaceAll(clean, "..", "")
	clean = strings.Trim(clean, ". -")
	if clean == "" {
		cLabel := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return '-'
		}, firstNonEmptyString(strings.TrimSpace(cluster), "default"))
		clean = fmt.Sprintf("kubea-logs-%s-%s.%s", strings.Trim(cLabel, "-"), now.Local().Format("20060102-150405"), ext)
		return clean
	}
	if utf8.RuneCountInString(clean) > 120 {
		runes := []rune(clean)
		clean = string(runes[:120])
	}
	if !strings.HasSuffix(strings.ToLower(clean), "."+ext) {
		clean += "." + ext
	}
	return clean
}

// ExportContentType 返回导出格式对应的 HTTP Content-Type 响应头。
func ExportContentType(format string) string {
	switch format {
	case LogExportFormatCSV:
		return "text/csv; charset=utf-8"
	case LogExportFormatJSONL:
		return "application/x-ndjson; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

// PrepareLogExport 在写出任何 HTTP 200 响应头前完成全部参数、DSL、时间窗与日志后端解析校验。
func (s *LogUnifiedService) PrepareLogExport(ctx context.Context, req LogExportRequest) (*PreparedLogExport, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("统一日志服务未初始化")
	}
	format, err := ParseLogExportFormat(req.Format)
	if err != nil {
		return nil, err
	}
	order, err := ParseLogExportOrder(req.Order)
	if err != nil {
		return nil, err
	}
	limit, err := NormalizeLogExportLimit(req.Limit)
	if err != nil {
		return nil, err
	}
	parsed, backend, start, end, err := s.prepareRequest(ctx, req.Cluster, req.Query, nil, nil, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	plan := &PreparedLogExport{
		Redact:     req.Redact,
		Cluster:    K8s.Normalize(strings.TrimSpace(req.Cluster)),
		Format:     format,
		Order:      order,
		Limit:      limit,
		Fields:     req.Fields,
		Filename:   ResolveLogExportFilename(req.Filename, K8s.Normalize(strings.TrimSpace(req.Cluster)), format, time.Now()),
		Start:      start,
		End:        end,
		Parsed:     parsed,
		Backend:    backend,
		MWVLog:     s.mwVLog,
		IncludeK8s: incK8s,
		IncludeMW:  incMW,
	}
	if !incK8s && !incMW {
		return plan, nil
	}
	switch backend.(type) {
	case *VLogClient:
		logsQL, qErr := parsed.BuildUnifiedVLogLogsQL()
		if qErr != nil {
			return nil, &KeywordValidationError{Msg: qErr.Error()}
		}
		plan.UnifiedVLogQL = logsQL
	case *LokiClient:
		if incMW && !incK8s && s.mwVLog == nil {
			return nil, &KeywordValidationError{Msg: "当前集群未配置中间件 VictoriaLogs 后端"}
		}
		if incK8s {
			lql, qErr := parsed.BuildK8sLogQL()
			if qErr != nil {
				return nil, &KeywordValidationError{Msg: qErr.Error()}
			}
			plan.K8sLogQL = lql
		}
		if incMW && s.mwVLog != nil {
			mwQL, qErr := parsed.BuildMiddlewareLogsQL()
			if qErr != nil {
				return nil, &KeywordValidationError{Msg: qErr.Error()}
			}
			plan.MWLogsQL = mwQL
		}
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
	return plan, nil
}

// StreamExport 按 O(batch) 内存分批流式拉取日志并格式化写入目标 writer，支持 3 分钟超时与客户端断连取消。
func (s *LogUnifiedService) StreamExport(ctx context.Context, plan *PreparedLogExport, dst io.Writer) (*LogExportResult, error) {
	if plan == nil || dst == nil {
		return nil, fmt.Errorf("导出计划或输出目标不能为空")
	}
	exportCtx, cancel := context.WithTimeout(ctx, LogExportTimeout)
	defer cancel()

	writer := newLogExportFormatter(dst, plan.Format, plan.Fields)
	flusher, _ := dst.(http.Flusher)
	flush := func() error {
		if err := writer.bw.Flush(); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	writer.redact = plan.Redact
	if err := writer.WriteHeader(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}

	res := &LogExportResult{Warnings: make([]string, 0)}
	incK8s, incMW := plan.IncludeK8s, plan.IncludeMW
	if !incK8s && !incMW && plan.Parsed != nil {
		incK8s, incMW = plan.Parsed.IncludesKubernetes(), plan.Parsed.IncludesMiddleware()
	}
	if !incK8s && !incMW {
		if err := writer.WriteFooter(0, plan.Limit, false, nil); err != nil {
			return res, err
		}
		return res, flush()
	}

	asc := plan.Order == LogExportOrderAsc
	switch b := plan.Backend.(type) {
	case *VLogClient:
		logsQL := plan.UnifiedVLogQL
		if logsQL == "" {
			var err error
			logsQL, err = plan.Parsed.BuildUnifiedVLogLogsQL()
			if err != nil {
				return res, err
			}
		}
		src := newVLogExportSource(b, logsQL, plan.Start, plan.End, asc)
		err := streamSingleExportSource(exportCtx, src, plan.Limit, writer, flush, res)
		if err != nil {
			return res, err
		}
	case *LokiClient:
		if err := streamLokiAndMWExport(exportCtx, b, plan.MWVLog, plan.Parsed, plan.K8sLogQL, plan.MWLogsQL, plan.Start, plan.End, asc, plan.Limit, writer, flush, res); err != nil {
			return res, err
		}
	default:
		return res, fmt.Errorf("不支持的日志后端类型 %T", plan.Backend)
	}

	if err := writer.WriteFooter(res.Exported, plan.Limit, res.Truncated, res.Warnings); err != nil {
		return res, err
	}
	return res, flush()
}

func exportHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		return &http.Client{}
	}
	return &http.Client{Transport: base.Transport}
}

type exportBatchSource interface {
	NextBatch(ctx context.Context, want int) (entries []*UnifiedLogEntry, hasMore bool, err error)
}

type exportCursorState struct {
	asc           bool
	queryStart    time.Time
	queryEnd      time.Time
	cursorTs      time.Time
	cursorSkip    int
	maxSameTsSkip int
}

func (st *exportCursorState) advanceNanosecond(ts time.Time) {
	if st.asc {
		st.cursorTs = ts.Add(time.Nanosecond)
		st.queryStart = st.cursorTs
	} else {
		st.cursorTs = ts.Add(-time.Nanosecond)
		st.queryEnd = st.cursorTs.Add(time.Nanosecond)
	}
	st.cursorSkip = 0
}

func (st *exportCursorState) filterAndAdvance(entries []*UnifiedLogEntry, want int, backendHitLimit bool) ([]*UnifiedLogEntry, bool) {
	if len(entries) == 0 {
		return nil, false
	}
	filtered := make([]*UnifiedLogEntry, 0, len(entries))
	skipped := 0
	for _, e := range entries {
		if e == nil {
			continue
		}
		if !st.cursorTs.IsZero() {
			if st.asc {
				if e.Timestamp.Before(st.cursorTs) {
					continue
				}
			} else {
				if e.Timestamp.After(st.cursorTs) {
					continue
				}
			}
			if e.Timestamp.Equal(st.cursorTs) && skipped < st.cursorSkip {
				skipped++
				continue
			}
		}
		filtered = append(filtered, e)
	}
	if len(filtered) == 0 {
		return nil, false
	}
	hasMore := backendHitLimit
	if len(filtered) > want {
		filtered = filtered[:want]
		hasMore = true
	}
	lastTs := filtered[len(filtered)-1].Timestamp
	sameCount := 0
	for i := len(filtered) - 1; i >= 0 && filtered[i].Timestamp.Equal(lastTs); i-- {
		sameCount++
	}
	if !st.cursorTs.IsZero() && lastTs.Equal(st.cursorTs) {
		sameCount += st.cursorSkip
	}
	maxSkip := st.maxSameTsSkip
	if maxSkip <= 0 {
		maxSkip = maxExportSameTimestampSk
	}
	if sameCount > maxSkip {
		st.advanceNanosecond(lastTs)
		return filtered, hasMore
	}
	st.cursorTs = lastTs
	st.cursorSkip = sameCount
	if st.asc {
		st.queryStart = st.cursorTs
	} else {
		st.queryEnd = st.cursorTs.Add(time.Nanosecond)
	}
	return filtered, hasMore
}

type vlogExportSource struct {
	client *VLogClient
	http   *http.Client
	logsQL string
	cursor exportCursorState
}

func newVLogExportSource(client *VLogClient, logsQL string, start, end time.Time, asc bool) *vlogExportSource {
	return &vlogExportSource{
		client: client,
		http:   exportHTTPClient(client.httpClient),
		logsQL: logsQL,
		cursor: exportCursorState{asc: asc, queryStart: start, queryEnd: end},
	}
}

func (s *vlogExportSource) NextBatch(ctx context.Context, want int) ([]*UnifiedLogEntry, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if want <= 0 {
		return nil, false, nil
	}
	fetchLimit := want + 1 + s.cursor.cursorSkip
	dir := "desc"
	if s.cursor.asc {
		dir = "asc"
	}
	form := url.Values{
		"query": {fmt.Sprintf("%s | sort by (_time) %s limit %d", s.logsQL, dir, fetchLimit)},
		"limit": {strconv.Itoa(fetchLimit)},
	}
	setVLogFormTimeRange(form, s.cursor.queryStart, s.cursor.queryEnd, false)
	body, err := s.client.openVLogPost(ctx, s.http, "/select/logsql/query", form)
	if err != nil {
		return nil, false, err
	}
	defer body.Close()
	entries, rawLines, err := parseVLogUnifiedLinesOrdered(body, s.cursor.asc)
	if err != nil {
		return nil, false, err
	}
	out, hasMore := s.cursor.filterAndAdvance(entries, want, rawLines >= fetchLimit)
	return out, hasMore, nil
}

func parseVLogUnifiedLinesOrdered(body io.Reader, asc bool) ([]*UnifiedLogEntry, int, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	entries := make([]*UnifiedLogEntry, 0)
	rawCount := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		rawCount++
		if entry, ok := ParseVLogUnifiedLine(line); ok {
			entries = append(entries, entry)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, rawCount, fmt.Errorf("读取VLog响应失败: %w", err)
	}
	sortUnifiedEntries(entries, asc)
	return entries, rawCount, nil
}

type lokiExportSource struct {
	client *LokiClient
	http   *http.Client
	logql  string
	cursor exportCursorState
}

func newLokiExportSource(client *LokiClient, logql string, start, end time.Time, asc bool) *lokiExportSource {
	return &lokiExportSource{
		client: client,
		http:   exportHTTPClient(client.httpClient),
		logql:  logql,
		cursor: exportCursorState{
			asc:           asc,
			queryStart:    start,
			queryEnd:      end,
			maxSameTsSkip: lokiMaxSameTimestampSkip,
		},
	}
}

func (s *lokiExportSource) NextBatch(ctx context.Context, want int) ([]*UnifiedLogEntry, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if want <= 0 {
		return nil, false, nil
	}
	if s.cursor.cursorSkip >= lokiExportMaxFetchLimit-1 && !s.cursor.cursorTs.IsZero() {
		s.cursor.advanceNanosecond(s.cursor.cursorTs)
	}
	if maxWant := lokiExportMaxFetchLimit - 1 - s.cursor.cursorSkip; maxWant > 0 && want > maxWant {
		want = maxWant
	}
	fetchLimit := min(want+1+s.cursor.cursorSkip, lokiExportMaxFetchLimit)
	dir := "BACKWARD"
	if s.cursor.asc {
		dir = "FORWARD"
	}
	params := url.Values{}
	params.Set("query", s.logql)
	params.Set("start", strconv.FormatInt(s.cursor.queryStart.UnixNano(), 10))
	params.Set("end", strconv.FormatInt(s.cursor.queryEnd.UnixNano(), 10))
	params.Set("limit", strconv.Itoa(fetchLimit))
	params.Set("direction", dir)

	reqURL := fmt.Sprintf("%s/loki/api/v1/query_range?%s", s.client.Endpoint(), params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, false, fmt.Errorf("创建请求失败: %w", err)
	}
	s.client.setRequestHeaders(req)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("请求Loki失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLokiExportRespBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("读取Loki响应失败: %w", err)
	}
	if int64(len(body)) > maxLokiExportRespBytes {
		return nil, false, fmt.Errorf("Loki单批响应超过 %d MiB 上限", maxLokiExportRespBytes>>20)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("Loki返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}
	var lokiResp LokiQueryResponse
	if err := json.Unmarshal(body, &lokiResp); err != nil {
		return nil, false, fmt.Errorf("解析Loki响应失败: %w", err)
	}
	if lokiResp.Status != "success" {
		return nil, false, fmt.Errorf("Loki查询失败: status=%s", lokiResp.Status)
	}
	rawValues := 0
	for _, stream := range lokiResp.Data.Result {
		rawValues += len(stream.Values)
	}
	entries := s.client.parseUnifiedLokiEntries(&lokiResp)
	sortUnifiedEntries(entries, s.cursor.asc)
	out, hasMore := s.cursor.filterAndAdvance(entries, want, rawValues >= fetchLimit)
	return out, hasMore, nil
}

func sortUnifiedEntries(entries []*UnifiedLogEntry, asc bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		if asc {
			return entries[i].Timestamp.Before(entries[j].Timestamp)
		}
		return entries[i].Timestamp.After(entries[j].Timestamp)
	})
}

func streamSingleExportSource(
	ctx context.Context, src exportBatchSource, limit int,
	writer *logExportFormatter, flush func() error, res *LogExportResult,
) error {
	for res.Exported < limit {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		want := min(LogExportBatchSize, limit-res.Exported)
		batch, hasMore, err := src.NextBatch(ctx, want)
		if err != nil {
			return err
		}
		for _, e := range batch {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := writer.WriteEntry(e); err != nil {
				return err
			}
			res.Exported++
		}
		if err := flush(); err != nil {
			return err
		}
		if res.Exported >= limit {
			res.Truncated = hasMore
			break
		}
		if !hasMore || len(batch) == 0 {
			break
		}
	}
	return nil
}

func streamLokiAndMWExport(
	ctx context.Context, loki *LokiClient, mwVLog *VLogClient, parsed *UnifiedParsedQuery,
	preK8sLQL, preMWLogsQL string,
	start, end time.Time, asc bool, limit int,
	writer *logExportFormatter, flush func() error, res *LogExportResult,
) error {
	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if incMW && !incK8s && mwVLog == nil {
		return fmt.Errorf("当前集群未配置中间件 VictoriaLogs 后端")
	}
	resolveLQL := func() (string, error) {
		if preK8sLQL != "" {
			return preK8sLQL, nil
		}
		return parsed.BuildK8sLogQL()
	}
	resolveMWQL := func() (string, error) {
		if preMWLogsQL != "" {
			return preMWLogsQL, nil
		}
		return parsed.BuildMiddlewareLogsQL()
	}
	if incK8s && (!incMW || mwVLog == nil) {
		lql, err := resolveLQL()
		if err != nil {
			return err
		}
		return streamSingleExportSource(ctx, newLokiExportSource(loki, lql, start, end, asc), limit, writer, flush, res)
	}
	if !incK8s && incMW {
		mwQL, err := resolveMWQL()
		if err != nil {
			return err
		}
		return streamSingleExportSource(ctx, newVLogExportSource(mwVLog, mwQL, start, end, asc), limit, writer, flush, res)
	}

	lql, err := resolveLQL()
	if err != nil {
		return err
	}
	mwQL, err := resolveMWQL()
	if err != nil {
		return err
	}

	var k8sHasMore, mwHasMore bool
	k8sSrc := newLokiExportSource(loki, lql, start, end, asc)
	mwSrc := newVLogExportSource(mwVLog, mwQL, start, end, asc)
	var k8sBuf, mwBuf []*UnifiedLogEntry
	k8sDone, mwDone := false, false
	sinceFlush := 0

	refill := func(isK8s bool) error {
		want := min(LogExportBatchSize, max(1, limit-res.Exported))
		if isK8s {
			batch, more, qErr := k8sSrc.NextBatch(ctx, want)
			if qErr != nil {
				return qErr
			}
			k8sBuf, k8sHasMore = batch, more
			if len(k8sBuf) == 0 {
				k8sDone = true
			}
			return nil
		}
		batch, more, qErr := mwSrc.NextBatch(ctx, want)
		if qErr != nil {
			mwDone = true
			mwHasMore = false
			res.Warnings = append(res.Warnings, "中间件日志引擎暂不可达，已降级仅导出 Kubernetes 日志")
			logger.Warn("StreamExport middleware VLog failed during dual export: %v", qErr)
			return nil
		}
		mwBuf, mwHasMore = batch, more
		if len(mwBuf) == 0 {
			mwDone = true
		}
		return nil
	}

	for res.Exported < limit {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(k8sBuf) == 0 && !k8sDone {
			if err := refill(true); err != nil {
				return err
			}
		}
		if len(mwBuf) == 0 && !mwDone {
			if err := refill(false); err != nil {
				return err
			}
		}
		if len(k8sBuf) == 0 && len(mwBuf) == 0 {
			break
		}
		var next *UnifiedLogEntry
		switch {
		case len(k8sBuf) == 0:
			next = mwBuf[0]
			mwBuf = mwBuf[1:]
			if len(mwBuf) == 0 && !mwHasMore {
				mwDone = true
			}
		case len(mwBuf) == 0:
			next = k8sBuf[0]
			k8sBuf = k8sBuf[1:]
			if len(k8sBuf) == 0 && !k8sHasMore {
				k8sDone = true
			}
		default:
			takeK8s := k8sBuf[0].Timestamp.Before(mwBuf[0].Timestamp)
			if !asc {
				takeK8s = k8sBuf[0].Timestamp.After(mwBuf[0].Timestamp)
			}
			if k8sBuf[0].Timestamp.Equal(mwBuf[0].Timestamp) {
				takeK8s = true
			}
			if takeK8s {
				next = k8sBuf[0]
				k8sBuf = k8sBuf[1:]
				if len(k8sBuf) == 0 && !k8sHasMore {
					k8sDone = true
				}
			} else {
				next = mwBuf[0]
				mwBuf = mwBuf[1:]
				if len(mwBuf) == 0 && !mwHasMore {
					mwDone = true
				}
			}
		}
		if err := writer.WriteEntry(next); err != nil {
			return err
		}
		res.Exported++
		sinceFlush++
		if sinceFlush >= LogExportBatchSize {
			if err := flush(); err != nil {
				return err
			}
			sinceFlush = 0
		}
	}
	if res.Exported >= limit && (len(k8sBuf) > 0 || k8sHasMore || len(mwBuf) > 0 || mwHasMore) {
		res.Truncated = true
	}
	return flush()
}
