package store

import "strings"

// 固定单键（含显式 {hash_tag} 以兼容 Redis Cluster 路由）与 Pub/Sub 固定频道
const (
	RedisKeyAlertIngestQueue    = "kubea:alert:{ingest}:queue"
	RedisKeyAlertIngestStream   = "kubea:alert:{ingest}:stream"
	RedisKeyAlertIngestDLQ      = "kubea:alert:{ingest}:dlq"
	RedisAlertIngestGroup       = "kubea-alert-leaders"
	RedisKeyAlertStateLock      = "kubea:alert:{state}:lock"
	RedisKeyPulseHubState       = "kubea:pulsehub:{state}"
	RedisKeyAuditIngestStream   = "kubea:audit:{ingest}:stream"
	RedisKeyAuditIngestDLQ      = "kubea:audit:{ingest}:dlq"
	RedisAuditIngestGroup       = "kubea-audit-writers"
	RedisKeyAuditIngestStreamV2 = "kubea:audit:{ingest_v2}:stream"
	RedisKeyAuditIngestDLQV2    = "kubea:audit:{ingest_v2}:dlq"
	RedisAuditIngestGroupV2     = "kubea-audit-writers-v2-plat"
	RedisKeyAuditStreamAgentV2  = "kubea:audit:{agent_v2}:stream"
	RedisKeyAuditDLQAgentV2     = "kubea:audit:{agent_v2}:dlq"
	RedisAuditGroupAgentV2      = "kubea-audit-writers-v2"
	RedisKeyAuditStreamAgentV3  = "kubea:audit:{agent_v3}:stream"
	RedisKeyAuditDLQAgentV3     = "kubea:audit:{agent_v3}:dlq"
	RedisAuditGroupAgentV3      = "kubea-audit-writers-v3"

	RedisChannelInvalidate = "kubea:pubsub:invalidate"
	RedisChannelOOMCancel  = "kubea:pubsub:oom_cancel"
)

// sanitizeRedisTagPart 清洗动态 Hash Tag 片段中的大括号，避免破坏 Redis Cluster `{...}` 槽位提取规则
func sanitizeRedisTagPart(v string) string {
	s := strings.TrimSpace(v)
	if s == "" {
		return "_"
	}
	s = strings.ReplaceAll(s, "{", "_")
	s = strings.ReplaceAll(s, "}", "_")
	return s
}

// RedisKeyAuthSession 会话缓存键：kubea:auth:sess:{<token_hash>}
func RedisKeyAuthSession(tokenHash string) string {
	return "kubea:auth:sess:{" + sanitizeRedisTagPart(tokenHash) + "}"
}

// RedisKeyAuthUserVersion 用户令牌版本键：kubea:auth:userver:{<user_id>}
func RedisKeyAuthUserVersion(userID string) string {
	return "kubea:auth:userver:{" + sanitizeRedisTagPart(userID) + "}"
}

// RedisKeyAuthRBAC 用户 RBAC 主体快照缓存键：kubea:auth:rbac:{<user_id>}
func RedisKeyAuthRBAC(userID string) string {
	return "kubea:auth:rbac:{" + sanitizeRedisTagPart(userID) + "}"
}

// RedisKeyAuthRBACVersion 用户 RBAC 版本号键：kubea:auth:rbac_ver:{<user_id>}
func RedisKeyAuthRBACVersion(userID string) string {
	return "kubea:auth:rbac_ver:{" + sanitizeRedisTagPart(userID) + "}"
}

// RedisKeyAuthRateLimit 限流计数键：kubea:auth:ratelimit:{<scope_key>}
func RedisKeyAuthRateLimit(scopeKey string) string {
	return "kubea:auth:ratelimit:{" + sanitizeRedisTagPart(scopeKey) + "}"
}

// RedisKeyAuthTicket WebSocket/SSE 一次性短时票据键：kubea:auth:ticket:{<ticket_id>}
func RedisKeyAuthTicket(ticketID string) string {
	return "kubea:auth:ticket:{" + sanitizeRedisTagPart(ticketID) + "}"
}

// RedisKeyOOMLock OOM 隔离与抓包分布式互斥锁：kubea:oom:lock:{<cluster>:<ns>:<deploy>}
func RedisKeyOOMLock(cluster, ns, deploy string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns) + ":" + sanitizeRedisTagPart(deploy)
	return "kubea:oom:lock:{" + tag + "}"
}

// RedisKeyOOMHookSeen OOM Hook Pod UID 去重键：kubea:oom:hookseen:{<pod_uid>}
func RedisKeyOOMHookSeen(podUID string) string {
	return "kubea:oom:hookseen:{" + sanitizeRedisTagPart(podUID) + "}"
}

// RedisKeyOOMPending OOM 待合并延迟窗口状态键：kubea:oom:pending:{<cluster>:<ns>:<deploy>}
func RedisKeyOOMPending(cluster, ns, deploy string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns) + ":" + sanitizeRedisTagPart(deploy)
	return "kubea:oom:pending:{" + tag + "}"
}

// RedisKeyAgentLogExport stores the immutable query behind an HA live download.
func RedisKeyAgentLogExport(ref string) string {
	return "kubea:agent:log_export:{" + sanitizeRedisTagPart(ref) + "}:v1"
}

// RedisKeyAgentRemediateToken 一次性自愈 MCP 令牌键：kubea:agent:remediate_tok:{<token>}
func RedisKeyAgentRemediateToken(token string) string {
	return "kubea:agent:remediate_tok:{" + sanitizeRedisTagPart(token) + "}"
}

// RedisKeyAgentNotifyToken 一次性巡检企微通知 MCP 令牌键：kubea:agent:notify_tok:{<token>}
func RedisKeyAgentNotifyToken(token string) string {
	return "kubea:agent:notify_tok:{" + sanitizeRedisTagPart(token) + "}"
}

// RedisKeyAgentSecretTicket 带外 Secret 变更一次性票据键：kubea:agent:secret_ticket:{<ticket_id>}
func RedisKeyAgentSecretTicket(ticketID string) string {
	return "kubea:agent:secret_ticket:{" + sanitizeRedisTagPart(ticketID) + "}"
}

// RedisKeyAgentSecretReceipt 带外 Secret 变更零明文回执键：kubea:agent:secret_receipt:{<ticket_id>}
func RedisKeyAgentSecretReceipt(ticketID string) string {
	return "kubea:agent:secret_receipt:{" + sanitizeRedisTagPart(ticketID) + "}"
}

// RedisKeyAgentTriageCooldown 同名告警自动分诊冷却窗键：kubea:agent:triage_cd:{<alert_name>}
func RedisKeyAgentTriageCooldown(alertName string) string {
	return "kubea:agent:triage_cd:{" + sanitizeRedisTagPart(alertName) + "}"
}

// RedisKeyAgentRemediateLock 负载自愈互斥锁键：kubea:agent:remediate_lock:{<cluster>:<ns>:<kind>:<name>}
func RedisKeyAgentRemediateLock(cluster, ns, kind, name string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns) + ":" + sanitizeRedisTagPart(kind) + ":" + sanitizeRedisTagPart(name)
	return "kubea:agent:remediate_lock:{" + tag + "}"
}

// v4 包含主机与外部 MCP 审批绑定。混部期间 v3 仅保留旧字段，活跃锁仍共用。
func RedisKeyAgentTurnMeta(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:meta:v4"
}

func RedisKeyAgentTurnMetaV3(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:meta:v3"
}

func RedisKeyAgentTurnStopping(sid string) string { return RedisKeyAgentTurnActive(sid) + ":stopping" }
func RedisKeyAgentTurnSecretWrites(sid, tid string) string {
	return RedisKeyAgentTurnEventsForTurn(sid, tid) + ":secret-writes:v2"
}

// R0 is read only during admission. Its late writes cannot overwrite R1 state.
func RedisKeyAgentTurnActiveV1(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:active"
}

const RedisPatternAgentTurnMeta = "kubea:agent:turn:*:meta:v4"

// RedisKeyAgentTurnEvents AI 会话回合事件流键：kubea:agent:turn:{<sid>}:events
func RedisKeyAgentTurnEvents(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:events"
}

// RedisKeyAgentTurnActive AI 会话当前活跃回合键：kubea:agent:turn:{<sid>}:active:v2
func RedisKeyAgentTurnActive(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:active:v2"
}

// RedisKeyAgentTurnEventsForTurn AI 会话指定回合事件流键：kubea:agent:turn:{<sid>}:events:<turn_id>
func RedisKeyAgentTurnEventsForTurn(sid, turnID string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:events:" + sanitizeRedisTagPart(turnID)
}

// RedisKeyAgentTurnLeaseGen AI 会话回合租约单调代次键（共享 {<sid>} 槽位标签）：kubea:agent:turn:{<sid>}:lease_gen:v1
func RedisKeyAgentTurnLeaseGen(sid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:lease_gen:v1"
}

// RedisKeyAgentTurnReplayCursor AI 会话指定回合的 Sidecar 事件重放游标键（共享 {<sid>} 槽位标签）：kubea:agent:turn:{<sid>}:replay_cursor:<turn_id>:v1
func RedisKeyAgentTurnReplayCursor(sid, turnID string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:replay_cursor:" + sanitizeRedisTagPart(turnID) + ":v1"
}

// RedisKeyAgentTurnLLMToken AI 回合关联的 LLM 路由令牌索引键（共享 {<sid>} 槽位标签，供跨副本停机/取消显式 DEL 路由键；仅存路由路径令牌，不含认证密钥）：kubea:agent:turn:{<sid>}:llm_token:<turn_id>:v1
func RedisKeyAgentTurnLLMToken(sid, turnID string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:llm_token:" + sanitizeRedisTagPart(turnID) + ":v1"
}

// RedisKeyAgentLLMRoute 无状态跨副本 LLM 路由元数据键（独立 {<turnToken>} 槽位标签，纯单键读写，严禁与 {<sid>} 跨槽 Lua）：kubea:agent:llm_route:{<turnToken>}:v1
func RedisKeyAgentLLMRoute(turnToken string) string {
	return "kubea:agent:llm_route:{" + sanitizeRedisTagPart(turnToken) + "}:v1"
}

// RedisKeyApmPprofDelta eBPF pprof 增量基线键：kubea:apm:pprof_delta:{<cluster>:<svc>:<type>}
func RedisKeyApmPprofDelta(cluster, svc, typ string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(svc) + ":" + sanitizeRedisTagPart(typ)
	return "kubea:apm:pprof_delta:{" + tag + "}"
}

// RedisKeyAgentSchedSlot 定时巡检 Cron 触发分钟槽位去重键：kubea:agent:sched_slot:{<sched_id>}:<slot>
func RedisKeyAgentSchedSlot(schedID, slotKey string) string {
	return "kubea:agent:sched_slot:{" + sanitizeRedisTagPart(schedID) + "}:" + sanitizeRedisTagPart(slotKey)
}

// RedisKeyAgentTitleBackfillLock 会话标题异步回填分布式锁键：kubea:agent:{title_backfill}:lock
func RedisKeyAgentTitleBackfillLock() string {
	return "kubea:agent:{title_backfill}:lock"
}

// RedisKeyAgentMemoryDreamLock 记忆整理梦境任务 HA 分布式互斥锁键：kubea:agent:{memory_dream}:lock
func RedisKeyAgentMemoryDreamLock() string {
	return "kubea:agent:{memory_dream}:lock"
}

// RedisKeyAgentMemoryDreamProgress 按用户与会话的组合摘要保存已整理版本。
func RedisKeyAgentMemoryDreamProgress(sessionID string) string {
	return "kubea:agent:{memory_dream}:progress:v1:" + sanitizeRedisTagPart(sessionID)
}

// RedisKeyAuditHostCount 主机审计聚合计数缓存键：kubea:audit:{host_cnt}:<hash>
func RedisKeyAuditHostCount(hash string) string {
	return "kubea:audit:{host_cnt}:" + sanitizeRedisTagPart(hash)
}

// RedisKeyQueryCache 通用查询缓存键：kubea:qc:{<domain>}:<name>:v<ver>:<hash>
func RedisKeyQueryCache(domain, name, ver, hash string) string {
	return "kubea:qc:{" + sanitizeRedisTagPart(domain) + "}:" + sanitizeRedisTagPart(name) + ":v" + sanitizeRedisTagPart(ver) + ":" + sanitizeRedisTagPart(hash)
}

// RedisKeyQueryCacheVer 查询缓存域版本号键：kubea:qc:{<domain>}:ver
func RedisKeyQueryCacheVer(domain string) string {
	return "kubea:qc:{" + sanitizeRedisTagPart(domain) + "}:ver"
}

// RedisKeyQueryCacheBlockedVersion records a version whose invalidation is pending.
func RedisKeyQueryCacheBlockedVersion(domain string) string {
	return RedisKeyQueryCacheVer(domain) + ":blocked"
}

// RedisKeyQueryCacheLock 查询缓存防击穿分布式锁键：kubea:qc:{<domain>}:lock:<hash>
func RedisKeyQueryCacheLock(domain, hash string) string {
	return "kubea:qc:{" + sanitizeRedisTagPart(domain) + "}:lock:" + sanitizeRedisTagPart(hash)
}

// RedisKeySLAAlertEvalSummary SLA 告警评估摘要键（v3 隔离旧版 8 规则评估结构）：kubea:sla:{eval}:summary:v3
func RedisKeySLAAlertEvalSummary() string {
	return "kubea:sla:{eval}:summary:v3"
}

// RedisKeyK8sGracefulPodStatus 优雅上下线 Pod 状态缓存键：kubea:k8s:{graceful}:<cluster>:<ns>
func RedisKeyK8sGracefulPodStatus(cluster, ns string) string {
	return "kubea:k8s:{graceful}:" + sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns)
}

// RedisKeyK8sPodMetrics Pod 指标快照缓存键：kubea:k8s:{metrics}:pods:<cluster>
func RedisKeyK8sPodMetrics(cluster string) string {
	return "kubea:k8s:{metrics}:pods:" + sanitizeRedisTagPart(cluster)
}

// RedisKeyK8sNodeMetrics 节点指标快照缓存键：kubea:k8s:{metrics}:nodes:<cluster>
func RedisKeyK8sNodeMetrics(cluster string) string {
	return "kubea:k8s:{metrics}:nodes:" + sanitizeRedisTagPart(cluster)
}

// RedisKeyK8sOverviewSection 概览分段数据缓存键：kubea:k8s:{overview}:<cluster>:<section>
func RedisKeyK8sOverviewSection(cluster, section string) string {
	return "kubea:k8s:{overview}:" + sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(section)
}

// RedisKeyK8sCRDCatalog CRD 目录缓存键：kubea:k8s:{crd}:catalog:<cluster>:<ns>
func RedisKeyK8sCRDCatalog(cluster, ns string) string {
	return "kubea:k8s:{crd}:catalog:" + sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns)
}

// RedisKeyAgentRunningTurns 运行中 AI 会话回合集合键：kubea:agent:{turns}:running
func RedisKeyAgentRunningTurns() string {
	return "kubea:agent:{turns}:running"
}

// RedisKeyAgentRunningTurnsV2 回合维度运行中 AI 会话索引集合键（与 legacy 共享 {turns} 槽位标签）：kubea:agent:{turns}:running:v2
func RedisKeyAgentRunningTurnsV2() string {
	return "kubea:agent:{turns}:running:v2"
}

// RedisKeyAgentLegacyTurnScanLock 跨副本旧版回合兼容扫描节流锁键：kubea:agent:{turns}:legacy_scan
func RedisKeyAgentLegacyTurnScanLock() string {
	return "kubea:agent:{turns}:legacy_scan"
}

// RedisKeyMarketReleaseLock 应用市场 Helm Release 操作分布式互斥锁键：kubea:market:release_lock:{<cluster>:<ns>:<release>}
func RedisKeyMarketReleaseLock(cluster, ns, release string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns) + ":" + sanitizeRedisTagPart(release)
	return "kubea:market:release_lock:{" + tag + "}"
}

// RedisKeyMarketUploadLock 应用市场分片上传组装分布式互斥锁键：kubea:market:upload_lock:{<upload_id>}
func RedisKeyMarketUploadLock(uploadID string) string {
	return "kubea:market:upload_lock:{" + sanitizeRedisTagPart(uploadID) + "}"
}

// RedisKeyMarketStackLock 应用市场 Stack 多组件编排分布式互斥锁键：kubea:market:stack_lock:{<cluster>:<ns>:<instance>}
func RedisKeyMarketStackLock(cluster, ns, instance string) string {
	tag := sanitizeRedisTagPart(cluster) + ":" + sanitizeRedisTagPart(ns) + ":" + sanitizeRedisTagPart(instance)
	return "kubea:market:stack_lock:{" + tag + "}"
}

// RedisKeyMarketStorageGCLock 应用市场存储 GC 分布式互斥锁键：kubea:market:{storage_gc}:lock
func RedisKeyMarketStorageGCLock() string {
	return "kubea:market:{storage_gc}:lock"
}

// RedisKeyAuthPAT 个人访问令牌缓存键：kubea:auth:pat:{<token_hash>}
func RedisKeyAuthPAT(tokenHash string) string {
	return "kubea:auth:pat:{" + sanitizeRedisTagPart(tokenHash) + "}"
}

// RedisKeyAuthPATRevokeLock 个人访问令牌吊销串行锁键（与 revoked:<id> 共享 Hash Tag 以兼容 Redis Cluster Lua 脚本）：kubea:auth:pat:{revoked:<id>}:lock
func RedisKeyAuthPATRevokeLock(tokenID string) string {
	return "kubea:auth:pat:{revoked:" + sanitizeRedisTagPart(tokenID) + "}:lock"
}

// RedisChannelAgentTurn AI 会话流式事件广播频道：kubea:pubsub:turn:<sid>
func RedisChannelAgentTurn(sid string) string {
	return "kubea:pubsub:turn:" + strings.TrimSpace(sid)
}

// RedisChannelAgentTurnCtrl AI 会话跨副本控制频道（stop/confirm）：kubea:pubsub:turn_ctrl:v2:<pod_name>
func RedisChannelAgentTurnCtrl(podName string) string {
	return "kubea:pubsub:turn_ctrl:v2:" + strings.TrimSpace(podName)
}

// RedisQueryCacheDomainApm APM 应用全景与服务地图 QueryCache 域标识
const RedisQueryCacheDomainApm = "apm"

// RedisKeyApmQueryCache APM 应用全景与服务地图查询缓存键：kubea:qc:{apm}:<kind>:v<ver>:<hash>
func RedisKeyApmQueryCache(kind, ver, hash string) string {
	return RedisKeyQueryCache(RedisQueryCacheDomainApm, kind, ver, hash)
}

// RedisKeyAgentQuotaReserve 用户维度 AI 供应商额度预占键（与 PoolReserve 共享 {<provider_id>} 槽位标签）：kubea:agent:quota:reserve:{<provider_id>}:<user_id>
func RedisKeyAgentQuotaReserve(providerID, userID string) string {
	return "kubea:agent:quota:reserve:{" + sanitizeRedisTagPart(providerID) + "}:" + sanitizeRedisTagPart(userID)
}

// RedisKeyAgentQuotaPoolReserve AI 供应商总池额度预占键：kubea:agent:quota:pool_reserve:{<provider_id>}
func RedisKeyAgentQuotaPoolReserve(providerID string) string {
	return "kubea:agent:quota:pool_reserve:{" + sanitizeRedisTagPart(providerID) + "}"
}

// RedisKeyAgentQuotaTurnReserve 单回合额度预占明细键（与 PoolReserve/QuotaReserve 共享 {<provider_id>} 槽位标签）：kubea:agent:quota:turn:{<provider_id>}:<turn_id>
func RedisKeyAgentQuotaTurnReserve(providerID, turnID string) string {
	return "kubea:agent:quota:turn:{" + sanitizeRedisTagPart(providerID) + "}:" + sanitizeRedisTagPart(turnID)
}

// RedisKeyHasSameHashTag 判断两个 Redis 键是否共享相同的非空 `{...}` Cluster Hash Tag。
func RedisKeyHasSameHashTag(a, b string) bool {
	extract := func(k string) string {
		s := strings.IndexByte(k, '{')
		if s < 0 {
			return ""
		}
		e := strings.IndexByte(k[s+1:], '}')
		if e <= 0 {
			return ""
		}
		return k[s+1 : s+1+e]
	}
	ta, tb := extract(a), extract(b)
	return ta != "" && ta == tb
}

// RedisKeyAgentUserConcurrency 用户并发 AI 回合计数/集合键（与 PoolConcurrency 共享 {agent_conc} 槽位标签）：kubea:agent:{agent_conc}:user:<user_id>
func RedisKeyAgentUserConcurrency(userID string) string {
	return "kubea:agent:{agent_conc}:user:" + sanitizeRedisTagPart(userID)
}

// RedisKeyAgentPoolConcurrency AI 执行池（interactive/background）并发计数键（与 UserConcurrency 共享 {agent_conc} 槽位标签）：kubea:agent:{agent_conc}:pool:<pool>
func RedisKeyAgentPoolConcurrency(pool string) string {
	return "kubea:agent:{agent_conc}:pool:" + sanitizeRedisTagPart(pool)
}

// RedisKeyAgentHostExecApproval host_exec Tier 1/2 一次性审批票据键（共享 {<sid>} 槽位标签）：kubea:agent:turn:{<sid>}:host_exec_approval:<tid>:<tool_use_id>:v1
func RedisKeyAgentHostExecApproval(sid, tid, toolUseID string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:host_exec_approval:" + sanitizeRedisTagPart(tid) + ":" + sanitizeRedisTagPart(toolUseID) + ":v1"
}

// RedisKeyAgentExtMCPApproval 外部 MCP 未核准/写态工具一次性审批票据键（共享 {<sid>} 槽位标签）：kubea:agent:turn:{<sid>}:ext_mcp_approval:<tid>:<tool_use_id>:v1
func RedisKeyAgentExtMCPApproval(sid, tid, toolUseID string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:ext_mcp_approval:" + sanitizeRedisTagPart(tid) + ":" + sanitizeRedisTagPart(toolUseID) + ":v1"
}

// RedisKeyAgentHostExecTier0Session session_once 策略下的会话级 Tier 0 只读主机诊断放行键（共享 {<sid>} 槽位标签）：kubea:agent:turn:{<sid>}:host_exec_tier0:<uid>:v1
func RedisKeyAgentHostExecTier0Session(sid, uid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:host_exec_tier0:" + sanitizeRedisTagPart(uid) + ":v1"
}

// RedisKeyAgentHostExecConc 单用户 host_exec 并发槽位计数键（共享 {agent_conc} 槽位标签）：kubea:agent:{agent_conc}:host_exec:<uid>:v1
func RedisKeyAgentHostExecConc(uid string) string {
	return "kubea:agent:{agent_conc}:host_exec:" + sanitizeRedisTagPart(uid) + ":v1"
}

// RedisChannelAgentUserEvents 用户级知微台事件广播频道（排队/完成/额度告警/经验提议）：kubea:pubsub:agent_user:<user_id>
func RedisChannelAgentUserEvents(userID string) string {
	return "kubea:pubsub:agent_user:" + strings.TrimSpace(userID)
}

// RedisKeyAgentPromptSuggestion 回合后智能输入建议缓存键（共享 {<session_id>} 槽位标签）：kubea:agent:prompt_sugg:{<session_id>}:<user_id>:v1
func RedisKeyAgentPromptSuggestion(sessionID, userID string) string {
	return "kubea:agent:prompt_sugg:{" + sanitizeRedisTagPart(sessionID) + "}:" + sanitizeRedisTagPart(userID) + ":v1"
}

// RedisKeyAgentTurnMemoryEvidence stores encrypted, ephemeral MCP evidence for one signed turn.
func RedisKeyAgentTurnMemoryEvidence(sid, tid string) string {
	return "kubea:agent:turn:{" + sanitizeRedisTagPart(sid) + "}:memory_evidence:" + sanitizeRedisTagPart(tid) + ":v1"
}
