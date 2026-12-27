package service

import (
	"bytes"
	"context"
	"encoding/json"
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

// HostAuditEntry 主机 SSH 终端命令、SFTP 文件变更与 AI 远程执行审计条目
type HostAuditEntry struct {
	ID           string `json:"id"`
	Ts           string `json:"ts"`
	UserID       string `json:"user_id,omitempty"`
	Actor        string `json:"actor"` // 真实用户名（或历史 ai-agent）
	ActorType    string `json:"actor_type,omitempty"`
	ViaAgent     bool   `json:"via_agent,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	ToolUseID    string `json:"tool_use_id,omitempty"`
	ClientIP     string `json:"client_ip,omitempty"`
	HostID       string `json:"host_id"`
	HostName     string `json:"host_name"`
	HostIP       string `json:"host_ip"`
	SSHUser      string `json:"ssh_user"`
	Action       string `json:"action"` // ssh_connect | ssh_cmd | sftp_write | sftp_upload | sftp_mkdir | sftp_rename | sftp_delete | ai_exec | ai_probe | ai_sftp_read
	Command      string `json:"command"`
	RiskLevel    string `json:"risk_level"` // normal | warning | high_risk_blocked | high_risk_confirmed
	RiskTier     string `json:"risk_tier,omitempty"`
	ApprovalMode string `json:"approval_mode,omitempty"`
	ExitCode     int    `json:"exit_code,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
}

// HostAuditLog 主机命令与操作审计日志器
type HostAuditLog struct {
	filePath string
	mu       sync.Mutex

	summaryMu       sync.RWMutex
	summaryCachedAt time.Time
	summaryTotal    int
	summaryHighRisk int
	summaryRT       *HARuntime
	summaryFilePath string
}

const hostAuditSummaryCacheTTL = 60 * time.Second

type hostAuditSummaryCachePayload struct {
	Total    int `json:"total"`
	HighRisk int `json:"high_risk"`
}

// HostAudit 全局主机审计日志单例
var HostAudit *HostAuditLog

// InitHostAudit 初始化全局主机审计日志单例
func InitHostAudit(filePath string) {
	if strings.TrimSpace(filePath) == "" {
		filePath = "./data/host_audit.jsonl"
	}
	HostAudit = NewHostAuditLog(filePath)
}

func normalizeHostAuditActor(userID, actor string) (string, string) {
	uid := strings.TrimSpace(userID)
	act := strings.TrimSpace(actor)
	if uid == "" && act == "" {
		return "", "admin"
	}
	if act == "" {
		act = uid
	}
	return uid, act
}

// NewHostAuditLog 创建主机审计日志实例
func NewHostAuditLog(filePath string) *HostAuditLog {
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		return &HostAuditLog{filePath: filePath}
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			logger.Error("创建主机审计目录失败: " + err.Error())
		}
	}
	return &HostAuditLog{filePath: filePath}
}

func parseHostAuditTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func hostAuditFromStore(e store.AuditHostLog) HostAuditEntry {
	return HostAuditEntry{
		ID:           e.ID,
		Ts:           e.Ts.UTC().Format(time.RFC3339),
		UserID:       e.UserID,
		Actor:        e.Actor,
		ActorType:    e.ActorType,
		ViaAgent:     e.ViaAgent,
		SessionID:    e.SessionID,
		TurnID:       e.TurnID,
		ToolUseID:    e.ToolUseID,
		ClientIP:     e.ClientIP,
		HostID:       e.HostID,
		HostName:     e.HostName,
		HostIP:       e.HostIP,
		SSHUser:      e.SSHUser,
		Action:       e.Action,
		Command:      e.Command,
		RiskLevel:    e.RiskLevel,
		RiskTier:     e.RiskTier,
		ApprovalMode: e.ApprovalMode,
		ExitCode:     e.ExitCode,
		DurationMs:   e.DurationMs,
	}
}

func hostEntryToStore(entry HostAuditEntry) store.AuditHostLog {
	id := strings.TrimSpace(entry.ID)
	if id == "" {
		id = "ha-" + uuid.NewString()[:8]
	}
	return store.AuditHostLog{
		ID:           id,
		Ts:           parseHostAuditTimestamp(entry.Ts),
		UserID:       entry.UserID,
		Actor:        entry.Actor,
		ActorType:    entry.ActorType,
		ViaAgent:     entry.ViaAgent,
		SessionID:    entry.SessionID,
		TurnID:       entry.TurnID,
		ToolUseID:    entry.ToolUseID,
		ClientIP:     entry.ClientIP,
		HostID:       entry.HostID,
		HostName:     entry.HostName,
		HostIP:       entry.HostIP,
		SSHUser:      entry.SSHUser,
		Action:       entry.Action,
		Command:      entry.Command,
		RiskLevel:    entry.RiskLevel,
		RiskTier:     entry.RiskTier,
		ApprovalMode: entry.ApprovalMode,
		ExitCode:     entry.ExitCode,
		DurationMs:   entry.DurationMs,
	}
}

// Append 追加一条主机审计流水
func (h *HostAuditLog) Append(entry HostAuditEntry) {
	if h == nil {
		return
	}
	if entry.ID == "" {
		entry.ID = "ha-" + uuid.NewString()[:8]
	}
	if entry.Ts == "" {
		entry.Ts = time.Now().UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(entry.Actor) == "" && !entry.ViaAgent && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(entry.Action)), "ai_") {
		entry.Actor = "admin"
	}
	if entry.RiskLevel == "" {
		r, _, _ := ClassifyHostCommandRisk(entry.Command)
		entry.RiskLevel = r
	}
	entry.Command = SanitizeAuditText(entry.Command)
	if enqueueHostAudit(h, entry) {
		return
	}
	h.appendSync(entry)
}

func (h *HostAuditLog) appendSync(entry HostAuditEntry) {
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		h.appendToHASync(rt, entry)
		return
	}
	h.appendToFileSync(entry)
}

func (h *HostAuditLog) appendToHASync(rt *HARuntime, entry HostAuditEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Audit.AppendHostLog(ctx, hostEntryToStore(entry)); err != nil {
		logger.Error("写入 PostgreSQL 主机审计日志失败: " + err.Error())
	}
}

func (h *HostAuditLog) appendToFileSync(entry HostAuditEntry) {
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := os.OpenFile(h.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入主机审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		logger.Error("写入主机审计日志失败: " + err.Error())
	}
}

func (h *HostAuditLog) appendBatchToFile(entries []HostAuditEntry) {
	if h == nil || len(entries) == 0 {
		return
	}
	var buf bytes.Buffer
	for _, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := os.OpenFile(h.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入主机审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(buf.Bytes()); err != nil {
		logger.Error("写入主机审计日志失败: " + err.Error())
	}
}

// List 查询主机审计流水（按时间倒序，支持 keyword / hostID / actor / riskLevel 过滤与分页）
func (h *HostAuditLog) List(keyword, hostID, actor, riskLevel string, page, pageSize int) (int, []HostAuditEntry) {
	return h.ListWithFilter(store.AuditHostFilter{
		HostID:    hostID,
		Actor:     actor,
		RiskLevel: riskLevel,
		Keyword:   keyword,
		Page:      page,
		PageSize:  pageSize,
	})
}

// ListWithFilter 使用结构化条件查询主机审计流水（支持 HostID / Actor / RiskLevel / Keyword）
func (h *HostAuditLog) ListWithFilter(filter store.AuditHostFilter) (int, []HostAuditEntry) {
	return h.ListWithUserFilter("", filter)
}

// ListWithUserFilter 查询主机审计流水，并支持可选 UserID 精确过滤
func (h *HostAuditLog) ListWithUserFilter(userID string, filter store.AuditHostFilter) (int, []HostAuditEntry) {
	if h == nil {
		return 0, []HostAuditEntry{}
	}
	page := filter.Page
	pageSize := filter.PageSize
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 50
	}
	uidFilter := strings.TrimSpace(userID)

	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		q := filter
		q.UserID = uidFilter
		q.Page = page
		q.PageSize = pageSize
		rows, total, err := rt.Audit.ListHostLogs(ctx, q)
		if err != nil {
			logger.Error("查询 MySQL 主机审计日志失败: " + err.Error())
			return 0, []HostAuditEntry{}
		}
		out := make([]HostAuditEntry, 0, len(rows))
		for _, r := range rows {
			out = append(out, hostAuditFromStore(r))
		}
		return total, out
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	data, err := os.ReadFile(h.filePath)
	if err != nil {
		return 0, []HostAuditEntry{}
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) > AuditListMaxLines {
		lines = lines[len(lines)-AuditListMaxLines:]
	}

	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	hFilter := strings.TrimSpace(filter.HostID)
	aFilter := strings.ToLower(strings.TrimSpace(filter.Actor))
	atFilter := strings.TrimSpace(filter.ActorType)
	sFilter := strings.TrimSpace(filter.SessionID)
	tFilter := strings.TrimSpace(filter.TurnID)
	tuFilter := strings.TrimSpace(filter.ToolUseID)
	rFilter := strings.ToLower(strings.TrimSpace(filter.RiskLevel))
	rtFilter := strings.ToLower(strings.TrimSpace(filter.RiskTier))

	filtered := make([]HostAuditEntry, 0, 256)
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var entry HostAuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if uidFilter != "" && entry.UserID != uidFilter {
			continue
		}
		if hFilter != "" && entry.HostID != hFilter && entry.HostIP != hFilter && !strings.EqualFold(entry.HostName, hFilter) {
			continue
		}
		if aFilter != "" && !strings.EqualFold(entry.Actor, aFilter) {
			continue
		}
		if atFilter != "" && !strings.EqualFold(strings.TrimSpace(entry.ActorType), atFilter) {
			continue
		}
		if filter.ViaAgent != nil && entry.ViaAgent != *filter.ViaAgent {
			continue
		}
		if filter.Source != "" && !store.MatchesAuditSource(filter.Source, entry.Actor, entry.ActorType, entry.ViaAgent, entry.Action) {
			continue
		}
		if sFilter != "" && strings.TrimSpace(entry.SessionID) != sFilter {
			continue
		}
		if tFilter != "" && strings.TrimSpace(entry.TurnID) != tFilter {
			continue
		}
		if tuFilter != "" && strings.TrimSpace(entry.ToolUseID) != tuFilter {
			continue
		}
		if rtFilter != "" && !strings.EqualFold(strings.TrimSpace(entry.RiskTier), rtFilter) {
			continue
		}
		if rFilter != "" {
			if rFilter == "high_risk" {
				if entry.RiskLevel != "high_risk_blocked" && entry.RiskLevel != "high_risk_confirmed" && entry.RiskLevel != "warning" {
					continue
				}
			} else if !strings.EqualFold(entry.RiskLevel, rFilter) {
				continue
			}
		}
		if kw != "" {
			matched := strings.Contains(strings.ToLower(entry.Command), kw) ||
				strings.Contains(strings.ToLower(entry.HostName), kw) ||
				strings.Contains(strings.ToLower(entry.HostIP), kw) ||
				strings.Contains(strings.ToLower(entry.SSHUser), kw) ||
				strings.Contains(strings.ToLower(entry.Action), kw) ||
				strings.Contains(strings.ToLower(entry.ClientIP), kw)
			if !matched {
				continue
			}
		}
		filtered = append(filtered, entry)
	}

	start := (page - 1) * pageSize
	if start >= len(filtered) {
		return len(filtered), []HostAuditEntry{}
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	return len(filtered), filtered[start:end]
}

// SummaryCounts 返回主机审计总数与高危命令数（60s 进程内 + Valkey 缓存；HA 模式单次 SQL 聚合查询）。
func (h *HostAuditLog) SummaryCounts(ctx context.Context) (int, int) {
	if h == nil {
		return 0, 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rt := GetHARuntime()
	now := time.Now()

	h.summaryMu.RLock()
	cacheHit := !h.summaryCachedAt.IsZero() &&
		now.Sub(h.summaryCachedAt) < hostAuditSummaryCacheTTL &&
		h.summaryRT == rt &&
		(rt != nil || h.summaryFilePath == h.filePath)
	cachedTotal, cachedHighRisk := h.summaryTotal, h.summaryHighRisk
	h.summaryMu.RUnlock()
	if cacheHit {
		return cachedTotal, cachedHighRisk
	}

	redisKey := store.RedisKeyAuditHostCount("summary")
	if rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
		raw, err := rt.Redis.Client().Get(rCtx, redisKey).Result()
		rCancel()
		if err == nil && raw != "" {
			var payload hostAuditSummaryCachePayload
			if json.Unmarshal([]byte(raw), &payload) == nil {
				h.storeSummaryCache(rt, payload.Total, payload.HighRisk, now)
				return payload.Total, payload.HighRisk
			}
		}
	}

	var (
		total    int
		highRisk int
	)
	if rt != nil && rt.Audit != nil {
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		t, hr, err := rt.Audit.CountHostLogsSummary(qCtx, time.Time{})
		cancel()
		if err != nil {
			logger.Error("汇总 PostgreSQL 主机审计计数失败: " + err.Error())
			return 0, 0
		}
		total, highRisk = t, hr
	} else {
		total, highRisk = h.countSummaryFromFile()
	}

	if rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		if encoded, err := json.Marshal(hostAuditSummaryCachePayload{Total: total, HighRisk: highRisk}); err == nil {
			rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
			_ = rt.Redis.Client().Set(rCtx, redisKey, string(encoded), hostAuditSummaryCacheTTL).Err()
			rCancel()
		}
	}
	h.storeSummaryCache(rt, total, highRisk, now)
	return total, highRisk
}

func (h *HostAuditLog) storeSummaryCache(rt *HARuntime, total, highRisk int, at time.Time) {
	h.summaryMu.Lock()
	h.summaryCachedAt = at
	h.summaryTotal = total
	h.summaryHighRisk = highRisk
	h.summaryRT = rt
	h.summaryFilePath = h.filePath
	h.summaryMu.Unlock()
}

func (h *HostAuditLog) countSummaryFromFile() (int, int) {
	h.mu.Lock()
	data, err := os.ReadFile(h.filePath)
	h.mu.Unlock()
	if err != nil {
		return 0, 0
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) > AuditListMaxLines {
		lines = lines[len(lines)-AuditListMaxLines:]
	}
	total := 0
	highRisk := 0
	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var entry HostAuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		total++
		if entry.RiskLevel == "high_risk_blocked" || entry.RiskLevel == "high_risk_confirmed" || entry.RiskLevel == "warning" {
			highRisk++
		}
	}
	return total, highRisk
}

// HighRiskRule 高危命令拦截规则（对标 JumpServer Command Filter）
type HighRiskRule struct {
	Pattern *regexp.Regexp
	Reason  string
}

var highRiskCommandRules = []HighRiskRule{
	{
		Pattern: regexp.MustCompile(`(?i)\brm\s+(-[a-zA-Z]*[rf][a-zA-Z]*\s+)+(\/\s*$|\/\*|\-\-no\-preserve\-root)`),
		Reason:  "高危操作：递归删除根目录文件（rm -rf /）将导致系统彻底损毁",
	},
	{
		Pattern: regexp.MustCompile(`(?i)(?:^|[;|&]\s*|\bsudo\s+)\bmkfs(?:\.[a-z0-9]+)?\b`),
		Reason:  "高危操作：格式化磁盘分区（mkfs）将擦除块设备数据",
	},
	{
		Pattern: regexp.MustCompile(`(?i)\bdd\b[^\n;|&]*\bof=\/dev\/(?:sd|vd|nvme|hd|xvd|dm-|loop)`),
		Reason:  "高危操作：dd 直接覆写块设备（of=/dev/...）将破坏磁盘分区表或文件系统",
	},
	{
		Pattern: regexp.MustCompile(`(?i)(?:^|[;|&]\s*|\bsudo\s+)\b(?:shutdown|reboot|poweroff|halt)\b|\binit\s+[06]\b`),
		Reason:  "高危操作：宿主机关机或重启（shutdown/reboot/poweroff）将导致节点离线与业务中断",
	},
	{
		Pattern: regexp.MustCompile(`(?i)\b(?:iptables|ip6tables)\s+-[a-zA-Z]*F\b|\bnft\s+flush\s+ruleset\b`),
		Reason:  "高危操作：清空宿主机防火墙规则（iptables -F / nft flush）可能导致 CNI 网络或集群通信中断",
	},
	{
		Pattern: regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
		Reason:  "高危操作：检测到 Shell Fork 炸弹，将立即耗尽宿主机 PID 与内存资源",
	},
}

var warningCommandRegex = regexp.MustCompile(`(?i)\b(?:rm\s+-[a-zA-Z]*[rf]|kill\s+-9|pkill\b|killall\b|systemctl\s+(?:stop|restart|reload|disable|mask|enable|start)\b|sed\s+-[a-zA-Z]*i|chmod\s+-R\s+777|chown\s+-R\b)`)

var hostK8sAdminConfRe = regexp.MustCompile(`(?i)/etc/kubernetes/(?:super-)?admin\.conf\b`)

var kubectlMutatingVerbs = map[string]bool{
	"delete": true, "apply": true, "patch": true, "edit": true, "replace": true,
	"scale": true, "autoscale": true, "drain": true, "cordon": true, "uncordon": true,
	"taint": true, "label": true, "annotate": true, "create": true, "expose": true,
	"run": true, "set": true, "cp": true, "exec": true,
}

var kubectlValueFlags = map[string]bool{
	"-n": true, "--namespace": true, "--kubeconfig": true, "--context": true,
	"-s": true, "--server": true, "--cluster": true, "--user": true,
	"--as": true, "--as-group": true, "--token": true, "-o": true, "--output": true,
	"--request-timeout": true, "--cache-dir": true,
}

var helmMutatingVerbs = map[string]bool{
	"install": true, "upgrade": true, "uninstall": true, "delete": true, "rollback": true,
}

var helmValueFlags = map[string]bool{
	"-n": true, "--namespace": true, "--kubeconfig": true, "--kube-context": true,
	"--kube-apiserver": true, "--kube-token": true, "--registry-config": true,
	"--repository-config": true, "--repository-cache": true,
}

// DetectHostK8sBypassCommand 检测宿主机命令是否执行 mutating kubectl/helm 或访问 /etc/kubernetes/(super-)?admin.conf。
// 仅用于风险提示（warning, shouldBlock=false），绝不阻断执行。
func DetectHostK8sBypassCommand(rawCmd string) (string, bool) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return "", false
	}
	hasAdminConf := hostK8sAdminConfRe.MatchString(cmd)
	hasK8sMutation := hasMutatingKubectlOrHelm(cmd)
	if hasAdminConf && hasK8sMutation {
		return "检测到宿主机命令读取 /etc/kubernetes/admin.conf 并执行 K8s/Helm 变更，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏", true
	}
	if hasAdminConf {
		return "检测到宿主机命令读取 /etc/kubernetes/admin.conf（高权限集群凭据），将绕过平台多集群 RBAC 与集群隔离边界", true
	}
	if hasK8sMutation {
		return "检测到宿主机命令执行 kubectl/helm 变更操作，将绕过平台多集群 RBAC、Dry-Run 预览与自保护护栏", true
	}
	return "", false
}

func hasMutatingKubectlOrHelm(cmd string) bool {
	tokens := splitShellTokensForAudit(cmd)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "|" || tok == ";" || tok == "&&" || tok == "||" {
			continue
		}
		base := tok
		if idx := strings.LastIndex(base, "/"); idx >= 0 {
			base = base[idx+1:]
		}
		base = strings.ToLower(base)
		switch base {
		case "kubectl":
			sub, nextIdx := findNextSubcommandToken(tokens, i+1, kubectlValueFlags)
			if sub == "rollout" {
				sub2, _ := findNextSubcommandToken(tokens, nextIdx, kubectlValueFlags)
				if sub2 != "" && sub2 != "status" && sub2 != "history" {
					return true
				}
			} else if kubectlMutatingVerbs[sub] {
				return true
			}
		case "helm":
			sub, _ := findNextSubcommandToken(tokens, i+1, helmValueFlags)
			if helmMutatingVerbs[sub] {
				return true
			}
		}
	}
	return false
}

func findNextSubcommandToken(tokens []string, start int, valueFlags map[string]bool) (string, int) {
	for i := start; i < len(tokens); i++ {
		t := tokens[i]
		if t == "|" || t == ";" || t == "&&" || t == "||" {
			return "", i
		}
		if strings.HasPrefix(t, "-") {
			if !strings.Contains(t, "=") && valueFlags[strings.ToLower(t)] && i+1 < len(tokens) {
				i++
			}
			continue
		}
		return strings.ToLower(t), i + 1
	}
	return "", len(tokens)
}

func splitShellTokensForAudit(cmd string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case ' ', '\t', '\n', '\r':
			flush()
		case '|', '&', ';':
			flush()
			if i+1 < len(cmd) && (cmd[i+1] == c) && (c == '|' || c == '&') {
				tokens = append(tokens, cmd[i:i+2])
				i++
			} else {
				tokens = append(tokens, string(c))
			}
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return tokens
}

// ClassifyHostCommandRisk 判定命令的风险等级、拦截原因及是否默认拦截
func ClassifyHostCommandRisk(rawCmd string) (riskLevel string, reason string, shouldBlock bool) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return "normal", "", false
	}
	for _, r := range highRiskCommandRules {
		if r.Pattern.MatchString(cmd) {
			return "high_risk_blocked", r.Reason, true
		}
	}
	if reason, matched := DetectHostK8sBypassCommand(cmd); matched {
		return "warning", reason, false
	}
	if warningCommandRegex.MatchString(cmd) {
		return "warning", "包含文件删除或进程/服务变更操作", false
	}
	return "normal", "", false
}
