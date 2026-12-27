package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"
)

func TestIsKubeaDumpKey(t *testing.T) {
	cases := map[string]bool{
		"default/order/order-7d9f8c6b5-abcde/20261019_162052_heapdump_x.hprof": true,
		"dump20260725.zip":                    false, // bucket 根目录手动放入的文件
		"default/manual.hprof":      false, // 层级不符
		"default/order/pod/x.zip":   false, // 非 hprof
		"default/order/pod/x.hprof": true,
	}
	for key, want := range cases {
		if got := isKubeaDumpKey(key); got != want {
			t.Errorf("isKubeaDumpKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestBuildDumpLifecycle(t *testing.T) {
	existing := lifecycle.NewConfiguration()
	existing.Rules = []lifecycle.Rule{
		{ID: "manual-tmp", Status: "Enabled", RuleFilter: lifecycle.Filter{Prefix: "tmp/"}, Expiration: lifecycle.Expiration{Days: 1}},
		{ID: dumpLifecycleRulePrefix + "old-ns", Status: "Enabled", RuleFilter: lifecycle.Filter{Prefix: "old-ns/"}, Expiration: lifecycle.Expiration{Days: 30}},
	}

	cfg := buildDumpLifecycle(existing, map[string]bool{"default": true, "middle": true}, 7)

	if len(cfg.Rules) != 3 {
		t.Fatalf("rules = %d, want 3（外来规则 1 + kubea 规则 2）: %+v", len(cfg.Rules), cfg.Rules)
	}
	if cfg.Rules[0].ID != "manual-tmp" || cfg.Rules[0].Expiration.Days != 1 {
		t.Errorf("外来规则应原样保留: %+v", cfg.Rules[0])
	}
	// 不在命名空间集合里的旧 kubea 规则被移除；其余按命名空间排序
	for i, ns := range []string{"default", "middle"} {
		r := cfg.Rules[i+1]
		if r.ID != dumpLifecycleRulePrefix+ns || r.RuleFilter.Prefix != ns+"/" || r.Expiration.Days != 7 || r.Status != "Enabled" {
			t.Errorf("kubea 规则 %d = %+v, want ns=%s 7 天", i, r, ns)
		}
	}
}

func TestDownloadDump_MissingObjectIsNotFound(t *testing.T) {
	const body = "JAVA PROFILE 1.0.2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/heap-dumps/ns/svc/pod/ok.hprof" {
			w.Header().Set("ETag", `"abc"`)
			http.ServeContent(w, r, "ok.hprof", time.Date(2026, 10, 19, 8, 0, 0, 0, time.UTC), strings.NewReader(body)) // 含 Range
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`)
		}
	}))
	defer srv.Close()

	client, err := minio.New(strings.TrimPrefix(srv.URL, "http://"), &minio.Options{
		Creds:  credentials.NewStaticV4("ak", "sk", ""),
		Region: "us-east-1", // 跳过 bucket location 探测
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &MinIOService{client: client, bucketName: "heap-dumps", configured: true}

	if _, _, err := m.DownloadDump(context.Background(), "ns/svc/pod/gone.hprof"); !errors.Is(err, ErrDumpNotFound) {
		t.Fatalf("不存在的对象: err = %v, want ErrDumpNotFound", err)
	}

	reader, info, err := m.DownloadDump(context.Background(), "ns/svc/pod/ok.hprof")
	if err != nil {
		t.Fatalf("存在的对象: err = %v", err)
	}
	defer reader.Close()
	if info.Size != int64(len(body)) {
		t.Errorf("size = %d, want %d", info.Size, len(body))
	}

	// 代理下载经 http.ServeContent：Range 请求（断点续传）返回 206 与对应片段
	req := httptest.NewRequest(http.MethodGet, "/api/k8s/dump/download", nil)
	req.Header.Set("Range", "bytes=5-11")
	rec := httptest.NewRecorder()
	http.ServeContent(rec, req, "ok.hprof", info.LastModified, reader)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "PROFILE" {
		t.Errorf("Range 下载: code=%d body=%q, want 206 %q", rec.Code, rec.Body.String(), "PROFILE")
	}

	// 完整下载
	rec = httptest.NewRecorder()
	http.ServeContent(rec, httptest.NewRequest(http.MethodGet, "/api/k8s/dump/download", nil), "ok.hprof", info.LastModified, reader)
	if rec.Code != http.StatusOK || rec.Body.String() != body || rec.Header().Get("Content-Length") != "18" {
		t.Errorf("完整下载: code=%d len=%s body=%q", rec.Code, rec.Header().Get("Content-Length"), rec.Body.String())
	}
}

func TestIsInClusterMinIOHost(t *testing.T) {
	cases := map[string]bool{
		"minio":                           true,
		"minio:9000":                      true,
		"MinIO.middle":                    true,
		"minio.middle":                    true,
		"minio.middle.svc":                true,
		"minio.middle.svc:9000":           true,
		"minio.middle.svc.cluster.local":  true,
		"10.0.3.205":                     false, // 外部主机二进制部署（RustFS / 独立 MinIO）
		"10.0.3.205:9000":                false, // 外部主机二进制部署带端口
		"10.0.2.137":                     false, // 已配置为 NodePort IP
		"::1":                             false, // IPv6
		"[::1]":                           false, // IPv6 带括号
		"[2001:db8::1]:9000":              false, // IPv6 带端口
		"rustfs.middle.svc.cluster.local": false, // 非 middle/minio Service
		"s3.example.com":                  false, // 外部域名
		"":                                false,
	}
	for host, want := range cases {
		if got := isInClusterMinIOHost(host); got != want {
			t.Errorf("isInClusterMinIOHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestEnsureBucket_ToleratesAlreadyOwnedAndCaches(t *testing.T) {
	var headCalls, putCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/heap-dumps" && r.URL.Path != "/heap-dumps/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodHead:
			headCalls++
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			putCalls++
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>BucketAlreadyOwnedByYou</Code><Message>Your previous request to create the named bucket succeeded and you already own it.</Message></Error>`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client, err := minio.New(strings.TrimPrefix(srv.URL, "http://"), &minio.Options{
		Creds:  credentials.NewStaticV4("ak", "sk", ""),
		Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &MinIOService{client: client, bucketName: "heap-dumps", configured: true}

	if err := m.ensureBucket(context.Background()); err != nil {
		t.Fatalf("首次 ensureBucket 应容忍 BucketAlreadyOwnedByYou: %v", err)
	}
	if !m.bucketEnsured {
		t.Fatalf("bucketEnsured 应置为 true")
	}
	if err := m.ensureBucket(context.Background()); err != nil {
		t.Fatalf("二次 ensureBucket 应直接走缓存成功: %v", err)
	}
	if headCalls != 1 || putCalls != 1 {
		t.Fatalf("期望仅发起 1 次 HEAD 与 1 次 PUT，实际 head=%d put=%d", headCalls, putCalls)
	}
}

func TestParseS3EndpointAndExternalPresign(t *testing.T) {
	cases := []struct {
		raw      string
		defSSL   bool
		wantHost string
		wantSSL  bool
	}{
		{"kubea-rustfs:9000", false, "kubea-rustfs:9000", false},
		{"https://s3.example.com/", false, "s3.example.com", true},
		{"http://10.0.0.155:30900/", true, "10.0.0.155:30900", false},
	}
	for _, tc := range cases {
		h, sec := parseS3Endpoint(tc.raw, tc.defSSL)
		if h != tc.wantHost || sec != tc.wantSSL {
			t.Fatalf("parseS3Endpoint(%q, %v) = (%q, %v), want (%q, %v)", tc.raw, tc.defSSL, h, sec, tc.wantHost, tc.wantSSL)
		}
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

	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:         "127.0.0.1:1",
			ExternalEndpoint: "https://s3-public.example.com",
			AccessKeyID:      "rustfs-ak",
			SecretAccessKey:  "rustfs-sk-123456",
			BucketName:       "heap-dumps",
			UseSSL:           false,
			Region:           "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService failed: %v", err)
	}
	if MinIO == nil || !MinIO.IsConfigured() {
		t.Fatal("expected MinIO configured")
	}
	signed, err := MinIO.GetPresignedURL(context.Background(), "clusters/TST-1/default/app/pod-0/heap.hprof", 15*time.Minute)
	if err != nil {
		t.Fatalf("GetPresignedURL failed: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("url.Parse(%q) failed: %v", signed, err)
	}
	if u.Scheme != "https" || u.Host != "s3-public.example.com" {
		t.Fatalf("expected https://s3-public.example.com, got %s://%s", u.Scheme, u.Host)
	}
	if !strings.Contains(u.RawQuery, "X-Amz-Signature=") {
		t.Fatalf("expected SigV4 signature in query, got %q", u.RawQuery)
	}
}

func TestReadScheduleReportFromS3_ContextAliveAndRetentionErrorRetry(t *testing.T) {
	prevCfg := config.GetDumpConfig()
	prevSvc := MinIO
	prevLastRun := lastDumpRetentionRun
	t.Cleanup(func() {
		config.ApplyDumpConfigFromStore(prevCfg)
		if MinIO != nil {
			MinIO.stopInitRetry()
		}
		MinIO = prevSvc
		dumpRetentionMu.Lock()
		lastDumpRetentionRun = prevLastRun
		dumpRetentionMu.Unlock()
	})

	const wantHTML = "<html><body>report-body-after-headers</body></html>"
	lastMod := time.Now().UTC().Format(http.TimeFormat)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/heap-dumps/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "lifecycle"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchLifecycleConfiguration</Code></Error>`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "list-type=2"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>simulated list failure</Message></Error>`))
		case (r.Method == http.MethodHead || r.Method == http.MethodGet) && strings.HasSuffix(r.URL.Path, "/run-1.html"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(wantHTML)))
			w.Header().Set("ETag", `"run1-etag"`)
			w.Header().Set("Last-Modified", lastMod)
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodHead {
				return
			}
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			// Wait briefly after headers so any premature dCancel() would cancel r.Context()
			select {
			case <-time.After(40 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			if r.Context().Err() == nil {
				_, _ = w.Write([]byte(wantHTML))
			}
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        u.Host,
			AccessKeyID:     "test-ak",
			SecretAccessKey: "test-sk-123456",
			BucketName:      "heap-dumps",
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService: %v", err)
	}

	got, ok := readScheduleReportFromS3("clusters/TST-1/default/agent-reports/run-1.html")
	if !ok || string(got) != wantHTML {
		t.Fatalf("readScheduleReportFromS3 = (%q, %v), want (%q, true)", string(got), ok, wantHTML)
	}

	dumpRetentionMu.Lock()
	lastDumpRetentionRun = time.Time{}
	dumpRetentionMu.Unlock()
	runDailyObjectStorageRetention(context.Background())
	dumpRetentionMu.Lock()
	afterErrRun := lastDumpRetentionRun
	dumpRetentionMu.Unlock()
	if !afterErrRun.IsZero() {
		t.Fatalf("expected lastDumpRetentionRun to stay zero after DeleteOldDumps failure, got %v", afterErrRun)
	}
}


func TestDeleteOldDumps_PreservesDeletedCountAndReturnsErrors(t *testing.T) {
	prevCfg := config.GetDumpConfig()
	prevSvc := MinIO
	prevLastRun := lastDumpRetentionRun
	t.Cleanup(func() {
		config.ApplyDumpConfigFromStore(prevCfg)
		if MinIO != nil {
			MinIO.stopInitRetry()
		}
		MinIO = prevSvc
		dumpRetentionMu.Lock()
		lastDumpRetentionRun = prevLastRun
		dumpRetentionMu.Unlock()
	})

	oldTime := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02T15:04:05.000Z")
	listXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>heap-dumps</Name>
  <Prefix></Prefix>
  <KeyCount>2</KeyCount>
  <IsTruncated>false</IsTruncated>
  <Contents>
    <Key>clusters/TST-1/ns-a/svc/pod-1/old-ok.hprof</Key>
    <LastModified>%s</LastModified>
    <ETag>"1"</ETag>
    <Size>128</Size>
  </Contents>
  <Contents>
    <Key>clusters/TST-1/ns-a/svc/pod-2/old-fail.hprof</Key>
    <LastModified>%s</LastModified>
    <ETag>"2"</ETag>
    <Size>256</Size>
  </Contents>
</ListBucketResult>`, oldTime, oldTime)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/heap-dumps/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "lifecycle"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchLifecycleConfiguration</Code></Error>`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "list-type=2"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(listXML))
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/old-ok.hprof"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/old-fail.hprof"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>simulated delete failure</Message></Error>`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        u.Host,
			AccessKeyID:     "test-ak",
			SecretAccessKey: "test-sk-123456",
			BucketName:      "heap-dumps",
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService: %v", err)
	}

	deleted, err := MinIO.DeleteOldDumps(context.Background(), 30)
	if deleted != 1 {
		t.Fatalf("DeleteOldDumps deleted = %d, want 1", deleted)
	}
	if err == nil || !strings.Contains(err.Error(), "old-fail.hprof") {
		t.Fatalf("expected error referencing old-fail.hprof, got %v", err)
	}

	dumpRetentionMu.Lock()
	lastDumpRetentionRun = time.Time{}
	dumpRetentionMu.Unlock()
	runDailyObjectStorageRetention(context.Background())
	dumpRetentionMu.Lock()
	afterErrRun := lastDumpRetentionRun
	dumpRetentionMu.Unlock()
	if !afterErrRun.IsZero() {
		t.Fatalf("expected lastDumpRetentionRun to remain zero on partial delete failure, got %v", afterErrRun)
	}
}

func TestClusterLocalRustFSPresignedURLGating(t *testing.T) {
	cases := map[string]bool{
		"kubea-rustfs":                             true,
		"kubea-rustfs:9000":                        true,
		"kubea-rustfs.default.svc":       true,
		"kubea-rustfs.default.svc:9000":  true,
		"s3.internal.cluster.local":                true,
		"127.0.0.1:9000":                           false,
		"10.0.0.155:30900":                      false,
		"localhost:9000":                           false,
		"s3.example.com":                           false,
		"s3.example.com:9000":                      false,
	}
	for host, want := range cases {
		if got := isClusterLocalS3Host(host); got != want {
			t.Errorf("isClusterLocalS3Host(%q) = %v, want %v", host, got, want)
		}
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

	// 1. 内置 RustFS 未配 external_endpoint -> 不支持外网预签名，调用 GetPresignedURL 返回 ErrPresignedURLUnavailable
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        "kubea-rustfs:9000",
			AccessKeyID:     "rustfs-ak",
			SecretAccessKey: "rustfs-sk-123456",
			BucketName:      "heap-dumps",
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService: %v", err)
	}
	if MinIO.SupportsExternalPresignedURL() {
		t.Fatal("expected SupportsExternalPresignedURL()=false for cluster-local kubea-rustfs without external_endpoint")
	}
	if _, err := MinIO.GetPresignedURL(context.Background(), "clusters/TST-1/ns/svc/pod/a.hprof", time.Hour); !errors.Is(err, ErrPresignedURLUnavailable) {
		t.Fatalf("expected ErrPresignedURLUnavailable, got %v", err)
	}

	// 2. 配置 external_endpoint -> 恢复支持外部预签名 URL
	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:         "kubea-rustfs:9000",
			ExternalEndpoint: "https://s3-public.example.com",
			AccessKeyID:      "rustfs-ak",
			SecretAccessKey:  "rustfs-sk-123456",
			BucketName:       "heap-dumps",
			Region:           "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService with external_endpoint: %v", err)
	}
	if !MinIO.SupportsExternalPresignedURL() {
		t.Fatal("expected SupportsExternalPresignedURL()=true when external_endpoint is configured")
	}
	extURL, err := MinIO.GetPresignedURL(context.Background(), "clusters/TST-1/ns/svc/pod/a.hprof", time.Hour)
	if err != nil || !strings.HasPrefix(extURL, "https://s3-public.example.com/") {
		t.Fatalf("unexpected external presigned URL (%q, %v)", extURL, err)
	}
}
