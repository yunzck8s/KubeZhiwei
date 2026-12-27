package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestScheduleSetup(t *testing.T) (*AgentService, *AgentScheduleStore, *AgentScheduler, *AgentProvider) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SchedulesFile:       filepath.Join(dir, "agent_schedules.json"),
		ScheduleRunsFile:    filepath.Join(dir, "agent_schedule_runs.json"),
	}
	config.ApplyAgentDefaults(cfg)

	providers, err := NewAgentProviderStore(cfg.ProvidersFile)
	if err != nil {
		t.Fatal(err)
	}
	p := createTestProvider(t, providers, AgentTemplateDeepseek, "sk-sched-test-key")
	if err := providers.UpdateSettings(AgentSceneSettings{
		Investigate: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: AgentEffortHigh},
		Remediation: AgentRemediationSettings{
			ExternalConsoleURL: "https://kubea.example.com",
		},
	}); err != nil {
		t.Fatal(err)
	}
	sessions, err := NewAgentSessionStore(cfg.SessionsFile)
	if err != nil {
		t.Fatal(err)
	}
	agent := &AgentService{
		cfg:       cfg,
		Providers: providers,
		Sessions:  sessions,
	}
	store, err := NewAgentScheduleStore(cfg.SchedulesFile, cfg.ScheduleRunsFile)
	if err != nil {
		t.Fatal(err)
	}
	sched := NewAgentScheduler(agent, store)
	return agent, store, sched, p
}

func TestScheduleConfigDefaultsAndStoreLifecycle(t *testing.T) {
	cfg := &config.AgentConfig{}
	config.ApplyAgentDefaults(cfg)
	if cfg.SchedulesFile != config.AgentDefaultSchedulesFile || cfg.ScheduleRunsFile != config.AgentDefaultScheduleRunsFile {
		t.Fatalf("ApplyAgentDefaults did not set schedule paths: %+v", cfg)
	}

	dir := t.TempDir()
	schedFile := filepath.Join(dir, "agent_schedules.json")
	runsFile := filepath.Join(dir, "agent_schedule_runs.json")

	// Seed builtin schedule
	store, err := NewAgentScheduleStore(schedFile, runsFile)
	if err != nil {
		t.Fatal(err)
	}
	builtin := store.GetSchedule(BuiltinClusterInspectionScheduleID)
	if builtin == nil || !builtin.Builtin || builtin.Enabled || builtin.Cron != "0 9 * * *" ||
		builtin.Timezone != "Asia/Shanghai" || !builtin.GenerateHTMLReport ||
		builtin.NotifyMode != "auto_report" || builtin.AllowWeComTool ||
		builtin.MaxTurns != 50 || builtin.TimeoutMinutes != 10 {
		t.Fatalf("builtin schedule defaults mismatch: %+v", builtin)
	}
	if !strings.Contains(builtin.Prompt, "最多 50 次只读工具调用") || strings.Contains(builtin.Prompt, "最多 5 次只读工具调用") {
		t.Fatalf("builtin prompt should allow 50 readonly tool calls: %s", builtin.Prompt)
	}

	// Non-nil slices JSON contract
	rawSched, err := json.Marshal(builtin)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSched), `"wecom_targets":[]`) {
		t.Fatalf("expected non-null empty wecom_targets array in JSON: %s", rawSched)
	}

	// Cannot delete builtin
	if err := store.DeleteSchedule(BuiltinClusterInspectionScheduleID); err == nil {
		t.Fatal("deleting builtin schedule should fail")
	}

	// User modification preserved on reload
	updated := *builtin
	updated.Cron = "30 10 * * 1-5"
	updated.Enabled = true
	if _, err := store.UpdateSchedule(builtin.ID, updated); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewAgentScheduleStore(schedFile, runsFile)
	if err != nil {
		t.Fatal(err)
	}
	afterReload := reloaded.GetSchedule(BuiltinClusterInspectionScheduleID)
	if afterReload.Cron != "30 10 * * 1-5" || !afterReload.Enabled || !afterReload.Builtin {
		t.Fatalf("reload overwrote user modification: %+v", afterReload)
	}

	// ResetBuiltinSchedule restores default config
	reset, err := reloaded.ResetBuiltinSchedule(BuiltinClusterInspectionScheduleID)
	if err != nil {
		t.Fatal(err)
	}
	if reset.Cron != "0 9 * * *" || reset.Enabled {
		t.Fatalf("reset builtin failed: %+v", reset)
	}

	// Stale running run marked failed on startup + max 200 pruning deletes orphaned HTML
	var oldestRunID string
	for i := 0; i < 205; i++ {
		r, err := reloaded.CreateRun(reset, ScheduleTriggerManual)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldestRunID = r.ID
		}
		if _, err := reloaded.SaveReportHTML(r.ID, "<html>report</html>"); err != nil {
			t.Fatal(err)
		}
		if i < 204 {
			r.Status = ScheduleRunStatusSucceeded
			_ = reloaded.UpdateRun(r)
		}
		// Leave latest (i==204) in "running" state to test startup recovery
	}
	if _, err := os.Stat(reloaded.ReportPath(oldestRunID)); !os.IsNotExist(err) {
		t.Fatalf("expected evicted oldest report %s to be deleted, err=%v", oldestRunID, err)
	}
	if gotRuns := reloaded.ListRuns("", "", 0); len(gotRuns) != 200 {
		t.Fatalf("expected max 200 retained runs, got %d", len(gotRuns))
	}

	restarted, err := NewAgentScheduleStore(schedFile, runsFile)
	if err != nil {
		t.Fatal(err)
	}
	runsAfterRestart := restarted.ListRuns("", "", 1)
	if len(runsAfterRestart) != 1 || runsAfterRestart[0].Status != ScheduleRunStatusFailed ||
		!strings.Contains(runsAfterRestart[0].Error, "服务重启") {
		t.Fatalf("expected stale running run recovered to failed, got: %+v", runsAfterRestart)
	}

	// Corrupt files backed up cleanly
	if err := os.WriteFile(schedFile, []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runsFile, []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewAgentScheduleStore(schedFile, runsFile)
	if err != nil {
		t.Fatalf("corrupt file recovery failed: %v", err)
	}
	if recovered.GetSchedule(BuiltinClusterInspectionScheduleID) == nil {
		t.Fatal("builtin schedule should be re-seeded after corrupt backup")
	}
}

func TestScheduleNotifyTokensAndQuota(t *testing.T) {
	_, _, sched, _ := newTestScheduleSetup(t)

	tok := sched.IssueNotifyToken("sr-test1")
	for i := 0; i < 5; i++ {
		runID, ok, reason := sched.ConsumeNotifyToken(tok)
		if !ok || runID != "sr-test1" || reason != "" {
			t.Fatalf("consume #%d failed: runID=%s ok=%v reason=%s", i+1, runID, ok, reason)
		}
	}
	// 6th call rejected
	if _, ok, _ := sched.ConsumeNotifyToken(tok); ok {
		t.Fatal("6th consume should exceed limit of 5")
	}
	// Revoked token rejected
	tok2 := sched.IssueNotifyToken("sr-test2")
	sched.RevokeNotifyToken(tok2)
	if _, ok, _ := sched.ConsumeNotifyToken(tok2); ok {
		t.Fatal("revoked token should be rejected")
	}
	if _, ok, _ := sched.ConsumeNotifyToken(""); ok {
		t.Fatal("empty token should be rejected")
	}
}

func TestSchedulerExecuteRunDualWriteAndWeCom(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{}
	K8s.SetDefaultClusterForTest("TST-1")

	agent, store, sched, _ := newTestScheduleSetup(t)

	var compiledMeta ScheduleHTMLReportInput
	var deliveredTitle, deliveredCard, deliveredHTML, deliveredFilename string
	var deliveredTargets []string
	var attachedPromptExtra string

	sched.compileReportHTML = func(in ScheduleHTMLReportInput, md string) string {
		compiledMeta = in
		return "<!doctype html><html><body>" + in.Title + "</body></html>"
	}
	sched.deliverWeComReport = func(_ context.Context, targets []string, title, summaryMd, htmlContent, filename string) (string, string) {
		deliveredTargets = append([]string{}, targets...)
		deliveredTitle = title
		deliveredCard = summaryMd
		deliveredHTML = htmlContent
		deliveredFilename = filename
		return ScheduleWeComSent, "已推送 1 个目标"
	}
	sched.attachScheduleChatReq = func(req *AgentChatRequest, notifyToken, systemPromptExtra string) {
		attachedPromptExtra = systemPromptExtra
	}
	sched.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		if req.Kind != "schedule" || req.PermissionMode != agentUnattendedPermissionMode {
			t.Errorf("unexpected chat req: %+v", req)
		}
		if req.Context == nil || req.Context.Cluster != "TST-1" {
			t.Errorf("expected req.Context.Cluster=TST-1, got %+v", req.Context)
		}
		if req.SessionID == "" {
			t.Error("expected pre-created session ID")
		}
		emit("resolved", json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, req.SessionID)))
		emit("message_delta", json.RawMessage(`{"text":"健康等级：需关注\n\n## 巡检结论\nRedis 内存偏高。\n\n"}`))
		emit("message_delta", json.RawMessage("{\"text\":\"```a2ui\\n{\\\"version\\\":\\\"1.0\\\"}\\n```\\n\"}"))
		emit("done", json.RawMessage(`{"usage":{"input_tokens":120,"output_tokens":45},"total_cost_usd":0.012}`))
		return nil
	}
	sched.confirmFn = func(_ context.Context, _, _, _, _ string) error { return nil }

	s := store.GetSchedule(BuiltinClusterInspectionScheduleID)
	cp := *s
	cp.WeComTargets = []string{"wecom-ops"}
	if _, err := sched.UpdateSchedule(s.ID, cp); err != nil {
		t.Fatal(err)
	}

	run, err := sched.TriggerNow(s.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Wait for completion
	deadline := time.Now().Add(5 * time.Second)
	var finalRun *AgentScheduleRun
	for time.Now().Before(deadline) {
		r := sched.GetRun(run.ID)
		if r != nil && r.Status != ScheduleRunStatusRunning {
			finalRun = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalRun == nil || finalRun.Status != ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded run, got %+v", finalRun)
	}
	if finalRun.HealthLevel != ScheduleHealthWarning {
		t.Fatalf("expected warning health level, got %s", finalRun.HealthLevel)
	}
	if strings.Contains(finalRun.SummaryMarkdown, "```") || strings.Contains(finalRun.SummaryMarkdown, "version") {
		t.Fatalf("summary_markdown should strip a2ui fences: %s", finalRun.SummaryMarkdown)
	}
	if !finalRun.HasHTMLReport || finalRun.ReportFile == "" {
		t.Fatalf("expected HTML report saved: %+v", finalRun)
	}
	htmlBytes, err := sched.ReadRunReportHTML(finalRun.ID)
	if err != nil || !strings.Contains(string(htmlBytes), s.Name) {
		t.Fatalf("ReadRunReportHTML failed: err=%v body=%s", err, string(htmlBytes))
	}

	// Verify session workspace copy exists
	sess := agent.Sessions.Get(finalRun.SessionID)
	if sess == nil || sess.Kind != "schedule" {
		t.Fatalf("expected persisted schedule session, got %+v", sess)
	}
	wsDir := filepath.Join(filepath.Dir(agent.cfg.SessionsFile), "workspaces", sess.WorkspaceID)
	entries, err := os.ReadDir(wsDir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "inspection-report-") {
		t.Fatalf("expected inspection-report-*.html in workspace %s: err=%v entries=%v", wsDir, err, entries)
	}

	// Verify WeCom delivery & console URL
	if deliveredTitle != s.Name || len(deliveredTargets) != 1 || deliveredTargets[0] != "wecom-ops" {
		t.Fatalf("unexpected WeCom delivery: title=%q targets=%v", deliveredTitle, deliveredTargets)
	}
	wantSession := "https://kubea.example.com/ai-assistant?session=" + sess.ID
	if compiledMeta.ConsoleURL != "https://kubea.example.com" || compiledMeta.SessionURL != wantSession || !strings.Contains(deliveredCard, wantSession) {
		t.Fatalf("expected root ConsoleURL + session URL %q in meta=(%q, %q) and card=%q", wantSession, compiledMeta.ConsoleURL, compiledMeta.SessionURL, deliveredCard)
	}
	if deliveredHTML == "" || deliveredFilename == "" {
		t.Fatal("expected HTML attachment passed to deliverWeComReport")
	}
	if !strings.Contains(attachedPromptExtra, "禁止重复调用 send_wecom_notification") {
		t.Fatalf("expected auto_report system prompt guard, got: %s", attachedPromptExtra)
	}
	if finalRun.WeComStatus != ScheduleWeComSent || finalRun.InputTokens != 120 || finalRun.OutputTokens != 45 {
		t.Fatalf("unexpected run metrics/wecom: %+v", finalRun)
	}

	// Manual PushRunToWeCom re-pushes
	pushRes, err := sched.PushRunToWeCom(finalRun.ID, []string{"custom-target"})
	if err != nil || pushRes.Sent != 1 || len(deliveredTargets) != 1 || deliveredTargets[0] != "custom-target" {
		t.Fatalf("PushRunToWeCom failed: res=%+v err=%v targets=%v", pushRes, err, deliveredTargets)
	}
}

func TestSchedulerConcurrencyDedupeNonOverlapAndCancel(t *testing.T) {
	_, _, sched, _ := newTestScheduleSetup(t)
	defer sched.Stop()

	var currentConcurrent atomic.Int32
	var maxObserved atomic.Int32
	gate := make(chan struct{})

	sched.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		cur := currentConcurrent.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer currentConcurrent.Add(-1)

		select {
		case <-gate:
			emit("message_delta", json.RawMessage(`{"text":"健康等级：健康\n一切正常"}`))
			emit("done", json.RawMessage(`{}`))
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Create 3 schedules and trigger all 3 manually: semaphore size 2 must cap concurrency at 2
	var ids []string
	for i := 0; i < 3; i++ {
		view, err := sched.CreateSchedule(AgentSchedule{
			Name:     fmt.Sprintf("并发任务-%d", i),
			Cron:     "0 * * * *",
			Timezone: "Asia/Shanghai",
			Prompt:   "巡检",
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, view.ID)
	}

	var runs []*AgentScheduleRun
	for _, id := range ids {
		r, err := sched.TriggerNow(id)
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}

	// Non-overlap: re-triggering active schedule must fail
	if _, err := sched.TriggerNow(ids[0]); err == nil {
		t.Fatal("expected non-overlap error when triggering active schedule")
	}

	// Cancel run #3 while queued/running
	canceledRun, err := sched.CancelRun(runs[2].ID)
	if err != nil || canceledRun.Status != ScheduleRunStatusCanceled {
		t.Fatalf("expected canceled run, got %+v err=%v", canceledRun, err)
	}

	// Allow remaining 2 to finish
	time.Sleep(60 * time.Millisecond)
	close(gate)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r0 := sched.GetRun(runs[0].ID)
		r1 := sched.GetRun(runs[1].ID)
		if r0 != nil && r1 != nil && r0.Status == ScheduleRunStatusSucceeded && r1.Status == ScheduleRunStatusSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if maxObserved.Load() > 2 {
		t.Fatalf("global semaphore violated: max concurrency %d > 2", maxObserved.Load())
	}

	// Minute-slot dedupe on tick
	var cronCalls atomic.Int32
	sched.chatFn = func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		cronCalls.Add(1)
		emit("message_delta", json.RawMessage(`{"text":"健康等级：健康\nOK"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}
	if _, err := sched.ToggleSchedule(ids[0], true); err != nil {
		t.Fatal(err)
	}
	sh, _ := LoadScheduleLocation("Asia/Shanghai")
	matchTime := time.Date(2026, 11, 23, 14, 0, 5, 0, sh)
	sched.tick(matchTime)
	sched.tick(matchTime.Add(15 * time.Second))
	sched.tick(matchTime.Add(30 * time.Second))

	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		if len(sched.ListRuns(ids[0], ScheduleRunStatusSucceeded, 10)) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if cronCalls.Load() != 1 {
		t.Fatalf("minute-slot dedupe failed: expected 1 cron run, got %d", cronCalls.Load())
	}

	// NextView check
	views := sched.ListViews()
	if len(views) < 4 {
		t.Fatalf("expected >=4 views, got %d", len(views))
	}
	for _, v := range views {
		if v.ID == ids[0] && v.NextRunAt == "" {
			t.Fatalf("enabled schedule should have non-empty next_run_at: %+v", v)
		}
	}
}

func TestSchedulerProviderFallbackAgentToolModeAndStartStop(t *testing.T) {
	agent, _, sched, p1 := newTestScheduleSetup(t)
	p2 := createTestProvider(t, agent.Providers, AgentTemplateDeepseek, "sk-chat-default-key")

	// Start/Stop idempotency
	sched.tickInterval = 50 * time.Millisecond
	sched.Start()
	sched.Start()
	sched.Stop()
	sched.Stop()

	// Fresh scheduler for execution tests
	sched2 := NewAgentScheduler(agent, sched.store)
	defer sched2.Stop()

	// 1. agent_tool mode: issues notify token during run, revokes after run, does not auto-deliver
	var capturedToken string
	var tokenValidInsideRun bool
	var autoDelivered atomic.Int32
	sched2.deliverWeComReport = func(_ context.Context, _ []string, _, _, _, _ string) (string, string) {
		autoDelivered.Add(1)
		return ScheduleWeComSent, "ok"
	}
	sched2.attachScheduleChatReq = func(_ *AgentChatRequest, notifyToken, _ string) {
		capturedToken = notifyToken
	}
	sched2.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		if capturedToken != "" {
			_, ok, _ := sched2.ConsumeNotifyToken(capturedToken)
			tokenValidInsideRun = ok
		}
		emit("message_delta", json.RawMessage(`{"text":"健康等级：异常\n数据库连接池耗尽"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}

	view, err := sched2.CreateSchedule(AgentSchedule{
		Name:               "按需通知巡检",
		Cron:               "0 8 * * *",
		Timezone:           "Asia/Shanghai",
		Prompt:             "检查异常",
		NotifyMode:         ScheduleNotifyModeAgentTool,
		AllowWeComTool:     true,
		GenerateHTMLReport: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sched2.TriggerNow(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r := sched2.GetRun(run.ID)
		if r != nil && r.Status != ScheduleRunStatusRunning {
			run = r
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run.Status != ScheduleRunStatusSucceeded || run.HealthLevel != ScheduleHealthCritical {
		t.Fatalf("expected succeeded critical run, got %+v", run)
	}
	if capturedToken == "" || !tokenValidInsideRun {
		t.Fatalf("expected valid notify token inside run: tok=%q valid=%v", capturedToken, tokenValidInsideRun)
	}
	if _, ok, _ := sched2.ConsumeNotifyToken(capturedToken); ok {
		t.Fatal("notify token should be revoked after run completion")
	}
	if autoDelivered.Load() != 0 {
		t.Fatalf("agent_tool mode must not auto-deliver report, got %d", autoDelivered.Load())
	}
	if run.ProviderName != p1.Name {
		t.Fatalf("expected Investigate provider %s, got %s", p1.Name, run.ProviderName)
	}

	// 2. Fallback from Investigate -> first enabled platform provider when Investigate is cleared
	if _, err := agent.Providers.Update(p1.ID, AgentProvider{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := agent.Providers.UpdateSettings(AgentSceneSettings{}); err != nil {
		t.Fatal(err)
	}
	var usedProviderID string
	sched2.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		usedProviderID = req.ProviderID
		emit("message_delta", json.RawMessage(`{"text":"无等级头\n巡检结束"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}
	run2, err := sched2.TriggerNow(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r := sched2.GetRun(run2.ID)
		if r != nil && r.Status != ScheduleRunStatusRunning {
			run2 = r
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run2.Status != ScheduleRunStatusSucceeded || usedProviderID != p2.ID || run2.HealthLevel != ScheduleHealthUnknown {
		t.Fatalf("expected enabled platform provider fallback + unknown health: run=%+v provider=%s", run2, usedProviderID)
	}

	// 3. ListViews JSON non-nil slice check + DeleteSchedule succeeds
	rawViews, err := json.Marshal(sched2.ListViews())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawViews), `"wecom_targets":null`) {
		t.Fatalf("ListViews marshaled null wecom_targets: %s", rawViews)
	}
	if err := sched2.DeleteSchedule(view.ID); err != nil {
		t.Fatalf("DeleteSchedule failed: %v", err)
	}
}

func TestStage2ScheduleWiringAndMCPNotifyTokenIntegration(t *testing.T) {
	savedSched := AgentSched
	savedConsumer := scheduleNotifyTokenConsumer
	savedNotify := NotifyStore
	savedAgent := Agent
	t.Cleanup(func() {
		if AgentSched != nil && AgentSched != savedSched {
			AgentSched.Stop()
		}
		AgentSched = savedSched
		scheduleNotifyTokenConsumer = savedConsumer
		NotifyStore = savedNotify
		Agent = savedAgent
		config.SetNotificationConfig(nil, nil)
	})

	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SchedulesFile:       filepath.Join(dir, "agent_schedules.json"),
		ScheduleRunsFile:    filepath.Join(dir, "agent_schedule_runs.json"),
	}
	InitAgentService(cfg)
	if err := InitAgentScheduler(Agent, cfg); err != nil {
		t.Fatalf("InitAgentScheduler failed: %v", err)
	}
	if AgentSched == nil || scheduleNotifyTokenConsumer == nil {
		t.Fatal("InitAgentScheduler did not bind AgentSched and scheduleNotifyTokenConsumer")
	}

	// Verify real compileReportHTML produces self-contained CDS 2.0 HTML with metadata
	compiled := AgentSched.compileReportHTML(ScheduleHTMLReportInput{
		Title: "日常巡检", Subtitle: "定时巡检 · 健康", Cluster: "TST-1",
		GeneratedAt: "2026-11-23 09:00:00", HealthLevel: ScheduleHealthHealthy,
		DurationText: "12.0s", ConsoleURL: "https://kubea.example.com/ai-assistant?session=s-1",
	}, "健康等级：健康\n\n一切正常。")
	if !strings.Contains(compiled, "日常巡检") || !strings.Contains(compiled, "https://kubea.example.com/ai-assistant?session=s-1") {
		t.Fatalf("compileReportHTML missing title or console URL")
	}

	// Verify attachScheduleChatReq populates ScheduleNotifyToken & SystemPromptExtra
	chatReq := &AgentChatRequest{}
	AgentSched.attachScheduleChatReq(chatReq, "snt-tok", "extra prompt")
	if chatReq.ScheduleNotifyToken != "snt-tok" || chatReq.SystemPromptExtra != "extra prompt" {
		t.Fatalf("attachScheduleChatReq mismatch: %+v", chatReq)
	}

	// Verify deliverWeComReport skipped when no WeCom targets configured
	ns, err := NewNotifierStore(filepath.Join(dir, "notifiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	NotifyStore = ns
	config.SetNotificationConfig(nil, nil)
	st, detail := AgentSched.deliverWeComReport(context.Background(), nil, "巡检", "摘要", "", "")
	if st != ScheduleWeComSkipped {
		t.Fatalf("expected skipped when no WeCom targets configured, got %s (%s)", st, detail)
	}

	// Add a target and verify non-matching selector returns failed (not skipped)
	config.SetNotificationConfig([]string{"wechat"}, map[string][]string{
		"wechat": {"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=secret-sched-key"},
	})
	st, detail = AgentSched.deliverWeComReport(context.Background(), []string{"missing-target"}, "巡检", "摘要", "", "")
	if st != ScheduleWeComFailed || strings.Contains(detail, "secret-sched-key") {
		t.Fatalf("expected failed without key leak, got %s (%s)", st, detail)
	}

	// Verify MCPHandler forwards X-Kubea-Schedule-Notify-Run -> scheduleNotifyTokenConsumer end-to-end
	withMockWebhookServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	})
	tok := AgentSched.IssueNotifyToken("sr-mcp-1")
	defer AgentSched.RevokeNotifyToken(tok)

	mcpSrv := httptest.NewServer(Agent.MCPHandler())
	t.Cleanup(mcpSrv.Close)

	schedScope := BuildSystemAgentExecutionScope(AgentSessionKindSchedule, "", false, true)
	scopeTok, err := SignAgentMCPScopeToken(AgentMCPScopeSigningSecret(Agent), schedScope)
	if err != nil {
		t.Fatalf("SignAgentMCPScopeToken failed: %v", err)
	}
	headerHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.Header.Set("X-Kubea-Schedule-Notify-Run", tok)
			clone.Header.Set("X-Kubea-MCP-Scope", scopeTok)
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "sched-mcp-test", Version: "v0"}, nil)
	sess, err := mcpClient.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL, HTTPClient: headerHTTP}, nil)
	if err != nil {
		t.Fatalf("connect MCP server failed: %v", err)
	}
	defer sess.Close()

	for i := 0; i < 5; i++ {
		out := callToolText(t, sess, "send_wecom_notification", map[string]any{
			"mode":    "markdown",
			"title":   "定时巡检按需推送",
			"content": fmt.Sprintf("第 %d 条消息", i+1),
		})
		if strings.HasPrefix(out, "ERROR:") {
			t.Fatalf("call #%d through MCPHandler failed: %s", i+1, out)
		}
	}
	if out := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode":    "markdown",
		"title":   "超限测试",
		"content": "第 6 条应被限额拦截",
	}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("6th call through MCPHandler should be rejected by quota, got: %s", out)
	}
}

func TestSchedulerCancelAndAutoReportWithTool(t *testing.T) {
	_, _, sched, _ := newTestScheduleSetup(t)

	// 1. auto_report + AllowWeComTool=true: 签发 notifyToken、Prompt 携带 targets、HTML 分离 ConsoleURL 与 SessionURL
	var gotNotifyTok, gotSysPrompt string
	var gotCompileIn ScheduleHTMLReportInput
	var gotDeliverFile string
	sched.chatFn = func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
		gotNotifyTok = req.ScheduleNotifyToken
		gotSysPrompt = req.SystemPromptExtra
		emit("message_delta", json.RawMessage(`{"text":"健康等级：需关注\n发现 Pod 重启"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}
	sched.compileReportHTML = func(in ScheduleHTMLReportInput, md string) string {
		gotCompileIn = in
		return "<html><body>report</body></html>"
	}
	sched.deliverWeComReport = func(_ context.Context, targets []string, title, summaryMd, htmlContent, filename string) (string, string) {
		gotDeliverFile = filename
		return ScheduleWeComSent, "已推送 1 个企微机器人"
	}

	view, err := sched.CreateSchedule(AgentSchedule{
		Name:               "混合通知巡检",
		Cron:               "0 8 * * *",
		Timezone:           "Asia/Shanghai",
		Prompt:             "检查集群状态",
		NotifyMode:         ScheduleNotifyModeAutoReport,
		AllowWeComTool:     true,
		WeComTargets:       []string{"ops-group"},
		GenerateHTMLReport: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := sched.TriggerNow(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r := sched.GetRun(run.ID)
		if r != nil && r.Status != ScheduleRunStatusRunning {
			run = r
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if run.Status != ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded run, got %+v", run)
	}
	if gotNotifyTok == "" {
		t.Fatal("expected notifyToken issued when auto_report + AllowWeComTool=true")
	}
	if !strings.Contains(gotSysPrompt, "ops-group") || !strings.Contains(gotSysPrompt, "send_wecom_notification") {
		t.Fatalf("expected SystemPromptExtra to mention ops-group and send_wecom_notification, got: %s", gotSysPrompt)
	}
	if gotCompileIn.ConsoleURL != "https://kubea.example.com" || gotCompileIn.SessionURL != "https://kubea.example.com/ai-assistant?session="+run.SessionID {
		t.Fatalf("expected separated ConsoleURL and SessionURL, got console=%q session=%q", gotCompileIn.ConsoleURL, gotCompileIn.SessionURL)
	}
	if !strings.HasSuffix(gotDeliverFile, ".html") {
		t.Fatalf("expected .html reportFilename passed to deliverWeComReport, got %q", gotDeliverFile)
	}

	// 2. CancelRun 在 chatFn 无视 ctx 返回 nil 时阻止企微投递并保留 SessionID
	var deliveredAfterCancel atomic.Int32
	inChat := make(chan struct{})
	proceedChat := make(chan struct{})
	sched.chatFn = func(ctx context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		close(inChat)
		<-proceedChat
		emit("message_delta", json.RawMessage(`{"text":"健康等级：健康\nok"}`))
		emit("done", json.RawMessage(`{}`))
		return nil
	}
	sched.deliverWeComReport = func(_ context.Context, _ []string, _, _, _, _ string) (string, string) {
		deliveredAfterCancel.Add(1)
		return ScheduleWeComSent, "should not deliver"
	}

	runCancel1, err := sched.TriggerNow(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-inChat
	doneCancel := make(chan *AgentScheduleRun, 1)
	go func() {
		canceled, cerr := sched.CancelRun(runCancel1.ID)
		if cerr != nil {
			t.Errorf("CancelRun failed: %v", cerr)
		}
		doneCancel <- canceled
	}()
	time.Sleep(50 * time.Millisecond)
	close(proceedChat)
	canceled1 := <-doneCancel
	if canceled1.Status != ScheduleRunStatusCanceled || canceled1.SessionID == "" {
		t.Fatalf("expected canceled run preserving SessionID, got %+v", canceled1)
	}
	if deliveredAfterCancel.Load() != 0 {
		t.Fatalf("canceled run must not deliver WeCom report, got %d deliveries", deliveredAfterCancel.Load())
	}

	// 3. CancelRun 超时兜底仍保留 executeRun 写入的 SessionID
	hangStarted := make(chan struct{})
	releaseHang := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseHang:
		default:
			close(releaseHang)
		}
	})
	sched.chatFn = func(ctx context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
		close(hangStarted)
		<-releaseHang
		return context.Canceled
	}
	runCancel2, err := sched.TriggerNow(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	<-hangStarted
	canceled2, err := sched.CancelRun(runCancel2.ID)
	if err != nil {
		t.Fatalf("CancelRun timeout fallback failed: %v", err)
	}
	if canceled2.Status != ScheduleRunStatusCanceled || canceled2.SessionID == "" {
		t.Fatalf("CancelRun timeout fallback should preserve SessionID, got %+v", canceled2)
	}
}

func TestScheduleStoreUpgradesLegacyBuiltinPromptLimitOnly(t *testing.T) {
	dir := t.TempDir()
	schedFile := filepath.Join(dir, "agent_schedules.json")
	runsFile := filepath.Join(dir, "agent_schedule_runs.json")

	legacyBuiltin := defaultBuiltinClusterInspectionSchedule("2026-11-30T00:00:00Z")
	legacyBuiltin.Enabled = true
	legacyBuiltin.Cron = "15 8 * * *"
	legacyBuiltin.Prompt = strings.ReplaceAll(legacyBuiltin.Prompt, "最多 50 次只读工具调用", "最多 5 次只读工具调用")

	customSched := &AgentSchedule{
		ID:       "sched-custom01",
		Name:     "自定义任务",
		Builtin:  false,
		Enabled:  true,
		Cron:     "0 10 * * *",
		Timezone: "Asia/Shanghai",
		Prompt:   "请巡检并在异常时仅针对发现的异常信号按需下钻（最多 5 次只读工具调用）。",
	}

	if err := writeAtomicJSON0600(schedFile, agentSchedulesFile{
		Schedules: []*AgentSchedule{legacyBuiltin, customSched},
	}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewAgentScheduleStore(schedFile, runsFile)
	if err != nil {
		t.Fatal(err)
	}
	gotBuiltin := reloaded.GetSchedule(BuiltinClusterInspectionScheduleID)
	if gotBuiltin == nil || !gotBuiltin.Enabled || gotBuiltin.Cron != "15 8 * * *" {
		t.Fatalf("builtin user settings lost during migration: %+v", gotBuiltin)
	}
	if !strings.Contains(gotBuiltin.Prompt, "最多 50 次只读工具调用") || strings.Contains(gotBuiltin.Prompt, "最多 5 次只读工具调用") {
		t.Fatalf("legacy builtin prompt was not migrated to 50: %s", gotBuiltin.Prompt)
	}
	gotCustom := reloaded.GetSchedule("sched-custom01")
	if gotCustom == nil || gotCustom.Prompt != customSched.Prompt {
		t.Fatalf("custom schedule prompt should not be modified: %+v", gotCustom)
	}
}
