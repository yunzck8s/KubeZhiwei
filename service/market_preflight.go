package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const preflightKubeTimeout = 5 * time.Second

// ExtendedPreflightResult 汇总 Helm 渲染产物针对目标集群的扩展预检明细（切片均保证非 nil）。
type ExtendedPreflightResult struct {
	Checks                  []MarketPreflightCheck `json:"checks"`
	RequiredRBACResources   []string               `json:"required_rbac_resources"`
	MissingStorageClasses   []string               `json:"missing_storage_classes"`
	AvailableStorageClasses []string               `json:"available_storage_classes"`
}

// StackConflictCheckInput 描述套装部署前需要检测的存量冲突规则。
type StackConflictCheckInput struct {
	Type         string   `json:"type"`
	Namespace    string   `json:"namespace"`
	ReleaseNames []string `json:"release_names"`
	Action       string   `json:"action"` // warn | block
	Message      string   `json:"message"`
}

// CheckStackPreflightConflicts 检测目标集群中是否已存在与套装声明冲突的 Helm Release。
func CheckStackPreflightConflicts(ctx context.Context, client kubernetes.Interface, conflicts []StackConflictCheckInput) (checks []MarketPreflightCheck, blocked bool) {
	specs := make([]MarketStackConflictSpec, 0, len(conflicts))
	for _, c := range conflicts {
		specs = append(specs, MarketStackConflictSpec{
			Type: c.Type, Namespace: c.Namespace, ReleaseNames: c.ReleaseNames, Action: c.Action, Message: c.Message,
		})
	}
	checks, _, blocked = CheckStackPreflightConflictMatches(ctx, client, specs)
	return checks, blocked
}

// CheckStackPreflightConflictMatches 检测目标集群中已存在的冲突 Helm Release，同时返回预检项与命中详情。
func CheckStackPreflightConflictMatches(ctx context.Context, client kubernetes.Interface, conflicts []MarketStackConflictSpec) (checks []MarketPreflightCheck, matches []MarketStackConflictMatch, blocked bool) {
	checks = make([]MarketPreflightCheck, 0)
	matches = make([]MarketStackConflictMatch, 0)
	if len(conflicts) == 0 || isNilK8sClient(client) {
		return checks, matches, false
	}
	if ctx != nil && ctx.Err() != nil {
		return checks, matches, false
	}

	for _, c := range conflicts {
		if !strings.EqualFold(strings.TrimSpace(c.Type), "helm_release") {
			continue
		}
		ns := strings.TrimSpace(c.Namespace)
		want := make(map[string]bool, len(c.ReleaseNames))
		for _, rn := range c.ReleaseNames {
			if trimmed := strings.TrimSpace(rn); trimmed != "" {
				want[trimmed] = true
			}
		}
		if len(want) == 0 {
			continue
		}

		releases, err := Helm.ListReleases(client, ns, "")
		if err != nil {
			continue
		}
		matchedSet := make(map[string]bool)
		matched := make([]string, 0)
		for _, rel := range releases {
			if want[rel.Name] && !matchedSet[rel.Name] {
				matchedSet[rel.Name] = true
				matched = append(matched, rel.Name)
			}
		}
		if len(matched) == 0 {
			continue
		}
		sort.Strings(matched)

		status := "warn"
		action := strings.ToLower(strings.TrimSpace(c.Action))
		if action == "block" {
			status = "fail"
			blocked = true
		} else if action == "" {
			action = "warn"
		}
		checkName := "stack_conflict"
		if ns != "" {
			checkName = "stack_conflict_" + ns
		}
		msg := strings.TrimSpace(c.Message)
		if msg != "" {
			if ns != "" {
				msg = fmt.Sprintf("%s (命名空间 %s 已存在 Release: %s)", msg, ns, strings.Join(matched, ", "))
			} else {
				msg = fmt.Sprintf("%s (已存在 Release: %s)", msg, strings.Join(matched, ", "))
			}
		} else if ns != "" {
			msg = fmt.Sprintf("命名空间 %s 检测到冲突 Helm Release: %s", ns, strings.Join(matched, ", "))
		} else {
			msg = fmt.Sprintf("检测到冲突 Helm Release: %s", strings.Join(matched, ", "))
		}
		checks = append(checks, MarketPreflightCheck{
			Name:    checkName,
			Status:  status,
			Message: msg,
		})
		matches = append(matches, MarketStackConflictMatch{
			Type:               strings.TrimSpace(c.Type),
			Namespace:          ns,
			ReleaseNames:       nonNilStrings(c.ReleaseNames),
			Action:             action,
			AllowGuidedCleanup: c.AllowGuidedCleanup,
			Message:            msg,
			ExistingReleases:   nonNilStrings(matched),
		})
	}
	return checks, matches, blocked
}

// evaluateStackSpecPreflight 统一评估 Stack bundle.yaml 中声明的全部 preflight 约束（超管权限、节点数、StorageClass、节点标签与存量冲突）。
func evaluateStackSpecPreflight(
	ctx context.Context,
	client kubernetes.Interface,
	spec *MarketStackSpec,
	hints *MarketClusterEnvHints,
	principal *store.Principal,
	checkConflicts bool,
) (checks []MarketPreflightCheck, conflicts []MarketStackConflictMatch, blocked bool, adminForbidden bool) {
	checks = make([]MarketPreflightCheck, 0)
	conflicts = make([]MarketStackConflictMatch, 0)
	if spec == nil || spec.Preflight == nil {
		return checks, conflicts, false, false
	}
	pf := spec.Preflight

	if pf.RequiresClusterAdmin && (principal == nil || (!principal.IsSuperAdmin && !principal.Breakglass)) {
		adminForbidden = true
		blocked = true
		checks = append(checks, MarketPreflightCheck{
			Name:    "requires_cluster_admin",
			Status:  "fail",
			Message: "该 Stack 套装要求集群超级管理员权限",
		})
	}

	nodeCount := 0
	if hints != nil {
		nodeCount = hints.NodeCount
	}
	checks = append(checks, CheckClusterNodeCountPreflight(nodeCount, pf.MinNodes, pf.RecommendedNodes)...)

	reqSCs := cleanUniqueStrings(pf.RequiredStorageClasses)
	if len(reqSCs) > 0 {
		if !isNilK8sClient(client) {
			var scRes ExtendedPreflightResult
			checkPreflightStorageClasses(ctx, client, reqSCs, &scRes)
			for _, chk := range scRes.Checks {
				chk.Name = "required_storage_classes"
				if len(scRes.MissingStorageClasses) > 0 {
					chk.Status = "fail"
					blocked = true
				}
				checks = append(checks, chk)
			}
		} else if hints != nil && len(hints.StorageClasses) > 0 {
			avail := make(map[string]bool, len(hints.StorageClasses))
			for _, s := range hints.StorageClasses {
				avail[s] = true
			}
			var missing []string
			for _, sc := range reqSCs {
				if !avail[sc] {
					missing = append(missing, sc)
				}
			}
			if len(missing) > 0 {
				blocked = true
				checks = append(checks, MarketPreflightCheck{
					Name:    "required_storage_classes",
					Status:  "fail",
					Message: fmt.Sprintf("缺少必需的 StorageClass (%s)；集群可用: %s", strings.Join(missing, ", "), strings.Join(hints.StorageClasses, ", ")),
				})
			} else {
				checks = append(checks, MarketPreflightCheck{
					Name:    "required_storage_classes",
					Status:  "pass",
					Message: fmt.Sprintf("StorageClass 就绪 (%s)", strings.Join(reqSCs, ", ")),
				})
			}
		}
	}

	reqLabels := cleanUniqueStrings(pf.RequiredNodeLabels)
	if len(reqLabels) > 0 && !isNilK8sClient(client) {
		var nlRes ExtendedPreflightResult
		checkPreflightNodeAffinity(ctx, client, nil, reqLabels, &nlRes)
		for _, chk := range nlRes.Checks {
			chk.Name = "required_node_labels"
			if chk.Status == "warn" {
				chk.Status = "fail"
				blocked = true
			}
			checks = append(checks, chk)
		}
	}

	if checkConflicts && len(pf.Conflicts) > 0 {
		cChecks, cMatches, cBlocked := CheckStackPreflightConflictMatches(ctx, client, pf.Conflicts)
		checks = append(checks, cChecks...)
		conflicts = append(conflicts, cMatches...)
		if cBlocked {
			blocked = true
		}
	}

	for _, chk := range checks {
		if chk.Status == "fail" {
			blocked = true
			break
		}
	}
	return checks, conflicts, blocked, adminForbidden
}

func cleanUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		addUniqueString(&out, seen, raw)
	}
	return out
}

var (
	stackConflictCleanupWaitTimeout  = 120 * time.Second
	stackConflictCleanupPollInterval = 2 * time.Second
)

func waitConflictReleasePodsTerminated(ctx context.Context, client kubernetes.Interface, ns string, releases []string) error {
	if isNilK8sClient(client) || len(releases) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := stackConflictCleanupWaitTimeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	interval := stackConflictCleanupPollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	targetSet := make(map[string]bool, len(releases))
	for _, rn := range releases {
		targetSet[rn] = true
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		callCtx, callCancel := context.WithTimeout(waitCtx, stackWaitPerCallTimeout)
		pods, err := client.CoreV1().Pods(ns).List(callCtx, metav1.ListOptions{})
		callCancel()
		var remaining []string
		if err == nil {
			for i := range pods.Items {
				pod := &pods.Items[i]
				if podMatchesAnyHelmRelease(pod, targetSet) {
					remaining = append(remaining, pod.Name)
				}
			}
		}
		if err == nil && len(remaining) == 0 {
			return nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if len(remaining) > 0 {
				return fmt.Errorf("等待命名空间 %s 冲突 Release (%s) 关联 Pod 终止超时 (%s)，剩余 Pod: %s",
					ns, strings.Join(releases, ", "), timeout, strings.Join(remaining, ", "))
			}
			return fmt.Errorf("等待命名空间 %s 冲突 Release 关联资源终止超时 (%s): %w", ns, timeout, waitCtx.Err())
		case <-timer.C:
		}
	}
}

func podMatchesAnyHelmRelease(pod *corev1.Pod, targetSet map[string]bool) bool {
	if pod == nil || len(pod.Labels) == 0 {
		return false
	}
	if rn := strings.TrimSpace(pod.Labels["app.kubernetes.io/instance"]); rn != "" && targetSet[rn] {
		return true
	}
	if rn := strings.TrimSpace(pod.Labels["release"]); rn != "" && targetSet[rn] {
		return true
	}
	return false
}

// CheckClusterNodeCountPreflight 校验目标集群节点数是否满足套装最低及推荐节点数要求。
func CheckClusterNodeCountPreflight(nodeCount, minNodes, recommendedNodes int) []MarketPreflightCheck {
	checks := make([]MarketPreflightCheck, 0, 1)
	if minNodes <= 0 && recommendedNodes <= 0 {
		return checks
	}
	if minNodes > 0 && nodeCount < minNodes {
		checks = append(checks, MarketPreflightCheck{
			Name:    "node_count",
			Status:  "fail",
			Message: fmt.Sprintf("集群节点数 (%d) 低于最低要求 (%d)", nodeCount, minNodes),
		})
		return checks
	}
	if recommendedNodes > 0 && nodeCount < recommendedNodes {
		checks = append(checks, MarketPreflightCheck{
			Name:    "node_count",
			Status:  "warn",
			Message: fmt.Sprintf("集群节点数 (%d) 低于推荐节点数 (%d)，高可用或反亲和调度可能受限", nodeCount, recommendedNodes),
		})
		return checks
	}
	checks = append(checks, MarketPreflightCheck{
		Name:    "node_count",
		Status:  "pass",
		Message: fmt.Sprintf("集群节点数 (%d) 满足部署要求", nodeCount),
	})
	return checks
}

type workloadNodeSelector struct {
	workload string
	selector map[string]string
}

var rbacProtectedKinds = map[string]bool{
	"Role":               true,
	"RoleBinding":        true,
	"ClusterRole":        true,
	"ClusterRoleBinding": true,
}

// RunExtendedPreflightChecks 对渲染后的多文档清单执行 StorageClass、节点亲和标签与 RBAC 资源预检。
func RunExtendedPreflightChecks(ctx context.Context, client kubernetes.Interface, ns, releaseName, renderedManifest string, requiredNodeLabels []string) ExtendedPreflightResult {
	_ = releaseName
	res := ExtendedPreflightResult{
		Checks:                  make([]MarketPreflightCheck, 0),
		RequiredRBACResources:   make([]string, 0),
		MissingStorageClasses:   make([]string, 0),
		AvailableStorageClasses: make([]string, 0),
	}
	if ctx == nil {
		ctx = context.Background()
	}

	referencedSCs, nodeSelectors, rbacResources := scanManifestPreflightTargets(ns, renderedManifest)
	res.RequiredRBACResources = rbacResources

	if !isNilK8sClient(client) {
		checkPreflightStorageClasses(ctx, client, referencedSCs, &res)
		checkPreflightNodeAffinity(ctx, client, nodeSelectors, requiredNodeLabels, &res)
	}

	if len(res.RequiredRBACResources) > 0 {
		res.Checks = append(res.Checks, MarketPreflightCheck{
			Name:    "rbac_resources",
			Status:  "warn",
			Message: fmt.Sprintf("清单包含 RBAC 权限资源 (%s)，非超级管理员部署将被安全策略拦截，请由超级管理员执行", strings.Join(res.RequiredRBACResources, ", ")),
		})
	}
	return res
}

func scanManifestPreflightTargets(defaultNS, renderedManifest string) (referencedSCs []string, selectors []workloadNodeSelector, rbacResources []string) {
	scSeen := make(map[string]bool)
	rbacResources = make([]string, 0)
	for _, doc := range splitYAMLDocuments(renderedManifest) {
		jb, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil || len(jb) == 0 {
			continue
		}
		var u unstructured.Unstructured
		if err := u.UnmarshalJSON(jb); err != nil {
			continue
		}
		gvk := u.GroupVersionKind()
		kind := gvk.Kind

		switch kind {
		case "PersistentVolumeClaim":
			if sc, ok, _ := unstructured.NestedString(u.Object, "spec", "storageClassName"); ok {
				addUniqueString(&referencedSCs, scSeen, sc)
			}
		case "StatefulSet":
			if templates, ok, _ := unstructured.NestedSlice(u.Object, "spec", "volumeClaimTemplates"); ok {
				for _, item := range templates {
					tplMap, ok := item.(map[string]interface{})
					if !ok {
						continue
					}
					if sc, ok, _ := unstructured.NestedString(tplMap, "spec", "storageClassName"); ok {
						addUniqueString(&referencedSCs, scSeen, sc)
					}
				}
			}
		}

		if workloadKinds[kind] {
			if podSpec := extractPodSpec(kind, u.Object); podSpec != nil {
				if sel := extractStringMap(podSpec["nodeSelector"]); len(sel) > 0 {
					selectors = append(selectors, workloadNodeSelector{
						workload: formatWorkloadRef(kind, u.Object),
						selector: sel,
					})
				}
			}
		}

		if strings.EqualFold(strings.TrimSpace(gvk.Group), "rbac.authorization.k8s.io") && rbacProtectedKinds[kind] {
			rbacResources = append(rbacResources, formatRBACResourceRef(kind, defaultNS, &u))
		}
	}
	sort.Strings(referencedSCs)
	return referencedSCs, selectors, rbacResources
}

func checkPreflightStorageClasses(ctx context.Context, client kubernetes.Interface, referencedSCs []string, res *ExtendedPreflightResult) {
	tCtx, cancel := context.WithTimeout(ctx, preflightKubeTimeout)
	defer cancel()
	scList, err := client.StorageV1().StorageClasses().List(tCtx, metav1.ListOptions{})
	if err != nil {
		return
	}
	availMap := make(map[string]bool, len(scList.Items))
	for _, sc := range scList.Items {
		availMap[sc.Name] = true
		res.AvailableStorageClasses = append(res.AvailableStorageClasses, sc.Name)
	}
	sort.Strings(res.AvailableStorageClasses)

	for _, scName := range referencedSCs {
		if !availMap[scName] {
			res.MissingStorageClasses = append(res.MissingStorageClasses, scName)
		}
	}
	sort.Strings(res.MissingStorageClasses)

	if len(res.MissingStorageClasses) > 0 {
		availDesc := "无"
		if len(res.AvailableStorageClasses) > 0 {
			availDesc = strings.Join(res.AvailableStorageClasses, ", ")
		}
		res.Checks = append(res.Checks, MarketPreflightCheck{
			Name:    "storage_class",
			Status:  "warn",
			Message: fmt.Sprintf("引用了缺失的 StorageClass (%s)；集群可用 StorageClass: %s", strings.Join(res.MissingStorageClasses, ", "), availDesc),
		})
		return
	}
	if len(referencedSCs) > 0 {
		res.Checks = append(res.Checks, MarketPreflightCheck{
			Name:    "storage_class",
			Status:  "pass",
			Message: fmt.Sprintf("StorageClass 就绪 (%s)", strings.Join(referencedSCs, ", ")),
		})
	}
}

func checkPreflightNodeAffinity(ctx context.Context, client kubernetes.Interface, selectors []workloadNodeSelector, requiredNodeLabels []string, res *ExtendedPreflightResult) {
	cleanLabels := make([]string, 0, len(requiredNodeLabels))
	for _, lbl := range requiredNodeLabels {
		if t := strings.TrimSpace(lbl); t != "" {
			cleanLabels = append(cleanLabels, t)
		}
	}
	if len(selectors) == 0 && len(cleanLabels) == 0 {
		return
	}

	nCtx, cancel := context.WithTimeout(ctx, preflightKubeTimeout)
	defer cancel()
	nodeList, err := client.CoreV1().Nodes().List(nCtx, metav1.ListOptions{})
	if err != nil {
		return
	}

	var unmatched []string
	for _, ws := range selectors {
		matched := false
		for _, node := range nodeList.Items {
			if nodeMatchesSelector(node.Labels, ws.selector) {
				matched = true
				break
			}
		}
		if !matched {
			unmatched = append(unmatched, fmt.Sprintf("%s nodeSelector(%s)", ws.workload, formatSelectorLabels(ws.selector)))
		}
	}
	for _, lbl := range cleanLabels {
		matched := false
		for _, node := range nodeList.Items {
			if nodeMatchesLabelRequirement(node.Labels, lbl) {
				matched = true
				break
			}
		}
		if !matched {
			unmatched = append(unmatched, fmt.Sprintf("缺少节点标签 %s", lbl))
		}
	}

	if len(unmatched) > 0 {
		res.Checks = append(res.Checks, MarketPreflightCheck{
			Name:    "node_affinity",
			Status:  "warn",
			Message: "没有节点满足调度标签要求: " + strings.Join(unmatched, "; "),
		})
		return
	}
	res.Checks = append(res.Checks, MarketPreflightCheck{
		Name:    "node_affinity",
		Status:  "pass",
		Message: "节点亲和与调度标签均已匹配集群节点",
	})
}

func formatRBACResourceRef(kind, defaultNS string, u *unstructured.Unstructured) string {
	name := strings.TrimSpace(u.GetName())
	if kind == "ClusterRole" || kind == "ClusterRoleBinding" {
		return kind + "/" + name
	}
	objNS := firstNonEmpty(strings.TrimSpace(u.GetNamespace()), strings.TrimSpace(defaultNS))
	if objNS != "" {
		return fmt.Sprintf("%s/%s/%s", kind, objNS, name)
	}
	return kind + "/" + name
}

func addUniqueString(dst *[]string, seen map[string]bool, raw string) {
	s := strings.TrimSpace(raw)
	if s == "" || seen[s] {
		return
	}
	seen[s] = true
	*dst = append(*dst, s)
}

func extractStringMap(raw interface{}) map[string]string {
	m, ok := raw.(map[string]interface{})
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if sv, ok := v.(string); ok {
			out[k] = sv
		}
	}
	return out
}

func nodeMatchesSelector(nodeLabels, selector map[string]string) bool {
	for k, v := range selector {
		nv, ok := nodeLabels[k]
		if !ok || nv != v {
			return false
		}
	}
	return true
}

func nodeMatchesLabelRequirement(nodeLabels map[string]string, req string) bool {
	if idx := strings.Index(req, "="); idx > 0 {
		k := strings.TrimSpace(req[:idx])
		v := strings.TrimSpace(req[idx+1:])
		nv, ok := nodeLabels[k]
		return ok && nv == v
	}
	_, ok := nodeLabels[req]
	return ok
}

func formatSelectorLabels(sel map[string]string) string {
	keys := make([]string, 0, len(sel))
	for k := range sel {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, sel[k]))
	}
	return strings.Join(parts, ",")
}
