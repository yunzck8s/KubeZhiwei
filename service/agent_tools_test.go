package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// initIsolatedAgentTestService 克隆配置并将所有默认持久化路径重定向到 t.TempDir()，防止测试污染仓库工作区
func initIsolatedAgentTestService(t *testing.T, cfg *config.AgentConfig) {
	t.Helper()
	savedAgent := Agent
	savedTurns := Turns
	t.Cleanup(func() {
		if Turns != nil && Turns != savedTurns {
			Turns.Close()
		}
		Agent = savedAgent
		Turns = savedTurns
	})

	var cloned config.AgentConfig
	if cfg != nil {
		cloned = *cfg
	}
	tmp := t.TempDir()
	if cloned.SkillsStateFile == "" {
		cloned.SkillsStateFile = filepath.Join(tmp, "agent_skills.json")
	}
	if cloned.ProvidersFile == "" {
		cloned.ProvidersFile = filepath.Join(tmp, "agent_providers.json")
	}
	if cloned.SidecarSettingsFile == "" {
		cloned.SidecarSettingsFile = filepath.Join(tmp, "agent_sidecar_settings.json")
	}
	if cloned.SessionsFile == "" {
		cloned.SessionsFile = filepath.Join(tmp, "agent_sessions.json")
	}
	if cloned.AuditFile == "" {
		cloned.AuditFile = filepath.Join(tmp, "agent_audit.jsonl")
	}
	if cloned.InvestigateReportsFile == "" {
		cloned.InvestigateReportsFile = filepath.Join(tmp, "agent_alert_reports.json")
	}
	if cloned.SchedulesFile == "" {
		cloned.SchedulesFile = filepath.Join(tmp, "agent_schedules.json")
	}
	if cloned.ScheduleRunsFile == "" {
		cloned.ScheduleRunsFile = filepath.Join(tmp, "agent_schedule_runs.json")
	}
	InitAgentService(&cloned)
}

// 启动一个带 MCP handler 的 httptest server，返回 URL
func setupAgentMCPTestServer(t *testing.T, cfg *config.AgentConfig) string {
	t.Helper()
	initIsolatedAgentTestService(t, cfg)
	srv := httptest.NewServer(Agent.MCPHandler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func connectAgentMCP(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-test", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url}, nil)
	if err != nil {
		t.Fatalf("MCP 连接失败: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callToolText(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("调用工具 %s 失败: %v", name, err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("工具 %s 返回空 content", name)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("工具 %s 返回的不是文本 content", name)
	}
	return tc.Text
}

// 协议层冒烟：list_tools 能看到四个 spike 工具
func TestAgentMCPToolsList(t *testing.T) {
	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	session := connectAgentMCP(t, url)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var names []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("枚举工具失败: %v", err)
		}
		names = append(names, tool.Name)
	}
	want := map[string]bool{
		"get_events":                         false,
		"query_logs":                         false,
		"query_metrics":                      false,
		"list_crds":                          false,
		"get_custom_resource":                false,
		"list_wecom_targets":                 false,
		"send_wecom_notification":            false,
		"get_inspection_snapshot":            false,
		"get_sla_error_details":              false,
		"get_pod_logs_k8s":                   false,
		"get_k8s_resource":                   false,
		"http_probe_readonly":                false,
		"get_secret_metadata":                false,
		"k8s_rollout_restart":                false,
		"k8s_scale_workload":                 false,
		"k8s_rollback_workload":              false,
		"k8s_delete_pod":                     false,
		"k8s_patch_configmap":                false,
		"k8s_apply_yaml":                     false,
		"k8s_prepare_secret_update":          false,
		"personal_memory_list":               false,
		"personal_memory_read":               false,
		"search_troubleshooting_experience":  false,
		"personal_memory_write":              false,
		"personal_memory_delete":             false,
		"propose_troubleshooting_experience": false,
		"export_logs":                        false,
		"list_namespaces":                    false,
		"query_namespace_metrics":            false,
		"k8s_helm_list":                      false,
		"k8s_velero_list":                    false,
		"k8s_delete_resource":                false,
		"k8s_node_operate":                   false,
		"k8s_helm_rollback":                  false,
		"k8s_velero_backup":                  false,
	}
	for _, n := range names {
		if _, ok := want[n]; ok {
			want[n] = true
		}
	}
	for n, found := range want {
		if !found {
			t.Errorf("缺少工具 %s，实际工具列表: %v", n, names)
		}
	}
	if len(names) != 51 {
		t.Errorf("期望注册 51 个 Go MCP 工具，实际 %d: %v", len(names), names)
	}
	// 平台只服务单集群，list_clusters 已移除
	for _, n := range names {
		if n == "list_clusters" {
			t.Errorf("list_clusters 应已移除，实际工具列表: %v", names)
		}
	}
}

// 工具调用：正常路径与错误文本化
func TestAgentMCPToolCalls(t *testing.T) {
	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	session := connectAgentMCP(t, url)

	// get_events 在未初始化 K8s 时：应返回 ERROR 文本（而不是协议错误/崩溃）
	if out := callToolText(t, session, "get_events", map[string]any{}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("get_events 错误路径应返回 ERROR 文本，实际: %s", out)
	}

	// 旧会话续聊时模型会照着历史重发带 cluster 的调用；schema 是
	// additionalProperties:false，该字段必须仍被接受（值忽略），否则调用会被判非法
	if out := callToolText(t, session, "get_events", map[string]any{"cluster": "PROD-2"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("传入已废弃的 cluster 应被忽略并走正常错误路径，实际: %s", out)
	}

	// query_logs：LogQuery 服务未初始化时应返回 ERROR 文本
	oldLogQuery := LogQuery
	LogQuery = nil
	defer func() { LogQuery = oldLogQuery }()
	if out := callToolText(t, session, "query_logs", map[string]any{"cluster": "TST-1", "keyword": "ERROR"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("query_logs 未初始化路径应返回 ERROR 文本，实际: %s", out)
	}

	// query_metrics：VM 入口不可达时应快速返回 ERROR 文本
	oldEndpoint := config.VMSelectEndpoint
	config.VMSelectEndpoint = "http://127.0.0.1:1"
	defer func() { config.VMSelectEndpoint = oldEndpoint }()
	if out := callToolText(t, session, "query_metrics", map[string]any{"promql": "up"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("query_metrics 不可达路径应返回 ERROR 文本，实际: %s", out)
	}

	// list_crds / get_custom_resource 在未初始化 K8s 时应返回 ERROR 文本
	if out := callToolText(t, session, "list_crds", map[string]any{}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("list_crds 错误路径应返回 ERROR 文本，实际: %s", out)
	}
	if out := callToolText(t, session, "get_custom_resource", map[string]any{"crd": "vmrules.operator.victoriametrics.com"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("get_custom_resource 错误路径应返回 ERROR 文本，实际: %s", out)
	}
	if out := callToolText(t, session, "get_sla_error_details", map[string]any{}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("get_sla_error_details 未初始化路径应返回 ERROR 文本，实际: %s", out)
	}
	if out := callToolText(t, session, "get_pod_logs_k8s", map[string]any{"namespace": "prod", "pod": "p1"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("get_pod_logs_k8s 未初始化路径应返回 ERROR 文本，实际: %s", out)
	}
	if out := callToolText(t, session, "get_k8s_resource", map[string]any{"kind": "secret", "namespace": "prod"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("get_k8s_resource secret 拦截应返回 ERROR 文本，实际: %s", out)
	}
	if out := callToolText(t, session, "http_probe_readonly", map[string]any{"url": "http://169.254.169.254/latest/meta-data/"}); !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("http_probe_readonly 元数据拦截应返回 ERROR 文本，实际: %s", out)
	}
}

// token 鉴权：配置了 mcp_token 后，无 token 拒、正确 token 放行
func TestAgentMCPTokenAuth(t *testing.T) {
	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true, MCPToken: "secret-token"})

	// 无 token：连接应失败（initialize 请求 401）
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-test", Version: "v0"}, nil)
	if _, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1}, nil); err == nil {
		t.Fatal("无 token 连接应被拒绝")
	}
}

// 截断逻辑单测（纯函数）
func TestAgentToolResultTruncation(t *testing.T) {
	s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 1024}}

	// 小结果：原样返回
	res, _, _ := s.toolResult([]int{1, 2, 3})
	text := res.Content[0].(*mcp.TextContent).Text
	if text != "[1,2,3]" {
		t.Errorf("小结果应原样返回，实际: %s", text)
	}

	// 大数组：截断后必须 ≤ 预算且仍是合法 JSON
	big := make([]string, 500)
	for i := range big {
		big[i] = strings.Repeat("x", 50)
	}
	res, _, _ = s.toolResult(big)
	text = res.Content[0].(*mcp.TextContent).Text
	if len(text) > 1024 {
		t.Errorf("截断后仍超预算: %d > 1024", len(text))
	}
	if !strings.Contains(text, `"truncated":true`) {
		t.Errorf("截断结果应带 truncated 标记，实际: %s...", text[:80])
	}

	// 非数组大结果：字节截断 + 标记
	res, _, _ = s.toolResult(map[string]string{"data": strings.Repeat("y", 5000)})
	text = res.Content[0].(*mcp.TextContent).Text
	if len(text) > 1024 {
		t.Errorf("非数组截断后仍超预算: %d > 1024", len(text))
	}
	if !strings.Contains(text, "已截断") {
		t.Errorf("非数组截断应带截断标记")
	}
}

// 时间解析单测
func TestAgentParseTimeRange(t *testing.T) {
	// 相对时长
	s, e, err := agentParseTimeRange("1h", "", time.Hour)
	if err != nil {
		t.Fatalf("相对时长解析失败: %v", err)
	}
	if !s.Before(e) {
		t.Errorf("相对时长应满足 start < end，实际 start=%s end=%s", s, e)
	}
	if d := e.Sub(s); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("相对时长窗口应为 1h，实际: %v", d)
	}

	// RFC3339
	s, e, err = agentParseTimeRange("2026-08-18T00:00:00Z", "2026-08-18T01:00:00Z", time.Hour)
	if err != nil {
		t.Fatalf("RFC3339 解析失败: %v", err)
	}
	if !s.Before(e) {
		t.Errorf("RFC3339 应满足 start < end，实际 start=%s end=%s", s, e)
	}
	if s.Hour() != 0 {
		t.Errorf("start 小时应为 0，实际: %d", s.Hour())
	}

	// 非法输入
	if _, _, err = agentParseTimeRange("garbage", "", time.Hour); err == nil {
		t.Error("非法 start 应报错")
	}

	// 倒置时间范围（RFC3339 与相对时长）
	if _, _, err = agentParseTimeRange("2026-08-18T02:00:00Z", "2026-08-18T01:00:00Z", time.Hour); err == nil {
		t.Error("倒置 RFC3339 start > end 应报错")
	}
	if _, _, err = agentParseTimeRange("10m", "1h", time.Hour); err == nil {
		t.Error("倒置相对时长 start=10m > end=1h 应报错")
	}
}

func TestAgentMCPToolQueryLogs_TimeRangeOrder(t *testing.T) {
	type capturedRange struct {
		start string
		end   string
	}
	var mu sync.Mutex
	var captured []capturedRange

	const sampleLine = `{"_msg":"oom-killer invoked","_time":"2026-08-18T01:00:00Z","kubernetes.pod_namespace":"vmks","kubernetes.pod_name":"api-0","kubernetes.container_name":"api","stream":"stderr"}`
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/select/logsql/query") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		mu.Lock()
		captured = append(captured, capturedRange{
			start: r.FormValue("start"),
			end:   r.FormValue("end"),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, sampleLine)
	}))
	defer vlogSrv.Close()

	saved := LogQuery
	t.Cleanup(func() { LogQuery = saved })
	InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5},
		},
	})

	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	session := connectAgentMCP(t, url)

	// 1. 相对时长 start="2h"
	out := callToolText(t, session, "query_logs", map[string]any{
		"namespace": "vmks",
		"start":     "2h",
	})
	if !strings.Contains(out, "oom-killer invoked") {
		t.Fatalf("期望返回日志条目，实际: %s", out)
	}
	mu.Lock()
	if len(captured) != 1 {
		mu.Unlock()
		t.Fatalf("期望命中 VLog 1 次，实际: %d", len(captured))
	}
	c0 := captured[0]
	mu.Unlock()
	s0, err := time.Parse(time.RFC3339Nano, c0.start)
	if err != nil {
		t.Fatalf("解析 VLog start(%q) 失败: %v", c0.start, err)
	}
	e0, err := time.Parse(time.RFC3339Nano, c0.end)
	if err != nil {
		t.Fatalf("解析 VLog end(%q) 失败: %v", c0.end, err)
	}
	if !s0.Before(e0) {
		t.Fatalf("期望 start < end，实际 start=%s end=%s", s0, e0)
	}
	if d := e0.Sub(s0); d < 119*time.Minute || d > 121*time.Minute {
		t.Fatalf("期望约 2h 时间窗，实际: %v", d)
	}

	// 2. 显式 RFC3339 start/end
	wantStart := "2026-08-18T00:00:00Z"
	wantEnd := "2026-08-18T02:00:00Z"
	out = callToolText(t, session, "query_logs", map[string]any{
		"namespace": "vmks",
		"start":     wantStart,
		"end":       wantEnd,
	})
	if !strings.Contains(out, "oom-killer invoked") {
		t.Fatalf("期望返回日志条目，实际: %s", out)
	}
	mu.Lock()
	if len(captured) != 2 {
		mu.Unlock()
		t.Fatalf("期望命中 VLog 2 次，实际: %d", len(captured))
	}
	c1 := captured[1]
	mu.Unlock()
	s1, err := time.Parse(time.RFC3339Nano, c1.start)
	if err != nil {
		t.Fatalf("解析 VLog start(%q) 失败: %v", c1.start, err)
	}
	e1, err := time.Parse(time.RFC3339Nano, c1.end)
	if err != nil {
		t.Fatalf("解析 VLog end(%q) 失败: %v", c1.end, err)
	}
	expStart, _ := time.Parse(time.RFC3339, wantStart)
	expEnd, _ := time.Parse(time.RFC3339, wantEnd)
	if !s1.Before(e1) || !s1.Equal(expStart) || !e1.Equal(expEnd) {
		t.Fatalf("期望 start=%s end=%s，实际 start=%s end=%s", expStart, expEnd, s1, e1)
	}

	// 3. 倒置范围 start > end 应直接返回 ERROR 且不请求 VLog
	out = callToolText(t, session, "query_logs", map[string]any{
		"namespace": "vmks",
		"start":     wantEnd,
		"end":       wantStart,
	})
	if !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("倒置时间范围应返回 ERROR 文本，实际: %s", out)
	}
	mu.Lock()
	hits := len(captured)
	mu.Unlock()
	if hits != 2 {
		t.Fatalf("倒置时间范围不应请求 VLog，期望总请求数仍为 2，实际: %d", hits)
	}
}

func TestAgentMCPToolQueryMetrics_RangeTimeOrder(t *testing.T) {
	resetMetricsOverrideEnv(t)

	type capturedRange struct {
		start string
		end   string
	}
	var mu sync.Mutex
	var captured []capturedRange

	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/v1/query_range") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		q := r.URL.Query()
		mu.Lock()
		captured = append(captured, capturedRange{
			start: q.Get("start"),
			end:   q.Get("end"),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"up","instance":"node-1"},"values":[[1755475200,"1"],[1755478800,"1"]]}]}}`)
	}))
	defer vmSrv.Close()

	oldResolver := MetricsResolver
	MetricsResolver = NewMetricsBackendResolver(&config.MetricsBackendConfig{
		ForceBackend: "vm_prometheus",
		Backends: config.MetricsBackendsConfig{
			VMPrometheus: config.MetricsBackendEndpointConfig{
				Endpoint: vmSrv.URL,
				Timeout:  5,
			},
		},
	}, nil)
	t.Cleanup(func() { MetricsResolver = oldResolver })

	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	session := connectAgentMCP(t, url)

	// 1. 相对时长 start="2h"
	out := callToolText(t, session, "query_metrics", map[string]any{
		"promql": "up",
		"start":  "2h",
	})
	if !strings.Contains(out, `"instance":"node-1"`) {
		t.Fatalf("期望返回监控序列，实际: %s", out)
	}
	mu.Lock()
	if len(captured) != 1 {
		mu.Unlock()
		t.Fatalf("期望命中 VM 1 次，实际: %d", len(captured))
	}
	c0 := captured[0]
	mu.Unlock()
	s0, err := strconv.ParseInt(c0.start, 10, 64)
	if err != nil {
		t.Fatalf("解析 VM start(%q) 失败: %v", c0.start, err)
	}
	e0, err := strconv.ParseInt(c0.end, 10, 64)
	if err != nil {
		t.Fatalf("解析 VM end(%q) 失败: %v", c0.end, err)
	}
	if s0 >= e0 {
		t.Fatalf("期望 start < end，实际 start=%d end=%d", s0, e0)
	}
	if diff := e0 - s0; diff < 7140 || diff > 7260 {
		t.Fatalf("期望约 2h(7200s) 时间窗，实际: %ds", diff)
	}

	// 2. 显式 RFC3339 start/end
	wantStart := "2026-08-18T00:00:00Z"
	wantEnd := "2026-08-18T02:00:00Z"
	out = callToolText(t, session, "query_metrics", map[string]any{
		"promql": "up",
		"start":  wantStart,
		"end":    wantEnd,
	})
	if !strings.Contains(out, `"instance":"node-1"`) {
		t.Fatalf("期望返回监控序列，实际: %s", out)
	}
	mu.Lock()
	if len(captured) != 2 {
		mu.Unlock()
		t.Fatalf("期望命中 VM 2 次，实际: %d", len(captured))
	}
	c1 := captured[1]
	mu.Unlock()
	s1, err := strconv.ParseInt(c1.start, 10, 64)
	if err != nil {
		t.Fatalf("解析 VM start(%q) 失败: %v", c1.start, err)
	}
	e1, err := strconv.ParseInt(c1.end, 10, 64)
	if err != nil {
		t.Fatalf("解析 VM end(%q) 失败: %v", c1.end, err)
	}
	expStart, _ := time.Parse(time.RFC3339, wantStart)
	expEnd, _ := time.Parse(time.RFC3339, wantEnd)
	if s1 >= e1 || s1 != expStart.Unix() || e1 != expEnd.Unix() {
		t.Fatalf("期望 start=%d end=%d，实际 start=%d end=%d", expStart.Unix(), expEnd.Unix(), s1, e1)
	}

	// 3. 倒置范围 start > end 应直接返回 ERROR 且不请求 VM
	out = callToolText(t, session, "query_metrics", map[string]any{
		"promql": "up",
		"start":  wantEnd,
		"end":    wantStart,
	})
	if !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("倒置时间范围应返回 ERROR 文本，实际: %s", out)
	}
	mu.Lock()
	hits := len(captured)
	mu.Unlock()
	if hits != 2 {
		t.Fatalf("倒置时间范围不应请求 VM，期望总请求数仍为 2，实际: %d", hits)
	}
}

func TestAgentMCPToolQueryLogs_EmptyReturnsMessage(t *testing.T) {
	vlogSrv := mockVLogQueryServer(t, "/select/logsql/query", []string{})
	defer vlogSrv.Close()

	saved := LogQuery
	t.Cleanup(func() { LogQuery = saved })
	InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5},
		},
	})

	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	session := connectAgentMCP(t, url)

	out := callToolText(t, session, "query_logs", map[string]any{
		"namespace": "vmks",
		"start":     "1h",
	})
	if !strings.Contains(out, `"message":"此区间没有日志输出"`) {
		t.Errorf("期望包含 '此区间没有日志输出'，实际: %s", out)
	}
	if !strings.Contains(out, `"entries":[]`) {
		t.Errorf("期望包含 '\"entries\":[]'，实际: %s", out)
	}
}

func TestAgentMCPTokenAuthLoopbackAndRemoteFallback(t *testing.T) {
	savedAdmin := config.AdminToken
	config.AdminToken = "admin-fallback-tok"
	t.Cleanup(func() { config.AdminToken = savedAdmin })

	initIsolatedAgentTestService(t, &config.AgentConfig{Enabled: true})
	h := Agent.MCPHandler()

	// 1. 外部 IP 未带令牌 → 401（防止公网 Fail-Open）
	reqRemote := httptest.NewRequest(http.MethodPost, "/api/agent/mcp", strings.NewReader(`{}`))
	reqRemote.RemoteAddr = "192.168.1.88:54321"
	wRemote := httptest.NewRecorder()
	h.ServeHTTP(wRemote, reqRemote)
	if wRemote.Code != http.StatusUnauthorized {
		t.Fatalf("非回环来源无 token 访问 MCP 应返回 401，实际 %d", wRemote.Code)
	}

	// 2. 外部 IP 携带正确 AdminToken → 放行过 checkToken（不会返回 401）
	reqAdmin := httptest.NewRequest(http.MethodPost, "/api/agent/mcp", strings.NewReader(`{}`))
	reqAdmin.RemoteAddr = "192.168.1.88:54321"
	reqAdmin.Header.Set("Authorization", "Bearer admin-fallback-tok")
	wAdmin := httptest.NewRecorder()
	h.ServeHTTP(wAdmin, reqAdmin)
	if wAdmin.Code == http.StatusUnauthorized {
		t.Fatalf("非回环来源携带 AdminToken 不应被 checkToken 拒绝，实际 %d", wAdmin.Code)
	}

	// 3. 回环来源无 mcp_token → 放行过 checkToken（不会返回 401）
	reqLoop := httptest.NewRequest(http.MethodPost, "/api/agent/mcp", strings.NewReader(`{}`))
	reqLoop.RemoteAddr = "127.0.0.1:54321"
	wLoop := httptest.NewRecorder()
	h.ServeHTTP(wLoop, reqLoop)
	if wLoop.Code == http.StatusUnauthorized {
		t.Fatalf("回环来源在未配置 mcp_token 时应放行，实际 %d", wLoop.Code)
	}
}

func TestClassifyAuditRequestRemediationAndAgentRoutes(t *testing.T) {
	action, kind, _, name, ok := ClassifyAuditRequest("POST", "/api/alerts/reports/rep-1/actions/act-1/approve", nil, nil)
	if !ok || action != "批准告警受控自愈动作" || kind != "AlertRemediation" || name != "rep-1/act-1" {
		t.Fatalf("approve audit mismatch: ok=%v action=%q kind=%q name=%q", ok, action, kind, name)
	}

	action, kind, _, _, ok = ClassifyAuditRequest("PUT", "/api/agent/settings", nil, []byte(`{"remediation":{"mode":"approval"}}`))
	if !ok || action != "更新 AI 与受控自愈设置" || kind != "AgentSettings" {
		t.Fatalf("agent settings audit mismatch: ok=%v action=%q kind=%q", ok, action, kind)
	}
}

func TestAgentMCPStatelessAcrossHAReplicas(t *testing.T) {
	const mcpToken = "ha-mcp-shared-token"
	newReplica := func() *AgentService {
		s := &AgentService{
			cfg: &config.AgentConfig{
				Enabled:  true,
				MCPToken: mcpToken,
			},
		}
		s.mcpServer = mcp.NewServer(&mcp.Implementation{Name: "kubea", Version: "0.1.0"}, nil)
		s.registerTools()
		s.mcpHTTP = newAgentMCPHTTPHandler(s.mcpServer)
		return s
	}

	replicaA := newReplica()
	replicaB := newReplica()
	handlerA := replicaA.MCPHandler()
	handlerB := replicaB.MCPHandler()

	var total, hitsA, hitsB atomic.Int64
	lbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if total.Add(1)%2 == 1 {
			hitsA.Add(1)
			handlerA.ServeHTTP(w, r)
			return
		}
		hitsB.Add(1)
		handlerB.ServeHTTP(w, r)
	}))
	t.Cleanup(lbSrv.Close)

	scope := BuildSystemAgentExecutionScope(AgentSessionKindSchedule, "TST-1", false, false)
	scopeTok, err := SignAgentMCPScopeToken(AgentMCPScopeSigningSecret(replicaA), scope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken: %v", err)
	}
	headers := map[string]string{
		"Authorization":     "Bearer " + mcpToken,
		"X-Kubea-MCP-Scope": scopeTok,
	}

	sess, err := connectAgentMCPWithHeaders(t, lbSrv.URL, headers)
	if err != nil {
		t.Fatalf("cross-replica MCP connect failed: %v", err)
	}
	t.Cleanup(func() { sess.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var toolNames []string
	var hasInspectionSnapshot bool
	for tool, err := range sess.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("cross-replica tools/list failed: %v", err)
		}
		toolNames = append(toolNames, tool.Name)
		if tool.Name == "get_inspection_snapshot" {
			hasInspectionSnapshot = true
		}
	}
	if len(toolNames) != 51 || !hasInspectionSnapshot {
		t.Fatalf("expected 51 tools including get_inspection_snapshot, got %d (%v)", len(toolNames), toolNames)
	}

	out1 := callToolText(t, sess, "get_events", map[string]any{})
	if !strings.HasPrefix(out1, "ERROR:") {
		t.Fatalf("expected text ERROR from get_events without k8s client, got: %s", out1)
	}
	out2 := callToolText(t, sess, "get_inspection_snapshot", map[string]any{"domains": []string{"alerts"}})
	if strings.TrimSpace(out2) == "" {
		t.Fatalf("expected non-empty snapshot response from get_inspection_snapshot")
	}

	if hitsA.Load() < 2 || hitsB.Load() < 2 {
		t.Fatalf("expected requests to alternate across both HA replicas, got hitsA=%d hitsB=%d", hitsA.Load(), hitsB.Load())
	}

	// Verify stateless wire semantics directly: POST initialize returns 200 without Mcp-Session-Id; GET returns 405 Allow: POST.
	initReq, err := http.NewRequest(http.MethodPost, lbSrv.URL, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"wire-check","version":"1.0"}}}`,
	))
	if err != nil {
		t.Fatalf("NewRequest POST: %v", err)
	}
	initReq.Header.Set("Authorization", "Bearer "+mcpToken)
	initReq.Header.Set("X-Kubea-MCP-Scope", scopeTok)
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("Accept", "application/json, text/event-stream")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatalf("raw POST initialize: %v", err)
	}
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on stateless initialize, got %d", initResp.StatusCode)
	}
	if sid := initResp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.Fatalf("expected empty Mcp-Session-Id on stateless MCP response, got %q", sid)
	}

	getReq, err := http.NewRequest(http.MethodGet, lbSrv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest GET: %v", err)
	}
	getReq.Header.Set("Authorization", "Bearer "+mcpToken)
	getReq.Header.Set("X-Kubea-MCP-Scope", scopeTok)
	getReq.Header.Set("Accept", "text/event-stream")
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("raw GET: %v", err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected HTTP 405 on stateless GET, got %d", getResp.StatusCode)
	}
	if allow := getResp.Header.Get("Allow"); !strings.Contains(allow, http.MethodPost) {
		t.Fatalf("expected Allow header containing POST on 405 response, got %q", allow)
	}
}

func TestToolGetSloStatus_PropagatesContextCancellation(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() { SetClickHouse(savedCH) })
	SetClickHouse(&ClickHouseService{conn: &slaCacheTestConn{}, config: &config.AppConfig{}})

	svc := &AgentService{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, _, err := svc.toolGetSloStatus(ctx, nil, agentGetSloStatusInput{Domain: "api.example.com", TimeRange: "24h"})
	if err != nil {
		t.Fatalf("toolGetSloStatus returned unexpected Go error: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "context canceled") {
		t.Fatalf("expected cancelled context to propagate to GetOverviewContext/GetTopContext/GetInterfaceSLOsContext, got: %s", text)
	}
}

type sloToolMockConn struct {
	driver.Conn
}

func (c *sloToolMockConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	if strings.Contains(query, "countIf(status >= 500)") {
		return &inspectionSLAStaticRow{vals: []any{uint64(1), uint64(49), float64(0.05)}}
	}
	return &inspectionSLAStaticRow{vals: []any{uint64(1000), uint64(950), float64(120), []float64{0.02, 0.05, 0.10, 0.20}}}
}

func (c *sloToolMockConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "GROUP BY path HAVING total_count >= 5"):
		return &multiSliceTestRows{rows: [][]any{
			{"/mainApi/mobile/Util/getQueryInfo", uint64(49), uint64(0), float64(1.0), []float64{0.01, 0.02, 0.03, 0.05}},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path HAVING total >= 5") && strings.Contains(query, "quantilesMerge"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/assets/app.js", uint64(50), uint64(0), float64(1.0), []float64{0.01, 0.02, 0.03, 0.05}},
			{"api.example.com", "/mainApi/mobile/Util/getQueryInfo", uint64(49), uint64(0), float64(1.0), []float64{0.01, 0.02, 0.03, 0.05}},
		}}, nil
	case strings.Contains(query, "SELECT toInt32(status) AS st"):
		return &multiSliceTestRows{rows: [][]any{
			{int32(404), uint64(49)},
			{int32(500), uint64(1)},
		}}, nil
	case strings.Contains(query, "status >= 500 AND path != ''"):
		return &multiSliceTestRows{rows: [][]any{
			{"/mainApi/orders/pay", int32(500), uint64(1)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain, path"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", "/assets/app.js", uint64(100), uint64(0)},
			{"api.example.com", "/mainApi/mobile/Util/getQueryInfo", uint64(100), uint64(51)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain") && !strings.Contains(query, "HAVING"):
		return &multiSliceTestRows{rows: [][]any{
			{"api.example.com", uint64(10000), uint64(9900)},
		}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

func TestToolGetSloStatus_FiltersStaticAndOmitsMisleadingErr5xxAlias(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() { SetClickHouse(savedCH) })

	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "slo_tool_sla.json"))
	SetClickHouse(&ClickHouseService{
		conn:        &sloToolMockConn{},
		config:      &config.AppConfig{},
		slaSettings: mgr,
	})

	svc := &AgentService{}
	res, _, err := svc.toolGetSloStatus(context.Background(), nil, agentGetSloStatusInput{Domain: "api.example.com", TimeRange: "24h"})
	if err != nil || res.IsError {
		t.Fatalf("toolGetSloStatus unexpected failure: err=%v res=%+v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("invalid JSON from toolGetSloStatus: %v", err)
	}
	if _, ok := parsed["alert_policy"].(map[string]any); !ok {
		t.Fatalf("expected alert_policy in get_slo_status output: %+v", parsed)
	}
	if _, ok := parsed["metric_note"].(string); !ok {
		t.Fatalf("expected metric_note in get_slo_status output: %+v", parsed)
	}
	if _, ok := parsed["status_breakdown"].(map[string]any); !ok {
		t.Fatalf("expected status_breakdown in get_slo_status output: %+v", parsed)
	}
	if _, ok := parsed["top_5xx_paths"].([]any); !ok {
		t.Fatalf("expected non-nil top_5xx_paths in get_slo_status output: %+v", parsed)
	}
	ifaces, ok := parsed["interface_slos"].([]any)
	if !ok || len(ifaces) != 1 {
		t.Fatalf("expected static asset filtered leaving 1 interface_slo, got %+v", parsed["interface_slos"])
	}
	first := ifaces[0].(map[string]any)
	if first["path"] != "/mainApi/mobile/Util/getQueryInfo" {
		t.Fatalf("unexpected interface_slo path: %+v", first)
	}
	if _, hasAlias := first["err_5xx_rate"]; hasAlias {
		t.Fatalf("interface_slos item must not expose misleading err_5xx_rate alias: %+v", first)
	}
}
