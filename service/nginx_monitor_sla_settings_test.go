package service

import (
	"github.com/yunzck8s/KubeZhiwei/config"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMatchWSPathWildcardsAndBoundaries(t *testing.T) {
	patterns := DefaultWebSocketPaths // ["/ws", "*/ws/*", "*/websocket*", "/socket.io/*"]

	cases := []struct {
		path string
		want bool
	}{
		{"/ws", true},
		{"/WS?token=abc", true},
		{"/api/v1/ws/notify", true},
		{"/chat/ws/room1", true},
		{"/gw/websocket", true},
		{"/gw/websocket/v2/connect", true},
		{"/socket.io/EIO=4&transport=websocket", true},
		// 边界保护：非 WebSocket 正常业务接口绝不能误杀
		{"/ws-config", false},
		{"/api/news/list", false},
		{"/api/v1/orders", false},
		{"/socket.io", false},
		{"", false},
	}

	for _, tc := range cases {
		if got := MatchWSPath(tc.path, patterns); got != tc.want {
			t.Errorf("MatchWSPath(%q) = %v, 期望 %v", tc.path, got, tc.want)
		}
	}
}

func TestBuildWSExcludeSQLEscapesSpecialLikeChars(t *testing.T) {
	// 包含 SQL LIKE 特殊元字符 %、_、\ 以及连续 *
	patterns := []string{"/ws", "**/*_ws%test\\v1*"}
	clause, args := BuildWSExcludeSQL("path", true, true, patterns)

	if !strings.Contains(clause, "status != 101") {
		t.Fatalf("原始表 WS 过滤必须包含 status != 101，实际: %s", clause)
	}
	if !strings.Contains(clause, "lower(path) != ?") || !strings.Contains(clause, "lower(path) NOT LIKE ?") {
		t.Fatalf("WS SQL 子句不完整: %s", clause)
	}
	if len(args) != 2 {
		t.Fatalf("预期 2 个绑定参数，实际 %d: %v", len(args), args)
	}
	if args[0] != "/ws" {
		t.Errorf("精确路径参数错误: %v", args[0])
	}
	wantEscaped := "%/%\\_ws\\%test\\\\v1%"
	if args[1] != wantEscaped {
		t.Errorf("SQL LIKE 特殊字符转义错误: got %q, want %q", args[1], wantEscaped)
	}

	// 关闭开关时返回空子句与空参数
	emptyClause, emptyArgs := BuildWSExcludeSQL("path", true, false, patterns)
	if emptyClause != "" || len(emptyArgs) != 0 {
		t.Errorf("关闭 IgnoreWebSocket 时应返回空子句，得到 (%q, %v)", emptyClause, emptyArgs)
	}
}

func TestMonitorSLASettingsValidateAndPersistHotReload(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "sla_settings.json")
	mgr := NewSLASettingsManager(nil, fp)

	var notified atomic.Int32
	mgr.OnChange(func(s MonitorSLASettings) {
		notified.Add(1)
	})

	// 1. 默认配置合法（v2 均衡默认）
	def := mgr.GetLocal()
	if def.RuleSchemaVersion != 2 || !def.IgnoreWebSocket || def.EvalWindowMinutes != 10 || def.ShortWindowMinutes != 10 || def.LongWindowMinutes != 60 || def.MinRequests != 50 || def.SustainCycles != 5 || def.ResolveCycles != 5 || def.LatencyMinP95Ms != 3000 || def.LatencyMinDeltaMs != 2000 || def.LatencyP1FloorMs != 10000 {
		t.Fatalf("默认配置不符合预期: %+v", def)
	}
	if !def.Error5xxEnabled || !def.LatencyEnabled || !def.SlowCancelEnabled || !def.Client4xxEnabled || !def.Client4xxIgnore404 {
		t.Fatalf("v2 四规则默认开关不符合预期: %+v", def)
	}

	// 2. 非法边界：P1 阈值低于 P2 阈值应拒绝
	bad := def
	bad.Error5xxRateP2 = 0.05
	bad.Error5xxRateP1 = 0.03
	if _, err := mgr.UpdateLocal(bad); err == nil {
		t.Fatal("5xx P1 错误率阈值小于 P2 阈值时应校验失败")
	}
	badLat := def
	badLat.LatencyIncreaseP2 = 2.0
	badLat.LatencyIncreaseP1 = 1.0
	if _, err := mgr.UpdateLocal(badLat); err == nil {
		t.Fatal("延迟 P1 阈值小于 P2 阈值时应校验失败")
	}

	// 3. 非法边界：长窗不足评估窗 2 倍应拒绝
	badWin := def
	badWin.EvalWindowMinutes = 10
	badWin.LongWindowMinutes = 15
	if _, err := mgr.UpdateLocal(badWin); err == nil {
		t.Fatal("长窗小于评估窗 2 倍时应校验失败")
	}

	// 4. 合法更新：持久化落盘 + 回调唤醒 + 新实例读取一致
	next := def
	next.AlertEnabled = true
	next.EvalWindowMinutes = 15
	next.LongWindowMinutes = 60
	next.LatencyP1FloorMs = 0
	next.WebSocketPaths = []string{"/ws", "*/realtime/*"}
	next.ServiceMappings = []config.ServiceRouteMappingConfig{
		{PathPrefix: "api/order/", Service: "order-service", Deployment: "order-deploy"},
	}
	saved, err := mgr.UpdateLocal(next)
	if err != nil {
		t.Fatalf("合法配置保存失败: %v", err)
	}
	if notified.Load() != 1 {
		t.Fatalf("OnChange 应被触发 1 次，实际 %d", notified.Load())
	}
	if saved.ShortWindowMinutes != 15 {
		t.Fatalf("ShortWindowMinutes 应镜像同步为 EvalWindowMinutes=15，实际 %d", saved.ShortWindowMinutes)
	}
	// 前缀应自动归一化补齐前导 / 并去除尾部 /
	if len(saved.ServiceMappings) != 1 || saved.ServiceMappings[0].PathPrefix != "/api/order" {
		t.Fatalf("ServiceMappings 归一化不符: %+v", saved.ServiceMappings)
	}

	mgrReloaded := NewSLASettingsManager(nil, fp)
	reloaded := mgrReloaded.GetLocal()
	if !reloaded.AlertEnabled || reloaded.EvalWindowMinutes != 15 || reloaded.LatencyP1FloorMs != 0 || len(reloaded.WebSocketPaths) != 2 {
		t.Fatalf("重新加载持久化文件后配置不一致: %+v", reloaded)
	}
}

func TestMonitorSLASettingsIgnoredPathsAndBuildExcludeSQL(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "sla_ignored.json")
	mgr := NewSLASettingsManager(nil, fp)

	def := mgr.GetLocal()
	if def.IgnoredPaths == nil || len(def.IgnoredPaths) != 0 {
		t.Fatalf("默认 IgnoredPaths 应为非 nil 空切片，实际: %#v", def.IgnoredPaths)
	}

	// 纯通配符 * 或 ** 必须被拒绝
	for _, invalid := range []string{"*", "**"} {
		bad := def
		bad.IgnoredPaths = []string{invalid}
		if _, err := mgr.UpdateLocal(bad); err == nil {
			t.Fatalf("纯通配符 %q 应校验失败", invalid)
		}
		badWS := def
		badWS.WebSocketPaths = []string{invalid}
		if _, err := mgr.UpdateLocal(badWS); err == nil {
			t.Fatalf("WebSocketPaths 纯通配符 %q 应校验失败", invalid)
		}
	}

	// 大小写不敏感去重与热重载持久化
	next := def
	next.IgnoredPaths = []string{" /ossProxy/* ", "/OSSPROXY/*", "*/healthz"}
	saved, err := mgr.UpdateLocal(next)
	if err != nil {
		t.Fatalf("保存 IgnoredPaths 失败: %v", err)
	}
	wantIgnored := []string{"/ossProxy/*", "*/healthz"}
	if !reflect.DeepEqual(saved.IgnoredPaths, wantIgnored) {
		t.Fatalf("IgnoredPaths 归一化结果不符: got %#v, want %#v", saved.IgnoredPaths, wantIgnored)
	}

	reloaded := NewSLASettingsManager(nil, fp).GetLocal()
	if !reflect.DeepEqual(reloaded.IgnoredPaths, wantIgnored) {
		t.Fatalf("持久化重载后 IgnoredPaths 不符: got %#v, want %#v", reloaded.IgnoredPaths, wantIgnored)
	}

	// IgnoreWebSocket=true: 合并 WebSocketPaths 与 IgnoredPaths 且包含 status != 101
	if !reloaded.IsPathExcluded("/ossProxy/media/graph/HLS/%E7%94%B5%E7%9F%B31") {
		t.Fatal("IsPathExcluded 应命中 /ossProxy/* 无后缀路径")
	}
	if !reloaded.IsPathExcluded("/OSSPROXY/foo/bar.jpg?x=1") {
		t.Fatal("IsPathExcluded 应大小写不敏感匹配并剥离 query")
	}
	if !reloaded.IsPathExcluded("/api/ws/stream") {
		t.Fatal("IgnoreWebSocket=true 时应同时命中默认 WS 路径")
	}
	clause, args := reloaded.BuildExcludeSQL("path", true)
	if !strings.Contains(clause, "status != 101") || !strings.Contains(clause, "lower(path) NOT LIKE ?") {
		t.Fatalf("BuildExcludeSQL 子句不符合预期: %s", clause)
	}
	wantArgs := []any{"/ws", "%/ws/%", "%/websocket%", "/socket.io/%", "/ossproxy/%", "%/healthz"}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("BuildExcludeSQL 参数不符: got %#v, want %#v", args, wantArgs)
	}

	// IgnoreWebSocket=false: 停用 WS 规则与 101 检查，但 IgnoredPaths 仍独立生效
	wsOff := reloaded
	wsOff.IgnoreWebSocket = false
	if wsOff.IsPathExcluded("/api/ws/stream") {
		t.Fatal("IgnoreWebSocket=false 时不应再排除 WS 路径")
	}
	if !wsOff.IsPathExcluded("/ossProxy/media/graph/HLS/%E7%94%B5%E7%9F%B31") {
		t.Fatal("IgnoreWebSocket=false 时 IgnoredPaths 仍必须独立生效")
	}
	offClause, offArgs := wsOff.BuildExcludeSQL("path", true)
	if strings.Contains(offClause, "status != 101") {
		t.Fatalf("IgnoreWebSocket=false 时不应包含 status != 101: %s", offClause)
	}
	if !reflect.DeepEqual(offArgs, []any{"/ossproxy/%", "%/healthz"}) {
		t.Fatalf("IgnoreWebSocket=false 时 BuildExcludeSQL 参数不符: got %#v", offArgs)
	}
}

func TestMonitorSLASettingsLatencyExemptAndLegacyConfigGuard(t *testing.T) {
	// 1. 旧版 Helm v1 配置字段（short=1, delta=50, resolve=2, min_requests=30）不得覆盖 v2 默认值
	v1Cfg := &config.AppConfig{
		NginxAlert: config.NginxAlertConfig{
			Enabled:               true,
			CheckInterval:         45,
			ShortWindowMinutes:    1,
			LongWindowMinutes:     90,
			FluctuationMinDeltaMs: 50,
			ResolveCycles:         2,
			MinRequests:           30,
		},
	}
	s := DefaultMonitorSLASettings(v1Cfg)
	if !s.AlertEnabled || s.CheckIntervalSeconds != 45 || s.LongWindowMinutes != 90 {
		t.Fatalf("应继承 Enabled/CheckInterval/LongWindowMinutes(>=15): %+v", s)
	}
	if s.EvalWindowMinutes != 10 || s.MinRequests != 50 || s.LatencyMinDeltaMs != 2000 || s.ResolveCycles != 5 {
		t.Fatalf("旧版 v1 配置不得覆盖 v2 均衡默认值: %+v", s)
	}

	// 2. IsLatencyExemptPath 与 BuildLatencyExemptCondSQL
	if !s.IsLatencyExemptPath("/mainApi/system/tempOss/uploadFile") || !s.IsLatencyExemptPath("/api/report/EXPORT") {
		t.Fatal("默认 LatencyExemptPaths 应命中 *oss* 与 *export*")
	}
	if s.IsLatencyExemptPath("/api/v1/orders/create") {
		t.Fatal("普通业务接口不应被延迟豁免")
	}
	cond, args := s.BuildLatencyExemptCondSQL("path")
	wantCond := "(lower(path) NOT LIKE ? AND lower(path) NOT LIKE ? AND lower(path) NOT LIKE ? AND lower(path) NOT LIKE ?)"
	if cond != wantCond || !reflect.DeepEqual(args, []any{"%oss%", "%upload%", "%download%", "%export%"}) {
		t.Fatalf("BuildLatencyExemptCondSQL 不符: cond=%q args=%#v", cond, args)
	}

	s.LatencyExemptPaths = nil
	emptyCond, emptyArgs := s.BuildLatencyExemptCondSQL("path")
	if emptyCond != "1" || len(emptyArgs) != 0 {
		t.Fatalf("空 LatencyExemptPaths 应返回 (\"1\", nil), 实际 (%q, %#v)", emptyCond, emptyArgs)
	}
}
