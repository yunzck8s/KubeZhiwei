package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// dumpFailedRetryCooldown dump 执行失败（含超时、记录丢失）后的重试冷却，取代整个空窗期：
// 既不让一次失败挡住一整天，也避免持续失败时每次 OOM 都隔离、删 Pod
const dumpFailedRetryCooldown = time.Hour

// dumpWindow 一次自动 dump 开启的空窗期
type dumpWindow struct {
	DumpedAt time.Time `json:"dumped_at"`
	Image    string    `json:"image"`            // dump 时 OOM 容器的 "容器名=镜像"，用于识别发版
	Failed   bool      `json:"failed,omitempty"` // dump 执行失败，窗口缩短为 dumpFailedRetryCooldown
}

// span 窗口时长
func (w *dumpWindow) span(window time.Duration) time.Duration {
	if w.Failed {
		return dumpFailedRetryCooldown
	}
	return window
}

// DumpDeduplicator 空窗期去重：同一 Deployment dump 后，空窗期内再 OOM 不 dump；
// OOM Pod 的镜像与上次 dump 时不同（发版/回滚）视为新版本，放行并重新计窗。记录落盘，重启不丢。
type DumpDeduplicator struct {
	mu       sync.RWMutex
	windows  map[string]*dumpWindow // dedupKey -> 空窗期
	window   time.Duration
	filePath string
}

// NewDumpDeduplicator 创建去重服务并加载已落盘的空窗期；文件损坏时备份为 .corrupt-<ts> 并从空启动
func NewDumpDeduplicator(window time.Duration, filePath string) *DumpDeduplicator {
	d := &DumpDeduplicator{
		windows:  make(map[string]*dumpWindow),
		window:   window,
		filePath: filePath,
	}
	d.load()

	// 启动定期清理过期记录的goroutine
	go d.cleanupLoop()

	return d
}

// dedupKey 空窗期粒度：同一 Deployment（由 ReplicaSet owner 名去掉 pod-template-hash 后缀得到）。
// 非 Deployment 托管时退化为按 app 标签，再退化为按 Pod。
func dedupKey(pod *corev1.Pod, entry *OOMLogEntry) string {
	if owner := metav1.GetControllerOf(pod); owner != nil && owner.Kind == "ReplicaSet" {
		if hash := pod.Labels[podTemplateHashLabel]; hash != "" && strings.HasSuffix(owner.Name, "-"+hash) {
			return fmt.Sprintf("%s/deployment/%s", pod.Namespace, strings.TrimSuffix(owner.Name, "-"+hash))
		}
	}
	if entry.AppName != "" {
		return fmt.Sprintf("%s/app/%s", entry.Namespace, entry.AppName)
	}
	return fmt.Sprintf("%s/pod/%s", entry.Namespace, entry.PodName)
}

// oomContainerImage OOM 容器的 "容器名=镜像"（含原生 Sidecar）。非目标容器升级不算发版。
func oomContainerImage(pod *corev1.Pod, entry *OOMLogEntry) string {
	name := oomContainerName(pod, entry)
	for _, c := range PodRuntimeContainerSpecs(pod) {
		if c.Name == name {
			return name + "=" + c.Image
		}
	}
	return name + "="
}

// ShouldTriggerDump 检查是否应该触发dump
// 返回 (是否触发, 跳过原因)
func (d *DumpDeduplicator) ShouldTriggerDump(pod *corev1.Pod, entry *OOMLogEntry) (bool, string) {
	key := dedupKey(pod, entry)
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		win, err := rt.OOM.GetWindow(ctx, key)
		cancel()
		if errors.Is(err, store.ErrNotFound) {
			d.mu.Lock()
			delete(d.windows, key)
			d.mu.Unlock()
			return true, ""
		}
		if err == nil && win != nil {
			w := &dumpWindow{DumpedAt: win.DumpedAt, Image: win.Image, Failed: win.Failed}
			d.mu.Lock()
			d.windows[key] = w
			d.mu.Unlock()
			return d.evalWindow(key, w, pod, entry)
		}
	}

	d.mu.RLock()
	w, ok := d.windows[key]
	if ok {
		cp := *w
		d.mu.RUnlock()
		return d.evalWindow(key, &cp, pod, entry)
	}
	d.mu.RUnlock()
	return true, ""
}

func (d *DumpDeduplicator) evalWindow(key string, w *dumpWindow, pod *corev1.Pod, entry *OOMLogEntry) (bool, string) {
	elapsed := time.Since(w.DumpedAt)
	span := w.span(d.window)
	if elapsed >= span {
		return true, ""
	}
	// 只认上次 dump 之后创建的 Pod：滚动发版期间残留的旧版本 Pod 镜像也不同，不能让新旧交替来回 dump
	if image := oomContainerImage(pod, entry); pod.CreationTimestamp.Time.After(w.DumpedAt) && image != w.Image {
		logger.Info("%s 空窗期内镜像已变化，视为新版本，放行: %s -> %s", key, w.Image, image)
		return true, ""
	}
	kind := "空窗期"
	if w.Failed {
		kind = "dump失败重试冷却"
	}
	return false, fmt.Sprintf("%s在%s内（上次dump于%s），剩余 %v",
		key, kind, w.DumpedAt.Format(time.RFC3339), (span - elapsed).Round(time.Second))
}

// RecordDump 记录一次dump触发，开启新的空窗期；返回的时间作为 MarkFailed 的 token
func (d *DumpDeduplicator) RecordDump(pod *corev1.Pod, entry *OOMLogEntry) time.Time {
	key := dedupKey(pod, entry)
	// MySQL oom_dump_windows.dumped_at 为 DATETIME(3) 毫秒精度，必须截断以确保 MarkFailed 精确匹配 token
	now := time.Now().UTC().Truncate(time.Millisecond)
	img := oomContainerImage(pod, entry)

	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := rt.OOM.UpsertWindow(ctx, &store.OOMDumpWindow{
			DedupKey: key,
			DumpedAt: now,
			Image:    img,
			Failed:   false,
		}); err != nil {
			logger.Warn("[HA] 写入 OOM 空窗期到 MySQL 失败 (%s): %v", key, err)
		}
		cancel()
	}

	d.mu.Lock()
	d.windows[key] = &dumpWindow{DumpedAt: now, Image: img}
	d.saveLocked()
	d.mu.Unlock()

	logger.Info("记录dump触发，开启空窗期: %s, %v", key, d.window)
	return now
}

// MarkFailed dump 执行失败：把 token 对应的空窗期缩短为失败重试冷却。
// 窗口已被之后的 dump 覆盖（token 不符）时不动
func (d *DumpDeduplicator) MarkFailed(pod *corev1.Pod, entry *OOMLogEntry, token time.Time) {
	key := dedupKey(pod, entry)
	tok := token.UTC().Truncate(time.Millisecond)

	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		updated, err := rt.OOM.MarkWindowFailed(ctx, key, tok)
		cancel()
		if err != nil {
			logger.Warn("[HA] 标记 MySQL OOM 空窗期失败 (%s): %v", key, err)
		} else if updated {
			d.mu.Lock()
			if w, ok := d.windows[key]; ok && w.DumpedAt.Equal(tok) {
				w.Failed = true
			}
			d.mu.Unlock()
			logger.Info("dump失败，空窗期缩短为重试冷却: %s, %v", key, dumpFailedRetryCooldown)
		}
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	w, ok := d.windows[key]
	if !ok || !w.DumpedAt.Equal(tok) {
		return
	}
	w.Failed = true
	d.saveLocked()

	logger.Info("dump失败，空窗期缩短为重试冷却: %s, %v", key, dumpFailedRetryCooldown)
}

// GetStats 获取去重统计信息
func (d *DumpDeduplicator) GetStats() map[string]interface{} {
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, err := rt.OOM.ListWindows(ctx)
		cancel()
		if err == nil {
			activeWindows := 0
			for _, row := range rows {
				w := &dumpWindow{DumpedAt: row.DumpedAt, Image: row.Image, Failed: row.Failed}
				if time.Since(w.DumpedAt) < w.span(d.window) {
					activeWindows++
				}
			}
			return map[string]interface{}{
				"active_dump_windows": activeWindows,
				"dump_window_hours":   d.window.Hours(),
			}
		}
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	activeWindows := 0
	for _, w := range d.windows {
		if time.Since(w.DumpedAt) < w.span(d.window) {
			activeWindows++
		}
	}

	return map[string]interface{}{
		"active_dump_windows": activeWindows,
		"dump_window_hours":   d.window.Hours(),
	}
}

// cleanupLoop 定期清理过期记录
func (d *DumpDeduplicator) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for range ticker.C {
		d.cleanup()
	}
}

// cleanup 清理过期的空窗期记录
func (d *DumpDeduplicator) cleanup() {
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = rt.OOM.DeleteExpiredWindows(ctx, time.Now().UTC().Add(-d.window))
		cancel()
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	removed := 0
	for key, w := range d.windows {
		if time.Since(w.DumpedAt) >= w.span(d.window) {
			delete(d.windows, key)
			removed++
		}
	}
	if removed > 0 {
		d.saveLocked()
	}

	logger.Debug("去重记录清理完成: windows=%d", len(d.windows))
}

// Reset 重置所有记录（用于测试或手动重置）
func (d *DumpDeduplicator) Reset() {
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = rt.OOM.DeleteExpiredWindows(ctx, time.Now().UTC().Add(24*time.Hour))
		cancel()
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	d.windows = make(map[string]*dumpWindow)
	d.saveLocked()

	logger.Info("去重记录已重置")
}

// load 加载落盘的空窗期
func (d *DumpDeduplicator) load() {
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, err := rt.OOM.ListWindows(ctx)
		cancel()
		if err == nil {
			for _, r := range rows {
				d.windows[r.DedupKey] = &dumpWindow{DumpedAt: r.DumpedAt, Image: r.Image, Failed: r.Failed}
			}
			logger.Info("[HA] 已从 MySQL 加载空窗期记录: %d 条", len(d.windows))
			return
		}
		logger.Warn("[HA] 从 MySQL 加载空窗期记录失败: %v", err)
	}
	if d.filePath == "" {
		return
	}
	raw, err := os.ReadFile(d.filePath)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Error("读取空窗期记录失败，从空启动: %v", err)
		}
		return
	}
	if len(raw) == 0 {
		return
	}
	var windows map[string]*dumpWindow
	if err := json.Unmarshal(raw, &windows); err != nil {
		backup := d.filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(d.filePath, backup); rerr != nil {
			logger.Error("空窗期记录文件损坏且备份失败: %v（原始错误: %v）", rerr, err)
		} else {
			logger.Error("空窗期记录文件损坏，已备份到 %s 并从空启动", backup)
		}
		return
	}
	for key, w := range windows {
		if w != nil {
			d.windows[key] = w
		}
	}
	logger.Info("已加载空窗期记录: %d 条", len(d.windows))
}

// saveLocked 原子落盘（调用方须持写锁）；失败只记日志，不影响 dump 流程
func (d *DumpDeduplicator) saveLocked() {
	if rt := GetHARuntime(); rt != nil && rt.OOM != nil {
		return
	}
	if d.filePath == "" {
		return
	}
	if err := d.writeFileLocked(); err != nil {
		logger.Error("空窗期记录落盘失败: %v", err)
	}
}

func (d *DumpDeduplicator) writeFileLocked() error {
	if dir := filepath.Dir(d.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(d.windows, "", "  ")
	if err != nil {
		return err
	}
	tmp := d.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return os.Rename(tmp, d.filePath)
}
