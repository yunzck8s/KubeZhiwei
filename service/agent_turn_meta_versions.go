package service

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// 旧副本仍需读取 owner、回放游标和待确认工具，才能把请求中继给新 owner。
// 两份快照由同一条带租约校验的脚本原子写入。没有新增审批字段时复用序列化结果。
func marshalTurnMeta(meta redisTurnMeta) (v4, v3 string, err error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return "", "", err
	}
	v4 = string(raw)
	if len(meta.PendingToolMeta) == 0 {
		return v4, v4, nil
	}
	meta.keepV3ApprovalFields()
	raw, err = json.Marshal(meta)
	return v4, string(raw), err
}

func (meta *redisTurnMeta) keepV3ApprovalFields() {
	pending := meta.PendingToolMeta
	if len(pending) == 0 {
		return
	}
	meta.PendingToolMeta = make(map[string]PendingConfirmMeta, len(pending))
	for id, p := range pending {
		meta.PendingToolMeta[id] = PendingConfirmMeta{
			ToolName: p.ToolName, Cluster: p.Cluster, Namespace: p.Namespace, SecretName: p.SecretName,
		}
	}
}

// 旧 owner 可能在上轮 v4 仍保留时开启下一轮。仅匹配 active 的记录可作为活跃快照；
// 已结束的回合按启动时间选取，旧版接管同一回合时按租约代次判断。
func selectTurnMeta(sid, active string, v4, v3 any) *redisTurnMeta {
	var selected *redisTurnMeta
	for version, value := range []any{v4, v3} {
		raw, _ := value.(string)
		if raw == "" || selected != nil && selected.wire == raw {
			continue
		}
		var meta redisTurnMeta
		if json.Unmarshal([]byte(raw), &meta) != nil || meta.SessionID != sid {
			return nil
		}
		if active != "" && strings.TrimSpace(meta.TurnID) != active {
			continue
		}
		if selected != nil {
			if selected.TurnID == meta.TurnID && selected.LeaseGeneration >= meta.LeaseGeneration ||
				selected.TurnID != meta.TurnID && selected.StartedAtNs >= meta.StartedAtNs {
				continue
			}
		}
		meta.wire = raw
		if version == 1 {
			// 新 owner 缺少 v4 时，禁止用兼容副本恢复自己的审批或写入权限。
			if meta.OwnerPod == "" || meta.OwnerPod == currentPodName() {
				return nil
			}
			meta.legacyV3 = true
			meta.keepV3ApprovalFields()
		}
		selected = &meta
	}
	return selected
}

func readRetainedTurnMeta(ctx context.Context, rs *store.RedisStore, sid string) (*redisTurnMeta, error) {
	values, err := rs.Client().MGet(ctx, store.RedisKeyAgentTurnActive(sid), store.RedisKeyAgentTurnMeta(sid), store.RedisKeyAgentTurnMetaV3(sid)).Result()
	if err != nil {
		return nil, err
	}
	active, _ := values[0].(string)
	return selectTurnMeta(sid, active, values[1], values[2]), nil
}

func (meta redisTurnMeta) redisKey() string {
	if meta.legacyV3 {
		return store.RedisKeyAgentTurnMetaV3(meta.SessionID)
	}
	return store.RedisKeyAgentTurnMeta(meta.SessionID)
}

// 仅入口允许转交旧版单次确认。owner 端的校验、票据签发与转发均不走此分支。
func (b *agentTurnBroker) legacyConfirmOwner(ctx context.Context, actor, sid, tid, id string, err error) string {
	_, code, _ := ConfirmErrorHTTPStatus(err)
	if b == nil || (code != "host_exec_meta_missing" && code != "ext_mcp_meta_missing") {
		return ""
	}
	meta, _, ok, readErr := b.loadActiveRemoteTurnMetaChecked(ctx, sid, tid)
	if readErr != nil || !ok || !meta.legacyV3 || strings.TrimSpace(actor) == "" ||
		firstNonEmptyTrimmed(meta.ActorUserID, meta.OwnerUserID) != strings.TrimSpace(actor) {
		return ""
	}
	tool := restorePendingToolMeta(*meta)[strings.TrimSpace(id)].ToolName
	if code == "host_exec_meta_missing" && IsHostExecTool(tool) || code == "ext_mcp_meta_missing" && IsExternalMCPTool(tool) {
		return meta.OwnerPod
	}
	return ""
}
