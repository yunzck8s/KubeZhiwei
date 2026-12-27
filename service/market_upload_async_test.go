package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	v1empty "github.com/google/go-containerregistry/pkg/v1/empty"
	v1mutate "github.com/google/go-containerregistry/pkg/v1/mutate"
	v1tarball "github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"
	"github.com/ulikunitz/xz"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type countingMarketS3Client struct {
	*fakeMarketS3Client
	cntMu       sync.Mutex
	putCalls    map[string]int
	getCalls    map[string]int
	removeCalls map[string]int
}

func newCountingMarketS3Client() *countingMarketS3Client {
	return &countingMarketS3Client{
		fakeMarketS3Client: newFakeMarketS3Client(),
		putCalls:           make(map[string]int),
		getCalls:           make(map[string]int),
		removeCalls:        make(map[string]int),
	}
}

func (c *countingMarketS3Client) PutObject(ctx context.Context, bucketName, objectName string, reader io.Reader, objectSize int64, opts minio.PutObjectOptions) (minio.UploadInfo, error) {
	c.cntMu.Lock()
	c.putCalls[objectName]++
	c.cntMu.Unlock()
	return c.fakeMarketS3Client.PutObject(ctx, bucketName, objectName, reader, objectSize, opts)
}

func (c *countingMarketS3Client) GetObjectStream(ctx context.Context, bucketName, objectName string, opts minio.GetObjectOptions) (io.ReadSeekCloser, minio.ObjectInfo, error) {
	c.cntMu.Lock()
	c.getCalls[objectName]++
	c.cntMu.Unlock()
	return c.fakeMarketS3Client.GetObjectStream(ctx, bucketName, objectName, opts)
}

func (c *countingMarketS3Client) RemoveObject(ctx context.Context, bucketName, objectName string, opts minio.RemoveObjectOptions) error {
	c.cntMu.Lock()
	c.removeCalls[objectName]++
	c.cntMu.Unlock()
	return c.fakeMarketS3Client.RemoveObject(ctx, bucketName, objectName, opts)
}

func (c *countingMarketS3Client) resetCounts() {
	c.cntMu.Lock()
	defer c.cntMu.Unlock()
	c.putCalls = make(map[string]int)
	c.getCalls = make(map[string]int)
	c.removeCalls = make(map[string]int)
}

func (c *countingMarketS3Client) getCount(key string) int {
	c.cntMu.Lock()
	defer c.cntMu.Unlock()
	return c.getCalls[key]
}

func (c *countingMarketS3Client) putCount(key string) int {
	c.cntMu.Lock()
	defer c.cntMu.Unlock()
	return c.putCalls[key]
}

func (c *countingMarketS3Client) removeCount(key string) int {
	c.cntMu.Lock()
	defer c.cntMu.Unlock()
	return c.removeCalls[key]
}

func writeTestMultiImageTar(t *testing.T, tarPath string, refs []string) map[string]string {
	t.Helper()
	tagMap := make(map[name.Tag]v1.Image, len(refs))
	digests := make(map[string]string, len(refs))
	for _, ref := range refs {
		img := v1empty.Image
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Fatalf("config file: %v", err)
		}
		cfg.Architecture = "amd64"
		cfg.OS = "linux"
		if cfg.Config.Labels == nil {
			cfg.Config.Labels = make(map[string]string)
		}
		cfg.Config.Labels["kubea.test.ref"] = ref
		img, err = v1mutate.ConfigFile(img, cfg)
		if err != nil {
			t.Fatalf("mutate config: %v", err)
		}
		tag, err := name.NewTag(ref, name.WeakValidation)
		if err != nil {
			t.Fatalf("new tag %s: %v", ref, err)
		}
		tagMap[tag] = img
		d, err := img.Digest()
		if err != nil {
			t.Fatalf("digest %s: %v", ref, err)
		}
		digests[ref] = d.String()
	}
	if err := v1tarball.MultiWriteToFile(tarPath, tagMap); err != nil {
		t.Fatalf("MultiWriteToFile: %v", err)
	}
	return digests
}

func buildMultiImageBundleFile(t *testing.T, chartVer string, useXZ bool) (bundlePath string, size int64, shaHex string, tarSHA string) {
	t.Helper()
	dir := t.TempDir()
	imgTar := filepath.Join(dir, "stack-images.tar")
	refs := []string{
		"harbor.example.com/middle/svc-a:1.0.0",
		"harbor.example.com/middle/svc-b:1.0.0",
		"harbor.example.com/middle/svc-c:1.0.0",
	}
	writeTestMultiImageTar(t, imgTar, refs)
	imgBytes, err := os.ReadFile(imgTar)
	if err != nil {
		t.Fatal(err)
	}
	rawSum := sha256.Sum256(imgBytes)
	tarSHA = hex.EncodeToString(rawSum[:])

	entries := []tarEntrySpec{
		{name: "demo/Chart.yaml", body: "apiVersion: v2\nname: multi-img-app\nversion: " + chartVer + "\nappVersion: " + chartVer + "\ndescription: Multi image demo\n"},
		{name: "demo/values.yaml", body: "replicaCount: 1\n"},
		{name: "demo/templates/cm.yaml", body: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "demo/images/stack-images.tar", body: string(imgBytes)},
	}
	if useXZ {
		bundlePath = filepath.Join(dir, "multi-img-"+chartVer+".tar.xz")
		rawTar := buildTestTarBytes(t, entries)
		f, err := os.Create(bundlePath)
		if err != nil {
			t.Fatal(err)
		}
		xw, err := xz.NewWriter(f)
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := xw.Write(rawTar); err != nil {
			_ = xw.Close()
			_ = f.Close()
			t.Fatal(err)
		}
		if err := xw.Close(); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		bundlePath = filepath.Join(dir, "multi-img-"+chartVer+".tar.gz")
		writeTestTarGZ(t, bundlePath, entries)
	}
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return bundlePath, int64(len(raw)), hex.EncodeToString(sum[:]), tarSHA
}

func TestMarketUpload_MultiImageTarS3DeduplicationAndDeleteApp(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	cntS3 := newCountingMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(cntS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	bundlePath, size, shaHex, tarSHA := buildMultiImageBundleFile(t, "1.0.0", false)
	res, err := svc.ProcessUploadedArchive(ctx, bundlePath, "multi-img-1.0.0.tar.gz", size, shaHex, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("ProcessUploadedArchive failed: %v", err)
	}
	if len(res.Images) != 3 {
		t.Fatalf("expected 3 image artifacts, got %d", len(res.Images))
	}

	wantKey, err := BuildImageArchiveObjectKey(res.AppID, tarSHA)
	if err != nil {
		t.Fatalf("BuildImageArchiveObjectKey failed: %v", err)
	}
	if got := cntS3.putCount(wantKey); got != 1 {
		t.Fatalf("expected S3 PutObject called ONCE for %s, got %d", wantKey, got)
	}

	_, allArts := svc.listAppChartsAndImages(ctx, res.AppID)
	if len(allArts) != 3 {
		t.Fatalf("expected 3 persisted MarketImageArtifact records, got %d", len(allArts))
	}
	for _, a := range allArts {
		if a.TarObjectKey != wantKey {
			t.Fatalf("expected shared TarObjectKey %q, got %q", wantKey, a.TarObjectKey)
		}
	}

	cntS3.resetCounts()
	if err := svc.DeleteApp(ctx, res.AppID, true); err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	if got := cntS3.removeCount(wantKey); got != 1 {
		t.Fatalf("expected DeleteApp to delete shared TarObjectKey %s ONCE, got %d", wantKey, got)
	}
}

func TestMarketUpload_ChunkedSinglePassAndAsyncLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	cntS3 := newCountingMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(cntS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	// 1. .tar.xz chunked upload + single-pass S3 read (only 1 GetObject during sync complete)
	xzPath, xzSize, xzSHA, _ := buildMultiImageBundleFile(t, "1.1.0", true)
	xzBytes, err := os.ReadFile(xzPath)
	if err != nil {
		t.Fatal(err)
	}
	sessSync, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{
		FileName: "multi-img-1.1.0.tar.xz", TotalSize: xzSize, PartSize: minChunkPartSize, SHA256: xzSHA,
	}, "tester")
	if err != nil {
		t.Fatalf("InitChunkedUpload(.tar.xz) failed: %v", err)
	}
	gotSess, err := svc.GetChunkedUploadSession(ctx, sessSync.ID)
	if err != nil || gotSess.ID != sessSync.ID || gotSess.UploadedParts == nil {
		t.Fatalf("GetChunkedUploadSession failed: sess=%+v err=%v", gotSess, err)
	}
	partRes, err := svc.UploadChunkPart(ctx, sessSync.ID, 1, bytes.NewReader(xzBytes), xzSize)
	if err != nil {
		t.Fatalf("UploadChunkPart failed: %v", err)
	}
	cntS3.resetCounts()
	syncMode := false
	syncRes, accepted, err := svc.CompleteChunkedUploadWithAsync(ctx, sessSync.ID, xzSHA, false, &syncMode, []MarketChunkPartCheck{{PartNum: 1, ETag: partRes.ETag}}, "tester")
	if err != nil || accepted || syncRes == nil || syncRes.Status != "ready" {
		t.Fatalf("sync CompleteChunkedUploadWithAsync failed: res=%+v accepted=%v err=%v", syncRes, accepted, err)
	}
	if gets := cntS3.getCount(sessSync.TargetObjectKey); gets != 1 {
		t.Fatalf("expected single-pass S3 GetObject=1 on %s, got %d", sessSync.TargetObjectKey, gets)
	}

	// 2. Async mode (async=true) returns accepted=true, status="parsing", completes to status="ready"
	gzPath, gzSize, gzSHA, _ := buildMultiImageBundleFile(t, "1.2.0", false)
	gzBytes, err := os.ReadFile(gzPath)
	if err != nil {
		t.Fatal(err)
	}
	sessAsync, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{
		FileName: "multi-img-1.2.0.tar.gz", TotalSize: gzSize, PartSize: minChunkPartSize, SHA256: gzSHA,
	}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadChunkPart(ctx, sessAsync.ID, 1, bytes.NewReader(gzBytes), gzSize); err != nil {
		t.Fatal(err)
	}
	cntS3.resetCounts()
	asyncTrue := true
	asyncRes, accepted, err := svc.CompleteChunkedUploadWithAsync(ctx, sessAsync.ID, gzSHA, false, &asyncTrue, nil, "tester")
	if err != nil || !accepted || asyncRes == nil || asyncRes.Status != "parsing" || asyncRes.ParseStage != "verifying_extracting" || asyncRes.ProgressPct != 20 {
		t.Fatalf("async CompleteChunkedUploadWithAsync failed: res=%+v accepted=%v err=%v", asyncRes, accepted, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var finalDetail *MarketUploadResult
	for time.Now().Before(deadline) {
		det, derr := svc.GetBundleDetail(ctx, asyncRes.BundleID)
		if derr == nil && det.Status == "ready" {
			finalDetail = det
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalDetail == nil || finalDetail.Status != "ready" || len(finalDetail.Images) != 3 {
		t.Fatalf("expected async parse to reach status=ready with 3 images, got %+v", finalDetail)
	}
	if gets := cntS3.getCount(sessAsync.TargetObjectKey); gets != 1 {
		t.Fatalf("expected single-pass S3 GetObject=1 during async parse, got %d", gets)
	}
	finalSess, err := svc.GetChunkedUploadSession(ctx, sessAsync.ID)
	if err != nil || finalSess.Status != "completed" {
		t.Fatalf("expected session completed after async parse, got %+v err=%v", finalSess, err)
	}

	// 3. Async failure (SHA mismatch) marks bundle status="failed" & session status="failed" without leaking stack traces
	sessFail, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{
		FileName: "bad-sha.tar.gz", TotalSize: gzSize, PartSize: minChunkPartSize,
	}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadChunkPart(ctx, sessFail.ID, 1, bytes.NewReader(gzBytes), gzSize); err != nil {
		t.Fatal(err)
	}
	failRes, accepted, err := svc.CompleteChunkedUploadWithAsync(ctx, sessFail.ID, strings.Repeat("0", 64), false, &asyncTrue, nil, "tester")
	if err != nil || !accepted {
		t.Fatalf("expected accepted=true before async SHA check fails, got res=%+v accepted=%v err=%v", failRes, accepted, err)
	}
	deadline = time.Now().Add(5 * time.Second)
	var failedDetail *MarketUploadResult
	for time.Now().Before(deadline) {
		det, derr := svc.GetBundleDetail(ctx, failRes.BundleID)
		if derr == nil && det.Status == "failed" {
			failedDetail = det
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if failedDetail == nil || failedDetail.Status != "failed" || failedDetail.ErrorText == "" || strings.Contains(failedDetail.ErrorText, "goroutine ") {
		t.Fatalf("expected failed bundle detail with sanitized error_text, got %+v", failedDetail)
	}
	failedSess, _ := svc.GetChunkedUploadSession(ctx, sessFail.ID)
	if failedSess == nil || failedSess.Status != "failed" {
		t.Fatalf("expected failed session status, got %+v", failedSess)
	}

	// 4. Stale parsing bundle reaper
	staleTime := time.Now().UTC().Add(-(config.DefaultMarketReleaseTaskStaleTTL + time.Minute))
	_ = repo.UpsertUploadBundle(ctx, &store.MarketUploadBundle{
		ID: "bnd_stale_parse", FileName: "stale.tar.xz", FileSize: 100, Status: "parsing",
		ParseStage: "verifying_extracting", ProgressPct: 20, HeartbeatAt: &staleTime,
	})
	reclaimed, rerr := svc.RunUploadBundleReapOnce(ctx)
	if rerr != nil || reclaimed != 1 {
		t.Fatalf("RunUploadBundleReapOnce = (%d, %v), want (1, nil)", reclaimed, rerr)
	}
	reclaimedDet, err := svc.GetBundleDetail(ctx, "bnd_stale_parse")
	if err != nil || reclaimedDet.Status != "failed" || reclaimedDet.ErrorText == "" {
		t.Fatalf("expected reclaimed stale bundle status=failed, got %+v err=%v", reclaimedDet, err)
	}

	// 5. Validation & default async threshold behavior
	if _, err := svc.GetChunkedUploadSession(ctx, "   "); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for empty uploadID, got %v", err)
	}
	if _, err := svc.GetChunkedUploadSession(ctx, "upl_missing"); !errors.Is(err, ErrMarketNotFound) {
		t.Fatalf("expected ErrMarketNotFound for missing uploadID, got %v", err)
	}
	if shouldRunAsyncUpload(true, nil, 200<<20) {
		t.Fatal("expected dryRun=true to force sync")
	}
	if shouldRunAsyncUpload(false, nil, marketAsyncUploadThresholdBytes) {
		t.Fatal("expected size == 128MiB to default to sync")
	}
	if !shouldRunAsyncUpload(false, nil, marketAsyncUploadThresholdBytes+1) {
		t.Fatal("expected size > 128MiB to default to async")
	}
}

func TestMarketUpload_LockBackoffBusyAndPerIDSerialization(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: rs})
	defer SetHARuntime(prevRT)

	prevTimeout := uploadLockRetryTimeout
	uploadLockRetryTimeout = 400 * time.Millisecond
	defer func() { uploadLockRetryTimeout = prevTimeout }()

	// 1. Held Valkey lock released before backoff timeout allows retry to succeed
	lockKey := store.RedisKeyMarketUploadLock("upl_retry_ok")
	if ok, err := rs.AcquireLock(ctx, lockKey, "holder-1", 2*time.Second); err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		_, _ = rs.ReleaseLock(context.Background(), lockKey, "holder-1")
	}()
	svc := NewMarketServiceWithDeps(newMemMarketRepo(), NewMarketS3ServiceWithClient(newFakeMarketS3Client(), config.DefaultMarketS3Bucket), nil, nil)
	ran := false
	if err := svc.withUploadLock(ctx, "upl_retry_ok", func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("expected withUploadLock to succeed after transient lock release, ran=%v err=%v", ran, err)
	}

	// 2. Permanently held Valkey lock returns ErrMarketBusy (not ErrMarketConflict)
	busyKey := store.RedisKeyMarketUploadLock("upl_busy")
	if ok, err := rs.AcquireLock(ctx, busyKey, "holder-2", 5*time.Second); err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	err := svc.withUploadLock(ctx, "upl_busy", func() error { return nil })
	if !errors.Is(err, ErrMarketBusy) || errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketBusy (not ErrMarketConflict), got %v", err)
	}

	// 3. Concurrent in-process calls for same uploadID serialize cleanly via local per-ID mutex
	uploadLockRetryTimeout = 2 * time.Second
	var active, maxActive int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if lerr := svc.withUploadLock(ctx, "upl_serial", func() error {
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				mu.Lock()
				active--
				mu.Unlock()
				return nil
			}); lerr != nil {
				t.Errorf("concurrent withUploadLock failed: %v", lerr)
			}
		}()
	}
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("expected strict in-process serialization maxActive=1, got %d", maxActive)
	}
	uploadLocalLocksMu.Lock()
	leaked := len(uploadLocalLocks)
	uploadLocalLocksMu.Unlock()
	if leaked != 0 {
		t.Fatalf("expected uploadLocalLocks map cleaned up on release, got %d entries", leaked)
	}
}

func TestMarketUpload_AsyncOwnershipGuardCrossVersionDedupAndRehydrate(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	cntS3 := newCountingMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(cntS3, config.DefaultMarketS3Bucket)
	kv := &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)
	svc.kvOverride = kv

	// 1. Upload v1.0.0 with after_parse default: raw bundle cleaned & S3 tar uploaded once
	p1, s1, sh1, tarSHA := buildMultiImageBundleFile(t, "1.0.0", false)
	r1, err := svc.ProcessUploadedArchive(ctx, p1, "multi-1.0.0.tar.gz", s1, sh1, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("v1.0.0 upload failed: %v", err)
	}
	wantTarKey, _ := BuildImageArchiveObjectKey(r1.AppID, tarSHA)
	if got := cntS3.putCount(wantTarKey); got != 1 {
		t.Fatalf("expected initial tar PutObject=1, got %d", got)
	}
	b1, err := repo.GetUploadBundle(ctx, r1.BundleID)
	if err != nil || b1.RawObjectCleanedAt == nil {
		t.Fatalf("expected after_parse raw bundle cleaned_at set, got %+v err=%v", b1, err)
	}
	if exists, _ := s3.ObjectExists(ctx, b1.ObjectKey); exists {
		t.Fatalf("expected raw bundle %s deleted from S3 after parse", b1.ObjectKey)
	}

	// 2. Upload v1.1.0 sharing exact same image tar: ObjectExists skips redundant S3 PutObject!
	cntS3.resetCounts()
	p2, s2, sh2, _ := buildMultiImageBundleFile(t, "1.1.0", false)
	r2, err := svc.ProcessUploadedArchive(ctx, p2, "multi-1.1.0.tar.gz", s2, sh2, "", "", nil, MarketUploadMetadata{AppID: r1.AppID}, "tester")
	if err != nil {
		t.Fatalf("v1.1.0 upload failed: %v", err)
	}
	if got := cntS3.putCount(wantTarKey); got != 0 {
		t.Fatalf("expected cross-version S3 PutObject skipped (0) via ObjectExists, got %d (res=%+v)", got, r2)
	}

	// 3. Multi-variant rehydrate classification + RehydratedCount when existing artifact is evicted
	dir := t.TempDir()
	imgTar := filepath.Join(dir, "app.tar")
	writeTestImageTar(t, imgTar, "repo.local/demo/mv:1.0.0", "amd64")
	imgBytes, _ := os.ReadFile(imgTar)
	mvPath := filepath.Join(dir, "mv-1.0.0.tar.gz")
	writeTestTarGZ(t, mvPath, []tarEntrySpec{
		{name: "pkg/single/Chart.yaml", body: "apiVersion: v2\nname: mv-app\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "pkg/single/values.yaml", body: "image:\n  repository: repo.local/demo/mv\n  tag: \"1.0.0\"\n"},
		{name: "pkg/single/templates/d.yaml", body: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "pkg/cluster/Chart.yaml", body: "apiVersion: v2\nname: mv-app\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "pkg/cluster/values.yaml", body: "replicaCount: 3\nimage:\n  repository: repo.local/demo/mv\n  tag: \"1.0.0\"\n"},
		{name: "pkg/cluster/templates/d.yaml", body: "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "pkg/images/app.tar", body: string(imgBytes)},
	})
	mvRes, err := svc.ProcessUploadedArchive(ctx, mvPath, "mv-1.0.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil || len(mvRes.Images) != 1 {
		t.Fatalf("mv upload failed: res=%+v err=%v", mvRes, err)
	}
	mvTarKey := mvRes.Images[0].TarObjectKey
	_ = s3.DeleteObject(ctx, mvTarKey)
	if _, err := repo.MarkImageTarEvictedIfUnchanged(ctx, mvTarKey, time.Now().UTC().Add(time.Second), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	rehydRes, err := svc.ProcessUploadedArchive(ctx, mvPath, "mv-1.0.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("rehydrate upload failed: %v", err)
	}
	if rehydRes.ChangeType != "rehydrate" || rehydRes.Outcome != "rehydrated" || rehydRes.AlreadyExists || rehydRes.RehydratedCount != 1 {
		t.Fatalf("unexpected rehydrate result: %+v", rehydRes)
	}
	if exists, _ := s3.ObjectExists(ctx, mvTarKey); !exists {
		t.Fatalf("expected rehydrated tar %s restored to S3", mvTarKey)
	}
	restoredArt, _ := repo.GetImageArtifact(ctx, mvRes.Images[0].ID)
	if restoredArt.TarStatus != "stored" || restoredArt.TarEvictedAt != nil {
		t.Fatalf("expected restored artifact tar_status=stored & tar_evicted_at=nil, got %+v", restoredArt)
	}

	// 4. Stale async parse executor ownership guard does NOT overwrite reclaimed/failed bundle state
	gzBytes, _ := os.ReadFile(p1)
	sessStale := &store.MarketUploadSession{
		ID: "upl_stale_guard", BundleID: "bnd_stale_guard", FileName: "stale.tar.gz",
		TotalSize: int64(len(gzBytes)), ChunkSize: minChunkPartSize, TotalParts: 1,
		TargetObjectKey: "bundles/bnd_stale_guard/stale.tar.gz", Status: "assembling",
	}
	_ = repo.UpsertUploadSession(ctx, sessStale)
	_, _ = s3.PutObjectStream(ctx, sessStale.TargetObjectKey, bytes.NewReader(gzBytes), int64(len(gzBytes)), "application/gzip")
	staleBundle := &store.MarketUploadBundle{
		ID: "bnd_stale_guard", FileName: "stale.tar.gz", FileSize: int64(len(gzBytes)),
		ObjectKey: sessStale.TargetObjectKey, Status: "failed", ErrorText: "已超时回收", OwnerPod: "pod-new",
	}
	_ = repo.UpsertUploadBundle(ctx, staleBundle)
	// Simulate stale pod-old running runAsyncBundleParse after pod-new/reaper already reclaimed it
	oldCopy := *staleBundle
	oldCopy.OwnerPod = "pod-old"
	svc.runAsyncBundleParse(sessStale, &oldCopy, "", MarketUploadMetadata{}, "tester")

	afterBundle, _ := repo.GetUploadBundle(ctx, "bnd_stale_guard")
	if afterBundle.Status != "failed" || afterBundle.ErrorText != "已超时回收" {
		t.Fatalf("stale async executor overwrote reclaimed bundle state: %+v", afterBundle)
	}
	afterSess, _ := repo.GetUploadSession(ctx, "upl_stale_guard")
	if afterSess.Status == "completed" {
		t.Fatalf("stale async executor must not mark reclaimed session completed: %+v", afterSess)
	}
}
