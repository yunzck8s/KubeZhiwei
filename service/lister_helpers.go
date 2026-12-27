package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/wonderivan/logger"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	nwv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

func isNilK8sClient(client kubernetes.Interface) bool {
	if client == nil {
		return true
	}
	v := reflect.ValueOf(client)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

func resolveSyncedListers(clusterHint string, client kubernetes.Interface, res InformerResource) (*ClusterListers, bool) {
	clusterName := strings.TrimSpace(clusterHint)
	if clusterName != "" {
		clusterName = K8s.Normalize(clusterName)
	} else {
		clusterName = resolveClusterNameFromClient(client)
	}
	if clusterName == "" || !InformerMgr.IsResourceSynced(clusterName, res) {
		return nil, false
	}
	listers, err := InformerMgr.GetListers(clusterName)
	if err != nil || listers == nil || !listers.hasListerFor(res) {
		return nil, false
	}
	return listers, true
}

func boundedListContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		return ContextHelper.WithDefaultTimeout()
	}
	if _, hasDeadline := parent.Deadline(); !hasDeadline {
		return ContextHelper.FromParent(parent, DefaultTimeout)
	}
	return parent, func() {}
}

func boundedShortContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		return ContextHelper.WithShortTimeout()
	}
	if _, hasDeadline := parent.Deadline(); !hasDeadline {
		return ContextHelper.FromParent(parent, ShortTimeout)
	}
	return parent, func() {}
}

func listFromListerOrAPI[T any](
	parentCtx context.Context,
	clusterHint string,
	client kubernetes.Interface,
	res InformerResource,
	listerFn func(*ClusterListers) ([]*T, error),
	apiFn func(context.Context) ([]T, error),
) ([]T, error) {
	if isNilK8sClient(client) {
		return nil, errors.New("K8s客户端未初始化")
	}
	if listers, ok := resolveSyncedListers(clusterHint, client, res); ok {
		ptrs, err := listerFn(listers)
		if err == nil {
			items := make([]T, 0, len(ptrs))
			for _, p := range ptrs {
				if p != nil {
					items = append(items, *p)
				}
			}
			return items, nil
		}
		logger.Warn(fmt.Sprintf("从 Lister 获取 %s 失败，回退到 API: %v", res, err))
	}
	ctx, cancel := boundedListContext(parentCtx)
	defer cancel()
	items, err := apiFn(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}

func getFromListerOrAPI[T any](
	parentCtx context.Context,
	clusterHint string,
	client kubernetes.Interface,
	res InformerResource,
	listerFn func(*ClusterListers) (*T, error),
	copyFn func(*T) *T,
	apiFn func(context.Context) (*T, error),
) (*T, error) {
	if isNilK8sClient(client) {
		return nil, errors.New("K8s客户端未初始化")
	}
	if listers, ok := resolveSyncedListers(clusterHint, client, res); ok {
		obj, err := listerFn(listers)
		if err == nil && obj != nil {
			if copyFn != nil {
				return copyFn(obj), nil
			}
			return obj, nil
		}
		if err != nil {
			logger.Warn(fmt.Sprintf("从 Lister 获取 %s 详情失败，回退到 API: %v", res, err))
		}
	}
	ctx, cancel := boundedShortContext(parentCtx)
	defer cancel()
	return apiFn(ctx)
}

// ListJobsPreferLister 优先从已同步的 Jobs Informer Lister 读取 Job 列表，未同步或失败时回退到 apiserver。
func ListJobsPreferLister(cluster string, client kubernetes.Interface, namespace string) ([]batchv1.Job, error) {
	return listFromListerOrAPI(nil, cluster, client, InformerJobs,
		func(l *ClusterListers) ([]*batchv1.Job, error) {
			if namespace == "" {
				return l.Jobs.List(labels.Everything())
			}
			return l.Jobs.Jobs(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]batchv1.Job, error) {
			list, err := client.BatchV1().Jobs(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

// ListCronJobsPreferLister 优先从已同步的 CronJobs Informer Lister 读取 CronJob 列表，未同步或失败时回退到 apiserver。
func ListCronJobsPreferLister(cluster string, client kubernetes.Interface, namespace string) ([]batchv1.CronJob, error) {
	return listFromListerOrAPI(nil, cluster, client, InformerCronJobs,
		func(l *ClusterListers) ([]*batchv1.CronJob, error) {
			if namespace == "" {
				return l.CronJobs.List(labels.Everything())
			}
			return l.CronJobs.CronJobs(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]batchv1.CronJob, error) {
			list, err := client.BatchV1().CronJobs(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

// ListNodesPreferLister 优先从已同步的 Nodes Informer Lister 读取节点列表，未同步或失败时回退到 apiserver。
func ListNodesPreferLister(cluster string, client kubernetes.Interface) ([]corev1.Node, error) {
	return listFromListerOrAPI(nil, cluster, client, InformerNodes,
		func(l *ClusterListers) ([]*corev1.Node, error) {
			return l.Nodes.List(labels.Everything())
		},
		func(ctx context.Context) ([]corev1.Node, error) {
			list, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

// GetDeploymentPreferLister 优先从已同步的 Deployments Informer Lister 读取 Deployment，未同步或失败时回退到 apiserver。
func GetDeploymentPreferLister(cluster string, client kubernetes.Interface, namespace, name string) (*appsv1.Deployment, error) {
	return getFromListerOrAPI(nil, cluster, client, InformerDeployments,
		func(l *ClusterListers) (*appsv1.Deployment, error) {
			return l.Deployments.Deployments(namespace).Get(name)
		},
		func(d *appsv1.Deployment) *appsv1.Deployment { return d.DeepCopy() },
		func(ctx context.Context) (*appsv1.Deployment, error) {
			return client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		},
	)
}

// ListReplicaSetsPreferLister 优先从已同步的 ReplicaSets Informer Lister 读取 ReplicaSet 列表，未同步或失败时回退到 apiserver。
func ListReplicaSetsPreferLister(ctx context.Context, cluster string, client kubernetes.Interface, namespace string) ([]appsv1.ReplicaSet, error) {
	return listFromListerOrAPI(ctx, cluster, client, InformerReplicaSets,
		func(l *ClusterListers) ([]*appsv1.ReplicaSet, error) {
			if namespace == "" {
				return l.ReplicaSets.List(labels.Everything())
			}
			return l.ReplicaSets.ReplicaSets(namespace).List(labels.Everything())
		},
		func(callCtx context.Context) ([]appsv1.ReplicaSet, error) {
			list, err := client.AppsV1().ReplicaSets(namespace).List(callCtx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

func listPodsSlicePreferLister(ctx context.Context, cluster string, client kubernetes.Interface, namespace string) ([]corev1.Pod, error) {
	return listFromListerOrAPI(ctx, cluster, client, InformerPods,
		func(l *ClusterListers) ([]*corev1.Pod, error) {
			if namespace == "" {
				return l.Pods.List(labels.Everything())
			}
			return l.Pods.Pods(namespace).List(labels.Everything())
		},
		func(callCtx context.Context) ([]corev1.Pod, error) {
			list, err := client.CoreV1().Pods(namespace).List(callCtx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

func listDeploymentsSlicePreferLister(ctx context.Context, cluster string, client kubernetes.Interface, namespace string) ([]appsv1.Deployment, error) {
	return listFromListerOrAPI(ctx, cluster, client, InformerDeployments,
		func(l *ClusterListers) ([]*appsv1.Deployment, error) {
			if namespace == "" {
				return l.Deployments.List(labels.Everything())
			}
			return l.Deployments.Deployments(namespace).List(labels.Everything())
		},
		func(callCtx context.Context) ([]appsv1.Deployment, error) {
			list, err := client.AppsV1().Deployments(namespace).List(callCtx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}

func getConfigMapPreferLister(ctx context.Context, cluster string, client kubernetes.Interface, namespace, name string) (*corev1.ConfigMap, error) {
	return getFromListerOrAPI(ctx, cluster, client, InformerConfigMaps,
		func(l *ClusterListers) (*corev1.ConfigMap, error) {
			return l.ConfigMaps.ConfigMaps(namespace).Get(name)
		},
		func(cm *corev1.ConfigMap) *corev1.ConfigMap { return cm.DeepCopy() },
		func(callCtx context.Context) (*corev1.ConfigMap, error) {
			return client.CoreV1().ConfigMaps(namespace).Get(callCtx, name, metav1.GetOptions{})
		},
	)
}

func listIngressesPreferLister(cluster string, client kubernetes.Interface, namespace string) ([]nwv1.Ingress, error) {
	return listFromListerOrAPI(nil, cluster, client, InformerIngresses,
		func(l *ClusterListers) ([]*nwv1.Ingress, error) {
			if namespace == "" {
				return l.Ingresses.List(labels.Everything())
			}
			return l.Ingresses.Ingresses(namespace).List(labels.Everything())
		},
		func(ctx context.Context) ([]nwv1.Ingress, error) {
			list, err := client.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		},
	)
}
