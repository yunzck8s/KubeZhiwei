package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVMCache_NodeRangeAlignmentTTLClampAndNodeUsage(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)

	prevNow := vmCacheNow
	now := time.Unix(1700000175, 0).UTC()
	vmCacheNow = func() time.Time { return now }
	t.Cleanup(func() { vmCacheNow = prevNow })

	var rangeCalls, usageCalls atomic.Int32
	var lastRangeEnd atomic.Int64
	var returnEmptyUsage atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "query_range") {
			rangeCalls.Add(1)
			var endVal int64
			_, _ = fmt.Sscan(r.URL.Query().Get("end"), &endVal)
			lastRangeEnd.Store(endVal)
			_, _ = w.Write([]byte(matrixResponse(`[[1700000100,"25.5"],[1700000160,"30.5"]]`)))
			return
		}
		usageCalls.Add(1)
		if returnEmptyUsage.Load() {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"instance":"10.0.0.1:9100"},"value":[1700000160,"42.5"]}
		]}}`))
	}))
	defer srv.Close()
	stubVMSelect(t, srv)

	// 1. GetNodeRangeMetricsForCluster: step=60 aligns 1700000175 -> 1700000160, TTL=60s
	pts, err := GetNodeRangeMetricsForCluster("prod", 60, 60)
	if err != nil || len(pts) != 2 {
		t.Fatalf("GetNodeRangeMetricsForCluster failed: len=%d err=%v", len(pts), err)
	}
	if lastRangeEnd.Load() != 1700000160 {
		t.Fatalf("expected aligned query_range end=1700000160, got %d", lastRangeEnd.Load())
	}
	if rangeCalls.Load() != 4 { // 4 concurrent queries per uncached call
		t.Fatalf("expected 4 prom range queries on miss, got %d", rangeCalls.Load())
	}

	// Verify TTL=60s in Valkey
	var foundRangeKey bool
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{vm}:node_range:") {
			foundRangeKey = true
			if ttl := mr.TTL(k); ttl < 58*time.Second || ttl > 60*time.Second {
				t.Fatalf("expected 60s TTL for step=60, got %v", ttl)
			}
		}
	}
	if !foundRangeKey {
		t.Fatalf("expected node_range key in Valkey")
	}

	// Same 60s bucket -> cache HIT
	now = time.Unix(1700000179, 0).UTC()
	pts2, err := GetNodeRangeMetricsForCluster("prod", 60, 60)
	if err != nil || len(pts2) != 2 || rangeCalls.Load() != 4 {
		t.Fatalf("expected cache hit in same 60s bucket, rangeCalls=%d err=%v", rangeCalls.Load(), err)
	}

	// Step=300 clamps TTL to 60s; step=15 uses 15s
	if _, err := GetNodeRangeMetricsForCluster("prod", 120, 300); err != nil {
		t.Fatalf("step=300 query failed: %v", err)
	}
	if _, err := GetNodeRangeMetricsForCluster("prod", 30, 15); err != nil {
		t.Fatalf("step=15 query failed: %v", err)
	}
	var found15s bool
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{vm}:node_range:") {
			if ttl := mr.TTL(k); ttl >= 13*time.Second && ttl <= 15*time.Second {
				found15s = true
			}
		}
	}
	if !found15s {
		t.Fatalf("expected 15s TTL key for step=15")
	}

	// 2. GetNodeUsageForCluster: TTL=30s, cluster separation, non-nil empty slice
	u1, err := GetNodeUsageForCluster("prod")
	if err != nil || len(u1) != 1 || usageCalls.Load() != 2 {
		t.Fatalf("GetNodeUsageForCluster(prod) failed: %+v calls=%d err=%v", u1, usageCalls.Load(), err)
	}
	var foundUsageKey bool
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "kubea:qc:{vm}:node_usage:") {
			foundUsageKey = true
			if ttl := mr.TTL(k); ttl < 28*time.Second || ttl > 30*time.Second {
				t.Fatalf("expected 30s TTL for node_usage, got %v", ttl)
			}
		}
	}
	if !foundUsageKey {
		t.Fatalf("expected node_usage key in Valkey")
	}

	// Second call hits cache
	u2, err := GetNodeUsageForCluster("prod")
	if err != nil || len(u2) != 1 || usageCalls.Load() != 2 {
		t.Fatalf("expected node_usage cache hit, calls=%d err=%v", usageCalls.Load(), err)
	}

	// Different cluster + empty result -> non-nil empty slice
	returnEmptyUsage.Store(true)
	uEmpty, err := GetNodeUsageForCluster("staging")
	if err != nil || uEmpty == nil || len(uEmpty) != 0 {
		t.Fatalf("expected non-nil empty slice for empty VM usage, got %#v err=%v", uEmpty, err)
	}
}
