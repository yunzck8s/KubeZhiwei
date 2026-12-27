package service

import (
	"testing"
	"time"
)

func TestFmtWindow(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{5 * time.Minute, "5m"},
		{30 * time.Minute, "30m"},
		{time.Hour, "1h"},
		{2 * time.Hour, "2h"},
		{6 * time.Hour, "6h"},
		{24 * time.Hour, "1d"},
		{72 * time.Hour, "3d"},
	}
	for _, c := range cases {
		if got := fmtWindow(c.d); got != c.want {
			t.Errorf("fmtWindow(%v) 期望 %s 得到 %s", c.d, c.want, got)
		}
	}
}

// TestBurnRateWindowsRuleAlignment 确认 API 使用与告警服务同一份 4 条规则定义
func TestBurnRateWindowsRuleAlignment(t *testing.T) {
	if len(nginxBurnRateRules) != 4 {
		t.Fatalf("期望 4 条燃烧率规则，得到 %d", len(nginxBurnRateRules))
	}
	wantFactors := []float64{14.4, 6, 3, 1}
	for i, rule := range nginxBurnRateRules {
		if rule.factor != wantFactors[i] {
			t.Errorf("规则 %d 阈值期望 %.1f 得到 %.1f", i, wantFactors[i], rule.factor)
		}
	}
}
