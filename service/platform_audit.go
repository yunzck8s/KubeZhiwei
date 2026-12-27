package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	syaml "sigs.k8s.io/yaml"
)

const (
	AuditActorTypeHuman      = "human"
	AuditActorTypeHumanViaAI = "human_via_ai"
	AuditActorTypeSystem     = "system"
	AuditActorTypeService    = "service"
)

// PlatformAuditEntry 平台人工写操作与敏感读取审计条目
type PlatformAuditEntry struct {
	EventID    string `json:"-"`
	Ts         string `json:"ts"`
	UserID     string `json:"user_id,omitempty"`
	Actor      string `json:"actor"`
	ActorType  string `json:"actor_type,omitempty"`
	ViaAgent   bool   `json:"via_agent,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	ToolUseID  string `json:"tool_use_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	ClientIP   string `json:"client_ip"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Action     string `json:"action"`
	Cluster    string `json:"cluster,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name,omitempty"`
	Status     int    `json:"status"`
	DurationMs int64  `json:"duration_ms"`
}

// PlatformAuditLog 平台操作审计日志追加与查询器
type PlatformAuditLog struct {
	filePath string
	mu       sync.Mutex
}

// PlatformAudit 全局平台审计日志单例
var PlatformAudit *PlatformAuditLog

// InitPlatformAudit 初始化全局平台审计日志单例
func InitPlatformAudit(filePath string) {
	if strings.TrimSpace(filePath) == "" {
		filePath = "./data/platform_audit.jsonl"
	}
	PlatformAudit = NewPlatformAuditLog(filePath)
}

// NewPlatformAuditLog 创建平台审计日志实例
func NewPlatformAuditLog(filePath string) *PlatformAuditLog {
	if rt := GetHARuntime(); rt != nil && rt.Audit != nil {
		return &PlatformAuditLog{filePath: filePath}
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			logger.Error("创建平台审计目录失败: " + err.Error())
		}
	}
	return &PlatformAuditLog{filePath: filePath}
}

// Append 追加一条平台操作审计记录
func (p *PlatformAuditLog) Append(entry PlatformAuditEntry) {
	if p == nil {
		return
	}
	if strings.TrimSpace(entry.EventID) == "" {
		entry.EventID = "pa-" + uuid.NewString()
	}
	if entry.Ts == "" {
		entry.Ts = time.Now().UTC().Format(time.RFC3339)
	}
	if appendPlatformAuditToHA(entry) {
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	f, err := os.OpenFile(p.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("写入平台审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		logger.Error("写入平台审计日志失败: " + err.Error())
	}
}

// List 查询平台操作审计记录（按写入时间倒序，支持 keyword / method / kind 过滤与分页）
func (p *PlatformAuditLog) List(keyword, method, kind string, page, pageSize int) (int, []PlatformAuditEntry) {
	return p.ListWithFilter(store.AuditPlatformFilter{
		Keyword:  keyword,
		Method:   method,
		Kind:     kind,
		Page:     page,
		PageSize: pageSize,
	})
}

// ListWithFilter 使用结构化条件查询平台审计记录（支持 Actor / Cluster / Method / Kind / Keyword）
func (p *PlatformAuditLog) ListWithFilter(filter store.AuditPlatformFilter) (int, []PlatformAuditEntry) {
	return p.ListWithUserFilter("", filter)
}

func auditPlatformLogToEntry(r store.AuditPlatformLog) PlatformAuditEntry {
	return PlatformAuditEntry{
		Ts:         r.Ts.UTC().Format(time.RFC3339),
		UserID:     r.UserID,
		Actor:      r.Actor,
		ActorType:  r.ActorType,
		ViaAgent:   r.ViaAgent,
		SessionID:  r.SessionID,
		TurnID:     r.TurnID,
		ToolUseID:  r.ToolUseID,
		ToolName:   r.ToolName,
		ClientIP:   r.ClientIP,
		Method:     r.Method,
		Path:       r.Path,
		Action:     r.Action,
		Cluster:    r.Cluster,
		Kind:       r.Kind,
		Namespace:  r.Namespace,
		Name:       r.Name,
		Status:     r.Status,
		DurationMs: r.DurationMs,
	}
}

func listPlatformAuditFromHARepo(userID string, filter store.AuditPlatformFilter) (int, []PlatformAuditEntry, bool) {
	rt := GetHARuntime()
	if rt == nil || rt.Audit == nil {
		return 0, nil, false
	}
	page, pageSize := normalizeServiceAuditPage(filter.Page, filter.PageSize)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qFilter := filter
	qFilter.UserID = strings.TrimSpace(userID)
	qFilter.Page, qFilter.PageSize = page, pageSize
	rows, total, err := rt.Audit.ListPlatformLogs(ctx, qFilter)
	if err != nil {
		logger.Warn("[HA] 查询平台审计日志失败: %v", err)
		return 0, []PlatformAuditEntry{}, true
	}
	out := make([]PlatformAuditEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, auditPlatformLogToEntry(r))
	}
	return total, out, true
}

// ListWithUserFilter 查询平台操作审计记录，并支持可选 UserID 精确过滤
func (p *PlatformAuditLog) ListWithUserFilter(userID string, filter store.AuditPlatformFilter) (int, []PlatformAuditEntry) {
	if p == nil {
		return 0, []PlatformAuditEntry{}
	}
	if total, items, ok := listPlatformAuditFromHARepo(userID, filter); ok {
		return total, items
	}
	page, pageSize := normalizeServiceAuditPage(filter.Page, filter.PageSize)
	uidFilter := strings.TrimSpace(userID)

	p.mu.Lock()
	defer p.mu.Unlock()
	data, err := os.ReadFile(p.filePath)
	if err != nil {
		return 0, []PlatformAuditEntry{}
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) > AuditListMaxLines {
		lines = lines[len(lines)-AuditListMaxLines:]
	}

	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	aFilter := strings.TrimSpace(filter.Actor)
	atFilter := strings.TrimSpace(filter.ActorType)
	sFilter := strings.TrimSpace(filter.SessionID)
	tFilter := strings.TrimSpace(filter.TurnID)
	tuFilter := strings.TrimSpace(filter.ToolUseID)
	tnFilter := strings.TrimSpace(filter.ToolName)
	cFilter := strings.TrimSpace(filter.Cluster)
	mFilter := strings.ToUpper(strings.TrimSpace(filter.Method))
	kFilter := strings.ToLower(strings.TrimSpace(filter.Kind))

	filtered := make([]PlatformAuditEntry, 0, 256)
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var entry PlatformAuditEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if uidFilter != "" && entry.UserID != uidFilter {
			continue
		}
		if aFilter != "" && !strings.EqualFold(strings.TrimSpace(entry.Actor), aFilter) {
			continue
		}
		if atFilter != "" && !strings.EqualFold(strings.TrimSpace(entry.ActorType), atFilter) {
			continue
		}
		if filter.ViaAgent != nil && entry.ViaAgent != *filter.ViaAgent {
			continue
		}
		if filter.Source != "" && !store.MatchesAuditSource(filter.Source, entry.Actor, entry.ActorType, entry.ViaAgent, "") {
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
		if tnFilter != "" && strings.TrimSpace(entry.ToolName) != tnFilter {
			continue
		}
		if cFilter != "" && !strings.EqualFold(strings.TrimSpace(entry.Cluster), cFilter) {
			continue
		}
		if mFilter != "" && !strings.EqualFold(entry.Method, mFilter) {
			continue
		}
		if kFilter != "" && !strings.EqualFold(entry.Kind, kFilter) {
			continue
		}
		if kw != "" {
			matched := strings.Contains(strings.ToLower(entry.Path), kw) ||
				strings.Contains(strings.ToLower(entry.Action), kw) ||
				strings.Contains(strings.ToLower(entry.Name), kw) ||
				strings.Contains(strings.ToLower(entry.Namespace), kw) ||
				strings.Contains(strings.ToLower(entry.ClientIP), kw) ||
				strings.Contains(strings.ToLower(entry.Kind), kw) ||
				strings.Contains(strings.ToLower(entry.Actor), kw) ||
				strings.Contains(strings.ToLower(entry.Cluster), kw) ||
				strings.Contains(strings.ToLower(entry.SessionID), kw) ||
				strings.Contains(strings.ToLower(entry.TurnID), kw) ||
				strings.Contains(strings.ToLower(entry.ToolName), kw)
			if !matched {
				continue
			}
		}
		filtered = append(filtered, entry)
	}

	start := (page - 1) * pageSize
	if start >= len(filtered) {
		return len(filtered), []PlatformAuditEntry{}
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	return len(filtered), filtered[start:end]
}

var auditExcludedPaths = map[string]bool{
	"/api/agent/internal/audit":                          true,
	"/api/agent/internal/sessions/:sdkSessionID/entries": true,
	"/api/agent/internal/artifacts":                      true,
	"/api/agent/internal/artifacts/recall":               true,
	"/api/agent/internal/subagent-tasks":                 true,
	"/api/agent/internal/evidence-reviews":               true,
	"/api/agent/internal/turns/step-commit":              true,
	"/api/agent/internal/turns/takeover":                 true,
	"/api/agent/internal/actions":                        true,
	"/api/agent/internal/actions/prepare":                true,
	"/api/agent/internal/actions/:actionId/transition":   true,
	"/api/agent/internal/checkpoints":                    true,
	"/api/agent/internal/external-mcp/catalog":           true,
	"/api/agent/internal/external-mcp/invoke":            true, // handler 内验签后直写带用户归因的平台审计
	"/api/agent/internal/web-access/fetch":               true, // handler 内验签后直写带用户归因的平台审计
	"/api/agent/internal/llm-router/:turnToken/*path":    true,
	"/api/agent/mcp":                                     true,
	"/api/agent/schedules/preview-cron":                  true,
	"/api/v1/traces":                                     true,
	"/api/v1/profiles":                                   true,
	"/api/k8s/dump/callback":                             true,
	"/api/k8s/node/retire/preview":                       true,
	"/api/k8s/logs/nlq":                                  true,
	"/api/k8s/logs/summarize":                            true,
}

// AuditExcludedPaths 返回平台审计中间件排除路径的排序只读拷贝（供路由契约单测断言覆盖度）。
func AuditExcludedPaths() []string {
	out := make([]string, 0, len(auditExcludedPaths))
	for p, ok := range auditExcludedPaths {
		if ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func isParameterizedExcludedInternalPath(p string) bool {
	if strings.HasPrefix(p, "/api/agent/internal/llm-router/") {
		return true
	}
	if strings.HasPrefix(p, "/api/agent/internal/sessions/") && strings.HasSuffix(p, "/entries") {
		return true
	}
	if strings.HasPrefix(p, "/api/agent/internal/actions/") && strings.HasSuffix(p, "/transition") {
		return true
	}
	return false
}

var auditTargetNameKeys = []string{
	"name",
	"pod_name",
	"deployment_name",
	"deploymentName",
	"statefulset_name",
	"daemonset_name",
	"service_name",
	"ingress_name",
	"secret_name",
	"cert_name",
	"configmap_name",
	"job_name",
	"cronjob_name",
	"node_name",
	"pvc_name",
	"pv_name",
	"release_name",
	"instance_name",
	"backup_name",
	"host_id",
	"ip",
}

// ClassifyAuditRequest 判定请求是否需要记入平台操作审计，并提取可读动作、资源类型、命名空间与名称
func ClassifyAuditRequest(method, path string, query url.Values, bodyBytes []byte) (action, kind, namespace, name string, shouldAudit bool) {
	return ClassifyAuditRequestWithRoute(method, "", path, query, bodyBytes)
}

// ClassifyAuditRequestWithRoute 结合 Gin 路由模板（c.FullPath()）与原始请求路径分类审计事件，
// 避免参数化路由（:id）落入通用回退。
func ClassifyAuditRequestWithRoute(method, fullPath, rawPath string, query url.Values, bodyBytes []byte) (action, kind, namespace, name string, shouldAudit bool) {
	m := strings.ToUpper(strings.TrimSpace(method))
	p := strings.TrimSpace(rawPath)
	fp := strings.TrimSpace(fullPath)
	routeKey := firstNonEmpty(fp, p)

	if !strings.HasPrefix(p, "/api/") && p != "/ws" && p != "/ws/ssh" {
		return "", "", "", "", false
	}
	if auditExcludedPaths[p] || (fp != "" && auditExcludedPaths[fp]) || isParameterizedExcludedInternalPath(p) {
		return "", "", "", "", false
	}

	// GET 请求仅审计敏感端点：Pod/SSH 终端、Secret 明文、OOM Dump 下载、宿主机 SFTP 读取/下载与 AI 工作区文件读取/直出
	if m == http.MethodGet {
		switch routeKey {
		case "/ws":
			return "Pod 终端连接", "Pod", query.Get("namespace"), firstNonEmptyQuery(query, "pod_name", "name"), true
		case "/ws/ssh":
			return "主机 SSH 终端连接", "Host", "", firstNonEmptyQuery(query, "host_id", "name", "ip"), true
		case "/api/k8s/secret/value":
			return "查看 Secret 明文", "Secret", query.Get("namespace"), firstNonEmptyQuery(query, "secret_name", "name"), true
		case "/api/k8s/dump/download", "/api/k8s/dump/url":
			return "下载 OOM Dump 文件", "OOMDump", query.Get("namespace"), firstNonEmptyQuery(query, "pod_name", "name", "key", "file"), true
		case "/api/k8s/logs/export":
			return "导出统一日志", "LogExport", "", firstNonEmptyQuery(query, "filename", "format", "cluster"), true
		case "/api/agent/sessions/:id/log-exports/:refId/download":
			target := strings.TrimPrefix(p, "/api/agent/sessions/")
			return "下载 AI 导出日志", "LogExport", "", target, true
		case "/api/agent/files/read", "/api/agent/files/download", "/api/agent/files/raw":
			return "读取/下载 AI 会话工作区文件", "AgentWorkspace", "", firstNonEmptyQuery(query, "path", "session"), true
		case "/api/agent/schedules/runs/:runId/report":
			runID := strings.TrimSuffix(strings.TrimPrefix(p, "/api/agent/schedules/runs/"), "/report")
			return "查看/下载定时巡检 HTML 报告", "AgentScheduleRun", "", runID, true
		case "/api/k8s/hosts/:id/sftp/read", "/api/k8s/hosts/:id/sftp/download":
			hostID := strings.SplitN(strings.TrimPrefix(p, "/api/k8s/hosts/"), "/", 2)[0]
			filePath := strings.TrimSpace(query.Get("path"))
			target := firstNonEmpty(filePath, hostID)
			if hostID != "" && filePath != "" {
				target = hostID + ":" + filePath
			}
			actionName := "读取主机 SFTP 文件"
			if routeKey == "/api/k8s/hosts/:id/sftp/download" {
				actionName = "下载主机 SFTP 文件"
			}
			return actionName, "Host", "", target, true
		default:
			if strings.HasPrefix(p, "/api/k8s/hosts/") &&
				(strings.HasSuffix(p, "/sftp/read") || strings.HasSuffix(p, "/sftp/download")) {
				hostID := strings.SplitN(strings.TrimPrefix(p, "/api/k8s/hosts/"), "/", 2)[0]
				filePath := strings.TrimSpace(query.Get("path"))
				target := firstNonEmpty(filePath, hostID)
				if hostID != "" && filePath != "" {
					target = hostID + ":" + filePath
				}
				actionName := "读取主机 SFTP 文件"
				if strings.HasSuffix(p, "/sftp/download") {
					actionName = "下载主机 SFTP 文件"
				}
				return actionName, "Host", "", target, true
			}
			if strings.HasPrefix(p, "/api/agent/sessions/") && strings.Contains(p, "/log-exports/") && strings.HasSuffix(p, "/download") {
				return "下载 AI 导出日志", "LogExport", "", strings.TrimPrefix(p, "/api/agent/sessions/"), true
			}
			if strings.HasPrefix(p, "/api/agent/schedules/runs/") && strings.HasSuffix(p, "/report") {
				runID := strings.TrimSuffix(strings.TrimPrefix(p, "/api/agent/schedules/runs/"), "/report")
				if runID != "" && !strings.Contains(runID, "/") {
					return "查看/下载定时巡检 HTML 报告", "AgentScheduleRun", "", runID, true
				}
			}
			return "", "", "", "", false
		}
	}

	if m != http.MethodPost && m != http.MethodPut && m != http.MethodDelete {
		return "", "", "", "", false
	}

	// 解析 query 与 JSON body 提取 namespace / name / kind
	namespace = strings.TrimSpace(query.Get("namespace"))
	name = firstNonEmptyQuery(query, auditTargetNameKeys...)
	bodyKind := strings.TrimSpace(query.Get("kind"))

	if len(bodyBytes) > 0 {
		var payload map[string]interface{}
		if err := json.Unmarshal(bodyBytes, &payload); err == nil {
			if namespace == "" {
				if v, ok := payload["namespace"].(string); ok {
					namespace = strings.TrimSpace(v)
				}
			}
			if name == "" {
				for _, k := range auditTargetNameKeys {
					if v, ok := payload[k].(string); ok && strings.TrimSpace(v) != "" {
						name = strings.TrimSpace(v)
						break
					}
				}
			}
			if bodyKind == "" {
				if v, ok := payload["kind"].(string); ok {
					bodyKind = strings.TrimSpace(v)
				}
			}
			// 自定义资源创建/更新与通用 Apply YAML 请求体带 yaml 时，从首份 YAML 文档兜底提取 kind / metadata.name / metadata.namespace
			if strings.HasPrefix(p, "/api/k8s/crds/item/") || p == "/api/k8s/apply" {
				if yStr, ok := payload["yaml"].(string); ok && strings.TrimSpace(yStr) != "" {
					yk, yns, yname := extractFirstYAMLDocMeta(yStr)
					if bodyKind == "" {
						bodyKind = yk
					}
					if name == "" {
						name = yname
					}
					if namespace == "" {
						namespace = yns
					}
				}
				if bodyKind == "" {
					if crdStr, ok := payload["crd"].(string); ok && strings.TrimSpace(crdStr) != "" {
						bodyKind = strings.TrimSpace(crdStr)
					}
				}
			}
		} else {
			// 超大 YAML 请求体被快照截断导致 JSON 不完整时，从前缀提取关键审计标识
			fbCRD, fbKind, fbNS, fbName := extractFallbackFieldsFromJSONPrefix(bodyBytes)
			if bodyKind == "" {
				bodyKind = firstNonEmpty(fbKind, fbCRD)
			}
			if namespace == "" {
				namespace = fbNS
			}
			if name == "" {
				name = fbName
			}
		}
	}
	if bodyKind == "" && strings.HasPrefix(p, "/api/k8s/crds/item/") {
		bodyKind = strings.TrimSpace(query.Get("crd"))
	}

	if name == "" && strings.HasPrefix(p, "/api/alerts/reports/") &&
		(strings.HasSuffix(p, "/approve") || strings.HasSuffix(p, "/reject")) {
		trimmed := strings.TrimPrefix(p, "/api/alerts/reports/")
		parts := strings.Split(trimmed, "/")
		if len(parts) == 4 && parts[1] == "actions" && parts[0] != "" && parts[2] != "" {
			name = parts[0] + "/" + parts[2]
		}
	}
	if name == "" && fp != "" && (strings.Contains(fp, ":id") || strings.Contains(fp, ":runId") || strings.Contains(fp, ":instanceId")) {
		name = extractParamIDFromPath(fp, p)
	}

	action, kind = mapRouteActionAndKind(m, routeKey, p, bodyKind)
	return action, kind, namespace, name, true
}

func extractParamIDFromPath(routeTemplate, rawPath string) string {
	tplSegs := strings.Split(strings.Trim(routeTemplate, "/"), "/")
	rawSegs := strings.Split(strings.Trim(rawPath, "/"), "/")
	if len(tplSegs) != len(rawSegs) {
		return ""
	}
	for i, seg := range tplSegs {
		if seg == ":id" || seg == ":runId" || seg == ":instanceId" {
			return strings.TrimSpace(rawSegs[i])
		}
	}
	return ""
}

func firstNonEmptyQuery(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

func extractFirstYAMLDocMeta(yamlText string) (kind, namespace, name string) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(yamlText)))
	for {
		doc, err := reader.Read()
		if len(bytes.TrimSpace(doc)) > 0 {
			var yDoc map[string]interface{}
			if syaml.Unmarshal(doc, &yDoc) == nil && yDoc != nil {
				if k, ok := yDoc["kind"].(string); ok && strings.TrimSpace(k) != "" {
					kind = strings.TrimSpace(k)
				}
				if meta, ok := yDoc["metadata"].(map[string]interface{}); ok {
					if n, ok := meta["name"].(string); ok {
						name = strings.TrimSpace(n)
					}
					if ns, ok := meta["namespace"].(string); ok {
						namespace = strings.TrimSpace(ns)
					}
				}
				if kind != "" || name != "" || namespace != "" {
					return kind, namespace, name
				}
			}
		}
		if err == io.EOF || err != nil {
			break
		}
	}
	return "", "", ""
}

var (
	auditJSONCRDRe       = regexp.MustCompile(`"crd"\s*:\s*"([^"\\]+)"`)
	auditJSONKindRe      = regexp.MustCompile(`"kind"\s*:\s*"([^"\\]+)"`)
	auditJSONNamespaceRe = regexp.MustCompile(`"namespace"\s*:\s*"([^"\\]+)"`)
	auditJSONNameRe      = regexp.MustCompile(`"name"\s*:\s*"([^"\\]+)"`)
	auditYAMLKindRe      = regexp.MustCompile(`(?:^|\\n)kind:\s*([A-Za-z0-9._-]+)`)
)

func extractFallbackFieldsFromJSONPrefix(raw []byte) (crd, kind, ns, name string) {
	s := string(raw)
	if m := auditJSONCRDRe.FindStringSubmatch(s); len(m) == 2 {
		crd = strings.TrimSpace(m[1])
	}
	if m := auditJSONKindRe.FindStringSubmatch(s); len(m) == 2 {
		kind = strings.TrimSpace(m[1])
	}
	if kind == "" {
		if m := auditYAMLKindRe.FindStringSubmatch(s); len(m) == 2 {
			kind = strings.TrimSpace(m[1])
		}
	}
	if m := auditJSONNamespaceRe.FindStringSubmatch(s); len(m) == 2 {
		ns = strings.TrimSpace(m[1])
	}
	if m := auditJSONNameRe.FindStringSubmatch(s); len(m) == 2 {
		name = strings.TrimSpace(m[1])
	}
	return crd, kind, ns, name
}

var knownCRDPluralKinds = map[string]string{
	"vmrules":                         "VMRule",
	"vmalertmanagers":                 "VMAlertmanager",
	"vmalertmanagerconfigs":           "VMAlertmanagerConfig",
	"vmalerts":                        "VMAlert",
	"vmagents":                        "VMAgent",
	"vmauths":                         "VMAuth",
	"vmclusters":                      "VMCluster",
	"vmsingles":                       "VMSingle",
	"vmservicescrapes":                "VMServiceScrape",
	"vmpodscrapes":                    "VMPodScrape",
	"vmnodescrapes":                   "VMNodeScrape",
	"prometheusrules":                 "PrometheusRule",
	"podmonitors":                     "PodMonitor",
	"servicemonitors":                 "ServiceMonitor",
	"certificates":                    "Certificate",
	"certificaterequests":             "CertificateRequest",
	"clusterissuers":                  "ClusterIssuer",
	"issuers":                         "Issuer",
	"ciliumnetworkpolicies":           "CiliumNetworkPolicy",
	"ciliumclusterwidenetworkpolicies": "CiliumClusterwideNetworkPolicy",
	"ciliumendpoints":                 "CiliumEndpoint",
	"httproutes":                      "HTTPRoute",
	"gateways":                        "Gateway",
	"backups":                         "Backup",
	"schedules":                       "Schedule",
	"restores":                        "Restore",
	"backupstoragelocations":          "BackupStorageLocation",
	"applications":                    "Application",
	"appprojects":                     "AppProject",
	"applicationsets":                 "ApplicationSet",
	"externalsecrets":                 "ExternalSecret",
	"secretstores":                    "SecretStore",
	"clustersecretstores":             "ClusterSecretStore",
	"apisixroutes":                    "ApisixRoute",
	"apisixconsumers":                 "ApisixConsumer",
}

func resolveCRDAuditKind(bodyKind string) string {
	trimmed := strings.TrimSpace(bodyKind)
	if trimmed == "" {
		return "CustomResource"
	}
	if !strings.Contains(trimmed, ".") {
		return normalizeKindLabel(trimmed)
	}
	if cached := CRD.lookupCachedKind(trimmed); cached != "" {
		return cached
	}
	plural := strings.ToLower(strings.SplitN(trimmed, ".", 2)[0])
	if known, ok := knownCRDPluralKinds[plural]; ok {
		return known
	}
	singular := plural
	switch {
	case strings.HasSuffix(singular, "ies") && len(singular) > 3:
		singular = singular[:len(singular)-3] + "y"
	case strings.HasSuffix(singular, "ses") || strings.HasSuffix(singular, "xes") ||
		strings.HasSuffix(singular, "ches") || strings.HasSuffix(singular, "shes"):
		singular = singular[:len(singular)-2]
	case strings.HasSuffix(singular, "s") && len(singular) > 1:
		singular = singular[:len(singular)-1]
	}
	if singular == "" {
		return "CustomResource"
	}
	return strings.ToUpper(singular[:1]) + singular[1:]
}
