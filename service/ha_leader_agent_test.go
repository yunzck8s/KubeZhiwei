package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/alertmanager/template"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func setupHALeaderTestRuntime(t *testing.T, podName string) (*HARuntime, *miniredis.Miniredis, *testMemAgentRepo, *testMemKVRepo, *testMemOOMRepo, *testMemAuditRepo) {
	t.Helper()
	orig := GetHARuntime()
	mr := miniredis.RunT(t)
	rdbClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdbClient, 2*time.Second)
	cipher, err := store.NewSecretCipher("ha-leader-agent-unit-test-secret-key")
	if err != nil {
		t.Fatalf("NewSecretCipher failed: %v", err)
	}
	agentRepo := newTestMemAgentRepo()
	kvRepo := &testMemKVRepo{items: make(map[string]store.KVConfigEntry)}
	oomRepo := &testMemOOMRepo{records: make(map[string]*store.OOMDumpRecord)}
	auditRepo := &testMemAuditRepo{}

	rt := &HARuntime{
		Redis:        rs,
		Cipher:       cipher,
		Agent:        agentRepo,
		KV:           kvRepo,
		OOM:          oomRepo,
		Audit:        auditRepo,
		PodName:      podName,
		PodNamespace: "kubea",
		HAEnabled:    true,
	}
	SetHARuntime(rt)
	t.Cleanup(func() {
		SetHARuntime(orig)
		_ = rdbClient.Close()
	})
	return rt, mr, agentRepo, kvRepo, oomRepo, auditRepo
}

type testMemKVRepo struct {
	mu    sync.Mutex
	items map[string]store.KVConfigEntry
}

func (r *testMemKVRepo) Get(_ context.Context, key string) (*store.KVConfigEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.items[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := e
	return &cp, nil
}

func (r *testMemKVRepo) Set(_ context.Context, key, value, updatedBy string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.items[key]
	nextVer := cur.Version + 1
	r.items[key] = store.KVConfigEntry{Key: key, Value: value, Version: nextVer, UpdatedBy: updatedBy, UpdatedAt: time.Now().UTC()}
	return nextVer, nil
}

func (r *testMemKVRepo) SetIfAbsent(_ context.Context, key, value, updatedBy string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.items[key]; ok {
		return false, nil
	}
	r.items[key] = store.KVConfigEntry{Key: key, Value: value, Version: 1, UpdatedBy: updatedBy, UpdatedAt: time.Now().UTC()}
	return true, nil
}

func (r *testMemKVRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, key)
	return nil
}

func (r *testMemKVRepo) ListKeys(_ context.Context, prefix string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for k := range r.items {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

type testMemOOMRepo struct {
	mu      sync.Mutex
	records map[string]*store.OOMDumpRecord
	windows map[string]*store.OOMDumpWindow
	listErr error
}

func (r *testMemOOMRepo) CreateRecord(_ context.Context, rec *store.OOMDumpRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *rec
	r.records[rec.ID] = &cp
	return nil
}

func (r *testMemOOMRepo) UpdateRecord(_ context.Context, rec *store.OOMDumpRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *rec
	r.records[rec.ID] = &cp
	return nil
}

func (r *testMemOOMRepo) UpdateRecordHeartbeat(_ context.Context, id, ownerPod string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.records[id]; ok {
		rec.OwnerPod = ownerPod
		hb := at
		rec.HeartbeatAt = &hb
	}
	return nil
}

func (r *testMemOOMRepo) GetRecord(_ context.Context, id string) (*store.OOMDumpRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *rec
	return &cp, nil
}
func (r *testMemOOMRepo) GetRecordByObjectName(_ context.Context, objectName string) (*store.OOMDumpRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.ObjectName == objectName {
			cp := *rec
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *testMemOOMRepo) ListRecords(_ context.Context, filter store.OOMDumpRecordFilter) ([]store.OOMDumpRecord, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listErr != nil {
		return nil, 0, r.listErr
	}
	var out []store.OOMDumpRecord
	for _, rec := range r.records {
		if filter.Status != "" && rec.Status != filter.Status {
			continue
		}
		out = append(out, *rec)
	}
	return out, len(out), nil
}

func (r *testMemOOMRepo) DeleteRecord(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.records, id)
	return nil
}

func (r *testMemOOMRepo) ReclaimStaleRecords(_ context.Context, _ time.Time, _ string) (int64, error) {
	return 0, nil
}

func (r *testMemOOMRepo) GetWindow(_ context.Context, k string) (*store.OOMDumpWindow, error) {
	return nil, store.ErrNotFound
}
func (r *testMemOOMRepo) ListWindows(_ context.Context) ([]store.OOMDumpWindow, error) {
	return nil, nil
}
func (r *testMemOOMRepo) UpsertWindow(_ context.Context, _ *store.OOMDumpWindow) error { return nil }
func (r *testMemOOMRepo) MarkWindowFailed(_ context.Context, _ string, _ time.Time) (bool, error) {
	return false, nil
}
func (r *testMemOOMRepo) DeleteExpiredWindows(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

type testMemAuditRepo struct {
	mu    sync.Mutex
	agent []store.AuditAgentLog
}

func (r *testMemAuditRepo) AppendPlatformLog(_ context.Context, _ store.AuditPlatformLog) error {
	return nil
}
func (r *testMemAuditRepo) AppendPlatformLogsBatch(_ context.Context, entries []store.AuditPlatformLog) (int, error) {
	return len(entries), nil
}
func (r *testMemAuditRepo) ListPlatformLogs(_ context.Context, _ store.AuditPlatformFilter) ([]store.AuditPlatformLog, int, error) {
	return nil, 0, nil
}
func (r *testMemAuditRepo) PrunePlatformLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (r *testMemAuditRepo) AppendHostLog(_ context.Context, _ store.AuditHostLog) error { return nil }
func (r *testMemAuditRepo) AppendHostLogsBatch(_ context.Context, entries []store.AuditHostLog) (int, error) {
	return len(entries), nil
}
func (r *testMemAuditRepo) ListHostLogs(_ context.Context, _ store.AuditHostFilter) ([]store.AuditHostLog, int, error) {
	return nil, 0, nil
}
func (r *testMemAuditRepo) CountHostLogsSummary(_ context.Context, _ time.Time) (int, int, error) {
	return 0, 0, nil
}
func (r *testMemAuditRepo) PruneHostLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (r *testMemAuditRepo) AppendAgentLog(_ context.Context, entry store.AuditAgentLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry.ID = int64(len(r.agent) + 1)
	r.agent = append(r.agent, entry)
	return nil
}
func (r *testMemAuditRepo) AppendAgentLogsBatch(_ context.Context, entries []store.AuditAgentLog) (int, error) {
	for _, entry := range entries {
		_ = r.AppendAgentLog(context.Background(), entry)
	}
	return len(entries), nil
}
func (r *testMemAuditRepo) PruneAgentLogsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (r *testMemAuditRepo) ListAgentLogs(_ context.Context, f store.AuditAgentFilter) ([]store.AuditAgentLog, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var filtered []store.AuditAgentLog
	for i := len(r.agent) - 1; i >= 0; i-- {
		e := r.agent[i]
		if f.SessionID != "" && e.SessionID != f.SessionID {
			continue
		}
		if f.Actor != "" && e.Actor != f.Actor {
			continue
		}
		if f.ToolName != "" && e.ToolName != f.ToolName {
			continue
		}
		if f.Decision != "" && e.Decision != f.Decision {
			continue
		}
		filtered = append(filtered, e)
	}
	return filtered, len(filtered), nil
}

type testMemAgentRepo struct {
	mu           sync.Mutex
	providers    map[string]store.AgentProviderRecord
	sessions     map[string]store.AgentSessionRecord
	reports      map[string]store.AgentAlertReportRecord
	remedExecs   []store.AgentRemediationExecRecord
	schedules    map[string]store.AgentScheduleRecord
	scheduleRuns map[string]store.AgentScheduleRunRecord
}

func newTestMemAgentRepo() *testMemAgentRepo {
	return &testMemAgentRepo{
		providers:    make(map[string]store.AgentProviderRecord),
		sessions:     make(map[string]store.AgentSessionRecord),
		reports:      make(map[string]store.AgentAlertReportRecord),
		schedules:    make(map[string]store.AgentScheduleRecord),
		scheduleRuns: make(map[string]store.AgentScheduleRunRecord),
	}
}

func (r *testMemAgentRepo) ListProviders(_ context.Context) ([]store.AgentProviderRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.AgentProviderRecord, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p)
	}
	return out, nil
}
func (r *testMemAgentRepo) GetProvider(_ context.Context, id string) (*store.AgentProviderRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.providers[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := p
	return &cp, nil
}
func (r *testMemAgentRepo) UpsertProvider(_ context.Context, p *store.AgentProviderRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *p
	r.providers[p.ID] = cp
	return nil
}
func (r *testMemAgentRepo) DeleteProvider(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.providers, id)
	return nil
}
func (r *testMemAgentRepo) ListSessions(_ context.Context, ownerUserID string) ([]store.AgentSessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.AgentSessionRecord
	for _, s := range r.sessions {
		if ownerUserID != "" && s.OwnerUserID != ownerUserID {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}
func (r *testMemAgentRepo) GetSession(_ context.Context, id string) (*store.AgentSessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := s
	return &cp, nil
}
func (r *testMemAgentRepo) UpsertSession(_ context.Context, s *store.AgentSessionRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.ID] = *s
	return nil
}
func (r *testMemAgentRepo) UpdateSessionOwnerIfEmpty(_ context.Context, id, ownerUserID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return store.ErrNotFound
	}
	if strings.TrimSpace(s.OwnerUserID) == "" && strings.TrimSpace(ownerUserID) != "" {
		s.OwnerUserID = strings.TrimSpace(ownerUserID)
		r.sessions[id] = s
	}
	return nil
}
func (r *testMemAgentRepo) TouchSessionAfterTurn(_ context.Context, id, sdkID, provID, provName, modelID, effort string, inTok, outTok int64, cost float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return store.ErrNotFound
	}
	s.SdkSessionID = sdkID
	s.TotalInputTokens += inTok
	s.TotalOutputTokens += outTok
	s.TotalCostUSD += cost
	r.sessions[id] = s
	return nil
}
func (r *testMemAgentRepo) UpdateSessionTitle(_ context.Context, id, title, source string, _ bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return store.ErrNotFound
	}
	s.Title = title
	s.TitleSource = source
	r.sessions[id] = s
	return nil
}
func (r *testMemAgentRepo) DeleteSession(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.sessions, id)
	return nil
}
func testMemSessionUpdatedAt(s store.AgentSessionRecord) time.Time {
	if !s.UpdatedAtTime.IsZero() {
		return s.UpdatedAtTime.UTC()
	}
	if t, err := parseFlexibleTime(s.UpdatedAt); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func (r *testMemAgentRepo) ListSessionsPage(_ context.Context, filter store.SessionListFilter) ([]store.AgentSessionRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 500 {
		limit = 500
	}
	if !hasAllowedSessionScopeBranch(filter) {
		return []store.AgentSessionRecord{}, false, nil
	}
	beforeID := strings.TrimSpace(filter.BeforeID)
	out := make([]store.AgentSessionRecord, 0, len(r.sessions))
	for _, s := range r.sessions {
		if !sessionMatchesListFilter(s.Kind, s.OwnerUserID, s.SourceCluster, filter) {
			continue
		}
		if filter.Before != nil && !filter.Before.IsZero() {
			t := testMemSessionUpdatedAt(s)
			b := filter.Before.UTC()
			if beforeID != "" {
				if !(t.Before(b) || (t.Equal(b) && s.ID > beforeID)) {
					continue
				}
			} else if !t.Before(b) {
				continue
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := testMemSessionUpdatedAt(out[i]), testMemSessionUpdatedAt(out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].ID < out[j].ID
	})
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	return out, hasMore, nil
}
func (r *testMemAgentRepo) ListPendingTitleSessions(_ context.Context, limit int) ([]store.AgentSessionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit <= 0 {
		limit = 200
	}
	out := make([]store.AgentSessionRecord, 0)
	for _, s := range r.sessions {
		if s.Kind == "" && s.Title != "" && s.TitleSource == "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
func (r *testMemAgentRepo) DeleteExpiredSystemSessions(_ context.Context, cutoff time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for id, s := range r.sessions {
		if s.Kind != AgentSessionKindInvestigate && s.Kind != AgentSessionKindSchedule {
			continue
		}
		if t, err := parseFlexibleTime(s.UpdatedAt); err == nil && t.Before(cutoff) {
			delete(r.sessions, id)
			n++
		}
	}
	return n, nil
}
func (r *testMemAgentRepo) ListReports(_ context.Context, _, _ string, _ int) ([]store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.AgentAlertReportRecord, 0, len(r.reports))
	for _, rep := range r.reports {
		out = append(out, rep)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}
func (r *testMemAgentRepo) ListReportSummaries(_ context.Context, filter store.ReportSummaryFilter) ([]store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	allowedSet := make(map[string]struct{}, len(filter.AllowedClusters))
	if filter.RestrictClusters {
		for _, ac := range filter.AllowedClusters {
			if t := strings.TrimSpace(ac); t != "" {
				allowedSet[t] = struct{}{}
			}
		}
		if len(allowedSet) == 0 && !filter.IncludeEmptyCluster {
			return []store.AgentAlertReportRecord{}, nil
		}
	}
	out := make([]store.AgentAlertReportRecord, 0, len(r.reports))
	for _, rep := range r.reports {
		if filter.Status != "" && rep.Status != filter.Status {
			continue
		}
		if c := strings.TrimSpace(filter.Cluster); c != "" {
			if rep.Cluster != c && !(filter.IncludeEmptyCluster && rep.Cluster == "") {
				continue
			}
		} else if filter.RestrictClusters {
			if strings.TrimSpace(rep.Cluster) == "" {
				if !filter.IncludeEmptyCluster {
					continue
				}
			} else if _, ok := allowedSet[rep.Cluster]; !ok {
				continue
			}
		}
		if ns := strings.TrimSpace(filter.Namespace); ns != "" && rep.Namespace != ns {
			continue
		}
		if filter.OnlyExecutingRemediation && !strings.Contains(string(rep.RemediationActions), `"executing"`) {
			continue
		}
		cp := rep
		cp.ReportMD = ""
		cp.FollowUpCount = len(rep.FollowUps)
		cp.FollowUps = []store.AgentFollowUp{}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}
func (r *testMemAgentRepo) GetReport(_ context.Context, id string) (*store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.reports[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rep
	return &cp, nil
}
func (r *testMemAgentRepo) GetReportByKey(_ context.Context, fp, startsAt string) (*store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rep := range r.reports {
		if rep.Fingerprint == fp && rep.StartsAt == startsAt {
			cp := rep
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *testMemAgentRepo) GetLatestReportByAlertName(_ context.Context, alertname string) (*store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var best *store.AgentAlertReportRecord
	for _, rep := range r.reports {
		if rep.AlertName != alertname {
			continue
		}
		if best == nil || rep.CreatedAt.After(best.CreatedAt) {
			cp := rep
			best = &cp
		}
	}
	if best == nil {
		return nil, store.ErrNotFound
	}
	return best, nil
}
func (r *testMemAgentRepo) GetReportBySessionID(_ context.Context, sessionID string) (*store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var best *store.AgentAlertReportRecord
	for _, rep := range r.reports {
		if rep.SessionID != sessionID {
			continue
		}
		if best == nil || rep.CreatedAt.After(best.CreatedAt) {
			cp := rep
			best = &cp
		}
	}
	if best == nil {
		return nil, store.ErrNotFound
	}
	return best, nil
}
func (r *testMemAgentRepo) IncrementReportOccurrence(_ context.Context, id, lastOccurAt string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.reports[id]
	if !ok {
		return store.ErrNotFound
	}
	rep.Occurrences++
	rep.LastOccurAt = lastOccurAt
	r.reports[id] = rep
	return nil
}
func (r *testMemAgentRepo) UpsertReport(_ context.Context, rep *store.AgentAlertReportRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports[rep.ID] = *rep
	return nil
}
func (r *testMemAgentRepo) UpdateReportTx(_ context.Context, reportID string, fn func(*store.AgentAlertReportRecord) error) (*store.AgentAlertReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.reports[reportID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rep
	if err := fn(&cp); err != nil {
		return nil, err
	}
	r.reports[reportID] = cp
	ret := cp
	return &ret, nil
}
func (r *testMemAgentRepo) UpdateReportHeartbeat(_ context.Context, id, ownerPod string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.reports[id]
	if ok {
		rep.OwnerPod = ownerPod
		hb := at
		rep.HeartbeatAt = &hb
		r.reports[id] = rep
	}
	return nil
}
func (r *testMemAgentRepo) ReclaimStaleRunningReports(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	now := time.Now().UTC()
	for id, rep := range r.reports {
		if rep.Status == AlertReportRunning && (rep.HeartbeatAt == nil || rep.HeartbeatAt.Before(staleBefore)) {
			rep.Status = AlertReportFailed
			rep.Error = errMsg
			rep.FinishedAt = &now
			r.reports[id] = rep
			n++
		}
	}
	return n, nil
}
func (r *testMemAgentRepo) DeleteReport(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.reports, id)
	return nil
}
func (r *testMemAgentRepo) DeleteReports(_ context.Context, ids []string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		delete(r.reports, id)
	}
	return int64(len(ids)), nil
}
func (r *testMemAgentRepo) DeleteReportsByStatusSQL(_ context.Context, status string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == AlertReportRunning {
		return 0, nil
	}
	var n int64
	for id, rep := range r.reports {
		if rep.Status == AlertReportRunning || strings.Contains(string(rep.RemediationActions), `"executing"`) {
			continue
		}
		if status != "" && rep.Status != status {
			continue
		}
		delete(r.reports, id)
		n++
	}
	return n, nil
}
func (r *testMemAgentRepo) SweepExpiredReportsSQL(_ context.Context, cutoff time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for id, rep := range r.reports {
		if rep.Status == AlertReportRunning || strings.Contains(string(rep.RemediationActions), `"executing"`) {
			continue
		}
		if rep.FinishedAt != nil && rep.FinishedAt.Before(cutoff) {
			delete(r.reports, id)
			n++
		}
	}
	return n, nil
}
func (r *testMemAgentRepo) RecordRemediationExec(_ context.Context, entry store.AgentRemediationExecRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.remedExecs = append(r.remedExecs, entry)
	return nil
}
func (r *testMemAgentRepo) TryReserveRemediationQuota(_ context.Context, ownerKey, cluster, namespace string, maxPerHour int, cooldown time.Duration, now time.Time) (int64, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if maxPerHour > 0 {
		cutoff := now.Add(-time.Hour)
		cnt := 0
		for _, e := range r.remedExecs {
			if !e.ExecutedAt.Before(cutoff) {
				cnt++
			}
		}
		if cnt >= maxPerHour {
			return 0, "hourly_limit", nil
		}
	}
	if cooldown > 0 {
		cutoff := now.Add(-cooldown)
		for _, e := range r.remedExecs {
			if e.OwnerKey == ownerKey && !e.ExecutedAt.Before(cutoff) {
				return 0, "workload_cooldown", nil
			}
		}
	}
	id := int64(len(r.remedExecs) + 1)
	r.remedExecs = append(r.remedExecs, store.AgentRemediationExecRecord{ID: id, OwnerKey: ownerKey, Cluster: cluster, Namespace: namespace, ExecutedAt: now})
	return id, "", nil
}
func (r *testMemAgentRepo) DeleteRemediationExecByID(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.remedExecs {
		if r.remedExecs[i].ID == id {
			r.remedExecs = append(r.remedExecs[:i], r.remedExecs[i+1:]...)
			break
		}
	}
	return nil
}
func (r *testMemAgentRepo) ListRemediationExecSince(_ context.Context, since time.Time) ([]store.AgentRemediationExecRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.AgentRemediationExecRecord
	for _, e := range r.remedExecs {
		if !e.ExecutedAt.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}
func (r *testMemAgentRepo) PruneRemediationExecBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}
func (r *testMemAgentRepo) ListSchedules(_ context.Context) ([]store.AgentScheduleRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.AgentScheduleRecord, 0, len(r.schedules))
	for _, s := range r.schedules {
		out = append(out, s)
	}
	return out, nil
}
func (r *testMemAgentRepo) GetSchedule(_ context.Context, id string) (*store.AgentScheduleRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.schedules[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := s
	return &cp, nil
}
func (r *testMemAgentRepo) UpsertSchedule(_ context.Context, s *store.AgentScheduleRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.schedules[s.ID] = *s
	return nil
}
func (r *testMemAgentRepo) SetScheduleEnabled(_ context.Context, id string, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.schedules[id]
	if !ok {
		return store.ErrNotFound
	}
	s.Enabled = enabled
	r.schedules[id] = s
	return nil
}
func (r *testMemAgentRepo) DeleteSchedule(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.schedules, id)
	return nil
}
func (r *testMemAgentRepo) CreateScheduleRun(_ context.Context, run *store.AgentScheduleRunRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scheduleRuns[run.ID] = *run
	return nil
}
func (r *testMemAgentRepo) CreateScheduleRunIfIdle(_ context.Context, rec *store.AgentScheduleRunRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range r.scheduleRuns {
		if run.ScheduleID == rec.ScheduleID && run.Status == ScheduleRunStatusRunning {
			return store.ErrConflict
		}
	}
	r.scheduleRuns[rec.ID] = *rec
	return nil
}
func (r *testMemAgentRepo) UpdateScheduleRun(_ context.Context, run *store.AgentScheduleRunRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scheduleRuns[run.ID] = *run
	return nil
}
func (r *testMemAgentRepo) UpdateScheduleRunHeartbeat(_ context.Context, id, ownerPod string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.scheduleRuns[id]; ok {
		run.OwnerPod = ownerPod
		hb := at
		run.HeartbeatAt = &hb
		r.scheduleRuns[id] = run
	}
	return nil
}
func (r *testMemAgentRepo) GetScheduleRun(_ context.Context, id string) (*store.AgentScheduleRunRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.scheduleRuns[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := run
	return &cp, nil
}
func (r *testMemAgentRepo) ListScheduleRuns(_ context.Context, scheduleID, status string, limit int) ([]store.AgentScheduleRunRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.AgentScheduleRunRecord, 0)
	for _, run := range r.scheduleRuns {
		if scheduleID != "" && run.ScheduleID != scheduleID {
			continue
		}
		if status != "" && run.Status != status {
			continue
		}
		cp := run
		cp.ReportHTML = ""
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
func (r *testMemAgentRepo) LatestRunBySchedule(_ context.Context) ([]store.AgentScheduleRunRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	latest := make(map[string]store.AgentScheduleRunRecord)
	for _, run := range r.scheduleRuns {
		cp := run
		cp.ReportHTML = ""
		if cur, ok := latest[run.ScheduleID]; !ok || run.StartedAt.After(cur.StartedAt) {
			latest[run.ScheduleID] = cp
		}
	}
	out := make([]store.AgentScheduleRunRecord, 0, len(latest))
	for _, run := range latest {
		out = append(out, run)
	}
	return out, nil
}
func (r *testMemAgentRepo) ReclaimStaleScheduleRuns(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	now := time.Now().UTC()
	for id, run := range r.scheduleRuns {
		if run.Status == ScheduleRunStatusRunning && (run.HeartbeatAt == nil || run.HeartbeatAt.Before(staleBefore)) {
			run.Status = ScheduleRunStatusFailed
			run.Error = errMsg
			run.FinishedAt = &now
			r.scheduleRuns[id] = run
			n++
		}
	}
	return n, nil
}
func (r *testMemAgentRepo) PruneScheduleRunsKeep(_ context.Context, _ int) (int64, error) {
	return 0, nil
}

func TestHALeaderLeaseElectionAndFailover(t *testing.T) {
	kube := fake.NewSimpleClientset()

	var testNotifyCalls atomic.Int32
	startedA := make(chan struct{})
	stoppedA := make(chan struct{})
	startedB := make(chan struct{})

	cfgA := &config.AppConfig{HA: config.HAConfig{
		Enabled:              true,
		LeaseName:            "kubea-test-leader",
		LeaseDurationSeconds: 2,
		RenewDeadlineSeconds: 1,
		RetryPeriodSeconds:   1,
		StartupTestNotify:    false,
		PodName:              "pod-a",
		PodNamespace:         "kubea",
	}}
	mgrA := NewHALeaderManager(cfgA, kube, HALeaderHooks{
		StartupTestNotifyFn: func() { testNotifyCalls.Add(1) },
		CustomWorkersStart: func(_ context.Context) func() {
			close(startedA)
			return func() { close(stoppedA) }
		},
	})

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	go mgrA.Run(ctxA)

	select {
	case <-startedA:
	case <-time.After(5 * time.Second):
		t.Fatal("pod-a did not become leader within timeout")
	}
	if !mgrA.IsLeader() {
		t.Fatal("expected mgrA.IsLeader() == true")
	}
	if testNotifyCalls.Load() != 0 {
		t.Fatalf("StartupTestNotifyFn called %d times when StartupTestNotify=false", testNotifyCalls.Load())
	}

	var bNotify atomic.Int32
	cfgB := &config.AppConfig{HA: config.HAConfig{
		Enabled:              true,
		LeaseName:            "kubea-test-leader",
		LeaseDurationSeconds: 2,
		RenewDeadlineSeconds: 1,
		RetryPeriodSeconds:   1,
		StartupTestNotify:    true,
		PodName:              "pod-b",
		PodNamespace:         "kubea",
	}}
	mgrB := NewHALeaderManager(cfgB, kube, HALeaderHooks{
		StartupTestNotifyFn: func() { bNotify.Add(1) },
		CustomWorkersStart: func(_ context.Context) func() {
			close(startedB)
			return func() {}
		},
	})
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	go mgrB.Run(ctxB)

	// pod-b must wait while pod-a holds the lease.
	select {
	case <-startedB:
		t.Fatal("pod-b started leading while pod-a still active")
	case <-time.After(300 * time.Millisecond):
	}

	// Step down pod-a -> stop hook fires and pod-b takes over.
	cancelA()
	select {
	case <-stoppedA:
	case <-time.After(3 * time.Second):
		t.Fatal("pod-a stopFn was not called on step-down")
	}
	mgrA.Wait()

	select {
	case <-startedB:
	case <-time.After(6 * time.Second):
		t.Fatal("pod-b did not take over leadership after pod-a stepped down")
	}
	deadline := time.Now().Add(time.Second)
	for bNotify.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if bNotify.Load() != 1 {
		t.Fatalf("expected StartupTestNotifyFn=1 on pod-b takeover, got %d", bNotify.Load())
	}
	cancelB()
	mgrB.Wait()

	// Standalone non-HA mode starts directly without lease election.
	standaloneStarted := make(chan struct{})
	standaloneStopped := make(chan struct{})
	mgrStandalone := NewHALeaderManager(&config.AppConfig{HA: config.HAConfig{Enabled: false}}, nil, HALeaderHooks{
		CustomWorkersStart: func(_ context.Context) func() {
			close(standaloneStarted)
			return func() { close(standaloneStopped) }
		},
	})
	sCtx, sCancel := context.WithCancel(context.Background())
	go mgrStandalone.Run(sCtx)
	<-standaloneStarted
	if !mgrStandalone.IsLeader() {
		t.Fatal("standalone manager should report IsLeader()=true")
	}
	sCancel()
	<-standaloneStopped
	mgrStandalone.Wait()
}

func TestHALeaderCleanupExpiredSessionsAndTokens(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New failed: %v", err)
	}
	defer db.Close()

	mock.ExpectExec("DELETE FROM sessions WHERE expires_at <").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec("DELETE FROM api_tokens WHERE").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 2))

	pg := store.NewPostgresStoreFromDB(db, 2*time.Second)
	rt := &HARuntime{Postgres: pg, IAM: store.NewPostgresIAMRepo(pg)}
	cleanupExpiredSessionsAndTokens(context.Background(), rt)
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations unmet: %v", err)
	}
}

func TestEventServiceRunWithContextStopsCleanly(t *testing.T) {
	evSvc := NewEventService(fake.NewSimpleClientset())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		evSvc.RunWithContext(ctx)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("EventService.RunWithContext did not stop after ctx cancellation")
	}
}

func TestPulseHubRedisSharedStateAcrossFailover(t *testing.T) {
	mr := miniredis.RunT(t)
	rdbClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdbClient.Close()
	rs := store.NewRedisStoreFromClient(rdbClient, 2*time.Second)

	var srvStatus atomic.Int32
	srvStatus.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v2/alerts") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if srvStatus.Load() != http.StatusOK {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"mode":"takeover"}`))
	}))
	defer srv.Close()

	kube := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("uid-cluster-c1")},
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	f1, err := pulsehub.Start(ctx1, pulsehub.Config{
		URL:             srv.URL,
		AlertmanagerAPI: srv.URL,
		Redis:           rs,
	}, kube, func() string { return "proj" })
	if err != nil {
		t.Fatalf("pulsehub.Start pod1 failed: %v", err)
	}
	if f1.Mode() != "takeover" {
		t.Fatalf("pod1 Mode = %q, want takeover", f1.Mode())
	}
	rawState, err := mr.Get(store.RedisKeyPulseHubState)
	if err != nil || !strings.Contains(rawState, `"takeover"`) {
		t.Fatalf("expected persisted takeover state in Redis, got %q (err=%v)", rawState, err)
	}
	cancel1()

	// Failover pod2 starts while PulseHub HTTP is temporarily returning 503: mode restores from Redis.
	srvStatus.Store(http.StatusServiceUnavailable)
	ctx2, cancel2 := context.WithCancel(context.Background())
	f2, err := pulsehub.Start(ctx2, pulsehub.Config{
		URL:             srv.URL,
		AlertmanagerAPI: srv.URL,
		Redis:           rs,
	}, kube, func() string { return "proj" })
	if err != nil {
		cancel2()
		t.Fatalf("pulsehub.Start pod2 failed: %v", err)
	}
	if f2.Mode() != "takeover" {
		cancel2()
		t.Fatalf("pod2 restored Mode = %q, want takeover", f2.Mode())
	}
	cancel2()
	time.Sleep(25 * time.Millisecond)
}

func TestLogOOMAutoDumpHASafeQuarantineAndRedisState(t *testing.T) {
	rt, _, _, _, oomRepo, _ := setupHALeaderTestRuntime(t, "pod-a")
	now := time.Now().UTC()
	freshHB := now.Add(-2 * time.Minute)
	staleHB := now.Add(-12 * time.Minute)

	_ = oomRepo.CreateRecord(context.Background(), &store.OOMDumpRecord{
		ID: "dump-fresh", Namespace: "biz", PodName: "pod-active-hb",
		Status: string(model.DumpStatusDumping), HeartbeatAt: &freshHB, CreatedAt: freshHB,
	})
	_ = oomRepo.CreateRecord(context.Background(), &store.OOMDumpRecord{
		ID: "dump-stale", Namespace: "biz", PodName: "pod-stale-hb",
		Status: string(model.DumpStatusFailed), ErrorMessage: "执行节点心跳超时", HeartbeatAt: &staleHB, CreatedAt: staleHB,
	})

	makeQPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "biz",
				UID:       "fixture", ResourceVersion: "1",
				Annotations: map[string]string{oomDumpAtAnnotation: staleHB.Format(time.RFC3339)},
				Labels:      map[string]string{oomDumpQuarantineLabel: oomDumpQuarantineValue},
			},
		}
	}

	kube := fake.NewSimpleClientset(
		makeQPod("pod-active-hb"),
		makeQPod("pod-stale-hb"),
		makeQPod("pod-orphan"),
	)

	// Error fail-safe: DB error skips quarantine deletion entirely.
	oomRepo.listErr = errors.New("mysql unavailable")
	cleanupQuarantinedPods(kube, []string{"biz"})
	pods, _ := kube.CoreV1().Pods("biz").List(context.Background(), metav1.ListOptions{})
	if len(pods.Items) != 3 {
		t.Fatalf("fail-safe should keep all 3 pods on DB error, got %d", len(pods.Items))
	}

	// Normal cleanup: active heartbeat <10m preserved; stale & orphan deleted.
	oomRepo.listErr = nil
	cleanupQuarantinedPods(kube, []string{"biz"})
	pods, _ = kube.CoreV1().Pods("biz").List(context.Background(), metav1.ListOptions{})
	if len(pods.Items) != 1 || pods.Items[0].Name != "pod-active-hb" {
		t.Fatalf("expected only pod-active-hb to remain, got %v", pods.Items)
	}

	// Redis-backed hook dedup & pending restart transfer across pods.
	svc := &LogOOMAutoDumpService{
		hookSeen:        make(map[string]time.Time),
		pendingRestarts: make(map[string]*OOMLogEntry),
	}
	if !svc.claimHookPodUID("uid-1", now) {
		t.Fatal("first claimHookPodUID should succeed")
	}
	if svc.claimHookPodUID("uid-1", now.Add(time.Second)) {
		t.Fatal("duplicate claimHookPodUID across replicas should return false")
	}

	svc.putPendingRestart("default/deploy-a", &OOMLogEntry{
		Namespace: "default", PodName: "pod-1", AppName: "deploy-a", Timestamp: now,
	})
	drained := svc.drainPendingRestarts()
	if len(drained) != 1 || drained["default/deploy-a"].PodName != "pod-1" {
		t.Fatalf("unexpected drained pending restarts: %+v", drained)
	}
	if second := svc.drainPendingRestarts(); len(second) != 0 {
		t.Fatalf("second drain should be empty, got %d", len(second))
	}

	// Only the executor owns the heartbeat.
	dumpSvc := &OOMDumpService{records: map[string]*model.DumpRecord{
		"dump-fresh": {ID: "dump-fresh", Status: model.DumpStatusCompleted},
	}}
	ok := waitDumpResultWith(dumpWaitConfig{
		dumpSvc: dumpSvc, pollInterval: 10 * time.Millisecond, waitTimeout: time.Second,
	}, "dump-fresh")
	if !ok {
		t.Fatal("expected success")
	}
	updatedRec, _ := rt.OOM.GetRecord(context.Background(), "dump-fresh")
	if updatedRec.HeartbeatAt == nil || !updatedRec.HeartbeatAt.Equal(freshHB) {
		t.Fatal("waiter refreshed executor heartbeat")
	}
}

func TestAgentScheduleAndTriageSafeOrphanSweeps(t *testing.T) {
	_, mr, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	now := time.Now().UTC()
	freshHB := now.Add(-30 * time.Second)
	staleHB := now.Add(-3 * time.Minute)

	_ = agentRepo.CreateScheduleRun(context.Background(), &store.AgentScheduleRunRecord{
		ID: "run-live", ScheduleID: "sched-1", Status: ScheduleRunStatusRunning,
		OwnerPod: "pod-b", HeartbeatAt: &freshHB, StartedAt: freshHB,
	})
	_ = agentRepo.CreateScheduleRun(context.Background(), &store.AgentScheduleRunRecord{
		ID: "run-dead", ScheduleID: "sched-1", Status: ScheduleRunStatusRunning,
		OwnerPod: "pod-c", HeartbeatAt: &staleHB, StartedAt: staleHB,
	})

	dir := t.TempDir()
	schedStore, err := NewAgentScheduleStore(filepath.Join(dir, "schedules.json"), filepath.Join(dir, "runs.json"))
	if err != nil {
		t.Fatalf("NewAgentScheduleStore HA failed: %v", err)
	}
	// Startup MUST NOT unconditionally fail running runs!
	if live := schedStore.GetRun("run-live"); live == nil || live.Status != ScheduleRunStatusRunning {
		t.Fatalf("startup must preserve running schedule run, got %+v", live)
	}
	if dead := schedStore.GetRun("run-dead"); dead == nil || dead.Status != ScheduleRunStatusRunning {
		t.Fatalf("startup must preserve stale run until leader heartbeat reclaim, got %+v", dead)
	}

	// ReclaimStaleRuns reclaims ONLY heartbeat < now - 2m.
	if reclaimed := schedStore.ReclaimStaleRuns(now.Add(-2 * time.Minute)); reclaimed != 1 {
		t.Fatalf("ReclaimStaleRuns = %d, want 1", reclaimed)
	}
	if live := schedStore.GetRun("run-live"); live.Status != ScheduleRunStatusRunning {
		t.Fatalf("run-live must remain running, got %q", live.Status)
	}
	if dead := schedStore.GetRun("run-dead"); dead.Status != ScheduleRunStatusFailed {
		t.Fatalf("run-dead should be failed, got %q", dead.Status)
	}

	// Report & remediation orphan sweep.
	_ = agentRepo.UpsertReport(context.Background(), &store.AgentAlertReportRecord{
		ID: "rep-live", Fingerprint: "fp1", StartsAt: "t1", AlertName: "HighMem",
		Status: AlertReportRunning, OwnerPod: "pod-b", HeartbeatAt: &freshHB, CreatedAt: freshHB,
	})
	_ = agentRepo.UpsertReport(context.Background(), &store.AgentAlertReportRecord{
		ID: "rep-dead", Fingerprint: "fp2", StartsAt: "t2", AlertName: "HighCPU",
		Status: AlertReportRunning, OwnerPod: "pod-c", HeartbeatAt: &staleHB, CreatedAt: staleHB,
	})
	repStore, err := NewAgentAlertReportStore(filepath.Join(dir, "reports.json"))
	if err != nil {
		t.Fatalf("NewAgentAlertReportStore HA failed: %v", err)
	}
	if n := repStore.ReclaimStaleRunning(now.Add(-2 * time.Minute)); n != 1 {
		t.Fatalf("ReclaimStaleRunning = %d, want 1", n)
	}
	if r := repStore.Get("rep-live"); r == nil || r.Status != AlertReportRunning {
		t.Fatalf("rep-live must remain running, got %+v", r)
	}
	if r := repStore.Get("rep-dead"); r == nil || r.Status != AlertReportFailed {
		t.Fatalf("rep-dead must become failed, got %+v", r)
	}

	// Cross-pod Redis cooldown & remediation/schedule tickets.
	invA := NewAgentInvestigator(nil, repStore, 10*time.Minute, time.Hour)
	invB := NewAgentInvestigator(nil, repStore, 10*time.Minute, time.Hour)
	if !invA.claimAutoTriageCooldown("HighDisk") {
		t.Fatal("invA first cooldown claim should succeed")
	}
	if invB.claimAutoTriageCooldown("HighDisk") {
		t.Fatal("invB cooldown claim on second pod should be rejected")
	}

	regA := newRemediationRunRegistry()
	regB := newRemediationRunRegistry()
	tok, revoke := regA.register("rep-live", template.Alert{Labels: template.KV{"alertname": "A"}}, "approval")
	defer revoke()
	stateB := regB.lookup(tok)
	if stateB == nil || stateB.reportID != "rep-live" {
		t.Fatalf("regB cross-pod lookup failed: %+v", stateB)
	}
	if !regB.tryClaimAction(tok, stateB) || regB.tryClaimAction(tok, stateB) {
		t.Fatal("remediation single-use token should succeed once across pods and reject second claim")
	}
	if !mr.Exists(store.RedisKeyAgentRemediateToken(tok)) {
		t.Fatal("remediation ticket missing from miniredis")
	}

	// Schedule notify token allows 5 consumes across pods and rejects 6th.
	schedA := NewAgentScheduler(nil, schedStore)
	schedB := NewAgentScheduler(nil, schedStore)
	nt := schedA.IssueNotifyToken("run-live")
	for i := 0; i < 5; i++ {
		rid, ok, reason := schedB.ConsumeNotifyToken(nt)
		if !ok || rid != "run-live" {
			t.Fatalf("consume #%d failed unexpectedly: ok=%v rid=%q reason=%q", i+1, ok, rid, reason)
		}
	}
	if _, ok, _ := schedB.ConsumeNotifyToken(nt); ok {
		t.Fatal("6th notify token consume should be rejected")
	}
	schedA.RevokeNotifyToken(nt)
	if _, ok, _ := schedB.ConsumeNotifyToken(nt); ok {
		t.Fatal("revoked notify token should fail")
	}
}

func TestProfileIngesterHARedisDeltaAcrossReplicas(t *testing.T) {
	_, mr, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	ingA := NewApmProfileIngester(nil, nil)
	ingB := NewApmProfileIngester(nil, nil)
	defer ingA.Close()
	defer ingB.Close()

	ts1 := time.Now().UTC().UnixNano()
	raw1 := buildTestPprofPayload("alloc_space", "bytes", 1000, ts1, int64(10*time.Second), true)
	if _, err := ingA.Ingest(context.Background(), "c1", "order-svc", map[string]string{"instance": "10.0.0.1:8080"}, raw1); err != nil {
		t.Fatalf("ingA Ingest failed: %v", err)
	}
	deltaKey := store.RedisKeyApmPprofDelta("c1", "order-svc", "go:heap_alloc_space:bytes")
	if !mr.Exists(deltaKey) {
		t.Fatalf("expected pprof delta baseline key %q in Redis", deltaKey)
	}
	ingA.mu.Lock()
	bufA := ingA.buffers["c1"]
	ingA.mu.Unlock()
	if bufA != nil && len(bufA.samples) > 0 {
		t.Fatalf("first cumulative sample should record baseline with 0 emitted delta samples, got %d", len(bufA.samples))
	}

	raw2 := buildTestPprofPayload("alloc_space", "bytes", 2500, ts1+int64(10*time.Second), int64(10*time.Second), true)
	if _, err := ingB.Ingest(context.Background(), "c1", "order-svc", map[string]string{"instance": "10.0.0.1:8080"}, raw2); err != nil {
		t.Fatalf("ingB Ingest failed: %v", err)
	}
	ingB.mu.Lock()
	bufB := ingB.buffers["c1"]
	ingB.mu.Unlock()
	if bufB == nil || len(bufB.samples) != 1 || bufB.samples[0].Value != 1500 {
		t.Fatalf("expected pod-b cross-replica delta=1500, got %+v", bufB)
	}
}

func TestAgentSidecarFSAndAgentStoresHA(t *testing.T) {
	if ShouldUseRemoteSidecarFS("http://127.0.0.1:19192", "local") {
		t.Fatal("loopback local mode should not use remote FS")
	}
	if !ShouldUseRemoteSidecarFS("http://127.0.0.1:19192", "remote") {
		t.Fatal("explicit remote mode should enable remote FS")
	}
	if !ShouldUseRemoteSidecarFS("http://kubea-sidecar:19192", "local") {
		t.Fatal("non-loopback URL should auto-enable remote FS")
	}

	_, _, _, _, _, _ = setupHALeaderTestRuntime(t, "pod-a")

	var (
		mu             sync.Mutex
		workspaces     = map[string]map[string]string{}
		claudeMd       = "initial claude"
		memoryFiles    = map[string]string{}
		toggles        = struct{ AutoMemory, AutoDream bool }{true, false}
		skills         = map[string]map[string]string{"custom-s": {"SKILL.md": "---\nname: custom-s\ndescription: d\n---\nhi"}}
		deletedWids    []string
		authHeaderSeen atomic.Bool
	)
	mockSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer secret-sidecar-tok" {
			authHeaderSeen.Store(true)
		} else {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/internal/skills/sync-builtin" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/internal/skills/list" && r.Method == http.MethodGet:
			var list []map[string]any
			for name, fm := range skills {
				var fn []map[string]any
				for k, v := range fm {
					fn = append(fn, map[string]any{"path": k, "size": len(v)})
				}
				list = append(list, map[string]any{"name": name, "files": fn, "description": "d"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"skills": list})
		case strings.HasPrefix(r.URL.Path, "/internal/skills/") && strings.HasSuffix(r.URL.Path, "/file") && r.Method == http.MethodPut:
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/skills/"), "/file")
			var req struct{ Content string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if skills[name] == nil {
				skills[name] = map[string]string{}
			}
			skills[name][r.URL.Query().Get("path")] = req.Content
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/internal/memory/claude-md" && r.Method == http.MethodPut:
			var req struct{ Content string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			claudeMd = req.Content
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/internal/memory/claude-md" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"content": claudeMd, "size": len(claudeMd)})
		case r.URL.Path == "/internal/memory/settings-toggles" && r.Method == http.MethodPut:
			var req struct {
				AutoMemory *bool `json:"auto_memory_enabled"`
				AutoDream  *bool `json:"auto_dream_enabled"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.AutoMemory != nil {
				toggles.AutoMemory = *req.AutoMemory
			}
			if req.AutoDream != nil {
				toggles.AutoDream = *req.AutoDream
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/internal/memory/settings-toggles" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"auto_memory_enabled": toggles.AutoMemory, "auto_dream_enabled": toggles.AutoDream})
		case strings.HasPrefix(r.URL.Path, "/internal/workspaces/") && strings.HasSuffix(r.URL.Path, "/write") && r.Method == http.MethodPut:
			wid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/workspaces/"), "/write")
			var req struct{ Path, Content string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if workspaces[wid] == nil {
				workspaces[wid] = map[string]string{}
			}
			workspaces[wid][req.Path] = req.Content
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasPrefix(r.URL.Path, "/internal/workspaces/") && strings.HasSuffix(r.URL.Path, "/read") && r.Method == http.MethodGet:
			wid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/workspaces/"), "/read")
			content := workspaces[wid][r.URL.Query().Get("path")]
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "note.txt", "content": content, "size": len(content)})
		case strings.HasPrefix(r.URL.Path, "/internal/workspaces/") && strings.HasSuffix(r.URL.Path, "/archive") && r.Method == http.MethodGet:
			wid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/workspaces/"), "/archive")
			gz := gzip.NewWriter(w)
			tw := tar.NewWriter(gz)
			for p, c := range workspaces[wid] {
				_ = tw.WriteHeader(&tar.Header{Name: p, Mode: 0644, Size: int64(len(c))})
				_, _ = tw.Write([]byte(c))
			}
			_ = tw.Close()
			_ = gz.Close()
		case strings.HasPrefix(r.URL.Path, "/internal/workspaces/") && r.Method == http.MethodDelete:
			wid := strings.TrimPrefix(r.URL.Path, "/internal/workspaces/")
			deletedWids = append(deletedWids, wid)
			delete(workspaces, wid)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			_ = memoryFiles
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSidecar.Close()

	tmpDir := t.TempDir()
	origAgentSvc := Agent
	origTurns := Turns
	t.Cleanup(func() {
		if Turns != nil && Turns != origTurns {
			Turns.Close()
		}
		Agent = origAgentSvc
		Turns = origTurns
	})

	builtinDir := filepath.Join(tmpDir, "builtin-skills")
	if err := os.MkdirAll(filepath.Join(builtinDir, "triage"), 0755); err != nil {
		t.Fatalf("mkdir builtin skill failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "triage", "SKILL.md"), []byte("---\nname: triage\ndescription: d\n---\nhi"), 0644); err != nil {
		t.Fatalf("write builtin skill failed: %v", err)
	}
	cfg := &config.AgentConfig{
		SidecarURL:          mockSidecar.URL,
		SidecarToken:        "secret-sidecar-tok",
		SkillsDir:           builtinDir,
		SkillsStateFile:     filepath.Join(tmpDir, "skills.json"),
		ProvidersFile:       filepath.Join(tmpDir, "providers.json"),
		SidecarSettingsFile: filepath.Join(tmpDir, "sidecar_settings.json"),
		SessionsFile:        filepath.Join(tmpDir, "sessions.json"),
		AuditFile:           filepath.Join(tmpDir, "audit.jsonl"),
	}
	InitAgentServiceWithHA(cfg, config.HAConfig{Enabled: true, SidecarStorageMode: "remote"})
	if !authHeaderSeen.Load() {
		t.Fatal("expected Authorization Bearer token to be sent to mock sidecar")
	}

	// Owner-scoped sessions & remote workspace proxy.
	sAlice := Agent.Sessions.CreateWithOwner("u-alice", "alice-chat", "", "p1", "OpenAI", "gpt", "")
	_ = Agent.Sessions.CreateWithOwner("u-bob", "bob-chat", "", "p1", "OpenAI", "gpt", "")
	if len(Agent.Sessions.ListForOwner("u-alice")) != 1 {
		t.Fatalf("expected 1 session for u-alice")
	}
	if err := Agent.WriteWorkspaceFile(sAlice.ID, "note.txt", "hello-remote"); err != nil {
		t.Fatalf("WriteWorkspaceFile remote failed: %v", err)
	}
	prev, err := Agent.ReadWorkspaceFile(sAlice.ID, "note.txt")
	if err != nil || prev.Text != "hello-remote" {
		t.Fatalf("ReadWorkspaceFile remote = %+v (err=%v)", prev, err)
	}
	dlPath, _, err := Agent.ResolveWorkspaceDownload(sAlice.ID, "")
	if err != nil {
		t.Fatalf("ResolveWorkspaceDownload remote failed: %v", err)
	}
	var tarBuf bytes.Buffer
	if err := StreamWorkspaceTarGz(&tarBuf, dlPath); err != nil {
		t.Fatalf("StreamWorkspaceTarGz remote failed: %v", err)
	}
	if tarBuf.Len() == 0 {
		t.Fatal("expected non-empty tar.gz from remote workspace archive")
	}
	Agent.Sessions.Delete(sAlice.ID)
	if len(deletedWids) != 1 || deletedWids[0] != sAlice.WorkspaceID {
		t.Fatalf("expected remote workspace delete for %q, got %v", sAlice.WorkspaceID, deletedWids)
	}

	// Remote Memory & Skills + KV disabled state.
	_ = Agent.WriteClaudeMd("updated-claude")
	if got, err := Agent.ReadClaudeMd(); err != nil || got != "updated-claude" {
		t.Fatalf("ReadClaudeMd remote = %q (err=%v)", got, err)
	}
	autoMem, autoDream := true, true
	_ = Agent.ApplyMemorySettings(&autoMem, &autoDream)
	am, ad := Agent.ReadMemoryToggles()
	if !am || !ad {
		t.Fatalf("ReadMemoryToggles = (%v, %v), want (true, true)", am, ad)
	}
	_ = Agent.Skills.SetEnabled("custom-s", false)
	foundCustom := false
	for _, sk := range Agent.Skills.List() {
		if sk.Name == "custom-s" {
			foundCustom = true
			if sk.Enabled {
				t.Fatal("custom-s should be disabled via HA KV")
			}
		}
	}
	if !foundCustom {
		t.Fatal("expected custom-s in remote Skills.List()")
	}

	// Provider encryption + Audit Actor filtering + Schedule HTML MySQL fallback.
	createdProv, err := Agent.Providers.Create(AgentProvider{
		Name: "Claude", Template: AgentTemplateCustom, AuthStyle: AgentAuthAPIKey, BaseURL: "https://api.anthropic.com",
		APIKey: "sk-ant-plain-123", Models: []AgentModel{{ID: "claude-sonnet", Label: "Sonnet", ContextWindow: 200000}}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("Providers.Create failed: %v", err)
	}
	rawProv, _ := GetHARuntime().Agent.GetProvider(context.Background(), createdProv.ID)
	if rawProv == nil || !strings.HasPrefix(rawProv.APIKey, "enc:v2:") {
		t.Fatalf("expected encrypted api_key in AgentRepository, got %v", rawProv)
	}
	reloadedProv, _ := NewAgentProviderStore(filepath.Join(tmpDir, "providers.json"))
	if p, gErr := reloadedProv.Get(createdProv.ID); gErr != nil || p == nil || p.APIKey != "sk-ant-plain-123" {
		t.Fatalf("expected decrypted api_key after reload, got %+v (err=%v)", p, gErr)
	}

	Agent.Audit.Append(AgentAuditEntry{SessionID: "s1", UserID: "u1", Actor: "alice", ToolName: "Read", Decision: "exec"})
	Agent.Audit.Append(AgentAuditEntry{SessionID: "s1", UserID: "u2", Actor: "bob", ToolName: "Bash", Decision: "allow"})
	tot, entries := Agent.Audit.ListWithFilter(store.AuditAgentFilter{Actor: "alice"})
	if tot != 1 || len(entries) != 1 || entries[0].Actor != "alice" {
		t.Fatalf("Audit.ListWithFilter(actor=alice) = (%d, %+v)", tot, entries)
	}

	origMinIO := MinIO
	MinIO = nil
	t.Cleanup(func() { MinIO = origMinIO })
	schedStore, _ := NewAgentScheduleStore(filepath.Join(tmpDir, "s.json"), filepath.Join(tmpDir, "r.json"))
	runRec, err := schedStore.CreateRun(&AgentSchedule{ID: "sched-a", Name: "S"}, "manual")
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	if _, err := schedStore.SaveReportHTML(runRec.ID, "<html>ha-report</html>"); err != nil {
		t.Fatalf("SaveReportHTML failed: %v", err)
	}
	runRec.HasHTMLReport = true
	_ = schedStore.UpdateRun(runRec)
	htmlBytes, err := schedStore.ReadReportHTML(runRec.ID)
	if err != nil || !strings.Contains(string(htmlBytes), "ha-report") {
		t.Fatalf("ReadReportHTML MySQL fallback = %q (err=%v)", string(htmlBytes), err)
	}
}

func TestTurnBrokerRedisCrossReplicaReplayAndControl(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")

	var confirmed atomic.Bool
	stopReq := make(chan struct{})
	turnCanceled := make(chan struct{})
	turnStarted := make(chan struct{})

	brokerA := newAgentTurnBroker(
		func(_ context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error {
			emit("text_delta", json.RawMessage(`{"text":"hello "}`))
			emit("tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-1","name":"Bash"}`))
			close(turnStarted)
			<-stopReq
			close(turnCanceled)
			return context.Canceled
		},
		func(sid string) error {
			if sid == "s-cross" {
				close(stopReq)
			}
			return nil
		},
	)
	brokerA.confirmRemote = func(_ context.Context, sessionID, toolUseID, decision, reason string, _ map[string]string) error {
		if sessionID == "s-cross" && toolUseID == "tu-1" && decision == "allow" {
			confirmed.Store(true)
		}
		return nil
	}
	defer brokerA.Close()

	startedTurn, err := brokerA.Start(&AgentChatRequest{SessionID: "s-cross", Message: "diagnose"}, "Cross Turn")
	if err != nil {
		t.Fatalf("brokerA.Start failed: %v", err)
	}
	<-turnStarted
	crossTurnID := startedTurn.TurnID()

	// Switch global pod identity to pod-b while brokerA remains subscribed to pod-a control channel.
	rtB := *rt
	rtB.PodName = "pod-b"
	SetHARuntime(&rtB)

	brokerB := newAgentTurnBroker(nil, nil)
	defer brokerB.Close()

	remoteTurn := brokerB.Get("s-cross")
	if remoteTurn == nil {
		t.Fatal("brokerB.Get returned nil for turn running on pod-a")
	}
	running := brokerB.Running()
	if len(running) != 1 || running[0].SessionID != "s-cross" {
		t.Fatalf("brokerB.Running() = %+v, want [s-cross]", running)
	}

	backlog, ch, unsub := remoteTurn.Subscribe()
	defer unsub()
	if len(backlog) == 0 {
		t.Fatal("expected replayed backlog from Redis events list")
	}

	if err := brokerB.RelayConfirm(WithTargetTurnID(context.Background(), crossTurnID), "pod-a", "s-cross", "tu-1", "allow", "approved", nil); err != nil {
		t.Fatalf("brokerB.RelayConfirm failed: %v", err)
	}
	if !confirmed.Load() {
		t.Fatal("expected brokerA.confirmRemote to be invoked via Redis Pub/Sub relay")
	}

	if err := brokerB.StopTurn("s-cross", crossTurnID); err != nil {
		t.Fatalf("brokerB.StopTurn failed: %v", err)
	}
	select {
	case <-turnCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected brokerB.Stop to cancel brokerA's turn via Redis Pub/Sub relay")
	}
	// Verify remote subscriber receives live "stopped" event via Redis Pub/Sub.
	gotStopped := false
	deadline := time.After(2 * time.Second)
	for !gotStopped {
		select {
		case ev, ok := <-ch:
			if !ok {
				break
			}
			if ev.Event == "stopped" {
				gotStopped = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for live stopped event on remote Subscribe channel")
		}
	}
	time.Sleep(25 * time.Millisecond)
}

func TestHASessionOwnerPersistedInMySQL(t *testing.T) {
	rt, _, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	_ = rt
	storePath := filepath.Join(t.TempDir(), "sessions.json")
	sessStore, err := NewAgentSessionStore(storePath)
	if err != nil {
		t.Fatalf("NewAgentSessionStore failed: %v", err)
	}
	sess := sessStore.CreateWithOwner("", "Untitled", "", "", "", "", "")
	if sess == nil || sess.ID == "" {
		t.Fatal("expected created HA session")
	}
	sessStore.SetOwnerUserIDIfEmpty(sess.ID, "u-owner-1")
	got := sessStore.Get(sess.ID)
	if got == nil || got.OwnerUserID != "u-owner-1" {
		t.Fatalf("expected persisted OwnerUserID=u-owner-1 in HA repo, got %+v", got)
	}
	rec, err := agentRepo.GetSession(context.Background(), sess.ID)
	if err != nil || rec.OwnerUserID != "u-owner-1" {
		t.Fatalf("expected agentRepo session OwnerUserID=u-owner-1, got rec=%+v err=%v", rec, err)
	}
	// Must not overwrite existing owner
	sessStore.SetOwnerUserIDIfEmpty(sess.ID, "u-attacker")
	if after := sessStore.Get(sess.ID); after == nil || after.OwnerUserID != "u-owner-1" {
		t.Fatalf("expected owner to stay u-owner-1, got %+v", after)
	}
}

func TestReadReportHTML_PrefersReportObjectKeyInHA(t *testing.T) {
	_, _, agentRepo, _, _, _ := setupHALeaderTestRuntime(t, "pod-a")
	prevCfg := config.GetDumpConfig()
	prevSvc := MinIO
	t.Cleanup(func() {
		config.ApplyDumpConfigFromStore(prevCfg)
		if MinIO != nil {
			MinIO.stopInitRetry()
		}
		MinIO = prevSvc
	})

	const wantHTML = "<html><body>legacy-s3-report</body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/heap-dumps/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "lifecycle"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchLifecycleConfiguration</Code></Error>`))
		case (r.Method == http.MethodHead || r.Method == http.MethodGet) && r.URL.Path == "/heap-dumps/schedule_reports/custom-legacy-run.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", "42")
			w.Header().Set("ETag", `"rep-etag"`)
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(wantHTML))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	config.ApplyDumpConfigFromStore(&config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:        strings.TrimPrefix(srv.URL, "http://"),
			AccessKeyID:     "test-ak",
			SecretAccessKey: "test-sk-123456",
			BucketName:      "heap-dumps",
			Region:          "us-east-1",
		},
		DumpPath:      t.TempDir(),
		RetentionDays: 30,
	})
	if err := InitMinIOService(); err != nil {
		t.Fatalf("InitMinIOService failed: %v", err)
	}

	if err := agentRepo.CreateScheduleRun(context.Background(), &store.AgentScheduleRunRecord{
		ID:              "run-legacy-1",
		ScheduleID:      "sched-1",
		ScheduleName:    "daily",
		Trigger:         "cron",
		Status:          "completed",
		ReportObjectKey: "schedule_reports/custom-legacy-run.html",
		HasHTMLReport:   true,
		StartedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateScheduleRun failed: %v", err)
	}

	schedStore, err := NewAgentScheduleStore(filepath.Join(t.TempDir(), "schedules.json"), filepath.Join(t.TempDir(), "runs.json"))
	if err != nil {
		t.Fatalf("NewAgentScheduleStore failed: %v", err)
	}
	got, err := schedStore.ReadReportHTML("run-legacy-1")
	if err != nil || string(got) != wantHTML {
		t.Fatalf("ReadReportHTML = (%q, %v), want (%q, nil)", string(got), err, wantHTML)
	}
}

func TestSyncRemoteSkillsWithRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var attempts atomic.Int32
	done := make(chan struct{})
	syncRemoteSkillsWithRetry(ctx, func(callCtx context.Context) error {
		n := attempts.Add(1)
		if n < 3 {
			return errString("connection refused")
		}
		close(done)
		return nil
	}, 15*time.Millisecond, 5)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected skill sync retry to succeed within 2s, attempts=%d", attempts.Load())
	}
	time.Sleep(50 * time.Millisecond)
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected retry loop to stop after success at attempt 3, got %d", got)
	}
}
