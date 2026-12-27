package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestNewVLogClient_RequiresEndpoint(t *testing.T) {
	if _, err := NewVLogClient(config.LogBackendEndpointConfig{}); err == nil {
		t.Fatal("expected error for empty endpoint")
	}
}

func TestVLogClient_Type(t *testing.T) {
	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: "http://vlog.example"})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}
	if c.Type() != BackendVLogCluster {
		t.Fatalf("Type() = %s, want %s", c.Type(), BackendVLogCluster)
	}
}

func TestVLogClient_TestConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{
		Endpoint: srv.URL,
		Timeout:  5,
	})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	if err := c.TestConnection(context.Background()); err != nil {
		t.Fatalf("TestConnection() error = %v", err)
	}
}

func TestVLogClient_SetRequestHeaders(t *testing.T) {
	c, err := NewVLogClient(config.LogBackendEndpointConfig{
		Endpoint:  "http://vlog.example",
		TenantID:  "org-1", // VictoriaLogs 单租户部署下不使用，不应下发任何 header
		AuthToken: "tok",
	})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, "http://example.com", nil)
	c.setRequestHeaders(req)
	if got := req.Header.Get("X-Scope-OrgID"); got != "" {
		t.Fatalf("X-Scope-OrgID = %q, want empty (VictoriaLogs 不使用 Loki 的租户头)", got)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("Authorization = %q, want Bearer tok", got)
	}
}

// mockVLogQueryServer 返回按行 JSON（JSON Lines），模拟 /select/logsql/query 真实响应格式
func mockVLogQueryServer(t *testing.T, wantPathPrefix string, lines []string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, wantPathPrefix) {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Join(lines, "\n"))
	}))
}

func TestVLogClient_QueryLogs(t *testing.T) {
	line := `{"_msg":"boom","_time":"2026-07-15T05:22:01.917077856Z","kubernetes.pod_namespace":"coroot","kubernetes.pod_name":"coroot-node-agent-85mns","kubernetes.container_name":"node-agent","kubernetes.pod_node_name":"node-1","stream":"stderr"}`
	srv := mockVLogQueryServer(t, "/select/logsql/query", []string{line})
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	entries, err := c.QueryLogs(context.Background(), LogQueryParams{
		Namespace: "coroot",
		Start:     time.Now().Add(-time.Hour),
		End:       time.Now(),
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	got := entries[0]
	if got.Namespace != "coroot" || got.Pod != "coroot-node-agent-85mns" || got.Container != "node-agent" ||
		got.Node != "node-1" || got.Stream != "stderr" || got.Message != "boom" {
		t.Fatalf("unexpected entry: %+v", got)
	}
}

func TestVLogClient_QueryOOMLogs(t *testing.T) {
	line := `{"_msg":"java.lang.OutOfMemoryError","_time":"2026-07-15T05:22:01.917077856Z","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"app-1","kubernetes.container_name":"app","kubernetes.pod_node_name":"node-2","kubernetes.pod_labels.app":"my-app","stream":"stdout"}`
	srv := mockVLogQueryServer(t, "/select/logsql/query", []string{line})
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	entries, err := c.QueryOOMLogs(context.Background(), time.Now().Add(-time.Hour), time.Now(),
		[]string{"prod"}, []string{"OutOfMemoryError"})
	if err != nil {
		t.Fatalf("QueryOOMLogs() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if entries[0].PodName != "app-1" || entries[0].NodeName != "node-2" || entries[0].AppName != "my-app" {
		t.Fatalf("unexpected entry: %+v", entries[0])
	}
}

func TestVLogClient_GetLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"values":[{"value":"_msg","hits":10},{"value":"kubernetes.pod_namespace","hits":10}]}`)
	}))
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	labels, err := c.GetLabels(context.Background())
	if err != nil {
		t.Fatalf("GetLabels() error = %v", err)
	}
	want := []string{"_msg", "kubernetes.pod_namespace"}
	if len(labels) != len(want) || labels[0] != want[0] || labels[1] != want[1] {
		t.Fatalf("GetLabels() = %v, want %v", labels, want)
	}
}

func TestBuildLogsQL(t *testing.T) {
	tests := []struct {
		name   string
		params LogQueryParams
		want   string
	}{
		{
			name:   "no filters",
			params: LogQueryParams{},
			want:   "*",
		},
		{
			name:   "namespace only",
			params: LogQueryParams{Namespace: "ns1"},
			want:   `{kubernetes.pod_namespace="ns1"}`,
		},
		{
			name:   "namespace+pod+container",
			params: LogQueryParams{Namespace: "ns1", Pod: "pod1", Container: "c1"},
			want:   `{kubernetes.pod_namespace="ns1",kubernetes.pod_name="pod1",kubernetes.container_name="c1"}`,
		},
		{
			name:   "keyword appended as phrase",
			params: LogQueryParams{Namespace: "ns1", Keyword: "out of memory"},
			want:   `{kubernetes.pod_namespace="ns1"} "out of memory"`,
		},
		{
			name:   "app and exclude pushdown",
			params: LogQueryParams{Namespace: "ns1", App: "order-svc", Keyword: "ERROR", Exclude: "healthcheck"},
			want:   `{kubernetes.pod_namespace="ns1"} (kubernetes.pod_labels.app:="order-svc" OR "kubernetes.pod_labels.app.kubernetes.io/name":="order-svc" OR "kubernetes.pod_labels.k8s-app":="order-svc" OR kubernetes.pod_name:~"^order-svc($|-([0-9]+|[a-z0-9]{5}|[a-z0-9]{6,10}-[a-z0-9]{5}))$") "ERROR" -"healthcheck"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildLogsQL(tt.params); got != tt.want {
				t.Errorf("buildLogsQL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildOOMLogsQL(t *testing.T) {
	tests := []struct {
		name       string
		namespaces []string
		patterns   []string
		want       string
	}{
		{name: "no filters", want: `* NOT kubernetes.container_name:kubea`},
		{name: "single namespace", namespaces: []string{"ns1"}, want: `{kubernetes.pod_namespace="ns1"} NOT kubernetes.container_name:kubea`},
		{name: "multi namespace", namespaces: []string{"ns1", "ns2"}, want: `{kubernetes.pod_namespace=~"ns1|ns2"} NOT kubernetes.container_name:kubea`},
		{
			name:       "with patterns",
			namespaces: []string{"ns1"},
			patterns:   []string{"OOM", "OutOfMemory"},
			want:       `{kubernetes.pod_namespace="ns1"} NOT kubernetes.container_name:kubea ~"OOM|OutOfMemory"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildOOMLogsQL(tt.namespaces, tt.patterns); got != tt.want {
				t.Errorf("buildOOMLogsQL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildLogQLFromParams(t *testing.T) {
	c := &LokiClient{}
	tests := []struct {
		name   string
		params LogQueryParams
		want   string
	}{
		{
			name:   "empty",
			params: LogQueryParams{},
			want:   `{namespace=~".+"}`,
		},
		{
			name:   "with app and exclude",
			params: LogQueryParams{Namespace: "default", App: "order-service", Keyword: "ERROR", Exclude: "healthcheck"},
			want:   `{namespace="default",app="order-service"} |~ "ERROR" != "healthcheck"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.buildLogQLFromParams(tt.params); got != tt.want {
				t.Errorf("buildLogQLFromParams() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestVLogClient_GetFieldValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/select/logsql/field_values" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		if r.Form.Get("field") != "app" {
			t.Errorf("field = %q, want app", r.Form.Get("field"))
		}
		w.WriteHeader(http.StatusOK)
		// 乱序返回，测试客户端按 hits 降序、名称升序排序
		_, _ = io.WriteString(w, `{"values":[{"value":"redis","hits":10},{"value":"mysql","hits":29},{"value":"mongodb","hits":10}]}`)
	}))
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	hits, err := c.GetFieldValues(context.Background(), `{service_type="middleware-binary"}`, "app", time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatalf("GetFieldValues() error = %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("len(hits) = %d, want 3", len(hits))
	}
	// 期望：mysql(29) 第一；mongodb(10) 和 redis(10) 命中相同时按字母序升序 mongodb 在前
	if hits[0].Value != "mysql" || hits[0].Hits != 29 {
		t.Errorf("hits[0] = %+v, want mysql:29", hits[0])
	}
	if hits[1].Value != "mongodb" || hits[1].Hits != 10 {
		t.Errorf("hits[1] = %+v, want mongodb:10", hits[1])
	}
	if hits[2].Value != "redis" || hits[2].Hits != 10 {
		t.Errorf("hits[2] = %+v, want redis:10", hits[2])
	}
}

func TestVLogClient_QueryLogs_EmptySlice(t *testing.T) {
	srv := mockVLogQueryServer(t, "/select/logsql/query", []string{})
	defer srv.Close()

	c, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatalf("NewVLogClient() error = %v", err)
	}

	entries, err := c.QueryLogs(context.Background(), LogQueryParams{
		Namespace: "empty",
		Start:     time.Now().Add(-time.Hour),
		End:       time.Now(),
	})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if entries == nil {
		t.Fatal("QueryLogs() returned nil entries, want non-nil empty slice")
	}
	if len(entries) != 0 {
		t.Fatalf("len(entries) = %d, want 0", len(entries))
	}
}
