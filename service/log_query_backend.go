package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// BackendType 日志查询后端类型
type BackendType string

const (
	// BackendLokiStandalone Loki 单机
	BackendLokiStandalone BackendType = "loki_standalone"
	// BackendLokiCluster Loki 集群/微服务
	BackendLokiCluster BackendType = "loki_cluster"
	// BackendVLogCluster VLog 集群
	BackendVLogCluster BackendType = "vlog_cluster"
)

// LogQueryBackend 日志查询后端接口（Loki / VLog 等）
type LogQueryBackend interface {
	Type() BackendType
	QueryOOMLogs(ctx context.Context, start, end time.Time, namespaces, patterns []string) ([]*OOMLogEntry, error)
	QueryLogs(ctx context.Context, params LogQueryParams) ([]*LogEntry, error)
	TestConnection(ctx context.Context) error
	GetLabels(ctx context.Context) ([]string, error)
}

// LogQueryParams 通用日志查询的结构化过滤条件
type LogQueryParams struct {
	Namespace   string
	App         string
	Pod         string
	Container   string
	Keyword     string
	Exclude     string
	KeywordExpr *KeywordExprNode
	Excludes    []string
	Start       time.Time
	End         time.Time
	Limit       int
}

// LogEntry 通用日志查询返回的单条日志
type LogEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	App       string    `json:"app"`
	Container string    `json:"container"`
	Node      string    `json:"node"`
	Stream    string    `json:"stream"` // stdout / stderr
	Message   string    `json:"message"`
}

// NewLogQueryBackend 按后端类型与配置创建查询客户端
func NewLogQueryBackend(bt BackendType, cfg *config.LogOOMAutoDumpConfig) (LogQueryBackend, error) {
	if cfg == nil {
		return nil, fmt.Errorf("LogOOMAutoDump 配置不能为空")
	}

	// 防御：调用方未走 LoadConfig 时仍补齐固定默认地址
	config.ApplyLogOOMAutoDumpDefaults(cfg)

	switch bt {
	case BackendLokiStandalone:
		ep := cfg.Backends.LokiStandalone
		return NewLokiClientWithType(toLokiConfig(ep, lokiModeStandalone), BackendLokiStandalone)

	case BackendLokiCluster:
		ep := cfg.Backends.LokiCluster
		return NewLokiClientWithType(toLokiConfig(ep, lokiModeMicroservice), BackendLokiCluster)

	case BackendVLogCluster:
		return NewVLogClient(cfg.Backends.VLogCluster)

	default:
		return nil, fmt.Errorf("unknown log backend type %q", bt)
	}
}

// toLokiConfig 将 backend endpoint 配置转为 LokiConfig
func toLokiConfig(ep config.LogBackendEndpointConfig, mode string) *config.LokiConfig {
	return &config.LokiConfig{
		Endpoint: ep.Endpoint,
		Timeout:  ep.Timeout,
		Mode:     mode,
		TenantID: ep.TenantID,
	}
}

// ParseBackendType 解析 force_backend 配置字符串。
func ParseBackendType(s string) (BackendType, error) {
	bt := BackendType(strings.TrimSpace(strings.ToLower(s)))
	switch bt {
	case BackendLokiStandalone, BackendLokiCluster, BackendVLogCluster:
		return bt, nil
	default:
		return "", fmt.Errorf("unsupported force_backend %q, want one of: %s, %s, %s",
			s, BackendLokiStandalone, BackendLokiCluster, BackendVLogCluster)
	}
}
