package service

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type failedReviewSettings struct {
	store.AgentPluginSettingsRepository
}

func (failedReviewSettings) ListPluginSettings(context.Context) ([]store.AgentPluginSettingRecord, error) {
	return nil, errors.New("settings unavailable")
}

func TestReviewPolicyFailureBlocksSubmissions(t *testing.T) {
	ctx := context.Background()
	plugins := NewAgentPluginSettingsService(failedReviewSettings{}, nil, "")
	reviews := NewAgentEvidenceReviewService(nil, plugins)
	if err := reviews.VerifySubmissionGate(ctx, "s", "t", "report", "draft"); err == nil {
		t.Fatal("settings failure allowed submission")
	}
	snapshot := plugins.BuildPluginSnapshot(ctx, SidecarSettings{})
	if !snapshot[AgentPluginIDBashASTGuard].Enabled || snapshot[AgentPluginIDExternalMCP].Enabled || snapshot[AgentPluginIDCodemode].Enabled {
		t.Fatal("unavailable settings must retain the guard without reactivating optional tools")
	}
	cfg := snapshot[AgentPluginIDEvidenceVerifier]
	if !cfg.Enabled || cfg.Config["mandatory"] != true || cfg.Config["policy_unavailable"] != true {
		t.Fatalf("snapshot did not block submission: %+v", cfg)
	}
}

func TestReviewUnattendedDelivery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	plugins := NewAgentPluginSettingsService(nil, nil, filepath.Join(dir, "plugins.json"))
	on := true
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDEvidenceVerifier, AgentPluginUpdateRequest{
		Enabled: &on, Config: map[string]any{"mandatory": true},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	tasks := NewAgentSubagentTaskService(nil, nil, filepath.Join(dir, "tasks.json"))
	a := &AgentService{EvidenceReviews: NewAgentEvidenceReviewService(tasks, plugins)}
	calls := 0
	inv := &AgentInvestigator{agent: a, channels: func() map[string][]string {
		return map[string][]string{"dingtalk": {"https://invalid.example"}}
	}, sendFn: func(string, string, interface{}) error { calls++; return nil }}
	report := &AlertReport{SessionID: "session", ReportMD: "draft"}
	if _, err := inv.PushReport(report, "dingtalk"); err == nil || calls != 0 {
		t.Fatal("unreviewed report sent")
	}
	if _, err := a.EvidenceReviews.RecordReview(ctx, EvidenceReviewCreateRequest{
		SessionID: "session", TurnID: "turn", TargetKind: "unattended_report",
		ContentSHA256: EvidenceReviewSHA256Hex("draft"), Verdict: "pass",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := inv.PushReport(report, "dingtalk"); err != nil || calls != 1 {
		t.Fatalf("approved report not sent: %v", err)
	}
	report.ReportMD = "changed"
	if _, err := inv.PushReport(report, "dingtalk"); err == nil || calls != 1 {
		t.Fatal("changed report sent")
	}
	if err := a.authorizeScheduleReport(ctx, "session", "turn", "draft", "title", "summary", "html"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.verifyReportDelivery(ctx, "session", "", "schedule_delivery", scheduleDeliveryContent("title", "summary", "changed")); err == nil {
		t.Fatal("changed attachment accepted")
	}
}
