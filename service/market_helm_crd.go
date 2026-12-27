package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

const marketCRDSSAPatchTimeout = 15 * time.Second

var (
	marketCRDEstablishWaitTimeout  = 30 * time.Second
	marketCRDEstablishPollInterval = 250 * time.Millisecond
)

var crdResourceGVR = schema.GroupVersionResource{
	Group:    "apiextensions.k8s.io",
	Version:  "v1",
	Resource: "customresourcedefinitions",
}

// applyChartCRDsSSA 通过 Server-Side Apply 应用根 Chart 与子 Chart 的全部 CRD 定义并等待 Established=True。
func applyChartCRDsSSA(ctx context.Context, cluster string, ch *chart.Chart, logFn func(string)) error {
	if ch == nil || len(ch.CRDObjects()) == 0 {
		return nil
	}
	dyn, mapper, err := Helm.GetDynamicAndMapper(cluster)
	if err != nil {
		return err
	}
	return applyChartCRDsSSAWithClient(ctx, dyn, mapper, ch, logFn)
}

func applyChartCRDsSSAWithClient(
	ctx context.Context,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	ch *chart.Chart,
	logFn func(string),
) error {
	if ch == nil {
		return nil
	}
	crds := ch.CRDObjects()
	if len(crds) == 0 {
		return nil
	}
	if dyn == nil || mapper == nil {
		return errors.New("应用 Chart CRD 缺少 dynamic client 或 RESTMapper")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	force := true
	var pending []string
	pendingSeen := make(map[string]bool)

	for _, c := range crds {
		if c.File == nil || strings.TrimSpace(string(c.File.Data)) == "" {
			continue
		}
		docs, err := parseApplyDocsStrict(string(c.File.Data))
		if err != nil {
			return fmt.Errorf("解析 Chart crds/ 文件 %s 失败: %w", c.Name, err)
		}
		for _, obj := range docs {
			if obj == nil {
				continue
			}
			name := strings.TrimSpace(obj.GetName())
			if name == "" {
				return fmt.Errorf("Chart crds/ 文件 %s 包含缺少 metadata.name 的资源对象", c.Name)
			}
			gvk := obj.GroupVersionKind()
			if !strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") || gvk.Kind != "CustomResourceDefinition" {
				return fmt.Errorf("%w: Chart crds/ 目录仅允许 CustomResourceDefinition，禁止夹带 %s", ErrMarketForbidden, gvk.String())
			}
			if isSelfProtectedKubeaObject(obj) {
				return fmt.Errorf("%w: 禁止操作带 kubea 自保护标签的平台资源", ErrMarketForbidden)
			}

			// 剥离上游 CRD YAML 可能附带的 status 与空 creationTimestamp，防止 SSA 校验报错。
			delete(obj.Object, "status")
			if metaMap, ok := obj.Object["metadata"].(map[string]interface{}); ok {
				if ct, exists := metaMap["creationTimestamp"]; exists && ct == nil {
					delete(metaMap, "creationTimestamp")
				}
			}

			mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(obj.Object)
			if err != nil {
				return err
			}

			pCtx, cancel := context.WithTimeout(ctx, marketCRDSSAPatchTimeout)
			patched, err := dyn.Resource(mapping.Resource).Patch(
				pCtx,
				name,
				types.ApplyPatchType,
				payload,
				metav1.PatchOptions{FieldManager: "kubea-market", Force: &force},
			)
			cancel()
			if err != nil {
				return err
			}
			if logFn != nil {
				logFn("已通过 SSA 应用 CRD: " + name)
			}
			if !isCRDEstablished(patched) && !pendingSeen[name] {
				pendingSeen[name] = true
				pending = append(pending, name)
			}
		}
	}

	if len(pending) > 0 {
		return waitCRDsEstablished(ctx, dyn, pending, logFn)
	}
	return nil
}

func isCRDEstablished(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	ready, _, _ := checkUnstructuredCondition(obj, "", MarketStackWaitCondition{Condition: "Established=True"})
	return ready
}

func waitCRDsEstablished(ctx context.Context, dyn dynamic.Interface, names []string, logFn func(string)) error {
	if dyn == nil || len(names) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := marketCRDEstablishWaitTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	interval := marketCRDEstablishPollInterval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	pending := append([]string(nil), names...)
	var lastErr error
	for {
		var remaining []string
		for _, name := range pending {
			gCtx, gCancel := context.WithTimeout(waitCtx, 5*time.Second)
			obj, err := dyn.Resource(crdResourceGVR).Get(gCtx, name, metav1.GetOptions{})
			gCancel()
			if err != nil {
				if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
					return fmt.Errorf("读取 Chart CRD %s 状态失败: %w", name, err)
				}
				lastErr = err
			} else if isCRDEstablished(obj) {
				continue
			}
			remaining = append(remaining, name)
		}
		if len(remaining) == 0 {
			if logFn != nil {
				logFn(fmt.Sprintf("Chart CRD 已全部就绪 (Established=True，共 %d 项)", len(names)))
			}
			return nil
		}
		pending = remaining

		timer := time.NewTimer(interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if lastErr != nil {
				return fmt.Errorf("等待 Chart CRD (%s) Established=True 超时 (%s, lastErr=%v): %w",
					summarizeResourceList(remaining, 5), timeout, lastErr, waitCtx.Err())
			}
			return fmt.Errorf("等待 Chart CRD (%s) Established=True 超时 (%s): %w",
				summarizeResourceList(remaining, 5), timeout, waitCtx.Err())
		case <-timer.C:
		}
	}
}

func collectChartCRDObjectNames(ch *chart.Chart) map[string]bool {
	if ch == nil {
		return nil
	}
	crds := ch.CRDObjects()
	if len(crds) == 0 {
		return nil
	}
	names := make(map[string]bool, len(crds))
	for _, c := range crds {
		if c.File == nil || strings.TrimSpace(string(c.File.Data)) == "" {
			continue
		}
		raw := string(c.File.Data)
		docs, ok := splitCleanYAMLDocs(raw)
		if !ok {
			docs = splitYAMLDocuments(raw)
		}
		for _, doc := range docs {
			jb, err := yaml.YAMLToJSON([]byte(doc))
			var obj unstructured.Unstructured
			if err != nil || string(bytes.TrimSpace(jb)) == "null" || obj.UnmarshalJSON(jb) != nil {
				continue
			}
			gvk := obj.GroupVersionKind()
			if !strings.EqualFold(strings.TrimSpace(gvk.Group), "apiextensions.k8s.io") || gvk.Kind != "CustomResourceDefinition" {
				continue
			}
			if name := strings.TrimSpace(obj.GetName()); name != "" {
				names[name] = true
			}
		}
	}
	return names
}

func buildStaleCRDPreflightCheck(diffs []MarketCrdDiff, upgradeCRDs bool) *MarketPreflightCheck {
	if upgradeCRDs || len(diffs) == 0 {
		return nil
	}
	var updateNames []string
	for _, d := range diffs {
		if d.Action == "update" && strings.TrimSpace(d.Name) != "" {
			updateNames = append(updateNames, strings.TrimSpace(d.Name))
		}
	}
	if len(updateNames) == 0 {
		return nil
	}
	return &MarketPreflightCheck{
		Name:   "crd_upgrade_needed",
		Status: "warn",
		Message: fmt.Sprintf(
			"检测到集群中 %d 个既有 CRD 与当前 Chart 存在定义差异 (%s)，且未启用 upgrade_crds；部署时 Helm 将跳过已有 CRD 更新，建议开启「同步应用 Chart CRD」",
			len(updateNames), summarizeResourceList(updateNames, 5),
		),
	}
}
