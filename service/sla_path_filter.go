package service

import (
	"encoding/json"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"slices"
	"strings"
)

// EffectiveExcludedPaths 返回当前 SLA 配置生效的全链路排除路径通配符（大小写不敏感去重）。
// IgnoreWebSocket 开启时合并 WebSocketPaths 与 IgnoredPaths；关闭时仅返回独立生效的 IgnoredPaths。
func (s MonitorSLASettings) EffectiveExcludedPaths() []string {
	if !s.IgnoreWebSocket {
		return normalizePatternList(s.IgnoredPaths)
	}
	if len(s.IgnoredPaths) == 0 {
		return normalizePatternList(s.WebSocketPaths)
	}
	if len(s.WebSocketPaths) == 0 {
		return normalizePatternList(s.IgnoredPaths)
	}
	combined := make([]string, 0, len(s.WebSocketPaths)+len(s.IgnoredPaths))
	combined = append(combined, s.WebSocketPaths...)
	combined = append(combined, s.IgnoredPaths...)
	return normalizePatternList(combined)
}

// IsPathExcluded 判断请求路径是否命中当前生效的全链路排除规则（WebSocket 或自定义忽略路径）。
func (s MonitorSLASettings) IsPathExcluded(reqPath string) bool {
	if s.IgnoreWebSocket && MatchWSPath(reqPath, s.WebSocketPaths) {
		return true
	}
	return MatchWSPath(reqPath, s.IgnoredPaths)
}

// IsLatencyExemptPath 判断请求路径是否命中延迟告警豁免规则（大小写不敏感，默认 *oss*、*upload*、*download*、*export*）。
func (s MonitorSLASettings) IsLatencyExemptPath(reqPath string) bool {
	return MatchWSPath(reqPath, s.LatencyExemptPaths)
}

// BuildLatencyExemptCondSQL 构建用于 quantilesMergeIf(0.95)(responsetime_state, <cond>) 的 ClickHouse 布尔条件表达式。
// 无豁免规则时返回 "1", nil；有规则时返回参数化的 (lower(path) NOT LIKE ? AND ...) 表达式。
func (s MonitorSLASettings) BuildLatencyExemptCondSQL(pathColumn string) (string, []interface{}) {
	clauses, args := buildPathNotMatchClauses(pathColumn, normalizePatternList(s.LatencyExemptPaths))
	if len(clauses) == 0 {
		return "1", nil
	}
	return "(" + strings.Join(clauses, " AND ") + ")", args
}

// BuildExcludeSQL 构建 ClickHouse 全链路路径排除子句：
// 当 includeStatusCheck && s.IgnoreWebSocket 为真时附加 status != 101，并对 EffectiveExcludedPaths 生成精确/LIKE 排除条件。
func (s MonitorSLASettings) BuildExcludeSQL(pathColumn string, includeStatusCheck bool) (string, []interface{}) {
	return buildPathExcludeClauses(pathColumn, includeStatusCheck && s.IgnoreWebSocket, s.EffectiveExcludedPaths())
}

// MatchWSPath 判断给定请求路径是否命中任一路径通配符规则（大小写不敏感，仅 * 作为通配符）
func MatchWSPath(reqPath string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	cleanPath := stripQueryPart(reqPath)
	lowerPath := strings.ToLower(cleanPath)
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if wildcardMatchASCII(lowerPath, pat) {
			return true
		}
	}
	return false
}

func stripQueryPart(rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	return p
}

// wildcardMatchASCII 双指针线性时间通配符匹配（* 匹配 0 个或多个任意字符，与 SQL LIKE '%' 语义严格等价）
func wildcardMatchASCII(str, pattern string) bool {
	if pattern == "*" {
		return true
	}
	sIdx, pIdx := 0, 0
	starIdx, matchIdx := -1, 0
	for sIdx < len(str) {
		if pIdx < len(pattern) && pattern[pIdx] == '*' {
			starIdx = pIdx
			matchIdx = sIdx
			pIdx++
		} else if pIdx < len(pattern) && pattern[pIdx] == str[sIdx] {
			sIdx++
			pIdx++
		} else if starIdx != -1 {
			pIdx = starIdx + 1
			matchIdx++
			sIdx = matchIdx
		} else {
			return false
		}
	}
	for pIdx < len(pattern) && pattern[pIdx] == '*' {
		pIdx++
	}
	return pIdx == len(pattern)
}

// globToSQLLike 将仅含 * 通配符的路径规则转换为 SQL LIKE 模式（转义 \、%、_）
func globToSQLLike(pattern string) (likePat string, hasWildcard bool) {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if !strings.Contains(p, "*") {
		return p, false
	}
	var b strings.Builder
	b.Grow(len(p) + 4)
	prevStar := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		switch ch {
		case '*':
			if !prevStar {
				b.WriteByte('%')
				prevStar = true
			}
		case '\\', '%', '_':
			prevStar = false
			b.WriteByte('\\')
			b.WriteByte(ch)
		default:
			prevStar = false
			b.WriteByte(ch)
		}
	}
	return b.String(), true
}

// BuildWSExcludeSQL 构建 ClickHouse 查询的 WebSocket 路径与 101 状态码排除子句。
// includeStatusCheck=true 适用于原始表 nginxlogs.nginx_access（包含 status 列）；
// 预聚表 nginxlogs.nginx_access_agg_1m 无 status 列（已在 MV 写入时过滤 status != 101），传 includeStatusCheck=false。
func BuildWSExcludeSQL(pathColumn string, includeStatusCheck bool, ignoreWS bool, patterns []string) (string, []interface{}) {
	if !ignoreWS {
		return "", nil
	}
	return buildPathExcludeClauses(pathColumn, includeStatusCheck, patterns)
}

func buildPathNotMatchClauses(pathColumn string, patterns []string) ([]string, []interface{}) {
	var clauses []string
	var args []interface{}
	for _, raw := range patterns {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		likePat, hasWild := globToSQLLike(trimmed)
		if !hasWild {
			clauses = append(clauses, fmt.Sprintf("lower(%s) != ?", pathColumn))
		} else {
			clauses = append(clauses, fmt.Sprintf("lower(%s) NOT LIKE ?", pathColumn))
		}
		args = append(args, likePat)
	}
	return clauses, args
}

func buildPathExcludeClauses(pathColumn string, includeStatusCheck bool, patterns []string) (string, []interface{}) {
	var clauses []string
	if includeStatusCheck {
		clauses = append(clauses, "status != 101")
	}
	pathClauses, args := buildPathNotMatchClauses(pathColumn, patterns)
	clauses = append(clauses, pathClauses...)
	if len(clauses) == 0 {
		return "", nil
	}
	return " AND " + strings.Join(clauses, " AND "), args
}

func (s *MonitorSLASettings) syncLegacyMirrors() {
	s.RuleSchemaVersion = 2
	s.ShortWindowMinutes = s.EvalWindowMinutes
	s.ShortWindowMinRequests = s.MinRequests
	if s.LongWindowMinRequests < s.MinRequests {
		s.LongWindowMinRequests = s.MinRequests
	}
	s.FluctuationMinDeltaMs = s.LatencyMinDeltaMs
	s.InterfaceP95ErrorRateP2 = s.Error5xxRateP2
	s.InterfaceP95ErrorRateP1 = s.Error5xxRateP1
	if s.InterfaceP99ErrorRateP3 <= 0 || s.InterfaceP99ErrorRateP3 > 1 {
		s.InterfaceP99ErrorRateP3 = s.Error5xxRateP2
	}
	s.ServiceP99ErrorRateP1 = s.Error5xxRateP1
	s.InterfaceP95FluctuationP1 = s.LatencyIncreaseP1
	s.ServiceP95FluctuationP1 = s.LatencyIncreaseP1
}

func (s *MonitorSLASettings) backfillV2Defaults() {
	def := DefaultMonitorSLASettings(nil)
	if s.EvalWindowMinutes == 0 {
		if s.ShortWindowMinutes > 0 {
			s.EvalWindowMinutes = s.ShortWindowMinutes
		} else {
			s.EvalWindowMinutes = def.EvalWindowMinutes
		}
	}
	if s.LongWindowMinutes == 0 {
		s.LongWindowMinutes = def.LongWindowMinutes
	}
	if s.MinRequests == 0 {
		if s.ShortWindowMinRequests > 0 {
			s.MinRequests = s.ShortWindowMinRequests
		} else {
			s.MinRequests = def.MinRequests
		}
	}
	if s.LongWindowMinRequests == 0 {
		s.LongWindowMinRequests = max(def.LongWindowMinRequests, s.MinRequests)
	}
	if s.SustainCycles == 0 {
		s.SustainCycles = def.SustainCycles
	}
	if s.ResolveCycles == 0 {
		s.ResolveCycles = def.ResolveCycles
	}
	if s.Error5xxRateP2 == 0 && s.Error5xxRateP1 == 0 && s.Error5xxMinCount == 0 {
		s.Error5xxEnabled = def.Error5xxEnabled
	}
	if s.Error5xxRateP2 == 0 {
		if s.InterfaceP95ErrorRateP2 > 0 {
			s.Error5xxRateP2 = s.InterfaceP95ErrorRateP2
		} else {
			s.Error5xxRateP2 = def.Error5xxRateP2
		}
	}
	if s.Error5xxRateP1 == 0 {
		if s.InterfaceP95ErrorRateP1 >= s.Error5xxRateP2 {
			s.Error5xxRateP1 = s.InterfaceP95ErrorRateP1
		} else {
			s.Error5xxRateP1 = max(def.Error5xxRateP1, s.Error5xxRateP2)
		}
	}
	if s.Error5xxMinCount == 0 {
		s.Error5xxMinCount = def.Error5xxMinCount
	}
	if s.LatencyIncreaseP2 == 0 && s.LatencyIncreaseP1 == 0 && s.LatencyMinP95Ms == 0 {
		s.LatencyEnabled = def.LatencyEnabled
		s.LatencyP1FloorMs = def.LatencyP1FloorMs
		if s.FluctuationMinDeltaMs > 0 {
			s.LatencyMinDeltaMs = s.FluctuationMinDeltaMs
		} else {
			s.LatencyMinDeltaMs = def.LatencyMinDeltaMs
		}
	}
	if s.LatencyIncreaseP2 == 0 {
		s.LatencyIncreaseP2 = def.LatencyIncreaseP2
	}
	if s.LatencyIncreaseP1 == 0 {
		s.LatencyIncreaseP1 = max(def.LatencyIncreaseP1, s.LatencyIncreaseP2)
	}
	if s.LatencyMinP95Ms == 0 {
		s.LatencyMinP95Ms = def.LatencyMinP95Ms
	}
	if s.LatencyExemptPaths == nil {
		s.LatencyExemptPaths = append([]string(nil), def.LatencyExemptPaths...)
	}
	if s.SlowCancelRateP3 == 0 && s.SlowCancelMinSeconds == 0 && s.SlowCancelMinCount == 0 {
		s.SlowCancelEnabled = def.SlowCancelEnabled
	}
	if s.SlowCancelRateP3 == 0 {
		s.SlowCancelRateP3 = def.SlowCancelRateP3
	}
	if s.SlowCancelMinSeconds == 0 {
		s.SlowCancelMinSeconds = def.SlowCancelMinSeconds
	}
	if s.SlowCancelMinCount == 0 {
		s.SlowCancelMinCount = def.SlowCancelMinCount
	}
	if s.Client4xxRateP3 == 0 && s.Client4xxMinCount == 0 {
		s.Client4xxEnabled = def.Client4xxEnabled
		s.Client4xxIgnore404 = def.Client4xxIgnore404
	}
	if s.Client4xxRateP3 == 0 {
		s.Client4xxRateP3 = def.Client4xxRateP3
	}
	if s.Client4xxMinCount == 0 {
		s.Client4xxMinCount = def.Client4xxMinCount
	}
	s.RuleSchemaVersion = 2
}

// migrateLegacySLASettings 将存量 v1 持久化配置自动迁移为 v2 默认均衡配置，仅保留开关、周期、长窗(>=max(15m, 2*eval))、发布回溯、忽略规则与服务映射。
func migrateLegacySLASettings(legacy MonitorSLASettings, baseCfg *config.AppConfig) MonitorSLASettings {
	out := DefaultMonitorSLASettings(baseCfg)
	out.AlertEnabled = legacy.AlertEnabled
	if legacy.CheckIntervalSeconds > 0 {
		out.CheckIntervalSeconds = legacy.CheckIntervalSeconds
	}
	minLong := max(15, out.EvalWindowMinutes*2)
	if legacy.LongWindowMinutes >= minLong {
		out.LongWindowMinutes = legacy.LongWindowMinutes
	} else if legacy.LongWindowMinutes > 0 {
		out.LongWindowMinutes = minLong
	}
	if legacy.OpsReleaseLookbackHours > 0 {
		out.OpsReleaseLookbackHours = legacy.OpsReleaseLookbackHours
	}
	out.IgnoreWebSocket = legacy.IgnoreWebSocket
	if legacy.WebSocketPaths != nil {
		out.WebSocketPaths = normalizePatternList(legacy.WebSocketPaths)
	}
	if legacy.IgnoredPaths != nil {
		out.IgnoredPaths = normalizePatternList(legacy.IgnoredPaths)
	}
	if legacy.ServiceMappings != nil {
		out.ServiceMappings = normalizeServiceMappings(legacy.ServiceMappings)
	}
	out.UpdatedAt = legacy.UpdatedAt
	out.RuleSchemaVersion = 2
	return out
}

func decodeSLASettingsJSON(raw []byte, baseCfg *config.AppConfig) (MonitorSLASettings, error) {
	var probe struct {
		RuleSchemaVersion int `json:"rule_schema_version"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return MonitorSLASettings{}, err
	}
	if probe.RuleSchemaVersion < 2 {
		var legacy MonitorSLASettings
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return MonitorSLASettings{}, err
		}
		migrated := migrateLegacySLASettings(legacy, baseCfg)
		if err := migrated.ValidateAndNormalize(); err != nil {
			return MonitorSLASettings{}, err
		}
		return migrated, nil
	}
	merged := DefaultMonitorSLASettings(baseCfg)
	if err := json.Unmarshal(raw, &merged); err != nil {
		return MonitorSLASettings{}, err
	}
	if err := merged.ValidateAndNormalize(); err != nil {
		return MonitorSLASettings{}, err
	}
	return merged, nil
}

// ValidateAndNormalize 校验并归一化 SLA v2 运行时配置，拦截非法参数并同步旧版镜像字段
func (s *MonitorSLASettings) ValidateAndNormalize() error {
	if s.RuleSchemaVersion < 2 {
		s.backfillV2Defaults()
	}
	if s.LongWindowMinRequests == 0 {
		s.LongWindowMinRequests = max(100, s.MinRequests)
	}
	if s.OpsReleaseLookbackHours <= 0 {
		s.OpsReleaseLookbackHours = 24
	}

	intChecks := []struct {
		name     string
		val      int
		min, max int
		unit     string
	}{
		{"检测周期", s.CheckIntervalSeconds, 10, 600, " 秒"},
		{"评估时间窗口", s.EvalWindowMinutes, 1, 30, " 分钟"},
		{"基线对比窗口", s.LongWindowMinutes, 5, 1440, " 分钟"},
		{"前一天同时段容差窗口", s.YesterdayPadMinutes, 0, 30, " 分钟"},
		{"连续触发防抖周期", s.SustainCycles, 1, 20, ""},
		{"连续恢复防抖周期", s.ResolveCycles, 1, 20, ""},
		{"发布回溯时长", s.OpsReleaseLookbackHours, 1, 168, " 小时"},
	}
	for _, c := range intChecks {
		if c.val < c.min || c.val > c.max {
			return fmt.Errorf("%s须在 %d~%d%s之间", c.name, c.min, c.max, c.unit)
		}
	}
	if s.LongWindowMinutes < s.EvalWindowMinutes*2 {
		return fmt.Errorf("基线对比窗口（%dm）必须至少为评估窗口（%dm）的 2 倍", s.LongWindowMinutes, s.EvalWindowMinutes)
	}

	uintChecks := []struct {
		name     string
		val      uint64
		min, max uint64
	}{
		{"最小请求数门槛", s.MinRequests, 1, 1000000},
		{"长窗最小请求数", s.LongWindowMinRequests, 1, 10000000},
		{"5xx 最小错误次数", s.Error5xxMinCount, 1, 100000},
		{"慢 499 最小次数", s.SlowCancelMinCount, 1, 100000},
		{"4xx 最小异常次数", s.Client4xxMinCount, 1, 100000},
	}
	for _, c := range uintChecks {
		if c.val < c.min || c.val > c.max {
			return fmt.Errorf("%s须在 %d~%d 之间", c.name, c.min, c.max)
		}
	}

	floatChecks := []struct {
		name      string
		val       float64
		min, max  float64
		openLower bool
		unit      string
	}{
		{"5xx 错误率 P2 阈值", s.Error5xxRateP2, 0, 1.0, true, ""},
		{"5xx 错误率 P1 阈值", s.Error5xxRateP1, 0, 1.0, true, ""},
		{"P95 延迟增幅 P2 阈值", s.LatencyIncreaseP2, 0.10, 10.0, false, ""},
		{"P95 延迟增幅 P1 阈值", s.LatencyIncreaseP1, 0.10, 20.0, false, ""},
		{"P95 延迟最低门槛", s.LatencyMinP95Ms, 100, 60000, false, "ms"},
		{"P95 延迟最小绝对增量", s.LatencyMinDeltaMs, 0, 60000, false, "ms"},
		{"P95 延迟 P1 绝对兜底阈值", s.LatencyP1FloorMs, 0, 120000, false, "ms"},
		{"慢 499 取消率 P3 阈值", s.SlowCancelRateP3, 0, 1.0, true, ""},
		{"慢 499 最小耗时", s.SlowCancelMinSeconds, 0.5, 120, false, "s"},
		{"4xx 异常率 P3 阈值", s.Client4xxRateP3, 0, 1.0, true, ""},
	}
	for _, c := range floatChecks {
		if math.IsNaN(c.val) || math.IsInf(c.val, 0) || c.val > c.max || (c.openLower && c.val <= c.min) || (!c.openLower && c.val < c.min) {
			if c.openLower {
				return fmt.Errorf("%s须在 (0, %.0f%%] 之间", c.name, c.max*100)
			}
			return fmt.Errorf("%s须在 %.2f~%.2f%s 之间", c.name, c.min, c.max, c.unit)
		}
	}
	if s.Error5xxRateP1 < s.Error5xxRateP2 {
		return fmt.Errorf("5xx 错误率 P1 阈值（%.2f%%）不能低于 P2 阈值（%.2f%%）", s.Error5xxRateP1*100, s.Error5xxRateP2*100)
	}
	if s.LatencyIncreaseP1 < s.LatencyIncreaseP2 {
		return fmt.Errorf("P95 延迟增幅 P1 阈值（%.0f%%）不能低于 P2 阈值（%.0f%%）", s.LatencyIncreaseP1*100, s.LatencyIncreaseP2*100)
	}

	s.WebSocketPaths = normalizePatternList(s.WebSocketPaths)
	s.IgnoredPaths = normalizePatternList(s.IgnoredPaths)
	s.LatencyExemptPaths = normalizePatternList(s.LatencyExemptPaths)
	for _, pat := range slices.Concat(s.WebSocketPaths, s.IgnoredPaths, s.LatencyExemptPaths) {
		if strings.Trim(pat, "*") == "" {
			return fmt.Errorf("路径过滤规则 %q 不能仅包含通配符 *", pat)
		}
	}
	s.ServiceMappings = normalizeServiceMappings(s.ServiceMappings)
	s.syncLegacyMirrors()
	return nil
}

func cloneStringSliceNonNil(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return append([]string(nil), in...)
}

func (s MonitorSLASettings) clone() MonitorSLASettings {
	cp := s
	cp.WebSocketPaths = cloneStringSliceNonNil(s.WebSocketPaths)
	cp.IgnoredPaths = cloneStringSliceNonNil(s.IgnoredPaths)
	cp.LatencyExemptPaths = cloneStringSliceNonNil(s.LatencyExemptPaths)
	if len(s.ServiceMappings) == 0 {
		cp.ServiceMappings = []config.ServiceRouteMappingConfig{}
	} else {
		cp.ServiceMappings = append([]config.ServiceRouteMappingConfig(nil), s.ServiceMappings...)
	}
	return cp
}

func normalizePatternList(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		p := strings.TrimSpace(item)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	return out
}

func normalizeServiceMappings(raw []config.ServiceRouteMappingConfig) []config.ServiceRouteMappingConfig {
	if len(raw) == 0 {
		return []config.ServiceRouteMappingConfig{}
	}
	out := make([]config.ServiceRouteMappingConfig, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, m := range raw {
		prefix := strings.TrimSpace(m.PathPrefix)
		svc := strings.TrimSpace(m.Service)
		if prefix == "" || svc == "" {
			continue
		}
		if !strings.HasPrefix(prefix, "/") {
			prefix = "/" + prefix
		}
		if len(prefix) > 1 {
			prefix = strings.TrimRight(prefix, "/")
		}
		if _, exists := seen[prefix]; exists {
			continue
		}
		seen[prefix] = struct{}{}
		out = append(out, config.ServiceRouteMappingConfig{
			PathPrefix:  prefix,
			Service:     svc,
			Deployment:  strings.TrimSpace(m.Deployment),
			Description: strings.TrimSpace(m.Description),
		})
	}
	return out
}
