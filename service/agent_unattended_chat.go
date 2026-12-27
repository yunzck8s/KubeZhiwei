package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wonderivan/logger"
)

func systemChatContext(cluster string) *AgentChatContext {
	c := strings.TrimSpace(cluster)
	if c == "" {
		return nil
	}
	return &AgentChatContext{Cluster: c}
}

func buildSystemExecutionScope(systemKind, targetCluster string) *AgentExecutionScope {
	var clusters []string
	if c := strings.TrimSpace(targetCluster); c != "" {
		clusters = []string{c}
	}
	return &AgentExecutionScope{
		UserID:          "system:" + systemKind,
		Actor:           "system:" + systemKind,
		SystemKind:      systemKind,
		TargetCluster:   strings.TrimSpace(targetCluster),
		AllowedClusters: clusters,
		AllNamespaces:   true,
	}
}

// agentUnattendedPermissionMode 无人值守告警分诊的 SDK 权限模式。
// dontAsk = 不弹确认、未预批准的工具直接拒绝；配合 sidecar 的 allowedTools 白名单（mcp__kubea__* 只读
// 诊断工具面 + 任务清单），效果为「只读随便跑，任何写操作静默拒」——正是无人值守要的语义，
// 且省掉一次 SSE 往返。runUnattendedChat 里的 tool_confirm_request 自动 deny 保留作兜底。
const (
	agentUnattendedPermissionMode = "dontAsk"
	unattendedConfirmTimeout      = 3 * time.Second
)

// runUnattendedChat 无人值守告警分诊的对话核心：
// 按主代理 tool_call_start 分段累积 message_delta（过滤子代理 parent_id），收敛最终结构化报告并剥离过渡旁白；
// 写工具确认一律自动 deny；失败/取消/超轮次均保留已累计的 cache/in/out tokens 与 USD 费用。
func runUnattendedChat(ctx context.Context, chatFn func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error, confirmFn func(ctx context.Context, sessionID, toolUseID, decision, reason string) error, req *AgentChatRequest) (md, sessionID string, inputTokens, outputTokens int64, costUSD float64, err error) {
	md, sessionID, u, err := runUnattendedChatWithUsage(ctx, chatFn, confirmFn, req)
	if u.CostIncomplete {
		logger.Warn("无人值守对话费用汇总未完成（存在迟到/超时/写账失败步）: session=" + sessionID)
	}
	return md, sessionID, u.totalInputTokens(), u.OutputTokens, u.CostUSD, err
}

func runUnattendedChatWithUsage(ctx context.Context, chatFn func(ctx context.Context, req *AgentChatRequest, emit func(string, json.RawMessage)) error, confirmFn func(ctx context.Context, sessionID, toolUseID, decision, reason string) error, req *AgentChatRequest) (md, sessionID string, usage unattendedChatUsage, err error) {
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var (
		unattendedTurn *LiveTurn
		turnKey        string
		finishTurn     func()
		rekeyed        bool
	)
	if Turns != nil && req != nil {
		lt, key, fin, rerr := Turns.StartUnattendedTurn(req, cancelRun)
		if rerr != nil {
			return "", strings.TrimSpace(req.SessionID), unattendedChatUsage{}, rerr
		}
		unattendedTurn = lt
		turnKey = key
		finishTurn = fin
		rekeyed = strings.TrimSpace(req.SessionID) != ""
		defer finishTurn()
	}

	var segments []string
	var cur strings.Builder
	var runErr error
	var runErrCode string
	var confirmMu sync.Mutex
	var confirmAbortErr error
	setConfirmAbortErr := func(e error) {
		confirmMu.Lock()
		if confirmAbortErr == nil {
			confirmAbortErr = e
		}
		confirmMu.Unlock()
	}
	getConfirmAbortErr := func() error {
		confirmMu.Lock()
		defer confirmMu.Unlock()
		return confirmAbortErr
	}
	tracker := newUnattendedUsageTracker()
	extraReconcilers := ExtraUsageReconcilersFromContext(ctx)
	extraErrReconcilers := ExtraUsageReconcilersErrFromContext(ctx)
	activeTurnID := ""
	if req != nil {
		activeTurnID = strings.TrimSpace(req.TurnID)
	}
	if req != nil && strings.TrimSpace(req.SessionID) != "" {
		sessionID = strings.TrimSpace(req.SessionID)
	}
	emit := func(event string, data json.RawMessage) {
		switch event {
		case "turn_start":
			var d struct {
				TurnID string `json:"turn_id"`
			}
			if json.Unmarshal(data, &d) == nil && strings.TrimSpace(d.TurnID) != "" {
				activeTurnID = strings.TrimSpace(d.TurnID)
			}
		case "resolved":
			var d struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(data, &d) == nil && strings.TrimSpace(d.SessionID) != "" {
				sessionID = strings.TrimSpace(d.SessionID)
				if unattendedTurn != nil && !rekeyed && Turns != nil {
					rekeyed = true
					Turns.rekey(turnKey, sessionID, unattendedTurn)
					turnKey = sessionID
				}
			}
		case "message_delta":
			var d struct {
				Text     string `json:"text"`
				ParentID string `json:"parent_id"`
			}
			if json.Unmarshal(data, &d) == nil && strings.TrimSpace(d.ParentID) == "" {
				cur.WriteString(d.Text)
			}
		case "tool_call_start":
			var d struct {
				ParentID string `json:"parent_id"`
			}
			if json.Unmarshal(data, &d) == nil && strings.TrimSpace(d.ParentID) == "" {
				if seg := strings.TrimSpace(cur.String()); seg != "" {
					segments = append(segments, seg)
					cur.Reset()
				}
			}
		case "tool_confirm_request":
			// 无人值守：先写入真实 broker 回合 pending 状态再自动拒绝；拒绝失败或超时(3s)立即有界中止
			if unattendedTurn != nil {
				unattendedTurn.publish(event, data)
			}
			var d struct {
				ToolUseID string `json:"tool_use_id"`
				TurnID    string `json:"turn_id"`
			}
			if json.Unmarshal(data, &d) == nil && d.ToolUseID != "" && sessionID != "" {
				turnID := firstNonEmptyTrimmed(d.TurnID, activeTurnID)
				confirmCtx, confirmCancel := context.WithTimeout(WithTargetTurnID(runCtx, turnID), unattendedConfirmTimeout)
				if actor := unattendedConfirmActor(req); actor != "" {
					confirmCtx = WithTargetActorUserID(confirmCtx, actor)
				}
				cerr := invokeConfirmBounded(confirmCtx, confirmFn, sessionID, d.ToolUseID, "deny", "无人值守自动分析，写操作一律拒绝")
				confirmCancel()
				if cerr != nil {
					logger.Warn("自动拒绝写工具失败，立即中止无人值守回合: " + cerr.Error())
					setConfirmAbortErr(errString("自动拒绝写工具失败: " + cerr.Error()))
					if Turns != nil && turnID != "" {
						stopDone := make(chan struct{})
						go func(sid, tid string) {
							defer close(stopDone)
							_ = Turns.StopTurn(sid, tid)
						}(sessionID, turnID)
						select {
						case <-stopDone:
						case <-time.After(unattendedConfirmTimeout):
						}
					}
					cancelRun()
				}
			}
		case "tool_confirm_resolved", "tool_permission_denied":
			if unattendedTurn != nil {
				unattendedTurn.publish(event, data)
			}
		case "step_usage":
			tracker.observeStepAndReconcileErr(data, extraReconcilers, extraErrReconcilers)
		case "done", "max_turns_paused":
			tracker.observeTerminal(data)
		case "error":
			var d struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal(data, &d) == nil && d.Message != "" {
				runErr = errString(d.Message)
				runErrCode = d.Code
			}
		}
	}

	if e := chatFn(runCtx, req, emit); e != nil {
		if abErr := getConfirmAbortErr(); abErr != nil {
			return "", sessionID, tracker.resolve(), abErr
		}
		return "", sessionID, tracker.resolve(), e
	}
	if abErr := getConfirmAbortErr(); abErr != nil {
		return "", sessionID, tracker.resolve(), abErr
	}
	usage = tracker.resolve()
	if seg := strings.TrimSpace(cur.String()); seg != "" {
		segments = append(segments, seg)
	}
	finalMD := extractFinalUnattendedReport(segments, runErrCode == "result_error_max_turns")
	if runErr != nil {
		if runErrCode == "result_error_max_turns" && finalMD != "" {
			finalMD += "\n\n> ⚠️ 本轮分析达到最大轮次限制，以上为已产出的部分内容，结论可能不完整。可通过 sidecar 的 AGENT_MAX_TURNS 环境变量调大轮次上限。"
			return finalMD, sessionID, usage, nil
		}
		return "", sessionID, usage, runErr
	}
	if finalMD == "" {
		return "", sessionID, usage, errString("无人值守对话未产出任何内容")
	}
	return finalMD, sessionID, usage, nil
}

func invokeConfirmBounded(ctx context.Context, confirmFn func(ctx context.Context, sessionID, toolUseID, decision, reason string) error, sessionID, toolUseID, decision, reason string) error {
	if confirmFn == nil {
		return errString("confirm handler unavailable")
	}
	done := make(chan error, 1)
	go func() {
		done <- confirmFn(ctx, sessionID, toolUseID, decision, reason)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func unattendedConfirmActor(req *AgentChatRequest) string {
	if req == nil {
		return ""
	}
	if req.ExecutionScope != nil {
		if actor := firstNonEmptyTrimmed(req.ExecutionScope.Actor, req.ExecutionScope.UserID); actor != "" {
			return actor
		}
	}
	return strings.TrimSpace(req.OwnerUserID)
}
