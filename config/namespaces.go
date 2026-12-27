package config

import (
	"os"
	"strings"
)

// DefaultAppNamespaceFallback 未配置 KUBEA_APP_NAMESPACE 时使用的默认业务命名空间。
const DefaultAppNamespaceFallback = "default"

// AppNamespace 返回默认业务命名空间：业务工作负载解析、SLA 服务映射等在未指定命名空间时使用。
func AppNamespace() string {
	if v := strings.TrimSpace(os.Getenv("KUBEA_APP_NAMESPACE")); v != "" {
		return v
	}
	return DefaultAppNamespaceFallback
}
