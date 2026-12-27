package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const vmQueryTimeout = 15 * time.Second

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

var vmHTTPClient = &http.Client{Timeout: vmQueryTimeout}

// vmQueryURL 拼出指标后端的 instant query 地址（优先通过 MetricsBackendResolver 自动识别或显式覆盖）。
func vmQueryURL(promQL string) string {
	ctx, cancel := context.WithTimeout(context.Background(), vmQueryTimeout)
	defer cancel()
	if u, err := resolveMetricsQueryURL(ctx, promQL); err == nil {
		return u
	}
	return fmt.Sprintf("%s/select/%s/prometheus/api/v1/query?query=%s",
		strings.TrimSuffix(config.VMSelectEndpoint, "/"),
		config.VMSelectTenant,
		url.QueryEscape(promQL))
}

// 公共函数：执行 PromQL 查询并返回结果
func executePromQuery(promQL string) ([]struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}, error) {
	return executePromQueryForCluster("", promQL)
}

// executePromQueryForCluster 按指定集群解析指标后端并执行 PromQL 即时查询。
func executePromQueryForCluster(cluster, promQL string) ([]struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vmQueryTimeout)
	defer cancel()
	backend, err := GetMetricsBackendResolver().ResolveForCluster(ctx, K8s.Normalize(strings.TrimSpace(cluster)))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve metrics backend: %v", err)
	}
	queryURL := backend.QueryURL(promQL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, queryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create query request: %v", err)
	}
	resp, err := vmHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("query returned %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []interface{}     `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %v", err)
	}

	return result.Data.Result, nil
}

// hostIP 提取主机真实 IP：外部主机的 instance 是可读主机名（Grafana/告警展示用），
// 真实 IP 由抓取侧打到 host_ip 标签；集群内节点没有该标签，从 instance (IP:port) 截取。
func hostIP(metric map[string]string) string {
	if ip := metric["host_ip"]; ip != "" {
		return ip
	}
	return strings.Split(metric["instance"], ":")[0]
}

// 公共函数：解析查询结果并添加单位
func parseResults(results []struct {
	Metric map[string]string `json:"metric"`
	Value  []interface{}     `json:"value"`
}, metricType, unit string) []string {
	output := make([]string, 0, len(results))
	for _, res := range results {
		if len(res.Value) < 2 {
			fmt.Printf("Warning: No data for instance %s\n", res.Metric["instance"])
			continue
		}

		valueStr, ok := res.Value[1].(string)
		if !ok {
			fmt.Printf("Warning: Invalid data format for instance %s\n", res.Metric["instance"])
			continue
		}

		ip := hostIP(res.Metric)

		// 解析数值并格式化保留两位小数（过滤 NaN/Inf 脏样本）
		valueFloat, err := strconv.ParseFloat(valueStr, 64)
		if err != nil || math.IsNaN(valueFloat) || math.IsInf(valueFloat, 0) {
			fmt.Printf("Warning: Failed to parse float for instance %s\n", res.Metric["instance"])
			continue
		}
		valueStr = fmt.Sprintf("%.2f", valueFloat) // 统一保留两位小数

		output = append(output, fmt.Sprintf(
			"IP: %s, %s: %s %s",
			ip,
			metricType,
			valueStr,
			unit,
		))
	}
	return output
}

// GetMemoryTop5 获取默认集群内存 Top5 节点。
func GetMemoryTop5() ([]string, error) {
	return GetMemoryTop5ForCluster("")
}

// GetMemoryTop5ForCluster 按指定集群获取内存 Top5 节点。
func GetMemoryTop5ForCluster(cluster string) ([]string, error) {
	promQL := `topk(5, (1 - (node_memory_MemAvailable_bytes{job="node-exporter"} / node_memory_MemTotal_bytes{job="node-exporter"})) * 100)`
	results, err := executePromQueryForCluster(cluster, promQL)
	if err != nil {
		return nil, fmt.Errorf("memory query failed: %v", err)
	}

	return parseResults(results, "Memory Usage", "%"), nil
}

// GetCPUTop5 获取默认集群 CPU Top5 节点。
// by(instance, host_ip)：保留抓取侧打的 host_ip 标签，供 hostIP() 提取真实 IP；
// host_ip 与 instance 一一对应，不改变分组语义
func GetCPUTop5() ([]string, error) {
	return GetCPUTop5ForCluster("")
}

// GetCPUTop5ForCluster 按指定集群获取 CPU Top5 节点。
func GetCPUTop5ForCluster(cluster string) ([]string, error) {
	promQL := `topk(5, 100 * (1 - avg by(instance, host_ip)(rate(node_cpu_seconds_total{mode="idle"}[5m]))))`
	results, err := executePromQueryForCluster(cluster, promQL)
	if err != nil {
		return nil, fmt.Errorf("CPU query failed: %v", err)
	}

	return parseResults(results, "CPU Usage", "%"), nil
}

const bytesPerGiB = 1024 * 1024 * 1024

// diskUsagePromQL 单次 instant query 拉取全集群/外部主机的真实文件系统容量与可用容量指标，
// 仅使用标准标签正则以同时兼容原生 Prometheus 与 VictoriaMetrics。
const diskUsagePromQL = `{__name__=~"node_filesystem_size_bytes|node_filesystem_avail_bytes",fstype!~"tmpfs|devtmpfs|ramfs|overlay|squashfs|nsfs|proc|sysfs|cgroup|cgroup2|autofs|mqueue|hugetlbfs|debugfs|tracefs|securityfs|pstore|efivarfs|bpf|configfs|fusectl|rpc_pipefs|iso9660|udf|shm|fuse\\.lxcfs|fuse\\.gvfsd-fuse",mountpoint!~"/(dev|proc|sys|run|var/lib/docker|var/lib/kubelet|var/lib/containerd|var/lib/rancher)(/.*)?|/etc/(hosts|hostname|resolv\\.conf)"}`

var excludedDiskFstypes = map[string]bool{
	"tmpfs":           true,
	"devtmpfs":        true,
	"ramfs":           true,
	"overlay":         true,
	"squashfs":        true,
	"nsfs":            true,
	"proc":            true,
	"sysfs":           true,
	"cgroup":          true,
	"cgroup2":         true,
	"autofs":          true,
	"mqueue":          true,
	"hugetlbfs":       true,
	"debugfs":         true,
	"tracefs":         true,
	"securityfs":      true,
	"pstore":          true,
	"efivarfs":        true,
	"bpf":             true,
	"configfs":        true,
	"fusectl":         true,
	"rpc_pipefs":      true,
	"iso9660":         true,
	"udf":             true,
	"shm":             true,
	"fuse.lxcfs":      true,
	"fuse.gvfsd-fuse": true,
}

var excludedDiskMountPrefixes = []string{
	"/dev",
	"/proc",
	"/sys",
	"/run",
	"/var/lib/docker",
	"/var/lib/kubelet",
	"/var/lib/containerd",
	"/var/lib/rancher",
}

// DiskPartitionUsage 单个磁盘分区的使用量明细
type DiskPartitionUsage struct {
	Mountpoint   string  `json:"mountpoint"`
	Device       string  `json:"device"`
	Fstype       string  `json:"fstype"`
	TotalBytes   int64   `json:"totalBytes"`
	UsedBytes    int64   `json:"usedBytes"`
	AvailBytes   int64   `json:"availBytes"`
	TotalGB      float64 `json:"totalGB"`
	UsedGB       float64 `json:"usedGB"`
	AvailGB      float64 `json:"availGB"`
	UsagePercent float64 `json:"usagePercent"`
}

// HostDiskUsage 单台主机的磁盘分区使用量汇总
type HostDiskUsage struct {
	IP              string               `json:"ip"`
	Instance        string               `json:"instance"`
	MaxUsagePercent float64              `json:"maxUsagePercent"`
	Partitions      []DiskPartitionUsage `json:"partitions"`
}

// DiskUsageResponse 全部或指定主机的磁盘分区使用量响应
type DiskUsageResponse struct {
	TotalHosts      int             `json:"totalHosts"`
	TotalPartitions int             `json:"totalPartitions"`
	Hosts           []HostDiskUsage `json:"hosts"`
}

func isExcludedDiskMount(fstype, mountpoint string) bool {
	mp := strings.TrimSpace(mountpoint)
	if mp == "" {
		return true
	}
	fs := strings.ToLower(strings.TrimSpace(fstype))
	if fs != "" && excludedDiskFstypes[fs] {
		return true
	}
	for _, prefix := range excludedDiskMountPrefixes {
		if mp == prefix || strings.HasPrefix(mp, prefix+"/") {
			return true
		}
	}
	switch mp {
	case "/etc/hosts", "/etc/hostname", "/etc/resolv.conf":
		return true
	}
	return false
}

func roundTwoDecimals(v float64) float64 {
	return math.Round(v*100) / 100
}

// GetDiskUsage 查询默认集群全部或指定 IP 主机的真实磁盘分区使用量。
func GetDiskUsage(ipFilter string) (*DiskUsageResponse, error) {
	return GetDiskUsageForCluster("", ipFilter)
}

// GetDiskUsageForCluster 按指定集群查询全部或指定 IP 主机的真实磁盘分区使用量（按主机分组，组内按使用率降序）。
func GetDiskUsageForCluster(cluster, ipFilter string) (*DiskUsageResponse, error) {
	results, err := executePromQueryForCluster(cluster, diskUsagePromQL)
	if err != nil {
		return nil, fmt.Errorf("disk usage query failed: %v", err)
	}

	ipFilter = strings.TrimSpace(ipFilter)

	type partitionKey struct {
		ip         string
		mountpoint string
	}
	type partitionAcc struct {
		instance string
		device   string
		fstype   string
		size     float64
		hasSize  bool
		avail    float64
		hasAvail bool
	}

	accs := make(map[partitionKey]*partitionAcc)
	for _, res := range results {
		if len(res.Value) < 2 {
			continue
		}
		valueStr, ok := res.Value[1].(string)
		if !ok {
			continue
		}
		val, err := strconv.ParseFloat(valueStr, 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}

		mountpoint := strings.TrimSpace(res.Metric["mountpoint"])
		fstype := strings.TrimSpace(res.Metric["fstype"])
		if isExcludedDiskMount(fstype, mountpoint) {
			continue
		}

		ip := hostIP(res.Metric)
		if ip == "" {
			continue
		}
		if ipFilter != "" && ip != ipFilter {
			continue
		}

		metricName := res.Metric["__name__"]
		if metricName != "node_filesystem_size_bytes" && metricName != "node_filesystem_avail_bytes" {
			continue
		}

		key := partitionKey{ip: ip, mountpoint: mountpoint}
		acc := accs[key]
		if acc == nil {
			acc = &partitionAcc{}
			accs[key] = acc
		}

		if inst := strings.TrimSpace(res.Metric["instance"]); inst != "" && acc.instance == "" {
			acc.instance = inst
		}
		if dev := strings.TrimSpace(res.Metric["device"]); dev != "" && (acc.device == "" || acc.device == "rootfs") {
			acc.device = dev
		}
		if fstype != "" && (acc.fstype == "" || acc.fstype == "rootfs") {
			acc.fstype = fstype
		}

		switch metricName {
		case "node_filesystem_size_bytes":
			if !acc.hasSize || val > acc.size {
				acc.size = val
				acc.hasSize = true
				if dev := strings.TrimSpace(res.Metric["device"]); dev != "" && (dev != "rootfs" || acc.device == "") {
					acc.device = dev
				}
				if fstype != "" && (fstype != "rootfs" || acc.fstype == "") {
					acc.fstype = fstype
				}
				if inst := strings.TrimSpace(res.Metric["instance"]); inst != "" {
					acc.instance = inst
				}
			}
		case "node_filesystem_avail_bytes":
			if !acc.hasAvail || val > acc.avail {
				acc.avail = val
				acc.hasAvail = true
			}
		}
	}

	byHost := make(map[string]*HostDiskUsage)
	for key, acc := range accs {
		if !acc.hasSize || !acc.hasAvail || acc.size <= 0 {
			continue
		}
		totalBytes := int64(math.Round(acc.size))
		if totalBytes <= 0 {
			continue
		}
		availBytes := int64(math.Round(acc.avail))
		if availBytes < 0 {
			availBytes = 0
		}
		if availBytes > totalBytes {
			availBytes = totalBytes
		}
		usedBytes := totalBytes - availBytes

		part := DiskPartitionUsage{
			Mountpoint:   key.mountpoint,
			Device:       acc.device,
			Fstype:       acc.fstype,
			TotalBytes:   totalBytes,
			UsedBytes:    usedBytes,
			AvailBytes:   availBytes,
			TotalGB:      roundTwoDecimals(float64(totalBytes) / bytesPerGiB),
			UsedGB:       roundTwoDecimals(float64(usedBytes) / bytesPerGiB),
			AvailGB:      roundTwoDecimals(float64(availBytes) / bytesPerGiB),
			UsagePercent: roundTwoDecimals(float64(usedBytes) / float64(totalBytes) * 100),
		}

		host := byHost[key.ip]
		if host == nil {
			host = &HostDiskUsage{
				IP:         key.ip,
				Instance:   acc.instance,
				Partitions: make([]DiskPartitionUsage, 0, 4),
			}
			byHost[key.ip] = host
		} else if host.Instance == "" && acc.instance != "" {
			host.Instance = acc.instance
		}
		host.Partitions = append(host.Partitions, part)
	}

	hosts := make([]HostDiskUsage, 0, len(byHost))
	totalPartitions := 0
	for _, host := range byHost {
		if len(host.Partitions) == 0 {
			continue
		}
		sort.Slice(host.Partitions, func(i, j int) bool {
			if host.Partitions[i].UsagePercent != host.Partitions[j].UsagePercent {
				return host.Partitions[i].UsagePercent > host.Partitions[j].UsagePercent
			}
			return host.Partitions[i].Mountpoint < host.Partitions[j].Mountpoint
		})
		host.MaxUsagePercent = host.Partitions[0].UsagePercent
		totalPartitions += len(host.Partitions)
		hosts = append(hosts, *host)
	}

	sort.Slice(hosts, func(i, j int) bool {
		if hosts[i].IP != hosts[j].IP {
			return hosts[i].IP < hosts[j].IP
		}
		return hosts[i].Instance < hosts[j].Instance
	})

	return &DiskUsageResponse{
		TotalHosts:      len(hosts),
		TotalPartitions: totalPartitions,
		Hosts:           hosts,
	}, nil
}

// ===== 节点资源区间趋势（query_range，resultType=matrix）=====

// node range 查询参数边界
const (
	nodeRangeDefaultMinutes = 60
	nodeRangeMaxMinutes     = 720
	nodeRangeDefaultStep    = 60
	nodeRangeMinStep        = 15
	nodeRangeMaxStep        = 300
)

// nodeRangeQueries 四条聚合 PromQL（node-exporter 指标，输出 0-100 百分比）
var nodeRangeQueries = map[string]string{
	"cpuAvg": `avg(1 - avg by (instance) (rate(node_cpu_seconds_total{mode="idle"}[2m]))) * 100`,
	"cpuMax": `max(1 - avg by (instance) (rate(node_cpu_seconds_total{mode="idle"}[2m]))) * 100`,
	"memAvg": `avg(1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes) * 100`,
	"memMax": `max(1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes) * 100`,
}

// NodeRangePoint 节点资源趋势点，数值为 0-100 百分比；缺失字段为 nil（JSON 省略）
type NodeRangePoint struct {
	T      int64    `json:"t"`
	CPUAvg *float64 `json:"cpuAvg,omitempty"`
	CPUMax *float64 `json:"cpuMax,omitempty"`
	MemAvg *float64 `json:"memAvg,omitempty"`
	MemMax *float64 `json:"memMax,omitempty"`
}

// vmQueryRangeURL 拼出指标后端的 range query 地址（优先通过 MetricsBackendResolver 自动识别或显式覆盖）
func vmQueryRangeURL(promQL string, start, end time.Time, step int) string {
	ctx, cancel := context.WithTimeout(context.Background(), vmQueryTimeout)
	defer cancel()
	if u, err := resolveMetricsQueryRangeURL(ctx, promQL, start, end, step); err == nil {
		return u
	}
	return fmt.Sprintf("%s/select/%s/prometheus/api/v1/query_range?query=%s&start=%d&end=%d&step=%d",
		strings.TrimSuffix(config.VMSelectEndpoint, "/"),
		config.VMSelectTenant,
		url.QueryEscape(promQL),
		start.Unix(), end.Unix(), step)
}

// executePromRangeQuery 执行 range query，把 matrix 结果拍平成 时间戳(秒)->数值 的 map。
// 聚合类 PromQL 只返回一条序列；query_range 的 values 形如 [[ts, "val"],...]。
func executePromRangeQuery(promQL string, start, end time.Time, step int) (map[int64]float64, error) {
	return executePromRangeQueryForCluster("", promQL, start, end, step)
}

// executePromRangeQueryForCluster 按指定集群解析指标后端并执行 PromQL range query。
func executePromRangeQueryForCluster(cluster, promQL string, start, end time.Time, step int) (map[int64]float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vmQueryTimeout)
	defer cancel()
	backend, err := GetMetricsBackendResolver().ResolveForCluster(ctx, K8s.Normalize(strings.TrimSpace(cluster)))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve metrics backend: %v", err)
	}
	queryURL := backend.QueryRangeURL(promQL, start, end, step)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, queryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create range query request: %v", err)
	}
	resp, err := vmHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute range query: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("range query returned %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Data struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][]interface{}   `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode range response: %v", err)
	}

	series := make(map[int64]float64)
	for _, res := range result.Data.Result {
		for _, pair := range res.Values {
			if len(pair) < 2 {
				continue
			}
			tsFloat, ok := pair[0].(float64)
			if !ok {
				continue
			}
			valueStr, ok := pair[1].(string)
			if !ok {
				continue
			}
			value, err := strconv.ParseFloat(valueStr, 64)
			if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				continue
			}
			series[int64(tsFloat)] = value
		}
	}
	return series, nil
}

// normalizeNodeRangeParams 兜底/截断 minutes 与 step：
// minutes 默认 60、上限 720；step 默认 60、下限 15、上限 300。
func normalizeNodeRangeParams(minutes, step int) (int, int) {
	if minutes <= 0 {
		minutes = nodeRangeDefaultMinutes
	}
	if minutes > nodeRangeMaxMinutes {
		minutes = nodeRangeMaxMinutes
	}
	if step <= 0 {
		step = nodeRangeDefaultStep
	}
	if step < nodeRangeMinStep {
		step = nodeRangeMinStep
	}
	if step > nodeRangeMaxStep {
		step = nodeRangeMaxStep
	}
	return minutes, step
}

// mergeNodeRangePoints 以 cpuAvg 的时间轴为准把四条序列合并成 points（按时间升序），
// 其余序列在该时间戳缺失时对应字段留 nil（JSON 输出省略该字段）。
func mergeNodeRangePoints(cpuAvg, cpuMax, memAvg, memMax map[int64]float64) []NodeRangePoint {
	timestamps := make([]int64, 0, len(cpuAvg))
	for t := range cpuAvg {
		timestamps = append(timestamps, t)
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })

	points := make([]NodeRangePoint, 0, len(timestamps))
	for _, t := range timestamps {
		v := cpuAvg[t]
		point := NodeRangePoint{T: t, CPUAvg: &v}
		if v, ok := cpuMax[t]; ok {
			point.CPUMax = &v
		}
		if v, ok := memAvg[t]; ok {
			point.MemAvg = &v
		}
		if v, ok := memMax[t]; ok {
			point.MemMax = &v
		}
		points = append(points, point)
	}
	return points
}

// GetNodeRangeMetrics 查询默认集群节点 CPU/内存使用率区间趋势。
func GetNodeRangeMetrics(minutes, step int) ([]NodeRangePoint, error) {
	return GetNodeRangeMetricsForCluster("", minutes, step)
}

// GetNodeRangeMetricsForCluster 查询指定集群节点 CPU/内存使用率区间趋势：四条 range query 并发发出，
// 任一查询失败或结果为空都返回明确错误（前端有降级态）；成功时按 cpuAvg 时间轴 merge。
func GetNodeRangeMetricsForCluster(cluster string, minutes, step int) ([]NodeRangePoint, error) {
	return getNodeRangeMetricsCached(cluster, minutes, step)
}

func queryNodeRangeMetricsForClusterUncached(cluster string, minutes, step int, end time.Time) ([]NodeRangePoint, error) {
	minutes, step = normalizeNodeRangeParams(minutes, step)
	start := end.Add(-time.Duration(minutes) * time.Minute)

	type queryResult struct {
		name   string
		series map[int64]float64
		err    error
	}
	resultCh := make(chan queryResult, len(nodeRangeQueries))
	for name, promQL := range nodeRangeQueries {
		go func(name, promQL string) {
			series, err := executePromRangeQueryForCluster(cluster, promQL, start, end, step)
			resultCh <- queryResult{name: name, series: series, err: err}
		}(name, promQL)
	}

	seriesByName := make(map[string]map[int64]float64, len(nodeRangeQueries))
	for range nodeRangeQueries {
		res := <-resultCh
		if res.err != nil {
			return nil, fmt.Errorf("%s range query failed: %v", res.name, res.err)
		}
		if len(res.series) == 0 {
			return nil, fmt.Errorf("%s range query 结果为空", res.name)
		}
		seriesByName[res.name] = res.series
	}

	return mergeNodeRangePoints(seriesByName["cpuAvg"], seriesByName["cpuMax"],
		seriesByName["memAvg"], seriesByName["memMax"]), nil
}

// NodeUsage 单节点当前资源水位（node-exporter 口径，0-100 百分比）。
// IP 取自 instance 标签去掉端口，调用方按节点 InternalIP 关联到 K8s 节点。
type NodeUsage struct {
	IP         string  `json:"ip"`
	CPUPercent float64 `json:"cpuPercent"`
	MemPercent float64 `json:"memPercent"`
}

// nodeUsageQueries 与 nodeRangeQueries 同源，只是不聚合、按 instance 展开，
// 保证总览页的仪表盘、趋势图与节点行三处口径完全一致
var nodeUsageQueries = map[string]string{
	"cpu": `100 * (1 - avg by (instance, host_ip) (rate(node_cpu_seconds_total{mode="idle"}[2m])))`,
	"mem": `100 * (1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes)`,
}

// GetNodeUsage 查询默认集群各节点当前 CPU / 内存水位。
func GetNodeUsage() ([]NodeUsage, error) {
	return GetNodeUsageForCluster("")
}

// GetNodeUsageForCluster 按指定集群查询各节点当前 CPU / 内存水位。
func GetNodeUsageForCluster(cluster string) ([]NodeUsage, error) {
	return getNodeUsageCached(cluster)
}

func queryNodeUsageForClusterUncached(cluster string) ([]NodeUsage, error) {
	byIP := map[string]*NodeUsage{}

	for _, key := range []string{"cpu", "mem"} {
		results, err := executePromQueryForCluster(cluster, nodeUsageQueries[key])
		if err != nil {
			return nil, fmt.Errorf("查询节点%s水位失败: %v", key, err)
		}
		for _, r := range results {
			ip := hostIP(r.Metric)
			if ip == "" || len(r.Value) < 2 {
				continue
			}
			raw, ok := r.Value[1].(string)
			if !ok {
				continue
			}
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			u := byIP[ip]
			if u == nil {
				u = &NodeUsage{IP: ip}
				byIP[ip] = u
			}
			if key == "cpu" {
				u.CPUPercent = v
			} else {
				u.MemPercent = v
			}
		}
	}

	out := make([]NodeUsage, 0, len(byIP))
	for _, u := range byIP {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, nil
}

// ===== 工作负载 / Pod 资源区间趋势（query_range）=====

// WorkloadRangePoint 工作负载资源趋势采样点
type WorkloadRangePoint struct {
	T              int64    `json:"t"`
	CPUCores       *float64 `json:"cpuCores,omitempty"`
	MemBytes       *float64 `json:"memBytes,omitempty"`
	NetRxBps       *float64 `json:"netRxBps,omitempty"`
	NetTxBps       *float64 `json:"netTxBps,omitempty"`
	CPUThrottlePct *float64 `json:"cpuThrottlePct,omitempty"`
}

// BuildWorkloadPodRegex 根据工作负载类型与名称构造 Pod 名称匹配正则
func BuildWorkloadPodRegex(kind, name string) string {
	esc := regexp.QuoteMeta(strings.TrimSpace(name))
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "pod":
		return "^" + esc + "$"
	case "deployment":
		return "^" + esc + "-[a-z0-9]+-[a-z0-9]+$"
	case "statefulset":
		return "^" + esc + "-[0-9]+$"
	case "daemonset":
		return "^" + esc + "-[a-z0-9]+$"
	default:
		return "^" + esc + ".*$"
	}
}

// GetWorkloadRangeMetrics 查询默认集群工作负载/Pod 的资源与限流率区间趋势。
func GetWorkloadRangeMetrics(namespace, kind, name string, minutes, step int) ([]WorkloadRangePoint, error) {
	return GetWorkloadRangeMetricsForCluster("", namespace, kind, name, minutes, step)
}

// GetWorkloadRangeMetricsForCluster 按指定集群查询工作负载/Pod 的 CPU 核数、内存 WorkingSet、网络吞吐率与 CFS 限流率区间趋势。
func GetWorkloadRangeMetricsForCluster(cluster, namespace, kind, name string, minutes, step int) ([]WorkloadRangePoint, error) {
	minutes, step = normalizeNodeRangeParams(minutes, step)
	end := time.Now()
	start := end.Add(-time.Duration(minutes) * time.Minute)
	podRegex := BuildWorkloadPodRegex(kind, name)

	queries := map[string]string{
		"cpuCores":       fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{namespace=%q,pod=~%q,container!="",container!="POD"}[2m]))`, namespace, podRegex),
		"memBytes":       fmt.Sprintf(`sum(container_memory_working_set_bytes{namespace=%q,pod=~%q,container!="",container!="POD"})`, namespace, podRegex),
		"netRxBps":       fmt.Sprintf(`sum(rate(container_network_receive_bytes_total{namespace=%q,pod=~%q}[2m]))`, namespace, podRegex),
		"netTxBps":       fmt.Sprintf(`sum(rate(container_network_transmit_bytes_total{namespace=%q,pod=~%q}[2m]))`, namespace, podRegex),
		"cpuThrottlePct": fmt.Sprintf(`100 * sum(rate(container_cpu_cfs_throttled_periods_total{namespace=%q,pod=~%q,container!="",container!="POD"}[2m])) / clamp_min(sum(rate(container_cpu_cfs_periods_total{namespace=%q,pod=~%q,container!="",container!="POD"}[2m])), 0.001)`, namespace, podRegex, namespace, podRegex),
	}

	type queryResult struct {
		name   string
		series map[int64]float64
		err    error
	}
	resultCh := make(chan queryResult, len(queries))
	for qName, promQL := range queries {
		go func(qName, promQL string) {
			series, err := executePromRangeQueryForCluster(cluster, promQL, start, end, step)
			resultCh <- queryResult{name: qName, series: series, err: err}
		}(qName, promQL)
	}

	seriesByName := make(map[string]map[int64]float64, len(queries))
	var firstErr error
	errCount := 0
	tsSet := make(map[int64]struct{})
	for range queries {
		res := <-resultCh
		if res.err != nil {
			errCount++
			if firstErr == nil {
				firstErr = fmt.Errorf("%s range query failed: %w", res.name, res.err)
			}
			continue
		}
		seriesByName[res.name] = res.series
		for t := range res.series {
			tsSet[t] = struct{}{}
		}
	}
	if errCount == len(queries) && firstErr != nil {
		return nil, firstErr
	}

	timestamps := make([]int64, 0, len(tsSet))
	for t := range tsSet {
		timestamps = append(timestamps, t)
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })

	points := make([]WorkloadRangePoint, 0, len(timestamps))
	for _, t := range timestamps {
		pt := WorkloadRangePoint{T: t}
		if v, ok := seriesByName["cpuCores"][t]; ok {
			val := v
			pt.CPUCores = &val
		}
		if v, ok := seriesByName["memBytes"][t]; ok {
			val := v
			pt.MemBytes = &val
		}
		if v, ok := seriesByName["netRxBps"][t]; ok {
			val := v
			pt.NetRxBps = &val
		}
		if v, ok := seriesByName["netTxBps"][t]; ok {
			val := v
			pt.NetTxBps = &val
		}
		if v, ok := seriesByName["cpuThrottlePct"][t]; ok {
			val := v
			pt.CPUThrottlePct = &val
		}
		points = append(points, pt)
	}
	return points, nil
}
