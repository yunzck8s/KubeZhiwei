package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service/pulsehub"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/prometheus/alertmanager/template"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

func init() {
	RegisterAlertQueueConsumer(StartAlertQueueConsumer)
}

var alertQueueConsumerActive atomic.Int32

func isAlertQueueConsumerActive() bool {
	return alertQueueConsumerActive.Load() > 0
}

func isHAAlertsRepoAvailable() bool {
	rt := GetHARuntime()
	return rt != nil && rt.Alerts != nil
}

const (
	alertStreamMaxLen        = 10000
	alertStreamDLQMaxLen     = 1000
	alertStreamReclaimIdle   = 30 * time.Second
	alertStreamReclaimEvery  = 10 * time.Second
	alertStreamReclaimCount  = 20
	alertStreamMaxDeliveries = 5
)

type alertDLQEntry struct {
	StreamID   string `json:"stream_id"`
	Payload    string `json:"payload"`
	EnqueuedAt string `json:"enqueued_at,omitempty"`
	FailedAt   string `json:"failed_at"`
	RetryCount int64  `json:"retry_count"`
	Status     int    `json:"status"`
	Error      string `json:"error,omitempty"`
}

func currentAlertLeaderFencing() (bool, int64) {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil || !rt.HAEnabled {
		return true, 0
	}
	mgr := GetHALeader()
	if mgr == nil || !mgr.IsLeader() {
		return false, 0
	}
	epoch := mgr.CurrentFencingEpoch()
	if epoch <= 0 {
		return false, 0
	}
	return true, epoch
}

func isHAAlertsFollower() bool {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil || !rt.HAEnabled {
		return false
	}
	isLeader, epoch := currentAlertLeaderFencing()
	return !isLeader || epoch <= 0
}

type alertSnapshotPreloadedCtxKey struct{}

func withAlertSnapshotPreloaded(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, alertSnapshotPreloadedCtxKey{}, true)
}

func isAlertSnapshotPreloaded(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(alertSnapshotPreloadedCtxKey{}).(bool)
	return v
}

// CycleAlerts 返回指定周期来源（如 "nginx"）当前仍处于 firing 状态的告警副本，保留原始 firstSeen 作为 StartsAt。
// 用于进程重启或 HA 主备切换后预热周期滞回状态机，避免活跃告警被重过 sustain_cycles 而误恢复与重置持续时间。
func (p *AlertPipeline) CycleAlerts(source string) map[string]template.Alert {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	fps := p.cycleSets[source]
	if len(fps) == 0 {
		return nil
	}
	out := make(map[string]template.Alert, len(fps))
	for fp := range fps {
		st, ok := p.states[fp]
		if !ok || st == nil || st.alert.Status == "resolved" {
			continue
		}
		a := st.alert
		if st.alert.Labels != nil {
			labels := make(template.KV, len(st.alert.Labels))
			for k, v := range st.alert.Labels {
				labels[k] = v
			}
			a.Labels = labels
		}
		if st.alert.Annotations != nil {
			ann := make(template.KV, len(st.alert.Annotations))
			for k, v := range st.alert.Annotations {
				ann[k] = v
			}
			a.Annotations = ann
		}
		a.Status = "firing"
		if !st.firstSeen.IsZero() {
			a.StartsAt = st.firstSeen
		}
		out[fp] = a
	}
	return out
}

// FlushStatesErr 同步强制将当前告警管道状态落盘并返回写库错误（供 Redis Streams 消费确认控制使用）
func (p *AlertPipeline) FlushStatesErr() error {
	if p == nil {
		return nil
	}
	return flushPipelineStatesInternal(p, false)
}

// EnqueueWebhookAlert 将已通过规则过滤的 Alertmanager Webhook 负载写入 Redis Stream 等待 Leader 消费
func EnqueueWebhookAlert(ctx context.Context, payload []byte) error {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return errors.New("HA Redis 未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return rt.Redis.Client().XAdd(pCtx, &redis.XAddArgs{
		Stream: store.RedisKeyAlertIngestStream,
		MaxLen: alertStreamMaxLen,
		Approx: true,
		Values: map[string]interface{}{
			"payload":     string(payload),
			"enqueued_at": time.Now().UTC().Format(time.RFC3339Nano),
		},
	}).Err()
}

// StartAlertQueueConsumer 在 Leader 副本上同步阻塞消费 Redis Streams 告警队列直至 leaderCtx 取消并完成最终快照落盘
func StartAlertQueueConsumer(leaderCtx context.Context, notifiers map[string][]string, appConfig *config.AppConfig) {
	if leaderCtx == nil {
		leaderCtx = context.Background()
	}
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil {
		return
	}

	if AlertPipe != nil && rt.Alerts != nil && !isAlertSnapshotPreloaded(leaderCtx) {
		if err := ReloadPipelineSnapshotFromHA(AlertPipe); err != nil {
			logger.Warn("[HA] Leader 启动加载告警管道状态快照失败: %v", err)
		}
	}

	alertQueueConsumerActive.Add(1)
	runAlertQueueConsumerLoop(leaderCtx, rt, notifiers, appConfig)
}

func runAlertQueueConsumerLoop(leaderCtx context.Context, rt *HARuntime, notifiers map[string][]string, appConfig *config.AppConfig) {
	defer alertQueueConsumerActive.Add(-1)
	defer func() {
		if AlertPipe != nil {
			_ = AlertPipe.FlushStatesErr()
		}
	}()

	client := rt.Redis.Client()
	consumerName := strings.TrimSpace(rt.PodName)
	if consumerName == "" {
		consumerName = "leader"
	}

	if err := ensureAlertStreamGroup(leaderCtx, client); err != nil {
		if leaderCtx.Err() == nil {
			logger.Warn("[HA] 初始化告警 Stream 消费组失败: %v", err)
		}
		return
	}
	drainLegacyAlertQueueToStream(leaderCtx, client)
	reclaimAlertStreamPending(leaderCtx, client, consumerName, notifiers, appConfig)

	lastReclaim := time.Now()
	for {
		if leaderCtx.Err() != nil {
			return
		}
		if time.Since(lastReclaim) >= alertStreamReclaimEvery {
			reclaimAlertStreamPending(leaderCtx, client, consumerName, notifiers, appConfig)
			lastReclaim = time.Now()
		}
		streams, err := client.XReadGroup(leaderCtx, &redis.XReadGroupArgs{
			Group:    store.RedisAlertIngestGroup,
			Consumer: consumerName,
			Streams:  []string{store.RedisKeyAlertIngestStream, ">"},
			Count:    10,
			Block:    2 * time.Second,
		}).Result()
		if err != nil {
			if leaderCtx.Err() != nil {
				return
			}
			if errors.Is(err, redis.Nil) {
				continue
			}
			if strings.Contains(err.Error(), "NOGROUP") {
				_ = ensureAlertStreamGroup(leaderCtx, client)
				continue
			}
			logger.Warn("[HA] XREADGROUP 告警 Stream 异常: %v", err)
			if !waitBackoffOrCancel(leaderCtx, 500*time.Millisecond) {
				return
			}
			continue
		}
		for _, stream := range streams {
			for _, msg := range stream.Messages {
				if leaderCtx.Err() != nil {
					return
				}
				handleAlertStreamMessage(leaderCtx, client, msg, notifiers, appConfig)
			}
		}
	}
}

func ensureAlertStreamGroup(ctx context.Context, client redis.UniversalClient) error {
	opCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := client.XGroupCreateMkStream(opCtx, store.RedisKeyAlertIngestStream, store.RedisAlertIngestGroup, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return err
	}
	return nil
}

func drainLegacyAlertQueueToStream(ctx context.Context, client redis.UniversalClient) {
	for ctx.Err() == nil {
		opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, err := client.LPop(opCtx, store.RedisKeyAlertIngestQueue).Result()
		cancel()
		if err != nil {
			if !errors.Is(err, redis.Nil) {
				logger.Debug("[HA] 排空旧告警 List 队列结束/异常: %v", err)
			}
			return
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		addCtx, addCancel := context.WithTimeout(ctx, 2*time.Second)
		addErr := client.XAdd(addCtx, &redis.XAddArgs{
			Stream: store.RedisKeyAlertIngestStream,
			MaxLen: alertStreamMaxLen,
			Approx: true,
			Values: map[string]interface{}{
				"payload":     raw,
				"enqueued_at": time.Now().UTC().Format(time.RFC3339Nano),
			},
		}).Err()
		addCancel()
		if addErr != nil {
			logger.Warn("[HA] 迁移旧队列告警至 Stream 失败: %v", addErr)
			return
		}
	}
}

func reclaimAlertStreamPending(ctx context.Context, client redis.UniversalClient, consumerName string, notifiers map[string][]string, appConfig *config.AppConfig) {
	start := "0-0"
	for ctx.Err() == nil {
		opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		msgs, nextStart, err := client.XAutoClaim(opCtx, &redis.XAutoClaimArgs{
			Stream:   store.RedisKeyAlertIngestStream,
			Group:    store.RedisAlertIngestGroup,
			MinIdle:  alertStreamReclaimIdle,
			Start:    start,
			Count:    alertStreamReclaimCount,
			Consumer: consumerName,
		}).Result()
		cancel()
		if err != nil {
			if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
				logger.Debug("[HA] XAUTOCLAIM 告警待确认队列失败: %v", err)
			}
			return
		}
		for _, msg := range msgs {
			if ctx.Err() != nil {
				return
			}
			handleAlertStreamMessage(ctx, client, msg, notifiers, appConfig)
		}
		if nextStart == "" || nextStart == "0-0" || len(msgs) == 0 {
			return
		}
		start = nextStart
	}
}

func handleAlertStreamMessage(ctx context.Context, client redis.UniversalClient, msg redis.XMessage, notifiers map[string][]string, appConfig *config.AppConfig) {
	rawPayload := streamValueString(msg.Values["payload"])
	if strings.TrimSpace(rawPayload) == "" {
		ackAndDeleteAlertStreamMessage(client, msg.ID)
		return
	}
	status, flushErr, msgText := processQueuedAlertPayload([]byte(rawPayload), notifiers, appConfig)
	ackableStatus := status < http.StatusBadRequest || (status >= http.StatusBadRequest && status < http.StatusInternalServerError)
	if ackableStatus && flushErr == nil {
		ackAndDeleteAlertStreamMessage(client, msg.ID)
		return
	}

	opCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pend, err := client.XPendingExt(opCtx, &redis.XPendingExtArgs{
		Stream: store.RedisKeyAlertIngestStream,
		Group:  store.RedisAlertIngestGroup,
		Start:  msg.ID,
		End:    msg.ID,
		Count:  1,
	}).Result()
	if err != nil {
		logger.Warn("[HA][AlertQueue] 查询告警 Stream Pending 重试次数失败 (id=%s): %v", msg.ID, err)
		return
	}
	if len(pend) == 0 || pend[0].RetryCount < alertStreamMaxDeliveries {
		return
	}

	errDetail := msgText
	if flushErr != nil {
		if errDetail != "" {
			errDetail += "; "
		}
		errDetail += "flush: " + flushErr.Error()
	}
	dlqBytes, _ := json.Marshal(alertDLQEntry{
		StreamID:   msg.ID,
		Payload:    rawPayload,
		EnqueuedAt: streamValueString(msg.Values["enqueued_at"]),
		FailedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		RetryCount: pend[0].RetryCount,
		Status:     status,
		Error:      errDetail,
	})
	if err := client.RPush(opCtx, store.RedisKeyAlertIngestDLQ, string(dlqBytes)).Err(); err != nil {
		logger.Error("[HA][AlertQueue] 告警写入死信队列 %s 失败 (id=%s): %v", store.RedisKeyAlertIngestDLQ, msg.ID, err)
		return
	}
	_ = client.LTrim(opCtx, store.RedisKeyAlertIngestDLQ, -alertStreamDLQMaxLen, -1).Err()
	ackAndDeleteAlertStreamMessage(client, msg.ID)
	logger.Error("[HA][AlertQueue] 告警投递失败且重试达 %d 次，已移入死信队列 %s (id=%s, status=%d): %s",
		pend[0].RetryCount, store.RedisKeyAlertIngestDLQ, msg.ID, status, errDetail)
}

func ackAndDeleteAlertStreamMessage(client redis.UniversalClient, id string) {
	opCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = client.XAck(opCtx, store.RedisKeyAlertIngestStream, store.RedisAlertIngestGroup, id).Err()
	_ = client.XDel(opCtx, store.RedisKeyAlertIngestStream, id).Err()
}

func streamValueString(v interface{}) string {
	switch val := v.(type) {
	case string:
		return val
	case []byte:
		return string(val)
	default:
		if v == nil {
			return ""
		}
		return fmt.Sprint(val)
	}
}

func processQueuedAlertPayload(raw []byte, notifiers map[string][]string, appConfig *config.AppConfig) (int, error, string) {
	var data template.Data
	if err := json.Unmarshal(raw, &data); err != nil {
		log.Printf("[HA][AlertQueue] 解析入队告警报文失败: %v", err)
		return http.StatusBadRequest, nil, err.Error()
	}
	direct := pulsehub.Forward(pulsehub.OriginAlertmanager, raw)
	status, msg := deliverAlertData(data, notifiers, appConfig, direct)
	var flushErr error
	if AlertPipe != nil {
		flushErr = AlertPipe.FlushStatesErr()
	}
	if status >= http.StatusBadRequest {
		log.Printf("[HA][AlertQueue] 告警投递返回状态 %d: %s", status, msg)
	}
	return status, flushErr, msg
}

// ReloadPipelineSnapshotFromHA 从 MySQL 全量加载 alert_states 与 alert_cycle_sets 到内存管道
func ReloadPipelineSnapshotFromHA(p *AlertPipeline) error {
	if p == nil {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stRecs, err := rt.Alerts.ListAlertStates(ctx)
	if err != nil {
		return err
	}
	csRecs, err := rt.Alerts.ListCycleSets(ctx)
	if err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	applyHARecordsToPipelineLocked(p, time.Now(), stRecs, csRecs, true)
	return nil
}

func loadAlertPipelineFromHALocked(p *AlertPipeline, now time.Time) bool {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stRecs, err := rt.Alerts.ListAlertStates(ctx)
	if err != nil {
		log.Printf("[AlertPipeline][HA] 从 MySQL 加载 alert_states 失败: %v", err)
		return true
	}
	csRecs, err := rt.Alerts.ListCycleSets(ctx)
	if err != nil {
		log.Printf("[AlertPipeline][HA] 从 MySQL 加载 alert_cycle_sets 失败: %v", err)
		return true
	}
	applyHARecordsToPipelineLocked(p, now, stRecs, csRecs, false)
	return true
}

func applyHARecordsToPipelineLocked(p *AlertPipeline, now time.Time, stRecs []store.AlertStateRecord, csRecs []store.AlertCycleSetRecord, replaceAll bool) {
	if replaceAll {
		p.states = make(map[string]*alertState, len(stRecs))
		p.cycleSets = make(map[string]map[string]struct{}, len(csRecs))
		p.recentlyResolved = make(map[string]*alertState)
	}
	cutoff := now.Add(-stateMaxAge)
	for _, rec := range stRecs {
		if rec.Fingerprint == "" {
			continue
		}
		if rec.FirstSeen.Before(cutoff) && rec.LastNotified.Before(cutoff) {
			continue
		}
		var alertObj template.Alert
		if strings.TrimSpace(rec.AlertJSON) != "" {
			if err := json.Unmarshal([]byte(rec.AlertJSON), &alertObj); err != nil {
				continue
			}
		}
		var missing time.Time
		if rec.MissingSince != nil {
			missing = *rec.MissingSince
		}
		lastNotified := rec.LastNotified
		if !rec.Notified {
			lastNotified = time.Time{}
		}
		state := &alertState{
			alert:             alertObj,
			firstSeen:         rec.FirstSeen,
			lastNotified:      lastNotified,
			notified:          rec.Notified,
			missingSince:      missing,
			pendingRetry:      rec.PendingRetry,
			deliveredChannels: cloneDelivered(rec.DeliveredChannels),
		}
		if strings.HasPrefix(rec.Fingerprint, "am:") && state.alert.Status == "resolved" {
			state.pendingRetry = true
			state.missingSince = time.Time{}
			p.recentlyResolved[rec.Fingerprint] = state
			continue
		}
		p.states[rec.Fingerprint] = state
	}
	for _, cs := range csRecs {
		set := make(map[string]struct{}, len(cs.Fingerprints))
		for _, k := range cs.Fingerprints {
			if _, ok := p.states[k]; ok {
				set[k] = struct{}{}
			}
		}
		if len(set) > 0 {
			p.cycleSets[cs.SourceKey] = set
		}
	}
}

func buildAlertStateRecord(fp string, state *alertState, now time.Time) (store.AlertStateRecord, bool) {
	alertBytes, err := json.Marshal(state.alert)
	if err != nil {
		return store.AlertStateRecord{}, false
	}
	var missingPtr *time.Time
	if !state.missingSince.IsZero() {
		t := state.missingSince.UTC()
		missingPtr = &t
	}
	delivered := cloneDelivered(state.deliveredChannels)
	if delivered == nil {
		delivered = make(map[string]time.Time)
	}
	return store.AlertStateRecord{
		Fingerprint:       fp,
		AlertJSON:         string(alertBytes),
		FirstSeen:         state.firstSeen.UTC(),
		LastNotified:      state.lastNotified.UTC(),
		Notified:          state.notified,
		MissingSince:      missingPtr,
		PendingRetry:      state.pendingRetry,
		DeliveredChannels: delivered,
		UpdatedAt:         now,
	}, true
}

func (p *AlertPipeline) buildHASnapshotLocked() ([]store.AlertStateRecord, []store.AlertCycleSetRecord) {
	now := time.Now().UTC()
	stRecs := make([]store.AlertStateRecord, 0, len(p.states)+len(p.recentlyResolved))
	for fp, state := range p.states {
		if rec, ok := buildAlertStateRecord(fp, state, now); ok {
			stRecs = append(stRecs, rec)
		}
	}
	for fp, state := range p.recentlyResolved {
		if !state.pendingRetry || !strings.HasPrefix(fp, "am:") {
			continue
		}
		if _, active := p.states[fp]; active {
			continue
		}
		if rec, ok := buildAlertStateRecord(fp, state, now); ok {
			stRecs = append(stRecs, rec)
		}
	}
	csRecs := make([]store.AlertCycleSetRecord, 0, len(p.cycleSets))
	for src, set := range p.cycleSets {
		if len(set) == 0 {
			continue
		}
		fps := make([]string, 0, len(set))
		for k := range set {
			fps = append(fps, k)
		}
		sort.Strings(fps)
		csRecs = append(csRecs, store.AlertCycleSetRecord{
			SourceKey:    src,
			Fingerprints: fps,
			UpdatedAt:    now,
		})
	}
	return stRecs, csRecs
}

func writeAlertStatesSnapshotToHA(states []store.AlertStateRecord, cycleSets []store.AlertCycleSetRecord) error {
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if rt.HAEnabled {
		isLeader, epoch := currentAlertLeaderFencing()
		if !isLeader || epoch <= 0 {
			return nil
		}
		if err := rt.Alerts.ReplaceAlertStatesSnapshotFenced(ctx, epoch, states, cycleSets); err != nil {
			if errors.Is(err, store.ErrFencingStale) {
				log.Printf("[AlertPipeline][HA] Fencing Epoch=%d 已过期，拒绝覆盖 MySQL 状态快照: %v", epoch, err)
				if mgr := GetHALeader(); mgr != nil {
					mgr.resignCurrentElection()
				}
			} else {
				log.Printf("[AlertPipeline][HA] 刷新状态快照到 MySQL 失败: %v", err)
			}
			return err
		}
		return nil
	}
	if err := rt.Alerts.ReplaceAlertStatesSnapshot(ctx, states, cycleSets); err != nil {
		log.Printf("[AlertPipeline][HA] 刷新状态快照到 MySQL 失败: %v", err)
		return err
	}
	return nil
}

func flushPipelineStatesInternal(p *AlertPipeline, requireDirty bool) error {
	p.mu.Lock()
	if (requireDirty && !p.dirty) || !p.hasStateBackingLocked() {
		p.mu.Unlock()
		return nil
	}
	if isHAAlertsRepoAvailable() {
		if isHAAlertsFollower() {
			p.mu.Unlock()
			return nil
		}
		p.dirty = false
		states, cycleSets := p.buildHASnapshotLocked()
		p.mu.Unlock()
		err := writeAlertStatesSnapshotToHA(states, cycleSets)
		if err != nil && !errors.Is(err, store.ErrFencingStale) {
			p.mu.Lock()
			p.dirty = true
			p.mu.Unlock()
		}
		return err
	}
	p.dirty = false
	data, tmp, dest := p.marshalStatesSnapshotLocked()
	p.mu.Unlock()

	p.writeSnapshotToFile(data, tmp, dest)
	return nil
}

func syncFlushPipelineLocked(p *AlertPipeline) {
	if isHAAlertsRepoAvailable() {
		if isHAAlertsFollower() {
			return
		}
		states, cycleSets := p.buildHASnapshotLocked()
		_ = writeAlertStatesSnapshotToHA(states, cycleSets)
		return
	}
	data, tmp, dest := p.marshalStatesSnapshotLocked()
	p.writeSnapshotToFile(data, tmp, dest)
}

func refreshPipelineFromHAIfFollower(p *AlertPipeline) {
	if !isHAAlertsFollower() {
		return
	}
	if err := ReloadPipelineSnapshotFromHA(p); err != nil {
		log.Printf("[AlertPipeline][HA] Follower 刷新活动告警状态失败: %v", err)
	}
}

func notifyFollowerResolveIfNeeded(resolvedKeys []string) {
	if len(resolvedKeys) == 0 || !isHAAlertsFollower() {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return
	}
	for _, key := range resolvedKeys {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = rt.Alerts.DeleteAlertStateByKey(ctx, key)
		cancel()
		publishHAInvalidate("alert_resolve:" + key)
	}
}

func handleHAAlertResolve(key string) {
	key = strings.TrimSpace(key)
	if key == "" || AlertPipe == nil {
		return
	}
	var hooksToResolve []resolvedHookEvent
	AlertPipe.mu.Lock()
	state, ok := AlertPipe.states[key]
	if ok {
		a := state.alert
		a.Status = "resolved"
		AlertPipe.resolveKeyLocked(key, a, time.Now(), &hooksToResolve)
	}
	AlertPipe.mu.Unlock()
	AlertPipe.dispatchHooks(nil, hooksToResolve)
}
