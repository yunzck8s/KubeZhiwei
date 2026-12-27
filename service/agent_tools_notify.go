package service

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type scheduleNotifyRunTokenCtxKey struct{}

// withScheduleNotifyRunToken 将定时巡检单次运行的一次性企微通知限额令牌写入请求 context
func withScheduleNotifyRunToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, scheduleNotifyRunTokenCtxKey{}, token)
}

// scheduleNotifyRunTokenFromContext 从请求 context 提取定时巡检企微通知限额令牌
func scheduleNotifyRunTokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(scheduleNotifyRunTokenCtxKey{}).(string)
	return strings.TrimSpace(v)
}

// scheduleNotifyTokenConsumer 由定时调度器挂载，用于校验并扣减单次定时任务的企微发送配额
var scheduleNotifyTokenConsumer func(token string) (runID string, ok bool, reason string)

var wecomSecretQueryRe = regexp.MustCompile(`(?i)([?&](?:key|access_token|token|secret)=)[^&\s"']+`)

// StripFencesForWeComSummary 剥离 Markdown 中的所有围栏代码块（含历史遗留代码块与 ```yaml 等），
// 折叠多余空行，并按 maxRunes（<=0 表示不裁剪）生成适合企微摘要卡片的正文。
func StripFencesForWeComSummary(md string, maxRunes int) string {
	if strings.TrimSpace(md) == "" {
		return ""
	}
	normalized := strings.ReplaceAll(md, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")

	kept := make([]string, 0, len(lines))
	inFence := false
	var fenceChar byte
	fenceLen := 0

	for _, line := range lines {
		if inFence {
			if isFenceCloseLine(line, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if _, _, _, ok := parseFenceOpenLine(line); ok {
			ch, fLen, _, _ := parseFenceOpenLine(line)
			inFence = true
			fenceChar = ch
			fenceLen = fLen
			continue
		}
		kept = append(kept, line)
	}

	collapsed := make([]string, 0, len(kept))
	prevBlank := false
	for _, line := range kept {
		if strings.TrimSpace(line) == "" {
			if len(collapsed) == 0 || prevBlank {
				continue
			}
			prevBlank = true
			collapsed = append(collapsed, "")
			continue
		}
		prevBlank = false
		collapsed = append(collapsed, line)
	}
	for len(collapsed) > 0 && strings.TrimSpace(collapsed[len(collapsed)-1]) == "" {
		collapsed = collapsed[:len(collapsed)-1]
	}

	out := strings.TrimSpace(strings.Join(collapsed, "\n"))
	if out == "" || maxRunes <= 0 {
		return out
	}
	if utf8.RuneCountInString(out) <= maxRunes {
		return out
	}
	runes := []rune(out)
	if maxRunes == 1 {
		return string(runes[:1])
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " \t\n") + "…"
}

type agentSendWeComNotificationInput struct {
	Mode     string   `json:"mode,omitempty" jsonschema:"发送模式：markdown（默认，发送企微 Markdown 卡片）或 html_report（编译为自包含 CDS 2.0 离线 HTML 报告附件并附带先行摘要卡片）"`
	Title    string   `json:"title" jsonschema:"消息或报告标题（必填，如 生产集群日常健康巡检报告）"`
	Content  string   `json:"content" jsonschema:"要发送的 Markdown 正文内容（必填）"`
	Summary  string   `json:"summary,omitempty" jsonschema:"可选摘要 Markdown；html_report 模式下留空时会自动剥离代码块并截取正文作为先行卡片"`
	Filename string   `json:"filename,omitempty" jsonschema:"可选 HTML 附件文件名（仅 html_report 模式使用，自动清理不安全字符并补齐 .html 后缀）"`
	Targets  []string `json:"targets,omitempty" jsonschema:"可选目标企微机器人 ID 或备注名筛选列表（先调用 list_wecom_targets 获取）；留空表示发送到全部已启用企微机器人"`
}

// registerNotifyTools 注册企业微信目标查询与消息/报告投递 MCP 工具
func (s *AgentService) registerNotifyTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "list_wecom_targets",
		Description: "【只读】列出当前平台全部已启用的企业微信群机器人（包含 YAML 默认配置与控制台自定义添加的机器人）。" +
			"返回 targets 数组（含 id、remark、source、masked_url，密钥参数已掩码脱敏）与 total。" +
			"向企业微信发送消息前，优先调用本工具确认可用机器人清单与备注名/ID。",
	}, s.toolListWeComTargets)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "send_wecom_notification",
		Description: "向指定或全部已启用的企业微信群机器人发送运维结论消息或离线 HTML 诊断报告。" +
			"支持两种模式：mode=markdown（短消息卡片，自动按 4KB 分块且最多 3 段，超长请改用 html_report）；" +
			"mode=html_report（将 Markdown 编译为零外链 CDS 2.0 离线 HTML 附件上传，并自动先行推送摘要卡片）。" +
			"返回各目标投递结果（id、remark、masked_url、ok、error）；全失败返回 ERROR: 前缀。",
	}, s.toolSendWeComNotification)
}

func (s *AgentService) toolListWeComTargets(ctx context.Context, _ *mcp.CallToolRequest, _ agentEmptyInput) (*mcp.CallToolResult, any, error) {
	if _, authErr := authorizeMCPTool(ctx, "list_wecom_targets", "", ""); authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if NotifyStore == nil {
		return agentToolError("通知渠道存储未初始化")
	}
	targets := NotifyStore.WeComTargets()
	if targets == nil {
		targets = make([]WeComTarget, 0)
	}
	return s.toolResult(map[string]any{
		"targets": targets,
		"total":   len(targets),
	})
}

type wecomNotifyTargetResult struct {
	ID        string `json:"id"`
	Remark    string `json:"remark"`
	Source    string `json:"source"`
	MaskedURL string `json:"masked_url"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

func (s *AgentService) toolSendWeComNotification(ctx context.Context, _ *mcp.CallToolRequest, in agentSendWeComNotificationInput) (*mcp.CallToolResult, any, error) {
	startedAt := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	dec, authErr := authorizeMCPTool(ctx, "send_wecom_notification", "", "")
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}

	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = "markdown"
	}
	if mode != "markdown" && mode != "html_report" {
		return agentToolError("不支持的发送模式 %q（仅支持 markdown 或 html_report）", in.Mode)
	}

	content := strings.TrimSpace(in.Content)
	if content == "" {
		return agentToolError("content 不能为空")
	}
	title := strings.TrimSpace(in.Title)

	var mdChunks []string
	if mode == "markdown" {
		bodyText := formatWeComMarkdownBody(title, content)
		mdChunks = SplitMessageByBytes(bodyText, MaxWeChatMessageBytes-64)
		if len(mdChunks) > 3 {
			return agentToolError("Markdown 内容过长（需拆分为 %d 段，超过单次 markdown 上限 3 段）；请精简内容，或改用 mode=\"html_report\" 以完整离线报告附件形式发送", len(mdChunks))
		}
		for i, c := range mdChunks {
			if len(c) > MaxWeChatMessageBytes {
				mdChunks[i] = TruncateByBytes(c, MaxWeChatMessageBytes)
			}
		}
	}

	if NotifyStore == nil {
		return agentToolError("通知渠道存储未初始化")
	}
	if s != nil && s.EvidenceReviews != nil {
		var sessID, turnID string
		if dec.Scope != nil {
			sessID, turnID = dec.Scope.SessionID, dec.Scope.TurnID
		}
		targetKind := "wecom_notification"
		if mode == "html_report" {
			targetKind = "report"
		}
		if gerr := s.EvidenceReviews.VerifySubmissionGate(ctx, sessID, turnID, targetKind, content); gerr != nil {
			return agentToolError("%s", gerr.Error())
		}
	}
	targets, err := NotifyStore.ResolveWeComTargets(in.Targets)
	if err != nil {
		return agentToolError("%s", sanitizeWeComNotifyError(err, nil))
	}

	var scheduleRunID string
	if tok := scheduleNotifyRunTokenFromContext(ctx); tok != "" {
		if scheduleNotifyTokenConsumer == nil {
			return agentToolError("定时任务企微通知核销器未初始化，拒绝执行")
		}
		runID, ok, reason := scheduleNotifyTokenConsumer(tok)
		if !ok {
			if strings.TrimSpace(reason) == "" {
				reason = "本次定时任务企微通知配额已耗尽或令牌无效"
			}
			return agentToolError("%s", reason)
		}
		scheduleRunID = runID
	}

	var actionRec *store.AgentExternalActionRecord
	if s != nil && s.ActionLedger != nil {
		sessID, turnID := "mcp-notify", "notify-direct"
		if dec.Scope != nil {
			if strings.TrimSpace(dec.Scope.SessionID) != "" {
				sessID = strings.TrimSpace(dec.Scope.SessionID)
			}
			if strings.TrimSpace(dec.Scope.TurnID) != "" {
				turnID = strings.TrimSpace(dec.Scope.TurnID)
			}
		}
		runID := ""
		if scheduleRunID != "" {
			runID = "schedule:" + scheduleRunID
		} else if dec.Scope != nil && strings.TrimSpace(dec.Scope.SystemKind) != "" && strings.TrimSpace(dec.Scope.TurnID) != "" {
			runID = strings.TrimSpace(dec.Scope.SystemKind) + ":" + strings.TrimSpace(dec.Scope.TurnID)
		}
		targetSummary := buildWeComTargetSummary(targets)
		paramsSHA := ComputeParamsSHA256(map[string]any{
			"mode": mode, "title": title, "content": content, "summary": in.Summary,
			"filename": in.Filename, "targets": targetSummary,
		})
		actionID := ""
		if tuID := MCPToolUseIDFromContext(ctx); tuID != "" {
			actionID = "wecom:" + tuID
		} else if runID == "" {
			actionID = fmt.Sprintf("wecom:%s:%d", turnID, startedAt.UnixNano())
		}
		prep, created, perr := s.ActionLedger.Prepare(ctx, PrepareExternalActionInput{
			ActionID:      actionID,
			SessionID:     sessID,
			TurnID:        turnID,
			RunID:         runID,
			OwnerUserID:   dec.UserID,
			ActionKind:    ActionKindWeComNotify,
			TargetSummary: targetSummary,
			ParamsSHA256:  paramsSHA,
		})
		if perr != nil {
			return agentToolError("外部动作账本登记失败: %s", perr.Error())
		}
		if !created && prep != nil {
			switch prep.Status {
			case store.AgentExternalActionStatusSucceeded, store.AgentExternalActionStatusReconciled:
				return s.toolResult(map[string]any{
					"mode": mode, "deduped": true, "action_id": prep.ActionID, "status": prep.Status,
				})
			case store.AgentExternalActionStatusUnknown, store.AgentExternalActionStatusManualReview:
				return agentToolError("该通知动作状态为 %s（上次投递回执未确认），禁止自动重发（action_id=%s），请人工核对", prep.Status, prep.ActionID)
			case store.AgentExternalActionStatusExecuting:
				return agentToolError("该通知动作正在执行中（action_id=%s），拒绝并发重复发送", prep.ActionID)
			}
		}
		if prep != nil {
			if _, terr := s.ActionLedger.Transition(ctx, TransitionExternalActionInput{
				ActionID:   prep.ActionID,
				NextStatus: store.AgentExternalActionStatusExecuting,
			}); terr != nil {
				return agentToolError("外部动作进入执行态失败: %s", terr.Error())
			}
			actionRec = prep
		}
	}

	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var (
		htmlContent string
		summaryMd   string
		filename    string
		reportTitle string
	)
	if mode == "html_report" {
		consoleURL := ""
		if s != nil && s.Providers != nil {
			consoleURL = s.Providers.Settings().Remediation.ExternalConsoleURL
		}
		reportTitle = firstNonEmptyTrimmed(title, "KubeZhiwei 运维诊断报告")
		htmlContent = HTMLReportGenerator.GenerateReportWithMeta(HTMLReportMeta{
			Title:      reportTitle,
			ConsoleURL: consoleURL,
		}, content)

		filename = SanitizeReportFilename(firstNonEmptyTrimmed(in.Filename, reportTitle))
		summaryMd = strings.TrimSpace(in.Summary)
		if summaryMd != "" {
			summaryMd = StripFencesForWeComSummary(summaryMd, 0)
		}
		if summaryMd == "" {
			stripped := StripFencesForWeComSummary(content, 600)
			if stripped != "" {
				summaryMd = formatWeComMarkdownBody(reportTitle, stripped)
			} else {
				summaryMd = fmt.Sprintf("### %s\n\n完整离线 HTML 诊断报告已生成，请下载附件 `%s` 查看。", reportTitle, filename)
			}
		}
		if safeConsole := validateReportConsoleURL(consoleURL); safeConsole != "" && summaryMd != "" {
			linkLine := fmt.Sprintf("\n\n[在 KubeZhiwei 控制台查看与追问](%s)", safeConsole)
			if len(summaryMd)+len(linkLine) <= MaxWeChatMessageBytes-64 {
				summaryMd += linkLine
			}
		}
	}

	results := make([]wecomNotifyTargetResult, 0, len(targets))
	sentCount := 0
	failedCount := 0

	for _, t := range targets {
		res := wecomNotifyTargetResult{
			ID:        t.ID,
			Remark:    t.Remark,
			Source:    t.Source,
			MaskedURL: t.MaskedURL,
		}
		var sendErr error
		if mode == "markdown" {
			for idx, chunk := range mdChunks {
				msg := WeChatMessage{
					MsgType:  "markdown",
					Markdown: MarkdownMessage{Content: chunk},
				}
				if err := verifyInteractiveWriteTurnLease(sendCtx, dec.Scope, "send_wecom_notification"); err != nil {
					sendErr = err
					break
				}
				if err := SendAlertWithContext(sendCtx, "wechat", t.URL, msg); err != nil {
					sendErr = err
					break
				}
				if idx < len(mdChunks)-1 {
					select {
					case <-sendCtx.Done():
						sendErr = sendCtx.Err()
					case <-time.After(150 * time.Millisecond):
					}
					if sendErr != nil {
						break
					}
				}
			}
		} else {
			if sendErr = verifyInteractiveWriteTurnLease(sendCtx, dec.Scope, "send_wecom_notification"); sendErr == nil {
				sendErr = WeChatFileSender.SendHTMLReportWithContext(sendCtx, t.URL, reportTitle, summaryMd, htmlContent, filename)
			}
		}

		if sendErr != nil {
			failedCount++
			res.Error = sanitizeWeComNotifyError(sendErr, targets)
		} else {
			sentCount++
			res.OK = true
		}
		results = append(results, res)
	}

	sessionID := ""
	turnID := ""
	sourceIP := ""
	actorType := AuditActorTypeHumanViaAI
	if dec != nil && dec.Scope != nil {
		sessionID = strings.TrimSpace(dec.Scope.SessionID)
		turnID = strings.TrimSpace(dec.Scope.TurnID)
		sourceIP = strings.TrimSpace(dec.Scope.ClientIP)
		if strings.TrimSpace(dec.Scope.SystemKind) != "" {
			actorType = AuditActorTypeSystem
		}
	}
	if scheduleRunID != "" {
		actorType = AuditActorTypeSystem
		if sessionID == "" {
			sessionID = "schedule:" + scheduleRunID
		}
	}
	if sessionID == "" {
		sessionID = "mcp-notify"
	}
	toolUseID := MCPToolUseIDFromContext(ctx)
	dur := time.Since(startedAt).Milliseconds()
	if s != nil && s.Audit != nil {
		auditTargets := make([]map[string]any, 0, len(results))
		for _, r := range results {
			auditTargets = append(auditTargets, map[string]any{
				"id":         r.ID,
				"remark":     r.Remark,
				"masked_url": r.MaskedURL,
				"ok":         r.OK,
			})
		}
		auditReason := ""
		if failedCount > 0 {
			auditReason = fmt.Sprintf("sent=%d failed=%d", sentCount, failedCount)
		}
		s.Audit.Append(AgentAuditEntry{
			UserID:     dec.UserID,
			Actor:      dec.Actor,
			ActorType:  actorType,
			ViaAgent:   true,
			SessionID:  sessionID,
			TurnID:     turnID,
			ToolUseID:  toolUseID,
			SourceIP:   sourceIP,
			Cluster:    dec.EffCluster,
			TargetKind: "Notifier",
			TargetName: firstNonEmptyTrimmed(title, filename),
			ToolName:   "mcp__kubea__send_wecom_notification",
			ToolInput: map[string]any{
				"mode":     mode,
				"title":    title,
				"filename": filename,
				"targets":  auditTargets,
				"sent":     sentCount,
				"failed":   failedCount,
			},
			DurationMs: &dur,
			Reason:     auditReason,
		})
	}
	notifyStatus := 200
	if sentCount == 0 {
		notifyStatus = 502
	}
	recordMCPToolPlatformAudit(ctx, dec, "send_wecom_notification", "POST", "AI 发送企业微信通知", "Notifier", "", firstNonEmptyTrimmed(title, filename), notifyStatus, startedAt)

	if sentCount == 0 {
		errs := make([]string, 0, len(results))
		for _, r := range results {
			errs = append(errs, fmt.Sprintf("%s(%s): %s", r.ID, r.MaskedURL, r.Error))
		}
		errSummary := strings.Join(errs, "; ")
		if s != nil && s.ActionLedger != nil && actionRec != nil {
			_, _ = s.ActionLedger.Transition(context.WithoutCancel(ctx), TransitionExternalActionInput{
				ActionID:   actionRec.ActionID,
				NextStatus: store.AgentExternalActionStatusFailed,
				ErrorMsg:   errSummary,
			})
		}
		return agentToolError("全部企业微信目标发送失败: %s", errSummary)
	}

	payload := map[string]any{
		"mode":    mode,
		"sent":    sentCount,
		"failed":  failedCount,
		"total":   len(results),
		"results": results,
	}
	if filename != "" {
		payload["filename"] = filename
	}
	if s != nil && s.ActionLedger != nil && actionRec != nil {
		receipt := map[string]any{
			"mode": mode, "sent": sentCount, "failed": failedCount, "total": len(results),
			"target_ids": buildWeComTargetSummary(targets),
		}
		if finRec, ferr := s.ActionLedger.FinalizeWeComSucceeded(context.WithoutCancel(ctx), actionRec.ActionID, receipt); ferr != nil {
			return agentToolError("企业微信通知已投递但回执落库失败，动作已标记为 unknown（action_id=%s），禁止自动重发", finRec.ActionID)
		}
		payload["action_id"] = actionRec.ActionID
	}
	return s.toolResult(payload)
}

func formatWeComMarkdownBody(title, content string) string {
	title = strings.TrimSpace(title)
	content = strings.TrimSpace(content)
	if title == "" || strings.HasPrefix(content, "#") {
		return content
	}
	firstLine := content
	if nl := strings.IndexByte(content, '\n'); nl >= 0 {
		firstLine = content[:nl]
	}
	if strings.Contains(firstLine, title) {
		return content
	}
	return "### " + title + "\n\n" + content
}

func sanitizeWeComNotifyError(err error, targets []WeComTarget) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	for _, t := range targets {
		if t.URL != "" {
			masked := t.MaskedURL
			if masked == "" {
				masked = MaskWebhookURL(t.URL)
			}
			msg = strings.ReplaceAll(msg, t.URL, masked)
			if key, kerr := WeChatFileSender.ExtractWebhookKey(t.URL); kerr == nil && key != "" {
				msg = strings.ReplaceAll(msg, key, "***")
				if escaped := url.QueryEscape(key); escaped != "" && escaped != key {
					msg = strings.ReplaceAll(msg, escaped, "***")
				}
			}
		}
	}
	msg = wecomSecretQueryRe.ReplaceAllString(msg, "${1}***")
	return msg
}
