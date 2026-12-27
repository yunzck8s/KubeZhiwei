package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	v1empty "github.com/google/go-containerregistry/pkg/v1/empty"
	v1layout "github.com/google/go-containerregistry/pkg/v1/layout"
	v1mutate "github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	v1types "github.com/google/go-containerregistry/pkg/v1/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type stubRegistryRepo struct {
	store.MarketRepository
	mu         sync.Mutex
	registries map[string]*store.ClusterRegistry
	syncRecs   []store.MarketImageSyncRecord
	touchedIDs []string
	touchCalls int
}

func newStubRegistryRepo() *stubRegistryRepo {
	return &stubRegistryRepo{registries: make(map[string]*store.ClusterRegistry)}
}

func (r *stubRegistryRepo) GetDefaultClusterRegistry(_ context.Context, cluster string) (*store.ClusterRegistry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg, ok := r.registries[cluster]; ok {
		cp := *reg
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (r *stubRegistryRepo) UpsertClusterRegistry(_ context.Context, reg *store.ClusterRegistry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg.ID == "" {
		reg.ID = "reg_" + reg.Cluster
	}
	cp := *reg
	r.registries[reg.Cluster] = &cp
	return nil
}

func (r *stubRegistryRepo) UpdateClusterRegistryHealth(_ context.Context, id, status, errText string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, reg := range r.registries {
		if reg.ID == id {
			reg.Status, reg.LastError = status, errText
		}
	}
	return nil
}

func (r *stubRegistryRepo) UpsertImageSyncRecord(_ context.Context, rec *store.MarketImageSyncRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec.ID == "" {
		rec.ID = "msr_" + rec.ArtifactID + "_" + rec.Cluster
	}
	for i := range r.syncRecs {
		if r.syncRecs[i].ArtifactID == rec.ArtifactID && r.syncRecs[i].Cluster == rec.Cluster {
			r.syncRecs[i] = *rec
			return nil
		}
	}
	r.syncRecs = append(r.syncRecs, *rec)
	return nil
}

func (r *stubRegistryRepo) ListImageSyncRecordsByArtifact(_ context.Context, artifactID string) ([]store.MarketImageSyncRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.MarketImageSyncRecord
	for _, rec := range r.syncRecs {
		if rec.ArtifactID == artifactID {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (r *stubRegistryRepo) TouchImageArtifactsLastUsed(_ context.Context, artifactIDs []string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touchCalls++
	r.touchedIDs = append(r.touchedIDs, artifactIDs...)
	return nil
}

func TestMarketRegistry_FourTierAutoDetectionAndPasswordRedaction(t *testing.T) {
	ctx := context.Background()
	repo := newStubRegistryRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), "")

	// Tier 2a: middle/zot
	csZot := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "master1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.10"}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "middle", Name: "zot"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 5000, NodePort: 30501}}}},
	)
	svc := NewMarketRegistryService(repo, s3)
	svc.kubeFn = func(string) (kubernetes.Interface, error) { return csZot, nil }
	svc.hostsPath = func() string { return filepath.Join(t.TempDir(), "missing-hosts") }

	r, err := svc.ResolveRegistry(ctx, "c1")
	if err != nil || r.RegistryType != "zot" || r.Source != "k8s_zot" || r.PullRegistry != "10.0.0.10:30501" {
		t.Fatalf("expected zot tier 2 detection, got %+v err=%v", r, err)
	}

	// Tier 2b: registry/registry-docker-registry
	csReg := fake.NewSimpleClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "registry", Name: "registry-docker-registry"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 5000}}}})
	svc.kubeFn = func(string) (kubernetes.Interface, error) { return csReg, nil }
	r, err = svc.ResolveRegistry(ctx, "c1")
	if err != nil || r.RegistryType != "docker_registry" || r.Source != "k8s_registry" {
		t.Fatalf("expected docker_registry tier 2b detection, got %+v err=%v", r, err)
	}

	// Tier 3a: hosts matches master1 IP + :30500 reachable -> single-node docker_registry
	hostsFile := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(hostsFile, []byte("10.0.0.11 harbor.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	csMaster := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "master1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.11"}}}})
	svc.kubeFn = func(string) (kubernetes.Interface, error) { return csMaster, nil }
	svc.hostsPath = func() string { return hostsFile }
	svc.tcpProbeFn = func(addr string, _ time.Duration) bool { return addr == "10.0.0.11:30500" }
	r, err = svc.ResolveRegistry(ctx, "c1")
	if err != nil || r.RegistryType != "docker_registry" || r.Source != "hosts_single_node" || r.PushEndpoint != "10.0.0.11:30500" {
		t.Fatalf("expected single-node hosts tier 3a, got %+v err=%v", r, err)
	}

	// Tier 3b: hosts IP != master1 IP -> Harbor with HostAlias ResolveIP
	if err := os.WriteFile(hostsFile, []byte("10.0.0.155 harbor.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err = svc.ResolveRegistry(ctx, "c1")
	if err != nil || r.RegistryType != "harbor" || r.Source != "hosts_harbor" || r.ResolveIP != "10.0.0.155" || r.PushEndpoint != "harbor.example.com" {
		t.Fatalf("expected harbor tier 3b, got %+v err=%v", r, err)
	}

	// Tier 4: DNS fallback
	svc.hostsPath = func() string { return filepath.Join(t.TempDir(), "missing") }
	svc.dnsLookup = func(context.Context, string) ([]string, error) { return []string{"172.16.1.9"}, nil }
	r, err = svc.ResolveRegistry(ctx, "c1")
	if err != nil || r.Source != "dns_fallback" || r.ResolveIP != "172.16.1.9" {
		t.Fatalf("expected dns_fallback tier 4, got %+v err=%v", r, err)
	}

	// Tier 1: PG record overrides everything + JSON redacts password
	view, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: "harbor.example.com", PullRegistry: "harbor.example.com",
		ResolveIP: "10.0.0.155", InsecureHTTP: true, Username: "admin", Password: "super-secret-password", ProjectPrefix: "kubernetes",
	})
	if err != nil || !view.HasPassword || view.Source != "pg" {
		t.Fatalf("UpsertRegistry failed: view=%+v err=%v", view, err)
	}
	rawJSON, _ := json.Marshal(view)
	if strings.Contains(string(rawJSON), "super-secret-password") {
		t.Fatalf("password leaked into serialized ClusterRegistryView: %s", string(rawJSON))
	}

	// C1: keep_existing_password MUST be rejected if endpoint/pull/resolveIP/username changes
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: "attacker.example.com:5000", PullRegistry: "harbor.example.com",
		ResolveIP: "10.0.0.155", InsecureHTTP: true, Username: "admin", KeepExistingPassword: true,
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when changing PushEndpoint with keep_existing_password, got %v", err)
	}
	if _, err := svc.TestRegistryConnection(ctx, &ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: "harbor.example.com", PullRegistry: "harbor.example.com",
		ResolveIP: "10.0.0.199", InsecureHTTP: true, Username: "admin", KeepExistingPassword: true,
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when changing ResolveIP with keep_existing_password in TestRegistryConnection, got %v", err)
	}
	// C1: TestRegistryConnection with keep_existing_password on a cluster with NO PG record must NOT leak env/default Harbor password
	if _, err := svc.TestRegistryConnection(ctx, &ClusterRegistryInput{
		Cluster: "c-no-pg", RegistryType: "harbor", PushEndpoint: "attacker.example.com", KeepExistingPassword: true,
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest when keep_existing_password has no stored PG record, got %v", err)
	}

	// H3: Reject SSRF targets (loopback, metadata, link-local, unspecified, invalid ResolveIP)
	for _, badIP := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "0.0.0.0", "100.100.100.200", "not-an-ip"} {
		if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
			Cluster: "c-ssrf", PushEndpoint: "harbor.example.com", ResolveIP: badIP,
		}); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("expected SSRF rejection for ResolveIP=%q, got %v", badIP, err)
		}
	}
}

func TestMarketRegistry_HostAliasBearerTokenAndSyncImage(t *testing.T) {
	ctx := context.Background()
	ociHandler := registry.New()

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/service/token", func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "admin" || p != "secret123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"valid-bearer-token"}`))
	})
	mux.HandleFunc("/api/v2.0/projects", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" && r.Header.Get("Authorization") != "Bearer valid-bearer-token" {
			u, _ := url.Parse(srvURL)
			// Simulate Harbor realm pointing to harbor.example.com:<port> while server listens on 127.0.0.1:<port>
			w.Header().Set("Www-Authenticate", `Bearer realm="http://harbor.example.com:`+u.Port()+`/service/token",service="harbor-registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ociHandler.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL
	u, _ := url.Parse(srv.URL)
	hostPort := "harbor.example.com:" + u.Port()

	repo := newStubRegistryRepo()
	fakeS3 := newFakeMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketRegistryService(repo, s3)
	svc.allowLoopbackForTest = true
	svc.kubeFn = func(string) (kubernetes.Interface, error) {
		return fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{Architecture: "amd64"}}}), nil
	}

	// Test HostAlias Transport routing harbor.example.com:<port> -> 127.0.0.1:<port>
	res, err := svc.TestRegistryConnection(ctx, &ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: hostPort, ResolveIP: "127.0.0.1",
		InsecureHTTP: true, Username: "admin", Password: "secret123", ProjectPrefix: "kubernetes",
	})
	if err != nil || !res.OK {
		t.Fatalf("TestRegistryConnection with HostAlias expected OK, got %+v err=%v", res, err)
	}

	// Test SyncImageToClusterRegistry pushing an image tar from S3 (using anonymous OCI registry without 401 on upload)
	ociSrv := httptest.NewServer(ociHandler)
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c2", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + ou.Port(), PullRegistry: "zot.middle.svc:5000",
		ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	imgTarPath := filepath.Join(t.TempDir(), "app.tar")
	dig := writeTestImageTar(t, imgTarPath, "source.local/demo/app:1.0.0", "amd64")
	imgBytes, err := os.ReadFile(imgTarPath)
	if err != nil {
		t.Fatal(err)
	}
	fakeS3.buckets[config.DefaultMarketS3Bucket] = true
	fakeS3.objects[config.DefaultMarketS3Bucket] = map[string]fakeMarketObject{
		"images/demo.tar": {data: imgBytes, contentType: "application/x-tar"},
	}

	art := store.MarketImageArtifact{
		ID: "art_1", AppID: "app_1", ChartVersionID: "mcv_1",
		SourceImage: "source.local/demo/app:1.0.0", ImageTag: "1.0.0", Digest: dig, Arch: "amd64", OS: "linux",
		TarObjectKey: "images/demo.tar", TarSize: int64(len(imgBytes)),
	}
	syncRec, err := svc.SyncImageToClusterRegistry(ctx, "c2", art)
	if err != nil || syncRec.Status != "synced" || syncRec.TargetImage != "zot.middle.svc:5000/demo/app:1.0.0" {
		t.Fatalf("first SyncImageToClusterRegistry failed: rec=%+v err=%v", syncRec, err)
	}
	// Second sync should short-circuit via remote.Head digest match even if S3 object is deleted
	delete(fakeS3.objects[config.DefaultMarketS3Bucket], "images/demo.tar")
	syncRec2, err := svc.SyncImageToClusterRegistry(ctx, "c2", art)
	if err != nil || syncRec2.Status != "synced" {
		t.Fatalf("second SyncImageToClusterRegistry expected remote.Head skip, got rec=%+v err=%v", syncRec2, err)
	}
}

func TestMarketRegistry_RejectsCrossHostRealmAndRedirectAndSyncsGzippedImage(t *testing.T) {
	ctx := context.Background()
	var leakedBasicAuth bool
	evilRealmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leakedBasicAuth = true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"token":"stolen"}`))
	}))
	defer evilRealmSrv.Close()

	// Registry returning cross-host WWW-Authenticate realm
	regRealmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Www-Authenticate", `Bearer realm="`+evilRealmSrv.URL+`/token",service="evil"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer regRealmSrv.Close()
	ru, _ := url.Parse(regRealmSrv.URL)

	svc := NewMarketRegistryService(newStubRegistryRepo(), nil)
	svc.allowLoopbackForTest = true
	res, err := svc.TestRegistryConnection(ctx, &ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: "harbor.example.com:" + ru.Port(),
		ResolveIP: "127.0.0.1", InsecureHTTP: true, Username: "admin", Password: "top-secret-password",
	})
	if err != nil || res.OK || leakedBasicAuth {
		t.Fatalf("expected cross-host realm rejection without BasicAuth leak, got res=%+v leaked=%v err=%v", res, leakedBasicAuth, err)
	}

	// Registry returning cross-host HTTP 302 redirect
	regRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilRealmSrv.URL+"/v2/", http.StatusFound)
	}))
	defer regRedirSrv.Close()
	rdu, _ := url.Parse(regRedirSrv.URL)
	resRedir, err := svc.TestRegistryConnection(ctx, &ClusterRegistryInput{
		Cluster: "c1", RegistryType: "harbor", PushEndpoint: "harbor.example.com:" + rdu.Port(),
		ResolveIP: "127.0.0.1", InsecureHTTP: true, Username: "admin", Password: "top-secret-password",
	})
	if err != nil || resRedir.OK || leakedBasicAuth {
		t.Fatalf("expected cross-host redirect rejection, got res=%+v leaked=%v err=%v", resRedir, leakedBasicAuth, err)
	}

	// H5: loadImageFromTarForSync handles gzipped .tar.gz image archive
	dir := t.TempDir()
	rawTar := filepath.Join(dir, "img.tar")
	dig := writeTestImageTar(t, rawTar, "repo.local/demo/gz:1.2.3", "amd64")
	rawBytes, err := os.ReadFile(rawTar)
	if err != nil {
		t.Fatal(err)
	}
	gzTar := filepath.Join(dir, "img.tar.gz")
	if err := os.WriteFile(gzTar, gzipBytes(t, rawBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	img, err := loadImageFromTarForSync(gzTar, "repo.local/demo/gz:1.2.3")
	if err != nil {
		t.Fatalf("loadImageFromTarForSync(.tar.gz) failed: %v", err)
	}
	gotDig, err := img.Digest()
	if err != nil || gotDig.String() != dig {
		t.Fatalf("digest mismatch = (%s, %v), want %s", gotDig.String(), err, dig)
	}
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMarketRegistry_SyncChartImagesBatchGroupedTarAndHeadSkip(t *testing.T) {
	ctx := context.Background()
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)

	repo := newStubRegistryRepo()
	cntS3 := newCountingMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(cntS3, config.DefaultMarketS3Bucket)
	svc := NewMarketRegistryService(repo, s3)
	svc.allowLoopbackForTest = true
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-batch", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + ou.Port(),
		PullRegistry: "zot.middle.svc:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}

	tarPath := filepath.Join(t.TempDir(), "multi.tar")
	refs := []string{
		"source.local/demo/svc-a:1.0.0",
		"source.local/demo/svc-b:1.0.0",
		"source.local/demo/svc-c:1.0.0",
	}
	digests := writeTestMultiImageTar(t, tarPath, refs)
	tarBytes, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	const sharedKey = "images/app_1/archives/0123456789abcdef.tar"
	cntS3.buckets[config.DefaultMarketS3Bucket] = true
	cntS3.objects[config.DefaultMarketS3Bucket] = map[string]fakeMarketObject{
		sharedKey: {data: tarBytes, contentType: "application/x-tar"},
	}

	arts := []store.MarketImageArtifact{
		{ID: "art_a", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: refs[0], ImageTag: "1.0.0", Digest: digests[refs[0]], Arch: "amd64", OS: "linux", TarObjectKey: sharedKey, TarSize: int64(len(tarBytes))},
		{ID: "art_b", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: refs[1], ImageTag: "1.0.0", Digest: digests[refs[1]], Arch: "amd64", OS: "linux", TarObjectKey: sharedKey, TarSize: int64(len(tarBytes))},
		{ID: "art_c", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: refs[2], ImageTag: "1.0.0", Digest: digests[refs[2]], Arch: "amd64", OS: "linux", TarObjectKey: sharedKey, TarSize: int64(len(tarBytes))},
	}

	res1, err := svc.SyncChartImagesBatch(ctx, "c-batch", arts)
	if err != nil || res1.Total != 3 || res1.Synced != 3 || res1.Failed != 0 {
		t.Fatalf("first SyncChartImagesBatch failed: res=%+v err=%v", res1, err)
	}
	if gets := cntS3.getCount(sharedKey); gets != 1 {
		t.Fatalf("expected S3 GetObject called ONCE for shared tar %s, got %d", sharedKey, gets)
	}
	for _, r := range res1.Records {
		if r.Status != "synced" {
			t.Fatalf("expected synced record, got %+v", r)
		}
	}

	// Second call: all digests match remote.Head -> 0 S3 GetObject calls
	cntS3.resetCounts()
	res2, err := svc.SyncChartImagesBatch(ctx, "c-batch", arts)
	if err != nil || res2.Total != 3 || res2.Synced != 3 || res2.Failed != 0 {
		t.Fatalf("second SyncChartImagesBatch failed: res=%+v err=%v", res2, err)
	}
	if gets := cntS3.getCount(sharedKey); gets != 0 {
		t.Fatalf("expected S3 GetObject called 0 times when remote.Head matches, got %d", gets)
	}
}

type testMultiArchOCIFixture struct {
	tarPath     string
	tarBytes    []byte
	index       v1.ImageIndex
	indexDigest string
	amd64Digest string
	arm64Digest string
}

func buildMultiArchOCITarForTest(t *testing.T, sourceImage string) testMultiArchOCIFixture {
	t.Helper()
	dir := t.TempDir()
	ociDir := filepath.Join(dir, "oci-multi-arch")
	lp, err := v1layout.Write(ociDir, v1empty.Index)
	if err != nil {
		t.Fatalf("layout.Write: %v", err)
	}
	imgAMD64 := makeTestOCIImageWithLayer(t, "amd64", []byte("amd64-payload-"+sourceImage))
	imgARM64 := makeTestOCIImageWithLayer(t, "arm64", []byte("arm64-payload-"+sourceImage))
	mtAMD64, _ := imgAMD64.MediaType()
	mtARM64, _ := imgARM64.MediaType()
	dAMD64, _ := imgAMD64.Digest()
	dARM64, _ := imgARM64.Digest()

	idx := v1mutate.IndexMediaType(v1empty.Index, v1types.OCIImageIndex)
	idx = v1mutate.AppendManifests(idx,
		v1mutate.IndexAddendum{
			Add: imgAMD64,
			Descriptor: v1.Descriptor{
				MediaType: mtAMD64,
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		},
		v1mutate.IndexAddendum{
			Add: imgARM64,
			Descriptor: v1.Descriptor{
				MediaType: mtARM64,
				Platform:  &v1.Platform{OS: "linux", Architecture: "arm64"},
			},
		},
	)
	if err := lp.AppendIndex(idx, v1layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.ref.name": sourceImage,
	})); err != nil {
		t.Fatalf("AppendIndex: %v", err)
	}
	idxDig, err := idx.Digest()
	if err != nil {
		t.Fatalf("idx.Digest: %v", err)
	}
	tarBytes := packDirToTarBytes(t, ociDir)
	tarPath := filepath.Join(dir, "multi-arch.tar")
	if err := os.WriteFile(tarPath, tarBytes, 0o644); err != nil {
		t.Fatalf("write tar: %v", err)
	}
	return testMultiArchOCIFixture{
		tarPath:     tarPath,
		tarBytes:    tarBytes,
		index:       idx,
		indexDigest: idxDig.String(),
		amd64Digest: dAMD64.String(),
		arm64Digest: dARM64.String(),
	}
}

func TestLoadImageFromTarForArtifact_MultiArchOCIExactMatchAndMismatch(t *testing.T) {
	const srcRef = "repo.local/demo/multi:1.2.3"
	fix := buildMultiArchOCITarForTest(t, srcRef)

	parsed, err := ParseImageTar(fix.tarPath)
	if err != nil {
		t.Fatalf("ParseImageTar(multi-arch) failed: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("expected 2 parsed images, got %d (%+v)", len(parsed), parsed)
	}
	for _, p := range parsed {
		if p.IndexDigest != fix.indexDigest {
			t.Fatalf("expected IndexDigest=%s on parsed image %+v", fix.indexDigest, p)
		}
	}

	// Exact digest match for arm64 (must NOT pick amd64)
	armImg, err := LoadImageFromTarForArtifact(fix.tarPath, srcRef, fix.arm64Digest, "arm64")
	if err != nil {
		t.Fatalf("LoadImageFromTarForArtifact(arm64 by digest) failed: %v", err)
	}
	gotArmDig, _ := armImg.Digest()
	gotArmCfg, _ := armImg.ConfigFile()
	if gotArmDig.String() != fix.arm64Digest || gotArmCfg.Architecture != "arm64" {
		t.Fatalf("expected arm64 (%s), got arch=%s digest=%s", fix.arm64Digest, gotArmCfg.Architecture, gotArmDig.String())
	}

	// Arch-only match when wantDigest is empty (must pick arm64, never blindly amd64)
	armByArch, err := LoadImageFromTarForArtifact(fix.tarPath, srcRef, "", "arm64")
	if err != nil {
		t.Fatalf("LoadImageFromTarForArtifact(arm64 by arch) failed: %v", err)
	}
	gotByArchDig, _ := armByArch.Digest()
	if gotByArchDig.String() != fix.arm64Digest {
		t.Fatalf("expected arm64 digest %s, got %s", fix.arm64Digest, gotByArchDig.String())
	}

	// Missing arch must return explicit error instead of falling back to amd64
	if _, err := LoadImageFromTarForArtifact(fix.tarPath, srcRef, "", "s390x"); err == nil {
		t.Fatal("expected explicit error for missing arch s390x")
	}
	// Wrong digest must return explicit error even if arch exists
	if _, err := LoadImageFromTarForArtifact(fix.tarPath, srcRef, "sha256:0000000000000000000000000000000000000000000000000000000000000000", "arm64"); err == nil {
		t.Fatal("expected explicit error for mismatched digest")
	}

	// LoadOCIImageIndexFromTar loads exact index matching IndexDigest
	loadedIdx, err := LoadOCIImageIndexFromTar(fix.tarPath, srcRef, fix.indexDigest)
	if err != nil {
		t.Fatalf("LoadOCIImageIndexFromTar failed: %v", err)
	}
	gotIdxDig, _ := loadedIdx.Digest()
	if gotIdxDig.String() != fix.indexDigest {
		t.Fatalf("expected index digest %s, got %s", fix.indexDigest, gotIdxDig.String())
	}
}

func TestMarketRegistry_SyncChartImagesBatch_MultiArchWriteIndexAndDigestMismatch(t *testing.T) {
	ctx := context.Background()
	ociSrv := httptest.NewServer(registry.New())
	defer ociSrv.Close()
	ou, _ := url.Parse(ociSrv.URL)

	repo := newStubRegistryRepo()
	cntS3 := newCountingMarketS3Client()
	s3 := NewMarketS3ServiceWithClient(cntS3, config.DefaultMarketS3Bucket)
	svc := NewMarketRegistryService(repo, s3)
	svc.allowLoopbackForTest = true
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-multi", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + ou.Port(),
		PullRegistry: "zot.middle.svc:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}

	const srcRef = "source.local/demo/multi:2.0.0"
	fix := buildMultiArchOCITarForTest(t, srcRef)
	const tarKey = "images/app_1/archives/multi-arch.tar"
	cntS3.buckets[config.DefaultMarketS3Bucket] = true
	cntS3.objects[config.DefaultMarketS3Bucket] = map[string]fakeMarketObject{
		tarKey: {data: fix.tarBytes, contentType: "application/x-tar"},
	}

	arts := []store.MarketImageArtifact{
		{ID: "art_amd64", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: srcRef, ImageTag: "2.0.0", Digest: fix.amd64Digest, IndexDigest: fix.indexDigest, Arch: "amd64", OS: "linux", TarObjectKey: tarKey, TarSize: int64(len(fix.tarBytes))},
		{ID: "art_arm64", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: srcRef, ImageTag: "2.0.0", Digest: fix.arm64Digest, IndexDigest: fix.indexDigest, Arch: "arm64", OS: "linux", TarObjectKey: tarKey, TarSize: int64(len(fix.tarBytes))},
	}

	res, err := svc.SyncChartImagesBatch(ctx, "c-multi", arts)
	if err != nil || res.Synced != 2 || res.Failed != 0 {
		t.Fatalf("multi-arch SyncChartImagesBatch failed: res=%+v err=%v", res, err)
	}
	if gets := cntS3.getCount(tarKey); gets != 1 {
		t.Fatalf("expected 1 S3 GetObject for multi-arch tar, got %d", gets)
	}
	if !slices.Contains(repo.touchedIDs, "art_amd64") || !slices.Contains(repo.touchedIDs, "art_arm64") {
		t.Fatalf("expected TouchImageArtifactsLastUsed to include both arch artifacts, got %v", repo.touchedIDs)
	}

	// Verify target registry holds the full multi-arch OCI Index (amd64 did NOT overwrite arm64)
	pushRefStr, _, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+ou.Port(), "zot.middle.svc:5000", "kubernetes", srcRef, "2.0.0")
	dstRef, err := name.ParseReference(pushRefStr, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	tr := buildRegistryTransportWithOpts("harbor.example.com:"+ou.Port(), "127.0.0.1", true, "", true)
	remoteIdx, err := remote.Index(dstRef, remote.WithContext(ctx), remote.WithTransport(tr))
	if err != nil {
		t.Fatalf("remote.Index failed: %v", err)
	}
	remoteIdxDig, _ := remoteIdx.Digest()
	if remoteIdxDig.String() != fix.indexDigest {
		t.Fatalf("expected remote index digest %s, got %s", fix.indexDigest, remoteIdxDig.String())
	}
	im, _ := remoteIdx.IndexManifest()
	if len(im.Manifests) != 2 {
		t.Fatalf("expected 2 platform manifests in pushed index, got %d", len(im.Manifests))
	}

	// Phase 1 remote.Head should recognize IndexDigest and short-circuit without S3
	delete(fakeMarketObjectsOrInit(cntS3), tarKey)
	cntS3.resetCounts()
	repo.touchedIDs = nil
	resHead, err := svc.SyncChartImagesBatch(ctx, "c-multi", arts)
	if err != nil || resHead.Synced != 2 || cntS3.getCount(tarKey) != 0 {
		t.Fatalf("expected Phase 1 remote.Head IndexDigest skip, got res=%+v gets=%d err=%v", resHead, cntS3.getCount(tarKey), err)
	}
	if !slices.Contains(repo.touchedIDs, "art_amd64") || !slices.Contains(repo.touchedIDs, "art_arm64") {
		t.Fatalf("expected TouchImageArtifactsLastUsed on Phase 1 Head-skip, got %v", repo.touchedIDs)
	}

	// Single-arch arm64 push to a separate cluster must push arm64 (never overwritten by amd64)
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-arm", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + ou.Port(),
		PullRegistry: "zot.middle.svc:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "armproj",
	}); err != nil {
		t.Fatal(err)
	}
	cntS3.objects[config.DefaultMarketS3Bucket][tarKey] = fakeMarketObject{data: fix.tarBytes, contentType: "application/x-tar"}
	armOnly := store.MarketImageArtifact{
		ID: "art_arm_only", AppID: "app_1", ChartVersionID: "mcv_2",
		SourceImage: srcRef, ImageTag: "2.0.0",
		Digest: fix.arm64Digest, Arch: "arm64", OS: "linux", TarObjectKey: tarKey,
	}
	// Dedicated fresh registry server for single-arch arm64 push verification
	armSrv := httptest.NewServer(registry.New())
	defer armSrv.Close()
	au, _ := url.Parse(armSrv.URL)
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-arm-only", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + au.Port(),
		PullRegistry: "zot.middle.svc:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	armRec, err := svc.SyncImageToClusterRegistry(ctx, "c-arm-only", armOnly)
	if err != nil || armRec.Status != "synced" {
		t.Fatalf("SyncImageToClusterRegistry(arm64) failed: rec=%+v err=%v", armRec, err)
	}
	armPushStr, _, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+au.Port(), "zot.middle.svc:5000", "kubernetes", srcRef, "2.0.0")
	armDstRef, _ := name.ParseReference(armPushStr, name.Insecure)
	armTr := buildRegistryTransportWithOpts("harbor.example.com:"+au.Port(), "127.0.0.1", true, "", true)
	pushedArm, err := remote.Image(armDstRef, remote.WithContext(ctx), remote.WithTransport(armTr))
	if err != nil {
		t.Fatalf("remote.Image(arm64) failed: %v", err)
	}
	pushedArmDig, _ := pushedArm.Digest()
	pushedArmCfg, _ := pushedArm.ConfigFile()
	if pushedArmDig.String() != fix.arm64Digest || pushedArmCfg.Architecture != "arm64" {
		t.Fatalf("expected pushed arm64 (%s), got arch=%s digest=%s", fix.arm64Digest, pushedArmCfg.Architecture, pushedArmDig.String())
	}

	// Digest mismatch rejection: must fail fast BEFORE remote.Write
	badSrv := httptest.NewServer(registry.New())
	defer badSrv.Close()
	bu, _ := url.Parse(badSrv.URL)
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-bad-dig", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + bu.Port(),
		PullRegistry: "zot.middle.svc:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	badArt := armOnly
	badArt.ID = "art_bad_dig"
	badArt.Digest = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	if _, err := svc.SyncImageToClusterRegistry(ctx, "c-bad-dig", badArt); err == nil {
		t.Fatal("expected SyncImageToClusterRegistry to fail on digest mismatch")
	}
	badPushStr, _, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+bu.Port(), "zot.middle.svc:5000", "kubernetes", srcRef, "2.0.0")
	badDstRef, _ := name.ParseReference(badPushStr, name.Insecure)
	badTr := buildRegistryTransportWithOpts("harbor.example.com:"+bu.Port(), "127.0.0.1", true, "", true)
	if _, herr := remote.Head(badDstRef, remote.WithContext(ctx), remote.WithTransport(badTr)); herr == nil {
		t.Fatal("expected target registry NOT to receive manifest on digest mismatch")
	}
}

func fakeMarketObjectsOrInit(c *countingMarketS3Client) map[string]fakeMarketObject {
	if c.objects[config.DefaultMarketS3Bucket] == nil {
		c.objects[config.DefaultMarketS3Bucket] = make(map[string]fakeMarketObject)
	}
	return c.objects[config.DefaultMarketS3Bucket]
}

func TestMarketRegistry_EvictedCrossRegistryFallbackAndNoSourceError(t *testing.T) {
	ctx := context.Background()
	srcSrv := httptest.NewServer(registry.New())
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(registry.New())
	defer dstSrv.Close()
	su, _ := url.Parse(srcSrv.URL)
	du, _ := url.Parse(dstSrv.URL)

	repo := newStubRegistryRepo()
	fakeS3 := newFakeMarketS3Client()
	fakeS3.buckets[config.DefaultMarketS3Bucket] = true
	s3 := NewMarketS3ServiceWithClient(fakeS3, config.DefaultMarketS3Bucket)
	svc := NewMarketRegistryService(repo, s3)
	svc.allowLoopbackForTest = true

	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-src", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + su.Port(),
		PullRegistry: "src.reg:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "c-dst", RegistryType: "zot", PushEndpoint: "harbor.example.com:" + du.Port(),
		PullRegistry: "dst.reg:5000", ResolveIP: "127.0.0.1", InsecureHTTP: true, ProjectPrefix: "kubernetes",
	}); err != nil {
		t.Fatal(err)
	}

	// Seed source registry with a multi-arch OCI index directly
	const srcImage = "source.local/demo/evicted-app:3.0.0"
	fix := buildMultiArchOCITarForTest(t, srcImage)
	srcPushStr, srcPullStr, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+su.Port(), "src.reg:5000", "kubernetes", srcImage, "3.0.0")
	srcRef, _ := name.ParseReference(srcPushStr, name.Insecure)
	srcTr := buildRegistryTransportWithOpts("harbor.example.com:"+su.Port(), "127.0.0.1", true, "", true)
	if err := remote.WriteIndex(srcRef, fix.index, remote.WithContext(ctx), remote.WithTransport(srcTr)); err != nil {
		t.Fatalf("seed source registry index failed: %v", err)
	}

	evictedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	arts := []store.MarketImageArtifact{
		{
			ID: "art_ev_amd64", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: srcImage, ImageTag: "3.0.0",
			Digest: fix.amd64Digest, IndexDigest: fix.indexDigest, Arch: "amd64", OS: "linux",
			TarObjectKey: "images/app_1/archives/evicted.tar", TarStatus: "evicted", TarEvictedAt: &evictedAt,
		},
		{
			ID: "art_ev_arm64", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: srcImage, ImageTag: "3.0.0",
			Digest: fix.arm64Digest, IndexDigest: fix.indexDigest, Arch: "arm64", OS: "linux",
			TarObjectKey: "images/app_1/archives/evicted.tar", TarStatus: "evicted", TarEvictedAt: &evictedAt,
		},
	}
	for _, a := range arts {
		_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
			ArtifactID: a.ID, ChartVersionID: a.ChartVersionID, Cluster: "c-src",
			TargetImage: srcPullStr, Digest: a.Digest, Status: "synced", ProgressPct: 100,
		})
	}

	// L1 cross-registry stream copy (no S3 object present)
	res, err := svc.SyncChartImagesBatch(ctx, "c-dst", arts)
	if err != nil || res.Synced != 2 || res.Failed != 0 {
		t.Fatalf("expected evicted L1 cross-registry copy to succeed, got res=%+v err=%v", res, err)
	}
	if !slices.Contains(repo.touchedIDs, "art_ev_amd64") || !slices.Contains(repo.touchedIDs, "art_ev_arm64") {
		t.Fatalf("expected TouchImageArtifactsLastUsed after evicted copy, got %v", repo.touchedIDs)
	}
	dstPushStr, _, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+du.Port(), "dst.reg:5000", "kubernetes", srcImage, "3.0.0")
	dstRef, _ := name.ParseReference(dstPushStr, name.Insecure)
	dstTr := buildRegistryTransportWithOpts("harbor.example.com:"+du.Port(), "127.0.0.1", true, "", true)
	dstDesc, err := remote.Head(dstRef, remote.WithContext(ctx), remote.WithTransport(dstTr))
	if err != nil || dstDesc.Digest.String() != fix.indexDigest {
		t.Fatalf("expected dst registry index digest %s, got %v err=%v", fix.indexDigest, dstDesc, err)
	}

	// Also verify S3 ErrMarketObjectNotFound fallback on SyncImageToClusterRegistry (even if TarStatus == "stored")
	singleImg := makeTestOCIImageWithLayer(t, "amd64", []byte("single-evicted-s3-missing"))
	singleDig, _ := singleImg.Digest()
	const singleSrc = "source.local/demo/s3-missing:1.0.0"
	srcSinglePush, srcSinglePull, _, _ := BuildTargetImageRefSmart("harbor.example.com:"+su.Port(), "src.reg:5000", "kubernetes", singleSrc, "1.0.0")
	srcSingleRef, _ := name.ParseReference(srcSinglePush, name.Insecure)
	if err := remote.Write(srcSingleRef, singleImg, remote.WithContext(ctx), remote.WithTransport(srcTr)); err != nil {
		t.Fatal(err)
	}
	singleArt := store.MarketImageArtifact{
		ID: "art_s3_missing", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: singleSrc, ImageTag: "1.0.0",
		Digest: singleDig.String(), Arch: "amd64", OS: "linux", TarObjectKey: "images/app_1/archives/missing.tar", TarStatus: "stored",
	}
	_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
		ArtifactID: singleArt.ID, ChartVersionID: singleArt.ChartVersionID, Cluster: "c-src",
		TargetImage: srcSinglePull, Digest: singleArt.Digest, Status: "synced", ProgressPct: 100,
	})
	singleRec, err := svc.SyncImageToClusterRegistry(ctx, "c-dst", singleArt)
	if err != nil || singleRec.Status != "synced" {
		t.Fatalf("expected S3 ErrMarketObjectNotFound fallback copy to succeed, got rec=%+v err=%v", singleRec, err)
	}

	// L2 no-source error: evicted artifact with no synced peer cluster returns ErrMarketArtifactEvicted
	orphanArt := store.MarketImageArtifact{
		ID: "art_ev_orphan", AppID: "app_1", ChartVersionID: "mcv_1", SourceImage: "source.local/demo/orphan:9.9.9", ImageTag: "9.9.9",
		Digest: "sha256:1111111111111111111111111111111111111111111111111111111111111111", Arch: "arm64", OS: "linux",
		TarObjectKey: "images/app_1/archives/orphan.tar", TarStatus: "evicted", TarEvictedAt: &evictedAt,
	}
	// SSRF guard: unsafe source registry (metadata IP) must be skipped, falling through to ErrMarketArtifactEvicted
	_ = repo.UpsertClusterRegistry(ctx, &store.ClusterRegistry{
		Cluster: "c-ssrf-src", Name: "pull:ssrf.local:5000", RegistryType: "zot",
		Endpoint: "ssrf.local:5000", HostAliasIP: "169.254.169.254", InsecureTLS: true, IsDefault: true,
	})
	_ = repo.UpsertImageSyncRecord(ctx, &store.MarketImageSyncRecord{
		ArtifactID: orphanArt.ID, ChartVersionID: orphanArt.ChartVersionID, Cluster: "c-ssrf-src",
		TargetImage: "ssrf.local:5000/demo/orphan:9.9.9", Digest: orphanArt.Digest, Status: "synced", ProgressPct: 100,
	})
	if _, err := svc.SyncImageToClusterRegistry(ctx, "c-dst", orphanArt); !errors.Is(err, ErrMarketArtifactEvicted) {
		t.Fatalf("expected ErrMarketArtifactEvicted when no live peer exists, got %v", err)
	} else if !strings.Contains(err.Error(), "2026-12-01T10:00:00Z") || !strings.Contains(err.Error(), "arm64") {
		t.Fatalf("expected actionable evicted error with timestamp and arch, got %q", err.Error())
	}

	// Batch sync of evicted orphan also surfaces ErrMarketArtifactEvicted
	batchOrphanRes, batchErr := svc.SyncChartImagesBatch(ctx, "c-dst", []store.MarketImageArtifact{orphanArt})
	if !errors.Is(batchErr, ErrMarketArtifactEvicted) || batchOrphanRes.Failed != 1 {
		t.Fatalf("expected batch ErrMarketArtifactEvicted, got res=%+v err=%v", batchOrphanRes, batchErr)
	}
}

func TestMarketRegistry_ClassifyBundleUploadRehydrateAndStrict409(t *testing.T) {
	app := &store.MarketApp{ID: "app_1", Slug: "demo", Name: "demo", LatestVersion: "1.0.0"}
	cv := &store.MarketChartVersion{
		ID: "mcv_1", AppID: "app_1", Version: "1.0.0", AppVersion: "1.0.0",
		ChartMeta: json.RawMessage(`{"template_digest":"tmpl-1","non_image_values_digest":"vals-1"}`),
	}
	const dig1 = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const dig2 = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	parsedFull := &ParsedMarketBundle{
		ChartName: "demo", ChartVersion: "1.0.0", AppVersion: "1.0.0",
		TemplateDigest: "tmpl-1", NonImageValuesDigest: "vals-1",
		Images: []ParsedMarketImage{{SourceImage: "repo.local/demo/app:1.0.0", ImageName: "demo/app", ImageTag: "1.0.0", Arch: "amd64", Digest: dig1}},
	}
	parsedImgOnly := &ParsedMarketBundle{
		IsImageOnly: true,
		Images:      parsedFull.Images,
	}

	// 1. Existing stored artifact -> duplicate
	storedArts := []store.MarketImageArtifact{{
		ID: "mia_1", AppID: "app_1", ChartVersionID: "mcv_1",
		SourceImage: "repo.local/demo/app:1.0.0", ImageTag: "1.0.0", Arch: "amd64", Digest: dig1, TarStatus: "stored",
	}}
	clsDup, err := ClassifyBundleUpload(app, cv, storedArts, storedArts, parsedFull)
	if err != nil || clsDup.ChangeType != "duplicate" || clsDup.Outcome != "duplicate" || !clsDup.AlreadyExists {
		t.Fatalf("expected duplicate for stored artifact, got cls=%+v err=%v", clsDup, err)
	}

	// 2. Existing evicted artifact (same digest) -> rehydrate (full bundle & image_only)
	evictedArts := []store.MarketImageArtifact{{
		ID: "mia_1", AppID: "app_1", ChartVersionID: "mcv_1",
		SourceImage: "repo.local/demo/app:1.0.0", ImageTag: "1.0.0", Arch: "amd64", Digest: dig1, TarStatus: "evicted",
	}}
	for _, tc := range []struct {
		name string
		b    *ParsedMarketBundle
	}{
		{"full bundle", parsedFull},
		{"image_only bundle", parsedImgOnly},
	} {
		cls, cerr := ClassifyBundleUpload(app, cv, evictedArts, evictedArts, tc.b)
		if cerr != nil || cls.ChangeType != "rehydrate" || cls.Outcome != "rehydrated" || cls.AlreadyExists {
			t.Fatalf("%s: expected rehydrate/rehydrated with AlreadyExists=false, got cls=%+v err=%v", tc.name, cls, cerr)
		}
	}

	// 3. Different digest for same tag/arch (even when evicted) -> strict 409 ErrMarketConflict
	conflictBundle := &ParsedMarketBundle{
		ChartName: "demo", ChartVersion: "1.0.0", AppVersion: "1.0.0",
		TemplateDigest: "tmpl-1", NonImageValuesDigest: "vals-1",
		Images: []ParsedMarketImage{{SourceImage: "repo.local/demo/app:1.0.0", ImageName: "demo/app", ImageTag: "1.0.0", Arch: "amd64", Digest: dig2}},
	}
	if _, err := ClassifyBundleUpload(app, cv, evictedArts, evictedArts, conflictBundle); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected strict 409 ErrMarketConflict when digest differs on evicted tag, got %v", err)
	}
}

func TestMarketRegistry_ClusterIPZotDiscoversNodePortProxyAndRejectsClusterLocalPullRegistry(t *testing.T) {
	ctx := context.Background()
	prevInCluster := config.InClusterMode
	config.InClusterMode = true
	t.Cleanup(func() { config.InClusterMode = prevInCluster })

	// 1. ClusterIP middle/zot (NodePort=0) + frontend/nginx-proxy (5000:30500/TCP)
	csWithProxy := fake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "master1"},
			Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.3.33"}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "middle", Name: "zot"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Ports: []corev1.ServicePort{{Port: 5000}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "frontend", Name: "nginx-proxy"},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Ports: []corev1.ServicePort{
				{Port: 8080, NodePort: 30010},
				{Port: 5000, NodePort: 30500},
			}},
		},
	)
	repo := newStubRegistryRepo()
	s3 := NewMarketS3ServiceWithClient(newFakeMarketS3Client(), "")
	svc := NewMarketRegistryService(repo, s3)
	svc.kubeFn = func(string) (kubernetes.Interface, error) { return csWithProxy, nil }
	svc.hostsPath = func() string { return filepath.Join(t.TempDir(), "missing-hosts") }
	svc.tcpProbeFn = func(string, time.Duration) bool { return false }

	reg, err := svc.ResolveRegistry(ctx, "tst-1")
	if err != nil {
		t.Fatalf("ResolveRegistry(ClusterIP + nginx-proxy) failed: %v", err)
	}
	if reg.RegistryType != "zot" || reg.Source != "k8s_zot" ||
		reg.PushEndpoint != "zot.middle.svc.cluster.local:5000" ||
		reg.PullRegistry != "10.0.3.33:30500" {
		t.Fatalf("unexpected resolved zot proxy registry: %+v", reg)
	}

	// 2. Fallback when no proxy Service is listed but node:30500 TCP probe succeeds
	csTCPOnly := fake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "master1"},
			Status:     corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.3.33"}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "middle", Name: "zot"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Ports: []corev1.ServicePort{{Port: 5000}}},
		},
	)
	svc.kubeFn = func(string) (kubernetes.Interface, error) { return csTCPOnly, nil }
	svc.tcpProbeFn = func(addr string, _ time.Duration) bool { return addr == "10.0.3.33:30500" }
	regProbe, err := svc.ResolveRegistry(ctx, "tst-2")
	if err != nil {
		t.Fatalf("ResolveRegistry(ClusterIP + TCP probe 30500) failed: %v", err)
	}
	if regProbe.PushEndpoint != "zot.middle.svc.cluster.local:5000" || regProbe.PullRegistry != "10.0.3.33:30500" {
		t.Fatalf("unexpected TCP-probed zot registry: %+v", regProbe)
	}

	// 3. UpsertRegistry rejects cluster-internal *.svc / *.svc.cluster.local pull_registry when allowLoopbackForTest=false
	for _, tc := range []struct {
		name string
		in   ClusterRegistryInput
	}{
		{
			name: "explicit svc.cluster.local pull_registry",
			in: ClusterRegistryInput{
				Cluster: "tst-1", RegistryType: "zot",
				PushEndpoint: "zot.middle.svc.cluster.local:5000",
				PullRegistry: "zot.middle.svc.cluster.local:5000",
				InsecureHTTP: true,
			},
		},
		{
			name: "empty pull_registry inheriting svc.cluster.local push_endpoint",
			in: ClusterRegistryInput{
				Cluster: "tst-1", RegistryType: "zot",
				PushEndpoint: "zot.middle.svc.cluster.local:5000",
				InsecureHTTP: true,
			},
		},
	} {
		if _, err := svc.UpsertRegistry(ctx, tc.in); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest for cluster-internal pull_registry, got %v", tc.name, err)
		}
	}

	// 4. UpsertRegistry accepts cluster-internal push_endpoint paired with external NodePort pull_registry
	view, err := svc.UpsertRegistry(ctx, ClusterRegistryInput{
		Cluster: "tst-1", RegistryType: "zot",
		PushEndpoint:  "zot.middle.svc.cluster.local:5000",
		PullRegistry:  "10.0.3.33:30500",
		InsecureHTTP:  true,
		ProjectPrefix: "kubernetes",
	})
	if err != nil {
		t.Fatalf("expected valid split push/pull registry upsert to succeed, got %v", err)
	}
	if view.PushEndpoint != "zot.middle.svc.cluster.local:5000" || view.PullRegistry != "10.0.3.33:30500" {
		t.Fatalf("unexpected saved view: %+v", view)
	}
}
