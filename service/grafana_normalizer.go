package service

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// GrafanaGeneralFolderUID 根文件夹统一哨兵 UID
	GrafanaGeneralFolderUID = "__general__"
	// GrafanaGeneralFolderTitle 根文件夹统一显示标题
	GrafanaGeneralFolderTitle = "General"
	// GrafanaSelectAllSentinel 多选/全选变量统一哨兵值
	GrafanaSelectAllSentinel = "__all__"
)

// GrafanaStatus GET /api/k8s/grafana/status 响应载荷
type GrafanaStatus struct {
	Connected      bool                       `json:"connected"`
	BackendType    string                     `json:"backendType"`
	Version        string                     `json:"version"`
	Service        string                     `json:"service"`
	Detection      string                     `json:"detection"`
	ExternalURL    string                     `json:"externalUrl"`
	DashboardCount int                        `json:"dashboardCount"`
	Datasources    []GrafanaDatasourceSummary `json:"datasources"`
	Error          string                     `json:"error"`
}

// GrafanaFolderItem 目录文件夹项
type GrafanaFolderItem struct {
	UID   string `json:"uid"`
	Title string `json:"title"`
	Count int    `json:"count"`
}

// GrafanaDashboardSummary 大盘目录摘要项
type GrafanaDashboardSummary struct {
	UID         string   `json:"uid"`
	Title       string   `json:"title"`
	FolderUID   string   `json:"folderUid"`
	FolderTitle string   `json:"folderTitle"`
	Tags        []string `json:"tags"`
	URL         string   `json:"url"`
	SceneHints  []string `json:"sceneHints"`
}

// GrafanaCatalog GET /api/k8s/grafana/dashboards 响应载荷
type GrafanaCatalog struct {
	ExternalURL string                    `json:"externalUrl"`
	Version     string                    `json:"version"`
	BackendType string                    `json:"backendType"`
	Folders     []GrafanaFolderItem       `json:"folders"`
	Dashboards  []GrafanaDashboardSummary `json:"dashboards"`
}

// GrafanaVarOption 模板变量候选项
type GrafanaVarOption struct {
	Text  string `json:"text"`
	Value string `json:"value"`
}

// NormalizedVariable 归一化后的模板变量定义
type NormalizedVariable struct {
	Name       string             `json:"name"`
	Label      string             `json:"label"`
	Type       string             `json:"type"`
	Hide       int                `json:"hide"`
	Multi      bool               `json:"multi"`
	IncludeAll bool               `json:"includeAll"`
	AllValue   string             `json:"allValue"`
	Current    []string           `json:"current"`
	Options    []GrafanaVarOption `json:"options"`
	DependsOn  []string           `json:"dependsOn"`
}

// NormalizedGridPos 标准 24 列网格坐标
type NormalizedGridPos struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// GrafanaThresholdStep 归一化阈值阶梯（Base 阶梯 Value 为 nil）
type GrafanaThresholdStep struct {
	Value *float64 `json:"value"`
	Color string   `json:"color"`
}

// GrafanaValueMapping 归一化值映射项
type GrafanaValueMapping struct {
	Type  string `json:"type"`
	Match string `json:"match"`
	Text  string `json:"text"`
	Color string `json:"color"`
}

// GrafanaTargetSummary 面向前端展示（含降级卡片 SQL/PromQL 预览）的查询摘要
type GrafanaTargetSummary struct {
	RefID          string `json:"refId"`
	Expr           string `json:"expr"`
	DatasourceType string `json:"datasourceType"`
}

// NormalizedPanel 跨版本（schemaVersion 13 ~ 42）归一化后的面板模型
type NormalizedPanel struct {
	ID                int64                  `json:"id"`
	Title             string                 `json:"title"`
	Description       string                 `json:"description"`
	Type              string                 `json:"type"`
	RawType           string                 `json:"rawType"`
	GridPos           NormalizedGridPos      `json:"gridPos"`
	Unit              string                 `json:"unit"`
	Decimals          *int                   `json:"decimals"`
	Min               *float64               `json:"min"`
	Max               *float64               `json:"max"`
	StackMode         string                  `json:"stackMode"`
	FillOpacity       float64                 `json:"fillOpacity"`
	DrawStyle         string                  `json:"drawStyle"`
	LineInterpolation string                  `json:"lineInterpolation"`
	AxisPlacement     string                  `json:"axisPlacement"`
	LegendMode        string                  `json:"legendMode"`
	LegendCalcs       []string                `json:"legendCalcs"`
	Reducer           string                  `json:"reducer"`
	Sparkline         bool                    `json:"sparkline"`
	ColorMode         string                  `json:"colorMode"`
	Orientation       string                  `json:"orientation"`
	TextMode          string                  `json:"textMode"`
	TextContent       string                  `json:"textContent"`
	Thresholds        []GrafanaThresholdStep  `json:"thresholds"`
	Mappings          []GrafanaValueMapping   `json:"mappings"`
	Overrides         []GrafanaFieldOverride  `json:"overrides"`
	Transformations   []GrafanaTransformation `json:"transformations"`
	TargetsSummary    []GrafanaTargetSummary  `json:"targetsSummary"`
	UnsupportedReason string                 `json:"unsupportedReason"`
	ExternalPanelURL  string                 `json:"externalPanelUrl"`
}

// NormalizedSection 面板分组区（Title 为空串表示首屏未分组面板区）
type NormalizedSection struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Collapsed bool              `json:"collapsed"`
	Panels    []NormalizedPanel `json:"panels"`
}

// NormalizedDashboard GET /api/k8s/grafana/dashboard 响应载荷
type NormalizedDashboard struct {
	UID                  string               `json:"uid"`
	Title                string               `json:"title"`
	Description          string               `json:"description"`
	Tags                 []string             `json:"tags"`
	FolderTitle          string               `json:"folderTitle"`
	SchemaVersion        int                  `json:"schemaVersion"`
	Timezone             string               `json:"timezone"`
	Editable             bool                 `json:"editable"`
	ExternalDashboardURL string               `json:"externalDashboardUrl"`
	Variables            []NormalizedVariable `json:"variables"`
	Sections             []NormalizedSection  `json:"sections"`
}

// ==================== 内部查询执行计划结构（不对外暴露 JSON） ====================

type grafanaDatasourceRef struct {
	Type   string
	UID    string
	RawVar string // 若引用了 $datasource 等变量名则记录变量名
	Mixed  bool
	IsExpr bool
}

type compiledVariable struct {
	Normalized NormalizedVariable
	RawQuery   string
	QryType    int
	Metric     string
	LabelName  string
	Stream     string
	Field      string
	Regex      string
	Sort       int
	Datasource grafanaDatasourceRef
}

type compiledTarget struct {
	RefID          string
	Hide           bool
	Expr           string
	RawSQL         string
	LegendFormat   string
	Format         string // "time_series" | "table" | "heatmap" | ""
	Instant        bool
	Range          bool
	InstantSet     bool
	QueryType      string // VictoriaLogs: "statsRange" | "stats" | "instant" | ""; Loki: "range" | "instant"
	MaxLines       int
	Step           string
	Datasource     grafanaDatasourceRef
	ResolvedDSType string
}

type compiledPanel struct {
	Normalized       NormalizedPanel
	StatTextFromName bool
	Targets          []compiledTarget
}

type compiledDashboard struct {
	Normalized NormalizedDashboard
	Variables  map[string]compiledVariable
	VarOrder   []string
	Panels     map[int64]compiledPanel
}

// ==================== /api/search 目录解析（兼容 Grafana 13 52-bit ID） ====================

type grafanaSearchItemRaw struct {
	ID          int64    `json:"id"`
	UID         string   `json:"uid"`
	Title       string   `json:"title"`
	URI         string   `json:"uri"`
	URL         string   `json:"url"`
	Type        string   `json:"type"` // "dash-folder" | "dash-db"
	Tags        []string `json:"tags"`
	FolderID    int64    `json:"folderId"`
	FolderUID   string   `json:"folderUid"`
	FolderTitle string   `json:"folderTitle"`
	FolderURL   string   `json:"folderUrl"`
}

// NormalizeGrafanaCatalog 将 Grafana /api/search 原始列表归一化为目录结构（ID 全程 int64 防溢出）
func NormalizeGrafanaCatalog(
	rawItems []byte,
	backendType string,
	version string,
	externalURL string,
) (*GrafanaCatalog, error) {
	var items []grafanaSearchItemRaw
	if len(rawItems) > 0 {
		if err := json.Unmarshal(rawItems, &items); err != nil {
			return nil, fmt.Errorf("解析 Grafana /api/search 响应失败: %w", err)
		}
	}

	folderByID := make(map[int64]GrafanaFolderItem)
	folderByUID := make(map[string]*GrafanaFolderItem)
	folderOrder := make([]string, 0)

	registerFolder := func(uid, title string) *GrafanaFolderItem {
		if uid == "" {
			uid = GrafanaGeneralFolderUID
		}
		if title == "" {
			title = GrafanaGeneralFolderTitle
		}
		if existing, ok := folderByUID[uid]; ok {
			if existing.Title == "" && title != "" {
				existing.Title = title
			}
			return existing
		}
		f := &GrafanaFolderItem{UID: uid, Title: title, Count: 0}
		folderByUID[uid] = f
		folderOrder = append(folderOrder, uid)
		return f
	}

	for _, it := range items {
		if it.Type != "dash-folder" {
			continue
		}
		uid := strings.TrimSpace(it.UID)
		title := strings.TrimSpace(it.Title)
		if uid == "" {
			uid = extractFolderUIDFromURL(it.URL)
		}
		if uid == "" && title != "" {
			uid = "folder-" + sanitizeSlug(title)
		}
		if uid == "" {
			continue
		}
		f := registerFolder(uid, title)
		if it.ID != 0 {
			folderByID[it.ID] = *f
		}
	}

	dashboards := make([]GrafanaDashboardSummary, 0, len(items))
	for _, it := range items {
		if it.Type != "" && it.Type != "dash-db" {
			continue
		}
		uid := strings.TrimSpace(it.UID)
		if uid == "" {
			continue
		}
		title := strings.TrimSpace(it.Title)
		fUID := strings.TrimSpace(it.FolderUID)
		fTitle := strings.TrimSpace(it.FolderTitle)

		if fUID == "" && it.FolderID != 0 {
			if known, ok := folderByID[it.FolderID]; ok {
				fUID = known.UID
				if fTitle == "" {
					fTitle = known.Title
				}
			}
		}
		if fUID == "" && it.FolderURL != "" {
			fUID = extractFolderUIDFromURL(it.FolderURL)
		}
		if fUID == "" {
			if fTitle == "" || strings.EqualFold(fTitle, GrafanaGeneralFolderTitle) {
				fUID = GrafanaGeneralFolderUID
				fTitle = GrafanaGeneralFolderTitle
			} else {
				fUID = "folder-" + sanitizeSlug(fTitle)
			}
		}
		if fTitle == "" {
			if known, ok := folderByUID[fUID]; ok && known.Title != "" {
				fTitle = known.Title
			} else {
				fTitle = GrafanaGeneralFolderTitle
			}
		}

		f := registerFolder(fUID, fTitle)
		f.Count++

		tags := make([]string, 0, len(it.Tags))
		for _, tag := range it.Tags {
			if t := strings.TrimSpace(tag); t != "" {
				tags = append(tags, t)
			}
		}

		dashURL := strings.TrimSpace(it.URL)
		if dashURL == "" {
			dashURL = "/d/" + url.PathEscape(uid)
		}

		dashboards = append(dashboards, GrafanaDashboardSummary{
			UID:         uid,
			Title:       title,
			FolderUID:   f.UID,
			FolderTitle: f.Title,
			Tags:        tags,
			URL:         dashURL,
			SceneHints:  computeDashboardSceneHints(uid, title, tags),
		})
	}

	// 将 General 置于首位（若存在），其余文件夹按标题排序
	folders := make([]GrafanaFolderItem, 0, len(folderOrder))
	if gen, ok := folderByUID[GrafanaGeneralFolderUID]; ok && gen.Count > 0 {
		folders = append(folders, *gen)
	}
	otherFolders := make([]GrafanaFolderItem, 0, len(folderOrder))
	for _, uid := range folderOrder {
		if uid == GrafanaGeneralFolderUID {
			continue
		}
		if f, ok := folderByUID[uid]; ok && f.Count > 0 {
			otherFolders = append(otherFolders, *f)
		}
	}
	sort.Slice(otherFolders, func(i, j int) bool {
		return strings.ToLower(otherFolders[i].Title) < strings.ToLower(otherFolders[j].Title)
	})
	folders = append(folders, otherFolders...)

	return &GrafanaCatalog{
		ExternalURL: strings.TrimRight(strings.TrimSpace(externalURL), "/"),
		Version:     version,
		BackendType: backendType,
		Folders:     folders,
		Dashboards:  dashboards,
	}, nil
}

func extractFolderUIDFromURL(rawURL string) string {
	// 典型格式: /dashboards/f/<uid>/<slug>
	parts := strings.Split(strings.Trim(rawURL, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "f" && parts[i+1] != "" {
			return parts[i+1]
		}
	}
	return ""
}

func sanitizeSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "custom"
	}
	return res
}

func computeDashboardSceneHints(uid, title string, tags []string) []string {
	hints := make([]string, 0, 2)
	addHint := func(h string) {
		for _, existing := range hints {
			if existing == h {
				return
			}
		}
		hints = append(hints, h)
	}

	u := strings.TrimSpace(uid)
	tl := strings.ToLower(strings.TrimSpace(title))

	// 1. 精确已知核心大盘 UID（覆盖 devtest / qatest / ms 三集群）
	switch u {
	case "k8s_views_global", "efa86fd1d0c121a26444b636a3f509a8":
		addHint("cluster")
	case "rYdddlPWk", "AYA42jeNk", "k8s_views_nodes":
		addHint("node")
	case "k8s_views_pods", "6581e46e4e5c7ba40a07646395ef7b23", "app-monitoring-generic-v1":
		addHint("pod")
	case "k8s_views_ns", "85a562078cdf77779eaa1add43ccec1e":
		addHint("namespace")
	}

	// 2. 标题启发式补充
	if strings.Contains(tl, "views / global") ||
		strings.Contains(tl, "compute resources / cluster") ||
		(strings.Contains(tl, "kubernetes") && strings.HasSuffix(tl, "/ cluster") && !strings.Contains(tl, "multi-cluster")) {
		addHint("cluster")
	}
	if strings.Contains(tl, "node exporter") ||
		strings.Contains(tl, "views / nodes") ||
		strings.Contains(tl, "compute resources / node") {
		addHint("node")
	}
	if strings.Contains(tl, "views / namespaces") ||
		strings.Contains(tl, "compute resources / namespace") {
		addHint("namespace")
	} else if strings.Contains(tl, "views / pods") ||
		strings.HasSuffix(tl, "compute resources / pod") {
		addHint("pod")
	}

	_ = tags
	return hints
}

// ==================== Dashboard JSON 跨版本归一化（schemaVersion 13 ~ 42） ====================

type rawDashboardEnvelope struct {
	Meta struct {
		FolderTitle string `json:"folderTitle"`
		FolderUID   string `json:"folderUid"`
		URL         string `json:"url"`
	} `json:"meta"`
	Dashboard json.RawMessage `json:"dashboard"`
}

type rawDashboardDoc struct {
	ID            int64           `json:"id"`
	UID           string          `json:"uid"`
	Title         string          `json:"title"`
	Description   string          `json:"description"`
	Tags          []string        `json:"tags"`
	SchemaVersion int             `json:"schemaVersion"`
	Timezone      string          `json:"timezone"`
	Templating    rawTemplating   `json:"templating"`
	Panels        []rawPanel      `json:"panels"`
	Rows          []rawLegacyRow  `json:"rows"`
}

type rawTemplating struct {
	List []rawTemplateVar `json:"list"`
}

type rawTemplateVar struct {
	Name       string            `json:"name"`
	Label      string            `json:"label"`
	Type       string            `json:"type"`
	Hide       int               `json:"hide"`
	Multi      bool              `json:"multi"`
	IncludeAll bool              `json:"includeAll"`
	AllValue   string            `json:"allValue"`
	Query      json.RawMessage   `json:"query"`
	Datasource json.RawMessage   `json:"datasource"`
	Regex      string            `json:"regex"`
	Sort       int               `json:"sort"`
	Current    json.RawMessage   `json:"current"`
	Options    []rawVarOption    `json:"options"`
	Definition string            `json:"definition"`
}

type rawVarOption struct {
	Text     json.RawMessage `json:"text"`
	Value    json.RawMessage `json:"value"`
	Selected bool            `json:"selected"`
}

type rawLegacyRow struct {
	Title     string          `json:"title"`
	Collapse  bool            `json:"collapse"`
	ShowTitle *bool           `json:"showTitle"`
	Height    json.RawMessage `json:"height"`
	Panels    []rawPanel      `json:"panels"`
}

type rawGridPos struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type rawPanel struct {
	ID          int64           `json:"id"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Type        string          `json:"type"`
	Collapsed   bool            `json:"collapsed"`
	GridPos     *rawGridPos     `json:"gridPos"`
	Span        float64         `json:"span"`
	Height      json.RawMessage `json:"height"`
	Datasource  json.RawMessage `json:"datasource"`
	Targets     []rawTarget     `json:"targets"`
	Panels      []rawPanel      `json:"panels"`

	// 新版属性 (Grafana 8 ~ 13)
	FieldConfig     rawFieldConfig      `json:"fieldConfig"`
	Options         json.RawMessage     `json:"options"`
	Transformations []rawTransformation `json:"transformations"`

	// 旧版 graph / singlestat / text 属性 (schemaVersion 13 ~ 26)
	Format          string                    `json:"format"`
	Decimals        *int                      `json:"decimals"`
	Yaxes           []rawLegacyYAxis          `json:"yaxes"`
	Lines           *bool                     `json:"lines"`
	Bars            bool                      `json:"bars"`
	Points          bool                      `json:"points"`
	Stack           bool                      `json:"stack"`
	Percentage      bool                      `json:"percentage"`
	SteppedLine     bool                      `json:"steppedLine"`
	Fill            float64                   `json:"fill"`
	FillGradient    float64                   `json:"fillGradient"`
	SeriesOverrides []rawLegacySeriesOverride `json:"seriesOverrides"`
	Legend          json.RawMessage           `json:"legend"`
	ValueName       string                    `json:"valueName"`
	ColorBackground bool                      `json:"colorBackground"`
	Sparkline   struct {
		Show bool `json:"show"`
	} `json:"sparkline"`
	Gauge struct {
		Show     bool            `json:"show"`
		MinValue json.RawMessage `json:"minValue"`
		MaxValue json.RawMessage `json:"maxValue"`
	} `json:"gauge"`
	Thresholds json.RawMessage `json:"thresholds"`
	Colors     []string        `json:"colors"`
	ValueMaps  []struct {
		Value string `json:"value"`
		Text  string `json:"text"`
	} `json:"valueMaps"`
	RangeMaps []struct {
		From string `json:"from"`
		To   string `json:"to"`
		Text string `json:"text"`
	} `json:"rangeMaps"`
	Content string `json:"content"`
	Mode    string `json:"mode"`
}

type rawLegacyYAxis struct {
	Format   string          `json:"format"`
	Decimals *int            `json:"decimals"`
	Min      json.RawMessage `json:"min"`
	Max      json.RawMessage `json:"max"`
}

type rawFieldConfig struct {
	Defaults struct {
		Unit       string          `json:"unit"`
		Decimals   *int            `json:"decimals"`
		Min        json.RawMessage `json:"min"`
		Max        json.RawMessage `json:"max"`
		Thresholds struct {
			Mode  string `json:"mode"`
			Steps []struct {
				Value *float64 `json:"value"`
				Color string   `json:"color"`
			} `json:"steps"`
		} `json:"thresholds"`
		Mappings []json.RawMessage `json:"mappings"`
		Custom   struct {
			DrawStyle         string          `json:"drawStyle"`
			FillOpacity       *float64        `json:"fillOpacity"`
			Stacking          json.RawMessage `json:"stacking"`
			AxisPlacement     string          `json:"axisPlacement"`
			LineInterpolation string          `json:"lineInterpolation"`
		} `json:"custom"`
	} `json:"defaults"`
	Overrides []rawFieldOverride `json:"overrides"`
}

type rawTarget struct {
	RefID        json.RawMessage `json:"refId"`
	Hide         bool            `json:"hide"`
	Datasource   json.RawMessage `json:"datasource"`
	Expr         string          `json:"expr"`
	Query        string          `json:"query"`
	RawSQL       string          `json:"rawSql"`
	LegendFormat string          `json:"legendFormat"`
	Format       json.RawMessage `json:"format"`
	Instant      *bool           `json:"instant"`
	Range        *bool           `json:"range"`
	QueryType    string          `json:"queryType"`
	MaxLines     int             `json:"maxLines"`
	Step         json.RawMessage `json:"step"`
}

// CompileGrafanaDashboard 将 Grafana /api/dashboards/uid/:uid 响应（或裸 dashboard JSON）编译为归一化看板及可执行计划
func CompileGrafanaDashboard(
	rawJSON []byte,
	datasources []GrafanaDatasourceInfo,
	externalBaseURL string,
) (*compiledDashboard, error) {
	var env rawDashboardEnvelope
	var dashBytes []byte
	folderTitle := GrafanaGeneralFolderTitle

	if err := json.Unmarshal(rawJSON, &env); err == nil && len(env.Dashboard) > 0 && string(env.Dashboard) != "null" {
		dashBytes = env.Dashboard
		if ft := strings.TrimSpace(env.Meta.FolderTitle); ft != "" {
			folderTitle = ft
		}
	} else {
		dashBytes = rawJSON
	}

	var doc rawDashboardDoc
	if err := json.Unmarshal(dashBytes, &doc); err != nil {
		return nil, fmt.Errorf("解析 Grafana Dashboard JSON 失败: %w", err)
	}

	uid := strings.TrimSpace(doc.UID)
	extBase := strings.TrimRight(strings.TrimSpace(externalBaseURL), "/")
	externalDashURL := ""
	if extBase != "" && uid != "" {
		externalDashURL = fmt.Sprintf("%s/d/%s", extBase, url.PathEscape(uid))
	}

	// 1. 归一化模板变量（保留 datasource 变量映射表供面板推断类型）
	normVars, varMap, varOrder := compileTemplateVariables(doc.Templating.List, datasources)

	// 2. 归一化布局与全部面板（兼容顶层 rows[]、展开 row 与折叠 row.panels[]）
	seenPanelIDs := make(map[int64]bool)
	var syntheticSeq int64 = 100000
	allocPanelID := func(rawID int64) int64 {
		if rawID > 0 && !seenPanelIDs[rawID] {
			seenPanelIDs[rawID] = true
			return rawID
		}
		syntheticSeq++
		for seenPanelIDs[syntheticSeq] {
			syntheticSeq++
		}
		seenPanelIDs[syntheticSeq] = true
		return syntheticSeq
	}

	panelMap := make(map[int64]compiledPanel)
	sections := make([]NormalizedSection, 0)

	if len(doc.Panels) == 0 && len(doc.Rows) > 0 {
		// 旧版 schemaVersion <= 16: dashboard.rows[].panels[]
		cursorY := 0
		for rIdx, row := range doc.Rows {
			secTitle := strings.TrimSpace(row.Title)
			if row.ShowTitle != nil && !*row.ShowTitle {
				secTitle = ""
			}
			collapsed := row.Collapse && secTitle != ""
			secPanels := make([]NormalizedPanel, 0, len(row.Panels))

			cursorX := 0
			rowMaxH := 0
			rowDefaultPx := parsePixelHeight(row.Height, 250)

			for pIdx := range row.Panels {
				rp := &row.Panels[pIdx]
				if strings.EqualFold(rp.Type, "row") {
					continue
				}
				gp := normalizeLegacyGridPos(rp, rowDefaultPx, &cursorX, &cursorY, &rowMaxH)
				cp := compileSinglePanel(rp, gp, uid, extBase, datasources, varMap, allocPanelID)
				panelMap[cp.Normalized.ID] = cp
				secPanels = append(secPanels, cp.Normalized)
			}
			if rowMaxH > 0 {
				cursorY += rowMaxH
			}
			if len(secPanels) > 0 || secTitle != "" {
				sections = append(sections, NormalizedSection{
					ID:        fmt.Sprintf("sec-%d", rIdx),
					Title:     secTitle,
					Collapsed: collapsed,
					Panels:    secPanels,
				})
			}
		}
	} else {
		// 新版扁平 panels[] 穿插 type="row"（展开态）及 row.panels[]（折叠态）
		secIdx := 0
		var currentSec *NormalizedSection
		flushCurrent := func() {
			if currentSec != nil && (len(currentSec.Panels) > 0 || currentSec.Title != "") {
				sections = append(sections, *currentSec)
			}
			currentSec = nil
		}

		for pIdx := range doc.Panels {
			rp := &doc.Panels[pIdx]
			if strings.EqualFold(rp.Type, "row") {
				flushCurrent()
				sec := NormalizedSection{
					ID:        fmt.Sprintf("sec-%d", secIdx),
					Title:     strings.TrimSpace(rp.Title),
					Collapsed: rp.Collapsed,
					Panels:    make([]NormalizedPanel, 0, len(rp.Panels)),
				}
				secIdx++

				// 折叠 row 内嵌子面板（也可能出现在部分导出看板的展开 row 中）
				nestedCursorX := 0
				nestedCursorY := 0
				nestedMaxH := 0
				for cIdx := range rp.Panels {
					child := &rp.Panels[cIdx]
					if strings.EqualFold(child.Type, "row") {
						continue
					}
					gp := normalizeModernGridPos(child, &nestedCursorX, &nestedCursorY, &nestedMaxH)
					cp := compileSinglePanel(child, gp, uid, extBase, datasources, varMap, allocPanelID)
					panelMap[cp.Normalized.ID] = cp
					sec.Panels = append(sec.Panels, cp.Normalized)
				}
				currentSec = &sec
				continue
			}

			if currentSec == nil {
				currentSec = &NormalizedSection{
					ID:        fmt.Sprintf("sec-%d", secIdx),
					Title:     "",
					Collapsed: false,
					Panels:    make([]NormalizedPanel, 0),
				}
				secIdx++
			}
			dummyX, dummyY, dummyH := 0, 0, 0
			gp := normalizeModernGridPos(rp, &dummyX, &dummyY, &dummyH)
			cp := compileSinglePanel(rp, gp, uid, extBase, datasources, varMap, allocPanelID)
			panelMap[cp.Normalized.ID] = cp
			currentSec.Panels = append(currentSec.Panels, cp.Normalized)
		}
		flushCurrent()
	}

	tags := make([]string, 0, len(doc.Tags))
	for _, t := range doc.Tags {
		if clean := strings.TrimSpace(t); clean != "" {
			tags = append(tags, clean)
		}
	}

	tz := strings.TrimSpace(doc.Timezone)
	if tz == "" {
		tz = "browser"
	}

	normDash := NormalizedDashboard{
		UID:                  uid,
		Title:                strings.TrimSpace(doc.Title),
		Description:          strings.TrimSpace(doc.Description),
		Tags:                 tags,
		FolderTitle:          folderTitle,
		SchemaVersion:        doc.SchemaVersion,
		Timezone:             tz,
		Editable:             false,
		ExternalDashboardURL: externalDashURL,
		Variables:            normVars,
		Sections:             sections,
	}

	return &compiledDashboard{
		Normalized: normDash,
		Variables:  varMap,
		VarOrder:   varOrder,
		Panels:     panelMap,
	}, nil
}

// NormalizeGrafanaDashboard 纯函数包装：仅返回对外公开的 NormalizedDashboard
func NormalizeGrafanaDashboard(
	rawJSON []byte,
	datasources []GrafanaDatasourceInfo,
	externalBaseURL string,
) (*NormalizedDashboard, error) {
	compiled, err := CompileGrafanaDashboard(rawJSON, datasources, externalBaseURL)
	if err != nil {
		return nil, err
	}
	return &compiled.Normalized, nil
}

// ==================== 坐标与栅格换算 ====================

func normalizeLegacyGridPos(
	rp *rawPanel,
	rowDefaultPx int,
	cursorX *int,
	cursorY *int,
	rowMaxH *int,
) NormalizedGridPos {
	if rp.GridPos != nil && rp.GridPos.W > 0 {
		dummyX, dummyY, dummyH := 0, 0, 0
		return normalizeModernGridPos(rp, &dummyX, &dummyY, &dummyH)
	}
	span := rp.Span
	if span <= 0 {
		span = 12
	}
	if span > 12 {
		span = 12
	}
	w := int(math.Round(span * 2))
	if w < 1 {
		w = 1
	}
	if w > 24 {
		w = 24
	}

	defaultPx := rowDefaultPx
	if strings.EqualFold(rp.Type, "singlestat") || strings.EqualFold(rp.Type, "stat") {
		if defaultPx > 150 {
			defaultPx = 120
		}
	}
	px := parsePixelHeight(rp.Height, defaultPx)
	h := int(math.Round(float64(px) / 30.0))
	if h < 4 {
		h = 4
	}
	if h > 36 {
		h = 36
	}

	if *cursorX+w > 24 {
		*cursorX = 0
		if *rowMaxH > 0 {
			*cursorY += *rowMaxH
			*rowMaxH = 0
		}
	}
	gp := NormalizedGridPos{
		X: *cursorX,
		Y: *cursorY,
		W: w,
		H: h,
	}
	*cursorX += w
	if h > *rowMaxH {
		*rowMaxH = h
	}
	return gp
}

func normalizeModernGridPos(rp *rawPanel, cursorX, cursorY, rowMaxH *int) NormalizedGridPos {
	if rp.GridPos != nil && rp.GridPos.W > 0 {
		w := clampInt(int(math.Round(rp.GridPos.W)), 1, 24)
		h := clampInt(int(math.Round(rp.GridPos.H)), 3, 48)
		x := clampInt(int(math.Round(rp.GridPos.X)), 0, 24-w)
		y := int(math.Round(rp.GridPos.Y))
		if y < 0 {
			y = 0
		}
		return NormalizedGridPos{X: x, Y: y, W: w, H: h}
	}
	return normalizeLegacyGridPos(rp, 240, cursorX, cursorY, rowMaxH)
}

func parsePixelHeight(raw json.RawMessage, fallback int) int {
	if len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil && num > 0 {
		return int(math.Round(num))
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(s), "px"))
		if f, pErr := strconv.ParseFloat(s, 64); pErr == nil && f > 0 {
			return int(math.Round(f))
		}
	}
	return fallback
}

// ==================== 数据源异构引用与脏 UID 自愈 ====================

func normalizeDatasourcePluginType(rawType string) string {
	t := strings.ToLower(strings.TrimSpace(rawType))
	switch t {
	case "victorialogs-datasource", "victoriametrics-logs-datasource":
		return "victoriametrics-logs-datasource"
	case "victoriametrics-metrics-datasource", "victoriametrics-datasource":
		return "victoriametrics-metrics-datasource"
	case "clickhouse", "grafana-clickhouse-datasource", "vertamedia-clickhouse-datasource":
		return "grafana-clickhouse-datasource"
	default:
		return t
	}
}

func isPrometheusCompatibleType(dsType string) bool {
	switch normalizeDatasourcePluginType(dsType) {
	case "prometheus", "victoriametrics-metrics-datasource":
		return true
	default:
		return false
	}
}

func isSupportedProxyDatasourceType(dsType string) bool {
	switch normalizeDatasourcePluginType(dsType) {
	case "prometheus", "victoriametrics-metrics-datasource", "loki", "victoriametrics-logs-datasource":
		return true
	default:
		return false
	}
}

func parseDatasourceRef(raw json.RawMessage) grafanaDatasourceRef {
	if len(raw) == 0 || string(raw) == "null" {
		return grafanaDatasourceRef{}
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		s := strings.TrimSpace(str)
		if s == "" || strings.EqualFold(s, "default") {
			return grafanaDatasourceRef{}
		}
		if s == "-- Mixed --" {
			return grafanaDatasourceRef{Mixed: true}
		}
		if s == "__expr__" || s == "-100" {
			return grafanaDatasourceRef{Type: "__expr__", UID: "__expr__", IsExpr: true}
		}
		if varName := extractSingleVarName(s); varName != "" {
			return grafanaDatasourceRef{RawVar: varName}
		}
		return grafanaDatasourceRef{UID: s}
	}

	var obj struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		t := normalizeDatasourcePluginType(obj.Type)
		u := strings.TrimSpace(obj.UID)
		if u == "" {
			u = strings.TrimSpace(obj.Name)
		}
		if u == "-- Mixed --" || strings.EqualFold(t, "mixed") {
			return grafanaDatasourceRef{Mixed: true}
		}
		if t == "__expr__" || u == "__expr__" || u == "-100" {
			return grafanaDatasourceRef{Type: "__expr__", UID: "__expr__", IsExpr: true}
		}
		if varName := extractSingleVarName(u); varName != "" {
			if t == "datasource" {
				t = ""
			}
			return grafanaDatasourceRef{Type: t, RawVar: varName}
		}
		if strings.EqualFold(u, "default") {
			u = ""
		}
		if t == "datasource" {
			t = ""
		}
		return grafanaDatasourceRef{Type: t, UID: u}
	}
	return grafanaDatasourceRef{}
}

var singleVarPattern = regexp.MustCompile(`^(?:\$([A-Za-z0-9_]+)|\$\{([A-Za-z0-9_]+)(?::[^}]+)?\}|\[\[([A-Za-z0-9_]+)\]\])$`)

func extractSingleVarName(s string) string {
	m := singleVarPattern.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) == 0 {
		return ""
	}
	for _, g := range m[1:] {
		if g != "" {
			return g
		}
	}
	return ""
}

// resolveClusterDatasource 将面板/目标的数据源引用（含变量值、脏 UID 与插件别名）解析到当前集群真实数据源
func resolveClusterDatasource(
	ref grafanaDatasourceRef,
	datasources []GrafanaDatasourceInfo,
	varMap map[string]compiledVariable,
	runtimeVars map[string][]string,
) (GrafanaDatasourceInfo, string, bool) {
	if ref.IsExpr {
		return GrafanaDatasourceInfo{UID: "__expr__", Type: "__expr__"}, "__expr__", false
	}

	desiredType := normalizeDatasourcePluginType(ref.Type)
	candidateUIDOrName := strings.TrimSpace(ref.UID)

	if ref.RawVar != "" {
		if cv, ok := varMap[ref.RawVar]; ok {
			if desiredType == "" && cv.Normalized.Type == "datasource" {
				desiredType = normalizeDatasourcePluginType(cv.RawQuery)
			}
			if vals, hasRuntime := runtimeVars[ref.RawVar]; hasRuntime && len(vals) > 0 && vals[0] != "" && vals[0] != GrafanaSelectAllSentinel {
				candidateUIDOrName = vals[0]
			} else if len(cv.Normalized.Current) > 0 && cv.Normalized.Current[0] != "" && cv.Normalized.Current[0] != GrafanaSelectAllSentinel {
				candidateUIDOrName = cv.Normalized.Current[0]
			}
		} else if vals, hasRuntime := runtimeVars[ref.RawVar]; hasRuntime && len(vals) > 0 {
			candidateUIDOrName = vals[0]
		}
	}

	if strings.EqualFold(candidateUIDOrName, "default") {
		candidateUIDOrName = ""
	}

	// 1. 按精确 UID 命中
	if candidateUIDOrName != "" {
		for _, ds := range datasources {
			if ds.UID == candidateUIDOrName {
				return ds, normalizeDatasourcePluginType(ds.Type), true
			}
		}
		// 2. 按名称不区分大小写命中（兼容旧版存数据源 Name 的看板）
		for _, ds := range datasources {
			if strings.EqualFold(ds.Name, candidateUIDOrName) {
				return ds, normalizeDatasourcePluginType(ds.Type), true
			}
		}
		// 3. 若 candidateUIDOrName 本身是插件类型名（如 "prometheus" / "loki"）且未指定 desiredType
		if desiredType == "" {
			normCand := normalizeDatasourcePluginType(candidateUIDOrName)
			if normCand == "prometheus" || normCand == "loki" || normCand == "victoriametrics-logs-datasource" || normCand == "victoriametrics-metrics-datasource" {
				desiredType = normCand
			}
		}
	}

	// 4. 脏 UID 自愈或空 UID 回退：按期望类型（含插件别名与 Prometheus/VM 兼容族）回退
	if desiredType != "" {
		// 先找同类型且 isDefault
		for _, ds := range datasources {
			if normalizeDatasourcePluginType(ds.Type) == desiredType && ds.IsDefault {
				return ds, normalizeDatasourcePluginType(ds.Type), true
			}
		}
		// 再找同类型任意实例
		for _, ds := range datasources {
			if normalizeDatasourcePluginType(ds.Type) == desiredType {
				return ds, normalizeDatasourcePluginType(ds.Type), true
			}
		}
		// Prometheus <-> VictoriaMetrics DS 双向兼容回退（优先原生 prometheus 代理路径最稳）
		if isPrometheusCompatibleType(desiredType) {
			for _, ds := range datasources {
				if isPrometheusCompatibleType(ds.Type) && ds.IsDefault {
					return ds, normalizeDatasourcePluginType(ds.Type), true
				}
			}
			for _, ds := range datasources {
				if isPrometheusCompatibleType(ds.Type) {
					return ds, normalizeDatasourcePluginType(ds.Type), true
				}
			}
		}
		return GrafanaDatasourceInfo{}, desiredType, false
	}

	// 5. 未声明类型（nil / default，或未知残留脏 UID 且未带 type）：回退集群默认数据源 -> 首个 Prometheus 兼容数据源
	for _, ds := range datasources {
		if ds.IsDefault {
			return ds, normalizeDatasourcePluginType(ds.Type), true
		}
	}
	for _, ds := range datasources {
		if isPrometheusCompatibleType(ds.Type) {
			return ds, normalizeDatasourcePluginType(ds.Type), true
		}
	}
	if len(datasources) > 0 {
		return datasources[0], normalizeDatasourcePluginType(datasources[0].Type), true
	}
	return GrafanaDatasourceInfo{}, "prometheus", false
}

// ==================== 模板变量编译 ====================

var templateDepRegex = regexp.MustCompile(`(?:\$\{([A-Za-z0-9_]+)(?::[^}]+)?\}|\$([A-Za-z0-9_]+)|\[\[([A-Za-z0-9_]+)(?::[^\]]+)?\]\])`)

func compileTemplateVariables(
	rawList []rawTemplateVar,
	datasources []GrafanaDatasourceInfo,
) ([]NormalizedVariable, map[string]compiledVariable, []string) {
	declared := make(map[string]bool, len(rawList))
	for _, rv := range rawList {
		if name := strings.TrimSpace(rv.Name); name != "" {
			declared[name] = true
		}
	}

	out := make([]NormalizedVariable, 0, len(rawList))
	varMap := make(map[string]compiledVariable, len(rawList))
	varOrder := make([]string, 0, len(rawList))

	for _, rv := range rawList {
		name := strings.TrimSpace(rv.Name)
		if name == "" {
			continue
		}
		vType := strings.ToLower(strings.TrimSpace(rv.Type))
		switch vType {
		case "adhoc", "system":
			continue
		case "query", "datasource", "custom", "interval", "constant", "textbox":
		default:
			vType = "custom"
		}

		qInfo := parseRawVarQuery(rv.Query, rv.Definition)
		dsRef := parseDatasourceRef(rv.Datasource)

		options := parseRawVarOptions(rv.Options)
		current := parseRawVarCurrent(rv.Current)

		switch vType {
		case "datasource":
			pluginType := normalizeDatasourcePluginType(qInfo.rawQuery)
			var regexFilter *regexp.Regexp
			if strings.TrimSpace(rv.Regex) != "" {
				regexFilter, _ = compileGrafanaRegex(rv.Regex)
			}
			dsOpts := buildDatasourceVarOptions(datasources, pluginType, regexFilter)
			if len(dsOpts) > 0 {
				options = dsOpts
			}
			current = healDatasourceCurrent(current, options, datasources, pluginType)

		case "custom", "interval":
			if len(options) == 0 && qInfo.rawQuery != "" {
				options = parseCustomQueryOptions(qInfo.rawQuery, vType == "interval")
			} else if vType == "interval" {
				options = filterAutoIntervalOptions(options)
			}
			if rv.IncludeAll {
				options = ensureAllOptionFirst(options)
			}
			if len(current) == 0 && len(options) > 0 {
				current = []string{options[0].Value}
			}

		case "constant":
			val := qInfo.rawQuery
			if val == "" && len(current) > 0 {
				val = current[0]
			}
			if val != "" {
				current = []string{val}
				options = []GrafanaVarOption{{Text: val, Value: val}}
			}

		case "textbox":
			val := ""
			if len(current) > 0 {
				val = current[0]
			} else if qInfo.rawQuery != "" {
				val = qInfo.rawQuery
			}
			current = []string{val}
			if len(options) == 0 && val != "" {
				options = []GrafanaVarOption{{Text: val, Value: val}}
			}

		case "query":
			if rv.IncludeAll && len(options) > 0 {
				options = ensureAllOptionFirst(options)
			}
		}

		if current == nil {
			current = []string{}
		}
		if options == nil {
			options = []GrafanaVarOption{}
		}

		deps := extractVarDependencies(name, declared, qInfo.rawQuery, qInfo.metric, qInfo.stream, rv.Regex, dsRef.RawVar)

		norm := NormalizedVariable{
			Name:       name,
			Label:      strings.TrimSpace(rv.Label),
			Type:       vType,
			Hide:       clampInt(rv.Hide, 0, 2),
			Multi:      rv.Multi,
			IncludeAll: rv.IncludeAll,
			AllValue:   rv.AllValue,
			Current:    current,
			Options:    options,
			DependsOn:  deps,
		}

		cv := compiledVariable{
			Normalized: norm,
			RawQuery:   qInfo.rawQuery,
			QryType:    qInfo.qryType,
			Metric:     qInfo.metric,
			LabelName:  qInfo.label,
			Stream:     qInfo.stream,
			Field:      qInfo.field,
			Regex:      rv.Regex,
			Sort:       rv.Sort,
			Datasource: dsRef,
		}
		out = append(out, norm)
		varMap[name] = cv
		varOrder = append(varOrder, name)
	}

	return out, varMap, varOrder
}

type parsedVarQueryInfo struct {
	rawQuery string
	qryType  int
	metric   string
	label    string
	stream   string
	field    string
}

func parseRawVarQuery(raw json.RawMessage, fallbackDef string) parsedVarQueryInfo {
	if len(raw) == 0 || string(raw) == "null" {
		return parsedVarQueryInfo{rawQuery: strings.TrimSpace(fallbackDef), qryType: -1}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return parsedVarQueryInfo{rawQuery: strings.TrimSpace(s), qryType: -1}
	}
	var obj struct {
		Query       string          `json:"query"`
		SeriesQuery string          `json:"seriesQuery"`
		QryType     *int            `json:"qryType"`
		Type        json.RawMessage `json:"type"`
		Metric      string          `json:"metric"`
		Label       string          `json:"label"`
		Stream      string          `json:"stream"`
		Field       string          `json:"field"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		qt := -1
		if obj.QryType != nil {
			qt = *obj.QryType
		} else if len(obj.Type) > 0 {
			var tInt int
			if json.Unmarshal(obj.Type, &tInt) == nil {
				qt = tInt
			} else {
				var tStr string
				if json.Unmarshal(obj.Type, &tStr) == nil {
					switch strings.ToLower(strings.TrimSpace(tStr)) {
					case "fieldvalue", "field_values":
						qt = 101
					case "fieldname", "field_names":
						qt = 100
					}
				}
			}
		}
		q := strings.TrimSpace(obj.Query)
		if q == "" {
			q = strings.TrimSpace(obj.SeriesQuery)
		}
		if q == "" {
			q = strings.TrimSpace(fallbackDef)
		}
		return parsedVarQueryInfo{
			rawQuery: q,
			qryType:  qt,
			metric:   strings.TrimSpace(obj.Metric),
			label:    strings.TrimSpace(obj.Label),
			stream:   strings.TrimSpace(obj.Stream),
			field:    strings.TrimSpace(obj.Field),
		}
	}
	return parsedVarQueryInfo{rawQuery: strings.TrimSpace(fallbackDef), qryType: -1}
}

func parseRawVarOptions(rawOpts []rawVarOption) []GrafanaVarOption {
	if len(rawOpts) == 0 {
		return []GrafanaVarOption{}
	}
	out := make([]GrafanaVarOption, 0, len(rawOpts))
	for _, ro := range rawOpts {
		texts := parseScalarOrStringSlice(ro.Text)
		vals := parseScalarOrStringSlice(ro.Value)
		if len(vals) == 0 && len(texts) == 0 {
			continue
		}
		val := ""
		if len(vals) > 0 {
			val = vals[0]
		} else {
			val = texts[0]
		}
		txt := val
		if len(texts) > 0 && texts[0] != "" {
			txt = texts[0]
		}
		if val == "$__all" {
			val = GrafanaSelectAllSentinel
			if txt == "$__all" || txt == "" {
				txt = "All"
			}
		}
		out = append(out, GrafanaVarOption{Text: txt, Value: val})
	}
	return out
}

func parseRawVarCurrent(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return []string{}
	}
	var obj struct {
		Text  json.RawMessage `json:"text"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return []string{}
	}
	vals := parseScalarOrStringSlice(obj.Value)
	if len(vals) == 0 {
		vals = parseScalarOrStringSlice(obj.Text)
	}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v == "$__all" {
			v = GrafanaSelectAllSentinel
		}
		out = append(out, v)
	}
	return out
}

func parseScalarOrStringSlice(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return []string{s}
	}
	var arr []any
	if err := json.Unmarshal(raw, &arr); err == nil {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if item == nil {
				continue
			}
			out = append(out, fmt.Sprint(item))
		}
		return out
	}
	var anyScalar any
	if err := json.Unmarshal(raw, &anyScalar); err == nil && anyScalar != nil {
		return []string{fmt.Sprint(anyScalar)}
	}
	return nil
}

func buildDatasourceVarOptions(
	datasources []GrafanaDatasourceInfo,
	pluginType string,
	regexFilter *regexp.Regexp,
) []GrafanaVarOption {
	opts := make([]GrafanaVarOption, 0, len(datasources))
	for _, ds := range datasources {
		dsNorm := normalizeDatasourcePluginType(ds.Type)
		if pluginType != "" {
			if pluginType == "prometheus" {
				// 当模板变量要求 prometheus 时优先匹配原生 prometheus 数据源
				if dsNorm != "prometheus" {
					continue
				}
			} else if dsNorm != pluginType {
				continue
			}
		}
		if regexFilter != nil && !regexFilter.MatchString(ds.Name) && !regexFilter.MatchString(ds.UID) {
			continue
		}
		opts = append(opts, GrafanaVarOption{Text: ds.Name, Value: ds.UID})
	}
	// 若集群仅注册了 victoriametrics-metrics-datasource 而无 prometheus 类型，回退兼容族
	if len(opts) == 0 && pluginType == "prometheus" {
		for _, ds := range datasources {
			if isPrometheusCompatibleType(ds.Type) {
				opts = append(opts, GrafanaVarOption{Text: ds.Name, Value: ds.UID})
			}
		}
	}
	return opts
}

func healDatasourceCurrent(
	current []string,
	options []GrafanaVarOption,
	datasources []GrafanaDatasourceInfo,
	pluginType string,
) []string {
	if len(options) == 0 {
		return current
	}
	if len(current) > 0 {
		cur := current[0]
		for _, opt := range options {
			if opt.Value == cur {
				return []string{opt.Value}
			}
		}
		for _, opt := range options {
			if strings.EqualFold(opt.Text, cur) {
				return []string{opt.Value}
			}
		}
	}
	// 选择该类型下的 isDefault 数据源，否则取第一项
	for _, ds := range datasources {
		if ds.IsDefault {
			for _, opt := range options {
				if opt.Value == ds.UID {
					return []string{opt.Value}
				}
			}
		}
	}
	_ = pluginType
	return []string{options[0].Value}
}

func parseCustomQueryOptions(raw string, isInterval bool) []GrafanaVarOption {
	// 支持转义逗号 \, 及 "label : value" 语法
	const placeholder = "\x00COMMA\x00"
	safe := strings.ReplaceAll(raw, `\,`, placeholder)
	parts := strings.Split(safe, ",")
	opts := make([]GrafanaVarOption, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(strings.ReplaceAll(part, placeholder, ","))
		if item == "" {
			continue
		}
		txt, val := item, item
		if idx := strings.Index(item, " : "); idx > 0 {
			txt = strings.TrimSpace(item[:idx])
			val = strings.TrimSpace(item[idx+3:])
		} else if !isInterval && strings.Contains(item, ":") && !strings.Contains(item, "://") {
			// 部分 custom 变量写为 "A:1,B:2"
			cIdx := strings.IndexByte(item, ':')
			if cIdx > 0 && cIdx < len(item)-1 {
				txt = strings.TrimSpace(item[:cIdx])
				val = strings.TrimSpace(item[cIdx+1:])
			}
		}
		if isInterval && strings.HasPrefix(val, "$__auto_interval") {
			continue
		}
		opts = append(opts, GrafanaVarOption{Text: txt, Value: val})
	}
	return opts
}

func filterAutoIntervalOptions(opts []GrafanaVarOption) []GrafanaVarOption {
	out := make([]GrafanaVarOption, 0, len(opts))
	for _, o := range opts {
		if strings.HasPrefix(o.Value, "$__auto_interval") {
			continue
		}
		out = append(out, o)
	}
	return out
}

func ensureAllOptionFirst(opts []GrafanaVarOption) []GrafanaVarOption {
	for i, o := range opts {
		if o.Value == GrafanaSelectAllSentinel {
			if i == 0 {
				return opts
			}
			res := make([]GrafanaVarOption, 0, len(opts))
			res = append(res, GrafanaVarOption{Text: "All", Value: GrafanaSelectAllSentinel})
			for j, item := range opts {
				if j != i {
					res = append(res, item)
				}
			}
			return res
		}
	}
	res := make([]GrafanaVarOption, 0, len(opts)+1)
	res = append(res, GrafanaVarOption{Text: "All", Value: GrafanaSelectAllSentinel})
	res = append(res, opts...)
	return res
}

func extractVarDependencies(selfName string, declared map[string]bool, texts ...string) []string {
	seen := make(map[string]bool)
	deps := make([]string, 0)
	for _, txt := range texts {
		if txt == "" {
			continue
		}
		matches := templateDepRegex.FindAllStringSubmatch(txt, -1)
		for _, m := range matches {
			cand := ""
			for _, g := range m[1:] {
				if g != "" {
					cand = g
					break
				}
			}
			if cand == "" || cand == selfName || strings.HasPrefix(cand, "__") || !declared[cand] || seen[cand] {
				continue
			}
			seen[cand] = true
			deps = append(deps, cand)
		}
	}
	return deps
}

func compileGrafanaRegex(raw string) (*regexp.Regexp, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	// Grafana 变量 regex 常包裹为 /pattern/i 或 /pattern/g
	if len(s) >= 2 && s[0] == '/' {
		if lastSlash := strings.LastIndexByte(s, '/'); lastSlash > 0 {
			flags := s[lastSlash+1:]
			body := s[1:lastSlash]
			prefix := ""
			if strings.Contains(flags, "i") {
				prefix += "(?i)"
			}
			if strings.Contains(flags, "m") {
				prefix += "(?m)"
			}
			if strings.Contains(flags, "s") {
				prefix += "(?s)"
			}
			s = prefix + body
		}
	}
	return regexp.Compile(s)
}

// ==================== 单个面板归一化（兼容新版 fieldConfig 与旧版 graph/singlestat） ====================

func compileSinglePanel(
	rp *rawPanel,
	gp NormalizedGridPos,
	dashboardUID string,
	extBaseURL string,
	datasources []GrafanaDatasourceInfo,
	varMap map[string]compiledVariable,
	allocID func(int64) int64,
) compiledPanel {
	panelID := allocID(rp.ID)
	rawType := strings.TrimSpace(rp.Type)
	if rawType == "" {
		rawType = "timeseries"
	}

	extPanelURL := ""
	if extBaseURL != "" && dashboardUID != "" {
		origID := rp.ID
		if origID <= 0 {
			origID = panelID
		}
		extPanelURL = fmt.Sprintf("%s/d/%s?orgId=1&viewPanel=%d", extBaseURL, url.PathEscape(dashboardUID), origID)
	}

	normType, unsupportedReason := mapNormalizedPanelType(rawType)

	// 解析面板级与各 target 数据源引用
	panelDSRef := parseDatasourceRef(rp.Datasource)
	compiledTargets := make([]compiledTarget, 0, len(rp.Targets))
	targetsSummary := make([]GrafanaTargetSummary, 0, len(rp.Targets))

	hasSupportedTarget := false
	var unsupportedDSTypes []string

	for idx, rt := range rp.Targets {
		refID := parseRawTargetRefID(rt.RefID, idx)
		tDSRef := parseDatasourceRef(rt.Datasource)
		effDSRef := panelDSRef
		if panelDSRef.Mixed || len(rt.Datasource) > 0 && string(rt.Datasource) != "null" {
			if tDSRef.UID != "" || tDSRef.RawVar != "" || tDSRef.Type != "" || tDSRef.IsExpr {
				effDSRef = tDSRef
			}
		}

		_, dsType, _ := resolveClusterDatasource(effDSRef, datasources, varMap, nil)
		if effDSRef.IsExpr {
			dsType = "__expr__"
		}

		displayExpr := firstNonEmptyTrimmed(rt.Expr, rt.RawSQL, rt.Query)
		if !rt.Hide && displayExpr != "" {
			targetsSummary = append(targetsSummary, GrafanaTargetSummary{
				RefID:          refID,
				Expr:           displayExpr,
				DatasourceType: dsType,
			})
		}

		if !rt.Hide {
			if isSupportedProxyDatasourceType(dsType) && (rt.Expr != "" || rt.Query != "") {
				hasSupportedTarget = true
			} else if dsType != "" && !isSupportedProxyDatasourceType(dsType) {
				appendUniqueString(&unsupportedDSTypes, dsType)
			}
		}

		instant := false
		instantSet := false
		if rt.Instant != nil {
			instant = *rt.Instant
			instantSet = true
		}
		isRange := true
		if rt.Range != nil {
			isRange = *rt.Range
		}

		compiledTargets = append(compiledTargets, compiledTarget{
			RefID:          refID,
			Hide:           rt.Hide,
			Expr:           firstNonEmptyTrimmed(rt.Expr, rt.Query),
			RawSQL:         rt.RawSQL,
			LegendFormat:   rt.LegendFormat,
			Format:         parseRawTargetFormat(rt.Format),
			Instant:        instant,
			Range:          isRange,
			InstantSet:     instantSet,
			QueryType:      strings.TrimSpace(rt.QueryType),
			MaxLines:       rt.MaxLines,
			Step:           parseRawTargetStep(rt.Step),
			Datasource:     effDSRef,
			ResolvedDSType: dsType,
		})
	}

	// 若面板不是 text，且不存在受支持的可代理 target 而存在 ClickHouse / __expr__ / MySQL 等目标，则诚实标记为 unsupported
	if normType != "text" && normType != "unsupported" && !hasSupportedTarget && len(unsupportedDSTypes) > 0 {
		normType = "unsupported"
		unsupportedReason = buildDatasourceUnsupportedReason(unsupportedDSTypes)
	}

	unit, decimals, minVal, maxVal := extractFieldLimits(rp)
	stackMode, fillOpacity, drawStyle, lineInterpolation, axisPlacement := extractSeriesStyleAndAxis(rp, rawType)
	legendMode, legendCalcs := extractLegendOptions(rp.Options, rp.Legend)
	reducer, sparkline, orientation, statTextFromName := extractReduceAndLayoutOptions(rp, rawType, normType)
	colorMode := extractColorMode(rp, rawType)
	textMode, textContent := extractTextPanelOptions(rp)
	thresholds := extractThresholds(rp)
	mappings := extractValueMappings(rp)
	overrides := extractFieldOverrides(rp)
	transformations := extractTransformations(rp)

	norm := NormalizedPanel{
		ID:                panelID,
		Title:             strings.TrimSpace(rp.Title),
		Description:       strings.TrimSpace(rp.Description),
		Type:              normType,
		RawType:           rawType,
		GridPos:           gp,
		Unit:              unit,
		Decimals:          decimals,
		Min:               minVal,
		Max:               maxVal,
		StackMode:         stackMode,
		FillOpacity:       fillOpacity,
		DrawStyle:         drawStyle,
		LineInterpolation: lineInterpolation,
		AxisPlacement:     axisPlacement,
		LegendMode:        legendMode,
		LegendCalcs:       legendCalcs,
		Reducer:           reducer,
		Sparkline:         sparkline,
		ColorMode:         colorMode,
		Orientation:       orientation,
		TextMode:          textMode,
		TextContent:       textContent,
		Thresholds:        thresholds,
		Mappings:          mappings,
		Overrides:         overrides,
		Transformations:   transformations,
		TargetsSummary:    targetsSummary,
		UnsupportedReason: unsupportedReason,
		ExternalPanelURL:  extPanelURL,
	}

	return compiledPanel{
		Normalized:       norm,
		StatTextFromName: statTextFromName,
		Targets:          compiledTargets,
	}
}

func mapNormalizedPanelType(rawType string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(rawType)) {
	case "timeseries", "graph":
		return "timeseries", ""
	case "stat", "singlestat":
		return "stat", ""
	case "gauge":
		return "gauge", ""
	case "bargauge":
		return "bargauge", ""
	case "barchart":
		return "barchart", ""
	case "piechart", "grafana-piechart-panel":
		return "piechart", ""
	case "table", "table-old":
		return "table", ""
	case "logs":
		return "logs", ""
	case "text":
		return "text", ""
	default:
		return "unsupported", fmt.Sprintf("面板类型 %s 暂不支持内嵌渲染，可在 Grafana 原站查看完整交互视图", rawType)
	}
}

func buildDatasourceUnsupportedReason(dsTypes []string) string {
	for _, dt := range dsTypes {
		if dt == "grafana-clickhouse-datasource" {
			return "该面板依赖 ClickHouse 原生 SQL 与 Grafana 服务端插件，请点击右上角在原站打开查看"
		}
	}
	if len(dsTypes) == 1 && dsTypes[0] == "__expr__" {
		return "该面板仅包含 Grafana 服务端表达式（__expr__），请前往原站查看"
	}
	return fmt.Sprintf("数据源类型 (%s) 暂不支持内嵌查询代理，请前往 Grafana 原站查看", strings.Join(dsTypes, ", "))
}

func extractFieldLimits(rp *rawPanel) (unit string, decimals *int, minVal *float64, maxVal *float64) {
	def := rp.FieldConfig.Defaults
	unit = strings.TrimSpace(def.Unit)
	decimals = def.Decimals
	minVal = parseOptionalFloat(def.Min)
	maxVal = parseOptionalFloat(def.Max)

	if unit == "" && len(rp.Yaxes) > 0 {
		unit = strings.TrimSpace(rp.Yaxes[0].Format)
		if decimals == nil && rp.Yaxes[0].Decimals != nil {
			decimals = rp.Yaxes[0].Decimals
		}
		if minVal == nil {
			minVal = parseOptionalFloat(rp.Yaxes[0].Min)
		}
		if maxVal == nil {
			maxVal = parseOptionalFloat(rp.Yaxes[0].Max)
		}
	}
	if unit == "" && strings.TrimSpace(rp.Format) != "" {
		unit = strings.TrimSpace(rp.Format)
	}
	if decimals == nil && rp.Decimals != nil {
		decimals = rp.Decimals
	}
	if minVal == nil && rp.Gauge.Show {
		minVal = parseOptionalFloat(rp.Gauge.MinValue)
	}
	if maxVal == nil && rp.Gauge.Show {
		maxVal = parseOptionalFloat(rp.Gauge.MaxValue)
	}
	return unit, decimals, minVal, maxVal
}

func parseOptionalFloat(raw json.RawMessage) *float64 {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return &f
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" || s == "auto" {
			return nil
		}
		if parsed, pErr := strconv.ParseFloat(s, 64); pErr == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return &parsed
		}
	}
	return nil
}

func extractLegendOptions(rawOpts json.RawMessage, rawLegacyLegend json.RawMessage) (string, []string) {
	mode := "list"
	calcs := make([]string, 0)

	if len(rawOpts) > 0 && string(rawOpts) != "null" {
		var opts struct {
			Legend struct {
				DisplayMode string   `json:"displayMode"`
				ShowLegend  *bool    `json:"showLegend"`
				Calcs       []string `json:"calcs"`
			} `json:"legend"`
		}
		if json.Unmarshal(rawOpts, &opts) == nil {
			if opts.Legend.ShowLegend != nil && !*opts.Legend.ShowLegend {
				mode = "hidden"
			} else {
				switch strings.ToLower(strings.TrimSpace(opts.Legend.DisplayMode)) {
				case "hidden":
					mode = "hidden"
				case "table":
					mode = "table"
				case "list", "":
					mode = "list"
				}
			}
			for _, c := range opts.Legend.Calcs {
				if clean := strings.TrimSpace(c); clean != "" {
					calcs = append(calcs, clean)
				}
			}
			return mode, calcs
		}
	}

	if len(rawLegacyLegend) > 0 && string(rawLegacyLegend) != "null" {
		var leg struct {
			Show         *bool `json:"show"`
			AlignAsTable bool  `json:"alignAsTable"`
			Min          bool  `json:"min"`
			Max          bool  `json:"max"`
			Avg          bool  `json:"avg"`
			Current      bool  `json:"current"`
			Total        bool  `json:"total"`
		}
		if json.Unmarshal(rawLegacyLegend, &leg) == nil {
			if leg.Show != nil && !*leg.Show {
				mode = "hidden"
			} else if leg.AlignAsTable {
				mode = "table"
			}
			if leg.Min {
				calcs = append(calcs, "min")
			}
			if leg.Max {
				calcs = append(calcs, "max")
			}
			if leg.Avg {
				calcs = append(calcs, "mean")
			}
			if leg.Current {
				calcs = append(calcs, "lastNotNull")
			}
			if leg.Total {
				calcs = append(calcs, "sum")
			}
		}
	}
	return mode, calcs
}

func extractReduceAndLayoutOptions(rp *rawPanel, rawType, normType string) (reducer string, sparkline bool, orientation string, statTextFromName bool) {
	reducer = "lastNotNull"
	orientation = ""
	sparkline = rp.Sparkline.Show

	if len(rp.Options) > 0 && string(rp.Options) != "null" {
		var opts struct {
			Orientation   string `json:"orientation"`
			GraphMode     string `json:"graphMode"`
			TextMode      string `json:"textMode"`
			ReduceOptions struct {
				Calcs  []string `json:"calcs"`
				Fields string   `json:"fields"`
			} `json:"reduceOptions"`
		}
		if json.Unmarshal(rp.Options, &opts) == nil {
			if len(opts.ReduceOptions.Calcs) > 0 && strings.TrimSpace(opts.ReduceOptions.Calcs[0]) != "" {
				reducer = normalizeReducerName(opts.ReduceOptions.Calcs[0])
			}
			if strings.EqualFold(opts.TextMode, "name") || strings.TrimSpace(opts.ReduceOptions.Fields) != "" {
				statTextFromName = true
			}
			if strings.EqualFold(opts.GraphMode, "area") {
				sparkline = true
			} else if strings.EqualFold(opts.GraphMode, "none") {
				sparkline = false
			}
			if strings.EqualFold(opts.Orientation, "vertical") {
				orientation = "vertical"
			} else if strings.EqualFold(opts.Orientation, "horizontal") {
				orientation = "horizontal"
			}
		}
	}

	if strings.EqualFold(rawType, "singlestat") && strings.TrimSpace(rp.ValueName) != "" {
		if strings.EqualFold(strings.TrimSpace(rp.ValueName), "name") {
			statTextFromName = true
		}
		reducer = normalizeReducerName(rp.ValueName)
	}
	if orientation == "" {
		if normType == "barchart" {
			orientation = "vertical"
		} else {
			orientation = "horizontal"
		}
	}
	return reducer, sparkline, orientation, statTextFromName
}

func normalizeReducerName(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "current", "last_time", "lastnotnull":
		return "lastNotNull"
	case "avg", "mean":
		return "mean"
	case "total", "sum":
		return "sum"
	case "min":
		return "min"
	case "max":
		return "max"
	case "last":
		return "last"
	case "first":
		return "first"
	case "count":
		return "count"
	default:
		return strings.TrimSpace(raw)
	}
}

func extractTextPanelOptions(rp *rawPanel) (mode string, content string) {
	mode = "markdown"
	content = rp.Content
	if strings.EqualFold(rp.Mode, "html") {
		mode = "html"
	}
	if len(rp.Options) > 0 && string(rp.Options) != "null" {
		var opts struct {
			Mode    string `json:"mode"`
			Content string `json:"content"`
		}
		if json.Unmarshal(rp.Options, &opts) == nil {
			if opts.Content != "" {
				content = opts.Content
			}
			if strings.EqualFold(opts.Mode, "html") {
				mode = "html"
			}
		}
	}
	return mode, content
}

func extractThresholds(rp *rawPanel) []GrafanaThresholdStep {
	steps := rp.FieldConfig.Defaults.Thresholds.Steps
	if len(steps) > 0 {
		out := make([]GrafanaThresholdStep, 0, len(steps))
		for _, st := range steps {
			var vPtr *float64
			if st.Value != nil && !math.IsNaN(*st.Value) && !math.IsInf(*st.Value, 0) {
				v := *st.Value
				vPtr = &v
			}
			out = append(out, GrafanaThresholdStep{
				Value: vPtr,
				Color: strings.TrimSpace(st.Color),
			})
		}
		return out
	}

	// 旧版 singlestat 阈值字符串: thresholds="70,80" + colors=["#299c46","rgba(237,129,40,0.89)","#d44a3a"]
	if len(rp.Thresholds) > 0 && string(rp.Thresholds) != "null" {
		var rawStr string
		if json.Unmarshal(rp.Thresholds, &rawStr) == nil && strings.TrimSpace(rawStr) != "" {
			parts := strings.Split(rawStr, ",")
			vals := make([]float64, 0, len(parts))
			for _, p := range parts {
				if f, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err == nil {
					vals = append(vals, f)
				}
			}
			if len(vals) > 0 {
				colors := rp.Colors
				if len(colors) == 0 {
					colors = []string{"green", "orange", "red"}
				}
				out := make([]GrafanaThresholdStep, 0, len(vals)+1)
				out = append(out, GrafanaThresholdStep{Value: nil, Color: colors[0]})
				for i, v := range vals {
					valCopy := v
					c := colors[len(colors)-1]
					if i+1 < len(colors) {
						c = colors[i+1]
					}
					out = append(out, GrafanaThresholdStep{Value: &valCopy, Color: c})
				}
				return out
			}
		}
	}
	return []GrafanaThresholdStep{}
}

func extractValueMappings(rp *rawPanel) []GrafanaValueMapping {
	rawList := rp.FieldConfig.Defaults.Mappings
	out := make([]GrafanaValueMapping, 0)

	for _, rm := range rawList {
		var header struct {
			Type    string          `json:"type"`
			Options json.RawMessage `json:"options"`
		}
		if json.Unmarshal(rm, &header) != nil {
			continue
		}
		mType := strings.ToLower(strings.TrimSpace(header.Type))
		switch mType {
		case "value":
			var opts map[string]struct {
				Text  string `json:"text"`
				Color string `json:"color"`
				Index int    `json:"index"`
			}
			if json.Unmarshal(header.Options, &opts) == nil {
				type indexedItem struct {
					idx  int
					key  string
					item GrafanaValueMapping
				}
				items := make([]indexedItem, 0, len(opts))
				for k, v := range opts {
					items = append(items, indexedItem{
						idx: v.Index,
						key: k,
						item: GrafanaValueMapping{
							Type:  "value",
							Match: k,
							Text:  v.Text,
							Color: v.Color,
						},
					})
				}
				sort.Slice(items, func(i, j int) bool {
					if items[i].idx != items[j].idx {
						return items[i].idx < items[j].idx
					}
					return items[i].key < items[j].key
				})
				for _, it := range items {
					out = append(out, it.item)
				}
			}

		case "range":
			var opts struct {
				From   *float64 `json:"from"`
				To     *float64 `json:"to"`
				Result struct {
					Text  string `json:"text"`
					Color string `json:"color"`
				} `json:"result"`
			}
			if json.Unmarshal(header.Options, &opts) == nil && opts.From != nil && opts.To != nil {
				out = append(out, GrafanaValueMapping{
					Type:  "range",
					Match: fmt.Sprintf("%v..%v", *opts.From, *opts.To),
					Text:  opts.Result.Text,
					Color: opts.Result.Color,
				})
			}

		case "regex":
			var opts struct {
				Pattern string `json:"pattern"`
				Result  struct {
					Text  string `json:"text"`
					Color string `json:"color"`
				} `json:"result"`
			}
			if json.Unmarshal(header.Options, &opts) == nil && opts.Pattern != "" {
				out = append(out, GrafanaValueMapping{
					Type:  "regex",
					Match: opts.Pattern,
					Text:  opts.Result.Text,
					Color: opts.Result.Color,
				})
			}

		case "special":
			var opts struct {
				Match  string `json:"match"`
				Result struct {
					Text  string `json:"text"`
					Color string `json:"color"`
				} `json:"result"`
			}
			if json.Unmarshal(header.Options, &opts) == nil && opts.Match != "" {
				out = append(out, GrafanaValueMapping{
					Type:  "special",
					Match: opts.Match,
					Text:  opts.Result.Text,
					Color: opts.Result.Color,
				})
			}
		}
	}

	// 旧版 singlestat valueMaps / rangeMaps 兼容
	for _, vm := range rp.ValueMaps {
		if vm.Value != "" || vm.Text != "" {
			out = append(out, GrafanaValueMapping{
				Type:  "value",
				Match: vm.Value,
				Text:  vm.Text,
			})
		}
	}
	for _, rm := range rp.RangeMaps {
		if rm.From != "" && rm.To != "" {
			out = append(out, GrafanaValueMapping{
				Type:  "range",
				Match: fmt.Sprintf("%s..%s", strings.TrimSpace(rm.From), strings.TrimSpace(rm.To)),
				Text:  rm.Text,
			})
		}
	}

	return out
}

func parseRawTargetRefID(raw json.RawMessage, idx int) string {
	fallback := string(rune('A' + (idx % 26)))
	if len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s != "" {
			return s
		}
		return fallback
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return strconv.FormatBool(b)
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		return strconv.FormatInt(int64(math.Round(num)), 10)
	}
	return fallback
}

func parseRawTargetFormat(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.ToLower(strings.TrimSpace(s))
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		switch int(math.Round(num)) {
		case 0:
			return "time_series"
		case 1:
			return "table"
		case 2:
			return "logs"
		default:
			return strconv.Itoa(int(math.Round(num)))
		}
	}
	return ""
}

func parseRawTargetStep(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		sec := int64(math.Round(num))
		if sec > 0 {
			return fmt.Sprintf("%ds", sec)
		}
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		if sec, pErr := strconv.ParseInt(s, 10, 64); pErr == nil && sec > 0 {
			return fmt.Sprintf("%ds", sec)
		}
		return s
	}
	return ""
}
