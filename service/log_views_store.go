package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	defaultLogSavedViewsFile = "./data/log_saved_views.json"
	maxCustomSavedViews      = 100
	maxSavedViewNameRunes    = 64
	maxSavedViewQueryBytes   = 2048
	maxSavedViewColumns      = 20
	logViewsSaveCacheWarning = "日志视图已保存至集群并生效，但本地缓存更新失败；重启后将从集群恢复"
)

// LogSavedView 表示跨团队共享的日志探索保存视图（含系统内置与团队自定义视图）。
type LogSavedView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Query       string   `json:"query"`
	TimeRange   string   `json:"time_range"`
	ViewMode    string   `json:"view_mode"`
	Columns     []string `json:"columns"`
	Builtin     bool     `json:"builtin"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
	UpdatedBy   string   `json:"updated_by,omitempty"`
}

var (
	// ErrLogViewsPersistence 表示 ConfigMap/本地缓存持久化失败（控制器映射为 HTTP 500）。
	ErrLogViewsPersistence = errors.New("日志视图持久化失败")
	// ErrLogViewNotFound 表示目标自定义视图不存在。
	ErrLogViewNotFound = errors.New("日志视图不存在")
	// ErrLogViewBuiltinImmutable 表示尝试修改、删除或占用内置视图 ID。
	ErrLogViewBuiltinImmutable = errors.New("内置日志视图不允许修改或删除")
	// ErrLogViewValidation 表示保存视图参数不合法或超出容量限制。
	ErrLogViewValidation = errors.New("日志视图参数校验失败")

	savedViewIDPattern       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	validSavedViewTimeRanges = map[string]bool{"15m": true, "30m": true, "1h": true, "6h": true, "24h": true, "7d": true}
	validSavedViewModes      = map[string]bool{"list": true, "patterns": true, "analytics": true}
)

type logSavedViewsPayload struct {
	Views []LogSavedView `json:"views"`
}

var builtinLogSavedViews = []LogSavedView{
	{ID: "builtin-errors-15m", Name: "全集群近 15m ERROR 概览", Description: "快速排查近 15 分钟全集群错误级别日志", Query: "status:error", TimeRange: "15m", ViewMode: "list", Columns: []string{}, Builtin: true},
	{ID: "builtin-oom-crash", Name: "OOM / 崩溃 / 异常重启信号", Description: "排查 OutOfMemoryError、OOMKilled、CrashLoopBackOff、Panic 与内核杀进程信号", Query: `(OutOfMemoryError OR OOMKilled OR CrashLoopBackOff OR "Killed process" OR panic OR SIGKILL)`, TimeRange: "1h", ViewMode: "list", Columns: []string{}, Builtin: true},
	{ID: "builtin-middleware-errors", Name: "中间件慢查询与运行报错", Description: "聚焦宿主机与中间件日志中的慢查询、警告与运行报错", Query: "source:middleware (status:error OR status:warn OR log_type:slow OR Query_time)", TimeRange: "1h", ViewMode: "list", Columns: []string{}, Builtin: true},
	{ID: "builtin-gateway-5xx", Name: "网关与服务端 5xx 超时异常", Description: "排查 502/503/504、服务端 5xx 状态码与请求超时", Query: `(status:error OR "status=50" OR " 502 " OR " 503 " OR " 504 " OR timeout OR "deadline exceeded")`, TimeRange: "30m", ViewMode: "list", Columns: []string{}, Builtin: true},
}

func isBuiltinLogSavedViewID(id string) bool {
	t := strings.TrimSpace(id)
	return strings.HasPrefix(t, "builtin-") || findSavedViewIndex(builtinLogSavedViews, t) >= 0
}

func (v LogSavedView) clone() LogSavedView {
	cp := v
	if len(v.Columns) == 0 {
		cp.Columns = []string{}
	} else {
		cp.Columns = append([]string(nil), v.Columns...)
	}
	return cp
}

func cloneLogSavedViews(in []LogSavedView) []LogSavedView {
	out := make([]LogSavedView, len(in))
	for i, item := range in {
		out[i] = item.clone()
	}
	return out
}

func findSavedViewIndex(views []LogSavedView, id string) int {
	for i := range views {
		if views[i].ID == id {
			return i
		}
	}
	return -1
}

func validateTargetSavedViewID(id string) (string, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return "", fmt.Errorf("%w: 视图 ID 不能为空", ErrLogViewValidation)
	}
	if isBuiltinLogSavedViewID(targetID) {
		return "", fmt.Errorf("%w: %s", ErrLogViewBuiltinImmutable, targetID)
	}
	return targetID, nil
}

func normalizeAndValidateLogSavedView(in LogSavedView) (LogSavedView, error) {
	out := LogSavedView{
		ID: strings.TrimSpace(in.ID), Name: strings.TrimSpace(in.Name),
		Description: strings.TrimSpace(in.Description), Query: strings.TrimSpace(in.Query),
		TimeRange: strings.TrimSpace(in.TimeRange), ViewMode: strings.TrimSpace(in.ViewMode),
		UpdatedAt: strings.TrimSpace(in.UpdatedAt), UpdatedBy: strings.TrimSpace(in.UpdatedBy),
	}
	if out.TimeRange == "" {
		out.TimeRange = "15m"
	}
	if out.ViewMode == "" {
		out.ViewMode = "list"
	}
	switch {
	case out.Name == "" || utf8.RuneCountInString(out.Name) > maxSavedViewNameRunes:
		return LogSavedView{}, fmt.Errorf("%w: 视图名称须为 1~%d 个字符", ErrLogViewValidation, maxSavedViewNameRunes)
	case utf8.RuneCountInString(out.Description) > 256:
		return LogSavedView{}, fmt.Errorf("%w: 视图描述不能超过 256 个字符", ErrLogViewValidation)
	case len(out.Query) > maxSavedViewQueryBytes:
		return LogSavedView{}, fmt.Errorf("%w: 查询语句不能超过 %d 字节", ErrLogViewValidation, maxSavedViewQueryBytes)
	case !validSavedViewTimeRanges[out.TimeRange]:
		return LogSavedView{}, fmt.Errorf("%w: 不支持的时间范围 %q", ErrLogViewValidation, out.TimeRange)
	case !validSavedViewModes[out.ViewMode]:
		return LogSavedView{}, fmt.Errorf("%w: 不支持的视图模式 %q", ErrLogViewValidation, out.ViewMode)
	case len(in.Columns) > maxSavedViewColumns:
		return LogSavedView{}, fmt.Errorf("%w: 展示列不能超过 %d 项", ErrLogViewValidation, maxSavedViewColumns)
	}
	cols, seen := make([]string, 0, len(in.Columns)), make(map[string]struct{}, len(in.Columns))
	for _, rawCol := range in.Columns {
		col := strings.TrimSpace(rawCol)
		if col == "" {
			continue
		}
		if len(col) > 128 {
			return LogSavedView{}, fmt.Errorf("%w: 列名 %q 长度超过限制", ErrLogViewValidation, col)
		}
		if _, dup := seen[col]; !dup {
			seen[col] = struct{}{}
			cols = append(cols, col)
		}
	}
	out.Columns = cols
	if utf8.RuneCountInString(out.UpdatedBy) > maxSavedViewNameRunes {
		out.UpdatedBy = string([]rune(out.UpdatedBy)[:maxSavedViewNameRunes])
	}
	return out, nil
}

func parseLogSavedViewsPayload(raw []byte) ([]LogSavedView, error) {
	var payload logSavedViewsPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out, seen := make([]LogSavedView, 0, len(payload.Views)), make(map[string]struct{}, len(payload.Views))
	for _, item := range payload.Views {
		if isBuiltinLogSavedViewID(item.ID) {
			continue
		}
		norm, err := normalizeAndValidateLogSavedView(item)
		if err != nil {
			return nil, err
		}
		if !savedViewIDPattern.MatchString(norm.ID) {
			return nil, fmt.Errorf("%w: 存在非法自定义视图 ID %q", ErrLogViewValidation, item.ID)
		}
		if _, dup := seen[norm.ID]; !dup {
			seen[norm.ID] = struct{}{}
			out = append(out, norm)
		}
	}
	if len(out) > maxCustomSavedViews {
		return nil, fmt.Errorf("%w: 自定义视图数量超出上限 %d", ErrLogViewValidation, maxCustomSavedViews)
	}
	return out, nil
}

// LogSavedViewsManager 管理集群级共享日志保存视图（ConfigMap 为唯一事实源 + 本地 JSON 恢复缓存）。
type LogSavedViewsManager struct {
	mu            sync.RWMutex
	updateMu      sync.Mutex
	runtimeClient kubernetes.Interface
	loaded        bool
	filePath      string
	customViews   []LogSavedView
	lastWarning   string
}

var (
	logSavedViewsOnce sync.Once
	logSavedViewsMgr  *LogSavedViewsManager
)

// GlobalLogSavedViews 返回全局日志保存视图管理器单例。
func GlobalLogSavedViews() *LogSavedViewsManager {
	logSavedViewsOnce.Do(func() { logSavedViewsMgr = NewLogSavedViewsManager(defaultLogSavedViewsFile) })
	return logSavedViewsMgr
}

// NewLogSavedViewsManager 创建独立的日志保存视图管理器（便于测试隔离）。
func NewLogSavedViewsManager(cachePath string) *LogSavedViewsManager {
	p := strings.TrimSpace(cachePath)
	if p == "" {
		p = defaultLogSavedViewsFile
	}
	m := &LogSavedViewsManager{filePath: p, customViews: []LogSavedView{}}
	trackHALogViewsMgr(m)
	return m
}

// SetRuntimeClient 注入 Kubernetes 客户端（供单测隔离 ConfigMap 读写）。
func (m *LogSavedViewsManager) SetRuntimeClient(client kubernetes.Interface) {
	if m != nil {
		m.mu.Lock()
		m.runtimeClient = client
		m.mu.Unlock()
	}
}

func (m *LogSavedViewsManager) readSourceRaw(useConfigMap bool, filePath string) ([]byte, bool, error) {
	var loadErr error
	if useConfigMap {
		if cmData, ok, err := m.readConfigMap(); err != nil {
			loadErr = err
		} else if ok {
			return cmData, true, nil
		}
	}
	if strings.TrimSpace(filePath) != "" {
		if fdata, err := os.ReadFile(filePath); err == nil && len(fdata) > 0 {
			return fdata, false, loadErr
		}
	}
	return nil, false, loadErr
}

func logViewToRecord(v LogSavedView) store.LogSavedViewRecord {
	cols := []string{}
	if len(v.Columns) > 0 {
		cols = append([]string(nil), v.Columns...)
	}
	return store.LogSavedViewRecord{
		ID: v.ID, Name: v.Name, Description: v.Description, Query: v.Query,
		TimeRange: v.TimeRange, ViewMode: v.ViewMode, Columns: cols,
		Builtin: v.Builtin, UpdatedAt: v.UpdatedAt, UpdatedBy: v.UpdatedBy,
	}
}

func recordToLogView(r store.LogSavedViewRecord) LogSavedView {
	cols := []string{}
	if len(r.Columns) > 0 {
		cols = append([]string(nil), r.Columns...)
	}
	return LogSavedView{
		ID: r.ID, Name: r.Name, Description: r.Description, Query: r.Query,
		TimeRange: r.TimeRange, ViewMode: r.ViewMode, Columns: cols,
		Builtin: r.Builtin, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy,
	}
}

func logViewsEqual(a, b LogSavedView) bool {
	if a.ID != b.ID || a.Name != b.Name || a.Description != b.Description || a.Query != b.Query ||
		a.TimeRange != b.TimeRange || a.ViewMode != b.ViewMode || a.Builtin != b.Builtin ||
		a.UpdatedAt != b.UpdatedAt || a.UpdatedBy != b.UpdatedBy || len(a.Columns) != len(b.Columns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	return true
}

func syncLogViewUpsertsHA(baseViews, nextViews []LogSavedView, repo store.AlertRepository) error {
	baseByID := make(map[string]LogSavedView, len(baseViews))
	for _, v := range baseViews {
		baseByID[v.ID] = v
	}
	for _, v := range nextViews {
		if prev, ok := baseByID[v.ID]; ok && logViewsEqual(prev, v) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		rec := logViewToRecord(v)
		err := repo.UpsertLogSavedView(ctx, &rec)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *LogSavedViewsManager) loadViewsFromHALocked() ([]LogSavedView, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return nil, errors.New("HA alerts repo unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recs, err := rt.Alerts.ListLogSavedViews(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]LogSavedView, 0, len(recs))
	for _, r := range recs {
		if isBuiltinLogSavedViewID(r.ID) {
			continue
		}
		out = append(out, recordToLogView(r))
	}
	return out, nil
}

// ReloadFromHA 从 MySQL 重新加载日志保存视图缓存
func (m *LogSavedViewsManager) ReloadFromHA() error {
	if m == nil {
		return nil
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	views, err := m.loadViewsFromHALocked()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.customViews, m.lastWarning, m.loaded = cloneLogSavedViews(views), "", true
	m.mu.Unlock()
	return nil
}

func (m *LogSavedViewsManager) isLoaded() (bool, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.loaded, m.filePath
}

func (m *LogSavedViewsManager) ensureLoaded(useConfigMap bool) {
	if loaded, _ := m.isLoaded(); loaded {
		return
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	loaded, filePath := m.isLoaded()
	if loaded {
		return
	}
	if useConfigMap {
		if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
			views, err := m.loadViewsFromHALocked()
			if err == nil {
				m.mu.Lock()
				m.customViews, m.lastWarning, m.loaded = cloneLogSavedViews(views), "", true
				m.mu.Unlock()
				return
			}
			m.mu.Lock()
			m.lastWarning = "无法从数据库读取日志保存视图，当前仅展示内置视图"
			m.mu.Unlock()
			return
		}
	}
	raw, fromCM, loadErr := m.readSourceRaw(useConfigMap, filePath)
	parsed, warning := []LogSavedView{}, ""
	if len(raw) == 0 && loadErr != nil {
		warning = "无法读取集群中的日志保存视图，当前仅展示内置视图；请确认集群连接和配置读取权限"
	} else if len(raw) > 0 {
		if views, err := parseLogSavedViewsPayload(raw); err != nil {
			warning = "已保存的日志视图格式错误，当前仅展示内置视图"
		} else {
			parsed = views
			if useConfigMap && loadErr != nil {
				warning = "无法读取集群中的日志保存视图，已从本地缓存恢复；集群持久化状态尚未确认"
			} else if useConfigMap && !fromCM {
				if normRaw, err := json.MarshalIndent(logSavedViewsPayload{Views: parsed}, "", "  "); err != nil || m.writeConfigMap(normRaw) != nil {
					warning = "已从本地缓存恢复日志保存视图，但同步到集群失败；请检查配置保存权限"
				}
			} else if useConfigMap {
				if tp, err := prepareLogViewsCache(filePath, raw); err != nil || (tp != "" && func() error { defer os.Remove(tp); return os.Rename(tp, filePath) }() != nil) {
					warning = "日志视图已从集群恢复，但本地缓存更新失败；重启后仍将从集群恢复"
					log.Printf("从集群恢复日志保存视图后更新本地缓存失败")
				}
			}
		}
	}
	m.mu.Lock()
	m.customViews, m.lastWarning, m.loaded = parsed, warning, (loadErr == nil)
	m.mu.Unlock()
}

// List 返回全部保存视图（固定先返回 4 条只读内置视图，再返回团队自定义视图）与持久化降级告警。
func (m *LogSavedViewsManager) List() ([]LogSavedView, string, error) { return m.listInternal(true) }

func (m *LogSavedViewsManager) listInternal(useConfigMap bool) ([]LogSavedView, string, error) {
	if m == nil {
		return cloneLogSavedViews(builtinLogSavedViews), "", nil
	}
	m.ensureLoaded(useConfigMap)
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]LogSavedView, 0, len(builtinLogSavedViews)+len(m.customViews))
	out = append(out, cloneLogSavedViews(builtinLogSavedViews)...)
	return append(out, cloneLogSavedViews(m.customViews)...), m.lastWarning, nil
}

// Create 新增自定义团队日志视图并严格先写入 ConfigMap 持久化。
func (m *LogSavedViewsManager) Create(view LogSavedView) (LogSavedView, string, error) {
	return m.createInternal(view, true)
}

func (m *LogSavedViewsManager) createInternal(view LogSavedView, syncConfigMap bool) (LogSavedView, string, error) {
	norm, err := normalizeAndValidateLogSavedView(view)
	if err != nil {
		return LogSavedView{}, "", err
	}
	if norm.ID != "" {
		if isBuiltinLogSavedViewID(norm.ID) {
			return LogSavedView{}, "", fmt.Errorf("%w: 视图 ID %q 与内置视图冲突", ErrLogViewBuiltinImmutable, norm.ID)
		}
		if !savedViewIDPattern.MatchString(norm.ID) {
			return LogSavedView{}, "", fmt.Errorf("%w: 非法视图 ID %q", ErrLogViewValidation, norm.ID)
		}
	}
	var created LogSavedView
	warning, err := m.mutateInternal(syncConfigMap, func(cur []LogSavedView) ([]LogSavedView, error) {
		if len(cur) >= maxCustomSavedViews {
			return nil, fmt.Errorf("%w: 自定义视图数量已达上限 (%d)", ErrLogViewValidation, maxCustomSavedViews)
		}
		id := norm.ID
		if id != "" && findSavedViewIndex(cur, id) >= 0 {
			return nil, fmt.Errorf("%w: 视图 ID %q 已存在", ErrLogViewValidation, id)
		}
		for id == "" {
			if cand := "view-" + uuid.NewString()[:8]; findSavedViewIndex(cur, cand) < 0 {
				id = cand
			}
		}
		norm.ID, norm.Builtin, norm.UpdatedAt = id, false, time.Now().Format(time.RFC3339)
		created = norm.clone()
		return append(cloneLogSavedViews(cur), created), nil
	})
	return created, warning, err
}

// Update 更新指定 ID 的自定义视图并严格先写入 ConfigMap 持久化；内置视图不可编辑。
func (m *LogSavedViewsManager) Update(id string, view LogSavedView) (LogSavedView, string, error) {
	norm, err := normalizeAndValidateLogSavedView(view)
	if err != nil {
		return LogSavedView{}, "", err
	}
	var updated LogSavedView
	warning, err := m.mutateByID(id, func(cur []LogSavedView, idx int) ([]LogSavedView, error) {
		norm.ID, norm.Builtin, norm.UpdatedAt = cur[idx].ID, false, time.Now().Format(time.RFC3339)
		next := cloneLogSavedViews(cur)
		next[idx] = norm.clone()
		updated = next[idx].clone()
		return next, nil
	})
	return updated, warning, err
}

// Delete 删除指定 ID 的自定义视图并严格先写入 ConfigMap 持久化；内置视图不可删除。
func (m *LogSavedViewsManager) Delete(id string) (string, error) {
	targetID, err := validateTargetSavedViewID(id)
	if err != nil {
		return "", err
	}
	return m.mutateInternal(true, func(cur []LogSavedView) ([]LogSavedView, error) {
		idx := findSavedViewIndex(cur, targetID)
		if idx < 0 {
			return nil, fmt.Errorf("%w: %s", ErrLogViewNotFound, targetID)
		}
		if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := rt.Alerts.DeleteLogSavedView(ctx, targetID); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrLogViewsPersistence, err)
			}
		}
		return append(cloneLogSavedViews(cur[:idx]), cloneLogSavedViews(cur[idx+1:])...), nil
	})
}

func (m *LogSavedViewsManager) mutateByID(id string, applyAt func(cur []LogSavedView, idx int) ([]LogSavedView, error)) (string, error) {
	targetID, err := validateTargetSavedViewID(id)
	if err != nil {
		return "", err
	}
	return m.mutateInternal(true, func(cur []LogSavedView) ([]LogSavedView, error) {
		idx := findSavedViewIndex(cur, targetID)
		if idx < 0 {
			return nil, fmt.Errorf("%w: %s", ErrLogViewNotFound, targetID)
		}
		return applyAt(cur, idx)
	})
}

func (m *LogSavedViewsManager) mutateInternal(syncConfigMap bool, applyFn func(cur []LogSavedView) ([]LogSavedView, error)) (string, error) {
	if m == nil {
		return "", fmt.Errorf("%w: 视图管理器未初始化", ErrLogViewsPersistence)
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()

	if syncConfigMap {
		if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
			baseViews, err := m.loadViewsFromHALocked()
			if err != nil {
				return "", fmt.Errorf("%w: %w", ErrLogViewsPersistence, err)
			}
			nextViews, err := applyFn(baseViews)
			if err != nil {
				return "", err
			}
			if err := syncLogViewUpsertsHA(baseViews, nextViews, rt.Alerts); err != nil {
				return "", fmt.Errorf("%w: %w", ErrLogViewsPersistence, err)
			}
			m.mu.Lock()
			m.loaded, m.customViews, m.lastWarning = true, cloneLogSavedViews(nextViews), ""
			m.mu.Unlock()
			publishHAInvalidate("log_views")
			return "", nil
		}
	}

	baseViews, err := m.loadBaselineForMutationLocked(syncConfigMap)
	if err != nil {
		return "", err
	}
	nextViews, err := applyFn(baseViews)
	if err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(logSavedViewsPayload{Views: cloneLogSavedViews(nextViews)}, "", "  ")
	if err != nil {
		return "", err
	}
	if len(raw) > 512<<10 {
		return "", fmt.Errorf("%w: 保存视图总大小超出限制 (512 KiB)", ErrLogViewValidation)
	}
	tempPath, cacheErr := prepareLogViewsCache(m.filePath, raw)
	if tempPath != "" {
		defer os.Remove(tempPath)
	}
	if syncConfigMap {
		if err := m.writeConfigMap(raw); err != nil {
			return "", fmt.Errorf("%w: %w", ErrLogViewsPersistence, err)
		}
	} else if cacheErr != nil {
		return "", fmt.Errorf("%w: 保存本地缓存失败: %w", ErrLogViewsPersistence, cacheErr)
	}
	if cacheErr == nil && tempPath != "" {
		cacheErr = os.Rename(tempPath, m.filePath)
	}
	warning := ""
	if cacheErr != nil {
		if !syncConfigMap {
			return "", fmt.Errorf("%w: 更新本地缓存失败: %w", ErrLogViewsPersistence, cacheErr)
		}
		warning = logViewsSaveCacheWarning
		log.Printf("日志视图已保存至集群，但更新本地缓存失败: %v", cacheErr)
	}
	m.mu.Lock()
	m.loaded, m.customViews, m.lastWarning = true, cloneLogSavedViews(nextViews), warning
	m.mu.Unlock()
	return warning, nil
}

func (m *LogSavedViewsManager) loadBaselineForMutationLocked(syncConfigMap bool) ([]LogSavedView, error) {
	loaded, filePath := m.isLoaded()
	if loaded {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return cloneLogSavedViews(m.customViews), nil
	}
	raw, _, loadErr := m.readSourceRaw(syncConfigMap, filePath)
	if syncConfigMap && loadErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrLogViewsPersistence, loadErr)
	}
	if len(raw) == 0 {
		return []LogSavedView{}, nil
	}
	parsed, err := parseLogSavedViewsPayload(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: 已保存日志视图解析失败: %w", ErrLogViewsPersistence, err)
	}
	return parsed, nil
}

func prepareLogViewsCache(filePath string, raw []byte) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", nil
	}
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".log-saved-views-*.json")
	if err != nil {
		return "", err
	}
	tp := f.Name()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		_ = os.Remove(tp)
		return "", err
	}
	return tp, nil
}

func (m *LogSavedViewsManager) resolveClient() (kubernetes.Interface, error) {
	m.mu.RLock()
	cli := m.runtimeClient
	m.mu.RUnlock()
	if cli != nil {
		return cli, nil
	}
	cs, err := K8s.GetClient("")
	if err != nil || cs == nil {
		return nil, fmt.Errorf("集群客户端不可用: %v", err)
	}
	return cs, nil
}

func (m *LogSavedViewsManager) readConfigMap() ([]byte, bool, error) {
	client, err := m.resolveClient()
	if err != nil {
		return nil, false, fmt.Errorf("日志视图 ConfigMap %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ns := resolveRuntimeStateNamespace()
	cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	raw := strings.TrimSpace(cm.Data[RuntimeStateKeyLogSavedViews])
	return []byte(raw), raw != "", nil
}

func (m *LogSavedViewsManager) writeConfigMap(raw []byte) error {
	client, err := m.resolveClient()
	if err != nil {
		return fmt.Errorf("保存日志视图 ConfigMap 失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ns := resolveRuntimeStateNamespace()
	cms := client.CoreV1().ConfigMaps(ns)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		cm, err := cms.Get(ctx, runtimeStateConfigMapName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = cms.Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/managed-by": "kubea"}},
				Data:       map[string]string{RuntimeStateKeyLogSavedViews: string(raw)},
			}, metav1.CreateOptions{})
		} else if err == nil {
			if cm.Data == nil {
				cm.Data = map[string]string{}
			}
			cm.Data[RuntimeStateKeyLogSavedViews] = string(raw)
			_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		}
		if err == nil {
			return nil
		}
		lastErr = err
		if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
			break
		}
	}
	return fmt.Errorf("保存日志视图 ConfigMap 失败: %w", lastErr)
}
