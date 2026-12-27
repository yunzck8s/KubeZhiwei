package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestLogExportByteCapKeepsWholeRecords(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for i, message := range []string{"small", "quoted \"field\"\n" + strings.Repeat("数据", 8000), "last"} {
			fmt.Fprintf(w, `{"_time":"2026-12-25T10:00:0%dZ","_msg":%q,"kubernetes.pod_namespace":"ns-a","kubernetes.pod_name":"pod-a"}`+"\n", i, message)
		}
	}))
	defer srv.Close()
	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendVLogCluster),
		Backends:     config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: srv.URL}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset()), nil)
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for _, format := range []string{"jsonl", "csv", "txt"} {
		t.Run(format, func(t *testing.T) {
			plan, err := svc.PrepareLogExport(t.Context(), LogExportRequest{Cluster: "prod", Query: "ns:ns-a",
				Start: base.Add(-time.Minute), End: base.Add(time.Minute), Format: format, Fields: []string{"message"}, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			var full bytes.Buffer
			all, err := svc.StreamExport(t.Context(), plan, &full)
			if err != nil || all.Exported != 3 {
				t.Fatalf("unlimited export: %+v, %v", all, err)
			}
			firstEnd := strings.Index(full.String(), "small") + len("small")
			firstEnd += bytes.IndexByte(full.Bytes()[firstEnd:], '\n') + 1
			for _, limit := range []int{firstEnd, firstEnd + 100, firstEnd + 40000} {
				var body bytes.Buffer
				dst := &cappedLogExportWriter{dst: &body, hasher: sha256.New(), maxBytes: int64(limit)}
				res, err := svc.StreamExport(t.Context(), plan, dst)
				if !errors.Is(err, errLogExportByteLimitReached) || !dst.truncated || res == nil || res.Exported != 1 ||
					!bytes.Equal(body.Bytes(), full.Bytes()[:firstEnd]) || dst.written != int64(firstEnd) {
					t.Errorf("limit=%d: result=%+v bytes=%d want %d, err=%v", limit, res, body.Len(), firstEnd, err)
				}
			}
		})
	}
}

func TestAgentLogExportPodByteCapMatchesArchive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "2026-12-25T10:00:01Z small")
		fmt.Fprintln(w, "2026-12-25T10:00:02Z "+strings.Repeat("a", 2000))
		fmt.Fprintln(w, "2026-12-25T10:00:03Z last")
	}))
	defer srv.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	clients, ha, minio := K8s.ClientMap, GetHARuntime(), MinIO
	t.Cleanup(func() { K8s.ClientMap = clients; SetHARuntime(ha); MinIO = minio })
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": client}
	SetHARuntime(nil)
	MinIO = nil
	dir := t.TempDir()
	sessions, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessions.sessions["s-cap"] = &AgentSession{ID: "s-cap", OwnerUserID: "alice", SourceCluster: "TST-1"}
	svc := &AgentService{Sessions: sessions}
	svc.Artifacts = NewAgentArtifactService(svc, nil, nil, dir)
	svc.Artifacts.logExportQuota = 1024
	ctx := withAgentExecutionScope(t.Context(), &AgentExecutionScope{
		UserID: "alice", SessionID: "s-cap", TurnID: "turn", IsSuperAdmin: true, TargetCluster: "TST-1",
		AllowedClusters: []string{"TST-1"}, AllowedMCPTools: []string{"mcp__kubea__export_logs"},
	})
	for _, format := range []string{"jsonl", "csv"} {
		t.Run(format, func(t *testing.T) {
			result, _, err := svc.toolExportLogs(ctx, nil, agentExportLogsInput{
				Source: "k8s_pod", Cluster: "TST-1", Namespace: "ns-a", Pod: "a", Container: "app", Format: format,
			})
			if err != nil || result.IsError {
				t.Fatalf("export: %+v %v", result, err)
			}
			var out agentExportLogsOutput
			if err := json.Unmarshal([]byte(mcpResultText(t, result)), &out); err != nil {
				t.Fatal(err)
			}
			opened, err := svc.Artifacts.OpenLogExportStream(ctx, "s-cap", out.RefID)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Reader.Close()
			body, err := io.ReadAll(opened.Reader)
			if err != nil || int64(len(body)) != out.Bytes || !bytes.Contains(body, []byte("small")) || out.Rows != 1 || out.TruncateReason != "byte_limit" {
				t.Fatalf("mismatched archive: rows=%d reason=%s bytes=%d err=%v", out.Rows, out.TruncateReason, len(body), err)
			}
			if format == "jsonl" && !json.Valid(body) {
				t.Fatal("partial JSONL record")
			}
			if format == "csv" {
				if rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll(); err != nil || len(rows) != 2 {
					t.Fatalf("CSV needs header + one row: %d, %v", len(rows), err)
				}
			}
		})
	}
}
