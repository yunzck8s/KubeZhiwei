package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultMarketS3Bucket 应用市场专用对象存储桶默认名称（独立于 heap-dumps，不设置生命周期过期规则）
	DefaultMarketS3Bucket = "kubea-app-market"
	// DefaultHostEtcHostsPath 容器挂载宿主机 /etc/hosts 映射文件默认路径，用于解析内网 Harbor 域名
	DefaultHostEtcHostsPath = "/etc/kubea-host-hosts"
	// DefaultHarborUser 内置默认 Harbor 登录用户名
	DefaultHarborUser = "admin"
	// DefaultHarborPassword 不内置默认密码，需在页面或配置中提供
	DefaultHarborPassword = ""

	// DefaultMarketMaxSingleUploadBytes 单次直传离线包体积上限（512 MiB）
	DefaultMarketMaxSingleUploadBytes int64 = 512 << 20
	// DefaultMarketMaxBundleUncompressedBytes 离线包/镜像归档解压总大小上限（16 GiB）
	DefaultMarketMaxBundleUncompressedBytes int64 = 16 << 30
	// DefaultMarketMaxBundleFileCount 离线包归档允许包含的最大条目数量
	DefaultMarketMaxBundleFileCount = 16384
	// DefaultMarketMaxChartUncompressedBytes 单个 Helm Chart (.tgz) 解压大小上限（128 MiB）
	DefaultMarketMaxChartUncompressedBytes int64 = 128 << 20
	// DefaultMarketUploadSessionTTL 分片上传会话默认过期时间
	DefaultMarketUploadSessionTTL = 24 * time.Hour
	// DefaultMarketUploadCleanupInterval 过期分片与孤儿对象周期清理间隔
	DefaultMarketUploadCleanupInterval = 30 * time.Minute
	// DefaultMarketReleaseTaskStaleTTL 发布任务心跳超时回收阈值
	DefaultMarketReleaseTaskStaleTTL = 10 * time.Minute
	// DefaultMarketImageRetentionDays 离线镜像归档（tar）默认保留天数（7 天，0 表示永久保留）
	DefaultMarketImageRetentionDays = 7
	// DefaultMarketRawBundleRetentionHours 已解析离线包原始压缩包默认保留小时数（24 小时）
	DefaultMarketRawBundleRetentionHours = 24
	// DefaultMarketStorageGCIntervalHours 应用市场对象存储垃圾回收周期（6 小时）
	DefaultMarketStorageGCIntervalHours = 6
	// DefaultMarketStorageQuotaWarnGiB 应用市场对象存储容量告警阈值（15 GiB）
	DefaultMarketStorageQuotaWarnGiB = 15
)

var (
	// MarketS3Bucket 应用市场对象存储桶名称（可通过 KUBEA_MARKET_S3_BUCKET 环境变量或运行时覆盖）
	MarketS3Bucket = getEnv("KUBEA_MARKET_S3_BUCKET", DefaultMarketS3Bucket)
	// HostEtcHostsPath 宿主机 hosts 文件映射路径（可通过 KUBEA_HOST_ETC_HOSTS_PATH 环境变量或运行时覆盖）
	HostEtcHostsPath = getEnv("KUBEA_HOST_ETC_HOSTS_PATH", DefaultHostEtcHostsPath)
)

// MarketConfig 应用市场运行时配置结构（支持 YAML/环境变量解析与脱敏序列化）
type MarketConfig struct {
	S3Bucket         string `yaml:"s3_bucket" json:"s3_bucket"`
	HostEtcHostsPath string `yaml:"host_etc_hosts_path" json:"host_etc_hosts_path"`
	HarborUser       string `yaml:"harbor_user" json:"harbor_user,omitempty"`
	HarborPassword   string `yaml:"harbor_password" json:"-"`
}

// EffectiveMarketS3Bucket 返回生效的应用市场对象存储桶名称（优先 KUBEA_MARKET_S3_BUCKET，其次 MarketS3Bucket，默认 kubea-app-market）
func EffectiveMarketS3Bucket() string {
	if v := strings.TrimSpace(os.Getenv("KUBEA_MARKET_S3_BUCKET")); v != "" {
		return v
	}
	if v := strings.TrimSpace(MarketS3Bucket); v != "" {
		return v
	}
	return DefaultMarketS3Bucket
}

// EffectiveHostEtcHostsPath 返回生效的宿主机 hosts 映射文件路径（优先 KUBEA_HOST_ETC_HOSTS_PATH，其次 HostEtcHostsPath，默认 /etc/kubea-host-hosts）
func EffectiveHostEtcHostsPath() string {
	if v := strings.TrimSpace(os.Getenv("KUBEA_HOST_ETC_HOSTS_PATH")); v != "" {
		return v
	}
	if v := strings.TrimSpace(HostEtcHostsPath); v != "" {
		return v
	}
	return DefaultHostEtcHostsPath
}

// EffectiveMarketUploadCleanupInterval 返回过期分片上传清理周期（优先读取 KUBEA_MARKET_UPLOAD_CLEANUP_INTERVAL，默认 30m）
func EffectiveMarketUploadCleanupInterval() time.Duration {
	if v := strings.TrimSpace(os.Getenv("KUBEA_MARKET_UPLOAD_CLEANUP_INTERVAL")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= time.Minute {
			return d
		}
	}
	return DefaultMarketUploadCleanupInterval
}

// EffectiveMarketMaxBundleUncompressedBytes 返回离线包解压字节上限（优先读取 KUBEA_MARKET_MAX_BUNDLE_BYTES，默认 16 GiB）
func EffectiveMarketMaxBundleUncompressedBytes() int64 {
	if v := strings.TrimSpace(os.Getenv("KUBEA_MARKET_MAX_BUNDLE_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= (1<<20) {
			return n
		}
	}
	return DefaultMarketMaxBundleUncompressedBytes
}

func readClampedMarketEnvInt(envKey string, fallback, minVal, maxVal int) int {
	v := strings.TrimSpace(os.Getenv(envKey))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

// EffectiveMarketImageRetentionDays 返回生效的离线镜像归档保留天数（优先读取 KUBEA_MARKET_IMAGE_RETENTION_DAYS；0 表示永久保留，负值钳位至 0，超过 3650 钳位至 3650，未配置或非法时返回 7）
func EffectiveMarketImageRetentionDays() int {
	return readClampedMarketEnvInt("KUBEA_MARKET_IMAGE_RETENTION_DAYS", DefaultMarketImageRetentionDays, 0, 3650)
}

// EffectiveMarketRawBundleRetentionHours 返回已解析离线包原始压缩包保留小时数（优先读取 KUBEA_MARKET_RAW_BUNDLE_RETENTION_HOURS，默认 24）
func EffectiveMarketRawBundleRetentionHours() int {
	return readClampedMarketEnvInt("KUBEA_MARKET_RAW_BUNDLE_RETENTION_HOURS", DefaultMarketRawBundleRetentionHours, 0, 8760)
}

// EffectiveMarketStorageGCIntervalHours 返回对象存储垃圾回收定时间隔小时数（优先读取 KUBEA_MARKET_STORAGE_GC_INTERVAL_HOURS，默认 6）
func EffectiveMarketStorageGCIntervalHours() int {
	return readClampedMarketEnvInt("KUBEA_MARKET_STORAGE_GC_INTERVAL_HOURS", DefaultMarketStorageGCIntervalHours, 1, 720)
}

// EffectiveMarketStorageQuotaWarnGiB 返回应用市场对象存储容量告警阈值 GiB（优先读取 KUBEA_MARKET_STORAGE_QUOTA_WARN_GIB，默认 15）
func EffectiveMarketStorageQuotaWarnGiB() int {
	return readClampedMarketEnvInt("KUBEA_MARKET_STORAGE_QUOTA_WARN_GIB", DefaultMarketStorageQuotaWarnGiB, 0, 102400)
}

// ResolveHarborCredentials 解析默认 Harbor 仓库认证凭据（优先读取 KUBEA_HARBOR_USER / KUBEA_HARBOR_PASSWORD，未配置时回退内置默认值）
func ResolveHarborCredentials() (username, password string) {
	username = strings.TrimSpace(os.Getenv("KUBEA_HARBOR_USER"))
	if username == "" {
		username = DefaultHarborUser
	}
	password = os.Getenv("KUBEA_HARBOR_PASSWORD")
	if password == "" {
		password = DefaultHarborPassword
	}
	return username, password
}

// Nacos 配置导入的默认值；密码不内置。
const (
	DefaultNacosGroup    = "DEFAULT_GROUP"
	DefaultNacosUsername = "nacos"
)

// DefaultNacosServers 返回默认 Nacos 服务地址列表。
func DefaultNacosServers() []string {
	return []string{"nacos.nacos.svc.cluster.local:8848"}
}
