package service

import (
	"bytes"
	"context"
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
)

func TestS3RustFSIntegrationAll9Ops(t *testing.T) {
	endpoint := strings.TrimSpace(os.Getenv("KUBEA_TEST_S3_ENDPOINT"))
	if endpoint == "" {
		t.Skip("KUBEA_TEST_S3_ENDPOINT not set; skipping real RustFS/S3 9-op integration test")
	}
	ak := strings.TrimSpace(os.Getenv("KUBEA_TEST_S3_ACCESS_KEY"))
	if ak == "" {
		ak = "rustfsadmin"
	}
	sk := os.Getenv("KUBEA_TEST_S3_SECRET_KEY")
	if sk == "" {
		sk = "rustfsadmin123"
	}
	bucket := strings.TrimSpace(os.Getenv("KUBEA_TEST_S3_BUCKET"))
	if bucket == "" {
		bucket = "kubea-it-dumps"
	}

	prevCfg := config.GetDumpConfig()
	prevSvc := MinIO
	t.Cleanup(func() {
		config.ApplyDumpConfigFromStore(prevCfg)
		if MinIO != nil {
			MinIO.stopInitRetry()
		}
		MinIO = prevSvc
	})

	host, secure := parseS3Endpoint(endpoint, false)
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        host,
			AccessKeyID:     ak,
			SecretAccessKey: sk,
			BucketName:      bucket,
			UseSSL:          secure,
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})

	// 1. ensureBucket + 2. syncDumpLifecycle (via InitMinIOService)
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService failed: %v", err)
	}
	if MinIO == nil || !MinIO.IsConfigured() {
		t.Fatal("expected MinIO service configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := MinIO.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}

	tag := fmt.Sprintf("it-%d", time.Now().UnixNano())
	if sample := os.Getenv("KUBEA_TEST_HPROF"); sample != "" {
		t.Run("VerifiedNativeHeap", func(t *testing.T) {
			stat, err := os.Stat(sample)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyLocalHeap(sample, stat.Size()); err != nil {
				t.Fatal(err)
			}
			key := "clusters/TST-1/default/order-svc/order-0/" + tag + "_native.hprof"
			defer MinIO.DeleteDump(ctx, key)
			if _, err := (&OOMDumpService{}).uploadChecked(ctx, key, sample, map[string]string{"dump_type": "auto"}, stat.Size()); err != nil {
				t.Fatal(err)
			}
			body, info, err := MinIO.DownloadDump(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			if info.Size != stat.Size() {
				t.Fatalf("download size %d, expected %d", info.Size, stat.Size())
			}
			out, err := os.CreateTemp(t.TempDir(), "download*.hprof")
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(out, body)
			out.Close()
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyLocalHeap(out.Name(), stat.Size()); err != nil {
				t.Fatal(err)
			}
		})
	}
	objStream := fmt.Sprintf("clusters/TST-1/default/order-svc/order-0/%s_stream.hprof", tag)
	objFile := fmt.Sprintf("clusters/TST-1/default/order-svc/order-0/%s_file.hprof", tag)
	payloadStream := []byte("JAVA PROFILE 1.0.2 RUSTFS STREAM PAYLOAD " + tag)
	payloadFile := []byte("JAVA PROFILE 1.0.2 RUSTFS FILE PAYLOAD " + tag)

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		if MinIO != nil {
			_ = MinIO.DeleteDump(cleanCtx, objStream)
			_ = MinIO.DeleteDump(cleanCtx, objFile)
		}
	})

	// 3. UploadDump (PutObject stream)
	upStream, err := MinIO.UploadDump(ctx, objStream, bytes.NewReader(payloadStream), int64(len(payloadStream)), map[string]string{
		"cluster":   "TST-1",
		"dump_type": "manual",
	})
	if err != nil || upStream.Size != int64(len(payloadStream)) {
		t.Fatalf("UploadDump failed: info=%+v err=%v", upStream, err)
	}

	// 4. UploadDumpFromFile (FPutObject)
	localFile := filepath.Join(t.TempDir(), "heap.hprof")
	if err := os.WriteFile(localFile, payloadFile, 0o600); err != nil {
		t.Fatal(err)
	}
	upFile, err := MinIO.UploadDumpFromFile(ctx, objFile, localFile, map[string]string{
		"cluster":   "TST-1",
		"dump_type": "auto",
	})
	if err != nil || upFile.Size != int64(len(payloadFile)) {
		t.Fatalf("UploadDumpFromFile failed: info=%+v err=%v", upFile, err)
	}

	// 5. DownloadDump (full object)
	rc, info, err := MinIO.DownloadDump(ctx, objStream)
	if err != nil {
		t.Fatalf("DownloadDump failed: %v", err)
	}
	gotFull, readErr := io.ReadAll(rc)
	_ = rc.Close()
	if readErr != nil || !bytes.Equal(gotFull, payloadStream) || info.Size != int64(len(payloadStream)) {
		t.Fatalf("DownloadDump payload mismatch: size=%d err=%v", len(gotFull), readErr)
	}

	// 6. Range download via http.ServeContent (206 Partial Content)
	rcRange, infoRange, err := MinIO.DownloadDump(ctx, objFile)
	if err != nil {
		t.Fatalf("DownloadDump (range) failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/k8s/dump/download", nil)
	req.Header.Set("Range", "bytes=5-11")
	rec := httptest.NewRecorder()
	http.ServeContent(rec, req, "heap.hprof", infoRange.LastModified, rcRange)
	_ = rcRange.Close()
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "PROFILE" {
		t.Fatalf("Range GET = (%d, %q), want (206, PROFILE)", rec.Code, rec.Body.String())
	}

	// 7. ListDumps
	listed, err := MinIO.ListDumps(ctx, "clusters/TST-1/default/")
	if err != nil {
		t.Fatalf("ListDumps failed: %v", err)
	}
	var sawStream, sawFile bool
	for _, item := range listed {
		if item.ObjectName == objStream {
			sawStream = true
		}
		if item.ObjectName == objFile {
			sawFile = true
		}
	}
	if !sawStream || !sawFile {
		t.Fatalf("ListDumps missing uploaded objects: sawStream=%v sawFile=%v list=%+v", sawStream, sawFile, listed)
	}

	// 8. GetPresignedURL + live HTTP GET verification (tests SigV4 against real RustFS)
	dlURL, err := MinIO.GetPresignedURL(ctx, objStream, 10*time.Minute)
	if err != nil {
		t.Fatalf("GetPresignedURL failed: %v", err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(dlURL)
	if err != nil {
		t.Fatalf("HTTP GET presigned URL failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(bodyBytes, payloadStream) {
		t.Fatalf("Presigned HTTP GET status=%d body=%q", resp.StatusCode, string(bodyBytes))
	}

	// 9. DeleteOldDumps (non-destructive 365-day window keeps fresh files) + DeleteDump removal check
	if _, err := MinIO.DeleteOldDumps(ctx, 365); err != nil {
		t.Fatalf("DeleteOldDumps failed: %v", err)
	}
	if err := MinIO.DeleteDump(ctx, objStream); err != nil {
		t.Fatalf("DeleteDump failed: %v", err)
	}
	if _, _, err := MinIO.DownloadDump(ctx, objStream); !errors.Is(err, ErrDumpNotFound) {
		t.Fatalf("expected ErrDumpNotFound after DeleteDump, got %v", err)
	}
	_ = strings.TrimSpace("")
}
