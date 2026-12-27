package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/minio/minio-go/v7"
)

type fakeReadSeekCloser struct {
	*bytes.Reader
}

func (f *fakeReadSeekCloser) Close() error { return nil }

type fakeMarketObject struct {
	data        []byte
	contentType string
	modTime     time.Time
}

type fakeMarketS3Client struct {
	mu               sync.Mutex
	buckets          map[string]bool
	objects          map[string]map[string]fakeMarketObject
	bucketExistsErr  error
	makeBucketErr    error
	composeCalls     int
	composeErr       error
	removeErrForKey  map[string]error
	bucketCheckCount int
}

func newFakeMarketS3Client() *fakeMarketS3Client {
	return &fakeMarketS3Client{
		buckets:         make(map[string]bool),
		objects:         make(map[string]map[string]fakeMarketObject),
		removeErrForKey: make(map[string]error),
	}
}

func (f *fakeMarketS3Client) BucketExists(_ context.Context, bucketName string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bucketCheckCount++
	if f.bucketExistsErr != nil {
		return false, f.bucketExistsErr
	}
	return f.buckets[bucketName], nil
}

func (f *fakeMarketS3Client) MakeBucket(_ context.Context, bucketName string, _ minio.MakeBucketOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.makeBucketErr != nil {
		return f.makeBucketErr
	}
	f.buckets[bucketName] = true
	if f.objects[bucketName] == nil {
		f.objects[bucketName] = make(map[string]fakeMarketObject)
	}
	return nil
}

func (f *fakeMarketS3Client) PutObject(_ context.Context, bucketName, objectName string, reader io.Reader, _ int64, opts minio.PutObjectOptions) (minio.UploadInfo, error) {
	data, err := io.ReadAll(reader)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.buckets[bucketName] {
		return minio.UploadInfo{}, errors.New("NoSuchBucket")
	}
	if f.objects[bucketName] == nil {
		f.objects[bucketName] = make(map[string]fakeMarketObject)
	}
	f.objects[bucketName][objectName] = fakeMarketObject{
		data:        data,
		contentType: opts.ContentType,
		modTime:     time.Now().UTC(),
	}
	return minio.UploadInfo{
		Bucket: bucketName,
		Key:    objectName,
		Size:   int64(len(data)),
		ETag:   "etag-" + objectName,
	}, nil
}

func (f *fakeMarketS3Client) StatObject(_ context.Context, bucketName, objectName string) (minio.ObjectInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bucketObjs := f.objects[bucketName]
	obj, ok := bucketObjs[objectName]
	if !ok {
		return minio.ObjectInfo{}, ErrMarketObjectNotFound
	}
	return minio.ObjectInfo{
		Key:          objectName,
		Size:         int64(len(obj.data)),
		ContentType:  obj.contentType,
		LastModified: obj.modTime,
	}, nil
}

func (f *fakeMarketS3Client) GetObjectStream(_ context.Context, bucketName, objectName string, _ minio.GetObjectOptions) (io.ReadSeekCloser, minio.ObjectInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bucketObjs := f.objects[bucketName]
	obj, ok := bucketObjs[objectName]
	if !ok {
		return nil, minio.ObjectInfo{}, ErrMarketObjectNotFound
	}
	cp := append([]byte(nil), obj.data...)
	return &fakeReadSeekCloser{Reader: bytes.NewReader(cp)}, minio.ObjectInfo{
		Key:          objectName,
		Size:         int64(len(cp)),
		ContentType:  obj.contentType,
		LastModified: obj.modTime,
	}, nil
}

func (f *fakeMarketS3Client) RemoveObject(_ context.Context, bucketName, objectName string, _ minio.RemoveObjectOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.removeErrForKey[objectName]; ok {
		return err
	}
	if bucketObjs := f.objects[bucketName]; bucketObjs != nil {
		delete(bucketObjs, objectName)
	}
	return nil
}

func (f *fakeMarketS3Client) ListObjects(_ context.Context, bucketName string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo {
	f.mu.Lock()
	keys := make([]string, 0)
	for k := range f.objects[bucketName] {
		if opts.Prefix == "" || strings.HasPrefix(k, opts.Prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	items := make([]minio.ObjectInfo, 0, len(keys))
	for _, k := range keys {
		obj := f.objects[bucketName][k]
		items = append(items, minio.ObjectInfo{
			Key:          k,
			Size:         int64(len(obj.data)),
			LastModified: obj.modTime,
		})
	}
	f.mu.Unlock()

	ch := make(chan minio.ObjectInfo, len(items))
	for _, item := range items {
		ch <- item
	}
	close(ch)
	return ch
}

func (f *fakeMarketS3Client) ComposeObject(_ context.Context, dst minio.CopyDestOptions, srcs ...minio.CopySrcOptions) (minio.UploadInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.composeCalls++
	if f.composeErr != nil {
		return minio.UploadInfo{}, f.composeErr
	}
	var merged bytes.Buffer
	for _, s := range srcs {
		obj, ok := f.objects[s.Bucket][s.Object]
		if !ok {
			return minio.UploadInfo{}, ErrMarketObjectNotFound
		}
		merged.Write(obj.data)
	}
	if f.objects[dst.Bucket] == nil {
		f.objects[dst.Bucket] = make(map[string]fakeMarketObject)
	}
	data := merged.Bytes()
	f.objects[dst.Bucket][dst.Object] = fakeMarketObject{
		data:        data,
		contentType: dst.UserMetadata["Content-Type"],
		modTime:     time.Now().UTC(),
	}
	return minio.UploadInfo{
		Bucket: dst.Bucket,
		Key:    dst.Object,
		Size:   int64(len(data)),
		ETag:   "composed-etag",
	}, nil
}

func TestMarketS3Service_LazyEnsureBucketPutGetDelete(t *testing.T) {
	ctx := context.Background()

	// Unconfigured service fails cleanly
	unconfigured := NewMarketS3Service(nil, "")
	if unconfigured.IsConfigured() {
		t.Fatal("expected unconfigured MarketS3Service")
	}
	if _, err := unconfigured.PutObjectStream(ctx, "charts/a.tgz", strings.NewReader("x"), 1, ""); !errors.Is(err, ErrMarketS3NotConfigured) {
		t.Fatalf("expected ErrMarketS3NotConfigured, got %v", err)
	}

	fake := newFakeMarketS3Client()
	fake.bucketExistsErr = errors.New("transient s3 outage")
	svc := NewMarketS3ServiceWithClient(fake, "")
	if svc.BucketName() != config.DefaultMarketS3Bucket {
		t.Fatalf("BucketName = %q, want %q", svc.BucketName(), config.DefaultMarketS3Bucket)
	}

	// Transient BucketExists failure must NOT mark bucketEnsured
	if _, err := svc.PutObjectStream(ctx, "charts/a.tgz", strings.NewReader("hello"), 5, ""); err == nil {
		t.Fatal("expected error when BucketExists fails")
	}
	fake.bucketExistsErr = nil

	// Second PutObjectStream lazily creates bucket once
	info, err := svc.PutObjectStream(ctx, "/charts/a.tgz", strings.NewReader("hello-market"), 12, "application/gzip")
	if err != nil {
		t.Fatalf("PutObjectStream failed: %v", err)
	}
	if info.Key != "charts/a.tgz" || info.Size != 12 {
		t.Fatalf("unexpected upload info: %+v", info)
	}
	if !fake.buckets[config.DefaultMarketS3Bucket] {
		t.Fatal("expected bucket to be lazily created")
	}

	// Subsequent PutObjectStream reuses bucketEnsured without re-checking BucketExists
	if _, err := svc.PutObjectStream(ctx, "charts/b.tgz", strings.NewReader("second"), 6, ""); err != nil {
		t.Fatalf("second PutObjectStream failed: %v", err)
	}
	if fake.bucketCheckCount != 2 {
		t.Fatalf("expected 2 BucketExists checks (1 fail + 1 success), got %d", fake.bucketCheckCount)
	}

	// GetObject returns seekable reader and info
	rc, objInfo, err := svc.GetObject(ctx, "charts/a.tgz")
	if err != nil {
		t.Fatalf("GetObject failed: %v", err)
	}
	gotBytes, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(gotBytes) != "hello-market" || objInfo.ContentType != "application/gzip" {
		t.Fatalf("GetObject = (%q, %+v)", string(gotBytes), objInfo)
	}

	// Path traversal rejected
	if _, _, err := svc.GetObject(ctx, "../secret"); err == nil {
		t.Fatal("expected path traversal rejection")
	}

	// DeleteObject removes object
	if err := svc.DeleteObject(ctx, "charts/a.tgz"); err != nil {
		t.Fatalf("DeleteObject failed: %v", err)
	}
	if _, _, err := svc.GetObject(ctx, "charts/a.tgz"); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected ErrMarketObjectNotFound after DeleteObject, got %v", err)
	}
}

func TestMarketS3Service_ChunkedUploadAssembleAndAbort(t *testing.T) {
	ctx := context.Background()
	fake := newFakeMarketS3Client()
	svc := NewMarketS3ServiceWithClient(fake, "kubea-app-market")

	uploadID := "up-001"
	p2, err := svc.UploadPart(ctx, uploadID, 2, strings.NewReader("-world"), 6)
	if err != nil {
		t.Fatalf("UploadPart 2 failed: %v", err)
	}
	p1, err := svc.UploadPart(ctx, uploadID, 1, strings.NewReader("hello"), 5)
	if err != nil {
		t.Fatalf("UploadPart 1 failed: %v", err)
	}

	// Out-of-order small parts (< 5 MiB) assemble via streaming fallback and clean staging
	info, err := svc.AssembleParts(ctx, uploadID, []MarketUploadPartInfo{p2, p1}, "bundles/app.tar.gz", "application/gzip")
	if err != nil {
		t.Fatalf("AssembleParts small parts failed: %v", err)
	}
	if fake.composeCalls != 0 {
		t.Fatalf("expected streaming assembly without ComposeObject for <5MiB parts, got %d compose calls", fake.composeCalls)
	}
	if info.Size != 11 {
		t.Fatalf("assembled size = %d, want 11", info.Size)
	}
	rc, _, err := svc.GetObject(ctx, "bundles/app.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	assembled, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(assembled) != "hello-world" {
		t.Fatalf("assembled content = %q, want hello-world", string(assembled))
	}
	if _, _, err := svc.GetObject(ctx, p1.ObjectKey); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected staging part 1 cleaned after AssembleParts, got %v", err)
	}

	// Large parts (>= 5 MiB non-final) use server-side ComposeObject
	largeID := "up-large"
	lp1 := MarketUploadPartInfo{PartNumber: 1, Size: minS3ComposePartSize, ObjectKey: svc.PartObjectKey(largeID, 1)}
	lp2 := MarketUploadPartInfo{PartNumber: 2, Size: 16, ObjectKey: svc.PartObjectKey(largeID, 2)}
	if _, err := svc.UploadPart(ctx, largeID, 1, bytes.NewReader(bytes.Repeat([]byte("A"), int(minS3ComposePartSize))), minS3ComposePartSize); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadPart(ctx, largeID, 2, strings.NewReader("0123456789abcdef"), 16); err != nil {
		t.Fatal(err)
	}
	lInfo, err := svc.AssembleParts(ctx, largeID, []MarketUploadPartInfo{lp1, lp2}, "bundles/large.tar.gz", "application/gzip")
	if err != nil {
		t.Fatalf("AssembleParts large parts failed: %v", err)
	}
	if fake.composeCalls != 1 || lInfo.Size != minS3ComposePartSize+16 {
		t.Fatalf("expected 1 ComposeObject call and size %d, got calls=%d size=%d", minS3ComposePartSize+16, fake.composeCalls, lInfo.Size)
	}

	// AbortParts deletes staging objects and joins partial delete errors
	abortID := "up-abort"
	ap1, err := svc.UploadPart(ctx, abortID, 1, strings.NewReader("part1"), 5)
	if err != nil {
		t.Fatal(err)
	}
	ap2, err := svc.UploadPart(ctx, abortID, 2, strings.NewReader("part2"), 5)
	if err != nil {
		t.Fatal(err)
	}
	fake.removeErrForKey[ap2.ObjectKey] = errors.New("delete part2 failed")
	abortErr := svc.AbortParts(ctx, abortID)
	if abortErr == nil || !strings.Contains(abortErr.Error(), "delete part2 failed") {
		t.Fatalf("expected joined error from AbortParts, got %v", abortErr)
	}
	if _, _, err := svc.GetObject(ctx, ap1.ObjectKey); !errors.Is(err, ErrMarketObjectNotFound) {
		t.Fatalf("expected ap1 deleted despite ap2 error, got %v", err)
	}
}

func TestMarketS3Service_SharesMinIORawClient(t *testing.T) {
	prevMinIO := MinIO
	t.Cleanup(func() {
		MinIO = prevMinIO
		marketS3Mu.Lock()
		marketS3Default = nil
		marketS3RawPtr = nil
		marketS3Mu.Unlock()
	})

	mc, err := minio.New("127.0.0.1:9000", &minio.Options{Secure: false})
	if err != nil {
		t.Fatal(err)
	}
	MinIO = &MinIOService{
		client:     mc,
		bucketName: "heap-dumps",
		configured: true,
	}
	if MinIO.RawClient() != mc {
		t.Fatal("MinIOService.RawClient() did not return underlying *minio.Client")
	}
	t.Setenv("KUBEA_MARKET_S3_BUCKET", "custom-market-bucket")
	s3Svc := GetMarketS3Service()
	if !s3Svc.IsConfigured() || s3Svc.BucketName() != "custom-market-bucket" {
		t.Fatalf("GetMarketS3Service = (configured=%v, bucket=%q)", s3Svc.IsConfigured(), s3Svc.BucketName())
	}
}

func TestMarketS3_BundleXZAndStackObjectKeys(t *testing.T) {
	for _, fname := range []string{"vmks.tar.xz", "vmks.txz", "vmks.tar.gz", "vmks.tgz", "vmks.tar"} {
		got, err := BuildBundleObjectKey("bnd-1", fname)
		if err != nil || got != "bundles/bnd-1/"+fname {
			t.Fatalf("BuildBundleObjectKey(%q) = (%q, %v)", fname, got, err)
		}
	}
	if _, err := BuildBundleObjectKey("bnd-1", "vmks.zip"); err == nil {
		t.Fatal("expected unsupported suffix .zip to fail")
	}

	gotImgKey, err := BuildImageArchiveObjectKey("app-1", "SHA256:ABCDEF0123456789abcdef0123456789")
	if err != nil || gotImgKey != "images/app-1/archives/abcdef0123456789.tar" {
		t.Fatalf("BuildImageArchiveObjectKey = (%q, %v)", gotImgKey, err)
	}
	for _, badSHA := range []string{"", "short", "zzzz0123456789abcdef", "../0123456789abcdef"} {
		if _, err := BuildImageArchiveObjectKey("app-1", badSHA); err == nil {
			t.Fatalf("expected BuildImageArchiveObjectKey(%q) to fail", badSHA)
		}
	}
	if _, err := BuildImageArchiveObjectKey("../evil", "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("expected BuildImageArchiveObjectKey traversal appID to fail")
	}

	gotStackKey, err := BuildStackAssetsObjectKey("vmks-app", "1.0.0")
	if err != nil || gotStackKey != "stacks/vmks-app/1.0.0/stack-assets.tar.gz" {
		t.Fatalf("BuildStackAssetsObjectKey = (%q, %v)", gotStackKey, err)
	}
	if _, err := BuildStackAssetsObjectKey("vmks-app", "../1.0.0"); err == nil {
		t.Fatal("expected BuildStackAssetsObjectKey traversal version to fail")
	}
}

func TestMarketS3Service_ObjectExistsAndListObjectsInfo(t *testing.T) {
	ctx := context.Background()
	fake := newFakeMarketS3Client()
	svc := NewMarketS3ServiceWithClient(fake, config.DefaultMarketS3Bucket)

	exists, err := svc.ObjectExists(ctx, "images/app1/archives/aaa.tar")
	if err != nil || exists {
		t.Fatalf("expected ObjectExists=false on empty bucket, got (%v, %v)", exists, err)
	}
	if _, err := svc.PutObjectStream(ctx, "images/app1/archives/aaa.tar", strings.NewReader("tar-bytes"), 9, "application/x-tar"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutObjectStream(ctx, "bundles/b1/pkg.tar.gz", strings.NewReader("bnd"), 3, "application/gzip"); err != nil {
		t.Fatal(err)
	}
	exists, err = svc.ObjectExists(ctx, "images/app1/archives/aaa.tar")
	if err != nil || !exists {
		t.Fatalf("expected ObjectExists=true after put, got (%v, %v)", exists, err)
	}
	if _, err := svc.ObjectExists(ctx, "../evil"); err == nil {
		t.Fatal("expected traversal rejection in ObjectExists")
	}
	imgs, err := svc.ListObjectsInfo(ctx, "images/")
	if err != nil || len(imgs) != 1 || imgs[0].Key != "images/app1/archives/aaa.tar" || imgs[0].Size != 9 {
		t.Fatalf("ListObjectsInfo(images/) = (%+v, %v)", imgs, err)
	}
	all, err := svc.ListObjectsInfo(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("ListObjectsInfo(\"\") = (%+v, %v)", all, err)
	}
	if _, err := svc.ListObjectsInfo(ctx, "images/../etc"); err == nil {
		t.Fatal("expected traversal rejection in ListObjectsInfo")
	}
}
