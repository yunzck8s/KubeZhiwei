package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestAMResolvedRetryHASnapshotRoundTrip(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	now := time.Now()
	a := mkAlert(map[string]string{"alertname": "AMHAResolved", "severity": "critical"})
	a.Fingerprint = "fp-ha-resolved"
	p.SeedAMAlerts([]template.Alert{a}, now)

	resolved := p.ReconcileAMWithGrace(map[string]struct{}{}, now, 0)
	p.RecordPartialDelivery("", resolved, []string{"wechat"}, []string{"feishu"})
	p.mu.Lock()
	records, _ := p.buildHASnapshotLocked()
	p.mu.Unlock()
	if len(records) != 1 || records[0].Fingerprint != "am:fp-ha-resolved" || !records[0].PendingRetry {
		t.Fatalf("expected persisted AM resolved retry, got %+v", records)
	}

	reloaded := newTestPipeline(t, time.Hour, nil)
	applyHARecordsToPipelineLocked(reloaded, now.Add(time.Minute), records, nil, true)
	if active := reloaded.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("HA resolved retry must not become active: %+v", active)
	}
	reloaded.mu.Lock()
	retry := reloaded.recentlyResolved["am:fp-ha-resolved"]
	reloaded.mu.Unlock()
	if retry == nil || !retry.pendingRetry {
		t.Fatalf("HA resolved retry should survive reload: %+v", retry)
	}
	if !reloaded.IsChannelDelivered("am:fp-ha-resolved", "wechat") {
		t.Fatal("HA reload should preserve successful channels")
	}
}

func TestResolvedRetryRejectsZeroTimeAndNonAMEntries(t *testing.T) {
	now := time.Now()
	if !resolvedRetryExpired(&alertState{}, now) {
		t.Fatal("retry without resolution or notification time must expire")
	}

	p := newTestPipeline(t, time.Hour, nil)
	p.recentlyResolved["lh:internal"] = &alertState{
		alert:        template.Alert{Status: "resolved", EndsAt: now},
		lastNotified: now.Add(-2 * time.Minute),
		pendingRetry: true,
	}
	if retries, _ := p.pendingResolvedRetriesLocked(now); len(retries) != 0 {
		t.Fatalf("non-AM entry must not be retried by AM reconciliation: %+v", retries)
	}
}

func TestResolvedRetryCacheEvictsCompletedEntriesFirst(t *testing.T) {
	p := newTestPipeline(t, time.Hour, nil)
	for i := 0; i < resolvedCacheMaxEntries-1; i++ {
		key := fmt.Sprintf("am:pending-%d", i)
		p.recentlyResolved[key] = &alertState{pendingRetry: true}
	}
	p.recentlyResolved["lh:completed"] = &alertState{}
	p.cacheResolvedStateLocked("am:new", &alertState{pendingRetry: true})

	if len(p.recentlyResolved) != resolvedCacheMaxEntries {
		t.Fatalf("resolved cache should remain bounded: %d", len(p.recentlyResolved))
	}
	if _, exists := p.recentlyResolved["lh:completed"]; exists {
		t.Fatal("completed entry should be evicted before pending retries")
	}
	if _, exists := p.recentlyResolved["am:new"]; !exists {
		t.Fatal("new retry entry must survive cache eviction")
	}
}
