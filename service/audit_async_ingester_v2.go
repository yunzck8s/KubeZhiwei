package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

// auditStreamTarget 描述一条独立的 Redis Stream + Consumer Group + DLQ 投递通道。
// 新版事件与旧消费者隔离，各版本独立确认、重试与排空。
type auditStreamTarget struct {
	stream      string
	group       string
	dlq         string
	label       string
	lastPruneNs *atomic.Int64
}

var (
	lastAuditStreamV2PruneNs     atomic.Int64
	lastAuditStreamV3PruneNs     atomic.Int64
	lastAuditStreamPlatV2PruneNs atomic.Int64

	auditStreamTargetV1 = auditStreamTarget{
		stream:      store.RedisKeyAuditIngestStream,
		group:       store.RedisAuditIngestGroup,
		dlq:         store.RedisKeyAuditIngestDLQ,
		label:       "AuditIngester",
		lastPruneNs: &lastAuditStreamPruneNs,
	}

	auditStreamTargetIngestV2 = auditStreamTarget{
		stream:      store.RedisKeyAuditIngestStreamV2,
		group:       store.RedisAuditIngestGroupV2,
		dlq:         store.RedisKeyAuditIngestDLQV2,
		label:       "AuditIngesterPlatV2",
		lastPruneNs: &lastAuditStreamPlatV2PruneNs,
	}

	auditStreamTargetAgentV3 = auditStreamTarget{
		stream:      store.RedisKeyAuditStreamAgentV3,
		group:       store.RedisAuditGroupAgentV3,
		dlq:         store.RedisKeyAuditDLQAgentV3,
		label:       "AuditIngesterAgentV3",
		lastPruneNs: &lastAuditStreamV3PruneNs,
	}
	auditStreamTargetAgentV2 = auditStreamTarget{
		stream:      store.RedisKeyAuditStreamAgentV2,
		group:       store.RedisAuditGroupAgentV2,
		dlq:         store.RedisKeyAuditDLQAgentV2,
		label:       "AuditIngesterV2",
		lastPruneNs: &lastAuditStreamV2PruneNs,
	}
)

func auditPlatformHasV2Attribution(row store.AuditPlatformLog) bool {
	return strings.TrimSpace(row.ActorType) != "" ||
		row.ViaAgent ||
		strings.TrimSpace(row.SessionID) != "" ||
		strings.TrimSpace(row.TurnID) != "" ||
		strings.TrimSpace(row.ToolUseID) != "" ||
		strings.TrimSpace(row.ToolName) != ""
}

func auditHostHasV2Attribution(row store.AuditHostLog) bool {
	return strings.TrimSpace(row.ActorType) != "" ||
		row.ViaAgent ||
		strings.TrimSpace(row.TurnID) != "" ||
		strings.TrimSpace(row.ToolUseID) != "" ||
		strings.TrimSpace(row.RiskTier) != "" ||
		strings.TrimSpace(row.ApprovalMode) != ""
}

func xaddPlatformAuditStream(client redis.UniversalClient, row store.AuditPlatformLog, payload []byte) error {
	if auditPlatformHasV2Attribution(row) {
		return xaddAuditStreamToTarget(client, auditStreamTargetIngestV2, auditKindPlatform, payload)
	}
	return xaddAuditStreamToTarget(client, auditStreamTargetV1, auditKindPlatform, payload)
}

func xaddHostAuditStream(client redis.UniversalClient, row store.AuditHostLog, payload []byte) error {
	if auditHostHasV2Attribution(row) {
		return xaddAuditStreamToTarget(client, auditStreamTargetIngestV2, auditKindHost, payload)
	}
	return xaddAuditStreamToTarget(client, auditStreamTargetV1, auditKindHost, payload)
}

func xaddAgentAuditStream(client redis.UniversalClient, kind string, payload []byte) error {
	if kind == auditKindAgentV3 {
		return xaddAuditStreamToTarget(client, auditStreamTargetAgentV3, kind, payload)
	}
	if kind == auditKindAgentV2 {
		return xaddAuditStreamToTarget(client, auditStreamTargetAgentV2, kind, payload)
	}
	return xaddAuditStreamToTarget(client, auditStreamTargetV1, kind, payload)
}

func xaddAuditStreamToTarget(client redis.UniversalClient, target auditStreamTarget, kind string, payload []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	maxLen := currentAuditStreamMaxLen()
	enqueuedAt := time.Now().UTC().Format(time.RFC3339Nano)
	id, err := auditStreamBoundedXAddScript.Run(
		ctx,
		client,
		[]string{target.stream},
		strconv.FormatInt(maxLen, 10),
		kind,
		string(payload),
		enqueuedAt,
	).Text()
	if err != nil {
		logger.Warn("[%s] XADD %s 失败（将回退同步写库）: %v", target.label, kind, err)
		return err
	}
	if strings.TrimSpace(id) == "" {
		if maybePruneAuditStreamOnFullFor(ctx, client, target) {
			id, err = auditStreamBoundedXAddScript.Run(
				ctx,
				client,
				[]string{target.stream},
				strconv.FormatInt(maxLen, 10),
				kind,
				string(payload),
				enqueuedAt,
			).Text()
			if err != nil {
				logger.Warn("[%s] XADD %s 重试失败（将回退同步写库）: %v", target.label, kind, err)
				return err
			}
			if strings.TrimSpace(id) != "" {
				return nil
			}
		}
		logger.Warn("[%s] Redis Stream %s 已达上限 (%d)，%s 审计将回退同步写库", target.label, target.stream, maxLen, kind)
		return errAuditStreamFull
	}
	return nil
}

func ensureAuditStreamGroupFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget) error {
	opCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := client.XGroupCreateMkStream(opCtx, target.stream, target.group, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return err
	}
	return nil
}

func ackAndDeleteAuditStreamIDsFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget, ids []string) error {
	if client == nil || len(ids) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for i := 0; i < len(ids); i += auditStreamAckChunkSize {
		end := i + auditStreamAckChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		args := make([]any, 0, 1+(end-i))
		args = append(args, target.group)
		for _, id := range ids[i:end] {
			args = append(args, id)
		}
		if err := auditStreamAckAndDelScript.Run(ctx, client, []string{target.stream}, args...).Err(); err != nil {
			return err
		}
	}
	return nil
}

func pruneAckedAuditStreamHistoryFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget) (int, error) {
	if client == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	deletedTotal := 0
	start := "-"
	for batch := 0; batch < auditStreamPruneMaxBatches; batch++ {
		entries, err := client.XRangeN(opCtx, target.stream, start, "+", auditStreamPruneBatchSize).Result()
		if errors.Is(err, redis.Nil) {
			break
		}
		if err != nil {
			return deletedTotal, err
		}
		if len(entries) == 0 {
			break
		}
		args := make([]any, 1, 1+len(entries))
		args[0] = target.group
		for _, entry := range entries {
			args = append(args, entry.ID)
		}
		result, err := auditStreamPruneBatchScript.Run(opCtx, client, []string{target.stream}, args...).Int64Slice()
		if err != nil {
			return deletedTotal, err
		}
		if len(result) != 2 {
			return deletedTotal, fmt.Errorf("unexpected audit stream prune result: %v", result)
		}
		deletedTotal += int(result[0])
		if result[1] != 0 || len(entries) < auditStreamPruneBatchSize {
			break
		}
		start = "(" + entries[len(entries)-1].ID
	}
	if deletedTotal > 0 {
		logger.Info("[%s] 已回收 %d 条已确认历史 Stream 记录", target.label, deletedTotal)
	}
	return deletedTotal, nil
}

func maybePruneAuditStreamOnFullFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget) bool {
	if target.lastPruneNs == nil {
		return false
	}
	nowNs := time.Now().UnixNano()
	prev := target.lastPruneNs.Load()
	if nowNs-prev < int64(time.Second) {
		return false
	}
	if !target.lastPruneNs.CompareAndSwap(prev, nowNs) {
		return false
	}
	pruned, _ := pruneAckedAuditStreamHistoryFor(ctx, client, target)
	return pruned > 0
}

type auditBatchWriter func(context.Context, redis.UniversalClient, store.AuditRepository, []redis.XMessage)

func (ing *auditAsyncIngester) startAuditStream(rt *HARuntime, target auditStreamTarget, flush auditBatchWriter) {
	done := make(chan struct{})
	ing.streamDone = append(ing.streamDone, done)
	go func() {
		defer close(done)
		ing.runRedisStreamLoopForTarget(rt, target, flush)
	}()
}

func (ing *auditAsyncIngester) runRedisStreamLoopForTarget(
	rt *HARuntime,
	target auditStreamTarget,
	flushFn func(context.Context, redis.UniversalClient, store.AuditRepository, []redis.XMessage),
) {
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil || rt.Audit == nil {
		return
	}
	client := rt.Redis.Client()
	for ing.loopCtx.Err() == nil {
		if err := ensureAuditStreamGroupFor(ing.loopCtx, client, target); err != nil {
			if ing.loopCtx.Err() != nil {
				ing.markStopping()
				return
			}
			logger.Warn("[%s] 初始化 Redis Stream 消费组失败（将重试）: %v", target.label, err)
			if !waitBackoffOrCancel(ing.loopCtx, time.Second) {
				ing.markStopping()
				return
			}
			continue
		}
		break
	}
	if ing.loopCtx.Err() != nil {
		ing.markStopping()
		return
	}
	_, _ = pruneAckedAuditStreamHistoryFor(ing.loopCtx, client, target)

	batch := make([]redis.XMessage, 0, ing.cfg.batchSize)
	var batchStart time.Time
	lastReclaim := time.Now()

	flush := func() {
		if len(batch) == 0 {
			return
		}
		fCtx, fCancel := context.WithTimeout(context.Background(), 5*time.Second)
		flushFn(fCtx, client, rt.Audit, batch)
		fCancel()
		batch = batch[:0]
		batchStart = time.Time{}
	}

	for {
		if ing.loopCtx.Err() != nil {
			ing.markStopping()
			flush()
			ing.drainRedisStreamOnShutdownFor(client, rt.Audit, target, flushFn)
			return
		}
		if time.Since(lastReclaim) >= ing.cfg.reclaimEvery {
			ing.reclaimRedisPendingFor(ing.loopCtx, client, rt.Audit, target, flushFn)
			_, _ = pruneAckedAuditStreamHistoryFor(ing.loopCtx, client, target)
			lastReclaim = time.Now()
		}
		if len(batch) > 0 && time.Since(batchStart) >= ing.cfg.flushInterval {
			flush()
		}
		blockDur := ing.cfg.flushInterval
		if len(batch) > 0 {
			rem := ing.cfg.flushInterval - time.Since(batchStart)
			if rem <= 0 {
				flush()
				continue
			}
			blockDur = rem
		}
		need := int64(ing.cfg.batchSize - len(batch))
		if need <= 0 {
			flush()
			continue
		}
		streams, err := client.XReadGroup(ing.loopCtx, &redis.XReadGroupArgs{
			Group:    target.group,
			Consumer: ing.consumerName,
			Streams:  []string{target.stream, ">"},
			Count:    need,
			Block:    blockDur,
		}).Result()
		if err != nil {
			if ing.loopCtx.Err() != nil {
				ing.markStopping()
				flush()
				ing.drainRedisStreamOnShutdownFor(client, rt.Audit, target, flushFn)
				return
			}
			if errors.Is(err, redis.Nil) {
				flush()
				continue
			}
			if strings.Contains(err.Error(), "NOGROUP") {
				_ = ensureAuditStreamGroupFor(ing.loopCtx, client, target)
				continue
			}
			logger.Warn("[%s] XREADGROUP 异常: %v", target.label, err)
			flush()
			if !waitBackoffOrCancel(ing.loopCtx, 500*time.Millisecond) {
				ing.markStopping()
				ing.drainRedisStreamOnShutdownFor(client, rt.Audit, target, flushFn)
				return
			}
			continue
		}
		for _, s := range streams {
			for _, msg := range s.Messages {
				if len(batch) == 0 {
					batchStart = time.Now()
				}
				batch = append(batch, msg)
				if len(batch) >= ing.cfg.batchSize {
					flush()
				}
			}
		}
	}
}

func (ing *auditAsyncIngester) drainRedisStreamOnShutdownFor(
	client redis.UniversalClient,
	repo store.AuditRepository,
	target auditStreamTarget,
	flushFn func(context.Context, redis.UniversalClient, store.AuditRepository, []redis.XMessage),
) {
	if client == nil || repo == nil {
		return
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if drainCtx.Err() != nil {
			return
		}
		streams, err := client.XReadGroup(drainCtx, &redis.XReadGroupArgs{
			Group:    target.group,
			Consumer: ing.consumerName,
			Streams:  []string{target.stream, ">"},
			Count:    int64(ing.cfg.batchSize),
			Block:    -1,
		}).Result()
		if err != nil {
			return
		}
		var batch []redis.XMessage
		for _, s := range streams {
			batch = append(batch, s.Messages...)
		}
		if len(batch) == 0 {
			return
		}
		flushFn(drainCtx, client, repo, batch)
	}
}

func (ing *auditAsyncIngester) agentBatchWriter(target auditStreamTarget, expectedKind string) auditBatchWriter {
	return func(ctx context.Context, client redis.UniversalClient, repo store.AuditRepository, msgs []redis.XMessage) {
		if len(msgs) == 0 || repo == nil {
			return
		}
		var agents []parsedAuditMsg[store.AuditAgentLog]
		for _, msg := range msgs {
			kind := strings.TrimSpace(streamValueString(msg.Values["type"]))
			raw := streamValueString(msg.Values["payload"])
			if raw == "" {
				ing.moveToDLQAndAckFor(ctx, client, target, msg, kind, "empty "+expectedKind+" audit payload", 1)
				continue
			}
			if kind != expectedKind {
				ing.moveToDLQAndAckFor(ctx, client, target, msg, kind, "unexpected audit type on "+expectedKind+" stream: "+kind, 1)
				continue
			}
			var row store.AuditAgentLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAckFor(ctx, client, target, msg, kind, "invalid "+expectedKind+" payload: "+err.Error(), 1)
				continue
			}
			row.Reason = SanitizeAuditText(row.Reason)
			if strings.TrimSpace(row.EventID) == "" {
				row.EventID = "stream-" + msg.ID
			}
			agents = append(agents, parsedAuditMsg[store.AuditAgentLog]{msg: msg, item: row})
		}
		ackIDs := commitTypedAuditBatchFor(ctx, client, ing, target, agents, repo.AppendAgentLogsBatch, repo.AppendAgentLog)
		if len(ackIDs) > 0 {
			if err := ackAndDeleteAuditStreamIDsFor(ctx, client, target, ackIDs); err != nil {
				logger.Warn("[%s] 原子 XACK+XDEL 失败 (%d 条): %v", target.label, len(ackIDs), err)
			}
		}
	}
}

func (ing *auditAsyncIngester) flushRedisBatchPlatV2(ctx context.Context, client redis.UniversalClient, repo store.AuditRepository, msgs []redis.XMessage) {
	if len(msgs) == 0 || repo == nil {
		return
	}
	var (
		plats  []parsedAuditMsg[store.AuditPlatformLog]
		hosts  []parsedAuditMsg[store.AuditHostLog]
		ackIDs []string
	)
	for _, msg := range msgs {
		kind := strings.TrimSpace(streamValueString(msg.Values["type"]))
		raw := streamValueString(msg.Values["payload"])
		if raw == "" {
			ing.moveToDLQAndAckFor(ctx, client, auditStreamTargetIngestV2, msg, kind, "empty ingest_v2 audit payload", 1)
			continue
		}
		switch kind {
		case auditKindPlatform:
			var row store.AuditPlatformLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAckFor(ctx, client, auditStreamTargetIngestV2, msg, kind, "invalid platform v2 payload: "+err.Error(), 1)
				continue
			}
			if strings.TrimSpace(row.EventID) == "" {
				row.EventID = "stream-" + msg.ID
			}
			plats = append(plats, parsedAuditMsg[store.AuditPlatformLog]{msg: msg, item: row})
		case auditKindHost:
			var row store.AuditHostLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAckFor(ctx, client, auditStreamTargetIngestV2, msg, kind, "invalid host v2 payload: "+err.Error(), 1)
				continue
			}
			if strings.TrimSpace(row.ID) == "" {
				row.ID = "stream-" + msg.ID
			}
			hosts = append(hosts, parsedAuditMsg[store.AuditHostLog]{msg: msg, item: row})
		default:
			ing.moveToDLQAndAckFor(ctx, client, auditStreamTargetIngestV2, msg, kind, "unexpected audit type on ingest_v2 stream: "+kind, 1)
		}
	}
	ackIDs = append(ackIDs, commitTypedAuditBatchFor(ctx, client, ing, auditStreamTargetIngestV2, plats, repo.AppendPlatformLogsBatch, repo.AppendPlatformLog)...)
	ackIDs = append(ackIDs, commitTypedAuditBatchFor(ctx, client, ing, auditStreamTargetIngestV2, hosts, repo.AppendHostLogsBatch, repo.AppendHostLog)...)
	if len(ackIDs) > 0 {
		if err := ackAndDeleteAuditStreamIDsFor(ctx, client, auditStreamTargetIngestV2, ackIDs); err != nil {
			logger.Warn("[AuditIngesterPlatV2] 原子 XACK+XDEL 失败 (%d 条): %v", len(ackIDs), err)
		}
	}
}

func commitTypedAuditBatchFor[T any](
	ctx context.Context,
	client redis.UniversalClient,
	ing *auditAsyncIngester,
	target auditStreamTarget,
	items []parsedAuditMsg[T],
	batchFn func(context.Context, []T) (int, error),
	singleFn func(context.Context, T) error,
) []string {
	if len(items) == 0 {
		return nil
	}
	rows := make([]T, len(items))
	for i, it := range items {
		rows[i] = it.item
	}
	if _, err := batchFn(ctx, rows); err == nil {
		ackIDs := make([]string, len(items))
		for i, it := range items {
			ackIDs[i] = it.msg.ID
		}
		return ackIDs
	} else if len(items) == 1 {
		ing.handleFailedStreamMsgFor(ctx, client, target, items[0].msg, err)
		return nil
	} else {
		logger.Warn("[%s] 批量写入失败（拆分为逐条提交以隔离毒丸消息）: %v", target.label, err)
	}
	var ackIDs []string
	for _, it := range items {
		if err := singleFn(ctx, it.item); err != nil {
			ing.handleFailedStreamMsgFor(ctx, client, target, it.msg, err)
		} else {
			ackIDs = append(ackIDs, it.msg.ID)
		}
	}
	return ackIDs
}

func (ing *auditAsyncIngester) handleFailedStreamMsgFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget, msg redis.XMessage, writeErr error) {
	pend, err := client.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: target.stream,
		Group:  target.group,
		Start:  msg.ID,
		End:    msg.ID,
		Count:  1,
	}).Result()
	if err != nil {
		logger.Warn("[%s] 查询 XPENDING 重试次数失败 (id=%s): %v", target.label, msg.ID, err)
		return
	}
	if len(pend) == 0 || pend[0].RetryCount < ing.cfg.maxRetries {
		return
	}
	kind := strings.TrimSpace(streamValueString(msg.Values["type"]))
	ing.moveToDLQAndAckFor(ctx, client, target, msg, kind, writeErr.Error(), pend[0].RetryCount)
}

func (ing *auditAsyncIngester) moveToDLQAndAckFor(ctx context.Context, client redis.UniversalClient, target auditStreamTarget, msg redis.XMessage, kind, errMsg string, retryCount int64) {
	dlqBytes, _ := json.Marshal(auditStreamDLQEntry{
		StreamID:   msg.ID,
		Type:       kind,
		Payload:    streamValueString(msg.Values["payload"]),
		EnqueuedAt: streamValueString(msg.Values["enqueued_at"]),
		FailedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		RetryCount: retryCount,
		Error:      errMsg,
	})
	opCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.RPush(opCtx, target.dlq, string(dlqBytes)).Err(); err != nil {
		logger.Error("[%s] 写入死信队列 %s 失败 (id=%s): %v", target.label, target.dlq, msg.ID, err)
		return
	}
	_ = client.LTrim(opCtx, target.dlq, -auditStreamDLQMaxLen, -1).Err()
	if err := ackAndDeleteAuditStreamIDsFor(opCtx, client, target, []string{msg.ID}); err != nil {
		logger.Warn("[%s] DLQ 后原子 XACK+XDEL 失败 (id=%s): %v", target.label, msg.ID, err)
	}
	logger.Error("[%s] 审计条目投递失败达 %d 次，已移入 DLQ %s (id=%s, type=%s): %s",
		target.label, retryCount, target.dlq, msg.ID, kind, errMsg)
}

func (ing *auditAsyncIngester) reclaimRedisPendingFor(
	ctx context.Context,
	client redis.UniversalClient,
	repo store.AuditRepository,
	target auditStreamTarget,
	flushFn func(context.Context, redis.UniversalClient, store.AuditRepository, []redis.XMessage),
) {
	if ctx.Err() != nil || repo == nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pend, err := client.XPendingExt(opCtx, &redis.XPendingExtArgs{
		Stream: target.stream,
		Group:  target.group,
		Start:  "-",
		End:    "+",
		Count:  int64(ing.cfg.batchSize),
	}).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
			logger.Debug("[%s] XPENDING 查询失败: %v", target.label, err)
		}
		return
	}
	var staleIDs []string
	for _, p := range pend {
		if p.Idle >= ing.cfg.reclaimIdle {
			staleIDs = append(staleIDs, p.ID)
		}
	}
	if len(staleIDs) == 0 {
		return
	}
	claimed, err := client.XClaim(opCtx, &redis.XClaimArgs{
		Stream:   target.stream,
		Group:    target.group,
		Consumer: ing.consumerName,
		MinIdle:  ing.cfg.reclaimIdle,
		Messages: staleIDs,
	}).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
			logger.Debug("[%s] XCLAIM 认领失败: %v", target.label, err)
		}
		return
	}
	var valid []redis.XMessage
	var missingIDs []string
	for _, msg := range claimed {
		if len(msg.Values) == 0 {
			missingIDs = append(missingIDs, msg.ID)
			continue
		}
		valid = append(valid, msg)
	}
	if len(missingIDs) > 0 {
		logger.Warn("[%s] XCLAIM 发现 %d 条已缺失消息体，执行原子 XACK+XDEL 清理: %v", target.label, len(missingIDs), missingIDs)
		_ = ackAndDeleteAuditStreamIDsFor(opCtx, client, target, missingIDs)
	}
	if len(valid) > 0 {
		flushFn(opCtx, client, repo, valid)
	}
}
