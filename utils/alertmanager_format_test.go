package utils

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestAlertFormatResolvedIncludesPathTargetAndDuration(t *testing.T) {
	start := time.Date(2026, 10, 20, 14, 0, 0, 0, time.UTC)
	end := start.Add(12*time.Minute + 30*time.Second)

	// 1. Nginx 接口告警恢复：必须输出入口、路径与持续时长
	nginxResolved := template.Data{
		Status: "resolved",
		Alerts: []template.Alert{{
			Status: "resolved",
			Labels: template.KV{
				"alertname":  "P95 响应延迟超标",
				"severity":   "warning",
				"instance":   "api.example.com",
				"path":       "/api/v1/pay",
				"alert_type": "nginx_performance",
				"project":    "生产现场A",
			},
			StartsAt: start,
			EndsAt:   end,
		}},
	}
	for name, msg := range map[string]string{
		"wechat":   AlertFormatWechat(nginxResolved),
		"dingtalk": AlertFormatDingtalk(nginxResolved),
		"feishu":   AlertFormatFeishu(nginxResolved),
	} {
		for _, want := range []string{"P95 响应延迟超标", "api.example.com", "/api/v1/pay", "生产现场A", "12分30秒"} {
			if !strings.Contains(msg, want) {
				t.Errorf("[%s] Nginx 恢复通知缺失 %q，实际内容:\n%s", name, want, msg)
			}
		}
	}

	// 2. 大流量告警（仅带 domain/top_path 时仍能回退展示）
	trafficResolved := template.Data{
		Status: "resolved",
		Alerts: []template.Alert{{
			Status: "resolved",
			Labels: template.KV{
				"alertname":  "异常流量告警",
				"severity":   "warning",
				"domain":     "cdn.example.com",
				"top_path":   "/download/pkg.zip",
				"alert_type": "traffic",
			},
			Annotations: template.KV{
				"summary": "域名 cdn.example.com 路径 /download/pkg.zip 发现大流量异常",
			},
			StartsAt: start,
			EndsAt:   end,
		}},
	}
	for name, msg := range map[string]string{
		"wechat":   AlertFormatWechat(trafficResolved),
		"dingtalk": AlertFormatDingtalk(trafficResolved),
		"feishu":   AlertFormatFeishu(trafficResolved),
	} {
		for _, want := range []string{"异常流量告警", "cdn.example.com", "/download/pkg.zip", "12分30秒"} {
			if !strings.Contains(msg, want) {
				t.Errorf("[%s] 大流量恢复通知缺失 %q，实际内容:\n%s", name, want, msg)
			}
		}
	}

	// 3. K8s 工作负载告警恢复：包含 namespace/pod 对象标识与摘要
	k8sResolved := template.Data{
		Status: "resolved",
		Alerts: []template.Alert{{
			Status: "resolved",
			Labels: template.KV{
				"alertname": "KubePodCrashLooping",
				"severity":  "critical",
				"instance":  "10.244.0.15:8080",
				"namespace": "default",
				"pod":       "order-service-7b9d-x2k",
			},
			Annotations: template.KV{
				"summary": "Pod default/order-service-7b9d-x2k 频繁重启",
			},
			StartsAt: start,
			EndsAt:   end,
		}},
	}
	for name, msg := range map[string]string{
		"wechat":   AlertFormatWechat(k8sResolved),
		"dingtalk": AlertFormatDingtalk(k8sResolved),
		"feishu":   AlertFormatFeishu(k8sResolved),
	} {
		for _, want := range []string{"KubePodCrashLooping", "default/order-service-7b9d-x2k", "频繁重启", "12分30秒"} {
			if !strings.Contains(msg, want) {
				t.Errorf("[%s] K8s 恢复通知缺失 %q，实际内容:\n%s", name, want, msg)
			}
		}
	}
}

func TestAlertFormatSLAInterfaceAddressAndServiceNoEmptyBackticks(t *testing.T) {
	now := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)

	// 1. 接口级 SLA P3 告警：展示完整接口地址（domain + path）及 Annotations 中的所属服务
	ifaceAlert := template.Data{
		Status: "firing",
		Alerts: []template.Alert{{
			Status: "firing",
			Labels: template.KV{
				"alertname":  "接口P99错误率超标",
				"severity":   "info",
				"priority":   "P3",
				"level":      "interface",
				"instance":   "api.shop.example.com",
				"path":       "/order/v1/create",
				"alert_type": "nginx_performance",
			},
			Annotations: template.KV{
				"interface_url": "api.shop.example.com/order/v1/create",
				"service":       "order-service",
				"summary":       "接口 api.shop.example.com/order/v1/create P99 错误率 1.80% > 1.00%",
				"description":   "• 接口地址: api.shop.example.com/order/v1/create",
			},
			StartsAt: now,
		}},
	}
	for name, msg := range map[string]string{
		"wechat":   AlertFormatWechat(ifaceAlert),
		"dingtalk": AlertFormatDingtalk(ifaceAlert),
		"feishu":   AlertFormatFeishu(ifaceAlert),
	} {
		for _, want := range []string{"接口P99错误率超标", "api.shop.example.com/order/v1/create", "order-service"} {
			if !strings.Contains(msg, want) {
				t.Errorf("[%s] 接口级 SLA 告警缺少 %q，实际内容:\n%s", name, want, msg)
			}
		}
		if strings.Contains(strings.ReplaceAll(msg, "```", ""), "``") {
			t.Errorf("[%s] 接口级 SLA 告警不应出现空行内反引号 ``，实际内容:\n%s", name, msg)
		}
	}

	// 2. 服务级 SLA P1 告警（无 path 标签）：展示服务名与 24h 发布核查结果，绝不出现空路径反引号
	svcAlert := template.Data{
		Status: "firing",
		Alerts: []template.Alert{{
			Status: "firing",
			Labels: template.KV{
				"alertname":  "服务P99错误率超标",
				"severity":   "critical",
				"priority":   "P1",
				"level":      "service",
				"service":    "payment-service",
				"instance":   "payment-service",
				"alert_type": "nginx_performance",
			},
			Annotations: template.KV{
				"service":         "payment-service",
				"entrances":       "api.shop.example.com, 10.0.0.12",
				"release_summary": "近 24h 存在自动化运维发布单 #REL-20261104-08 (v2.4.1)",
				"summary":         "服务 payment-service P99 错误率 2.50% > 1.00%",
				"description":     "• 服务名称: payment-service\n• 自动化运维 24h 发布核查: 近 24h 存在自动化运维发布单 #REL-20261104-08 (v2.4.1)",
			},
			StartsAt: now,
		}},
	}
	for name, msg := range map[string]string{
		"wechat":   AlertFormatWechat(svcAlert),
		"dingtalk": AlertFormatDingtalk(svcAlert),
		"feishu":   AlertFormatFeishu(svcAlert),
	} {
		for _, want := range []string{"服务P99错误率超标", "payment-service", "#REL-20261104-08"} {
			if !strings.Contains(msg, want) {
				t.Errorf("[%s] 服务级 SLA 告警缺少 %q，实际内容:\n%s", name, want, msg)
			}
		}
		if strings.Contains(strings.ReplaceAll(msg, "```", ""), "``") {
			t.Errorf("[%s] 服务级 SLA 告警不应出现空行内反引号 ``，实际内容:\n%s", name, msg)
		}
	}

	// 3. 空 domain（如宿主机单入口 Nginx 未采 $host）的接口级 SLA 告警（firing & resolved）：展示接口路径，且绝不输出空的「入口: 」行
	for _, status := range []string{"firing", "resolved"} {
		emptyDomAlert := template.Data{
			Status: status,
			Alerts: []template.Alert{{
				Status: status,
				Labels: template.KV{
					"alertname":  "接口P95错误率超标(P1)",
					"severity":   "critical",
					"priority":   "P1",
					"level":      "interface",
					"instance":   "",
					"path":       "/api/v1/orders",
					"alert_type": "nginx_performance",
				},
				Annotations: template.KV{
					"interface_url": "/api/v1/orders",
					"service":       "order-service",
					"summary":       "接口异常告警 [P1·P95错误率严重超标] /api/v1/orders",
					"description":   "• 接口地址: /api/v1/orders",
				},
				StartsAt: now,
				EndsAt:   now.Add(3 * time.Minute),
			}},
		}
		for name, msg := range map[string]string{
			"wechat":   AlertFormatWechat(emptyDomAlert),
			"dingtalk": AlertFormatDingtalk(emptyDomAlert),
			"feishu":   AlertFormatFeishu(emptyDomAlert),
		} {
			if !strings.Contains(msg, "/api/v1/orders") {
				t.Errorf("[%s/%s] 空 domain 接口级告警缺少接口路径 /api/v1/orders:\n%s", name, status, msg)
			}
			for _, bad := range []string{"入口:", "监控入口:", "**入口**", "实例:"} {
				if strings.Contains(msg, bad) {
					t.Errorf("[%s/%s] 空 domain 接口级告警不应输出空入口行 %q，实际内容:\n%s", name, status, bad, msg)
				}
			}
		}
	}
}

func TestAlertFormatSLAV2Alerts(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	svc5xx := template.Data{
		Status: "firing",
		Alerts: []template.Alert{{
			Status: "firing",
			Labels: template.KV{
				"alertname":  "服务5xx错误率超标(P1)",
				"severity":   "critical",
				"priority":   "P1",
				"level":      "service",
				"service":    "order-service",
				"instance":   "order-service",
				"alert_type": "nginx_performance",
			},
			Annotations: template.KV{
				"service":         "order-service",
				"entrances":       "api.shop.example.com",
				"release_summary": "近 24h 无运维变更",
				"summary":         "服务异常告警 [P1·服务5xx错误率超标] order-service",
				"description":     "• 服务名称: order-service\n• 近 5m 5xx 错误率: 8.00%（8/100）\n• 异常接口 Top 2（共 2 个）:\n  1. api.shop.example.com/a\n  2. api.shop.example.com/b",
			},
			StartsAt: now,
		}},
	}
	for ch, fn := range map[string]func(template.Data) string{
		"wechat": AlertFormatWechat, "dingtalk": AlertFormatDingtalk, "feishu": AlertFormatFeishu,
	} {
		out := fn(svc5xx)
		for _, want := range []string{"服务5xx错误率超标(P1)", "order-service", "8.00%", "异常接口 Top 2"} {
			if !strings.Contains(out, want) {
				t.Errorf("[%s] v2 服务 5xx 通知缺少 %q:\n%s", ch, want, out)
			}
		}
		if ch == "feishu" && strings.Contains(out, "**") {
			t.Errorf("飞书通知不应泄漏 Markdown:\n%s", out)
		}
	}
}

func TestAlertFormatApplicationAndVlogsInstanceFallback(t *testing.T) {
	now := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	end := now.Add(8 * time.Minute)

	cases := []struct {
		name       string
		labels     template.KV
		summary    string
		want       []string
		forbidText []string
	}{
		{
			name: "application_only",
			labels: template.KV{
				"alertname":   "AppHttpAvgLatencyHigh",
				"severity":    "warning",
				"application": "app-business-sis",
				"project":     "君正MES系统生产环境",
			},
			summary:    "应用平均响应时间偏高 (>1s)",
			want:       []string{"app-business-sis"},
			forbidText: []string{"对象:", "**对象**", "监控对象:"},
		},
		{
			name: "vlogs_error_logs",
			labels: template.KV{
				"alertname":                 "AppErrorLogsHigh",
				"severity":                  "warning",
				"kubernetes.pod_namespace":  "default",
				"kubernetes.container_name": "app-business-pmm",
			},
			summary: "app 错误日志偏高",
			want:    []string{"app-business-pmm", "default/app-business-pmm"},
		},
		{
			name: "vlogs_pod_crash",
			labels: template.KV{
				"alertname":                "PodCrashSignal",
				"severity":                 "critical",
				"kubernetes.pod_namespace": "default",
				"kubernetes.pod_name":      "app-business-etlhandler-abc",
			},
			summary: "app 崩溃信号",
			want:    []string{"app-business-etlhandler-abc", "default/app-business-etlhandler-abc"},
		},
	}

	for _, tc := range cases {
		for _, status := range []string{"firing", "resolved"} {
			data := template.Data{
				Status: status,
				Alerts: []template.Alert{{
					Status: status,
					Labels: tc.labels,
					Annotations: template.KV{
						"summary":     tc.summary,
						"description": tc.summary,
					},
					StartsAt: now,
					EndsAt:   end,
				}},
			}
			for ch, fn := range map[string]func(template.Data) string{
				"wechat": AlertFormatWechat, "dingtalk": AlertFormatDingtalk, "feishu": AlertFormatFeishu,
			} {
				out := fn(data)
				for _, w := range tc.want {
					if !strings.Contains(out, w) {
						t.Errorf("[%s/%s/%s] 缺少 %q，实际:\n%s", tc.name, status, ch, w, out)
					}
				}
				for _, bad := range tc.forbidText {
					if strings.Contains(out, bad) {
						t.Errorf("[%s/%s/%s] 不应重复输出 %q，实际:\n%s", tc.name, status, ch, bad, out)
					}
				}
			}
		}
	}
}
