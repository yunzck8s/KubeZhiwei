package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestAutomaticLogBackendSharedByQueryContextAndOOM(t *testing.T) {
	var queryCalls atomic.Int32
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/select/logsql/field_names":
			fmt.Fprint(w, `{"values":[]}`)
		case "/select/logsql/query":
			queryCalls.Add(1)
			// 空查询结果仍是合法日志响应，不需要构造与本次改动无关的分页数据。
		default:
			http.NotFound(w, r)
		}
	}))
	defer backendServer.Close()
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			http.Error(w, "version unavailable", http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	}))
	defer apiServer.Close()
	realClient, err := kubernetes.NewForConfig(&rest.Config{Host: apiServer.URL})
	if err != nil {
		t.Fatal(err)
	}
	savedK8s, savedQuery, savedOOM := K8s, LogQuery, LogOOMAutoDump
	t.Cleanup(func() { K8s, LogQuery, LogOOMAutoDump = savedK8s, savedQuery, savedOOM })
	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{"test": realClient}, defaultCluster: "test"}
	cfg := &config.LogOOMAutoDumpConfig{
		Enabled:  true,
		Backends: config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: backendServer.URL, Timeout: 5}},
		Dedup:    config.DedupConfig{DumpWindowHours: 24, StateFile: filepath.Join(t.TempDir(), "dedup.json")},
	}
	client := fake.NewSimpleClientset(logTestService("vmks", "vlc-victoria-logs-cluster-vlselect", 9471))
	InitLogQueryService(cfg)
	LogQuery.resolver.getClient = func(string) (kubernetes.Interface, error) { return client, nil }
	ctx := context.Background()
	now := time.Now()
	if _, err := LogQuery.QueryLogs(ctx, "", LogQueryParams{Namespace: "prod", Start: now.Add(-time.Minute), End: now, Limit: 1}); err != nil {
		t.Fatalf("automatic query: %v", err)
	}
	if _, err := LogQuery.QueryLogContext(ctx, "", K8sLogContextParams{Namespace: "prod", Pod: "app-0", Container: "app", AnchorTs: now, Before: 1, After: 1}); err != nil {
		t.Fatalf("automatic context: %v", err)
	}
	if len(client.Actions()) != 3 {
		t.Fatalf("context should reuse query discovery, actions=%d", len(client.Actions()))
	}
	InitLogOOMAutoDumpService(cfg)
	LogOOMAutoDump.resolver.getClient = func(string) (kubernetes.Interface, error) { return client, nil }
	if err := LogOOMAutoDump.TestLokiConnection(ctx); err != nil {
		t.Fatalf("OOM discovery must survive unavailable version API: %v", err)
	}
	if _, err := LogOOMAutoDump.GetLokiLabels(ctx); err != nil {
		t.Fatalf("OOM labels: %v", err)
	}
	if LogOOMAutoDump.backendType != BackendVLogCluster || LogOOMAutoDump.k8sVersion != "" {
		t.Fatalf("unexpected OOM status: %v", LogOOMAutoDump.GetStatus())
	}
	if len(client.Actions()) != 6 || queryCalls.Load() < 2 {
		t.Fatalf("unexpected discovery/query counts: %d/%d", len(client.Actions()), queryCalls.Load())
	}
}

func TestLogBackendConnectionRespectsDeadline(t *testing.T) {
	for _, kind := range []BackendType{BackendLokiStandalone, BackendVLogCluster} {
		t.Run(string(kind), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
			defer srv.Close()
			ep := config.LogBackendEndpointConfig{Endpoint: srv.URL}
			backend, err := NewLogQueryBackend(kind, &config.LogOOMAutoDumpConfig{Backends: config.LogBackendsConfig{LokiStandalone: ep, VLogCluster: ep}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if err := backend.TestConnection(ctx); err == nil {
				t.Fatal("connection check ignored deadline")
			}
		})
	}
}

func TestHookOnlyLogDiagnosticsDoNotInitializeBackend(t *testing.T) {
	saved := LogOOMAutoDump
	t.Cleanup(func() { LogOOMAutoDump = saved })
	InitLogOOMAutoDumpService(&config.LogOOMAutoDumpConfig{
		Enabled: true, TriggerMode: config.OOMTriggerModeHook,
		Dedup: config.DedupConfig{StateFile: filepath.Join(t.TempDir(), "dedup.json")},
	})
	if err := LogOOMAutoDump.TestLokiConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("hook connection check = %v, want explicit disabled error", err)
	}
	if _, err := LogOOMAutoDump.GetLokiLabels(context.Background()); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("hook labels = %v, want explicit disabled error", err)
	}
	if LogOOMAutoDump.resolver != nil || LogOOMAutoDump.logBackend != nil {
		t.Fatal("hook diagnostics initialized a log backend")
	}
}
