package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/prometheus/alertmanager/template"
)

func withMockWebhookServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	prevTransport := alertHTTPClient.Transport
	alertHTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler(rec, r)
		return rec.Result(), nil
	})
	t.Cleanup(func() {
		alertHTTPClient.Transport = prevTransport
	})
	return "http://mock-webhook.local/hook"
}

// deliverAlertData 在 direct=false（PulseHub 接管）时只走完过滤与管道、不发送；direct=true 时照常扇出
func TestDeliverAlertDataRespectsDirect(t *testing.T) {
	var hits int32
	robotURL := withMockWebhookServer(t, func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})

	savedPipe, savedStore := AlertPipe, NotifyStore
	AlertPipe, NotifyStore = nil, nil
	defer func() { AlertPipe, NotifyStore = savedPipe, savedStore }()

	data := template.Data{Status: "firing", Alerts: []template.Alert{{
		Status:   "firing",
		Labels:   template.KV{"alertname": "NodeClockNotSynchronising", "severity": "warning", "instance": "10.0.0.1:9100"},
		StartsAt: time.Now(),
	}}}
	notifiers := map[string][]string{"wechat": {robotURL}}
	cfg := &config.AppConfig{}

	status, msg := deliverAlertData(data, notifiers, cfg, false)
	if status != http.StatusOK || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("takeover must not send: status=%d msg=%q hits=%d", status, msg, hits)
	}

	status, msg = deliverAlertData(data, notifiers, cfg, true)
	if status != http.StatusOK || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("direct mode must send once: status=%d msg=%q hits=%d", status, msg, hits)
	}
}

// 渠道发送失败（HTTP 500）时登记独立通知重试，保证 Alertmanager 随后的重试不会被管道当作重复/未知告警吞掉
func TestDeliverAlertDataRetriesAfterSendFailure(t *testing.T) {
	var failMode int32 = 1
	var bodies []string
	var mu sync.Mutex

	robotURL := withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&failMode) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})

	savedPipe, savedStore := AlertPipe, NotifyStore
	AlertPipe = newTestPipeline(t, time.Hour, nil)
	NotifyStore = nil
	defer func() { AlertPipe, NotifyStore = savedPipe, savedStore }()

	notifiers := map[string][]string{"wechat": {robotURL}}
	cfg := &config.AppConfig{}

	firingData := template.Data{Status: "firing", Alerts: []template.Alert{{
		Status:      "firing",
		Fingerprint: "fp-retry-1",
		Labels:      template.KV{"alertname": "KubePodCrashLooping", "severity": "critical", "instance": "10.0.0.1"},
		StartsAt:    time.Now(),
	}}}

	// 1. firing 首次发送失败返回 500，管道状态回滚；随后重试成功返回 200
	if st, _ := deliverAlertData(firingData, notifiers, cfg, true); st != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed send, got %d", st)
	}
	atomic.StoreInt32(&failMode, 0)
	if st, msg := deliverAlertData(firingData, notifiers, cfg, true); st != http.StatusOK {
		t.Fatalf("expected 200 on retry, got %d (%s)", st, msg)
	}

	// 2. resolved 首次发送失败返回 500，告警保持恢复并独立重试通知
	resolvedData := firingData
	resolvedData.Status = "resolved"
	resolvedData.Alerts = []template.Alert{{
		Status:      "resolved",
		Fingerprint: "fp-retry-1",
		Labels:      firingData.Alerts[0].Labels,
		EndsAt:      time.Now(),
	}}
	atomic.StoreInt32(&failMode, 1)
	if st, _ := deliverAlertData(resolvedData, notifiers, cfg, true); st != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed resolved send, got %d", st)
	}
	if active := AlertPipe.ActiveAlerts(); len(active) != 0 {
		t.Fatalf("resolved notification failure must not reactivate alert: %+v", active)
	}
	atomic.StoreInt32(&failMode, 0)
	if st, msg := deliverAlertData(resolvedData, notifiers, cfg, true); st != http.StatusOK {
		t.Fatalf("expected 200 on resolved retry, got %d (%s)", st, msg)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || !strings.Contains(bodies[1], "告警恢复") {
		t.Fatalf("expected 1 firing + 1 resolved message delivered, got %d: %v", len(bodies), bodies)
	}
}

// 大流量告警从存在异常变为 0 条异常（全量恢复）时，应正常经过管道产出并发送 resolved 通知，且清空活跃告警
func TestTrafficAlertFullRecoveryNotifies(t *testing.T) {
	var messages []string
	var mu sync.Mutex
	robotURL := withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		messages = append(messages, string(b))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})

	savedPipe, savedStore := AlertPipe, NotifyStore
	AlertPipe = newTestPipeline(t, time.Hour, nil)
	NotifyStore = nil
	defer func() { AlertPipe, NotifyStore = savedPipe, savedStore }()

	cfg := &config.AppConfig{
		TrafficAlert: config.TrafficAlertConfig{
			Enabled:               true,
			TimeWindow:            10,
			RequestSizeThreshold:  1024,
			ResponseSizeThreshold: 2048,
		},
	}
	svc := NewTrafficAlertService(nil, cfg, map[string][]string{"wechat": {robotURL}}, []string{"wechat"})

	// 第 1 轮：发现 1 条流量异常 → 发送 firing
	stat := TrafficStats{
		Domain:             "api.example.com",
		TopPath:            "/v1/export",
		TotalCount:         100,
		LargeResponseCount: 12,
		MaxResponseSize:    10485760,
	}
	a := svc.createTrafficAlert(stat, nil)
	svc.processAndDeliverCycle(t.Context(), []template.Alert{a})

	if got := len(AlertPipe.ActiveAlerts()); got != 1 {
		t.Fatalf("期望 1 条活跃流量告警，实际 %d", got)
	}

	// 第 2 轮：异常全部消失（nil）→ 必须发送 resolved 通知并清空活跃列表
	svc.processAndDeliverCycle(t.Context(), nil)

	if got := len(AlertPipe.ActiveAlerts()); got != 0 {
		t.Fatalf("流量异常全量恢复后活跃告警应清零，实际剩 %d 条", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(messages) != 2 {
		t.Fatalf("期望收到 1 条 firing + 1 条 resolved，实际收到 %d 条", len(messages))
	}
	if !strings.Contains(messages[1], "告警恢复") || !strings.Contains(messages[1], "api.example.com") || !strings.Contains(messages[1], "/v1/export") {
		t.Errorf("恢复通知应包含域名与路径信息，实际内容: %s", messages[1])
	}
}
