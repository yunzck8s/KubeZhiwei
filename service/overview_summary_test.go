package service

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func testSummaryService(computers map[string]func() (any, error)) *OverviewSummaryService {
	s := newOverviewSummaryService()
	for name, fn := range computers {
		s.computers[name] = fn
	}
	return s
}

// 硬性要求：单个数据源失败/panic 不得掀翻整块大盘。
// 一次 ClickHouse 抖动只该让 SLA 那一格显示「—」，其余四格照常。
func TestSummaryDegradesPerSection(t *testing.T) {
	s := testSummaryService(map[string]func() (any, error){
		"sla":    func() (any, error) { return nil, errors.New("ClickHouse 连接超时") },
		"backup": func() (any, error) { panic("velero CRD 不存在") },
		"meta":   func() (any, error) { return OverviewMeta{Cluster: "TST-1"}, nil },
		"alerts": func() (any, error) { return OverviewAlerts{Firing: 3}, nil },
		"oom":    func() (any, error) { return OverviewOOM{Running: true}, nil },
	})

	out := s.Summary()

	if len(out) != 5 {
		t.Fatalf("应返回全部 5 个分项，实际 %d: %v", len(out), out)
	}
	// 失败分项：data 为 nil + 带 error，但不影响整体
	for _, name := range []string{"sla", "backup"} {
		if out[name].Error == "" {
			t.Errorf("%s 分项应带 error", name)
		}
		if out[name].Data != nil {
			t.Errorf("%s 从未成功过，data 应为 nil", name)
		}
	}
	// 成功分项照常有值
	if got := out["alerts"].Data.(OverviewAlerts).Firing; got != 3 {
		t.Errorf("alerts.firing = %d, want 3", got)
	}
	if out["oom"].Error != "" {
		t.Errorf("oom 不该受其它分项失败牵连: %q", out["oom"].Error)
	}
}

// TTL 内不得重复取数：SLA 一格会对 ClickHouse raw 表发 4 个查询（含 30 天全量扫描），
// 缓存失效就等于把压力和看页人数绑在一起。
func TestSummaryCachesWithinTTL(t *testing.T) {
	var calls int32
	s := testSummaryService(map[string]func() (any, error){
		"sla": func() (any, error) {
			atomic.AddInt32(&calls, 1)
			return OverviewSLA{Availability: 99.9}, nil
		},
	})
	// 其余分项置为快速成功，避免真实依赖
	for _, name := range s.order {
		if name == "sla" {
			continue
		}
		s.computers[name] = func() (any, error) { return struct{}{}, nil }
	}

	s.Summary()
	s.Summary()
	s.Summary()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("TTL 内 SLA 应只取数 1 次，实际 %d 次", got)
	}
}

// 上一次成功过的分项，本次取数失败时应回退到旧值并标记 stale，
// 而不是把已经显示出来的数字抹成空白。
func TestSummaryKeepsLastGoodValueAsStale(t *testing.T) {
	var fail atomic.Bool
	s := testSummaryService(map[string]func() (any, error){
		"alerts": func() (any, error) {
			if fail.Load() {
				return nil, errors.New("告警管道重启中")
			}
			return OverviewAlerts{Firing: 7}, nil
		},
	})
	for _, name := range s.order {
		if name == "alerts" {
			continue
		}
		s.computers[name] = func() (any, error) { return struct{}{}, nil }
	}

	s.Summary()
	// 让 alerts 缓存过期后再失败一次
	s.sections["alerts"].mu.Lock()
	s.sections["alerts"].at = time.Now().Add(-2 * overviewTTLFast)
	s.sections["alerts"].mu.Unlock()
	fail.Store(true)

	env := s.Summary()["alerts"]
	if !env.Stale {
		t.Error("取数失败但有旧值时应标记 stale")
	}
	if env.Error == "" {
		t.Error("应带上失败原因")
	}
	if got := env.Data.(OverviewAlerts).Firing; got != 7 {
		t.Errorf("应保留上一次成功值 7，实际 %d", got)
	}
}
