package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func buildTestBundleArchiveFile(t *testing.T, chartVer, appVer string) (path string, size int64, shaHex string) {
	t.Helper()
	dir := t.TempDir()
	imgTar := filepath.Join(dir, "demo.tar")
	writeTestImageTar(t, imgTar, "repo.local/demo/web:"+appVer, "amd64")
	imgBytes, err := os.ReadFile(imgTar)
	if err != nil {
		t.Fatal(err)
	}
	bundlePath := filepath.Join(dir, "demo-"+chartVer+".tar.gz")
	writeTestTarGZ(t, bundlePath, []tarEntrySpec{
		{name: "demo/deploy.json", body: `{"namespace":"demo-ns"}`},
		{name: "demo/Chart.yaml", body: "apiVersion: v2\nname: demo-web\nversion: " + chartVer + "\nappVersion: " + appVer + "\ndescription: Demo web app\n"},
		{name: "demo/values.yaml", body: "image:\n  repository: demo/web\n  tag: " + appVer + "\nreplicaCount: 1\n"},
		{name: "demo/templates/deploy.yaml", body: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "demo/images/web.tar", body: string(imgBytes)},
	})
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return bundlePath, int64(len(raw)), hex.EncodeToString(sum[:])
}

func TestMarketService_StatusUploadCRUDAndDeleteGuard(t *testing.T) {
	ctx := context.Background()

	// Unconfigured returns ready=false and ErrMarketNotReady on mutations
	unready := NewMarketServiceWithDeps(nil, NewMarketS3Service(nil, ""), nil, nil)
	if st := unready.GetStatus(ctx); st.Ready || st.PostgresReady || st.S3Ready {
		t.Fatalf("expected unready status, got %+v", st)
	}
	if _, _, err := unready.ListApps(ctx, "", "", ""); !errors.Is(err, ErrMarketNotReady) {
		t.Fatalf("expected ErrMarketNotReady, got %v", err)
	}

	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	archivePath, archiveSize, archiveSHA := buildTestBundleArchiveFile(t, "1.0.0", "1.0.0")
	res, err := svc.ProcessUploadedArchive(ctx, archivePath, "demo-1.0.0.tar.gz", archiveSize, archiveSHA, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil || res.ChangeType != "new_app" || res.Outcome != "chart_upgrade" || res.AlreadyExists {
		t.Fatalf("initial upload failed: res=%+v err=%v", res, err)
	}

	// Idempotent duplicate returns AlreadyExists=true
	dup, err := svc.ProcessUploadedArchive(ctx, archivePath, "demo-1.0.0.tar.gz", archiveSize, archiveSHA, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil || !dup.AlreadyExists || dup.Outcome != "duplicate" {
		t.Fatalf("expected duplicate idempotent upload, got %+v err=%v", dup, err)
	}

	apps, total, err := svc.ListApps(ctx, "", "", "")
	if err != nil || total != 1 || len(apps) != 1 || apps[0].Labels == nil || apps[0].DefaultNamespace != "demo-ns" {
		t.Fatalf("ListApps unexpected: apps=%+v total=%d err=%v", apps, total, err)
	}

	// Verify non-nil slices when binding exists, DeleteApp guard, and S3 batch-delete failure preserves DB metadata
	_ = repo.UpsertReleaseBinding(ctx, &store.MarketReleaseBinding{Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-1", AppID: res.AppID, ChartVersion: "1.0.0", Status: "deployed"})
	if err := svc.DeleteApp(ctx, res.AppID, false); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict deleting app with active binding, got %v", err)
	}
	cvDel, _ := repo.GetChartVersionByAppAndVersion(ctx, res.AppID, "1.0.0")
	fakeS3.removeErrForKey[cvDel.ChartObjectKey] = errors.New("s3 chart delete denied")
	if err := svc.DeleteApp(ctx, res.AppID, true); err == nil || !strings.Contains(err.Error(), "s3 chart delete denied") {
		t.Fatalf("expected joined S3 delete error from DeleteApp, got %v", err)
	}
	if _, gerr := repo.GetApp(ctx, res.AppID); gerr != nil {
		t.Fatalf("DeleteApp must preserve DB app record when S3 cleanup fails, got %v", gerr)
	}
	delete(fakeS3.removeErrForKey, cvDel.ChartObjectKey)
	if err := svc.DeleteApp(ctx, res.AppID, true); err != nil {
		t.Fatalf("force DeleteApp failed: %v", err)
	}
	if _, gerr := repo.GetApp(ctx, res.AppID); !errors.Is(gerr, store.ErrNotFound) {
		t.Fatalf("expected app deleted from DB after S3 cleanup succeeded, got %v", gerr)
	}
}

func TestMarketService_ChunkedUploadAndReleaseAdoptionAndTaskConflict(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	redisStore := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer redisStore.Close()

	repo := newMemMarketRepo()
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{Redis: redisStore, Market: repo})
	defer SetHARuntime(prevRT)

	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	archivePath, archiveSize, archiveSHA := buildTestBundleArchiveFile(t, "1.1.0", "1.1.0")
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	sess, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{
		FileName: "demo-1.1.0.tar.gz", TotalSize: archiveSize, PartSize: minChunkPartSize, SHA256: archiveSHA,
	}, "tester")
	if err != nil || sess.TotalParts != 1 {
		t.Fatalf("InitChunkedUpload failed: sess=%+v err=%v", sess, err)
	}
	partRes, err := svc.UploadChunkPart(ctx, sess.ID, 1, bytes.NewReader(archiveBytes), archiveSize)
	if err != nil {
		t.Fatalf("UploadChunkPart failed: %v", err)
	}
	// Mismatched ETag in optional parts verification must return 400 ErrBadRequest
	if _, merr := svc.CompleteChunkedUpload(ctx, sess.ID, archiveSHA, false, []MarketChunkPartCheck{{PartNum: 1, ETag: "wrong-etag"}}, "tester"); !errors.Is(merr, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for mismatched part ETag, got %v", merr)
	}
	completed, err := svc.CompleteChunkedUpload(ctx, sess.ID, archiveSHA, false, []MarketChunkPartCheck{{PartNum: 1, ETag: partRes.ETag}}, "tester")
	if err != nil || completed.ChartVersion != "1.1.0" || completed.BundleID == "" {
		t.Fatalf("CompleteChunkedUpload failed: res=%+v err=%v", completed, err)
	}
	// Retrying complete on duplicate/completed session remains idempotent 200
	retried, err := svc.CompleteChunkedUpload(ctx, sess.ID, archiveSHA, false, nil, "tester")
	if err != nil || retried.BundleID != completed.BundleID {
		t.Fatalf("retry CompleteChunkedUpload expected idempotent bundle %s, got %+v err=%v", completed.BundleID, retried, err)
	}
	// JSON serialization check ensures non-nil slices everywhere
	raw, _ := json.Marshal(completed)
	if !strings.Contains(string(raw), `"warnings":[]`) && len(completed.Warnings) == 0 {
		t.Fatalf("expected serialized warnings array, got %s", string(raw))
	}

	// Abort another session cleans up
	sess2, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: "abort.tgz", TotalSize: 1024}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AbortChunkedUpload(ctx, sess2.ID); err != nil {
		t.Fatalf("AbortChunkedUpload failed: %v", err)
	}

	// ListMarketReleases returns non-nil slices cleanly
	items, adoptable, err := svc.ListMarketReleases(ctx, "default", "demo-ns", "")
	if err != nil || items == nil || adoptable == nil {
		t.Fatalf("ListMarketReleases expected non-nil slices, got items=%v adopt=%v err=%v", items, adoptable, err)
	}

	// Task concurrency conflict test
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{ID: "t_running", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-busy", Status: "running"})
	_, err = svc.StartDeployTask(ctx, "install", MarketDeployRequest{
		Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-busy", AppID: completed.AppID, ChartVersion: "1.1.0",
	}, "u1", "tester")
	if !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict for concurrent release task, got %v", err)
	}

	_ = release.StatusDeployed
}

func TestMarketService_C4_TaskPanicRecoveryHeartbeatAndReaperLeaderGating(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	prevHB := marketReleaseTaskHeartbeatInterval
	marketReleaseTaskHeartbeatInterval = 15 * time.Millisecond
	defer func() { marketReleaseTaskHeartbeatInterval = prevHB }()

	// 1. Panic inside worker goroutine marks task failed with sanitized message and finished_at
	panicRepo := &panicOnceMarketRepo{memMarketRepo: repo}
	panicSvc := NewMarketServiceWithDeps(panicRepo, s3, nil, nil)
	taskPanic := &store.MarketReleaseTask{
		ID: "mrt_panic", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-panic",
		AppID: "app_1", ChartVersionID: "cv_1", TargetVersion: "1.0.0", Action: "install", Status: "running", OwnerPod: "pod-a",
	}
	if err := repo.CreateReleaseTask(ctx, taskPanic); err != nil {
		t.Fatal(err)
	}
	panicSvc.runDeployTaskAsync(taskPanic, nil, &store.MarketApp{ID: "app_1", Name: "demo"}, &store.MarketChartVersion{ID: "cv_1", Version: "1.0.0"}, nil, nil, MarketDeployRequest{Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-panic"}, "install", "tester")
	gotPanic, err := repo.GetReleaseTask(ctx, "mrt_panic")
	if err != nil || gotPanic.Status != "failed" || gotPanic.FinishedAt == nil || !strings.Contains(gotPanic.ErrorText, "异常终止") || !strings.Contains(gotPanic.ErrorText, "boom") {
		t.Fatalf("expected panicked task failed with finished_at, got %+v err=%v", gotPanic, err)
	}
	// Because panicked task transitioned to failed, creating a new task for the same release succeeds (uniq_mrt_active_release freed)
	if err := repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{ID: "mrt_after_panic", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-panic", Action: "install", Status: "running"}); err != nil {
		t.Fatalf("expected active lock released after panic recovery, got %v", err)
	}

	// 1b. Heartbeat ticker updates HeartbeatAt while task is executing
	slowRepo := &slowUpdateMarketRepo{memMarketRepo: repo, delay: 45 * time.Millisecond}
	slowSvc := NewMarketServiceWithDeps(slowRepo, s3, nil, nil)
	taskHB := &store.MarketReleaseTask{
		ID: "mrt_hb_tick", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-hb-tick",
		AppID: "app_1", ChartVersionID: "cv_1", TargetVersion: "1.0.0", Action: "install", Status: "running", OwnerPod: "pod-hb-tick",
	}
	_ = repo.CreateReleaseTask(ctx, taskHB)
	slowSvc.runDeployTaskAsync(taskHB, nil, &store.MarketApp{ID: "app_1", Name: "demo"}, &store.MarketChartVersion{ID: "cv_1", Version: "1.0.0"}, nil, nil, MarketDeployRequest{Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-hb-tick"}, "install", "tester")
	repo.mu.Lock()
	hbCalls := repo.hbCalls
	repo.mu.Unlock()
	if hbCalls == 0 {
		t.Fatalf("expected TouchReleaseTaskHeartbeat ticker to fire during execution, got hbCalls=0")
	}

	// 2. Concurrent log appends via marketTaskRunner do not race and persist with detached bounded context
	runnerTask := &store.MarketReleaseTask{ID: "mrt_hb", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-hb", Action: "install", Status: "running", OwnerPod: "pod-hb"}
	_ = repo.CreateReleaseTask(ctx, runnerTask)
	runner := newMarketTaskRunner(repo, runnerTask, "pod-hb")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			runner.appendLog(fmt.Sprintf("step-%d", idx))
		}(i)
	}
	wg.Wait()
	runner.succeed("mrb_1", 2)
	gotRunner, _ := repo.GetReleaseTask(ctx, "mrt_hb")
	if gotRunner.Status != "succeeded" || gotRunner.Revision != 2 || strings.Count(gotRunner.LogText, "step-") != 8 {
		t.Fatalf("unexpected concurrent runner state: %+v", gotRunner)
	}

	// 3. Stale task reaper reclaims stale running tasks and respects HA leader gating
	staleTime := time.Now().UTC().Add(-(config.DefaultMarketReleaseTaskStaleTTL + time.Minute))
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{
		ID: "mrt_stale", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-stale",
		Action: "install", Status: "running", HeartbeatAt: &staleTime,
	})
	freshTime := time.Now().UTC()
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{
		ID: "mrt_fresh", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-fresh",
		Action: "install", Status: "running", HeartbeatAt: &freshTime,
	})

	prevRT := GetHARuntime()
	prevLeader := GetHALeader()
	SetHARuntime(&HARuntime{HAEnabled: true, Market: repo, PodName: "pod-follower"})
	SetHALeader(NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: true}}, nil, HALeaderHooks{}))
	t.Cleanup(func() {
		SetHARuntime(prevRT)
		SetHALeader(prevLeader)
	})
	if isMarketMaintenanceLeader() {
		t.Fatal("expected non-elected HA follower to return false for isMarketMaintenanceLeader")
	}

	n, rerr := svc.RunReleaseTaskReapOnce(ctx)
	if rerr != nil || n != 1 {
		t.Fatalf("RunReleaseTaskReapOnce = (%d, %v), want (1, nil)", n, rerr)
	}
	staleGot, _ := repo.GetReleaseTask(ctx, "mrt_stale")
	freshGot, _ := repo.GetReleaseTask(ctx, "mrt_fresh")
	if staleGot.Status != "failed" || staleGot.FinishedAt == nil || freshGot.Status != "running" {
		t.Fatalf("unexpected reaper states: stale=%+v fresh=%+v", staleGot, freshGot)
	}
}

func TestMarketService_H4_H7_H8_UploadAbortDryRunAndCleanupLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	// 1. C3 path traversal filename rejected in InitChunkedUpload
	if _, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: `..\..\evil.tar.gz`, TotalSize: 1024}, "tester"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for traversal filename, got %v", err)
	}

	// 2. H4 single-upload size limit enforced
	if _, err := svc.ProcessUploadedArchive(ctx, "ignored.tar.gz", "big.tar.gz", config.DefaultMarketMaxSingleUploadBytes+1, "", "", "", nil, MarketUploadMetadata{}, "tester"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for oversized single upload, got %v", err)
	}

	// 3. H7 AbortChunkedUpload must NOT mark session aborted if S3 deletion fails, then succeeds once S3 recovers
	sessAbort, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: "demo.tar.gz", TotalSize: 1024, PartSize: minChunkPartSize}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	partInfo, err := svc.UploadChunkPart(ctx, sessAbort.ID, 1, strings.NewReader("chunk-data"), 10)
	if err != nil {
		t.Fatal(err)
	}
	fakeS3.removeErrForKey[partInfo.ObjectKey] = errors.New("s3 delete timeout")
	if err := svc.AbortChunkedUpload(ctx, sessAbort.ID); err == nil {
		t.Fatal("expected AbortChunkedUpload to propagate S3 error")
	}
	if cur, _ := repo.GetUploadSession(ctx, sessAbort.ID); cur.Status != "active" {
		t.Fatalf("session must stay active when AbortParts fails, got %q", cur.Status)
	}
	delete(fakeS3.removeErrForKey, partInfo.ObjectKey)
	if err := svc.AbortChunkedUpload(ctx, sessAbort.ID); err != nil {
		t.Fatalf("AbortChunkedUpload retry failed: %v", err)
	}
	if cur, _ := repo.GetUploadSession(ctx, sessAbort.ID); cur.Status != "aborted" {
		t.Fatalf("expected aborted status after cleanup, got %q", cur.Status)
	}
	// UploadChunkPart after abort must return ErrMarketConflict
	if _, err := svc.UploadChunkPart(ctx, sessAbort.ID, 1, strings.NewReader("late"), 4); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict uploading to aborted session, got %v", err)
	}

	// 4. H7 CompleteChunkedUpload with dryRun=true cleans assembled target & staging parts and transitions session
	archivePath, archiveSize, archiveSHA := buildTestBundleArchiveFile(t, "2.0.0", "2.0.0")
	archiveBytes, _ := os.ReadFile(archivePath)
	sessDry, err := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: "dry-2.0.0.tar.gz", TotalSize: archiveSize, PartSize: minChunkPartSize, SHA256: archiveSHA}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadChunkPart(ctx, sessDry.ID, 1, bytes.NewReader(archiveBytes), archiveSize); err != nil {
		t.Fatal(err)
	}
	dryRes, err := svc.CompleteChunkedUpload(ctx, sessDry.ID, archiveSHA, true, nil, "tester")
	if err != nil || dryRes.Status != "dry_run" {
		t.Fatalf("dryRun CompleteChunkedUpload failed: res=%+v err=%v", dryRes, err)
	}
	if _, _, err := s3.GetObject(ctx, sessDry.TargetObjectKey); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected dryRun assembled target object deleted from S3, got %v", err)
	}
	if curDry, _ := repo.GetUploadSession(ctx, sessDry.ID); curDry.Status != "aborted" {
		t.Fatalf("expected dryRun session transitioned out of active/completed to aborted, got %q", curDry.Status)
	}

	// 5. H8 CleanupExpiredUploads cleans expired sessions + orphan staging parts and preserves active non-expired sessions
	expiredAt := time.Now().UTC().Add(-2 * time.Hour)
	sessExp, _ := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: "exp.tar.gz", TotalSize: 512}, "tester")
	_, _ = svc.UploadChunkPart(ctx, sessExp.ID, 1, strings.NewReader("old"), 3)
	sessExp.ExpiresAt = &expiredAt
	_ = repo.UpsertUploadSession(ctx, sessExp)

	sessKeep, _ := svc.InitChunkedUpload(ctx, MarketChunkInitRequest{FileName: "keep.tar.gz", TotalSize: 512}, "tester")
	keepPart, _ := svc.UploadChunkPart(ctx, sessKeep.ID, 1, strings.NewReader("keep"), 4)

	// Orphan staging object older than DefaultMarketUploadSessionTTL
	orphanKey := s3.PartObjectKey("upl_orphan", 1)
	_, _ = s3.PutObjectStream(ctx, orphanKey, strings.NewReader("orphan"), 6, "")
	fakeS3.mu.Lock()
	obj := fakeS3.objects[config.DefaultMarketS3Bucket][orphanKey]
	obj.modTime = time.Now().UTC().Add(-(config.DefaultMarketUploadSessionTTL + time.Hour))
	fakeS3.objects[config.DefaultMarketS3Bucket][orphanKey] = obj
	fakeS3.mu.Unlock()

	if err := svc.CleanupExpiredUploads(ctx); err != nil {
		t.Fatalf("CleanupExpiredUploads failed: %v", err)
	}
	if expGot, _ := repo.GetUploadSession(ctx, sessExp.ID); expGot.Status != "expired" {
		t.Fatalf("expected expired session status=expired, got %q", expGot.Status)
	}
	if _, _, err := s3.GetObject(ctx, orphanKey); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected orphan staging part removed, got %v", err)
	}
	if _, _, err := s3.GetObject(ctx, keepPart.ObjectKey); err != nil {
		t.Fatalf("active non-expired session part must be preserved, got %v", err)
	}
}

func TestMarketService_C3_H1_H6_PatchMetadataAndScopedViews(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	// Upload v1.0.0 and v2.0.0
	p1, s1, sh1 := buildTestBundleArchiveFile(t, "1.0.0", "1.0.0")
	r1, err := svc.ProcessUploadedArchive(ctx, p1, "demo-1.0.0.tar.gz", s1, sh1, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	p2, s2, sh2 := buildTestBundleArchiveFile(t, "2.0.0", "2.0.0")
	if _, err := svc.ProcessUploadedArchive(ctx, p2, "demo-2.0.0.tar.gz", s2, sh2, "", "", nil, MarketUploadMetadata{}, "tester"); err != nil {
		t.Fatal(err)
	}

	// Verify GetImageArtifact O(1) lookup via findImageArtifactByID
	if len(r1.Images) == 0 {
		t.Fatal("expected image artifact")
	}
	foundArt, err := svc.findImageArtifactByID(ctx, r1.Images[0].ID)
	if err != nil || foundArt.ID != r1.Images[0].ID {
		t.Fatalf("findImageArtifactByID failed: %+v err=%v", foundArt, err)
	}

	// H6: patch_values preserves ChartVersion 1.0.0 and merges ValuesYAML even when app.LatestVersion is 2.0.0
	cv1, _ := repo.GetChartVersionByAppAndVersion(ctx, r1.AppID, "1.0.0")
	appRec, _ := repo.GetApp(ctx, r1.AppID)
	existing := &store.MarketReleaseBinding{
		ID: "mrb_patch", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-patch",
		AppID: r1.AppID, ChartVersionID: cv1.ID, ChartName: "demo-web", ChartVersion: "1.0.0",
		RegistryID: "reg_1", ValuesYAML: "replicaCount: 1\nkeepKey: old\n", Revision: 2, CreatedBy: "alice",
	}
	patchedRel := &release.Release{
		Version: 3,
		Info:    &release.Info{Status: release.StatusDeployed},
		Chart:   &chart.Chart{Metadata: &chart.Metadata{Name: "demo-web", Version: "1.0.0"}},
		Config:  map[string]interface{}{"replicaCount": 3, "keepKey": "old"},
	}
	updatedBinding, rev := svc.buildUpdatedReleaseBinding(ctx, repo, existing.ID, "mrt_1", existing, appRec, cv1, MarketDeployRequest{
		Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-patch", ValuesYAML: "replicaCount: 3\n",
	}, "patch_values", "bob", patchedRel)
	if rev != 3 || updatedBinding.ChartVersion != "1.0.0" || updatedBinding.ChartVersionID != cv1.ID || updatedBinding.RegistryID != "reg_1" || updatedBinding.CreatedBy != "alice" || !strings.Contains(updatedBinding.ValuesYAML, "keepKey: old") {
		t.Fatalf("patch_values corrupted release metadata or values: %+v", updatedBinding)
	}

	// H6: StartDeployTask preserves Principal & fails closed when IAM active with nil principal
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{IAM: newTestIAMStub(), Market: repo})
	defer SetHARuntime(prevRT)
	if _, err := svc.StartDeployTask(ctx, "patch_values", MarketDeployRequest{Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-patch", AppID: r1.AppID}, "u1", "bob"); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when IAM active and Principal=nil, got %v", err)
	}

	// H1: GetAppDetail omits ValuesYAML on summary items; GetAppDetailScoped & ListTasksScoped enforce scope
	_ = repo.UpsertReleaseBinding(ctx, existing)
	_ = repo.UpsertReleaseBinding(ctx, &store.MarketReleaseBinding{
		ID: "mrb_c2", Cluster: "c2", Namespace: "secret-ns", ReleaseName: "rel-c2",
		AppID: r1.AppID, ChartVersion: "1.0.0", ValuesYAML: "secret: top-secret-c2\n", Status: "deployed",
	})
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{ID: "t_def", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-patch", AppID: r1.AppID, Action: "install", Status: "succeeded"})
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{ID: "t_c2", Cluster: "c2", Namespace: "secret-ns", ReleaseName: "rel-c2", AppID: r1.AppID, Action: "install", Status: "succeeded"})

	det, err := svc.GetAppDetail(ctx, r1.AppID)
	if err != nil {
		t.Fatal(err)
	}
	rels := det["releases"].([]MarketReleaseItem)
	for _, it := range rels {
		if it.ValuesYAML != "" {
			t.Fatalf("GetAppDetail must strip ValuesYAML from unscoped summary, got %+v", it)
		}
	}
	pScoped := &store.Principal{ClusterGrants: map[string]*store.ClusterGrant{"default": {NamespacePermissions: map[string][]string{"demo-ns": {"helm.read"}}}}}
	pScoped.Normalize()
	detScoped, err := svc.GetAppDetailScoped(ctx, r1.AppID, "", "", pScoped)
	if err != nil { t.Fatal(err) }
	scopedRels := detScoped["releases"].([]MarketReleaseItem)
	if len(scopedRels) != 1 || scopedRels[0].Cluster != "default" || !strings.Contains(scopedRels[0].ValuesYAML, "keepKey") {
		t.Fatalf("GetAppDetailScoped unexpected releases: %+v", scopedRels)
	}

	if K8s.ClientMap == nil { K8s.ClientMap = map[string]*kubernetes.Clientset{} }
	K8s.SetDefaultClusterForTest("default")
	defer K8s.SetDefaultClusterForTest("")
	c2Tasks, err := svc.ListTasks(ctx, "c2", "", "", 50)
	if err != nil || len(c2Tasks) != 1 || c2Tasks[0].ID != "t_c2" {
		t.Fatalf("ListTasks(c2) expected only t_c2 without fallback to default, got %+v err=%v", c2Tasks, err)
	}
	scopedTasks, err := svc.ListTasksScoped(ctx, "", "", "", 50, pScoped, true)
	if err != nil || len(scopedTasks) != 1 || scopedTasks[0].ID != "t_def" {
		t.Fatalf("ListTasksScoped expected only t_def, got %+v err=%v", scopedTasks, err)
	}
}

func TestMarketService_StackDeleteGuardReapUninstallingAndReleaseOwnerFilter(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)
	svc.kvOverride = &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}

	// 1. Upload bundle with ttl_hours raw cleanup mode so raw bundle exists for force DeleteApp cleanup verification
	_, _ = store.SetKVJSON(ctx, svc.kvOverride, PlatformKVKeyMarketStorageSettings, MarketStorageSettings{
		RawBundleCleanupMode: "ttl_hours", RawBundleRetentionHours: 24, ImageRetentionDays: 7,
	}, "tester")
	p1, s1, sh1 := buildTestBundleArchiveFile(t, "1.0.0", "1.0.0")
	r1, err := svc.ProcessUploadedArchive(ctx, p1, "demo-1.0.0.tar.gz", s1, sh1, "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	bnd, _ := repo.GetUploadBundle(ctx, r1.BundleID)
	if exists, _ := s3.ObjectExists(ctx, bnd.ObjectKey); !exists {
		t.Fatalf("expected raw bundle kept in ttl_hours mode")
	}

	// 2. AppSummary enrichment reflects storage_bytes, image_archive_count, soonest_expire_at, variant_count
	apps, _, err := svc.ListApps(ctx, "", "", "")
	if err != nil || len(apps) != 1 || apps[0].StorageBytes <= 0 || apps[0].ImageArchiveCount != 1 || apps[0].SoonestExpireAt == "" || apps[0].VariantCount != 1 {
		t.Fatalf("expected enriched MarketAppSummary, got %+v err=%v", apps, err)
	}
	det, err := svc.GetAppDetail(ctx, r1.AppID)
	if err != nil {
		t.Fatal(err)
	}
	imgs := det["images"].([]MarketImageArtifactView)
	if len(imgs) != 1 || imgs[0].TarObjectKey == "" || imgs[0].TarStatus != "stored" || imgs[0].ExpiresAt == "" || imgs[0].SharedCount != 1 {
		t.Fatalf("expected enriched MarketImageArtifactView, got %+v", imgs)
	}

	// 3. ListMarketReleases populates OwnerStackInstanceID / OwnerStackName and excludes stack-owned releases from adoptable
	_ = repo.UpsertStackInstance(ctx, &store.MarketStackInstance{
		ID: "msi_own", Cluster: "default", Namespace: "stack-ns", InstanceName: "vmks-main",
		AppID: r1.AppID, ChartVersionID: "cv_1", ChartVersion: "1.0.0", Status: "deployed",
	})
	_ = repo.UpsertStackStepRun(ctx, &store.MarketStackStepRun{
		ID: "ssr_1", InstanceID: "msi_own", StepID: "vmks", StepOrder: 1, StepType: "helm",
		TargetNamespace: "stack-ns", ReleaseName: "vmks-child", Status: "succeeded",
	})
	_ = repo.UpsertReleaseBinding(ctx, &store.MarketReleaseBinding{
		ID: "mrb_child", Cluster: "default", Namespace: "stack-ns", ReleaseName: "vmks-child",
		AppID: r1.AppID, ChartVersion: "1.0.0", Status: "deployed",
	})
	if K8s.ClientMap == nil {
		K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	K8s.SetDefaultClusterForTest("default")
	defer K8s.SetDefaultClusterForTest("")

	relItems, _, err := svc.ListMarketReleases(ctx, "default", "stack-ns", "")
	if err != nil || len(relItems) != 1 || relItems[0].OwnerStackInstanceID != "msi_own" || relItems[0].OwnerStackName != "vmks-main" {
		t.Fatalf("expected OwnerStack fields populated on ListMarketReleases, got %+v err=%v", relItems, err)
	}

	// 4. DeleteApp rejects non-uninstalled stack instance when !force, cleans stack + raw bundle when force=true
	if err := svc.DeleteApp(ctx, r1.AppID, false); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict deleting app with stack instance, got %v", err)
	}
	if err := svc.DeleteApp(ctx, r1.AppID, true); err != nil {
		t.Fatalf("force DeleteApp failed: %v", err)
	}
	if exists, _ := s3.ObjectExists(ctx, bnd.ObjectKey); exists {
		t.Fatalf("expected force DeleteApp to clean residual raw bundle %s", bnd.ObjectKey)
	}
	if _, serr := repo.GetStackInstance(ctx, "msi_own"); !errors.Is(serr, store.ErrNotFound) {
		t.Fatalf("expected stack instance deleted by force DeleteApp, got %v", serr)
	}

	// 5. RunReleaseTaskReapOnce also reclaims stale uninstalling stack instances
	staleTime := time.Now().UTC().Add(-(config.DefaultMarketReleaseTaskStaleTTL + time.Minute))
	_ = repo.UpsertStackInstance(ctx, &store.MarketStackInstance{
		ID: "msi_uninst", Cluster: "default", Namespace: "stack-ns", InstanceName: "stale-uninst",
		AppID: "app_x", ChartVersionID: "cv_x", ChartVersion: "1.0.0", Status: "uninstalling", UpdatedAt: staleTime,
	})
	repo.mu.Lock()
	si := repo.stackInstances["msi_uninst"]
	si.UpdatedAt = staleTime
	repo.stackInstances["msi_uninst"] = si
	repo.mu.Unlock()
	n, rerr := svc.RunReleaseTaskReapOnce(ctx)
	if rerr != nil || n != 1 {
		t.Fatalf("RunReleaseTaskReapOnce = (%d, %v), want (1, nil)", n, rerr)
	}
	reclaimedInst, _ := repo.GetStackInstance(ctx, "msi_uninst")
	if reclaimedInst.Status != "failed" {
		t.Fatalf("expected stale uninstalling stack marked failed, got %+v", reclaimedInst)
	}
}

type panicOnceMarketRepo struct { *memMarketRepo; panicked bool }
func (p *panicOnceMarketRepo) UpdateReleaseTask(ctx context.Context, t *store.MarketReleaseTask) error {
	if !p.panicked { p.panicked = true; panic("boom") }
	return p.memMarketRepo.UpdateReleaseTask(ctx, t)
}
type slowUpdateMarketRepo struct { *memMarketRepo; delay time.Duration }
func (s *slowUpdateMarketRepo) UpdateReleaseTask(ctx context.Context, t *store.MarketReleaseTask) error {
	time.Sleep(s.delay)
	return s.memMarketRepo.UpdateReleaseTask(ctx, t)
}
type testIAMStub struct{ store.IAMRepository }
func newTestIAMStub() store.IAMRepository { return &testIAMStub{} }
