package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

func TestQueryCache_IncrTimeoutStillBlocksPeerVersion(t *testing.T) {
	writer, mr := setupQueryCacheTestRedis(t)
	peer := &HARuntime{Redis: store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 2*time.Second), PodName: "peer"}
	t.Cleanup(func() { _ = peer.Redis.Close() })
	const domain = "timeout-test"
	versionKey := store.RedisKeyQueryCacheVer(domain)
	if err := mr.Set(versionKey, "7"); err != nil {
		t.Fatal(err)
	}
	writer.Redis.Client().AddHook(queryCacheIncrTimeoutHook{key: versionKey})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	BumpQueryCacheDomainVersion(ctx, domain)
	SetHARuntime(peer)
	if version := QueryCacheDomainVersion(context.Background(), domain); version != "" {
		t.Fatalf("peer still accepts invalidated generation %q after INCR exhausted its context", version)
	}
}

func TestQueryCache_UnavailableVersionDoesNotShareStaleCompute(t *testing.T) {
	writer, _ := setupQueryCacheTestRedis(t)
	const domain = "stale-compute-test"
	hook := &faultInjectRedisHook{failCmdKeyPrefix: "incr " + store.RedisKeyQueryCacheVer(domain), failErr: errors.New("version writes unavailable")}
	hook.active.Store(true)
	writer.Redis.Client().AddHook(hook)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	BumpQueryCacheDomainVersion(ctx, domain)

	opts := QueryCacheOpts{Domain: domain, Name: "detail", TTL: time.Minute}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer func() { once.Do(func() { close(release) }); <-done }()
	go func() {
		defer close(done)
		_, _ = QueryCacheGetOrCompute(ctx, opts, func(qCtx context.Context) (string, error) {
			close(started)
			select {
			case <-release:
				return "old", nil
			case <-qCtx.Done():
				return "", qCtx.Err()
			}
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("old compute did not start")
	}
	BumpQueryCacheDomainVersion(ctx, domain)
	got, err := QueryCacheGetOrCompute(ctx, opts, func(context.Context) (string, error) { return "current", nil })
	if err != nil || got != "current" {
		t.Fatalf("query after invalidation returned %q, %v", got, err)
	}
}

type queryCacheIncrTimeoutHook struct{ key string }

func (h queryCacheIncrTimeoutHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h queryCacheIncrTimeoutHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h queryCacheIncrTimeoutHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "incr" && len(cmd.Args()) == 2 && cmd.Args()[1] == h.key {
			<-ctx.Done()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return next(ctx, cmd)
	}
}

func TestQueryCache_UnavailableVersionWaitHonorsCallerDeadline(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	const domain = "fallback-cap-test"
	if err := mr.Set(store.RedisKeyQueryCacheBlockedVersion(domain), "0"); err != nil {
		t.Fatal(err)
	}
	slot := queryCacheFallbackSlotForDomain(domain)
	if err := slot.Acquire(t.Context(), queryCacheFallbackConcurrency); err != nil {
		t.Fatal(err)
	}
	defer slot.Release(queryCacheFallbackConcurrency)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{Domain: domain}, func(context.Context) (string, error) {
		t.Error("fallback computed while all concurrency slots were occupied")
		return "unexpected", nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fallback wait = %v, want context deadline exceeded", err)
	}
}

func TestQueryCache_UnavailableVersionNestedCallDoesNotDeadlock(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	const domain = "nested-sla-test"
	if err := mr.Set(store.RedisKeyQueryCacheBlockedVersion(domain), "0"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	var entered atomic.Int32
	allEntered := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, queryCacheFallbackConcurrency)
	for i := range queryCacheFallbackConcurrency {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{Domain: domain, Name: "outer"}, func(qCtx context.Context) (string, error) {
				if entered.Add(1) == queryCacheFallbackConcurrency {
					close(allEntered)
				}
				select {
				case <-allEntered:
				case <-qCtx.Done():
					return "", qCtx.Err()
				}
				inner, err := QueryCacheGetOrCompute(qCtx, QueryCacheOpts{Domain: domain, Name: "inner"}, func(context.Context) (string, error) {
					return "ok", nil
				})
				if err != nil {
					return "", err
				}
				return inner, nil
			})
			if err != nil {
				errs <- err
			} else if got != "ok" {
				errs <- errors.New("unexpected nested result")
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("nested unavailable-version fallback failed: %v", err)
	}
}

func TestQueryCache_UnavailableVersionDomainIsolation(t *testing.T) {
	_, mr := setupQueryCacheTestRedis(t)
	const blockedDomain = "sla-starve-test"
	const otherDomain = "crd-isolated-test"
	if err := mr.Set(store.RedisKeyQueryCacheBlockedVersion(blockedDomain), "0"); err != nil {
		t.Fatal(err)
	}
	if err := mr.Set(store.RedisKeyQueryCacheBlockedVersion(otherDomain), "0"); err != nil {
		t.Fatal(err)
	}
	slot := queryCacheFallbackSlotForDomain(blockedDomain)
	if err := slot.Acquire(t.Context(), queryCacheFallbackConcurrency); err != nil {
		t.Fatal(err)
	}
	defer slot.Release(queryCacheFallbackConcurrency)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{Domain: otherDomain, Name: "catalog"}, func(context.Context) (string, error) {
		return "crd-ok", nil
	})
	if err != nil || got != "crd-ok" {
		t.Fatalf("unrelated domain starved by %s: got=%q err=%v", blockedDomain, got, err)
	}
}

func TestQueryCache_CoalescedBumpBlocksIntermediateVersionWhenFirstCallerExpires(t *testing.T) {
	writer, mr := setupQueryCacheTestRedis(t)
	peer := &HARuntime{Redis: store.NewRedisStoreFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 2*time.Second), PodName: "peer"}
	t.Cleanup(func() { _ = peer.Redis.Close() })
	const domain = "coalesced-bump-test"
	versionKey := store.RedisKeyQueryCacheVer(domain)
	if err := mr.Set(versionKey, "7"); err != nil {
		t.Fatal(err)
	}

	hook := &blockingFirstIncrHook{
		key:     versionKey,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	writer.Redis.Client().AddHook(hook)

	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		BumpQueryCacheDomainVersion(ctx1, domain)
	}()

	select {
	case <-hook.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first INCR did not start")
	}

	// Second mutation commits while first INCR is in-flight, then first caller expires before INCR completes.
	BumpQueryCacheDomainVersion(t.Context(), domain)
	cancel1()
	close(hook.release)

	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("first BumpQueryCacheDomainVersion did not return")
	}

	SetHARuntime(peer)
	if version := QueryCacheDomainVersion(t.Context(), domain); version != "" {
		t.Fatalf("peer accepted unblocked intermediate version %q after coalesced bump caller expired", version)
	}
}

type blockingFirstIncrHook struct {
	key     string
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (h *blockingFirstIncrHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *blockingFirstIncrHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *blockingFirstIncrHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "incr" && len(cmd.Args()) == 2 && cmd.Args()[1] == h.key {
			triggered := false
			h.once.Do(func() {
				triggered = true
				close(h.started)
				<-h.release
			})
			if triggered {
				return next(context.Background(), cmd)
			}
		}
		return next(ctx, cmd)
	}
}
