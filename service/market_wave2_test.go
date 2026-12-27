package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMarketWave2_MultiVariantSynthBinaryToolImageAndHooksUpload(t *testing.T) {
	ctx := context.Background()
	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketServiceWithDeps(repo, s3, nil, nil)

	// 1. Multi-variant bundle (single + cluster) with shared image tar
	dir := t.TempDir()
	imgTar := filepath.Join(dir, "redis.tar")
	writeTestImageTar(t, imgTar, "harbor.example.com/middle/redis:7.2.0", "amd64")
	imgBytes, err := os.ReadFile(imgTar)
	if err != nil {
		t.Fatal(err)
	}
	multiPath := filepath.Join(dir, "redis-multi.tar.gz")
	writeTestTarGZ(t, multiPath, []tarEntrySpec{
		{name: "pkg/single/Chart.yaml", body: "apiVersion: v2\nname: my-redis\nversion: 1.2.3\nappVersion: 7.2.0\n"},
		{name: "pkg/single/values.yaml", body: "namespace: middle\nimage:\n  repository: harbor.example.com/middle/redis\n  tag: \"7.2.0\"\n"},
		{name: "pkg/single/templates/deploy.yaml", body: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: {{ .Release.Name }}\n  namespace: {{ .Values.namespace }}\nspec:\n  template:\n    spec:\n      containers:\n        - name: redis\n          image: {{ .Values.image.repository }}:{{ .Values.image.tag }}\n"},
		{name: "pkg/cluster/Chart.yaml", body: "apiVersion: v2\nname: my-redis\nversion: 1.2.3\nappVersion: 7.2.0\n"},
		{name: "pkg/cluster/values.yaml", body: "namespace: middle\nreplicaCount: 3\nimage:\n  repository: harbor.example.com/middle/redis\n  tag: \"7.2.0\"\n"},
		{name: "pkg/cluster/templates/sts.yaml", body: "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: {{ .Release.Name }}\n  namespace: {{ .Values.namespace }}\nspec:\n  replicas: {{ .Values.replicaCount }}\n  template:\n    spec:\n      containers:\n        - name: redis\n          image: {{ .Values.image.repository }}:{{ .Values.image.tag }}\n"},
		{name: "pkg/images/redis.tar", body: string(imgBytes)},
	})

	multiRes, err := svc.ProcessUploadedArchive(ctx, multiPath, "redis-multi.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("multi-variant upload failed: %v", err)
	}
	if len(multiRes.Variants) != 2 || multiRes.RuntimeType != "k8s" || multiRes.PackageFormat != "helm" {
		t.Fatalf("unexpected multi-variant upload result: %+v", multiRes)
	}
	// ListAppImages should NOT duplicate shared image across variants
	appImgs, err := svc.ListAppImages(ctx, multiRes.AppID)
	if err != nil || len(appImgs) != 1 {
		t.Fatalf("expected 1 unique image across multi-variant app, got %d err=%v", len(appImgs), err)
	}
	// GetChartDetailWithVariant("cluster") resolves variant chart & shared image
	clusterDet, err := svc.GetChartDetailWithVariant(ctx, multiRes.AppID, "1.2.3", "cluster")
	if err != nil {
		t.Fatalf("GetChartDetailWithVariant(cluster) failed: %v", err)
	}
	cvView := clusterDet["chart"].(MarketChartVersionView)
	if cvView.Variant != "cluster" || len(clusterDet["images"].([]MarketImageArtifactView)) != 1 {
		t.Fatalf("unexpected cluster variant detail: %+v", clusterDet)
	}
	// UpdateChartStatusWithVariant updates only cluster
	updatedCV, err := svc.UpdateChartStatusWithVariant(ctx, multiRes.AppID, "1.2.3", "cluster", "deprecated")
	if err != nil || updatedCV.Status != "deprecated" {
		t.Fatalf("UpdateChartStatusWithVariant failed: %+v err=%v", updatedCV, err)
	}
	singleDet, _ := svc.GetChartDetailWithVariant(ctx, multiRes.AppID, "1.2.3", "single")
	if singleDet["chart"].(MarketChartVersionView).Status != "active" {
		t.Fatalf("single variant status should remain active")
	}
	// Duplicate re-upload of multi-variant returns AlreadyExists=true
	dupMulti, err := svc.ProcessUploadedArchive(ctx, multiPath, "redis-multi.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil || !dupMulti.AlreadyExists || len(dupMulti.Variants) != 2 {
		t.Fatalf("expected duplicate multi-variant hit, got %+v err=%v", dupMulti, err)
	}

	// 2. Native K8s YAML synthesis + hooks archive upload + PreviewRelease
	seataImgTar := filepath.Join(dir, "seata.tar")
	writeTestImageTar(t, seataImgTar, "harbor.example.com/middle/seata-server:1.8.0.2", "amd64")
	seataImgBytes, _ := os.ReadFile(seataImgTar)
	synthPath := filepath.Join(dir, "seata-server-1.8.0.2.tar.gz")
	writeTestTarGZ(t, synthPath, []tarEntrySpec{
		{name: "seata/install.sh", body: "#!/bin/sh\necho skip\n"},
		{name: "seata/seata-server.yaml", body: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: seata-server\n  namespace: middle\nspec:\n  replicas: 1\n  template:\n    spec:\n      containers:\n        - name: seata\n          image: harbor.example.com/middle/seata-server:1.8.0.2\n"},
		{name: "seata/flyway/mysql/V1__init.sql", body: "CREATE TABLE t1 (id INT);"},
		{name: "seata/nacos/seata.yml", body: "store:\n  mode: db\n"},
		{name: "seata/images/seata.tar", body: string(seataImgBytes)},
	})
	synthRes, err := svc.ProcessUploadedArchive(ctx, synthPath, "seata-server-1.8.0.2.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("synth upload failed: %v", err)
	}
	if synthRes.PackageFormat != "manifest_synth" || synthRes.HooksDetected == nil || synthRes.HooksDetected.Flyway == nil || synthRes.HooksDetected.Nacos == nil {
		t.Fatalf("expected manifest_synth + hooks detected, got %+v", synthRes)
	}
	if synthRes.HooksDetected.HooksObjectKey == "" {
		t.Fatalf("expected hooks archive uploaded to S3 with HooksObjectKey")
	}
	if _, _, err := s3.GetObject(ctx, synthRes.HooksDetected.HooksObjectKey); err != nil {
		t.Fatalf("hooks archive missing in S3: %v", err)
	}
	prevResp, err := svc.PreviewRelease(ctx, MarketPreviewRequest{
		Mode: "install", Cluster: "default", Namespace: "app-ns", ReleaseName: "seata-rel",
		AppID: synthRes.AppID, ChartVersion: synthRes.ChartVersion,
		Principal: &store.Principal{IsSuperAdmin: true},
	})
	if err != nil {
		t.Fatalf("PreviewRelease synth failed: %v", err)
	}
	if prevResp.ResolvedImages == nil || len(prevResp.ResolvedImages) != 1 || prevResp.RequiredRBACResources == nil || prevResp.HookPreview == nil || prevResp.HookPreview.FlywaySQLCount != 1 {
		t.Fatalf("unexpected PreviewRelease Wave 2 fields: %+v", prevResp)
	}

	// 3. Binary middleware package
	binPath := filepath.Join(dir, "redis-binary-7.2.0.tar.gz")
	writeTestTarGZ(t, binPath, []tarEntrySpec{
		{name: "redis-7.2.0/deploy.json", body: `{"runtimeType":"binary","servicePorts":[6379,16379],"restart":{"mode":"systemd","units":["redis.service"]}}`},
	})
	binRes, err := svc.ProcessUploadedArchive(ctx, binPath, "redis-binary-7.2.0.tar.gz", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("binary upload failed: %v", err)
	}
	if binRes.RuntimeType != "binary" || binRes.PackageFormat != "binary" || binRes.BinarySpec == nil || len(binRes.BinarySpec.ServicePorts) != 2 {
		t.Fatalf("unexpected binary upload result: %+v", binRes)
	}
	if _, err := svc.StartDeployTask(ctx, "install", MarketDeployRequest{
		Cluster: "default", Namespace: "app-ns", ReleaseName: "bin-rel", AppID: binRes.AppID, ChartVersion: binRes.ChartVersion,
		Principal: &store.Principal{IsSuperAdmin: true},
	}, "u1", "tester"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest deploying binary app via Helm, got %v", err)
	}

	// 4. Standalone tool_image tar without app_id
	toolTar := filepath.Join(dir, "flyway-18.tar")
	writeTestImageTar(t, toolTar, "harbor.example.com/tools/flyway:v18", "amd64")
	toolRes, err := svc.ProcessUploadedArchive(ctx, toolTar, "flyway-18.tar", 0, "", "", "", nil, MarketUploadMetadata{}, "tester")
	if err != nil {
		t.Fatalf("tool_image upload failed: %v", err)
	}
	if toolRes.RuntimeType != "tool_image" || toolRes.PackageFormat != "tool_image" || toolRes.ChartVersion != "18.0.0" {
		t.Fatalf("unexpected tool_image upload result: %+v", toolRes)
	}
}

func TestMarketWave2_BatchImageSyncAndEnvHintsAndDeployHooks(t *testing.T) {
	ctx := context.Background()
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)

	repo := newMemMarketRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	regSvc := NewMarketRegistryService(repo, s3)
	regSvc.allowLoopbackForTest = true
	if _, err := regSvc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c1", RegistryType: "zot", PushEndpoint: "127.0.0.1:" + ou.Port(),
		PullRegistry: "127.0.0.1:" + ou.Port(), InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}

	// Fake K8s cluster with SC, Node labels, nacos-config Nacos, and Flyway Job reactor
	nacosCMNamespace, nacosCMName := nacosConfigMapRef()
	cs := fake.NewSimpleClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "managed-nfs", Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}}},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local-path"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"workload": "middleware", "kubernetes.io/arch": "amd64"}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: nacosCMNamespace, Name: nacosCMName}, Data: map[string]string{nacosCMURLKey: "http://10.0.0.99:8848", nacosCMUserKey: "nacos"}},
	)
	regSvc.kubeFn = func(string) (kubernetes.Interface, error) { return cs, nil }

	svc := NewMarketServiceWithDeps(repo, s3, regSvc, nil)

	// Upload tool image so env-hints returns it
	dir := t.TempDir()
	flyTar := filepath.Join(dir, "flyway.tar")
	writeTestImageTar(t, flyTar, "repo.local/tools/flyway:18.0.0", "amd64")
	if _, err := svc.ProcessUploadedArchive(ctx, flyTar, "flyway.tar", 0, "", "", "", nil, MarketUploadMetadata{AppType: "tool_image"}, "tester"); err != nil {
		t.Fatal(err)
	}

	hints, err := svc.GetClusterEnvHints(ctx, "c1")
	if err != nil {
		t.Fatalf("GetClusterEnvHints failed: %v", err)
	}
	if hints.DefaultStorageClass != "managed-nfs" || len(hints.StorageClasses) != 2 || len(hints.NodeLabelKeys) < 2 || len(hints.ToolImages) != 1 {
		t.Fatalf("unexpected env hints: %+v", hints)
	}
	if hints.DetectedNacosServers[0] != "http://10.0.0.99:8848" {
		t.Fatalf("expected detected nacos server http://10.0.0.99:8848, got %v", hints.DetectedNacosServers)
	}

	// Batch sync 4 images concurrently
	var arts []store.MarketImageArtifact
	fakeS3.buckets[config.DefaultMarketS3Bucket] = true
	for i := 0; i < 4; i++ {
		p := filepath.Join(dir, "img"+string(rune('a'+i))+".tar")
		dig := writeTestImageTar(t, p, "src.local/middle/svc-"+string(rune('a'+i))+":1.0.0", "amd64")
		raw, _ := os.ReadFile(p)
		key := "images/batch-" + string(rune('a'+i)) + ".tar"
		_, _ = s3.PutObjectStream(ctx, key, strings.NewReader(string(raw)), int64(len(raw)), "application/x-tar")
		art := store.MarketImageArtifact{
			ID: "art_" + string(rune('a'+i)), AppID: "app_batch", ChartVersionID: "cv_batch",
			SourceImage: "src.local/middle/svc-" + string(rune('a'+i)) + ":1.0.0", ImageTag: "1.0.0",
			Digest: dig, Arch: "amd64", OS: "linux", TarObjectKey: key, TarSize: int64(len(raw)),
		}
		_ = repo.UpsertImageArtifact(ctx, &art)
		arts = append(arts, art)
	}
	batchRes, err := regSvc.SyncChartImagesBatch(ctx, "c1", arts)
	if err != nil || batchRes.Total != 4 || batchRes.Synced != 4 || batchRes.Failed != 0 {
		t.Fatalf("SyncChartImagesBatch failed: res=%+v err=%v", batchRes, err)
	}

	// Pre-deploy Hooks (Flyway + Nacos) password redaction verification
	prevPoll, prevLoop := flywayJobPollInterval, allowLoopbackForTest
	flywayJobPollInterval, allowLoopbackForTest = 10*time.Millisecond, true
	defer func() { flywayJobPollInterval, allowLoopbackForTest = prevPoll, prevLoop }()

	cs.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		job.Status.Succeeded = 1
		return false, job, nil
	})
	nacosSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/auth/login"):
			_, _ = w.Write([]byte(`{"accessToken":"tok-test","tokenTtl":18000}`))
		case strings.Contains(r.URL.Path, "/namespaces") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"code":200,"data":[{"namespace":"seata-ns"}]}`))
		case strings.Contains(r.URL.Path, "/configs") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		case strings.Contains(r.URL.Path, "/configs") && r.Method == http.MethodPost:
			_, _ = w.Write([]byte("true"))
		default:
			_, _ = w.Write([]byte(`{"code":200}`))
		}
	}))
	defer nacosSrv.Close()
	nu, _ := url.Parse(nacosSrv.URL)

	hooksDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(hooksDir, "flyway", "mysql"), 0o755)
	_ = os.MkdirAll(filepath.Join(hooksDir, "nacos"), 0o755)
	_ = os.WriteFile(filepath.Join(hooksDir, "flyway", "mysql", "V1__init.sql"), []byte("SELECT 1;"), 0o644)
	_ = os.WriteFile(filepath.Join(hooksDir, "nacos", "seata.yml"), []byte("store:\n  db:\n    url: jdbc:mysql://old:3306/old\n"), 0o644)
	hooksSpec := DiscoverBundleHooks(hooksDir)
	hooksTGZ, err := PackHooksArchive(hooksDir, hooksSpec)
	if err != nil {
		t.Fatal(err)
	}
	hooksKey := "hooks/app_h/1.0.0/default-hooks.tar.gz"
	_, _, _ = s3.PutObjectStreamWithSHA256(ctx, hooksKey, strings.NewReader(string(hooksTGZ)), int64(len(hooksTGZ)), "application/gzip")
	hooksSpec.HooksObjectKey = hooksKey
	cmBytes, _ := json.Marshal(ChartStoredMeta{HooksSpec: hooksSpec})
	cvHook := &store.MarketChartVersion{ID: "cv_hook", AppID: "app_h", Version: "1.0.0", ChartMeta: cmBytes}

	var logs []string
	err = svc.executeDeployPreHooks(ctx, MarketDeployRequest{
		Cluster: "c1", Namespace: "app-ns", ReleaseName: "seata",
		Hooks: &MarketDeployHooksInput{
			Flyway: &MarketFlywayHookInput{
				Enabled: true, DBHost: "mysql.middle.svc", DBPort: 3306, DBName: "seata",
				DBUser: "root", DBPassword: "SuperSecretDBPassword!@#", ToolImage: "flyway:18.0.0",
			},
			Nacos: &MarketNacosHookInput{
				Enabled: true, Servers: []string{nu.Host}, Namespace: "seata-ns", Group: "SEATA_GROUP",
				Username: "nacos", Password: "SuperSecretNacosPassword!@#", DBPassword: "SuperSecretDBPassword!@#",
			},
		},
	}, cvHook, "mrt_hook_1", func(msg string) { logs = append(logs, msg) })
	if err != nil {
		t.Fatalf("executeDeployPreHooks failed: %v", err)
	}
	joinedLogs := strings.Join(logs, "\n")
	if strings.Contains(joinedLogs, "SuperSecretDBPassword") || strings.Contains(joinedLogs, "SuperSecretNacosPassword") {
		t.Fatalf("hooks logs leaked secret passwords: %s", joinedLogs)
	}
}
