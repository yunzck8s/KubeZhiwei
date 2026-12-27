package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/alertmanager/template"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/ssh"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func setupDomainScopingClusters(t *testing.T, names ...string) {
	t.Helper()
	savedK8s := service.K8s
	t.Cleanup(func() { service.K8s = savedK8s })

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.5"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(k8sSrv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig failed: %v", err)
	}

	service.K8s.SetDefaultClusterForTest("TST-1")
	service.K8s.ClientMap = make(map[string]*kubernetes.Clientset, len(names))
	service.K8s.KubeConfMap = make(map[string]string, len(names))
	for _, n := range names {
		service.K8s.ClientMap[n] = cs
		service.K8s.KubeConfMap[n] = n
	}
}

func makePlatformPrincipal(id, username string, platformPerms []string, grants map[string]*store.ClusterGrant) *store.Principal {
	p := makeCtrlPrincipal(id, username, false, grants)
	p.PlatformPermissions = append([]string(nil), platformPerms...)
	p.Normalize()
	return p
}

func performRBACRequestWithRoute(p *store.Principal, readonly bool, method, routePattern, target, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if p != nil {
			middle.SetPrincipal(c, p)
		}
		if readonly {
			c.Set("kubea.readonly", true)
		}
		c.Next()
	})
	r.Handle(method, routePattern, handler)
	var reader io.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestFinding6_AlertsSilencesAndReportsScoping(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	devAlerts := makeCtrlPrincipal("u-dev-alert", "dev-alert", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"alert.read", "alert.write", "alert.remediate.approve"}},
	})
	prodWriteNoApprove := makeCtrlPrincipal("u-prod-noapp", "prod-noapp", false, map[string]*store.ClusterGrant{
		"PROD": {ClusterPermissions: []string{"alert.read", "alert.write"}},
	})
	tstAlerts := makeCtrlPrincipal("u-tst-alert", "tst-alert", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"alert.read", "alert.write"}},
	})
	super := makeCtrlPrincipal("u-super", "super", true, nil)

	// --- 1. AlertCenter & AlertSilence ---
	tmpDir := t.TempDir()
	savedPipe := service.AlertPipe
	t.Cleanup(func() {
		if service.AlertPipe != nil && service.AlertPipe != savedPipe {
			service.AlertPipe.Stop()
		}
		service.AlertPipe = savedPipe
	})
	cfg := &config.AppConfig{}
	cfg.AlertPipeline.SilencesFile = filepath.Join(tmpDir, "silences.json")
	cfg.AlertPipeline.StatesFile = filepath.Join(tmpDir, "states.json")
	cfg.AlertPipeline.RepeatInterval = "5m"
	if err := service.InitAlertPipeline(cfg); err != nil {
		t.Fatalf("InitAlertPipeline failed: %v", err)
	}

	now := time.Now().UTC()
	service.AlertPipe.Process([]template.Alert{
		{Status: "firing", Fingerprint: "fp-dev", Labels: template.KV{"cluster": "DEV", "alertname": "DevCrash", "severity": "critical"}, StartsAt: now},
		{Status: "firing", Fingerprint: "fp-prod", Labels: template.KV{"cluster": "PROD", "alertname": "ProdOOM", "severity": "warning"}, StartsAt: now},
		{Status: "firing", Fingerprint: "fp-def", Labels: template.KV{"alertname": "DefaultHighCPU", "severity": "warning"}, StartsAt: now},
	})

	// ListActiveAlerts: DEV-only principal sees only DEV alert; ?cluster=PROD -> 403
	wActDev := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/active", "", AlertCenter.ListActiveAlerts)
	if wActDev.Code != http.StatusOK {
		t.Fatalf("ListActiveAlerts DEV status=%d body=%s", wActDev.Code, wActDev.Body.String())
	}
	if !strings.Contains(wActDev.Body.String(), "DevCrash") || strings.Contains(wActDev.Body.String(), "ProdOOM") || strings.Contains(wActDev.Body.String(), "DefaultHighCPU") {
		t.Fatalf("ListActiveAlerts leaked non-DEV alert: %s", wActDev.Body.String())
	}
	if w := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/active?cluster=PROD", "", AlertCenter.ListActiveAlerts); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ListActiveAlerts ?cluster=PROD for DEV user, got %d", w.Code)
	}

	// ResolveAlert: single PROD / default / mixed batch / unknown fp -> 403; DEV -> 200
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/resolve", `{"fingerprint":"am:fp-prod"}`, AlertCenter.ResolveAlert); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 resolving PROD alert, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/resolve", `{"fingerprints":["am:fp-dev","am:fp-prod"]}`, AlertCenter.ResolveAlert); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on mixed DEV+PROD resolve batch, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/resolve", `{"fingerprint":"am:fp-def"}`, AlertCenter.ResolveAlert); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 resolving unlabelled (TST-1) alert, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/resolve", `{"fingerprint":"am:missing"}`, AlertCenter.ResolveAlert); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 resolving unknown fp on default cluster TST-1 for DEV user, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/resolve", `{"fingerprint":"am:fp-dev"}`, AlertCenter.ResolveAlert); w.Code != http.StatusOK {
		t.Fatalf("expected 200 resolving authorized DEV alert, got %d body=%s", w.Code, w.Body.String())
	}
	// PROD alert must still remain active
	stillActive := service.AlertPipe.ActiveAlerts()
	if len(stillActive) != 2 {
		t.Fatalf("expected 2 remaining active alerts (PROD + default), got %d", len(stillActive))
	}

	// Re-add warning DEV alert so PreviewSilence has something to match cleanly across clusters
	service.AlertPipe.Process([]template.Alert{
		{Status: "firing", Fingerprint: "fp-dev-warn", Labels: template.KV{"cluster": "DEV", "alertname": "DevWarn", "severity": "warning"}, StartsAt: now},
	})

	// CreateSilence: wildcard / regex cluster / != cluster / foreign cluster -> 403 for devAlerts
	for _, body := range []string{
		`{"matchers":[{"name":"alertname","value":"Wild","is_equal":true,"is_regex":false}],"duration":"1h"}`,
		`{"matchers":[{"name":"cluster","value":"DEV|PROD","is_equal":true,"is_regex":true}],"duration":"1h"}`,
		`{"matchers":[{"name":"cluster","value":"PROD","is_equal":false,"is_regex":false}],"duration":"1h"}`,
		`{"matchers":[{"name":"cluster","value":"PROD","is_equal":true,"is_regex":false}],"duration":"1h"}`,
	} {
		if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/silences", body, AlertSilence.CreateSilence); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 creating unauthorized/wildcard silence %s, got %d body=%s", body, w.Code, w.Body.String())
		}
	}
	wSilDev := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/silences",
		`{"matchers":[{"name":"cluster","value":"DEV","is_equal":true,"is_regex":false},{"name":"severity","value":"warning","is_equal":true,"is_regex":false}],"duration":"1h","comment":"dev"}`,
		AlertSilence.CreateSilence)
	if wSilDev.Code != http.StatusOK {
		t.Fatalf("expected 200 creating exact cluster=DEV silence, got %d body=%s", wSilDev.Code, wSilDev.Body.String())
	}
	var devSilResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wSilDev.Body.Bytes(), &devSilResp)
	devSilID := devSilResp.Data.ID

	// Super-admin creates a wildcard silence + cluster=PROD silence
	wSilWild := performRBACRequest(super, false, http.MethodPost, "/api/alerts/silences",
		`{"matchers":[{"name":"severity","value":"warning","is_equal":true,"is_regex":false}],"duration":"1h","comment":"global-warn"}`,
		AlertSilence.CreateSilence)
	var wildResp struct{ Data struct{ ID string } }
	_ = json.Unmarshal(wSilWild.Body.Bytes(), &wildResp)
	wildSilID := wildResp.Data.ID

	wSilProd := performRBACRequest(super, false, http.MethodPost, "/api/alerts/silences",
		`{"matchers":[{"name":"cluster","value":"PROD","is_equal":true,"is_regex":false}],"duration":"1h","comment":"prod"}`,
		AlertSilence.CreateSilence)
	var prodResp struct{ Data struct{ ID string } }
	_ = json.Unmarshal(wSilProd.Body.Bytes(), &prodResp)
	prodSilID := prodResp.Data.ID

	// ListSilences isolation: devAlerts sees ONLY devSilID; tstAlerts sees ONLY wildSilID with ONLY TST-1 matched alerts (no ProdOOM!)
	wListDev := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/silences", "", AlertSilence.ListSilences)
	if !strings.Contains(wListDev.Body.String(), devSilID) || strings.Contains(wListDev.Body.String(), wildSilID) || strings.Contains(wListDev.Body.String(), prodSilID) {
		t.Fatalf("ListSilences for devAlerts leaked wildcard/PROD silence: %s", wListDev.Body.String())
	}
	wListTst := performRBACRequest(tstAlerts, false, http.MethodGet, "/api/alerts/silences", "", AlertSilence.ListSilences)
	if !strings.Contains(wListTst.Body.String(), wildSilID) || strings.Contains(wListTst.Body.String(), prodSilID) || strings.Contains(wListTst.Body.String(), "ProdOOM") || strings.Contains(wListTst.Body.String(), "DevWarn") {
		t.Fatalf("ListSilences for tstAlerts leaked cross-cluster alerts or silences: %s", wListTst.Body.String())
	}

	// PreviewSilence: devAlerts previewing wildcard matches ONLY DEV alerts
	wPrev := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/silences/preview",
		`{"matchers":[{"name":"severity","value":"warning","is_equal":true,"is_regex":false}]}`, AlertSilence.PreviewSilence)
	if wPrev.Code != http.StatusOK || !strings.Contains(wPrev.Body.String(), "DevWarn") || strings.Contains(wPrev.Body.String(), "ProdOOM") || strings.Contains(wPrev.Body.String(), "DefaultHighCPU") {
		t.Fatalf("PreviewSilence leaked non-DEV alert: status=%d body=%s", wPrev.Code, wPrev.Body.String())
	}

	// UpdateSilence & DeleteSilence cross-cluster / escalation blocks
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPut, "/api/alerts/silences/:id", "/api/alerts/silences/"+prodSilID,
		`{"matchers":[{"name":"cluster","value":"DEV","is_equal":true,"is_regex":false}],"duration":"1h"}`, AlertSilence.UpdateSilence); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 hijacking PROD silence via UpdateSilence, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPut, "/api/alerts/silences/:id", "/api/alerts/silences/"+devSilID,
		`{"matchers":[{"name":"cluster","value":"PROD","is_equal":true,"is_regex":false}],"duration":"1h"}`, AlertSilence.UpdateSilence); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 mutating DEV silence to PROD via UpdateSilence, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodDelete, "/api/alerts/silences/:id", "/api/alerts/silences/"+wildSilID, "", AlertSilence.DeleteSilence); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting wildcard silence as DEV user, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodDelete, "/api/alerts/silences/:id", "/api/alerts/silences/"+devSilID, "", AlertSilence.DeleteSilence); w.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting owned DEV silence, got %d body=%s", w.Code, w.Body.String())
	}

	// --- 2. AlertReports & Remediation Approval ---
	savedInvest := service.AgentInvest
	t.Cleanup(func() { service.AgentInvest = savedInvest })

	providers, err := service.NewAgentProviderStore(filepath.Join(tmpDir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := service.NewAgentAlertReportStore(filepath.Join(tmpDir, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.AgentInvest = service.NewAgentInvestigator(&service.AgentService{Providers: providers}, reports, time.Minute, 0)

	repDev, _, _ := reports.Start("fp-r-dev", "2026-11-24T01:00:00Z", "DevAlert", "critical", map[string]string{"cluster": "DEV", "alertname": "DevAlert", "namespace": "ns-a"}, nil)
	repProd, _, _ := reports.Start("fp-r-prod", "2026-11-24T01:00:01Z", "ProdAlert", "critical", map[string]string{"cluster": "PROD", "alertname": "ProdAlert", "namespace": "ns-a"}, nil)
	repDef, _, _ := reports.Start("fp-r-def", "2026-11-24T01:00:02Z", "DefAlert", "warning", map[string]string{"alertname": "DefAlert", "namespace": "ns-a"}, nil)
	_ = reports.Complete(repDev.ID, "s1", "ds", "m", "high", "ok", 1, 1, 0)
	_ = reports.Complete(repProd.ID, "s2", "ds", "m", "high", "ok", 1, 1, 0)
	_ = reports.Complete(repDef.ID, "s3", "ds", "m", "high", "ok", 1, 1, 0)

	actTemplate := func(id string) service.RemediationAction {
		return service.RemediationAction{
			ID:         id,
			Tool:       "remediate_delete_pod",
			RiskTier:   "L2",
			Namespace:  "ns-a",
			TargetKind: "Pod",
			TargetName: "p1",
			Status:     service.RemediationStatusPending,
			CreatedAt:  time.Now().UTC().Format(time.RFC3339),
			ExpiresAt:  time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		}
	}
	_ = reports.AppendRemediationAction(repDev.ID, actTemplate("act-dev"))
	_ = reports.AppendRemediationAction(repProd.ID, actTemplate("act-prod"))

	// ListReports (newest first was Prod/Def, so limit=1 tests post-filter limit correctness)
	wRepList := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/reports?limit=1", "", AlertReports.ListReports)
	if wRepList.Code != http.StatusOK || !strings.Contains(wRepList.Body.String(), repDev.ID) || strings.Contains(wRepList.Body.String(), repProd.ID) || strings.Contains(wRepList.Body.String(), repDef.ID) {
		t.Fatalf("ListReports DEV-only with limit=1 wrong: status=%d body=%s", wRepList.Code, wRepList.Body.String())
	}
	if w := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/reports?cluster=PROD", "", AlertReports.ListReports); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ListReports ?cluster=PROD, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodGet, "/api/alerts/reports/:id", "/api/alerts/reports/"+repProd.ID, "", AlertReports.GetReport); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GetReport PROD for DEV user, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodGet, "/api/alerts/reports/lookup?fingerprint=fp-r-prod&starts_at=2026-11-24T01:00:01Z", "", AlertReports.LookupReport); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on LookupReport PROD for DEV user, got %d", w.Code)
	}
	if w := performRBACRequest(devAlerts, false, http.MethodPost, "/api/alerts/reports", `{"labels":{"cluster":"PROD","alertname":"Hack"}}`, AlertReports.CreateReport); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on CreateReport for PROD, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPost, "/api/alerts/reports/:id/push", "/api/alerts/reports/"+repProd.ID+"/push", `{"channel":"wechat"}`, AlertReports.PushReport); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on PushReport for PROD, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodDelete, "/api/alerts/reports/:id", "/api/alerts/reports/"+repProd.ID, "", AlertReports.DeleteReport); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DeleteReport for PROD, got %d", w.Code)
	}

	// Approve/Reject remediation checks real report cluster BEFORE executing
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPost, "/api/alerts/reports/:id/actions/:actionId/approve",
		"/api/alerts/reports/"+repProd.ID+"/actions/act-prod/approve", "", AlertReports.ApproveRemediationAction); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ApproveRemediationAction for PROD report by DEV user, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPost, "/api/alerts/reports/:id/actions/:actionId/reject",
		"/api/alerts/reports/"+repProd.ID+"/actions/act-prod/reject", `{"reason":"cross"}`, AlertReports.RejectRemediationAction); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on RejectRemediationAction for PROD report by DEV user, got %d", w.Code)
	}
	if w := performRBACRequestWithRoute(prodWriteNoApprove, false, http.MethodPost, "/api/alerts/reports/:id/actions/:actionId/approve",
		"/api/alerts/reports/"+repProd.ID+"/actions/act-prod/approve", "", AlertReports.ApproveRemediationAction); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ApproveRemediationAction without alert.remediate.approve, got %d", w.Code)
	}
	if got := reports.Get(repProd.ID); got == nil || len(got.RemediationActions) == 0 || got.RemediationActions[0].Status != service.RemediationStatusPending {
		t.Fatalf("PROD remediation action should remain pending_approval after 403: %+v", got)
	}
	if w := performRBACRequestWithRoute(devAlerts, false, http.MethodPost, "/api/alerts/reports/:id/actions/:actionId/reject",
		"/api/alerts/reports/"+repDev.ID+"/actions/act-dev/reject", `{"reason":"ok"}`, AlertReports.RejectRemediationAction); w.Code != http.StatusOK {
		t.Fatalf("expected 200 rejecting own DEV remediation, got %d body=%s", w.Code, w.Body.String())
	}

	// DeleteReports as devAlerts must only delete repDev, keeping repProd & repDef intact!
	wDelBatch := performRBACRequest(devAlerts, false, http.MethodDelete, "/api/alerts/reports?status=done", "", AlertReports.DeleteReports)
	if wDelBatch.Code != http.StatusOK || !strings.Contains(wDelBatch.Body.String(), `"removed":1`) {
		t.Fatalf("DeleteReports expected removed=1 (only DEV), got status=%d body=%s", wDelBatch.Code, wDelBatch.Body.String())
	}
	if reports.Get(repDev.ID) != nil || reports.Get(repProd.ID) == nil || reports.Get(repDef.ID) == nil {
		t.Fatalf("DeleteReports deleted non-DEV report! dev=%v prod=%v def=%v", reports.Get(repDev.ID) != nil, reports.Get(repProd.ID) != nil, reports.Get(repDef.ID) != nil)
	}

}

func TestFinding7_OOMDumpClusterScopingAndAdminLockout(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	// 1. Key formatting & parsing
	objKey := service.GetObjectNameWithCluster("DEV", "ns-a", "order-svc", "pod-1", "heap.hprof")
	if !strings.HasPrefix(objKey, "clusters/DEV/ns-a/order-svc/pod-1/") {
		t.Fatalf("unexpected clustered object key: %q", objKey)
	}
	c, ns, svc, pod, isLeg := service.ParseDumpObjectKey(objKey)
	if isLeg || c != "DEV" || ns != "ns-a" || svc != "order-svc" || pod != "pod-1" {
		t.Fatalf("ParseDumpObjectKey clustered failed: (%q,%q,%q,%q,%v)", c, ns, svc, pod, isLeg)
	}
	lc, lns, lsvc, lpod, lIsLeg := service.ParseDumpObjectKey("ns-a/order-svc/pod-leg/heap.hprof")
	if !lIsLeg || lc != "" || lns != "ns-a" || lsvc != "order-svc" || lpod != "pod-leg" {
		t.Fatalf("ParseDumpObjectKey legacy failed: (%q,%q,%q,%q,%v)", lc, lns, lsvc, lpod, lIsLeg)
	}

	// 2. Mock S3 server for MinIOService + InitOOMDumpService
	var s3Mu sync.Mutex
	s3Objects := map[string][]byte{
		"clusters/DEV/ns-a/svc/p-dev/d1.hprof":  []byte("DEV-DUMP"),
		"clusters/PROD/ns-a/svc/p-prod/d2.hprof": []byte("PROD-DUMP"),
		"ns-a/svc/p-leg/legacy.hprof":            []byte("LEGACY-DUMP"),
	}
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/heap-dumps")
		if r.URL.Path == "/" && r.URL.Query().Has("location") {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>`))
			return
		}
		if path == "" || path == "/" {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.URL.Query().Has("lifecycle") {
				if r.Method == http.MethodPut {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<LifecycleConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LifecycleConfiguration>`))
				return
			}
			if r.URL.Query().Get("list-type") == "2" {
				pfx := r.URL.Query().Get("prefix")
				s3Mu.Lock()
				var sb strings.Builder
				sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>heap-dumps</Name><Prefix>` + pfx + `</Prefix><IsTruncated>false</IsTruncated>`)
				for k, v := range s3Objects {
					if strings.HasPrefix(k, pfx) {
						fmt.Fprintf(&sb, `<Contents><Key>%s</Key><LastModified>2026-11-24T00:00:00.000Z</LastModified><ETag>"abc"</ETag><Size>%d</Size></Contents>`, k, len(v))
					}
				}
				sb.WriteString(`</ListBucketResult>`)
				s3Mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(sb.String()))
				return
			}
		}
		key := strings.TrimPrefix(path, "/")
		s3Mu.Lock()
		payload, exists := s3Objects[key]
		if exists && r.Method == http.MethodDelete {
			delete(s3Objects, key)
			s3Mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s3Mu.Unlock()
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer s3Srv.Close()

	savedDumpCfg := *config.GetDumpConfig()
	savedMinIO := service.MinIO
	savedOOM := service.OOMDump
	t.Cleanup(func() {
		c := savedDumpCfg
		config.UpdateDumpConfig(&c)
		service.MinIO = savedMinIO
		service.OOMDump = savedOOM
	})

	newCfg := savedDumpCfg
	newCfg.MinIO = config.MinIOConfig{
		Endpoint:        strings.TrimPrefix(s3Srv.URL, "http://"),
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
		BucketName:      "heap-dumps",
		Region:          "us-east-1",
	}
	config.UpdateDumpConfig(&newCfg)
	if err := service.InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService failed: %v", err)
	}
	service.InitOOMDumpService()

	_ = service.OOMDump.HandleDumpCallback(context.Background(), &model.DumpCallbackRequest{
		Cluster: "DEV", Namespace: "ns-a", PodName: "p-dev", ServiceName: "svc",
		ObjectName: "clusters/DEV/ns-a/svc/p-dev/d1.hprof", FileName: "d1.hprof", Timestamp: 1700000100,
	})
	_ = service.OOMDump.HandleDumpCallback(context.Background(), &model.DumpCallbackRequest{
		Cluster: "PROD", Namespace: "ns-a", PodName: "p-prod", ServiceName: "svc",
		ObjectName: "clusters/PROD/ns-a/svc/p-prod/d2.hprof", FileName: "d2.hprof", Timestamp: 1700000200,
	})
	_ = service.OOMDump.HandleDumpCallback(context.Background(), &model.DumpCallbackRequest{
		Namespace: "ns-a", PodName: "p-leg", ServiceName: "svc",
		ObjectName: "ns-a/svc/p-leg/legacy.hprof", FileName: "legacy.hprof", Timestamp: 1700000300,
	})
	devRec := service.OOMDump.GetRecordByObjectName(context.Background(), "clusters/DEV/ns-a/svc/p-dev/d1.hprof")
	prodRec := service.OOMDump.GetRecordByObjectName(context.Background(), "clusters/PROD/ns-a/svc/p-prod/d2.hprof")
	if devRec == nil || devRec.Cluster != "DEV" || prodRec == nil || prodRec.Cluster != "PROD" {
		t.Fatalf("GetRecordByObjectName cluster attribution failed: dev=%+v prod=%+v", devRec, prodRec)
	}

	devNSUser := makeCtrlPrincipal("u-dev-ns", "dev-ns", false, map[string]*store.ClusterGrant{
		"DEV": {NamespacePermissions: map[string][]string{"ns-a": {"oom.read", "oom.download", "oom.manage"}}},
	})
	devReadOnlyOOM := makeCtrlPrincipal("u-dev-ro", "dev-ro", false, map[string]*store.ClusterGrant{
		"DEV": {NamespacePermissions: map[string][]string{"ns-a": {"oom.read"}}},
	})
	devClusterAdmin := makeCtrlPrincipal("u-dev-adm", "dev-adm", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"oom.read", "oom.manage", "oom.download"}},
	})
	tstAllNSManage := makeCtrlPrincipal("u-tst-allns", "tst-allns", false, map[string]*store.ClusterGrant{
		"TST-1": {AllNamespaces: true, AllNamespacePermissions: []string{"oom.manage"}, NamespacePermissions: map[string][]string{"*": {"oom.manage"}}},
	})
	super := makeCtrlPrincipal("u-super", "super", true, nil)

	// Spoofing ?cluster=DEV against PROD object or legacy unattributed object -> 403 for restricted users
	for _, target := range []string{
		"/api/k8s/dump/url?cluster=DEV&object_name=clusters/PROD/ns-a/svc/p-prod/d2.hprof",
		"/api/k8s/dump/url?cluster=DEV&object_name=ns-a/svc/p-leg/legacy.hprof",
	} {
		if w := performRBACRequest(devNSUser, false, http.MethodGet, target, "", OOMDump.GetPresignedURL); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for GetPresignedURL %s, got %d body=%s", target, w.Code, w.Body.String())
		}
	}
	for _, target := range []string{
		"/api/k8s/dump/download?cluster=DEV&object_name=clusters/PROD/ns-a/svc/p-prod/d2.hprof",
		"/api/k8s/dump/download?cluster=DEV&object_name=ns-a/svc/p-leg/legacy.hprof",
	} {
		if w := performRBACRequest(devNSUser, false, http.MethodGet, target, "", OOMDump.DownloadDump); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for DownloadDump %s, got %d", target, w.Code)
		}
	}
	for _, target := range []string{
		"/api/k8s/dump/del?cluster=DEV&object_name=clusters/PROD/ns-a/svc/p-prod/d2.hprof",
		"/api/k8s/dump/del?cluster=DEV&object_name=ns-a/svc/p-leg/legacy.hprof",
	} {
		if w := performRBACRequest(devNSUser, false, http.MethodDelete, target, "", OOMDump.DeleteDump); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for DeleteDump %s, got %d", target, w.Code)
		}
	}
	// Super-admin CAN still access legacy unattributed dumps
	if w := performRBACRequest(super, false, http.MethodGet, "/api/k8s/dump/url?object_name=ns-a/svc/p-leg/legacy.hprof", "", OOMDump.GetPresignedURL); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for super-admin on legacy dump URL, got %d body=%s", w.Code, w.Body.String())
	}
	// Authorized DEV user CAN access DEV object
	if w := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/url?cluster=DEV&object_name=clusters/DEV/ns-a/svc/p-dev/d1.hprof", "", OOMDump.GetPresignedURL); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized DEV dump URL, got %d body=%s", w.Code, w.Body.String())
	}

	// GetDumpStatus MUST NOT allow ?cluster=DEV to override PROD record.Cluster
	if w := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/status?cluster=DEV&dump_id="+prodRec.ID, "", OOMDump.GetDumpStatus); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when ?cluster=DEV spoofs PROD dump_id in GetDumpStatus, got %d", w.Code)
	}
	if w := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/status?dump_id="+prodRec.ID, "", OOMDump.GetDumpStatus); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when accessing PROD dump_id without ?cluster= as DEV user, got %d", w.Code)
	}
	if w := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/status?dump_id="+devRec.ID, "", OOMDump.GetDumpStatus); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized DEV GetDumpStatus, got %d", w.Code)
	}

	// ListDumpRecords & ListDumps: isolate DEV from PROD & legacy; strip DownloadURL when oom.download absent
	wRecs := performRBACRequest(devReadOnlyOOM, false, http.MethodGet, "/api/k8s/dump/records?cluster=DEV", "", OOMDump.ListDumpRecords)
	if wRecs.Code != http.StatusOK || !strings.Contains(wRecs.Body.String(), "d1.hprof") || strings.Contains(wRecs.Body.String(), "d2.hprof") || strings.Contains(wRecs.Body.String(), "legacy.hprof") {
		t.Fatalf("ListDumpRecords leaked foreign/legacy record: status=%d body=%s", wRecs.Code, wRecs.Body.String())
	}
	wListMinIO := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/list?cluster=DEV", "", OOMDump.ListDumps)
	if wListMinIO.Code != http.StatusOK || !strings.Contains(wListMinIO.Body.String(), "d1.hprof") || strings.Contains(wListMinIO.Body.String(), "d2.hprof") || strings.Contains(wListMinIO.Body.String(), "legacy.hprof") {
		t.Fatalf("ListDumps leaked foreign/legacy object: status=%d body=%s", wListMinIO.Code, wListMinIO.Body.String())
	}

	// DumpCallback rejects mismatch & stores normalized Cluster
	if w := performRBACRequest(devNSUser, false, http.MethodPost, "/api/k8s/dump/callback?cluster=DEV",
		`{"namespace":"ns-a","pod_name":"p-prod","service_name":"svc","object_name":"clusters/PROD/ns-a/svc/p-prod/d3.hprof","file_name":"d3.hprof","timestamp":1700000400}`,
		OOMDump.DumpCallback); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on DumpCallback cluster mismatch, got %d", w.Code)
	}

	// cluster-admin lockout fixed on read/diagnostic endpoints; process-global mutations guarded by default cluster
	if w := performRBACRequest(devClusterAdmin, false, http.MethodGet, "/api/k8s/dump/config?cluster=DEV", "", OOMDump.GetDumpConfig); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on GetDumpConfig for DEV cluster-admin, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(devClusterAdmin, false, http.MethodGet, "/api/k8s/dump/test?cluster=DEV", "", OOMDump.TestMinIOConnection); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on TestMinIOConnection for DEV cluster-admin, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(devNSUser, false, http.MethodGet, "/api/k8s/dump/config?cluster=DEV", "", OOMDump.GetDumpConfig); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GetDumpConfig for narrow namespace-only user, got %d", w.Code)
	}
	// Non-default-cluster cluster-admin cannot mutate process-global dump config / auto-dump / global cleanup
	for _, tc := range []struct {
		method  string
		target  string
		body    string
		handler gin.HandlerFunc
	}{
		{http.MethodPut, "/api/k8s/dump/config?cluster=DEV", `{"retention_days":7}`, OOMDump.UpdateDumpConfig},
		{http.MethodPost, "/api/k8s/dump/cleanup?cluster=DEV", "", OOMDump.CleanupOldDumps},
		{http.MethodPost, "/api/k8s/dump/autodump/start?cluster=DEV", "", OOMDump.StartAutoDump},
		{http.MethodPost, "/api/k8s/dump/autodump/stop?cluster=DEV", "", OOMDump.StopAutoDump},
	} {
		if w := performRBACRequest(devClusterAdmin, false, tc.method, tc.target, tc.body, tc.handler); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on global mutation %s for non-default DEV cluster-admin, got %d", tc.target, w.Code)
		}
	}
	// Default-cluster (TST-1) all-NS oom.manage user passes global RBAC (CleanupOldDumps returns 200)
	if w := performRBACRequest(tstAllNSManage, false, http.MethodPost, "/api/k8s/dump/cleanup?cluster=TST-1", "", OOMDump.CleanupOldDumps); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on CleanupOldDumps for TST-1 all-NS oom.manage user, got %d body=%s", w.Code, w.Body.String())
	}
}

func setupHardeningApmService(t *testing.T, chConn service.ApmClickHouseConn) (*service.ApmDatasourceStore, *service.ApmService) {
	t.Helper()
	fakeCS := kubefake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "ns-a"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "api:v1"}}},
				},
			},
		},
	)
	baseCfg := &config.ApmConfig{
		ClickHouseAddr:     "env-ch.internal:9000",
		ClickHouseDatabase: "default",
		ClickHousePassword: "EnvSecretPassword!",
		MetricsEndpoint:    "http://env-prom.internal:9090",
	}
	baseCfg.ApplyApmDefaults()

	dsStore := service.NewApmDatasourceStore(func() kubernetes.Interface { return fakeCS }, "default", filepath.Join(t.TempDir(), "apm_ds.json"))
	t.Cleanup(dsStore.UnregisterHA)

	mr := service.NewApmMetricsResolver(baseCfg, dsStore, func(string) (kubernetes.Interface, error) { return fakeCS, nil })
	mr.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFnCtrl(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(`{"status":"success","data":{"resultType":"vector","result":[]}}`)),
				Request:    req,
			}, nil
		}),
	})
	chr := service.NewApmClickHouseResolver(baseCfg, dsStore, func(string) (kubernetes.Interface, error) { return fakeCS, nil }, nil)
	if chConn != nil {
		chr.SetOpenConnForTest(func(*clickhouse.Options) (service.ApmClickHouseConn, error) { return chConn, nil })
	}
	wb := service.NewApmWorldBuilder(mr, func(string) (kubernetes.Interface, error) { return fakeCS, nil })
	svc := service.NewApmService(baseCfg, dsStore, mr, chr, wb)
	savedApm, savedCoroot := service.ApmSvc, service.CorootSvc
	service.ApmSvc, service.CorootSvc = svc, svc
	t.Cleanup(func() {
		svc.Close()
		service.ApmSvc, service.CorootSvc = savedApm, savedCoroot
	})
	return dsStore, svc
}

func TestFinding8_ApmScopeAndTestSettingsAuthz(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")
	dsStore, _ := setupHardeningApmService(t, &ctrlFakeCHConn{})

	_ = dsStore.Upsert(service.UpsertApmDatasourceInput{
		Scope:           "default",
		ClickHouseAddr:  "default-ch.internal:9000",
		MetricsEndpoint: "http://default-vm:8481/select/0/prometheus",
	})
	_ = dsStore.Upsert(service.UpsertApmDatasourceInput{
		Scope:          "cluster",
		Cluster:        "DEV",
		ClickHouseAddr: "dev-ch.internal:9000",
	})
	_ = dsStore.Upsert(service.UpsertApmDatasourceInput{
		Scope:          "cluster",
		Cluster:        "PROD",
		ClickHouseAddr: "prod-ch.internal:9000",
	})

	devAdmin := makeCtrlPrincipal("u-dev-apm", "dev-apm", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"monitor.observability.read", "monitor.observability.write"}},
	})
	platAgentAdmin := makePlatformPrincipal("u-plat-apm", "plat-apm", []string{"agent.settings.manage"}, nil)

	// DEV-only cluster-admin CANNOT mutate default/global scope or test default scope or probe PROD
	for _, body := range []string{
		`{"scope":"default","clickhouseAddr":"evil:9000"}`,
		`{"scope":"global","clickhouseAddr":"evil:9000"}`,
		`{"scope":"","clickhouseAddr":"evil:9000"}`,
		`{"scope":"cluster","cluster":"PROD","clickhouseAddr":"evil:9000"}`,
	} {
		if w := performRBACRequest(devAdmin, false, http.MethodPut, "/api/k8s/apm/settings?cluster=DEV", body, Coroot.UpsertSettings); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on UpsertSettings %s for DEV user, got %d body=%s", body, w.Code, w.Body.String())
		}
	}
	for _, target := range []string{
		"/api/k8s/apm/settings?scope=default",
		"/api/k8s/apm/settings?scope=global",
		"/api/k8s/apm/settings?scope=cluster&cluster=PROD",
		"/api/k8s/apm/settings?scope=cluster&cluster=DEV&status_cluster=PROD",
	} {
		if w := performRBACRequest(devAdmin, false, http.MethodDelete, target, "", Coroot.DeleteSettings); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on DeleteSettings %s for DEV user, got %d body=%s", target, w.Code, w.Body.String())
		}
	}
	for _, tc := range []struct {
		target string
		body   string
	}{
		{"/api/k8s/apm/settings/test?cluster=DEV", `{"scope":"default","clickhouseAddr":"evil:9000"}`},
		{"/api/k8s/apm/settings/test?cluster=DEV", `{"scope":"global","clickhouseAddr":"evil:9000"}`},
		{"/api/k8s/apm/settings/test?cluster=DEV", `{"scope":"cluster","cluster":"PROD","clickhouseAddr":"evil:9000"}`},
		{"/api/k8s/apm/settings/test?cluster=DEV", `{"scope":"cluster","cluster":"DEV","targetCluster":"PROD","clickhouseAddr":"evil:9000"}`},
	} {
		if w := performRBACRequest(devAdmin, false, http.MethodPost, tc.target, tc.body, Coroot.TestSettings); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on TestSettings %s %s for DEV user, got %d body=%s", tc.target, tc.body, w.Code, w.Body.String())
		}
	}

	// GetSettings & UpsertSettings(scope=cluster, DEV) filter Clusters & redact Default/EnvFallback
	if w := performRBACRequest(devAdmin, false, http.MethodGet, "/api/k8s/apm/settings", "", Coroot.GetSettings); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GetSettings without ?cluster= for DEV-only user, got %d", w.Code)
	}
	wGetDev := performRBACRequest(devAdmin, false, http.MethodGet, "/api/k8s/apm/settings?cluster=DEV", "", Coroot.GetSettings)
	if wGetDev.Code != http.StatusOK {
		t.Fatalf("expected 200 on GetSettings ?cluster=DEV, got %d body=%s", wGetDev.Code, wGetDev.Body.String())
	}
	bodyStr := wGetDev.Body.String()
	if !strings.Contains(bodyStr, "dev-ch.internal:9000") ||
		strings.Contains(bodyStr, "prod-ch.internal:9000") ||
		strings.Contains(bodyStr, "default-ch.internal:9000") ||
		strings.Contains(bodyStr, "env-ch.internal:9000") {
		t.Fatalf("GetSettings ?cluster=DEV leaked PROD/Default/EnvFallback endpoints: %s", bodyStr)
	}
	wUpsertDev := performRBACRequest(devAdmin, false, http.MethodPut, "/api/k8s/apm/settings?cluster=DEV",
		`{"scope":"cluster","cluster":"DEV","clickhouseAddr":"dev2-ch.internal:9000"}`, Coroot.UpsertSettings)
	if wUpsertDev.Code != http.StatusOK || strings.Contains(wUpsertDev.Body.String(), "prod-ch.internal:9000") || strings.Contains(wUpsertDev.Body.String(), "default-ch.internal:9000") {
		t.Fatalf("UpsertSettings response leaked PROD/Default: status=%d body=%s", wUpsertDev.Code, wUpsertDev.Body.String())
	}

	// Platform admin (agent.settings.manage) can read/write/test/delete default scope, NOT cluster=DEV
	if w := performRBACRequest(platAgentAdmin, false, http.MethodGet, "/api/k8s/apm/settings", "", Coroot.GetSettings); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for platform agent.settings.manage on GetSettings default, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(platAgentAdmin, false, http.MethodPut, "/api/k8s/apm/settings", `{"scope":"global","clickhouseAddr":"def2-ch.internal:9000"}`, Coroot.UpsertSettings); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for platform agent.settings.manage on UpsertSettings global, got %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequest(platAgentAdmin, false, http.MethodPut, "/api/k8s/apm/settings", `{"scope":"cluster","cluster":"DEV","clickhouseAddr":"x:9000"}`, Coroot.UpsertSettings); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for platform-only agent.settings.manage mutating cluster=DEV, got %d", w.Code)
	}
}

type mixedTraceCHConn struct {
	ctrlFakeCHConn
	onlyForeign bool
}

func (m *mixedTraceCHConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	now := time.Now().UTC()
	if strings.Contains(query, "ParentSpanId") && strings.Contains(query, "SpanAttributes") {
		if m.onlyForeign {
			return &ctrlFakeCHRows{items: [][]any{
				{
					now, "0123456789abcdef0123456789abcdef", "sb1", "", "GET /secret", "SPAN_KIND_SERVER",
					"svc-b", int64(15_000_000), "STATUS_CODE_ERROR", "",
					map[string]string{"service.name": "svc-b", "k8s.namespace.name": "ns-b"},
					map[string]string{"db.statement": "secret-b-statement"},
					[]time.Time{}, []string{}, []map[string]string{},
				},
			}}, nil
		}
		return &ctrlFakeCHRows{items: [][]any{
			{
				now, "0123456789abcdef0123456789abcdef", "sb1", "", "GET /edge", "SPAN_KIND_SERVER",
				"svc-b", int64(25_000_000), "STATUS_CODE_ERROR", "",
				map[string]string{"service.name": "svc-b", "k8s.namespace.name": "ns-b"},
				map[string]string{"db.statement": "secret-b-statement"},
				[]time.Time{now}, []string{"secret-b-evt"}, []map[string]string{{"leak": "secret-b"}},
			},
			{
				now.Add(5 * time.Millisecond), "0123456789abcdef0123456789abcdef", "sa1", "sb1", "GET /ok", "SPAN_KIND_SERVER",
				"svc-a", int64(10_000_000), "STATUS_CODE_OK", "",
				map[string]string{"service.name": "svc-a", "k8s.namespace.name": "ns-a"},
				map[string]string{"http.route": "/ok"},
				[]time.Time{}, []string{}, []map[string]string{},
			},
		}}, nil
	}
	return m.ctrlFakeCHConn.Query(ctx, query, args...)
}

func TestFindingP2_1_ApmClusterMismatchAndTraceNamespaceIsolation(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	chConn := &mixedTraceCHConn{}
	setupHardeningApmService(t, chConn)

	nsUser := makeCtrlPrincipal("u-ns-apm", "ns-apm", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"ns-a": {"workload.read"}}},
	})

	// 1. Cluster mismatch & unregistered cluster non-collapse across all 4 app endpoints
	for _, fn := range []gin.HandlerFunc{
		Coroot.ApplicationDetail,
		Coroot.ApplicationProfiling,
		Coroot.ApplicationTracing,
		Coroot.ApplicationTraceDetail,
	} {
		if w := performRBACRequest(nsUser, false, http.MethodGet,
			"/api/k8s/apm/app?cluster=DEV&app_id=PROD:ns-a:Deployment:api&trace_id=0123456789abcdef0123456789abcdef",
			"", fn); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on cluster!=appCluster mismatch, got %d body=%s", w.Code, w.Body.String())
		}
		if w := performRBACRequest(nsUser, false, http.MethodGet,
			"/api/k8s/apm/app?cluster=BOGUS&app_id=BOGUS:ns-a:Deployment:api&trace_id=0123456789abcdef0123456789abcdef",
			"", fn); w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on unregistered cluster BOGUS (must not collapse to TST-1), got %d body=%s", w.Code, w.Body.String())
		}
	}

	// 2. ApplicationTraceDetail strips foreign ns-b spans/attrs/services completely
	wMixed := performRBACRequest(nsUser, false, http.MethodGet,
		"/api/k8s/apm/application/tracing/detail?cluster=TST-1&app_id=TST-1:ns-a:Deployment:api&trace_id=0123456789abcdef0123456789abcdef",
		"", Coroot.ApplicationTraceDetail)
	if wMixed.Code != http.StatusOK {
		t.Fatalf("expected 200 on mixed trace with ns-a access, got %d body=%s", wMixed.Code, wMixed.Body.String())
	}
	mixedBody := wMixed.Body.String()
	if strings.Contains(mixedBody, "ns-b") || strings.Contains(mixedBody, "secret-b") || strings.Contains(mixedBody, "svc-b") || !strings.Contains(mixedBody, "svc-a") {
		t.Fatalf("ApplicationTraceDetail leaked foreign ns-b span/service/attribute data: %s", mixedBody)
	}

	// 3. When trace contains ONLY ns-b spans -> 403
	chConn.onlyForeign = true
	wForeign := performRBACRequest(nsUser, false, http.MethodGet,
		"/api/k8s/apm/application/tracing/detail?cluster=TST-1&app_id=TST-1:ns-a:Deployment:api&trace_id=0123456789abcdef0123456789abcdef",
		"", Coroot.ApplicationTraceDetail)
	if wForeign.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when trace has only unauthorized ns-b spans, got %d body=%s", wForeign.Code, wForeign.Body.String())
	}

	// 4. FilterApmApplicationDetailByNamespaces & FilterApmTracingByNamespaces unit guarantees
	allow := map[string]struct{}{"ns-a": {}}
	appDetail := service.CorootAppDetailResponse{
		Nodes: []service.CorootMapNode{
			{ID: "TST-1:ns-a:Deployment:api", Namespace: "ns-a"},
			{ID: "TST-1:ns-b:Deployment:secret", Namespace: "ns-b"},
		},
		Edges: []service.CorootMapEdge{
			{Source: "TST-1:ns-a:Deployment:api", Target: "TST-1:ns-b:Deployment:secret"},
		},
		Reports: []service.CorootAppReport{{
			Widgets: []service.CorootReportWidget{{
				Table: &service.CorootTableWidget{
					Rows: []service.CorootTableRow{
						{Cells: []service.CorootTableCell{{AppID: "TST-1:ns-a:Deployment:api"}}},
						{Cells: []service.CorootTableCell{{AppID: "TST-1:ns-b:Deployment:secret"}}},
					},
				},
			}},
		}},
	}
	service.FilterApmApplicationDetailByNamespaces(&appDetail, allow)
	if len(appDetail.Nodes) != 1 || len(appDetail.Edges) != 0 || len(appDetail.Reports[0].Widgets[0].Table.Rows) != 1 {
		t.Fatalf("FilterApmApplicationDetailByNamespaces failed to strip foreign ns-b nodes/edges/rows: %+v", appDetail)
	}

	appTracing := service.CorootAppTracingResponse{
		CorootTracesListResponse: service.CorootTracesListResponse{
			Services: []string{"ns-a/api", "/k8s/ns-b/pod-1/c1"},
			Items: []service.CorootTraceListItem{
				{
					TraceID:       "t1",
					Service:       "ns-a/api",
					K8sNamespace:  "ns-a",
					Client:        "/k8s/ns-b/client-1/c",
					TargetService: "ns-a/api",
					Services:      []string{"ns-a/api", "/k8s/ns-b/db/c"},
					Attributes:    map[string]string{"k8s.namespace.name": "ns-a"},
				},
				{
					TraceID:      "t2",
					Service:      "ns-b/secret",
					K8sNamespace: "ns-b",
					Attributes:   map[string]string{"container.id": "/k8s/ns-b/pod/c"},
				},
			},
			Total: 2,
		},
	}
	service.FilterApmTracingByNamespaces(&appTracing, "ns-a", allow)
	if len(appTracing.Items) != 1 || appTracing.Items[0].TraceID != "t1" || appTracing.Items[0].Client != "" || len(appTracing.Items[0].Services) != 1 || len(appTracing.Services) != 1 {
		t.Fatalf("FilterApmTracingByNamespaces leaked foreign ns-b item/service: %+v", appTracing)
	}
}

// TestRoutePolicies_EndToEnd_APM_DumpTest 通过完整 middle.TokenAuth() + Router.InitApiRouter(r)
// 验证 APM/Coroot settings (AltPlatformPerms) 与 /api/k8s/dump/test (oom.manage) 路由级与控制器级协同生效。
func TestRoutePolicies_EndToEnd_APM_DumpTest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDomainScopingClusters(t, "TST-1", "DEV")
	setupHardeningApmService(t, &ctrlFakeCHConn{})

	savedAgent := service.Agent
	savedRT := service.GetHARuntime()
	savedWH := config.GetWebhookConfig()
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedRT)
		config.SetWebhookConfig(savedWH)
	})

	service.InitAgentService(&config.AgentConfig{Enabled: true, SidecarURL: "http://127.0.0.1:19192"})
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	repo := newCtrlMemIAMRepo()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: repo})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})

	createUserAndToken := func(username string, bindings []store.UserRoleBinding) string {
		u := &store.UserRecord{
			UserSummary:  store.UserSummary{Username: username, DisplayName: username, Status: store.UserStatusActive, TokenVersion: 1},
			PasswordHash: "hash",
		}
		if err := repo.CreateUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
		if len(bindings) > 0 {
			if err := repo.ReplaceUserBindings(context.Background(), u.ID, bindings); err != nil {
				t.Fatal(err)
			}
			u, _ = repo.GetUserByID(context.Background(), u.ID)
		}
		tok, _, err := service.CreateSessionForUser(context.Background(), u, "127.0.0.1", "e2e-test")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	if err := repo.CreateRole(context.Background(), &store.Role{
		ID: "role-e2e-agent-cfg", Code: "e2e_agent_cfg", Name: "AgentCfg",
		ScopeLevel: store.ScopePlatform, Permissions: []string{"agent.settings.manage"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRole(context.Background(), &store.Role{
		ID: "role-e2e-oom-read", Code: "e2e_oom_read", Name: "OOMRead",
		ScopeLevel: store.ScopeCluster, Permissions: []string{"oom.read"},
	}); err != nil {
		t.Fatal(err)
	}

	devAdminTok := createUserAndToken("e2e-dev-admin", []store.UserRoleBinding{
		{RoleID: "role-cluster-admin", ScopeType: store.ScopeCluster, Cluster: "DEV", AllNamespaces: true},
	})
	platAgentTok := createUserAndToken("e2e-plat-agent", []store.UserRoleBinding{
		{RoleID: "role-e2e-agent-cfg", ScopeType: store.ScopePlatform},
	})
	devOOMReadTok := createUserAndToken("e2e-dev-oom-ro", []store.UserRoleBinding{
		{RoleID: "role-e2e-oom-read", ScopeType: store.ScopeCluster, Cluster: "DEV", AllNamespaces: false},
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// 0. AllowAnyCluster:false routes stay pinned to the default cluster: DEV-only cluster-admin is rejected
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/grafana/status", devAdminTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for DEV-only user on grafana status, got %d (%s)", w.Code, w.Body.String())
	}

	// 1. APM / Coroot settings (AltPlatformPerms: ["agent.settings.manage"]): platform agent.settings.manage allowed on default, denied on cluster=DEV
	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodGet, "/api/k8s/apm/settings", "", http.StatusOK},
		{http.MethodPut, "/api/k8s/apm/settings", `{"scope":"default","clickhouseAddr":"e2e-ch:9000"}`, http.StatusOK},
		{http.MethodPost, "/api/k8s/apm/settings/test", `{"scope":"default","clickhouseAddr":"e2e-ch:9000"}`, http.StatusOK},
		{http.MethodDelete, "/api/k8s/apm/settings?scope=default", "", http.StatusOK},
		{http.MethodPut, "/api/k8s/coroot/settings", `{"scope":"global","clickhouseAddr":"e2e-ch2:9000"}`, http.StatusOK},
		{http.MethodPut, "/api/k8s/apm/settings", `{"scope":"cluster","cluster":"DEV","clickhouseAddr":"evil:9000"}`, http.StatusForbidden},
	} {
		if w := doJSONReq(r, tc.method, tc.path, platAgentTok, tc.body); w.Code != tc.want {
			t.Fatalf("%s %s with agent.settings.manage: got %d, want %d (%s)", tc.method, tc.path, w.Code, tc.want, w.Body.String())
		}
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/apm/settings", devAdminTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GET /api/k8s/apm/settings without ?cluster=DEV for DEV-only admin, got %d", w.Code)
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/apm/settings?cluster=DEV", devAdminTok, ""); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /api/k8s/apm/settings?cluster=DEV for DEV admin, got %d (%s)", w.Code, w.Body.String())
	}

	// 2. GET /api/k8s/dump/test requires oom.manage (oom.read denied 403; DEV cluster-admin all_namespaces=true allowed 200)
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/dump/test?cluster=DEV", devOOMReadTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for oom.read on GET /api/k8s/dump/test, got %d (%s)", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodGet, "/api/k8s/dump/test?cluster=DEV", devAdminTok, ""); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for DEV cluster-admin on GET /api/k8s/dump/test, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestHostSFTPControllerPropagatesRealAuditActor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedHosts := service.Hosts
	savedAudit := service.HostAudit
	savedRT := service.GetHARuntime()
	savedWH := config.GetWebhookConfig()
	t.Cleanup(func() {
		service.Hosts = savedHosts
		service.HostAudit = savedAudit
		service.SetHARuntime(savedRT)
		config.SetWebhookConfig(savedWH)
	})

	// Minimal in-process SSH server accepting exec requests with exit-status 0
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	sshCfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if string(pass) == "ctrlpass" {
				return nil, nil
			}
			return nil, fmt.Errorf("bad pass")
		},
	}
	sshCfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				_, chans, reqs, serr := ssh.NewServerConn(nc, sshCfg)
				if serr != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					ch, requests, cerr := newChan.Accept()
					if cerr != nil {
						continue
					}
					go func(in <-chan *ssh.Request) {
						for req := range in {
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
							if req.Type == "exec" {
								_, _ = io.Copy(io.Discard, ch)
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: 0}))
								_ = ch.Close()
							}
						}
					}(requests)
				}
			}(conn)
		}
	}()

	tmpDir := t.TempDir()
	hs, err := service.NewHostStore(filepath.Join(tmpDir, "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	auditLog := service.NewHostAuditLog(filepath.Join(tmpDir, "host_audit.jsonl"))
	service.Hosts = hs
	service.HostAudit = auditLog

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	portNum, _ := strconv.Atoi(portStr)
	h, err := hs.CreateHost(service.HostAsset{
		Name: "ctrl-host", IP: "127.0.0.1", Port: portNum, Group: "default",
		AuthMode: "inline", Username: "root", AuthType: "password", Password: "ctrlpass",
	})
	if err != nil {
		t.Fatal(err)
	}

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	repo := newCtrlMemIAMRepo()
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: repo})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})

	if err := repo.CreateRole(context.Background(), &store.Role{
		ID: "role-ctrl-sftp", Code: "ctrl_sftp", Name: "CtrlSFTP",
		ScopeLevel: store.ScopePlatform, Permissions: []string{"host.read", "host.sftp.write"},
	}); err != nil {
		t.Fatal(err)
	}
	u := &store.UserRecord{
		UserSummary:  store.UserSummary{Username: "sftp-ops", DisplayName: "SFTP Ops", Status: store.UserStatusActive, TokenVersion: 1},
		PasswordHash: "hash",
	}
	if err := repo.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceUserBindings(context.Background(), u.ID, []store.UserRoleBinding{{RoleID: "role-ctrl-sftp", ScopeType: store.ScopePlatform}}); err != nil {
		t.Fatal(err)
	}
	u, _ = repo.GetUserByID(context.Background(), u.ID)
	tok, _, err := service.CreateSessionForUser(context.Background(), u, "127.0.0.1", "ctrl-test")
	if err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	base := "/api/k8s/hosts/" + h.ID + "/sftp"
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, base + "/mkdir", `{"path":"/tmp/d1"}`},
		{http.MethodPost, base + "/write", `{"path":"/tmp/d1/f.txt","content":"hello"}`},
		{http.MethodPost, base + "/rename", `{"old_path":"/tmp/d1/f.txt","new_path":"/tmp/d1/f2.txt"}`},
		{http.MethodDelete, base + "/remove?path=/tmp/d1/f2.txt", ""},
	} {
		if w := doJSONReq(r, tc.method, tc.path, tok, tc.body); w.Code != http.StatusOK {
			t.Fatalf("%s %s failed: %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// Also verify multipart SftpUploadFile propagates real userID/actor
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	_ = mw.WriteField("path", "/tmp/d1")
	fw, _ := mw.CreateFormFile("file", "up.txt")
	_, _ = io.WriteString(fw, "upload-data")
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, base+"/upload", &mbuf)
	upReq.Header.Set("Authorization", "Bearer "+tok)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	r.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("POST %s/upload failed: %d (%s)", base, upRec.Code, upRec.Body.String())
	}

	_, entries := auditLog.List("", h.ID, "", "", 1, 20)
	seen := make(map[string]bool)
	for _, e := range entries {
		if e.UserID != u.ID || e.Actor != "sftp-ops" {
			t.Fatalf("expected controller SFTP audit UserID=%s Actor=sftp-ops, got %+v", u.ID, e)
		}
		seen[e.Action] = true
	}
	for _, act := range []string{"sftp_mkdir", "sftp_write", "sftp_rename", "sftp_delete", "sftp_upload"} {
		if !seen[act] {
			t.Fatalf("missing audited SFTP action %q in %+v", act, entries)
		}
	}
}
