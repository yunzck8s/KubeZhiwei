package service

import (
	"sort"
	"strings"
	"sync"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	nginxProxyChartName          = "nginx-proxy"
	nginxGatewayManagedBeginLine = "# >>> kubea-managed:begin v1"
	nginxGatewayManagedEndLine   = "# <<< kubea-managed:end"
)

var (
	nginxGatewayMu sync.Mutex
	// NginxGateway Nginx 网关配置与证书编排全局单例。
	NginxGateway = NewNginxGatewayService()
)

// NginxGatewayService 封装 nginx-proxy Helm Release 发现、编解码、预检沙箱与生命周期操作。
type NginxGatewayService struct {
	execHook func(ctx interface{}, cluster, namespace, podName, containerName string, tarPayload []byte, command []string) (string, string, error)
}

// NewNginxGatewayService 构造 NginxGatewayService 实例。
func NewNginxGatewayService() *NginxGatewayService { return &NginxGatewayService{} }

// SetNginxGatewayForTest 替换全局 NginxGateway 单例并返回恢复函数。
func SetNginxGatewayForTest(s *NginxGatewayService) func() {
	nginxGatewayMu.Lock()
	prev := NginxGateway
	NginxGateway = s
	nginxGatewayMu.Unlock()
	return func() { nginxGatewayMu.Lock(); NginxGateway = prev; nginxGatewayMu.Unlock() }
}

// FlexString 兼容 JSON 字符串与数字输入（如 worker.processes 支持 "auto" 或 2）。
type FlexString string

// NginxGatewayInstanceSummary 集群中发现的 nginx-proxy 实例摘要。
type NginxGatewayInstanceSummary struct {
	Cluster           string              `json:"cluster"`
	Namespace         string              `json:"namespace"`
	ReleaseName       string              `json:"release_name"`
	Chart             string              `json:"chart"`
	ChartVersion      string              `json:"chart_version"`
	AppVersion        string              `json:"app_version"`
	Revision          int                 `json:"revision"`
	Status            string              `json:"status"`
	Updated           string              `json:"updated"`
	DaemonSetName     string              `json:"daemonset_name"`
	DesiredPods       int32               `json:"desired_pods"`
	ReadyPods         int32               `json:"ready_pods"`
	AvailablePods     int32               `json:"available_pods"`
	AutoReloadEnabled bool                `json:"auto_reload_enabled"`
	ServiceType       string              `json:"service_type"`
	HealthPort        int                 `json:"health_port"`
	SiteCount         int                 `json:"site_count"`
	UpstreamCount     int                 `json:"upstream_count"`
	TLSSyncStatus     *NginxTLSSyncStatus `json:"tls_sync_status,omitempty"`
	Image             string              `json:"image,omitempty"`
	Warnings          []string            `json:"warnings"`
}

// NginxSiteEndpointPort 站点 HTTP/HTTPS 监听与证书绑定配置。
type NginxSiteEndpointPort struct {
	Enabled    bool   `json:"enabled"`
	Port       int    `json:"port"`
	NodePort   int    `json:"node_port,omitempty"`
	SecretName string `json:"secret_name,omitempty"`
}

// NginxLocationRule 结构化 Location 路由规则。
type NginxLocationRule struct {
	ID                  string            `json:"id,omitempty"`
	Path                string            `json:"path"`
	Modifier            string            `json:"modifier"`
	TargetType          string            `json:"target_type"`
	UpstreamName        string            `json:"upstream_name,omitempty"`
	ProxyURL            string            `json:"proxy_url,omitempty"`
	ReturnCode          int               `json:"return_code,omitempty"`
	ReturnBody          string            `json:"return_body,omitempty"`
	ProxyPassPath       string            `json:"proxy_pass_path,omitempty"`
	ProxySetHeaders     map[string]string `json:"proxy_set_headers,omitempty"`
	ClientMaxBodySize   string            `json:"client_max_body_size,omitempty"`
	ProxyReadTimeout    string            `json:"proxy_read_timeout,omitempty"`
	ProxyConnectTimeout string            `json:"proxy_connect_timeout,omitempty"`
	ProxySendTimeout    string            `json:"proxy_send_timeout,omitempty"`
	WebSocket           bool              `json:"websocket,omitempty"`
	Buffering           *bool             `json:"buffering,omitempty"`
	ExtraDirectives     string            `json:"extra_directives,omitempty"`
}

// NginxSiteConfig 站点配置（对应 nginx-proxy values.sites.<name> 与受管 extraConfig 块）。
type NginxSiteConfig struct {
	Name                  string                `json:"name"`
	Enabled               bool                  `json:"enabled"`
	DefaultLocations      bool                  `json:"default_locations"`
	ServerNames           []string              `json:"server_names,omitempty"`
	HTTP                  NginxSiteEndpointPort `json:"http"`
	HTTPS                 NginxSiteEndpointPort `json:"https"`
	ForceHTTPSRedirect    bool                  `json:"force_https_redirect,omitempty"`
	HSTSEnabled           bool                  `json:"hsts_enabled,omitempty"`
	HSTSMaxAge            int                   `json:"hsts_max_age,omitempty"`
	HSTSIncludeSubdomains bool                  `json:"hsts_include_subdomains,omitempty"`
	Locations             []NginxLocationRule   `json:"locations"`
	CustomExtraConfig     string                `json:"custom_extra_config,omitempty"`
	RawExtraConfig        string                `json:"raw_extra_config,omitempty"`
	ManagedBlockDrifted   bool                  `json:"managed_block_drifted,omitempty"`
}

// NginxUpstreamKeepalive Upstream Keepalive 参数。
type NginxUpstreamKeepalive struct {
	Connections int    `json:"connections"`
	Requests    int    `json:"requests,omitempty"`
	Timeout     string `json:"timeout,omitempty"`
}

// NginxUpstreamConfig Upstream 后端服务配置。
type NginxUpstreamConfig struct {
	Name        string                  `json:"name"`
	Service     string                  `json:"service"`
	Namespace   string                  `json:"namespace"`
	Port        int                     `json:"port"`
	Selector    string                  `json:"selector,omitempty"`
	ZoneSize    string                  `json:"zone_size,omitempty"`
	LBMethod    string                  `json:"lb_method,omitempty"`
	MaxFails    int                     `json:"max_fails,omitempty"`
	FailTimeout string                  `json:"fail_timeout,omitempty"`
	Keepalive   *NginxUpstreamKeepalive `json:"keepalive,omitempty"`
}

// NginxGlobalParams 全局运行参数（覆盖 Worker/Client/Proxy/Gzip/SSL/Cache/Log/DNS/Otel/UpstreamDefaults/Resources）。
type NginxGlobalParams struct {
	HealthPort  int    `json:"health_port"`
	ServiceType string `json:"service_type"`
	Worker      struct {
		Processes       FlexString `json:"processes,omitempty"`
		Connections     int        `json:"connections,omitempty"`
		RlimitNofile    int        `json:"rlimit_nofile,omitempty"`
		ShutdownTimeout string     `json:"shutdown_timeout,omitempty"`
	} `json:"worker"`
	Client struct {
		MaxBodySize              string `json:"max_body_size,omitempty"`
		HeaderBufferSize         string `json:"header_buffer_size,omitempty"`
		LargeClientHeaderBuffers string `json:"large_client_header_buffers,omitempty"`
		BodyTimeout              string `json:"body_timeout,omitempty"`
		HeaderTimeout            string `json:"header_timeout,omitempty"`
		KeepaliveTimeout         string `json:"keepalive_timeout,omitempty"`
		KeepaliveRequests        int    `json:"keepalive_requests,omitempty"`
	} `json:"client"`
	Proxy struct {
		ConnectTimeout  string `json:"connect_timeout,omitempty"`
		SendTimeout     string `json:"send_timeout,omitempty"`
		ReadTimeout     string `json:"read_timeout,omitempty"`
		Buffering       *bool  `json:"buffering,omitempty"`
		BufferSize      string `json:"buffer_size,omitempty"`
		Buffers         string `json:"buffers,omitempty"`
		BusyBuffersSize string `json:"busy_buffers_size,omitempty"`
		NextUpstream    string `json:"next_upstream,omitempty"`
	} `json:"proxy"`
	Gzip struct {
		Enabled   bool   `json:"enabled"`
		MinLength int    `json:"min_length,omitempty"`
		CompLevel int    `json:"comp_level,omitempty"`
		Types     string `json:"types,omitempty"`
	} `json:"gzip"`
	SSL struct {
		Protocols           string `json:"protocols,omitempty"`
		Ciphers             string `json:"ciphers,omitempty"`
		PreferServerCiphers bool   `json:"prefer_server_ciphers,omitempty"`
		SessionCache        string `json:"session_cache,omitempty"`
		SessionTimeout      string `json:"session_timeout,omitempty"`
		SessionTickets      bool   `json:"session_tickets,omitempty"`
	} `json:"ssl"`
	OpenFileCache struct {
		Enabled  bool   `json:"enabled"`
		Max      int    `json:"max,omitempty"`
		Inactive string `json:"inactive,omitempty"`
		Valid    string `json:"valid,omitempty"`
		MinUses  int    `json:"min_uses,omitempty"`
		Errors   bool   `json:"errors,omitempty"`
	} `json:"open_file_cache"`
	AccessLog struct {
		Enabled bool   `json:"enabled"`
		Format  string `json:"format,omitempty"`
		Path    string `json:"path,omitempty"`
	} `json:"access_log"`
	ErrorLog struct {
		Level string `json:"level,omitempty"`
		Path  string `json:"path,omitempty"`
	} `json:"error_log"`
	Resolver struct {
		Enabled   bool     `json:"enabled"`
		Addresses []string `json:"addresses,omitempty"`
		Valid     string   `json:"valid,omitempty"`
		Timeout   string   `json:"timeout,omitempty"`
		IPv6      bool     `json:"ipv6,omitempty"`
	} `json:"resolver"`
	Otel struct {
		Enabled     bool    `json:"enabled"`
		Endpoint    string  `json:"endpoint,omitempty"`
		ServiceName string  `json:"service_name,omitempty"`
		Ratio       float64 `json:"ratio,omitempty"`
	} `json:"otel"`
	UpstreamDefaults struct {
		ZoneSize             string `json:"zone_size,omitempty"`
		MaxFails             int    `json:"max_fails,omitempty"`
		FailTimeout          string `json:"fail_timeout,omitempty"`
		KeepaliveConnections int    `json:"keepalive_connections,omitempty"`
		KeepaliveRequests    int    `json:"keepalive_requests,omitempty"`
		KeepaliveTimeout     string `json:"keepalive_timeout,omitempty"`
	} `json:"upstream_defaults"`
	ResourcesNginx struct {
		RequestsCPU    string `json:"requests_cpu,omitempty"`
		RequestsMemory string `json:"requests_memory,omitempty"`
		LimitsCPU      string `json:"limits_cpu,omitempty"`
		LimitsMemory   string `json:"limits_memory,omitempty"`
	} `json:"resources_nginx"`
	ExtraHTTPConfig string `json:"extra_http_config,omitempty"`
}

// NginxGatewayConfigSpec Nginx 网关结构化配置模型。
type NginxGatewayConfigSpec struct {
	Sites     []NginxSiteConfig     `json:"sites"`
	Upstreams []NginxUpstreamConfig `json:"upstreams"`
	Params    NginxGlobalParams     `json:"params"`
}

// NginxGatewayDetail 单个 nginx-proxy 实例完整详情与实时渲染配置。
type NginxGatewayDetail struct {
	Summary                       NginxGatewayInstanceSummary            `json:"summary"`
	Config                        NginxGatewayConfigSpec                 `json:"config"`
	ValuesYAML                    string                                 `json:"values_yaml"`
	DefaultValuesYAML             string                                 `json:"default_values_yaml,omitempty"`
	RenderedNginxConf             string                                 `json:"rendered_nginx_conf"`
	RenderedDefaultConf           string                                 `json:"rendered_default_conf"`
	RenderedManifest              string                                 `json:"rendered_manifest,omitempty"`
	TLSSyncStatus                 NginxTLSSyncStatus                     `json:"tls_sync_status"`
	DriftWarnings                 []string                               `json:"drift_warnings"`
	CanWrite                      bool                                   `json:"can_write"`
	ChartDefaultLocations         map[string][]NginxChartDefaultLocation `json:"chart_default_locations"`
	ChartDefaultLocationsError    string                                 `json:"chart_default_locations_error,omitempty"`
	ChartDefaultLocationsWarnings []string                               `json:"chart_default_locations_warnings,omitempty"`
}

// NginxPreflightItem 预检或沙箱校验单项结果。
type NginxPreflightItem struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Message  string `json:"message"`
	Category string `json:"category,omitempty"`
}

// NginxGatewayPreviewRequest 变更 Dry-Run 预览与预检请求。
type NginxGatewayPreviewRequest struct {
	Cluster          string                  `json:"cluster"`
	Namespace        string                  `json:"namespace"`
	ReleaseName      string                  `json:"release_name"`
	Mode             string                  `json:"mode"`
	Config           *NginxGatewayConfigSpec `json:"config,omitempty"`
	ValuesYAML       string                  `json:"values_yaml,omitempty"`
	ExpectedRevision int                     `json:"expected_revision,omitempty"`
	SkipSandboxTest  bool                    `json:"skip_sandbox_test,omitempty"`
	Principal        *store.Principal        `json:"-"`
}

// NginxGatewayPreviewResponse Dry-Run 预览、配置 Diff 与沙箱预检结果。
type NginxGatewayPreviewResponse struct {
	ValuesDiff          string               `json:"values_diff"`
	NginxConfDiff       string               `json:"nginx_conf_diff"`
	DefaultConfDiff     string               `json:"default_conf_diff"`
	ManifestDiff        string               `json:"manifest_diff,omitempty"`
	EffectiveValuesYAML string               `json:"effective_values_yaml"`
	RenderedNginxConf   string               `json:"rendered_nginx_conf,omitempty"`
	RenderedDefaultConf string               `json:"rendered_default_conf,omitempty"`
	PreflightChecks     []NginxPreflightItem `json:"preflight_checks"`
	DriftWarnings       []string             `json:"drift_warnings"`
	SandboxNginxTest    *NginxPreflightItem  `json:"sandbox_nginx_test,omitempty"`
	CanApply            bool                 `json:"can_apply"`
}

// NginxGatewayApplyRequest 提交应用配置请求。
type NginxGatewayApplyRequest struct {
	Cluster          string                  `json:"cluster"`
	Namespace        string                  `json:"namespace"`
	ReleaseName      string                  `json:"release_name"`
	Mode             string                  `json:"mode"`
	Config           *NginxGatewayConfigSpec `json:"config,omitempty"`
	ValuesYAML       string                  `json:"values_yaml,omitempty"`
	ExpectedRevision int                     `json:"expected_revision,omitempty"`
	ReloadDaemonSet  bool                    `json:"reload_daemonset,omitempty"`
	SkipSandboxTest  bool                    `json:"skip_sandbox_test,omitempty"`
	Principal        *store.Principal        `json:"-"`
}

// NginxGatewayApplyResponse 应用或回滚执行结果。
type NginxGatewayApplyResponse struct {
	Revision int      `json:"revision"`
	Status   string   `json:"status"`
	Reloaded bool     `json:"reloaded"`
	Warnings []string `json:"warnings"`
}

// NginxGatewayRollbackRequest 版本回滚请求。
type NginxGatewayRollbackRequest struct {
	Cluster          string           `json:"cluster"`
	Namespace        string           `json:"namespace"`
	ReleaseName      string           `json:"release_name"`
	Revision         int              `json:"revision"`
	ExpectedRevision int              `json:"expected_revision,omitempty"`
	Principal        *store.Principal `json:"-"`
}

// NginxGatewayReloadResponse 滚动重启 DaemonSet 结果。
type NginxGatewayReloadResponse struct {
	RestartedAt    string `json:"restarted_at"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	DaemonSetName  string `json:"daemonset_name,omitempty"`
}

// CollectSiteCertBindings 提取站点引用的 TLS Secret 到绑定明细的映射；onlyActive 为 true 时仅保留已启用站点与 HTTPS 的绑定。
func CollectSiteCertBindings(namespace, releaseName string, sites []NginxSiteConfig, onlyActive bool) map[string][]NginxCertSiteBinding {
	out := make(map[string][]NginxCertSiteBinding)
	for _, s := range sites {
		if onlyActive && (!s.Enabled || !s.HTTPS.Enabled) {
			continue
		}
		sn := strings.TrimSpace(s.HTTPS.SecretName)
		if sn == "" {
			continue
		}
		out[sn] = append(out[sn], NginxCertSiteBinding{
			ReleaseName: releaseName, Namespace: namespace, SiteName: s.Name, Port: s.HTTPS.Port, NodePort: s.HTTPS.NodePort,
		})
	}
	for k := range out {
		sort.Slice(out[k], func(i, j int) bool { return out[k][i].SiteName < out[k][j].SiteName })
	}
	return out
}

// ExtractBoundSecretNames 从站点绑定映射中返回有序去重的 Secret 名称列表。
func ExtractBoundSecretNames(bindings map[string][]NginxCertSiteBinding) []string {
	out := make([]string, 0, len(bindings))
	for k := range bindings {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
