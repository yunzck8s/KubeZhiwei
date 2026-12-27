package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"

	"github.com/prometheus/alertmanager/template"
)

func TestReconcileAMOnceResolvedNotificationFailureStaysResolved(t *testing.T) {
	oldPipe, oldNotifyStore := AlertPipe, NotifyStore
	oldNotification := config.GetNotificationConfig()
	oldForwarder := pulsehub.GetDefault()
	t.Cleanup(func() {
		AlertPipe, NotifyStore = oldPipe, oldNotifyStore
		pulsehub.SetDefault(oldForwarder)
		if oldNotification == nil {
			config.SetNotificationConfig(nil, nil)
			return
		}
		config.SetNotificationConfig(oldNotification.EnabledClients, oldNotification.Notifiers)
	})

	p := newTestPipeline(t, time.Hour, nil)
	AlertPipe = p
	NotifyStore = nil
	pulsehub.SetDefault(nil)
	config.SetNotificationConfig([]string{"wechat"}, map[string][]string{
		"wechat": {"<CHANGE_ME_WECHAT_WEBHOOK_URL>"},
	})

	alert := mkAlert(map[string]string{
		"alertname": "KubePersistentVolumeFillingUp",
		"severity":  "critical",
	})
	alert.Fingerprint = "fp-bug-77484"
	if seeded := p.SeedAMAlerts([]template.Alert{alert}, time.Now().Add(-10*time.Minute)); seeded != 1 {
		t.Fatalf("expected one seeded alert, got %d", seeded)
	}

	amServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer amServer.Close()

	for cycle := 0; cycle < 2; cycle++ {
		reconcileAMOnce(p, amServer.URL, amServer.Client(), 0, &config.AppConfig{})
		if active := p.ActiveAlerts(); len(active) != 0 {
			t.Fatalf("cycle %d: resolved alert returned to active view: %+v", cycle+1, active)
		}
		overviewValue, err := computeOverviewAlerts()
		if err != nil {
			t.Fatal(err)
		}
		overview := overviewValue.(OverviewAlerts)
		if overview.Firing != 0 || overview.Critical != 0 {
			t.Fatalf("cycle %d: resolved alert leaked into overview: %+v", cycle+1, overview)
		}
	}

	p.mu.Lock()
	retry := p.recentlyResolved["am:fp-bug-77484"]
	p.mu.Unlock()
	if retry == nil || !retry.pendingRetry {
		t.Fatalf("resolved notification should remain queued for retry: %+v", retry)
	}
}

func TestReconcileAMOnceSkipsSeedingSuppressedButPreservesActiveFP(t *testing.T) {
	// 场景 1：重启预热时不引入 AM 侧处于 suppressed 的告警，仅预热 active 告警
	pCold := newTestPipeline(t, time.Hour, nil)
	amSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"fingerprint":"fp-crit","labels":{"alertname":"AppHttpAvgLatencyCritical","severity":"critical","category":"http_latency","application":"app-business-sis"},"annotations":{"summary":"crit"},"startsAt":"2026-12-05T10:00:00Z","status":{"state":"active"}},
			{"fingerprint":"fp-warn","labels":{"alertname":"AppHttpAvgLatencyHigh","severity":"warning","category":"http_latency","application":"app-business-sis"},"annotations":{"summary":"warn"},"startsAt":"2026-12-05T09:50:00Z","status":{"state":"suppressed"}}
		]`))
	}))
	defer amSrv.Close()

	reconcileAMOnce(pCold, amSrv.URL, amSrv.Client(), time.Minute, &config.AppConfig{})
	coldViews := pCold.ActiveAlerts()
	if len(coldViews) != 1 || coldViews[0].Fingerprint != "am:fp-crit" || coldViews[0].Status != "firing" {
		t.Fatalf("expected only active critical seeded, got %+v", coldViews)
	}

	// 场景 2：此前已通知的 warning 在故障升级后 AM 侧变为 suppressed，对账应保留其 FP（不误发 resolved），并按抑制规则展示为 inhibited
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatalf("compileInhibitRules: %v", err)
	}
	pWarm := newTestPipeline(t, time.Hour, rules)
	var resolvedCount int
	pWarm.SetOnResolved(func(template.Alert) { resolvedCount++ })

	warnAlert := mkAlert(map[string]string{
		"alertname":   "AppHttpAvgLatencyHigh",
		"severity":    "warning",
		"category":    "http_latency",
		"application": "app-business-sis",
	})
	warnAlert.Fingerprint = "fp-warn"
	if out := pWarm.Process([]template.Alert{warnAlert}); len(out) != 1 {
		t.Fatalf("expected warning initially emitted, got %+v", out)
	}

	// grace=0 模拟立即对账：若 suppressed 被错误移出 fps，此处会立刻合成 resolved
	reconcileAMOnce(pWarm, amSrv.URL, amSrv.Client(), 0, &config.AppConfig{})
	if resolvedCount != 0 {
		t.Fatalf("suppressed warning must not synthesize resolved notification, resolvedCount=%d", resolvedCount)
	}
	warmViews := pWarm.ActiveAlerts()
	byName := make(map[string]ActiveAlertView, len(warmViews))
	for _, v := range warmViews {
		byName[v.Labels["alertname"]] = v
	}
	if byName["AppHttpAvgLatencyCritical"].Status != "firing" {
		t.Fatalf("critical alert should be firing, got %+v", byName["AppHttpAvgLatencyCritical"])
	}
	wv := byName["AppHttpAvgLatencyHigh"]
	if wv.Status != "inhibited" || len(wv.InhibitedBy) != 1 || wv.InhibitedBy[0] != "AppHttpAvgLatencyCritical" {
		t.Fatalf("upgraded warning should appear inhibited by critical, got %+v", wv)
	}
}
