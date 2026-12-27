package service

import (
	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	// NginxTLSAutoReloadAnnotation 控制后台 cert-manager 证书轮换监听器是否自动触发滚动重载（"false" 关闭）
	NginxTLSAutoReloadAnnotation = "kubea.io/tls-auto-reload"
	// NginxTLSFingerprintAnnotation 写入 DaemonSet Pod 模板注解以触发零中断滚动更新
	NginxTLSFingerprintAnnotation = "kubea.io/tls-fingerprint"
	// NginxTLSObservedFingerprintAnnotation 写入 DaemonSet 顶层注解以记录当前运行态已观测的证书指纹
	NginxTLSObservedFingerprintAnnotation = "kubea.io/tls-observed-fingerprint"
)

// NginxCertStatus 证书状态枚举
const (
	NginxCertStatusValid        = "valid"
	NginxCertStatusExpiringSoon = "expiring_soon"
	NginxCertStatusCritical     = "critical"
	NginxCertStatusExpired      = "expired"
	NginxCertStatusInvalid      = "invalid"
	NginxCertStatusIssuing      = "issuing"
)

// NginxCertUpsertMode 证书创建/替换模式
const (
	NginxCertModeUpload      = "upload"
	NginxCertModeSelfSigned  = "self_signed"
	NginxCertModeCertManager = "cert_manager"
)

// NginxCertX509Info 从 tls.crt 解析出的 X.509 公钥证书元数据（严禁包含私钥字段）
type NginxCertX509Info struct {
	SubjectCN         string   `json:"subject_cn"`
	DNSNames          []string `json:"dns_names"`
	IPSANs            []string `json:"ip_sans"`
	IssuerCN          string   `json:"issuer_cn"`
	IssuerOrg         []string `json:"issuer_org,omitempty"`
	SerialNumber      string   `json:"serial_number"`
	SHA256Fingerprint string   `json:"sha256_fingerprint"`
	KeyAlgorithm      string   `json:"key_algorithm"`
	KeyBits           int      `json:"key_bits"`
	NotBefore         string   `json:"not_before"`
	NotAfter          string   `json:"not_after"`
	DaysRemaining     int      `json:"days_remaining"`
	Status            string   `json:"status"`
	ChainLength       int      `json:"chain_length"`
	IsSelfSigned      bool     `json:"is_self_signed,omitempty"`
}

// NginxCertSiteBinding 证书与 Nginx 网关站点的绑定关系
type NginxCertSiteBinding struct {
	ReleaseName string `json:"release_name"`
	Namespace   string `json:"namespace"`
	SiteName    string `json:"site_name"`
	Port        int    `json:"port,omitempty"`
	NodePort    int    `json:"node_port,omitempty"`
}

// NginxCertSummary TLS 证书列表项摘要（合并 Secret 与 cert-manager Certificate CR，绝不含 tls.key）
type NginxCertSummary struct {
	SecretName      string                 `json:"secret_name"`
	Namespace       string                 `json:"namespace"`
	Cluster         string                 `json:"cluster,omitempty"`
	Exists          bool                   `json:"exists"`
	Source          string                 `json:"source"` // "cert_manager" | "manual"
	AutoRenew       bool                   `json:"auto_renew"`
	CertManagerName string                 `json:"cert_manager_name,omitempty"`
	IssuerName      string                 `json:"issuer_name,omitempty"`
	IssuerKind      string                 `json:"issuer_kind,omitempty"`
	RenewBefore     string                 `json:"renew_before,omitempty"`
	RenewalTime     string                 `json:"renewal_time,omitempty"`
	Ready           *bool                  `json:"ready,omitempty"`
	ReadyMessage    string                 `json:"ready_message,omitempty"`
	X509            *NginxCertX509Info     `json:"x509"`
	Status          string                 `json:"status"`
	BoundSites      []NginxCertSiteBinding `json:"bound_sites"`
	ReloadPending   bool                   `json:"reload_pending"`
	UpdatedAt       string                 `json:"updated_at,omitempty"`
	ValidationError string                 `json:"validation_error,omitempty"`
}

// NginxCertListResp 证书列表响应
type NginxCertListResp struct {
	Items                []NginxCertSummary `json:"items"`
	CertManagerInstalled bool               `json:"cert_manager_installed"`
	Scope                string             `json:"scope"`
	Total                int                `json:"total"`
}

// NginxCertIssuerOption cert-manager Issuer / ClusterIssuer 下拉选项
type NginxCertIssuerOption struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "ClusterIssuer" | "Issuer"
	Namespace  string `json:"namespace,omitempty"`
	Ready      bool   `json:"ready"`
	Message    string `json:"message,omitempty"`
	IssuerType string `json:"issuer_type,omitempty"`
}

// NginxCertIssuersResp cert-manager 发行者列表响应
type NginxCertIssuersResp struct {
	CertManagerInstalled bool                    `json:"cert_manager_installed"`
	Items                []NginxCertIssuerOption `json:"items"`
}

// NginxCertUpsertRequest 创建或替换 TLS 证书请求
type NginxCertUpsertRequest struct {
	Cluster         string   `json:"cluster"`
	Namespace       string   `json:"namespace"`
	SecretName      string   `json:"secret_name"`
	Mode            string   `json:"mode"` // "upload" | "self_signed" | "cert_manager"
	CertPEM         string   `json:"cert_pem"`
	KeyPEM          string   `json:"key_pem"`
	CommonName      string   `json:"common_name"`
	DNSNames        []string `json:"dns_names"`
	IPSANs          []string `json:"ip_sans"`
	IPAddresses     []string `json:"ip_addresses,omitempty"`
	ValidityDays    int      `json:"validity_days"`
	CertManagerName string   `json:"cert_manager_name"`
	CertName        string   `json:"cert_name,omitempty"`
	IssuerName      string   `json:"issuer_name"`
	IssuerKind      string   `json:"issuer_kind"`
	Duration        string   `json:"duration"`
	RenewBefore     string   `json:"renew_before"`
	ReloadAfter     bool     `json:"reload_after"`

	Principal *store.Principal `json:"-"`
}

// NginxCertUpsertResponse 创建或替换 TLS 证书响应（严禁返回私钥）
type NginxCertUpsertResponse struct {
	SecretName       string            `json:"secret_name"`
	Namespace        string            `json:"namespace"`
	Mode             string            `json:"mode"`
	CertManagerName  string            `json:"cert_manager_name,omitempty"`
	ReloadedReleases []string          `json:"reloaded_releases"`
	ReloadErrors     []string          `json:"reload_errors,omitempty"`
	Cert             *NginxCertSummary `json:"cert,omitempty"`
}

// NginxTLSSyncStatus 网关实例关联证书与 DaemonSet 运行态指纹同步状态
type NginxTLSSyncStatus struct {
	InSync              bool     `json:"in_sync"`
	ReloadPending       bool     `json:"reload_pending"`
	AutoReloadEnabled   bool     `json:"auto_reload_enabled"`
	ObservedFingerprint string   `json:"observed_fingerprint,omitempty"`
	CurrentFingerprint  string   `json:"current_fingerprint,omitempty"`
	PendingSecrets      []string `json:"pending_secrets,omitempty"`
	Message             string   `json:"message,omitempty"`
}
