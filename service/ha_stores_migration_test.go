package service

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/alertmanager/template"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// ===== Test Double Repositories =====

type fakeKVRepo struct {
	mu      sync.RWMutex
	entries map[string]store.KVConfigEntry
}

func newFakeKVRepo() *fakeKVRepo {
	return &fakeKVRepo{entries: make(map[string]store.KVConfigEntry)}
}

func (r *fakeKVRepo) Get(_ context.Context, key string) (*store.KVConfigEntry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := e
	return &cp, nil
}

func (r *fakeKVRepo) Set(_ context.Context, key, value, updatedBy string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	prev := r.entries[key]
	ver := prev.Version + 1
	r.entries[key] = store.KVConfigEntry{
		Key:       key,
		Value:     value,
		Version:   ver,
		UpdatedBy: updatedBy,
		UpdatedAt: time.Now().UTC(),
	}
	return ver, nil
}

func (r *fakeKVRepo) SetIfAbsent(_ context.Context, key, value, updatedBy string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[key]; exists {
		return false, nil
	}
	r.entries[key] = store.KVConfigEntry{
		Key: key, Value: value, Version: 1, UpdatedBy: updatedBy, UpdatedAt: time.Now().UTC(),
	}
	return true, nil
}

func (r *fakeKVRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, key)
	return nil
}

func (r *fakeKVRepo) ListKeys(_ context.Context, prefix string) ([]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.entries))
	for k := range r.entries {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

type fakeHostRepo struct {
	mu     sync.RWMutex
	cipher *store.SecretCipher
	creds  map[string]store.HostCredential
	hosts  map[string]store.HostAsset
	qcs    map[string]store.HostQuickCommand
}

func newFakeHostRepo(cipher *store.SecretCipher) *fakeHostRepo {
	return &fakeHostRepo{
		cipher: cipher,
		creds:  make(map[string]store.HostCredential),
		hosts:  make(map[string]store.HostAsset),
		qcs:    make(map[string]store.HostQuickCommand),
	}
}

func (r *fakeHostRepo) encrypt(plain string) string {
	if plain == "" || r.cipher == nil {
		return plain
	}
	enc, err := r.cipher.EncryptIfPlain(plain)
	if err != nil {
		return plain
	}
	return enc
}

func (r *fakeHostRepo) decrypt(val string) string {
	if val == "" || r.cipher == nil {
		return val
	}
	p, _, err := r.cipher.DecryptCompat(val)
	if err != nil {
		return val
	}
	return p
}

func (r *fakeHostRepo) ListCredentials(_ context.Context) ([]store.HostCredential, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.HostCredential, 0, len(r.creds))
	for _, c := range r.creds {
		cp := c
		cp.Password = r.decrypt(cp.Password)
		cp.PrivateKey = r.decrypt(cp.PrivateKey)
		cp.Passphrase = r.decrypt(cp.Passphrase)
		cp.HasSecret = cp.Password != "" || cp.PrivateKey != ""
		out = append(out, cp)
	}
	return out, nil
}

func (r *fakeHostRepo) GetCredential(_ context.Context, id string) (*store.HostCredential, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.creds[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	c.Password = r.decrypt(c.Password)
	c.PrivateKey = r.decrypt(c.PrivateKey)
	c.Passphrase = r.decrypt(c.Passphrase)
	return &c, nil
}

func (r *fakeHostRepo) UpsertCredential(_ context.Context, cred *store.HostCredential) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *cred
	cp.Password = r.encrypt(cp.Password)
	cp.PrivateKey = r.encrypt(cp.PrivateKey)
	cp.Passphrase = r.encrypt(cp.Passphrase)
	r.creds[cp.ID] = cp
	cred.HasSecret = cred.Password != "" || cred.PrivateKey != ""
	return nil
}

func (r *fakeHostRepo) DeleteCredential(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.creds[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.creds, id)
	return nil
}

func (r *fakeHostRepo) ListHosts(_ context.Context) ([]store.HostAsset, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.HostAsset, 0, len(r.hosts))
	for _, h := range r.hosts {
		cp := h
		cp.Password = r.decrypt(cp.Password)
		cp.PrivateKey = r.decrypt(cp.PrivateKey)
		cp.Passphrase = r.decrypt(cp.Passphrase)
		out = append(out, cp)
	}
	return out, nil
}

func (r *fakeHostRepo) GetHost(_ context.Context, id string) (*store.HostAsset, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.hosts[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	h.Password = r.decrypt(h.Password)
	h.PrivateKey = r.decrypt(h.PrivateKey)
	h.Passphrase = r.decrypt(h.Passphrase)
	return &h, nil
}

func (r *fakeHostRepo) UpsertHost(_ context.Context, host *store.HostAsset) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *host
	cp.Password = r.encrypt(cp.Password)
	cp.PrivateKey = r.encrypt(cp.PrivateKey)
	cp.Passphrase = r.encrypt(cp.Passphrase)
	r.hosts[cp.ID] = cp
	return nil
}

func (r *fakeHostRepo) UpdateHostProbeStatus(_ context.Context, id string, expectedVersion int64, status string, lastCheckedAt *time.Time, latencyMs int64, errorMsg, systemInfoJSON string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.hosts[id]
	if !ok {
		return false, nil
	}
	if expectedVersion > 0 && h.Version != expectedVersion {
		return false, nil
	}
	h.Status = status
	if lastCheckedAt != nil {
		h.LastCheckedAt = lastCheckedAt.UTC().Format(time.RFC3339)
	}
	h.LatencyMs = latencyMs
	h.ErrorMsg = errorMsg
	_ = json.Unmarshal([]byte(systemInfoJSON), &h.SystemInfo)
	r.hosts[id] = h
	return true, nil
}

func (r *fakeHostRepo) DeleteHost(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.hosts[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.hosts, id)
	return nil
}

func (r *fakeHostRepo) ListQuickCommands(_ context.Context) ([]store.HostQuickCommand, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.HostQuickCommand, 0, len(r.qcs))
	for _, q := range r.qcs {
		out = append(out, q)
	}
	return out, nil
}

func (r *fakeHostRepo) UpsertQuickCommand(_ context.Context, cmd *store.HostQuickCommand) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.qcs[cmd.ID] = *cmd
	return nil
}

func (r *fakeHostRepo) DeleteQuickCommand(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.qcs[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.qcs, id)
	return nil
}

type fakeAlertRepo struct {
	mu           sync.RWMutex
	silences     map[string]store.AlertSilenceRecord
	states       map[string]store.AlertStateRecord
	cycleSets    map[string]store.AlertCycleSetRecord
	notifiers    map[string]store.NotifierEntry
	logViews     map[string]store.LogSavedViewRecord
	replaceCalls int32
}

func newFakeAlertRepo() *fakeAlertRepo {
	return &fakeAlertRepo{
		silences:  make(map[string]store.AlertSilenceRecord),
		states:    make(map[string]store.AlertStateRecord),
		cycleSets: make(map[string]store.AlertCycleSetRecord),
		notifiers: make(map[string]store.NotifierEntry),
		logViews:  make(map[string]store.LogSavedViewRecord),
	}
}

func (r *fakeAlertRepo) ListSilences(_ context.Context) ([]store.AlertSilenceRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.AlertSilenceRecord, 0, len(r.silences))
	for _, s := range r.silences {
		out = append(out, s)
	}
	return out, nil
}

func (r *fakeAlertRepo) UpsertSilence(_ context.Context, s *store.AlertSilenceRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silences[s.ID] = *s
	return nil
}

func (r *fakeAlertRepo) DeleteSilence(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.silences[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.silences, id)
	return nil
}

func (r *fakeAlertRepo) ListAlertStates(_ context.Context) ([]store.AlertStateRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.AlertStateRecord, 0, len(r.states))
	for _, s := range r.states {
		out = append(out, s)
	}
	return out, nil
}

func (r *fakeAlertRepo) UpsertAlertState(_ context.Context, st *store.AlertStateRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states[st.Fingerprint] = *st
	return nil
}

func (r *fakeAlertRepo) DeleteAlertState(_ context.Context, fp string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.states, fp)
	return nil
}

func (r *fakeAlertRepo) DeleteAlertStateByKey(ctx context.Context, fp string) error {
	return r.DeleteAlertState(ctx, fp)
}

func (r *fakeAlertRepo) AcquireFencingEpoch(_ context.Context, _, _ string) (int64, error) {
	return 1, nil
}

func (r *fakeAlertRepo) ReplaceAlertStatesSnapshotFenced(ctx context.Context, expectedEpoch int64, states []store.AlertStateRecord, cycleSets []store.AlertCycleSetRecord) error {
	if expectedEpoch <= 0 {
		return store.ErrFencingStale
	}
	return r.ReplaceAlertStatesSnapshot(ctx, states, cycleSets)
}

func (r *fakeAlertRepo) ReplaceAlertStatesSnapshot(_ context.Context, states []store.AlertStateRecord, cycleSets []store.AlertCycleSetRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = make(map[string]store.AlertStateRecord, len(states))
	for _, s := range states {
		r.states[s.Fingerprint] = s
	}
	r.cycleSets = make(map[string]store.AlertCycleSetRecord, len(cycleSets))
	for _, cs := range cycleSets {
		r.cycleSets[cs.SourceKey] = cs
	}
	atomic.AddInt32(&r.replaceCalls, 1)
	return nil
}

func (r *fakeAlertRepo) ListCycleSets(_ context.Context) ([]store.AlertCycleSetRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.AlertCycleSetRecord, 0, len(r.cycleSets))
	for _, cs := range r.cycleSets {
		out = append(out, cs)
	}
	return out, nil
}

func (r *fakeAlertRepo) UpsertCycleSet(_ context.Context, sourceKey string, fps []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cycleSets[sourceKey] = store.AlertCycleSetRecord{SourceKey: sourceKey, Fingerprints: fps, UpdatedAt: time.Now().UTC()}
	return nil
}

func (r *fakeAlertRepo) ListNotifiers(_ context.Context) ([]store.NotifierEntry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.NotifierEntry, 0, len(r.notifiers))
	for _, n := range r.notifiers {
		out = append(out, n)
	}
	return out, nil
}

func (r *fakeAlertRepo) UpsertNotifier(_ context.Context, n *store.NotifierEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifiers[n.ID] = *n
	return nil
}

func (r *fakeAlertRepo) DeleteNotifier(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.notifiers[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.notifiers, id)
	return nil
}

func (r *fakeAlertRepo) ListLogSavedViews(_ context.Context) ([]store.LogSavedViewRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.LogSavedViewRecord, 0, len(r.logViews))
	for _, v := range r.logViews {
		out = append(out, v)
	}
	return out, nil
}

func (r *fakeAlertRepo) UpsertLogSavedView(_ context.Context, v *store.LogSavedViewRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logViews[v.ID] = *v
	return nil
}

func (r *fakeAlertRepo) DeleteLogSavedView(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.logViews[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.logViews, id)
	return nil
}

type fakeOOMRepo struct {
	mu      sync.RWMutex
	records map[string]store.OOMDumpRecord
	windows map[string]store.OOMDumpWindow
}

func newFakeOOMRepo() *fakeOOMRepo {
	return &fakeOOMRepo{
		records: make(map[string]store.OOMDumpRecord),
		windows: make(map[string]store.OOMDumpWindow),
	}
}

func (r *fakeOOMRepo) CreateRecord(_ context.Context, rec *store.OOMDumpRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[rec.ID] = *rec
	return nil
}

func (r *fakeOOMRepo) UpdateRecord(_ context.Context, rec *store.OOMDumpRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.records[rec.ID]; !ok {
		return store.ErrNotFound
	}
	r.records[rec.ID] = *rec
	return nil
}

func (r *fakeOOMRepo) UpdateRecordHeartbeat(_ context.Context, id, ownerPod string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok {
		return store.ErrNotFound
	}
	rec.OwnerPod = ownerPod
	rec.HeartbeatAt = &at
	r.records[id] = rec
	return nil
}

func (r *fakeOOMRepo) GetRecord(_ context.Context, id string) (*store.OOMDumpRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rec, ok := r.records[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	return &cp, nil
}

func (r *fakeOOMRepo) GetRecordByObjectName(_ context.Context, objectName string) (*store.OOMDumpRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var best *store.OOMDumpRecord
	for _, rec := range r.records {
		if rec.ObjectName != objectName {
			continue
		}
		if best == nil || rec.CreatedAt.After(best.CreatedAt) {
			cp := rec
			best = &cp
		}
	}
	if best == nil {
		return nil, store.ErrNotFound
	}
	return best, nil
}

func (r *fakeOOMRepo) ListRecords(_ context.Context, filter store.OOMDumpRecordFilter) ([]store.OOMDumpRecord, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.OOMDumpRecord, 0)
	for _, rec := range r.records {
		if filter.Cluster != "" && rec.Cluster != filter.Cluster {
			continue
		}
		if filter.Namespace != "" && rec.Namespace != filter.Namespace {
			continue
		}
		if filter.ServiceName != "" && rec.ServiceName != filter.ServiceName {
			continue
		}
		if filter.PodName != "" && rec.PodName != filter.PodName {
			continue
		}
		if filter.Status != "" && rec.Status != filter.Status {
			continue
		}
		out = append(out, rec)
	}
	return out, len(out), nil
}

func (r *fakeOOMRepo) DeleteRecord(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.records, id)
	return nil
}

func (r *fakeOOMRepo) ReclaimStaleRecords(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	now := time.Now().UTC()
	for id, rec := range r.records {
		if rec.Status == "completed" || rec.Status == "failed" {
			continue
		}
		stale := (rec.HeartbeatAt != nil && rec.HeartbeatAt.Before(staleBefore)) || (rec.HeartbeatAt == nil && rec.CreatedAt.Before(staleBefore))
		if stale {
			rec.Status = "failed"
			rec.ErrorMessage = errMsg
			rec.CompletedAt = &now
			r.records[id] = rec
			count++
		}
	}
	return count, nil
}

func (r *fakeOOMRepo) GetWindow(_ context.Context, dedupKey string) (*store.OOMDumpWindow, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	w, ok := r.windows[dedupKey]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := w
	return &cp, nil
}

func (r *fakeOOMRepo) ListWindows(_ context.Context) ([]store.OOMDumpWindow, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]store.OOMDumpWindow, 0, len(r.windows))
	for _, w := range r.windows {
		out = append(out, w)
	}
	return out, nil
}

func (r *fakeOOMRepo) UpsertWindow(_ context.Context, win *store.OOMDumpWindow) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *win
	cp.DumpedAt = cp.DumpedAt.UTC().Truncate(time.Millisecond)
	r.windows[cp.DedupKey] = cp
	return nil
}

func (r *fakeOOMRepo) MarkWindowFailed(_ context.Context, dedupKey string, expectedDumpedAt time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.windows[dedupKey]
	if !ok || !w.DumpedAt.Equal(expectedDumpedAt.UTC().Truncate(time.Millisecond)) {
		return false, nil
	}
	w.Failed = true
	r.windows[dedupKey] = w
	return true, nil
}

func (r *fakeOOMRepo) DeleteExpiredWindows(_ context.Context, dumpedBefore time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for k, w := range r.windows {
		if w.DumpedAt.Before(dumpedBefore) {
			delete(r.windows, k)
			n++
		}
	}
	return n, nil
}

type fakeAuditRepo struct {
	mu       sync.RWMutex
	platform []store.AuditPlatformLog
	host     []store.AuditHostLog
	agent    []store.AuditAgentLog
}

func (r *fakeAuditRepo) AppendPlatformLog(_ context.Context, entry store.AuditPlatformLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry.Kind = strings.ToLower(strings.TrimSpace(entry.Kind))
	r.platform = append([]store.AuditPlatformLog{entry}, r.platform...)
	return nil
}

func (r *fakeAuditRepo) AppendPlatformLogsBatch(_ context.Context, entries []store.AuditPlatformLog) (int, error) {
	for _, entry := range entries {
		_ = r.AppendPlatformLog(context.Background(), entry)
	}
	return len(entries), nil
}

func (r *fakeAuditRepo) ListPlatformLogs(_ context.Context, filter store.AuditPlatformFilter) ([]store.AuditPlatformLog, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	filtered := make([]store.AuditPlatformLog, 0)
	for _, e := range r.platform {
		if filter.UserID != "" && e.UserID != filter.UserID {
			continue
		}
		if filter.Actor != "" && e.Actor != filter.Actor {
			continue
		}
		if filter.Cluster != "" && e.Cluster != filter.Cluster {
			continue
		}
		if filter.Method != "" && !strings.EqualFold(e.Method, filter.Method) {
			continue
		}
		if filter.Kind != "" && e.Kind != strings.ToLower(strings.TrimSpace(filter.Kind)) {
			continue
		}
		if filter.Keyword != "" && !strings.Contains(strings.ToLower(e.Path+e.Action+e.Actor), strings.ToLower(filter.Keyword)) {
			continue
		}
		filtered = append(filtered, e)
	}
	p, ps := filter.Page, filter.PageSize
	if p < 1 {
		p = 1
	}
	if ps < 1 {
		ps = 50
	}
	start := (p - 1) * ps
	if start >= len(filtered) {
		return []store.AuditPlatformLog{}, len(filtered), nil
	}
	end := start + ps
	if end > len(filtered) {
		end = len(filtered)
	}
	return filtered[start:end], len(filtered), nil
}

func (r *fakeAuditRepo) PrunePlatformLogsBefore(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := make([]store.AuditPlatformLog, 0, len(r.platform))
	var deleted int64
	for _, e := range r.platform {
		if !e.Ts.IsZero() && e.Ts.Before(before) {
			deleted++
			continue
		}
		kept = append(kept, e)
	}
	r.platform = kept
	return deleted, nil
}

func (r *fakeAuditRepo) AppendHostLog(_ context.Context, entry store.AuditHostLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry.Actor = strings.ToLower(strings.TrimSpace(entry.Actor))
	r.host = append([]store.AuditHostLog{entry}, r.host...)
	return nil
}

func (r *fakeAuditRepo) AppendHostLogsBatch(_ context.Context, entries []store.AuditHostLog) (int, error) {
	for _, entry := range entries {
		_ = r.AppendHostLog(context.Background(), entry)
	}
	return len(entries), nil
}

func (r *fakeAuditRepo) ListHostLogs(_ context.Context, filter store.AuditHostFilter) ([]store.AuditHostLog, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	filtered := make([]store.AuditHostLog, 0)
	for _, e := range r.host {
		if filter.UserID != "" && e.UserID != filter.UserID {
			continue
		}
		if filter.HostID != "" && e.HostID != filter.HostID {
			continue
		}
		if filter.Actor != "" && e.Actor != strings.ToLower(strings.TrimSpace(filter.Actor)) {
			continue
		}
		if filter.RiskLevel != "" && e.RiskLevel != filter.RiskLevel {
			continue
		}
		if filter.Keyword != "" && !strings.Contains(strings.ToLower(e.Command+e.HostName+e.Actor), strings.ToLower(filter.Keyword)) {
			continue
		}
		filtered = append(filtered, e)
	}
	return filtered, len(filtered), nil
}

func (r *fakeAuditRepo) CountHostLogsSummary(_ context.Context, since time.Time) (int, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	total, highRisk := 0, 0
	for _, e := range r.host {
		if !since.IsZero() && e.Ts.Before(since) {
			continue
		}
		total++
		if e.RiskLevel == "high_risk_blocked" || e.RiskLevel == "high_risk_confirmed" || e.RiskLevel == "warning" {
			highRisk++
		}
	}
	return total, highRisk, nil
}

func (r *fakeAuditRepo) PruneHostLogsBefore(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := make([]store.AuditHostLog, 0, len(r.host))
	var deleted int64
	for _, e := range r.host {
		if !e.Ts.IsZero() && e.Ts.Before(before) {
			deleted++
			continue
		}
		kept = append(kept, e)
	}
	r.host = kept
	return deleted, nil
}

func (r *fakeAuditRepo) AppendAgentLog(_ context.Context, entry store.AuditAgentLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agent = append([]store.AuditAgentLog{entry}, r.agent...)
	return nil
}

func (r *fakeAuditRepo) AppendAgentLogsBatch(_ context.Context, entries []store.AuditAgentLog) (int, error) {
	for _, entry := range entries {
		_ = r.AppendAgentLog(context.Background(), entry)
	}
	return len(entries), nil
}

func (r *fakeAuditRepo) ListAgentLogs(_ context.Context, _ store.AuditAgentFilter) ([]store.AuditAgentLog, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]store.AuditAgentLog(nil), r.agent...), len(r.agent), nil
}

func (r *fakeAuditRepo) PruneAgentLogsBefore(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := make([]store.AuditAgentLog, 0, len(r.agent))
	var deleted int64
	for _, e := range r.agent {
		if !e.Ts.IsZero() && e.Ts.Before(before) {
			deleted++
			continue
		}
		kept = append(kept, e)
	}
	r.agent = kept
	return deleted, nil
}

type haTestHarness struct {
	rt     *HARuntime
	mr     *miniredis.Miniredis
	kv     *fakeKVRepo
	hosts  *fakeHostRepo
	alerts *fakeAlertRepo
	oom    *fakeOOMRepo
	audit  *fakeAuditRepo
}

func newHATestHarness(t *testing.T, podName string, haEnabled bool) *haTestHarness {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	cipher, err := store.NewSecretCipher("ha-migration-test-key")
	if err != nil {
		t.Fatalf("NewSecretCipher: %v", err)
	}
	kv := newFakeKVRepo()
	hosts := newFakeHostRepo(cipher)
	alerts := newFakeAlertRepo()
	oom := newFakeOOMRepo()
	audit := &fakeAuditRepo{}
	rt := &HARuntime{
		Redis:     rs,
		Cipher:    cipher,
		KV:        kv,
		Hosts:     hosts,
		Alerts:    alerts,
		OOM:       oom,
		Audit:     audit,
		PodName:   podName,
		HAEnabled: haEnabled,
	}
	prev := GetHARuntime()
	SetHARuntime(rt)
	t.Cleanup(func() {
		SetHARuntime(prev)
		_ = rs.Close()
	})
	return &haTestHarness{rt: rt, mr: mr, kv: kv, hosts: hosts, alerts: alerts, oom: oom, audit: audit}
}

// ===== Tests =====

func TestHAStore_HostStoreSqlmockEncV2AndNoMasterKey(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := store.NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := store.NewSecretCipher("sqlmock-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	mr := miniredis.RunT(t)
	rs := store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 2*time.Second)
	defer rs.Close()

	prev := GetHARuntime()
	SetHARuntime(&HARuntime{
		Postgres:  pg,
		Redis:     rs,
		Cipher:    cipher,
		Hosts:     store.NewPostgresHostRepo(pg, cipher),
		PodName:   "pod-a",
		HAEnabled: true,
	})
	defer SetHARuntime(prev)

	mock.ExpectQuery("SELECT c.id, c.name, c.username, c.auth_type, c.password_enc").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "username", "auth_type", "password_enc", "private_key_enc", "passphrase_enc", "description", "created_at", "updated_at", "host_count"}))
	mock.ExpectQuery("SELECT id, name, ip, port, host_group").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "ip", "port", "host_group", "tags_json", "description", "k8s_node_name", "auth_mode", "credential_id", "username", "auth_type", "password_enc", "private_key_enc", "passphrase_enc", "status", "last_checked_at", "latency_ms", "error_msg", "system_info_json", "version", "created_at", "updated_at"}))
	mock.ExpectQuery("SELECT id, name, category, command, description").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "category", "command", "description", "built_in", "created_at"}))

	dir := t.TempDir()
	hostsFile := filepath.Join(dir, "hosts.json")
	hs, err := NewHostStore(hostsFile)
	if err != nil {
		t.Fatalf("NewHostStore HA failed: %v", err)
	}
	defer hs.UnregisterHA()

	if _, err := os.Stat(filepath.Join(dir, ".host_master_key")); !os.IsNotExist(err) {
		t.Fatalf("HA mode must NOT create .host_master_key on disk")
	}

	ps := rs.Subscribe(context.Background(), store.RedisChannelInvalidate)
	defer ps.Close()
	_, _ = ps.Receive(context.Background())

	mock.ExpectExec("INSERT INTO host_credentials").
		WithArgs(sqlmock.AnyArg(), "ssh-root", "root", "password", encV2SqlMatcher{}, "", "", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	created, err := hs.CreateCredential(HostCredential{
		Name:     "ssh-root",
		Username: "root",
		AuthType: "password",
		Password: "super-secret-password",
	})
	if err != nil {
		t.Fatalf("CreateCredential failed: %v", err)
	}
	if !created.HasSecret || created.Password != "" {
		t.Fatalf("expected masked response, got %+v", created)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock unmet expectations: %v", err)
	}

	select {
	case msg := <-ps.Channel():
		if !strings.Contains(msg.Payload, `"topic":"hosts"`) {
			t.Fatalf("expected hosts invalidation publish, got %q", msg.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hosts invalidation publish")
	}
}

type encV2SqlMatcher struct{}

func (encV2SqlMatcher) Match(v driver.Value) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(s, "enc:v2:")
}

func TestHAStore_CacheSyncAllTopicsAndSenderSkip(t *testing.T) {
	h := newHATestHarness(t, "pod-a", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Prepare stores on replica A
	dir := t.TempDir()
	hostStore, err := NewHostStore(filepath.Join(dir, "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer hostStore.UnregisterHA()
	savedHosts := Hosts
	Hosts = hostStore
	defer func() { Hosts = savedHosts }()

	notifierStore, err := NewNotifierStore(filepath.Join(dir, "notifiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer notifierStore.UnregisterHA()
	savedNotifier := NotifyStore
	NotifyStore = notifierStore
	defer func() { NotifyStore = savedNotifier }()

	silenceStore, err := NewSilenceStore(filepath.Join(dir, "silences.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer silenceStore.UnregisterHA()

	viewsMgr := NewLogSavedViewsManager(filepath.Join(dir, "views.json"))
	defer viewsMgr.UnregisterHA()

	apmStore := NewApmDatasourceStore(nil, "default", filepath.Join(dir, "apm.json"))
	defer apmStore.UnregisterHA()
	var apmChanges int32
	apmStore.OnChange(func() { atomic.AddInt32(&apmChanges, 1) })

	slaMgr := NewSLASettingsManager(&config.AppConfig{}, filepath.Join(dir, "sla.json"))
	defer slaMgr.UnregisterHA()
	var slaChanges int32
	slaMgr.OnChange(func(_ MonitorSLASettings) { atomic.AddInt32(&slaChanges, 1) })

	savedDumpCfg := config.GetDumpConfig()
	savedMinIO := MinIO
	defer func() {
		config.ApplyDumpConfigFromStore(savedDumpCfg)
		MinIO = savedMinIO
	}()
	config.InitDumpConfigFromYaml(&config.DumpYamlConfig{DumpPath: "/dumps", RetentionDays: 30})

	// Test ClickHouse SLO reload
	ch := &ClickHouseService{config: &config.AppConfig{}}
	savedCH := GetClickHouse()
	SetClickHouse(ch)
	sloConfigMu.Lock()
	sloConfigLoaded = false
	sloConfigMu.Unlock()
	defer func() {
		SetClickHouse(savedCH)
		sloConfigMu.Lock()
		sloConfigLoaded = false
		sloConfigMu.Unlock()
	}()

	// Start registered HA cache sync (non-blocking)
	StartHACacheSyncIfRegistered(ctx)

	// 1. Same-sender echo must be ignored
	_ = h.hosts.UpsertCredential(ctx, &store.HostCredential{ID: "hc-echo", Name: "echo", Username: "root", AuthType: "password", Password: "p"})
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "hosts", "sender": "pod-a"})
	time.Sleep(100 * time.Millisecond)
	if len(hostStore.ListCredentials()) != 0 {
		t.Fatalf("self-originated invalidation from pod-a must be skipped")
	}

	// 2. Remote sender ("pod-b") invalidations reload all stores
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "hosts", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "hosts reload", func() bool {
		return len(hostStore.ListCredentials()) == 1
	})

	_ = h.alerts.UpsertNotifier(ctx, &store.NotifierEntry{ID: "n-1", Type: "wechat", URL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=remote"})
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "notifiers", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "notifiers reload", func() bool {
		return len(notifierStore.List()) == 1
	})

	_ = h.alerts.UpsertSilence(ctx, &store.AlertSilenceRecord{
		ID:       "sil-1",
		Matchers: []store.AlertLabelMatcher{{Name: "alertname", Value: "HighCPU", IsEqual: true}},
		StartsAt: time.Now().Add(-time.Minute),
		EndsAt:   time.Now().Add(time.Hour),
	})
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "silences", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "silences reload", func() bool {
		return silenceStore.IsSilenced(map[string]string{"alertname": "HighCPU"}, time.Now())
	})

	_ = h.alerts.UpsertLogSavedView(ctx, &store.LogSavedViewRecord{
		ID: "v-1", Name: "Errors", Query: "status:error", TimeRange: "15m", ViewMode: "list", Columns: []string{"ts"},
	})
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "log_views", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "log_views reload", func() bool {
		views, _, _ := viewsMgr.List()
		return len(views) == len(builtinLogSavedViews)+1
	})

	encApmPW, _ := h.rt.Cipher.EncryptIfPlain("ch-pass-remote")
	_, _ = h.kv.Set(ctx, store.PlatformKVKeyApmDatasources, `{"default":{"clickhouseAddr":"10.0.0.5:9000","clickhousePassword":"`+encApmPW+`"}}`, "pod-b")
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "apm_datasources", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "apm_datasources reload + OnChange", func() bool {
		return atomic.LoadInt32(&apmChanges) >= 1 && apmStore.Resolve("TST-1", nil).Entry.ClickHousePassword == "ch-pass-remote"
	})

	_, _ = h.kv.Set(ctx, store.PlatformKVKeyMonitorSLASettings, `{"alert_enabled":true,"check_interval_seconds":45}`, "pod-b")
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "sla_settings", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "sla_settings reload + OnChange", func() bool {
		return atomic.LoadInt32(&slaChanges) >= 1 && slaMgr.Get().CheckIntervalSeconds == 45
	})

	_, _ = h.kv.Set(ctx, store.PlatformKVKeyMonitorSLO, `{"default_slo":0.995,"domain_slos":{"api.example.com":0.9995}}`, "pod-b")
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "monitor_slo", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "monitor_slo reload", func() bool {
		cfg := ch.GetSLOConfig()
		return cfg.DefaultSLO == 0.995 && cfg.DomainSLOs["api.example.com"] == 0.9995
	})

	encMinioSK, _ := h.rt.Cipher.EncryptIfPlain("minio-secret-remote")
	_, _ = h.kv.Set(ctx, store.PlatformKVKeyDumpConfig, `{"minio":{"endpoint":"","access_key_id":"ak","secret_access_key":"`+encMinioSK+`","bucket_name":"dumps-ha"},"dump_path":"/ha-dumps","retention_days":14}`, "pod-b")
	_ = h.rt.Redis.Publish(ctx, store.RedisChannelInvalidate, map[string]string{"topic": "dump_config", "sender": "pod-b"})
	waitCondition(t, 2*time.Second, "dump_config reload", func() bool {
		dc := config.GetDumpConfig()
		return dc.DumpPath == "/ha-dumps" && dc.RetentionDays == 14 && dc.MinIO.SecretAccessKey == "minio-secret-remote"
	})

	// Local UpdateDumpConfig writes KV & decrypts on loadDumpConfigFromHA
	config.UpdateDumpConfig(&config.DumpConfig{
		MinIO:         config.MinIOConfig{Endpoint: "", AccessKeyID: "ak2", SecretAccessKey: "new-secret", BucketName: "b2"},
		DumpPath:      "/dumps2",
		RetentionDays: 7,
	})
	kvEntry, err := h.kv.Get(ctx, store.PlatformKVKeyDumpConfig)
	if err != nil || !strings.Contains(kvEntry.Value, "enc:v2:") {
		t.Fatalf("expected encrypted SecretAccessKey in dump_config KV, got %+v err=%v", kvEntry, err)
	}
}

func TestHAStore_ApmEncryptionAndPlatformHostAudit(t *testing.T) {
	h := newHATestHarness(t, "pod-a", true)
	ctx := context.Background()

	apmStore := NewApmDatasourceStore(nil, "default", filepath.Join(t.TempDir(), "apm.json"))
	defer apmStore.UnregisterHA()
	if err := apmStore.Upsert(UpsertApmDatasourceInput{
		Scope:              "cluster",
		Cluster:            "TST-1",
		ClickHouseAddr:     "10.0.0.10:9000",
		ClickHousePassword: "secret-ch-password",
	}); err != nil {
		t.Fatalf("Apm Upsert failed: %v", err)
	}
	kvEntry, err := h.kv.Get(ctx, store.PlatformKVKeyApmDatasources)
	if err != nil || !strings.Contains(kvEntry.Value, "enc:v2:") || strings.Contains(kvEntry.Value, "secret-ch-password") {
		t.Fatalf("APM KV entry must encrypt ClickHousePassword with enc:v2:, got %+v err=%v", kvEntry, err)
	}

	// Fresh store decrypts seamlessly
	apmStore2 := NewApmDatasourceStore(nil, "default", filepath.Join(t.TempDir(), "apm2.json"))
	defer apmStore2.UnregisterHA()
	if got := apmStore2.Resolve("TST-1", nil).Entry.ClickHousePassword; got != "secret-ch-password" {
		t.Fatalf("decrypted password = %q, want secret-ch-password", got)
	}

	// PlatformAuditLog ListWithFilter & ListWithUserFilter
	pa := NewPlatformAuditLog("")
	pa.Append(PlatformAuditEntry{UserID: "u-1", Actor: "alice", Cluster: "TST-1", Method: "POST", Path: "/api/k8s/scale", Action: "scale"})
	pa.Append(PlatformAuditEntry{UserID: "u-2", Actor: "bob", Cluster: "qatest", Method: "DELETE", Path: "/api/k8s/pod", Action: "delete"})
	total, items := pa.ListWithFilter(store.AuditPlatformFilter{Actor: "alice", Cluster: "TST-1"})
	if total != 1 || len(items) != 1 || items[0].Actor != "alice" {
		t.Fatalf("PlatformAudit ListWithFilter unexpected: total=%d items=%+v", total, items)
	}
	totalU, itemsU := pa.ListWithUserFilter("u-2", store.AuditPlatformFilter{})
	if totalU != 1 || len(itemsU) != 1 || itemsU[0].UserID != "u-2" {
		t.Fatalf("PlatformAudit ListWithUserFilter unexpected: total=%d items=%+v", totalU, itemsU)
	}

	// HostAuditLog ListWithFilter & ListWithUserFilter
	ha := NewHostAuditLog("")
	ha.Append(HostAuditEntry{UserID: "u-1", Actor: "alice", HostID: "h-1", HostName: "web-1", HostIP: "10.0.0.1", SSHUser: "root", Action: "exec", Command: "top", RiskLevel: "normal"})
	ha.Append(HostAuditEntry{UserID: "u-2", Actor: "bob", HostID: "h-1", HostName: "web-1", HostIP: "10.0.0.1", SSHUser: "root", Action: "exec", Command: "rm -rf /tmp/x", RiskLevel: "high"})
	hTotal, hItems := ha.ListWithUserFilter("u-2", store.AuditHostFilter{HostID: "h-1"})
	if hTotal != 1 || len(hItems) != 1 || hItems[0].Actor != "bob" {
		t.Fatalf("HostAudit ListWithUserFilter unexpected: total=%d items=%+v", hTotal, hItems)
	}
}

func TestHAStore_OOMDumpRecordsCancelLockAndDedupPrecision(t *testing.T) {
	h := newHATestHarness(t, "pod-a", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Setup global OOMDump on pod-a and start HA sync listener
	savedOOM := OOMDump
	defer func() { OOMDump = savedOOM }()
	startedCh := make(chan struct{})
	canceledCh := make(chan struct{})
	InitOOMDumpService()
	OOMDump.k8sClientFn = func(_ string) (kubernetes.Interface, error) {
		return k8sfake.NewSimpleClientset(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "app-pod", Namespace: "prod", UID: "uid-123"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:v1"}}},
		}), nil
	}
	OOMDump.captureDumpFn = func(dumpCtx context.Context, _ string, _ *model.DumpRecord, _, _ string) (int64, error) {
		close(startedCh)
		<-dumpCtx.Done()
		close(canceledCh)
		return 0, dumpCtx.Err()
	}
	StartHACacheSyncIfRegistered(ctx)

	resp, err := OOMDump.TriggerDump(context.Background(), "TST-1", &model.TriggerDumpRequest{
		Namespace: "prod",
		PodName:   "app-pod",
		DumpType:  model.DumpTypeManual,
	})
	if err != nil {
		t.Fatalf("TriggerDump failed: %v", err)
	}
	<-startedCh

	// Record exists in MySQL with owner_pod="pod-a" and non-nil heartbeat_at
	dbRec, err := h.oom.GetRecord(ctx, resp.DumpID)
	if err != nil || dbRec.OwnerPod != "pod-a" || dbRec.HeartbeatAt == nil {
		t.Fatalf("expected MySQL record with owner_pod=pod-a & heartbeat, got %+v err=%v", dbRec, err)
	}

	// Simulate Replica B querying HasActiveDump & issuing cross-pod CancelDump
	followerOOM := &OOMDumpService{records: map[string]*model.DumpRecord{}, cancels: map[string]context.CancelFunc{}}
	if !followerOOM.HasActiveDump("prod", "app-pod") {
		t.Fatal("Follower HasActiveDump must see active dump in rt.OOM")
	}
	followerRT := *h.rt
	followerRT.PodName = "pod-b"
	SetHARuntime(&followerRT)
	ok, err := followerOOM.CancelDump(ctx, resp.DumpID)
	SetHARuntime(h.rt)
	if err != nil || !ok {
		t.Fatalf("Follower CancelDump failed: ok=%v err=%v", ok, err)
	}
	select {
	case <-canceledCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cross-pod OOM cancel signal to abort local capture")
	}
	OOMDump.waitExecForTest()

	finalRec, _ := h.oom.GetRecord(ctx, resp.DumpID)
	if finalRec.Status != string(model.DumpStatusFailed) {
		t.Fatalf("expected failed status after cancel, got %s", finalRec.Status)
	}

	// Distributed Redis Lock / HookSeen / PendingRestart / ReclaimStale
	gotLock, err := AcquireOOMDeployLock(ctx, "TST-1", "prod", "web", "pod-a", 30*time.Second)
	if err != nil || !gotLock {
		t.Fatalf("AcquireOOMDeployLock: %v %v", gotLock, err)
	}
	gotLock2, err := AcquireOOMDeployLock(ctx, "TST-1", "prod", "web", "pod-b", 30*time.Second)
	if err != nil || gotLock2 {
		t.Fatalf("competing lock must fail: %v %v", gotLock2, err)
	}
	_, _ = ReleaseOOMDeployLock(ctx, "TST-1", "prod", "web", "pod-a")

	claim1, _ := ClaimOOMHookPodUID(ctx, "uid-1", time.Minute)
	claim2, _ := ClaimOOMHookPodUID(ctx, "uid-1", time.Minute)
	if !claim1 || claim2 {
		t.Fatalf("ClaimOOMHookPodUID must allow exactly once: claim1=%v claim2=%v", claim1, claim2)
	}
	_ = SetOOMPendingRestart(ctx, "TST-1", "prod", "web", "pending-token", time.Minute)
	if val, found, err := GetOOMPendingRestart(ctx, "TST-1", "prod", "web"); err != nil || !found || val != "pending-token" {
		t.Fatalf("GetOOMPendingRestart unexpected: val=%q found=%v err=%v", val, found, err)
	}
	_ = ClearOOMPendingRestart(ctx, "TST-1", "prod", "web")
	staleTime := time.Now().UTC().Add(-5 * time.Minute)
	_ = h.oom.CreateRecord(ctx, &store.OOMDumpRecord{ID: "stale-1", Namespace: "prod", PodName: "dead", Status: "dumping", HeartbeatAt: &staleTime, CreatedAt: staleTime})
	reclaimed, err := ReclaimStaleOOMRecords(ctx, 90*time.Second)
	if err != nil || reclaimed != 1 {
		t.Fatalf("ReclaimStaleOOMRecords = (%d, %v), want 1", reclaimed, err)
	}

	// Verify DumpDeduplicator millisecond DATETIME(3) exact match with go-sqlmock + MySQLOOMRepo
	db, sqlMock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := store.NewPostgresStoreFromDB(db, 5*time.Second)
	h.rt.OOM = store.NewPostgresOOMRepo(pg)
	sqlMock.ExpectQuery("SELECT dedup_key, dumped_at").WillReturnRows(sqlmock.NewRows([]string{"dedup_key", "dumped_at", "image", "failed", "updated_at"}))
	dedup := NewDumpDeduplicator(24*time.Hour, "")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "prod"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "web:v1"}}},
	}
	entry := &OOMLogEntry{Namespace: "prod", PodName: "web-1", Container: "app"}

	sqlMock.ExpectExec("INSERT INTO oom_dump_windows").
		WithArgs("prod/pod/web-1", sqlmock.AnyArg(), "app=web:v1", false, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	tok := dedup.RecordDump(pod, entry)
	if !tok.Equal(tok.Truncate(time.Millisecond)) {
		t.Fatalf("RecordDump token must be truncated to millisecond for MySQL DATETIME(3), got %v", tok)
	}

	sqlMock.ExpectExec("UPDATE oom_dump_windows SET failed = TRUE").
		WithArgs(sqlmock.AnyArg(), "prod/pod/web-1", tok.UTC()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	dedup.MarkFailed(pod, entry, tok)
	if err := sqlMock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock dedup expectations failed: %v", err)
	}
}

func TestHAStore_AlertQueueIngestConsumerAndFollowerResolve(t *testing.T) {
	h := newHATestHarness(t, "leader-pod", true)
	gin.SetMode(gin.TestMode)

	var webhookHits int32
	robotURL := withMockWebhookServer(t, func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&webhookHits, 1)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})

	// Seed pre-existing alert in rt.Alerts to verify startup snapshot hydration
	seedAlert := template.Alert{
		Status:      "firing",
		Labels:      template.KV{"alertname": "SeededDiskFull", "severity": "critical"},
		Fingerprint: "fp-seed",
		StartsAt:    time.Now().Add(-time.Minute),
	}
	seedJSON, _ := jsonMarshalHelper(seedAlert)
	_ = h.alerts.ReplaceAlertStatesSnapshot(context.Background(), []store.AlertStateRecord{{
		Fingerprint: "am:fp-seed",
		AlertJSON:   seedJSON,
		FirstSeen:   time.Now().Add(-time.Minute),
		Notified:    true,
	}}, []store.AlertCycleSetRecord{{
		SourceKey:    "nginx_sla",
		Fingerprints: []string{"am:fp-seed"},
	}})

	savedPipe, savedNS := AlertPipe, NotifyStore
	NotifyStore = nil
	defer func() {
		if AlertPipe != nil {
			AlertPipe.Stop()
		}
		AlertPipe = savedPipe
		NotifyStore = savedNS
	}()

	cfg := &config.AppConfig{
		AlertPipeline: config.AlertPipelineConfig{
			RepeatInterval: "10m",
		},
	}
	if err := InitAlertPipeline(cfg); err != nil {
		t.Fatalf("InitAlertPipeline failed: %v", err)
	}

	// Follower /webhook-alert enqueues to Redis instead of mutating local pipeline / sending webhook
	payload := `{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"HighLatency","severity":"warning","instance":"10.0.0.2"},"fingerprint":"fp-new","startsAt":"2026-11-23T00:00:00Z"}]}`
	router := gin.New()
	notifiers := map[string][]string{"wechat": {robotURL}}
	router.POST("/webhook-alert", GinAlertHandler(notifiers, []string{"wechat"}, cfg))
	req := httptest.NewRequest(http.MethodPost, "/webhook-alert", bytes.NewBufferString(payload))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || atomic.LoadInt32(&webhookHits) != 0 {
		t.Fatalf("HA ingest should enqueue without immediate delivery: code=%d hits=%d", rec.Code, webhookHits)
	}
	if slen, _ := h.rt.Redis.Client().XLen(context.Background(), store.RedisKeyAlertIngestStream).Result(); slen != 1 {
		t.Fatalf("expected stream len 1, got %d", slen)
	}

	mgr := NewHALeaderManager(cfg, nil, HALeaderHooks{})
	mgr.isLeader.Store(true)
	mgr.currentEpoch.Store(1)
	SetHALeader(mgr)
	defer SetHALeader(nil)

	// Start Leader consumer + cache sync (blocking consumer runs in goroutine)
	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	StartHACacheSyncIfRegistered(leaderCtx)
	go StartAlertQueueConsumerIfRegistered(leaderCtx, notifiers, cfg)

	// Wait until queued alert is delivered
	waitCondition(t, 3*time.Second, "leader queue consumer delivery", func() bool {
		return atomic.LoadInt32(&webhookHits) == 1 && len(AlertPipe.ActiveAlerts()) >= 2
	})

	// Test Follower resolve propagating to Leader via RedisChannelInvalidate
	mgr.isLeader.Store(false)
	alertQueueConsumerActive.Store(0) // temporarily inspect as follower call
	if ok := AlertPipe.ResolveByKey("fp-new"); !ok {
		t.Fatal("Follower ResolveByKey(fp-new) failed")
	}
	mgr.isLeader.Store(true)
	alertQueueConsumerActive.Store(1)

	// Cancel leaderCtx and verify final snapshot checkpoint + clean goroutine shutdown before Redis closes
	prevCalls := atomic.LoadInt32(&h.alerts.replaceCalls)
	leaderCancel()
	waitCondition(t, 3*time.Second, "leader shutdown snapshot flush", func() bool {
		return atomic.LoadInt32(&h.alerts.replaceCalls) > prevCalls && alertQueueConsumerActive.Load() == 0
	})
}

func jsonMarshalHelper(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

var _ = errors.Is
