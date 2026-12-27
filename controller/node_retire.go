package controller

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"k8s.io/apimachinery/pkg/api/errors"
	"github.com/yunzck8s/KubeZhiwei/service"
)

// 节点退役编排：永久 NoSchedule 污点 + 按名单命令式驱逐 + 钉死负载补容忍。
// 安全不变量：只允许修改 Node 的 Spec.Taints，绝不删除 Node 对象。

// RetireNodePreview 生成退役计划：节点上全部 Pod 分为 将驱逐/将保留/钉死/人工处理 四组
func (d *deployment) RetireNodePreview(ctx *gin.Context) {
	params := new(struct {
		NodeName string `json:"node_name"`
		Cluster  string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	clientset, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	plan, err := service.BuildRetirePlan(clientset, params.NodeName)
	if err != nil {
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("节点 %s 不存在", params.NodeName), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("生成退役计划失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "生成退役计划成功", "data": plan})
}

// RetireNodeExecute 执行退役：evict=true 立即驱逐业务 Pod，false 仅打污点+补容忍（Pod 重建后离开）
func (d *deployment) RetireNodeExecute(ctx *gin.Context) {
	params := new(struct {
		NodeName        string                         `json:"node_name"`
		Cluster         string                         `json:"cluster"`
		Evict           bool                           `json:"evict"`
		Force           bool                           `json:"force"`
		PinnedOverrides []service.RetirePinnedOverride `json:"pinned_overrides"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	clientset, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	result, err := service.ExecuteRetire(clientset, params.NodeName, params.Evict, params.Force, params.PinnedOverrides)
	if err != nil {
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("节点 %s 不存在", params.NodeName), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("执行节点退役失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "节点退役执行完成", "data": result})
}

// GetRetireNodeStatus 派生节点退役状态：污点在位/残留业务 Pod/钉死 Pod 容忍覆盖度
func (d *deployment) GetRetireNodeStatus(ctx *gin.Context) {
	params := new(struct {
		NodeName string `form:"node_name"`
		Cluster  string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	clientset, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	status, err := service.GetRetireStatus(clientset, params.NodeName)
	if err != nil {
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("节点 %s 不存在", params.NodeName), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取退役状态失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取退役状态成功", "data": status})
}
