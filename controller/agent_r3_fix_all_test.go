package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

type failingBackupKVRepo struct {
	setIfAbsentErr error
	casErr         error
}

func (f *failingBackupKVRepo) Get(context.Context, string) (*store.KVConfigEntry, error) {
	return nil, store.ErrNotFound
}
func (f *failingBackupKVRepo) Set(context.Context, string, string, string) (int64, error) {
	return 1, nil
}
func (f *failingBackupKVRepo) SetIfAbsent(context.Context, string, string, string) (bool, error) {
	return false, f.setIfAbsentErr
}
func (f *failingBackupKVRepo) Delete(context.Context, string) error { return nil }
func (f *failingBackupKVRepo) ListKeys(context.Context, string) ([]string, error) {
	return nil, nil
}
func (f *failingBackupKVRepo) CompareAndSet(_ context.Context, _ string, _ string, _ func(*store.KVConfigEntry) (string, bool, error)) (int64, error) {
	if f.casErr != nil {
		return 0, f.casErr
	}
	return 1, nil
}

func TestR3_Fix_SidecarSettingsSanitizedErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prevAgent := service.Agent
	prevHA := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = prevAgent
		service.SetHARuntime(prevHA)
	})

	dir := t.TempDir()
	r, _ := setupTurnRouter(t, "http://127.0.0.1:1")
	ss, err := service.NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Agent.SidecarSettings = ss
	r.PUT("/api/agent/sidecar-settings", Agent.UpdateSidecarSettings)

	// 1. Validation error returns HTTP 400 with clean message
	w400 := httptest.NewRecorder()
	req400 := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", bytes.NewBufferString(`{"k8s_mcp_access":"badval"}`))
	req400.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w400, req400)
	if w400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid k8s_mcp_access, got %d body=%s", w400.Code, w400.Body.String())
	}

	// 2. Raw PG backup error returns sanitized HTTP 500 without leaking PG details
	service.SetHARuntime(&service.HARuntime{
		KV:        &failingBackupKVRepo{setIfAbsentErr: errors.New("pq: password authentication failed for user secretdb")},
		HAEnabled: true,
	})
	w500 := httptest.NewRecorder()
	req500 := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", bytes.NewBufferString(`{"auto_memory_enabled":false}`))
	req500.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w500, req500)
	if w500.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on backup failure, got %d body=%s", w500.Code, w500.Body.String())
	}
	if strings.Contains(w500.Body.String(), "secretdb") || strings.Contains(w500.Body.String(), "pq:") {
		t.Fatalf("HTTP 500 leaked raw DB error: %s", w500.Body.String())
	}

	// 3. Raw PG CAS error returns sanitized HTTP 500 (not 400) without leaking details
	service.SetHARuntime(&service.HARuntime{
		KV:        &failingBackupKVRepo{casErr: errors.New("FATAL: remaining connection slots are reserved for pg_super")},
		HAEnabled: true,
	})
	wCAS := httptest.NewRecorder()
	reqCAS := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", bytes.NewBufferString(`{"max_retries":2}`))
	reqCAS.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wCAS, reqCAS)
	if wCAS.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on CAS DB error, got %d body=%s", wCAS.Code, wCAS.Body.String())
	}
	if strings.Contains(wCAS.Body.String(), "pg_super") || strings.Contains(wCAS.Body.String(), "FATAL:") {
		t.Fatalf("HTTP 500 leaked raw CAS error: %s", wCAS.Body.String())
	}

	// 4. ErrSettingsVersionConflict from memory toggle write maps to HTTP 409
	service.SetHARuntime(nil)
	ssOK, err := service.NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar-ok.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Agent.SidecarSettings = ssOK
	amTrue, amFalse := true, false
	if err := service.Agent.ApplyMemorySettingsWithVersion(&amTrue, nil, 5); err != nil {
		t.Fatalf("seed version 5 failed: %v", err)
	}
	w409 := httptest.NewRecorder()
	req409 := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", bytes.NewBufferString(`{"auto_memory_enabled":false}`))
	req409.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w409, req409)
	if w409.Code != http.StatusConflict {
		t.Fatalf("expected 409 on settings version conflict from memory write, got %d body=%s", w409.Code, w409.Body.String())
	}
	_ = amFalse
}

func TestR3_Fix_GetSessionActiveFirstTurnOnSidecar404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	turnStop := make(chan struct{})

	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:first-turn-404\"}\n\n"))
			fl.Flush()
			<-turnStop
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer sidecar.Close()
	defer close(turnStop)

	r, provID := setupTurnRouter(t, sidecar.URL)
	r.GET("/api/agent/session", Agent.GetSession)

	sess := service.Agent.Sessions.Create("FirstTurn404", "", provID, "m1", "", "")
	if _, err := service.Turns.Start(&service.AgentChatRequest{SessionID: sess.ID, Message: "hi", ProviderID: provID, ModelID: "m1"}, "hi"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !service.Turns.IsActiveInitialBindingTurn(sess.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	// Persist binding mid-turn while initial binding turn is still active -> still treated as first turn
	if err := service.Agent.Sessions.TouchAfterTurn(sess.ID, "pi:first-turn-404", provID, "stub", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/agent/session?id="+sess.ID, nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Status       string            `json:"status"`
			HistoryError string            `json:"history_error"`
			Messages     []json.RawMessage `json:"messages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v body=%s", err, w.Body.String())
	}
	if resp.Data.Status != "ok" || resp.Data.HistoryError != "" || len(resp.Data.Messages) != 0 {
		t.Fatalf("expected 200 ok [] without history_error for active first turn 404, got %+v", resp.Data)
	}

	// Already-bound zero-usage session starting a subsequent turn MUST report not_found on sidecar 404
	boundSess := service.Agent.Sessions.Create("BoundZeroUsage", "", provID, "m1", "", "")
	if err := service.Agent.Sessions.TouchAfterTurn(boundSess.ID, "pi:bound-zero-usage", provID, "stub", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Turns.Start(&service.AgentChatRequest{SessionID: boundSess.ID, Message: "hi2", ProviderID: provID, ModelID: "m1"}, "hi2"); err != nil {
		t.Fatal(err)
	}
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/agent/session?id="+boundSess.ID, nil)
	r.ServeHTTP(w2, req2)
	if err := json.Unmarshal(w2.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v body=%s", err, w2.Body.String())
	}
	if resp.Data.Status != "not_found" || resp.Data.HistoryError == "" {
		t.Fatalf("expected not_found with history_error for bound zero-usage session on 404, got %+v", resp.Data)
	}
}

type failingGetKVRepo struct {
	failingBackupKVRepo
	getErr error
}

func (f *failingGetKVRepo) Get(context.Context, string) (*store.KVConfigEntry, error) {
	return nil, f.getErr
}

func TestR4_GetSidecarSettingsStrictErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prevAgent := service.Agent
	prevHA := service.GetHARuntime()
	t.Cleanup(func() {
		service.Agent = prevAgent
		service.SetHARuntime(prevHA)
	})

	dir := t.TempDir()
	r, _ := setupTurnRouter(t, "http://127.0.0.1:1")
	ss, err := service.NewAgentSidecarSettingsStore(filepath.Join(dir, "sidecar.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Agent.SidecarSettings = ss
	r.GET("/api/agent/sidecar-settings", Agent.GetSidecarSettings)

	// 1. HA KV failure returns sanitized 503 instead of stale/zero defaults
	service.SetHARuntime(&service.HARuntime{
		KV:        &failingGetKVRepo{getErr: errors.New("pq: connection refused secret-host")},
		HAEnabled: true,
	})
	w503 := httptest.NewRecorder()
	r.ServeHTTP(w503, httptest.NewRequest(http.MethodGet, "/api/agent/sidecar-settings", nil))
	if w503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on KV Get failure, got %d body=%s", w503.Code, w503.Body.String())
	}
	if strings.Contains(w503.Body.String(), "secret-host") || strings.Contains(w503.Body.String(), "pq:") {
		t.Fatalf("HTTP 503 leaked raw DB error: %s", w503.Body.String())
	}

	// 2. Corrupt local settings.json returns 422 instead of fake defaults
	service.SetHARuntime(nil)
	settingsPath := service.Agent.ClaudeSettingsPath()
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w422 := httptest.NewRecorder()
	r.ServeHTTP(w422, httptest.NewRequest(http.MethodGet, "/api/agent/sidecar-settings", nil))
	if w422.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on corrupt local settings.json, got %d body=%s", w422.Code, w422.Body.String())
	}

	// 3. Valid local settings.json returns 200 with real toggle values
	if err := os.WriteFile(settingsPath, []byte(`{"autoMemoryEnabled":false,"autoDreamEnabled":true,"_kubea_settings_version":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w200 := httptest.NewRecorder()
	r.ServeHTTP(w200, httptest.NewRequest(http.MethodGet, "/api/agent/sidecar-settings", nil))
	if w200.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid settings.json, got %d body=%s", w200.Code, w200.Body.String())
	}
	var resp struct {
		Data struct {
			AutoMemoryEnabled *bool `json:"auto_memory_enabled"`
			AutoDreamEnabled  *bool `json:"auto_dream_enabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w200.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.AutoMemoryEnabled == nil || *resp.Data.AutoMemoryEnabled || resp.Data.AutoDreamEnabled == nil || !*resp.Data.AutoDreamEnabled {
		t.Fatalf("unexpected toggles returned: %+v", resp.Data)
	}
}

func TestR4_FixAll_RemoteSettings409AndSanitizedChatErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prevAgent := service.Agent
	prevHA := service.GetHARuntime()
	prevTurns := service.Turns
	t.Cleanup(func() {
		service.Agent = prevAgent
		service.SetHARuntime(prevHA)
		service.Turns = prevTurns
	})

	// 1. HA remote Sidecar 409 maps to HTTP 409 settings_version_conflict (not 500)
	sidecar409 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"autoMemoryEnabled":true,"autoDreamEnabled":false}`))
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"settings_version_conflict"}`))
	}))
	defer sidecar409.Close()

	dir := t.TempDir()
	service.SetHARuntime(&service.HARuntime{
		HAEnabled: true,
		KV: &failingBackupKVRepo{
			setIfAbsentErr: nil,
		},
	})
	service.InitAgentServiceWithHA(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          sidecar409.URL,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar-r4.json"),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		SkillsDir:           filepath.Join(dir, "skills"),
	}, config.HAConfig{Enabled: true, SidecarStorageMode: "remote"})
	r := gin.New()
	r.PUT("/api/agent/sidecar-settings", Agent.UpdateSidecarSettings)

	w409 := httptest.NewRecorder()
	req409 := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", bytes.NewBufferString(`{"auto_memory_enabled":false}`))
	req409.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w409, req409)
	if w409.Code != http.StatusConflict || !strings.Contains(w409.Body.String(), "settings_version_conflict") {
		t.Fatalf("expected HTTP 409 settings_version_conflict for HA remote sidecar 409, got %d body=%s", w409.Code, w409.Body.String())
	}

	// 2. GetSession against unreachable sidecar returns sanitized history_error without http:// or dial details
	service.SetHARuntime(nil)
	r2, _ := setupTurnRouter(t, "http://127.0.0.1:19998")
	sess := service.Agent.Sessions.CreateWithOwner("u-alice", "HistErr", "CL-A", "", "", "", "")
	if err := service.Agent.Sessions.TouchAfterTurn(sess.ID, "pi:hist-err", "p1", "P1", "m1", "high", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	r2.GET("/api/agent/session", Agent.GetSession)
	wHist := httptest.NewRecorder()
	r2.ServeHTTP(wHist, httptest.NewRequest(http.MethodGet, "/api/agent/session?id="+sess.ID, nil))
	if wHist.Code != http.StatusOK {
		t.Fatalf("expected 200 with history_error, got %d body=%s", wHist.Code, wHist.Body.String())
	}
	body := wHist.Body.String()
	if strings.Contains(body, "http://") || strings.Contains(body, "127.0.0.1:19998") || strings.Contains(strings.ToLower(body), "dial") {
		t.Fatalf("GetSession leaked internal URL/dial error: %s", body)
	}
}
