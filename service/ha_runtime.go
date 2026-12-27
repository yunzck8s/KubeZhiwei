package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
	"k8s.io/client-go/kubernetes"
)

// HARuntime 持有平台统一持久化（PostgreSQL 18）、分布式协调（Valkey/Redis）及全量领域仓储实例
type HARuntime struct {
	Postgres     *store.PostgresStore
	Redis        *store.RedisStore
	Cipher       *store.SecretCipher
	IAM          store.IAMRepository
	KV           store.KVConfigRepository
	Hosts        store.HostRepository
	Alerts       store.AlertRepository
	OOM          store.OOMRepository
	Agent        store.AgentRepository
	Audit        store.AuditRepository
	Market       store.MarketRepository
	PodName      string
	PodNamespace string
	PodIP        string
	HAEnabled    bool
}

var (
	haMu sync.RWMutex
	// HA 全局高可用中间件与存储运行时单例（单测未初始化时为 nil，各 Store 回退本地文件兼容行为）
	HA *HARuntime

	haHookMu           sync.RWMutex
	cacheSyncStarters  []func(context.Context)
	alertQueueConsumer func(context.Context, map[string][]string, *config.AppConfig)
)

// RegisterHACacheSyncStarter 注册跨副本缓存失效监听启动器（解耦各模块并行编译）
func RegisterHACacheSyncStarter(fn func(context.Context)) {
	if fn == nil {
		return
	}
	haHookMu.Lock()
	cacheSyncStarters = append(cacheSyncStarters, fn)
	haHookMu.Unlock()
}

// StartHACacheSyncIfRegistered 启动全部已注册的跨副本缓存失效监听器（非阻塞调用由调用方按需异步）
func StartHACacheSyncIfRegistered(ctx context.Context) {
	haHookMu.RLock()
	starters := make([]func(context.Context), len(cacheSyncStarters))
	copy(starters, cacheSyncStarters)
	haHookMu.RUnlock()
	for _, fn := range starters {
		if fn != nil {
			fn(ctx)
		}
	}
}

// RegisterAlertQueueConsumer 注册 Leader 独占的告警队列消费者启动器
func RegisterAlertQueueConsumer(fn func(context.Context, map[string][]string, *config.AppConfig)) {
	haHookMu.Lock()
	alertQueueConsumer = fn
	haHookMu.Unlock()
}

// StartAlertQueueConsumerIfRegistered 若已注册告警队列消费者则在 Leader 上下文内启动
func StartAlertQueueConsumerIfRegistered(ctx context.Context, notifiers map[string][]string, cfg *config.AppConfig) {
	haHookMu.RLock()
	fn := alertQueueConsumer
	haHookMu.RUnlock()
	if fn != nil {
		fn(ctx, notifiers, cfg)
	}
}

// SetHARuntime 注入或替换全局 HARuntime（供生产启动与单元测试替换使用；切换运行时会清理本地 RBAC 与 AI 配置缓存）
func SetHARuntime(rt *HARuntime) {
	haMu.Lock()
	changed := HA != rt
	HA = rt
	haMu.Unlock()
	if changed {
		clearRBACLocalCache()
		invalidateAllAIConfigLocalCaches()
	}
}

// GetHARuntime 线程安全获取当前全局 HARuntime（可能为 nil）
func GetHARuntime() *HARuntime {
	haMu.RLock()
	rt := HA
	haMu.RUnlock()
	return rt
}

// InitHARuntime 初始化 PostgreSQL 18、Valkey/Redis、AES-256-GCM 密钥与仓储层，并执行自动建表与存量一次性导入。
// 若平台处于 HA 模式或已配置数据库/Redis 但初始化失败，直接返回错误以阻断启动，防止静默降级丢数。
func InitHARuntime(ctx context.Context, cfg *config.AppConfig, kubeClient kubernetes.Interface) (*HARuntime, error) {
	if cfg == nil {
		return nil, fmt.Errorf("AppConfig 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	config.ApplyHARBACDefaultsAndEnv(cfg)

	if !cfg.Postgres.IsConfigured() {
		return nil, fmt.Errorf("未配置 PostgreSQL 数据源（请设置 postgres.host / KUBEA_PG_HOST 或 KUBEA_PG_DSN）")
	}
	if !cfg.Redis.IsConfigured() {
		return nil, fmt.Errorf("未配置 Valkey/Redis 地址（请设置 valkey.addrs / redis.addrs 或 KUBEA_VALKEY_ADDRS）")
	}

	pgStore, err := store.OpenPostgresWithRetry(ctx, cfg.Postgres, 60*time.Second)
	if err != nil {
		return nil, err
	}
	cleanupOnErr := func() {
		_ = pgStore.Close()
	}

	if cfg.Postgres.ShouldAutoMigrate() {
		applied, migErr := store.RunMigrations(ctx, pgStore.DB())
		if migErr != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("执行 PostgreSQL 版本化迁移失败: %w", migErr)
		}
		if len(applied) > 0 {
			logger.Info("[HA] 已执行 PostgreSQL 迁移版本: %s", strings.Join(applied, ", "))
		}
	}

	redisStore, err := store.NewRedisStoreWithRetry(ctx, cfg.Redis, 60*time.Second)
	if err != nil {
		cleanupOnErr()
		return nil, err
	}
	cleanupAllOnErr := func() {
		_ = redisStore.Close()
		_ = pgStore.Close()
	}

	cipher, err := newHASecretCipher(cfg, kubeClient)
	if err != nil {
		cleanupAllOnErr()
		return nil, err
	}

	iamRepo := store.NewPostgresIAMRepo(pgStore)
	if err := iamRepo.EnsureBuiltinCatalog(ctx); err != nil {
		cleanupAllOnErr()
		return nil, fmt.Errorf("初始化内置 RBAC 角色与权限目录失败: %w", err)
	}
	if _, err := ensureBootstrapAdminOnIAM(ctx, iamRepo, cfg); err != nil {
		cleanupAllOnErr()
		return nil, fmt.Errorf("初始化平台超级管理员账号失败: %w", err)
	}

	rt := &HARuntime{
		Postgres:     pgStore,
		Redis:        redisStore,
		Cipher:       cipher,
		IAM:          iamRepo,
		KV:           store.NewPostgresKVConfigRepo(pgStore),
		Hosts:        store.NewPostgresHostRepo(pgStore, cipher),
		Alerts:       store.NewPostgresAlertRepo(pgStore, cipher),
		OOM:          store.NewPostgresOOMRepo(pgStore),
		Agent:        store.NewPostgresAgentRepo(pgStore, cipher),
		Audit:        store.NewPostgresAuditRepo(pgStore),
		Market:       store.NewPostgresMarketRepo(pgStore, cipher),
		PodName:      cfg.HA.EffectivePodIdentity(),
		PodNamespace: cfg.HA.EffectivePodNamespace(),
		PodIP:        strings.TrimSpace(cfg.HA.PodIP),
		HAEnabled:    cfg.HA.Enabled,
	}

	defaultOwner := resolveLegacyOwnerUserID(ctx, iamRepo, cfg)
	if impErr := runStartupLegacyImport(ctx, pgStore, cipher, cfg, kubeClient, defaultOwner); impErr != nil {
		cleanupAllOnErr()
		return nil, fmt.Errorf("执行存量数据一次性迁移失败: %w", impErr)
	}

	SetHARuntime(rt)
	// EnsureBuiltinCatalog 可能在升级后更新了内置角色权限，启动完成立即递增 RBAC epoch 刷新缓存主体
	BumpRBACEpoch(ctx)
	return rt, nil
}

// RunLegacyImportCLI 执行显式 CLI 离线/Job 存量迁移（--migrate-legacy），逐项输出 StepMetrics 并在任何步骤出错时返回非空错误。
func RunLegacyImportCLI(ctx context.Context, cfg *config.AppConfig, kubeClient kubernetes.Interface, requireLegacyDir bool) error {
	if cfg == nil {
		return fmt.Errorf("AppConfig 不能为空")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
	}
	config.ApplyHARBACDefaultsAndEnv(cfg)
	if !cfg.Postgres.IsConfigured() {
		return fmt.Errorf("未配置 PostgreSQL 数据源（请设置 postgres.host / KUBEA_PG_HOST 或 KUBEA_PG_DSN）")
	}
	dataDir := "./data"
	if strings.TrimSpace(cfg.HostsFile) != "" {
		dataDir = filepath.Dir(cfg.HostsFile)
	}
	if requireLegacyDir {
		if err := ensureNonEmptyLegacyDataDir(dataDir); err != nil {
			return err
		}
	}
	pgStore, err := store.OpenPostgresWithRetry(ctx, cfg.Postgres, 60*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = pgStore.Close() }()

	if cfg.Postgres.ShouldAutoMigrate() {
		applied, migErr := store.RunMigrations(ctx, pgStore.DB())
		if migErr != nil {
			return fmt.Errorf("执行 PostgreSQL 版本化迁移失败: %w", migErr)
		}
		if len(applied) > 0 {
			logger.Info("[Migration] 已执行 PostgreSQL 迁移版本: %s", strings.Join(applied, ", "))
		}
	}

	cipher, err := newHASecretCipher(cfg, kubeClient)
	if err != nil {
		return err
	}

	iamRepo := store.NewPostgresIAMRepo(pgStore)
	if err := iamRepo.EnsureBuiltinCatalog(ctx); err != nil {
		return fmt.Errorf("初始化内置 RBAC 角色与权限目录失败: %w", err)
	}
	if _, err := ensureBootstrapAdminOnIAM(ctx, iamRepo, cfg); err != nil {
		return fmt.Errorf("初始化平台超级管理员账号失败: %w", err)
	}

	defaultOwner := resolveLegacyOwnerUserID(ctx, iamRepo, cfg)
	opts := buildLegacyImportOptions(cfg, kubeClient, defaultOwner)
	opts.RequireDataDir = requireLegacyDir
	opts.RecordCutoverSentinel = requireLegacyDir
	res, err := store.RunLegacyImport(ctx, pgStore, cipher, opts)
	if err != nil {
		return fmt.Errorf("存量数据迁移失败: %w", err)
	}

	keys := make([]string, 0, len(res.StepMetrics))
	for k := range res.StepMetrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := res.StepMetrics[k]
		logger.Info("[Migration] step=%s status=%s source_count=%d imported_count=%d source=%s",
			k, m.Status, m.SourceCount, m.ImportedCount, m.Source)
	}
	logger.Info("[Migration] 存量数据迁移完成: imported=%d skipped=%d", len(res.Imported), len(res.Skipped))
	return nil
}

var legacyLocalStepKeys = []string{
	"hosts", "notifiers", "log_saved_views", "alert_silences", "alert_states",
	"monitor_slo", "monitor_sla_settings", "oom_dump_windows",
	"agent_providers", "agent_sidecar_settings", "agent_skills", "agent_sessions",
	"agent_alert_reports", "agent_schedules", "agent_schedule_runs",
	"apm_datasources", "audit_platform_logs", "audit_host_logs", "audit_agent_logs",
}

func newHASecretCipher(cfg *config.AppConfig, kubeClient kubernetes.Interface) (*store.SecretCipher, error) {
	masterKey := strings.TrimSpace(cfg.Security.SecretKey)
	if len(masterKey) < 16 || config.IsPlaceholderSecret(masterKey) {
		return nil, fmt.Errorf("HA 模式必须配置至少 16 字节且非占位符的独立主密钥 KUBEA_SECRET_KEY（禁止空密钥、占位符或回退使用 AdminToken）")
	}
	legacySecrets := collectLegacyMasterSecrets(cfg, kubeClient)
	cipher, err := store.NewSecretCipher(masterKey, legacySecrets...)
	if err != nil {
		return nil, fmt.Errorf("初始化加密主密钥失败: %w", err)
	}
	return cipher, nil
}

func buildLegacyImportOptions(cfg *config.AppConfig, kubeClient kubernetes.Interface, defaultOwner string) store.LegacyImportOptions {
	dataDir := "./data"
	if cfg != nil && strings.TrimSpace(cfg.HostsFile) != "" {
		dataDir = filepath.Dir(cfg.HostsFile)
	}
	ns := config.AppNamespace()
	if cfg != nil {
		ns = cfg.HA.EffectivePodNamespace()
	}
	return store.LegacyImportOptions{
		DataDir:             dataDir,
		KubeClient:          kubeClient,
		Namespace:           ns,
		DefaultOwnerUserID:  defaultOwner,
		HostsFile:           cfg.HostsFile,
		HostAuditFile:       cfg.HostAuditFile,
		PlatformAuditFile:   cfg.PlatformAuditFile,
		NotifiersFile:       cfg.NotifiersFile,
		ProvidersFile:       cfg.Agent.ProvidersFile,
		SidecarSettingsFile: cfg.Agent.SidecarSettingsFile,
		SkillsStateFile:     cfg.Agent.SkillsStateFile,
		SessionsFile:        cfg.Agent.SessionsFile,
		AgentAuditFile:      cfg.Agent.AuditFile,
		AlertReportsFile:    cfg.Agent.InvestigateReportsFile,
		SchedulesFile:       cfg.Agent.SchedulesFile,
		ScheduleRunsFile:    cfg.Agent.ScheduleRunsFile,
		SLASettingsFile:     cfg.Monitor.SLASettingsFile,
		OOMWindowsFile:      cfg.LogOOMAutoDump.Dedup.StateFile,
		SilencesFile:        cfg.AlertPipeline.SilencesFile,
		AlertStatesFile:     cfg.AlertPipeline.StatesFile,
	}
}

func runStartupLegacyImport(
	ctx context.Context,
	pgStore *store.PostgresStore,
	cipher *store.SecretCipher,
	cfg *config.AppConfig,
	kubeClient kubernetes.Interface,
	defaultOwner string,
) error {
	mode := config.DefaultLegacyImportMode
	if cfg != nil && strings.TrimSpace(cfg.HA.LegacyImportMode) != "" {
		mode = strings.ToLower(strings.TrimSpace(cfg.HA.LegacyImportMode))
	}
	if mode == "skip" {
		logger.Info("[HA] legacy_import_mode=skip，跳过启动期存量数据导入")
		return nil
	}
	opts := buildLegacyImportOptions(cfg, kubeClient, defaultOwner)
	if mode == "strict" {
		completed, err := listCompletedLegacyImportSteps(ctx, pgStore)
		if err != nil {
			return fmt.Errorf("查询存量迁移状态失败: %w", err)
		}
		if hasUncompletedLegacyLocalSteps(completed) {
			opts.RequireDataDir = true
		}
	}
	res, err := store.RunLegacyImport(ctx, pgStore, cipher, opts)
	if err != nil {
		return err
	}
	if len(res.Imported) > 0 {
		logger.Info("[HA] 已幂等迁移存量状态项: %v", res.Imported)
	}
	if mode == "auto" && len(res.Skipped) > 0 {
		completed, err := listCompletedLegacyImportSteps(ctx, pgStore)
		if err != nil {
			logger.Warn("[HA] 查询存量迁移状态失败，无法校验已跳过项: %v", err)
		} else if uncompleted := uncompletedSkippedSteps(res.Skipped, completed); len(uncompleted) > 0 {
			logger.Warn("[HA] 警告：legacy_import_mode=auto，以下尚未完成的本地存量文件导入步骤因数据目录或文件缺失被跳过（若从 PVC 升级请先运行 --migrate-legacy --require-legacy-dir）: %s", strings.Join(uncompleted, ", "))
		}
	}
	return nil
}

func listCompletedLegacyImportSteps(ctx context.Context, pgStore *store.PostgresStore) (map[string]bool, error) {
	return store.ListCompletedLegacyImports(ctx, pgStore)
}

func ensureNonEmptyLegacyDataDir(dataDir string) error {
	clean := strings.TrimSpace(dataDir)
	if clean == "" {
		clean = "./data"
	}
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("存量数据目录不存在 (require_data_dir=true): %s", clean)
		}
		return fmt.Errorf("检查存量数据目录失败 (%s): %w", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("存量数据路径不是目录 (require_data_dir=true): %s", clean)
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return fmt.Errorf("读取存量数据目录失败 (%s): %w", clean, err)
	}
	for _, ent := range entries {
		if ent.Name() == "lost+found" {
			continue
		}
		return nil
	}
	return fmt.Errorf("存量数据目录为空 (请确认已挂载包含存量数据的旧 PVC，而非空卷): %s", clean)
}

func hasUncompletedLegacyLocalSteps(completed map[string]bool) bool {
	if completed[store.LegacyImportSentinelKey] {
		return false
	}
	for _, key := range legacyLocalStepKeys {
		if !completed[key] {
			return true
		}
	}
	return false
}

func uncompletedSkippedSteps(skipped []string, completed map[string]bool) []string {
	var out []string
	for _, s := range skipped {
		if !completed[s] {
			out = append(out, s)
		}
	}
	return out
}

// CloseHARuntime 优雅关闭全局 PostgreSQL 与 Valkey/Redis 连接池并清空引用
func CloseHARuntime() error {
	haMu.Lock()
	rt := HA
	HA = nil
	haMu.Unlock()
	clearRBACLocalCache()
	invalidateAllAIConfigLocalCaches()
	if rt == nil {
		return nil
	}
	var errs []string
	if rt.Redis != nil {
		if err := rt.Redis.Close(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if rt.Postgres != nil {
		if err := rt.Postgres.Close(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("关闭 HARuntime 异常: %s", strings.Join(errs, "; "))
	}
	return nil
}

// PublishInvalidate 向集群广播缓存失效主题（格式 {"topic": "...", "sender": "..."}）
func PublishInvalidate(ctx context.Context, topic string) {
	rt := GetHARuntime()
	if rt == nil || rt.Redis == nil || strings.TrimSpace(topic) == "" {
		return
	}
	payload := map[string]string{
		"topic":  strings.TrimSpace(topic),
		"sender": rt.PodName,
	}
	if err := rt.Redis.Publish(ctx, store.RedisChannelInvalidate, payload); err != nil {
		logger.Warn("[HA] 广播缓存失效主题 %s 失败: %v", topic, err)
	}
}

func collectLegacyMasterSecrets(cfg *config.AppConfig, kubeClient kubernetes.Interface) []string {
	var out []string
	if env := strings.TrimSpace(os.Getenv("KUBEA_SECRET_KEY")); env != "" {
		out = append(out, env)
	}
	hostsDir := "./data"
	if cfg != nil && strings.TrimSpace(cfg.HostsFile) != "" {
		hostsDir = filepath.Dir(cfg.HostsFile)
	}
	if raw, err := os.ReadFile(filepath.Join(hostsDir, ".host_master_key")); err == nil {
		if s := strings.TrimSpace(string(raw)); s != "" {
			out = append(out, s)
		}
	}
	if kubeClient != nil {
		if cmRaw, ok := readRuntimeStateFromConfigMap(kubeClient, RuntimeStateKeyHostMasterKey); ok {
			if s := strings.TrimSpace(string(cmRaw)); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func resolveLegacyOwnerUserID(ctx context.Context, iam store.IAMRepository, cfg *config.AppConfig) string {
	if iam == nil {
		return ""
	}
	username := strings.TrimSpace(config.AdminUser)
	if cfg != nil && strings.TrimSpace(cfg.Auth.Username) != "" {
		username = strings.TrimSpace(cfg.Auth.Username)
	}
	if username == "" {
		username = "admin"
	}
	if u, err := iam.GetUserByUsername(ctx, username); err == nil && u != nil {
		return u.ID
	}
	return ""
}
