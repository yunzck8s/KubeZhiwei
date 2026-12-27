package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func withMockWeChatUploadClient(t *testing.T, fn roundTripFunc) {
	t.Helper()
	prev := wechatUploadHTTPClient.Transport
	wechatUploadHTTPClient.Transport = fn
	t.Cleanup(func() {
		wechatUploadHTTPClient.Transport = prev
	})
}

func setupNotifyTestAgentMCP(t *testing.T, cfg *config.AgentConfig) (*AgentService, *mcp.ClientSession) {
	t.Helper()
	if strings.TrimSpace(cfg.MCPToken) == "" {
		cfg.MCPToken = "notify-test-mcp-tok"
	}
	s := &AgentService{
		cfg:   cfg,
		Audit: NewAgentAuditLog(cfg.AuditFile),
	}
	if cfg.ProvidersFile != "" {
		if ps, err := NewAgentProviderStore(cfg.ProvidersFile); err == nil {
			s.Providers = ps
		}
	}
	s.mcpServer = mcp.NewServer(&mcp.Implementation{Name: "kubea-notify-test", Version: "0.1.0"}, nil)
	s.registerNotifyTools()
	s.mcpHTTP = newAgentMCPHTTPHandler(s.mcpServer)

	srv := httptest.NewServer(s.MCPHandler())
	t.Cleanup(srv.Close)

	scope := &AgentExecutionScope{
		UserID:             "u-notify-admin",
		Actor:              "notify-admin",
		IsSuperAdmin:       true,
		AllowMemoryWrite:   false,
		AllowedMCPTools:    []string{mcpToolPrefix + "list_wecom_targets", mcpToolPrefix + "send_wecom_notification"},
		TargetCluster:      "",
		AllowedClusters:    []string{"*"},
	}
	tok, err := SignAgentMCPScopeToken(cfg.MCPToken, scope)
	if err != nil {
		t.Fatalf("签发 notify 测试作用域令牌失败: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	httpClient := &http.Client{
		Transport: &headerRoundTripper{
			base: http.DefaultTransport,
			headers: map[string]string{
				"Authorization":     "Bearer " + cfg.MCPToken,
				"X-Kubea-MCP-Scope": tok,
			},
		},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "notify-test-client", Version: "v0"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: httpClient}, nil)
	if err != nil {
		t.Fatalf("连接测试 MCP server 失败: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	return s, sess
}

func TestWeComSendAlertWithContext(t *testing.T) {
	baseURL := withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/err"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook url"}`))
		case strings.HasSuffix(r.URL.Path, "/empty"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/text"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		case strings.HasSuffix(r.URL.Path, "/502"):
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gateway"))
		default:
			w.WriteHeader(http.StatusOK)
		}
	})

	// 1. 企微返回 HTTP 200 但 errcode != 0 必须识别为失败
	err := SendAlertWithContext(context.Background(), "wechat", baseURL+"/err", map[string]any{"msgtype": "text"})
	if err == nil || !strings.Contains(err.Error(), "93000") {
		t.Fatalf("企微 HTTP 200 且 errcode!=0 应返回错误，实际: %v", err)
	}

	// 2. 企微返回空 body 或非 JSON 保持兼容（nil）
	if err := SendAlertWithContext(nil, "wechat", baseURL+"/empty", map[string]any{"msgtype": "text"}); err != nil {
		t.Fatalf("空响应体 200 应保持兼容返回 nil，实际: %v", err)
	}
	if err := SendAlertWithContext(context.Background(), "wechat", baseURL+"/text", map[string]any{"msgtype": "text"}); err != nil {
		t.Fatalf("非 JSON 200 响应体应保持兼容返回 nil，实际: %v", err)
	}

	// 3. 非 2xx 状态码必须失败
	if err := SendAlertWithContext(context.Background(), "wechat", baseURL+"/502", map[string]any{"msgtype": "text"}); err == nil {
		t.Fatalf("HTTP 502 应返回错误")
	}

	// 4. 非 wechat 客户端不因 body errcode 字段报错
	if err := SendAlertWithContext(context.Background(), "dingtalk", baseURL+"/err", map[string]any{"msgtype": "markdown"}); err != nil {
		t.Fatalf("dingtalk 200 应成功，实际: %v", err)
	}
}

func TestWeComFileSender_SanitizeUploadAndHTMLReport(t *testing.T) {
	// SanitizeReportFilename 边界用例
	cases := map[string]string{
		"":                           "kubea-report.html",
		"   ":                        "kubea-report.html",
		".html":                      "kubea-report.html",
		"../../etc/passwd":           "passwd.html",
		`C:\dir\sub\report<1>?.HTML`: "report_1.html",
		"集群巡检报告_20261123":            "集群巡检报告_20261123.html",
		"bad\r\nheader;file.html":    "bad_header_file.html",
	}
	for in, want := range cases {
		if got := SanitizeReportFilename(in); got != want {
			t.Fatalf("SanitizeReportFilename(%q) = %q, want %q", in, got, want)
		}
	}

	// UploadFileWithContext 参数/体积/状态码/errcode 校验
	if _, err := WeChatFileSender.UploadFileWithContext(context.Background(), "k1", "   ", []byte("123456")); err == nil {
		t.Fatal("空文件名应报错")
	}
	if _, err := WeChatFileSender.UploadFileWithContext(context.Background(), "k1", "a.html", []byte("1234")); err == nil {
		t.Fatal("小于 5B 的文件应报错")
	}
	oversized := make([]byte, MaxWeChatFileBytes+1)
	if _, err := WeChatFileSender.UploadFileWithContext(context.Background(), "k1", "a.html", oversized); err == nil {
		t.Fatal("超过 20MiB 的文件应报错")
	}

	withMockWeChatUploadClient(t, func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusInternalServerError)
		_, _ = rec.WriteString("upload error")
		return rec.Result(), nil
	})
	if _, err := WeChatFileSender.UploadFileWithContext(context.Background(), "k1", "a.html", []byte("<html>ok</html>")); err == nil {
		t.Fatal("HTTP 500 上传应报错")
	}

	withMockWeChatUploadClient(t, func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`{"errcode":40001,"errmsg":"invalid key"}`)
		return rec.Result(), nil
	})
	if _, err := WeChatFileSender.UploadFileWithContext(context.Background(), "k1", "a.html", []byte("<html>ok</html>")); err == nil {
		t.Fatal("errcode != 0 上传应报错")
	}

	// SendHTMLReportWithContext：摘要卡 + 上传 + 文件消息顺序与裁剪
	var mu sync.Mutex
	var events []string
	var sentSummary string
	var uploadedFilename string

	withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(b, &payload)
		msgType, _ := payload["msgtype"].(string)
		mu.Lock()
		events = append(events, "send:"+msgType)
		if msgType == "markdown" {
			if mdMap, ok := payload["markdown"].(map[string]any); ok {
				sentSummary, _ = mdMap["content"].(string)
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	})

	withMockWeChatUploadClient(t, func(r *http.Request) (*http.Response, error) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("解析 multipart 失败: %v", err)
		}
		part, err := mr.NextPart()
		if err != nil {
			t.Fatalf("读取 multipart part 失败: %v", err)
		}
		mu.Lock()
		events = append(events, "upload:"+part.FormName())
		uploadedFilename = part.FileName()
		mu.Unlock()
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`{"errcode":0,"errmsg":"ok","type":"file","media_id":"media-xyz"}`)
		return rec.Result(), nil
	})

	longSummary := strings.Repeat("巡检摘要行 ", 1000)
	err := WeChatFileSender.SendHTMLReportWithContext(
		context.Background(),
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test-key-1",
		"集群巡检",
		longSummary,
		"<html><body>report</body></html>",
		"../unsafe/巡检报告",
	)
	if err != nil {
		t.Fatalf("SendHTMLReportWithContext 失败: %v", err)
	}

	if len(events) != 3 || events[0] != "send:markdown" || events[1] != "upload:media" || events[2] != "send:file" {
		t.Fatalf("发送阶段顺序不符: %v", events)
	}
	if len(sentSummary) > MaxWeChatMessageBytes-64 {
		t.Fatalf("摘要卡片字节数超出限制: %d > %d", len(sentSummary), MaxWeChatMessageBytes-64)
	}
	if uploadedFilename != "巡检报告.html" {
		t.Fatalf("上传文件名未清理/补齐后缀: %q", uploadedFilename)
	}

	// 空 summaryMd 时跳过 markdown 卡片（仅 2 步）
	events = nil
	err = WeChatFileSender.SendHTMLReportWithContext(
		context.Background(),
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test-key-1",
		"集群巡检",
		"",
		"<html><body>report</body></html>",
		"clean.html",
	)
	if err != nil {
		t.Fatalf("无摘要 SendHTMLReportWithContext 失败: %v", err)
	}
	if len(events) != 2 || events[0] != "upload:media" || events[1] != "send:file" {
		t.Fatalf("空摘要应只发送 upload + file，实际: %v", events)
	}
}

func TestWeComTargetsAndResolve(t *testing.T) {
	store := newTestNotifierStore(t)

	// 未配置任何企微目标时：WeComTargets 必须是非 nil 空切片（序列化为 []）
	config.SetNotificationConfig(nil, nil)
	t.Cleanup(func() { config.SetNotificationConfig(nil, nil) })
	empty := store.WeComTargets()
	if empty == nil {
		t.Fatal("WeComTargets 绝不能返回 nil 切片")
	}
	if raw, err := json.Marshal(empty); err != nil || string(raw) != "[]" {
		t.Fatalf("空 WeComTargets 应序列化为 []，实际: %s (err=%v)", raw, err)
	}
	if _, err := store.ResolveWeComTargets(nil); err == nil {
		t.Fatal("无可用目标时 ResolveWeComTargets 应报错")
	}

	// 配置 enabled config wechat + disabled dingtalk + custom wechat + custom feishu
	config.SetNotificationConfig(
		[]string{"wechat"},
		map[string][]string{
			"wechat": {
				"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=cfg-secret-1",
				"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=cfg-secret-2",
			},
			"dingtalk": {"https://oapi.dingtalk.com/robot/send?access_token=dt-1"},
		},
	)
	c1, err := store.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=custom-secret-sre", "SRE 值班群")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := store.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=custom-secret-ops", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Add("feishu", "https://open.feishu.cn/open-apis/bot/v2/hook/fs-1", "飞书群")
	if err != nil {
		t.Fatal(err)
	}

	targets := store.WeComTargets()
	if len(targets) != 4 {
		t.Fatalf("期望 4 个企微目标，实际 %d: %+v", len(targets), targets)
	}
	if targets[0].ID != "cfg-wechat-1" || targets[0].Remark != "默认企微机器人 #1" || targets[0].Source != "config" {
		t.Fatalf("cfg-wechat-1 字段不符: %+v", targets[0])
	}
	if targets[1].ID != "cfg-wechat-2" || targets[1].Remark != "默认企微机器人 #2" {
		t.Fatalf("cfg-wechat-2 字段不符: %+v", targets[1])
	}
	if targets[2].ID != c1.ID || targets[2].Remark != "SRE 值班群" || targets[2].Source != "custom" {
		t.Fatalf("自定义带备注目标不符: %+v", targets[2])
	}
	if targets[3].ID != c2.ID || targets[3].Remark != "自定义企微机器人" {
		t.Fatalf("无备注自定义目标默认文案不符: %+v", targets[3])
	}

	// JSON 序列化绝不能泄露原始 URL / key
	rawJSON, err := json.Marshal(targets)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"cfg-secret-1", "cfg-secret-2", "custom-secret-sre", "custom-secret-ops"} {
		if bytes.Contains(rawJSON, []byte(secret)) {
			t.Fatalf("WeComTarget JSON 序列化泄露原始密钥 %q: %s", secret, rawJSON)
		}
	}

	// ResolveWeComTargets 测试
	all, err := store.ResolveWeComTargets([]string{"  ", ""})
	if err != nil || len(all) != 4 {
		t.Fatalf("空/空白 selectors 应返回全部 4 个目标，实际 len=%d err=%v", len(all), err)
	}

	// 精确 ID + 去重
	byID, err := store.ResolveWeComTargets([]string{c1.ID, c1.ID})
	if err != nil || len(byID) != 1 || byID[0].ID != c1.ID {
		t.Fatalf("按 ID 匹配及去重失败: %+v err=%v", byID, err)
	}

	// 忽略大小写精确 Remark
	byExactRemark, err := store.ResolveWeComTargets([]string{"sre 值班群"})
	if err != nil || len(byExactRemark) != 1 || byExactRemark[0].ID != c1.ID {
		t.Fatalf("按忽略大小写精确备注匹配失败: %+v err=%v", byExactRemark, err)
	}

	// 忽略大小写子串 Remark（匹配两个默认企微机器人）
	bySub, err := store.ResolveWeComTargets([]string{"默认企微"})
	if err != nil || len(bySub) != 2 {
		t.Fatalf("按子串匹配默认企微失败: %+v err=%v", bySub, err)
	}

	// 0 匹配应报错并列出可用目标，且不泄露密钥
	_, err = store.ResolveWeComTargets([]string{"不存在的群"})
	if err == nil || !strings.Contains(err.Error(), c1.ID) || !strings.Contains(err.Error(), "SRE 值班群") {
		t.Fatalf("未匹配到目标时应返回含可用目标列表的错误，实际: %v", err)
	}
	if strings.Contains(err.Error(), "custom-secret-sre") || strings.Contains(err.Error(), "cfg-secret-1") {
		t.Fatalf("错误消息泄露了原始 webhook key: %v", err)
	}
}

func TestStripFencesForWeComSummary(t *testing.T) {
	md := `### 巡检结论

一切平稳。

` + "```a2ui\n{\"components\":[]}\n```" + `

` + "```yaml\nkind: Pod\n```" + `

【建议】继续观察。

` + "```a2ui-json\n{\"partial\": true"

	stripped := StripFencesForWeComSummary(md, 0)
	if strings.Contains(stripped, "components") || strings.Contains(stripped, "kind: Pod") || strings.Contains(stripped, "partial") {
		t.Fatalf("StripFencesForWeComSummary 未剥离全部代码块: %q", stripped)
	}
	if !strings.Contains(stripped, "一切平稳。") || !strings.Contains(stripped, "【建议】继续观察。") {
		t.Fatalf("StripFencesForWeComSummary 误删了正文: %q", stripped)
	}

	short := StripFencesForWeComSummary(md, 10)
	if len([]rune(short)) > 10 || !strings.HasSuffix(short, "…") {
		t.Fatalf("StripFencesForWeComSummary maxRunes 裁剪不符合预期: %q", short)
	}
}

func TestNotifyTools_MCPProtocolAndEndToEnd(t *testing.T) {
	savedNotify := NotifyStore
	t.Cleanup(func() { NotifyStore = savedNotify })
	savedConsumer := scheduleNotifyTokenConsumer
	t.Cleanup(func() { scheduleNotifyTokenConsumer = savedConsumer })

	config.SetNotificationConfig(
		[]string{"wechat"},
		map[string][]string{"wechat": {"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=cfg-key-secret"}},
	)
	t.Cleanup(func() { config.SetNotificationConfig(nil, nil) })

	store := newTestNotifierStore(t)
	custom, err := store.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=custom-key-secret", "巡检通知群")
	if err != nil {
		t.Fatal(err)
	}
	NotifyStore = store

	dir := t.TempDir()
	providersFile := filepath.Join(dir, "providers.json")
	ps, err := NewAgentProviderStore(providersFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.UpdateSettings(AgentSceneSettings{
		Remediation: AgentRemediationSettings{
			Mode:               RemediationModeOff,
			ExternalConsoleURL: "https://console.kubea.local/",
		},
	}); err != nil {
		t.Fatal(err)
	}

	s, sess := setupNotifyTestAgentMCP(t, &config.AgentConfig{
		Enabled:       true,
		ProvidersFile: providersFile,
		AuditFile:     filepath.Join(dir, "audit.jsonl"),
	})

	// 1. list_wecom_targets（只读）
	listRaw := callToolText(t, sess, "list_wecom_targets", map[string]any{})
	if strings.Contains(listRaw, "cfg-key-secret") || strings.Contains(listRaw, "custom-key-secret") {
		t.Fatalf("list_wecom_targets 泄露了原始密钥: %s", listRaw)
	}
	var listResp struct {
		Targets []WeComTarget `json:"targets"`
		Total   int           `json:"total"`
	}
	if err := json.Unmarshal([]byte(listRaw), &listResp); err != nil {
		t.Fatalf("解析 list_wecom_targets 结果失败: %v (%s)", err, listRaw)
	}
	if listResp.Total != 2 || len(listResp.Targets) != 2 {
		t.Fatalf("list_wecom_targets 返回数量不符: %+v", listResp)
	}

	// 2. 参数校验（空 content / 非法 mode / markdown 超 3 段）
	if out := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"title": "t", "content": "   ",
	}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("空 content 应返回 ERROR:，实际: %s", out)
	}
	if out := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode": "email", "title": "t", "content": "hi",
	}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("非法 mode 应返回 ERROR:，实际: %s", out)
	}
	tooLongMd := strings.Repeat("这是一条较长的巡检明细行，用于触发超过三页的 markdown 拆分限制。\n", 300)
	if out := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode": "markdown", "title": "超长测试", "content": tooLongMd,
	}); !strings.HasPrefix(out, "ERROR:") || !strings.Contains(out, "html_report") {
		t.Fatalf("markdown 超 3 段应提示改用 html_report，实际: %s", out)
	}

	// 3. html_report 模式端到端：发送摘要卡片 + 上传含转义历史代码块与控制台链接的 HTML 报告 + 审计记录
	var mu sync.Mutex
	var capturedHTML string
	var capturedSummary string
	withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(b, &payload)
		if payload["msgtype"] == "markdown" {
			if mdMap, ok := payload["markdown"].(map[string]any); ok {
				mu.Lock()
				capturedSummary, _ = mdMap["content"].(string)
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})
	withMockWeChatUploadClient(t, func(r *http.Request) (*http.Response, error) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		part, err := mr.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(part)
		mu.Lock()
		capturedHTML = string(b)
		mu.Unlock()
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`{"errcode":0,"media_id":"mid-html-1"}`)
		return rec.Result(), nil
	})

	reportMd := "## 巡检摘要\n\n集群整体健康。\n\n```a2ui\n{\"version\":\"1.0\",\"createSurface\":{\"surfaceId\":\"s1\",\"components\":[{\"id\":\"root\",\"component\":\"OpsMetricGrid\",\"items\":[{\"label\":\"节点\",\"value\":\"3/3\",\"status\":\"ok\"}]}]}}\n```\n"
	okRaw := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode":     "html_report",
		"title":    "每日集群巡检",
		"content":  reportMd,
		"filename": "daily-inspect",
		"targets":  []string{custom.ID},
	})
	if strings.HasPrefix(okRaw, "ERROR:") {
		t.Fatalf("html_report 发送失败: %s", okRaw)
	}
	if !strings.Contains(capturedHTML, "https://console.kubea.local") || !strings.Contains(capturedHTML, `<code class="language-json">`) || !strings.Contains(capturedHTML, "OpsMetricGrid") {
		t.Fatalf("上传的 HTML 缺少控制台外跳地址或转义后的历史代码块回退")
	}
	if strings.Contains(capturedSummary, "OpsMetricGrid") || strings.Contains(capturedSummary, "surfaceId") {
		t.Fatalf("摘要卡片未剥离围栏代码块: %s", capturedSummary)
	}
	if !strings.Contains(capturedSummary, "集群整体健康") {
		t.Fatalf("摘要卡片缺少正文摘要: %s", capturedSummary)
	}

	// 验证审计记录已写入且不泄露密钥
	totalAudit, auditItems := s.Audit.List("", "mcp__kubea__send_wecom_notification", "", 1, 10)
	if totalAudit != 1 || len(auditItems) != 1 {
		t.Fatalf("应记录 1 条审计日志，实际 total=%d", totalAudit)
	}
	auditJSON, _ := json.Marshal(auditItems[0])
	if bytes.Contains(auditJSON, []byte("custom-key-secret")) {
		t.Fatalf("审计日志泄露了原始 webhook key: %s", auditJSON)
	}

	// 4. 部分失败 & 全失败且掩码保护（模拟错误文本含 URL/key）
	withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "cfg-key-secret") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"bad key=cfg-key-secret"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})
	partialOut := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode":    "markdown",
		"title":   "部分失败测试",
		"content": "测试消息",
	})
	if strings.HasPrefix(partialOut, "ERROR:") {
		t.Fatalf("部分目标成功时不应整单报错，实际: %s", partialOut)
	}
	if strings.Contains(partialOut, "cfg-key-secret") || strings.Contains(partialOut, "custom-key-secret") {
		t.Fatalf("部分失败响应泄露了密钥: %s", partialOut)
	}

	withMockWebhookServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"failed url key=custom-key-secret"}`))
	})
	allFailOut := callToolText(t, sess, "send_wecom_notification", map[string]any{
		"mode":    "markdown",
		"title":   "全失败测试",
		"content": "测试消息",
		"targets": []string{custom.ID},
	})
	if !strings.HasPrefix(allFailOut, "ERROR:") {
		t.Fatalf("全部目标失败时应返回 ERROR: 前缀，实际: %s", allFailOut)
	}
	if strings.Contains(allFailOut, "custom-key-secret") {
		t.Fatalf("全失败错误文本泄露了密钥: %s", allFailOut)
	}

	// 5. 定时任务一次性通知令牌限额校验
	used := false
	scheduleNotifyTokenConsumer = func(tok string) (string, bool, string) {
		if tok != "sched-tok-1" {
			return "", false, "无效令牌"
		}
		if used {
			return "run-99", false, "单次定时任务仅允许主动推送 1 次企微通知"
		}
		used = true
		return "run-99", true, ""
	}
	withMockWebhookServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})
	ctxQuota := withAgentExecutionScope(withScheduleNotifyRunToken(context.Background(), "sched-tok-1"), BuildSystemAgentExecutionScope(AgentSessionKindSchedule, "", false, true))
	res1, _, err := s.toolSendWeComNotification(ctxQuota, nil, agentSendWeComNotificationInput{
		Mode:    "markdown",
		Title:   "定时推送 1",
		Content: "第一次推送成功",
		Targets: []string{custom.ID},
	})
	if err != nil || res1.IsError {
		t.Fatalf("首次定时令牌应放行，实际 err=%v res=%+v", err, res1)
	}
	res2, _, err := s.toolSendWeComNotification(ctxQuota, nil, agentSendWeComNotificationInput{
		Mode:    "markdown",
		Title:   "定时推送 2",
		Content: "第二次应被限额拦截",
		Targets: []string{custom.ID},
	})
	if err != nil || !res2.IsError {
		t.Fatalf("超限额第二次调用应被拦截返回 IsError=true")
	}
	if tc, ok := res2.Content[0].(*mcp.TextContent); !ok || !strings.HasPrefix(tc.Text, "ERROR:") {
		t.Fatalf("超限额应返回 ERROR: 文本，实际: %+v", res2.Content)
	}
	// 验证第 1 次定时推送审计带 schedule:run-99
	schedAuditTotal, _ := s.Audit.List("schedule:run-99", "mcp__kubea__send_wecom_notification", "", 1, 10)
	if schedAuditTotal != 1 {
		t.Fatalf("定时推送审计应关联 schedule:run-99，实际 total=%d", schedAuditTotal)
	}

	// 6. 解析失败（未知目标）不得扣减定时通知配额；consumer 为 nil 时带 token 必须 fail-closed
	callsOnBadTarget := 0
	scheduleNotifyTokenConsumer = func(tok string) (string, bool, string) {
		callsOnBadTarget++
		return "run-99", true, ""
	}
	resBadTarget, _, err := s.toolSendWeComNotification(ctxQuota, nil, agentSendWeComNotificationInput{
		Mode:    "markdown",
		Title:   "无效目标测试",
		Content: "不应消耗配额",
		Targets: []string{"nonexistent-target-id"},
	})
	if err != nil || !resBadTarget.IsError {
		t.Fatalf("未知 targets 应返回错误，实际 err=%v res=%+v", err, resBadTarget)
	}
	if callsOnBadTarget != 0 {
		t.Fatalf("targets 校验失败前不得扣减配额，实际 consumer 调用次数=%d", callsOnBadTarget)
	}

	scheduleNotifyTokenConsumer = nil
	resNoConsumer, _, err := s.toolSendWeComNotification(ctxQuota, nil, agentSendWeComNotificationInput{
		Mode:    "markdown",
		Title:   "未绑定核销器测试",
		Content: "应 fail-closed 拦截",
		Targets: []string{custom.ID},
	})
	if err != nil || !resNoConsumer.IsError {
		t.Fatalf("consumer 为 nil 且存在定时令牌时应 fail-closed 拦截")
	}

	// 7. StripFencesForWeComSummary 同时剥离 ~~~ 围栏块
	tildeMd := "概览正常\n~~~a2ui\n{\"components\":[]}\n~~~\n尾部结论"
	stripped := StripFencesForWeComSummary(tildeMd, 0)
	if strings.Contains(stripped, "components") || !strings.Contains(stripped, "概览正常") || !strings.Contains(stripped, "尾部结论") {
		t.Fatalf("StripFencesForWeComSummary 应剥离 ~~~ 围栏并保留正文，实际: %q", stripped)
	}
}
