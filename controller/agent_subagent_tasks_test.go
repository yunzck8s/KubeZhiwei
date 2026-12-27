package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func setupSubagentTasksControllerTest(t *testing.T, sidecarURL, sidecarToken string) (*gin.Engine, *service.AgentService, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	savedAgent := service.Agent
	savedRT := service.GetHARuntime()
	savedTurns := service.Turns
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedRT)
		service.Turns = savedTurns
	})
	service.SetHARuntime(nil)
	service.InitAgentService(&config.AgentConfig{
		Enabled:       true,
		SidecarURL:    sidecarURL,
		SidecarToken:  sidecarToken,
		SessionsFile:  filepath.Join(dir, "sessions.json"),
		ProvidersFile: filepath.Join(dir, "providers.json"),
		AuditFile:     filepath.Join(dir, "audit.jsonl"),
	})

	r := gin.New()
	registerAgentSubagentTaskRoutes(r)
	r.POST("/api/agent/chat/steer", Agent.SteerChat)
	return r, service.Agent, dir
}

func makeAgentChatPrincipal(id, username string) *store.Principal {
	return makePlatformPrincipal(id, username, nil, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}, AllNamespaces: true},
	})
}

func TestSubagentTasksAndReviewsControllerAuthAndOwnership(t *testing.T) {
	const scTok = "sidecar-secret-p2"
	r, svc, _ := setupSubagentTasksControllerTest(t, "http://127.0.0.1:19192", scTok)
	sess := svc.Sessions.CreateWithOwner("u-alice", "", "", "", "", "", "")
	sha := service.EvidenceReviewSHA256Hex("ok conclusion")

	// 1. Internal endpoints fail closed without / with wrong SIDECAR_TOKEN
	for _, tc := range []struct{ path, body string }{
		{"/api/agent/internal/subagent-tasks", `{"task_id":"t-1","session_id":"` + sess.ID + `","turn_id":"turn-1","subagent_type":"k8s-inspector","status":"running"}`},
		{"/api/agent/internal/evidence-reviews", `{"session_id":"` + sess.ID + `","turn_id":"turn-1","target_kind":"report","content_sha256":"` + sha + `","verdict":"pass"}`},
	} {
		wNoTok := httptest.NewRecorder()
		r.ServeHTTP(wNoTok, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if wNoTok.Code != http.StatusUnauthorized {
			t.Fatalf("%s missing token status=%d, want 401", tc.path, wNoTok.Code)
		}
		reqBad := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		reqBad.Header.Set("Authorization", "Bearer wrong-token")
		wBad := httptest.NewRecorder()
		r.ServeHTTP(wBad, reqBad)
		if wBad.Code != http.StatusUnauthorized {
			t.Fatalf("%s bad token status=%d, want 401", tc.path, wBad.Code)
		}
		reqOK := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		reqOK.Header.Set("Authorization", "Bearer "+scTok)
		reqOK.Header.Set("Content-Type", "application/json")
		wOK := httptest.NewRecorder()
		r.ServeHTTP(wOK, reqOK)
		if wOK.Code != http.StatusOK {
			t.Fatalf("%s valid token status=%d body=%s", tc.path, wOK.Code, wOK.Body.String())
		}
	}

	// 2. Cross-user isolation on GET /api/agent/sessions/:id/{tasks,reviews}
	alice := makeAgentChatPrincipal("u-alice", "alice")
	bob := makeAgentChatPrincipal("u-bob", "bob")
	serveAs := func(p *store.Principal, method, path, body string) *httptest.ResponseRecorder {
		g := gin.New()
		g.Use(func(c *gin.Context) {
			middle.SetPrincipal(c, p)
			c.Next()
		})
		registerAgentSubagentTaskRoutes(g)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	for _, path := range []string{
		"/api/agent/sessions/" + sess.ID + "/tasks",
		"/api/agent/sessions/" + sess.ID + "/reviews",
	} {
		wBob := serveAs(bob, http.MethodGet, path, "")
		if wBob.Code != http.StatusForbidden && wBob.Code != http.StatusNotFound {
			t.Fatalf("bob reading alice %s got %d, want 403/404", path, wBob.Code)
		}
		wAlice := serveAs(alice, http.MethodGet, path, "")
		if wAlice.Code != http.StatusOK {
			t.Fatalf("alice reading own %s got %d body=%s", path, wAlice.Code, wAlice.Body.String())
		}
		var env struct {
			Data struct {
				Items []map[string]any `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(wAlice.Body.Bytes(), &env); err != nil || len(env.Data.Items) != 1 {
			t.Fatalf("expected 1 item from %s, got %s (err=%v)", path, wAlice.Body.String(), err)
		}
	}
}

func TestChatSteerPropagatesTargetTaskNotActive409(t *testing.T) {
	doneCh := make(chan struct{})
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:s-steer\"}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-doneCh:
			}
		case strings.HasSuffix(r.URL.Path, "/steer"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"task_not_active","msg":"task completed"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(sidecar.Close)
	t.Cleanup(func() { close(doneCh) })

	_, svc, _ := setupSubagentTasksControllerTest(t, sidecar.URL, "sc-tok")
	prov, err := svc.Providers.Create(service.AgentProvider{
		Name: "P", Template: service.AgentTemplateDeepseek, APIKey: "sk-test",
		BaseURL: sidecar.URL, AuthStyle: service.AgentAuthAPIKey, Enabled: true,
		OwnerScope: service.AgentProviderOwnerScopePlatform, ShareMode: service.AgentProviderShareModeAllUsers,
		Models: []service.AgentModel{{ID: "deepseek-v4-pro", Label: "DS", ContextWindow: 128000, EffortLevels: []string{service.AgentEffortHigh}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := svc.Sessions.CreateWithOwner("u-alice", "", "", "", "", "", "")
	turn, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "running",
		OwnerUserID: "u-alice",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, "running")
	if err != nil {
		t.Fatal(err)
	}
	tid := turn.TurnID()
	t.Cleanup(func() { _ = service.Turns.StopTurn(sess.ID, tid) })

	g := gin.New()
	g.Use(func(c *gin.Context) {
		middle.SetPrincipal(c, makeAgentChatPrincipal("u-alice", "alice"))
		c.Next()
	})
	g.POST("/api/agent/chat/steer", Agent.SteerChat)

	req := httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(
		`{"session_id":"`+sess.ID+`","turn_id":"`+tid+`","target_task_id":"task-done","message":"check logs","mode":"steer"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"error":"task_not_active"`) {
		t.Fatalf("expected HTTP 409 task_not_active, got %d body=%s", w.Code, w.Body.String())
	}
}
