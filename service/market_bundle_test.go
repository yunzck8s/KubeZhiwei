package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	v1empty "github.com/google/go-containerregistry/pkg/v1/empty"
	v1layout "github.com/google/go-containerregistry/pkg/v1/layout"
	v1mutate "github.com/google/go-containerregistry/pkg/v1/mutate"
	v1static "github.com/google/go-containerregistry/pkg/v1/static"
	v1tarball "github.com/google/go-containerregistry/pkg/v1/tarball"
	v1types "github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/ulikunitz/xz"
	"helm.sh/helm/v3/pkg/chart"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type tarEntrySpec struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

func writeTestTarGZ(t *testing.T, path string, entries []tarEntrySpec) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create archive %s: %v", path, err)
	}
	defer f.Close()
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", e.name, err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
}

func writeTestImageTar(t *testing.T, path, refStr, arch string) string {
	t.Helper()
	img := v1empty.Image
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("config file: %v", err)
	}
	cfg.Architecture = arch
	cfg.OS = "linux"
	img, err = v1mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatalf("mutate config: %v", err)
	}
	tag, err := name.NewTag(refStr, name.WeakValidation)
	if err != nil {
		t.Fatalf("new tag: %v", err)
	}
	if err := v1tarball.WriteToFile(path, tag, img); err != nil {
		t.Fatalf("write image tar: %v", err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	return d.String()
}

func TestParseUploadedBundle_RejectsZipSlipAndLinks(t *testing.T) {
	dir := t.TempDir()
	zipSlipPath := filepath.Join(dir, "zipslip.tar.gz")
	writeTestTarGZ(t, zipSlipPath, []tarEntrySpec{{name: "../evil.txt", body: "boom"}})
	if _, err := ParseUploadedBundle(zipSlipPath, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for zip slip, got %v", err)
	}

	symlinkPath := filepath.Join(dir, "symlink.tar.gz")
	writeTestTarGZ(t, symlinkPath, []tarEntrySpec{{name: "app/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}})
	if _, err := ParseUploadedBundle(symlinkPath, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for symlink, got %v", err)
	}

	hardlinkPath := filepath.Join(dir, "hardlink.tar.gz")
	writeTestTarGZ(t, hardlinkPath, []tarEntrySpec{{name: "app/hlink", typeflag: tar.TypeLink, linkname: "/etc/passwd"}})
	if _, err := ParseUploadedBundle(hardlinkPath, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for hardlink, got %v", err)
	}
}

func TestParseUploadedBundle_MultiVariantDeployJSONIgnoresShellAndDeterministicTGZ(t *testing.T) {
	dir := t.TempDir()
	imgTarPath := filepath.Join(dir, "nginx-1.27.tar")
	expectedDigest := writeTestImageTar(t, imgTarPath, "harbor.example.com/library/nginx:1.27.0", "amd64")
	imgTarBytes, err := os.ReadFile(imgTarPath)
	if err != nil {
		t.Fatalf("read image tar: %v", err)
	}

	entries := []tarEntrySpec{
		{name: "pkg/deploy.sh", body: "#!/bin/sh\nrm -rf /\n"},
		{name: "pkg/deploy.json", body: `{"namespace":"app-ns","releaseName":"my-redis"}`},
		{name: "pkg/bundle.json", body: `{"display_name":"My Redis","category":"缓存"}`},
		{name: "pkg/variants/single/Chart.yaml", body: "apiVersion: v2\nname: my-redis\nversion: 1.2.3\nappVersion: 7.2.0\ndescription: single\n"},
		{name: "pkg/variants/single/values.yaml", body: "image:\n  repository: library/nginx\n  tag: \"1.27.0\"\nreplicaCount: 1\n"},
		{name: "pkg/variants/single/templates/deploy.yaml", body: "kind: Deployment\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "pkg/variants/cluster/Chart.yaml", body: "apiVersion: v2\nname: my-redis\nversion: 1.2.3\nappVersion: 7.2.0\n"},
		{name: "pkg/variants/cluster/values.yaml", body: "replicaCount: 3\n"},
		{name: "pkg/variants/cluster/templates/deploy.yaml", body: "kind: StatefulSet\n"},
		{name: "pkg/images/nginx.tar", body: string(imgTarBytes)},
	}
	bundlePath := filepath.Join(dir, "bundle.tar.gz")
	writeTestTarGZ(t, bundlePath, entries)

	// Without chart_path, multi-variant archive discovers both single and cluster variants.
	bMulti, err := ParseUploadedBundle(bundlePath, "", nil, "")
	if err != nil {
		t.Fatalf("expected multi-variant ParseUploadedBundle to succeed, got %v", err)
	}
	defer bMulti.Cleanup()
	if len(bMulti.Variants) != 2 || bMulti.Variants[0].Variant != "cluster" && bMulti.Variants[1].Variant != "cluster" {
		t.Fatalf("expected 2 variants (single & cluster), got %+v", bMulti.Variants)
	}

	b1, err := ParseUploadedBundle(bundlePath, "", nil, "variants/single")
	if err != nil {
		t.Fatalf("ParseUploadedBundle failed: %v", err)
	}
	defer b1.Cleanup()
	if b1.ChartName != "my-redis" || b1.ChartVersion != "1.2.3" || b1.AppVersion != "7.2.0" {
		t.Fatalf("unexpected chart coords: %+v", b1)
	}
	if b1.DeployDefaults["namespace"] != "app-ns" {
		t.Fatalf("expected deploy.json namespace app-ns, got %v", b1.DeployDefaults)
	}
	if len(b1.Images) != 1 || b1.Images[0].Digest != expectedDigest || b1.Images[0].Arch != "amd64" || b1.Images[0].ImageTag != "1.27.0" {
		t.Fatalf("unexpected parsed images: %+v", b1.Images)
	}
	if len(b1.Warnings) == 0 {
		t.Fatalf("expected non-blocking single-image appVersion != image.tag warning")
	}
	if bytes.Contains(b1.ChartTGZ, []byte("deploy.sh")) {
		t.Fatalf("normalized chart tgz must exclude *.sh files")
	}

	b2, err := ParseUploadedBundle(bundlePath, "", nil, "variants/single")
	if err != nil {
		t.Fatalf("second ParseUploadedBundle failed: %v", err)
	}
	defer b2.Cleanup()
	if b1.ChartContentSHA256 != b2.ChartContentSHA256 {
		t.Fatalf("expected deterministic chart tgz sha256: %s vs %s", b1.ChartContentSHA256, b2.ChartContentSHA256)
	}
}

func TestParseUploadedBundle_RejectsBadSemVerOrEmptyAppVersion(t *testing.T) {
	dir := t.TempDir()
	badVer := filepath.Join(dir, "badver.tar.gz")
	writeTestTarGZ(t, badVer, []tarEntrySpec{
		{name: "Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: v1.0\nappVersion: 1.0.0\n"},
	})
	if _, err := ParseUploadedBundle(badVer, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for invalid SemVer, got %v", err)
	}

	noAppVer := filepath.Join(dir, "noappver.tar.gz")
	writeTestTarGZ(t, noAppVer, []tarEntrySpec{
		{name: "Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
	})
	if _, err := ParseUploadedBundle(noAppVer, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for empty appVersion, got %v", err)
	}
}

func TestClassifyBundleUpload_FourStatesAndConflicts(t *testing.T) {
	baseParsed := &ParsedMarketBundle{
		ChartName:            "app",
		ChartVersion:         "1.0.0",
		AppVersion:           "1.0.0",
		TemplateDigest:       "sha256:tmpl1",
		NonImageValuesDigest: "sha256:vals1",
		Images: []ParsedMarketImage{{
			SourceImage: "repo/app:1.0.0", ImageName: "repo/app", ImageTag: "1.0.0", Arch: "amd64", Digest: "sha256:aaa",
		}},
	}
	// 1. new_app
	cls, err := ClassifyBundleUpload(nil, nil, nil, nil, baseParsed)
	if err != nil || cls.ChangeType != "new_app" {
		t.Fatalf("expected new_app, got %+v err=%v", cls, err)
	}

	app := &store.MarketApp{ID: "app1", Slug: "app", LatestVersion: "1.0.0"}
	// 2. chart_upgrade
	cls, err = ClassifyBundleUpload(app, nil, nil, nil, baseParsed)
	if err != nil || cls.ChangeType != "chart_upgrade" {
		t.Fatalf("expected chart_upgrade, got %+v err=%v", cls, err)
	}

	metaRaw, _ := json.Marshal(ChartStoredMeta{TemplateDigest: "sha256:tmpl1", NonImageValuesDigest: "sha256:vals1"})
	cv := &store.MarketChartVersion{ID: "cv1", AppID: "app1", Version: "1.0.0", AppVersion: "1.0.0", ChartMeta: metaRaw}
	exImgs := []store.MarketImageArtifact{{ID: "img1", SourceImage: "repo/app:1.0.0", ImageTag: "1.0.0", Arch: "amd64", Digest: "sha256:aaa"}}

	// 3. duplicate
	cls, err = ClassifyBundleUpload(app, cv, exImgs, exImgs, baseParsed)
	if err != nil || cls.ChangeType != "duplicate" || !cls.AlreadyExists {
		t.Fatalf("expected duplicate, got %+v err=%v", cls, err)
	}

	// 4. image_only via new tag
	imgOnlyParsed := *baseParsed
	imgOnlyParsed.AppVersion = "1.0.1"
	imgOnlyParsed.Images = []ParsedMarketImage{{SourceImage: "repo/app:1.0.1", ImageName: "repo/app", ImageTag: "1.0.1", Arch: "amd64", Digest: "sha256:bbb"}}
	cls, err = ClassifyBundleUpload(app, cv, exImgs, exImgs, &imgOnlyParsed)
	if err != nil || cls.ChangeType != "image_only" {
		t.Fatalf("expected image_only, got %+v err=%v", cls, err)
	}

	// 5. 409 Conflict: template digest changed without bumping Chart version
	tmplChanged := *baseParsed
	tmplChanged.TemplateDigest = "sha256:tmpl2"
	if _, err := ClassifyBundleUpload(app, cv, exImgs, exImgs, &tmplChanged); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict for template change, got %v", err)
	}

	// 6. 409 Conflict: same image:tag+arch with different digest (IfNotPresent guard)
	digestCollision := *baseParsed
	digestCollision.Images = []ParsedMarketImage{{SourceImage: "repo/app:1.0.0", ImageName: "repo/app", ImageTag: "1.0.0", Arch: "amd64", Digest: "sha256:zzz"}}
	if _, err := ClassifyBundleUpload(app, cv, exImgs, exImgs, &digestCollision); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict for digest collision, got %v", err)
	}
}

func TestParseUploadedBundle_GzippedImageArchiveAndManifestValidation(t *testing.T) {
	dir := t.TempDir()
	rawImgTar := filepath.Join(dir, "app.tar")
	expectedDigest := writeTestImageTar(t, rawImgTar, "repo.local/demo/app:2.0.0", "amd64")
	rawBytes, err := os.ReadFile(rawImgTar)
	if err != nil {
		t.Fatal(err)
	}
	// Create .tar.gz and .tgz compressed image archives (H5)
	for _, ext := range []string{".tar.gz", ".tgz"} {
		gzImgPath := filepath.Join(dir, "app"+ext)
		gf, err := os.Create(gzImgPath)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(gf)
		if _, err := gw.Write(rawBytes); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gf.Close(); err != nil {
			t.Fatal(err)
		}
		imgs, err := ParseImageTar(gzImgPath)
		if err != nil || len(imgs) != 1 || imgs[0].Digest != expectedDigest || imgs[0].ImageTag != "2.0.0" {
			t.Fatalf("ParseImageTar(%s) failed: imgs=%+v err=%v", ext, imgs, err)
		}
		parsedStandalone, err := ParseUploadedBundle(gzImgPath, "", nil, "")
		if err != nil || !parsedStandalone.IsImageOnly || len(parsedStandalone.Images) != 1 {
			t.Fatalf("ParseUploadedBundle standalone %s failed: %+v err=%v", ext, parsedStandalone, err)
		}
		parsedStandalone.Cleanup()
	}

	// Bundle containing .tgz image archive + valid bundle.json manifest checksums (H5 + M6)
	gzImgBytes, err := os.ReadFile(filepath.Join(dir, "app.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	validBundle := filepath.Join(dir, "valid-manifest.tar.gz")
	writeTestTarGZ(t, validBundle, []tarEntrySpec{
		{name: "pkg/bundle.json", body: `{"schema_version":"1.0","version":"1.0.0","images":[{"source_image":"repo.local/demo/app:2.0.0","digest":"` + expectedDigest + `"}]}`},
		{name: "pkg/Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: 1.0.0\nappVersion: 2.0.0\n"},
		{name: "pkg/values.schema.json", body: `{"type":"object"}`},
		{name: "pkg/images/app.tgz", body: string(gzImgBytes)},
	})
	bValid, err := ParseUploadedBundle(validBundle, "", nil, "")
	if err != nil || len(bValid.Images) != 1 {
		t.Fatalf("valid manifest bundle failed: %+v err=%v", bValid, err)
	}
	bValid.Cleanup()

	// M6: reject image digest mismatch, bad version mismatch, and malformed values.schema.json
	badDigestBundle := filepath.Join(dir, "bad-digest.tar.gz")
	writeTestTarGZ(t, badDigestBundle, []tarEntrySpec{
		{name: "pkg/bundle.json", body: `{"version":"1.0.0","images":[{"source_image":"repo.local/demo/app:2.0.0","digest":"sha256:0000"}]}`},
		{name: "pkg/Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: 1.0.0\nappVersion: 2.0.0\n"},
		{name: "pkg/images/app.tgz", body: string(gzImgBytes)},
	})
	if _, err := ParseUploadedBundle(badDigestBundle, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for manifest image digest mismatch, got %v", err)
	}

	badSchemaBundle := filepath.Join(dir, "bad-schema.tar.gz")
	writeTestTarGZ(t, badSchemaBundle, []tarEntrySpec{
		{name: "Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "values.schema.json", body: `{not-json`},
	})
	if _, err := ParseUploadedBundle(badSchemaBundle, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for invalid values.schema.json, got %v", err)
	}

	// H4: *.sh entry exceeding max bundle byte budget must still be rejected as decompression bomb
	t.Setenv("KUBEA_MARKET_MAX_BUNDLE_BYTES", "1048576")
	bombBundle := filepath.Join(dir, "sh-bomb.tar.gz")
	writeTestTarGZ(t, bombBundle, []tarEntrySpec{
		{name: "pkg/Chart.yaml", body: "apiVersion: v2\nname: demo\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "pkg/huge.sh", body: string(bytes.Repeat([]byte("A"), 2*1024*1024))},
	})
	if _, err := ParseUploadedBundle(bombBundle, "", nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for oversized .sh entry, got %v", err)
	}
}

func TestMarketS3_PathTraversalAndOrphanCleanup(t *testing.T) {
	// C3: cleanMarketObjectKey rejects .. / . / empty segments before path.Clean
	for _, bad := range []string{"", "../secret", "charts/../secret", "charts/./a.tgz", "charts//a.tgz", `charts\..\secret`, "C:/evil.tgz", "charts/a.tgz\x00"} {
		if _, err := cleanMarketObjectKey(bad); err == nil {
			t.Fatalf("cleanMarketObjectKey(%q) should fail", bad)
		}
	}
	if _, err := BuildChartObjectKey("app1", `..\..\evil`, "1.0.0"); err == nil {
		t.Fatal("BuildChartObjectKey should reject Windows traversal in chartName")
	}
	if got, err := BuildChartObjectKey("app1", "demo", "1.0.0"); err != nil || got != "charts/app1/1.0.0/demo-1.0.0.tgz" {
		t.Fatalf("BuildChartObjectKey = (%q, %v)", got, err)
	}
	if got, err := BuildBundleObjectKey("bnd1", `C:\fakepath\app.tar.gz`); err == nil || got != "" {
		t.Fatalf("BuildBundleObjectKey should reject drive-letter path, got (%q, %v)", got, err)
	}
	if got, err := SanitizeMarketFileName(`dir\sub\bundle.tar.gz`); err != nil || got != "bundle.tar.gz" {
		t.Fatalf("SanitizeMarketFileName = (%q, %v)", got, err)
	}

	// H8 + M5: PutObjectStreamWithSHA256, VerifyObjectSHA256, AbortOrphanedStagingParts
	fake := newFakeMarketS3Client()
	svc := NewMarketS3ServiceWithClient(fake, "")
	ctx := t.Context()
	_, shaHex, err := svc.PutObjectStreamWithSHA256(ctx, "bundles/b1/test.tar.gz", bytes.NewReader([]byte("payload-123")), 11, "application/gzip")
	if err != nil || len(shaHex) != 64 {
		t.Fatalf("PutObjectStreamWithSHA256 = (sha=%q, err=%v)", shaHex, err)
	}
	if n, _, err := svc.VerifyObjectSHA256(ctx, "bundles/b1/test.tar.gz", shaHex); err != nil || n != 11 {
		t.Fatalf("VerifyObjectSHA256 = (%d, %v)", n, err)
	}
	if _, _, err := svc.VerifyObjectSHA256(ctx, "bundles/b1/test.tar.gz", "0000"); err == nil {
		t.Fatal("expected SHA256 mismatch error")
	}

	if _, err := svc.UploadPart(ctx, "active-1", 1, bytes.NewReader([]byte("a")), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadPart(ctx, "orphan-1", 1, bytes.NewReader([]byte("b")), 1); err != nil {
		t.Fatal(err)
	}
	fake.removeErrForKey[svc.PartObjectKey("orphan-1", 1)] = errors.New("s3 delete denied")
	if _, err := svc.AbortOrphanedStagingParts(ctx, map[string]struct{}{"active-1": {}}, time.Time{}); err == nil {
		t.Fatal("expected AbortOrphanedStagingParts to propagate RemoveObject error")
	}
	delete(fake.removeErrForKey, svc.PartObjectKey("orphan-1", 1))
	removed, err := svc.AbortOrphanedStagingParts(ctx, map[string]struct{}{"active-1": {}}, time.Time{})
	if err != nil || removed != 1 {
		t.Fatalf("AbortOrphanedStagingParts = (%d, %v), want (1, nil)", removed, err)
	}
	if _, _, err := svc.GetObject(ctx, svc.PartObjectKey("active-1", 1)); err != nil {
		t.Fatalf("active staging part should remain intact: %v", err)
	}
}

func buildTestTarBytes(t *testing.T, entries []tarEntrySpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if tf == tar.TypeDir {
			hdr.Mode = 0o755
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", e.name, err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return buf.Bytes()
}

func writeTestTarXZ(t *testing.T, path string, entries []tarEntrySpec) {
	t.Helper()
	writeBytesAsXZ(t, path, buildTestTarBytes(t, entries))
}

func writeBytesAsXZ(t *testing.T, path string, raw []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create xz %s: %v", path, err)
	}
	defer f.Close()
	xw, err := xz.NewWriter(f)
	if err != nil {
		t.Fatalf("new xz writer: %v", err)
	}
	if _, err := xw.Write(raw); err != nil {
		t.Fatalf("write xz: %v", err)
	}
	if err := xw.Close(); err != nil {
		t.Fatalf("close xz: %v", err)
	}
}

func packDirToTarBytes(t *testing.T, rootDir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || p == rootDir {
			return werr
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: relSlash + "/", Mode: 0o755, Typeflag: tar.TypeDir})
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: relSlash, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatalf("pack dir %s: %v", rootDir, err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close packed tar: %v", err)
	}
	return buf.Bytes()
}

func TestMarketBundle_XZAndNestedTarExtraction(t *testing.T) {
	dir := t.TempDir()

	// 1. Single .tar.xz bundle extraction & ParseUploadedBundle (with .tar.xz image archive)
	rawImgTar := filepath.Join(dir, "app.tar")
	expectedDigest := writeTestImageTar(t, rawImgTar, "harbor.example.com/demo/app:1.2.3", "amd64")
	rawImgBytes, err := os.ReadFile(rawImgTar)
	if err != nil {
		t.Fatal(err)
	}
	imgXZPath := filepath.Join(dir, "app.tar.xz")
	writeBytesAsXZ(t, imgXZPath, rawImgBytes)
	imgXZBytes, err := os.ReadFile(imgXZPath)
	if err != nil {
		t.Fatal(err)
	}
	wantImgSHA, err := ComputeFileSHA256(imgXZPath)
	if err != nil {
		t.Fatal(err)
	}

	xzBundle := filepath.Join(dir, "bundle.tar.xz")
	writeTestTarXZ(t, xzBundle, []tarEntrySpec{
		{name: "pkg/Chart.yaml", body: "apiVersion: v2\nname: demo-xz\nversion: 1.2.3\nappVersion: 1.2.3\n"},
		{name: "pkg/values.yaml", body: "replicaCount: 1\n"},
		{name: "pkg/images/app.tar.xz", body: string(imgXZBytes)},
	})
	if !isXZArchiveFile(xzBundle) {
		t.Fatalf("expected isXZArchiveFile(%s) = true", xzBundle)
	}
	bXZ, err := ParseUploadedBundle(xzBundle, "", nil, "")
	if err != nil {
		t.Fatalf("ParseUploadedBundle(.tar.xz) failed: %v", err)
	}
	defer bXZ.Cleanup()
	if bXZ.ChartName != "demo-xz" || len(bXZ.Images) != 1 || bXZ.Images[0].Digest != expectedDigest {
		t.Fatalf("unexpected xz bundle result: %+v", bXZ)
	}
	if bXZ.Images[0].TarSHA256 != wantImgSHA {
		t.Fatalf("expected TarSHA256 %q, got %q", wantImgSHA, bXZ.Images[0].TarSHA256)
	}

	// 2. 1-layer nested .tar inside .tar.gz and .tar.xz (plus optional '.' dir entry) succeeds
	innerTarBytes := buildTestTarBytes(t, []tarEntrySpec{
		{name: "app/Chart.yaml", body: "apiVersion: v2\nname: nested-demo\nversion: 2.0.0\nappVersion: 2.0.0\n"},
		{name: "app/values.yaml", body: "port: 8080\n"},
	})
	nestedGZ := filepath.Join(dir, "nested-1.tar.gz")
	writeTestTarGZ(t, nestedGZ, []tarEntrySpec{
		{name: ".", typeflag: tar.TypeDir},
		{name: "inner.tar", body: string(innerTarBytes)},
	})
	bNestedGZ, err := ParseUploadedBundle(nestedGZ, "", nil, "")
	if err != nil {
		t.Fatalf("1-layer nested .tar.gz failed: %v", err)
	}
	defer bNestedGZ.Cleanup()
	if bNestedGZ.ChartName != "nested-demo" || bNestedGZ.ChartVersion != "2.0.0" {
		t.Fatalf("unexpected nested .tar.gz result: %+v", bNestedGZ)
	}

	nestedXZ := filepath.Join(dir, "nested-1.tar.xz")
	writeTestTarXZ(t, nestedXZ, []tarEntrySpec{
		{name: "inner.tar", body: string(innerTarBytes)},
	})
	xzRaw, err := os.ReadFile(nestedXZ)
	if err != nil {
		t.Fatal(err)
	}
	extractStreamDir := filepath.Join(dir, "stream-out")
	if err := os.MkdirAll(extractStreamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ExtractBundleFromReaderSafe(bytes.NewReader(xzRaw), extractStreamDir); err != nil {
		t.Fatalf("ExtractBundleFromReaderSafe(1-layer nested .tar.xz) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(extractStreamDir, "app", "Chart.yaml")); err != nil {
		t.Fatalf("expected unwrapped app/Chart.yaml in stream-out: %v", err)
	}

	// 3. 2-layer nested .tar inside .tar inside .tar.gz rejected with ErrBadRequest
	midTarBytes := buildTestTarBytes(t, []tarEntrySpec{
		{name: "deep-inner.tar", body: string(innerTarBytes)},
	})
	nested2GZ := filepath.Join(dir, "nested-2.tar.gz")
	writeTestTarGZ(t, nested2GZ, []tarEntrySpec{
		{name: "mid.tar", body: string(midTarBytes)},
	})
	if _, err := ParseUploadedBundle(nested2GZ, "", nil, ""); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "嵌套归档层级超过 1 层上限") {
		t.Fatalf("expected ErrBadRequest with max depth message for 2-layer nested tar, got %v", err)
	}

	// 4. Single container image .tar wrapped inside outer .tar.gz is NOT falsely unwrapped
	wrappedImgGZ := filepath.Join(dir, "wrapped-img.tar.gz")
	writeTestTarGZ(t, wrappedImgGZ, []tarEntrySpec{
		{name: "single-image.tar", body: string(rawImgBytes)},
	})
	bWrappedImg, err := ParseUploadedBundle(wrappedImgGZ, "", nil, "")
	if err != nil {
		t.Fatalf("wrapped container image tar failed: %v", err)
	}
	defer bWrappedImg.Cleanup()
	if !bWrappedImg.IsImageOnly || len(bWrappedImg.Images) != 1 || bWrappedImg.Images[0].Digest != expectedDigest {
		t.Fatalf("expected image-only bundle for wrapped image tar, got %+v", bWrappedImg)
	}
}

func makeTestOCIImageWithLayer(t *testing.T, arch string, layerData []byte) v1.Image {
	t.Helper()
	img := v1empty.Image
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Architecture = arch
	cfg.OS = "linux"
	img, err = v1mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(layerData) > 0 {
		layer := v1static.NewLayer(layerData, v1types.OCILayer)
		img, err = v1mutate.AppendLayers(img, layer)
		if err != nil {
			t.Fatal(err)
		}
	}
	return img
}

func TestParseImageTar_PureOCILayoutAndXZAndTarSHA256(t *testing.T) {
	dir := t.TempDir()
	ociDir := filepath.Join(dir, "oci-layout-dir")
	lp, err := v1layout.Write(ociDir, v1empty.Index)
	if err != nil {
		t.Fatalf("layout.Write: %v", err)
	}

	layerPayload := []byte("oci-layer-payload-hello-kubea")
	img1 := makeTestOCIImageWithLayer(t, "amd64", layerPayload)
	img2 := makeTestOCIImageWithLayer(t, "arm64", []byte("second-image-layer"))
	d1, _ := img1.Digest()
	d2, _ := img2.Digest()

	if err := lp.AppendImage(img1, v1layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.ref.name": "repo.local/demo/oci-one:1.2.3",
	})); err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img2, v1layout.WithAnnotations(map[string]string{
		"io.containerd.image.name": "harbor.example.com/vm/vmagent:v1.142.0",
	})); err != nil {
		t.Fatal(err)
	}

	ociTarBytes := packDirToTarBytes(t, ociDir)
	ociTarPath := filepath.Join(dir, "oci-multi.tar")
	if err := os.WriteFile(ociTarPath, ociTarBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	ociXZPath := filepath.Join(dir, "oci-multi.tar.xz")
	writeBytesAsXZ(t, ociXZPath, ociTarBytes)

	for _, tc := range []struct {
		name string
		path string
	}{
		{"raw oci tar", ociTarPath},
		{"xz oci tar", ociXZPath},
	} {
		wantSHA, err := ComputeFileSHA256(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		imgs, err := ParseImageTar(tc.path)
		if err != nil {
			t.Fatalf("ParseImageTar(%s) failed: %v", tc.name, err)
		}
		if len(imgs) != 2 {
			t.Fatalf("expected 2 OCI images for %s, got %d (%+v)", tc.name, len(imgs), imgs)
		}
		if imgs[0].SourceImage != "repo.local/demo/oci-one:1.2.3" || imgs[0].Digest != d1.String() || imgs[0].TarSHA256 != wantSHA || imgs[0].Arch != "amd64" {
			t.Fatalf("unexpected first OCI image (%s): %+v", tc.name, imgs[0])
		}
		if imgs[1].SourceImage != "harbor.example.com/vm/vmagent:v1.142.0" || imgs[1].Digest != d2.String() || imgs[1].TarSHA256 != wantSHA || imgs[1].Arch != "arm64" {
			t.Fatalf("unexpected second OCI image (%s): %+v", tc.name, imgs[1])
		}
	}

	// LoadImageFromTarSmart works with OCI .tar.xz and streams layer blobs
	loaded, err := LoadImageFromTarSmart(ociXZPath, "repo.local/demo/oci-one:1.2.3")
	if err != nil {
		t.Fatalf("LoadImageFromTarSmart(oci .tar.xz) failed: %v", err)
	}
	gotDigest, err := loaded.Digest()
	if err != nil || gotDigest.String() != d1.String() {
		t.Fatalf("LoadImageFromTarSmart digest = (%v, %v), want %s", gotDigest, err, d1.String())
	}
	layers, err := loaded.Layers()
	if err != nil || len(layers) != 1 {
		t.Fatalf("LoadImageFromTarSmart layers = (%d, %v)", len(layers), err)
	}
	rc, err := layers[0].Compressed()
	if err != nil {
		t.Fatalf("layer Compressed() failed: %v", err)
	}
	gotLayerBytes, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(gotLayerBytes, layerPayload) {
		t.Fatalf("layer content = (%q, %v), want %q", string(gotLayerBytes), err, string(layerPayload))
	}

	// Reject OCI layout entry missing non-empty ref/tag annotation
	badOCIDir := filepath.Join(dir, "oci-missing-ref")
	badLP, err := v1layout.Write(badOCIDir, v1empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := badLP.AppendImage(img1); err != nil {
		t.Fatal(err)
	}
	badOCITar := filepath.Join(dir, "oci-missing-ref.tar")
	if err := os.WriteFile(badOCITar, packDirToTarBytes(t, badOCIDir), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseImageTar(badOCITar); err == nil {
		t.Fatal("expected ParseImageTar to reject OCI entry missing ref/tag annotation")
	}
}

func TestMarketBundle_StackChartVPrefixAndV2Meta(t *testing.T) {
	if norm, ok := NormalizeStackChartVersion("v1.18.6"); !ok || norm != "1.18.6" {
		t.Fatalf("NormalizeStackChartVersion(v1.18.6) = (%q, %v)", norm, ok)
	}
	if norm, ok := NormalizeStackChartVersion("1.18.6"); !ok || norm != "1.18.6" {
		t.Fatalf("NormalizeStackChartVersion(1.18.6) = (%q, %v)", norm, ok)
	}
	if _, ok := NormalizeStackChartVersion("v1.0"); ok {
		t.Fatal("expected NormalizeStackChartVersion(v1.0) to fail strict SemVer 2.0")
	}

	ch := &chart.Chart{
		Metadata: &chart.Metadata{
			APIVersion: chart.APIVersionV2,
			Name:       "cert-manager",
			Version:    "v1.18.6",
			AppVersion: "v1.18.6",
		},
	}
	cand := DiscoveredChartCandidate{Variant: "default", RelPath: "cert-manager"}
	if _, err := buildParsedChartVariant(cand, ch, nil, nil, "helm", true); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected standalone buildParsedChartVariant to reject v1.18.6, got %v", err)
	}
	pv, err := BuildParsedChartVariantWithOptions(cand, ch, nil, nil, "helm", true, true)
	if err != nil || pv.ChartVersion != "1.18.6" {
		t.Fatalf("BuildParsedChartVariantWithOptions(allowVPrefix=true) = (%+v, %v)", pv, err)
	}

	// LoadBundleMetaV2Strict parses v2.0 bundle.yaml without choking on kind/metadata/steps/parameters/images/preflight
	dir := t.TempDir()
	v2YAML := `schema_version: "2.0"
kind: stack
runtime_type: k8s
metadata:
  app_slug: vmks-stack
  display_name: "VictoriaMetrics Stack"
  version: "1.0.0"
preflight:
  requires_cluster_admin: true
  min_nodes: 1
  required_node_labels: ["role=monitor"]
  conflicts:
    - type: helm_release
      namespace: prometheus
      release_names: ["vm"]
      action: warn
parameters:
  - name: storage_class
    type: storage_class
    default: "${cluster.default_storage_class}"
images:
  source_registries: ["harbor.example.com"]
  archives:
    - file: "images/vm-stack-amd64.tar"
      arch: amd64
      image_count: 19
steps:
  - id: cert-manager
    type: helm
    release_name: cert-manager
    chart_path: cert-manager
`
	if err := os.WriteFile(filepath.Join(dir, "bundle.yaml"), []byte(v2YAML), 0o644); err != nil {
		t.Fatal(err)
	}
	metaV2, err := LoadBundleMetaV2Strict(dir, dir)
	if err != nil {
		t.Fatalf("LoadBundleMetaV2Strict(v2.0) failed: %v", err)
	}
	if metaV2.SchemaVersion != "2.0" || metaV2.Kind != "stack" || metaV2.RuntimeType != "k8s" {
		t.Fatalf("unexpected v2 meta: %+v", metaV2)
	}
	if len(metaV2.ParsedBundleMeta.Images) != 0 || metaV2.Preflight == nil || len(metaV2.Preflight.RequiredNodeLabels) != 1 {
		t.Fatalf("unexpected v2 preflight/images: %+v", metaV2)
	}

	// Backward compatibility: v1 bundle.json with array images still populates ParsedBundleMeta.Images
	v1Dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(v1Dir, "bundle.json"), []byte(`{"schema_version":"1.1","images":[{"source_image":"repo/app:1.0.0","digest":"sha256:abc"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	metaV1, err := LoadBundleMetaV2Strict(v1Dir, v1Dir)
	if err != nil || len(metaV1.ParsedBundleMeta.Images) != 1 || metaV1.ParsedBundleMeta.Images[0].SourceImage != "repo/app:1.0.0" {
		t.Fatalf("LoadBundleMetaV2Strict(v1.1) = (%+v, %v)", metaV1, err)
	}
}

func TestMarketBundle_NestedCompressedArchiveAndCompanionSHA256(t *testing.T) {
	dir := t.TempDir()
	imgTarPath := filepath.Join(dir, "img.tar")
	expectedDigest := writeTestImageTar(t, imgTarPath, "harbor.example.com/vmks/demo:1.0.0", "amd64")
	imgRaw, err := os.ReadFile(imgTarPath)
	if err != nil {
		t.Fatal(err)
	}

	stackBundleYAML := `schema_version: '2.0'
kind: stack
runtime_type: k8s
metadata:
  app_slug: vmks-stack
  display_name: VMKS Demo
  version: 1.0.0
  app_version: 1.0.0
  default_namespace: vmks
steps:
  - id: sub
    type: helm
    release_name: sub
    chart_path: sub
`
	innerEntries := []tarEntrySpec{
		{name: "vmks-1.0.0-amd64/", typeflag: tar.TypeDir},
		{name: "vmks-1.0.0-amd64/bundle.yaml", body: stackBundleYAML},
		{name: "vmks-1.0.0-amd64/sub/Chart.yaml", body: "apiVersion: v2\nname: sub\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "vmks-1.0.0-amd64/sub/values.yaml", body: "image:\n  repository: vmks/demo\n  tag: \"1.0.0\"\n"},
		{name: "vmks-1.0.0-amd64/sub/templates/cm.yaml", body: "kind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n"},
		{name: "vmks-1.0.0-amd64/images/demo.tar", body: string(imgRaw)},
	}
	innerTGZPath := filepath.Join(dir, "vmks-1.0.0-amd64.tar.gz")
	writeTestTarGZ(t, innerTGZPath, innerEntries)
	innerTGZBytes, err := os.ReadFile(innerTGZPath)
	if err != nil {
		t.Fatal(err)
	}
	innerTGZSum := sha256.Sum256(innerTGZBytes)
	innerTGZHex := hex.EncodeToString(innerTGZSum[:])

	// 1. vmks-1.0.0.tar.gz layout: top dir + nested .tar.gz + GNU .sha256
	outer1 := filepath.Join(dir, "vmks-1.0.0.tar.gz")
	writeTestTarGZ(t, outer1, []tarEntrySpec{
		{name: "vmks-1.0.0/", typeflag: tar.TypeDir},
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz", body: string(innerTGZBytes)},
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz.sha256", body: fmt.Sprintf("%s  vmks-1.0.0-amd64.tar.gz\n", innerTGZHex)},
	})
	b1, err := ParseUploadedBundle(outer1, "", nil, "")
	if err != nil {
		t.Fatalf("nested .tar.gz inside .tar.gz with sha256 failed: %v", err)
	}
	defer b1.Cleanup()
	if b1.PackageKind != "stack" || b1.ChartName != "vmks-stack" || len(b1.Images) != 1 || b1.Images[0].Digest != expectedDigest {
		t.Fatalf("unexpected stack parse result: kind=%s name=%s imgs=%+v", b1.PackageKind, b1.ChartName, b1.Images)
	}

	// 2. Reverse order (.sha256 before nested .tar.gz) + BSD SHA256 format
	outerRev := filepath.Join(dir, "vmks-rev.tar.gz")
	writeTestTarGZ(t, outerRev, []tarEntrySpec{
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz.sha256", body: fmt.Sprintf("SHA256 (vmks-1.0.0-amd64.tar.gz) = %s\n", innerTGZHex)},
		{name: "vmks-1.0.0/README.md", body: "release notes\n"},
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz", body: string(innerTGZBytes)},
	})
	bRev, err := ParseUploadedBundle(outerRev, "", nil, "")
	if err != nil {
		t.Fatalf("reverse order nested .tar.gz with sha256 failed: %v", err)
	}
	defer bRev.Cleanup()
	if bRev.PackageKind != "stack" || bRev.ChartName != "vmks-stack" {
		t.Fatalf("unexpected reverse parse result: %+v", bRev)
	}

	// 3. Nested .tar.xz inside .tar.gz with bare 64-hex .sha256
	innerXZPath := filepath.Join(dir, "vmks-1.0.0-amd64.tar.xz")
	writeTestTarXZ(t, innerXZPath, innerEntries)
	innerXZBytes, err := os.ReadFile(innerXZPath)
	if err != nil {
		t.Fatal(err)
	}
	innerXZSum := sha256.Sum256(innerXZBytes)
	outerXZ := filepath.Join(dir, "outer-xz.tar.gz")
	writeTestTarGZ(t, outerXZ, []tarEntrySpec{
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.xz", body: string(innerXZBytes)},
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.xz.sha256", body: hex.EncodeToString(innerXZSum[:]) + "\n"},
	})
	bXZ, err := ParseUploadedBundle(outerXZ, "", nil, "")
	if err != nil {
		t.Fatalf("nested .tar.xz inside .tar.gz failed: %v", err)
	}
	defer bXZ.Cleanup()
	if bXZ.PackageKind != "stack" || bXZ.ChartName != "vmks-stack" {
		t.Fatalf("unexpected nested .tar.xz result: %+v", bXZ)
	}

	// 4. Pass 1 streaming nested .tar + trailing valid/tampered .sha256
	innerTarBytes := buildTestTarBytes(t, []tarEntrySpec{
		{name: "demo/Chart.yaml", body: "apiVersion: v2\nname: stream-demo\nversion: 1.0.0\nappVersion: 1.0.0\n"},
		{name: "demo/values.yaml", body: "replicaCount: 1\n"},
	})
	innerTarSum := sha256.Sum256(innerTarBytes)
	outerStreamOK := filepath.Join(dir, "stream-ok.tar.gz")
	writeTestTarGZ(t, outerStreamOK, []tarEntrySpec{
		{name: "rel/", typeflag: tar.TypeDir},
		{name: "rel/inner.tar", body: string(innerTarBytes)},
		{name: "rel/inner.tar.sha256", body: fmt.Sprintf("%s  inner.tar\n", hex.EncodeToString(innerTarSum[:]))},
	})
	bStreamOK, err := ParseUploadedBundle(outerStreamOK, "", nil, "")
	if err != nil || bStreamOK.ChartName != "stream-demo" {
		t.Fatalf("Pass 1 nested .tar + trailing sha256 failed: res=%+v err=%v", bStreamOK, err)
	}
	bStreamOK.Cleanup()

	outerStreamBad := filepath.Join(dir, "stream-bad.tar.gz")
	writeTestTarGZ(t, outerStreamBad, []tarEntrySpec{
		{name: "rel/inner.tar", body: string(innerTarBytes)},
		{name: "rel/inner.tar.sha256", body: strings.Repeat("0", 64) + "  inner.tar\n"},
	})
	if _, err := ParseUploadedBundle(outerStreamBad, "", nil, ""); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "SHA-256 校验失败") {
		t.Fatalf("expected ErrBadRequest SHA-256 mismatch on Pass 1, got %v", err)
	}

	// 5. Pass 2 tampered .sha256 rejected
	outerBad := filepath.Join(dir, "vmks-bad-sha.tar.gz")
	writeTestTarGZ(t, outerBad, []tarEntrySpec{
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz", body: string(innerTGZBytes)},
		{name: "vmks-1.0.0/vmks-1.0.0-amd64.tar.gz.sha256", body: strings.Repeat("f", 64) + "  vmks-1.0.0-amd64.tar.gz\n"},
	})
	if _, err := ParseUploadedBundle(outerBad, "", nil, ""); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "SHA-256 校验失败") {
		t.Fatalf("expected ErrBadRequest SHA-256 mismatch on Pass 2, got %v", err)
	}

	// 6. 2-layer nested .tar.gz inside .tar.gz rejected
	midGZ := filepath.Join(dir, "mid.tar.gz")
	writeTestTarGZ(t, midGZ, []tarEntrySpec{
		{name: "deep.tar.gz", body: string(innerTGZBytes)},
	})
	midBytes, err := os.ReadFile(midGZ)
	if err != nil {
		t.Fatal(err)
	}
	outer2 := filepath.Join(dir, "nested-2-gz.tar.gz")
	writeTestTarGZ(t, outer2, []tarEntrySpec{
		{name: "wrap/mid.tar.gz", body: string(midBytes)},
	})
	if _, err := ParseUploadedBundle(outer2, "", nil, ""); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "嵌套归档层级超过 1 层上限") {
		t.Fatalf("expected ErrBadRequest max nested depth on 2-layer .tar.gz, got %v", err)
	}

	// 7. Wrapped compressed container image (.tar.gz inside .tar.gz) stays IsImageOnly
	var imgGZBuf bytes.Buffer
	gw := gzip.NewWriter(&imgGZBuf)
	if _, err := gw.Write(imgRaw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	wrappedCompressedImg := filepath.Join(dir, "wrapped-img-gz.tar.gz")
	writeTestTarGZ(t, wrappedCompressedImg, []tarEntrySpec{
		{name: "pkg/single-img.tar.gz", body: imgGZBuf.String()},
	})
	bWrapImg, err := ParseUploadedBundle(wrappedCompressedImg, "", nil, "")
	if err != nil || !bWrapImg.IsImageOnly || len(bWrapImg.Images) != 1 || bWrapImg.Images[0].Digest != expectedDigest {
		t.Fatalf("wrapped compressed container image failed: res=%+v err=%v", bWrapImg, err)
	}
	bWrapImg.Cleanup()

	// 8. Normal bundle with chart directory + images/app.tar is NOT unwrapped by wrapper helper
	normalBundle := filepath.Join(dir, "normal-stack.tar.gz")
	writeTestTarGZ(t, normalBundle, innerEntries)
	bNorm, err := ParseUploadedBundle(normalBundle, "", nil, "")
	if err != nil || bNorm.PackageKind != "stack" || len(bNorm.Images) != 1 {
		t.Fatalf("normal stack bundle parse failed: res=%+v err=%v", bNorm, err)
	}
	bNorm.Cleanup()
}

type zeroTestReader struct{}

func (zeroTestReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestMarketBundle_LargeDockerAndOCIImageTarDetection(t *testing.T) {
	dir := t.TempDir()
	fakeHexA := strings.Repeat("a", 64)
	fakeHexB := strings.Repeat("b", 64)
	const overInspectSize = int64(132) << 20

	writeLargeTar := func(target string, gzipped bool, writeFn func(tw *tar.Writer)) {
		t.Helper()
		f, err := os.Create(target)
		if err != nil {
			t.Fatalf("create %s: %v", target, err)
		}
		var closeExtra func() error
		var dst io.Writer = f
		if gzipped {
			gw := gzip.NewWriter(f)
			dst = gw
			closeExtra = gw.Close
		}
		tw := tar.NewWriter(dst)
		writeFn(tw)
		if err := tw.Close(); err != nil {
			t.Fatalf("close tar writer: %v", err)
		}
		if closeExtra != nil {
			if err := closeExtra(); err != nil {
				t.Fatalf("close gzip writer: %v", err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close file: %v", err)
		}
	}

	writeEntry := func(tw *tar.Writer, name, body string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write header %s: %v", name, err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatalf("write body %s: %v", name, err)
		}
	}

	writeZeroBlob := func(tw *tar.Writer, name string, size int64) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write zero header %s: %v", name, err)
		}
		if _, err := io.CopyN(tw, zeroTestReader{}, size); err != nil {
			t.Fatalf("write zero blob %s: %v", name, err)
		}
	}

	// 1. Uncompressed OCI/Docker tar with >132 MiB blob BEFORE trailing oci-layout & manifest.json
	imagesDir := filepath.Join(dir, "bundle", "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	largeUncompressed := filepath.Join(imagesDir, "large-amd64.tar")
	writeLargeTar(largeUncompressed, false, func(tw *tar.Writer) {
		writeZeroBlob(tw, "blobs/sha256/"+fakeHexA, overInspectSize)
		writeEntry(tw, "oci-layout", `{"imageLayoutVersion":"1.0.0"}`)
		writeEntry(tw, "index.json", `{"schemaVersion":2,"manifests":[]}`)
		writeEntry(tw, "manifest.json", `[]`)
	})
	if !isDockerOrOCITar(largeUncompressed) {
		t.Fatalf("expected >128MiB uncompressed OCI tar to be detected as image tar")
	}
	discovered := discoverImageTars(filepath.Join(dir, "bundle"), dir)
	if len(discovered) != 1 || discovered[0] != largeUncompressed {
		t.Fatalf("expected discoverImageTars to find %s, got %+v", largeUncompressed, discovered)
	}

	// 2. Uncompressed OCI tar with >300 blob entries BEFORE trailing manifest.json & oci-layout
	manyEntriesTar := filepath.Join(dir, "many-entries.tar")
	writeLargeTar(manyEntriesTar, false, func(tw *tar.Writer) {
		for i := 0; i < 320; i++ {
			writeEntry(tw, fmt.Sprintf("blobs/sha256/%064x", i+1), "{}")
		}
		writeEntry(tw, "oci-layout", `{"imageLayoutVersion":"1.0.0"}`)
		writeEntry(tw, "manifest.json", `[]`)
	})
	if !isDockerOrOCITar(manyEntriesTar) {
		t.Fatalf("expected >300-entry OCI tar to be detected as image tar")
	}

	// 3. Compressed .tar.gz OCI tar with >132 MiB leading blob BEFORE trailing manifest.json & oci-layout
	largeOCIGZ := filepath.Join(dir, "large-oci.tar.gz")
	writeLargeTar(largeOCIGZ, true, func(tw *tar.Writer) {
		writeZeroBlob(tw, "blobs/sha256/"+fakeHexA, overInspectSize)
		writeEntry(tw, "oci-layout", `{"imageLayoutVersion":"1.0.0"}`)
		writeEntry(tw, "manifest.json", `[]`)
	})
	if !isDockerOrOCITar(largeOCIGZ) {
		t.Fatalf("expected >128MiB compressed .tar.gz OCI tar to be detected as image tar")
	}

	// 4. Compressed .tar.gz legacy Docker save tar with >132 MiB <64hex>/layer.tar BEFORE trailing manifest.json
	largeLegacyGZ := filepath.Join(dir, "large-legacy.tar.gz")
	writeLargeTar(largeLegacyGZ, true, func(tw *tar.Writer) {
		writeEntry(tw, fakeHexB+"/VERSION", "1.0\n")
		writeZeroBlob(tw, fakeHexB+"/layer.tar", overInspectSize)
		writeEntry(tw, "manifest.json", `[]`)
	})
	if !isDockerOrOCITar(largeLegacyGZ) {
		t.Fatalf("expected >128MiB compressed .tar.gz legacy Docker save tar to be detected as image tar")
	}

	// 5. Negative cases: normal bundles (including >128MiB with Chart.yaml/bundle.yaml), corrupt .tar.gz, and incomplete small blob-only tar
	bundleWithChart := filepath.Join(dir, "normal-chart.tar.gz")
	writeLargeTar(bundleWithChart, true, func(tw *tar.Writer) {
		writeEntry(tw, "demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n")
		writeZeroBlob(tw, "demo/files/large.bin", overInspectSize)
		writeEntry(tw, "demo/files/index.json", "{}")
	})
	if isDockerOrOCITar(bundleWithChart) {
		t.Fatalf("normal Helm chart .tar.gz must NOT be classified as image tar")
	}

	bundleYAML := filepath.Join(dir, "normal-bundle.tar")
	writeLargeTar(bundleYAML, false, func(tw *tar.Writer) {
		writeEntry(tw, "pkg/bundle.yaml", "apiVersion: kubea.io/v2\nkind: stack\nname: demo\n")
		writeZeroBlob(tw, "pkg/blobs/sha256/"+fakeHexA, overInspectSize)
	})
	if isDockerOrOCITar(bundleYAML) {
		t.Fatalf("bundle.yaml archive must NOT be classified as image tar")
	}

	corruptGZ := filepath.Join(dir, "corrupt.tar.gz")
	if err := os.WriteFile(corruptGZ, []byte("not-a-valid-gzip-stream"), 0o644); err != nil {
		t.Fatal(err)
	}
	if isDockerOrOCITar(corruptGZ) {
		t.Fatalf("corrupt .tar.gz must return false")
	}

	incompleteBlobOnly := filepath.Join(dir, "incomplete-blob-only.tar")
	writeLargeTar(incompleteBlobOnly, false, func(tw *tar.Writer) {
		writeEntry(tw, "blobs/sha256/"+fakeHexA, "{}")
	})
	if isDockerOrOCITar(incompleteBlobOnly) {
		t.Fatalf("incomplete small blob-only tar reaching EOF without manifest.json or oci-layout must return false")
	}
}
