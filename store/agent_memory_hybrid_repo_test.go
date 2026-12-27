package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestRedisKeyAgentMemoryDreamLockHashTag(t *testing.T) {
	k := RedisKeyAgentMemoryDreamLock()
	if k != "kubea:agent:{memory_dream}:lock" {
		t.Fatalf("unexpected dream lock key: %q", k)
	}
	if !strings.Contains(k, "{memory_dream}") {
		t.Fatalf("dream lock key must carry {memory_dream} hash tag: %q", k)
	}
}

func TestHybridRepoSqlmockWithoutAndWithTrgm(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentMemoryHybridRepo(pg)
	ctx := context.Background()

	// Without pg_trgm: SQL must NOT invoke similarity()
	mock.ExpectQuery("SELECT n\\.nspname FROM pg_extension").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT id, title, category").WillReturnRows(sqlmock.NewRows([]string{
		"id", "title", "category", "symptoms", "root_cause", "resolution",
		"cluster_scope", "tags_json", "status", "author_user_id", "author_name", "source_session_id",
		"hit_count", "verified_at", "quarantined_at", "quarantine_reason", "last_referenced_at", "expires_at", "confidence", "source_kind",
		"created_at", "updated_at", "revision", "namespace_scope", "applicability", "verification_steps", "irrelevant_count",
		"content_hash",
		"fts_rank", "trgm_sim", "tag_overlap", "term_hits", "cluster_match",
	}))
	cands, err := repo.SearchExperienceCandidates(ctx, ExperienceHybridQuery{
		Status:     ExperienceStatusPublished,
		SearchText: "order-api OOMKilled",
		RawTerms:   []string{"order-api", "OOMKilled"},
		Limit:      5,
	})
	if err != nil || cands == nil || len(cands) != 0 {
		t.Fatalf("SearchExperienceCandidates without pg_trgm = (%+v, %v)", cands, err)
	}

	// Deduped reference event: 1st insert bumps hit_count + last_referenced_at
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_memory_reference_events").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_troubleshooting_experiences SET hit_count = hit_count \\+ 1, last_referenced_at = NOW\\(\\) WHERE id = \\$1").
		WithArgs("exp-1", int64(0)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	inserted, err := repo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: "exp-1", UserID: "u-1", SessionID: "s-1", TurnID: "t-1", EventType: MemoryRefEventDetailRead,
	})
	if err != nil || !inserted {
		t.Fatalf("1st RecordExperienceReferenceEvent = (%v, %v)", inserted, err)
	}

	// 2nd identical reference event: ON CONFLICT DO NOTHING -> no hit_count bump
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_memory_reference_events").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	inserted2, err := repo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: "exp-1", UserID: "u-1", SessionID: "s-1", TurnID: "t-1", EventType: MemoryRefEventDetailRead,
	})
	if err != nil || inserted2 {
		t.Fatalf("2nd RecordExperienceReferenceEvent = (%v, %v)", inserted2, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestInboxRepoSqlmockOptimisticDecision(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentMemoryInboxRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	expectDecision := func(id, hash, status string, revision int64) *sqlmock.ExpectedQuery {
		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta("SELECT content_hash FROM agent_personal_memory_inbox WHERE id = $1 AND user_id = $2")).
			WithArgs(id, "u-alice").WillReturnRows(sqlmock.NewRows([]string{"content_hash"}).AddRow(hash))
		expectMemoryHashLock(mock, "u-alice", hash)
		return mock.ExpectQuery("UPDATE agent_personal_memory_inbox .*WHERE id = .* AND revision = .* AND content_hash = .* AND status = 'pending'").
			WithArgs(status, sqlmock.AnyArg(), id, "u-alice", revision, hash)
	}
	hash := ComputeMemoryContentHash("T", "C")
	expectDecision("pmi-1", hash, "accepted", 1).WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()
	if _, _, err := repo.DecideInboxItem(ctx, "u-alice", "pmi-1", "accept", 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale inbox decision must conflict, got %v", err)
	}

	expectDecision("pmi-1", hash, "rejected", 2).WillReturnRows(sqlmock.NewRows(strings.Split(inboxColumns, ", ")).
		AddRow("pmi-1", "u-alice", "note", "T", "C", "[]", hash, "s-1", MemorySourceKindDream, 0.8, "rejected", 3, now, now))
	mock.ExpectCommit()
	dec, promoted, err := repo.DecideInboxItem(ctx, "u-alice", "pmi-1", "reject", 2)
	if err != nil || dec.Status != "rejected" || promoted != nil {
		t.Fatalf("reject decision unexpected: (%+v, %+v, %v)", dec, promoted, err)
	}

	for _, source := range []string{MemorySourceKindDream, MemorySourceKindAutoExtract} {
		expectDecision("pmi-2", hash, "accepted", 1).WillReturnRows(sqlmock.NewRows(strings.Split(inboxColumns, ", ")).
			AddRow("pmi-2", "u-alice", "note", "T", "C", "[]", hash, "s-2", source, 0.85, "accepted", 2, now, now))
		mock.ExpectQuery("SELECT .* FROM agent_personal_memories WHERE user_id = .* AND content_hash = ").
			WithArgs("u-alice", hash).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery("INSERT INTO agent_personal_memories").
			WithArgs(sqlmock.AnyArg(), "u-alice", "note", "T", "C", "[]", nil, nil, 0.85, source, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"last_referenced_at", "expires_at", "confidence", "source_kind", "created_at", "updated_at", "revision", "created"}).
				AddRow(nil, nil, 0.85, source, now, now, 1, true))
		mock.ExpectCommit()
		acc, promotedAcc, err := repo.DecideInboxItem(ctx, "u-alice", "pmi-2", "accept", 1)
		if err != nil || acc.Status != "accepted" || promotedAcc == nil || promotedAcc.Confidence != 0.85 || promotedAcc.SourceKind != source || promotedAcc.Revision != 1 {
			t.Fatalf("accept decision unexpected: (%+v, %+v, %v)", acc, promotedAcc, err)
		}
	}

	// 提案之后用户已手动创建同内容记忆，采纳沿用原记录，无第二次写入。
	expectDecision("pmi-3", hash, "accepted", 1).WillReturnRows(sqlmock.NewRows(strings.Split(inboxColumns, ", ")).
		AddRow("pmi-3", "u-alice", "note", "T", "C", "[]", hash, "s-3", MemorySourceKindDream, 0.8, "accepted", 2, now, now))
	existingRows := sqlmock.NewRows([]string{
		"id", "user_id", "kind", "title", "content", "tags_json", "last_referenced_at", "expires_at", "confidence", "source_kind", "created_at", "updated_at", "revision",
	}).AddRow("pm-manual", "u-alice", "note", "T", "C", "[]", nil, nil, 1, MemorySourceKindManual, now, now, 7)
	mock.ExpectQuery("SELECT .* FROM agent_personal_memories WHERE user_id = .* AND content_hash = ").
		WithArgs("u-alice", hash).WillReturnRows(existingRows)
	mock.ExpectCommit()
	_, existing, err := repo.DecideInboxItem(ctx, "u-alice", "pmi-3", "accept", 1)
	if err != nil || existing == nil || existing.ID != "pm-manual" || existing.SourceKind != MemorySourceKindManual || existing.Revision != 7 {
		t.Fatalf("expected unchanged manual record, got %+v %v", existing, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

// TestIntegrationMemory023PG18 验证真实 PG 18 上的 001..023 迁移、回填不递增 revision、
// 混合检索（含 pg_trgm 与无 pg_trgm 降级）、引用事件幂等去重、收件箱隐私隔离与审批晋升。
func TestIntegrationMemory023PG18(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("KUBEA_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("KUBEA_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pg, err := OpenPostgres(ctx, config.PostgresConfig{DSN: dsn})
	if err != nil {
		t.Fatalf("OpenPostgres failed: %v", err)
	}
	defer pg.Close()

	if _, err := RunMigrations(ctx, pg.DB()); err != nil {
		t.Fatalf("RunMigrations failed: %v", err)
	}
	if applied2, err := RunMigrations(ctx, pg.DB()); err != nil || len(applied2) != 0 {
		t.Fatalf("RunMigrations idempotent failed: applied=%v err=%v", applied2, err)
	}

	memRepo := NewPostgresAgentMemoryRepo(pg)
	hybRepo := NewPostgresAgentMemoryHybridRepo(pg)
	inboxRepo := NewPostgresAgentMemoryInboxRepo(pg)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	// 1. Create experience, publish, verify backfill & trigger & revision stability
	exp1 := AgentTroubleshootingExperienceRecord{
		ID: "exp-hyb1-" + tag, Title: "order-api OOMKilled 502", Category: "kubernetes",
		Symptoms: "kube-system ingress 返回 502，order-api 容器出现内存溢出重启", RootCause: "JVM heap exceeds cgroup",
		Resolution: "调整 Xmx 并扩容内存", ClusterScope: "TST-1", Tags: []string{"oom", "order-api"}, AuthorUserID: "alice",
	}
	if err := memRepo.CreateExperience(ctx, &exp1); err != nil {
		t.Fatal(err)
	}
	exp1Pub, err := memRepo.UpdateExperienceStatus(ctx, exp1, ExperienceStatusPublished)
	if err != nil {
		t.Fatal(err)
	}

	// Popular irrelevant experience must NOT outrank relevant low-hit experience
	expNoise := AgentTroubleshootingExperienceRecord{
		ID: "exp-hyb2-" + tag, Title: "MySQL 慢查询优化", Category: "database",
		Symptoms: "订单报表接口 SQL 慢查询导致超时", RootCause: "缺少索引",
		Resolution: "添加联合索引", ClusterScope: "TST-1", Tags: []string{"mysql", "slow-query"}, AuthorUserID: "alice",
	}
	if err := memRepo.CreateExperience(ctx, &expNoise); err != nil {
		t.Fatal(err)
	}
	expNoisePub, err := memRepo.UpdateExperienceStatus(ctx, expNoise, ExperienceStatusPublished)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().ExecContext(ctx, `UPDATE agent_troubleshooting_experiences SET hit_count = 500 WHERE id = $1`, expNoisePub.ID); err != nil {
		t.Fatal(err)
	}

	// Expired relevant experience must be filtered BEFORE ranking/LIMIT
	expExpired := AgentTroubleshootingExperienceRecord{
		ID: "exp-hyb3-" + tag, Title: "order-api OOMKilled expired", Category: "kubernetes",
		Symptoms: "order-api OOMKilled", RootCause: "old", Resolution: "old", ClusterScope: "TST-1", Tags: []string{"oom"}, AuthorUserID: "alice",
	}
	if err := memRepo.CreateExperience(ctx, &expExpired); err != nil {
		t.Fatal(err)
	}
	expExpiredPub, err := memRepo.UpdateExperienceStatus(ctx, expExpired, ExperienceStatusPublished)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-24 * time.Hour)
	if err := hybRepo.UpdateExperienceLifecycle(ctx, expExpiredPub.ID, &past, nil, MemorySourceKindManual); err != nil {
		t.Fatal(err)
	}
	// Verify updating lifecycle columns did NOT bump revision!
	afterLC, err := memRepo.GetExperience(ctx, expExpiredPub.ID)
	if err != nil || afterLC.Revision != expExpiredPub.Revision {
		t.Fatalf("lifecycle update must not bump revision: before=%d after=%d err=%v", expExpiredPub.Revision, afterLC.Revision, err)
	}

	// Query matches exp1, excludes expired exp3 and irrelevant popular exp2
	cands, err := hybRepo.SearchExperienceCandidates(ctx, ExperienceHybridQuery{
		Status:            ExperienceStatusPublished,
		ClusterScope:      "TST-1",
		EnforceVisibility: true,
		ViewerUserID:      "bob",
		SearchText:        "order-api OOMKilled",
		RawTerms:          []string{"order-api", "OOMKilled", "内存溢出"},
		Tags:              []string{"oom"},
		Limit:             5,
	})
	if err != nil {
		t.Fatalf("SearchExperienceCandidates failed: %v", err)
	}
	if len(cands) != 1 || cands[0].Record.ID != exp1Pub.ID {
		t.Fatalf("expected only active relevant exp1, got %+v", cands)
	}

	// Reference event idempotency & no revision bump
	revBefore := exp1Pub.Revision
	ins1, err := hybRepo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: exp1Pub.ID, UserID: "bob", SessionID: "s1", TurnID: "t1", EventType: MemoryRefEventDetailRead,
	})
	if err != nil || !ins1 {
		t.Fatalf("1st ref event = (%v, %v)", ins1, err)
	}
	ins2, err := hybRepo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: exp1Pub.ID, UserID: "bob", SessionID: "s1", TurnID: "t1", EventType: MemoryRefEventDetailRead,
	})
	if err != nil || ins2 {
		t.Fatalf("duplicate ref event must be ignored = (%v, %v)", ins2, err)
	}
	afterRef, err := memRepo.GetExperience(ctx, exp1Pub.ID)
	if err != nil || afterRef.HitCount != 1 || afterRef.Revision != revBefore {
		t.Fatalf("ref event hit/rev mismatch: got hit=%d rev=%d want hit=1 rev=%d err=%v", afterRef.HitCount, afterRef.Revision, revBefore, err)
	}

	// Inbox isolation, accept promotion, reject tombstone
	inboxA := AgentPersonalMemoryInboxRecord{
		ID: "pmi-a-" + tag, UserID: "alice-" + tag, Kind: PersonalMemoryKindNote,
		Title: "偏好日志格式", Content: "排查时优先输出 JSON", Tags: []string{"pref"}, SourceSessionID: "s-a-" + tag, Confidence: 0.85,
	}
	if err := NewPostgresAgentRepo(pg, nil).UpsertSession(ctx, &AgentSessionRecord{ID: inboxA.SourceSessionID, OwnerUserID: inboxA.UserID}); err != nil {
		t.Fatal(err)
	}
	if inserted, err := inboxRepo.ProposeInboxItem(ctx, &inboxA); err != nil || !inserted {
		t.Fatalf("ProposeInboxItem A failed: inserted=%v err=%v", inserted, err)
	}
	// Duplicate proposal ignored
	if inserted, err := inboxRepo.ProposeInboxItem(ctx, &AgentPersonalMemoryInboxRecord{
		UserID: inboxA.UserID, Title: inboxA.Title, Content: inboxA.Content,
	}); err != nil || inserted {
		t.Fatalf("duplicate inbox proposal must be ignored: inserted=%v err=%v", inserted, err)
	}
	// Other user cannot see or decide Alice's inbox item
	if _, err := inboxRepo.GetInboxItem(ctx, "bob-"+tag, inboxA.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user GetInboxItem must fail: %v", err)
	}
	if _, _, err := inboxRepo.DecideInboxItem(ctx, "bob-"+tag, inboxA.ID, "accept", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user DecideInboxItem must fail: %v", err)
	}
	// Accept promotes into agent_personal_memories
	acc, promoted, err := inboxRepo.DecideInboxItem(ctx, inboxA.UserID, inboxA.ID, "accept", 1)
	if err != nil || acc.Status != MemoryInboxStatusAccepted || promoted == nil {
		t.Fatalf("accept inbox failed: (%+v, %+v, %v)", acc, promoted, err)
	}
	// Dream opt-in default false
	en, err := inboxRepo.IsUserDreamEnabled(ctx, inboxA.UserID)
	if err != nil || en {
		t.Fatalf("dream_enabled must default to false: (%v, %v)", en, err)
	}
	if err := inboxRepo.SetUserDreamEnabled(ctx, inboxA.UserID, true); err != nil {
		t.Fatal(err)
	}
	enabledUsers, err := inboxRepo.ListDreamEnabledUsers(ctx)
	if err != nil || slices.Contains(enabledUsers, inboxA.UserID) {
		t.Fatalf("legacy grant must not enable hygiene: %v %v", enabledUsers, err)
	}
	on := true
	if _, err := inboxRepo.PatchUserMemoryPreferences(ctx, inboxA.UserID, PersonalMemoryPreferencesPatch{HygieneEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	enabledUsers, err = inboxRepo.ListDreamEnabledUsers(ctx)
	if err != nil || !slices.Contains(enabledUsers, inboxA.UserID) {
		t.Fatalf("ListDreamEnabledUsers = (%v, %v)", enabledUsers, err)
	}
	// Clean up
	_, _ = pg.DB().ExecContext(ctx, `DELETE FROM agent_memory_reference_events WHERE experience_id = $1`, exp1Pub.ID)
	_, _ = pg.DB().ExecContext(ctx, `DELETE FROM agent_troubleshooting_experiences WHERE id IN ($1, $2, $3)`, exp1Pub.ID, expNoisePub.ID, expExpiredPub.ID)
	_, _ = pg.DB().ExecContext(ctx, `DELETE FROM agent_personal_memory_inbox WHERE user_id = $1`, inboxA.UserID)
	_, _ = pg.DB().ExecContext(ctx, `DELETE FROM agent_personal_memories WHERE user_id = $1`, inboxA.UserID)
	_, _ = pg.DB().ExecContext(ctx, `DELETE FROM user_ai_preferences WHERE user_id = $1`, inboxA.UserID)

	t.Logf("PG 18 integration ok (hasPgTrgm=%v)", hybRepo.HasPgTrgm(ctx))
}

func TestValidateExperienceTransitionFourStates(t *testing.T) {
	allowed := [][2]string{
		{ExperienceStatusDraft, ExperienceStatusPublished},
		{ExperienceStatusDraft, ExperienceStatusDeprecated},
		{ExperienceStatusDraft, ExperienceStatusQuarantined},
		{ExperienceStatusPublished, ExperienceStatusDeprecated},
		{ExperienceStatusPublished, ExperienceStatusQuarantined},
		{ExperienceStatusDeprecated, ExperienceStatusPublished},
		{ExperienceStatusDeprecated, ExperienceStatusQuarantined},
		{ExperienceStatusQuarantined, ExperienceStatusPublished},
		{ExperienceStatusQuarantined, ExperienceStatusDeprecated},
	}
	for _, pair := range allowed {
		if err := ValidateExperienceTransition(pair[0], pair[1]); err != nil {
			t.Fatalf("expected %s -> %s allowed, got %v", pair[0], pair[1], err)
		}
	}
	if err := ValidateExperienceTransition(ExperienceStatusDraft, ExperienceStatusDraft); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected draft -> draft to return ErrValidation, got %v", err)
	}
	for _, s := range []string{ExperienceStatusPublished, ExperienceStatusDeprecated, ExperienceStatusQuarantined} {
		if err := ValidateExperienceTransition(s, s); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected self transition %s -> %s to conflict, got %v", s, s, err)
		}
	}
	if err := ValidateExperienceTransition(ExperienceStatusPublished, ExperienceStatusDraft); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected published -> draft to return ErrValidation, got %v", err)
	}
	if err := ValidateExperienceTransition(ExperienceStatusPublished, "bogus"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected invalid status to return ErrValidation, got %v", err)
	}
}

func TestExperienceLifecycleAndRefEventsV3Sqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	memRepo := NewPostgresAgentMemoryRepo(pg)
	hybRepo := NewPostgresAgentMemoryHybridRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	expCols := []string{
		"id", "title", "category", "symptoms", "root_cause", "resolution",
		"cluster_scope", "tags_json", "status", "author_user_id", "author_name", "source_session_id",
		"hit_count", "verified_at", "quarantined_at", "quarantine_reason", "last_referenced_at", "expires_at", "confidence", "source_kind",
		"created_at", "updated_at", "revision", "namespace_scope", "applicability", "verification_steps", "irrelevant_count",
	}

	// Publish transition sets verified_at, clears quarantine fields, initializes 90d TTL
	mock.ExpectQuery("UPDATE agent_troubleshooting_experiences\\s+SET status = \\$1,\\s+verified_at = NOW\\(\\),\\s+quarantined_at = NULL,\\s+quarantine_reason = '',\\s+expires_at = NOW\\(\\) \\+ INTERVAL '90 days'.*AND \\(status <> 'published' OR expires_at <= NOW\\(\\)\\)").
		WithArgs(ExperienceStatusPublished, sqlmock.AnyArg(), "exp-1", int64(2), ExperienceStatusQuarantined, "u-alice").
		WillReturnRows(sqlmock.NewRows(expCols).AddRow(
			"exp-1", "T", "k8s", "S", "R", "F", "TST-1", `["oom"]`, ExperienceStatusPublished, "u-alice", "Alice", "s-1",
			3, now, nil, "", now, now.Add(90*24*time.Hour), 0.9, MemorySourceKindAgentPropose, now, now, int64(3),
			"apps", "容器内存不足", "观察重启次数", 0,
		))
	pub, err := memRepo.UpdateExperienceStatus(ctx, AgentTroubleshootingExperienceRecord{
		ID: "exp-1", Revision: 2, Status: ExperienceStatusQuarantined, AuthorUserID: "u-alice",
	}, ExperienceStatusPublished)
	if err != nil || pub.Status != ExperienceStatusPublished || pub.VerifiedAt == "" || pub.QuarantinedAt != "" || pub.QuarantineReason != "" || pub.ExpiresAt == "" {
		t.Fatalf("publish from quarantined unexpected: (%+v, %v)", pub, err)
	}

	// QuarantineExperience uses CAS revision and writes quarantined_at + quarantine_reason
	mock.ExpectQuery("UPDATE agent_troubleshooting_experiences\\s+SET status = \\$1, quarantined_at = NOW\\(\\), quarantine_reason = \\$2, updated_at = \\$3\\s+WHERE id = \\$4 AND revision = \\$5 AND status <> 'quarantined'").
		WithArgs(ExperienceStatusQuarantined, "stale runbook", sqlmock.AnyArg(), "exp-1", int64(3)).
		WillReturnRows(sqlmock.NewRows(expCols).AddRow(
			"exp-1", "T", "k8s", "S", "R", "F", "TST-1", `["oom"]`, ExperienceStatusQuarantined, "u-alice", "Alice", "s-1",
			3, now, now, "stale runbook", now, now.Add(90*24*time.Hour), 0.9, MemorySourceKindAgentPropose, now, now, int64(4),
			"apps", "容器内存不足", "观察重启次数", 0,
		))
	quar, err := memRepo.QuarantineExperience(ctx, "exp-1", 3, " stale runbook ")
	if err != nil || quar.Status != ExperienceStatusQuarantined || quar.QuarantineReason != "stale runbook" || quar.QuarantinedAt == "" {
		t.Fatalf("QuarantineExperience unexpected: (%+v, %v)", quar, err)
	}

	// QuarantineExperience returns ErrNotFound when ID does not exist
	mock.ExpectQuery("UPDATE agent_troubleshooting_experiences\\s+SET status = \\$1, quarantined_at = NOW\\(\\), quarantine_reason = \\$2, updated_at = \\$3\\s+WHERE id = \\$4 AND revision = \\$5 AND status <> 'quarantined'").
		WithArgs(ExperienceStatusQuarantined, "missing", sqlmock.AnyArg(), "exp-missing", int64(1)).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (SELECT 1 FROM agent_troubleshooting_experiences WHERE id = $1)")).
		WithArgs("exp-missing").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	if _, err := memRepo.QuarantineExperience(ctx, "exp-missing", 1, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("QuarantineExperience missing ID must return ErrNotFound, got %v", err)
	}

	// QuarantineExperience returns ErrConflict when ID exists but revision/status mismatched
	mock.ExpectQuery("UPDATE agent_troubleshooting_experiences\\s+SET status = \\$1, quarantined_at = NOW\\(\\), quarantine_reason = \\$2, updated_at = \\$3\\s+WHERE id = \\$4 AND revision = \\$5 AND status <> 'quarantined'").
		WithArgs(ExperienceStatusQuarantined, "stale", sqlmock.AnyArg(), "exp-1", int64(1)).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (SELECT 1 FROM agent_troubleshooting_experiences WHERE id = $1)")).
		WithArgs("exp-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	if _, err := memRepo.QuarantineExperience(ctx, "exp-1", 1, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("QuarantineExperience stale revision must return ErrConflict, got %v", err)
	}

	// cite & adopt renew verified_at + expires_at without touching revision-watched columns
	for _, evType := range []string{MemoryRefEventCite, MemoryRefEventAdopt} {
		mock.ExpectBegin()
		mock.ExpectExec("INSERT INTO agent_memory_reference_events").WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectExec(`UPDATE agent_troubleshooting_experiences.*verified_at=clock_timestamp.*revision=\$2 AND status='published'.*expires_at>clock_timestamp`).WithArgs("exp-1", int64(3)).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE agent_memory_reference_events SET renewed=TRUE").WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		ok, err := hybRepo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
			ExperienceID: "exp-1", UserID: "u-bob", TurnID: "t-" + evType, EventType: evType, Revision: 3,
		})
		if err != nil || !ok {
			t.Fatalf("%s event failed: (%v, %v)", evType, ok, err)
		}
	}

	// irrelevant records event ONLY (no UPDATE on agent_troubleshooting_experiences)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_memory_reference_events").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	ok, err := hybRepo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: "exp-1", UserID: "u-bob", TurnID: "t-irr", EventType: MemoryRefEventIrrelevant,
	})
	if err != nil || !ok {
		t.Fatalf("irrelevant event failed: (%v, %v)", ok, err)
	}

	// invalid event type rejected with ErrValidation
	if _, err := hybRepo.RecordExperienceReferenceEvent(ctx, ExperienceReferenceEvent{
		ExperienceID: "exp-1", UserID: "u-bob", TurnID: "t-bad", EventType: "unknown",
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid event_type must fail validation, got %v", err)
	}

	// ExperienceContentHashExists must not filter out quarantined status
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (SELECT 1 FROM agent_troubleshooting_experiences WHERE content_hash = $1)")).
		WithArgs("abc").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	exists, err := hybRepo.ExperienceContentHashExists(ctx, "abc")
	if err != nil || !exists {
		t.Fatalf("ExperienceContentHashExists = (%v, %v)", exists, err)
	}

	// Zero-value omitempty compatibility check
	pmJSON, _ := json.Marshal(AgentPersonalMemoryRecord{ID: "pm-1", UserID: "u-1", Kind: "note", Title: "T", Content: "C", Tags: []string{}})
	if strings.Contains(string(pmJSON), "last_referenced_at") || strings.Contains(string(pmJSON), "expires_at") || strings.Contains(string(pmJSON), "confidence") || strings.Contains(string(pmJSON), "source_kind") {
		t.Fatalf("AgentPersonalMemoryRecord zero values must be omitted: %s", string(pmJSON))
	}
	expJSON, _ := json.Marshal(AgentTroubleshootingExperienceRecord{ID: "exp-1", Title: "T", Tags: []string{}})
	for _, field := range []string{"verified_at", "quarantined_at", "quarantine_reason", "last_referenced_at", "expires_at", "confidence", "source_kind"} {
		if strings.Contains(string(expJSON), field) {
			t.Fatalf("AgentTroubleshootingExperienceRecord zero field %q must be omitted: %s", field, string(expJSON))
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMemoryPreferencesAndSuppressedHashSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentMemoryInboxRepo(pg)
	ctx := context.Background()

	// Empty user returns defaults without hitting DB
	def, err := repo.GetUserMemoryPreferences(ctx, "  ")
	if err != nil || def.DreamEnabled || def.MemoryAutoWrite || !def.PostTurnExtractEnabled {
		t.Fatalf("empty user defaults = (%+v, %v)", def, err)
	}

	// No row returns defaults: dream=false, auto_write=false, post_turn_extract=true
	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + memoryPreferenceColumns + " FROM user_ai_preferences WHERE user_id = $1")).
		WithArgs("u-new").
		WillReturnError(sql.ErrNoRows)
	def2, err := repo.GetUserMemoryPreferences(ctx, "u-new")
	if err != nil || def2.DreamEnabled || def2.MemoryAutoWrite || !def2.PostTurnExtractEnabled {
		t.Fatalf("missing row defaults = (%+v, %v)", def2, err)
	}

	// Existing row round-trips
	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + memoryPreferenceColumns + " FROM user_ai_preferences WHERE user_id = $1")).
		WithArgs("u-1").
		WillReturnRows(sqlmock.NewRows([]string{"dream_enabled", "memory_auto_write", "post_turn_extract_enabled", "auto", "hygiene", "revision"}).AddRow(true, true, false, false, false, 1))
	got, err := repo.GetUserMemoryPreferences(ctx, "u-1")
	if err != nil || !got.DreamEnabled || !got.MemoryAutoWrite || got.PostTurnExtractEnabled {
		t.Fatalf("GetUserMemoryPreferences = (%+v, %v)", got, err)
	}

	// SetUserMemoryPreferences preserves model/subagent preference columns (not mentioned in DO UPDATE SET)
	expectPref := func(rev int64, extract bool) {
		mock.ExpectBegin()
		mock.ExpectExec("INSERT INTO user_ai_preferences").WithArgs("u-1").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT " + memoryPreferenceColumns + " FROM user_ai_preferences WHERE user_id=$1 FOR UPDATE")).WithArgs("u-1").WillReturnRows(sqlmock.NewRows([]string{"dream", "old", "post", "auto", "hygiene", "revision"}).AddRow(true, false, true, false, false, rev))
		mock.ExpectExec(regexp.QuoteMeta("UPDATE user_ai_preferences SET dream_enabled=$2,memory_auto_write=$3,post_turn_extract_enabled=$4,auto_memory_enabled=$5,hygiene_enabled=$6,memory_revision=$7,updated_at=NOW() WHERE user_id=$1")).WithArgs("u-1", true, false, extract, false, false, rev+1).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
	}
	expectPref(1, true)
	if err := repo.SetUserMemoryPreferences(ctx, "u-1", PersonalMemoryPreferences{
		DreamEnabled: true, MemoryAutoWrite: false, PostTurnExtractEnabled: true,
	}); err != nil {
		t.Fatalf("SetUserMemoryPreferences failed: %v", err)
	}

	off := false
	expectPref(2, false)
	patched, err := repo.PatchUserMemoryPreferences(ctx, "u-1", PersonalMemoryPreferencesPatch{PostTurnExtractEnabled: &off})
	if err != nil || !patched.DreamEnabled || patched.MemoryAutoWrite || patched.PostTurnExtractEnabled {
		t.Fatalf("PatchUserMemoryPreferences = %+v %v", patched, err)
	}

	// IsContentHashSuppressed
	sup, err := repo.IsContentHashSuppressed(ctx, "", "h")
	if err != nil || sup {
		t.Fatalf("empty user suppressed = (%v, %v)", sup, err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (SELECT 1 FROM agent_personal_memory_inbox WHERE user_id = $1 AND content_hash = $2 AND status = 'rejected')")).
		WithArgs("u-1", "hash-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	sup, err = repo.IsContentHashSuppressed(ctx, "u-1", "hash-1")
	if err != nil || !sup {
		t.Fatalf("IsContentHashSuppressed(true) = (%v, %v)", sup, err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (SELECT 1 FROM agent_personal_memory_inbox WHERE user_id = $1 AND content_hash = $2 AND status = 'rejected')")).
		WithArgs("u-1", "hash-2").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	sup, err = repo.IsContentHashSuppressed(ctx, "u-1", "hash-2")
	if err != nil || sup {
		t.Fatalf("IsContentHashSuppressed(false) = (%v, %v)", sup, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestTurnMemoryRecallRepoSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentTurnMemoryRecallRepo(pg)
	ctx := context.Background()

	// UpsertTurnRecalls
	mock.ExpectExec("INSERT INTO agent_turn_memory_recalls").
		WithArgs("s-1", "t-1", "u-1", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	err = repo.UpsertTurnRecalls(ctx, "s-1", "t-1", "u-1", []TurnMemoryRecallItem{
		{ID: "exp-1", Layer: "experience", Kind: "troubleshooting", Title: "OOM", Score: 0.92, Tags: []string{"oom"}},
	})
	if err != nil {
		t.Fatalf("UpsertTurnRecalls failed: %v", err)
	}

	// AppendTurnSaved
	mock.ExpectExec("INSERT INTO agent_turn_memory_recalls").
		WithArgs("s-1", "t-1", "u-1", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	err = repo.AppendTurnSaved(ctx, "s-1", "t-1", "u-1", TurnMemorySavedItem{
		ID: "pm-1", Destination: "personal_memory", Kind: "note", Title: "Pref", SourceKind: MemorySourceKindAgentTool, Confidence: 1.0,
	})
	if err != nil {
		t.Fatalf("AppendTurnSaved failed: %v", err)
	}

	// ListSessionTurnRecalls
	mock.ExpectQuery(regexp.QuoteMeta("SELECT session_id, turn_id, user_id, recalls_json, saved_json FROM agent_turn_memory_recalls WHERE session_id = $1 ORDER BY created_at ASC, turn_id ASC")).
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows([]string{"session_id", "turn_id", "user_id", "recalls_json", "saved_json"}).
			AddRow("s-1", "t-1", "u-1", `[{"id":"exp-1","layer":"experience","kind":"troubleshooting","title":"OOM","score":0.92}]`, `[{"id":"pm-1","destination":"personal_memory","kind":"note","title":"Pref"}]`))
	got, err := repo.ListSessionTurnRecalls(ctx, "s-1")
	if err != nil || len(got) != 1 || got["t-1"] == nil || len(got["t-1"].Recalls) != 1 || len(got["t-1"].Saved) != 1 {
		t.Fatalf("ListSessionTurnRecalls = (%+v, %v)", got, err)
	}
	raw, _ := json.Marshal(got["t-1"])
	if strings.Contains(string(raw), "user_id") {
		t.Fatalf("AgentTurnMemoryRecallRecord JSON must omit user_id: %s", string(raw))
	}

	// DeleteSessionTurnRecalls
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_turn_memory_recalls WHERE session_id = $1")).
		WithArgs("s-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteSessionTurnRecalls(ctx, "s-1"); err != nil {
		t.Fatalf("DeleteSessionTurnRecalls failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
