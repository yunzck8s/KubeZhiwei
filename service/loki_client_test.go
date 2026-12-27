package service

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// newTestLokiClient 构造一个用于解析测试的最小客户端。
func newTestLokiClient(t *testing.T) *LokiClient {
	t.Helper()
	client, err := NewLokiClient(&config.LokiConfig{
		Endpoint: "http://loki.example.com",
		Mode:     "standalone",
	})
	if err != nil {
		t.Fatalf("NewLokiClient() error = %v", err)
	}
	return client
}

// TestParseLogEntries_FallbackInstanceAndNode 验证 fluent-bit 把 Pod 名放在
// instance、节点名放在 node 标签时，解析仍能正确填充 PodName/NodeName（方案A回退）。
func TestParseLogEntries_FallbackInstanceAndNode(t *testing.T) {
	const body = `{
		"status": "success",
		"data": {
			"resultType": "streams",
			"result": [
				{
					"stream": {
						"namespace": "default",
						"app": "app-system-resource",
						"container": "app-system-resource",
						"instance": "app-system-resource-bbfb69669-zr2b8",
						"node": "work15",
						"job": "fluent-bit"
					},
					"values": [
						["1700000000000000000", "java.lang.OutOfMemoryError: Java heap space"]
					]
				}
			]
		}
	}`

	var resp LokiQueryResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	entries := newTestLokiClient(t).parseLogEntries(&resp)
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.PodName != "app-system-resource-bbfb69669-zr2b8" {
		t.Errorf("PodName = %q, want instance label value", e.PodName)
	}
	if e.NodeName != "work15" {
		t.Errorf("NodeName = %q, want node label value", e.NodeName)
	}
}

// TestParseLogEntries_PrefersPodAndNodeName 验证当 pod / node_name 标签存在时，
// 优先使用它们，回退逻辑不应覆盖。
func TestParseLogEntries_PrefersPodAndNodeName(t *testing.T) {
	const body = `{
		"status": "success",
		"data": {
			"resultType": "streams",
			"result": [
				{
					"stream": {
						"namespace": "default",
						"pod": "pod-from-pod-label",
						"instance": "pod-from-instance-label",
						"node_name": "node-from-node_name-label",
						"node": "node-from-node-label"
					},
					"values": [
						["1700000000000000000", "java.lang.OutOfMemoryError"]
					]
				}
			]
		}
	}`

	var resp LokiQueryResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	entries := newTestLokiClient(t).parseLogEntries(&resp)
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.PodName != "pod-from-pod-label" {
		t.Errorf("PodName = %q, want pod label to take precedence", e.PodName)
	}
	if e.NodeName != "node-from-node_name-label" {
		t.Errorf("NodeName = %q, want node_name label to take precedence", e.NodeName)
	}
}

func TestNewLokiClient_NormalizesModeAndTenant(t *testing.T) {
	cfg := &config.LokiConfig{
		Endpoint: "http://loki.example.com/",
		Mode:     "  MicroServices ",
		TenantID: " tenant-a ",
	}

	client, err := NewLokiClient(cfg)
	if err != nil {
		t.Fatalf("NewLokiClient() error = %v", err)
	}

	if client.mode != lokiModeMicroservice {
		t.Fatalf("client.mode = %q, want %q", client.mode, lokiModeMicroservice)
	}
	if client.tenantID != "tenant-a" {
		t.Fatalf("client.tenantID = %q, want %q", client.tenantID, "tenant-a")
	}
	if client.endpoint != "http://loki.example.com" {
		t.Fatalf("client.endpoint = %q, want %q", client.endpoint, "http://loki.example.com")
	}
}

func TestNewLokiClient_InvalidMode(t *testing.T) {
	cfg := &config.LokiConfig{
		Endpoint: "http://loki.example.com",
		Mode:     "invalid",
		TenantID: "tenant-a",
	}

	if _, err := NewLokiClient(cfg); err == nil {
		t.Fatal("NewLokiClient() expected error for invalid mode, got nil")
	}
}

func TestNewLokiClient_MicroservicesRequiresTenant(t *testing.T) {
	cfg := &config.LokiConfig{
		Endpoint: "http://loki.example.com",
		Mode:     "microservices",
		TenantID: "   ",
	}

	if _, err := NewLokiClient(cfg); err == nil {
		t.Fatal("NewLokiClient() expected error when microservices tenant_id is empty, got nil")
	}
}

func TestNewLokiClient_StandaloneIgnoresTenant(t *testing.T) {
	cfg := &config.LokiConfig{
		Endpoint: "http://loki.example.com",
		Mode:     "standalone",
		TenantID: "tenant-a",
	}

	client, err := NewLokiClient(cfg)
	if err != nil {
		t.Fatalf("NewLokiClient() error = %v", err)
	}

	if client.tenantID != "" {
		t.Fatalf("client.tenantID = %q, want empty", client.tenantID)
	}

	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatalf("http.NewRequest() error = %v", err)
	}
	client.setRequestHeaders(req)
	if got := req.Header.Get("X-Scope-OrgID"); got != "" {
		t.Fatalf("X-Scope-OrgID = %q, want empty", got)
	}
}

func TestLokiClient_SetRequestHeaders_Microservices(t *testing.T) {
	cfg := &config.LokiConfig{
		Endpoint: "http://loki.example.com",
		Mode:     "microservices",
		TenantID: "tenant-a",
	}

	client, err := NewLokiClient(cfg)
	if err != nil {
		t.Fatalf("NewLokiClient() error = %v", err)
	}

	req, err := http.NewRequest(http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatalf("http.NewRequest() error = %v", err)
	}
	client.setRequestHeaders(req)
	if got := req.Header.Get("X-Scope-OrgID"); got != "tenant-a" {
		t.Fatalf("X-Scope-OrgID = %q, want %q", got, "tenant-a")
	}
}
