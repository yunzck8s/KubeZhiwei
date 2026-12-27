package service

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 工具调用审计（JSONL 追加）=====
// 来源：sidecar 的 PostToolUse hook 转发；记录 who/when/tool/args 摘要/耗时。

// AgentAuditEntry 一条工具调用审计记录
type AgentAuditEntry struct {
	EventID         string `json:"-"`
	AuditEventID    string `json:"audit_event_id,omitempty"`
	Ts              string `json:"ts"`
	UserID          string `json:"user_id,omitempty"`
	Actor           string `json:"actor,omitempty"`
	ActorType       string `json:"actor_type,omitempty"`
	ViaAgent        bool   `json:"via_agent,omitempty"`
	SessionID       string `json:"session_id"`
	SdkSessionID    string `json:"sdk_session_id,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	ToolUseID       string `json:"tool_use_id,omitempty"`
	ParentToolUseID string `json:"parent_tool_use_id,omitempty"`
	SourceIP        string `json:"source_ip,omitempty"`
	Cluster         string `json:"cluster,omitempty"`
	TargetKind      string `json:"target_kind,omitempty"`
	TargetNamespace string `json:"target_namespace,omitempty"`
	TargetName      string `json:"target_name,omitempty"`
	ToolName        string `json:"tool_name"`
	ToolInput       any    `json:"tool_input,omitempty"`
	DurationMs      *int64 `json:"duration_ms,omitempty"`
	IsError         *bool  `json:"is_error,omitempty"`
	Decision        string `json:"decision,omitempty"` // 确认决策：allow/allow_always/deny/timeout
	Reason          string `json:"reason,omitempty"`
}

func auditAgentStreamKind(row store.AuditAgentLog) string {
	// V2 消费者会忽略迁移 030 新增的字段，带归因的事件必须走独立流。
	if strings.TrimSpace(row.ActorType) != "" || row.ViaAgent ||
		strings.TrimSpace(row.TurnID) != "" || strings.TrimSpace(row.ToolUseID) != "" ||
		strings.TrimSpace(row.SourceIP) != "" || strings.TrimSpace(row.Cluster) != "" ||
		strings.TrimSpace(row.TargetKind) != "" || strings.TrimSpace(row.TargetNamespace) != "" ||
		strings.TrimSpace(row.TargetName) != "" {
		return auditKindAgentV3
	}
	if row.DurationRecorded || row.IsError != nil ||
		strings.TrimSpace(row.ParentToolUseID) != "" || strings.TrimSpace(row.AuditEventID) != "" {
		return auditKindAgentV2
	}
	return auditKindAgent
}

// AgentAuditLog 审计追加器
type AgentAuditLog struct {
	filePath string
	mu       sync.Mutex
}

// NewAgentAuditLog 创建审计追加器（无 HA MySQL 时确保本地目录存在）
func NewAgentAuditLog(filePath string) *AgentAuditLog {
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		return &AgentAuditLog{filePath: filePath}
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			logger.Error("创建审计目录失败: " + err.Error())
		}
	}
	return &AgentAuditLog{filePath: filePath}
}

// EnrichAgentAuditEntry 在写入审计前基于当前会话元数据与 IAM 缓存补齐真实 UserID、Actor 与归因类型。
func EnrichAgentAuditEntry(sessions *AgentSessionStore, entry *AgentAuditEntry) {
	if entry == nil {
		return
	}
	entry.UserID = strings.TrimSpace(entry.UserID)
	entry.Actor = strings.TrimSpace(entry.Actor)
	entry.ActorType = strings.TrimSpace(entry.ActorType)
	entry.ViaAgent = true
	if entry.UserID == "" && sessions != nil && strings.TrimSpace(entry.SessionID) != "" {
		if sess := sessions.Get(strings.TrimSpace(entry.SessionID)); sess != nil {
			entry.UserID = strings.TrimSpace(sess.OwnerUserID)
		}
	}
	if entry.Actor == "" && entry.UserID != "" {
		if strings.HasPrefix(entry.UserID, "system:") {
			entry.Actor = entry.UserID
		} else if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			p, err := ResolvePrincipalCached(ctx, entry.UserID)
			cancel()
			if err == nil && p != nil {
				entry.Actor = firstNonEmptyTrimmed(p.User.Username, p.User.DisplayName, entry.UserID)
			} else {
				entry.Actor = entry.UserID
			}
		} else {
			entry.Actor = entry.UserID
		}
	}
	if entry.ActorType == "" {
		switch {
		case strings.HasPrefix(entry.UserID, "system:") || strings.HasPrefix(entry.Actor, "system:"):
			entry.ActorType = AuditActorTypeSystem
		case strings.HasPrefix(entry.Actor, "service:"):
			entry.ActorType = AuditActorTypeService
		case entry.UserID != "" || entry.Actor != "":
			entry.ActorType = AuditActorTypeHumanViaAI
		default:
			entry.ActorType = AuditActorTypeService
		}
	}
}

func buildRemediationAgentAuditEntry(reportID, toolName string, input any, decision, reason string, durationMs int64) AgentAuditEntry {
	d := durationMs
	entry := AgentAuditEntry{
		UserID:     "system:investigate",
		Actor:      "system:investigate",
		ActorType:  AuditActorTypeSystem,
		ViaAgent:   true,
		SessionID:  "remediation:" + reportID,
		ToolName:   mcpToolPrefix + toolName,
		ToolInput:  input,
		DurationMs: &d,
		Decision:   decision,
		Reason:     reason,
	}
	if act, ok := input.(*RemediationAction); ok && act != nil {
		entry.TargetKind = act.TargetKind
		entry.TargetNamespace = act.Namespace
		entry.TargetName = act.TargetName
		if act.TriggerSource == RemediationTriggerHumanApproved {
			if strings.TrimSpace(entry.Reason) == "" {
				entry.Reason = "approved_by=human_approved"
			} else if !strings.Contains(entry.Reason, "approved_by") {
				entry.Reason = entry.Reason + " (approved_by=human_approved)"
			}
		}
	}
	return entry
}

func recordRemediationPlatformAudit(reportID, toolName string, entry AgentAuditEntry, durationMs int64) {
	if entry.Decision != "allow" && entry.Decision != "auto_allow" && entry.Decision != "error" {
		return
	}
	status := 200
	if entry.Decision == "error" {
		status = 500
	}
	pEntry := PlatformAuditEntry{
		Ts:         time.Now().UTC().Format(time.RFC3339),
		UserID:     entry.UserID,
		Actor:      entry.Actor,
		ActorType:  AuditActorTypeSystem,
		ViaAgent:   true,
		SessionID:  entry.SessionID,
		ToolName:   entry.ToolName,
		Method:     "POST",
		Path:       "/api/agent/mcp/" + stripMCPToolPrefix(toolName),
		Action:     "告警受控自愈: " + stripMCPToolPrefix(toolName),
		Kind:       entry.TargetKind,
		Namespace:  entry.TargetNamespace,
		Name:       entry.TargetName,
		Status:     status,
		DurationMs: durationMs,
	}
	if PlatformAudit != nil {
		PlatformAudit.Append(pEntry)
		return
	}
	AppendPlatformAuditAsync(pEntry)
}

const k8sAttributionMaxValueLen = 128

func sanitizeK8sAnnotationValue(raw string, maxLen int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if maxLen > 0 && len(clean) > maxLen {
		cut := maxLen
		for cut > 0 && (clean[cut]&0xC0) == 0x80 {
			cut--
		}
		clean = clean[:cut]
	}
	return clean
}

func buildAgentK8sAttributionAnnotations(dec *mcpAuthzDecision) map[string]string {
	actor := "kubea-agent"
	sessionID := ""
	turnID := ""
	if dec != nil {
		actor = firstNonEmptyTrimmed(dec.Actor, dec.UserID, actor)
		if dec.Scope != nil {
			sessionID = strings.TrimSpace(dec.Scope.SessionID)
			turnID = strings.TrimSpace(dec.Scope.TurnID)
		}
	}
	ann := map[string]string{
		"kubea.io/actor":     sanitizeK8sAnnotationValue(actor, k8sAttributionMaxValueLen),
		"kubea.io/via-agent": "true",
	}
	if s := sanitizeK8sAnnotationValue(sessionID, k8sAttributionMaxValueLen); s != "" {
		ann["kubea.io/session-id"] = s
	}
	if t := sanitizeK8sAnnotationValue(turnID, k8sAttributionMaxValueLen); t != "" {
		ann["kubea.io/turn-id"] = t
	}
	return ann
}

func mergeK8sAnnotations(dst, src map[string]string) map[string]string {
	if dst == nil {
		dst = make(map[string]string, len(src))
	}
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func recordMCPToolPlatformAudit(ctx context.Context, dec *mcpAuthzDecision, toolName, method, action, kind, ns, name string, status int, startedAt time.Time) {
	actor := ""
	userID := ""
	actorType := AuditActorTypeHumanViaAI
	sessionID := ""
	turnID := ""
	clientIP := ""
	cluster := ""
	if dec != nil {
		userID = strings.TrimSpace(dec.UserID)
		actor = firstNonEmptyTrimmed(dec.Actor, dec.UserID)
		cluster = strings.TrimSpace(dec.EffCluster)
		if dec.isSystem() {
			actorType = AuditActorTypeSystem
		}
		if dec.Scope != nil {
			sessionID = strings.TrimSpace(dec.Scope.SessionID)
			turnID = strings.TrimSpace(dec.Scope.TurnID)
			clientIP = strings.TrimSpace(dec.Scope.ClientIP)
			if strings.TrimSpace(dec.Scope.SystemKind) != "" {
				actorType = AuditActorTypeSystem
			}
		}
	}
	if actor == "" {
		actor = "service:unattributed"
		actorType = AuditActorTypeService
	}
	cleanTool := stripMCPToolPrefix(toolName)
	dur := int64(0)
	if !startedAt.IsZero() {
		dur = time.Since(startedAt).Milliseconds()
	}
	entry := PlatformAuditEntry{
		Ts:         time.Now().UTC().Format(time.RFC3339),
		UserID:     userID,
		Actor:      actor,
		ActorType:  actorType,
		ViaAgent:   true,
		SessionID:  sessionID,
		TurnID:     turnID,
		ToolUseID:  MCPToolUseIDFromContext(ctx),
		ToolName:   mcpToolPrefix + cleanTool,
		ClientIP:   clientIP,
		Method:     method,
		Path:       "/api/agent/mcp/" + cleanTool,
		Action:     action,
		Cluster:    cluster,
		Kind:       kind,
		Namespace:  strings.TrimSpace(ns),
		Name:       strings.TrimSpace(name),
		Status:     status,
		DurationMs: dur,
	}
	if PlatformAudit != nil {
		PlatformAudit.Append(entry)
		return
	}
	AppendPlatformAuditAsync(entry)
}

func agentEntryToStore(entry AgentAuditEntry) store.AuditAgentLog {
	var inputJSON string
	if entry.ToolInput != nil {
		if raw, err := json.Marshal(entry.ToolInput); err == nil {
			inputJSON = string(raw)
		}
	}
	eventID := strings.TrimSpace(entry.EventID)
	if eventID == "" {
		eventID = "aa-" + uuid.NewString()
	}
	var durVal int64
	var durRec bool
	if entry.DurationMs != nil {
		durVal = *entry.DurationMs
		durRec = true
	}
	return store.AuditAgentLog{
		EventID:          eventID,
		AuditEventID:     strings.TrimSpace(entry.AuditEventID),
		Ts:               parseAgentAuditTs(entry.Ts),
		UserID:           entry.UserID,
		Actor:            entry.Actor,
		ActorType:        strings.TrimSpace(entry.ActorType),
		ViaAgent:         entry.ViaAgent,
		SessionID:        entry.SessionID,
		SdkSessionID:     entry.SdkSessionID,
		TurnID:           strings.TrimSpace(entry.TurnID),
		ToolUseID:        strings.TrimSpace(entry.ToolUseID),
		ParentToolUseID:  strings.TrimSpace(entry.ParentToolUseID),
		SourceIP:         strings.TrimSpace(entry.SourceIP),
		Cluster:          strings.TrimSpace(entry.Cluster),
		TargetKind:       strings.TrimSpace(entry.TargetKind),
		TargetNamespace:  strings.TrimSpace(entry.TargetNamespace),
		TargetName:       strings.TrimSpace(entry.TargetName),
		ToolName:         entry.ToolName,
		ToolInputJSON:    inputJSON,
		DurationMs:       durVal,
		DurationRecorded: durRec,
		IsError:          cloneBoolPtr(entry.IsError),
		Decision:         entry.Decision,
		Reason:           SanitizeAuditText(entry.Reason),
	}
}

// Append 追加一条审计（失败只记日志，不影响主流程）
func (a *AgentAuditLog) Append(entry AgentAuditEntry) {
	if a == nil {
		return
	}
	if strings.TrimSpace(entry.EventID) == "" {
		entry.EventID = "aa-" + uuid.NewString()
	}
	if entry.Ts == "" {
		entry.Ts = time.Now().Format(time.RFC3339)
	}
	entry.ToolInput = SanitizeAuditInput(entry.ToolInput)
	entry.Reason = SanitizeAuditText(entry.Reason)
	entry.AuditEventID = strings.TrimSpace(entry.AuditEventID)
	entry.ParentToolUseID = strings.TrimSpace(entry.ParentToolUseID)
	if enqueueAgentAudit(a, entry) {
		return
	}
	a.appendSync(entry)
}

func (a *AgentAuditLog) appendSync(entry AgentAuditEntry) {
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		a.appendToHASync(rt, entry)
		return
	}
	a.appendToFileSync(entry)
}

func (a *AgentAuditLog) appendToHASync(rt *HARuntime, entry AgentAuditEntry) {
	a.appendRowToHASync(rt, agentEntryToStore(entry))
}

func (a *AgentAuditLog) appendRowToHASync(rt *HARuntime, row store.AuditAgentLog) {
	if rt == nil || rt.Audit == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	err := rt.Audit.AppendAgentLog(ctx, row)
	cancel()
	if err != nil {
		logger.Error("写入 PostgreSQL agent 审计日志失败: " + err.Error())
	}
}

func (a *AgentAuditLog) appendToFileSync(entry AgentAuditEntry) {
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		logger.Error("写入审计日志失败: " + err.Error())
	}
}

func (a *AgentAuditLog) appendBatchToFile(entries []AgentAuditEntry) {
	if a == nil || len(entries) == 0 {
		return
	}
	var buf bytes.Buffer
	for _, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(buf.Bytes()); err != nil {
		logger.Error("写入审计日志失败: " + err.Error())
	}
}

func parseAgentAuditTs(raw string) time.Time {
	if raw == "" {
		return time.Now().UTC()
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Now().UTC()
}

// AuditListMaxLines List 最多读取的文件尾部行数（防大文件拖慢查询）
const AuditListMaxLines = 50000

// List 查询审计记录：按写入顺序倒序（新记录在前），支持 session_id/tool_name/decision 过滤与分页
// decision 过滤说明：confirm=只看确认决策记录（allow/allow_always/deny/timeout），exec=只看执行记录（decision 为空）
func (a *AgentAuditLog) List(sessionID, toolName, decision string, page, pageSize int) (int, []AgentAuditEntry) {
	return a.ListWithFilter(store.AuditAgentFilter{
		SessionID: sessionID,
		ToolName:  toolName,
		Decision:  decision,
		Page:      page,
		PageSize:  pageSize,
	})
}

// ListWithFilter 按多维过滤条件（含 Actor/Keyword）查询 Agent 审计记录，支持 MySQL 与本地 JSONL 双后端。
func (a *AgentAuditLog) ListWithFilter(filter store.AuditAgentFilter) (int, []AgentAuditEntry) {
	if a == nil {
		return 0, []AgentAuditEntry{}
	}
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 || filter.PageSize > 200 {
		filter.PageSize = 50
	}
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, total, err := rt.Audit.ListAgentLogs(ctx, filter)
		cancel()
		if err != nil {
			logger.Error("查询 MySQL agent 审计日志失败: " + err.Error())
			return 0, []AgentAuditEntry{}
		}
		out := make([]AgentAuditEntry, 0, len(rows))
		for _, row := range rows {
			var toolInput any
			if strings.TrimSpace(row.ToolInputJSON) != "" {
				var parsed any
				if err := json.Unmarshal([]byte(row.ToolInputJSON), &parsed); err == nil {
					toolInput = parsed
				} else {
					toolInput = row.ToolInputJSON
				}
			}
			var durPtr *int64
			if row.DurationRecorded || row.DurationMs > 0 {
				d := row.DurationMs
				durPtr = &d
			}
			out = append(out, AgentAuditEntry{
				AuditEventID:    row.AuditEventID,
				Ts:              row.Ts.Local().Format(time.RFC3339),
				UserID:          row.UserID,
				Actor:           row.Actor,
				ActorType:       row.ActorType,
				ViaAgent:        row.ViaAgent,
				SessionID:       row.SessionID,
				SdkSessionID:    row.SdkSessionID,
				TurnID:          row.TurnID,
				ToolUseID:       row.ToolUseID,
				ParentToolUseID: row.ParentToolUseID,
				SourceIP:        row.SourceIP,
				Cluster:         row.Cluster,
				TargetKind:      row.TargetKind,
				TargetNamespace: row.TargetNamespace,
				TargetName:      row.TargetName,
				ToolName:        row.ToolName,
				ToolInput:       toolInput,
				DurationMs:      durPtr,
				IsError:         cloneBoolPtr(row.IsError),
				Decision:        row.Decision,
				Reason:          row.Reason,
			})
		}
		return total, out
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	data, err := os.ReadFile(a.filePath)
	if err != nil {
		return 0, []AgentAuditEntry{}
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) > AuditListMaxLines {
		lines = lines[len(lines)-AuditListMaxLines:]
	}
	actorFilter := strings.TrimSpace(filter.Actor)
	kwFilter := strings.ToLower(strings.TrimSpace(filter.Keyword))
	// 倒序遍历（新记录在前），边过滤边收集
	filtered := make([]AgentAuditEntry, 0, 256)
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var entry AgentAuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			continue // 坏行跳过
		}
		if filter.SessionID != "" && entry.SessionID != filter.SessionID {
			continue
		}
		if filter.TurnID != "" && entry.TurnID != filter.TurnID {
			continue
		}
		if filter.ToolUseID != "" && entry.ToolUseID != filter.ToolUseID {
			continue
		}
		if actorFilter != "" && !strings.EqualFold(entry.Actor, actorFilter) && entry.UserID != actorFilter {
			continue
		}
		if filter.ActorType != "" && !strings.EqualFold(entry.ActorType, filter.ActorType) {
			continue
		}
		if filter.ViaAgent != nil && entry.ViaAgent != *filter.ViaAgent {
			continue
		}
		if filter.Source != "" {
			effViaAgent := entry.ViaAgent || !strings.EqualFold(strings.TrimSpace(entry.ActorType), AuditActorTypeHuman)
			if !store.MatchesAuditSource(filter.Source, entry.Actor, entry.ActorType, effViaAgent, "") {
				continue
			}
		}
		if filter.Cluster != "" && !strings.EqualFold(entry.Cluster, filter.Cluster) {
			continue
		}
		if filter.ToolName != "" && entry.ToolName != filter.ToolName {
			continue
		}
		if filter.Decision != "" {
			if filter.Decision == "confirm" {
				if entry.Decision == "" {
					continue
				}
			} else if filter.Decision == "exec" {
				if entry.Decision != "" {
					continue
				}
			} else if entry.Decision != filter.Decision {
				continue
			}
		}
		if kwFilter != "" && !strings.Contains(strings.ToLower(string(line)), kwFilter) {
			continue
		}
		filtered = append(filtered, entry)
	}
	start := (filter.Page - 1) * filter.PageSize
	if start >= len(filtered) {
		return len(filtered), []AgentAuditEntry{}
	}
	end := start + filter.PageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	return len(filtered), filtered[start:end]
}
