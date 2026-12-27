package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v2"
)

// AlertFilter 告警过滤规则配置
type AlertFilter struct {
	// 基于告警名称的过滤规则
	AlertName AlertNameFilter `yaml:"alert_name"`
	// 基于告警级别的过滤规则
	Severity SeverityFilter `yaml:"severity"`
}

// ClickHouseConfig ClickHouse数据库配置
type ClickHouseConfig struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Database string `yaml:"database"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// ServiceRouteMappingConfig URL 路径前缀到微服务名称的静态映射规则
type ServiceRouteMappingConfig struct {
	PathPrefix  string `yaml:"path_prefix" json:"path_prefix"`
	Service     string `yaml:"service" json:"service"`
	Deployment  string `yaml:"deployment,omitempty" json:"deployment,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// MonitorConfig 网站监控配置
type MonitorConfig struct {
	DefaultSLO float64            `yaml:"default_slo"`
	DomainSLOs map[string]float64 `yaml:"domain_slos"`
	// 域名白名单：/api/k8s/monitor/domains 仅返回匹配这些精确域名或其子域名的记录（排查扫描器噪声）；为空则不过滤，返回全部域名
	DomainAllowlist []string `yaml:"domain_allowlist"`
	// SLA 运行时配置文件路径（默认 monitor_sla_settings.json，配合 kubea-runtime-state ConfigMap 双重持久化）
	SLASettingsFile string `yaml:"sla_settings_file"`
	// WebSocket 忽略开关初始默认值（默认 true）
	IgnoreWebSocket *bool `yaml:"ignore_websocket,omitempty"`
	// WebSocket 路径通配符初始列表（为空时采用默认 ["/ws", "*/ws/*", "*/websocket*", "/socket.io/*"]）
	WebSocketPaths []string `yaml:"websocket_paths,omitempty"`
	// 自定义全链路忽略路径通配符列表（大小写不敏感，独立于 ignore_websocket 生效）
	IgnoredPaths []string `yaml:"ignored_paths,omitempty"`
	// 延迟告警豁免路径通配符列表（默认 *oss*、*upload*、*download*、*export*，错误率照常评估）
	LatencyExemptPaths []string `yaml:"latency_exempt_paths,omitempty"`
	// 自定义 URL 路径前缀 -> 微服务映射初始列表
	ServiceMappings []ServiceRouteMappingConfig `yaml:"service_mappings,omitempty"`
}

// NginxAlertConfig Nginx 性能与 SLA 告警配置（含 v2 规则模型与 v1 兼容字段）。
// 新版 SLA 规则支持通过前端「告警与过滤配置」热更新并持久化到 monitor_sla_settings.json / ConfigMap / PG KV。
type NginxAlertConfig struct {
	Enabled                   bool     `yaml:"enabled"`
	CheckInterval             int      `yaml:"check_interval"`
	RuleSchemaVersion         int      `yaml:"rule_schema_version"`
	EvalWindowMinutes         int      `yaml:"eval_window_minutes"`
	Error5xxEnabled           *bool    `yaml:"error_5xx_enabled"`
	Error5xxRateP2            float64  `yaml:"error_5xx_rate_p2"`
	Error5xxRateP1            float64  `yaml:"error_5xx_rate_p1"`
	Error5xxMinCount          uint64   `yaml:"error_5xx_min_count"`
	LatencyEnabled            *bool    `yaml:"latency_enabled"`
	LatencyIncreaseP2         float64  `yaml:"latency_increase_p2"`
	LatencyIncreaseP1         float64  `yaml:"latency_increase_p1"`
	LatencyMinP95Ms           float64  `yaml:"latency_min_p95_ms"`
	LatencyMinDeltaMs         float64  `yaml:"latency_min_delta_ms"`
	LatencyP1FloorMs          *float64 `yaml:"latency_p1_floor_ms"`
	SlowCancelEnabled         *bool    `yaml:"slow_cancel_enabled"`
	SlowCancelRateP3          float64  `yaml:"slow_cancel_rate_p3"`
	SlowCancelMinSeconds      float64  `yaml:"slow_cancel_min_seconds"`
	SlowCancelMinCount        uint64   `yaml:"slow_cancel_min_count"`
	Client4xxEnabled          *bool    `yaml:"client_4xx_enabled"`
	Client4xxRateP3           float64  `yaml:"client_4xx_rate_p3"`
	Client4xxMinCount         uint64   `yaml:"client_4xx_min_count"`
	Client4xxIgnore404        *bool    `yaml:"client_4xx_ignore_404"`
	ShortWindowMinutes        int      `yaml:"short_window_minutes"`
	LongWindowMinutes         int      `yaml:"long_window_minutes"`
	YesterdayPadMinutes       int      `yaml:"yesterday_pad_minutes"`
	ShortWindowMinRequests    uint64   `yaml:"short_window_min_requests"`
	LongWindowMinRequests     uint64   `yaml:"long_window_min_requests"`
	InterfaceP99ErrorRateP3   float64  `yaml:"interface_p99_error_rate_p3"`
	InterfaceP95ErrorRateP2   float64  `yaml:"interface_p95_error_rate_p2"`
	InterfaceP95ErrorRateP1   float64  `yaml:"interface_p95_error_rate_p1"`
	InterfaceP95FluctuationP1 float64  `yaml:"interface_p95_fluctuation_p1"`
	ServiceP99ErrorRateP1     float64  `yaml:"service_p99_error_rate_p1"`
	ServiceP95FluctuationP1   float64  `yaml:"service_p95_fluctuation_p1"`
	FluctuationMinDeltaMs     float64  `yaml:"fluctuation_min_delta_ms"`
	SustainCycles             int      `yaml:"sustain_cycles"`
	ResolveCycles             int      `yaml:"resolve_cycles"`

	// 以下旧字段保留 YAML 兼容，避免存量配置文件反序列化报错
	TimeWindow      int                   `yaml:"time_window"`
	MinRequests     uint64                `yaml:"min_requests"`
	LatencyRules    []LatencyQuantileRule `yaml:"latency_rules"`
	LatencyBaseline LatencyBaselineRule   `yaml:"latency_baseline"`
	LatencyMom      LatencyMomRule        `yaml:"latency_mom"`
}

// LatencyQuantileRule 单个分位数的延迟绝对阈值规则（兼容旧配置反序列化）
type LatencyQuantileRule struct {
	Quantile float64 `yaml:"quantile"`
	MaxMs    float64 `yaml:"max_ms"`
	Severity string  `yaml:"severity"`
}

// LatencyBaselineRule 旧 7 天基线规则（兼容旧配置反序列化）
type LatencyBaselineRule struct {
	Enabled       bool    `yaml:"enabled"`
	IncreaseRate  float64 `yaml:"increase_rate"`
	MinDeltaMs    float64 `yaml:"min_delta_ms"`
	SustainCycles int     `yaml:"sustain_cycles"`
}

// LatencyMomRule 旧快速环比规则（兼容旧配置反序列化）
type LatencyMomRule struct {
	Enabled      bool    `yaml:"enabled"`
	IncreaseRate float64 `yaml:"increase_rate"`
	MinDeltaMs   float64 `yaml:"min_delta_ms"`
}

// InhibitRuleConfig 抑制规则：source 告警 firing 时，抑制 equal 标签完全相同的 target 告警
type InhibitRuleConfig struct {
	// 抑制方匹配器，形如 "severity=critical"（支持 =、!=、=~、!~）
	SourceMatchers []string `yaml:"source_matchers"`
	// 被抑制方匹配器
	TargetMatchers []string `yaml:"target_matchers"`
	// 要求 source 与 target 上取值完全相同的标签名列表
	Equal []string `yaml:"equal"`
}

// AlertPipelineConfig 统一告警管道配置（静默/抑制/去重与恢复通知）
type AlertPipelineConfig struct {
	// 同一告警持续 firing 期间的重复提醒间隔（Go duration 格式），默认 4h
	RepeatInterval string `yaml:"repeat_interval"`
	// 静默规则持久化文件路径，默认 silences.json
	SilencesFile string `yaml:"silences_file"`
	// 告警运行状态（states + cycleSets）持久化文件路径，默认 alert_states.json
	StatesFile string `yaml:"states_file"`
	// 抑制规则；为空时使用内置默认规则（同 instance+path 下 critical 抑制 warning）
	InhibitRules []InhibitRuleConfig `yaml:"inhibit_rules"`
}

// AlertmanagerConfig Alertmanager 对接配置（定期对账，防 resolved 推送丢失导致告警残留）
type AlertmanagerConfig struct {
	// Alertmanager API 地址；留空或 "auto" 时按集群内监控 Service 自动识别，显式置 "off" 可禁用对账
	APIURL string `yaml:"api_url"`
	// 对账间隔（Go duration 格式），默认 60s
	ReconcileInterval string `yaml:"reconcile_interval"`
}

// MetricsBackendEndpointConfig 单个指标监控后端的连接配置
type MetricsBackendEndpointConfig struct {
	// 指标查询服务地址（Prometheus 或 VictoriaMetrics vmselect）
	Endpoint string `yaml:"endpoint"`
	// 请求超时时间（秒）
	Timeout int `yaml:"timeout"`
	// VictoriaMetrics 租户 ID（仅 vm_prometheus / vm_vmks 使用，默认 "0"）
	TenantID string `yaml:"tenant_id"`
	// 配套的 Alertmanager API 地址
	AlertmanagerURL string `yaml:"alertmanager_url"`
}

// MetricsBackendsConfig 按集群内 Service 选择的多指标监控后端连接配置
// 对应 devtest (prometheus)、qatest (vm_prometheus)、ms (vm_vmks) 三种监控栈
type MetricsBackendsConfig struct {
	Prometheus   MetricsBackendEndpointConfig `yaml:"prometheus"`
	VMPrometheus MetricsBackendEndpointConfig `yaml:"vm_prometheus"`
	VMKS         MetricsBackendEndpointConfig `yaml:"vm_vmks"`
}

// HasAny 是否配置了任一指标 backend endpoint
func (b MetricsBackendsConfig) HasAny() bool {
	return strings.TrimSpace(b.Prometheus.Endpoint) != "" ||
		strings.TrimSpace(b.VMPrometheus.Endpoint) != "" ||
		strings.TrimSpace(b.VMKS.Endpoint) != ""
}

// MetricsBackendConfig 指标监控与配套 Alertmanager 自动识别配置
type MetricsBackendConfig struct {
	// 强制指定指标监控后端，跳过 Service 识别
	// 取值: "" | prometheus | vm_prometheus | vm_vmks
	ForceBackend string `yaml:"force_backend"`
	// 多后端连接配置（配置后启用集群内 Service 识别）
	Backends MetricsBackendsConfig `yaml:"backends"`
}

// UseBackendDetection 是否按所在集群的指标 Service 选择后端
func (c *MetricsBackendConfig) UseBackendDetection() bool {
	if c == nil {
		return false
	}
	if strings.TrimSpace(c.ForceBackend) != "" {
		return true
	}
	return c.Backends.HasAny()
}

// ApplyMetricsBackendDefaults 填充指标监控与配套 Alertmanager 后端的固定默认值（仅补空，不覆盖已有配置）
func (c *MetricsBackendConfig) ApplyMetricsBackendDefaults() {
	ApplyMetricsBackendDefaults(c)
}

// ApplyMetricsBackendDefaults 填充指标监控与配套 Alertmanager 后端的固定默认值（仅补空，不覆盖已有配置）
func ApplyMetricsBackendDefaults(c *MetricsBackendConfig) {
	if c == nil {
		return
	}

	// devtest: 原生 Prometheus (prometheus 命名空间)
	if strings.TrimSpace(c.Backends.Prometheus.Endpoint) == "" {
		c.Backends.Prometheus.Endpoint = DefaultPrometheusEndpoint
	}
	if c.Backends.Prometheus.Timeout <= 0 {
		c.Backends.Prometheus.Timeout = DefaultMetricsBackendTimeout
	}
	if strings.TrimSpace(c.Backends.Prometheus.AlertmanagerURL) == "" {
		c.Backends.Prometheus.AlertmanagerURL = DefaultAlertmanagerPrometheusEndpoint
	}

	// qatest: VictoriaMetrics 0.25.16 (prometheus 命名空间)
	if strings.TrimSpace(c.Backends.VMPrometheus.Endpoint) == "" {
		c.Backends.VMPrometheus.Endpoint = DefaultVMPrometheusEndpoint
	}
	if c.Backends.VMPrometheus.Timeout <= 0 {
		c.Backends.VMPrometheus.Timeout = DefaultMetricsBackendTimeout
	}
	if strings.TrimSpace(c.Backends.VMPrometheus.TenantID) == "" {
		tenant := strings.TrimSpace(VMSelectTenant)
		if tenant == "" {
			tenant = DefaultVMSelectTenantID
		}
		c.Backends.VMPrometheus.TenantID = tenant
	}
	if strings.TrimSpace(c.Backends.VMPrometheus.AlertmanagerURL) == "" {
		c.Backends.VMPrometheus.AlertmanagerURL = DefaultAlertmanagerVMPrometheusEndpoint
	}

	// ms: VictoriaMetrics 0.77.0 (vmks 命名空间)
	if strings.TrimSpace(c.Backends.VMKS.Endpoint) == "" {
		c.Backends.VMKS.Endpoint = DefaultVMKSEndpoint
	}
	if c.Backends.VMKS.Timeout <= 0 {
		c.Backends.VMKS.Timeout = DefaultMetricsBackendTimeout
	}
	if strings.TrimSpace(c.Backends.VMKS.TenantID) == "" {
		tenant := strings.TrimSpace(VMSelectTenant)
		if tenant == "" {
			tenant = DefaultVMSelectTenantID
		}
		c.Backends.VMKS.TenantID = tenant
	}
	if strings.TrimSpace(c.Backends.VMKS.AlertmanagerURL) == "" {
		c.Backends.VMKS.AlertmanagerURL = DefaultAlertmanagerVMKSEndpoint
	}
}

// GrafanaBackendEndpointConfig 单个 Grafana 后端的连接配置
type GrafanaBackendEndpointConfig struct {
	Endpoint    string `yaml:"endpoint"`
	ExternalURL string `yaml:"external_url"`
	Timeout     int    `yaml:"timeout"`
}

// GrafanaBackendsConfig 按集群内 Service 选择的多 Grafana 后端连接配置
// 对应 devtest (prom_grafana)、qatest (vm_grafana)、ms (vmks_grafana) 三种监控栈
type GrafanaBackendsConfig struct {
	PromGrafana GrafanaBackendEndpointConfig `yaml:"prom_grafana"`
	VMGrafana   GrafanaBackendEndpointConfig `yaml:"vm_grafana"`
	VMKSGrafana GrafanaBackendEndpointConfig `yaml:"vmks_grafana"`
}

// GrafanaConfig Grafana 自动识别、认证凭据覆盖与外跳地址配置
type GrafanaConfig struct {
	// 强制指定 Grafana 后端类型，跳过 Service 探测
	// 取值: "" | prom_grafana | vm_grafana | vmks_grafana
	ForceBackend string `yaml:"force_backend"`
	// 显式指定全局 Grafana API 根地址（为空时自动探测集群内 Service DNS 或本地回退 NodePort）
	Endpoint string `yaml:"endpoint"`
	// 显式指定浏览器外跳原站 URL（为空时自动探测 Ingress 或 Ready 节点 NodePort）
	ExternalURL string `yaml:"external_url"`
	// 可选显式覆盖认证凭据（为空时自动探测匿名或读取同命名空间同名 Secret 的 admin-user / admin-password）
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	APIToken string `yaml:"api_token"`
	// 请求超时秒数（默认 15s）
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// 分后端默认连接配置
	Backends GrafanaBackendsConfig `yaml:"backends"`
}

// ApplyGrafanaDefaults 填充 Grafana 后端固定默认值（仅补空，不覆盖已有配置）
func (c *GrafanaConfig) ApplyGrafanaDefaults() {
	ApplyGrafanaDefaults(c)
}

// ApplyGrafanaDefaults 填充 Grafana 后端固定默认值（仅补空，不覆盖已有配置）
func ApplyGrafanaDefaults(c *GrafanaConfig) {
	if c == nil {
		return
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = DefaultGrafanaTimeout
	}
	if strings.TrimSpace(c.Backends.PromGrafana.Endpoint) == "" {
		c.Backends.PromGrafana.Endpoint = DefaultPromGrafanaEndpoint
	}
	if c.Backends.PromGrafana.Timeout <= 0 {
		c.Backends.PromGrafana.Timeout = DefaultGrafanaTimeout
	}
	if strings.TrimSpace(c.Backends.VMGrafana.Endpoint) == "" {
		c.Backends.VMGrafana.Endpoint = DefaultVMGrafanaEndpoint
	}
	if c.Backends.VMGrafana.Timeout <= 0 {
		c.Backends.VMGrafana.Timeout = DefaultGrafanaTimeout
	}
	if strings.TrimSpace(c.Backends.VMKSGrafana.Endpoint) == "" {
		c.Backends.VMKSGrafana.Endpoint = DefaultVMKSGrafanaEndpoint
	}
	if c.Backends.VMKSGrafana.Timeout <= 0 {
		c.Backends.VMKSGrafana.Timeout = DefaultGrafanaTimeout
	}
}

// ApmConfig 原生可观测性（Applications / Service Map / Traces / Profiling）数据源配置
type ApmConfig struct {
	// 可选显式 ClickHouse 地址（host:9000 或 http://host:8123），为空时自动探测目标集群内 ClickHouse Service
	ClickHouseAddr string `yaml:"clickhouse_addr"`
	// 可选 ClickHouse 数据库名，为空时自动发现含 otel_traces 的业务库或初始化 kubea_apm
	ClickHouseDatabase string `yaml:"clickhouse_database"`
	// ClickHouse 认证账号与密码（为空时自动从目标集群 ClickHouse StatefulSet Secret 提取或使用 default）
	ClickHouseUser     string `yaml:"clickhouse_user"`
	ClickHousePassword string `yaml:"clickhouse_password"`
	// 可选显式 Prometheus / VictoriaMetrics 查询入口，为空时复用 MetricsBackendResolver 自动探测
	MetricsEndpoint string `yaml:"metrics_endpoint"`
	// 可选 /api/v1/profiles 跨集群写入鉴权令牌（为空时免令牌或仅允许集群内 :19191 采集）
	CollectorToken string `yaml:"collector_token"`
	// Profiling 表数据保留秒数（默认 604800 = 7 天）
	ProfileTTLSeconds int `yaml:"profile_ttl_seconds"`
	// 查询超时秒数（默认 15s）
	TimeoutSeconds int `yaml:"timeout_seconds"`
}

// ApplyApmDefaults 填充原生 APM 默认配置（仅补空，不覆盖已有配置）
func (c *ApmConfig) ApplyApmDefaults() {
	ApplyApmDefaults(c)
}

// ApplyApmDefaults 填充原生 APM 默认配置（仅补空，不覆盖已有配置）
func ApplyApmDefaults(c *ApmConfig) {
	if c == nil {
		return
	}
	if c.ProfileTTLSeconds <= 0 {
		c.ProfileTTLSeconds = DefaultApmProfileTTLSeconds
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = DefaultApmTimeout
	}
}

// PulseHubConfig 中心告警系统 PulseHub 接入配置；url 为空则不启用，告警照常由 kubea 直发
type PulseHubConfig struct {
	// PulseHub 地址，例如 https://pulsehub.example.com
	URL string `yaml:"url"`
	// 统一密钥：所有现场相同，仅用于首次接入；纳管后改用 PulseHub 下发的专属凭证
	EnrollmentKey string `yaml:"enrollment_key"`
	// 保存专属凭证的 Secret 名称（kubea 所在命名空间），默认 kubea-pulsehub-credential
	SecretName string `yaml:"secret_name"`
}

// TrafficAlertConfig 大流量告警配置
type TrafficAlertConfig struct {
	// 是否启用大流量告警
	Enabled bool `yaml:"enabled"`
	// 检查间隔（秒）
	CheckInterval int `yaml:"check_interval"`
	// 请求大小阈值（字节）
	RequestSizeThreshold int64 `yaml:"request_size_threshold"`
	// 响应大小阈值（字节）
	ResponseSizeThreshold int64 `yaml:"response_size_threshold"`
	// 时间窗口（分钟）
	TimeWindow int `yaml:"time_window"`
	// 触发告警的请求数量阈值
	CountThreshold int `yaml:"count_threshold"`
}

// MinIOYamlConfig S3 兼容对象存储配置（YAML格式）
type MinIOYamlConfig struct {
	// S3/对象存储服务地址
	Endpoint string `yaml:"endpoint"`
	// 可选：外网直连预签名 URL 替换地址
	ExternalEndpoint string `yaml:"external_endpoint"`
	// Access Key
	AccessKey string `yaml:"access_key"`
	// Secret Key
	SecretKey string `yaml:"secret_key"`
	// 存储桶名称
	BucketName string `yaml:"bucket_name"`
	// 是否使用SSL
	UseSSL bool `yaml:"use_ssl"`
	// 区域（可选）
	Region string `yaml:"region"`
}

// DumpYamlConfig Dump功能配置（YAML格式）
type DumpYamlConfig struct {
	// MinIO配置
	MinIO MinIOYamlConfig `yaml:"minio"`
	// 容器内dump路径
	DumpPath string `yaml:"dump_path"`
	// 是否启用自动上传
	EnableAutoUpload bool `yaml:"enable_auto_upload"`
	// 是否启用告警通知
	EnableNotification bool `yaml:"enable_notification"`
	// dump文件保留天数
	RetentionDays int `yaml:"retention_days"`
}

// LokiConfig Loki配置（兼容旧配置；新部署请优先使用 LogBackendsConfig）
type LokiConfig struct {
	// Loki Gateway地址
	Endpoint string `yaml:"endpoint"`
	// 请求超时时间（秒）
	Timeout int `yaml:"timeout"`
	// 部署模式: standalone(单机模式) 或 microservices(微服务模式)，默认 microservices
	Mode string `yaml:"mode"`
	// 租户ID（微服务模式下可能需要）
	TenantID string `yaml:"tenant_id"`
}

// LogBackendEndpointConfig 日志后端连接配置（endpoint/timeout/tenant 等）
type LogBackendEndpointConfig struct {
	// 服务地址
	Endpoint string `yaml:"endpoint"`
	// 请求超时时间（秒）
	Timeout int `yaml:"timeout"`
	// 租户ID（Loki 集群 / 部分 VLog 需要）
	TenantID string `yaml:"tenant_id"`
	// 可选鉴权 Token（VLog 预留）
	AuthToken string `yaml:"auth_token"`
}

// 固定环境默认值：kubea 部署在集群内，用 Service DNS 访问日志组件。
// 配置文件 / 环境变量非空时优先覆盖。
//
// Loki 单机（prometheus/loki）现场验证：
//
//	Service: loki.prometheus:3100（StatefulSet loki-0，chart loki-2.1.1）
//	Grafana: http://loki.prometheus:3100
//	模式:    standalone，无需 X-Scope-OrgID
//	标签:    namespace/app/container/instance(=pod)/node  （无 pod/node_name，靠代码回退）
//
// Loki 集群（prometheus/loki-distributed-gateway）现场验证：
//
//	Service: loki-distributed-gateway.prometheus:80
//	API:     GET /loki/api/v1/labels
//	         GET /loki/api/v1/query_range?query=...&start=&end=&limit=
//	Header:  X-Scope-OrgID（微服务多租户；本环境 fake 与空均可通，默认 fake）
//
// VictoriaLogs 集群（vmks/vlc-victoria-logs-cluster-vlselect）现场验证：
//
//	Service: vlc-victoria-logs-cluster-vlselect.vmks:9471（vlinsert/vlselect/vlstorage 三件套，Vector 采集）
//	API:     POST /select/logsql/query（form: query/start/end/limit，按行 JSON 响应）
//	         GET  /select/logsql/field_names
//	字段:    kubernetes.pod_namespace / kubernetes.pod_name / kubernetes.container_name / kubernetes.pod_node_name
//	鉴权:    当前部署单租户无需认证；预留 auth_token 走 Authorization: Bearer
const (
	// DefaultLokiStandaloneEndpoint Loki 单机（与 Grafana datasource 一致）
	DefaultLokiStandaloneEndpoint = "http://loki.prometheus:3100"
	// DefaultLokiClusterEndpoint Loki 分布式 Gateway（与 Grafana datasource 一致）
	// FQDN 等价: http://loki-distributed-gateway.prometheus.svc.cluster.local
	DefaultLokiClusterEndpoint = "http://loki-distributed-gateway.prometheus"
	// DefaultLokiClusterTenantID Loki 微服务模式租户
	DefaultLokiClusterTenantID = "fake"
	// DefaultVLogClusterEndpoint VictoriaLogs 集群查询入口（vlselect，与 vlinsert/vlstorage 三件套同 Helm release 部署于 vmks 命名空间）
	DefaultVLogClusterEndpoint = "http://vlc-victoria-logs-cluster-vlselect.vmks:9471"
	// DefaultLogBackendTimeout 日志后端默认超时（秒）
	DefaultLogBackendTimeout = 30
	// DefaultAutoTriggerCluster 日志发现与 dump 使用的默认集群名
	DefaultAutoTriggerCluster = "TST-1"

	// OOM 自动触发模式：hybrid（已注入 Pod 走回调、存量未注入 Pod 保留日志兜底）| hook（仅回调）| log（仅日志）
	OOMTriggerModeHybrid = "hybrid"
	OOMTriggerModeHook   = "hook"
	OOMTriggerModeLog    = "log"

	// OOM MutatingAdmissionWebhook 默认配置
	DefaultOOMAdmissionListenAddr        = "0.0.0.0:19443"
	DefaultOOMServiceNamespace           = "default"
	DefaultOOMServiceName                = "kubea-service"
	DefaultOOMAdmissionServicePort int32 = 19443
	DefaultOOMWebhookHTTPPort      int   = 19191
	DefaultOOMTLSSecretName              = "kubea-webhook-tls"
	DefaultOOMWebhookConfigName          = "zz-kubea-oom-injector"
)

// LogBackendsConfig 按集群内 Service 选择的多后端连接配置
// 对应 Loki 单机、Loki Gateway、VictoriaLogs vlselect 三种固定查询入口
type LogBackendsConfig struct {
	LokiStandalone LogBackendEndpointConfig `yaml:"loki_standalone"`
	LokiCluster    LogBackendEndpointConfig `yaml:"loki_cluster"`
	VLogCluster    LogBackendEndpointConfig `yaml:"vlog_cluster"`
}

// HasAny 是否配置了任一 backend endpoint（用于判断是否启用 Service 识别）
func (b LogBackendsConfig) HasAny() bool {
	return strings.TrimSpace(b.LokiStandalone.Endpoint) != "" ||
		strings.TrimSpace(b.LokiCluster.Endpoint) != "" ||
		strings.TrimSpace(b.VLogCluster.Endpoint) != ""
}

// ApplyLogOOMAutoDumpDefaults 填充日志 OOM 自动 Dump 的固定默认值（仅补空，不覆盖已有配置）
func ApplyLogOOMAutoDumpDefaults(c *LogOOMAutoDumpConfig) {
	if c == nil {
		return
	}

	// Loki 单机
	if strings.TrimSpace(c.Backends.LokiStandalone.Endpoint) == "" {
		c.Backends.LokiStandalone.Endpoint = DefaultLokiStandaloneEndpoint
	}
	if c.Backends.LokiStandalone.Timeout <= 0 {
		c.Backends.LokiStandalone.Timeout = DefaultLogBackendTimeout
	}

	// Loki 集群
	if strings.TrimSpace(c.Backends.LokiCluster.Endpoint) == "" {
		c.Backends.LokiCluster.Endpoint = DefaultLokiClusterEndpoint
	}
	if c.Backends.LokiCluster.Timeout <= 0 {
		c.Backends.LokiCluster.Timeout = DefaultLogBackendTimeout
	}
	if strings.TrimSpace(c.Backends.LokiCluster.TenantID) == "" {
		c.Backends.LokiCluster.TenantID = DefaultLokiClusterTenantID
	}

	// VLog 集群
	if strings.TrimSpace(c.Backends.VLogCluster.Endpoint) == "" {
		c.Backends.VLogCluster.Endpoint = DefaultVLogClusterEndpoint
	}
	if c.Backends.VLogCluster.Timeout <= 0 {
		c.Backends.VLogCluster.Timeout = DefaultLogBackendTimeout
	}

	// 兼容旧 loki 字段：空时与集群默认对齐，便于 legacy 路径
	if strings.TrimSpace(c.Loki.Endpoint) == "" {
		c.Loki.Endpoint = DefaultLokiClusterEndpoint
	}
	if c.Loki.Timeout <= 0 {
		c.Loki.Timeout = DefaultLogBackendTimeout
	}
	if strings.TrimSpace(c.Loki.Mode) == "" {
		c.Loki.Mode = "microservices"
	}
	if strings.TrimSpace(c.Loki.TenantID) == "" && strings.EqualFold(c.Loki.Mode, "microservices") {
		c.Loki.TenantID = DefaultLokiClusterTenantID
	}

	if strings.TrimSpace(c.AutoTrigger.DefaultCluster) == "" {
		c.AutoTrigger.DefaultCluster = EffectiveInClusterName()
	}

	if c.Query.PollInterval <= 0 {
		c.Query.PollInterval = 60
	}
	if c.Query.LookbackWindow <= 0 {
		c.Query.LookbackWindow = 120
	}
	// 规整命名空间与排除应用切片中的首尾空白与空项
	c.Query.TargetNamespaces = trimNonEmptySlice(c.Query.TargetNamespaces)
	c.Query.ExcludeApps = trimNonEmptySlice(c.Query.ExcludeApps)
	// kubea 自身是 Go 应用，Java 堆 dump 对其无意义；无条件排除，防止查询日志回显 OOM 关键字导致自触发
	if !slices.Contains(c.Query.ExcludeApps, "kubea") {
		c.Query.ExcludeApps = append(c.Query.ExcludeApps, "kubea")
	}
	if c.Dedup.DumpWindowHours <= 0 {
		c.Dedup.DumpWindowHours = 24
	}
	if strings.TrimSpace(c.Dedup.StateFile) == "" {
		c.Dedup.StateFile = "./data/oom_dump_windows.json"
	}

	if raw := strings.TrimSpace(c.TriggerMode); raw != "" {
		lower := strings.ToLower(raw)
		if lower != OOMTriggerModeHybrid && lower != OOMTriggerModeHook && lower != OOMTriggerModeLog {
			fmt.Printf("警告: 未识别的 log_oom_autodump.trigger_mode=%q，自动回退为 %q\n", raw, OOMTriggerModeHybrid)
		}
	}
	c.TriggerMode = c.EffectiveTriggerMode()
	if strings.TrimSpace(c.Webhook.ListenAddr) == "" {
		c.Webhook.ListenAddr = DefaultOOMAdmissionListenAddr
	}
	if strings.TrimSpace(c.Webhook.ServiceNamespace) == "" {
		c.Webhook.ServiceNamespace = detectSelfNamespace(DefaultOOMServiceNamespace)
	}
	if strings.TrimSpace(c.Webhook.ServiceName) == "" {
		if svc := strings.TrimSpace(os.Getenv("KUBEA_SERVICE_NAME")); svc != "" {
			c.Webhook.ServiceName = svc
		} else {
			c.Webhook.ServiceName = DefaultOOMServiceName
		}
	}
	if c.Webhook.ServicePort <= 0 {
		c.Webhook.ServicePort = DefaultOOMAdmissionServicePort
	}
	if strings.TrimSpace(c.Webhook.TLSSecretName) == "" {
		c.Webhook.TLSSecretName = DefaultOOMTLSSecretName
	}
	if strings.TrimSpace(c.Webhook.WebhookConfigName) == "" {
		c.Webhook.WebhookConfigName = DefaultOOMWebhookConfigName
	}
	if strings.TrimSpace(c.Webhook.CallbackURL) == "" {
		c.Webhook.CallbackURL = fmt.Sprintf("http://%s.%s.svc:%d/oom-hook",
			c.Webhook.ServiceName, c.Webhook.ServiceNamespace, EffectiveWebhookHTTPPort())
	}
}

func detectSelfNamespace(fallback string) string {
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(data)); ns != "" {
			return ns
		}
	}
	return fallback
}

func trimNonEmptySlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// OOMQueryConfig OOM日志查询配置
type OOMQueryConfig struct {
	// 轮询间隔（秒）
	PollInterval int `yaml:"poll_interval"`
	// 每次查询回溯窗口（秒）
	LookbackWindow int `yaml:"lookback_window"`
	// 目标命名空间列表
	TargetNamespaces []string `yaml:"target_namespaces"`
	// OOM匹配模式（正则）
	Patterns []string `yaml:"patterns"`
	// 排除的应用列表（不触发dump的应用名称）
	ExcludeApps []string `yaml:"exclude_apps"`
}

// DedupConfig 去重配置
type DedupConfig struct {
	// 空窗期（小时）：同一 Deployment 自动 dump 后，此期间内再 OOM 不 dump；OOM Pod 镜像与上次 dump 时不同（发版）则重新计窗。
	// 取代旧的 pod_cooldown（旧配置残留该字段会被忽略）
	DumpWindowHours int `yaml:"dump_window_hours"`
	// 空窗期记录持久化文件
	StateFile string `yaml:"state_file"`
}

// AutoTriggerConfig 自动触发配置
type AutoTriggerConfig struct {
	// 默认集群名称
	DefaultCluster string `yaml:"default_cluster"`
}

// OOMWebhookConfig Pod MutatingWebhook 自动注入 JAVA_TOOL_OPTIONS 与 /oom-hook 回调配置
type OOMWebhookConfig struct {
	// 是否启用 MutatingWebhook 自动注入（未显式配置时：hook/hybrid 模式下为 true，log 模式下为 false）
	Enabled *bool `yaml:"enabled"`
	// HTTPS Admission 监听地址（默认 0.0.0.0:19443）
	ListenAddr string `yaml:"listen_addr"`
	// KubeZhiwei Service 所在命名空间（默认自动读取 in-cluster SA namespace，回退 default）
	ServiceNamespace string `yaml:"service_namespace"`
	// KubeZhiwei Service 名称（默认 kubea-service）
	ServiceName string `yaml:"service_name"`
	// KubeZhiwei Service 暴露的 Admission HTTPS 端口（默认 19443）
	ServicePort int32 `yaml:"service_port"`
	// 保存自签 CA 与服务端证书的 Secret 名称（默认 kubea-webhook-tls）
	TLSSecretName string `yaml:"tls_secret_name"`
	// MutatingWebhookConfiguration 名称（默认 zz-kubea-oom-injector，字典序在 opentelemetry-operator-* 之后）
	WebhookConfigName string `yaml:"webhook_config_name"`
	// 注入到 -XX:OnOutOfMemoryError 的回调 URL（默认 http://kubea-service.<ns>.svc:19191/oom-hook）
	CallbackURL string `yaml:"callback_url"`
}

// LogOOMAutoDumpConfig 日志OOM自动Dump配置
type LogOOMAutoDumpConfig struct {
	// 是否启用
	Enabled bool `yaml:"enabled"`
	// 触发模式: hybrid（默认：已注入 Pod 仅走 /oom-hook，存量未注入 Pod 保留日志兜底）| hook（仅回调）| log（仅日志）
	TriggerMode string `yaml:"trigger_mode"`
	// Pod 准入无感注入与回调配置
	Webhook OOMWebhookConfig `yaml:"webhook"`
	// 强制指定日志后端，跳过 Service 识别
	// 取值: "" | loki_standalone | loki_cluster | vlog_cluster
	ForceBackend string `yaml:"force_backend"`
	// 多后端连接配置（配置后启用集群内 Service 识别）
	Backends LogBackendsConfig `yaml:"backends"`
	// Loki配置（兼容旧配置；未配置 backends 时使用）
	Loki LokiConfig `yaml:"loki"`
	// 查询配置
	Query OOMQueryConfig `yaml:"query"`
	// 去重配置
	Dedup DedupConfig `yaml:"dedup"`
	// 自动触发配置
	AutoTrigger AutoTriggerConfig `yaml:"auto_trigger"`
}

// EffectiveTriggerMode 返回归一化后的触发模式（非法或空值回落到 hybrid）
func (c *LogOOMAutoDumpConfig) EffectiveTriggerMode() string {
	if c == nil {
		return OOMTriggerModeHybrid
	}
	switch strings.ToLower(strings.TrimSpace(c.TriggerMode)) {
	case OOMTriggerModeHook:
		return OOMTriggerModeHook
	case OOMTriggerModeLog:
		return OOMTriggerModeLog
	case OOMTriggerModeHybrid, "":
		return OOMTriggerModeHybrid
	default:
		return OOMTriggerModeHybrid
	}
}

// NeedsLogPolling 当前触发模式是否需要启动日志轮询（hybrid 与 log 需要，hook 不需要）
func (c *LogOOMAutoDumpConfig) NeedsLogPolling() bool {
	m := c.EffectiveTriggerMode()
	return m == OOMTriggerModeHybrid || m == OOMTriggerModeLog
}

// WebhookEnabled 当前配置是否启用 Pod MutatingWebhook 自动注入（已注入 Pod 的 /oom-hook 回调接收由 TriggerMode 控制）
func (c *LogOOMAutoDumpConfig) WebhookEnabled() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.Webhook.Enabled != nil {
		return *c.Webhook.Enabled
	}
	return c.EffectiveTriggerMode() != OOMTriggerModeLog
}

// UseBackendDetection 是否按所在集群的日志 Service 选择后端。
// 默认：ApplyLogOOMAutoDumpDefaults 补齐地址后，自动启用 Service 识别。
// 仅当 force_backend / backends 皆空（且未走默认填充）时退回 legacy loki。
func (c *LogOOMAutoDumpConfig) UseBackendDetection() bool {
	if c == nil {
		return false
	}
	if strings.TrimSpace(c.ForceBackend) != "" {
		return true
	}
	return c.Backends.HasAny()
}

// AlertNameFilter 告警名称过滤规则
type AlertNameFilter struct {
	// 包含规则：只有在此列表中的告警名称才会被转发
	Include []string `yaml:"include"`
	// 排除规则：在此列表中的告警名称不会被转发
	Exclude []string `yaml:"exclude"`
}

// SeverityFilter 告警级别过滤规则
type SeverityFilter struct {
	// 包含规则：只有在此列表中的告警级别才会被转发
	Include []string `yaml:"include"`
	// 排除规则：在此列表中的告警级别不会被转发
	Exclude []string `yaml:"exclude"`
}

type NotifierConfig struct {
	WebhookURL  string   `yaml:"webhook_url"`  // 兼容：单个
	WebhookURLs []string `yaml:"webhook_urls"` // 新增：多个
}

// URLs 返回该通知渠道生效的 webhook 列表。
// 顺序：WebhookURL（若非空）在前，随后是 WebhookURLs；
// 自动去除首尾空白、空串与重复项，并保持出现顺序。
func (n NotifierConfig) URLs() []string {
	seen := make(map[string]struct{})
	urls := make([]string, 0, len(n.WebhookURLs)+1)

	add := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}

	add(n.WebhookURL)
	for _, u := range n.WebhookURLs {
		add(u)
	}
	return urls
}

type ServerConfig struct {
	Port string `yaml:"port"`
}

type AppConfig struct {
	Clients   []string                  `yaml:"client"`
	Notifiers map[string]NotifierConfig `yaml:"notifiers"`
	Server    ServerConfig              `yaml:"server"`
	// 告警过滤规则
	Filter AlertFilter `yaml:"filter"`
	// ClickHouse配置
	ClickHouse ClickHouseConfig `yaml:"clickhouse"`
	// 网站监控配置
	Monitor MonitorConfig `yaml:"monitor"`
	// 大流量告警配置
	TrafficAlert TrafficAlertConfig `yaml:"traffic_alert"`
	// Nginx性能与SLA告警配置
	NginxAlert NginxAlertConfig `yaml:"nginx_alert"`
	// 统一告警管道配置（静默/抑制/去重）
	AlertPipeline AlertPipelineConfig `yaml:"alert_pipeline"`
	// Alertmanager 对接配置（定期对账）
	Alertmanager AlertmanagerConfig `yaml:"alertmanager"`
	// 指标监控与配套 Alertmanager 自动识别配置
	Metrics MetricsBackendConfig `yaml:"metrics"`
	// Grafana 自动识别与可观测大盘配置
	Grafana GrafanaConfig `yaml:"grafana"`
	// 原生 APM 可观测性（ClickHouse + VictoriaMetrics/Prometheus + Profiling）配置
	Apm ApmConfig `yaml:"apm"`
	// PulseHub 中心告警接入配置
	PulseHub PulseHubConfig `yaml:"pulsehub"`
	// Dump功能配置
	Dump DumpYamlConfig `yaml:"dump"`
	// 日志OOM自动Dump配置
	LogOOMAutoDump LogOOMAutoDumpConfig `yaml:"log_oom_autodump"`
	// AI agent（智能诊断）配置
	Agent AgentConfig `yaml:"agent"`
	// 控制台登录认证配置（静态账号密码 + 静态 token）
	Auth AuthConfig `yaml:"auth"`
	// NotifiersFile 平台手动添加的通知渠道地址持久化 JSON 文件路径（默认 ./data/notifiers.json）
	NotifiersFile string `yaml:"notifiers_file"`
	// PlatformAuditFile 平台人工写操作与敏感读取审计日志 JSONL 路径（默认 ./data/platform_audit.jsonl）
	PlatformAuditFile string `yaml:"platform_audit_file"`
	HostsFile         string `yaml:"hosts_file"`
	HostAuditFile     string `yaml:"host_audit_file"`
	// Audit 审计日志与系统会话保留期配置
	Audit AuditConfig `yaml:"audit"`
	// Cloud企业微信Webhook地址（用于主动发送通知接口）
	CloudWebhookURL string `yaml:"cloud_webhook_url"`
	// HA/RBAC/PostgreSQL/Valkey 基础配置
	Postgres PostgresConfig `yaml:"postgres"`
	Redis    RedisConfig    `yaml:"redis"`
	HA       HAConfig       `yaml:"ha"`
	Security SecurityConfig `yaml:"security"`
}

// LoadConfig 根据传入配置文件的路径 --- 加载配置
func LoadConfig(path string) (*AppConfig, error) {
	config := &AppConfig{}

	file, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}

	err = yaml.Unmarshal(file, config)
	if err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	applyMiddlewareYamlAliases(file, config)

	// 增量合并 config-monitor.yaml 和 config-dump.yaml
	baseDir := filepath.Dir(path)

	monitorPath := filepath.Join(baseDir, "config-monitor.yaml")
	if _, err := os.Stat(monitorPath); err == nil {
		if mFile, err := os.ReadFile(monitorPath); err == nil {
			if err := yaml.Unmarshal(mFile, config); err != nil {
				return nil, fmt.Errorf("解析监控配置文件失败: %w", err)
			}
		}
	}

	dumpPath := filepath.Join(baseDir, "config-dump.yaml")
	if _, err := os.Stat(dumpPath); err == nil {
		if dFile, err := os.ReadFile(dumpPath); err == nil {
			if err := yaml.Unmarshal(dFile, config); err != nil {
				return nil, fmt.Errorf("解析Dump配置文件失败: %w", err)
			}
			applyMiddlewareYamlAliases(dFile, config)
		}
	}

	// 使用环境变量覆盖敏感配置
	applyEnvOverrides(config)
	ApplyHARBACDefaultsAndEnv(config)

	// 日志 OOM 后端固定默认值（endpoint 等，不覆盖已有配置）
	ApplyLogOOMAutoDumpDefaultsForApp(config)

	// 指标监控与配套 Alertmanager 后端固定默认值（仅补空，不覆盖已有配置）
	ApplyMetricsBackendDefaults(&config.Metrics)

	// Grafana 后端固定默认值（仅补空，不覆盖已有配置）
	ApplyGrafanaDefaults(&config.Grafana)

	// 原生 APM 固定默认值（仅补空，不覆盖已有配置）
	ApplyApmDefaults(&config.Apm)

	// 设置网站监控默认配置
	if config.Monitor.DefaultSLO == 0 {
		config.Monitor.DefaultSLO = 0.999
	}
	if config.Monitor.DomainSLOs == nil {
		config.Monitor.DomainSLOs = make(map[string]float64)
	}
	if strings.TrimSpace(config.Monitor.SLASettingsFile) == "" {
		config.Monitor.SLASettingsFile = "./data/monitor_sla_settings.json"
	}
	// 域名白名单默认不配置（nil = 不过滤，返回全部域名），
	// 不要在这里硬编码默认域名：静默过滤会让监控页面空白且难以排查。
	// 归一化：剔除空白条目（如 [""]），视同未配置，避免生成 domain='' OR domain LIKE '%.' 把数据全过滤掉。
	if len(config.Monitor.DomainAllowlist) > 0 {
		cleaned := make([]string, 0, len(config.Monitor.DomainAllowlist))
		for _, d := range config.Monitor.DomainAllowlist {
			if d = strings.TrimSpace(d); d != "" {
				cleaned = append(cleaned, d)
			}
		}
		config.Monitor.DomainAllowlist = cleaned
	}

	// Nginx 与 SLA 告警默认值（仅 v1 配置保留历史默认值，避免覆盖 v2 均衡默认值与显式 0 值）
	if config.NginxAlert.CheckInterval <= 0 {
		config.NginxAlert.CheckInterval = 60
	}
	if config.NginxAlert.LongWindowMinutes <= 0 {
		config.NginxAlert.LongWindowMinutes = 60
	}
	if config.NginxAlert.RuleSchemaVersion < 2 {
		if config.NginxAlert.ShortWindowMinutes <= 0 {
			config.NginxAlert.ShortWindowMinutes = 1
		}
		if config.NginxAlert.YesterdayPadMinutes <= 0 {
			config.NginxAlert.YesterdayPadMinutes = 5
		}
		if config.NginxAlert.ShortWindowMinRequests == 0 {
			config.NginxAlert.ShortWindowMinRequests = 5
		}
		if config.NginxAlert.LongWindowMinRequests == 0 {
			if config.NginxAlert.MinRequests > 0 {
				config.NginxAlert.LongWindowMinRequests = config.NginxAlert.MinRequests
			} else {
				config.NginxAlert.LongWindowMinRequests = 30
			}
		}
		if config.NginxAlert.InterfaceP99ErrorRateP3 <= 0 {
			config.NginxAlert.InterfaceP99ErrorRateP3 = 0.01
		}
		if config.NginxAlert.InterfaceP95ErrorRateP2 <= 0 {
			config.NginxAlert.InterfaceP95ErrorRateP2 = 0.01
		}
		if config.NginxAlert.InterfaceP95ErrorRateP1 <= 0 {
			config.NginxAlert.InterfaceP95ErrorRateP1 = 0.03
		}
		if config.NginxAlert.InterfaceP95FluctuationP1 <= 0 {
			config.NginxAlert.InterfaceP95FluctuationP1 = 0.50
		}
		if config.NginxAlert.ServiceP99ErrorRateP1 <= 0 {
			config.NginxAlert.ServiceP99ErrorRateP1 = 0.01
		}
		if config.NginxAlert.ServiceP95FluctuationP1 <= 0 {
			config.NginxAlert.ServiceP95FluctuationP1 = 0.30
		}
		if config.NginxAlert.FluctuationMinDeltaMs <= 0 {
			config.NginxAlert.FluctuationMinDeltaMs = 50
		}
		if config.NginxAlert.SustainCycles <= 0 {
			config.NginxAlert.SustainCycles = 3
		}
		if config.NginxAlert.ResolveCycles <= 0 {
			config.NginxAlert.ResolveCycles = 5
		}
		if config.NginxAlert.TimeWindow <= 0 {
			config.NginxAlert.TimeWindow = 5
		}
		if config.NginxAlert.MinRequests == 0 {
			config.NginxAlert.MinRequests = 30
		}
	}

	// 统一告警管道默认值
	if config.AlertPipeline.RepeatInterval == "" {
		config.AlertPipeline.RepeatInterval = "4h"
	}
	if config.AlertPipeline.SilencesFile == "" {
		config.AlertPipeline.SilencesFile = "silences.json"
	}
	if config.AlertPipeline.StatesFile == "" {
		config.AlertPipeline.StatesFile = "alert_states.json"
	}
	// Alertmanager 对账默认值（默认 "auto" 按集群内监控 Service 自动识别；显式置 "off" 可禁用）
	if strings.TrimSpace(config.Alertmanager.APIURL) == "" {
		config.Alertmanager.APIURL = DefaultAlertmanagerAuto
	}
	if config.Alertmanager.ReconcileInterval == "" {
		config.Alertmanager.ReconcileInterval = "60s"
	}

	// 通知渠道自定义地址存储默认值
	if config.NotifiersFile == "" {
		config.NotifiersFile = "./data/notifiers.json"
	}
	if config.PlatformAuditFile == "" {
		config.PlatformAuditFile = "./data/platform_audit.jsonl"
	}
	if config.HostsFile == "" {
		config.HostsFile = "./data/hosts.json"
	}
	if config.HostAuditFile == "" {
		config.HostAuditFile = "./data/host_audit.jsonl"
	}

	// 验证配置
	if len(config.Clients) == 0 {
		return nil, fmt.Errorf("未配置任何客户端")
	}

	for _, client := range config.Clients {
		nc, ok := config.Notifiers[client]
		if !ok {
			return nil, fmt.Errorf("客户端 %s 的配置缺失", client)
		}
		if len(nc.URLs()) == 0 {
			return nil, fmt.Errorf("客户端 %s 的Webhook URL未配置", client)
		}
	}

	SetWebhookConfig(config)
	return config, nil
}

// splitWebhookURLs 将逗号分隔的 webhook 配置解析为列表，去首尾空白、丢弃空段。
func splitWebhookURLs(raw string) []string {
	parts := strings.Split(raw, ",")
	urls := make([]string, 0, len(parts))
	for _, p := range parts {
		if u := strings.TrimSpace(p); u != "" {
			urls = append(urls, u)
		}
	}
	return urls
}

// applyEnvOverrides 使用环境变量覆盖敏感配置
func applyEnvOverrides(config *AppConfig) {
	// Server Port
	if v := os.Getenv("KUBEA_WEBHOOK_PORT"); v != "" {
		config.Server.Port = v
	}

	// ClickHouse
	if v := os.Getenv("CLICKHOUSE_HOST"); v != "" {
		config.ClickHouse.Host = v
	}
	if v := os.Getenv("CLICKHOUSE_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			config.ClickHouse.Port = port
		}
	}
	if v := os.Getenv("CLICKHOUSE_DATABASE"); v != "" {
		config.ClickHouse.Database = v
	}
	if v := os.Getenv("CLICKHOUSE_USERNAME"); v != "" {
		config.ClickHouse.Username = v
	}
	if v := os.Getenv("CLICKHOUSE_PASSWORD"); v != "" {
		config.ClickHouse.Password = v
	}

	// 对象存储 (S3 / RustFS / 兼容旧 MINIO_*)
	ApplyObjectStorageEnvOverrides(&config.Dump.MinIO)

	// Loki（兼容旧环境变量）
	if v := os.Getenv("LOKI_ENDPOINT"); v != "" {
		config.LogOOMAutoDump.Loki.Endpoint = v
	}
	if v := os.Getenv("LOKI_TIMEOUT"); v != "" {
		if timeout, err := strconv.Atoi(v); err == nil {
			config.LogOOMAutoDump.Loki.Timeout = timeout
		}
	}
	if v := os.Getenv("LOKI_MODE"); v != "" {
		config.LogOOMAutoDump.Loki.Mode = v
	}
	if v := os.Getenv("LOKI_TENANT_ID"); v != "" {
		config.LogOOMAutoDump.Loki.TenantID = v
	}

	// 日志后端：强制类型与分后端 endpoint
	if v := os.Getenv("LOG_BACKEND_FORCE"); v != "" {
		config.LogOOMAutoDump.ForceBackend = v
	}
	if v := os.Getenv("LOKI_STANDALONE_ENDPOINT"); v != "" {
		config.LogOOMAutoDump.Backends.LokiStandalone.Endpoint = v
	}
	if v := os.Getenv("LOKI_CLUSTER_ENDPOINT"); v != "" {
		config.LogOOMAutoDump.Backends.LokiCluster.Endpoint = v
	}
	if v := os.Getenv("LOKI_CLUSTER_TENANT_ID"); v != "" {
		config.LogOOMAutoDump.Backends.LokiCluster.TenantID = v
	}
	if v := os.Getenv("VLOG_CLUSTER_ENDPOINT"); v != "" {
		config.LogOOMAutoDump.Backends.VLogCluster.Endpoint = v
	}
	if v := os.Getenv("VLOG_CLUSTER_TENANT_ID"); v != "" {
		config.LogOOMAutoDump.Backends.VLogCluster.TenantID = v
	}
	if v := os.Getenv("VLOG_AUTH_TOKEN"); v != "" {
		config.LogOOMAutoDump.Backends.VLogCluster.AuthToken = v
	}

	// 指标监控后端与配套 Alertmanager：强制类型与自定义地址覆盖
	if v := os.Getenv("METRICS_BACKEND_FORCE"); v != "" {
		config.Metrics.ForceBackend = v
		MetricsBackendForce = v
	}
	if v := os.Getenv("VMSELECT_ENDPOINT"); v != "" {
		VMSelectEndpoint = v
	}
	if v := os.Getenv("VMSELECT_TENANT"); v != "" {
		VMSelectTenant = v
		config.Metrics.Backends.VMPrometheus.TenantID = v
		config.Metrics.Backends.VMKS.TenantID = v
	}
	if v := os.Getenv("PROMETHEUS_ENDPOINT"); v != "" {
		config.Metrics.Backends.Prometheus.Endpoint = v
	}
	if v := os.Getenv("VM_PROMETHEUS_ENDPOINT"); v != "" {
		config.Metrics.Backends.VMPrometheus.Endpoint = v
	}
	if v := os.Getenv("VM_VMKS_ENDPOINT"); v != "" {
		config.Metrics.Backends.VMKS.Endpoint = v
	}
	if v := os.Getenv("ALERTMANAGER_API_URL"); v != "" {
		config.Alertmanager.APIURL = v
	}

	// Grafana 自动识别、分后端地址与凭据环境变量覆盖
	if v := os.Getenv("GRAFANA_BACKEND_FORCE"); v != "" {
		config.Grafana.ForceBackend = v
		GrafanaBackendForce = v
	}
	if v := os.Getenv("GRAFANA_ENDPOINT"); v != "" {
		config.Grafana.Endpoint = v
		GrafanaEndpoint = v
	}
	if v := os.Getenv("GRAFANA_EXTERNAL_URL"); v != "" {
		config.Grafana.ExternalURL = v
		GrafanaExternalURL = v
	}
	if v := os.Getenv("PROM_GRAFANA_ENDPOINT"); v != "" {
		config.Grafana.Backends.PromGrafana.Endpoint = v
	}
	if v := os.Getenv("VM_GRAFANA_ENDPOINT"); v != "" {
		config.Grafana.Backends.VMGrafana.Endpoint = v
	}
	if v := os.Getenv("VMKS_GRAFANA_ENDPOINT"); v != "" {
		config.Grafana.Backends.VMKSGrafana.Endpoint = v
	}
	if v := os.Getenv("GRAFANA_USER"); v != "" {
		config.Grafana.Username = v
	}
	if v := os.Getenv("GRAFANA_PASSWORD"); v != "" {
		config.Grafana.Password = v
	}
	if v := os.Getenv("GRAFANA_API_TOKEN"); v != "" {
		config.Grafana.APIToken = v
	}
	if v := os.Getenv("GRAFANA_TIMEOUT"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			config.Grafana.TimeoutSeconds = sec
		}
	}

	// 原生 APM 数据源地址、数据库、认证与采集鉴权令牌环境变量覆盖
	if v := os.Getenv("APM_CLICKHOUSE_ADDR"); v != "" {
		config.Apm.ClickHouseAddr = v
		ApmClickHouseAddr = v
	}
	if v := os.Getenv("APM_CLICKHOUSE_DATABASE"); v != "" {
		config.Apm.ClickHouseDatabase = v
		ApmClickHouseDatabase = v
	}
	if v := os.Getenv("APM_CLICKHOUSE_USER"); v != "" {
		config.Apm.ClickHouseUser = v
	} else if v := os.Getenv("APM_CLICKHOUSE_USERNAME"); v != "" {
		config.Apm.ClickHouseUser = v
	}
	if v := os.Getenv("APM_CLICKHOUSE_PASSWORD"); v != "" {
		config.Apm.ClickHousePassword = v
	}
	if v := os.Getenv("APM_METRICS_ENDPOINT"); v != "" {
		config.Apm.MetricsEndpoint = v
		ApmMetricsEndpoint = v
	}
	if v := os.Getenv("APM_COLLECTOR_TOKEN"); v != "" {
		config.Apm.CollectorToken = v
	}
	if v := os.Getenv("APM_PROFILE_TTL_SECONDS"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			config.Apm.ProfileTTLSeconds = sec
		}
	}
	if v := os.Getenv("APM_TIMEOUT"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			config.Apm.TimeoutSeconds = sec
		}
	}

	// Webhook URLs for notifiers（支持逗号分隔多个；env 完全覆盖 yaml）
	overrideNotifier := func(client, env string) {
		v := os.Getenv(env)
		if v == "" {
			return
		}
		nc, ok := config.Notifiers[client]
		if !ok {
			return
		}
		nc.WebhookURL = ""
		nc.WebhookURLs = splitWebhookURLs(v)
		config.Notifiers[client] = nc
	}
	overrideNotifier("wechat", "WECHAT_WEBHOOK_URL")
	overrideNotifier("dingtalk", "DINGTALK_WEBHOOK_URL")
	overrideNotifier("feishu", "FEISHU_WEBHOOK_URL")
	if v := os.Getenv("CLOUD_WEBHOOK_URL"); v != "" {
		config.CloudWebhookURL = v
	}

	// PulseHub
	if v := os.Getenv("KUBEA_PULSEHUB_URL"); v != "" {
		config.PulseHub.URL = v
	}
	if v := os.Getenv("KUBEA_PULSEHUB_ENROLLMENT_KEY"); v != "" {
		config.PulseHub.EnrollmentKey = v
	}

	// Traffic Alert & Nginx SLA Alert
	if v := os.Getenv("TRAFFIC_ALERT_ENABLED"); v != "" {
		config.TrafficAlert.Enabled = v == "true"
	}
	if v := os.Getenv("NGINX_ALERT_ENABLED"); v != "" {
		config.NginxAlert.Enabled = v == "true"
	}

	// Log OOM Auto Dump
	if v := os.Getenv("LOG_OOM_AUTODUMP_ENABLED"); v != "" {
		config.LogOOMAutoDump.Enabled = v == "true"
	}
	if v := os.Getenv("LOG_OOM_AUTODUMP_MODE"); v != "" {
		config.LogOOMAutoDump.TriggerMode = v
	}
	if v := os.Getenv("LOG_OOM_AUTODUMP_EXCLUDE_APPS"); v != "" {
		config.LogOOMAutoDump.Query.ExcludeApps = trimNonEmptySlice(strings.Split(v, ","))
	}
	if v := os.Getenv("KUBEA_OOM_WEBHOOK_ENABLED"); v != "" {
		enabled := v == "true"
		config.LogOOMAutoDump.Webhook.Enabled = &enabled
	}
	if v := os.Getenv("KUBEA_OOM_ADMISSION_ADDR"); v != "" {
		config.LogOOMAutoDump.Webhook.ListenAddr = v
	} else if v := os.Getenv("KUBEA_ADMISSION_ADDR"); v != "" {
		config.LogOOMAutoDump.Webhook.ListenAddr = v
	}
	if v := os.Getenv("KUBEA_OOM_HOOK_URL"); v != "" {
		config.LogOOMAutoDump.Webhook.CallbackURL = v
	}

	// AI Agent
	if v := os.Getenv("KUBEA_AGENT_ENABLED"); v != "" {
		config.Agent.Enabled = v == "true"
	}
	if v := os.Getenv("KUBEA_AGENT_MCP_TOKEN"); v != "" {
		config.Agent.MCPToken = v
	}
	if v := os.Getenv("KUBEA_AGENT_SIDECAR_TOKEN"); v != "" {
		config.Agent.SidecarToken = v
	}
	if v := os.Getenv("KUBEA_AGENT_SIDECAR_URL"); v != "" {
		config.Agent.SidecarURL = v
	}
	if v := os.Getenv("KUBEA_PLATFORM_AUDIT_FILE"); v != "" {
		config.PlatformAuditFile = v
	}
	if v := os.Getenv("KUBEA_HOSTS_FILE"); v != "" {
		config.HostsFile = v
	}
	if v := os.Getenv("KUBEA_HOST_AUDIT_FILE"); v != "" {
		config.HostAuditFile = v
	}

}

// ShouldSendAlert 根据过滤规则判断是否应该发送告警
func (c *AppConfig) ShouldSendAlert(alertName, severity string) bool {
	if c == nil {
		return true
	}
	// 检查告警名称过滤规则
	if !c.checkAlertNameFilter(alertName) {
		return false
	}

	// 检查告警级别过滤规则
	if !c.checkSeverityFilter(severity) {
		return false
	}

	return true
}

// ShouldSendSLAAlert 判断内置 SLA 告警是否应该发送。
// 与通用 Alertmanager Webhook 转发过滤不同：
// 1) filter.alert_name.include 是面向外部 Prometheus 告警的按名白名单，不应拦截平台内置的 4 类（12 项）SLA 告警及兼容取消常量（仅显式配置在 exclude 中时屏蔽）；
// 2) 全局配置默认排除 info 以屏蔽 Prometheus Watchdog/InfoInhibitor 噪音，但 SLA P3 告警（含慢取消、4xx 及取消率，severity="info"）明确要求放行通知（仅 AI 自动诊断跳过 P3）。
func (c *AppConfig) ShouldSendSLAAlert(alertName, severity string) bool {
	if c == nil {
		return true
	}
	for _, excludePattern := range c.Filter.AlertName.Exclude {
		if matchesPattern(alertName, excludePattern) {
			return false
		}
	}
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev == "critical" || sev == "warning" || sev == "info" {
		return true
	}
	return c.checkSeverityFilter(severity)
}

// checkAlertNameFilter 检查告警名称过滤规则
func (c *AppConfig) checkAlertNameFilter(alertName string) bool {
	filter := c.Filter.AlertName

	// 如果没有配置任何过滤规则，默认通过
	if len(filter.Include) == 0 && len(filter.Exclude) == 0 {
		return true
	}

	// 检查排除规则（优先级高）
	for _, excludePattern := range filter.Exclude {
		if matchesPattern(alertName, excludePattern) {
			return false
		}
	}

	// 如果没有include规则，且没有被exclude，则通过
	if len(filter.Include) == 0 {
		return true
	}

	// 检查包含规则
	for _, includePattern := range filter.Include {
		if matchesPattern(alertName, includePattern) {
			return true
		}
	}

	// 有include规则但不匹配，则不通过
	return false
}

// checkSeverityFilter 检查告警级别过滤规则
func (c *AppConfig) checkSeverityFilter(severity string) bool {
	filter := c.Filter.Severity

	// 如果没有配置任何过滤规则，默认通过
	if len(filter.Include) == 0 && len(filter.Exclude) == 0 {
		return true
	}

	// 检查排除规则（优先级高）
	for _, excludePattern := range filter.Exclude {
		if matchesPattern(severity, excludePattern) {
			return false
		}
	}

	// 如果没有include规则，且没有被exclude，则通过
	if len(filter.Include) == 0 {
		return true
	}

	// 检查包含规则
	for _, includePattern := range filter.Include {
		if matchesPattern(severity, includePattern) {
			return true
		}
	}

	// 有include规则但不匹配，则不通过
	return false
}

// 匹配模式，支持精确匹配和通配符
func matchesPattern(value, pattern string) bool {
	// 精确匹配
	if value == pattern {
		return true
	}

	// 通配符匹配（简单的*通配符支持）
	if strings.Contains(pattern, "*") {
		return matchWildcard(value, pattern)
	}

	return false
}

// NotificationConfig 通知配置（运行时设置）
type NotificationConfig struct {
	EnabledClients []string
	Notifiers      map[string][]string // client -> webhook_urls
}

var notificationConfig *NotificationConfig

// SetNotificationConfig 设置通知配置
func SetNotificationConfig(enabledClients []string, notifiers map[string][]string) {
	notificationConfig = &NotificationConfig{
		EnabledClients: enabledClients,
		Notifiers:      notifiers,
	}
}

// GetNotificationConfig 获取通知配置
func GetNotificationConfig() *NotificationConfig {
	return notificationConfig
}

var webhookConfig = &AppConfig{}

// SetWebhookConfig 设置全局 AppConfig 引用
func SetWebhookConfig(cfg *AppConfig) {
	if cfg == nil {
		webhookConfig = &AppConfig{}
		return
	}
	webhookConfig = cfg
}

// GetWebhookConfig 获取全局 AppConfig 引用（始终返回非 nil 指针，支持单测直接覆写字段）
func GetWebhookConfig() *AppConfig {
	if webhookConfig == nil {
		webhookConfig = &AppConfig{}
	}
	return webhookConfig
}

// 简单的通配符匹配实现
func matchWildcard(value, pattern string) bool {
	// 如果模式只有*，匹配任何值
	if pattern == "*" {
		return true
	}

	// 处理前缀匹配：prefix*
	if strings.HasSuffix(pattern, "*") && !strings.Contains(pattern[:len(pattern)-1], "*") {
		prefix := pattern[:len(pattern)-1]
		return strings.HasPrefix(value, prefix)
	}

	// 处理后缀匹配：*suffix
	if strings.HasPrefix(pattern, "*") && !strings.Contains(pattern[1:], "*") {
		suffix := pattern[1:]
		return strings.HasSuffix(value, suffix)
	}

	// 处理包含匹配：*middle*
	if strings.HasPrefix(pattern, "*") && strings.HasSuffix(pattern, "*") {
		middle := pattern[1 : len(pattern)-1]
		if middle == "" {
			return true // *情况
		}
		return strings.Contains(value, middle)
	}

	// 其他复杂情况的通配符匹配（简化处理）
	parts := strings.Split(pattern, "*")
	if len(parts) <= 1 {
		return value == pattern
	}

	currentPos := 0
	for i, part := range parts {
		if part == "" {
			continue
		}

		pos := strings.Index(value[currentPos:], part)
		if pos == -1 {
			return false
		}

		// 第一部分必须从开头匹配
		if i == 0 && pos != 0 {
			return false
		}

		currentPos += pos + len(part)
	}

	// 最后一部分必须在末尾
	lastPart := parts[len(parts)-1]
	if lastPart != "" && !strings.HasSuffix(value, lastPart) {
		return false
	}

	return true
}
