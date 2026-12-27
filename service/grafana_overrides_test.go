package service

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCompileGrafanaDashboard_BarChartDefaultOrientationAndVisualProps(t *testing.T) {
	rawDash := `{
		"dashboard": {
			"uid": "visual-props",
			"title": "Visual Props",
			"schemaVersion": 39,
			"panels": [
				{
					"id": 1,
					"title": "Default BarChart",
					"type": "barchart",
					"gridPos": {"x": 0, "y": 0, "w": 12, "h": 8},
					"targets": [{"refId": "A", "expr": "up"}]
				},
				{
					"id": 2,
					"title": "Horizontal BarChart",
					"type": "barchart",
					"gridPos": {"x": 12, "y": 0, "w": 12, "h": 8},
					"options": {"orientation": "horizontal"},
					"targets": [{"refId": "A", "expr": "up"}]
				},
				{
					"id": 3,
					"title": "Stepped Right-Axis Timeseries",
					"type": "timeseries",
					"gridPos": {"x": 0, "y": 8, "w": 12, "h": 8},
					"fieldConfig": {
						"defaults": {
							"unit": "Bps",
							"custom": {
								"lineInterpolation": "stepAfter",
								"axisPlacement": "right",
								"fillOpacity": 30
							}
						},
						"overrides": [
							{
								"matcher": {"id": "byRegexp", "options": "/tx/i"},
								"properties": [
									{"id": "custom.transform", "value": "negative-Y"},
									{"id": "custom.axisPlacement", "value": "right"},
									{"id": "color", "value": {"mode": "fixed", "fixedColor": "orange"}},
									{"id": "custom.fillOpacity", "value": 25},
									{"id": "custom.drawStyle", "value": "bars"},
									{"id": "custom.lineInterpolation", "value": "smooth"}
								]
							},
							{
								"matcher": {"id": "byFrameRefID", "options": "B"},
								"properties": [
									{"id": "unit", "value": "percentunit"},
									{"id": "decimals", "value": 2}
								]
							}
						]
					},
					"targets": [{"refId": "A", "expr": "rate(rx[5m])"}, {"refId": "B", "expr": "rate(tx[5m])"}]
				},
				{
					"id": 4,
					"title": "Background Stat",
					"type": "stat",
					"gridPos": {"x": 12, "y": 8, "w": 6, "h": 4},
					"options": {"colorMode": "background"},
					"targets": [{"refId": "A", "expr": "up"}]
				}
			]
		}
	}`

	datasources := []GrafanaDatasourceInfo{
		{UID: "prom-1", Name: "Prometheus", Type: "prometheus", IsDefault: true},
	}

	dash, err := NormalizeGrafanaDashboard([]byte(rawDash), datasources, "")
	if err != nil {
		t.Fatalf("NormalizeGrafanaDashboard 失败: %v", err)
	}
	panels := dash.Sections[0].Panels
	if panels[0].Orientation != "vertical" {
		t.Fatalf("barchart 默认 orientation 应为 vertical, got %q", panels[0].Orientation)
	}
	if panels[1].Orientation != "horizontal" {
		t.Fatalf("显式 horizontal barchart orientation 应为 horizontal, got %q", panels[1].Orientation)
	}
	if len(panels[0].Overrides) != 0 || len(panels[0].Transformations) != 0 {
		t.Fatalf("无 overrides/transformations 时应返回非空切片")
	}
	rawP0, err := json.Marshal(panels[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawP0), `"overrides":null`) || strings.Contains(string(rawP0), `"transformations":null`) {
		t.Fatalf("overrides / transformations 不得序列化为 null: %s", rawP0)
	}

	p3 := panels[2]
	if p3.LineInterpolation != "stepAfter" || p3.AxisPlacement != "right" {
		t.Fatalf("lineInterpolation / axisPlacement 未透传: %q / %q", p3.LineInterpolation, p3.AxisPlacement)
	}
	if len(p3.Overrides) != 2 {
		t.Fatalf("overrides 数量 = %d, want 2", len(p3.Overrides))
	}
	if p3.Overrides[0].MatcherID != "byRegexp" || p3.Overrides[0].Transform != "negative-Y" ||
		p3.Overrides[0].Color != "orange" || p3.Overrides[0].DrawStyle != "bars" || p3.Overrides[0].LineInterpolation != "smooth" {
		t.Fatalf("override[0] 字段解析错误: %+v", p3.Overrides[0])
	}
	if p3.Overrides[1].MatcherID != "byFrameRefID" || p3.Overrides[1].MatcherOptions != "B" ||
		p3.Overrides[1].Unit != "percentunit" || p3.Overrides[1].Decimals == nil || *p3.Overrides[1].Decimals != 2 {
		t.Fatalf("override[1] 字段解析错误: %+v", p3.Overrides[1])
	}

	p4 := panels[3]
	if p4.ColorMode != "background" {
		t.Fatalf("stat colorMode 应为 background, got %q", p4.ColorMode)
	}
}

func TestGrafanaTransformations_OrganizeMergeAndFilter(t *testing.T) {
	panel := NormalizedPanel{
		Transformations: []GrafanaTransformation{
			{ID: "merge"},
			{
				ID: "organize",
				ExcludeByName: map[string]bool{
					"Time": true,
				},
				IndexByName: map[string]int{
					"pod":       0,
					"Value #B":  1,
					"Value #A":  2,
				},
				RenameByName: map[string]string{
					"Value #A": "CPU Cores",
					"Value #B": "Mem Bytes",
				},
			},
			{
				ID:           "filterFieldsByName",
				ExcludeNames: []string{"namespace"},
			},
		},
	}

	t1 := GrafanaTableData{
		Columns:      []string{"Time", "pod", "namespace", "Value #A"},
		ColumnRefIDs: []string{"", "", "", "A"},
		Rows: [][]any{
			{1700000000, "api-0", "prod", 0.25},
		},
	}
	t2 := GrafanaTableData{
		Columns:      []string{"pod", "namespace", "Value #B"},
		ColumnRefIDs: []string{"", "", "B"},
		Rows: [][]any{
			{"api-0", "prod", 1048576.0},
		},
	}

	res := &GrafanaPanelQueryResult{
		PanelID: 1,
		Kind:    "table",
		Table:   applyGrafanaTableMerge([]GrafanaTableData{t1, t2}, panel),
	}
	applyGrafanaPanelTransformations(res, panel)

	wantCols := []string{"pod", "Mem Bytes", "CPU Cores"}
	if !reflect.DeepEqual(res.Table.Columns, wantCols) {
		t.Fatalf("Columns = %v, want %v", res.Table.Columns, wantCols)
	}
	wantRefs := []string{"", "B", "A"}
	if !reflect.DeepEqual(res.Table.ColumnRefIDs, wantRefs) {
		t.Fatalf("ColumnRefIDs = %v, want %v", res.Table.ColumnRefIDs, wantRefs)
	}
	wantRow := []any{"api-0", 1048576.0, 0.25}
	if len(res.Table.Rows) != 1 || !reflect.DeepEqual(res.Table.Rows[0], wantRow) {
		t.Fatalf("Rows = %v, want [%v]", res.Table.Rows, wantRow)
	}
}

func TestGrafanaOverrides_NullDecimalsSlashNamesAndTableValueJoin(t *testing.T) {
	// 1. JSON null decimals must stay nil (not coerce to 0)
	var ov GrafanaFieldOverride
	if applyOverrideProperty(&ov, "decimals", json.RawMessage("null")) || ov.Decimals != nil {
		t.Fatalf("expected nil Decimals for JSON null, got %v", ov.Decimals)
	}

	// 2. seriesOverrides literal paths (/var/lib/docker, /api/v1/health) stay byName; /regex/i becomes byRegexp
	rp := &rawPanel{
		SeriesOverrides: []rawLegacySeriesOverride{
			{Alias: "/var/lib/docker", Color: "blue"},
			{Alias: "/api/v1/health", Color: "green"},
			{Alias: "/^cpu.*/i", Color: "red"},
		},
	}
	parsed := extractFieldOverrides(rp)
	if len(parsed) != 3 || parsed[0].MatcherID != "byName" || parsed[1].MatcherID != "byName" || parsed[2].MatcherID != "byRegexp" {
		t.Fatalf("unexpected seriesOverrides matchers: %+v", parsed)
	}

	// 3. mergeGrafanaTables joins by string key "instance", ignoring shared numeric column "Value"
	tA := GrafanaTableData{
		Columns:      []string{"instance", "Value"},
		ColumnRefIDs: []string{"", "A"},
		Rows:         [][]any{{"node-1", 10.5}},
	}
	tB := GrafanaTableData{
		Columns:      []string{"instance", "Value"},
		ColumnRefIDs: []string{"", "B"},
		Rows:         [][]any{{"node-1", 99.0}},
	}
	merged := mergeGrafanaTables([]GrafanaTableData{tA, tB})
	if len(merged.Rows) != 1 {
		t.Fatalf("expected 1 merged row joined on instance, got %d rows: %+v", len(merged.Rows), merged.Rows)
	}
}
