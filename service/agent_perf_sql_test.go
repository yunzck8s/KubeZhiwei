package service

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"k8s.io/client-go/kubernetes"
)

func TestHAScheduleLatestRunAndListViewsUsesSummary(t *testing.T) {
	_, _, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	now := time.Now().UTC()

	_ = agentRepo.UpsertSchedule(ctx, &store.AgentScheduleRecord{
		ID: "sched-1", Name: "Daily", Cron: "0 9 * * *", Timezone: "Asia/Shanghai", Prompt: "check", Enabled: true,
	})
	_ = agentRepo.CreateScheduleRun(ctx, &store.AgentScheduleRunRecord{
		ID: "sr-old", ScheduleID: "sched-1", ScheduleName: "Daily", Trigger: "cron", Status: ScheduleRunStatusSucceeded,
		ReportHTML: "<html>old</html>", HasHTMLReport: true, StartedAt: now.Add(-2 * time.Hour),
	})
	_ = agentRepo.CreateScheduleRun(ctx, &store.AgentScheduleRunRecord{
		ID: "sr-new", ScheduleID: "sched-1", ScheduleName: "Daily", Trigger: "manual", Status: ScheduleRunStatusRunning,
		ReportHTML: "<html>new</html>", HasHTMLReport: true, StartedAt: now.Add(-1 * time.Minute),
	})

	schedStore, err := NewAgentScheduleStore(filepath.Join(t.TempDir(), "s.json"), filepath.Join(t.TempDir(), "r.json"))
	if err != nil {
		t.Fatal(err)
	}
	latest := schedStore.LatestRunBySchedule()
	if got := latest["sched-1"]; got == nil || got.ID != "sr-new" || got.Status != ScheduleRunStatusRunning {
		t.Fatalf("LatestRunBySchedule = %+v, want sr-new", got)
	}
	runs := schedStore.ListRuns("sched-1", "", 10)
	if len(runs) != 2 || runs[0].ReportHTML != "" {
		t.Fatalf("ListRuns should omit ReportHTML and return 2 runs, got %+v", runs)
	}
	scheduler := NewAgentScheduler(nil, schedStore)
	defer scheduler.Stop()
	views := scheduler.ListViews()
	var foundSched1 *AgentScheduleView
	for _, v := range views {
		if v.ID == "sched-1" {
			foundSched1 = v
			break
		}
	}
	if foundSched1 == nil || !foundSched1.Running || foundSched1.ActiveRunID != "sr-new" || foundSched1.LastRun == nil || foundSched1.LastRun.ID != "sr-new" {
		t.Fatalf("ListViews sched-1 = %+v (all=%+v)", foundSched1, views)
	}
}

func TestHAAlertReportStoreSQLPaths(t *testing.T) {
	_, _, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	now := time.Now().UTC()

	repStore, err := NewAgentAlertReportStore(filepath.Join(t.TempDir(), "reports.json"))
	if err != nil {
		t.Fatal(err)
	}

	finOld := now.Add(-48 * time.Hour)
	finNew := now.Add(-1 * time.Hour)
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "rep-1", Fingerprint: "fp-1", StartsAt: "2026-11-24T00:00:00Z", AlertName: "HighErr",
		Cluster: "TST-1", Status: AlertReportDone, ReportMD: "secret-body", SessionID: "s-rep-1",
		Occurrences: 1, FollowUps: []store.AgentFollowUp{{Ts: "t1", Text: "fu1"}},
		RemediationActions: json.RawMessage(`[{"id":"a1","status":"executed"}]`),
		CreatedAt:          now.Add(-48 * time.Hour), FinishedAt: &finOld,
	})
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "rep-2", Fingerprint: "fp-2", StartsAt: "2026-11-25T00:00:00Z", AlertName: "HighErr",
		Cluster: "DEV", Status: AlertReportDone, ReportMD: "dev-body", SessionID: "s-rep-2",
		Occurrences: 1, CreatedAt: now.Add(-2 * time.Hour), FinishedAt: &finNew,
	})
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "rep-exec", Fingerprint: "fp-3", StartsAt: "2026-11-24T01:00:00Z", AlertName: "ExecAlert",
		Cluster: "TST-1", Status: AlertReportDone,
		RemediationActions: json.RawMessage(`[{"id":"a2","status":"executing"}]`),
		CreatedAt:          now.Add(-47 * time.Hour), FinishedAt: &finOld,
	})
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "rep-fail", Fingerprint: "fp-4", StartsAt: "2026-11-25T01:00:00Z", AlertName: "FailAlert",
		Cluster: "TST-1", Status: AlertReportFailed, CreatedAt: now, FinishedAt: &finNew,
	})

	// ListForCluster strips report_md, keeps FollowUpCount & RemediationSummary
	tstList := repStore.ListForCluster(AlertReportDone, "TST-1", 10)
	if len(tstList) != 2 || tstList[0].ReportMD != "" || tstList[1].FollowUpCount != 1 {
		t.Fatalf("ListForCluster TST-1 = %+v", tstList)
	}

	// AddOccurrence increments latest report matching alertname (rep-2)
	repStore.AddOccurrence("HighErr", "2026-11-25T05:00:00Z")
	got2 := repStore.Get("rep-2")
	got1 := repStore.Get("rep-1")
	if got2 == nil || got2.Occurrences != 2 || got2.LastOccurAt != "2026-11-25T05:00:00Z" || got1.Occurrences != 1 {
		t.Fatalf("AddOccurrence mismatch: got2=%+v got1=%+v", got2, got1)
	}

	// AddFollowUp updates by SessionID via UpdateReportTx
	if !repStore.AddFollowUp("s-rep-1", "second follow up") {
		t.Fatal("AddFollowUp should match s-rep-1")
	}
	if repStore.AddFollowUp("s-missing", "nope") {
		t.Fatal("AddFollowUp should return false for unknown session")
	}
	if got1After := repStore.Get("rep-1"); got1After == nil || len(got1After.FollowUps) != 2 {
		t.Fatalf("expected 2 follow-ups on rep-1, got %+v", got1After)
	}

	// DeleteByStatus(failed) deletes rep-fail only
	if n := repStore.DeleteByStatus(AlertReportFailed); n != 1 {
		t.Fatalf("DeleteByStatus(failed) = %d, want 1", n)
	}
	if repStore.Get("rep-fail") != nil {
		t.Fatal("rep-fail should be deleted")
	}

	// SweepOlderThan deletes rep-1 but preserves rep-exec (executing remediation) and rep-2 (newer)
	if n := repStore.SweepOlderThan(now.Add(-24 * time.Hour)); n != 1 {
		t.Fatalf("SweepOlderThan = %d, want 1", n)
	}
	if repStore.Get("rep-1") != nil || repStore.Get("rep-exec") == nil || repStore.Get("rep-2") == nil {
		t.Fatalf("unexpected sweep result: rep1=%v exec=%v rep2=%v", repStore.Get("rep-1") != nil, repStore.Get("rep-exec") != nil, repStore.Get("rep-2") != nil)
	}
}

func TestHASessionPaginationPendingTitlesThrottleAndSystemCleanup(t *testing.T) {
	_, mr, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	now := time.Now().UTC()

	_ = agentRepo.UpsertSession(ctx, &store.AgentSessionRecord{
		ID: "s-human-1", OwnerUserID: "u-alice", Title: "Pending title 1", TitleSource: "", Kind: "",
		CreatedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), UpdatedAt: now.Add(-3 * time.Hour).Format(time.RFC3339),
	})
	_ = agentRepo.UpsertSession(ctx, &store.AgentSessionRecord{
		ID: "s-human-2", OwnerUserID: "u-bob", Title: "Bob chat", TitleSource: AgentTitleSourceAI, Kind: "",
		CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339), UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
	})
	_ = agentRepo.UpsertSession(ctx, &store.AgentSessionRecord{
		ID: "s-sys-old", OwnerUserID: "system:investigate", Title: "告警分诊：Old", TitleSource: AgentTitleSourceRule, Kind: AgentSessionKindInvestigate,
		CreatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339), UpdatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
	})
	_ = agentRepo.UpsertSession(ctx, &store.AgentSessionRecord{
		ID: "s-sys-new", OwnerUserID: "system:schedule", Title: "定时巡检：New", TitleSource: AgentTitleSourceRule, Kind: AgentSessionKindSchedule,
		CreatedAt: now.Add(-1 * time.Hour).Format(time.RFC3339), UpdatedAt: now.Add(-1 * time.Hour).Format(time.RFC3339),
	})

	sessStore, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Non-superadmin ListPage includes own + system kinds, supports limit+1 hasMore & Before cursor
	page1, hasMore, err := sessStore.ListPage(store.SessionListFilter{
		OwnerUserID: "u-alice", IncludeSystemKinds: true, Limit: 2,
	})
	if err != nil || !hasMore || len(page1) != 2 || page1[0].ID != "s-sys-new" || page1[1].ID != "s-human-1" {
		t.Fatalf("page1 = (%+v, hasMore=%v, err=%v)", page1, hasMore, err)
	}
	before := now.Add(-2 * time.Hour)
	page2, hasMore2, err := sessStore.ListPage(store.SessionListFilter{
		OwnerUserID: "u-alice", IncludeSystemKinds: true, Before: &before, Limit: 2,
	})
	if err != nil || hasMore2 || len(page2) != 2 || page2[0].ID != "s-human-1" || page2[1].ID != "s-sys-old" {
		t.Fatalf("page2 = (%+v, hasMore=%v, err=%v)", page2, hasMore2, err)
	}

	// PendingTitleSessions uses dedicated query
	pending := sessStore.PendingTitleSessions(10)
	if len(pending) != 1 || pending[0].ID != "s-human-1" {
		t.Fatalf("PendingTitleSessions = %+v", pending)
	}

	// TriggerTitleBackfill passive call throttled by RedisKeyAgentTitleBackfillLock (30s)
	var calls atomic.Int32
	svc := &AgentService{
		Sessions: sessStore,
		titleSummarizer: func(_ context.Context, _ *AgentCredentials, _, _ string) (string, error) {
			calls.Add(1)
			return "Summarized", nil
		},
	}
	// Put a pending session that needs LLM (non-empty SdkSessionID so it queues, or empty SdkSessionID without !)
	_ = svc.TriggerTitleBackfill(false)
	if !mr.Exists(store.RedisKeyAgentTitleBackfillLock()) {
		t.Fatalf("expected Valkey key %s to be set", store.RedisKeyAgentTitleBackfillLock())
	}
	// Second passive call within 30s must be throttled and return 0 immediately
	if second := svc.TriggerTitleBackfill(false); second != 0 {
		t.Fatalf("expected 0 from throttled TriggerTitleBackfill(false), got %d", second)
	}
	if ttl := mr.TTL(store.RedisKeyAgentTitleBackfillLock()); ttl <= 0 || ttl > 30*time.Second {
		t.Fatalf("unexpected throttle TTL: %v", ttl)
	}

	// DeleteExpiredSystemSessions deletes s-sys-old only, preserving s-human-1 and s-sys-new
	if removed := sessStore.DeleteExpiredSystemSessions(now.Add(-30 * 24 * time.Hour)); removed != 1 {
		t.Fatalf("DeleteExpiredSystemSessions = %d, want 1", removed)
	}
	if sessStore.Get("s-sys-old") != nil || sessStore.Get("s-sys-new") == nil || sessStore.Get("s-human-1") == nil {
		t.Fatalf("unexpected DeleteExpiredSystemSessions state: old=%v new=%v human=%v",
			sessStore.Get("s-sys-old") != nil, sessStore.Get("s-sys-new") != nil, sessStore.Get("s-human-1") != nil)
	}
	_ = strings.TrimSpace("ok")
}

func TestPrincipalAllowedClustersForPermAndReportPushdown(t *testing.T) {
	origClients := K8s.ClientMap
	origConfs := K8s.KubeConfMap
	t.Cleanup(func() {
		K8s.ClientMap = origClients
		K8s.KubeConfMap = origConfs
		K8s.SetDefaultClusterForTest("")
	})
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": nil, "DEV": nil}
	K8s.KubeConfMap = map[string]string{"TST-1": "a", "DEV": "b"}
	K8s.SetDefaultClusterForTest("TST-1")

	if all, cl, empty := PrincipalAllowedClustersForPerm(nil, "alert.read"); !all || cl != nil || !empty {
		t.Fatalf("nil principal = (%v, %v, %v)", all, cl, empty)
	}
	super := makeServiceTestPrincipal("u-sup", "sup", true, nil)
	if all, _, _ := PrincipalAllowedClustersForPerm(super, "alert.read"); !all {
		t.Fatal("superadmin must return allAllowed=true")
	}
	star := makeServiceTestPrincipal("u-star", "star", false, map[string]*store.ClusterGrant{
		"*": {ClusterPermissions: []string{"alert.read"}},
	})
	if all, _, _ := PrincipalAllowedClustersForPerm(star, "alert.read"); !all {
		t.Fatal("wildcard cluster perm must return allAllowed=true")
	}
	legacyEmpty := makeServiceTestPrincipal("u-empty", "empty", false, map[string]*store.ClusterGrant{
		"": {ClusterPermissions: []string{"alert.read"}},
	})
	if all, cl, empty := PrincipalAllowedClustersForPerm(legacyEmpty, "alert.read"); all || !empty || !reflect.DeepEqual(cl, []string{"TST-1"}) {
		t.Fatalf("legacy empty grant = (%v, %v, %v), want (false, [TST-1], true)", all, cl, empty)
	}
	devOnly := makeServiceTestPrincipal("u-dev", "dev", false, map[string]*store.ClusterGrant{
		"DEV":   {ClusterPermissions: []string{"alert.read"}},
		"TST-1": {NamespacePermissions: map[string][]string{"default": {"alert.read"}}},
	})
	if all, cl, empty := PrincipalAllowedClustersForPerm(devOnly, "alert.read"); all || empty || !reflect.DeepEqual(cl, []string{"DEV"}) {
		t.Fatalf("devOnly grant = (%v, %v, %v), want (false, [DEV], false)", all, cl, empty)
	}

	// HA SQL pushdown via testMemAgentRepo: 600 newer PROD-2 + 2 older TST-1
	_, _, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ctx := context.Background()
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 600; i++ {
		_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
			ID: fmt.Sprintf("r-p2-%03d", i), Fingerprint: fmt.Sprintf("fp-%d", i), StartsAt: "2026-11-25T10:00:00Z",
			AlertName: "P2", Cluster: "PROD-2", Status: AlertReportDone, CreatedAt: base.Add(time.Duration(i+5) * time.Second),
		})
	}
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "r-tst-1", Fingerprint: "fp-t1", StartsAt: "2026-11-25T09:00:00Z",
		AlertName: "T1", Cluster: "TST-1", Status: AlertReportDone, CreatedAt: base.Add(2 * time.Second),
	})
	_ = agentRepo.UpsertReport(ctx, &store.AgentAlertReportRecord{
		ID: "r-tst-empty", Fingerprint: "fp-t2", StartsAt: "2026-11-25T08:00:00Z",
		AlertName: "T2", Cluster: "", Status: AlertReportDone, CreatedAt: base.Add(1 * time.Second),
	})

	repStore, err := NewAgentAlertReportStore(filepath.Join(t.TempDir(), "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	got := repStore.ListForAllowedClusters("", []string{"TST-1"}, true, 10)
	if len(got) != 2 || got[0].ID != "r-tst-1" || got[1].ID != "r-tst-empty" {
		t.Fatalf("ListForAllowedClusters HA = %+v, want [r-tst-1 r-tst-empty]", got)
	}
}
