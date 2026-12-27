package controller

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
)

// 本文件仅为 batch 控制器追加 Job/CronJob 写操作与详情 handler，不改动 batch.go 的只读列表。

// TriggerJob 手动触发 Job：body 二选一，job_name（重跑已有 Job）或 cronjob_name（从 CronJob 模板创建）
func (b *batch) TriggerJob(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		JobName     string `json:"job_name"`
		CronJobName string `json:"cronjob_name"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if (params.JobName == "") == (params.CronJobName == "") {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "job_name 与 cronjob_name 必须且只能提供一个", "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	job, err := service.Batch.TriggerJob(client, params.Namespace, params.JobName, params.CronJobName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "触发Job成功", "data": gin.H{"name": job.Name}})
}

// DeleteJob 删除 Job
func (b *batch) DeleteJob(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `json:"cluster"`
		Namespace string `json:"namespace"`
		JobName   string `json:"job_name"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Batch.DeleteJob(client, params.Namespace, params.JobName); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除Job成功", "data": nil})
}

// GetJobDetail 获取 Job 详情，返回原始 batch/v1 Job 对象
func (b *batch) GetJobDetail(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster"`
		Namespace string `form:"namespace"`
		JobName   string `form:"job_name"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.read") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	job, err := service.Batch.GetJobDetail(client, params.Namespace, params.JobName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Job详情成功", "data": job})
}

// SuspendCronJob 暂停/恢复 CronJob
func (b *batch) SuspendCronJob(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		CronJobName string `json:"cronjob_name"`
		Suspend     bool   `json:"suspend"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Batch.SuspendCronJob(client, params.Namespace, params.CronJobName, params.Suspend); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新CronJob挂起状态成功", "data": nil})
}

// TriggerCronJob 手动触发 CronJob：从 JobTemplate 创建一个新 Job
func (b *batch) TriggerCronJob(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		CronJobName string `json:"cronjob_name"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	job, err := service.Batch.TriggerCronJob(client, params.Namespace, params.CronJobName)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "触发CronJob成功", "data": gin.H{"name": job.Name}})
}

// DeleteCronJob 删除 CronJob
func (b *batch) DeleteCronJob(ctx *gin.Context) {
	params := new(struct {
		Cluster     string `json:"cluster"`
		Namespace   string `json:"namespace"`
		CronJobName string `json:"cronjob_name"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "workload.write") {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	if err := service.Batch.DeleteCronJob(client, params.Namespace, params.CronJobName); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除CronJob成功", "data": nil})
}
