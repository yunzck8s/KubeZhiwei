package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// amAPIAlert /api/v2/alerts 响应中本系统关心的字段
type amAPIAlert struct {
	Fingerprint string            `json:"fingerprint"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	Status      struct {
		State string `json:"state"` // active / suppressed / unprocessed
	} `json:"status"`
}

// fetchAMActiveAlerts 拉取 Alertmanager 当前全部 active 告警
// （API 默认参数即包含 silenced/inhibited 的 active 告警，无需显式查询参数）
func fetchAMActiveAlerts(apiURL string, client *http.Client) ([]amAPIAlert, map[string]struct{}, error) {
	resp, err := client.Get(strings.TrimRight(apiURL, "/") + "/api/v2/alerts")
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("Alertmanager 返回 %s", resp.Status)
	}
	var alerts []amAPIAlert
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&alerts); err != nil {
		return nil, nil, err
	}
	fps := make(map[string]struct{}, len(alerts))
	for _, a := range alerts {
		if a.Fingerprint != "" {
			fps[a.Fingerprint] = struct{}{}
		}
	}
	return alerts, fps, nil
}

// reconcileAMOnce 执行单次 Alertmanager 对账：
//  1. 将 AM 侧已 active 但本地缺失的告警预热进管道（解决 Pod 重建后告警中心空白及随后恢复丢通知问题）；
//  2. 对本地 am: 告警按宽限期（grace）对账，超过宽限期仍未收到原生 resolved webhook 时合成恢复并补发通知；
//  3. 按独立节奏补发此前投递失败的 AM 恢复通知。
func reconcileAMOnce(p *AlertPipeline, apiURL string, client *http.Client, grace time.Duration, appCfg *config.AppConfig) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resolvedURL, err := ResolveAlertmanagerAPIURL(ctx, apiURL, appCfg)
	if err != nil {
		log.Printf("Alertmanager 对账地址解析失败（本轮跳过）: %v", err)
		return
	}
	if resolvedURL == "" {
		return
	}
	amAlerts, fps, err := fetchAMActiveAlerts(resolvedURL, client)
	if err != nil {
		// 拉取失败时不做任何清理，避免误伤 firing 告警
		log.Printf("Alertmanager 对账拉取失败（本轮跳过）: %v", err)
		return
	}

	now := time.Now()
	var projectName string
	if appCfg != nil {
		projectName = ProjectName()
	}

	// 1. 预热本地缺失的存量 active 告警：
	//    跳过 AM 侧已标记 suppressed（已被 AM 静默或抑制）的告警，避免重启预热时误将其当作 notified=true 的 firing 告警展示或随后误发 resolved；
	//    fetchAMActiveAlerts 返回的 fps 仍保留全部活跃指纹，确保此前已发过 firing 通知的告警在升级被抑制期间不会触发虚假 resolved 通知。
	seedList := make([]template.Alert, 0, len(amAlerts))
	for _, a := range amAlerts {
		if a.Fingerprint == "" || a.Labels["severity"] == "none" || strings.EqualFold(a.Status.State, "suppressed") {
			continue
		}
		if appCfg != nil && !appCfg.ShouldSendAlert(a.Labels["alertname"], a.Labels["severity"]) {
			continue
		}
		labels := make(template.KV, len(a.Labels)+1)
		for k, v := range a.Labels {
			labels[k] = v
		}
		if projectName != "" {
			labels["project"] = projectName
		}
		ann := make(template.KV, len(a.Annotations))
		for k, v := range a.Annotations {
			ann[k] = v
		}
		seedList = append(seedList, template.Alert{
			Status:      "firing",
			Labels:      labels,
			Annotations: ann,
			StartsAt:    a.StartsAt,
			Fingerprint: a.Fingerprint,
		})
	}
	if seeded := p.SeedAMAlerts(seedList, now); seeded > 0 {
		log.Printf("Alertmanager 对账：预热 %d 条存量 active 告警到本地管道", seeded)
	}

	// 2. 宽限期对账：超过 grace 仍不在 AM active 列表时合成恢复并补发通知
	resolved := p.ReconcileAMWithGrace(fps, now, grace)
	if len(resolved) == 0 {
		return
	}
	log.Printf("Alertmanager 对账：处理 %d 条恢复通知（含失败重试）", len(resolved))

	data := template.Data{Status: "resolved", Alerts: resolved}
	raw, _ := json.Marshal(data)
	direct := pulsehub.Forward(pulsehub.OriginAlertmanager, raw)
	if !direct {
		return
	}
	var fallbackNotifiers map[string][]string
	if nc := config.GetNotificationConfig(); nc != nil {
		fallbackNotifiers = nc.Notifiers
	}
	if ok := sendAlertBatches([]template.Data{data}, fallbackNotifiers); !ok {
		log.Printf("Alertmanager 恢复通知投递失败：告警保持 resolved，等待独立通知重试")
	}
}

// StartAlertmanagerReconcile 启动对 Alertmanager 的定期对账 goroutine：
// 启动后立即执行一次预热与对账，之后按 interval 周期对账。apiURL 为空或 "off" 时不启动。
func StartAlertmanagerReconcile(p *AlertPipeline, apiURL, intervalStr string, appCfg ...*config.AppConfig) {
	StartAlertmanagerReconcileWithContext(context.Background(), p, apiURL, intervalStr, appCfg...)
}

// StartAlertmanagerReconcileWithContext 启动支持 ctx 取消的 Alertmanager 定期对账 goroutine。
func StartAlertmanagerReconcileWithContext(ctx context.Context, p *AlertPipeline, apiURL, intervalStr string, appCfg ...*config.AppConfig) {
	if p == nil || apiURL == "" || apiURL == "off" {
		return
	}
	go RunAlertmanagerReconcile(ctx, p, apiURL, intervalStr, appCfg...)
}

// RunAlertmanagerReconcile 在当前协程内阻塞运行 Alertmanager 定期对账循环直到 ctx 取消（供 HALeaderManager 跟踪等待退出）。
func RunAlertmanagerReconcile(ctx context.Context, p *AlertPipeline, apiURL, intervalStr string, appCfg ...*config.AppConfig) {
	if p == nil || apiURL == "" || apiURL == "off" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	interval, err := time.ParseDuration(intervalStr)
	if err != nil || interval <= 0 {
		interval = time.Minute
	}
	var cfg *config.AppConfig
	if len(appCfg) > 0 {
		cfg = appCfg[0]
	}
	client := &http.Client{Timeout: 10 * time.Second}
	log.Printf("Alertmanager 对账已启动：api_url=%s interval=%s grace=%s", apiURL, interval, ReconcileDefaultGracePeriod)
	if ctx.Err() != nil {
		return
	}
	reconcileAMOnce(p, apiURL, client, ReconcileDefaultGracePeriod, cfg)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcileAMOnce(p, apiURL, client, ReconcileDefaultGracePeriod, cfg)
		}
	}
}
