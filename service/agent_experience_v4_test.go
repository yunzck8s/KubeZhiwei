package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4ExperienceReviewAndExpiry(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "memory.json")
	s := NewAgentMemoryV2Service(nil, nil, path)
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	s.nowFn = func() time.Time { return now }
	draft, err := s.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title: "API 容器内存溢出", AuthorUserID: "alice", Symptoms: "Pod OOMKilled",
		RootCause: "待人工复核确认根因（由 Dream Worker 自动归纳草稿）", Resolution: "调整内存限额",
		ClusterScope: "prod", NamespaceScope: "apps", Applicability: "JVM 内存不足",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A caller cannot manufacture a complete review in the publish request.
	draft.RootCause, draft.VerificationSteps = "堆大小超过限额", "检查重启次数"
	if _, err := s.PublishExperience(ctx, *draft); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("published incomplete persisted draft: %v", err)
	}
	draft.RootCause = "待人工复核确认根因（由 Dream Worker 自动归纳草稿）"
	draft, err = s.UpdateExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishExperience(ctx, *draft); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("published placeholder: %v", err)
	}
	draft.RootCause = "堆大小超过限额"
	draft, err = s.UpdateExperience(ctx, *draft)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := s.PublishExperience(ctx, *draft)
	if err != nil || pub.Revision != draft.Revision+1 || pub.VerifiedAt != now.Format(time.RFC3339) {
		t.Fatalf("publish: %+v %v", pub, err)
	}
	if _, err := s.PublishExperience(ctx, *pub); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("reverified non-expired item: %v", err)
	}
	if _, err := s.QuarantineExperience(ctx, pub.ID, pub.Revision, " "); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("quarantined without a reason: %v", err)
	}
	assertCount := func(cluster, ns string, want int) {
		t.Helper()
		got, err := s.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{
			Diagnostic: true, ClusterScope: cluster, NamespaceScope: ns, Limit: 1,
		})
		if err != nil || len(got) != want {
			t.Fatalf("diagnostic(%s, %s) = %+v, %v, want %d", cluster, ns, got, err, want)
		}
	}
	assertCount("prod", "apps", 1)
	assertCount("prod", "", 0)
	assertCount("", "", 0)
	assertCount("prod", "finance", 0)
	assertCount("test", "apps", 0)
	now = now.Add(90 * 24 * time.Hour)
	assertCount("prod", "apps", 0)
	all, err := s.SearchExperiences(ctx, "", "", "检查重启次数", 5)
	if err != nil || len(all) != 1 {
		t.Fatalf("expired item missing from review list: %v %v", all, err)
	}
	renewed, err := s.PublishExperience(ctx, *pub)
	if err != nil || renewed.Revision != pub.Revision+1 || renewed.VerifiedAt != now.Format(time.RFC3339) || renewed.ExpiresAt != now.Add(90*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("admin review: %+v %v", renewed, err)
	}
	if _, err := s.PublishExperience(ctx, *pub); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale review accepted: %v", err)
	}
	quar, err := s.QuarantineExperience(ctx, pub.ID, renewed.Revision, "已过时")
	if err != nil || quar.QuarantineReason != "已过时" {
		t.Fatalf("quarantine: %+v %v", quar, err)
	}
	assertCount("prod", "apps", 0)
	now = now.Add(time.Hour)
	recovered, err := s.PublishExperience(ctx, *quar)
	if err != nil || recovered.QuarantinedAt != "" || recovered.QuarantineReason != "" || recovered.VerifiedAt != now.Format(time.RFC3339) {
		t.Fatalf("recovery: %+v %v", recovered, err)
	}
	unmodified, err := s.UpdateExperience(ctx, *recovered)
	if err != nil || unmodified.Revision != recovered.Revision || unmodified.Status != store.ExperienceStatusPublished {
		t.Fatalf("no-op edit: %+v %v", unmodified, err)
	}
	unmodified.VerificationSteps = "检查 30 分钟内内存峰值"
	edited, err := s.UpdateExperience(ctx, *unmodified)
	if err != nil || edited.Status != store.ExperienceStatusDraft || edited.VerifiedAt != "" || edited.ExpiresAt != "" || edited.Revision != recovered.Revision+1 {
		t.Fatalf("published edit: %+v %v", edited, err)
	}
	assertCount("prod", "apps", 0)
	after, err := NewAgentMemoryV2Service(nil, nil, path).GetExperience(ctx, pub.ID)
	if err != nil || after.VerificationSteps != edited.VerificationSteps || after.NamespaceScope != "apps" || after.Applicability != "JVM 内存不足" {
		t.Fatalf("restart: %+v %v", after, err)
	}
}

func TestMemoryV4ExperienceLegacyExpiryPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.json")
	if err := os.WriteFile(path, []byte(`{"experiences":{"exp":{"id":"exp","status":"published","revision":7}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewAgentMemoryV2Service(nil, nil, path)
	exp, err := s.GetExperience(t.Context(), "exp")
	if err != nil || exp.ExpiresAt == "" || exp.VerifiedAt != "" || exp.Revision != 7 {
		t.Fatalf("legacy migration: %+v %v", exp, err)
	}
	s.nowFn = func() time.Time { return time.Now().Add(100 * 24 * time.Hour) }
	s.loadStandaloneFile()
	after, err := s.GetExperience(t.Context(), "exp")
	if err != nil || after.ExpiresAt != exp.ExpiresAt {
		t.Fatalf("restart changed review deadline: %+v %v", after, err)
	}
}
