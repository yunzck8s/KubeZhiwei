package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

const (
	stackWaitDefaultTimeout = 180 * time.Second
	stackWaitMaxTimeout     = 15 * time.Minute
	stackWaitPerCallTimeout = 10 * time.Second
)

// stackWaitPollInterval 允许单元测试覆盖轮询间隔（生产默认 2s）。
var stackWaitPollInterval = 2 * time.Second

// WaitStackConditions 按声明式等待门控轮询集群资源直至全部就绪或超时。
func WaitStackConditions(
	ctx context.Context,
	client kubernetes.Interface,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	defaultNS string,
	spec *MarketStackWaitSpec,
	logFn func(string),
) error {
	if spec == nil || len(spec.Conditions) == 0 {
		return nil
	}
	timeout, err := parseStackWaitTimeout(spec.Timeout)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ns := strings.TrimSpace(defaultNS)
	if ns == "" {
		ns = "default"
	}
	interval := stackWaitPollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	emitLog := func(msg string) {
		if logFn != nil && strings.TrimSpace(msg) != "" {
			logFn(msg)
		}
	}

	var lastPending string
	pollCount := 0
	for {
		pollCount++
		ready, pendingReason, checkErr := checkAllStackWaitConditions(waitCtx, client, dyn, mapper, ns, spec.Conditions)
		if checkErr != nil {
			return checkErr
		}
		if ready {
			emitLog(fmt.Sprintf("等待门控已全部就绪（共 %d 项条件）", len(spec.Conditions)))
			return nil
		}
		lastPending = pendingReason
		if pollCount == 1 || pollCount%5 == 0 {
			emitLog(fmt.Sprintf("等待资源就绪中: %s", pendingReason))
		}

		timer := time.NewTimer(interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if lastPending != "" {
				return fmt.Errorf("等待资源就绪超时 (%s): %s (%v)", timeout, lastPending, waitCtx.Err())
			}
			return fmt.Errorf("等待资源就绪超时 (%s): %w", timeout, waitCtx.Err())
		case <-timer.C:
		}
	}
}

func parseStackWaitTimeout(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return stackWaitDefaultTimeout, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("%w: 无效 wait.timeout %q: %v", ErrBadRequest, raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%w: wait.timeout 必须大于 0: %q", ErrBadRequest, raw)
	}
	if d > stackWaitMaxTimeout {
		return stackWaitMaxTimeout, nil
	}
	return d, nil
}

func checkAllStackWaitConditions(
	ctx context.Context,
	client kubernetes.Interface,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	ns string,
	conditions []MarketStackWaitCondition,
) (bool, string, error) {
	for _, cond := range conditions {
		if isPodWaitCondition(cond) && (cond.AllPods || strings.TrimSpace(cond.LabelSelector) != "") {
			callCtx, cancel := context.WithTimeout(ctx, stackWaitPerCallTimeout)
			ready, reason, err := checkPodsReady(callCtx, client, ns, cond)
			cancel()
			if err != nil {
				return false, "", err
			}
			if !ready {
				return false, reason, nil
			}
			continue
		}
		names := collectWaitTargetNames(cond)
		if len(names) == 0 {
			return false, "", fmt.Errorf("%w: wait condition (%s) 缺少目标资源名称", ErrBadRequest, cond.Kind)
		}
		for _, name := range names {
			callCtx, cancel := context.WithTimeout(ctx, stackWaitPerCallTimeout)
			ready, reason, err := checkSingleStackWaitTarget(callCtx, client, dyn, mapper, ns, cond, name)
			cancel()
			if err != nil {
				return false, "", err
			}
			if !ready {
				return false, reason, nil
			}
		}
	}
	return true, "", nil
}

func isPodWaitCondition(cond MarketStackWaitCondition) bool {
	kind := strings.TrimSpace(cond.Kind)
	apiVer := strings.TrimSpace(cond.APIVersion)
	return strings.EqualFold(kind, "Pod") && (apiVer == "" || strings.EqualFold(apiVer, "v1"))
}

func collectWaitTargetNames(cond MarketStackWaitCondition) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(raw string) {
		n := strings.TrimSpace(raw)
		if n == "" {
			return
		}
		if _, ok := seen[n]; ok {
			return
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	add(cond.Name)
	for _, n := range cond.Names {
		add(n)
	}
	return out
}

func checkSingleStackWaitTarget(
	ctx context.Context,
	client kubernetes.Interface,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	ns string,
	cond MarketStackWaitCondition,
	name string,
) (bool, string, error) {
	kind := strings.TrimSpace(cond.Kind)
	apiVer := strings.TrimSpace(cond.APIVersion)

	switch {
	case strings.EqualFold(kind, "Deployment") && (apiVer == "" || strings.EqualFold(apiVer, "apps/v1")):
		if isNilK8sClient(client) {
			return false, "", fmt.Errorf("等待 Deployment/%s/%s 缺少 Kubernetes client", ns, name)
		}
		dep, err := client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("Deployment %s/%s 尚未创建", ns, name), nil
			}
			return false, fmt.Sprintf("读取 Deployment %s/%s 失败: %v", ns, name, err), nil
		}
		return isDeploymentReady(dep, cond)

	case strings.EqualFold(kind, "StatefulSet") && (apiVer == "" || strings.EqualFold(apiVer, "apps/v1")):
		if isNilK8sClient(client) {
			return false, "", fmt.Errorf("等待 StatefulSet/%s/%s 缺少 Kubernetes client", ns, name)
		}
		sts, err := client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("StatefulSet %s/%s 尚未创建", ns, name), nil
			}
			return false, fmt.Sprintf("读取 StatefulSet %s/%s 失败: %v", ns, name, err), nil
		}
		return isStatefulSetReady(sts)

	case strings.EqualFold(kind, "DaemonSet") && (apiVer == "" || strings.EqualFold(apiVer, "apps/v1")):
		if isNilK8sClient(client) {
			return false, "", fmt.Errorf("等待 DaemonSet/%s/%s 缺少 Kubernetes client", ns, name)
		}
		ds, err := client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("DaemonSet %s/%s 尚未创建", ns, name), nil
			}
			return false, fmt.Sprintf("读取 DaemonSet %s/%s 失败: %v", ns, name, err), nil
		}
		return isDaemonSetReady(ds)

	case isPodWaitCondition(cond):
		if isNilK8sClient(client) {
			return false, "", fmt.Errorf("等待 Pod/%s/%s 缺少 Kubernetes client", ns, name)
		}
		pod, err := client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("Pod %s/%s 尚未创建", ns, name), nil
			}
			return false, fmt.Sprintf("读取 Pod %s/%s 失败: %v", ns, name, err), nil
		}
		return isPodReadyOrCompleted(pod, cond)

	case strings.EqualFold(kind, "CustomResourceDefinition"):
		if dyn == nil {
			return false, "", fmt.Errorf("等待 CustomResourceDefinition/%s 缺少 dynamic client", name)
		}
		crdGVR := schema.GroupVersionResource{
			Group:    "apiextensions.k8s.io",
			Version:  "v1",
			Resource: "customresourcedefinitions",
		}
		obj, err := dyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("CRD %s 尚未创建", name), nil
			}
			return false, fmt.Sprintf("读取 CRD %s 失败: %v", name, err), nil
		}
		effectiveCond := cond
		if strings.TrimSpace(effectiveCond.Condition) == "" && strings.TrimSpace(effectiveCond.Status) == "" {
			effectiveCond.Condition = "Established=True"
		}
		return checkUnstructuredCondition(obj, fmt.Sprintf("CRD %s", name), effectiveCond)

	default:
		if apiVer == "" || kind == "" {
			return false, "", fmt.Errorf("%w: 自定义等待条件必须同时指定 apiVersion 与 kind", ErrBadRequest)
		}
		if dyn == nil || mapper == nil {
			return false, "", fmt.Errorf("等待 %s/%s 缺少 dynamic client 或 RESTMapper", kind, name)
		}
		gv, err := schema.ParseGroupVersion(apiVer)
		if err != nil {
			return false, "", fmt.Errorf("%w: 无效 apiVersion %q: %v", ErrBadRequest, apiVer, err)
		}
		mapping, err := mapper.RESTMapping(schema.GroupKind{Group: gv.Group, Kind: kind}, gv.Version)
		if err != nil {
			return false, fmt.Sprintf("解析 %s %s RESTMapping 失败: %v", apiVer, kind, err), nil
		}
		var resClient dynamic.ResourceInterface = dyn.Resource(mapping.Resource)
		label := fmt.Sprintf("%s %s", kind, name)
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			resClient = dyn.Resource(mapping.Resource).Namespace(ns)
			label = fmt.Sprintf("%s %s/%s", kind, ns, name)
		}
		obj, err := resClient.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("%s 尚未创建", label), nil
			}
			return false, fmt.Sprintf("读取 %s 失败: %v", label, err), nil
		}
		return checkUnstructuredCondition(obj, label, cond)
	}
}

func isDeploymentReady(dep *appsv1.Deployment, cond MarketStackWaitCondition) (bool, string, error) {
	if dep.Generation > 0 && dep.Status.ObservedGeneration > 0 && dep.Status.ObservedGeneration < dep.Generation {
		return false, fmt.Sprintf("Deployment %s/%s 仍在处理最新配置 (observed=%d < gen=%d)", dep.Namespace, dep.Name, dep.Status.ObservedGeneration, dep.Generation), nil
	}
	if wantCond := strings.TrimSpace(cond.Condition); wantCond != "" {
		wantType, wantStatus := splitWaitConditionKV(wantCond)
		for _, c := range dep.Status.Conditions {
			if strings.EqualFold(string(c.Type), wantType) && strings.EqualFold(string(c.Status), wantStatus) {
				return true, "", nil
			}
		}
		return false, fmt.Sprintf("Deployment %s/%s 条件 %s 尚未满足", dep.Namespace, dep.Name, wantCond), nil
	}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionTrue {
			return true, "", nil
		}
	}
	if dep.Spec.Replicas != nil && *dep.Spec.Replicas > 0 && dep.Status.ReadyReplicas >= *dep.Spec.Replicas {
		return true, "", nil
	}
	desired := int32(1)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	return false, fmt.Sprintf("Deployment %s/%s 就绪副本 %d/%d", dep.Namespace, dep.Name, dep.Status.ReadyReplicas, desired), nil
}

func isStatefulSetReady(sts *appsv1.StatefulSet) (bool, string, error) {
	if sts.Generation > 0 && sts.Status.ObservedGeneration > 0 && sts.Status.ObservedGeneration < sts.Generation {
		return false, fmt.Sprintf("StatefulSet %s/%s 仍在处理最新配置", sts.Namespace, sts.Name), nil
	}
	desired := int32(1)
	if sts.Spec.Replicas != nil {
		desired = *sts.Spec.Replicas
	}
	if sts.Status.ReadyReplicas >= desired {
		return true, "", nil
	}
	return false, fmt.Sprintf("StatefulSet %s/%s 就绪副本 %d/%d", sts.Namespace, sts.Name, sts.Status.ReadyReplicas, desired), nil
}

func isDaemonSetReady(ds *appsv1.DaemonSet) (bool, string, error) {
	if ds.Generation > 0 && ds.Status.ObservedGeneration > 0 && ds.Status.ObservedGeneration < ds.Generation {
		return false, fmt.Sprintf("DaemonSet %s/%s 仍在处理最新配置", ds.Namespace, ds.Name), nil
	}
	if ds.Status.NumberReady >= ds.Status.DesiredNumberScheduled {
		return true, "", nil
	}
	return false, fmt.Sprintf("DaemonSet %s/%s 就绪节点 %d/%d", ds.Namespace, ds.Name, ds.Status.NumberReady, ds.Status.DesiredNumberScheduled), nil
}

func checkPodsReady(ctx context.Context, client kubernetes.Interface, ns string, cond MarketStackWaitCondition) (bool, string, error) {
	if isNilK8sClient(client) {
		return false, "", fmt.Errorf("等待 Pod/%s 缺少 Kubernetes client", ns)
	}
	selector := strings.TrimSpace(cond.LabelSelector)
	pods, err := client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return false, fmt.Sprintf("列出命名空间 %s Pod 失败: %v", ns, err), nil
	}
	if len(pods.Items) == 0 {
		if selector != "" {
			return false, fmt.Sprintf("命名空间 %s 暂无匹配标签 %s 的 Pod", ns, selector), nil
		}
		return false, fmt.Sprintf("命名空间 %s 暂无 Pod", ns), nil
	}
	for i := range pods.Items {
		ready, reason, rerr := isPodReadyOrCompleted(&pods.Items[i], cond)
		if rerr != nil {
			return false, "", rerr
		}
		if !ready {
			return false, reason, nil
		}
	}
	return true, "", nil
}

func isPodReadyOrCompleted(pod *corev1.Pod, cond MarketStackWaitCondition) (bool, string, error) {
	if pod.DeletionTimestamp != nil {
		return false, fmt.Sprintf("Pod %s/%s 正在终止中", pod.Namespace, pod.Name), nil
	}
	if wantCond := strings.TrimSpace(cond.Condition); wantCond != "" {
		wantType, wantStatus := splitWaitConditionKV(wantCond)
		for _, c := range pod.Status.Conditions {
			if strings.EqualFold(string(c.Type), wantType) && strings.EqualFold(string(c.Status), wantStatus) {
				return true, "", nil
			}
		}
		return false, fmt.Sprintf("Pod %s/%s 条件 %s 尚未满足", pod.Namespace, pod.Name, wantCond), nil
	}
	wantStatus := strings.TrimSpace(cond.Status)
	if strings.EqualFold(wantStatus, "Running") {
		if pod.Status.Phase == corev1.PodRunning {
			return true, "", nil
		}
		return false, fmt.Sprintf("Pod %s/%s 当前阶段为 %s (期望 Running)", pod.Namespace, pod.Name, pod.Status.Phase), nil
	}
	if pod.Status.Phase == corev1.PodSucceeded && (wantStatus == "" || strings.EqualFold(wantStatus, "Ready")) {
		return true, "", nil
	}
	if pod.Status.Phase == corev1.PodFailed {
		return false, fmt.Sprintf("Pod %s/%s 状态为 Failed", pod.Namespace, pod.Name), nil
	}
	if wantStatus == "" || strings.EqualFold(wantStatus, "Ready") {
		for _, c := range pod.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				return true, "", nil
			}
		}
		return false, fmt.Sprintf("Pod %s/%s 尚未就绪 (phase=%s)", pod.Namespace, pod.Name, pod.Status.Phase), nil
	}
	for _, c := range pod.Status.Conditions {
		if strings.EqualFold(string(c.Type), wantStatus) && c.Status == corev1.ConditionTrue {
			return true, "", nil
		}
	}
	if strings.EqualFold(string(pod.Status.Phase), wantStatus) {
		return true, "", nil
	}
	return false, fmt.Sprintf("Pod %s/%s 状态 %s 尚未满足", pod.Namespace, pod.Name, wantStatus), nil
}

func checkUnstructuredCondition(obj *unstructured.Unstructured, label string, cond MarketStackWaitCondition) (bool, string, error) {
	wantCond := strings.TrimSpace(cond.Condition)
	wantStatus := strings.TrimSpace(cond.Status)
	if wantCond == "" && wantStatus == "" {
		return true, "", nil
	}

	wantType, wantVal := splitWaitConditionKV(wantCond)
	if wantCond == "" && wantStatus != "" {
		wantType = wantStatus
		wantVal = "True"
	}

	conditions, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err == nil && found {
		for _, item := range conditions {
			cm, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			cType, _ := cm["type"].(string)
			cStatus, _ := cm["status"].(string)
			if strings.EqualFold(strings.TrimSpace(cType), wantType) && strings.EqualFold(strings.TrimSpace(cStatus), wantVal) {
				return true, "", nil
			}
		}
	}

	if wantCond == "" && wantStatus != "" {
		if phase, ok, _ := unstructured.NestedString(obj.Object, "status", "phase"); ok && strings.EqualFold(strings.TrimSpace(phase), wantStatus) {
			return true, "", nil
		}
	}

	targetDesc := wantCond
	if targetDesc == "" {
		targetDesc = wantStatus
	}
	return false, fmt.Sprintf("%s 条件 %s 尚未满足", label, targetDesc), nil
}

func splitWaitConditionKV(raw string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(raw), "=", 2)
	if len(parts) == 2 {
		return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	}
	return strings.TrimSpace(raw), "True"
}
