package service

import (
	"context"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

func TestGetSLABucketErrorDetailsGroupsStatusesAndCancels(t *testing.T) {
	rows := &slaErrorDetailsTestRows{values: []slaErrorDetailsTestRow{
		{domain: "", path: "/mainApi/order/create", idx: 0, status: 499, count: 5, slow: 2, fast: 2},
		{domain: "", path: "/mainApi/order/create", idx: 0, status: 500, count: 3},
		{domain: "", path: "/mainApi/order/create", idx: 0, status: 499, count: 1, slow: 1, fast: 0},
		{domain: "mes.example.com", path: "/mainApi/order/create", idx: 0, status: 404, count: 2},
		{domain: "", path: "/mainApi/order/update", idx: 1, status: 502, count: 1},
	}}
	conn := &slaErrorDetailsTestConn{rows: rows}
	ch := &ClickHouseService{conn: conn}
	start := time.Date(2026, 11, 6, 6, 0, 0, 0, time.UTC)
	got, err := ch.GetSLABucketErrorDetails(t.Context(), start, start.Add(time.Hour), 1, DefaultMonitorSLASettings(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[int64]SLABucketErrorDetails{
		"|/mainApi/order/create":                {0: {CancelledRequests: 6, SlowCancelledRequests: 3, FastCancelledRequests: 2, StatusCounts: map[int]uint64{499: 6, 500: 3}}},
		"mes.example.com|/mainApi/order/create": {0: {StatusCounts: map[int]uint64{404: 2}}},
		"|/mainApi/order/update":                {1: {StatusCounts: map[int]uint64{502: 1}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("状态码与取消计数应按入口/路径/桶分别累加: got=%+v want=%+v", got, want)
	}
	if rows.closed != 1 {
		t.Fatalf("rows.Close 调用次数=%d，期望1", rows.closed)
	}
	if !errors.Is(conn.ctx.Err(), context.Canceled) {
		t.Fatalf("查询结束后应释放子 context，实际 %v", conn.ctx.Err())
	}
}

func TestGetSLABucketErrorDetailsQueryBoundariesAndFilters(t *testing.T) {
	conn := &slaErrorDetailsTestConn{rows: &slaErrorDetailsTestRows{}}
	cfg := &config.AppConfig{}
	cfg.Monitor.DomainAllowlist = []string{"mes.example.com"}
	ch := &ClickHouseService{conn: conn, config: cfg}
	start := time.Date(2026, 11, 6, 6, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	before := time.Now()
	_, err := ch.GetSLABucketErrorDetails(t.Context(), start, end, 7, DefaultMonitorSLASettings(nil))
	if err != nil {
		t.Fatal(err)
	}
	if conn.ctx == nil {
		t.Fatal("必须发起有界的原始表查询")
	}
	deadline, ok := conn.ctx.Deadline()
	if !ok || deadline.After(before.Add(21*time.Second)) || deadline.Before(before.Add(19*time.Second)) {
		t.Fatalf("查询必须绑定20s超时，实际 deadline=%v ok=%v", deadline, ok)
	}
	for _, fragment := range []string{
		"FROM nginxlogs.nginx_access", "timestamp >= ? AND timestamp < ?", "path != ''",
		"NOT ((status >= 200 AND status < 300) OR status IN (301, 302, 303, 304, 307, 308))",
		"dateDiff('minute', ?, toStartOfMinute(timestamp), 'UTC')",
		"status = 499 AND responsetime >= ?",
		"status = 499 AND responsetime < ?",
		"GROUP BY domain, path, bucket_idx, status", "domain = ? OR domain LIKE ?",
		"status != 101", "lower(path) != ?", "lower(path) NOT LIKE ?",
	} {
		if !strings.Contains(conn.query, fragment) {
			t.Errorf("查询缺少边界/过滤 %q: %s", fragment, conn.query)
		}
	}
	if strings.Contains(conn.query, "domain != ''") {
		t.Fatal("空域名是真实入口，不得排除")
	}
	wantArgs := []any{start, 7, 1.0, 0.1, start, end, "mes.example.com", "%.mes.example.com", "/ws", "%/ws/%", "%/websocket%", "/socket.io/%"}
	if !reflect.DeepEqual(conn.args, wantArgs) {
		t.Fatalf("窗口/阈值/过滤参数不匹配: got=%v want=%v", conn.args, wantArgs)
	}
}

func TestGetSLABucketErrorDetailsNormalizesShortWindowAndRespectsParentDeadline(t *testing.T) {
	conn := &slaErrorDetailsTestConn{rows: &slaErrorDetailsTestRows{}}
	ch := &ClickHouseService{conn: conn}
	settings := DefaultMonitorSLASettings(nil)
	settings.IgnoreWebSocket = false
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	parentDeadline, _ := ctx.Deadline()
	_, err := ch.GetSLABucketErrorDetails(ctx, time.Now().Add(-time.Hour), time.Now(), 0, settings)
	if err != nil {
		t.Fatal(err)
	}
	if conn.ctx == nil {
		t.Fatal("必须发起有界的原始表查询")
	}
	if conn.args[1] != 1 {
		t.Fatalf("非正短窗应归一化为1分钟: %v", conn.args[1])
	}
	deadline, _ := conn.ctx.Deadline()
	if !deadline.Equal(parentDeadline) {
		t.Fatalf("查询不得延长上游截止时间: parent=%v query=%v", parentDeadline, deadline)
	}
	if strings.Contains(conn.query, "status != 101") || strings.Contains(conn.query, "lower(path)") || len(conn.args) != 6 {
		t.Fatalf("关闭WS过滤时不应附加WS条件: query=%s args=%v", conn.query, conn.args)
	}
}

func TestGetSLABucketErrorDetailsErrorsCloseRows(t *testing.T) {
	wantErr := errors.New("read failed")
	for _, tc := range []struct {
		name     string
		queryErr error
		scanErr  error
		rowsErr  error
	}{
		{name: "query", queryErr: wantErr},
		{name: "scan", scanErr: wantErr},
		{name: "rows", rowsErr: wantErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := &slaErrorDetailsTestRows{values: []slaErrorDetailsTestRow{{status: 500, count: 1}}, scanErr: tc.scanErr, rowsErr: tc.rowsErr}
			conn := &slaErrorDetailsTestConn{rows: rows, queryErr: tc.queryErr}
			ch := &ClickHouseService{conn: conn}
			_, err := ch.GetSLABucketErrorDetails(t.Context(), time.Now().Add(-time.Hour), time.Now(), 1, DefaultMonitorSLASettings(nil))
			if !errors.Is(err, wantErr) {
				t.Fatalf("应保留根因错误，实际 %v", err)
			}
			if tc.queryErr == nil && rows.closed != 1 {
				t.Fatalf("失败路径必须关闭rows，实际 %d", rows.closed)
			}
			if !errors.Is(conn.ctx.Err(), context.Canceled) {
				t.Fatalf("失败路径必须释放context，实际 %v", conn.ctx.Err())
			}
		})
	}
}

func TestGetSLABucketErrorDetailsRequiresConnection(t *testing.T) {
	ch := &ClickHouseService{}
	_, err := ch.GetSLABucketErrorDetails(t.Context(), time.Now().Add(-time.Hour), time.Now(), 1, DefaultMonitorSLASettings(nil))
	if err == nil {
		t.Fatal("未建立连接必须返回错误")
	}
}

type slaErrorDetailsTestConn struct {
	driver.Conn
	rows     *slaErrorDetailsTestRows
	queryErr error
	ctx      context.Context
	query    string
	args     []any
}

func (c *slaErrorDetailsTestConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	c.ctx, c.query, c.args = ctx, query, args
	return c.rows, c.queryErr
}

type slaErrorDetailsTestRow struct {
	domain string
	path   string
	idx    int64
	status int32
	count  uint64
	slow   uint64
	fast   uint64
}

type slaErrorDetailsTestRows struct {
	driver.Rows
	values  []slaErrorDetailsTestRow
	pos     int
	closed  int
	scanErr error
	rowsErr error
}

func (r *slaErrorDetailsTestRows) Next() bool {
	r.pos++
	return r.pos <= len(r.values)
}

func (r *slaErrorDetailsTestRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	v := r.values[r.pos-1]
	*dest[0].(*string), *dest[1].(*string) = v.domain, v.path
	*dest[2].(*int64), *dest[3].(*int32) = v.idx, v.status
	*dest[4].(*uint64), *dest[5].(*uint64), *dest[6].(*uint64) = v.count, v.slow, v.fast
	return nil
}

func (r *slaErrorDetailsTestRows) Close() error { r.closed++; return nil }
func (r *slaErrorDetailsTestRows) Err() error   { return r.rowsErr }
