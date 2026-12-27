package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wonderivan/logger"
)

const (
	defaultAuditStreamMaxLen = 50000
	auditStreamDLQMaxLen     = 1000
	auditIngestBatchSize     = 100
	auditIngestFlushInterval = 500 * time.Millisecond
	auditIngestMemQueueCap   = 2048
	auditStreamReclaimIdle   = 30 * time.Second
	auditStreamReclaimEvery  = 10 * time.Second
	auditStreamMaxRetries    = 3

	auditKindPlatform = "platform"
	auditKindHost     = "host"
	auditKindAgent    = "agent"
	auditKindAgentV2  = "agent_v2"
	auditKindAgentV3  = "agent_v3"
)

var (
	auditStreamMaxLenOverride atomic.Int64
	errAuditStreamFull        = errors.New("audit stream full")
)

func currentAuditStreamMaxLen() int64 {
	if v := auditStreamMaxLenOverride.Load(); v > 0 {
		return v
	}
	return defaultAuditStreamMaxLen
}

type auditChannelItem struct {
	kind     string
	platform PlatformAuditEntry
	hostLog  *HostAuditLog
	host     HostAuditEntry
	agentLog *AgentAuditLog
	agent    AgentAuditEntry
}

type auditStreamDLQEntry struct {
	StreamID   string `json:"stream_id"`
	Type       string `json:"type"`
	Payload    string `json:"payload"`
	EnqueuedAt string `json:"enqueued_at,omitempty"`
	FailedAt   string `json:"failed_at"`
	RetryCount int64  `json:"retry_count"`
	Error      string `json:"error,omitempty"`
}

type auditIngesterConfig struct {
	batchSize     int
	flushInterval time.Duration
	reclaimIdle   time.Duration
	reclaimEvery  time.Duration
	maxRetries    int64
	queueCap      int
}

func defaultAuditIngesterConfig() auditIngesterConfig {
	return auditIngesterConfig{
		batchSize:     auditIngestBatchSize,
		flushInterval: auditIngestFlushInterval,
		reclaimIdle:   auditStreamReclaimIdle,
		reclaimEvery:  auditStreamReclaimEvery,
		maxRetries:    auditStreamMaxRetries,
		queueCap:      auditIngestMemQueueCap,
	}
}

type auditAsyncIngester struct {
	mu           sync.RWMutex
	running      bool
	stopping     bool
	useStream    bool
	consumerName string
	cfg          auditIngesterConfig
	loopCtx      context.Context
	loopCancel   context.CancelFunc
	memCh        chan auditChannelItem
	doneCh       chan struct{}
	streamDone   []chan struct{}
}

var (
	auditIngesterMu     sync.RWMutex
	globalAuditIngester *auditAsyncIngester
)

func getGlobalAuditIngester() *auditAsyncIngester {
	auditIngesterMu.RLock()
	ing := globalAuditIngester
	auditIngesterMu.RUnlock()
	return ing
}

// StartAuditIngester 启动统一异步审计写入器（HA + Valkey 模式消费 Redis Stream，非 HA / 无 Valkey 模式启动有界内存队列批量落盘）。
func StartAuditIngester(ctx context.Context) {
	startAuditIngesterWithConfig(ctx, defaultAuditIngesterConfig())
}

func startAuditIngesterWithConfig(ctx context.Context, cfg auditIngesterConfig) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.batchSize <= 0 {
		cfg.batchSize = auditIngestBatchSize
	}
	if cfg.flushInterval <= 0 {
		cfg.flushInterval = auditIngestFlushInterval
	}
	if cfg.reclaimEvery <= 0 {
		cfg.reclaimEvery = auditStreamReclaimEvery
	}
	if cfg.maxRetries <= 0 {
		cfg.maxRetries = auditStreamMaxRetries
	}
	if cfg.queueCap <= 0 {
		cfg.queueCap = auditIngestMemQueueCap
	}

	auditIngesterMu.Lock()
	defer auditIngesterMu.Unlock()
	if globalAuditIngester != nil {
		globalAuditIngester.mu.RLock()
		active := globalAuditIngester.running && !globalAuditIngester.stopping
		globalAuditIngester.mu.RUnlock()
		if active {
			return
		}
	}

	rt := GetHARuntime()
	useStream := rt != nil && rt.Redis != nil && rt.Redis.Client() != nil && rt.Audit != nil
	loopCtx, loopCancel := context.WithCancel(ctx)
	ing := &auditAsyncIngester{
		running:      true,
		useStream:    useStream,
		consumerName: buildAuditConsumerName(rt),
		cfg:          cfg,
		loopCtx:      loopCtx,
		loopCancel:   loopCancel,
		doneCh:       make(chan struct{}),
	}
	if !useStream {
		ing.memCh = make(chan auditChannelItem, cfg.queueCap)
	}
	globalAuditIngester = ing

	if useStream {
		ing.startAuditStream(rt, auditStreamTargetAgentV2, ing.agentBatchWriter(auditStreamTargetAgentV2, auditKindAgentV2))
		ing.startAuditStream(rt, auditStreamTargetAgentV3, ing.agentBatchWriter(auditStreamTargetAgentV3, auditKindAgentV3))
		ing.startAuditStream(rt, auditStreamTargetIngestV2, ing.flushRedisBatchPlatV2)
		go ing.runRedisStreamLoop(rt)
	} else {
		go ing.runMemChannelLoop()
	}
}

// ShutdownAuditIngester 优雅停止异步审计写入器并排空缓冲批次直至落盘或 ctx 超时。
func ShutdownAuditIngester(ctx context.Context) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	auditIngesterMu.RLock()
	ing := globalAuditIngester
	auditIngesterMu.RUnlock()
	if ing == nil {
		return
	}

	ing.mu.Lock()
	if !ing.running {
		ing.mu.Unlock()
		return
	}
	ing.stopping = true
	cancel := ing.loopCancel
	done := ing.doneCh
	streams := ing.streamDone
	ing.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
	for _, stopped := range streams {
		select {
		case <-stopped:
		case <-ctx.Done():
		}
	}

	ing.mu.Lock()
	ing.running = false
	ing.mu.Unlock()

	auditIngesterMu.Lock()
	if globalAuditIngester == ing {
		globalAuditIngester = nil
	}
	auditIngesterMu.Unlock()
}

func buildAuditConsumerName(rt *HARuntime) string {
	prefix := ""
	if rt != nil && strings.TrimSpace(rt.PodName) != "" {
		prefix = strings.TrimSpace(rt.PodName)
	} else if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		prefix = strings.TrimSpace(host)
	} else {
		prefix = "kubea"
	}
	return prefix + "-" + uuid.NewString()[:8]
}

// AppendPlatformAuditAsync 异步入队平台审计日志（供中间件在 PlatformAudit 单例未初始化时直调，Fail-Safe 回退同步写库）。
func AppendPlatformAuditAsync(entry PlatformAuditEntry) {
	if strings.TrimSpace(entry.EventID) == "" {
		entry.EventID = "pa-" + uuid.NewString()
	}
	if entry.Ts == "" {
		entry.Ts = time.Now().UTC().Format(time.RFC3339)
	}
	if enqueuePlatformAudit(entry) {
		return
	}
	_ = writePlatformAuditToDBSync(entry)
}

func enqueuePlatformAudit(entry PlatformAuditEntry) bool {
	if strings.TrimSpace(entry.EventID) == "" {
		entry.EventID = "pa-" + uuid.NewString()
	}
	ing := getGlobalAuditIngester()
	if ing == nil {
		return false
	}
	ing.mu.RLock()
	if !ing.running || ing.stopping {
		ing.mu.RUnlock()
		return false
	}
	if ing.useStream {
		rt := GetHARuntime()
		row := platformEntryToStore(entry)
		if rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
			if raw, err := json.Marshal(row); err == nil {
				if xaddPlatformAuditStream(rt.Redis.Client(), row, raw) == nil {
					ing.mu.RUnlock()
					return true
				}
			}
		}
		ing.mu.RUnlock()
		if rt != nil && rt.Audit != nil {
			_ = writePlatformAuditRowToDBSync(rt, row)
			return true
		}
		return false
	}
	item := auditChannelItem{kind: auditKindPlatform, platform: entry}
	select {
	case ing.memCh <- item:
		ing.mu.RUnlock()
		return true
	default:
		ing.mu.RUnlock()
		return false
	}
}

func enqueueHostAudit(h *HostAuditLog, entry HostAuditEntry) bool {
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = "ha-" + uuid.NewString()[:8]
	}
	ing := getGlobalAuditIngester()
	if ing == nil {
		return false
	}
	ing.mu.RLock()
	if !ing.running || ing.stopping {
		ing.mu.RUnlock()
		return false
	}
	if ing.useStream {
		rt := GetHARuntime()
		row := hostEntryToStore(entry)
		if rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
			if raw, err := json.Marshal(row); err == nil {
				if xaddHostAuditStream(rt.Redis.Client(), row, raw) == nil {
					ing.mu.RUnlock()
					return true
				}
			}
		}
		ing.mu.RUnlock()
		if rt != nil && rt.Audit != nil {
			h.appendToHASync(rt, entry)
			return true
		}
		return false
	}
	item := auditChannelItem{kind: auditKindHost, hostLog: h, host: entry}
	select {
	case ing.memCh <- item:
		ing.mu.RUnlock()
		return true
	default:
		ing.mu.RUnlock()
		return false
	}
}

func enqueueAgentAudit(a *AgentAuditLog, entry AgentAuditEntry) bool {
	if strings.TrimSpace(entry.EventID) == "" {
		entry.EventID = "aa-" + uuid.NewString()
	}
	ing := getGlobalAuditIngester()
	if ing == nil {
		return false
	}
	ing.mu.RLock()
	if !ing.running || ing.stopping {
		ing.mu.RUnlock()
		return false
	}
	if ing.useStream {
		rt := GetHARuntime()
		row := agentEntryToStore(entry)
		if rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
			if raw, err := json.Marshal(row); err == nil {
				if xaddAgentAuditStream(rt.Redis.Client(), auditAgentStreamKind(row), raw) == nil {
					ing.mu.RUnlock()
					return true
				}
			}
		}
		ing.mu.RUnlock()
		if rt != nil && rt.Audit != nil {
			a.appendRowToHASync(rt, row)
			return true
		}
		return false
	}
	item := auditChannelItem{kind: auditKindAgent, agentLog: a, agent: entry}
	select {
	case ing.memCh <- item:
		ing.mu.RUnlock()
		return true
	default:
		ing.mu.RUnlock()
		return false
	}
}

func xaddAuditStream(client redis.UniversalClient, kind string, payload []byte) error {
	return xaddAuditStreamToTarget(client, auditStreamTargetV1, kind, payload)
}

func platformEntryToStore(entry PlatformAuditEntry) store.AuditPlatformLog {
	eventID := strings.TrimSpace(entry.EventID)
	if eventID == "" {
		eventID = "pa-" + uuid.NewString()
	}
	return store.AuditPlatformLog{
		EventID:    eventID,
		Ts:         parsePlatformAuditTimestamp(entry.Ts),
		UserID:     entry.UserID,
		Actor:      entry.Actor,
		ActorType:  entry.ActorType,
		ViaAgent:   entry.ViaAgent,
		SessionID:  entry.SessionID,
		TurnID:     entry.TurnID,
		ToolUseID:  entry.ToolUseID,
		ToolName:   entry.ToolName,
		ClientIP:   entry.ClientIP,
		Method:     entry.Method,
		Path:       entry.Path,
		Action:     entry.Action,
		Cluster:    entry.Cluster,
		Kind:       entry.Kind,
		Namespace:  entry.Namespace,
		Name:       entry.Name,
		Status:     entry.Status,
		DurationMs: entry.DurationMs,
	}
}

func parsePlatformAuditTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func writePlatformAuditToDBSync(entry PlatformAuditEntry) bool {
	rt := GetHARuntime()
	if rt == nil || rt.Audit == nil {
		return false
	}
	return writePlatformAuditRowToDBSync(rt, platformEntryToStore(entry))
}

func writePlatformAuditRowToDBSync(rt *HARuntime, row store.AuditPlatformLog) bool {
	if rt == nil || rt.Audit == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Audit.AppendPlatformLog(ctx, row); err != nil {
		logger.Warn("[HA] 写入平台审计日志到 PostgreSQL 失败: %v", err)
	}
	return true
}

func (ing *auditAsyncIngester) markStopping() {
	ing.mu.Lock()
	ing.stopping = true
	ing.mu.Unlock()
}

func (ing *auditAsyncIngester) runMemChannelLoop() {
	defer close(ing.doneCh)
	batch := make([]auditChannelItem, 0, ing.cfg.batchSize)
	timer := time.NewTimer(ing.cfg.flushInterval)
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(ing.cfg.flushInterval)
	}

	flush := func() {
		if len(batch) == 0 {
			return
		}
		ing.flushMemBatch(batch)
		batch = batch[:0]
	}

	for {
		select {
		case <-ing.loopCtx.Done():
			ing.markStopping()
			for {
				select {
				case item := <-ing.memCh:
					batch = append(batch, item)
					if len(batch) >= ing.cfg.batchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		case item := <-ing.memCh:
			batch = append(batch, item)
			if len(batch) >= ing.cfg.batchSize {
				flush()
				resetTimer()
			}
		case <-timer.C:
			flush()
			resetTimer()
		}
	}
}

func (ing *auditAsyncIngester) flushMemBatch(items []auditChannelItem) {
	if len(items) == 0 {
		return
	}
	rt := GetHARuntime()
	if rt != nil && rt.Audit != nil {
		platRows := make([]store.AuditPlatformLog, 0)
		hostRows := make([]store.AuditHostLog, 0)
		agentRows := make([]store.AuditAgentLog, 0)
		for _, it := range items {
			switch it.kind {
			case auditKindPlatform:
				platRows = append(platRows, platformEntryToStore(it.platform))
			case auditKindHost:
				hostRows = append(hostRows, hostEntryToStore(it.host))
			case auditKindAgent:
				agentRows = append(agentRows, agentEntryToStore(it.agent))
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if len(platRows) > 0 {
			if _, err := rt.Audit.AppendPlatformLogsBatch(ctx, platRows); err != nil {
				logger.Warn("[AuditIngester] 批量写入平台审计失败: %v", err)
			}
		}
		if len(hostRows) > 0 {
			if _, err := rt.Audit.AppendHostLogsBatch(ctx, hostRows); err != nil {
				logger.Warn("[AuditIngester] 批量写入主机审计失败: %v", err)
			}
		}
		if len(agentRows) > 0 {
			if _, err := rt.Audit.AppendAgentLogsBatch(ctx, agentRows); err != nil {
				logger.Warn("[AuditIngester] 批量写入 Agent 审计失败: %v", err)
			}
		}
		return
	}

	var platEntries []PlatformAuditEntry
	hostGroups := make(map[*HostAuditLog][]HostAuditEntry)
	agentGroups := make(map[*AgentAuditLog][]AgentAuditEntry)
	for _, it := range items {
		switch it.kind {
		case auditKindPlatform:
			platEntries = append(platEntries, it.platform)
		case auditKindHost:
			if it.hostLog != nil {
				hostGroups[it.hostLog] = append(hostGroups[it.hostLog], it.host)
			}
		case auditKindAgent:
			if it.agentLog != nil {
				agentGroups[it.agentLog] = append(agentGroups[it.agentLog], it.agent)
			}
		}
	}
	if len(platEntries) > 0 && PlatformAudit != nil {
		appendPlatformBatchToFile(PlatformAudit, platEntries)
	}
	for hl, entries := range hostGroups {
		hl.appendBatchToFile(entries)
	}
	for al, entries := range agentGroups {
		al.appendBatchToFile(entries)
	}
}

func appendPlatformBatchToFile(p *PlatformAuditLog, entries []PlatformAuditEntry) {
	if p == nil || len(entries) == 0 {
		return
	}
	var buf bytes.Buffer
	for _, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	f, err := os.OpenFile(p.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入平台审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(buf.Bytes()); err != nil {
		logger.Error("写入平台审计日志失败: " + err.Error())
	}
}

func (ing *auditAsyncIngester) runRedisStreamLoop(rt *HARuntime) {
	defer close(ing.doneCh)
	ing.runRedisStreamLoopForTarget(rt, auditStreamTargetV1, ing.flushRedisBatch)
}

func (ing *auditAsyncIngester) drainRedisStreamOnShutdown(client redis.UniversalClient, repo store.AuditRepository) {
	ing.drainRedisStreamOnShutdownFor(client, repo, auditStreamTargetV1, ing.flushRedisBatch)
}

func ensureAuditStreamGroup(ctx context.Context, client redis.UniversalClient) error {
	return ensureAuditStreamGroupFor(ctx, client, auditStreamTargetV1)
}

type parsedAuditMsg[T any] struct {
	msg  redis.XMessage
	item T
}

func (ing *auditAsyncIngester) flushRedisBatch(ctx context.Context, client redis.UniversalClient, repo store.AuditRepository, msgs []redis.XMessage) {
	if len(msgs) == 0 || repo == nil {
		return
	}
	var (
		plats  []parsedAuditMsg[store.AuditPlatformLog]
		hosts  []parsedAuditMsg[store.AuditHostLog]
		agents []parsedAuditMsg[store.AuditAgentLog]
		ackIDs []string
	)

	for _, msg := range msgs {
		kind := strings.TrimSpace(streamValueString(msg.Values["type"]))
		raw := streamValueString(msg.Values["payload"])
		if raw == "" {
			ing.moveToDLQAndAck(ctx, client, msg, kind, "empty audit payload", 1)
			continue
		}
		switch kind {
		case auditKindPlatform:
			var row store.AuditPlatformLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAck(ctx, client, msg, kind, "invalid platform payload: "+err.Error(), 1)
				continue
			}
			if strings.TrimSpace(row.EventID) == "" {
				row.EventID = "stream-" + msg.ID
			}
			plats = append(plats, parsedAuditMsg[store.AuditPlatformLog]{msg: msg, item: row})
		case auditKindHost:
			var row store.AuditHostLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAck(ctx, client, msg, kind, "invalid host payload: "+err.Error(), 1)
				continue
			}
			if strings.TrimSpace(row.ID) == "" {
				row.ID = "stream-" + msg.ID
			}
			hosts = append(hosts, parsedAuditMsg[store.AuditHostLog]{msg: msg, item: row})
		case auditKindAgent, auditKindAgentV2:
			var row store.AuditAgentLog
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				ing.moveToDLQAndAck(ctx, client, msg, kind, "invalid agent payload: "+err.Error(), 1)
				continue
			}
			row.Reason = SanitizeAuditText(row.Reason)
			if strings.TrimSpace(row.EventID) == "" {
				row.EventID = "stream-" + msg.ID
			}
			agents = append(agents, parsedAuditMsg[store.AuditAgentLog]{msg: msg, item: row})
		default:
			ing.moveToDLQAndAck(ctx, client, msg, kind, "unknown audit type: "+kind, 1)
		}
	}

	ackIDs = append(ackIDs, commitTypedAuditBatch(ctx, client, ing, plats, repo.AppendPlatformLogsBatch, repo.AppendPlatformLog)...)
	ackIDs = append(ackIDs, commitTypedAuditBatch(ctx, client, ing, hosts, repo.AppendHostLogsBatch, repo.AppendHostLog)...)
	ackIDs = append(ackIDs, commitTypedAuditBatch(ctx, client, ing, agents, repo.AppendAgentLogsBatch, repo.AppendAgentLog)...)

	if len(ackIDs) > 0 {
		if err := ackAndDeleteAuditStreamIDs(ctx, client, ackIDs); err != nil {
			logger.Warn("[AuditIngester] 原子 XACK+XDEL 失败 (%d 条): %v", len(ackIDs), err)
		}
	}
}

func commitTypedAuditBatch[T any](
	ctx context.Context,
	client redis.UniversalClient,
	ing *auditAsyncIngester,
	items []parsedAuditMsg[T],
	batchFn func(context.Context, []T) (int, error),
	singleFn func(context.Context, T) error,
) []string {
	return commitTypedAuditBatchFor(ctx, client, ing, auditStreamTargetV1, items, batchFn, singleFn)
}

func (ing *auditAsyncIngester) handleFailedStreamMsg(ctx context.Context, client redis.UniversalClient, msg redis.XMessage, writeErr error) {
	ing.handleFailedStreamMsgFor(ctx, client, auditStreamTargetV1, msg, writeErr)
}

func (ing *auditAsyncIngester) moveToDLQAndAck(ctx context.Context, client redis.UniversalClient, msg redis.XMessage, kind, errMsg string, retryCount int64) {
	ing.moveToDLQAndAckFor(ctx, client, auditStreamTargetV1, msg, kind, errMsg, retryCount)
}

func (ing *auditAsyncIngester) reclaimRedisPending(ctx context.Context, client redis.UniversalClient, repo store.AuditRepository) {
	ing.reclaimRedisPendingFor(ctx, client, repo, auditStreamTargetV1, ing.flushRedisBatch)
}
