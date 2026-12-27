package service

import (
	"fmt"
	"strings"
	"time"
)

func extractScheduleHealthLevel(md string) string {
	checked := 0
	for _, raw := range strings.Split(md, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		cleaned := strings.TrimSpace(strings.TrimLeft(strings.ReplaceAll(line, "*", ""), "#> "))
		lower := strings.ToLower(cleaned)
		if strings.Contains(cleaned, "健康等级") || strings.Contains(lower, "health level") || strings.Contains(lower, "health_level") {
			val := cleaned
			if idx := strings.IndexAny(cleaned, ":："); idx >= 0 {
				val = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(cleaned[idx:], ":"), "："))
			}
			if level := classifyHealthKeyword(val); level != ScheduleHealthUnknown {
				return level
			}
		}
		checked++
		if checked >= 8 {
			break
		}
	}
	return ScheduleHealthUnknown
}

func classifyHealthKeyword(val string) string {
	v := strings.ToLower(strings.TrimSpace(val))
	switch {
	case strings.Contains(v, "异常") || strings.Contains(v, "严重") || strings.Contains(v, "critical") || strings.Contains(v, "unhealthy") || strings.Contains(v, "error"):
		return ScheduleHealthCritical
	case strings.Contains(v, "需关注") || strings.Contains(v, "警告") || strings.Contains(v, "亚健康") || strings.Contains(v, "warning") || strings.Contains(v, "degraded"):
		return ScheduleHealthWarning
	case strings.Contains(v, "健康") || strings.Contains(v, "正常") || strings.Contains(v, "healthy") || v == "ok":
		return ScheduleHealthHealthy
	default:
		return ScheduleHealthUnknown
	}
}

func scheduleHealthLabel(level string) string {
	switch level {
	case ScheduleHealthHealthy:
		return "健康"
	case ScheduleHealthWarning:
		return "需关注"
	case ScheduleHealthCritical:
		return "异常"
	default:
		return "未知"
	}
}

func weComHealthBadge(level string) string {
	switch level {
	case ScheduleHealthHealthy:
		return `<font color="info">✅ 健康</font>`
	case ScheduleHealthWarning:
		return `<font color="comment">⚠️ 需关注</font>`
	case ScheduleHealthCritical:
		return `<font color="warning">🚨 异常</font>`
	default:
		return `<font color="comment">❔ 未知</font>`
	}
}

func buildScheduleWeComCard(title, healthLevel string, finishedAt time.Time, durationMs int64, summaryMd, sessionLink string) string {
	summary := StripFencesForWeComSummary(summaryMd, 600)
	if summary == "" {
		summary = "巡检已完成，详见离线 HTML 报告。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**[AI 定时巡检] %s**\n", title)
	fmt.Fprintf(&b, "> 健康等级：%s\n", weComHealthBadge(healthLevel))
	fmt.Fprintf(&b, "> 完成时间：%s（耗时 %s）\n\n%s", finishedAt.Format("2006-01-02 15:04:05"), formatScheduleDuration(durationMs), summary)
	if sessionLink != "" {
		fmt.Fprintf(&b, "\n\n[在 KubeZhiwei 控制台查看与追问](%s)", sessionLink)
	}
	return b.String()
}

func computeDurationMs(startedAt string, finishedAt time.Time) int64 {
	t, err := time.Parse(time.RFC3339, startedAt)
	if err != nil {
		return 0
	}
	if ms := finishedAt.Sub(t).Milliseconds(); ms > 0 {
		return ms
	}
	return 0
}

func formatScheduleDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := float64(ms) / 1000.0
	if sec < 60 {
		return fmt.Sprintf("%.1fs", sec)
	}
	return fmt.Sprintf("%dm%02ds", int(sec)/60, int(sec)%60)
}

func currentScheduleClusterName() string {
	if cluster := K8s.Normalize(""); cluster != "" {
		return cluster
	}
	return "default"
}
