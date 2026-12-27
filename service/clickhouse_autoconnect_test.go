package service

import (
	"context"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartClickHouseAutoConnect_RecoversAndTriggersOnReadyOnce(t *testing.T) {
	saved := GetClickHouse()
	SetClickHouse(nil)
	t.Cleanup(func() { SetClickHouse(saved) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var attempts atomic.Int32
	var readyCount atomic.Int32
	readyDone := make(chan struct{}, 1)

	cfg := &config.AppConfig{}
	cfg.ClickHouse.Host = "127.0.0.1"
	cfg.ClickHouse.Port = 9000

	startClickHouseAutoConnectWithInterval(
		ctx,
		cfg,
		func(_ *config.AppConfig) (*ClickHouseService, error) {
			n := attempts.Add(1)
			if n < 3 {
				return nil, errors.New("connection refused")
			}
			return &ClickHouseService{config: cfg}, nil
		},
		func(ch *ClickHouseService) {
			if ch == nil {
				t.Error("onReady received nil ClickHouseService")
			}
			readyCount.Add(1)
			select {
			case readyDone <- struct{}{}:
			default:
			}
		},
		5*time.Millisecond,
		15*time.Millisecond,
	)

	if GetClickHouse() != nil {
		t.Fatal("首轮失败后 GetClickHouse() 应暂为 nil")
	}

	select {
	case <-readyDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("等待 ClickHouse 后台自愈超时，attempts=%d", attempts.Load())
	}

	if GetClickHouse() == nil {
		t.Fatal("自愈成功后 GetClickHouse() 不应为 nil")
	}
	if got := readyCount.Load(); got != 1 {
		t.Fatalf("onReady 应精确触发 1 次，实际 %d", got)
	}
	if attempts.Load() < 3 {
		t.Fatalf("预期至少尝试 3 次，实际 %d", attempts.Load())
	}
}

func TestStartClickHouseAutoConnect_StopsOnContextCancel(t *testing.T) {
	saved := GetClickHouse()
	SetClickHouse(nil)
	t.Cleanup(func() { SetClickHouse(saved) })

	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32

	startClickHouseAutoConnectWithInterval(
		ctx,
		&config.AppConfig{},
		func(_ *config.AppConfig) (*ClickHouseService, error) {
			attempts.Add(1)
			return nil, errors.New("still down")
		},
		func(_ *ClickHouseService) {
			t.Fatal("失败时不应触发 onReady")
		},
		10*time.Millisecond,
		20*time.Millisecond,
	)

	cancel()
	before := attempts.Load()
	time.Sleep(50 * time.Millisecond)
	after := attempts.Load()
	if after > before+1 {
		t.Fatalf("ctx 取消后后台重连协程应停止，before=%d after=%d", before, after)
	}
}

func TestStartClickHouseAutoConnect_CancelsInFlightDialWithoutLeakingReady(t *testing.T) {
	savedCH := GetClickHouse()
	savedAlert := GetNginxAlert()
	SetClickHouse(nil)
	SetNginxAlert(nil)
	t.Cleanup(func() {
		SetClickHouse(savedCH)
		SetNginxAlert(savedAlert)
	})

	probe := &NginxMonitorAlertService{}
	SetNginxAlert(probe)
	if GetNginxAlert() != probe {
		t.Fatal("SetNginxAlert/GetNginxAlert 未生效")
	}

	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	inFlightStarted := make(chan struct{})
	releaseDial := make(chan struct{})

	startClickHouseAutoConnectWithInterval(
		ctx,
		&config.AppConfig{},
		func(_ *config.AppConfig) (*ClickHouseService, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("initial fail")
			}
			close(inFlightStarted)
			<-releaseDial
			return &ClickHouseService{}, nil
		},
		func(_ *ClickHouseService) {
			t.Fatal("ctx 已取消时即使 dial 返回成功也不得触发 onReady")
		},
		5*time.Millisecond,
		10*time.Millisecond,
	)

	<-inFlightStarted
	cancel()
	close(releaseDial)
	time.Sleep(40 * time.Millisecond)

	if GetClickHouse() != nil {
		t.Fatal("ctx 取消后 GetClickHouse() 应保持为 nil")
	}
	if err := CloseClickHouse(); err != nil {
		t.Fatalf("CloseClickHouse 失败: %v", err)
	}
	if GetNginxAlert() != nil {
		t.Fatal("CloseClickHouse 应清空 NginxAlert")
	}
}
