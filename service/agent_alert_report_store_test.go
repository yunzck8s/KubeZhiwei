package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestReportStore(t *testing.T) *AgentAlertReportStore {
	t.Helper()
	s, err := NewAgentAlertReportStore(filepath.Join(t.TempDir(), "reports.json"))
	if err != nil {
		t.Fatalf("创建 report store 失败: %v", err)
	}
	return s
}

func startTestReport(t *testing.T, s *AgentAlertReportStore, fp, startsAt string) *AlertReport {
	t.Helper()
	r, shouldRun, err := s.Start(fp, startsAt, "HighErrorRate", "critical",
		map[string]string{"alertname": "HighErrorRate", "severity": "critical"},
		map[string]string{"summary": "错误率超阈值"})
	if err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	if !shouldRun {
		t.Fatalf("首次 Start 应返回 shouldRun=true")
	}
	return r
}

// Start 去重 / 完成后重新分析 / 状态流转
func TestAlertReportStoreLifecycle(t *testing.T) {
	s := newTestReportStore(t)
	r := startTestReport(t, s, "fp1", "2026-08-19T01:00:00Z")
	if r.Status != AlertReportRunning || r.ID == "" {
		t.Fatalf("新报告应为 running 且有 id: %+v", r)
	}

	// 同键 running 中去重
	dup, shouldRun, err := s.Start("fp1", "2026-08-19T01:00:00Z", "HighErrorRate", "critical", nil, nil)
	if err != nil || shouldRun || dup.ID != r.ID {
		t.Fatalf("running 中重复 Start 应去重: shouldRun=%v id=%s err=%v", shouldRun, dup.ID, err)
	}

	// 完成
	if err := s.Complete(r.ID, "s-abc", "DeepSeek", "deepseek-v4-pro", "high", "## 根因\nxxx", 100, 200, 0.01); err != nil {
		t.Fatalf("Complete 失败: %v", err)
	}
	got := s.Get(r.ID)
	if got.Status != AlertReportDone || got.ReportMD == "" || got.SessionID != "s-abc" || got.FinishedAt == "" {
		t.Fatalf("Complete 后字段不符: %+v", got)
	}

	// done 后同键再 Start = 重新分析（重置 running）
	r2, shouldRun, err := s.Start("fp1", "2026-08-19T01:00:00Z", "HighErrorRate", "critical", nil, nil)
	if err != nil || !shouldRun || r2.ID != r.ID {
		t.Fatalf("done 后重新分析应复用记录并重置: shouldRun=%v id=%s err=%v", shouldRun, r2.ID, err)
	}
	if r2.Status != AlertReportRunning || r2.ReportMD != "" || r2.SessionID != "" {
		t.Fatalf("重新分析应清空上次结果: %+v", r2)
	}

	// 失败
	if err := s.Fail(r.ID, "sidecar 500"); err != nil {
		t.Fatalf("Fail 失败: %v", err)
	}
	if got := s.Get(r.ID); got.Status != AlertReportFailed || got.Error != "sidecar 500" {
		t.Fatalf("Fail 后字段不符: %+v", got)
	}
}

// Lookup 的 starts_at 归一化：同一时刻不同时区格式应命中同一条
func TestAlertReportStoreLookupNormalize(t *testing.T) {
	s := newTestReportStore(t)
	r := startTestReport(t, s, "fp1", "2026-08-19T09:00:00+08:00") // = 01:00:00Z
	if r.StartsAt != "2026-08-19T01:00:00Z" {
		t.Fatalf("starts_at 应归一为 UTC: %s", r.StartsAt)
	}
	if got := s.Lookup("fp1", "2026-08-19T01:00:00.000Z"); got == nil || got.ID != r.ID {
		t.Fatalf("归一化后 Lookup 应命中: %+v", got)
	}
	if got := s.Lookup("fp1", "2026-08-19T02:00:00Z"); got != nil {
		t.Fatalf("不同 starts_at 不应命中: %+v", got)
	}
	if got := s.Lookup("nope", "2026-08-19T01:00:00Z"); got != nil {
		t.Fatalf("不同 fingerprint 不应命中: %+v", got)
	}
}

// List：新→旧、剥离 report_md、status/limit 过滤
func TestAlertReportStoreList(t *testing.T) {
	s := newTestReportStore(t)
	for i := 0; i < 3; i++ {
		r := startTestReport(t, s, fmt.Sprintf("fp%d", i), fmt.Sprintf("2026-08-19T01:0%d:00Z", i))
		if i < 2 {
			if err := s.Complete(r.ID, "s", "p", "m", "high", "md", 1, 2, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := s.List("", 0)
	if len(all) != 3 || all[0].Fingerprint != "fp2" {
		t.Fatalf("列表应新→旧: %+v", all)
	}
	if all[0].ReportMD != "" {
		t.Fatal("列表摘要不应含 report_md")
	}
	done := s.List(AlertReportDone, 0)
	if len(done) != 2 {
		t.Fatalf("status 过滤不符: %d", len(done))
	}
	if l := s.List("", 1); len(l) != 1 {
		t.Fatalf("limit 不符: %d", len(l))
	}
}

// 容量淘汰 + 落盘重载
func TestAlertReportStoreEvictAndReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "reports.json")
	s, err := NewAgentAlertReportStore(file)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < alertReportMaxKeep+10; i++ {
		if _, _, err := s.Start(fmt.Sprintf("fp%d", i), "2026-08-19T01:00:00Z", "a", "warning", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.List("", 0)); n != alertReportMaxKeep {
		t.Fatalf("应淘汰到上限 %d，实际 %d", alertReportMaxKeep, n)
	}
	// 最旧的 fp0 应已被淘汰
	if got := s.Lookup("fp0", "2026-08-19T01:00:00Z"); got != nil {
		t.Fatal("最旧报告应被淘汰")
	}

	s2, err := NewAgentAlertReportStore(file)
	if err != nil {
		t.Fatalf("重载失败: %v", err)
	}
	if n := len(s2.List("", 0)); n != alertReportMaxKeep {
		t.Fatalf("重载后数量不符: %d", n)
	}
}

// 删除：running 禁止；done 可删；不存在报错
func TestAlertReportStoreDelete(t *testing.T) {
	s := newTestReportStore(t)
	r := startTestReport(t, s, "fp1", "2026-08-19T01:00:00Z")
	if err := s.Delete(r.ID); err == nil {
		t.Fatal("running 报告应禁止删除")
	}
	if err := s.Complete(r.ID, "s", "p", "m", "high", "md", 1, 2, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(r.ID); err != nil {
		t.Fatalf("done 报告应可删除: %v", err)
	}
	if err := s.Delete(r.ID); err == nil {
		t.Fatal("删除不存在应报错")
	}
}

// 批量删除：按状态；空状态清全部非 running；running 始终保留
func TestAlertReportStoreDeleteByStatus(t *testing.T) {
	s := newTestReportStore(t)
	done1 := startTestReport(t, s, "fp-d1", "2026-08-19T01:00:00Z")
	fail1 := startTestReport(t, s, "fp-f1", "2026-08-19T02:00:00Z")
	startTestReport(t, s, "fp-run", "2026-08-19T03:00:00Z") // 保持 running
	_ = s.Complete(done1.ID, "s", "p", "m", "high", "md", 1, 2, 0)
	_ = s.Fail(fail1.ID, "x")

	if n := s.DeleteByStatus(AlertReportFailed); n != 1 {
		t.Fatalf("应删 1 条 failed: %d", n)
	}
	if got := s.List("", 0); len(got) != 2 {
		t.Fatalf("应剩 done+running: %d", len(got))
	}
	if n := s.DeleteByStatus(""); n != 1 {
		t.Fatalf("空状态应删全部非 running: %d", n)
	}
	got := s.List("", 0)
	if len(got) != 1 || got[0].Status != AlertReportRunning {
		t.Fatalf("应只剩 running: %+v", got)
	}
}

// TTL 清扫：过期的终态报告删除；新报告、running、时间解析失败的保留
func TestAlertReportStoreSweep(t *testing.T) {
	s := newTestReportStore(t)
	old := startTestReport(t, s, "fp-old", "2026-08-01T01:00:00Z")
	fresh := startTestReport(t, s, "fp-new", "2026-08-19T01:00:00Z")
	startTestReport(t, s, "fp-run", "2026-08-19T02:00:00Z")
	_ = s.Complete(old.ID, "s", "p", "m", "high", "md", 1, 2, 0)
	_ = s.Complete(fresh.ID, "s", "p", "m", "high", "md", 1, 2, 0)
	// 白盒：把 old 的完成时间改到 40 天前；fresh 的 FinishedAt 破坏（解析失败应保守保留）
	for _, r := range s.reports {
		if r.ID == old.ID {
			r.FinishedAt = time.Now().Add(-40 * 24 * time.Hour).Format(time.RFC3339)
		}
		if r.ID == fresh.ID {
			r.FinishedAt = "not-a-time"
		}
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	if n := s.SweepOlderThan(cutoff); n != 1 {
		t.Fatalf("应清理 1 条过期报告: %d", n)
	}
	if got := s.List("", 0); len(got) != 2 {
		t.Fatalf("应剩 fresh(时间坏)+running: %d", len(got))
	}
}

// AddOccurrence：命中最新同名报告累加；无同名报告静默
func TestAlertReportStoreAddOccurrence(t *testing.T) {
	s := newTestReportStore(t)
	r1 := startTestReport(t, s, "fp1", "2026-08-19T01:00:00Z")
	if r1.Occurrences != 1 || r1.LastOccurAt == "" {
		t.Fatalf("新建报告 Occurrences 应为 1: %+v", r1)
	}
	// 同名不同 fingerprint（不同实例的新 firing）
	if _, _, err := s.Start("fp2", "2026-08-19T02:00:00Z", "HighErrorRate", "critical", nil, nil); err != nil {
		t.Fatal(err)
	}

	s.AddOccurrence("HighErrorRate", "2026-08-19T03:00:00Z")
	items := s.List("", 0)
	if items[0].Occurrences != 2 || items[0].LastOccurAt != "2026-08-19T03:00:00Z" {
		t.Fatalf("最新同名报告应累加: %+v", items[0])
	}
	if items[1].Occurrences != 1 {
		t.Fatalf("旧报告不应被累加: %+v", items[1])
	}

	// 无同名报告：静默返回（不 panic、不改数据）
	s.AddOccurrence("NoSuchAlert", "2026-08-19T04:00:00Z")
	if n := len(s.List("", 0)); n != 2 {
		t.Fatalf("无同名报告不应产生变化: %d", n)
	}
}

// MarkResolved：按键命中标记；幂等；键不符静默
func TestAlertReportStoreMarkResolved(t *testing.T) {
	s := newTestReportStore(t)
	r := startTestReport(t, s, "fp1", "2026-08-19T09:00:00+08:00") // = 01:00:00Z

	s.MarkResolved("fp1", "2026-08-19T09:00:00+08:00", "2026-08-19T10:00:00Z")
	if got := s.Get(r.ID); got.ResolvedAt != "2026-08-19T10:00:00Z" {
		t.Fatalf("应标记已恢复: %+v", got)
	}
	// 幂等：第二次不覆盖
	s.MarkResolved("fp1", "2026-08-19T01:00:00Z", "2026-08-19T11:00:00Z")
	if got := s.Get(r.ID); got.ResolvedAt != "2026-08-19T10:00:00Z" {
		t.Fatalf("重复标记不应覆盖: %+v", got)
	}
	// 键不符静默
	s.MarkResolved("fpX", "2026-08-19T01:00:00Z", "2026-08-19T12:00:00Z")
	if got := s.Get(r.ID); got.ResolvedAt != "2026-08-19T10:00:00Z" {
		t.Fatalf("键不符不应影响: %+v", got)
	}
}

// AddFollowUp：按 SessionID 命中追加；截断与上限；无匹配 false；List 剥离正文带计数
func TestAlertReportStoreAddFollowUp(t *testing.T) {
	s := newTestReportStore(t)
	r := startTestReport(t, s, "fp1", "2026-08-19T01:00:00Z")

	if s.AddFollowUp("s-none", "结论") {
		t.Fatal("无匹配 session 应返回 false")
	}
	if err := s.Complete(r.ID, "s-abc", "DeepSeek", "m", "high", "## 报告", 1, 2, 0.01); err != nil {
		t.Fatal(err)
	}
	if !s.AddFollowUp("s-abc", "第一轮追问结论") {
		t.Fatal("应按 session 命中")
	}
	// 超长文本截断 2000 字符 + 省略号
	s.AddFollowUp("s-abc", strings.Repeat("长", 2100))
	got := s.Get(r.ID)
	if len(got.FollowUps) != 2 {
		t.Fatalf("应有 2 条跟进: %d", len(got.FollowUps))
	}
	if n := len([]rune(got.FollowUps[1].Text)); n != 2001 {
		t.Fatalf("截断应为 2000 字符+省略号，实际 %d", n)
	}
	// 上限 20 条，淘汰最旧
	for i := 0; i < 25; i++ {
		s.AddFollowUp("s-abc", fmt.Sprintf("第%d轮", i))
	}
	got = s.Get(r.ID)
	if len(got.FollowUps) != followUpMaxKeep {
		t.Fatalf("应 cap 到 %d 条，实际 %d", followUpMaxKeep, len(got.FollowUps))
	}
	// List 摘要：剥离正文、带计数
	items := s.List("", 0)
	if items[0].FollowUpCount != followUpMaxKeep || items[0].FollowUps != nil {
		t.Fatalf("List 应剥离正文并带计数: count=%d ups=%v", items[0].FollowUpCount, items[0].FollowUps)
	}
}

func TestAlertReportStoreRemediationLifecycleAndLazyExpiration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "reports.json")
	s, err := NewAgentAlertReportStore(file)
	if err != nil {
		t.Fatal(err)
	}
	r := startTestReport(t, s, "fp-rem", "2026-08-19T01:00:00Z")
	now := time.Now()
	act := RemediationAction{
		ID:            "act-1",
		Tool:          "remediate_scale_deployment",
		RiskTier:      "L2",
		Namespace:     "default",
		TargetKind:    "Deployment",
		TargetName:    "order-svc",
		OwnerWorkload: "Deployment/order-svc",
		Summary:       "扩容 order-svc 副本 2 → 4",
		Reason:        "高并发积压",
		Status:        RemediationStatusPending,
		CreatedAt:     now.Add(-3 * time.Hour).UTC().Format(time.RFC3339),
		ExpiresAt:     now.Add(-1 * time.Hour).UTC().Format(time.RFC3339), // 已过 2h
	}
	if err := s.AppendRemediationAction(r.ID, act); err != nil {
		t.Fatalf("AppendRemediationAction 失败: %v", err)
	}

	// 读取时应惰性投影为 expired，且 List 保留 RemediationSummary 并剥离明细
	got := s.Get(r.ID)
	if len(got.RemediationActions) != 1 || got.RemediationActions[0].Status != RemediationStatusExpired {
		t.Fatalf("超时待批卡应惰性投影为 expired: %+v", got.RemediationActions)
	}
	items := s.List("", 0)
	if items[0].RemediationActions != nil || items[0].RemediationSummary == nil || items[0].RemediationSummary.Status != RemediationStatusExpired {
		t.Fatalf("List 摘要投影异常: %+v", items[0])
	}

	// 新建未过期动作，告警恢复时也应惰性投影为 expired
	r2 := startTestReport(t, s, "fp-rem-2", "2026-08-19T02:00:00Z")
	if err := s.AppendRemediationAction(r2.ID, RemediationAction{
		ID:            "act-2",
		Tool:          "remediate_rollout_restart",
		RiskTier:      "L1",
		Namespace:     "default",
		TargetKind:    "Deployment",
		TargetName:    "pay-svc",
		OwnerWorkload: "Deployment/pay-svc",
		Summary:       "滚动重启 pay-svc",
		Status:        RemediationStatusPending,
		CreatedAt:     now.UTC().Format(time.RFC3339),
		ExpiresAt:     now.Add(RemediationPendingTTL).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	s.MarkResolved("fp-rem-2", "2026-08-19T02:00:00Z", now.UTC().Format(time.RFC3339))
	got2 := s.Get(r2.ID)
	if got2.RemediationActions[0].Status != RemediationStatusExpired {
		t.Fatalf("告警恢复后待批卡应投影为 expired: %+v", got2.RemediationActions[0])
	}

	// 自动执行计数（重加载后依旧有效）
	r3 := startTestReport(t, s, "fp-rem-3", "2026-08-19T03:00:00Z")
	_ = s.AppendRemediationAction(r3.ID, RemediationAction{
		ID:            "act-3",
		Tool:          "remediate_delete_pod",
		RiskTier:      "L1",
		Namespace:     "default",
		TargetKind:    "Pod",
		TargetName:    "order-svc-abc",
		OwnerWorkload: "Deployment/order-svc",
		Status:        RemediationStatusExecuted,
		TriggerSource: "auto",
		CreatedAt:     now.UTC().Format(time.RFC3339),
		DecidedAt:     now.UTC().Format(time.RFC3339),
	})
	_ = s.AppendRemediationAction(r3.ID, RemediationAction{
		ID:            "act-4",
		Tool:          "remediate_rollout_restart",
		RiskTier:      "L1",
		Namespace:     "default",
		TargetKind:    "Deployment",
		TargetName:    "auth-svc",
		OwnerWorkload: "Deployment/auth-svc",
		Status:        RemediationStatusExecuted,
		TriggerSource: "human_approved", // 人工批准不计入后台自动熔断
		CreatedAt:     now.UTC().Format(time.RFC3339),
		DecidedAt:     now.UTC().Format(time.RFC3339),
	})

	sReload, err := NewAgentAlertReportStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if n := sReload.CountAutoExecutionsSince(now.Add(-time.Hour), "default/Deployment/order-svc"); n != 1 {
		t.Fatalf("单负载自动执行计数应为 1，实际 %d", n)
	}
	if n := sReload.CountAutoExecutionsSince(now.Add(-time.Hour), ""); n != 1 {
		t.Fatalf("全集群自动执行计数应为 1（排除 human_approved），实际 %d", n)
	}

	// 重新分析 Start 应清空旧自愈动作
	_ = sReload.Complete(r3.ID, "s-1", "p", "m", "high", "done", 1, 1, 0)
	reset, shouldRun, err := sReload.Start("fp-rem-3", "2026-08-19T03:00:00Z", "HighErrorRate", "critical", nil, nil)
	if err != nil || !shouldRun || len(reset.RemediationActions) != 0 || reset.RemediationSummary != nil {
		t.Fatalf("重新分析应清空旧自愈动作: %+v, err=%v", reset, err)
	}
}
