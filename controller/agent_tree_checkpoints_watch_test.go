package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func setupP3ControllerTest(t *testing.T) (*gin.Engine, *store.Principal, *store.Principal, *service.AgentSession, *service.AgentSession) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	t.Cleanup(func() { service.Agent = savedAgent })

	service.InitAgentService(&config.AgentConfig{
		Enabled:      true,
		SidecarToken: "test-sidecar-secret",
		SessionsFile: t.TempDir() + "/sessions.json",
		ProvidersFile: t.TempDir() + "/providers.json",
		SidecarSettingsFile: t.TempDir() + "/sidecar.json",
		SkillsStateFile: t.TempDir() + "/skills.json",
		AuditFile: t.TempDir() + "/audit.jsonl",
	})

	alice := makeAgentChatPrincipal("u-alice", "alice")
	bob := makeAgentChatPrincipal("u-bob", "bob")

	piSess := service.Agent.Sessions.CreateWithMeta("u-alice", "pi session", "", "c1", "default", "", "", "", "", "")
	_ = service.Agent.Sessions.TouchAfterTurn(piSess.ID, "pi:ctrl-1", "", "", "", "", 0, 0, 0)
	piSess = service.Agent.Sessions.Get(piSess.ID)
	_ = service.Agent.AppendSessionEntries(context.Background(), piSess.SdkSessionID, "u-alice", []store.AgentSessionEntry{
		{EntryID: "e1", ParentID: "", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","text":"hello"}`)},
		{EntryID: "e2", ParentID: "e1", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","text":"world"}`)},
	})

	legacySess := service.Agent.Sessions.CreateWithMeta("u-alice", "legacy", "", "c1", "default", "", "", "", "", "")
	_ = service.Agent.Sessions.TouchAfterTurn(legacySess.ID, "legacy-123", "", "", "", "", 0, 0, 0)
	legacySess = service.Agent.Sessions.Get(legacySess.ID)

	r := gin.New()
	r.Use(func(c *gin.Context) {
		switch c.GetHeader("X-Test-User") {
		case "alice":
			middle.SetPrincipal(c, alice)
		case "bob":
			middle.SetPrincipal(c, bob)
		}
		c.Next()
	})
	Router.InitApiRouter(r)
	return r, alice, bob, piSess, legacySess
}

func doP3Req(r *gin.Engine, user, method, path, body, authHeader string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAgentTreeCheckpointsWatchControllers(t *testing.T) {
	r, _, _, piSess, legacySess := setupP3ControllerTest(t)

	// Tree: GET works for owner, 403 for bob, 409 for legacy Claude session
	if w := doP3Req(r, "alice", http.MethodGet, "/api/agent/sessions/"+piSess.ID+"/tree", "", ""); w.Code != http.StatusOK {
		t.Fatalf("GET tree alice = %d %s", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "bob", http.MethodGet, "/api/agent/sessions/"+piSess.ID+"/tree", "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("GET tree bob = %d, want 403", w.Code)
	}
	if w := doP3Req(r, "alice", http.MethodGet, "/api/agent/sessions/"+legacySess.ID+"/tree", "", ""); w.Code != http.StatusConflict {
		t.Fatalf("GET tree legacy = %d %s, want 409", w.Code, w.Body.String())
	}

	// Branch: fork succeeds, switch fails with 409 switch_requires_pg in standalone
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/branch", `{"mode":"fork","entry_id":"e1"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("POST branch fork = %d %s", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/branch", `{"mode":"switch","entry_id":"e1","revision":1}`, ""); w.Code != http.StatusConflict {
		t.Fatalf("POST branch switch standalone = %d %s, want 409", w.Code, w.Body.String())
	}

	// Internal checkpoint auth: 401 without token, 403 without X-Kubea-MCP-Scope, 200 with valid SIDECAR_TOKEN + scope
	if w := doP3Req(r, "", http.MethodPost, "/api/agent/internal/checkpoints", `{"session_id":"`+piSess.ID+`","owner_user_id":"u-alice","total_bytes":12}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("internal checkpoint without token = %d, want 401", w.Code)
	}
	if w := doP3Req(r, "", http.MethodPost, "/api/agent/internal/checkpoints", `{"session_id":"`+piSess.ID+`","owner_user_id":"u-alice","total_bytes":12}`, "Bearer test-sidecar-secret"); w.Code != http.StatusForbidden {
		t.Fatalf("internal checkpoint without X-Kubea-MCP-Scope = %d, want 403", w.Code)
	}
	aliceScopeTok, err := service.SignAgentMCPScopeToken("test-sidecar-secret", &service.AgentExecutionScope{
		UserID:        "u-alice",
		Actor:         "alice",
		SessionID:     piSess.ID,
		TurnID:        "turn-ck-1",
		TargetCluster: "c1",
		ScopeVersion:  service.AgentScopeVersionV2,
		AuthMode:      service.AgentAuthModeInteractive,
	})
	if err != nil {
		t.Fatal(err)
	}
	ckReq := httptest.NewRequest(http.MethodPost, "/api/agent/internal/checkpoints", bytes.NewBufferString(`{"session_id":"`+piSess.ID+`","owner_user_id":"spoofed-bob","source_tool":"write","total_bytes":12}`))
	ckReq.Header.Set("Content-Type", "application/json")
	ckReq.Header.Set("Authorization", "Bearer test-sidecar-secret")
	ckReq.Header.Set("X-Kubea-MCP-Scope", aliceScopeTok)
	wCk := httptest.NewRecorder()
	r.ServeHTTP(wCk, ckReq)
	if wCk.Code != http.StatusOK {
		t.Fatalf("internal checkpoint with token + scope = %d %s", wCk.Code, wCk.Body.String())
	}
	var ckParsed struct {
		Data struct {
			Checkpoint struct {
				CheckpointID string `json:"checkpoint_id"`
			} `json:"checkpoint"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wCk.Body.Bytes(), &ckParsed)
	cid := ckParsed.Data.Checkpoint.CheckpointID
	if cid == "" {
		t.Fatalf("missing checkpoint_id in response: %s", wCk.Body.String())
	}

	// List, restore validation (confirm_required), restore ok
	if w := doP3Req(r, "alice", http.MethodGet, "/api/agent/sessions/"+piSess.ID+"/checkpoints", "", ""); w.Code != http.StatusOK {
		t.Fatalf("GET checkpoints = %d %s", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/checkpoints/"+cid+"/restore", `{"confirm":false,"expected_hashes":{"a":"b"}}`, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("restore without confirm = %d %s, want 400", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/checkpoints/"+cid+"/restore", `{"confirm":true,"expected_hashes":{"a":"b"}}`, ""); w.Code != http.StatusOK {
		t.Fatalf("restore with confirm = %d %s", w.Code, w.Body.String())
	}

	// Watches: create, list, bob forbidden, idempotent cancel
	wCreate := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/watches", `{"prompt":"check nginx 5xx"}`, "")
	if wCreate.Code != http.StatusOK {
		t.Fatalf("create watch = %d %s", wCreate.Code, wCreate.Body.String())
	}
	var wParsed struct {
		Data struct {
			WatchID string `json:"watch_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wCreate.Body.Bytes(), &wParsed)
	wid := wParsed.Data.WatchID
	if wid == "" {
		t.Fatalf("missing watch_id in response: %s", wCreate.Body.String())
	}
	if w := doP3Req(r, "alice", http.MethodGet, "/api/agent/sessions/"+piSess.ID+"/watches", "", ""); w.Code != http.StatusOK {
		t.Fatalf("list watches = %d %s", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "bob", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/watches/"+wid+"/cancel", `{}`, ""); w.Code != http.StatusForbidden {
		t.Fatalf("bob cancel watch = %d, want 403", w.Code)
	}
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/watches/"+wid+"/cancel", `{}`, ""); w.Code != http.StatusOK {
		t.Fatalf("alice cancel watch #1 = %d %s", w.Code, w.Body.String())
	}
	if w := doP3Req(r, "alice", http.MethodPost, "/api/agent/sessions/"+piSess.ID+"/watches/"+wid+"/cancel", `{}`, ""); w.Code != http.StatusOK {
		t.Fatalf("alice cancel watch #2 = %d %s", w.Code, w.Body.String())
	}
}
