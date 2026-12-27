package service

import (
	"context"
	"sync"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

// Change the consumer group at a Redis command boundary, as can happen during failover.
func TestAuditAsyncIngester_PruneUsesCurrentConsumerGroup(t *testing.T) {
	for _, recreate := range []bool{false, true} {
		name := "group_missing"
		if recreate {
			name = "delivery_position_rewound"
		}
		t.Run(name, func(t *testing.T) {
			mr, rs, _ := setupAuditIngesterRedisEnv(t)
			ctx := context.Background()
			client := rs.Client()
			stream, group := store.RedisKeyAuditIngestStream, store.RedisAuditIngestGroup
			if err := ensureAuditStreamGroup(ctx, client); err != nil {
				t.Fatal(err)
			}
			id, err := client.XAdd(ctx, &redis.XAddArgs{Stream: stream, Values: map[string]any{"type": "platform"}}).Result()
			if err != nil {
				t.Fatal(err)
			}
			if err := client.XReadGroup(ctx, &redis.XReadGroupArgs{
				Group: group, Consumer: "previous-primary", Streams: []string{stream, ">"}, Count: 1, Block: -1,
			}).Err(); err != nil {
				t.Fatal(err)
			}
			pruningClient := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			defer pruningClient.Close()
			hook := &auditGroupChangeHook{change: func(ctx context.Context) error {
				if err := client.XGroupDestroy(ctx, stream, group).Err(); err != nil {
					return err
				}
				if recreate {
					return client.XGroupCreate(ctx, stream, group, "0").Err()
				}
				return nil
			}}
			pruningClient.AddHook(hook)
			deleted, err := pruneAckedAuditStreamHistory(ctx, pruningClient)
			if err != nil {
				t.Fatal(err)
			}
			remaining, err := client.XRange(ctx, stream, id, id).Result()
			if err != nil || !hook.called || deleted != 0 || len(remaining) != 1 {
				t.Fatalf("must preserve unconfirmed event %s across group change: changed=%v deleted=%d remaining=%d err=%v", id, hook.called, deleted, len(remaining), err)
			}
		})
	}
}

type auditGroupChangeHook struct {
	change func(context.Context) error
	once   sync.Once
	called bool
}

func (h *auditGroupChangeHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *auditGroupChangeHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *auditGroupChangeHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		switch cmd.Name() {
		case "xpending", "evalsha", "eval":
			var err error
			h.once.Do(func() { h.called = true; err = h.change(ctx) })
			if err != nil {
				return err
			}
		}
		return next(ctx, cmd)
	}
}
