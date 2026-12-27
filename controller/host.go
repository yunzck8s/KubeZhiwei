package controller

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

// Host 主机管理与 SFTP 控制器单例
var Host hostController

type hostController struct{}

// ListHosts 获取纳管主机列表与态势汇总
func (h *hostController) ListHosts(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.read") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	items := service.Hosts.CurrentHostAssets()
	creds := service.Hosts.ListCredentials()
	activeSessions := 0
	if service.HostTerminal != nil {
		activeSessions = service.HostTerminal.ActiveSessions()
	}
	auditTotal := 0
	highRiskCount := 0
	if service.HostAudit != nil {
		auditTotal, highRiskCount = service.HostAudit.SummaryCounts(c.Request.Context())
	}
	c.JSON(http.StatusOK, gin.H{
		"msg": "获取主机列表成功",
		"data": gin.H{
			"items":             items,
			"credentials_count": len(creds),
			"active_sessions":   activeSessions,
			"audit_total":       auditTotal,
			"high_risk_count":   highRiskCount,
		},
	})
}

// CreateHost 新增主机资产
func (h *hostController) CreateHost(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	var req struct {
		service.HostAsset
		AutoProbe       bool   `json:"auto_probe"`
		CloneFromHostID string `json:"clone_from_host_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	created, err := service.Hosts.CreateHostWithClone(req.HostAsset, req.CloneFromHostID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if req.AutoProbe {
		if probed, perr := service.HostSSH.ProbeHost(c.Request.Context(), created.ID); perr == nil && probed != nil {
			created = probed
		}
	}
	c.JSON(http.StatusOK, gin.H{"msg": "添加主机成功", "data": created})
}

// UpdateHost 更新主机资产
func (h *hostController) UpdateHost(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		service.HostAsset
		AutoProbe bool `json:"auto_probe"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式错误: " + err.Error(), "data": nil})
		return
	}
	updated, err := service.Hosts.UpdateHost(id, req.HostAsset)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if req.AutoProbe {
		if probed, perr := service.HostSSH.ProbeHost(c.Request.Context(), updated.ID); perr == nil && probed != nil {
			updated = probed
		}
	}
	c.JSON(http.StatusOK, gin.H{"msg": "更新主机成功", "data": updated})
}

// DeleteHost 删除主机资产
func (h *hostController) DeleteHost(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if err := service.Hosts.DeleteHost(id); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "删除主机成功", "data": nil})
}

// ProbeHost 测试单台主机连通性并采集系统指纹
func (h *hostController) ProbeHost(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	updated, err := service.HostSSH.ProbeHost(c.Request.Context(), id)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "SSH 探测失败: " + err.Error(), "data": updated})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "主机连通性探测成功", "data": updated})
}

// ProbeAllHosts 批量并发探测所有主机连通性与硬件水位
func (h *hostController) ProbeAllHosts(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	items := service.HostSSH.ProbeAllHosts(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{
		"msg":  "批量巡检完成",
		"data": gin.H{"items": items},
	})
}

// ImportFromK8s 从 K8s 集群节点一键导入主机
func (h *hostController) ImportFromK8s(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	var req struct {
		Cluster      string   `json:"cluster"`
		CredentialID string   `json:"credential_id"`
		Group        string   `json:"group"`
		Port         int      `json:"port"`
		NodeNames    []string `json:"node_names"`
		AutoProbe    bool     `json:"auto_probe"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数错误: " + err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.CredentialID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "请选择要绑定的 SSH 托管凭据", "data": nil})
		return
	}
	items, err := service.HostSSH.ImportFromK8sNodes(
		c.Request.Context(),
		req.Cluster,
		req.CredentialID,
		req.Group,
		req.Port,
		req.NodeNames,
		req.AutoProbe,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg": fmt.Sprintf("已同步导入 %d 台 K8s 节点主机", len(items)),
		"data": gin.H{
			"count": len(items),
			"items": items,
		},
	})
}

// TestConnection 在新增/编辑表单保存前直接测试 SSH 连通性
func (h *hostController) TestConnection(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	var req struct {
		HostID       string `json:"host_id"`
		IP           string `json:"ip"`
		Port         int    `json:"port"`
		AuthMode     string `json:"auth_mode"`
		CredentialID string `json:"credential_id"`
		Username     string `json:"username"`
		AuthType     string `json:"auth_type"`
		Password     string `json:"password"`
		PrivateKey   string `json:"private_key"`
		Passphrase   string `json:"passphrase"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}

	username := req.Username
	authType := req.AuthType
	password := req.Password
	privateKey := req.PrivateKey
	passphrase := req.Passphrase

	if req.AuthMode == "credential" && req.CredentialID != "" {
		if service.Hosts == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
			return
		}
		cred, err := service.Hosts.GetCredential(req.CredentialID)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		username = cred.Username
		authType = cred.AuthType
		password = cred.Password
		privateKey = cred.PrivateKey
		passphrase = cred.Passphrase
	} else if req.HostID != "" && password == "" && strings.TrimSpace(privateKey) == "" && service.Hosts != nil {
		if resolved, err := service.Hosts.ResolveHostAuth(req.HostID); err == nil {
			if username == "" {
				username = resolved.Username
			}
			if authType == "" {
				authType = resolved.AuthType
			}
			password = resolved.Password
			privateKey = resolved.PrivateKey
			passphrase = resolved.Passphrase
		}
	}

	sysInfo, latencyMs, err := service.HostSSH.ProbeRawConnection(
		c.Request.Context(),
		req.IP,
		req.Port,
		username,
		authType,
		password,
		privateKey,
		passphrase,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "连接失败: " + err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg": "SSH 连通性测试成功",
		"data": gin.H{
			"latency_ms":  latencyMs,
			"system_info": sysInfo,
		},
	})
}

// ===== 凭据库接口 =====

// ListCredentials 获取凭据库列表（已掩码）
func (h *hostController) ListCredentials(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.read") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg":  "获取凭据列表成功",
		"data": gin.H{"items": service.Hosts.ListCredentials()},
	})
}

// CreateCredential 新建托管凭据
func (h *hostController) CreateCredential(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	var req service.HostCredential
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	created, err := service.Hosts.CreateCredential(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "创建凭据成功", "data": created})
}

// UpdateCredential 更新托管凭据
func (h *hostController) UpdateCredential(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req service.HostCredential
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	updated, err := service.Hosts.UpdateCredential(id, req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "更新凭据成功", "data": updated})
}

// DeleteCredential 删除托管凭据
func (h *hostController) DeleteCredential(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if err := service.Hosts.DeleteCredential(id); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "删除凭据成功", "data": nil})
}

// ===== 快捷排障命令接口 =====

func (h *hostController) ListQuickCommands(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.read") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg":  "获取快捷命令成功",
		"data": gin.H{"items": service.Hosts.ListQuickCommands()},
	})
}

func (h *hostController) CreateQuickCommand(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	var req service.HostQuickCommand
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	created, err := service.Hosts.CreateQuickCommand(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "创建快捷命令成功", "data": created})
}

func (h *hostController) UpdateQuickCommand(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req service.HostQuickCommand
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	updated, err := service.Hosts.UpdateQuickCommand(id, req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "更新快捷命令成功", "data": updated})
}

func (h *hostController) DeleteQuickCommand(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.write") {
		return
	}
	if service.Hosts == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"msg": "主机存储尚未初始化", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if err := service.Hosts.DeleteQuickCommand(id); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "删除快捷命令成功", "data": nil})
}

// ===== SFTP 文件管理接口 =====

func (h *hostController) SftpListDir(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.read") {
		return
	}
	if middle.IsReadonly(c) {
		c.JSON(http.StatusForbidden, gin.H{"msg": "只读账号无权执行此操作", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	dirPath := c.Query("path")
	res, err := service.HostSFTP.ListDir(c.Request.Context(), id, dirPath)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "读取目录成功", "data": res})
}

func (h *hostController) SftpReadFile(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.read") {
		return
	}
	if middle.IsReadonly(c) {
		c.JSON(http.StatusForbidden, gin.H{"msg": "只读账号无权执行此操作", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	filePath := c.Query("path")
	maxBytes, _ := strconv.ParseInt(c.Query("max_bytes"), 10, 64)
	tailLines, _ := strconv.Atoi(c.Query("tail_lines"))
	res, err := service.HostSFTP.ReadFile(c.Request.Context(), id, filePath, maxBytes, tailLines)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "读取文件成功", "data": res})
}

func (h *hostController) SftpWriteFile(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	userID, actor := middle.PrincipalActor(c)
	if err := service.HostSFTP.WriteFileWithActor(c.Request.Context(), id, req.Path, req.Content, userID, actor, c.ClientIP()); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "保存文件成功", "data": nil})
}

func (h *hostController) SftpUploadFile(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	dirPath := c.PostForm("path")
	if dirPath == "" {
		dirPath = c.Query("path")
	}
	fileHeader, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "未找到上传文件: " + err.Error(), "data": nil})
		return
	}
	f, err := fileHeader.Open()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "打开上传文件失败: " + err.Error(), "data": nil})
		return
	}
	defer f.Close()

	userID, actor := middle.PrincipalActor(c)
	targetPath, err := service.HostSFTP.UploadFileWithActor(
		c.Request.Context(),
		id,
		dirPath,
		fileHeader.Filename,
		f,
		fileHeader.Size,
		userID,
		actor,
		c.ClientIP(),
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"msg":  "上传文件成功",
		"data": gin.H{"path": targetPath},
	})
}

func (h *hostController) SftpDownloadFile(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.read") {
		return
	}
	if middle.IsReadonly(c) {
		c.JSON(http.StatusForbidden, gin.H{"msg": "只读账号无权执行此操作", "data": nil})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	filePath := strings.TrimSpace(c.Query("path"))
	if filePath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "缺少文件路径参数 path", "data": nil})
		return
	}
	fileName := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fileName))
	c.Header("Content-Type", "application/octet-stream")
	if err := service.HostSFTP.DownloadFile(c.Request.Context(), id, filePath, c.Writer); err != nil {
		if os.IsNotExist(err) {
			c.Status(http.StatusNotFound)
			return
		}
		c.Status(http.StatusBadRequest)
	}
}

func (h *hostController) SftpMkdir(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		Path string `json:"path"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	userID, actor := middle.PrincipalActor(c)
	if err := service.HostSFTP.MkdirWithActor(c.Request.Context(), id, req.Path, userID, actor, c.ClientIP()); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "创建文件夹成功", "data": nil})
}

func (h *hostController) SftpRename(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		OldPath string `json:"old_path"`
		NewPath string `json:"new_path"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "参数解析失败: " + err.Error(), "data": nil})
		return
	}
	userID, actor := middle.PrincipalActor(c)
	if err := service.HostSFTP.RenameWithActor(c.Request.Context(), id, req.OldPath, req.NewPath, userID, actor, c.ClientIP()); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "重命名成功", "data": nil})
}

func (h *hostController) SftpRemove(c *gin.Context) {
	if !RequirePlatformPerm(c, "host.sftp.write") {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	targetPath := strings.TrimSpace(c.Query("path"))
	if targetPath == "" {
		var req struct {
			Path string `json:"path"`
		}
		_ = c.ShouldBindJSON(&req)
		targetPath = strings.TrimSpace(req.Path)
	}
	userID, actor := middle.PrincipalActor(c)
	if err := service.HostSFTP.RemoveWithActor(c.Request.Context(), id, targetPath, userID, actor, c.ClientIP()); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "删除成功", "data": nil})
}

// ===== 主机命令审计查询接口 =====

func (h *hostController) ListAudit(c *gin.Context) {
	if !RequirePlatformAnyPerm(c, "host.read", "platform.audit.read") {
		return
	}
	if service.HostAudit == nil {
		c.JSON(http.StatusOK, gin.H{"msg": "ok", "data": gin.H{"total": 0, "items": []service.HostAuditEntry{}, "page": 1, "page_size": 50}})
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	source, actorType, viaAgent := parseAuditSourceFilters(c.Query("source"), c.Query("actor_type"), c.Query("via_agent"))
	total, items := service.HostAudit.ListWithFilter(store.AuditHostFilter{
		Keyword:   c.Query("keyword"),
		HostID:    c.Query("host_id"),
		Actor:     c.Query("actor"),
		ActorType: actorType,
		ViaAgent:  viaAgent,
		Source:    source,
		SessionID: c.Query("session_id"),
		TurnID:    c.Query("turn_id"),
		ToolUseID: c.Query("tool_use_id"),
		RiskLevel: c.Query("risk_level"),
		RiskTier:  c.Query("risk_tier"),
		Page:      page,
		PageSize:  pageSize,
	})
	c.JSON(http.StatusOK, gin.H{
		"msg": "获取主机审计流水成功",
		"data": gin.H{
			"total":     total,
			"items":     items,
			"page":      page,
			"page_size": pageSize,
		},
	})
}
