package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestRoundTextIgnoresSubagentDeltas(t *testing.T) {
	if text, ok := ShouldAccumulateRoundText(json.RawMessage(`{"text":"主代理结论"}`)); !ok || text != "主代理结论" {
		t.Fatalf("expected main delta accepted, got (%q, %v)", text, ok)
	}
	if _, ok := ShouldAccumulateRoundText(json.RawMessage(`{"text":"子代理中间输出","parent_id":"sub-1"}`)); ok {
		t.Fatal("delta with parent_id MUST be excluded from roundText")
	}
	if _, ok := ShouldAccumulateRoundText(json.RawMessage(`{"text":"子代理中间输出","parent_tool_use_id":"toolu_1"}`)); ok {
		t.Fatal("delta with parent_tool_use_id MUST be excluded from roundText")
	}
}

func TestMemoryP1EntityExtractionNoBlindFallbackAndNoHitCountBump(t *testing.T) {
	dir := t.TempDir()
	memFile := filepath.Join(dir, "memory_v2.json")
	memSvc := NewAgentMemoryV2Service(nil, nil, memFile)
	ctx := context.Background()

	exp1, err := memSvc.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
		Title:         "order-service OOMKilled 排查",
		Applicability: "容器内存不足", VerificationSteps: "检查重启次数",
		Category:     "kubernetes",
		Symptoms:     "order-service 容器频繁 OOMKilled 并触发 502",
		RootCause:    "JVM 堆上限超过 cgroup memory limit",
		Resolution:   "调小 -Xmx 或提升 limit",
		ClusterScope: "TST-1",
		Tags:         []string{"oom", "order-service"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memSvc.PublishExperience(ctx, *exp1); err != nil {
		t.Fatal(err)
	}

	// 1. Completely unrelated message returns EMPTY slice (no blind top-5 fallback!)
	unrelated := SearchExperiencesByMessage(ctx, memSvc, "TST-1", "hi", 5)
	if len(unrelated) != 0 {
		t.Fatalf("unrelated greeting must not dump static experiences, got %+v", unrelated)
	}
	unrelated2 := SearchExperiencesByMessage(ctx, memSvc, "TST-1", "帮我看看今天天气怎么样", 5)
	if len(unrelated2) != 0 {
		t.Fatalf("unrelated query must return empty slice, got %+v", unrelated2)
	}

	// 2. Entity/error-code message matches accurately
	matched := SearchExperiencesByMessage(ctx, memSvc, "TST-1", "TST-1 集群 order-service 刚出现 OOMKilled 报错，伴随 502", 5)
	if len(matched) != 1 || matched[0].ID != exp1.ID {
		t.Fatalf("expected OOMKilled experience match, got %+v", matched)
	}

	// 3. BuildThreeLayerContextForUser MUST NOT increment hit_count
	if _, err := memSvc.BuildThreeLayerContextForUser(ctx, "u-alice", "TST-1", "OOMKilled"); err != nil {
		t.Fatal(err)
	}
	got, err := memSvc.GetExperience(ctx, exp1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HitCount != 0 {
		t.Fatalf("BuildThreeLayerContextForUser must NOT bump hit_count, got %d", got.HitCount)
	}
}

func TestLayer3SanitizationAndLegacyReadRedaction(t *testing.T) {
	dir := t.TempDir()
	memFile := filepath.Join(dir, "memory_v2.json")

	// Seed a legacy unredacted record directly on disk
	legacyJSON := `{"personal":{"pm-legacy":{"id":"pm-legacy","user_id":"u-alice","kind":"note","title":"旧记录","content":"Authorization: Bearer legacy_secret_token_abc","tags":["pwd=--password=LegacyPass1"],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}},"experiences":{}}`
	if err := os.WriteFile(memFile, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	memSvc := NewAgentMemoryV2Service(nil, nil, memFile)
	ctx := context.Background()

	// Read-time redaction on List and Get
	listed, err := memSvc.ListPersonalMemories(ctx, "u-alice", "")
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListPersonalMemories = (%+v, %v)", listed, err)
	}
	if strings.Contains(listed[0].Content, "legacy_secret_token_abc") || strings.Contains(strings.Join(listed[0].Tags, ","), "LegacyPass1") {
		t.Fatalf("legacy read-time redaction failed: %+v", listed[0])
	}
	single, err := memSvc.GetPersonalMemory(ctx, "u-alice", "pm-legacy")
	if err != nil || strings.Contains(single.Content, "legacy_secret_token_abc") {
		t.Fatalf("legacy GetPersonalMemory redaction failed: (%+v, %v)", single, err)
	}

	// Write-time redaction
	saved, err := memSvc.WritePersonalMemory(ctx, "u-alice", store.AgentPersonalMemoryRecord{
		Kind:    store.PersonalMemoryKindInstruction,
		Title:   "数据库凭据",
		Content: "DSN=postgres://admin:SuperWriteSecret@db:5432/app",
		Tags:    []string{"prod", "db"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved.Content, "SuperWriteSecret") {
		t.Fatalf("WritePersonalMemory failed to sanitize secret: %+v", saved)
	}

	// Keyword & tag filtering
	filtered := FilterPersonalMemories(append(listed, *saved), "数据库", []string{"PROD"})
	if len(filtered) != 1 || filtered[0].ID != saved.ID {
		t.Fatalf("FilterPersonalMemories mismatch: %+v", filtered)
	}
}

func TestThreeLayerMemoryByteBudgetsUTF8Safe(t *testing.T) {
	ctx := &ThreeLayerMemoryContext{
		PlatformPolicy: strings.Repeat("平台规则中文约束。", 900), // > 8 KiB
		PersonalInstructions: []store.AgentPersonalMemoryRecord{
			{Kind: store.PersonalMemoryKindInstruction, Title: "指令1", Content: strings.Repeat("指令内容", 700)}, // > 2 KiB
			{Kind: store.PersonalMemoryKindInstruction, Title: "指令2", Content: strings.Repeat("第二条", 700)},
			{Kind: store.PersonalMemoryKindInstruction, Title: "指令3", Content: strings.Repeat("第三条", 700)},
			{Kind: store.PersonalMemoryKindInstruction, Title: "指令4", Content: "短指令必须保留"},
		},
		PersonalNotes: []store.AgentPersonalMemoryRecord{
			{Kind: store.PersonalMemoryKindNote, Title: "笔记1", Content: strings.Repeat("笔记正文", 600)},
		},
		Experiences: []store.AgentTroubleshootingExperienceRecord{
			{Title: "E1", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
			{Title: "E2", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
			{Title: "E3", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
			{Title: "E4", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
			{Title: "E5", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
			{Title: "E6", Category: "k8s", Symptoms: strings.Repeat("症状", 600), RootCause: "r", Resolution: "fix"},
		},
	}

	prompt := formatThreeLayerMemoryPrompt(ctx)
	if !utf8.ValidString(prompt) {
		t.Fatal("formatted memory prompt is not valid UTF-8")
	}
	if strings.Contains(prompt, "已截断") || strings.Contains(prompt, "平台规则中文约束") || strings.Contains(prompt, "指令内容") || !strings.Contains(prompt, "短指令必须保留") || len(prompt) > Layer2ExperiencesMaxBytes+Layer3PersonalMaxBytes+len(memoryPromptGuardrailHeader)+2 {
		t.Fatalf("expected whole entries and no silent truncation:\n%s", prompt)
	}
	if strings.Contains(prompt, "E6") {
		t.Fatal("experience E6 beyond max 5 items must be omitted")
	}
	// Instructions appear before notes
	idxInstr := strings.Index(prompt, "Layer 3：个人偏好与固定指令")
	idxExp := strings.Index(prompt, "Layer 2：已发布的团队排障经验")
	if idxInstr < 0 || idxExp < 0 || idxInstr > idxExp {
		t.Fatalf("expected Layer 3 instructions before Layer 2, got idxInstr=%d idxExp=%d", idxInstr, idxExp)
	}
}
