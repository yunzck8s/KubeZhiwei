package service

import (
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// MemoryEventForViewer 在实时发送和重放时按回合操作者过滤，保留原始缓冲供其他订阅者使用。
func (t *LiveTurn) MemoryEventForViewer(viewer, event string, data json.RawMessage) json.RawMessage {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	actor, sessionID, turnID := t.actorUserID, t.sessionID, t.turnID
	t.mu.Unlock()
	// 远端订阅建立期间可能已切换回合，旧回合的操作者身份不能用于新回合。
	if actor != "" && actor == strings.TrimSpace(viewer) && sessionID != "" && turnID != "" {
		var source struct {
			SessionID string `json:"session_id"`
			TurnID    string `json:"turn_id"`
		}
		if json.Unmarshal(data, &source) == nil && source.SessionID == sessionID && source.TurnID == turnID {
			return data
		}
	}
	return publicTurnMemoryData(event, data)
}

// MemoryEventForSubscriber 对直播、重连和接管使用订阅者当前的会话策略。旧缓存中
// 可能仍有已删除条目的标题，或曾在共享会话中写入的个人记忆。
func (s *AgentService) MemoryEventForSubscriber(ctx context.Context, t *LiveTurn, viewer, event string, data json.RawMessage, principal ...*store.Principal) json.RawMessage {
	if event == "resolved" {
		return t.resolvedForSubscriber(viewer, data)
	}
	if t == nil || s == nil || s.MemoryInbox == nil || s.MemoryV2 == nil || len(data) == 0 {
		return nil
	}
	t.mu.Lock()
	sid, tid, actor, owner := t.sessionID, t.turnID, t.actorUserID, t.ownerUserID
	t.mu.Unlock()
	policy, err := s.MemoryInbox.SessionPolicy(ctx, viewer, sid, nil, 0)
	if err != nil || policy.Disabled {
		return nil
	}
	private := actor == viewer && owner == viewer && s.Sessions != nil
	if private {
		session := s.Sessions.Get(sid)
		private = session != nil && !IsSystemSession(session) && session.OwnerUserID == viewer
	}
	if event == "experience_proposed" {
		if !private {
			return nil
		}
		var proposal struct {
			ID     string                                     `json:"experience_id"`
			Record store.AgentTroubleshootingExperienceRecord `json:"experience"`
		}
		if json.Unmarshal(data, &proposal) != nil || proposal.ID == "" {
			return nil
		}
		current, err := s.MemoryV2.GetExperience(ctx, proposal.ID)
		if err != nil || current == nil || current.AuthorUserID != viewer || current.Status != store.ExperienceStatusDraft || current.Revision != proposal.Record.Revision {
			return nil
		}
		if !CurrentExperienceVisibility(ctx, viewer, false, principal...).Allows(current.ClusterScope, current.NamespaceScope) {
			return nil
		}
		proposal.Record = *current
		raw, _ := json.Marshal(proposal)
		return raw
	}
	if !private {
		data = publicTurnMemoryData(event, data)
	} else {
		data = t.MemoryEventForViewer(viewer, event, data)
	}
	if event == "memory_saved" {
		one := []TurnEvent{{Event: event, Data: data}}
		s.RefreshMemoryReplay(ctx, viewer, one, principal...)
		return one[0].Data
	}
	if event != "memory_recalled" {
		return data
	}
	var frame struct {
		SessionID string                       `json:"session_id"`
		TurnID    string                       `json:"turn_id"`
		Items     []store.TurnMemoryRecallItem `json:"items"`
	}
	if json.Unmarshal(data, &frame) != nil || frame.SessionID != sid || frame.TurnID != tid {
		return nil
	}
	rec := &store.AgentTurnMemoryRecallRecord{SessionID: sid, TurnID: tid, Recalls: frame.Items}
	s.filterCurrentRecalls(ctx, viewer, map[string]*store.AgentTurnMemoryRecallRecord{tid: rec}, principal...)
	if len(rec.Recalls) == 0 {
		return nil
	}
	frame.Items = rec.Recalls
	raw, _ := json.Marshal(frame)
	return raw
}

// Provider and model remain shared. Only the actor owns the memory policy revision.
func (t *LiveTurn) resolvedForSubscriber(viewer string, data json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil
	}
	if t != nil && viewer != "" {
		t.mu.Lock()
		actor, sid, tid := t.actorUserID, t.sessionID, t.turnID
		t.mu.Unlock()
		var session, turn string
		if actor == viewer && json.Unmarshal(fields["session_id"], &session) == nil && session == sid && json.Unmarshal(fields["turn_id"], &turn) == nil && turn == tid {
			return data
		}
	}
	delete(fields, "memory_warning")
	delete(fields, "policy_revision")
	delete(fields, "memory_disabled")
	out, _ := json.Marshal(fields)
	return out
}

func publicTurnMemoryData(event string, data json.RawMessage) json.RawMessage {
	if event != "memory_recalled" {
		return nil
	}
	var frame struct {
		SessionID string                       `json:"session_id"`
		TurnID    string                       `json:"turn_id"`
		Items     []store.TurnMemoryRecallItem `json:"items"`
	}
	if json.Unmarshal(data, &frame) != nil {
		return nil
	}
	frame.Items = PublicMemoryRecalls(frame.Items)
	if len(frame.Items) == 0 {
		return nil
	}
	filtered, err := json.Marshal(frame)
	if err != nil {
		return nil
	}
	return filtered
}

// 不让旧回合副本通过通用中继命令接收完整记忆帧。旧副本拒绝新指令时仍有本人事件通道。
const publishMemoryEventCommand = "publish_memory_v1"

func turnEventCommand(event string) string {
	if event == "memory_recalled" || event == "memory_saved" || event == "experience_proposed" {
		return publishMemoryEventCommand
	}
	return publishTurnEventCommand
}

// 滚动升级期间，旧副本会直接转发 data。只把公开召回放在旧字段中，
// 完整帧由支持逐订阅者过滤的副本读取，实时、历史和接管共用同一格式。
func (pub redisTurnPubEvent) marshalForRedis() ([]byte, error) {
	if turnEventCommand(pub.Event) == publishMemoryEventCommand {
		pub.MemoryV1 = pub.Data
		pub.Data = publicTurnMemoryData(pub.Event, pub.Data)
		if len(pub.Data) == 0 {
			pub.Data = json.RawMessage(`{"items":[]}`)
		}
	}
	return json.Marshal(pub)
}

func decodeRedisTurnEvent(raw []byte) (redisTurnPubEvent, error) {
	var pub redisTurnPubEvent
	if err := json.Unmarshal(raw, &pub); err != nil {
		return pub, err
	}
	if len(pub.MemoryV1) > 0 && turnEventCommand(pub.Event) == publishMemoryEventCommand {
		pub.Data, pub.MemoryV1 = pub.MemoryV1, nil
	}
	return pub, nil
}

// RefreshMemoryReplay 批量核对订阅者的回放副本。撤销、更新或审批后，旧帧不能重新生成可操作条目。
func (s *AgentService) RefreshMemoryReplay(ctx context.Context, viewer string, backlog []TurnEvent, principal ...*store.Principal) {
	var records map[int]*store.AgentTurnMemoryRecallRecord
	for i, ev := range backlog {
		if ev.Event != "memory_saved" {
			continue
		}
		backlog[i].Data = nil
		var saved AgentMemorySavedEvent
		if s == nil || viewer == "" || json.Unmarshal(ev.Data, &saved) != nil || len(saved.Items) == 0 {
			continue
		}
		items := saved.Items[:0]
		for _, item := range saved.Items {
			if item.Destination == "memory" && item.ID != "" && item.Revision > 0 {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			continue
		}
		saved.Items = items
		if records == nil {
			records = make(map[int]*store.AgentTurnMemoryRecallRecord)
		}
		records[i] = &store.AgentTurnMemoryRecallRecord{SessionID: saved.SessionID, TurnID: saved.TurnID, Saved: saved.Items}
	}
	if len(records) == 0 {
		return
	}
	if err := s.filterCurrentSaved(ctx, viewer, maps.Values(records), principal...); err != nil {
		logger.Warn("回放时核对记忆版本失败: " + err.Error())
		return
	}
	for i, rec := range records {
		if len(rec.Saved) == 0 {
			continue
		}
		if raw, err := json.Marshal(AgentMemorySavedEvent{SessionID: rec.SessionID, TurnID: rec.TurnID, Items: rec.Saved}); err == nil {
			backlog[i].Data = raw
		}
	}
}
