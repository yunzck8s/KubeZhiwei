package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

func TestParseProfileStackFrame_GoJvmAndPythonColorBy(t *testing.T) {
	// 1. Go 包路径提取
	fnGo, cbGo := ParseProfileStackFrame("github.com/example/kubea/service.QueryTraces apm_traces_ch.go:120")
	if fnGo != "github.com/example/kubea/service.QueryTraces" || cbGo != "github.com/example/kubea" {
		t.Fatalf("Go 帧解析不符: fn=%q colorBy=%q", fnGo, cbGo)
	}

	// 2. 2 段式 JVM JFR 栈帧包名提取修复
	fnJava, cbJava := ParseProfileStackFrame("com.example.app.OrderService.submit OrderService.java:85")
	if fnJava != "com.example.app.OrderService.submit" || cbJava != "com.example.app" {
		t.Fatalf("JVM 2 段帧包名提取失败: fn=%q colorBy=%q", fnJava, cbJava)
	}

	// 3. Python site-packages 提取
	fnPy, cbPy := ParseProfileStackFrame("/usr/lib/python3.11/site-packages/fastapi/routing.py run_endpoint 212")
	if fnPy != "run_endpoint @fastapi/routing.py" || cbPy != "fastapi" {
		t.Fatalf("Python 帧提取不符: fn=%q colorBy=%q", fnPy, cbPy)
	}
}

func TestQueryApplicationProfiling_TimelineAndDiffFlameGraph(t *testing.T) {
	now := time.Unix(1_700_003_600, 0)
	from := now.Add(-1 * time.Hour)
	zoomFrom := now.Add(-15 * time.Minute)

	mockConn := &mockApmCHConn{
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT DISTINCT ServiceName, Type"):
				return &fakeCHRows{items: [][]any{
					{"/k8s/default/pf", "java:cpu:nanoseconds"},
					{"/k8s/default/pf", "ebpf:cpu:nanoseconds"},
				}}, nil
			case strings.Contains(query, "GROUP BY bucket_ms, cid, pod_lbl, host_lbl"):
				bucketMs := uint64((now.Add(-5*time.Minute).Unix() / 60) * 60 * 1000)
				return &fakeCHRows{items: [][]any{
					{bucketMs, "cid-pf-1", "", "", int64(30_000_000_000), uint64(1)},
				}}, nil
			case strings.Contains(query, "sumIf(Value, End <= @middle) AS base"):
				if !strings.Contains(query, "sumIf(Value, Start >= @middle) AS comp") {
					t.Fatalf("Diff SQL 对比期必须包含 Start == @middle 边界样本 (Start >= @middle): %s", query)
				}
				return &fakeCHRows{items: [][]any{
					{
						int64(100),
						int64(350),
						[]string{
							"com.example.pf.CacheService.reload CacheService.java:91",
							"com.example.pf.Controller.handle Controller.java:33",
						},
					},
				}}, nil
			default:
				return &fakeCHRows{}, nil
			}
		},
	}

	ch := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Conn:           mockConn,
		Database:       "coroot_8e40m1yv",
		HasProfiling:   true,
		existingTables: map[string]bool{"profiling_profiles": true, "profiling_samples": true, "profiling_stacks": true},
	}

	target := ApmProfileTarget{
		Namespace:           "default",
		Kind:                "Deployment",
		Name:                "pf",
		ServiceCandidates:   BuildProfileServiceCandidates("default", "Deployment", "pf", []string{"pf-abc"}, []string{"pf"}),
		ContainerToInstance: map[string]string{"cid-pf-1": "pf-abc"},
		InstanceToContainers: map[string][]string{
			"pf-abc": {"cid-pf-1"},
		},
	}

	resp, err := QueryApplicationProfiling(context.Background(), ch, ApmProfileQuery{
		Target:      target,
		ProfileType: "java:cpu:nanoseconds",
		From:        from,
		To:          now,
		ZoomFrom:    zoomFrom,
		ZoomTo:      now,
		Diff:        true,
	})
	if err != nil {
		t.Fatalf("QueryApplicationProfiling 失败: %v", err)
	}
	if !resp.ClickHouseReady || len(resp.Profiles) != 2 || resp.ProfileType != "java:cpu:nanoseconds" {
		t.Fatalf("剖析元信息返回不符: %+v", resp)
	}
	if resp.Timeline == nil || len(resp.Timeline.Series) != 1 || resp.Timeline.Series[0].Name != "pf-abc" {
		t.Fatalf("实例时间线聚合不符: %+v", resp.Timeline)
	}
	if resp.Flamegraph == nil || resp.Flamegraph.Base != 100 || resp.Flamegraph.Comp != 350 || resp.Flamegraph.Total != 450 {
		t.Fatalf("Diff 火焰图根累计值不符: %+v", resp.Flamegraph)
	}
	if len(resp.Flamegraph.Children) != 1 || resp.Flamegraph.Children[0].ColorBy != "com.example.pf" {
		t.Fatalf("Diff 火焰图子节点或 JVM 包名着色键不符: %+v", resp.Flamegraph.Children)
	}
}

func TestHasApplicationProfilingData(t *testing.T) {
	now := time.Unix(1_700_003_600, 0)
	from := now.Add(-1 * time.Hour)
	target := ApmProfileTarget{
		Namespace:         "default",
		Kind:              "Deployment",
		Name:              "app-frame-auth",
		ServiceCandidates: BuildProfileServiceCandidates("default", "Deployment", "app-frame-auth", nil, nil),
	}

	chHit := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Database:       "coroot_8e40m1yv",
		HasProfiling:   true,
		existingTables: map[string]bool{"profiling_profiles": true, "profiling_samples": true},
		Conn: &mockApmCHConn{
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				if strings.Contains(query, "profiling_profiles") {
					return &fakeCHRows{items: [][]any{{uint8(1)}}}, nil
				}
				return &fakeCHRows{}, nil
			},
		},
	}
	if !HasApplicationProfilingData(context.Background(), chHit, target, from, now) {
		t.Fatalf("profiling_profiles 命中时应返回 true")
	}

	chMiss := &ResolvedApmClickHouse{
		Cluster:        "TST-1",
		Database:       "coroot_8e40m1yv",
		HasProfiling:   true,
		existingTables: map[string]bool{"profiling_profiles": true, "profiling_samples": true},
		Conn:           &mockApmCHConn{},
	}
	if HasApplicationProfilingData(context.Background(), chMiss, target, from, now) {
		t.Fatalf("无任何剖析记录时应返回 false")
	}
}

func TestQueryApplicationProfiling_DefaultPrefersLanguageCpuOverEbpf(t *testing.T) {
	now := time.Unix(1_700_003_600, 0)
	from := now.Add(-1 * time.Hour)
	target := ApmProfileTarget{
		Namespace:         "default",
		Kind:              "Deployment",
		Name:              "app-frame-auth",
		ServiceCandidates: BuildProfileServiceCandidates("default", "Deployment", "app-frame-auth", nil, nil),
	}

	makeCH := func(types ...string) *ResolvedApmClickHouse {
		var rows [][]any
		for _, typ := range types {
			rows = append(rows, []any{"/k8s/default/app-frame-auth", typ})
		}
		return &ResolvedApmClickHouse{
			Cluster:        "TST-1",
			Database:       "coroot_8e40m1yv",
			HasProfiling:   true,
			existingTables: map[string]bool{"profiling_profiles": true, "profiling_samples": true, "profiling_stacks": true},
			Conn: &mockApmCHConn{
				queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
					if strings.Contains(query, "SELECT DISTINCT ServiceName, Type") {
						return &fakeCHRows{items: rows}, nil
					}
					return &fakeCHRows{}, nil
				},
			},
		}
	}

	// 1. Java 应用同时存在 ebpf:cpu 与 java:cpu 时，默认优先选中可读方法栈的 java:cpu:nanoseconds
	javaResp, err := QueryApplicationProfiling(context.Background(), makeCH("ebpf:cpu:nanoseconds", "java:cpu:nanoseconds", "java:heap_alloc_space:bytes"), ApmProfileQuery{
		Target: target,
		From:   from,
		To:     now,
	})
	if err != nil {
		t.Fatalf("Java 默认剖析查询失败: %v", err)
	}
	if javaResp.ProfileType != "java:cpu:nanoseconds" || len(javaResp.Profiles) != 3 || javaResp.Profiles[0].Type != "java:cpu:nanoseconds" {
		t.Fatalf("Java 应用默认剖析类型应优先选中 java:cpu:nanoseconds，实际返回: %+v", javaResp)
	}

	// 2. Go / 原生应用无 java:cpu 时，依然默认选中 ebpf:cpu:nanoseconds
	goResp, err := QueryApplicationProfiling(context.Background(), makeCH("go_runtime:heap_inuse_space:bytes", "ebpf:cpu:nanoseconds"), ApmProfileQuery{
		Target: target,
		From:   from,
		To:     now,
	})
	if err != nil {
		t.Fatalf("Go 默认剖析查询失败: %v", err)
	}
	if goResp.ProfileType != "ebpf:cpu:nanoseconds" || len(goResp.Profiles) != 2 || goResp.Profiles[0].Type != "ebpf:cpu:nanoseconds" {
		t.Fatalf("Go 应用默认剖析类型应选中 ebpf:cpu:nanoseconds，实际返回: %+v", goResp)
	}
}
