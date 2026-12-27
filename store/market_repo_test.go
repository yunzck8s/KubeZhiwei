package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMarketRedisKeysHashTags(t *testing.T) {
	if got := RedisKeyMarketReleaseLock("TST-1", "prod", "my-app"); got != "kubea:market:release_lock:{TST-1:prod:my-app}" {
		t.Fatalf("RedisKeyMarketReleaseLock = %q", got)
	}
	if got := RedisKeyMarketReleaseLock("a{b}", "n}s", "rel"); got != "kubea:market:release_lock:{a_b_:n_s:rel}" {
		t.Fatalf("brace sanitization failed: %q", got)
	}
	if got := RedisKeyMarketUploadLock("up-123"); got != "kubea:market:upload_lock:{up-123}" {
		t.Fatalf("RedisKeyMarketUploadLock = %q", got)
	}
	if got := RedisKeyMarketUploadLock(" "); got != "kubea:market:upload_lock:{_}" {
		t.Fatalf("empty uploadID fallback failed: %q", got)
	}
	if got := RedisKeyMarketStorageGCLock(); got != "kubea:market:{storage_gc}:lock" {
		t.Fatalf("RedisKeyMarketStorageGCLock = %q", got)
	}
}

func TestMarketRepo_AppsChartsAndArtifactsSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("market-test-secret-key-12345")
	if err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresMarketRepo(pg, cipher)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	// 1. Empty ListApps returns non-nil slice
	mock.ExpectQuery(`SELECT COUNT\(1\) FROM market_apps WHERE category = \$1`).
		WithArgs("middleware").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(`SELECT id, slug, name.*FROM market_apps WHERE category = \$1 ORDER BY updated_at DESC, id ASC LIMIT \$2 OFFSET \$3`).
		WithArgs("middleware", 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "slug", "name", "display_name", "category", "description", "icon_url", "home_url",
			"source_type", "runtime_type", "latest_version", "default_namespace", "labels_json", "status", "created_by", "created_at", "updated_at",
		}))
	apps, total, err := repo.ListApps(ctx, MarketAppFilter{Category: "middleware"})
	if err != nil || total != 0 || apps == nil || len(apps) != 0 {
		t.Fatalf("empty ListApps = (%+v, %d, %v), want non-nil empty slice", apps, total, err)
	}

	// 2. UpsertApp & GetAppBySlug
	app := &MarketApp{
		ID:               "mapp-redis",
		Slug:             "redis",
		Name:             "redis",
		DisplayName:      "Redis",
		Category:         "middleware",
		LatestVersion:    "18.1.0",
		DefaultNamespace: "middle",
		Labels:           []string{"cache", "ha"},
		CreatedBy:        "u-admin",
	}
	mock.ExpectExec(`INSERT INTO market_apps .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("mapp-redis", "redis", "redis", "Redis", "middleware", "", "", "", "upload", "k8s", "18.1.0", "middle", `["cache","ha"]`, "active", "u-admin", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertApp(ctx, app); err != nil {
		t.Fatalf("UpsertApp failed: %v", err)
	}
	if app.RuntimeType != "k8s" {
		t.Fatalf("expected default RuntimeType=k8s, got %q", app.RuntimeType)
	}

	mock.ExpectQuery(`SELECT id, slug, name.*FROM market_apps WHERE slug = \$1`).
		WithArgs("redis").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "slug", "name", "display_name", "category", "description", "icon_url", "home_url",
			"source_type", "runtime_type", "latest_version", "default_namespace", "labels_json", "status", "created_by", "created_at", "updated_at",
		}).AddRow("mapp-redis", "redis", "redis", "Redis", "middleware", "", "", "", "upload", "", "18.1.0", "middle", `null`, "active", "u-admin", now, now))
	gotApp, err := repo.GetAppBySlug(ctx, "redis")
	if err != nil || gotApp.Labels == nil || len(gotApp.Labels) != 0 || gotApp.RuntimeType != "k8s" {
		t.Fatalf("GetAppBySlug = (%+v, %v), want non-nil Labels and RuntimeType=k8s", gotApp, err)
	}

	// 3. ChartVersions & ImageArtifacts non-nil empty lists and upsert
	mock.ExpectQuery(`SELECT id, app_id, version.*FROM market_chart_versions WHERE app_id = \$1`).
		WithArgs("mapp-redis").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "app_id", "version", "variant", "app_version", "description", "digest", "chart_object_key", "chart_size",
			"values_yaml", "values_schema_json", "readme_md", "chart_meta_json", "images_json", "upload_bundle_id",
			"package_kind", "stack_spec_json", "stack_assets_key",
			"status", "created_by", "created_at", "updated_at",
		}))
	cvs, err := repo.ListChartVersions(ctx, "mapp-redis")
	if err != nil || cvs == nil || len(cvs) != 0 {
		t.Fatalf("empty ListChartVersions = (%+v, %v)", cvs, err)
	}

	cv := &MarketChartVersion{
		ID:             "mcv-1",
		AppID:          "mapp-redis",
		Version:        "18.1.0",
		AppVersion:     "7.2.4",
		ChartObjectKey: "charts/redis/redis-18.1.0.tgz",
		ChartSize:      4096,
		Images:         []string{"bitnami/redis:7.2.4"},
	}
	mock.ExpectExec(`INSERT INTO market_chart_versions .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("mcv-1", "mapp-redis", "18.1.0", "default", "7.2.4", "", "", "charts/redis/redis-18.1.0.tgz", int64(4096), "", "", "", "{}", `["bitnami/redis:7.2.4"]`, "", "helm", "{}", "", "ready", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertChartVersion(ctx, cv); err != nil {
		t.Fatalf("UpsertChartVersion failed: %v", err)
	}
	if cv.Variant != "default" {
		t.Fatalf("expected default Variant=default, got %q", cv.Variant)
	}

	mock.ExpectQuery(`INSERT INTO market_image_artifacts .* ON CONFLICT \(chart_version_id, source_image, arch\) DO UPDATE .* RETURNING id`).
		WithArgs("mia-1", "mapp-redis", "mcv-1", "bitnami/redis:7.2.4", "bitnami/redis", "7.2.4", "sha256:abc", "amd64", "linux", "images/redis.tar", int64(1024), "stored", nil, nil, "", "ready", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("mia-existing"))
	art := &MarketImageArtifact{
		ID: "mia-1", AppID: "mapp-redis", ChartVersionID: "mcv-1", SourceImage: "bitnami/redis:7.2.4",
		RegistryRepo: "bitnami/redis", ImageTag: "7.2.4", Digest: "sha256:abc", Arch: "amd64",
		TarObjectKey: "images/redis.tar", TarSize: 1024,
	}
	if err := repo.UpsertImageArtifact(ctx, art); err != nil {
		t.Fatalf("UpsertImageArtifact failed: %v", err)
	}
	if art.ID != "mia-existing" || art.TarStatus != "stored" {
		t.Fatalf("expected UpsertImageArtifact to update art.ID and default TarStatus='stored', got (%q, %q)", art.ID, art.TarStatus)
	}

	mock.ExpectQuery(`SELECT id, app_id, chart_version_id.*FROM market_image_artifacts WHERE id = \$1`).
		WithArgs("mia-existing").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "app_id", "chart_version_id", "source_image", "registry_repo", "image_tag", "digest",
			"arch", "os", "tar_object_key", "tar_size", "tar_status", "tar_evicted_at", "last_used_at", "index_digest",
			"status", "created_at", "updated_at",
		}).AddRow("mia-existing", "mapp-redis", "mcv-1", "bitnami/redis:7.2.4", "bitnami/redis", "7.2.4", "sha256:abc", "amd64", "linux", "images/redis.tar", int64(1024), "stored", nil, nil, "", "ready", now, now))
	gotArt, err := repo.GetImageArtifact(ctx, "mia-existing")
	if err != nil || gotArt.ID != "mia-existing" || gotArt.TarStatus != "stored" {
		t.Fatalf("GetImageArtifact = (%+v, %v)", gotArt, err)
	}

	mock.ExpectQuery(`SELECT id, app_id, chart_version_id.*FROM market_image_artifacts WHERE chart_version_id = \$1`).
		WithArgs("mcv-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "app_id", "chart_version_id", "source_image", "registry_repo", "image_tag", "digest",
			"arch", "os", "tar_object_key", "tar_size", "tar_status", "tar_evicted_at", "last_used_at", "index_digest",
			"status", "created_at", "updated_at",
		}))
	arts, err := repo.ListImageArtifacts(ctx, "mcv-1")
	if err != nil || arts == nil || len(arts) != 0 {
		t.Fatalf("empty ListImageArtifacts = (%+v, %v)", arts, err)
	}

	// Keyword LIKE escaping for %, _, and \
	mock.ExpectQuery(`SELECT COUNT\(1\) FROM market_apps WHERE \(LOWER\(slug\) LIKE \$1 ESCAPE '\\'`).
		WithArgs(`%100\%\_test\\x%`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(`SELECT id, slug, name.*FROM market_apps WHERE \(LOWER\(slug\) LIKE \$1 ESCAPE '\\'.*LIMIT \$2 OFFSET \$3`).
		WithArgs(`%100\%\_test\\x%`, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "slug", "name", "display_name", "category", "description", "icon_url", "home_url",
			"source_type", "runtime_type", "latest_version", "default_namespace", "labels_json", "status", "created_by", "created_at", "updated_at",
		}))
	if _, _, err := repo.ListApps(ctx, MarketAppFilter{Keyword: `100%_test\x`}); err != nil {
		t.Fatalf("ListApps keyword escaping failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMarketRepo_ClusterRegistrySecretEncryptionAndRedaction(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("market-cipher-key-2026")
	if err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresMarketRepo(pg, cipher)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 30, 0, 0, time.UTC)

	// Nil cipher must fail closed when encrypting non-empty password
	noCipherRepo := NewPostgresMarketRepo(pg, nil)
	if err := noCipherRepo.UpsertClusterRegistry(ctx, &ClusterRegistry{
		Name: "harbor-155", Endpoint: "10.0.0.155:30500", Username: "admin", Password: "secret",
	}); !errors.Is(err, ErrSecretKeyMissing) {
		t.Fatalf("expected ErrSecretKeyMissing when cipher is nil, got %v", err)
	}

	// UpsertClusterRegistry encrypts password into enc:v2: inside a tx clearing prior defaults
	var capturedEnc string
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE cluster_registries SET is_default = FALSE, updated_at = \$1 WHERE cluster = \$2 AND id <> \$3 AND is_default = TRUE`).
		WithArgs(sqlmock.AnyArg(), "TST-1", "creg-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO cluster_registries .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("creg-1", "TST-1", "harbor-155", "harbor", "10.0.0.155:30500", "kubernetes", "admin",
			sqlmock.AnyArg(), true, "", "10.0.0.155", true, "healthy", nil, "", sqlmock.AnyArg(), sqlmock.AnyArg(), true).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	reg := &ClusterRegistry{
		ID:          "creg-1",
		Cluster:     "TST-1",
		Name:        "harbor-155",
		Endpoint:    "10.0.0.155:30500",
		Project:     "kubernetes",
		Username:    "admin",
		Password:    "HarborExample2024*-+",
		InsecureTLS: true,
		HostAliasIP: "10.0.0.155",
		IsDefault:   true,
		Status:      "healthy",
	}
	if err := repo.UpsertClusterRegistry(ctx, reg); err != nil {
		t.Fatalf("UpsertClusterRegistry failed: %v", err)
	}
	if !reg.HasPassword {
		t.Fatalf("expected HasPassword=true after upsert")
	}

	// JSON serialization must NEVER leak plaintext password
	rawJSON, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "HarborExample2024") {
		t.Fatalf("JSON output leaked plaintext registry password: %s", string(rawJSON))
	}

	// Verify decrypt on GetClusterRegistry
	capturedEnc, err = cipher.Encrypt("HarborExample2024*-+")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(capturedEnc, EncPrefixV2) {
		t.Fatalf("expected enc:v2: prefix, got %q", capturedEnc)
	}
	mock.ExpectQuery(`SELECT id, cluster, name.*FROM cluster_registries WHERE id = \$1`).
		WithArgs("creg-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "cluster", "name", "registry_type", "endpoint", "project", "username", "password_enc",
			"insecure_tls", "ca_cert_pem", "host_alias_ip", "is_default", "status", "last_checked_at", "last_error", "created_at", "updated_at",
		}).AddRow("creg-1", "TST-1", "harbor-155", "harbor", "10.0.0.155:30500", "kubernetes", "admin", capturedEnc, true, "", "10.0.0.155", true, "healthy", now, "", now, now))
	loaded, err := repo.GetClusterRegistry(ctx, "creg-1")
	if err != nil {
		t.Fatalf("GetClusterRegistry failed: %v", err)
	}
	if loaded.Password != "HarborExample2024*-+" || !loaded.HasPassword {
		t.Fatalf("decrypted password mismatch: got (%q, HasPassword=%v)", loaded.Password, loaded.HasPassword)
	}

	// Empty ListClusterRegistries returns non-nil slice
	mock.ExpectQuery(`SELECT id, cluster, name.*FROM cluster_registries WHERE cluster = \$1 ORDER BY`).
		WithArgs("qatest").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "cluster", "name", "registry_type", "endpoint", "project", "username", "password_enc",
			"insecure_tls", "ca_cert_pem", "host_alias_ip", "is_default", "status", "last_checked_at", "last_error", "created_at", "updated_at",
		}))
	regs, err := repo.ListClusterRegistries(ctx, "qatest")
	if err != nil || regs == nil || len(regs) != 0 {
		t.Fatalf("empty ListClusterRegistries = (%+v, %v)", regs, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMarketRepo_UploadsBindingsAndTasksSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresMarketRepo(pg, nil)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 13, 0, 0, 0, time.UTC)

	// UploadSessions non-nil empty slice + UpsertUploadSession
	mock.ExpectQuery(`SELECT id, bundle_id, file_name.*FROM market_upload_sessions WHERE status = \$1 ORDER BY`).
		WithArgs("active", 50).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "bundle_id", "file_name", "total_size", "chunk_size", "total_parts", "uploaded_parts_json",
			"uploaded_bytes", "sha256", "staging_prefix", "target_object_key", "status", "error_text",
			"created_by", "expires_at", "created_at", "updated_at",
		}))
	sessions, err := repo.ListUploadSessions(ctx, "active", 0)
	if err != nil || sessions == nil || len(sessions) != 0 {
		t.Fatalf("empty ListUploadSessions = (%+v, %v)", sessions, err)
	}

	sess := &MarketUploadSession{
		ID:              "mups-1",
		BundleID:        "mbdl-1",
		FileName:        "app-bundle.tar.gz",
		TotalSize:       1024,
		ChunkSize:       512,
		TotalParts:      2,
		UploadedParts:   []MarketUploadPart{{PartNumber: 1, ETag: "e1", Size: 512, ObjectKey: "staging/mups-1/part-000001"}},
		UploadedBytes:   512,
		StagingPrefix:   "staging/mups-1/",
		TargetObjectKey: "bundles/mbdl-1/app-bundle.tar.gz",
	}
	mock.ExpectExec(`INSERT INTO market_upload_sessions .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("mups-1", "mbdl-1", "app-bundle.tar.gz", int64(1024), int64(512), 2, `[{"part_number":1,"etag":"e1","size":512,"object_key":"staging/mups-1/part-000001"}]`, int64(512), "", "staging/mups-1/", "bundles/mbdl-1/app-bundle.tar.gz", "active", "", "", nil, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertUploadSession(ctx, sess); err != nil {
		t.Fatalf("UpsertUploadSession failed: %v", err)
	}

	// UploadBundles, ImageSyncRecords, ReleaseBindings, ReleaseTasks empty lists -> non-nil
	mock.ExpectQuery(`SELECT id, file_name, file_size.*FROM market_upload_bundles`).
		WithArgs(50).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "file_name", "file_size", "sha256", "object_key", "status",
			"parse_stage", "progress_pct", "owner_pod", "heartbeat_at",
			"manifest_json", "error_text", "uploaded_by", "raw_object_cleaned_at", "created_at", "updated_at", "completed_at",
		}))
	bundles, err := repo.ListUploadBundles(ctx, 0)
	if err != nil || bundles == nil || len(bundles) != 0 {
		t.Fatalf("empty ListUploadBundles = (%+v, %v)", bundles, err)
	}

	mock.ExpectQuery(`SELECT id, artifact_id, chart_version_id.*FROM market_image_sync_records`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "artifact_id", "chart_version_id", "registry_id", "cluster", "target_image", "digest", "status", "progress_pct", "error_text", "synced_at", "created_at", "updated_at",
		}))
	syncs, err := repo.ListImageSyncRecords(ctx, "", "")
	if err != nil || syncs == nil || len(syncs) != 0 {
		t.Fatalf("empty ListImageSyncRecords = (%+v, %v)", syncs, err)
	}

	mock.ExpectQuery(`SELECT id, cluster, namespace.*FROM market_release_bindings`).
		WithArgs("TST-1", "prod").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "cluster", "namespace", "release_name", "app_id", "chart_version_id", "chart_name", "chart_version", "variant",
			"registry_id", "values_yaml", "revision", "status", "last_task_id", "last_error", "created_by", "created_at", "updated_at",
		}))
	bindings, err := repo.ListReleaseBindings(ctx, "TST-1", "prod")
	if err != nil || bindings == nil || len(bindings) != 0 {
		t.Fatalf("empty ListReleaseBindings = (%+v, %v)", bindings, err)
	}

	binding := &MarketReleaseBinding{
		ID: "mrb-1", Cluster: "TST-1", Namespace: "prod", ReleaseName: "redis-ha",
		AppID: "mapp-redis", ChartVersionID: "mcv-1", ChartName: "redis", ChartVersion: "18.1.0", Variant: "arm64",
	}
	mock.ExpectExec(`INSERT INTO market_release_bindings .* ON CONFLICT \(cluster, namespace, release_name\) DO UPDATE`).
		WithArgs("mrb-1", "TST-1", "prod", "redis-ha", "mapp-redis", "mcv-1", "redis", "18.1.0", "arm64", "", "", 0, "deployed", "", "", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertReleaseBinding(ctx, binding); err != nil {
		t.Fatalf("UpsertReleaseBinding failed: %v", err)
	}

	mock.ExpectExec(`INSERT INTO market_release_tasks`).
		WithArgs("mrt-1", "mrb-1", "TST-1", "prod", "redis-ha", "mapp-redis", "mcv-1", "18.1.0", "install", "running", "replicaCount: 3", 1, "", "", "u-1", "admin", "kubea-0", &now, &now, nil, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.CreateReleaseTask(ctx, &MarketReleaseTask{
		ID: "mrt-1", BindingID: "mrb-1", Cluster: "TST-1", Namespace: "prod", ReleaseName: "redis-ha",
		AppID: "mapp-redis", ChartVersionID: "mcv-1", TargetVersion: "18.1.0", Action: "install", Status: "running",
		ValuesYAML: "replicaCount: 3", Revision: 1, OperatorID: "u-1", OperatorName: "admin", OwnerPod: "kubea-0", HeartbeatAt: &now, StartedAt: &now,
	}); err != nil {
		t.Fatalf("CreateReleaseTask failed: %v", err)
	}

	mock.ExpectExec(`UPDATE market_release_tasks SET owner_pod = CASE WHEN \$1 <> '' THEN \$1 ELSE owner_pod END, heartbeat_at = \$2, updated_at = \$2 WHERE id = \$3`).
		WithArgs("kubea-0", sqlmock.AnyArg(), "mrt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.TouchReleaseTaskHeartbeat(ctx, "mrt-1", "kubea-0"); err != nil {
		t.Fatalf("TouchReleaseTaskHeartbeat failed: %v", err)
	}

	mock.ExpectExec(`UPDATE market_release_tasks SET binding_id=\$1, status=\$2, revision=\$3, log_text=\$4, error_text=\$5, owner_pod=\$6, heartbeat_at=\$7, started_at=\$8, finished_at=\$9, updated_at=\$10 WHERE id=\$11`).
		WithArgs("mrb-1", "succeeded", 1, "deployed", "", "kubea-0", &now, &now, &now, sqlmock.AnyArg(), "mrt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.UpdateReleaseTask(ctx, &MarketReleaseTask{
		ID: "mrt-1", BindingID: "mrb-1", Status: "succeeded", Revision: 1, LogText: "deployed", OwnerPod: "kubea-0", HeartbeatAt: &now, StartedAt: &now, FinishedAt: &now,
	}); err != nil {
		t.Fatalf("UpdateReleaseTask failed: %v", err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery(`UPDATE market_release_tasks SET status = 'failed', error_text = \$2, finished_at = now\(\), updated_at = now\(\) WHERE status IN \('pending', 'queued', 'running'\) AND COALESCE\(heartbeat_at, updated_at, created_at\) < \$1 RETURNING id`).
		WithArgs(now, "pod crashed").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("mrt-1").AddRow("mrt-2"))
	mock.ExpectExec(`UPDATE market_stack_instances SET status = 'failed', last_error = \$1, updated_at = now\(\) WHERE last_task_id IN \(\$2,\$3\) AND status IN \('installing', 'upgrading'\)`).
		WithArgs("pod crashed", "mrt-1", "mrt-2").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE market_stack_step_runs SET status = 'failed', error_text = \$1, finished_at = now\(\), updated_at = now\(\) WHERE task_id IN \(\$2,\$3\) AND status = 'running'`).
		WithArgs("pod crashed", "mrt-1", "mrt-2").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	reclaimed, err := repo.ReclaimStaleReleaseTasks(ctx, now, "pod crashed")
	if err != nil || reclaimed != 2 {
		t.Fatalf("ReclaimStaleReleaseTasks = (%d, %v), want (2, nil)", reclaimed, err)
	}

	mock.ExpectQuery(`SELECT id, binding_id, cluster.*FROM market_release_tasks WHERE cluster = \$1`).
		WithArgs("TST-1", 50).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "binding_id", "cluster", "namespace", "release_name", "app_id", "chart_version_id", "target_version",
			"action", "status", "values_yaml", "revision", "log_text", "error_text", "operator_id", "operator_name",
			"owner_pod", "heartbeat_at", "started_at", "finished_at", "created_at", "updated_at",
		}))
	tasks, err := repo.ListReleaseTasks(ctx, "TST-1", "", "", 0)
	if err != nil || tasks == nil || len(tasks) != 0 {
		t.Fatalf("empty ListReleaseTasks = (%+v, %v)", tasks, err)
	}

	mock.ExpectQuery(`SELECT id, bundle_id, file_name.*FROM market_upload_sessions WHERE status IN \('active', 'assembling'\) AND expires_at IS NOT NULL AND expires_at < \$1`).
		WithArgs(now, 20).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "bundle_id", "file_name", "total_size", "chunk_size", "total_parts", "uploaded_parts_json",
			"uploaded_bytes", "sha256", "staging_prefix", "target_object_key", "status", "error_text",
			"created_by", "expires_at", "created_at", "updated_at",
		}))
	expired, err := repo.ListExpiredUploadSessions(ctx, now, 20)
	if err != nil || expired == nil || len(expired) != 0 {
		t.Fatalf("ListExpiredUploadSessions = (%+v, %v)", expired, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMigrationsUpgradeFrom007(t *testing.T) {
	const shipped007Checksum = "5b8486b8f86b683d9d7ee1f46864b8c39b026c8b35045d1b8dae9841de4e880d"
	const targetVersion = "008_app_market_task_heartbeat.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == "007_app_market.sql" && m.Checksum != shipped007Checksum {
			t.Fatalf("007_app_market.sql checksum drifted: got %s, want %s (add a new 00x migration instead of editing shipped SQL)", m.Checksum, shipped007Checksum)
		}
		if m.Version == targetVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", targetVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != targetVersion {
		t.Fatalf("upgrade from 007: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMarketRepo_VariantsAndRuntimeTypeSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresMarketRepo(pg, nil)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	chartCols := []string{
		"id", "app_id", "version", "variant", "app_version", "description", "digest", "chart_object_key", "chart_size",
		"values_yaml", "values_schema_json", "readme_md", "chart_meta_json", "images_json", "upload_bundle_id",
		"package_kind", "stack_spec_json", "stack_assets_key",
		"status", "created_by", "created_at", "updated_at",
	}

	// Explicit RuntimeType on UpsertApp + GetApp
	app := &MarketApp{
		ID:          "mapp-compose",
		Slug:        "demo-compose",
		Name:        "demo-compose",
		RuntimeType: "compose",
	}
	mock.ExpectExec(`INSERT INTO market_apps .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("mapp-compose", "demo-compose", "demo-compose", "", "", "", "", "", "upload", "compose", "", "", "[]", "active", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertApp(ctx, app); err != nil {
		t.Fatalf("UpsertApp(compose) failed: %v", err)
	}

	// GetChartVersionByAppAndVersion prefers 'default' variant via ORDER BY CASE
	mock.ExpectQuery(`SELECT id, app_id, version, variant.*FROM market_chart_versions WHERE app_id = \$1 AND version = \$2 ORDER BY CASE WHEN variant = 'default' THEN 0 ELSE 1 END, variant ASC LIMIT 1`).
		WithArgs("mapp-1", "1.0.0").
		WillReturnRows(sqlmock.NewRows(chartCols).AddRow(
			"mcv-def", "mapp-1", "1.0.0", "default", "1.0.0", "", "", "charts/a-default.tgz", int64(100),
			"", "", "", "{}", "[]", "", "helm", "{}", "", "ready", "u-1", now, now,
		))
	defCV, err := repo.GetChartVersionByAppAndVersion(ctx, "mapp-1", "1.0.0")
	if err != nil || defCV.ID != "mcv-def" || defCV.Variant != "default" {
		t.Fatalf("GetChartVersionByAppAndVersion = (%+v, %v)", defCV, err)
	}

	// GetChartVersionByAppVersionVariant: blank variant falls back to 'default'
	mock.ExpectQuery(`SELECT id, app_id, version, variant.*FROM market_chart_versions WHERE app_id = \$1 AND version = \$2 AND variant = \$3`).
		WithArgs("mapp-1", "1.0.0", "default").
		WillReturnRows(sqlmock.NewRows(chartCols).AddRow(
			"mcv-def", "mapp-1", "1.0.0", "", "1.0.0", "", "", "charts/a-default.tgz", int64(100),
			"", "", "", "{}", "[]", "", "helm", "{}", "", "ready", "u-1", now, now,
		))
	blankVarCV, err := repo.GetChartVersionByAppVersionVariant(ctx, "mapp-1", "1.0.0", "   ")
	if err != nil || blankVarCV.Variant != "default" {
		t.Fatalf("GetChartVersionByAppVersionVariant(blank) = (%+v, %v)", blankVarCV, err)
	}

	// GetChartVersionByAppVersionVariant: explicit variant 'gpu'
	mock.ExpectQuery(`SELECT id, app_id, version, variant.*FROM market_chart_versions WHERE app_id = \$1 AND version = \$2 AND variant = \$3`).
		WithArgs("mapp-1", "1.0.0", "gpu").
		WillReturnRows(sqlmock.NewRows(chartCols).AddRow(
			"mcv-gpu", "mapp-1", "1.0.0", "gpu", "1.0.0", "", "", "charts/a-gpu.tgz", int64(200),
			"", "", "", "{}", "[]", "", "helm", "{}", "", "ready", "u-1", now, now,
		))
	gpuCV, err := repo.GetChartVersionByAppVersionVariant(ctx, "mapp-1", "1.0.0", " gpu ")
	if err != nil || gpuCV.ID != "mcv-gpu" || gpuCV.Variant != "gpu" {
		t.Fatalf("GetChartVersionByAppVersionVariant(gpu) = (%+v, %v)", gpuCV, err)
	}

	// ListChartVersionsByAppAndVersion returns multiple variants and non-nil empty slice
	mock.ExpectQuery(`SELECT id, app_id, version, variant.*FROM market_chart_versions WHERE app_id = \$1 AND version = \$2 ORDER BY CASE WHEN variant = 'default' THEN 0 ELSE 1 END, variant ASC, id ASC`).
		WithArgs("mapp-1", "1.0.0").
		WillReturnRows(sqlmock.NewRows(chartCols).
			AddRow("mcv-def", "mapp-1", "1.0.0", "default", "1.0.0", "", "", "charts/a-default.tgz", int64(100), "", "", "", "{}", "[]", "", "helm", "{}", "", "ready", "u-1", now, now).
			AddRow("mcv-gpu", "mapp-1", "1.0.0", "gpu", "1.0.0", "", "", "charts/a-gpu.tgz", int64(200), "", "", "", "{}", "[]", "", "helm", "{}", "", "ready", "u-1", now, now))
	listCV, err := repo.ListChartVersionsByAppAndVersion(ctx, "mapp-1", "1.0.0")
	if err != nil || len(listCV) != 2 || listCV[0].Variant != "default" || listCV[1].Variant != "gpu" {
		t.Fatalf("ListChartVersionsByAppAndVersion = (%+v, %v)", listCV, err)
	}

	mock.ExpectQuery(`SELECT id, app_id, version, variant.*FROM market_chart_versions WHERE app_id = \$1 AND version = \$2 ORDER BY`).
		WithArgs("mapp-none", "0.0.1").
		WillReturnRows(sqlmock.NewRows(chartCols))
	emptyList, err := repo.ListChartVersionsByAppAndVersion(ctx, "mapp-none", "0.0.1")
	if err != nil || emptyList == nil || len(emptyList) != 0 {
		t.Fatalf("empty ListChartVersionsByAppAndVersion = (%+v, %v)", emptyList, err)
	}

	// Verify 009 migration replaces uniq_mcv_app_version with uniq_mcv_app_version_variant UNIQUE (app_id, version, variant)
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig009 string
	for _, m := range migs {
		if m.Version == "009_market_variants_and_runtime.sql" {
			mig009 = m.SQL
			break
		}
	}
	for _, wantSub := range []string{
		"DROP CONSTRAINT IF EXISTS uniq_mcv_app_version",
		"uniq_mcv_app_version_variant UNIQUE (app_id, version, variant)",
		"idx_mcv_app_ver_variant",
		"idx_market_apps_runtime_type",
		"market_release_bindings ADD COLUMN IF NOT EXISTS variant",
	} {
		if !strings.Contains(mig009, wantSub) {
			t.Fatalf("009_market_variants_and_runtime.sql missing %q", wantSub)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMarketRepo_StackAndBundleHeartbeatSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresMarketRepo(pg, nil)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 7, 30, 0, 0, time.UTC)

	// 1. Bundle heartbeat fields + TouchUploadBundleHeartbeat + ReclaimStaleUploadBundles
	bundle := &MarketUploadBundle{
		ID:          "mbdl-1",
		FileName:    "vmks.tar.gz",
		FileSize:    102400,
		Status:      "parsing",
		ParseStage:  "extracting",
		ProgressPct: 45,
		OwnerPod:    "kubea-0",
		HeartbeatAt: &now,
	}
	mock.ExpectExec(`INSERT INTO market_upload_bundles .* ON CONFLICT \(id\) DO UPDATE`).
		WithArgs("mbdl-1", "vmks.tar.gz", int64(102400), "", "", "parsing", "extracting", 45, "kubea-0", &now, "{}", "", "", nil, sqlmock.AnyArg(), sqlmock.AnyArg(), nil).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := repo.UpsertUploadBundle(ctx, bundle); err != nil {
		t.Fatalf("UpsertUploadBundle failed: %v", err)
	}

	bundleCols := []string{
		"id", "file_name", "file_size", "sha256", "object_key", "status",
		"parse_stage", "progress_pct", "owner_pod", "heartbeat_at",
		"manifest_json", "error_text", "uploaded_by", "raw_object_cleaned_at", "created_at", "updated_at", "completed_at",
	}
	mock.ExpectQuery(`SELECT id, file_name, file_size.*FROM market_upload_bundles WHERE id = \$1`).
		WithArgs("mbdl-1").
		WillReturnRows(sqlmock.NewRows(bundleCols).AddRow(
			"mbdl-1", "vmks.tar.gz", int64(102400), "", "", "parsing",
			"extracting", 45, "kubea-0", now, "{}", "", "", nil, now, now, nil,
		))
	gotBundle, err := repo.GetUploadBundle(ctx, "mbdl-1")
	if err != nil || gotBundle.ParseStage != "extracting" || gotBundle.ProgressPct != 45 || gotBundle.OwnerPod != "kubea-0" || gotBundle.HeartbeatAt == nil {
		t.Fatalf("GetUploadBundle = (%+v, %v)", gotBundle, err)
	}

	if err := repo.TouchUploadBundleHeartbeat(ctx, "   ", "kubea-0"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation on blank bundle id, got %v", err)
	}
	mock.ExpectExec(`UPDATE market_upload_bundles SET owner_pod = CASE WHEN \$1 <> '' THEN \$1 ELSE owner_pod END, heartbeat_at = \$2, updated_at = \$2 WHERE id = \$3 AND status = 'parsing'`).
		WithArgs("kubea-0", sqlmock.AnyArg(), "mbdl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.TouchUploadBundleHeartbeat(ctx, "mbdl-1", "kubea-0"); err != nil {
		t.Fatalf("TouchUploadBundleHeartbeat failed: %v", err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery(`UPDATE market_upload_bundles SET status = 'failed', error_text = \$2, completed_at = now\(\), updated_at = now\(\) WHERE status = 'parsing' AND COALESCE\(heartbeat_at, updated_at, created_at\) < \$1 RETURNING id`).
		WithArgs(now, "parse timeout").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("mbdl-1"))
	mock.ExpectExec(`UPDATE market_upload_sessions SET status = 'failed', error_text = \$1, updated_at = now\(\) WHERE bundle_id IN \(\$2\) AND status = 'assembling'`).
		WithArgs("parse timeout", "mbdl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	reclaimed, err := repo.ReclaimStaleUploadBundles(ctx, now, "parse timeout")
	if err != nil || reclaimed != 1 {
		t.Fatalf("ReclaimStaleUploadBundles = (%d, %v), want (1, nil)", reclaimed, err)
	}

	// 2. StackInstance CRUD & validation
	if err := repo.UpsertStackInstance(ctx, &MarketStackInstance{Cluster: "TST-1"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation on incomplete stack instance, got %v", err)
	}
	inst := &MarketStackInstance{
		ID:             "msi-1",
		Cluster:        "TST-1",
		Namespace:      "monitoring",
		InstanceName:   "vmks-prod",
		AppID:          "mapp-vmks",
		ChartVersionID: "mcv-vmks",
		ChartVersion:   "1.0.0",
		Params:         json.RawMessage(`{"retention":"14d"}`),
		Status:         "installing",
		CurrentStep:    "victoria-metrics",
		LastTaskID:     "mrt-stack-1",
		CreatedBy:      "admin",
	}
	mock.ExpectQuery(`INSERT INTO market_stack_instances .* ON CONFLICT \(cluster, namespace, instance_name\) DO UPDATE .* RETURNING id`).
		WithArgs("msi-1", "TST-1", "monitoring", "vmks-prod", "mapp-vmks", "mcv-vmks", "1.0.0", `{"retention":"14d"}`, "installing", "victoria-metrics", "mrt-stack-1", "", "admin", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("msi-existing"))
	if err := repo.UpsertStackInstance(ctx, inst); err != nil {
		t.Fatalf("UpsertStackInstance failed: %v", err)
	}
	if inst.ID != "msi-existing" {
		t.Fatalf("expected UpsertStackInstance to scan RETURNING id, got %q", inst.ID)
	}

	instCols := []string{
		"id", "cluster", "namespace", "instance_name", "app_id", "chart_version_id", "chart_version",
		"params_json", "status", "current_step", "last_task_id", "last_error", "created_by", "created_at", "updated_at",
	}
	mock.ExpectQuery(`SELECT id, cluster, namespace, instance_name.*FROM market_stack_instances WHERE id = \$1`).
		WithArgs("msi-existing").
		WillReturnRows(sqlmock.NewRows(instCols).AddRow(
			"msi-existing", "TST-1", "monitoring", "vmks-prod", "mapp-vmks", "mcv-vmks", "1.0.0",
			`{"retention":"14d"}`, "deployed", "", "mrt-stack-1", "", "admin", now, now,
		))
	gotInst, err := repo.GetStackInstance(ctx, "msi-existing")
	if err != nil || gotInst.ID != "msi-existing" || gotInst.Status != "deployed" {
		t.Fatalf("GetStackInstance = (%+v, %v)", gotInst, err)
	}

	mock.ExpectQuery(`SELECT id, cluster, namespace, instance_name.*FROM market_stack_instances WHERE cluster = \$1 AND namespace = \$2 AND instance_name = \$3`).
		WithArgs("TST-1", "monitoring", "vmks-prod").
		WillReturnRows(sqlmock.NewRows(instCols).AddRow(
			"msi-existing", "TST-1", "monitoring", "vmks-prod", "mapp-vmks", "mcv-vmks", "1.0.0",
			`null`, "deployed", "", "mrt-stack-1", "", "admin", now, now,
		))
	gotByKey, err := repo.GetStackInstanceByKey(ctx, "TST-1", "monitoring", "vmks-prod")
	if err != nil || string(gotByKey.Params) != "{}" {
		t.Fatalf("GetStackInstanceByKey = (%+v, %v)", gotByKey, err)
	}

	mock.ExpectQuery(`SELECT id, cluster, namespace, instance_name.*FROM market_stack_instances WHERE cluster = \$1 AND app_id = \$2 ORDER BY updated_at DESC, id ASC`).
		WithArgs("TST-1", "mapp-vmks").
		WillReturnRows(sqlmock.NewRows(instCols))
	insts, err := repo.ListStackInstances(ctx, "TST-1", "", "mapp-vmks")
	if err != nil || insts == nil || len(insts) != 0 {
		t.Fatalf("empty ListStackInstances = (%+v, %v)", insts, err)
	}

	// 3. StackStepRun CRUD & validation
	if err := repo.UpsertStackStepRun(ctx, &MarketStackStepRun{InstanceID: "msi-existing"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation on missing step_id, got %v", err)
	}
	step := &MarketStackStepRun{
		ID:              "mssr-1",
		InstanceID:      "msi-existing",
		TaskID:          "mrt-stack-1",
		StepID:          "victoria-metrics",
		StepOrder:       1,
		StepType:        "helm",
		TargetNamespace: "monitoring",
		ReleaseName:     "vmks-vm",
		Revision:        2,
		Status:          "succeeded",
		AppliedObjects:  json.RawMessage(`[{"kind":"StatefulSet","name":"vmstorage"}]`),
		StartedAt:       &now,
		FinishedAt:      &now,
	}
	mock.ExpectQuery(`INSERT INTO market_stack_step_runs .* ON CONFLICT \(instance_id, step_id\) DO UPDATE .* RETURNING id`).
		WithArgs("mssr-1", "msi-existing", "mrt-stack-1", "victoria-metrics", 1, "helm", "monitoring", "vmks-vm", 2, "succeeded", `[{"kind":"StatefulSet","name":"vmstorage"}]`, "", "", &now, &now, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("mssr-existing"))
	if err := repo.UpsertStackStepRun(ctx, step); err != nil {
		t.Fatalf("UpsertStackStepRun failed: %v", err)
	}
	if step.ID != "mssr-existing" {
		t.Fatalf("expected UpsertStackStepRun to scan RETURNING id, got %q", step.ID)
	}

	stepCols := []string{
		"id", "instance_id", "task_id", "step_id", "step_order", "step_type",
		"target_namespace", "release_name", "revision", "status", "applied_objects_json",
		"log_text", "error_text", "started_at", "finished_at", "created_at", "updated_at",
	}
	mock.ExpectQuery(`SELECT id, instance_id, task_id, step_id.*FROM market_stack_step_runs WHERE instance_id = \$1 ORDER BY step_order ASC, id ASC`).
		WithArgs("msi-existing").
		WillReturnRows(sqlmock.NewRows(stepCols).AddRow(
			"mssr-existing", "msi-existing", "mrt-stack-1", "victoria-metrics", 1, "helm",
			"monitoring", "vmks-vm", 2, "succeeded", `[{"kind":"StatefulSet","name":"vmstorage"}]`,
			"ok", "", now, now, now, now,
		))
	steps, err := repo.ListStackStepRuns(ctx, "msi-existing")
	if err != nil || len(steps) != 1 || steps[0].StepID != "victoria-metrics" {
		t.Fatalf("ListStackStepRuns = (%+v, %v)", steps, err)
	}

	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM market_stack_step_runs WHERE id = $1`)).
		WithArgs("mssr-existing").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteStackStepRun(ctx, "mssr-existing"); err != nil {
		t.Fatalf("DeleteStackStepRun failed: %v", err)
	}

	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM market_stack_instances WHERE id = $1`)).
		WithArgs("msi-existing").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteStackInstance(ctx, "msi-existing"); err != nil {
		t.Fatalf("DeleteStackInstance failed: %v", err)
	}

	// 4. Verify 010 migration DDL contents
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig010 string
	for _, m := range migs {
		if m.Version == "010_market_stack_and_async_parse.sql" {
			mig010 = m.SQL
			break
		}
	}
	for _, wantSub := range []string{
		"idx_mub_parsing_hb",
		"package_kind",
		"stack_spec_json",
		"stack_assets_key",
		"CREATE TABLE IF NOT EXISTS market_stack_instances",
		"uniq_msi_cluster_ns_inst",
		"CREATE TABLE IF NOT EXISTS market_stack_step_runs",
		"uniq_mssr_inst_step",
		"idx_mssr_inst_order",
	} {
		if !strings.Contains(mig010, wantSub) {
			t.Fatalf("010_market_stack_and_async_parse.sql missing %q", wantSub)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMarketRepo_StorageLifecycleAndStackTxSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresMarketRepo(pg, nil)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// 1. StartStackExecutionTx success & ErrConflict mapping
	task := &MarketReleaseTask{
		ID: "mrt-tx-1", Cluster: "TST-1", Namespace: "vmks", ReleaseName: "vm-stack",
		AppID: "mapp-vm", ChartVersionID: "mcv-vm", TargetVersion: "1.0.0", Action: "stack_install", Status: "running",
	}
	inst := &MarketStackInstance{
		ID: "msi-tx-1", Cluster: "TST-1", Namespace: "vmks", InstanceName: "vm-stack",
		AppID: "mapp-vm", ChartVersionID: "mcv-vm", ChartVersion: "1.0.0", Status: "installing",
	}
	steps := []MarketStackStepRun{{ID: "mssr-tx-1", StepID: "step-1", StepOrder: 1, StepType: "helm", Status: "pending"}}

	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO market_release_tasks`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO market_stack_instances .* RETURNING id`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("msi-existing-1"))
	mock.ExpectQuery(`INSERT INTO market_stack_step_runs .* RETURNING id`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("mssr-existing-1"))
	mock.ExpectCommit()
	if err := repo.StartStackExecutionTx(ctx, task, inst, steps); err != nil {
		t.Fatalf("StartStackExecutionTx failed: %v", err)
	}
	if inst.ID != "msi-existing-1" || steps[0].InstanceID != "msi-existing-1" || steps[0].ID != "mssr-existing-1" || steps[0].TaskID != "mrt-tx-1" {
		t.Fatalf("unexpected IDs after StartStackExecutionTx: inst=%+v step=%+v", inst, steps[0])
	}

	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO market_release_tasks`).WillReturnError(&pgconn.PgError{Code: "23505", Message: "uniq_mrt_active_release"})
	mock.ExpectRollback()
	if err := repo.StartStackExecutionTx(ctx, &MarketReleaseTask{Cluster: "TST-1", Namespace: "vmks", ReleaseName: "vm-stack", Action: "stack_install"}, &MarketStackInstance{Cluster: "TST-1", Namespace: "vmks", InstanceName: "vm-stack", AppID: "mapp-vm"}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on 23505, got %v", err)
	}

	// 2. ReclaimStaleUninstallingStacks & bundle ownership updates
	mock.ExpectExec(`UPDATE market_stack_instances SET status = 'failed', last_error = \$2, updated_at = now\(\) WHERE status = 'uninstalling' AND updated_at < \$1`).
		WithArgs(now, "uninstall timeout").
		WillReturnResult(sqlmock.NewResult(0, 2))
	if n, err := repo.ReclaimStaleUninstallingStacks(ctx, now, "uninstall timeout"); err != nil || n != 2 {
		t.Fatalf("ReclaimStaleUninstallingStacks = (%d, %v)", n, err)
	}

	mock.ExpectExec(`UPDATE market_upload_bundles SET owner_pod = CASE WHEN \$2 <> '' THEN \$2 ELSE owner_pod END, parse_stage = \$3, progress_pct = \$4, heartbeat_at = \$5, updated_at = \$5 WHERE id = \$1 AND status = 'parsing'`).
		WithArgs("mbdl-1", "pod-a", "extracting", 60, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if ok, err := repo.UpdateUploadBundleProgressIfOwned(ctx, "mbdl-1", "pod-a", "extracting", 60); err != nil || !ok {
		t.Fatalf("UpdateUploadBundleProgressIfOwned(owned) = (%v, %v)", ok, err)
	}

	mock.ExpectExec(`UPDATE market_upload_bundles SET owner_pod = CASE WHEN \$2 <> '' THEN \$2 ELSE owner_pod END, parse_stage = \$3, progress_pct = \$4`).
		WithArgs("mbdl-1", "pod-b", "extracting", 70, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	if ok, err := repo.UpdateUploadBundleProgressIfOwned(ctx, "mbdl-1", "pod-b", "extracting", 70); err != nil || ok {
		t.Fatalf("UpdateUploadBundleProgressIfOwned(not owned) = (%v, %v), want (false, nil)", ok, err)
	}

	mock.ExpectExec(`UPDATE market_upload_bundles SET file_name = \$3, file_size = \$4, sha256 = \$5, object_key = \$6, status = 'parsed'`).
		WithArgs("mbdl-1", "pod-a", "demo.tar.gz", int64(2048), "sha", "bundles/demo.tar.gz", "completed", 100, sqlmock.AnyArg(), "{}", "", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if ok, err := repo.CompleteUploadBundleIfOwned(ctx, &MarketUploadBundle{ID: "mbdl-1", FileName: "demo.tar.gz", FileSize: 2048, SHA256: "sha", ObjectKey: "bundles/demo.tar.gz", ParseStage: "completed", ProgressPct: 100}, "pod-a"); err != nil || !ok {
		t.Fatalf("CompleteUploadBundleIfOwned = (%v, %v)", ok, err)
	}

	// 3. Image artifact lifecycle & storage queries
	artCols := []string{
		"id", "app_id", "chart_version_id", "source_image", "registry_repo", "image_tag", "digest",
		"arch", "os", "tar_object_key", "tar_size", "tar_status", "tar_evicted_at", "last_used_at", "index_digest",
		"status", "created_at", "updated_at",
	}
	mock.ExpectQuery(`SELECT id, app_id, chart_version_id.*FROM market_image_artifacts ORDER BY created_at ASC, id ASC`).
		WillReturnRows(sqlmock.NewRows(artCols).AddRow("mia-1", "mapp-1", "mcv-1", "repo/img:1", "repo/img", "1", "sha256:1", "amd64", "linux", "images/shared.tar", int64(500), "pinned", nil, now, "sha256:idx", "ready", now, now))
	allArts, err := repo.ListAllImageArtifacts(ctx)
	if err != nil || len(allArts) != 1 || allArts[0].TarStatus != "pinned" || allArts[0].IndexDigest != "sha256:idx" || allArts[0].LastUsedAt == nil {
		t.Fatalf("ListAllImageArtifacts = (%+v, %v)", allArts, err)
	}

	mock.ExpectQuery(`SELECT id, app_id, chart_version_id.*FROM market_image_artifacts WHERE tar_object_key = \$1`).
		WithArgs("images/shared.tar").
		WillReturnRows(sqlmock.NewRows(artCols))
	if byTar, err := repo.ListImageArtifactsByTarKey(ctx, "images/shared.tar"); err != nil || len(byTar) != 0 {
		t.Fatalf("ListImageArtifactsByTarKey = (%+v, %v)", byTar, err)
	}

	mock.ExpectQuery(`SELECT COUNT\(1\) FROM market_image_artifacts WHERE tar_object_key = \$1 AND chart_version_id <> \$2`).
		WithArgs("images/shared.tar", "mcv-1").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	if cnt, err := repo.CountImageArtifactsByTarKeyExcludingCV(ctx, "images/shared.tar", "mcv-1"); err != nil || cnt != 2 {
		t.Fatalf("CountImageArtifactsByTarKeyExcludingCV = (%d, %v)", cnt, err)
	}

	mock.ExpectExec(`UPDATE market_image_artifacts SET tar_status = 'evicted', tar_evicted_at = \$3, updated_at = \$3 WHERE tar_object_key = \$1 AND tar_status = 'stored' AND updated_at <= \$2`).
		WithArgs("images/shared.tar", now, now).
		WillReturnResult(sqlmock.NewResult(0, 3))
	if n, err := repo.MarkImageTarEvictedIfUnchanged(ctx, "images/shared.tar", now, now); err != nil || n != 3 {
		t.Fatalf("MarkImageTarEvictedIfUnchanged = (%d, %v)", n, err)
	}

	mock.ExpectExec(`UPDATE market_image_artifacts SET tar_status = \$2, updated_at = \$3 WHERE tar_object_key = \$1 AND tar_status <> 'evicted'`).
		WithArgs("images/shared.tar", "pinned", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 2))
	if n, err := repo.UpdateImageTarPinByTarKey(ctx, "images/shared.tar", true); err != nil || n != 2 {
		t.Fatalf("UpdateImageTarPinByTarKey = (%d, %v)", n, err)
	}

	mock.ExpectExec(`UPDATE market_image_artifacts SET last_used_at = \$1, updated_at = \$1 WHERE id IN \(\$2,\$3\)`).
		WithArgs(now, "mia-1", "mia-2").
		WillReturnResult(sqlmock.NewResult(0, 2))
	if err := repo.TouchImageArtifactsLastUsed(ctx, []string{"mia-1", "mia-1", "mia-2"}, now); err != nil {
		t.Fatalf("TouchImageArtifactsLastUsed failed: %v", err)
	}

	// 4. Sync records, raw bundle cleanup, active tasks/steps
	syncCols := []string{"id", "artifact_id", "chart_version_id", "registry_id", "cluster", "target_image", "digest", "status", "progress_pct", "error_text", "synced_at", "created_at", "updated_at"}
	mock.ExpectQuery(`SELECT id, artifact_id, chart_version_id.*FROM market_image_sync_records ORDER BY updated_at DESC, id ASC`).
		WillReturnRows(sqlmock.NewRows(syncCols))
	if allSync, err := repo.ListAllImageSyncRecords(ctx); err != nil || allSync == nil || len(allSync) != 0 {
		t.Fatalf("ListAllImageSyncRecords = (%+v, %v)", allSync, err)
	}

	mock.ExpectQuery(`SELECT id, artifact_id, chart_version_id.*FROM market_image_sync_records WHERE artifact_id = \$1`).
		WithArgs("mia-1").
		WillReturnRows(sqlmock.NewRows(syncCols))
	if artSync, err := repo.ListImageSyncRecordsByArtifact(ctx, "mia-1"); err != nil || artSync == nil || len(artSync) != 0 {
		t.Fatalf("ListImageSyncRecordsByArtifact = (%+v, %v)", artSync, err)
	}

	bundleCols := []string{
		"id", "file_name", "file_size", "sha256", "object_key", "status",
		"parse_stage", "progress_pct", "owner_pod", "heartbeat_at",
		"manifest_json", "error_text", "uploaded_by", "raw_object_cleaned_at", "created_at", "updated_at", "completed_at",
	}
	mock.ExpectQuery(`SELECT id, file_name, file_size.*FROM market_upload_bundles WHERE status = 'parsed' AND object_key <> '' AND raw_object_cleaned_at IS NULL`).
		WithArgs(now, 25).
		WillReturnRows(sqlmock.NewRows(bundleCols))
	if pending, err := repo.ListParsedBundlesPendingRawCleanup(ctx, now, 25); err != nil || pending == nil || len(pending) != 0 {
		t.Fatalf("ListParsedBundlesPendingRawCleanup = (%+v, %v)", pending, err)
	}

	mock.ExpectExec(`UPDATE market_upload_bundles SET raw_object_cleaned_at = \$1, updated_at = \$1 WHERE id = \$2`).
		WithArgs(now, "mbdl-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.MarkUploadBundleRawCleaned(ctx, "mbdl-1", now); err != nil {
		t.Fatalf("MarkUploadBundleRawCleaned failed: %v", err)
	}

	mock.ExpectQuery(`SELECT id, file_name, file_size.*FROM market_upload_bundles WHERE id IN \(\$1,\$2\)`).
		WithArgs("mbdl-1", "mbdl-2").
		WillReturnRows(sqlmock.NewRows(bundleCols))
	if byIDs, err := repo.ListUploadBundlesByIDs(ctx, []string{"mbdl-1", "mbdl-2", "mbdl-1"}); err != nil || len(byIDs) != 0 {
		t.Fatalf("ListUploadBundlesByIDs = (%+v, %v)", byIDs, err)
	}

	mock.ExpectQuery(`SELECT DISTINCT chart_version_id FROM market_release_tasks WHERE status IN \('pending', 'queued', 'running'\) AND chart_version_id <> ''`).
		WillReturnRows(sqlmock.NewRows([]string{"chart_version_id"}).AddRow("mcv-1"))
	if activeCVs, err := repo.ListActiveChartVersionIDsInTasks(ctx); err != nil || len(activeCVs) != 1 || activeCVs[0] != "mcv-1" {
		t.Fatalf("ListActiveChartVersionIDsInTasks = (%+v, %v)", activeCVs, err)
	}

	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM market_upload_bundles WHERE status IN \('pending', 'uploading', 'uploaded', 'parsing'\)\)`).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	if inFlight, err := repo.HasInFlightUploadOrParseBundles(ctx); err != nil || !inFlight {
		t.Fatalf("HasInFlightUploadOrParseBundles = (%v, %v)", inFlight, err)
	}

	stepCols := []string{
		"id", "instance_id", "task_id", "step_id", "step_order", "step_type",
		"target_namespace", "release_name", "revision", "status", "applied_objects_json",
		"log_text", "error_text", "started_at", "finished_at", "created_at", "updated_at",
	}
	mock.ExpectQuery(`SELECT sr\.id, sr\.instance_id, sr\.task_id.*FROM market_stack_step_runs sr INNER JOIN market_stack_instances inst ON inst\.id = sr\.instance_id WHERE inst\.status <> 'uninstalled'`).
		WillReturnRows(sqlmock.NewRows(stepCols))
	if activeSteps, err := repo.ListAllActiveStackStepRuns(ctx); err != nil || activeSteps == nil || len(activeSteps) != 0 {
		t.Fatalf("ListAllActiveStackStepRuns = (%+v, %v)", activeSteps, err)
	}

	// 5. Verify 011 migration DDL contents
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig011 string
	for _, m := range migs {
		if m.Version == "011_market_storage_and_lifecycle.sql" {
			mig011 = m.SQL
			break
		}
	}
	for _, wantSub := range []string{
		"tar_status",
		"tar_evicted_at",
		"last_used_at",
		"index_digest",
		"idx_mia_tar_key_status",
		"raw_object_cleaned_at",
	} {
		if !strings.Contains(mig011, wantSub) {
			t.Fatalf("011_market_storage_and_lifecycle.sql missing %q", wantSub)
		}
	}

	// 6. Verify config.EffectiveMarket* defaults and clamping
	t.Setenv("KUBEA_MARKET_IMAGE_RETENTION_DAYS", "")
	if got := config.EffectiveMarketImageRetentionDays(); got != 7 {
		t.Fatalf("unset EffectiveMarketImageRetentionDays = %d, want 7", got)
	}
	t.Setenv("KUBEA_MARKET_IMAGE_RETENTION_DAYS", "0")
	if got := config.EffectiveMarketImageRetentionDays(); got != 0 {
		t.Fatalf("0 EffectiveMarketImageRetentionDays = %d, want 0", got)
	}
	t.Setenv("KUBEA_MARKET_IMAGE_RETENTION_DAYS", "-5")
	if got := config.EffectiveMarketImageRetentionDays(); got != 0 {
		t.Fatalf("-5 EffectiveMarketImageRetentionDays = %d, want 0", got)
	}
	t.Setenv("KUBEA_MARKET_IMAGE_RETENTION_DAYS", "9999")
	if got := config.EffectiveMarketImageRetentionDays(); got != 3650 {
		t.Fatalf("9999 EffectiveMarketImageRetentionDays = %d, want 3650", got)
	}
	t.Setenv("KUBEA_MARKET_IMAGE_RETENTION_DAYS", "abc")
	if got := config.EffectiveMarketImageRetentionDays(); got != 7 {
		t.Fatalf("invalid EffectiveMarketImageRetentionDays = %d, want 7", got)
	}
	if config.EffectiveMarketRawBundleRetentionHours() != 24 || config.EffectiveMarketStorageGCIntervalHours() != 6 || config.EffectiveMarketStorageQuotaWarnGiB() != 15 {
		t.Fatalf("unexpected default market storage config values")
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
