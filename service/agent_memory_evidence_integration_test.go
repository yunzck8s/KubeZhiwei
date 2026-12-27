package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestIntegrationMemoryV4CrossReplicaEvidence(t *testing.T) {
	dsn, addrs := requireLiveHAEnv(t)
	cfg := buildIntegrationHAConfig(t, dsn, addrs, "")
	ctx := t.Context()
	pg, err := store.OpenPostgres(ctx, cfg.Postgres)
	mustNoErr(t, err, "open test database")
	defer pg.Close()
	_, err = store.RunMigrations(ctx, pg.DB())
	mustNoErr(t, err, "migrations")
	cache, err := store.NewRedisStore(ctx, cfg.Redis)
	mustNoErr(t, err, "open test cache")
	defer cache.Close()
	cipher, err := store.NewSecretCipher(cfg.Security.SecretKey)
	mustNoErr(t, err, "test cipher")
	haMu.Lock()
	saved := HA
	HA = &HARuntime{HAEnabled: true, Postgres: pg, Redis: cache, Cipher: cipher}
	haMu.Unlock()
	defer func() { haMu.Lock(); HA = saved; haMu.Unlock() }()
	tag := fmt.Sprintf("evidence-%d", time.Now().UnixNano())
	uid, sid := tag, tag
	_, err = pg.DB().ExecContext(ctx, `INSERT INTO agent_sessions(id,owner_user_id,created_at,updated_at) VALUES($1,$2,NOW(),NOW())`, sid, uid)
	mustNoErr(t, err, "session")
	defer func() {
		for _, table := range []string{"agent_personal_memory_revisions", "agent_memory_operations", "agent_personal_memories", "user_ai_preferences", "agent_sessions"} {
			field := "user_id"
			if table == "agent_sessions" {
				field = "owner_user_id"
			}
			_, err := pg.DB().ExecContext(ctx, "DELETE FROM "+table+" WHERE "+field+"=$1", uid)
			if err != nil {
				t.Error(err)
			}
		}
	}()
	replica := func() *AgentService {
		s := &AgentService{}
		s.MemoryV2 = NewAgentMemoryV2Service(s, store.NewPostgresAgentMemoryRepo(pg), "")
		s.MemoryInbox = NewAgentMemoryInboxService(store.NewPostgresAgentMemoryInboxRepo(pg), s.MemoryV2)
		s.MemoryRecalls = NewAgentTurnMemoryRecallService(nil)
		return s
	}
	a, b := replica(), replica()
	on := true
	pref, err := a.MemoryInbox.PatchUserMemoryPreferences(ctx, uid, store.PersonalMemoryPreferencesPatch{AutoMemoryEnabled: &on, ExpectedRevision: 1})
	mustNoErr(t, err, "consent")
	sc := &AgentExecutionScope{SessionID: sid, TurnID: "turn", UserID: uid, AutoMemoryEnabled: true, MemoryPolicyRevision: 1, MemoryPreferenceRevision: pref.Revision, AllowedClusters: []string{"blue"}, AllowedNamespaces: []string{"orders"}, MemoryNamespace: "orders", TargetCluster: "blue"}
	dec := &mcpAuthzDecision{Scope: sc, UserID: uid, EffCluster: "blue"}
	const fact = "默认使用中文"
	closeTurn, err := a.beginTurnEvidence(ctx, sc, "请记住"+fact)
	mustNoErr(t, err, "start owner turn")
	defer closeTurn()
	key := store.RedisKeyAgentTurnMemoryEvidence(sid, sc.TurnID)
	ttl, err := cache.Client().TTL(ctx, key).Result()
	if err != nil || ttl <= 0 || ttl > time.Hour {
		t.Fatalf("ttl %v: %v", ttl, err)
	}
	v := b.evidenceFor(ctx, sc, "")
	if v == nil || v.message != "请记住"+fact {
		t.Fatal("second replica missing evidence")
	}
	for _, mutate := range []func(*AgentExecutionScope){func(s *AgentExecutionScope) { s.UserID += "x" }, func(s *AgentExecutionScope) { s.MemoryPolicyRevision++ }, func(s *AgentExecutionScope) { s.MemoryPreferenceRevision++ }, func(s *AgentExecutionScope) { s.TurnID += "x" }} {
		other := *sc
		mutate(&other)
		if b.evidenceFor(ctx, &other, "") != nil {
			t.Fatal("mismatched evidence accepted")
		}
	}
	in := agentPersonalMemoryWriteInput{Kind: "instruction", Title: "语言", Action: "create", Content: fact, EvidenceQuote: fact, EntityKey: "preference/language"}
	result, _, err := b.applyToolMemory(WithMCPToolUseID(ctx, "write"), dec, in)
	if err != nil || result == nil || result.IsError {
		t.Fatalf("MCP write at replica B: %+v %v", result, err)
	}
	rows, err := a.MemoryV2.ListPersonalMemoriesV4(ctx, uid, "", "active")
	if err != nil || len(rows) != 1 || rows[0].Content != fact || rows[0].LastVerifiedAt != "" {
		t.Fatalf("actor save not visible to A: %v", err)
	}
	b.captureMemoryObservation(WithMCPToolUseID(ctx, "read"), dec, "service", "orders", "order-api", map[string]any{"uid": "uid-1", "selector": map[string]string{"app": "current"}})
	captured := a.evidenceFor(ctx, sc, "read")
	if captured == nil {
		t.Fatal("no observation on A")
	}
	if o, ok := captured.observations.Load("read"); !ok || o.(memoryObservation).Value != `{"app":"current"}` {
		t.Fatal("observation mismatch")
	}
	values, err := cache.Client().HVals(ctx, key).Result()
	if err != nil || len(values) != 2 {
		t.Fatal("expected two encrypted fields")
	}
	for _, val := range values {
		if !strings.HasPrefix(val, store.EncPrefixV2) || strings.Contains(val, fact) || strings.Contains(val, "current") {
			t.Fatal("evidence not encrypted")
		}
	}
	closeTurn()
	captured.saveObservation(ctx, sc, "late", memoryObservation{Key: "late"})
	if b.evidenceFor(ctx, sc, "") != nil || cache.Client().Exists(ctx, key).Val() != 0 {
		t.Fatal("ended evidence survived or was recreated")
	}
}
