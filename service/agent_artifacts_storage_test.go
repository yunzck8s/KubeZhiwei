package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type artifactUploadProbe struct {
	*fakeMarketS3Client
	size int64
	opts minio.PutObjectOptions
}

func (p *artifactUploadProbe) PutObject(ctx context.Context, bucket, key string, r io.Reader, size int64, opts minio.PutObjectOptions) (minio.UploadInfo, error) {
	p.size, p.opts = size, opts
	return p.fakeMarketS3Client.PutObject(ctx, bucket, key, r, size, opts)
}

func TestAgentArtifactS3StreamPartSize(t *testing.T) {
	probe := &artifactUploadProbe{fakeMarketS3Client: newFakeMarketS3Client()}
	bs := &s3ArtifactBlobStore{s3: NewMarketS3ServiceWithClient(probe, DefaultAgentArtifactsS3Bucket)}
	if err := bs.PutStream(t.Context(), "test.log", strings.NewReader("ok"), -1, "text/plain"); err != nil {
		t.Fatal(err)
	}
	_, part, _, err := minio.OptimalPartInfo(probe.size, probe.opts.PartSize)
	if err != nil || probe.size != -1 || part != 8<<20 || probe.opts.ContentType != "text/plain" {
		t.Errorf("size=%d, actual SDK part size=%d, content type=%q, err=%v", probe.size, part, probe.opts.ContentType, err)
	}
	if err := bs.Put(t.Context(), "test.txt", []byte("ok")); err != nil || probe.size != 2 || probe.opts.PartSize != 0 {
		t.Fatalf("known length: size=%d, part size=%d, err=%v", probe.size, probe.opts.PartSize, err)
	}
}

func newArtifactStorageTest(t *testing.T) (*AgentArtifactService, string) {
	t.Helper()
	prevMinIO, prevHA := MinIO, GetHARuntime()
	t.Cleanup(func() {
		MinIO = prevMinIO
		SetHARuntime(prevHA)
	})
	MinIO = nil
	SetHARuntime(nil)
	t.Setenv("KUBEA_AGENT_ARTIFACTS_S3_BUCKET", DefaultAgentArtifactsS3Bucket)
	dir := t.TempDir()
	return NewAgentArtifactService(nil, nil, nil, dir), dir
}

func attachArtifactTestS3(t *testing.T, s *AgentArtifactService, endpoint string, client MarketS3Client) ArtifactBlobStore {
	t.Helper()
	raw, err := minio.New(endpoint, &minio.Options{})
	if err != nil {
		t.Fatal(err)
	}
	MinIO = &MinIOService{client: raw, configured: true}
	bs := s.activeBlobStore().(*s3ArtifactBlobStore)
	bs.s3.client = client
	return bs
}

func putArtifactTestPair(t *testing.T, s *AgentArtifactService) []store.AgentArtifactRefRecord {
	t.Helper()
	scope := map[string]any{"cluster": "c1", "_artifact_backend": "local"}
	exp, err := s.PutLogExportStream(t.Context(), LogExportPutRequest{
		SessionID: "s-reload", Scope: scope, Format: "jsonl",
		WriterFn: func(w io.Writer) error {
			_, err := io.WriteString(w, "snapshot")
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tool, err := s.PutArtifact(t.Context(), ArtifactPutRequest{
		SessionID: "s-reload", SourceTool: "query_logs", Scope: scope, Content: "tool",
	})
	if err != nil {
		t.Fatal(err)
	}
	return []store.AgentArtifactRefRecord{s.refs[exp.RefID], s.refs[tool.RefID]}
}

func checkArtifactTestPair(t *testing.T, s *AgentArtifactService, refs []store.AgentArtifactRefRecord) {
	t.Helper()
	opened, err := s.OpenLogExportStream(t.Context(), refs[0].SessionID, refs[0].RefID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(opened.Reader)
	_ = opened.Reader.Close()
	if err != nil || string(body) != "snapshot" {
		t.Fatalf("snapshot=%q err=%v", body, err)
	}
	ref, err := s.getRefRecord(t.Context(), refs[1].RefID)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := s.verifiedArtifact(t.Context(), ref); err != nil || string(data) != "tool" {
		t.Fatalf("tool=%q err=%v", data, err)
	}
}

func TestAgentArtifactS3ReloadPreservesIndexAndOtherBackend(t *testing.T) {
	s, dir := newArtifactStorageTest(t)
	original := newFakeMarketS3Client()
	source := attachArtifactTestS3(t, s, "127.0.0.1:9001", original)
	refs := putArtifactTestPair(t, s)
	checkArtifactTestPair(t, s, refs)
	expire := func() time.Time { return refs[1].ExpiresAt.Add(time.Hour) }
	MinIO = nil
	if opened, err := s.OpenLogExportStream(t.Context(), "s-reload", refs[0].RefID); err == nil || errors.Is(err, ErrArtifactGone) {
		if opened != nil {
			_ = opened.Reader.Close()
		}
		t.Errorf("disabled S3 should be temporarily unavailable, got %v", err)
	}
	s.nowFn = expire
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 0 || err == nil || len(s.refs) != 2 {
		t.Fatalf("disabled S3: cleaned=%d err=%v index=%d", n, err, len(s.refs))
	}
	s = NewAgentArtifactService(nil, nil, nil, dir)
	other := attachArtifactTestS3(t, s, "127.0.0.1:9002", newFakeMarketS3Client())
	for _, ref := range refs {
		if err := other.Put(t.Context(), ref.StorageKey, []byte("unrelated")); err != nil {
			t.Fatal(err)
		}
	}
	if opened, err := s.OpenLogExportStream(t.Context(), "s-reload", refs[0].RefID); err == nil {
		_ = opened.Reader.Close()
		t.Fatal("opened object at a different endpoint")
	}
	s.nowFn = expire
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 0 || err == nil || len(s.refs) != 2 {
		t.Fatalf("different S3: cleaned=%d err=%v index=%d", n, err, len(s.refs))
	}
	for _, ref := range refs {
		if data, err := other.Get(t.Context(), ref.StorageKey); err != nil || string(data) != "unrelated" {
			t.Fatalf("modified unrelated object %q: %v", data, err)
		}
	}
	attachArtifactTestS3(t, s, "127.0.0.1:9001", original)
	t.Setenv("KUBEA_AGENT_ARTIFACTS_S3_BUCKET", "other-bucket")
	if got := s.activeBlobStore().(*s3ArtifactBlobStore).s3.BucketName(); got != "other-bucket" {
		t.Fatalf("stale bucket %q", got)
	}
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 0 || err == nil || len(s.refs) != 2 {
		t.Fatalf("different bucket: cleaned=%d err=%v index=%d", n, err, len(s.refs))
	}
	t.Setenv("KUBEA_AGENT_ARTIFACTS_S3_BUCKET", DefaultAgentArtifactsS3Bucket)
	attachArtifactTestS3(t, s, "127.0.0.1:9001", original)
	s.nowFn = time.Now
	checkArtifactTestPair(t, s, refs)
	s.nowFn = expire
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 2 || err != nil || len(s.refs) != 0 {
		t.Fatalf("recovered: cleaned=%d err=%v index=%d", n, err, len(s.refs))
	}
	for _, ref := range refs {
		if _, err := source.Get(t.Context(), ref.StorageKey); !errors.Is(err, ErrArtifactGone) {
			t.Fatalf("orphan object: %v", err)
		}
	}
}

func TestAgentArtifactLocalRestartAndLegacyIndex(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "legacy"}[legacy], func(t *testing.T) {
			s, dir := newArtifactStorageTest(t)
			refs := putArtifactTestPair(t, s)
			if legacy {
				for _, ref := range refs {
					ref.ScopeJSON = json.RawMessage(`{"format":"jsonl"}`)
					s.refs[ref.RefID] = ref
				}
				// 旧 standalone 索引沿用公开 JSON 序列化，丢失 StorageKey。
				raw, err := json.Marshal(s.refs)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(s.indexFile, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			s = NewAgentArtifactService(nil, nil, nil, dir)
			attachArtifactTestS3(t, s, "127.0.0.1:9002", newFakeMarketS3Client())
			checkArtifactTestPair(t, s, refs)
			s.nowFn = func() time.Time { return refs[1].ExpiresAt.Add(time.Hour) }
			if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 2 || err != nil {
				t.Fatalf("cleaned=%d err=%v", n, err)
			}
			for _, ref := range refs {
				if _, err := s.autoBlobStore.Get(t.Context(), ref.StorageKey); !errors.Is(err, ErrArtifactGone) {
					t.Fatalf("local object not removed: %v", err)
				}
			}
		})
	}
}

func TestAgentArtifactLegacyGCRequiresMatchingContent(t *testing.T) {
	s, _ := newArtifactStorageTest(t)
	source := attachArtifactTestS3(t, s, "127.0.0.1:9001", newFakeMarketS3Client())
	refs := putArtifactTestPair(t, s)
	for _, ref := range refs {
		ref.ScopeJSON = json.RawMessage("{}")
		ref.ExpiresAt = ref.CreatedAt
		s.refs[ref.RefID] = ref
	}
	other := attachArtifactTestS3(t, s, "127.0.0.1:9002", newFakeMarketS3Client())
	if err := other.Put(t.Context(), refs[0].StorageKey, []byte("unrelated")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 0 || err == nil || len(s.refs) != 2 {
		t.Fatalf("legacy mismatched or missing: cleaned=%d err=%v index=%d", n, err, len(s.refs))
	}
	if _, err := other.Get(t.Context(), refs[0].StorageKey); err != nil {
		t.Fatalf("deleted unrelated object: %v", err)
	}
	attachArtifactTestS3(t, s, "127.0.0.1:9001", source.(*s3ArtifactBlobStore).s3.client)
	if n, err := s.GCExpiredAndRevoked(t.Context(), 10); n != 2 || err != nil {
		t.Fatalf("recovered: cleaned=%d err=%v", n, err)
	}
}

func TestAgentArtifactHALocalGCRequiresOriginalRoot(t *testing.T) {
	source, _ := newArtifactStorageTest(t)
	SetHARuntime(&HARuntime{HAEnabled: true})
	tool, err := source.PutArtifact(t.Context(), ArtifactPutRequest{
		SessionID: "s-local", SourceTool: "query_logs", Content: "original",
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := source.refs[tool.RefID]
	ref.ExpiresAt = ref.CreatedAt
	other := NewAgentArtifactService(nil, nil, nil, t.TempDir())
	other.refs[ref.RefID] = ref
	if n, err := other.GCExpiredAndRevoked(t.Context(), 10); n != 0 || !errors.Is(err, ErrArtifactStorageUnavailable) || len(other.refs) != 1 {
		t.Fatalf("another local root reclaimed a remote ref: cleaned=%d err=%v index=%d", n, err, len(other.refs))
	}
	source.refs[ref.RefID] = ref
	if n, err := source.GCExpiredAndRevoked(t.Context(), 10); n != 1 || err != nil {
		t.Fatalf("original local root: cleaned=%d err=%v", n, err)
	}
}

func TestAgentArtifactLeaderMaintenanceGC(t *testing.T) {
	s, _ := newArtifactStorageTest(t)
	refs := putArtifactTestPair(t, s)
	s.nowFn = func() time.Time { return refs[1].ExpiresAt.Add(time.Hour) }
	prev := Agent
	Agent = &AgentService{Artifacts: s}
	t.Cleanup(func() { Agent = prev })
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewHALeaderManager(&config.AppConfig{}, nil, HALeaderHooks{}).runLeaderMaintenanceLoop(ctx)
	}()
	for ctx.Err() == nil {
		if _, err := s.getRefRecord(ctx, refs[0].RefID); errors.Is(err, store.ErrNotFound) {
			cancel()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	<-done
	if len(s.refs) != 0 {
		t.Fatalf("maintenance left %d expired refs", len(s.refs))
	}
}

func TestS3RustFSAgentArtifactStream(t *testing.T) {
	endpoint := strings.TrimSpace(os.Getenv("KUBEA_TEST_S3_ENDPOINT"))
	if endpoint == "" {
		t.Skip("KUBEA_TEST_S3_ENDPOINT not set")
	}
	s, dir := newArtifactStorageTest(t)
	t.Setenv("KUBEA_AGENT_ARTIFACTS_S3_BUCKET", firstNonEmptyString(os.Getenv("KUBEA_TEST_S3_BUCKET"), "kubea-it-dumps"))
	host, secure := parseS3Endpoint(endpoint, false)
	raw, err := minio.New(host, &minio.Options{
		Creds: credentials.NewStaticV4(
			firstNonEmptyString(os.Getenv("KUBEA_TEST_S3_ACCESS_KEY"), "rustfsadmin"),
			firstNonEmptyString(os.Getenv("KUBEA_TEST_S3_SECRET_KEY"), "rustfsadmin123"), ""),
		Region: "us-east-1", Secure: secure,
	})
	if err != nil {
		t.Fatal(err)
	}
	MinIO = &MinIOService{client: raw, configured: true}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	ref, err := s.PutLogExportStream(ctx, LogExportPutRequest{
		SessionID: "it-stream",
		WriterFn: func(w io.Writer) error {
			chunk := strings.Repeat("0123456789abcdef", 1<<12)
			for i := 0; i < 144; i++ {
				if _, err := io.WriteString(w, chunk); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	key := s.refs[ref.RefID].StorageKey
	bs := s.activeBlobStore()
	defer deleteArtifactBlobBounded(bs, key)
	s = NewAgentArtifactService(nil, nil, nil, dir)
	opened, err := s.OpenLogExportStream(ctx, "it-stream", ref.RefID)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, opened.Reader)
	_ = opened.Reader.Close()
	if err != nil || n != 9<<20 {
		t.Fatalf("multipart download bytes=%d err=%v", n, err)
	}
	s.nowFn = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if cleaned, err := s.GCExpiredAndRevoked(ctx, 10); err != nil || cleaned != 1 {
		t.Fatalf("cleaned=%d err=%v", cleaned, err)
	}
	if _, err := bs.(*s3ArtifactBlobStore).s3.client.StatObject(ctx, effectiveAgentArtifactsS3Bucket(), key); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected missing S3 object after GC, got %v", err)
	}
}
