package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

func setupSchedulesControllerTest(t *testing.T) (*gin.Engine, *service.AgentScheduleStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedSched := service.AgentSched
	savedNotify := service.NotifyStore
	t.Cleanup(func() {
		if service.AgentSched != nil && service.AgentSched != savedSched {
			service.AgentSched.Stop()
		}
		service.Agent = savedAgent
		service.AgentSched = savedSched
		service.NotifyStore = savedNotify
		config.SetNotificationConfig(nil, nil)
	})

	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		SidecarURL:          "http://127.0.0.1:19192",
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SchedulesFile:       filepath.Join(dir, "agent_schedules.json"),
		ScheduleRunsFile:    filepath.Join(dir, "agent_schedule_runs.json"),
	}
	service.InitAgentService(cfg)
	if err := service.InitAgentScheduler(service.Agent, cfg); err != nil {
		t.Fatalf("InitAgentScheduler failed: %v", err)
	}
	ns, err := service.NewNotifierStore(filepath.Join(dir, "notifiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.NotifyStore = ns
	config.SetNotificationConfig([]string{"wechat"}, map[string][]string{
		"wechat": {"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=ctl-secret"},
	})

	store, err := service.NewAgentScheduleStore(cfg.SchedulesFile, cfg.ScheduleRunsFile)
	if err != nil {
		t.Fatal(err)
	}
	service.AgentSched = service.NewAgentScheduler(service.Agent, store)

	r := gin.New()
	Router.InitApiRouter(r)
	return r, store
}

func TestAgentSchedulesControllerEndpoints(t *testing.T) {
	r, store := setupSchedulesControllerTest(t)

	// 1. GET /api/agent/schedules
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agent/schedules", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET schedules expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "ctl-secret") {
		t.Fatalf("GET schedules leaked webhook key: %s", w.Body.String())
	}
	var listEnv struct {
		Data struct {
			Schedules    []service.AgentScheduleView `json:"schedules"`
			WeComTargets []service.WeComTarget       `json:"wecom_targets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listEnv); err != nil || len(listEnv.Data.Schedules) == 0 || len(listEnv.Data.WeComTargets) != 1 {
		t.Fatalf("unexpected list response: err=%v body=%s", err, w.Body.String())
	}

	// 2. POST /api/agent/schedules/preview-cron (valid & invalid)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agent/schedules/preview-cron",
		bytes.NewBufferString(`{"cron":"0 9 * * *","timezone":"Asia/Shanghai","count":3}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"valid":true`) {
		t.Fatalf("preview-cron valid failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agent/schedules/preview-cron",
		bytes.NewBufferString(`{"cron":"bad cron"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("preview-cron invalid expected 400, got %d", w.Code)
	}

	// 3. Create / Update / Toggle / Delete
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agent/schedules",
		bytes.NewBufferString(`{"name":"晚间巡检","cron":"0 22 * * *","prompt":"巡检一次"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("create schedule failed: %d %s", w.Code, w.Body.String())
	}
	var createEnv struct {
		Data service.AgentScheduleView `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createEnv)
	schedID := createEnv.Data.ID
	if schedID == "" {
		t.Fatalf("missing created schedule ID: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agent/schedules/"+schedID+"/toggle",
		bytes.NewBufferString(`{"enabled":true}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("toggle failed: %d %s", w.Code, w.Body.String())
	}

	// 4. Report HTML sandbox headers & download disposition
	sched := store.GetSchedule(schedID)
	run, err := store.CreateRun(sched, service.ScheduleTriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveReportHTML(run.ID, "<!doctype html><html><body>OK</body></html>"); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agent/schedules/runs/"+run.ID+"/report?download=1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET report HTML expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if gotCSP := w.Header().Get("Content-Security-Policy"); !strings.Contains(gotCSP, "sandbox") {
		t.Fatalf("missing sandbox CSP header: %q", gotCSP)
	}
	if gotNoSniff := w.Header().Get("X-Content-Type-Options"); gotNoSniff != "nosniff" {
		t.Fatalf("missing nosniff header: %q", gotNoSniff)
	}
	if gotDisp := w.Header().Get("Content-Disposition"); !strings.Contains(gotDisp, "attachment;") || !strings.Contains(gotDisp, "filename*=") {
		t.Fatalf("missing attachment Content-Disposition: %q", gotDisp)
	}

	// 5. ListRuns & Delete
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agent/schedules/runs?schedule_id="+schedID+"&limit=10", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), run.ID) {
		t.Fatalf("list runs failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/agent/schedules/"+schedID, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("delete schedule failed: %d %s", w.Code, w.Body.String())
	}
}
