package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

type ctrlAuditSummaryStub struct {
	summaryCalls atomic.Int32
}

func (s *ctrlAuditSummaryStub) AppendPlatformLog(_ context.Context, _ store.AuditPlatformLog) error {
	return nil
}
func (s *ctrlAuditSummaryStub) AppendPlatformLogsBatch(_ context.Context, entries []store.AuditPlatformLog) (int, error) {
	return len(entries), nil
}
func (s *ctrlAuditSummaryStub) ListPlatformLogs(_ context.Context, _ store.AuditPlatformFilter) ([]store.AuditPlatformLog, int, error) {
	return nil, 0, nil
}
func (s *ctrlAuditSummaryStub) PrunePlatformLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (s *ctrlAuditSummaryStub) AppendHostLog(_ context.Context, _ store.AuditHostLog) error {
	return nil
}
func (s *ctrlAuditSummaryStub) AppendHostLogsBatch(_ context.Context, entries []store.AuditHostLog) (int, error) {
	return len(entries), nil
}
func (s *ctrlAuditSummaryStub) ListHostLogs(_ context.Context, _ store.AuditHostFilter) ([]store.AuditHostLog, int, error) {
	return nil, 0, nil
}
func (s *ctrlAuditSummaryStub) CountHostLogsSummary(_ context.Context, _ time.Time) (int, int, error) {
	s.summaryCalls.Add(1)
	return 18, 4, nil
}
func (s *ctrlAuditSummaryStub) PruneHostLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (s *ctrlAuditSummaryStub) AppendAgentLog(_ context.Context, _ store.AuditAgentLog) error {
	return nil
}
func (s *ctrlAuditSummaryStub) AppendAgentLogsBatch(_ context.Context, entries []store.AuditAgentLog) (int, error) {
	return len(entries), nil
}
func (s *ctrlAuditSummaryStub) ListAgentLogs(_ context.Context, _ store.AuditAgentFilter) ([]store.AuditAgentLog, int, error) {
	return nil, 0, nil
}
func (s *ctrlAuditSummaryStub) PruneAgentLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func TestHostController_ListHostsUsesCachedSummaryCounts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedHosts := service.Hosts
	savedAudit := service.HostAudit
	savedRT := service.GetHARuntime()
	savedWH := config.GetWebhookConfig()
	t.Cleanup(func() {
		service.Hosts = savedHosts
		service.HostAudit = savedAudit
		service.SetHARuntime(savedRT)
		config.SetWebhookConfig(savedWH)
	})

	hs, err := service.NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.Hosts = hs
	service.HostAudit = service.NewHostAuditLog("")

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	auditStub := &ctrlAuditSummaryStub{}
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Audit: auditStub})
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})

	if err := iamRepo.CreateRole(context.Background(), &store.Role{
		ID: "role-host-read", Code: "host_read", Name: "HostRead",
		ScopeLevel: store.ScopePlatform, Permissions: []string{"host.read"},
	}); err != nil {
		t.Fatal(err)
	}
	u := &store.UserRecord{
		UserSummary:  store.UserSummary{Username: "host-viewer", DisplayName: "Host Viewer", Status: store.UserStatusActive, TokenVersion: 1},
		PasswordHash: "hash",
	}
	if err := iamRepo.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if err := iamRepo.ReplaceUserBindings(context.Background(), u.ID, []store.UserRoleBinding{{RoleID: "role-host-read", ScopeType: store.ScopePlatform}}); err != nil {
		t.Fatal(err)
	}
	u, _ = iamRepo.GetUserByID(context.Background(), u.ID)
	tok, _, err := service.CreateSessionForUser(context.Background(), u, "127.0.0.1", "ctrl-test")
	if err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/k8s/hosts", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ListHosts[%d] status=%d body=%s", i, rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				AuditTotal    int `json:"audit_total"`
				HighRiskCount int `json:"high_risk_count"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.AuditTotal != 18 || resp.Data.HighRiskCount != 4 {
			t.Fatalf("ListHosts[%d] counts = (%d, %d), want (18, 4)", i, resp.Data.AuditTotal, resp.Data.HighRiskCount)
		}
	}
	if auditStub.summaryCalls.Load() != 1 {
		t.Fatalf("expected 1 CountHostLogsSummary query across 2 ListHosts calls, got %d", auditStub.summaryCalls.Load())
	}
}
