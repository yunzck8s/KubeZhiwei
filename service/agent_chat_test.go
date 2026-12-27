package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

// 写一个最小 SKILL.md fixture
func writeSkillFixture(t *testing.T, dir string) {
	t.Helper()
	skillDir := filepath.Join(dir, "alert-triage")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: alert-triage\ndescription: 通用告警分诊流程\n---\n\n## Goal\n分诊告警。\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// mock sidecar：校验请求体后回一段 SSE 事件流
func newMockSidecar(t *testing.T, expectToken string, onPayload func(map[string]any)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat" {
			if expectToken != "" && r.Header.Get("Authorization") != "Bearer "+expectToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			onPayload(payload)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: init\ndata: {\"sdk_session_id\":\"pi:sdk-abc-123\",\"session_id\":\"x\"}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"text\":\"根因是\"}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"text\":\"内存超限\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"usage\":{\"input_tokens\":111,\"output_tokens\":22},\"total_cost_usd\":0.005}\n\n")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"messages":[{"role":"user","text":"hi","tools":[]}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func setupChatTestService(t *testing.T, sidecarURL string) *AgentService {
	t.Helper()
	dir := t.TempDir()
	writeSkillFixture(t, dir)
	cfg := &config.AgentConfig{
		Enabled:             true,
		SidecarURL:          sidecarURL,
		SidecarToken:        "test-token",
		SkillsDir:           dir,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar_settings.json"),
	}
	InitAgentService(cfg)
	return Agent
}

func collectEvents(s *AgentService, req *AgentChatRequest) (map[string][]json.RawMessage, error) {
	events := map[string][]json.RawMessage{}
	err := s.Chat(context.Background(), req, func(event string, data json.RawMessage) {
		events[event] = append(events[event], data)
	})
	return events, err
}

// 端到端编排：凭据解析 → skill 启用名单下发 → SSE 代理 → 会话元数据与用量累计
func TestAgentChatOrchestration(t *testing.T) {
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)

	// 配一个 provider + 对话默认
	p, err := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-real-key-xyz"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatal(err)
	}

	events, err := collectEvents(s, &AgentChatRequest{
		Message:    "帮我看看这个告警",
		ProviderID: p.ID,
		ModelID:    "deepseek-v4-pro",
		Effort:     AgentEffortHigh,
		Context:    &AgentChatContext{Cluster: "TST-1"},
	})
	if err != nil {
		t.Fatalf("Chat 失败: %v", err)
	}

	// 事件序列完整
	for _, ev := range []string{"resolved", "init", "message_delta", "done"} {
		if len(events[ev]) == 0 {
			t.Errorf("缺少事件 %s，实际事件: %v", ev, events)
		}
	}
	// message_delta 两个 delta 都透传
	if len(events["message_delta"]) != 2 {
		t.Errorf("message_delta 应有 2 个，实际 %d", len(events["message_delta"]))
	}

	// sidecar 收到的 payload：真实 api_key 与 base_url 已剥离，改走零翻译内部 LLM 路由 + skill 启用名单已下发
	creds := gotPayload["credentials"].(map[string]any)
	if creds["base_url"] != "" || creds["api_key"] != "" {
		t.Errorf("凭据下发错误（启用 LLMRouter 时 api_key 与 base_url 均不得透传 sidecar）: %v", creds)
	}
	if routerURL, _ := gotPayload["llm_router_url"].(string); !strings.Contains(routerURL, "/api/agent/internal/llm-router/") {
		t.Errorf("未下发 llm_router_url: %v", gotPayload["llm_router_url"])
	}
	if routerTok, _ := gotPayload["llm_router_token"].(string); routerTok == "" {
		t.Errorf("未下发 llm_router_token")
	}
	// skill 走 SDK 原生机制：下发启用名单（options.skills），不再往 system prompt 塞 catalog
	names, _ := gotPayload["skills"].([]any)
	if len(names) != 1 || names[0] != "alert-triage" {
		t.Errorf("skill 启用名单未下发: %v", gotPayload["skills"])
	}
	if extra, ok := gotPayload["system_prompt_extra"]; ok {
		t.Errorf("catalog 注入应已废弃，system_prompt_extra 不该出现: %v", extra)
	}

	// 会话元数据：sdk_session_id 捕获 + 用量累计
	sessions := s.Sessions.List()
	if len(sessions) != 1 {
		t.Fatalf("应创建 1 个会话，实际 %d", len(sessions))
	}
	sess := sessions[0]
	if sess.SdkSessionID != "pi:sdk-abc-123" {
		t.Errorf("sdk_session_id 未捕获: %s", sess.SdkSessionID)
	}
	// 启用 Go LLMRouter 时，Sidecar 的临时 done.usage 绝不得回落累加进会话 DB 总量（防双算）
	if sess.TotalInputTokens != 0 || sess.TotalOutputTokens != 0 || sess.TotalCostUSD != 0 {
		t.Errorf("LLMRouter 模式下不得回落写入临时 done 用量: %+v", sess)
	}
	if sess.ProviderName == "" || sess.ModelID != "deepseek-v4-pro" {
		t.Errorf("会话模型信息错误: %+v", sess)
	}
}

// 会话复用：第二轮带 sdk_session_id 去 resume
func TestAgentChatResume(t *testing.T) {
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	events, err := collectEvents(s, &AgentChatRequest{Message: "第一轮", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh})
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	json.Unmarshal(events["resolved"][0], &map[string]any{"session_id": &sessionID})
	// 从会话列表拿真实 id
	sessions := s.Sessions.List()
	sessionID = sessions[0].ID

	_, err = collectEvents(s, &AgentChatRequest{SessionID: sessionID, Message: "第二轮", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh})
	if err != nil {
		t.Fatal(err)
	}
	if gotPayload["sdk_session_id"] != "pi:sdk-abc-123" {
		t.Errorf("第二轮应带 sdk_session_id 去 resume，实际: %v", gotPayload["sdk_session_id"])
	}

	// 会话历史代理
	msgs, err := s.SessionMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(msgs), "hi") {
		t.Errorf("历史消息代理异常: %s", string(msgs))
	}
}

// 无 provider 时报错
func TestAgentChatNoProvider(t *testing.T) {
	sidecar := newMockSidecar(t, "test-token", func(map[string]any) {})
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	_, err := collectEvents(s, &AgentChatRequest{Message: "hi"})
	if err == nil || !strings.Contains(err.Error(), "未指定模型供应商或模型") {
		t.Errorf("无 provider 时应报未指定模型错误，实际: %v", err)
	}
}

// Chat 透传 permission_mode（缺省时省略，缺省逻辑在 sidecar）
func TestAgentChatPermissionModePassthrough(t *testing.T) {
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh, PermissionMode: "bypassPermissions"}); err != nil {
		t.Fatal(err)
	}
	if gotPayload["permission_mode"] != "bypassPermissions" {
		t.Errorf("permission_mode 未透传: %v", gotPayload["permission_mode"])
	}

	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotPayload["permission_mode"]; ok {
		t.Errorf("缺省时 permission_mode 应省略: %v", gotPayload)
	}
}

// ConfirmTool：确认回执按契约转发到 sidecar
func TestAgentConfirmTool(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	var gotBody map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotBody = body
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	sess := s.Sessions.Create("确认测试", "", "p1", "deepseek", "deepseek-v4-pro", AgentEffortHigh)
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID: sess.ID,
		turnID:    "turn-confirm-1",
		startedAt: time.Now(),
		subs:      map[int]chan TurnEvent{},
		pending:   map[string]string{"toolu_abc123": "Bash", "toolu_def456": "Bash"},
		broker:    Turns,
	}
	Turns.mu.Unlock()

	ctx := WithTargetTurnID(context.Background(), "turn-confirm-1")
	err := s.ConfirmTool(ctx, sess.ID, "toolu_abc123", "allow_always", "信任该工具")
	if err != nil {
		t.Fatalf("ConfirmTool 失败: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/session/"+sess.ID+"/confirm" {
		t.Errorf("请求方法/路径错误: %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer test-token" {
		t.Errorf("Authorization 头错误: %q", gotAuth)
	}
	if gotBody["tool_use_id"] != "toolu_abc123" || gotBody["decision"] != "allow_always" || gotBody["reason"] != "信任该工具" {
		t.Errorf("确认 body 错误: %v", gotBody)
	}

	// reason 为空时不带该字段
	if err := s.ConfirmTool(ctx, sess.ID, "toolu_def456", "deny", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["reason"]; ok {
		t.Errorf("reason 为空时不应出现在 body: %v", gotBody)
	}
}

// ConfirmToolWithAnswers：透传 AskUserQuestion 的 answers 映射（含显式空 map 跳过语义）与 nil 省略
func TestAgentConfirmToolWithAnswers(t *testing.T) {
	var gotBody map[string]any
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotBody = body
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	sess := s.Sessions.Create("问答确认测试", "", "p1", "deepseek", "deepseek-v4-pro", AgentEffortHigh)
	if Turns != nil {
		Turns.mu.Lock()
		Turns.turns[sess.ID] = &LiveTurn{
			sessionID: sess.ID,
			turnID:    "turn-ask-1",
			startedAt: time.Now(),
			subs:      map[int]chan TurnEvent{},
			pending: map[string]string{
				"toolu_q1": "AskUserQuestion",
				"toolu_q2": "AskUserQuestion",
				"toolu_q3": "AskUserQuestion",
				"toolu_q4": "AskUserQuestion",
			},
			broker: Turns,
		}
		Turns.mu.Unlock()
	}

	// 1. 非空 answers 准确透传（AskUserQuestion 身份已登记）
	turnCtx := WithTargetTurnID(context.Background(), "turn-ask-1")
	answers := map[string]string{"要排查哪个命名空间？": "prod-api"}
	if err := s.ConfirmToolWithAnswers(turnCtx, sess.ID, "toolu_q1", "allow", "", answers); err != nil {
		t.Fatalf("ConfirmToolWithAnswers(non-empty) 失败: %v", err)
	}
	rawAns, ok := gotBody["answers"].(map[string]any)
	if !ok || rawAns["要排查哪个命名空间？"] != "prod-api" {
		t.Errorf("answers 未准确透传: %v", gotBody)
	}

	// 2. 显式空 map{}（跳过提问）必须保留 "answers": {}
	if err := s.ConfirmToolWithAnswers(turnCtx, sess.ID, "toolu_q2", "allow", "", map[string]string{}); err != nil {
		t.Fatalf("ConfirmToolWithAnswers(empty map) 失败: %v", err)
	}
	rawEmpty, ok := gotBody["answers"].(map[string]any)
	if !ok || len(rawEmpty) != 0 {
		t.Errorf("显式空 answers 应保留空对象: %v", gotBody)
	}

	// 3. nil 时省略 answers 键
	if err := s.ConfirmToolWithAnswers(turnCtx, sess.ID, "toolu_q3", "allow", "", nil); err != nil {
		t.Fatalf("ConfirmToolWithAnswers(nil) 失败: %v", err)
	}
	if _, exists := gotBody["answers"]; exists {
		t.Errorf("answers 为 nil 时不应序列化该字段: %v", gotBody)
	}

	// 4. 传入已取消的上下文时立即失败（验证 reqCtx 继承外部取消信号）
	canceledCtx, cancel := context.WithCancel(turnCtx)
	cancel()
	if err := s.ConfirmToolWithAnswers(canceledCtx, sess.ID, "toolu_q4", "allow", "", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("已取消上下文应返回 context.Canceled，实际: %v", err)
	}
}

// ConfirmTool：会话不存在
func TestAgentConfirmToolSessionNotFound(t *testing.T) {
	sidecar := newMockSidecar(t, "test-token", func(map[string]any) {})
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	err := s.ConfirmTool(WithTargetTurnID(context.Background(), "turn-missing-1"), "s-not-exist", "toolu_x", "allow", "")
	if st, code, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusConflict || code != "confirm_no_active_turn" {
		t.Errorf("无活跃回合应 fail-closed 返回 409 confirm_no_active_turn，实际: ok=%v st=%d code=%q err=%v", ok, st, code, err)
	}
}

// ConfirmTool：sidecar 返回非 200
func TestAgentConfirmToolSidecarError(t *testing.T) {
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":"confirmation expired"}`)
	}))
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	sess := s.Sessions.Create("确认测试", "", "p1", "deepseek", "deepseek-v4-pro", AgentEffortHigh)
	Turns.mu.Lock()
	Turns.turns[sess.ID] = &LiveTurn{
		sessionID: sess.ID,
		turnID:    "turn-confirm-err",
		startedAt: time.Now(),
		subs:      map[int]chan TurnEvent{},
		pending:   map[string]string{"toolu_x": "Bash"},
		broker:    Turns,
	}
	Turns.mu.Unlock()
	err := s.ConfirmTool(WithTargetTurnID(context.Background(), "turn-confirm-err"), sess.ID, "toolu_x", "deny", "")
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("应报 sidecar 409 错误，实际: %v", err)
	}
}

func TestRetiredOpsSkillOnExistingVolume(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "skills")
	old := filepath.Join(dir, retiredOpsSkill, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("---\nname: a2ui-ops-cards\ndescription: legacy\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewAgentSkillStore(dir, filepath.Join(root, "state.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 0 || len(s.EnabledNames()) != 0 {
		t.Fatal("已退役手册不应在旧卷升级时重新出现")
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err)
	}
}

// skill 扫描 + store（内置同步 / 启停 / 删除保护 / 路径穿越）
func TestAgentSkills(t *testing.T) {
	builtinDir := t.TempDir()
	writeSkillFixture(t, builtinDir)

	skills := ScanAgentSkills(builtinDir)
	if len(skills) != 1 || skills[0].Name != "alert-triage" {
		t.Fatalf("skill 扫描错误: %+v", skills)
	}

	data := t.TempDir()
	sdkDir := filepath.Join(data, "claude", "skills")
	store, err := NewAgentSkillStore(sdkDir, filepath.Join(data, "skills.json"), builtinDir)
	if err != nil {
		t.Fatal(err)
	}

	// 内置同步：文件应被复制进 SDK 发现目录，并标记为 builtin
	list := store.List()
	if len(list) != 1 || list[0].Name != "alert-triage" || !list[0].Builtin || !list[0].Enabled {
		t.Fatalf("内置同步结果不符: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(sdkDir, "alert-triage", "SKILL.md")); err != nil {
		t.Errorf("内置 SKILL.md 未同步到 SDK 目录: %v", err)
	}

	// 启用名单直接作为 options.skills 下发
	if names := store.EnabledNames(); len(names) != 1 || names[0] != "alert-triage" {
		t.Errorf("启用名单不符: %v", names)
	}
	if err := store.SetEnabled("alert-triage", false); err != nil {
		t.Fatal(err)
	}
	if names := store.EnabledNames(); len(names) != 0 {
		t.Errorf("停用后不应出现在启用名单: %v", names)
	}
	// 停用状态要能落盘重载
	reloaded, err := NewAgentSkillStore(sdkDir, filepath.Join(data, "skills.json"), builtinDir)
	if err != nil {
		t.Fatal(err)
	}
	if names := reloaded.EnabledNames(); len(names) != 0 {
		t.Errorf("停用状态未持久化: %v", names)
	}

	// 内置不可删、不可写（无人值守链路依赖，且重启会被同步回来）
	if err := store.Delete("alert-triage"); err == nil {
		t.Error("内置手册应拒绝删除")
	}
	if err := store.WriteFile("alert-triage", "SKILL.md", "x"); err == nil {
		t.Error("内置手册应拒绝写入")
	}

	// 用户 skill：可写、可读、可删
	if err := store.SaveUpload("my-skill", "SKILL.md", strings.NewReader("---\nname: my-skill\ndescription: 自建\n---\n正文\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadFile("my-skill", "SKILL.md"); err != nil || !strings.Contains(got, "自建") {
		t.Errorf("用户 skill 读取错误: %v / %q", err, got)
	}
	if err := store.Delete("my-skill"); err != nil {
		t.Errorf("用户 skill 应可删除: %v", err)
	}

	// 路径穿越与非法名
	if _, err := store.ReadFile("my-skill", "../../etc/passwd"); err == nil {
		t.Error("路径穿越应被拒绝")
	}
	for _, bad := range []string{"", ".", "..", "a/b", "x;rm"} {
		if err := validSkillName(bad); err == nil {
			t.Errorf("非法 skill 名应被拒绝: %q", bad)
		}
	}
}

// 升级清理只移除退役巡检 skill，保留用户手册和巡检历史 JSON，重复启动也应安全。
func TestAgentSkillsRetiredInspection(t *testing.T) {
	for _, syncBuiltins := range []bool{false, true} {
		t.Run(fmt.Sprintf("syncBuiltins=%t", syncBuiltins), func(t *testing.T) {
			data := t.TempDir()
			sdkDir := filepath.Join(data, "claude", "skills")
			for _, name := range []string{"env-inspection", "my-skill"} {
				dir := filepath.Join(sdkDir, name)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				content := fmt.Sprintf("---\nname: %s\ndescription: test\n---\n正文\n", name)
				if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"agent_inspection_findings.json", "agent_inspection_reports.json"} {
				if err := os.WriteFile(filepath.Join(data, name), []byte("[]"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			builtinDir := ""
			if syncBuiltins {
				builtinDir = t.TempDir()
				writeSkillFixture(t, builtinDir)
			}
			for i := 0; i < 2; i++ {
				store, err := NewAgentSkillStore(sdkDir, filepath.Join(data, "skills.json"), builtinDir)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(sdkDir, "env-inspection")); !os.IsNotExist(err) {
					t.Fatalf("巡检 skill 目录应被清理: %v", err)
				}
				for _, skill := range store.List() {
					if skill.Name == "env-inspection" {
						t.Fatal("巡检 skill 不应出现在 SDK 发现名单")
					}
				}
				if names := store.EnabledNames(); !strings.Contains(strings.Join(names, ","), "my-skill") {
					t.Fatalf("用户 skill 应保留启用: %v", names)
				}
			}
			for _, name := range []string{"agent_inspection_findings.json", "agent_inspection_reports.json"} {
				if content, err := os.ReadFile(filepath.Join(data, name)); err != nil || string(content) != "[]" {
					t.Fatalf("历史数据不应被修改 %s: %q, %v", name, content, err)
				}
			}
		})
	}
}

// 会话 kind：investigate 标记持久化与重载
func TestAgentSessionKind(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	s, err := NewAgentSessionStore(file)
	if err != nil {
		t.Fatal(err)
	}
	chat := s.Create("普通对话", "", "p1", "deepseek", "m", AgentEffortHigh)
	inv := s.Create("告警分诊：X", AgentSessionKindInvestigate, "p1", "deepseek", "m", AgentEffortHigh)
	if chat.Kind != "" || inv.Kind != AgentSessionKindInvestigate {
		t.Fatalf("kind 设置不符: %q / %q", chat.Kind, inv.Kind)
	}
	s2, err := NewAgentSessionStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Get(inv.ID); got == nil || got.Kind != AgentSessionKindInvestigate {
		t.Fatalf("重载后 kind 应保持: %+v", got)
	}
}

func TestStandaloneSessionCursorSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	anchor := time.Date(2026, 11, 26, 12, 0, 0, 987654321, time.UTC)
	next := anchor.Add(-time.Nanosecond)
	displayTime := anchor.Format(time.RFC3339)
	const sortKeyFormat = "2006-01-02T15:04:05.000000000Z"
	data := []*AgentSession{
		{ID: "s-z", UpdatedAt: displayTime, UpdatedAtSortKey: anchor.Format(sortKeyFormat)},
		{ID: "s-a", UpdatedAt: displayTime, UpdatedAtSortKey: next.Format(sortKeyFormat)},
		{ID: "s-legacy", UpdatedAt: displayTime},
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	sessions, err := NewAgentSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first, hasMore, err := sessions.ListPage(store.SessionListFilter{Limit: 1})
	if err != nil || !hasMore || len(first) != 1 || first[0].ID != "s-z" {
		t.Fatalf("page 1 after restart = (%+v, %v, %v), want s-z and another page", first, hasMore, err)
	}
	after, hasMore, err := sessions.ListPage(store.SessionListFilter{Before: &anchor, BeforeID: "s-z", Limit: 2})
	if err != nil || hasMore || len(after) != 2 || after[0].ID != "s-a" || after[1].ID != "s-legacy" {
		t.Fatalf("page after retained cursor = (%+v, %v, %v), want s-a and s-legacy", after, hasMore, err)
	}
	if after[0].UpdatedAtSortKey != next.Format(sortKeyFormat) || after[1].UpdatedAtSortKey != anchor.Truncate(time.Second).Format(sortKeyFormat) {
		t.Fatalf("unexpected sort keys: %q and %q", after[0].UpdatedAtSortKey, after[1].UpdatedAtSortKey)
	}
}

// investigate 会话的「深入追问」轮：done 后把当轮 AI 结论回写关联报告的跟进记录；
// 首轮分诊（报告尚未关联 session）与人工会话不写
func TestAgentChatFollowUpSync(t *testing.T) {
	sidecar := newMockSidecar(t, "test-token", func(map[string]any) {})
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	// 报告存储 + 全局执行器（测试后恢复）
	reports := newTestReportStore(t)
	oldInvest := AgentInvest
	AgentInvest = NewAgentInvestigator(&AgentService{}, reports, time.Hour, 0)
	t.Cleanup(func() { AgentInvest = oldInvest })

	// 首轮分诊（investigate 会话）：无任何报告关联该 session → 不写跟进
	if _, err := collectEvents(s, &AgentChatRequest{Message: "告警分诊：X", Kind: AgentSessionKindInvestigate, ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	sessionID := s.Sessions.List()[0].ID
	if got := reports.List("", 0); len(got) != 0 {
		t.Fatalf("无报告时不应产生跟进: %d", len(got))
	}

	// 模拟分诊完成：报告关联该会话
	r := startTestReport(t, reports, "fp1", "2026-08-19T01:00:00Z")
	if err := reports.Complete(r.ID, sessionID, "P", "m", "high", "## 报告", 1, 2, 0.01); err != nil {
		t.Fatal(err)
	}

	// 深入追问轮：同一会话续聊 → 当轮结论回写报告跟进记录
	if _, err := collectEvents(s, &AgentChatRequest{SessionID: sessionID, Message: "按建议重启后呢？", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	got := reports.Get(r.ID)
	if len(got.FollowUps) != 1 || !strings.Contains(got.FollowUps[0].Text, "内存超限") {
		t.Fatalf("追问结论应回写报告: %+v", got.FollowUps)
	}

	// 人工会话（kind 空）：即使某报告关联其 session，也不回写
	if _, err := collectEvents(s, &AgentChatRequest{Message: "普通问题", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	var humanSession string
	for _, sess := range s.Sessions.List() {
		if sess.Kind != AgentSessionKindInvestigate {
			humanSession = sess.ID
		}
	}
	if humanSession == "" {
		t.Fatal("应存在人工会话")
	}
	r2 := startTestReport(t, reports, "fp2", "2026-08-19T02:00:00Z")
	if err := reports.Complete(r2.ID, humanSession, "P", "m", "high", "## 报告2", 1, 2, 0.01); err != nil {
		t.Fatal(err)
	}
	if _, err := collectEvents(s, &AgentChatRequest{SessionID: humanSession, Message: "再问", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	if got := reports.Get(r2.ID); len(got.FollowUps) != 0 {
		t.Fatalf("人工会话不应回写跟进: %+v", got.FollowUps)
	}
}

// ! 前缀 Shell 直通命令：未配置 Provider 时仍可正常发起并拉取工作区历史
func TestAgentChatShellModeWithoutProvider(t *testing.T) {
	var gotPayload map[string]any
	var gotMessagesQuery string
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat" {
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: init\ndata: {\"sdk_session_id\":\"\",\"session_id\":\"x\"}\n\n")
			fmt.Fprint(w, "event: tool_call_start\ndata: {\"id\":\"sh-1\",\"name\":\"Bash\",\"input\":{\"command\":\"ls -la\",\"_shell_mode\":true}}\n\n")
			fmt.Fprint(w, "event: tool_call_result\ndata: {\"tool_use_id\":\"sh-1\",\"is_error\":false,\"preview\":\"total 0\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"usage\":{\"input_tokens\":0,\"output_tokens\":0},\"total_cost_usd\":0}\n\n")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			gotMessagesQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"messages":[{"role":"user","text":"! ls -la","tools":[]}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer sidecar.Close()

	s := setupChatTestService(t, sidecar.URL)
	// 不创建任何 Provider，直接发送 ! 命令
	events, err := collectEvents(s, &AgentChatRequest{Message: "! ls -la"})
	if err != nil {
		t.Fatalf("! 命令在无 Provider 时不应失败: %v", err)
	}
	if len(events["tool_call_start"]) != 1 || len(events["done"]) != 1 {
		t.Fatalf("事件流不完整: %v", events)
	}
	if gotPayload["message"] != "! ls -la" {
		t.Fatalf("sidecar 收到的 message 错误: %v", gotPayload["message"])
	}
	sess := s.Sessions.List()[0]
	msgs, err := s.SessionMessages(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("SessionMessages 失败: %v", err)
	}
	if !strings.Contains(string(msgs), "! ls -la") || !strings.Contains(gotMessagesQuery, "workspace_id=") {
		t.Fatalf("无 SdkSessionID 时也应通过 workspace_id 拉取 Shell 历史: msgs=%s query=%s", string(msgs), gotMessagesQuery)
	}
}

func TestLiveTurnToolInputDeltaCoalesce(t *testing.T) {
	turn := &LiveTurn{
		sessionID: "sess-delta",
		title:     "write a file",
		startedAt: time.Now(),
		subs:      map[int]chan TurnEvent{},
		pending:   map[string]string{},
	}
	defer turn.finish()

	turn.publish("tool_input_delta", json.RawMessage(`{"tool_use_id":"tu-1","name":"Write","file_path":"report.md","content":"# Title"}`))
	turn.publish("tool_input_delta", json.RawMessage(`{"tool_use_id":"tu-1","name":"Write","file_path":"report.md","content":"# Title\nBody"}`))
	turn.publish("tool_input_delta", json.RawMessage(`{"tool_use_id":"tu-2","name":"Write","file_path":"other.md","content":"second"}`))

	replay, _, unsub := turn.Subscribe()
	defer unsub()
	var deltaCount int
	var firstData string
	for _, ev := range replay {
		if ev.Event == "tool_input_delta" {
			deltaCount++
			if deltaCount == 1 {
				firstData = string(ev.Data)
			}
		}
	}
	if deltaCount != 2 {
		t.Fatalf("相邻相同 tool_use_id 的 tool_input_delta 应原地合并为 1 帧（总计 2 帧），实际: %d", deltaCount)
	}
	if !strings.Contains(firstData, `\nBody`) {
		t.Fatalf("合并后应保留最新快照内容: %s", firstData)
	}
}

func TestAgentChatScheduleFieldsPassthroughAndJsonIgnore(t *testing.T) {
	// 1. 外部 JSON 不得伪造 MaxTurns / SystemPromptExtra / ScheduleNotifyToken / RemediationRunToken
	rawJSON := `{"message":"hello","max_turns":99,"system_prompt_extra":"evil","schedule_notify_token":"forged","remediation_run_token":"forged-rem"}`
	var parsed AgentChatRequest
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.MaxTurns != 0 || parsed.SystemPromptExtra != "" || parsed.ScheduleNotifyToken != "" || parsed.RemediationRunToken != "" {
		t.Fatalf("json:\"-\" fields must not unmarshal from external JSON: %+v", parsed)
	}

	// 2. Go 内部设置后，Chat() 应透传到 sidecar payload
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	_, err := collectEvents(s, &AgentChatRequest{
		Message:             "定时巡检测试",
		Kind:                AgentSessionKindSchedule,
		ProviderID:          p.ID,
		ModelID:             "deepseek-v4-pro",
		Effort:              AgentEffortHigh,
		MaxTurns:            12,
		SystemPromptExtra:   "schedule prompt extra",
		ScheduleNotifyToken: "snt-tok-123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPayload["max_turns"] != float64(12) || gotPayload["system_prompt_extra"] != "schedule prompt extra" || gotPayload["schedule_notify_token"] != "snt-tok-123" {
		t.Fatalf("schedule payload fields not forwarded: %+v", gotPayload)
	}
}

func TestAgentChatContextUsageAndCacheTokensPersistence(t *testing.T) {
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat" {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: init\ndata: {\"sdk_session_id\":\"pi:sdk-ctx-1\",\"session_id\":\"x\"}\n\n")
			fmt.Fprint(w, "event: context_usage\ndata: {\"input_tokens\":1000,\"cache_read_input_tokens\":10000,\"cache_creation_input_tokens\":500,\"output_tokens\":200,\"total_context_tokens\":11700,\"context_window\":200000,\"percentage\":5.9,\"source\":\"stream_usage\"}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"text\":\"诊断完成\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"usage\":{\"input_tokens\":1200,\"cache_read_input_tokens\":28000,\"cache_creation_input_tokens\":1500,\"output_tokens\":420},\"context_usage\":{\"input_tokens\":1200,\"cache_read_input_tokens\":28000,\"cache_creation_input_tokens\":1500,\"output_tokens\":420,\"total_context_tokens\":31120,\"context_window\":200000,\"auto_compact_threshold\":167000,\"percentage\":15.6,\"source\":\"sdk_context_usage\"},\"total_cost_usd\":0.025,\"duration_api_ms\":2500,\"ttft_ms\":400,\"decode_duration_ms\":2000,\"tokens_per_sec\":210.0}\n\n")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer sidecar.Close()

	s := setupChatTestService(t, sidecar.URL)
	s.LLMRouter = nil // 本用例验证非 LLMRouter 回退路径的 done.usage 与 context_usage 持久化
	p, err := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-ctx"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	}); err != nil {
		t.Fatal(err)
	}

	events, err := collectEvents(s, &AgentChatRequest{Message: "检查上下文与缓存统计", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if len(events["context_usage"]) != 1 || len(events["done"]) != 1 {
		t.Fatalf("expected context_usage + done events, got %+v", events)
	}
	if !strings.Contains(string(events["done"][0]), `"tokens_per_sec":210.0`) {
		t.Fatalf("done event should preserve tokens_per_sec: %s", string(events["done"][0]))
	}

	sessions := s.Sessions.List()
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	sess := sessions[0]
	// TotalInputTokens must include input + cache_read + cache_creation = 1200 + 28000 + 1500 = 30700
	if sess.TotalInputTokens != 30700 || sess.TotalOutputTokens != 420 {
		t.Fatalf("unexpected token totals: in=%d out=%d", sess.TotalInputTokens, sess.TotalOutputTokens)
	}
	if sess.LastContextTokens != 31120 || sess.LastContextWindow != 200000 || !strings.Contains(string(sess.LastContextUsage), `"auto_compact_threshold":167000`) {
		t.Fatalf("unexpected persisted context snapshot: %+v", sess)
	}

	// Reload from JSON file and verify context snapshot persists
	reloaded, err := NewAgentSessionStore(s.Sessions.filePath)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.Get(sess.ID)
	if got == nil || got.LastContextTokens != 31120 || got.LastContextWindow != 200000 {
		t.Fatalf("context snapshot lost after reload: %+v", got)
	}
	var reloadedCtx map[string]any
	if err := json.Unmarshal(got.LastContextUsage, &reloadedCtx); err != nil || reloadedCtx["source"] != "sdk_context_usage" || reloadedCtx["total_context_tokens"] != float64(31120) {
		t.Fatalf("unexpected reloaded LastContextUsage: %s, err=%v", string(got.LastContextUsage), err)
	}

	// Zero-token context_usage / done events must NOT overwrite a previously persisted positive LastContextTokens
	zeroSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: init\ndata: {\"sdk_session_id\":\"pi:sdk-ctx-1\",\"session_id\":\"x\"}\n\n")
			fmt.Fprint(w, "event: context_usage\ndata: {\"input_tokens\":0,\"output_tokens\":0,\"total_context_tokens\":0,\"context_window\":200000,\"source\":\"compact_boundary\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"usage\":{\"input_tokens\":0,\"output_tokens\":0},\"context_usage\":{\"total_context_tokens\":0,\"context_window\":200000}}\n\n")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer zeroSidecar.Close()
	s.cfg.SidecarURL = zeroSidecar.URL
	if _, err := collectEvents(s, &AgentChatRequest{SessionID: sess.ID, Message: "空快照不覆盖", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatalf("zero snapshot Chat failed: %v", err)
	}
	afterZero := s.Sessions.Get(sess.ID)
	if afterZero == nil || afterZero.LastContextTokens != 31120 {
		t.Fatalf("zero-token snapshot clobbered LastContextTokens: got %+v, want 31120", afterZero)
	}
}

func TestAgentChatDeduplicatesSidecarStepUsageAndSessionMessagesUserID(t *testing.T) {
	var gotMessagesQuery string
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: init\ndata: {\"sdk_session_id\":\"pi:sdk-u1\",\"session_id\":\"x\"}\n\n")
			fmt.Fprint(w, "event: step_usage\ndata: {\"input_tokens\":100,\"output_tokens\":20,\"source\":\"sidecar\"}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"text\":\"ok\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"usage\":{\"input_tokens\":100,\"output_tokens\":20}}\n\n")
		case r.Method == http.MethodGet && r.URL.Path == "/session/pi:sdk-u1/messages":
			gotMessagesQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"messages":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sidecar.Close()

	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	// 1. LLMRouter enabled: sidecar step_usage must be dropped to avoid 2x double counting
	evWithRouter, err := collectEvents(s, &AgentChatRequest{
		Message:     "排查一下",
		OwnerUserID: "u-alice",
		ProviderID:  p.ID,
		ModelID:     "deepseek-v4-pro",
		Effort:      AgentEffortHigh,
	})
	if err != nil {
		t.Fatalf("Chat with LLMRouter failed: %v", err)
	}
	if len(evWithRouter["step_usage"]) != 0 {
		t.Fatalf("expected sidecar step_usage dropped when LLMRouter is active, got %d", len(evWithRouter["step_usage"]))
	}

	// Verify SessionMessages carries user_id alongside workspace_id
	sess := s.Sessions.List()[0]
	if _, err := s.SessionMessages(context.Background(), sess.ID); err != nil {
		t.Fatalf("SessionMessages failed: %v", err)
	}
	if !strings.Contains(gotMessagesQuery, "workspace_id="+sess.WorkspaceID) || !strings.Contains(gotMessagesQuery, "user_id=u-alice") {
		t.Fatalf("SessionMessages query must include workspace_id and user_id, got %q", gotMessagesQuery)
	}

	// 2. LLMRouter nil: sidecar step_usage is preserved for compatibility
	savedRouter := s.LLMRouter
	s.LLMRouter = nil
	defer func() { s.LLMRouter = savedRouter }()
	evNoRouter, err := collectEvents(s, &AgentChatRequest{
		SessionID:   sess.ID,
		Message:     "继续排查",
		OwnerUserID: "u-alice",
		ProviderID:  p.ID,
		ModelID:     "deepseek-v4-pro",
		Effort:      AgentEffortHigh,
	})
	if err != nil {
		t.Fatalf("Chat without LLMRouter failed: %v", err)
	}
	if len(evNoRouter["step_usage"]) != 1 {
		t.Fatalf("expected sidecar step_usage preserved when LLMRouter is nil, got %d", len(evNoRouter["step_usage"]))
	}
}
