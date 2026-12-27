package controller

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// ===== 会话工作目录文件管理接口（list/read/download/rename/mkdir/delete）=====

// writeAgentFileError 文件 API 错误 → HTTP 响应（业务错误自带状态码，其余按 500）
func writeAgentFileError(ctx *gin.Context, err error) {
	var fe *service.AgentFileError
	if errors.As(err, &fe) {
		ctx.JSON(fe.Status, gin.H{"msg": fe.Msg, "data": nil})
		return
	}
	ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
}

// ListFiles 目录列表：GET /api/agent/files/list?session=s-xxx&path=sub/dir
func (a *agentCtl) ListFiles(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessID := ctx.Query("session")
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	data, err := service.Agent.ListWorkspaceFiles(sessID, ctx.Query("path"))
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取文件列表成功", "data": data})
}

// ReadFile 文本预览：GET /api/agent/files/read?session=s-xxx&path=sub/a.txt
func (a *agentCtl) ReadFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessID := ctx.Query("session")
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	data, err := service.Agent.ReadWorkspaceFile(sessID, ctx.Query("path"))
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "读取文件成功", "data": data})
}

// sanitizeAttachmentName Content-Disposition 文件名清洗（去引号/反斜杠/控制字符，防响应头注入）
func sanitizeAttachmentName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
	if cleaned == "" {
		return "download"
	}
	return cleaned
}

func asciiFallbackAttachmentName(name string) string {
	out := strings.Map(func(r rune) rune {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' && r != ';' {
			return r
		}
		return '_'
	}, name)
	if strings.Trim(out, "._") == "" {
		return "download"
	}
	return out
}

func isRFC5987AttrByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func encodeRFC5987Value(s string) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC5987AttrByte(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0f])
		}
	}
	return b.String()
}

// FormatContentDispositionAttachment 生成兼顾 ASCII 兜底与 RFC 5987 UTF-8 文件名的 attachment 响应头。
func FormatContentDispositionAttachment(filename string) string {
	clean := sanitizeAttachmentName(filename)
	ascii := asciiFallbackAttachmentName(clean)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, encodeRFC5987Value(clean))
}

// DownloadFile 下载：GET /api/agent/files/download?session=s-xxx&path=sub/a.txt
// 文件直接流式返回；目录实时打成 <dirname>.tar.gz
func (a *agentCtl) DownloadFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessID := ctx.Query("session")
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	real, info, err := service.Agent.ResolveWorkspaceDownload(sessID, ctx.Query("path"))
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	if info.IsDir() {
		ctx.Header("Content-Type", "application/gzip")
		ctx.Header("Content-Disposition", FormatContentDispositionAttachment(info.Name()+".tar.gz"))
		// 流式打包，出错时响应头已发出，记录非客户端取消错误并结束传输
		if err := service.StreamWorkspaceTarGzContext(ctx.Request.Context(), ctx.Writer, real); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("流式打包工作区目录失败: " + err.Error())
		}
		return
	}
	ctx.Header("Content-Disposition", FormatContentDispositionAttachment(info.Name()))
	ctx.File(real)
}

// RawFile 原始内容 inline 返回：GET /api/agent/files/raw?session=s-xxx&path=sub/a.html
// 与 DownloadFile 的区别：不强制 attachment，按扩展名给正确 MIME，供前端 iframe/预览直接渲染
func (a *agentCtl) RawFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessID := ctx.Query("session")
	if _, ok := RequireAgentSessionRead(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	real, info, err := service.Agent.ResolveWorkspaceDownload(sessID, ctx.Query("path"))
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	if info.IsDir() {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "路径是目录，无法预览", "data": nil})
		return
	}
	// CORS 中间件预设了 Content-Type: application/json，这里必须按扩展名显式覆盖（同 ui.go 的做法）
	ctype := mime.TypeByExtension(filepath.Ext(info.Name()))
	if ctype == "" {
		ctype = "application/octet-stream"
	} else if strings.HasPrefix(ctype, "text/") && !strings.Contains(ctype, "charset") {
		ctype += "; charset=utf-8"
	}
	ctx.Header("Content-Type", ctype)
	// 强制以不透明沙箱源渲染，防止 workspace .html/.svg 在主站 :19090 同源读取 localStorage 令牌
	ctx.Header("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-modals")
	ctx.Header("X-Content-Type-Options", "nosniff")
	// agent 会反复改写同一文件，禁缓存保证 iframe 刷新拿到最新内容
	ctx.Header("Cache-Control", "no-store")
	ctx.File(real)
}

// RenameFile 重命名：POST /api/agent/files/rename
// body: {"session":"s-xxx","path":"sub/a.txt","new_name":"b.txt"}（同目录内改名）
func (a *agentCtl) RenameFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		Session string `json:"session"`
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, req.Session); !ok {
		return
	}
	if err := service.Agent.RenameWorkspaceFile(req.Session, req.Path, req.NewName); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "重命名成功", "data": nil})
}

// WriteFile 写入文本文件：POST /api/agent/files/write
// body: {"session":"s-xxx","path":"sub/a.txt","content":"..."}（父目录必须已存在；content 上限 1 MiB）
func (a *agentCtl) WriteFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		Session string `json:"session"`
		Path    string `json:"path"`
		Content string `json:"content"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, req.Session); !ok {
		return
	}
	if err := service.Agent.WriteWorkspaceFile(req.Session, req.Path, req.Content); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已保存", "data": nil})
}

// UploadFile 上传文件：POST /api/agent/files/upload
// multipart 表单：file 字段 + session/path 表单值（path 为目标目录，空 = 工作目录根）；
// 请求体上限 32 MiB；文件名取上传文件名的 basename
func (a *agentCtl) UploadFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 32<<20)
	querySess := strings.TrimSpace(ctx.Query("session"))
	formSess := strings.TrimSpace(ctx.PostForm("session"))
	if querySess != "" && formSess != "" && querySess != formSess {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "query 与表单 session 参数不一致", "data": nil})
		return
	}
	sessID := FirstNonEmptyTrimmed(querySess, formSess)
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	fh, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "读取上传文件失败（文件缺失或超过 32 MiB）: " + err.Error(), "data": nil})
		return
	}
	src, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "打开上传文件失败: " + err.Error(), "data": nil})
		return
	}
	defer src.Close()
	if err := service.Agent.SaveWorkspaceUpload(sessID, ctx.PostForm("path"), filepath.Base(fh.Filename), src); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "上传成功", "data": nil})
}

// MkdirFiles 新建目录：POST /api/agent/files/mkdir
// body: {"session":"s-xxx","path":"sub/dir"}（mkdir -p 语义）
func (a *agentCtl) MkdirFiles(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	req := new(struct {
		Session string `json:"session"`
		Path    string `json:"path"`
	})
	if err := ctx.ShouldBindJSON(req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "绑定参数失败: " + err.Error(), "data": nil})
		return
	}
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, req.Session); !ok {
		return
	}
	if err := service.Agent.MkdirWorkspace(req.Session, req.Path); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "目录已创建", "data": nil})
}

// DeleteFile 删除文件或目录：DELETE /api/agent/files?session=s-xxx&path=sub/a.txt
func (a *agentCtl) DeleteFile(ctx *gin.Context) {
	if !RequireAgentChatPerm(ctx) {
		return
	}
	if !a.available(ctx) {
		return
	}
	sessID := ctx.Query("session")
	if _, ok := RequireAgentSessionMutate(ctx, service.Agent.Sessions, sessID); !ok {
		return
	}
	if err := service.Agent.DeleteWorkspacePath(sessID, ctx.Query("path")); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已删除", "data": nil})
}
