package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/url"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"google.golang.org/protobuf/encoding/protowire"
)

// buildTestPprofPayload 使用标准 protowire 构造测试用 pprof 二进制（可选 gzip 压缩）
func buildTestPprofPayload(sampleType, sampleUnit string, value int64, timeNanos, durNanos int64, gzipCompress bool) []byte {
	strTable := []string{
		"",
		sampleType,
		sampleUnit,
		"main.handleCheckout",
		"checkout.go",
		"runtime.mallocgc",
		"malloc.go",
	}

	var buf []byte
	// field 6: string_table
	for _, s := range strTable {
		buf = protowire.AppendTag(buf, 6, protowire.BytesType)
		buf = protowire.AppendString(buf, s)
	}
	// field 1: sample_type (type=1, unit=2)
	var vt []byte
	vt = protowire.AppendTag(vt, 1, protowire.VarintType)
	vt = protowire.AppendVarint(vt, 1)
	vt = protowire.AppendTag(vt, 2, protowire.VarintType)
	vt = protowire.AppendVarint(vt, 2)
	buf = protowire.AppendTag(buf, 1, protowire.BytesType)
	buf = protowire.AppendBytes(buf, vt)

	// field 5: functions (id=1 leaf runtime.mallocgc, id=2 caller main.handleCheckout)
	appendFn := func(id uint64, nameIdx, fileIdx uint64) {
		var fn []byte
		fn = protowire.AppendTag(fn, 1, protowire.VarintType)
		fn = protowire.AppendVarint(fn, id)
		fn = protowire.AppendTag(fn, 2, protowire.VarintType)
		fn = protowire.AppendVarint(fn, nameIdx)
		fn = protowire.AppendTag(fn, 4, protowire.VarintType)
		fn = protowire.AppendVarint(fn, fileIdx)
		buf = protowire.AppendTag(buf, 5, protowire.BytesType)
		buf = protowire.AppendBytes(buf, fn)
	}
	appendFn(1, 5, 6)
	appendFn(2, 3, 4)

	// field 4: locations (id=10 -> fn 1 line 88, id=20 -> fn 2 line 42)
	appendLoc := func(locID, fnID, line uint64) {
		var ln []byte
		ln = protowire.AppendTag(ln, 1, protowire.VarintType)
		ln = protowire.AppendVarint(ln, fnID)
		ln = protowire.AppendTag(ln, 2, protowire.VarintType)
		ln = protowire.AppendVarint(ln, line)

		var loc []byte
		loc = protowire.AppendTag(loc, 1, protowire.VarintType)
		loc = protowire.AppendVarint(loc, locID)
		loc = protowire.AppendTag(loc, 4, protowire.BytesType)
		loc = protowire.AppendBytes(loc, ln)

		buf = protowire.AppendTag(buf, 4, protowire.BytesType)
		buf = protowire.AppendBytes(buf, loc)
	}
	appendLoc(10, 1, 88)
	appendLoc(20, 2, 42)

	// field 2: sample (packed location_ids [10, 20], value [value])
	var packedLocs []byte
	packedLocs = protowire.AppendVarint(packedLocs, 10)
	packedLocs = protowire.AppendVarint(packedLocs, 20)
	var smp []byte
	smp = protowire.AppendTag(smp, 1, protowire.BytesType)
	smp = protowire.AppendBytes(smp, packedLocs)
	smp = protowire.AppendTag(smp, 2, protowire.VarintType)
	smp = protowire.AppendVarint(smp, uint64(value))
	buf = protowire.AppendTag(buf, 2, protowire.BytesType)
	buf = protowire.AppendBytes(buf, smp)

	if timeNanos > 0 {
		buf = protowire.AppendTag(buf, 9, protowire.VarintType)
		buf = protowire.AppendVarint(buf, uint64(timeNanos))
	}
	if durNanos > 0 {
		buf = protowire.AppendTag(buf, 10, protowire.VarintType)
		buf = protowire.AppendVarint(buf, uint64(durNanos))
	}

	if !gzipCompress {
		return buf
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(buf)
	_ = gw.Close()
	return gz.Bytes()
}

func TestApmProfileIngester_GzipParseLabelStripCumulativeDeltaAndBatchFlush(t *testing.T) {
	mockConn := &mockApmCHConn{
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			return &fakeCHRows{items: [][]any{
				{"profiling_stacks"},
				{"profiling_samples"},
				{"profiling_profiles"},
			}}, nil
		},
	}

	resolver := NewApmClickHouseResolver(&config.ApmConfig{
		ClickHouseAddr:     "127.0.0.1:9000",
		ClickHouseDatabase: "kubea_apm",
	}, nil, nil, nil)
	resolver.SetOpenConnForTest(func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
		return mockConn, nil
	})

	ingester := NewApmProfileIngester(resolver, &config.ApmConfig{})
	defer ingester.Close()

	// 1. 校验控制查询参数剥离（service.name / cluster / from / token 不进入 Labels Map）
	q, _ := url.ParseQuery("service.name=%2Fk8s%2Foteldemo%2Fcheckout&cluster=TST-1&from=100&until=200&token=abc&container.id=cid-1&host.name=node-1")
	cls, svcName, labels := ParseProfileIngestParams(q)
	if cls != "TST-1" || svcName != "/k8s/oteldemo/checkout" {
		t.Fatalf("解析基础参数错误: cls=%q svc=%q", cls, svcName)
	}
	if _, bad := labels["from"]; bad {
		t.Fatal("控制参数 from 未被剥离")
	}
	if labels["container.id"] != "cid-1" || labels["host.name"] != "node-1" {
		t.Fatalf("合法容器标签丢失: %v", labels)
	}

	// 2. 上报 gzip 压缩的 eBPF CPU pprof（同时校验 TimeNanos=0 时间兜底与 FNV-1a StackHash）
	ebpfPayload := buildTestPprofPayload("ebpf:cpu:nanoseconds", "nanoseconds", 45_000_000, 0, 0, true)
	n1, err := ingester.Ingest(context.Background(), cls, svcName, labels, ebpfPayload)
	if err != nil || n1 != 1 {
		t.Fatalf("Ingest eBPF CPU 失败: n=%d err=%v", n1, err)
	}

	// 3. 原生 Go 累积型 alloc_space 差分：第一次上报建立基线（入库 0 条），第二次上报计算增量 3000-1000=2000
	nowNs := time.Now().UnixNano()
	goCum1 := buildTestPprofPayload("alloc_space", "bytes", 1000, nowNs, int64(10*time.Second), false)
	nCum1, err := ingester.Ingest(context.Background(), cls, svcName, labels, goCum1)
	if err != nil || nCum1 != 0 {
		t.Fatalf("首次累积型 Go alloc_space 应仅建基线返回 0 样本, got n=%d err=%v", nCum1, err)
	}
	goCum2 := buildTestPprofPayload("alloc_space", "bytes", 3000, nowNs+int64(10*time.Second), int64(10*time.Second), false)
	nCum2, err := ingester.Ingest(context.Background(), cls, svcName, labels, goCum2)
	if err != nil || nCum2 != 1 {
		t.Fatalf("二次累积型 Go alloc_space 应计算增量入库 1 样本, got n=%d err=%v", nCum2, err)
	}

	if err := ingester.FlushAll(context.Background()); err != nil {
		t.Fatalf("FlushAll 失败: %v", err)
	}

	var stacksBatch, samplesBatch *fakeCHBatch
	for sqlText, b := range mockConn.batches {
		if bytes.Contains([]byte(sqlText), []byte("profiling_stacks")) {
			stacksBatch = b
		}
		if bytes.Contains([]byte(sqlText), []byte("profiling_samples")) {
			samplesBatch = b
		}
	}
	if stacksBatch == nil || !stacksBatch.sent || len(stacksBatch.appended) != 1 {
		t.Fatalf("相同调用栈应按 Hash 去重为 1 条写入 profiling_stacks, got: %+v", stacksBatch)
	}
	if samplesBatch == nil || !samplesBatch.sent || len(samplesBatch.appended) != 2 {
		t.Fatalf("应写入 2 条样本 (eBPF CPU + Go alloc_space Delta), got: %+v", samplesBatch)
	}
	if samplesBatch.appended[1][6].(int64) != 2000 {
		t.Fatalf("Go alloc_space 增量值应为 2000, got %v", samplesBatch.appended[1][6])
	}
}
