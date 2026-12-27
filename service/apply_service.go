package service

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	memory "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"k8s.io/utils/pointer"
	syaml "sigs.k8s.io/yaml"
)

// Apply 通用 YAML 应用服务（任意 K8s 资源，多文档，SSA + create/update 回退）
var Apply applyService

type applyService struct{}

// ApplyResult 单个文档的应用结果
type ApplyResult struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Action    string `json:"action"` // created / updated / failed
	Error     string `json:"error,omitempty"`
}

// fieldManager 标识本系统通过 server-side apply 管理的字段
const applyFieldManager = "kubea"

// forbiddenApplyExactGroups 禁止经通用 YAML 接口写入的控制面、CRD 定义、RBAC 提权及准入 Webhook 组
var forbiddenApplyExactGroups = map[string]bool{
	"apiextensions.k8s.io":         true,
	"rbac.authorization.k8s.io":    true,
	"admissionregistration.k8s.io": true,
	"apiregistration.k8s.io":       true,
	"certificates.k8s.io":          true,
	"authentication.k8s.io":        true,
	"authorization.k8s.io":         true,
	"coordination.k8s.io":          true,
	"flowcontrol.apiserver.k8s.io": true,
	"node.k8s.io":                  true,
	"scheduling.k8s.io":            true,
}

func isForbiddenApplyGVK(gvk schema.GroupVersionKind) bool {
	grp := strings.ToLower(strings.TrimSpace(gvk.Group))
	if forbiddenApplyExactGroups[grp] {
		return true
	}
	return grp == "" && strings.EqualFold(strings.TrimSpace(gvk.Kind), "Node")
}

// ApplyYaml 对指定集群应用多文档 YAML（--- 分隔）。cluster/clientIP 仅用于 Secret 审计日志。
func (s *applyService) newApplyClients(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
	conf, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return nil, nil, err
	}
	dyn, err := dynamic.NewForConfig(conf)
	if err != nil {
		return nil, nil, fmt.Errorf("创建dynamic client失败: %v", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(conf)
	if err != nil {
		return nil, nil, fmt.Errorf("创建discovery client失败: %v", err)
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc))
	return dyn, mapper, nil
}

// ApplyYaml 将多文档 YAML 应用到目标集群；无 RBAC 上下文时直接委托 ApplyDocs
func (s *applyService) ApplyYaml(cluster, yamlText, defaultNS, clientIP string) ([]ApplyResult, error) {
	dyn, mapper, err := s.newApplyClients(cluster)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.ApplyDocs(ctx, dyn, mapper, cluster, clientIP, yamlText, defaultNS), nil
}

// ApplyDocs 逐文档解析并应用。单文档失败不中断后续文档；空文档跳过。
// 拆出 dynamic client 与 RESTMapper 入参，便于用 fake client 测试。
func (s *applyService) ApplyDocs(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, cluster, clientIP, yamlText, defaultNS string) []ApplyResult {
	results := make([]ApplyResult, 0)
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(yamlText)))
	for {
		doc, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			// 读取层面失败（如文档超过缓冲上限），无法保证后续切分正确，记录后终止
			results = append(results, ApplyResult{Action: "failed", Error: fmt.Sprintf("读取YAML文档失败: %v", err)})
			break
		}
		trimmed := bytes.TrimSpace(doc)
		if len(trimmed) == 0 {
			continue // 空文档跳过
		}
		res, skip := s.applyOne(ctx, dyn, mapper, defaultNS, trimmed)
		if skip {
			continue // 仅注释/空内容的文档跳过
		}
		results = append(results, res)
		// Secret 审计：记录谁在哪个集群应用了哪个 Secret
		if res.Kind == "Secret" {
			logger.Info(fmt.Sprintf("应用Secret审计: ip=%s 时间=%s 集群=%s ns=%s name=%s action=%s",
				clientIP, time.Now().Format("2006-01-02 15:04:05"), cluster, res.Namespace, res.Name, res.Action))
		}
	}
	return results
}

// applyOne 应用单个 YAML 文档：解析 GVK → RESTMapper 映射 GVR → SSA，失败回退 Get/Create/Update。
// skip=true 表示该文档无实际内容（仅注释/空），不产生结果项。
func (s *applyService) applyOne(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, defaultNS string, doc []byte) (ApplyResult, bool) {
	res := ApplyResult{}
	fail := func(format string, args ...interface{}) (ApplyResult, bool) {
		res.Action = "failed"
		res.Error = fmt.Sprintf(format, args...)
		return res, false
	}

	jsonBytes, err := syaml.YAMLToJSON(doc)
	if err != nil {
		return fail("解析YAML失败: %v", err)
	}
	if string(jsonBytes) == "null" {
		return res, true
	}
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON(jsonBytes); err != nil {
		return fail("解析YAML失败: %v", err)
	}
	gvk := obj.GroupVersionKind()
	res.Kind = gvk.Kind
	res.Name = obj.GetName()
	res.Namespace = obj.GetNamespace()
	if gvk.Kind == "" || gvk.Version == "" {
		return fail("无法解析资源的 apiVersion/kind")
	}
	if obj.GetName() == "" {
		return fail("metadata.name 不能为空")
	}
	if isForbiddenApplyGVK(gvk) {
		return fail("安全策略拦截: 禁止通过通用 YAML 接口操作 %s 资源", gvk.String())
	}
	if isSelfProtectedKubeaObject(obj) {
		return fail("安全策略拦截: 不允许操作带 kubea 自保护标签的平台对象")
	}

	mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return fail("无法映射资源类型 %s: %v", gvk.String(), err)
	}
	namespaced := mapping.Scope.Name() != meta.RESTScopeNameRoot
	if namespaced {
		// 文档未指定 namespace 时按请求默认；集群级资源不强行设置
		if obj.GetNamespace() == "" {
			obj.SetNamespace(defaultNS)
		}
		res.Namespace = obj.GetNamespace()
	}

	// namespace 可能已调整，重新序列化作为 apply 内容
	patchBytes, err := obj.MarshalJSON()
	if err != nil {
		return fail("序列化资源失败: %v", err)
	}
	var ri dynamic.ResourceInterface
	if namespaced {
		ri = dyn.Resource(mapping.Resource).Namespace(obj.GetNamespace())
	} else {
		ri = dyn.Resource(mapping.Resource)
	}

	// 先查存在性：决定 action 是 created 还是 updated，同时供回退路径复用
	existing, getErr := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
	if getErr == nil && isSelfProtectedKubeaObject(existing) {
		return fail("安全策略拦截: 不允许修改带 kubea 自保护标签的平台对象")
	}

	// 首选 server-side apply
	_, patchErr := ri.Patch(ctx, obj.GetName(), types.ApplyPatchType, patchBytes,
		metav1.PatchOptions{FieldManager: applyFieldManager, Force: pointer.Bool(true)})
	if patchErr == nil {
		if apierrors.IsNotFound(getErr) {
			res.Action = "created"
		} else {
			res.Action = "updated"
		}
		return res, false
	}

	// SSA 失败（如 apiserver 不支持或字段冲突无法强制），回退 create/update
	switch {
	case apierrors.IsNotFound(getErr):
		if _, err := ri.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fail("创建失败(SSA亦失败: %v): %v", patchErr, err)
		}
		res.Action = "created"
		return res, false
	case getErr == nil:
		obj.SetResourceVersion(existing.GetResourceVersion())
		if _, err := ri.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
			return fail("更新失败(SSA亦失败: %v): %v", patchErr, err)
		}
		res.Action = "updated"
		return res, false
	default:
		return fail("应用失败: SSA: %v; 查询现有资源: %v", patchErr, getErr)
	}
}
