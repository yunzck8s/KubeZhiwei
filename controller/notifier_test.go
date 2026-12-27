package controller

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

func setupNotifyRouter(t *testing.T) *gin.Engine {
	t.Helper()
	config.SetNotificationConfig(
		[]string{"wechat"},
		map[string][]string{"wechat": {"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=config-key-9"}},
	)
	t.Cleanup(func() { config.SetNotificationConfig(nil, nil) })
	ns, err := service.NewNotifierStore(filepath.Join(t.TempDir(), "notifiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.NotifyStore = ns
	t.Cleanup(func() { service.NotifyStore = nil })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/notifiers", NotifyCenter.ListNotifiers)
	r.POST("/api/notifiers", NotifyCenter.CreateNotifier)
	r.DELETE("/api/notifiers/:id", NotifyCenter.DeleteNotifier)
	return r
}

func TestNotifierAPIFlow(t *testing.T) {
	r := setupNotifyRouter(t)

	// 列表：配置条目只读且掩码
	code, resp := doJSON(t, r, "GET", "/api/notifiers", "")
	if code != http.StatusOK {
		t.Fatalf("列表失败: %d", code)
	}
	items := resp["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有 1 条配置条目: %d", len(items))
	}
	first := items[0].(map[string]any)
	if first["source"] != "config" || first["id"] != nil {
		t.Fatalf("配置条目应无 ID 只读: %v", first)
	}
	if strings.Contains(first["url"].(string), "config-key-9") {
		t.Fatal("URL 应掩码")
	}

	// 添加
	code, resp = doJSON(t, r, "POST", "/api/notifiers", `{"type":"dingtalk","url":"https://oapi.dingtalk.com/robot/send?access_token=tk-1","remark":"值班群"}`)
	if code != http.StatusOK {
		t.Fatalf("添加失败: %d %v", code, resp)
	}
	created := resp["data"].(map[string]any)
	if created["id"] == nil || created["source"] != "custom" {
		t.Fatalf("创建回显不符: %v", created)
	}
	id := created["id"].(string)

	// 重复添加 → 400；非法类型 → 400
	if code, _ := doJSON(t, r, "POST", "/api/notifiers", `{"type":"dingtalk","url":"https://oapi.dingtalk.com/robot/send?access_token=tk-1"}`); code != http.StatusBadRequest {
		t.Fatalf("重复添加应 400: %d", code)
	}
	if code, _ := doJSON(t, r, "POST", "/api/notifiers", `{"type":"slack","url":"https://x.example/h"}`); code != http.StatusBadRequest {
		t.Fatalf("非法类型应 400: %d", code)
	}

	// 删除
	if code, _ := doJSON(t, r, "DELETE", "/api/notifiers/"+id, ""); code != http.StatusOK {
		t.Fatalf("删除失败: %d", code)
	}
	if code, _ := doJSON(t, r, "DELETE", "/api/notifiers/"+id, ""); code != http.StatusNotFound {
		t.Fatalf("重复删除应 404: %d", code)
	}
}

// 报告推送端点：报告不存在 404 / running 400 / done 但渠道无地址 200 空结果
func TestAlertReportPushAPI(t *testing.T) {
	r := setupReportRouter(t)
	r.POST("/api/alerts/reports/:id/push", AlertReports.PushReport)

	code, resp := doJSON(t, r, "POST", "/api/alerts/reports",
		`{"labels":{"alertname":"PushTest","severity":"warning"},"starts_at":"2026-08-19T05:00:00Z"}`)
	if code != http.StatusOK {
		t.Fatalf("触发分诊失败: %d", code)
	}
	id := resp["data"].(map[string]any)["id"].(string)

	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports/r-none/push", `{"channel":"wechat"}`); code != http.StatusNotFound {
		t.Fatalf("不存在应 404: %d", code)
	}
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports/"+id+"/push", `{"channel":"wechat"}`); code != http.StatusBadRequest {
		t.Fatalf("running 状态应 400: %d", code)
	}
	if err := service.AgentInvest.Reports().Complete(id, "s-1", "p", "m", "high", "## 结论\nok", 1, 2, 0); err != nil {
		t.Fatal(err)
	}
	code, resp = doJSON(t, r, "POST", "/api/alerts/reports/"+id+"/push", `{"channel":"wechat"}`)
	if code != http.StatusOK {
		t.Fatalf("done 报告应可推送: %d %v", code, resp)
	}
	if !strings.Contains(resp["msg"].(string), "未配置") {
		t.Fatalf("无地址时应提示未配置: %v", resp["msg"])
	}
	if code, _ := doJSON(t, r, "POST", "/api/alerts/reports/"+id+"/push", `{"channel":"slack"}`); code != http.StatusBadRequest {
		t.Fatalf("不支持渠道应 400: %d", code)
	}
}
