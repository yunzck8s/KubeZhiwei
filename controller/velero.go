package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"k8s.io/client-go/dynamic"

	"github.com/yunzck8s/KubeZhiwei/service"
)

var Velero velero

type velero struct{}

// getVeleroDyn 解析请求中的 cluster 参数并返回 dynamic client
func (c *velero) getVeleroDyn(ctx *gin.Context, cluster string) (dynamic.Interface, bool) {
	dyn, err := service.Velero.GetDyn(cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return nil, false
	}
	return dyn, true
}

// 获取备份存储位置（BSL）列表
func (c *velero) GetLocations(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if _, _, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read"); !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.ListStorageLocations(dyn)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份存储位置成功", "data": data})
}

// authorizeVeleroBackupRead 对备份日志/清单执行命名空间级别访问校验，受限角色读取备份元数据失败时 fail-closed 拒绝。
func authorizeVeleroBackupRead(ctx *gin.Context, dyn dynamic.Interface, cluster, backupName, denyMsg string, restrict bool) bool {
	if !restrict {
		return true
	}
	bObj, bErr := service.Velero.GetBackup(dyn, backupName)
	if bErr != nil || bObj == nil {
		RespondForbidden(ctx, denyMsg)
		return false
	}
	inc, mapping := VeleroIncludedNamespacesFromSpec(bObj)
	if !CanAccessVeleroNamespaces(ctx, cluster, "velero.read", inc, mapping) {
		RespondForbidden(ctx, denyMsg)
		return false
	}
	return true
}

// 获取备份策略列表
func (c *velero) GetSchedules(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.ListSchedules(dyn)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict {
		filtered := make([]service.VeleroScheduleSummary, 0, len(data))
		for _, item := range data {
			if CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.read", item.IncludedNamespaces, nil) {
				filtered = append(filtered, item)
			}
		}
		data = filtered
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份策略列表成功", "data": data})
}

// 获取备份策略详情
func (c *velero) GetScheduleDetail(ctx *gin.Context) {
	params := new(struct {
		Name    string `form:"name"`
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.GetSchedule(dyn, params.Name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict {
		inc, mapping := VeleroIncludedNamespacesFromSpec(data)
		if !CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.read", inc, mapping) {
			RespondForbidden(ctx, "当前用户无权查看该备份策略详情")
			return
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份策略详情成功", "data": data})
}

// 创建备份策略
func (c *velero) CreateSchedule(ctx *gin.Context) {
	params := new(struct {
		service.VeleroScheduleInput
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.write", params.IncludedNamespaces, nil) {
		RespondForbidden(ctx, "当前用户无权对所选命名空间创建 Velero 策略")
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Velero.CreateSchedule(dyn, params.VeleroScheduleInput); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建备份策略成功", "data": nil})
}

// 暂停/恢复备份策略
func (c *velero) PauseSchedule(ctx *gin.Context) {
	params := new(struct {
		Name    string `json:"name"`
		Paused  bool   `json:"paused"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "velero.write") {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Velero.SetSchedulePaused(dyn, params.Name, params.Paused); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新备份策略状态成功", "data": nil})
}

// 删除备份策略
func (c *velero) DeleteSchedule(ctx *gin.Context) {
	params := new(struct {
		Name    string `json:"name"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "velero.write") {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Velero.DeleteSchedule(dyn, params.Name); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除备份策略成功", "data": nil})
}

// 获取备份列表
func (c *velero) GetBackups(ctx *gin.Context) {
	params := new(struct {
		Schedule string `form:"schedule"`
		Cluster  string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.ListBackups(dyn, params.Schedule)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict {
		filtered := make([]service.VeleroBackupSummary, 0, len(data))
		for _, item := range data {
			if CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.read", item.IncludedNamespaces, nil) {
				filtered = append(filtered, item)
			}
		}
		data = filtered
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份列表成功", "data": data})
}

// 获取备份详情
func (c *velero) GetBackupDetail(ctx *gin.Context) {
	params := new(struct {
		Name    string `form:"name"`
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.GetBackup(dyn, params.Name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict {
		inc, mapping := VeleroIncludedNamespacesFromSpec(data)
		if !CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.read", inc, mapping) {
			RespondForbidden(ctx, "当前用户无权查看该备份详情")
			return
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份详情成功", "data": data})
}

// 获取备份日志
func (c *velero) GetBackupLog(ctx *gin.Context) {
	params := new(struct {
		Name    string `form:"name"`
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if !authorizeVeleroBackupRead(ctx, dyn, params.Cluster, params.Name, "当前用户无权查看该备份日志", restrict) {
		return
	}
	data, err := service.Velero.GetBackupLog(dyn, params.Name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份日志成功", "data": data})
}

// 获取备份内容清单
func (c *velero) GetBackupContents(ctx *gin.Context) {
	params := new(struct {
		Name    string `form:"name"`
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if !authorizeVeleroBackupRead(ctx, dyn, params.Cluster, params.Name, "当前用户无权查看该备份内容清单", restrict) {
		return
	}
	data, err := service.Velero.GetBackupContents(dyn, params.Name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取备份内容清单成功", "data": data})
}

// 手动备份
func (c *velero) CreateBackup(ctx *gin.Context) {
	params := new(struct {
		service.VeleroBackupInput
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.write", params.IncludedNamespaces, nil) {
		RespondForbidden(ctx, "当前用户无权对所选命名空间创建 Velero 备份")
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	name, err := service.Velero.CreateBackup(dyn, params.VeleroBackupInput)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建手动备份成功", "data": gin.H{"name": name}})
}

// 删除备份
func (c *velero) DeleteBackup(ctx *gin.Context) {
	params := new(struct {
		Name    string `json:"name"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "velero.write") {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Velero.DeleteBackup(dyn, params.Name); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除备份成功（存储数据由velero异步清理）", "data": nil})
}

// 获取恢复记录列表
func (c *velero) GetRestores(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	_, restrict, ok := RequireVeleroAnyAccess(ctx, params.Cluster, "velero.read")
	if !ok {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	data, err := service.Velero.ListRestores(dyn)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict {
		filtered := make([]service.VeleroRestoreSummary, 0, len(data))
		for _, item := range data {
			if CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.read", item.IncludedNamespaces, item.NamespaceMapping) {
				filtered = append(filtered, item)
			}
		}
		data = filtered
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取恢复列表成功", "data": data})
}

// 创建恢复任务
func (c *velero) CreateRestore(ctx *gin.Context) {
	params := new(struct {
		service.VeleroRestoreInput
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !CanAccessVeleroNamespaces(ctx, params.Cluster, "velero.write", params.IncludedNamespaces, params.NamespaceMapping) {
		RespondForbidden(ctx, "当前用户无权对所选或映射的目标命名空间执行 Velero 恢复")
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	name, err := service.Velero.CreateRestore(dyn, params.VeleroRestoreInput)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建恢复任务成功", "data": gin.H{"name": name}})
}

// 删除恢复记录
func (c *velero) DeleteRestore(ctx *gin.Context) {
	params := new(struct {
		Name    string `json:"name"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if !RequireClusterPerm(ctx, params.Cluster, "velero.write") {
		return
	}
	dyn, ok := c.getVeleroDyn(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Velero.DeleteRestore(dyn, params.Name); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除恢复记录成功", "data": nil})
}
