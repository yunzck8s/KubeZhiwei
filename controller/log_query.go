package controller

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

const (
	defaultLogQueryLimit = 200
	maxLogQueryLimit     = 1000
)

// LogQuery 日志查询接口（VictoriaLogs/Loki，按集群 K8s 版本自动选择 backend）
var LogQuery logQuery

type logQuery struct{}

func parseLogTimestampParam(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func parseOptionalContextLines(ctx *gin.Context, key string, defaultVal int) (int, error) {
	raw, exists := ctx.GetQuery(key)
	if !exists || strings.TrimSpace(raw) == "" {
		return defaultVal, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0, &service.KeywordValidationError{Msg: key + " 必须为非负整数"}
	}
	return n, nil
}

// QueryLogs 通用日志查询：GET /api/k8s/logs/query
func (l *logQuery) QueryLogs(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `form:"cluster"`
		Namespace   string `form:"namespace"`
		App         string `form:"app"`
		Pod         string `form:"pod"`
		Container   string `form:"container"`
		Keyword     string `form:"keyword"`
		Exclude     string `form:"exclude"`
		KeywordExpr string `form:"keyword_expr"`
		Start       string `form:"start"`
		End         string `form:"end"`
		Limit       int    `form:"limit"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}

	// 集群名归一到已注册集群（前端不再携带 cluster 参数，外部调用方可能带任意值）
	params.Cluster = service.K8s.Normalize(params.Cluster)
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "log.read")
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

	end := time.Now()
	if params.End != "" {
		t, err := parseLogTimestampParam(params.End)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "end 时间格式错误，需为 RFC3339: " + err.Error(), "data": nil})
			return
		}
		end = t
	}

	start := end.Add(-time.Hour)
	if params.Start != "" {
		t, err := parseLogTimestampParam(params.Start)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "start 时间格式错误，需为 RFC3339: " + err.Error(), "data": nil})
			return
		}
		start = t
	}

	limit := params.Limit
	if limit <= 0 {
		limit = defaultLogQueryLimit
	}
	if limit > maxLogQueryLimit {
		limit = maxLogQueryLimit
	}

	if service.LogQuery == nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "日志查询服务未初始化", "data": nil})
		return
	}

	queryNS := params.Namespace
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
		}
	}
	entries, err := service.LogQuery.QueryLogs(ctx, params.Cluster, service.LogQueryParams{
		Namespace:   queryNS,
		App:         params.App,
		Pod:         params.Pod,
		Container:   params.Container,
		Keyword:     params.Keyword,
		Exclude:     params.Exclude,
		KeywordExpr: exprNode,
		Excludes:    excludes,
		Start:       start,
		End:         end,
		Limit:       limit,
	})
	if err != nil {
		status := http.StatusInternalServerError
		if service.IsKeywordValidationError(err) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 {
		allowSet := NamespaceListSet(allowed)
		filtered := make([]*service.LogEntry, 0, len(entries))
		for _, item := range entries {
			if item != nil && allowSet[item.Namespace] {
				filtered = append(filtered, item)
			}
		}
		entries = filtered
	}

	if len(entries) == 0 {
		ctx.JSON(http.StatusOK, gin.H{
			"msg": "此区间没有日志输出",
			"data": gin.H{
				"entries": []*service.LogEntry{},
				"total":   0,
				"message": "此区间没有日志输出",
			},
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg": "success",
		"data": gin.H{
			"entries": entries,
			"total":   len(entries),
		},
	})
}

// QueryLogContext K8s 容器单流精确行数上下文查询：GET /api/k8s/logs/context
func (l *logQuery) QueryLogContext(ctx *gin.Context) {
	params := new(struct {
		Cluster          string `form:"cluster"`
		Namespace        string `form:"namespace"`
		Pod              string `form:"pod"`
		Container        string `form:"container"`
		Stream           string `form:"stream"`
		AnchorTs         string `form:"anchor_ts"`
		AnchorMessage    string `form:"anchor_message"`
		AnchorMsg        string `form:"anchor_msg"`
		AnchorOccurrence int    `form:"anchor_occurrence"`
		CursorDir        string `form:"cursor_dir"`
		SkipAtCursor     int    `form:"skip_at_cursor"`
	})
	if err := ctx.Bind(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}

	if strings.TrimSpace(params.Namespace) == "" || strings.TrimSpace(params.Pod) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "namespace 与 pod 不能为空", "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "log.read") {
		return
	}
	if strings.TrimSpace(params.AnchorTs) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "anchor_ts 不能为空", "data": nil})
		return
	}
	anchorTs, err := parseLogTimestampParam(strings.TrimSpace(params.AnchorTs))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "anchor_ts 时间格式错误，需为 RFC3339Nano: " + err.Error(), "data": nil})
		return
	}

	cursorDir := service.LogContextCursorDir(strings.TrimSpace(params.CursorDir))
	defBefore, defAfter := 10, 10
	if cursorDir == service.CursorDirBefore {
		defBefore, defAfter = 20, 0
	} else if cursorDir == service.CursorDirAfter {
		defBefore, defAfter = 0, 20
	}
	beforeCount, err := parseOptionalContextLines(ctx, "before", defBefore)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	afterCount, err := parseOptionalContextLines(ctx, "after", defAfter)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}

	if service.LogQuery == nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "日志查询服务未初始化", "data": nil})
		return
	}

	anchorMessage := params.AnchorMessage
	if anchorMessage == "" {
		anchorMessage = params.AnchorMsg
	}

	res, err := service.LogQuery.QueryLogContext(ctx, service.K8s.Normalize(params.Cluster), service.K8sLogContextParams{
		Namespace:        params.Namespace,
		Pod:              params.Pod,
		Container:        params.Container,
		Stream:           params.Stream,
		AnchorTs:         anchorTs,
		AnchorMessage:    anchorMessage,
		AnchorOccurrence: params.AnchorOccurrence,
		Before:           beforeCount,
		After:            afterCount,
		CursorDir:        cursorDir,
		SkipAtCursor:     params.SkipAtCursor,
	})
	if err != nil {
		status := http.StatusInternalServerError
		if service.IsKeywordValidationError(err) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{"msg": err.Error(), "data": nil})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "success",
		"data": res,
	})
}
