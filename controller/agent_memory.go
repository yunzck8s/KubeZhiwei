package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

func hasLayer1MemoryAdminPerm(ctx *gin.Context) bool {
	p := middle.GetPrincipal(ctx)
	if p == nil || p.IsSuperAdmin || p.Breakglass {
		return true
	}
	return p.HasPlatformPerm("agent.settings.manage") || p.HasPlatformPerm("agent.skill.manage")
}

func canWriteLayer1Memory(ctx *gin.Context) bool {
	if hasLayer1MemoryAdminPerm(ctx) {
		return true
	}
	RespondForbidden(ctx, "仅平台运维或技能管理员可修改 Layer 1 记忆规则")
	return false
}

// 普通聊天用户只看到生效版本。文件路径、前一版与故障诊断仅供平台管理员使用。
func platformPolicyView(ctx *gin.Context, snap service.PlatformPolicySnapshot) gin.H {
	data := gin.H{"claude_md": snap.Content, "revision": snap.EffectiveRevision, "effective_revision": snap.EffectiveRevision,
		"degraded": snap.Degraded, "claude_md_path": "", "memory_dir": "", "files": []any{}}
	if hasLayer1MemoryAdminPerm(ctx) {
		data["revision"] = snap.Revision
		data["memory_statistics"] = service.MemoryStatistics()
		data["automatic_writes_paused"] = service.MemoryV4ReadOnly()
		data["warning"] = snap.Warning
		data["previous_revision"] = snap.PreviousRevision
		data["previous_claude_md"] = snap.PreviousContent
		data["claude_md_path"] = service.Agent.ClaudeMdPath()
		data["memory_dir"] = service.Agent.MemoryDir()
		if ctx.Request.Method == http.MethodGet && snap.Revision != 0 {
			data["files"] = service.Agent.ListMemoryFiles()
		}
	}
	return data
}

func (a *agentCtl) GetMemory(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	snap := service.Agent.EffectivePlatformPolicy(ctx.Request.Context())
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取记忆成功", "data": platformPolicyView(ctx, snap)})
}

// PutClaudeMd 编辑或恢复平台规范，一律按已审阅版本提交。
func (a *agentCtl) PutClaudeMd(ctx *gin.Context) {
	if !canWriteLayer1Memory(ctx) || !a.available(ctx) {
		return
	}
	var update service.PlatformPolicyUpdate
	dec := json.NewDecoder(http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 64<<10))
	if dec.Decode(&update) != nil || dec.Decode(new(any)) != io.EOF {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "平台规范参数无效", "data": nil})
		return
	}
	snap, err := service.Agent.SavePlatformPolicy(ctx.Request.Context(), update)
	if err != nil {
		status, msg := http.StatusServiceUnavailable, "平台规范暂不可用，请稍后重试"
		var fileErr *service.AgentFileError
		if errors.As(err, &fileErr) {
			switch fileErr.Status {
			case http.StatusBadRequest:
				status, msg = http.StatusBadRequest, "请提供版本和完整正文（最多 8192 字节），清空须确认"
			case http.StatusConflict:
				status, msg = http.StatusConflict, "版本已变化或上一版不可用，请刷新后重新审阅"
			}
		}
		ctx.JSON(status, gin.H{"msg": msg, "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已保存（下一轮会话生效）", "data": platformPolicyView(ctx, snap)})
}

// GetMemoryFile 读取记忆文件：GET /api/agent/memory/file?name=MEMORY.md
func (a *agentCtl) GetMemoryFile(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	content, err := service.Agent.ReadMemoryFile(ctx.Query("name"))
	if err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "读取成功", "data": gin.H{"content": content}})
}

// PutMemoryFile 写入记忆文件：PUT /api/agent/memory/file  body: {"name":"x.md","content":"..."}
func (a *agentCtl) PutMemoryFile(ctx *gin.Context) {
	if !canWriteLayer1Memory(ctx) || !a.available(ctx) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求体解析失败: " + err.Error(), "data": nil})
		return
	}
	if err := service.Agent.WriteMemoryFile(req.Name, req.Content); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已保存", "data": nil})
}

// DeleteMemoryFile 删除记忆文件：DELETE /api/agent/memory/file?name=x.md
func (a *agentCtl) DeleteMemoryFile(ctx *gin.Context) {
	if !canWriteLayer1Memory(ctx) || !a.available(ctx) {
		return
	}
	if err := service.Agent.DeleteMemoryFile(ctx.Query("name")); err != nil {
		writeAgentFileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已删除", "data": nil})
}
