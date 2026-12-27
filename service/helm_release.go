package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	memory "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/yaml"
)

var Helm helm

type helm struct{}

var (
	// ErrHelmReleaseNotFound 命名空间内没有任何该 release 的 Helm Secret（release 不存在）。
	ErrHelmReleaseNotFound = errors.New("release 不存在")
	// ErrWorkloadNotFound 目标控制器在集群中不存在。
	ErrWorkloadNotFound = errors.New("控制器不存在")
	// ErrBadRequest 参数校验失败。
	ErrBadRequest = errors.New("参数错误")
)

// LiveStatus is the live cluster state cross-checked against the manifest-derived ControllerRef.
type LiveStatus struct {
	Exists        bool   `json:"exists"`
	Replicas      int32  `json:"replicas,omitempty"`
	ReadyReplicas int32  `json:"readyReplicas,omitempty"`
	Image         string `json:"image,omitempty"`
}

// ControllerRef is one workload from a release manifest, cross-checked against its live object.
type ControllerRef struct {
	Kind       string     `json:"kind"` // "Deployment" | "StatefulSet" | "DaemonSet" | "Job"
	APIVersion string     `json:"apiVersion"`
	Namespace  string     `json:"namespace"`
	Name       string     `json:"name"`
	Live       LiveStatus `json:"live"`
}

// HelmControllersResp is data for GET /api/k8s/helm/release/controllers.
type HelmControllersResp struct {
	Release   string          `json:"release"`
	Namespace string          `json:"namespace"`
	Revision  int             `json:"revision"`
	Items     []ControllerRef `json:"items"`
	Total     int             `json:"total"`
}

// WorkloadPodItem is one row for the pod table DTO.
type WorkloadPodItem struct {
	Name         string `json:"name"`
	NodeName     string `json:"nodeName"`
	PodIP        string `json:"podIP"`
	RestartCount int32  `json:"restartCount"`
	CreateTime   string `json:"createTime"`
	StartTime    string `json:"startTime"`
	RunDuration  string `json:"runDuration"`
	Status       string `json:"status"`
}

// WorkloadPodsResp is data for GET /api/k8s/helm/workload/pods.
type WorkloadPodsResp struct {
	Items []WorkloadPodItem `json:"items"`
	Total int               `json:"total"`
}

// HelmReleaseSummary Helm Release 列表与历史版本摘要
type HelmReleaseSummary struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	Revision     int    `json:"revision"`
	Status       string `json:"status"`
	Chart        string `json:"chart"`
	ChartVersion string `json:"chartVersion"`
	AppVersion   string `json:"appVersion"`
	Updated      string `json:"updated"`
	Description  string `json:"description"`
}

// HelmReleaseDetail Helm Release 详情（含默认/覆盖 Values、Manifest、Notes、历史版本与受管工作负载）
type HelmReleaseDetail struct {
	HelmReleaseSummary
	Values      map[string]interface{} `json:"values"`
	Config      map[string]interface{} `json:"config"`
	Manifest    string                 `json:"manifest"`
	Notes       string                 `json:"notes"`
	History     []HelmReleaseSummary   `json:"history"`
	Controllers []ControllerRef        `json:"controllers"`
}
type objHead struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion"`
	Kind       string `json:"kind" yaml:"kind"`
	Metadata   struct {
		Name      string `json:"name" yaml:"name"`
		Namespace string `json:"namespace" yaml:"namespace"`
	} `json:"metadata" yaml:"metadata"`
}

var magicGzip = []byte{0x1f, 0x8b, 0x08}

func decodeHelmReleaseData(b64 string) (map[string]interface{}, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("base64 decode release: %w", err)
	}
	if len(raw) > 3 && bytes.Equal(raw[0:3], magicGzip) {
		r, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("gzip open release: %w", err)
		}
		defer r.Close()
		decompressed, err := io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("gzip read release: %w", err)
		}
		raw = decompressed
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("json unmarshal release: %w", err)
	}
	return out, nil
}

func splitYAMLDocuments(manifest string) []string {
	manifest = strings.TrimSpace(manifest)
	if manifest == "" {
		return nil
	}
	lines := strings.Split(manifest, "\n")
	var docs []string
	var cur strings.Builder
	flush := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			docs = append(docs, s)
		}
		cur.Reset()
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "---" {
			flush()
			continue
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	flush()
	return docs
}

// controllersFromManifest extracts Deployment/StatefulSet/DaemonSet/Job entries from a rendered
// Helm manifest. ReplicaSet is skipped (charts template Deployment, not bare ReplicaSet, so it
// never appears standalone) and CronJob is skipped (it doesn't own Pods directly — it spawns Jobs,
// which own Pods — so listing its workload pods needs a different lookup than the other kinds).
func controllersFromManifest(manifest, releaseNamespace string) ([]ControllerRef, error) {
	seen := make(map[string]struct{})
	var items []ControllerRef
	for _, doc := range splitYAMLDocuments(manifest) {
		var h objHead
		if err := yaml.Unmarshal([]byte(doc), &h); err != nil {
			// skip non-object / partial docs
			continue
		}
		switch h.Kind {
		case "Deployment", "StatefulSet", "DaemonSet", "Job":
		default:
			continue
		}
		if h.Metadata.Name == "" {
			continue
		}
		ns := h.Metadata.Namespace
		if ns == "" {
			ns = releaseNamespace
		}
		key := h.Kind + "/" + ns + "/" + h.Metadata.Name
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		items = append(items, ControllerRef{Kind: h.Kind, APIVersion: h.APIVersion, Namespace: ns, Name: h.Metadata.Name})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].Namespace != items[j].Namespace {
			return items[i].Namespace < items[j].Namespace
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

func formatRunDuration(from, now time.Time) string {
	if from.IsZero() {
		return ""
	}
	sec := int(now.Sub(from).Seconds())
	if sec < 0 {
		sec = 0
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	var b strings.Builder
	if d > 0 {
		b.WriteString(strconv.Itoa(d))
		b.WriteByte('d')
	}
	if h > 0 {
		b.WriteString(strconv.Itoa(h))
		b.WriteByte('h')
	}
	if m > 0 {
		b.WriteString(strconv.Itoa(m))
		b.WriteByte('m')
	}
	if s > 0 || b.Len() == 0 {
		b.WriteString(strconv.Itoa(s))
		b.WriteByte('s')
	}
	return b.String()
}

// isGracefulNativeSidecarStop 仅在主容器全部正常完成后，接受 Sidecar 成功退出或 SIGTERM。
func isGracefulNativeSidecarStop(term *corev1.ContainerStateTerminated, allAppCompleted bool) bool {
	if term == nil || !allAppCompleted {
		return false
	}
	return (term.ExitCode == 0 && (term.Reason == "" || term.Reason == "Completed")) ||
		term.ExitCode == 143 || term.Signal == 15
}

func podStatusString(pod *corev1.Pod) string {
	if pod == nil {
		return "Unknown"
	}
	if pod.DeletionTimestamp != nil {
		return "Terminating"
	}
	if pod.Status.Reason != "" {
		return pod.Status.Reason
	}

	ics := pod.Status.InitContainerStatuses
	cs := pod.Status.ContainerStatuses
	sidecars := NativeSidecarNames(pod)
	allAppCompleted := pod.Status.Phase == corev1.PodSucceeded || (len(cs) > 0 && func() bool {
		for _, c := range cs {
			t := c.State.Terminated
			if t == nil || t.ExitCode != 0 || (t.Reason != "" && t.Reason != "Completed") {
				return false
			}
		}
		return true
	}())

	if len(ics) > 0 {
		doneCount := 0
		for _, ic := range ics {
			if term := ic.State.Terminated; term != nil {
				_, isSidecar := sidecars[ic.Name]
				normalInitDone := !isSidecar && term.ExitCode == 0 && (term.Reason == "" || term.Reason == "Completed")
				gracefulSidecarStop := isSidecar && isGracefulNativeSidecarStop(term, allAppCompleted)
				if normalInitDone || gracefulSidecarStop {
					doneCount++
					continue
				}
				if term.Reason != "" && (term.Reason != "Completed" || term.ExitCode != 0) {
					return "Init:" + term.Reason
				}
				if term.Signal != 0 {
					return fmt.Sprintf("Init:Signal:%d", term.Signal)
				}
				return fmt.Sprintf("Init:ExitCode:%d", term.ExitCode)
			}
			if wait := ic.State.Waiting; wait != nil {
				if wait.Reason != "" && wait.Reason != "PodInitializing" {
					return "Init:" + wait.Reason
				}
				return fmt.Sprintf("Init:%d/%d", doneCount, len(ics))
			}
			if ic.State.Running != nil {
				if _, isSidecar := sidecars[ic.Name]; isSidecar && ic.Started != nil && *ic.Started {
					doneCount++
					continue
				}
				return fmt.Sprintf("Init:%d/%d", doneCount, len(ics))
			}
		}
	}

	pick := func(statuses []corev1.ContainerStatus, onlyNonReady bool) string {
		for _, st := range statuses {
			if onlyNonReady && st.Ready {
				continue
			}
			if st.State.Waiting != nil && st.State.Waiting.Reason != "" {
				return st.State.Waiting.Reason
			}
			if term := st.State.Terminated; term != nil {
				if term.Reason != "" && (term.Reason != "Completed" || term.ExitCode != 0) {
					return term.Reason
				}
				if term.ExitCode != 0 {
					if term.Signal != 0 {
						return fmt.Sprintf("Signal:%d", term.Signal)
					}
					return fmt.Sprintf("ExitCode:%d", term.ExitCode)
				}
			}
		}
		return ""
	}
	if r := pick(cs, true); r != "" {
		return r
	}
	if r := pick(cs, false); r != "" {
		return r
	}
	if allAppCompleted {
		if pod.Status.Phase == corev1.PodSucceeded {
			return string(corev1.PodSucceeded)
		}
		return "Completed"
	}
	if pod.Status.Phase == corev1.PodRunning {
		for _, st := range cs {
			if !st.Ready {
				return "NotReady"
			}
		}
		for _, st := range ics {
			if _, isSidecar := sidecars[st.Name]; isSidecar && (st.Started == nil || !*st.Started || !st.Ready) {
				return "NotReady"
			}
		}
	}
	if pod.Status.Phase != "" {
		return string(pod.Status.Phase)
	}
	return "Unknown"
}

func podToWorkloadItem(pod corev1.Pod, now time.Time) WorkloadPodItem {
	restarts := PodTotalRestarts(&pod)
	create := pod.CreationTimestamp.UTC().Format(time.RFC3339)
	startStr := ""
	from := pod.CreationTimestamp.Time
	if pod.Status.StartTime != nil {
		startStr = pod.Status.StartTime.UTC().Format(time.RFC3339)
		from = pod.Status.StartTime.Time
	}
	return WorkloadPodItem{
		Name:         pod.Name,
		NodeName:     pod.Spec.NodeName,
		PodIP:        pod.Status.PodIP,
		RestartCount: restarts,
		CreateTime:   create,
		StartTime:    startStr,
		RunDuration:  formatRunDuration(from, now),
		Status:       podStatusString(&pod),
	}
}

func secretVersionLabel(s *corev1.Secret) int {
	if s == nil || s.Labels == nil {
		return 0
	}
	v, err := strconv.Atoi(s.Labels["version"])
	if err != nil {
		return 0
	}
	return v
}

func secretIsDeployed(s *corev1.Secret) bool {
	return s != nil && s.Labels != nil && s.Labels["status"] == "deployed"
}

// firstContainerImage reads the primary container image off a Pod template, used to
// cross-check the manifest snapshot against what's actually running.
func firstContainerImage(containers []corev1.Container) string {
	if len(containers) == 0 {
		return ""
	}
	return containers[0].Image
}

// fetchControllerLiveStatus cross-checks a manifest-derived ControllerRef against the live
// cluster object. A missing object is not an error (the manifest can outlive a deleted/drifted
// resource) — only real API errors propagate.
func fetchControllerLiveStatus(ctx context.Context, client kubernetes.Interface, namespace, kind, name string) (LiveStatus, error) {
	switch kind {
	case "Deployment":
		d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return LiveStatus{}, nil
		}
		if err != nil {
			return LiveStatus{}, fmt.Errorf("获取 Deployment 状态失败, %w", err)
		}
		var replicas int32
		if d.Spec.Replicas != nil {
			replicas = *d.Spec.Replicas
		}
		return LiveStatus{
			Exists:        true,
			Replicas:      replicas,
			ReadyReplicas: d.Status.ReadyReplicas,
			Image:         firstContainerImage(d.Spec.Template.Spec.Containers),
		}, nil
	case "StatefulSet":
		sts, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return LiveStatus{}, nil
		}
		if err != nil {
			return LiveStatus{}, fmt.Errorf("获取 StatefulSet 状态失败, %w", err)
		}
		var replicas int32
		if sts.Spec.Replicas != nil {
			replicas = *sts.Spec.Replicas
		}
		return LiveStatus{
			Exists:        true,
			Replicas:      replicas,
			ReadyReplicas: sts.Status.ReadyReplicas,
			Image:         firstContainerImage(sts.Spec.Template.Spec.Containers),
		}, nil
	case "DaemonSet":
		ds, err := client.AppsV1().DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return LiveStatus{}, nil
		}
		if err != nil {
			return LiveStatus{}, fmt.Errorf("获取 DaemonSet 状态失败, %w", err)
		}
		return LiveStatus{
			Exists:        true,
			Replicas:      ds.Status.DesiredNumberScheduled,
			ReadyReplicas: ds.Status.NumberReady,
			Image:         firstContainerImage(ds.Spec.Template.Spec.Containers),
		}, nil
	case "Job":
		j, err := client.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return LiveStatus{}, nil
		}
		if err != nil {
			return LiveStatus{}, fmt.Errorf("获取 Job 状态失败, %w", err)
		}
		// Job has no steady-state replica count (Parallelism/Completions describe a
		// run-to-completion batch, not a desired-replica set), so only image is meaningful here.
		return LiveStatus{
			Exists: true,
			Image:  firstContainerImage(j.Spec.Template.Spec.Containers),
		}, nil
	default:
		return LiveStatus{}, fmt.Errorf("%w: 不支持的 kind: %s", ErrBadRequest, kind)
	}
}

func revisionFromReleaseData(data map[string]interface{}, fallback int) int {
	if data == nil {
		return fallback
	}
	switch v := data["version"].(type) {
	case float64:
		return int(v)
	case json.Number:
		i, _ := v.Int64()
		return int(i)
	case int:
		return v
	case string:
		i, err := strconv.Atoi(v)
		if err == nil {
			return i
		}
	}
	return fallback
}

// ListReleaseControllers lists Deployment/StatefulSet/DaemonSet from the deployed Helm release Secret.
func (h *helm) ListReleaseControllers(client kubernetes.Interface, namespace, releaseName string) (*HelmControllersResp, error) {
	if namespace == "" || releaseName == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	list, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("owner=helm,name=%s", releaseName),
	})
	if err != nil {
		return nil, fmt.Errorf("获取 Helm release 失败, %w", err)
	}
	if len(list.Items) == 0 {
		return nil, ErrHelmReleaseNotFound
	}

	// Prefer the deployed revision; otherwise fall back to the highest revision seen
	// (e.g. mid-upgrade or failed releases still have a most-recent Secret worth showing).
	best := &list.Items[0]
	bestVer := secretVersionLabel(best)
	bestDeployed := secretIsDeployed(best)
	for i := 1; i < len(list.Items); i++ {
		cur := &list.Items[i]
		curDeployed := secretIsDeployed(cur)
		curVer := secretVersionLabel(cur)
		if curDeployed != bestDeployed {
			if curDeployed {
				best, bestVer, bestDeployed = cur, curVer, curDeployed
			}
			continue
		}
		if curVer > bestVer {
			best, bestVer, bestDeployed = cur, curVer, curDeployed
		}
	}

	raw, ok := best.Data["release"]
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("release Secret 缺少 data.release")
	}
	data, err := decodeHelmReleaseData(string(raw))
	if err != nil {
		return nil, err
	}
	manifest, _ := data["manifest"].(string)
	items, err := controllersFromManifest(manifest, namespace)
	if err != nil {
		return nil, err
	}
	for i := range items {
		live, err := fetchControllerLiveStatus(ctx, client, items[i].Namespace, items[i].Kind, items[i].Name)
		if err != nil {
			return nil, err
		}
		items[i].Live = live
	}
	rev := revisionFromReleaseData(data, bestVer)
	return &HelmControllersResp{
		Release:   releaseName,
		Namespace: namespace,
		Revision:  rev,
		Items:     items,
		Total:     len(items),
	}, nil
}

// ListWorkloadPods lists pods for a live controller via its full LabelSelector.
func (h *helm) ListWorkloadPods(client kubernetes.Interface, namespace, kind, name string) (*WorkloadPodsResp, error) {
	if namespace == "" || kind == "" || name == "" {
		return nil, fmt.Errorf("%w: namespace、kind、name 不能为空", ErrBadRequest)
	}
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	var selector *metav1.LabelSelector
	switch kind {
	case "Deployment":
		dep, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, ErrWorkloadNotFound
			}
			return nil, fmt.Errorf("获取 Deployment 失败, %w", err)
		}
		selector = dep.Spec.Selector
	case "StatefulSet":
		sts, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, ErrWorkloadNotFound
			}
			return nil, fmt.Errorf("获取 StatefulSet 失败, %w", err)
		}
		selector = sts.Spec.Selector
	case "DaemonSet":
		ds, err := client.AppsV1().DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, ErrWorkloadNotFound
			}
			return nil, fmt.Errorf("获取 DaemonSet 失败, %w", err)
		}
		selector = ds.Spec.Selector
	case "Job":
		job, err := client.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, ErrWorkloadNotFound
			}
			return nil, fmt.Errorf("获取 Job 失败, %w", err)
		}
		selector = job.Spec.Selector
	default:
		return nil, fmt.Errorf("%w: 不支持的 kind: %s", ErrBadRequest, kind)
	}

	sel, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil {
		return nil, fmt.Errorf("非法 selector: %w", err)
	}
	podList, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: sel.String(),
	})
	if err != nil {
		return nil, fmt.Errorf("列出 Pod 失败, %w", err)
	}

	now := time.Now()
	items := make([]WorkloadPodItem, 0, len(podList.Items))
	for i := range podList.Items {
		items = append(items, podToWorkloadItem(podList.Items[i], now))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return &WorkloadPodsResp{Items: items, Total: len(items)}, nil
}

func extractReleaseSummary(sec *corev1.Secret, decoded map[string]interface{}) HelmReleaseSummary {
	name := ""
	if sec.Labels != nil {
		name = sec.Labels["name"]
	}
	if name == "" {
		if n, ok := decoded["name"].(string); ok {
			name = n
		}
	}
	rev := revisionFromReleaseData(decoded, secretVersionLabel(sec))
	status := ""
	if sec.Labels != nil {
		status = sec.Labels["status"]
	}
	updated := ""
	desc := ""
	if info, ok := decoded["info"].(map[string]interface{}); ok {
		if st, ok := info["status"].(string); ok && st != "" {
			status = st
		}
		if ld, ok := info["last_deployed"].(string); ok && ld != "" {
			updated = ld
		}
		if d, ok := info["description"].(string); ok {
			desc = d
		}
	}
	if updated == "" && !sec.CreationTimestamp.IsZero() {
		updated = sec.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	chartName, chartVer, appVer := "", "", ""
	if chart, ok := decoded["chart"].(map[string]interface{}); ok {
		if metaMap, ok := chart["metadata"].(map[string]interface{}); ok {
			chartName, _ = metaMap["name"].(string)
			chartVer, _ = metaMap["version"].(string)
			appVer, _ = metaMap["appVersion"].(string)
		}
	}
	return HelmReleaseSummary{
		Name:         name,
		Namespace:    sec.Namespace,
		Revision:     rev,
		Status:       status,
		Chart:        chartName,
		ChartVersion: chartVer,
		AppVersion:   appVer,
		Updated:      updated,
		Description:  desc,
	}
}

func pickBestHelmSecret(secrets []corev1.Secret) *corev1.Secret {
	if len(secrets) == 0 {
		return nil
	}
	best := &secrets[0]
	bestVer := secretVersionLabel(best)
	bestDeployed := secretIsDeployed(best)
	for i := 1; i < len(secrets); i++ {
		cur := &secrets[i]
		curDeployed := secretIsDeployed(cur)
		curVer := secretVersionLabel(cur)
		if curDeployed != bestDeployed {
			if curDeployed {
				best, bestVer, bestDeployed = cur, curVer, curDeployed
			}
			continue
		}
		if curVer > bestVer {
			best, bestVer, bestDeployed = cur, curVer, curDeployed
		}
	}
	return best
}

// ListReleases 列出集群/命名空间下的 Helm Release 摘要列表（按 release 分组取当前激活或最高版本）
func (h *helm) ListReleases(client kubernetes.Interface, namespace, filterName string) ([]HelmReleaseSummary, error) {
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	list, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "owner=helm",
	})
	if err != nil {
		return nil, fmt.Errorf("获取 Helm Release Secret 列表失败: %w", err)
	}

	grouped := make(map[string][]corev1.Secret)
	for _, sec := range list.Items {
		relName := ""
		if sec.Labels != nil {
			relName = sec.Labels["name"]
		}
		if relName == "" {
			continue
		}
		if filterName != "" && !strings.Contains(strings.ToLower(relName), strings.ToLower(filterName)) {
			continue
		}
		key := sec.Namespace + "/" + relName
		grouped[key] = append(grouped[key], sec)
	}

	out := make([]HelmReleaseSummary, 0, len(grouped))
	for _, secs := range grouped {
		best := pickBestHelmSecret(secs)
		if best == nil {
			continue
		}
		var decoded map[string]interface{}
		if raw, ok := best.Data["release"]; ok && len(raw) > 0 {
			decoded, _ = decodeHelmReleaseData(string(raw))
		}
		out = append(out, extractReleaseSummary(best, decoded))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// GetReleaseDetail 获取单个 Helm Release 的完整详情（Values、Config、Manifest、历史版本与工作负载状态）
func (h *helm) GetReleaseDetail(client kubernetes.Interface, namespace, releaseName string) (*HelmReleaseDetail, error) {
	if strings.TrimSpace(namespace) == "" || strings.TrimSpace(releaseName) == "" {
		return nil, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()

	list, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("owner=helm,name=%s", releaseName),
	})
	if err != nil {
		return nil, fmt.Errorf("获取 Helm Release 失败: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, ErrHelmReleaseNotFound
	}

	history := make([]HelmReleaseSummary, 0, len(list.Items))
	decodedBySecName := make(map[string]map[string]interface{}, len(list.Items))
	for i := range list.Items {
		sec := &list.Items[i]
		var dec map[string]interface{}
		if raw, ok := sec.Data["release"]; ok && len(raw) > 0 {
			dec, _ = decodeHelmReleaseData(string(raw))
		}
		decodedBySecName[sec.Name] = dec
		history = append(history, extractReleaseSummary(sec, dec))
	}
	sort.Slice(history, func(i, j int) bool { return history[i].Revision > history[j].Revision })

	best := pickBestHelmSecret(list.Items)
	bestDec := decodedBySecName[best.Name]
	summary := extractReleaseSummary(best, bestDec)

	var valuesMap map[string]interface{}
	if chart, ok := bestDec["chart"].(map[string]interface{}); ok {
		valuesMap, _ = chart["values"].(map[string]interface{})
	}
	if valuesMap == nil {
		valuesMap = map[string]interface{}{}
	}
	configMap, _ := bestDec["config"].(map[string]interface{})
	if configMap == nil {
		configMap = map[string]interface{}{}
	}
	manifest, _ := bestDec["manifest"].(string)
	notes := ""
	if info, ok := bestDec["info"].(map[string]interface{}); ok {
		notes, _ = info["notes"].(string)
	}

	controllers, _ := controllersFromManifest(manifest, namespace)
	for i := range controllers {
		if live, err := fetchControllerLiveStatus(ctx, client, controllers[i].Namespace, controllers[i].Kind, controllers[i].Name); err == nil {
			controllers[i].Live = live
		}
	}
	if controllers == nil {
		controllers = []ControllerRef{}
	}

	return &HelmReleaseDetail{
		HelmReleaseSummary: summary,
		Values:             valuesMap,
		Config:             configMap,
		Manifest:           manifest,
		Notes:              notes,
		History:            history,
		Controllers:        controllers,
	}, nil
}

type clusterDynamicClient struct {
	dynamic.Interface
	restCfg *rest.Config
	cluster string
}

// GetDynamicAndMapper 从集群配置构造 dynamic.Interface 与 RESTMapper
func (h *helm) GetDynamicAndMapper(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
	conf, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return nil, nil, err
	}
	if conf == nil {
		return nil, nil, errors.New("缺少集群 REST 配置")
	}
	dyn, err := dynamic.NewForConfig(conf)
	if err != nil {
		return nil, nil, fmt.Errorf("创建 dynamic client 失败: %w", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(conf)
	if err != nil {
		return nil, nil, fmt.Errorf("创建 discovery client 失败: %w", err)
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc))
	return &clusterDynamicClient{Interface: dyn, restCfg: conf, cluster: K8s.Normalize(strings.TrimSpace(cluster))}, mapper, nil
}

// Helm v3 Rollback.Run 没有 ctx 参数。保留 SDK 自己的请求超时，并将调用方取消传播到响应体读取结束。
type helmRollbackTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t helmRollbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.ctx.Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(t.ctx, cancel)
	release := func() {
		stop()
		cancel()
	}
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil || resp.Body == nil {
		release()
		return resp, err
	}
	resp.Body = helmRollbackBody{ReadCloser: resp.Body, release: release}
	return resp, nil
}

type helmRollbackBody struct {
	io.ReadCloser
	release func()
}

func (b helmRollbackBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}

// RollbackRelease 用初始化客户端时的同一份集群配置执行 Helm SDK 回滚。仅更新 Secret 无法恢复资源。
func (h *helm) RollbackRelease(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, mapper meta.RESTMapper, cluster, namespace, releaseName string, targetRevision int, _ string) error {
	return h.rollbackRelease(ctx, client, dyn, mapper, cluster, namespace, releaseName, targetRevision, nil)
}

func (h *helm) rollbackRelease(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, mapper meta.RESTMapper, cluster, namespace, releaseName string, targetRevision int, afterRollback func(context.Context, string)) error {
	if strings.TrimSpace(namespace) == "" || strings.TrimSpace(releaseName) == "" || targetRevision <= 0 {
		return fmt.Errorf("%w: namespace、release_name 必填且 revision > 0", ErrBadRequest)
	}
	ctx, cancel := context.WithTimeout(ctx, marketHelmTimeout)
	defer cancel()
	return withVoidMarketReleaseLock(ctx, cluster, namespace, releaseName, func() error {
		cd, ok := dyn.(*clusterDynamicClient)
		if client == nil || !ok || cd == nil || cd.Interface == nil || cd.restCfg == nil || mapper == nil {
			return errors.New("Helm 回滚客户端未就绪")
		}
		conf := rest.CopyConfig(cd.restCfg)
		conf.Wrap(func(base http.RoundTripper) http.RoundTripper {
			return helmRollbackTransport{ctx: ctx, base: base}
		})
		key, err := runHelmSDKRollback(conf, namespace, releaseName, targetRevision)
		if err == nil && afterRollback != nil {
			afterRollback(ctx, key)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	})
}

// UninstallRelease 卸载 Helm Release：有 RestConfig 时优先走 Helm v3 SDK，否则保留 fake-client 单元测试回退路径。
func (h *helm) UninstallRelease(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, mapper meta.RESTMapper, namespace, releaseName string) (int, error) {
	if strings.TrimSpace(namespace) == "" || strings.TrimSpace(releaseName) == "" {
		return 0, fmt.Errorf("%w: namespace 与 release_name 不能为空", ErrBadRequest)
	}
	cluster := ""
	if cd, ok := dyn.(*clusterDynamicClient); ok {
		cluster = cd.cluster
	}
	var removedCount int
	err := withVoidMarketReleaseLock(ctx, cluster, namespace, releaseName, func() error {
		if cd, ok := dyn.(*clusterDynamicClient); ok && cd.restCfg != nil {
			n, uerr := helmSDKUninstallWithConfig(cd.restCfg, namespace, releaseName)
			removedCount = n
			return uerr
		}
		list, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: fmt.Sprintf("owner=helm,name=%s", releaseName),
		})
		if err != nil {
			return fmt.Errorf("获取 Helm Release Secret 失败: %w", err)
		}
		if len(list.Items) == 0 {
			return ErrHelmReleaseNotFound
		}
		if best := pickBestHelmSecret(list.Items); best != nil && dyn != nil && mapper != nil {
			if raw, ok := best.Data["release"]; ok && len(raw) > 0 {
				if dec, derr := decodeHelmReleaseData(string(raw)); derr == nil {
					manifest, _ := dec["manifest"].(string)
					removedCount += deleteManifestResourcesReverse(ctx, dyn, mapper, namespace, manifest)
				}
			}
		}
		for i := range list.Items {
			secName := list.Items[i].Name
			if err := client.CoreV1().Secrets(namespace).Delete(ctx, secName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("删除 Helm Secret %s 失败: %w", secName, err)
			}
			removedCount++
		}
		return nil
	})
	return removedCount, err
}
