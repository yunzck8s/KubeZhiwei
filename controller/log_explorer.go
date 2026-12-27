package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/wonderivan/logger"
)

// LogExplorer 统一日志探索器接口（跨 K8s/中间件日志检索、分面、聚类、多维分析、AI NLQ/摘要、共享视图与 Live Tail）。
var LogExplorer logExplorer

type logExplorer struct {
	viewsMgr *service.LogSavedViewsManager
}

type logExplorerBaseQuery struct {
	Cluster string `form:"cluster"`
	Query   string `form:"q"`
	Start   string `form:"start"`
	End     string `form:"end"`
}

func (e *logExplorer) viewsManager() *service.LogSavedViewsManager {
	if e != nil && e.viewsMgr != nil {
		return e.viewsMgr
	}
	return service.GlobalLogSavedViews()
}

func ensureSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func requireLogUnified(ctx *gin.Context) *service.LogUnifiedService {
	if service.LogUnified == nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "统一日志服务未初始化", "data": nil})
		return nil
	}
	return service.LogUnified
}

func parseExplorerTimeRange(startRaw, endRaw string) (time.Time, time.Time, error) {
	var start, end time.Time
	if s := strings.TrimSpace(startRaw); s != "" {
		t, err := parseLogTimestampParam(s)
		if err != nil {
			return time.Time{}, time.Time{}, &service.KeywordValidationError{Msg: "start 时间格式错误，需为 RFC3339: " + err.Error()}
		}
		start = t
	}
	if e := strings.TrimSpace(endRaw); e != "" {
		t, err := parseLogTimestampParam(e)
		if err != nil {
			return time.Time{}, time.Time{}, &service.KeywordValidationError{Msg: "end 时间格式错误，需为 RFC3339: " + err.Error()}
		}
		end = t
	}
	return start, end, nil
}

func bindExplorerTimeWindow(ctx *gin.Context, dst any, startRaw, endRaw *string) (time.Time, time.Time, bool) {
	if err := ctx.ShouldBindQuery(dst); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return time.Time{}, time.Time{}, false
	}
	start, end, err := parseExplorerTimeRange(*startRaw, *endRaw)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

func parseCSVQueryArray(vals []string) []string {
	out := make([]string, 0, len(vals))
	for _, raw := range vals {
		for _, part := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func respondLogExplorerError(ctx *gin.Context, err error) {
	status := http.StatusInternalServerError
	switch {
	case service.IsKeywordValidationError(err), errors.Is(err, service.ErrLogViewValidation):
		status = http.StatusBadRequest
	case errors.Is(err, service.ErrLogViewBuiltinImmutable):
		status = http.StatusForbidden
	case errors.Is(err, service.ErrLogViewNotFound):
		status = http.StatusNotFound
	case errors.Is(err, service.ErrLogViewsPersistence):
		status = http.StatusInternalServerError
	case strings.Contains(err.Error(), "未配置可用的大模型供应商凭据"):
		status = http.StatusServiceUnavailable
	}
	msg := err.Error()
	if status == http.StatusInternalServerError {
		logger.Warn("LogExplorer 内部错误: %v", err)
		msg = "服务器内部错误，请稍后重试"
	}
	ctx.JSON(status, gin.H{"msg": msg, "data": nil})
}

func respondExplorerData(ctx *gin.Context, data any) {
	ctx.JSON(http.StatusOK, gin.H{"msg": "success", "data": data})
}

func respondViewResult(ctx *gin.Context, key string, val any, warning string, err error) {
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	msg := "success"
	if strings.TrimSpace(warning) != "" {
		msg = warning
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  msg,
		"data": gin.H{key: val, "persistence_warning": warning},
	})
}

func normalizeSavedViewSlices(v service.LogSavedView) service.LogSavedView {
	v.Columns = ensureSlice(v.Columns)
	return v
}

// GetMeta 查询指定集群日志后端及能力矩阵：GET /api/k8s/logs/meta
func (e *logExplorer) GetMeta(ctx *gin.Context) {
	cluster := ctx.Query("cluster")
	if !requireLogExplorerAnyRead(ctx, cluster) {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer GetMeta cluster=%s", cluster)
	data, err := svc.GetMeta(ctx.Request.Context(), cluster)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	if p := middle.GetPrincipal(ctx); p != nil && !service.PrincipalHasClusterPerm(p, cluster, "monitor.observability.read") {
		data.MiddlewareVLogAvailable = false
	}
	respondExplorerData(ctx, data)
}

// QueryUnified 执行统一跨源日志检索：GET /api/k8s/logs/unified/query
func (e *logExplorer) QueryUnified(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		Limit       int    `form:"limit"`
		Cursor      string `form:"cursor"`
		ServicePort int    `form:"service_port"`
		KeywordExpr string `form:"keyword_expr"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	exprNode, err := service.ParseKeywordExprJSON(params.KeywordExpr)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	excludes, err := service.ParseExcludesParam(ctx.QueryArray("excludes"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer QueryUnified cluster=%s q=%q limit=%d", params.Cluster, scopedQ, params.Limit)
	data, err := svc.Query(ctx.Request.Context(), params.Cluster, service.UnifiedQueryRequest{
		Query: scopedQ, Start: start, End: end, Limit: params.Limit,
		Cursor: params.Cursor, ServicePort: params.ServicePort, KeywordExpr: exprNode, Excludes: excludes,
	})
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Entries = ensureSlice(data.Entries)
	data.SourcesQueried = ensureSlice(data.SourcesQueried)
	data.Warnings = ensureSlice(data.Warnings)
	respondExplorerData(ctx, data)
}

// ExportLogs 流式导出多格式统一日志（txt/log/csv/jsonl）：GET /api/k8s/logs/export
func (e *logExplorer) ExportLogs(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		Format      string `form:"format"`
		Order       string `form:"order"`
		Limit       int    `form:"limit"`
		Fields      string `form:"fields"`
		Filename    string `form:"filename"`
		ServicePort int    `form:"service_port"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	req := service.LogExportRequest{
		Redact:      service.ForceAgentLogExportRedaction(),
		Cluster:     params.Cluster,
		Query:       params.Query,
		Start:       start,
		End:         end,
		Format:      params.Format,
		Order:       params.Order,
		Limit:       params.Limit,
		Fields:      service.ParseLogExportFields(params.Fields),
		Filename:    params.Filename,
		ServicePort: params.ServicePort,
	}
	live := strings.HasPrefix(req.Query, service.LiveLogExportQueryPrefix)
	if live {
		p := middle.GetPrincipal(ctx)
		if p == nil {
			RespondForbidden(ctx, service.ErrLiveLogExportForbidden.Error())
			return
		}
		saved, err := service.ResolveLiveLogExport(ctx.Request.Context(), req.Query, p.User.ID, req.Cluster)
		if err != nil {
			status := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, service.ErrLiveLogExportExpired):
				status = http.StatusGone
			case errors.Is(err, service.ErrLiveLogExportForbidden):
				status = http.StatusForbidden
			}
			ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		req = saved
	}
	req.Query, ok = authorizeLogDSLOrRespond(ctx, req.Cluster, req.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	plan, err := svc.PrepareLogExport(ctx.Request.Context(), req)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}

	ctx.Header("Content-Type", service.ExportContentType(plan.Format))
	ctx.Header("Content-Disposition", FormatContentDispositionAttachment(plan.Filename))
	ctx.Header("Cache-Control", "no-store")
	ctx.Header("X-Content-Type-Options", "nosniff")
	ctx.Status(http.StatusOK)

	logger.Debug("LogExplorer ExportLogs cluster=%s format=%s order=%s limit=%d", plan.Cluster, plan.Format, plan.Order, plan.Limit)
	if live {
		const trailer = "X-Kubea-Export-Byte-Limit"
		ctx.Header("Trailer", trailer)
		var truncated bool
		truncated, err = svc.StreamLiveLogExport(ctx.Request.Context(), plan, ctx.Writer)
		ctx.Header(trailer, strconv.FormatBool(truncated))
	} else {
		_, err = svc.StreamExport(ctx.Request.Context(), plan, ctx.Writer)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Warn("流式导出统一日志失败: %v", err)
	}
}

// GetHistogram 查询日志时间分布直方图：GET /api/k8s/logs/unified/histogram
func (e *logExplorer) GetHistogram(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		Buckets int `form:"buckets"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer GetHistogram cluster=%s q=%q buckets=%d", params.Cluster, scopedQ, params.Buckets)
	data, err := svc.Histogram(ctx.Request.Context(), params.Cluster, scopedQ, start, end, params.Buckets)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Buckets = ensureSlice(data.Buckets)
	respondExplorerData(ctx, data)
}

// GetFacets 查询左侧分面聚合与异常归因洞察：GET /api/k8s/logs/unified/facets
func (e *logExplorer) GetFacets(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		Limit int `form:"limit"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer GetFacets cluster=%s q=%q limit=%d", params.Cluster, scopedQ, params.Limit)
	data, err := svc.Facets(ctx.Request.Context(), params.Cluster, scopedQ, start, end, params.Limit)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Facets = ensureSlice(data.Facets)
	for i := range data.Facets {
		data.Facets[i].Values = ensureSlice(data.Facets[i].Values)
	}
	data.Outliers = ensureSlice(data.Outliers)
	respondExplorerData(ctx, data)
}

// GetFields 查询日志可用字段目录及候选值：GET /api/k8s/logs/unified/fields
func (e *logExplorer) GetFields(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		Field  string `form:"field"`
		Search string `form:"search"`
		Limit  int    `form:"limit"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer GetFields cluster=%s field=%s search=%q q=%q", params.Cluster, params.Field, params.Search, scopedQ)
	data, err := svc.FieldsWithSearch(ctx.Request.Context(), params.Cluster, params.Field, params.Search, scopedQ, start, end, params.Limit)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Fields = ensureSlice(data.Fields)
	data.Values = ensureSlice(data.Values)
	respondExplorerData(ctx, data)
}

// GetPatterns 查询 Drain 日志模板聚类：GET /api/k8s/logs/unified/patterns
func (e *logExplorer) GetPatterns(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		SampleLimit int `form:"sample_limit"`
		MaxPatterns int `form:"max_patterns"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer GetPatterns cluster=%s q=%q", params.Cluster, scopedQ)
	data, err := svc.Patterns(ctx.Request.Context(), params.Cluster, service.UnifiedPatternsRequest{
		Query: scopedQ, Start: start, End: end, SampleLimit: params.SampleLimit, MaxPatterns: params.MaxPatterns,
	})
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Patterns = ensureSlice(data.Patterns)
	for i := range data.Patterns {
		data.Patterns[i].Tokens = ensureSlice(data.Patterns[i].Tokens)
		for j := range data.Patterns[i].Tokens {
			data.Patterns[i].Tokens[j].TopValues = ensureSlice(data.Patterns[i].Tokens[j].TopValues)
		}
	}
	respondExplorerData(ctx, data)
}

// GetAnalytics 执行多维分组统计聚合：GET /api/k8s/logs/unified/analytics
func (e *logExplorer) GetAnalytics(ctx *gin.Context) {
	var params struct {
		logExplorerBaseQuery
		ChartType   string `form:"chart_type"`
		Metric      string `form:"metric"`
		MetricField string `form:"metric_field"`
		Step        string `form:"step"`
		Limit       int    `form:"limit"`
	}
	start, end, ok := bindExplorerTimeWindow(ctx, &params, &params.Start, &params.End)
	if !ok {
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, params.Cluster, params.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	groupBy := parseCSVQueryArray(ctx.QueryArray("group_by"))
	logger.Debug("LogExplorer GetAnalytics cluster=%s chart=%s groupBy=%v", params.Cluster, params.ChartType, groupBy)
	data, err := svc.Analytics(ctx.Request.Context(), params.Cluster, service.UnifiedAnalyticsRequest{
		Query: scopedQ, Start: start, End: end, ChartType: params.ChartType, GroupBy: groupBy,
		Metric: params.Metric, MetricField: params.MetricField, Step: params.Step, Limit: params.Limit,
	})
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.GroupBy = ensureSlice(data.GroupBy)
	data.Series = ensureSlice(data.Series)
	for i := range data.Series {
		data.Series[i].Points = ensureSlice(data.Series[i].Points)
	}
	data.Rows = ensureSlice(data.Rows)
	data.SupportedDimensions = ensureSlice(data.SupportedDimensions)
	respondExplorerData(ctx, data)
}

// AskNLQ 自然语言转统一日志查询 DSL：POST /api/k8s/logs/nlq
func (e *logExplorer) AskNLQ(ctx *gin.Context) {
	var req service.LogNLQRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	if !requireLogExplorerAnyRead(ctx, req.Cluster) {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	logger.Debug("LogExplorer AskNLQ cluster=%s", req.Cluster)
	data, err := svc.TranslateNLQ(ctx.Request.Context(), req.Cluster, req)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Warnings = ensureSlice(data.Warnings)
	if data.Analytics != nil {
		data.Analytics.GroupBy = ensureSlice(data.Analytics.GroupBy)
	}
	respondExplorerData(ctx, data)
}

// Summarize 生成错误日志 AI 根因摘要与排查建议：POST /api/k8s/logs/summarize
func (e *logExplorer) Summarize(ctx *gin.Context) {
	var req service.LogSummarizeRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	scopedQ, ok := authorizeLogDSLOrRespond(ctx, req.Cluster, req.Query)
	if !ok {
		return
	}
	svc := requireLogUnified(ctx)
	if svc == nil {
		return
	}
	req.Query = scopedQ
	logger.Debug("LogExplorer Summarize cluster=%s q=%q", req.Cluster, req.Query)
	data, err := svc.SummarizeErrors(ctx.Request.Context(), req.Cluster, req)
	if err != nil {
		respondLogExplorerError(ctx, err)
		return
	}
	data.Suggestions = ensureSlice(data.Suggestions)
	data.TopPatterns = ensureSlice(data.TopPatterns)
	respondExplorerData(ctx, data)
}

// ListViews 查询全部内置及团队共享保存视图：GET /api/k8s/logs/views
func (e *logExplorer) ListViews(ctx *gin.Context) {
	if !requireLogExplorerAnyRead(ctx, ctx.Query("cluster")) {
		return
	}
	views, warning, err := e.viewsManager().List()
	if err == nil {
		views = ensureSlice(views)
		for i := range views {
			views[i] = normalizeSavedViewSlices(views[i])
		}
	}
	respondViewResult(ctx, "views", views, warning, err)
}

// CreateView 创建团队共享保存视图：POST /api/k8s/logs/views
func (e *logExplorer) CreateView(ctx *gin.Context) {
	if !requireLogViewWrite(ctx, ctx.Query("cluster")) {
		return
	}
	var req service.LogSavedView
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	created, warning, err := e.viewsManager().Create(req)
	if err == nil {
		created = normalizeSavedViewSlices(created)
	}
	respondViewResult(ctx, "view", created, warning, err)
}

// UpdateView 更新团队共享保存视图：PUT /api/k8s/logs/views/:id
func (e *logExplorer) UpdateView(ctx *gin.Context) {
	if !requireLogViewWrite(ctx, ctx.Query("cluster")) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	var req service.LogSavedView
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	updated, warning, err := e.viewsManager().Update(id, req)
	if err == nil {
		updated = normalizeSavedViewSlices(updated)
	}
	respondViewResult(ctx, "view", updated, warning, err)
}

// DeleteView 删除团队共享保存视图：DELETE /api/k8s/logs/views/:id
func (e *logExplorer) DeleteView(ctx *gin.Context) {
	if !requireLogViewWrite(ctx, ctx.Query("cluster")) {
		return
	}
	id := strings.TrimSpace(ctx.Param("id"))
	warning, err := e.viewsManager().Delete(id)
	respondViewResult(ctx, "id", id, warning, err)
}

func parseTailLinesParam(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, &service.KeywordValidationError{Msg: "tail_lines 必须为非负整数"}
	}
	return n, nil
}

func writeTailFrame(conn *websocket.Conn, frame service.LogTailFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(logWsWriteTimeout))
	return conn.WriteMessage(websocket.TextMessage, payload)
}

// TailWS 统一实时日志流 WebSocket：GET /ws/logs/tail
func (e *logExplorer) TailWS(c *gin.Context) {
	cluster, rawQuery := c.Query("cluster"), c.Query("q")
	scopedQ, dslErr := service.AuthorizeAndScopeLogDSL(cluster, rawQuery, middle.GetPrincipal(c))
	if dslErr != nil {
		if errors.Is(dslErr, service.ErrLogExplorerForbidden) {
			RespondForbidden(c, dslErr.Error())
			return
		}
		if !requireLogExplorerAnyRead(c, cluster) {
			return
		}
	}

	conn, err := logWsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error("unified log tail ws upgrade failed: %v\n", err)
		return
	}
	defer conn.Close()

	if dslErr != nil {
		_ = writeTailFrame(conn, service.LogTailFrame{Type: service.LogTailTypeError, Message: dslErr.Error(), TS: time.Now().UTC().Format(time.RFC3339Nano)})
		return
	}

	svc := service.LogUnified
	if svc == nil {
		_ = writeTailFrame(conn, service.LogTailFrame{Type: service.LogTailTypeError, Message: "统一日志服务未初始化", TS: time.Now().UTC().Format(time.RFC3339Nano)})
		return
	}

	tailLines, err := parseTailLinesParam(c.Query("tail_lines"))
	if err != nil {
		_ = writeTailFrame(conn, service.LogTailFrame{Type: service.LogTailTypeError, Message: err.Error(), TS: time.Now().UTC().Format(time.RFC3339Nano)})
		return
	}
	logger.Debug("LogExplorer TailWS cluster=%s q=%q tail_lines=%d", cluster, scopedQ, tailLines)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if _, _, rErr := conn.ReadMessage(); rErr != nil {
				cancel()
				return
			}
		}
	}()

	emittedErr := false
	err = svc.StreamTail(ctx, cluster, scopedQ, tailLines, func(frame service.LogTailFrame) error {
		if frame.Type == service.LogTailTypeError {
			emittedErr = true
		}
		if wErr := writeTailFrame(conn, frame); wErr != nil {
			cancel()
			return wErr
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		if !emittedErr {
			_ = writeTailFrame(conn, service.LogTailFrame{Type: service.LogTailTypeError, Message: err.Error(), TS: time.Now().UTC().Format(time.RFC3339Nano)})
		}
		return
	}
	if ctx.Err() == nil {
		_ = conn.SetWriteDeadline(time.Now().Add(logWsWriteTimeout))
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	}
}
