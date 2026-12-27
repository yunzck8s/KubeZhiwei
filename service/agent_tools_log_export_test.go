package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/minio/minio-go/v7"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestAgentArtifactBlobStore_StreamOver16MiBAndHotReload(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 1. Local streaming > 16 MiB (17 MiB) with zero truncation
	bigSize := 17 << 20
	bigPayload := bytes.Repeat([]byte("0123456789abcdef\n"), bigSize/17+1)[:bigSize]
	localStore := newLocalArtifactBlobStore(filepath.Join(dir, "agent-artifacts"))
	if err := localStore.PutStream(ctx, "agent-artifacts/s1/log-exports/big.log", bytes.NewReader(bigPayload), -1, "text/plain; charset=utf-8"); err != nil {
		t.Fatalf("local PutStream failed: %v", err)
	}
	rc, size, err := localStore.OpenStream(ctx, "agent-artifacts/s1/log-exports/big.log")
	if err != nil {
		t.Fatalf("local OpenStream failed: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || size != int64(bigSize) || !bytes.Equal(got, bigPayload) {
		t.Fatalf("local OpenStream mismatch: err=%v size=%d gotLen=%d want=%d", err, size, len(got), bigSize)
	}

	// 2. S3 streaming > 16 MiB without MaxAgentArtifactSingleBytes+1 cap
	fakeS3 := newFakeMarketS3Client()
	s3Store := &s3ArtifactBlobStore{
		s3: NewMarketS3ServiceWithClient(fakeS3, DefaultAgentArtifactsS3Bucket),
	}
	if err := s3Store.PutStream(ctx, "agent-artifacts/s1/log-exports/big.log", bytes.NewReader(bigPayload), -1, "text/plain; charset=utf-8"); err != nil {
		t.Fatalf("s3 PutStream failed: %v", err)
	}
	s3RC, s3Size, err := s3Store.OpenStream(ctx, "agent-artifacts/s1/log-exports/big.log")
	if err != nil {
		t.Fatalf("s3 OpenStream failed: %v", err)
	}
	s3Got, err := io.ReadAll(s3RC)
	_ = s3RC.Close()
	if err != nil || s3Size != int64(bigSize) || !bytes.Equal(s3Got, bigPayload) {
		t.Fatalf("s3 OpenStream truncated or mismatched: err=%v size=%d gotLen=%d want=%d", err, s3Size, len(s3Got), bigSize)
	}

	// 3. activeBlobStore() dynamically resolves MinIO.RawClient() hot-reload
	savedMinIO := MinIO
	t.Cleanup(func() { MinIO = savedMinIO })
	MinIO = nil

	artSvc := NewAgentArtifactService(&AgentService{}, nil, nil, dir)
	if _, ok := artSvc.activeBlobStore().(*localArtifactBlobStore); !ok {
		t.Fatalf("expected localArtifactBlobStore when MinIO is nil, got %T", artSvc.activeBlobStore())
	}

	clientA, err := minio.New("127.0.0.1:9001", &minio.Options{})
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := minio.New("127.0.0.1:9002", &minio.Options{})
	if err != nil {
		t.Fatal(err)
	}
	MinIO = &MinIOService{client: clientA, configured: true}
	bsA, ok := artSvc.activeBlobStore().(*s3ArtifactBlobStore)
	if !ok || bsA.s3.client.(*minioMarketS3Adapter).client != clientA {
		t.Fatalf("expected activeBlobStore to switch to clientA after hot-reload")
	}
	MinIO = &MinIOService{client: clientB, configured: true}
	bsB, ok := artSvc.activeBlobStore().(*s3ArtifactBlobStore)
	if !ok || bsB.s3.client.(*minioMarketS3Adapter).client != clientB {
		t.Fatalf("expected activeBlobStore to switch to clientB after second hot-reload")
	}
}

func TestAgentLogExport_IsolatedQuotaByteLimitSHAAndKindGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	savedHA := GetHARuntime()
	savedMinIO := MinIO
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		MinIO = savedMinIO
	})
	SetHARuntime(nil)
	MinIO = nil

	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessStore.sessions["s-iso"] = &AgentSession{ID: "s-iso", OwnerUserID: "u-alice", SourceCluster: "TST-1"}
	artSvc := NewAgentArtifactService(&AgentService{Sessions: sessStore}, nil, nil, dir)
	artSvc.quota = 500
	artSvc.logExportQuota = 2000

	// 1. tool_output stays isolated from log_export quota bucket
	toolRef, err := artSvc.PutArtifact(ctx, ArtifactPutRequest{
		OwnerUserID: "u-alice", SessionID: "s-iso", SourceTool: "Bash", Content: strings.Repeat("a", 400),
	})
	if err != nil {
		t.Fatalf("PutArtifact failed: %v", err)
	}
	exp1, err := artSvc.PutLogExportStream(ctx, LogExportPutRequest{
		SessionID: "s-iso", Filename: "exp1.log", Format: "log",
		Scope: map[string]any{"source": "unified", "cluster": "TST-1", "all_namespaces": true, "query": ""},
		WriterFn: func(w io.Writer) error {
			_, e := io.WriteString(w, strings.Repeat("log line\n", 100)) // 900 bytes (> tool_output quota 500)
			return e
		},
	})
	if err != nil {
		t.Fatalf("PutLogExportStream exp1 failed: %v", err)
	}
	if _, err := artSvc.getRefRecord(ctx, toolRef.RefID); err != nil {
		t.Fatalf("tool_output ref should exist: %v", err)
	}
	if r, _ := artSvc.getRefRecord(ctx, toolRef.RefID); r.RevokedAt != nil {
		t.Fatalf("log_export write MUST NOT evict tool_output artifacts")
	}

	// Second log_export (1300 bytes) evicts exp1 (900 bytes), NOT tool_output
	exp2, err := artSvc.PutLogExportStream(ctx, LogExportPutRequest{
		SessionID: "s-iso", Filename: "exp2.log", Format: "log",
		Scope: map[string]any{"source": "unified", "cluster": "TST-1", "all_namespaces": true, "query": ""},
		WriterFn: func(w io.Writer) error {
			_, e := io.WriteString(w, strings.Repeat("z", 1300))
			return e
		},
	})
	if err != nil {
		t.Fatalf("PutLogExportStream exp2 failed: %v", err)
	}
	if r1, _ := artSvc.getRefRecord(ctx, exp1.RefID); r1.RevokedAt == nil {
		t.Fatalf("expected exp1 to be evicted within log_export quota bucket")
	}
	if rt, _ := artSvc.getRefRecord(ctx, toolRef.RefID); rt.RevokedAt != nil {
		t.Fatalf("tool_output must remain untouched after log_export eviction")
	}

	// 2. OpenLogExportStream MUST reject non-log_export refs (Bash / tool_output)
	if _, err := artSvc.OpenLogExportStream(ctx, "s-iso", toolRef.RefID); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("expected ErrArtifactForbidden when opening tool_output via OpenLogExportStream, got %v", err)
	}

	// 3. Byte-limit capping stops cleanly at newline boundary
	capped, err := artSvc.PutLogExportStream(ctx, LogExportPutRequest{
		SessionID: "s-iso", Filename: "cap.log", Format: "log", MaxBytes: 25,
		Scope: map[string]any{"source": "unified", "cluster": "TST-1", "all_namespaces": true, "query": ""},
		WriterFn: func(w io.Writer) error {
			_, e := io.WriteString(w, "line-one\nline-two\nline-three\nline-four\n")
			return e
		},
	})
	if err != nil {
		t.Fatalf("capped PutLogExportStream failed: %v", err)
	}
	if !capped.TruncatedByByte || !capped.SourceTruncated || capped.ArchivedBytes != 18 {
		t.Fatalf("expected newline-aligned byte cap (18 bytes), got %+v", capped)
	}

	// 4. OpenLogExportStream verifies streaming SHA-256 on EOF
	opened, err := artSvc.OpenLogExportStream(ctx, "s-iso", exp2.RefID)
	if err != nil {
		t.Fatalf("OpenLogExportStream exp2 failed: %v", err)
	}
	data, err := io.ReadAll(opened.Reader)
	_ = opened.Reader.Close()
	if err != nil || len(data) != 1300 {
		t.Fatalf("valid stream read failed: len=%d err=%v", len(data), err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != exp2.SHA256 {
		t.Fatalf("SHA mismatch")
	}
	// Tamper with local file and expect ErrArtifactCorrupted
	ref2, _ := artSvc.getRefRecord(ctx, exp2.RefID)
	targetPath, _ := artSvc.activeBlobStore().(*localArtifactBlobStore).safePath(ref2.StorageKey)
	tampered := append([]byte("X"), data[1:]...)
	if err := os.WriteFile(targetPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	openedBad, err := artSvc.OpenLogExportStream(ctx, "s-iso", exp2.RefID)
	if err != nil {
		t.Fatalf("OpenLogExportStream should open before EOF check: %v", err)
	}
	_, readErr := io.ReadAll(openedBad.Reader)
	_ = openedBad.Reader.Close()
	if !errors.Is(readErr, ErrArtifactCorrupted) {
		t.Fatalf("expected ErrArtifactCorrupted on tampered blob, got %v", readErr)
	}

	// 5. HA-without-S3 guard MUST return ErrLogExportS3RequiredInHA and never write to disk
	SetHARuntime(&HARuntime{HAEnabled: true})
	MinIO = nil
	_, haErr := artSvc.PutLogExportStream(ctx, LogExportPutRequest{
		SessionID: "s-iso", Filename: "ha.log", Format: "log",
		WriterFn: func(w io.Writer) error {
			_, e := io.WriteString(w, "should-not-write")
			return e
		},
	})
	if !errors.Is(haErr, ErrLogExportS3RequiredInHA) {
		t.Fatalf("expected ErrLogExportS3RequiredInHA, got %v", haErr)
	}
}

func TestAuthorizeLogExportDownload_MultiNSAndMiddlewareAndPodLog(t *testing.T) {
	ctx := context.Background()
	perms := map[string][]string{
		"r-ns-a":    {"agent.chat", "log.read"},
		"r-ns-ab":   {"agent.chat", "log.read"},
		"r-obs":     {"agent.chat", "log.read", "monitor.observability.read"},
		"r-pod-a":   {"agent.chat", "pod.log.read"},
		"r-chat":    {"agent.chat"},
		"r-clusall": {"agent.chat", "log.read"},
	}
	userA := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-a", Username: "a", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-ns-a", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"}}},
		perms,
	)
	userAB := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-ab", Username: "ab", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-ns-ab", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a", "ns-b"}}},
		perms,
	)
	userObs := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-obs", Username: "obs", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-obs", ScopeType: store.ScopeCluster, Cluster: "TST-1", AllNamespaces: true}},
		perms,
	)
	userPodA := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-pod", Username: "pod", Status: store.UserStatusActive},
		[]store.UserRoleBinding{{RoleID: "r-pod-a", ScopeType: store.ScopeNamespace, Cluster: "TST-1", Namespaces: []string{"ns-a"}}},
		perms,
	)

	makeRef := func(kind string, meta map[string]any) *store.AgentArtifactRefRecord {
		b, _ := json.Marshal(meta)
		return &store.AgentArtifactRefRecord{RefID: "art_test1", Kind: kind, ScopeJSON: b}
	}

	// Non-log_export denied even for super admin
	super := store.BuildPrincipalFromBindings(
		store.UserSummary{ID: "u-root", Username: "root", Status: store.UserStatusActive, IsSuperAdmin: true},
		nil, nil,
	)
	if err := AuthorizeLogExportDownload(ctx, super, makeRef("tool_output", map[string]any{"source": "unified", "cluster": "TST-1"})); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("expected tool_output denied even for super admin, got %v", err)
	}

	// Multi-NS export requires ALL exported namespaces
	multiNSRef := makeRef(AgentArtifactKindLogExport, map[string]any{
		"source":     "unified",
		"cluster":    "TST-1",
		"namespaces": []string{"ns-a", "ns-b"},
		"query":      `ns:("ns-a" OR "ns-b") error`,
	})
	if err := AuthorizeLogExportDownload(ctx, userAB, multiNSRef); err != nil {
		t.Fatalf("expected userAB allowed for multi-NS export, got %v", err)
	}
	if err := AuthorizeLogExportDownload(ctx, userA, multiNSRef); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("expected userA denied after ns-b revoked, got %v", err)
	}

	// Middleware-included export requires monitor.observability.read
	mwRef := makeRef(AgentArtifactKindLogExport, map[string]any{
		"source":              "unified",
		"cluster":             "TST-1",
		"all_namespaces":      true,
		"middleware_included": true,
		"query":               "source:mw timeout",
	})
	if err := AuthorizeLogExportDownload(ctx, userObs, mwRef); err != nil {
		t.Fatalf("expected userObs allowed for mw export, got %v", err)
	}
	if err := AuthorizeLogExportDownload(ctx, userA, mwRef); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("expected userA denied for mw export, got %v", err)
	}

	// k8s_pod requires pod.log.read on (cluster, namespace)
	podRef := makeRef(AgentArtifactKindLogExport, map[string]any{
		"source":    "k8s_pod",
		"cluster":   "TST-1",
		"namespace": "ns-a",
	})
	if err := AuthorizeLogExportDownload(ctx, userPodA, podRef); err != nil {
		t.Fatalf("expected userPodA allowed for pod export, got %v", err)
	}
	if err := AuthorizeLogExportDownload(ctx, userA, podRef); !errors.Is(err, ErrArtifactForbidden) {
		t.Fatalf("expected userA denied for pod export without pod.log.read, got %v", err)
	}
}

func TestAgentToolExportLogs_UnifiedK8sPodUnattendedAndHAFallback(t *testing.T) {
	dir := t.TempDir()
	savedHA := GetHARuntime()
	savedMinIO := MinIO
	savedLogUnified := LogUnified
	savedK8s := K8s
	savedPA := PlatformAudit
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		MinIO = savedMinIO
		LogUnified = savedLogUnified
		K8s = savedK8s
		PlatformAudit = savedPA
	})

	// Mock VictoriaLogs server returning 2 lines including a secret token
	vlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = fmt.Fprintln(w, `{"_time":"2026-12-25T10:00:01Z","_msg":"boom Authorization: Bearer secret-xyz-123","kubernetes.pod_namespace":"ns-a","kubernetes.pod_name":"web-1","kubernetes.container_name":"app","stream":"stdout"}`)
		_, _ = fmt.Fprintln(w, `{"_time":"2026-12-25T10:00:02Z","_msg":"normal ok","kubernetes.pod_namespace":"ns-a","kubernetes.pod_name":"web-1","kubernetes.container_name":"app","stream":"stdout"}`)
	}))
	defer vlSrv.Close()

	vlCfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendVLogCluster),
		Backends: config.LogBackendsConfig{
			VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlSrv.URL, Timeout: 5},
		},
	}
	LogUnified = NewLogUnifiedService(logTestResolver(vlCfg, fake.NewSimpleClientset()), nil)

	// Mock K8s API server for Pod logs (fake clientset returns static text)
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			if r.URL.Query().Get("previous") != "true" {
				t.Errorf("expected previous=true query param")
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprintln(w, "2026-12-25T10:00:01Z panic: boom Authorization: Bearer k8s-secret-999")
			_, _ = fmt.Fprintln(w, "2026-12-25T10:00:02Z healthy line")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"kind":"Pod","apiVersion":"v1","metadata":{"name":"web-1","namespace":"ns-a"},"spec":{"containers":[{"name":"app"}]}}`)
	}))
	defer k8sSrv.Close()
	k8sClient, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": k8sClient}

	sessStore, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessStore.sessions["s-exp"] = &AgentSession{ID: "s-exp", OwnerUserID: "u-alice", SourceCluster: "TST-1"}
	artSvc := NewAgentArtifactService(&AgentService{Sessions: sessStore}, nil, nil, dir)
	auditPath := filepath.Join(dir, "agent_audit.jsonl")
	agentSvc := &AgentService{
		Sessions:  sessStore,
		Artifacts: artSvc,
		Audit:     NewAgentAuditLog(auditPath),
	}
	PlatformAudit = NewPlatformAuditLog(filepath.Join(dir, "platform_audit.jsonl"))

	SetHARuntime(nil)
	MinIO = nil

	// 1. Unattended modes MUST be rejected
	for _, sc := range []*AgentExecutionScope{
		{UserID: "u-alice", SessionID: "s-exp", SystemKind: AgentSessionKindInvestigate, IsSuperAdmin: true},
		{UserID: "u-alice", SessionID: "s-exp", AuthMode: AgentAuthModeInvestigate, IsSuperAdmin: true},
		{UserID: "u-alice", SessionID: "s-exp", AuthMode: AgentAuthModeSchedule, IsSuperAdmin: true},
		{UserID: "u-alice", SessionID: "s-exp", AuthMode: AgentAuthModeWatch, IsSuperAdmin: true},
		{UserID: "u-alice", SessionID: "s-exp", PermissionMode: "dontAsk", IsSuperAdmin: true},
	} {
		ctx := withAgentExecutionScope(context.Background(), sc)
		res, _, err := agentSvc.toolExportLogs(ctx, nil, agentExportLogsInput{Cluster: "TST-1", Namespace: "ns-a"})
		if err != nil || !res.IsError {
			t.Fatalf("expected unattended scope %+v rejected, got res=%+v err=%v", sc, res, err)
		}
	}

	// 2. Interactive unified export with redact=true
	interactiveScope := &AgentExecutionScope{
		UserID:          "u-alice",
		Actor:           "alice",
		SessionID:       "s-exp",
		TurnID:          "turn-exp-1",
		ClientIP:        "10.2.3.4",
		IsSuperAdmin:    true,
		TargetCluster:   "TST-1",
		AllowedClusters: []string{"TST-1"},
		AllNamespaces:   true,
		ScopeVersion:    AgentScopeVersionV2,
		AuthMode:        AgentAuthModeInteractive,
		PermissionMode:  "auto",
		AllowedMCPTools: []string{"mcp__kubea__export_logs", "mcp__kubea__query_logs", "mcp__kubea__get_pod_logs_k8s"},
	}
	iCtx := WithMCPToolUseID(withAgentExecutionScope(context.Background(), interactiveScope), "tu-exp-1")
	res, _, err := agentSvc.toolExportLogs(iCtx, nil, agentExportLogsInput{
		Cluster:   "TST-1",
		Namespace: "ns-a",
		Format:    "log",
		Filename:  "errors",
		Redact:    true,
	})
	if err != nil || res.IsError {
		t.Fatalf("unified export_logs failed: res=%+v err=%v", res, err)
	}
	// Extract text cleanly using type assertion on mcp.TextContent via JSON round-trip
	rawContent, _ := json.Marshal(res.Content[0])
	var tc struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(rawContent, &tc)
	if len(tc.Text) > 1024 {
		t.Fatalf("export_logs JSON output exceeds 1 KiB: %d bytes", len(tc.Text))
	}
	var out agentExportLogsOutput
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("invalid JSON output %q: %v", tc.Text, err)
	}
	if out.Source != "unified" || out.DownloadMode != "artifact" || out.RefID == "" || out.Rows != 2 || out.Filename != "errors.log" {
		t.Fatalf("unexpected unified output: %+v", out)
	}
	opened, err := artSvc.OpenLogExportStream(context.Background(), "s-exp", out.RefID)
	if err != nil {
		t.Fatalf("OpenLogExportStream failed: %v", err)
	}
	bodyBytes, err := io.ReadAll(opened.Reader)
	_ = opened.Reader.Close()
	if err != nil {
		t.Fatalf("read exported stream failed: %v", err)
	}
	if strings.Contains(string(bodyBytes), "secret-xyz-123") {
		t.Fatalf("redact=true failed to sanitize secret: %s", string(bodyBytes))
	}
	if !strings.Contains(string(bodyBytes), "normal ok") {
		t.Fatalf("exported content missing normal line: %s", string(bodyBytes))
	}

	// 3. Interactive k8s_pod export with previous=true + jsonl + keyword
	t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", "true")
	podRes, _, err := agentSvc.toolExportLogs(WithMCPToolUseID(iCtx, "tu-exp-2"), nil, agentExportLogsInput{
		Cluster:   "TST-1",
		Source:    "k8s_pod",
		Namespace: "ns-a",
		Pod:       "web-1",
		Previous:  true,
		Keyword:   "panic",
		Format:    "jsonl",
		Redact:    false,
	})
	if err != nil || podRes.IsError {
		t.Fatalf("k8s_pod export_logs failed: res=%+v err=%v", podRes, err)
	}
	rawPod, _ := json.Marshal(podRes.Content[0])
	_ = json.Unmarshal(rawPod, &tc)
	var podOut agentExportLogsOutput
	if err := json.Unmarshal([]byte(tc.Text), &podOut); err != nil {
		t.Fatal(err)
	}
	if podOut.Source != "k8s_pod" || podOut.DownloadMode != "artifact" || podOut.Rows != 1 || podOut.Format != "jsonl" {
		t.Fatalf("unexpected k8s_pod output: %+v", podOut)
	}
	podOpened, err := artSvc.OpenLogExportStream(context.Background(), "s-exp", podOut.RefID)
	if err != nil {
		t.Fatal(err)
	}
	podBody, _ := io.ReadAll(podOpened.Reader)
	_ = podOpened.Reader.Close()
	if !json.Valid(podBody) || strings.Contains(string(podBody), "k8s-secret-999") || !strings.Contains(string(podBody), "panic") {
		t.Fatalf("unexpected k8s_pod body: %s", string(podBody))
	}

	// 4. HA-without-S3 fallback: unified -> live_export, k8s_pod -> explicit ERROR
	t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", "false")
	mr, rs := setupP3Miniredis(t)
	SetHARuntime(&HARuntime{HAEnabled: true, Redis: rs})
	MinIO = nil
	liveInput := agentExportLogsInput{
		Cluster: "TST-1", Namespace: "ns-a", Format: "csv", Filename: "live",
		Query: strings.Repeat("告警", 140) + "timeout", Redact: true, Limit: 19, Order: "desc",
		Start: "2026-12-25T10:00:00Z", End: "2026-12-25T10:45:00Z",
	}
	haUniRes, _, err := agentSvc.toolExportLogs(WithMCPToolUseID(iCtx, "tu-exp-3"), nil, liveInput)
	if err != nil || haUniRes.IsError {
		t.Fatalf("expected live_export fallback for unified in HA without S3, got res=%+v err=%v", haUniRes, err)
	}
	rawHAUni, _ := json.Marshal(haUniRes.Content[0])
	_ = json.Unmarshal(rawHAUni, &tc)
	var haOut agentExportLogsOutput
	if err := json.Unmarshal([]byte(tc.Text), &haOut); err != nil {
		t.Fatal(err)
	}
	if haOut.DownloadMode != "live_export" || haOut.LiveExportParams["cluster"] != "TST-1" || haOut.LiveExportParams["format"] != "csv" {
		t.Fatalf("unexpected live_export output: %+v", haOut)
	}
	q, _ := haOut.LiveExportParams["q"].(string)
	if len(tc.Text) > 1024 || strings.Contains(tc.Text, "告警") || !strings.HasPrefix(q, LiveLogExportQueryPrefix) {
		t.Fatalf("expected a short opaque reference, got %q", tc.Text)
	}
	SetHARuntime(&HARuntime{HAEnabled: true, Redis: rs})
	load := func(user, cluster string) (LogExportRequest, error) {
		return ResolveLiveLogExport(iCtx, q, user, cluster)
	}
	req, err := load("u-alice", "TST-1")
	if err != nil || !req.Redact || req.Query != buildUnifiedExportQuery(liveInput) || req.Format != "csv" ||
		req.Limit != 19 || req.Order != "desc" || req.Filename != "live.csv" ||
		req.Start.UTC().Format(time.RFC3339) != liveInput.Start || req.End.UTC().Format(time.RFC3339) != liveInput.End {
		t.Fatalf("lost live export settings: %+v err=%v", req, err)
	}
	if _, err := load("u-bob", "TST-1"); err != ErrLiveLogExportForbidden {
		t.Fatalf("wrong owner: %v", err)
	}
	if _, err := load("u-alice", "TST-2"); err != ErrLiveLogExportForbidden {
		t.Fatalf("wrong cluster: %v", err)
	}
	mr.FastForward(8 * 24 * time.Hour)
	if _, err := load("u-alice", "TST-1"); err != ErrLiveLogExportExpired {
		t.Fatalf("expired reference: %v", err)
	}

	haPodRes, _, err := agentSvc.toolExportLogs(WithMCPToolUseID(iCtx, "tu-exp-4"), nil, agentExportLogsInput{
		Cluster: "TST-1", Source: "k8s_pod", Namespace: "ns-a", Pod: "web-1",
	})
	if err != nil || !haPodRes.IsError {
		t.Fatalf("expected explicit ERROR for k8s_pod in HA without S3, got res=%+v err=%v", haPodRes, err)
	}

	SetHARuntime(&HARuntime{HAEnabled: true})
	if failed, _, err := agentSvc.toolExportLogs(WithMCPToolUseID(iCtx, "tu-exp-5"), nil, liveInput); err != nil || !failed.IsError {
		t.Fatalf("live fallback without shared storage must fail: %v", err)
	}
	// 5. Pi records failures in AgentAudit. Go records all authorized attempts in PlatformAudit.
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil || !strings.Contains(string(auditBytes), "mcp__kubea__export_logs") ||
		!strings.Contains(string(auditBytes), `"actor_type":"human_via_ai"`) ||
		!strings.Contains(string(auditBytes), `"via_agent":true`) ||
		!strings.Contains(string(auditBytes), `"turn_id":"turn-exp-1"`) ||
		!strings.Contains(string(auditBytes), `"tool_use_id":"tu-exp-1"`) {
		t.Fatalf("expected AgentAudit to record attributed mcp__kubea__export_logs, err=%v body=%s", err, string(auditBytes))
	}
	paTotal, paItems := PlatformAudit.ListWithFilter(store.AuditPlatformFilter{SessionID: "s-exp", Page: 1, PageSize: 10})
	if paTotal != 5 || len(paItems) != 5 {
		t.Fatalf("expected PlatformAudit entries for s-exp, got total=%d", paTotal)
	}
	for i, id := range []string{"tu-exp-1", "tu-exp-2", "tu-exp-3", "tu-exp-4", "tu-exp-5"} {
		want := 1
		if i >= 3 {
			want = 0
		}
		if strings.Count(string(auditBytes), `"tool_use_id":"`+id+`"`) != want {
			t.Fatalf("expected %d Go AgentAudit for %s, got %s", want, id, auditBytes)
		}
		seen := 0
		for _, pe := range paItems {
			if pe.ToolUseID == id {
				if (pe.Status >= 400) != (i >= 3) {
					t.Fatalf("wrong audit outcome for %s: %d", id, pe.Status)
				}
				seen++
			}
		}
		if seen != 1 {
			t.Fatalf("expected one platform audit for %s, got %d", id, seen)
		}
	}
	pe := paItems[0]
	if pe.Actor != "alice" || pe.ActorType != AuditActorTypeHumanViaAI || !pe.ViaAgent ||
		pe.SessionID != "s-exp" || pe.TurnID != "turn-exp-1" ||
		pe.ToolName != "mcp__kubea__export_logs" {
		t.Fatalf("unexpected PlatformAudit attribution for export_logs: %+v", pe)
	}
}
