package service

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/column"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

type fakeCHRow struct {
	scanFn func(dest ...any) error
}

func (r fakeCHRow) Err() error { return nil }
func (r fakeCHRow) ScanStruct(dest any) error {
	return nil
}
func (r fakeCHRow) Scan(dest ...any) error {
	if r.scanFn != nil {
		return r.scanFn(dest...)
	}
	return sql.ErrNoRows
}

type fakeCHRows struct {
	items [][]any
	idx   int
}

func (r *fakeCHRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeCHRows) Scan(dest ...any) error {
	row := r.items[r.idx-1]
	for i := range dest {
		if i >= len(row) {
			break
		}
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() == reflect.Ptr && !dv.IsNil() {
			dv.Elem().Set(reflect.ValueOf(row[i]))
		}
	}
	return nil
}

func (r *fakeCHRows) ScanStruct(dest any) error        { return nil }
func (r *fakeCHRows) ColumnTypes() []driver.ColumnType { return nil }
func (r *fakeCHRows) Totals(dest ...any) error         { return nil }
func (r *fakeCHRows) Columns() []string                { return nil }
func (r *fakeCHRows) Close() error                     { return nil }
func (r *fakeCHRows) Err() error                       { return nil }

type fakeCHBatch struct {
	appended [][]any
	sent     bool
}

func (b *fakeCHBatch) Abort() error              { return nil }
func (b *fakeCHBatch) Append(v ...any) error     { b.appended = append(b.appended, v); return nil }
func (b *fakeCHBatch) AppendStruct(v any) error  { b.appended = append(b.appended, []any{v}); return nil }
func (b *fakeCHBatch) Column(int) driver.BatchColumn { return nil }
func (b *fakeCHBatch) Flush() error              { return nil }
func (b *fakeCHBatch) Send() error               { b.sent = true; return nil }
func (b *fakeCHBatch) IsSent() bool              { return b.sent }
func (b *fakeCHBatch) Rows() int                 { return len(b.appended) }
func (b *fakeCHBatch) Columns() []column.Interface { return nil }
func (b *fakeCHBatch) Close() error              { return nil }

type mockApmCHConn struct {
	queryFn    func(ctx context.Context, query string, args ...any) (driver.Rows, error)
	queryRowFn func(ctx context.Context, query string, args ...any) driver.Row
	execs      []string
	batches    map[string]*fakeCHBatch
}

func (m *mockApmCHConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	if m.queryFn != nil {
		return m.queryFn(ctx, query, args...)
	}
	return &fakeCHRows{}, nil
}

func (m *mockApmCHConn) QueryRow(ctx context.Context, query string, args ...any) driver.Row {
	if m.queryRowFn != nil {
		return m.queryRowFn(ctx, query, args...)
	}
	return fakeCHRow{}
}

func (m *mockApmCHConn) Exec(ctx context.Context, query string, args ...any) error {
	m.execs = append(m.execs, query)
	return nil
}

func (m *mockApmCHConn) PrepareBatch(ctx context.Context, query string, opts ...driver.PrepareBatchOption) (driver.Batch, error) {
	if m.batches == nil {
		m.batches = make(map[string]*fakeCHBatch)
	}
	b := &fakeCHBatch{}
	m.batches[query] = b
	return b, nil
}

func (m *mockApmCHConn) Ping(ctx context.Context) error { return nil }
func (m *mockApmCHConn) Close() error                   { return nil }

func TestBuildTier3ServiceProxyOptions_PreservesK8sBearerAndUsesClickHouseHeaders(t *testing.T) {
	restCfg := &rest.Config{
		Host:        "https://10.0.0.155:6443",
		BearerToken: "k8s-sa-token-xyz",
		TLSClientConfig: rest.TLSClientConfig{
			Insecure: true,
		},
	}

	opt, err := BuildTier3ServiceProxyOptions(
		restCfg,
		"coroot",
		"coroot-clickhouse",
		8123,
		"coroot_8e40m1yv",
		"default",
		"ch-secret-pass-99",
		10*time.Second,
	)
	if err != nil {
		t.Fatalf("BuildTier3ServiceProxyOptions 失败: %v", err)
	}

	// 核心防冲突断言：Auth.Username / Password 必须为空，严禁覆盖 K8s Bearer Token
	if opt.Auth.Username != "" || opt.Auth.Password != "" {
		t.Fatalf("Tier3 Proxy 模式下 opt.Auth.Username/Password 必须置空，实际: %+v", opt.Auth)
	}
	if opt.Auth.Database != "coroot_8e40m1yv" {
		t.Fatalf("Database 设置错误: %q", opt.Auth.Database)
	}
	if opt.Protocol != clickhouse.HTTP || len(opt.Addr) != 1 || opt.Addr[0] != "10.0.0.155:6443" {
		t.Fatalf("Addr/Protocol 错误: protocol=%v addr=%v", opt.Protocol, opt.Addr)
	}
	wantPath := "/api/v1/namespaces/coroot/services/http:coroot-clickhouse:8123/proxy/"
	if opt.HttpUrlPath != wantPath {
		t.Fatalf("HttpUrlPath = %q, want %q", opt.HttpUrlPath, wantPath)
	}
	if opt.HttpHeaders["Authorization"] != "Bearer k8s-sa-token-xyz" {
		t.Fatalf("K8s BearerToken 丢失: %v", opt.HttpHeaders)
	}
	if opt.HttpHeaders["X-ClickHouse-User"] != "default" ||
		opt.HttpHeaders["X-ClickHouse-Key"] != "ch-secret-pass-99" ||
		opt.HttpHeaders["X-ClickHouse-SSL-Certificate-Auth"] != "off" {
		t.Fatalf("X-ClickHouse-* 请求头不正确: %v", opt.HttpHeaders)
	}

	// 2. Basic Auth 模式：restCfg.Username 非空且无 BearerToken 时应生成 Basic Authorization 头
	basicOpt, err := BuildTier3ServiceProxyOptions(
		&rest.Config{
			Host:     "http://127.0.0.1:8001",
			Username: "kube-admin",
			Password: "kube-secret",
		},
		"coroot",
		"coroot-clickhouse",
		8123,
		"default",
		"ch-reader",
		"ch-pass",
		5*time.Second,
	)
	if err != nil {
		t.Fatalf("Basic 模式 BuildTier3ServiceProxyOptions 失败: %v", err)
	}
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("kube-admin:kube-secret"))
	if basicOpt.HttpHeaders["Authorization"] != wantBasic {
		t.Fatalf("Basic Authorization 头错误: got %q, want %q", basicOpt.HttpHeaders["Authorization"], wantBasic)
	}

	// 3. 纯 HTTP 无凭据代理（如 kubectl proxy）：必须显式存在空 Authorization 键，防止 clickhouse.Open 默认注入 Basic ZGVmYXVsdDo=
	noAuthOpt, err := BuildTier3ServiceProxyOptions(
		&rest.Config{Host: "http://127.0.0.1:8001"},
		"coroot",
		"coroot-clickhouse",
		8123,
		"default",
		"default",
		"ch-pass-only",
		5*time.Second,
	)
	if err != nil {
		t.Fatalf("无凭据代理 BuildTier3ServiceProxyOptions 失败: %v", err)
	}
	authVal, hasAuthKey := noAuthOpt.HttpHeaders["Authorization"]
	if !hasAuthKey || authVal != "" {
		t.Fatalf("无 Bearer/Basic 时必须显式写入空 Authorization 键防 Basic ZGVmYXVsdDo= 注入, got exists=%v val=%q", hasAuthKey, authVal)
	}

	// 若运行环境允许监听本地回环端口，进一步通过真实 clickhouse.Open 验证底层 HTTP 请求未携带 Basic ZGVmYXVsdDo=
	if ln, lErr := net.Listen("tcp", "127.0.0.1:0"); lErr == nil {
		var wireAuth string
		var wireCHUser, wireCHKey string
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wireAuth = r.Header.Get("Authorization")
			wireCHUser = r.Header.Get("X-ClickHouse-User")
			wireCHKey = r.Header.Get("X-ClickHouse-Key")
			w.WriteHeader(http.StatusOK)
		}))
		srv.Listener = ln
		srv.Start()
		defer srv.Close()

		liveOpt, err := BuildTier3ServiceProxyOptions(
			&rest.Config{Host: srv.URL},
			"coroot",
			"coroot-clickhouse",
			8123,
			"default",
			"ch_ops",
			"ch_secret_pw",
			3*time.Second,
		)
		if err != nil {
			t.Fatalf("live BuildTier3ServiceProxyOptions 失败: %v", err)
		}
		conn, oErr := clickhouse.Open(liveOpt)
		if oErr != nil {
			t.Fatalf("clickhouse.Open 失败: %v", oErr)
		}
		defer conn.Close()
		_ = conn.Exec(context.Background(), "SELECT 1")
		if wireAuth != "" {
			t.Fatalf("纯 HTTP 代理严禁泄漏默认 Basic 头, 实际收到 Authorization=%q", wireAuth)
		}
		if wireCHUser != "ch_ops" || wireCHKey != "ch_secret_pw" {
			t.Fatalf("X-ClickHouse 头未送达代理端: user=%q key=%q", wireCHUser, wireCHKey)
		}
	}
}

func TestApmClickHouseResolver_AutoDiscoversSecretDatabaseAndDistributedTables(t *testing.T) {
	origInCluster := config.InClusterMode
	config.InClusterMode = false
	defer func() { config.InClusterMode = origInCluster }()

	cs := fake.NewSimpleClientset(
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "coroot", Name: "coroot-clickhouse"},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"app.kubernetes.io/name": "coroot-clickhouse"},
				Ports: []corev1.ServicePort{
					{Name: "native", Port: 9000, Protocol: corev1.ProtocolTCP},
					{Name: "http", Port: 8123, Protocol: corev1.ProtocolTCP},
				},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "coroot", Name: "coroot-clickhouse"},
			Data: map[string][]byte{
				"password": []byte("extracted-ch-pwd"),
			},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Namespace: "coroot", Name: "coroot-clickhouse-shard-0"},
			Spec: appsv1.StatefulSetSpec{
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "coroot-clickhouse"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "clickhouse",
								Env: []corev1.EnvVar{
									{
										Name: "CLICKHOUSE_PASSWORD",
										ValueFrom: &corev1.EnvVarSource{
											SecretKeyRef: &corev1.SecretKeySelector{
												LocalObjectReference: corev1.LocalObjectReference{Name: "coroot-clickhouse"},
												Key:                  "password",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	)

	var capturedOpts []*clickhouse.Options
	mockConn := &mockApmCHConn{
		queryRowFn: func(ctx context.Context, query string, args ...any) driver.Row {
			if strings.Contains(query, "FROM system.tables") {
				return fakeCHRow{scanFn: func(dest ...any) error {
					*(dest[0].(*string)) = "coroot_8e40m1yv"
					return nil
				}}
			}
			return fakeCHRow{}
		},
		queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
			if strings.Contains(query, "SELECT name FROM system.tables") {
				return &fakeCHRows{items: [][]any{
					{"otel_traces"},
					{"otel_traces_distributed"},
					{"otel_traces_histogram_distributed"},
					{"otel_traces_trace_id_ts_distributed"},
					{"profiling_samples_distributed"},
					{"profiling_stacks_distributed"},
					{"profiling_profiles_distributed"},
				}}, nil
			}
			if strings.Contains(query, "FROM system.columns") {
				return &fakeCHRows{items: [][]any{{"NetSockPeerAddr"}}}, nil
			}
			return &fakeCHRows{}, nil
		},
	}

	resolver := NewApmClickHouseResolver(
		&config.ApmConfig{},
		nil,
		func(cluster string) (kubernetes.Interface, error) { return cs, nil },
		func(cluster string) (*rest.Config, error) {
			return &rest.Config{
				Host:            "https://10.0.0.155:6443",
				TLSClientConfig: rest.TLSClientConfig{Insecure: true},
			}, nil
		},
	)
	resolver.SetOpenConnForTest(func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
		cp := *opt
		capturedOpts = append(capturedOpts, &cp)
		return mockConn, nil
	})

	resolved, err := resolver.Resolve(context.Background(), "TST-1")
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if resolved.TransportTier != "k8s_service_proxy" || resolved.Database != "coroot_8e40m1yv" {
		t.Fatalf("解析层级或库名错误: tier=%q db=%q", resolved.TransportTier, resolved.Database)
	}
	if !resolved.HasOtelTraces || !resolved.HasHistogramMV || !resolved.HasTraceIdTs || !resolved.HasProfiling || !resolved.HasNetSockPeerAddr {
		t.Fatalf("表特性探测结果不完整: %+v", resolved)
	}
	if got := resolved.Table("otel_traces"); got != "`coroot_8e40m1yv`.`otel_traces_distributed`" {
		t.Fatalf("分布式表映射错误: got %s", got)
	}
	if len(capturedOpts) == 0 || capturedOpts[len(capturedOpts)-1].HttpHeaders["X-ClickHouse-Key"] != "extracted-ch-pwd" {
		t.Fatalf("未能从 StatefulSet Secret 自动提取 ClickHouse 密码: %+v", capturedOpts)
	}
}

func TestEnsureApmSchemaIdempotent_AlignsWithCorootHistogramAndServiceNameMVs(t *testing.T) {
	mockConn := &mockApmCHConn{}
	tables := map[string]bool{}
	hasNetSock := false

	ensureApmSchemaIdempotent(context.Background(), mockConn, "kubea_apm", tables, &hasNetSock, 7*86400)

	if !hasNetSock {
		t.Fatal("新建 otel_traces 后 hasNetSockCol 应标记为 true")
	}
	for _, required := range []string{
		"profiling_stacks",
		"profiling_samples",
		"profiling_profiles",
		"profiling_profiles_mv",
		"otel_traces",
		"otel_traces_trace_id_ts",
		"otel_traces_trace_id_ts_mv",
		"otel_traces_histogram",
		"otel_traces_histogram_mv",
		"otel_traces_service_name",
		"otel_traces_service_name_mv",
	} {
		if !tables[required] {
			t.Fatalf("ensureApmSchemaIdempotent 未标记已创建表 %q", required)
		}
	}

	joinedDDL := strings.Join(mockConn.execs, "\n")
	for _, mustContain := range []string{
		"Duration UInt64 CODEC(ZSTD(1))",
		"Root UInt8",
		"Bucket Float64",
		"Total UInt64",
		"Failed UInt64",
		"SummingMergeTree()",
		"roundDown(Duration / 1000000, [0, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000]) AS Bucket",
		"otel_traces_service_name_mv",
	} {
		if !strings.Contains(joinedDDL, mustContain) {
			t.Fatalf("DDL 缺少 Coroot 兼容片段 %q:\n%s", mustContain, joinedDDL)
		}
	}
}

func TestApmClickHouseResolver_NegativeCache60sAndInvalidateOnStoreSave(t *testing.T) {
	dsStore := NewApmDatasourceStore(nil, "default", t.TempDir()+"/ds.json")
	_ = dsStore.Upsert(UpsertApmDatasourceInput{
		Scope:              "default",
		ClickHouseAddr:     "127.0.0.1:9000",
		ClickHouseDatabase: "kubea_apm",
	})
	resolver := NewApmClickHouseResolver(&config.ApmConfig{}, dsStore, nil, nil)
	now := time.Unix(1700000000, 0)
	resolver.nowFn = func() time.Time { return now }

	var openCalls int
	var shouldFail = true
	resolver.SetOpenConnForTest(func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
		openCalls++
		if shouldFail {
			return nil, errors.New("connection refused")
		}
		return &mockApmCHConn{
			queryFn: func(ctx context.Context, query string, args ...any) (driver.Rows, error) {
				if strings.Contains(query, "SELECT name FROM system.tables") {
					return &fakeCHRows{items: [][]any{{"otel_traces"}}}, nil
				}
				return &fakeCHRows{}, nil
			},
		}, nil
	})

	// 1. ResolveReadOnly 失败后 60s 内命中负向缓存，不再重复拨号阻塞
	if _, err := resolver.ResolveReadOnly(context.Background(), "TST-NEG"); err == nil {
		t.Fatal("首次探测应失败")
	}
	if _, err := resolver.ResolveReadOnly(context.Background(), "TST-NEG"); err == nil {
		t.Fatal("60s 内第二次探测应命中负向缓存返回错误")
	}
	if openCalls != 1 {
		t.Fatalf("60s 负向缓存内不应重复拨号: openCalls=%d", openCalls)
	}

	// 2. 数据源保存触发 store.OnChange -> InvalidateAll() 立即清空负向缓存
	shouldFail = false
	_ = dsStore.Upsert(UpsertApmDatasourceInput{
		Scope:              "cluster",
		Cluster:            "TST-NEG",
		ClickHouseAddr:     "127.0.0.1:9001",
		ClickHouseDatabase: "kubea_apm",
	})
	if res, err := resolver.ResolveReadOnly(context.Background(), "TST-NEG"); err != nil || res == nil {
		t.Fatalf("数据源保存清空负向缓存后应立即重连成功: res=%+v err=%v", res, err)
	}
	if openCalls != 2 {
		t.Fatalf("期望重新拨号 1 次 (总计 2): openCalls=%d", openCalls)
	}
}
