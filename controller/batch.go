package controller

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// Batch Job / CronJob 只读列表控制器（新增，不改动现有任何路由/handler）。
// 返回原始 client-go 对象，前端自行从 status/spec 派生展示字段，与现有列表接口一致。
var Batch batch

type batch struct{}

// paginate 通用名称过滤 + 分页（page 从 1 开始，limit<=0 表示不分页）。
func paginate[T any](items []T, total, limit, page int) []T {
	if limit <= 0 {
		return items
	}
	start := (page - 1) * limit
	if start < 0 {
		start = 0
	}
	if start >= total {
		return items[:0]
	}
	end := start + limit
	if end > total {
		end = total
	}
	return items[start:end]
}

// GetJobs 获取 Job 列表
func (b *batch) GetJobs(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
		}
	}
	items, err := service.ListJobsPreferLister(params.Cluster, client, queryNS)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取Job列表失败: %v", err), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 {
		allowSet := NamespaceListSet(allowed)
		filtered := items[:0]
		for _, it := range items {
			if allowSet[it.Namespace] {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	if params.FilterName != "" {
		filtered := items[:0]
		for _, it := range items {
			if strings.Contains(it.Name, params.FilterName) {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreationTimestamp.Time.After(items[j].CreationTimestamp.Time)
	})
	total := len(items)
	items = paginate(items, total, params.Limit, params.Page)
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Job列表成功", "data": gin.H{"items": items, "total": total}})
}

// GetCronJobs 获取 CronJob 列表
func (b *batch) GetCronJobs(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS = ""
		}
	}
	items, err := service.ListCronJobsPreferLister(params.Cluster, client, queryNS)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取CronJob列表失败: %v", err), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 {
		allowSet := NamespaceListSet(allowed)
		filtered := items[:0]
		for _, it := range items {
			if allowSet[it.Namespace] {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	if params.FilterName != "" {
		filtered := items[:0]
		for _, it := range items {
			if strings.Contains(it.Name, params.FilterName) {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreationTimestamp.Time.After(items[j].CreationTimestamp.Time)
	})
	total := len(items)
	items = paginate(items, total, params.Limit, params.Page)
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取CronJob列表成功", "data": gin.H{"items": items, "total": total}})
}
