package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== AI 定时巡检任务与运行历史存储 =====

const (
	// BuiltinClusterInspectionScheduleID 内置全集群与业务定时巡检任务固定 ID
	BuiltinClusterInspectionScheduleID = "builtin-cluster-inspection"

	ScheduleNotifyModeAutoReport = "auto_report"
	ScheduleNotifyModeAgentTool  = "agent_tool"
	ScheduleNotifyModeOff        = "off"

	ScheduleTriggerCron   = "cron"
	ScheduleTriggerManual = "manual"

	ScheduleRunStatusRunning   = "running"
	ScheduleRunStatusSucceeded = "succeeded"
	ScheduleRunStatusFailed    = "failed"
	ScheduleRunStatusCanceled  = "canceled"

	ScheduleHealthHealthy  = "healthy"
	ScheduleHealthWarning  = "warning"
	ScheduleHealthCritical = "critical"
	ScheduleHealthUnknown  = "unknown"

	ScheduleWeComSkipped = "skipped"
	ScheduleWeComSent    = "sent"
	ScheduleWeComPartial = "partial"
	ScheduleWeComFailed  = "failed"

	maxScheduleRunsKeep    = 200
	defaultScheduleMaxTurn = 50
	defaultScheduleTimeout = 10
)

var scheduleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// AgentSchedule 一条 AI 定时任务定义
type AgentSchedule struct {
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

// AgentScheduleRunSummary 最近一次运行摘要（嵌入 AgentScheduleView）
type AgentScheduleRunSummary struct {
	ID            string `json:"id"`
	Trigger       string `json:"trigger"`
	Status        string `json:"status"`
	HealthLevel   string `json:"health_level"`
	SessionID     string `json:"session_id"`
	HasHTMLReport bool   `json:"has_html_report"`
	WeComStatus   string `json:"wecom_status"`
	WeComDetail   string `json:"wecom_detail"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at"`
	DurationMs    int64  `json:"duration_ms"`
	Error         string `json:"error"`
}

// AgentScheduleView 前端展示用的定时任务视图（叠加下次运行时间与实时运行态）
type AgentScheduleView struct {
	AgentSchedule
	NextRunAt   string                   `json:"next_run_at"`
	Running     bool                     `json:"running"`
	ActiveRunID string                   `json:"active_run_id"`
	LastRun     *AgentScheduleRunSummary `json:"last_run"`
}

// AgentScheduleRun 单次定时任务运行记录
type AgentScheduleRun struct {
	ID              string     `json:"id"`
	ScheduleID      string     `json:"schedule_id"`
	ScheduleName    string     `json:"schedule_name"`
	Trigger         string     `json:"trigger"`
	Status          string     `json:"status"`
	HealthLevel     string     `json:"health_level"`
	SessionID       string     `json:"session_id"`
	ReportFile      string     `json:"report_file"`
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
	StartedAt       string     `json:"started_at"`
	FinishedAt      string     `json:"finished_at"`
	DurationMs      int64      `json:"duration_ms"`
	ReportObjectKey string     `json:"report_object_key,omitempty"`
	ReportHTML      string     `json:"-"`
	OwnerPod        string     `json:"owner_pod,omitempty"`
	HeartbeatAt     *time.Time `json:"heartbeat_at,omitempty"`
}

type agentSchedulesFile struct {
	Schedules []*AgentSchedule `json:"schedules"`
}

type agentScheduleRunsFile struct {
	Runs []*AgentScheduleRun `json:"runs"`
}

type pendingScheduleReport struct {
	objectKey string
	html      string
}

// AgentScheduleStore 定时任务与运行历史持久化存储（HA 模式直连 MySQL+MinIO，本地回落 JSON 文件）
type AgentScheduleStore struct {
	schedulesFile  string
	runsFile       string
	reportsDir     string
	mu             sync.RWMutex
	schedules      []*AgentSchedule
	runs           []*AgentScheduleRun // 新 → 旧
	pendingReports map[string]pendingScheduleReport
}

const (
	legacyBuiltinInspectionToolLimit  = "仅针对发现的异常信号按需下钻（最多 5 次只读工具调用）"
	currentBuiltinInspectionToolLimit = "仅针对发现的异常信号按需下钻（最多 50 次只读工具调用）"
)

func upgradeLegacyBuiltinInspectionPrompt(prompt string) (string, bool) {
	if !strings.Contains(prompt, legacyBuiltinInspectionToolLimit) {
		return prompt, false
	}
	return strings.ReplaceAll(prompt, legacyBuiltinInspectionToolLimit, currentBuiltinInspectionToolLimit), true
}

func defaultBuiltinClusterInspectionSchedule(now string) *AgentSchedule {
	return &AgentSchedule{
		ID:          BuiltinClusterInspectionScheduleID,
		Name:        "集群与业务定时巡检",
		Description: "每日全集群节点、工作负载、活跃告警、网关 SLA/APM、备份与纳管主机全景巡检，生成离线 HTML 报告并推送企微摘要。",
		Builtin:     true,
		Enabled:     false,
		Cron:        "0 9 * * *",
		Timezone:    DefaultScheduleTimezone,
		Prompt: `请按 cluster-inspection 手册执行全集群与业务全景巡检：
1. 先调用 get_inspection_snapshot 一次获取五大领域全景快照；
2. 仅针对发现的异常信号按需下钻（最多 50 次只读工具调用）；
3. 首行严格输出「健康等级：健康」「健康等级：需关注」或「健康等级：异常」之一，随后使用简洁的 ## 核心结论 / ## 异常证据 / ## 分优先级处置建议 分段输出精炼判断与建议（严格区分「已确认事实」与「推断」，勿重复堆砌五域原始表格与无效跳转按钮）。`,
		ProviderID:         "",
		ModelID:            "",
		Effort:             "",
		GenerateHTMLReport: true,
		NotifyMode:         ScheduleNotifyModeAutoReport,
		WeComTargets:       []string{},
		AllowWeComTool:     false,
		MaxTurns:           defaultScheduleMaxTurn,
		TimeoutMinutes:     defaultScheduleTimeout,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
}

// NewAgentScheduleStore 加载或初始化定时任务与运行历史存储；HA 启用时直连 MySQL，严禁启动期无条件杀死其他副本 running 任务。
func NewAgentScheduleStore(schedulesFile, runsFile string) (*AgentScheduleStore, error) {
	s := &AgentScheduleStore{
		schedulesFile:  schedulesFile,
		runsFile:       runsFile,
		reportsDir:     filepath.Join(filepath.Dir(runsFile), "schedule_reports"),
		schedules:      make([]*AgentSchedule, 0),
		runs:           make([]*AgentScheduleRun, 0),
		pendingReports: make(map[string]pendingScheduleReport),
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if rec, err := rt.Agent.GetSchedule(ctx, BuiltinClusterInspectionScheduleID); err == store.ErrNotFound {
			now := time.Now().UTC().Format(time.RFC3339)
			def := defaultBuiltinClusterInspectionSchedule(now)
			if uErr := rt.Agent.UpsertSchedule(ctx, scheduleToRecord(def)); uErr != nil {
				logger.Warn("初始化 MySQL 内置定时巡检任务失败: " + uErr.Error())
			}
		} else if err != nil {
			logger.Warn("查询 MySQL 内置定时巡检任务失败: " + err.Error())
		} else if rec != nil && rec.Builtin {
			if upgraded, changed := upgradeLegacyBuiltinInspectionPrompt(rec.Prompt); changed {
				rec.Prompt = upgraded
				rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
				if uErr := rt.Agent.UpsertSchedule(ctx, rec); uErr != nil {
					logger.Warn("迁移内置定时巡检只读工具上限失败: " + uErr.Error())
				}
			}
		}
		return s, nil
	}

	schedDirty, err := s.loadSchedules()
	if err != nil {
		return nil, err
	}
	runsDirty, evicted, err := s.loadRuns()
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if idx := s.findScheduleIndexLocked(BuiltinClusterInspectionScheduleID); idx < 0 {
		now := time.Now().UTC().Format(time.RFC3339)
		s.schedules = append([]*AgentSchedule{defaultBuiltinClusterInspectionSchedule(now)}, s.schedules...)
		schedDirty = true
	} else if s.schedules[idx].Builtin {
		if upgraded, changed := upgradeLegacyBuiltinInspectionPrompt(s.schedules[idx].Prompt); changed {
			s.schedules[idx].Prompt = upgraded
			s.schedules[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			schedDirty = true
		}
	}
	if schedDirty {
		if err := s.saveSchedulesLocked(); err != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("初始化定时任务持久化失败: %w", err)
		}
	}
	if runsDirty {
		if err := s.saveRunsLocked(); err != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("保存定时任务运行历史失败: %w", err)
		}
	}
	s.mu.Unlock()

	s.deleteOrphanedReports(evicted)
	return s, nil
}

func (s *AgentScheduleStore) loadSchedules() (dirty bool, err error) {
	raw, err := os.ReadFile(s.schedulesFile)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("读取定时任务配置失败: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, nil
	}

	var list []*AgentSchedule
	var wrapper agentSchedulesFile
	if uerr := json.Unmarshal(raw, &wrapper); uerr == nil && wrapper.Schedules != nil {
		list = wrapper.Schedules
	} else if aerr := json.Unmarshal(raw, &list); aerr != nil {
		backup := s.schedulesFile + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(s.schedulesFile, backup); rerr != nil {
			return false, fmt.Errorf("定时任务文件损坏且备份失败: %w（原始错误: %v）", rerr, aerr)
		}
		logger.Error("定时任务配置文件损坏，已备份至 " + backup + " 并重置")
		return true, nil
	}

	out := make([]*AgentSchedule, 0, len(list))
	for _, item := range list {
		if item == nil || strings.TrimSpace(item.ID) == "" {
			dirty = true
			continue
		}
		if item.WeComTargets == nil {
			item.WeComTargets = []string{}
			dirty = true
		}
		if item.Timezone == "" {
			item.Timezone = DefaultScheduleTimezone
			dirty = true
		}
		if item.NotifyMode == "" {
			item.NotifyMode = ScheduleNotifyModeAutoReport
			dirty = true
		}
		if item.MaxTurns <= 0 {
			item.MaxTurns = defaultScheduleMaxTurn
			dirty = true
		}
		if item.TimeoutMinutes <= 0 {
			item.TimeoutMinutes = defaultScheduleTimeout
			dirty = true
		}
		out = append(out, item)
	}
	s.schedules = out
	return dirty, nil
}

func (s *AgentScheduleStore) loadRuns() (dirty bool, evictedIDs []string, err error) {
	raw, err := os.ReadFile(s.runsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("读取定时任务运行历史失败: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, nil, nil
	}

	var list []*AgentScheduleRun
	var wrapper agentScheduleRunsFile
	if uerr := json.Unmarshal(raw, &wrapper); uerr == nil && wrapper.Runs != nil {
		list = wrapper.Runs
	} else if aerr := json.Unmarshal(raw, &list); aerr != nil {
		backup := s.runsFile + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(s.runsFile, backup); rerr != nil {
			return false, nil, fmt.Errorf("定时任务运行历史文件损坏且备份失败: %w（原始错误: %v）", rerr, aerr)
		}
		logger.Error("定时任务运行历史文件损坏，已备份至 " + backup + " 并从空启动")
		return true, nil, nil
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	out := make([]*AgentScheduleRun, 0, len(list))
	for _, r := range list {
		if r == nil || strings.TrimSpace(r.ID) == "" {
			dirty = true
			continue
		}
		// 仅在纯单机本地文件模式下清理本机遗留 running；HA 模式由 Leader 按 heartbeat_at < now - 2m 回收
		if r.Status == ScheduleRunStatusRunning && GetHARuntime() == nil {
			r.Status = ScheduleRunStatusFailed
			r.Error = "服务重启导致运行中断"
			r.FinishedAt = nowStr
			if started, perr := time.Parse(time.RFC3339, r.StartedAt); perr == nil {
				r.DurationMs = now.Sub(started).Milliseconds()
			}
			dirty = true
		}
		if r.HealthLevel == "" {
			r.HealthLevel = ScheduleHealthUnknown
		}
		if r.WeComStatus == "" {
			r.WeComStatus = ScheduleWeComSkipped
		}
		out = append(out, r)
	}
	if len(out) > maxScheduleRunsKeep {
		for _, old := range out[maxScheduleRunsKeep:] {
			evictedIDs = append(evictedIDs, old.ID)
		}
		out = out[:maxScheduleRunsKeep]
		dirty = true
	}
	s.runs = out
	return dirty, evictedIDs, nil
}

func (s *AgentScheduleStore) saveSchedulesLocked() error {
	return writeAtomicJSON0600(s.schedulesFile, agentSchedulesFile{Schedules: s.schedules})
}

func (s *AgentScheduleStore) saveRunsLocked() error {
	return writeAtomicJSON0600(s.runsFile, agentScheduleRunsFile{Runs: s.runs})
}

func writeAtomicJSON0600(path string, v any) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return os.Rename(tmp, path)
}

func (s *AgentScheduleStore) findScheduleIndexLocked(id string) int {
	for i, item := range s.schedules {
		if item.ID == id {
			return i
		}
	}
	return -1
}

func cloneSchedule(in *AgentSchedule) *AgentSchedule {
	if in == nil {
		return nil
	}
	cp := *in
	if in.WeComTargets == nil {
		cp.WeComTargets = []string{}
	} else {
		cp.WeComTargets = append([]string{}, in.WeComTargets...)
	}
	return &cp
}

func cloneScheduleRun(in *AgentScheduleRun) *AgentScheduleRun {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func toRunSummary(r *AgentScheduleRun) *AgentScheduleRunSummary {
	if r == nil {
		return nil
	}
	return &AgentScheduleRunSummary{
		ID:            r.ID,
		Trigger:       r.Trigger,
		Status:        r.Status,
		HealthLevel:   r.HealthLevel,
		SessionID:     r.SessionID,
		HasHTMLReport: r.HasHTMLReport,
		WeComStatus:   r.WeComStatus,
		WeComDetail:   r.WeComDetail,
		StartedAt:     r.StartedAt,
		FinishedAt:    r.FinishedAt,
		DurationMs:    r.DurationMs,
		Error:         r.Error,
	}
}

func normalizeAndValidateSchedule(in *AgentSchedule) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return errString("定时任务名称不能为空")
	}
	in.Description = strings.TrimSpace(in.Description)
	in.Cron = strings.TrimSpace(in.Cron)
	if _, err := ParseCron(in.Cron); err != nil {
		return errString("Cron 表达式无效: " + err.Error())
	}
	in.Timezone = strings.TrimSpace(in.Timezone)
	if in.Timezone == "" {
		in.Timezone = DefaultScheduleTimezone
	}
	if _, err := LoadScheduleLocation(in.Timezone); err != nil {
		return errString(err.Error())
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return errString("巡检提示词不能为空")
	}
	in.ProviderID = strings.TrimSpace(in.ProviderID)
	in.ModelID = strings.TrimSpace(in.ModelID)
	in.Effort = strings.TrimSpace(in.Effort)
	if in.Effort != "" && in.Effort != AgentEffortLow && in.Effort != AgentEffortMedium && in.Effort != AgentEffortHigh && in.Effort != AgentEffortMax {
		return errString("思考档位非法: " + in.Effort)
	}
	in.NotifyMode = strings.TrimSpace(in.NotifyMode)
	if in.NotifyMode == "" {
		in.NotifyMode = ScheduleNotifyModeAutoReport
	}
	switch in.NotifyMode {
	case ScheduleNotifyModeAutoReport:
	case ScheduleNotifyModeAgentTool:
		in.AllowWeComTool = true
	case ScheduleNotifyModeOff:
		in.AllowWeComTool = false
	default:
		return errString("通知模式无效: " + in.NotifyMode)
	}
	in.WeComTargets = normalizeStringSlice(in.WeComTargets)
	if in.MaxTurns <= 0 {
		in.MaxTurns = defaultScheduleMaxTurn
	}
	if in.MaxTurns > 100 {
		return errString("最大轮次须在 1 ~ 100 之间")
	}
	if in.TimeoutMinutes <= 0 {
		in.TimeoutMinutes = defaultScheduleTimeout
	}
	if in.TimeoutMinutes > 120 {
		return errString("单次超时时间须在 1 ~ 120 分钟之间")
	}
	return nil
}

// ListSchedules 返回全部定时任务定义（内置优先，其余保持存储序）
func (s *AgentScheduleStore) ListSchedules() []*AgentSchedule {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recs, err := rt.Agent.ListSchedules(ctx)
		cancel()
		if err != nil {
			logger.Warn("读取 MySQL 定时任务列表失败: " + err.Error())
			return []*AgentSchedule{}
		}
		out := make([]*AgentSchedule, 0, len(recs))
		for i := range recs {
			out = append(out, scheduleFromRecord(&recs[i]))
		}
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*AgentSchedule, 0, len(s.schedules))
	for _, item := range s.schedules {
		out = append(out, cloneSchedule(item))
	}
	return out
}

// GetSchedule 按 ID 获取单条定时任务定义
func (s *AgentScheduleStore) GetSchedule(id string) *AgentSchedule {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.Agent.GetSchedule(ctx, id)
		cancel()
		if err != nil || rec == nil {
			return nil
		}
		return scheduleFromRecord(rec)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	idx := s.findScheduleIndexLocked(id)
	if idx < 0 {
		return nil
	}
	return cloneSchedule(s.schedules[idx])
}

// CreateSchedule 新建定时任务（非内置）
func (s *AgentScheduleStore) CreateSchedule(in AgentSchedule) (*AgentSchedule, error) {
	if err := normalizeAndValidateSchedule(&in); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	in.ID = "sched-" + uuid.NewString()[:8]
	in.Builtin = false
	in.CreatedAt = now
	in.UpdatedAt = now
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpsertSchedule(ctx, scheduleToRecord(&in))
		cancel()
		if err != nil {
			return nil, err
		}
		return cloneSchedule(&in), nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cp := cloneSchedule(&in)
	s.schedules = append(s.schedules, cp)
	if err := s.saveSchedulesLocked(); err != nil {
		return nil, err
	}
	return cloneSchedule(cp), nil
}

// UpdateSchedule 更新定时任务（内置任务保留 builtin=true 与 ID）
func (s *AgentScheduleStore) UpdateSchedule(id string, in AgentSchedule) (*AgentSchedule, error) {
	if err := normalizeAndValidateSchedule(&in); err != nil {
		return nil, err
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		old, err := rt.Agent.GetSchedule(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return nil, errString("定时任务不存在: " + id)
			}
			return nil, err
		}
		in.ID = old.ID
		in.Builtin = old.Builtin
		in.CreatedAt = old.CreatedAt
		in.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err := rt.Agent.UpsertSchedule(ctx, scheduleToRecord(&in)); err != nil {
			return nil, err
		}
		return cloneSchedule(&in), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findScheduleIndexLocked(id)
	if idx < 0 {
		return nil, errString("定时任务不存在: " + id)
	}
	old := s.schedules[idx]
	in.ID = old.ID
	in.Builtin = old.Builtin
	in.CreatedAt = old.CreatedAt
	in.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cp := cloneSchedule(&in)
	s.schedules[idx] = cp
	if err := s.saveSchedulesLocked(); err != nil {
		return nil, err
	}
	return cloneSchedule(cp), nil
}

// DeleteSchedule 删除非内置定时任务
func (s *AgentScheduleStore) DeleteSchedule(id string) error {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		old, err := rt.Agent.GetSchedule(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return errString("定时任务不存在: " + id)
			}
			return err
		}
		if old.Builtin {
			return errString("内置巡检任务不允许删除，可停用或恢复默认配置")
		}
		return rt.Agent.DeleteSchedule(ctx, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findScheduleIndexLocked(id)
	if idx < 0 {
		return errString("定时任务不存在: " + id)
	}
	if s.schedules[idx].Builtin {
		return errString("内置巡检任务不允许删除，可停用或恢复默认配置")
	}
	s.schedules = append(s.schedules[:idx], s.schedules[idx+1:]...)
	return s.saveSchedulesLocked()
}

// SetEnabled 启停定时任务
func (s *AgentScheduleStore) SetEnabled(id string, enabled bool) (*AgentSchedule, error) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rt.Agent.SetScheduleEnabled(ctx, id, enabled); err != nil {
			if err == store.ErrNotFound {
				return nil, errString("定时任务不存在: " + id)
			}
			return nil, err
		}
		rec, err := rt.Agent.GetSchedule(ctx, id)
		if err != nil {
			return nil, err
		}
		return scheduleFromRecord(rec), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findScheduleIndexLocked(id)
	if idx < 0 {
		return nil, errString("定时任务不存在: " + id)
	}
	s.schedules[idx].Enabled = enabled
	s.schedules[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.saveSchedulesLocked(); err != nil {
		return nil, err
	}
	return cloneSchedule(s.schedules[idx]), nil
}

// ResetBuiltinSchedule 将内置巡检任务恢复为系统默认配置（保留 CreatedAt）
func (s *AgentScheduleStore) ResetBuiltinSchedule(id string) (*AgentSchedule, error) {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		old, err := rt.Agent.GetSchedule(ctx, id)
		if err != nil {
			if err == store.ErrNotFound {
				return nil, errString("定时任务不存在: " + id)
			}
			return nil, err
		}
		if !old.Builtin {
			return nil, errString("仅支持重置内置定时任务")
		}
		now := time.Now().UTC().Format(time.RFC3339)
		def := defaultBuiltinClusterInspectionSchedule(old.CreatedAt)
		def.ID = old.ID
		def.UpdatedAt = now
		if err := rt.Agent.UpsertSchedule(ctx, scheduleToRecord(def)); err != nil {
			return nil, err
		}
		return cloneSchedule(def), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findScheduleIndexLocked(id)
	if idx < 0 {
		return nil, errString("定时任务不存在: " + id)
	}
	if !s.schedules[idx].Builtin {
		return nil, errString("仅支持重置内置定时任务")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	def := defaultBuiltinClusterInspectionSchedule(s.schedules[idx].CreatedAt)
	def.ID = s.schedules[idx].ID
	def.UpdatedAt = now
	s.schedules[idx] = def
	if err := s.saveSchedulesLocked(); err != nil {
		return nil, err
	}
	return cloneSchedule(def), nil
}

// ReportPath 返回给定运行 ID 对应的归档 HTML 报告路径；ID 非法返回空串。
func (s *AgentScheduleStore) ReportPath(runID string) string {
	if !scheduleIDPattern.MatchString(runID) {
		return ""
	}
	return filepath.Join(s.reportsDir, runID+".html")
}

// CreateRun 创建运行记录并执行 200 条历史上限裁剪（同时清理被淘汰记录的归档 HTML）
func (s *AgentScheduleStore) CreateRun(sched *AgentSchedule, trigger string) (*AgentScheduleRun, error) {
	return s.createRun(sched, trigger, false)
}

// CreateRunIfIdle 原子校验目标定时任务当前无运行中记录后创建运行记录；并发冲突时返回友好提示。
func (s *AgentScheduleStore) CreateRunIfIdle(sched *AgentSchedule, trigger string) (*AgentScheduleRun, error) {
	return s.createRun(sched, trigger, true)
}

func (s *AgentScheduleStore) createRun(sched *AgentSchedule, trigger string, requireIdle bool) (*AgentScheduleRun, error) {
	if sched == nil {
		return nil, errString("定时任务不能为空")
	}
	nowT := time.Now().UTC()
	now := nowT.Format(time.RFC3339)
	hb := nowT
	run := &AgentScheduleRun{
		ID:           "sr-" + uuid.NewString()[:8],
		ScheduleID:   sched.ID,
		ScheduleName: sched.Name,
		Trigger:      trigger,
		Status:       ScheduleRunStatusRunning,
		HealthLevel:  ScheduleHealthUnknown,
		WeComStatus:  ScheduleWeComSkipped,
		StartedAt:    now,
		HeartbeatAt:  &hb,
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		run.OwnerPod = rt.PodName
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var err error
		if requireIdle {
			err = rt.Agent.CreateScheduleRunIfIdle(ctx, scheduleRunToRecord(run))
		} else {
			err = rt.Agent.CreateScheduleRun(ctx, scheduleRunToRecord(run))
		}
		if err == nil {
			_, _ = rt.Agent.PruneScheduleRunsKeep(ctx, maxScheduleRunsKeep)
		}
		cancel()
		if err != nil {
			if requireIdle && errors.Is(err, store.ErrConflict) {
				return nil, errString("该巡检任务正在运行中，请稍后再试")
			}
			return nil, err
		}
		return cloneScheduleRun(run), nil
	}

	s.mu.Lock()
	if requireIdle {
		for _, cur := range s.runs {
			if cur.ScheduleID == sched.ID && cur.Status == ScheduleRunStatusRunning {
				s.mu.Unlock()
				return nil, errString("该巡检任务正在运行中，请稍后再试")
			}
		}
	}
	s.runs = append([]*AgentScheduleRun{run}, s.runs...)
	var evicted []string
	if len(s.runs) > maxScheduleRunsKeep {
		for _, old := range s.runs[maxScheduleRunsKeep:] {
			evicted = append(evicted, old.ID)
		}
		s.runs = s.runs[:maxScheduleRunsKeep]
	}
	err := s.saveRunsLocked()
	s.mu.Unlock()

	s.deleteOrphanedReports(evicted)
	if err != nil {
		return nil, err
	}
	return cloneScheduleRun(run), nil
}

// UpdateRun 更新已存在的运行记录并落盘
func (s *AgentScheduleStore) UpdateRun(run *AgentScheduleRun) error {
	if run == nil {
		return errString("运行记录不能为空")
	}
	s.mu.Lock()
	if pending, ok := s.pendingReports[run.ID]; ok {
		delete(s.pendingReports, run.ID)
		if pending.objectKey != "" {
			run.ReportObjectKey = pending.objectKey
			run.ReportHTML = ""
		} else if pending.html != "" {
			run.ReportHTML = pending.html
		}
		run.HasHTMLReport = true
	}
	s.mu.Unlock()

	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		if run.OwnerPod == "" {
			run.OwnerPod = rt.PodName
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := rt.Agent.UpdateScheduleRun(ctx, scheduleRunToRecord(run))
		cancel()
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.runs {
		if existing.ID == run.ID {
			if existing.Status == ScheduleRunStatusCanceled && run.Status != ScheduleRunStatusCanceled {
				return errString("任务已取消")
			}
			s.runs[i] = cloneScheduleRun(run)
			return s.saveRunsLocked()
		}
	}
	return errString("运行记录不存在: " + run.ID)
}

// GetRun 按 ID 获取单条运行记录
func (s *AgentScheduleStore) GetRun(runID string) *AgentScheduleRun {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec, err := rt.Agent.GetScheduleRun(ctx, runID)
		cancel()
		if err != nil || rec == nil {
			return nil
		}
		return scheduleRunFromRecord(rec)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.runs {
		if r.ID == runID {
			return cloneScheduleRun(r)
		}
	}
	return nil
}

// ListRuns 按 scheduleID / status 过滤运行记录（最新在前，始终返回非 nil 切片）
func (s *AgentScheduleStore) ListRuns(scheduleID, status string, limit int) []*AgentScheduleRun {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recs, err := rt.Agent.ListScheduleRuns(ctx, scheduleID, status, limit)
		cancel()
		if err != nil {
			logger.Warn("读取 MySQL 定时巡检运行记录失败: " + err.Error())
			return make([]*AgentScheduleRun, 0)
		}
		out := make([]*AgentScheduleRun, 0, len(recs))
		for i := range recs {
			out = append(out, scheduleRunFromRecord(&recs[i]))
		}
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*AgentScheduleRun, 0)
	for _, r := range s.runs {
		if scheduleID != "" && r.ScheduleID != scheduleID {
			continue
		}
		if status != "" && r.Status != status {
			continue
		}
		out = append(out, cloneScheduleRun(r))
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// LatestRunBySchedule 返回每个任务最新一次运行摘要映射
func (s *AgentScheduleStore) LatestRunBySchedule() map[string]*AgentScheduleRunSummary {
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recs, err := rt.Agent.LatestRunBySchedule(ctx)
		cancel()
		if err != nil {
			logger.Warn("读取 MySQL 定时巡检最新运行摘要失败: " + err.Error())
			return make(map[string]*AgentScheduleRunSummary)
		}
		out := make(map[string]*AgentScheduleRunSummary, len(recs))
		for i := range recs {
			r := scheduleRunFromRecord(&recs[i])
			if r != nil && r.ScheduleID != "" {
				out[r.ScheduleID] = toRunSummary(r)
			}
		}
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]*AgentScheduleRunSummary)
	for _, r := range s.runs {
		if _, exists := out[r.ScheduleID]; !exists {
			out[r.ScheduleID] = toRunSummary(r)
		}
	}
	return out
}

func (s *AgentScheduleStore) deleteOrphanedReports(runIDs []string) {
	for _, id := range runIDs {
		if MinIO != nil && MinIO.IsConfigured() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = MinIO.DeleteDump(ctx, scheduleReportObjectKey(id))
			cancel()
		}
		p := s.ReportPath(id)
		if p == "" {
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			logger.Warn("清理过期定时巡检 HTML 报告失败 (" + id + "): " + err.Error())
		}
	}
}
