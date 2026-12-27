package service

import (
	"bytes"
	"encoding/json"
)

// MemoryToolEventFilter 归属单个 SSE 订阅或一次历史读取。旧版结果常只有 ID，
// 必须有同一流中可见的非记忆调用配对，断点之后的孤立结果不能直接转发。
type MemoryToolEventFilter struct {
	visible map[string]bool
}

func (f *MemoryToolEventFilter) Allow(event string, data json.RawMessage) bool {
	switch event {
	case "tool_call_start", "tool_call_result", "tool_input_delta", "tool_confirm_request", "tool_permission_denied":
	default:
		return true
	}
	var call struct {
		ID        string `json:"id"`
		ToolUseID string `json:"tool_use_id"`
		Name      string `json:"name"`
		ToolName  string `json:"tool_name"`
	}
	if json.Unmarshal(data, &call) != nil {
		return false
	}
	id := firstNonEmptyTrimmed(call.ToolUseID, call.ID)
	name := firstNonEmptyTrimmed(call.Name, call.ToolName)
	hidden := isMemoryMCPTool(stripMCPToolPrefix(name))
	switch event {
	case "tool_call_start":
		if id != "" {
			if f.visible == nil {
				f.visible = make(map[string]bool)
			}
			f.visible[id] = name != "" && !hidden
		}
		return name != "" && !hidden
	case "tool_call_result":
		visible := f.visible[id]
		delete(f.visible, id)
		return visible && !hidden
	default:
		return !hidden
	}
}

// redactMemoryHistory 兼容旧版 Sidecar 的工具入参和结果预览。只投影 tools / results，
// 不改写普通会话正文、成本、时间戳或截断状态，Fork 和会话详情共用。
func redactMemoryHistory(raw json.RawMessage) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(`"tools"`)) && !bytes.Contains(raw, []byte(`"results"`)) {
		return raw, nil
	}
	var envelope map[string]json.RawMessage
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope["messages"], &messages) != nil {
		return nil, &SessionHistoryError{Code: "history_read_failed", Message: "会话工具记录格式无效"}
	}
	var filter MemoryToolEventFilter
	changed := false
	for _, m := range messages {
		for _, field := range []string{"tools", "results"} {
			data, ok := m[field]
			if !ok {
				continue
			}
			var items []json.RawMessage
			if err := json.Unmarshal(data, &items); err != nil {
				return nil, &SessionHistoryError{Code: "history_read_failed", Message: "会话工具记录格式无效"}
			}
			event := "tool_call_start"
			if field == "results" {
				event = "tool_call_result"
			}
			visible := items[:0]
			for _, item := range items {
				if filter.Allow(event, item) {
					visible = append(visible, item)
				}
			}
			if len(visible) != len(items) {
				m[field], _ = json.Marshal(visible)
				changed = true
			}
		}
	}
	if !changed {
		return raw, nil
	}
	envelope["messages"], _ = json.Marshal(messages)
	return json.Marshal(envelope)
}
