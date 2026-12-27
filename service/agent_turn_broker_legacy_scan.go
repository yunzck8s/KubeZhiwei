package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

const (
	legacyTurnScanWindow         = 15 * time.Minute
	legacyTurnScanInterval       = 3 * time.Second
	legacyTurnContinueInterval   = 200 * time.Millisecond
	legacyTurnSteadyScanInterval = 15 * time.Second
	legacyTurnStepTimeout        = 1500 * time.Millisecond
	legacyTurnLeaseTTL           = 10 * time.Second
	legacyTurnBatchSize          = 200
)

var (
	errLegacyTurnScanLeaseLost = errors.New("legacy turn scan lease lost")
	// Both keys share the {turns} slot. Check ownership at the write itself, since
	// the metadata read may outlast the lease or overlap a failover.
	legacyTurnIndexAddScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return -1
end
return redis.call("SADD", KEYS[2], unpack(ARGV, 2))
`)
)

func (b *agentTurnBroker) startLegacyTurnBackfill() {
	b.wg.Add(1)
	go b.runLegacyTurnBackfillLoop()
}

func (b *agentTurnBroker) legacyScanInterval(now time.Time) time.Duration {
	if (!b.legacyBootAt.IsZero() && now.Sub(b.legacyBootAt) <= legacyTurnScanWindow) || now.Before(b.legacyCompatUntil) {
		return legacyTurnScanInterval
	}
	return legacyTurnSteadyScanInterval
}

func (b *agentTurnBroker) nextLegacyScanDelay() time.Duration {
	b.legacyMu.Lock()
	defer b.legacyMu.Unlock()
	if b.legacyLeaseOwner != "" {
		return legacyTurnContinueInterval
	}
	return b.legacyScanInterval(time.Now())
}

func (b *agentTurnBroker) runLegacyTurnBackfillLoop() {
	defer b.wg.Done()
	defer b.releaseLegacyScanLease()
	loopCtx, loopCancel := context.WithCancel(context.Background())
	defer loopCancel()
	go func() {
		select {
		case <-b.closeCh:
			loopCancel()
		case <-loopCtx.Done():
		}
	}()
	for {
		_, _, err := b.stepLegacyTurnBackfill(loopCtx)
		if loopCtx.Err() != nil {
			return
		}
		delay := b.nextLegacyScanDelay()
		if err != nil {
			delay = max(delay, legacyTurnScanInterval)
		}
		timer := time.NewTimer(delay)
		select {
		case <-b.closeCh:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (b *agentTurnBroker) stepLegacyTurnBackfill(ctx context.Context) (int, bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || rt.Redis.Client() == nil {
		return 0, false, nil
	}

	b.legacyMu.Lock()
	defer b.legacyMu.Unlock()

	if b.legacyLeaseRedis != rt.Redis {
		b.clearLegacyScanPass()
	}
	if b.legacyLeaseOwner == "" {
		owner, err := GenerateOpaqueToken(16)
		if err != nil {
			return 0, false, err
		}
		leaseCtx, cancel := context.WithTimeout(ctx, legacyTurnStepTimeout)
		locked, err := rt.Redis.AcquireLock(leaseCtx, store.RedisKeyAgentLegacyTurnScanLock(), owner, legacyTurnLeaseTTL)
		cancel()
		if err != nil || !locked {
			return 0, false, err
		}
		b.legacyLeaseOwner, b.legacyLeaseRedis = owner, rt.Redis
	} else if err := b.renewLegacyScanLease(ctx, legacyTurnLeaseTTL); err != nil {
		return 0, false, err
	}

	var scanErr error
	if len(b.legacyBatchKeys) == 0 && !b.legacyBatchPassDone {
		scanCtx, cancel := context.WithTimeout(ctx, legacyTurnStepTimeout)
		b.legacyBatchKeys, b.legacyBatchPassDone, scanErr = rt.Redis.ScanKeysStep(
			scanCtx, store.RedisPatternAgentTurnMeta, b.legacyScanCount, b.legacyScanMaxSteps, &b.legacyScanState,
		)
		cancel()
		// Use a fresh budget even when SCAN returns partial progress on timeout.
		if err := b.renewLegacyScanLease(ctx, legacyTurnLeaseTTL); err != nil {
			return 0, false, errors.Join(scanErr, err)
		}
	}

	var added int
	if limit := min(len(b.legacyBatchKeys), legacyTurnBatchSize); limit > 0 {
		backfillCtx, cancel := context.WithTimeout(ctx, legacyTurnStepTimeout)
		var err error
		added, err = backfillLegacyRunningTurns(backfillCtx, rt.Redis, b.legacyLeaseOwner, b.legacyBatchKeys[:limit])
		cancel()
		if err != nil {
			if errors.Is(err, errLegacyTurnScanLeaseLost) {
				b.clearLegacyScanPass()
				return 0, false, errors.Join(scanErr, err)
			}
			// A timed-out batch remains pending until we can confirm or disprove ownership.
			return 0, false, errors.Join(scanErr, err, b.renewLegacyScanLease(ctx, legacyTurnLeaseTTL))
		}
		b.legacyBatchKeys = b.legacyBatchKeys[limit:]
		if added > 0 {
			b.legacyCompatUntil = time.Now().Add(legacyTurnScanWindow)
		}
	}
	if len(b.legacyBatchKeys) > 0 || !b.legacyBatchPassDone {
		return added, false, scanErr
	}

	// Keep a shared cooldown after a complete pass, including quiet passes
	// during a rollout when an old writer may still be idle.
	if err := b.renewLegacyScanLease(ctx, b.legacyScanInterval(time.Now())); err != nil {
		return added, false, err
	}
	b.clearLegacyScanPass()
	return added, true, nil
}

func (b *agentTurnBroker) renewLegacyScanLease(ctx context.Context, ttl time.Duration) error {
	leaseCtx, cancel := context.WithTimeout(ctx, legacyTurnStepTimeout)
	defer cancel()
	owned, err := b.legacyLeaseRedis.RenewLock(leaseCtx, store.RedisKeyAgentLegacyTurnScanLock(), b.legacyLeaseOwner, ttl)
	if err != nil {
		return err
	}
	if !owned {
		b.clearLegacyScanPass()
		return errLegacyTurnScanLeaseLost
	}
	return nil
}

func (b *agentTurnBroker) releaseLegacyScanLease() {
	b.legacyMu.Lock()
	defer b.legacyMu.Unlock()
	if b.legacyLeaseOwner == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), legacyTurnStepTimeout)
	defer cancel()
	_, _ = b.legacyLeaseRedis.ReleaseLock(ctx, store.RedisKeyAgentLegacyTurnScanLock(), b.legacyLeaseOwner)
	b.clearLegacyScanPass()
}

// clearLegacyScanPass drops only local state. The caller holds legacyMu.
func (b *agentTurnBroker) clearLegacyScanPass() {
	b.legacyLeaseOwner, b.legacyLeaseRedis = "", nil
	b.legacyScanState = store.RedisScanState{}
	b.legacyBatchKeys = nil
	b.legacyBatchPassDone = false
}

func backfillLegacyRunningTurns(ctx context.Context, rs *store.RedisStore, owner string, keys []string) (int, error) {
	values, err := rs.MGetClusterSafe(ctx, keys)
	if err != nil {
		return 0, err
	}
	args := make([]any, 1, len(values)+1)
	args[0] = owner
	for _, value := range values {
		var meta redisTurnMeta
		if json.Unmarshal([]byte(value), &meta) == nil && !meta.Done && meta.SessionID != "" {
			args = append(args, meta.SessionID)
		}
	}
	if err := ctx.Err(); err != nil || len(args) == 1 {
		return 0, err
	}
	added, err := legacyTurnIndexAddScript.Run(ctx, rs.Client(), []string{
		store.RedisKeyAgentLegacyTurnScanLock(), store.RedisKeyAgentRunningTurns(),
	}, args...).Int()
	if added == -1 && err == nil {
		return 0, errLegacyTurnScanLeaseLost
	}
	return added, err
}
