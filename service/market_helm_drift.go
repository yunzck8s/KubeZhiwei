package service

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

// RedactManifestSecrets 对多文档 Kubernetes YAML 中的 Secret 凭据与敏感注解进行脱敏，
// 保留 Secret 键名与结构以便预览 Diff，绝不在预览或漂移响应中返回明文 Secret data/stringData。
// 若 YAML 解析失败则按文档回退并 Fail-Closed 输出脱敏占位，绝不回传未脱敏原文。
func RedactManifestSecrets(manifest string) string {
	if strings.TrimSpace(manifest) == "" {
		return ""
	}
	docs, ok := splitCleanYAMLDocs(manifest)
	if !ok {
		docs = splitYAMLDocuments(manifest)
		if len(docs) == 0 {
			return "[redacted: malformed YAML manifest]"
		}
	}
	if len(docs) == 0 {
		return ""
	}
	var out []string
	for _, doc := range docs {
		jb, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			out = append(out, "[redacted: malformed YAML document]")
			continue
		}
		if string(bytes.TrimSpace(jb)) == "null" {
			continue
		}
		var obj unstructured.Unstructured
		if err := obj.UnmarshalJSON(jb); err != nil {
			out = append(out, "[redacted: malformed YAML document]")
			continue
		}
		sanitizeUnstructuredForDiff(&obj)
		b, err := yaml.Marshal(obj.Object)
		if err != nil {
			out = append(out, "[redacted: malformed YAML document]")
			continue
		}
		out = append(out, strings.TrimSpace(string(b)))
	}
	if len(out) == 0 && !ok {
		return "[redacted: malformed YAML manifest]"
	}
	return strings.Join(out, "\n---\n")
}

// NormalizeManifest 清洗多文档 YAML（跳过空文档/注释文档、剥离集群运行态与 Helm 管理注解、脱敏 Secret）并输出规范序列。
func NormalizeManifest(manifest string) string {
	docs, ok := splitCleanYAMLDocs(manifest)
	if !ok || len(docs) == 0 {
		return ""
	}
	var out []string
	for _, doc := range docs {
		jb, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil || string(bytes.TrimSpace(jb)) == "null" {
			continue
		}
		var obj unstructured.Unstructured
		if err := obj.UnmarshalJSON(jb); err != nil {
			continue
		}
		normalizeUnstructuredForCompare(&obj)
		b, err := yaml.Marshal(obj.Object)
		if err != nil {
			continue
		}
		out = append(out, strings.TrimSpace(string(b)))
	}
	return strings.Join(out, "\n---\n")
}

func splitCleanYAMLDocs(manifest string) ([]string, bool) {
	if strings.TrimSpace(manifest) == "" {
		return nil, true
	}
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(manifest)))
	var docs []string
	for {
		raw, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed != "" {
			docs = append(docs, trimmed)
		}
	}
	return docs, true
}

func sanitizeUnstructuredForDiff(obj *unstructured.Unstructured) {
	if obj == nil || obj.Object == nil {
		return
	}
	if metaMap, ok := obj.Object["metadata"].(map[string]interface{}); ok {
		delete(metaMap, "managedFields")
		if ann, ok := metaMap["annotations"].(map[string]interface{}); ok {
			delete(ann, lastAppliedAnnotationKey)
			for k, v := range ann {
				if isSensitiveAnnotationKey(k) && isNonEmptyScalar(v) {
					ann[k] = RedactedSecretPlaceholder
				}
			}
			if len(ann) == 0 {
				delete(metaMap, "annotations")
			}
		}
	}
	if obj.GetKind() == "Secret" {
		for _, field := range []string{"data", "stringData"} {
			if m, ok := obj.Object[field].(map[string]interface{}); ok {
				for k, v := range m {
					if isNonEmptyScalar(v) {
						m[k] = RedactedSecretPlaceholder
					}
				}
			}
		}
	}
}

func normalizeUnstructuredForCompare(obj *unstructured.Unstructured) {
	if obj == nil || obj.Object == nil {
		return
	}
	sanitizeUnstructuredForDiff(obj)
	delete(obj.Object, "status")
	if metaMap, ok := obj.Object["metadata"].(map[string]interface{}); ok {
		for _, k := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "selfLink"} {
			delete(metaMap, k)
		}
		if labels, ok := metaMap["labels"].(map[string]interface{}); ok {
			delete(labels, "app.kubernetes.io/managed-by")
			delete(labels, "helm.sh/chart")
			if len(labels) == 0 {
				delete(metaMap, "labels")
			}
		}
		if ann, ok := metaMap["annotations"].(map[string]interface{}); ok {
			delete(ann, "meta.helm.sh/release-name")
			delete(ann, "meta.helm.sh/release-namespace")
			delete(ann, "deployment.kubernetes.io/revision")
			if len(ann) == 0 {
				delete(metaMap, "annotations")
			}
		}
	}
}

func detectManifestLiveDrift(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, defaultNS, prevManifest string) []string {
	warnings := []string{}
	if dyn == nil || mapper == nil {
		return warnings
	}
	docs, ok := splitCleanYAMLDocs(prevManifest)
	if !ok {
		return warnings
	}
	dCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, doc := range docs {
		jb, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil || string(bytes.TrimSpace(jb)) == "null" {
			continue
		}
		var want unstructured.Unstructured
		if want.UnmarshalJSON(jb) != nil || want.GetKind() == "" || want.GetName() == "" {
			continue
		}
		mapping, err := mapper.RESTMapping(want.GroupVersionKind().GroupKind(), want.GroupVersionKind().Version)
		if err != nil {
			continue
		}
		res := dyn.Resource(mapping.Resource)
		var live *unstructured.Unstructured
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			live, err = res.Namespace(firstNonEmpty(want.GetNamespace(), defaultNS)).Get(dCtx, want.GetName(), metav1.GetOptions{})
		} else {
			live, err = res.Get(dCtx, want.GetName(), metav1.GetOptions{})
		}
		if apierrors.IsNotFound(err) {
			warnings = append(warnings, fmt.Sprintf("线上对象 %s/%s 已不存在（发生漂移）", want.GetKind(), want.GetName()))
			continue
		}
		if err == nil && live != nil {
			warnings = append(warnings, detectLiveResourceDrift(&want, live)...)
		}
	}
	return warnings
}

func detectLiveResourceDrift(want, live *unstructured.Unstructured) []string {
	var warnings []string
	kind, name := want.GetKind(), want.GetName()
	if kind == "Deployment" || kind == "StatefulSet" {
		wr, wFound, _ := unstructured.NestedInt64(want.Object, "spec", "replicas")
		lr, lFound, _ := unstructured.NestedInt64(live.Object, "spec", "replicas")
		if !wFound {
			wr = 1
		}
		if lFound && wr != lr {
			warnings = append(warnings, fmt.Sprintf("%s/%s 副本数已从 %d 漂移为 %d", kind, name, wr, lr))
		}
	}
	if kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" {
		warnings = append(warnings, detectContainerImagesDrift(kind, name, want.Object, live.Object)...)
	}
	if kind == "ConfigMap" {
		wData, _, _ := unstructured.NestedStringMap(want.Object, "data")
		lData, _, _ := unstructured.NestedStringMap(live.Object, "data")
		warnings = append(warnings, detectKeyMapDrift("ConfigMap", name, wData, lData, true)...)
	}
	if kind == "Secret" {
		wData, _, _ := unstructured.NestedStringMap(want.Object, "data")
		lData, _, _ := unstructured.NestedStringMap(live.Object, "data")
		// 严禁在告警或 Diff 中泄露 Secret 明文值，仅比对键名增删与值变更标记
		warnings = append(warnings, detectKeyMapDrift("Secret", name, wData, lData, false)...)
	}
	if kind == "Service" {
		wt, _, _ := unstructured.NestedString(want.Object, "spec", "type")
		lt, _, _ := unstructured.NestedString(live.Object, "spec", "type")
		if wt == "" {
			wt = "ClusterIP"
		}
		if lt == "" {
			lt = "ClusterIP"
		}
		if wt != lt {
			warnings = append(warnings, fmt.Sprintf("Service/%s 类型已从 %s 漂移为 %s", name, wt, lt))
		}
	}
	return warnings
}

func detectKeyMapDrift(kind, name string, wantMap, liveMap map[string]string, mentionContent bool) []string {
	keys := make([]string, 0, len(wantMap)+len(liveMap))
	seen := make(map[string]bool, len(wantMap)+len(liveMap))
	for k := range wantMap {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range liveMap {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var warnings []string
	for _, k := range keys {
		wv, wok := wantMap[k]
		lv, lok := liveMap[k]
		switch {
		case !wok && lok:
			warnings = append(warnings, fmt.Sprintf("%s/%s 线上新增未纳管键 %s（发生漂移）", kind, name, k))
		case wok && !lok:
			warnings = append(warnings, fmt.Sprintf("%s/%s 线上缺失键 %s（发生漂移）", kind, name, k))
		case wv != lv:
			if mentionContent {
				warnings = append(warnings, fmt.Sprintf("%s/%s 键 %s 线上内容已手动修改（发生漂移）", kind, name, k))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s/%s 键 %s 线上摘要已变更（发生漂移）", kind, name, k))
			}
		}
	}
	return warnings
}

func detectContainerImagesDrift(kind, name string, wantObj, liveObj map[string]interface{}) []string {
	wMap := extractContainerImageMap(wantObj)
	lMap := extractContainerImageMap(liveObj)
	if len(wMap) == 0 || len(lMap) == 0 {
		return nil
	}
	names := make([]string, 0, len(wMap))
	for cn := range wMap {
		names = append(names, cn)
	}
	sort.Strings(names)
	var warnings []string
	for _, cn := range names {
		wImg := wMap[cn]
		lImg := lMap[cn]
		if wImg != "" && lImg != "" && wImg != lImg {
			if len(wMap) == 1 {
				warnings = append(warnings, fmt.Sprintf("%s/%s 镜像已从 %s 手动漂移为 %s", kind, name, wImg, lImg))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s/%s 容器 %s 镜像已从 %s 手动漂移为 %s", kind, name, cn, wImg, lImg))
			}
		}
	}
	return warnings
}

func extractContainerImageMap(obj map[string]interface{}) map[string]string {
	out := make(map[string]string)
	for _, path := range [][]string{
		{"spec", "template", "spec", "containers"},
		{"spec", "template", "spec", "initContainers"},
	} {
		list, found, _ := unstructured.NestedSlice(obj, path...)
		if !found {
			continue
		}
		for idx, item := range list {
			c, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			img, _ := c["image"].(string)
			cname, _ := c["name"].(string)
			if cname == "" {
				cname = fmt.Sprintf("container-%d", idx)
			}
			if img != "" {
				out[cname] = img
			}
		}
	}
	return out
}
