package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestStitchContextEntries_SameNanosecondStackTraceAndCursorPagination(t *testing.T) {
	base := time.Date(2026, 11, 2, 9, 0, 0, 123456789, time.UTC)
	// 构造 11 行单流日志：前 3 行不同纳秒，中间 5 行共享同一纳秒 base（模拟多行异常栈），后 3 行不同纳秒
	fullStream := []*LogEntry{
		{Timestamp: base.Add(-3 * time.Millisecond), Message: "L0: req start"},
		{Timestamp: base.Add(-2 * time.Millisecond), Message: "L1: auth ok"},
		{Timestamp: base.Add(-1 * time.Millisecond), Message: "L2: sql begin"},
		{Timestamp: base, Message: "L3: ERROR Failed to commit order 42"},
		{Timestamp: base, Message: "L4: java.sql.SQLTimeoutException: lock wait"},
		{Timestamp: base, Message: "L5:   at OrderDao.commit(OrderDao.java:88)"},
		{Timestamp: base, Message: "L6:   at OrderService.pay(OrderService.java:41)"},
		{Timestamp: base, Message: "L7:   at OrderController.post(OrderController.java:19)"},
		{Timestamp: base.Add(1 * time.Millisecond), Message: "L8: tx rollback"},
		{Timestamp: base.Add(2 * time.Millisecond), Message: "L9: resp 500"},
		{Timestamp: base.Add(3 * time.Millisecond), Message: "L10: cleanup done"},
	}

	// 1. 锚点选在同纳秒堆栈中间行 L5，请求前后各 2 行
	beforeCand := fullStream[:8] // <= base
	afterCand := fullStream[3:]  // >= base
	res := stitchContextEntries(
		beforeCand, false,
		afterCand, false,
		base, "L5:   at OrderDao.commit(OrderDao.java:88)",
		2, 2,
		CursorDirNone, 0,
		fullStream[5],
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)

	// 期望窗口为 [L3, L4] + anchor(L5) + [L6, L7]
	if res.anchorEntry.Message != "L5:   at OrderDao.commit(OrderDao.java:88)" {
		t.Fatalf("anchor = %q, want L5", res.anchorEntry.Message)
	}
	if len(res.beforeEntries) != 2 || res.beforeEntries[0].Message != "L3: ERROR Failed to commit order 42" || res.beforeEntries[1].Message != "L4: java.sql.SQLTimeoutException: lock wait" {
		t.Fatalf("unexpected beforeEntries: %+v", res.beforeEntries)
	}
	if len(res.afterEntries) != 2 || res.afterEntries[0].Message != "L6:   at OrderService.pay(OrderService.java:41)" || res.afterEntries[1].Message != "L7:   at OrderController.post(OrderController.java:19)" {
		t.Fatalf("unexpected afterEntries: %+v", res.afterEntries)
	}
	if !res.hasMoreBefore || !res.hasMoreAfter {
		t.Fatalf("expected hasMoreBefore=true & hasMoreAfter=true, got %v / %v", res.hasMoreBefore, res.hasMoreAfter)
	}

	// 2. 用步长 2 向更早方向连续翻页，验证 skip_at_cursor 跨同纳秒边界零丢行、零重复
	displayed := make([]*LogEntry, 0, 11)
	displayed = append(displayed, res.beforeEntries...)
	displayed = append(displayed, res.anchorEntry)
	displayed = append(displayed, res.afterEntries...)

	hasMoreBefore := res.hasMoreBefore
	for guard := 0; hasMoreBefore && guard < 10; guard++ {
		topTs := displayed[0].Timestamp
		skip := 0
		for _, item := range displayed {
			if item.Timestamp.Equal(topTs) {
				skip++
			}
		}
		var cand []*LogEntry
		for _, item := range fullStream {
			if !item.Timestamp.After(topTs) {
				cand = append(cand, item)
			}
		}
		page := stitchContextEntries(
			cand, false, nil, false,
			topTs, "",
			2, 0,
			CursorDirBefore, skip,
			nil,
			func(e *LogEntry) time.Time { return e.Timestamp },
			func(e *LogEntry) string { return e.Message },
		)
		displayed = append(page.beforeEntries, displayed...)
		hasMoreBefore = page.hasMoreBefore
	}

	// 3. 用步长 2 向更新方向连续翻页
	hasMoreAfter := res.hasMoreAfter
	for guard := 0; hasMoreAfter && guard < 10; guard++ {
		botTs := displayed[len(displayed)-1].Timestamp
		skip := 0
		for _, item := range displayed {
			if item.Timestamp.Equal(botTs) {
				skip++
			}
		}
		var cand []*LogEntry
		for _, item := range fullStream {
			if !item.Timestamp.Before(botTs) {
				cand = append(cand, item)
			}
		}
		page := stitchContextEntries(
			nil, false, cand, false,
			botTs, "",
			0, 2,
			CursorDirAfter, skip,
			nil,
			func(e *LogEntry) time.Time { return e.Timestamp },
			func(e *LogEntry) string { return e.Message },
		)
		displayed = append(displayed, page.afterEntries...)
		hasMoreAfter = page.hasMoreAfter
	}

	if len(displayed) != len(fullStream) {
		t.Fatalf("reconstructed stream len = %d, want %d", len(displayed), len(fullStream))
	}
	for i := range fullStream {
		if displayed[i].Message != fullStream[i].Message {
			t.Errorf("line[%d] = %q, want %q", i, displayed[i].Message, fullStream[i].Message)
		}
	}
}

func TestLogContextService_VLogAndLokiEndToEnd(t *testing.T) {
	anchor := time.Date(2026, 11, 2, 8, 30, 0, 500000111, time.UTC)

	// 1. 测试 VictoriaLogs K8s 上下文查询（验证 | sort by (_time) desc/asc limit 语法与块内顺序）
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm error: %v", err)
		}
		q := r.Form.Get("query")
		startT, _ := time.Parse(time.RFC3339Nano, r.Form.Get("start"))
		endT, _ := time.Parse(time.RFC3339Nano, r.Form.Get("end"))

		type rawRow struct {
			ts  time.Time
			msg string
		}
		allRows := []rawRow{
			{anchor.Add(-2 * time.Second), "before-2"},
			{anchor.Add(-1 * time.Second), "before-1"},
			{anchor, "anchor-hit"},
			{anchor, "anchor-stack-1"},
			{anchor.Add(1 * time.Second), "after-1"},
		}
		filtered := make([]rawRow, 0)
		for _, row := range allRows {
			// 模拟 VictoriaLogs [start, end) 左闭右开区间
			if !row.ts.Before(startT) && row.ts.Before(endT) {
				filtered = append(filtered, row)
			}
		}
		if strings.Contains(q, "sort by (_time) desc") {
			sort.SliceStable(filtered, func(i, j int) bool {
				return filtered[i].ts.After(filtered[j].ts)
			})
		} else {
			sort.SliceStable(filtered, func(i, j int) bool {
				return filtered[i].ts.Before(filtered[j].ts)
			})
		}

		w.WriteHeader(http.StatusOK)
		for _, row := range filtered {
			b, _ := json.Marshal(map[string]string{
				"_time":                    row.ts.Format(time.RFC3339Nano),
				"_msg":                     row.msg,
				"kubernetes.pod_namespace": "prod",
				"kubernetes.pod_name":      "order-0",
				"kubernetes.container_name": "app",
				"stream":                   "stdout",
			})
			fmt.Fprintln(w, string(b))
		}
	}))
	defer vlogSrv.Close()

	savedLogQuery := LogQuery
	t.Cleanup(func() { LogQuery = savedLogQuery })

	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5},
		},
	}
	InitLogQueryService(cfg)

	k8sCtx, err := LogQuery.QueryLogContext(context.Background(), "", K8sLogContextParams{
		Namespace:     "prod",
		Pod:           "order-0",
		Container:     "app",
		AnchorTs:      anchor,
		AnchorMessage: "anchor-hit",
		Before:        2,
		After:         2,
	})
	if err != nil {
		t.Fatalf("VLog QueryLogContext() error = %v", err)
	}
	if len(k8sCtx.BeforeEntries) != 2 || k8sCtx.BeforeEntries[0].Message != "before-2" || k8sCtx.BeforeEntries[1].Message != "before-1" {
		t.Fatalf("unexpected VLog before_entries: %+v", k8sCtx.BeforeEntries)
	}
	if k8sCtx.AnchorEntry == nil || k8sCtx.AnchorEntry.Message != "anchor-hit" {
		t.Fatalf("unexpected VLog anchor_entry: %+v", k8sCtx.AnchorEntry)
	}
	if len(k8sCtx.AfterEntries) != 2 || k8sCtx.AfterEntries[0].Message != "anchor-stack-1" || k8sCtx.AfterEntries[1].Message != "after-1" {
		t.Fatalf("unexpected VLog after_entries: %+v", k8sCtx.AfterEntries)
	}

	// 2. 测试 Loki BACKWARD + FORWARD 上下文缝合（Loki BACKWARD 在流内严格逐行逆序返回）
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir := r.URL.Query().Get("direction")
		startNs, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		endNs, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)

		type pair struct {
			ns  int64
			msg string
		}
		all := []pair{
			{anchor.Add(-1 * time.Second).UnixNano(), "loki-before-1"},
			{anchor.UnixNano(), "loki-anchor"},
			{anchor.UnixNano(), "loki-stack-after"},
			{anchor.Add(1 * time.Second).UnixNano(), "loki-after-1"},
		}
		vals := make([][]string, 0)
		for _, p := range all {
			if p.ns >= startNs && p.ns <= endNs {
				vals = append(vals, []string{strconv.FormatInt(p.ns, 10), p.msg})
			}
		}
		if dir == "BACKWARD" {
			for l, rIdx := 0, len(vals)-1; l < rIdx; l, rIdx = l+1, rIdx-1 {
				vals[l], vals[rIdx] = vals[rIdx], vals[l]
			}
		}
		w.Header().Set("Content-Type", "application/json")
		respObj := map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "streams",
				"result": []map[string]any{
					{
						"stream": map[string]string{"namespace": "prod", "pod": "order-0", "container": "app"},
						"values": vals,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(respObj)
	}))
	defer lokiSrv.Close()

	InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "loki_standalone",
		Backends: config.LogBackendsConfig{
			LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5},
		},
	})

	lokiCtx, err := LogQuery.QueryLogContext(context.Background(), "", K8sLogContextParams{
		Namespace:     "prod",
		Pod:           "order-0",
		Container:     "app",
		AnchorTs:      anchor,
		AnchorMessage: "loki-anchor",
		Before:        3,
		After:         3,
	})
	if err != nil {
		t.Fatalf("Loki QueryLogContext() error = %v", err)
	}
	if len(lokiCtx.BeforeEntries) != 1 || lokiCtx.BeforeEntries[0].Message != "loki-before-1" {
		t.Fatalf("unexpected Loki before_entries: %+v", lokiCtx.BeforeEntries)
	}
	if lokiCtx.AnchorEntry == nil || lokiCtx.AnchorEntry.Message != "loki-anchor" {
		t.Fatalf("unexpected Loki anchor_entry: %+v", lokiCtx.AnchorEntry)
	}
	if len(lokiCtx.AfterEntries) != 2 || lokiCtx.AfterEntries[0].Message != "loki-stack-after" || lokiCtx.AfterEntries[1].Message != "loki-after-1" {
		t.Fatalf("unexpected Loki after_entries: %+v", lokiCtx.AfterEntries)
	}
	if len(lokiCtx.Entries) != 4 || lokiCtx.AnchorIndex != 1 || lokiCtx.Entries[lokiCtx.AnchorIndex].Message != "loki-anchor" {
		t.Fatalf("unexpected Loki unified entries/anchor_index: entries=%d anchorIdx=%d", len(lokiCtx.Entries), lokiCtx.AnchorIndex)
	}
}

func TestStitchContextEntries_SameNanosecondBurstPaginationNoDupNoDrop(t *testing.T) {
	base := time.Date(2026, 11, 2, 12, 0, 0, 500000123, time.UTC)
	// L0..L2 在 T0 之前；L3..L7（5 行）处于完全相同的纳秒 T0；L8..L10 在 T0 之后
	all := []*LogEntry{
		{Timestamp: base.Add(-3 * time.Millisecond), Message: "L0"},
		{Timestamp: base.Add(-2 * time.Millisecond), Message: "L1"},
		{Timestamp: base.Add(-1 * time.Millisecond), Message: "L2"},
		{Timestamp: base, Message: "L3"},
		{Timestamp: base, Message: "L4"},
		{Timestamp: base, Message: "L5"},
		{Timestamp: base, Message: "L6"},
		{Timestamp: base, Message: "L7"},
		{Timestamp: base.Add(1 * time.Millisecond), Message: "L8"},
		{Timestamp: base.Add(2 * time.Millisecond), Message: "L9"},
		{Timestamp: base.Add(3 * time.Millisecond), Message: "L10"},
	}

	queryBefore := func(cursor time.Time) []*LogEntry {
		out := make([]*LogEntry, 0)
		for _, item := range all {
			if !item.Timestamp.After(cursor) {
				out = append(out, item)
			}
		}
		return out
	}
	queryAfter := func(cursor time.Time) []*LogEntry {
		out := make([]*LogEntry, 0)
		for _, item := range all {
			if !item.Timestamp.Before(cursor) {
				out = append(out, item)
			}
		}
		return out
	}

	// 1. 首屏围绕同纳秒中间行 L5 拉取 before=1, after=1 → 应得到 [L4, L5, L6]，anchorIndex=1
	initRes := stitchContextEntries(
		queryBefore(base), false,
		queryAfter(base), false,
		base, "L5",
		1, 1,
		CursorDirNone, 0,
		&LogEntry{Timestamp: base, Message: "L5"},
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)
	if len(initRes.entries) != 3 || initRes.anchorIndex != 1 {
		t.Fatalf("init entries=%d anchorIndex=%d, want 3 and 1", len(initRes.entries), initRes.anchorIndex)
	}
	if initRes.entries[0].Message != "L4" || initRes.entries[1].Message != "L5" || initRes.entries[2].Message != "L6" {
		t.Fatalf("unexpected init window: [%s, %s, %s]", initRes.entries[0].Message, initRes.entries[1].Message, initRes.entries[2].Message)
	}

	window := append([]*LogEntry(nil), initRes.entries...)

	// 2. 连续向上翻页（每次 step=1），直到 hasMoreBefore==false
	skipBefore := initRes.nextSkipBefore
	hasMoreBefore := initRes.hasMoreBefore
	for guard := 0; hasMoreBefore && guard < 10; guard++ {
		firstTs := window[0].Timestamp
		stepRes := stitchContextEntries(
			queryBefore(firstTs), false,
			nil, false,
			firstTs, "",
			1, 0,
			CursorDirBefore, skipBefore,
			nil,
			func(e *LogEntry) time.Time { return e.Timestamp },
			func(e *LogEntry) string { return e.Message },
		)
		if len(stepRes.entries) > 0 {
			window = append(append([]*LogEntry(nil), stepRes.entries...), window...)
			skipBefore = stepRes.nextSkipBefore
		}
		hasMoreBefore = stepRes.hasMoreBefore && len(stepRes.entries) > 0
	}

	// 3. 连续向下翻页（每次 step=1），直到 hasMoreAfter==false
	skipAfter := initRes.nextSkipAfter
	hasMoreAfter := initRes.hasMoreAfter
	for guard := 0; hasMoreAfter && guard < 10; guard++ {
		lastTs := window[len(window)-1].Timestamp
		stepRes := stitchContextEntries(
			nil, false,
			queryAfter(lastTs), false,
			lastTs, "",
			0, 1,
			CursorDirAfter, skipAfter,
			nil,
			func(e *LogEntry) time.Time { return e.Timestamp },
			func(e *LogEntry) string { return e.Message },
		)
		if len(stepRes.entries) > 0 {
			window = append(window, stepRes.entries...)
			skipAfter = stepRes.nextSkipAfter
		}
		hasMoreAfter = stepRes.hasMoreAfter && len(stepRes.entries) > 0
	}

	gotMsgs := make([]string, len(window))
	for i, e := range window {
		gotMsgs[i] = e.Message
	}
	wantMsgs := []string{"L0", "L1", "L2", "L3", "L4", "L5", "L6", "L7", "L8", "L9", "L10"}
	if strings.Join(gotMsgs, ",") != strings.Join(wantMsgs, ",") {
		t.Fatalf("reconstructed sequence = %v, want %v", gotMsgs, wantMsgs)
	}
}

func TestStitchContextEntriesWithOccurrence_DuplicateSameTsMessages(t *testing.T) {
	base := time.Date(2026, 11, 2, 14, 0, 0, 777777777, time.UTC)
	sameTsStream := []*LogEntry{
		{Timestamp: base, Message: "L0"},
		{Timestamp: base, Message: "DUP: retry failed"},
		{Timestamp: base, Message: "L2"},
		{Timestamp: base, Message: "L3"},
		{Timestamp: base, Message: "L4"},
		{Timestamp: base, Message: "DUP: retry failed"},
		{Timestamp: base, Message: "L6"},
		{Timestamp: base, Message: "L7"},
	}

	occ0 := stitchContextEntriesWithOccurrence(
		sameTsStream, false,
		sameTsStream, false,
		base, "DUP: retry failed", 0,
		3, 3,
		CursorDirNone, 0,
		sameTsStream[1],
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)
	if occ0.anchorIndex != 1 || len(occ0.entries) != 5 {
		t.Fatalf("occ0 anchorIndex=%d len=%d, want 1 and 5", occ0.anchorIndex, len(occ0.entries))
	}
	if occ0.beforeEntries[0].Message != "L0" || occ0.afterEntries[2].Message != "L4" {
		t.Fatalf("unexpected occ0 window: before=%+v after=%+v", occ0.beforeEntries, occ0.afterEntries)
	}

	occ1 := stitchContextEntriesWithOccurrence(
		sameTsStream, false,
		sameTsStream, false,
		base, "DUP: retry failed", 1,
		3, 3,
		CursorDirNone, 0,
		sameTsStream[5],
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)
	if occ1.anchorIndex != 3 || len(occ1.entries) != 6 {
		t.Fatalf("occ1 anchorIndex=%d len=%d, want 3 and 6", occ1.anchorIndex, len(occ1.entries))
	}
	if occ1.beforeEntries[0].Message != "L2" || occ1.afterEntries[0].Message != "L6" || occ1.afterEntries[1].Message != "L7" {
		t.Fatalf("unexpected occ1 window: before=%+v after=%+v", occ1.beforeEntries, occ1.afterEntries)
	}
}


