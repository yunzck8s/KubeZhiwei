package service

import (
	"context"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/utils"
	"log"
	"sync"
	"time"
)

const (
	clickHouseRetryInitialBackoff = 5 * time.Second
	clickHouseRetryMaxBackoff     = 30 * time.Second
)

var (
	clickHouseMu sync.RWMutex
	nginxAlertMu sync.RWMutex
)

// GetClickHouse 并发安全读取全局 ClickHouse 服务实例（支持后台自愈重连后无重启热生效）
func GetClickHouse() *ClickHouseService {
	clickHouseMu.RLock()
	defer clickHouseMu.RUnlock()
	return ClickHouse
}

// SetClickHouse 并发安全更新全局 ClickHouse 服务实例
func SetClickHouse(ch *ClickHouseService) {
	clickHouseMu.Lock()
	defer clickHouseMu.Unlock()
	ClickHouse = ch
}

// GetNginxAlert 并发安全读取全局 SLA 告警服务实例
func GetNginxAlert() *NginxMonitorAlertService {
	nginxAlertMu.RLock()
	defer nginxAlertMu.RUnlock()
	return NginxAlert
}

// SetNginxAlert 并发安全更新全局 SLA 告警服务实例
func SetNginxAlert(svc *NginxMonitorAlertService) {
	nginxAlertMu.Lock()
	defer nginxAlertMu.Unlock()
	NginxAlert = svc
}

// CloseClickHouse 并发安全关闭全局 ClickHouse 连接并清空单例
func CloseClickHouse() error {
	SetNginxAlert(nil)
	clickHouseMu.Lock()
	ch := ClickHouse
	ClickHouse = nil
	clickHouseMu.Unlock()
	if ch != nil {
		return ch.Close()
	}
	return nil
}

func (c *ClickHouseService) ensureNginxAggSchemaBounded(backfillDays int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return c.EnsureNginxAggSchema(ctx, backfillDays)
}

// StartClickHouseAutoConnect 初始化全局 ClickHouse 连接并在首连失败时启动后台指数退避重连。
// 一旦连接建立成功（首次或重连），通过 sync.Once 精确回调一次 onReady 完成表结构校验与告警协程启动。
func StartClickHouseAutoConnect(
	ctx context.Context,
	cfg *config.AppConfig,
	dial func(*config.AppConfig) (*ClickHouseService, error),
	onReady func(*ClickHouseService),
) {
	startClickHouseAutoConnectWithInterval(
		ctx,
		cfg,
		dial,
		onReady,
		clickHouseRetryInitialBackoff,
		clickHouseRetryMaxBackoff,
	)
}

func startClickHouseAutoConnectWithInterval(
	ctx context.Context,
	cfg *config.AppConfig,
	dial func(*config.AppConfig) (*ClickHouseService, error),
	onReady func(*ClickHouseService),
	initialBackoff time.Duration,
	maxBackoff time.Duration,
) {
	if dial == nil {
		dial = NewClickHouseService
	}
	if initialBackoff <= 0 {
		initialBackoff = clickHouseRetryInitialBackoff
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var readyOnce sync.Once
	markReady := func(ch *ClickHouseService) bool {
		if ctx.Err() != nil {
			_ = ch.Close()
			return false
		}
		SetClickHouse(ch)
		if cfg != nil {
			GlobalSLASettings().BindBaseConfig(cfg)
		}
		utils.Success("[Success]", "ClickHouse连接成功")
		readyOnce.Do(func() {
			if onReady != nil {
				onReady(ch)
			}
		})
		return true
	}

	if ctx.Err() != nil {
		return
	}
	if ch, err := dial(cfg); err == nil && ch != nil {
		markReady(ch)
		return
	} else if err != nil {
		log.Printf("ClickHouse服务初始化失败（将持续后台重连）: %v", err)
		utils.Error("[Warning]", "ClickHouse连接失败，将在后台指数退避重连并在恢复后自动启用网站监控与 SLA 告警")
	}

	go func() {
		delay := initialBackoff
		timer := time.NewTimer(delay)
		defer timer.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}

			ch, err := dial(cfg)
			if err == nil && ch != nil {
				markReady(ch)
				return
			}
			log.Printf("ClickHouse后台重连仍未就绪（%s 后重试）: %v", delay, err)
			delay *= 2
			if delay > maxBackoff {
				delay = maxBackoff
			}
			timer.Reset(delay)
		}
	}()
}
