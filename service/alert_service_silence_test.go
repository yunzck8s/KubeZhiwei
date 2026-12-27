package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestServiceSilenceRequiresExactScope(t *testing.T) {
	scope := &LabelMatcher{Name: "@service", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db"}`}
	cluster := &LabelMatcher{Name: "cluster", IsEqual: true, Value: "prod-east"}
	for _, matchers := range [][]*LabelMatcher{
		{scope}, {scope, nil}, {scope, scope}, {scope, cluster, cluster},
		{scope, {Name: "cluster", IsEqual: true, IsRegex: true, Value: ".*"}},
		{scope, {Name: "cluster", Value: "prod-east"}},
		{cluster, {Name: "@service", IsEqual: true, Value: `{"application":"db"}`}},
		{cluster, {Name: "@service", IsEqual: true, Value: "bad"}},
		{cluster, {Name: "@service", Value: scope.Value}},
		{cluster, {Name: "@service", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":["workload"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: scope.Value}},
		{scope, {Name: "@service_v2", IsEqual: true, Value: scope.Value}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":[]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":["unknown"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":["sla_interface","sla_interface"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":[" sla_interface"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"","scopes":["sla_interface"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":" db","scopes":["sla_interface"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"Bad_NS","scopes":["sla_interface"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","deployment":"Bad_Dep","scopes":["app_metrics"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"namespace":"mes","scopes":["workload"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"deployment":"db","scopes":["workload"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":" db ","namespace":"mes","deployment":"db","scopes":["workload"]}`}},
		{cluster, {Name: "@service_v2", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db","scopes":"sla_interface"}`}},
	} {
		s := &Silence{Matchers: matchers}
		err := s.InitMatchers()
		if err == nil {
			t.Fatalf("invalid matchers accepted: %v", matchers)
		}
		if len(matchers) == 2 && matchers[1] != nil && strings.Contains(matchers[1].Value, `"scopes":[]`) {
			if !strings.Contains(err.Error(), "服务静默至少需要选择一个静默板块") {
				t.Fatalf("unexpected empty scopes error: %v", err)
			}
		}
	}

	// Partial scopes with optional fields omitted
	for _, val := range []string{
		`{"application":"db","scopes":["sla_interface"]}`,
		`{"application":"db","scopes":["sla_service"]}`,
		`{"application":"db","scopes":["app_metrics"]}`,
		`{"application":"db","scopes":["sla_interface","app_metrics"]}`,
		`{"namespace":"mes","deployment":"db","scopes":["workload"]}`,
		`{"application":"","namespace":"mes","deployment":"db","scopes":["workload"]}`,
	} {
		s := &Silence{Matchers: []*LabelMatcher{cluster, {Name: "@service_v2", IsEqual: true, Value: val}}}
		if err := s.InitMatchers(); err != nil {
			t.Fatalf("valid partial scope rejected (%s): %v", val, err)
		}
	}

	s := &Silence{Matchers: []*LabelMatcher{scope, cluster}}
	if err := s.InitMatchers(); err != nil {
		t.Fatal(err)
	}
	if !s.MatchesAlert(map[string]string{"cluster": "prod-east", "application": "db"}) ||
		s.MatchesAlert(map[string]string{"application": "db"}) {
		t.Fatal("service match must preserve explicit cluster")
	}
}

func TestServiceSilenceLifecycle(t *testing.T) {
	const app = "app-business-databaseserver"
	const deploy = "app-business-database-server"
	const ns = "default"
	now := time.Now()
	st, err := NewSilenceStore(filepath.Join(t.TempDir(), "silences.json"))
	if err != nil {
		t.Fatal(err)
	}
	// 全部 4 个板块。
	s := &Silence{Matchers: []*LabelMatcher{
		{Name: "cluster", IsEqual: true},
		{Name: "@service_v2", Value: `{"application":"` + app + `","namespace":"` + ns + `","deployment":"` + deploy + `","scopes":["sla_interface","sla_service","app_metrics","workload"]}`, IsEqual: true},
	}, StartsAt: now, EndsAt: now.Add(time.Hour)}
	id, err := st.Add(s)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, ok := silenceRecordToModel(*silenceModelToRecord(s))
	if !ok {
		t.Fatal("HA record must reload")
	}
	ifaceAlert := buildInterfaceSLAAlert(SLAAlertIfaceLatencyP1, "critical", "P1", "10.0.8.167", "/api/v2/batchRtdbTagHis", app, "", "sum", "desc", now)
	if ifaceAlert.Labels["service"] != "" || ifaceAlert.Annotations["service"] != app {
		t.Fatalf("buildInterfaceSLAAlert must keep dynamic service in Annotations only: labels=%v annotations=%v", ifaceAlert.Labels, ifaceAlert.Annotations)
	}
	type alertPair struct {
		labels      map[string]string
		annotations map[string]string
	}
	hits := []alertPair{
		{labels: map[string]string{"application": app, "severity": "critical"}},
		{labels: map[string]string{"application": app, "severity": "warning"}},
		{labels: buildServiceSLAAlert("服务P95延迟劣化(P1)", "critical", "P1", app, "", ReleaseCheckResult{}, "", "", "", now).Labels},
		{labels: ifaceAlert.Labels, annotations: ifaceAlert.Annotations},
		{labels: map[string]string{"namespace": ns, "deployment": deploy}},
		{labels: map[string]string{"namespace": ns, "pod": deploy + "-59f98c647b-rd2cw"}},
		{labels: map[string]string{"namespace": ns, "pod": deploy + "-648f7b79c-2lddh"}},
	}
	for _, a := range hits {
		if !st.IsAlertSilenced(a.labels, a.annotations, now) || !reloaded.MatchesAlertData(a.labels, a.annotations) || st.IsAlertSilenced(a.labels, a.annotations, s.EndsAt) {
			t.Fatalf("expected common window and preview for labels=%v annotations=%v", a.labels, a.annotations)
		}
	}
	for _, a := range []alertPair{
		{labels: map[string]string{"cluster": "other", "application": app}},
		{labels: map[string]string{"namespace": "other", "application": app}},
		{labels: map[string]string{"cluster": "other", "service": app, "instance": app}},
		{labels: map[string]string{"namespace": "other", "service": app, "instance": app}},
		{labels: map[string]string{"service": app}},
		{labels: map[string]string{"instance": app}},
		{labels: map[string]string{"service": app, "instance": "gateway.example.com"}},
		{labels: map[string]string{"service": "other", "instance": app}},
		{labels: map[string]string{"service": deploy, "instance": deploy}},
		{labels: map[string]string{"alert_type": "nginx_performance", "level": "service"}, annotations: map[string]string{"service": app}},
		{labels: map[string]string{"alert_type": "other", "level": "interface"}, annotations: map[string]string{"service": app}},
		{labels: map[string]string{"alert_type": "nginx_performance", "level": "interface"}, annotations: map[string]string{"service": "other"}},
		{labels: map[string]string{"cluster": "other", "alert_type": "nginx_performance", "level": "interface"}, annotations: map[string]string{"service": app}},
		{labels: map[string]string{"namespace": "other", "alert_type": "nginx_performance", "level": "interface"}, annotations: map[string]string{"service": app}},
		{labels: map[string]string{"deployment": deploy}},
		{labels: map[string]string{"namespace": ns, "pod": deploy + "-backup-59f98c647b-rd2cw"}},
		{labels: map[string]string{"namespace": ns, "deployment": deploy + "-old"}},
		{labels: map[string]string{"namespace": ns, "pod": deploy + "-0"}},
		{labels: map[string]string{"application": deploy}},
		{labels: map[string]string{}},
	} {
		if st.IsAlertSilenced(a.labels, a.annotations, now) {
			t.Fatalf("unexpected match for labels=%v annotations=%v", a.labels, a.annotations)
		}
	}
	reloaded.EndsAt = now.Add(2 * time.Hour)
	if err := st.Update(reloaded); err != nil {
		t.Fatal(err)
	}
	for _, a := range hits {
		if !st.IsAlertSilenced(a.labels, a.annotations, now.Add(time.Hour)) {
			t.Fatalf("extension missed labels=%v annotations=%v", a.labels, a.annotations)
		}
	}
	if err := st.Delete(id); err != nil {
		t.Fatal(err)
	}
	for _, a := range hits {
		if st.IsAlertSilenced(a.labels, a.annotations, now) {
			t.Fatalf("delete missed labels=%v annotations=%v", a.labels, a.annotations)
		}
	}
}

func TestServiceSilenceScopesIndividualAndCombos(t *testing.T) {
	const app = "ordersvc"
	const ns = "mes"
	const deploy = "order-svc"
	now := time.Now()
	iface := buildInterfaceSLAAlert(SLAAlertIfaceLatencyP1, "critical", "P1", "10.0.8.167", "/api/orders", " "+app+" ", "", "sum", "desc", now)
	svcSLA := buildServiceSLAAlert("服务P95延迟劣化(P1)", "critical", "P1", app, "", ReleaseCheckResult{}, "", "", "", now)
	appMetric := template.Alert{Labels: template.KV{"application": app, "alertname": "HighGC"}}
	workload := template.Alert{Labels: template.KV{"namespace": ns, "deployment": deploy, "alertname": "PodCrash"}}

	cases := []struct {
		name     string
		scopeVal string
		want     [4]bool // iface, svcSLA, appMetric, workload
	}{
		{
			name:     "sla_interface only",
			scopeVal: `{"application":"ordersvc","scopes":["sla_interface"]}`,
			want:     [4]bool{true, false, false, false},
		},
		{
			name:     "sla_service only",
			scopeVal: `{"application":"ordersvc","scopes":["sla_service"]}`,
			want:     [4]bool{false, true, false, false},
		},
		{
			name:     "app_metrics only",
			scopeVal: `{"application":"ordersvc","scopes":["app_metrics"]}`,
			want:     [4]bool{false, false, true, false},
		},
		{
			name:     "workload only",
			scopeVal: `{"namespace":"mes","deployment":"order-svc","scopes":["workload"]}`,
			want:     [4]bool{false, false, false, true},
		},
		{
			name:     "sla combo",
			scopeVal: `{"application":"ordersvc","scopes":["sla_interface","sla_service"]}`,
			want:     [4]bool{true, true, false, false},
		},
		{
			name:     "app and workload combo",
			scopeVal: `{"application":"ordersvc","namespace":"mes","deployment":"order-svc","scopes":["app_metrics","workload"]}`,
			want:     [4]bool{false, false, true, true},
		},
	}

	alerts := []template.Alert{iface, svcSLA, appMetric, workload}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sil := &Silence{Matchers: []*LabelMatcher{
				{Name: "cluster", IsEqual: true, Value: ""},
				{Name: "@service_v2", IsEqual: true, Value: tc.scopeVal},
			}}
			if err := sil.InitMatchers(); err != nil {
				t.Fatalf("InitMatchers failed: %v", err)
			}
			for i, a := range alerts {
				got := sil.MatchesAlertData(a.Labels, a.Annotations)
				if got != tc.want[i] {
					t.Fatalf("alert[%d] (%v): got %v want %v", i, a.Labels["alertname"], got, tc.want[i])
				}
			}
		})
	}
}

func TestServiceSilenceClusterIsolation(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })

	K8s.ClientMap = nil
	K8s.KubeConfMap = nil
	K8s.SetDefaultClusterForTest("")

	silProd := &Silence{Matchers: []*LabelMatcher{
		{Name: "cluster", IsEqual: true, Value: "prod-east"},
		{Name: "@service_v2", IsEqual: true, Value: `{"application":"db","scopes":["app_metrics"]}`},
	}}
	if err := silProd.InitMatchers(); err != nil {
		t.Fatal(err)
	}
	if silProd.MatchesAlertData(map[string]string{"cluster": "", "application": "db"}, nil) {
		t.Fatal("prod-east silence must not match empty cluster when default cluster is empty")
	}
	if !silProd.MatchesAlertData(map[string]string{"cluster": "prod-east", "application": "db"}, nil) {
		t.Fatal("prod-east silence must match prod-east cluster")
	}

	K8s.SetDefaultClusterForTest("TST-1")
	K8s.KubeConfMap = map[string]string{"TST-1": "TST-1"}
	silDefault := &Silence{Matchers: []*LabelMatcher{
		{Name: "cluster", IsEqual: true, Value: ""},
		{Name: "@service_v2", IsEqual: true, Value: `{"application":"db","scopes":["app_metrics"]}`},
	}}
	silTST := &Silence{Matchers: []*LabelMatcher{
		{Name: "cluster", IsEqual: true, Value: "TST-1"},
		{Name: "@service_v2", IsEqual: true, Value: `{"application":"db","scopes":["app_metrics"]}`},
	}}
	if err := silDefault.InitMatchers(); err != nil {
		t.Fatal(err)
	}
	if err := silTST.InitMatchers(); err != nil {
		t.Fatal(err)
	}
	for _, sil := range []*Silence{silDefault, silTST} {
		if !sil.MatchesAlertData(map[string]string{"cluster": "", "application": "db"}, nil) {
			t.Fatalf("expected match on empty cluster for %+v", sil.Matchers)
		}
		if !sil.MatchesAlertData(map[string]string{"cluster": "TST-1", "application": "db"}, nil) {
			t.Fatalf("expected match on TST-1 cluster for %+v", sil.Matchers)
		}
		if sil.MatchesAlertData(map[string]string{"cluster": "other", "application": "db"}, nil) {
			t.Fatalf("unexpected match on other cluster for %+v", sil.Matchers)
		}
	}
}

func TestPipelineInterfaceSLASilenceAndNoInhibit(t *testing.T) {
	now := time.Now()
	pipe := newTestPipeline(t, time.Hour, []*inhibitRule{
		{
			source: []*LabelMatcher{{Name: "severity", Value: "critical", IsEqual: true}},
			target: []*LabelMatcher{{Name: "severity", Value: "warning", IsEqual: true}},
			equal:  []string{"instance", "path"},
		},
	})
	silID, err := pipe.Silences().Add(&Silence{
		Matchers: []*LabelMatcher{
			{Name: "cluster", IsEqual: true, Value: ""},
			{Name: "@service_v2", IsEqual: true, Value: `{"application":"app-business-databaseserver","scopes":["sla_interface"]}`},
		},
		StartsAt: now.Add(-time.Minute),
		EndsAt:   now.Add(time.Hour),
		Comment:  "interface silence",
	})
	if err != nil {
		t.Fatal(err)
	}
	ifaceCrit := buildInterfaceSLAAlert(SLAAlertIfaceLatencyP1, "critical", "P1", "10.0.8.167", "/api/v2/batchRtdbTagHis", "app-business-databaseserver", "", "sum", "desc", now)
	ifaceWarn := buildInterfaceSLAAlert(SLAAlertIface5xxP2, "warning", "P2", "10.0.8.167", "/api/v2/batchRtdbTagHis", "other-svc", "", "sum", "desc", now)

	out := pipe.ProcessCycle("nginx", []template.Alert{ifaceCrit, ifaceWarn})
	if len(out) != 1 || out[0].Labels["alertname"] != SLAAlertIface5xxP2 {
		t.Fatalf("expected silenced critical interface alert not to fire or inhibit warning alert, got %+v", out)
	}
	active := pipe.ActiveAlerts()
	var sawCrit bool
	for _, a := range active {
		if a.Labels["alertname"] == SLAAlertIfaceLatencyP1 {
			sawCrit = true
			if a.Status != "silenced" || a.SilencedBy == nil || a.SilencedBy.ID != silID {
				t.Fatalf("expected critical interface alert to be silenced by %s, got %+v", silID, a)
			}
		}
	}
	if !sawCrit {
		t.Fatal("critical interface alert missing from ActiveAlerts")
	}
}

func TestListServiceSilenceTargetsAndDefensiveCopy(t *testing.T) {
	savedK8s := K8s
	savedPipe := AlertPipe
	savedResolverFn := listResolvedServicesForTargets
	t.Cleanup(func() {
		K8s = savedK8s
		AlertPipe = savedPipe
		listResolvedServicesForTargets = savedResolverFn
	})

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/deployments") {
			_, _ = w.Write([]byte(`{
				"apiVersion":"apps/v1",
				"kind":"DeploymentList",
				"items":[
					{"metadata":{"name":"app-business-database-server","namespace":"default"}},
					{"metadata":{"name":"alpha-dep","namespace":"mes"}},
					{"metadata":{"name":"kubea-server","namespace":"kubea-system"}}
				]
			}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(k8sSrv.Close)

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s.SetDefaultClusterForTest("TST-1")
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs}
	K8s.KubeConfMap = map[string]string{"TST-1": "TST-1"}

	pipe := newTestPipeline(t, time.Hour, nil)
	AlertPipe = pipe
	now := time.Now()
	pipe.Process([]template.Alert{
		buildInterfaceSLAAlert(SLAAlertIfaceLatencyP1, "critical", "P1", "10.0.8.167", "/api/v2/batchRtdbTagHis", "app-business-databaseserver", "", "sum", "desc", now),
		{Status: "firing", Fingerprint: "fp-app", Labels: template.KV{"cluster": "TST-1", "application": "app-business-databaseserver", "alertname": "HighGC"}, StartsAt: now},
		{Status: "firing", Fingerprint: "fp-only-alert", Labels: template.KV{"cluster": "TST-1", "service": "alert-only-svc", "instance": "alert-only-svc", "alertname": "SLASvc"}, StartsAt: now},
		{Status: "firing", Fingerprint: "fp-other-cluster", Labels: template.KV{"cluster": "other", "application": "foreign-svc", "alertname": "HighGC"}, StartsAt: now},
	})

	nacosCalled := 0
	listResolvedServicesForTargets = func(_ context.Context) ([]string, map[string]ResolvedDeployment) {
		nacosCalled++
		return []string{"app-business-databaseserver"}, map[string]ResolvedDeployment{
			"app-business-databaseserver": {
				Namespace:  "default",
				Deployment: "app-business-database-server",
				Kind:       "Deployment",
				Source:     "nacos_ip",
			},
		}
	}

	resolved, items := ListServiceSilenceTargets(context.Background(), "", nil)
	if resolved != "TST-1" || nacosCalled != 1 {
		t.Fatalf("unexpected resolved=%q nacosCalled=%d", resolved, nacosCalled)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 deduped items (kubea-server skipped, foreign-svc filtered), got %+v", items)
	}
	// Sorted by active_alert_count DESC, then application||deployment ASC
	if items[0].Application != "app-business-databaseserver" ||
		items[0].Namespace != "default" ||
		items[0].Deployment != "app-business-database-server" ||
		items[0].ActiveAlertCount != 2 ||
		!reflect.DeepEqual(items[0].Sources, []string{"nacos", "k8s", "active_alert"}) ||
		!reflect.DeepEqual(items[0].ActiveScopes, []string{"sla_interface", "app_metrics"}) {
		t.Fatalf("unexpected items[0]: %+v", items[0])
	}
	if items[1].Application != "alert-only-svc" || items[1].ActiveAlertCount != 1 ||
		!reflect.DeepEqual(items[1].Sources, []string{"active_alert"}) ||
		!reflect.DeepEqual(items[1].ActiveScopes, []string{"sla_service"}) {
		t.Fatalf("unexpected items[1]: %+v", items[1])
	}
	if items[2].Deployment != "alpha-dep" || items[2].ActiveAlertCount != 0 ||
		!reflect.DeepEqual(items[2].Sources, []string{"k8s"}) {
		t.Fatalf("unexpected items[2]: %+v", items[2])
	}

	// 没有 default 的 workload.read 时，K8s 与 Nacos 来源不可见，活跃告警来源保留
	_, scoped := ListServiceSilenceTargets(context.Background(), "", func(ns string) bool { return ns == "mes" })
	if len(scoped) != 3 {
		t.Fatalf("expected alpha-dep plus two alert targets, got %+v", scoped)
	}
	for _, it := range scoped {
		if it.Namespace == "default" || it.Deployment == "app-business-database-server" {
			t.Fatalf("leaked workload outside permitted namespaces: %+v", it)
		}
	}

	// Non-default cluster must skip Nacos
	nacosCalled = 0
	resolvedOther, itemsOther := ListServiceSilenceTargets(context.Background(), "other", nil)
	if resolvedOther != "other" || nacosCalled != 0 || len(itemsOther) != 1 || itemsOther[0].Application != "foreign-svc" {
		t.Fatalf("unexpected non-default result: resolved=%q nacosCalled=%d items=%+v", resolvedOther, nacosCalled, itemsOther)
	}

	// Second registered K8s cluster must only return its own Deployments/alerts and skip Nacos
	prodK8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/deployments") {
			_, _ = w.Write([]byte(`{
				"apiVersion":"apps/v1",
				"kind":"DeploymentList",
				"items":[
					{"metadata":{"name":"prod-only-dep","namespace":"prod-ns"}}
				]
			}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(prodK8sSrv.Close)
	prodCS, err := kubernetes.NewForConfig(&rest.Config{Host: prodK8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s.ClientMap["prod-east"] = prodCS
	K8s.KubeConfMap["prod-east"] = "prod-east"
	nacosCalled = 0
	resolvedProd, itemsProd := ListServiceSilenceTargets(context.Background(), "prod-east", nil)
	if resolvedProd != "prod-east" || nacosCalled != 0 || len(itemsProd) != 1 ||
		itemsProd[0].Deployment != "prod-only-dep" || itemsProd[0].Namespace != "prod-ns" ||
		!reflect.DeepEqual(itemsProd[0].Sources, []string{"k8s"}) {
		t.Fatalf("unexpected second-cluster result: resolved=%q nacosCalled=%d items=%+v", resolvedProd, nacosCalled, itemsProd)
	}

	// ListResolvedServices defensive copy check
	r := NewSLAServiceResolver(nil, nil, nil)
	r.snap = &resolverSnapshot{
		fetchedAt:     time.Now(),
		nacosServices: []string{"svc-a"},
		deployments: map[string]ResolvedDeployment{
			"svc-a": {Namespace: "mes", Deployment: "dep-a", PodIPs: []string{"10.0.0.1"}},
		},
	}
	svcs, deps := r.ListResolvedServices(context.Background())
	svcs[0] = "mutated"
	d := deps["svc-a"]
	d.PodIPs[0] = "9.9.9.9"
	deps["svc-b"] = ResolvedDeployment{Deployment: "mutated"}
	if r.snap.nacosServices[0] != "svc-a" || r.snap.deployments["svc-a"].PodIPs[0] != "10.0.0.1" || len(r.snap.deployments) != 1 {
		t.Fatalf("ListResolvedServices leaked mutable internal snapshot references")
	}
}

func TestLegacyServiceSilenceKeepsOriginalRange(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })
	K8s.ClientMap = map[string]*kubernetes.Clientset{}
	K8s.KubeConfMap = map[string]string{"TST-1": "TST-1"}
	K8s.SetDefaultClusterForTest("TST-1")

	sil := &Silence{Matchers: []*LabelMatcher{
		{Name: "cluster", IsEqual: true, Value: ""},
		{Name: "@service", IsEqual: true, Value: `{"application":"db","namespace":"mes","deployment":"db"}`},
	}}
	if err := sil.InitMatchers(); err != nil {
		t.Fatal(err)
	}
	if !sil.MatchesAlert(map[string]string{"application": "db"}) {
		t.Fatal("legacy rule must keep matching unlabelled app alerts")
	}
	if sil.MatchesAlert(map[string]string{"cluster": "TST-1", "application": "db"}) {
		t.Fatal("legacy rule must not widen to default-cluster labelled alerts")
	}
	iface := map[string]string{"alert_type": "nginx_performance", "level": "interface"}
	if sil.MatchesAlertData(iface, map[string]string{"service": "db"}) {
		t.Fatal("legacy rule must not widen to interface SLA alerts")
	}
}

func TestListServiceSilenceTargetsGroupsAppPerNamespace(t *testing.T) {
	savedK8s, savedPipe, savedFn := K8s, AlertPipe, listResolvedServicesForTargets
	t.Cleanup(func() { K8s, AlertPipe, listResolvedServicesForTargets = savedK8s, savedPipe, savedFn })
	K8s.ClientMap = map[string]*kubernetes.Clientset{}
	K8s.KubeConfMap = map[string]string{}
	K8s.SetDefaultClusterForTest("")
	listResolvedServicesForTargets = nil
	AlertPipe = newTestPipeline(t, time.Hour, nil)

	now := time.Now()
	alerts := []template.Alert{{Status: "firing", Fingerprint: "ns1", StartsAt: now,
		Labels: template.KV{"alertname": "A", "application": "x", "namespace": "ns1", "deployment": "x"}}}
	for _, name := range []string{"B", "C", "D"} {
		alerts = append(alerts, template.Alert{Status: "firing", Fingerprint: name, StartsAt: now,
			Labels: template.KV{"alertname": name, "application": "x", "namespace": "ns2"}})
	}
	AlertPipe.Process(alerts)

	_, items := ListServiceSilenceTargets(context.Background(), "", nil)
	if len(items) != 2 || items[0].Namespace != "ns2" || items[0].ActiveAlertCount != 3 ||
		items[1].Namespace != "ns1" || items[1].ActiveAlertCount != 1 {
		t.Fatalf("expected one entry per (application, namespace), got %+v", items)
	}

	// 同一应用的灰度 Deployment 各自计数
	AlertPipe.Process([]template.Alert{{Status: "firing", Fingerprint: "canary", StartsAt: now,
		Labels: template.KV{"alertname": "E", "application": "x", "namespace": "ns1", "deployment": "x-canary"}}})
	_, items = ListServiceSilenceTargets(context.Background(), "", nil)
	counts := map[string]int{}
	for _, it := range items {
		counts[it.Namespace+"/"+it.Deployment] = it.ActiveAlertCount
	}
	if counts["ns1/x"] != 1 || counts["ns1/x-canary"] != 1 {
		t.Fatalf("canary alert attributed to the wrong deployment: %+v", items)
	}
}
