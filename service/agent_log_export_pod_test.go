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
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func newPodLogExportTestService(t *testing.T) *AgentService {
	t.Helper()
	ha, minio, audit := GetHARuntime(), MinIO, PlatformAudit
	t.Cleanup(func() { SetHARuntime(ha); MinIO = minio; PlatformAudit = audit })
	SetHARuntime(nil)
	MinIO, PlatformAudit = nil, nil
	dir := t.TempDir()
	sessions, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessions.sessions["s-pod"] = &AgentSession{ID: "s-pod", OwnerUserID: "alice", SourceCluster: "TST-1"}
	svc := &AgentService{Sessions: sessions}
	svc.Artifacts = NewAgentArtifactService(svc, nil, nil, dir)
	return svc
}

func TestAgentLogExportPodSourceBoundary(t *testing.T) {
	svc := newPodLogExportTestService(t)
	const first = "2026-12-25T10:00:01Z hit first\n"
	const second = "2026-12-25T10:00:02Z hit second"
	const last = "2026-12-25T10:00:03Z hit last\n"
	for _, tc := range []struct {
		name, raw    string
		budget, rows int
		reason       string
	}{
		{"cut through a matching record", first + second + "\n" + last, len(first+second) - 2, 1, "source_limit"},
		{"cut at newline", first + second + "\n" + last, len(first), 1, "source_limit"},
		{"cut before first match", "no match\n" + last, 7, 0, "source_limit"},
		{"exact boundary with newline", first, len(first), 1, ""},
		{"natural EOF without newline", first + second, len(first + second), 2, ""},
		{"row cap", first + second + "\n" + last, 500, 2, "row_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := agentExportLogsInput{Format: "jsonl", Order: "asc", Limit: 2, Keyword: "hit"}
			var res LogExportResult
			put, err := svc.Artifacts.PutLogExportStream(t.Context(), LogExportPutRequest{
				SessionID: "s-pod", Filename: "pod.jsonl", Format: "jsonl",
				WriterFn: func(w io.Writer) error {
					return streamPodLogExport(t.Context(), strings.NewReader(tc.raw), w, in, int64(tc.budget), &res)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			call, _, err := svc.finishLogExportArtifact(t.Context(), nil, logExportSourceK8sPod, "TST-1", "ns", put, res.Exported, res.Truncated, res.Warnings, time.Now())
			if err != nil || call.IsError {
				t.Fatalf("finish: %v %v", call, err)
			}
			var out agentExportLogsOutput
			if err := json.Unmarshal([]byte(mcpResultText(t, call)), &out); err != nil {
				t.Fatal(err)
			}
			opened, err := svc.Artifacts.OpenLogExportStream(t.Context(), "s-pod", out.RefID)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Reader.Close()
			truncated := tc.reason != ""
			if out.Rows != tc.rows || out.TruncateReason != tc.reason || out.Truncated != truncated || opened.Ref.SourceTruncated != truncated {
				t.Fatalf("manifest=%+v, source_truncated=%v", out, opened.Ref.SourceTruncated)
			}
			dec := json.NewDecoder(opened.Reader)
			for _, msg := range []string{"hit first", "hit second"}[:tc.rows] {
				var entry UnifiedLogEntry
				if err := dec.Decode(&entry); err != nil || entry.Message != msg {
					t.Fatalf("record %q, err=%v", entry.Message, err)
				}
			}
			var footer struct {
				Truncated bool   `json:"_kubea_truncated"`
				Notice    string `json:"_kubea_notice"`
			}
			if truncated {
				if err := dec.Decode(&footer); err != nil || !footer.Truncated || (tc.reason == "source_limit") != strings.Contains(footer.Notice, "原始日志") {
					t.Fatalf("footer=%+v, err=%v", footer, err)
				}
			}
			if err := dec.Decode(&footer); err != io.EOF {
				t.Fatalf("unexpected extra record or partial JSONL: %v", err)
			}
		})
	}
}

func TestAgentLogExportPodDescending(t *testing.T) {
	svc := newPodLogExportTestService(t)
	clients := K8s.ClientMap
	t.Cleanup(func() { K8s.ClientMap = clients })
	for _, tc := range []struct {
		name, keyword, wantTail string
		tail                    int64
		want                    []string
		truncated               bool
	}{
		{"limit before reverse", "", "3", 0, []string{"ok 6", "hit 5"}, true},
		{"filter before limit", "HIT", "", 0, []string{"hit 5", "hit 3"}, true},
		{"explicit tail", "", "1", 1, []string{"ok 6"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("limitBytes") != strconv.Itoa(logExportK8sRawReadLimitBytes+1) || q.Get("tailLines") != tc.wantTail {
					t.Errorf("unexpected Pod request %v", q)
				}
				lines := []string{"hit 1", "ok 2", "hit 3", "ok 4", "hit 5", "ok 6"}
				n, _ := strconv.Atoi(q.Get("tailLines"))
				for i, msg := range lines {
					if n == 0 || i >= len(lines)-n {
						fmt.Fprintf(w, "2026-12-25T10:00:0%dZ %s\n", i, msg)
					}
				}
			}))
			defer srv.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": client}
			ctx := withAgentExecutionScope(t.Context(), &AgentExecutionScope{
				UserID: "alice", SessionID: "s-pod", TurnID: "turn", IsSuperAdmin: true, TargetCluster: "TST-1",
				AllowedClusters: []string{"TST-1"}, AllowedMCPTools: []string{"mcp__kubea__export_logs"},
			})
			call, _, err := svc.toolExportLogs(ctx, nil, agentExportLogsInput{
				Source: "k8s_pod", Cluster: "TST-1", Namespace: "ns", Pod: "p", Container: "app", Format: "jsonl",
				Order: "DESC", Limit: 2, Keyword: tc.keyword, TailLines: tc.tail,
			})
			if err != nil || call.IsError {
				t.Fatalf("export: %v %v", call, err)
			}
			var out agentExportLogsOutput
			if err := json.Unmarshal([]byte(mcpResultText(t, call)), &out); err != nil {
				t.Fatal(err)
			}
			if out.Rows != len(tc.want) || out.Truncated != tc.truncated || len(out.Warnings) > 0 {
				t.Fatalf("manifest=%+v", out)
			}
			opened, err := svc.Artifacts.OpenLogExportStream(ctx, "s-pod", out.RefID)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Reader.Close()
			dec := json.NewDecoder(opened.Reader)
			for _, msg := range tc.want {
				var entry UnifiedLogEntry
				if err := dec.Decode(&entry); err != nil || entry.Message != msg {
					t.Fatalf("want %q got %q, err=%v", msg, entry.Message, err)
				}
			}
		})
	}
}

func TestPodLogExportDescendingLimits(t *testing.T) {
	src := "2026-12-25T10:00:01Z old\n2026-12-25T10:00:02Z " + strings.Repeat("x", 2000) + "\n2026-12-25T10:00:03Z latest, ok\n"
	in := agentExportLogsInput{Format: "csv", Order: "desc", Limit: 3}
	var result LogExportResult
	var body bytes.Buffer
	w := &cappedLogExportWriter{dst: &body, hasher: sha256.New(), maxBytes: 1024}
	err := streamPodLogExport(t.Context(), strings.NewReader(src), w, in, 4096, &result)
	if !errors.Is(err, errLogExportByteLimitReached) || !w.truncated || result.Exported != 1 {
		t.Fatalf("result=%+v, err=%v", result, err)
	}
	rows, err := csv.NewReader(&body).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][len(rows[1])-1] != "latest, ok" {
		t.Fatalf("CSV: %v, err=%v", rows, err)
	}
	result = LogExportResult{}
	err = streamPodLogExport(t.Context(), strings.NewReader(src), io.Discard, in, 100, &result)
	if err == nil || !strings.Contains(err.Error(), "tail_lines") || result.Exported != 0 {
		t.Fatalf("reported incomplete prefix as latest: %+v err=%v", result, err)
	}
}
