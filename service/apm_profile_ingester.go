package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	maxProfileBodyBytes   = 32 * 1024 * 1024 // 单次 pprof 最大 32 MiB 防内存打爆
	defaultBatchRowLimit  = 10000
	defaultBatchFlushTick = 5 * time.Second
	deltaCacheMaxEntries  = 16384
	deltaCacheTTL         = 15 * time.Minute
)

// strippedProfileQueryKeys 剥离 URL 控制查询参数，严禁写入 ClickHouse Labels Map 造成高基数膨胀
var strippedProfileQueryKeys = map[string]bool{
	"service.name": true,
	"from":         true,
	"to":           true,
	"until":        true,
	"cluster":      true,
	"token":        true,
	"api_key":      true,
	"debug":        true,
	"seconds":      true,
	"gc":           true,
}

// ParsedPprofProfile 纯 Go 标准 protowire 解析出的 Google pprof 结构
type ParsedPprofProfile struct {
	SampleTypes   []PprofValueType
	Samples       []PprofSample
	Locations     map[uint64]PprofLocation
	Functions     map[uint64]PprofFunction
	StringTable   []string
	TimeNanos     int64
	DurationNanos int64
}

type PprofValueType struct {
	Type string
	Unit string
}

type PprofSample struct {
	LocationIDs []uint64
	Values      []int64
}

type PprofLocation struct {
	ID    uint64
	Lines []PprofLine
}

type PprofLine struct {
	FunctionID uint64
	Line       int64
}

type PprofFunction struct {
	ID       uint64
	Name     string
	Filename string
}

// ParsePprofBinary 解析 gzip 或裸二进制 Google pprof (`perftools.profiles.Profile`)
func ParsePprofBinary(raw []byte) (*ParsedPprofProfile, error) {
	if len(raw) == 0 {
		return nil, errors.New("空的 pprof 请求体")
	}
	data := raw
	// Gzip 魔数 0x1f 0x8b 自适应解压
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("解压 gzip pprof 失败: %w", err)
		}
		defer gr.Close()
		decompressed, err := io.ReadAll(io.LimitReader(gr, maxProfileBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("读取解压后 pprof 失败: %w", err)
		}
		if len(decompressed) > maxProfileBodyBytes {
			return nil, errors.New("解压后的 pprof 超出 32 MiB 上限")
		}
		data = decompressed
	}

	type rawValType struct{ typIdx, unitIdx int64 }
	type rawFunc struct {
		id              uint64
		nameIdx, sysIdx int64
		fileIdx         int64
	}
	var (
		rawSampleTypes []rawValType
		samples        []PprofSample
		locations      = make(map[uint64]PprofLocation)
		rawFuncs       []rawFunc
		strTab         []string
		timeNanos      int64
		durNanos       int64
	)

	b := data
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]

		switch num {
		case 1: // repeated ValueType sample_type
			if typ != protowire.BytesType {
				return nil, errors.New("pprof sample_type wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			vt, err := parseRawValueType(msg)
			if err != nil {
				return nil, err
			}
			rawSampleTypes = append(rawSampleTypes, rawValType{typIdx: vt[0], unitIdx: vt[1]})

		case 2: // repeated Sample sample
			if typ != protowire.BytesType {
				return nil, errors.New("pprof sample wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			smp, err := parseRawSample(msg)
			if err != nil {
				return nil, err
			}
			samples = append(samples, smp)

		case 4: // repeated Location location
			if typ != protowire.BytesType {
				return nil, errors.New("pprof location wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			loc, err := parseRawLocation(msg)
			if err != nil {
				return nil, err
			}
			if loc.ID != 0 {
				locations[loc.ID] = loc
			}

		case 5: // repeated Function function
			if typ != protowire.BytesType {
				return nil, errors.New("pprof function wire type 非法")
			}
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			fn, err := parseRawFunction(msg)
			if err != nil {
				return nil, err
			}
			rawFuncs = append(rawFuncs, rawFunc{id: fn[0], nameIdx: int64(fn[1]), sysIdx: int64(fn[2]), fileIdx: int64(fn[3])})

		case 6: // repeated string string_table
			if typ != protowire.BytesType {
				return nil, errors.New("pprof string_table wire type 非法")
			}
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			strTab = append(strTab, s)

		case 9: // int64 time_nanos
			if typ != protowire.VarintType {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return nil, protowire.ParseError(m)
				}
				b = b[m:]
				continue
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			timeNanos = int64(v)

		case 10: // int64 duration_nanos
			if typ != protowire.VarintType {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return nil, protowire.ParseError(m)
				}
				b = b[m:]
				continue
			}
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
			durNanos = int64(v)

		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}

	strAt := func(idx int64) string {
		if idx < 0 || int(idx) >= len(strTab) {
			return ""
		}
		return strTab[idx]
	}

	sampleTypes := make([]PprofValueType, 0, len(rawSampleTypes))
	for _, rvt := range rawSampleTypes {
		sampleTypes = append(sampleTypes, PprofValueType{
			Type: strAt(rvt.typIdx),
			Unit: strAt(rvt.unitIdx),
		})
	}

	functions := make(map[uint64]PprofFunction, len(rawFuncs))
	for _, rf := range rawFuncs {
		if rf.id == 0 {
			continue
		}
		name := strAt(rf.nameIdx)
		if name == "" {
			name = strAt(rf.sysIdx)
		}
		functions[rf.id] = PprofFunction{
			ID:       rf.id,
			Name:     name,
			Filename: strAt(rf.fileIdx),
		}
	}

	return &ParsedPprofProfile{
		SampleTypes:   sampleTypes,
		Samples:       samples,
		Locations:     locations,
		Functions:     functions,
		StringTable:   strTab,
		TimeNanos:     timeNanos,
		DurationNanos: durNanos,
	}, nil
}

func parseRawValueType(b []byte) ([2]int64, error) {
	var out [2]int64
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out, protowire.ParseError(n)
		}
		b = b[n:]
		if typ == protowire.VarintType && (num == 1 || num == 2) {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return out, protowire.ParseError(m)
			}
			b = b[m:]
			out[num-1] = int64(v)
		} else {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return out, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return out, nil
}

func parseRawSample(b []byte) (PprofSample, error) {
	var s PprofSample
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return s, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1: // repeated uint64 location_id (packed or unpacked)
			if typ == protowire.BytesType {
				packed, m := protowire.ConsumeBytes(b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
				for len(packed) > 0 {
					v, pm := protowire.ConsumeVarint(packed)
					if pm < 0 {
						return s, protowire.ParseError(pm)
					}
					packed = packed[pm:]
					s.LocationIDs = append(s.LocationIDs, v)
				}
			} else if typ == protowire.VarintType {
				v, m := protowire.ConsumeVarint(b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
				s.LocationIDs = append(s.LocationIDs, v)
			} else {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
			}
		case 2: // repeated int64 value (packed or unpacked)
			if typ == protowire.BytesType {
				packed, m := protowire.ConsumeBytes(b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
				for len(packed) > 0 {
					v, pm := protowire.ConsumeVarint(packed)
					if pm < 0 {
						return s, protowire.ParseError(pm)
					}
					packed = packed[pm:]
					s.Values = append(s.Values, int64(v))
				}
			} else if typ == protowire.VarintType {
				v, m := protowire.ConsumeVarint(b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
				s.Values = append(s.Values, int64(v))
			} else {
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					return s, protowire.ParseError(m)
				}
				b = b[m:]
			}
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return s, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return s, nil
}

func parseRawLocation(b []byte) (PprofLocation, error) {
	var loc PprofLocation
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return loc, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return loc, protowire.ParseError(m)
			}
			b = b[m:]
			loc.ID = v
		case num == 4 && typ == protowire.BytesType:
			msg, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return loc, protowire.ParseError(m)
			}
			b = b[m:]
			ln, err := parseRawLine(msg)
			if err != nil {
				return loc, err
			}
			loc.Lines = append(loc.Lines, ln)
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return loc, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return loc, nil
}

func parseRawLine(b []byte) (PprofLine, error) {
	var ln PprofLine
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return ln, protowire.ParseError(n)
		}
		b = b[n:]
		if typ == protowire.VarintType && (num == 1 || num == 2) {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return ln, protowire.ParseError(m)
			}
			b = b[m:]
			if num == 1 {
				ln.FunctionID = v
			} else {
				ln.Line = int64(v)
			}
		} else {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return ln, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return ln, nil
}

func parseRawFunction(b []byte) ([4]uint64, error) {
	var out [4]uint64
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out, protowire.ParseError(n)
		}
		b = b[n:]
		if typ == protowire.VarintType && num >= 1 && num <= 4 {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return out, protowire.ParseError(m)
			}
			b = b[m:]
			out[num-1] = v
		} else {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return out, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return out, nil
}

// ComputeProfileStackHash 按 Coroot 规范对叶子帧到根帧列表计算 64 位 FNV-1a 哈希
func ComputeProfileStackHash(stack []string) uint64 {
	h := fnv.New64a()
	for _, frame := range stack {
		_, _ = h.Write([]byte(frame))
	}
	return h.Sum64()
}

// normalizeSampleProfileType 对齐 coroot-node-agent 与标准 Go pprof 的 sample_type 命名
func normalizeSampleProfileType(vt PprofValueType) string {
	typ := strings.TrimSpace(vt.Type)
	unit := strings.TrimSpace(vt.Unit)
	if typ == "" {
		return ""
	}
	// coroot-node-agent 发送的 st.Type 已自带完整前缀如 "ebpf:cpu:nanoseconds" / "java:cpu:nanoseconds"
	if strings.Contains(typ, ":") {
		return typ
	}
	// 原生 Go net/http/pprof 或 Pyroscope 风格上报补齐标准前缀
	switch typ {
	case "cpu", "samples":
		if unit == "nanoseconds" || typ == "cpu" {
			return "go:profile_cpu:nanoseconds"
		}
	case "alloc_objects":
		return "go:heap_alloc_objects:count"
	case "alloc_space":
		return "go:heap_alloc_space:bytes"
	case "inuse_objects":
		return "go:heap_inuse_objects:count"
	case "inuse_space":
		return "go:heap_inuse_space:bytes"
	case "goroutine":
		return "go:goroutine_goroutine:count"
	case "contentions":
		return "go:mutex_contentions:count"
	case "delay":
		return "go:mutex_delay:nanoseconds"
	}
	if unit != "" {
		return fmt.Sprintf("go:%s:%s", typ, unit)
	}
	return typ
}

func isCumulativeRawGoType(vt PprofValueType) bool {
	// coroot-node-agent 发送的带冒号类型已在采集侧完成差分；仅针对直接推送的原生 Go 累积型 Profile 计算 Delta
	if strings.Contains(vt.Type, ":") {
		return false
	}
	switch vt.Type {
	case "alloc_objects", "alloc_space", "contentions", "delay":
		return true
	default:
		return false
	}
}

type deltaStateKey struct {
	cluster     string
	serviceName string
	instanceKey string
	profileType string
	stackHash   uint64
}

type deltaStateVal struct {
	prevValue int64
	updatedAt time.Time
}

type profileStackRecord struct {
	ServiceName string
	Hash        uint64
	LastSeen    time.Time
	Stack       []string
}

type profileSampleRecord struct {
	ServiceName string
	Type        string
	Start       time.Time
	End         time.Time
	Labels      map[string]string
	StackHash   uint64
	Value       int64
}

type clusterProfileBuffer struct {
	stacks  []profileStackRecord
	samples []profileSampleRecord
}

// ApmProfileIngester 原生 pprof 接收器与异步栈去重批量写盘引擎
type ApmProfileIngester struct {
	chResolver *ApmClickHouseResolver
	baseCfg    *config.ApmConfig
	batchLimit int
	flushEvery time.Duration

	mu      sync.Mutex
	buffers map[string]*clusterProfileBuffer
	deltas  map[deltaStateKey]deltaStateVal
	stopCh  chan struct{}
	stopped bool
}

// NewApmProfileIngester 创建并启动异步批量写入器
func NewApmProfileIngester(chResolver *ApmClickHouseResolver, baseCfg *config.ApmConfig) *ApmProfileIngester {
	ing := &ApmProfileIngester{
		chResolver: chResolver,
		baseCfg:    baseCfg,
		batchLimit: defaultBatchRowLimit,
		flushEvery: defaultBatchFlushTick,
		buffers:    make(map[string]*clusterProfileBuffer),
		deltas:     make(map[deltaStateKey]deltaStateVal),
		stopCh:     make(chan struct{}),
	}
	go ing.flushLoop()
	return ing
}

func (ing *ApmProfileIngester) flushLoop() {
	ticker := time.NewTicker(ing.flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ing.stopCh:
			return
		case <-ticker.C:
			_ = ing.FlushAll(context.Background())
		}
	}
}

// Close 停止后台定时器并冲刷所有缓冲样本
func (ing *ApmProfileIngester) Close() {
	if ing == nil {
		return
	}
	ing.mu.Lock()
	if ing.stopped {
		ing.mu.Unlock()
		return
	}
	ing.stopped = true
	close(ing.stopCh)
	ing.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ing.FlushAll(ctx)
}

// ParseProfileIngestParams 从 URL Query 提取 service.name、cluster 并剥离控制字段生成干净的 Labels Map
func ParseProfileIngestParams(q url.Values) (cluster, serviceName string, cleanLabels map[string]string) {
	cleanLabels = make(map[string]string)
	cluster = strings.TrimSpace(q.Get("cluster"))
	if cluster == "" {
		cluster = config.DefaultAutoTriggerCluster
	}
	serviceName = strings.TrimSpace(q.Get("service.name"))
	if serviceName == "" {
		serviceName = strings.TrimSpace(q.Get("service"))
	}

	for k, vs := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || strippedProfileQueryKeys[lk] || k == "service" {
			continue
		}
		if len(vs) > 0 && vs[0] != "" {
			cleanLabels[k] = vs[0]
		}
	}
	return cluster, serviceName, cleanLabels
}

// Ingest 解析并缓存一条上报的 pprof 数据（达到批次阈值立即刷盘）
func (ing *ApmProfileIngester) Ingest(ctx context.Context, cluster, serviceName string, labels map[string]string, rawBody []byte) (int, error) {
	if ing == nil {
		return 0, errors.New("APM Profile Ingester 未初始化")
	}
	svc := strings.TrimSpace(serviceName)
	if svc == "" {
		return 0, errors.New("service.name 参数不能为空")
	}
	prof, err := ParsePprofBinary(rawBody)
	if err != nil {
		return 0, err
	}

	now := time.Now()
	end := now
	if prof.TimeNanos > 0 {
		end = time.Unix(0, prof.TimeNanos)
	}
	dur := 60 * time.Second
	if prof.DurationNanos > 0 {
		dur = time.Duration(prof.DurationNanos)
	}
	start := end.Add(-dur)

	cls := normalizeClusterKey(cluster)
	instKey := labels["container.id"]
	if instKey == "" {
		instKey = labels["pod"] + "/" + labels["host.name"]
	}

	var newStacks []profileStackRecord
	var newSamples []profileSampleRecord
	seenHashInBatch := make(map[uint64]bool)

	type preparedProfileSample struct {
		stack []string
		hash  uint64
		val   int64
	}

	for stIdx, st := range prof.SampleTypes {
		normType := normalizeSampleProfileType(st)
		if normType == "" {
			continue
		}
		needDelta := isCumulativeRawGoType(st)
		prepared := make([]preparedProfileSample, 0, len(prof.Samples))

		for _, smp := range prof.Samples {
			if stIdx >= len(smp.Values) {
				continue
			}
			val := smp.Values[stIdx]
			if val <= 0 {
				continue
			}

			var stack []string
			for _, locID := range smp.LocationIDs {
				loc, ok := prof.Locations[locID]
				if !ok {
					continue
				}
				for _, ln := range loc.Lines {
					fn, fOk := prof.Functions[ln.FunctionID]
					if !fOk || fn.Name == "" {
						continue
					}
					stack = append(stack, fmt.Sprintf("%s %s:%d", fn.Name, fn.Filename, ln.Line))
				}
			}
			if len(stack) == 0 {
				continue
			}
			prepared = append(prepared, preparedProfileSample{
				stack: stack,
				hash:  ComputeProfileStackHash(stack),
				val:   val,
			})
		}
		if len(prepared) == 0 {
			continue
		}
		if needDelta {
			hashes := make([]uint64, len(prepared))
			vals := make([]int64, len(prepared))
			for i, item := range prepared {
				hashes[i] = item.hash
				vals[i] = item.val
			}
			deltas := ing.computeProfileDeltas(ctx, cls, svc, instKey, normType, hashes, vals, now)
			for i := range prepared {
				if deltas[i] <= 0 {
					// 首次观测建立累积基线，或计数器回退/无增长时跳过
					prepared[i].val = 0
				} else {
					prepared[i].val = deltas[i]
				}
			}
		}

		for _, item := range prepared {
			if item.val <= 0 {
				continue
			}
			if !seenHashInBatch[item.hash] {
				seenHashInBatch[item.hash] = true
				newStacks = append(newStacks, profileStackRecord{
					ServiceName: svc,
					Hash:        item.hash,
					LastSeen:    end,
					Stack:       item.stack,
				})
			}

			lblCopy := make(map[string]string, len(labels))
			for k, v := range labels {
				lblCopy[k] = v
			}
			newSamples = append(newSamples, profileSampleRecord{
				ServiceName: svc,
				Type:        normType,
				Start:       start,
				End:         end,
				Labels:      lblCopy,
				StackHash:   item.hash,
				Value:       item.val,
			})
		}
	}

	ing.mu.Lock()
	buf := ing.buffers[cls]
	if buf == nil {
		buf = &clusterProfileBuffer{}
		ing.buffers[cls] = buf
	}
	buf.stacks = append(buf.stacks, newStacks...)
	buf.samples = append(buf.samples, newSamples...)
	shouldFlush := len(buf.samples) >= ing.batchLimit
	ing.mu.Unlock()

	if shouldFlush {
		if fErr := ing.FlushCluster(ctx, cls); fErr != nil {
			return len(newSamples), fErr
		}
	}
	return len(newSamples), nil
}

// FlushAll 冲刷所有集群的待写入剖析批次
func (ing *ApmProfileIngester) FlushAll(ctx context.Context) error {
	if ing == nil {
		return nil
	}
	ing.mu.Lock()
	clusters := make([]string, 0, len(ing.buffers))
	for cls, b := range ing.buffers {
		if b != nil && (len(b.samples) > 0 || len(b.stacks) > 0) {
			clusters = append(clusters, cls)
		}
	}
	ing.mu.Unlock()

	var firstErr error
	for _, cls := range clusters {
		if err := ing.FlushCluster(ctx, cls); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// FlushCluster 将指定集群缓冲中的栈字典与剖析样本写入 ClickHouse
func (ing *ApmProfileIngester) FlushCluster(ctx context.Context, cluster string) error {
	if ing == nil || ing.chResolver == nil {
		return nil
	}
	cls := normalizeClusterKey(cluster)

	ing.mu.Lock()
	buf := ing.buffers[cls]
	if buf == nil || (len(buf.stacks) == 0 && len(buf.samples) == 0) {
		ing.mu.Unlock()
		return nil
	}
	stacks := buf.stacks
	samples := buf.samples
	ing.buffers[cls] = &clusterProfileBuffer{}
	ing.mu.Unlock()

	chClient, err := ing.chResolver.Resolve(ctx, cls)
	if err != nil {
		logger.Warn(fmt.Sprintf("Flush profiling samples 获取集群 %s ClickHouse 失败: %v", cls, err))
		return err
	}

	// 同批次内按 (ServiceName, Hash) 栈去重，减少 ReplacingMergeTree 写放大
	type stackDedupKey struct {
		svc  string
		hash uint64
	}
	dedupStacks := make(map[stackDedupKey]profileStackRecord, len(stacks))
	for _, st := range stacks {
		k := stackDedupKey{svc: st.ServiceName, hash: st.Hash}
		if prev, ok := dedupStacks[k]; !ok || st.LastSeen.After(prev.LastSeen) {
			dedupStacks[k] = st
		}
	}

	if len(dedupStacks) > 0 {
		qStacksInsert := fmt.Sprintf("INSERT INTO %s (ServiceName, Hash, LastSeen, Stack)", chClient.WriteTable("profiling_stacks"))
		batch, bErr := chClient.Conn.PrepareBatch(ctx, qStacksInsert)
		if bErr != nil {
			return fmt.Errorf("PrepareBatch profiling_stacks 失败: %w", bErr)
		}
		for _, st := range dedupStacks {
			if aErr := batch.Append(st.ServiceName, st.Hash, st.LastSeen, st.Stack); aErr != nil {
				_ = batch.Abort()
				return fmt.Errorf("Append profiling_stacks 失败: %w", aErr)
			}
		}
		if sErr := batch.Send(); sErr != nil {
			return fmt.Errorf("Send profiling_stacks 失败: %w", sErr)
		}
	}

	if len(samples) > 0 {
		qSamplesInsert := fmt.Sprintf("INSERT INTO %s (ServiceName, Type, Start, End, Labels, StackHash, Value)", chClient.WriteTable("profiling_samples"))
		batch, bErr := chClient.Conn.PrepareBatch(ctx, qSamplesInsert)
		if bErr != nil {
			return fmt.Errorf("PrepareBatch profiling_samples 失败: %w", bErr)
		}
		for _, smp := range samples {
			if aErr := batch.Append(smp.ServiceName, smp.Type, smp.Start, smp.End, smp.Labels, smp.StackHash, smp.Value); aErr != nil {
				_ = batch.Abort()
				return fmt.Errorf("Append profiling_samples 失败: %w", aErr)
			}
		}
		if sErr := batch.Send(); sErr != nil {
			return fmt.Errorf("Send profiling_samples 失败: %w", sErr)
		}
	}

	return nil
}

func constantTimeEquals(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func extractCollectorTokenFromReq(c *gin.Context) string {
	if tok := strings.TrimSpace(c.GetHeader("X-API-Key")); tok != "" {
		return tok
	}
	if auth := strings.TrimSpace(c.GetHeader("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	return strings.TrimSpace(c.Query("api_key"))
}

// GinProfileIngestHandler 用于集群内部 `:19191/v1/profiles` 的零摩擦 pprof 接收端点
func GinProfileIngestHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		handleProfileIngestHTTP(c, false)
	}
}

// GinAuthenticatedProfileIngestHandler 用于主端口 `:19090/api/v1/profiles` 的带令牌校验跨集群上报入口
func GinAuthenticatedProfileIngestHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		handleProfileIngestHTTP(c, true)
	}
}

func handleProfileIngestHTTP(c *gin.Context, requireAuthOnPublicPort bool) {
	apmSvcMu.RLock()
	svc := ApmSvc
	apmSvcMu.RUnlock()
	if svc == nil || svc.ingester == nil {
		c.String(http.StatusServiceUnavailable, "APM profile ingester not initialized")
		return
	}

	var configuredToken string
	if svc.baseCfg != nil {
		configuredToken = strings.TrimSpace(svc.baseCfg.CollectorToken)
	}
	gotToken := extractCollectorTokenFromReq(c)

	if configuredToken != "" {
		if !constantTimeEquals(gotToken, configuredToken) && !constantTimeEquals(gotToken, config.AdminToken) {
			c.JSON(http.StatusUnauthorized, gin.H{"msg": "无效的 Profiling 采集令牌", "data": nil})
			return
		}
	} else if requireAuthOnPublicPort {
		// 主端口 :19090 未配置 collector_token 时要求携带 AdminToken，内部端口 :19191 免密直通
		if !constantTimeEquals(gotToken, config.AdminToken) {
			c.JSON(http.StatusUnauthorized, gin.H{"msg": "主端口跨集群上报需配置 collector_token 或携带管理员令牌", "data": nil})
			return
		}
	}

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxProfileBodyBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "读取 pprof 请求体失败: " + err.Error(), "data": nil})
		return
	}
	if len(raw) > maxProfileBodyBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"msg": "pprof 请求体超过 32 MiB 限制", "data": nil})
		return
	}

	cluster, serviceName, cleanLabels := ParseProfileIngestParams(c.Request.URL.Query())
	count, err := svc.ingester.Ingest(c.Request.Context(), cluster, serviceName, cleanLabels, raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg":  "ok",
		"data": gin.H{"ingestedSamples": count},
	})
}
