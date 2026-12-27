package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func setupMarketGCTestEnv(t *testing.T) (*MarketService, *memMarketRepo, *fakeMarketS3Client, *testMemKVRepo) {
	t.Helper()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	kv := &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)
	svc.kvOverride = kv
	return svc, repo, fakeS3, kv
}

func seedS3Object(t *testing.T, fakeS3 *fakeMarketS3Client, key, body string, modTime time.Time) {
	t.Helper()
	bucket := config.DefaultMarketS3Bucket
	fakeS3.mu.Lock()
	fakeS3.buckets[bucket] = true
	if fakeS3.objects[bucket] == nil {
		fakeS3.objects[bucket] = make(map[string]fakeMarketObject)
	}
	fakeS3.objects[bucket][key] = fakeMarketObject{
		data:        []byte(body),
		contentType: "application/octet-stream",
		modTime:     modTime.UTC(),
	}
	fakeS3.mu.Unlock()
}

func TestMarketStorage_SettingsValidationOverviewAndAudit(t *testing.T) {
	ctx := context.Background()
	prevAudit := PlatformAudit
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "plat_audit.jsonl"))
	t.Cleanup(func() { PlatformAudit = prevAudit })

	svc, repo, fakeS3, _ := setupMarketGCTestEnv(t)

	// 1. Default settings fallback
	def := svc.GetEffectiveMarketStorageSettings(ctx)
	if def.ImageRetentionDays != 7 || def.RawBundleRetentionHours != 24 || def.GCIntervalHours != 6 ||
		def.QuotaWarnGiB != 15 || def.RetentionClockMode != "last_used_at" ||
		!def.ProtectUnsyncedImages || !def.ProtectToolImages || def.RawBundleCleanupMode != "after_parse" {
		t.Fatalf("unexpected default storage settings: %+v", def)
	}

	// 2. Bounds & enum validation
	badNeg := -1
	if _, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{ImageRetentionDays: &badNeg}, "alice"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for negative retention days, got %v", err)
	}
	badHigh := 3651
	if _, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{ImageRetentionDays: &badHigh}, "alice"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for >3650 retention days, got %v", err)
	}
	badClock := "invalid_clock"
	if _, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{RetentionClockMode: &badClock}, "alice"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for invalid clock mode, got %v", err)
	}
	badRaw := "never"
	if _, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{RawBundleCleanupMode: &badRaw}, "alice"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for invalid raw cleanup mode, got %v", err)
	}

	// 3. Valid update persists to KV; HTTP operator skips duplicate service audit, ha-leader records audit
	days14, warn1 := 14, 1
	clockCreated, rawTTL := "created_at", "ttl_hours"
	updated, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{
		ImageRetentionDays: &days14, QuotaWarnGiB: &warn1, RetentionClockMode: &clockCreated, RawBundleCleanupMode: &rawTTL,
	}, "alice")
	if err != nil {
		t.Fatalf("UpdateMarketStorageSettings failed: %v", err)
	}
	if updated.ImageRetentionDays != 14 || updated.RetentionClockMode != "created_at" || updated.RawBundleCleanupMode != "ttl_hours" || updated.AutoCleanupRawBundles {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	got := svc.GetEffectiveMarketStorageSettings(ctx)
	if got.ImageRetentionDays != 14 || got.UpdatedBy != "alice" {
		t.Fatalf("expected persisted settings, got %+v", got)
	}
	if total, entries := PlatformAudit.List("update_storage_settings", "PUT", "MarketStorage", 1, 10); total != 0 {
		t.Fatalf("expected 0 duplicate service audit entries for HTTP operator alice, got total=%d entries=%+v", total, entries)
	}
	if _, err := svc.UpdateMarketStorageSettings(ctx, MarketStorageSettingsUpdateRequest{ImageRetentionDays: &days14}, "ha-leader"); err != nil {
		t.Fatalf("UpdateMarketStorageSettings(ha-leader) failed: %v", err)
	}
	if total, entries := PlatformAudit.List("update_storage_settings", "PUT", "MarketStorage", 1, 10); total != 1 || entries[0].Actor != "ha-leader" {
		t.Fatalf("expected platform audit entry for ha-leader settings update, got total=%d entries=%+v", total, entries)
	}

	// 4. Overview breakdown across prefixes & reclaimable estimation
	now := time.Now().UTC()
	seedS3Object(t, fakeS3, "images/app1/archives/a1.tar", strings.Repeat("x", 1000), now.Add(-20*24*time.Hour))
	seedS3Object(t, fakeS3, "charts/app1/1.0.0/c.tgz", strings.Repeat("c", 200), now)
	seedS3Object(t, fakeS3, "stacks/app1/1.0.0/stack-assets.tar.gz", strings.Repeat("s", 300), now)
	seedS3Object(t, fakeS3, "bundles/b1/raw.tar.gz", strings.Repeat("b", 400), now.Add(-48*time.Hour))
	seedS3Object(t, fakeS3, "staging/u1/part-000001", strings.Repeat("p", 50), now)

	_ = repo.UpsertApp(ctx, &store.MarketApp{ID: "app1", Slug: "app1", Name: "app1", RuntimeType: "k8s"})
	oldTime := now.Add(-20 * 24 * time.Hour)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{
		ID: "mia_1", AppID: "app1", ChartVersionID: "cv1", SourceImage: "repo/img:1", ImageTag: "1",
		Arch: "amd64", TarObjectKey: "images/app1/archives/a1.tar", TarSize: 1000, TarStatus: "stored",
		LastUsedAt: &oldTime, CreatedAt: oldTime,
	})
	_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
		ID: "mis_1", ArtifactID: "mia_1", ChartVersionID: "cv1", Cluster: "default", TargetImage: "reg/img:1", Status: "synced",
	})
	_ = repo.UpsertUploadBundle(ctx, &store.MarketUploadBundle{
		ID: "b1", FileName: "raw.tar.gz", FileSize: 400, ObjectKey: "bundles/b1/raw.tar.gz", Status: "parsed", CompletedAt: &oldTime,
	})

	ov, err := svc.GetMarketStorageOverview(ctx)
	if err != nil {
		t.Fatalf("GetMarketStorageOverview failed: %v", err)
	}
	if ov.TotalBytes != 1950 || ov.ImageBytes != 1000 || ov.ChartBytes != 200 || ov.StackBytes != 300 ||
		ov.RawBundleBytes != 400 || ov.StagingBytes != 50 || ov.ImageArchiveCount != 1 ||
		ov.ReclaimableArchives != 1 || ov.ReclaimableBytes != 1400 ||
		ov.QuotaWarnBytes != (int64(1)<<30) || ov.OverWarnQuota {
		t.Fatalf("unexpected overview breakdown: %+v", ov)
	}
}

func TestMarketStorage_FiveGateGCAndPinAndS3FailureSafety(t *testing.T) {
	ctx := context.Background()
	svc, repo, fakeS3, _ := setupMarketGCTestEnv(t)
	now := time.Now().UTC()
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-2 * 24 * time.Hour)

	_ = repo.UpsertApp(ctx, &store.MarketApp{ID: "app_std", Slug: "app-std", Name: "app-std", RuntimeType: "k8s"})
	_ = repo.UpsertApp(ctx, &store.MarketApp{ID: "app_tool", Slug: "flyway", Name: "flyway", RuntimeType: "tool_image"})

	addSynced := func(artID, cvID string) {
		_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
			ID: "sync_" + artID, ArtifactID: artID, ChartVersionID: cvID, Cluster: "default", TargetImage: "r/" + artID, Status: "synced",
		})
	}

	// Group A: pinned (2 shared artifacts)
	seedS3Object(t, fakeS3, "images/app_std/archives/pinned.tar", "pinned-tar", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_pin1", AppID: "app_std", ChartVersionID: "cv_a1", SourceImage: "r/p:1", Arch: "amd64", TarObjectKey: "images/app_std/archives/pinned.tar", TarSize: 10, LastUsedAt: &oldTime, CreatedAt: oldTime})
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_pin2", AppID: "app_std", ChartVersionID: "cv_a2", SourceImage: "r/p:1", Arch: "arm64", TarObjectKey: "images/app_std/archives/pinned.tar", TarSize: 10, LastUsedAt: &oldTime, CreatedAt: oldTime})
	addSynced("mia_pin1", "cv_a1")
	addSynced("mia_pin2", "cv_a2")
	pinResp, err := svc.SetMarketImagePin(ctx, "mia_pin1", true, "ops")
	if err != nil || pinResp.TarStatus != "pinned" || pinResp.UpdatedCount != 2 {
		t.Fatalf("SetMarketImagePin failed: resp=%+v err=%v", pinResp, err)
	}

	// Group B: tool_image protected
	seedS3Object(t, fakeS3, "images/app_tool/archives/tool.tar", "tool-tar", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_tool", AppID: "app_tool", ChartVersionID: "cv_tool", SourceImage: "r/flyway:1", Arch: "amd64", TarObjectKey: "images/app_tool/archives/tool.tar", TarSize: 8, LastUsedAt: &oldTime, CreatedAt: oldTime})
	addSynced("mia_tool", "cv_tool")

	// Group C: shared tarKey where 1 row is old and 1 row has recent last_used_at -> whole group protected by not_expired
	seedS3Object(t, fakeS3, "images/app_std/archives/shared_fresh.tar", "fresh-tar", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_sf1", AppID: "app_std", ChartVersionID: "cv_sf1", SourceImage: "r/sf:1", Arch: "amd64", TarObjectKey: "images/app_std/archives/shared_fresh.tar", TarSize: 9, LastUsedAt: &oldTime, CreatedAt: oldTime})
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_sf2", AppID: "app_std", ChartVersionID: "cv_sf2", SourceImage: "r/sf:2", Arch: "amd64", TarObjectKey: "images/app_std/archives/shared_fresh.tar", TarSize: 9, LastUsedAt: &recentTime, CreatedAt: oldTime})
	addSynced("mia_sf1", "cv_sf1")
	addSynced("mia_sf2", "cv_sf2")

	// Group D: unsynced protected (1 synced + 1 unsynced in same tarKey -> whole group protected)
	seedS3Object(t, fakeS3, "images/app_std/archives/unsynced.tar", "unsynced-tar", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_us1", AppID: "app_std", ChartVersionID: "cv_us1", SourceImage: "r/us:1", Arch: "amd64", TarObjectKey: "images/app_std/archives/unsynced.tar", TarSize: 12, LastUsedAt: &oldTime, CreatedAt: oldTime})
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_us2", AppID: "app_std", ChartVersionID: "cv_us2", SourceImage: "r/us:2", Arch: "amd64", TarObjectKey: "images/app_std/archives/unsynced.tar", TarSize: 12, LastUsedAt: &oldTime, CreatedAt: oldTime})
	addSynced("mia_us1", "cv_us1")

	// Group E: in_use protected by active release task
	seedS3Object(t, fakeS3, "images/app_std/archives/inuse.tar", "inuse-tar", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_use", AppID: "app_std", ChartVersionID: "cv_active", SourceImage: "r/use:1", Arch: "amd64", TarObjectKey: "images/app_std/archives/inuse.tar", TarSize: 9, LastUsedAt: &oldTime, CreatedAt: oldTime})
	addSynced("mia_use", "cv_active")
	_ = repo.CreateReleaseTask(ctx, &store.MarketReleaseTask{ID: "mrt_act", Cluster: "default", Namespace: "ns", ReleaseName: "rel", ChartVersionID: "cv_active", Status: "running"})

	// Group F: expired & synced & not in use -> EVICTABLE
	seedS3Object(t, fakeS3, "images/app_std/archives/evict.tar", "evict-tar-bytes", oldTime)
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_ev1", AppID: "app_std", ChartVersionID: "cv_ev1", SourceImage: "r/ev:1", Arch: "amd64", TarObjectKey: "images/app_std/archives/evict.tar", TarSize: 15, LastUsedAt: &oldTime, CreatedAt: oldTime})
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "mia_ev2", AppID: "app_std", ChartVersionID: "cv_ev2", SourceImage: "r/ev:2", Arch: "amd64", TarObjectKey: "images/app_std/archives/evict.tar", TarSize: 15, LastUsedAt: &oldTime, CreatedAt: oldTime})
	addSynced("mia_ev1", "cv_ev1")
	addSynced("mia_ev2", "cv_ev2")

	// Orphan S3 object (>24h) vs fresh S3 object (<24h)
	seedS3Object(t, fakeS3, "images/app_std/archives/orphan_old.tar", "orph", now.Add(-48*time.Hour))
	seedS3Object(t, fakeS3, "images/app_std/archives/orphan_new.tar", "keep", now.Add(-1*time.Hour))

	// Dry-run checks gates without deleting anything
	dry, err := svc.RunMarketStorageGC(ctx, MarketStorageGCRequest{DryRun: true}, "ops")
	if err != nil {
		t.Fatalf("DryRun GC failed: %v", err)
	}
	if dry.EvictedArchives != 1 || dry.EvictedImages != 2 || dry.CleanedOrphanObjects != 1 || dry.SkippedUnsynced != 1 || dry.SkippedLocked != 1 {
		t.Fatalf("unexpected DryRun GC counts: %+v", dry)
	}
	if ok, _ := svc.s3().ObjectExists(ctx, "images/app_std/archives/evict.tar"); !ok {
		t.Fatal("DryRun GC must not delete S3 objects")
	}

	// S3 delete failure must NOT mark PG row evicted and must NOT advance last_gc
	fakeS3.removeErrForKey["images/app_std/archives/evict.tar"] = errors.New("s3 error")
	failRes, err := svc.RunMarketStorageGC(ctx, MarketStorageGCRequest{DryRun: false}, "ops")
	if err != nil || len(failRes.Errors) == 0 || failRes.CleanedOrphanObjects != 1 {
		t.Fatalf("expected GC to report S3 error and clean 1 orphan, got res=%+v err=%v", failRes, err)
	}
	evArt, _ := repo.GetImageArtifact(ctx, "mia_ev1")
	if evArt.TarStatus == "evicted" {
		t.Fatal("PG tar_status must NOT become evicted when S3 DeleteObject fails")
	}
	if svc.loadLastMarketStorageGC(ctx) != nil {
		t.Fatal("last_gc must NOT be persisted when GC had errors")
	}

	// Recover S3 -> real GC succeeds
	delete(fakeS3.removeErrForKey, "images/app_std/archives/evict.tar")
	realRes, err := svc.RunMarketStorageGC(ctx, MarketStorageGCRequest{DryRun: false}, "ops")
	if err != nil || len(realRes.Errors) != 0 || realRes.EvictedArchives != 1 || realRes.EvictedImages != 2 || realRes.CleanedOrphanObjects != 0 {
		t.Fatalf("expected clean GC run, got res=%+v err=%v", realRes, err)
	}
	evArt, _ = repo.GetImageArtifact(ctx, "mia_ev1")
	if evArt.TarStatus != "evicted" || evArt.TarEvictedAt == nil {
		t.Fatalf("expected mia_ev1 marked evicted, got %+v", evArt)
	}
	if ok, _ := svc.s3().ObjectExists(ctx, "images/app_std/archives/orphan_new.tar"); !ok {
		t.Fatal("orphan <24h must be preserved")
	}
	for _, kept := range []string{"images/app_std/archives/pinned.tar", "images/app_tool/archives/tool.tar", "images/app_std/archives/shared_fresh.tar", "images/app_std/archives/unsynced.tar", "images/app_std/archives/inuse.tar"} {
		if ok, _ := svc.s3().ObjectExists(ctx, kept); !ok {
			t.Fatalf("protected archive %s was deleted", kept)
		}
	}

	// Pinning an evicted artifact returns ErrMarketConflict
	if _, err := svc.SetMarketImagePin(ctx, "mia_ev1", true, "ops"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict pinning evicted artifact, got %v", err)
	}

	// IncludeUnsynced=true evicts Group D
	unsyncRes, err := svc.RunMarketStorageGC(ctx, MarketStorageGCRequest{DryRun: false, IncludeUnsynced: true}, "ops")
	if err != nil || unsyncRes.EvictedArchives != 1 || unsyncRes.EvictedImages != 2 {
		t.Fatalf("expected IncludeUnsynced GC to evict unsynced group, got res=%+v err=%v", unsyncRes, err)
	}
}

func TestMarketStorage_GCLockPeriodicThrottleAndDeleteChartVersion(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := GetHARuntime()
	svc, repo, fakeS3, kv := setupMarketGCTestEnv(t)
	SetHARuntime(&HARuntime{Redis: rs, Market: repo, KV: kv})
	defer SetHARuntime(prevRT)

	// 1. Concurrent GC Redis lock returns ErrMarketBusy
	gcLock := store.RedisKeyMarketStorageGCLock()
	if ok, err := rs.AcquireLock(ctx, gcLock, "other-pod", time.Minute); err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	if _, err := svc.RunMarketStorageGC(ctx, MarketStorageGCRequest{DryRun: false}, "ops"); !errors.Is(err, ErrMarketBusy) {
		t.Fatalf("expected ErrMarketBusy when GC lock held, got %v", err)
	}
	_, _ = rs.ReleaseLock(ctx, gcLock, "other-pod")

	// 2. RunPeriodicMarketStorageGC throttles via last_gc.FinishedAt
	recentGC := MarketStorageGCRecord{RunAt: time.Now().UTC().Add(-30 * time.Minute).Format(time.RFC3339), FinishedAt: time.Now().UTC().Add(-30 * time.Minute).Format(time.RFC3339)}
	_, _ = store.SetKVJSON(ctx, kv, PlatformKVKeyMarketStorageLastGC, recentGC, "leader")
	if err := svc.RunPeriodicMarketStorageGC(ctx); err != nil {
		t.Fatalf("RunPeriodicMarketStorageGC throttled failed: %v", err)
	}
	// When last_gc is older than 6h, periodic GC executes and updates last_gc
	staleGC := MarketStorageGCRecord{RunAt: time.Now().UTC().Add(-8 * time.Hour).Format(time.RFC3339), FinishedAt: time.Now().UTC().Add(-8 * time.Hour).Format(time.RFC3339)}
	_, _ = store.SetKVJSON(ctx, kv, PlatformKVKeyMarketStorageLastGC, staleGC, "leader")
	if err := svc.RunPeriodicMarketStorageGC(ctx); err != nil {
		t.Fatalf("RunPeriodicMarketStorageGC elapsed failed: %v", err)
	}
	latestGC := svc.loadLastMarketStorageGC(ctx)
	if latestGC == nil || latestGC.FinishedAt == staleGC.FinishedAt {
		t.Fatalf("expected periodic GC to update last_gc, got %+v", latestGC)
	}

	// 3. DeleteChartVersion reference-counting across versions & conflict guards
	_ = repo.UpsertApp(ctx, &store.MarketApp{ID: "app_d", Slug: "app-d", Name: "app-d", LatestVersion: "2.0.0"})
	_ = repo.UpsertChartVersion(ctx, &store.MarketChartVersion{ID: "cv_1", AppID: "app_d", Version: "1.0.0", Variant: "default", ChartObjectKey: "charts/app_d/1.0.0/c.tgz"})
	_ = repo.UpsertChartVersion(ctx, &store.MarketChartVersion{ID: "cv_2", AppID: "app_d", Version: "2.0.0", Variant: "default", ChartObjectKey: "charts/app_d/2.0.0/c.tgz"})
	seedS3Object(t, fakeS3, "charts/app_d/1.0.0/c.tgz", "c1", time.Now())
	seedS3Object(t, fakeS3, "charts/app_d/2.0.0/c.tgz", "c2", time.Now())
	seedS3Object(t, fakeS3, "images/app_d/archives/shared.tar", "shared-tar", time.Now())
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "img_1", AppID: "app_d", ChartVersionID: "cv_1", SourceImage: "r/a:1", Arch: "amd64", TarObjectKey: "images/app_d/archives/shared.tar", TarSize: 10})
	_ = repo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{ID: "img_2", AppID: "app_d", ChartVersionID: "cv_2", SourceImage: "r/a:1", Arch: "amd64", TarObjectKey: "images/app_d/archives/shared.tar", TarSize: 10})

	// Conflict when binding references cv_2
	_ = repo.UpsertReleaseBinding(ctx, &store.MarketReleaseBinding{ID: "rb_2", Cluster: "default", Namespace: "ns", ReleaseName: "rel2", AppID: "app_d", ChartVersionID: "cv_2", ChartVersion: "2.0.0", Status: "deployed"})
	if _, err := svc.DeleteChartVersion(ctx, "app_d", "2.0.0", "default"); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict deleting bound chart version, got %v", err)
	}
	_ = repo.DeleteReleaseBinding(ctx, "rb_2")

	// Deleting 2.0.0 keeps shared tar (still referenced by 1.0.0) & recomputes LatestVersion -> 1.0.0
	del2, err := svc.DeleteChartVersion(ctx, "app_d", "2.0.0", "default")
	if err != nil || !del2.Deleted {
		t.Fatalf("DeleteChartVersion(2.0.0) failed: res=%+v err=%v", del2, err)
	}
	if ok, _ := svc.s3().ObjectExists(ctx, "images/app_d/archives/shared.tar"); !ok {
		t.Fatal("shared tar must be preserved while 1.0.0 references it")
	}
	if ok, _ := svc.s3().ObjectExists(ctx, "charts/app_d/2.0.0/c.tgz"); ok {
		t.Fatal("2.0.0 chart tgz should be deleted")
	}
	appAfter, _ := repo.GetApp(ctx, "app_d")
	if appAfter.LatestVersion != "1.0.0" {
		t.Fatalf("expected LatestVersion recomputed to 1.0.0, got %q", appAfter.LatestVersion)
	}

	// Deleting last version 1.0.0 deletes shared tar (refcount == 0) & clears LatestVersion
	del1, err := svc.DeleteChartVersion(ctx, "app_d", "1.0.0", "default")
	if err != nil || !del1.Deleted {
		t.Fatalf("DeleteChartVersion(1.0.0) failed: res=%+v err=%v", del1, err)
	}
	if ok, _ := svc.s3().ObjectExists(ctx, "images/app_d/archives/shared.tar"); ok {
		t.Fatal("shared tar should be deleted once last referencing CV is deleted")
	}
	appAfter, _ = repo.GetApp(ctx, "app_d")
	if appAfter.LatestVersion != "" {
		t.Fatalf("expected LatestVersion cleared when no CVs remain, got %q", appAfter.LatestVersion)
	}
}
