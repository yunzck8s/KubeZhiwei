package service

import (
	"strings"
	"testing"
	"time"
)

func TestSLAErrorAlertsSeparateCancelsAnd4xxGates(t *testing.T) {
	now := time.Date(2026, 12, 4, 14, 56, 0, 0, time.FixedZone("CST", 8*60*60))

	for _, tc := range []struct {
		name         string
		path         string
		win          *InterfaceSLAWindow
		svcWin       *ServiceSLAWindow
		ignore404Off bool
		wantAlerts   []string
		wantEvidence []string
	}{
		{
			name: "static path skipped",
			path: "/favicon.ico",
			win: &InterfaceSLAWindow{
				Path: "/favicon.ico", CurTotal: 50, CurSuccess: 0,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 50, StatusCounts: map[int]uint64{500: 50}},
			},
		},
		{
			name: "below min_requests skipped",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 19, CurSuccess: 10,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 9, StatusCounts: map[int]uint64{500: 9}},
			},
		},
		{
			name: "5xx below min_count=5 skipped",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 20, CurSuccess: 16,
				StatusDetails: SLAWindowStatusDetails{Total5xx: 4, StatusCounts: map[int]uint64{500: 4}},
			},
		},
		{
			name: "fast 499 cancellations do not leak into 5xx or slow_cancel",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 50, CurSuccess: 30,
				StatusDetails: SLAWindowStatusDetails{Total499: 20, Slow499: 0, StatusCounts: map[int]uint64{499: 20}},
			},
		},
		{
			name: "404 ignored by default client_4xx_ignore_404",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 50, CurSuccess: 30,
				StatusDetails: SLAWindowStatusDetails{Total4xx: 20, Total4xxNo404: 0, StatusCounts: map[int]uint64{404: 20}},
			},
		},
		{
			name:         "404 triggers when client_4xx_ignore_404=false",
			path:         "/api/orders",
			ignore404Off: true,
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 50, CurSuccess: 30,
				StatusDetails: SLAWindowStatusDetails{Total4xx: 20, Total4xxNo404: 0, StatusCounts: map[int]uint64{404: 20}},
			},
			wantAlerts:   []string{SLAAlertIfaceClient4xx},
			wantEvidence: []string{"40.00%", "404×20"},
		},
		{
			name: "oss path still evaluates 5xx errors",
			path: "/api/tempOss/uploadFile",
			win: &InterfaceSLAWindow{
				Path: "/api/tempOss/uploadFile", CurTotal: 100, CurSuccess: 94,
				StatusDetails: SLAWindowStatusDetails{
					Total5xx:     6,
					StatusCounts: map[int]uint64{500: 4, 502: 2},
				},
			},
			wantAlerts:   []string{SLAAlertIface5xxP1},
			wantEvidence: []string{"6.00%", "500×4", "502×2"},
		},
		{
			name: "slow 499 triggers P3",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 100, CurSuccess: 94,
				StatusDetails: SLAWindowStatusDetails{
					Total499: 8, Slow499: 6, StatusCounts: map[int]uint64{499: 8},
				},
			},
			wantAlerts:   []string{SLAAlertIfaceSlowCancel},
			wantEvidence: []string{"499 慢取消", "6/100", "6.00%"},
		},
		{
			name: "non-404 4xx triggers P3",
			path: "/api/orders",
			win: &InterfaceSLAWindow{
				Path: "/api/orders", CurTotal: 100, CurSuccess: 85,
				StatusDetails: SLAWindowStatusDetails{
					Total4xx: 15, Total4xxNo404: 12, StatusCounts: map[int]uint64{400: 10, 403: 2, 404: 3},
				},
			},
			wantAlerts:   []string{SLAAlertIfaceClient4xx},
			wantEvidence: []string{"12/100", "12.00%", "400×10", "403×2"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := DefaultMonitorSLASettings(nil)
			if tc.ignore404Off {
				settings.Client4xxIgnore404 = false
			}
			in := SLAEvaluationInput{
				Now:      now,
				Settings: settings,
				InterfaceWindows: map[string]*InterfaceSLAWindow{
					interfaceKey("", tc.path): tc.win,
				},
				PathAttributions: map[string]ServiceAttribution{tc.path: {Service: "orders"}},
			}
			if tc.svcWin != nil {
				in.ServiceWindows = map[string]*ServiceSLAWindow{"orders": tc.svcWin}
			}
			alerts, summary := EvaluateSLASnapshot(t.Context(), in)
			if len(tc.wantAlerts) == 0 {
				if len(alerts) != 0 {
					t.Fatalf("expected 0 alerts, got %+v", alerts)
				}
				return
			}
			if len(alerts) != len(tc.wantAlerts) || summary.TotalTriggered != len(tc.wantAlerts) {
				t.Fatalf("want alerts %v, got %+v", tc.wantAlerts, alerts)
			}
			for i, wantName := range tc.wantAlerts {
				if alerts[i].Labels["alertname"] != wantName {
					t.Fatalf("alert[%d] = %q, want %q", i, alerts[i].Labels["alertname"], wantName)
				}
				for _, ev := range tc.wantEvidence {
					if !strings.Contains(alerts[i].Annotations["description"], ev) {
						t.Errorf("description missing %q:\n%s", ev, alerts[i].Annotations["description"])
					}
				}
			}
		})
	}
}

// TestReplayProdJZ20261106FiveNotifications 精确回放 2026-11-06 14:56 prod-east 五条真实通知样本：
// 静态资源（mp4/ico/png）被接口告警剔除，ORD 两条归属 app-ord-core，
// 37 笔快速 499 不再误发任何告警；正向 502 故障时单接口精准发 1 条 P1 接口告警。
func TestReplayProdJZ20261106FiveNotifications(t *testing.T) {
	loc := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 11, 6, 14, 56, 0, 0, loc)
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true
	// 回放 2026-11-06 实测 5 分钟窗口样本（原请求门控为 20）
	settings.MinRequests = 20

	rawSamples := []struct {
		domain  string
		path    string
		curTot  uint64
		cur499  uint64
		baseTot uint64
	}{
		{"10.0.8.167", "/ossProxy/media/login/771613964471312862/bg.mp4", 40, 5, 327},
		{"mes.example.com", "/favicon.ico", 90, 1, 835},
		{"mes.example.com", "/ism/nism/static/img/background.89ba5702.png", 60, 1, 545},
		{"mes.example.com", "/mainApi/app-ord-core/REST-API/checkNodeConfig", 40, 2, 348},
		{"mes.example.com", "/mainApi/app-ord-core/REST-API/getProcessOpinionWithPrediction", 180, 1, 1646},
	}

	resolver := NewSLAServiceResolver(func() MonitorSLASettings { return settings }, nil, nil)
	ifaceWindows := make(map[string]*InterfaceSLAWindow, len(rawSamples))
	pathAttrs := make(map[string]ServiceAttribution, len(rawSamples))
	pathToService := make(map[string]string)
	details := make(map[string]SLAWindowStatusDetails, len(rawSamples))

	var svcCurTot, svcCurSucc, svcBaseTot uint64
	for _, s := range rawSamples {
		key := interfaceKey(s.domain, s.path)
		ifaceWindows[key] = &InterfaceSLAWindow{
			Domain:     s.domain,
			Path:       s.path,
			CurTotal:   s.curTot,
			CurSuccess: s.curTot - s.cur499,
			BaseTotal:  s.baseTot,
		}
		details[key] = SLAWindowStatusDetails{
			Total499:     s.cur499,
			Slow499:      0, // 实测耗时 < 100ms
			StatusCounts: map[int]uint64{499: s.cur499},
		}
		attr, ok := resolver.ResolvePath(t.Context(), s.path)
		if ok && attr.Service != "" {
			pathAttrs[s.path] = attr
			pathToService[s.path] = attr.Service
			svcCurTot += s.curTot
			svcCurSucc += s.curTot - s.cur499
			svcBaseTot += s.baseTot
		}
	}

	if pathToService["/mainApi/app-ord-core/REST-API/checkNodeConfig"] != "app-ord-core" ||
		pathToService["/mainApi/app-ord-core/REST-API/getProcessOpinionWithPrediction"] != "app-ord-core" {
		t.Fatalf("mainApi 服务归属错误: %+v", pathToService)
	}
	if len(pathToService) != 2 {
		t.Fatalf("静态资源不应参与服务归属，实际 pathToService=%+v", pathToService)
	}

	svcWindows := map[string]*ServiceSLAWindow{
		"app-ord-core": {
			Service:    "app-ord-core",
			Entrances:  []string{"mes.example.com"},
			CurTotal:   svcCurTot,
			CurSuccess: svcCurSucc,
			BaseTotal:  svcBaseTot,
		},
	}
	attachSLAWindowStatusDetails(ifaceWindows, svcWindows, pathToService, details)

	alerts, summary := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		InterfaceWindows: ifaceWindows,
		PathAttributions: pathAttrs,
		ServiceWindows:   svcWindows,
	})
	if len(alerts) != 0 || summary.TotalTriggered != 0 {
		t.Fatalf("五条真实 499/静态噪声样本回放应 0 告警，实际 alerts=%+v", alerts)
	}
	if len(summary.Rules) != 4 || summary.Rules[0].EvaluatedCount != 3 || summary.Rules[2].EvaluatedCount != 3 {
		t.Fatalf("应返回 4 条规则且 2 个 ORD 接口 + 1 个服务共 3 个对象进入评估，实际 %+v", summary.Rules)
	}

	// 正向对照：单个 ORD 接口出现真实 502 故障（6/40 = 15% > 5%）-> 单接口收敛仅发 1 条接口 P1 告警
	ordKey := interfaceKey("mes.example.com", "/mainApi/app-ord-core/REST-API/checkNodeConfig")
	ifaceWindows[ordKey].CurSuccess -= 6
	ifaceWindows[ordKey].StatusDetails.Total5xx = 6
	ifaceWindows[ordKey].StatusDetails.StatusCounts[502] = 6
	svcWindows["app-ord-core"].CurSuccess -= 6
	svcWindows["app-ord-core"].StatusDetails.Total5xx = 6

	faultAlerts, _ := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		InterfaceWindows: ifaceWindows,
		PathAttributions: pathAttrs,
		ServiceWindows:   svcWindows,
	})
	if len(faultAlerts) != 1 || faultAlerts[0].Labels["alertname"] != SLAAlertIface5xxP1 {
		t.Fatalf("单接口真实 502 故障应触发 1 条接口 P1 告警，实际 %+v", faultAlerts)
	}
	if faultAlerts[0].Annotations["service"] != "app-ord-core" {
		t.Fatalf("ORD 告警归属应为 app-ord-core，实际 %+v", faultAlerts[0].Annotations)
	}
	if !strings.Contains(faultAlerts[0].Annotations["description"], "502×6") {
		t.Fatalf("告警描述缺少状态码证据 502×6: %s", faultAlerts[0].Annotations["description"])
	}
}

// TestReplayProdJZ20261130FastAbortAndSlowCancel 回放 2026-11-30 prod-east 实测场景：
// 1. fapop 前端 <3s 瞬时 499（Slow499=0）既不触发慢取消也不泄漏进 5xx；
// 2. sis 60s 慢取消（Slow499=6 >= 5 且占比 >3%）精准触发 P3 慢取消告警。
func TestReplayProdJZ20261130FastAbortAndSlowCancel(t *testing.T) {
	now := time.Date(2026, 11, 30, 14, 38, 0, 0, time.FixedZone("CST", 8*60*60))
	settings := DefaultMonitorSLASettings(nil)
	settings.AlertEnabled = true

	// 场景 1：fapop 连续 16 次瞬时 abort（0 次慢取消）
	fapopPath := "/mainApi/app-business-fapop/form-api/list/CAST_LINE"
	fapopWin := &InterfaceSLAWindow{
		Domain: "10.0.8.167", Path: fapopPath, CurTotal: 40, CurSuccess: 24,
		StatusDetails: SLAWindowStatusDetails{Total499: 16, Slow499: 0, StatusCounts: map[int]uint64{499: 16}},
	}
	alerts, _ := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:      now,
		Settings: settings,
		InterfaceWindows: map[string]*InterfaceSLAWindow{
			interfaceKey("10.0.8.167", fapopPath): fapopWin,
		},
		PathAttributions: map[string]ServiceAttribution{fapopPath: {Service: "app-business-fapop"}},
		ServiceWindows: map[string]*ServiceSLAWindow{
			"app-business-fapop": {Service: "app-business-fapop", CurTotal: 40, CurSuccess: 24, StatusDetails: fapopWin.StatusDetails},
		},
	})
	if len(alerts) != 0 {
		t.Fatalf("快速 499 不应触发慢取消或 5xx 告警，实际 %+v", alerts)
	}

	// 场景 2：sis 60s 慢取消（Slow499=6, 6/80=7.5% > 3%）
	sisPath := "/mainApi/app-business-sis/sis/sisdata/gethistorydata"
	sisWin := &InterfaceSLAWindow{
		Domain: "10.0.8.167", Path: sisPath, CurTotal: 80, CurSuccess: 68,
		StatusDetails: SLAWindowStatusDetails{Total499: 12, Slow499: 6, StatusCounts: map[int]uint64{499: 12}},
	}
	sisAlerts, sisSummary := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:      now,
		Settings: settings,
		InterfaceWindows: map[string]*InterfaceSLAWindow{
			interfaceKey("10.0.8.167", sisPath): sisWin,
		},
		PathAttributions: map[string]ServiceAttribution{sisPath: {Service: "app-business-sis"}},
		ServiceWindows: map[string]*ServiceSLAWindow{
			"app-business-sis": {Service: "app-business-sis", CurTotal: 80, CurSuccess: 68, StatusDetails: sisWin.StatusDetails},
		},
	})
	if len(sisAlerts) != 1 || sisSummary.TotalTriggered != 1 || sisAlerts[0].Labels["alertname"] != SLAAlertIfaceSlowCancel {
		t.Fatalf("单接口慢取消应仅触发 1 条 P3 接口慢取消告警，实际 %+v", sisAlerts)
	}
}

// TestReplayProdJZRealTrafficFalsePositiveElimination 验证 v2 对生产常见噪声源的消除效果：
// upload/download/export 延迟豁免、快接口(<2s)抖动拦截、低绝对增量拦截、静态404与业务404隔离。
func TestReplayProdJZRealTrafficFalsePositiveElimination(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	settings := DefaultMonitorSLASettings(nil)

	ifaceWins := map[string]*InterfaceSLAWindow{
		"mes.example.com|/mainApi/sys/file/uploadFile": {
			Domain: "mes.example.com", Path: "/mainApi/sys/file/uploadFile",
			CurTotal: 50, CurSuccess: 50, CurP95: 4.800, BaseTotal: 300, BaseP95: 1.200,
		},
		"mes.example.com|/mainApi/sys/report/exportExcel": {
			Domain: "mes.example.com", Path: "/mainApi/sys/report/exportExcel",
			CurTotal: 30, CurSuccess: 30, CurP95: 6.000, BaseTotal: 200, BaseP95: 1.500,
		},
		"mes.example.com|/mainApi/orders/fastList": {
			Domain: "mes.example.com", Path: "/mainApi/orders/fastList",
			CurTotal: 100, CurSuccess: 100, CurP95: 0.900, BaseTotal: 1000, BaseP95: 0.050,
		},
		"mes.example.com|/mainApi/orders/mildBump": {
			Domain: "mes.example.com", Path: "/mainApi/orders/mildBump",
			CurTotal: 100, CurSuccess: 100, CurP95: 2.200, BaseTotal: 1000, BaseP95: 1.500,
		},
		"mes.example.com|/mainApi/orders/check": {
			Domain: "mes.example.com", Path: "/mainApi/orders/check",
			CurTotal: 50, CurSuccess: 35, CurP95: 0.200, BaseTotal: 400, BaseP95: 0.200,
			StatusDetails: SLAWindowStatusDetails{Total4xx: 15, Total4xxNo404: 0, StatusCounts: map[int]uint64{404: 15}},
		},
		"mes.example.com|/assets/missing.js": {
			Domain: "mes.example.com", Path: "/assets/missing.js",
			CurTotal: 50, CurSuccess: 10, CurP95: 0.010, BaseTotal: 200, BaseP95: 0.010,
			StatusDetails: SLAWindowStatusDetails{Total4xx: 40, Total4xxNo404: 40, StatusCounts: map[int]uint64{403: 40}},
		},
	}
	yday := map[string]float64{
		"mes.example.com|/mainApi/sys/file/uploadFile":      1.100,
		"mes.example.com|/mainApi/sys/report/exportExcel": 1.400,
		"mes.example.com|/mainApi/orders/fastList":         0.050,
		"mes.example.com|/mainApi/orders/mildBump":         1.500,
	}

	alerts, summary := EvaluateSLASnapshot(t.Context(), SLAEvaluationInput{
		Now:              now,
		Settings:         settings,
		InterfaceWindows: ifaceWins,
		InterfaceYdayP95: yday,
		PathAttributions: map[string]ServiceAttribution{
			"/mainApi/orders/fastList": {Service: "orders"},
			"/mainApi/orders/mildBump": {Service: "orders"},
			"/mainApi/orders/check":    {Service: "orders"},
		},
		ServiceWindows: map[string]*ServiceSLAWindow{
			"orders": {Service: "orders", CurTotal: 250, CurSuccess: 235, CurP95: 1.200, BaseTotal: 2400, BaseP95: 0.600},
		},
		ServiceYdayP95: map[string]float64{"orders": 0.600},
	})
	if len(alerts) != 0 || summary.TotalTriggered != 0 {
		t.Fatalf("prod-east 典型噪声样本应全部被 v2 过滤为 0 告警，实际: %+v", alerts)
	}
}
