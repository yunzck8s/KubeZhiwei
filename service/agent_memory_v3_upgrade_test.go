package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func setupMemoryV3TestAgent(t *testing.T, mockLLMURL string) (*AgentService, *AgentMemoryV2Service, *AgentMemoryHybridService, *AgentMemoryInboxService, *AgentTurnMemoryRecallService) {
	t.Helper()
	savedAgent := Agent
	savedTurns := Turns
	t.Cleanup(func() {
		if Agent != nil && Agent != savedAgent {
			Agent.Close()
		}
		if Turns != nil && Turns != savedTurns {
			Turns.Close()
		}
		Agent = savedAgent
		Turns = savedTurns
	})

	dir := t.TempDir()
	InitAgentService(&config.AgentConfig{
		Enabled:       true,
		SessionsFile:  filepath.Join(dir, "sessions.json"),
		ProvidersFile: filepath.Join(dir, "providers.json"),
		SidecarURL:    "http://127.0.0.1:19192",
	})
	if mockLLMURL != "" {
		_, err := Agent.Providers.Create(AgentProvider{
			ID:         "prov-mock-platform",
			Name:       "Mock Platform",
			Template:   "custom",
			OwnerScope: AgentProviderOwnerScopePlatform,
			AuthStyle:  AgentAuthAPIKey,
			BaseURL:    mockLLMURL,
			APIKey:     "sk-mock-test-key",
			Enabled:    true,
			Models: []AgentModel{
				{ID: "mock-model-1", Label: "Mock 1", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow}},
			},
		})
		if err != nil {
			t.Fatalf("create mock platform provider: %v", err)
		}
	}
	return Agent, Agent.MemoryV2, Agent.MemoryHybrid, Agent.MemoryInbox, Agent.MemoryRecalls
}

func TestMemoryV3PostTurnExtractionRoutingTombstoneAndUserEventsIsolation(t *testing.T) {
	var llmCalls atomic.Int32
	mockResp := `{
		"items": [
			{
				"action": "create",
				"kind": "instruction",
				"title": "回答风格偏好",
				"content": "默认使用中文并先给结论",
				"tags":["style"], "entity_key":"preference/style","evidence_quote":"默认使用中文并先给结论",
				"confidence": 0.90,
				"reason": "用户明确要求"
			},
			{
				"action": "create",
				"kind": "note",
				"title": "常用排查命名空间",
				"content": "订单服务部署在 prod-order 命名空间",
				"tags": ["prod-order"],
				"confidence": 0.70,
				"reason": "稳定环境事实"
			},
			{
				"action": "create",
				"kind": "note",
				"title": "低置信度噪音",
				"content": "可能只是临时 pod 重启",
				"confidence": 0.40,
				"reason": "低置信"
			}
		]
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]string{
				{"type": "text", "text": mockResp},
			},
		})
	}))
	defer srv.Close()

	svc, memV2, _, inbox, recalls := setupMemoryV3TestAgent(t, srv.URL)
	ctx := context.Background()

	// Subscribe Alice, Bob, and SuperAdmin to UserEvents
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice", Status: store.UserStatusActive}}
	bob := &store.Principal{User: store.UserSummary{ID: "u-bob", Status: store.UserStatusActive}}
	super := &store.Principal{User: store.UserSummary{ID: "u-super", Status: store.UserStatusActive}, IsSuperAdmin: true}
	_, chAlice, cancelAlice := svc.UserEvents.Subscribe(alice)
	defer cancelAlice()
	_, chBob, cancelBob := svc.UserEvents.Subscribe(bob)
	defer cancelBob()
	_, chSuper, cancelSuper := svc.UserEvents.Subscribe(super)
	defer cancelSuper()

	// Case 1: memory_auto_write=true -> high confidence goes to memory, unverified and low confidence dropped
	on := true
	if _, err := inbox.PatchUserMemoryPreferences(ctx, "u-alice", store.PersonalMemoryPreferencesPatch{AutoMemoryEnabled: &on, ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	sess := svc.Sessions.CreateWithOwner("u-alice", "偏好设置", "", svc.Providers.List()[0].ID, "Mock", "mock-model-1", "low")
	extractV4ForTest(svc, sess, "u-alice", "turn-1", "以后请默认使用中文并先给结论，订单服务在 prod-order", "好的，已了解。")
	// Duplicate call for same turnID must be ignored
	extractV4ForTest(svc, sess, "u-alice", "turn-1", "以后请默认使用中文并先给结论，订单服务在 prod-order", "好的，已了解。")
	if llmCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 LLM call due to per-turn dedup, got %d", llmCalls.Load())
	}

	pms, _ := memV2.ListPersonalMemories(ctx, "u-alice", "")
	if len(pms) != 1 {
		t.Fatalf("expected 1 auto-written personal memory, got %+v", pms)
	}
	if pms[0].SourceKind != store.MemorySourceKindAutoExtract || pms[0].Confidence < 0.89 {
		t.Fatalf("unexpected source_kind/confidence: %+v", pms[0])
	}
	if strings.Contains(pms[0].Content, "secret_tok_xyz123456") {
		t.Fatalf("secret must be sanitized before saving: %q", pms[0].Content)
	}

	inboxItems, _ := inbox.ListItems(ctx, "u-alice", store.MemoryInboxStatusPending, 20)
	if len(inboxItems) != 0 {
		t.Fatalf("expected zero mid-confidence inbox proposals, got %+v", inboxItems)
	}

	// Verify UserEvents strict self-only delivery (NEVER super-admin broadcast!)
	gotAliceEvents := 0
	timeout := time.After(200 * time.Millisecond)
drainAlice:
	for {
		select {
		case ev := <-chAlice:
			if ev.Type == "memory_saved" && ev.MemorySaved != nil && ev.MemorySaved.TurnID == "turn-1" {
				gotAliceEvents++
			}
		case <-timeout:
			break drainAlice
		}
	}
	if gotAliceEvents != 1 {
		t.Fatalf("expected 1 memory_saved events for Alice, got %d", gotAliceEvents)
	}
	select {
	case ev := <-chBob:
		t.Fatalf("Bob must NEVER receive Alice's memory_saved event: %+v", ev)
	default:
	}
	select {
	case ev := <-chSuper:
		t.Fatalf("SuperAdmin must NEVER receive Alice's memory_saved event: %+v", ev)
	default:
	}

	// Verify turn_memory_recalls persisted saved items
	turnRecalls, err := recalls.ListSessionTurnRecalls(ctx, sess.ID)
	if err != nil || turnRecalls["turn-1"] == nil || len(turnRecalls["turn-1"].Saved) != 1 {
		t.Fatalf("expected 1 saved item hydrated for turn-1, got %+v err=%v", turnRecalls["turn-1"], err)
	}

	// Case 2: Deleting personal memory creates tombstone; next turn MUST suppress re-extraction!
	if _, err := memV2.MutatePersonalMemory(ctx, "u-alice", store.PersonalMemoryMutation{Record: pms[0], ActorKind: "user", Action: "delete", ExpectedRevision: pms[0].Revision}); err != nil {
		t.Fatal(err)
	}
	extractV4ForTest(svc, sess, "u-alice", "turn-2", "请再次记住以后默认使用中文并先给结论", "好的。")
	pmsAfter, _ := memV2.ListPersonalMemories(ctx, "u-alice", "")
	if len(pmsAfter) != 0 {
		t.Fatalf("tombstoned memory must NOT be re-extracted, got %+v", pmsAfter)
	}

	// Case 3: post_turn_extract_enabled=false skips LLM call completely
	callsBefore := llmCalls.Load()
	if err := inbox.SetUserMemoryPreferences(ctx, "u-alice", store.PersonalMemoryPreferences{
		DreamEnabled:           false,
		MemoryAutoWrite:        false,
		PostTurnExtractEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	extractV4ForTest(svc, sess, "u-alice", "turn-3", "请记住我喜欢简短的中文回答", "好的。")
	if llmCalls.Load() != callsBefore {
		t.Fatalf("expected no LLM call when post_turn_extract_enabled=false, got %d -> %d", callsBefore, llmCalls.Load())
	}
}

func TestMemoryV3RecallGuardrailMemoryDisabledAndLiveToolEvents(t *testing.T) {
	svc, memV2, _, _, recalls := setupMemoryV3TestAgent(t, "")
	ctx := context.Background()

	if err := memV2.WritePlatformPolicy("严禁在生产直接删除 PVC"); err != nil {
		t.Fatal(err)
	}
	if _, err := memV2.WritePersonalMemory(ctx, "u-alice", store.AgentPersonalMemoryRecord{
		Kind: store.PersonalMemoryKindInstruction, Title: "输出格式", Content: "使用表格展示 Pod 状态", Tags: []string{"ui"},
	}); err != nil {
		t.Fatal(err)
	}
	draft, err := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "order-api OOMKilled", Category: "kubernetes",
		Applicability: "容器内存不足", VerificationSteps: "检查重启次数",
		Symptoms: "order-api Pod OOMKilled", RootCause: "heap too small", Resolution: "raise limit",
		ClusterScope: "TST-1", Tags: []string{"oomkilled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memV2.PublishExperience(ctx, *draft); err != nil {
		t.Fatal(err)
	}

	// 1. Normal recall emits memory_recalled + guardrail header + hydrates turn_memory_recalls
	var emittedEvents []string
	var recalledPayload map[string]any
	prompt := svc.buildTurnMemoryPromptAndEmitRecalls(ctx, "u-alice", "TST-1", "排查 order-api OOMKilled", "s-10", "t-10", false, func(ev string, data json.RawMessage) {
		emittedEvents = append(emittedEvents, ev)
		if ev == "memory_recalled" {
			_ = json.Unmarshal(data, &recalledPayload)
		}
	})
	if !strings.Contains(prompt, "优先级：用户本轮最新指令 > 本会话上下文 > Layer 3 个人记忆 > Layer 2 全局排障经验") ||
		!strings.Contains(prompt, "Layer 2 全局排障经验仅作待核验线索，须对照实时状态验证") {
		t.Fatalf("missing 2-line guardrail header in prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "严禁在生产直接删除 PVC") || !strings.Contains(prompt, "输出格式") || !strings.Contains(prompt, "order-api OOMKilled") {
		t.Fatalf("expected all 3 layers in prompt:\n%s", prompt)
	}
	if len(emittedEvents) != 1 || emittedEvents[0] != "memory_recalled" {
		t.Fatalf("expected memory_recalled emission, got %v", emittedEvents)
	}
	hydrated, _ := recalls.ListSessionTurnRecalls(ctx, "s-10")
	if hydrated["t-10"] == nil || len(hydrated["t-10"].Recalls) != 2 {
		t.Fatalf("expected 2 recalled items hydrated for t-10, got %+v", hydrated["t-10"])
	}

	// 2. memory_disabled=true keeps Layer 1 ONLY, strips Layer 2 & 3, emits NOTHING
	emittedEvents = nil
	disabledPrompt := svc.buildTurnMemoryPromptAndEmitRecalls(ctx, "u-alice", "TST-1", "排查 order-api OOMKilled", "s-10", "t-11", true, func(ev string, _ json.RawMessage) {
		emittedEvents = append(emittedEvents, ev)
	})
	if !strings.Contains(disabledPrompt, "严禁在生产直接删除 PVC") {
		t.Fatalf("memory_disabled MUST keep Layer 1 CLAUDE.md:\n%s", disabledPrompt)
	}
	if strings.Contains(disabledPrompt, "输出格式") || strings.Contains(disabledPrompt, "order-api OOMKilled") {
		t.Fatalf("memory_disabled MUST strip Layer 2 & 3:\n%s", disabledPrompt)
	}
	if len(emittedEvents) != 0 {
		t.Fatalf("memory_disabled MUST NOT emit memory_recalled, got %v", emittedEvents)
	}

	// Disabled turns remove every memory tool without mutating the source slice.
	origTools := []string{"mcp__kubea__personal_memory_list", "mcp__kubea__personal_memory_write", "mcp__kubea__personal_memory_delete", "mcp__kubea__list_pods"}
	req := &AgentChatRequest{
		MemoryDisabled: true,
		ExecutionScope: &AgentExecutionScope{AllowedMCPTools: origTools},
	}
	(&turnMemoryPolicy{session: store.MemorySessionPolicy{Disabled: true}}).apply(req.ExecutionScope)
	if len(origTools) != 4 {
		t.Fatalf("caller slice must not be mutated: %v", origTools)
	}
	for _, tool := range req.ExecutionScope.AllowedMCPTools {
		if strings.Contains(tool, "personal_memory_write") || strings.Contains(tool, "personal_memory_delete") {
			t.Fatalf("memory_disabled must strip write/delete tools, got %v", req.ExecutionScope.AllowedMCPTools)
		}
	}
	if len(req.ExecutionScope.AllowedMCPTools) != 1 || req.ExecutionScope.AllowedMCPTools[0] != "mcp__kubea__list_pods" {
		t.Fatalf("expected one non-memory tool, got %v", req.ExecutionScope.AllowedMCPTools)
	}

	// 4. Live toolPersonalMemoryWrite sets source_kind=agent_tool, confidence=1.0, emits UserEvents + Turn SSE memory_saved
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice", Status: store.UserStatusActive}}
	_, chAlice, cancelAlice := svc.UserEvents.Subscribe(alice)
	defer cancelAlice()
	toolSess := svc.Sessions.CreateWithOwner("u-alice", "保存", "", "", "", "", "")
	svc.memoryEvidence.Store(extractionKey{toolSess.ID, "t-12"}, &turnEvidence{userID: "u-alice", message: "记住集群默认时区 Asia/Shanghai"})
	turnCtx := withAgentExecutionScope(WithMCPToolUseID(ctx, "test-tool"), &AgentExecutionScope{MemoryPolicyRevision: 1, MemoryPreferenceRevision: 1,
		UserID:          "u-alice",
		Actor:           "alice",
		AuthMode:        AgentAuthModeInteractive,
		SessionID:       toolSess.ID,
		TurnID:          "t-12",
		AllowedMCPTools: []string{mcpToolPrefix + "personal_memory_write", mcpToolPrefix + "propose_troubleshooting_experience"},
	})
	_, _, err = svc.toolPersonalMemoryWrite(turnCtx, nil, agentPersonalMemoryWriteInput{
		Kind: store.PersonalMemoryKindNote, Title: "工具保存", EvidenceQuote: "集群默认时区 Asia/Shanghai", Content: "集群默认时区 Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("toolPersonalMemoryWrite failed: %v", err)
	}
	pms, _ := memV2.ListPersonalMemories(ctx, "u-alice", "")
	var found bool
	for _, pm := range pms {
		if pm.Title == "工具保存" {
			found = true
			if pm.SourceKind != store.MemorySourceKindManual || !pm.UserEdited || pm.Confidence != 1.0 {
				t.Fatalf("unexpected agent_tool metadata: %+v", pm)
			}
		}
	}
	if !found {
		t.Fatalf("expected tool-written memory to exist: %+v", pms)
	}
	select {
	case ev := <-chAlice:
		if ev.Type != "memory_saved" || ev.MemorySaved == nil || ev.MemorySaved.Items[0].Destination != "memory" {
			t.Fatalf("unexpected memory_saved event: %+v", ev)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected live UserEvents memory_saved for toolPersonalMemoryWrite")
	}

	// 5. toolProposeTroubleshootingExperience sets source_kind=agent_propose
	_, _, err = svc.toolProposeTroubleshootingExperience(turnCtx, nil, agentProposeExperienceInput{
		Title: "CoreDNS 超时", Category: "network", Symptoms: "dns timeout", RootCause: "conntrack", Resolution: "tune sysctl",
	})
	if err != nil {
		t.Fatalf("toolProposeTroubleshootingExperience failed: %v", err)
	}
	drafts, _ := memV2.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Status: store.ExperienceStatusDraft, Limit: 20})
	foundExp := false
	for _, e := range drafts {
		if e.Title == "CoreDNS 超时" {
			foundExp = true
			if e.SourceKind != store.MemorySourceKindAgentPropose {
				t.Fatalf("expected source_kind=agent_propose, got %q", e.SourceKind)
			}
		}
	}
	if !foundExp {
		t.Fatalf("expected proposed experience draft, got %+v", drafts)
	}
}

func TestMemoryV3ExperienceQuarantineTTLRenewalAndDreamDedup(t *testing.T) {
	_, memV2, hybrid, inbox, _ := setupMemoryV3TestAgent(t, "")
	ctx := context.Background()

	baseNow := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	memV2.nowFn = func() time.Time { return baseNow }
	hybrid.nowFn = func() time.Time { return baseNow }

	draft, err := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "nginx 502 bad gateway", Category: "network",
		Symptoms: "nginx upstream 502 timeout", RootCause: "keepalive mismatch", Resolution: "align keepalive_timeout",
		Applicability: "上游超时", VerificationSteps: "检查错误率",
		ClusterScope: "PROD-1", AuthorUserID: "u-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := memV2.PublishExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	if pub.VerifiedAt == "" || pub.ExpiresAt == "" {
		t.Fatalf("standalone PublishExperience must set verified_at and expires_at: %+v", pub)
	}
	origVerified, origExpires := pub.VerifiedAt, pub.ExpiresAt

	// Advance clock by 10 days; detail_read, explicit_reference, and irrelevant MUST NOT renew TTL
	plus10 := baseNow.Add(10 * 24 * time.Hour)
	hybrid.nowFn = func() time.Time { return plus10 }
	memV2.nowFn = func() time.Time { return plus10 }

	if _, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u-alice", TurnID: "t-1", EventType: store.MemoryRefEventDetailRead,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u-alice", TurnID: "t-1", EventType: store.MemoryRefEventExplicit,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u-alice", TurnID: "t-1", EventType: store.MemoryRefEventIrrelevant,
	}); err != nil {
		t.Fatal(err)
	}
	afterNonRenew, _ := memV2.GetExperience(ctx, pub.ID)
	if afterNonRenew.HitCount != 2 {
		t.Fatalf("irrelevant must not bump hit_count; expected 2 (detail_read+explicit), got %d", afterNonRenew.HitCount)
	}
	if afterNonRenew.VerifiedAt != origVerified || afterNonRenew.ExpiresAt != origExpires {
		t.Fatalf("non-verify events MUST NOT renew TTL: got verified=%s expires=%s (want %s / %s)",
			afterNonRenew.VerifiedAt, afterNonRenew.ExpiresAt, origVerified, origExpires)
	}

	// cite renews verified_at + 90d expires_at without bumping revision
	if _, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: pub.ID, Revision: pub.Revision, UserID: "u-alice", TurnID: "t-2", EventType: store.MemoryRefEventCite,
	}); err != nil {
		t.Fatal(err)
	}
	afterCite, _ := memV2.GetExperience(ctx, pub.ID)
	wantExpires := plus10.Add(90 * 24 * time.Hour).Format(time.RFC3339)
	if afterCite.ExpiresAt != wantExpires || afterCite.VerifiedAt != plus10.Format(time.RFC3339) || afterCite.Revision != pub.Revision {
		t.Fatalf("cite must renew TTL without bumping revision: got %+v (want expires=%s rev=%d)", afterCite, wantExpires, pub.Revision)
	}

	// Quarantine with wrong revision -> ErrConflict
	if _, err := memV2.QuarantineExperience(ctx, pub.ID, pub.Revision+99, "wrong rev"); err != store.ErrConflict {
		t.Fatalf("expected ErrConflict on stale revision, got %v", err)
	}
	// Quarantine with secret + >500 runes -> sanitized & truncated
	longReason := strings.Repeat("原因", 300) + " Authorization: Bearer sk-secret-abc123456"
	q, err := memV2.QuarantineExperience(ctx, pub.ID, pub.Revision, longReason)
	if err != nil {
		t.Fatalf("QuarantineExperience failed: %v", err)
	}
	if q.Status != store.ExperienceStatusQuarantined || len([]rune(q.QuarantineReason)) > 500 || strings.Contains(q.QuarantineReason, "sk-secret-abc123456") {
		t.Fatalf("unexpected quarantined record: %+v", q)
	}

	// Quarantined row hidden from recall (Status=published) AND still counted in Dream content-hash dedup
	recalled, _ := hybrid.SearchExperiencesHybrid(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, Keyword: "nginx 502", EnforceVisibility: true, ViewerUserID: "u-bob", Limit: 5,
	})
	if len(recalled) != 0 {
		t.Fatalf("quarantined experience must be excluded from recall, got %+v", recalled)
	}
	worker := NewAgentMemoryDreamWorker(nil, memV2, hybrid, inbox, nil)
	allowSystemDream(worker, "inv-q1")
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate {
		return []DreamSessionCandidate{{
			SessionID: "inv-q1", Kind: AgentSessionKindInvestigate,
			Title: "nginx 502 bad gateway", SummaryText: "nginx upstream 502 timeout",
		}}
	}
	// Seed matching quarantined experience with deterministic dream fields so hash matches exactly
	qDraft, _ := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "nginx 502 bad gateway", Category: "network",
		Symptoms: "nginx upstream 502 timeout", RootCause: "待人工复核确认根因（由 Dream Worker 自动归纳草稿）", Resolution: "待人工复核处置步骤后发布",
	})
	if _, err := memV2.QuarantineExperience(ctx, qDraft.ID, qDraft.Revision, "bad lead"); err != nil {
		t.Fatal(err)
	}
	run, err := worker.RunSystem(ctx)
	if err != nil || run.DedupedCount != 1 || run.ProposedCount != 0 {
		t.Fatalf("dream must dedup against quarantined row, got run=%+v err=%v", run, err)
	}

	// Force run bypasses dream_enabled=false while non-force skips
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate {
		return []DreamSessionCandidate{{
			SessionID: "pers-1", OwnerUserID: "u-alice",
			Title: "redis timeout排查", SummaryText: "redis 连接池超时需要检查 maxclients",
		}}
	}
	skipped, err := worker.RunPersonalWithOptions(ctx, "u-alice", "", false)
	if err != nil || skipped.Status != store.DreamStatusSkipped {
		t.Fatalf("expected skipped when dream_enabled=false and force=false, got %+v err=%v", skipped, err)
	}
	seedDueNote(t, memV2, "u-alice")
	forced, err := worker.RunPersonalWithOptions(ctx, "u-alice", "", true)
	if err != nil || forced.Status != store.DreamStatusSucceeded || forced.ProposedCount != 0 || forced.ArchivedCount != 1 || forced.ScannedSessions != 0 {
		t.Fatalf("expected one archived note without reading session history, got %+v err=%v", forced, err)
	}
}

func TestMemoryV3DreamLLMSystemNeverUsesPersonalBYOK(t *testing.T) {
	svc, memV2, hybrid, inbox, _ := setupMemoryV3TestAgent(t, "")
	// Personal BYOK providers reject loopback/private IPs; verify placeholder domain is excluded from system dream creds.
	if _, err := svc.Providers.Create(AgentProvider{
		ID:          "prov-personal-alice",
		Name:        "Alice BYOK",
		Template:    "custom",
		OwnerScope:  AgentProviderOwnerScopePersonal,
		OwnerUserID: "u-alice",
		AuthStyle:   AgentAuthAPIKey,
		BaseURL:     "https://personal-byok.example.invalid",
		APIKey:      "sk-alice-byok",
		Enabled:     true,
		Models:      []AgentModel{{ID: "alice-model", Label: "Alice", ContextWindow: 128000, EffortLevels: []string{AgentEffortLow}}},
	}); err != nil {
		t.Fatal(err)
	}

	if creds := resolvePlatformOnlyDirectLLMCredentials(svc); len(creds) != 0 {
		t.Fatalf("system dream must NEVER receive personal BYOK creds, got %+v", creds)
	}
	worker := NewAgentMemoryDreamWorker(svc, memV2, hybrid, inbox, nil)
	investigation := svc.Sessions.CreateWithMeta("system:investigate", "mysql 慢查询排查", AgentSessionKindInvestigate, "", "", "", "", "", "", "")
	allowSystemDream(worker, investigation.ID)
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate {
		return []DreamSessionCandidate{{
			SessionID: investigation.ID, Kind: AgentSessionKindInvestigate,
			Title: "mysql 慢查询排查", SummaryText: "mysql 慢查询导致连接池耗尽需要加索引",
		}}
	}
	run, err := worker.RunSystem(context.Background())
	if err != nil || run.ProposedCount != 1 {
		t.Fatalf("system dream should fall back cleanly to heuristic: run=%+v err=%v", run, err)
	}
}

func TestMemoryV3Phase3ReviewFixes(t *testing.T) {
	svc, memV2, hybrid, inbox, recalls := setupMemoryV3TestAgent(t, "")
	ctx := context.Background()

	memV2.mu.Lock()
	memV2.experiences["exp-1"] = store.AgentTroubleshootingExperienceRecord{ID: "exp-1", Status: "published", Revision: 1, ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	memV2.personal["pm-a"] = store.AgentPersonalMemoryRecord{ID: "pm-a", Kind: "note", UserID: "u-alice", UserEdited: true, Revision: 1, Status: "active"}
	memV2.mu.Unlock()
	// 1. Shared investigate session turn_memory_recalls strips other user's personal recalls and saved items
	_ = recalls.UpsertTurnRecalls(ctx, "inv-shared", "t-1", "u-alice", []store.TurnMemoryRecallItem{
		{ID: "pm-a", Layer: "personal", Kind: "note", Title: "Alice secret pref"},
		{ID: "exp-1", Layer: "experience", Kind: "experience", Title: "Shared OOM exp"},
	})
	_ = recalls.AppendTurnSaved(ctx, "inv-shared", "t-1", "u-alice", store.TurnMemorySavedItem{
		ID: "pm-a", Destination: "memory", Kind: "note", Title: "Alice saved", Content: "private",
	})
	_ = recalls.UpsertTurnRecalls(ctx, "inv-shared", "t-2", "u-alice", []store.TurnMemoryRecallItem{
		{ID: "pm-b", Layer: "personal", Kind: "instruction", Title: "Only personal"},
	})
	bobView, err := svc.GetSessionTurnMemoryRecallsForUser(ctx, "inv-shared", "u-bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := bobView["t-2"]; exists {
		t.Fatalf("turn with only Alice's personal recalls must be omitted for Bob: %+v", bobView["t-2"])
	}
	if bobView["t-1"] == nil || len(bobView["t-1"].Recalls) != 1 || bobView["t-1"].Recalls[0].ID != "exp-1" || len(bobView["t-1"].Saved) != 0 {
		t.Fatalf("Bob view leaked Alice personal recall/saved: %+v", bobView["t-1"])
	}
	aliceView, _ := svc.GetSessionTurnMemoryRecallsForUser(ctx, "inv-shared", "u-alice")
	if aliceView["t-1"] == nil || len(aliceView["t-1"].Recalls) != 2 || len(aliceView["t-1"].Saved) != 1 {
		t.Fatalf("Alice must see her own full recalls and saved: %+v", aliceView["t-1"])
	}

	// 2. Author cannot detail-read quarantined or deprecated experience via MCP tool
	draft, err := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "Bad advice", Category: "k8s", Symptoms: "s", RootCause: "r", Resolution: "x", AuthorUserID: "u-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	quar, err := memV2.QuarantineExperience(ctx, draft.ID, draft.Revision, "outdated")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := withAgentExecutionScope(ctx, &AgentExecutionScope{
		UserID: "u-alice", Actor: "alice", AuthMode: AgentAuthModeInteractive,
		AllowedMCPTools: []string{mcpToolPrefix + "search_troubleshooting_experience"},
	})
	res, _, _ := svc.toolSearchTroubleshootingExperience(aliceCtx, nil, agentSearchExperienceInput{ExperienceID: quar.ID})
	if res == nil || !res.IsError {
		t.Fatalf("author must NOT detail-read quarantined experience via MCP, got %+v", res)
	}

	// 3. Standalone PublishExperience un-shadows stale hybrid.lifecycle expiry
	past := time.Now().UTC().Add(-24 * time.Hour)
	expDraft, _ := memV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "Re-published kafka lag", Category: "middleware", Symptoms: "kafka lag spike", RootCause: "consumer gc", Resolution: "tune heap",
		Applicability: "消费延迟", VerificationSteps: "检查积压数",
	})
	expPub, _ := memV2.PublishExperience(ctx, *expDraft)
	hybrid.SetStandaloneLifecycle(expPub.ID, &past, 1.0, store.MemorySourceKindManual)
	if hits, _ := hybrid.SearchExperiencesHybrid(ctx, store.ExperienceListFilter{Status: store.ExperienceStatusPublished, Keyword: "kafka lag", Limit: 5}); len(hits) != 0 {
		t.Fatalf("expected expired experience to be hidden before republish, got %+v", hits)
	}
	dep, _ := memV2.DeprecateExperience(ctx, *expPub)
	if _, err := memV2.PublishExperience(ctx, *dep); err != nil {
		t.Fatal(err)
	}
	if hits, _ := hybrid.SearchExperiencesHybrid(ctx, store.ExperienceListFilter{Status: store.ExperienceStatusPublished, Keyword: "kafka lag", Limit: 5}); len(hits) != 1 {
		t.Fatalf("republished experience must be un-shadowed in standalone hybrid search, got %+v", hits)
	}

	// 4. Standalone SetUserDreamEnabled syncs existing prefs struct + default metadata on WritePersonalMemory & inbox promotion
	_ = inbox.SetUserMemoryPreferences(ctx, "u-alice", store.PersonalMemoryPreferences{
		DreamEnabled: false, MemoryAutoWrite: true, PostTurnExtractEnabled: false,
	})
	if err := inbox.SetUserDreamEnabled(ctx, "u-alice", true); err != nil {
		t.Fatal(err)
	}
	prefs, _ := inbox.GetUserMemoryPreferences(ctx, "u-alice")
	if !prefs.DreamEnabled || !prefs.MemoryAutoWrite || prefs.PostTurnExtractEnabled {
		t.Fatalf("SetUserDreamEnabled must sync DreamEnabled without clobbering other prefs: %+v", prefs)
	}
	pm, err := memV2.WritePersonalMemory(ctx, "u-alice", store.AgentPersonalMemoryRecord{Kind: store.PersonalMemoryKindNote, Title: "Manual", Content: "default meta"})
	if err != nil || pm.Confidence != 1.0 || pm.SourceKind != store.MemorySourceKindManual {
		t.Fatalf("standalone WritePersonalMemory must default confidence=1.0 & source_kind=manual: %+v err=%v", pm, err)
	}
	item := store.AgentPersonalMemoryInboxRecord{UserID: "u-alice", Kind: store.PersonalMemoryKindNote, Title: "Inbox note", Content: "from dream", Confidence: 0.72}
	if ok, err := inbox.ProposeItem(ctx, &item); err != nil || !ok {
		t.Fatalf("ProposeItem failed: %v %v", ok, err)
	}
	_, promoted, err := inbox.DecideItem(ctx, "u-alice", item.ID, "accept", item.Revision)
	if err != nil || promoted == nil || promoted.SourceKind != store.MemorySourceKindDream || promoted.Confidence != 0.72 {
		t.Fatalf("standalone promoted memory must preserve dream source_kind & confidence: %+v err=%v", promoted, err)
	}
}
