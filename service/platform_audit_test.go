package service

import (
	"net/url"
	"path/filepath"
	"testing"
)

func TestPlatformAudit_ClassifyRequest(t *testing.T) {
	// 普通只读 GET 不审计
	if _, _, _, _, ok := ClassifyAuditRequest("GET", "/api/k8s/pods", url.Values{"namespace": {"prod"}}, nil); ok {
		t.Fatal("GET /api/k8s/pods should not be audited")
	}

	// 敏感 GET：查看 Secret 明文 & Pod 终端连接 应审计
	act, kind, ns, name, ok := ClassifyAuditRequest("GET", "/api/k8s/secret/value", url.Values{"namespace": {"prod"}, "secret_name": {"db-pass"}}, nil)
	if !ok || act != "查看 Secret 明文" || kind != "Secret" || ns != "prod" || name != "db-pass" {
		t.Errorf("unexpected secret/value audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	act, kind, ns, name, ok = ClassifyAuditRequest("GET", "/ws", url.Values{"namespace": {"default"}, "pod_name": {"nginx-0"}}, nil)
	if !ok || act != "Pod 终端连接" || kind != "Pod" || ns != "default" || name != "nginx-0" {
		t.Errorf("unexpected /ws audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// 排除内部回调与预览接口
	for _, p := range []string{"/api/agent/internal/audit", "/api/agent/mcp", "/api/k8s/dump/callback", "/api/k8s/node/retire/preview"} {
		if _, _, _, _, ok := ClassifyAuditRequest("POST", p, nil, []byte(`{}`)); ok {
			t.Errorf("POST %s should be excluded from platform audit", p)
		}
	}

	// 写操作 JSON body 参数提取
	body := []byte(`{"kind":"statefulset","name":"redis","namespace":"middle","replicas":3}`)
	act, kind, ns, name, ok = ClassifyAuditRequest("POST", "/api/k8s/workload/scale", nil, body)
	if !ok || act != "扩缩容工作负载" || kind != "StatefulSet" || ns != "middle" || name != "redis" {
		t.Errorf("unexpected workload/scale audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// 自定义资源创建（从 YAML 兜底提取 kind / namespace / name）
	crdCreateBody := []byte(`{"crd":"vmrules.operator.victoriametrics.com","yaml":"apiVersion: operator.victoriametrics.com/v1beta1\nkind: VMRule\nmetadata:\n  name: app-rule\n  namespace: monitoring\n"}`)
	act, kind, ns, name, ok = ClassifyAuditRequest("POST", "/api/k8s/crds/item/create", nil, crdCreateBody)
	if !ok || act != "创建自定义资源" || kind != "VMRule" || ns != "monitoring" || name != "app-rule" {
		t.Errorf("unexpected crd create audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// 自定义资源删除与元数据更新（仅传 crd 全名时也必须与 create 一致归一化为 VMRule）
	act, kind, ns, name, ok = ClassifyAuditRequest("DELETE", "/api/k8s/crds/item/del", url.Values{"crd": {"vmrules.operator.victoriametrics.com"}, "namespace": {"monitoring"}, "name": {"app-rule"}}, nil)
	if !ok || act != "删除自定义资源" || kind != "VMRule" || ns != "monitoring" || name != "app-rule" {
		t.Errorf("unexpected crd delete audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}
	act, kind, ns, name, ok = ClassifyAuditRequest("POST", "/api/k8s/crds/item/metadata", nil, []byte(`{"crd":"vmrules.operator.victoriametrics.com","namespace":"monitoring","name":"app-rule"}`))
	if !ok || act != "更新自定义资源元数据" || kind != "VMRule" || ns != "monitoring" || name != "app-rule" {
		t.Errorf("unexpected crd metadata audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// 大体积 YAML 请求体截断兜底：JSON 解析失败时仍提取 CRD/Kind 与 Name/Namespace
	truncated := []byte(`{"crd":"vmrules.operator.victoriametrics.com","namespace":"prod","name":"big-rule","yaml":"apiVersion: v1\nkind: VMRule\ntruncated...`)
	act, kind, ns, name, ok = ClassifyAuditRequest("PUT", "/api/k8s/crds/item/update", nil, truncated)
	if !ok || act != "更新自定义资源" || kind != "VMRule" || ns != "prod" || name != "big-rule" {
		t.Errorf("unexpected truncated crd update audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// POST /api/k8s/apply 从 YAML 提取首文档 kind/namespace/name
	applyBody := []byte(`{"yaml":"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-cfg\n  namespace: default\n---\napiVersion: v1\nkind: Service\n"}`)
	act, kind, ns, name, ok = ClassifyAuditRequest("POST", "/api/k8s/apply", nil, applyBody)
	if !ok || act != "应用 YAML" || kind != "ConfigMap" || ns != "default" || name != "app-cfg" {
		t.Errorf("unexpected apply audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}

	// 补齐敏感 GET 审计：SFTP / Dump / Agent raw / Agent confirm
	act, kind, _, name, ok = ClassifyAuditRequest("GET", "/api/k8s/hosts/h-9/sftp/read", url.Values{"path": {"/etc/hosts"}}, nil)
	if !ok || act != "读取主机 SFTP 文件" || kind != "Host" || name != "h-9:/etc/hosts" {
		t.Errorf("unexpected sftp read audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, ns, name, ok = ClassifyAuditRequest("GET", "/api/k8s/dump/download", url.Values{"namespace": {"prod"}, "pod_name": {"oom-pod"}}, nil)
	if !ok || act != "下载 OOM Dump 文件" || kind != "OOMDump" || ns != "prod" || name != "oom-pod" {
		t.Errorf("unexpected dump download audit: ok=%v act=%q kind=%q ns=%q name=%q", ok, act, kind, ns, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequest("GET", "/api/agent/files/raw", url.Values{"session": {"s-1"}, "path": {"report.html"}}, nil)
	if !ok || act != "读取/下载 AI 会话工作区文件" || kind != "AgentWorkspace" || name != "report.html" {
		t.Errorf("unexpected agent raw audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, _, ok = ClassifyAuditRequest("POST", "/api/agent/chat/confirm", nil, []byte(`{"session_id":"s-1","confirm_id":"c-1"}`))
	if !ok || act != "确认/回答 AI 工具调用" || kind != "AgentChat" {
		t.Errorf("unexpected agent confirm audit: ok=%v act=%q kind=%q", ok, act, kind)
	}

	// 参数化路由模板 c.FullPath() 分类与 :id 抽取
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("PUT", "/api/alerts/silences/:id", "/api/alerts/silences/sil-42", nil, nil)
	if !ok || act != "更新告警静默规则" || kind != "AlertSilence" || name != "sil-42" {
		t.Errorf("unexpected silence update route audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("DELETE", "/api/notifiers/:id", "/api/notifiers/wecom-2", nil, nil)
	if !ok || act != "删除通知渠道地址" || kind != "Notifier" || name != "wecom-2" {
		t.Errorf("unexpected notifier delete route audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("GET", "/api/k8s/hosts/:id/sftp/download", "/api/k8s/hosts/h-99/sftp/download", url.Values{"path": {"/var/log/messages"}}, nil)
	if !ok || act != "下载主机 SFTP 文件" || kind != "Host" || name != "h-99:/var/log/messages" {
		t.Errorf("unexpected sftp download route audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}

	// AI 定时巡检写操作、preview-cron 排除与 HTML 报告敏感 GET 审计
	if _, _, _, _, ok := ClassifyAuditRequest("POST", "/api/agent/schedules/preview-cron", nil, []byte(`{"cron":"0 9 * * *"}`)); ok {
		t.Fatal("POST /api/agent/schedules/preview-cron should be excluded from platform audit")
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("POST", "/api/agent/schedules", "/api/agent/schedules", nil, []byte(`{"name":"daily-check"}`))
	if !ok || act != "创建 AI 定时巡检任务" || kind != "AgentSchedule" || name != "daily-check" {
		t.Errorf("unexpected schedule create audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("POST", "/api/agent/schedules/:id/toggle", "/api/agent/schedules/sched-1/toggle", nil, []byte(`{"enabled":true}`))
	if !ok || act != "启停 AI 定时巡检任务" || kind != "AgentSchedule" || name != "sched-1" {
		t.Errorf("unexpected schedule toggle audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("POST", "/api/agent/schedules/runs/:runId/push", "/api/agent/schedules/runs/sr-10/push", nil, nil)
	if !ok || act != "补推 AI 定时巡检报告至企微" || kind != "AgentScheduleRun" || name != "sr-10" {
		t.Errorf("unexpected schedule push audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
	act, kind, _, name, ok = ClassifyAuditRequestWithRoute("GET", "/api/agent/schedules/runs/:runId/report", "/api/agent/schedules/runs/sr-10/report", url.Values{"download": {"1"}}, nil)
	if !ok || act != "查看/下载定时巡检 HTML 报告" || kind != "AgentScheduleRun" || name != "sr-10" {
		t.Errorf("unexpected schedule report GET audit: ok=%v act=%q kind=%q name=%q", ok, act, kind, name)
	}
}

func TestPlatformAudit_AppendAndList(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "platform_audit.jsonl")
	log := NewPlatformAuditLog(tmpFile)

	log.Append(PlatformAuditEntry{
		Actor:      "admin",
		ClientIP:   "10.0.0.1",
		Method:     "POST",
		Path:       "/api/k8s/pod/del",
		Action:     "删除 Pod",
		Kind:       "Pod",
		Namespace:  "prod",
		Name:       "order-0",
		Status:     200,
		DurationMs: 18,
	})
	log.Append(PlatformAuditEntry{
		Actor:      "admin",
		ClientIP:   "10.0.0.2",
		Method:     "PUT",
		Path:       "/api/k8s/secret/update",
		Action:     "更新 Secret",
		Kind:       "Secret",
		Namespace:  "prod",
		Name:       "jwt-secret",
		Status:     200,
		DurationMs: 25,
	})

	total, items := log.List("", "", "", 1, 10)
	if total != 2 || len(items) != 2 {
		t.Fatalf("expected 2 entries, got total=%d len=%d", total, len(items))
	}
	// 最新写入在前
	if items[0].Name != "jwt-secret" || items[1].Name != "order-0" {
		t.Errorf("unexpected order: %+v", items)
	}

	// 按 method 过滤
	total, items = log.List("", "PUT", "", 1, 10)
	if total != 1 || items[0].Kind != "Secret" {
		t.Errorf("method filter PUT failed: %+v", items)
	}

	// 按 keyword 过滤
	total, items = log.List("order-0", "", "", 1, 10)
	if total != 1 || items[0].Name != "order-0" {
		t.Errorf("keyword filter order-0 failed: %+v", items)
	}
}
