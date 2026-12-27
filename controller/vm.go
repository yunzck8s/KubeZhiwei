package controller

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

var Vm vm

type vm struct{}

func (v *vm) GetMemoryUsage(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	if !RequireClusterPerm(c, cluster, "monitor.observability.read") {
		return
	}
	resource, err := service.GetMemoryTop5ForCluster(cluster)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "成功",
		"data": resource,
	})
}

func (v *vm) GetCPUUsage(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	if !RequireClusterPerm(c, cluster, "monitor.observability.read") {
		return
	}
	resource, err := service.GetCPUTop5ForCluster(cluster)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "成功",
		"data": resource,
	})
}

// GetDiskUsage 查询全部或指定主机的各真实磁盘分区使用量（自动排除 tmpfs/overlay 等虚拟挂载）。
// GET /api/k8s/vm/getdisk?ip=&cluster=
func (v *vm) GetDiskUsage(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	if !RequireClusterPerm(c, cluster, "monitor.observability.read") {
		return
	}
	ip := strings.TrimSpace(c.Query("ip"))
	resource, err := service.GetDiskUsageForCluster(cluster, ip)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "成功",
		"data": resource,
	})
}

// GetNodeRange 查询节点 CPU/内存使用率的区间趋势（VM query_range，返回 0-100 百分比）。
// GET /api/k8s/vm/node_range?cluster=&minutes=&step=
// minutes 默认 60 上限 720，step 默认 60 范围 15-300。
func (v *vm) GetNodeRange(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	if !RequireClusterPerm(c, cluster, "monitor.observability.read") {
		return
	}
	minutes, _ := strconv.Atoi(c.Query("minutes"))
	step, _ := strconv.Atoi(c.Query("step"))

	points, err := service.GetNodeRangeMetricsForCluster(cluster, minutes, step)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "成功",
		"data": gin.H{"points": points},
	})
}

// GetNodeUsage 各节点当前 CPU / 内存水位（VictoriaMetrics node-exporter 口径）：
// GET /api/k8s/vm/node_usage。与 node_range 同源，保证总览页仪表盘、趋势图、
// 节点行三处口径一致；返回按 instance IP 索引，调用方用节点 InternalIP 关联。
func (v *vm) GetNodeUsage(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	if !RequireClusterPerm(c, cluster, "monitor.observability.read") {
		return
	}
	usage, err := service.GetNodeUsageForCluster(cluster)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "成功", "data": usage})
}

// GetWorkloadRange 查询工作负载/Pod 的 CPU、内存、网络吞吐率与 CPU CFS 限流率区间趋势
// GET /api/k8s/vm/workload_range?namespace=&kind=&name=&minutes=&step=&cluster=
func (v *vm) GetWorkloadRange(c *gin.Context) {
	cluster := NormalizeClusterForRBAC(c.Query("cluster"))
	namespace := strings.TrimSpace(c.Query("namespace"))
	kind := strings.TrimSpace(c.Query("kind"))
	name := strings.TrimSpace(c.Query("name"))
	if namespace == "" || kind == "" || name == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"msg":  "参数 namespace、kind 与 name 不能为空",
			"data": nil,
		})
		return
	}
	if !RequireClusterOrNamespacePerm(c, cluster, "monitor.observability.read", namespace, "workload.read") {
		return
	}
	minutes, _ := strconv.Atoi(c.Query("minutes"))
	step, _ := strconv.Atoi(c.Query("step"))

	points, err := service.GetWorkloadRangeMetricsForCluster(cluster, namespace, kind, name, minutes, step)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "成功",
		"data": gin.H{"points": points},
	})
}
