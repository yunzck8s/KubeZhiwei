package config

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

// MinIOConfig S3 兼容对象存储（RustFS / MinIO / 外部 S3）连接配置
type MinIOConfig struct {
	Endpoint         string `json:"endpoint"`                    // S3 服务地址，如 "kubea-rustfs:9000"
	ExternalEndpoint string `json:"external_endpoint,omitempty"` // 可选：外网可访问的预签名 URL 替换地址
	AccessKeyID      string `json:"access_key_id"`               // Access Key
	SecretAccessKey  string `json:"secret_access_key"`           // Secret Key
	BucketName       string `json:"bucket_name"`                 // 存储桶名称
	UseSSL           bool   `json:"use_ssl"`                     // 是否使用 SSL
	Region           string `json:"region"`                      // 区域，可选
}

// DumpConfig Dump功能配置
type DumpConfig struct {
	MinIO              MinIOConfig `json:"minio"`
	DumpPath           string      `json:"dump_path"`           // 容器内dump路径，默认 /dumps
	EnableAutoUpload   bool        `json:"enable_auto_upload"`  // 是否启用自动上传
	EnableNotification bool        `json:"enable_notification"` // 是否启用告警通知
	RetentionDays      int         `json:"retention_days"`      // dump文件保留天数
}

var (
	dumpConfig          *DumpConfig
	baseDumpYamlConfig  *DumpYamlConfig
	dumpConfigMu        sync.RWMutex
	dumpConfigLoadHook  func() (*DumpConfig, bool)
	dumpConfigWriteHook func(*DumpConfig)
)

// RegisterDumpConfigHooks 注册 HA KV 配置加载与变更持久化回调（由 service 包在 init 中注入，避免循环依赖）
func RegisterDumpConfigHooks(onLoad func() (*DumpConfig, bool), onUpdate func(*DumpConfig)) {
	dumpConfigMu.Lock()
	dumpConfigLoadHook = onLoad
	dumpConfigWriteHook = onUpdate
	dumpConfigMu.Unlock()
}

// GetBaseDumpYamlConfig 返回最近一次 InitDumpConfigFromYaml 保存的静态 YAML 基线副本
func GetBaseDumpYamlConfig() *DumpYamlConfig {
	dumpConfigMu.RLock()
	defer dumpConfigMu.RUnlock()
	if baseDumpYamlConfig == nil {
		return nil
	}
	cp := *baseDumpYamlConfig
	return &cp
}

// ApplyDumpConfigFromStore 用外部持久化配置刷新内存态而不触发写回回调（供 HA 启动恢复与 Pub/Sub 热重载使用）
func ApplyDumpConfigFromStore(cfg *DumpConfig) {
	dumpConfigMu.Lock()
	defer dumpConfigMu.Unlock()
	if cfg == nil {
		dumpConfig = nil
		return
	}
	cp := *cfg
	dumpConfig = &cp
}

// ApplyObjectStorageEnvOverrides 应用对象存储环境变量覆盖（KUBEA_S3_* 优先，向后兼容 MINIO_*）
func ApplyObjectStorageEnvOverrides(m *MinIOYamlConfig) {
	if m == nil {
		return
	}
	setStr := func(dst *string, keys ...string) {
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				*dst = v
			}
		}
	}
	setStr(&m.Endpoint, "MINIO_ENDPOINT", "KUBEA_S3_ENDPOINT")
	setStr(&m.ExternalEndpoint, "MINIO_EXTERNAL_ENDPOINT", "KUBEA_S3_EXTERNAL_ENDPOINT")
	setStr(&m.AccessKey, "MINIO_ACCESS_KEY", "KUBEA_S3_ACCESS_KEY")
	for _, k := range []string{"MINIO_SECRET_KEY", "KUBEA_S3_SECRET_KEY"} {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			m.SecretKey = v
		}
	}
	setStr(&m.BucketName, "MINIO_BUCKET_NAME", "KUBEA_S3_BUCKET_NAME")
	setStr(&m.Region, "MINIO_REGION", "KUBEA_S3_REGION")
	for _, k := range []string{"MINIO_USE_SSL", "KUBEA_S3_USE_SSL"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if b, err := strconv.ParseBool(strings.ToLower(v)); err == nil {
				m.UseSSL = b
			}
		}
	}
}

// InitDumpConfigFromYaml 从YAML配置初始化Dump配置（未显式配置连接信息与凭据时保持未启用，不注入默认口令）
func InitDumpConfigFromYaml(yamlConfig *DumpYamlConfig) {
	dumpConfigMu.Lock()
	if yamlConfig == nil {
		yamlConfig = &DumpYamlConfig{}
	}
	baseCopy := *yamlConfig
	baseDumpYamlConfig = &baseCopy

	dumpConfig = &DumpConfig{
		MinIO: MinIOConfig{
			Endpoint:         strings.TrimSpace(yamlConfig.MinIO.Endpoint),
			ExternalEndpoint: strings.TrimSpace(yamlConfig.MinIO.ExternalEndpoint),
			AccessKeyID:      strings.TrimSpace(yamlConfig.MinIO.AccessKey),
			SecretAccessKey:  yamlConfig.MinIO.SecretKey,
			BucketName:       strings.TrimSpace(yamlConfig.MinIO.BucketName),
			UseSSL:           yamlConfig.MinIO.UseSSL,
			Region:           strings.TrimSpace(yamlConfig.MinIO.Region),
		},
		DumpPath:           yamlConfig.DumpPath,
		EnableAutoUpload:   yamlConfig.EnableAutoUpload,
		EnableNotification: yamlConfig.EnableNotification,
		RetentionDays:      yamlConfig.RetentionDays,
	}

	if dumpConfig.DumpPath == "" {
		dumpConfig.DumpPath = "/dumps"
	}
	if dumpConfig.RetentionDays == 0 {
		dumpConfig.RetentionDays = 30
	}
	if dumpConfig.MinIO.BucketName == "" {
		dumpConfig.MinIO.BucketName = "heap-dumps"
	}
	loadHook := dumpConfigLoadHook
	dumpConfigMu.Unlock()

	if loadHook != nil {
		if persisted, ok := loadHook(); ok && persisted != nil {
			ApplyDumpConfigFromStore(persisted)
		}
	}
}

// GetDumpConfig 获取Dump配置
func GetDumpConfig() *DumpConfig {
	dumpConfigMu.RLock()
	defer dumpConfigMu.RUnlock()

	if dumpConfig == nil {
		return &DumpConfig{
			MinIO: MinIOConfig{
				BucketName: "heap-dumps",
			},
			DumpPath:           "/dumps",
			EnableAutoUpload:   true,
			EnableNotification: true,
			RetentionDays:      30,
		}
	}

	cp := *dumpConfig
	return &cp
}

// UpdateDumpConfig 更新Dump配置
func UpdateDumpConfig(newConfig *DumpConfig) {
	dumpConfigMu.Lock()
	if newConfig == nil {
		dumpConfig = nil
	} else {
		cp := *newConfig
		dumpConfig = &cp
	}
	writeHook := dumpConfigWriteHook
	dumpConfigMu.Unlock()

	if writeHook != nil {
		writeHook(newConfig)
	}
}

// IsMinIOConfigured 检查 S3 兼容对象存储是否已完整配置（端点、AccessKey、SecretKey 均非空）
func IsMinIOConfigured() bool {
	cfg := GetDumpConfig()
	return strings.TrimSpace(cfg.MinIO.Endpoint) != "" &&
		strings.TrimSpace(cfg.MinIO.AccessKeyID) != "" &&
		strings.TrimSpace(cfg.MinIO.SecretAccessKey) != ""
}
