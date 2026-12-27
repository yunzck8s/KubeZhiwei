package controller

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// stubSidecar 慢速吐 SSE 的桩 sidecar，并记录 /chat 连接何时断开、是否收到过 DELETE /session/:id。
// 「回合脱离 HTTP 请求存活」这条链路的关键就在这两件事上。
type stubSidecar struct {
	mu       sync.Mutex
	deleted  []string
	chatGone bool // /chat 的响应写失败过（= Go 侧把上游连接断了）
	abort    chan struct{}
	steps    int
}

func newStubSidecar(t *testing.T, steps int) (*httptest.Server, *stubSidecar) {
	t.Helper()
	st := &stubSidecar{abort: make(chan struct{}), steps: steps}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/") {
			st.mu.Lock()
			st.deleted = append(st.deleted, strings.TrimPrefix(r.URL.Path, "/session/"))
			first := len(st.deleted) == 1
			st.mu.Unlock()
			if first {
				close(st.abort)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		if r.URL.Path != "/chat" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		emit := func(ev string, data any) bool {
			b, _ := json.Marshal(data)
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b); err != nil {
				st.mu.Lock()
				st.chatGone = true
				st.mu.Unlock()
				return false
			}
			fl.Flush()
			return true
		}
		emit("init", map[string]string{"sdk_session_id": "pi:sdk-1"})
		for i := 0; i < st.steps; i++ {
			select {
			case <-st.abort:
				return
			case <-r.Context().Done():
				st.mu.Lock()
				st.chatGone = true
				st.mu.Unlock()
				return
			case <-time.After(40 * time.Millisecond):
			}
			// 逐 token 吐，顺带验证缓冲合帧
			for _, tok := range []string{"步骤", fmt.Sprint(i), "完成。"} {
				if !emit("message_delta", map[string]any{"text": tok, "parent_id": nil}) {
					return
				}
			}
			emit("tool_call_start", map[string]any{"id": fmt.Sprintf("t%d", i), "name": "Bash", "input": map[string]string{"command": "echo"}})
			emit("tool_call_result", map[string]any{"tool_use_id": fmt.Sprintf("t%d", i), "is_error": false, "preview": "ok"})
		}
		emit("done", map[string]any{"num_turns": 3, "duration_ms": 1200})
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func (s *stubSidecar) deletedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deleted...)
}

func (s *stubSidecar) upstreamDropped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatGone
}

// setupTurnRouter 装配真实的对话路由 + 一个可用的 provider
func setupTurnRouter(t *testing.T, sidecarURL string) (*gin.Engine, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.AgentConfig{
		Enabled:             true,
		SidecarURL:          sidecarURL,
		ProvidersFile:       filepath.Join(dir, "providers.json"),
		SessionsFile:        filepath.Join(dir, "sessions.json"),
		AuditFile:           filepath.Join(dir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(dir, "sidecar.json"),
		SkillsStateFile:     filepath.Join(dir, "skills.json"),
		SkillsDir:           filepath.Join(dir, "skills"),
	}
	service.InitAgentService(cfg)
	t.Cleanup(func() { service.Agent = nil; service.Turns = nil })

	prov, err := service.Agent.Providers.Create(service.AgentProvider{
		Name: "stub", Template: service.AgentTemplateCustom, BaseURL: "http://127.0.0.1:1/v1", AuthStyle: "api_key", APIKey: "k",
		Enabled: true, Models: []service.AgentModel{{ID: "m1", Label: "m1", ContextWindow: 200000, EffortLevels: []string{"high"}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/agent/chat", Agent.Chat)
	r.GET("/api/agent/chat/attach", Agent.AttachChat)
	r.POST("/api/agent/chat/stop", Agent.StopChat)
	r.GET("/api/agent/chat/running", Agent.ListRunningTurns)
	return r, prov.ID
}

// readSSE 读取 SSE 事件名序列，直到 stop 触发或流关闭。
// stop 触发时读取协程仍阻塞在 ReadString 上、还会继续追加，所以返回的是加锁快照
func readSSE(t *testing.T, body *bufio.Reader, stop <-chan struct{}) []string {
	t.Helper()
	var mu sync.Mutex
	out := []string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			line, err := body.ReadString('\n')
			if strings.HasPrefix(line, "event: ") {
				mu.Lock()
				out = append(out, strings.TrimSpace(strings.TrimPrefix(line, "event: ")))
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-stop:
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), out...)
}

// 客户端断开不再杀回合；重接能从头全量重放；停止才真的通知 sidecar
func TestChatTurnSurvivesDisconnectAndAttachReplays(t *testing.T) {
	sc, stub := newStubSidecar(t, 12)
	r, providerID := setupTurnRouter(t, sc.URL)
	srv := httptest.NewServer(r)
	defer srv.Close()

	// 1) 起一轮，读几个事件就断开（等同用户切到别的页面）
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/agent/chat",
		strings.NewReader(`{"message":"排查一下","provider_id":"`+providerID+`","model_id":"m1","effort":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	var seen strings.Builder
	var sessionID string
	for sessionID == "" {
		line, err := br.ReadString('\n')
		if line != "" {
			seen.WriteString(line)
		}
		if err != nil {
			t.Fatalf("读首批事件失败: %v，已读到:\n%s", err, seen.String())
		}
		if strings.HasPrefix(line, "data: ") {
			var d struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d) == nil && d.SessionID != "" {
				sessionID = d.SessionID
			}
		}
	}
	cancel()
	resp.Body.Close()

	// 2) 回合必须还活着：running 里看得到，且上游 /chat 连接没被断
	deadline := time.Now().Add(3 * time.Second)
	var running []map[string]any
	for time.Now().Before(deadline) {
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/agent/chat/running", nil))
		var env struct {
			Data []map[string]any `json:"data"`
		}
		if json.Unmarshal(rr.Body.Bytes(), &env) == nil && len(env.Data) == 1 {
			running = env.Data
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(running) != 1 || running[0]["session_id"] != sessionID {
		t.Fatalf("断开后回合应仍在运行，实际 running=%v", running)
	}
	if stub.upstreamDropped() {
		t.Fatal("客户端断开把 Go→sidecar 的上游连接也带断了（回合被杀）")
	}
	if ids := stub.deletedIDs(); len(ids) != 0 {
		t.Fatalf("断开不应通知 sidecar 终止会话，实际 %v", ids)
	}

	// 3) 重接：必须从回合起点全量重放（第一个事件是 turn_start）
	areq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/agent/chat/attach?session_id="+sessionID, nil)
	aresp, err := http.DefaultClient.Do(areq)
	if err != nil {
		t.Fatal(err)
	}
	defer aresp.Body.Close()
	abr := bufio.NewReader(aresp.Body)
	stop := make(chan struct{})
	time.AfterFunc(400*time.Millisecond, func() { close(stop) })
	events := readSSE(t, abr, stop)
	if len(events) == 0 || events[0] != "turn_start" {
		t.Fatalf("重接首个事件应为 turn_start，实际 %v", events)
	}
	if !contains(events, "resolved") || !contains(events, "tool_call_start") {
		t.Fatalf("重接未拿到断开前已发生的事件: %v", events)
	}
	// 4) 停止：通知 sidecar 且回合下线（携带权威 turn_id）
	activeTID := ""
	if lt := service.Turns.Get(sessionID); lt != nil {
		activeTID = lt.TurnID()
	}
	rr := httptest.NewRecorder()
	sreq := httptest.NewRequest(http.MethodPost, "/api/agent/chat/stop",
		strings.NewReader(`{"session_id":"`+sessionID+`","turn_id":"`+activeTID+`"}`))
	sreq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rr, sreq)
	if rr.Code != http.StatusOK {
		t.Fatalf("停止失败: %d %s", rr.Code, rr.Body.String())
	}
	if ids := stub.deletedIDs(); len(ids) != 1 || ids[0] != sessionID {
		t.Fatalf("停止应通知 sidecar 终止会话，实际 %v", ids)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/agent/chat/running", nil))
		var env struct {
			Data []map[string]any `json:"data"`
		}
		if json.Unmarshal(rr.Body.Bytes(), &env) == nil && len(env.Data) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("停止后回合仍在 running 列表里")
}

func TestMissingReplayTerminal(t *testing.T) {
	backlog := []service.TurnEvent{{Event: "turn_start"}, {Event: "message_delta"}}
	if missingReplayTerminal(backlog) {
		t.Fatal("普通断线不应按截断回放处理")
	}
	backlog = append(backlog, service.TurnEvent{Event: "buffer_overflow"})
	if !missingReplayTerminal(backlog) {
		t.Fatal("缺少终态的截断回放应转到会话历史")
	}
	for _, terminal := range []string{"done", "error", "stopped", "max_turns_paused", "quota_exhausted"} {
		if missingReplayTerminal(append(backlog, service.TurnEvent{Event: terminal})) {
			t.Errorf("不应覆盖已有终态 %s", terminal)
		}
	}
}

// 没有活动回合时 attach 回 404（前端据此回落冷加载历史）
func TestAttachWithoutLiveTurnIs404(t *testing.T) {
	sc, _ := newStubSidecar(t, 1)
	r, _ := setupTurnRouter(t, sc.URL)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/agent/chat/attach?session_id=s-nope", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("无活动回合应 404，实际 %d %s", rr.Code, rr.Body.String())
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// 回合结束后重接：拿到的是**合过帧**的缓冲（连续 token 折成一条），而不是几万条逐 token 事件。
// 实时扇出仍是逐条——两者刻意不同，所以这条只在回合结束后验证。
func TestAttachAfterTurnEndReplaysMergedBuffer(t *testing.T) {
	sc, _ := newStubSidecar(t, 3)
	r, providerID := setupTurnRouter(t, sc.URL)
	srv := httptest.NewServer(r)
	defer srv.Close()

	// 起一轮并读到底（回合自然跑完）
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/agent/chat",
		strings.NewReader(`{"message":"排查","provider_id":"`+providerID+`","model_id":"m1","effort":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if strings.HasPrefix(line, "data: ") {
			var d struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d) == nil && d.SessionID != "" && sessionID == "" {
				sessionID = d.SessionID
			}
		}
		if err != nil {
			break
		}
	}
	resp.Body.Close()
	if sessionID == "" {
		t.Fatal("没拿到 session_id")
	}

	// 回合已结束但仍在保留期：attach 只吐 backlog 后立刻关闭
	aresp, err := http.DefaultClient.Get(srv.URL + "/api/agent/chat/attach?session_id=" + sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer aresp.Body.Close()
	events := readSSE(t, bufio.NewReader(aresp.Body), make(chan struct{}))

	deltas, tools := 0, 0
	for _, e := range events {
		switch e {
		case "message_delta":
			deltas++
		case "tool_call_start":
			tools++
		}
	}
	if tools != 3 {
		t.Fatalf("回放里应有 3 次工具调用，实际 %d（%v）", tools, events)
	}
	// 桩每轮吐 3 个 token，合帧后每轮应只剩 1 条
	if deltas != 3 {
		t.Fatalf("文本增量未合帧：%d 条 message_delta（每轮 3 个 token × 3 轮，合帧后应为 3）", deltas)
	}
	if !contains(events, "done") {
		t.Fatalf("回放应含终态 done：%v", events)
	}
}

// 重放的事件必须带**原始**发生时刻，而不是重放这一刻。
// 前端的「已耗时」以它为锚点：没有这条，切走 5 分钟回来会把跑了 5 分钟的一步显示成「· 0s」。
func TestReplayCarriesOriginalTimestamps(t *testing.T) {
	sc, _ := newStubSidecar(t, 3)
	r, providerID := setupTurnRouter(t, sc.URL)
	srv := httptest.NewServer(r)
	defer srv.Close()

	started := time.Now().UnixMilli()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/agent/chat",
		strings.NewReader(`{"message":"排查","provider_id":"`+providerID+`","model_id":"m1","effort":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if strings.HasPrefix(line, "data: ") && sessionID == "" {
			var d struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d) == nil {
				sessionID = d.SessionID
			}
		}
		if err != nil {
			break
		}
	}
	resp.Body.Close()
	ended := time.Now().UnixMilli()

	// 隔开一段再重接，让「原始时刻」与「重放时刻」明显可分
	time.Sleep(150 * time.Millisecond)

	aresp, err := http.DefaultClient.Get(srv.URL + "/api/agent/chat/attach?session_id=" + sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer aresp.Body.Close()
	var ids []int64
	abr := bufio.NewReader(aresp.Body)
	for {
		line, err := abr.ReadString('\n')
		if strings.HasPrefix(line, "id: ") {
			var v int64
			if _, e := fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), "%d", &v); e == nil {
				ids = append(ids, v)
			}
		}
		if err != nil {
			break
		}
	}
	if len(ids) < 4 {
		t.Fatalf("重放事件应各带一个 id 行，只拿到 %d 个", len(ids))
	}
	replayAt := time.Now().UnixMilli()
	for i, id := range ids {
		if id < started || id > ended {
			t.Fatalf("第 %d 个 id=%d 不在回合实际发生的区间 [%d,%d] 内（像是重放时刻而非原始时刻）", i, id, started, ended)
		}
		if i > 0 && id < ids[i-1] {
			t.Fatalf("id 非单调：第 %d 个 %d < 前一个 %d", i, id, ids[i-1])
		}
	}
	if replayAt-ids[len(ids)-1] < 100 {
		t.Fatalf("末条事件的 id 距重放时刻只有 %dms，看不出它保留了原始时刻", replayAt-ids[len(ids)-1])
	}
}

func TestAgentProviderCreateCustomUnnamedAndEditFetchModels(t *testing.T) {
	var gotAPIKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-6","display_name":"Claude Sonnet 4.6"}]}`))
	}))
	t.Cleanup(upstream.Close)

	r, _ := setupTurnRouter(t, "http://127.0.0.1:1")
	r.POST("/api/agent/providers", Agent.CreateProvider)
	r.POST("/api/agent/providers/fetch-models", Agent.FetchProviderModels)

	// 1. 新建自定义供应商且省略名称（前端「名称（可选）」留空），应自动回填「自定义供应商」并创建成功
	createBody := fmt.Sprintf(`{"template":"custom","logo":"claude","api_key":"sk-secret-edit-key","base_url":%q,"auth_style":"api_key","models":[{"id":"m-init","label":"Init","context_window":131072,"effort_levels":["low","high"]}]}`, upstream.URL)
	wCreate := httptest.NewRecorder()
	reqCreate, _ := http.NewRequest(http.MethodPost, "/api/agent/providers", strings.NewReader(createBody))
	reqCreate.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("省略名称新建自定义供应商应返回 200，实际 %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var createdResp struct {
		Data service.AgentProvider `json:"data"`
	}
	if err := json.Unmarshal(wCreate.Body.Bytes(), &createdResp); err != nil {
		t.Fatal(err)
	}
	if createdResp.Data.Name != "自定义供应商" || createdResp.Data.Logo != "claude" {
		t.Fatalf("自定义供应商回填字段不符: %+v", createdResp.Data)
	}

	// 2. 编辑该供应商时接口密钥留空，点击「获取模型列表」应凭 id 复用已落盘密钥拉取成功
	fetchBody := fmt.Sprintf(`{"id":%q,"template":"custom","base_url":%q,"auth_style":"api_key","api_key":""}`, createdResp.Data.ID, upstream.URL)
	wFetch := httptest.NewRecorder()
	reqFetch, _ := http.NewRequest(http.MethodPost, "/api/agent/providers/fetch-models", strings.NewReader(fetchBody))
	reqFetch.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wFetch, reqFetch)
	if wFetch.Code != http.StatusOK {
		t.Fatalf("编辑模式留空密钥拉取模型应返回 200，实际 %d: %s", wFetch.Code, wFetch.Body.String())
	}
	if gotAPIKey != "sk-secret-edit-key" {
		t.Fatalf("上游应收到已落盘的真实 x-api-key，实际: %q", gotAPIKey)
	}
}

func TestConfirmTool_PreservesEmptyAnswersMap(t *testing.T) {
	var receivedBody map[string]json.RawMessage
	var gotPath string
	release := make(chan struct{})
	defer close(release)
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:ask-1\"}\n\n"))
			_, _ = w.Write([]byte("event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu-1\",\"name\":\"AskUserQuestion\"}\n\n"))
			_, _ = w.Write([]byte("event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu-2\",\"name\":\"Bash\"}\n\n"))
			fl.Flush()
			<-release
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm"):
			gotPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&receivedBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(sidecar.Close)

	r, provID := setupTurnRouter(t, sidecar.URL)
	r.POST("/api/agent/chat/confirm", Agent.ConfirmTool)
	sess := service.Agent.Sessions.Create("", provID, "m1", "", "", "")
	turn, err := service.Turns.Start(&service.AgentChatRequest{SessionID: sess.ID, Message: "ask", ProviderID: provID, ModelID: "m1"}, "ask")
	if err != nil {
		t.Fatal(err)
	}
	// defer 释放侧车后，等回合完成会话和审计写入，再由 setupTurnRouter 清理临时目录。
	t.Cleanup(func() {
		_, events, unsubscribe := turn.Subscribe()
		defer unsubscribe()
		timeout := time.After(5 * time.Second)
		for events != nil {
			select {
			case _, ok := <-events:
				if !ok {
					return
				}
			case <-timeout:
				t.Fatal("确认后回合未结束")
			}
		}
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, f1, _ := service.Turns.LookupPendingTool(sess.ID, "tu-1"); f1 {
			if _, _, f2, _ := service.Turns.LookupPendingTool(sess.ID, "tu-2"); f2 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	tid := turn.TurnID()

	// 1. 显式传 answers: {}（跳过 AskUserQuestion）必须作为空 JSON 对象透传到 Sidecar，而非被省略为 nil
	w1 := httptest.NewRecorder()
	req1, _ := http.NewRequest(http.MethodPost, "/api/agent/chat/confirm", strings.NewReader(
		fmt.Sprintf(`{"session_id":%q,"turn_id":%q,"tool_use_id":"tu-1","decision":"allow","answers":{}}`, sess.ID, tid),
	))
	req1.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("confirm with empty answers {} failed: %d %s", w1.Code, w1.Body.String())
	}
	if gotPath != "/session/"+sess.ID+"/confirm" {
		t.Fatalf("unexpected sidecar confirm path: %q", gotPath)
	}
	if raw, ok := receivedBody["answers"]; !ok || string(raw) != "{}" {
		t.Fatalf("expected answers={} forwarded to sidecar, got ok=%v raw=%q", ok, string(raw))
	}

	// 2. 未传 answers（普通审批或 ExitPlanMode）不应平白注入 answers 字段
	receivedBody = nil
	w2 := httptest.NewRecorder()
	req2, _ := http.NewRequest(http.MethodPost, "/api/agent/chat/confirm", strings.NewReader(
		fmt.Sprintf(`{"session_id":%q,"turn_id":%q,"tool_use_id":"tu-2","decision":"allow"}`, sess.ID, tid),
	))
	req2.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("confirm without answers failed: %d %s", w2.Code, w2.Body.String())
	}
	if raw, ok := receivedBody["answers"]; ok && string(raw) != "null" {
		t.Fatalf("expected answers omitted when not sent, got %q", string(raw))
	}
}

func TestSSEShutdownReleasesHTTPServerBeforeAuditDrain(t *testing.T) {
	service.ResetStreamShutdownForTest()
	t.Cleanup(service.ResetStreamShutdownForTest)

	sidecar, _ := newStubSidecar(t, 40)
	r, provID := setupTurnRouter(t, sidecar.URL)
	srv := httptest.NewServer(r)
	defer srv.Close()

	body := fmt.Sprintf(`{"message":"long stream","provider_id":%q,"model_id":"m1","effort":"high"}`, provID)
	resp, err := http.Post(srv.URL+"/api/agent/chat", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/agent/chat failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	gotInit := make(chan struct{})
	go func() {
		for {
			line, rerr := reader.ReadString('\n')
			if strings.Contains(line, "event: init") {
				close(gotInit)
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	select {
	case <-gotInit:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE init event")
	}

	// Simulate main.go shutdown sequence: BeginStreamShutdown unblocks active SSE handlers immediately
	// so http.Server.Shutdown finishes well inside its budget and leaves full budget for audit drain.
	service.BeginStreamShutdown()
	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := srv.Config.Shutdown(shutCtx); err != nil {
		t.Fatalf("http server shutdown blocked on active SSE: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("expected fast SSE release on BeginStreamShutdown, took %v", elapsed)
	}
}

func TestStopChatTurnIDAndSidecarSettingsClaudeRejected(t *testing.T) {
	var mu sync.Mutex
	var deleteQueries []string
	abortCh := make(chan struct{})
	var abortOnce sync.Once
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/session/") {
			mu.Lock()
			deleteQueries = append(deleteQueries, r.URL.RawQuery)
			mu.Unlock()
			abortOnce.Do(func() { close(abortCh) })
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/chat" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:turn-ctrl-1\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-abortCh:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		abortOnce.Do(func() { close(abortCh) })
		sidecar.Close()
	}()

	r, provID := setupTurnRouter(t, sidecar.URL)
	r.PUT("/api/agent/sidecar-settings", Agent.UpdateSidecarSettings)

	// 1. PUT harness_engine=claude must return 409 Conflict (no save-success illusion)
	wSet := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPut, "/api/agent/sidecar-settings", strings.NewReader(`{"harness_engine":"claude"}`))
	setReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wSet, setReq)
	if wSet.Code != http.StatusConflict || !strings.Contains(wSet.Body.String(), "harness_engine_locked") {
		t.Fatalf("expected 409 harness_engine_locked, got %d %s", wSet.Code, wSet.Body.String())
	}

	// 2. Start a real turn via Turns.Start so it has a deterministic active turn_id
	sess := service.Agent.Sessions.Create("Stop TurnID Test", "", provID, "stub", "m1", "high")
	turn, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:  sess.ID,
		Message:    "hold",
		ProviderID: provID,
		ModelID:    "m1",
		Effort:     "high",
	}, "Stop TurnID Test")
	if err != nil {
		t.Fatalf("Turns.Start failed: %v", err)
	}
	activeTurnID := turn.TurnID()
	time.Sleep(30 * time.Millisecond)

	// 3. Stale turn_id via JSON body returns 409 and does NOT hit DELETE /session/:id
	wStale := httptest.NewRecorder()
	staleReq := httptest.NewRequest(http.MethodPost, "/api/agent/chat/stop",
		strings.NewReader(`{"session_id":"`+sess.ID+`","turn_id":"stale-turn-id"}`))
	staleReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wStale, staleReq)
	if wStale.Code != http.StatusConflict || !strings.Contains(wStale.Body.String(), "turn_mismatch") {
		t.Fatalf("expected 409 turn_mismatch on stale StopChat, got %d %s", wStale.Code, wStale.Body.String())
	}
	mu.Lock()
	if len(deleteQueries) != 0 {
		mu.Unlock()
		t.Fatalf("stale StopChat must not hit sidecar DELETE, got %v", deleteQueries)
	}
	mu.Unlock()

	// 4. Matching turn_id via query param stops turn and forwards ?turn_id=<activeTurnID>
	wOK := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/api/agent/chat/stop?turn_id="+activeTurnID,
		strings.NewReader(`{"session_id":"`+sess.ID+`"}`))
	okReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wOK, okReq)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching StopChat, got %d %s", wOK.Code, wOK.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleteQueries) != 1 || !strings.Contains(deleteQueries[0], "turn_id="+activeTurnID) {
		t.Fatalf("expected DELETE with turn_id=%s, got %v", activeTurnID, deleteQueries)
	}
}
