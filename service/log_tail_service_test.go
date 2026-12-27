package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestTail_ValidationAndGuards(t *testing.T) {
	var nilSvc *LogUnifiedService
	if err := nilSvc.StreamTail(context.Background(), "", "", 100, func(LogTailFrame) error { return nil }); err == nil {
		t.Fatal("nil service should fail")
	}
	r := logTestResolver(&config.LogOOMAutoDumpConfig{}, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471)))
	svc := NewLogUnifiedService(r, nil)
	if err := svc.StreamTail(context.Background(), "", "", 100, nil); err == nil {
		t.Fatal("nil emit should fail")
	}
	if err := svc.StreamTail(context.Background(), "", `ns:prod OR pod:web-0`, 100, func(LogTailFrame) error { return nil }); !IsKeywordValidationError(err) {
		t.Fatalf("invalid DSL err = %v, want KeywordValidationError", err)
	}
}

func TestTail_Mode1_K8sPodFastPathAndFallback(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedWin, savedHB := tailBatchWindow, tailHeartbeatInterval
	tailBatchWindow, tailHeartbeatInterval = 30*time.Millisecond, 5*time.Second
	t.Cleanup(func() { tailBatchWindow, tailHeartbeatInterval = savedWin, savedHB })

	var gotTailLines, gotContainer, gotFollow, gotTimestamps string
	k8sAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/prod/pods/order-0":
			_ = json.NewEncoder(w).Encode(&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "order-0", Namespace: "prod", Labels: map[string]string{"app": "order"}},
				Spec:       corev1.PodSpec{NodeName: "worker-1", Containers: []corev1.Container{{Name: "app"}}},
			})
		case "/api/v1/namespaces/prod/pods/order-0/log":
			q := r.URL.Query()
			gotTailLines = q.Get("tailLines")
			gotContainer = q.Get("container")
			gotFollow = q.Get("follow")
			gotTimestamps = q.Get("timestamps")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "2026-11-20T09:10:00Z ERROR OutOfMemoryError boom\n")
			_, _ = io.WriteString(w, "2026-11-20T09:10:01Z INFO ignore OutOfMemoryError\n")
			_, _ = io.WriteString(w, "2026-11-20T09:10:02Z ERROR OutOfMemoryError two\n")
		case "/api/v1/namespaces/prod/pods/multi-0":
			_ = json.NewEncoder(w).Encode(&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "multi-0", Namespace: "prod"},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}, {Name: "sidecar"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer k8sAPISrv.Close()

	k8sClient, err := kubernetes.NewForConfig(&rest.Config{Host: k8sAPISrv.URL})
	if err != nil {
		t.Fatal(err)
	}

	var vlogTailCalls atomic.Int32
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/select/logsql/tail" {
			vlogTailCalls.Add(1)
			_, _ = io.WriteString(w, fmt.Sprintf(`{"_time":%q,"_msg":"fallback from vlog","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"multi-0"}`+"\n", time.Now().UTC().Format(time.RFC3339Nano)))
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendVLogCluster),
		Backends:     config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, k8sClient), nil)

	// 1. Single pod fast path with Go-side DSL filtering
	var frames []LogTailFrame
	err = svc.StreamTail(context.Background(), "prod", "ns:prod pod:order-0 OutOfMemoryError -ignore", 999, func(f LogTailFrame) error {
		frames = append(frames, f)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamTail(k8s_pod) error = %v", err)
	}
	if gotTailLines != "500" || gotContainer != "app" || gotFollow != "true" || gotTimestamps != "true" {
		t.Fatalf("unexpected GetLogs params: tail=%s container=%s follow=%s ts=%s", gotTailLines, gotContainer, gotFollow, gotTimestamps)
	}
	if len(frames) < 2 || frames[0].Type != LogTailTypeStatus || frames[0].Mode != LogTailModeK8sPod {
		t.Fatalf("expected status k8s_pod first, got: %+v", frames)
	}
	var gotEntries []*UnifiedLogEntry
	for _, f := range frames {
		if f.Type == LogTailTypeEntries {
			gotEntries = append(gotEntries, f.Entries...)
		}
	}
	if len(gotEntries) != 2 || gotEntries[0].Service != "order" || gotEntries[0].Host != "worker-1" || gotEntries[0].Status != LogStatusError {
		t.Fatalf("unexpected filtered k8s pod entries: %+v", gotEntries)
	}

	// 2. Multi-container pod without container selection -> falls back gracefully to backend tail
	frames = nil
	err = svc.StreamTail(context.Background(), "prod", "ns:prod pod:multi-0", 50, func(f LogTailFrame) error {
		frames = append(frames, f)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamTail(multi-container fallback) error = %v", err)
	}
	if vlogTailCalls.Load() != 1 || len(frames) < 2 || frames[0].Mode != LogTailModeVLogTail {
		t.Fatalf("expected vlog_tail fallback on multi-container pod, got calls=%d frames=%+v", vlogTailCalls.Load(), frames)
	}
}

func TestTail_Mode2_VLogTailBatchingHeartbeatAndCancel(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"prod": {}}, defaultCluster: "prod"}

	savedWin, savedHB := tailBatchWindow, tailHeartbeatInterval
	tailBatchWindow, tailHeartbeatInterval = 40*time.Millisecond, 75*time.Millisecond
	t.Cleanup(func() { tailBatchWindow, tailHeartbeatInterval = savedWin, savedHB })

	baseGoroutines := runtime.NumGoroutine()
	now := time.Now().UTC()
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/select/logsql/tail" {
			http.NotFound(w, r)
			return
		}
		fl, _ := w.(http.Flusher)
		for i := 0; i < 55; i++ {
			_, _ = fmt.Fprintf(w, `{"_time":%q,"_msg":"vlog line %d","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"api-0"}`+"\n",
				now.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano), i)
		}
		if fl != nil {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))), nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var frames []LogTailFrame
	totalEntries := 0
	seenHeartbeat := false
	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTail(ctx, "prod", "", 100, func(f LogTailFrame) error {
			mu.Lock()
			defer mu.Unlock()
			frames = append(frames, f)
			if f.Type == LogTailTypeEntries {
				totalEntries += len(f.Entries)
			}
			if f.Type == LogTailTypeHeartbeat {
				seenHeartbeat = true
				cancel()
			}
			return nil
		})
	}()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("StreamTail(vlog_tail) error = %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for vlog_tail batching and heartbeat")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(frames) < 4 || frames[0].Mode != LogTailModeVLogTail || totalEntries != 55 || !seenHeartbeat {
		t.Fatalf("unexpected vlog_tail frames: count=%d totalEntries=%d heartbeat=%v first=%+v", len(frames), totalEntries, seenHeartbeat, frames[0])
	}
	// Verify micro-batching split 55 entries into [50, 5]
	var batchLens []int
	for _, f := range frames {
		if f.Type == LogTailTypeEntries {
			batchLens = append(batchLens, len(f.Entries))
		}
	}
	if len(batchLens) != 2 || batchLens[0] != 50 || batchLens[1] != 5 {
		t.Fatalf("unexpected micro-batch sizes: %v, want [50 5]", batchLens)
	}
	time.Sleep(30 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > baseGoroutines+4 {
		t.Fatalf("possible goroutine leak: before=%d after=%d", baseGoroutines, after)
	}
}

func TestTail_Mode3_LokiWSAndPollFallback(t *testing.T) {
	savedK8s := K8s
	t.Cleanup(func() { K8s = savedK8s })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"loki": {}}, defaultCluster: "loki"}

	savedWin, savedHB, savedPoll := tailBatchWindow, tailHeartbeatInterval, tailPollInterval
	tailBatchWindow, tailHeartbeatInterval, tailPollInterval = 25*time.Millisecond, 5*time.Second, 30*time.Millisecond
	t.Cleanup(func() { tailBatchWindow, tailHeartbeatInterval, tailPollInterval = savedWin, savedHB, savedPoll })

	// Case A: Native Loki /loki/api/v1/tail WebSocket
	now := time.Now().UTC().Truncate(time.Millisecond)
	var gotTenant, gotQuery, gotLimit string
	upgrader := websocket.Upgrader{}
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/tail" {
			http.NotFound(w, r)
			return
		}
		gotTenant = r.Header.Get("X-Scope-OrgID")
		gotQuery = r.URL.Query().Get("query")
		gotLimit = r.URL.Query().Get("limit")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		payload, _ := json.Marshal(map[string]any{
			"streams": []map[string]any{{
				"stream": map[string]string{"namespace": "prod", "pod": "pay-0", "app": "pay"},
				"values": [][]string{{fmt.Sprintf("%d", now.UnixNano()), `{"level":"error","trace_id":"abcd1234abcd1234","msg":"db down"}`}},
			}},
		})
		_ = conn.WriteMessage(websocket.TextMessage, payload)
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	}))
	defer wsSrv.Close()

	cfgA := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiCluster: config.LogBackendEndpointConfig{Endpoint: wsSrv.URL, TenantID: "tenant-a", Timeout: 5}},
	}
	svcA := NewLogUnifiedService(logTestResolver(cfgA, fake.NewSimpleClientset(logTestService("prometheus", "loki-distributed-gateway", 80))), nil)
	var framesA []LogTailFrame
	if err := svcA.StreamTail(context.Background(), "loki", "source:k8s", 77, func(f LogTailFrame) error {
		framesA = append(framesA, f)
		return nil
	}); err != nil {
		t.Fatalf("StreamTail(loki_tail) error = %v", err)
	}
	if gotTenant != "tenant-a" || gotLimit != "77" || !strings.Contains(gotQuery, `namespace=~".+"`) {
		t.Fatalf("unexpected Loki WS dial params: tenant=%q limit=%q query=%q", gotTenant, gotLimit, gotQuery)
	}
	if len(framesA) != 2 || framesA[0].Mode != LogTailModeLokiTail || len(framesA[1].Entries) != 1 || framesA[1].Entries[0].TraceID != "abcd1234abcd1234" {
		t.Fatalf("unexpected loki_tail frames: %+v", framesA)
	}

	// Case B: Loki WS 404 -> controlled incremental poll fallback with overlap dedup
	var pollStep atomic.Int32
	pollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/loki/api/v1/tail" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/loki/api/v1/query_range" {
			step := pollStep.Add(1)
			var vals [][]string
			if step == 1 {
				vals = [][]string{
					{fmt.Sprintf("%d", now.Add(time.Second).UnixNano()), "line-2"},
					{fmt.Sprintf("%d", now.UnixNano()), "line-1"},
				}
			} else {
				vals = [][]string{
					{fmt.Sprintf("%d", now.Add(2*time.Second).UnixNano()), "line-3"},
					{fmt.Sprintf("%d", now.Add(time.Second).UnixNano()), "line-2"},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "streams",
					"result":     []any{map[string]any{"stream": map[string]string{"namespace": "prod", "pod": "api-0"}, "values": vals}},
				},
			})
		}
	}))
	defer pollSrv.Close()

	cfgB := &config.LogOOMAutoDumpConfig{
		Backends: config.LogBackendsConfig{LokiStandalone: config.LogBackendEndpointConfig{Endpoint: pollSrv.URL, Timeout: 5}},
	}
	svcB := NewLogUnifiedService(logTestResolver(cfgB, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), nil)
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()

	var muB sync.Mutex
	var framesB []LogTailFrame
	var streamedMsgs []string
	errChB := make(chan error, 1)
	go func() {
		errChB <- svcB.StreamTail(ctxB, "loki", "source:k8s", 50, func(f LogTailFrame) error {
			muB.Lock()
			defer muB.Unlock()
			framesB = append(framesB, f)
			if f.Type == LogTailTypeEntries {
				for _, e := range f.Entries {
					streamedMsgs = append(streamedMsgs, e.Message)
				}
				if len(streamedMsgs) >= 3 {
					cancelB()
				}
			}
			return nil
		})
	}()

	select {
	case err := <-errChB:
		if err != nil {
			t.Fatalf("StreamTail(poll_fallback) error = %v", err)
		}
	case <-time.After(3 * time.Second):
		cancelB()
		t.Fatal("timed out waiting for poll_fallback")
	}

	muB.Lock()
	defer muB.Unlock()
	if len(framesB) < 2 || framesB[0].Mode != LogTailModePollFallback {
		t.Fatalf("expected poll_fallback status first, got: %+v", framesB)
	}
	if strings.Join(streamedMsgs, ",") != "line-1,line-2,line-3" {
		t.Fatalf("expected ascending deduplicated [line-1,line-2,line-3], got: %v", streamedMsgs)
	}

	// Case C: Mixed K8s + MW on Loki -> immediate poll_fallback merging both sources
	mwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, fmt.Sprintf(`{"_time":%q,"_msg":"mw-line-1","service_type":"middleware-binary","app":"redis","host":"n1"}`+"\n", now.Add(3*time.Second).Format(time.RFC3339Nano)))
	}))
	defer mwSrv.Close()
	mwVLog, _ := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: mwSrv.URL, Timeout: 5})
	svcMixed := NewLogUnifiedService(logTestResolver(cfgB, fake.NewSimpleClientset(logTestService("prometheus", "loki", 3100))), mwVLog)
	ctxC, cancelC := context.WithCancel(context.Background())
	defer cancelC()
	var mixedStatus string
	var mixedCount int
	_ = svcMixed.StreamTail(ctxC, "loki", "", 50, func(f LogTailFrame) error {
		if f.Type == LogTailTypeStatus {
			mixedStatus = f.Mode
		}
		if f.Type == LogTailTypeEntries {
			mixedCount += len(f.Entries)
			cancelC()
		}
		return nil
	})
	if mixedStatus != LogTailModePollFallback || mixedCount == 0 {
		t.Fatalf("expected mixed K8s+MW on Loki to emit poll_fallback with entries, got mode=%s count=%d", mixedStatus, mixedCount)
	}
}
