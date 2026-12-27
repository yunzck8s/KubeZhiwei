package service

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// ApmProfileMeta 原生支持的 23 种 eBPF / Go / JVM 剖析类型元数据
type ApmProfileMeta struct {
	Category    string
	Name        string
	Unit        string
	Aggregation string // "sum" | "avg"
	Priority    int
}

var apmProfileCatalog = map[string]ApmProfileMeta{
	"java:cpu:nanoseconds":                {Category: "cpu", Name: "Java CPU (async-profiler)", Unit: "nanoseconds", Aggregation: "sum", Priority: 1},
	"go:profile_cpu:nanoseconds":          {Category: "cpu", Name: "Go CPU", Unit: "nanoseconds", Aggregation: "sum", Priority: 2},
	"ebpf:cpu:nanoseconds":                {Category: "cpu", Name: "CPU (eBPF)", Unit: "nanoseconds", Aggregation: "sum", Priority: 3},
	"ebpf:io_time:nanoseconds":            {Category: "io", Name: "Disk I/O 耗时 (eBPF)", Unit: "nanoseconds", Aggregation: "sum", Priority: 4},
	"ebpf:io_read:bytes":                  {Category: "io", Name: "Disk 读取字节 (eBPF)", Unit: "bytes", Aggregation: "sum", Priority: 5},
	"ebpf:io_write:bytes":                 {Category: "io", Name: "Disk 写入字节 (eBPF)", Unit: "bytes", Aggregation: "sum", Priority: 6},
	"go_runtime:heap_inuse_space:bytes":   {Category: "memory", Name: "Go 常驻堆内存 (inuse_space)", Unit: "bytes", Aggregation: "avg", Priority: 7},
	"go_runtime:heap_alloc_space:bytes":   {Category: "memory", Name: "Go 累计分配内存 (alloc_space)", Unit: "bytes", Aggregation: "sum", Priority: 8},
	"go_runtime:heap_inuse_objects:count": {Category: "memory", Name: "Go 常驻对象数 (inuse_objects)", Unit: "count", Aggregation: "avg", Priority: 9},
	"go_runtime:heap_alloc_objects:count": {Category: "memory", Name: "Go 分配对象数 (alloc_objects)", Unit: "count", Aggregation: "sum", Priority: 10},
	"go:heap_inuse_space:bytes":           {Category: "memory", Name: "Memory (inuse_space)", Unit: "bytes", Aggregation: "avg", Priority: 11},
	"go:heap_alloc_space:bytes":           {Category: "memory", Name: "Memory (alloc_space)", Unit: "bytes", Aggregation: "sum", Priority: 12},
	"go:heap_inuse_objects:count":         {Category: "memory", Name: "Memory (inuse_objects)", Unit: "count", Aggregation: "avg", Priority: 13},
	"go:heap_alloc_objects:count":         {Category: "memory", Name: "Memory (alloc_objects)", Unit: "count", Aggregation: "sum", Priority: 14},
	"go:goroutine_goroutine:count":        {Category: "goroutine", Name: "Goroutines 协程栈", Unit: "count", Aggregation: "avg", Priority: 15},
	"go:block_delay:nanoseconds":          {Category: "lock", Name: "Go 阻塞等待耗时 (block_delay)", Unit: "nanoseconds", Aggregation: "sum", Priority: 16},
	"go:block_contentions:count":          {Category: "lock", Name: "Go 阻塞竞争次数 (block_contentions)", Unit: "count", Aggregation: "sum", Priority: 17},
	"go:mutex_delay:nanoseconds":          {Category: "lock", Name: "Go 互斥锁等待耗时 (mutex_delay)", Unit: "nanoseconds", Aggregation: "sum", Priority: 18},
	"go:mutex_contentions:count":          {Category: "lock", Name: "Go 互斥锁竞争次数 (mutex_contentions)", Unit: "count", Aggregation: "sum", Priority: 19},
	"java:heap_alloc_space:bytes":         {Category: "memory", Name: "Java 堆分配空间 (alloc_space)", Unit: "bytes", Aggregation: "sum", Priority: 20},
	"java:heap_alloc_objects:count":       {Category: "memory", Name: "Java 堆分配对象数 (alloc_objects)", Unit: "count", Aggregation: "sum", Priority: 21},
	"java:lock_delay:nanoseconds":         {Category: "lock", Name: "Java 锁竞争耗时 (lock_delay)", Unit: "nanoseconds", Aggregation: "sum", Priority: 22},
	"java:lock_contentions:count":         {Category: "lock", Name: "Java 锁竞争次数 (lock_contentions)", Unit: "count", Aggregation: "sum", Priority: 23},
}

func lookupProfileMeta(typ string) ApmProfileMeta {
	if m, ok := apmProfileCatalog[typ]; ok {
		return m
	}
	parts := strings.Split(typ, ":")
	unit := "count"
	if len(parts) > 0 && parts[len(parts)-1] != "" {
		unit = parts[len(parts)-1]
	}
	return ApmProfileMeta{
		Name:        typ,
		Unit:        unit,
		Aggregation: "sum",
		Priority:    99,
	}
}

// ApmProfileTypeOption 前端剖析类型下拉项
type ApmProfileTypeOption struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Category string `json:"category,omitempty"`
	Unit     string `json:"unit,omitempty"`
}

// ApmProfileFrame 火焰图树节点（兼容单窗口与 Diff 前后周期对比）
type ApmProfileFrame struct {
	Name     string             `json:"name"`
	Total    int64              `json:"total"`
	Self     int64              `json:"self"`
	Base     int64              `json:"base,omitempty"`
	Comp     int64              `json:"comp,omitempty"`
	ColorBy  string             `json:"colorBy,omitempty"`
	Children []*ApmProfileFrame `json:"children,omitempty"`
}

// ApmApplicationProfileResponse 应用级 Profiling 完整响应
type ApmApplicationProfileResponse struct {
	ClickHouseReady bool                   `json:"clickhouseReady"`
	Profiles        []ApmProfileTypeOption `json:"profiles"`
	Instances       []string               `json:"instances"`
	ProfileType     string                 `json:"profileType,omitempty"`
	Diff            bool                   `json:"diff"`
	Timeline        *CorootChart           `json:"timeline,omitempty"`
	Flamegraph      *ApmProfileFrame       `json:"flamegraph,omitempty"`
}

// ApmProfileTarget 描述一个应用关联的 ClickHouse ServiceName 候选、容器 ID 映射与 K8s 元信息
type ApmProfileTarget struct {
	Namespace            string
	Kind                 string
	Name                 string
	ServiceCandidates    []string
	ContainerToInstance  map[string]string // container.id -> podName (或 hostName)
	InstanceToContainers map[string][]string
}

// BuildProfileServiceCandidates 为 K8s 工作负载（含 Deployment/StatefulSet/DaemonSet/CronJob/Pod）与宿主机 systemd 生成匹配 ServiceName 列表
func BuildProfileServiceCandidates(namespace, kind, name string, podNames []string, containerNames []string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}

	lk := strings.ToLower(strings.TrimSpace(kind))
	ns := strings.TrimSpace(namespace)
	nm := strings.TrimSpace(name)

	if lk == "hostservice" || ns == "" || ns == "_" {
		unit := strings.TrimSuffix(nm, ".service")
		add(fmt.Sprintf("/system.slice/%s.service", unit))
		add(nm)
		return out
	}

	// 标准 3 段式 /k8s/<ns>/<workload> 与 4 段式 /k8s/<ns>/<workload_or_pod>/<container>
	add(fmt.Sprintf("/k8s/%s/%s", ns, nm))
	for _, cn := range containerNames {
		add(fmt.Sprintf("/k8s/%s/%s/%s", ns, nm, cn))
	}
	if lk == "cronjob" {
		add(fmt.Sprintf("/k8s-cronjob/%s/%s", ns, nm))
		for _, cn := range containerNames {
			add(fmt.Sprintf("/k8s-cronjob/%s/%s/%s", ns, nm, cn))
		}
	}
	for _, pod := range podNames {
		add(fmt.Sprintf("/k8s/%s/%s", ns, pod))
		for _, cn := range containerNames {
			add(fmt.Sprintf("/k8s/%s/%s/%s", ns, pod, cn))
		}
	}
	// 同时兼容业务应用主动通过 Go/Pyroscope SDK 以短服务名上报
	add(nm)
	add(ns + "/" + nm)
	return out
}

var jvmSignatureFuncRe = regexp.MustCompile(`^(([0-9a-zA-Z_$]+\.)+[^.(]+)\(`)

// ParseProfileStackFrame 解析调用栈单帧的函数显示名与包级着色键 `colorBy`（修复 2 段式 JVM JFR 包名提取）
func ParseProfileStackFrame(rawFrame string) (funcName, colorBy string) {
	sf := strings.TrimSpace(rawFrame)
	if sf == "" {
		return "unknown", ""
	}
	parts := strings.Split(sf, " ")

	if len(parts) == 2 {
		fn := parts[0]
		if idx := strings.LastIndexByte(fn, '/'); idx > 0 {
			return fn, fn[:idx]
		}
		// 修复 2 段式 JVM JFR 栈帧（如 "com.example.order.OrderService.pay OrderService.java:42"）：提取包名作为 colorBy
		dotParts := strings.Split(fn, ".")
		if len(dotParts) >= 3 {
			return fn, strings.Join(dotParts[:len(dotParts)-2], ".")
		}
		if len(dotParts) == 2 {
			return fn, dotParts[0]
		}
		return fn, ""
	}

	// Python 3 段帧（file.py func line）
	if len(parts) == 3 && strings.HasSuffix(parts[0], ".py") {
		file := parts[0]
		cb := file
		if idx := strings.Index(file, "site-packages/"); idx != -1 {
			file = file[idx+len("site-packages/"):]
			cb = path.Dir(file)
		}
		return parts[1] + " @" + file, cb
	}

	// C++/Java 带签名多段帧
	if len(parts) >= 3 {
		if m := jvmSignatureFuncRe.FindStringSubmatch(parts[1]); len(m) >= 2 {
			full := m[1]
			dp := strings.Split(full, ".")
			cb := ""
			if len(dp) >= 3 {
				cb = strings.Join(dp[:len(dp)-2], ".")
			}
			return full, cb
		}
	}

	if idx := strings.LastIndexByte(sf, ' '); idx > 0 {
		fn := sf[:idx]
		if slash := strings.LastIndexByte(fn, '/'); slash > 0 {
			return fn, fn[:slash]
		}
		return fn, ""
	}
	return sf, ""
}

// InsertStack 将「叶子帧 -> 根帧」调用栈累加插入火焰图树
func (n *ApmProfileFrame) InsertStack(stack []string, baseVal, compVal int64, isDiff bool) {
	totalVal := baseVal + compVal
	if !isDiff {
		totalVal = baseVal
	}
	if totalVal <= 0 {
		return
	}

	cur := n
	last := len(stack) - 1
	for i := range stack {
		cur.Total += totalVal
		if isDiff {
			cur.Base += baseVal
			cur.Comp += compVal
		}
		frameStr := stack[last-i]
		cur = cur.insertChild(frameStr)
	}
	cur.Total += totalVal
	cur.Self += totalVal
	if isDiff {
		cur.Base += baseVal
		cur.Comp += compVal
	}
}

func (n *ApmProfileFrame) insertChild(rawFrame string) *ApmProfileFrame {
	name, colorBy := ParseProfileStackFrame(rawFrame)
	idx := sort.Search(len(n.Children), func(i int) bool {
		return n.Children[i].Name >= name
	})
	if idx >= len(n.Children) || n.Children[idx].Name != name {
		child := &ApmProfileFrame{Name: name, ColorBy: colorBy}
		n.Children = append(n.Children, nil)
		copy(n.Children[idx+1:], n.Children[idx:])
		n.Children[idx] = child
	}
	return n.Children[idx]
}

// ApmProfileQuery 应用剖析查询参数
type ApmProfileQuery struct {
	Target      ApmProfileTarget
	ProfileType string
	Instance    string
	From        time.Time
	To          time.Time
	ZoomFrom    time.Time
	ZoomTo      time.Time
	Diff        bool
}

// QueryApplicationProfiling 直查 ClickHouse 构建剖析类型列表、实例级采样时间线与单窗/Diff 火焰图
func QueryApplicationProfiling(ctx context.Context, ch *ResolvedApmClickHouse, q ApmProfileQuery) (*ApmApplicationProfileResponse, error) {
	out := &ApmApplicationProfileResponse{
		ClickHouseReady: ch != nil && ch.Conn != nil,
		Profiles:        []ApmProfileTypeOption{},
		Instances:       []string{},
		Diff:            q.Diff,
	}
	if ch == nil || ch.Conn == nil || !ch.HasProfiling {
		return out, nil
	}
	if len(q.Target.ServiceCandidates) == 0 {
		return out, nil
	}

	profilesTbl := ch.Table("profiling_profiles")
	samplesTbl := ch.Table("profiling_samples")
	stacksTbl := ch.Table("profiling_stacks")

	// 1. 发现该应用在时间窗内出现过的 Profile 类型（若 MV 无记录则回退直接扫 profiling_samples DISTINCT Type）
	discoveredTypes := make(map[string]bool)
	qTypes := fmt.Sprintf(`
SELECT DISTINCT ServiceName, Type
FROM %s
WHERE LastSeen >= @from AND (ServiceName IN (@services) OR startsWith(ServiceName, @k8sPrefix))`, profilesTbl)

	k8sPrefix := "___none___"
	if q.Target.Namespace != "" && q.Target.Namespace != "_" && q.Target.Name != "" {
		k8sPrefix = fmt.Sprintf("/k8s/%s/%s/", q.Target.Namespace, q.Target.Name)
	}

	matchedServicesSet := make(map[string]bool)
	for _, s := range q.Target.ServiceCandidates {
		matchedServicesSet[s] = true
	}

	tRows, err := ch.Conn.Query(ctx, qTypes,
		clickhouse.DateNamed("from", q.From.Add(-15*time.Minute), clickhouse.NanoSeconds),
		clickhouse.Named("services", q.Target.ServiceCandidates),
		clickhouse.Named("k8sPrefix", k8sPrefix),
	)
	if err == nil && tRows != nil {
		for tRows.Next() {
			var svcName, typ string
			if tRows.Scan(&svcName, &typ) == nil && typ != "" {
				matchedServicesSet[svcName] = true
				discoveredTypes[typ] = true
			}
		}
		_ = tRows.Close()
	}

	if len(discoveredTypes) == 0 {
		qFallbackTypes := fmt.Sprintf(`
SELECT DISTINCT ServiceName, Type
FROM %s
WHERE End > @from AND Start < @to AND (ServiceName IN (@services) OR startsWith(ServiceName, @k8sPrefix))`, samplesTbl)
		fRows, fErr := ch.Conn.Query(ctx, qFallbackTypes,
			clickhouse.DateNamed("from", q.From, clickhouse.NanoSeconds),
			clickhouse.DateNamed("to", q.To, clickhouse.NanoSeconds),
			clickhouse.Named("services", q.Target.ServiceCandidates),
			clickhouse.Named("k8sPrefix", k8sPrefix),
		)
		if fErr == nil && fRows != nil {
			for fRows.Next() {
				var svcName, typ string
				if fRows.Scan(&svcName, &typ) == nil && typ != "" {
					matchedServicesSet[svcName] = true
					discoveredTypes[typ] = true
				}
			}
			_ = fRows.Close()
		}
	}

	if len(discoveredTypes) == 0 {
		return out, nil
	}

	services := make([]string, 0, len(matchedServicesSet))
	for s := range matchedServicesSet {
		services = append(services, s)
	}
	sort.Strings(services)

	typeList := make([]string, 0, len(discoveredTypes))
	for typ := range discoveredTypes {
		typeList = append(typeList, typ)
	}
	sort.Slice(typeList, func(i, j int) bool {
		mi, mj := lookupProfileMeta(typeList[i]), lookupProfileMeta(typeList[j])
		if mi.Priority != mj.Priority {
			return mi.Priority < mj.Priority
		}
		return typeList[i] < typeList[j]
	})

	for _, typ := range typeList {
		meta := lookupProfileMeta(typ)
		out.Profiles = append(out.Profiles, ApmProfileTypeOption{
			Type:     typ,
			Name:     meta.Name,
			Category: meta.Category,
			Unit:     meta.Unit,
		})
	}

	selectedType := strings.TrimSpace(q.ProfileType)
	if selectedType == "" || !discoveredTypes[selectedType] {
		selectedType = out.Profiles[0].Type
	}
	out.ProfileType = selectedType
	selectedMeta := lookupProfileMeta(selectedType)

	// 2. 查询全窗口实例级采样时间线（qProfileTimeline）与可选实例列表
	stepSec := computeAdaptiveChartStepSec(q.From, q.To)
	qTimeline := fmt.Sprintf(`
SELECT
    toUnixTimestamp(toStartOfInterval(End, INTERVAL %d SECOND)) * 1000 AS bucket_ms,
    Labels['container.id'] AS cid,
    Labels['pod'] AS pod_lbl,
    Labels['host.name'] AS host_lbl,
    sum(Value) AS val,
    count(DISTINCT Start) AS prof_cnt
FROM %s
WHERE ServiceName IN (@services)
  AND Type = @type
  AND Start < @to AND End > @from
GROUP BY bucket_ms, cid, pod_lbl, host_lbl
ORDER BY bucket_ms ASC`, stepSec, samplesTbl)

	tlRows, tlErr := ch.Conn.Query(ctx, qTimeline,
		clickhouse.Named("services", services),
		clickhouse.Named("type", selectedType),
		clickhouse.DateNamed("from", q.From, clickhouse.NanoSeconds),
		clickhouse.DateNamed("to", q.To, clickhouse.NanoSeconds),
	)

	timestamps := buildAlignedChartGridMs(q.From, q.To, stepSec)
	bucketIndex := make(map[int64]int, len(timestamps))
	for i, ts := range timestamps {
		bucketIndex[ts] = i
	}
	seriesByInst := make(map[string][]float64)
	discoveredCidToInst := make(map[string][]string)
	instanceSet := make(map[string]bool)
	for inst := range q.Target.InstanceToContainers {
		if inst != "" {
			instanceSet[inst] = true
		}
	}

	if tlErr == nil && tlRows != nil {
		for tlRows.Next() {
			var (
				bucketMs uint64
				cid      string
				podLbl   string
				hostLbl  string
				val      int64
				profCnt  uint64
			)
			if tlRows.Scan(&bucketMs, &cid, &podLbl, &hostLbl, &val, &profCnt) != nil {
				continue
			}
			instName := resolveProfileSampleInstanceName(cid, podLbl, hostLbl, q.Target.ContainerToInstance)
			if instName != "" {
				instanceSet[instName] = true
				if cid != "" {
					discoveredCidToInst[instName] = appendUniqueStr(discoveredCidToInst[instName], cid)
				}
			} else {
				instName = "all"
			}
			arr, ok := seriesByInst[instName]
			if !ok {
				arr = make([]float64, len(timestamps))
				seriesByInst[instName] = arr
			}
			if idx, hasIdx := bucketIndex[int64(bucketMs)]; hasIdx {
				displayVal := float64(val)
				if selectedMeta.Aggregation == "avg" && profCnt > 1 {
					displayVal = displayVal / float64(profCnt)
				}
				// CPU / IO 纳秒换算为易读的核心数或毫秒速率
				if selectedMeta.Unit == "nanoseconds" {
					displayVal = displayVal / (float64(stepSec) * 1e9)
				}
				arr[idx] += sanitizeFloat(displayVal)
			}
		}
		_ = tlRows.Close()
	}

	for inst := range instanceSet {
		out.Instances = append(out.Instances, inst)
	}
	sort.Strings(out.Instances)

	if len(seriesByInst) > 0 && len(timestamps) > 0 {
		instKeys := make([]string, 0, len(seriesByInst))
		for k := range seriesByInst {
			instKeys = append(instKeys, k)
		}
		sort.Strings(instKeys)

		chartSeries := make([]CorootChartSeries, 0, len(instKeys))
		for _, k := range instKeys {
			vals := seriesByInst[k]
			nullable := make([]*float64, len(vals))
			for i, v := range vals {
				vv := v
				nullable[i] = &vv
			}
			chartSeries = append(chartSeries, CorootChartSeries{
				Name:  k,
				Title: k,
				Fill:  true,
				Data:  nullable,
			})
		}
		title := selectedMeta.Name
		if selectedMeta.Unit == "nanoseconds" {
			title += " (cores / I/O share)"
		}
		out.Timeline = &CorootChart{
			Title:        title,
			Stacked:      selectedMeta.Aggregation == "sum",
			TimestampsMs: timestamps,
			Series:       chartSeries,
		}
	}

	// 3. 解析实例过滤容器列表与聚焦/对比时间窗
	var filterContainers []string
	var filterPod string
	if inst := strings.TrimSpace(q.Instance); inst != "" {
		filterContainers = append(filterContainers, q.Target.InstanceToContainers[inst]...)
		filterContainers = append(filterContainers, discoveredCidToInst[inst]...)
		if len(filterContainers) == 0 {
			filterPod = inst
		}
	}
	if filterContainers == nil {
		filterContainers = []string{}
	}

	fgFrom := q.From
	fgTo := q.To
	if !q.ZoomFrom.IsZero() && !q.ZoomTo.IsZero() && q.ZoomTo.After(q.ZoomFrom) {
		fgFrom = q.ZoomFrom
		fgTo = q.ZoomTo
	}

	// 4. 构建火焰图（Diff 模式对比 [fgFrom - span, fgFrom] 与 [fgFrom, fgTo]；常规模式聚合 [fgFrom, fgTo]）
	if q.Diff {
		span := fgTo.Sub(fgFrom)
		if span <= 0 {
			span = 15 * time.Minute
		}
		baseStart := fgFrom.Add(-span)
		middle := fgFrom

		qDiff := fmt.Sprintf(`
WITH samples AS (
    SELECT
        StackHash AS hash,
        sumIf(Value, End <= @middle) AS base,
        sumIf(Value, Start >= @middle) AS comp
    FROM %s
    WHERE ServiceName IN (@services)
      AND Type = @type
      AND Start < @to AND End > @from
      AND (empty(@containers) OR has(@containers, Labels['container.id']))
      AND (@pod = '' OR Labels['pod'] = @pod OR Labels['host.name'] = @pod)
    GROUP BY StackHash
    HAVING base + comp > 0
    ORDER BY base + comp DESC
    LIMIT 5000
),
stacks AS (
    SELECT Hash AS hash, any(Stack) AS stack
    FROM %s
    WHERE ServiceName IN (@services)
      AND LastSeen > @stackFrom
      AND Hash GLOBAL IN (SELECT hash FROM samples)
    GROUP BY Hash
)
SELECT samples.base, samples.comp, stacks.stack
FROM stacks JOIN samples USING(hash)`, samplesTbl, stacksTbl)

		rows, dErr := ch.Conn.Query(ctx, qDiff,
			clickhouse.Named("services", services),
			clickhouse.Named("type", selectedType),
			clickhouse.DateNamed("from", baseStart, clickhouse.NanoSeconds),
			clickhouse.DateNamed("middle", middle, clickhouse.NanoSeconds),
			clickhouse.DateNamed("to", fgTo, clickhouse.NanoSeconds),
			clickhouse.DateNamed("stackFrom", baseStart.Add(-15*time.Minute), clickhouse.NanoSeconds),
			clickhouse.Named("containers", filterContainers),
			clickhouse.Named("pod", filterPod),
		)
		if dErr != nil {
			return out, dErr
		}
		defer rows.Close()

		root := &ApmProfileFrame{Name: "all"}
		for rows.Next() {
			var base, comp int64
			var stack []string
			if err := rows.Scan(&base, &comp, &stack); err != nil {
				continue
			}
			root.InsertStack(stack, base, comp, true)
		}
		if root.Total > 0 {
			out.Flamegraph = root
		}
		return out, nil
	}

	// 单窗口聚合（支持 sum 与 avg）
	var qSingle string
	if selectedMeta.Aggregation == "avg" {
		qSingle = fmt.Sprintf(`
WITH samples AS (
    SELECT
        StackHash AS hash,
        sum(Value) AS value
    FROM %s
    WHERE ServiceName IN (@services)
      AND Type = @type
      AND Start < @to AND End > @from
      AND (empty(@containers) OR has(@containers, Labels['container.id']))
      AND (@pod = '' OR Labels['pod'] = @pod OR Labels['host.name'] = @pod)
    GROUP BY StackHash
    HAVING value > 0
    ORDER BY value DESC
    LIMIT 5000
),
profiles AS (
    SELECT greatest(1.0, count(DISTINCT Start) / greatest(1, count(DISTINCT Labels['container.id'], Labels['pod']))) AS cnt
    FROM %s
    WHERE ServiceName IN (@services)
      AND Type = @type
      AND Start < @to AND End > @from
      AND (empty(@containers) OR has(@containers, Labels['container.id']))
      AND (@pod = '' OR Labels['pod'] = @pod OR Labels['host.name'] = @pod)
),
stacks AS (
    SELECT Hash AS hash, any(Stack) AS stack
    FROM %s
    WHERE ServiceName IN (@services)
      AND LastSeen > @stackFrom
      AND Hash GLOBAL IN (SELECT hash FROM samples)
    GROUP BY Hash
)
SELECT toInt64(samples.value / profiles.cnt), stacks.stack
FROM stacks JOIN samples USING(hash), profiles`, samplesTbl, samplesTbl, stacksTbl)
	} else {
		qSingle = fmt.Sprintf(`
WITH samples AS (
    SELECT
        StackHash AS hash,
        sum(Value) AS value
    FROM %s
    WHERE ServiceName IN (@services)
      AND Type = @type
      AND Start < @to AND End > @from
      AND (empty(@containers) OR has(@containers, Labels['container.id']))
      AND (@pod = '' OR Labels['pod'] = @pod OR Labels['host.name'] = @pod)
    GROUP BY StackHash
    HAVING value > 0
    ORDER BY value DESC
    LIMIT 5000
),
stacks AS (
    SELECT Hash AS hash, any(Stack) AS stack
    FROM %s
    WHERE ServiceName IN (@services)
      AND LastSeen > @stackFrom
      AND Hash GLOBAL IN (SELECT hash FROM samples)
    GROUP BY Hash
)
SELECT samples.value, stacks.stack
FROM stacks JOIN samples USING(hash)`, samplesTbl, stacksTbl)
	}

	rows, sErr := ch.Conn.Query(ctx, qSingle,
		clickhouse.Named("services", services),
		clickhouse.Named("type", selectedType),
		clickhouse.DateNamed("from", fgFrom, clickhouse.NanoSeconds),
		clickhouse.DateNamed("to", fgTo, clickhouse.NanoSeconds),
		clickhouse.DateNamed("stackFrom", fgFrom.Add(-15*time.Minute), clickhouse.NanoSeconds),
		clickhouse.Named("containers", filterContainers),
		clickhouse.Named("pod", filterPod),
	)
	if sErr != nil {
		return out, sErr
	}
	defer rows.Close()

	root := &ApmProfileFrame{Name: "all"}
	for rows.Next() {
		var val int64
		var stack []string
		if err := rows.Scan(&val, &stack); err != nil {
			continue
		}
		root.InsertStack(stack, val, 0, false)
	}
	if root.Total > 0 {
		out.Flamegraph = root
	}
	return out, nil
}

func resolveProfileSampleInstanceName(cid, podLbl, hostLbl string, cidToInst map[string]string) string {
	if cid != "" && cidToInst != nil {
		if mapped, ok := cidToInst[cid]; ok && mapped != "" {
			return mapped
		}
		// 兼容长短 container ID 前缀匹配（docker:// / containerd:// 已剥离后的 64 位 ID）
		trimmed := trimContainerIDPrefix(cid)
		if mapped, ok := cidToInst[trimmed]; ok && mapped != "" {
			return mapped
		}
		if len(trimmed) >= 12 {
			if mapped, ok := cidToInst[trimmed[:12]]; ok && mapped != "" {
				return mapped
			}
		}
	}
	if podLbl != "" {
		return podLbl
	}
	if hostLbl != "" {
		return hostLbl
	}
	if len(cid) > 12 {
		return cid[:12]
	}
	return cid
}

func trimContainerIDPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "://"); idx != -1 {
		s = s[idx+3:]
	}
	return strings.TrimPrefix(s, "/docker/")
}

func computeAdaptiveChartStepSec(from, to time.Time) int {
	span := to.Sub(from)
	switch {
	case span <= 20*time.Minute:
		return 15
	case span <= 2*time.Hour:
		return 60
	case span <= 6*time.Hour:
		return 180
	case span <= 24*time.Hour:
		return 900
	default:
		return 3600
	}
}

func buildAlignedChartGridMs(from, to time.Time, stepSec int) []int64 {
	if stepSec <= 0 {
		stepSec = 60
	}
	step := int64(stepSec)
	startUnix := (from.Unix() / step) * step
	endUnix := (to.Unix() / step) * step
	if endUnix < startUnix {
		endUnix = startUnix
	}
	count := int((endUnix-startUnix)/step) + 1
	if count > 400 {
		count = 400
	}
	out := make([]int64, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, (startUnix+int64(i)*step)*1000)
	}
	return out
}

// HasApplicationProfilingData 快速探测目标应用在给定时间窗内是否存在持续剖析数据（LIMIT 1 短路，供应用详情页签状态灯使用）
func HasApplicationProfilingData(ctx context.Context, ch *ResolvedApmClickHouse, target ApmProfileTarget, from, to time.Time) bool {
	if ch == nil || ch.Conn == nil || !ch.HasProfiling || len(target.ServiceCandidates) == 0 {
		return false
	}
	k8sPrefix := "___none___"
	if target.Namespace != "" && target.Namespace != "_" && target.Name != "" {
		k8sPrefix = fmt.Sprintf("/k8s/%s/%s/", target.Namespace, target.Name)
	}
	qProfiles := fmt.Sprintf(
		`SELECT 1 FROM %s WHERE LastSeen >= @from AND (ServiceName IN (@services) OR startsWith(ServiceName, @k8sPrefix)) LIMIT 1`,
		ch.Table("profiling_profiles"),
	)
	if rows, err := ch.Conn.Query(ctx, qProfiles,
		clickhouse.DateNamed("from", from.Add(-15*time.Minute), clickhouse.NanoSeconds),
		clickhouse.Named("services", target.ServiceCandidates),
		clickhouse.Named("k8sPrefix", k8sPrefix),
	); err == nil && rows != nil {
		found := rows.Next()
		_ = rows.Close()
		if found {
			return true
		}
	}

	qSamples := fmt.Sprintf(
		`SELECT 1 FROM %s WHERE End > @from AND Start < @to AND (ServiceName IN (@services) OR startsWith(ServiceName, @k8sPrefix)) LIMIT 1`,
		ch.Table("profiling_samples"),
	)
	if rows, err := ch.Conn.Query(ctx, qSamples,
		clickhouse.DateNamed("from", from, clickhouse.NanoSeconds),
		clickhouse.DateNamed("to", to, clickhouse.NanoSeconds),
		clickhouse.Named("services", target.ServiceCandidates),
		clickhouse.Named("k8sPrefix", k8sPrefix),
	); err == nil && rows != nil {
		found := rows.Next()
		_ = rows.Close()
		return found
	}
	return false
}
