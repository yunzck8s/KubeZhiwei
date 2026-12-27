package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const oomHeartbeatInterval = 30 * time.Second

func modelDumpRecordToStore(r *model.DumpRecord, ownerPod string) *store.OOMDumpRecord {
	if r == nil {
		return nil
	}
	var occurredPtr *time.Time
	if !r.OccurredAt.IsZero() {
		t := r.OccurredAt.UTC()
		occurredPtr = &t
	}
	var completedPtr *time.Time
	if r.CompletedAt != nil && !r.CompletedAt.IsZero() {
		t := r.CompletedAt.UTC()
		completedPtr = &t
	}
	createdAt := r.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	now := time.Now().UTC()
	var hbPtr *time.Time
	if strings.TrimSpace(ownerPod) != "" {
		hbPtr = &now
	}
	return &store.OOMDumpRecord{
		ID:            r.ID,
		Cluster:       r.Cluster,
		Namespace:     r.Namespace,
		PodName:       r.PodName,
		PodUID:        r.PodUID,
		ContainerName: r.ContainerName,
		ServiceName:   r.ServiceName,
		NodeName:      r.NodeName,
		DumpType:      string(r.DumpType),
		Status:        string(r.Status),
		FileName:      r.FileName,
		ObjectName:    r.ObjectName,
		FileSize:      r.FileSize,
		DownloadURL:   r.DownloadURL,
		ErrorMessage:  r.ErrorMessage,
		OwnerPod:      strings.TrimSpace(ownerPod),
		HeartbeatAt:   hbPtr,
		OccurredAt:    occurredPtr,
		CreatedAt:     createdAt,
		CompletedAt:   completedPtr,
	}
}

func storeDumpRecordToModel(r *store.OOMDumpRecord) *model.DumpRecord {
	if r == nil {
		return nil
	}
	var occurred time.Time
	if r.OccurredAt != nil {
		occurred = *r.OccurredAt
	}
	return &model.DumpRecord{
		ID:            r.ID,
		Cluster:       r.Cluster,
		Namespace:     r.Namespace,
		PodName:       r.PodName,
		PodUID:        r.PodUID,
		ContainerName: r.ContainerName,
		ServiceName:   r.ServiceName,
		NodeName:      r.NodeName,
		DumpType:      model.DumpType(r.DumpType),
		Status:        model.DumpStatus(r.Status),
		FileName:      r.FileName,
		ObjectName:    r.ObjectName,
		FileSize:      r.FileSize,
		DownloadURL:   r.DownloadURL,
		ErrorMessage:  r.ErrorMessage,
		OccurredAt:    occurred,
		CreatedAt:     r.CreatedAt,
		CompletedAt:   r.CompletedAt,
	}
}

func createOOMRecordInHA(record *model.DumpRecord) error {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil || record == nil {
		if isHAEnabled() {
			return errors.New("HA OOM 仓储未就绪")
		}
		return nil
	}
	ownerPod := ""
	if record.Status != model.DumpStatusCompleted && record.Status != model.DumpStatusFailed {
		ownerPod = rt.PodName
	}
	rec := modelDumpRecordToStore(record, ownerPod)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.OOM.CreateRecord(ctx, rec); err != nil {
		logger.Warn("[HA] 写入 OOMDump 记录失败 (%s): %v", record.ID, err)
		return err
	}
	return nil
}

func syncOOMRecordUpdateToHA(record *model.DumpRecord) {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil || record == nil {
		return
	}
	rec := modelDumpRecordToStore(record, rt.PodName)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.OOM.UpdateRecord(ctx, rec); err != nil {
		logger.Warn("[HA] 更新 OOMDump 记录失败 (%s): %v", record.ID, err)
	}
}

func startOOMHeartbeatHA(parentCtx context.Context, dumpID string) func() {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil || strings.TrimSpace(dumpID) == "" {
		return func() {}
	}
	hbCtx, stop := context.WithCancel(parentCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(oomHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = rt.OOM.UpdateRecordHeartbeat(ctx, dumpID, rt.PodName, time.Now().UTC())
				cancel()
			}
		}
	}()
	return func() {
		stop()
		<-done
	}
}

func getOOMRecordFromHA(o *OOMDumpService, id string) *model.DumpRecord {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		return nil
	}
	o.recordsMu.RLock()
	_, isLocalOwner := o.cancels[id]
	localRec := o.records[id]
	if isLocalOwner && localRec != nil {
		cp := *localRec
		o.recordsMu.RUnlock()
		return &cp
	}
	o.recordsMu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec, err := rt.OOM.GetRecord(ctx, id)
	if err != nil || rec == nil {
		return nil
	}
	return storeDumpRecordToModel(rec)
}

func getOOMRecordByObjectNameFromHA(ctx context.Context, objectName string) *model.DumpRecord {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(objectName)
	candidates := []string{trimmed}
	if alt := strings.TrimPrefix(trimmed, "/"); alt != trimmed && alt != "" {
		candidates = append(candidates, alt)
	}
	for _, key := range candidates {
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		rec, err := rt.OOM.GetRecordByObjectName(qCtx, key)
		cancel()
		if err == nil && rec != nil {
			return storeDumpRecordToModel(rec)
		}
	}
	return nil
}

func listOOMRecordsForClusterFromHA(cluster, namespace, serviceName string) ([]*model.DumpRecord, bool) {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, _, err := rt.OOM.ListRecords(ctx, store.OOMDumpRecordFilter{
		Cluster:     strings.TrimSpace(cluster),
		Namespace:   strings.TrimSpace(namespace),
		ServiceName: strings.TrimSpace(serviceName),
		Page:        1,
		PageSize:    200,
	})
	if err != nil {
		logger.Warn("[HA] 查询 OOMDump 记录列表失败: %v", err)
		return nil, false
	}
	out := make([]*model.DumpRecord, 0, len(rows))
	for i := range rows {
		out = append(out, storeDumpRecordToModel(&rows[i]))
	}
	return out, true
}

func hasActiveOOMDumpForClusterFromHA(cluster, namespace, podName string) bool {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, _, err := rt.OOM.ListRecords(ctx, store.OOMDumpRecordFilter{
		Cluster:   strings.TrimSpace(cluster),
		Namespace: strings.TrimSpace(namespace),
		PodName:   strings.TrimSpace(podName),
		Page:      1,
		PageSize:  50,
	})
	if err != nil {
		return false
	}
	for _, r := range rows {
		st := model.DumpStatus(r.Status)
		if st != model.DumpStatusCompleted && st != model.DumpStatusFailed {
			return true
		}
	}
	return false
}

// GetRecordByObjectName 按 MinIO 对象名查询权威 OOM Dump 记录（优先 HA MySQL，再回退本地内存记录）。
func (o *OOMDumpService) GetRecordByObjectName(ctx context.Context, objectName string) *model.DumpRecord {
	if o == nil {
		return nil
	}
	trimmed := strings.TrimPrefix(strings.TrimSpace(objectName), "/")
	if trimmed == "" {
		return nil
	}
	if dbRec := getOOMRecordByObjectNameFromHA(ctx, objectName); dbRec != nil {
		return dbRec
	}
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()
	var best *model.DumpRecord
	for _, r := range o.records {
		if r == nil {
			continue
		}
		if strings.TrimPrefix(strings.TrimSpace(r.ObjectName), "/") != trimmed {
			continue
		}
		if best == nil || r.CreatedAt.After(best.CreatedAt) {
			cp := *r
			best = &cp
		}
	}
	return best
}

// ListRecordsForCluster 按集群（非空时精确匹配）、命名空间与服务名列出 OOM Dump 记录（始终返回非 nil 切片）。
func (o *OOMDumpService) ListRecordsForCluster(cluster, namespace, serviceName string) []*model.DumpRecord {
	if o == nil {
		return make([]*model.DumpRecord, 0)
	}
	targetCluster := strings.TrimSpace(cluster)
	if targetCluster != "" {
		targetCluster = ResolveExplicitOrDefaultCluster(targetCluster)
	}
	if haRows, ok := listOOMRecordsForClusterFromHA(targetCluster, namespace, serviceName); ok {
		return haRows
	}
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()

	results := make([]*model.DumpRecord, 0)
	for _, record := range o.records {
		if record == nil {
			continue
		}
		if targetCluster != "" && (strings.TrimSpace(record.Cluster) == "" || !SameRBACCluster(record.Cluster, targetCluster)) {
			continue
		}
		if namespace != "" && record.Namespace != namespace {
			continue
		}
		if serviceName != "" && record.ServiceName != serviceName {
			continue
		}
		results = append(results, record)
	}
	return results
}

// HasActiveDumpForCluster 检查指定集群/命名空间/Pod 是否存在进行中的 Dump 任务。
func (o *OOMDumpService) HasActiveDumpForCluster(cluster, namespace, podName string) bool {
	if o == nil {
		return false
	}
	targetCluster := strings.TrimSpace(cluster)
	if targetCluster != "" {
		targetCluster = ResolveExplicitOrDefaultCluster(targetCluster)
	}
	o.recordsMu.RLock()
	for _, r := range o.records {
		if r == nil {
			continue
		}
		if targetCluster != "" && (strings.TrimSpace(r.Cluster) == "" || !SameRBACCluster(r.Cluster, targetCluster)) {
			continue
		}
		if r.Namespace == namespace && r.PodName == podName &&
			r.Status != model.DumpStatusCompleted && r.Status != model.DumpStatusFailed {
			o.recordsMu.RUnlock()
			return true
		}
	}
	o.recordsMu.RUnlock()
	return hasActiveOOMDumpForClusterFromHA(targetCluster, namespace, podName)
}

// CancelDump 取消指定 dump 任务：本副本持有则直接取消，否则更新 MySQL 并广播到 RedisChannelOOMCancel 通知持有副本中断执行
func (o *OOMDumpService) CancelDump(ctx context.Context, dumpID string) (bool, error) {
	dumpID = strings.TrimSpace(dumpID)
	if o == nil || dumpID == "" {
		return false, nil
	}
	if o.cancelLocalOnly(dumpID) {
		return true, nil
	}
	rt := GetHARuntime()
	if rt == nil {
		return false, nil
	}
	if rt.OOM != nil {
		qCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.OOM.GetRecord(qCtx, dumpID)
		cancel()
		if err == nil && rec != nil {
			st := model.DumpStatus(rec.Status)
			if st != model.DumpStatusCompleted && st != model.DumpStatusFailed {
				now := time.Now().UTC()
				rec.Status = string(model.DumpStatusFailed)
				rec.ErrorMessage = "dump任务已被取消"
				rec.CompletedAt = &now
				uCtx, uCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = rt.OOM.UpdateRecord(uCtx, rec)
				uCancel()
			}
		}
	}
	if rt.Redis != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := rt.Redis.Publish(pCtx, store.RedisChannelOOMCancel, haOOMCancelEnvelope{
			DumpID: dumpID,
			Sender: rt.PodName,
		})
		cancel()
		if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (o *OOMDumpService) cancelLocalOnly(dumpID string) bool {
	if o == nil || strings.TrimSpace(dumpID) == "" {
		return false
	}
	o.recordsMu.Lock()
	cancelFn, hasCancel := o.cancels[dumpID]
	rec := o.records[dumpID]
	var snap *model.DumpRecord
	if hasCancel && rec != nil {
		now := time.Now()
		rec.Status = model.DumpStatusFailed
		if rec.ErrorMessage == "" {
			rec.ErrorMessage = "dump任务已被取消"
		}
		rec.CompletedAt = &now
		cp := *rec
		snap = &cp
	}
	o.recordsMu.Unlock()

	if !hasCancel {
		return false
	}
	cancelFn()
	if snap != nil {
		syncOOMRecordUpdateToHA(snap)
	}
	return true
}

func cancelLocalOOMDumpFromHA(dumpID string) {
	if OOMDump != nil {
		OOMDump.cancelLocalOnly(dumpID)
	}
}

// ===== 分布式 OOM 协调（Deployment 互斥锁、PodUID 防重、Pending 重建标记、僵尸回收） =====

// AcquireOOMDeployLock 获取跨副本 Deployment 级 OOM Dump 分布式锁
func AcquireOOMDeployLock(ctx context.Context, cluster, namespace, deploy, token string, ttl time.Duration) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return rt.Redis.AcquireLock(ctx, store.RedisKeyOOMLock(cluster, namespace, deploy), token, ttl)
}

// RenewOOMDeployLock 续约 Deployment 级 OOM Dump 分布式锁
func RenewOOMDeployLock(ctx context.Context, cluster, namespace, deploy, token string, ttl time.Duration) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return rt.Redis.RenewLock(ctx, store.RedisKeyOOMLock(cluster, namespace, deploy), token, ttl)
}

// ReleaseOOMDeployLock 释放 Deployment 级 OOM Dump 分布式锁
func ReleaseOOMDeployLock(ctx context.Context, cluster, namespace, deploy, token string) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return true, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return rt.Redis.ReleaseLock(ctx, store.RedisKeyOOMLock(cluster, namespace, deploy), token)
}

// ClaimOOMHookPodUID 通过 SET NX 去重集群内多个节点推送的同一 PodUID OOM Hook
func ClaimOOMHookPodUID(ctx context.Context, podUID string, ttl time.Duration) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(podUID) == "" {
		return true, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := rt.Redis.Client().SetArgs(cCtx, store.RedisKeyOOMHookSeen(podUID), "1", redis.SetArgs{
		Mode: "NX",
		TTL:  ttl,
	}).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return res == "OK", nil
}

// SetOOMPendingRestart 记录或刷新 Deployment 级待重建延迟补偿状态到 Redis
func SetOOMPendingRestart(ctx context.Context, cluster, namespace, deploy, value string, ttl time.Duration) error {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return rt.Redis.Client().Set(sCtx, store.RedisKeyOOMPending(cluster, namespace, deploy), value, ttl).Err()
}

// GetOOMPendingRestart 读取 Redis 中的待重建标记（不存在返回 ("", false, nil)）
func GetOOMPendingRestart(ctx context.Context, cluster, namespace, deploy string) (string, bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return "", false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	val, err := rt.Redis.Client().Get(gCtx, store.RedisKeyOOMPending(cluster, namespace, deploy)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// ClearOOMPendingRestart 删除 Redis 中的待重建标记
func ClearOOMPendingRestart(ctx context.Context, cluster, namespace, deploy string) error {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return rt.Redis.Client().Del(dCtx, store.RedisKeyOOMPending(cluster, namespace, deploy)).Err()
}

// ReclaimStaleOOMRecords 将心跳超时（owner 副本宕机/失联）仍停留在活跃态的 dump 任务回收标为 failed
func ReclaimStaleOOMRecords(ctx context.Context, staleThreshold time.Duration) (int64, error) {
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		return 0, nil
	}
	if staleThreshold <= 0 {
		staleThreshold = 90 * time.Second
	}
	if ctx == nil {
		ctx = context.Background()
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return rt.OOM.ReclaimStaleRecords(qCtx, time.Now().UTC().Add(-staleThreshold), "执行节点心跳超时，任务已被回收")
}
