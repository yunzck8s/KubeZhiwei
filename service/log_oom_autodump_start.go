package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

const oomTaskAnnotation = "kubea.io/oom-dump-id"

type oomHookSourceKey struct{}
type oomHookSource struct {
	uid types.UID
	ip  string
}

func validNativeHookContainer(p *corev1.Pod, requested, selected string) bool {
	if p.Annotations["kubea.io/oom-native"] == "" {
		return true
	}
	return requested != "" && requested == selected && !isKnownSidecarContainer(selected)
}

func nativeHookTarget(p *corev1.Pod, e *OOMLogEntry) bool {
	return e.FromHook && e.Container != "" && p.Annotations["kubea.io/oom-native"] == e.Container
}

func validDumpSource(ctx context.Context, p *corev1.Pod, e *OOMLogEntry, cfg *config.LogOOMAutoDumpConfig) bool {
	if src, ok := ctx.Value(oomHookSourceKey{}).(oomHookSource); ok && (src.uid == "" || src.uid != p.UID || !isEligibleHookPod(p, src.ip)) {
		return false
	}
	if !nativeHookTarget(p, e) {
		return podNotDumpableReason(p, e) == ""
	}
	cs, found := FindPodContainerStatus(p, e.Container)
	if !found || !isEligibleHookPod(p, p.Status.PodIP) {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := probeNativeDump(probeCtx, K8s.Normalize(oomDefaultCluster(cfg)), p)
	if err != nil {
		logger.Warn("原生Dump文件探测失败: %v", err)
		return false
	}
	e.heapIdentity = st.identity
	return nativeDumpAvailable(cs, e.HookContainerID, st.state != "absent")
}

func nativeDumpAvailable(cs corev1.ContainerStatus, original string, exists bool) bool {
	return exists || (original != "" && cs.ContainerID == original && cs.RestartCount == 0 && cs.State.Running != nil)
}

func (s *LogOOMAutoDumpService) prepareAndStart(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod, e *OOMLogEntry) (*model.TriggerDumpResponse, bool, error) {
	cluster := K8s.Normalize(oomDefaultCluster(s.config))
	req := &model.TriggerDumpRequest{Cluster: cluster, Namespace: pod.Namespace, PodName: pod.Name, ContainerName: e.Container, DumpType: model.DumpTypeAuto, OccurredAt: e.Timestamp}
	var job *preparedDump
	var resp *model.TriggerDumpResponse
	var err error
	if s.dumpTrigger != nil {
		resp, err = s.dumpTrigger(ctx, cluster, req)
	} else {
		if OOMDump == nil {
			return nil, false, fmt.Errorf("OOMDump 服务未就绪")
		}
		job, err = OOMDump.prepareDump(cluster, pod, req)
		if err == nil {
			original := e.HookContainerID
			if cs, ok := FindPodContainerStatus(pod, e.Container); nativeHookTarget(pod, e) && ok && cs.RestartCount > 0 {
				original = ""
			}
			job.ctx = context.WithValue(job.ctx, oomContainerContextKey{}, original)
			job.ctx = context.WithValue(job.ctx, heapIdentityKey{}, e.heapIdentity)
			resp = &model.TriggerDumpResponse{DumpID: job.record.ID}
		}
	}
	if err != nil {
		return nil, false, err
	}
	isolated, err := claimQuarantine(ctx, client, pod, resp.DumpID)
	if err != nil {
		err = fmt.Errorf("隔离Pod失败: %w", err)
		if job != nil {
			job.abort(err)
		}
		return nil, false, err
	}
	if job != nil {
		resp, err = job.launch()
		if err != nil {
			if isolated {
				safeDeleteQuarantined(context.Background(), client, cluster, pod, job.record.ID)
			}
			return nil, false, err
		}
	}
	return resp, isolated, nil
}

func claimQuarantine(ctx context.Context, client kubernetes.Interface, p *corev1.Pod, id string) (bool, error) {
	if !replicaSetManaged(p) {
		return false, nil
	}
	if p.UID == "" || p.ResourceVersion == "" || id == "" {
		return false, fmt.Errorf("缺少隔离身份")
	}
	pods := client.CoreV1().Pods(p.Namespace)
	for attempt := 1; ; attempt++ {
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"uid": p.UID, "resourceVersion": p.ResourceVersion,
			"labels":      map[string]string{podTemplateHashLabel: p.Labels[podTemplateHashLabel] + "-oomdump", oomDumpQuarantineLabel: oomDumpQuarantineValue},
			"annotations": map[string]string{oomDumpAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano), oomTaskAnnotation: id},
		}})
		if err != nil {
			return false, err
		}

		_, err = pods.Patch(ctx, p.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		if err == nil {
			return true, nil
		}
		latest, readErr := pods.Get(ctx, p.Name, metav1.GetOptions{})
		if readErr != nil || latest.UID != p.UID || latest.DeletionTimestamp != nil {
			return false, err
		}
		if latest.Labels[oomDumpQuarantineLabel] == oomDumpQuarantineValue && latest.Annotations[oomTaskAnnotation] == id {
			return true, nil
		}
		// A readiness transition can advance the resource version during OOM.
		// Keep the same reservation, but never take over a different Pod or task.
		if attempt >= 3 || !apierrors.IsConflict(err) || !canRetryOOMClaim(p, latest) {
			return false, err
		}
		p = latest
	}
}

func canRetryOOMClaim(p, next *corev1.Pod) bool {
	if next.ResourceVersion == "" || next.ResourceVersion == p.ResourceVersion ||
		next.Annotations[oomTaskAnnotation] != "" || next.Labels[oomDumpQuarantineLabel] != "" ||
		!maps.Equal(p.Labels, next.Labels) || !reflect.DeepEqual(metav1.GetControllerOf(p), metav1.GetControllerOf(next)) ||
		p.Status.PodIP != next.Status.PodIP || p.Status.Phase != next.Status.Phase {
		return false
	}
	return sameOOMContainers(p.Status.ContainerStatuses, next.Status.ContainerStatuses) &&
		sameOOMContainers(p.Status.InitContainerStatuses, next.Status.InitContainerStatuses)
}

func sameOOMContainers(before, after []corev1.ContainerStatus) bool {
	if len(before) != len(after) {
		return false
	}
	for i, a := range before {
		b := after[i]
		if a.Name != b.Name || a.ContainerID != b.ContainerID || a.RestartCount != b.RestartCount || !reflect.DeepEqual(a.State, b.State) {
			return false
		}
	}
	return true
}

func (o *OOMDumpService) executionStopped(id string) bool {
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()
	r := o.records[id]
	return o.cancels[id] == nil && r != nil && (r.Status == model.DumpStatusFailed || r.Status == model.DumpStatusCompleted)
}
