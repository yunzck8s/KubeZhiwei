package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"github.com/yunzck8s/KubeZhiwei/model"
)

type preparedDump struct {
	svc           *OOMDumpService
	record        *model.DumpRecord
	ctx           context.Context
	cancel        context.CancelFunc
	stopHeartbeat func()
}
type oomContainerContextKey struct{}

func oomOriginalContainerID(ctx context.Context) string {
	id, _ := ctx.Value(oomContainerContextKey{}).(string)
	return id
}

// prepareDump 在隔离可见前同步建单。心跳持续到执行协程确实退出，包含取消后的收尾阶段。
func (o *OOMDumpService) prepareDump(cluster string, pod *corev1.Pod, req *model.TriggerDumpRequest) (*preparedDump, error) {
	// 确定容器名称（未显式指定时自动跳过 otc-container 等边车）
	containerName := strings.TrimSpace(req.ContainerName)
	if containerName == "" {
		containerName = selectBusinessContainerName(pod, "")
	}

	// 获取服务名称
	serviceName := pod.Labels["app"]
	if serviceName == "" {
		serviceName = pod.Labels["app.kubernetes.io/name"]
	}
	if serviceName == "" {
		serviceName = "unknown"
	}

	// 创建dump记录
	dumpType := req.DumpType
	if dumpType == "" {
		dumpType = model.DumpTypeManual
	}
	dumpID := uuid.New().String()
	now := time.Now()
	occurredAt := req.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = now
	}
	record := &model.DumpRecord{
		ID:            dumpID,
		Cluster:       cluster,
		Namespace:     req.Namespace,
		PodName:       req.PodName,
		PodUID:        string(pod.UID),
		ContainerName: containerName,
		ServiceName:   serviceName,
		NodeName:      pod.Spec.NodeName,
		DumpType:      dumpType,
		Status:        model.DumpStatusPending,
		OccurredAt:    occurredAt,
		CreatedAt:     now,
	}

	// 整个 dump（jmap、拷贝、上传）限时：对已 OOM 的 JVM 执行 jmap 可能卡死，不能让任务永远停在 dumping
	ctx, cancel := context.WithTimeout(context.Background(), dumpExecTimeout)

	if err := createOOMRecordInHA(record); err != nil {
		cancel()
		return nil, fmt.Errorf("创建Dump记录失败: %w", err)
	}
	o.recordsMu.Lock()
	o.records[dumpID] = record
	o.cancels[dumpID] = cancel
	o.recordsMu.Unlock()
	return &preparedDump{svc: o, record: record, ctx: ctx, cancel: cancel, stopHeartbeat: startOOMHeartbeatHA(context.Background(), dumpID)}, nil
}

func (j *preparedDump) close() {
	j.stopHeartbeat()
	j.cancel()
	j.svc.recordsMu.Lock()
	delete(j.svc.cancels, j.record.ID)
	j.svc.recordsMu.Unlock()
}

func (j *preparedDump) abort(err error) {
	j.svc.updateRecordStatus(j.record.ID, model.DumpStatusFailed, err.Error())
	j.close()
}

func (j *preparedDump) launch() (*model.TriggerDumpResponse, error) {
	o := j.svc
	o.recordsMu.Lock()
	if err := j.ctx.Err(); err != nil || j.record.Status != model.DumpStatusPending {
		o.recordsMu.Unlock()
		if err == nil {
			err = context.Canceled
		}
		j.abort(err)
		return nil, err
	}
	j.record.Status = model.DumpStatusDumping
	snapshot := *j.record
	o.recordsMu.Unlock()
	syncOOMRecordUpdateToHA(&snapshot)
	o.execWg.Add(1)
	go func() {
		defer o.execWg.Done()
		defer j.close()
		o.executeDump(j.ctx, snapshot.Cluster, &snapshot)
	}()
	return &model.TriggerDumpResponse{DumpID: snapshot.ID, Status: string(snapshot.Status), Message: "dump任务已创建，正在执行中"}, nil
}
