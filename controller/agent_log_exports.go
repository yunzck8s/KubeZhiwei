package controller

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// WithAgentLogExportWriteDeadline 在 Gin 1.8 包装 ResponseWriter 之前设置下载写超时。
// 单靠取消请求上下文无法唤醒因客户端停止读取而阻塞的 Write。
func WithAgentLogExportWriteDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		snapshot := strings.HasPrefix(path, "/api/agent/sessions/") &&
			strings.Contains(path, "/log-exports/") && strings.HasSuffix(path, "/download")
		live := path == "/api/k8s/logs/export" && strings.HasPrefix(r.URL.Query().Get("q"), service.LiveLogExportQueryPrefix)
		if r.Method == http.MethodGet && (snapshot || live) {
			ctx, cancel := context.WithTimeout(r.Context(), service.LogExportTimeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
				logger.Warn("设置日志归档下载写超时失败: %v", err)
			}
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

// DownloadAgentLogExport 流式下载知微台导出的日志快照：GET /api/agent/sessions/:id/log-exports/:refId/download
// 强校验 agent.chat、会话严格归属、ref.Kind == "log_export" 与实时 log.read/pod.log.read（禁止下载原始 tool_output/Bash 归档）。
func (a *agentCtl) DownloadAgentLogExport(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	if service.Agent.Artifacts == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "归档服务未初始化", "data": nil})
		return
	}
	sessionID := strings.TrimSpace(ctx.Param("id"))
	refID := strings.TrimSpace(ctx.Param("refId"))
	if sessionID == "" || refID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "session id 与 refId 不能为空", "data": nil})
		return
	}

	p := middle.GetPrincipal(ctx)
	if service.Agent.Sessions != nil {
		sess := service.Agent.Sessions.Get(sessionID)
		if sess == nil {
			ctx.JSON(http.StatusGone, gin.H{"msg": service.ErrArtifactGone.Error(), "data": nil})
			return
		}
		if !service.CanPrincipalReadSessionStrict(sess, p) {
			RespondForbidden(ctx, "当前用户无权访问该 AI 会话日志导出")
			return
		}
	}

	downloadCtx, cancel := context.WithTimeout(ctx.Request.Context(), service.LogExportTimeout)
	defer cancel()
	ref, err := service.Agent.Artifacts.LookupLogExportRef(downloadCtx, sessionID, refID)
	if err != nil {
		writeArtifactError(ctx, err)
		return
	}
	if err := service.AuthorizeLogExportDownload(downloadCtx, p, ref); err != nil {
		writeArtifactError(ctx, err)
		return
	}

	opened, err := service.Agent.Artifacts.OpenLogExportStream(downloadCtx, sessionID, refID)
	if err != nil {
		writeArtifactError(ctx, err)
		return
	}
	closeReader := sync.OnceFunc(func() { _ = opened.Reader.Close() })
	defer closeReader()
	stop := context.AfterFunc(downloadCtx, closeReader)
	defer stop()

	ctx.Header("Content-Type", opened.ContentType)
	ctx.Header("Content-Disposition", FormatContentDispositionAttachment(opened.Filename))
	ctx.Header("X-Content-Type-Options", "nosniff")
	ctx.Header("Cache-Control", "no-store")
	if opened.Size > 0 {
		ctx.Header("Content-Length", strconv.FormatInt(opened.Size, 10))
	}
	ctx.Status(http.StatusOK)

	_, err = io.Copy(ctx.Writer, opened.Reader)
	if downloadCtx.Err() != nil {
		err = downloadCtx.Err()
	}
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	if !ctx.Writer.Written() {
		ctx.Header("Content-Disposition", "")
		ctx.Header("Content-Length", "")
		ctx.Header("Content-Type", "")
		writeArtifactError(ctx, err)
		return
	}
	logger.Warn("流式下载日志导出快照失败 ref=%s: %v", refID, err)
}
