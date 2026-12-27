package controller

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// ===== Skill 管理接口 =====
// skill 文件落在 Claude Agent SDK 会自动发现的 user 级目录，由 SDK 原生机制调用；
// 本组接口只管文件与启用状态，不参与调用链。

// skillsReady 统一的 store 可用性守卫
func (a *agentCtl) skillsReady(ctx *gin.Context) bool {
	if !a.available(ctx) {
		return false
	}
	if service.Agent.Skills == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "skill store 未初始化", "data": nil})
		return false
	}
	return true
}

// ListSkills 手册列表：GET /api/agent/skills
func (a *agentCtl) ListSkills(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取诊断手册列表成功", "data": gin.H{
		"skills": service.Agent.Skills.List(),
		"dir":    service.Agent.Skills.Dir(),
	}})
}

// ReadSkillFile 读取手册内文件：GET /api/agent/skills/file?name=xxx&path=SKILL.md
func (a *agentCtl) ReadSkillFile(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	rel := ctx.DefaultQuery("path", "SKILL.md")
	content, err := service.Agent.Skills.ReadFile(ctx.Query("name"), rel)
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "读取成功", "data": gin.H{"content": content}})
}

// WriteSkillFile 写入手册内文件：PUT /api/agent/skills/file
// body: {"name":"my-skill","path":"SKILL.md","content":"..."}（内置只读）
func (a *agentCtl) WriteSkillFile(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求体解析失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		req.Path = "SKILL.md"
	}
	if err := service.Agent.Skills.WriteFile(req.Name, req.Path, req.Content); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已保存", "data": nil})
}

// SetSkillEnabled 启用/停用：PUT /api/agent/skills/enabled  body: {"name":"x","enabled":true}
// 启用名单在下一轮对话作为 options.skills 下发，无需重启
func (a *agentCtl) SetSkillEnabled(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求体解析失败: " + err.Error(), "data": nil})
		return
	}
	if err := service.Agent.Skills.SetEnabled(req.Name, req.Enabled); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已更新", "data": nil})
}

// DeleteSkill 删除手册：DELETE /api/agent/skills?name=xxx（内置拒绝）
func (a *agentCtl) DeleteSkill(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	if err := service.Agent.Skills.Delete(ctx.Query("name")); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已删除", "data": nil})
}

// UploadSkill 上传手册：POST /api/agent/skills/upload
// multipart：file 字段 + name 表单值（目标 skill 名）。
// .zip 自动解包到该 skill 目录，其余按单文件存入（文件名取 basename）。上限 16 MiB。
func (a *agentCtl) UploadSkill(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 16<<20)
	fh, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "读取上传文件失败（文件缺失或超过 16 MiB）: " + err.Error(), "data": nil})
		return
	}
	name := strings.TrimSpace(ctx.PostForm("name"))
	if name == "" {
		// 未指定名字时用压缩包/文件名（去扩展名）作为 skill 名
		base := path.Base(fh.Filename)
		name = strings.TrimSuffix(base, path.Ext(base))
	}
	src, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "打开上传文件失败: " + err.Error(), "data": nil})
		return
	}
	defer src.Close()

	if !strings.EqualFold(path.Ext(fh.Filename), ".zip") {
		if err := service.Agent.Skills.SaveUpload(name, path.Base(fh.Filename), src); err != nil {
			writeAgentFileError(ctx, err)
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"msg": "上传成功", "data": gin.H{"name": name}})
		return
	}

	// zip：需要 ReaderAt，先读进内存（已由 MaxBytesReader 限到 16 MiB）
	buf, err := io.ReadAll(src)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "读取压缩包失败: " + err.Error(), "data": nil})
		return
	}
	zr, err := zip.NewReader(bytes.NewReader(buf), int64(len(buf)))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "压缩包解析失败: " + err.Error(), "data": nil})
		return
	}
	// 顶层若只有一个目录（常见的 GitHub 打包形态），解包时剥掉它，避免出现 <name>/<name>/SKILL.md
	prefix := zipSingleRootPrefix(zr)
	count := 0
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rel := strings.TrimPrefix(f.Name, prefix)
		if rel == "" || strings.HasPrefix(rel, "__MACOSX/") || strings.HasSuffix(rel, "/.DS_Store") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			writeAgentFileError(ctx, err)
			return
		}
		// SaveUpload 内部做路径穿越校验（zip slip 由它兜底）
		err = service.Agent.Skills.SaveUpload(name, rel, rc)
		rc.Close()
		if err != nil {
			writeAgentFileError(ctx, err)
			return
		}
		count++
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "解包成功", "data": gin.H{"name": name, "files": count}})
}

// jsonQuote 把任意字符串安全嵌进手写的 SSE JSON 片段
func jsonQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// zipSingleRootPrefix 若压缩包内所有条目共享同一个顶层目录，返回该前缀（含斜杠），否则空串
func zipSingleRootPrefix(zr *zip.Reader) string {
	root := ""
	for _, f := range zr.File {
		i := strings.Index(f.Name, "/")
		if i <= 0 {
			return "" // 顶层有裸文件 → 不剥
		}
		cur := f.Name[:i+1]
		if root == "" {
			root = cur
		} else if root != cur {
			return "" // 顶层不止一个目录 → 不剥
		}
	}
	return root
}

// InstallSkill 执行安装命令：POST /api/agent/skills/install（SSE 回显）
// body: {"command":"npx @foo/skills add k8s-networking"}；执行发生在 sidecar 容器的 skill 目录下
func (a *agentCtl) InstallSkill(ctx *gin.Context) {
	if !a.skillsReady(ctx) {
		return
	}
	var req struct {
		Command string `json:"command"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求体解析失败: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "command 不能为空", "data": nil})
		return
	}
	ctx.Writer.Header().Set("Content-Type", "text/event-stream")
	ctx.Writer.Header().Set("Cache-Control", "no-cache")
	ctx.Writer.Header().Set("X-Accel-Buffering", "no")
	ctx.Writer.Flush()

	installCtx, installCancel := context.WithCancel(ctx.Request.Context())
	defer installCancel()
	go func(stop <-chan struct{}) {
		select {
		case <-stop:
			installCancel()
		case <-installCtx.Done():
		}
	}(service.StreamShutdownChan())

	err := service.Agent.InstallSkill(installCtx, req.Command, func(event string, data []byte) {
		_, _ = ctx.Writer.WriteString("event: " + event + "\ndata: " + string(data) + "\n\n")
		ctx.Writer.Flush()
	})
	if err != nil {
		_, _ = ctx.Writer.WriteString("event: done\ndata: {\"code\":-1,\"error\":" + jsonQuote(err.Error()) + "}\n\n")
		ctx.Writer.Flush()
	}
}
