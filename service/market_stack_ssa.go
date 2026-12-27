package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func applyStackManifestSSA(
	ctx context.Context,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	kubeClient kubernetes.Interface,
	principal *store.Principal,
	normCluster, defaultNS, instanceID, stepID, manifestYAML string,
	createNS bool,
) ([]MarketStackAppliedObject, error) {
	if err := validateStackNonHelmStepRBAC(ctx, normCluster, principal, defaultNS, manifestYAML, createNS); err != nil {
		return nil, err
	}
	if createNS && kubeClient != nil {
		_ = ensureNamespaceExistsForStack(ctx, kubeClient, defaultNS)
	}
	if strings.TrimSpace(manifestYAML) == "" {
		return []MarketStackAppliedObject{}, nil
	}
	if dyn == nil || mapper == nil {
		return nil, fmt.Errorf("缺少集群 %s dynamic client 或 RESTMapper，无法应用声明式清单", normCluster)
	}
	docs, err := parseApplyDocsStrict(manifestYAML)
	if err != nil {
		return nil, fmt.Errorf("%w: 解析渲染清单失败: %v", ErrBadRequest, err)
	}
	applied := make([]MarketStackAppliedObject, 0, len(docs))
	force := true
	for _, obj := range docs {
		if obj == nil {
			continue
		}
		gvk := obj.GroupVersionKind()
		if gvk.Kind == "" || gvk.Version == "" || strings.TrimSpace(obj.GetName()) == "" {
			return applied, fmt.Errorf("%w: 清单对象缺少 apiVersion/kind/metadata.name", ErrBadRequest)
		}
		if isSelfProtectedKubeaObject(obj) {
			return applied, fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的平台资源", ErrMarketForbidden)
		}
		mapping, merr := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if merr != nil {
			return applied, fmt.Errorf("映射资源 %s RESTMapping 失败: %w", gvk.String(), merr)
		}

		labels := obj.GetLabels()
		if labels == nil {
			labels = make(map[string]string, 2)
		}
		labels[stackLabelInstance] = instanceID
		labels[stackLabelStep] = stepID
		obj.SetLabels(labels)

		var ri dynamic.ResourceInterface = dyn.Resource(mapping.Resource)
		objNS := ""
		if mapping.Scope.Name() != meta.RESTScopeNameRoot {
			objNS = firstNonEmpty(strings.TrimSpace(obj.GetNamespace()), defaultNS)
			obj.SetNamespace(objNS)
			ri = dyn.Resource(mapping.Resource).Namespace(objNS)
		}

		existing, getErr := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
		if getErr == nil && isSelfProtectedKubeaObject(existing) {
			return applied, fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的平台资源", ErrMarketForbidden)
		}

		payload, perr := obj.MarshalJSON()
		if perr != nil {
			return applied, perr
		}
		var resultObj *unstructured.Unstructured
		patchedObj, patchErr := ri.Patch(ctx, obj.GetName(), types.ApplyPatchType, payload, metav1.PatchOptions{
			FieldManager: stackFieldManager,
			Force:        &force,
		})
		if patchErr == nil {
			resultObj = patchedObj
		} else {
			// dynamicfake 等未实现 SSA Patch 时安全回退到 Create/Update（已通过全部 RBAC 与自保护校验）
			switch {
			case apierrors.IsNotFound(getErr):
				createdObj, cerr := ri.Create(ctx, obj, metav1.CreateOptions{})
				if cerr != nil {
					return applied, fmt.Errorf("应用 %s/%s 失败 (SSA: %v): %w", gvk.Kind, obj.GetName(), patchErr, cerr)
				}
				resultObj = createdObj
			case getErr == nil:
				obj.SetResourceVersion(existing.GetResourceVersion())
				updatedObj, uerr := ri.Update(ctx, obj, metav1.UpdateOptions{})
				if uerr != nil {
					return applied, fmt.Errorf("更新 %s/%s 失败 (SSA: %v): %w", gvk.Kind, obj.GetName(), patchErr, uerr)
				}
				resultObj = updatedObj
			default:
				return applied, fmt.Errorf("SSA 应用 %s/%s 失败: %w", gvk.Kind, obj.GetName(), patchErr)
			}
		}

		uid := ""
		if resultObj != nil {
			uid = strings.TrimSpace(string(resultObj.GetUID()))
		}
		if uid == "" && existing != nil {
			uid = strings.TrimSpace(string(existing.GetUID()))
		}
		applied = append(applied, MarketStackAppliedObject{
			APIVersion: gvk.GroupVersion().String(),
			Kind:       gvk.Kind,
			Namespace:  objNS,
			Name:       obj.GetName(),
			UID:        uid,
		})
	}
	return applied, nil
}

func mergeStackAppliedObjects(existing, incoming []MarketStackAppliedObject) []MarketStackAppliedObject {
	out := make([]MarketStackAppliedObject, 0, len(existing)+len(incoming))
	idxByKey := make(map[string]int, len(existing)+len(incoming))
	addOrUpdate := func(obj MarketStackAppliedObject) {
		key := fmt.Sprintf("%s|%s|%s|%s",
			strings.TrimSpace(obj.APIVersion),
			strings.TrimSpace(obj.Kind),
			strings.TrimSpace(obj.Namespace),
			strings.TrimSpace(obj.Name),
		)
		if idx, ok := idxByKey[key]; ok {
			if uid := strings.TrimSpace(obj.UID); uid != "" {
				out[idx].UID = uid
			}
			return
		}
		idxByKey[key] = len(out)
		out = append(out, obj)
	}
	for _, o := range existing {
		addOrUpdate(o)
	}
	for _, o := range incoming {
		addOrUpdate(o)
	}
	return out
}

func ensureNamespaceExistsForStack(ctx context.Context, client kubernetes.Interface, ns string) error {
	if isNilK8sClient(client) || strings.TrimSpace(ns) == "" {
		return nil
	}
	if _, err := client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	_, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
	}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func deleteStackAppliedObjectsReverse(
	ctx context.Context,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	defaultNS string,
	instanceID string,
	objs []MarketStackAppliedObject,
) error {
	if len(objs) == 0 {
		return nil
	}
	if dyn == nil || mapper == nil {
		return errors.New("缺少 dynamic client 或 RESTMapper，无法清理 Stack 清单对象")
	}
	for i := len(objs) - 1; i >= 0; i-- {
		o := objs[i]
		if strings.TrimSpace(o.Kind) == "" || strings.TrimSpace(o.Name) == "" {
			continue
		}
		gv, err := schema.ParseGroupVersion(o.APIVersion)
		if err != nil {
			continue
		}
		mapping, err := mapper.RESTMapping(schema.GroupKind{Group: gv.Group, Kind: o.Kind}, gv.Version)
		if err != nil {
			continue
		}
		var ri dynamic.ResourceInterface = dyn.Resource(mapping.Resource)
		if mapping.Scope.Name() != meta.RESTScopeNameRoot {
			ns := firstNonEmpty(strings.TrimSpace(o.Namespace), defaultNS)
			ri = dyn.Resource(mapping.Resource).Namespace(ns)
		}
		live, gerr := ri.Get(ctx, o.Name, metav1.GetOptions{})
		if gerr != nil {
			if apierrors.IsNotFound(gerr) {
				continue
			}
			return fmt.Errorf("查询待清理资源 %s/%s 失败: %w", o.Kind, o.Name, gerr)
		}
		liveLabels := live.GetLabels()
		if liveLabels[stackLabelInstance] != instanceID {
			logger.Warn("[MarketStack] 跳过删除 %s/%s: 实例归属标签不匹配 (want=%q, got=%q)",
				o.Kind, o.Name, instanceID, liveLabels[stackLabelInstance])
			continue
		}
		liveUID := strings.TrimSpace(string(live.GetUID()))
		wantUID := strings.TrimSpace(o.UID)
		if wantUID != "" && liveUID != wantUID {
			logger.Warn("[MarketStack] 跳过删除 %s/%s: 资源 UID 不匹配 (want=%s, got=%s)，可能已被外部替换",
				o.Kind, o.Name, wantUID, liveUID)
			continue
		}
		delOpts := metav1.DeleteOptions{}
		if uidStr := firstNonEmpty(wantUID, liveUID); uidStr != "" {
			uid := types.UID(uidStr)
			delOpts.Preconditions = &metav1.Preconditions{UID: &uid}
		}
		if derr := ri.Delete(ctx, o.Name, delOpts); derr != nil && !apierrors.IsNotFound(derr) {
			return fmt.Errorf("删除资源 %s/%s 失败: %w", o.Kind, o.Name, derr)
		}
	}
	return nil
}
