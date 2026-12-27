package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

func cloneRawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func cloneBoolPtr(src *bool) *bool {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

func sessionToRecord(sess *AgentSession) *store.AgentSessionRecord {
	if sess == nil {
		return nil
	}
	return &store.AgentSessionRecord{
		ID:                   sess.ID,
		OwnerUserID:          sess.OwnerUserID,
		SdkSessionID:         sess.SdkSessionID,
		Title:                sess.Title,
		TitleSource:          sess.TitleSource,
		Kind:                 sess.Kind,
		SourceCluster:        sess.SourceCluster,
		SourceNamespace:      sess.SourceNamespace,
		SourceRef:            sess.SourceRef,
		WorkspaceID:          sess.WorkspaceID,
		ProviderID:           sess.ProviderID,
		ProviderName:         sess.ProviderName,
		ModelID:              sess.ModelID,
		Effort:               sess.Effort,
		SubagentProviderID:   sess.SubagentProviderID,
		SubagentProviderName: sess.SubagentProviderName,
		SubagentModelID:      sess.SubagentModelID,
		SubagentEffort:       sess.SubagentEffort,
		SubagentEnabled:      cloneBoolPtr(sess.SubagentEnabled),
		ProviderOwnerID:      sess.ProviderOwnerID,
		ModelLabel:           sess.ModelLabel,
		ForkedFromSessionID:  sess.ForkedFromSessionID,
		TotalInputTokens:     sess.TotalInputTokens,
		TotalOutputTokens:    sess.TotalOutputTokens,
		TotalCostUSD:         sess.TotalCostUSD,
		LastContextTokens:    sess.LastContextTokens,
		LastContextWindow:    sess.LastContextWindow,
		LastContextUsage:     cloneRawJSON(sess.LastContextUsage),
		CreatedAt:            sess.CreatedAt,
		UpdatedAt:            sess.UpdatedAt,
		UpdatedAtTime:        sess.UpdatedAtTime,
	}
}

func sessionFromRecord(rec *store.AgentSessionRecord) *AgentSession {
	if rec == nil {
		return nil
	}
	return &AgentSession{
		ID:                   rec.ID,
		OwnerUserID:          rec.OwnerUserID,
		SdkSessionID:         rec.SdkSessionID,
		Title:                rec.Title,
		TitleSource:          rec.TitleSource,
		Kind:                 rec.Kind,
		SourceCluster:        rec.SourceCluster,
		SourceNamespace:      rec.SourceNamespace,
		SourceRef:            rec.SourceRef,
		WorkspaceID:          rec.WorkspaceID,
		ProviderID:           rec.ProviderID,
		ProviderName:         rec.ProviderName,
		ModelID:              rec.ModelID,
		Effort:               rec.Effort,
		SubagentProviderID:   rec.SubagentProviderID,
		SubagentProviderName: rec.SubagentProviderName,
		SubagentModelID:      rec.SubagentModelID,
		SubagentEffort:       rec.SubagentEffort,
		SubagentEnabled:      cloneBoolPtr(rec.SubagentEnabled),
		ProviderOwnerID:      rec.ProviderOwnerID,
		ModelLabel:           rec.ModelLabel,
		ForkedFromSessionID:  rec.ForkedFromSessionID,
		CreatedAt:            rec.CreatedAt,
		UpdatedAt:            rec.UpdatedAt,
		UpdatedAtSortKey:     formatSessionSortKey(rec.UpdatedAtTime, rec.UpdatedAt),
		UpdatedAtTime:        rec.UpdatedAtTime,
		TotalInputTokens:     rec.TotalInputTokens,
		TotalOutputTokens:    rec.TotalOutputTokens,
		TotalCostUSD:         rec.TotalCostUSD,
		LastContextTokens:    rec.LastContextTokens,
		LastContextWindow:    rec.LastContextWindow,
		LastContextUsage:     cloneRawJSON(rec.LastContextUsage),
	}
}

// UpdateSubagentMeta 持久化会话绑定的子代理模型与供应商归属元数据（HA PG 与本地 JSON 均支持）
func (s *AgentSessionStore) UpdateSubagentMeta(id, subProviderID, subProviderName, subModelID, subEffort, providerOwnerID, modelLabel string) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		if updater, ok := rt.Agent.(store.AgentSessionSubagentUpdater); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := updater.UpdateSessionSubagent(ctx, id, subProviderID, subProviderName, subModelID, subEffort, providerOwnerID, modelLabel)
			cancel()
			if err != nil {
				logger.Error("更新 PostgreSQL session 子代理元数据失败: " + err.Error())
			}
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return
	}
	sess.SubagentProviderID = subProviderID
	sess.SubagentProviderName = subProviderName
	sess.SubagentModelID = subModelID
	sess.SubagentEffort = subEffort
	if providerOwnerID != "" {
		sess.ProviderOwnerID = providerOwnerID
	}
	if modelLabel != "" {
		sess.ModelLabel = modelLabel
	}
	if err := s.saveLocked(); err != nil {
		logger.Error("保存 sessions 子代理元数据失败: " + err.Error())
	}
}

// ForkSystemSessionForUser 将告警分诊/定时巡检系统会话分叉为指定用户的私有个人对话会话（带 forked_from_session_id 与独立工作区）。
func (s *AgentSessionStore) ForkSystemSessionForUser(srcSess *AgentSession, userID string) (*AgentSession, error) {
	if s == nil {
		return nil, fmt.Errorf("session store 未初始化")
	}
	if srcSess == nil {
		return nil, fmt.Errorf("源会话不能为空")
	}
	if !IsSystemSession(srcSess) {
		return nil, fmt.Errorf("仅支持从告警分诊或定时巡检系统会话发起私有追问")
	}
	uid := strings.TrimSpace(userID)
	if uid == "" || strings.HasPrefix(uid, "system:") {
		return nil, fmt.Errorf("无效的目标用户 ID")
	}

	nowT := time.Now().UTC()
	now := nowT.Format(time.RFC3339)
	title := strings.TrimSpace(srcSess.Title)
	if title == "" {
		title = "系统会话追问"
	} else if !strings.HasPrefix(title, "追问：") {
		title = truncateRunes("追问："+title, 48)
	}

	forked := &AgentSession{
		ID:                  "s-" + uuid.NewString()[:8],
		OwnerUserID:         uid,
		Title:               title,
		TitleSource:         AgentTitleSourceRule,
		Kind:                "",
		SourceCluster:       strings.TrimSpace(srcSess.SourceCluster),
		SourceNamespace:     strings.TrimSpace(srcSess.SourceNamespace),
		SourceRef:           strings.TrimSpace(srcSess.SourceRef),
		WorkspaceID:         newWorkspaceID(),
		ForkedFromSessionID: srcSess.ID,
		CreatedAt:           now,
		UpdatedAt:           now,
		UpdatedAtSortKey:    formatSessionSortKey(nowT, now),
		UpdatedAtTime:       nowT,
	}

	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpsertSession(ctx, sessionToRecord(forked))
		cancel()
		if err != nil {
			return nil, fmt.Errorf("保存分叉会话失败: %w", err)
		}
		cp := *forked
		return &cp, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[forked.ID] = forked
	if err := s.saveLocked(); err != nil {
		return nil, fmt.Errorf("保存分叉会话失败: %w", err)
	}
	cp := *forked
	return &cp, nil
}

// UpdateLastContextUsage 持久化会话最近一次主线程上下文占用快照（HA PG 与本地 JSON 均支持）
func (s *AgentSessionStore) UpdateLastContextUsage(id string, lastTokens int64, lastWindow int, lastUsage json.RawMessage) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		if updater, ok := rt.Agent.(store.AgentSessionContextUpdater); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := updater.UpdateSessionContextUsage(ctx, id, lastTokens, lastWindow, lastUsage)
			cancel()
			if err != nil {
				logger.Error("更新 PostgreSQL session 上下文快照失败: " + err.Error())
			}
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return
	}
	if lastTokens > 0 {
		sess.LastContextTokens = lastTokens
	}
	if lastWindow > 0 {
		sess.LastContextWindow = lastWindow
	}
	if len(lastUsage) > 0 && string(lastUsage) != "null" {
		sess.LastContextUsage = cloneRawJSON(lastUsage)
	}
	if err := s.saveLocked(); err != nil {
		logger.Error("保存 sessions 上下文快照失败: " + err.Error())
	}
}
