package service

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/wonderivan/logger"
)

// ReadableMemorySources 只允许链接到本人的私聊。即使管理员有系统会话读取权，
// 系统会话也不能作为个人记忆来源。查询失败时保留记忆，仅隐藏来源。
func (s *AgentSessionStore) ReadableMemorySources(ctx context.Context, uid string, requested map[string]bool) map[string]bool {
	if s == nil || uid == "" || strings.HasPrefix(uid, "system:") || len(requested) == 0 {
		return nil
	}
	visible := make(map[string]bool, len(requested))
	if rt := GetHARuntime(); rt != nil && (rt.HAEnabled || rt.Agent != nil || rt.Postgres != nil) {
		if rt.Postgres == nil || rt.Postgres.DB() == nil {
			return nil
		}
		ctx, cancel := rt.Postgres.WithTimeout(ctx)
		defer cancel()
		rows, err := rt.Postgres.DB().QueryContext(ctx,
			`SELECT id FROM agent_sessions WHERE owner_user_id=$1 AND kind='' AND id=ANY($2::text[])`,
			uid, slices.Collect(maps.Keys(requested)))
		if err != nil {
			logger.Warn("核对个人记忆来源会话失败")
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				logger.Warn("读取个人记忆来源会话失败")
				return nil
			}
			visible[id] = true
		}
		if rows.Err() != nil {
			logger.Warn("个人记忆来源会话查询中断")
			return nil
		}
		return visible
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id := range requested {
		if sess := s.sessions[id]; sess != nil && !IsSystemSession(sess) && sess.OwnerUserID == uid {
			visible[id] = true
		}
	}
	return visible
}
