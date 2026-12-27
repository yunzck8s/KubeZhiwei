package service

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/wonderivan/logger"
)

// Agent 全局 AI agent 服务实例
var Agent *AgentService

// AgentService AI agent 服务：持有 MCP server（诊断工具层）、provider registry 与 sidecar 连接配置。
// 工具直调本包内现有 service 单例；MCP 端点供 sidecar（Claude Agent SDK）与后续外部 MCP host 消费。
type AgentService struct {
	cfg             *config.AgentConfig
	mcpServer       *mcp.Server
	mcpHTTP         http.Handler
	authWarn        atomic.Bool
	Providers       *AgentProviderStore
	Sessions        *AgentSessionStore
	Audit           *AgentAuditLog
	SidecarSettings *AgentSidecarSettingsStore
	Skills          *AgentSkillStore
	Quota           *AgentQuotaService
	MemoryV2        *AgentMemoryV2Service
	MemoryHybrid    *AgentMemoryHybridService
	MemoryInbox     *AgentMemoryInboxService
	MemoryRecalls   *AgentTurnMemoryRecallService
	extractions     memoryExtractionTasks
	memoryEvidence  sync.Map // extractionKey -> *turnEvidence, removed when the turn finishes
	DreamWorker     *AgentMemoryDreamWorker
	Prefs           *AgentPrefsService
	PluginSettings  *AgentPluginSettingsService
	Artifacts       *AgentArtifactService
	SubagentTasks   *AgentSubagentTaskService
	EvidenceReviews *AgentEvidenceReviewService
	ReliabilityRepo store.AgentReliabilityRepository
	ActionLedger    *AgentActionLedgerService
	TurnTakeover    *AgentTurnTakeoverService
	SessionEntries  store.AgentSessionEntriesRepository
	SessionTree     *AgentSessionTreeService
	Checkpoints     *AgentCheckpointService
	Watches         *AgentWatchService
	ExternalMCP     *AgentExternalMCPService
	WebAccess       *AgentWebAccessService
	LLMRouter       *AgentLLMRouter
	Concurrency     *AgentConcurrencyManager
	UserEvents      *AgentUserEventsHub
	Runner          AgentRunner
	Broker          *agentTurnBroker
	sidecarFS       *SidecarFSClient
	storageMode     string
	userEventsStop  context.CancelFunc

	// 会话标题智能总结器与存量后台补齐状态（单测默认不挂载真实网络总结器）
	titleSummarizer        func(ctx context.Context, creds *AgentCredentials, userMsg, assistantMsg string) (string, error)
	titleBackfillRunning   atomic.Bool
	titleBackfillMu        sync.Mutex
	titleBackfillAttempted map[string]time.Time

	// 回合后智能输入建议器与有界缓存（单测默认不挂载真实网络建议器）
	promptSuggester   func(ctx context.Context, creds *AgentCredentials, digest promptSuggestionTurnDigest) (string, error)
	promptSuggestions promptSuggestionCache
}

// InitAgentService 初始化 AI agent 服务（无论 enabled 与否都构建，路由挂载处按 enabled 判断）
func InitAgentService(cfg *config.AgentConfig) {
	InitAgentServiceWithHA(cfg, config.HAConfig{SidecarStorageMode: config.DefaultSidecarStorageMode})
}

// InitAgentServiceWithHA 带 HA Sidecar 存储配置初始化 AI agent 服务
func InitAgentServiceWithHA(cfg *config.AgentConfig, ha config.HAConfig) {
	config.ApplyAgentDefaults(cfg)
	var fsClient *SidecarFSClient
	if ShouldUseRemoteSidecarFS(cfg.SidecarURL, ha.SidecarStorageMode) {
		fsClient = NewSidecarFSClient(cfg.SidecarURL, cfg.SidecarToken)
	}
	s := &AgentService{
		cfg:         cfg,
		sidecarFS:   fsClient,
		storageMode: ha.SidecarStorageMode,
	}
	s.mcpServer = mcp.NewServer(&mcp.Implementation{Name: "kubea", Version: "0.1.0"}, nil)
	s.registerTools()
	s.mcpHTTP = newAgentMCPHTTPHandler(s.mcpServer)
	provStore, err := NewAgentProviderStore(cfg.ProvidersFile)
	if err != nil {
		logger.Error("agent provider store 加载失败: " + err.Error())
	} else {
		s.Providers = provStore
	}
	sessions, err := NewAgentSessionStore(cfg.SessionsFile)
	if err != nil {
		logger.Error("agent session store 加载失败: " + err.Error())
	} else {
		if fsClient != nil {
			sessions.SetSidecarFS(fsClient)
		}
		s.Sessions = sessions
	}
	sidecarSettings, err := NewAgentSidecarSettingsStore(cfg.SidecarSettingsFile)
	if err != nil {
		logger.Error("agent sidecar settings store 加载失败: " + err.Error())
	} else {
		s.SidecarSettings = sidecarSettings
	}
	skills, err := NewAgentSkillStoreWithSidecarFS(AgentSkillsDir(cfg.SessionsFile), cfg.SkillsStateFile, cfg.SkillsDir, fsClient)
	if err != nil {
		logger.Error("agent skill store 初始化失败: " + err.Error())
	} else {
		s.Skills = skills
	}
	s.Audit = NewAgentAuditLog(cfg.AuditFile)

	dataDir := filepath.Dir(cfg.SessionsFile)
	if dataDir == "" || dataDir == "." {
		dataDir = "./data"
	}
	var quotaRepo store.AgentQuotaRepository
	var memRepo store.AgentMemoryRepository
	var memHybridRepo store.AgentMemoryHybridRepository
	var memInboxRepo store.AgentMemoryInboxRepository
	var memRecallRepo store.AgentTurnMemoryRecallRepository
	var prefsRepo store.AgentPrefsRepository
	var pluginRepo store.AgentPluginSettingsRepository
	var artifactRepo store.AgentArtifactRepository
	var subagentTasksRepo store.AgentSubagentTasksRepository
	var reliabilityRepo store.AgentReliabilityRepository
	var entriesRepo store.AgentSessionEntriesRepository
	var treeRepo store.AgentSessionTreeRepository
	var watchRepo store.AgentWatchRepository
	var externalMCPRepo store.AgentExternalMCPRepository
	var secretCipher *store.SecretCipher
	var redisStore *store.RedisStore
	if rt := GetHARuntime(); rt != nil {
		redisStore = rt.Redis
		secretCipher = rt.Cipher
		if rt.Postgres != nil {
			quotaRepo = store.NewPostgresAgentQuotaRepo(rt.Postgres)
			memRepo = store.NewPostgresAgentMemoryRepo(rt.Postgres)
			prefsRepo = store.NewPostgresAgentPrefsRepo(rt.Postgres)
			if rt.Postgres.DB() != nil {
				memHybridRepo = store.NewPostgresAgentMemoryHybridRepo(rt.Postgres)
				memInboxRepo = store.NewPostgresAgentMemoryInboxRepo(rt.Postgres)
				memRecallRepo = store.NewPostgresAgentTurnMemoryRecallRepo(rt.Postgres)
				pluginRepo = store.NewPostgresAgentPluginSettingsRepo(rt.Postgres)
				artifactRepo = store.NewPostgresAgentArtifactRepo(rt.Postgres)
				subagentTasksRepo = store.NewPostgresAgentSubagentTasksRepo(rt.Postgres)
				reliabilityRepo = store.NewPostgresAgentReliabilityRepo(rt.Postgres)
				entriesRepo = store.NewPostgresAgentSessionEntriesRepo(rt.Postgres)
				treeRepo = store.NewPostgresAgentSessionTreeRepo(rt.Postgres)
				watchRepo = store.NewPostgresAgentWatchRepo(rt.Postgres)
				externalMCPRepo = store.NewPostgresAgentExternalMCPRepo(rt.Postgres)
			}
		}
	}
	if entriesRepo == nil {
		entriesRepo = store.NewFileAgentSessionEntriesRepo(filepath.Join(dataDir, "pi-session-entries"))
	}
	s.Quota = NewAgentQuotaService(s.Providers, quotaRepo, redisStore, filepath.Join(dataDir, "agent_quota.json"))
	if s.Providers != nil {
		s.Providers.SetQuotaService(s.Quota)
	}
	s.MemoryV2 = NewAgentMemoryV2Service(s, memRepo, filepath.Join(dataDir, "agent_memory_v2.json"))
	s.MemoryHybrid = NewAgentMemoryHybridService(s.MemoryV2, memHybridRepo)
	s.MemoryInbox = NewAgentMemoryInboxService(memInboxRepo, s.MemoryV2)
	s.MemoryRecalls = NewAgentTurnMemoryRecallService(memRecallRepo)
	s.MemoryV2.SetHybridService(s.MemoryHybrid)
	s.MemoryV2.SetInboxService(s.MemoryInbox)
	s.DreamWorker = NewAgentMemoryDreamWorker(s, s.MemoryV2, s.MemoryHybrid, s.MemoryInbox, redisStore)
	s.Prefs = NewAgentPrefsService(prefsRepo, filepath.Join(dataDir, "agent_prefs.json"))
	s.PluginSettings = NewAgentPluginSettingsService(pluginRepo, s.SidecarSettings, filepath.Join(dataDir, "agent_plugin_settings.json"))
	s.SubagentTasks = NewAgentSubagentTaskService(subagentTasksRepo, s.Sessions, filepath.Join(dataDir, "agent_subagent_tasks.json"))
	s.EvidenceReviews = NewAgentEvidenceReviewService(s.SubagentTasks, s.PluginSettings)
	s.ReliabilityRepo = reliabilityRepo
	s.ActionLedger = NewAgentActionLedgerService(reliabilityRepo)
	s.TurnTakeover = NewAgentTurnTakeoverService(s, reliabilityRepo, redisStore)
	s.Artifacts = NewAgentArtifactService(s, artifactRepo, nil, dataDir)
	if s.Sessions != nil && s.Artifacts != nil {
		s.Sessions.SetOnDelete(func(sessionID string) {
			s.extractions.cancel(sessionID)
			if err := s.MemoryInbox.forgetSessionPolicy(sessionID); err != nil {
				logger.Warn("清理会话记忆策略失败")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if s.MemoryRecalls != nil {
				if err := s.MemoryRecalls.DeleteSessionTurnRecalls(ctx, sessionID); err != nil {
					logger.Warn("删除会话记忆溯源失败 session=" + sessionID + ": " + err.Error())
				}
			}
			if err := s.Artifacts.RevokeSessionArtifacts(ctx, sessionID); err != nil {
				logger.Warn("删除会话时撤销归档失败 session=" + sessionID + ": " + err.Error())
			}
		})
	}
	s.SessionEntries = entriesRepo
	s.SessionTree = NewAgentSessionTreeService(treeRepo, s.Sessions, s.SessionEntries)
	s.Checkpoints = NewAgentCheckpointService(treeRepo, s.Sessions, cfg)
	s.Watches = NewAgentWatchService(watchRepo, s.Sessions, s)
	s.ExternalMCP = NewAgentExternalMCPService(externalMCPRepo, s.PluginSettings, secretCipher, filepath.Join(dataDir, "agent_external_mcp_servers.json"))
	s.WebAccess = NewAgentWebAccessService(s.PluginSettings)
	s.Concurrency = NewAgentConcurrencyManager(cfg, s.SidecarSettings, redisStore)
	s.UserEvents = NewAgentUserEventsHub(s, redisStore)
	s.LLMRouter = NewAgentLLMRouter(s.Providers, s.Quota, s.UserEvents)
	s.LLMRouter.SetSubagentTasks(s.SubagentTasks)
	s.LLMRouter.SetRedisStore(redisStore)
	s.LLMRouter.SetReliabilityRepo(reliabilityRepo)
	s.Runner = NewClaudeSidecarRunner(cfg.SidecarURL, cfg.SidecarToken)

	if !testing.Testing() {
		s.titleSummarizer = summarizeSessionTitleViaLLM
		s.promptSuggester = generatePromptSuggestionViaLLM
		evCtx, evCancel := context.WithCancel(context.Background())
		s.userEventsStop = evCancel
		s.UserEvents.StartSubscriber(evCtx)
	}
	if Agent != nil {
		Agent.Close()
	}
	Agent = s
	if Turns != nil {
		Turns.Close()
	}
	// 回合代理：让一轮对话脱离发起它的 HTTP 请求活着（浏览器切页面/刷新不再杀回合）
	Turns = newAgentTurnBroker(s.Chat, s.stopSidecarSession)
	Turns.stopUpstreamTurn = s.stopSidecarSessionTurn
	Turns.stopUpstreamTurnAt = s.stopSidecarSessionTurnAt
	Turns.confirmRemote = s.confirmToolLocal
	Turns.steerRemote = s.steerTurnLocal
	Turns.userEvents = s.UserEvents
	s.Broker = Turns
	if cfg.Enabled && !ha.Enabled && !testing.Testing() {
		s.TriggerTitleBackfill(false)
	}
	logger.Info("AI agent 服务初始化完成（MCP 工具层已注册）")
}

// Close 释放后台订阅与资源。
func (s *AgentService) Close() {
	if s == nil {
		return
	}
	s.extractions.cancel("")
	if s.userEventsStop != nil {
		s.userEventsStop()
		s.userEventsStop = nil
	}
}

// newAgentMCPHTTPHandler 构建无状态 Streamable HTTP MCP handler。
// KubeZhiwei 的 Go MCP 工具无进程内会话依赖，每次请求独立携带鉴权与执行作用域头；
// 启用 Stateless: true 后不维护单 Pod 内存 Mcp-Session-Id，避免 HA 多副本经 ClusterIP 分流时握手或 tools/list 返回 404。
func newAgentMCPHTTPHandler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
}

// Enabled 是否启用 agent 功能
func (s *AgentService) Enabled() bool { return s != nil && s.cfg.Enabled }

// SkillsDir 诊断手册目录
func (s *AgentService) SkillsDir() string { return s.cfg.SkillsDir }

// SidecarToken Go↔sidecar 共享 token
func (s *AgentService) SidecarToken() string { return s.cfg.SidecarToken }

// ListSessionEntries 读取指定会话的 Pi Agent 树状条目（HA 模式直查 PG，非 HA 回落 JSONL 文件）。
func (s *AgentService) ListSessionEntries(ctx context.Context, sessionID, userID string) ([]store.AgentSessionEntry, error) {
	if s == nil || s.SessionEntries == nil {
		return nil, store.ErrNotFound
	}
	return s.SessionEntries.ListEntries(ctx, sessionID, userID)
}

// AppendSessionEntries 幂等追加 Pi Agent 会话条目（按 (session_id, entry_id) 去重并校验 user_id 归属）。
func (s *AgentService) AppendSessionEntries(ctx context.Context, sessionID, userID string, entries []store.AgentSessionEntry) error {
	if s == nil || s.SessionEntries == nil {
		return store.ErrNotFound
	}
	return s.SessionEntries.AppendEntries(ctx, sessionID, userID, entries)
}

// remoteSidecarFS 返回远程 Sidecar FS 客户端（local 模式或单元测试返回 nil，回落本地目录）
func (s *AgentService) remoteSidecarFS() *SidecarFSClient {
	if s == nil {
		return nil
	}
	return s.sidecarFS
}

// MCPHandler 返回挂到 Gin 的 MCP 端点 handler（静态 Bearer token 校验 + 执行作用域验签 + 透传受控自愈/定时通知一次性运行令牌）
func (s *AgentService) MCPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkToken(w, r) {
			return
		}
		if scopeTok := strings.TrimSpace(r.Header.Get("X-Kubea-MCP-Scope")); scopeTok != "" {
			scope, err := VerifyAgentMCPScopeToken(AgentMCPScopeSigningSecret(s), scopeTok)
			if err != nil {
				http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"invalid or expired X-Kubea-MCP-Scope"}}`, http.StatusForbidden)
				return
			}
			r = r.WithContext(withAgentExecutionScope(r.Context(), scope))
		} else if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"missing X-Kubea-MCP-Scope"}}`, http.StatusForbidden)
			return
		}
		if runTok := strings.TrimSpace(r.Header.Get("X-Kubea-Remediation-Run")); runTok != "" {
			r = r.WithContext(withRemediationRunToken(r.Context(), runTok))
		}
		if schedTok := strings.TrimSpace(r.Header.Get("X-Kubea-Schedule-Notify-Run")); schedTok != "" {
			r = r.WithContext(withScheduleNotifyRunToken(r.Context(), schedTok))
		}
		if toolUseID := strings.TrimSpace(r.Header.Get("X-Kubea-Tool-Use-Id")); toolUseID != "" {
			r = r.WithContext(WithMCPToolUseID(r.Context(), toolUseID))
		}
		s.mcpHTTP.ServeHTTP(w, r)
	})
}

// IsLoopbackRemoteAddr 判断 HTTP RemoteAddr 是否来自本机回环地址（127.0.0.1 / ::1）
func IsLoopbackRemoteAddr(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// checkToken 校验 Authorization: Bearer <mcp_token>；
// 未配置 mcp_token 时仅放行本机回环（同 Pod sidecar / 单测），公网来源须携带管理员令牌。
func (s *AgentService) checkToken(w http.ResponseWriter, r *http.Request) bool {
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	token := strings.TrimSpace(s.cfg.MCPToken)
	if token == "" {
		if IsLoopbackRemoteAddr(r.RemoteAddr) {
			if s.authWarn.CompareAndSwap(false, true) {
				logger.Warn("agent.mcp_token 未配置，/api/agent/mcp 仅放行本机回环联调")
			}
			return true
		}
		adminTok := strings.TrimSpace(config.AdminToken)
		if adminTok != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(adminTok)) == 1 {
			return true
		}
		http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"unauthorized"}}`, http.StatusUnauthorized)
		return false
	}
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
		http.Error(w, `{"jsonrpc":"2.0","error":{"code":-32001,"message":"unauthorized"}}`, http.StatusUnauthorized)
		return false
	}
	return true
}
