package service

import (
	"context"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/prometheus/alertmanager/template"
)

const (
	mixSvc   = "app-business-ism"
	mixPath  = "/mainApi/app-business-ism/ISM0713/list"
	mixOther = "/mainApi/app-business-ism/other"
	mixHost  = "10.0.8.167"
)

type mixConn struct {
	driver.Conn
	rows   [][]any
	err    error
	probes int
}

// 当前、前窗、昨日各分为该入口接口和其余流量。总量含豁免，n 为参与延迟的样本。
func mixRows() [][]any {
	row := func(period, target uint8, total, n, slow uint64, p95, avg, peak float64) []any {
		return []any{mixSvc, period, target, total, n, slow, p95, avg, peak, slow, 5.0}
	}
	return [][]any{
		row(0, 1, 111, 111, 31, 6.443, 2.089, 7.019), row(0, 0, 440, 426, 0, .260, .078, 2.069),
		row(1, 1, 406, 406, 107, 6.328, 1.811, 6.775), row(1, 0, 5063, 4760, 2, .262, .088, 6.005),
		row(2, 1, 320, 320, 112, 6.573, 2.383, 7.139), row(2, 0, 12487, 11829, 1, .336, .088, 5.435),
	}
}

func (c *mixConn) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	var rows [][]any
	switch {
	case strings.Contains(q, "GROUP BY domain, path, status"):
	case strings.Contains(q, "FROM nginxlogs.nginx_access\n"):
		c.probes++
		if c.err != nil {
			return nil, c.err
		}
		if _, ok := ctx.Deadline(); !ok || strings.Count(q, "?") != len(args) || strings.Contains(q, mixPath) || !strings.Contains(q, "status != 101") || !strings.Contains(q, "NOT LIKE") {
			return nil, errors.New("unbounded or invalid mix query")
		}
		rows = c.rows
	case strings.Contains(q, "GROUP BY domain, path") && strings.Contains(q, "HAVING cur_total"):
		rows = [][]any{{mixHost, mixPath, uint64(111), uint64(111), []float64{6.443}, uint64(406), []float64{6.328}},
			{mixHost, mixOther, uint64(440), uint64(440), []float64{.26}, uint64(5063), []float64{.262}}}
	case strings.Contains(q, "GROUP BY domain, path"):
		rows = [][]any{{mixHost, mixPath, uint64(320), []float64{6.573}}, {mixHost, mixOther, uint64(12487), []float64{.336}}}
	case strings.Contains(q, "SELECT path, sum(total_requests) AS total"):
		rows = [][]any{{mixPath, uint64(320)}, {mixOther, uint64(12487)}}
	case strings.Contains(q, "GROUP BY service") && strings.Contains(q, "cur_total"):
		rows = [][]any{{mixSvc, uint64(551), uint64(551), []float64{3.2238}, uint64(5469), []float64{.96925}, []string{mixHost}}}
	case strings.Contains(q, "GROUP BY service"):
		rows = [][]any{{mixSvc, uint64(12807), []float64{.41245}}}
	default:
		return nil, errors.New("unexpected query")
	}
	return &multiSliceTestRows{rows: rows}, nil
}

func mixInput(t *testing.T, c *mixConn) SLAEvaluationInput {
	t.Helper()
	return mixFetch(t, NewNginxMonitorAlertService(&ClickHouseService{conn: c}, nil, nil, nil))
}

func mixFetch(t *testing.T, n *NginxMonitorAlertService) SLAEvaluationInput {
	t.Helper()
	settings := DefaultMonitorSLASettings(nil)
	settings.LatencyExemptPaths = append(settings.LatencyExemptPaths, "*/form-api/saveForm/*")
	n.resolver = NewSLAServiceResolver(func() MonitorSLASettings { return settings }, nil, nil)
	n.releaseChecker = &ReleaseChecker{cacheTTL: time.Hour, cache: map[string]cachedReleaseCheck{mixSvc + "|||24": {at: time.Now(), res: ReleaseCheckResult{Checked: true, Summary: "无发布"}}}}
	in, err := n.fetchSLAEvaluationInput(t.Context(), time.Date(2026, 12, 26, 13, 3, 0, 0, time.FixedZone("CST", 8*3600)), settings, "")
	if err != nil {
		t.Fatal(err)
	}
	if in.PathAttributions[mixPath].Service != mixSvc {
		t.Fatalf("missing attribution: %+v", in.PathAttributions)
	}
	return in
}

func TestServiceLatencyMixISM(t *testing.T) {
	c := &mixConn{rows: mixRows()}
	in := mixInput(t, c)
	alerts, s := EvaluateSLASnapshot(t.Context(), in)
	if len(alerts) != 1 || alerts[0].Labels["alertname"] != SLAAlertSvcLatencyP2 || alerts[0].Labels["severity"] != "warning" || s.Rules[1].Priority != "P2" || c.probes != 1 {
		t.Fatalf("want one P2 and one probe, probes=%d alerts=%+v", c.probes, alerts)
	}
	for _, text := range []string{mixPath, "流量占比", "20.7%", "7.9%", "6.443", "0.260"} {
		if !strings.Contains(alerts[0].Annotations["description"], text) {
			t.Errorf("missing %q: %v", text, alerts)
		}
	}
	if !strings.Contains(s.Rules[1].Samples[0].Detail, "流量占比") {
		t.Error("missing reason in summary")
	}
}

func TestServiceLatencyMixKeepsP1(t *testing.T) {
	for name, change := range map[string]func(*mixConn){
		"second interface has a slow request":  func(c *mixConn) { c.rows[1][5] = uint64(1) },
		"tail grows with stable p95":           func(c *mixConn) { c.rows[0][8] = 12.0 },
		"more slow requests with stable p95":   func(c *mixConn) { c.rows[0][5] = uint64(40) },
		"slow cohort deteriorates":             func(c *mixConn) { c.rows[0][10] = 6.9 },
		"typical request deteriorates":         func(c *mixConn) { c.rows[0][7] = 3.0 },
		"remaining traffic deteriorates":       func(c *mixConn) { c.rows[1][6] = .55 },
		"one baseline deteriorates":            func(c *mixConn) { c.rows[4][6] = 5.7 },
		"yesterday sample missing":             func(c *mixConn) { c.rows = c.rows[:5] },
		"incomplete raw history":               func(c *mixConn) { c.rows[5][3] = uint64(12000) },
		"small sample":                         func(c *mixConn) { c.rows[5][4] = uint64(4) },
		"old mix already crosses five percent": func(c *mixConn) { c.rows[3][4] = uint64(1500) },
		"mix alone cannot explain crossing":    func(c *mixConn) { c.rows[2][5] = uint64(96) },
		"timeout":                              func(c *mixConn) { c.err = context.DeadlineExceeded },
	} {
		t.Run(name, func(t *testing.T) {
			c := &mixConn{rows: mixRows()}
			change(c)
			in := mixInput(t, c)
			alerts, _ := EvaluateSLASnapshot(t.Context(), in)
			if len(alerts) != 1 || alerts[0].Labels["alertname"] != SLAAlertSvcLatencyP1 {
				t.Fatalf("lost P1: %+v", alerts)
			}
		})
	}
}

// 目标接口 30% 慢且 P95 始终为 9s，21% 的请求从 3.1s 变为 8s。
// 在当前 20% 的流量占比下，历史分布只能推到 3.1s，无法越过 1.57s × 3。
func TestServiceLatencyMixRequiresHistoricalP1(t *testing.T) {
	c := &mixConn{rows: mixRows()}
	in := mixInput(t, c)
	w := in.ServiceWindows[mixSvc]
	w.CurP95, w.BaseP95, w.CurTotal, w.BaseTotal = 8, 1.57, 10000, 10000
	in.ServiceYdayP95[mixSvc] = 1.57
	key := interfaceKey(mixHost, mixPath)
	in.InterfaceWindows[key] = &InterfaceSLAWindow{Domain: mixHost, Path: mixPath, CurTotal: 2000, BaseTotal: 800, CurP95: 9, BaseP95: 9}
	in.InterfaceYdayP95[key] = 9
	c.rows = nil
	for i := uint8(0); i < 3; i++ {
		n, over := uint64(800), uint64(72)
		if i == 0 {
			n, over = 2000, 600
		}
		c.rows = append(c.rows, []any{mixSvc, i, uint8(1), n, n, n * 3 / 10, 9.0, 2.56, 9.0, over, 5.0},
			[]any{mixSvc, i, uint8(0), 10000 - n, 10000 - n, uint64(0), .1, .1, .1, uint64(0), 0.0})
	}
	ch := ClickHouseService{conn: c}
	in.latencyMix = ch.serviceLatencyMix(t.Context(), in, map[string]uint64{mixSvc: 10000}, in.Now.Add(-time.Hour), in.Now.Add(-10*time.Minute), in.Now.Add(-24*time.Hour-25*time.Minute), in.Now.Add(-24*time.Hour+15*time.Minute))
	alerts, _ := EvaluateSLASnapshot(t.Context(), in)
	if len(alerts) != 1 || alerts[0].Labels["alertname"] != SLAAlertSvcLatencyP1 {
		t.Fatalf("distribution shift lost P1: %v", alerts)
	}
}

func TestServiceLatencyMixProtection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*SLAEvaluationInput)
		want   string
	}{
		{"absolute threshold also relative", func(i *SLAEvaluationInput) { i.ServiceWindows[mixSvc].CurP95 = 10 }, SLAAlertSvcLatencyP1},
		{"5xx", func(i *SLAEvaluationInput) { i.ServiceWindows[mixSvc].StatusDetails.Total5xx = 1 }, SLAAlertSvcLatencyP1},
		{"slow cancellation", func(i *SLAEvaluationInput) { i.ServiceWindows[mixSvc].StatusDetails.Slow499 = 1 }, SLAAlertSvcLatencyP1},
		{"release unknown", func(i *SLAEvaluationInput) { i.ReleaseChecker = nil }, SLAAlertSvcLatencyP1},
		{"release confirmed", func(i *SLAEvaluationInput) {
			i.ReleaseChecker.cache[mixSvc+"|||24"] = cachedReleaseCheck{at: time.Now(), res: ReleaseCheckResult{Checked: true, HasRelease: true}}
		}, SLAAlertSvcLatencyP1},
		{"missing yesterday", func(i *SLAEvaluationInput) { i.InterfaceYdayP95 = nil }, SLAAlertSvcLatencyP1},
		{"minority endpoint slows below three seconds", func(i *SLAEvaluationInput) {
			i.InterfaceWindows[interfaceKey(mixHost, mixOther)].CurP95 = 1.8
		}, SLAAlertSvcLatencyP1},
		{"another slow domain", func(i *SLAEvaluationInput) {
			i.InterfaceWindows[interfaceKey("", mixPath)] = &InterfaceSLAWindow{Path: mixPath, CurTotal: 2, CurP95: 5}
		}, SLAAlertSvcLatencyP1},
		{"interface independently regressed", func(i *SLAEvaluationInput) {
			key := interfaceKey(mixHost, mixPath)
			i.InterfaceWindows[key].BaseP95 = .3
			i.InterfaceYdayP95[key] = .2
		}, SLAAlertIfaceLatencyP1},
		{"ordinary P2", func(i *SLAEvaluationInput) { i.ServiceWindows[mixSvc].BaseP95 = 1.2 }, SLAAlertSvcLatencyP2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &mixConn{rows: mixRows()}
			in := mixInput(t, c)
			tc.change(&in)
			ch := ClickHouseService{conn: c}
			in.latencyMix = ch.serviceLatencyMix(t.Context(), in, map[string]uint64{mixSvc: 12807}, in.Now.Add(-time.Hour), in.Now.Add(-10*time.Minute), in.Now.Add(-24*time.Hour-25*time.Minute), in.Now.Add(-24*time.Hour+15*time.Minute))
			alerts, _ := EvaluateSLASnapshot(t.Context(), in)
			if len(alerts) != 1 || alerts[0].Labels["alertname"] != tc.want || strings.Contains(alerts[0].Annotations["description"], "流量占比") {
				t.Fatalf("want %s, got %+v", tc.want, alerts)
			}
		})
	}
}

func TestServiceLatencyMixNoOptionalQuery(t *testing.T) {
	c := &mixConn{rows: mixRows()}
	in := mixInput(t, c)
	ch := ClickHouseService{conn: c}
	probe := func(ctx context.Context) {
		t.Helper()
		got := ch.serviceLatencyMix(ctx, in, map[string]uint64{mixSvc: 12807}, in.Now.Add(-time.Hour), in.Now.Add(-10*time.Minute), in.Now.Add(-24*time.Hour-25*time.Minute), in.Now.Add(-24*time.Hour+15*time.Minute))
		if len(got) > 0 || c.probes != 1 {
			t.Fatalf("unexpected additional query: %d, %v", c.probes, got)
		}
	}
	short, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	probe(short)
	in.ServiceWindows[mixSvc].CurP95 = .2
	probe(t.Context())
}

func TestServiceLatencyMixCycles(t *testing.T) {
	// O 为普通 P2，M 为流量占比变化，R 为真实 P1，- 为健康轮次。核对管道实际发送和恢复。
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ series, want string }{
		{"MMMMM--", "..2...r"},
		{"MMRMM", "..1.."},
		{"MRMMM", "..1.."},
		{"MMMMRMM", "..2.1.."},
		{"MMMHR", "..21."}, // H 为已发降级 P2 后切换主备，首轮即为真实 P1
		{"OOMRR", "..2.1"},
		{"OOMHR", "..2.1"},
		{"MM-RRR", ".....1"},
	} {
		t.Run(tc.series, func(t *testing.T) {
			n := NewNginxMonitorAlertService(nil, nil, nil, nil)
			pipe := newTestPipeline(t, time.Hour, rules)
			var sent strings.Builder
			for j, kind := range tc.series {
				in := mixInput(t, &mixConn{rows: mixRows()})
				in.Now = in.Now.Add(time.Duration(j) * time.Minute)
				in.Settings.SustainCycles = 3
				if kind == 'H' {
					n = NewNginxMonitorAlertService(nil, nil, nil, nil)
					if n.seedFromPipelineLocked(pipe, 2) != 1 {
						t.Fatal("missing active P2")
					}
				}
				if kind == 'O' {
					in.ServiceWindows[mixSvc].BaseP95 = 1.2
				}
				if kind == 'R' || kind == 'H' || kind == 'O' {
					in.latencyMix = nil
				}
				n.keepPendingLatencyP1(in)
				candidates, _ := EvaluateSLASnapshot(t.Context(), in)
				if kind == '-' {
					candidates = nil
				}
				n.carryLatencyMixCycles(in, candidates)
				out := n.reconcileCycleAlerts(candidates, 3, 2, in.Now)
				fired, resolved := SplitAlertsByStatus(pipe.ProcessCycle("nginx", out))
				if len(fired)+len(resolved) > 1 {
					t.Fatalf("cycle %d duplicate: %+v %+v", j, fired, resolved)
				}
				switch {
				case len(resolved) > 0:
					sent.WriteByte('r')
				case len(fired) > 0:
					sent.WriteString(fired[0].Labels["priority"][1:])
				default:
					sent.WriteByte('.')
				}
			}
			if sent.String() != tc.want {
				t.Fatalf("sent %s want %s", sent.String(), tc.want)
			}
		})
	}
}

func TestServiceLatencyMixSeededP1(t *testing.T) {
	c := &mixConn{rows: mixRows()}
	in := mixInput(t, c)
	a := buildServiceSLAAlert(SLAAlertSvcLatencyP1, "critical", "P1", mixSvc, "", ReleaseCheckResult{}, in.ProjectName, "", "", in.Now.Add(-time.Hour))
	pipe := newTestPipeline(t, time.Hour, nil)
	pipe.ProcessCycle("nginx", []template.Alert{a})
	n := NewNginxMonitorAlertService(&ClickHouseService{conn: c}, nil, nil, nil)
	if n.seedFromPipelineLocked(pipe, 2) != 1 {
		t.Fatal("no seed")
	}
	in = mixFetch(t, n)
	candidates, _ := EvaluateSLASnapshot(t.Context(), in)
	if len(candidates) != 1 || alertKey(candidates[0]) != alertKey(a) {
		t.Fatalf("changed active P1: %v", candidates)
	}
	out := n.reconcileCycleAlerts(candidates, 3, 2, in.Now)
	if len(out) != 1 || !out[0].StartsAt.Equal(a.StartsAt) {
		t.Fatalf("lost P1 start: %v", out)
	}
}

func TestServiceLatencyMixDisabledP2(t *testing.T) {
	c := &mixConn{rows: mixRows()}
	cfg := &config.AppConfig{}
	cfg.Filter.AlertName.Exclude = []string{SLAAlertSvcLatencyP2}
	n := NewNginxMonitorAlertService(&ClickHouseService{conn: c}, cfg, nil, nil)
	in := mixFetch(t, n)
	alerts, _ := EvaluateSLASnapshot(t.Context(), in)
	if len(alerts) != 1 || alerts[0].Labels["alertname"] != SLAAlertSvcLatencyP1 || c.probes != 0 {
		t.Fatalf("P2 filtered: %v probes %d", alerts, c.probes)
	}
}

func TestServiceLatencyMixOrdinaryOrStaleP2(t *testing.T) {
	in := mixInput(t, &mixConn{rows: mixRows()})
	alerts, _ := EvaluateSLASnapshot(t.Context(), in)
	if len(alerts) != 1 || alerts[0].Annotations[latencyMixAt] == "" {
		t.Fatal("missing downgrade marker")
	}
	in.latencyMix = nil
	p1, _ := EvaluateSLASnapshot(t.Context(), in)
	for _, stamp := range []string{"", in.Now.Add(-2 * time.Minute).Format(time.RFC3339)} {
		n := NewNginxMonitorAlertService(nil, nil, nil, nil)
		alerts[0].Annotations[latencyMixAt] = stamp
		alerts[0].Annotations[latencyMixCycles] = "3"
		n.activeFiring[alertKey(alerts[0])] = alerts[0]
		n.carryLatencyMixCycles(in, p1)
		if n.sustainCounters[alertKey(p1[0])] != 0 {
			t.Fatal("ordinary or stale P2 must not prefill P1")
		}
	}
}

type mixFollowerRepo struct {
	store.AlertRepository
}

func (*mixFollowerRepo) ListCycleSets(context.Context) ([]store.AlertCycleSetRecord, error) {
	return nil, context.DeadlineExceeded
}

func TestServiceLatencyMixFollowerRefresh(t *testing.T) {
	previous, leader := GetHARuntime(), GetHALeader()
	SetHALeader(nil)
	t.Cleanup(func() { SetHARuntime(previous); SetHALeader(leader) })
	repo := newFakeAlertRepo()
	key := serviceLatencyP1Key(mixSvc, "")
	check := func(r store.AlertRepository, excluded bool, want string) {
		t.Helper()
		SetHARuntime(&HARuntime{HAEnabled: true, Alerts: r})
		cfg := &config.AppConfig{}
		if excluded {
			cfg.Filter.AlertName.Exclude = []string{SLAAlertSvcLatencyP2}
		}
		n := NewNginxMonitorAlertService(&ClickHouseService{conn: &mixConn{rows: mixRows()}, config: cfg}, nil, nil, nil)
		in := mixFetch(t, n)
		alerts, _ := EvaluateSLASnapshot(t.Context(), in)
		if len(alerts) != 1 || alerts[0].Labels["alertname"] != want || n.seededFromPipe || len(n.activeFiring) > 0 {
			t.Fatalf("follower expected %s, got %v", want, alerts)
		}
	}
	if err := repo.UpsertCycleSet(t.Context(), "nginx", []string{key}); err != nil {
		t.Fatal(err)
	}
	check(repo, false, SLAAlertSvcLatencyP1)
	check(newFakeAlertRepo(), false, SLAAlertSvcLatencyP2)
	if err := repo.UpsertCycleSet(t.Context(), "nginx", []string{}); err != nil {
		t.Fatal(err)
	}
	check(repo, true, SLAAlertSvcLatencyP1)
	check(repo, false, SLAAlertSvcLatencyP2)
	check(&mixFollowerRepo{}, false, SLAAlertSvcLatencyP1)
}
