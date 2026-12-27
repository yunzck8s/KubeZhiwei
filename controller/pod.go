package controller

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
)

var Pod pod

type pod struct{}

// 获取pod列表
func (p *pod) GetPods(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		NodeName   string `form:"node_name"`
		SortBy     string `form:"sort_by"`
		SortOrder  string `form:"sort_order"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "pod.read")
	if !ok {
		return
	}
	//获取client
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	qLimit, qPage := params.Limit, params.Page
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS, qLimit, qPage = "", 0, 0
		}
	}
	//调用service方法，获取列表
	data, err := service.Pod.GetPodsWithOptions(client, service.PodListOptions{
		FilterName: params.FilterName,
		Namespace:  queryNS,
		NodeName:   params.NodeName,
		SortBy:     params.SortBy,
		SortOrder:  params.SortOrder,
		Limit:      qLimit,
		Page:       qPage,
	})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(p corev1.Pod) string { return p.Namespace }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod列表成功",
		"data": data,
	})
}

// 获取pod实时指标（CPU/内存用量，经 metrics.k8s.io）
func (p *pod) GetPodMetrics(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "pod.read")
	if !ok {
		return
	}
	//获取client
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
	//调用service方法，获取指标
	data, err := service.PodMetrics.GetPodMetrics(client, queryNS)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	if restrict && len(allowed) > 1 {
		allowSet := NamespaceListSet(allowed)
		filtered := make([]service.PodMetric, 0, len(data))
		for _, item := range data {
			if allowSet[item.Namespace] {
				filtered = append(filtered, item)
			}
		}
		data = filtered
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod指标成功",
		"data": data,
	})
}

// 获取pod详情
func (p *pod) GetPodDetail(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		PodName   string `form:"pod_name" binding:"required"`
		Namespace string `form:"namespace" binding:"required"`
		Cluster   string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	bindErr := ctx.ShouldBindQuery(params)
	podName := strings.TrimSpace(params.PodName)
	namespace := strings.TrimSpace(params.Namespace)
	if podName == "" || namespace == "" {
		var msg string
		switch {
		case podName == "" && namespace == "":
			msg = "缺少必填参数 pod_name、namespace（请指定命名空间和 Pod 名称）"
		case podName == "":
			msg = "缺少必填参数 pod_name（请指定 Pod 名称）"
		default:
			msg = "缺少必填参数 namespace（请指定命名空间）"
		}
		logger.Error(fmt.Sprintf("绑定参数失败, %s\n", msg))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  msg,
			"data": nil,
		})
		return
	}
	if bindErr != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", bindErr))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v", bindErr),
			"data": nil,
		})
		return
	}
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		msg := fmt.Sprintf("参数 namespace 非法: %s", strings.Join(errs, "; "))
		logger.Error(fmt.Sprintf("参数校验失败, %s\n", msg))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  msg,
			"data": nil,
		})
		return
	}
	if errs := validation.IsDNS1123Subdomain(podName); len(errs) > 0 {
		msg := fmt.Sprintf("参数 pod_name 非法: %s", strings.Join(errs, "; "))
		logger.Error(fmt.Sprintf("参数校验失败, %s\n", msg))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  msg,
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, namespace, "pod.read")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Pod.GetPodDetail(client, podName, namespace)
	if err != nil {
		if apierrors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{
				"msg":  fmt.Sprintf("Pod %s/%s 不存在", namespace, podName),
				"data": nil,
			})
			return
		}
		if apierrors.IsBadRequest(err) || apierrors.IsInvalid(err) {
			ctx.JSON(http.StatusBadRequest, gin.H{
				"msg":  err.Error(),
				"data": nil,
			})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	//测试更新pod使用
	//byte, _ := json.Marshal(data)
	//
	//ctx.JSON(http.StatusOK, gin.H{
	//	"msg": "获取Pod详情成功",
	//	"data": string(byte),
	//})
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod详情成功",
		"data": data,
	})
}

// 删除pod
func (p *pod) DeletePod(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		PodName   string `json:"pod_name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pod.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err := service.Pod.DeletePod(client, params.PodName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "删除Pod成功",
		"data": nil,
	})
}

// 更新pod
func (p *pod) UpdatePod(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		Namespace string `json:"namespace"`
		Content   string `json:"content"`
		Cluster   string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pod.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err := service.Pod.UpdatePod(client, params.Namespace, params.Content)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Pod成功",
		"data": nil,
	})
}

// 获取pod的容器
func (p *pod) GetPodContainer(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		PodName   string `form:"pod_name"`
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pod.read")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Pod.GetPodContainer(client, params.PodName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod容器成功",
		"data": data,
	})
}

// 获取pod容器日志
func (p *pod) GetPodLog(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	//previous/tail_lines 为增强参数：previous 仅 "true" 为真，tail_lines 默认 5000、上限 10000
	params := new(struct {
		ContainerName string `form:"container_name"`
		PodName       string `form:"pod_name"`
		Namespace     string `form:"namespace"`
		Cluster       string `form:"cluster"`
		Previous      string `form:"previous"`
		TailLines     string `form:"tail_lines"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//解析增强参数（不带参时行为与旧版一致）
	previous, tailLines, err := service.ParsePodLogOptions(params.Previous, params.TailLines)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "pod.log.read")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Pod.GetPodLog(client, params.ContainerName, params.PodName, params.Namespace, previous, tailLines)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Pod容器日志成功",
		"data": data,
	})
}
