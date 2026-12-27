package service_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/controller"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise real Sidecar plugins, internal Gin handlers, and outbound clients on loopback.
func TestPiControlExternalGateways(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run the Sidecar external gateway integration")
	}
	token := rand.Text()
	service.InstallExternalGatewayFixture(t, token)
	var calls, pages atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	type lookupInput struct {
		Key string `json:"key"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "lookup", Description: "Look up a fixture record"},
		func(_ context.Context, _ *mcp.CallToolRequest, args lookupInput) (*mcp.CallToolResult, any, error) {
			calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "status-" + args.Key}}}, nil, nil
		})
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		pages.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><body><script>HIDE_ME</script><p>TESTDOC_42</p></body></html>")
	})
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-kubea-") || strings.EqualFold(k, "authorization") {
				t.Errorf("unexpected internal header forwarded to fixture: %s", k)
			}
		}
		mux.ServeHTTP(w, r)
	}))
	defer dest.Close()
	enabled := true
	_, err := service.Agent.PluginSettings.UpdatePlugin(t.Context(), service.AgentPluginIDWebAccess,
		service.AgentPluginUpdateRequest{Enabled: &enabled, Config: map[string]any{"allowed_domains": []string{"127.0.0.1"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := service.Agent.ExternalMCP.CreateServer(t.Context(), service.ExternalMCPCreateRequest{
		Name: "fixture", Transport: service.ExternalMCPTransportStreamableHTTP, EndpointURL: dest.URL + "/mcp",
		VisibleUsers: []string{"alice"}, VisibleClusters: []string{"c1"}, Enabled: &enabled,
	}, "admin", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/api/agent/internal/external-mcp/catalog", controller.Agent.InternalExternalMCPCatalog)
	router.POST("/api/agent/internal/external-mcp/invoke", controller.Agent.InternalExternalMCPInvoke)
	router.POST("/api/agent/internal/web-access/fetch", controller.Agent.InternalWebAccessFetch)
	bff := httptest.NewServer(router)
	defer bff.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", "test/fixtures/externalGateways.ts", bff.URL, dest.URL, t.TempDir())
	cmd.Dir = "../agent-sidecar"
	sign := func(uid, cluster string, admin bool) string {
		scope, err := service.SignAgentMCPScopeToken(service.AgentMCPScopeSigningSecret(service.Agent), &service.AgentExecutionScope{
			ScopeVersion: service.AgentScopeVersionV2, AuthMode: service.AgentAuthModeInteractive,
			UserID: uid, SessionID: "s", TurnID: "t", TargetCluster: cluster, IsSuperAdmin: admin,
		})
		if err != nil {
			t.Fatal(err)
		}
		return scope
	}
	if err := service.ExtMCPApprovals.MintApprovalTicket(t.Context(), service.ExtMCPApprovalTicket{
		UserID: "alice", SessionID: "s", TurnID: "t", ToolUseID: "approved", ServerID: srv.ID, ToolName: "lookup",
		ArgsSHA256: service.ComputeExtMCPArgsHash(map[string]any{"key": "ci42"}),
	}); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "KUBEA_FIXTURE_TOKEN="+token,
		"KUBEA_FIXTURE_ALICE="+sign("alice", "c1", true),
		"KUBEA_FIXTURE_BOB="+sign("bob", "c1", false),
		"KUBEA_FIXTURE_OTHER="+sign("alice", "other", false))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Sidecar integration: %v\n%s", err, out)
	}
	if calls.Load() != 1 || pages.Load() != 1 {
		t.Fatalf("unexpected upstream counts: MCP=%d, web=%d", calls.Load(), pages.Load())
	}
}
