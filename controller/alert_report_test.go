package controller

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// setupReportRouter 装配分诊报告路由与真实存储（不启动 worker，任务停在 running）
func setupReportRouter(t *testing.T) *gin.Engine {
	t.Helper()
	providers, err := service.NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := providers.Create(service.AgentProvider{Template: service.AgentTemplateDeepseek, APIKey: "sk-controller-test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := providers.UpdateSettings(service.AgentSceneSettings{
		Investigate:        service.AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-flash", Effort: service.AgentEffortHigh},
		InvestigateEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	reports, err := service.NewAgentAlertReportStore(filepath.Join(t.TempDir(), "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.AgentInvest = service.NewAgentInvestigator(&service.AgentService{Providers: providers}, reports, time.Minute, 0)
	t.Cleanup(func() { service.AgentInvest = nil })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/alerts/reports", AlertReports.ListReports)
	r.GET("/api/alerts/reports/lookup", AlertReports.LookupReport)
	r.GET("/api/alerts/reports/:id", AlertReports.GetReport)
	r.POST("/api/alerts/reports", AlertReports.CreateReport)
	return r
}

func doJSON(t *testing.T, r *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应非 JSON: %v body=%s", err, w.Body.String())
	}
	return w.Code, out
}

func TestAlertReportAPIFlow(t *testing.T) {
	r := setupReportRouter(t)

	// 手动触发
	code, resp := doJSON(t, r, "POST", "/api/alerts/reports",
		`{"labels":{"alertname":"HighErrorRate","severity":"critical","instance":"10.0.0.1:80"},"annotations":{"summary":"错误率超阈值"},"starts_at":"2026-08-19T09:00:00+08:00"}`)
	if code != http.StatusOK {
		t.Fatalf("触发分诊失败: %d %v", code, resp)
	}
	data := resp["data"].(map[string]any)
	if data["status"] != service.AlertReportRunning || data["alertname"] != "HighErrorRate" {
		t.Fatalf("报告字段不符: %v", data)
	}
	if data["starts_at"] != "2026-08-19T01:00:00Z" {
		t.Fatalf("starts_at 应归一 UTC: %v", data["starts_at"])
	}
	fp, id := data["fingerprint"].(string), data["id"].(string)

	// 列表（摘要不含 report_md 键）
	code, resp = doJSON(t, r, "GET", "/api/alerts/reports", "")
	if code != http.StatusOK {
		t.Fatalf("列表失败: %d", code)
	}
	listData := resp["data"].(map[string]any)
	if listData["total"].(float64) != 1 {
		t.Fatalf("列表总数不符: %v", listData)
	}
	item := listData["items"].([]any)[0].(map[string]any)
	if _, hasMD := item["report_md"]; hasMD {
		t.Fatal("列表摘要不应含 report_md")
	}

	// lookup：同键不同时区格式应命中
	code, resp = doJSON(t, r, "GET", "/api/alerts/reports/lookup?fingerprint="+fp+"&starts_at=2026-08-19T01:00:00Z", "")
	if code != http.StatusOK || resp["data"] == nil {
		t.Fatalf("lookup 应命中: %d %v", code, resp)
	}
	// lookup 未命中 → data 为 null
	code, resp = doJSON(t, r, "GET", "/api/alerts/reports/lookup?fingerprint=0000000000000000&starts_at=2026-08-19T01:00:00Z", "")
	if code != http.StatusOK || resp["data"] != nil {
		t.Fatalf("lookup 未命中应返回 null: %d %v", code, resp)
	}
	// lookup 缺参数 → 400
	if code, _ = doJSON(t, r, "GET", "/api/alerts/reports/lookup?fingerprint="+fp, ""); code != http.StatusBadRequest {
		t.Fatalf("缺参数应 400: %d", code)
	}

	// 详情
	code, resp = doJSON(t, r, "GET", "/api/alerts/reports/"+id, "")
	if code != http.StatusOK || resp["data"].(map[string]any)["id"] != id {
		t.Fatalf("详情失败: %d %v", code, resp)
	}
	if code, _ = doJSON(t, r, "GET", "/api/alerts/reports/r-nope", ""); code != http.StatusNotFound {
		t.Fatalf("不存在应 404: %d", code)
	}
}

func TestAlertReportAPIValidation(t *testing.T) {
	r := setupReportRouter(t)
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports", `{invalid`); code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400: %d", code)
	}
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports", `{"labels":{}}`); code != http.StatusBadRequest {
		t.Fatalf("缺 alertname 应 400: %d", code)
	}
	body := `{"labels":{"alertname":"A"},"starts_at":"not-a-time"}`
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports", body); code != http.StatusBadRequest {
		t.Fatalf("非法 starts_at 应 400: %d", code)
	}
}

// 执行器未初始化 → 503
func TestAlertReportAPIUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service.AgentInvest = nil
	r := gin.New()
	r.GET("/api/alerts/reports", AlertReports.ListReports)
	r.GET("/api/alerts/reports/:id/pdf", AlertReports.DownloadReportPDF)
	r.POST("/api/alerts/reports", AlertReports.CreateReport)
	if code, _ := doJSON(t, r, "GET", "/api/alerts/reports", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("未初始化应 503: %d", code)
	}
	if code, _ := doJSON(t, r, "GET", "/api/alerts/reports/any-id/pdf", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("PDF 导出未初始化应 503: %d", code)
	}
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports", `{}`); code != http.StatusServiceUnavailable {
		t.Fatalf("未初始化应 503: %d", code)
	}
}

// 删除端点：running 400 / done 200 / 重复删 400；批量按状态；列表带生命周期元信息
func TestAlertReportDeleteAPI(t *testing.T) {
	r := setupReportRouter(t)
	r.DELETE("/api/alerts/reports/:id", AlertReports.DeleteReport)
	r.DELETE("/api/alerts/reports", AlertReports.DeleteReports)

	mk := func(name, startsAt string) string {
		t.Helper()
		code, resp := doJSON(t, r, "POST", "/api/alerts/reports",
			`{"labels":{"alertname":"`+name+`","severity":"warning"},"starts_at":"`+startsAt+`"}`)
		if code != http.StatusOK {
			t.Fatalf("触发失败: %d", code)
		}
		return resp["data"].(map[string]any)["id"].(string)
	}
	runID := mk("Running", "2026-08-19T06:00:00Z")
	doneID := mk("Done", "2026-08-19T06:01:00Z")
	failID := mk("Failed", "2026-08-19T06:02:00Z")
	if err := service.AgentInvest.Reports().Complete(doneID, "s", "p", "m", "high", "md", 1, 2, 0); err != nil {
		t.Fatal(err)
	}
	if err := service.AgentInvest.Reports().Fail(failID, "x"); err != nil {
		t.Fatal(err)
	}

	if code, _ := doJSON(t, r, "DELETE", "/api/alerts/reports/"+runID, ""); code != http.StatusBadRequest {
		t.Fatalf("running 应 400: %d", code)
	}
	if code, resp := doJSON(t, r, "DELETE", "/api/alerts/reports?status=failed", ""); code != http.StatusOK || resp["data"].(map[string]any)["removed"].(float64) != 1 {
		t.Fatalf("按状态删除不符: %d %v", code, resp)
	}
	if code, _ := doJSON(t, r, "DELETE", "/api/alerts/reports?status=running", ""); code != http.StatusBadRequest {
		t.Fatalf("status=running 应 400: %d", code)
	}
	if code, _ := doJSON(t, r, "DELETE", "/api/alerts/reports/"+doneID, ""); code != http.StatusOK {
		t.Fatalf("done 应可删: %d", code)
	}
	if code, _ := doJSON(t, r, "DELETE", "/api/alerts/reports/"+doneID, ""); code != http.StatusBadRequest {
		t.Fatalf("重复删除应 400: %d", code)
	}

	// 列表元信息：retention_hours / max_keep
	code, resp := doJSON(t, r, "GET", "/api/alerts/reports", "")
	if code != http.StatusOK {
		t.Fatal(code)
	}
	data := resp["data"].(map[string]any)
	if data["retention_hours"].(float64) != 720 || data["max_keep"].(float64) != 500 {
		t.Fatalf("生命周期元信息不符: %v", data)
	}
}

// 受控自愈审批端点：404 报告不存在 / 200 reject 写回理由与摘要 / 重复操作或过期 400
func TestAlertReportRemediationActionsAPI(t *testing.T) {
	r := setupReportRouter(t)
	r.POST("/api/alerts/reports/:id/actions/:actionId/approve", AlertReports.ApproveRemediationAction)
	r.POST("/api/alerts/reports/:id/actions/:actionId/reject", AlertReports.RejectRemediationAction)

	// 1. 报告不存在 -> 404
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports/not-exist/actions/act-1/approve", ""); code != http.StatusNotFound {
		t.Fatalf("不存在报告 approve 应返回 404，实际 %d", code)
	}
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports/not-exist/actions/act-1/reject", `{"reason":"test"}`); code != http.StatusNotFound {
		t.Fatalf("不存在报告 reject 应返回 404，实际 %d", code)
	}

	// 2. 创建报告并挂载待批动作卡 + 已过期动作卡
	code, resp := doJSON(t, r, "POST", "/api/alerts/reports",
		`{"labels":{"alertname":"HighLatency","namespace":"default","severity":"warning"},"starts_at":"2026-11-13T01:00:00Z"}`)
	if code != http.StatusOK {
		t.Fatalf("创建报告失败: %d", code)
	}
	reportID := resp["data"].(map[string]any)["id"].(string)
	if err := service.AgentInvest.Reports().Complete(reportID, "s-1", "deepseek", "deepseek-v4", "high", "结论", 10, 20, 0); err != nil {
		t.Fatal(err)
	}

	futureAction := service.RemediationAction{
		ID:            "act-future-1",
		Tool:          "remediate_scale_deployment",
		RiskTier:      "L2",
		Namespace:     "default",
		TargetKind:    "Deployment",
		TargetName:    "order-svc",
		OwnerWorkload: "Deployment/order-svc",
		Summary:       "扩容 Deployment/order-svc (2 -> 3)",
		Reason:        "请求排队延迟升高",
		Status:        service.RemediationStatusPending,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		ExpiresAt:     time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}
	if err := service.AgentInvest.Reports().AppendRemediationAction(reportID, futureAction); err != nil {
		t.Fatal(err)
	}

	// 3. reject 成功 -> 200 且写回 rejected / reject_reason / remediation_summary
	code, resp = doJSON(t, r, "POST", "/api/alerts/reports/"+reportID+"/actions/act-future-1/reject", `{"reason":"当前正在发版窗口，暂缓扩容"}`)
	if code != http.StatusOK {
		t.Fatalf("reject 应返回 200，实际 %d: %v", code, resp)
	}
	data := resp["data"].(map[string]any)
	actData := data["action"].(map[string]any)
	repData := data["report"].(map[string]any)
	if actData["status"] != service.RemediationStatusRejected {
		t.Fatalf("action.status 应为 rejected，实际 %v", actData["status"])
	}
	if actData["reject_reason"] != "当前正在发版窗口，暂缓扩容" {
		t.Fatalf("reject_reason 不符: %v", actData["reject_reason"])
	}
	summary := repData["remediation_summary"].(map[string]any)
	if summary["status"] != service.RemediationStatusRejected {
		t.Fatalf("remediation_summary.status 应为 rejected，实际 %v", summary["status"])
	}

	// 4. 对已拒绝动作重复 reject 或 approve -> 400 且 data 为 nil
	if code, body := doJSON(t, r, "POST", "/api/alerts/reports/"+reportID+"/actions/act-future-1/reject", `{"reason":"again"}`); code != http.StatusBadRequest || body["data"] != nil {
		t.Fatalf("重复 reject 应返回 400 且 data=nil，实际 code=%d body=%+v", code, body)
	}
	if code, body := doJSON(t, r, "POST", "/api/alerts/reports/"+reportID+"/actions/act-future-1/approve", ""); code != http.StatusBadRequest || body["data"] != nil {
		t.Fatalf("对已拒绝动作 approve 应返回 400 且 data=nil，实际 code=%d body=%+v", code, body)
	}

	// 5. 对已过期动作 approve -> 400 且 data 为 nil
	expiredAction := service.RemediationAction{
		ID:            "act-expired-1",
		Tool:          "remediate_delete_pod",
		RiskTier:      "L1",
		Namespace:     "default",
		TargetKind:    "Pod",
		TargetName:    "order-svc-abc",
		OwnerWorkload: "Deployment/order-svc",
		Summary:       "重建异常 Pod",
		Reason:        "CrashLoopBackOff",
		Status:        service.RemediationStatusPending,
		CreatedAt:     time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339),
		ExpiresAt:     time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339),
	}
	if err := service.AgentInvest.Reports().AppendRemediationAction(reportID, expiredAction); err != nil {
		t.Fatal(err)
	}
	if code, body := doJSON(t, r, "POST", "/api/alerts/reports/"+reportID+"/actions/act-expired-1/approve", ""); code != http.StatusBadRequest || body["data"] != nil {
		t.Fatalf("对已过期动作 approve 应返回 400 且 data=nil，实际 code=%d body=%+v", code, body)
	}
}

func setupReportPDFTestEnv(t *testing.T, sidecarURL, sidecarToken string) (*gin.Engine, *service.AgentAlertReportStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	savedAgent := service.Agent
	savedInvest := service.AgentInvest
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.AgentInvest = savedInvest
	})

	dataDir := t.TempDir()
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SessionsFile:        filepath.Join(dataDir, "sessions.json"),
		ProvidersFile:       filepath.Join(dataDir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dataDir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dataDir, "skills.json"),
		AuditFile:           filepath.Join(dataDir, "audit.jsonl"),
		SidecarURL:          sidecarURL,
		SidecarToken:        sidecarToken,
	})
	reports, err := service.NewAgentAlertReportStore(filepath.Join(dataDir, "reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.AgentInvest = service.NewAgentInvestigator(service.Agent, reports, time.Minute, 0)

	r := gin.New()
	r.Use(middle.Cors())
	r.GET("/api/alerts/reports/:id/pdf", AlertReports.DownloadReportPDF)
	return r, reports
}

func TestAlertReportDownloadPDFAPI(t *testing.T) {
	// 1. 404 不存在 / 400 未完成（running）/ 503 Sidecar 未配置
	rNoSidecar, reportsNoSidecar := setupReportPDFTestEnv(t, "", "")
	if code, _ := doJSON(t, rNoSidecar, "GET", "/api/alerts/reports/not-exist/pdf", ""); code != http.StatusNotFound {
		t.Fatalf("不存在报告应返回 404，实际 %d", code)
	}
	runRep, created, err := reportsNoSidecar.Start("fp-run-1", "2026-12-01T09:00:00Z", "RunningAlert", "warning",
		map[string]string{"alertname": "RunningAlert", "severity": "warning"}, nil)
	if err != nil || !created {
		t.Fatalf("创建 running 报告失败: created=%v err=%v", created, err)
	}
	if code, _ := doJSON(t, rNoSidecar, "GET", "/api/alerts/reports/"+runRep.ID+"/pdf", ""); code != http.StatusBadRequest {
		t.Fatalf("running 报告导出 PDF 应返回 400，实际 %d", code)
	}
	if err := reportsNoSidecar.Complete(runRep.ID, "sess-no-sidecar", "deepseek", "deepseek-v4", "high", "### 结论\n服务正常", 1, 2, 0); err != nil {
		t.Fatal(err)
	}
	if code, _ := doJSON(t, rNoSidecar, "GET", "/api/alerts/reports/"+runRep.ID+"/pdf", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("Sidecar 未配置时导出 PDF 应返回 503，实际 %d", code)
	}

	// 2. Sidecar 返回 500 -> 503
	errSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"weasyprint crashed"}`))
	}))
	defer errSidecar.Close()
	rErr, reportsErr := setupReportPDFTestEnv(t, errSidecar.URL, "tok-err")
	errRep, _, err := reportsErr.Start("fp-err-1", "2026-12-01T09:05:00Z", "SidecarErrAlert", "critical",
		map[string]string{"alertname": "SidecarErrAlert", "severity": "critical"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reportsErr.Complete(errRep.ID, "sess-err", "deepseek", "deepseek-v4", "high", "### 结论\n超时", 1, 2, 0); err != nil {
		t.Fatal(err)
	}
	if code, resp := doJSON(t, rErr, "GET", "/api/alerts/reports/"+errRep.ID+"/pdf", ""); code != http.StatusServiceUnavailable || !strings.Contains(resp["msg"].(string), "weasyprint crashed") {
		t.Fatalf("Sidecar 500 应返回 503 并透传错误，实际 code=%d resp=%v", code, resp)
	}

	// 3. 正常 200 导出 + 头校验 + ?include_followups=false 透传校验
	var capturedHTMLs []string
	var capturedAuths []string
	var capturedPaths []string
	okSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capturedPaths = append(capturedPaths, r.URL.Path)
		capturedAuths = append(capturedAuths, r.Header.Get("Authorization"))
		capturedHTMLs = append(capturedHTMLs, string(body))
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n"))
	}))
	defer okSidecar.Close()

	rOK, reportsOK := setupReportPDFTestEnv(t, okSidecar.URL, "pdf-sidecar-secret")
	doneRep, _, err := reportsOK.Start("fp-done-1", "2026-12-01T09:15:00Z", "PodCrashLoop", "critical",
		map[string]string{"alertname": "PodCrashLoop", "severity": "critical", "pod": "api-0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reportsOK.Complete(doneRep.ID, "sess-pdf-ok", "deepseek", "deepseek-v4", "high", "## 根因\n镜像配置错误", 3, 5, 0); err != nil {
		t.Fatal(err)
	}
	if !reportsOK.AddFollowUp("sess-pdf-ok", "FOLLOWUP_APPENDIX_MARKER_XYZ") {
		t.Fatal("AddFollowUp 应命中 sess-pdf-ok")
	}

	// 默认含追问附录
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/alerts/reports/"+doneRep.ID+"/pdf", nil)
	rOK.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("正常导出应返回 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("Content-Type 应为 application/pdf，实际 %q", ct)
	}
	if xcto := w.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("X-Content-Type-Options 应为 nosniff，实际 %q", xcto)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control 应为 no-store，实际 %q", cc)
	}
	cd := w.Header().Get("Content-Disposition")
	if strings.ContainsAny(cd, "\r\n") || !strings.HasPrefix(cd, `attachment; filename="alert-report.pdf"; filename*=UTF-8''`) {
		t.Fatalf("Content-Disposition 格式不符合 RFC 5987 安全要求: %q", cd)
	}
	escapedPart := strings.TrimPrefix(cd, `attachment; filename="alert-report.pdf"; filename*=UTF-8''`)
	if strings.ContainsAny(escapedPart, ";\r\n\"") {
		t.Fatalf("filename*=UTF-8'' 不应包含分隔符或控制字符: %q", escapedPart)
	}
	decodedName, err := url.PathUnescape(escapedPart)
	if err != nil || !strings.HasSuffix(decodedName, ".pdf") {
		t.Fatalf("filename*=UTF-8'' 解码失败或非 .pdf: %q err=%v", decodedName, err)
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("响应体应以 %%PDF- 开头，实际 %q", w.Body.String())
	}

	// ?include_followups=false 剥离追问附录
	wNoFU := httptest.NewRecorder()
	reqNoFU := httptest.NewRequest(http.MethodGet, "/api/alerts/reports/"+doneRep.ID+"/pdf?include_followups=false", nil)
	rOK.ServeHTTP(wNoFU, reqNoFU)
	if wNoFU.Code != http.StatusOK || !bytes.HasPrefix(wNoFU.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("include_followups=false 导出失败: code=%d body=%s", wNoFU.Code, wNoFU.Body.String())
	}

	if len(capturedHTMLs) != 2 {
		t.Fatalf("期望调用 Sidecar 2 次，实际 %d", len(capturedHTMLs))
	}
	if capturedPaths[0] != "/internal/render/pdf" || capturedAuths[0] != "Bearer pdf-sidecar-secret" {
		t.Fatalf("Sidecar 请求路径或鉴权不符: path=%q auth=%q", capturedPaths[0], capturedAuths[0])
	}
	if !strings.Contains(capturedHTMLs[0], "FOLLOWUP_APPENDIX_MARKER_XYZ") {
		t.Fatal("默认导出 HTML 应包含深入追问记录")
	}
	if strings.Contains(capturedHTMLs[1], "FOLLOWUP_APPENDIX_MARKER_XYZ") {
		t.Fatal("include_followups=false 时 HTML 不应包含深入追问记录")
	}
}

func TestAlertReportDownloadPDFRBACAndReadonly(t *testing.T) {
	setupDomainScopingClusters(t, "TST-1", "DEV", "PROD")

	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })
	oldRT := service.GetHARuntime()
	service.SetHARuntime(nil)
	t.Cleanup(func() { service.SetHARuntime(oldRT) })

	okSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4\n%%EOF\n"))
	}))
	defer okSidecar.Close()

	_, reports := setupReportPDFTestEnv(t, okSidecar.URL, "tok")
	repDev, _, err := reports.Start("fp-rbac-dev", "2026-12-01T10:00:00Z", "DevOOM", "critical",
		map[string]string{"cluster": "DEV", "alertname": "DevOOM", "severity": "critical"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reports.Complete(repDev.ID, "s-dev", "deepseek", "deepseek-v4", "high", "结论", 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	repProd, _, err := reports.Start("fp-rbac-prod", "2026-12-01T10:01:00Z", "ProdOOM", "critical",
		map[string]string{"cluster": "PROD", "alertname": "ProdOOM", "severity": "critical"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reports.Complete(repProd.ID, "s-prod", "deepseek", "deepseek-v4", "high", "结论", 1, 1, 0); err != nil {
		t.Fatal(err)
	}

	// 1. 内置只读账号通过 TokenAuth + InitApiRouter 可正常导出 PDF（不得列入 readonlyDeniedGET）
	fullRouter := gin.New()
	fullRouter.Use(middle.TokenAuth())
	Router.InitApiRouter(fullRouter)
	roReq := httptest.NewRequest(http.MethodGet, "/api/alerts/reports/"+repDev.ID+"/pdf", nil)
	roReq.Header.Set("Authorization", "Bearer "+config.ReadonlyToken())
	roW := httptest.NewRecorder()
	fullRouter.ServeHTTP(roW, roReq)
	if roW.Code != http.StatusOK || !bytes.HasPrefix(roW.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("只读账号应可导出 PDF，实际 code=%d body=%s", roW.Code, roW.Body.String())
	}

	// 2. 集群 RBAC 隔离与权限检查
	devReadOnly := makeCtrlPrincipal("u-dev-ro", "dev-ro", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"alert.read"}},
	})
	devNoAlertPerm := makeCtrlPrincipal("u-dev-wk", "dev-wk", false, map[string]*store.ClusterGrant{
		"DEV": {ClusterPermissions: []string{"workload.read"}},
	})

	if w := performRBACRequestWithRoute(devReadOnly, true, http.MethodGet, "/api/alerts/reports/:id/pdf",
		"/api/alerts/reports/"+repDev.ID+"/pdf", "", AlertReports.DownloadReportPDF); w.Code != http.StatusOK {
		t.Fatalf("DEV alert.read 只读用户导出 DEV 报告应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	if w := performRBACRequestWithRoute(devReadOnly, true, http.MethodGet, "/api/alerts/reports/:id/pdf",
		"/api/alerts/reports/"+repDev.ID+"/pdf?cluster=PROD", "", AlertReports.DownloadReportPDF); w.Code != http.StatusForbidden {
		t.Fatalf("请求 cluster 与报告所属集群不一致应 403，实际 %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devReadOnly, true, http.MethodGet, "/api/alerts/reports/:id/pdf",
		"/api/alerts/reports/"+repProd.ID+"/pdf", "", AlertReports.DownloadReportPDF); w.Code != http.StatusForbidden {
		t.Fatalf("DEV 用户跨集群导出 PROD 报告应 403，实际 %d", w.Code)
	}
	if w := performRBACRequestWithRoute(devNoAlertPerm, true, http.MethodGet, "/api/alerts/reports/:id/pdf",
		"/api/alerts/reports/"+repDev.ID+"/pdf", "", AlertReports.DownloadReportPDF); w.Code != http.StatusForbidden {
		t.Fatalf("缺少 alert.read 权限应 403，实际 %d", w.Code)
	}
}
