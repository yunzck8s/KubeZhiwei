package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func setupQueryCacheTestRedis(t *testing.T) (*HARuntime, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	rt := &HARuntime{Redis: rs, PodName: "pod-test-a"}
	prevRT := GetHARuntime()
	SetHARuntime(rt)
	ClearQueryCacheDomainVersionLocal("*")
	t.Cleanup(func() {
		SetHARuntime(prevRT)
		ClearQueryCacheDomainVersionLocal("*")
		_ = rs.Close()
	})
	return rt, mr
}

func TestRedisKeysBatch3And4Formats(t *testing.T) {
	if store.RedisKeyAuditIngestStream != "kubea:audit:{ingest}:stream" {
		t.Fatalf("unexpected RedisKeyAuditIngestStream: %q", store.RedisKeyAuditIngestStream)
	}
	if store.RedisKeyAuditIngestDLQ != "kubea:audit:{ingest}:dlq" {
		t.Fatalf("unexpected RedisKeyAuditIngestDLQ: %q", store.RedisKeyAuditIngestDLQ)
	}
	if store.RedisAuditIngestGroup != "kubea-audit-writers" {
		t.Fatalf("unexpected RedisAuditIngestGroup: %q", store.RedisAuditIngestGroup)
	}

	cases := map[string]string{
		store.RedisKeyQueryCache("sla", "overview", "3", "abc"):  "kubea:qc:{sla}:overview:v3:abc",
		store.RedisKeyQueryCacheBlockedVersion("sla"):            "kubea:qc:{sla}:ver:blocked",
		store.RedisKeyQueryCacheVer("sla"):                       "kubea:qc:{sla}:ver",
		store.RedisKeyQueryCacheLock("sla", "abc"):               "kubea:qc:{sla}:lock:abc",
		store.RedisKeySLAAlertEvalSummary():                      "kubea:sla:{eval}:summary:v3",
		store.RedisKeyK8sGracefulPodStatus("TST-1", "prod"):      "kubea:k8s:{graceful}:TST-1:prod",
		store.RedisKeyK8sPodMetrics("TST-1"):                     "kubea:k8s:{metrics}:pods:TST-1",
		store.RedisKeyK8sNodeMetrics("TST-1"):                    "kubea:k8s:{metrics}:nodes:TST-1",
		store.RedisKeyK8sOverviewSection("TST-1", "pods"):        "kubea:k8s:{overview}:TST-1:pods",
		store.RedisKeyK8sCRDCatalog("TST-1", "default"):          "kubea:k8s:{crd}:catalog:TST-1:default",
		store.RedisKeyAgentRunningTurns():                        "kubea:agent:{turns}:running",
		store.RedisKeyAgentLegacyTurnScanLock():                  "kubea:agent:{turns}:legacy_scan",
		store.RedisKeyAuthPAT("hash123"):                         "kubea:auth:pat:{hash123}",
		store.RedisKeyAuthPATRevokeLock("tok1"):                  "kubea:auth:pat:{revoked:tok1}:lock",
		store.RedisKeyQueryCache("a{b}", "c{d}", "1{2}", "h{x}"): "kubea:qc:{a_b_}:c_d_:v1_2_:h_x_",
		store.RedisKeyK8sGracefulPodStatus("", " "):              "kubea:k8s:{graceful}:_:_",
		store.RedisKeyAuthPAT("p{1}"):                            "kubea:auth:pat:{p_1_}",
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("redis key mismatch: got %q, want %q", got, want)
		}
		if !strings.Contains(got, "{") || !strings.Contains(got, "}") {
			t.Fatalf("redis key missing {hash_tag}: %q", got)
		}
	}
}

func TestQueryCache_HitMissGzipEnvelopeAndComputedAt(t *testing.T) {
	rt, mr := setupQueryCacheTestRedis(t)
	ctx := context.Background()

	type samplePayload struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}

	var calls atomic.Int32
	opts := QueryCacheOpts{
		Domain:   "sla",
		Name:     "summary",
		KeyParts: []string{"TST-1", "1h"},
		TTL:      30 * time.Second,
	}

	// Miss -> compute and write gzip envelope
	res1, err := QueryCacheGetOrComputeWithMeta(ctx, opts, func(context.Context) (samplePayload, error) {
		calls.Add(1)
		return samplePayload{Name: "api", Count: 42}, nil
	})
	if err != nil {
		t.Fatalf("first QueryCacheGetOrComputeWithMeta failed: %v", err)
	}
	if res1.FromCache || res1.ComputedAt.IsZero() || res1.Data.Name != "api" || res1.Data.Count != 42 {
		t.Fatalf("unexpected miss result: %+v", res1)
	}

	// Verify Valkey stores gzip-compressed JSON envelope
	cacheKey := store.RedisKeyQueryCache("sla", "summary", "0", HashQueryParts("TST-1", "1h"))
	if !mr.Exists(cacheKey) {
		t.Fatalf("expected cache key %s to exist in miniredis", cacheKey)
	}
	rawBytes, err := rt.Redis.Client().Get(ctx, cacheKey).Bytes()
	if err != nil {
		t.Fatalf("raw redis GET failed: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(rawBytes))
	if err != nil {
		t.Fatalf("expected gzip payload, got err: %v", err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatalf("gzip read failed: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(plain, &env); err != nil {
		t.Fatalf("json unmarshal envelope failed: %v", err)
	}
	if _, ok := env["computed_at"]; !ok {
		t.Fatalf("envelope missing computed_at: %s", string(plain))
	}
	if _, ok := env["data"]; !ok {
		t.Fatalf("envelope missing data: %s", string(plain))
	}

	// Hit -> computeFn must not be called, ComputedAt matches res1
	res2, err := QueryCacheGetOrComputeWithMeta(ctx, opts, func(context.Context) (samplePayload, error) {
		calls.Add(1)
		return samplePayload{Name: "stale", Count: 99}, nil
	})
	if err != nil {
		t.Fatalf("second QueryCacheGetOrComputeWithMeta failed: %v", err)
	}
	if !res2.FromCache || !res2.ComputedAt.Equal(res1.ComputedAt) || res2.Data.Count != 42 {
		t.Fatalf("unexpected hit result: %+v (res1=%+v)", res2, res1)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected computeFn called once, got %d", got)
	}

	// QueryCacheGetOrCompute helper returns Data directly
	val, err := QueryCacheGetOrCompute(ctx, opts, func(context.Context) (samplePayload, error) {
		calls.Add(1)
		return samplePayload{}, nil
	})
	if err != nil || val.Count != 42 || calls.Load() != 1 {
		t.Fatalf("QueryCacheGetOrCompute unexpected: val=%+v err=%v calls=%d", val, err, calls.Load())
	}
}

func TestQueryCache_MaxBytesSkip(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	ctx := context.Background()

	// Uncompressible-ish varied payload that exceeds tiny MaxBytes even after gzip
	bigPayload := make([]byte, 512)
	for i := range bigPayload {
		bigPayload[i] = byte((i*31 + 17) % 251)
	}
	opts := QueryCacheOpts{
		Domain:   "nginx",
		Name:     "oversize",
		KeyParts: []string{"k1"},
		TTL:      time.Minute,
		MaxBytes: 32,
	}

	got, err := QueryCacheGetOrCompute(ctx, opts, func(context.Context) ([]byte, error) {
		return bigPayload, nil
	})
	if err != nil || len(got) != len(bigPayload) {
		t.Fatalf("expected compute result despite MaxBytes skip, len=%d err=%v", len(got), err)
	}
	cacheKey := store.RedisKeyQueryCache("nginx", "oversize", "0", HashQueryParts("k1"))
	if mr.Exists(cacheKey) {
		t.Fatalf("expected oversized key %s to be skipped, but it exists", cacheKey)
	}

	// Direct QueryCacheWriteRaw also respects MaxBytes
	rawKey := store.RedisKeyQueryCache("nginx", "oversize-raw", "0", "h1")
	QueryCacheWriteRaw(ctx, rawKey, time.Minute, 32, bigPayload)
	if mr.Exists(rawKey) {
		t.Fatalf("expected QueryCacheWriteRaw to skip oversized key %s", rawKey)
	}
}

func TestQueryCache_SingleflightCallerCancelIsolation(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	opts := QueryCacheOpts{
		Domain:         "sla",
		Name:           "sf-cancel",
		KeyParts:       []string{"c1"},
		TTL:            30 * time.Second,
		ComputeTimeout: 5 * time.Second,
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2 := context.Background()

	type out struct {
		res QueryCacheResult[string]
		err error
	}
	ch1 := make(chan out, 1)
	ch2 := make(chan out, 1)

	go func() {
		r, err := QueryCacheGetOrComputeWithMeta(ctx1, opts, func(c context.Context) (string, error) {
			calls.Add(1)
			close(started)
			<-release
			if c.Err() != nil {
				return "", c.Err()
			}
			return "ok-value", nil
		})
		ch1 <- out{res: r, err: err}
	}()

	<-started
	go func() {
		r, err := QueryCacheGetOrComputeWithMeta(ctx2, opts, func(c context.Context) (string, error) {
			calls.Add(1)
			return "should-not-run-twice", nil
		})
		ch2 <- out{res: r, err: err}
	}()

	// Allow goroutine 2 to enter singleflight DoChan
	time.Sleep(50 * time.Millisecond)
	cancel1()

	o1 := <-ch1
	if !errors.Is(o1.err, context.Canceled) {
		t.Fatalf("caller 1 expected context.Canceled, got err=%v res=%+v", o1.err, o1.res)
	}

	close(release)
	o2 := <-ch2
	if o2.err != nil || o2.res.Data != "ok-value" {
		t.Fatalf("caller 2 must survive caller 1 cancel, got res=%+v err=%v", o2.res, o2.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected singleflight computeFn called once, got %d", calls.Load())
	}
}

func TestQueryCache_NoCacheBypassAndRefill(t *testing.T) {
	_, _ = setupQueryCacheTestRedis(t)
	ctx := context.Background()

	baseOpts := QueryCacheOpts{
		Domain:   "grafana",
		Name:     "dash",
		KeyParts: []string{"TST-1", "uid-1"},
		TTL:      time.Minute,
	}

	r1, err := QueryCacheGetOrComputeWithMeta(ctx, baseOpts, func(context.Context) (string, error) {
		return "v1", nil
	})
	if err != nil || r1.Data != "v1" || r1.FromCache {
		t.Fatalf("seed failed: %+v err=%v", r1, err)
	}

	// NoCache bypasses existing cache and refills it with fresh v2
	noCacheOpts := baseOpts
	noCacheOpts.NoCache = true
	r2, err := QueryCacheGetOrComputeWithMeta(ctx, noCacheOpts, func(context.Context) (string, error) {
		return "v2", nil
	})
	if err != nil || r2.Data != "v2" || r2.FromCache {
		t.Fatalf("nocache expected fresh v2, got %+v err=%v", r2, err)
	}

	// Subsequent normal read hits the refilled v2
	r3, err := QueryCacheGetOrComputeWithMeta(ctx, baseOpts, func(context.Context) (string, error) {
		return "v3-should-not-run", nil
	})
	if err != nil || r3.Data != "v2" || !r3.FromCache {
		t.Fatalf("subsequent hit expected refilled v2 from cache, got %+v err=%v", r3, err)
	}
}

func TestQueryCache_CrossReplicaLockPolling(t *testing.T) {
	rt, _ := setupQueryCacheTestRedis(t)
	ctx := context.Background()

	opts := QueryCacheOpts{
		Domain:   "sla",
		Name:     "lock-poll",
		KeyParts: []string{"TST-1", "24h"},
		TTL:      time.Minute,
	}
	hash := HashQueryParts(opts.KeyParts...)
	cacheKey := store.RedisKeyQueryCache(opts.Domain, opts.Name, "0", hash)
	lockKey := store.RedisKeyQueryCacheLock(opts.Domain, hash)

	// Simulate another replica holding the distributed lock
	acquired, err := rt.Redis.AcquireLock(ctx, lockKey, "remote-pod", 10*time.Second)
	if err != nil || !acquired {
		t.Fatalf("pre-acquire lock failed: ok=%v err=%v", acquired, err)
	}

	var loserComputed atomic.Bool
	go func() {
		time.Sleep(250 * time.Millisecond)
		QueryCacheWriteRaw(context.Background(), cacheKey, time.Minute, 0, "from-remote-replica")
		_, _ = rt.Redis.ReleaseLock(context.Background(), lockKey, "remote-pod")
	}()

	res, err := QueryCacheGetOrComputeWithMeta(ctx, opts, func(context.Context) (string, error) {
		loserComputed.Store(true)
		return "loser-fallback", nil
	})
	if err != nil {
		t.Fatalf("lock loser failed: %v", err)
	}
	if loserComputed.Load() {
		t.Fatalf("lock loser should have observed remote replica cache write instead of computing")
	}
	if !res.FromCache || res.Data != "from-remote-replica" {
		t.Fatalf("unexpected lock loser result: %+v", res)
	}
}

func TestQueryCache_DomainVersionBumpAndPubSubClear(t *testing.T) {
	rt, _ := setupQueryCacheTestRedis(t)
	ctx := context.Background()

	if v := QueryCacheDomainVersion(ctx, "sla"); v != "0" {
		t.Fatalf("initial version expected 0, got %q", v)
	}

	// Simulate remote bump directly in Valkey while local 2s soft cache holds "0"
	if err := rt.Redis.Client().Set(ctx, store.RedisKeyQueryCacheVer("sla"), "5", 0).Err(); err != nil {
		t.Fatalf("redis SET failed: %v", err)
	}
	if v := QueryCacheDomainVersion(ctx, "sla"); v != "0" {
		t.Fatalf("expected 2s local soft cache hit returning 0, got %q", v)
	}

	// ha_cache_sync dispatchHAInvalidate("qc:sla") clears local soft cache immediately
	dispatchHAInvalidate("qc:sla")
	if v := QueryCacheDomainVersion(ctx, "sla"); v != "5" {
		t.Fatalf("expected refreshed version 5 after ClearQueryCacheDomainVersionLocal, got %q", v)
	}

	// Subscribe to invalidation channel to verify BumpQueryCacheDomainVersion publishes "qc:sla"
	ps := rt.Redis.Subscribe(ctx, store.RedisChannelInvalidate)
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		t.Fatalf("pubsub subscribe failed: %v", err)
	}

	BumpQueryCacheDomainVersion(ctx, "sla")
	if v := QueryCacheDomainVersion(ctx, "sla"); v != "6" {
		t.Fatalf("expected bumped version 6, got %q", v)
	}

	select {
	case msg := <-ps.Channel():
		if !strings.Contains(msg.Payload, `"topic":"qc:sla"`) {
			t.Fatalf("expected qc:sla invalidation payload, got %q", msg.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for qc:sla PubSub message")
	}
}

func TestQueryCache_RejectedBumpBlocksPeerAndRetriesWithoutRead(t *testing.T) {
	writer, mr := setupQueryCacheTestRedis(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	peer := &HARuntime{
		Redis:   store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 2*time.Second),
		PodName: "pod-test-b",
	}
	t.Cleanup(func() { _ = peer.Redis.Close() })
	const domain = slaQueryCacheDomain
	const oldVersion = "7"
	versionKey := store.RedisKeyQueryCacheVer(domain)
	if err := mr.Set(versionKey, oldVersion); err != nil {
		t.Fatal(err)
	}
	hook := &faultInjectRedisHook{
		failCmdKeyPrefix: "incr " + versionKey,
		failErr:          errors.New("Valkey INCR temporarily unavailable"),
	}
	hook.active.Store(true)
	writer.Redis.Client().AddHook(hook)

	now := AlignTimeWindowEnd(time.Now(), time.Minute)
	ch := &ClickHouseService{}
	settings := DefaultMonitorSLASettings(nil)
	_, opts := ch.budget30dDomainsCacheOpts(now, ch.budget30dCacheScope(""), settings, false)
	cacheKey := store.RedisKeyQueryCache(opts.Domain, opts.Name, oldVersion, HashQueryParts(opts.KeyParts...))
	QueryCacheWriteRaw(ctx, cacheKey, time.Minute, 0, map[string]SLAErrorBudgetCount{"warm": {}})
	if _, hit := ch.tryReadSharedDomainBudget30d(ctx, now, settings, false); !hit {
		t.Fatal("expected seeded old budget cache to be readable")
	}

	BumpQueryCacheDomainVersion(ctx, domain)
	for _, replica := range []*HARuntime{writer, peer} {
		SetHARuntime(replica)
		if version := QueryCacheDomainVersion(ctx, domain); version != "" {
			t.Fatalf("%s used blocked version %q", replica.PodName, version)
		}
		if _, hit := ch.tryReadSharedDomainBudget30d(ctx, now, settings, false); hit {
			t.Fatalf("%s returned the old budget during the pending bump", replica.PodName)
		}
	}

	SetHARuntime(writer)
	ps := peer.Redis.Subscribe(ctx, store.RedisChannelInvalidate)
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		t.Fatal(err)
	}
	hook.active.Store(false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runQueryCacheBumpRetryLoop(ctx, writer.Redis.Client())
	}()
	defer func() { cancel(); <-done }()
	select {
	case msg := <-ps.Channel():
		if !strings.Contains(msg.Payload, "qc:"+domain) {
			t.Fatalf("unexpected invalidation message %q", msg.Payload)
		}
	case <-ctx.Done():
		t.Fatal("version retry did not run without a catalog read")
	}
	if version, err := mr.Get(versionKey); err != nil || version != "8" {
		t.Fatalf("compensated version = %q, err=%v", version, err)
	}
	SetHARuntime(peer)
	if version := QueryCacheDomainVersion(ctx, domain); version != "8" {
		t.Fatalf("peer did not accept advanced version: %q", version)
	}
}

func TestQueryCache_HelpersAndFailOpenWhenValkeyDown(t *testing.T) {
	// AlignTimeWindowEnd truncates UTC time to bucket
	ts := time.Date(2026, 11, 25, 10, 7, 43, 123, time.FixedZone("UTC+8", 8*3600))
	aligned := AlignTimeWindowEnd(ts, 5*time.Minute)
	want := time.Date(2026, 11, 25, 2, 5, 0, 0, time.UTC)
	if !aligned.Equal(want) || aligned.Location() != time.UTC {
		t.Fatalf("AlignTimeWindowEnd = %v (%v), want %v (UTC)", aligned, aligned.Location(), want)
	}

	// ParseNoCache
	for _, truthy := range []string{"1", "true", "TRUE", "Yes", " yes "} {
		if !ParseNoCache(truthy) {
			t.Fatalf("ParseNoCache(%q) = false, want true", truthy)
		}
	}
	for _, falsy := range []string{"", "0", "false", "no", "2"} {
		if ParseNoCache(falsy) {
			t.Fatalf("ParseNoCache(%q) = true, want false", falsy)
		}
	}

	// HashQueryParts: "" vs "__EMPTY__" and boundary separation never collide
	hEmpty := HashQueryParts("")
	hSentinel := HashQueryParts("__EMPTY__")
	if hEmpty == hSentinel || len(hEmpty) != 40 || len(hSentinel) != 40 {
		t.Fatalf("HashQueryParts collision or invalid SHA-1 length: %q vs %q", hEmpty, hSentinel)
	}
	if HashQueryParts("a", "b") == HashQueryParts("ab") {
		t.Fatalf("HashQueryParts length-prefix failed to separate [a,b] vs [ab]")
	}

	// Valkey down -> fail-open compute directly
	_, mr := setupQueryCacheTestRedis(t)
	mr.Close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, err := QueryCacheGetOrComputeWithMeta(context.Background(), QueryCacheOpts{
			Domain:   "sla",
			Name:     "down",
			KeyParts: []string{"k"},
			TTL:      time.Minute,
		}, func(context.Context) (string, error) {
			return "direct-when-down", nil
		})
		if err != nil || res.Data != "direct-when-down" || res.FromCache {
			t.Errorf("fail-open failed when Valkey down: res=%+v err=%v", res, err)
		}
	}()
	wg.Wait()

	// HARuntime == nil -> fail-open as well
	SetHARuntime(nil)
	got, err := QueryCacheGetOrCompute(context.Background(), QueryCacheOpts{
		Domain:   "sla",
		Name:     "nil-rt",
		KeyParts: []string{"k"},
		TTL:      time.Minute,
	}, func(context.Context) (int, error) {
		return 7, nil
	})
	if err != nil || got != 7 {
		t.Fatalf("nil HARuntime fail-open failed: got=%d err=%v", got, err)
	}
}

type blockingBumpIncrHook struct {
	targetKey   string
	incrCalls   atomic.Int32
	entered     chan struct{}
	enteredOnce sync.Once
	release     chan struct{}
	failFirst   bool
}

func (h *blockingBumpIncrHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *blockingBumpIncrHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if strings.EqualFold(cmd.FullName(), "incr") && cmdKeyArg(cmd) == h.targetKey {
			n := h.incrCalls.Add(1)
			if n == 1 {
				h.enteredOnce.Do(func() { close(h.entered) })
				<-h.release
				if h.failFirst {
					err := errors.New("injected incr failure")
					cmd.SetErr(err)
					return err
				}
			}
		}
		return next(ctx, cmd)
	}
}

func (h *blockingBumpIncrHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		return next(ctx, cmds)
	}
}

func TestQueryCache_ConcurrentBumpsSerializeInFlight(t *testing.T) {
	t.Run("failed_first_bump_does_not_block_newer_version", func(t *testing.T) {
		rt, mr := setupQueryCacheTestRedis(t)
		const domain = "crd"
		versionKey := store.RedisKeyQueryCacheVer(domain)
		blockedKey := store.RedisKeyQueryCacheBlockedVersion(domain)

		hook := &blockingBumpIncrHook{
			targetKey: versionKey,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
			failFirst: true,
		}
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(hook.release) }) })
		rt.Redis.Client().AddHook(hook)

		bump1Done := make(chan struct{})
		go func() {
			defer close(bump1Done)
			BumpQueryCacheDomainVersion(context.Background(), domain)
		}()

		select {
		case <-hook.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for bump #1 to enter INCR")
		}

		// Bump #2 arrives while bump #1 INCR is in-flight: must serialize via queryCachePendingBump without overlapping INCR.
		bump2Done := make(chan struct{})
		go func() {
			defer close(bump2Done)
			BumpQueryCacheDomainVersion(context.Background(), domain)
		}()
		select {
		case <-bump2Done:
		case <-time.After(2 * time.Second):
			t.Fatal("bump #2 blocked waiting on in-flight bump #1")
		}
		if got := hook.incrCalls.Load(); got != 1 {
			t.Fatalf("expected concurrent bump #2 not to issue overlapping INCR, got incrCalls=%d", got)
		}

		releaseOnce.Do(func() { close(hook.release) })
		select {
		case <-bump1Done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for bump #1 to return")
		}

		if blockedVer, err := mr.Get(blockedKey); err != nil || blockedVer != "0" {
			t.Fatalf("expected :blocked to hold %q, got %q (err=%v)", "0", blockedVer, err)
		}
		queryCacheVerMu.RLock()
		pending, hasPending := queryCachePendingBump[domain]
		queryCacheVerMu.RUnlock()
		if !hasPending || pending.inFlight {
			t.Fatalf("expected domain %q pending with inFlight=false, got hasPending=%v pending=%+v", domain, hasPending, pending)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ps := rt.Redis.Subscribe(ctx, store.RedisChannelInvalidate)
		defer ps.Close()
		if _, err := ps.Receive(ctx); err != nil {
			t.Fatal(err)
		}
		loopDone := make(chan struct{})
		go func() {
			defer close(loopDone)
			runQueryCacheBumpRetryLoop(ctx, rt.Redis.Client())
		}()
		defer func() { cancel(); <-loopDone }()

		select {
		case msg := <-ps.Channel():
			if !strings.Contains(msg.Payload, "qc:"+domain) {
				t.Fatalf("unexpected invalidation payload %q", msg.Payload)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for retry loop compensation")
		}
		if ver, err := mr.Get(versionKey); err != nil || ver != "1" {
			t.Fatalf("expected compensated version=1, got %q (err=%v)", ver, err)
		}
		if ver := QueryCacheDomainVersion(ctx, domain); ver != "1" {
			t.Fatalf("QueryCacheDomainVersion = %q, want %q", ver, "1")
		}
	})

	t.Run("midflight_second_bump_triggers_followup_incr", func(t *testing.T) {
		rt, mr := setupQueryCacheTestRedis(t)
		const domain = "sla"
		versionKey := store.RedisKeyQueryCacheVer(domain)

		hook := &blockingBumpIncrHook{
			targetKey: versionKey,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
			failFirst: false,
		}
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(hook.release) }) })
		rt.Redis.Client().AddHook(hook)

		bump1Done := make(chan struct{})
		go func() {
			defer close(bump1Done)
			BumpQueryCacheDomainVersion(context.Background(), domain)
		}()

		select {
		case <-hook.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for bump #1 to enter INCR")
		}

		BumpQueryCacheDomainVersion(context.Background(), domain)
		if got := hook.incrCalls.Load(); got != 1 {
			t.Fatalf("expected bump #2 not to issue overlapping INCR while #1 in-flight, got %d", got)
		}

		releaseOnce.Do(func() { close(hook.release) })
		select {
		case <-bump1Done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for serialized bumps to finish")
		}

		if got := hook.incrCalls.Load(); got != 2 {
			t.Fatalf("expected follow-up INCR for mid-flight bump #2, got incrCalls=%d", got)
		}
		if ver, err := mr.Get(versionKey); err != nil || ver != "2" {
			t.Fatalf("expected version=2 after follow-up INCR, got %q (err=%v)", ver, err)
		}
		queryCacheVerMu.RLock()
		_, stillPending := queryCachePendingBump[domain]
		queryCacheVerMu.RUnlock()
		if stillPending {
			t.Fatal("expected queryCachePendingBump to be cleared after follow-up INCR")
		}
		if ver := QueryCacheDomainVersion(context.Background(), domain); ver != "2" {
			t.Fatalf("QueryCacheDomainVersion = %q, want %q", ver, "2")
		}
	})
}

func TestQueryCache_BoundedStreamingGzipRoundTripAndAbort(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	ctx := context.Background()

	// 1. 正常载荷经 BestSpeed 流式压缩写入并可通过 QueryCacheReadRaw 解压还原
	want := map[string]SLAErrorBudgetCount{
		"api.example.com": {Total: 1200, Success: 1188},
		"":                {Total: 300, Success: 295},
	}
	okKey := store.RedisKeyQueryCache("sla", "budget30d_domains", "0", "roundtrip")
	QueryCacheWriteRaw(ctx, okKey, time.Minute, 4096, want)
	got, hit := QueryCacheReadRaw[map[string]SLAErrorBudgetCount](ctx, okKey)
	if !hit || got.Data["api.example.com"].Total != 1200 || got.Data[""].Success != 295 {
		t.Fatalf("expected streaming BestSpeed gzip roundtrip hit, hit=%v got=%+v", hit, got)
	}

	// 2. 超限载荷在写入缓冲超过 maxBytes 时立即中止，不写入 Valkey
	bigSlice := make([]string, 200)
	for i := range bigSlice {
		bigSlice[i] = fmt.Sprintf("item-%03d-%x", i, i*2654435761)
	}
	oversizeKey := store.RedisKeyQueryCache("sla", "budget30d_domains", "0", "too-big")
	QueryCacheWriteRaw(ctx, oversizeKey, time.Minute, 64, bigSlice)
	if mr.Exists(oversizeKey) {
		t.Fatalf("expected bounded streaming writer to abort oversized key %s", oversizeKey)
	}
}
