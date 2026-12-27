package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// newTestBroker 造一个不启动清扫协程的 broker（清扫按分钟跑，测试用不上）
func newTestBroker(
	chat func(context.Context, *AgentChatRequest, func(string, json.RawMessage)) error,
	stop func(string) error,
) *agentTurnBroker {
	if stop == nil {
		stop = func(string) error { return nil }
	}
	return &agentTurnBroker{turns: map[string]*LiveTurn{}, chat: chat, stopUpstream: stop}
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// waitFor 轮询等待条件成立（比固定 sleep 稳）
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// 回合脱离发起它的请求：传给 chat 的 ctx 不能是会被客户端断开取消的那个
func TestTurnSurvivesClientDisconnect(t *testing.T) {
	gotCtx := make(chan context.Context, 1)
	release := make(chan struct{})
	b := newTestBroker(func(ctx context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		gotCtx <- ctx
		<-release // 模拟一轮跑很久的排查
		emit("done", raw(map[string]any{"num_turns": 3}))
		return nil
	}, nil)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-1", Message: "排查"}, "排查")
	if err != nil {
		t.Fatal(err)
	}

	// 客户端连上又立刻断开（等同切页面）
	_, ch, unsub := turn.Subscribe()
	if ch == nil {
		t.Fatal("回合刚起就被判定已结束")
	}
	unsub()

	ctx := <-gotCtx
	if ctx.Err() != nil {
		t.Fatalf("回合拿到的 ctx 已被取消: %v", ctx.Err())
	}
	select {
	case <-ctx.Done():
		t.Fatal("回合的 ctx 绑定了请求生命周期，断开就会取消")
	default:
	}

	// 断开后回合继续，直到自己跑完
	if turn.Done() {
		t.Fatal("退订不应结束回合")
	}
	close(release)
	waitFor(t, "回合自行跑完", turn.Done)

	// 重接（回合已结束但在保留期内）仍能拿到完整回放
	backlog, ch2, _ := turn.Subscribe()
	if ch2 != nil {
		t.Fatal("已结束的回合不应再给实时 channel")
	}
	if got := eventNames(backlog); got != "turn_start,done" {
		t.Fatalf("回放事件序列 = %q，期望 turn_start,done", got)
	}
}

func eventNames(evs []TurnEvent) string {
	names := make([]string, 0, len(evs))
	for _, e := range evs {
		names = append(names, e.Event)
	}
	return strings.Join(names, ",")
}

// backlog 与实时流的交接不能丢帧、不能重复
func TestSubscribeBacklogHandoffIsSeamless(t *testing.T) {
	proceed := make(chan struct{})
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		for i := 0; i < 5; i++ {
			emit("tool_call_start", raw(map[string]any{"id": fmt.Sprintf("t%d", i)}))
		}
		<-proceed // 订阅者在此刻接入：前 5 条只能来自 backlog
		for i := 5; i < 10; i++ {
			emit("tool_call_start", raw(map[string]any{"id": fmt.Sprintf("t%d", i)}))
		}
		return nil
	}, nil)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-2", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "前 5 条工具事件入缓冲", func() bool {
		backlog, _, un := turn.Subscribe()
		un()
		return len(backlog) >= 6 // turn_start + 5
	})

	backlog, ch, unsub := turn.Subscribe()
	defer unsub()
	close(proceed)

	seen := []string{}
	for _, e := range backlog {
		if e.Event == "tool_call_start" {
			seen = append(seen, toolID(t, e.Data))
		}
	}
	timeout := time.After(3 * time.Second)
	for len(seen) < 10 {
		select {
		case e, ok := <-ch:
			if !ok {
				t.Fatalf("channel 提前关闭，只收到 %d 条", len(seen))
			}
			if e.Event == "tool_call_start" {
				seen = append(seen, toolID(t, e.Data))
			}
		case <-timeout:
			t.Fatalf("超时，只收到 %d 条: %v", len(seen), seen)
		}
	}
	for i := 0; i < 10; i++ {
		if seen[i] != fmt.Sprintf("t%d", i) {
			t.Fatalf("第 %d 条 = %q，期望 t%d（序列 %v）", i, seen[i], i, seen)
		}
	}
}

func toolID(t *testing.T, data json.RawMessage) string {
	t.Helper()
	var d struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return d.ID
}

// 缓冲里的文本增量要合帧（否则一轮几万条 token 事件把内存吃穿），实时流仍逐条
func TestPublishMergesTextDeltasInBuffer(t *testing.T) {
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		emit("message_delta", raw(map[string]any{"text": "收到"}))
		emit("message_delta", raw(map[string]any{"text": "，开始"}))
		emit("message_delta", raw(map[string]any{"text": "排查"}))
		emit("thinking_delta", raw(map[string]any{"text": "先看事件"}))
		emit("thinking_delta", raw(map[string]any{"text": "再看日志"}))
		// 子代理文本挂在别的父卡上，不能并进主线程那条
		emit("message_delta", raw(map[string]any{"text": "子代理说", "parent_id": "p1"}))
		emit("message_delta", raw(map[string]any{"text": "的话", "parent_id": "p1"}))
		emit("tool_call_start", raw(map[string]any{"id": "t1"}))
		emit("message_delta", raw(map[string]any{"text": "结论"}))
		return nil
	}, nil)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-3", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "回合结束", turn.Done)

	backlog, _, _ := turn.Subscribe()
	want := "turn_start,message_delta,thinking_delta,message_delta,tool_call_start,message_delta"
	if got := eventNames(backlog); got != want {
		t.Fatalf("合帧后事件序列 = %q，期望 %q", got, want)
	}
	var first struct {
		Text     string `json:"text"`
		ParentID string `json:"parent_id"`
	}
	if err := json.Unmarshal(backlog[1].Data, &first); err != nil {
		t.Fatal(err)
	}
	if first.Text != "收到，开始排查" {
		t.Fatalf("主线程文本合帧结果 = %q", first.Text)
	}
	if first.ParentID != "" {
		t.Fatalf("主线程文本不应带 parent_id，得到 %q", first.ParentID)
	}
	var sub struct {
		Text     string `json:"text"`
		ParentID string `json:"parent_id"`
	}
	if err := json.Unmarshal(backlog[3].Data, &sub); err != nil {
		t.Fatal(err)
	}
	if sub.Text != "子代理说的话" || sub.ParentID != "p1" {
		t.Fatalf("子代理文本合帧结果 = %+v", sub)
	}
}

// 缓冲超上限时打标记并停止追加，而不是悄悄给半截回放
func TestPublishMarksBufferOverflow(t *testing.T) {
	big := strings.Repeat("x", 64<<10)
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		// 工具事件不合帧，足量堆过 4 MiB
		for i := 0; i < 80; i++ {
			emit("tool_call_result", raw(map[string]any{"tool_use_id": fmt.Sprintf("t%d", i), "preview": big}))
		}
		return nil
	}, nil)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-4", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "回合结束", turn.Done)

	backlog, _, _ := turn.Subscribe()
	if !strings.Contains(eventNames(backlog), "buffer_overflow") {
		t.Fatalf("超限未打标记，事件数 %d", len(backlog))
	}
	if last := backlog[len(backlog)-1]; last.Event != "buffer_overflow" {
		t.Fatalf("标记之后不应再追加，末条 = %q", last.Event)
	}
}

// 同一会话不能并发跑两轮
func TestStartRejectsConcurrentTurn(t *testing.T) {
	release := make(chan struct{})
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
		<-release
		return nil
	}, nil)

	if _, err := b.Start(&AgentChatRequest{SessionID: "s-5", Message: "a"}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Start(&AgentChatRequest{SessionID: "s-5", Message: "b"}, "b"); err == nil {
		t.Fatal("同会话第二轮应被拒绝")
	}
	close(release)
	waitFor(t, "首轮结束", func() bool { return b.Get("s-5").Done() })
	// 上一轮结束后同会话可以再起一轮
	if _, err := b.Start(&AgentChatRequest{SessionID: "s-5", Message: "c"}, "c"); err != nil {
		t.Fatalf("上一轮已结束，新一轮不应被拒: %v", err)
	}
}

// 新会话（session_id 为空）拿到真实 id 后要能被 attach/stop 找到
func TestStartRekeysNewSession(t *testing.T) {
	release := make(chan struct{})
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		emit("resolved", raw(map[string]any{"session_id": "s-new"}))
		<-release
		return nil
	}, nil)

	if _, err := b.Start(&AgentChatRequest{Message: "hi"}, "hi"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改挂到真实会话 id", func() bool { return b.Get("s-new") != nil })
	running := b.Running()
	if len(running) != 1 || running[0].SessionID != "s-new" {
		t.Fatalf("Running() = %+v", running)
	}
	close(release)
}

// 停止：通知 sidecar + 广播 stopped
func TestStopNotifiesSidecarAndBroadcasts(t *testing.T) {
	var mu sync.Mutex
	var stopped []string
	release := make(chan struct{})
	b := newTestBroker(
		func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
			<-release
			return nil
		},
		func(id string) error {
			mu.Lock()
			stopped = append(stopped, id)
			mu.Unlock()
			close(release) // sidecar 终止会话 → SSE 流 EOF → chat 返回
			return nil
		},
	)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-6", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	_, ch, unsub := turn.Subscribe()
	defer unsub()

	if err := b.StopTurn("s-6", turn.TurnID()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), stopped...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "s-6" {
		t.Fatalf("stopUpstream 调用记录 = %v", got)
	}

	sawStopped := false
	timeout := time.After(3 * time.Second)
	for !sawStopped {
		select {
		case e, ok := <-ch:
			if !ok {
				t.Fatal("channel 关闭前没收到 stopped")
			}
			if e.Event == "stopped" {
				sawStopped = true
			}
		case <-timeout:
			t.Fatal("超时未收到 stopped")
		}
	}
	waitFor(t, "回合结束", turn.Done)
	if err := b.Stop("s-6"); err == nil {
		t.Fatal("已结束的回合不应可停")
	}
	// 停止后上游抛的中断错误不得外发：否则「点了停止」在界面上变成一张红色错误卡
	backlog, _, _ := turn.Subscribe()
	if strings.Contains(eventNames(backlog), "error") {
		t.Fatalf("停止之后不应再有 error 事件，实际序列 %q", eventNames(backlog))
	}
	if err := b.Stop("s-nope"); err == nil {
		t.Fatal("不存在的会话不应可停")
	}
}

// 跟不上的订阅者被踢掉，绝不反压回合本身
func TestSlowSubscriberIsDroppedNotBlocking(t *testing.T) {
	finished := make(chan struct{})
	b := newTestBroker(func(_ context.Context, _ *AgentChatRequest, emit func(string, json.RawMessage)) error {
		for i := 0; i < turnSubBuffer*3; i++ {
			emit("tool_call_start", raw(map[string]any{"id": fmt.Sprintf("t%d", i)}))
		}
		close(finished)
		return nil
	}, nil)

	turn, err := b.Start(&AgentChatRequest{SessionID: "s-7", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	_, ch, unsub := turn.Subscribe() // 一条都不读
	defer unsub()

	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("慢订阅者把回合堵死了")
	}
	// 被踢掉的订阅者 channel 已关闭
	waitFor(t, "慢订阅者被踢", func() bool {
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return true
				}
			default:
				return false
			}
		}
	})
	_ = turn
}

// 用户停止后上游抛的中断错误必须被吞掉（q.close() 常以 AbortError 冒泡）
func TestStopSwallowsUpstreamAbortError(t *testing.T) {
	release := make(chan struct{})
	b := newTestBroker(
		func(_ context.Context, _ *AgentChatRequest, _ func(string, json.RawMessage)) error {
			<-release
			return fmt.Errorf("AbortError: query was closed")
		},
		func(string) error { close(release); return nil },
	)
	turn, err := b.Start(&AgentChatRequest{SessionID: "s-8", Message: "hi"}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.StopTurn("s-8", turn.TurnID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "回合结束", turn.Done)
	backlog, _, _ := turn.Subscribe()
	if got := eventNames(backlog); got != "turn_start,stopped" {
		t.Fatalf("事件序列 = %q，期望 turn_start,stopped（中断错误应被吞掉）", got)
	}
}
