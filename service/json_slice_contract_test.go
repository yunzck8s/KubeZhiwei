package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func checkNoNullJSONValue(t *testing.T, label, path string, val any) {
	t.Helper()
	switch x := val.(type) {
	case nil:
		t.Fatalf("%s marshaled null at %s", label, path)
	case map[string]any:
		for k, v := range x {
			checkNoNullJSONValue(t, label, path+"."+k, v)
		}
	case []any:
		for i, v := range x {
			checkNoNullJSONValue(t, label, path+"["+strconv.Itoa(i)+"]", v)
		}
	}
}

func assertNoNullSlicesInJSON(t *testing.T, label string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s marshal failed: %v", label, err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("%s unmarshal failed: %v", label, err)
	}
	checkNoNullJSONValue(t, label, "$", decoded)
}

func TestMemoryAndLogExportSlicesNeverMarshalNull(t *testing.T) {
	mem := NewAgentMemoryV2Service(nil, nil, filepath.Join(t.TempDir(), "mem.json"))

	// Empty list query must return [] rather than null
	emptyPersonal, err := mem.ListPersonalMemories(t.Context(), "u-alice", "")
	if err != nil {
		t.Fatalf("ListPersonalMemories failed: %v", err)
	}
	assertNoNullSlicesInJSON(t, "ListPersonalMemories(empty)", emptyPersonal)

	// Production write with nil Tags must initialize []string{} and allow literal ":null" in strings
	rec, err := mem.WritePersonalMemory(t.Context(), "u-alice", store.AgentPersonalMemoryRecord{
		Kind:    "note",
		Title:   "t",
		Content: `literal ":null" value in prose`,
	})
	if err != nil {
		t.Fatalf("WritePersonalMemory failed: %v", err)
	}
	assertNoNullSlicesInJSON(t, "WritePersonalMemory", rec)

	// Production experience proposal with nil Tags must initialize []string{}
	exp, err := mem.ProposeExperience(t.Context(), store.AgentTroubleshootingExperienceRecord{
		Title:      "t",
		Symptoms:   "s",
		RootCause:  "r",
		Resolution: "fix",
	})
	if err != nil {
		t.Fatalf("ProposeExperience failed: %v", err)
	}
	assertNoNullSlicesInJSON(t, "ProposeExperience", exp)

	// Production Dream run lifecycle with nil GovernanceSuggestions must initialize []
	inbox := NewAgentMemoryInboxService(nil, mem)
	run := &store.AgentMemoryDreamRunRecord{Scope: "personal", UserID: "u-alice", Status: "running"}
	if err := inbox.recordRunStart(t.Context(), run); err != nil {
		t.Fatalf("recordRunStart failed: %v", err)
	}
	assertNoNullSlicesInJSON(t, "DreamRun(recordRunStart)", run)
	runs, err := inbox.ListDreamRuns(t.Context(), "personal", "u-alice", 10)
	if err != nil {
		t.Fatalf("ListDreamRuns failed: %v", err)
	}
	assertNoNullSlicesInJSON(t, "ListDreamRuns", runs)

	// agentExportLogsOutput has omitempty on Warnings: zero-value must never emit null
	assertNoNullSlicesInJSON(t, "agentExportLogsOutput(zero)", agentExportLogsOutput{})
}

func TestJSONSlicesNeverMarshalNull(t *testing.T) {
	p := AgentProvider{
		ID:       "p1",
		Name:     "P1",
		Template: AgentTemplateCustom,
	}
	masked := p.Masked()
	rawProvider, err := json.Marshal(masked)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawProvider), `"models":null`) {
		t.Fatalf("Masked provider marshaled nil models as null: %s", rawProvider)
	}
	if !strings.Contains(string(rawProvider), `"models":[]`) {
		t.Fatalf("Masked provider expected empty models array []: %s", rawProvider)
	}

	pWithModel := AgentProvider{
		ID:       "p2",
		Name:     "P2",
		Template: AgentTemplateCustom,
		Models:   []AgentModel{{ID: "m1", Label: "M1"}},
	}
	rawWithModel, err := json.Marshal(pWithModel.Masked())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawWithModel), `"effort_levels":null`) || !strings.Contains(string(rawWithModel), `"effort_levels":[]`) {
		t.Fatalf("Masked model expected empty effort_levels array []: %s", rawWithModel)
	}

	store, err := NewAgentProviderStore(filepath.Join(t.TempDir(), "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawSettings, err := json.Marshal(store.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSettings), `"investigate_fallbacks":null`) || !strings.Contains(string(rawSettings), `"investigate_fallbacks":[]`) {
		t.Fatalf("AgentSceneSettings expected empty investigate_fallbacks array []: %s", rawSettings)
	}

	emptyDir := filepath.Join(t.TempDir(), "empty-skill")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if files := listSkillFiles(emptyDir); files == nil {
		t.Fatal("listSkillFiles returned nil instead of empty slice")
	} else if rawFiles, err := json.Marshal(files); err != nil || string(rawFiles) != "[]" {
		t.Fatalf("listSkillFiles marshaled %s (err=%v), want []", rawFiles, err)
	}

	skillStore, err := NewAgentSkillStore(t.TempDir(), filepath.Join(t.TempDir(), "skills.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	if rawList, err := json.Marshal(skillStore.List()); err != nil || string(rawList) != "[]" {
		t.Fatalf("AgentSkillStore.List marshaled %s (err=%v), want []", rawList, err)
	}

	crdResp := CRItemListResp{
		CRD: CRDSummary{
			ShortNames:     make([]string, 0),
			Categories:     make([]string, 0),
			ServedVersions: make([]string, 0),
			PrinterColumns: make([]CRDPrinterColumn, 0),
		},
		Items: make([]CRItemSummary, 0),
	}
	if rawCRD, err := json.Marshal(crdResp); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawCRD), `:null`) {
		t.Fatalf("CRItemListResp marshaled nil slice as null: %s", rawCRD)
	}

	diskResp := DiskUsageResponse{Hosts: make([]HostDiskUsage, 0)}
	if rawDisk, err := json.Marshal(diskResp); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawDisk), `:null`) || !strings.Contains(string(rawDisk), `"hosts":[]`) {
		t.Fatalf("DiskUsageResponse expected empty hosts array []: %s", rawDisk)
	}

	relChecker := NewReleaseChecker(nil, nil)
	for _, svcName := range []string{"", "order-service"} {
		relRes := relChecker.CheckRecentRelease(t.Context(), svcName, 24)
		rawRel, err := json.Marshal(relRes)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawRel), `:null`) || !strings.Contains(string(rawRel), `"records":[]`) {
			t.Fatalf("ReleaseCheckResult (%q) expected empty records array []: %s", svcName, rawRel)
		}
	}

	// AgentSchedule / AgentScheduleView / AgentScheduleRun / WeComTarget 空切片非 null 契约
	schedDir := t.TempDir()
	schedStore, err := NewAgentScheduleStore(filepath.Join(schedDir, "schedules.json"), filepath.Join(schedDir, "runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	builtinSched := schedStore.GetSchedule(BuiltinClusterInspectionScheduleID)
	if rawSched, err := json.Marshal(builtinSched); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawSched), `:null`) || !strings.Contains(string(rawSched), `"wecom_targets":[]`) {
		t.Fatalf("AgentSchedule expected non-null empty wecom_targets []: %s", rawSched)
	}
	scheduler := NewAgentScheduler(nil, schedStore)
	if rawViews, err := json.Marshal(scheduler.ListViews()); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawViews), `"wecom_targets":null`) || !strings.Contains(string(rawViews), `"wecom_targets":[]`) {
		t.Fatalf("AgentScheduleView expected non-null empty wecom_targets []: %s", rawViews)
	}
	if rawRunsEmpty, err := json.Marshal(scheduler.ListRuns("", "", 10)); err != nil || string(rawRunsEmpty) != "[]" {
		t.Fatalf("ListRuns empty expected [], got %s (err=%v)", rawRunsEmpty, err)
	}
	runSample, err := schedStore.CreateRun(builtinSched, ScheduleTriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	if rawRun, err := json.Marshal(runSample); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawRun), `:null`) {
		t.Fatalf("AgentScheduleRun marshaled nil field as null: %s", rawRun)
	}
	notifierStore, err := NewNotifierStore(filepath.Join(t.TempDir(), "notifiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if rawTargets, err := json.Marshal(notifierStore.WeComTargets()); err != nil || string(rawTargets) != "[]" {
		t.Fatalf("WeComTargets empty expected [], got %s (err=%v)", rawTargets, err)
	}
	if rawTarget, err := json.Marshal(WeComTarget{ID: "t1", Remark: "ops", Source: "custom", URL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=secret", MaskedURL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?***"}); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(rawTarget), `:null`) || strings.Contains(string(rawTarget), "secret") {
		t.Fatalf("WeComTarget marshaled null or leaked secret: %s", rawTarget)
	}
}

func TestBuiltinSkillsFrontmatterAndNoRetiredFetchSkill(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "skills"))
	if err != nil {
		t.Fatalf("read ../skills failed: %v", err)
	}
	skillCount := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Fatalf("unexpected non-directory in skills/: %s", entry.Name())
		}
		skillPath := filepath.Join("..", "skills", entry.Name(), "SKILL.md")
		data, err := os.ReadFile(skillPath)
		if err != nil {
			t.Fatalf("skills/%s missing SKILL.md (empty/stale dir?): %v", entry.Name(), err)
		}
		text := string(data)
		if strings.Contains(text, "fetch_skill") {
			t.Fatalf("%s still references retired fetch_skill", skillPath)
		}
		if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
			t.Fatalf("%s missing YAML frontmatter opening ---", skillPath)
		}
		rest := strings.TrimPrefix(strings.TrimPrefix(text, "---\r\n"), "---\n")
		endIdx := strings.Index(rest, "\n---")
		if endIdx < 0 {
			t.Fatalf("%s missing YAML frontmatter closing ---", skillPath)
		}
		fm := rest[:endIdx]
		if !strings.Contains(fm, "name: "+entry.Name()) {
			t.Fatalf("%s frontmatter missing name: %s", skillPath, entry.Name())
		}
		if !strings.Contains(fm, "description:") {
			t.Fatalf("%s frontmatter missing description:", skillPath)
		}
		skillCount++
	}
	if skillCount == 0 {
		t.Fatal("expected at least 1 builtin skill under ../skills")
	}
}
