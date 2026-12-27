package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (r *legacyImportRunner) prepareHosts() (*legacyImportPlan, error) {
	raw, src, sum := r.readConfigMapOrFile("hosts.json", r.opts.HostsFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		Hosts         []HostAsset        `json:"hosts"`
		Credentials   []HostCredential   `json:"credentials"`
		QuickCommands []HostQuickCommand `json:"quick_commands"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	total := len(payload.Credentials) + len(payload.Hosts) + len(payload.QuickCommands)
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: total,
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range payload.Credentials {
				c := payload.Credentials[i]
				if err := r.hostRepo.upsertCredentialWithExec(ctx, tx, &c); err != nil {
					return count, err
				}
				count++
			}
			for i := range payload.Hosts {
				h := payload.Hosts[i]
				if err := r.hostRepo.upsertHostWithExec(ctx, tx, &h); err != nil {
					return count, err
				}
				count++
			}
			for i := range payload.QuickCommands {
				qc := payload.QuickCommands[i]
				if err := r.hostRepo.upsertQuickCommandWithExec(ctx, tx, &qc); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareNotifiers() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.NotifiersFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		Entries []NotifierEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(payload.Entries),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range payload.Entries {
				n := payload.Entries[i]
				if err := r.alertRepo.upsertNotifierWithExec(ctx, tx, &n); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareLogSavedViews() (*legacyImportPlan, error) {
	raw, src, sum := r.readConfigMapOrFile("log_saved_views.json", r.opts.LogSavedViewsFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		Views []LogSavedViewRecord `json:"views"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	filtered := make([]LogSavedViewRecord, 0, len(payload.Views))
	for _, v := range payload.Views {
		if strings.HasPrefix(strings.TrimSpace(v.ID), "builtin-") || v.Builtin {
			continue
		}
		filtered = append(filtered, v)
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(filtered),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range filtered {
				v := filtered[i]
				if err := r.alertRepo.upsertLogSavedViewWithExec(ctx, tx, &v); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareSilences() (*legacyImportPlan, error) {
	raw, src, sum := r.readConfigMapOrFile("silences.json", r.opts.SilencesFile)
	if src == "" {
		return nil, nil
	}
	var list []AlertSilenceRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(list),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range list {
				s := list[i]
				if err := r.alertRepo.upsertSilenceWithExec(ctx, tx, &s); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAlertStates() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.AlertStatesFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		States map[string]struct {
			Alert             json.RawMessage      `json:"alert"`
			FirstSeen         time.Time            `json:"first_seen"`
			LastNotified      time.Time            `json:"last_notified"`
			Notified          bool                 `json:"notified"`
			MissingSince      *time.Time           `json:"missing_since,omitempty"`
			PendingRetry      bool                 `json:"pending_retry,omitempty"`
			DeliveredChannels map[string]time.Time `json:"delivered_channels,omitempty"`
		} `json:"states"`
		CycleSets map[string][]string `json:"cycle_sets,omitempty"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	total := len(payload.States) + len(payload.CycleSets)
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: total,
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for fp, st := range payload.States {
				rec := &AlertStateRecord{
					Fingerprint:       fp,
					AlertJSON:         string(st.Alert),
					FirstSeen:         st.FirstSeen,
					LastNotified:      st.LastNotified,
					Notified:          st.Notified,
					MissingSince:      st.MissingSince,
					PendingRetry:      st.PendingRetry,
					DeliveredChannels: st.DeliveredChannels,
				}
				if err := r.alertRepo.upsertAlertStateWithExec(ctx, tx, rec); err != nil {
					return count, err
				}
				count++
			}
			for k, fps := range payload.CycleSets {
				if err := r.alertRepo.upsertCycleSetWithExec(ctx, tx, k, fps); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}


func (r *legacyImportRunner) prepareMonitorSLO() (*legacyImportPlan, error) {
	return r.prepareKVSource(PlatformKVKeyMonitorSLO, "monitor_slo.json", r.opts.MonitorSLOFile, true)
}

func (r *legacyImportRunner) prepareMonitorSLASettings() (*legacyImportPlan, error) {
	return r.prepareKVSource(PlatformKVKeyMonitorSLASettings, "monitor_sla_settings.json", r.opts.SLASettingsFile, true)
}

func (r *legacyImportRunner) prepareOOMWindows() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.OOMWindowsFile)
	if src == "" {
		return nil, nil
	}
	var windows map[string]struct {
		DumpedAt time.Time `json:"dumped_at"`
		Image    string    `json:"image"`
		Failed   bool      `json:"failed"`
	}
	if err := json.Unmarshal(raw, &windows); err != nil {
		return nil, err
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(windows),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for key, w := range windows {
				if err := r.oomRepo.upsertWindowWithExec(ctx, tx, &OOMDumpWindow{
					DedupKey: key,
					DumpedAt: w.DumpedAt,
					Image:    w.Image,
					Failed:   w.Failed,
				}); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentProviders() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.ProvidersFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		Providers []AgentProviderRecord `json:"providers"`
		Settings  json.RawMessage       `json:"settings"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	trimmedSettings := bytes.TrimSpace(payload.Settings)
	hasSettings := len(trimmedSettings) > 0 && string(trimmedSettings) != "null"
	total := len(payload.Providers)
	if hasSettings {
		total++
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: total,
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range payload.Providers {
				p := payload.Providers[i]
				if err := r.agentRepo.upsertProviderWithExec(ctx, tx, &p); err != nil {
					return count, err
				}
				count++
			}
			if hasSettings {
				if _, err := r.kvRepo.setWithExec(ctx, tx, PlatformKVKeyAgentSceneSettings, string(payload.Settings), "legacy-import"); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentSidecarSettings() (*legacyImportPlan, error) {
	return r.prepareKVSource(PlatformKVKeyAgentSidecarSettings, "", r.opts.SidecarSettingsFile, false)
}

func (r *legacyImportRunner) prepareAgentSkills() (*legacyImportPlan, error) {
	return r.prepareKVSource(PlatformKVKeyAgentSkillsDisabled, "", r.opts.SkillsStateFile, false)
}

func (r *legacyImportRunner) prepareAgentSessions() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.SessionsFile)
	if src == "" {
		return nil, nil
	}
	var list []AgentSessionRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(list),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range list {
				s := list[i]
				if s.OwnerUserID == "" {
					s.OwnerUserID = r.opts.DefaultOwnerUserID
				}
				if err := r.agentRepo.upsertSessionWithExec(ctx, tx, &s); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentAlertReports() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.AlertReportsFile)
	if src == "" {
		return nil, nil
	}
	var payload struct {
		Reports []struct {
			ID                 string            `json:"id"`
			Fingerprint        string            `json:"fingerprint"`
			StartsAt           string            `json:"starts_at"`
			AlertName          string            `json:"alertname"`
			Severity           string            `json:"severity"`
			Labels             map[string]string `json:"labels"`
			Annotations        map[string]string `json:"annotations"`
			Status             string            `json:"status"`
			ReportMD           string            `json:"report_md"`
			SessionID          string            `json:"session_id"`
			ProviderName       string            `json:"provider_name"`
			Model              string            `json:"model"`
			Effort             string            `json:"effort"`
			InputTokens        int64             `json:"input_tokens"`
			OutputTokens       int64             `json:"output_tokens"`
			CostUSD            float64           `json:"cost_usd"`
			Error              string            `json:"error"`
			CreatedAt          string            `json:"created_at"`
			FinishedAt         string            `json:"finished_at"`
			Occurrences        int               `json:"occurrences"`
			LastOccurAt        string            `json:"last_occur_at"`
			ResolvedAt         string            `json:"resolved_at"`
			FollowUps          []AgentFollowUp   `json:"follow_ups"`
			RemediationActions json.RawMessage   `json:"remediation_actions"`
		} `json:"reports"`
		AutoExecutionLog []struct {
			OwnerKey   string `json:"owner_key"`
			Cluster    string `json:"cluster"`
			Namespace  string `json:"namespace"`
			ExecutedAt string `json:"executed_at"`
		} `json:"auto_execution_log"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	reports := make([]*AgentAlertReportRecord, 0, len(payload.Reports))
	for _, item := range payload.Reports {
		status := item.Status
		errText := item.Error
		if status == "running" {
			status = "failed"
			if errText == "" {
				errText = "存量迁移时历史运行态已收敛"
			}
		}
		var finishedPtr *time.Time
		if strings.TrimSpace(item.FinishedAt) != "" {
			t := parseFlexibleTime(item.FinishedAt)
			finishedPtr = &t
		}
		reports = append(reports, &AgentAlertReportRecord{
			ID:                 item.ID,
			Fingerprint:        item.Fingerprint,
			StartsAt:           item.StartsAt,
			AlertName:          item.AlertName,
			Severity:           item.Severity,
			Cluster:            strings.TrimSpace(item.Labels["cluster"]),
			Namespace:          strings.TrimSpace(item.Labels["namespace"]),
			Labels:             item.Labels,
			Annotations:        item.Annotations,
			Status:             status,
			ReportMD:           item.ReportMD,
			SessionID:          item.SessionID,
			ProviderName:       item.ProviderName,
			Model:              item.Model,
			Effort:             item.Effort,
			InputTokens:        item.InputTokens,
			OutputTokens:       item.OutputTokens,
			CostUSD:            item.CostUSD,
			Error:              errText,
			Occurrences:        item.Occurrences,
			LastOccurAt:        item.LastOccurAt,
			ResolvedAt:         item.ResolvedAt,
			FollowUps:          item.FollowUps,
			RemediationActions: item.RemediationActions,
			CreatedAt:          parseFlexibleTime(item.CreatedAt),
			FinishedAt:         finishedPtr,
		})
	}
	autoExecs := make([]AgentRemediationExecRecord, 0, len(payload.AutoExecutionLog))
	for _, entry := range payload.AutoExecutionLog {
		if strings.TrimSpace(entry.OwnerKey) == "" {
			continue
		}
		autoExecs = append(autoExecs, AgentRemediationExecRecord{
			OwnerKey:   entry.OwnerKey,
			Cluster:    entry.Cluster,
			Namespace:  entry.Namespace,
			ExecutedAt: parseFlexibleTime(entry.ExecutedAt),
		})
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(reports) + len(autoExecs),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for _, rec := range reports {
				if err := r.agentRepo.upsertReportWithExec(ctx, tx, rec); err != nil {
					return count, err
				}
				count++
			}
			for _, execRec := range autoExecs {
				if err := r.agentRepo.recordRemediationExecWithExec(ctx, tx, execRec); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentSchedules() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.SchedulesFile)
	if src == "" {
		return nil, nil
	}
	var list []AgentScheduleRecord
	var wrapper struct {
		Schedules []AgentScheduleRecord `json:"schedules"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Schedules != nil {
		list = wrapper.Schedules
	} else if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(list),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for i := range list {
				s := list[i]
				if err := r.agentRepo.upsertScheduleWithExec(ctx, tx, &s); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentScheduleRuns() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.ScheduleRunsFile)
	if src == "" {
		return nil, nil
	}
	type rawRun struct {
		ID              string  `json:"id"`
		ScheduleID      string  `json:"schedule_id"`
		ScheduleName    string  `json:"schedule_name"`
		Trigger         string  `json:"trigger"`
		Status          string  `json:"status"`
		HealthLevel     string  `json:"health_level"`
		SessionID       string  `json:"session_id"`
		ReportFile      string  `json:"report_file"`
		ReportObjectKey string  `json:"report_object_key"`
		HasHTMLReport   bool    `json:"has_html_report"`
		SummaryMarkdown string  `json:"summary_markdown"`
		WeComStatus     string  `json:"wecom_status"`
		WeComDetail     string  `json:"wecom_detail"`
		ProviderName    string  `json:"provider_name"`
		ModelID         string  `json:"model_id"`
		InputTokens     int64   `json:"input_tokens"`
		OutputTokens    int64   `json:"output_tokens"`
		CostUSD         float64 `json:"cost_usd"`
		Error           string  `json:"error"`
		StartedAt       string  `json:"started_at"`
		FinishedAt      string  `json:"finished_at"`
		DurationMs      int64   `json:"duration_ms"`
	}
	var list []rawRun
	var wrapper struct {
		Runs []rawRun `json:"runs"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Runs != nil {
		list = wrapper.Runs
	} else if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	reportsDir := filepath.Join(filepath.Dir(r.opts.ScheduleRunsFile), "schedule_reports")
	recs := make([]*AgentScheduleRunRecord, 0, len(list))
	for _, item := range list {
		status, errText := item.Status, item.Error
		if status == "running" {
			status = "failed"
			if errText == "" {
				errText = "存量迁移时历史运行态已收敛"
			}
		}
		var finishedPtr *time.Time
		if strings.TrimSpace(item.FinishedAt) != "" {
			t := parseFlexibleTime(item.FinishedAt)
			finishedPtr = &t
		}
		reportHTML := ""
		if item.HasHTMLReport || item.ReportFile != "" {
			candidate := filepath.Join(reportsDir, item.ID+".html")
			if item.ReportFile != "" {
				candidate = filepath.Join(reportsDir, filepath.Base(item.ReportFile))
			}
			if htmlBytes, rerr := os.ReadFile(candidate); rerr == nil {
				reportHTML = string(htmlBytes)
			}
		}
		objKey := strings.TrimSpace(item.ReportObjectKey)
		recs = append(recs, &AgentScheduleRunRecord{
			ID: item.ID, ScheduleID: item.ScheduleID, ScheduleName: item.ScheduleName,
			Trigger: item.Trigger, Status: status, HealthLevel: item.HealthLevel,
			SessionID: item.SessionID, ReportFile: item.ReportFile, ReportObjectKey: objKey, ReportHTML: reportHTML,
			HasHTMLReport: item.HasHTMLReport || objKey != "" || reportHTML != "", SummaryMarkdown: item.SummaryMarkdown,
			WeComStatus: item.WeComStatus, WeComDetail: item.WeComDetail, ProviderName: item.ProviderName,
			ModelID: item.ModelID, InputTokens: item.InputTokens, OutputTokens: item.OutputTokens,
			CostUSD: item.CostUSD, Error: errText, StartedAt: parseFlexibleTime(item.StartedAt),
			FinishedAt: finishedPtr, DurationMs: item.DurationMs,
		})
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(recs),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			count := 0
			for _, rec := range recs {
				if err := r.agentRepo.upsertScheduleRunWithExec(ctx, tx, rec); err != nil {
					return count, err
				}
				count++
			}
			return count, nil
		},
	}, nil
}

func (r *legacyImportRunner) prepareApmDatasources() (*legacyImportPlan, error) {
	var raw []byte
	var src, sum string
	if r.secretData != nil {
		if secRaw, ok := r.secretData["datasources.json"]; ok && len(bytes.TrimSpace(secRaw)) > 0 {
			raw = secRaw
			src = "secret:" + r.opts.ApmSecretName + "/datasources.json"
			sum = sha256Hex(raw)
		}
	}
	if src == "" {
		raw, src, sum = readLocalSource(r.opts.ApmDatasourcesFile)
	}
	if src == "" {
		return nil, nil
	}

	type apmEntry struct {
		ClickHouseAddr     string `json:"clickhouseAddr,omitempty"`
		ClickHouseDatabase string `json:"clickhouseDatabase,omitempty"`
		ClickHouseUser     string `json:"clickhouseUser,omitempty"`
		ClickHousePassword string `json:"clickhousePassword,omitempty"`
		MetricsEndpoint    string `json:"metricsEndpoint,omitempty"`
		UpdatedAt          string `json:"updatedAt,omitempty"`
	}
	var doc struct {
		Default  apmEntry            `json:"default"`
		Clusters map[string]apmEntry `json:"clusters,omitempty"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	encryptEntry := func(e *apmEntry) error {
		if e.ClickHousePassword == "" || r.cipher == nil {
			return nil
		}
		enc, err := r.cipher.EncryptIfPlain(e.ClickHousePassword)
		if err != nil {
			return err
		}
		e.ClickHousePassword = enc
		return nil
	}
	if err := encryptEntry(&doc.Default); err != nil {
		return nil, err
	}
	for k, e := range doc.Clusters {
		if err := encryptEntry(&e); err != nil {
			return nil, err
		}
		doc.Clusters[k] = e
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	total := 1 + len(doc.Clusters)
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: total,
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			if _, err := r.kvRepo.setWithExec(ctx, tx, PlatformKVKeyApmDatasources, string(encoded), "legacy-import"); err != nil {
				return 0, err
			}
			return total, nil
		},
	}, nil
}

func (r *legacyImportRunner) preparePlatformAudit() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.PlatformAuditFile)
	if src == "" {
		return nil, nil
	}
	entries := make([]AuditPlatformLog, 0)
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var item struct {
			Ts         string `json:"ts"`
			UserID     string `json:"user_id"`
			Actor      string `json:"actor"`
			ClientIP   string `json:"client_ip"`
			Method     string `json:"method"`
			Path       string `json:"path"`
			Action     string `json:"action"`
			Cluster    string `json:"cluster"`
			Kind       string `json:"kind"`
			Namespace  string `json:"namespace"`
			Name       string `json:"name"`
			Status     int    `json:"status"`
			DurationMs int64  `json:"duration_ms"`
		}
		if json.Unmarshal(trimmed, &item) != nil {
			continue
		}
		entries = append(entries, AuditPlatformLog{
			Ts: parseFlexibleTime(item.Ts), UserID: item.UserID, Actor: item.Actor, ClientIP: item.ClientIP,
			Method: item.Method, Path: item.Path, Action: item.Action, Cluster: item.Cluster,
			Kind: item.Kind, Namespace: item.Namespace, Name: item.Name,
			Status: item.Status, DurationMs: item.DurationMs,
		})
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(entries),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			return r.auditRepo.batchInsertPlatformLogsWithExec(ctx, tx, entries)
		},
	}, nil
}

func (r *legacyImportRunner) prepareHostAudit() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.HostAuditFile)
	if src == "" {
		return nil, nil
	}
	entries := make([]AuditHostLog, 0)
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var item struct {
			ID         string `json:"id"`
			Ts         string `json:"ts"`
			UserID     string `json:"user_id"`
			Actor      string `json:"actor"`
			SessionID  string `json:"session_id"`
			ClientIP   string `json:"client_ip"`
			HostID     string `json:"host_id"`
			HostName   string `json:"host_name"`
			HostIP     string `json:"host_ip"`
			SSHUser    string `json:"ssh_user"`
			Action     string `json:"action"`
			Command    string `json:"command"`
			RiskLevel  string `json:"risk_level"`
			ExitCode   int    `json:"exit_code"`
			DurationMs int64  `json:"duration_ms"`
		}
		if json.Unmarshal(trimmed, &item) != nil {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = "legacy-ha-" + sha256Hex(trimmed)[:20]
		}
		entries = append(entries, AuditHostLog{
			ID: id, Ts: parseFlexibleTime(item.Ts), UserID: item.UserID, Actor: item.Actor, SessionID: item.SessionID,
			ClientIP: item.ClientIP, HostID: item.HostID, HostName: item.HostName, HostIP: item.HostIP,
			SSHUser: item.SSHUser, Action: item.Action, Command: item.Command, RiskLevel: item.RiskLevel,
			ExitCode: item.ExitCode, DurationMs: item.DurationMs,
		})
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(entries),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			return r.auditRepo.batchInsertHostLogsWithExec(ctx, tx, entries)
		},
	}, nil
}

func (r *legacyImportRunner) prepareAgentAudit() (*legacyImportPlan, error) {
	raw, src, sum := readLocalSource(r.opts.AgentAuditFile)
	if src == "" {
		return nil, nil
	}
	entries := make([]AuditAgentLog, 0)
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var item struct {
			Ts               string          `json:"ts"`
			UserID           string          `json:"user_id"`
			Actor            string          `json:"actor"`
			SessionID        string          `json:"session_id"`
			SdkSessionID     string          `json:"sdk_session_id"`
			ParentToolUseID  string          `json:"parent_tool_use_id"`
			AuditEventID     string          `json:"audit_event_id"`
			ToolName         string          `json:"tool_name"`
			ToolInput        json.RawMessage `json:"tool_input"`
			DurationMs       *int64          `json:"duration_ms"`
			DurationRecorded *bool           `json:"duration_recorded"`
			IsError          *bool           `json:"is_error"`
			Decision         string          `json:"decision"`
			Reason           string          `json:"reason"`
		}
		if json.Unmarshal(trimmed, &item) != nil {
			continue
		}
		var durVal int64
		var durRec bool
		if item.DurationRecorded != nil {
			durRec = *item.DurationRecorded
			if item.DurationMs != nil {
				durVal = *item.DurationMs
			}
		} else if item.DurationMs != nil {
			durVal = *item.DurationMs
			durRec = true
		}
		entries = append(entries, AuditAgentLog{
			AuditEventID:     strings.TrimSpace(item.AuditEventID),
			Ts:               parseFlexibleTime(item.Ts),
			UserID:           item.UserID,
			Actor:            item.Actor,
			SessionID:        item.SessionID,
			SdkSessionID:     item.SdkSessionID,
			ParentToolUseID:  strings.TrimSpace(item.ParentToolUseID),
			ToolName:         item.ToolName,
			ToolInputJSON:    string(item.ToolInput),
			DurationMs:       durVal,
			DurationRecorded: durRec,
			IsError:          item.IsError,
			Decision:         item.Decision,
			Reason:           item.Reason,
		})
	}
	return &legacyImportPlan{
		sourceDesc:  src,
		checksum:    sum,
		sourceCount: len(entries),
		exec: func(ctx context.Context, tx *sql.Tx) (int, error) {
			return r.auditRepo.batchInsertAgentLogsWithExec(ctx, tx, entries)
		},
	}, nil
}
