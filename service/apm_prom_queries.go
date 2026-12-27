package service

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// apmPromBatchConcurrency 限制单次快照并发下发至 vmselect/Prometheus 的并发上限
	apmPromBatchConcurrency = 8
	apmDiscoveryMetricRegex = `{__name__=~"container_.*|node_.*|ip_to_fqdn"}`
)

type apmRawPromBatches struct {
	ready           bool
	backendLabel    string
	errMsg          string
	nodeAgentInfo   []PromVectorSample
	nodeInfo        []PromVectorSample
	nodeNetIP       []PromVectorSample
	nodeCPUPct      []PromVectorSample
	nodeMemTotal    []PromVectorSample
	nodeMemAvail    []PromVectorSample
	ipToFQDN        []PromVectorSample
	containerInfo   []PromVectorSample
	containerAppTyp []PromVectorSample
	cpuUsage        []PromVectorSample
	cadvisorCPU     []PromVectorSample
	cpuLimit        []PromVectorSample
	cpuThrottled    []PromVectorSample
	memRSS          []PromVectorSample
	cadvisorMem     []PromVectorSample
	memLimit        []PromVectorSample
	oomKills        []PromVectorSample
	restarts        []PromVectorSample
	diskUsed        []PromVectorSample
	diskSize        []PromVectorSample
	ioPressure      []PromVectorSample
	logErrors       []PromVectorSample
	jvmInfo         []PromVectorSample
	jvmHeapUsed     []PromVectorSample
	jvmHeapMax      []PromVectorSample
	jvmGCTime       []PromVectorSample
	goAllocBytes    []PromVectorSample
	dotnetInfo      []PromVectorSample
	tcpListens      []PromVectorSample
	tcpSuccess      []PromVectorSample
	tcpFailed       []PromVectorSample
	tcpActive       []PromVectorSample
	tcpTxBytes      []PromVectorSample
	tcpRxBytes      []PromVectorSample
	tcpRetrans      []PromVectorSample
	netLatency      []PromVectorSample
	dnsReqs         []PromVectorSample
	dnsP95          []PromVectorSample
	l7OutboundReq   []PromVectorSample
	l7OutboundSum   []PromVectorSample
	l7OutboundP95   []PromVectorSample
	l7InboundReq    []PromVectorSample
	l7InboundP95    []PromVectorSample
}

type l7ProtoMetric struct {
	proto  string
	metric string
}

func hasDiscoveredMetric(present map[string]struct{}, name string) bool {
	if present == nil {
		return true
	}
	_, ok := present[name]
	return ok
}

func buildSplitL7PromQLs(items []l7ProtoMetric, present map[string]struct{}, soloProtos map[string]bool, formatFn func(l7ProtoMetric) string) []string {
	var solo, rest []string
	for _, it := range items {
		if !hasDiscoveredMetric(present, it.metric) {
			continue
		}
		expr := formatFn(it)
		if present != nil && soloProtos[it.proto] {
			solo = append(solo, expr)
		} else {
			rest = append(rest, expr)
		}
	}
	out := make([]string, 0, len(solo)+1)
	out = append(out, solo...)
	if len(rest) > 0 {
		out = append(out, strings.Join(rest, " or "))
	}
	return out
}

func buildL7OutboundReqPromQLs(r string, present map[string]struct{}) []string {
	items := []l7ProtoMetric{
		{"http", "container_http_requests_total"},
		{"postgres", "container_postgres_queries_total"},
		{"mysql", "container_mysql_queries_total"},
		{"redis", "container_redis_queries_total"},
		{"mongo", "container_mongo_queries_total"},
		{"memcached", "container_memcached_queries_total"},
		{"kafka", "container_kafka_requests_total"},
		{"cassandra", "container_cassandra_queries_total"},
		{"clickhouse", "container_clickhouse_queries_total"},
		{"zookeeper", "container_zookeeper_requests_total"},
		{"foundationdb", "container_foundationdb_requests_total"},
		{"rabbitmq", "container_rabbitmq_messages_total"},
		{"nats", "container_nats_messages_total"},
	}
	return buildSplitL7PromQLs(items, present, map[string]bool{"http": true}, func(it l7ProtoMetric) string {
		return fmt.Sprintf(
			`label_replace(sum by (app_id, container_id, machine_id, destination, actual_destination, status) (rate(%s[%s])), "proto", "%s", "", "")`,
			it.metric, r, it.proto,
		)
	})
}

func buildL7OutboundLatencySumPromQLs(r string, present map[string]struct{}) []string {
	items := []l7ProtoMetric{
		{"http", "container_http_requests_duration_seconds_total_sum"},
		{"postgres", "container_postgres_queries_duration_seconds_total_sum"},
		{"mysql", "container_mysql_queries_duration_seconds_total_sum"},
		{"redis", "container_redis_queries_duration_seconds_total_sum"},
		{"mongo", "container_mongo_queries_duration_seconds_total_sum"},
		{"memcached", "container_memcached_queries_duration_seconds_total_sum"},
		{"kafka", "container_kafka_requests_duration_seconds_total_sum"},
		{"cassandra", "container_cassandra_queries_duration_seconds_total_sum"},
		{"clickhouse", "container_clickhouse_queries_duration_seconds_total_sum"},
		{"zookeeper", "container_zookeeper_requests_duration_seconds_total_sum"},
		{"foundationdb", "container_foundationdb_requests_duration_seconds_total_sum"},
	}
	return buildSplitL7PromQLs(items, present, map[string]bool{"http": true}, func(it l7ProtoMetric) string {
		return fmt.Sprintf(
			`label_replace(sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(%s[%s])), "proto", "%s", "", "")`,
			it.metric, r, it.proto,
		)
	})
}

func buildL7OutboundP95PromQLs(r string, present map[string]struct{}) []string {
	nonHTTP := []l7ProtoMetric{
		{"postgres", "container_postgres_queries_duration_seconds_total_bucket"},
		{"mysql", "container_mysql_queries_duration_seconds_total_bucket"},
		{"redis", "container_redis_queries_duration_seconds_total_bucket"},
		{"mongo", "container_mongo_queries_duration_seconds_total_bucket"},
		{"kafka", "container_kafka_requests_duration_seconds_total_bucket"},
		{"clickhouse", "container_clickhouse_queries_duration_seconds_total_bucket"},
	}
	formatBucket := func(it l7ProtoMetric) string {
		return fmt.Sprintf(
			`label_replace(histogram_quantile(0.95, sum by (app_id, container_id, machine_id, destination, actual_destination, le) (rate(%s[%s]))), "proto", "%s", "", "")`,
			it.metric, r, it.proto,
		)
	}
	if present == nil {
		all := append([]l7ProtoMetric{{"http", "container_http_requests_duration_seconds_total_bucket"}}, nonHTTP...)
		return buildSplitL7PromQLs(all, nil, nil, formatBucket)
	}

	var out []string
	if hasDiscoveredMetric(present, "container_http_requests_duration_seconds_total_bucket") {
		// K8s 工作负载按 app_id 聚合收敛副本维度；非 K8s 负载（宿主机/独立容器）保留 container_id+machine_id 精确归属
		out = append(out,
			fmt.Sprintf(`label_replace(histogram_quantile(0.95, sum by (app_id, destination, actual_destination, le) (rate(container_http_requests_duration_seconds_total_bucket{app_id=~"/k8s(-cronjob)?/.*"}[%s]))), "proto", "http", "", "")`, r),
			fmt.Sprintf(`label_replace(histogram_quantile(0.95, sum by (container_id, machine_id, destination, actual_destination, le) (rate(container_http_requests_duration_seconds_total_bucket{app_id!~"/k8s(-cronjob)?/.*"}[%s]))), "proto", "http", "", "")`, r),
		)
	}
	out = append(out, buildSplitL7PromQLs(nonHTTP, present, map[string]bool{"redis": true}, formatBucket)...)
	return out
}

func buildL7InboundReqPromQL(r string, present map[string]struct{}) string {
	metrics := []string{
		"container_http_inbound_requests_total",
		"container_postgres_inbound_queries_total",
		"container_mysql_inbound_queries_total",
		"container_redis_inbound_queries_total",
		"container_mongo_inbound_queries_total",
		"container_kafka_inbound_requests_total",
		"container_clickhouse_inbound_queries_total",
	}
	parts := make([]string, 0, len(metrics))
	for i, m := range metrics {
		if !hasDiscoveredMetric(present, m) {
			continue
		}
		parts = append(parts, fmt.Sprintf(
			`label_replace(sum by (app_id, container_id, machine_id, status) (rate(%s[%s])), "proto", "in_%d", "", "")`,
			m, r, i,
		))
	}
	return strings.Join(parts, " or ")
}

type promBatchJob struct {
	query string
	dest  *[]PromVectorSample
	mu    *sync.Mutex
}

func runPromBatchJobs(ctx context.Context, mr *ApmMetricsResolver, cluster string, evalTime time.Time, jobs []promBatchJob) {
	if len(jobs) == 0 || ctx.Err() != nil {
		return
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(apmPromBatchConcurrency)
	for i := range jobs {
		jb := jobs[i]
		g.Go(func() error {
			samples, qErr := mr.QueryInstant(gctx, cluster, jb.query, evalTime)
			if qErr == nil && len(samples) > 0 {
				if jb.mu != nil {
					jb.mu.Lock()
					*jb.dest = append(*jb.dest, samples...)
					jb.mu.Unlock()
				} else {
					*jb.dest = samples
				}
			}
			return nil
		})
	}
	_ = g.Wait()
}

func (b *ApmWorldBuilder) loadPromBatches(ctx context.Context, cluster string, evalTime time.Time, r string, lite bool) *apmRawPromBatches {
	out := &apmRawPromBatches{}
	if b.metricsResolver == nil {
		out.errMsg = "指标解析器未初始化"
		return out
	}
	backend, err := b.metricsResolver.Resolve(ctx, cluster)
	if err != nil {
		out.errMsg = err.Error()
		return out
	}
	out.ready = true
	out.backendLabel = backend.EndpointLabel

	present := b.metricsResolver.ListMetricNames(ctx, cluster, apmDiscoveryMetricRegex)

	type specJob struct {
		reqMetric  string
		query      string
		dest       *[]PromVectorSample
		detailOnly bool
	}
	specs := []specJob{
		{"node_agent_info", `node_agent_info`, &out.nodeAgentInfo, false},
		{"node_info", `node_info`, &out.nodeInfo, false},
		{"node_net_interface_ip", `node_net_interface_ip`, &out.nodeNetIP, false},
		{"node_resources_cpu_usage_seconds_total", fmt.Sprintf(`sum(rate(node_resources_cpu_usage_seconds_total{mode!="idle"}[%s])) without(mode) / clamp_min(sum(rate(node_resources_cpu_usage_seconds_total[%s])) without(mode), 0.001) * 100`, r, r), &out.nodeCPUPct, false},
		{"node_resources_memory_total_bytes", `node_resources_memory_total_bytes`, &out.nodeMemTotal, false},
		{"node_resources_memory_available_bytes", `node_resources_memory_available_bytes`, &out.nodeMemAvail, false},
		{"ip_to_fqdn", `sum by (ip, fqdn) (ip_to_fqdn)`, &out.ipToFQDN, false},
		{"container_info", `container_info`, &out.containerInfo, false},
		{"container_application_type", `container_application_type`, &out.containerAppTyp, false},
		{"container_resources_cpu_usage_seconds_total", fmt.Sprintf(`rate(container_resources_cpu_usage_seconds_total[%s])`, r), &out.cpuUsage, false},
		{"container_resources_cpu_limit_cores", `container_resources_cpu_limit_cores`, &out.cpuLimit, false},
		{"container_resources_cpu_throttled_seconds_total", fmt.Sprintf(`rate(container_resources_cpu_throttled_seconds_total[%s])`, r), &out.cpuThrottled, false},
		{"container_resources_memory_rss_bytes", `container_resources_memory_rss_bytes`, &out.memRSS, false},
		{"container_resources_memory_limit_bytes", `container_resources_memory_limit_bytes`, &out.memLimit, false},
		{"container_oom_kills_total", `container_oom_kills_total % 10000000`, &out.oomKills, false},
		{"container_restarts_total", `container_restarts_total % 10000000`, &out.restarts, false},
		{"container_resources_disk_used_bytes", `container_resources_disk_used_bytes`, &out.diskUsed, false},
		{"container_resources_disk_size_bytes", `container_resources_disk_size_bytes`, &out.diskSize, false},
		{"container_resources_io_pressure_waiting_seconds_total", fmt.Sprintf(`rate(container_resources_io_pressure_waiting_seconds_total[%s])`, r), &out.ioPressure, false},
		{"container_log_messages_total", fmt.Sprintf(`sum by (container_id, machine_id, level, sample) (increase(container_log_messages_total{level=~"error|fatal|critical"}[%s])) > 0`, r), &out.logErrors, true},
		{"container_jvm_info", `container_jvm_info`, &out.jvmInfo, false},
		{"container_jvm_heap_used_bytes", `container_jvm_heap_used_bytes`, &out.jvmHeapUsed, true},
		{"container_jvm_heap_max_size_bytes", `container_jvm_heap_max_size_bytes`, &out.jvmHeapMax, true},
		{"container_jvm_gc_time_seconds", fmt.Sprintf(`sum by (container_id, machine_id) (rate(container_jvm_gc_time_seconds[%s]))`, r), &out.jvmGCTime, true},
		{"container_go_alloc_bytes_total", fmt.Sprintf(`rate(container_go_alloc_bytes_total[%s])`, r), &out.goAllocBytes, true},
		{"container_dotnet_info", `container_dotnet_info`, &out.dotnetInfo, false},
		{"container_net_tcp_listen_info", `container_net_tcp_listen_info`, &out.tcpListens, false},
		{"container_net_tcp_successful_connects_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(container_net_tcp_successful_connects_total[%s]))`, r), &out.tcpSuccess, false},
		{"container_net_tcp_failed_connects_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(container_net_tcp_failed_connects_total[%s]))`, r), &out.tcpFailed, false},
		{"container_net_tcp_active_connections", `sum by (app_id, container_id, machine_id, destination, actual_destination) (container_net_tcp_active_connections)`, &out.tcpActive, false},
		{"container_net_tcp_bytes_sent_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(container_net_tcp_bytes_sent_total[%s]))`, r), &out.tcpTxBytes, false},
		{"container_net_tcp_bytes_received_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(container_net_tcp_bytes_received_total[%s]))`, r), &out.tcpRxBytes, false},
		{"container_net_tcp_retransmits_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, destination, actual_destination) (rate(container_net_tcp_retransmits_total[%s]))`, r), &out.tcpRetrans, true},
		{"container_net_latency_seconds", `avg by (app_id, container_id, machine_id, destination_ip) (container_net_latency_seconds)`, &out.netLatency, false},
		{"container_dns_requests_total", fmt.Sprintf(`sum by (app_id, container_id, machine_id, status) (rate(container_dns_requests_total[%s]))`, r), &out.dnsReqs, false},
		{"container_dns_requests_duration_seconds_total_bucket", fmt.Sprintf(`histogram_quantile(0.95, sum by (app_id, container_id, machine_id, le) (rate(container_dns_requests_duration_seconds_total_bucket[%s])))`, r), &out.dnsP95, false},
		{"container_http_inbound_requests_duration_seconds_total_bucket", fmt.Sprintf(`histogram_quantile(0.95, sum by (app_id, container_id, machine_id, le) (rate(container_http_inbound_requests_duration_seconds_total_bucket[%s])))`, r), &out.l7InboundP95, false},
	}

	jobs := make([]promBatchJob, 0, len(specs)+8)
	for _, sp := range specs {
		if lite && sp.detailOnly {
			continue
		}
		if hasDiscoveredMetric(present, sp.reqMetric) {
			jobs = append(jobs, promBatchJob{query: sp.query, dest: sp.dest})
		}
	}
	var reqMu, sumMu, p95Mu sync.Mutex
	for _, q := range buildL7OutboundReqPromQLs(r, present) {
		jobs = append(jobs, promBatchJob{query: q, dest: &out.l7OutboundReq, mu: &reqMu})
	}
	for _, q := range buildL7OutboundLatencySumPromQLs(r, present) {
		jobs = append(jobs, promBatchJob{query: q, dest: &out.l7OutboundSum, mu: &sumMu})
	}
	for _, q := range buildL7OutboundP95PromQLs(r, present) {
		jobs = append(jobs, promBatchJob{query: q, dest: &out.l7OutboundP95, mu: &p95Mu})
	}
	if inboundQ := buildL7InboundReqPromQL(r, present); inboundQ != "" {
		jobs = append(jobs, promBatchJob{query: inboundQ, dest: &out.l7InboundReq})
	}

	runPromBatchJobs(ctx, b.metricsResolver, cluster, evalTime, jobs)

	// Phase 2：仅当 coroot-node-agent CPU / RSS 未返回数据时，按需回退查询 cAdvisor
	var fallbackJobs []promBatchJob
	if len(out.cpuUsage) == 0 && hasDiscoveredMetric(present, "container_cpu_usage_seconds_total") {
		fallbackJobs = append(fallbackJobs, promBatchJob{
			query: fmt.Sprintf(`sum by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{container!="",container!="POD"}[%s]))`, r),
			dest:  &out.cadvisorCPU,
		})
	}
	if len(out.memRSS) == 0 && hasDiscoveredMetric(present, "container_memory_working_set_bytes") {
		fallbackJobs = append(fallbackJobs, promBatchJob{
			query: `sum by (namespace, pod, container) (container_memory_working_set_bytes{container!="",container!="POD"})`,
			dest:  &out.cadvisorMem,
		})
	}
	if len(fallbackJobs) > 0 {
		runPromBatchJobs(ctx, b.metricsResolver, cluster, evalTime, fallbackJobs)
	}
	return out
}

func splitHostPortLoose(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", fmt.Errorf("empty")
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(h, "[]"), p, nil
	}
	if ip := net.ParseIP(strings.Trim(s, "[]")); ip != nil {
		return ip.String(), "", nil
	}
	return s, "", nil
}

func isLoopbackIP(ipStr string) bool {
	if ipStr == "" {
		return false
	}
	if ipStr == "localhost" || ipStr == "::1" || strings.HasPrefix(ipStr, "127.") {
		return true
	}
	if ip := net.ParseIP(ipStr); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func isIgnorableEphemeralDest(ipStr, portStr string) bool {
	if portStr == "53" {
		return true
	}
	if p, err := strconv.Atoi(portStr); err == nil && p >= 32768 && p <= 65535 {
		return true
	}
	if ip := net.ParseIP(ipStr); ip != nil && (ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified()) {
		return true
	}
	return false
}

func isErrorStatusLabel(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" || s == "ok" || s == "success" || s == "0" {
		return false
	}
	if s == "failed" || s == "error" || s == "err" || strings.HasPrefix(s, "5") {
		return true
	}
	if code, err := strconv.Atoi(s); err == nil {
		return code >= 500
	}
	return false
}

func appendUniqueStr(slice []string, val string) []string {
	if val == "" {
		return slice
	}
	for _, ex := range slice {
		if ex == val {
			return slice
		}
	}
	return append(slice, val)
}

func appendUniqueSlice(dst, extra []string) []string {
	for _, v := range extra {
		dst = appendUniqueStr(dst, v)
	}
	return dst
}

func safeErrStr(b *apmRawPromBatches) string {
	if b == nil {
		return "nil"
	}
	return b.errMsg
}

func isVirtualHostInterface(iface string) bool {
	low := strings.ToLower(strings.TrimSpace(iface))
	if low == "lo" {
		return true
	}
	for _, p := range []string{
		"cni", "flannel", "cali", "cilium", "docker", "br-", "veth",
		"virbr", "kube-ipvs", "nodelocaldns", "dummy", "tunl", "vxlan", "wg",
	} {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isUsableInstanceIP(ipStr string) bool {
	s := strings.TrimSpace(ipStr)
	if s == "" || s == "0.0.0.0" || s == "::" || s == "*" || isLoopbackIP(s) {
		return false
	}
	if ip := net.ParseIP(s); ip != nil && (ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast()) {
		return false
	}
	return true
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func (b *ApmWorldBuilder) backfillNonK8sInstanceIPs(w *ApmWorld, batches *apmRawPromBatches, machineToNode map[string]*ApmWorldNode) {
	virtualNodeIPs := make(map[*ApmWorldNode]map[string]struct{})
	if batches != nil {
		for _, s := range batches.nodeNetIP {
			mid := strings.TrimSpace(s.Metric["machine_id"])
			ip := strings.TrimSpace(s.Metric["ip"])
			iface := strings.TrimSpace(s.Metric["interface"])
			if iface == "" {
				iface = strings.TrimSpace(s.Metric["name"])
			}
			if iface == "" {
				iface = strings.TrimSpace(s.Metric["device"])
			}
			if nd := machineToNode[mid]; nd != nil && ip != "" && isVirtualHostInterface(iface) {
				if virtualNodeIPs[nd] == nil {
					virtualNodeIPs[nd] = make(map[string]struct{})
				}
				virtualNodeIPs[nd][ip] = struct{}{}
			}
		}
	}

	pickHostIP := func(nd *ApmWorldNode, listenIPs []string) string {
		if nd != nil && nd.PrimaryIP != "" && (len(listenIPs) == 0 || containsStr(listenIPs, nd.PrimaryIP)) {
			return nd.PrimaryIP
		}
		if len(listenIPs) > 0 {
			vset := virtualNodeIPs[nd]
			for _, lip := range listenIPs {
				if _, isVirt := vset[lip]; !isVirt {
					return lip
				}
			}
			return listenIPs[0]
		}
		if nd != nil {
			if nd.PrimaryIP != "" {
				return nd.PrimaryIP
			}
			for _, nip := range nd.IPs {
				if _, isVirt := virtualNodeIPs[nd][nip]; !isVirt && isUsableInstanceIP(nip) {
					return nip
				}
			}
			if len(nd.IPs) > 0 {
				return nd.IPs[0]
			}
		}
		return ""
	}

	for _, app := range w.Apps {
		if app == nil || app.External {
			continue
		}
		for _, inst := range app.Instances {
			if inst == nil || inst.PodIP != "" {
				continue
			}
			var nd *ApmWorldNode
			if inst.MachineID != "" {
				nd = machineToNode[inst.MachineID]
			}
			if nd == nil && inst.NodeName != "" {
				nd = w.Nodes[inst.NodeName]
			}
			if inst.NodeName == "" && nd != nil {
				inst.NodeName = nd.Name
			}

			var listenIPs []string
			for _, la := range inst.Listens {
				if isUsableInstanceIP(la.IP) {
					listenIPs = appendUniqueStr(listenIPs, la.IP)
				}
			}

			switch {
			case app.Kind == "HostService" || inst.HostNetwork:
				inst.HostNetwork = true
				inst.PodIP = pickHostIP(nd, listenIPs)
			case app.Kind == "DockerContainer":
				nodeIPSet := make(map[string]struct{})
				if nd != nil {
					if nd.PrimaryIP != "" {
						nodeIPSet[nd.PrimaryIP] = struct{}{}
					}
					for _, nip := range nd.IPs {
						nodeIPSet[nip] = struct{}{}
					}
				}
				bridgeIP := ""
				for _, lip := range listenIPs {
					if _, onHost := nodeIPSet[lip]; !onHost {
						bridgeIP = lip
						break
					}
				}
				if bridgeIP != "" {
					inst.PodIP = bridgeIP
					inst.HostNetwork = false
					if w.PodIPToAppID[bridgeIP] == "" {
						w.PodIPToAppID[bridgeIP] = app.ID
					}
				} else if hostIP := pickHostIP(nd, listenIPs); hostIP != "" {
					inst.PodIP = hostIP
					inst.HostNetwork = true
				}
			}
		}
	}
}
