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
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/wonderivan/logger"
)

// VLogClient VictoriaLogs 集群日志查询客户端
// 使用 VictoriaLogs 原生 LogsQL HTTP API（/select/logsql/*），协议与 Loki 不同：
//   - 查询: POST {endpoint}/select/logsql/query，form 参数 query/start/end/limit
//   - 响应: 按行 JSON（JSON Lines），每行含 _msg/_time/_stream 及展开后的 kubernetes.* 字段
//   - 标签: GET/POST {endpoint}/select/logsql/field_names
//
// 字段名以 Vector（kubernetes_logs source）采集的真实数据为准：
// kubernetes.pod_namespace / kubernetes.pod_name / kubernetes.container_name / kubernetes.pod_node_name / stream(stdout|stderr)。
type VLogClient struct {
	endpoint   string
	httpClient *http.Client
	timeout    time.Duration
	authToken  string
}

// vlogLine 对应 /select/logsql/query 按行返回的一条 JSON（VictoriaLogs 会额外展开 kubernetes.* 等字段到顶层）
type vlogLine struct {
	Msg       string `json:"_msg"`
	Time      string `json:"_time"`
	Namespace string `json:"kubernetes.pod_namespace"`
	Pod       string `json:"kubernetes.pod_name"`
	Container string `json:"kubernetes.container_name"`
	Node      string `json:"kubernetes.pod_node_name"`
	App       string `json:"kubernetes.pod_labels.app"`
	AppK8sIO  string `json:"kubernetes.pod_labels.app.kubernetes.io/name"`
	AppK8s    string `json:"kubernetes.pod_labels.k8s-app"`
	Stream    string `json:"stream"`
}

// NewVLogClient 创建 VLog 客户端
func NewVLogClient(cfg config.LogBackendEndpointConfig) (*VLogClient, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("VLog endpoint 不能为空")
	}

	timeout := time.Duration(cfg.Timeout) * time.Second
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	logger.Info("初始化VLog客户端: endpoint=%s", endpoint)

	return &VLogClient{
		endpoint: strings.TrimSuffix(endpoint, "/"),
		httpClient: &http.Client{
			Timeout: timeout,
		},
		timeout:   timeout,
		authToken: strings.TrimSpace(cfg.AuthToken),
	}, nil
}

// Type 返回后端类型
func (c *VLogClient) Type() BackendType {
	return BackendVLogCluster
}

// TestConnection 使用最近一分钟的字段名查询验证 VLog 查询入口。
func (c *VLogClient) TestConnection(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/select/logsql/field_names?query=_time%3A1m", nil)
	if err != nil {
		return fmt.Errorf("创建VLog请求失败: %w", err)
	}
	c.setRequestHeaders(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求VLog失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读取VLog响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("VLog返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}
	var result struct {
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("解析VLog字段名响应失败: %w", err)
	}
	if result.Values == nil {
		return fmt.Errorf("无效VLog字段名响应: 需要 values 数组")
	}
	return nil
}

// QueryOOMLogs 查询 OOM 日志（namespaces + 正则关键字模式），复用通用 LogsQL 查询与解析逻辑。
func (c *VLogClient) QueryOOMLogs(ctx context.Context, start, end time.Time, namespaces, patterns []string) ([]*OOMLogEntry, error) {
	query := buildOOMLogsQL(namespaces, patterns)
	entries, err := c.runQuery(ctx, query, start, end, 1000)
	if err != nil {
		return nil, err
	}

	result := make([]*OOMLogEntry, 0, len(entries))
	for _, e := range entries {
		result = append(result, &OOMLogEntry{
			Timestamp:  e.Timestamp,
			Namespace:  e.Namespace,
			PodName:    e.Pod,
			AppName:    e.App,
			Container:  e.Container,
			LogContent: e.Message,
			NodeName:   e.Node,
		})
	}
	logger.Info("VLog OOM poll returned %d candidate log(s)", len(result))
	return result, nil
}

// QueryLogs 通用日志查询（namespace/pod/container/keyword 结构化过滤）
func (c *VLogClient) QueryLogs(ctx context.Context, params LogQueryParams) ([]*LogEntry, error) {
	query, err := buildLogsQLWithErr(params)
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 200
	}
	return c.runQuery(ctx, query, params.Start, params.End, limit)
}

// runQuery 执行 LogsQL 查询并解析按行 JSON 响应
func (c *VLogClient) runQuery(ctx context.Context, query string, start, end time.Time, limit int) ([]*LogEntry, error) {
	body, err := c.execQuery(ctx, query, start, end, limit)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return parseVLogLines(body)
}

// execQuery 执行 LogsQL 查询，返回未关闭的响应 Body（调用方负责 Close，自行选择解析方式）
func (c *VLogClient) execQuery(ctx context.Context, query string, start, end time.Time, limit int) (io.ReadCloser, error) {
	form := url.Values{}
	form.Set("query", query)
	if !start.IsZero() {
		form.Set("start", start.UTC().Format(time.RFC3339Nano))
	}
	if !end.IsZero() {
		form.Set("end", end.UTC().Format(time.RFC3339Nano))
	}
	if limit > 0 {
		form.Set("limit", fmt.Sprintf("%d", limit))
	}

	// 不把 query 原文打到 Info：OOM 轮询 query 含 OutOfMemoryError 等崩溃关键词，
	// 会被 PodCrashSignal 等日志告警规则二次命中，造成自激误报。
	logger.Debug("VLog query limit=%d start=%s end=%s", limit, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))

	reqURL := c.endpoint + "/select/logsql/query"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求VLog失败: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("VLog返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	return resp.Body, nil
}

// parseVLogLines 解析 /select/logsql/query 的按行 JSON（JSON Lines）响应
func parseVLogLines(body io.Reader) ([]*LogEntry, error) {
	scanner := bufio.NewScanner(body)
	// 单条日志可能携带大量 kubernetes.node_labels.* 等字段，默认 64KB 缓冲不够
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	entries := make([]*LogEntry, 0)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw vlogLine
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			logger.Warn("解析VLog响应行失败: %v", err)
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, raw.Time)
		if err != nil {
			logger.Warn("解析VLog时间戳失败: %s, err: %v", raw.Time, err)
			continue
		}
		appName := raw.App
		if appName == "" {
			appName = raw.AppK8sIO
		}
		if appName == "" {
			appName = raw.AppK8s
		}
		entries = append(entries, &LogEntry{
			Timestamp: ts,
			Namespace: raw.Namespace,
			Pod:       raw.Pod,
			App:       appName,
			Container: raw.Container,
			Node:      raw.Node,
			Stream:    raw.Stream,
			Message:   raw.Msg,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取VLog响应失败: %v", err)
	}
	return entries, nil
}

// buildLogsQL 按结构化过滤条件构建 LogsQL 查询语句
func buildLogsQL(params LogQueryParams) string {
	q, _ := buildLogsQLWithErr(params)
	return q
}

func buildLogsQLWithErr(params LogQueryParams) (string, error) {
	var filters []string
	if params.Namespace != "" {
		filters = append(filters, fmt.Sprintf(`kubernetes.pod_namespace=%q`, params.Namespace))
	}
	if params.Pod != "" {
		filters = append(filters, fmt.Sprintf(`kubernetes.pod_name=%q`, params.Pod))
	}
	if params.Container != "" {
		filters = append(filters, fmt.Sprintf(`kubernetes.container_name=%q`, params.Container))
	}

	query := "*"
	if len(filters) > 0 {
		query = "{" + strings.Join(filters, ",") + "}"
	}

	if app := strings.TrimSpace(params.App); app != "" {
		podRe := BuildK8sAppPodNameRegex(app)
		query = fmt.Sprintf(
			`%s (kubernetes.pod_labels.app:=%q OR "kubernetes.pod_labels.app.kubernetes.io/name":=%q OR "kubernetes.pod_labels.k8s-app":=%q OR kubernetes.pod_name:~%q)`,
			query, app, app, app, podRe,
		)
	}

	kwFilter, err := CompileLogsQLFilter(params.KeywordExpr, params.Excludes, params.Keyword, params.Exclude)
	if err != nil {
		return "", err
	}
	if kwFilter != "" {
		query = query + " " + kwFilter
	}
	return query, nil
}

// buildOOMLogsQL 按 namespaces + 正则关键字模式构建 LogsQL 查询语句（用于 OOM 自动 dump 轮询）
// 排除 kubea 自身容器：其轮询日志会回写 OutOfMemoryError 查询串，否则会把自己扫成 OOM 事件。
func buildOOMLogsQL(namespaces, patterns []string) string {
	query := "*"
	if len(namespaces) == 1 {
		query = fmt.Sprintf(`{kubernetes.pod_namespace=%q}`, namespaces[0])
	} else if len(namespaces) > 1 {
		query = fmt.Sprintf(`{kubernetes.pod_namespace=~%q}`, strings.Join(namespaces, "|"))
	}

	// 始终排除监控组件自身，避免查询日志自命中
	query = fmt.Sprintf(`%s NOT kubernetes.container_name:kubea`, query)

	if len(patterns) > 0 {
		query = fmt.Sprintf(`%s ~%q`, query, strings.Join(patterns, "|"))
	}
	return query
}

// GetLabels 获取字段名列表（对应 Loki 的 labels，用于调试）
func (c *VLogClient) GetLabels(ctx context.Context) ([]string, error) {
	reqURL := c.endpoint + "/select/logsql/field_names?query=*"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %v", err)
	}
	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求VLog失败: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("VLog返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	var result struct {
		Values []struct {
			Value string `json:"value"`
			Hits  int64  `json:"hits"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("解析响应失败: %v", err)
	}

	names := make([]string, 0, len(result.Values))
	for _, v := range result.Values {
		names = append(names, v.Value)
	}
	return names, nil
}

// FieldValueHit VictoriaLogs /select/logsql/field_values 返回的字段候选值及命中条数
type FieldValueHit struct {
	Value string `json:"value"`
	Hits  int64  `json:"hits"`
}

// GetFieldValues 查询指定 LogsQL 与时间窗口下某字段的候选值及命中计数
func (c *VLogClient) GetFieldValues(ctx context.Context, query, field string, start, end time.Time) ([]FieldValueHit, error) {
	form := url.Values{}
	form.Set("query", query)
	form.Set("field", field)
	if !start.IsZero() {
		form.Set("start", start.UTC().Format(time.RFC3339Nano))
	}
	if !end.IsZero() {
		form.Set("end", end.UTC().Format(time.RFC3339Nano))
	}

	reqURL := c.endpoint + "/select/logsql/field_values"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求VLog失败: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("VLog返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	var result struct {
		Values []FieldValueHit `json:"values"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("解析响应失败: %v", err)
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

	return hits, nil
}

func (c *VLogClient) setRequestHeaders(req *http.Request) {
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
}
