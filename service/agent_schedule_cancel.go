package service

import (
	"context"
	"time"
)

// cancelRunning 在取消超时和跨副本回执丢失时只写终态，避免覆盖并发对账。
func (s *AgentScheduleStore) cancelRunning(id string, at time.Time) error {
	const reason = "任务已手动取消"
	if rt := GetHARuntime(); rt != nil && rt.Agent != nil {
		repo, ok := rt.Agent.(interface {
			CancelRunningSchedule(context.Context, string, time.Time, string) error
		})
		if !ok {
			return errString("当前存储不支持原子取消")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return repo.CancelRunningSchedule(ctx, id, at, reason)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, run := range s.runs {
		if run.ID != id {
			continue
		}
		if run.Status != ScheduleRunStatusRunning {
			return nil
		}
		next := cloneScheduleRun(run)
		next.Status, next.Error = ScheduleRunStatusCanceled, reason
		next.FinishedAt, next.DurationMs = at.Format(time.RFC3339), computeDurationMs(next.StartedAt, at)
		s.runs[i] = next
		if err := s.saveRunsLocked(); err != nil {
			s.runs[i] = run
			return err
		}
		return nil
	}
	return errString("运行记录不存在: " + id)
}
