package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
)

// newTestInvestigator 构建注入假依赖的执行器（不启动 worker）
func newTestInvestigator(t *testing.T, enableSwitch bool) (*AgentInvestigator, *AgentAlertReportStore, *AgentProviderStore) {
	t.Helper()
	providers := newTestProviderStore(t)
	p := createTestProvider(t, providers, AgentTemplateDeepseek, "sk-investigate-key")
	if err := providers.UpdateSettings(AgentSceneSettings{
		Investigate:        AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
		InvestigateEnabled: enableSwitch,
	}); err != nil {
		t.Fatalf("更新设置失败: %v", err)
	}
	reports := newTestReportStore(t)
	inv := NewAgentInvestigator(&AgentService{Providers: providers}, reports, time.Hour, 0)
	inv.channels = func() map[string][]string { return nil }
	return inv, reports, providers
}

// 开关关闭 / 未配置模型时不入队
func TestInvestigatorAutoGate(t *testing.T) {
	// 开关关闭
	inv, reports, _ := newTestInvestigator(t, false)
	inv.OnNewFiring(mkAlert(map[string]string{"alertname": "A"}))
	if n := len(reports.List("", 0)); n != 0 {
		t.Fatalf("开关关闭不应产生报告，得到 %d", n)
	}

	// 开关开但未配置 investigate 模型
	providers := newTestProviderStore(t)
	createTestProvider(t, providers, AgentTemplateDeepseek, "sk-x")
	if err := providers.UpdateSettings(AgentSceneSettings{InvestigateEnabled: true}); err != nil {
		t.Fatal(err)
	}
	reports2 := newTestReportStore(t)
	inv2 := NewAgentInvestigator(&AgentService{Providers: providers}, reports2, time.Hour, 0)
	inv2.OnNewFiring(mkAlert(map[string]string{"alertname": "A"}))
	if n := len(reports2.List("", 0)); n != 0 {
		t.Fatalf("未配置模型不应产生报告，得到 %d", n)
	}
}

// 自动分诊：正常入队 + 冷却去重 + 不同指纹各自入队
func TestInvestigatorAutoEnqueueAndCooldown(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)
	a := mkAlert(map[string]string{"alertname": "A", "instance": "x"})

	inv.OnNewFiring(a)
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("首次 firing 应产生 1 条报告，得到 %d", n)
	}
	if len(inv.queue) != 1 {
		t.Fatalf("任务应入队，队列长度 %d", len(inv.queue))
	}

	// 冷却期内同指纹不再入队
	inv.OnNewFiring(a)
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("冷却期内不应重复产生报告，得到 %d", n)
	}

	// 不同指纹不受冷却影响
	inv.OnNewFiring(mkAlert(map[string]string{"alertname": "B", "instance": "y"}))
	if n := len(reports.List("", 0)); n != 2 {
		t.Fatalf("不同指纹应产生新报告，得到 %d", n)
	}
}

// 手动触发不受开关限制
func TestInvestigatorManualBypassSwitch(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, false)
	r, err := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "M"}))
	if err != nil || r == nil {
		t.Fatalf("手动触发不应受开关限制: %v", err)
	}
	if r.Status != AlertReportRunning {
		t.Fatalf("新报告应为 running: %+v", r)
	}
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("应有 1 条报告，得到 %d", n)
	}
}

// run 成功路径：文本拼接、自动 deny 写确认、用量记录、企微推送
func TestInvestigatorRunSuccess(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"TST-1": nil, "PROD-2": nil}}
	K8s.SetDefaultClusterForTest("TST-1")

	inv, reports, _ := newTestInvestigator(t, true)
	var denyCalled atomic.Int32
	inv.confirmFn = func(ctx context.Context, sessionID, toolUseID, decision, reason string) error {
		if sessionID != "s-1" || toolUseID != "t-1" || decision != "deny" {
			t.Errorf("自动 deny 参数不符: %s %s %s", sessionID, toolUseID, decision)
		}
		denyCalled.Add(1)
		return nil
	}
	var pushed atomic.Int32
	inv.channels = func() map[string][]string {
		return map[string][]string{"wechat": {"https://wecom.example/hook?key=secret1"}}
	}
	inv.sendFn = func(client, url string, msg interface{}) error {
		if client != "wechat" {
			t.Errorf("推送客户端不符: %s", client)
		}
		pushed.Add(1)
		return nil
	}
	inv.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		if req.PermissionMode != agentUnattendedPermissionMode || req.Effort == "" || req.ProviderID == "" {
			t.Errorf("请求参数不符: %+v", req)
		}
		if req.Kind != AgentSessionKindInvestigate {
			t.Errorf("分诊会话应带 kind=investigate: %q", req.Kind)
		}
		if req.Context == nil || req.Context.Alert == nil {
			t.Error("应携带告警上下文")
		}
		if req.Context == nil || req.Context.Cluster != "TST-1" {
			t.Errorf("未标集群的告警上下文应传播默认集群 TST-1，实际: %+v", req.Context)
		}
		if !strings.Contains(req.Message, "告警分诊：DiskFull") {
			t.Error("应使用预填分诊指令且首行含告警名（会话标题用）")
		}
		emit("resolved", json.RawMessage(`{"session_id":"s-1"}`))
		emit("message_delta", json.RawMessage(`{"text":"## 根因"}`))
		emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"t-1"}`))
		emit("message_delta", json.RawMessage(`{"text":"\n磁盘写满"}`))
		emit("done", json.RawMessage(`{"usage":{"input_tokens":10,"output_tokens":20},"total_cost_usd":0.5}`))
		return nil
	}

	r, err := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "DiskFull", "severity": "critical"}))
	if err != nil {
		t.Fatal(err)
	}
	inv.run(<-inv.queue)

	got := reports.Get(r.ID)
	if got.Status != AlertReportDone || got.ReportMD != "## 根因\n磁盘写满" {
		t.Fatalf("报告应完成且全文拼接正确: %+v", got)
	}
	if got.SessionID != "s-1" || got.InputTokens != 10 || got.OutputTokens != 20 || got.CostUSD != 0.5 {
		t.Fatalf("会话/用量记录不符: %+v", got)
	}
	if got.Model != "deepseek-v4-flash" {
		t.Fatalf("模型记录不符: %s", got.Model)
	}
	if denyCalled.Load() != 1 {
		t.Fatalf("写确认应自动 deny 一次，实际 %d", denyCalled.Load())
	}
	if pushed.Load() != 1 {
		t.Fatalf("完成应推企微一次，实际 %d", pushed.Load())
	}
}

// 降级链：主失败切降级；全部失败则报告 failed
func TestInvestigatorRunFallback(t *testing.T) {
	inv, reports, providers := newTestInvestigator(t, true)
	p2 := createTestProvider(t, providers, AgentTemplateDeepseek, "sk-fallback-key")
	main := providers.Settings().Investigate
	if err := providers.UpdateSettings(AgentSceneSettings{
		Investigate:          main,
		InvestigateFallbacks: []AgentModelRef{{ProviderID: p2.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortLow}},
		InvestigateEnabled:   true,
	}); err != nil {
		t.Fatal(err)
	}
	inv.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		if req.ProviderID == main.ProviderID {
			return errString("429 限流")
		}
		emit("resolved", json.RawMessage(`{"session_id":"s-2"}`))
		emit("message_delta", json.RawMessage(`{"text":"结论"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}

	r, _ := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "X"}))
	inv.run(<-inv.queue)
	got := reports.Get(r.ID)
	if got.Status != AlertReportDone || got.Model != "deepseek-v4-pro" {
		t.Fatalf("主失败应切降级模型完成: %+v", got)
	}

	// 全部失败
	inv.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		return errString("sidecar 不可用")
	}
	r2, _ := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "Y"}))
	inv.run(<-inv.queue)
	got2 := reports.Get(r2.ID)
	if got2.Status != AlertReportFailed || !strings.Contains(got2.Error, "sidecar 不可用") {
		t.Fatalf("全部失败应标记 failed 并记录错误: %+v", got2)
	}
}

// 队列满：新任务报告直接标记失败
func TestInvestigatorQueueFull(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)
	for i := 0; i < investigateQueueSize+1; i++ {
		a := mkAlert(map[string]string{"alertname": "Q", "instance": string(rune('a' + i))})
		if _, err := inv.InvestigateManual(a); err != nil {
			t.Fatal(err)
		}
	}
	failed := reports.List(AlertReportFailed, 0)
	if len(failed) != 1 || !strings.Contains(failed[0].Error, "队列已满") {
		t.Fatalf("队列满应标记 1 条失败: %+v", failed)
	}
	if n := len(reports.List(AlertReportRunning, 0)); n != investigateQueueSize {
		t.Fatalf("其余 %d 条应 running，实际 %d", investigateQueueSize, n)
	}
}

// reportSummary：跳过标题与【小节】标记，按行累积正文至上限截断
func TestReportSummary(t *testing.T) {
	md := "# 分诊报告\n\n## 根因\n\n磁盘 inode 耗尽导致 Pod 无法创建。\n\n## 建议\n\n清理日志。"
	if got := reportSummary(md, 500); got != "磁盘 inode 耗尽导致 Pod 无法创建。 清理日志。" {
		t.Fatalf("摘要应跳过标题并累积正文: %q", got)
	}
	bracket := "【结论】\n\n**根因**：磁盘满。"
	if got := reportSummary(bracket, 500); got != "**根因**：磁盘满。" {
		t.Fatalf("应跳过【】小节标记: %q", got)
	}
	long := strings.Repeat("长", 600)
	if got := []rune(reportSummary(long, 500)); len(got) != 501 || !strings.HasSuffix(string(got), "…") {
		t.Fatalf("应按 500 rune 截断并加省略号，实际长度 %d", len(got))
	}
	if got := reportSummary("# 只有标题\n\n【只有标记】", 500); got != "（报告为空）" {
		t.Fatalf("无正文应兜底: %q", got)
	}
	// 跳过闭合的 a2ui / a2ui-json / mermaid 围栏代码块（含前导缩进）
	withFences := "## 结论\n\n内存泄漏导致 OOM。\n\n  ```a2ui\n{\"version\":\"1.0\",\"createSurface\":{\"surfaceId\":\"oom_1\"}}\n  ```\n\n```a2ui-json\n{\"foo\":\"bar\"}\n```\n\n```mermaid\nflowchart LR\n  A-->B\n```\n\n## 建议\n\n提升 limit。"
	if got := reportSummary(withFences, 500); got != "内存泄漏导致 OOM。 提升 limit。" {
		t.Fatalf("应剥离闭合围栏代码块: %q", got)
	}
	// 跳过尾部未闭合的围栏代码块
	unclosed := "## 结论\n\n接口延迟飙升。\n\n```a2ui\n{\"version\":\"1.0\",\"createSurface\":{\"surfaceId\":\"slo_1\"}\n未闭合行不应泄漏"
	if got := reportSummary(unclosed, 500); got != "接口延迟飙升。" {
		t.Fatalf("应剥离未闭合尾部围栏代码块: %q", got)
	}
	// 仅含围栏代码块时兜底为空报告
	onlyFence := "# 标题\n\n```a2ui\n{\"version\":\"1.0\"}\n```"
	if got := reportSummary(onlyFence, 500); got != "（报告为空）" {
		t.Fatalf("仅含代码块应兜底: %q", got)
	}
	// 行内三反引号不应误吞后续正文
	inlineTicks := "```kubectl get pods``` 状态正常。\n\n下一步继续观察。"
	if got := reportSummary(inlineTicks, 500); got != "```kubectl get pods``` 状态正常。 下一步继续观察。" {
		t.Fatalf("行内三反引号不应误吞正文: %q", got)
	}
}

// 企微 / 钉钉 / 飞书报告推送消息均剥离闭合与未闭合围栏代码块（含历史 a2ui / mermaid 代码块）
func TestInvestigateChannelFormattingStripsFences(t *testing.T) {
	r := &AlertReport{
		ID:        "rep-1",
		AlertName: "PodOOMKilled",
		Severity:  "critical",
		Labels:    map[string]string{"namespace": "prod", "instance": "order-svc"},
		StartsAt:  "2026-11-17T03:00:00Z",
		ReportMD: strings.Join([]string{
			"## 结论",
			"订单服务因 DirectMemory 溢出触发 OOMKilled。",
			"```a2ui",
			`{"version":"1.0","createSurface":{"surfaceId":"oom_1","catalogId":"https://kubea.example.com/specification/v1_0/catalogs/ops/catalog.json","components":[{"id":"root","component":"OpsMetricGrid"}]}}`,
			"```",
			"```mermaid",
			"flowchart LR",
			"A-->B",
			"```",
			"## 建议",
			"将内存 limit 调升至 1Gi 并抓取 heap dump。",
			"```a2ui-json",
			`{"unclosed":"leak_guard"}`,
		}, "\n"),
	}

	assertClean := func(channel, content string) {
		t.Helper()
		for _, forbidden := range []string{"createSurface", "catalogId", "OpsMetricGrid", "flowchart", "leak_guard", "```"} {
			if strings.Contains(content, forbidden) {
				t.Fatalf("%s 消息不应泄漏代码块内容 %q: %s", channel, forbidden, content)
			}
		}
		for _, want := range []string{"订单服务因 DirectMemory 溢出触发 OOMKilled。", "将内存 limit 调升至 1Gi 并抓取 heap dump。"} {
			if !strings.Contains(content, want) {
				t.Fatalf("%s 消息缺少纯文本摘要 %q: %s", channel, want, content)
			}
		}
	}

	rawWeCom, err := reportChannelMessage("wechat", r, "")
	if err != nil {
		t.Fatal(err)
	}
	assertClean("wechat", rawWeCom.(WeChatMessage).Markdown.Content)

	rawDing, err := reportChannelMessage("dingtalk", r, "")
	if err != nil {
		t.Fatal(err)
	}
	assertClean("dingtalk", rawDing.(DingTalkMessage).Markdown.Text)

	rawFeishu, err := reportChannelMessage("feishu", r, "")
	if err != nil {
		t.Fatal(err)
	}
	assertClean("feishu", rawFeishu.(FeishuMessage).Content.Text)

	prompt := buildInvestigateMessage(mkAlert(map[string]string{"alertname": "PodOOMKilled", "severity": "critical", "namespace": "prod", "alert_type": "k8s_pod", "path": "/mainApi//bn/smart"}), time.Now(), RemediationModeOff)
	for _, want := range []string{"alert-triage", "get_sla_error_details", "http_probe_readonly", "受限未验证"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("分诊指令应包含 %q: %s", want, prompt)
		}
	}
}

// starts_at 归一化进入报告键（与 /api/alerts/active 的 fingerprint 格式一致）
func TestInvestigatorReportKeyFormat(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)
	a := mkAlert(map[string]string{"alertname": "K"})
	a.StartsAt = time.Date(2026, 8, 19, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	r, err := inv.InvestigateManual(a)
	if err != nil {
		t.Fatal(err)
	}
	wantFp := alertKey(a)
	if r.Fingerprint != wantFp {
		t.Fatalf("fingerprint 应与管道视图一致: %s != %s", r.Fingerprint, wantFp)
	}
	if r.StartsAt != "2026-08-19T01:00:00Z" {
		t.Fatalf("starts_at 应归一 UTC: %s", r.StartsAt)
	}
	if got := reports.Lookup(wantFp, "2026-08-19T09:00:00+08:00"); got == nil || got.ID != r.ID {
		t.Fatalf("lookup 应命中: %+v", got)
	}
}

// 报告手动推送：多渠道扇出、URL 掩码、不支持的渠道报错
func TestInvestigatorPushReport(t *testing.T) {
	inv, _, _ := newTestInvestigator(t, true)
	inv.channels = func() map[string][]string {
		return map[string][]string{
			"wechat":   {"https://wecom.example/send?key=secret-a", "https://wecom.example/send?key=secret-b"},
			"dingtalk": {"https://dt.example/send?access_token=secret-c"},
			"feishu":   {"https://open.feishu.cn/open-apis/bot/v2/hook/secret-d"},
		}
	}
	var sent []string
	inv.sendFn = func(client, url string, msg interface{}) error {
		sent = append(sent, client+" "+url)
		return nil
	}
	r := &AlertReport{AlertName: "X", Severity: "critical", Labels: map[string]string{"instance": "i1"}, ReportMD: "## 根因\n磁盘满", StartsAt: "2026-08-19T01:00:00Z"}

	ws, err := inv.PushReport(r, "wechat")
	if err != nil || len(ws) != 2 {
		t.Fatalf("企微应扇出 2 个地址: %v %+v", err, ws)
	}
	for _, res := range ws {
		if !res.OK || strings.Contains(res.URL, "secret") {
			t.Fatalf("结果应成功且 URL 掩码: %+v", res)
		}
	}
	ds, err := inv.PushReport(r, "dingtalk")
	if err != nil || len(ds) != 1 || !ds[0].OK {
		t.Fatalf("钉钉应扇出 1 个地址: %v %+v", err, ds)
	}
	fs, err := inv.PushReport(r, "feishu")
	if err != nil || len(fs) != 1 || !fs[0].OK {
		t.Fatalf("飞书应扇出 1 个地址: %v %+v", err, fs)
	}
	if _, err := inv.PushReport(r, "unknown_channel"); err == nil {
		t.Fatal("不支持的渠道应报错")
	}
	if len(sent) != 4 {
		t.Fatalf("共发送 4 次，实际 %d", len(sent))
	}
}

// 同名冷却：alertname 相同但 labels 不同（不同实例）窗内不重复诊断，发生次数累加到最近同名报告；
// 冷却窗过后同名告警正常再诊断
func TestInvestigatorNameCooldownOccurrence(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)

	inv.OnNewFiring(mkAlert(map[string]string{"alertname": "A", "instance": "x"}))
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("首次 firing 应产生 1 条报告，得到 %d", n)
	}

	// 同名不同实例：被同名冷却挡住，不入队、不新建报告，次数累加
	inv.OnNewFiring(mkAlert(map[string]string{"alertname": "A", "instance": "y"}))
	if n := len(reports.List("", 0)); n != 1 {
		t.Fatalf("同名冷却窗内不应新建报告，得到 %d", n)
	}
	if len(inv.queue) != 1 {
		t.Fatalf("被挡触发不应入队，队列长度 %d", len(inv.queue))
	}
	if got := reports.List("", 0)[0]; got.Occurrences != 2 {
		t.Fatalf("发生次数应累加到 2，实际 %d", got.Occurrences)
	}

	// 冷却窗过后：同名告警正常再诊断（直接把冷却表回拨到窗外）
	inv.lastMu.Lock()
	inv.last["A"] = time.Now().Add(-2 * time.Hour)
	inv.lastMu.Unlock()
	inv.OnNewFiring(mkAlert(map[string]string{"alertname": "A", "instance": "y"}))
	if n := len(reports.List("", 0)); n != 2 {
		t.Fatalf("冷却窗过后同名应再诊断，得到 %d", n)
	}
}

// OnResolved：按告警键给报告标「已恢复」；键不符静默
func TestInvestigatorOnResolvedMarksReport(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)
	a := mkAlert(map[string]string{"alertname": "R", "instance": "z"})
	inv.OnNewFiring(a)

	resolved := a
	resolved.Status = "resolved"
	resolved.EndsAt = time.Now()
	inv.OnResolved(resolved)
	if got := reports.List("", 0)[0]; got.ResolvedAt == "" {
		t.Fatalf("报告应标记已恢复: %+v", got)
	}

	// 键不符（另一个从未诊断的告警恢复）：静默
	other := mkAlert(map[string]string{"alertname": "Never", "instance": "w"})
	other.Status = "resolved"
	inv.OnResolved(other) // 不 panic 即可
}

func TestInvestigatorContextClusterPropagation(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"TST-1": nil, "PROD-2": nil}}
	K8s.SetDefaultClusterForTest("TST-1")

	inv, _, _ := newTestInvestigator(t, true)
	var seenClusters []string
	inv.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		if req.Context == nil {
			t.Fatal("expected non-nil req.Context")
		}
		seenClusters = append(seenClusters, req.Context.Cluster)
		emit("resolved", json.RawMessage(`{"session_id":"s-ctx"}`))
		emit("message_delta", json.RawMessage(`{"text":"ok"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}

	if _, err := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "DefaultClusterAlert"})); err != nil {
		t.Fatal(err)
	}
	inv.run(<-inv.queue)

	if _, err := inv.InvestigateManual(mkAlert(map[string]string{"alertname": "LabelClusterAlert", "cluster": "PROD-2"})); err != nil {
		t.Fatal(err)
	}
	inv.run(<-inv.queue)

	if len(seenClusters) != 2 || seenClusters[0] != "TST-1" || seenClusters[1] != "PROD-2" {
		t.Fatalf("expected req.Context.Cluster [TST-1, PROD-2], got %v", seenClusters)
	}
}

func TestRunUnattendedChat_NarrationStrippingAndSubagentFiltering(t *testing.T) {
	// 1. 剥离工具调用前的过渡旁白 + 过滤子代理 parent_id 事件
	md, sid, inTok, outTok, cost, err := runUnattendedChat(
		context.Background(),
		func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"s-narr"}`))
			emit("message_delta", json.RawMessage(`{"text":"我正在核对 Pod 日志与事件..."}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-1"}`))
			emit("message_delta", json.RawMessage(`{"text":"子代理中间推理不应混入","parent_id":"sub-1"}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-sub","parent_id":"sub-1"}`))
			emit("message_delta", json.RawMessage(`{"text":"下一步核对监控指标..."}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-2"}`))
			emit("message_delta", json.RawMessage(`{"text":"## 结论\n\n已确认事实：OrderPod 发生 OOMKilled。"}`))
			emit("done", json.RawMessage(`{"usage":{"input_tokens":12,"output_tokens":34},"total_cost_usd":0.12}`))
			return nil
		},
		func(ctx context.Context, sessionID, toolUseID, decision, reason string) error { return nil },
		&AgentChatRequest{},
	)
	if err != nil {
		t.Fatalf("runUnattendedChat 失败: %v", err)
	}
	if sid != "s-narr" || inTok != 12 || outTok != 34 || cost != 0.12 {
		t.Fatalf("元数据不符: sid=%s in=%d out=%d cost=%v", sid, inTok, outTok, cost)
	}
	if md != "## 结论\n\n已确认事实：OrderPod 发生 OOMKilled。" {
		t.Fatalf("应剥离前置旁白与子代理文本，实际: %q", md)
	}

	// 2. 尾段仅为短确认语时保留前序实质报告段
	shortTailMD, _, _, _, _, err := runUnattendedChat(
		context.Background(),
		func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"s-tail"}`))
			emit("message_delta", json.RawMessage(`{"text":"我正在核对告警上下文..."}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-1"}`))
			emit("message_delta", json.RawMessage(`{"text":"## 结论\n\n数据库死锁导致 504。\n\n## 建议\n\n优化事务索引。"}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-2"}`))
			emit("message_delta", json.RawMessage(`{"text":"已同步完成核查。"}`))
			emit("done", json.RawMessage(`{}`))
			return nil
		},
		func(ctx context.Context, sessionID, toolUseID, decision, reason string) error { return nil },
		&AgentChatRequest{},
	)
	if err != nil {
		t.Fatalf("短尾段场景失败: %v", err)
	}
	if !strings.Contains(shortTailMD, "数据库死锁导致 504。") || strings.Contains(shortTailMD, "我正在核对") {
		t.Fatalf("短尾段应保留实质报告并丢弃旁白: %q", shortTailMD)
	}

	// 3. result_error_max_turns 保留全部实质段并附加截断提示
	maxTurnsMD, _, _, _, _, err := runUnattendedChat(
		context.Background(),
		func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("resolved", json.RawMessage(`{"session_id":"s-max"}`))
			emit("message_delta", json.RawMessage(`{"text":"正在查询..."}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-1"}`))
			emit("message_delta", json.RawMessage(`{"text":"## 结论\n\n部分定位结论。"}`))
			emit("tool_call_start", json.RawMessage(`{"tool_use_id":"t-2"}`))
			emit("message_delta", json.RawMessage(`{"text":"继续核查中"}`))
			emit("error", json.RawMessage(`{"code":"result_error_max_turns","message":"max turns reached"}`))
			return nil
		},
		func(ctx context.Context, sessionID, toolUseID, decision, reason string) error { return nil },
		&AgentChatRequest{},
	)
	if err != nil {
		t.Fatalf("max_turns 应按部分完成返回: %v", err)
	}
	if !strings.Contains(maxTurnsMD, "部分定位结论") || !strings.Contains(maxTurnsMD, "达到最大轮次限制") {
		t.Fatalf("max_turns 应保留实质结论并附带提醒: %q", maxTurnsMD)
	}
}

func TestInvestigatorPushReport_WeComPDFAndFallback(t *testing.T) {
	inv, _, providers := newTestInvestigator(t, true)
	s := providers.Settings()
	s.Remediation.ExternalConsoleURL = "https://kubea.example.com"
	if err := providers.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}

	var pdfRenderCalls int
	inv.pdfRenderFn = func(ctx context.Context, htmlContent string) ([]byte, error) {
		pdfRenderCalls++
		return []byte("%PDF-1.4\n%%EOF"), nil
	}

	// 1. 无企微地址时，不得调用 Sidecar PDF 渲染
	inv.channels = func() map[string][]string { return map[string][]string{} }
	emptyRes, err := inv.PushReport(&AlertReport{ID: "r-0", AlertName: "NoHook"}, "wechat")
	if err != nil || len(emptyRes) != 0 || pdfRenderCalls != 0 {
		t.Fatalf("无企微地址应直接返回空结果且不调用渲染: res=%+v err=%v calls=%d", emptyRes, err, pdfRenderCalls)
	}

	// 2. 企微 PDF-only 推送（无 pending_approval 动作 -> optionalCardMd == ""）
	inv.channels = func() map[string][]string {
		return map[string][]string{"wechat": {"https://wecom.example/send?key=k-pdf"}}
	}
	var sentFilename, sentCard string
	var sentPDF []byte
	inv.sendWeComPDFFn = func(ctx context.Context, webhookURL, filename string, pdfBytes []byte, optionalCardMd string) error {
		sentFilename = filename
		sentPDF = pdfBytes
		sentCard = optionalCardMd
		return nil
	}
	r := &AlertReport{
		ID:        "r-pdf-only",
		AlertName: "PodCrashLoop",
		Severity:  "critical",
		StartsAt:  "2026-08-19T01:00:00Z",
		ReportMD:  "## 结论\n容器反复退出。",
	}
	res, err := inv.PushReport(r, "wechat")
	if err != nil || len(res) != 1 || !res[0].OK {
		t.Fatalf("企微 PDF 推送失败: err=%v res=%+v", err, res)
	}
	if string(sentPDF) != "%PDF-1.4\n%%EOF" || !strings.HasSuffix(sentFilename, ".pdf") || sentCard != "" {
		t.Fatalf("PDF-only 参数不符: file=%q card=%q", sentFilename, sentCard)
	}

	// 3. 含未过期 pending_approval 动作时附加 3 行待批提醒卡片
	r.RemediationActions = []RemediationAction{{
		Status:    RemediationStatusPending,
		RiskTier:  "L2",
		Summary:   "回滚 Deployment/pay-api",
		ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}}
	if _, err := inv.PushReport(r, "wechat"); err != nil {
		t.Fatalf("带待批自愈 PDF 推送失败: %v", err)
	}
	if !strings.Contains(sentCard, "回滚 Deployment/pay-api") || !strings.Contains(sentCard, "https://kubea.example.com/alerts?tab=reports&report=r-pdf-only") {
		t.Fatalf("应附带待批自愈卡片: %q", sentCard)
	}

	// 4. Sidecar PDF 渲染失败时自动回退文本 Markdown 推送（确保告警不丢失）
	inv.pdfRenderFn = func(ctx context.Context, htmlContent string) ([]byte, error) {
		return nil, errString("sidecar unavailable")
	}
	var fallbackCalled int
	inv.sendFn = func(client, url string, msg interface{}) error {
		fallbackCalled++
		if client != "wechat" {
			t.Fatalf("回退客户端不符: %s", client)
		}
		return nil
	}
	resFallback, err := inv.PushReport(r, "wechat")
	if err != nil || len(resFallback) != 1 || !resFallback[0].OK || fallbackCalled != 1 {
		t.Fatalf("PDF 失败应回退 Markdown 发送: err=%v res=%+v fallback=%d", err, resFallback, fallbackCalled)
	}

	// 5. 推送失败时，WeCom PDF 与通用/降级路径的 PushResult.Error 均不得泄漏 ?key= / ?access_token=
	inv.channels = func() map[string][]string {
		return map[string][]string{
			"wechat":   {"https://wecom.example/send?key=super-secret-wecom-key"},
			"dingtalk": {"https://dt.example/send?access_token=super-secret-ding-token"},
		}
	}
	inv.pdfRenderFn = func(ctx context.Context, htmlContent string) ([]byte, error) {
		return []byte("%PDF-1.4\n%%EOF"), nil
	}
	inv.sendWeComPDFFn = func(ctx context.Context, webhookURL, filename string, pdfBytes []byte, optionalCardMd string) error {
		return errString(`Post "https://qyapi.weixin.qq.com/cgi-bin/webhook/upload_media?key=super-secret-wecom-key&type=file": dial tcp timeout`)
	}
	weErrRes, err := inv.PushReport(r, "wechat")
	if err != nil || len(weErrRes) != 1 || weErrRes[0].OK {
		t.Fatalf("企微 PDF 失败应返回 1 条失败结果: err=%v res=%+v", err, weErrRes)
	}
	if strings.Contains(weErrRes[0].Error, "super-secret-wecom-key") {
		t.Fatalf("企微 PDF 错误信息不应泄漏 key: %q", weErrRes[0].Error)
	}

	inv.sendFn = func(client, url string, msg interface{}) error {
		return errString(`Post "` + url + `": dial tcp timeout`)
	}
	dingErrRes, err := inv.PushReport(r, "dingtalk")
	if err != nil || len(dingErrRes) != 1 || dingErrRes[0].OK {
		t.Fatalf("钉钉失败应返回 1 条失败结果: err=%v res=%+v", err, dingErrRes)
	}
	if strings.Contains(dingErrRes[0].Error, "super-secret-ding-token") {
		t.Fatalf("钉钉错误信息不应泄漏 access_token: %q", dingErrRes[0].Error)
	}
}
