package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestVLogGlobalTopN(t *testing.T) {
	const common = "app-shared"
	group := regexp.MustCompile(`stats by \(([^)]+)\)`)
	cut := regexp.MustCompile(` limit ([0-9]+)$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		m := group.FindStringSubmatch(q)
		if len(m) != 2 {
			t.Errorf("missing stats grouping: %s", q)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		field := strings.Trim(m[1], `"`)
		if strings.Contains(q, "partial") && field == "kubernetes.pod_labels.app.kubernetes.io/name" {
			http.Error(w, "stats failed", http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(q, "searched") && !strings.Contains(q, `:~"(?i)app"`) {
			t.Errorf("missing field search: %s", q)
		}
		var results []any
		switch field {
		case "kubernetes.pod_labels.app", "kubernetes.pod_labels.app.kubernetes.io/name", "kubernetes.pod_node_name", "host":
			// 两个分区各有 20 个互不相同的高频值，第 21 个值合计后应排名第一。
			for i := 1; i <= 21; i++ {
				value, hits := fmt.Sprintf("app-%s-%02d", field, i), "51"
				if i == 21 {
					value, hits = common, "50"
				}
				results = append(results, map[string]any{"metric": map[string]string{field: value}, "value": []any{1700000000, hits}})
			}
			if m := cut.FindStringSubmatch(q); m != nil {
				n, _ := strconv.Atoi(m[1])
				results = results[:min(n, len(results))]
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": results}})
	}))
	defer srv.Close()
	vc, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC()
	start := end.Add(-time.Hour)
	for _, key := range []string{"service", "host"} {
		t.Run(key, func(t *testing.T) {
			hits, err := vlogFieldValuesForName(t.Context(), vc, "searched", nil, true, true, key, "app", start, end, 10)
			if err != nil || len(hits) != 10 || hits[0] != (FieldValueHit{Value: common, Hits: 100}) {
				t.Fatalf("expected shared=100 first in global Top-10, got %v err=%v", hits, err)
			}
		})
	}
	dims, err := fetchVLogDimMap(t.Context(), vc, "*", true, false, nil, start, end, 5, vlogFacetDimSpecs)
	if err != nil || len(dims["service"]) != 5 || dims["service"][0].Hits != 100 {
		t.Fatalf("K8s-only facet result: %v, err=%v", dims, err)
	}
	if _, err := vlogFieldValuesForName(t.Context(), vc, "partial", nil, true, true, "service", "", start, end, 10); err == nil {
		t.Fatal("a missing partition must not yield an apparently exact ranking")
	}
}

func TestVLogGlobalTopNRejectsMissingPrecounts(t *testing.T) {
	for _, missing := range []string{`service_type:="middleware-binary"`, "OutOfMemoryError"} {
		t.Run(missing, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.FormValue("query")
				switch {
				case strings.HasSuffix(r.URL.Path, "/field_names"):
					fmt.Fprint(w, `{"values":[]}`)
				case strings.Contains(q, "stats by"):
					fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
				case strings.Contains(q, missing):
					http.Error(w, "count failed", http.StatusServiceUnavailable)
				default:
					fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"10"]}]}}`)
				}
			}))
			defer srv.Close()
			vc, err := NewVLogClient(config.LogBackendEndpointConfig{Endpoint: srv.URL, Timeout: 5})
			if err != nil {
				t.Fatal(err)
			}
			end := time.Now().UTC()
			start := end.Add(-time.Hour)
			parsed, err := ParseUnifiedLogDSL("", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if facets, err := facetsVLog(t.Context(), vc, parsed, start, end, 10); err == nil || facets != nil {
				t.Error("facets reported exact data despite missing counts")
			}
			fields := []string{"status"}
			if strings.Contains(missing, "middleware") {
				fields = append(fields, "source")
			}
			for _, field := range fields {
				if hits, err := vlogFieldValuesForName(t.Context(), vc, "*", parsed, true, true, field, "", start, end, 10); err == nil || hits != nil {
					t.Errorf("%s reported hits despite missing counts", field)
				}
			}
		})
	}
}
