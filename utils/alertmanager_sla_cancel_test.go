package utils

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestSLACancellationNotificationContract(t *testing.T) {
	for _, scope := range []string{"interface", "service"} {
		t.Run(scope, func(t *testing.T) {
			name := "接口客户端慢取消超标"
			labels := template.KV{
				"severity": "info", "priority": "P3", "level": scope,
				"instance": "api.example.com", "path": "/orders", "alert_type": "nginx_performance",
			}
			annotations := template.KV{
				"service": "order-service", "interface_url": "api.example.com/orders",
				"description": "• 近 5m HTTP 499 慢取消（耗时 ≥ 3.0s）: 12/100（12.00%，阈值 > 3.00%）",
			}
			if scope == "service" {
				name = "服务客户端慢取消超标"
				labels["service"], labels["instance"] = "order-service", "order-service"
				delete(labels, "path")
				delete(annotations, "interface_url")
			}
			labels["alertname"] = name
			annotations["summary"] = name
			alert := template.Alert{Status: "firing", Labels: labels, Annotations: annotations, StartsAt: time.Now()}
			data := template.Data{Status: "firing", Alerts: []template.Alert{alert}}
			for channel, render := range map[string]func(template.Data) string{
				"wechat": AlertFormatWechat, "dingtalk": AlertFormatDingtalk, "feishu": AlertFormatFeishu,
			} {
				message := render(data)
				for _, want := range []string{name, "P3", "order-service", "HTTP 499", "12/100"} {
					if !strings.Contains(message, want) {
						t.Errorf("%s 慢取消通知缺少 %q: %s", channel, want, message)
					}
				}
				if strings.Contains(message, "P1") || strings.Contains(message, "服务异常告警") {
					t.Errorf("%s 不应将 P3 慢取消渲染成 P1 服务故障: %s", channel, message)
				}
				if scope == "interface" && !strings.Contains(message, "api.example.com/orders") {
					t.Errorf("%s 接口慢取消通知缺少完整接口地址", channel)
				}
				if channel == "feishu" && strings.Contains(message, "**") {
					t.Errorf("飞书纯文本通知不应泄漏 Markdown: %s", message)
				}
			}
		})
	}

	// 验证 P3 客户端 4xx 通知渲染同样遵循 P3/非 P1 与三渠道格式契约
	c4xx := template.Alert{
		Status: "firing",
		Labels: template.KV{
			"alertname": "接口4xx异常超标", "severity": "info", "priority": "P3", "level": "interface",
			"instance": "api.example.com", "path": "/orders", "alert_type": "nginx_performance",
		},
		Annotations: template.KV{
			"service": "order-service", "interface_url": "api.example.com/orders",
			"summary":     "接口4xx异常超标 api.example.com/orders",
			"description": "• 近 5m 客户端 4xx 异常（已忽略 404 与 499）: 15/100（15.00%，阈值 > 10.00%），HTTP 400×15",
		},
		StartsAt: time.Now(),
	}
	for ch, render := range map[string]func(template.Data) string{
		"wechat": AlertFormatWechat, "dingtalk": AlertFormatDingtalk, "feishu": AlertFormatFeishu,
	} {
		msg := render(template.Data{Status: "firing", Alerts: []template.Alert{c4xx}})
		if !strings.Contains(msg, "接口4xx异常超标") || !strings.Contains(msg, "P3") || !strings.Contains(msg, "400×15") {
			t.Errorf("[%s] 4xx 通知内容缺失:\n%s", ch, msg)
		}
	}
}
