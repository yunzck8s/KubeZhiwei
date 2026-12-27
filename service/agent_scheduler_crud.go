package service

import (
	"fmt"
	"strings"
	"time"
)

// ListViews 返回全部定时任务视图（附带下次触发时间与最新运行摘要）
func (s *AgentScheduler) ListViews() []*AgentScheduleView {
	if s.requireStore() != nil {
		return []*AgentScheduleView{}
	}
	schedules := s.store.ListSchedules()
	latestMap := s.store.LatestRunBySchedule()
	now := s.nowFn()
	activeRunIDs := make(map[string]string)
	for schedID, summary := range latestMap {
		if summary != nil && summary.Status == ScheduleRunStatusRunning && summary.ID != "" {
			activeRunIDs[schedID] = summary.ID
		}
	}
	s.mu.Lock()
	for schedID, act := range s.active {
		activeRunIDs[schedID] = act.runID
	}
	s.mu.Unlock()

	views := make([]*AgentScheduleView, 0, len(schedules))
	for _, sched := range schedules {
		views = append(views, s.buildScheduleView(sched, activeRunIDs[sched.ID], latestMap[sched.ID], now))
	}
	return views
}

// GetView 返回单条定时任务视图
func (s *AgentScheduler) GetView(id string) (*AgentScheduleView, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	sched := s.store.GetSchedule(id)
	if sched == nil {
		return nil, errString("定时任务不存在: " + id)
	}
	s.mu.Lock()
	var activeRunID string
	if act, ok := s.active[id]; ok {
		activeRunID = act.runID
	}
	s.mu.Unlock()
	return s.buildScheduleView(sched, activeRunID, s.store.LatestRunBySchedule()[id], s.nowFn()), nil
}

func (s *AgentScheduler) buildScheduleView(sched *AgentSchedule, activeRunID string, lastRun *AgentScheduleRunSummary, now time.Time) *AgentScheduleView {
	cp := cloneSchedule(sched)
	view := &AgentScheduleView{
		AgentSchedule: *cp, Running: activeRunID != "", ActiveRunID: activeRunID, LastRun: lastRun,
	}
	if cp.Enabled {
		if cronSched, err := ParseCron(cp.Cron); err == nil {
			if loc, lerr := LoadScheduleLocation(cp.Timezone); lerr == nil {
				effLoc := cronSched.effectiveLocation(loc)
				if next := cronSched.NextRun(now, effLoc); !next.IsZero() {
					view.NextRunAt = next.In(effLoc).Format(time.RFC3339)
				}
			}
		}
	}
	return view
}

// ListRuns 查询运行历史
func (s *AgentScheduler) ListRuns(scheduleID, status string, limit int) []*AgentScheduleRun {
	if s.requireStore() != nil {
		return []*AgentScheduleRun{}
	}
	return s.store.ListRuns(scheduleID, status, limit)
}

// GetRun 获取单条运行历史
func (s *AgentScheduler) GetRun(runID string) *AgentScheduleRun {
	if s.requireStore() != nil {
		return nil
	}
	return s.store.GetRun(runID)
}

// ReadRunReportHTML 读取指定运行记录的离线 HTML 报告
func (s *AgentScheduler) ReadRunReportHTML(runID string) ([]byte, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if s.store.GetRun(runID) == nil {
		return nil, errString("运行记录不存在: " + runID)
	}
	data, err := s.store.ReadReportHTML(runID)
	if err != nil {
		return nil, errString("该次运行暂无可用 HTML 报告")
	}
	return data, nil
}

func (s *AgentScheduler) validateScheduleProvider(providerID, modelID string) error {
	pid := strings.TrimSpace(providerID)
	if pid == "" || s == nil || s.agent == nil || s.agent.Providers == nil {
		return nil
	}
	p, err := s.agent.Providers.Get(pid)
	if err != nil {
		return fmt.Errorf("定时任务指定的供应商不存在: %s", pid)
	}
	if p.OwnerScope == AgentProviderOwnerScopePersonal {
		return errString("定时任务仅支持绑定平台供应商，禁止选择个人供应商: " + p.Name)
	}
	if !p.Enabled {
		return errString("定时任务指定的平台供应商已停用: " + p.Name)
	}
	if mid := strings.TrimSpace(modelID); mid != "" {
		m := p.FindModel(mid)
		if m == nil || m.DefaultDisabled {
			return errString("定时任务指定的模型不存在或已停用: " + mid)
		}
	}
	return nil
}

// CreateSchedule 新建定时任务并返回视图
func (s *AgentScheduler) CreateSchedule(in AgentSchedule) (*AgentScheduleView, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if err := s.validateScheduleProvider(in.ProviderID, in.ModelID); err != nil {
		return nil, err
	}
	created, err := s.store.CreateSchedule(in)
	if err != nil {
		return nil, err
	}
	return s.GetView(created.ID)
}

// UpdateSchedule 更新定时任务并返回视图
func (s *AgentScheduler) UpdateSchedule(id string, in AgentSchedule) (*AgentScheduleView, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if err := s.validateScheduleProvider(in.ProviderID, in.ModelID); err != nil {
		return nil, err
	}
	if _, err := s.store.UpdateSchedule(id, in); err != nil {
		return nil, err
	}
	return s.GetView(id)
}

// DeleteSchedule 删除定时任务（运行中任务不允许删除）
func (s *AgentScheduler) DeleteSchedule(id string) error {
	if err := s.requireStore(); err != nil {
		return err
	}
	s.mu.Lock()
	_, busy := s.active[id]
	s.mu.Unlock()
	if busy {
		return errString("该定时任务正在运行中，请先取消后再删除")
	}
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil && len(s.store.ListRuns(id, ScheduleRunStatusRunning, 1)) > 0 {
		return errString("该定时任务正在运行中，请先取消后再删除")
	}
	return s.store.DeleteSchedule(id)
}

// ToggleSchedule 启停定时任务
func (s *AgentScheduler) ToggleSchedule(id string, enabled bool) (*AgentScheduleView, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if _, err := s.store.SetEnabled(id, enabled); err != nil {
		return nil, err
	}
	return s.GetView(id)
}

// ResetBuiltinSchedule 重置内置巡检任务为系统默认配置
func (s *AgentScheduler) ResetBuiltinSchedule(id string) (*AgentScheduleView, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if _, err := s.store.ResetBuiltinSchedule(id); err != nil {
		return nil, err
	}
	return s.GetView(id)
}
