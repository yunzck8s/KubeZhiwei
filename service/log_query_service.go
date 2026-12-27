package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// LogQuery 全局日志查询服务实例
var LogQuery *LogQueryService

// LogQueryService 通用日志查询服务：按请求中的 cluster 参数自动选择 Loki/VLog backend 查询日志。
// 与 LogOOMAutoDumpService 解耦，但共用同一份 LogOOMAutoDumpConfig.Backends 配置。
type LogQueryService struct {
	resolver *LogBackendResolver
}

// InitLogQueryService 初始化通用日志查询服务
func InitLogQueryService(cfg *config.LogOOMAutoDumpConfig) {
	LogQuery = &LogQueryService{
		resolver: NewLogBackendResolver(cfg),
	}
}

// Resolver 返回日志后端解析器，供上层统一日志服务复用集群探测缓存。
func (s *LogQueryService) Resolver() *LogBackendResolver {
	if s == nil {
		return nil
	}
	return s.resolver
}

// ResolveBackend 解析指定集群的日志查询后端。
func (s *LogQueryService) ResolveBackend(ctx context.Context, cluster string) (LogQueryBackend, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("日志查询服务未初始化")
	}
	cluster = K8s.Normalize(strings.TrimSpace(cluster))
	return s.resolver.ResolveForCluster(ctx, cluster)
}

// QueryLogs 查询指定集群的日志
func (s *LogQueryService) QueryLogs(ctx context.Context, cluster string, params LogQueryParams) ([]*LogEntry, error) {
	// 集群名归一到已注册集群：前端不携带 cluster，agent 工具显式传空串
	cluster = K8s.Normalize(strings.TrimSpace(cluster))

	backend, err := s.resolver.ResolveForCluster(ctx, cluster)
	if err != nil {
		return nil, err
	}

	return backend.QueryLogs(ctx, params)
}
