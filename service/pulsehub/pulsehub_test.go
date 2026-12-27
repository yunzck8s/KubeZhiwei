package pulsehub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/prometheus/alertmanager/template"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

const enrollKey = "enroll-key"

type request struct {
	path, auth, source, direct, uid string
	body                            []byte
}

// fakeHub 模拟 PulseHub：纳管后下发凭证，凭证被使用后不再下发
type fakeHub struct {
	mu        sync.Mutex
	mode      string
	down      bool
	cred      string // 已签发的专属凭证；空表示未纳管
	confirmed bool
	reqs      []request
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	h.reqs = append(h.reqs, request{
		path: r.URL.Path, auth: r.Header.Get("Authorization"), source: r.Header.Get("X-PulseHub-Source"),
		direct: r.Header.Get("X-PulseHub-Direct-Delivered"), uid: r.Header.Get("X-PulseHub-Cluster-UID"), body: body,
	})
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	resp := map[string]string{"mode": h.mode}
	switch {
	case h.cred != "" && token == h.cred:
		h.confirmed = true
	case token == enrollKey && !h.confirmed:
		if h.cred != "" {
			resp["credential"] = h.cred
		}
	default:
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid credential"})
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *fakeHub) set(fn func(h *fakeHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(h)
}

func (h *fakeHub) requests() []request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]request(nil), h.reqs...)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type harness struct {
	hub  *fakeHub
	kube *fake.Clientset
	f    *Forwarder
}

func start(t *testing.T, mode string, cfg Config) *harness {
	t.Helper()
	hub := &fakeHub{mode: mode}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"labels":{"alertname":"Watchdog","severity":"none"},"fingerprint":"x","startsAt":"2026-10-10T00:00:00Z","status":{"state":"active"}}]`))
	}))
	t.Cleanup(am.Close)
	kube := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("uid-123")}})
	cfg.URL, cfg.EnrollmentKey, cfg.Namespace, cfg.AlertmanagerAPI = srv.URL, enrollKey, "default", am.URL
	if cfg.SnapshotInterval == 0 {
		cfg.SnapshotInterval = time.Hour
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f, err := Start(ctx, cfg, kube, func() string { return "3.0_发布" })
	if err != nil {
		t.Fatal(err)
	}
	Default = f
	t.Cleanup(func() { Default = nil })
	return &harness{hub: hub, kube: kube, f: f}
}

func TestUnconfiguredKeepsDirectSending(t *testing.T) {
	Default = nil
	if !Forward(OriginAlertmanager, []byte(`{}`)) || !DirectSend() || !ForwardCycle(OriginNginx, nil) {
		t.Fatal("without PulseHub kubea must keep sending directly")
	}
}

func TestHandshakeAndCredentialPersistence(t *testing.T) {
	h := start(t, modeShadow, Config{})
	reqs := h.hub.requests()
	if len(reqs) != 1 || reqs[0].path != "/api/ingest/v1/snapshot" || reqs[0].uid != "uid-123" || reqs[0].auth != "Bearer "+enrollKey {
		t.Fatalf("handshake should be a snapshot with the enrollment key: %+v", reqs)
	}
	var snap struct {
		Alerts []map[string]any `json:"alerts"`
	}
	if err := json.Unmarshal(reqs[0].body, &snap); err != nil || len(snap.Alerts) != 1 {
		t.Fatalf("snapshot should carry the raw Alertmanager alerts: %s", reqs[0].body)
	}
	if h.f.Mode() != modeShadow || !Forward(OriginAlertmanager, []byte(`{"alerts":[]}`)) {
		t.Fatal("shadow mode keeps direct sending")
	}

	// PulseHub 纳管后下发凭证：kubea 保存到 Secret 并改用凭证
	h.hub.set(func(h *fakeHub) { h.cred = "phc_secret" })
	Forward(OriginAlertmanager, []byte(`{"alerts":[]}`))
	eventually(t, "credential saved", func() bool {
		s, err := h.kube.CoreV1().Secrets("default").Get(context.Background(), "kubea-pulsehub-credential", metav1.GetOptions{})
		return err == nil && string(s.Data["credential"]) == "phc_secret"
	})
	Forward(OriginAlertmanager, []byte(`{"alerts":[]}`))
	eventually(t, "credential used", func() bool {
		r := h.hub.requests()
		return r[len(r)-1].auth == "Bearer phc_secret"
	})
	for _, r := range h.hub.requests() {
		if r.direct != "" {
			t.Fatalf("shadow-mode payloads must not be flagged as direct-delivered: %+v", r)
		}
	}
}

func TestCredentialResetFallsBackToEnrollmentKey(t *testing.T) {
	h := start(t, modeShadow, Config{})
	h.hub.set(func(h *fakeHub) { h.cred = "phc_old" })
	Forward(OriginAlertmanager, []byte(`{}`))
	Forward(OriginAlertmanager, []byte(`{}`))
	eventually(t, "old credential in use", func() bool { r := h.hub.requests(); return r[len(r)-1].auth == "Bearer phc_old" })

	// 管理员重置凭证：旧凭证 401，kubea 回到统一密钥领取新凭证
	h.hub.set(func(h *fakeHub) { h.cred, h.confirmed = "phc_new", false })
	Forward(OriginAlertmanager, []byte(`{}`))
	eventually(t, "new credential in use", func() bool {
		Forward(OriginAlertmanager, []byte(`{}`))
		r := h.hub.requests()
		return r[len(r)-1].auth == "Bearer phc_new"
	})
}

func TestTakeoverDegradeAndRecover(t *testing.T) {
	h := start(t, modeTakeover, Config{DegradeAfter: 300 * time.Millisecond})
	var mu sync.Mutex
	var redirected []string
	expired := 0
	h.f.SetRedirect(func(raw []byte) { mu.Lock(); redirected = append(redirected, string(raw)); mu.Unlock() })
	h.f.SetOnDegrade(func() { mu.Lock(); expired++; mu.Unlock() })

	if Forward(OriginAlertmanager, []byte(`{"n":1}`)) {
		t.Fatal("takeover: kubea must not send directly")
	}
	eventually(t, "first payload delivered", func() bool { return len(h.hub.requests()) == 2 })

	// PulseHub 宕机：在降级前进来的报文排队，降级时补发到群机器人
	h.hub.set(func(h *fakeHub) { h.down = true })
	if Forward(OriginAlertmanager, []byte(`{"n":2}`)) {
		t.Fatal("not degraded yet")
	}
	eventually(t, "degraded", func() bool { return DirectSend() })
	eventually(t, "queued payload redirected", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(redirected) == 1 && redirected[0] == `{"n":2}` && expired == 1
	})
	if !Forward(OriginAlertmanager, []byte(`{"n":3}`)) {
		t.Fatal("degraded: kubea must send directly")
	}

	// 恢复后补报，两份都带 Direct-Delivered；降级结束
	h.hub.set(func(h *fakeHub) { h.down = false })
	eventually(t, "backlog delivered", func() bool { return len(h.hub.requests()) == 4 })
	for _, r := range h.hub.requests()[2:] {
		if r.direct != "true" {
			t.Fatalf("payloads kubea sent itself must be flagged: %+v", r)
		}
	}
	if DirectSend() {
		t.Fatal("recovered: PulseHub should be in charge again")
	}
}

func TestForwardCycleKeepsStartTimeAndResolves(t *testing.T) {
	h := start(t, modeShadow, Config{})
	alert := func(path string) template.Alert {
		return template.Alert{Status: "firing", Labels: template.KV{"alertname": "SlowPath", "path": path}, StartsAt: time.Now()}
	}
	ForwardCycle(OriginNginx, []template.Alert{alert("/a"), alert("/b")})
	time.Sleep(20 * time.Millisecond)
	ForwardCycle(OriginNginx, []template.Alert{alert("/a")})
	eventually(t, "three payloads", func() bool { return len(h.hub.requests()) == 4 })

	var first, second, resolved template.Data
	reqs := h.hub.requests()
	for i, d := range []*template.Data{&first, &second, &resolved} {
		if err := json.Unmarshal(reqs[i+1].body, d); err != nil {
			t.Fatal(err)
		}
		if reqs[i+1].source != OriginNginx {
			t.Fatalf("source header = %q", reqs[i+1].source)
		}
	}
	start := map[string]time.Time{}
	for _, a := range first.Alerts {
		start[a.Labels["path"]] = a.StartsAt
		if a.Fingerprint == "" {
			t.Fatal("fingerprint missing")
		}
	}
	if len(second.Alerts) != 1 || !second.Alerts[0].StartsAt.Equal(start["/a"]) {
		t.Fatalf("a still-firing alert must keep its first start time: %+v", second.Alerts)
	}
	if resolved.Status != "resolved" || len(resolved.Alerts) != 1 || resolved.Alerts[0].Labels["path"] != "/b" ||
		!resolved.Alerts[0].StartsAt.Equal(start["/b"]) || resolved.Alerts[0].EndsAt.IsZero() {
		t.Fatalf("a vanished alert must resolve with its original start: %+v", resolved)
	}
}


func TestFingerprintIgnoresProjectLabel(t *testing.T) {
	fp1 := fingerprint(template.KV{"alertname": "SlowPath", "path": "/a", "project": "3.0_前"})
	fp2 := fingerprint(template.KV{"alertname": "SlowPath", "path": "/a", "project": "3.0_后"})
	fp3 := fingerprint(template.KV{"alertname": "SlowPath", "path": "/a"})
	if fp1 == "" || fp1 != fp2 || fp1 != fp3 {
		t.Fatalf("fingerprint should ignore project label: fp1=%s fp2=%s fp3=%s", fp1, fp2, fp3)
	}
}

func TestStartWithRetry_RecoversKubeSystemAndResolvesAlertmanagerLazily(t *testing.T) {
	savedDefault := GetDefault()
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(savedDefault) })

	hub := &fakeHub{mode: modeShadow}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)

	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"labels":{"alertname":"Watchdog","severity":"none"},"fingerprint":"x","startsAt":"2026-10-10T00:00:00Z","status":{"state":"active"}}]`))
	}))
	t.Cleanup(am.Close)

	kube := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("uid-retry")}})
	var nsCalls atomic.Int32
	kube.PrependReactor("get", "namespaces", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		if nsCalls.Add(1) <= 2 {
			return true, nil, errors.New("apiserver temporarily unavailable")
		}
		return false, nil, nil
	})

	var amCalls atomic.Int32
	var readyCalls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	startWithRetryAndInterval(ctx, Config{
		URL:              srv.URL,
		EnrollmentKey:    enrollKey,
		Namespace:        "default",
		SnapshotInterval: 20 * time.Millisecond,
		ResolveAlertmanagerAPI: func(_ context.Context) string {
			if amCalls.Add(1) == 1 {
				return ""
			}
			return am.URL
		},
	}, kube, func() string { return "3.0" }, func(_ *Forwarder) {
		readyCalls.Add(1)
	}, 5*time.Millisecond, 15*time.Millisecond)

	eventually(t, "PulseHub StartWithRetry recovery", func() bool { return GetDefault() != nil })
	if readyCalls.Load() != 1 {
		t.Fatalf("expected onReady once, got %d", readyCalls.Load())
	}
	eventually(t, "lazy Alertmanager snapshot upload", func() bool {
		for _, r := range hub.requests() {
			if r.path == "/api/ingest/v1/snapshot" {
				return true
			}
		}
		return false
	})
}
