package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	legacyImportLockName    = "kubea_legacy_import"
	legacyImportLockTimeout = "60s"
	// LegacyImportSentinelKey 标记离线存量迁移已正式完成割接（即使部分可选 JSON 文件当时不存在，strict 模式也不再重复阻断启动）
	LegacyImportSentinelKey = "__legacy_cutover_completed__"

	// PlatformKVKey* 标准化的全局配置键名（与 platform_kv_configs 表对应）
	PlatformKVKeyMonitorSLASettings    = "monitor_sla_settings"
	PlatformKVKeyMonitorSLO            = "monitor_slo"
	PlatformKVKeyDumpConfig            = "dump_config"
	PlatformKVKeyAgentSceneSettings    = "agent_scene_settings"
	PlatformKVKeyAgentEffortV2Migrated = "agent_effort_v2_migrated"
	PlatformKVKeyAgentSidecarSettings  = "agent_sidecar_settings"
	PlatformKVKeyAgentSkillsDisabled   = "agent_skills_disabled"
	PlatformKVKeyApmDatasources        = "apm_datasources"
)

// LegacyImportOptions 配置存量状态一次性迁移的路径与 K8s 客户端依赖
type LegacyImportOptions struct {
	DataDir               string
	WorkDir               string
	RequireDataDir        bool
	RecordCutoverSentinel bool
	KubeClient            kubernetes.Interface
	Namespace             string
	ConfigMapName         string
	ApmSecretName         string
	DefaultOwnerUserID    string
	HostsFile             string
	HostAuditFile         string
	PlatformAuditFile     string
	NotifiersFile         string
	ProvidersFile         string
	SidecarSettingsFile   string
	SkillsStateFile       string
	SessionsFile          string
	AgentAuditFile        string
	AlertReportsFile      string
	SchedulesFile         string
	ScheduleRunsFile      string
	SLASettingsFile       string
	SilencesFile          string
	AlertStatesFile       string
	MonitorSLOFile        string
	OOMWindowsFile        string
	LogSavedViewsFile     string
	ApmDatasourcesFile    string
}

// LegacyImportStepMetric 单步存量迁移的来源条数、入库条数与执行状态指标
type LegacyImportStepMetric struct {
	SourceCount   int    `json:"source_count"`
	ImportedCount int    `json:"imported_count"`
	Status        string `json:"status"` // completed | skipped
	Source        string `json:"source,omitempty"`
}

// LegacyImportResult 汇总一次性存量迁移结果
type LegacyImportResult struct {
	Imported    map[string]int                    `json:"imported"`
	Skipped     []string                          `json:"skipped"`
	StepMetrics map[string]LegacyImportStepMetric `json:"step_metrics,omitempty"`
}

type legacyImportPlan struct {
	sourceDesc  string
	checksum    string
	sourceCount int
	exec        func(context.Context, *sql.Tx) (int, error)
}

type legacyImportRunner struct {
	pg         *PostgresStore
	cipher     *SecretCipher
	opts       LegacyImportOptions
	kvRepo     *PostgresKVConfigRepo
	hostRepo   *PostgresHostRepo
	alertRepo  *PostgresAlertRepo
	oomRepo    *PostgresOOMRepo
	agentRepo  *PostgresAgentRepo
	auditRepo  *PostgresAuditRepo
	cmData     map[string]string
	secretData map[string][]byte
}

// acquireLegacyImportLock 在独立短生命周期单连接（或注入连接）上申请 PostgreSQL 会话级咨询锁，并返回该独占 *sql.Conn。
// 生产模式将锁、状态查询与导入事务绑定至同一条 pinned *sql.Conn，一旦持锁连接断开后续写库立即失败，彻底消除断连无锁写入风险。
func acquireLegacyImportLock(ctx context.Context, pgStore *PostgresStore) (lockConn *sql.Conn, release func(), err error) {
	lockKey := advisoryLockKey(legacyImportLockName)

	dedicatedDB, derr := pgStore.openDedicatedSession()
	if derr != nil {
		return nil, nil, fmt.Errorf("打开 PostgreSQL 导入锁独占连接失败: %w", derr)
	}
	if dedicatedDB != nil {
		conn, cerr := dedicatedDB.Conn(ctx)
		if cerr != nil {
			_ = dedicatedDB.Close()
			return nil, nil, fmt.Errorf("获取 PostgreSQL 导入锁独占会话连接失败: %w", wrapDBError(cerr))
		}
		lockCtx, cancel := context.WithTimeout(ctx, 65*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(lockCtx, fmt.Sprintf("SET lock_timeout = '%s'", legacyImportLockTimeout)); err != nil {
			_ = conn.Close()
			_ = dedicatedDB.Close()
			return nil, nil, fmt.Errorf("设置存量导入锁超时失败: %w", wrapDBError(err))
		}
		if _, err := conn.ExecContext(lockCtx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
			_ = conn.Close()
			_ = dedicatedDB.Close()
			return nil, nil, fmt.Errorf("申请存量导入锁 %s 失败: %w", legacyImportLockName, wrapDBError(err))
		}
		return conn, func() {
			relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer relCancel()
			_, _ = conn.ExecContext(relCtx, "SELECT pg_advisory_unlock($1)", lockKey)
			_ = conn.Close()
			_ = dedicatedDB.Close()
		}, nil
	}

	// 单测注入 sqlmock 模式（rawDSN 为空）：在主 DB 上获取 *sql.Conn 并在整轮导入中复用，解锁失败时返回 ErrBadConn 防止脏连接回池
	conn, err := pgStore.DB().Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("获取 PostgreSQL 导入锁连接失败: %w", err)
	}
	var locked bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&locked); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("申请存量导入锁 %s 失败: %w", legacyImportLockName, wrapDBError(err))
	}
	if !locked {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("等待存量导入锁 %s 超时", legacyImportLockName)
	}
	return conn, func() {
		relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer relCancel()
		if _, uerr := conn.ExecContext(relCtx, "SELECT pg_advisory_unlock($1)", lockKey); uerr != nil {
			_ = conn.Raw(func(_ any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}, nil
}

// RunLegacyImport 在 PostgreSQL 咨询锁保护下幂等执行一次性存量数据迁移。
// 已登记在 legacy_import_state 表中的导入项会自动跳过；含密钥凭据（hosts enc:v1:、provider api_key、APM clickhousePassword、notifier URL）统一重加密为 enc:v2:。
func RunLegacyImport(ctx context.Context, pgStore *PostgresStore, cipher *SecretCipher, opts LegacyImportOptions) (*LegacyImportResult, error) {
	if pgStore == nil || pgStore.DB() == nil {
		return nil, fmt.Errorf("PostgreSQL 未初始化")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
	}

	opts = normalizeLegacyImportOptions(opts)
	if opts.RequireDataDir {
		info, statErr := os.Stat(opts.DataDir)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return nil, fmt.Errorf("存量数据目录不存在 (require_data_dir=true): %s", opts.DataDir)
			}
			return nil, fmt.Errorf("检查存量数据目录失败 (%s): %w", opts.DataDir, statErr)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("存量数据路径不是目录 (require_data_dir=true): %s", opts.DataDir)
		}
	}

	lockConn, releaseLock, err := acquireLegacyImportLock(ctx, pgStore)
	if err != nil {
		return nil, err
	}
	defer releaseLock()

	r := &legacyImportRunner{
		pg:        pgStore,
		cipher:    cipher,
		opts:      opts,
		kvRepo:    NewPostgresKVConfigRepo(pgStore),
		hostRepo:  NewPostgresHostRepo(pgStore, cipher),
		alertRepo: NewPostgresAlertRepo(pgStore, cipher),
		oomRepo:   NewPostgresOOMRepo(pgStore),
		agentRepo: NewPostgresAgentRepo(pgStore, cipher),
		auditRepo: NewPostgresAuditRepo(pgStore),
	}
	r.preloadKubernetesState(ctx)
	r.registerLegacyHostMasterKeys()

	res := &LegacyImportResult{
		Imported:    make(map[string]int),
		Skipped:     make([]string, 0),
		StepMetrics: make(map[string]LegacyImportStepMetric),
	}

	steps := []struct {
		key     string
		prepare func() (*legacyImportPlan, error)
	}{
		{key: "hosts", prepare: r.prepareHosts},
		{key: "notifiers", prepare: r.prepareNotifiers},
		{key: "log_saved_views", prepare: r.prepareLogSavedViews},
		{key: "alert_silences", prepare: r.prepareSilences},
		{key: "alert_states", prepare: r.prepareAlertStates},
		{key: "monitor_slo", prepare: r.prepareMonitorSLO},
		{key: "monitor_sla_settings", prepare: r.prepareMonitorSLASettings},
		{key: "oom_dump_windows", prepare: r.prepareOOMWindows},
		{key: "agent_providers", prepare: r.prepareAgentProviders},
		{key: "agent_sidecar_settings", prepare: r.prepareAgentSidecarSettings},
		{key: "agent_skills", prepare: r.prepareAgentSkills},
		{key: "agent_sessions", prepare: r.prepareAgentSessions},
		{key: "agent_alert_reports", prepare: r.prepareAgentAlertReports},
		{key: "agent_schedules", prepare: r.prepareAgentSchedules},
		{key: "agent_schedule_runs", prepare: r.prepareAgentScheduleRuns},
		{key: "apm_datasources", prepare: r.prepareApmDatasources},
		{key: "audit_platform_logs", prepare: r.preparePlatformAudit},
		{key: "audit_host_logs", prepare: r.prepareHostAudit},
		{key: "audit_agent_logs", prepare: r.prepareAgentAudit},
	}

	for _, step := range steps {
		done, err := r.isImportDone(ctx, lockConn, step.key)
		if err != nil {
			return nil, err
		}
		if done {
			res.Skipped = append(res.Skipped, step.key)
			res.StepMetrics[step.key] = LegacyImportStepMetric{Status: "skipped"}
			continue
		}
		plan, err := step.prepare()
		if err != nil {
			return nil, fmt.Errorf("导入存量数据 [%s] 失败: %w", step.key, err)
		}
		if plan == nil || plan.sourceDesc == "" {
			res.Skipped = append(res.Skipped, step.key)
			res.StepMetrics[step.key] = LegacyImportStepMetric{Status: "skipped"}
			continue
		}
		tx, err := lockConn.BeginTx(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("开启存量导入事务 [%s] 失败: %w", step.key, err)
		}
		importedCount, err := plan.exec(ctx, tx)
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("导入存量数据 [%s] 失败: %w", step.key, err)
		}
		if err := r.markImportDoneTx(ctx, tx, step.key, plan.sourceDesc, importedCount, plan.checksum); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("提交存量导入事务 [%s] 失败: %w", step.key, err)
		}
		res.Imported[step.key] = importedCount
		res.StepMetrics[step.key] = LegacyImportStepMetric{
			SourceCount:   plan.sourceCount,
			ImportedCount: importedCount,
			Status:        "completed",
			Source:        plan.sourceDesc,
		}
	}
	if opts.RecordCutoverSentinel {
		if err := r.markImportDoneTx(ctx, lockConn, LegacyImportSentinelKey, "datadir:"+opts.DataDir, len(res.Imported), sha256Hex([]byte(opts.DataDir))); err != nil {
			return nil, fmt.Errorf("写入存量迁移完成标记失败: %w", err)
		}
	}
	return res, nil
}

// ListCompletedLegacyImports 查询已登记为 completed 的历史迁移步骤键集合
func ListCompletedLegacyImports(ctx context.Context, pgStore *PostgresStore) (map[string]bool, error) {
	completed := make(map[string]bool)
	if pgStore == nil || pgStore.DB() == nil {
		return completed, nil
	}
	qCtx, cancel := pgStore.WithTimeout(ctx)
	defer cancel()
	rows, err := pgStore.DB().QueryContext(qCtx, `SELECT import_key FROM legacy_import_state WHERE status = 'completed'`)
	if err != nil {
		return nil, wrapDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if scanErr := rows.Scan(&key); scanErr != nil {
			return nil, scanErr
		}
		completed[key] = true
	}
	return completed, wrapDBError(rows.Err())
}

func normalizeLegacyImportOptions(opts LegacyImportOptions) LegacyImportOptions {
	if strings.TrimSpace(opts.DataDir) == "" {
		opts.DataDir = "./data"
	}
	if strings.TrimSpace(opts.WorkDir) == "" {
		opts.WorkDir = "."
	}
	if strings.TrimSpace(opts.Namespace) == "" {
		opts.Namespace = "default"
	}
	if strings.TrimSpace(opts.ConfigMapName) == "" {
		opts.ConfigMapName = "kubea-runtime-state"
	}
	if strings.TrimSpace(opts.ApmSecretName) == "" {
		opts.ApmSecretName = "kubea-apm-datasources"
	}
	fillPath := func(cur, base, file string) string {
		if strings.TrimSpace(cur) != "" {
			return cur
		}
		return filepath.Join(base, file)
	}
	opts.HostsFile = fillPath(opts.HostsFile, opts.DataDir, "hosts.json")
	opts.HostAuditFile = fillPath(opts.HostAuditFile, opts.DataDir, "host_audit.jsonl")
	opts.PlatformAuditFile = fillPath(opts.PlatformAuditFile, opts.DataDir, "platform_audit.jsonl")
	opts.NotifiersFile = fillPath(opts.NotifiersFile, opts.DataDir, "notifiers.json")
	opts.ProvidersFile = fillPath(opts.ProvidersFile, opts.DataDir, "agent_providers.json")
	opts.SidecarSettingsFile = fillPath(opts.SidecarSettingsFile, opts.DataDir, "agent_sidecar_settings.json")
	opts.SkillsStateFile = fillPath(opts.SkillsStateFile, opts.DataDir, "agent_skills.json")
	opts.SessionsFile = fillPath(opts.SessionsFile, opts.DataDir, "agent_sessions.json")
	opts.AgentAuditFile = fillPath(opts.AgentAuditFile, opts.DataDir, "agent_audit.jsonl")
	opts.AlertReportsFile = fillPath(opts.AlertReportsFile, opts.DataDir, "agent_alert_reports.json")
	opts.SchedulesFile = fillPath(opts.SchedulesFile, opts.DataDir, "agent_schedules.json")
	opts.ScheduleRunsFile = fillPath(opts.ScheduleRunsFile, opts.DataDir, "agent_schedule_runs.json")
	opts.SLASettingsFile = fillPath(opts.SLASettingsFile, opts.DataDir, "monitor_sla_settings.json")
	opts.OOMWindowsFile = fillPath(opts.OOMWindowsFile, opts.DataDir, "oom_dump_windows.json")
	opts.LogSavedViewsFile = fillPath(opts.LogSavedViewsFile, opts.DataDir, "log_saved_views.json")
	opts.ApmDatasourcesFile = fillPath(opts.ApmDatasourcesFile, opts.DataDir, "apm_datasources.json")
	opts.SilencesFile = fillPath(opts.SilencesFile, opts.WorkDir, "silences.json")
	opts.AlertStatesFile = fillPath(opts.AlertStatesFile, opts.WorkDir, "alert_states.json")
	opts.MonitorSLOFile = fillPath(opts.MonitorSLOFile, opts.WorkDir, "monitor_slo.json")
	return opts
}

func (r *legacyImportRunner) preloadKubernetesState(ctx context.Context) {
	if r.opts.KubeClient == nil {
		return
	}
	kCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if cm, err := r.opts.KubeClient.CoreV1().ConfigMaps(r.opts.Namespace).Get(kCtx, r.opts.ConfigMapName, metav1.GetOptions{}); err == nil && cm != nil {
		r.cmData = cm.Data
	}
	if sec, err := r.opts.KubeClient.CoreV1().Secrets(r.opts.Namespace).Get(kCtx, r.opts.ApmSecretName, metav1.GetOptions{}); err == nil && sec != nil {
		r.secretData = sec.Data
	}
}

func (r *legacyImportRunner) registerLegacyHostMasterKeys() {
	if r.cipher == nil {
		return
	}
	for _, keyPath := range []string{
		filepath.Join(filepath.Dir(r.opts.HostsFile), ".host_master_key"),
		filepath.Join(r.opts.DataDir, ".host_master_key"),
	} {
		if raw, err := os.ReadFile(keyPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			r.cipher.AddLegacySecret(string(raw))
		}
	}
	if r.cmData != nil {
		if cmKey := strings.TrimSpace(r.cmData["host_master_key"]); cmKey != "" {
			r.cipher.AddLegacySecret(cmKey)
		}
	}
}

func (r *legacyImportRunner) isImportDone(ctx context.Context, exec sqlExecutor, key string) (bool, error) {
	var status string
	err := exec.QueryRowContext(ctx, `SELECT status FROM legacy_import_state WHERE import_key = $1`, key).Scan(&status)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, wrapDBError(err)
	}
	return status == "completed", nil
}

func (r *legacyImportRunner) markImportDoneTx(ctx context.Context, exec sqlExecutor, key, sourceDesc string, count int, checksum string) error {
	_, err := exec.ExecContext(ctx,
		`INSERT INTO legacy_import_state (import_key, source_desc, status, item_count, checksum, imported_at)
		 VALUES ($1, $2, 'completed', $3, $4, $5)
		 ON CONFLICT (import_key) DO UPDATE SET source_desc=EXCLUDED.source_desc, status='completed', item_count=EXCLUDED.item_count, checksum=EXCLUDED.checksum, imported_at=EXCLUDED.imported_at`,
		key, sourceDesc, count, checksum, time.Now().UTC(),
	)
	return wrapDBError(err)
}

func (r *legacyImportRunner) readConfigMapOrFile(cmKey, filePath string) ([]byte, string, string) {
	if r.cmData != nil {
		if rawStr, ok := r.cmData[cmKey]; ok && strings.TrimSpace(rawStr) != "" {
			b := []byte(rawStr)
			return b, "configmap:" + r.opts.ConfigMapName + "/" + cmKey, sha256Hex(b)
		}
	}
	return readLocalSource(filePath)
}

func readLocalSource(filePath string) ([]byte, string, string) {
	if strings.TrimSpace(filePath) == "" {
		return nil, "", ""
	}
	raw, err := os.ReadFile(filePath)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil, "", ""
	}
	return raw, "file:" + filePath, sha256Hex(raw)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r *legacyImportRunner) prepareKVSource(kvKey, cmKey, filePath string, fromCM bool) (*legacyImportPlan, error) {
	var raw []byte
	var src, sum string
	if fromCM {
		raw, src, sum = r.readConfigMapOrFile(cmKey, filePath)
	} else {
		raw, src, sum = readLocalSource(filePath)
	}
	if src == "" {
		return nil, nil
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("无效 JSON 内容 (%s)", src)
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: 1,
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			if _, err := r.kvRepo.setWithExec(ctx, tx, kvKey, string(raw), "legacy-import"); err != nil {
				return 0, err
			}
			return 1, nil
		},
	}, nil
}
