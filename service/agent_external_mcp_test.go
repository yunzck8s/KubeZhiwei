package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func newP4TestServices(t *testing.T) (*AgentPluginSettingsService, *AgentExternalMCPService, *AgentWebAccessService, *store.SecretCipher) {
	t.Helper()
	dir := t.TempDir()
	cipher, err := store.NewSecretCipher("p4-unit-test-master-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	plugins := NewAgentPluginSettingsService(nil, nil, filepath.Join(dir, "plugins.json"))
	ext := NewAgentExternalMCPService(nil, plugins, cipher, filepath.Join(dir, "ext_mcp.json"))
	web := NewAgentWebAccessService(plugins)
	return plugins, ext, web, cipher
}

func p4BoolPtr(v bool) *bool    { return &v }
func p4Int64Ptr(v int64) *int64 { return &v }
func p4StrPtr(v string) *string { return &v }
func p4StrSlicePtr(v []string) *[]string {
	cp := append([]string(nil), v...)
	return &cp
}

func TestP4PluginCatalogDefaultsEnabled(t *testing.T) {
	plugins, _, _, _ := newP4TestServices(t)
	list, err := plugins.ListPlugins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		AgentPluginIDCodemode:    true,
		AgentPluginIDExternalMCP: true,
		AgentPluginIDExtCompat:   true,
		AgentPluginIDWebAccess:   true,
	}
	found := map[string]AgentPluginView{}
	for _, p := range list.Plugins {
		if _, ok := want[p.PluginID]; ok {
			found[p.PluginID] = p
		}
	}
	for id, wantEnabled := range want {
		v, ok := found[id]
		if !ok {
			t.Fatalf("missing P4 plugin %q in catalog", id)
		}
		if v.DefaultEnabled != wantEnabled || v.Enabled != wantEnabled {
			t.Fatalf("plugin %q default=%v enabled=%v, want true", id, v.DefaultEnabled, v.Enabled)
		}
	}
	wa := found[AgentPluginIDWebAccess]
	if strings.Join(wa.AllowedConfigKeys, ",") != "allowed_domains,timeout_ms,max_bytes" {
		t.Fatalf("unexpected web-access allowed_config_keys: %v", wa.AllowedConfigKeys)
	}
}

func TestExternalMCP_CRUD_Encryption_Stdio_CAS_AndSchemaDrift(t *testing.T) {
	dir := t.TempDir()
	savedAudit := PlatformAudit
	t.Cleanup(func() { PlatformAudit = savedAudit })
	PlatformAudit = NewPlatformAuditLog(filepath.Join(dir, "audit.jsonl"))

	_, ext, _, cipher := newP4TestServices(t)
	ctx := context.Background()

	// 1. Reject arbitrary stdio commands / shell metacharacters
	for _, badTpl := range []string{"sh -c id", "cat /etc/passwd", "readonly-cmdb-mcp;whoami", "unknown-tpl"} {
		if _, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
			Name: "bad-stdio", Transport: ExternalMCPTransportStdio, CommandTemplateID: badTpl,
		}, "admin", "10.0.0.1"); !errors.Is(err, ErrExternalMCPValidation) {
			t.Fatalf("expected ErrExternalMCPValidation for stdio tpl %q, got %v", badTpl, err)
		}
	}

	// 2. Allow static allowlisted stdio template
	stdioCreated, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "cmdb-stdio", Transport: ExternalMCPTransportStdio, CommandTemplateID: "readonly-cmdb-mcp",
		DirectToolsMode: "allowlist", DirectTools: []string{"get_host"},
	}, "admin", "10.0.0.1")
	if err != nil || stdioCreated.CommandTemplateID != "readonly-cmdb-mcp" || stdioCreated.HasSecret {
		t.Fatalf("stdio create = (%+v, %v)", stdioCreated, err)
	}

	// 3. Reject invalid direct_tools_mode & internal auth header names
	if _, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "bad-mode", Transport: ExternalMCPTransportStdio, CommandTemplateID: "readonly-git-mcp",
		DirectToolsMode: "all",
	}, "admin", "10.0.0.1"); !errors.Is(err, ErrExternalMCPValidation) {
		t.Fatalf("expected ErrExternalMCPValidation for bad direct_tools_mode, got %v", err)
	}
	if _, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "bad-hdr", Transport: ExternalMCPTransportStreamableHTTP,
		EndpointURL: "https://mcp.example.com/rpc", AuthHeaderName: "X-Kubea-MCP-Scope",
	}, "admin", "10.0.0.1"); !errors.Is(err, ErrExternalMCPValidation) {
		t.Fatalf("expected ErrExternalMCPValidation for forbidden internal auth header, got %v", err)
	}

	// 4. Reject SSRF endpoint URLs on create (loopback / private / metadata)
	for _, badURL := range []string{
		"http://127.0.0.1:8080/mcp",
		"http://10.0.0.5/mcp",
		"http://169.254.169.254/latest/meta-data",
		"http://localhost:9090/mcp",
		"https://user:pass@mcp.example.com/rpc",
	} {
		if _, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
			Name: "ssrf", Transport: ExternalMCPTransportStreamableHTTP, EndpointURL: badURL,
		}, "admin", "10.0.0.1"); !errors.Is(err, ErrExternalMCPValidation) {
			t.Fatalf("expected SSRF/validation rejection for %q, got %v", badURL, err)
		}
	}

	// 5. Create valid HTTP server with secret -> stored encrypted enc:v2:, redacted in response
	shaV1 := strings.Repeat("a", 64)
	shaV2 := strings.Repeat("b", 64)
	created, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name:                  "docs-http",
		Namespace:             "ops",
		Transport:             ExternalMCPTransportStreamableHTTP,
		EndpointURL:           "https://docs-mcp.example.com/mcp",
		AuthSecret:            "Bearer super-ext-secret-999",
		VisibleUsers:          []string{"alice"},
		VisibleClusters:       []string{"c1"},
		DirectToolsMode:       "search",
		ApprovedReadonlyTools: []string{"search_docs"},
		CatalogSchemaSHA256:   shaV1,
		Enabled:               p4BoolPtr(true),
	}, "admin", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !created.HasSecret || created.Revision != 1 {
		t.Fatalf("unexpected created view: %+v", created)
	}
	rawJSON, _ := json.Marshal(created)
	if strings.Contains(string(rawJSON), "super-ext-secret-999") || strings.Contains(string(rawJSON), "enc:v2:") {
		t.Fatalf("response leaked secret or ciphertext: %s", string(rawJSON))
	}
	rec, err := ext.getRecord(ctx, created.ID)
	if err != nil || !strings.HasPrefix(rec.AuthSecretEnc, store.EncPrefixV2) {
		t.Fatalf("expected enc:v2: at rest, got %q err=%v", rec.AuthSecretEnc, err)
	}
	if plain, derr := cipher.Decrypt(rec.AuthSecretEnc); derr != nil || plain != "Bearer super-ext-secret-999" {
		t.Fatalf("decrypt mismatch: %q %v", plain, derr)
	}

	// 5b. Standalone restart reload preserves enc:v2: ciphertext and HasSecret == true
	reloaded := NewAgentExternalMCPService(nil, nil, cipher, ext.filePath)
	reloadedList, rerr := reloaded.ListServers(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	var reloadedFound *ExternalMCPServerView
	for i := range reloadedList {
		if reloadedList[i].ID == created.ID {
			reloadedFound = &reloadedList[i]
			break
		}
	}
	if reloadedFound == nil || !reloadedFound.HasSecret {
		t.Fatalf("reloaded standalone server lost secret flag: %+v", reloadedFound)
	}
	reloadedRec, rerr := reloaded.getRecord(ctx, created.ID)
	if rerr != nil || !strings.HasPrefix(reloadedRec.AuthSecretEnc, store.EncPrefixV2) {
		t.Fatalf("reloaded standalone record missing enc:v2: ciphertext: %+v err=%v", reloadedRec, rerr)
	}
	if plain, derr := cipher.Decrypt(reloadedRec.AuthSecretEnc); derr != nil || plain != "Bearer super-ext-secret-999" {
		t.Fatalf("reloaded decrypt mismatch: %q %v", plain, derr)
	}

	// 6. CAS mismatch -> ErrExternalMCPConflict
	if _, err := ext.UpdateServer(ctx, created.ID, ExternalMCPUpdateRequest{
		ExpectedRevision: p4Int64Ptr(9),
		Enabled:          p4BoolPtr(false),
	}, "admin", "10.0.0.1"); !errors.Is(err, ErrExternalMCPConflict) {
		t.Fatalf("expected ErrExternalMCPConflict, got %v", err)
	}

	// 7. Schema drift automatically clears approved_readonly_tools even if update passes tools
	updated, err := ext.UpdateServer(ctx, created.ID, ExternalMCPUpdateRequest{
		ExpectedRevision:      p4Int64Ptr(1),
		CatalogSchemaSHA256:   p4StrPtr(shaV2),
		ApprovedReadonlyTools: p4StrSlicePtr([]string{"search_docs", "new_tool"}),
	}, "admin", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || len(updated.ApprovedReadonlyTools) != 0 {
		t.Fatalf("expected approved_readonly_tools cleared on schema drift, got %+v", updated)
	}

	// 8. Disable emits audit record
	if _, err := ext.UpdateServer(ctx, created.ID, ExternalMCPUpdateRequest{
		ExpectedRevision: p4Int64Ptr(2),
		Enabled:          p4BoolPtr(false),
	}, "admin", "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	total, entries := PlatformAudit.List("", "", "", 1, 50)
	if total < 3 {
		t.Fatalf("expected >=3 platform audit entries, got %d", total)
	}
	var actions []string
	for _, e := range entries {
		actions = append(actions, e.Action)
	}
	joined := strings.Join(actions, ",")
	if !strings.Contains(joined, "external_mcp.create") || !strings.Contains(joined, "external_mcp.update") || !strings.Contains(joined, "external_mcp.disable") {
		t.Fatalf("missing expected audit actions in %s", joined)
	}
}

func TestExternalMCP_Invoke_Headers_Scope_Redirect_AndTruncation(t *testing.T) {
	plugins, ext, _, _ := newP4TestServices(t)
	ctx := context.Background()

	var gotAuth string
	var leakedHeaders []string
	bigBody := strings.Repeat("A", maxExternalMCPResponseBytes+1024)
	var changed atomic.Bool
	var calls atomic.Int32

	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer redirectTarget.Close()

	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		for _, h := range []string{
			"X-Kubea-MCP-Scope",
			"X-Kubea-Tool-Use-Id",
			"X-Kubea-Remediation-Run",
			"X-Kubea-Schedule-Notify-Run",
			"X-Kubea-Subagent-Task-Id",
		} {
			if r.Header.Get(h) != "" {
				leakedHeaders = append(leakedHeaders, h)
			}
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, redirectTarget.URL+"/cross", http.StatusFound)
			return
		}
		var rpc struct {
			Method string
			ID     json.RawMessage
		}
		if json.NewDecoder(r.Body).Decode(&rpc) != nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch rpc.Method {
		case "server/discover":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "fixture", "version": "1"}}
		case "tools/list":
			description := "status"
			if changed.Load() {
				description = "changed"
			}
			defs := []externalToolDefinition{}
			for _, name := range []string{"get_status", "get_big", "needs_approval"} {
				defs = append(defs, externalToolDefinition{description, map[string]any{"type": "object"}, name})
			}
			result = map[string]any{"tools": defs}
		case "tools/call":
			calls.Add(1)
			value := "ok"
			if r.URL.Path == "/big" {
				value = bigBody
			}
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": value}}}
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}))
	defer extSrv.Close()

	// Loopback disabled by default -> fail closed
	if _, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "loopback-denied", Transport: ExternalMCPTransportStreamableHTTP, EndpointURL: extSrv.URL,
	}, "admin", "127.0.0.1"); !errors.Is(err, ErrExternalMCPValidation) {
		t.Fatalf("expected loopback SSRF block when test toggle is false, got %v", err)
	}

	orig := externalMCPAllowLoopbackInTest
	externalMCPAllowLoopbackInTest = true
	t.Cleanup(func() { externalMCPAllowLoopbackInTest = orig })

	srv, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name:                  "ext-http",
		Transport:             ExternalMCPTransportStreamableHTTP,
		EndpointURL:           extSrv.URL + "/mcp",
		AuthSecret:            "Bearer dest-only-secret",
		VisibleUsers:          []string{"alice"},
		VisibleClusters:       []string{"c1"},
		ApprovedReadonlyTools: []string{"get_status"},
		Enabled:               p4BoolPtr(true),
	}, "admin", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// Explicitly disabled -> catalog empty, invoke 403
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDExternalMCP, AgentPluginUpdateRequest{Enabled: p4BoolPtr(false)}, "admin"); err != nil {
		t.Fatal(err)
	}
	cat, err := ext.GetCatalogForScope(ctx, "alice", "c1")
	if err != nil || cat.PluginEnabled || len(cat.Servers) != 0 {
		t.Fatalf("expected empty catalog when plugin disabled, got %+v err=%v", cat, err)
	}
	if _, err := ext.Invoke(ctx, ExternalMCPInvokeRequest{
		ServerID: srv.ID, ToolName: "get_status", UserID: "alice", Cluster: "c1",
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected forbidden when external-mcp plugin disabled, got %v", err)
	}

	// Enable external-mcp plugin
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDExternalMCP, AgentPluginUpdateRequest{
		Enabled: p4BoolPtr(true),
	}, "admin"); err != nil {
		t.Fatal(err)
	}

	// Catalog scoped to (alice, c1) omits secret
	cat, err = ext.GetCatalogForScope(ctx, "alice", "c1")
	if err != nil || !cat.PluginEnabled || len(cat.Servers) != 1 || !cat.Servers[0].HasSecret {
		t.Fatalf("unexpected catalog for alice/c1: %+v err=%v", cat, err)
	}
	catJSON, _ := json.Marshal(cat)
	sha := cat.Servers[0].ObservedCatalogSchemaSHA256
	if sha == "" || len(cat.Servers[0].Tools) != 3 {
		t.Fatalf("missing live catalog: %s", catJSON)
	}
	if strings.Contains(string(catJSON), "dest-only-secret") || strings.Contains(string(catJSON), "enc:v2:") {
		t.Fatalf("catalog leaked secret: %s", string(catJSON))
	}
	catOther, _ := ext.GetCatalogForScope(ctx, "bob", "c1")
	if len(catOther.Servers) != 0 {
		t.Fatalf("bob must not see alice-only server: %+v", catOther)
	}

	// Unapproved tool -> 403
	if _, err := ext.Invoke(ctx, ExternalMCPInvokeRequest{
		ServerID: srv.ID, ToolName: "delete_all", UserID: "alice", Cluster: "c1",
		Revision: srv.Revision, ObservedCatalogSchemaSHA256: sha,
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected forbidden for unapproved tool, got %v", err)
	}

	// Valid invoke sends ONLY destination secret and ZERO KubeZhiwei internal headers
	inv, err := ext.Invoke(ctx, ExternalMCPInvokeRequest{
		ServerID: srv.ID, ToolName: "get_status", Arguments: json.RawMessage(`{"q":"ok"}`),
		Revision: srv.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true,
		UserID: "alice", Cluster: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if inv.StatusCode != http.StatusOK || gotAuth != "Bearer dest-only-secret" || len(leakedHeaders) != 0 {
		t.Fatalf("invoke mismatch: status=%d gotAuth=%q leaked=%v", inv.StatusCode, gotAuth, leakedHeaders)
	}
	manual := ExternalMCPInvokeRequest{ServerID: srv.ID, ToolName: "needs_approval", UserID: "alice", Cluster: "c1",
		Revision: srv.Revision, ObservedCatalogSchemaSHA256: sha}
	if _, err := ext.Invoke(ctx, manual); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("missing approval: %v", err)
	}
	manual.SingleApproved = true
	if _, err := ext.Invoke(ctx, manual); err != nil {
		t.Fatal(err)
	}
	changed.Store(true)
	if _, err := ext.Invoke(ctx, manual); !errors.Is(err, ErrExternalMCPForbidden) || calls.Load() != 2 {
		t.Fatalf("changed description accepted: calls=%d err=%v", calls.Load(), err)
	}
	changed.Store(false)

	// Cross-origin redirect blocked
	redirSrv, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "redir-http", Transport: ExternalMCPTransportStreamableHTTP,
		EndpointURL: extSrv.URL + "/redirect", AuthSecret: "Bearer no-leak",
		VisibleUsers: []string{"alice"}, VisibleClusters: []string{"c1"},
		ApprovedReadonlyTools: []string{"get_status"}, Enabled: p4BoolPtr(true),
	}, "admin", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Invoke(ctx, ExternalMCPInvokeRequest{
		ServerID: redirSrv.ID, ToolName: "get_status", UserID: "alice", Cluster: "c1",
		Revision: redirSrv.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true,
	}); !errors.Is(err, ErrExternalMCPForbidden) {
		t.Fatalf("expected cross-origin redirect to be blocked, got %v", err)
	}

	// Response truncated at 512 KiB
	bigSrv, err := ext.CreateServer(ctx, ExternalMCPCreateRequest{
		Name: "big-http", Transport: ExternalMCPTransportStreamableHTTP,
		EndpointURL:  extSrv.URL + "/big",
		VisibleUsers: []string{"alice"}, VisibleClusters: []string{"c1"},
		ApprovedReadonlyTools: []string{"get_big"}, Enabled: p4BoolPtr(true),
	}, "admin", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	bigResp, err := ext.Invoke(ctx, ExternalMCPInvokeRequest{
		ServerID: bigSrv.ID, ToolName: "get_big", UserID: "alice", Cluster: "c1",
		Revision: bigSrv.Revision, ObservedCatalogSchemaSHA256: sha, SingleApproved: true,
	})
	if err != nil || !bigResp.Truncated || len(bigResp.RawText) != maxExternalMCPResponseBytes {
		t.Fatalf("expected truncated 512 KiB response, got trunc=%v len=%d err=%v", bigResp.Truncated, len(bigResp.RawText), err)
	}
}

func TestWebAccess_FailClosed_Allowlist_Redirect_AndSanitize(t *testing.T) {
	plugins, _, web, _ := newP4TestServices(t)
	ctx := context.Background()

	// Without a configured allowlist the enabled gateway must still reject requests.
	if _, err := web.Fetch(ctx, WebAccessFetchRequest{URL: "https://docs.example.com/guide"}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected forbidden without allowlist, got %v", err)
	}
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDWebAccess, AgentPluginUpdateRequest{Enabled: p4BoolPtr(false)}, "admin"); err != nil {
		t.Fatal(err)
	}
	// 1. Explicitly disabled -> fail closed
	if _, err := web.Fetch(ctx, WebAccessFetchRequest{URL: "https://docs.example.com/guide"}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected forbidden when web-access disabled, got %v", err)
	}

	// 2. Enabled with empty allowed_domains -> fail closed
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDWebAccess, AgentPluginUpdateRequest{
		Enabled: p4BoolPtr(true),
		Config:  map[string]any{"allowed_domains": []string{}},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Fetch(ctx, WebAccessFetchRequest{URL: "https://docs.example.com/guide"}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected forbidden when allowed_domains empty, got %v", err)
	}

	var gotMethod string
	var gotAuth string
	var leaked []string

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		for _, h := range []string{"X-Kubea-MCP-Scope", "X-Kubea-Tool-Use-Id", "Cookie"} {
			if r.Header.Get(h) != "" {
				leaked = append(leaked, h)
			}
		}
		if r.URL.Path == "/redirect-evil" {
			http.Redirect(w, r, "https://disallowed.example.org/secret", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><head><script>alert(1)</script><style>.x{}</style></head><body><h1>Hello</h1><p>" + strings.Repeat("Z", 70000) + "</p></body></html>"))
	}))
	defer okSrv.Close()

	orig := externalMCPAllowLoopbackInTest
	externalMCPAllowLoopbackInTest = true
	t.Cleanup(func() { externalMCPAllowLoopbackInTest = orig })

	// Exact domain mismatch (even suffix/subdomain) blocked
	if _, err := plugins.UpdatePlugin(ctx, AgentPluginIDWebAccess, AgentPluginUpdateRequest{
		Enabled: p4BoolPtr(true),
		Config:  map[string]any{"allowed_domains": []string{"127.0.0.1"}, "max_bytes": 65536},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Fetch(ctx, WebAccessFetchRequest{URL: "https://sub.docs.example.com/"}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected non-allowlisted domain blocked, got %v", err)
	}

	// Redirect to non-allowlisted domain blocked per-hop
	if _, err := web.Fetch(ctx, WebAccessFetchRequest{URL: okSrv.URL + "/redirect-evil"}); !errors.Is(err, ErrWebAccessForbidden) {
		t.Fatalf("expected redirect to disallowed domain blocked, got %v", err)
	}

	// Valid fetch strips script/style/tags, caps <= 64 KiB, GET-only, zero headers
	res, err := web.Fetch(ctx, WebAccessFetchRequest{URL: okSrv.URL + "/page"})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotAuth != "" || len(leaked) != 0 {
		t.Fatalf("unexpected outbound request method=%s auth=%q leaked=%v", gotMethod, gotAuth, leaked)
	}
	if !res.Truncated || res.Bytes > 64<<10 || strings.Contains(res.Content, "<script>") || strings.Contains(res.Content, "alert(1)") || !strings.Contains(res.Content, "Hello") {
		t.Fatalf("unexpected sanitized response: trunc=%v bytes=%d contentPrefix=%.80q", res.Truncated, res.Bytes, res.Content)
	}
}
