package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"k8s.io/client-go/kubernetes/fake"
)

func TestLogExport_OptionValidationAndFilename(t *testing.T) {
	if f, err := ParseLogExportFormat(""); err != nil || f != LogExportFormatTXT {
		t.Fatalf("empty format = (%q, %v), want (txt, nil)", f, err)
	}
	if f, err := ParseLogExportFormat(".CSV"); err != nil || f != LogExportFormatCSV {
		t.Fatalf(".CSV format = (%q, %v), want (csv, nil)", f, err)
	}
	if _, err := ParseLogExportFormat("xlsx"); !IsKeywordValidationError(err) {
		t.Fatalf("invalid format err = %v, want KeywordValidationError", err)
	}

	if o, err := ParseLogExportOrder(""); err != nil || o != LogExportOrderAsc {
		t.Fatalf("empty order = (%q, %v), want (asc, nil)", o, err)
	}
	if o, err := ParseLogExportOrder("DESC"); err != nil || o != LogExportOrderDesc {
		t.Fatalf("DESC order = (%q, %v), want (desc, nil)", o, err)
	}
	if _, err := ParseLogExportOrder("random"); !IsKeywordValidationError(err) {
		t.Fatalf("invalid order err = %v, want KeywordValidationError", err)
	}

	if l, err := NormalizeLogExportLimit(0); err != nil || l != LogExportDefaultLimit {
		t.Fatalf("default limit = (%d, %v), want (%d, nil)", l, err, LogExportDefaultLimit)
	}
	if l, err := NormalizeLogExportLimit(250000); err != nil || l != LogExportMaxLimit {
		t.Fatalf("capped limit = (%d, %v), want (%d, nil)", l, err, LogExportMaxLimit)
	}
	if _, err := NormalizeLogExportLimit(-5); !IsKeywordValidationError(err) {
		t.Fatalf("negative limit err = %v, want KeywordValidationError", err)
	}

	now := time.Date(2026, 12, 7, 9, 12, 3, 0, time.UTC)
	if fn := ResolveLogExportFilename("../bad/name", "prod-a", "csv", now); fn != "bad-name.csv" {
		t.Fatalf("ResolveLogExportFilename sanitized = %q", fn)
	}
	if fn := ResolveLogExportFilename("app-errors.TXT", "prod-a", "txt", now); fn != "app-errors.TXT" {
		t.Fatalf("ResolveLogExportFilename preserve ext = %q", fn)
	}
	if def := ResolveLogExportFilename("", "prod-a", "jsonl", now); !strings.HasPrefix(def, "kubea-logs-prod-a-") || !strings.HasSuffix(def, ".jsonl") {
		t.Fatalf("ResolveLogExportFilename default = %q", def)
	}

	// Verify exportHTTPClient reuses Transport without 30s query timeout.
	tr := &http.Transport{MaxIdleConns: 7}
	base := &http.Client{Timeout: 30 * time.Second, Transport: tr}
	ec := exportHTTPClient(base)
	if ec.Timeout != 0 || ec.Transport != tr {
		t.Fatalf("exportHTTPClient timeout=%v transport=%p, want 0 and %p", ec.Timeout, ec.Transport, tr)
	}
}

func TestLogExport_VLogBatchedCursorStreamingAndFormats(t *testing.T) {
	baseTS := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	// Generate > LogExportBatchSize entries (3050 rows) including identical timestamps to exercise cursor tie-breaking.
	totalRows := LogExportBatchSize + 550
	type row struct {
		ts  time.Time
		msg string
	}
	dataset := make([]row, totalRows)
	for i := 0; i < totalRows; i++ {
		// Make rows 2498..2502 share the exact same timestamp across the batch boundary!
		tsOffset := i
		if i >= 2498 && i <= 2502 {
			tsOffset = 2498
		}
		dataset[i] = row{
			ts:  baseTS.Add(time.Duration(tsOffset) * time.Millisecond),
			msg: fmt.Sprintf("ERROR line-%04d trace_id=trace-%04d", i, i),
		}
	}

	var batchCalls atomic.Int32
	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batchCalls.Add(1)
		_ = r.ParseForm()
		q := r.Form.Get("query")
		lim, _ := strconv.Atoi(r.Form.Get("limit"))
		if lim <= 0 {
			lim = 200
		}
		start, _ := time.Parse(time.RFC3339Nano, r.Form.Get("start"))
		end, _ := time.Parse(time.RFC3339Nano, r.Form.Get("end"))
		asc := strings.Contains(q, "sort by (_time) asc")

		matched := make([]row, 0)
		for _, item := range dataset {
			if (!start.IsZero() && item.ts.Before(start)) || (!end.IsZero() && item.ts.After(end)) {
				continue
			}
			matched = append(matched, item)
		}
		if !asc {
			for i, j := 0, len(matched)-1; i < j; i, j = i+1, j-1 {
				matched[i], matched[j] = matched[j], matched[i]
			}
		}
		if len(matched) > lim {
			matched = matched[:lim]
		}
		for _, item := range matched {
			fmt.Fprintf(w, `{"_time":%q,"_msg":%q,"kubernetes.pod_namespace":"app-crm","kubernetes.pod_name":"crm-0","kubernetes.container_name":"app","kubernetes.pod_labels.app":"crm-api","stream":"stderr"}`+"\n",
				item.ts.Format(time.RFC3339Nano), item.msg)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendVLogCluster),
		Backends:     config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset()), nil)

	// 1. Multi-batch TXT asc export of all 3050 rows (2 batches, no truncation)
	plan, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
		Cluster: "prod", Query: "ns:app-crm status:error",
		Start: baseTS.Add(-time.Minute), End: baseTS.Add(time.Minute),
		Format: "txt", Order: "asc", Limit: 5000,
	})
	if err != nil {
		t.Fatalf("PrepareLogExport failed: %v", err)
	}
	var txtBuf bytes.Buffer
	res, err := svc.StreamExport(context.Background(), plan, &txtBuf)
	if err != nil {
		t.Fatalf("StreamExport txt failed: %v", err)
	}
	if res.Exported != totalRows || res.Truncated || batchCalls.Load() < 2 {
		t.Fatalf("unexpected multi-batch export result: %+v calls=%d", res, batchCalls.Load())
	}
	lines := strings.Split(strings.TrimSuffix(txtBuf.String(), "\n"), "\n")
	if len(lines) != totalRows {
		t.Fatalf("exported line count=%d, want %d", len(lines), totalRows)
	}
	if !strings.HasPrefix(lines[0], "[2026-12-07 09:00:00.000] [ERROR] [app-crm/crm-api/crm-0] ERROR line-0000") {
		t.Fatalf("unexpected first txt line: %q", lines[0])
	}
	if !strings.Contains(lines[totalRows-1], fmt.Sprintf("line-%04d", totalRows-1)) {
		t.Fatalf("unexpected last txt line: %q", lines[totalRows-1])
	}

	// 2. Truncated CSV desc export with UTF-8 BOM & custom fields
	planCSV, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
		Cluster: "prod", Query: "ns:app-crm",
		Start: baseTS.Add(-time.Minute), End: baseTS.Add(time.Minute),
		Format: "csv", Order: "desc", Limit: 5, Fields: []string{"timestamp", "status", "namespace", "message"},
	})
	if err != nil {
		t.Fatalf("PrepareLogExport csv failed: %v", err)
	}
	var csvBuf bytes.Buffer
	resCSV, err := svc.StreamExport(context.Background(), planCSV, &csvBuf)
	if err != nil {
		t.Fatalf("StreamExport csv failed: %v", err)
	}
	if resCSV.Exported != 5 || !resCSV.Truncated {
		t.Fatalf("unexpected csv result: %+v", resCSV)
	}
	rawCSV := csvBuf.Bytes()
	if !bytes.HasPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("csv export missing UTF-8 BOM")
	}
	records, err := csv.NewReader(bytes.NewReader(rawCSV[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse exported csv failed: %v", err)
	}
	// header + 5 rows + 1 truncation footer row = 7
	if len(records) != 7 || records[0][0] != "timestamp" || records[0][3] != "message" {
		t.Fatalf("unexpected csv records: len=%d header=%v", len(records), records[0])
	}
	if !strings.Contains(records[1][3], fmt.Sprintf("line-%04d", totalRows-1)) {
		t.Fatalf("desc csv first row should be newest line-%04d, got %q", totalRows-1, records[1][3])
	}
	if !strings.Contains(records[6][3], "已达到条数上限") {
		t.Fatalf("missing csv truncation notice row: %v", records[6])
	}

	// 3. Truncated JSONL export with footer metadata
	planJSONL, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
		Cluster: "prod", Query: "ns:app-crm",
		Start: baseTS.Add(-time.Minute), End: baseTS.Add(time.Minute),
		Format: "jsonl", Order: "asc", Limit: 3, Fields: []string{"service", "message"},
	})
	if err != nil {
		t.Fatalf("PrepareLogExport jsonl failed: %v", err)
	}
	var jsonlBuf bytes.Buffer
	resJSONL, err := svc.StreamExport(context.Background(), planJSONL, &jsonlBuf)
	if err != nil {
		t.Fatalf("StreamExport jsonl failed: %v", err)
	}
	if resJSONL.Exported != 3 || !resJSONL.Truncated {
		t.Fatalf("unexpected jsonl result: %+v", resJSONL)
	}
	jLines := strings.Split(strings.TrimSpace(jsonlBuf.String()), "\n")
	if len(jLines) != 4 {
		t.Fatalf("expected 3 data rows + 1 footer row, got %d:\n%s", len(jLines), jsonlBuf.String())
	}
	var rowObj map[string]any
	if err := json.Unmarshal([]byte(jLines[0]), &rowObj); err != nil || rowObj["service"] != "crm-api" {
		t.Fatalf("unexpected jsonl row 0: %s (%v)", jLines[0], err)
	}
	var footer map[string]any
	if err := json.Unmarshal([]byte(jLines[3]), &footer); err != nil || footer["_kubea_truncated"] != true {
		t.Fatalf("unexpected jsonl footer: %s (%v)", jLines[3], err)
	}
}

func TestLogExport_LokiAscOrderAndCancelled(t *testing.T) {
	baseTS := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sNano, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		eNano, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		vals := [][]string{}
		for _, off := range []time.Duration{1 * time.Second, 3 * time.Second} {
			ts := baseTS.Add(off)
			if ts.UnixNano() < sNano || ts.UnixNano() > eNano {
				continue
			}
			vals = append(vals, []string{strconv.FormatInt(ts.UnixNano(), 10), fmt.Sprintf("ERROR k8s-%ds", int(off.Seconds()))})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "streams",
				"result": []any{map[string]any{
					"stream": map[string]string{"namespace": "prod", "pod": "web-0", "app": "web"},
					"values": vals,
				}},
			},
		})
	}))
	defer lokiSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendLokiStandalone),
		Backends:     config.LogBackendsConfig{LokiStandalone: config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset()), nil)

	// 1. Asc export keeps Loki rows in time order
	plan, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
		Cluster: "devtest", Query: "", Start: baseTS, End: baseTS.Add(10 * time.Second),
		Format: "log", Order: "asc", Limit: 100,
	})
	if err != nil {
		t.Fatalf("PrepareLogExport failed: %v", err)
	}
	var out bytes.Buffer
	res, err := svc.StreamExport(context.Background(), plan, &out)
	if err != nil {
		t.Fatalf("StreamExport failed: %v", err)
	}
	if res.Exported != 2 || res.Truncated {
		t.Fatalf("unexpected export result: %+v", res)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 ||
		!strings.Contains(lines[0], "k8s-1s") ||
		!strings.Contains(lines[1], "k8s-3s") {
		t.Fatalf("asc order mismatch:\n%s", out.String())
	}

	// 2. Context cancellation exits cleanly with context.Canceled
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	var cancelledBuf bytes.Buffer
	_, cErr := svc.StreamExport(cctx, plan, &cancelledBuf)
	if !errors.Is(cErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", cErr)
	}
}

func TestLogExport_CSVFormulaInjectionSanitizedOnlyInCSV(t *testing.T) {
	payloads := []string{
		`=CMD("calc")`,
		" +1",
		"-1",
		"@SUM(A1:A2)",
		"\t=1",
		"\r=1",
	}
	baseTS := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)

	vlogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i, p := range payloads {
			fmt.Fprintf(w, `{"_time":%q,"_msg":%q,"kubernetes.pod_namespace":"prod","kubernetes.pod_name":"web-0","kubernetes.pod_labels.app":"web"}`+"\n",
				baseTS.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano), p)
		}
	}))
	defer vlogSrv.Close()

	cfg := &config.LogOOMAutoDumpConfig{
		ForceBackend: string(BackendVLogCluster),
		Backends:     config.LogBackendsConfig{VLogCluster: config.LogBackendEndpointConfig{Endpoint: vlogSrv.URL, Timeout: 5}},
	}
	svc := NewLogUnifiedService(logTestResolver(cfg, fake.NewSimpleClientset()), nil)

	// CSV format must neutralize every formula-leading value (including leading whitespace/tab/CR)
	csvPlan, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
		Cluster: "prod", Start: baseTS.Add(-time.Minute), End: baseTS.Add(time.Minute),
		Format: "csv", Order: "asc", Limit: 100, Fields: []string{"message"},
	})
	if err != nil {
		t.Fatalf("PrepareLogExport csv failed: %v", err)
	}
	var csvBuf bytes.Buffer
	if _, err := svc.StreamExport(context.Background(), csvPlan, &csvBuf); err != nil {
		t.Fatalf("StreamExport csv failed: %v", err)
	}
	recs, err := csv.NewReader(bytes.NewReader(csvBuf.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse csv failed: %v", err)
	}
	if len(recs) != len(payloads)+1 {
		t.Fatalf("expected %d rows, got %d", len(payloads)+1, len(recs))
	}
	for i, p := range payloads {
		want := "'" + p
		if recs[i+1][0] != want {
			t.Fatalf("csv row %d = %q, want %q", i, recs[i+1][0], want)
		}
	}

	// TXT and JSONL must preserve original log messages untouched
	for _, fmtName := range []string{"txt", "jsonl"} {
		plan, err := svc.PrepareLogExport(context.Background(), LogExportRequest{
			Cluster: "prod", Start: baseTS.Add(-time.Minute), End: baseTS.Add(time.Minute),
			Format: fmtName, Order: "asc", Limit: 100,
		})
		if err != nil {
			t.Fatalf("PrepareLogExport %s failed: %v", fmtName, err)
		}
		var buf bytes.Buffer
		if _, err := svc.StreamExport(context.Background(), plan, &buf); err != nil {
			t.Fatalf("StreamExport %s failed: %v", fmtName, err)
		}
		out := buf.String()
		if strings.Contains(out, "'=CMD") || strings.Contains(out, "' +1") || strings.Contains(out, "'-1") || strings.Contains(out, "'@SUM") {
			t.Fatalf("%s export must NOT alter raw log payload:\n%s", fmtName, out)
		}
	}
}

func TestLogExport_LokiCapsFetchLimitAt5000AndBoundsResponseBody(t *testing.T) {
	baseTS := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var seenLimits []int
	lokiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		seenLimits = append(seenLimits, lim)
		// Emit 2501 rows sharing the exact same timestamp to advance cursorSkip across batches
		values := make([][]string, 0, 2501)
		tsNano := strconv.FormatInt(baseTS.UnixNano(), 10)
		for i := 0; i < 2501; i++ {
			values = append(values, []string{tsNano, fmt.Sprintf("burst-%04d", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "streams",
				"result": []any{
					map[string]any{
						"stream": map[string]string{"namespace": "prod", "pod": "api-0"},
						"values": values,
					},
				},
			},
		})
	}))
	defer lokiSrv.Close()

	client, err := NewLokiClient(toLokiConfig(config.LogBackendEndpointConfig{Endpoint: lokiSrv.URL, Timeout: 5}, lokiModeStandalone))
	if err != nil {
		t.Fatalf("NewLokiClient failed: %v", err)
	}
	src := newLokiExportSource(client, `{namespace="prod"}`, baseTS.Add(-time.Minute), baseTS.Add(time.Minute), true)
	for i := 0; i < 3; i++ {
		if _, _, err := src.NextBatch(context.Background(), LogExportBatchSize); err != nil {
			t.Fatalf("NextBatch %d failed: %v", i, err)
		}
	}
	for i, lim := range seenLimits {
		if lim > lokiExportMaxFetchLimit {
			t.Fatalf("Loki batch %d sent limit=%d > %d", i, lim, lokiExportMaxFetchLimit)
		}
	}

	// Verify response body exceeding maxLokiExportRespBytes is rejected cleanly
	savedMax := maxLokiExportRespBytes
	maxLokiExportRespBytes = 256
	t.Cleanup(func() { maxLokiExportRespBytes = savedMax })
	oversizeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 512)))
	}))
	defer oversizeSrv.Close()
	overClient, err := NewLokiClient(toLokiConfig(config.LogBackendEndpointConfig{Endpoint: oversizeSrv.URL, Timeout: 5}, lokiModeStandalone))
	if err != nil {
		t.Fatalf("NewLokiClient(over) failed: %v", err)
	}
	overSrc := newLokiExportSource(overClient, `{namespace="prod"}`, baseTS.Add(-time.Minute), baseTS.Add(time.Minute), true)
	if _, _, err := overSrc.NextBatch(context.Background(), 100); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected response size limit error, got %v", err)
	}
}
