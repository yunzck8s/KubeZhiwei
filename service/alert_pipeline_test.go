package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/prometheus/alertmanager/template"
)

func newTestPipeline(t *testing.T, repeat time.Duration, rules []*inhibitRule) *AlertPipeline {
	t.Helper()
	dir := t.TempDir()
	silences, err := NewSilenceStore(filepath.Join(dir, "silences.json"))
	if err != nil {
		t.Fatalf("创建静默存储失败: %v", err)
	}
	return &AlertPipeline{
		states:           make(map[string]*alertState),
		cycleSets:        make(map[string]map[string]struct{}),
		recentlyResolved: make(map[string]*alertState),
		statesFile:       filepath.Join(dir, "alert_states.json"),
		silences:         silences,
		inhibitRules:     rules,
		repeatInterval:   repeat,
	}
}

func mkAlert(labels map[string]string) template.Alert {
	kv := template.KV{}
	for k, v := range labels {
		kv[k] = v
	}
	return template.Alert{Status: "firing", Labels: kv, StartsAt: time.Now()}
}

func TestParseMatcher(t *testing.T) {
	cases := []struct {
		expr    string
		labels  map[string]string
		matched bool
	}{
		{"severity=critical", map[string]string{"severity": "critical"}, true},
		{"severity=critical", map[string]string{"severity": "warning"}, false},
		{"severity!=critical", map[string]string{"severity": "warning"}, true},
		{"path=~/api/.*", map[string]string{"path": "/api/user"}, true},
		{"path=~/api/.*", map[string]string{"path": "/health"}, false},
		{"path!~/api/.*", map[string]string{"path": "/health"}, true},
		// 正则全串锚定：部分匹配不算命中
		{"path=~api", map[string]string{"path": "/api/user"}, false},
		// 标签缺失按空串处理
		{"foo=", map[string]string{}, true},
	}
	for _, c := range cases {
		m, err := ParseMatcher(c.expr)
		if err != nil {
			t.Fatalf("解析 %q 失败: %v", c.expr, err)
		}
		if got := m.Matches(c.labels); got != c.matched {
			t.Errorf("%q 对 %v 期望 %v 得到 %v", c.expr, c.labels, c.matched, got)
		}
	}

	if _, err := ParseMatcher("no-operator"); err == nil {
		t.Error("无操作符表达式应解析失败")
	}
	if _, err := ParseMatcher("a=~[invalid"); err == nil {
		t.Error("非法正则应解析失败")
	}
}

func TestSilenceStorePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "silences.json")
	st, err := NewSilenceStore(path)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	m, _ := ParseMatcher("path=/api/foo")
	id, err := st.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
		Comment:  "发版静默",
	})
	if err != nil {
		t.Fatalf("新增静默失败: %v", err)
	}

	// 重新加载验证持久化
	st2, err := NewSilenceStore(path)
	if err != nil {
		t.Fatalf("重新加载失败: %v", err)
	}
	if len(st2.List()) != 1 {
		t.Fatalf("期望 1 条静默，得到 %d", len(st2.List()))
	}
	if !st2.IsSilenced(map[string]string{"path": "/api/foo"}, time.Now()) {
		t.Error("重载后静默应仍然命中")
	}
	if st2.IsSilenced(map[string]string{"path": "/api/bar"}, time.Now()) {
		t.Error("不匹配的标签不应被静默")
	}

	// 删除后不再命中
	if err := st2.Delete(id); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if st2.IsSilenced(map[string]string{"path": "/api/foo"}, time.Now()) {
		t.Error("删除后不应再命中")
	}
}

func TestSilenceExpiry(t *testing.T) {
	st, _ := NewSilenceStore(filepath.Join(t.TempDir(), "s.json"))
	m, _ := ParseMatcher("a=b")
	now := time.Now()
	if _, err := st.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		StartsAt: now.Add(-2 * time.Hour),
		EndsAt:   now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("新增失败: %v", err)
	}
	if st.IsSilenced(map[string]string{"a": "b"}, now) {
		t.Error("已过期静默不应命中")
	}
}

func TestPipelineDedupAndRepeat(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "X", "path": "/p"})

	if got := p.ProcessCycle("t", []template.Alert{a}); len(got) != 1 {
		t.Fatalf("首发应发送，得到 %d 条", len(got))
	}
	if got := p.ProcessCycle("t", []template.Alert{a}); len(got) != 0 {
		t.Fatalf("重复间隔内不应重发，得到 %d 条", len(got))
	}

	// 手动回拨 lastNotified 模拟超过重复间隔
	for _, s := range p.states {
		s.lastNotified = time.Now().Add(-2 * time.Hour)
	}
	if got := p.ProcessCycle("t", []template.Alert{a}); len(got) != 1 {
		t.Fatalf("超过重复间隔应重发，得到 %d 条", len(got))
	}
}

func TestPipelineResolvedOnCycleDisappear(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "X", "path": "/p"})

	p.ProcessCycle("t", []template.Alert{a})
	got := p.ProcessCycle("t", nil)
	if len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("告警消失应生成 resolved，得到 %+v", got)
	}
	// 恢复后再次异常 → 重新首发
	if got := p.ProcessCycle("t", []template.Alert{a}); len(got) != 1 || got[0].Status != "firing" {
		t.Fatalf("恢复后再次异常应重新首发，得到 %+v", got)
	}
}

func TestPipelineResolvedPassthrough(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "X"})

	p.Process([]template.Alert{a})

	r := a
	r.Status = "resolved"
	r.EndsAt = time.Now()
	if got := p.Process([]template.Alert{r}); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("push 源 resolved 应透传，得到 %+v", got)
	}
	// 未曾发送过的告警的 resolved 应被丢弃
	unknown := mkAlert(map[string]string{"alertname": "Y"})
	unknown.Status = "resolved"
	if got := p.Process([]template.Alert{unknown}); len(got) != 0 {
		t.Fatalf("未知指纹的 resolved 应丢弃，得到 %+v", got)
	}
}

func TestPipelineSilence(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	m, _ := ParseMatcher("path=/p")
	if _, err := p.silences.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("新增静默失败: %v", err)
	}

	a := mkAlert(map[string]string{"alertname": "X", "path": "/p"})
	if got := p.ProcessCycle("t", []template.Alert{a}); len(got) != 0 {
		t.Fatalf("被静默的告警不应发送，得到 %d 条", len(got))
	}
	// 静默期间从未发送过 firing → 消失时也不应发送 resolved
	if got := p.ProcessCycle("t", nil); len(got) != 0 {
		t.Fatalf("未发送过 firing 的告警不应发送 resolved，得到 %d 条", len(got))
	}
}

func TestPipelineInhibition(t *testing.T) {
	rules, err := compileInhibitRules(nil) // 内置默认规则
	if err != nil {
		t.Fatalf("编译默认抑制规则失败: %v", err)
	}
	p := newTestPipeline(t, time.Hour, rules)

	critical := mkAlert(map[string]string{
		"alertname": "可用率过低", "severity": "critical",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})
	warning := mkAlert(map[string]string{
		"alertname": "P95延迟环比骤增", "severity": "warning",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})
	otherPathWarning := mkAlert(map[string]string{
		"alertname": "P95延迟环比骤增", "severity": "warning",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/q",
	})

	got := p.ProcessCycle("t", []template.Alert{critical, warning, otherPathWarning})
	if len(got) != 2 {
		t.Fatalf("期望发送 2 条（critical + 不同 path 的 warning），得到 %d 条", len(got))
	}
	for _, a := range got {
		if a.Labels["severity"] == "warning" && a.Labels["path"] == "/p" {
			t.Error("同 instance+path 的 warning 应被 critical 抑制")
		}
	}

	// 仅 warning 自身不应被自己抑制
	p2 := newTestPipeline(t, time.Hour, rules)
	if got := p2.ProcessCycle("t", []template.Alert{warning}); len(got) != 1 {
		t.Fatalf("无 critical 时 warning 不应被抑制，得到 %d 条", len(got))
	}
}

// 被人工静默的 critical 告警不应再作为抑制源压制同接口未静默的 warning 告警
func TestPipelineSilencedAlertDoesNotInhibit(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	p := newTestPipeline(t, time.Hour, rules)
	m, _ := ParseMatcher("alertname=可用率快速燃烧")
	if _, err := p.silences.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	critical := mkAlert(map[string]string{
		"alertname": "可用率快速燃烧", "severity": "critical",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})
	warning := mkAlert(map[string]string{
		"alertname": "P95延迟环比骤增", "severity": "warning",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})

	got := p.ProcessCycle("t", []template.Alert{critical, warning})
	if len(got) != 1 || got[0].Labels["alertname"] != "P95延迟环比骤增" {
		t.Fatalf("critical 被静默时不应抑制同接口 warning，得到 %+v", got)
	}
}

func TestSplitAlertsByStatus(t *testing.T) {
	f := mkAlert(map[string]string{"a": "1"})
	r := mkAlert(map[string]string{"a": "2"})
	r.Status = "resolved"
	firing, resolved := SplitAlertsByStatus([]template.Alert{f, r})
	if len(firing) != 1 || len(resolved) != 1 {
		t.Fatalf("拆分错误: firing=%d resolved=%d", len(firing), len(resolved))
	}
}

func TestActiveAlerts(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("编译默认抑制规则失败: %v", err)
	}
	p := newTestPipeline(t, time.Hour, rules)

	critical := mkAlert(map[string]string{
		"alertname": "可用率过低", "severity": "critical",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})
	inhibited := mkAlert(map[string]string{
		"alertname": "P95延迟环比骤增", "severity": "warning",
		"alert_type": "nginx_performance", "instance": "a.com", "path": "/p",
	})
	silencedAlert := mkAlert(map[string]string{
		"alertname": "Y", "severity": "info", "path": "/q",
	})
	m, _ := ParseMatcher("alertname=Y")
	if _, err := p.silences.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("新增静默失败: %v", err)
	}

	p.ProcessCycle("t", []template.Alert{critical, inhibited, silencedAlert})

	views := p.ActiveAlerts()
	if len(views) != 3 {
		t.Fatalf("期望 3 条触发中告警，得到 %d", len(views))
	}
	// 严重度排序：critical 在最前
	if views[0].Labels["severity"] != "critical" {
		t.Errorf("首条应为 critical，得到 %s", views[0].Labels["severity"])
	}
	byName := map[string]ActiveAlertView{}
	for _, v := range views {
		byName[v.Labels["alertname"]] = v
	}
	if byName["可用率过低"].Status != "firing" {
		t.Errorf("critical 状态应为 firing，得到 %s", byName["可用率过低"].Status)
	}
	if byName["P95延迟环比骤增"].Status != "inhibited" {
		t.Errorf("被抑制告警状态应为 inhibited，得到 %s", byName["P95延迟环比骤增"].Status)
	}
	if byName["Y"].Status != "silenced" {
		t.Errorf("被静默告警状态应为 silenced，得到 %s", byName["Y"].Status)
	}
	if byName["可用率过低"].StartsAt.IsZero() || !byName["可用率过低"].Notified {
		t.Error("firing 告警应有 StartsAt 且已发送")
	}

	// resolved 后从列表消失
	p.ProcessCycle("t", []template.Alert{critical, inhibited})
	if got := len(p.ActiveAlerts()); got != 2 {
		t.Errorf("resolved 后期望 2 条，得到 %d", got)
	}
}

// P2 自动分诊钩子：首次实际通知时触发；去重/静默不触发；resolve 后再次 firing 重新触发
func TestPipelineOnNewFiringHook(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	var got []template.Alert
	p.SetOnNewFiring(func(a template.Alert) { got = append(got, a) })

	a := mkAlert(map[string]string{"alertname": "A", "instance": "x"})
	if out := p.Process([]template.Alert{a}); len(out) != 1 || len(got) != 1 {
		t.Fatalf("首次 firing 应通知并触发钩子: out=%d hook=%d", len(out), len(got))
	}

	// 重复间隔内同告警去重，不触发钩子
	if out := p.Process([]template.Alert{a}); len(out) != 0 || len(got) != 1 {
		t.Fatalf("重复间隔内应去重: out=%d hook=%d", len(out), len(got))
	}

	// resolve 后再次 firing：重新触发
	p.Process([]template.Alert{{Status: "resolved", Labels: a.Labels}})
	if out := p.Process([]template.Alert{a}); len(out) != 1 || len(got) != 2 {
		t.Fatalf("resolve 后再 firing 应重新触发: out=%d hook=%d", len(out), len(got))
	}
}

// 静默中的告警不触发钩子
func TestPipelineOnNewFiringSilenced(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	m, err := ParseMatcher("alertname=B")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.silences.Add(&Silence{Matchers: []*LabelMatcher{m}, EndsAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	hookCount := 0
	p.SetOnNewFiring(func(template.Alert) { hookCount++ })
	if out := p.Process([]template.Alert{mkAlert(map[string]string{"alertname": "B"})}); len(out) != 0 || hookCount != 0 {
		t.Fatalf("静默告警不应通知也不应触发钩子: out=%d hook=%d", len(out), hookCount)
	}
}

// onResolved 钩子：已通知告警恢复时触发（startsAt 恢复为 firstSeen）；未通知过的 resolved 不触发
func TestPipelineOnResolvedHook(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	var got []template.Alert
	p.SetOnResolved(func(a template.Alert) { got = append(got, a) })

	a := mkAlert(map[string]string{"alertname": "A", "path": "/x"})
	p.Process([]template.Alert{a})

	r := a
	r.Status = "resolved"
	r.StartsAt = time.Time{} // 模拟 alertmanager resolved：startsAt 可能丢失，管道应恢复 firstSeen
	p.Process([]template.Alert{r})
	if len(got) != 1 {
		t.Fatalf("已通知告警恢复应触发钩子: %d", len(got))
	}
	if got[0].Status != "resolved" || got[0].StartsAt.IsZero() {
		t.Fatalf("钩子告警应为 resolved 且 startsAt 已恢复: %+v", got[0])
	}

	// 未通知过的 resolved 不触发
	unknown := mkAlert(map[string]string{"alertname": "Z"})
	unknown.Status = "resolved"
	p.Process([]template.Alert{unknown})
	if len(got) != 1 {
		t.Fatalf("未知指纹的 resolved 不应触发钩子: %d", len(got))
	}
}

// 告警已发送过 firing 后再被临时静默（压制持续期间重复提醒）：恢复时仍应发出 resolved 通知并触发钩子，实现消息闭环
func TestPipelineOnResolvedHookSilencedAfterFiring(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "B"})
	p.Process([]template.Alert{a}) // 先通知 firing

	m, err := ParseMatcher("alertname=B")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.silences.Add(&Silence{Matchers: []*LabelMatcher{m}, EndsAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	hookCount := 0
	p.SetOnResolved(func(template.Alert) { hookCount++ })
	r := a
	r.Status = "resolved"
	out := p.Process([]template.Alert{r})
	if len(out) != 1 || out[0].Status != "resolved" {
		t.Fatalf("已通知过的告警在临时静默期内恢复仍应发送 resolved 通知以实现闭环: %+v", out)
	}
	if hookCount != 1 {
		t.Fatalf("恢复钩子应触发: %d", hookCount)
	}
}

// AM 源指纹稳定化：推送自带 fingerprint 时以它为键，firing/resolved 间 labels 变化（如运行时注入
// 的 project 标签时有时无）不影响 resolved 匹配——复现线上 resolved 被丢弃导致告警残留的场景
func TestPipelineAMFingerprintStableAcrossLabelInjection(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)

	firing := mkAlert(map[string]string{"alertname": "X", "severity": "warning", "project": "P1"})
	firing.Fingerprint = "abc123"
	if got := p.Process([]template.Alert{firing}); len(got) != 1 {
		t.Fatalf("首发应发送，得到 %d 条", len(got))
	}

	// resolved 到达时 project 标签注入失败（缓存过期）→ labels 不同，但 AM fingerprint 一致
	resolved := mkAlert(map[string]string{"alertname": "X", "severity": "warning"})
	resolved.Fingerprint = "abc123"
	resolved.Status = "resolved"
	if got := p.Process([]template.Alert{resolved}); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("labels 变化的 resolved 仍应匹配，得到 %+v", got)
	}
	if got := len(p.ActiveAlerts()); got != 0 {
		t.Fatalf("resolved 后应从触发中消失，剩 %d 条", got)
	}
}

// 无 AM 指纹的内部源告警：labels 哈希键剔除运行时注入标签
func TestAlertKeyStripsInjectedLabels(t *testing.T) {
	a := mkAlert(map[string]string{"alertname": "X", "path": "/p"})
	withProject := mkAlert(map[string]string{"alertname": "X", "path": "/p", "project": "P1"})
	if alertKey(a) != alertKey(withProject) {
		t.Errorf("project 注入标签不应影响告警键: %s != %s", alertKey(a), alertKey(withProject))
	}
	am := a
	am.Fingerprint = "deadbeef"
	if got := alertKey(am); got != "am:deadbeef" {
		t.Errorf("AM 指纹应优先且带 am: 前缀，得到 %s", got)
	}
}

// 对账：本地 AM 源状态不在 AM active 集合中时清理；内部源（lh: 键）不受影响
func TestReconcileAM(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	var resolvedHook []template.Alert
	p.SetOnResolved(func(a template.Alert) { resolvedHook = append(resolvedHook, a) })

	amAlert := mkAlert(map[string]string{"alertname": "AM1"})
	amAlert.Fingerprint = "fp-alive"
	amGone := mkAlert(map[string]string{"alertname": "AM2"})
	amGone.Fingerprint = "fp-gone"
	internal := mkAlert(map[string]string{"alertname": "NginxSLO"})
	p.Process([]template.Alert{amAlert, amGone})
	p.ProcessCycle("nginx", []template.Alert{internal})

	// AM 侧只剩 fp-alive；fp-gone 与内部源的对账无关
	removed := p.ReconcileAM(map[string]struct{}{"fp-alive": {}}, time.Now())
	if removed != 1 {
		t.Fatalf("应清理 1 条，实际 %d", removed)
	}
	views := p.ActiveAlerts()
	names := map[string]bool{}
	for _, v := range views {
		names[v.Labels["alertname"]] = true
	}
	if names["AM2"] {
		t.Error("AM 侧已不存在的告警应被清理")
	}
	if !names["AM1"] || !names["NginxSLO"] {
		t.Errorf("AM 侧仍存在的告警与内部源告警不应被清理: %v", names)
	}
	if len(resolvedHook) != 1 || resolvedHook[0].Labels["alertname"] != "AM2" {
		t.Fatalf("对账清理应触发一次恢复钩子: %+v", resolvedHook)
	}
}

// 宽限期对账与预热：防止 60s 对账抢跑吞掉 AM 5m group_interval 的 resolved webhook；
// 超时未收到 webhook 时由对账兜底产出 resolved 通知。
func TestReconcileAMWithGraceAndSeed(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	now := time.Now()

	// 1. 预热存量 active 告警（模拟 KubeZhiwei 重启后从 AM /api/v2/alerts 拉取）
	seededAlert := mkAlert(map[string]string{"alertname": "HighCPU", "severity": "critical", "instance": "node-1"})
	seededAlert.Fingerprint = "fp-seed"
	if n := p.SeedAMAlerts([]template.Alert{seededAlert}, now); n != 1 {
		t.Fatalf("期望预热 1 条，实际 %d", n)
	}

	// 2. 告警在 AM 恢复（从 /api/v2/alerts 消失），对账首次发现缺席：宽限期内不删除！
	if got := p.ReconcileAMWithGrace(map[string]struct{}{}, now.Add(time.Minute), 6*time.Minute); len(got) != 0 {
		t.Fatalf("宽限期内对账不应抢跑删除，得到 %+v", got)
	}

	// 3. 2 分钟后 AM 的 group_interval 到期，推送原生 resolved webhook → 正常产出 resolved 通知！
	r := seededAlert
	r.Status = "resolved"
	r.EndsAt = now.Add(3 * time.Minute)
	if got := p.Process([]template.Alert{r}); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("原生 resolved webhook 不应被对账吞掉，得到 %+v", got)
	}

	// 4. 另一条告警的 resolved webhook 丢失，对账超过 6m 宽限期后兜底产出 resolved 通知
	lostAlert := mkAlert(map[string]string{"alertname": "DiskFull", "severity": "warning"})
	lostAlert.Fingerprint = "fp-lost"
	p.Process([]template.Alert{lostAlert})

	t1 := now.Add(10 * time.Minute)
	if got := p.ReconcileAMWithGrace(map[string]struct{}{}, t1, 6*time.Minute); len(got) != 0 {
		t.Fatalf("首次缺席只记时间戳不触发恢复: %+v", got)
	}
	if got := p.ReconcileAMWithGrace(map[string]struct{}{}, t1.Add(7*time.Minute), 6*time.Minute); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("超过宽限期应对账兜底产出 resolved 通知: %+v", got)
	}
}

// 状态持久化与重启恢复：重启前触发的告警在重启后恢复时仍能发出 resolved 通知
func TestPipelineStatePersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.AppConfig{
		AlertPipeline: config.AlertPipelineConfig{
			RepeatInterval: "1h",
			SilencesFile:   filepath.Join(dir, "silences.json"),
			StatesFile:     filepath.Join(dir, "alert_states.json"),
		},
	}
	saved := AlertPipe
	defer func() { AlertPipe = saved }()

	if err := InitAlertPipeline(cfg); err != nil {
		t.Fatal(err)
	}
	amAlert := mkAlert(map[string]string{"alertname": "PodCrash", "severity": "critical"})
	amAlert.Fingerprint = "fp-persist"
	cycAlert := mkAlert(map[string]string{"alertname": "异常流量告警", "domain": "a.com", "top_path": "/dl"})

	if got := AlertPipe.Process([]template.Alert{amAlert}); len(got) != 1 {
		t.Fatalf("AM 首发应发送: %d", len(got))
	}
	if got := AlertPipe.ProcessCycle("traffic", []template.Alert{cycAlert}); len(got) != 1 {
		t.Fatalf("Cycle 首发应发送: %d", len(got))
	}

	// 模拟进程重启：重新初始化 AlertPipeline
	if err := InitAlertPipeline(cfg); err != nil {
		t.Fatal(err)
	}
	if got := len(AlertPipe.ActiveAlerts()); got != 2 {
		t.Fatalf("重启后应恢复 2 条活动告警，实际 %d", got)
	}

	// 重启后收到 AM resolved 及流量恢复：均应正常产出 resolved 通知
	amResolved := amAlert
	amResolved.Status = "resolved"
	if got := AlertPipe.Process([]template.Alert{amResolved}); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("重启后 AM resolved 应正常通知，得到 %+v", got)
	}
	if got := AlertPipe.ProcessCycle("traffic", nil); len(got) != 1 || got[0].Status != "resolved" {
		t.Fatalf("重启后周期告警恢复应正常通知，得到 %+v", got)
	}
}

// 渠道发送全部失败时回滚状态，确保下次重试能够再次发送 firing 与 resolved
func TestPipelineRollbackOnSendFailure(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "NetErr", "path": "/api"})

	// 1. firing 发送失败回滚 → 下次重试仍能产出 firing
	out := p.ProcessCycle("nginx", []template.Alert{a})
	if len(out) != 1 {
		t.Fatalf("首发应产出 1 条: %d", len(out))
	}
	p.Rollback("nginx", out)
	if retry := p.ProcessCycle("nginx", []template.Alert{a}); len(retry) != 1 || retry[0].Status != "firing" {
		t.Fatalf("firing 回滚后下轮应重新产出 firing，得到 %+v", retry)
	}

	// 2. resolved 发送失败回滚 → 下次周期检测仍能重新产出 resolved
	resOut := p.ProcessCycle("nginx", nil)
	if len(resOut) != 1 || resOut[0].Status != "resolved" {
		t.Fatalf("消失应产出 resolved: %+v", resOut)
	}
	p.Rollback("nginx", resOut)
	if retryRes := p.ProcessCycle("nginx", nil); len(retryRes) != 1 || retryRes[0].Status != "resolved" {
		t.Fatalf("resolved 回滚后下轮应重新产出 resolved，得到 %+v", retryRes)
	}
}

// 手动恢复：按键删除状态并触发恢复钩子；未知键返回 false
func TestResolveByKey(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	hookCount := 0
	p.SetOnResolved(func(template.Alert) { hookCount++ })

	a := mkAlert(map[string]string{"alertname": "X"})
	p.Process([]template.Alert{a})
	key := p.ActiveAlerts()[0].Fingerprint

	if !p.ResolveByKey(key) {
		t.Fatal("存在的键应恢复成功")
	}
	if len(p.ActiveAlerts()) != 0 {
		t.Fatal("恢复后应从触发中消失")
	}
	if hookCount != 1 {
		t.Fatalf("手动恢复应触发恢复钩子: %d", hookCount)
	}
	if p.ResolveByKey(key) {
		t.Error("重复恢复应返回 false")
	}
	if p.ResolveByKey("am:nonexistent") {
		t.Error("未知键应返回 false")
	}
}

func TestActiveAlertsExposesSilencedByAndInhibitedBy(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	p := newTestPipeline(t, time.Hour, rules)
	m, err := ParseMatcher("alertname=SilencedAlert")
	if err != nil {
		t.Fatal(err)
	}
	silID, err := p.silences.Add(&Silence{
		Matchers:  []*LabelMatcher{m},
		EndsAt:    time.Now().Add(2 * time.Hour),
		CreatedBy: "sre-oncall",
		Comment:   "发版变更窗口",
	})
	if err != nil {
		t.Fatal(err)
	}

	silencedAlert := mkAlert(map[string]string{"alertname": "SilencedAlert", "severity": "warning", "service": "order-svc"})
	critNginx := mkAlert(map[string]string{
		"alertname":  "P99 响应延迟超标",
		"alert_type": "nginx_performance",
		"severity":   "critical",
		"instance":   "api.example.com",
		"path":       "/v1/pay",
	})
	warnNginx := mkAlert(map[string]string{
		"alertname":  "P95 响应延迟超标",
		"alert_type": "nginx_performance",
		"severity":   "warning",
		"instance":   "api.example.com",
		"path":       "/v1/pay",
	})

	p.Process([]template.Alert{silencedAlert, critNginx, warnNginx})

	views := p.ActiveAlerts()
	byName := make(map[string]ActiveAlertView, len(views))
	for _, v := range views {
		byName[v.Labels["alertname"]] = v
	}

	sv := byName["SilencedAlert"]
	if sv.Status != "silenced" || sv.SilencedBy == nil || sv.SilencedBy.ID != silID || sv.SilencedBy.CreatedBy != "sre-oncall" || sv.SilencedBy.Comment != "发版变更窗口" {
		t.Fatalf("SilencedAlert 应携带完整 SilencedBy 元数据: %+v", sv)
	}

	iv := byName["P95 响应延迟超标"]
	if iv.Status != "inhibited" || len(iv.InhibitedBy) != 1 || iv.InhibitedBy[0] != "P99 响应延迟超标" {
		t.Fatalf("P95 响应延迟超标应携带 InhibitedBy=[P99 响应延迟超标]: %+v", iv)
	}
}

// 多渠道部分失败：已成功渠道不重复发，未成功渠道重试不被 repeat_interval 吞噬
func TestPipelinePartialChannelFailureAndRetry(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "PodCrashLoop", "namespace": "prod", "service": "order-svc"})

	// 1. 首次触发
	out := p.Process([]template.Alert{a})
	if len(out) != 1 {
		t.Fatalf("首次触发应产出 1 条: %d", len(out))
	}
	key := alertKey(a)

	// 2. 模拟微信成功、飞书失败
	p.RecordPartialDelivery("", out, []string{"wechat"}, []string{"feishu"})
	if !p.IsChannelDelivered(key, "wechat") {
		t.Fatal("wechat 应被标记已送达")
	}
	if p.IsChannelDelivered(key, "feishu") {
		t.Fatal("feishu 失败不应被标记已送达")
	}

	// 3. 5 秒后 Alertmanager 重试推送：不应被 repeat_interval 吞噬！
	retryOut := p.Process([]template.Alert{a})
	if len(retryOut) != 1 {
		t.Fatalf("重试时不应被 repeat_interval 吞噬，期望 1 条实际 %d", len(retryOut))
	}

	// 4. 重试中飞书也发送成功
	p.RecordDeliverySuccess(retryOut, []string{"wechat", "feishu"})
	if !p.IsChannelDelivered(key, "feishu") {
		t.Fatal("feishu 重试成功后应被标记已送达")
	}

	// 5. 全部成功后，5 秒后的常规推送应被 repeat_interval 正常拦截
	dupOut := p.Process([]template.Alert{a})
	if len(dupOut) != 0 {
		t.Fatalf("全渠道成功后重复请求应被 repeat_interval 拦截，实际得到 %d 条", len(dupOut))
	}
}

// firing 与 resolved 是独立通知周期：firing 部分成功不能令首次 resolved 跳过同渠道
func TestPipelineFiringPartialFailureDoesNotSkipResolved(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "FiringThenResolved", "service": "order-svc"})
	key := alertKey(a)

	firingOut := p.Process([]template.Alert{a})
	if len(firingOut) != 1 {
		t.Fatalf("firing 首发应产出 1 条，实际 %d", len(firingOut))
	}
	p.RecordPartialDelivery("", firingOut, []string{"wechat"}, []string{"feishu"})
	if !p.IsChannelDelivered(key, "wechat") {
		t.Fatal("firing 阶段应记录 wechat 成功状态")
	}

	resolved := a
	resolved.Status = "resolved"
	resolved.EndsAt = time.Now()
	resolvedOut := p.Process([]template.Alert{resolved})
	if len(resolvedOut) != 1 {
		t.Fatalf("firing 部分失败后首次 resolved 仍应产出 1 条，实际 %d", len(resolvedOut))
	}
	if p.IsChannelDelivered(key, "wechat") {
		t.Fatal("wechat 仅成功收到 firing，不应被误判为已收到 resolved")
	}
	if p.IsChannelDelivered(key, "feishu") {
		t.Fatal("feishu 未成功收到 firing 或 resolved，不应标记已送达")
	}
}

// resolved 部分渠道失败后重试：保留首次成功渠道，最终成功后彻底清理恢复状态
func TestPipelineResolvedPartialChannelFailureAndRetry(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "ResolvedRetry", "service": "order-svc"})
	key := alertKey(a)

	if out := p.Process([]template.Alert{a}); len(out) != 1 {
		t.Fatalf("firing 首发应产出 1 条，实际 %d", len(out))
	}
	p.RecordDeliverySuccess([]template.Alert{a}, []string{"wechat", "feishu"})

	resolved := a
	resolved.Status = "resolved"
	resolved.EndsAt = time.Now()
	out := p.Process([]template.Alert{resolved})
	if len(out) != 1 {
		t.Fatalf("resolved 首发应产出 1 条，实际 %d", len(out))
	}
	p.RecordPartialDelivery("", out, []string{"wechat"}, []string{"feishu"})
	if !p.IsChannelDelivered(key, "wechat") {
		t.Fatal("resolved 部分失败后应保留 wechat 成功状态")
	}
	if active := p.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("resolved 部分投递失败不得复活活动告警: %+v", active)
	}

	retryOut := p.Process([]template.Alert{resolved})
	if len(retryOut) != 1 {
		t.Fatalf("resolved 重试应再次产出 1 条，实际 %d", len(retryOut))
	}
	if !p.IsChannelDelivered(key, "wechat") {
		t.Fatal("resolved 重试重建状态后仍应保留 wechat 成功状态，避免重复投递")
	}
	if p.IsChannelDelivered(key, "feishu") {
		t.Fatal("feishu 尚未重试成功，不应标记已送达")
	}

	p.RecordDeliverySuccess(retryOut, []string{"wechat", "feishu"})
	p.mu.Lock()
	_, inStates := p.states[key]
	_, inRecentlyResolved := p.recentlyResolved[key]
	p.mu.Unlock()
	if inStates || inRecentlyResolved {
		t.Fatalf("resolved 重试全部成功后应清理状态: states=%v recentlyResolved=%v", inStates, inRecentlyResolved)
	}
}

// 批量手动恢复
func TestPipelineResolveByKeys(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	hookCount := 0
	p.SetOnResolved(func(template.Alert) { hookCount++ })

	a1 := mkAlert(map[string]string{"alertname": "A1"})
	a2 := mkAlert(map[string]string{"alertname": "A2"})
	p.Process([]template.Alert{a1, a2})

	k1 := alertKey(a1)
	k2 := alertKey(a2)

	resolved, notFound := p.ResolveByKeys([]string{k1, k2, "nonexistent"})
	if resolved != 2 || notFound != 1 {
		t.Fatalf("期望 resolved=2, notFound=1, 实际 resolved=%d, notFound=%d", resolved, notFound)
	}
	if len(p.ActiveAlerts()) != 0 {
		t.Fatalf("恢复后活动告警应为空，实际 %d", len(p.ActiveAlerts()))
	}
	if hookCount != 2 {
		t.Fatalf("期望触发 2 次恢复钩子，实际 %d", hookCount)
	}
}

// SilenceStore 更新、GC 与匹配判断
func TestSilenceStoreUpdateAndGC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "silences.json")
	st, err := NewSilenceStore(path)
	if err != nil {
		t.Fatal(err)
	}

	m, _ := ParseMatcher("service=order-svc")
	id, err := st.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
		Comment:  "初始静默",
	})
	if err != nil {
		t.Fatal(err)
	}

	sil, ok := st.Get(id)
	if !ok || sil.Comment != "初始静默" {
		t.Fatalf("Get 失败: %+v", sil)
	}

	// 更新静默
	sil.Comment = "已更新备注"
	sil.EndsAt = time.Now().Add(3 * time.Hour)
	if err := st.Update(sil); err != nil {
		t.Fatalf("Update 失败: %v", err)
	}

	upd, _ := st.Get(id)
	if upd.Comment != "已更新备注" {
		t.Fatalf("更新后备注不符: %s", upd.Comment)
	}
	if !upd.MatchesAlert(map[string]string{"service": "order-svc"}) {
		t.Fatal("MatchesAlert 应返回 true")
	}
	if upd.MatchesAlert(map[string]string{"service": "user-svc"}) {
		t.Fatal("MatchesAlert 应返回 false")
	}

	// 测试 GC：添加过期 > 24h 的静默并清理
	oldM, _ := ParseMatcher("app=old")
	oldSil := &Silence{
		ID:        "expired-id",
		Matchers:  []*LabelMatcher{oldM},
		StartsAt:  time.Now().Add(-48 * time.Hour),
		EndsAt:    time.Now().Add(-30 * time.Hour),
		CreatedAt: time.Now().Add(-48 * time.Hour),
	}
	st.silences[oldSil.ID] = oldSil
	cleaned := st.GC(24 * time.Hour)
	if cleaned != 1 {
		t.Fatalf("期望 GC 清理 1 条，实际 %d", cleaned)
	}
	if _, exists := st.Get("expired-id"); exists {
		t.Fatal("过期超 24h 静默应被 GC 清除")
	}
}

// 验证静默更新保留原 starts_at 及预约静默不被提前触发
func TestSilenceStoreUpdatePreservesStartsAtAndScheduled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "silences.json")
	st, err := NewSilenceStore(path)
	if err != nil {
		t.Fatal(err)
	}

	futureStart := time.Now().Add(24 * time.Hour)
	futureEnd := time.Now().Add(28 * time.Hour)
	m, _ := ParseMatcher("env=prod")
	id, err := st.Add(&Silence{
		Matchers: []*LabelMatcher{m},
		StartsAt: futureStart,
		EndsAt:   futureEnd,
		Comment:  "预约发版静默",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 更新时 StartsAt 为零值，必须保留原定的预约时间，不能被篡改为当前时间！
	sil, _ := st.Get(id)
	sil.Comment = "已更新发版备注"
	sil.StartsAt = time.Time{}
	if err := st.Update(sil); err != nil {
		t.Fatalf("Update 失败: %v", err)
	}
	upd, _ := st.Get(id)
	if !upd.StartsAt.Equal(futureStart) {
		t.Fatalf("预约静默 StartsAt 被篡改，期望 %v 实际 %v", futureStart, upd.StartsAt)
	}
	if upd.Active(time.Now()) {
		t.Fatal("预约静默更新后不应立即处于 Active 状态！")
	}

	// 2. 匹配器传入 nil 必须安全拦截，不能 panic
	invalidSil := &Silence{
		ID:       id,
		Matchers: []*LabelMatcher{nil},
		EndsAt:   futureEnd,
	}
	if err := st.Update(invalidSil); err == nil {
		t.Fatal("包含 nil 匹配器时 Update 应返回错误")
	}
	if _, err := st.Add(&Silence{Matchers: []*LabelMatcher{nil}, EndsAt: futureEnd}); err == nil {
		t.Fatal("包含 nil 匹配器时 Add 应返回错误")
	}
}

// 容错传入无 am: 前缀的原生指纹，并对 ResolveByKeys 批量操作进行去重验证
func TestResolveByKeyWithAndWithoutPrefixAndDedup(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	a := mkAlert(map[string]string{"alertname": "CrashLoop", "instance": "1.2.3.4"})
	a.Fingerprint = "am-feed-999"

	p.Process([]template.Alert{a})
	if len(p.ActiveAlerts()) != 1 {
		t.Fatal("应有 1 条活动告警")
	}

	// 容错传入未带 am: 前缀的原始指纹
	if !p.ResolveByKey("am-feed-999") {
		t.Fatal("无 am: 前缀的原生指纹应成功恢复")
	}
	if len(p.ActiveAlerts()) != 0 {
		t.Fatal("恢复后活动告警应为空")
	}

	// 批量恢复传入重复 key（带/不带前缀混杂）
	a1 := mkAlert(map[string]string{"alertname": "A1"})
	a1.Fingerprint = "fp-dup-1"
	p.Process([]template.Alert{a1})

	resolved, notFound := p.ResolveByKeys([]string{"fp-dup-1", "am:fp-dup-1", "fp-dup-1"})
	if resolved != 1 || notFound != 0 {
		t.Fatalf("重复 key 批量恢复应去重且仅恢复 1 次，期望 resolved=1 notFound=0，实际 resolved=%d notFound=%d", resolved, notFound)
	}
}

// 模拟多渠道发送场景：firing 批次部分失败，resolved 批次全成功
// 核心验证：firing 的部分失败绝不能污染 resolved 批次，resolved 告警必须正常彻底清除，不得被复活
func TestFanOutAlertDatasMixedBatchIsolation(t *testing.T) {
	savedPipe := AlertPipe
	savedNotify := NotifyStore
	defer func() {
		AlertPipe = savedPipe
		NotifyStore = savedNotify
	}()
	NotifyStore = nil // 使用参数传入的 fallbackNotifiers

	p := newTestPipeline(t, time.Hour, nil)
	AlertPipe = p

	var serverMu sync.Mutex
	feishuCalls := 0
	dingtalkCalls := 0

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		serverMu.Lock()
		defer serverMu.Unlock()
		path := r.URL.Path
		if strings.Contains(path, "feishu") {
			feishuCalls++
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.Contains(path, "dingtalk") {
			dingtalkCalls++
			// 模拟：如果是 FiringOnly 告警则返回 500 模拟失败，如果是 ResolvedOnly 告警则返回 200 成功
			if strings.Contains(string(body), "FiringOnly") {
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte("mock dingtalk 500"))
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	notifiers := map[string][]string{
		"feishu":   {ts.URL + "/feishu"},
		"dingtalk": {ts.URL + "/dingtalk"},
	}

	firingAlert := mkAlert(map[string]string{"alertname": "FiringOnly", "service": "order-svc"})
	firingAlert.Fingerprint = "fp-fire"
	resolvedAlert := mkAlert(map[string]string{"alertname": "ResolvedOnly", "service": "pay-svc"})
	resolvedAlert.Fingerprint = "fp-resolved"

	// 先让 resolvedAlert 在管道中曾经处于 notified 状态
	p.Process([]template.Alert{resolvedAlert})
	p.RecordDeliverySuccess([]template.Alert{resolvedAlert}, []string{"feishu", "dingtalk"})

	// 构造同一通知周期内包含 firing 与 resolved 两个批次
	firingOut := p.Process([]template.Alert{firingAlert})
	if len(firingOut) != 1 {
		t.Fatalf("firingOut 期望 1 条，实际 %d", len(firingOut))
	}
	resolvedInput := resolvedAlert
	resolvedInput.Status = "resolved"
	resolvedOut := p.Process([]template.Alert{resolvedInput})
	if len(resolvedOut) != 1 {
		t.Fatalf("resolvedOut 期望 1 条，实际 %d", len(resolvedOut))
	}

	datas := []template.Data{
		{Status: "firing", Alerts: firingOut},
		{Status: "resolved", Alerts: resolvedOut},
	}

	failed := fanOutAlertDatas(datas, notifiers, "")
	if len(failed) == 0 {
		t.Fatal("dingtalk firing 失败，应返回失败客户端")
	}

	// 核心断言：
	// 1. firingAlert 应处于 pendingRetry 状态，且已成功投递到 feishu
	if !p.IsChannelDelivered("am:fp-fire", "feishu") {
		t.Fatal("firingAlert 应记录 feishu 成功投递")
	}
	if p.IsChannelDelivered("am:fp-fire", "dingtalk") {
		t.Fatal("firingAlert 未成功投递 dingtalk，不应记录")
	}

	// 2. resolvedAlert 在全渠道成功，绝不能被 firing 的失败污染并复活入 states！
	p.mu.Lock()
	_, resolvedStillInStates := p.states["am:fp-resolved"]
	p.mu.Unlock()
	if resolvedStillInStates {
		t.Fatal("致命 Bug：resolved 告警全渠道发送成功，但被上一批次 firing 失败污染导致复活回 states！")
	}
}

// 静默告警恢复时，不触发外部通知与 onResolved，但触发 onUnnotifiedResolved 以便内部标记分诊报告已恢复及使待批自愈失效
func TestPipelineOnUnnotifiedResolvedForSilencedAlert(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	m, err := ParseMatcher("alertname=SilencedCrash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Silences().Add(&Silence{
		Matchers: []*LabelMatcher{m},
		EndsAt:   time.Now().Add(time.Hour),
		Comment:  "维护静默",
	}); err != nil {
		t.Fatal(err)
	}

	var notifiedRes []template.Alert
	var unnotifiedRes []template.Alert
	p.SetOnResolved(func(a template.Alert) { notifiedRes = append(notifiedRes, a) })
	p.SetOnUnnotifiedResolved(func(a template.Alert) { unnotifiedRes = append(unnotifiedRes, a) })

	a := mkAlert(map[string]string{"alertname": "SilencedCrash", "namespace": "prod"})
	firingOut := p.Process([]template.Alert{a})
	if len(firingOut) != 0 {
		t.Fatalf("静默期间 firing 不应输出群通知，实际 %d", len(firingOut))
	}

	a.Status = "resolved"
	resolvedOut := p.Process([]template.Alert{a})
	if len(resolvedOut) != 0 {
		t.Fatalf("静默期间告警恢复不应输出群通知，实际 %d", len(resolvedOut))
	}
	if len(notifiedRes) != 0 {
		t.Fatalf("未发送过群通知的告警恢复不应触发 onResolved，实际 %d", len(notifiedRes))
	}
	if len(unnotifiedRes) != 1 || unnotifiedRes[0].Labels["alertname"] != "SilencedCrash" {
		t.Fatalf("应触发 1 次 onUnnotifiedResolved，实际 %+v", unnotifiedRes)
	}
}

func TestAMResolvedRetryDoesNotReactivateOrRepeatResolvedHook(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	now := time.Now()
	resolvedHooks := 0
	p.SetOnResolved(func(template.Alert) { resolvedHooks++ })

	a := mkAlert(map[string]string{"alertname": "AMResolvedRetry", "severity": "critical"})
	a.Fingerprint = "fp-resolved-retry"
	p.SeedAMAlerts([]template.Alert{a}, now)

	initial := p.ReconcileAMWithGrace(map[string]struct{}{}, now, 0)
	if len(initial) != 1 {
		t.Fatalf("expected initial resolved notification, got %+v", initial)
	}
	p.Rollback("", initial)
	if active := p.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("failed resolved delivery must not reactivate alert: %+v", active)
	}

	retry := p.ReconcileAMWithGrace(map[string]struct{}{}, now.Add(2*time.Minute), 0)
	if len(retry) != 1 || retry[0].Status != "resolved" {
		t.Fatalf("expected independent resolved retry, got %+v", retry)
	}
	if resolvedHooks != 1 {
		t.Fatalf("notification retry must not repeat resolved hook, got %d", resolvedHooks)
	}
	p.Rollback("", retry)
	if active := p.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("retry failure must keep alert resolved: %+v", active)
	}

	if expired := p.ReconcileAMWithGrace(map[string]struct{}{}, now.Add(2*time.Hour), 0); len(expired) != 0 {
		t.Fatalf("expired resolved retry should be discarded, got %+v", expired)
	}
	p.mu.Lock()
	_, inStates := p.states["am:fp-resolved-retry"]
	_, inRetries := p.recentlyResolved["am:fp-resolved-retry"]
	p.mu.Unlock()
	if inStates || inRetries {
		t.Fatalf("expired retry should be fully removed: states=%v retries=%v", inStates, inRetries)
	}
}

func TestAMResolvedRetryCancelledByNewFiring(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	now := time.Now()
	a := mkAlert(map[string]string{"alertname": "AMRefire", "severity": "critical"})
	a.Fingerprint = "fp-refire"
	p.SeedAMAlerts([]template.Alert{a}, now)

	resolved := p.ReconcileAMWithGrace(map[string]struct{}{}, now, 0)
	p.Rollback("", resolved)
	p.ExpireRepeatWindows()
	if firing := p.Process([]template.Alert{a}); len(firing) != 1 || firing[0].Status != "firing" {
		t.Fatalf("new firing should be emitted, got %+v", firing)
	}

	p.mu.Lock()
	_, retryExists := p.recentlyResolved["am:fp-refire"]
	p.mu.Unlock()
	if retryExists {
		t.Fatal("new firing must cancel stale resolved notification retry")
	}
	if active := p.ActiveAlerts(); len(active) != 1 || active[0].Status != "firing" {
		t.Fatalf("new firing should remain active, got %+v", active)
	}
	p.RecordDeliverySuccess(resolved, []string{"wechat"})
	p.RecordPartialDelivery("", resolved, []string{"wechat"}, []string{"feishu"})
	if active := p.ActiveAlerts(); len(active) != 1 || active[0].Status != "firing" {
		t.Fatalf("late resolved delivery result must not clear new firing: %+v", active)
	}
}

func TestAMResolvedRetryPersistsWithoutBecomingActive(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	now := time.Now()
	a := mkAlert(map[string]string{"alertname": "AMPersistedResolved", "severity": "critical"})
	a.Fingerprint = "fp-persisted-resolved"
	p.SeedAMAlerts([]template.Alert{a}, now)

	resolved := p.ReconcileAMWithGrace(map[string]struct{}{}, now, 0)
	p.Rollback("", resolved)

	reloaded := newTestPipeline(t, time.Hour, nil)
	reloaded.statesFile = p.statesFile
	reloaded.loadStatesLocked(now.Add(time.Minute))
	if active := reloaded.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("reloaded resolved retry must not become active: %+v", active)
	}
	reloaded.mu.Lock()
	retry := reloaded.recentlyResolved["am:fp-persisted-resolved"]
	reloaded.mu.Unlock()
	if retry == nil || !retry.pendingRetry {
		t.Fatalf("resolved retry should survive reload: %+v", retry)
	}
}

func TestPipelineGenericCategoryInhibition(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("compileInhibitRules: %v", err)
	}
	p := newTestPipeline(t, time.Hour, rules)

	critLatency := mkAlert(map[string]string{
		"alertname":   "AppHttpAvgLatencyCritical",
		"severity":    "critical",
		"category":    "http_latency",
		"namespace":   "default",
		"application": "app-business-sis",
	})
	warnSameApp := mkAlert(map[string]string{
		"alertname":   "AppHttpAvgLatencyHigh",
		"severity":    "warning",
		"category":    "http_latency",
		"namespace":   "default",
		"application": "app-business-sis",
	})
	warnOtherApp := mkAlert(map[string]string{
		"alertname":   "AppHttpAvgLatencyHigh",
		"severity":    "warning",
		"category":    "http_latency",
		"namespace":   "default",
		"application": "app-business-pmm",
	})
	warnOtherCat := mkAlert(map[string]string{
		"alertname":   "AppJvmGcOverheadHigh",
		"severity":    "warning",
		"category":    "jvm_gc",
		"namespace":   "default",
		"application": "app-business-sis",
	})
	warnNoCat := mkAlert(map[string]string{
		"alertname":   "CustomWarningWithoutCategory",
		"severity":    "warning",
		"namespace":   "default",
		"application": "app-business-sis",
	})

	critDisk := mkAlert(map[string]string{
		"alertname":  "NodeDiskUsageCritical",
		"severity":   "critical",
		"category":   "disk",
		"instance":   "10.0.8.151:9100",
		"mountpoint": "/var/lib",
		"device":     "/dev/sdb",
	})
	warnDiskSame := mkAlert(map[string]string{
		"alertname":  "NodeDiskUsageWarning",
		"severity":   "warning",
		"category":   "disk",
		"instance":   "10.0.8.151:9100",
		"mountpoint": "/var/lib",
		"device":     "/dev/sdb",
	})
	warnDiskOtherMount := mkAlert(map[string]string{
		"alertname":  "NodeDiskUsageWarning",
		"severity":   "warning",
		"category":   "disk",
		"instance":   "10.0.8.151:9100",
		"mountpoint": "/",
		"device":     "/dev/sda1",
	})

	out := p.Process([]template.Alert{
		critLatency, warnSameApp, warnOtherApp, warnOtherCat, warnNoCat,
		critDisk, warnDiskSame, warnDiskOtherMount,
	})
	emitted := make(map[string]bool, len(out))
	for _, a := range out {
		emitted[a.Labels["alertname"]+"|"+a.Labels["application"]+"|"+a.Labels["mountpoint"]] = true
	}
	if emitted["AppHttpAvgLatencyHigh|app-business-sis|"] {
		t.Fatal("same category+application warning must be inhibited by critical")
	}
	if emitted["NodeDiskUsageWarning||/var/lib"] {
		t.Fatal("same instance+category+mountpoint+device disk warning must be inhibited")
	}
	for _, want := range []string{
		"AppHttpAvgLatencyCritical|app-business-sis|",
		"AppHttpAvgLatencyHigh|app-business-pmm|",
		"AppJvmGcOverheadHigh|app-business-sis|",
		"CustomWarningWithoutCategory|app-business-sis|",
		"NodeDiskUsageCritical||/var/lib",
		"NodeDiskUsageWarning||/",
	} {
		if !emitted[want] {
			t.Fatalf("expected non-matching alert %q to be emitted, got emitted=%v", want, emitted)
		}
	}

	// 验证 ActiveAlerts 视图中同 application 展示为 inhibited
	views := p.ActiveAlerts()
	var foundInhibited bool
	for _, v := range views {
		if v.Labels["alertname"] == "AppHttpAvgLatencyHigh" && v.Labels["application"] == "app-business-sis" {
			foundInhibited = true
			if v.Status != "inhibited" || len(v.InhibitedBy) != 1 || v.InhibitedBy[0] != "AppHttpAvgLatencyCritical" {
				t.Fatalf("unexpected view for inhibited latency warning: %+v", v)
			}
		}
	}
	if !foundInhibited {
		t.Fatal("inhibited AppHttpAvgLatencyHigh missing from ActiveAlerts")
	}
}

func TestPipelineCascadeInhibition(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("compileInhibitRules: %v", err)
	}
	p := &AlertPipeline{
		states:           make(map[string]*alertState),
		cycleSets:        make(map[string]map[string]struct{}),
		recentlyResolved: make(map[string]*alertState),
		silences:         &SilenceStore{},
		inhibitRules:     rules,
		repeatInterval:   4 * time.Hour,
	}

	mk := func(labels map[string]string) template.Alert {
		return template.Alert{
			Status: "firing",
			Labels: template.KV(labels),
		}
	}

	alerts := []template.Alert{
		// 1-2. KubeNodeNotReady on prod-east master1 suppresses KubeNodeUnreachable(node=master1) & DaemonSet/vmagent ripple(vmagent_ha=vmks/vmks)
		mk(map[string]string{"alertname": "KubeNodeNotReady", "severity": "warning", "cluster": "prod-east", "node": "master1", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "KubeNodeUnreachable", "severity": "warning", "cluster": "prod-east", "node": "master1", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "KubeNodeUnreachable", "severity": "warning", "cluster": "prod-east", "node": "worker1", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "KubeDaemonSetRolloutStuck", "severity": "warning", "cluster": "prod-east", "daemonset": "cilium", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "KubeDaemonSetMisScheduled", "severity": "warning", "cluster": "prod-east", "daemonset": "ingress", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "TooManyScrapeErrors", "severity": "warning", "cluster": "prod-east", "instance": "10.244.5.81:8429", "vmagent_ha": "vmks/vmks"}),
		mk(map[string]string{"alertname": "TooManyLogs", "severity": "warning", "cluster": "prod-east", "instance": "10.244.5.81:8429", "vmagent_ha": "vmks/vmks"}),
		// Cross-cluster isolation: other cluster alerts must NOT be inhibited by prod-east KubeNodeNotReady
		mk(map[string]string{"alertname": "KubeDaemonSetRolloutStuck", "severity": "warning", "cluster": "c1", "daemonset": "cilium", "vmagent_ha": "vmks/vmks"}),

		// 3. TooManyScrapeErrors -> TooManyLogs (on cluster=c1 without KubeNodeNotReady)
		mk(map[string]string{"alertname": "TooManyScrapeErrors", "severity": "warning", "cluster": "c1", "instance": "10.0.0.2:8429"}),
		mk(map[string]string{"alertname": "TooManyLogs", "severity": "warning", "cluster": "c1", "instance": "10.0.0.2:8429"}),
		mk(map[string]string{"alertname": "TooManyLogs", "severity": "warning", "cluster": "c1", "instance": "10.0.0.3:8429"}),

		// 4. InstanceDown -> TargetDown (same cluster + namespace + job)
		mk(map[string]string{"alertname": "InstanceDown", "severity": "critical", "cluster": "prod-east", "namespace": "default", "job": "etl"}),
		mk(map[string]string{"alertname": "TargetDown", "severity": "warning", "cluster": "prod-east", "namespace": "default", "job": "etl"}),
		mk(map[string]string{"alertname": "TargetDown", "severity": "warning", "cluster": "prod-east", "namespace": "default", "job": "sis"}),
	}

	out := p.Process(alerts)
	emitted := make(map[string]bool, len(out))
	for _, a := range out {
		key := strings.Join([]string{a.Labels["cluster"], a.Labels["alertname"], a.Labels["node"], a.Labels["instance"], a.Labels["job"]}, "|")
		emitted[key] = true
	}

	// Must be inhibited
	for _, suppressed := range []string{
		"prod-east|KubeNodeUnreachable|master1||",
		"prod-east|KubeDaemonSetRolloutStuck|||",
		"prod-east|KubeDaemonSetMisScheduled|||",
		"prod-east|TooManyScrapeErrors||10.244.5.81:8429|",
		"prod-east|TooManyLogs||10.244.5.81:8429|",
		"c1|TooManyLogs||10.0.0.2:8429|",
		"prod-east|TargetDown|||etl",
	} {
		if emitted[suppressed] {
			t.Fatalf("expected cascade target %q to be inhibited, emitted=%v", suppressed, emitted)
		}
	}

	// Must NOT be inhibited
	for _, kept := range []string{
		"prod-east|KubeNodeNotReady|master1||",
		"prod-east|KubeNodeUnreachable|worker1||",
		"c1|KubeDaemonSetRolloutStuck|||",
		"c1|TooManyScrapeErrors||10.0.0.2:8429|",
		"c1|TooManyLogs||10.0.0.3:8429|",
		"prod-east|InstanceDown|||etl",
		"prod-east|TargetDown|||sis",
	} {
		if !emitted[kept] {
			t.Fatalf("expected non-matching alert %q to be emitted, emitted=%v", kept, emitted)
		}
	}

	// Verify ActiveAlerts reports Status=inhibited and InhibitedBy
	var checkedTargetDown, checkedK6Logs bool
	for _, v := range p.ActiveAlerts() {
		if v.Labels["cluster"] == "prod-east" && v.Labels["alertname"] == "TargetDown" && v.Labels["job"] == "etl" {
			checkedTargetDown = true
			if v.Status != "inhibited" || len(v.InhibitedBy) != 1 || v.InhibitedBy[0] != "InstanceDown" {
				t.Fatalf("unexpected ActiveAlerts view for TargetDown: %+v", v)
			}
		}
		if v.Labels["cluster"] == "c1" && v.Labels["alertname"] == "TooManyLogs" && v.Labels["instance"] == "10.0.0.2:8429" {
			checkedK6Logs = true
			if v.Status != "inhibited" || len(v.InhibitedBy) != 1 || v.InhibitedBy[0] != "TooManyScrapeErrors" {
				t.Fatalf("unexpected ActiveAlerts view for c1 TooManyLogs: %+v", v)
			}
		}
	}
	if !checkedTargetDown || !checkedK6Logs {
		t.Fatalf("missing inhibited cascade alerts in ActiveAlerts: targetDown=%v k6Logs=%v", checkedTargetDown, checkedK6Logs)
	}
}
