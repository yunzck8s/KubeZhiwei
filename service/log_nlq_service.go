package service

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

const (
	nlqGroundingTTL        = 60 * time.Second
	nlqK8sProbeTimeout     = 3 * time.Second
	nlqBackendProbeTimeout = 2 * time.Second
	nlqLLMTimeout          = 25 * time.Second
	nlqDefaultMaxSamples   = 80
	nlqMaxAllowedSamples   = 200
	nlqMaxPromptRunes      = 2000
	nlqMaxGroundingItems   = 30
	nlqMaxSummaryGroups    = 15
	nlqMissingCredsErrMsg  = "未配置可用的大模型供应商凭据，请先在 AI 设置中添加"
)

// LogNLQRequest 自然语言日志检索（NLQ）请求。
type LogNLQRequest struct {
	Cluster      string `json:"cluster"`
	Prompt       string `json:"prompt"`
	CurrentQuery string `json:"current_query"`
	CurrentRange string `json:"current_range"`
	CurrentView  string `json:"current_view"`
}

// LogNLQTimeRange NLQ 推理出的时间范围意图（预设或精确起止）。
type LogNLQTimeRange struct {
	Preset string `json:"preset,omitempty"`
	Start  string `json:"start,omitempty"`
	End    string `json:"end,omitempty"`
}

// LogNLQAnalyticsIntent NLQ 推理出的统计分析视图意图。
type LogNLQAnalyticsIntent struct {
	ChartType   string   `json:"chart_type,omitempty"`
	GroupBy     []string `json:"group_by,omitempty"`
	Metric      string   `json:"metric,omitempty"`
	MetricField string   `json:"metric_field,omitempty"`
}

// LogNLQExportIntent NLQ 推理出的多格式日志导出意图。
type LogNLQExportIntent struct {
	Format       string `json:"format,omitempty"`
	Order        string `json:"order,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	FilenameHint string `json:"filename_hint,omitempty"`
}

// LogNLQResponse NLQ 翻译响应。
type LogNLQResponse struct {
	Query       string                 `json:"query"`
	Explanation string                 `json:"explanation"`
	Action      string                 `json:"action,omitempty"`
	TimeRange   *LogNLQTimeRange       `json:"time_range,omitempty"`
	ViewMode    string                 `json:"view_mode,omitempty"`
	Analytics   *LogNLQAnalyticsIntent `json:"analytics,omitempty"`
	Export      *LogNLQExportIntent    `json:"export,omitempty"`
	Warnings    []string               `json:"warnings"`
	Model       string                 `json:"model"`
}

// LogSummarizeRequest 日志异常 AI 摘要请求。
type LogSummarizeRequest struct {
	Cluster    string    `json:"cluster"`
	Query      string    `json:"q"`
	Start      time.Time `json:"-"`
	End        time.Time `json:"-"`
	StartRaw   string    `json:"start"`
	EndRaw     string    `json:"end"`
	MaxSamples int       `json:"max_samples"`
}

// LogSummarizeResponse 日志异常 AI 摘要与排查建议响应。
type LogSummarizeResponse struct {
	Summary        string   `json:"summary"`
	Suggestions    []string `json:"suggestions"`
	AnalyzedCount  int      `json:"analyzed_count"`
	TopPatterns    []string `json:"top_patterns"`
	DeepDivePrompt string   `json:"deep_dive_prompt"`
	Model          string   `json:"model"`
}

var (
	nlqDirectLLMCaller = CallAnthropicDirect
	nlqDirectCredsFunc = func() []*AgentCredentials { return ResolveDirectLLMCredentials(Agent, nil) }
	nlqGroundingMu     sync.Mutex
	nlqGroundingCache  = map[*LogUnifiedService]map[string]nlqClusterGrounding{}
)

type nlqClusterGrounding struct {
	PrimaryBackend                                        string
	Namespaces, Services, Hosts, MWApps, MWHosts, MWInsts []string
	FetchedAt                                             time.Time
}

func (s *LogUnifiedService) getCachedGrounding(ctx context.Context, cluster string) nlqClusterGrounding {
	nlqGroundingMu.Lock()
	if g, ok := nlqGroundingCache[s][cluster]; ok && time.Since(g.FetchedAt) < nlqGroundingTTL {
		nlqGroundingMu.Unlock()
		return g
	}
	nlqGroundingMu.Unlock()
	g := s.collectClusterGrounding(ctx, cluster)
	nlqGroundingMu.Lock()
	if nlqGroundingCache[s] == nil {
		nlqGroundingCache[s] = map[string]nlqClusterGrounding{}
	}
	nlqGroundingCache[s][cluster] = g
	nlqGroundingMu.Unlock()
	return g
}

func (s *LogUnifiedService) resolveGroundingK8sClient(cluster string) kubernetes.Interface {
	var client kubernetes.Interface
	if s != nil && s.resolver != nil && s.resolver.getClient != nil {
		client, _ = s.resolver.getClient(cluster)
	}
	if client == nil {
		client, _ = K8s.GetClient(cluster)
	}
	if cs, ok := client.(*kubernetes.Clientset); ok && (cs == nil || cs.CoreV1().RESTClient() == nil) {
		return nil // 防御单测注入的零值 &kubernetes.Clientset{}
	}
	return client
}

func addBoundedKey(dst map[string]struct{}, v string) {
	if v = strings.TrimSpace(v); v != "" && len(dst) < nlqMaxGroundingItems*2 {
		dst[v] = struct{}{}
	}
}

func addNames[T any](items []T, nameFn func(T) string, dst map[string]struct{}) {
	for _, it := range items {
		addBoundedKey(dst, nameFn(it))
	}
}

func (s *LogUnifiedService) collectClusterGrounding(ctx context.Context, cluster string) nlqClusterGrounding {
	g := nlqClusterGrounding{FetchedAt: time.Now()}
	if s == nil {
		return g
	}
	probeCtx, cancel := context.WithTimeout(ctx, nlqK8sProbeTimeout)
	defer cancel()

	var backend LogQueryBackend
	if s.resolver != nil {
		if b, err := s.resolver.ResolveForCluster(probeCtx, cluster); err == nil && b != nil {
			backend, g.PrimaryBackend = b, string(b.Type())
		}
	}
	nsSet, svcSet, hostSet := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	podMetaFn := func(p *corev1.Pod) string {
		if p == nil {
			return ""
		}
		addBoundedKey(hostSet, p.Spec.NodeName)
		return firstNonEmptyString(p.Labels["app"], p.Labels["app.kubernetes.io/name"], p.Labels["k8s-app"])
	}
	if l, err := InformerMgr.GetListers(cluster); err == nil && l != nil {
		if l.Namespaces != nil {
			xs, _ := l.Namespaces.List(labels.Everything())
			addNames(xs, func(x *corev1.Namespace) string { return x.Name }, nsSet)
		}
		if l.Services != nil {
			xs, _ := l.Services.List(labels.Everything())
			addNames(xs, func(x *corev1.Service) string { return x.Name }, svcSet)
		}
		if l.Pods != nil {
			ps, _ := l.Pods.List(labels.Everything())
			addNames(ps, podMetaFn, svcSet)
		}
		if l.Nodes != nil {
			xs, _ := l.Nodes.List(labels.Everything())
			addNames(xs, func(x *corev1.Node) string { return x.Name }, hostSet)
		}
	} else if kc := s.resolveGroundingK8sClient(cluster); kc != nil {
		opts := metav1.ListOptions{Limit: 100}
		if l, e := kc.CoreV1().Namespaces().List(probeCtx, opts); e == nil {
			addNames(l.Items, func(x corev1.Namespace) string { return x.Name }, nsSet)
		}
		if l, e := kc.CoreV1().Services("").List(probeCtx, opts); e == nil {
			addNames(l.Items, func(x corev1.Service) string { return x.Name }, svcSet)
		}
		if l, e := kc.CoreV1().Nodes().List(probeCtx, opts); e == nil {
			addNames(l.Items, func(x corev1.Node) string { return x.Name }, hostSet)
		}
		if len(svcSet) == 0 {
			if l, e := kc.CoreV1().Pods("").List(probeCtx, opts); e == nil {
				for i := range l.Items {
					addBoundedKey(svcSet, podMetaFn(&l.Items[i]))
				}
			}
		}
	}

	mwHostSet, mwInstSet := map[string]struct{}{}, map[string]struct{}{}
	mwClient, _ := backend.(*VLogClient)
	if s.mwVLog != nil {
		mwClient = s.mwVLog
	}
	if mwClient != nil {
		now := time.Now().UTC()
		probe := func(field string, dst map[string]struct{}) {
			c2, cancel2 := context.WithTimeout(probeCtx, nlqBackendProbeTimeout)
			defer cancel2()
			if hits, err := mwClient.GetFieldValuesWindow(c2, `{service_type="middleware-binary"}`, field, now.Add(-time.Hour), now, 20); err == nil {
				addNames(hits, func(h FieldValueHit) string { return h.Value }, dst)
			}
		}
		runConcurrent(func() { probe("host", mwHostSet) }, func() { probe("instance", mwInstSet) })
	}
	g.Namespaces, g.Services, g.Hosts = sortedTopKeys(nsSet, nlqMaxGroundingItems), sortedTopKeys(svcSet, nlqMaxGroundingItems), sortedTopKeys(hostSet, nlqMaxGroundingItems)
	g.MWHosts, g.MWInsts = sortedTopKeys(mwHostSet, nlqMaxGroundingItems), sortedTopKeys(mwInstSet, nlqMaxGroundingItems)
	return g
}

func sortedTopKeys(m map[string]struct{}, max int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}

const nlqSystemPrompt = `你是 KubeZhiwei 统一日志探索器的自然语言转 DSL 与运维动作翻译器。请严格输出单个 JSON 对象（禁止输出 Markdown 代码块外文字）。
DSL 规范：
1. 合法筛选项：source:(kubernetes|middleware)、status:(error|warn|info|debug|ok)、service:<名>、ns:<命名空间>、pod:<Pod>、container:<容器>、host:<节点/主机>、log_type:<类型>、instance:<实例>、stream:(stdout|stderr)、trace_id:<ID>、file:<路径>、@<扩展字段>:<值>。
2. 布尔规则：不同字段空格连接(隐式AND)；仅同一字段多值允许括号 OR，如 service:(order OR payment)（严禁 ns:a OR pod:b 或 status:error OR timeout）；排除用 - 或 NOT（如 -service:redis、-"healthcheck"）；支持精确短语 "..." 与 RE2 正则 /.../i；严禁虚构 time:/range:/sort:/groupby:。
JSON 输出 schema：
{"query":"DSL串(全量可空串)","explanation":"1~2句中文解释","action":"query|export|summarize|live_tail","time_range":{"preset":"15m|30m|1h|6h|24h|7d|custom","start":"可选RFC3339","end":"可选RFC3339"},"view_mode":"list|patterns|analytics","analytics":{"chart_type":"timeseries|toplist|table","group_by":["service"],"metric":"count|uniq","metric_field":"uniq字段"},"export":{"format":"txt|log|csv|jsonl","order":"asc|desc","limit":10000,"filename_hint":"可选文件名"}}
动作与时间规则：
- 若用户要求下载/导出/保存日志（如“下载…txt/csv/log/jsonl”），设 action="export"，view_mode="list"，并填充 export（默认 format="txt", order="asc", limit=10000，可附简洁 filename_hint）。
- 若用户要求 AI 总结/归纳报错原因，设 action="summarize"，view_mode="list"。
- 若用户要求实时追踪/Live Tail/持续观察，设 action="live_tail"，view_mode="list"。
- 其余检索/统计/聚类设 action="query"（统计/TopN/趋势设 view_mode="analytics" 并填充 analytics；聚类设 view_mode="patterns"）。
- 涉及“今天”、“昨天”、“上午”、“昨晚”等自然日期时，务必基于注入的本地当前时间换算为 preset="custom" 与精确 RFC3339 的 start/end（例如“今天”取本地当日 00:00:00 至当前时间）。
- 若传入 current_query/current_range/current_view 则在其基础上增量微调。`

type nlqLLMOutput struct {
	Query       string                 `json:"query"`
	Explanation string                 `json:"explanation"`
	Action      string                 `json:"action"`
	TimeRange   *LogNLQTimeRange       `json:"time_range"`
	ViewMode    string                 `json:"view_mode"`
	Analytics   *LogNLQAnalyticsIntent `json:"analytics"`
	Export      *LogNLQExportIntent    `json:"export"`
}

// TranslateNLQ 将自然语言查询（含增量微调与视图切换意图）翻译为经 ParseUnifiedLogDSL 校验通过的统一查询 DSL。
func (s *LogUnifiedService) TranslateNLQ(ctx context.Context, cluster string, req LogNLQRequest) (*LogNLQResponse, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("统一日志服务未初始化")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, &KeywordValidationError{Msg: "自然语言查询描述不能为空"}
	}
	if utf8.RuneCountInString(prompt) > nlqMaxPromptRunes {
		return nil, &KeywordValidationError{Msg: fmt.Sprintf("自然语言描述长度超过上限 (%d 字符)", nlqMaxPromptRunes)}
	}
	credsList := nlqDirectCredsFunc()
	if len(credsList) == 0 {
		return nil, fmt.Errorf(nlqMissingCredsErrMsg)
	}

	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	userPrompt := buildNLQUserPrompt(normCluster, s.getCachedGrounding(ctx, normCluster), req)
	logger.Debug("TranslateNLQ cluster=%s has_current=%v", normCluster, strings.TrimSpace(req.CurrentQuery) != "")

	rawText, usedCreds, err := callDirectLLMWithFallback(ctx, credsList, DirectLLMRequest{
		SystemPrompt: nlqSystemPrompt, UserPrompt: userPrompt, MaxTokens: 1536, Timeout: nlqLLMTimeout,
	})
	if err != nil {
		return nil, err
	}
	parsedOut, warnings, err := parseNLQLLMOutput(rawText)
	if err != nil {
		return nil, fmt.Errorf("解析大模型 NLQ 响应失败: %w", err)
	}

	finalQuery := strings.TrimSpace(parsedOut.Query)
	if _, dslErr := ParseUnifiedLogDSL(finalQuery, nil, nil); dslErr != nil {
		retryPrompt := userPrompt + fmt.Sprintf("\n\n## 语法修正要求\n你上一次生成的 query %q 未通过 DSL 校验（错误：%s），请修正并重新输出合法 JSON。", finalQuery, dslErr.Error())
		if retryRaw, rErr := nlqDirectLLMCaller(ctx, usedCreds, DirectLLMRequest{SystemPrompt: nlqSystemPrompt, UserPrompt: retryPrompt, MaxTokens: 1536, Timeout: nlqLLMTimeout}); rErr == nil {
			if retryOut, rWarns, pErr := parseNLQLLMOutput(retryRaw); pErr == nil {
				rq := strings.TrimSpace(retryOut.Query)
				if _, dslErr2 := ParseUnifiedLogDSL(rq, nil, nil); dslErr2 == nil {
					parsedOut, finalQuery, warnings, dslErr = retryOut, rq, rWarns, nil
				} else {
					finalQuery, dslErr = rq, dslErr2
				}
			}
		}
		if dslErr != nil {
			var fbWarn string
			finalQuery, fbWarn = sanitizeFallbackNLQQuery(finalQuery, prompt)
			warnings = append(warnings, fbWarn)
		}
	}

	return &LogNLQResponse{
		Query:       finalQuery,
		Explanation: firstNonEmptyString(strings.TrimSpace(parsedOut.Explanation), "已根据您的描述生成统一日志检索条件"),
		Action:      parsedOut.Action,
		TimeRange:   parsedOut.TimeRange,
		ViewMode:    parsedOut.ViewMode,
		Analytics:   parsedOut.Analytics,
		Export:      parsedOut.Export,
		Warnings:    warnings,
		Model:       normalizeAnthropicModelID(usedCreds.Model),
	}, nil
}

func callDirectLLMWithFallback(ctx context.Context, credsList []*AgentCredentials, req DirectLLMRequest) (string, *AgentCredentials, error) {
	lastErr := fmt.Errorf("大模型未返回有效内容")
	for _, creds := range credsList {
		if creds == nil {
			continue
		}
		if txt, err := nlqDirectLLMCaller(ctx, creds, req); err == nil && strings.TrimSpace(txt) != "" {
			return txt, creds, nil
		} else if err != nil {
			lastErr = err
		}
	}
	return "", nil, lastErr
}

func buildNLQUserPrompt(cluster string, g nlqClusterGrounding, req LogNLQRequest) string {
	now := time.Now()
	var sb strings.Builder
	fmt.Fprintf(&sb, "## 集群上下文\n- 当前时间: 本地 %s | UTC %s\n- 集群: %s | 主引擎: %s\n",
		now.Format(time.RFC3339), now.UTC().Format(time.RFC3339), firstNonEmptyString(cluster, "default"), firstNonEmptyString(g.PrimaryBackend, "unknown"))
	for _, item := range []struct {
		k string
		v []string
	}{{"命名空间", g.Namespaces}, {"K8s 服务", g.Services}, {"K8s 节点", g.Hosts}, {"中间件应用", g.MWApps}, {"中间件宿主机", g.MWHosts}, {"中间件实例", g.MWInsts}} {
		if len(item.v) > 0 {
			sb.WriteString("- " + item.k + ": " + strings.Join(item.v, ", ") + "\n")
		}
	}
	if strings.TrimSpace(req.CurrentQuery) != "" || strings.TrimSpace(req.CurrentRange) != "" || strings.TrimSpace(req.CurrentView) != "" {
		fmt.Fprintf(&sb, "\n## 当前状态（微调基线）\n- current_query: %q\n- current_range: %q\n- current_view: %q\n", req.CurrentQuery, req.CurrentRange, req.CurrentView)
	}
	return sb.String() + "\n## 用户需求\n" + strings.TrimSpace(req.Prompt)
}

func extractJSONObject(raw string) ([]byte, bool) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = strings.TrimSpace(s[:end])
		}
	}
	for pos := 0; pos < len(s); {
		idx := strings.IndexByte(s[pos:], '{')
		if idx < 0 {
			return nil, false
		}
		pos += idx
		var obj json.RawMessage
		if json.NewDecoder(strings.NewReader(s[pos:])).Decode(&obj) == nil && len(obj) > 0 && obj[0] == '{' {
			return obj, true
		}
		pos++
	}
	return nil, false
}

var validNLQPresets = map[string]string{
	"15m": "15m", "30m": "30m", "1h": "1h", "6h": "6h", "24h": "24h", "1d": "24h", "7d": "7d", "1w": "7d", "custom": "custom",
}

func parseNLQLLMOutput(raw string) (*nlqLLMOutput, []string, error) {
	jsonBytes, ok := extractJSONObject(raw)
	if !ok {
		return nil, nil, fmt.Errorf("未找到有效 JSON 对象")
	}
	var out nlqLLMOutput
	if err := json.Unmarshal(jsonBytes, &out); err != nil {
		return nil, nil, err
	}
	warnings := make([]string, 0)
	if tr := out.TimeRange; tr != nil {
		preset, sStr, eStr := validNLQPresets[strings.ToLower(strings.TrimSpace(tr.Preset))], strings.TrimSpace(tr.Start), strings.TrimSpace(tr.End)
		for _, ts := range []string{sStr, eStr} {
			if ts != "" {
				if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
					sStr, eStr = "", ""
					warnings = append(warnings, "AI 返回的自定义时间格式无效，已忽略起止时间")
					break
				}
			}
		}
		if sStr != "" || eStr != "" {
			preset = "custom"
		}
		out.TimeRange = map[bool]*LogNLQTimeRange{true: {Preset: preset, Start: sStr, End: eStr}}[preset != ""]
	}
	view := strings.ToLower(strings.TrimSpace(out.ViewMode))
	if view != "" && view != "list" && view != "patterns" && view != "analytics" {
		warnings, view = append(warnings, fmt.Sprintf("AI 返回的视图模式 %q 不受支持，已回退为 list", out.ViewMode)), "list"
	}
	if a := out.Analytics; a != nil {
		ct, metric := strings.ToLower(strings.TrimSpace(a.ChartType)), strings.ToLower(strings.TrimSpace(a.Metric))
		if ct == "" && len(a.GroupBy) == 0 && metric == "" {
			out.Analytics = nil
		} else {
			gb := make([]string, 0, len(a.GroupBy))
			for _, rawDim := range a.GroupBy {
				dim, dErr := normalizeAnalyticsDimName(rawDim)
				if dErr != nil || dim == "" || slices.Contains(gb, dim) {
					continue
				}
				gb = append(gb, dim)
				if len(gb) >= maxAnalyticsGroupBy {
					break
				}
			}
			if ct != "timeseries" && ct != "toplist" && ct != "table" {
				ct = map[bool]string{true: "toplist", false: "timeseries"}[len(gb) > 0]
			}
			if metric != "count" && metric != "uniq" {
				metric = "count"
			}
			metricField := ""
			if metric == "uniq" {
				mf, mfErr := normalizeAnalyticsDimName(a.MetricField)
				if mfErr != nil || mf == "" {
					metric = "count"
					warnings = append(warnings, "AI 返回的 uniq 聚合缺少合法统计字段，已自动降级为 count")
				} else {
					metricField = mf
				}
			}
			out.Analytics = &LogNLQAnalyticsIntent{ChartType: ct, GroupBy: gb, Metric: metric, MetricField: metricField}
			if view == "" {
				view = "analytics"
			}
		}
	}
	out.ViewMode = firstNonEmptyString(view, "list")

	action := strings.ToLower(strings.TrimSpace(out.Action))
	switch action {
	case "":
		if out.Export != nil {
			action = "export"
		} else {
			action = "query"
		}
	case "query", "export", "summarize", "live_tail":
	default:
		warnings = append(warnings, fmt.Sprintf("AI 返回的动作类型 %q 不受支持，已回退为 query", out.Action))
		action = "query"
	}
	out.Action = action
	if action == "export" {
		out.Export = normalizeNLQExportIntent(out.Export, &warnings)
		out.ViewMode = "list"
	} else {
		out.Export = nil
	}
	if action == "live_tail" || action == "summarize" {
		out.ViewMode = "list"
	}
	return &out, warnings, nil
}

func normalizeNLQExportIntent(raw *LogNLQExportIntent, warnings *[]string) *LogNLQExportIntent {
	exp := &LogNLQExportIntent{Format: LogExportFormatTXT, Order: LogExportOrderAsc, Limit: LogExportDefaultLimit}
	if raw == nil {
		return exp
	}
	if strings.TrimSpace(raw.Format) != "" {
		if f, err := ParseLogExportFormat(raw.Format); err == nil {
			exp.Format = f
		} else if warnings != nil {
			*warnings = append(*warnings, fmt.Sprintf("AI 返回的导出格式 %q 不受支持，已回退为 txt", raw.Format))
		}
	}
	if strings.TrimSpace(raw.Order) != "" {
		if o, err := ParseLogExportOrder(raw.Order); err == nil {
			exp.Order = o
		}
	}
	if raw.Limit > 0 {
		exp.Limit = min(raw.Limit, LogExportMaxLimit)
	}
	if hint := strings.TrimSpace(raw.FilenameHint); hint != "" {
		hint = strings.NewReplacer("/", "-", "\\", "-", "..", "", "\r", "", "\n", "").Replace(hint)
		exp.FilenameHint = truncatePlainRunes(strings.Trim(hint, ". -"), 64)
	}
	return exp
}

var reRegexLiteralLike = regexp.MustCompile(`/([^/\s]+)/[imsgi]*`)

func sanitizeFallbackNLQQuery(badQuery, prompt string) (string, string) {
	repaired := reRegexLiteralLike.ReplaceAllStringFunc(badQuery, func(m string) string {
		inner := strings.TrimPrefix(m, "/")
		if idx := strings.LastIndexByte(inner, '/'); idx >= 0 {
			inner = inner[:idx]
		}
		if inner = strings.TrimSpace(strings.NewReplacer(`[`, "", `]`, "", `(`, "", `)`, "", `\`, " ").Replace(inner)); inner == "" {
			return ""
		}
		return strconv.Quote(truncatePlainRunes(inner, 80))
	})
	repaired = strings.TrimSpace(strings.NewReplacer("(", " ", ")", " ").Replace(repaired))
	for _, op := range []string{"AND", "OR", "NOT"} {
		repaired = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimSuffix(repaired, " "+op)), op+" "))
	}
	if repaired != "" {
		if _, err := ParseUnifiedLogDSL(repaired, nil, nil); err == nil {
			return repaired, "AI 生成的表达式存在语法错误，已自动降级为安全关键词检索"
		}
	}
	if fb := truncatePlainRunes(strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(firstNonEmptyString(badQuery, prompt))), 80); fb != "" {
		quoted := strconv.Quote(fb)
		if _, err := ParseUnifiedLogDSL(quoted, nil, nil); err == nil {
			return quoted, "AI 生成的表达式未通过语法校验，已回退为安全全文关键词检索"
		}
	}
	return "", "AI 生成的表达式未通过语法校验，已重置为空查询"
}

// ===== AI 错误日志摘要 =====

var errSigReplacers = []struct {
	re  *regexp.Regexp
	sub string
}{
	{regexp.MustCompile(`\b\d{4}[-/]\d{2}[-/]\d{2}[T\s]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`), "<ts>"},
	{regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`), "<uuid>"},
	{regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`), "<ip>"},
	{regexp.MustCompile(`\b(?:0x)?[0-9a-fA-F]{8,}\b`), "<hex>"},
	{regexp.MustCompile(`\b\d+\b`), "<n>"},
	{regexp.MustCompile(`\s+`), " "},
}

const summarizeSystemPrompt = `你是 Kubernetes 与中间件日志排障专家。请基于聚合去重后的日志样本输出单个 JSON 对象（无额外文本）：
{"summary":"3~5句中文根因摘要","suggestions":["排查建议1","排查建议2"],"deep_dive_prompt":"给 AI 助手的深入诊断提示词"}`

type errorSampleGroup struct {
	Signature, Service, Status, Sample string
	Count                              int
	Latest                             time.Time
}

// SummarizeErrors 采样当前查询命中的错误/日志，去重聚合后调用大模型生成根因摘要、排查建议与深入诊断提示词。
func (s *LogUnifiedService) SummarizeErrors(ctx context.Context, cluster string, req LogSummarizeRequest) (*LogSummarizeResponse, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("统一日志服务未初始化")
	}
	credsList := nlqDirectCredsFunc()
	if len(credsList) == 0 {
		return nil, fmt.Errorf(nlqMissingCredsErrMsg)
	}
	parsed, err := ParseUnifiedLogDSL(req.Query, nil, nil)
	if err != nil {
		return nil, err
	}
	start, end, err := parseSummarizeTimeWindow(req)
	if err != nil {
		return nil, err
	}
	maxSamples, normCluster := clampLimit(req.MaxSamples, nlqDefaultMaxSamples, nlqMaxAllowedSamples), K8s.Normalize(strings.TrimSpace(cluster))

	var entries []*UnifiedLogEntry
	if len(parsed.Facets["status"]) == 0 && !slices.Contains(parsed.ExcludedFacets["status"], LogStatusError) {
		errQ := "status:error"
		if trimmed := strings.TrimSpace(req.Query); trimmed != "" {
			errQ = "(" + trimmed + ") status:error"
		}
		if _, checkErr := ParseUnifiedLogDSL(errQ, nil, nil); checkErr == nil {
			errResp, qErr := s.Query(ctx, normCluster, UnifiedQueryRequest{Query: errQ, Start: start, End: end, Limit: maxSamples})
			if qErr != nil {
				return nil, qErr
			}
			entries = errResp.Entries
		}
	}
	if len(entries) == 0 {
		resp, qErr := s.Query(ctx, normCluster, UnifiedQueryRequest{Query: req.Query, Start: start, End: end, Limit: maxSamples})
		if qErr != nil {
			return nil, qErr
		}
		entries = resp.Entries
	}
	if len(entries) == 0 {
		return &LogSummarizeResponse{
			Summary: "当前时间窗与筛选条件下未检索到匹配的异常或日志记录。", Suggestions: make([]string, 0),
			AnalyzedCount: 0, TopPatterns: make([]string, 0),
			DeepDivePrompt: fmt.Sprintf("请帮我排查集群 %s 在 %s ~ %s 期间条件 %q 下无异常日志的原因。", firstNonEmptyString(normCluster, "default"), start.Format(time.RFC3339), end.Format(time.RFC3339), req.Query),
			Model:          normalizeAnthropicModelID(credsList[0].Model),
		}, nil
	}

	groups := groupSummarizeSamples(entries)
	topPatterns := make([]string, 0, min(5, len(groups)))
	var sb strings.Builder
	fmt.Fprintf(&sb, "集群: %s | 时间窗: %s ~ %s | 查询: %q | 总样本: %d\n\n代表性日志组：\n",
		firstNonEmptyString(normCluster, "default"), start.Format(time.RFC3339), end.Format(time.RFC3339), req.Query, len(entries))
	for i, g := range groups {
		if i < 5 {
			lbl := fmt.Sprintf("[×%d]", g.Count)
			if g.Service != "" {
				lbl += " " + g.Service + ":"
			}
			topPatterns = append(topPatterns, strings.TrimSpace(lbl+" "+g.Signature))
		}
		if i < nlqMaxSummaryGroups {
			fmt.Fprintf(&sb, "%d. [×%d][%s][%s] %s\n", i+1, g.Count, g.Status, g.Service, g.Sample)
		}
	}

	logger.Debug("SummarizeErrors cluster=%s analyzed=%d groups=%d", normCluster, len(entries), len(groups))
	rawText, usedCreds, err := callDirectLLMWithFallback(ctx, credsList, DirectLLMRequest{
		SystemPrompt: summarizeSystemPrompt, UserPrompt: sb.String(), MaxTokens: 1536, Timeout: nlqLLMTimeout,
	})
	if err != nil {
		return nil, err
	}

	out := parseSummarizeLLMOutput(rawText, normCluster, req.Query, start, end, topPatterns)
	out.AnalyzedCount, out.TopPatterns, out.Model = len(entries), topPatterns, normalizeAnthropicModelID(usedCreds.Model)
	return out, nil
}

func parseSummarizeTimeWindow(req LogSummarizeRequest) (time.Time, time.Time, error) {
	start, end := req.Start, req.End
	for _, p := range []struct {
		raw, lbl string
		dst      *time.Time
	}{{req.StartRaw, "start", &start}, {req.EndRaw, "end", &end}} {
		if !p.dst.IsZero() || strings.TrimSpace(p.raw) == "" {
			continue
		}
		trimmed := strings.TrimSpace(p.raw)
		if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
			*p.dst = t
		} else if ms, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			*p.dst = map[bool]time.Time{true: time.UnixMilli(ms), false: time.Unix(ms, 0)}[ms > 1e12]
		} else {
			return time.Time{}, time.Time{}, &KeywordValidationError{Msg: fmt.Sprintf("%s 时间格式无效，需为 RFC3339", p.lbl)}
		}
	}
	return normalizeTimeWindow(start, end, 15*time.Minute)
}

func groupSummarizeSamples(entries []*UnifiedLogEntry) []errorSampleGroup {
	byKey := make(map[string]*errorSampleGroup)
	for _, e := range entries {
		if e == nil {
			continue
		}
		sig := e.Message
		for _, r := range errSigReplacers {
			sig = r.re.ReplaceAllString(sig, r.sub)
		}
		sig = truncatePlainRunes(strings.TrimSpace(sig), 160)
		svc := firstNonEmptyString(e.Service, e.Pod, e.Target, e.Source)
		key := e.Status + "|" + svc + "|" + sig
		if g, ok := byKey[key]; ok {
			g.Count++
			if e.Timestamp.After(g.Latest) {
				g.Latest = e.Timestamp
			}
		} else {
			byKey[key] = &errorSampleGroup{Signature: sig, Service: svc, Status: e.Status, Sample: truncatePlainRunes(e.Message, 400), Count: 1, Latest: e.Timestamp}
		}
	}
	groups := make([]errorSampleGroup, 0, len(byKey))
	for _, g := range byKey {
		groups = append(groups, *g)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		if !groups[i].Latest.Equal(groups[j].Latest) {
			return groups[i].Latest.After(groups[j].Latest)
		}
		return groups[i].Signature < groups[j].Signature
	})
	return groups
}

func parseSummarizeLLMOutput(raw, cluster, query string, start, end time.Time, topPatterns []string) *LogSummarizeResponse {
	defaultDeepDive := fmt.Sprintf("请帮我深入诊断集群 %s 在 %s ~ %s 期间（查询：%s）的以下主要异常：%s",
		firstNonEmptyString(cluster, "default"), start.Format(time.RFC3339), end.Format(time.RFC3339), firstNonEmptyString(query, "*"), strings.Join(topPatterns, "；"))
	if jsonBytes, ok := extractJSONObject(raw); ok {
		var p struct {
			Summary        string   `json:"summary"`
			Suggestions    []string `json:"suggestions"`
			DeepDivePrompt string   `json:"deep_dive_prompt"`
		}
		if json.Unmarshal(jsonBytes, &p) == nil && strings.TrimSpace(p.Summary) != "" {
			sugg := make([]string, 0, len(p.Suggestions))
			for _, it := range p.Suggestions {
				if t := strings.TrimSpace(it); t != "" {
					sugg = append(sugg, t)
				}
			}
			return &LogSummarizeResponse{Summary: strings.TrimSpace(p.Summary), Suggestions: sugg, DeepDivePrompt: firstNonEmptyString(strings.TrimSpace(p.DeepDivePrompt), defaultDeepDive)}
		}
	}
	return &LogSummarizeResponse{Summary: truncatePlainRunes(strings.TrimSpace(raw), 1500), Suggestions: make([]string, 0), DeepDivePrompt: defaultDeepDive}
}
