package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wonderivan/logger"
)

// LokiClient Loki客户端
type LokiClient struct {
	endpoint    string
	httpClient  *http.Client
	timeout     time.Duration
	mode        string // standalone 或 microservices
	tenantID    string // 租户ID（微服务模式可能需要）
	backendType BackendType
}

const (
	lokiModeStandalone   = "standalone"
	lokiModeMicroservice = "microservices"
	defaultLokiMode      = lokiModeMicroservice
)

// LokiQueryResponse Loki查询响应
type LokiQueryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Stream map[string]string `json:"stream"`
			Values [][]string        `json:"values"` // [[timestamp_ns, log_line], ...]
		} `json:"result"`
	} `json:"data"`
}

// OOMLogEntry OOM日志条目
type OOMLogEntry struct {
	Timestamp  time.Time
	Namespace  string
	PodName    string
	AppName    string // 服务名，用于去重
	Container  string
	LogContent string
	NodeName   string
	FromHook        bool   // true 表示来自 JVM -XX:OnOutOfMemoryError (/oom-hook) 回调
	HookContainerID string // /oom-hook 回调收到时记录的目标容器 ContainerID，用于精准识别容器是否已重建重启
	heapIdentity string // 原生采集器首次探测的卷内文件标识，仅用于当前任务
}

// NewLokiClient 创建Loki客户端
func NewLokiClient(cfg *config.LokiConfig) (*LokiClient, error) {
	if cfg == nil {
		return nil, fmt.Errorf("Loki配置不能为空")
	}

	timeout := time.Duration(cfg.Timeout) * time.Second
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	mode := normalizeLokiMode(cfg.Mode)
	switch mode {
	case lokiModeStandalone, lokiModeMicroservice:
	default:
		return nil, fmt.Errorf("Loki mode不支持: %q，仅支持 %q 或 %q", cfg.Mode, lokiModeStandalone, lokiModeMicroservice)
	}

	// Loki endpoint 默认值（集群内 Service DNS；与 config.DefaultLokiClusterEndpoint 对齐）
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = config.DefaultLokiClusterEndpoint
	}

	tenantID := strings.TrimSpace(cfg.TenantID)
	if mode == lokiModeMicroservice && tenantID == "" {
		return nil, fmt.Errorf("Loki mode=%s 时必须配置 tenant_id", lokiModeMicroservice)
	}
	if mode == lokiModeStandalone && tenantID != "" {
		logger.Warn("Loki mode=%s 时 tenant_id 配置将被忽略", lokiModeStandalone)
		tenantID = ""
	}

	logger.Info("初始化Loki客户端: endpoint=%s, mode=%s, tenantID=%s", endpoint, mode, tenantID)

	client := &LokiClient{
		endpoint: strings.TrimSuffix(endpoint, "/"),
		httpClient: &http.Client{
			Timeout: timeout,
		},
		timeout:  timeout,
		mode:     mode,
		tenantID: tenantID,
	}
	if mode == lokiModeStandalone {
		client.backendType = BackendLokiStandalone
	} else {
		client.backendType = BackendLokiCluster
	}
	return client, nil
}

// NewLokiClientWithType 创建指定 BackendType 的 Loki 客户端
func NewLokiClientWithType(cfg *config.LokiConfig, bt BackendType) (*LokiClient, error) {
	client, err := NewLokiClient(cfg)
	if err != nil {
		return nil, err
	}
	if bt != "" {
		client.backendType = bt
	}
	return client, nil
}

// Type 返回日志后端类型（实现 LogQueryBackend）
func (c *LokiClient) Type() BackendType {
	if c.backendType != "" {
		return c.backendType
	}
	if c.mode == lokiModeStandalone {
		return BackendLokiStandalone
	}
	return BackendLokiCluster
}

func normalizeLokiMode(mode string) string {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == "" {
		return defaultLokiMode
	}
	return normalized
}

// TestConnection 测试Loki连接
func (c *LokiClient) TestConnection(ctx context.Context) error {
	// 使用labels API测试连接
	reqURL := fmt.Sprintf("%s/loki/api/v1/labels", c.endpoint)

	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return fmt.Errorf("创建请求失败: %v", err)
	}

	// 设置请求头
	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求Loki失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("Loki返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读取Loki响应失败: %w", err)
	}
	var result struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("解析Loki labels响应失败: %w", err)
	}
	if result.Status != "success" || result.Data == nil {
		return fmt.Errorf("无效Loki labels响应: 需要 status=success 和 data 数组")
	}
	return nil
}

// setRequestHeaders 设置请求头（根据模式添加租户ID等）
func (c *LokiClient) setRequestHeaders(req *http.Request) {
	// 微服务模式下，如果配置了租户ID，添加 X-Scope-OrgID header
	if c.mode == lokiModeMicroservice && c.tenantID != "" {
		req.Header.Set("X-Scope-OrgID", c.tenantID)
	}
}

// QueryOOMLogs 查询OOM日志
func (c *LokiClient) QueryOOMLogs(ctx context.Context, start, end time.Time, namespaces []string, patterns []string) ([]*OOMLogEntry, error) {
	query := c.buildLogQL(namespaces, patterns)
	lokiResp, err := c.queryRange(ctx, query, start, end, 1000)
	if err != nil {
		return nil, err
	}
	return c.parseLogEntries(lokiResp), nil
}

// QueryLogs 通用日志查询（namespace/pod/container/keyword 结构化过滤）
func (c *LokiClient) QueryLogs(ctx context.Context, params LogQueryParams) ([]*LogEntry, error) {
	query, err := c.buildLogQLFromParamsWithErr(params)
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 200
	}
	lokiResp, err := c.queryRange(ctx, query, params.Start, params.End, limit)
	if err != nil {
		return nil, err
	}
	entries := c.parseGenericLogEntries(lokiResp)
	// 兼容未打 app 流标签的工作负载（如仅带 app.kubernetes.io/name 或 fluent-bit instance 标签）：
	// 当指定了 App 且未指定 Pod、按 app 标签查无结果时，回退按标准 K8s Pod 名前缀匹配。
	if len(entries) == 0 && strings.TrimSpace(params.App) != "" && strings.TrimSpace(params.Pod) == "" {
		for _, labelKey := range []string{"pod", "instance"} {
			fbQuery, fbErr := c.buildAppFallbackLogQL(params, labelKey)
			if fbErr != nil {
				break
			}
			fbResp, qErr := c.queryRange(ctx, fbQuery, params.Start, params.End, limit)
			if qErr != nil {
				continue
			}
			if fbEntries := c.parseGenericLogEntries(fbResp); len(fbEntries) > 0 {
				entries = fbEntries
				break
			}
		}
	}
	return entries, nil
}

// queryRange 执行 LogQL query_range 请求并返回解析后的响应
func (c *LokiClient) queryRange(ctx context.Context, query string, start, end time.Time, limit int) (*LokiQueryResponse, error) {
	return c.queryRangeWithDirection(ctx, query, start, end, limit, "")
}

// queryRangeWithDirection 执行带排序方向的 LogQL query_range 请求（direction 可为 "BACKWARD" / "FORWARD" / ""）
func (c *LokiClient) queryRangeWithDirection(ctx context.Context, query string, start, end time.Time, limit int, direction string) (*LokiQueryResponse, error) {
	// 不把 query 原文打到 Info：OOM 轮询 LogQL 含 OutOfMemoryError 等关键词，会触发日志崩溃告警自激。
	logger.Debug("Loki query limit=%d dir=%s start=%s end=%s", limit, direction, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))

	params := url.Values{}
	params.Set("query", query)
	params.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	params.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	params.Set("limit", strconv.Itoa(limit))
	if direction != "" {
		params.Set("direction", direction)
	}

	reqURL := fmt.Sprintf("%s/loki/api/v1/query_range?%s", c.endpoint, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %v", err)
	}

	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求Loki失败: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Loki返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	var lokiResp LokiQueryResponse
	if err := json.Unmarshal(body, &lokiResp); err != nil {
		return nil, fmt.Errorf("解析响应失败: %v", err)
	}

	if lokiResp.Status != "success" {
		return nil, fmt.Errorf("Loki查询失败: status=%s", lokiResp.Status)
	}

	return &lokiResp, nil
}

// buildLogQLFromParams 按结构化过滤条件（namespace/app/pod/container/keyword/exclude）构建 LogQL 查询语句
func (c *LokiClient) buildLogQLFromParams(params LogQueryParams) string {
	q, _ := c.buildLogQLFromParamsWithErr(params)
	return q
}

func (c *LokiClient) buildLogQLFromParamsWithErr(params LogQueryParams) (string, error) {
	var sel []string
	if params.Namespace != "" {
		sel = append(sel, fmt.Sprintf(`namespace=%q`, params.Namespace))
	} else {
		sel = append(sel, `namespace=~".+"`)
	}
	if app := strings.TrimSpace(params.App); app != "" {
		sel = append(sel, fmt.Sprintf(`app=%q`, app))
	}
	if params.Pod != "" {
		sel = append(sel, fmt.Sprintf(`pod=%q`, params.Pod))
	}
	if params.Container != "" {
		sel = append(sel, fmt.Sprintf(`container=%q`, params.Container))
	}

	pipeline, err := CompileLogQLPipeline(params.KeywordExpr, params.Excludes, params.Keyword, params.Exclude)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`{%s}%s`, strings.Join(sel, ","), pipeline), nil
}

func (c *LokiClient) buildAppFallbackLogQL(params LogQueryParams, podLabelKey string) (string, error) {
	var sel []string
	if params.Namespace != "" {
		sel = append(sel, fmt.Sprintf(`namespace=%q`, params.Namespace))
	} else {
		sel = append(sel, `namespace=~".+"`)
	}
	podRe := BuildK8sAppPodNameRegex(params.App)
	sel = append(sel, fmt.Sprintf(`%s=~%q`, podLabelKey, podRe))
	if params.Container != "" {
		sel = append(sel, fmt.Sprintf(`container=%q`, params.Container))
	}
	pipeline, err := CompileLogQLPipeline(params.KeywordExpr, params.Excludes, params.Keyword, params.Exclude)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`{%s}%s`, strings.Join(sel, ","), pipeline), nil
}

// buildLogQL 构建LogQL查询语句
// 排除 kubea 自身容器，避免 OOM 轮询日志自命中。
func (c *LokiClient) buildLogQL(namespaces []string, patterns []string) string {
	// 构建namespace过滤器
	var nsFilter string
	if len(namespaces) == 1 {
		nsFilter = fmt.Sprintf(`namespace="%s"`, namespaces[0])
	} else if len(namespaces) > 1 {
		nsFilter = fmt.Sprintf(`namespace=~"%s"`, strings.Join(namespaces, "|"))
	} else {
		nsFilter = `namespace=~".+"`
	}

	// 构建日志内容过滤器
	// 注意：LogQL正则表达式不需要对.进行转义，因为在日志内容匹配中.匹配任意字符的效果是可接受的
	var patternFilter string
	if len(patterns) > 0 {
		patternFilter = fmt.Sprintf(` |~ "%s"`, strings.Join(patterns, "|"))
	}

	// container!="kubea"：OOM autodump 自身会周期性打印含崩溃关键词的查询串
	return fmt.Sprintf(`{%s,container!="kubea"}%s`, nsFilter, patternFilter)
}

// parseLogEntries 解析日志条目
func (c *LokiClient) parseLogEntries(resp *LokiQueryResponse) []*OOMLogEntry {
	entries := make([]*OOMLogEntry, 0)

	for _, result := range resp.Data.Result {
		stream := result.Stream

		// 提取Labels
		namespace := stream["namespace"]
		podName := stream["pod"]
		appName := stream["app"]
		container := stream["container"]
		nodeName := stream["node_name"]

		// 兼容 fluent-bit 采集：Pod 名常被打在 instance 标签、节点名打在 node 标签，
		// 而非 pod / node_name。优先用标准标签，缺失时回退，避免 OOM 日志因缺字段被跳过。
		if podName == "" {
			podName = stream["instance"]
		}
		if nodeName == "" {
			nodeName = stream["node"]
		}

		// 如果app为空，尝试从job中提取
		if appName == "" {
			job := stream["job"]
			if job != "" {
				// job格式通常是: namespace/app-name
				parts := strings.SplitN(job, "/", 2)
				if len(parts) == 2 {
					appName = parts[1]
				}
			}
		}

		// 解析每条日志
		for _, value := range result.Values {
			if len(value) < 2 {
				continue
			}

			// 解析时间戳（纳秒）
			tsNano, err := strconv.ParseInt(value[0], 10, 64)
			if err != nil {
				logger.Warn("解析时间戳失败: %s, err: %v", value[0], err)
				continue
			}
			timestamp := time.Unix(0, tsNano)

			// 日志内容
			logContent := value[1]

			entries = append(entries, &OOMLogEntry{
				Timestamp:  timestamp,
				Namespace:  namespace,
				PodName:    podName,
				AppName:    appName,
				Container:  container,
				LogContent: logContent,
				NodeName:   nodeName,
			})
		}
	}

	logger.Info("Loki OOM poll returned %d candidate log(s)", len(entries))
	return entries
}

// parseGenericLogEntries 解析日志条目为通用 LogEntry（供 QueryLogs 使用）
func (c *LokiClient) parseGenericLogEntries(resp *LokiQueryResponse) []*LogEntry {
	entries := make([]*LogEntry, 0)

	for _, result := range resp.Data.Result {
		stream := result.Stream

		namespace := stream["namespace"]
		podName := stream["pod"]
		appName := stream["app"]
		container := stream["container"]
		nodeName := stream["node_name"]
		streamType := stream["stream"] // stdout/stderr（非所有采集器都打这个标签）

		// 与 parseLogEntries 一致的 fluent-bit 兼容回退
		if podName == "" {
			podName = stream["instance"]
		}
		if nodeName == "" {
			nodeName = stream["node"]
		}
		if appName == "" {
			appName = stream["app_kubernetes_io_name"]
		}
		if appName == "" {
			if job := stream["job"]; job != "" {
				parts := strings.SplitN(job, "/", 2)
				if len(parts) == 2 {
					appName = parts[1]
				} else {
					appName = job
				}
			}
		}

		for _, value := range result.Values {
			if len(value) < 2 {
				continue
			}

			tsNano, err := strconv.ParseInt(value[0], 10, 64)
			if err != nil {
				logger.Warn("解析时间戳失败: %s, err: %v", value[0], err)
				continue
			}

			entries = append(entries, &LogEntry{
				Timestamp: time.Unix(0, tsNano),
				Namespace: namespace,
				Pod:       podName,
				App:       appName,
				Container: container,
				Node:      nodeName,
				Stream:    streamType,
				Message:   value[1],
			})
		}
	}

	// 多流合并时按时间戳稳定倒序排列（同流内保持 Loki 返回顺序）
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.After(entries[j].Timestamp)
	})

	logger.Info("Loki查询返回 %d 条日志", len(entries))
	return entries
}

// GetLabels 获取所有可用的Labels（用于调试）
func (c *LokiClient) GetLabels(ctx context.Context) ([]string, error) {
	reqURL := fmt.Sprintf("%s/loki/api/v1/labels", c.endpoint)

	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %v", err)
	}

	// 设置请求头
	c.setRequestHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求Loki失败: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Loki返回错误: status=%d, body=%s", resp.StatusCode, string(body))
	}

	var result struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("解析响应失败: %v", err)
	}

	return result.Data, nil
}
