package controller

import (
	"context"
	"errors"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type oomDump struct{}

var OOMDump oomDump

// TriggerDump 手动触发dump
// @Summary 手动触发dump
// @Description 在指定Pod中执行jmap生成heap dump
// @Tags Dump
// @Accept json
// @Produce json
// @Param body body model.TriggerDumpRequest true "触发dump请求"
// @Success 200 {object} model.TriggerDumpResponse
// @Router /api/k8s/dump/trigger [post]
func (o *oomDump) TriggerDump(ctx *gin.Context) {
	var req model.TriggerDumpRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("参数错误: %v", err),
		})
		return
	}

	qCluster := strings.TrimSpace(ctx.Query("cluster"))
	bCluster := strings.TrimSpace(req.Cluster)
	if qCluster != "" && bCluster != "" && !service.SameRBACCluster(qCluster, bCluster) {
		RespondForbidden(ctx, "请求 query cluster 与 body cluster 不一致")
		return
	}
	cluster := service.ResolveExplicitOrDefaultCluster(FirstNonEmptyTrimmed(qCluster, bCluster))
	if !requireExactNamespacePerm(ctx, cluster, req.Namespace, "oom.manage") {
		return
	}
	cluster = NormalizeClusterForRBAC(cluster)

	resp, err := service.OOMDump.TriggerDump(context.Background(), cluster, &req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": resp,
	})
}

// GetDumpStatus 获取dump状态
// @Summary 获取dump状态
// @Description 根据dump ID获取dump任务状态
// @Tags Dump
// @Produce json
// @Param dump_id query string true "Dump ID"
// @Success 200 {object} model.DumpRecord
// @Router /api/k8s/dump/status [get]
func (o *oomDump) GetDumpStatus(ctx *gin.Context) {
	dumpID := ctx.Query("dump_id")
	if dumpID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少dump_id参数",
		})
		return
	}

	record := service.OOMDump.GetRecord(dumpID)
	if record == nil {
		ctx.JSON(http.StatusNotFound, gin.H{
			"code": 404,
			"msg":  "dump记录不存在",
		})
		return
	}

	recCluster := strings.TrimSpace(record.Cluster)
	qCluster := strings.TrimSpace(ctx.Query("cluster"))
	if qCluster != "" && recCluster != "" && !service.SameRBACCluster(qCluster, recCluster) {
		RespondForbidden(ctx, "请求 cluster 与 OOM Dump 记录所属集群不一致")
		return
	}
	p := middle.GetPrincipal(ctx)
	if p != nil && !p.AllClustersAllowed() {
		if recCluster == "" {
			RespondForbidden(ctx, "历史未归属集群的 OOM Dump 记录仅限超级管理员查看")
			return
		}
		if !requireExactNamespacePerm(ctx, recCluster, record.Namespace, "oom.read") {
			return
		}
	}

	download := canDownloadOOMExact(ctx, recCluster, record.Namespace)
	response := dumpResponse(record, download)

	// 如果已完成且有MinIO对象，刷新下载URL
	if download && response.Status == model.DumpStatusCompleted && response.ObjectName != "" {
		if service.MinIO != nil && service.MinIO.IsConfigured() {
			reqCtx, cancel := context.WithTimeout(ctx.Request.Context(), 15*time.Second)
			url, err := service.MinIO.GetPresignedURL(reqCtx, response.ObjectName, time.Hour)
			cancel()
			if err == nil {
				response.DownloadURL = url
			}
		}
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": response,
	})
}

// ListDumps 列出dump文件
// @Summary 列出dump文件
// @Description 从MinIO中列出dump文件
// @Tags Dump
// @Produce json
// @Param namespace query string false "命名空间"
// @Param service_name query string false "服务名称"
// @Success 200 {object} []service.DumpFileInfo
// @Router /api/k8s/dump/list [get]
func (o *oomDump) ListDumps(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	targetCluster := service.ResolveExplicitOrDefaultCluster(rawCluster)
	namespace := strings.TrimSpace(ctx.Query("namespace"))
	serviceName := strings.TrimSpace(ctx.Query("service_name"))

	allowed, restrict, ok := resolveExactAllowedNamespaces(ctx, targetCluster, namespace, "oom.read")
	if !ok {
		return
	}

	if service.MinIO == nil || !service.MinIO.IsConfigured() {
		ctx.JSON(http.StatusOK, gin.H{
			"code": 200,
			"msg":  "对象存储 (S3) 未配置",
			"data": []interface{}{},
		})
		return
	}

	dumps, err := fetchListDumpsWithRBAC(ctx, rawCluster, targetCluster, namespace, serviceName, allowed, restrict)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": dumps,
	})
}

// DownloadDump 下载dump文件
// @Summary 下载dump文件
// @Description 从MinIO下载dump文件
// @Tags Dump
// @Produce application/octet-stream
// @Param object_name query string true "MinIO对象名"
// @Success 200 {file} binary
// @Router /api/k8s/dump/download [get]
func (o *oomDump) DownloadDump(ctx *gin.Context) {
	objectName := ctx.Query("object_name")
	if objectName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少object_name参数",
		})
		return
	}
	if _, _, ok := resolveAuthorizedDumpObjectScope(ctx, objectName, "oom.download"); !ok {
		return
	}

	// 用请求 ctx：客户端断开即停止从 MinIO 读取
	reader, modTime, err := service.OOMDump.StreamDumpFile(ctx.Request.Context(), objectName)
	if errors.Is(err, service.ErrDumpNotFound) {
		ctx.JSON(http.StatusNotFound, gin.H{
			"code": 404,
			"msg":  err.Error(),
		})
		return
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}
	defer reader.Close()

	// ServeContent 处理 Range（GB 级 dump 断点续传）、Content-Length 与 If-Modified-Since
	fileName := path.Base(objectName)
	ctx.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s", fileName))
	ctx.Header("Content-Type", "application/octet-stream")
	http.ServeContent(ctx.Writer, ctx.Request, fileName, modTime, reader)
}

// GetPresignedURL 获取预签名下载URL
// @Summary 获取预签名下载URL
// @Description 生成MinIO预签名URL用于直接下载
// @Tags Dump
// @Produce json
// @Param object_name query string true "MinIO对象名"
// @Param expires query int false "URL有效期（分钟），默认60"
// @Success 200 {object} map[string]string
// @Router /api/k8s/dump/url [get]
func (o *oomDump) GetPresignedURL(ctx *gin.Context) {
	objectName := ctx.Query("object_name")
	if objectName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少object_name参数",
		})
		return
	}
	if _, _, ok := resolveAuthorizedDumpObjectScope(ctx, objectName, "oom.download"); !ok {
		return
	}

	expires := 60 // 默认60分钟
	if e := ctx.Query("expires"); e != "" {
		fmt.Sscanf(e, "%d", &expires)
	}

	if service.MinIO == nil || !service.MinIO.IsConfigured() {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  "对象存储 (S3) 未配置",
		})
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx.Request.Context(), 15*time.Second)
	defer cancel()
	url, err := service.MinIO.GetPresignedURL(reqCtx, objectName, time.Duration(expires)*time.Minute)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, service.ErrPresignedURLUnavailable) {
			status = http.StatusBadRequest
		}
		ctx.JSON(status, gin.H{
			"code": status,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": gin.H{
			"url":     url,
			"expires": expires,
		},
	})
}

// DumpCallback Sidecar上传完成回调
// @Summary Sidecar上传完成回调
// @Description Sidecar容器上传dump文件后调用此接口通知kubea
// @Tags Dump
// @Accept json
// @Produce json
// @Param body body model.DumpCallbackRequest true "回调请求"
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/callback [post]
func (o *oomDump) DumpCallback(ctx *gin.Context) {
	var req model.DumpCallbackRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("参数错误: %v", err),
		})
		return
	}
	if !authorizeAndNormalizeDumpCallback(ctx, &req) {
		return
	}

	err := service.OOMDump.HandleDumpCallback(context.Background(), &req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
	})
}

// GetDumpConfig 获取dump配置
// @Summary 获取dump配置
// @Description 获取当前dump功能的配置信息
// @Tags Dump
// @Produce json
// @Success 200 {object} model.DumpConfigResponse
// @Router /api/k8s/dump/config [get]
func (o *oomDump) GetDumpConfig(ctx *gin.Context) {
	if !requireOOMClusterOrAllNSPerm(ctx, resolveOOMQueryCluster(ctx), "oom.read", "oom.manage") {
		return
	}
	cfg := config.GetDumpConfig()

	resp := model.DumpConfigResponse{
		MinIOEndpoint:         cfg.MinIO.Endpoint,
		MinIOExternalEndpoint: cfg.MinIO.ExternalEndpoint,
		BucketName:            cfg.MinIO.BucketName,
		DumpPath:              cfg.DumpPath,
		EnableAutoUpload:      cfg.EnableAutoUpload,
		EnableNotification:    cfg.EnableNotification,
		RetentionDays:            cfg.RetentionDays,
		IsConfigured:             config.IsMinIOConfigured(),
		PresignedDownloadEnabled: service.MinIO != nil && service.MinIO.SupportsExternalPresignedURL(),
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": resp,
	})
}

// UpdateDumpConfig 更新dump配置
// @Summary 更新dump配置
// @Description 更新dump功能的配置信息
// @Tags Dump
// @Accept json
// @Produce json
// @Param body body model.UpdateDumpConfigRequest true "配置更新请求"
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/config [put]
func (o *oomDump) UpdateDumpConfig(ctx *gin.Context) {
	if !requireGlobalOOMManage(ctx) {
		return
	}
	var req model.UpdateDumpConfigRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("参数错误: %v", err),
		})
		return
	}

	prevCfg := config.GetDumpConfig()
	extEndpoint := ""
	region := ""
	if prevCfg != nil {
		extEndpoint = prevCfg.MinIO.ExternalEndpoint
		region = prevCfg.MinIO.Region
	}
	if req.MinIOExternalEndpoint != nil {
		extEndpoint = strings.TrimSpace(*req.MinIOExternalEndpoint)
	}
	if req.MinIORegion != nil {
		region = strings.TrimSpace(*req.MinIORegion)
	}

	newConfig := &config.DumpConfig{
		MinIO: config.MinIOConfig{
			Endpoint:         req.MinIOEndpoint,
			ExternalEndpoint: extEndpoint,
			AccessKeyID:      req.MinIOAccessKey,
			SecretAccessKey:  req.MinIOSecretKey,
			BucketName:       req.BucketName,
			UseSSL:           req.UseSSL,
			Region:           region,
		},
		DumpPath:           req.DumpPath,
		EnableAutoUpload:   req.EnableAutoUpload,
		EnableNotification: req.EnableNotification,
		RetentionDays:      req.RetentionDays,
	}

	config.UpdateDumpConfig(newConfig)

	// 重新初始化对象存储服务
	if err := service.InitMinIOService(); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  fmt.Sprintf("重新初始化对象存储 (S3) 服务失败: %v", err),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "配置更新成功",
	})
}

// TestMinIOConnection 测试MinIO连接
// @Summary 测试MinIO连接
// @Description 测试MinIO服务是否可连接
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/test [get]
func (o *oomDump) TestMinIOConnection(ctx *gin.Context) {
	if !requireOOMClusterOrAllNSPerm(ctx, resolveOOMQueryCluster(ctx), "oom.manage") {
		return
	}
	if service.MinIO == nil || !service.MinIO.IsConfigured() {
		ctx.JSON(http.StatusOK, gin.H{
			"code":    200,
			"msg":     "对象存储 (S3) 未配置",
			"success": false,
		})
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx.Request.Context(), 15*time.Second)
	defer cancel()
	err := service.MinIO.TestConnection(reqCtx)
	if err != nil {
		ctx.JSON(http.StatusOK, gin.H{
			"code":    200,
			"msg":     err.Error(),
			"success": false,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code":    200,
		"msg":     "连接成功",
		"success": true,
	})
}

// DeleteDump 删除dump文件
// @Summary 删除dump文件
// @Description 从MinIO删除指定的dump文件
// @Tags Dump
// @Produce json
// @Param object_name query string true "MinIO对象名"
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/delete [delete]
func (o *oomDump) DeleteDump(ctx *gin.Context) {
	objectName := ctx.Query("object_name")
	if objectName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少object_name参数",
		})
		return
	}
	if _, _, ok := resolveAuthorizedDumpObjectScope(ctx, objectName, "oom.manage"); !ok {
		return
	}

	if service.MinIO == nil || !service.MinIO.IsConfigured() {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  "对象存储 (S3) 未配置",
		})
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx.Request.Context(), 15*time.Second)
	defer cancel()
	err := service.MinIO.DeleteDump(reqCtx, objectName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "删除成功",
	})
}

// CleanupOldDumps 清理过期dump文件
// @Summary 清理过期dump文件
// @Description 删除超过保留期限的dump文件
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/cleanup [post]
func (o *oomDump) CleanupOldDumps(ctx *gin.Context) {
	if !requireGlobalOOMManage(ctx) {
		return
	}
	if service.MinIO == nil || !service.MinIO.IsConfigured() {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  "对象存储 (S3) 未配置",
		})
		return
	}

	cfg := config.GetDumpConfig()
	reqCtx, cancel := context.WithTimeout(ctx.Request.Context(), 2*time.Minute)
	defer cancel()
	deleted, err := service.MinIO.DeleteOldDumps(reqCtx, cfg.RetentionDays)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  fmt.Sprintf("清理完成，删除了 %d 个过期文件", deleted),
		"data": gin.H{
			"deleted": deleted,
		},
	})
}

// ListDumpRecords 列出dump记录
// @Summary 列出dump记录
// @Description 列出内存中的dump记录
// @Tags Dump
// @Produce json
// @Param namespace query string false "命名空间"
// @Param service_name query string false "服务名称"
// @Success 200 {object} []model.DumpRecord
// @Router /api/k8s/dump/records [get]
func (o *oomDump) ListDumpRecords(ctx *gin.Context) {
	rawCluster := strings.TrimSpace(ctx.Query("cluster"))
	targetCluster := service.ResolveExplicitOrDefaultCluster(rawCluster)
	namespace := strings.TrimSpace(ctx.Query("namespace"))
	serviceName := strings.TrimSpace(ctx.Query("service_name"))

	allowed, restrict, ok := resolveExactAllowedNamespaces(ctx, targetCluster, namespace, "oom.read")
	if !ok {
		return
	}

	queryNS := namespace
	if restrict && len(allowed) == 1 {
		queryNS = allowed[0]
	} else if restrict {
		queryNS = ""
	}
	records := service.OOMDump.ListRecordsForCluster(targetCluster, queryNS, serviceName)
	p := middle.GetPrincipal(ctx)
	restricted := p != nil && !p.AllClustersAllowed()
	allowSet := NamespaceListSet(allowed)
	filtered := make([]dumpRecordResponse, 0, len(records))
	for _, r := range records {
		if r == nil {
			continue
		}
		recCluster := strings.TrimSpace(r.Cluster)
		if restricted && (recCluster == "" || !service.SameRBACCluster(recCluster, targetCluster)) {
			continue
		}
		if restrict && !allowSet[r.Namespace] {
			continue
		}
		filtered = append(filtered, dumpResponse(r, canDownloadOOMExact(ctx, recCluster, r.Namespace)))
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": filtered,
	})
}

// GetNamespaces 获取命名空间列表
// @Summary 获取命名空间列表
// @Description 获取指定集群的所有命名空间
// @Tags Dump
// @Produce json
// @Param cluster query string true "集群名称"
// @Success 200 {object} []string
// @Router /api/k8s/dump/namespaces [get]
func (o *oomDump) GetNamespaces(ctx *gin.Context) {
	cluster := resolveOOMQueryCluster(ctx)
	allowed, restrict, ok := resolveExactAllowedNamespaces(ctx, cluster, "", "oom.read")
	if !ok {
		return
	}

	namespaces, err := service.OOMDump.GetNamespaces(context.Background(), cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}
	if restrict {
		allowSet := NamespaceListSet(allowed)
		filtered := make([]string, 0, len(namespaces))
		for _, ns := range namespaces {
			if allowSet[ns] {
				filtered = append(filtered, ns)
			}
		}
		namespaces = filtered
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": namespaces,
	})
}

// GetPodsByNamespace 获取指定命名空间的Pod列表
// @Summary 获取Pod列表
// @Description 获取指定命名空间下的所有Pod
// @Tags Dump
// @Produce json
// @Param cluster query string true "集群名称"
// @Param namespace query string true "命名空间"
// @Success 200 {object} []map[string]string
// @Router /api/k8s/dump/pods [get]
func (o *oomDump) GetPodsByNamespace(ctx *gin.Context) {
	cluster := resolveOOMQueryCluster(ctx)
	namespace := ctx.Query("namespace")

	if namespace == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少namespace参数",
		})
		return
	}
	if !requireExactNamespacePerm(ctx, cluster, namespace, "oom.read") {
		return
	}

	pods, err := service.OOMDump.GetPodsByNamespace(context.Background(), cluster, namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": pods,
	})
}

// GetContainersByPod 获取指定Pod的容器列表
// @Summary 获取容器列表
// @Description 获取指定Pod的所有容器
// @Tags Dump
// @Produce json
// @Param cluster query string true "集群名称"
// @Param namespace query string true "命名空间"
// @Param pod_name query string true "Pod名称"
// @Success 200 {object} []string
// @Router /api/k8s/dump/containers [get]
func (o *oomDump) GetContainersByPod(ctx *gin.Context) {
	cluster := resolveOOMQueryCluster(ctx)
	namespace := ctx.Query("namespace")
	podName := ctx.Query("pod_name")

	if namespace == "" || podName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "缺少namespace或pod_name参数",
		})
		return
	}
	if !requireExactNamespacePerm(ctx, cluster, namespace, "oom.read") {
		return
	}

	containers, err := service.OOMDump.GetContainersByPod(context.Background(), cluster, namespace, podName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": containers,
	})
}

// GetAutoDumpStatus 获取自动Dump服务状态
// @Summary 获取自动Dump服务状态
// @Description 获取自动OOM Dump监控服务的运行状态
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/status [get]
func (o *oomDump) GetAutoDumpStatus(ctx *gin.Context) {
	if _, _, ok := resolveExactAllowedNamespacesOrClusterPerm(ctx, resolveOOMQueryCluster(ctx), "", "oom.read", "oom.read"); !ok {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"code": 200,
			"msg":  "success",
			"data": gin.H{
				"enabled": false,
				"running": false,
			},
		})
		return
	}

	status := service.LogOOMAutoDump.GetStatus()
	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": status,
	})
}

// GetAutoDumpStats 获取自动Dump统计信息
// @Summary 获取自动Dump统计信息
// @Description 获取自动OOM Dump的统计数据
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/stats [get]
func (o *oomDump) GetAutoDumpStats(ctx *gin.Context) {
	if _, _, ok := resolveExactAllowedNamespacesOrClusterPerm(ctx, resolveOOMQueryCluster(ctx), "", "oom.read", "oom.read"); !ok {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"code": 200,
			"msg":  "success",
			"data": gin.H{
				"total_checks":    0,
				"total_oom_found": 0,
				"total_triggered": 0,
				"total_skipped":   0,
			},
		})
		return
	}

	stats := service.LogOOMAutoDump.GetStats()
	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": stats,
	})
}

// StartAutoDump 启动自动Dump服务
// @Summary 启动自动Dump服务
// @Description 启动自动OOM Dump监控服务
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/start [post]
func (o *oomDump) StartAutoDump(ctx *gin.Context) {
	if !requireGlobalOOMManage(ctx) {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "Auto dump service is not configured",
		})
		return
	}

	if err := service.LogOOMAutoDump.Start(); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "Auto dump service started",
	})
}

// StopAutoDump 停止自动Dump服务
// @Summary 停止自动Dump服务
// @Description 停止自动OOM Dump监控服务
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/stop [post]
func (o *oomDump) StopAutoDump(ctx *gin.Context) {
	if !requireGlobalOOMManage(ctx) {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "Auto dump service is not configured",
		})
		return
	}

	service.LogOOMAutoDump.Stop()

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "Auto dump service stopped",
	})
}

// TestLokiConnection 测试Loki连接
// @Summary 测试Loki连接
// @Description 测试Loki服务的连接状态
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/test-loki [post]
func (o *oomDump) TestLokiConnection(ctx *gin.Context) {
	if !requireOOMClusterOrAllNSPerm(ctx, resolveOOMQueryCluster(ctx), "oom.manage") {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "Auto dump service is not configured",
		})
		return
	}

	if err := service.LogOOMAutoDump.TestLokiConnection(context.Background()); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "Loki connection successful",
	})
}

// GetLokiLabels 获取Loki标签
// @Summary 获取Loki标签
// @Description 获取Loki日志中可用的标签
// @Tags Dump
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /api/k8s/dump/autodump/labels [get]
func (o *oomDump) GetLokiLabels(ctx *gin.Context) {
	if !requireOOMClusterOrAllNSPerm(ctx, resolveOOMQueryCluster(ctx), "oom.read", "oom.manage") {
		return
	}
	if service.LogOOMAutoDump == nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"code": 400,
			"msg":  "Auto dump service is not configured",
		})
		return
	}

	labels, err := service.LogOOMAutoDump.GetLokiLabels(context.Background())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "success",
		"data": labels,
	})
}
