package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
)

var Deployment deployment

type deployment struct{}

type DeploymentResp struct {
	Items []appsv1.Deployment `json:"items"`
	Total int                 `json:"total"`
}

// 定义Deployment 状态结构体
type DeploymentStatus struct {
	Name   string `json:"name"`
	IsReay bool   `json:"isReay"`
}

// DeploymentTagStatus 包含 Deployment 的镜像 Tag 和就绪状态
type DeploymentTagStatus struct {
	Tag     string `json:"tag"`
	IsReady bool   `json:"is_ready"`
}

// 定义Deployment创建的结构体
type DeployCreate struct {
	Name          string            `json:"name"`
	Namespace     string            `json:"namespace"`
	Replicas      int32             `json:"replicas"`
	Image         string            `json:"image"`
	Label         map[string]string `json:"label"`
	Cpu           string            `json:"cpu"`
	Memory        string            `json:"memory"`
	ContainerPort int32             `json:"container_port"`
	HealthCheck   bool              `json:"health_check"`
	HealthPath    string            `json:"health_path"`
	HostNetwork   bool              `json:"host_network"`
	HostPort      bool              `json:"host_port"`
	DNSPolicy     string            `json:"dns_policy"`
	Cluster       string            `json:"cluster"`
}

// 获取deployment列表（优化版：优先从 Lister 缓存获取）
func (d *deployment) GetDeployments(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (deploymentsResp *DeploymentResp, err error) {
	var deploymentItems []appsv1.Deployment

	// 尝试从 Lister 获取
	clusterName := GetClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerDeployments) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			var deployList []*appsv1.Deployment
			if namespace == "" {
				deployList, err = listers.Deployments.List(labels.Everything())
			} else {
				deployList, err = listers.Deployments.Deployments(namespace).List(labels.Everything())
			}
			if err == nil {
				deploymentItems = make([]appsv1.Deployment, len(deployList))
				for i, deploy := range deployList {
					deploymentItems[i] = *deploy
				}
			} else {
				logger.Warn(fmt.Sprintf("从 Lister 获取 Deployment 失败，回退到 API: %v", err))
			}
		}
	}

	// 回退到直接 API 调用
	if deploymentItems == nil {
		ctx, cancel := ContextHelper.WithDefaultTimeout()
		defer cancel()
		deploymentList, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			logger.Error(errors.New("获取Deployment列表失败, " + err.Error()))
			return nil, errors.New("获取Deployment列表失败, " + err.Error())
		}
		deploymentItems = deploymentList.Items
	}

	//将deploymentList中的deployment列表(Items)，放进dataselector对象中，进行排序
	selectableData := &dataSelector{
		GenericDataList: d.toCells(deploymentItems),
		dataSelectQuery: &DataSelectQuery{
			FilterQuery: &FilterQuery{Name: filterName},
			PaginateQuery: &PaginateQuery{
				Limit: limit,
				Page:  page,
			},
		},
	}

	filtered := selectableData.Filter()
	total := len(filtered.GenericDataList)
	data := filtered.Sort().Paginate()

	//将[]DataCell类型的deployment列表转为appsv1.deployment列表
	deployments := d.fromCells(data.GenericDataList)

	return &DeploymentResp{
		Items: deployments,
		Total: total,
	}, nil
}

// 获取deployment详情（优化版：优先从 Lister 缓存获取）
func (d *deployment) GetDeploymentDetail(client *kubernetes.Clientset, deploymentName, namespace string) (deploy *appsv1.Deployment, err error) {
	// 尝试从 Lister 获取
	clusterName := GetClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerDeployments) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			deploy, err := listers.Deployments.Deployments(namespace).Get(deploymentName)
			if err == nil {
				return deploy.DeepCopy(), nil
			}
			logger.Warn(fmt.Sprintf("从 Lister 获取 Deployment 详情失败，回退到 API: %v", err))
		}
	}

	// 回退到直接 API 调用
	ctx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	deploy, err = client.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Deployment详情失败, %v\n", err))
		return nil, errors.New(fmt.Sprintf("获取Deployment详情失败, %v\n", err))
	}

	return deploy, nil
}

// 获取deployment状态（优化版：优先从 Lister 缓存批量获取）
func (d *deployment) GetDeploymentStatus(client *kubernetes.Clientset, deploymentName string, namespace string) (map[string]bool, error) {
	deploysts := make(map[string]bool)
	deploymentNameArray := strings.Split(deploymentName, ",")

	// 尝试从 Lister 批量获取
	clusterName := GetClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerDeployments) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			allFromLister := true
			for _, deployName := range deploymentNameArray {
				deploy, err := listers.Deployments.Deployments(namespace).Get(deployName)
				if err != nil {
					allFromLister = false
					break
				}
				availableReplicas := deploy.Status.AvailableReplicas
				replicas := deploy.Status.Replicas
				deploysts[deployName] = availableReplicas == replicas
			}
			if allFromLister {
				return deploysts, nil
			}
			// 重置，使用 API 调用
			deploysts = make(map[string]bool)
		}
	}

	// 回退到直接 API 调用（带超时）
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	for _, deployName := range deploymentNameArray {
		deploy, err := client.AppsV1().Deployments(namespace).Get(ctx, deployName, metav1.GetOptions{})
		if err != nil {
			logger.Error(fmt.Sprintf("获取Deployment详情失败, %v\n", err))
			return nil, errors.New(fmt.Sprintf("获取Deployment详情失败, %v\n", err))
		}
		availableReplicas := deploy.Status.AvailableReplicas
		replicas := deploy.Status.Replicas
		deploysts[deployName] = availableReplicas == replicas
	}
	return deploysts, nil
}

// GetDeploymentTagAndStatus 批量获取 Deployment 的镜像 Tag 和就绪状态
// deploymentNames 为逗号分隔的 Deployment 名称列表
func (d *deployment) GetDeploymentTagAndStatus(client *kubernetes.Clientset, deploymentNames string, namespace string) (map[string]DeploymentTagStatus, error) {
	result := make(map[string]DeploymentTagStatus)
	deploymentNameArray := strings.Split(deploymentNames, ",")

	// 从镜像引用中提取 tag：取最后一个 ":" 之后的部分，且其中不含 "/"
	// 以避免误把 registry:port 前缀当成 tag（与 GracefulUpgradeDeployment 一致）。
	// 无 tag 时回退返回完整镜像。
	tagFromImage := func(image string) string {
		if i := strings.LastIndex(image, ":"); i >= 0 && !strings.Contains(image[i+1:], "/") {
			return image[i+1:]
		}
		return image
	}

	// 提取 Tag 的辅助函数：优先找与 Deployment 同名的容器，否则取第一个
	extractTag := func(deploy *appsv1.Deployment) string {
		containers := deploy.Spec.Template.Spec.Containers
		for _, c := range containers {
			if c.Name == deploy.Name {
				return tagFromImage(c.Image)
			}
		}
		if len(containers) > 0 {
			return tagFromImage(containers[0].Image)
		}
		return ""
	}

	// 就绪判断：AvailableReplicas == Replicas 且 Replicas > 0
	checkReady := func(deploy *appsv1.Deployment) bool {
		r := deploy.Status.Replicas
		return r > 0 && deploy.Status.AvailableReplicas == r
	}

	// 尝试从 Informer 缓存批量获取
	clusterName := GetClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerDeployments) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			allFromLister := true
			for _, name := range deploymentNameArray {
				deploy, err := listers.Deployments.Deployments(namespace).Get(name)
				if err != nil {
					allFromLister = false
					break
				}
				result[name] = DeploymentTagStatus{
					Tag:     extractTag(deploy),
					IsReady: checkReady(deploy),
				}
			}
			if allFromLister {
				return result, nil
			}
			// 重置，使用 API 调用
			result = make(map[string]DeploymentTagStatus)
		}
	}

	// 回退到直接 API 调用（带超时）
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	for _, name := range deploymentNameArray {
		deploy, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			logger.Error(fmt.Sprintf("获取Deployment详情失败, %v\n", err))
			return nil, fmt.Errorf("获取Deployment详情失败, %v", err)
		}
		result[name] = DeploymentTagStatus{
			Tag:     extractTag(deploy),
			IsReady: checkReady(deploy),
		}
	}
	return result, nil
}

// 更新deployment
func (d *deployment) UpdateDeployment(client *kubernetes.Clientset, namespace, content string) (err error) {
	var deploy = &appsv1.Deployment{}
	err = json.Unmarshal([]byte(content), deploy)
	if err != nil {
		logger.Error(fmt.Sprintf("反序列化失败, %v\n", err))
		return errors.New(fmt.Sprintf("反序列化失败, %v\n", err))
	}

	_, err = client.AppsV1().Deployments(namespace).Update(context.TODO(), deploy, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("更新Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("更新Deployment失败, %v\n", err))
	}
	return nil
}

// 删除deployment
func (d *deployment) DeleteDeployment(client *kubernetes.Clientset, deploymentName, namespace string) (err error) {
	err = client.AppsV1().Deployments(namespace).Delete(context.TODO(), deploymentName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("删除Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("删除Deployment失败, %v\n", err))
	}

	return nil
}

// AffinityValidationError 表示亲和入参为空或目标节点不可调度的客户端校验错误（对应 HTTP 400）。
type AffinityValidationError struct {
	Message string
}

func (e *AffinityValidationError) Error() string {
	return e.Message
}

func normalizeNodeNames(raw []string) []string {
	result := make([]string, 0)
	seen := make(map[string]struct{})
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			if _, exists := seen[name]; exists {
				continue
			}
			seen[name] = struct{}{}
			result = append(result, name)
		}
	}
	return result
}

func isHostnameAffinityExpr(expr corev1.NodeSelectorRequirement) bool {
	return (expr.Key == corev1.LabelHostname || expr.Key == "kubernetes.io/hostname") &&
		expr.Operator == corev1.NodeSelectorOpIn
}

func extractHostnameAffinityNodes(aff *corev1.Affinity) []string {
	if aff == nil || aff.NodeAffinity == nil || aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return []string{}
	}
	var raw []string
	for _, term := range aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, expr := range term.MatchExpressions {
			if isHostnameAffinityExpr(expr) {
				raw = append(raw, expr.Values...)
			}
		}
	}
	return normalizeNodeNames(raw)
}

// GetSchedulableNodes 获取可调度节点列表（过滤 Unschedulable 与带污点的节点）
func (d *deployment) GetSchedulableNodes(client kubernetes.Interface) ([]string, error) {
	nodes, err := ListNodesPreferLister("", client)
	if err != nil {
		return nil, err
	}
	nodeNames := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node.Spec.Unschedulable || len(node.Spec.Taints) > 0 {
			continue
		}
		nodeNames = append(nodeNames, node.Name)
	}
	return nodeNames, nil
}

// SetDeploymentNodeAffinity 设置 Deployment 多节点硬亲和（全量覆盖 hostname In 规则，保留 PodAffinity/PodAntiAffinity 与 Preferred 规则）
func (d *deployment) SetDeploymentNodeAffinity(client kubernetes.Interface, deploymentName, namespace string, rawNodes []string) ([]string, error) {
	deploymentName = strings.TrimSpace(deploymentName)
	namespace = strings.TrimSpace(namespace)
	if deploymentName == "" || namespace == "" {
		return nil, &AffinityValidationError{Message: "deploymentName 和 namespace 不能为空"}
	}

	nodeNames := normalizeNodeNames(rawNodes)
	if len(nodeNames) == 0 {
		return nil, &AffinityValidationError{Message: "至少需要指定一个有效的节点名称"}
	}

	nodes, err := ListNodesPreferLister("", client)
	if err != nil {
		return nil, err
	}
	nodeMap := make(map[string]*corev1.Node, len(nodes))
	for i := range nodes {
		node := &nodes[i]
		nodeMap[node.Name] = node
	}

	var reasons []string
	for _, name := range nodeNames {
		node, exists := nodeMap[name]
		if !exists {
			reasons = append(reasons, fmt.Sprintf("节点 %s 不存在", name))
			continue
		}
		if node.Spec.Unschedulable {
			reasons = append(reasons, fmt.Sprintf("节点 %s 已暂停调度(Unschedulable)", name))
		}
		if len(node.Spec.Taints) > 0 {
			reasons = append(reasons, fmt.Sprintf("节点 %s 存在污点不可调度", name))
		}
	}
	if len(reasons) > 0 {
		return nil, &AffinityValidationError{Message: "目标节点不可调度: " + strings.Join(reasons, "; ")}
	}

	dep, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	if dep.Spec.Template.Spec.Affinity == nil {
		dep.Spec.Template.Spec.Affinity = &corev1.Affinity{}
	}
	if dep.Spec.Template.Spec.Affinity.NodeAffinity == nil {
		dep.Spec.Template.Spec.Affinity.NodeAffinity = &corev1.NodeAffinity{}
	}
	dep.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = &corev1.NodeSelector{
		NodeSelectorTerms: []corev1.NodeSelectorTerm{
			{
				MatchExpressions: []corev1.NodeSelectorRequirement{
					{
						Key:      corev1.LabelHostname,
						Operator: corev1.NodeSelectorOpIn,
						Values:   nodeNames,
					},
				},
			},
		},
	}

	if _, err := client.AppsV1().Deployments(namespace).Update(context.TODO(), dep, metav1.UpdateOptions{}); err != nil {
		return nil, err
	}
	return nodeNames, nil
}

// RemoveDeploymentNodeAffinity 取消 Deployment 节点亲和（rawRemoveNodes 为空时清空全部 NodeAffinity；非空时仅从 hostname In 列表中移除指定节点）
func (d *deployment) RemoveDeploymentNodeAffinity(client kubernetes.Interface, deploymentName, namespace string, rawRemoveNodes []string) ([]string, error) {
	deploymentName = strings.TrimSpace(deploymentName)
	namespace = strings.TrimSpace(namespace)
	if deploymentName == "" || namespace == "" {
		return nil, &AffinityValidationError{Message: "deploymentName 和 namespace 不能为空"}
	}

	removeNodes := normalizeNodeNames(rawRemoveNodes)

	dep, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	aff := dep.Spec.Template.Spec.Affinity
	if len(removeNodes) == 0 {
		if aff != nil {
			aff.NodeAffinity = nil
			if aff.PodAffinity == nil && aff.PodAntiAffinity == nil {
				dep.Spec.Template.Spec.Affinity = nil
			}
		}
	} else if aff != nil && aff.NodeAffinity != nil {
		removeSet := make(map[string]struct{}, len(removeNodes))
		for _, n := range removeNodes {
			removeSet[n] = struct{}{}
		}
		if req := aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution; req != nil {
			keptTerms := make([]corev1.NodeSelectorTerm, 0, len(req.NodeSelectorTerms))
			for _, term := range req.NodeSelectorTerms {
				keptExprs := make([]corev1.NodeSelectorRequirement, 0, len(term.MatchExpressions))
				for _, expr := range term.MatchExpressions {
					if isHostnameAffinityExpr(expr) {
						keptValues := make([]string, 0, len(expr.Values))
						for _, val := range expr.Values {
							trimmed := strings.TrimSpace(val)
							if trimmed == "" {
								continue
							}
							if _, shouldRemove := removeSet[trimmed]; !shouldRemove {
								keptValues = append(keptValues, trimmed)
							}
						}
						if len(keptValues) > 0 {
							expr.Values = keptValues
							keptExprs = append(keptExprs, expr)
						}
					} else {
						keptExprs = append(keptExprs, expr)
					}
				}
				term.MatchExpressions = keptExprs
				if len(term.MatchExpressions) > 0 || len(term.MatchFields) > 0 {
					keptTerms = append(keptTerms, term)
				}
			}
			if len(keptTerms) > 0 {
				req.NodeSelectorTerms = keptTerms
			} else {
				aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = nil
			}
		}
		if aff.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil &&
			len(aff.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution) == 0 {
			aff.NodeAffinity = nil
		}
		if aff.NodeAffinity == nil && aff.PodAffinity == nil && aff.PodAntiAffinity == nil {
			dep.Spec.Template.Spec.Affinity = nil
		}
	}

	if _, err := client.AppsV1().Deployments(namespace).Update(context.TODO(), dep, metav1.UpdateOptions{}); err != nil {
		return nil, err
	}
	return extractHostnameAffinityNodes(dep.Spec.Template.Spec.Affinity), nil
}

// 修改Deployment副本数
func (d *deployment) ScaleDeployment(client *kubernetes.Clientset, deploymentName, namespace string, scaleNum int) (replica int32, err error) {
	//获取aotuscalingv1.Scale类型的对象，能点出当前的副本数
	scale, err := client.AppsV1().Deployments(namespace).GetScale(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Deployment副本信息失败, %v\n", err))
		return 0, errors.New(fmt.Sprintf("获取Deployment副本信息失败, %v\n", err))
	}
	//修改副本数
	scale.Spec.Replicas = int32(scaleNum)
	//副本副本数，传入scale对象
	newScale, err := client.AppsV1().Deployments(namespace).UpdateScale(context.TODO(), deploymentName, scale, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("更新Deployment副本信息失败, %v\n", err))
		return 0, errors.New(fmt.Sprintf("更新Deployment副本信息失败, %v\n", err))
	}
	return newScale.Spec.Replicas, nil
}

// 重启Deployment
func (d *deployment) RestartDeployment(client *kubernetes.Clientset, deploymentName, namespace string) (err error) {
	//通过patch方法实现重启
	//此功能等同于一下kubectl命令
	//kubectl deployment ${service} -p \
	//'{"spec":{"template":{"spec":{"containers":[{"name":"'"${service}"'","env":[{"name":"RESTART_","value":"'$(date +%s)'"}]}]}}}}'

	//使用patchData Map组装数据
	patchData := map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"containers": []map[string]interface{}{
						{"name": deploymentName,
							"env": []map[string]string{{
								"name":  "RESTART_",
								"value": strconv.FormatInt(time.Now().Unix(), 10),
							}},
						},
					},
				},
			},
		},
	}
	//序列化成字符串
	patchByte, err := json.Marshal(patchData)
	if err != nil {
		logger.Error(fmt.Sprintf("序列化失败, %v\n", err))
		return errors.New(fmt.Sprintf("序列化失败, %v\n", err))
	}
	//调用patch方法更新deployment
	_, err = client.AppsV1().Deployments(namespace).Patch(context.TODO(), deploymentName,
		"application/strategic-merge-patch+json", patchByte, metav1.PatchOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("重启Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("重启Deployment失败, %v\n", err))
	}
	return nil
}

// 创建Deployment
func (d *deployment) CreateDeployment(client kubernetes.Interface, data *DeployCreate) (err error) {
	containerPort := data.ContainerPort
	if containerPort <= 0 {
		containerPort = 80
	}
	var hostPort int32
	if data.HostNetwork && data.HostPort && containerPort > 0 && containerPort <= 65535 {
		hostPort = containerPort
	}
	//将data中的属性组装成appsv1.Deployment对象
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      data.Name,
			Namespace: data.Namespace,
			Labels:    data.Label,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &data.Replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: data.Label,
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Name:   data.Name,
					Labels: data.Label,
				},
				Spec: corev1.PodSpec{
					HostNetwork: data.HostNetwork,
					Containers: []corev1.Container{
						{
							Name:  data.Name,
							Image: data.Image,
							Ports: []corev1.ContainerPort{
								{
									Name:          "http",
									Protocol:      corev1.ProtocolTCP,
									ContainerPort: containerPort,
									HostPort:      hostPort,
								},
							},
						},
					},
				},
			},
		},
		Status: appsv1.DeploymentStatus{},
	}
	switch corev1.DNSPolicy(strings.TrimSpace(data.DNSPolicy)) {
	case corev1.DNSClusterFirst, corev1.DNSClusterFirstWithHostNet, corev1.DNSDefault, corev1.DNSNone:
		deployment.Spec.Template.Spec.DNSPolicy = corev1.DNSPolicy(strings.TrimSpace(data.DNSPolicy))
	default:
		if data.HostNetwork {
			deployment.Spec.Template.Spec.DNSPolicy = corev1.DNSClusterFirstWithHostNet
		}
	}
	//判断是否打开健康检查功能，若打开，则定义ReadinessProbe和LivenessProbe
	if data.HealthCheck {
		deployment.Spec.Template.Spec.Containers[0].ReadinessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: data.HealthPath,
					//intstr.IntOrString的作用是端口可以定义为整行，也可以定义为字符串
					//type=0表示整行，使用intVal
					//type=1表示字符串，使用strVal
					Port: intstr.IntOrString{
						Type:   0,
						IntVal: containerPort,
					},
				},
			},
			//初始化等待时间
			InitialDelaySeconds: 5,
			//超时时间
			TimeoutSeconds: 15,
			//执行间隔
			PeriodSeconds: 5,
		}
		deployment.Spec.Template.Spec.Containers[0].LivenessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: data.HealthPath,
					//intstr.IntOrString的作用是端口可以定义为整行，也可以定义为字符串
					//type=0表示整行，使用intVal
					//type=1表示字符串，使用strVal
					Port: intstr.IntOrString{
						Type:   0,
						IntVal: containerPort,
					},
				},
			},
			//初始化等待时间
			InitialDelaySeconds: 15,
			//超时时间
			TimeoutSeconds: 15,
			//执行间隔
			PeriodSeconds: 5,
		}
	}
	//定义容器的limit和request资源
	deployment.Spec.Template.Spec.Containers[0].Resources.Limits =
		map[corev1.ResourceName]resource.Quantity{
			corev1.ResourceCPU:    resource.MustParse(data.Cpu),
			corev1.ResourceMemory: resource.MustParse(data.Memory),
		}
	deployment.Spec.Template.Spec.Containers[0].Resources.Requests =
		map[corev1.ResourceName]resource.Quantity{
			corev1.ResourceCPU:    resource.MustParse(data.Cpu),
			corev1.ResourceMemory: resource.MustParse(data.Memory),
		}
	//创建deployment
	_, err = client.AppsV1().Deployments(data.Namespace).Create(context.TODO(), deployment, metav1.CreateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("创建Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("创建Deployment失败, %v\n", err))
	}
	return nil
}

// 添加hostAlias字段
func (d *deployment) AddHostAlias(client *kubernetes.Clientset, hostAliasMap map[string][]string, deploymentName, namespace string) error {
	deploy, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Deployment失败, %v\n", err))
		return err
	}

	// 获取现有的 hostAliases
	existingHostAliases := deploy.Spec.Template.Spec.HostAliases

	// 创建一个 map 用于合并相同 IP 的域名
	mergedAliases := make(map[string][]string)

	// 先添加现有的 hostAliases
	for _, alias := range existingHostAliases {
		mergedAliases[alias.IP] = alias.Hostnames
	}

	// 合并新的 hostAliases，相同 IP 的情况下会覆盖原有域名
	for ip, hostnames := range hostAliasMap {
		mergedAliases[ip] = hostnames
	}

	// 将合并后的 map 转换为 HostAlias 数组
	var hostAliases []corev1.HostAlias
	for ip, hostnames := range mergedAliases {
		hostAliases = append(hostAliases, corev1.HostAlias{
			IP:        ip,
			Hostnames: hostnames,
		})
	}

	// 更新 hostAliases
	deploy.Spec.Template.Spec.HostAliases = hostAliases

	// 更新 deployment
	_, err = client.AppsV1().Deployments(namespace).Update(context.TODO(), deploy, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("更新Deployment失败, %v\n", err))
		return err
	}
	return nil
}

// 更新deployment env
func (d *deployment) UpdateDeployEnv(client *kubernetes.Clientset, env map[string]string, deploymentName, namespace string) (err error) {
	deploy, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		log.Fatal(err)
	}

	containerIndex := -1
	for i, container := range deploy.Spec.Template.Spec.Containers {
		if container.Name == deploymentName {
			containerIndex = i
			break
		}
	}

	if containerIndex == -1 {
		return fmt.Errorf("container %s not found in deployment %s", deploymentName, deploymentName)
	}

	for key, value := range env {
		newEnv := corev1.EnvVar{
			Name:  key,
			Value: value,
		}

		isUpdated := false
		for j, envVar := range deploy.Spec.Template.Spec.Containers[containerIndex].Env {
			if envVar.Name == key {
				deploy.Spec.Template.Spec.Containers[containerIndex].Env[j].Value = value
				isUpdated = true
				break
			}
		}

		if !isUpdated {
			deploy.Spec.Template.Spec.Containers[containerIndex].Env = append(deploy.Spec.Template.Spec.Containers[containerIndex].Env, newEnv)
		}
	}

	_, err = client.AppsV1().Deployments(namespace).Update(context.Background(), deploy, metav1.UpdateOptions{})
	if err != nil {
		fmt.Printf("Error updating Deployment: %v\n", err)
		return err
	}

	return nil
}

// 更新deployment镜像tag
func (d *deployment) UpdateDeployImage(client *kubernetes.Clientset, deploymentName, namespace, imageTag string) (err error) {
	deploy, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		log.Fatal(err)
	}

	containerIndex := -1
	for i, container := range deploy.Spec.Template.Spec.Containers {
		if container.Name == deploymentName {
			containerIndex = i
			break
		}
	}

	if containerIndex == -1 {
		return fmt.Errorf("container %s not found in deployment %s", deploymentName, deploymentName)
	}

	// 获取当前镜像名称
	currentImage := deploy.Spec.Template.Spec.Containers[containerIndex].Image
	// 分割镜像名和tag
	imageParts := strings.Split(currentImage, ":")
	if len(imageParts) != 2 {
		return fmt.Errorf("invalid image format: %s", currentImage)
	}

	// 更新镜像tag
	newImage := fmt.Sprintf("%s:%s", imageParts[0], imageTag)
	deploy.Spec.Template.Spec.Containers[containerIndex].Image = newImage

	// 更新deployment
	_, err = client.AppsV1().Deployments(namespace).Update(context.Background(), deploy, metav1.UpdateOptions{})
	if err != nil {
		fmt.Printf("Error updating Deployment: %v\n", err)
		return err
	}

	fmt.Printf("Successfully updated image to: %s\n", newImage)
	return nil
}

// 批量删除env
func (d *deployment) DeleteDeployEnv(client *kubernetes.Clientset, deploymentName, namespace string, deleteVars []string) (err error) {
	// 获取 Deployment
	deploy, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		log.Fatal(err)
	}

	containerIndex := -1
	for i, container := range deploy.Spec.Template.Spec.Containers {
		if container.Name == deploymentName {
			containerIndex = i
			break
		}
	}

	if containerIndex == -1 {
		return fmt.Errorf("container %s not found in deployment %s", deploymentName, deploymentName)
	}

	// 处理删除环境变量的逻辑
	existingEnv := deploy.Spec.Template.Spec.Containers[containerIndex].Env
	var updatedEnv []corev1.EnvVar

	for _, envVar := range existingEnv {
		shouldDelete := false
		for _, deleteVar := range deleteVars {
			if envVar.Name == deleteVar {
				shouldDelete = true
				break
			}
		}
		if !shouldDelete {
			updatedEnv = append(updatedEnv, envVar)
		}
	}

	// 更新 Deployment 的环境变量
	deploy.Spec.Template.Spec.Containers[containerIndex].Env = updatedEnv

	// 更新 Deployment 到 Kubernetes
	_, err = client.AppsV1().Deployments(namespace).Update(context.Background(), deploy, metav1.UpdateOptions{})
	if err != nil {
		fmt.Printf("Error updating Deployment: %v\n", err)
		return err
	}

	fmt.Println("Environment variables deleted successfully.")
	return nil
}

func (d *deployment) BatchUpdateDeployment(client kubernetes.Interface, deploymentName, namespace string, updates map[string]interface{}) (err error) {
	// 非空校验逻辑开始
	if deploymentName == "" || namespace == "" || client == nil || updates == nil {
		logger.Warn("检测到空参数，跳过部分或全部操作")
		return nil
	}
	// 非空校验逻辑结束

	deployment, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("获取Deployment失败, %v\n", err))
	}

	// 查找容器索引 - 修复逻辑，支持容器名与部署名不同的情况
	containerIndex := -1
	// 记录调试信息
	logger.Info(fmt.Sprintf("开始查找容器，部署名: %s，容器总数: %d", deploymentName, len(deployment.Spec.Template.Spec.Containers)))

	// 首先尝试按照部署名查找容器
	for i, container := range deployment.Spec.Template.Spec.Containers {
		logger.Info(fmt.Sprintf("检查容器[%d]: %s", i, container.Name))
		if container.Name == deploymentName {
			containerIndex = i
			logger.Info(fmt.Sprintf("找到匹配容器[%d]: %s", i, container.Name))
			break
		}
	}

	// 如果按部署名没找到，使用第一个容器作为默认值
	if containerIndex == -1 {
		if len(deployment.Spec.Template.Spec.Containers) > 0 {
			containerIndex = 0
			logger.Info(fmt.Sprintf("未找到同名容器，使用第一个容器[0]: %s", deployment.Spec.Template.Spec.Containers[0].Name))
		} else {
			return fmt.Errorf("deployment %s 中没有找到任何容器", deploymentName)
		}
	}

	// Apply updates based on the provided map
	if envInterface, ok := updates["env"]; ok {
		if env, ok := envInterface.(map[string]interface{}); ok {
			for key, val := range env {
				if value, ok := val.(string); ok {
					newEnv := corev1.EnvVar{
						Name:  key,
						Value: value,
					}
					isUpdated := false
					for j, envVar := range deployment.Spec.Template.Spec.Containers[containerIndex].Env {
						if envVar.Name == key {
							deployment.Spec.Template.Spec.Containers[containerIndex].Env[j].Value = value
							isUpdated = true
							break
						}
					}
					if !isUpdated {
						deployment.Spec.Template.Spec.Containers[containerIndex].Env = append(deployment.Spec.Template.Spec.Containers[containerIndex].Env, newEnv)
					}
				} else {
					logger.Warn(fmt.Sprintf("环境变量 %s 的值类型断言失败，跳过", key))
				}
			}
		} else {
			logger.Warn("env 类型断言失败，跳过环境变量更新")
		}
	}

	if deleteEnvInterface, ok := updates["deleteEnv"]; ok {
		if deleteEnvSlice, ok := deleteEnvInterface.([]interface{}); ok {
			var deleteEnv []string
			for _, val := range deleteEnvSlice {
				if strVal, ok := val.(string); ok {
					deleteEnv = append(deleteEnv, strVal)
				} else {
					logger.Warn(fmt.Sprintf("删除环境变量 %s 的值类型断言失败，跳过", val))
				}
			}
			existingEnv := deployment.Spec.Template.Spec.Containers[containerIndex].Env
			var updatedEnv []corev1.EnvVar
			for _, envVar := range existingEnv {
				shouldDelete := false
				for _, deleteVar := range deleteEnv {
					if envVar.Name == deleteVar {
						shouldDelete = true
						break
					}
				}
				if !shouldDelete {
					updatedEnv = append(updatedEnv, envVar)
				}
			}
			deployment.Spec.Template.Spec.Containers[containerIndex].Env = updatedEnv
		} else {
			logger.Warn("deleteEnv 类型断言失败，跳过删除环境变量")
		}
	}

	if imageTagInterface, ok := updates["imageTag"]; ok {
		imageTag, ok := imageTagInterface.(string)
		if !ok {
			logger.Warn("imageTag 类型断言失败，跳过镜像更新")
		} else if imageTag != "" {
			currentImage := deployment.Spec.Template.Spec.Containers[containerIndex].Image
			imageParts := strings.Split(currentImage, ":")
			if len(imageParts) == 2 {
				newImage := fmt.Sprintf("%s:%s", imageParts[0], imageTag)
				deployment.Spec.Template.Spec.Containers[containerIndex].Image = newImage
			}
		}
	}
	// 资源更新逻辑：支持单独传递rcpu或rmem，CPU不能为0，lmem要比rmem大
	if resourcesInterface, ok := updates["resources"]; ok {
		resources, ok := resourcesInterface.(map[string]interface{})
		if !ok {
			logger.Warn("resources 类型断言失败，跳过资源更新")
		} else {
			var rcpu, rmem, lcpu, lmem string
			var rcpuOk, rmemOk, lcpuOk, lmemOk bool

			// 解析请求资源
			if rcpuInterface, ok := resources["rcpu"]; ok {
				rcpu, rcpuOk = rcpuInterface.(string)
			}
			if rmemInterface, ok := resources["rmem"]; ok {
				rmem, rmemOk = rmemInterface.(string)
			}

			// 处理请求资源更新（支持单独传递；显式空字符串表示删除对应资源项）
			if rcpuOk || rmemOk {
				if deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests == nil {
					deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests = make(map[corev1.ResourceName]resource.Quantity)
				}

				// 更新CPU请求
				if rcpuOk {
					if rcpu == "" {
						delete(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests, corev1.ResourceCPU)
					} else {
						rcpuQuantity, err := resource.ParseQuantity(rcpu)
						if err != nil {
							logger.Warn(fmt.Sprintf("解析请求CPU失败: rcpu=%v, error=%v", rcpu, err))
						} else if rcpuQuantity.IsZero() {
							logger.Warn("CPU请求不能为0，跳过CPU请求更新")
						} else {
							deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests[corev1.ResourceCPU] = rcpuQuantity
						}
					}
				}

				// 更新内存请求
				if rmemOk {
					if rmem == "" {
						delete(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests, corev1.ResourceMemory)
					} else {
						rmemQuantity, err := resource.ParseQuantity(rmem)
						if err != nil {
							logger.Warn(fmt.Sprintf("解析请求内存失败: rmem=%v, error=%v", rmem, err))
						} else {
							deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests[corev1.ResourceMemory] = rmemQuantity
						}
					}
				}

				if len(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests) == 0 {
					deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests = nil
				}
			}

			// 解析限制资源
			if lcpuInterface, ok := resources["lcpu"]; ok {
				lcpu, lcpuOk = lcpuInterface.(string)
			}
			if lmemInterface, ok := resources["lmem"]; ok {
				lmem, lmemOk = lmemInterface.(string)
			}

			// 处理限制资源更新（支持单独传递；显式空字符串表示删除对应资源项）
			if lcpuOk || lmemOk {
				if deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits == nil {
					deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits = make(map[corev1.ResourceName]resource.Quantity)
				}

				// 更新CPU限制
				if lcpuOk {
					if lcpu == "" {
						delete(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits, corev1.ResourceCPU)
					} else {
						lcpuQuantity, err := resource.ParseQuantity(lcpu)
						if err != nil {
							logger.Warn(fmt.Sprintf("解析限制CPU失败: lcpu=%v, error=%v", lcpu, err))
						} else if lcpuQuantity.IsZero() {
							logger.Warn("CPU限制不能为0，跳过CPU限制更新")
						} else {
							deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits[corev1.ResourceCPU] = lcpuQuantity
						}
					}
				}

				// 更新内存限制（需要验证lmem > rmem）
				if lmemOk {
					if lmem == "" {
						delete(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits, corev1.ResourceMemory)
					} else {
						lmemQuantity, err := resource.ParseQuantity(lmem)
						if err != nil {
							logger.Warn(fmt.Sprintf("解析限制内存失败: lmem=%v, error=%v", lmem, err))
						} else {
							// 检查lmem是否大于rmem
							var rmemQuantity resource.Quantity
							if rmemOk && rmem != "" {
								rmemQuantity, _ = resource.ParseQuantity(rmem)
							} else if deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests != nil {
								rmemQuantity = deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Requests[corev1.ResourceMemory]
							}

							if !rmemQuantity.IsZero() && lmemQuantity.Cmp(rmemQuantity) <= 0 {
								logger.Warn(fmt.Sprintf("内存限制(%v)必须大于内存请求(%v)，跳过内存限制更新", lmem, rmemQuantity.String()))
							} else {
								deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits[corev1.ResourceMemory] = lmemQuantity
							}
						}
					}
				}

				if len(deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits) == 0 {
					deployment.Spec.Template.Spec.Containers[containerIndex].Resources.Limits = nil
				}
			}
		}
	}

	// 主机别名配置逻辑 - 支持增加和删除hostAlias
	if hostAliasMapInterface, ok := updates["hostAliasMap"]; ok {
		hostAliasMap, ok := hostAliasMapInterface.(map[string]interface{})
		if !ok {
			logger.Warn("hostAliasMap 类型断言失败，跳过主机别名更新")
		} else {
			// 获取现有的主机别名配置
			existingHostAliases := deployment.Spec.Template.Spec.HostAliases
			mergedAliases := make(map[string][]string)

			// 将现有的主机别名加载到map中，便于操作
			for _, alias := range existingHostAliases {
				mergedAliases[alias.IP] = alias.Hostnames
			}

			// 处理新增和更新的主机别名
			for ip, hostnamesInterface := range hostAliasMap {
				// 检查是否为删除操作（传入null或空数组表示删除）
				if hostnamesInterface == nil {
					// 删除指定IP的主机别名
					logger.Info(fmt.Sprintf("删除主机别名 IP: %s", ip))
					delete(mergedAliases, ip)
					continue
				}

				hostnamesSlice, ok := hostnamesInterface.([]interface{})
				if !ok {
					logger.Warn(fmt.Sprintf("主机别名 IP %s 的 hostnames 类型断言失败，跳过", ip))
					continue
				}

				// 如果传入空数组，也表示删除该IP的主机别名
				if len(hostnamesSlice) == 0 {
					logger.Info(fmt.Sprintf("删除主机别名 IP: %s（传入空数组）", ip))
					delete(mergedAliases, ip)
					continue
				}

				// 处理新增或更新的主机别名
				var hostnames []string
				for _, h := range hostnamesSlice {
					if hostname, ok := h.(string); ok && hostname != "" {
						hostnames = append(hostnames, hostname)
					}
				}

				// 只有当hostnames不为空时才添加或更新
				if len(hostnames) > 0 {
					logger.Info(fmt.Sprintf("更新主机别名 IP: %s, 主机名: %v", ip, hostnames))
					mergedAliases[ip] = hostnames
				} else {
					// 如果解析后hostnames为空，删除该IP
					logger.Info(fmt.Sprintf("删除主机别名 IP: %s（解析后为空）", ip))
					delete(mergedAliases, ip)
				}
			}

			// 将处理后的map转换为Kubernetes所需的HostAlias格式
			var hostAliases []corev1.HostAlias
			for ip, hostnames := range mergedAliases {
				if len(hostnames) > 0 { // 再次确保不添加空的hostnames
					hostAliases = append(hostAliases, corev1.HostAlias{
						IP:        ip,
						Hostnames: hostnames,
					})
				}
			}

			// 更新deployment的主机别名配置
			deployment.Spec.Template.Spec.HostAliases = hostAliases
			logger.Info(fmt.Sprintf("主机别名配置更新完成，当前配置: %d 个IP", len(hostAliases)))
		}
	}

	// 健康检查配置逻辑 - 支持统一的TCP端口8080检测
	if healthCheckInterface, ok := updates["healthCheck"]; ok {
		logger.Info("开始处理健康检查配置")
		healthCheck, ok := healthCheckInterface.(map[string]interface{})
		if !ok {
			logger.Warn("healthCheck 类型断言失败，跳过健康检查更新")
		} else {
			logger.Info(fmt.Sprintf("健康检查参数: %+v", healthCheck))
			logger.Info(fmt.Sprintf("容器索引: %d", containerIndex))
			// 解析initialDelaySeconds参数并转换为failureThreshold
			// 根据Go代码字段修改偏好：将initialDelaySeconds转换为failureThreshold，值除以10
			failureThreshold := int32(0)
			if val, ok := healthCheck["initialDelaySeconds"]; ok {
				logger.Info(fmt.Sprintf("找到initialDelaySeconds参数: %v (类型: %T)", val, val))
				switch v := val.(type) {
				case float64:
					if int32(v/10) != 0 {
						failureThreshold = int32(v / 10)
					}
				case int:
					if int32(v/10) != 0 {
						failureThreshold = int32(v / 10)
					}
				case int32:
					if v/10 != 0 {
						failureThreshold = v / 10
					}
				}
				logger.Info(fmt.Sprintf("转换后的failureThreshold: %d", failureThreshold))
			} else {
				logger.Info("未找到initialDelaySeconds参数")
			}

			// 解析其他健康检查参数
			timeoutSeconds := int32(0)
			if val, ok := healthCheck["timeoutSeconds"]; ok {
				switch v := val.(type) {
				case float64:
					timeoutSeconds = int32(v)
				case int:
					timeoutSeconds = int32(v)
				case int32:
					timeoutSeconds = v
				}
			}
			periodSeconds := int32(0)
			if val, ok := healthCheck["periodSeconds"]; ok {
				switch v := val.(type) {
				case float64:
					periodSeconds = int32(v)
				case int:
					periodSeconds = int32(v)
				case int32:
					periodSeconds = v
				}
			}
			logger.Info(fmt.Sprintf("最终参数 - failureThreshold: %d, timeoutSeconds: %d, periodSeconds: %d", failureThreshold, timeoutSeconds, periodSeconds))

			// 特殊逻辑：当传入的initialDelaySeconds为0时，跳过所有健康检查配置
			// 这是为了避免在不需要更新健康检查时触发不必要的deployment重启
			// 检查原始的initialDelaySeconds值是否为0
			var originalInitialDelaySeconds int32 = 0
			if val, ok := healthCheck["initialDelaySeconds"]; ok {
				switch v := val.(type) {
				case float64:
					originalInitialDelaySeconds = int32(v)
				case int:
					originalInitialDelaySeconds = int32(v)
				case int32:
					originalInitialDelaySeconds = v
				}
			}

			// 如果原始的initialDelaySeconds为0，跳过健康检查配置
			if originalInitialDelaySeconds == 0 {
				logger.Info("检测到initialDelaySeconds为0，跳过健康检查配置以避免不必要的deployment重启")
				logger.Info("健康检查配置完成（跳过处理）")
			} else {
				logger.Info("initialDelaySeconds不为0，继续执行健康检查配置")

				// 检测现有健康检查的端口配置，保持一致性
				var detectedPort *intstr.IntOrString
				var detectedPath string
				var isHTTPProbe bool

				// 从现有的ReadinessProbe或LivenessProbe中检测端口和探测方式
				if deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe != nil {
					probe := deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe
					if probe.HTTPGet != nil {
						detectedPort = &probe.HTTPGet.Port
						detectedPath = probe.HTTPGet.Path
						isHTTPProbe = true
						logger.Info(fmt.Sprintf("从ReadinessProbe检测到HTTP探测: 端口=%v, 路径=%s", probe.HTTPGet.Port, probe.HTTPGet.Path))
					} else if probe.TCPSocket != nil {
						detectedPort = &probe.TCPSocket.Port
						isHTTPProbe = false
						logger.Info(fmt.Sprintf("从ReadinessProbe检测到TCP探测: 端口=%v", probe.TCPSocket.Port))
					}
				} else if deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe != nil {
					probe := deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe
					if probe.HTTPGet != nil {
						detectedPort = &probe.HTTPGet.Port
						detectedPath = probe.HTTPGet.Path
						isHTTPProbe = true
						logger.Info(fmt.Sprintf("从LivenessProbe检测到HTTP探测: 端口=%v, 路径=%s", probe.HTTPGet.Port, probe.HTTPGet.Path))
					} else if probe.TCPSocket != nil {
						detectedPort = &probe.TCPSocket.Port
						isHTTPProbe = false
						logger.Info(fmt.Sprintf("从LivenessProbe检测到TCP探测: 端口=%v", probe.TCPSocket.Port))
					}
				}

				if detectedPort != nil {
					logger.Info(fmt.Sprintf("检测到现有端口配置: %v, 探测类型: %t (HTTP)", *detectedPort, isHTTPProbe))
				} else {
					logger.Info("未检测到现有端口配置，将使用默认配置")
				}

				// 1. 配置ReadinessProbe - 统一设置initialDelaySeconds为10，保持现有探测方式
				logger.Info("开始配置ReadinessProbe")
				// 如果已有ReadinessProbe，保持其探测方式，只更新时间参数
				if deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe != nil {
					deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe.InitialDelaySeconds = 10
					if timeoutSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe.PeriodSeconds = periodSeconds
					}
				} else {
					// 如果没有ReadinessProbe，创建一个基本的HTTP探测
					readinessProbe := &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path: "/",
								Port: intstr.IntOrString{
									Type:   intstr.Int,
									IntVal: 80,
								},
							},
						},
						InitialDelaySeconds: 10, // 统一设置为10秒
					}
					// 应用其他参数（如果提供）
					if timeoutSeconds != 0 {
						readinessProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						readinessProbe.PeriodSeconds = periodSeconds
					}
					deployment.Spec.Template.Spec.Containers[containerIndex].ReadinessProbe = readinessProbe
				}
				logger.Info("完成ReadinessProbe配置")

				// 2. 配置LivenessProbe - 统一设置initialDelaySeconds为10，保持现有探测方式
				logger.Info("开始配置LivenessProbe")
				// 如果已有LivenessProbe，保持其探测方式，只更新时间参数
				if deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe != nil {
					deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe.InitialDelaySeconds = 10
					if timeoutSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe.PeriodSeconds = periodSeconds
					}
				} else {
					// 如果没有LivenessProbe，创建一个基本的HTTP探测
					livenessProbe := &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path: "/",
								Port: intstr.IntOrString{
									Type:   intstr.Int,
									IntVal: 80,
								},
							},
						},
						InitialDelaySeconds: 10, // 统一设置为10秒
					}
					// 应用其他参数（如果提供）
					if timeoutSeconds != 0 {
						livenessProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						livenessProbe.PeriodSeconds = periodSeconds
					}
					deployment.Spec.Template.Spec.Containers[containerIndex].LivenessProbe = livenessProbe
				}
				logger.Info("完成LivenessProbe配置")

				// 3. 配置StartupProbe - 增强逻辑处理，不强制修改端口
				logger.Info("开始配置StartupProbe")
				if deployment.Spec.Template.Spec.Containers[containerIndex].StartupProbe != nil {
					logger.Info("StartupProbe已存在，更新配置")
					// 如果StartupProbe已存在，只更新参数，保持现有探测方式
					if failureThreshold != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].StartupProbe.FailureThreshold = failureThreshold
					}
					if timeoutSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].StartupProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						deployment.Spec.Template.Spec.Containers[containerIndex].StartupProbe.PeriodSeconds = periodSeconds
					}
				} else {
					logger.Info("创建StartupProbe")
					// 如果StartupProbe不存在，根据检测到的端口和探测方式创建
					newStartupProbe := &corev1.Probe{
						FailureThreshold: 30, // 默认值设置为30
					}

					// 根据检测到的探测类型和端口配置
					if detectedPort != nil {
						if isHTTPProbe {
							// 使用检测到的HTTP配置
							newStartupProbe.ProbeHandler = corev1.ProbeHandler{
								HTTPGet: &corev1.HTTPGetAction{
									Path: detectedPath,
									Port: *detectedPort,
								},
							}
							logger.Info(fmt.Sprintf("使用检测到的HTTP配置创建StartupProbe: 端口=%v, 路径=%s", *detectedPort, detectedPath))
						} else {
							// 使用检测到的TCP配置
							newStartupProbe.ProbeHandler = corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{
									Port: *detectedPort,
								},
							}
							logger.Info(fmt.Sprintf("使用检测到的TCP配置创建StartupProbe: 端口=%v", *detectedPort))
						}
					} else {
						// 如果没有检测到现有配置，使用默认HTTP探测
						newStartupProbe.ProbeHandler = corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path: "/",
								Port: intstr.IntOrString{
									Type:   intstr.Int,
									IntVal: 80,
								},
							},
						}
						logger.Info("使用默认HTTP配置创建StartupProbe: 端口=80, 路径=/")
					}

					// 如果用户提供了initialDelaySeconds参数，使用转换后的failureThreshold值
					if failureThreshold != 0 {
						newStartupProbe.FailureThreshold = failureThreshold
					}
					if timeoutSeconds != 0 {
						newStartupProbe.TimeoutSeconds = timeoutSeconds
					}
					if periodSeconds != 0 {
						newStartupProbe.PeriodSeconds = periodSeconds
					}
					deployment.Spec.Template.Spec.Containers[containerIndex].StartupProbe = newStartupProbe
				}
				logger.Info("完成StartupProbe配置")
			}
			logger.Info("健康检查配置完成")
		}
	} else {
		logger.Info("未找到healthCheck参数，跳过健康检查配置")
	}

	// 移除强制重启逻辑 - 现在只有在实际配置变更时才会触发重启
	// 这样更符合Kubernetes的正常行为，避免不必要的pod重启
	// 用户可以根据实际需要决定是否重启deployment
	logger.Info("已移除强制重启逻辑，只有实际配置变更时才会重启deployment")

	// Update the deployment with all changes in one operation
	_, err = client.AppsV1().Deployments(namespace).Update(context.TODO(), deployment, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("批量更新Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("批量更新Deployment失败, %v\n", err))
	}
	return nil
}

// 更新deployment健康检查时间
func (d *deployment) UpdateDeploymentHealthCheck(client *kubernetes.Clientset, deploymentName, namespace string, initialDelaySeconds, timeoutSeconds, periodSeconds int32) (err error) {
	deployment, err := client.AppsV1().Deployments(namespace).Get(context.TODO(), deploymentName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("获取Deployment失败, %v\n", err))
	}

	for i, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == deploymentName {
			// 更新ReadinessProbe
			if container.ReadinessProbe != nil {
				deployment.Spec.Template.Spec.Containers[i].ReadinessProbe.InitialDelaySeconds = initialDelaySeconds
				deployment.Spec.Template.Spec.Containers[i].ReadinessProbe.TimeoutSeconds = timeoutSeconds
				deployment.Spec.Template.Spec.Containers[i].ReadinessProbe.PeriodSeconds = periodSeconds
			} else {
				// 如果没有ReadinessProbe，创建一个新的
				deployment.Spec.Template.Spec.Containers[i].ReadinessProbe = &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{
							Path: "/",
							Port: intstr.IntOrString{
								Type:   0,
								IntVal: 80,
							},
						},
					},
					InitialDelaySeconds: initialDelaySeconds,
					TimeoutSeconds:      timeoutSeconds,
					PeriodSeconds:       periodSeconds,
				}
			}

			// 更新LivenessProbe
			if container.LivenessProbe != nil {
				deployment.Spec.Template.Spec.Containers[i].LivenessProbe.InitialDelaySeconds = initialDelaySeconds
				deployment.Spec.Template.Spec.Containers[i].LivenessProbe.TimeoutSeconds = timeoutSeconds
				deployment.Spec.Template.Spec.Containers[i].LivenessProbe.PeriodSeconds = periodSeconds
			} else {
				// 如果没有LivenessProbe，创建一个新的
				deployment.Spec.Template.Spec.Containers[i].LivenessProbe = &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{
							Path: "/",
							Port: intstr.IntOrString{
								Type:   0,
								IntVal: 80,
							},
						},
					},
					InitialDelaySeconds: initialDelaySeconds,
					TimeoutSeconds:      timeoutSeconds,
					PeriodSeconds:       periodSeconds,
				}
			}
			break
		}
	}

	// 更新Deployment
	_, err = client.AppsV1().Deployments(namespace).Update(context.TODO(), deployment, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("更新Deployment失败, %v\n", err))
		return errors.New(fmt.Sprintf("更新Deployment失败, %v\n", err))
	}
	return nil
}

// 定义DataCell到Pod类型转换的方法
func (d *deployment) toCells(std []appsv1.Deployment) []DataCell {
	cells := make([]DataCell, len(std))
	for i := range std {
		cells[i] = deploymentCell(std[i])
	}
	return cells
}

func (d *deployment) fromCells(cells []DataCell) []appsv1.Deployment {
	pods := make([]appsv1.Deployment, len(cells))
	for i := range cells {
		pods[i] = appsv1.Deployment(cells[i].(deploymentCell))
	}
	return pods
}
