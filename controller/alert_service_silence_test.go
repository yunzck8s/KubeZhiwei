package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/prometheus/alertmanager/template"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestServiceSilenceAPI(t *testing.T) {
	setupDomainScopingClusters(t, "DEV", "PROD")
	p := makeCtrlPrincipal("dev", "dev", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"alert.read", "alert.write"}},
	})
	old := service.AlertPipe
	cfg := &config.AppConfig{}
	dir := t.TempDir()
	cfg.AlertPipeline.SilencesFile = filepath.Join(dir, "silences.json")
	cfg.AlertPipeline.StatesFile = filepath.Join(dir, "states.json")
	cfg.AlertPipeline.RepeatInterval = "5m"
	if err := service.InitAlertPipeline(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		service.AlertPipe.Stop()
		service.AlertPipe = old
	})
	for name, a := range map[string]template.Alert{
		"GC": {
			Labels: template.KV{"cluster": "DEV", "application": "databaseserver"},
		},
		"SLA": {
			Labels: template.KV{"cluster": "DEV", "service": "databaseserver", "instance": "databaseserver"},
		},
		"IfaceSLA": {
			Labels:      template.KV{"cluster": "DEV", "alert_type": "nginx_performance", "level": "interface", "instance": "10.0.8.167", "path": "/api/v2/batchRtdbTagHis"},
			Annotations: template.KV{"service": "databaseserver", "summary": "接口 P95 延迟超标"},
		},
		"Partial": {
			Labels: template.KV{"cluster": "DEV", "service": "databaseserver", "instance": "gateway"},
		},
		"Down": {
			Labels: template.KV{"cluster": "DEV", "namespace": "mes", "pod": "database-server-59f98c647b-rd2cw"},
		},
		"Mismatch": {
			Labels: template.KV{"cluster": "DEV", "namespace": "mes", "deployment": "database-server"},
		},
		"Other": {
			Labels: template.KV{"cluster": "PROD", "application": "databaseserver"},
		},
	} {
		a.Status = "firing"
		a.Fingerprint = name
		a.Labels["alertname"] = name
		a.StartsAt = time.Now()
		service.AlertPipe.Process([]template.Alert{a})
	}
	const path = "/api/alerts/silences"
	const scope = `{"name":"@service_v2","is_equal":true,"value":"{\"application\":\"databaseserver\",\"namespace\":\"mes\",\"deployment\":\"database-server\",\"scopes\":[\"sla_interface\",\"sla_service\",\"app_metrics\",\"workload\"]}"}`
	const body = `{"matchers":[` + scope + `,{"name":"cluster","is_equal":true,"value":"DEV"}],"duration":"2h"}`
	bad := performRBACRequest(p, false, http.MethodPost, path+"/preview", `{"matchers":[`+scope+`]}`, AlertSilence.PreviewSilence)
	if bad.Code != http.StatusBadRequest {
		t.Fatal(bad.Code, bad.Body.String())
	}
	emptyScopes := performRBACRequest(p, false, http.MethodPost, path, `{"matchers":[{"name":"@service_v2","is_equal":true,"value":"{\"application\":\"databaseserver\",\"namespace\":\"mes\",\"deployment\":\"database-server\",\"scopes\":[]}"},{"name":"cluster","is_equal":true,"value":"DEV"}],"duration":"2h"}`, AlertSilence.CreateSilence)
	if emptyScopes.Code != http.StatusBadRequest || !strings.Contains(emptyScopes.Body.String(), "服务静默至少需要选择一个静默板块") {
		t.Fatalf("expected 400 for empty scopes, got %d %s", emptyScopes.Code, emptyScopes.Body.String())
	}

	preview := performRBACRequest(p, false, http.MethodPost, path+"/preview", body, AlertSilence.PreviewSilence)
	var result struct {
		Data struct {
			Count int                           `json:"matched_count"`
			ID    string                        `json:"id"`
			Items []MatchedAlertSummary         `json:"items"`
		} `json:"data"`
	}
	if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &result) != nil || result.Data.Count != 5 {
		t.Fatalf("expected 5 matched alerts (including IfaceSLA), got %d %s", preview.Code, preview.Body.String())
	}
	var sawIfaceAnnotation bool
	for _, it := range result.Data.Items {
		if it.AlertName == "IfaceSLA" && it.Annotations["service"] == "databaseserver" {
			sawIfaceAnnotation = true
		}
	}
	if !sawIfaceAnnotation {
		t.Fatalf("PreviewSilence must expose Annotations.service for interface SLA alert: %+v", result.Data.Items)
	}

	created := performRBACRequest(p, false, http.MethodPost, path, body, AlertSilence.CreateSilence)
	if created.Code != http.StatusOK || json.Unmarshal(created.Body.Bytes(), &result) != nil || result.Data.ID == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	silID := result.Data.ID
	check := func(want int) {
		t.Helper()
		n := 0
		for _, a := range service.AlertPipe.ActiveAlerts() {
			if a.SilencedBy != nil {
				if a.SilencedBy.ID != silID || a.Labels["cluster"] != "DEV" {
					t.Fatalf("unexpected silence on %v", a.Labels)
				}
				n++
			}
		}
		if n != want {
			t.Fatalf("silenced %d alerts, want %d", n, want)
		}
	}
	check(5)

	// ListSilences also exposes annotations
	listed := performRBACRequest(p, false, http.MethodGet, path+"?cluster=DEV", "", AlertSilence.ListSilences)
	var listRes struct {
		Data struct {
			Items []struct {
				ID            string                `json:"id"`
				MatchedCount  int                   `json:"matched_count"`
				MatchedAlerts []MatchedAlertSummary `json:"matched_alerts"`
			} `json:"items"`
		} `json:"data"`
	}
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &listRes) != nil || len(listRes.Data.Items) != 1 || listRes.Data.Items[0].MatchedCount != 5 {
		t.Fatalf("unexpected ListSilences: %d %s", listed.Code, listed.Body.String())
	}
	sawIfaceAnnotation = false
	for _, it := range listRes.Data.Items[0].MatchedAlerts {
		if it.AlertName == "IfaceSLA" && it.Annotations["service"] == "databaseserver" {
			sawIfaceAnnotation = true
		}
	}
	if !sawIfaceAnnotation {
		t.Fatalf("ListSilences must expose Annotations.service for interface SLA alert: %+v", listRes.Data.Items[0].MatchedAlerts)
	}

	// Update silence to only sla_interface scope -> only IfaceSLA remains silenced
	updateBody := `{"matchers":[{"name":"@service_v2","is_equal":true,"value":"{\"application\":\"databaseserver\",\"scopes\":[\"sla_interface\"]}"},{"name":"cluster","is_equal":true,"value":"DEV"}],"duration":"2h"}`
	updated := performRBACRequestWithRoute(p, false, http.MethodPut, path+"/:id", path+"/"+silID, updateBody, AlertSilence.UpdateSilence)
	if updated.Code != http.StatusOK {
		t.Fatalf("UpdateSilence failed: %d %s", updated.Code, updated.Body.String())
	}
	check(1)

	// GET /api/alerts/silences/service-targets RBAC & dedup
	const targetsPath = "/api/alerts/silences/service-targets"
	if w := performRBACRequest(p, false, http.MethodGet, targetsPath+"?cluster=PROD", "", AlertSilence.ListServiceTargets); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for PROD service-targets, got %d %s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(p, false, http.MethodGet, targetsPath, "", AlertSilence.ListServiceTargets); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for default cluster service-targets without permission, got %d %s", w.Code, w.Body.String())
	}
	wDev := performRBACRequest(p, false, http.MethodGet, targetsPath+"?cluster=DEV", "", AlertSilence.ListServiceTargets)
	var targetRes struct {
		Data struct {
			Cluster string                               `json:"cluster"`
			Items   []service.ServiceSilenceTargetOption `json:"items"`
		} `json:"data"`
	}
	if wDev.Code != http.StatusOK || json.Unmarshal(wDev.Body.Bytes(), &targetRes) != nil {
		t.Fatalf("expected 200 for DEV service-targets, got %d %s", wDev.Code, wDev.Body.String())
	}
	if targetRes.Data.Cluster != "DEV" || targetRes.Data.Items == nil {
		t.Fatalf("unexpected service-targets payload: %s", wDev.Body.String())
	}
	var foundDB bool
	for _, it := range targetRes.Data.Items {
		if it.Application == "databaseserver" {
			foundDB = true
			if it.ActiveAlertCount < 3 {
				t.Fatalf("expected databaseserver active_alert_count >= 3, got %+v", it)
			}
		}
	}
	if !foundDB {
		t.Fatalf("expected databaseserver in DEV service-targets, got %+v", targetRes.Data.Items)
	}

	// Deployment 清单需要 workload.read，只有 alert.read 时不返回
	depSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[{"metadata":{"name":"secret-dep","namespace":"vault"}}]}`))
	}))
	t.Cleanup(depSrv.Close)
	depCS, err := kubernetes.NewForConfig(&rest.Config{Host: depSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	service.K8s.ClientMap["DEV"] = depCS
	wAlertOnly := performRBACRequest(p, false, http.MethodGet, targetsPath+"?cluster=DEV", "", AlertSilence.ListServiceTargets)
	if wAlertOnly.Code != http.StatusOK || strings.Contains(wAlertOnly.Body.String(), "secret-dep") {
		t.Fatalf("alert.read alone must not list deployments: %d %s", wAlertOnly.Code, wAlertOnly.Body.String())
	}
	reader := makeCtrlPrincipal("reader", "reader", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"alert.read"}, NamespacePermissions: map[string][]string{"vault": {"workload.read"}}},
	})
	wReader := performRBACRequest(reader, false, http.MethodGet, targetsPath+"?cluster=DEV", "", AlertSilence.ListServiceTargets)
	if wReader.Code != http.StatusOK || !strings.Contains(wReader.Body.String(), "secret-dep") {
		t.Fatalf("workload.read namespace must be listed: %d %s", wReader.Code, wReader.Body.String())
	}

	// Empty cluster returns non-nil []
	pEmpty := makeCtrlPrincipal("empty", "empty", false, map[string]*store.ClusterGrant{
		"EMPTY": {ClusterPermissions: []string{"alert.read"}},
	})
	wEmpty := performRBACRequest(pEmpty, false, http.MethodGet, targetsPath+"?cluster=EMPTY", "", AlertSilence.ListServiceTargets)
	if wEmpty.Code != http.StatusOK || !strings.Contains(wEmpty.Body.String(), `"items":[]`) {
		t.Fatalf("expected empty non-nil items array, got %d %s", wEmpty.Code, wEmpty.Body.String())
	}

	deleted := performRBACRequestWithRoute(p, false, http.MethodDelete, path+"/:id", path+"/"+silID, "", AlertSilence.DeleteSilence)
	if deleted.Code != http.StatusOK {
		t.Fatal(deleted.Code, deleted.Body.String())
	}
	check(0)
}
