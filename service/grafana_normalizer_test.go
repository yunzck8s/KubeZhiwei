package service

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeGrafanaCatalog_Grafana13_52BitFolderIDAndSceneHints(t *testing.T) {
	rawSearch := `[
		{"id": 3241617147052032, "uid": "k8s-folder", "title": "Kubernetes", "type": "dash-folder", "url": "/dashboards/f/k8s-folder/kubernetes"},
		{"id": 3241617147052099, "uid": "k8s_views_global", "title": "Kubernetes / Views / Global", "type": "dash-db", "folderId": 3241617147052032, "folderUid": "k8s-folder", "folderTitle": "Kubernetes", "tags": ["k8s"]},
		{"id": 3241617147052100, "uid": "rYdddlPWk", "title": "Node Exporter Full", "type": "dash-db", "tags": ["linux", "node"]},
		{"id": 3241617147052101, "uid": "k8s_views_pods", "title": "Kubernetes / Views / Pods", "type": "dash-db", "folderUid": "k8s-folder", "folderTitle": "Kubernetes", "tags": ["k8s"]},
		{"id": 3241617147052102, "uid": "85a562078cdf77779eaa1add43ccec1e", "title": "Kubernetes / Compute Resources / Namespace (Pods)", "type": "dash-db", "tags": ["kubernetes-mixin"]}
	]`

	cat, err := NormalizeGrafanaCatalog([]byte(rawSearch), "vmks_grafana", "13.0.1", "http://10.0.3.43:30090/")
	if err != nil {
		t.Fatalf("NormalizeGrafanaCatalog 失败（不应因 52-bit ID 溢出报错）: %v", err)
	}
	if cat.ExternalURL != "http://10.0.3.43:30090" || cat.Version != "13.0.1" || cat.BackendType != "vmks_grafana" {
		t.Fatalf("目录元信息不符: %+v", cat)
	}
	if len(cat.Folders) != 2 {
		t.Fatalf("Folders 数量 = %d, want 2: %+v", len(cat.Folders), cat.Folders)
	}
	if cat.Folders[0].UID != GrafanaGeneralFolderUID || cat.Folders[0].Count != 2 {
		t.Fatalf("根文件夹 General 统计不符: %+v", cat.Folders[0])
	}
	if cat.Folders[1].UID != "k8s-folder" || cat.Folders[1].Count != 2 {
		t.Fatalf("Kubernetes 文件夹统计不符: %+v", cat.Folders[1])
	}

	wantScenes := map[string][]string{
		"k8s_views_global":                 {"cluster"},
		"rYdddlPWk":                        {"node"},
		"k8s_views_pods":                   {"pod"},
		"85a562078cdf77779eaa1add43ccec1e": {"namespace"},
	}
	for _, d := range cat.Dashboards {
		if want, ok := wantScenes[d.UID]; ok && !reflect.DeepEqual(d.SceneHints, want) {
			t.Errorf("dashboard %s sceneHints = %v, want %v", d.UID, d.SceneHints, want)
		}
	}
}

func TestNormalizeGrafanaDashboard_devtest_LegacyRowsAndSpanSchema14(t *testing.T) {
	// 脱敏自 devtest (Grafana 9.4.7) schemaVersion=14 顶层 rows[] + 12 列 span + singlestat/graph
	rawDash := `{
		"meta": {"folderTitle": "Mixin"},
		"dashboard": {
			"uid": "efa86fd1d0c121a26444b636a3f509a8",
			"title": "Kubernetes / Compute Resources / Cluster",
			"schemaVersion": 14,
			"editable": true,
			"templating": {
				"list": [
					{
						"name": "datasource",
						"type": "datasource",
						"query": "prometheus",
						"current": {"text": "default", "value": "default"}
					},
					{
						"name": "resolution",
						"type": "custom",
						"query": "1m : 60, 5m : 300",
						"current": {"text": "1m", "value": "60"}
					}
				]
			},
			"panels": [],
			"rows": [
				{
					"title": "Headlines",
					"collapse": false,
					"height": "125px",
					"panels": [
						{
							"id": 1,
							"title": "CPU Utilisation",
							"type": "singlestat",
							"span": 3,
							"datasource": "$datasource",
							"format": "percentunit",
							"valueName": "current",
							"thresholds": "0.7,0.85",
							"colors": ["green", "orange", "red"],
							"sparkline": {"show": true},
							"targets": [{"expr": "1 - avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m]))"}]
						},
						{
							"id": 2,
							"title": "CPU Trend",
							"type": "graph",
							"span": 9,
							"height": "240px",
							"datasource": "$datasource",
							"lines": true,
							"stack": true,
							"percentage": true,
							"fill": 2,
							"yaxes": [{"format": "Bps", "min": "0"}],
							"legend": {"show": true, "alignAsTable": true, "avg": true, "current": true},
							"targets": [{"refId": "A", "expr": "sum(rate(container_network_receive_bytes_total[$__rate_interval])) by (namespace)"}]
						}
					]
				}
			]
		}
	}`

	datasources := []GrafanaDatasourceInfo{
		{ID: 1, UID: "prometheus", Name: "Prometheus", Type: "prometheus", IsDefault: true},
	}

	dash, err := NormalizeGrafanaDashboard([]byte(rawDash), datasources, "http://10.0.12.101:30090")
	if err != nil {
		t.Fatalf("NormalizeGrafanaDashboard 失败: %v", err)
	}
	if dash.Editable {
		t.Fatal("NormalizedDashboard.Editable 必须固定为 false")
	}
	if dash.ExternalDashboardURL != "http://10.0.12.101:30090/d/efa86fd1d0c121a26444b636a3f509a8" {
		t.Fatalf("ExternalDashboardURL = %q", dash.ExternalDashboardURL)
	}
	if len(dash.Variables) != 2 {
		t.Fatalf("Variables 数量 = %d, want 2", len(dash.Variables))
	}
	// $datasource current="default" 应自动自愈为真实 UID "prometheus"
	if !reflect.DeepEqual(dash.Variables[0].Current, []string{"prometheus"}) {
		t.Fatalf("$datasource current 未自愈为真实 UID: %+v", dash.Variables[0])
	}
	// custom 语法 "1m : 60, 5m : 300" 应拆出键值
	if len(dash.Variables[1].Options) != 2 || dash.Variables[1].Options[0].Text != "1m" || dash.Variables[1].Options[0].Value != "60" {
		t.Fatalf("custom 变量键值解析错误: %+v", dash.Variables[1].Options)
	}

	if len(dash.Sections) != 1 || len(dash.Sections[0].Panels) != 2 {
		t.Fatalf("旧版 rows[] 应完整保留 2 个面板: %+v", dash.Sections)
	}
	p1 := dash.Sections[0].Panels[0]
	if p1.Type != "stat" || p1.RawType != "singlestat" || p1.GridPos.W != 6 {
		t.Fatalf("singlestat span=3 应换算为 w=6 且归一为 stat: %+v", p1)
	}
	if p1.Unit != "percentunit" || p1.Reducer != "lastNotNull" || !p1.Sparkline || len(p1.Thresholds) != 3 {
		t.Fatalf("singlestat 属性映射错误: %+v", p1)
	}

	p2 := dash.Sections[0].Panels[1]
	if p2.Type != "timeseries" || p2.GridPos.X != 6 || p2.GridPos.W != 18 || p2.GridPos.H != 8 {
		t.Fatalf("graph span=9 应换算为 x=6, w=18, h=8: %+v", p2.GridPos)
	}
	if p2.Unit != "Bps" || p2.StackMode != "percent" || p2.FillOpacity != 20 || p2.LegendMode != "table" {
		t.Fatalf("graph 样式属性映射错误: unit=%s stack=%s fill=%v legend=%s", p2.Unit, p2.StackMode, p2.FillOpacity, p2.LegendMode)
	}
	if p2.Min == nil || *p2.Min != 0 {
		t.Fatalf("graph yaxes[0].min=\"0\" 应解析为数值 0: %v", p2.Min)
	}
}

func TestNormalizeGrafanaDashboard_qatestAndMS_DirtyUID_Mixed_AliasAndUnsupported(t *testing.T) {
	// 同时覆盖:
	// 1. 扁平首屏面板 + 折叠 row.panels[]
	// 2. qatest 脏 UID "000000001" 自动按 prometheus 类型自愈
	// 3. ms "-- Mixed --" 逐 target 解析 + 旧别名 "victorialogs-datasource" 归一到 "victoriametrics-logs-datasource"
	// 4. ClickHouse rawSql + __expr__ + heatmap 诚实降级为 unsupported 并保留外跳 viewPanel URL
	rawDash := `{
		"dashboard": {
			"uid": "mixed-v13",
			"title": "Hybrid Observability",
			"schemaVersion": 42,
			"templating": {
				"list": [
					{
						"name": "cluster",
						"type": "constant",
						"hide": 2,
						"query": ".*"
					},
					{
						"name": "namespace",
						"type": "query",
						"multi": true,
						"includeAll": true,
						"query": {"query": "label_values(kube_pod_info{cluster=~\"$cluster\"}, namespace)", "qryType": 1},
						"current": {"text": "All", "value": "$__all"},
						"options": [{"text": "All", "value": "$__all"}, {"text": "default", "value": "default"}]
					},
					{
						"name": "filter_adhoc",
						"type": "adhoc"
					}
				]
			},
			"panels": [
				{
					"id": 10,
					"title": "Dirty UID Stat",
					"type": "stat",
					"gridPos": {"x": 0, "y": 0, "w": 8, "h": 5},
					"datasource": {"type": "prometheus", "uid": "000000001"},
					"targets": [{"refId": "A", "expr": "up{namespace=~\"$namespace\"}"}]
				},
				{
					"id": 11,
					"title": "Mixed Metrics & VictoriaLogs",
					"type": "timeseries",
					"gridPos": {"x": 8, "y": 0, "w": 16, "h": 8},
					"datasource": {"type": "datasource", "uid": "-- Mixed --"},
					"targets": [
						{"refId": "A", "datasource": {"type": "prometheus", "uid": "PB894574A363DF0AF"}, "expr": "vector(1)"},
						{"refId": "B", "datasource": {"type": "victorialogs-datasource", "uid": "stale-vl-uid"}, "expr": "* | stats count()", "queryType": "statsRange"}
					]
				},
				{
					"id": 20,
					"title": "Collapsed Advanced",
					"type": "row",
					"collapsed": true,
					"panels": [
						{
							"id": 21,
							"title": "ClickHouse SQL",
							"type": "table",
							"gridPos": {"x": 0, "y": 10, "w": 12, "h": 8},
							"datasource": {"type": "grafana-clickhouse-datasource", "uid": "clickhouse-nginx"},
							"targets": [
								{"refId": "A", "rawSql": "SELECT domain, count() FROM nginxlogs.nginx_access GROUP BY domain"},
								{"refId": "B", "datasource": {"type": "__expr__", "uid": "__expr__"}, "expr": "$A * 100"}
							]
						},
						{
							"id": 22,
							"title": "Latency Heatmap",
							"type": "heatmap",
							"gridPos": {"x": 12, "y": 10, "w": 12, "h": 8},
							"targets": [{"refId": "A", "expr": "rate(http_bucket[5m])"}]
						}
					]
				}
			]
		}
	}`

	datasources := []GrafanaDatasourceInfo{
		{UID: "P4169E866C3094E38", Name: "VictoriaMetrics", Type: "prometheus", IsDefault: true},
		{UID: "PCE552EACBA88D9CD", Name: "VictoriaLogs", Type: "victoriametrics-logs-datasource"},
		{UID: "clickhouse-nginx", Name: "ClickHouse", Type: "grafana-clickhouse-datasource"},
	}

	compiled, err := CompileGrafanaDashboard([]byte(rawDash), datasources, "http://10.0.3.43:30090")
	if err != nil {
		t.Fatalf("CompileGrafanaDashboard 失败: %v", err)
	}
	dash := compiled.Normalized

	// adhoc 变量应被过滤，保留 constant + query 共 2 个变量
	if len(dash.Variables) != 2 {
		t.Fatalf("Variables 数量 = %d, want 2: %+v", len(dash.Variables), dash.Variables)
	}
	nsVar := dash.Variables[1]
	if !reflect.DeepEqual(nsVar.Current, []string{GrafanaSelectAllSentinel}) {
		t.Fatalf("$__all 未归一为 __all__: %v", nsVar.Current)
	}
	if !reflect.DeepEqual(nsVar.DependsOn, []string{"cluster"}) {
		t.Fatalf("namespace dependsOn 拓扑提取不符: %v", nsVar.DependsOn)
	}

	// 首屏未分组区 + 折叠分组区 = 2 个 Section
	if len(dash.Sections) != 2 {
		t.Fatalf("Sections 数量 = %d, want 2", len(dash.Sections))
	}
	if dash.Sections[0].Title != "" || dash.Sections[0].Collapsed || len(dash.Sections[0].Panels) != 2 {
		t.Fatalf("首屏未分组 Section 不符: %+v", dash.Sections[0])
	}
	if dash.Sections[1].Title != "Collapsed Advanced" || !dash.Sections[1].Collapsed || len(dash.Sections[1].Panels) != 2 {
		t.Fatalf("折叠行 Section 子面板未提取: %+v", dash.Sections[1])
	}

	// 校验脏 UID 与旧别名自愈
	ds10, dsType10, ok10 := resolveClusterDatasource(compiled.Panels[10].Targets[0].Datasource, datasources, compiled.Variables, nil)
	if !ok10 || ds10.UID != "P4169E866C3094E38" || dsType10 != "prometheus" {
		t.Fatalf("脏 UID 000000001 自愈失败: uid=%q type=%q ok=%v", ds10.UID, dsType10, ok10)
	}

	ds11B, dsType11B, ok11B := resolveClusterDatasource(compiled.Panels[11].Targets[1].Datasource, datasources, compiled.Variables, nil)
	if !ok11B || ds11B.UID != "PCE552EACBA88D9CD" || dsType11B != "victoriametrics-logs-datasource" {
		t.Fatalf("旧插件别名 victorialogs-datasource 自愈失败: uid=%q type=%q ok=%v", ds11B.UID, dsType11B, ok11B)
	}

	// 校验 ClickHouse + __expr__ 与 heatmap 降级卡片及单面板原站链接
	chPanel := dash.Sections[1].Panels[0]
	if chPanel.Type != "unsupported" || !strings.Contains(chPanel.UnsupportedReason, "ClickHouse") {
		t.Fatalf("ClickHouse 面板应降级为 unsupported: %+v", chPanel)
	}
	if len(chPanel.TargetsSummary) == 0 || !strings.Contains(chPanel.TargetsSummary[0].Expr, "SELECT domain") {
		t.Fatalf("ClickHouse 降级卡片应保留 rawSql 预览: %+v", chPanel.TargetsSummary)
	}
	if chPanel.ExternalPanelURL != "http://10.0.3.43:30090/d/mixed-v13?orgId=1&viewPanel=21" {
		t.Fatalf("ExternalPanelURL 不符: %q", chPanel.ExternalPanelURL)
	}

	hmPanel := dash.Sections[1].Panels[1]
	if hmPanel.Type != "unsupported" || hmPanel.RawType != "heatmap" {
		t.Fatalf("heatmap 面板应降级为 unsupported: %+v", hmPanel)
	}
}

func TestNormalizeGrafanaDashboard_PolymorphicTargetFields(t *testing.T) {
	// 复现 devtest/efa86fd1d0c121a26444b636a3f509a8 (step: 10), qatest/rYdddlPWk (step: 240),
	// qatest/k8s_views_global (refId: false), ms/nginx-starsl (format: 0/1/2)
	rawDash := `{
		"dashboard": {
			"uid": "poly-targets",
			"title": "Polymorphic Targets",
			"schemaVersion": 39,
			"panels": [
				{
					"id": 1,
					"title": "Node CPU",
					"type": "timeseries",
					"gridPos": {"x": 0, "y": 0, "w": 12, "h": 8},
					"targets": [
						{"refId": "A", "expr": "rate(node_cpu_seconds_total[5m])", "step": 240, "format": 0},
						{"refId": false, "expr": "node_load1", "step": 10, "format": 1},
						{"expr": "up", "format": 2}
					]
				}
			]
		}
	}`
	datasources := []GrafanaDatasourceInfo{
		{UID: "prom-1", Name: "Prometheus", Type: "prometheus", IsDefault: true},
	}

	compiled, err := CompileGrafanaDashboard([]byte(rawDash), datasources, "http://10.0.12.82:30090")
	if err != nil {
		t.Fatalf("多态 target JSON 反序列化不应报错: %v", err)
	}
	cp := compiled.Panels[1]
	if len(cp.Targets) != 3 {
		t.Fatalf("expected 3 targets, got %d", len(cp.Targets))
	}
	if cp.Targets[0].Step != "240s" || cp.Targets[0].Format != "time_series" {
		t.Fatalf("target[0] step/format 归一错误: %+v", cp.Targets[0])
	}
	if cp.Targets[1].RefID != "false" || cp.Targets[1].Step != "10s" || cp.Targets[1].Format != "table" {
		t.Fatalf("target[1] bool refId / step / format 归一错误: %+v", cp.Targets[1])
	}
	if cp.Targets[2].RefID != "C" || cp.Targets[2].Format != "logs" {
		t.Fatalf("target[2] 空 refId / format 归一错误: %+v", cp.Targets[2])
	}
	if sec := parsePromDurationToSeconds("240"); sec != 240 {
		t.Fatalf("parsePromDurationToSeconds(\"240\") = %d, want 240", sec)
	}
}
