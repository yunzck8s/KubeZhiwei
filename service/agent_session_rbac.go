package service

import (
	"strings"

	"github.com/yunzck8s/KubeZhiwei/store"
)

type agentSessionAction uint8

const (
	agentSessionActionRead agentSessionAction = iota
	agentSessionActionChat
	agentSessionActionMutate
)

// CanPrincipalReadSession 判断主体是否有权读取指定 AI 会话（元数据、消息历史及只读工作区文件）。
func CanPrincipalReadSession(sess *AgentSession, p *store.Principal) bool {
	return canPrincipalActOnSession(sess, p, agentSessionActionRead)
}

// CanPrincipalChatOnSession 判断主体是否有权在指定 AI 会话继续对话、附加 SSE 流、停机或确认工具执行。
func CanPrincipalChatOnSession(sess *AgentSession, p *store.Principal) bool {
	return canPrincipalActOnSession(sess, p, agentSessionActionChat)
}

// CanPrincipalMutateSession 判断主体是否有权修改指定 AI 会话（重命名、删除、写入/上传/删除工作区文件）。
func CanPrincipalMutateSession(sess *AgentSession, p *store.Principal) bool {
	return canPrincipalActOnSession(sess, p, agentSessionActionMutate)
}

func canPrincipalActOnSession(sess *AgentSession, p *store.Principal, action agentSessionAction) bool {
	if p == nil || sess == nil {
		return true
	}

	kind := strings.TrimSpace(sess.Kind)
	owner := strings.TrimSpace(sess.OwnerUserID)

	if kind == AgentSessionKindSchedule || owner == "system:schedule" {
		if p.IsSuperAdmin || p.Breakglass {
			return true
		}
		if action == agentSessionActionRead {
			return p.HasPlatformPerm("agent.schedule.read") || p.HasPlatformPerm("agent.schedule.write")
		}
		return p.HasPlatformPerm("agent.schedule.write")
	}

	if kind == AgentSessionKindInvestigate || owner == "system:investigate" {
		if p.IsSuperAdmin || p.Breakglass {
			return true
		}
		cluster := ResolveExplicitOrDefaultCluster(sess.SourceCluster)
		switch action {
		case agentSessionActionRead:
			return PrincipalHasExactClusterPerm(p, cluster, "alert.read")
		case agentSessionActionChat:
			return PrincipalHasExactClusterPerm(p, cluster, "alert.read") &&
				PrincipalHasExactClusterPerm(p, cluster, "agent.chat")
		case agentSessionActionMutate:
			return PrincipalHasExactClusterPerm(p, cluster, "alert.write")
		default:
			return false
		}
	}

	// 其他未识别系统会话仅超级管理员/Breakglass可访问，其余主体统一 fail-closed
	if IsSystemSession(sess) {
		return p.IsSuperAdmin || p.Breakglass
	}

	// 人工个人会话（kind == '' && !strings.HasPrefix(owner, 'system:')）：
	// 严格隐私隔离——即使是 super_admin 与 breakglass 也仅能访问本人会话（owner == uid）；空归属历史会话一律 fail-closed。
	if owner == "" {
		return false
	}
	uid := strings.TrimSpace(p.User.ID)
	return uid != "" && owner == uid
}

// CanPrincipalReadSessionStrict 与 CanPrincipalReadSession 相同，但对 nil 主体或 nil 会话严格 fail-closed。
func CanPrincipalReadSessionStrict(sess *AgentSession, p *store.Principal) bool {
	if p == nil || sess == nil {
		return false
	}
	return canPrincipalActOnSession(sess, p, agentSessionActionRead)
}

// IsSystemSessionKind 判断会话类型是否属于无人值守系统会话（investigate / schedule / inspection）。
func IsSystemSessionKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case AgentSessionKindInvestigate, AgentSessionKindSchedule, "inspection":
		return true
	}
	return false
}
