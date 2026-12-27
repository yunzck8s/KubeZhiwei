package service

import (
	"context"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const quarantineGrace = 2 * time.Minute

// sweepQuarantine 必须先列 Pod，再在一个数据库快照中读取这些 Pod 的任务。
func (s *LogOOMAutoDumpService) sweepQuarantine(parent context.Context, client kubernetes.Interface, namespaces []string, cluster string, now time.Time) {
	if len(namespaces) == 0 {
		namespaces = []string{metav1.NamespaceAll}
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var candidates []*corev1.Pod
	var names []string
	observed := make(map[types.UID]time.Time)
	for _, ns := range namespaces {
		pods, err := client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: oomDumpQuarantineLabel + "=" + oomDumpQuarantineValue})
		if err != nil {
			logger.Warn("列出隔离 Pod 失败: %v", err)
			continue
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.DeletionTimestamp != nil || p.UID == "" || p.ResourceVersion == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, p.Annotations[oomDumpAtAnnotation])
			if err != nil {
				at = s.legacyQuarantine[p.UID]
				if at.IsZero() {
					at = now
				}
				observed[p.UID] = at
			}
			if now.Sub(at) < quarantineGrace {
				continue
			}
			candidates = append(candidates, p)
			names = append(names, p.Name)
		}
	}
	s.legacyQuarantine = observed
	if len(names) == 0 {
		return
	}
	records, ok := quarantineRecords(ctx, names)
	if !ok {
		return
	}
	for _, p := range candidates {
		id := p.Annotations[oomTaskAnnotation]
		if !quarantineProtected(cluster, p, id, records, now) {
			safeDeleteQuarantined(ctx, client, cluster, p, id)
		}
	}
}

func quarantineRecords(ctx context.Context, names []string) ([]store.OOMDumpRecord, bool) {
	rt := GetHARuntime()
	if rt != nil && rt.OOM != nil {
		rows, err := rt.OOM.QuarantineRecords(ctx, names)
		if err != nil {
			logger.Warn("查询隔离 Pod 任务失败，跳过清理: %v", err)
			return nil, false
		}
		return rows, true
	}
	if isHAEnabled() {
		logger.Warn("HA OOM 仓储未就绪，跳过清理")
		return nil, false
	}
	return nil, true
}

func quarantineProtected(cluster string, p *corev1.Pod, id string, rows []store.OOMDumpRecord, now time.Time) bool {
	if OOMDump != nil {
		OOMDump.recordsMu.RLock()
		defer OOMDump.recordsMu.RUnlock()
		for _, r := range OOMDump.records {
			if r.Namespace != p.Namespace || r.PodName != p.Name || r.PodUID != "" && r.PodUID != string(p.UID) || r.Cluster != "" && r.Cluster != cluster {
				continue
			}
			if OOMDump.cancels[r.ID] != nil || (!isHAEnabled() && r.Status != model.DumpStatusCompleted && r.Status != model.DumpStatusFailed) {
				return true
			}
		}
	}
	found := id == "" || !isHAEnabled()
	for _, r := range rows {
		if r.Namespace != p.Namespace || r.PodName != p.Name || r.Cluster != "" && r.Cluster != cluster || r.PodUID != "" && r.PodUID != string(p.UID) {
			continue
		}
		if r.ID == id && r.PodUID == string(p.UID) && r.Cluster == cluster {
			found = true
		}
		// 由现有回收器先判失联。已回收或异地取消的执行也要留足心跳保护期。
		switch model.DumpStatus(r.Status) {
		case model.DumpStatusCompleted:
		case model.DumpStatusFailed:
			if strings.Contains(r.ErrorMessage, "心跳超时") || strings.Contains(r.ErrorMessage, "任务已被取消") {
				last := r.CreatedAt
				if r.HeartbeatAt != nil {
					last = *r.HeartbeatAt
				}
				if now.Sub(last) < oomQuarantineActiveWindow {
					return true
				}
			}
		default:
			return true
		}
	}
	if !found {
		logger.Warn("隔离 Pod 缺少匹配任务，跳过清理: %s/%s", p.Namespace, p.Name)
	}
	return !found
}

func safeDeleteQuarantined(parent context.Context, client kubernetes.Interface, cluster string, expected *corev1.Pod, id string) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	pods := client.CoreV1().Pods(expected.Namespace)
	p, err := pods.Get(ctx, expected.Name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			logger.Warn("复核隔离 Pod 失败: %v", err)
		}
		return
	}
	if p.UID == "" || p.UID != expected.UID || p.ResourceVersion == "" || p.DeletionTimestamp != nil || p.Labels[oomDumpQuarantineLabel] != oomDumpQuarantineValue || p.Annotations[oomTaskAnnotation] != id {
		return
	}
	if expected.Labels[oomDumpQuarantineLabel] == oomDumpQuarantineValue && expected.Annotations[oomDumpAtAnnotation] != p.Annotations[oomDumpAtAnnotation] {
		return
	}
	records, ok := quarantineRecords(ctx, []string{p.Name})
	if !ok || quarantineProtected(cluster, p, id, records, time.Now()) {
		return
	}
	err = pods.Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID, ResourceVersion: &p.ResourceVersion}})
	if err != nil && !apierrors.IsNotFound(err) {
		logger.Warn("删除隔离 Pod 失败，留待下轮复核: %s/%s: %v", p.Namespace, p.Name, err)
	}
}
