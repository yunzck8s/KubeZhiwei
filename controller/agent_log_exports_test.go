package controller

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func TestAgentLogExportDownloadRoute_AuthzHeadersAndStreaming(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", "false")
	dir := t.TempDir()

	savedAgent := service.Agent
	savedHA := service.GetHARuntime()
	savedMinIO := service.MinIO
	savedPlatformAudit := service.PlatformAudit
	t.Cleanup(func() {
		service.Agent = savedAgent
		service.SetHARuntime(savedHA)
		service.MinIO = savedMinIO
		service.PlatformAudit = savedPlatformAudit
	})
	service.SetHARuntime(nil)
	service.MinIO = nil
	service.InitPlatformAudit(filepath.Join(dir, "platform_audit.jsonl"))

	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
		SkillsDir:           t.TempDir(),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarURL:          "http://127.0.0.1:19192",
	})
	sessStore := service.Agent.Sessions
	artSvc := service.Agent.Artifacts
	sess := sessStore.CreateWithMeta("u-alice", "log-export-test", "", "TST-1", "", "", "", "", "", "")
	sessionID := sess.ID

	ctx := context.Background()
	// 17 MiB streaming log export snapshot
	bigSize := 17 << 20
	bigPayload := bytes.Repeat([]byte("alpha-log-entry-\n"), bigSize/17+1)[:bigSize]
	expRef, err := artSvc.PutLogExportStream(ctx, service.LogExportPutRequest{
		OwnerUserID: "u-alice",
		SessionID:   sessionID,
		Filename:    "中文日志-app.log",
		Format:      "log",
		ContentType: "text/plain; charset=utf-8",
		Scope: map[string]any{
			"source":     "unified",
			"cluster":    "TST-1",
			"namespaces": []string{"ns-a"},
			"query":      `ns:"ns-a" error`,
		},
		WriterFn: func(w io.Writer) error {
			_, e := w.Write(bigPayload)
			return e
		},
	})
	if err != nil {
		t.Fatalf("PutLogExportStream failed: %v", err)
	}

	// Regular tool_output / Bash archive MUST NOT be downloadable via log-exports route
	bashRef, err := artSvc.PutArtifact(ctx, service.ArtifactPutRequest{
		OwnerUserID: "u-alice", SessionID: sessionID, SourceTool: "Bash", Content: "secret bash output",
	})
	if err != nil {
		t.Fatal(err)
	}

	perms := map[string][]string{
		"r-viewer": {"agent.chat", "log.read"},
		"r-nolog":  {"agent.chat"},
	}
	aliceReadonly := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-viewer", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"}}},
		perms,
	)
	aliceNoLog := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-nolog", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		perms,
	)
	bob := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-bob", Username: "bob", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-viewer", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"}}},
		perms,
	)

	var currentP *store.Principal
	r := gin.New()
	r.Use(middle.Cors())
	r.Use(func(c *gin.Context) {
		if currentP != nil {
			middle.SetPrincipal(c, currentP)
		}
		c.Next()
	})
	r.Use(middle.PlatformAuditMiddleware())
	r.GET("/api/agent/sessions/:id/log-exports/:refId/download", Agent.DownloadAgentLogExport)

	// 1. Readonly user WITH agent.chat + log.read downloads full 17 MiB stream with security headers
	currentP = aliceReadonly
	req := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/"+expRef.RefID+"/download", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for readonly user, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != bigSize || !bytes.Equal(rec.Body.Bytes(), bigPayload) {
		t.Fatalf("streamed body size mismatch: got=%d want=%d", rec.Body.Len(), bigSize)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("expected Content-Type text/plain; charset=utf-8 after middle.Cors(), got %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=") {
		t.Fatalf("expected RFC 5987 attachment Content-Disposition, got %q", cd)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options: nosniff")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing Cache-Control: no-store")
	}
	totalPA, itemsPA := service.PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: sessionID, Page: 1, PageSize: 10})
	if totalPA < 1 || len(itemsPA) < 1 || itemsPA[0].SessionID != sessionID || itemsPA[0].Actor != "alice" || itemsPA[0].Kind != "LogExport" {
		t.Fatalf("expected PlatformAudit download entry with SessionID=%s, got total=%d items=%+v", sessionID, totalPA, itemsPA)
	}

	// 2. Bash / tool_output ref rejected with 403
	reqBash := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/"+bashRef.RefID+"/download", nil)
	recBash := httptest.NewRecorder()
	r.ServeHTTP(recBash, reqBash)
	if recBash.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for tool_output/Bash ref, got %d", recBash.Code)
	}

	// 3. Cross-user rejected with 403
	currentP = bob
	reqBob := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/"+expRef.RefID+"/download", nil)
	recBob := httptest.NewRecorder()
	r.ServeHTTP(recBob, reqBob)
	if recBob.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user, got %d", recBob.Code)
	}

	// 4. Revoked log.read rejected with 403
	currentP = aliceNoLog
	reqNoLog := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/"+expRef.RefID+"/download", nil)
	recNoLog := httptest.NewRecorder()
	r.ServeHTTP(recNoLog, reqNoLog)
	if recNoLog.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when log.read revoked, got %d", recNoLog.Code)
	}

	// 5. Missing ref returns 404
	currentP = aliceReadonly
	reqMissing := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/art_doesnotexist1/download", nil)
	recMissing := httptest.NewRecorder()
	r.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing ref, got %d", recMissing.Code)
	}

	t.Run("reject old unredacted snapshots when policy changes", func(t *testing.T) {
		t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", "true")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, req.URL.Path, nil))
		if resp.Code != http.StatusForbidden || resp.Body.Len() >= bigSize {
			t.Fatalf("unredacted download status=%d len=%d", resp.Code, resp.Body.Len())
		}
	})
	for _, mode := range []string{"cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			slow := &slowLogExportStore{}
			if mode == "deadline" {
				var stop context.CancelFunc
				parent, stop = context.WithTimeout(parent, 100*time.Millisecond)
				defer stop()
			} else {
				slow.onRead = cancel
			}
			service.Agent.Artifacts = service.NewAgentArtifactService(service.Agent, nil, slow, t.TempDir())
			defer func() { service.Agent.Artifacts = artSvc }()
			ref, err := service.Agent.Artifacts.PutLogExportStream(t.Context(), service.LogExportPutRequest{
				SessionID: sessionID,
				Scope:     map[string]any{"source": "unified", "cluster": "TST-1", "query": `ns:"ns-a"`},
				WriterFn:  func(w io.Writer) error { _, err := io.WriteString(w, "never copied"); return err },
			})
			if err != nil {
				t.Fatal(err)
			}
			url := "/api/agent/sessions/" + sessionID + "/log-exports/" + ref.RefID + "/download"
			resp := httptest.NewRecorder()
			start := time.Now()
			r.ServeHTTP(resp, httptest.NewRequestWithContext(parent, http.MethodGet, url, nil))
			if slow.deadline.IsZero() || slow.deadline.After(start.Add(service.LogExportTimeout+time.Second)) {
				t.Errorf("missing or unbounded storage deadline: %v", slow.deadline)
			}
			if !slow.closed || time.Since(start) > time.Second || strings.Contains(resp.Body.String(), "never copied") {
				t.Errorf("cancelled reader closed=%t, took %s, response %q", slow.closed, time.Since(start), resp.Body.String())
			}
			if mode == "deadline" && (resp.Code != http.StatusGatewayTimeout || resp.Header().Get("Content-Disposition") != "") {
				t.Errorf("expected 504 before any bytes, got %d with %v", resp.Code, resp.Header())
			}
		})
	}

	// 6. Deleted session returns 410
	sessStore.Delete(sessionID)
	reqDel := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessionID+"/log-exports/"+expRef.RefID+"/download", nil)
	recDel := httptest.NewRecorder()
	r.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusGone {
		t.Fatalf("expected 410 for deleted session, got %d", recDel.Code)
	}
}

type slowLogExportStore struct {
	service.ArtifactBlobStore
	deadline time.Time
	onRead   func()
	closed   bool
}

func (s *slowLogExportStore) PutStream(_ context.Context, _ string, r io.Reader, _ int64, _ string) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func (s *slowLogExportStore) OpenStream(ctx context.Context, _ string) (io.ReadCloser, int64, error) {
	s.deadline, _ = ctx.Deadline()
	return &slowLogExportReader{store: s, stop: make(chan struct{})}, 12, nil
}

type slowLogExportReader struct {
	store *slowLogExportStore
	stop  chan struct{}
}

func (r *slowLogExportReader) Read(p []byte) (int, error) {
	if r.store.onRead != nil {
		r.store.onRead()
	}
	select {
	case <-r.stop:
		return 0, io.ErrClosedPipe
	case <-time.After(1500 * time.Millisecond):
		return copy(p, "never copied"), io.EOF
	}
}

func (r *slowLogExportReader) Close() error {
	r.store.closed = true
	close(r.stop)
	return nil
}

type logExportDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *logExportDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestAgentLogExportWriteDeadline(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/agent/sessions/session1/log-exports/ref1/download":        true,
		"/api/k8s/logs/export?cluster=c1&q=%40kubea-live-v1%3Aart_aabb": true,
		"/api/k8s/logs/export?q=normal":                                 false,
		"/api/agent/chat":                                               false,
	} {
		resp := &logExportDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		handler := WithAgentLogExportWriteDeadline(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !want {
				if !resp.deadline.IsZero() {
					t.Error("changed deadline for another route")
				}
			} else if resp.deadline.IsZero() || time.Until(resp.deadline) > service.LogExportTimeout {
				t.Errorf("download deadline=%v", resp.deadline)
			}
		}))
		handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
	}
}
