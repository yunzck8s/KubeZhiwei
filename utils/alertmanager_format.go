package utils

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// alertInstance 提取告警实例标识（按 instance -> domain -> node -> pod -> application -> kubernetes.* 依次回退）
func alertInstance(alert template.Alert) string {
	for _, k := range []string{"instance", "domain", "node", "pod", "application", "kubernetes.pod_name", "kubernetes.container_name"} {
		if v := strings.TrimSpace(alert.Labels[k]); v != "" {
			return v
		}
	}
	return ""
}

// alertPath 提取接口路径标识（按 path -> top_path 回退）
func alertPath(alert template.Alert) string {
	for _, k := range []string{"path", "top_path"} {
		if v := strings.TrimSpace(alert.Labels[k]); v != "" {
			return v
		}
	}
	return ""
}

// alertInterfaceAddress 构造完整接口地址（domain + path），满足接口级告警明确展示接口地址的要求
func alertInterfaceAddress(alert template.Alert) string {
	if addr := strings.TrimSpace(alert.Annotations["interface_url"]); addr != "" {
		return addr
	}
	inst := alertInstance(alert)
	p := alertPath(alert)
	if p == "" {
		return ""
	}
	if inst == "" {
		return p
	}
	if strings.HasPrefix(p, "/") {
		return inst + p
	}
	return inst + "/" + p
}

// alertServiceName 提取微服务标识（优先 Labels.service，其次 Annotations.service）
func alertServiceName(alert template.Alert) string {
	if s := strings.TrimSpace(alert.Labels["service"]); s != "" {
		return s
	}
	return strings.TrimSpace(alert.Annotations["service"])
}

// alertObjectDesc 提取 K8s 业务对象标识（如 namespace/pod 或 namespace/deployment），辅助定位无意义 exporter IP 的告警
func alertObjectDesc(alert template.Alert) string {
	ns := strings.TrimSpace(alert.Labels["namespace"])
	if ns == "" {
		ns = strings.TrimSpace(alert.Labels["kubernetes.pod_namespace"])
	}
	for _, k := range []string{"pod", "deployment", "statefulset", "daemonset", "job", "cronjob", "service", "application", "kubernetes.pod_name", "kubernetes.container_name"} {
		if name := strings.TrimSpace(alert.Labels[k]); name != "" {
			if ns != "" {
				return ns + "/" + name
			}
			return name
		}
	}
	return ns
}

// formatAlertDuration 计算并格式化告警持续时长（StartsAt -> EndsAt）
func formatAlertDuration(startsAt, endsAt time.Time) string {
	if startsAt.IsZero() || endsAt.IsZero() || !endsAt.After(startsAt) {
		return ""
	}
	d := endsAt.Sub(startsAt).Round(time.Second)
	if d <= 0 {
		return ""
	}
	days := int(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	hours := int(d / time.Hour)
	d -= time.Duration(hours) * time.Hour
	minutes := int(d / time.Minute)
	d -= time.Duration(minutes) * time.Minute
	seconds := int(d / time.Second)

	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d小时", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%d分", minutes))
	}
	if seconds > 0 && days == 0 && hours == 0 {
		parts = append(parts, fmt.Sprintf("%d秒", seconds))
	}
	return strings.Join(parts, "")
}

// AlertFormatFeishu 飞书 text 消息不渲染 Markdown，必须输出纯文本
func AlertFormatFeishu(data template.Data) string {
	var builder strings.Builder
	alertCount := len(data.Alerts)
	loc, _ := time.LoadLocation("Asia/Shanghai")

	if data.Status == "firing" {
		builder.WriteString("🔥 Prometheus告警通知\n")
		builder.WriteString("请关注告警信息，相关人员请注意\n")
		builder.WriteString("状态: 告警中\n")
		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				builder.WriteString("----------------\n")
			}
			severity := alert.Labels["severity"]
			inst := alertInstance(alert)
			builder.WriteString(fmt.Sprintf("告警名称: %s\n", alert.Labels["alertname"]))
			builder.WriteString(fmt.Sprintf("级别: %s\n", MapSeverity(severity)))
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						builder.WriteString(fmt.Sprintf("入口: %s\n", inst))
					}
					builder.WriteString(fmt.Sprintf("接口地址: %s\n", addr))
					if svc := alertServiceName(alert); svc != "" {
						builder.WriteString(fmt.Sprintf("所属服务: %s\n", svc))
					}
				} else if svc := alertServiceName(alert); svc != "" {
					builder.WriteString(fmt.Sprintf("服务: %s\n", svc))
				} else if inst != "" {
					builder.WriteString(fmt.Sprintf("实例: %s\n", inst))
				}
			} else {
				builder.WriteString(fmt.Sprintf("实例: %s\n", inst))
				if p := alertPath(alert); p != "" {
					builder.WriteString(fmt.Sprintf("路径: %s\n", p))
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					builder.WriteString(fmt.Sprintf("对象: %s\n", obj))
				}
			}
			if project := alert.Labels["project"]; project != "" {
				builder.WriteString(fmt.Sprintf("项目名: %s\n", project))
			}
			builder.WriteString(fmt.Sprintf("摘要: %s\n", CleanForCodeBlock(alert.Annotations["summary"])))
			builder.WriteString(fmt.Sprintf("描述: %s\n", CleanForCodeBlock(alert.Annotations["description"])))
			builder.WriteString(fmt.Sprintf("触发时间: %s\n", alert.StartsAt.In(loc).Format("2006-01-02 15:04:05")))
		}
	} else if data.Status == "resolved" {
		builder.WriteString("✅ Prometheus告警恢复\n")
		builder.WriteString("状态: 已恢复\n")
		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				builder.WriteString("----------------\n")
			}
			inst := alertInstance(alert)
			builder.WriteString(fmt.Sprintf("告警名称: %s\n", alert.Labels["alertname"]))
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						builder.WriteString(fmt.Sprintf("入口: %s\n", inst))
					}
					builder.WriteString(fmt.Sprintf("接口地址: %s\n", addr))
				} else if svc := alertServiceName(alert); svc != "" {
					builder.WriteString(fmt.Sprintf("服务: %s\n", svc))
				} else if inst != "" {
					builder.WriteString(fmt.Sprintf("实例: %s\n", inst))
				}
			} else {
				builder.WriteString(fmt.Sprintf("实例: %s\n", inst))
				if p := alertPath(alert); p != "" {
					builder.WriteString(fmt.Sprintf("路径: %s\n", p))
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					builder.WriteString(fmt.Sprintf("对象: %s\n", obj))
				}
			}
			if project := alert.Labels["project"]; project != "" {
				builder.WriteString(fmt.Sprintf("项目名: %s\n", project))
			}
			if summary := CleanForCodeBlock(alert.Annotations["summary"]); summary != "" && alert.Labels["alert_type"] != "nginx_performance" {
				builder.WriteString(fmt.Sprintf("摘要: %s\n", summary))
			}
			if dur := formatAlertDuration(alert.StartsAt, alert.EndsAt); dur != "" {
				builder.WriteString(fmt.Sprintf("持续时长: %s\n", dur))
			}
			builder.WriteString(fmt.Sprintf("恢复时间: %s\n", alert.EndsAt.In(loc).Format("2006-01-02 15:04:05")))
		}
	}
	return builder.String()
}

func AlertFormatDingtalk(data template.Data) string {
	var builder strings.Builder
	alertCount := len(data.Alerts)
	loc, _ := time.LoadLocation("Asia/Shanghai")

	if data.Status == "firing" {
		builder.WriteString("### 🔥 Prometheus告警通知\n\n")
		builder.WriteString(">请关注告警信息\n\n")

		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				builder.WriteString("> ---\n")
			}

			inst := alertInstance(alert)
			builder.WriteString(fmt.Sprintf("**状态: <font color=\"%s\">告警中</font>**\n\n", DingTalkMapSeverityColor(alert.Labels["severity"])))
			builder.WriteString(fmt.Sprintf("**告警名称: <font color=\"%s\">%s</font>**\n\n", DingTalkMapSeverityColor(alert.Labels["severity"]), alert.Labels["alertname"]))
			builder.WriteString(fmt.Sprintf("**告警级别: <font color=\"%s\">%s</font>**\n\n", DingTalkMapSeverityColor(alert.Labels["severity"]), MapSeverity(alert.Labels["severity"])))
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						builder.WriteString(fmt.Sprintf("**监控入口:** %s\n\n", inst))
					}
					builder.WriteString(fmt.Sprintf("**接口地址:** `%s`\n\n", addr))
					if svc := alertServiceName(alert); svc != "" {
						builder.WriteString(fmt.Sprintf("**所属服务:** `%s`\n\n", svc))
					}
				} else if svc := alertServiceName(alert); svc != "" {
					builder.WriteString(fmt.Sprintf("**监控服务:** `%s`\n\n", svc))
				} else if inst != "" {
					builder.WriteString(fmt.Sprintf("**监控实例:** %s\n\n", inst))
				}
			} else {
				builder.WriteString(fmt.Sprintf("**监控实例:** %s\n\n", inst))
				if p := alertPath(alert); p != "" {
					builder.WriteString(fmt.Sprintf("**接口路径:** `%s`\n\n", p))
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					builder.WriteString(fmt.Sprintf("**监控对象:** `%s`\n\n", obj))
				}
			}
			if project := alert.Labels["project"]; project != "" {
				builder.WriteString(fmt.Sprintf("**项目名:** %s\n\n", project))
			}
			builder.WriteString(fmt.Sprintf("**告警摘要:** %s\n\n", stripHTMLTags(alert.Annotations["summary"])))
			builder.WriteString(fmt.Sprintf("**触发时间:** %s\n\n", alert.StartsAt.In(loc).Format("2006-01-02 15:04:05")))

			if desc, ok := alert.Annotations["description"]; ok && desc != "" {
				// 钉钉 Markdown 单个 \n 不换行，多行描述需转成段落
				desc = strings.ReplaceAll(stripHTMLTags(desc), "\n", "\n\n")
				builder.WriteString(fmt.Sprintf("**详细描述:** %s\n\n", desc))
			}
		}
	} else if data.Status == "resolved" {
		builder.WriteString("### ✅ Prometheus告警恢复\n\n")
		builder.WriteString("状态: **已恢复**\n\n")

		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				builder.WriteString("> ---\n")
			}

			inst := alertInstance(alert)
			builder.WriteString(fmt.Sprintf("**告警名称**: %s\n\n", alert.Labels["alertname"]))
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						builder.WriteString(fmt.Sprintf("**入口**: %s\n\n", inst))
					}
					builder.WriteString(fmt.Sprintf("**接口地址**: `%s`\n\n", addr))
				} else if svc := alertServiceName(alert); svc != "" {
					builder.WriteString(fmt.Sprintf("**服务**: `%s`\n\n", svc))
				} else if inst != "" {
					builder.WriteString(fmt.Sprintf("**实例**: %s\n\n", inst))
				}
			} else {
				builder.WriteString(fmt.Sprintf("**实例**: %s\n\n", inst))
				if p := alertPath(alert); p != "" {
					builder.WriteString(fmt.Sprintf("**路径**: `%s`\n\n", p))
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					builder.WriteString(fmt.Sprintf("**对象**: `%s`\n\n", obj))
				}
			}
			if project := alert.Labels["project"]; project != "" {
				builder.WriteString(fmt.Sprintf("**项目名**: %s\n\n", project))
			}
			if summary := stripHTMLTags(alert.Annotations["summary"]); summary != "" && alert.Labels["alert_type"] != "nginx_performance" {
				builder.WriteString(fmt.Sprintf("**摘要**: %s\n\n", summary))
			}
			if dur := formatAlertDuration(alert.StartsAt, alert.EndsAt); dur != "" {
				builder.WriteString(fmt.Sprintf("**持续时长**: %s\n\n", dur))
			}
			builder.WriteString(fmt.Sprintf("**恢复时间**: %s\n\n", alert.EndsAt.In(loc).Format("2006-01-02 15:04:05")))
		}
	}

	return builder.String()
}

func AlertFormatWechat(data template.Data) string {
	var msg string
	alertCount := len(data.Alerts)
	loc, _ := time.LoadLocation("Asia/Shanghai")

	if data.Status == "firing" {
		// 检查这批告警中是否包含 P1 (emergency 或 critical) 级别的严重告警
		hasP1 := false
		for _, alert := range data.Alerts {
			sev := alert.Labels["severity"]
			if sev == "critical" || sev == "emergency" {
				hasP1 = true
				break
			}
		}

		if hasP1 {
			// P1 严重告警使用 red 字体高亮并加粗
			msg += "🔥 <font color=\"red\">**Prometheus 告警通知**</font>\n"
		} else {
			// P2/其他告警使用 warning 字体高亮并加粗
			msg += "🔥 <font color=\"warning\">**Prometheus 告警通知**</font>\n"
		}
		msg += "请关注告警信息，相关人员请注意\n"

		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				msg += "\n"
			}

			sev := alert.Labels["severity"]
			isP1Alert := sev == "critical" || sev == "emergency"
			levelStr := MapSeverity(sev)

			if isP1Alert {
				// P1 告警使用 red 字体颜色且加粗
				msg += "> **状态**: <font color=\"red\">**告警中**</font>\n"
				msg += fmt.Sprintf("> **名称**: <font color=\"red\">**%s**</font>\n", alert.Labels["alertname"])
				msg += fmt.Sprintf("> **级别**: <font color=\"red\">**%s**</font>\n", levelStr)
			} else {
				// P2/P3 告警：使用 font color warning 显示为黄/橙色且加粗
				msg += "> **状态**: <font color=\"warning\">**告警中**</font>\n"
				msg += fmt.Sprintf("> **名称**: <font color=\"warning\">**%s**</font>\n", alert.Labels["alertname"])

				if levelStr == "P2" {
					msg += "> **级别**: <font color=\"warning\">**P2**</font>\n"
				} else if levelStr == "P3" {
					msg += "> **级别**: <font color=\"info\">**P3**</font>\n"
				} else {
					msg += fmt.Sprintf("> **级别**: <font color=\"comment\">**%s**</font>\n", levelStr)
				}
			}

			// 项目一栏置于级别之下
			if project := alert.Labels["project"]; project != "" {
				// 项目使用 warning 橙黄色高亮，并使用反单引号显示灰色背景，不加粗
				msg += fmt.Sprintf("> **项目**: <font color=\"warning\">`%s`</font>\n", project)
			}

			inst := alertInstance(alert)
			// 实例/入口一栏
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						msg += fmt.Sprintf("> **入口**: %s\n", inst)
					}
					msg += fmt.Sprintf("> **接口地址**: `%s`\n", addr)
					if svc := alertServiceName(alert); svc != "" {
						msg += fmt.Sprintf("> **服务**: `%s`\n", svc)
					}
				} else if svc := alertServiceName(alert); svc != "" {
					msg += fmt.Sprintf("> **服务**: `%s`\n", svc)
				} else if inst != "" {
					msg += fmt.Sprintf("> **入口**: %s\n", inst)
				}
			} else {
				msg += fmt.Sprintf("> **实例**: %s\n", inst)
				if p := alertPath(alert); p != "" {
					msg += fmt.Sprintf("> **路径**: `%s`\n", p)
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					msg += fmt.Sprintf("> **对象**: `%s`\n", obj)
				}
				msg += fmt.Sprintf("> **摘要**: %s\n", alert.Annotations["summary"])
			}

			// 将描述按照换行拆分，并在每一行前添加块引用前缀 "> "，同时整体放入三反引号 ``` 代码块中，实现微信独立代码块效果
			descLines := strings.Split(alert.Annotations["description"], "\n")
			msg += "> **描述**:\n"
			msg += "> ```\n"
			for _, line := range descLines {
				trimmed := strings.TrimSpace(line)
				if trimmed != "" {
					// 清理 HTML 标签与反单引号，避免在代码块中原样输出 html 文本
					msg += fmt.Sprintf("> %s\n", CleanForCodeBlock(line))
				}
			}
			msg += "> ```\n"
			msg += fmt.Sprintf("> **时间**: %s\n", alert.StartsAt.In(loc).Format("2006-01-02 15:04:05"))
		}
	} else if data.Status == "resolved" {
		msg += "**✅ <font color=\"info\">Prometheus 告警恢复</font>**\n"
		msg += "> **状态**: <font color=\"info\">已恢复</font>\n"
		for i, alert := range data.Alerts {
			if alertCount > 1 && i > 0 {
				msg += "> ---\n"
			}
			inst := alertInstance(alert)
			msg += fmt.Sprintf("> **名称**: %s\n", alert.Labels["alertname"])
			if project := alert.Labels["project"]; project != "" {
				msg += fmt.Sprintf("> **项目**: `%s`\n", project)
			}
			if alert.Labels["alert_type"] == "nginx_performance" {
				if addr := alertInterfaceAddress(alert); addr != "" {
					if inst != "" {
						msg += fmt.Sprintf("> **入口**: %s\n", inst)
					}
					msg += fmt.Sprintf("> **接口地址**: `%s`\n", addr)
				} else if svc := alertServiceName(alert); svc != "" {
					msg += fmt.Sprintf("> **服务**: `%s`\n", svc)
				} else if inst != "" {
					msg += fmt.Sprintf("> **入口**: %s\n", inst)
				}
			} else {
				// 实例不加反引号：空实例时避免企业微信把 `` 渲染成孤立引号（与 firing 分支一致）
				msg += fmt.Sprintf("> **实例**: %s\n", inst)
				if p := alertPath(alert); p != "" {
					msg += fmt.Sprintf("> **路径**: `%s`\n", p)
				} else if obj := alertObjectDesc(alert); obj != "" && obj != inst {
					msg += fmt.Sprintf("> **对象**: `%s`\n", obj)
				}
				if summary := stripHTMLTags(alert.Annotations["summary"]); summary != "" {
					msg += fmt.Sprintf("> **摘要**: %s\n", summary)
				}
			}
			if dur := formatAlertDuration(alert.StartsAt, alert.EndsAt); dur != "" {
				msg += fmt.Sprintf("> **持续**: %s\n", dur)
			}
			msg += fmt.Sprintf("> **时间**: %s\n", alert.EndsAt.In(loc).Format("2006-01-02 15:04:05"))
		}
	}

	return msg
}

// MapSeverity 映射告警等级为标准内部等级（如 P2/P3/P4）
func MapSeverity(severity string) string {
	switch severity {
	case "emergency":
		return "P0"
	case "critical":
		return "P1"
	case "warning":
		return "P2"
	case "info":
		return "P3"
	default:
		return severity
	}
}

// MapSeverityColor 返回告警等级对应的字体颜色（用于企业微信）
// 企业微信 markdown 仅支持 info(绿)/comment(灰)/warning(橙红) 三色，
// warning 为最高强调，emergency/critical 归入 warning
func MapSeverityColor(severity string) string {
	switch severity {
	case "emergency", "critical", "warning":
		return "warning"
	case "info":
		return "info"
	default:
		return "comment"
	}
}

// DingTalkMapSeverityColor 返回告警等级对应的字体颜色（用于钉钉，需十六进制色值）
func DingTalkMapSeverityColor(severity string) string {
	switch severity {
	case "emergency":
		return "#FF0000" // 红色 (P0)
	case "critical":
		return "#FF0000" // 红色 (P1)
	case "warning":
		return "#FFD700" // 黄色 (P2)
	case "info":
		return "#909399"
	default:
		return "#333333"
	}
}

func FilterValidAlerts(alerts []template.Alert) []template.Alert {
	valid := make([]template.Alert, 0)
	for _, alert := range alerts {
		if alert.Labels["severity"] != "none" {
			valid = append(valid, alert)
		}
	}
	return valid
}

// SplitWeChatAlerts 将告警按批次分组，确保每批消息不超过企业微信长度限制
// 返回多个 template.Data，每个包含一部分告警
func SplitWeChatAlerts(data template.Data) []template.Data {
	const maxLength = 4000 // 企业微信限制4096字节，留一些安全边界

	var result []template.Data

	// 如果没有告警，直接返回原数据
	if len(data.Alerts) == 0 {
		return []template.Data{data}
	}

	// 先检查单个告警是否会超长
	singleAlert := template.Data{
		Status: data.Status,
		Alerts: []template.Alert{data.Alerts[0]},
	}
	singleMsg := AlertFormatWechat(singleAlert)

	// 如果单个告警就超长，那只能发送单个告警
	if len(singleMsg) > maxLength {
		log.Printf("[警告] 单个告警消息长度 %d 字节，超过微信限制，将尝试发送", len(singleMsg))
		// 对于超长的单个告警，我们还是尝试发送，让微信返回错误
		for _, alert := range data.Alerts {
			singleData := template.Data{
				Status: data.Status,
				Alerts: []template.Alert{alert},
			}
			result = append(result, singleData)
		}
		return result
	}

	// 动态分组告警
	currentBatch := template.Data{
		Status: data.Status,
		Alerts: []template.Alert{},
	}

	for _, alert := range data.Alerts {
		// 尝试添加当前告警到批次中
		testBatch := template.Data{
			Status: data.Status,
			Alerts: append(currentBatch.Alerts, alert),
		}

		testMsg := AlertFormatWechat(testBatch)

		// 如果添加后超长，先保存当前批次，然后开始新批次
		if len(testMsg) > maxLength {
			if len(currentBatch.Alerts) > 0 {
				result = append(result, currentBatch)
			}
			// 开始新批次
			currentBatch = template.Data{
				Status: data.Status,
				Alerts: []template.Alert{alert},
			}
		} else {
			// 可以添加到当前批次
			currentBatch.Alerts = append(currentBatch.Alerts, alert)
		}
	}

	// 添加最后一个批次
	if len(currentBatch.Alerts) > 0 {
		result = append(result, currentBatch)
	}

	return result
}

var (
	htmlTagRegex  = regexp.MustCompile(`<[^>]*>`)
	backtickRegex = regexp.MustCompile("`")
)

// CleanForCodeBlock 清除文本中的 HTML 标签和反单引号，以便安全放进 ``` 代码块内显示
func CleanForCodeBlock(s string) string {
	s = htmlTagRegex.ReplaceAllString(s, "")
	s = backtickRegex.ReplaceAllString(s, "")
	return s
}

// stripHTMLTags 清除文本中的 HTML 标签（如企业微信专用的 <font color="..."> ），
// 避免这些渠道特定的富文本标记原样泄漏到钉钉等不支持该语法的字段中
func stripHTMLTags(s string) string {
	return htmlTagRegex.ReplaceAllString(s, "")
}
