package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

func TestLegacyReadonlySession_RESTReturns409JSONNotSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var gotConfirmBody map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm") {
			_ = json.NewDecoder(r.Body).Decode(&gotConfirmBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()

	r, _ := setupTurnRouter(t, sidecar.URL)
	r.POST("/api/agent/chat/confirm", Agent.ConfirmTool)
	r.POST("/api/agent/chat/steer", Agent.SteerChat)

	legacySess := service.Agent.Sessions.Create("Legacy", "", "p1", "m1", "", "")
	if err := service.Agent.Sessions.TouchAfterTurn(legacySess.ID, "550e8400-e29b-41d4-a716-446655440000", "p1", "P1", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path string
		body string
	}{
		{"/api/agent/chat/stop", `{"session_id":"` + legacySess.ID + `"}`},
		{"/api/agent/chat/confirm", `{"session_id":"` + legacySess.ID + `","tool_use_id":"tu-1","decision":"allow"}`},
		{"/api/agent/chat/steer", `{"session_id":"` + legacySess.ID + `","message":"hi","mode":"steer"}`},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusConflict {
			t.Fatalf("%s on legacy UUID: expected 409 JSON, got %d body=%s", tc.path, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("%s on legacy UUID: expected JSON content-type, got %q", tc.path, ct)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp["error"] != service.ErrCodeLegacySessionReadonly {
			t.Fatalf("%s expected error=%s, got %s (err=%v)", tc.path, service.ErrCodeLegacySessionReadonly, w.Body.String(), err)
		}
	}

	// Verify ConfirmTool forwards explicit turn_id to Sidecar /session/:id/confirm (with active turn + pending tool)
	// and rejects stale turn_id with 409 turn_mismatch
	turnStop := make(chan struct{})
	confirmSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:turn-id-check-2\"}\n\n"))
			_, _ = w.Write([]byte("event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu-1\",\"name\":\"Bash\"}\n\n"))
			fl.Flush()
			<-turnStop
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm"):
			_ = json.NewDecoder(r.Body).Decode(&gotConfirmBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer confirmSidecar.Close()
	defer close(turnStop)
	r3, provID3 := setupTurnRouter(t, confirmSidecar.URL)
	r3.POST("/api/agent/chat/confirm", Agent.ConfirmTool)
	piSess3 := service.Agent.Sessions.Create("Pi3", "", provID3, "m1", "", "")
	if err := service.Agent.Sessions.TouchAfterTurn(piSess3.ID, "pi:turn-id-check-2", provID3, "stub", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	turn, err := service.Turns.Start(&service.AgentChatRequest{SessionID: piSess3.ID, Message: "run", ProviderID: provID3, ModelID: "m1"}, "run")
	if err != nil {
		t.Fatal(err)
	}
	tid := turn.TurnID()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, found, _ := service.Turns.LookupPendingTool(piSess3.ID, "tu-1"); found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	wStale := httptest.NewRecorder()
	reqStale := httptest.NewRequest(http.MethodPost, "/api/agent/chat/confirm", bytes.NewBufferString(
		`{"session_id":"`+piSess3.ID+`","turn_id":"turn-stale","tool_use_id":"tu-1","decision":"allow"}`,
	))
	reqStale.Header.Set("Content-Type", "application/json")
	r3.ServeHTTP(wStale, reqStale)
	if wStale.Code != http.StatusConflict || !strings.Contains(wStale.Body.String(), "turn_mismatch") {
		t.Fatalf("expected 409 turn_mismatch, got %d %s", wStale.Code, wStale.Body.String())
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/agent/chat/confirm", bytes.NewBufferString(
		`{"session_id":"`+piSess3.ID+`","turn_id":"`+tid+`","tool_use_id":"tu-1","decision":"allow"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	r3.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ConfirmTool failed: %d %s", w.Code, w.Body.String())
	}
	if gotConfirmBody["turn_id"] != tid {
		t.Fatalf("expected confirm payload to carry turn_id=%s, got %+v", tid, gotConfirmBody)
	}
}
