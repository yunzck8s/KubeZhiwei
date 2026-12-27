package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

var Pod pod

type pod struct{}

// 定义列表的返回类型
type PodsResp struct {
	Items []corev1.Pod `json:"items"`
	Total int          `json:"total"`
}

// PodListOptions Pod 列表过滤、指标排序与分页参数
type PodListOptions struct {
	FilterName string
	Namespace  string
	NodeName   string
	SortBy     string // "" | "cpu" | "memory"
	SortOrder  string // "desc" | "asc"
	Limit      int
	Page       int
}

// 获取pod列表（优化版：优先从 Lister 缓存获取）
// client用于选择哪个集群
func (p *pod) GetPods(client *kubernetes.Clientset, filterName, namespace string, limit, page int) (podsResp *PodsResp, err error) {
	return p.GetPodsWithOptions(client, PodListOptions{
		FilterName: filterName,
		Namespace:  namespace,
		Limit:      limit,
		Page:       page,
	})
}

// GetPodsWithOptions 支持按节点过滤、关联实时指标全量排序后再分页
func (p *pod) GetPodsWithOptions(client *kubernetes.Clientset, opts PodListOptions) (podsResp *PodsResp, err error) {
	var podItems []corev1.Pod
	nodeName := strings.TrimSpace(opts.NodeName)

	// 尝试从 Lister 获取
	clusterName := GetClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerPods) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			var podList []*corev1.Pod
			if opts.Namespace == "" {
				podList, err = listers.Pods.List(labels.Everything())
			} else {
				podList, err = listers.Pods.Pods(opts.Namespace).List(labels.Everything())
			}
			if err == nil {
				podItems = make([]corev1.Pod, 0, len(podList))
				for _, pod := range podList {
					if pod == nil {
						continue
					}
					if nodeName != "" && pod.Spec.NodeName != nodeName {
						continue
					}
					if opts.FilterName != "" && !strings.Contains(pod.Name, opts.FilterName) {
						continue
					}
					podItems = append(podItems, *pod)
				}
			} else {
				logger.Warn(fmt.Sprintf("从 Lister 获取 Pod 失败，回退到 API: %v", err))
			}
		}
	}

	// 回退到直接 API 调用
	if podItems == nil {
		ctx, cancel := ContextHelper.WithDefaultTimeout()
		defer cancel()
		listOpts := metav1.ListOptions{}
		if nodeName != "" {
			listOpts.FieldSelector = "spec.nodeName=" + nodeName
		}
		podList, err := client.CoreV1().Pods(opts.Namespace).List(ctx, listOpts)
		if err != nil {
			logger.Error(errors.New("获取Pod列表失败, " + err.Error()))
			return nil, errors.New("获取Pod列表失败, " + err.Error())
		}
		podItems = podList.Items
	}

	var metricMap map[string]PodMetric
	sortBy := strings.ToLower(strings.TrimSpace(opts.SortBy))
	if (sortBy == "cpu" || sortBy == "memory") && countMatchingPods(podItems, opts.FilterName, nodeName) > 1 {
		metricList, mErr := PodMetrics.GetPodMetrics(client, opts.Namespace)
		if mErr != nil {
			logger.Warn(fmt.Sprintf("Pod 列表按 %s 排序时获取实时指标失败，降级为按创建时间排序: %v", sortBy, mErr))
		} else {
			metricMap = make(map[string]PodMetric, len(metricList))
			for _, m := range metricList {
				metricMap[m.Namespace+"/"+m.Name] = m
			}
		}
	}

	return filterSortAndPaginatePods(podItems, opts, metricMap), nil
}

func countMatchingPods(pods []corev1.Pod, filterName, nodeName string) int {
	n := 0
	for i := range pods {
		if nodeName != "" && pods[i].Spec.NodeName != nodeName {
			continue
		}
		if filterName != "" && !strings.Contains(pods[i].Name, filterName) {
			continue
		}
		n++
	}
	return n
}

func comparePodsByCreationDesc(a, b corev1.Pod) bool {
	if !a.CreationTimestamp.Time.Equal(b.CreationTimestamp.Time) {
		return b.CreationTimestamp.Time.Before(a.CreationTimestamp.Time)
	}
	if a.Namespace != b.Namespace {
		return a.Namespace < b.Namespace
	}
	return a.Name < b.Name
}

// filterSortAndPaginatePods 执行节点/名称过滤、CPU/内存全量排序（无指标 Pod 升降序均沉底）与安全分页
func filterSortAndPaginatePods(pods []corev1.Pod, opts PodListOptions, metrics map[string]PodMetric) *PodsResp {
	nodeName := strings.TrimSpace(opts.NodeName)
	filtered := make([]corev1.Pod, 0, len(pods))
	for i := range pods {
		if nodeName != "" && pods[i].Spec.NodeName != nodeName {
			continue
		}
		if opts.FilterName != "" && !strings.Contains(pods[i].Name, opts.FilterName) {
			continue
		}
		filtered = append(filtered, pods[i])
	}

	total := len(filtered)
	sortBy := strings.ToLower(strings.TrimSpace(opts.SortBy))
	sortOrder := strings.ToLower(strings.TrimSpace(opts.SortOrder))
	asc := sortOrder == "asc" || sortOrder == "ascend"

	if (sortBy == "cpu" || sortBy == "memory") && len(metrics) > 0 {
		sort.SliceStable(filtered, func(i, j int) bool {
			a, b := filtered[i], filtered[j]
			mA, okA := metrics[a.Namespace+"/"+a.Name]
			mB, okB := metrics[b.Namespace+"/"+b.Name]
			if okA != okB {
				return okA // 有实时指标的 Pod 始终排在无实时指标的 Pod 之前（无指标固定沉底）
			}
			if okA && okB {
				var vA, vB int64
				if sortBy == "cpu" {
					vA, vB = mA.CPUUsageMilli, mB.CPUUsageMilli
				} else {
					vA, vB = mA.MemUsageBytes, mB.MemUsageBytes
				}
				if vA != vB {
					if asc {
						return vA < vB
					}
					return vA > vB
				}
			}
			return comparePodsByCreationDesc(a, b)
		})
	} else {
		sort.SliceStable(filtered, func(i, j int) bool {
			return comparePodsByCreationDesc(filtered[i], filtered[j])
		})
	}

	if opts.Limit > 0 && opts.Page > 0 {
		startIndex := opts.Limit * (opts.Page - 1)
		if startIndex < 0 || startIndex >= len(filtered) {
			filtered = []corev1.Pod{}
		} else {
			endIndex := opts.Limit * opts.Page
			if endIndex < startIndex || endIndex > len(filtered) {
				endIndex = len(filtered)
			}
			filtered = filtered[startIndex:endIndex]
		}
	}

	return &PodsResp{
		Items: filtered,
		Total: total,
	}
}

// 获取pod详情（优化版：优先从 Lister 缓存获取）
func (p *pod) GetPodDetail(client kubernetes.Interface, podName, namespace string) (podObj *corev1.Pod, err error) {
	// 尝试从 Lister 获取
	var clusterName string
	if cs, ok := client.(*kubernetes.Clientset); ok && cs != nil {
		clusterName = GetClusterNameFromClient(cs)
	}
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerPods) {
		listers, err := InformerMgr.GetListers(clusterName)
		if err == nil {
			podObj, err := listers.Pods.Pods(namespace).Get(podName)
			if err == nil {
				return podObj.DeepCopy(), nil
			}
			logger.Warn(fmt.Sprintf("从 Lister 获取 Pod 详情失败，回退到 API: %v", err))
		}
	}

	// 回退到直接 API 调用
	ctx, cancel := ContextHelper.WithShortTimeout()
	defer cancel()
	podObj, err = client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("获取Pod详情失败, %v\n", err))
		return nil, fmt.Errorf("获取Pod详情失败, %w", err)
	}
	return podObj, nil
}

// 删除pod
func (p *pod) DeletePod(client *kubernetes.Clientset, podName, namespace string) (err error) {
	err = client.CoreV1().Pods(namespace).Delete(context.TODO(), podName, metav1.DeleteOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("删除Pod失败, %v\n", err))
		return errors.New(fmt.Sprintf("删除Pod失败, %v\n", err))
	}
	return nil
}

// 更新pod
// content就是pod的整个json体
func (p *pod) UpdatePod(client *kubernetes.Clientset, namespace, content string) (err error) {
	//content转成pod结构体
	var pod = &corev1.Pod{}
	//反序列化成pod对象
	err = json.Unmarshal([]byte(content), &pod)
	if err != nil {
		logger.Error(fmt.Sprintf("反序列化失败, %v\n", err))
		return errors.New(fmt.Sprintf("反序列化失败, %v\n", err))
	}
	//更新pod
	_, err = client.CoreV1().Pods(namespace).Update(context.TODO(), pod, metav1.UpdateOptions{})
	if err != nil {
		logger.Error(fmt.Sprintf("更新Pod失败, %v\n", err))
		return errors.New(fmt.Sprintf("更新Pod失败, %v\n", err))
	}
	return nil
}

// 获取pod中的容器名
func (p *pod) GetPodContainer(client *kubernetes.Clientset, podName, namespace string) (containers []string, err error) {
	//获取pod详情
	pod, err := p.GetPodDetail(client, podName, namespace)
	if err != nil {
		return nil, err
	}
	//从pod对象中拿到运行期常驻容器名（含 K8s 1.28+ 原生 Sidecar）
	for _, container := range PodRuntimeContainerSpecs(pod) {
		containers = append(containers, container.Name)
	}
	return containers, nil
}

// 获取pod中的容器日志
// previous=true 时取前一个已终止容器的日志；tailLines 为 tail 行数
// （默认值与上限由 controller 经 ParsePodLogOptions 解析，不带参时沿用 config.PodLogTailLine）
func (p *pod) GetPodLog(client *kubernetes.Clientset, containerName, podName, namespace string, previous bool, tailLines int64) (log string, err error) {
	//设置日志的配置：容器名、是否取前一个容器的日志以及tail的行数
	option := &corev1.PodLogOptions{
		Container: containerName,
		Previous:  previous,
		TailLines: &tailLines,
	}
	//获取request实例
	req := client.CoreV1().Pods(namespace).GetLogs(podName, option)
	//发起request请求，返回一个ioReadCloser类型（等同于response.body）
	podLogs, err := req.Stream(context.TODO())
	if err != nil {
		logger.Error(fmt.Sprintf("获取PodLog失败, %v\n", err))
		return "", errors.New(fmt.Sprintf("获取PodLog失败, %v\n", err))
	}
	defer podLogs.Close()
	//将response body写入缓冲区，目的是为了转成string返回
	buf := new(bytes.Buffer)
	_, err = io.Copy(buf, podLogs)
	if err != nil {
		logger.Error(fmt.Sprintf("复制PodLog失败, %v\n", err))
		return "", errors.New(fmt.Sprintf("复制PodLog失败, %v\n", err))
	}
	return buf.String(), nil
}
