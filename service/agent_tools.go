package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ===== MCP 工具层：诊断导向的只读工具，直调本包现有 service 单例 =====
//
// 约定（见 docs/ai-agent-design.md §5）：
//   - 错误一律文本化返回（ERROR: ...），不依赖 MCP is_error 字段——DeepSeek 等
//     Anthropic 兼容端点会忽略 is_error，模型只能从 content 文本感知失败。
//   - 单工具结果有体积预算（agent.tool_result_max_bytes，默认 8KB），超出截断并附重查指引。

// registerTools 注册全部只读诊断工具
func (s *AgentService) registerTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_events",
		Description: "查询集群事件列表（按最近发生时间倒序）。K8s 异常的第一手信号：" +
			"BackOff/OOMKilled/FailedScheduling/Unhealthy 等 Warning 事件。诊断 workload 问题时优先调用。",
	}, s.toolGetEvents)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "query_logs",
		Description: "查询应用日志（按集群自动路由 Loki/VictoriaLogs，无需关心后端）。" +
			"keyword 支持正则（如 \"ERROR|Exception|OOM\"）。结果按预算截断，查不到或太多时缩小时间窗/加过滤条件重查。",
	}, s.toolQueryLogs)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "query_metrics",
		Description: "执行 PromQL 查询（VictoriaMetrics，单一大入口，覆盖全部集群的 node/pod 级指标）。" +
			"不传 start/end 为瞬时查询（返回带标签的序列）；传入则为区间查询。" +
			"topk/bottomk 查询以 items 返回选中序列，total=null 表示原始序列总数未知。空结果不能证明指标为零。" +
			"示例：100 * (1 - avg by(instance)(rate(node_cpu_seconds_total{mode=\"idle\"}[5m])))。",
	}, s.toolQueryMetrics)

	s.registerDiagnosticTools()
	s.registerDeepTriageTools()
	s.registerHTTPProbeTool()
	s.registerHostTools()
	s.registerRemediationTools()
	s.registerNotifyTools()
	s.registerInspectionTools()
	s.registerK8sWriteTools()
	s.registerMemoryTools()
	s.registerLogExportTool()
	s.registerPhase4K8sTools()
}

// ----- 输入参数结构 -----

// agentEmptyInput 无入参工具的占位输入
type agentEmptyInput struct{}

// cluster 为可选参数，缺省使用当前会话绑定的集群（单集群查询直接留空，勿填 "default"）。
//
// 保留该字段同时兼容持久化旧会话（「深入追问」续聊时 schema 带 additionalProperties:false），
// 并在多集群 RBAC 场景下由 authorizeMCPTool 统一校验显式传入的目标集群权限。

type agentGetEventsInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群，单集群查询请直接留空勿填 default）"`
	Namespace string `json:"namespace,omitempty" jsonschema:"命名空间；为空表示全部命名空间"`
	Limit     int    `json:"limit,omitempty" jsonschema:"返回条数上限，默认 50，最大 200"`
}

type agentQueryLogsInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群，单集群查询请直接留空勿填 default）"`
	Namespace string `json:"namespace,omitempty" jsonschema:"命名空间过滤"`
	Pod       string `json:"pod,omitempty" jsonschema:"Pod 名过滤（精确或前缀，取决于后端）"`
	Container string `json:"container,omitempty" jsonschema:"容器名过滤"`
	Keyword   string `json:"keyword,omitempty" jsonschema:"关键字/正则过滤，如 ERROR|Exception|OOMKilled"`
	Start     string `json:"start,omitempty" jsonschema:"起始时间：RFC3339 或相对时长（如 1h/30m 表示距今）；默认最近 1 小时"`
	End       string `json:"end,omitempty" jsonschema:"结束时间：RFC3339 或相对时长；默认现在"`
	Limit     int    `json:"limit,omitempty" jsonschema:"返回条数，默认 200，最大 1000"`
}

type agentQueryMetricsInput struct {
	Cluster string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	PromQL  string `json:"promql" jsonschema:"PromQL 表达式，必填"`
	Start   string `json:"start,omitempty" jsonschema:"区间查询起始：RFC3339 或相对时长（如 1h）；不传 start/end 为瞬时查询，传入任意一个即按区间查询（end 默认现在）"`
	End     string `json:"end,omitempty" jsonschema:"区间查询结束；默认现在"`
	Step    int    `json:"step,omitempty" jsonschema:"区间查询步长（秒），默认 60，范围 15-300"`
}

// ----- 工具实现 -----

func (s *AgentService) toolGetEvents(ctx context.Context, _ *mcp.CallToolRequest, in agentGetEventsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_events", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	client, err := dec.k8sClient()
	if err != nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	limit := in.Limit
	if limit > 200 {
		limit = 200
	}
	filter := EventListFilter{Namespace: in.Namespace, Limit: limit}
	if allNS, allowed := dec.FilterNamespacesByPerm("event.read"); !allNS {
		if len(allowed) == 0 {
			return agentToolError("权限不足: 缺少 event.read 权限")
		}
		filter.AllowedNamespaces = allowed
	}
	resp, err := Event.GetEventsWithFilter(ctx, client, filter)
	if err != nil {
		return agentToolError("查询事件失败: %v", err)
	}
	return agentListResult(s, resp.Items, resp.Total, "latest_event")
}

func (s *AgentService) toolQueryLogs(ctx context.Context, _ *mcp.CallToolRequest, in agentQueryLogsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "query_logs", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if LogQuery == nil {
		return agentToolError("日志查询服务未初始化")
	}
	start, end, err := agentParseTimeRange(in.Start, in.End, time.Hour)
	if err != nil {
		return agentToolError("时间参数错误: %v（支持 RFC3339 或相对时长如 1h/30m）", err)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	queryNS, err := agentLogNamespace(dec, in.Namespace)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	entries, err := LogQuery.QueryLogs(ctx, dec.queryCluster(), LogQueryParams{
		Namespace:   queryNS,
		Pod:         in.Pod,
		Container:   in.Container,
		KeywordExpr: NewKeywordAgentPattern(in.Keyword),
		Start:       start,
		End:         end,
		Limit:       limit,
	})
	if err != nil {
		return agentToolError("日志查询失败: %v", err)
	}
	limitReached := len(entries) >= limit
	entries = dec.FilterLogEntries(entries)
	if limitReached {
		return agentListResult(s, entries, -1, "log_limit")
	}
	if len(entries) == 0 {
		return s.toolResult(map[string]any{
			"entries": []*LogEntry{},
			"total":   0,
			"message": "此区间没有日志输出",
		})
	}
	return s.toolResult(entries)
}

// 日志后端只支持单命名空间过滤，禁止先跨命名空间限量查询再过滤。
func agentLogNamespace(dec *mcpAuthzDecision, namespace string) (string, error) {
	ns := strings.TrimSpace(namespace)
	all, allowed := dec.FilterNamespacesByPerm("log.read")
	if all {
		return ns, nil
	}
	if ns == "" && len(allowed) > 1 {
		return "", fmt.Errorf("参数缺失: 请在 namespace 指定一个有 log.read 权限的命名空间")
	}
	if ns == "" && len(allowed) == 1 {
		ns = strings.TrimSpace(allowed[0])
	}
	if ns == "" || !stringSliceContains(allowed, ns) {
		return "", fmt.Errorf("权限不足: 缺少 log.read 权限")
	}
	return ns, nil
}

func (s *AgentService) toolQueryMetrics(ctx context.Context, _ *mcp.CallToolRequest, in agentQueryMetricsInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "query_metrics", in.Cluster, "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if in.PromQL == "" {
		return agentToolError("promql 不能为空")
	}
	// 瞬时查询：返回带标签的序列
	if in.Start == "" && in.End == "" {
		results, err := executePromQueryForCluster(dec.queryCluster(), in.PromQL)
		if err != nil {
			return agentToolError("PromQL 瞬时查询失败: %v", err)
		}
		return agentMetricResult(s, in.PromQL, results)
	}
	// 区间查询
	start, end, err := agentParseTimeRange(in.Start, in.End, time.Hour)
	if err != nil {
		return agentToolError("时间参数错误: %v（支持 RFC3339 或相对时长如 1h/30m）", err)
	}
	step := in.Step
	if step <= 0 {
		step = 60
	}
	if step < 15 {
		step = 15
	}
	if step > 300 {
		step = 300
	}
	series, err := queryPromRangeLabeledForCluster(dec.queryCluster(), in.PromQL, start, end, step)
	if err != nil {
		return agentToolError("PromQL 区间查询失败: %v", err)
	}
	return agentMetricResult(s, in.PromQL, series)
}

// ----- 共用 helper -----

// toolResult 把结果 JSON 序列化为文本 content，超出预算时截断并附重查指引
func (s *AgentService) toolResult(v any) (*mcp.CallToolResult, any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return agentToolError("结果序列化失败: %v", err)
	}
	budget := s.toolBudget()
	if len(data) <= budget {
		return agentText(string(data))
	}
	// 数组结果：二分裁剪元素个数，保留语义无损的前 N 条
	var arr []json.RawMessage
	if json.Unmarshal(data, &arr) == nil && len(arr) > 0 {
		return agentListResult(s, arr, len(arr), "byte_budget")
	}
	return agentTruncatedText(data, budget)
}

// agentText 构造文本 content 结果（Out 恒为 nil，不走 StructuredContent）
func agentText(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, nil, nil
}

// agentToolError 错误结果：IsError 置位供 UI 判定失败态，同时保留 "ERROR:" 文本前缀——
// 模型侧只能从 content 文本感知失败（部分 Anthropic 兼容端点会忽略 is_error），两者缺一不可。
func agentToolError(format string, args ...any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: "ERROR: " + fmt.Sprintf(format, args...)}},
	}, nil, nil
}

// agentParseTimeRange 解析 start/end：支持 RFC3339 与相对时长（"1h"=距今 1 小时）。defaultSpan 为两者皆空时的默认窗口。
func agentParseTimeRange(start, end string, defaultSpan time.Duration) (time.Time, time.Time, error) {
	now := time.Now()
	e := now
	s := now.Add(-defaultSpan)
	var err error
	if end != "" {
		if e, err = agentParseTime(end, now); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("end: %w", err)
		}
	}
	if start != "" {
		if s, err = agentParseTime(start, now); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("start: %w", err)
		}
	}
	if s.After(e) {
		return time.Time{}, time.Time{}, fmt.Errorf("start(%s) 不能晚于 end(%s)", s.Format(time.RFC3339), e.Format(time.RFC3339))
	}
	return s, e, nil
}

// agentParseTime 先按 RFC3339 解析，失败再按相对时长（距今）解析
func agentParseTime(v string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("无法解析时间 %q", v)
}

// agentMetricSeries 带标签的区间查询序列（query_range matrix 结果）
type agentMetricSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][]interface{}   `json:"values"`
}

// queryPromRangeLabeled 区间查询并保留序列标签（与 executePromRangeQuery 不同，不拍平合并）。
// 与 vm.go 的查询函数共用同一指标后端入口。
func queryPromRangeLabeled(promQL string, start, end time.Time, step int) ([]agentMetricSeries, error) {
	return queryPromRangeLabeledForCluster("", promQL, start, end, step)
}

func queryPromRangeLabeledForCluster(cluster, promQL string, start, end time.Time, step int) ([]agentMetricSeries, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vmQueryTimeout)
	defer cancel()
	backend, err := GetMetricsBackendResolver().ResolveForCluster(ctx, K8s.Normalize(strings.TrimSpace(cluster)))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve metrics backend: %v", err)
	}
	queryURL := backend.QueryRangeURL(promQL, start, end, step)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, queryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create range query request: %v", err)
	}
	resp, err := vmHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute range query: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("range query returned %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Data struct {
			Result []agentMetricSeries `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode range response: %v", err)
	}
	return result.Data.Result, nil
}
