package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// The MCP call can land on a different pod. Each field is bound to the signed
// turn and both policy versions. Neither the query nor a selector is stored in plain text.
func evidenceBinding(sc *AgentExecutionScope, field string) string {
	return store.HashToken(fmt.Sprintf("%q/%q/%q/%d/%d/%q", sc.SessionID, sc.TurnID, sc.UserID, sc.MemoryPolicyRevision, sc.MemoryPreferenceRevision, field))
}

func evidenceRuntime() (*HARuntime, bool) {
	rt := GetHARuntime()
	return rt, rt != nil && (rt.HAEnabled || rt.Redis != nil)
}

func (s *AgentService) beginTurnEvidence(ctx context.Context, sc *AgentExecutionScope, msg string) (func(), error) {
	if !safeMemoryMessage(msg) || !(memoryIntent.MatchString(msg) || memoryExplicit.MatchString(msg) || memoryForget.MatchString(msg)) {
		msg = "" // A runtime observation may still be useful. Do not retain the query.
	}
	rt, shared := evidenceRuntime()
	if !shared {
		key := extractionKey{sc.SessionID, sc.TurnID}
		s.memoryEvidence.Store(key, &turnEvidence{userID: sc.UserID, message: msg})
		return func() { s.memoryEvidence.Delete(key) }, nil
	}
	if rt.Redis == nil || rt.Cipher == nil {
		return nil, store.ErrConflict
	}
	raw, err := rt.Cipher.Encrypt(evidenceBinding(sc, "message") + msg)
	if err != nil {
		return nil, err
	}
	key := store.RedisKeyAgentTurnMemoryEvidence(sc.SessionID, sc.TurnID)
	client := rt.Redis.Client()
	q, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	// A single atomic operation sets the lifetime even if the owner is stopped mid-turn.
	const initEvidence = `if redis.call('EXISTS',KEYS[1])==1 then return 0 end
redis.call('HSET',KEYS[1],'message',ARGV[1])
redis.call('EXPIRE',KEYS[1],ARGV[2])
return 1`
	ok, err := client.Eval(q, initEvidence, []string{key}, raw, defaultAgentScopeTokenTTLSeconds).Int()
	if err != nil || ok != 1 {
		return nil, store.ErrConflict
	}
	return func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		_ = client.Del(cleanup, key).Err() // TTL bounds retention on transient failure.
	}, nil
}

func (s *AgentService) evidenceFor(ctx context.Context, sc *AgentExecutionScope, toolID string) *turnEvidence {
	if sc == nil || sc.UserID == "" || sc.SessionID == "" || sc.TurnID == "" || sc.MemoryWriteBlocked || sc.MemoryDisabled || sc.PersonalMemoryDisabled {
		return nil
	}
	rt, shared := evidenceRuntime()
	if !shared {
		return s.localEvidence(sc)
	}
	if rt.Redis == nil || rt.Cipher == nil {
		return nil
	}
	key := store.RedisKeyAgentTurnMemoryEvidence(sc.SessionID, sc.TurnID)
	fields := []string{"message"}
	if toolID != "" {
		fields = append(fields, "tool:"+store.HashToken(toolID))
	}
	q, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	values, err := rt.Redis.Client().HMGet(q, key, fields...).Result()
	if err != nil || len(values) != len(fields) {
		return nil
	}
	t := &turnEvidence{userID: sc.UserID}
	for i, field := range fields {
		raw, ok := values[i].(string)
		if !ok {
			return nil
		}
		plain, err := rt.Cipher.Decrypt(raw)
		body, bound := strings.CutPrefix(plain, evidenceBinding(sc, field))
		if err != nil || !bound {
			return nil
		}
		if i == 0 {
			t.message = body
			continue
		}
		var o memoryObservation
		if json.Unmarshal([]byte(body), &o) != nil {
			return nil
		}
		t.observations.Store(toolID, o)
	}
	return t
}

func (t *turnEvidence) saveObservation(ctx context.Context, sc *AgentExecutionScope, toolID string, o memoryObservation) {
	rt, shared := evidenceRuntime()
	if !shared {
		t.observations.LoadOrStore(toolID, o)
		return
	}
	if rt.Redis == nil || rt.Cipher == nil {
		return
	}
	field := "tool:" + store.HashToken(toolID)
	body, err := json.Marshal(o)
	if err != nil {
		return
	}
	raw, err := rt.Cipher.Encrypt(evidenceBinding(sc, field) + string(body))
	if err != nil {
		return
	}
	q, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	key := store.RedisKeyAgentTurnMemoryEvidence(sc.SessionID, sc.TurnID)
	// Late results must neither recreate an ended turn nor replace earlier proof.
	const addObservation = `if redis.call('HEXISTS',KEYS[1],'message')==0 then return 0 end
return redis.call('HSETNX',KEYS[1],ARGV[1],ARGV[2])`
	_ = rt.Redis.Client().Eval(q, addObservation, []string{key}, field, raw).Err()
}
