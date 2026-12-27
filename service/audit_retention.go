package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/wonderivan/logger"
)

const auditRetentionInterval = 24 * time.Hour

var (
	auditRetentionMu      sync.Mutex
	lastAuditRetentionRun time.Time
)

// RunDailyAuditRetention 由 HA Leader 每 24 小时触发一次，按保留期清理三张审计日志表与过期 AI 系统会话。
func RunDailyAuditRetention(ctx context.Context) error {
	return runDailyAuditRetention(ctx, config.GetWebhookConfig())
}

func runDailyAuditRetention(ctx context.Context, cfg *config.AppConfig) error {
	rt := GetHARuntime()
	if rt == nil || (rt.Audit == nil && rt.Agent == nil) {
		return nil
	}

	auditRetentionMu.Lock()
	recentlyRan := !lastAuditRetentionRun.IsZero() && time.Since(lastAuditRetentionRun) < auditRetentionInterval
	auditRetentionMu.Unlock()
	if recentlyRan {
		return nil
	}

	err := pruneAuditAndSystemSessions(ctx, cfg)
	if err != nil {
		return err
	}

	auditRetentionMu.Lock()
	lastAuditRetentionRun = time.Now()
	auditRetentionMu.Unlock()
	return nil
}

func pruneAuditAndSystemSessions(ctx context.Context, cfg *config.AppConfig) error {
	rt := GetHARuntime()
	if rt == nil || (rt.Audit == nil && rt.Agent == nil) {
		return nil
	}

	auditDays := config.DefaultAuditRetentionDays
	sessionDays := config.DefaultSystemSessionRetentionDays
	if cfg != nil {
		auditDays = cfg.Audit.EffectiveAuditRetentionDays()
		sessionDays = cfg.Audit.EffectiveSystemSessionRetentionDays()
	}
	if auditDays <= 0 && sessionDays <= 0 {
		return nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	now := time.Now().UTC()
	var (
		errs         []error
		platDeleted  int64
		hostDeleted  int64
		agentDeleted int64
		sessDeleted  int64
	)

	if auditDays > 0 && rt.Audit != nil {
		auditCutoff := now.Add(-time.Duration(auditDays) * 24 * time.Hour)
		if n, err := rt.Audit.PrunePlatformLogsBefore(rCtx, auditCutoff); err != nil {
			errs = append(errs, fmt.Errorf("prune audit_platform_logs: %w", err))
		} else {
			platDeleted = n
		}
		if n, err := rt.Audit.PruneHostLogsBefore(rCtx, auditCutoff); err != nil {
			errs = append(errs, fmt.Errorf("prune audit_host_logs: %w", err))
		} else {
			hostDeleted = n
		}
		if n, err := rt.Audit.PruneAgentLogsBefore(rCtx, auditCutoff); err != nil {
			errs = append(errs, fmt.Errorf("prune audit_agent_logs: %w", err))
		} else {
			agentDeleted = n
		}
	}

	if sessionDays > 0 && rt.Agent != nil {
		if cleaner, ok := rt.Agent.(interface {
			DeleteExpiredSystemSessions(context.Context, time.Time) (int64, error)
		}); ok {
			sessCutoff := now.Add(-time.Duration(sessionDays) * 24 * time.Hour)
			if n, err := cleaner.DeleteExpiredSystemSessions(rCtx, sessCutoff); err != nil {
				errs = append(errs, fmt.Errorf("prune agent_sessions: %w", err))
			} else {
				sessDeleted = n
			}
		}
	}

	if platDeleted+hostDeleted+agentDeleted+sessDeleted > 0 {
		logger.Info("[Leader] 每日审计与系统会话过期清理完成: platform=%d host=%d agent=%d system_sessions=%d",
			platDeleted, hostDeleted, agentDeleted, sessDeleted)
	}
	return errors.Join(errs...)
}
