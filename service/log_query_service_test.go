package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes"
)

// 回归：前端（不携带 cluster 参数）与 agent 工具（显式传 ""）都依赖空 cluster
// 被归一到已注册集群，而不是报 "cluster 不能为空"。
func TestQueryLogsNormalizesEmptyCluster(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })
	K8s = k8s{
		ClientMap:      map[string]*kubernetes.Clientset{"TST-1": {}},
		defaultCluster: "TST-1",
	}

	// force backend 跳过Service 发现，VLog 指向本地桩，返回一行 JSON Lines
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"_msg":"hello","_time":"2026-09-21T01:00:00.000000000Z","kubernetes.pod_namespace":"vmks","kubernetes.pod_name":"p","kubernetes.container_name":"c","stream":"stdout"}`)
	}))
	t.Cleanup(srv.Close)

	InitLogQueryService(&config.LogOOMAutoDumpConfig{
		ForceBackend: "vlog_cluster",
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5},
		},
	})

	entries, err := LogQuery.QueryLogs(context.Background(), "", LogQueryParams{
		Namespace: "vmks",
		Start:     time.Now().Add(-time.Hour),
		End:       time.Now(),
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QueryLogs(空 cluster) error = %v, want nil（空串应归一到已注册集群）", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if entries[0].Message != "hello" {
		t.Fatalf("entries[0].Message = %q, want %q", entries[0].Message, "hello")
	}
}
