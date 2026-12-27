package controller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

type ctrlMemS3Client struct {
	mu      sync.Mutex
	buckets map[string]bool
	objects map[string]map[string][]byte
}

func newCtrlMemS3Client() *ctrlMemS3Client {
	return &ctrlMemS3Client{buckets: make(map[string]bool), objects: make(map[string]map[string][]byte)}
}
func (c *ctrlMemS3Client) BucketExists(_ context.Context, b string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buckets[b], nil
}
func (c *ctrlMemS3Client) MakeBucket(_ context.Context, b string, _ minio.MakeBucketOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buckets[b] = true
	c.objects[b] = make(map[string][]byte)
	return nil
}
func (c *ctrlMemS3Client) PutObject(_ context.Context, b, k string, r io.Reader, _ int64, _ minio.PutObjectOptions) (minio.UploadInfo, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return minio.UploadInfo{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.objects[b] == nil {
		c.objects[b] = make(map[string][]byte)
	}
	c.objects[b][k] = data
	return minio.UploadInfo{Bucket: b, Key: k, Size: int64(len(data)), ETag: "etag-part"}, nil
}

type nopSeekCloser struct{ *bytes.Reader }

func (n nopSeekCloser) Close() error { return nil }

func (c *ctrlMemS3Client) StatObject(_ context.Context, b, k string) (minio.ObjectInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.objects[b][k]
	if !ok {
		return minio.ObjectInfo{}, service.ErrMarketObjectNotFound
	}
	return minio.ObjectInfo{Key: k, Size: int64(len(data))}, nil
}

func (c *ctrlMemS3Client) GetObjectStream(_ context.Context, b, k string, _ minio.GetObjectOptions) (io.ReadSeekCloser, minio.ObjectInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.objects[b][k]
	if !ok {
		return nil, minio.ObjectInfo{}, service.ErrMarketObjectNotFound
	}
	return nopSeekCloser{bytes.NewReader(data)}, minio.ObjectInfo{Key: k, Size: int64(len(data))}, nil
}
func (c *ctrlMemS3Client) RemoveObject(_ context.Context, b, k string, _ minio.RemoveObjectOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.objects[b]; m != nil {
		delete(m, k)
	}
	return nil
}
func (c *ctrlMemS3Client) ListObjects(_ context.Context, b string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo {
	ch := make(chan minio.ObjectInfo)
	go func() {
		defer close(ch)
		c.mu.Lock()
		defer c.mu.Unlock()
		for k, d := range c.objects[b] {
			if strings.HasPrefix(k, opts.Prefix) {
				ch <- minio.ObjectInfo{Key: k, Size: int64(len(d))}
			}
		}
	}()
	return ch
}
func (c *ctrlMemS3Client) ComposeObject(_ context.Context, dst minio.CopyDestOptions, srcs ...minio.CopySrcOptions) (minio.UploadInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var buf bytes.Buffer
	for _, s := range srcs {
		d, ok := c.objects[s.Bucket][s.Object]
		if !ok {
			return minio.UploadInfo{}, service.ErrMarketObjectNotFound
		}
		buf.Write(d)
	}
	if c.objects[dst.Bucket] == nil {
		c.objects[dst.Bucket] = make(map[string][]byte)
	}
	data := buf.Bytes()
	c.objects[dst.Bucket][dst.Object] = data
	return minio.UploadInfo{Bucket: dst.Bucket, Key: dst.Object, Size: int64(len(data)), ETag: "etag-composed"}, nil
}

type ctrlMemMarketRepo struct {
	mu       sync.Mutex
	apps     map[string]store.MarketApp
	charts   map[string]store.MarketChartVersion
	images   map[string]store.MarketImageArtifact
	bundles  map[string]store.MarketUploadBundle
	sessions map[string]store.MarketUploadSession
	regs     map[string]store.ClusterRegistry
	syncs    map[string]store.MarketImageSyncRecord
	bindings       map[string]store.MarketReleaseBinding
	tasks          map[string]store.MarketReleaseTask
	stackInstances map[string]store.MarketStackInstance
	stackSteps     map[string]store.MarketStackStepRun
}

func newCtrlMemMarketRepo() *ctrlMemMarketRepo {
	return &ctrlMemMarketRepo{
		apps: make(map[string]store.MarketApp), charts: make(map[string]store.MarketChartVersion),
		images: make(map[string]store.MarketImageArtifact), bundles: make(map[string]store.MarketUploadBundle),
		sessions: make(map[string]store.MarketUploadSession), regs: make(map[string]store.ClusterRegistry),
		syncs: make(map[string]store.MarketImageSyncRecord), bindings: make(map[string]store.MarketReleaseBinding),
		tasks: make(map[string]store.MarketReleaseTask), stackInstances: make(map[string]store.MarketStackInstance),
		stackSteps: make(map[string]store.MarketStackStepRun),
	}
}
func (r *ctrlMemMarketRepo) ListApps(_ context.Context, f store.MarketAppFilter) ([]store.MarketApp, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.MarketApp
	for _, a := range r.apps {
		if f.Category == "" || a.Category == f.Category {
			out = append(out, a)
		}
	}
	return out, len(out), nil
}
func (r *ctrlMemMarketRepo) GetApp(_ context.Context, id string) (*store.MarketApp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &a, nil
}
func (r *ctrlMemMarketRepo) GetAppBySlug(_ context.Context, slug string) (*store.MarketApp, error) {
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
func (r *ctrlMemMarketRepo) UpsertApp(_ context.Context, a *store.MarketApp) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.TrimSpace(a.RuntimeType) == "" {
		a.RuntimeType = "k8s"
	}
	a.UpdatedAt = time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = a.UpdatedAt
	}
	r.apps[a.ID] = *a
	return nil
}
func (r *ctrlMemMarketRepo) DeleteApp(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.apps, id)
	return nil
}
func (r *ctrlMemMarketRepo) ListChartVersions(_ context.Context, appID string) ([]store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketChartVersion, 0)
	for _, c := range r.charts {
		if c.AppID == appID {
			if strings.TrimSpace(c.Variant) == "" {
				c.Variant = "default"
			}
			out = append(out, c)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) GetChartVersion(_ context.Context, id string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.charts[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	if strings.TrimSpace(c.Variant) == "" {
		c.Variant = "default"
	}
	return &c, nil
}
func (r *ctrlMemMarketRepo) GetChartVersionByAppAndVersion(_ context.Context, appID, v string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var fallback *store.MarketChartVersion
	for _, c := range r.charts {
		if c.AppID == appID && c.Version == v {
			if strings.TrimSpace(c.Variant) == "" {
				c.Variant = "default"
			}
			cp := c
			if cp.Variant == "default" {
				return &cp, nil
			}
			if fallback == nil || cp.Variant < fallback.Variant {
				fallback = &cp
			}
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) GetChartVersionByAppVersionVariant(_ context.Context, appID, v, variant string) (*store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := strings.TrimSpace(variant)
	if want == "" {
		want = "default"
	}
	for _, c := range r.charts {
		cvVariant := strings.TrimSpace(c.Variant)
		if cvVariant == "" {
			cvVariant = "default"
		}
		if c.AppID == appID && c.Version == v && cvVariant == want {
			c.Variant = cvVariant
			cp := c
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) ListChartVersionsByAppAndVersion(_ context.Context, appID, v string) ([]store.MarketChartVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketChartVersion, 0)
	for _, c := range r.charts {
		if c.AppID == appID && c.Version == v {
			if strings.TrimSpace(c.Variant) == "" {
				c.Variant = "default"
			}
			out = append(out, c)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) UpsertChartVersion(_ context.Context, c *store.MarketChartVersion) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.TrimSpace(c.Variant) == "" {
		c.Variant = "default"
	}
	c.UpdatedAt = time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = c.UpdatedAt
	}
	r.charts[c.ID] = *c
	return nil
}
func (r *ctrlMemMarketRepo) DeleteChartVersion(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.charts, id)
	return nil
}
func (r *ctrlMemMarketRepo) ListImageArtifacts(_ context.Context, cvID string) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.MarketImageArtifact
	for _, i := range r.images {
		if i.ChartVersionID == cvID {
			out = append(out, i)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) GetImageArtifact(_ context.Context, id string) (*store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if art, ok := r.images[id]; ok {
		return &art, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) UpsertImageArtifact(_ context.Context, a *store.MarketImageArtifact) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.ID == "" {
		a.ID = fmt.Sprintf("img_%d", len(r.images)+1)
	}
	r.images[a.ID] = *a
	return nil
}
func (r *ctrlMemMarketRepo) DeleteImageArtifactsByChartVersion(_ context.Context, cvID string) error {
	return nil
}
func (r *ctrlMemMarketRepo) ListUploadBundles(_ context.Context, _ int) ([]store.MarketUploadBundle, error) {
	return nil, nil
}
func (r *ctrlMemMarketRepo) GetUploadBundle(_ context.Context, id string) (*store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &b, nil
}
func (r *ctrlMemMarketRepo) UpsertUploadBundle(_ context.Context, b *store.MarketUploadBundle) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b.CreatedAt = time.Now().UTC()
	r.bundles[b.ID] = *b
	return nil
}
func (r *ctrlMemMarketRepo) DeleteUploadBundle(_ context.Context, id string) error { return nil }
func (r *ctrlMemMarketRepo) ListUploadSessions(_ context.Context, _ string, _ int) ([]store.MarketUploadSession, error) {
	return nil, nil
}
func (r *ctrlMemMarketRepo) ListExpiredUploadSessions(_ context.Context, _ time.Time, _ int) ([]store.MarketUploadSession, error) {
	return nil, nil
}
func (r *ctrlMemMarketRepo) GetUploadSession(_ context.Context, id string) (*store.MarketUploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &s, nil
}
func (r *ctrlMemMarketRepo) UpsertUploadSession(_ context.Context, s *store.MarketUploadSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.ID] = *s
	return nil
}
func (r *ctrlMemMarketRepo) DeleteUploadSession(_ context.Context, id string) error { return nil }
func (r *ctrlMemMarketRepo) ListClusterRegistries(_ context.Context, _ string) ([]store.ClusterRegistry, error) {
	return nil, nil
}
func (r *ctrlMemMarketRepo) GetClusterRegistry(_ context.Context, id string) (*store.ClusterRegistry, error) {
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) GetDefaultClusterRegistry(_ context.Context, c string) (*store.ClusterRegistry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg, ok := r.regs[c]; ok {
		return &reg, nil
	}
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) UpsertClusterRegistry(_ context.Context, reg *store.ClusterRegistry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reg.ID == "" {
		reg.ID = "reg_" + reg.Cluster
	}
	r.regs[reg.Cluster] = *reg
	return nil
}
func (r *ctrlMemMarketRepo) UpdateClusterRegistryHealth(_ context.Context, _, _, _ string, _ time.Time) error {
	return nil
}
func (r *ctrlMemMarketRepo) DeleteClusterRegistry(_ context.Context, _ string) error { return nil }
func (r *ctrlMemMarketRepo) ListImageSyncRecords(_ context.Context, _, _ string) ([]store.MarketImageSyncRecord, error) {
	return nil, nil
}
func (r *ctrlMemMarketRepo) UpsertImageSyncRecord(_ context.Context, _ *store.MarketImageSyncRecord) error {
	return nil
}
func (r *ctrlMemMarketRepo) ListReleaseBindings(_ context.Context, cluster, ns string) ([]store.MarketReleaseBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.MarketReleaseBinding
	for _, b := range r.bindings {
		if (cluster == "" || b.Cluster == cluster) && (ns == "" || b.Namespace == ns) {
			out = append(out, b)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) GetReleaseBinding(_ context.Context, id string) (*store.MarketReleaseBinding, error) {
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) GetReleaseBindingByKey(_ context.Context, _, _, _ string) (*store.MarketReleaseBinding, error) {
	return nil, store.ErrNotFound
}
func (r *ctrlMemMarketRepo) UpsertReleaseBinding(_ context.Context, b *store.MarketReleaseBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.ID == "" {
		b.ID = fmt.Sprintf("mrb_%d", len(r.bindings)+1)
	}
	if strings.TrimSpace(b.Variant) == "" {
		b.Variant = "default"
	}
	b.UpdatedAt = time.Now().UTC()
	r.bindings[b.ID] = *b
	return nil
}
func (r *ctrlMemMarketRepo) DeleteReleaseBinding(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.bindings, id)
	return nil
}
func (r *ctrlMemMarketRepo) ListReleaseTasks(_ context.Context, cluster, ns, _ string, _ int) ([]store.MarketReleaseTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.MarketReleaseTask
	for _, t := range r.tasks {
		if (cluster == "" || t.Cluster == cluster) && (ns == "" || t.Namespace == ns) {
			out = append(out, t)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) GetReleaseTask(_ context.Context, id string) (*store.MarketReleaseTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tasks[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &t, nil
}
func (r *ctrlMemMarketRepo) CreateReleaseTask(_ context.Context, t *store.MarketReleaseTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t.CreatedAt, t.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	r.tasks[t.ID] = *t
	return nil
}
func (r *ctrlMemMarketRepo) UpdateReleaseTask(_ context.Context, t *store.MarketReleaseTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t.UpdatedAt = time.Now().UTC()
	r.tasks[t.ID] = *t
	return nil
}
func (r *ctrlMemMarketRepo) TouchReleaseTaskHeartbeat(_ context.Context, _, _ string) error {
	return nil
}
func (r *ctrlMemMarketRepo) ReclaimStaleReleaseTasks(_ context.Context, _ time.Time, _ string) (int64, error) {
	return 0, nil
}
func (r *ctrlMemMarketRepo) TouchUploadBundleHeartbeat(_ context.Context, id, ownerPod string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.bundles[id]
	if !ok || b.Status != "parsing" {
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
func (r *ctrlMemMarketRepo) ReclaimStaleUploadBundles(_ context.Context, _ time.Time, _ string) (int64, error) {
	return 0, nil
}
func (r *ctrlMemMarketRepo) ListStackInstances(_ context.Context, cluster, namespace, appID string) ([]store.MarketStackInstance, error) {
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
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
func (r *ctrlMemMarketRepo) GetStackInstance(_ context.Context, id string) (*store.MarketStackInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inst, ok := r.stackInstances[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := inst
	return &cp, nil
}
func (r *ctrlMemMarketRepo) GetStackInstanceByKey(_ context.Context, cluster, namespace, instanceName string) (*store.MarketStackInstance, error) {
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
func (r *ctrlMemMarketRepo) UpsertStackInstance(_ context.Context, inst *store.MarketStackInstance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, ex := range r.stackInstances {
		if ex.Cluster == inst.Cluster && ex.Namespace == inst.Namespace && ex.InstanceName == inst.InstanceName {
			inst.ID = id
			break
		}
	}
	if inst.ID == "" {
		inst.ID = fmt.Sprintf("msi_%d", len(r.stackInstances)+1)
	}
	now := time.Now().UTC()
	if inst.CreatedAt.IsZero() {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	r.stackInstances[inst.ID] = *inst
	return nil
}
func (r *ctrlMemMarketRepo) DeleteStackInstance(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.stackInstances[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.stackInstances, id)
	for sid, sr := range r.stackSteps {
		if sr.InstanceID == id {
			delete(r.stackSteps, sid)
		}
	}
	return nil
}
func (r *ctrlMemMarketRepo) ListStackStepRuns(_ context.Context, instanceID string) ([]store.MarketStackStepRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketStackStepRun, 0)
	for _, sr := range r.stackSteps {
		if sr.InstanceID == instanceID {
			out = append(out, sr)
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
func (r *ctrlMemMarketRepo) UpsertStackStepRun(_ context.Context, step *store.MarketStackStepRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, ex := range r.stackSteps {
		if ex.InstanceID == step.InstanceID && ex.StepID == step.StepID {
			step.ID = id
			break
		}
	}
	if step.ID == "" {
		step.ID = fmt.Sprintf("mssr_%d", len(r.stackSteps)+1)
	}
	now := time.Now().UTC()
	if step.CreatedAt.IsZero() {
		step.CreatedAt = now
	}
	step.UpdatedAt = now
	r.stackSteps[step.ID] = *step
	return nil
}
func (r *ctrlMemMarketRepo) DeleteStackStepRun(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.stackSteps[id]; !ok {
		return store.ErrNotFound
	}
	delete(r.stackSteps, id)
	return nil
}
func (r *ctrlMemMarketRepo) StartStackExecutionTx(_ context.Context, task *store.MarketReleaseTask, inst *store.MarketStackInstance, stepRuns []store.MarketStackStepRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if task == nil || inst == nil {
		return store.ErrValidation
	}
	for _, ex := range r.tasks {
		if ex.Cluster == task.Cluster && ex.Namespace == task.Namespace && ex.ReleaseName == task.ReleaseName && (ex.Status == "running" || ex.Status == "pending" || ex.Status == "queued") {
			return store.ErrConflict
		}
	}
	now := time.Now().UTC()
	if task.ID == "" {
		task.ID = fmt.Sprintf("mrt_%d", len(r.tasks)+1)
	}
	task.UpdatedAt = now
	for id, ex := range r.stackInstances {
		if ex.Cluster == inst.Cluster && ex.Namespace == inst.Namespace && ex.InstanceName == inst.InstanceName {
			inst.ID = id
			break
		}
	}
	if inst.ID == "" {
		inst.ID = fmt.Sprintf("msi_%d", len(r.stackInstances)+1)
	}
	if inst.LastTaskID == "" {
		inst.LastTaskID = task.ID
	}
	inst.UpdatedAt = now
	r.tasks[task.ID] = *task
	r.stackInstances[inst.ID] = *inst
	for i := range stepRuns {
		step := &stepRuns[i]
		step.InstanceID = inst.ID
		if step.TaskID == "" {
			step.TaskID = task.ID
		}
		if step.ID == "" {
			step.ID = fmt.Sprintf("mssr_%d", len(r.stackSteps)+1)
		}
		step.UpdatedAt = now
		r.stackSteps[step.ID] = *step
	}
	return nil
}
func (r *ctrlMemMarketRepo) ReclaimStaleUninstallingStacks(_ context.Context, staleBefore time.Time, errMsg string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var cnt int64
	now := time.Now().UTC()
	for id, inst := range r.stackInstances {
		if inst.Status == "uninstalling" && inst.UpdatedAt.Before(staleBefore) {
			inst.Status, inst.LastError, inst.UpdatedAt = "failed", errMsg, now
			r.stackInstances[id] = inst
			cnt++
		}
	}
	return cnt, nil
}
func (r *ctrlMemMarketRepo) UpdateUploadBundleProgressIfOwned(_ context.Context, id, ownerPod, stage string, pct int) (bool, error) {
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
func (r *ctrlMemMarketRepo) CompleteUploadBundleIfOwned(_ context.Context, b *store.MarketUploadBundle, ownerPod string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b == nil {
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
	r.bundles[b.ID] = *b
	return true, nil
}
func (r *ctrlMemMarketRepo) ListAllImageArtifacts(_ context.Context) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageArtifact, 0, len(r.images))
	for _, img := range r.images {
		if img.TarStatus == "" {
			img.TarStatus = "stored"
		}
		out = append(out, img)
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) ListImageArtifactsByTarKey(_ context.Context, tarObjectKey string) ([]store.MarketImageArtifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageArtifact, 0)
	for _, img := range r.images {
		if tarObjectKey != "" && img.TarObjectKey == tarObjectKey {
			if img.TarStatus == "" {
				img.TarStatus = "stored"
			}
			out = append(out, img)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) CountImageArtifactsByTarKeyExcludingCV(_ context.Context, tarObjectKey, excludeChartVersionID string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var cnt int64
	for _, img := range r.images {
		if tarObjectKey != "" && img.TarObjectKey == tarObjectKey && img.ChartVersionID != excludeChartVersionID {
			cnt++
		}
	}
	return cnt, nil
}
func (r *ctrlMemMarketRepo) MarkImageTarEvictedIfUnchanged(_ context.Context, tarObjectKey string, snapshotBefore, evictedAt time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var cnt int64
	for id, img := range r.images {
		st := img.TarStatus
		if st == "" {
			st = "stored"
		}
		if tarObjectKey != "" && img.TarObjectKey == tarObjectKey && st == "stored" && !img.UpdatedAt.After(snapshotBefore) {
			img.TarStatus, img.TarEvictedAt, img.UpdatedAt = "evicted", &evictedAt, evictedAt
			r.images[id] = img
			cnt++
		}
	}
	return cnt, nil
}
func (r *ctrlMemMarketRepo) UpdateImageTarPinByTarKey(_ context.Context, tarObjectKey string, pinned bool) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	target := "stored"
	if pinned {
		target = "pinned"
	}
	now := time.Now().UTC()
	var cnt int64
	for id, img := range r.images {
		if tarObjectKey != "" && img.TarObjectKey == tarObjectKey && img.TarStatus != "evicted" {
			img.TarStatus, img.UpdatedAt = target, now
			r.images[id] = img
			cnt++
		}
	}
	return cnt, nil
}
func (r *ctrlMemMarketRepo) TouchImageArtifactsLastUsed(_ context.Context, artifactIDs []string, usedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range artifactIDs {
		if img, ok := r.images[id]; ok {
			t := usedAt.UTC()
			img.LastUsedAt, img.UpdatedAt = &t, t
			r.images[id] = img
		}
	}
	return nil
}
func (r *ctrlMemMarketRepo) ListAllImageSyncRecords(_ context.Context) ([]store.MarketImageSyncRecord, error) {
	return r.ListImageSyncRecords(context.Background(), "", "")
}
func (r *ctrlMemMarketRepo) ListImageSyncRecordsByArtifact(_ context.Context, artifactID string) ([]store.MarketImageSyncRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketImageSyncRecord, 0)
	for _, rec := range r.syncs {
		if rec.ArtifactID == artifactID {
			out = append(out, rec)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) ListParsedBundlesPendingRawCleanup(_ context.Context, olderThan time.Time, limit int) ([]store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadBundle, 0)
	for _, b := range r.bundles {
		if b.Status == "parsed" && b.ObjectKey != "" && b.RawObjectCleanedAt == nil && b.UpdatedAt.Before(olderThan) {
			out = append(out, b)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) MarkUploadBundleRawCleaned(_ context.Context, bundleID string, cleanedAt time.Time) error {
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
func (r *ctrlMemMarketRepo) ListUploadBundlesByIDs(_ context.Context, ids []string) ([]store.MarketUploadBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.MarketUploadBundle, 0)
	for _, id := range ids {
		if b, ok := r.bundles[id]; ok {
			out = append(out, b)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) ListActiveChartVersionIDsInTasks(_ context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0)
	for _, t := range r.tasks {
		if (t.Status == "pending" || t.Status == "queued" || t.Status == "running") && t.ChartVersionID != "" {
			out = append(out, t.ChartVersionID)
		}
	}
	return out, nil
}
func (r *ctrlMemMarketRepo) HasInFlightUploadOrParseBundles(_ context.Context) (bool, error) {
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
func (r *ctrlMemMarketRepo) ListAllActiveStackStepRuns(_ context.Context) ([]store.MarketStackStepRun, error) {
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

func makeChartBundleBytes(t *testing.T, ver, appVer, bodySuffix string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	files := map[string]string{
		"demo/Chart.yaml":            fmt.Sprintf("apiVersion: v2\nname: web-demo\nversion: %s\nappVersion: %s\n", ver, appVer),
		"demo/values.yaml":           "replicaCount: 1\n",
		"demo/templates/deploy.yaml": fmt.Sprintf("kind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  v: %q\n", bodySuffix),
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestMarketController_UnreadyAndRBACAndUploadChunkedLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo})
	restoreSvc := service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(nil, service.NewMarketS3Service(nil, ""), nil, nil))
	t.Cleanup(func() {
		restoreSvc()
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
	})

	sa, err := service.EnsureBootstrapAdmin(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = sa

	r := gin.New()
	r.Use(middle.TokenAuth())
	r.Use(middle.PlatformAuditMiddleware())
	Router.InitApiRouter(r)

	// Log in super-admin
	wSA := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	var tokResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wSA.Body.Bytes(), &tokResp)
	saTok := tokResp.Data.Token
	_ = doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd))

	// 1. Unconfigured status returns 200 ready=false; other endpoints return 503
	if w := doJSONReq(r, http.MethodGet, "/api/market/status", saTok, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatalf("expected 200 ready=false, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodGet, "/api/market/apps", saTok, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when unready, got %d %s", w.Code, w.Body.String())
	}

	// Wire ready in-memory PG & S3 repos
	mktRepo := newCtrlMemMarketRepo()
	s3Svc := service.NewMarketS3ServiceWithClient(newCtrlMemS3Client(), config.DefaultMarketS3Bucket)
	service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(mktRepo, s3Svc, nil, nil))
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Market: mktRepo})

	if service.K8s.ClientMap == nil {
		service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevClient, hadClient := service.K8s.ClientMap["default"]
	prevC2, hadC2 := service.K8s.ClientMap["c2"]
	service.K8s.ClientMap["default"] = nil
	service.K8s.ClientMap["c2"] = nil
	service.K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		if hadClient {
			service.K8s.ClientMap["default"] = prevClient
		} else {
			delete(service.K8s.ClientMap, "default")
		}
		if hadC2 {
			service.K8s.ClientMap["c2"] = prevC2
		} else {
			delete(service.K8s.ClientMap, "c2")
		}
		service.K8s.SetDefaultClusterForTest("")
	})

	if w := doJSONReq(r, http.MethodGet, "/api/market/status", saTok, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ready":true`) {
		t.Fatalf("expected 200 ready=true, got %d %s", w.Code, w.Body.String())
	}

	// Create market-reader user (only market.read + namespace-scoped helm.read on demo-ns)
	wRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"mkt_reader","name":"Market Reader","scope_level":"platform","permissions":["market.read"]}`)
	var roleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wRole.Body.Bytes(), &roleRes)
	wNSRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"ns_helm_reader","name":"NS Helm Reader","scope_level":"namespace","permissions":["helm.read"]}`)
	var nsRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wNSRole.Body.Bytes(), &nsRoleRes)

	wU := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"reader","display_name":"Reader","password":"ReaderPass1!","must_change_password":false}`)
	var uRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wU.Body.Bytes(), &uRes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+uRes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"},{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, roleRes.Data.ID, nsRoleRes.Data.ID))
	wRLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"reader","password":"ReaderPass1!"}`)
	_ = json.Unmarshal(wRLogin.Body.Bytes(), &tokResp)
	readerTok := tokResp.Data.Token

	// RBAC: reader allowed on market.read GET, denied 403 on market.write POST/DELETE
	if w := doJSONReq(r, http.MethodGet, "/api/market/apps", readerTok, ""); w.Code != http.StatusOK {
		t.Fatalf("reader GET /api/market/apps failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodDelete, "/api/market/apps/nonexistent", readerTok, ""); w.Code != http.StatusForbidden {
		t.Fatalf("reader DELETE must return 403, got %d", w.Code)
	}

	// Multipart upload -> 200 -> 409 template change conflict -> chart status -> delete
	archive1, _ := makeChartBundleBytes(t, "1.0.0", "1.0.0", "v1")
	uploadMP := func(data []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, _ := mw.CreateFormFile("file", "demo-1.0.0.tar.gz")
		_, _ = fw.Write(data)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/market/packages/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+saTok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	wUp := uploadMP(archive1)
	if wUp.Code != http.StatusOK || !strings.Contains(wUp.Body.String(), `"chart_version":"1.0.0"`) {
		t.Fatalf("upload failed: %d %s", wUp.Code, wUp.Body.String())
	}
	var upOut struct {
		Data service.MarketUploadResult `json:"data"`
	}
	_ = json.Unmarshal(wUp.Body.Bytes(), &upOut)

	archiveModified, _ := makeChartBundleBytes(t, "1.0.0", "1.0.0", "v2-mutated")
	if wConflict := uploadMP(archiveModified); wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on unbumped chart template mutation, got %d %s", wConflict.Code, wConflict.Body.String())
	}

	if w := doJSONReq(r, http.MethodPut, "/api/market/apps/"+upOut.Data.AppID+"/charts/1.0.0/status", saTok, `{"status":"deprecated"}`); w.Code != http.StatusOK {
		t.Fatalf("update chart status failed: %d %s", w.Code, w.Body.String())
	}

	// Chunked upload flow (octet-stream passes through PlatformAudit safely)
	chunkData, chunkSHA := makeChartBundleBytes(t, "1.0.1", "1.0.1", "chunked")
	wInit := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/init", saTok,
		fmt.Sprintf(`{"file_name":"demo-1.0.1.tar.gz","file_size":%d,"part_size":%d,"sha256":%q}`, len(chunkData), len(chunkData)+1024, chunkSHA))
	if wInit.Code != http.StatusOK {
		t.Fatalf("init chunk upload failed: %d %s", wInit.Code, wInit.Body.String())
	}
	var initOut struct{ Data struct{ UploadID string `json:"upload_id"` } `json:"data"` }
	_ = json.Unmarshal(wInit.Body.Bytes(), &initOut)

	putReq := httptest.NewRequest(http.MethodPut, "/api/market/packages/uploads/"+initOut.Data.UploadID+"/parts/1", bytes.NewReader(chunkData))
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putReq.Header.Set("Authorization", "Bearer "+saTok)
	wPart := httptest.NewRecorder()
	r.ServeHTTP(wPart, putReq)
	if wPart.Code != http.StatusOK || !strings.Contains(wPart.Body.String(), `"part_num":1`) {
		t.Fatalf("upload chunk part failed: %d %s", wPart.Code, wPart.Body.String())
	}
	if wComp := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/"+initOut.Data.UploadID+"/complete", saTok, fmt.Sprintf(`{"sha256":%q}`, chunkSHA)); wComp.Code != http.StatusOK {
		t.Fatalf("complete chunk upload failed: %d %s", wComp.Code, wComp.Body.String())
	}

	// Duplicate chunk upload + retry complete returns 200 idempotently even if sess.BundleID updated
	wInitDup := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/init", saTok,
		fmt.Sprintf(`{"file_name":"demo-1.0.1.tar.gz","file_size":%d,"part_size":%d,"sha256":%q}`, len(chunkData), len(chunkData)+1024, chunkSHA))
	var initDupOut struct{ Data struct{ UploadID string `json:"upload_id"` } `json:"data"` }
	_ = json.Unmarshal(wInitDup.Body.Bytes(), &initDupOut)
	putDup := httptest.NewRequest(http.MethodPut, "/api/market/packages/uploads/"+initDupOut.Data.UploadID+"/parts/1", bytes.NewReader(chunkData))
	putDup.Header.Set("Content-Type", "application/octet-stream")
	putDup.Header.Set("Authorization", "Bearer "+saTok)
	wPartDup := httptest.NewRecorder()
	r.ServeHTTP(wPartDup, putDup)
	if wCompDup1 := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/"+initDupOut.Data.UploadID+"/complete", saTok, fmt.Sprintf(`{"sha256":%q}`, chunkSHA)); wCompDup1.Code != http.StatusOK {
		t.Fatalf("duplicate chunk complete 1 failed: %d %s", wCompDup1.Code, wCompDup1.Body.String())
	}
	if wCompDup2 := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/"+initDupOut.Data.UploadID+"/complete", saTok, fmt.Sprintf(`{"sha256":%q}`, chunkSHA)); wCompDup2.Code != http.StatusOK {
		t.Fatalf("duplicate chunk complete retry failed: %d %s", wCompDup2.Code, wCompDup2.Body.String())
	}

	// Namespace filtering check for reader on /releases and /tasks, plus secondary-cluster /tasks/:taskId access
	_ = mktRepo.UpsertReleaseBinding(context.Background(), &store.MarketReleaseBinding{Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-a", AppID: upOut.Data.AppID, ChartVersion: "1.0.0", Status: "deployed"})
	_ = mktRepo.UpsertReleaseBinding(context.Background(), &store.MarketReleaseBinding{Cluster: "default", Namespace: "secret-ns", ReleaseName: "rel-b", AppID: upOut.Data.AppID, ChartVersion: "1.0.0", Status: "deployed"})
	wRel := doJSONReq(r, http.MethodGet, "/api/market/releases?cluster=default", readerTok, "")
	if wRel.Code != http.StatusOK || !strings.Contains(wRel.Body.String(), "rel-a") || strings.Contains(wRel.Body.String(), "rel-b") {
		t.Fatalf("expected namespace filtering to expose only demo-ns rel-a, got %d %s", wRel.Code, wRel.Body.String())
	}
	_ = mktRepo.CreateReleaseTask(context.Background(), &store.MarketReleaseTask{ID: "mrt_c2", Cluster: "c2", Namespace: "demo-ns", ReleaseName: "rel-c2", AppID: upOut.Data.AppID, Action: "install", Status: "running"})
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+uRes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"},{"role_id":%q,"scope_type":"namespace","cluster":"c2","namespaces":["demo-ns"]}]}`, roleRes.Data.ID, nsRoleRes.Data.ID))
	wR2Login := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"reader","password":"ReaderPass1!"}`)
	_ = json.Unmarshal(wR2Login.Body.Bytes(), &tokResp)
	if wTask := doJSONReq(r, http.MethodGet, "/api/market/tasks/mrt_c2", tokResp.Data.Token, ""); wTask.Code != http.StatusOK {
		t.Fatalf("secondary-cluster GET /api/market/tasks/mrt_c2 expected 200, got %d %s", wTask.Code, wTask.Body.String())
	}
}

func TestMarketController_RBACHardeningCrossClusterAndBodyLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	mktRepo := newCtrlMemMarketRepo()
	s3Svc := service.NewMarketS3ServiceWithClient(newCtrlMemS3Client(), config.DefaultMarketS3Bucket)
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Market: mktRepo})
	restoreSvc := service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(mktRepo, s3Svc, nil, nil))
	if service.K8s.ClientMap == nil {
		service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevDef, hadDef := service.K8s.ClientMap["default"]
	prevC2, hadC2 := service.K8s.ClientMap["c2"]
	service.K8s.ClientMap["default"] = nil
	service.K8s.ClientMap["c2"] = nil
	service.K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		restoreSvc()
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		if hadDef {
			service.K8s.ClientMap["default"] = prevDef
		} else {
			delete(service.K8s.ClientMap, "default")
		}
		if hadC2 {
			service.K8s.ClientMap["c2"] = prevC2
		} else {
			delete(service.K8s.ClientMap, "c2")
		}
		service.K8s.SetDefaultClusterForTest("")
	})

	_, _ = service.EnsureBootstrapAdmin(context.Background(), nil)
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	var tokResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	wSA := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	_ = json.Unmarshal(wSA.Body.Bytes(), &tokResp)
	saTok := tokResp.Data.Token
	_ = doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd))

	// Upload a chart with a ClusterRole to test C2 via controller preview
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	files := map[string]string{
		"demo/Chart.yaml":          "apiVersion: v2\nname: evil-chart\nversion: 1.0.0\nappVersion: 1.0.0\n",
		"demo/values.yaml":         "replicaCount: 1\n",
		"demo/templates/rbac.yaml": "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: escalate\n",
	}
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gw.Close()
	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	fw, _ := mw.CreateFormFile("file", "evil-1.0.0.tar.gz")
	_, _ = fw.Write(buf.Bytes())
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/market/packages/upload", &mpBody)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("Authorization", "Bearer "+saTok)
	wUp := httptest.NewRecorder()
	r.ServeHTTP(wUp, upReq)
	if wUp.Code != http.StatusOK {
		t.Fatalf("upload failed: %d %s", wUp.Code, wUp.Body.String())
	}
	var upOut struct {
		Data service.MarketUploadResult `json:"data"`
	}
	_ = json.Unmarshal(wUp.Body.Bytes(), &upOut)

	// Seed cross-cluster/cross-ns bindings & tasks
	_ = mktRepo.UpsertReleaseBinding(context.Background(), &store.MarketReleaseBinding{
		Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-ok", AppID: upOut.Data.AppID, ChartVersion: "1.0.0", ValuesYAML: "safe: true\n", Status: "deployed",
	})
	_ = mktRepo.UpsertReleaseBinding(context.Background(), &store.MarketReleaseBinding{
		Cluster: "c2", Namespace: "secret-ns", ReleaseName: "rel-secret", AppID: upOut.Data.AppID, ChartVersion: "1.0.0", ValuesYAML: "dbPassword: super-secret-leak\n", Status: "deployed",
	})
	_ = mktRepo.CreateReleaseTask(context.Background(), &store.MarketReleaseTask{ID: "t_def", Cluster: "default", Namespace: "demo-ns", ReleaseName: "rel-ok", AppID: upOut.Data.AppID, Action: "install", Status: "succeeded"})
	_ = mktRepo.CreateReleaseTask(context.Background(), &store.MarketReleaseTask{ID: "t_c2", Cluster: "c2", Namespace: "demo-ns", ReleaseName: "rel-c2", AppID: upOut.Data.AppID, Action: "install", Status: "succeeded"})

	// Create 3 users:
	// 1. podReader: ONLY pod.read in default/demo-ns (must be denied 403 on all /api/market/releases* and /api/market/tasks*)
	wPodRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"pod_only","name":"Pod Only","scope_level":"namespace","permissions":["pod.read"]}`)
	var podRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPodRole.Body.Bytes(), &podRoleRes)
	wPodU := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"poduser","display_name":"PodUser","password":"PodUserPass1!","must_change_password":false}`)
	var podURes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPodU.Body.Bytes(), &podURes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+podURes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, podRoleRes.Data.ID))
	wPodLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"poduser","password":"PodUserPass1!"}`)
	_ = json.Unmarshal(wPodLogin.Body.Bytes(), &tokResp)
	podTok := tokResp.Data.Token

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/market/releases?cluster=default", ""},
		{http.MethodPost, "/api/market/releases/adopt", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodPost, "/api/market/releases/preview", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodPost, "/api/market/releases/install", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodPost, "/api/market/releases/upgrade-image", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodPost, "/api/market/releases/upgrade-chart", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodPost, "/api/market/releases/patch-values", `{"cluster":"default","namespace":"demo-ns","release_name":"r1","app_id":"x"}`},
		{http.MethodGet, "/api/market/tasks?cluster=default", ""},
		{http.MethodGet, "/api/market/tasks/t_def", ""},
	} {
		if w := doJSONReq(r, tc.method, tc.path, podTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("H2 bypass: pod.read user on %s %s expected 403, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 2. nsUser: market.read + market.write + default/demo-ns (helm.read, helm.write)
	wPlatRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"mkt_rw","name":"Market RW","scope_level":"platform","permissions":["market.read","market.write"]}`)
	var platRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wPlatRole.Body.Bytes(), &platRoleRes)
	wHelmRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok, `{"code":"ns_helm_rw","name":"NS Helm RW","scope_level":"namespace","permissions":["helm.read","helm.write"]}`)
	var helmRoleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wHelmRole.Body.Bytes(), &helmRoleRes)
	wNSUser := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok, `{"username":"nsuser","display_name":"NSUser","password":"NsUserPass1!","must_change_password":false}`)
	var nsURes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
	_ = json.Unmarshal(wNSUser.Body.Bytes(), &nsURes)
	_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+nsURes.Data.ID+"/bindings", saTok,
		fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"},{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, platRoleRes.Data.ID, helmRoleRes.Data.ID))
	wNSLogin := doJSONReq(r, http.MethodPost, "/api/login", "", `{"username":"nsuser","password":"NsUserPass1!"}`)
	_ = json.Unmarshal(wNSLogin.Body.Bytes(), &tokResp)
	nsTok := tokResp.Data.Token

	// H1: GetAppDetail must retain authorized rel-ok ValuesYAML (safe: true) and omit unauthorized c2/secret-ns
	wDetail := doJSONReq(r, http.MethodGet, "/api/market/apps/"+upOut.Data.AppID, nsTok, "")
	if wDetail.Code != http.StatusOK || strings.Contains(wDetail.Body.String(), "super-secret-leak") || !strings.Contains(wDetail.Body.String(), "rel-ok") || !strings.Contains(wDetail.Body.String(), "safe: true") {
		t.Fatalf("H1 GetAppDetail leaked cross-cluster ValuesYAML or omitted authorized ValuesYAML: %d %s", wDetail.Code, wDetail.Body.String())
	}

	// H1: ListTasks without ?cluster= must NOT leak c2 task, and GetTask(t_c2) must return 403
	wTasks := doJSONReq(r, http.MethodGet, "/api/market/tasks", nsTok, "")
	if wTasks.Code != http.StatusOK || strings.Contains(wTasks.Body.String(), "t_c2") || !strings.Contains(wTasks.Body.String(), "t_def") {
		t.Fatalf("H1 ListTasks leaked cross-cluster task: %d %s", wTasks.Code, wTasks.Body.String())
	}
	if wTaskDeny := doJSONReq(r, http.MethodGet, "/api/market/tasks/t_c2", nsTok, ""); wTaskDeny.Code != http.StatusForbidden {
		t.Fatalf("H1 GetTask(t_c2) expected 403, got %d %s", wTaskDeny.Code, wTaskDeny.Body.String())
	}

	// C2: non-super-admin PreviewRelease on ClusterRole chart must return 403
	wPrev := doJSONReq(r, http.MethodPost, "/api/market/releases/preview", nsTok,
		fmt.Sprintf(`{"mode":"install","cluster":"default","namespace":"demo-ns","release_name":"evil-rel","app_id":%q,"chart_version":"1.0.0"}`, upOut.Data.AppID))
	if wPrev.Code != http.StatusForbidden {
		t.Fatalf("C2 expected 403 previewing ClusterRole chart as non-super-admin, got %d %s", wPrev.Code, wPrev.Body.String())
	}

	// H4: JSON body limit & chunk part upload limit return 413
	prevJSONLimit := maxMarketJSONBodyBytes
	maxMarketJSONBodyBytes = 128
	t.Cleanup(func() { maxMarketJSONBodyBytes = prevJSONLimit })
	bigJSON := fmt.Sprintf(`{"mode":"install","cluster":"default","namespace":"demo-ns","release_name":"rel","app_id":%q,"values_yaml":%q}`, upOut.Data.AppID, strings.Repeat("a", 512))
	if wBig := doJSONReq(r, http.MethodPost, "/api/market/releases/preview", saTok, bigJSON); wBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("H4 expected 413 for oversized JSON body, got %d %s", wBig.Code, wBig.Body.String())
	}

	prevChunkLimit := maxMarketChunkPartUploadBytes
	maxMarketChunkPartUploadBytes = 256
	t.Cleanup(func() { maxMarketChunkPartUploadBytes = prevChunkLimit })
	wInit := doJSONReq(r, http.MethodPost, "/api/market/packages/uploads/init", saTok, `{"file_name":"big.tar.gz","file_size":4096}`)
	var initOut struct{ Data struct{ UploadID string `json:"upload_id"` } `json:"data"` }
	_ = json.Unmarshal(wInit.Body.Bytes(), &initOut)
	bigPartReq := httptest.NewRequest(http.MethodPut, "/api/market/packages/uploads/"+initOut.Data.UploadID+"/parts/1", bytes.NewReader(bytes.Repeat([]byte("x"), 1024)))
	bigPartReq.Header.Set("Content-Type", "application/octet-stream")
	bigPartReq.Header.Set("Authorization", "Bearer "+saTok)
	wBigPart := httptest.NewRecorder()
	r.ServeHTTP(wBigPart, bigPartReq)
	if wBigPart.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("H4 expected 413 for oversized chunk part, got %d %s", wBigPart.Code, wBigPart.Body.String())
	}
}

type ctrlMemKVRepo struct {
	mu    sync.Mutex
	items map[string]store.KVConfigEntry
}

func newCtrlMemKVRepo() *ctrlMemKVRepo {
	return &ctrlMemKVRepo{items: make(map[string]store.KVConfigEntry)}
}

func (r *ctrlMemKVRepo) Get(_ context.Context, key string) (*store.KVConfigEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.items[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := e
	return &cp, nil
}

func (r *ctrlMemKVRepo) Set(_ context.Context, key, value, updatedBy string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.items[key]
	nextVer := cur.Version + 1
	r.items[key] = store.KVConfigEntry{Key: key, Value: value, Version: nextVer, UpdatedBy: updatedBy, UpdatedAt: time.Now().UTC()}
	return nextVer, nil
}

func (r *ctrlMemKVRepo) SetIfAbsent(_ context.Context, key, value, updatedBy string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.items[key]; ok {
		return false, nil
	}
	r.items[key] = store.KVConfigEntry{Key: key, Value: value, Version: 1, UpdatedBy: updatedBy, UpdatedAt: time.Now().UTC()}
	return true, nil
}

func (r *ctrlMemKVRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, key)
	return nil
}

func (r *ctrlMemKVRepo) ListKeys(_ context.Context, prefix string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for k := range r.items {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func TestMarketController_RespondMarketError_BusyAndEvicted(t *testing.T) {
	gin.SetMode(gin.TestMode)

	wBusy := httptest.NewRecorder()
	cBusy, _ := gin.CreateTestContext(wBusy)
	respondMarketError(cBusy, fmt.Errorf("%w: gc lock held", service.ErrMarketBusy))
	if wBusy.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests for ErrMarketBusy, got %d", wBusy.Code)
	}
	if wBusy.Header().Get("Retry-After") != "1" {
		t.Fatalf("expected Retry-After=1 header for ErrMarketBusy, got %q", wBusy.Header().Get("Retry-After"))
	}

	wGone := httptest.NewRecorder()
	cGone, _ := gin.CreateTestContext(wGone)
	respondMarketError(cGone, fmt.Errorf("%w: tar evicted", service.ErrMarketArtifactEvicted))
	if wGone.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for ErrMarketArtifactEvicted, got %d", wGone.Code)
	}
}

func TestMarketController_StoragePinDeleteChartAndStatusCodes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	iamRepo := newCtrlMemIAMRepo()
	mktRepo := newCtrlMemMarketRepo()
	kvRepo := newCtrlMemKVRepo()
	s3Cli := newCtrlMemS3Client()
	s3Svc := service.NewMarketS3ServiceWithClient(s3Cli, config.DefaultMarketS3Bucket)
	prevRT := service.GetHARuntime()
	prevWH := config.GetWebhookConfig()
	config.SetWebhookConfig(&config.AppConfig{Security: config.SecurityConfig{LoginMaxAttempts: 5, LoginLockoutMinutes: 15, PasswordMinLength: 8}})
	service.SetHARuntime(&service.HARuntime{Redis: rs, IAM: iamRepo, Market: mktRepo, KV: kvRepo})
	restoreSvc := service.SetMarketServiceForTest(service.NewMarketServiceWithDeps(mktRepo, s3Svc, nil, nil))
	if service.K8s.ClientMap == nil {
		service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	}
	prevDef, hadDef := service.K8s.ClientMap["default"]
	service.K8s.ClientMap["default"] = nil
	service.K8s.SetDefaultClusterForTest("default")
	t.Cleanup(func() {
		restoreSvc()
		service.SetHARuntime(prevRT)
		config.SetWebhookConfig(prevWH)
		if hadDef {
			service.K8s.ClientMap["default"] = prevDef
		} else {
			delete(service.K8s.ClientMap, "default")
		}
		service.K8s.SetDefaultClusterForTest("")
	})

	_, _ = service.EnsureBootstrapAdmin(context.Background(), nil)
	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	var tokResp struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	wSA := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, config.AdminUser, config.AdminPwd))
	_ = json.Unmarshal(wSA.Body.Bytes(), &tokResp)
	saTok := tokResp.Data.Token
	_ = doJSONReq(r, http.MethodPut, "/api/auth/password", saTok, fmt.Sprintf(`{"old_password":%q,"new_password":"SuperAdminPass1!"}`, config.AdminPwd))

	// Create 3 test users: pod.read, market.read, market.read+market.write
	createUserToken := func(code, username string, scopeType string, perms []string) string {
		permsJSON, _ := json.Marshal(perms)
		scopeLevel := "platform"
		if scopeType == "namespace" {
			scopeLevel = "namespace"
		}
		wRole := doJSONReq(r, http.MethodPost, "/api/iam/roles", saTok,
			fmt.Sprintf(`{"code":%q,"name":%q,"scope_level":%q,"permissions":%s}`, code, code, scopeLevel, string(permsJSON)))
		var roleRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
		_ = json.Unmarshal(wRole.Body.Bytes(), &roleRes)
		wUser := doJSONReq(r, http.MethodPost, "/api/iam/users", saTok,
			fmt.Sprintf(`{"username":%q,"display_name":%q,"password":"TestUserPass1!","must_change_password":false}`, username, username))
		var uRes struct{ Data struct{ ID string `json:"id"` } `json:"data"` }
		_ = json.Unmarshal(wUser.Body.Bytes(), &uRes)
		binding := fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"platform"}]}`, roleRes.Data.ID)
		if scopeType == "namespace" {
			binding = fmt.Sprintf(`{"bindings":[{"role_id":%q,"scope_type":"namespace","cluster":"default","namespaces":["demo-ns"]}]}`, roleRes.Data.ID)
		}
		_ = doJSONReq(r, http.MethodPut, "/api/iam/users/"+uRes.Data.ID+"/bindings", saTok, binding)
		wLogin := doJSONReq(r, http.MethodPost, "/api/login", "", fmt.Sprintf(`{"username":%q,"password":"TestUserPass1!"}`, username))
		var lr struct{ Data struct{ Token string `json:"token"` } `json:"data"` }
		_ = json.Unmarshal(wLogin.Body.Bytes(), &lr)
		return lr.Data.Token
	}
	podTok := createUserToken("pod_only_w3", "podw3", "namespace", []string{"pod.read"})
	readTok := createUserToken("mkt_read_w3", "mktreaderw3", "platform", []string{"market.read"})
	writeTok := createUserToken("mkt_rw_w3", "mktwriterw3", "platform", []string{"market.read", "market.write"})

	// Seed app, chart versions, image artifacts (stored + evicted), S3 object, and cluster registry
	ctx := context.Background()
	_ = s3Cli.MakeBucket(ctx, config.DefaultMarketS3Bucket, minio.MakeBucketOptions{})
	_, _ = s3Cli.PutObject(ctx, config.DefaultMarketS3Bucket, "images/sha256-pin.tar", bytes.NewReader([]byte("tar-bytes")), 9, minio.PutObjectOptions{})
	_, _ = s3Cli.PutObject(ctx, config.DefaultMarketS3Bucket, "charts/app_w3/2.0.0-gpu.tgz", bytes.NewReader([]byte("chart-bytes")), 11, minio.PutObjectOptions{})
	_ = mktRepo.UpsertApp(ctx, &store.MarketApp{
		ID: "app_w3", Slug: "w3-demo", DisplayName: "W3 Demo", LatestVersion: "2.0.0",
	})
	_ = mktRepo.UpsertChartVersion(ctx, &store.MarketChartVersion{
		ID: "cv_w3_1", AppID: "app_w3", Version: "1.0.0", Variant: "default", Status: "active", ChartObjectKey: "charts/app_w3/1.0.0.tgz",
	})
	_ = mktRepo.UpsertChartVersion(ctx, &store.MarketChartVersion{
		ID: "cv_w3_2", AppID: "app_w3", Version: "2.0.0", Variant: "gpu", Status: "active", ChartObjectKey: "charts/app_w3/2.0.0-gpu.tgz",
	})
	_ = mktRepo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{
		ID: "mia_pin", ChartVersionID: "cv_w3_1", SourceImage: "docker.io/lib/busybox:1.36",
		Digest: "sha256:1111", TarObjectKey: "images/sha256-pin.tar", TarSize: 9, TarStatus: "stored",
	})
	_ = mktRepo.UpsertImageArtifact(ctx, &store.MarketImageArtifact{
		ID: "mia_evicted", ChartVersionID: "cv_w3_1", SourceImage: "docker.io/lib/alpine:3.19",
		Digest: "sha256:2222", TarObjectKey: "images/sha256-evicted.tar", TarSize: 9, TarStatus: "evicted",
	})
	_ = mktRepo.UpsertClusterRegistry(ctx, &store.ClusterRegistry{
		Cluster: "default", Name: "default-reg", RegistryType: "harbor", Endpoint: "registry.example.com", Project: "kubea", IsDefault: true,
	})

	// 1. RBAC: pod.read denied on all 5; market.read allowed on GET and denied on PUT/POST/DELETE
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/market/settings/storage", ""},
		{http.MethodPut, "/api/market/settings/storage", `{"image_retention_days":10}`},
		{http.MethodPost, "/api/market/settings/storage/cleanup", `{"dry_run":true}`},
		{http.MethodPut, "/api/market/images/mia_pin/pin", `{"pinned":true}`},
		{http.MethodDelete, "/api/market/apps/app_w3/charts/2.0.0?variant=gpu", ""},
	} {
		if w := doJSONReq(r, tc.method, tc.path, podTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("pod.read on %s %s expected 403, got %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	if w := doJSONReq(r, http.MethodGet, "/api/market/settings/storage", readTok, ""); w.Code != http.StatusOK {
		t.Fatalf("market.read GET storage expected 200, got %d %s", w.Code, w.Body.String())
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/market/settings/storage", `{"image_retention_days":10}`},
		{http.MethodPost, "/api/market/settings/storage/cleanup", `{"dry_run":true}`},
		{http.MethodPut, "/api/market/images/mia_pin/pin", `{"pinned":true}`},
		{http.MethodDelete, "/api/market/apps/app_w3/charts/2.0.0?variant=gpu", ""},
	} {
		if w := doJSONReq(r, tc.method, tc.path, readTok, tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("market.read on %s %s expected 403, got %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 2. PUT /api/market/settings/storage (invalid -> 400, valid -> 200 with MarketStorageOverview)
	if wBad := doJSONReq(r, http.MethodPut, "/api/market/settings/storage", writeTok, `{"image_retention_days":-1}`); wBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid storage settings expected 400, got %d %s", wBad.Code, wBad.Body.String())
	}
	wPut := doJSONReq(r, http.MethodPut, "/api/market/settings/storage", writeTok, `{"image_retention_days":14,"quota_warn_gib":20}`)
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/market/settings/storage expected 200, got %d %s", wPut.Code, wPut.Body.String())
	}
	var putOut struct {
		Msg  string                        `json:"msg"`
		Data service.MarketStorageOverview `json:"data"`
	}
	if err := json.Unmarshal(wPut.Body.Bytes(), &putOut); err != nil {
		t.Fatalf("decode PUT storage response: %v", err)
	}
	if putOut.Msg == "" || putOut.Data.Settings.ImageRetentionDays != 14 || putOut.Data.Settings.QuotaWarnGiB != 20 || putOut.Data.Settings.UpdatedBy != "mktwriterw3" {
		t.Fatalf("unexpected PUT storage overview: %+v", putOut)
	}

	// 3. PUT /api/market/images/:imageId/pin (pin -> pinned, unpin -> stored, evicted -> 409)
	wPin := doJSONReq(r, http.MethodPut, "/api/market/images/mia_pin/pin", writeTok, `{"pinned":true}`)
	if wPin.Code != http.StatusOK || !strings.Contains(wPin.Body.String(), `"tar_status":"pinned"`) {
		t.Fatalf("pin image expected 200 pinned, got %d %s", wPin.Code, wPin.Body.String())
	}
	wUnpin := doJSONReq(r, http.MethodPut, "/api/market/images/mia_pin/pin", writeTok, `{"pinned":false}`)
	if wUnpin.Code != http.StatusOK || !strings.Contains(wUnpin.Body.String(), `"tar_status":"stored"`) {
		t.Fatalf("unpin image expected 200 stored, got %d %s", wUnpin.Code, wUnpin.Body.String())
	}
	if wEvPin := doJSONReq(r, http.MethodPut, "/api/market/images/mia_evicted/pin", writeTok, `{"pinned":true}`); wEvPin.Code != http.StatusConflict {
		t.Fatalf("pin evicted image expected 409, got %d %s", wEvPin.Code, wEvPin.Body.String())
	}

	// 4. POST /api/market/settings/storage/cleanup (dry_run, empty body, and 429 Retry-After when Redis lock held)
	wDry := doJSONReq(r, http.MethodPost, "/api/market/settings/storage/cleanup", writeTok, `{"dry_run":true}`)
	if wDry.Code != http.StatusOK || !strings.Contains(wDry.Body.String(), `"dry_run":true`) {
		t.Fatalf("dry-run cleanup expected 200, got %d %s", wDry.Code, wDry.Body.String())
	}
	wEmptyGC := doJSONReq(r, http.MethodPost, "/api/market/settings/storage/cleanup", writeTok, "")
	if wEmptyGC.Code != http.StatusOK || !strings.Contains(wEmptyGC.Body.String(), `"dry_run":false`) {
		t.Fatalf("empty-body cleanup expected 200, got %d %s", wEmptyGC.Code, wEmptyGC.Body.String())
	}
	acquired, err := rs.AcquireLock(ctx, store.RedisKeyMarketStorageGCLock(), "other-pod", time.Minute)
	if err != nil || !acquired {
		t.Fatalf("seed GC lock failed: acquired=%v err=%v", acquired, err)
	}
	wBusy := doJSONReq(r, http.MethodPost, "/api/market/settings/storage/cleanup", writeTok, `{}`)
	if wBusy.Code != http.StatusTooManyRequests || wBusy.Header().Get("Retry-After") != "1" {
		t.Fatalf("GC busy expected 429 with Retry-After=1, got %d hdr=%q body=%s", wBusy.Code, wBusy.Header().Get("Retry-After"), wBusy.Body.String())
	}
	_, _ = rs.ReleaseLock(ctx, store.RedisKeyMarketStorageGCLock(), "other-pod")

	// 5. POST /api/market/images/:imageId/sync on evicted image with no live peer -> 410 Gone
	wGone := doJSONReq(r, http.MethodPost, "/api/market/images/mia_evicted/sync", writeTok, `{"cluster":"default"}`)
	if wGone.Code != http.StatusGone {
		t.Fatalf("sync evicted image expected 410 Gone, got %d %s", wGone.Code, wGone.Body.String())
	}

	// 6. DELETE /api/market/apps/:appId/charts/:version?variant=gpu -> 200, then 404
	wDel := doJSONReq(r, http.MethodDelete, "/api/market/apps/app_w3/charts/2.0.0?variant=gpu", writeTok, "")
	if wDel.Code != http.StatusOK || !strings.Contains(wDel.Body.String(), `"deleted":true`) {
		t.Fatalf("delete chart version expected 200 deleted=true, got %d %s", wDel.Code, wDel.Body.String())
	}
	if wDelAgain := doJSONReq(r, http.MethodDelete, "/api/market/apps/app_w3/charts/2.0.0?variant=gpu", writeTok, ""); wDelAgain.Code != http.StatusNotFound {
		t.Fatalf("delete already-deleted chart version expected 404, got %d %s", wDelAgain.Code, wDelAgain.Body.String())
	}
}
