package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

// sidecarPayloadKeys Payload 必须恒定下发的全部键。
// 断言键集合而非数量：加键时不会无谓变红，但「某个键悄悄不下发了」仍会被抓住——
// 那种漏发在生产上表现为「界面改了设置却不生效」，且不报任何错。
// 注意 auto_memory_enabled / auto_dream_enabled 不在此列：它们写 CLI 的 settings.json，不走请求体。
var sidecarPayloadKeys = []string{
	"max_concurrent_sessions", "agent_max_turns", "session_idle_ttl_ms", "stream_stall_ms",
	"k8s_mcp_enabled", "k8s_mcp_access", "builtin_tools_access",
	"thinking_type", "thinking_display", "thinking_budget_tokens",
	"fallback_model", "max_retries", "enable_tool_search",
	"confirm_timeout_ms", "install_timeout_ms",
	"harness_engine", "pi_disabled", "settings_version",
}

// assertPayloadKeys 校验 payload 的键集合与 sidecarPayloadKeys 完全一致
func assertPayloadKeys(t *testing.T, got map[string]any, what string) {
	t.Helper()
	if len(got) != len(sidecarPayloadKeys) {
		t.Fatalf("%s 键数不符（期望 %d，实际 %d）: %v", what, len(sidecarPayloadKeys), len(got), got)
	}
	for _, k := range sidecarPayloadKeys {
		if _, ok := got[k]; !ok {
			t.Fatalf("%s 缺少键 %s: %v", what, k, got)
		}
	}
}

// sidecar 设置存储：Set/Get 回读、校验、持久化重载
func TestAgentSidecarSettingsStore(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sidecar_settings.json")
	store, err := NewAgentSidecarSettingsStore(file)
	if err != nil {
		t.Fatal(err)
	}
	// 初始为空设置：Get 全零值，Payload 全量键且全 nil
	if got := store.Get(); got.MaxConcurrentSessions != nil || got.K8sMcpAccess != "" {
		t.Fatalf("初始应为空设置: %+v", got)
	}
	p := store.Get().Payload()
	assertPayloadKeys(t, p, "空设置的 Payload")
	for k, v := range p {
		if k == "harness_engine" {
			if v != "pi" {
				t.Fatalf("R1 桥接契约要求 Payload[harness_engine] 恒为 pi: %v", v)
			}
			continue
		}
		if k == "settings_version" {
			if v != int64(0) {
				t.Fatalf("空设置的 Payload[settings_version] 应为 0: %v", v)
			}
			continue
		}
		if v != nil {
			t.Fatalf("空设置的 Payload[%s] 应为 nil: %v", k, v)
		}
	}

	// 合法值保存 + 回读
	in := SidecarSettings{
		MaxConcurrentSessions: intPtr(4),
		AgentMaxTurns:         intPtr(30),
		StreamStallMs:         intPtr(180000),
		K8sMcpEnabled:         boolPtr(false),
		K8sMcpAccess:          "readonly",
	}
	if err := store.Set(in); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	got := store.Get()
	if got.MaxConcurrentSessions == nil || *got.MaxConcurrentSessions != 4 ||
		got.AgentMaxTurns == nil || *got.AgentMaxTurns != 30 ||
		got.SessionIdleTTLMs != nil ||
		got.StreamStallMs == nil || *got.StreamStallMs != 180000 ||
		got.K8sMcpEnabled == nil || *got.K8sMcpEnabled != false ||
		got.K8sMcpAccess != "readonly" || got.BuiltinToolsAccess != "" {
		t.Fatalf("回读设置不符: %+v", got)
	}

	// Payload 全量键：已设置字段有值（含 false 布尔），未设置为 nil（sidecar 收到 null 清除覆盖）
	p = got.Payload()
	assertPayloadKeys(t, p, "已配置的 Payload")
	if p["max_concurrent_sessions"] != 4 || p["agent_max_turns"] != 30 ||
		p["stream_stall_ms"] != 180000 || p["k8s_mcp_enabled"] != false || p["k8s_mcp_access"] != "readonly" {
		t.Fatalf("Payload 字段错误: %v", p)
	}
	if p["session_idle_ttl_ms"] != nil || p["builtin_tools_access"] != nil {
		t.Fatalf("未设置的字段应为 nil: %v", p)
	}

	// 持久化重载
	store2, err := NewAgentSidecarSettingsStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if got2 := store2.Get(); got2.K8sMcpAccess != "readonly" || got2.MaxConcurrentSessions == nil || *got2.MaxConcurrentSessions != 4 {
		t.Fatalf("重载后设置不符: %+v", got2)
	}

	// 非法值拒绝且不改动已有设置
	for _, bad := range []SidecarSettings{
		{MaxConcurrentSessions: intPtr(0)},
		{AgentMaxTurns: intPtr(-1)},
		{StreamStallMs: intPtr(0)},
		{K8sMcpAccess: "admin"},
		{BuiltinToolsAccess: "readonly"},
		{HarnessEngine: "unknown"},
	} {
		if err := store.Set(bad); err == nil {
			t.Fatalf("非法设置 %+v 应报错", bad)
		}
	}
	if got := store.Get(); got.K8sMcpAccess != "readonly" {
		t.Fatalf("非法 Set 不应改动已有设置: %+v", got)
	}

	// 清空（全零值）合法：字段全部恢复未设置（Payload 7 键全 nil，即向 sidecar 下发重置）
	if err := store.Set(SidecarSettings{}); err != nil {
		t.Fatalf("清空设置应合法: %v", err)
	}
	p = store.Get().Payload()
	for k, v := range p {
		if k == "harness_engine" {
			if v != "pi" {
				t.Fatalf("清空后 Payload[harness_engine] 应恒为 pi: %v", v)
			}
			continue
		}
		if k == "settings_version" {
			if v != int64(2) {
				t.Fatalf("清空后 Payload[settings_version] 应递增为 2: %v", v)
			}
			continue
		}
		if v != nil {
			t.Fatalf("清空后 Payload[%s] 应为 nil: %v", k, v)
		}
	}
}

func TestAgentShellSkipsCredentialsAndKeepsEmptySkills(t *testing.T) {
	var payload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { payload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	s.Skills = &AgentSkillStore{dir: t.TempDir()}
	p, err := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "mock-only"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collectEvents(s, &AgentChatRequest{Message: " !echo demo", ProviderID: p.ID, ModelID: "deepseek-v4-pro"}); err != nil {
		t.Fatal(err)
	}
	creds, ok := payload["credentials"].(map[string]any)
	if !ok || creds["api_key"] != "" || creds["base_url"] != "" || payload["llm_router_token"] != nil {
		t.Fatal("Shell 回合不应下发供应商凭据或路由令牌")
	}
	if skills, ok := payload["skills"].([]any); !ok || len(skills) != 0 {
		t.Fatal("无启用技能时必须显式下发空数组")
	}
}

// /chat 注入：settings 全量 7 键下发（未设置为 null）；store 为 nil 时省略 settings 键
func TestAgentChatSidecarSettingsInjection(t *testing.T) {
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	// 未配置任何 sidecar 设置：settings 全量键全 null（语义=全部跟随 sidecar env/默认）
	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	settings, ok := gotPayload["settings"].(map[string]any)
	if !ok {
		t.Fatalf("payload 应含 settings: %v", gotPayload)
	}
	assertPayloadKeys(t, settings, "下发的 settings")
	for k, v := range settings {
		if k == "harness_engine" {
			if v != "pi" {
				t.Fatalf("R1 桥接契约要求 settings[harness_engine] 恒为 pi: %v", v)
			}
			continue
		}
		if k == "settings_version" {
			if v != float64(0) {
				t.Fatalf("未设置时 settings[settings_version] 应为 0: %v", v)
			}
			continue
		}
		if v != nil {
			t.Fatalf("未设置时 settings[%s] 应为 null: %v", k, v)
		}
	}

	// 配置部分字段：对应键有值，其余仍为 null
	if err := s.SidecarSettings.Set(SidecarSettings{AgentMaxTurns: intPtr(42), BuiltinToolsAccess: "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	settings, ok = gotPayload["settings"].(map[string]any)
	if !ok {
		t.Fatalf("payload 应含 settings 对象: %v", gotPayload)
	}
	assertPayloadKeys(t, settings, "部分配置后的 settings")
	if settings["agent_max_turns"] != float64(42) || settings["builtin_tools_access"] != "off" ||
		settings["max_concurrent_sessions"] != nil {
		t.Fatalf("settings 内容错误: %v", settings)
	}

	// store 加载失败（nil）时 Chat 正常工作、不带 settings 键
	s.SidecarSettings = nil
	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotPayload["settings"]; ok {
		t.Fatalf("store 为 nil 时 payload 应省略 settings 键: %v", gotPayload["settings"])
	}
}

type r2FakeKVRepo struct {
	mu      sync.Mutex
	entries map[string]string
	getErr  error
}

func (f *r2FakeKVRepo) Get(_ context.Context, key string) (*store.KVConfigEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	v, ok := f.entries[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &store.KVConfigEntry{Key: key, Value: v, Version: 1}, nil
}

func (f *r2FakeKVRepo) Set(_ context.Context, key, value, _ string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[key] = value
	return 1, nil
}

func (f *r2FakeKVRepo) SetIfAbsent(_ context.Context, key, value, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.entries[key]; exists {
		return false, nil
	}
	f.entries[key] = value
	return true, nil
}

func (f *r2FakeKVRepo) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.entries, key)
	return nil
}

func (f *r2FakeKVRepo) ListKeys(_ context.Context, _ string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.entries))
	for k := range f.entries {
		out = append(out, k)
	}
	return out, nil
}

func (f *r2FakeKVRepo) CompareAndSet(_ context.Context, key, _ string, fn func(cur *store.KVConfigEntry) (string, bool, error)) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return 0, f.getErr
	}
	var cur *store.KVConfigEntry
	if v, ok := f.entries[key]; ok {
		cur = &store.KVConfigEntry{Key: key, Value: v, Version: 1}
	}
	nextVal, changed, err := fn(cur)
	if err != nil {
		return 0, err
	}
	if changed {
		f.entries[key] = nextVal
	}
	return 1, nil
}

func TestR2_H03_H06_SettingsCAS_AtomicBackup_MemorySnapshot_AndBudget(t *testing.T) {
	// H-06: thinking_budget_tokens < 1024 rejected (e.g. budget=1)
	stFile := filepath.Join(t.TempDir(), "sidecar_settings.json")
	st, err := NewAgentSidecarSettingsStore(stFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(SidecarSettings{ThinkingBudgetTokens: intPtr(1)}); err == nil {
		t.Fatal("expected thinking_budget_tokens=1 rejected")
	}
	if err := st.Set(SidecarSettings{ThinkingBudgetTokens: intPtr(1024)}); err != nil {
		t.Fatalf("expected thinking_budget_tokens=1024 accepted: %v", err)
	}

	// H-03: CAS version + RequireClearAction + atomic PG SetIfAbsent backup + abort on read error
	kv := &r2FakeKVRepo{entries: map[string]string{
		store.PlatformKVKeyAgentSidecarSettings: `{"harness_engine":"claude","pi_disabled":true,"settings_version":3}`,
	}}
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{KV: kv})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	haStore, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "ha.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Stale full PUT without expected_version when prev.SettingsVersion > 0 MUST fail with ErrSettingsVersionConflict
	if err := haStore.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false), AgentMaxTurns: intPtr(25)}, SetSidecarOptions{
		ExplicitPiDisabled: true,
		RequireClearAction: true,
	}); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict for versionless HTTP PUT on v3, got %v", err)
	}
	// Stale full PUT pi_disabled=false WITH matching expected_version and RequireClearAction MUST preserve breaker
	v3 := int64(3)
	if err := haStore.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false), AgentMaxTurns: intPtr(25)}, SetSidecarOptions{
		ExplicitPiDisabled: true,
		ExpectedVersion:    &v3,
		RequireClearAction: true,
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := haStore.Get(); got.PiDisabled == nil || !*got.PiDisabled || got.SettingsVersion != 4 {
		t.Fatalf("expected pi_disabled preserved and version incremented to 4, got %+v", got)
	}
	// Stale expected version rejected with ErrSettingsVersionConflict
	stale := int64(3)
	if err := haStore.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false)}, SetSidecarOptions{
		ExpectedVersion:    &stale,
		ClearPiDisabled:    true,
		RequireClearAction: true,
	}); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict, got %v", err)
	}
	// Explicit ClearPiDisabled with current version clears breaker
	cur := int64(4)
	if err := haStore.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false)}, SetSidecarOptions{
		ExpectedVersion:    &cur,
		ClearPiDisabled:    true,
		RequireClearAction: true,
	}); err != nil {
		t.Fatalf("expected explicit clear with matching CAS to succeed: %v", err)
	}
	if got := haStore.Get(); got.PiDisabled == nil || *got.PiDisabled || got.SettingsVersion != 5 {
		t.Fatalf("expected pi_disabled cleared at version 5, got %+v", got)
	}
	// First-time atomic backup retained original claude snapshot
	var bk SidecarSettingsLegacyBackup
	if err := json.Unmarshal([]byte(kv.entries[PlatformKVKeyAgentSidecarSettingsLegacyBackup]), &bk); err != nil {
		t.Fatalf("backup missing or invalid: %v", err)
	}
	if bk.Settings.HarnessEngine != "claude" || bk.Settings.PiDisabled == nil || !*bk.Settings.PiDisabled {
		t.Fatalf("unexpected legacy backup: %+v", bk)
	}
	// Read failure aborts write and never substitutes local cache
	kv.getErr = errors.New("pg down")
	if err := haStore.Set(SidecarSettings{AgentMaxTurns: intPtr(99)}); err == nil {
		t.Fatal("expected write aborted when PG KV read fails")
	}
	kv.getErr = nil

	// Independent settings.json snapshot (local FS)
	SetHARuntime(nil)
	dir := t.TempDir()
	svc := &AgentService{cfg: &config.AgentConfig{SessionsFile: filepath.Join(dir, "sessions.json")}}
	if err := os.MkdirAll(filepath.Dir(svc.ClaudeSettingsPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	origSettings := `{"autoMemoryEnabled":false,"autoDreamEnabled":true,"custom":"keep"}`
	if err := os.WriteFile(svc.ClaudeSettingsPath(), []byte(origSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	am, ad := true, false
	if err := svc.ApplyMemorySettings(&am, &ad); err != nil {
		t.Fatalf("ApplyMemorySettings failed: %v", err)
	}
	rawBk, err := os.ReadFile(svc.ClaudeSettingsPath() + ".legacy-backup.json")
	if err != nil {
		t.Fatalf("expected settings.json legacy backup written: %v", err)
	}
	var sBk SettingsJSONLegacyBackup
	if err := json.Unmarshal(rawBk, &sBk); err != nil {
		t.Fatal(err)
	}
	if sBk.AutoMemoryEnabled == nil || *sBk.AutoMemoryEnabled || sBk.AutoDreamEnabled == nil || !*sBk.AutoDreamEnabled {
		t.Fatalf("unexpected settings.json backup: %+v", sBk)
	}
}

func TestAgentSidecarSettingsConcurrentCASAcrossReplicas(t *testing.T) {
	kv := &r2FakeKVRepo{entries: map[string]string{
		store.PlatformKVKeyAgentSidecarSettings: `{"agent_max_turns":10,"settings_version":3}`,
	}}
	prevRT := GetHARuntime()
	SetHARuntime(&HARuntime{KV: kv})
	t.Cleanup(func() { SetHARuntime(prevRT) })

	const replicas = 8
	stores := make([]*AgentSidecarSettingsStore, replicas)
	for i := range stores {
		st, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "sidecar.json"))
		if err != nil {
			t.Fatal(err)
		}
		stores[i] = st
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount := 0
	conflictCount := 0
	var otherErr error
	expected := int64(3)

	for i, st := range stores {
		wg.Add(1)
		go func(idx int, s *AgentSidecarSettingsStore) {
			defer wg.Done()
			<-start
			err := s.SetWithOptions(SidecarSettings{AgentMaxTurns: intPtr(20 + idx)}, SetSidecarOptions{
				ExpectedVersion: &expected,
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				okCount++
			} else if errors.Is(err, ErrSettingsVersionConflict) {
				conflictCount++
			} else {
				otherErr = err
			}
		}(i, st)
	}
	close(start)
	wg.Wait()

	if otherErr != nil {
		t.Fatalf("unexpected error during concurrent CAS: %v", otherErr)
	}
	if okCount != 1 || conflictCount != replicas-1 {
		t.Fatalf("expected exactly 1 winner and %d conflicts, got ok=%d conflict=%d", replicas-1, okCount, conflictCount)
	}
	final, found, err := store.GetKVJSON[SidecarSettings](context.Background(), kv, store.PlatformKVKeyAgentSidecarSettings)
	if err != nil || !found {
		t.Fatalf("failed reading final settings: found=%v err=%v", found, err)
	}
	if final.SettingsVersion != 4 {
		t.Fatalf("expected final settings_version=4, got %d", final.SettingsVersion)
	}
}

func TestR3_SettingsVersion0JSON_WideningGuard_AndRollback(t *testing.T) {
	// 1. Version 0 MUST always serialize in JSON and Payload
	raw, err := json.Marshal(SidecarSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"settings_version":0`) {
		t.Fatalf("expected settings_version:0 always emitted in JSON, got %s", string(raw))
	}
	if got := (SidecarSettings{}).Payload()["settings_version"]; got != int64(0) {
		t.Fatalf("expected Payload settings_version=0, got %#v", got)
	}

	// 2. Versionless HTTP PUT widening security on v0 or clearing pi_disabled MUST fail
	st, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "s.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetWithOptions(SidecarSettings{K8sMcpAccess: "full"}, SetSidecarOptions{RequireClearAction: true}); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict for versionless widening k8s_mcp_access=full, got %v", err)
	}
	if err := st.SetWithOptions(SidecarSettings{PiDisabled: boolPtr(false)}, SetSidecarOptions{ClearPiDisabled: true}); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict for ClearPiDisabled without ExpectedVersion, got %v", err)
	}

	// 3. RollbackSettingsIfVersion restores prev fields with monotonic version bump and guards stale version
	v0 := int64(0)
	prev, committed, err := st.SetWithOptionsReturning(SidecarSettings{AgentMaxTurns: intPtr(42), K8sMcpAccess: "readonly"}, SetSidecarOptions{
		ExpectedVersion:    &v0,
		RequireClearAction: true,
	})
	if err != nil || committed.SettingsVersion != 1 {
		t.Fatalf("SetWithOptionsReturning = (%+v, %+v, %v)", prev, committed, err)
	}
	if err := st.RollbackSettingsIfVersion(999, prev); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict on mismatched rollback version, got %v", err)
	}
	if err := st.RollbackSettingsIfVersion(committed.SettingsVersion, prev); err != nil {
		t.Fatalf("RollbackSettingsIfVersion failed: %v", err)
	}
	after := st.Get()
	if after.AgentMaxTurns != nil || after.K8sMcpAccess != "" || after.SettingsVersion != 2 {
		t.Fatalf("expected fields rolled back with monotonic version 2, got %+v", after)
	}
}
