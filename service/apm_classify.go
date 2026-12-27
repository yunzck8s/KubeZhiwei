package service

import (
	"fmt"
	"math"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"
)

// canonicalTechSpec 描述统一规范的技术栈标识与默认分层
type canonicalTechSpec struct {
	Icon string
	Tech string
	Tier string
}

var canonicalAppTypeTable = map[string]canonicalTechSpec{
	"golang":                  {Icon: "go", Tech: "Go", Tier: "application"},
	"go":                      {Icon: "go", Tech: "Go", Tier: "application"},
	"java":                    {Icon: "java", Tech: "Java", Tier: "application"},
	"jvm":                     {Icon: "java", Tech: "Java", Tier: "application"},
	"nodejs":                  {Icon: "nodejs", Tech: "Node.js", Tier: "application"},
	"node.js":                 {Icon: "nodejs", Tech: "Node.js", Tier: "application"},
	"node":                    {Icon: "nodejs", Tech: "Node.js", Tier: "application"},
	"python":                  {Icon: "python", Tech: "Python", Tier: "application"},
	"rust":                    {Icon: "rust", Tech: "Rust", Tier: "application"},
	"dotnet":                  {Icon: "dotnet", Tech: ".NET", Tier: "application"},
	".net":                    {Icon: "dotnet", Tech: ".NET", Tier: "application"},
	"csharp":                  {Icon: "dotnet", Tech: ".NET", Tier: "application"},
	"php":                     {Icon: "php", Tech: "PHP", Tier: "application"},
	"ruby":                    {Icon: "ruby", Tech: "Ruby", Tier: "application"},
	"nginx":                   {Icon: "nginx", Tech: "Nginx", Tier: "ingress"},
	"openresty":               {Icon: "nginx", Tech: "Nginx", Tier: "ingress"},
	"haproxy":                 {Icon: "haproxy", Tech: "HAProxy", Tier: "ingress"},
	"envoy":                   {Icon: "envoy", Tech: "Envoy", Tier: "ingress"},
	"traefik":                 {Icon: "traefik", Tech: "Traefik", Tier: "ingress"},
	"mysql":                   {Icon: "mysql", Tech: "MySQL", Tier: "datastore"},
	"mysqld":                  {Icon: "mysql", Tech: "MySQL", Tier: "datastore"},
	"mariadb":                 {Icon: "mysql", Tech: "MySQL", Tier: "datastore"},
	"percona":                 {Icon: "mysql", Tech: "MySQL", Tier: "datastore"},
	"postgres":                {Icon: "postgres", Tech: "PostgreSQL", Tier: "datastore"},
	"postgresql":              {Icon: "postgres", Tech: "PostgreSQL", Tier: "datastore"},
	"pgbouncer":               {Icon: "postgres", Tech: "PostgreSQL", Tier: "datastore"},
	"postgis":                 {Icon: "postgres", Tech: "PostgreSQL", Tier: "datastore"},
	"redis":                   {Icon: "redis", Tech: "Redis", Tier: "datastore"},
	"keydb":                   {Icon: "redis", Tech: "Redis", Tier: "datastore"},
	"valkey":                  {Icon: "valkey", Tech: "Valkey", Tier: "datastore"},
	"mongodb":                 {Icon: "mongodb", Tech: "MongoDB", Tier: "datastore"},
	"mongo":                   {Icon: "mongodb", Tech: "MongoDB", Tier: "datastore"},
	"mongod":                  {Icon: "mongodb", Tech: "MongoDB", Tier: "datastore"},
	"clickhouse":              {Icon: "clickhouse", Tech: "ClickHouse", Tier: "datastore"},
	"influxdb":                {Icon: "influxdb", Tech: "InfluxDB", Tier: "datastore"},
	"elasticsearch":           {Icon: "elasticsearch", Tech: "Elasticsearch", Tier: "datastore"},
	"opensearch":              {Icon: "elasticsearch", Tech: "Elasticsearch", Tier: "datastore"},
	"memcached":               {Icon: "memcached", Tech: "Memcached", Tier: "datastore"},
	"minio":                   {Icon: "minio", Tech: "MinIO", Tier: "datastore"},
	"rustfs":                  {Icon: "minio", Tech: "RustFS", Tier: "datastore"},
	"etcd":                    {Icon: "etcd", Tech: "etcd", Tier: "datastore"},
	"kafka":                   {Icon: "kafka", Tech: "Kafka", Tier: "messaging"},
	"rabbitmq":                {Icon: "rabbitmq", Tech: "RabbitMQ", Tier: "messaging"},
	"nats":                    {Icon: "nats", Tech: "NATS", Tier: "messaging"},
	"nacos":                   {Icon: "nacos", Tech: "Nacos", Tier: "application"},
	"prometheus":              {Icon: "prometheus", Tech: "Prometheus", Tier: "infra"},
	"alertmanager":            {Icon: "prometheus", Tech: "Alertmanager", Tier: "infra"},
	"grafana":                 {Icon: "grafana", Tech: "Grafana", Tier: "infra"},
	"victoria-metrics":        {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"victoriametrics":         {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmagent":                 {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmselect":                {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vminsert":                {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmstorage":               {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmalert":                 {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmsingle":                {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"vmauth":                  {Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"},
	"victoria-logs":           {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"victorialogs":            {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"vlogs":                   {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"vlselect":                {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"vlinsert":                {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"vlstorage":               {Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"},
	"coroot":                  {Icon: "coroot", Tech: "Coroot", Tier: "infra"},
	"coroot-node-agent":       {Icon: "coroot", Tech: "Coroot", Tier: "infra"},
	"kube-apiserver":          {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"kube-controller-manager": {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"kube-scheduler":          {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"kube-proxy":              {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"kubelet":                 {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"coredns":                 {Icon: "kubernetes", Tech: "CoreDNS", Tier: "infra"},
	"kubernetes":              {Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"},
	"docker":                  {Icon: "docker", Tech: "Docker", Tier: "infra"},
	"dockerd":                 {Icon: "docker", Tech: "Docker", Tier: "infra"},
	"containerd":              {Icon: "docker", Tech: "containerd", Tier: "infra"},
	"systemd":                 {Icon: "systemd", Tech: "systemd", Tier: "infra"},
	"external":                {Icon: "external", Tech: "External", Tier: "external"},
}

// 内核/登录会话级底层 systemd 噪音单元：直接过滤不进拓扑
var noisySystemdPrefixes = []string{
	"systemd-", "session-", "user@", "getty@", "serial-getty@", "autovt@",
	"dbus", "sshd", "udev", "lvm2-", "dm-event", "kmod-", "plymouth-",
}

// 宿主机运维与守护进程前缀：保留可观测但独立归类至 category="host-system"，避免混入核心业务
var hostSystemDaemonPrefixes = []string{
	"cron", "crond", "watchdog", "middle-agent-watchdog", "zabbix-agent",
	"keepalived", "firewalld", "iscsid", "kdump", "postfix",
	"rsyslog", "syslog", "polkit", "tuned", "networkmanager",
	"irqbalance", "auditd", "chronyd", "ntpd", "multipathd",
	"snapd", "packagekit", "unattended-upgrades", "accounts-daemon",
	"gssproxy", "rpcbind", "smartd", "mcelog", "libstoragemgmt",
	"rpc-statd", "rpc.statd", "nfs-idmapd", "nfs-mountd", "nfsdcld",
	"docker", "dockerd", "containerd", "crio",
}

func isIgnoredSystemdService(unit string) bool {
	low := strings.ToLower(strings.TrimSpace(unit))
	if low == "" || low == "init" || low == "system" || low == "user" {
		return true
	}
	for _, p := range noisySystemdPrefixes {
		if low == p || strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isHostSystemDaemon(lowName string) bool {
	for _, p := range hostSystemDaemonPrefixes {
		if lowName == p || strings.HasPrefix(lowName, p) {
			return true
		}
	}
	return false
}

func isMonitoringWorkload(lowNS, lowName, haystack string) bool {
	switch lowNS {
	case "monitoring", "coroot", "observability", "cattle-monitoring-system",
		"logging", "opentelemetry-operator-system", "opentelemetry", "vmks", "prometheus",
		"victoria-metrics", "victoria-logs":
		return true
	}
	if strings.Contains(haystack, "_exporter") || strings.Contains(haystack, "-exporter") {
		return true
	}
	for _, p := range []string{
		"coroot-", "vmagent", "vmselect", "vminsert", "vmstorage", "vmalert", "vmsingle", "vmauth",
		"victoria-logs", "vlogs", "vlc-", "vector", "otel-collector", "opentelemetry", "jaeger",
		"node-problem-detector",
	} {
		if lowName == p || strings.HasPrefix(lowName, p) {
			return true
		}
	}
	for _, kw := range []string{
		"prometheus", "victoria", "alertmanager", "grafana", "coroot",
		"otel-collector", "kube-state-metrics", "fluent", "promtail",
	} {
		if strings.Contains(lowName, kw) {
			return true
		}
	}
	return false
}

func isControlPlaneNamespace(lowNS string) bool {
	switch lowNS {
	case "kube-system", "kube-public", "kube-node-lease", "calico-system",
		"tigera-operator", "cilium", "metallb-system", "cert-manager",
		"openebs", "velero", "kubea-system", "ingress-nginx",
		"longhorn-system", "rook-ceph", "argocd", "harbor",
		"istio-system", "local-path-storage":
		return true
	}
	return false
}

func isControlPlaneDaemonOrInfra(lowNS, kind, lowName string) bool {
	if isControlPlaneNamespace(lowNS) {
		return true
	}
	if strings.HasPrefix(lowName, "cert-manager") ||
		strings.HasPrefix(lowName, "openebs") ||
		strings.HasPrefix(lowName, "nfs-client-provisioner") ||
		strings.HasPrefix(lowName, "metrics-server") {
		return true
	}
	if lowName == "atd" {
		return true
	}
	if kind == "HostService" {
		switch lowName {
		case "kubelet", "etcd":
			return true
		}
	}
	return false
}

func splitTechTokens(raw string) []string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return nil
	}
	return strings.FieldsFunc(low, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}

func imageRepoPathWithoutRegistry(img string) string {
	s := strings.ToLower(strings.TrimSpace(img))
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '@'); idx >= 0 {
		s = s[:idx]
	}
	if slash := strings.IndexByte(s, '/'); slash > 0 {
		host := s[:slash]
		if strings.ContainsAny(host, ".:") || host == "localhost" {
			s = s[slash+1:]
		}
	}
	if colon := strings.LastIndexByte(s, ':'); colon >= 0 {
		s = s[:colon]
	}
	return s
}

func imageRepoBasename(img string) string {
	s := imageRepoPathWithoutRegistry(img)
	if s == "" {
		return ""
	}
	return path.Base(s)
}

func hasAnyToken(tokenSet map[string]bool, candidates ...string) bool {
	for _, c := range candidates {
		if tokenSet[c] {
			return true
		}
	}
	return false
}

// resolveCanonicalAppType 解析 container_application_type 等显式技术栈标识
func resolveCanonicalAppType(appType string) (canonicalTechSpec, bool) {
	low := strings.ToLower(strings.TrimSpace(appType))
	if low == "" {
		return canonicalTechSpec{}, false
	}
	if spec, ok := canonicalAppTypeTable[low]; ok {
		return spec, true
	}
	spec := resolveCanonicalTechFromInputs("", low, nil)
	if spec.Icon != "" && spec.Icon != "service" {
		return spec, true
	}
	return canonicalTechSpec{}, false
}

// resolveCanonicalTechFromInputs 基于词边界 Token 与镜像基名精准识别技术栈与运行时图标，严禁裸子串误命中
func resolveCanonicalTechFromInputs(kind, name string, images []string) canonicalTechSpec {
	tokenSet := make(map[string]bool)
	nameTokens := make(map[string]bool)
	addTokens := func(dst map[string]bool, raw string) {
		for _, tk := range splitTechTokens(raw) {
			dst[tk] = true
			tokenSet[tk] = true
		}
	}
	addTokens(nameTokens, name)
	basenames := make(map[string]bool, len(images))
	for _, img := range images {
		addTokens(tokenSet, imageRepoPathWithoutRegistry(img))
		if bn := imageRepoBasename(img); bn != "" {
			basenames[bn] = true
		}
	}

	// 1. 监控/采集器优先于数据库关键字，避免 redis_exporter 等误归类为 datastore；VictoriaLogs 优先于 VictoriaMetrics（镜像常挂在 victoriametrics/ 下）
	switch {
	case hasAnyToken(tokenSet, "coroot") || basenames["coroot-node-agent"]:
		return canonicalTechSpec{Icon: "coroot", Tech: "Coroot", Tier: "infra"}
	case hasAnyToken(tokenSet, "victorialogs", "vlogs", "vlselect", "vlinsert", "vlstorage", "vlc") ||
		(tokenSet["victoria"] && tokenSet["logs"]):
		return canonicalTechSpec{Icon: "victorialogs", Tech: "VictoriaLogs", Tier: "infra"}
	case hasAnyToken(tokenSet, "victoriametrics", "vmagent", "vmselect", "vminsert", "vmstorage", "vmalert", "vmsingle", "vmauth") ||
		(tokenSet["victoria"] && tokenSet["metrics"]):
		return canonicalTechSpec{Icon: "victoriametrics", Tech: "VictoriaMetrics", Tier: "infra"}
	case hasAnyToken(tokenSet, "grafana"):
		return canonicalTechSpec{Icon: "grafana", Tech: "Grafana", Tier: "infra"}
	case hasAnyToken(tokenSet, "prometheus", "alertmanager", "exporter"):
		if hasAnyToken(tokenSet, "alertmanager") {
			return canonicalTechSpec{Icon: "prometheus", Tech: "Alertmanager", Tier: "infra"}
		}
		if hasAnyToken(tokenSet, "exporter") && !hasAnyToken(tokenSet, "prometheus") {
			return canonicalTechSpec{Icon: "prometheus", Tech: "Exporter", Tier: "infra"}
		}
		return canonicalTechSpec{Icon: "prometheus", Tech: "Prometheus", Tier: "infra"}
	}

	// 2. 数据存储与缓存中间件
	switch {
	case hasAnyToken(tokenSet, "mysql", "mysqld", "mariadb", "percona"):
		return canonicalTechSpec{Icon: "mysql", Tech: "MySQL", Tier: "datastore"}
	case hasAnyToken(tokenSet, "postgres", "postgresql", "postgis", "pgbouncer", "pg"):
		return canonicalTechSpec{Icon: "postgres", Tech: "PostgreSQL", Tier: "datastore"}
	case hasAnyToken(tokenSet, "valkey"):
		return canonicalTechSpec{Icon: "valkey", Tech: "Valkey", Tier: "datastore"}
	case hasAnyToken(tokenSet, "redis", "keydb"):
		return canonicalTechSpec{Icon: "redis", Tech: "Redis", Tier: "datastore"}
	case hasAnyToken(tokenSet, "mongodb", "mongo", "mongod"):
		return canonicalTechSpec{Icon: "mongodb", Tech: "MongoDB", Tier: "datastore"}
	case hasAnyToken(tokenSet, "clickhouse"):
		return canonicalTechSpec{Icon: "clickhouse", Tech: "ClickHouse", Tier: "datastore"}
	case hasAnyToken(tokenSet, "influxdb"):
		return canonicalTechSpec{Icon: "influxdb", Tech: "InfluxDB", Tier: "datastore"}
	case hasAnyToken(tokenSet, "rustfs"):
		return canonicalTechSpec{Icon: "minio", Tech: "RustFS", Tier: "datastore"}
	case hasAnyToken(tokenSet, "minio"):
		return canonicalTechSpec{Icon: "minio", Tech: "MinIO", Tier: "datastore"}
	case hasAnyToken(tokenSet, "memcached"):
		return canonicalTechSpec{Icon: "memcached", Tech: "Memcached", Tier: "datastore"}
	case hasAnyToken(tokenSet, "elasticsearch", "opensearch", "elastic"):
		return canonicalTechSpec{Icon: "elasticsearch", Tech: "Elasticsearch", Tier: "datastore"}
	case hasAnyToken(tokenSet, "etcd"):
		return canonicalTechSpec{Icon: "etcd", Tech: "etcd", Tier: "datastore"}
	}

	// 3. 消息队列与配置中心
	switch {
	case hasAnyToken(tokenSet, "kafka"):
		return canonicalTechSpec{Icon: "kafka", Tech: "Kafka", Tier: "messaging"}
	case hasAnyToken(tokenSet, "rabbitmq"):
		return canonicalTechSpec{Icon: "rabbitmq", Tech: "RabbitMQ", Tier: "messaging"}
	case hasAnyToken(tokenSet, "nats"):
		return canonicalTechSpec{Icon: "nats", Tech: "NATS", Tier: "messaging"}
	case hasAnyToken(tokenSet, "rocketmq", "pulsar", "zookeeper"):
		return canonicalTechSpec{Icon: "kafka", Tech: "MQ", Tier: "messaging"}
	case hasAnyToken(tokenSet, "nacos"):
		return canonicalTechSpec{Icon: "nacos", Tech: "Nacos", Tier: "application"}
	}

	// 4. 接入网关与代理
	switch {
	case hasAnyToken(tokenSet, "traefik"):
		return canonicalTechSpec{Icon: "traefik", Tech: "Traefik", Tier: "ingress"}
	case hasAnyToken(tokenSet, "haproxy"):
		return canonicalTechSpec{Icon: "haproxy", Tech: "HAProxy", Tier: "ingress"}
	case hasAnyToken(tokenSet, "envoy"):
		return canonicalTechSpec{Icon: "envoy", Tech: "Envoy", Tier: "ingress"}
	case hasAnyToken(tokenSet, "nginx", "openresty", "ingress", "apisix", "higress", "kong"):
		if hasAnyToken(tokenSet, "nginx", "openresty", "ingress") {
			return canonicalTechSpec{Icon: "nginx", Tech: "Nginx", Tier: "ingress"}
		}
		return canonicalTechSpec{Icon: "nginx", Tech: "Gateway", Tier: "ingress"}
	}

	// 5. 语言运行时（词边界隔离，绝不误匹配 mongodb->go / argocd->go / node-exporter->nodejs / rustfs->rust）
	switch {
	case hasAnyToken(tokenSet, "java", "jvm", "openjdk", "temurin", "corretto", "tomcat", "jetty", "spring"):
		return canonicalTechSpec{Icon: "java", Tech: "Java", Tier: "application"}
	case hasAnyToken(tokenSet, "golang", "go"):
		return canonicalTechSpec{Icon: "go", Tech: "Go", Tier: "application"}
	case hasAnyToken(tokenSet, "python", "uvicorn", "gunicorn", "django", "flask", "fastapi", "celery"):
		return canonicalTechSpec{Icon: "python", Tech: "Python", Tier: "application"}
	case hasAnyToken(tokenSet, "nodejs") || basenames["node"]:
		return canonicalTechSpec{Icon: "nodejs", Tech: "Node.js", Tier: "application"}
	case hasAnyToken(tokenSet, "rust", "rustc"):
		return canonicalTechSpec{Icon: "rust", Tech: "Rust", Tier: "application"}
	case hasAnyToken(tokenSet, "dotnet", "aspnet", "csharp"):
		return canonicalTechSpec{Icon: "dotnet", Tech: ".NET", Tier: "application"}
	case hasAnyToken(tokenSet, "php", "laravel"):
		return canonicalTechSpec{Icon: "php", Tech: "PHP", Tier: "application"}
	case hasAnyToken(tokenSet, "ruby", "rails", "puma", "sidekiq"):
		return canonicalTechSpec{Icon: "ruby", Tech: "Ruby", Tier: "application"}
	}

	// 6. 控制面 / 容器运行时组件
	switch {
	case hasAnyToken(tokenSet, "coredns", "kubelet", "cilium", "calico", "argocd", "kubernetes", "k8s") ||
		(tokenSet["kube"] && hasAnyToken(tokenSet, "apiserver", "controller", "scheduler", "proxy", "state")):
		return canonicalTechSpec{Icon: "kubernetes", Tech: "Kubernetes", Tier: "infra"}
	case hasAnyToken(nameTokens, "docker", "dockerd", "containerd", "crio") ||
		basenames["docker"] || basenames["dockerd"] || basenames["containerd"]:
		return canonicalTechSpec{Icon: "docker", Tech: "Docker", Tier: "infra"}
	}

	switch kind {
	case "HostService":
		return canonicalTechSpec{Icon: "systemd", Tech: "systemd", Tier: "application"}
	case "DockerContainer":
		return canonicalTechSpec{Icon: "docker", Tech: "Docker", Tier: "application"}
	default:
		return canonicalTechSpec{Icon: "service", Tech: "", Tier: "application"}
	}
}

func isGenericApmIcon(icon string) bool {
	switch strings.ToLower(strings.TrimSpace(icon)) {
	case "", "service", "systemd", "docker", "kubernetes":
		return true
	default:
		return false
	}
}

func resolveAppSourceKind(kind string, external bool) string {
	if external || kind == "ExternalService" {
		return "external"
	}
	switch kind {
	case "HostService":
		return "host"
	case "DockerContainer":
		return "docker"
	default:
		return "k8s"
	}
}

func classifyAppCategoryAndTier(ns, kind, name string, images []string, external bool) (category, tier, icon, tech string) {
	if external || kind == "ExternalService" {
		return "external", "external", "external", "External"
	}
	lowNS := strings.ToLower(strings.TrimSpace(ns))
	lowName := strings.ToLower(strings.TrimSpace(name))
	joinedImg := strings.ToLower(strings.Join(images, " "))
	haystack := lowName + " " + joinedImg
	spec := resolveCanonicalTechFromInputs(kind, name, images)

	// 1. 监控采集器 / Exporter 与控制面设施保留自身真实技术栈图标，不抹成 "service"
	if isMonitoringWorkload(lowNS, lowName, haystack) {
		return "monitoring", "infra", spec.Icon, spec.Tech
	}
	if isControlPlaneDaemonOrInfra(lowNS, kind, lowName) {
		tierVal := "infra"
		if lowNS == "ingress-nginx" || ((lowNS == "kube-system" || lowNS == "istio-system") && (strings.Contains(haystack, "ingress") || strings.Contains(haystack, "traefik"))) {
			tierVal = "ingress"
		}
		if spec.Icon == "service" {
			spec.Icon = "kubernetes"
			if spec.Tech == "" {
				spec.Tech = "Kubernetes"
			}
		}
		return "control-plane", tierVal, spec.Icon, spec.Tech
	}

	// 2. 宿主机非中间件服务（守护进程/运维工具）归类为 host-system，避免混入核心业务
	if kind == "HostService" {
		if spec.Tier == "datastore" || spec.Tier == "messaging" || spec.Tier == "ingress" {
			return "application", spec.Tier, spec.Icon, spec.Tech
		}
		if spec.Icon == "service" || spec.Icon == "" {
			spec.Icon = "systemd"
			spec.Tech = "systemd"
		}
		return "host-system", "infra", spec.Icon, spec.Tech
	}
	if kind == "DockerContainer" && isHostSystemDaemon(lowName) {
		return "host-system", "infra", spec.Icon, spec.Tech
	}

	return "application", spec.Tier, spec.Icon, spec.Tech
}

func upgradeAppTechFromAppType(app *ApmAppSnapshot, appType string) {
	if app == nil || app.External {
		return
	}
	spec, ok := resolveCanonicalAppType(appType)
	if !ok {
		if app.TechName == "" && isGenericApmIcon(app.Icon) {
			app.TechName = strings.TrimSpace(appType)
		}
		return
	}
	// container_application_type 优先级最高：仅当原分类为业务 application 时可同步细化 TierHint
	if app.Category == "application" && spec.Tier != "" && spec.Tier != "infra" {
		app.TierHint = spec.Tier
	}
	app.Icon = spec.Icon
	app.TechName = spec.Tech
	app.TechSource = "app_type"
}

func upgradeAppTechFromRuntimeMetric(app *ApmAppSnapshot, runtimeKind, runtimeVer, icon, tech string) {
	if app == nil || app.External {
		return
	}
	if runtimeKind != "" && (app.RuntimeKind == "" || runtimeKind == "jvm") {
		app.RuntimeKind = runtimeKind
	}
	if runtimeVer != "" && (app.RuntimeVersion == "" || runtimeKind == "jvm") {
		app.RuntimeVersion = runtimeVer
	}
	// 若尚未由 container_application_type 锁定，且当前为通用图标或空 TechName，升级为真实语言图标
	if app.TechSource != "app_type" && (isGenericApmIcon(app.Icon) || app.TechName == "") {
		app.Icon = icon
		app.TechName = tech
		app.TechSource = "runtime"
	}
}

func isCiliumHealthPort(port string) bool {
	return strings.TrimSpace(port) == "4240"
}

func isMonitoringScraperApp(app *ApmAppSnapshot) bool {
	if app == nil || app.Category != "monitoring" {
		return false
	}
	low := strings.ToLower(app.Name)
	for _, p := range []string{"vmagent", "prometheus", "coroot-node-agent", "otel-collector", "grafana-agent", "vmalert"} {
		if low == p || strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isScraperMetricsPort(port string) bool {
	switch strings.TrimSpace(port) {
	case "9100", "9102", "9104", "9113", "9115", "9121", "9187", "9256", "9308", "9402", "10254":
		return true
	default:
		return false
	}
}

func isInfraNoiseEdge(src, dst *ApmAppSnapshot, ed *ApmEdgeSnapshot) bool {
	if ed != nil && ed.IsInfraNoise {
		return true
	}
	if src == nil || dst == nil {
		return false
	}
	if src.Category == "monitoring" && dst.Category != "monitoring" {
		return true
	}
	if dst.Category == "monitoring" && src.Category == "application" {
		return true
	}
	if src.Category == "control-plane" && src.TierHint != "ingress" && dst.Category == "application" {
		return true
	}
	if src.Category == "host-system" && dst.Category == "application" && (ed == nil || ed.TotalRPS == 0) {
		return true
	}
	return false
}

func formatDurationMsShort(ms float64) string {
	if ms <= 0 {
		return "0ms"
	}
	if ms < 0.1 {
		return "<0.1ms"
	}
	if ms < 1.0 {
		return fmt.Sprintf("%.2fms", ms)
	}
	if ms < 100.0 {
		return fmt.Sprintf("%.1fms", ms)
	}
	if ms < 1000.0 {
		return fmt.Sprintf("%.0fms", ms)
	}
	return fmt.Sprintf("%.2fs", ms/1000.0)
}

func formatCPUCores(cores float64) string {
	if cores <= 0 {
		return "0m"
	}
	if cores < 1.0 {
		return fmt.Sprintf("%.0fm", cores*1000.0)
	}
	return fmt.Sprintf("%.2fC", cores)
}

func formatBytesIEC(b float64) string {
	if b <= 0 {
		return "0 B"
	}
	const (
		kib = 1024.0
		mib = kib * 1024.0
		gib = mib * 1024.0
	)
	switch {
	case b >= gib:
		return fmt.Sprintf("%.2f GiB", b/gib)
	case b >= mib:
		return fmt.Sprintf("%.0f MiB", b/mib)
	case b >= kib:
		return fmt.Sprintf("%.0f KiB", b/kib)
	default:
		return fmt.Sprintf("%.0f B", b)
	}
}

func formatCompactFloat(v float64) string {
	if v >= 100 {
		return fmt.Sprintf("%.0f", v)
	}
	if v >= 10 {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func selectPrimaryPorts(icon string, ports []string) []string {
	type numPort struct {
		num int
		raw string
	}
	seen := make(map[string]struct{}, len(ports))
	nums := make([]numPort, 0, len(ports))
	numSet := make(map[int]bool, len(ports))
	var others []string
	for _, raw := range ports {
		p := strings.TrimSpace(raw)
		if p == "" || p == "0" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			nums = append(nums, numPort{num: n, raw: strconv.Itoa(n)})
			numSet[n] = true
		} else {
			others = append(others, p)
		}
	}
	sort.Slice(nums, func(i, j int) bool {
		return nums[i].num < nums[j].num
	})
	sort.Strings(others)

	isRedis := strings.EqualFold(strings.TrimSpace(icon), "redis")
	out := make([]string, 0, len(nums)+len(others))
	for _, np := range nums {
		// Redis Cluster 分片同时监听客户端端口 p（如 6379）与 Gossip 总线端口 p+10000（如 16379），主展示剔除总线端口
		if isRedis && np.num > 10000 && numSet[np.num-10000] {
			continue
		}
		out = append(out, np.raw)
	}
	out = append(out, others...)
	return out
}

func buildAppEndpointMetadata(app *ApmAppSnapshot) (ips, vips, listenPorts []string, primaryEndpoint string) {
	if app == nil {
		return nil, nil, nil, ""
	}
	for _, inst := range app.Instances {
		if inst != nil {
			if ip := strings.TrimSpace(inst.PodIP); ip != "" {
				ips = appendUniqueStr(ips, ip)
			}
		}
	}
	for _, vip := range app.ServiceVIPs {
		if v := strings.TrimSpace(vip); v != "" && !strings.EqualFold(v, "None") {
			vips = appendUniqueStr(vips, v)
		}
	}
	primaryPorts := selectPrimaryPorts(app.Icon, app.ListenPorts)
	listenPorts = selectPrimaryPorts("", app.ListenPorts)
	primaryEndpoint = formatPrimaryEndpoint(app, ips, vips, primaryPorts)
	return ips, vips, listenPorts, primaryEndpoint
}

func formatPrimaryEndpoint(app *ApmAppSnapshot, ips, vips, primaryPorts []string) string {
	if app == nil {
		return ""
	}
	if app.External {
		return strings.TrimSpace(app.Name)
	}
	primaryPort := ""
	if len(primaryPorts) > 0 {
		primaryPort = primaryPorts[0]
	}
	joinHostPortOpt := func(host, port string) string {
		if port != "" {
			return net.JoinHostPort(host, port)
		}
		return host
	}
	if len(vips) > 0 {
		return joinHostPortOpt(vips[0], primaryPort)
	}
	if len(ips) > 0 {
		base := joinHostPortOpt(ips[0], primaryPort)
		if len(ips) > 1 {
			return fmt.Sprintf("%s (+%d)", base, len(ips)-1)
		}
		return base
	}
	return ""
}

func dedupeOrderedServices(raw []string, maxLen int) []string {
	out := make([]string, 0, minInt(len(raw), maxLen))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= maxLen {
			break
		}
	}
	return out
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampPageInt(v, lo, hi, def int) int {
	if v <= 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func resolveEbpfCallerIdentity(rawSvc string, resAttrs map[string]string, w *ApmWorld) (svc, ns, pod string) {
	cid := strings.TrimSpace(resAttrs["container.id"])
	parts := strings.Split(cid, "/")
	if len(parts) >= 4 && parts[1] == "k8s" {
		ns = parts[2]
		pod = parts[3]
	}
	sParts := strings.Split(strings.TrimSpace(rawSvc), "/")
	if len(sParts) >= 4 && (sParts[1] == "k8s" || sParts[1] == "k8s-cronjob") {
		if ns == "" {
			ns = sParts[2]
		}
		return sParts[3], ns, pod
	}
	if len(sParts) > 0 && sParts[len(sParts)-1] != "" {
		leaf := strings.TrimSuffix(sParts[len(sParts)-1], ".service")
		return leaf, ns, pod
	}
	if w != nil && cid != "" {
		if appID := w.ContainerToApp[cid]; appID != "" && w.Apps[appID] != nil {
			a := w.Apps[appID]
			return a.Name, a.Namespace, pod
		}
	}
	return strings.TrimPrefix(rawSvc, "/"), ns, pod
}

func humanizeEbpfServiceName(rawSvc string, w *ApmWorld) string {
	svc, ns, _ := resolveEbpfCallerIdentity(rawSvc, nil, w)
	if ns != "" && ns != "_" {
		return ns + "/" + svc
	}
	return svc
}

func resolveEbpfTargetService(peerHost, peerPort string, w *ApmWorld) string {
	h := strings.TrimSpace(peerHost)
	p := strings.TrimSpace(peerPort)
	if h == "" {
		return "unknown"
	}
	if w != nil {
		if p != "" {
			if appID := w.ListenToAppID[ApmListenAddr{IP: h, Port: p}]; appID != "" && w.Apps[appID] != nil {
				return w.Apps[appID].Name
			}
			if targets := w.VIPToAppIDs[net.JoinHostPort(h, p)]; len(targets) > 0 && w.Apps[targets[0]] != nil {
				return w.Apps[targets[0]].Name
			}
		}
		if targets := w.VIPToAppIDs[h]; len(targets) > 0 && w.Apps[targets[0]] != nil {
			return w.Apps[targets[0]].Name
		}
		if appID := w.PodIPToAppID[h]; appID != "" && w.Apps[appID] != nil {
			return w.Apps[appID].Name
		}
		if fqdn := w.IPToFQDN[h]; fqdn != "" {
			return fqdn
		}
	}
	if p != "" && p != "0" {
		return net.JoinHostPort(h, p)
	}
	return h
}

func detectEbpfProtocol(dbSys, httpMethod, spanName string, attrs map[string]string) string {
	if dbSys != "" {
		return strings.ToUpper(dbSys)
	}
	if httpMethod != "" || attrs["http.url"] != "" || attrs["http.status_code"] != "" {
		return "HTTP"
	}
	if msgSys := strings.TrimSpace(attrs["messaging.system"]); msgSys != "" {
		return strings.ToUpper(msgSys)
	}
	up := strings.ToUpper(strings.TrimSpace(spanName))
	for _, kw := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
		if strings.HasPrefix(up, kw) {
			return "SQL"
		}
	}
	return "L7"
}
