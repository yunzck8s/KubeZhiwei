package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/alertmanager/template"
)

func TestInspectionSnapshotNilSingletonsSafeAndMCP(t *testing.T) {
	// Ensure global singletons are isolated cleanly
	savedK8s := K8s
	savedAlert := AlertPipe
	savedOOM := OOMDump
	savedAutoOOM := LogOOMAutoDump
	savedHosts := Hosts
	savedVM := config.VMSelectEndpoint
	t.Cleanup(func() {
		K8s = savedK8s
		AlertPipe = savedAlert
		OOMDump = savedOOM
		LogOOMAutoDump = savedAutoOOM
		Hosts = savedHosts
		config.VMSelectEndpoint = savedVM
	})

	K8s = k8s{}
	AlertPipe = nil
	OOMDump = nil
	LogOOMAutoDump = nil
	Hosts = nil
	config.VMSelectEndpoint = "http://127.0.0.1:1"

	url := setupAgentMCPTestServer(t, &config.AgentConfig{Enabled: true})
	Agent.registerInspectionTools()
	session := connectAgentMCP(t, url)

	// Invalid window returns ERROR: prefix
	if out := callToolText(t, session, "get_inspection_snapshot", map[string]any{
		"window": "99y",
	}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("expected ERROR prefix for invalid window, got: %s", out)
	}

	// All-unknown domains returns ERROR: prefix
	if out := callToolText(t, session, "get_inspection_snapshot", map[string]any{
		"domains": []string{"nonexistent"},
	}); !strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("expected ERROR prefix for unknown domains, got: %s", out)
	}

	// Call with deprecated cluster + nil singletons: must not panic and must return valid compact JSON <= 8KB
	out := callToolText(t, session, "get_inspection_snapshot", map[string]any{
		"cluster": "LEGACY-CLUSTER",
		"window":  "24h",
	})
	if strings.HasPrefix(out, "ERROR:") {
		t.Fatalf("nil singletons should degrade gracefully per-domain, got error: %s", out)
	}
	if len(out) > 8192 {
		t.Fatalf("snapshot exceeded 8KB budget: %d bytes", len(out))
	}

	var parsed inspectionSnapshotResponse
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("snapshot output is not valid JSON: %v\nraw: %s", err, out)
	}
	if len(parsed.Domains) != 5 {
		t.Fatalf("expected 5 domains in snapshot, got %d", len(parsed.Domains))
	}
	for _, dom := range allInspectionDomains {
		if _, ok := parsed.Domains[dom]; !ok {
			t.Fatalf("missing domain %s in snapshot", dom)
		}
	}
}

func TestInspectionSnapshotWithAlertsOOMHostsNoSecrets(t *testing.T) {
	savedAlert := AlertPipe
	savedOOM := OOMDump
	savedHosts := Hosts
	t.Cleanup(func() {
		AlertPipe = savedAlert
		OOMDump = savedOOM
		Hosts = savedHosts
	})

	// Seed AlertPipe
	silences, err := NewSilenceStore(filepath.Join(t.TempDir(), "silences.json"))
	if err != nil {
		t.Fatal(err)
	}
	AlertPipe = &AlertPipeline{
		silences: silences,
		states: map[string]*alertState{
			"k1": {
				alert: template.Alert{
					Status: "firing",
					Labels: template.KV{
						"alertname": "PodCrashLooping",
						"severity":  "critical",
						"namespace": "prod",
						"pod":       "order-svc-0",
					},
					Annotations: template.KV{"summary": "CrashLoopBackOff"},
					StartsAt:    time.Now().Add(-10 * time.Minute),
				},
				firstSeen: time.Now().Add(-10 * time.Minute),
			},
		},
	}

	// Seed OOMDump with presigned download URL (must NOT leak in snapshot!)
	InitOOMDumpService()
	OOMDump.records["old"] = &model.DumpRecord{ID: "old", OccurredAt: time.Now().Add(-7 * time.Hour)}
	OOMDump.records["future"] = &model.DumpRecord{ID: "future", OccurredAt: time.Now().Add(time.Hour)}
	OOMDump.records["dump-1"] = &model.DumpRecord{
		ID:          "dump-1",
		Namespace:   "prod",
		PodName:     "order-svc-0",
		ServiceName: "order-svc",
		DumpType:    model.DumpTypeAuto,
		Status:      model.DumpStatusCompleted,
		DownloadURL: "https://minio.local/bucket/secret.hprof?X-Amz-Signature=supersecret",
		OccurredAt:  time.Now(),
	}

	// Seed Hosts with password (must NOT leak in snapshot!)
	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	Hosts = hs
	Hosts.mu.Lock()
	Hosts.data.Hosts = append(Hosts.data.Hosts, HostAsset{
		ID:       "h-1",
		Name:     "worker-01",
		IP:       "10.0.0.11",
		Group:    "prod",
		Status:   "offline",
		Password: "top-secret-ssh-password",
		ErrorMsg: "dial tcp timeout",
	})
	Hosts.mu.Unlock()

	s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 8192}}
	res, _, err := s.toolGetInspectionSnapshot(context.Background(), nil, agentGetInspectionSnapshotInput{
		Domains: []string{"alerts", "workloads", "backup_hosts"},
		Window:  "6h",
	})
	if err != nil || res.IsError {
		t.Fatalf("snapshot failed: err=%v res=%+v", err, res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", res.Content[0])
	}
	if strings.Contains(tc.Text, "X-Amz-Signature") || strings.Contains(tc.Text, "top-secret-ssh-password") {
		t.Fatalf("snapshot leaked sensitive field (presigned URL or SSH password): %s", tc.Text)
	}
	var parsed inspectionSnapshotResponse
	if err := json.Unmarshal([]byte(tc.Text), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(parsed.Domains) != 3 {
		t.Fatalf("expected 3 selected domains, got %d", len(parsed.Domains))
	}
	oom := parsed.Domains[InspectionDomainWorkloads]["oom"].(map[string]any)
	recent := oom["recent_dumps"].([]any)
	if oom["total_dumps"] != float64(1) || len(recent) != 1 || recent[0].(map[string]any)["id"] != "dump-1" {
		t.Fatalf("expected only the in-window dump, got %v", oom)
	}
	if alertsDom := parsed.Domains[InspectionDomainAlerts]; alertsDom["firing"] != float64(1) {
		t.Fatalf("expected 1 firing alert, got %+v", alertsDom)
	}
}

func TestInspectionSnapshotConcurrencyPanicRecoveryAnd8KBBudget(t *testing.T) {
	s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 4096}}

	deps := inspectionDeps{
		collectors: map[string]func(ctx context.Context, window string) map[string]any{
			InspectionDomainCluster: func(_ context.Context, _ string) map[string]any {
				panic("simulated domain panic")
			},
			InspectionDomainWorkloads: func(_ context.Context, _ string) map[string]any {
				time.Sleep(60 * time.Millisecond)
				big := make([]map[string]any, 0, 100)
				for i := 0; i < 100; i++ {
					big = append(big, map[string]any{
						"namespace": "prod",
						"name":      "very-long-pod-name-with-lots-of-padding-to-exceed-budget",
						"reason":    strings.Repeat("x", 120),
					})
				}
				return map[string]any{
					"available": true,
					"items":     big,
				}
			},
			InspectionDomainAlerts: func(_ context.Context, _ string) map[string]any {
				time.Sleep(60 * time.Millisecond)
				return map[string]any{"available": true, "firing": 0}
			},
			InspectionDomainSLAAPM: func(_ context.Context, w string) map[string]any {
				time.Sleep(60 * time.Millisecond)
				return map[string]any{"available": true, "window": w}
			},
			InspectionDomainBackupHosts: func(_ context.Context, _ string) map[string]any {
				time.Sleep(60 * time.Millisecond)
				return map[string]any{"available": true}
			},
		},
	}

	start := time.Now()
	res, _, err := s.runInspectionSnapshot(context.Background(), agentGetInspectionSnapshotInput{Window: "1h"}, deps)
	elapsed := time.Since(start)
	if err != nil || res.IsError {
		t.Fatalf("unexpected error: err=%v res=%+v", err, res)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("expected concurrent collection (<250ms), took %v", elapsed)
	}

	raw := res.Content[0]
	data, _ := json.Marshal(raw)
	// Extract Text field from mcp.TextContent
	var tc struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(data, &tc)
	if len(tc.Text) > 4096 {
		t.Fatalf("budget exceeded: %d > 4096", len(tc.Text))
	}

	var parsed inspectionSnapshotResponse
	if err := json.Unmarshal([]byte(tc.Text), &parsed); err != nil {
		t.Fatalf("trimmed output must remain valid JSON: %v\ntext=%s", err, tc.Text)
	}
	if avail, _ := parsed.Domains[InspectionDomainCluster]["available"].(bool); avail {
		t.Fatalf("panicking domain should be recovered as available=false: %+v", parsed.Domains[InspectionDomainCluster])
	}
	if !strings.Contains(parsed.Domains[InspectionDomainCluster]["error"].(string), "simulated domain panic") {
		t.Fatalf("expected panic detail in cluster domain error: %+v", parsed.Domains[InspectionDomainCluster])
	}
	if avail, _ := parsed.Domains[InspectionDomainSLAAPM]["available"].(bool); !avail {
		t.Fatalf("other domains should remain healthy: %+v", parsed.Domains[InspectionDomainSLAAPM])
	}
}

type inspectionSLAClickHouseConn struct {
	driver.Conn
}

func (c *inspectionSLAClickHouseConn) QueryRow(_ context.Context, _ string, _ ...any) driver.Row {
	return &slaCacheTestRow{}
}

func (c *inspectionSLAClickHouseConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "GROUP BY path HAVING total_count >= 5"):
		return &multiSliceTestRows{rows: [][]any{
			{"/ossProxy/media/graph/HLS/3%E5%8F%B7.jpg", uint64(22), uint64(0), float64(2.2), []float64{0.05, 0.08, 0.10, 0.12}},
			{"/ossProxy/media/graph/HLS/%E7%94%B5%E7%9F%B31", uint64(75), uint64(0), float64(7.5), []float64{0.05, 0.08, 0.10, 0.12}},
			{"/mainApi/mobile/Util/getQueryInfo", uint64(185), uint64(0), float64(55.5), []float64{0.10, 0.20, 0.45, 0.60}},
		}}, nil
	case strings.Contains(query, "SELECT DISTINCT domain"):
		return &multiSliceTestRows{rows: [][]any{{"mes.example.com"}}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

func TestCollectInspectionSLASectionExcludesStaticAndIgnoredPaths(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() {
		SetClickHouse(savedCH)
	})

	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_inspection.json"))
	s := mgr.GetLocal()
	s.IgnoredPaths = []string{"/ossProxy/*"}
	s, err := mgr.UpdateLocal(s)
	if err != nil {
		t.Fatalf("UpdateLocal() error: %v", err)
	}

	SetClickHouse(&ClickHouseService{
		conn:        &inspectionSLAClickHouseConn{},
		slaSettings: mgr,
	})

	out := collectInspectionSLASection(context.Background(), "24h")
	if avail, _ := out["available"].(bool); !avail {
		t.Fatalf("expected SLA section available, got: %+v", out)
	}
	errPaths, ok := out["top_error_paths"].([]map[string]any)
	if !ok {
		t.Fatalf("unexpected top_error_paths type: %T", out["top_error_paths"])
	}
	if len(errPaths) != 1 || errPaths[0]["path"] != "/mainApi/mobile/Util/getQueryInfo" {
		t.Fatalf("定时巡检 top_error_paths 应已过滤静态资源与 /ossProxy/*，实际: %+v", errPaths)
	}
	slowPaths, ok := out["top_slow_paths"].([]map[string]any)
	if !ok || len(slowPaths) != 1 || slowPaths[0]["path"] != "/mainApi/mobile/Util/getQueryInfo" {
		t.Fatalf("定时巡检 top_slow_paths 应已过滤静态资源与 /ossProxy/*，实际: %+v", slowPaths)
	}
}

func TestInspectionSnapshotAlertsIgnoresSilencedSeverity(t *testing.T) {
	savedAlert := AlertPipe
	t.Cleanup(func() { AlertPipe = savedAlert })

	silences, err := NewSilenceStore(filepath.Join(t.TempDir(), "silences.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseMatcher("alertname=SilencedCritical")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := silences.Add(&Silence{
		Matchers:  []*LabelMatcher{m},
		StartsAt:  now.Add(-time.Hour),
		EndsAt:    now.Add(time.Hour),
		CreatedBy: "ops",
		Comment:   "known maintenance",
	}); err != nil {
		t.Fatal(err)
	}

	AlertPipe = &AlertPipeline{
		silences: silences,
		states: map[string]*alertState{
			"k-silenced": {
				alert: template.Alert{
					Status: "firing",
					Labels: template.KV{"alertname": "SilencedCritical", "severity": "critical", "namespace": "prod"},
				},
			},
			"k-firing": {
				alert: template.Alert{
					Status: "firing",
					Labels: template.KV{"alertname": "RealCritical", "severity": "critical", "namespace": "prod"},
				},
			},
		},
	}

	dom := collectInspectionAlertsDomain(context.Background(), "24h")
	if dom["total"] != 2 || dom["firing"] != 1 || dom["silenced"] != 1 || dom["critical"] != 1 {
		t.Fatalf("expected silenced alert excluded from critical count (total=2 firing=1 silenced=1 critical=1), got %+v", dom)
	}
}

type inspectionSLAFullMockConn struct {
	driver.Conn
	emptyBreakdown bool
	zeroRawCounts  bool
	zeroErrors     bool
	queries        []string
}

func (c *inspectionSLAFullMockConn) QueryRow(_ context.Context, query string, _ ...any) driver.Row {
	if strings.Contains(query, "countIf(status >= 500)") {
		if c.zeroRawCounts || c.zeroErrors {
			return &inspectionSLAStaticRow{vals: []any{uint64(0), uint64(0), float64(0)}}
		}
		return &inspectionSLAStaticRow{vals: []any{uint64(2), uint64(398), float64(0.05)}}
	}
	if c.zeroErrors {
		return &inspectionSLAStaticRow{vals: []any{uint64(100000), uint64(100000), float64(12000), []float64{0.02, 0.05, 0.12, 0.25}}}
	}
	return &inspectionSLAStaticRow{vals: []any{uint64(100000), uint64(99600), float64(12000), []float64{0.02, 0.05, 0.12, 0.25}}}
}

func (c *inspectionSLAFullMockConn) Query(_ context.Context, query string, _ ...any) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	switch {
	case strings.Contains(query, "GROUP BY path HAVING total_count >= 5"):
		return &multiSliceTestRows{rows: [][]any{
			{"/mainApi/mobile/Util/getQueryInfo", uint64(300), uint64(0), float64(6.0), []float64{0.01, 0.02, 0.03, 0.05}},
			{"/mainApi/orders/pay", uint64(100), uint64(98), float64(10.0), []float64{0.05, 0.08, 0.12, 0.20}},
		}}, nil
	case strings.Contains(query, "SELECT toInt32(status) AS st"):
		if c.emptyBreakdown {
			return &multiSliceTestRows{}, nil
		}
		return &multiSliceTestRows{rows: [][]any{
			{int32(404), uint64(300)},
			{int32(499), uint64(98)},
			{int32(502), uint64(2)},
		}}, nil
	case strings.Contains(query, "status >= 500 AND path != ''"):
		return &multiSliceTestRows{rows: [][]any{
			{"/eam/static/app.js", int32(500), uint64(50)},
			{"/mainApi/orders/pay", int32(502), uint64(2)},
		}}, nil
	case strings.Contains(query, "status >= 400 AND path IN ?"):
		return &multiSliceTestRows{rows: [][]any{
			{"/mainApi/mobile/Util/getQueryInfo", int32(404), uint64(300)},
			{"/mainApi/orders/pay", int32(502), uint64(2)},
		}}, nil
	case strings.Contains(query, "GROUP BY domain") && !strings.Contains(query, "HAVING"):
		return &multiSliceTestRows{rows: [][]any{
			{"mes.example.com", uint64(1000000), uint64(995000)},
		}}, nil
	case strings.Contains(query, "SELECT DISTINCT domain"):
		return &multiSliceTestRows{rows: [][]any{{"mes.example.com"}}}, nil
	default:
		return &multiSliceTestRows{}, nil
	}
}

type inspectionSLAStaticRow struct {
	driver.Row
	vals []any
}

func (r *inspectionSLAStaticRow) Scan(dest ...any) error {
	for i, d := range dest {
		switch ptr := d.(type) {
		case *uint64:
			*ptr = r.vals[i].(uint64)
		case *float64:
			*ptr = r.vals[i].(float64)
		case *[]float64:
			*ptr = append([]float64(nil), r.vals[i].([]float64)...)
		}
	}
	return nil
}

func TestCollectInspectionSLASection_IncludesBreakdownPolicyV2EvalAndPathStatus(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() { SetClickHouse(savedCH) })

	setupQueryCacheTestRedis(t)
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_v2_inspect.json"))
	s := mgr.GetLocal()
	s.AlertEnabled = true
	s.Client4xxIgnore404 = true
	s, err := mgr.UpdateLocal(s)
	if err != nil {
		t.Fatalf("UpdateLocal() error: %v", err)
	}
	ch := &ClickHouseService{
		conn:        &inspectionSLAFullMockConn{},
		slaSettings: mgr,
	}
	SetClickHouse(ch)

	publishSLAAlertEvalSummaryWithMeta(context.Background(), &SLAAlertEvalSummary{
		AlertEnabled:   true,
		EvaluatedAt:    "2026-12-07T02:49:00Z",
		TotalTriggered: 0,
		Rules: []SLARulePosture{
			{RuleID: "error_5xx", Enabled: true, TriggeredCount: 0},
			{RuleID: "client_4xx", Enabled: true, TriggeredCount: 0},
		},
	}, 60*time.Second, s, ch.domainAllowlistSignature())

	out := collectInspectionSLASection(context.Background(), "24h")
	ov, ok := out["overview"].(map[string]any)
	if !ok || ov["has_5xx_metrics"] != true {
		t.Fatalf("expected has_5xx_metrics=true, got %+v", out["overview"])
	}
	if ov["err_5xx_rate_pct"] != float64(0.002) || ov["server_5xx_availability_pct"] != float64(99.998) {
		t.Fatalf("unexpected 5xx overview rates: %+v", ov)
	}
	sb, ok := out["status_breakdown"].(InspectionSLAStatusBreakdown)
	if !ok || !sb.Available || sb.Err5xxCount != 2 || sb.Err404Count != 300 || sb.Err499Count != 98 {
		t.Fatalf("unexpected status_breakdown: %+v", out["status_breakdown"])
	}
	top5xx, ok := out["top_5xx_paths"].([]map[string]any)
	if !ok || len(top5xx) != 1 || top5xx[0]["path"] != "/mainApi/orders/pay" || top5xx[0]["err_5xx_count"] != uint64(2) || top5xx[0]["dominant_status"] != 502 {
		t.Fatalf("expected static-filtered top_5xx_paths with /mainApi/orders/pay, got %+v", out["top_5xx_paths"])
	}
	errPaths := out["top_error_paths"].([]map[string]any)
	if errPaths[0]["dominant_status"] != 404 || errPaths[0]["err_5xx_count"] != uint64(0) || errPaths[0]["err_404_count"] != uint64(300) {
		t.Fatalf("expected 404 path annotation, got %+v", errPaths[0])
	}
	policy, ok := out["alert_policy"].(map[string]any)
	if !ok || policy["known"] != true || policy["rule_schema_version"] != 2 || policy["client_4xx_ignore_404"] != true {
		t.Fatalf("unexpected alert_policy: %+v", out["alert_policy"])
	}
	eval, ok := out["v2_alert_eval"].(map[string]any)
	if !ok || eval["available"] != true || eval["total_triggered"] != 0 {
		t.Fatalf("expected cached v2_alert_eval, got %+v", out["v2_alert_eval"])
	}
}

func TestCollectInspectionSLASection_EmptyBreakdownDoesNotFakeZeros(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() { SetClickHouse(savedCH) })

	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_empty_bd.json"))
	SetClickHouse(&ClickHouseService{
		conn:        &inspectionSLAFullMockConn{emptyBreakdown: true, zeroRawCounts: true},
		slaSettings: mgr,
	})

	out := collectInspectionSLASection(context.Background(), "24h")
	if _, exists := out["status_breakdown"]; exists {
		t.Fatalf("empty GROUP BY st with ErrorRate>0 must omit status_breakdown instead of faking zeros: %+v", out["status_breakdown"])
	}
	ov := out["overview"].(map[string]any)
	if ov["has_5xx_metrics"] != false {
		t.Fatalf("expected has_5xx_metrics=false when raw/breakdown counts are unavailable, got %+v", ov)
	}
}

func TestCollectInspectionSLASection_ZeroErrorClusterPopulatesBreakdownAndQ3UsesWSFilter(t *testing.T) {
	savedCH := GetClickHouse()
	t.Cleanup(func() { SetClickHouse(savedCH) })

	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "sla_zero_err.json"))
	conn := &inspectionSLAFullMockConn{emptyBreakdown: true, zeroErrors: true}
	SetClickHouse(&ClickHouseService{conn: conn, slaSettings: mgr})

	out := collectInspectionSLASection(context.Background(), "24h")
	sb, ok := out["status_breakdown"].(InspectionSLAStatusBreakdown)
	if !ok || !sb.Available || sb.TotalErrors() != 0 {
		t.Fatalf("zero-error cluster must still emit available status_breakdown with 0s, got %+v", out["status_breakdown"])
	}

	// Verify q3 includes BuildWSExcludeSQL clause when limitPaths is non-empty
	s := mgr.GetLocal()
	wsClause, _ := s.BuildExcludeSQL("path", true)
	conn2 := &inspectionSLAFullMockConn{}
	ch2 := &ClickHouseService{conn: conn2, slaSettings: mgr}
	if _, err := ch2.GetInspectionSLAErrorSummaryContext(context.Background(), "", "24h", []string{"/mainApi/orders/pay"}); err != nil {
		t.Fatalf("GetInspectionSLAErrorSummaryContext failed: %v", err)
	}
	foundQ3WithWS := false
	for _, q := range conn2.queries {
		if strings.Contains(q, "status >= 400 AND path IN ?") && strings.Contains(q, wsClause) {
			foundQ3WithWS = true
		}
	}
	if !foundQ3WithWS {
		t.Fatalf("expected q3 to include wsClause %q, got queries: %v", wsClause, conn2.queries)
	}
}
