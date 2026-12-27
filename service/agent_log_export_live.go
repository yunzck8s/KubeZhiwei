package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/redis/go-redis/v9"
)

// ForceAgentLogExportRedaction applies to new exports and previously issued download links.
func ForceAgentLogExportRedaction() bool {
	value, ok := os.LookupEnv("KUBEA_FORCE_LOG_EXPORT_REDACTION")
	if !ok {
		return false
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(value))
	return err != nil || enabled
}

// LiveLogExportQueryPrefix keeps existing clients forwarding the reference in q.
const LiveLogExportQueryPrefix = "@kubea-live-v1:"

var (
	ErrLiveLogExportExpired     = errors.New("实时导出引用已过期或不存在，请重新导出")
	ErrLiveLogExportForbidden   = errors.New("当前用户或集群与导出请求不符")
	errLiveLogExportUnavailable = errors.New("实时导出参数存储不可用，请稍后重试")
)

type liveLogExport struct {
	Owner   string
	Request LogExportRequest
}

func saveLiveLogExport(ctx context.Context, userID string, req LogExportRequest) (string, error) {
	ha := GetHARuntime()
	if ha == nil || ha.Redis == nil || ha.Redis.Client() == nil || userID == "" || req.Cluster == "" {
		return "", errLiveLogExportUnavailable
	}
	data, err := json.Marshal(liveLogExport{Owner: userID, Request: req})
	if err != nil {
		return "", err
	}
	ref := generateArtifactRefID()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if ok, err := ha.Redis.Client().SetNX(ctx, store.RedisKeyAgentLogExport(ref), data, DefaultAgentLogExportTTL).Result(); err != nil || !ok {
		return "", errLiveLogExportUnavailable
	}
	return LiveLogExportQueryPrefix + ref, nil
}

// ResolveLiveLogExport restores execution parameters only. The caller must reauthorize the DSL.
func ResolveLiveLogExport(ctx context.Context, query, userID, cluster string) (LogExportRequest, error) {
	var empty LogExportRequest
	ref, ok := strings.CutPrefix(query, LiveLogExportQueryPrefix)
	if !ok || !artifactRefIDPattern.MatchString(ref) {
		return empty, ErrLiveLogExportExpired
	}
	ha := GetHARuntime()
	if ha == nil || ha.Redis == nil || ha.Redis.Client() == nil {
		return empty, errLiveLogExportUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	data, err := ha.Redis.Client().Get(ctx, store.RedisKeyAgentLogExport(ref)).Bytes()
	if errors.Is(err, redis.Nil) {
		return empty, ErrLiveLogExportExpired
	}
	var saved liveLogExport
	if err != nil || json.Unmarshal(data, &saved) != nil {
		return empty, errLiveLogExportUnavailable
	}
	if userID == "" || saved.Owner != userID || saved.Request.Cluster != cluster {
		return empty, ErrLiveLogExportForbidden
	}
	saved.Request.Redact = saved.Request.Redact || ForceAgentLogExportRedaction()
	return saved.Request, nil
}

// StreamLiveLogExport enforces the agent file limit without changing ordinary explorer downloads.
func (s *LogUnifiedService) StreamLiveLogExport(ctx context.Context, plan *PreparedLogExport, dst io.Writer) (bool, error) {
	capped := &cappedLogExportWriter{dst: dst, hasher: sha256.New(), maxBytes: MaxAgentLogExportSingleBytes}
	_, err := s.StreamExport(ctx, plan, capped)
	if errors.Is(err, errLogExportByteLimitReached) {
		return true, nil
	}
	return capped.truncated, err
}
