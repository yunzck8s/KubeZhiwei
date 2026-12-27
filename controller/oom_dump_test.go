package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// 回归：前端 AppContext.cluster 恒为 ""，触发堆转储 POST /api/k8s/dump/trigger
// 携带 {"cluster":"","namespace":"...","pod_name":"..."} 时不应返回 400 "缺少cluster参数"，
// 而应经 K8s.Normalize 归一到已注册集群后进入 TriggerDump。
func TestTriggerDumpAcceptsEmptyCluster(t *testing.T) {
	savedOOM := service.OOMDump
	service.InitOOMDumpService()
	t.Cleanup(func() { service.OOMDump = savedOOM })

	savedK8s := service.K8s
	service.K8s.SetDefaultClusterForTest("TST-1")
	t.Cleanup(func() { service.K8s = savedK8s })

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	body := `{"cluster":"","namespace":"default","pod_name":"demo-pod-0","container_name":"app"}`
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/k8s/dump/trigger", bytes.NewBufferString(body))
	ctx.Request.Header.Set("Content-Type", "application/json")

	OOMDump.TriggerDump(ctx)

	if rec.Code == http.StatusBadRequest {
		t.Fatalf("status = 400, body = %s; 空 cluster 不应被拦截为 400", rec.Body.String())
	}
	// 未注入真实 K8s client 时应归一为 TST-1 并在 GetClient("TST-1") 处返回 500
	if !strings.Contains(rec.Body.String(), "TST-1") {
		t.Fatalf("期望归一到集群 TST-1，实际响应: %s", rec.Body.String())
	}
}


func TestDumpConfigAndPresignedURL_ClusterLocalRustFSGating(t *testing.T) {
	prevCfg := config.GetDumpConfig()
	prevMinIO := service.MinIO
	t.Cleanup(func() {
		config.ApplyDumpConfigFromStore(nil)
		_ = service.InitMinIOService()
		config.ApplyDumpConfigFromStore(prevCfg)
		service.MinIO = prevMinIO
	})

	super := makeCtrlPrincipal("u-super", "admin", true, nil)

	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        "kubea-rustfs:9000",
			AccessKeyID:     "rustfs-ak",
			SecretAccessKey: "rustfs-sk-123456",
			BucketName:      "heap-dumps",
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := service.InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService: %v", err)
	}

	wCfg := performRBACRequest(super, false, http.MethodGet, "/api/k8s/dump/config", "", OOMDump.GetDumpConfig)
	if wCfg.Code != http.StatusOK {
		t.Fatalf("GetDumpConfig status = %d, want 200: %s", wCfg.Code, wCfg.Body.String())
	}
	var cfgResp struct {
		Data struct {
			IsConfigured             bool `json:"is_configured"`
			PresignedDownloadEnabled bool `json:"presigned_download_enabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(wCfg.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("unmarshal GetDumpConfig: %v", err)
	}
	if !cfgResp.Data.IsConfigured || cfgResp.Data.PresignedDownloadEnabled {
		t.Fatalf("unexpected GetDumpConfig data = %+v, want is_configured=true presigned_download_enabled=false", cfgResp.Data)
	}

	wURL := performRBACRequest(super, false, http.MethodGet, "/api/k8s/dump/url?object_name=clusters/TST-1/ns-a/svc/pod-1/a.hprof", "", OOMDump.GetPresignedURL)
	if wURL.Code != http.StatusBadRequest {
		t.Fatalf("GetPresignedURL status = %d, want 400 for cluster-local RustFS without external_endpoint: %s", wURL.Code, wURL.Body.String())
	}

	// 配置 external_endpoint 后，GetDumpConfig 与 GetPresignedURL 均可用
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:         "kubea-rustfs:9000",
			ExternalEndpoint: "https://s3.example.com",
			AccessKeyID:      "rustfs-ak",
			SecretAccessKey:  "rustfs-sk-123456",
			BucketName:       "heap-dumps",
			Region:           "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := service.InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService with external_endpoint: %v", err)
	}

	wCfgExt := performRBACRequest(super, false, http.MethodGet, "/api/k8s/dump/config", "", OOMDump.GetDumpConfig)
	if wCfgExt.Code != http.StatusOK {
		t.Fatalf("GetDumpConfig (ext) status = %d: %s", wCfgExt.Code, wCfgExt.Body.String())
	}
	if err := json.Unmarshal(wCfgExt.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("unmarshal GetDumpConfig (ext): %v", err)
	}
	if !cfgResp.Data.PresignedDownloadEnabled {
		t.Fatalf("expected presigned_download_enabled=true when external_endpoint is set, got %+v", cfgResp.Data)
	}

	wURLExt := performRBACRequest(super, false, http.MethodGet, "/api/k8s/dump/url?object_name=clusters/TST-1/ns-a/svc/pod-1/a.hprof", "", OOMDump.GetPresignedURL)
	if wURLExt.Code != http.StatusOK || !strings.Contains(wURLExt.Body.String(), "https://s3.example.com/") {
		t.Fatalf("GetPresignedURL (ext) = %d body=%s", wURLExt.Code, wURLExt.Body.String())
	}
}
