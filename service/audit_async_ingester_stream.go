package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

var (
	auditStreamBoundedXAddScript = redis.NewScript(`
if redis.call("XLEN", KEYS[1]) >= tonumber(ARGV[1]) then
    return ""
end
return redis.call("XADD", KEYS[1], "*", "type", ARGV[2], "payload", ARGV[3], "enqueued_at", ARGV[4])
`)

	auditStreamAckAndDelScript = redis.NewScript(`
if #ARGV < 2 then
    return 0
end
local acked = redis.call("XACK", KEYS[1], ARGV[1], unpack(ARGV, 2))
redis.call("XDEL", KEYS[1], unpack(ARGV, 2))
return acked
`)

	// Check the current primary's delivery position and PEL atomically with deletion.
	// Only IDs enter Lua so payload size cannot extend the script's critical section.
	auditStreamPruneBatchScript = redis.NewScript(`
local stream, group = KEYS[1], ARGV[1]
if redis.call("EXISTS", stream) == 0 then
    return {0, 1}
end
local lastDelivered
for _, fields in ipairs(redis.call("XINFO", "GROUPS", stream)) do
    local name, lastID
    for i = 1, #fields, 2 do
        if fields[i] == "name" then name = fields[i + 1] end
        if fields[i] == "last-delivered-id" then lastID = fields[i + 1] end
    end
    if name == group then
        lastDelivered = lastID
        break
    end
end
if not lastDelivered or lastDelivered == "0" or lastDelivered == "0-0" then
    return {0, 1}
end

-- Stream ID components are uint64. Compare decimal strings without converting to Lua numbers.
local function decimalLess(a, b)
    if #a ~= #b then return #a < #b end
    return a < b
end
local maxMS, maxSeq = string.match(lastDelivered, "^(%d+)%-(%d+)$")
if not maxMS then return {0, 1} end
local eligible, stop = {}, 0
for i = 2, #ARGV do
    local id = ARGV[i]
    local ms, seq = string.match(id, "^(%d+)%-(%d+)$")
    if not ms or decimalLess(maxMS, ms) or (ms == maxMS and decimalLess(maxSeq, seq)) then
        stop = 1
        break
    end
    eligible[#eligible + 1] = id
end
if #eligible == 0 then return {0, stop} end
local pending = redis.call("XPENDING", stream, group, eligible[1], eligible[#eligible], #eligible + 1)
local pendingIDs = {}
for _, entry in ipairs(pending) do
    pendingIDs[entry[1]] = true
end
local deletable = {}
for _, id in ipairs(eligible) do
    -- Deleted stream entries can leave PEL records, so a full range can omit live pending IDs.
    if not pendingIDs[id] and (#pending <= #eligible or #redis.call("XPENDING", stream, group, id, id, 1) == 0) then
        deletable[#deletable + 1] = id
    end
end
if #deletable == 0 then return {0, stop} end
return {redis.call("XDEL", stream, unpack(deletable)), stop}
`)

	lastAuditStreamPruneNs atomic.Int64
)

const (
	auditStreamAckChunkSize    = 500
	auditStreamPruneBatchSize  = 128
	auditStreamPruneMaxBatches = 400
)

func ackAndDeleteAuditStreamIDs(ctx context.Context, client redis.UniversalClient, ids []string) error {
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
		args = append(args, store.RedisAuditIngestGroup)
		for _, id := range ids[i:end] {
			args = append(args, id)
		}
		if err := auditStreamAckAndDelScript.Run(ctx, client, []string{store.RedisKeyAuditIngestStream}, args...).Err(); err != nil {
			return err
		}
	}
	return nil
}

// pruneAckedAuditStreamHistory reclaims history delivered and acknowledged by the audit group.
func pruneAckedAuditStreamHistory(ctx context.Context, client redis.UniversalClient) (int, error) {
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
		entries, err := client.XRangeN(opCtx, store.RedisKeyAuditIngestStream, start, "+", auditStreamPruneBatchSize).Result()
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
		args[0] = store.RedisAuditIngestGroup
		for _, entry := range entries {
			args = append(args, entry.ID)
		}
		result, err := auditStreamPruneBatchScript.Run(opCtx, client, []string{store.RedisKeyAuditIngestStream}, args...).Int64Slice()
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
		logger.Info("[AuditIngester] 已回收 %d 条已确认历史 Stream 记录", deletedTotal)
	}
	return deletedTotal, nil
}

func maybePruneAuditStreamOnFull(ctx context.Context, client redis.UniversalClient) bool {
	nowNs := time.Now().UnixNano()
	prev := lastAuditStreamPruneNs.Load()
	if nowNs-prev < int64(time.Second) {
		return false
	}
	if !lastAuditStreamPruneNs.CompareAndSwap(prev, nowNs) {
		return false
	}
	pruned, _ := pruneAckedAuditStreamHistory(ctx, client)
	return pruned > 0
}
