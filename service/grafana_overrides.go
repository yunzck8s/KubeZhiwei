package service

import (
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// GrafanaFieldOverride 归一化后的 fieldConfig.overrides（及旧版 seriesOverrides）
type GrafanaFieldOverride struct {
	MatcherID         string                 `json:"matcherId"`
	MatcherOptions    string                 `json:"matcherOptions"`
	Unit              string                 `json:"unit,omitempty"`
	Decimals          *int                   `json:"decimals,omitempty"`
	Min               *float64               `json:"min,omitempty"`
	Max               *float64               `json:"max,omitempty"`
	Color             string                 `json:"color,omitempty"`
	DisplayName       string                 `json:"displayName,omitempty"`
	AxisPlacement     string                 `json:"axisPlacement,omitempty"`
	Transform         string                 `json:"transform,omitempty"`
	FillOpacity       *float64               `json:"fillOpacity,omitempty"`
	DrawStyle         string                 `json:"drawStyle,omitempty"`
	LineInterpolation string                 `json:"lineInterpolation,omitempty"`
	Thresholds        []GrafanaThresholdStep `json:"thresholds,omitempty"`
	Mappings          []GrafanaValueMapping  `json:"mappings,omitempty"`
}

// GrafanaTransformation 归一化后的核心面板变换（organize / merge / filterFieldsByName）
type GrafanaTransformation struct {
	ID             string            `json:"id"`
	ExcludeByName  map[string]bool   `json:"excludeByName,omitempty"`
	IndexByName    map[string]int    `json:"indexByName,omitempty"`
	RenameByName   map[string]string `json:"renameByName,omitempty"`
	IncludeNames   []string          `json:"includeNames,omitempty"`
	ExcludeNames   []string          `json:"excludeNames,omitempty"`
	IncludePattern string            `json:"includePattern,omitempty"`
	ExcludePattern string            `json:"excludePattern,omitempty"`
}

type rawFieldOverride struct {
	Matcher struct {
		ID      string          `json:"id"`
		Options json.RawMessage `json:"options"`
	} `json:"matcher"`
	Properties []struct {
		ID    string          `json:"id"`
		Value json.RawMessage `json:"value"`
	} `json:"properties"`
}

type rawLegacySeriesOverride struct {
	Alias       string   `json:"alias"`
	Transform   string   `json:"transform"`
	YAxis       int      `json:"yaxis"`
	Color       string   `json:"color"`
	Fill        *float64 `json:"fill"`
	Bars        *bool    `json:"bars"`
	Lines       *bool    `json:"lines"`
	SteppedLine *bool    `json:"steppedLine"`
}

type rawTransformation struct {
	ID       string          `json:"id"`
	Disabled bool            `json:"disabled"`
	Options  json.RawMessage `json:"options"`
}

func extractSeriesStyleAndAxis(rp *rawPanel, rawType string) (
	stackMode string,
	fillOpacity float64,
	drawStyle string,
	lineInterpolation string,
	axisPlacement string,
) {
	stackMode = "none"
	drawStyle = "line"
	fillOpacity = 10

	custom := rp.FieldConfig.Defaults.Custom
	if ds := strings.ToLower(strings.TrimSpace(custom.DrawStyle)); ds == "bars" || ds == "points" || ds == "line" {
		drawStyle = ds
	}
	if custom.FillOpacity != nil {
		fillOpacity = clampFloat(*custom.FillOpacity, 0, 100)
	}
	lineInterpolation = normalizeLineInterpolation(custom.LineInterpolation)
	axisPlacement = normalizeAxisPlacement(custom.AxisPlacement)

	if len(custom.Stacking) > 0 && string(custom.Stacking) != "null" {
		var stObj struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(custom.Stacking, &stObj) == nil {
			switch strings.ToLower(strings.TrimSpace(stObj.Mode)) {
			case "normal":
				stackMode = "normal"
			case "percent":
				stackMode = "percent"
			}
		}
	}

	// 旧版 graph 面板样式兼容
	if strings.EqualFold(rawType, "graph") {
		if rp.Bars {
			drawStyle = "bars"
		} else if rp.Points && (rp.Lines != nil && !*rp.Lines) {
			drawStyle = "points"
		}
		if rp.Fill > 0 {
			fillOpacity = clampFloat(rp.Fill*10, 0, 100)
		} else if custom.FillOpacity == nil {
			fillOpacity = 0
		}
		if rp.SteppedLine && lineInterpolation == "" {
			lineInterpolation = "stepAfter"
		}
		if rp.Stack {
			if rp.Percentage {
				stackMode = "percent"
			} else {
				stackMode = "normal"
			}
		}
	}
	return stackMode, fillOpacity, drawStyle, lineInterpolation, axisPlacement
}

func extractColorMode(rp *rawPanel, rawType string) string {
	if len(rp.Options) > 0 && string(rp.Options) != "null" {
		var opts struct {
			ColorMode string `json:"colorMode"`
		}
		if json.Unmarshal(rp.Options, &opts) == nil {
			cm := strings.ToLower(strings.TrimSpace(opts.ColorMode))
			switch cm {
			case "value", "background", "background_solid", "none":
				return cm
			}
		}
	}
	if strings.EqualFold(rawType, "singlestat") && rp.ColorBackground {
		return "background"
	}
	return ""
}

func normalizeLineInterpolation(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "linear":
		return "linear"
	case "smooth":
		return "smooth"
	case "stepafter":
		return "stepAfter"
	case "stepbefore":
		return "stepBefore"
	default:
		return ""
	}
}

func normalizeAxisPlacement(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "left", "right", "hidden", "top", "bottom":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizeMatcherID(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "byname":
		return "byName"
	case "byregexp":
		return "byRegexp"
	case "byframerefid":
		return "byFrameRefID"
	default:
		return strings.TrimSpace(raw)
	}
}

func extractRawStringOrScalar(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var num float64
	if json.Unmarshal(raw, &num) == nil && !math.IsNaN(num) && !math.IsInf(num, 0) {
		return strconv.FormatFloat(num, 'f', -1, 64)
	}
	return ""
}

func extractFieldOverrides(rp *rawPanel) []GrafanaFieldOverride {
	out := make([]GrafanaFieldOverride, 0)
	for _, ov := range rp.FieldConfig.Overrides {
		mID := normalizeMatcherID(ov.Matcher.ID)
		if mID != "byName" && mID != "byRegexp" && mID != "byFrameRefID" {
			continue
		}
		mOpt := extractRawStringOrScalar(ov.Matcher.Options)
		if mOpt == "" {
			continue
		}
		item := GrafanaFieldOverride{
			MatcherID:      mID,
			MatcherOptions: mOpt,
		}
		hasProp := false
		for _, prop := range ov.Properties {
			if applyOverrideProperty(&item, prop.ID, prop.Value) {
				hasProp = true
			}
		}
		if hasProp {
			out = append(out, item)
		}
	}

	// 旧版 graph seriesOverrides 兼容
	for _, so := range rp.SeriesOverrides {
		alias := strings.TrimSpace(so.Alias)
		if alias == "" {
			continue
		}
		mID := "byName"
		if isGrafanaRegexLiteral(alias) {
			mID = "byRegexp"
		}
		item := GrafanaFieldOverride{
			MatcherID:      mID,
			MatcherOptions: alias,
		}
		hasProp := false
		if t := strings.TrimSpace(so.Transform); t != "" {
			item.Transform = t
			hasProp = true
		}
		if so.YAxis == 2 {
			item.AxisPlacement = "right"
			hasProp = true
		}
		if c := strings.TrimSpace(so.Color); c != "" {
			item.Color = c
			hasProp = true
		}
		if so.Fill != nil {
			v := clampFloat(*so.Fill*10, 0, 100)
			item.FillOpacity = &v
			hasProp = true
		}
		if so.Bars != nil && *so.Bars {
			item.DrawStyle = "bars"
			hasProp = true
		} else if so.Lines != nil && *so.Lines {
			item.DrawStyle = "line"
			hasProp = true
		}
		if so.SteppedLine != nil && *so.SteppedLine {
			item.LineInterpolation = "stepAfter"
			hasProp = true
		}
		if hasProp {
			out = append(out, item)
		}
	}

	return out
}

func isGrafanaRegexLiteral(s string) bool {
	if len(s) < 3 || s[0] != '/' {
		return false
	}
	lastSlash := strings.LastIndexByte(s, '/')
	if lastSlash < 2 {
		return false
	}
	var seen [128]bool
	for i := lastSlash + 1; i < len(s); i++ {
		b := s[i]
		switch b {
		case 'i', 'g', 'm', 's', 'u', 'y':
			if seen[b] {
				return false
			}
			seen[b] = true
		default:
			return false
		}
	}
	return true
}

func applyOverrideProperty(dst *GrafanaFieldOverride, propID string, rawVal json.RawMessage) bool {
	id := strings.TrimSpace(propID)
	switch id {
	case "unit":
		if s := extractRawStringOrScalar(rawVal); s != "" {
			dst.Unit = s
			return true
		}
	case "decimals":
		var d *int
		if json.Unmarshal(rawVal, &d) == nil && d != nil {
			dst.Decimals = d
			return true
		}
	case "min":
		if v := parseOptionalFloat(rawVal); v != nil {
			dst.Min = v
			return true
		}
	case "max":
		if v := parseOptionalFloat(rawVal); v != nil {
			dst.Max = v
			return true
		}
	case "displayName":
		if s := extractRawStringOrScalar(rawVal); s != "" {
			dst.DisplayName = s
			return true
		}
	case "color":
		if s := extractRawStringOrScalar(rawVal); s != "" {
			dst.Color = s
			return true
		}
		var colorObj struct {
			Mode       string `json:"mode"`
			FixedColor string `json:"fixedColor"`
		}
		if json.Unmarshal(rawVal, &colorObj) == nil {
			if c := strings.TrimSpace(colorObj.FixedColor); c != "" {
				dst.Color = c
				return true
			}
		}
	case "custom.axisPlacement":
		if ap := normalizeAxisPlacement(extractRawStringOrScalar(rawVal)); ap != "" {
			dst.AxisPlacement = ap
			return true
		}
	case "custom.transform":
		if tf := strings.TrimSpace(extractRawStringOrScalar(rawVal)); tf != "" {
			dst.Transform = tf
			return true
		}
	case "custom.fillOpacity":
		if v := parseOptionalFloat(rawVal); v != nil {
			clamped := clampFloat(*v, 0, 100)
			dst.FillOpacity = &clamped
			return true
		}
	case "custom.drawStyle":
		ds := strings.ToLower(extractRawStringOrScalar(rawVal))
		if ds == "line" || ds == "bars" || ds == "points" {
			dst.DrawStyle = ds
			return true
		}
	case "custom.lineInterpolation":
		if li := normalizeLineInterpolation(extractRawStringOrScalar(rawVal)); li != "" {
			dst.LineInterpolation = li
			return true
		}
	case "thresholds":
		var th struct {
			Steps []struct {
				Value *float64 `json:"value"`
				Color string   `json:"color"`
			} `json:"steps"`
		}
		if json.Unmarshal(rawVal, &th) == nil && len(th.Steps) > 0 {
			steps := make([]GrafanaThresholdStep, 0, len(th.Steps))
			for _, st := range th.Steps {
				var vPtr *float64
				if st.Value != nil && !math.IsNaN(*st.Value) && !math.IsInf(*st.Value, 0) {
					v := *st.Value
					vPtr = &v
				}
				steps = append(steps, GrafanaThresholdStep{
					Value: vPtr,
					Color: strings.TrimSpace(st.Color),
				})
			}
			dst.Thresholds = steps
			return true
		}
	case "mappings":
		var rawList []json.RawMessage
		if json.Unmarshal(rawVal, &rawList) == nil && len(rawList) > 0 {
			tmp := &rawPanel{}
			tmp.FieldConfig.Defaults.Mappings = rawList
			if mapped := extractValueMappings(tmp); len(mapped) > 0 {
				dst.Mappings = mapped
				return true
			}
		}
	}
	return false
}

func extractTransformations(rp *rawPanel) []GrafanaTransformation {
	out := make([]GrafanaTransformation, 0)
	for _, rt := range rp.Transformations {
		if rt.Disabled {
			continue
		}
		id := strings.TrimSpace(rt.ID)
		switch strings.ToLower(id) {
		case "organize":
			var opts struct {
				ExcludeByName map[string]bool   `json:"excludeByName"`
				IndexByName   map[string]int    `json:"indexByName"`
				RenameByName  map[string]string `json:"renameByName"`
			}
			if len(rt.Options) > 0 {
				_ = json.Unmarshal(rt.Options, &opts)
			}
			out = append(out, GrafanaTransformation{
				ID:            "organize",
				ExcludeByName: opts.ExcludeByName,
				IndexByName:   opts.IndexByName,
				RenameByName:  opts.RenameByName,
			})
		case "merge":
			out = append(out, GrafanaTransformation{ID: "merge"})
		case "filterfieldsbyname", "filterbyname":
			var opts struct {
				Include struct {
					Names   []string `json:"names"`
					Pattern string   `json:"pattern"`
				} `json:"include"`
				Exclude struct {
					Names   []string `json:"names"`
					Pattern string   `json:"pattern"`
				} `json:"exclude"`
			}
			if len(rt.Options) > 0 {
				_ = json.Unmarshal(rt.Options, &opts)
			}
			out = append(out, GrafanaTransformation{
				ID:             "filterFieldsByName",
				IncludeNames:   opts.Include.Names,
				IncludePattern: strings.TrimSpace(opts.Include.Pattern),
				ExcludeNames:   opts.Exclude.Names,
				ExcludePattern: strings.TrimSpace(opts.Exclude.Pattern),
			})
		}
	}
	return out
}

// ==================== 运行时面板变换执行（organize / merge / filterFieldsByName） ====================

func panelHasTransformation(panel NormalizedPanel, targetID string) bool {
	for _, tr := range panel.Transformations {
		if strings.EqualFold(tr.ID, targetID) {
			return true
		}
	}
	return false
}

// applyGrafanaPanelTransformations 对归一化查询结果执行核心面板变换
func applyGrafanaPanelTransformations(res *GrafanaPanelQueryResult, panel NormalizedPanel) {
	if res == nil || len(panel.Transformations) == 0 {
		return
	}
	for _, tr := range panel.Transformations {
		switch tr.ID {
		case "merge":
			if len(res.Table.Columns) == 0 && len(res.Series) > 0 {
				res.Table = seriesSliceToTableData(res.Series)
			}
		case "organize":
			if len(res.Table.Columns) > 0 {
				res.Table = applyOrganizeToTable(res.Table, tr)
			}
			if len(res.Series) > 0 {
				res.Series = applyOrganizeToSeries(res.Series, tr)
			}
		case "filterFieldsByName":
			if len(res.Table.Columns) > 0 {
				res.Table = applyFilterFieldsToTable(res.Table, tr)
			}
			if len(res.Series) > 0 {
				res.Series = applyFilterFieldsToSeries(res.Series, tr)
			}
		}
	}
}

func applyOrganizeToTable(tbl GrafanaTableData, tr GrafanaTransformation) GrafanaTableData {
	if len(tbl.Columns) == 0 {
		return tbl
	}
	refIDs := tbl.ColumnRefIDs
	type colEntry struct {
		origIdx int
		name    string
		refID   string
		order   int
	}
	kept := make([]colEntry, 0, len(tbl.Columns))
	for i, col := range tbl.Columns {
		refID := ""
		if i < len(refIDs) {
			refID = refIDs[i]
		}
		if tr.ExcludeByName[col] || (refID != "" && tr.ExcludeByName["Value #"+refID]) {
			continue
		}
		ord := 1_000_000 + i
		if idxVal, ok := tr.IndexByName[col]; ok {
			ord = idxVal
		} else if refID != "" {
			if idxVal, ok := tr.IndexByName["Value #"+refID]; ok {
				ord = idxVal
			}
		}
		kept = append(kept, colEntry{origIdx: i, name: col, refID: refID, order: ord})
	}

	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].order != kept[j].order {
			return kept[i].order < kept[j].order
		}
		return kept[i].origIdx < kept[j].origIdx
	})

	newCols := make([]string, len(kept))
	var newRefIDs []string
	if len(refIDs) > 0 {
		newRefIDs = make([]string, len(kept))
	}
	for i, ce := range kept {
		name := ce.name
		if renamed, ok := tr.RenameByName[ce.name]; ok && strings.TrimSpace(renamed) != "" {
			name = renamed
		} else if ce.refID != "" {
			if renamed, ok := tr.RenameByName["Value #"+ce.refID]; ok && strings.TrimSpace(renamed) != "" {
				name = renamed
			}
		}
		newCols[i] = name
		if newRefIDs != nil {
			newRefIDs[i] = ce.refID
		}
	}

	newRows := make([][]any, len(tbl.Rows))
	for rIdx, row := range tbl.Rows {
		cells := make([]any, len(kept))
		for cIdx, ce := range kept {
			if ce.origIdx < len(row) {
				cells[cIdx] = row[ce.origIdx]
			}
		}
		newRows[rIdx] = cells
	}
	return GrafanaTableData{
		Columns:      newCols,
		ColumnRefIDs: newRefIDs,
		Rows:         newRows,
	}
}

func applyFilterFieldsToTable(tbl GrafanaTableData, tr GrafanaTransformation) GrafanaTableData {
	if len(tbl.Columns) == 0 {
		return tbl
	}
	matcher := buildFieldNameFilter(tr)
	keptIdx := make([]int, 0, len(tbl.Columns))
	newCols := make([]string, 0, len(tbl.Columns))
	var newRefIDs []string
	if len(tbl.ColumnRefIDs) > 0 {
		newRefIDs = make([]string, 0, len(tbl.Columns))
	}
	for i, col := range tbl.Columns {
		refID := ""
		if i < len(tbl.ColumnRefIDs) {
			refID = tbl.ColumnRefIDs[i]
		}
		if matcher(col, refID) {
			keptIdx = append(keptIdx, i)
			newCols = append(newCols, col)
			if newRefIDs != nil {
				newRefIDs = append(newRefIDs, refID)
			}
		}
	}
	newRows := make([][]any, len(tbl.Rows))
	for rIdx, row := range tbl.Rows {
		cells := make([]any, len(keptIdx))
		for cIdx, origIdx := range keptIdx {
			if origIdx < len(row) {
				cells[cIdx] = row[origIdx]
			}
		}
		newRows[rIdx] = cells
	}
	return GrafanaTableData{
		Columns:      newCols,
		ColumnRefIDs: newRefIDs,
		Rows:         newRows,
	}
}

func applyOrganizeToSeries(series []GrafanaSeries, tr GrafanaTransformation) []GrafanaSeries {
	out := make([]GrafanaSeries, 0, len(series))
	for _, s := range series {
		if tr.ExcludeByName[s.Name] || (s.RefID != "" && tr.ExcludeByName[s.RefID]) {
			continue
		}
		if renamed, ok := tr.RenameByName[s.Name]; ok && strings.TrimSpace(renamed) != "" {
			s.Name = renamed
		} else if s.RefID != "" {
			if renamed, ok := tr.RenameByName[s.RefID]; ok && strings.TrimSpace(renamed) != "" {
				s.Name = renamed
			}
		}
		out = append(out, s)
	}
	return out
}

func applyFilterFieldsToSeries(series []GrafanaSeries, tr GrafanaTransformation) []GrafanaSeries {
	matcher := buildFieldNameFilter(tr)
	out := make([]GrafanaSeries, 0, len(series))
	for _, s := range series {
		if matcher(s.Name, s.RefID) {
			out = append(out, s)
		}
	}
	return out
}

func buildFieldNameFilter(tr GrafanaTransformation) func(name, refID string) bool {
	incSet := make(map[string]bool, len(tr.IncludeNames))
	for _, n := range tr.IncludeNames {
		incSet[n] = true
	}
	excSet := make(map[string]bool, len(tr.ExcludeNames))
	for _, n := range tr.ExcludeNames {
		excSet[n] = true
	}
	var incRe, excRe *regexp.Regexp
	if tr.IncludePattern != "" {
		incRe, _ = compileGrafanaRegex(tr.IncludePattern)
	}
	if tr.ExcludePattern != "" {
		excRe, _ = compileGrafanaRegex(tr.ExcludePattern)
	}
	hasInclude := len(incSet) > 0 || incRe != nil

	return func(name, refID string) bool {
		if excSet[name] || (refID != "" && excSet["Value #"+refID]) {
			return false
		}
		if excRe != nil && excRe.MatchString(name) {
			return false
		}
		if !hasInclude {
			return true
		}
		if incSet[name] || (refID != "" && incSet["Value #"+refID]) {
			return true
		}
		return incRe != nil && incRe.MatchString(name)
	}
}

func applyGrafanaTableMerge(tables []GrafanaTableData, panel NormalizedPanel) GrafanaTableData {
	if len(tables) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}
	}
	if len(tables) == 1 {
		return tables[0]
	}
	if panelHasTransformation(panel, "merge") {
		return mergeGrafanaTables(tables)
	}
	merged := tables[0]
	for _, extra := range tables[1:] {
		if len(extra.Columns) == len(merged.Columns) {
			merged.Rows = append(merged.Rows, extra.Rows...)
		}
	}
	return merged
}

func isGrafanaMergeValueColumn(tables []GrafanaTableData, col string) bool {
	for _, tbl := range tables {
		for idx, c := range tbl.Columns {
			if c != col {
				continue
			}
			if idx < len(tbl.ColumnRefIDs) && strings.TrimSpace(tbl.ColumnRefIDs[idx]) != "" {
				return true
			}
			for _, row := range tbl.Rows {
				if idx >= len(row) || row[idx] == nil {
					continue
				}
				switch row[idx].(type) {
				case float64, float32, int, int64, int32, uint, uint64, uint32, json.Number:
					return true
				}
			}
		}
	}
	return false
}

// mergeGrafanaTables 当多目标产生多张独立表格时按共同字符串键列外连接合并
func mergeGrafanaTables(tables []GrafanaTableData) GrafanaTableData {
	nonEmpty := make([]GrafanaTableData, 0, len(tables))
	for _, tbl := range tables {
		if len(tbl.Columns) > 0 {
			nonEmpty = append(nonEmpty, tbl)
		}
	}
	if len(nonEmpty) == 0 {
		return GrafanaTableData{Columns: []string{}, Rows: [][]any{}}
	}
	if len(nonEmpty) == 1 {
		return nonEmpty[0]
	}

	colIndex := make(map[string]int)
	columns := make([]string, 0)
	colRefIDs := make([]string, 0)
	for _, tbl := range nonEmpty {
		for i, col := range tbl.Columns {
			if _, exists := colIndex[col]; !exists {
				colIndex[col] = len(columns)
				columns = append(columns, col)
				ref := ""
				if i < len(tbl.ColumnRefIDs) {
					ref = tbl.ColumnRefIDs[i]
				}
				colRefIDs = append(colRefIDs, ref)
			}
		}
	}

	// 寻找所有表共有的非 Time 字符串标签列作为合并主键（排除数值指标列与带 refID 的值列）
	sharedKeys := make([]string, 0)
	for _, col := range nonEmpty[0].Columns {
		if strings.EqualFold(col, "time") || isGrafanaMergeValueColumn(nonEmpty, col) {
			continue
		}
		inAll := true
		for _, tbl := range nonEmpty[1:] {
			found := false
			for _, oc := range tbl.Columns {
				if oc == col {
					found = true
					break
				}
			}
			if !found {
				inAll = false
				break
			}
		}
		if inAll {
			sharedKeys = append(sharedKeys, col)
		}
	}

	if len(sharedKeys) == 0 {
		rows := make([][]any, 0)
		for _, tbl := range nonEmpty {
			for _, r := range tbl.Rows {
				row := make([]any, len(columns))
				for cIdx, col := range tbl.Columns {
					if cIdx < len(r) {
						row[colIndex[col]] = r[cIdx]
					}
				}
				rows = append(rows, row)
			}
		}
		return GrafanaTableData{Columns: columns, ColumnRefIDs: colRefIDs, Rows: rows}
	}

	rowMap := make(map[string][]any)
	rowOrder := make([]string, 0)
	for _, tbl := range nonEmpty {
		keyPos := make([]int, len(sharedKeys))
		for kIdx, sk := range sharedKeys {
			keyPos[kIdx] = -1
			for cIdx, c := range tbl.Columns {
				if c == sk {
					keyPos[kIdx] = cIdx
					break
				}
			}
		}
		for _, r := range tbl.Rows {
			var kb strings.Builder
			for _, kp := range keyPos {
				if kp >= 0 && kp < len(r) && r[kp] != nil {
					kb.WriteString(strings.TrimSpace(toStringAny(r[kp])))
				}
				kb.WriteByte('\x00')
			}
			rk := kb.String()
			merged, exists := rowMap[rk]
			if !exists {
				merged = make([]any, len(columns))
				rowMap[rk] = merged
				rowOrder = append(rowOrder, rk)
			}
			for cIdx, col := range tbl.Columns {
				if cIdx < len(r) && r[cIdx] != nil {
					merged[colIndex[col]] = r[cIdx]
				}
			}
		}
	}

	rows := make([][]any, 0, len(rowOrder))
	for _, rk := range rowOrder {
		rows = append(rows, rowMap[rk])
	}
	return GrafanaTableData{Columns: columns, ColumnRefIDs: colRefIDs, Rows: rows}
}

func toStringAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}
