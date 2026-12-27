package service

import (
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func newGrafanaCacheTestService(
	t *testing.T,
	dashVer *atomic.Int32,
	panelCalls *atomic.Int32,
	varCalls *atomic.Int32,
	lastQueryRangeStart *atomic.Int64,
	lastQueryRangeEnd *atomic.Int64,
	oversizedLogs bool,
) *GrafanaQueryService {
	t.Helper()
	resetGrafanaOverrideEnv(t)

	svc := makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30090)
	sec := makeGrafanaSecret("vmks", "vmks-grafana", "admin", "ms-pass")
	node := makeGrafanaNode("ms-node-1", "10.0.3.43", true)
	cs := fake.NewSimpleClientset(svc, sec, node)

	resolver := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	resolver.inCluster = func() bool { return true }
	resolver.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/health":
				return grafanaJSONResponse(http.StatusOK, `{"version":"13.0.1"}`), nil
			case "/api/datasources":
				return grafanaJSONResponse(http.StatusOK, `[
					{"id":1,"uid":"PROM1","name":"Prometheus","type":"prometheus","isDefault":true},
					{"id":2,"uid":"VL1","name":"VictoriaLogs","type":"victoriametrics-logs-datasource","isDefault":false}
				]`), nil
			case "/api/dashboards/uid/dash1":
				v := dashVer.Load()
				payload := fmt.Sprintf(`{
					"meta": {"folderTitle": "K8s", "version": %d},
					"dashboard": {
						"uid": "dash1",
						"version": %d,
						"title": "Demo",
						"schemaVersion": 39,
						"templating": {
							"list": [
								{
									"name": "namespace",
									"type": "query",
									"datasource": {"type": "prometheus", "uid": "PROM1"},
									"query": "label_values(kube_pod_info, namespace)"
								},
								{
									"name": "pod",
									"type": "query",
									"datasource": {"type": "prometheus", "uid": "PROM1"},
									"query": "label_values(kube_pod_info{namespace=\"$namespace\"}, pod)"
								}
							]
						},
						"panels": [
							{
								"id": 1,
								"title": "CPU",
								"type": "timeseries",
								"datasource": {"type": "prometheus", "uid": "PROM1"},
								"targets": [{"refId": "A", "expr": "rate(cpu{ns=~\"$namespace\",pod=~\"$pod\"}[5m])"}]
							},
							{
								"id": 2,
								"title": "Logs",
								"type": "logs",
								"datasource": {"type": "victoriametrics-logs-datasource", "uid": "VL1"},
								"targets": [{"refId": "A", "expr": "ns:$namespace", "maxLines": 500}]
							}
						]
					}
				}`, v, v)
				return grafanaJSONResponse(http.StatusOK, payload), nil

			case "/api/datasources/proxy/uid/PROM1/api/v1/label/namespace/values":
				varCalls.Add(1)
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["default","kube-system"]}`), nil

			case "/api/datasources/proxy/uid/PROM1/api/v1/label/pod/values":
				varCalls.Add(1)
				match := req.URL.Query().Get("match[]")
				if strings.Contains(match, "ns-b") {
					return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["pod-b1"]}`), nil
				}
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["pod-a1"]}`), nil

			case "/api/datasources/proxy/uid/PROM1/api/v1/query_range":
				panelCalls.Add(1)
				if lastQueryRangeStart != nil {
					var s int64
					_, _ = fmt.Sscan(req.URL.Query().Get("start"), &s)
					lastQueryRangeStart.Store(s)
				}
				if lastQueryRangeEnd != nil {
					var e int64
					_, _ = fmt.Sscan(req.URL.Query().Get("end"), &e)
					lastQueryRangeEnd.Store(e)
				}
				return grafanaJSONResponse(http.StatusOK, fmt.Sprintf(
					`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"p1"},"values":[[1700000100,"%d.5"]]}]}}`,
					panelCalls.Load(),
				)), nil

			case "/api/datasources/proxy/uid/VL1/select/logsql/query":
				panelCalls.Add(1)
				if oversizedLogs {
					var sb strings.Builder
					for i := 0; i < 450; i++ {
						fmt.Fprintf(&sb, `{"_time":"2026-11-25T08:00:00Z","_msg":"%s","level":"INFO"}`+"\n", incompressibleToken(1500))
					}
					return grafanaJSONResponse(http.StatusOK, sb.String()), nil
				}
				return grafanaJSONResponse(http.StatusOK, `{"_time":"2026-11-25T08:00:00Z","_msg":"ok","level":"INFO"}`+"\n"), nil
			}
			return grafanaJSONResponse(http.StatusNotFound, `{}`), nil
		}),
	}

	return NewGrafanaQueryService(resolver)
}

func TestGrafanaCache_PanelBucketAlignmentTTLClampAndVarsCanonical(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	var dashVer, panelCalls, varCalls atomic.Int32
	dashVer.Store(1)
	var gotStart, gotEnd atomic.Int64

	qSvc := newGrafanaCacheTestService(t, &dashVer, &panelCalls, &varCalls, &gotStart, &gotEnd, false)
	qSvc.now = func() time.Time { return time.Unix(1700000175, 0).UTC() }
	ctx := t.Context()

	// 1. Align start & end down to step=60 in both key and upstream query
	vars1 := map[string][]string{"namespace": {"default"}, "pod": {"p1"}}
	res1, err := qSvc.QueryPanel(ctx, "ms", "dash1", 1, 1700000012, 1700000175, 60, vars1)
	if err != nil || len(res1.Series) != 1 {
		t.Fatalf("QueryPanel #1 failed: %+v err=%v", res1, err)
	}
	if gotStart.Load() != 1699999980 || gotEnd.Load() != 1700000160 {
		t.Fatalf("expected aligned query start=1699999980 end=1700000160, got %d..%d", gotStart.Load(), gotEnd.Load())
	}
	if panelCalls.Load() != 1 {
		t.Fatalf("expected 1 query_range call, got %d", panelCalls.Load())
	}

	// Verify Valkey key exists and TTL is clamped to 60s
	panelKeyCount := 0
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:panel:") {
			panelKeyCount++
			if ttl := mr.TTL(k); ttl < 58*time.Second || ttl > 60*time.Second {
				t.Fatalf("expected 60s TTL for step=60, got %v", ttl)
			}
		}
	}
	if panelKeyCount != 1 {
		t.Fatalf("expected 1 panel cache key, got %d", panelKeyCount)
	}

	// 2. Different unaligned timestamps in same 60s bucket -> cache HIT
	vars2 := map[string][]string{"pod": {"p1"}, "namespace": {"default"}}
	_, err = qSvc.QueryPanel(ctx, "ms", "dash1", 1, 1700000019, 1700000179, 60, vars2)
	if err != nil || panelCalls.Load() != 1 {
		t.Fatalf("expected cache hit for same bucket & canonicalized vars, calls=%d err=%v", panelCalls.Load(), err)
	}

	// 3. Different var value -> cache MISS
	_, err = qSvc.QueryPanel(ctx, "ms", "dash1", 1, 1700000012, 1700000175, 60, map[string][]string{"namespace": {"kube-system"}, "pod": {"p1"}})
	if err != nil || panelCalls.Load() != 2 {
		t.Fatalf("expected cache miss on var change, calls=%d err=%v", panelCalls.Load(), err)
	}

	// 4. TTL clamp: step=10 -> 15s, step=300 -> 60s
	_, err = qSvc.QueryPanel(ctx, "ms", "dash1", 1, 1700000010, 1700000170, 10, vars1)
	if err != nil {
		t.Fatalf("QueryPanel step=10 failed: %v", err)
	}
	_, err = qSvc.QueryPanel(ctx, "ms", "dash1", 1, 1700000000, 1700000300, 300, vars1)
	if err != nil {
		t.Fatalf("QueryPanel step=300 failed: %v", err)
	}
	var found15s bool
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:panel:") {
			if ttl := mr.TTL(k); ttl >= 13*time.Second && ttl <= 15*time.Second {
				found15s = true
			}
		}
	}
	if !found15s {
		t.Fatalf("expected clamped 15s TTL key for step=10")
	}

	// 5. NoCache=true refreshes dashboard and bypasses Valkey cache
	dashVer.Store(2)
	resFresh, err := qSvc.QueryPanelWithOptions(ctx, "ms", "dash1", 1, 1700000012, 1700000175, 60, vars1, true)
	if err != nil || len(resFresh.Series) != 1 {
		t.Fatalf("QueryPanelWithOptions(nocache=true) failed: %+v err=%v", resFresh, err)
	}
	if panelCalls.Load() != 5 {
		t.Fatalf("expected nocache=true to trigger upstream call, calls=%d", panelCalls.Load())
	}
	// Verify store key count increased because dashVersion changed from v1 to v2
	panelKeys := 0
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:panel:") {
			panelKeys++
		}
	}
	if panelKeys < 4 {
		t.Fatalf("expected separate cache key for dashVersion=2, got %d keys", panelKeys)
	}
}

func TestGrafanaCache_VarValuesCachingAndDepsSeparation(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	var dashVer, panelCalls, varCalls atomic.Int32
	dashVer.Store(1)

	qSvc := newGrafanaCacheTestService(t, &dashVer, &panelCalls, &varCalls, nil, nil, false)
	qSvc.now = func() time.Time { return time.Unix(1700000175, 0).UTC() }
	ctx := t.Context()

	// 1. namespace var (no deps) cached for 2m even when unrelated runtime var changes
	ns1, err := qSvc.ResolveVarValues(ctx, "ms", "dash1", "namespace", 1700000000, 1700003600, map[string][]string{"pod": {"pod-a1"}})
	if err != nil || len(ns1.Options) != 2 || varCalls.Load() != 1 {
		t.Fatalf("ResolveVarValues(namespace) failed: %+v calls=%d err=%v", ns1, varCalls.Load(), err)
	}
	ns2, err := qSvc.ResolveVarValues(ctx, "ms", "dash1", "namespace", 1700000000, 1700003600, map[string][]string{"pod": {"pod-other"}})
	if err != nil || len(ns2.Options) != 2 || varCalls.Load() != 1 {
		t.Fatalf("expected unrelated var change to hit namespace cache, calls=%d err=%v", varCalls.Load(), err)
	}

	// Verify var_values key TTL ~ 2m
	varFound := false
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:var_values:") {
			varFound = true
			if ttl := mr.TTL(k); ttl < 115*time.Second || ttl > 2*time.Minute {
				t.Fatalf("expected 2m TTL for var_values, got %v", ttl)
			}
		}
	}
	if !varFound {
		t.Fatalf("expected var_values cache key in Valkey")
	}

	// 2. pod var depends on $namespace -> changing namespace produces different cache entry
	podA, err := qSvc.ResolveVarValues(ctx, "ms", "dash1", "pod", 1700000000, 1700003600, map[string][]string{"namespace": {"ns-a"}})
	if err != nil || len(podA.Options) != 1 || podA.Options[0].Value != "pod-a1" {
		t.Fatalf("ResolveVarValues(pod, ns-a) mismatch: %+v err=%v", podA, err)
	}
	podB, err := qSvc.ResolveVarValues(ctx, "ms", "dash1", "pod", 1700000000, 1700003600, map[string][]string{"namespace": {"ns-b"}})
	if err != nil || len(podB.Options) != 1 || podB.Options[0].Value != "pod-b1" {
		t.Fatalf("ResolveVarValues(pod, ns-b) mismatch: %+v err=%v", podB, err)
	}
	if varCalls.Load() != 3 {
		t.Fatalf("expected 3 total var calls (1 ns + 2 pod deps), got %d", varCalls.Load())
	}
}

func TestGrafanaCache_Panel512KBCapSkip(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	var dashVer, panelCalls, varCalls atomic.Int32
	dashVer.Store(1)

	qSvc := newGrafanaCacheTestService(t, &dashVer, &panelCalls, &varCalls, nil, nil, true)
	ctx := t.Context()

	res1, err := qSvc.QueryPanel(ctx, "ms", "dash1", 2, 1700000000, 1700003600, 60, map[string][]string{"namespace": {"default"}})
	if err != nil || len(res1.Logs) != 450 {
		t.Fatalf("oversized log panel query failed: len=%d err=%v", len(res1.Logs), err)
	}
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:panel:") {
			t.Fatalf("expected >512KB log panel to skip Valkey write, found %s", k)
		}
	}
	// Second call must hit upstream again
	_, err = qSvc.QueryPanel(ctx, "ms", "dash1", 2, 1700000000, 1700003600, 60, map[string][]string{"namespace": {"default"}})
	if err != nil || panelCalls.Load() != 2 {
		t.Fatalf("expected second call to recompute after 512KB skip, calls=%d err=%v", panelCalls.Load(), err)
	}
	_ = store.RedisKeyQueryCache // keep import verified
}

func TestGrafanaCache_VarValuesDatasourceKeyAndDeps(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	resetGrafanaOverrideEnv(t)

	// 1. Direct extractGrafanaVarDepsHash check: Datasource.RawVar ("datasource") without $/[[ is tracked
	cvDeps := compiledVariable{
		Normalized: NormalizedVariable{Name: "env"},
		RawQuery:   "label_values(up, env)",
		Datasource: grafanaDatasourceRef{Type: "prometheus", RawVar: "datasource"},
	}
	hA := extractGrafanaVarDepsHash(cvDeps, map[string][]string{"datasource": {"DS_A"}})
	hB := extractGrafanaVarDepsHash(cvDeps, map[string][]string{"datasource": {"DS_B"}})
	if hA == hB {
		t.Fatalf("expected extractGrafanaVarDepsHash to differ when $datasource changes, both=%s", hA)
	}

	// 2. End-to-end ResolveVarValues switching $datasource from DS_A to DS_B
	svc := makeGrafanaSvcWithNodePort("vmks", "vmks-grafana", 80, 30090)
	sec := makeGrafanaSecret("vmks", "vmks-grafana", "admin", "ms-pass")
	node := makeGrafanaNode("ms-node-1", "10.0.3.43", true)
	cs := fake.NewSimpleClientset(svc, sec, node)

	var dsACalls, dsBCalls atomic.Int32
	resolver := NewGrafanaBackendResolver(&config.GrafanaConfig{}, func(string) (kubernetes.Interface, error) {
		return cs, nil
	})
	resolver.inCluster = func() bool { return true }
	resolver.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/health":
				return grafanaJSONResponse(http.StatusOK, `{"version":"13.0.1"}`), nil
			case "/api/datasources":
				return grafanaJSONResponse(http.StatusOK, `[
					{"id":1,"uid":"DS_A","name":"PromA","type":"prometheus","isDefault":true},
					{"id":2,"uid":"DS_B","name":"PromB","type":"prometheus","isDefault":false}
				]`), nil
			case "/api/dashboards/uid/dash-ds":
				return grafanaJSONResponse(http.StatusOK, `{
					"meta": {"folderTitle": "K8s", "version": 1},
					"dashboard": {
						"uid": "dash-ds",
						"version": 1,
						"title": "DS Switch Demo",
						"schemaVersion": 39,
						"templating": {
							"list": [
								{
									"name": "datasource",
									"type": "datasource",
									"query": "prometheus",
									"current": {"text": "PromA", "value": "DS_A"}
								},
								{
									"name": "env",
									"type": "query",
									"datasource": {"type": "prometheus", "uid": "$datasource"},
									"query": "label_values(up, env)"
								}
							]
						},
						"panels": []
					}
				}`), nil
			case "/api/datasources/proxy/uid/DS_A/api/v1/label/env/values":
				dsACalls.Add(1)
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["env-a1","env-a2"]}`), nil
			case "/api/datasources/proxy/uid/DS_B/api/v1/label/env/values":
				dsBCalls.Add(1)
				return grafanaJSONResponse(http.StatusOK, `{"status":"success","data":["env-b1"]}`), nil
			}
			return grafanaJSONResponse(http.StatusNotFound, `{}`), nil
		}),
	}

	qSvc := NewGrafanaQueryService(resolver)
	qSvc.now = func() time.Time { return time.Unix(1700000175, 0).UTC() }
	ctx := t.Context()

	resA, err := qSvc.ResolveVarValues(ctx, "ms", "dash-ds", "env", 1700000000, 1700003600, map[string][]string{"datasource": {"DS_A"}})
	if err != nil || len(resA.Options) != 2 || resA.Options[0].Value != "env-a1" || dsACalls.Load() != 1 {
		t.Fatalf("ResolveVarValues(DS_A) unexpected: %+v dsACalls=%d err=%v", resA, dsACalls.Load(), err)
	}

	// Repeat DS_A -> cache hit
	resA2, err := qSvc.ResolveVarValues(ctx, "ms", "dash-ds", "env", 1700000000, 1700003600, map[string][]string{"datasource": {"DS_A"}})
	if err != nil || len(resA2.Options) != 2 || dsACalls.Load() != 1 {
		t.Fatalf("expected DS_A cache hit, got %+v dsACalls=%d err=%v", resA2, dsACalls.Load(), err)
	}

	// Switch to DS_B -> distinct cache key + fresh options from DS_B
	resB, err := qSvc.ResolveVarValues(ctx, "ms", "dash-ds", "env", 1700000000, 1700003600, map[string][]string{"datasource": {"DS_B"}})
	if err != nil || len(resB.Options) != 1 || resB.Options[0].Value != "env-b1" || dsBCalls.Load() != 1 {
		t.Fatalf("ResolveVarValues(DS_B) unexpected: %+v dsBCalls=%d err=%v", resB, dsBCalls.Load(), err)
	}

	varKeyCount := 0
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{grafana}:var_values:") {
			varKeyCount++
		}
	}
	if varKeyCount != 2 {
		t.Fatalf("expected 2 distinct var_values cache keys for DS_A vs DS_B, got %d", varKeyCount)
	}
}
