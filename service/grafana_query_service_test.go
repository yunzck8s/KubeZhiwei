package service

import (
	"context"
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestInterpolateGrafanaExpr_MacrosAndMultiSelectVariables(t *testing.T) {
	declared := map[string]compiledVariable{
		"cluster": {
			Normalized: NormalizedVariable{Name: "cluster", Type: "constant", Current: []string{".*"}},
		},
		"namespace": {
			Normalized: NormalizedVariable{Name: "namespace", Type: "query", Multi: true, IncludeAll: true},
		},
		"node": {
			Normalized: NormalizedVariable{Name: "node", Type: "query", Multi: false, IncludeAll: false},
		},
		"node_port": {
			Normalized: NormalizedVariable{Name: "node_port", Type: "custom", Multi: false},
		},
	}

	vars := map[string][]string{
		"cluster":   {".*"},
		"namespace": {"app-backend", "kube.system"},
		"node":      {"10.0.12.101:9100"},
		"node_port": {"30090"},
	}

	// 1. $__rate_interval / $__interval / 多值正则转义 / 前缀不串扰 ($node vs $node_port) / 精确等号不转义点号
	raw := `sum(rate(container_cpu_usage_seconds_total{cluster=~"$cluster", namespace=~"$namespace", instance="$node", port="$node_port"}[$__rate_interval])) / $__interval_ms`
	got := InterpolateGrafanaExpr(raw, declared, vars, 1700000000, 1700003600, 30)
	want := `sum(rate(container_cpu_usage_seconds_total{cluster=~".*", namespace=~"(app-backend|kube\.system)", instance="10.0.12.101:9100", port="30090"}[45s]))`
	// 注意 step=30s 时 max(30+15, 60) = 60s -> "1m"
	want = strings.Replace(want, "[45s]", "[1m]", 1) + " / 30000"
	if got != want {
		t.Fatalf("InterpolateGrafanaExpr 不符:\ngot:  %s\nwant: %s", got, want)
	}

	// 2. 全选哨兵 __all__ 展开为 .*
	varsAll := map[string][]string{
		"namespace": {GrafanaSelectAllSentinel},
	}
	gotAll := InterpolateGrafanaExpr(`kube_pod_info{namespace=~"$namespace"}`, declared, varsAll, 1700000000, 1700003600, 60)
	if gotAll != `kube_pod_info{namespace=~".*"}` {
		t.Fatalf("__all__ 展开不符: got %s", gotAll)
	}

	// 3. 格式化修饰符 :pipe / :csv / :regex / :glob
	gotMods := InterpolateGrafanaExpr(`${namespace:pipe} | ${namespace:csv} | ${namespace:glob}`, declared, vars, 1700000000, 1700003600, 60)
	if gotMods != `app-backend|kube.system | app-backend,kube.system | {app-backend,kube.system}` {
		t.Fatalf("格式修饰符展开不符: got %s", gotMods)
	}
}

func TestGrafanaQueryService_ProxyByUIDOnly_VarValues_AndPanelQueries(t *testing.T) {
	resetGrafanaOverrideEnv(t)

	svc := makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30090)
	sec := makeGrafanaSecret("vmks", "vmks-grafana", "admin", "ms-pass")
	node := makeGrafanaNode("ms-node-1", "10.0.3.43", true)
	cs := fake.NewSimpleClientset(svc, sec, node)

	dashboardPayload := `{
		"meta": {"folderTitle": "Kubernetes"},
		"dashboard": {
			"uid": "k8s_views_pods",
			"title": "Kubernetes / Views / Pods",
			"schemaVersion": 39,
			"templating": {
				"list": [
					{
						"name": "namespace",
						"type": "query",
						"includeAll": true,
						"multi": true,
						"sort": 1,
						"datasource": {"type": "prometheus", "uid": "P4169E866C3094E38"},
						"query": "label_values(kube_pod_info{cluster=\"ms\", job=\"kube-state-metrics\"}, namespace)"
					},
					{
						"name": "node_ip",
						"type": "query",
						"regex": "/.*internal_ip=\"([^\"]+)\".*/",
						"datasource": {"type": "prometheus", "uid": "P4169E866C3094E38"},
						"query": "query_result(kube_node_info)"
					},
					{
						"name": "log_ns",
						"type": "query",
						"datasource": {"type": "victoriametrics-logs-datasource", "uid": "PCE552EACBA88D9CD"},
						"query": {"query": "*", "type": "fieldValue", "field": "kubernetes.pod_namespace"}
					}
				]
			},
			"panels": [
				{
					"id": 1,
					"title": "Pod CPU",
					"type": "timeseries",
					"gridPos": {"x": 0, "y": 0, "w": 12, "h": 8},
					"datasource": {"type": "prometheus", "uid": "P4169E866C3094E38"},
					"targets": [{
						"refId": "A",
						"expr": "sum(rate(container_cpu_usage_seconds_total{namespace=~\"$namespace\"}[$__rate_interval])) by (pod)",
						"legendFormat": "{{pod}}"
					}]
				},
				{
					"id": 2,
					"title": "Running On Node",
					"type": "stat",
					"gridPos": {"x": 12, "y": 0, "w": 6, "h": 4},
					"options": {"textMode": "name", "reduceOptions": {"calcs": ["lastNotNull"]}},
					"datasource": {"type": "prometheus", "uid": "P4169E866C3094E38"},
					"targets": [{
						"refId": "A",
						"instant": true,
						"range": false,
						"expr": "kube_pod_info{namespace=~\"$namespace\"}",
						"legendFormat": "{{ node }}"
					}]
				},
				{
					"id": 3,
					"title": "Resource Table",
					"type": "table",
					"gridPos": {"x": 0, "y": 8, "w": 24, "h": 8},
					"datasource": {"type": "prometheus", "uid": "P4169E866C3094E38"},
					"targets": [
						{"refId": "A", "format": "table", "instant": true, "expr": "pod_cpu", "legendFormat": "CPU"},
						{"refId": "B", "format": "table", "instant": true, "expr": "pod_mem", "legendFormat": "Memory"}
					]
				},
				{
					"id": 4,
					"title": "VictoriaLogs Stream",
					"type": "logs",
					"gridPos": {"x": 0, "y": 16, "w": 24, "h": 10},
					"datasource": {"type": "victorialogs-datasource", "uid": "PCE552EACBA88D9CD"},
					"targets": [{"refId": "A", "expr": "kubernetes.pod_namespace:~\"$namespace\" error"}]
				}
			]
		}
	}`

	resolver := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	resolver.inCluster = func() bool { return true }
	resolver.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			// 强制守护不变量：严禁出现 /api/datasources/proxy/<数字ID>/ 路由（Grafana 13 已移除）
			if strings.HasPrefix(req.URL.Path, "/api/datasources/proxy/") && !strings.HasPrefix(req.URL.Path, "/api/datasources/proxy/uid/") {
				t.Fatalf("检测到禁止的数字 ID 代理路径（Grafana 13 返回 404）: %s", req.URL.Path)
			}

			_, pass, ok := req.BasicAuth()
			if !ok || pass != "ms-pass" {
				return grafanaJSONResponse(http.StatusUnauthorized, `{"message":"Unauthorized"}`), nil
			}

			switch req.URL.Path {
			case "/api/datasources":
				return grafanaJSONResponse(http.StatusOK, `[
					{"id":1,"uid":"P4169E866C3094E38","name":"VictoriaMetrics","type":"prometheus","isDefault":true},
					{"id":2,"uid":"PCE552EACBA88D9CD","name":"VictoriaLogs","type":"victoriametrics-logs-datasource","isDefault":false}
				]`), nil
			case "/api/health":
				return grafanaJSONResponse(http.StatusOK, `{"version":"13.0.1"}`), nil
			case "/api/search":
				return grafanaJSONResponse(http.StatusOK, `[{"uid":"k8s_views_pods","title":"Kubernetes / Views / Pods","type":"dash-db"}]`), nil
			case "/api/dashboards/uid/k8s_views_pods":
				return grafanaJSONResponse(http.StatusOK, dashboardPayload), nil

			// Prometheus 变量与面板查询代理
			case "/api/datasources/proxy/uid/P4169E866C3094E38/api/v1/label/namespace/values":
				if req.URL.Query().Get("match[]") != `kube_pod_info{cluster="ms", job="kube-state-metrics"}` {
					t.Fatalf("label_values 花括号内含逗号的选择器解析错误: %q", req.URL.Query().Get("match[]"))
				}
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["default","app-backend"]}`), nil

			case "/api/datasources/proxy/uid/P4169E866C3094E38/api/v1/query":
				qExpr := req.URL.Query().Get("query")
				switch qExpr {
				case "kube_node_info":
					return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"kube_node_info","node":"ms-1","internal_ip":"10.0.3.43"},"value":[1700003600,"1"]}]}}`), nil
				case `kube_pod_info{namespace=~"app-backend"}`:
					return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"kube_pod_info","node":"ms-worker-01","pod":"kubea-0"},"value":[1700003600,"1"]}]}}`), nil
				case "pod_cpu":
					return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"kubea-0"},"value":[1700003600,"0.35"]}]}}`), nil
				case "pod_mem":
					return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"kubea-0"},"value":[1700003600,"268435456"]}]}}`), nil
				}

			case "/api/datasources/proxy/uid/P4169E866C3094E38/api/v1/query_range":
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"kubea-0"},"values":[[1700000000,"0.20"],[1700001800,"NaN"],[1700003600,"0.60"]]}]}}`), nil

			// VictoriaLogs 变量与 NDJSON 日志代理
			case "/api/datasources/proxy/uid/PCE552EACBA88D9CD/select/logsql/field_values":
				return grafanaJSONResponse(http.StatusOK, `{"values":[{"value":"app-backend","hits":42}]}`), nil
			case "/api/datasources/proxy/uid/PCE552EACBA88D9CD/select/logsql/query":
				ndjson := `{"_time":"2026-11-11T08:00:00Z","_msg":"OOM guard ok","level":"INFO","kubernetes.pod_name":"kubea-0"}` + "\n"
				return grafanaJSONResponse(http.StatusOK, ndjson), nil
			}
			return grafanaJSONResponse(http.StatusNotFound, `{"message":"not found"}`), nil
		}),
	}

	qSvc := NewGrafanaQueryService(resolver)

	// 1. GetStatus 校验
	st := qSvc.GetStatus(context.Background(), "ms")
	if !st.Connected || st.Version != "13.0.1" || st.DashboardCount != 1 || st.ExternalURL != "http://10.0.3.43:30090" {
		t.Fatalf("GetStatus 不符: %+v", st)
	}

	// 2. ResolveVarValues: label_values + sort=1 (字典升序) + IncludeAll 首项 __all__
	nsRes, err := qSvc.ResolveVarValues(context.Background(), "ms", "k8s_views_pods", "namespace", 1700000000, 1700003600, nil)
	if err != nil {
		t.Fatalf("ResolveVarValues(namespace) 失败: %v", err)
	}
	wantNS := []GrafanaVarOption{
		{Text: "All", Value: GrafanaSelectAllSentinel},
		{Text: "app-backend", Value: "app-backend"},
		{Text: "default", Value: "default"},
	}
	if !reflect.DeepEqual(nsRes.Options, wantNS) {
		t.Fatalf("namespace options = %+v, want %+v", nsRes.Options, wantNS)
	}

	// 3. ResolveVarValues: query_result + regex 捕获组提取
	ipRes, err := qSvc.ResolveVarValues(context.Background(), "ms", "k8s_views_pods", "node_ip", 1700000000, 1700003600, nil)
	if err != nil || len(ipRes.Options) != 1 || ipRes.Options[0].Value != "10.0.3.43" {
		t.Fatalf("query_result + regex 捕获失败: opts=%+v err=%v", ipRes, err)
	}

	// 4. ResolveVarValues: VictoriaLogs field_values
	vlVarRes, err := qSvc.ResolveVarValues(context.Background(), "ms", "k8s_views_pods", "log_ns", 1700000000, 1700003600, nil)
	if err != nil || len(vlVarRes.Options) != 1 || vlVarRes.Options[0].Value != "app-backend" {
		t.Fatalf("VictoriaLogs field_values 失败: opts=%+v err=%v", vlVarRes, err)
	}

	runtimeVars := map[string][]string{"namespace": {"app-backend"}}

	// 5. QueryPanel #1: Timeseries 曲线 + NaN 安全序列化为 null + stats 预聚合
	p1Res, err := qSvc.QueryPanel(context.Background(), "ms", "k8s_views_pods", 1, 1700000000, 1700003600, 60, runtimeVars)
	if err != nil || len(p1Res.Series) != 1 {
		t.Fatalf("QueryPanel(1) 失败: res=%+v err=%v", p1Res, err)
	}
	if p1Res.Series[0].Name != "kubea-0" || p1Res.Series[0].TextValue != "" {
		t.Fatalf("数值序列 Name/TextValue 不符: %+v", p1Res.Series[0])
	}
	if p1Res.Series[0].Stats.Mean == nil || *p1Res.Series[0].Stats.Mean != 0.40 {
		t.Fatalf("Stats.Mean 应忽略 NaN 计算均值 0.40: %+v", p1Res.Series[0].Stats)
	}
	if _, mErr := json.Marshal(p1Res); mErr != nil {
		t.Fatalf("含 NaN 点位的响应必须能安全 JSON 序列化: %v", mErr)
	}

	// 6. QueryPanel #2: Stat instant 标签文本卡片 (textMode=name -> textValue="ms-worker-01")
	p2Res, err := qSvc.QueryPanel(context.Background(), "ms", "k8s_views_pods", 2, 1700000000, 1700003600, 60, runtimeVars)
	if err != nil || len(p2Res.Series) != 1 || p2Res.Series[0].TextValue != "ms-worker-01" {
		t.Fatalf("Stat 标签文本卡片提取失败: %+v err=%v", p2Res, err)
	}

	// 7. QueryPanel #3: 多目标表格按标签外连接成宽表 [pod, CPU, Memory]
	p3Res, err := qSvc.QueryPanel(context.Background(), "ms", "k8s_views_pods", 3, 1700000000, 1700003600, 60, runtimeVars)
	if err != nil {
		t.Fatalf("QueryPanel(3) 表格查询失败: %v", err)
	}
	wantCols := []string{"pod", "CPU", "Memory"}
	if !reflect.DeepEqual(p3Res.Table.Columns, wantCols) || len(p3Res.Table.Rows) != 1 {
		t.Fatalf("多目标宽表连接不符: %+v", p3Res.Table)
	}

	// 8. QueryPanel #4: VictoriaLogs NDJSON 日志明细解析
	p4Res, err := qSvc.QueryPanel(context.Background(), "ms", "k8s_views_pods", 4, 1700000000, 1700003600, 60, runtimeVars)
	if err != nil || len(p4Res.Logs) != 1 || p4Res.Logs[0].Line != "OOM guard ok" || p4Res.Logs[0].Level != "info" {
		t.Fatalf("VictoriaLogs 日志明细解析失败: %+v err=%v", p4Res, err)
	}

	// 9. 未部署 Grafana 的集群 GetStatus 优雅返回 connected=false（不抛错）
	emptyCS := fake.NewSimpleClientset(&corev1.Namespace{})
	emptySvc := NewGrafanaQueryService(NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return emptyCS, nil
	}))
	stDisconnected := emptySvc.GetStatus(context.Background(), "empty-cluster")
	if stDisconnected.Connected || stDisconnected.Error == "" || stDisconnected.Datasources == nil {
		t.Fatalf("未安装 Grafana 时 GetStatus 应返回 connected=false 与非 nil datasources: %+v", stDisconnected)
	}
}

func TestGrafanaQueryService_VictoriaLogsInClauseAndTableInstantRouting(t *testing.T) {
	// 1. 验证 LogsQL :in($var) 与 :~ $var 在同一套变量声明（含 allValue: ".*"）下的精准上下文区分
	declared := map[string]compiledVariable{
		"namespace": {
			Normalized: NormalizedVariable{Name: "namespace", Type: "query", Multi: true, IncludeAll: true, AllValue: ".*"},
		},
		"pod": {
			Normalized: NormalizedVariable{Name: "pod", Type: "query", Multi: true, IncludeAll: true, AllValue: ".*"},
		},
		"container": {
			Normalized: NormalizedVariable{Name: "container", Type: "query", Multi: true, IncludeAll: true, AllValue: "*"},
		},
	}

	// 多选具体值 + All 混合场景
	varsMulti := map[string][]string{
		"namespace": {"clickhouse", "default"},
		"pod":       {GrafanaSelectAllSentinel},
		"container": {"kubea"},
	}
	inExpr := `kubernetes.pod_namespace:in($namespace) kubernetes.pod_name:in($pod) kubernetes.container_name:in($container)`
	gotIn := InterpolateGrafanaExpr(inExpr, declared, varsMulti, 1700000000, 1700003600, 60)
	wantIn := `kubernetes.pod_namespace:in("clickhouse","default") kubernetes.pod_name:in(*) kubernetes.container_name:in("kubea")`
	if gotIn != wantIn {
		t.Fatalf("LogsQL :in() 展开不符:\n got: %s\nwant: %s", gotIn, wantIn)
	}

	// 正则 :~ 上下文必须继续输出 (clickhouse|default) 与 allValue ".*"
	regexExpr := `kubernetes.pod_namespace:~ $namespace AND kubernetes.pod_name:~ $pod`
	gotRegex := InterpolateGrafanaExpr(regexExpr, declared, varsMulti, 1700000000, 1700003600, 60)
	wantRegex := `kubernetes.pod_namespace:~ (clickhouse|default) AND kubernetes.pod_name:~ .*`
	if gotRegex != wantRegex {
		t.Fatalf("LogsQL :~ 正则上下文展开不符:\n got: %s\nwant: %s", gotRegex, wantRegex)
	}

	// 2. 验证 be5zidev72m80f 非 | stats 的 queryType:"instant" table 面板路由至 /select/logsql/query 且写入 res.Table，
	//    同时含 | stats 的 table 面板路由至 /select/logsql/stats_query 且同样填充 res.Table
	dashJSON := `{
		"dashboard": {
			"uid": "be5zidev72m80f",
			"title": "VictoriaLogs Explorer",
			"schemaVersion": 41,
			"templating": {
				"list": [
					{"name": "namespace", "type": "query", "multi": true, "includeAll": true, "allValue": ".*", "current": {"value": ["clickhouse", "default"]}},
					{"name": "pod", "type": "query", "multi": true, "includeAll": true, "allValue": ".*", "current": {"value": ["$__all"]}}
				]
			},
			"panels": [
				{
					"id": 25,
					"title": "Top Facets",
					"type": "table",
					"datasource": {"type": "victoriametrics-logs-datasource", "uid": "PCE552EACBA88D9CD"},
					"targets": [
						{"refId": "A", "queryType": "instant", "expr": "kubernetes.pod_namespace:in($namespace) kubernetes.pod_name:in($pod) | facets 3"}
					]
				},
				{
					"id": 27,
					"title": "Namespace Log Counts",
					"type": "table",
					"datasource": {"type": "victoriametrics-logs-datasource", "uid": "PCE552EACBA88D9CD"},
					"targets": [
						{"refId": "A", "queryType": "instant", "expr": "kubernetes.pod_namespace:in($namespace) | stats by (kubernetes.pod_namespace) count() logs"}
					]
				}
			]
		}
	}`

	cs := fake.NewSimpleClientset(
		makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30090),
		makeGrafanaNode("ms-master", "10.0.3.43", true),
	)
	resolver := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	resolver.inCluster = func() bool { return true }
	resolver.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/health":
				return grafanaJSONResponse(200, `{"database":"ok","version":"13.0.1"}`), nil
			case "/api/datasources":
				return grafanaJSONResponse(200, `[{"id":2,"uid":"PCE552EACBA88D9CD","name":"VictoriaLogs","type":"victoriametrics-logs-datasource","isDefault":true}]`), nil
			case "/api/dashboards/uid/be5zidev72m80f":
				return grafanaJSONResponse(200, dashJSON), nil
			case "/api/datasources/proxy/uid/PCE552EACBA88D9CD/select/logsql/query":
				return grafanaJSONResponse(200, "{\"field_name\":\"level\",\"field_value\":\"info\",\"hits\":\"152\"}\n{\"field_name\":\"level\",\"field_value\":\"error\",\"hits\":\"7\"}\n"), nil
			case "/api/datasources/proxy/uid/PCE552EACBA88D9CD/select/logsql/stats_query":
				if strings.Contains(req.URL.Query().Get("query"), "facets") {
					t.Fatalf("不含 | stats 的查询禁止发往 stats_query: %s", req.URL.Query().Get("query"))
				}
				return grafanaJSONResponse(200, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"logs","kubernetes.pod_namespace":"default"},"value":[1700003600,"88"]}]}}`), nil
			default:
				return grafanaJSONResponse(404, `{}`), nil
			}
		}),
	}

	qSvc := NewGrafanaQueryService(resolver)

	// Panel 25: 非 | stats 的 facets 查询 -> 走 /select/logsql/query 且映射为 res.Table
	p25, err := qSvc.QueryPanel(context.Background(), "ms", "be5zidev72m80f", 25, 1700000000, 1700003600, 60, nil)
	if err != nil || len(p25.Warnings) > 0 {
		t.Fatalf("Panel 25 查询失败: res=%+v err=%v", p25, err)
	}
	wantCols25 := []string{"field_name", "field_value", "hits"}
	if !reflect.DeepEqual(p25.Table.Columns, wantCols25) || len(p25.Table.Rows) != 2 || p25.Table.Rows[0][2] != float64(152) {
		t.Fatalf("Panel 25 NDJSON Table 映射不符: %+v", p25.Table)
	}

	// Panel 27: 含 | stats 的 table 查询 -> 走 /select/logsql/stats_query 且映射为 res.Table
	p27, err := qSvc.QueryPanel(context.Background(), "ms", "be5zidev72m80f", 27, 1700000000, 1700003600, 60, nil)
	if err != nil || len(p27.Warnings) > 0 {
		t.Fatalf("Panel 27 查询失败: res=%+v err=%v", p27, err)
	}
	wantCols27 := []string{"kubernetes.pod_namespace", "logs"}
	if !reflect.DeepEqual(p27.Table.Columns, wantCols27) || len(p27.Table.Rows) != 1 || p27.Table.Rows[0][1] != float64(88) {
		t.Fatalf("Panel 27 stats_query Table 映射不符: %+v", p27.Table)
	}
}
