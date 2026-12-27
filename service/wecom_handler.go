package service

import (
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/utils"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/prometheus/alertmanager/template"
)

// GinAlertHandler 处理告警：先执行有效性及规则过滤，再转发 PulseHub（已接入时）并按需自行发送
func GinAlertHandler(notifiers map[string][]string, enabledClients []string, appConfig *config.AppConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.String(http.StatusMethodNotAllowed, "仅支持POST请求")
			return
		}

		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.String(http.StatusBadRequest, "读取请求体失败")
			return
		}
		var data template.Data
		if err := json.Unmarshal(raw, &data); err != nil {
			log.Printf("解析Alertmanager请求失败: %v", err)
			c.String(http.StatusBadRequest, "无效的请求体")
			return
		}

		filtered, emptyMsg := filterAlertmanagerAlerts(data.Alerts, appConfig)
		if len(filtered) == 0 {
			c.String(http.StatusOK, emptyMsg)
			return
		}
		data.Alerts = filtered
		forwardRaw, err := json.Marshal(data)
		if err != nil {
			forwardRaw = raw
		}

		if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.HAEnabled {
			if err := EnqueueWebhookAlert(c.Request.Context(), forwardRaw); err != nil {
				c.String(http.StatusInternalServerError, fmt.Sprintf("告警入队失败: %v", err))
				return
			}
			c.String(http.StatusOK, "告警已入队 HA 处理队列")
			return
		}

		direct := pulsehub.Forward(pulsehub.OriginAlertmanager, forwardRaw)
		c.String(deliverAlertData(data, notifiers, appConfig, direct))
	}
}

// RedirectAlertmanagerPayload PulseHub 降级时补发未送达报文：走与 webhook 相同的过滤与管道，强制直发
func RedirectAlertmanagerPayload(notifiers map[string][]string, appConfig *config.AppConfig) func(raw []byte) {
	return func(raw []byte) {
		var data template.Data
		if err := json.Unmarshal(raw, &data); err != nil {
			log.Printf("[PulseHub] 补发报文解析失败: %v", err)
			return
		}
		status, msg := deliverAlertData(data, notifiers, appConfig, true)
		log.Printf("[PulseHub] 降级补发：%d %s", status, msg)
	}
}

// filterAlertmanagerAlerts 过滤 severity=none 及被配置规则拦截的告警
func filterAlertmanagerAlerts(alerts []template.Alert, appConfig *config.AppConfig) ([]template.Alert, string) {
	validAlerts := utils.FilterValidAlerts(alerts)
	if len(validAlerts) == 0 {
		log.Println("所有告警的 severity 都为 none，忽略发送")
		return nil, "无有效告警，无需发送"
	}
	if appConfig == nil {
		return validAlerts, ""
	}
	filteredAlerts := make([]template.Alert, 0, len(validAlerts))
	for _, alert := range validAlerts {
		alertName := alert.Labels["alertname"]
		severity := alert.Labels["severity"]

		if appConfig.ShouldSendAlert(alertName, severity) {
			filteredAlerts = append(filteredAlerts, alert)
			log.Printf("告警 [%s] 级别 [%s] 通过过滤规则", alertName, severity)
		} else {
			log.Printf("告警 [%s] 级别 [%s] 被过滤规则拦截", alertName, severity)
		}
	}
	if len(filteredAlerts) == 0 {
		log.Println("所有告警都被过滤规则拦截，忽略发送")
		return nil, "所有告警都被过滤，无需发送"
	}
	return filteredAlerts, ""
}

// deliverAlertData 过滤 → 注入项目名 → 告警管道 → 扇出；direct 为 false 时只更新管道状态不发送
func deliverAlertData(data template.Data, notifiers map[string][]string, appConfig *config.AppConfig, direct bool) (int, string) {
	filteredAlerts, emptyMsg := filterAlertmanagerAlerts(data.Alerts, appConfig)
	if len(filteredAlerts) == 0 {
		return http.StatusOK, emptyMsg
	}

	// 替换为过滤后的告警
	data.Alerts = filteredAlerts
	log.Printf("过滤后剩余 %d 个告警将被发送", len(filteredAlerts))

	// 注入现场（项目）名称，与自动dump通知中的「项目名」一致
	if projectName := ProjectName(); projectName != "" {
		for i := range data.Alerts {
			if data.Alerts[i].Labels == nil {
				data.Alerts[i].Labels = template.KV{}
			}
			data.Alerts[i].Labels["project"] = projectName
		}
	}

	// 统一告警管道：静默 → 抑制 → 去重/重复间隔/恢复
	if AlertPipe != nil {
		processed := AlertPipe.Process(data.Alerts)
		if len(processed) == 0 {
			log.Println("所有告警被静默/抑制/重复间隔拦截，无需发送")
			return http.StatusOK, "告警被管道拦截，无需发送"
		}
		data.Alerts = processed
	}

	// 接管模式下由 PulseHub 负责推送；kubea 仍走完上面的管道以维持告警状态（AI 分诊、告警中心依赖）
	if !direct {
		return http.StatusOK, "已转发 PulseHub，由 PulseHub 负责推送"
	}

	// 渠道格式化按整批 Status 渲染，firing 与 resolved 必须拆批发送
	firingAlerts, resolvedAlerts := SplitAlertsByStatus(data.Alerts)
	var datas []template.Data
	if len(firingAlerts) > 0 {
		d := data
		d.Status = "firing"
		d.Alerts = firingAlerts
		datas = append(datas, d)
	}
	if len(resolvedAlerts) > 0 {
		d := data
		d.Status = "resolved"
		d.Alerts = resolvedAlerts
		datas = append(datas, d)
	}

	failedClients := fanOutAlertDatas(datas, notifiers, "")
	if len(failedClients) > 0 {
		return http.StatusInternalServerError, fmt.Sprintf("部分客户端发送失败: %v", failedClients)
	}
	return http.StatusOK, "告警已成功发送到所有客户端"
}

// sendAlertBatches 将已按 status 拆分的告警批次扇出到全部启用渠道；返回是否全部发送成功
func sendAlertBatches(datas []template.Data, fallbackNotifiers map[string][]string) bool {
	failed := fanOutAlertDatas(datas, fallbackNotifiers, "")
	return len(failed) == 0
}

// fanOutAlertDatas 按状态分批扇出告警到全部通知渠道；
// 若某个状态批次在所有已配置渠道上均发送失败，则自动调用 AlertPipe.Rollback 恢复可重试状态；
// AM resolved 仅进入独立通知重试队列，不会回写活动告警；内部周期源仍由原周期检测重新产出。
// 若部分渠道成功、部分失败，记录已成功渠道并标记 pendingRetry，使上游重试不被 repeat_interval 吞噬且不重复发送给已成功渠道；
// 若全渠道发送成功，将成功渠道持久化并清理 pendingRetry。
func fanOutAlertDatas(datas []template.Data, fallbackNotifiers map[string][]string, cycleSource string) []string {
	merged := fallbackNotifiers
	if NotifyStore != nil {
		merged = NotifyStore.Merged()
	}

	var mu sync.Mutex
	failedClients := make([]string, 0)

	for _, d := range datas {
		var wg sync.WaitGroup
		var attempted int32
		var succeeded int32

		var batchMu sync.Mutex
		var succeededClients []string
		var batchFailedClients []string
		addSucceeded := func(label string) {
			batchMu.Lock()
			succeededClients = append(succeededClients, label)
			batchMu.Unlock()
		}
		addFailure := func(label string) {
			mu.Lock()
			failedClients = append(failedClients, label)
			mu.Unlock()
			batchMu.Lock()
			batchFailedClients = append(batchFailedClients, label)
			batchMu.Unlock()
		}

		for client, urls := range merged {
			if len(urls) == 0 {
				log.Printf("客户端 %s 未配置", client)
				continue
			}

			multi := len(urls) > 1
			for i, url := range urls {
				label := client
				if multi {
					label = fmt.Sprintf("%s#%d", client, i+1)
				}

				// 检查该渠道在当前重试周期是否已成功送达此批告警；若已全部送达则跳过，避免重复骚扰
				allDelivered := false
				if AlertPipe != nil && len(d.Alerts) > 0 {
					allDelivered = true
					for _, a := range d.Alerts {
						if !AlertPipe.IsChannelDelivered(alertKey(a), label) {
							allDelivered = false
							break
						}
					}
				}
				if allDelivered {
					log.Printf("[%s] 该批告警（%d条）在当前重试周期已成功送达，跳过重复投递", label, len(d.Alerts))
					atomic.AddInt32(&attempted, 1)
					atomic.AddInt32(&succeeded, 1)
					addSucceeded(label)
					continue
				}

				atomic.AddInt32(&attempted, 1)
				wg.Add(1)
				go func(client, url, label string, batch template.Data) {
					defer wg.Done()

					if client == "wechat" {
						alertBatches := utils.SplitWeChatAlerts(batch)
						log.Printf("[%s] %s 告警分为 %d 批发送", client, batch.Status, len(alertBatches))

						batchSuccess := 0
						for idx, batchData := range alertBatches {
							message := WeChatMessage{
								MsgType: "markdown",
								Markdown: MarkdownMessage{
									Content: utils.AlertFormatWechat(batchData),
								},
							}
							log.Printf("[%s] 发送第 %d/%d 批消息，包含 %d 个告警", client, idx+1, len(alertBatches), len(batchData.Alerts))
							if err := SendAlert(client, url, message); err != nil {
								log.Printf("[%s] 第 %d 批消息发送失败: %v", client, idx+1, err)
							} else {
								log.Printf("[%s] 第 %d 批消息发送成功", client, idx+1)
								batchSuccess++
							}
							if idx < len(alertBatches)-1 {
								time.Sleep(200 * time.Millisecond)
							}
						}
						if batchSuccess > 0 {
							atomic.AddInt32(&succeeded, 1)
							if batchSuccess == len(alertBatches) {
								addSucceeded(label)
							}
						}
						if batchSuccess != len(alertBatches) {
							addFailure(fmt.Sprintf("%s(%d/%d批成功)", label, batchSuccess, len(alertBatches)))
						}
						return
					}

					message, err := formatMessageForClient(client, batch)
					if err != nil {
						log.Printf("[%s] 格式化消息失败: %v", client, err)
						addFailure(label)
						return
					}
					if err := SendAlert(client, url, message); err != nil {
						log.Printf("[%s] 发送告警失败: %v", client, err)
						addFailure(label)
					} else {
						log.Printf("[%s] 告警发送成功", client)
						atomic.AddInt32(&succeeded, 1)
						addSucceeded(label)
					}
				}(client, url, label, d)
			}
		}

		wg.Wait()

		att := atomic.LoadInt32(&attempted)
		succ := atomic.LoadInt32(&succeeded)
		if att > 0 && AlertPipe != nil {
			if succ == 0 {
				log.Printf("[AlertPipeline] %s 批次所有渠道均发送失败，登记 %d 条告警通知重试", d.Status, len(d.Alerts))
				AlertPipe.Rollback(cycleSource, d.Alerts)
			} else if len(batchFailedClients) > 0 {
				log.Printf("[AlertPipeline] %s 批次部分渠道发送失败 (%v)，已成功渠道 (%v) 记入状态并开启重试放行",
					d.Status, batchFailedClients, succeededClients)
				AlertPipe.RecordPartialDelivery(cycleSource, d.Alerts, succeededClients, batchFailedClients)
			} else {
				AlertPipe.RecordDeliverySuccess(d.Alerts, succeededClients)
			}
		}
	}

	return failedClients
}

func formatMessageForClient(client string, data template.Data) (interface{}, error) {
	switch client {
	case "wechat":
		log.Printf("转换企业微信格式")
		return WeChatMessage{
			MsgType: "markdown",
			Markdown: MarkdownMessage{
				Content: utils.AlertFormatWechat(data),
			},
		}, nil
	case "dingtalk":
		log.Printf("转换钉钉格式")
		return DingTalkMessage{
			MsgType: "markdown",
			Markdown: DingTalkMarkdown{
				Title: "Prometheus告警",
				Text:  utils.AlertFormatDingtalk(data),
			},
		}, nil
	case "feishu":
		log.Printf("转换飞书格式")
		return FeishuMessage{
			MsgType: "text",
			Content: FeishuContent{
				Text: utils.AlertFormatFeishu(data),
			},
		}, nil
	default:
		return nil, fmt.Errorf("未知客户端类型: %s", client)
	}
}
