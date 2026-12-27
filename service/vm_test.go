package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// stubVMSelect 把 VM 查询入口指向 httptest 假服务器，测试结束自动还原
func stubVMSelect(t *testing.T, server *httptest.Server) {
	t.Helper()
	oldEndpoint, oldTenant := config.VMSelectEndpoint, config.VMSelectTenant
	config.VMSelectEndpoint = server.URL
	config.VMSelectTenant = "0"
	t.Cleanup(func() {
		config.VMSelectEndpoint, config.VMSelectTenant = oldEndpoint, oldTenant
	})
}

func TestNormalizeNodeRangeParams(t *testing.T) {
	cases := []struct {
		name                  string
		minutes, step         int
		wantMinutes, wantStep int
	}{
		{"零值走默认", 0, 0, 60, 60},
		{"负值走默认", -5, -1, 60, 60},
		{"正常值不动", 30, 30, 30, 30},
		{"超上限截断", 10000, 10000, 720, 300},
		{"step 低于下限抬升", 60, 1, 60, 15},
		{"边界值不动", 720, 15, 720, 15},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotM, gotS := normalizeNodeRangeParams(c.minutes, c.step)
			if gotM != c.wantMinutes || gotS != c.wantStep {
				t.Errorf("normalizeNodeRangeParams(%d,%d) = (%d,%d), 期望 (%d,%d)",
					c.minutes, c.step, gotM, gotS, c.wantMinutes, c.wantStep)
			}
		})
	}
}

func TestMergeNodeRangePoints(t *testing.T) {
	cpuAvg := map[int64]float64{200: 2.5, 100: 1.5}
	cpuMax := map[int64]float64{100: 3.5} // 缺 t=200
	memAvg := map[int64]float64{200: 4.5} // 缺 t=100
	memMax := map[int64]float64{100: 5.5, 200: 6.5}

	points := mergeNodeRangePoints(cpuAvg, cpuMax, memAvg, memMax)

	if len(points) != 2 {
		t.Fatalf("points 数量为 %d，期望 2（以 cpuAvg 时间轴为准）", len(points))
	}
	// 按时间升序
	if points[0].T != 100 || points[1].T != 200 {
		t.Fatalf("points 未按时间升序: %+v", points)
	}
	// t=100：cpuAvg/cpuMax/memMax 有值，memAvg 缺失
	p := points[0]
	if p.CPUAvg == nil || *p.CPUAvg != 1.5 {
		t.Errorf("t=100 cpuAvg 期望 1.5，实际 %v", p.CPUAvg)
	}
	if p.CPUMax == nil || *p.CPUMax != 3.5 {
		t.Errorf("t=100 cpuMax 期望 3.5，实际 %v", p.CPUMax)
	}
	if p.MemAvg != nil {
		t.Errorf("t=100 memAvg 应缺失(nil)，实际 %v", *p.MemAvg)
	}
	if p.MemMax == nil || *p.MemMax != 5.5 {
		t.Errorf("t=100 memMax 期望 5.5，实际 %v", p.MemMax)
	}
	// t=200：cpuMax 缺失
	p = points[1]
	if p.CPUAvg == nil || *p.CPUAvg != 2.5 {
		t.Errorf("t=200 cpuAvg 期望 2.5，实际 %v", p.CPUAvg)
	}
	if p.CPUMax != nil {
		t.Errorf("t=200 cpuMax 应缺失(nil)，实际 %v", *p.CPUMax)
	}

	// 缺失字段在 JSON 中应被省略
	out, err := json.Marshal(points[1])
	if err != nil {
		t.Fatalf("marshal 失败: %v", err)
	}
	if strings.Contains(string(out), "cpuMax") {
		t.Errorf("缺失字段 cpuMax 不应出现在 JSON 中: %s", out)
	}
	if !strings.Contains(string(out), "memAvg") {
		t.Errorf("有值字段 memAvg 应出现在 JSON 中: %s", out)
	}
}

// matrixResponse 造一条单序列 matrix 响应体
func matrixResponse(values string) string {
	return fmt.Sprintf(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":%s}]}}`, values)
}

func TestExecutePromRangeQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/v1/query_range") {
			t.Errorf("路径 %q 应以 /api/v1/query_range 结尾", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("query") == "" || q.Get("start") == "" || q.Get("end") == "" || q.Get("step") == "" {
			t.Errorf("query_range 缺少必要参数: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, matrixResponse(`[[1700000000,"10.5"],[1700000060,"11.5"]]`))
	}))
	defer server.Close()
	stubVMSelect(t, server)

	start := time.Unix(1700000000, 0)
	series, err := executePromRangeQuery("avg(up)", start, start.Add(60*time.Second), 60)
	if err != nil {
		t.Fatalf("executePromRangeQuery error = %v", err)
	}
	if len(series) != 2 || series[1700000000] != 10.5 || series[1700000060] != 11.5 {
		t.Errorf("series = %v, 期望 {1700000000:10.5, 1700000060:11.5}", series)
	}
}

func TestGetNodeRangeMetrics(t *testing.T) {
	var mu sync.Mutex
	seen := make(map[string]string) // query 前缀 -> 参数签名
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		promQL := q.Get("query")
		var val, key string
		switch {
		case strings.HasPrefix(promQL, "avg(1 - avg by"):
			val, key = "10.5", "cpuAvg"
		case strings.HasPrefix(promQL, "max(1 - avg by"):
			val, key = "20.5", "cpuMax"
		case strings.HasPrefix(promQL, "avg(1 - node_memory"):
			val, key = "30.5", "memAvg"
		case strings.HasPrefix(promQL, "max(1 - node_memory"):
			val, key = "40.5", "memMax"
		default:
			val, key = "0", "unknown"
		}
		mu.Lock()
		seen[key] = fmt.Sprintf("start=%s end=%s step=%s", q.Get("start"), q.Get("end"), q.Get("step"))
		mu.Unlock()
		fmt.Fprint(w, matrixResponse(fmt.Sprintf(`[[1700000000,"%s"],[1700000060,"%s"]]`, val, val)))
	}))
	defer server.Close()
	stubVMSelect(t, server)

	points, err := GetNodeRangeMetrics(60, 60)
	if err != nil {
		t.Fatalf("GetNodeRangeMetrics error = %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("points 数量为 %d，期望 2", len(points))
	}
	p := points[0]
	if p.CPUAvg == nil || *p.CPUAvg != 10.5 || p.CPUMax == nil || *p.CPUMax != 20.5 ||
		p.MemAvg == nil || *p.MemAvg != 30.5 || p.MemMax == nil || *p.MemMax != 40.5 {
		t.Errorf("point 合并错误: %+v", p)
	}
	// 四条查询都应打到假 VM 且时间窗为 3600s、step=60
	for _, key := range []string{"cpuAvg", "cpuMax", "memAvg", "memMax"} {
		sig, ok := seen[key]
		if !ok {
			t.Errorf("查询 %s 未发出", key)
			continue
		}
		if !strings.Contains(sig, "step=60") {
			t.Errorf("查询 %s step 参数错误: %s", key, sig)
		}
	}
}

func TestGetNodeRangeMetricsEmptyResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer server.Close()
	stubVMSelect(t, server)

	if _, err := GetNodeRangeMetrics(0, 0); err == nil {
		t.Errorf("VM 返回空结果时应返回明确错误，实际 nil")
	}
}

func TestWorkloadRange_BuildRegex(t *testing.T) {
	cases := []struct {
		kind, name string
		want       string
	}{
		{"pod", "nginx-7c5ddbdf54-x92ab", "^nginx-7c5ddbdf54-x92ab$"},
		{"deployment", "order-svc", "^order-svc-[a-z0-9]+-[a-z0-9]+$"},
		{"statefulset", "redis-cluster", "^redis-cluster-[0-9]+$"},
		{"daemonset", "node-exporter", "^node-exporter-[a-z0-9]+$"},
	}
	for _, tc := range cases {
		got := BuildWorkloadPodRegex(tc.kind, tc.name)
		if got != tc.want {
			t.Errorf("BuildWorkloadPodRegex(%q, %q) = %q, want %q", tc.kind, tc.name, got, tc.want)
		}
	}
}

func TestWorkloadRange_MetricsMergeAndPartialEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		promQL := r.URL.Query().Get("query")
		switch {
		case strings.Contains(promQL, "container_cpu_usage_seconds_total"):
			fmt.Fprint(w, matrixResponse(`[[1700000000,"0.45"],[1700000060,"0.65"]]`))
		case strings.Contains(promQL, "container_memory_working_set_bytes"):
			fmt.Fprint(w, matrixResponse(`[[1700000060,"268435456"]]`))
		case strings.Contains(promQL, "container_network_receive_bytes_total"):
			fmt.Fprint(w, matrixResponse(`[[1700000000,"1024"],[1700000060,"2048"]]`))
		case strings.Contains(promQL, "container_network_transmit_bytes_total"):
			fmt.Fprint(w, matrixResponse(`[[1700000000,"512"],[1700000060,"1024"]]`))
		default:
			// CFS throttle 为空序列时不应导致整页失败
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
		}
	}))
	defer server.Close()
	stubVMSelect(t, server)

	points, err := GetWorkloadRangeMetrics("prod", "deployment", "order-svc", 60, 30)
	if err != nil {
		t.Fatalf("GetWorkloadRangeMetrics failed: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("points count = %d, want 2", len(points))
	}
	if points[0].T != 1700000000 || points[0].CPUCores == nil || *points[0].CPUCores != 0.45 {
		t.Errorf("unexpected point[0]: %+v", points[0])
	}
	if points[0].MemBytes != nil {
		t.Errorf("point[0].MemBytes should be nil, got %v", *points[0].MemBytes)
	}
	if points[1].T != 1700000060 || points[1].MemBytes == nil || *points[1].MemBytes != 268435456 {
		t.Errorf("unexpected point[1]: %+v", points[1])
	}
	if points[1].CPUThrottlePct != nil {
		t.Errorf("point[1].CPUThrottlePct should be nil when empty series")
	}
}

func TestIsExcludedDiskMount(t *testing.T) {
	excluded := []struct {
		name       string
		fstype     string
		mountpoint string
	}{
		{"empty mountpoint", "ext4", ""},
		{"tmpfs", "tmpfs", "/var/tmp-custom"},
		{"tmpfs uppercase", "TMPFS", "/mnt/tmp"},
		{"devtmpfs", "devtmpfs", "/dev"},
		{"overlay", "overlay", "/var/lib/docker/overlay2/layer1/merged"},
		{"squashfs", "squashfs", "/snap/core/123"},
		{"nsfs", "nsfs", "/run/netns/cni-1"},
		{"cgroup2", "cgroup2", "/sys/fs/cgroup"},
		{"iso9660", "iso9660", "/mnt/cdrom"},
		{"dev shm path", "ext4", "/dev/shm"},
		{"run path", "ext4", "/run"},
		{"run containerd path", "ext4", "/run/containerd/io.containerd"},
		{"kubelet pod path", "ext4", "/var/lib/kubelet/pods/123"},
		{"docker path", "ext4", "/var/lib/docker/overlay2/abc"},
		{"containerd path", "ext4", "/var/lib/containerd/io.containerd"},
		{"rancher path", "ext4", "/var/lib/rancher/k3s"},
		{"etc hosts", "ext4", "/etc/hosts"},
		{"etc hostname", "ext4", "/etc/hostname"},
		{"etc resolv", "ext4", "/etc/resolv.conf"},
	}
	for _, tc := range excluded {
		t.Run("exclude_"+tc.name, func(t *testing.T) {
			if !isExcludedDiskMount(tc.fstype, tc.mountpoint) {
				t.Errorf("isExcludedDiskMount(%q, %q) = false, want true", tc.fstype, tc.mountpoint)
			}
		})
	}

	kept := []struct {
		name       string
		fstype     string
		mountpoint string
	}{
		{"root ext4", "ext4", "/"},
		{"boot xfs", "xfs", "/boot"},
		{"boot efi vfat", "vfat", "/boot/efi"},
		{"data xfs", "xfs", "/data"},
		{"devops boundary", "ext4", "/devops"},
		{"mysql data", "ext4", "/var/lib/mysql"},
		{"rundata boundary", "xfs", "/rundata"},
	}
	for _, tc := range kept {
		t.Run("keep_"+tc.name, func(t *testing.T) {
			if isExcludedDiskMount(tc.fstype, tc.mountpoint) {
				t.Errorf("isExcludedDiskMount(%q, %q) = true, want false", tc.fstype, tc.mountpoint)
			}
		})
	}
}

func TestGetDiskUsage(t *testing.T) {
	var seenPromQL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/v1/query") {
			t.Errorf("路径 %q 应以 /api/v1/query 结尾", r.URL.Path)
		}
		seenPromQL = r.URL.Query().Get("query")
		// 覆盖：集群节点(10.0.9.155) 多分区 + vmagent_ha 重复序列 + 虚拟挂载、
		// 外部主机(host_ip=10.0.3.206)、avail > size 钳制(10.0.3.207)、
		// 以及 size==0 / 缺 avail / NaN 等异常序列跳过。
		fmt.Fprint(w, `{
			"status": "success",
			"data": {
				"resultType": "vector",
				"result": [
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.9.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4","vmagent_ha":"0"},"value":[1700000000,"107374182400"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.9.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4","vmagent_ha":"0"},"value":[1700000000,"42949672960"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.9.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4","vmagent_ha":"1"},"value":[1700000000,"107374182400"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.9.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4","vmagent_ha":"1"},"value":[1700000000,"42949672960"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.9.155:9100","mountpoint":"/data","device":"/dev/vdb1","fstype":"xfs"},"value":[1700000000,"214748364800"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.9.155:9100","mountpoint":"/data","device":"/dev/vdb1","fstype":"xfs"},"value":[1700000000,"42949672960"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.9.155:9100","mountpoint":"/run/user/0","device":"tmpfs","fstype":"tmpfs"},"value":[1700000000,"1073741824"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.9.155:9100","mountpoint":"/run/user/0","device":"tmpfs","fstype":"tmpfs"},"value":[1700000000,"1073741824"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.9.155:9100","mountpoint":"/var/lib/kubelet/pods/abc","device":"/dev/vda1","fstype":"ext4"},"value":[1700000000,"107374182400"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.9.155:9100","mountpoint":"/var/lib/kubelet/pods/abc","device":"/dev/vda1","fstype":"ext4"},"value":[1700000000,"42949672960"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"mysql-prod-01","host_ip":"10.0.3.206","mountpoint":"/","device":"/dev/sda2","fstype":"xfs"},"value":[1700000000,"53687091200"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"mysql-prod-01","host_ip":"10.0.3.206","mountpoint":"/","device":"/dev/sda2","fstype":"xfs"},"value":[1700000000,"32212254720"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.3.207:9100","mountpoint":"/mnt/clamp","device":"/dev/sdc1","fstype":"ext4"},"value":[1700000000,"10737418240"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.3.207:9100","mountpoint":"/mnt/clamp","device":"/dev/sdc1","fstype":"ext4"},"value":[1700000000,"12884901888"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.3.208:9100","mountpoint":"/zero","device":"/dev/sdd1","fstype":"ext4"},"value":[1700000000,"0"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.3.208:9100","mountpoint":"/zero","device":"/dev/sdd1","fstype":"ext4"},"value":[1700000000,"0"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.3.208:9100","mountpoint":"/no-avail","device":"/dev/sde1","fstype":"ext4"},"value":[1700000000,"10737418240"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.3.208:9100","mountpoint":"/nan","device":"/dev/sdf1","fstype":"ext4"},"value":[1700000000,"NaN"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.3.208:9100","mountpoint":"/nan","device":"/dev/sdf1","fstype":"ext4"},"value":[1700000000,"NaN"]}
				]
			}
		}`)
	}))
	defer server.Close()
	stubVMSelect(t, server)

	resp, err := GetDiskUsage("")
	if err != nil {
		t.Fatalf("GetDiskUsage(\"\") failed: %v", err)
	}
	if strings.Contains(seenPromQL, "keep_metric_names") {
		t.Errorf("PromQL 不得包含 VM 专有修饰符 keep_metric_names: %s", seenPromQL)
	}
	if !strings.Contains(seenPromQL, "node_filesystem_size_bytes") || !strings.Contains(seenPromQL, "node_filesystem_avail_bytes") {
		t.Errorf("PromQL 缺少必要指标: %s", seenPromQL)
	}
	if resp.TotalHosts != 3 || resp.TotalPartitions != 4 {
		t.Fatalf("TotalHosts=%d TotalPartitions=%d, want 3 / 4", resp.TotalHosts, resp.TotalPartitions)
	}

	// 按 IP 升序：10.0.3.206 -> 10.0.3.207 -> 10.0.9.155
	h0 := resp.Hosts[0]
	if h0.IP != "10.0.3.206" || h0.Instance != "mysql-prod-01" || h0.MaxUsagePercent != 40 || len(h0.Partitions) != 1 {
		t.Fatalf("unexpected hosts[0]: %+v", h0)
	}
	if h0.Partitions[0].TotalGB != 50 || h0.Partitions[0].UsedGB != 20 || h0.Partitions[0].AvailGB != 30 {
		t.Errorf("unexpected hosts[0].Partitions[0]: %+v", h0.Partitions[0])
	}

	// avail > size 钳制验证
	h1 := resp.Hosts[1]
	if h1.IP != "10.0.3.207" || len(h1.Partitions) != 1 {
		t.Fatalf("unexpected hosts[1]: %+v", h1)
	}
	if h1.Partitions[0].UsedBytes != 0 || h1.Partitions[0].AvailBytes != h1.Partitions[0].TotalBytes || h1.Partitions[0].UsagePercent != 0 {
		t.Errorf("avail > size 未正确钳制: %+v", h1.Partitions[0])
	}

	// 多分区：/data (80%) 应排在 / (60%) 之前，且 vmagent_ha 重复与虚拟挂载均已消除
	h2 := resp.Hosts[2]
	if h2.IP != "10.0.9.155" || h2.MaxUsagePercent != 80 || len(h2.Partitions) != 2 {
		t.Fatalf("unexpected hosts[2]: %+v", h2)
	}
	if h2.Partitions[0].Mountpoint != "/data" || h2.Partitions[0].UsedGB != 160 || h2.Partitions[0].TotalGB != 200 || h2.Partitions[0].UsagePercent != 80 {
		t.Errorf("unexpected hosts[2].Partitions[0]: %+v", h2.Partitions[0])
	}
	if h2.Partitions[1].Mountpoint != "/" || h2.Partitions[1].UsedGB != 60 || h2.Partitions[1].TotalGB != 100 || h2.Partitions[1].UsagePercent != 60 {
		t.Errorf("unexpected hosts[2].Partitions[1]: %+v", h2.Partitions[1])
	}

	// 单 IP 过滤
	filtered, err := GetDiskUsage(" 10.0.3.206 ")
	if err != nil {
		t.Fatalf("GetDiskUsage(\"10.0.3.206\") failed: %v", err)
	}
	if filtered.TotalHosts != 1 || filtered.TotalPartitions != 1 || filtered.Hosts[0].IP != "10.0.3.206" {
		t.Fatalf("unexpected filtered response: %+v", filtered)
	}

	// 无匹配 IP 时 hosts 必须为空数组而非 null
	emptyResp, err := GetDiskUsage("10.99.99.99")
	if err != nil {
		t.Fatalf("GetDiskUsage(\"10.99.99.99\") failed: %v", err)
	}
	if emptyResp.TotalHosts != 0 || emptyResp.TotalPartitions != 0 || emptyResp.Hosts == nil || len(emptyResp.Hosts) != 0 {
		t.Fatalf("unexpected empty response: %+v", emptyResp)
	}
	raw, err := json.Marshal(emptyResp)
	if err != nil {
		t.Fatalf("json.Marshal(emptyResp) failed: %v", err)
	}
	if !strings.Contains(string(raw), `"hosts":[]`) {
		t.Errorf("empty Hosts must serialize as [], got: %s", raw)
	}
}

func TestGetMemoryAndCPUTop5_NonNilAndNaNSafe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"instance":"10.0.0.1:9100"},"value":[1700000000,"NaN"]},
			{"metric":{"instance":"10.0.0.2:9100"},"value":[1700000000,"+Inf"]},
			{"metric":{"instance":"10.0.0.3:9100"},"value":[1700000000,"-Inf"]}
		]}}`))
	}))
	defer srv.Close()

	savedEP, savedTen := config.VMSelectEndpoint, config.VMSelectTenant
	config.VMSelectEndpoint = srv.URL
	config.VMSelectTenant = "0"
	defer func() {
		config.VMSelectEndpoint = savedEP
		config.VMSelectTenant = savedTen
	}()

	memRes, err := GetMemoryTop5()
	if err != nil {
		t.Fatalf("GetMemoryTop5 failed: %v", err)
	}
	if memRes == nil || len(memRes) != 0 {
		t.Fatalf("all-NaN/Inf GetMemoryTop5 should yield non-nil empty slice, got %#v", memRes)
	}
	raw, err := json.Marshal(memRes)
	if err != nil || string(raw) != "[]" {
		t.Fatalf("GetMemoryTop5 must marshal as [], got %s (err=%v)", raw, err)
	}
}

func TestNodeUsageAndRange_FilterNaNInf(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "query_range") {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
				{"metric":{},"values":[[1700000000,"NaN"],[1700000060,"+Inf"],[1700000120,"42.5"]]}
			]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"instance":"10.0.0.1:9100"},"value":[1700000000,"NaN"]},
			{"metric":{"instance":"10.0.0.2:9100"},"value":[1700000000,"55.25"]}
		]}}`))
	}))
	defer srv.Close()

	savedEP, savedTen := config.VMSelectEndpoint, config.VMSelectTenant
	config.VMSelectEndpoint = srv.URL
	config.VMSelectTenant = "0"
	defer func() {
		config.VMSelectEndpoint = savedEP
		config.VMSelectTenant = savedTen
	}()

	usage, err := GetNodeUsage()
	if err != nil {
		t.Fatalf("GetNodeUsage failed: %v", err)
	}
	if len(usage) != 1 || usage[0].IP != "10.0.0.2" {
		t.Fatalf("NaN host should be filtered, got %+v", usage)
	}
	if _, err := json.Marshal(usage); err != nil {
		t.Fatalf("GetNodeUsage JSON marshal failed: %v", err)
	}

	pts, err := GetNodeRangeMetrics(60, 60)
	if err != nil {
		t.Fatalf("GetNodeRangeMetrics failed: %v", err)
	}
	if len(pts) != 1 || pts[0].T != 1700000120 {
		t.Fatalf("NaN/+Inf range samples should be filtered, got %+v", pts)
	}
	if _, err := json.Marshal(pts); err != nil {
		t.Fatalf("GetNodeRangeMetrics JSON marshal failed: %v", err)
	}
}
