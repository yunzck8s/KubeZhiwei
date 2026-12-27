package controller

import (
	"encoding/json"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestVmGetDiskUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{
			"status": "success",
			"data": {
				"resultType": "vector",
				"result": [
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"10.0.0.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4"},"value":[1700000000,"107374182400"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"10.0.0.155:9100","mountpoint":"/","device":"/dev/vda1","fstype":"ext4"},"value":[1700000000,"42949672960"]},
					{"metric":{"__name__":"node_filesystem_size_bytes","instance":"mysql-prod-01","host_ip":"10.0.3.206","mountpoint":"/data","device":"/dev/sdb1","fstype":"xfs"},"value":[1700000000,"214748364800"]},
					{"metric":{"__name__":"node_filesystem_avail_bytes","instance":"mysql-prod-01","host_ip":"10.0.3.206","mountpoint":"/data","device":"/dev/sdb1","fstype":"xfs"},"value":[1700000000,"53687091200"]}
				]
			}
		}`)
	}))
	defer server.Close()

	oldEndpoint, oldTenant := config.VMSelectEndpoint, config.VMSelectTenant
	config.VMSelectEndpoint = server.URL
	config.VMSelectTenant = "0"
	t.Cleanup(func() {
		config.VMSelectEndpoint, config.VMSelectTenant = oldEndpoint, oldTenant
	})

	// 1. 全量查询
	{
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/vm/getdisk", nil)

		Vm.GetDiskUsage(c)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/k8s/vm/getdisk expected 200, got %d (%s)", w.Code, w.Body.String())
		}
		var env struct {
			Msg  string                    `json:"msg"`
			Data service.DiskUsageResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode response failed: %v (%s)", err, w.Body.String())
		}
		if env.Msg != "成功" || env.Data.TotalHosts != 2 || env.Data.TotalPartitions != 2 {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	}

	// 2. 指定 ?ip= 过滤
	{
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/vm/getdisk?ip=10.0.3.206", nil)

		Vm.GetDiskUsage(c)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/k8s/vm/getdisk?ip=10.0.3.206 expected 200, got %d (%s)", w.Code, w.Body.String())
		}
		var env struct {
			Msg  string                    `json:"msg"`
			Data service.DiskUsageResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode filtered response failed: %v", err)
		}
		if env.Data.TotalHosts != 1 || len(env.Data.Hosts) != 1 || env.Data.Hosts[0].IP != "10.0.3.206" {
			t.Fatalf("unexpected filtered envelope: %+v", env)
		}
		if env.Data.Hosts[0].Partitions[0].UsedGB != 150 || env.Data.Hosts[0].Partitions[0].UsagePercent != 75 {
			t.Fatalf("unexpected partition stats: %+v", env.Data.Hosts[0].Partitions[0])
		}
	}

	// 3. 后端查询失败返回 500 统一信封
	{
		errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream error", http.StatusBadGateway)
		}))
		defer errServer.Close()
		config.VMSelectEndpoint = errServer.URL

		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/k8s/vm/getdisk", nil)

		Vm.GetDiskUsage(c)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 when VM fails, got %d (%s)", w.Code, w.Body.String())
		}
	}
}
