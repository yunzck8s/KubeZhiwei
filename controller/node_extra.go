package controller

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"github.com/yunzck8s/KubeZhiwei/service"
	"sigs.k8s.io/yaml"
)

// 本文件仅为 deployment 控制器追加节点详情/指标接口，不改动 controller/deployment.go 的现有方法。

// GetNodeDetail 获取节点完整详情（标签/污点/条件/容量等）
func (d *deployment) GetNodeDetail(ctx *gin.Context) {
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
	node, err := clientset.CoreV1().Nodes().Get(context.TODO(), params.NodeName, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("节点 %s 不存在", params.NodeName), "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取节点详情失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取节点详情成功", "data": node})
}

// GetAllNodes 获取集群全部节点（含带污点/已隔离节点）。
// 注意：现有 GET /api/k8s/node/list (Deployment.GetNodes) 已被改造为「只返回可调度节点」——
// 任何带污点的节点都会被过滤掉，专供节点亲和调度选择器使用。
// 本接口不做任何过滤，返回完整节点对象列表，供「节点」管理页展示全部节点（包括已隔离节点）。
func (d *deployment) GetAllNodes(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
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
	items, err := service.ListNodesPreferLister(params.Cluster, clientset)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取节点列表失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取节点列表成功",
		"data": gin.H{"items": items, "total": len(items)},
	})
}

// CordonNode 隔离/恢复调度（设置 spec.unschedulable）。unschedulable=true 为 cordon，false 为 uncordon。
func (d *deployment) CordonNode(ctx *gin.Context) {
	params := new(struct {
		NodeName      string `json:"node_name"`
		Cluster       string `json:"cluster"`
		Unschedulable bool   `json:"unschedulable"`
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
	node, err := clientset.CoreV1().Nodes().Get(context.TODO(), params.NodeName, metav1.GetOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取节点失败: %v", err), "data": nil})
		return
	}
	node.Spec.Unschedulable = params.Unschedulable
	if _, err := clientset.CoreV1().Nodes().Update(context.TODO(), node, metav1.UpdateOptions{}); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("更新节点失败: %v", err), "data": nil})
		return
	}
	action := "恢复调度"
	if params.Unschedulable {
		action = "隔离"
	}
	logger.Info(fmt.Sprintf("节点 %s 已%s", params.NodeName, action))
	ctx.JSON(http.StatusOK, gin.H{"msg": fmt.Sprintf("节点 %s 已%s", params.NodeName, action), "data": gin.H{"unschedulable": params.Unschedulable}})
}

func writeNodeOpError(ctx *gin.Context, nodeName, action string, err error) {
	var valErr *service.NodeValidationError
	if stderrors.As(err, &valErr) {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": valErr.Message, "data": nil})
		return
	}
	if errors.IsNotFound(err) {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("节点 %s 不存在", nodeName), "data": nil})
		return
	}
	ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("%s失败: %v", action, err), "data": nil})
}

// UpdateNodeLabels 校验并合并更新节点标签（自动保留系统只读标签）。
func (d *deployment) UpdateNodeLabels(ctx *gin.Context) {
	params := new(struct {
		NodeName string            `json:"node_name"`
		Cluster  string            `json:"cluster"`
		Labels   map[string]string `json:"labels"`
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
	updatedLabels, err := service.UpdateNodeLabels(clientset, params.NodeName, params.Labels)
	if err != nil {
		writeNodeOpError(ctx, params.NodeName, "更新节点标签", err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新节点标签成功", "data": updatedLabels})
}

// UpdateNodeTaints 校验并合并更新节点污点（自动保留受保护污点）。
func (d *deployment) UpdateNodeTaints(ctx *gin.Context) {
	params := new(struct {
		NodeName string                   `json:"node_name"`
		Cluster  string                   `json:"cluster"`
		Taints   []service.NodeTaintInput `json:"taints"`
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
	taints, err := service.UpdateNodeTaints(clientset, params.NodeName, params.Taints)
	if err != nil {
		writeNodeOpError(ctx, params.NodeName, "更新节点污点", err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新节点污点成功", "data": taints})
}

// DrainNode 排水：先 cordon，再删除该节点上的非 DaemonSet / 非镜像 Pod。
func (d *deployment) DrainNode(ctx *gin.Context) {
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
	// 1) cordon
	node, err := clientset.CoreV1().Nodes().Get(context.TODO(), params.NodeName, metav1.GetOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取节点失败: %v", err), "data": nil})
		return
	}
	if !node.Spec.Unschedulable {
		node.Spec.Unschedulable = true
		if _, err := clientset.CoreV1().Nodes().Update(context.TODO(), node, metav1.UpdateOptions{}); err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("cordon 节点失败: %v", err), "data": nil})
			return
		}
	}
	// 2) 列出该节点上的 Pod，逐个删除（跳过 DaemonSet 与静态镜像 Pod）
	pods, err := clientset.CoreV1().Pods("").List(context.TODO(), metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + params.NodeName,
	})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("列出节点 Pod 失败: %v", err), "data": nil})
		return
	}
	evicted, skipped := 0, 0
	for _, p := range pods.Items {
		if isDaemonSetPod(&p) || isMirrorPod(&p) {
			skipped++
			continue
		}
		if err := clientset.CoreV1().Pods(p.Namespace).Delete(context.TODO(), p.Name, metav1.DeleteOptions{}); err != nil {
			logger.Error(fmt.Sprintf("删除 Pod %s/%s 失败: %v", p.Namespace, p.Name, err))
			continue
		}
		evicted++
	}
	logger.Info(fmt.Sprintf("节点 %s 排水完成：驱逐 %d 个 Pod，跳过 %d 个（DaemonSet/镜像 Pod）", params.NodeName, evicted, skipped))
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  fmt.Sprintf("排水完成：驱逐 %d 个 Pod，跳过 %d 个", evicted, skipped),
		"data": gin.H{"evicted": evicted, "skipped": skipped},
	})
}

func isDaemonSetPod(p *corev1.Pod) bool {
	for _, o := range p.OwnerReferences {
		if o.Kind == "DaemonSet" {
			return true
		}
	}
	return false
}

func isMirrorPod(p *corev1.Pod) bool {
	_, ok := p.Annotations["kubernetes.io/config.mirror"]
	return ok
}

// ApplyNodeYaml 以提交的 YAML 覆盖更新节点对象（kubectl apply/edit 语义）。
func (d *deployment) ApplyNodeYaml(ctx *gin.Context) {
	params := new(struct {
		NodeName string `json:"node_name"`
		Cluster  string `json:"cluster"`
		Yaml     string `json:"yaml"`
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
	var node corev1.Node
	if err := yaml.Unmarshal([]byte(params.Yaml), &node); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("解析 YAML 失败: %v", err), "data": nil})
		return
	}
	if params.NodeName != "" && node.Name != params.NodeName {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "YAML 中的节点名称与目标不一致", "data": nil})
		return
	}
	// 以集群现有 resourceVersion 为准，避免冲突
	cur, err := clientset.CoreV1().Nodes().Get(context.TODO(), node.Name, metav1.GetOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取节点失败: %v", err), "data": nil})
		return
	}
	node.ResourceVersion = cur.ResourceVersion
	updated, err := clientset.CoreV1().Nodes().Update(context.TODO(), &node, metav1.UpdateOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("应用节点 YAML 失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "应用节点 YAML 成功", "data": gin.H{"name": updated.Name}})
}

// GetNodeMetrics 获取各节点实时 CPU/内存（来自 metrics.k8s.io，需 metrics-server）
func (d *deployment) GetNodeMetrics(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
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
	data, err := service.NodeMetrics.GetNodeMetrics(clientset)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取节点指标成功", "data": data})
}
