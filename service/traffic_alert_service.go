package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/utils"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// TrafficAlertService 流量告警服务
type TrafficAlertService struct {
	clickhouseService *ClickHouseService
	config            *config.AppConfig
	notifiers         map[string][]string
	enabledClients    []string
	stateMu           sync.Mutex
	runCancel         context.CancelFunc
	runDone           chan struct{}
}

// NewTrafficAlertService 创建流量告警服务实例
func NewTrafficAlertService(clickhouseService *ClickHouseService, cfg *config.AppConfig, notifiers map[string][]string, enabledClients []string) *TrafficAlertService {
	return &TrafficAlertService{
		clickhouseService: clickhouseService,
		config:            cfg,
		notifiers:         notifiers,
		enabledClients:    enabledClients,
	}
}

// Start 启动流量告警服务
func (t *TrafficAlertService) Start() { t.StartWithContext(context.Background()) }

// StartWithContext 使用可取消上下文启动流量告警服务（停机或退租时立即中止在途 ClickHouse 查询）。
func (t *TrafficAlertService) StartWithContext(parent context.Context) {
	if t == nil || t.config == nil || !t.config.TrafficAlert.Enabled {
		log.Println("大流量告警功能未启用")
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	t.stateMu.Lock()
	if t.runDone != nil || parent.Err() != nil {
		t.stateMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	t.runCancel = cancel
	t.runDone = done
	t.stateMu.Unlock()

	log.Printf("启动大流量告警服务，检查间隔: %d秒", t.config.TrafficAlert.CheckInterval)
	go t.monitorTraffic(runCtx, done)
}

// Stop 停止流量告警服务
func (t *TrafficAlertService) Stop() {
	if t == nil {
		return
	}
	t.stateMu.Lock()
	cancel, done := t.runCancel, t.runDone
	t.stateMu.Unlock()
	if done == nil {
		return
	}
	cancel()
	log.Println("正在停止大流量告警服务...")
	<-done
	log.Println("大流量告警服务已停止")
}

// monitorTraffic 监控流量的主循环
func (t *TrafficAlertService) monitorTraffic(ctx context.Context, done chan struct{}) {
	defer func() {
		t.stateMu.Lock()
		t.runCancel = nil
		t.runDone = nil
		close(done)
		t.stateMu.Unlock()
	}()

	ticker := time.NewTicker(time.Duration(t.config.TrafficAlert.CheckInterval) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			t.checkAndAlert(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// checkAndAlert 检查流量异常并发送告警（含恢复通知）
func (t *TrafficAlertService) checkAndAlert(runCtx context.Context) {
	if runCtx.Err() != nil {
		return
	}
	log.Println("开始检查大流量异常...")

	aggregateCtx, cancelAggregate := context.WithTimeout(runCtx, 30*time.Second)
	trafficStats, err := t.clickhouseService.CheckTrafficAnomaliesWithContext(aggregateCtx)
	cancelAggregate()
	if err != nil {
		if runCtx.Err() == nil {
			log.Printf("查询流量异常失败: %v", err)
		}
		return
	}
	if runCtx.Err() != nil {
		return
	}

	var alerts []template.Alert
	if len(trafficStats) == 0 {
		log.Println("未发现流量异常")
	} else {
		log.Printf("发现 %d 个流量异常", len(trafficStats))
		// Spend one short budget on optional examples for the whole cycle.
		detailCtx, cancelDetails := context.WithTimeout(runCtx, 3*time.Second)
		defer cancelDetails()
		alerts = make([]template.Alert, 0, len(trafficStats))
		for _, stat := range trafficStats {
			if runCtx.Err() != nil {
				return
			}
			var largeRequests []NginxAccessLog
			if detailCtx.Err() == nil {
				details, err := t.clickhouseService.GetRecentLargeRequestsWithContext(detailCtx, stat.Domain, stat.TopPath, 5)
				if err == nil {
					largeRequests = details
				} else if runCtx.Err() == nil {
					log.Printf("获取大请求详情失败: %v", err)
				}
			}
			alert := t.createTrafficAlert(stat, largeRequests)
			if t.config != nil && !t.config.ShouldSendAlert(alert.Labels["alertname"], alert.Labels["severity"]) {
				continue
			}
			alerts = append(alerts, alert)
		}
	}

	t.processAndDeliverCycle(runCtx, alerts)
}

// CheckTrafficAnomaliesWithContext 带取消上下文检查流量异常（统一过滤 WebSocket 请求，避免长连接断开累计字节误报）
func (c *ClickHouseService) CheckTrafficAnomaliesWithContext(ctx context.Context) ([]TrafficStats, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		timeWindow        int
		requestThreshold  int64
		responseThreshold int64
		countThreshold    int
	)
	if c.config != nil {
		timeWindow = c.config.TrafficAlert.TimeWindow
		requestThreshold = c.config.TrafficAlert.RequestSizeThreshold
		responseThreshold = c.config.TrafficAlert.ResponseSizeThreshold
		countThreshold = c.config.TrafficAlert.CountThreshold
	}

	settings := c.currentSLASettings()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", true)

	query := `
		SELECT
			domain,
			top_path,
			count(*) as total_count,
			avg(request_length) as avg_request_size,
			avg(response_length) as avg_response_size,
			max(request_length) as max_request_size,
			max(response_length) as max_response_size,
			countIf(request_length > ?) as large_request_count,
			countIf(response_length > ?) as large_response_count
		FROM nginxlogs.nginx_access
		WHERE timestamp >= now() - INTERVAL ? MINUTE` + wsClause + `
		GROUP BY domain, top_path
		HAVING large_request_count >= ? OR large_response_count >= ?
		ORDER BY total_count DESC
		LIMIT 100
	`

	args := make([]interface{}, 0, 5+len(wsArgs))
	args = append(args, requestThreshold, responseThreshold, timeWindow)
	args = append(args, wsArgs...)
	args = append(args, countThreshold, countThreshold)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询流量异常数据失败: %w", err)
	}
	defer rows.Close()

	results := make([]TrafficStats, 0)
	for rows.Next() {
		var stat TrafficStats
		if err := rows.Scan(
			&stat.Domain,
			&stat.TopPath,
			&stat.TotalCount,
			&stat.AvgRequestSize,
			&stat.AvgResponseSize,
			&stat.MaxRequestSize,
			&stat.MaxResponseSize,
			&stat.LargeRequestCount,
			&stat.LargeResponseCount,
		); err != nil {
			log.Printf("扫描查询结果失败: %v", err)
			continue
		}
		results = append(results, stat)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历查询结果失败: %w", err)
	}

	return results, nil
}

// GetRecentLargeRequestsWithContext 带取消上下文获取最近的大请求详情（统一过滤 WebSocket 请求）
func (c *ClickHouseService) GetRecentLargeRequestsWithContext(ctx context.Context, domain, topPath string, limit int) ([]NginxAccessLog, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		requestThreshold  int64
		responseThreshold int64
		timeWindow        int
	)
	if c.config != nil {
		requestThreshold = c.config.TrafficAlert.RequestSizeThreshold
		responseThreshold = c.config.TrafficAlert.ResponseSizeThreshold
		timeWindow = c.config.TrafficAlert.TimeWindow
	}

	settings := c.currentSLASettings()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", true)

	query := `
		SELECT
			timestamp, server_ip, domain, request_method, status, top_path, path,
			request_length, response_length, client_ip, responsetime
		FROM nginxlogs.nginx_access
		WHERE timestamp >= now() - INTERVAL ? MINUTE
			AND domain = ?
			AND top_path = ?
			AND (request_length > ? OR response_length > ?)` + wsClause + `
		ORDER BY timestamp DESC
		LIMIT ?
	`

	args := make([]interface{}, 0, 6+len(wsArgs))
	args = append(args, timeWindow, domain, topPath, requestThreshold, responseThreshold)
	args = append(args, wsArgs...)
	args = append(args, limit)

	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询大请求详情失败: %w", err)
	}
	defer rows.Close()

	results := make([]NginxAccessLog, 0)
	for rows.Next() {
		var log NginxAccessLog
		if err := rows.Scan(
			&log.Timestamp,
			&log.ServerIP,
			&log.Domain,
			&log.RequestMethod,
			&log.Status,
			&log.TopPath,
			&log.Path,
			&log.RequestLength,
			&log.ResponseLength,
			&log.ClientIP,
			&log.ResponseTime,
		); err != nil {
			continue
		}
		results = append(results, log)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历大请求详情失败: %w", err)
	}
	return results, nil
}

// processAndDeliverCycle 驱动单轮大流量告警过 PulseHub 与 AlertPipe，并扇出 firing 与 resolved 通知
func (t *TrafficAlertService) processAndDeliverCycle(ctx context.Context, alerts []template.Alert) {
	if ctx.Err() != nil {
		return
	}
	// 本轮全量异常先转发 PulseHub（已接入时）；接管模式下由 PulseHub 负责推送
	direct := pulsehub.ForwardCycle(pulsehub.OriginTraffic, alerts)
	if ctx.Err() != nil {
		return
	}

	// 统一告警管道：静默 → 抑制 → 去重/重复间隔/恢复（注意：alerts 为空时也必须进入以产出 resolved！）
	if AlertPipe != nil {
		alerts = AlertPipe.ProcessCycle("traffic", alerts)
	}
	if len(alerts) == 0 {
		return
	}
	if !direct {
		log.Printf("大流量检查：%d 条告警已转发 PulseHub，由 PulseHub 负责推送", len(alerts))
		return
	}

	// firing 与 resolved 拆批发送（渠道格式化按整批 Status 渲染）
	firing, resolved := SplitAlertsByStatus(alerts)
	log.Printf("大流量检查：发送 firing %d 条，resolved %d 条", len(firing), len(resolved))
	if len(firing) > 0 {
		if ok := t.fanOut(ctx, template.Data{Status: "firing", Alerts: firing}); !ok && AlertPipe != nil {
			AlertPipe.Rollback("traffic", firing)
		}
	}
	if len(resolved) > 0 {
		if ok := t.fanOut(ctx, template.Data{Status: "resolved", Alerts: resolved}); !ok && AlertPipe != nil {
			AlertPipe.Rollback("traffic", resolved)
		}
	}
}

// fanOut 将一批告警扇出到所有启用的客户端；返回是否至少有一个渠道发送成功（或无需发送）
func (t *TrafficAlertService) fanOut(ctx context.Context, data template.Data) bool {
	if ctx.Err() != nil {
		return false
	}
	var wg sync.WaitGroup
	var attempted int32
	var succeeded int32

	merged := t.notifiers
	if NotifyStore != nil {
		merged = NotifyStore.Merged()
	}
	for client, urls := range merged {
		if len(urls) == 0 {
			log.Printf("客户端 %s 未配置", client)
			continue
		}

		for _, url := range urls {
			atomic.AddInt32(&attempted, 1)
			wg.Add(1)
			go func(client, url string) {
				defer wg.Done()
				if t.sendAlert(ctx, client, url, data) {
					atomic.AddInt32(&succeeded, 1)
				}
			}(client, url)
		}
	}
	wg.Wait()
	return atomic.LoadInt32(&attempted) == 0 || atomic.LoadInt32(&succeeded) > 0
}

// createTrafficAlert 创建流量告警对象
func (t *TrafficAlertService) createTrafficAlert(stat TrafficStats, largeRequests []NginxAccessLog) template.Alert {
	now := time.Now()

	// 生成告警摘要
	summary := fmt.Sprintf("域名 %s 路径 %s 发现大流量异常", stat.Domain, stat.TopPath)
	if strings.TrimSpace(stat.Domain) == "" {
		summary = fmt.Sprintf("路径 %s 发现大流量异常", stat.TopPath)
	}

	// 生成详细描述
	description := fmt.Sprintf(
		"在过去 %d 分钟内:\n"+
			"• 总请求数: %d\n"+
			"• 大请求数量: %d (阈值: %s)\n"+
			"• 大响应数量: %d (阈值: %s)\n"+
			"• 平均请求大小: %.2f 字节\n"+
			"• 平均响应大小: %.2f 字节\n"+
			"• 最大请求大小: %d 字节\n"+
			"• 最大响应大小: %d 字节",
		t.config.TrafficAlert.TimeWindow,
		stat.TotalCount,
		stat.LargeRequestCount,
		formatBytes(t.config.TrafficAlert.RequestSizeThreshold),
		stat.LargeResponseCount,
		formatBytes(t.config.TrafficAlert.ResponseSizeThreshold),
		stat.AvgRequestSize,
		stat.AvgResponseSize,
		stat.MaxRequestSize,
		stat.MaxResponseSize,
	)

	// 添加详细的大请求信息
	if len(largeRequests) > 0 {
		description += "\n\n最近的大请求示例:"
		for i, req := range largeRequests {
			if i >= 3 { // 最多显示3个例子
				break
			}
			description += fmt.Sprintf(
				"\n%d. %s %s %s (请求:%d字节, 响应:%d字节, 耗时:%.3fs)",
				i+1,
				req.Timestamp.Format("15:04:05"),
				req.RequestMethod,
				req.Path,
				req.RequestLength,
				req.ResponseLength,
				req.ResponseTime,
			)
		}
	}

	labels := template.KV{
		"alertname":  "异常流量告警",
		"severity":   "warning",
		"instance":   stat.Domain,
		"path":       stat.TopPath,
		"domain":     stat.Domain,
		"top_path":   stat.TopPath,
		"source":     "clickhouse",
		"alert_type": "traffic",
	}
	// 注入现场（项目）名称，与自动dump通知中的「项目名」一致
	if t.config != nil {
		if projectName := ProjectName(); projectName != "" {
			labels["project"] = projectName
		}
	}

	return template.Alert{
		Status: "firing",
		Labels: labels,
		Annotations: template.KV{
			"summary":     summary,
			"description": description,
		},
		StartsAt: now,
		EndsAt:   time.Time{}, // 空时间表示告警仍在进行中
	}
}

// sendAlert 发送告警到指定客户端，返回是否发送成功
func (t *TrafficAlertService) sendAlert(ctx context.Context, client, webhookURL string, data template.Data) bool {
	if ctx.Err() != nil {
		return false
	}
	log.Printf("向 %s 发送大流量告警", client)

	// 企业微信需要特殊处理消息长度限制
	if client == "wechat" {
		alertBatches := utils.SplitWeChatAlerts(data)
		log.Printf("[%s] 大流量告警分为 %d 批发送", client, len(alertBatches))

		batchSuccess := 0
		for i, batchData := range alertBatches {
			if ctx.Err() != nil {
				break
			}
			message := WeChatMessage{
				MsgType: "markdown",
				Markdown: MarkdownMessage{
					Content: utils.AlertFormatWechat(batchData),
				},
			}

			if err := SendAlertWithContext(ctx, client, webhookURL, message); err != nil {
				log.Printf("[%s] 第 %d 批大流量告警发送失败: %v", client, i+1, err)
			} else {
				log.Printf("[%s] 第 %d 批大流量告警发送成功", client, i+1)
				batchSuccess++
			}

			if i < len(alertBatches)-1 {
				select {
				case <-ctx.Done():
					return batchSuccess > 0
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
		return batchSuccess > 0
	}

	var message interface{}
	switch client {
	case "dingtalk":
		message = DingTalkMessage{
			MsgType: "markdown",
			Markdown: DingTalkMarkdown{
				Title: "大流量告警",
				Text:  utils.AlertFormatDingtalk(data),
			},
		}
	case "feishu":
		message = FeishuMessage{
			MsgType: "text",
			Content: FeishuContent{
				Text: utils.AlertFormatFeishu(data),
			},
		}
	default:
		log.Printf("未知客户端类型: %s", client)
		return false
	}

	if err := SendAlertWithContext(ctx, client, webhookURL, message); err != nil {
		log.Printf("[%s] 大流量告警发送失败: %v", client, err)
		return false
	}
	log.Printf("[%s] 大流量告警发送成功", client)
	return true
}

// formatBytes 格式化字节数为可读格式
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
