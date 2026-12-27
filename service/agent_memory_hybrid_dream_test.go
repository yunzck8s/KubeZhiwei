package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestNormalizeMemoryQueryAndRRF(t *testing.T) {
	plan := NormalizeMemoryQuery("kube-system/order-api 发生 OOMKilled 和 CrashLoopBackOff 伴随 502 网关 内存溢出 慢查询")
	joined := strings.ToLower(strings.Join(plan.Terms, ","))
	for _, want := range []string{"oomkilled", "crashloopbackoff", "502", "kube-system", "order-api", "内存溢出", "慢查询", "网关"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected normalized terms to preserve %q, got %v", want, plan.Terms)
		}
	}
	if !strings.Contains(plan.SearchText, `"order-api"`) || !strings.Contains(plan.SearchText, " OR ") {
		t.Fatalf("expected quoted OR websearch tsquery text, got %q", plan.SearchText)
	}

	// Empty / greeting message produces no terms
	if empty := NormalizeMemoryQuery("hello please help check status"); len(empty.Terms) != 0 {
		t.Fatalf("expected stopword-only query to yield empty terms, got %v", empty.Terms)
	}

	rrf := FuseReciprocalRank([]string{"a", "b"}, []string{"b", "c"}, 60)
	if rrf["b"] <= rrf["a"] || rrf["a"] <= rrf["c"] {
		t.Fatalf("unexpected RRF ranking: %+v", rrf)
	}
}

func TestHybridRetrievalRelevanceThresholdAndStandaloneParity(t *testing.T) {
	ctx := context.Background()
	memSvc := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "mem.json"))
	hybrid := NewAgentMemoryHybridService(memSvc, nil)
	memSvc.SetHybridService(hybrid)

	// Relevant low-hit experience
	rel, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "order-api OOMKilled", Category: "kubernetes",
		Applicability: "容器内存不足", VerificationSteps: "检查重启次数",
		Symptoms: "order-api 容器内存溢出触发 502", RootCause: "heap > limit", Resolution: "调小 Xmx",
		ClusterScope: "TST-1", Tags: []string{"oom", "order-api"},
	})
	if err != nil {
		t.Fatal(err)
	}
	relPub, err := memSvc.PublishExperience(ctx, *rel)
	if err != nil {
		t.Fatal(err)
	}

	// Irrelevant super-popular experience
	noise, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "MySQL 慢查询优化", Category: "database",
		Applicability: "查询慢", VerificationSteps: "核对执行计划",
		Symptoms: "报表 SQL 慢查询超时", RootCause: "缺少联合索引", Resolution: "增加索引",
		ClusterScope: "TST-1", Tags: []string{"mysql", "slow-query"},
	})
	if err != nil {
		t.Fatal(err)
	}
	noisePub, err := memSvc.PublishExperience(ctx, *noise)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		_ = memSvc.IncrementExperienceHit(ctx, noisePub.ID)
	}

	// Expired relevant experience
	expOld, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "order-api OOMKilled old", Category: "kubernetes",
		Applicability: "容器内存不足", VerificationSteps: "检查重启次数",
		Symptoms: "order-api OOMKilled", RootCause: "old", Resolution: "old",
		ClusterScope: "TST-1", Tags: []string{"oom"},
	})
	if err != nil {
		t.Fatal(err)
	}
	expOldPub, err := memSvc.PublishExperience(ctx, *expOld)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-48 * time.Hour)
	hybrid.SetStandaloneLifecycle(expOldPub.ID, &past, 1.0, store.MemorySourceKindManual)

	// 1. Relevant low-hit entry returned; popular irrelevant & expired entries excluded
	got, err := hybrid.SearchExperiencesHybridScored(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, ClusterScope: "TST-1", Keyword: "order-api OOMKilled 内存溢出", Limit: 5,
	})
	if err != nil || len(got) != 1 || got[0].Record.ID != relPub.ID {
		t.Fatalf("expected only relPub, got %+v (err=%v)", got, err)
	}

	// 2. Irrelevant query returns empty slice
	empty, err := hybrid.SearchExperiencesHybridScored(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, ClusterScope: "TST-1", Keyword: "rabbitmq 队列堆积", Limit: 5,
	})
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty slice on irrelevant query, got %+v (err=%v)", empty, err)
	}

	// 3. Explicit reference dedup
	ins1, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: relPub.ID, UserID: "alice", SessionID: "s1", TurnID: "t1", EventType: store.MemoryRefEventDetailRead,
	})
	if err != nil || !ins1 {
		t.Fatalf("1st RecordReference = (%v, %v)", ins1, err)
	}
	ins2, err := hybrid.RecordReference(ctx, store.ExperienceReferenceEvent{
		ExperienceID: relPub.ID, UserID: "alice", SessionID: "s1", TurnID: "t1", EventType: store.MemoryRefEventDetailRead,
	})
	if err != nil || ins2 {
		t.Fatalf("duplicate RecordReference must be ignored = (%v, %v)", ins2, err)
	}
	after, _ := memSvc.GetExperience(ctx, relPub.ID)
	if after.HitCount != 1 {
		t.Fatalf("expected hit_count=1 after deduped reference, got %d", after.HitCount)
	}
}

func TestDreamWorkerPrivacyLockAndTombstone(t *testing.T) {
	ctx := context.Background()
	memSvc := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "mem.json"))
	hybrid := NewAgentMemoryHybridService(memSvc, nil)
	inbox := NewAgentMemoryInboxService(nil, memSvc)
	memSvc.SetHybridService(hybrid)
	memSvc.SetInboxService(inbox)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	worker := NewAgentMemoryDreamWorker(nil, memSvc, hybrid, inbox, rs)
	allowSystemDream(worker, "sys-1")
	sessions := []DreamSessionCandidate{
		{
			SessionID: "sys-1", OwnerUserID: "", Kind: AgentSessionKindInvestigate,
			Title:         "order-api OOMKilled 502 分诊",
			SourceCluster: "TST-1",
			SummaryText:   "连接串 postgres://admin:TopSecretPW99@pg:5432/db order-api 频繁 OOMKilled 并出现 502 重启",
		},
		{
			SessionID: "p-alice-1", OwnerUserID: "alice", Kind: "",
			Title:       "Alice 个人排障习惯",
			SummaryText: "排查 nginx 502 时携带 Authorization: Bearer alice_secret_tok_123 必须先看 upstream 超时",
		},
		{
			SessionID: "p-bob-1", OwnerUserID: "bob", Kind: "",
			Title:       "Bob 个人慢查询备注",
			SummaryText: "检查 mysql 慢查询日志与连接池上限配置",
		},
	}
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate { return sessions }

	// 1. Lock contention skips cleanly without double-run
	held, err := rs.AcquireLock(ctx, store.RedisKeyAgentMemoryDreamLock(), "other-pod", time.Minute)
	if err != nil || !held {
		t.Fatalf("failed to pre-acquire dream lock: %v %v", held, err)
	}
	skipped, err := worker.RunSystem(ctx)
	if err != nil || skipped.Status != store.DreamStatusSkipped {
		t.Fatalf("expected skipped when lock held, got (%+v, %v)", skipped, err)
	}
	_, _ = rs.ReleaseLock(ctx, store.RedisKeyAgentMemoryDreamLock(), "other-pod")

	// 2. System run creates sanitized DRAFT only (never published), ignores personal sessions
	sysRun, err := worker.RunSystem(ctx)
	if err != nil || sysRun.Status != store.DreamStatusSucceeded || sysRun.ProposedCount != 1 {
		t.Fatalf("RunSystem = (%+v, %v)", sysRun, err)
	}
	exps, _ := memSvc.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Limit: 10})
	if len(exps) != 1 || exps[0].Status != store.ExperienceStatusDraft {
		t.Fatalf("expected 1 draft experience, got %+v", exps)
	}
	if strings.Contains(exps[0].Symptoms, "TopSecretPW99") {
		t.Fatalf("system dream proposal leaked unredacted secret: %s", exps[0].Symptoms)
	}
	// Re-run system dream deduplicates
	sysRun2, err := worker.RunSystem(ctx)
	if err != nil || sysRun2.ProposedCount != 0 || sysRun2.DedupedCount != 1 {
		t.Fatalf("2nd RunSystem should dedupe: (%+v, %v)", sysRun2, err)
	}

	// 3. Governance suggestion for stale + duplicate published experiences (never auto-delete!)
	if _, err := memSvc.PublishExperience(ctx, exps[0]); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("unreviewed draft must not publish: %v", err)
	}
	exps[0].RootCause, exps[0].Resolution = "内存限额不足", "调整内存限额"
	exps[0].Applicability, exps[0].VerificationSteps = "容器 OOM", "检查重启次数"
	reviewed, err := memSvc.UpdateExperience(ctx, exps[0])
	if err != nil {
		t.Fatal(err)
	}
	pub1, err := memSvc.PublishExperience(ctx, *reviewed)
	if err != nil {
		t.Fatal(err)
	}
	dupExp, _ := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: pub1.Title, Category: pub1.Category, Symptoms: pub1.Symptoms, RootCause: pub1.RootCause, Resolution: pub1.Resolution,
		Applicability: pub1.Applicability, VerificationSteps: pub1.VerificationSteps,
	})
	_, _ = memSvc.PublishExperience(ctx, *dupExp)
	worker.nowFn = func() time.Time { return time.Now().UTC().Add(120 * 24 * time.Hour) }
	govRun, err := worker.RunSystem(ctx)
	if err != nil || len(govRun.GovernanceSuggestions) < 2 {
		t.Fatalf("expected stale+duplicate governance suggestions, got %+v (err=%v)", govRun, err)
	}
	stillPub, _ := memSvc.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Status: store.ExperienceStatusPublished, Limit: 10})
	if len(stillPub) != 2 {
		t.Fatalf("dream governance must NEVER auto-delete published experiences, got %d", len(stillPub))
	}

	// 4. Personal dream is strictly opt-in
	skPersonal, err := worker.RunPersonal(ctx, "alice")
	if err != nil || skPersonal.Status != store.DreamStatusSkipped {
		t.Fatalf("personal dream must skip when dream_enabled=false: (%+v, %v)", skPersonal, err)
	}
	_ = inbox.SetUserDreamEnabled(ctx, "alice", true)
	seedDueNote(t, memSvc, "alice")
	if disabled, err := worker.RunPersonal(ctx, "alice"); err != nil || disabled.Status != store.DreamStatusSkipped {
		t.Fatalf("legacy permission leaked: %+v %v", disabled, err)
	}
	on := true
	if _, err := inbox.PatchUserMemoryPreferences(ctx, "alice", store.PersonalMemoryPreferencesPatch{HygieneEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	pRun, err := worker.RunPersonal(ctx, "alice")
	if err != nil || pRun.Status != store.DreamStatusSucceeded || pRun.ArchivedCount != 1 || pRun.ScannedSessions != 0 || pRun.ProposedCount != 0 {
		t.Fatalf("alice RunPersonal = (%+v, %v)", pRun, err)
	}
	legacy := store.AgentPersonalMemoryInboxRecord{UserID: "alice", Title: sessions[1].Title, Content: sessions[1].SummaryText}
	if inserted, err := inbox.ProposeItem(ctx, &legacy); err != nil || !inserted {
		t.Fatalf("seed legacy proposal: %t %v", inserted, err)
	}
	aliceInbox, _ := inbox.ListItems(ctx, "alice", "", 10)
	if len(aliceInbox) != 1 || strings.Contains(aliceInbox[0].Content, "alice_secret_tok_123") {
		t.Fatalf("alice inbox unexpected or secret leaked: %+v", aliceInbox)
	}
	bobInbox, _ := inbox.ListItems(ctx, "bob", "", 10)
	if len(bobInbox) != 0 {
		t.Fatalf("bob must not receive alice's inbox items: %+v", bobInbox)
	}

	// 5. Accept promotes to personal memory; deleting it creates tombstone preventing re-proposal!
	_, promoted, err := inbox.DecideItem(ctx, "alice", aliceInbox[0].ID, "accept", 1)
	if err != nil || promoted == nil {
		t.Fatalf("accept failed: (%+v, %v)", promoted, err)
	}
	if err := memSvc.DeletePersonalMemory(ctx, "alice", promoted.ID); err != nil {
		t.Fatal(err)
	}
	pRun2, err := worker.RunPersonal(ctx, "alice")
	if err != nil || pRun2.ProposedCount != 0 || pRun2.Status != store.DreamStatusSkipped {
		t.Fatalf("deleted personal memory must NEVER be re-proposed: (%+v, %v)", pRun2, err)
	}
	if inserted, err := inbox.ProposeItem(ctx, &legacy); err != nil || inserted {
		t.Fatalf("tombstone must block resubmission: %t %v", inserted, err)
	}
}

func TestExplicitKeywordSearchShortASCIIAndCJK(t *testing.T) {
	ctx := context.Background()
	memSvc := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "mem.json"))
	hybrid := NewAgentMemoryHybridService(memSvc, nil)
	memSvc.SetHybridService(hybrid)

	pvc, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "PVC 挂载失败排查", Category: "kubernetes",
		Applicability: "PVC 绑定失败", VerificationSteps: "确认 PVC 为 Bound",
		Symptoms: "Pod 长时间 Pending，PVC 绑定超时", RootCause: "StorageClass 不匹配", Resolution: "修正 SC",
		ClusterScope: "TST-1", Tags: []string{"pvc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pvcPub, _ := memSvc.PublishExperience(ctx, *pvc)

	harbor, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "私有镜像仓库证书过期", Category: "operations",
		Applicability: "仓库连接故障", VerificationSteps: "检查证书链",
		Symptoms: "拉取镜像报错，镜像仓库无法连接", RootCause: "CA 未信任", Resolution: "更新信任证书",
		ClusterScope: "TST-1", Tags: []string{"registry"},
	})
	if err != nil {
		t.Fatal(err)
	}
	harborPub, _ := memSvc.PublishExperience(ctx, *harbor)

	// Explicit search preserves short ASCII token "PVC"
	gotPVC, err := hybrid.SearchExperiencesHybridExplicit(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, Keyword: "PVC", Limit: 5,
	})
	if err != nil || len(gotPVC) != 1 || gotPVC[0].ID != pvcPub.ID {
		t.Fatalf("explicit keyword PVC failed: got=%+v err=%v", gotPVC, err)
	}
	// Explicit search preserves non-lexicon CJK phrase "镜像仓库"
	gotCJK, err := hybrid.SearchExperiencesHybridExplicit(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, Keyword: "镜像仓库", Limit: 5,
	})
	if err != nil || len(gotCJK) != 1 || gotCJK[0].ID != harborPub.ID {
		t.Fatalf("explicit keyword 镜像仓库 failed: got=%+v err=%v", gotCJK, err)
	}
	// Irrelevant explicit query still returns empty slice
	gotNone, err := hybrid.SearchExperiencesHybridExplicit(ctx, store.ExperienceListFilter{
		Status: store.ExperienceStatusPublished, Keyword: "流水线构建失败", Limit: 5,
	})
	if err != nil || len(gotNone) != 0 {
		t.Fatalf("irrelevant explicit query must return empty: got=%+v err=%v", gotNone, err)
	}
}

func TestDreamTargetExcludesActiveTurnButAllowsCompletedBuffer(t *testing.T) {
	ctx := t.Context()
	sessions, err := NewAgentSessionStore(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := sessions.CreateWithOwner("alice", "网关出现 502 时检查 upstream", "", "p", "provider", "m", "medium")
	turn := &LiveTurn{sessionID: s.ID, turnID: "turn-1"}
	agent := &AgentService{Sessions: sessions, Broker: &agentTurnBroker{turns: map[string]*LiveTurn{s.ID: turn}}}
	mem := NewAgentMemoryV2Service(nil, nil, "")
	inbox := NewAgentMemoryInboxService(nil, mem)
	if err := inbox.SetUserDreamEnabled(ctx, "alice", true); err != nil {
		t.Fatal(err)
	}
	worker := NewAgentMemoryDreamWorker(agent, mem, nil, inbox, nil)
	if _, err := worker.RunPersonalSession(ctx, "alice", s.ID); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("private target: %v", err)
	}
	allowSystemDream(worker, s.ID)
	scan := func() (int, error) {
		run := &store.AgentMemoryDreamRunRecord{Scope: store.DreamScopeSystem}
		err := worker.scanDreamSessions(ctx, run, []DreamSessionCandidate{{SessionID: s.ID, Kind: AgentSessionKindSchedule}}, true, func(DreamSessionCandidate) (bool, error) { return true, nil })
		return run.ScannedSessions, err
	}
	if n, err := scan(); !errors.Is(err, store.ErrConflict) || n != 0 {
		t.Fatalf("active session should conflict: %d %v", n, err)
	}
	turn.done = true
	if n, err := scan(); err != nil || n != 1 {
		t.Fatalf("completed buffered turn: %d %v", n, err)
	}
	checks := 0
	worker.isActiveSession = func(string) bool { checks++; return checks > 1 }
	if _, err := scan(); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("session resumed while reading history: %v", err)
	}
}

func TestDreamWorkerSdkSessionIDPiBlocksAndActiveTurnSkip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sessions, err := NewAgentSessionStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	entriesRepo := store.NewFileAgentSessionEntriesRepo(filepath.Join(dir, "entries"))

	closedSess := sessions.Create("order-api OOMKilled 分诊", AgentSessionKindInvestigate, "p1", "prov", "m1", "medium")
	closedSess.SdkSessionID = "sdk-closed-1"
	closedSess.SourceCluster = "TST-1"
	sessions.sessions[closedSess.ID] = closedSess

	activeSess := sessions.Create("active crashloop", AgentSessionKindInvestigate, "p1", "prov", "m1", "medium")
	activeSess.SdkSessionID = "sdk-active-1"
	sessions.sessions[activeSess.ID] = activeSess

	// Seed Pi entries keyed by SdkSessionID with array-block content + thinking + synthetic system payload.
	if err := entriesRepo.AppendEntries(ctx, "sdk-closed-1", "", []store.AgentSessionEntry{
		{EntryID: "e1", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"system","toolsAdded":["get_pods"]}`)},
		{EntryID: "e2", Seq: 2, EntryType: "message", Payload: json.RawMessage(`{"role":"user","content":[{"type":"text","text":"order-api 出现 OOMKilled 502"}]}`)},
		{EntryID: "e3", Seq: 3, EntryType: "message", Payload: json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"SECRET_THINKING_BLOCK"},{"type":"toolCall","name":"get_pods"},{"type":"text","text":"确认 order-api 容器内存溢出导致重启"}]}`)},
		{EntryID: "e4", Seq: 4, EntryType: "message", Payload: json.RawMessage(`{"role":"toolResult","toolCallId":"tc-1","content":[{"type":"text","text":"RAW_TOOL_RESULT"}]}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := entriesRepo.AppendEntries(ctx, "sdk-active-1", "", []store.AgentSessionEntry{
		{EntryID: "a1", Seq: 1, EntryType: "message", Payload: json.RawMessage(`{"role":"user","content":"CrashLoopBackOff in progress"}`)},
	}); err != nil {
		t.Fatal(err)
	}

	memSvc := NewAgentMemoryV2Service(nil, nil, filepath.Join(dir, "mem.json"))
	hybrid := NewAgentMemoryHybridService(memSvc, nil)
	inbox := NewAgentMemoryInboxService(nil, memSvc)
	agent := &AgentService{Sessions: sessions, SessionEntries: entriesRepo}
	worker := NewAgentMemoryDreamWorker(agent, memSvc, hybrid, inbox, nil)
	worker.isActiveSession = func(sid string) bool { return sid == activeSess.ID }
	if r, err := worker.RunSystem(ctx); err != nil || r.ScannedSessions != 0 || r.ProposedCount != 0 {
		t.Fatalf("missing policy must deny: %+v %v", r, err)
	}
	allowSystemDream(worker, closedSess.ID, activeSess.ID)

	run, err := worker.RunSystem(ctx)
	if err != nil || run.Status != store.DreamStatusSucceeded || run.ScannedSessions != 1 || run.ProposedCount != 1 {
		t.Fatalf("unexpected run result: %+v err=%v", run, err)
	}
	exps, _ := memSvc.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{Limit: 10})
	if len(exps) != 1 {
		t.Fatalf("expected 1 draft from closed session, got %+v", exps)
	}
	sym := exps[0].Symptoms
	if !strings.Contains(sym, "内存溢出导致重启") || strings.Contains(sym, "SECRET_THINKING_BLOCK") || strings.Contains(sym, "RAW_TOOL_RESULT") {
		t.Fatalf("unexpected extracted Pi entry text: %q", sym)
	}
}

type failingDreamInbox struct {
	store.AgentMemoryInboxRepository
	saved   store.AgentMemoryDreamRunRecord
	failure error
}

func (*failingDreamInbox) CreateDreamRun(context.Context, *store.AgentMemoryDreamRunRecord) error {
	return nil
}
func (r *failingDreamInbox) FinishDreamRun(_ context.Context, run *store.AgentMemoryDreamRunRecord) error {
	r.saved = *run
	return nil
}

type failingDreamStore struct {
	store.AgentMemoryRepository
	failure error
}

func (*failingDreamStore) ListExperiencesFiltered(context.Context, store.ExperienceListFilter) ([]store.AgentTroubleshootingExperienceRecord, error) {
	return nil, nil
}
func (r *failingDreamStore) CreateExperience(_ context.Context, draft *store.AgentTroubleshootingExperienceRecord) error {
	if draft.SourceSessionID == "fail" {
		return r.failure
	}
	return nil
}
func TestDreamPartialFailureIsPersistedAndReported(t *testing.T) {
	repo := &failingDreamInbox{failure: errors.New("private error detail")}
	mem := NewAgentMemoryV2Service(nil, &failingDreamStore{failure: repo.failure}, "")
	inbox := NewAgentMemoryInboxService(repo, mem)
	worker := NewAgentMemoryDreamWorker(nil, mem, NewAgentMemoryHybridService(mem, nil), inbox, nil)
	allowSystemDream(worker, "fail", "ok")
	worker.sessionsFn = func(context.Context) []DreamSessionCandidate {
		return []DreamSessionCandidate{
			{Kind: AgentSessionKindInvestigate, SessionID: "fail", OwnerUserID: "alice", Title: "nginx gateway", SummaryText: "nginx upstream timeout"},
			{Kind: AgentSessionKindInvestigate, SessionID: "ok", OwnerUserID: "alice", Title: "slow request", SummaryText: "mysql query timeout"},
		}
	}
	run, err := worker.RunSystem(t.Context())
	if !errors.Is(err, repo.failure) || run.ProposedCount != 1 || run.FailedCount != 1 || run.Status != store.DreamStatusFailed || repo.saved.Status != store.DreamStatusFailed || strings.Contains(repo.saved.ErrorMsg, "private") {
		t.Fatalf("unexpected run %+v, saved %+v, err %v", run, repo.saved, err)
	}
}
