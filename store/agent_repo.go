package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AgentModelSpec 模型规格元数据
type AgentModelSpec struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	ContextWindow   int      `json:"context_window"`
	EffortLevels    []string `json:"effort_levels"`
	Note            string   `json:"note,omitempty"`
	DefaultDisabled bool     `json:"default_disabled,omitempty"`
}

// AgentProviderRecord AI 供应商持久化实体（数据库 api_key_enc 经 AES-256-GCM enc:v2: 加密）
type AgentProviderRecord struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Template     string           `json:"template"`
	Logo         string           `json:"logo,omitempty"`
	BaseURL      string           `json:"base_url"`
	APIProtocol  string           `json:"api_protocol,omitempty"`
	AuthStyle    string           `json:"auth_style"`
	APIKey       string           `json:"api_key,omitempty"`
	Models       []AgentModelSpec `json:"models"`
	Enabled      bool             `json:"enabled"`
	OwnerUserID  string           `json:"owner_user_id,omitempty"`
	OwnerScope   string           `json:"owner_scope,omitempty"`
	ShareMode    string           `json:"share_mode,omitempty"`
	SharedModels []string         `json:"shared_models,omitempty"`
	ModelPricing json.RawMessage  `json:"model_pricing,omitempty"`
	CreatedAt    string           `json:"created_at"`
	UpdatedAt    string           `json:"updated_at"`
}

// AgentSessionRecord AI 会话元数据实体（支持 owner_user_id 租户/用户隔离及来源绑定）
type AgentSessionRecord struct {
	ID                   string          `json:"id"`
	OwnerUserID          string          `json:"owner_user_id"`
	SdkSessionID         string          `json:"sdk_session_id"`
	Title                string          `json:"title"`
	TitleSource          string          `json:"title_source,omitempty"`
	Kind                 string          `json:"kind,omitempty"`
	SourceCluster        string          `json:"source_cluster,omitempty"`
	SourceNamespace      string          `json:"source_namespace,omitempty"`
	SourceRef            string          `json:"source_ref,omitempty"`
	WorkspaceID          string          `json:"workspace_id,omitempty"`
	ProviderID           string          `json:"provider_id"`
	ProviderName         string          `json:"provider_name"`
	ModelID              string          `json:"model_id"`
	Effort               string          `json:"effort"`
	SubagentEnabled      *bool           `json:"subagent_enabled,omitempty"`
	SubagentProviderID   string          `json:"subagent_provider_id,omitempty"`
	SubagentProviderName string          `json:"subagent_provider_name,omitempty"`
	SubagentModelID      string          `json:"subagent_model_id,omitempty"`
	SubagentEffort       string          `json:"subagent_effort,omitempty"`
	ProviderOwnerID      string          `json:"provider_owner_id,omitempty"`
	ModelLabel           string          `json:"model_label,omitempty"`
	ForkedFromSessionID  string          `json:"forked_from_session_id,omitempty"`
	TotalInputTokens     int64           `json:"total_input_tokens"`
	TotalOutputTokens    int64           `json:"total_output_tokens"`
	TotalCostUSD         float64         `json:"total_cost_usd"`
	LastContextTokens    int64           `json:"last_context_tokens,omitempty"`
	LastContextWindow    int             `json:"last_context_window,omitempty"`
	LastContextUsage     json.RawMessage `json:"last_context_usage,omitempty"`
	CreatedAt            string          `json:"created_at"`
	UpdatedAt            string          `json:"updated_at"`
	UpdatedAtTime        time.Time       `json:"-"`
}

// AgentFollowUp 告警分诊追问记录
type AgentFollowUp struct {
	Ts   string `json:"ts"`
	Text string `json:"text"`
}

// AgentAlertReportRecord 告警分诊报告实体（含 owner_pod 与 heartbeat_at 心跳字段）
type AgentAlertReportRecord struct {
	ID                 string            `json:"id"`
	Fingerprint        string            `json:"fingerprint"`
	StartsAt           string            `json:"starts_at"`
	AlertName          string            `json:"alertname"`
	Severity           string            `json:"severity"`
	Cluster            string            `json:"cluster,omitempty"`
	Namespace          string            `json:"namespace,omitempty"`
	Labels             map[string]string `json:"labels"`
	Annotations        map[string]string `json:"annotations"`
	Status             string            `json:"status"`
	ReportMD           string            `json:"report_md,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	ProviderName       string            `json:"provider_name,omitempty"`
	Model              string            `json:"model,omitempty"`
	Effort             string            `json:"effort,omitempty"`
	InputTokens        int64             `json:"input_tokens,omitempty"`
	OutputTokens       int64             `json:"output_tokens,omitempty"`
	CostUSD            float64           `json:"cost_usd,omitempty"`
	Error              string            `json:"error,omitempty"`
	Occurrences        int               `json:"occurrences"`
	LastOccurAt        string            `json:"last_occur_at,omitempty"`
	ResolvedAt         string            `json:"resolved_at,omitempty"`
	FollowUps          []AgentFollowUp   `json:"follow_ups"`
	FollowUpCount      int               `json:"follow_up_count,omitempty"`
	RemediationActions json.RawMessage   `json:"remediation_actions"`
	OwnerPod           string            `json:"owner_pod,omitempty"`
	HeartbeatAt        *time.Time        `json:"heartbeat_at,omitempty"`
	CreatedAt          time.Time         `json:"created_at"`
	FinishedAt         *time.Time        `json:"finished_at,omitempty"`
}

// SessionListFilter AI 会话分页查询条件（支持精确 RBAC 范围下推及 updated_at+id 复合游标）
type SessionListFilter struct {
	OwnerUserID                string
	IncludeSystemKinds         bool
	EnforceRBACScope           bool
	AllowScheduleSessions      bool
	AllowAllInvestigate        bool
	AllowedInvestigateClusters []string
	IncludeEmptyInvestigate    bool
	Before                     *time.Time
	BeforeID                   string
	Limit                      int
}

// ReportSummaryFilter 告警分诊报告摘要查询条件
type ReportSummaryFilter struct {
	Status                   string
	Cluster                  string
	IncludeEmptyCluster      bool
	RestrictClusters         bool
	AllowedClusters          []string
	Namespace                string
	OnlyExecutingRemediation bool
	Limit                    int
}

// AgentRemediationExecRecord 自动自愈执行日志（驱动单负载冷却与小时全局上限）
type AgentRemediationExecRecord struct {
	ID         int64     `json:"id"`
	OwnerKey   string    `json:"owner_key"`
	Cluster    string    `json:"cluster"`
	Namespace  string    `json:"namespace"`
	ExecutedAt time.Time `json:"executed_at"`
}

// AgentScheduleRecord AI 定时巡检任务定义
type AgentScheduleRecord struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Builtin            bool     `json:"builtin"`
	Enabled            bool     `json:"enabled"`
	Cron               string   `json:"cron"`
	Timezone           string   `json:"timezone"`
	Prompt             string   `json:"prompt"`
	ProviderID         string   `json:"provider_id"`
	ModelID            string   `json:"model_id"`
	Effort             string   `json:"effort"`
	GenerateHTMLReport bool     `json:"generate_html_report"`
	NotifyMode         string   `json:"notify_mode"`
	WeComTargets       []string `json:"wecom_targets"`
	AllowWeComTool     bool     `json:"allow_wecom_tool"`
	MaxTurns           int      `json:"max_turns"`
	TimeoutMinutes     int      `json:"timeout_minutes"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// AgentScheduleRunRecord AI 定时巡检运行记录（含 owner_pod、heartbeat_at、report_object_key 与 report_html）
type AgentScheduleRunRecord struct {
	ID              string     `json:"id"`
	ScheduleID      string     `json:"schedule_id"`
	ScheduleName    string     `json:"schedule_name"`
	Trigger         string     `json:"trigger"`
	Status          string     `json:"status"`
	HealthLevel     string     `json:"health_level"`
	SessionID       string     `json:"session_id"`
	ReportFile      string     `json:"report_file"`
	ReportObjectKey string     `json:"report_object_key,omitempty"`
	ReportHTML      string     `json:"report_html,omitempty"`
	HasHTMLReport   bool       `json:"has_html_report"`
	SummaryMarkdown string     `json:"summary_markdown"`
	WeComStatus     string     `json:"wecom_status"`
	WeComDetail     string     `json:"wecom_detail"`
	ProviderName    string     `json:"provider_name"`
	ModelID         string     `json:"model_id"`
	InputTokens     int64      `json:"input_tokens"`
	OutputTokens    int64      `json:"output_tokens"`
	CostUSD         float64    `json:"cost_usd"`
	Error           string     `json:"error"`
	OwnerPod        string     `json:"owner_pod,omitempty"`
	HeartbeatAt     *time.Time `json:"heartbeat_at,omitempty"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	DurationMs      int64      `json:"duration_ms"`
}

// AgentRepository AI 供应商、会话、分诊报告、自愈日志与定时巡检存储契约
type AgentRepository interface {
	ListProviders(ctx context.Context) ([]AgentProviderRecord, error)
	GetProvider(ctx context.Context, id string) (*AgentProviderRecord, error)
	UpsertProvider(ctx context.Context, p *AgentProviderRecord) error
	DeleteProvider(ctx context.Context, id string) error

	ListSessions(ctx context.Context, ownerUserID string) ([]AgentSessionRecord, error)
	ListSessionsPage(ctx context.Context, filter SessionListFilter) ([]AgentSessionRecord, bool, error)
	ListPendingTitleSessions(ctx context.Context, limit int) ([]AgentSessionRecord, error)
	GetSession(ctx context.Context, id string) (*AgentSessionRecord, error)
	UpsertSession(ctx context.Context, s *AgentSessionRecord) error
	UpdateSessionOwnerIfEmpty(ctx context.Context, id, ownerUserID string) error
	TouchSessionAfterTurn(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64) error
	UpdateSessionTitle(ctx context.Context, id, title, source string, touchUpdatedAt bool) error
	DeleteSession(ctx context.Context, id string) error
	DeleteExpiredSystemSessions(ctx context.Context, cutoff time.Time) (int64, error)

	ListReports(ctx context.Context, cluster, namespace string, limit int) ([]AgentAlertReportRecord, error)
	ListReportSummaries(ctx context.Context, filter ReportSummaryFilter) ([]AgentAlertReportRecord, error)
	GetReport(ctx context.Context, id string) (*AgentAlertReportRecord, error)
	GetReportByKey(ctx context.Context, fingerprint, startsAt string) (*AgentAlertReportRecord, error)
	GetLatestReportByAlertName(ctx context.Context, alertname string) (*AgentAlertReportRecord, error)
	GetReportBySessionID(ctx context.Context, sessionID string) (*AgentAlertReportRecord, error)
	IncrementReportOccurrence(ctx context.Context, id, lastOccurAt string) error
	UpsertReport(ctx context.Context, rep *AgentAlertReportRecord) error
	UpdateReportTx(ctx context.Context, reportID string, fn func(*AgentAlertReportRecord) error) (*AgentAlertReportRecord, error)
	UpdateReportHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error
	ReclaimStaleRunningReports(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)
	DeleteReport(ctx context.Context, id string) error
	DeleteReports(ctx context.Context, ids []string) (int64, error)
	DeleteReportsByStatusSQL(ctx context.Context, status string) (int64, error)
	SweepExpiredReportsSQL(ctx context.Context, cutoff time.Time) (int64, error)

	RecordRemediationExec(ctx context.Context, entry AgentRemediationExecRecord) error
	TryReserveRemediationQuota(ctx context.Context, ownerKey, cluster, namespace string, maxPerHour int, cooldown time.Duration, now time.Time) (int64, string, error)
	DeleteRemediationExecByID(ctx context.Context, id int64) error
	ListRemediationExecSince(ctx context.Context, since time.Time) ([]AgentRemediationExecRecord, error)
	PruneRemediationExecBefore(ctx context.Context, before time.Time) (int64, error)

	ListSchedules(ctx context.Context) ([]AgentScheduleRecord, error)
	GetSchedule(ctx context.Context, id string) (*AgentScheduleRecord, error)
	UpsertSchedule(ctx context.Context, s *AgentScheduleRecord) error
	SetScheduleEnabled(ctx context.Context, id string, enabled bool) error
	DeleteSchedule(ctx context.Context, id string) error

	CreateScheduleRun(ctx context.Context, run *AgentScheduleRunRecord) error
	CreateScheduleRunIfIdle(ctx context.Context, rec *AgentScheduleRunRecord) error
	UpdateScheduleRun(ctx context.Context, run *AgentScheduleRunRecord) error
	UpdateScheduleRunHeartbeat(ctx context.Context, id, ownerPod string, at time.Time) error
	GetScheduleRun(ctx context.Context, id string) (*AgentScheduleRunRecord, error)
	ListScheduleRuns(ctx context.Context, scheduleID, status string, limit int) ([]AgentScheduleRunRecord, error)
	LatestRunBySchedule(ctx context.Context) ([]AgentScheduleRunRecord, error)
	ReclaimStaleScheduleRuns(ctx context.Context, staleBefore time.Time, errMsg string) (int64, error)
	PruneScheduleRunsKeep(ctx context.Context, maxKeep int) (int64, error)
}

// AgentSessionContextUpdater 可选扩展契约：在回合结束时持久化最新上下文窗口快照
type AgentSessionContextUpdater interface {
	UpdateSessionContextUsage(ctx context.Context, id string, lastContextTokens int64, lastContextWindow int, lastContextUsage json.RawMessage) error
}

// AgentSessionSubagentUpdater 可选扩展契约：更新会话的子代理模型与来源归属元数据
type AgentSessionSubagentUpdater interface {
	UpdateSessionSubagent(ctx context.Context, id, subProviderID, subProviderName, subModelID, subEffort, providerOwnerID, modelLabel string) error
}

type AgentSessionSubagentBinding struct {
	Enabled                               *bool
	ProviderID, ProviderName, ModelID, Effort string
	MainProviderOwnerID, MainModelLabel       string
	ClearMainProviderOwner                    bool
}

type AgentSessionBindingCommitter interface {
	CommitSessionBinding(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, sub *AgentSessionSubagentBinding) error
}

// AgentSessionTurnFencer 可选扩展契约：按回合代次围栏更新会话活动回合与模型绑定，防止失租旧回合覆盖新回合。
type AgentSessionTurnFencer interface {
	MarkSessionActiveTurn(ctx context.Context, sessionID, turnID string, startedAt time.Time) error
	TouchSessionAfterTurnIfOwned(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, expectedTurnID string) (bool, error)
	CommitSessionBindingIfOwned(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, sub *AgentSessionSubagentBinding, expectedTurnID string) (bool, error)
}

// PostgresAgentRepo 基于 PostgreSQL + SecretCipher 的 AgentRepository 实现
type PostgresAgentRepo struct {
	pg     *PostgresStore
	cipher *SecretCipher
}

// NewPostgresAgentRepo 创建 PostgreSQL AI 领域仓库实例
func NewPostgresAgentRepo(pg *PostgresStore, cipher *SecretCipher) *PostgresAgentRepo {
	return &PostgresAgentRepo{pg: pg, cipher: cipher}
}

const agentProviderSelectColumns = `SELECT id, name, template, logo, base_url, api_protocol, auth_style, api_key_enc, models_json, enabled, owner_user_id, owner_scope, share_mode, shared_models_json, model_pricing_json, created_at, updated_at FROM agent_providers`

func (r *PostgresAgentRepo) ListProviders(ctx context.Context) ([]AgentProviderRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	rows, err := r.pg.DB().QueryContext(qCtx,
		agentProviderSelectColumns+` ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return []AgentProviderRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentProviderRecord, 0)
	for rows.Next() {
		p, serr := r.scanProvider(rows)
		if serr != nil {
			return []AgentProviderRecord{}, serr
		}
		out = append(out, *p)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) GetProvider(ctx context.Context, id string) (*AgentProviderRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.scanProvider(r.pg.DB().QueryRowContext(qCtx,
		agentProviderSelectColumns+` WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func (r *PostgresAgentRepo) scanProvider(scanner interface{ Scan(dest ...any) error }) (*AgentProviderRecord, error) {
	var p AgentProviderRecord
	var keyEnc, modelsJSON, sharedModelsRaw, modelPricingRaw string
	var createdAt, updatedAt time.Time
	if err := scanner.Scan(
		&p.ID, &p.Name, &p.Template, &p.Logo, &p.BaseURL, &p.APIProtocol, &p.AuthStyle, &keyEnc, &modelsJSON, &p.Enabled,
		&p.OwnerUserID, &p.OwnerScope, &p.ShareMode, &sharedModelsRaw, &modelPricingRaw,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	p.APIProtocol = strings.TrimSpace(p.APIProtocol)
	if p.APIProtocol == "" {
		p.APIProtocol = "anthropic-messages"
	}
	if keyEnc != "" {
		if r.cipher == nil {
			return nil, ErrSecretKeyMissing
		}
		plain, _, err := r.cipher.DecryptCompat(keyEnc)
		if err != nil {
			return nil, err
		}
		p.APIKey = plain
	}
	p.Models = []AgentModelSpec{}
	if strings.TrimSpace(modelsJSON) != "" {
		_ = json.Unmarshal([]byte(modelsJSON), &p.Models)
		if p.Models == nil {
			p.Models = []AgentModelSpec{}
		}
		for i := range p.Models {
			if p.Models[i].EffortLevels == nil {
				p.Models[i].EffortLevels = []string{}
			}
		}
	}
	p.OwnerUserID = strings.TrimSpace(p.OwnerUserID)
	p.OwnerScope = strings.TrimSpace(p.OwnerScope)
	if p.OwnerScope == "" {
		p.OwnerScope = "platform"
	}
	if p.OwnerScope == "platform" {
		p.OwnerUserID = ""
	}
	p.ShareMode = strings.TrimSpace(p.ShareMode)
	if p.ShareMode == "" {
		if p.OwnerScope == "platform" {
			p.ShareMode = "all_users"
		} else {
			p.ShareMode = "private"
		}
	}
	p.SharedModels = []string{}
	if strings.TrimSpace(sharedModelsRaw) != "" {
		_ = json.Unmarshal([]byte(sharedModelsRaw), &p.SharedModels)
		if p.SharedModels == nil {
			p.SharedModels = []string{}
		}
	}
	if trimmedPricing := strings.TrimSpace(modelPricingRaw); trimmedPricing != "" && trimmedPricing != "null" {
		p.ModelPricing = json.RawMessage(trimmedPricing)
	}
	p.CreatedAt = formatRFC3339UTC(createdAt)
	p.UpdatedAt = formatRFC3339UTC(updatedAt)
	return &p, nil
}

func (r *PostgresAgentRepo) UpsertProvider(ctx context.Context, p *AgentProviderRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertProviderWithExec(qCtx, r.pg.DB(), p)
}

func normalizeProviderJSONObject(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || !json.Valid(trimmed) {
		return "{}"
	}
	return string(trimmed)
}

func (r *PostgresAgentRepo) upsertProviderWithExec(ctx context.Context, exec sqlExecutor, p *AgentProviderRecord) error {
	if p == nil || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.BaseURL) == "" {
		return fmt.Errorf("%w: provider name and base_url are required", ErrValidation)
	}
	if strings.TrimSpace(p.ID) == "" {
		p.ID = "p-" + uuid.NewString()[:8]
	}
	var keyEnc string
	if p.APIKey != "" {
		if r.cipher == nil {
			return ErrSecretKeyMissing
		}
		var err error
		keyEnc, err = r.cipher.EncryptIfPlain(p.APIKey)
		if err != nil {
			return err
		}
	}
	if p.Models == nil {
		p.Models = []AgentModelSpec{}
	}
	modelsRaw, _ := json.Marshal(p.Models)
	p.OwnerUserID = strings.TrimSpace(p.OwnerUserID)
	p.OwnerScope = strings.TrimSpace(p.OwnerScope)
	if p.OwnerScope == "" {
		p.OwnerScope = "platform"
	}
	if p.OwnerScope == "platform" {
		p.OwnerUserID = ""
	}
	p.ShareMode = strings.TrimSpace(p.ShareMode)
	if p.ShareMode == "" {
		if p.OwnerScope == "platform" {
			p.ShareMode = "all_users"
		} else {
			p.ShareMode = "private"
		}
	}
	if p.SharedModels == nil {
		p.SharedModels = []string{}
	}
	sharedModelsRaw, _ := json.Marshal(p.SharedModels)
	modelPricingArg := normalizeProviderJSONObject(p.ModelPricing)
	createdAt := parseFlexibleTime(p.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(p.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(p.UpdatedAt)
	}

	p.APIProtocol = strings.TrimSpace(p.APIProtocol)
	if p.APIProtocol == "" {
		p.APIProtocol = "anthropic-messages"
	}
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_providers (id, name, template, logo, base_url, api_protocol, auth_style, api_key_enc, models_json, enabled, owner_user_id, owner_scope, share_mode, shared_models_json, model_pricing_json, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		 ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, template=EXCLUDED.template, logo=EXCLUDED.logo, base_url=EXCLUDED.base_url, api_protocol=EXCLUDED.api_protocol, auth_style=EXCLUDED.auth_style, api_key_enc=EXCLUDED.api_key_enc, models_json=EXCLUDED.models_json, enabled=EXCLUDED.enabled, owner_user_id=EXCLUDED.owner_user_id, owner_scope=EXCLUDED.owner_scope, share_mode=EXCLUDED.share_mode, shared_models_json=EXCLUDED.shared_models_json, model_pricing_json=EXCLUDED.model_pricing_json, updated_at=EXCLUDED.updated_at`,
		p.ID, strings.TrimSpace(p.Name), p.Template, p.Logo, strings.TrimSpace(p.BaseURL), p.APIProtocol, p.AuthStyle,
		keyEnc, string(modelsRaw), p.Enabled, p.OwnerUserID, p.OwnerScope, p.ShareMode, string(sharedModelsRaw), modelPricingArg, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	p.CreatedAt = formatRFC3339UTC(createdAt)
	p.UpdatedAt = formatRFC3339UTC(updatedAt)
	return nil
}

func (r *PostgresAgentRepo) DeleteProvider(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_providers WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

const agentSessionSelectColumns = `SELECT id, owner_user_id, sdk_session_id, title, title_source, kind, source_cluster, source_namespace, source_ref, workspace_id, provider_id, provider_name, model_id, effort, subagent_enabled, subagent_provider_id, subagent_provider_name, subagent_model_id, subagent_effort, provider_owner_id, model_label, forked_from_session_id, total_input_tokens, total_output_tokens, total_cost_usd, created_at, updated_at FROM agent_sessions`
const agentSessionDetailSelectColumns = `SELECT id, owner_user_id, sdk_session_id, title, title_source, kind, source_cluster, source_namespace, source_ref, workspace_id, provider_id, provider_name, model_id, effort, subagent_enabled, subagent_provider_id, subagent_provider_name, subagent_model_id, subagent_effort, provider_owner_id, model_label, forked_from_session_id, total_input_tokens, total_output_tokens, total_cost_usd, created_at, updated_at, last_context_tokens, last_context_window, last_context_usage_json FROM agent_sessions`

func (r *PostgresAgentRepo) ListSessions(ctx context.Context, ownerUserID string) ([]AgentSessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	query := agentSessionSelectColumns
	var args []any
	if uid := strings.TrimSpace(ownerUserID); uid != "" {
		query += ` WHERE owner_user_id = $1`
		args = append(args, uid)
	}
	query += ` ORDER BY updated_at DESC, id ASC`
	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentSessionRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionRecord, 0)
	for rows.Next() {
		s, serr := scanAgentSession(rows)
		if serr != nil {
			return []AgentSessionRecord{}, serr
		}
		out = append(out, *s)
	}
	return out, wrapDBError(rows.Err())
}

func (r *PostgresAgentRepo) GetSession(ctx context.Context, id string) (*AgentSessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return scanAgentSessionDetail(r.pg.DB().QueryRowContext(qCtx,
		agentSessionDetailSelectColumns+` WHERE id = $1`,
		strings.TrimSpace(id),
	))
}

func scanAgentSessionDetail(row interface{ Scan(dest ...any) error }) (*AgentSessionRecord, error) {
	var s AgentSessionRecord
	var createdAt, updatedAt time.Time
	var ctxUsageRaw sql.NullString
	var subEnabled sql.NullBool
	if err := row.Scan(
		&s.ID, &s.OwnerUserID, &s.SdkSessionID, &s.Title, &s.TitleSource, &s.Kind,
		&s.SourceCluster, &s.SourceNamespace, &s.SourceRef, &s.WorkspaceID,
		&s.ProviderID, &s.ProviderName, &s.ModelID, &s.Effort,
		&subEnabled, &s.SubagentProviderID, &s.SubagentProviderName, &s.SubagentModelID, &s.SubagentEffort,
		&s.ProviderOwnerID, &s.ModelLabel, &s.ForkedFromSessionID,
		&s.TotalInputTokens, &s.TotalOutputTokens, &s.TotalCostUSD, &createdAt, &updatedAt,
		&s.LastContextTokens, &s.LastContextWindow, &ctxUsageRaw,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if subEnabled.Valid {
		v := subEnabled.Bool
		s.SubagentEnabled = &v
	}
	if ctxUsageRaw.Valid && strings.TrimSpace(ctxUsageRaw.String) != "" && strings.TrimSpace(ctxUsageRaw.String) != "null" {
		s.LastContextUsage = json.RawMessage(strings.TrimSpace(ctxUsageRaw.String))
	}
	s.CreatedAt = formatRFC3339UTC(createdAt)
	s.UpdatedAt = formatRFC3339UTC(updatedAt)
	s.UpdatedAtTime = updatedAt.UTC()
	return &s, nil
}

func scanAgentSession(row interface{ Scan(dest ...any) error }) (*AgentSessionRecord, error) {
	var s AgentSessionRecord
	var createdAt, updatedAt time.Time
	var subEnabled sql.NullBool
	if err := row.Scan(
		&s.ID, &s.OwnerUserID, &s.SdkSessionID, &s.Title, &s.TitleSource, &s.Kind,
		&s.SourceCluster, &s.SourceNamespace, &s.SourceRef, &s.WorkspaceID,
		&s.ProviderID, &s.ProviderName, &s.ModelID, &s.Effort,
		&subEnabled, &s.SubagentProviderID, &s.SubagentProviderName, &s.SubagentModelID, &s.SubagentEffort,
		&s.ProviderOwnerID, &s.ModelLabel, &s.ForkedFromSessionID,
		&s.TotalInputTokens, &s.TotalOutputTokens, &s.TotalCostUSD, &createdAt, &updatedAt,
	); err != nil {
		return nil, wrapDBError(err)
	}
	if subEnabled.Valid {
		v := subEnabled.Bool
		s.SubagentEnabled = &v
	}
	s.CreatedAt = formatRFC3339UTC(createdAt)
	s.UpdatedAt = formatRFC3339UTC(updatedAt)
	s.UpdatedAtTime = updatedAt.UTC()
	return &s, nil
}

func (r *PostgresAgentRepo) UpsertSession(ctx context.Context, s *AgentSessionRecord) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	return r.upsertSessionWithExec(qCtx, r.pg.DB(), s)
}

func normalizeOptionalJSONB(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || !json.Valid(trimmed) {
		return nil
	}
	return string(trimmed)
}

func (r *PostgresAgentRepo) upsertSessionWithExec(ctx context.Context, exec sqlExecutor, s *AgentSessionRecord) error {
	if s == nil {
		return fmt.Errorf("%w: session cannot be nil", ErrValidation)
	}
	if strings.TrimSpace(s.ID) == "" {
		s.ID = "s-" + uuid.NewString()[:8]
	}
	createdAt := parseFlexibleTime(s.CreatedAt)
	updatedAt := time.Now().UTC()
	if strings.TrimSpace(s.UpdatedAt) != "" {
		updatedAt = parseFlexibleTime(s.UpdatedAt)
	}
	ctxUsageArg := normalizeOptionalJSONB(s.LastContextUsage)
	var subEnabledArg sql.NullBool
	if s.SubagentEnabled != nil {
		subEnabledArg = sql.NullBool{Bool: *s.SubagentEnabled, Valid: true}
	}
	_, err := exec.ExecContext(ctx,
		`INSERT INTO agent_sessions (id, owner_user_id, sdk_session_id, title, title_source, kind, source_cluster, source_namespace, source_ref, workspace_id, provider_id, provider_name, model_id, effort, subagent_enabled, subagent_provider_id, subagent_provider_name, subagent_model_id, subagent_effort, provider_owner_id, model_label, forked_from_session_id, total_input_tokens, total_output_tokens, total_cost_usd, last_context_tokens, last_context_window, last_context_usage_json, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30)
		 ON CONFLICT (id) DO UPDATE SET owner_user_id=EXCLUDED.owner_user_id, sdk_session_id=EXCLUDED.sdk_session_id, title=EXCLUDED.title, title_source=EXCLUDED.title_source, kind=EXCLUDED.kind, source_cluster=EXCLUDED.source_cluster, source_namespace=EXCLUDED.source_namespace, source_ref=EXCLUDED.source_ref, workspace_id=EXCLUDED.workspace_id, provider_id=EXCLUDED.provider_id, provider_name=EXCLUDED.provider_name, model_id=EXCLUDED.model_id, effort=EXCLUDED.effort, subagent_enabled=EXCLUDED.subagent_enabled, subagent_provider_id=EXCLUDED.subagent_provider_id, subagent_provider_name=EXCLUDED.subagent_provider_name, subagent_model_id=EXCLUDED.subagent_model_id, subagent_effort=EXCLUDED.subagent_effort, provider_owner_id=EXCLUDED.provider_owner_id, model_label=EXCLUDED.model_label, forked_from_session_id=EXCLUDED.forked_from_session_id, total_input_tokens=EXCLUDED.total_input_tokens, total_output_tokens=EXCLUDED.total_output_tokens, total_cost_usd=EXCLUDED.total_cost_usd, last_context_tokens=EXCLUDED.last_context_tokens, last_context_window=EXCLUDED.last_context_window, last_context_usage_json=EXCLUDED.last_context_usage_json, updated_at=EXCLUDED.updated_at`,
		s.ID, strings.TrimSpace(s.OwnerUserID), s.SdkSessionID, s.Title, s.TitleSource, s.Kind,
		strings.TrimSpace(s.SourceCluster), strings.TrimSpace(s.SourceNamespace), strings.TrimSpace(s.SourceRef),
		s.WorkspaceID, s.ProviderID, s.ProviderName, s.ModelID, s.Effort,
		subEnabledArg, strings.TrimSpace(s.SubagentProviderID), strings.TrimSpace(s.SubagentProviderName), strings.TrimSpace(s.SubagentModelID), strings.TrimSpace(s.SubagentEffort),
		strings.TrimSpace(s.ProviderOwnerID), strings.TrimSpace(s.ModelLabel), strings.TrimSpace(s.ForkedFromSessionID),
		s.TotalInputTokens, s.TotalOutputTokens, s.TotalCostUSD, s.LastContextTokens, s.LastContextWindow, ctxUsageArg, createdAt, updatedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	s.CreatedAt = formatRFC3339UTC(createdAt)
	s.UpdatedAt = formatRFC3339UTC(updatedAt)
	s.UpdatedAtTime = updatedAt.UTC()
	return nil
}

// UpdateSessionOwnerIfEmpty 在人工普通会话（kind=”）尚无归属用户时原子写入 owner_user_id（幂等，已有 owner 或系统会话不覆盖）。
func (r *PostgresAgentRepo) UpdateSessionOwnerIfEmpty(ctx context.Context, id, ownerUserID string) error {
	trimmedID := strings.TrimSpace(id)
	trimmedOwner := strings.TrimSpace(ownerUserID)
	if trimmedID == "" || trimmedOwner == "" {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	_, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions SET owner_user_id = $1, updated_at = $2 WHERE id = $3 AND owner_user_id = '' AND kind = ''`,
		trimmedOwner, time.Now().UTC(), trimmedID,
	)
	return wrapDBError(err)
}

func (r *PostgresAgentRepo) UpdateSessionContextUsage(ctx context.Context, id string, lastContextTokens int64, lastContextWindow int, lastContextUsage json.RawMessage) error {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return nil
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	usageArg := normalizeOptionalJSONB(lastContextUsage)
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions
		 SET last_context_tokens = $1,
		     last_context_window = CASE WHEN $2 > 0 THEN $3 ELSE last_context_window END,
		     last_context_usage_json = COALESCE($4::jsonb, last_context_usage_json)
		 WHERE id = $5`,
		lastContextTokens, lastContextWindow, lastContextWindow, usageArg, trimmedID,
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) TouchSessionAfterTurn(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions
		 SET sdk_session_id = CASE WHEN $1 <> '' THEN $2 ELSE sdk_session_id END,
		     provider_id = CASE WHEN $3 <> '' THEN $4 ELSE provider_id END,
		     provider_name = CASE WHEN $5 <> '' THEN $6 ELSE provider_name END,
		     model_id = CASE WHEN $7 <> '' THEN $8 ELSE model_id END,
		     effort = CASE WHEN $9 <> '' THEN $10 ELSE effort END,
		     total_input_tokens = total_input_tokens + $11,
		     total_output_tokens = total_output_tokens + $12,
		     total_cost_usd = total_cost_usd + $13,
		     updated_at = $14
		 WHERE id = $15`,
		sdkSessionID, sdkSessionID,
		providerID, providerID,
		providerID, providerName,
		providerID, modelID,
		providerID, effort,
		inTok, outTok, cost, time.Now().UTC(), strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

// MarkSessionActiveTurn 仅在未记录更新回合时间时推进会话的 last_turn_id / last_turn_started_at 围栏。
func (r *PostgresAgentRepo) MarkSessionActiveTurn(ctx context.Context, sessionID, turnID string, startedAt time.Time) error {
	trimmedID := strings.TrimSpace(sessionID)
	trimmedTurn := strings.TrimSpace(turnID)
	if trimmedID == "" || trimmedTurn == "" {
		return fmt.Errorf("%w: session_id and turn_id are required", ErrValidation)
	}
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	} else {
		startedAt = startedAt.UTC()
	}
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions
		 SET last_turn_id = $2, last_turn_started_at = $3
		 WHERE id = $1 AND (last_turn_started_at IS NULL OR last_turn_started_at <= $3)`,
		trimmedID, trimmedTurn, startedAt,
	)
	if err != nil {
		return wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return rerr
	}
	if n == 0 {
		return fmt.Errorf("%w: session %s turn %s superseded or missing", ErrConflict, trimmedID, trimmedTurn)
	}
	return nil
}

// TouchSessionAfterTurnIfOwned 仅当 last_turn_id 为空或等于 expectedTurnID 时更新会话绑定与用量。
func (r *PostgresAgentRepo) TouchSessionAfterTurnIfOwned(ctx context.Context, id, sdkSessionID, providerID, providerName, modelID, effort string, inTok, outTok int64, cost float64, expectedTurnID string) (bool, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions
		 SET sdk_session_id = CASE WHEN $1 <> '' THEN $2 ELSE sdk_session_id END,
		     provider_id = CASE WHEN $3 <> '' THEN $4 ELSE provider_id END,
		     provider_name = CASE WHEN $5 <> '' THEN $6 ELSE provider_name END,
		     model_id = CASE WHEN $7 <> '' THEN $8 ELSE model_id END,
		     effort = CASE WHEN $9 <> '' THEN $10 ELSE effort END,
		     total_input_tokens = total_input_tokens + $11,
		     total_output_tokens = total_output_tokens + $12,
		     total_cost_usd = total_cost_usd + $13,
		     updated_at = $14
		 WHERE id = $15 AND (last_turn_id = '' OR last_turn_id = $16)`,
		sdkSessionID, sdkSessionID,
		providerID, providerID,
		providerID, providerName,
		providerID, modelID,
		providerID, effort,
		inTok, outTok, cost, time.Now().UTC(), strings.TrimSpace(id), strings.TrimSpace(expectedTurnID),
	)
	if err != nil {
		return false, wrapDBError(err)
	}
	n, rerr := res.RowsAffected()
	if rerr != nil {
		return false, rerr
	}
	return n > 0, nil
}

func (r *PostgresAgentRepo) UpdateSessionTitle(ctx context.Context, id, title, source string, touchUpdatedAt bool) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	if touchUpdatedAt {
		res, err := r.pg.DB().ExecContext(qCtx,
			`UPDATE agent_sessions SET title=$1, title_source=$2, updated_at=$3 WHERE id=$4`,
			title, source, time.Now().UTC(), strings.TrimSpace(id),
		)
		return checkRowsAffected(res, err)
	}
	res, err := r.pg.DB().ExecContext(qCtx,
		`UPDATE agent_sessions SET title=$1, title_source=$2 WHERE id=$3`,
		title, source, strings.TrimSpace(id),
	)
	return checkRowsAffected(res, err)
}

func (r *PostgresAgentRepo) DeleteSession(ctx context.Context, id string) error {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx, `DELETE FROM agent_sessions WHERE id = $1`, strings.TrimSpace(id))
	return checkRowsAffected(res, err)
}

// pgUnicodeTrimChars 与 Go strings.TrimSpace / unicode.White_Space 的 25 个空白码位完全一致。
const pgUnicodeTrimChars = `E'\u0009\u000a\u000b\u000c\u000d\u0020\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000'`

func pgTrimSQL(col string) string {
	return "BTRIM(" + col + ", " + pgUnicodeTrimChars + ")"
}

func cleanNonEmptyStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

// ListSessionsPage 分页查询 AI 会话（支持 RBAC 范围下推、updated_at+id 复合游标与上限截断，返回 hasMore 标识）。
func (r *PostgresAgentRepo) ListSessionsPage(ctx context.Context, filter SessionListFilter) ([]AgentSessionRecord, bool, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 500 {
		limit = 500
	}

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 6)
	uid := strings.TrimSpace(filter.OwnerUserID)
	if filter.EnforceRBACScope {
		owner := pgTrimSQL("owner_user_id")
		kind := pgTrimSQL("kind")
		scopeBranches := make([]string, 0, 3)
		if uid != "" && !strings.HasPrefix(uid, "system:") {
			args = append(args, uid)
			scopeBranches = append(scopeBranches, fmt.Sprintf(`(%s = '' AND %s = $%d)`, kind, owner, len(args)))
		}
		// Session authorization classifies schedule before investigate, including historical owner markers.
		schedule := fmt.Sprintf(`(%s = 'schedule' OR %s = 'system:schedule')`, kind, owner)
		investigate := fmt.Sprintf(`(%s = 'investigate' OR %s = 'system:investigate') AND NOT %s`, kind, owner, schedule)
		if filter.AllowScheduleSessions {
			scopeBranches = append(scopeBranches, schedule)
		}
		if filter.AllowAllInvestigate {
			scopeBranches = append(scopeBranches, `(`+investigate+`)`)
		} else {
			cleanClusters := cleanNonEmptyStrings(filter.AllowedInvestigateClusters)
			if len(cleanClusters) > 0 || filter.IncludeEmptyInvestigate {
				var clusterCond string
				if len(cleanClusters) > 0 {
					placeholders := make([]string, len(cleanClusters))
					for i, c := range cleanClusters {
						args = append(args, c)
						placeholders[i] = fmt.Sprintf(`$%d`, len(args))
					}
					inClause := pgTrimSQL(`source_cluster`) + ` IN (` + strings.Join(placeholders, `,`) + `)`
					if filter.IncludeEmptyInvestigate {
						clusterCond = `(` + inClause + ` OR ` + pgTrimSQL(`source_cluster`) + ` = '')`
					} else {
						clusterCond = inClause
					}
				} else {
					clusterCond = pgTrimSQL(`source_cluster`) + ` = ''`
				}
				scopeBranches = append(scopeBranches, `(`+investigate+` AND `+clusterCond+`)`)
			}
		}
		if len(scopeBranches) == 0 {
			return []AgentSessionRecord{}, false, nil
		}
		clauses = append(clauses, `(`+strings.Join(scopeBranches, ` OR `)+`)`)
	} else if uid != "" {
		args = append(args, uid)
		if filter.IncludeSystemKinds {
			clauses = append(clauses, fmt.Sprintf(`(owner_user_id = $%d OR kind IN ('schedule','investigate'))`, len(args)))
		} else {
			clauses = append(clauses, fmt.Sprintf(`owner_user_id = $%d`, len(args)))
		}
	}
	if filter.Before != nil && !filter.Before.IsZero() {
		args = append(args, filter.Before.UTC())
		tsIdx := len(args)
		if bid := strings.TrimSpace(filter.BeforeID); bid != "" {
			args = append(args, bid)
			clauses = append(clauses, fmt.Sprintf(`(updated_at < $%d OR (updated_at = $%d AND id > $%d))`, tsIdx, tsIdx, len(args)))
		} else {
			clauses = append(clauses, fmt.Sprintf(`updated_at < $%d`, tsIdx))
		}
	}

	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	query := agentSessionSelectColumns
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	args = append(args, limit+1)
	query += fmt.Sprintf(` ORDER BY updated_at DESC, id ASC LIMIT $%d`, len(args))

	rows, err := r.pg.DB().QueryContext(qCtx, query, args...)
	if err != nil {
		return []AgentSessionRecord{}, false, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionRecord, 0, limit)
	for rows.Next() {
		s, serr := scanAgentSession(rows)
		if serr != nil {
			return []AgentSessionRecord{}, false, serr
		}
		out = append(out, *s)
	}
	if err := rows.Err(); err != nil {
		return []AgentSessionRecord{}, false, wrapDBError(err)
	}
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	return out, hasMore, nil
}

// ListPendingTitleSessions 查询尚待智能标题总结的人工对话会话（kind=” 且 title 非空且 title_source=”）。
func (r *PostgresAgentRepo) ListPendingTitleSessions(ctx context.Context, limit int) ([]AgentSessionRecord, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()

	if limit <= 0 {
		limit = 200
	}
	rows, err := r.pg.DB().QueryContext(qCtx,
		agentSessionSelectColumns+` WHERE kind = '' AND title <> '' AND title_source = '' ORDER BY updated_at DESC LIMIT $1`,
		limit,
	)
	if err != nil {
		return []AgentSessionRecord{}, wrapDBError(err)
	}
	defer rows.Close()

	out := make([]AgentSessionRecord, 0)
	for rows.Next() {
		s, serr := scanAgentSession(rows)
		if serr != nil {
			return []AgentSessionRecord{}, serr
		}
		out = append(out, *s)
	}
	return out, wrapDBError(rows.Err())
}

// DeleteExpiredSystemSessions 清理 updated_at 早于 cutoff 的自动告警分诊与定时巡检系统会话。
func (r *PostgresAgentRepo) DeleteExpiredSystemSessions(ctx context.Context, cutoff time.Time) (int64, error) {
	qCtx, cancel := r.pg.WithTimeout(ctx)
	defer cancel()
	res, err := r.pg.DB().ExecContext(qCtx,
		`DELETE FROM agent_sessions WHERE kind IN ('investigate','schedule') AND updated_at < $1`,
		cutoff.UTC(),
	)
	if err != nil {
		return 0, wrapDBError(err)
	}
	return res.RowsAffected()
}
