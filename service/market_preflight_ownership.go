package service

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

const (
	ownershipCheckTotalTimeout   = 10 * time.Second
	ownershipCheckPerCallTimeout = 5 * time.Second
	ownershipCheckNSFastTimeout  = 2 * time.Second
	ownershipCheckMaxConcurrency = 8
)

type ownershipTarget struct {
	gvr        schema.GroupVersionResource
	namespaced bool
	ns         string
	name       string
	ref        string
}

type ownershipConflictFinding struct {
	ref      string
	ownerRel string
	ownerNS  string
}

// checkHelmManifestOwnershipConflicts 检测待部署 Helm 非 Hook 模板资源是否与集群既有资源存在 Helm 归属冲突，
// 提前拦截 Helm 安装/升级时的 annotation validation error 或同名无归属资源冲突。
func checkHelmManifestOwnershipConflicts(
	ctx context.Context,
	kubeClient kubernetes.Interface,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	mode, targetNS, releaseName, renderedManifest string,
	ch *chart.Chart,
) (*MarketPreflightCheck, []MarketStackConflictMatch) {
	normMode := strings.ToLower(strings.TrimSpace(mode))
	if dyn == nil || mapper == nil || strings.TrimSpace(renderedManifest) == "" ||
		(normMode != "install" && normMode != "upgrade_chart") {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	chartCRDNames := collectChartCRDObjectNames(ch)
	targets, uniqueNS := collectOwnershipTargets(mapper, strings.TrimSpace(targetNS), renderedManifest, chartCRDNames)
	if len(targets) == 0 {
		return nil, nil
	}

	if !isNilK8sClient(kubeClient) && len(uniqueNS) > 0 {
		nsExists := probeExistingNamespaces(ctx, kubeClient, uniqueNS)
		filtered := make([]ownershipTarget, 0, len(targets))
		for _, t := range targets {
			if !t.namespaced || nsExists[t.ns] {
				filtered = append(filtered, t)
			}
		}
		targets = filtered
		if len(targets) == 0 {
			return nil, nil
		}
	}

	findings := queryOwnershipConflicts(ctx, dyn, targets, normMode, strings.TrimSpace(targetNS), strings.TrimSpace(releaseName))
	if len(findings) == 0 {
		return nil, nil
	}
	return buildOwnershipConflictOutputs(strings.TrimSpace(targetNS), strings.TrimSpace(releaseName), findings)
}

func collectOwnershipTargets(
	mapper meta.RESTMapper,
	targetNS, renderedManifest string,
	chartCRDNames map[string]bool,
) ([]ownershipTarget, []string) {
	docs, ok := splitCleanYAMLDocs(renderedManifest)
	if !ok {
		docs = splitYAMLDocuments(renderedManifest)
	}
	seenTarget := make(map[string]bool)
	nsSeen := make(map[string]bool)
	var targets []ownershipTarget
	var uniqueNS []string

	for _, doc := range docs {
		jb, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil || string(bytes.TrimSpace(jb)) == "null" {
			continue
		}
		var root unstructured.Unstructured
		if err := root.UnmarshalJSON(jb); err != nil {
			continue
		}
		items := expandUnstructuredItems(&root)
		for _, obj := range items {
			if obj == nil {
				continue
			}
			gvk := obj.GroupVersionKind()
			name := strings.TrimSpace(obj.GetName())
			if gvk.Kind == "" || name == "" {
				continue
			}
			if ann := obj.GetAnnotations(); ann != nil && strings.TrimSpace(ann["helm.sh/hook"]) != "" {
				continue
			}
			// renderDryRunManifestWithHooks 设置 IncludeCRDs=true 会混入 crds/ 目录定义，
			// 但真实安装由 Helm crds 阶段或 SSA 独立处理，不校验 Meta Helm 归属注解，须排除以防误报。
			if strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") && gvk.Kind == "CustomResourceDefinition" && chartCRDNames[name] {
				continue
			}
			mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
			if err != nil {
				continue
			}
			namespaced := mapping.Scope.Name() == meta.RESTScopeNameNamespace
			objNS := ""
			ref := gvk.Kind + "/" + name
			if namespaced {
				objNS = firstNonEmpty(strings.TrimSpace(obj.GetNamespace()), targetNS, "default")
				ref = fmt.Sprintf("%s/%s/%s", gvk.Kind, objNS, name)
			}
			dedupKey := fmt.Sprintf("%s/%s/%s|%s|%s",
				mapping.Resource.Group, mapping.Resource.Version, mapping.Resource.Resource, objNS, name)
			if seenTarget[dedupKey] {
				continue
			}
			seenTarget[dedupKey] = true
			if namespaced && !nsSeen[objNS] {
				nsSeen[objNS] = true
				uniqueNS = append(uniqueNS, objNS)
			}
			targets = append(targets, ownershipTarget{
				gvr:        mapping.Resource,
				namespaced: namespaced,
				ns:         objNS,
				name:       name,
				ref:        ref,
			})
		}
	}
	sort.Strings(uniqueNS)
	return targets, uniqueNS
}

func expandUnstructuredItems(root *unstructured.Unstructured) []*unstructured.Unstructured {
	if root == nil {
		return nil
	}
	if !root.IsList() {
		return []*unstructured.Unstructured{root}
	}
	list, err := root.ToList()
	if err != nil {
		return nil
	}
	out := make([]*unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, &list.Items[i])
	}
	return out
}

func probeExistingNamespaces(ctx context.Context, kubeClient kubernetes.Interface, namespaces []string) map[string]bool {
	exists := make(map[string]bool, len(namespaces))
	nsCtx, cancel := context.WithTimeout(ctx, ownershipCheckNSFastTimeout)
	defer cancel()
	for _, ns := range namespaces {
		_, err := kubeClient.CoreV1().Namespaces().Get(nsCtx, ns, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			exists[ns] = false
			continue
		}
		exists[ns] = true
	}
	return exists
}

func queryOwnershipConflicts(
	ctx context.Context,
	dyn dynamic.Interface,
	targets []ownershipTarget,
	normMode, targetNS, releaseName string,
) []ownershipConflictFinding {
	totalCtx, totalCancel := context.WithTimeout(ctx, ownershipCheckTotalTimeout)
	defer totalCancel()

	workers := ownershipCheckMaxConcurrency
	if len(targets) < workers {
		workers = len(targets)
	}
	jobs := make(chan ownershipTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var (
		mu       sync.Mutex
		findings []ownershipConflictFinding
		wg       sync.WaitGroup
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if totalCtx.Err() != nil {
					return
				}
				callCtx, callCancel := context.WithTimeout(totalCtx, ownershipCheckPerCallTimeout)
				var resClient dynamic.ResourceInterface = dyn.Resource(t.gvr)
				if t.namespaced {
					resClient = dyn.Resource(t.gvr).Namespace(t.ns)
				}
				live, err := resClient.Get(callCtx, t.name, metav1.GetOptions{})
				callCancel()
				if err != nil || live == nil {
					continue
				}

				labels := live.GetLabels()
				ann := live.GetAnnotations()
				managedBy := strings.TrimSpace(labels["app.kubernetes.io/managed-by"])
				ownerRel := strings.TrimSpace(ann["meta.helm.sh/release-name"])
				ownerNS := strings.TrimSpace(ann["meta.helm.sh/release-namespace"])

				if ownerRel == releaseName && ownerNS == targetNS {
					if managedBy == "Helm" || normMode == "upgrade_chart" {
						continue
					}
				}
				if ownerRel == "" && ownerNS == "" && normMode != "install" {
					continue
				}
				mu.Lock()
				findings = append(findings, ownershipConflictFinding{
					ref:      t.ref,
					ownerRel: ownerRel,
					ownerNS:  ownerNS,
				})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return findings
}

func buildOwnershipConflictOutputs(
	targetNS, releaseName string,
	findings []ownershipConflictFinding,
) (*MarketPreflightCheck, []MarketStackConflictMatch) {
	allRefs := make([]string, 0, len(findings))
	ownedByNS := make(map[string]map[string][]string)
	ownerSummarySet := make(map[string]bool)
	hasUnowned := false

	for _, f := range findings {
		allRefs = append(allRefs, f.ref)
		if (f.ownerRel == "" && f.ownerNS == "") || (f.ownerRel == releaseName && f.ownerNS == targetNS) {
			hasUnowned = true
			continue
		}
		if f.ownerRel != "" {
			ownerKey := f.ownerRel
			if f.ownerNS != "" {
				ownerKey = f.ownerNS + "/" + f.ownerRel
			}
			ownerSummarySet[ownerKey] = true
			if ownedByNS[f.ownerNS] == nil {
				ownedByNS[f.ownerNS] = make(map[string][]string)
			}
			ownedByNS[f.ownerNS][f.ownerRel] = append(ownedByNS[f.ownerNS][f.ownerRel], f.ref)
		} else {
			ownerSummarySet[f.ownerNS+"/(未知 Release)"] = true
		}
	}

	var owners []string
	for k := range ownerSummarySet {
		owners = append(owners, k)
	}
	sort.Strings(owners)

	var msg string
	switch {
	case len(owners) > 0 && hasUnowned:
		msg = fmt.Sprintf(
			"检测到资源归属冲突：目标 Release %s/%s 的模板资源已被集群既有 Helm Release (%s) 占用或已存在无 Helm 归属资源（涉及 %s）",
			targetNS, releaseName, strings.Join(owners, ", "), summarizeResourceList(allRefs, 5),
		)
	case len(owners) > 0:
		msg = fmt.Sprintf(
			"检测到 Helm 资源归属冲突：目标 Release %s/%s 的模板资源已被既有 Release (%s) 持有（涉及 %s）",
			targetNS, releaseName, strings.Join(owners, ", "), summarizeResourceList(allRefs, 5),
		)
	default:
		msg = fmt.Sprintf(
			"检测到同名资源冲突：集群中已存在无 Helm 归属注解的既有资源 (%s)，无法直接以 install 模式接管",
			summarizeResourceList(allRefs, 5),
		)
	}

	nsList := make([]string, 0, len(ownedByNS))
	for ns := range ownedByNS {
		nsList = append(nsList, ns)
	}
	sort.Strings(nsList)

	matches := make([]MarketStackConflictMatch, 0, len(nsList))
	for _, ownerNS := range nsList {
		relMap := ownedByNS[ownerNS]
		rels := make([]string, 0, len(relMap))
		var nsRefs []string
		for rel, refs := range relMap {
			rels = append(rels, rel)
			nsRefs = append(nsRefs, refs...)
		}
		sort.Strings(rels)
		matches = append(matches, MarketStackConflictMatch{
			Type:               "helm_ownership",
			Namespace:          ownerNS,
			ReleaseNames:       nonNilStrings(rels),
			Action:             "block",
			AllowGuidedCleanup: false,
			Message: fmt.Sprintf(
				"既有 Helm Release (%s/%s) 持有与 %s/%s 冲突的集群资源 (%s)",
				firstNonEmpty(ownerNS, "cluster"), strings.Join(rels, ", "), targetNS, releaseName, summarizeResourceList(nsRefs, 5),
			),
			ExistingReleases: nonNilStrings(rels),
		})
	}

	return &MarketPreflightCheck{
		Name:    "helm_ownership_conflict",
		Status:  "fail",
		Message: msg,
	}, matches
}

func mergeStackConflictMatches(declared, discovered []MarketStackConflictMatch) []MarketStackConflictMatch {
	out := make([]MarketStackConflictMatch, 0, len(declared)+len(discovered))
	seenByNS := make(map[string]map[string]bool)
	markSeen := func(ns, rel string) {
		if seenByNS[ns] == nil {
			seenByNS[ns] = make(map[string]bool)
		}
		seenByNS[ns][rel] = true
	}

	for _, c := range declared {
		item := c
		item.ReleaseNames = nonNilStrings(c.ReleaseNames)
		item.ExistingReleases = nonNilStrings(c.ExistingReleases)
		out = append(out, item)
		ns := strings.TrimSpace(item.Namespace)
		for _, r := range item.ExistingReleases {
			if tr := strings.TrimSpace(r); tr != "" {
				markSeen(ns, tr)
			}
		}
		if len(item.ExistingReleases) == 0 {
			for _, r := range item.ReleaseNames {
				if tr := strings.TrimSpace(r); tr != "" {
					markSeen(ns, tr)
				}
			}
		}
	}

	for _, d := range discovered {
		ns := strings.TrimSpace(d.Namespace)
		candidates := d.ExistingReleases
		if len(candidates) == 0 {
			candidates = d.ReleaseNames
		}
		var remaining []string
		for _, r := range candidates {
			tr := strings.TrimSpace(r)
			if tr == "" {
				continue
			}
			if seenByNS[ns] != nil && seenByNS[ns][tr] {
				continue
			}
			markSeen(ns, tr)
			remaining = append(remaining, tr)
		}
		if len(remaining) == 0 {
			continue
		}
		sort.Strings(remaining)
		item := d
		item.Namespace = ns
		item.AllowGuidedCleanup = false
		item.ReleaseNames = nonNilStrings(remaining)
		item.ExistingReleases = nonNilStrings(remaining)
		out = append(out, item)
	}
	return out
}

func summarizeResourceList(items []string, limit int) string {
	if len(items) == 0 {
		return ""
	}
	seen := make(map[string]bool, len(items))
	unique := make([]string, 0, len(items))
	for _, raw := range items {
		addUniqueString(&unique, seen, raw)
	}
	sort.Strings(unique)
	if len(unique) == 0 {
		return ""
	}
	if limit <= 0 || len(unique) <= limit {
		return strings.Join(unique, ", ")
	}
	return fmt.Sprintf("%s 等共 %d 项", strings.Join(unique[:limit], ", "), len(unique))
}
