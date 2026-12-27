package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestLogBackendConnectionResponses(t *testing.T) {
	backends := []struct {
		kind  BackendType
		path  string
		valid string
		empty string
		null  string
		wrong string
	}{
		{BackendLokiStandalone, "/loki/api/v1/labels", `{"status":"success","data":["app"]}`, `{"status":"success","data":[]}`, `{"status":"success","data":null}`, `{"status":"success","data":{}}`},
		{BackendLokiCluster, "/loki/api/v1/labels", `{"status":"success","data":["app"]}`, `{"status":"success","data":[]}`, `{"status":"success","data":null}`, `{"status":"success","data":{}}`},
		{BackendVLogCluster, "/select/logsql/field_names", `{"values":[{"value":"_msg","hits":1}]}`, `{"values":[]}`, `{"values":null}`, `{"values":{}}`},
	}
	for _, backend := range backends {
		t.Run(string(backend.kind), func(t *testing.T) {
			cases := []struct {
				name string
				code int
				body string
				ok   bool
			}{
				{"valid", 200, backend.valid, true},
				{"empty_array", 200, backend.empty, true},
				{"unauthorized", 401, backend.valid, false},
				{"not_found", 404, backend.valid, false},
				{"server_error", 500, backend.valid, false},
				{"html", 200, "<html>OK</html>", false},
				{"invalid_json", 200, "{", false},
				{"missing_fields", 200, "{}", false},
				{"null_array", 200, backend.null, false},
				{"wrong_shape", 200, backend.wrong, false},
				{"failed_status", 200, `{"status":"error","data":[]}`, false},
				{"trailing_json", 200, backend.valid + "{}", false},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					var requests atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						if r.Method != http.MethodGet || r.URL.Path != backend.path {
							t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.Path, backend.path)
						}
						if backend.kind == BackendVLogCluster {
							if r.URL.Query().Get("query") != "_time:1m" {
								t.Errorf("query = %q, want _time:1m", r.URL.RawQuery)
							}
							if r.Header.Get("Authorization") != "Bearer test-token" {
								t.Error("missing VLog authorization")
							}
						} else if backend.kind == BackendLokiCluster && r.Header.Get("X-Scope-OrgID") != "test-tenant" {
							t.Error("missing Loki tenant")
						}
						w.WriteHeader(tc.code)
						fmt.Fprint(w, tc.body)
					}))
					defer srv.Close()
					ep := config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5, TenantID: "test-tenant", AuthToken: "test-token"}
					client, err := NewLogQueryBackend(backend.kind, &config.LogOOMAutoDumpConfig{Backends: config.LogBackendsConfig{
						LokiStandalone: ep, LokiCluster: ep, VLogCluster: ep,
					}})
					if err != nil {
						t.Fatal(err)
					}
					err = client.TestConnection(context.Background())
					if (err == nil) != tc.ok {
						t.Fatalf("TestConnection() = %v, want success=%v", err, tc.ok)
					}
					if requests.Load() != 1 {
						t.Errorf("requests = %d, want one query API request", requests.Load())
					}
				})
			}
		})
	}
}
