package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func setupSteerControllerTest(t *testing.T, sidecarURL, sidecarToken string) (*gin.Engine, *service.AgentService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldAdmin := config.AdminToken
	oldRT := service.GetHARuntime()
	oldAgent := service.Agent
	oldTurns := service.Turns
	config.AdminToken = "test-admin-token"
	service.SetHARuntime(nil)
	t.Cleanup(func() {
		config.AdminToken = oldAdmin
		service.SetHARuntime(oldRT)
		if service.Turns != nil && service.Turns != oldTurns {
			service.Turns.Close()
		}
		if service.Agent != nil && service.Agent != oldAgent {
			service.Agent.Close()
		}
		service.Agent = oldAgent
		service.Turns = oldTurns
	})

	dir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          sidecarURL,
		SidecarToken:        sidecarToken,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SkillsStateFile:     filepath.Join(dir, "skills_state.json"),
		SkillsDir:           filepath.Join(dir, "skills"),
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)
	return r, service.Agent
}

func TestInternalSessionEntries_FailClosedAuthAndRoundTrip(t *testing.T) {
	// 1. SIDECAR_TOKEN unset -> non-loopback without token MUST return 401
	rUnset, _ := setupSteerControllerTest(t, "http://127.0.0.1:19192", "")
	sid := "pi:550e8400-e29b-41d4-a716-446655440000"

	req := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/"+sid+"/entries?user_id=u-1", nil)
	req.RemoteAddr = "10.244.0.99:43210"
	w := httptest.NewRecorder()
	rUnset.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token from non-loopback (unset sidecar token), got %d body=%s", w.Code, w.Body.String())
	}

	// 2. SIDECAR_TOKEN set -> wrong/missing token returns 401 even from loopback
	rSet, _ := setupSteerControllerTest(t, "http://127.0.0.1:19192", "super-secret-sidecar-tok")

	reqNoTok := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/"+sid+"/entries?user_id=u-1", nil)
	reqNoTok.RemoteAddr = "127.0.0.1:50000"
	wNoTok := httptest.NewRecorder()
	rSet.ServeHTTP(wNoTok, reqNoTok)
	if wNoTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with missing bearer when SIDECAR_TOKEN set, got %d", wNoTok.Code)
	}

	reqBadTok := httptest.NewRequest(http.MethodPost, "/api/agent/internal/sessions/"+sid+"/entries", strings.NewReader(`{"user_id":"u-1","entries":[]}`))
	reqBadTok.Header.Set("Authorization", "Bearer wrong")
	reqBadTok.Header.Set("Content-Type", "application/json")
	wBadTok := httptest.NewRecorder()
	rSet.ServeHTTP(wBadTok, reqBadTok)
	if wBadTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong bearer, got %d", wBadTok.Code)
	}

	// 3. Invalid sdkSessionID rejected with 400
	reqBadID := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/..bad..id/entries?user_id=u-1", nil)
	reqBadID.Header.Set("Authorization", "Bearer super-secret-sidecar-tok")
	wBadID := httptest.NewRecorder()
	rSet.ServeHTTP(wBadID, reqBadID)
	if wBadID.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid sdkSessionID, got %d body=%s", wBadID.Code, wBadID.Body.String())
	}

	// 4. Valid POST -> GET round-trip + user_id isolation (403)
	postBody := `{"user_id":"u-alice","entries":[{"entry_id":"e1","seq":1,"entry_type":"message","payload":{"role":"user","text":"hello"}}]}`
	reqPost := httptest.NewRequest(http.MethodPost, "/api/agent/internal/sessions/"+sid+"/entries", strings.NewReader(postBody))
	reqPost.Header.Set("Authorization", "Bearer super-secret-sidecar-tok")
	reqPost.Header.Set("Content-Type", "application/json")
	wPost := httptest.NewRecorder()
	rSet.ServeHTTP(wPost, reqPost)
	if wPost.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST entries, got %d body=%s", wPost.Code, wPost.Body.String())
	}

	reqGet := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/"+sid+"/entries?user_id=u-alice", nil)
	reqGet.Header.Set("Authorization", "Bearer super-secret-sidecar-tok")
	wGet := httptest.NewRecorder()
	rSet.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET entries, got %d body=%s", wGet.Code, wGet.Body.String())
	}
	var resp struct {
		Data struct {
			Entries []struct {
				EntryID string `json:"entry_id"`
				Seq     int    `json:"seq"`
			} `json:"entries"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal GET entries failed: %v", err)
	}
	if len(resp.Data.Entries) != 1 || resp.Data.Entries[0].EntryID != "e1" || resp.Data.Entries[0].Seq != 1 {
		t.Fatalf("unexpected GET entries response: %s", wGet.Body.String())
	}

	// Wrong user_id -> 403
	reqOther := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/"+sid+"/entries?user_id=u-bob", nil)
	reqOther.Header.Set("Authorization", "Bearer super-secret-sidecar-tok")
	wOther := httptest.NewRecorder()
	rSet.ServeHTTP(wOther, reqOther)
	if wOther.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched user_id, got %d body=%s", wOther.Code, wOther.Body.String())
	}

	// 5. Payload > 4 MiB rejected with 413
	oversize := bytes.Repeat([]byte("a"), (4<<20)+128)
	reqBig := httptest.NewRequest(http.MethodPost, "/api/agent/internal/sessions/"+sid+"/entries", bytes.NewReader(oversize))
	reqBig.Header.Set("Authorization", "Bearer super-secret-sidecar-tok")
	reqBig.Header.Set("Content-Type", "application/json")
	wBig := httptest.NewRecorder()
	rSet.ServeHTTP(wBig, reqBig)
	if wBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >4MiB body, got %d body=%s", wBig.Code, wBig.Body.String())
	}
}

func TestChatSteer_AuthAnd409Passthrough(t *testing.T) {
	holdChat := make(chan struct{})
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/chat" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-holdChat
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"harness_unsupported"}`))
	}))
	// LIFO defers: close holdChat BEFORE sidecarSrv.Close() waits on active handlers
	closedHold := false
	closeHold := func() {
		if !closedHold {
			closedHold = true
			close(holdChat)
		}
	}
	defer sidecarSrv.Close()
	defer closeHold()

	r, svc := setupSteerControllerTest(t, sidecarSrv.URL, "sec-tok")
	prov, err := svc.Providers.Create(service.AgentProvider{Template: service.AgentTemplateDeepseek, APIKey: "sk-steer-ctrl"})
	if err != nil {
		t.Fatal(err)
	}
	sess := svc.Sessions.CreateWithOwner("legacy-admin", "Steer Session", "", prov.ID, "deepseek-v4-pro", "", "")

	// Unauthenticated -> 401
	wUnauth := httptest.NewRecorder()
	r.ServeHTTP(wUnauth, httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(`{"session_id":"`+sess.ID+`","message":"hi","mode":"steer"}`)))
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", wUnauth.Code)
	}

	// Readonly token -> 403
	reqRO := httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(`{"session_id":"`+sess.ID+`","message":"hi","mode":"steer"}`))
	reqRO.Header.Set("Authorization", "Bearer "+config.ReadonlyToken())
	reqRO.Header.Set("Content-Type", "application/json")
	wRO := httptest.NewRecorder()
	r.ServeHTTP(wRO, reqRO)
	if wRO.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for readonly token, got %d body=%s", wRO.Code, wRO.Body.String())
	}

	// Start an active turn so turn_id checks pass through to sidecar 409 harness_unsupported
	steerTurn, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "running",
		OwnerUserID: "legacy-admin",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, "running")
	if err != nil {
		t.Fatal(err)
	}
	steerTID := steerTurn.TurnID()

	// Missing turn_id -> 400 turn_id_required
	reqNoTurn := httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(`{"session_id":"`+sess.ID+`","message":"focus on logs","mode":"steer"}`))
	reqNoTurn.Header.Set("Authorization", "Bearer "+config.AdminToken)
	reqNoTurn.Header.Set("Content-Type", "application/json")
	wNoTurn := httptest.NewRecorder()
	r.ServeHTTP(wNoTurn, reqNoTurn)
	if wNoTurn.Code != http.StatusBadRequest || !strings.Contains(wNoTurn.Body.String(), "turn_id_required") {
		t.Fatalf("expected 400 turn_id_required for missing turn_id, got %d body=%s", wNoTurn.Code, wNoTurn.Body.String())
	}

	// Admin token hits sidecar -> 409 { error: "harness_unsupported" } passed through
	req409 := httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(`{"session_id":"`+sess.ID+`","turn_id":"`+steerTID+`","message":"focus on logs","mode":"steer"}`))
	req409.Header.Set("Authorization", "Bearer "+config.AdminToken)
	req409.Header.Set("Content-Type", "application/json")
	w409 := httptest.NewRecorder()
	r.ServeHTTP(w409, req409)
	if w409.Code != http.StatusConflict {
		t.Fatalf("expected 409 passthrough, got %d body=%s", w409.Code, w409.Body.String())
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w409.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("invalid 409 JSON: %v", err)
	}
	if errBody.Error != "harness_unsupported" {
		t.Fatalf("expected error=harness_unsupported, got %q body=%s", errBody.Error, w409.Body.String())
	}

	// Invalid mode -> 400
	reqBadMode := httptest.NewRequest(http.MethodPost, "/api/agent/chat/steer", strings.NewReader(`{"session_id":"`+sess.ID+`","turn_id":"`+steerTID+`","message":"hi","mode":"invalid"}`))
	reqBadMode.Header.Set("Authorization", "Bearer "+config.AdminToken)
	reqBadMode.Header.Set("Content-Type", "application/json")
	wBadMode := httptest.NewRecorder()
	r.ServeHTTP(wBadMode, reqBadMode)
	if wBadMode.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d body=%s", wBadMode.Code, wBadMode.Body.String())
	}
	closeHold()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !steerTurn.Done() {
		time.Sleep(10 * time.Millisecond)
	}
}

type failingSessionEntriesRepo struct{ err error }

func (f failingSessionEntriesRepo) ListEntries(_ context.Context, _, _ string) ([]store.AgentSessionEntry, error) {
	return nil, f.err
}

func (f failingSessionEntriesRepo) AppendEntries(_ context.Context, _, _ string, _ []store.AgentSessionEntry) error {
	return f.err
}

func TestInternalSessionEntries_HidesInternal500Details(t *testing.T) {
	r, svc := setupSteerControllerTest(t, "http://127.0.0.1:19192", "sec-tok")
	secretErr := "pq: password authentication failed for host 10.0.0.9"
	svc.SessionEntries = failingSessionEntriesRepo{err: errors.New(secretErr)}
	sid := "pi:550e8400-e29b-41d4-a716-446655440000"

	// GET 500
	reqGet := httptest.NewRequest(http.MethodGet, "/api/agent/internal/sessions/"+sid+"/entries?user_id=u-1", nil)
	reqGet.Header.Set("Authorization", "Bearer sec-tok")
	wGet := httptest.NewRecorder()
	r.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on GET failure, got %d body=%s", wGet.Code, wGet.Body.String())
	}
	if strings.Contains(wGet.Body.String(), secretErr) || !strings.Contains(wGet.Body.String(), "读取会话条目失败") {
		t.Fatalf("GET 500 leaked internal error or missed generic msg: %s", wGet.Body.String())
	}

	// POST 500
	reqPost := httptest.NewRequest(http.MethodPost, "/api/agent/internal/sessions/"+sid+"/entries", strings.NewReader(`{"user_id":"u-1","entries":[]}`))
	reqPost.Header.Set("Authorization", "Bearer sec-tok")
	reqPost.Header.Set("Content-Type", "application/json")
	wPost := httptest.NewRecorder()
	r.ServeHTTP(wPost, reqPost)
	if wPost.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on POST failure, got %d body=%s", wPost.Code, wPost.Body.String())
	}
	if strings.Contains(wPost.Body.String(), secretErr) || !strings.Contains(wPost.Body.String(), "写入会话条目失败") {
		t.Fatalf("POST 500 leaked internal error or missed generic msg: %s", wPost.Body.String())
	}
}
