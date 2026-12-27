package service

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// memMarketRepo 实现完整 store.MarketRepository，供服务单元测试复用。
type memMarketRepo struct {
	mu             sync.Mutex
	apps           map[string]store.MarketApp
	charts         map[string]store.MarketChartVersion
	images         map[string]store.MarketImageArtifact
	bundles        map[string]store.MarketUploadBundle
	sessions       map[string]store.MarketUploadSession
	registries     map[string]store.ClusterRegistry
	syncRecs       map[string]store.MarketImageSyncRecord
	bindings       map[string]store.MarketReleaseBinding
	tasks          map[string]store.MarketReleaseTask
	stackInstances map[string]store.MarketStackInstance
	stackSteps     map[string]store.MarketStackStepRun
	hbCalls        int
	reclaimCalls   int
	reclaimErr     error
}

func newMemMarketRepo() *memMarketRepo {
	return &memMarketRepo{
		apps:           make(map[string]store.MarketApp),
		charts:         make(map[string]store.MarketChartVersion),
		images:         make(map[string]store.MarketImageArtifact),
		bundles:        make(map[string]store.MarketUploadBundle),
		sessions:       make(map[string]store.MarketUploadSession),
		registries:     make(map[string]store.ClusterRegistry),
		syncRecs:       make(map[string]store.MarketImageSyncRecord),
		bindings:       make(map[string]store.MarketReleaseBinding),
		tasks:          make(map[string]store.MarketReleaseTask),
		stackInstances: make(map[string]store.MarketStackInstance),
		stackSteps:     make(map[string]store.MarketStackStepRun),
	}
}

func normMemVariant(v string) string {
	s := strings.TrimSpace(v)
	if s == "" {
		return "default"
	}
	return s
}

func (r *memMarketRepo) ListApps(_ context.Context, f store.MarketAppFilter) ([]store.MarketApp, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketApp, 0)
	for _, a := range r.apps {
		if f.Category != "" && a.Category != f.Category {
			continue
		}
		if f.Keyword != "" && !strings.Contains(strings.ToLower(a.Name+a.DisplayName+a.Slug), strings.ToLower(f.Keyword)) {
			continue
		}
		out = append(out, a)
	}
	return out, len(out), nil
}

func (r *memMarketRepo) GetApp(_ context.Context, id string) (*store.MarketApp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &a, nil
}

func (r *memMarketRepo) GetAppBySlug(_ context.Context, slug string) (*store.MarketApp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.apps {
		if a.Slug == slug || a.Name == slug {
			cp := a
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memMarketRepo) UpsertApp(_ context.Context, app *store.MarketApp) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if app.ID == "" {
		app.ID = "app_mem"
	}
	if strings.TrimSpace(app.RuntimeType) == "" {
		app.RuntimeType = "k8s"
	}
	if app.CreatedAt.IsZero() {
		app.CreatedAt = now
	}
	app.UpdatedAt = now
	r.apps[app.ID] = *app
	return nil
}

func (r *memMarketRepo) DeleteApp(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.apps[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.apps, id)
	for cid, cv := range r.charts {
		if cv.AppID == id {
			delete(r.charts, cid)
		}
	}
	for iid, img := range r.images {
		if img.AppID == id {
			delete(r.images, iid)
		}
	}
	return nil
}

func (r *memMarketRepo) ListChartVersions(_ context.Context, appID string) ([]store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketChartVersion, 0)
	for _, cv := range r.charts {
		if cv.AppID == appID {
			cv.Variant = normMemVariant(cv.Variant)
			out = append(out, cv)
		}
	}
	return out, nil
}

func (r *memMarketRepo) GetChartVersion(_ context.Context, id string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cv, ok := r.charts[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cv.Variant = normMemVariant(cv.Variant)
	return &cv, nil
}

func (r *memMarketRepo) GetChartVersionByAppAndVersion(_ context.Context, appID, version string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matches []store.MarketChartVersion
	for _, cv := range r.charts {
		if cv.AppID == appID && cv.Version == version {
			cv.Variant = normMemVariant(cv.Variant)
			matches = append(matches, cv)
		}
	}
	if len(matches) == 0 {
		return nil, store.ErrNotFound
	}
	sort.Slice(matches, func(i, j int) bool {
		if (matches[i].Variant == "default") != (matches[j].Variant == "default") {
			return matches[i].Variant == "default"
		}
		if matches[i].Variant != matches[j].Variant {
			return matches[i].Variant < matches[j].Variant
		}
		return matches[i].ID < matches[j].ID
	})
	cp := matches[0]
	return &cp, nil
}

func (r *memMarketRepo) GetChartVersionByAppVersionVariant(_ context.Context, appID, version, variant string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := normMemVariant(variant)
	for _, cv := range r.charts {
		if cv.AppID == appID && cv.Version == version && normMemVariant(cv.Variant) == want {
			cv.Variant = normMemVariant(cv.Variant)
			cp := cv
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memMarketRepo) ListChartVersionsByAppAndVersion(_ context.Context, appID, version string) ([]store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketChartVersion, 0)
	for _, cv := range r.charts {
		if cv.AppID == appID && cv.Version == version {
			cv.Variant = normMemVariant(cv.Variant)
			out = append(out, cv)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Variant == "default") != (out[j].Variant == "default") {
			return out[i].Variant == "default"
		}
		if out[i].Variant != out[j].Variant {
			return out[i].Variant < out[j].Variant
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *memMarketRepo) UpsertChartVersion(_ context.Context, cv *store.MarketChartVersion) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if cv.ID == "" {
		cv.ID = "mcv_mem"
	}
	cv.Variant = normMemVariant(cv.Variant)
	if strings.TrimSpace(cv.PackageKind) == "" {
		cv.PackageKind = "helm"
	}
	if cv.CreatedAt.IsZero() {
		cv.CreatedAt = now
	}
	cv.UpdatedAt = now
	r.charts[cv.ID] = *cv
	return nil
}

func (r *memMarketRepo) DeleteChartVersion(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.charts, id)
	return nil
}

func (r *memMarketRepo) ListImageArtifacts(_ context.Context, chartVersionID string) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageArtifact, 0)
	for _, img := range r.images {
		if img.ChartVersionID == chartVersionID {
			out = append(out, img)
		}
	}
	return out, nil
}

func (r *memMarketRepo) GetImageArtifact(_ context.Context, id string) (*store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	img, ok := r.images[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := img
	return &cp, nil
}

func (r *memMarketRepo) UpsertImageArtifact(_ context.Context, art *store.MarketImageArtifact) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if art.ID == "" {
		art.ID = newMarketID("img_", 10)
	}
	if strings.TrimSpace(art.TarStatus) == "" {
		art.TarStatus = "stored"
	}
	if art.CreatedAt.IsZero() {
		art.CreatedAt = now
	}
	art.UpdatedAt = now
	r.images[art.ID] = *art
	return nil
}

func (r *memMarketRepo) DeleteImageArtifactsByChartVersion(_ context.Context, chartVersionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, img := range r.images {
		if img.ChartVersionID == chartVersionID {
			delete(r.images, id)
		}
	}
	return nil
}

func (r *memMarketRepo) ListUploadBundles(_ context.Context, _ int) ([]store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadBundle, 0, len(r.bundles))
	for _, b := range r.bundles {
		out = append(out, b)
	}
	return out, nil
}

func (r *memMarketRepo) GetUploadBundle(_ context.Context, id string) (*store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &b, nil
}

func (r *memMarketRepo) UpsertUploadBundle(_ context.Context, b *store.MarketUploadBundle) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	r.bundles[b.ID] = *b
	return nil
}

func (r *memMarketRepo) DeleteUploadBundle(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.bundles, id)
	return nil
}

func (r *memMarketRepo) ListUploadSessions(_ context.Context, status string, _ int) ([]store.MarketUploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadSession, 0)
	for _, s := range r.sessions {
		if status == "" || s.Status == status {
			out = append(out, s)
		}
	}
	return out, nil
}

func (r *memMarketRepo) ListExpiredUploadSessions(_ context.Context, now time.Time, limit int) ([]store.MarketUploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]store.MarketUploadSession, 0)
	for _, s := range r.sessions {
		if (s.Status == "active" || s.Status == "assembling") && s.ExpiresAt != nil && s.ExpiresAt.Before(now) {
			out = append(out, s)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (r *memMarketRepo) GetUploadSession(_ context.Context, id string) (*store.MarketUploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &s, nil
}

func (r *memMarketRepo) UpsertUploadSession(_ context.Context, s *store.MarketUploadSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	r.sessions[s.ID] = *s
	return nil
}

func (r *memMarketRepo) DeleteUploadSession(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, id)
	return nil
}

func (r *memMarketRepo) ListClusterRegistries(_ context.Context, cluster string) ([]store.ClusterRegistry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.ClusterRegistry, 0)
	for _, reg := range r.registries {
		if cluster == "" || reg.Cluster == cluster {
			out = append(out, reg)
		}
	}
	return out, nil
}

func (r *memMarketRepo) GetClusterRegistry(_ context.Context, id string) (*store.ClusterRegistry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	reg, ok := r.registries[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &reg, nil
}

func (r *memMarketRepo) GetDefaultClusterRegistry(_ context.Context, cluster string) (*store.ClusterRegistry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, reg := range r.registries {
		if reg.Cluster == cluster {
			cp := reg
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memMarketRepo) UpsertClusterRegistry(_ context.Context, reg *store.ClusterRegistry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg.ID == "" {
		reg.ID = newMarketID("reg_", 10)
	}
	reg.HasPassword = reg.Password != ""
	r.registries[reg.ID] = *reg
	return nil
}

func (r *memMarketRepo) UpdateClusterRegistryHealth(_ context.Context, id, status, lastError string, checkedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg, ok := r.registries[id]; ok {
		reg.Status, reg.LastError, reg.LastCheckedAt = status, lastError, &checkedAt
		r.registries[id] = reg
	}
	return nil
}

func (r *memMarketRepo) DeleteClusterRegistry(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.registries, id)
	return nil
}

func (r *memMarketRepo) ListImageSyncRecords(_ context.Context, chartVersionID, registryID string) ([]store.MarketImageSyncRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageSyncRecord, 0)
	for _, rec := range r.syncRecs {
		if (chartVersionID == "" || rec.ChartVersionID == chartVersionID) && (registryID == "" || rec.RegistryID == registryID) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (r *memMarketRepo) UpsertImageSyncRecord(_ context.Context, rec *store.MarketImageSyncRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec.ID == "" {
		rec.ID = newMarketID("msr_", 10)
	}
	r.syncRecs[rec.ID] = *rec
	return nil
}

func (r *memMarketRepo) ListReleaseBindings(_ context.Context, cluster, namespace string) ([]store.MarketReleaseBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketReleaseBinding, 0)
	for _, b := range r.bindings {
		if (cluster == "" || b.Cluster == cluster) && (namespace == "" || b.Namespace == namespace) {
			b.Variant = normMemVariant(b.Variant)
			out = append(out, b)
		}
	}
	return out, nil
}

func (r *memMarketRepo) GetReleaseBinding(_ context.Context, id string) (*store.MarketReleaseBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bindings[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	b.Variant = normMemVariant(b.Variant)
	return &b, nil
}

func (r *memMarketRepo) GetReleaseBindingByKey(_ context.Context, cluster, namespace, releaseName string) (*store.MarketReleaseBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bindings {
		if b.Cluster == cluster && b.Namespace == namespace && b.ReleaseName == releaseName {
			b.Variant = normMemVariant(b.Variant)
			cp := b
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memMarketRepo) UpsertReleaseBinding(_ context.Context, b *store.MarketReleaseBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.ID == "" {
		b.ID = newMarketID("mrb_", 10)
	}
	b.Variant = normMemVariant(b.Variant)
	b.UpdatedAt = time.Now().UTC()
	r.bindings[b.ID] = *b
	return nil
}

func (r *memMarketRepo) DeleteReleaseBinding(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.bindings, id)
	return nil
}

func (r *memMarketRepo) ListReleaseTasks(_ context.Context, cluster, namespace, releaseName string, limit int) ([]store.MarketReleaseTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketReleaseTask, 0)
	for _, t := range r.tasks {
		if (cluster == "" || t.Cluster == cluster) && (namespace == "" || t.Namespace == namespace) && (releaseName == "" || t.ReleaseName == releaseName) {
			out = append(out, t)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *memMarketRepo) GetReleaseTask(_ context.Context, id string) (*store.MarketReleaseTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tasks[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &t, nil
}

func (r *memMarketRepo) CreateReleaseTask(_ context.Context, t *store.MarketReleaseTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ex := range r.tasks {
		if ex.Cluster == t.Cluster && ex.Namespace == t.Namespace && ex.ReleaseName == t.ReleaseName && (ex.Status == "running" || ex.Status == "pending" || ex.Status == "queued") {
			return store.ErrConflict
		}
	}
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	r.tasks[t.ID] = *t
	return nil
}

func (r *memMarketRepo) UpdateReleaseTask(_ context.Context, t *store.MarketReleaseTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t.UpdatedAt = time.Now().UTC()
	r.tasks[t.ID] = *t
	return nil
}

func (r *memMarketRepo) TouchReleaseTaskHeartbeat(_ context.Context, id, ownerPod string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hbCalls++
	t, ok := r.tasks[id]
	if !ok {
		return store.ErrNotFound
	}
	if t.Status != "pending" && t.Status != "queued" && t.Status != "running" {
		return nil
	}
	if t.OwnerPod != "" && ownerPod != "" && t.OwnerPod != ownerPod {
		return nil
	}
	now := time.Now().UTC()
	if ownerPod != "" {
		t.OwnerPod = ownerPod
	}
	t.HeartbeatAt = &now
	t.UpdatedAt = now
	r.tasks[id] = t
	return nil
}

func (r *memMarketRepo) ReclaimStaleReleaseTasks(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reclaimCalls++
	if r.reclaimErr != nil {
		return 0, r.reclaimErr
	}
	var count int64
	now := time.Now().UTC()
	reclaimed := make(map[string]bool)
	for id, t := range r.tasks {
		if t.Status != "pending" && t.Status != "queued" && t.Status != "running" {
			continue
		}
		hb := t.CreatedAt
		if !t.UpdatedAt.IsZero() {
			hb = t.UpdatedAt
		}
		if t.HeartbeatAt != nil {
			hb = *t.HeartbeatAt
		}
		if hb.Before(staleBefore) {
			t.Status, t.ErrorText, t.FinishedAt, t.UpdatedAt = "failed", errMsg, &now, now
			r.tasks[id] = t
			reclaimed[id] = true
			count++
		}
	}
	if len(reclaimed) > 0 {
		for id, inst := range r.stackInstances {
			if reclaimed[inst.LastTaskID] && (inst.Status == "installing" || inst.Status == "upgrading") {
				inst.Status, inst.LastError, inst.UpdatedAt = "failed", errMsg, now
				r.stackInstances[id] = inst
			}
		}
		for id, step := range r.stackSteps {
			if reclaimed[step.TaskID] && step.Status == "running" {
				step.Status, step.ErrorText, step.FinishedAt, step.UpdatedAt = "failed", errMsg, &now, now
				r.stackSteps[id] = step
			}
		}
	}
	return count, nil
}

func (r *memMarketRepo) ReclaimStaleUninstallingStacks(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	now := time.Now().UTC()
	for id, inst := range r.stackInstances {
		if inst.Status == "uninstalling" && inst.UpdatedAt.Before(staleBefore) {
			inst.Status, inst.LastError, inst.UpdatedAt = "failed", errMsg, now
			r.stackInstances[id] = inst
			count++
		}
	}
	return count, nil
}

func (r *memMarketRepo) TouchUploadBundleHeartbeat(_ context.Context, id, ownerPod string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[id]
	if !ok {
		return store.ErrNotFound
	}
	if b.Status != "parsing" {
		return store.ErrNotFound
	}
	if b.OwnerPod != "" && ownerPod != "" && b.OwnerPod != ownerPod {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	if ownerPod != "" {
		b.OwnerPod = ownerPod
	}
	b.HeartbeatAt = &now
	b.UpdatedAt = now
	r.bundles[id] = b
	return nil
}

func (r *memMarketRepo) ReclaimStaleUploadBundles(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	now := time.Now().UTC()
	reclaimed := make(map[string]bool)
	for id, b := range r.bundles {
		if b.Status != "parsing" {
			continue
		}
		hb := b.CreatedAt
		if !b.UpdatedAt.IsZero() {
			hb = b.UpdatedAt
		}
		if b.HeartbeatAt != nil {
			hb = *b.HeartbeatAt
		}
		if hb.Before(staleBefore) {
			b.Status, b.ErrorText, b.CompletedAt, b.UpdatedAt = "failed", errMsg, &now, now
			r.bundles[id] = b
			reclaimed[id] = true
			count++
		}
	}
	if len(reclaimed) > 0 {
		for id, sess := range r.sessions {
			if reclaimed[sess.BundleID] && sess.Status == "assembling" {
				sess.Status, sess.ErrorText, sess.UpdatedAt = "failed", errMsg, now
				r.sessions[id] = sess
			}
		}
	}
	return count, nil
}

func (r *memMarketRepo) ListStackInstances(_ context.Context, cluster, namespace, appID string) ([]store.MarketStackInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketStackInstance, 0)
	for _, inst := range r.stackInstances {
		if (cluster == "" || inst.Cluster == cluster) &&
			(namespace == "" || inst.Namespace == namespace) &&
			(appID == "" || inst.AppID == appID) {
			out = append(out, inst)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *memMarketRepo) GetStackInstance(_ context.Context, id string) (*store.MarketStackInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inst, ok := r.stackInstances[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := inst
	return &cp, nil
}

func (r *memMarketRepo) GetStackInstanceByKey(_ context.Context, cluster, namespace, instanceName string) (*store.MarketStackInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, inst := range r.stackInstances {
		if inst.Cluster == cluster && inst.Namespace == namespace && inst.InstanceName == instanceName {
			cp := inst
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *memMarketRepo) UpsertStackInstance(_ context.Context, inst *store.MarketStackInstance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if inst == nil || strings.TrimSpace(inst.Cluster) == "" || strings.TrimSpace(inst.Namespace) == "" || strings.TrimSpace(inst.InstanceName) == "" || strings.TrimSpace(inst.AppID) == "" {
		return store.ErrValidation
	}
	for id, existing := range r.stackInstances {
		if existing.Cluster == inst.Cluster && existing.Namespace == inst.Namespace && existing.InstanceName == inst.InstanceName {
			inst.ID = id
			if inst.CreatedAt.IsZero() {
				inst.CreatedAt = existing.CreatedAt
			}
			break
		}
	}
	now := time.Now().UTC()
	if inst.ID == "" {
		inst.ID = newMarketID("msi_", 10)
	}
	if strings.TrimSpace(inst.Status) == "" {
		inst.Status = "installing"
	}
	if inst.CreatedAt.IsZero() {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	r.stackInstances[inst.ID] = *inst
	return nil
}

func (r *memMarketRepo) DeleteStackInstance(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.stackInstances[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.stackInstances, id)
	for stepID, step := range r.stackSteps {
		if step.InstanceID == id {
			delete(r.stackSteps, stepID)
		}
	}
	return nil
}

func (r *memMarketRepo) ListStackStepRuns(_ context.Context, instanceID string) ([]store.MarketStackStepRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketStackStepRun, 0)
	for _, step := range r.stackSteps {
		if step.InstanceID == instanceID {
			out = append(out, step)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StepOrder != out[j].StepOrder {
			return out[i].StepOrder < out[j].StepOrder
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *memMarketRepo) UpsertStackStepRun(_ context.Context, step *store.MarketStackStepRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if step == nil || strings.TrimSpace(step.InstanceID) == "" || strings.TrimSpace(step.StepID) == "" {
		return store.ErrValidation
	}
	for id, existing := range r.stackSteps {
		if existing.InstanceID == step.InstanceID && existing.StepID == step.StepID {
			step.ID = id
			if step.CreatedAt.IsZero() {
				step.CreatedAt = existing.CreatedAt
			}
			break
		}
	}
	now := time.Now().UTC()
	if step.ID == "" {
		step.ID = newMarketID("mssr_", 10)
	}
	if strings.TrimSpace(step.StepType) == "" {
		step.StepType = "helm"
	}
	if strings.TrimSpace(step.Status) == "" {
		step.Status = "pending"
	}
	if step.CreatedAt.IsZero() {
		step.CreatedAt = now
	}
	step.UpdatedAt = now
	r.stackSteps[step.ID] = *step
	return nil
}

func (r *memMarketRepo) DeleteStackStepRun(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.stackSteps[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.stackSteps, id)
	return nil
}

func (r *memMarketRepo) StartStackExecutionTx(_ context.Context, task *store.MarketReleaseTask, inst *store.MarketStackInstance, stepRuns []store.MarketStackStepRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if task == nil || inst == nil || strings.TrimSpace(task.Cluster) == "" || strings.TrimSpace(task.Namespace) == "" || strings.TrimSpace(task.ReleaseName) == "" || strings.TrimSpace(inst.InstanceName) == "" || strings.TrimSpace(inst.AppID) == "" {
		return store.ErrValidation
	}
	for _, ex := range r.tasks {
		if ex.Cluster == task.Cluster && ex.Namespace == task.Namespace && ex.ReleaseName == task.ReleaseName && (ex.Status == "running" || ex.Status == "pending" || ex.Status == "queued") {
			return store.ErrConflict
		}
	}
	now := time.Now().UTC()
	if task.ID == "" {
		task.ID = newMarketID("mrt_", 10)
	}
	if strings.TrimSpace(task.Status) == "" {
		task.Status = "pending"
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	for id, ex := range r.stackInstances {
		if ex.Cluster == inst.Cluster && ex.Namespace == inst.Namespace && ex.InstanceName == inst.InstanceName {
			inst.ID = id
			if inst.CreatedAt.IsZero() {
				inst.CreatedAt = ex.CreatedAt
			}
			break
		}
	}
	if inst.ID == "" {
		inst.ID = newMarketID("msi_", 10)
	}
	if strings.TrimSpace(inst.Status) == "" {
		inst.Status = "installing"
	}
	if strings.TrimSpace(inst.LastTaskID) == "" {
		inst.LastTaskID = task.ID
	}
	if inst.CreatedAt.IsZero() {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	r.tasks[task.ID] = *task
	r.stackInstances[inst.ID] = *inst
	for i := range stepRuns {
		step := &stepRuns[i]
		step.InstanceID = inst.ID
		if strings.TrimSpace(step.TaskID) == "" {
			step.TaskID = task.ID
		}
		for id, ex := range r.stackSteps {
			if ex.InstanceID == step.InstanceID && ex.StepID == step.StepID {
				step.ID = id
				if step.CreatedAt.IsZero() {
					step.CreatedAt = ex.CreatedAt
				}
				break
			}
		}
		if step.ID == "" {
			step.ID = newMarketID("mssr_", 10)
		}
		if step.CreatedAt.IsZero() {
			step.CreatedAt = now
		}
		step.UpdatedAt = now
		r.stackSteps[step.ID] = *step
	}
	return nil
}

func (r *memMarketRepo) UpdateUploadBundleProgressIfOwned(_ context.Context, id, ownerPod, stage string, pct int) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[id]
	if !ok || b.Status != "parsing" || (b.OwnerPod != "" && ownerPod != "" && b.OwnerPod != ownerPod) {
		return false, nil
	}
	now := time.Now().UTC()
	if ownerPod != "" {
		b.OwnerPod = ownerPod
	}
	b.ParseStage, b.ProgressPct, b.HeartbeatAt, b.UpdatedAt = stage, pct, &now, now
	r.bundles[id] = b
	return true, nil
}

func (r *memMarketRepo) CompleteUploadBundleIfOwned(_ context.Context, b *store.MarketUploadBundle, ownerPod string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b == nil || strings.TrimSpace(b.ID) == "" {
		return false, store.ErrValidation
	}
	ex, ok := r.bundles[b.ID]
	if !ok || ex.Status != "parsing" || (ex.OwnerPod != "" && ownerPod != "" && ex.OwnerPod != ownerPod) {
		return false, nil
	}
	now := time.Now().UTC()
	b.Status, b.UpdatedAt = "parsed", now
	if b.CompletedAt == nil {
		b.CompletedAt = &now
	}
	if ownerPod != "" {
		b.OwnerPod = ownerPod
	}
	r.bundles[b.ID] = *b
	return true, nil
}

func (r *memMarketRepo) ListAllImageArtifacts(_ context.Context) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageArtifact, 0, len(r.images))
	for _, img := range r.images {
		if strings.TrimSpace(img.TarStatus) == "" {
			img.TarStatus = "stored"
		}
		out = append(out, img)
	}
	return out, nil
}

func (r *memMarketRepo) ListImageArtifactsByTarKey(_ context.Context, tarObjectKey string) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.TrimSpace(tarObjectKey)
	out := make([]store.MarketImageArtifact, 0)
	if key == "" {
		return out, nil
	}
	for _, img := range r.images {
		if img.TarObjectKey == key {
			if strings.TrimSpace(img.TarStatus) == "" {
				img.TarStatus = "stored"
			}
			out = append(out, img)
		}
	}
	return out, nil
}

func (r *memMarketRepo) CountImageArtifactsByTarKeyExcludingCV(_ context.Context, tarObjectKey, excludeChartVersionID string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	var cnt int64
	for _, img := range r.images {
		if img.TarObjectKey == key && img.ChartVersionID != excludeChartVersionID {
			cnt++
		}
	}
	return cnt, nil
}

func (r *memMarketRepo) MarkImageTarEvictedIfUnchanged(_ context.Context, tarObjectKey string, snapshotBefore, evictedAt time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	if evictedAt.IsZero() {
		evictedAt = time.Now().UTC()
	}
	var cnt int64
	for id, img := range r.images {
		st := img.TarStatus
		if strings.TrimSpace(st) == "" {
			st = "stored"
		}
		if img.TarObjectKey == key && st == "stored" && !img.UpdatedAt.After(snapshotBefore) {
			img.TarStatus, img.TarEvictedAt, img.UpdatedAt = "evicted", &evictedAt, evictedAt
			r.images[id] = img
			cnt++
		}
	}
	return cnt, nil
}

func (r *memMarketRepo) UpdateImageTarPinByTarKey(_ context.Context, tarObjectKey string, pinned bool) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.TrimSpace(tarObjectKey)
	if key == "" {
		return 0, nil
	}
	target := "stored"
	if pinned {
		target = "pinned"
	}
	now := time.Now().UTC()
	var cnt int64
	for id, img := range r.images {
		if img.TarObjectKey == key && img.TarStatus != "evicted" {
			img.TarStatus, img.UpdatedAt = target, now
			r.images[id] = img
			cnt++
		}
	}
	return cnt, nil
}

func (r *memMarketRepo) TouchImageArtifactsLastUsed(_ context.Context, artifactIDs []string, usedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}
	for _, id := range artifactIDs {
		if img, ok := r.images[id]; ok {
			t := usedAt.UTC()
			img.LastUsedAt, img.UpdatedAt = &t, t
			r.images[id] = img
		}
	}
	return nil
}

func (r *memMarketRepo) ListAllImageSyncRecords(_ context.Context) ([]store.MarketImageSyncRecord, error) {
	return r.ListImageSyncRecords(context.Background(), "", "")
}

func (r *memMarketRepo) ListImageSyncRecordsByArtifact(_ context.Context, artifactID string) ([]store.MarketImageSyncRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageSyncRecord, 0)
	for _, rec := range r.syncRecs {
		if rec.ArtifactID == artifactID {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (r *memMarketRepo) ListParsedBundlesPendingRawCleanup(_ context.Context, olderThan time.Time, limit int) ([]store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadBundle, 0)
	for _, b := range r.bundles {
		if b.Status != "parsed" || b.ObjectKey == "" || b.RawObjectCleanedAt != nil {
			continue
		}
		ref := b.CreatedAt
		if !b.UpdatedAt.IsZero() {
			ref = b.UpdatedAt
		}
		if b.CompletedAt != nil {
			ref = *b.CompletedAt
		}
		if ref.Before(olderThan) {
			out = append(out, b)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (r *memMarketRepo) MarkUploadBundleRawCleaned(_ context.Context, bundleID string, cleanedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[bundleID]
	if !ok {
		return store.ErrNotFound
	}
	t := cleanedAt.UTC()
	b.RawObjectCleanedAt, b.UpdatedAt = &t, t
	r.bundles[bundleID] = b
	return nil
}

func (r *memMarketRepo) ListUploadBundlesByIDs(_ context.Context, ids []string) ([]store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadBundle, 0)
	seen := make(map[string]bool)
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if b, ok := r.bundles[id]; ok {
			out = append(out, b)
		}
	}
	return out, nil
}

func (r *memMarketRepo) ListActiveChartVersionIDsInTasks(_ context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, t := range r.tasks {
		if (t.Status == "pending" || t.Status == "queued" || t.Status == "running") && t.ChartVersionID != "" && !seen[t.ChartVersionID] {
			seen[t.ChartVersionID] = true
			out = append(out, t.ChartVersionID)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (r *memMarketRepo) HasInFlightUploadOrParseBundles(_ context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bundles {
		if b.Status == "pending" || b.Status == "uploading" || b.Status == "uploaded" || b.Status == "parsing" {
			return true, nil
		}
	}
	for _, s := range r.sessions {
		if s.Status == "active" || s.Status == "assembling" {
			return true, nil
		}
	}
	return false, nil
}

func (r *memMarketRepo) ListAllActiveStackStepRuns(_ context.Context) ([]store.MarketStackStepRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketStackStepRun, 0)
	for _, step := range r.stackSteps {
		if inst, ok := r.stackInstances[step.InstanceID]; ok && inst.Status != "uninstalled" {
			out = append(out, step)
		}
	}
	return out, nil
}
