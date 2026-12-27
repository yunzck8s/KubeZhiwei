package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestMonitorSLASettingsControllerContract(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("validation failure returns 400", func(t *testing.T) {
		mgr := service.NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
		mgr.SetRuntimeClient(fake.NewSimpleClientset())
		ctrl := &nginxMonitor{slaSettings: mgr}

		bad := service.DefaultMonitorSLASettings(nil)
		bad.EvalWindowMinutes = 0
		body, _ := json.Marshal(bad)

		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")

		ctrl.UpdateMonitorSLASettings(ctx)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on invalid settings, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("ConfigMap persistence failure returns 500 without false save", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		client.PrependReactor("create", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "kubea-runtime-state", errors.New("forbidden"))
		})
		mgr := service.NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
		mgr.SetRuntimeClient(client)
		ctrl := &nginxMonitor{slaSettings: mgr}

		next := service.DefaultMonitorSLASettings(nil)
		next.AlertEnabled = true
		body, _ := json.Marshal(next)

		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")

		ctrl.UpdateMonitorSLASettings(ctx)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 on ConfigMap write failure, got %d: %s", rec.Code, rec.Body.String())
		}
		if mgr.GetLocal().AlertEnabled {
			t.Fatal("failed save must not mutate in-memory AlertEnabled")
		}
	})

	t.Run("cluster saved with degraded local cache returns 200 and persistence_warning", func(t *testing.T) {
		dir := t.TempDir()
		blocker := filepath.Join(dir, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		mgr := service.NewSLASettingsManager(nil, filepath.Join(blocker, "settings.json"))
		mgr.SetRuntimeClient(fake.NewSimpleClientset())
		ctrl := &nginxMonitor{slaSettings: mgr}

		next := service.DefaultMonitorSLASettings(nil)
		next.AlertEnabled = true
		body, _ := json.Marshal(next)

		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")

		ctrl.UpdateMonitorSLASettings(ctx)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on degraded cache after cluster save, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Msg  string                     `json:"msg"`
			Data service.MonitorSLASettings `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.PersistenceWarning == "" || resp.Msg != resp.Data.PersistenceWarning || !strings.Contains(resp.Msg, "本地缓存") {
			t.Fatalf("expected warning in msg and data.persistence_warning, got %+v", resp)
		}
	})

	t.Run("successful update bumps sla query cache domain version", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
		prevRT := service.GetHARuntime()
		service.SetHARuntime(&service.HARuntime{Redis: rs, PodName: "ctrl-test"})
		service.ClearQueryCacheDomainVersionLocal("*")
		t.Cleanup(func() {
			service.SetHARuntime(prevRT)
			service.ClearQueryCacheDomainVersionLocal("*")
			_ = rs.Close()
		})

		before := service.QueryCacheDomainVersion(context.Background(), "sla")
		mgr := service.NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
		mgr.SetRuntimeClient(fake.NewSimpleClientset())
		ctrl := &nginxMonitor{slaSettings: mgr}

		next := service.DefaultMonitorSLASettings(nil)
		next.AlertEnabled = true
		body, _ := json.Marshal(next)

		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")

		ctrl.UpdateMonitorSLASettings(ctx)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		after := service.QueryCacheDomainVersion(context.Background(), "sla")
		if before != "0" || after != "1" {
			t.Fatalf("expected sla query cache version bump 0 -> 1, got %q -> %q", before, after)
		}
	})

	t.Run("ignored_paths saves non-nil slice and rejects bare wildcard *", func(t *testing.T) {
		mgr := service.NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
		mgr.SetRuntimeClient(fake.NewSimpleClientset())
		ctrl := &nginxMonitor{slaSettings: mgr}

		bad := service.DefaultMonitorSLASettings(nil)
		bad.IgnoredPaths = []string{"*"}
		badBody, _ := json.Marshal(bad)
		recBad := httptest.NewRecorder()
		ctxBad, _ := gin.CreateTestContext(recBad)
		ctxBad.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(badBody))
		ctxBad.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctxBad)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on bare wildcard *, got %d: %s", recBad.Code, recBad.Body.String())
		}

		next := service.DefaultMonitorSLASettings(nil)
		next.IgnoredPaths = []string{" /ossProxy/* ", "/ossproxy/*"}
		body, _ := json.Marshal(next)
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctx)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on valid ignored_paths, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"ignored_paths":["/ossProxy/*"]`) {
			t.Fatalf("expected deduplicated non-nil ignored_paths in response, got: %s", rec.Body.String())
		}

		// Empty ignored_paths serializes as [] rather than null
		empty := service.DefaultMonitorSLASettings(nil)
		empty.IgnoredPaths = nil
		empty.LatencyExemptPaths = nil
		emptyBody, _ := json.Marshal(empty)
		recEmpty := httptest.NewRecorder()
		ctxEmpty, _ := gin.CreateTestContext(recEmpty)
		ctxEmpty.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(emptyBody))
		ctxEmpty.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctxEmpty)
		if recEmpty.Code != http.StatusOK || !strings.Contains(recEmpty.Body.String(), `"ignored_paths":[]`) || !strings.Contains(recEmpty.Body.String(), `"latency_exempt_paths":[]`) {
			t.Fatalf("expected empty ignored_paths and latency_exempt_paths serialized as [], got %d: %s", recEmpty.Code, recEmpty.Body.String())
		}
	})

	t.Run("v2 bounds validation rejects invalid thresholds and allows floor=0", func(t *testing.T) {
		mgr := service.NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
		mgr.SetRuntimeClient(fake.NewSimpleClientset())
		ctrl := &nginxMonitor{slaSettings: mgr}

		bad := service.DefaultMonitorSLASettings(nil)
		bad.Error5xxRateP2 = 0.08
		bad.Error5xxRateP1 = 0.05
		badBody, _ := json.Marshal(bad)
		recBad := httptest.NewRecorder()
		ctxBad, _ := gin.CreateTestContext(recBad)
		ctxBad.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(badBody))
		ctxBad.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctxBad)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 when Error5xxRateP1 < Error5xxRateP2, got %d: %s", recBad.Code, recBad.Body.String())
		}

		badWild := service.DefaultMonitorSLASettings(nil)
		badWild.LatencyExemptPaths = []string{"*"}
		wildBody, _ := json.Marshal(badWild)
		recWild := httptest.NewRecorder()
		ctxWild, _ := gin.CreateTestContext(recWild)
		ctxWild.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(wildBody))
		ctxWild.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctxWild)
		if recWild.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on bare * in latency_exempt_paths, got %d: %s", recWild.Code, recWild.Body.String())
		}

		good := service.DefaultMonitorSLASettings(nil)
		good.LatencyP1FloorMs = 0
		goodBody, _ := json.Marshal(good)
		recGood := httptest.NewRecorder()
		ctxGood, _ := gin.CreateTestContext(recGood)
		ctxGood.Request = httptest.NewRequest(http.MethodPut, "/api/k8s/monitor/sla-settings", bytes.NewReader(goodBody))
		ctxGood.Request.Header.Set("Content-Type", "application/json")
		ctrl.UpdateMonitorSLASettings(ctxGood)
		if recGood.Code != http.StatusOK {
			t.Fatalf("expected 200 when LatencyP1FloorMs=0 (disables floor escalation), got %d: %s", recGood.Code, recGood.Body.String())
		}
	})
}
