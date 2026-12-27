package service

import (
	"context"
	"strings"
	"sync"
)

// 自动提炼遵守本轮交互式写入范围。非 HA 兜底不持有来自登录主体的执行范围。
func canExtractTurnMemory(req *AgentChatRequest, scope *AgentExecutionScope, sess *AgentSession, uid string) bool {
	if req == nil || req.MemoryDisabled || req.ExecutionScope == nil || scope == nil || sess == nil ||
		uid == "" || uid != scope.UserID || uid != sess.OwnerUserID || IsSystemSession(sess) ||
		scope.AuthMode != AgentAuthModeInteractive || isUnattendedExecutionScope(scope) ||
		strings.TrimSpace(req.PermissionMode) == "plan" || strings.TrimSpace(scope.PermissionMode) == "plan" {
		return false
	}
	for _, tool := range scope.AllowedMCPTools {
		if stripMCPToolPrefix(tool) == "personal_memory_write" {
			return true
		}
	}
	return false
}

// 回合前的会话副本可能尚未绑定模型，异步任务也不能沿用下一轮切换后的绑定。
func memoryExtractionSession(sess *AgentSession, creds *AgentCredentials) *AgentSession {
	cp := *sess
	cp.ProviderID, cp.ProviderName, cp.ModelID = creds.ProviderID, creds.ProviderName, creds.Model
	cp.ProviderOwnerID, cp.ModelLabel, cp.Effort = creds.OwnerUserID, creds.ModelLabel, creds.Effort
	return &cp
}

type extractionKey struct{ session, turn string }

// 正在运行的任务可按会话取消。保留有界的已完成回合索引，防止重复投递。
type memoryExtractionTasks struct {
	mu        sync.Mutex
	active    map[extractionKey]context.CancelFunc
	completed map[extractionKey]struct{}
	order     []extractionKey
	closed    bool
}

func (t *memoryExtractionTasks) start(key extractionKey) (context.Context, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, done := t.completed[key]; done || t.closed || t.active[key] != nil {
		return nil, nil
	}
	if t.active == nil {
		t.active = make(map[extractionKey]context.CancelFunc)
		t.completed = make(map[extractionKey]struct{})
	}
	ctx, cancel := context.WithTimeout(context.Background(), postTurnExtractTimeout)
	t.active[key] = cancel
	return ctx, func() {
		cancel()
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.active, key)
		if len(t.order) == postTurnDedupMaxEntries {
			delete(t.completed, t.order[0])
			t.order = t.order[1:]
		}
		t.order = append(t.order, key)
		t.completed[key] = struct{}{}
	}
}

func (t *memoryExtractionTasks) cancel(sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if sessionID == "" {
		t.closed = true
	}
	for key, cancel := range t.active {
		if t.closed || key.session == sessionID {
			cancel()
		}
	}
}
