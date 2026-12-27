package controller

import (
	"context"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"net/http"
	"sigs.k8s.io/yaml"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/service"
)

func int32Ptr(i int32) *int32 { return &i }

// Workload 工作负载通用写操作（新增，不改动现有任何路由/handler）。
var Workload workload

type workload struct{}

// ApplyYaml 以提交的 YAML 覆盖更新工作负载（kubectl apply/edit 语义），支持 deployment/statefulset/daemonset。
func (w *workload) ApplyYaml(ctx *gin.Context) {
	params := new(struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
		Yaml      string `json:"yaml"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	var err error
	switch strings.ToLower(params.Kind) {
	case "deployment":
		err = applyDeploymentYaml(client, params.Namespace, params.Name, params.Yaml)
	case "statefulset":
		err = applyStatefulSetYaml(client, params.Namespace, params.Name, params.Yaml)
	case "daemonset":
		err = applyDaemonSetYaml(client, params.Namespace, params.Name, params.Yaml)
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("不支持的工作负载类型: %s", params.Kind), "data": nil})
		return
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	logger.Info(fmt.Sprintf("已应用 %s %s/%s 的 YAML", params.Kind, params.Namespace, params.Name))
	ctx.JSON(http.StatusOK, gin.H{"msg": "应用 YAML 成功", "data": gin.H{"name": params.Name}})
}

// revisionInfo 版本历史条目
type revisionInfo struct {
	Revision          int64    `json:"revision"`
	Name              string   `json:"name"`
	Images            []string `json:"images"`
	Replicas          int32    `json:"replicas"`
	ReadyReplicas     int32    `json:"readyReplicas"`
	CreationTimestamp string   `json:"creationTimestamp"`
	Current           bool     `json:"current"`
}

const revisionAnno = "deployment.kubernetes.io/revision"

// GetDeploymentRevisions 列出 Deployment 的历史版本（来自其 ReplicaSet 的 revision 注解）。
func (w *workload) GetDeploymentRevisions(ctx *gin.Context) {
	params := new(struct {
		Name      string `form:"name"`
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	dep, err := service.GetDeploymentPreferLister(params.Cluster, client, params.Namespace, params.Name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取 Deployment 失败: %v", err), "data": nil})
		return
	}
	curRev := dep.Annotations[revisionAnno]
	rsList, err := ownedReplicaSets(params.Cluster, client, dep)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	items := make([]revisionInfo, 0, len(rsList))
	for _, rs := range rsList {
		var rev int64
		fmt.Sscanf(rs.Annotations[revisionAnno], "%d", &rev)
		images := make([]string, 0, len(rs.Spec.Template.Spec.Containers))
		for _, c := range rs.Spec.Template.Spec.Containers {
			images = append(images, c.Image)
		}
		items = append(items, revisionInfo{
			Revision:          rev,
			Name:              rs.Name,
			Images:            images,
			Replicas:          rs.Status.Replicas,
			ReadyReplicas:     rs.Status.ReadyReplicas,
			CreationTimestamp: rs.CreationTimestamp.Format("2006-01-02T15:04:05Z07:00"),
			Current:           rs.Annotations[revisionAnno] == curRev,
		})
	}
	// revision 降序
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].Revision > items[i].Revision {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取版本历史成功", "data": gin.H{"items": items, "total": len(items)}})
}

// RollbackDeployment 将 Deployment 回滚到指定 revision（复制对应 ReplicaSet 的 Pod 模板）。
func (w *workload) RollbackDeployment(ctx *gin.Context) {
	params := new(struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
		Revision  int64  `json:"revision"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	dep, err := client.AppsV1().Deployments(params.Namespace).Get(context.TODO(), params.Name, metav1.GetOptions{})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取 Deployment 失败: %v", err), "data": nil})
		return
	}
	rsList, err := ownedReplicaSets(params.Cluster, client, dep)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	var target *appsv1.ReplicaSet
	for i := range rsList {
		var rev int64
		fmt.Sscanf(rsList[i].Annotations[revisionAnno], "%d", &rev)
		if rev == params.Revision {
			target = &rsList[i]
			break
		}
	}
	if target == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"msg": fmt.Sprintf("未找到 revision %d", params.Revision), "data": nil})
		return
	}
	// 用目标 RS 的 Pod 模板覆盖（保留 labels/selector，由控制器重算 hash）
	template := target.Spec.Template.DeepCopy()
	delete(template.Labels, "pod-template-hash")
	dep.Spec.Template.Spec = template.Spec
	if _, err := client.AppsV1().Deployments(params.Namespace).Update(context.TODO(), dep, metav1.UpdateOptions{}); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("回滚失败: %v", err), "data": nil})
		return
	}
	logger.Info(fmt.Sprintf("Deployment %s/%s 已回滚到 revision %d", params.Namespace, params.Name, params.Revision))
	ctx.JSON(http.StatusOK, gin.H{"msg": fmt.Sprintf("已回滚到 revision %d", params.Revision), "data": nil})
}

// hpaView HPA 对前端的精简视图
type hpaView struct {
	Exists       bool   `json:"exists"`
	Name         string `json:"name"`
	MinReplicas  int32  `json:"minReplicas"`
	MaxReplicas  int32  `json:"maxReplicas"`
	TargetCPU    int32  `json:"targetCpu"`
	TargetMemory int32  `json:"targetMemory"`
	CurrentCPU   int32  `json:"currentCpu"`
}

// GetHpa 获取指定 Deployment 的 HPA（不存在返回 exists=false，不报错）。
func (w *workload) GetHpa(ctx *gin.Context) {
	params := new(struct {
		Name      string `form:"name"`
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	hpa, err := client.AutoscalingV2().HorizontalPodAutoscalers(params.Namespace).Get(context.TODO(), params.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			ctx.JSON(http.StatusOK, gin.H{"msg": "未配置 HPA", "data": hpaView{Exists: false}})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("获取 HPA 失败: %v", err), "data": nil})
		return
	}
	view := hpaView{Exists: true, Name: hpa.Name, MaxReplicas: hpa.Spec.MaxReplicas}
	if hpa.Spec.MinReplicas != nil {
		view.MinReplicas = *hpa.Spec.MinReplicas
	}
	for _, m := range hpa.Spec.Metrics {
		if m.Resource == nil || m.Resource.Target.AverageUtilization == nil {
			continue
		}
		if m.Resource.Name == corev1.ResourceCPU {
			view.TargetCPU = *m.Resource.Target.AverageUtilization
		} else if m.Resource.Name == corev1.ResourceMemory {
			view.TargetMemory = *m.Resource.Target.AverageUtilization
		}
	}
	for _, m := range hpa.Status.CurrentMetrics {
		if m.Resource != nil && m.Resource.Name == corev1.ResourceCPU && m.Resource.Current.AverageUtilization != nil {
			view.CurrentCPU = *m.Resource.Current.AverageUtilization
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 HPA 成功", "data": view})
}

// ApplyHpa 为 Deployment 创建/更新 HPA（按 CPU / 内存利用率）。HPA 与 Deployment 同名。
func (w *workload) ApplyHpa(ctx *gin.Context) {
	params := new(struct {
		Name         string `json:"name"`
		Namespace    string `json:"namespace"`
		Cluster      string `json:"cluster"`
		MinReplicas  int32  `json:"minReplicas"`
		MaxReplicas  int32  `json:"maxReplicas"`
		TargetCPU    int32  `json:"targetCpu"`
		TargetMemory int32  `json:"targetMemory"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if params.MaxReplicas < 1 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "maxReplicas 必须 >= 1", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	metrics := make([]autoscalingv2.MetricSpec, 0, 2)
	if params.TargetCPU > 0 {
		metrics = append(metrics, resourceMetric(corev1.ResourceCPU, params.TargetCPU))
	}
	if params.TargetMemory > 0 {
		metrics = append(metrics, resourceMetric(corev1.ResourceMemory, params.TargetMemory))
	}
	if len(metrics) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "至少需设置 CPU 或内存目标利用率", "data": nil})
		return
	}
	minR := params.MinReplicas
	if minR < 1 {
		minR = 1
	}
	api := client.AutoscalingV2().HorizontalPodAutoscalers(params.Namespace)
	existing, getErr := api.Get(context.TODO(), params.Name, metav1.GetOptions{})
	desiredSpec := autoscalingv2.HorizontalPodAutoscalerSpec{
		ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: params.Name},
		MinReplicas:    int32Ptr(minR),
		MaxReplicas:    params.MaxReplicas,
		Metrics:        metrics,
	}
	if getErr == nil {
		existing.Spec = desiredSpec
		if _, err := api.Update(context.TODO(), existing, metav1.UpdateOptions{}); err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("更新 HPA 失败: %v", err), "data": nil})
			return
		}
	} else if apierrors.IsNotFound(getErr) {
		hpa := &autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Name: params.Name, Namespace: params.Namespace},
			Spec:       desiredSpec,
		}
		if _, err := api.Create(context.TODO(), hpa, metav1.CreateOptions{}); err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("创建 HPA 失败: %v", err), "data": nil})
			return
		}
	} else {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("查询 HPA 失败: %v", getErr), "data": nil})
		return
	}
	logger.Info(fmt.Sprintf("已为 %s/%s 配置 HPA: min=%d max=%d cpu=%d mem=%d", params.Namespace, params.Name, minR, params.MaxReplicas, params.TargetCPU, params.TargetMemory))
	ctx.JSON(http.StatusOK, gin.H{"msg": "HPA 已保存", "data": nil})
}

// DeleteHpa 删除 Deployment 的 HPA。
func (w *workload) DeleteHpa(ctx *gin.Context) {
	params := new(struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	if err := client.AutoscalingV2().HorizontalPodAutoscalers(params.Namespace).Delete(context.TODO(), params.Name, metav1.DeleteOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			ctx.JSON(http.StatusOK, gin.H{"msg": "HPA 不存在", "data": nil})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("删除 HPA 失败: %v", err), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "HPA 已删除", "data": nil})
}

func resourceMetric(name corev1.ResourceName, utilization int32) autoscalingv2.MetricSpec {
	return autoscalingv2.MetricSpec{
		Type: autoscalingv2.ResourceMetricSourceType,
		Resource: &autoscalingv2.ResourceMetricSource{
			Name: name,
			Target: autoscalingv2.MetricTarget{
				Type:               autoscalingv2.UtilizationMetricType,
				AverageUtilization: int32Ptr(utilization),
			},
		},
	}
}

// ownedReplicaSets 返回归属指定 Deployment 的 ReplicaSet 列表。
func ownedReplicaSets(cluster string, client *kubernetes.Clientset, dep *appsv1.Deployment) ([]appsv1.ReplicaSet, error) {
	all, err := service.ListReplicaSetsPreferLister(nil, cluster, client, dep.Namespace)
	if err != nil {
		return nil, fmt.Errorf("获取 ReplicaSet 失败: %v", err)
	}
	owned := make([]appsv1.ReplicaSet, 0)
	for _, rs := range all {
		for _, o := range rs.OwnerReferences {
			if o.UID == dep.UID {
				owned = append(owned, rs)
				break
			}
		}
	}
	return owned, nil
}

func applyDeploymentYaml(client *kubernetes.Clientset, namespace, name, y string) error {
	var obj appsv1.Deployment
	if err := yaml.Unmarshal([]byte(y), &obj); err != nil {
		return fmt.Errorf("解析 YAML 失败: %v", err)
	}
	if name != "" && obj.Name != name {
		return fmt.Errorf("YAML 中的名称与目标不一致")
	}
	cur, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), obj.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("获取 Deployment 失败: %v", err)
	}
	obj.ResourceVersion = cur.ResourceVersion
	_, err = client.AppsV1().Deployments(namespace).Update(context.TODO(), &obj, metav1.UpdateOptions{})
	return err
}

func applyStatefulSetYaml(client *kubernetes.Clientset, namespace, name, y string) error {
	var obj appsv1.StatefulSet
	if err := yaml.Unmarshal([]byte(y), &obj); err != nil {
		return fmt.Errorf("解析 YAML 失败: %v", err)
	}
	if name != "" && obj.Name != name {
		return fmt.Errorf("YAML 中的名称与目标不一致")
	}
	cur, err := client.AppsV1().StatefulSets(namespace).Get(context.TODO(), obj.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("获取 StatefulSet 失败: %v", err)
	}
	obj.ResourceVersion = cur.ResourceVersion
	_, err = client.AppsV1().StatefulSets(namespace).Update(context.TODO(), &obj, metav1.UpdateOptions{})
	return err
}

func applyDaemonSetYaml(client *kubernetes.Clientset, namespace, name, y string) error {
	var obj appsv1.DaemonSet
	if err := yaml.Unmarshal([]byte(y), &obj); err != nil {
		return fmt.Errorf("解析 YAML 失败: %v", err)
	}
	if name != "" && obj.Name != name {
		return fmt.Errorf("YAML 中的名称与目标不一致")
	}
	cur, err := client.AppsV1().DaemonSets(namespace).Get(context.TODO(), obj.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("获取 DaemonSet 失败: %v", err)
	}
	obj.ResourceVersion = cur.ResourceVersion
	_, err = client.AppsV1().DaemonSets(namespace).Update(context.TODO(), &obj, metav1.UpdateOptions{})
	return err
}

// ScaleWorkload 通用工作负载扩缩容（支持 deployment / statefulset）
func (w *workload) ScaleWorkload(ctx *gin.Context) {
	params := new(struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
		Replicas  *int32 `json:"replicas"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.Name) == "" || strings.TrimSpace(params.Namespace) == "" || params.Replicas == nil || *params.Replicas < 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "参数非法：name、namespace 必填且 replicas >= 0", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	if err := scaleWorkloadByKind(client, params.Kind, params.Namespace, params.Name, *params.Replicas); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "扩缩容成功", "data": gin.H{"replicas": *params.Replicas}})
}

func scaleWorkloadByKind(client kubernetes.Interface, kind, namespace, name string, replicas int32) error {
	if replicas < 0 {
		return fmt.Errorf("replicas 不能小于 0")
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "deployment":
		dep, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("获取 Deployment 失败: %w", err)
		}
		dep.Spec.Replicas = int32Ptr(replicas)
		if _, err := client.AppsV1().Deployments(namespace).Update(context.TODO(), dep, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("扩缩容 Deployment 失败: %w", err)
		}
		return nil
	case "statefulset":
		sts, err := client.AppsV1().StatefulSets(namespace).Get(context.TODO(), name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("获取 StatefulSet 失败: %w", err)
		}
		sts.Spec.Replicas = int32Ptr(replicas)
		if _, err := client.AppsV1().StatefulSets(namespace).Update(context.TODO(), sts, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("扩缩容 StatefulSet 失败: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("不支持扩缩容的工作负载类型: %s", kind)
	}
}

// RestartWorkload 通用工作负载滚动重启（支持 deployment / statefulset / daemonset）
func (w *workload) RestartWorkload(ctx *gin.Context) {
	params := new(struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Cluster   string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.Name) == "" || strings.TrimSpace(params.Namespace) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "name 与 namespace 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	if err := restartWorkloadByKind(client, params.Kind, params.Namespace, params.Name); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已触发滚动重启", "data": nil})
}

func restartWorkloadByKind(client kubernetes.Interface, kind, namespace, name string) error {
	now := time.Now().Format(time.RFC3339)
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "deployment":
		dep, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("获取 Deployment 失败: %w", err)
		}
		if dep.Spec.Template.Annotations == nil {
			dep.Spec.Template.Annotations = map[string]string{}
		}
		dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = now
		if _, err := client.AppsV1().Deployments(namespace).Update(context.TODO(), dep, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("重启 Deployment 失败: %w", err)
		}
		return nil
	case "statefulset":
		sts, err := client.AppsV1().StatefulSets(namespace).Get(context.TODO(), name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("获取 StatefulSet 失败: %w", err)
		}
		if sts.Spec.Template.Annotations == nil {
			sts.Spec.Template.Annotations = map[string]string{}
		}
		sts.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = now
		if _, err := client.AppsV1().StatefulSets(namespace).Update(context.TODO(), sts, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("重启 StatefulSet 失败: %w", err)
		}
		return nil
	case "daemonset":
		ds, err := client.AppsV1().DaemonSets(namespace).Get(context.TODO(), name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("获取 DaemonSet 失败: %w", err)
		}
		if ds.Spec.Template.Annotations == nil {
			ds.Spec.Template.Annotations = map[string]string{}
		}
		ds.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = now
		if _, err := client.AppsV1().DaemonSets(namespace).Update(context.TODO(), ds, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("重启 DaemonSet 失败: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("不支持滚动重启的工作负载类型: %s", kind)
	}
}
