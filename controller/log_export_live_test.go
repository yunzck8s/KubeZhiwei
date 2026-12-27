package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func TestLiveExportRestoresQueryAndChecksCurrentGrants(t *testing.T) {
	t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", "false")
	keyword := strings.Repeat("告警", 140) + "timeout"
	now := time.Now().UTC().Truncate(time.Second)
	setupTestLogExplorer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.FormValue("query"), keyword) {
			t.Errorf("lost the original query: %s", r.FormValue("query"))
		}
		fmt.Fprintf(w, `{"_time":%q,"_msg":"boom Authorization: Bearer sentinel-live","kubernetes.pod_namespace":"prod","kubernetes.pod_name":"web","stream":"stderr"}`+"\n", now.Add(-time.Second).Format(time.RFC3339Nano))
	})
	mr := miniredis.RunT(t)
	rs := store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), time.Second)
	prev := service.GetHARuntime()
	service.SetHARuntime(&service.HARuntime{HAEnabled: true, Redis: rs})
	t.Cleanup(func() { service.SetHARuntime(prev); _ = rs.Close() })
	const ref = "art_livetest"
	seed := func(redact bool) {
		req := service.LogExportRequest{Cluster: "prod", Query: "ns:prod (" + keyword + ")", Redact: redact,
			Start: now.Add(-time.Hour), End: now, Format: "jsonl", Filename: "snapshot.jsonl", Order: "desc", Limit: 10}
		data, err := json.Marshal(map[string]any{"Owner": "alice", "Request": req})
		if err != nil {
			t.Fatal(err)
		}
		if err := mr.Set(store.RedisKeyAgentLogExport(ref), string(data)); err != nil {
			t.Fatal(err)
		}
	}
	allowed := "prod"
	r := gin.New()
	r.GET("/api/k8s/logs/export", func(c *gin.Context) {
		p := &store.Principal{User: store.UserSummary{ID: "alice", Username: "alice"}, ClusterGrants: map[string]*store.ClusterGrant{
			"prod": {NamespacePermissions: map[string][]string{allowed: {"log.read"}}},
		}}
		p.Normalize()
		middle.SetPrincipal(c, p)
		LogExplorer.ExportLogs(c)
	})
	path := "/api/k8s/logs/export?cluster=prod&format=csv&redact=false&filename=override&q=" + url.QueryEscape(service.LiveLogExportQueryPrefix+ref)
	for _, tc := range []struct{ requested, forced bool }{{false, false}, {true, false}, {false, true}} {
		seed(tc.requested)
		t.Setenv("KUBEA_FORCE_LOG_EXPORT_REDACTION", fmt.Sprint(tc.forced))
		rec := doExplorerReq(r, http.MethodGet, path, "", nil)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "snapshot.jsonl") ||
			!json.Valid(rec.Body.Bytes()) || !strings.Contains(body, "boom") || strings.Contains(body, "sentinel-live") == (tc.requested || tc.forced) {
			t.Fatalf("requested=%v forced=%v status=%d headers=%v body=%s", tc.requested, tc.forced, rec.Code, rec.Header(), body)
		}
	}
	allowed = "another"
	if got := doExplorerReq(r, http.MethodGet, path, "", nil); got.Code != 403 {
		t.Fatalf("revoked log.read status=%d body=%s", got.Code, got.Body.String())
	}
	mr.Del(store.RedisKeyAgentLogExport(ref))
	if got := doExplorerReq(r, http.MethodGet, path, "", nil); got.Code != 410 {
		t.Fatalf("expired reference status=%d body=%s", got.Code, got.Body.String())
	}
}
