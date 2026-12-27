package service

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// testRESTMapper 静态 RESTMapper，注册测试用到的常用 kind
func testRESTMapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	return m
}

// newApplyScheme 注册 core/apps 类型（含 List），供 fake dynamic client 使用
func newApplyScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("注册 corev1 失败: %v", err)
	}
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatalf("注册 appsv1 失败: %v", err)
	}
	return scheme
}

func configMapGVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "", Version: "v1", Resource: "configmaps"}
}

func deploymentGVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
}

// TestApplyDocs_Create 单文档 create：fake 不支持 SSA 自动回退 Create，namespace 按请求默认
func TestApplyDocs_Create(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t))
	y := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-a
data:
  k: v
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 1 {
		t.Fatalf("应有1条结果, got %d: %+v", len(results), results)
	}
	res := results[0]
	if res.Action != "created" || res.Kind != "ConfigMap" || res.Name != "cm-a" || res.Namespace != "default" {
		t.Fatalf("结果不符合预期: %+v", res)
	}
	// 确认对象确实创建且 namespace 已默认
	got, err := dyn.Resource(configMapGVR()).Namespace("default").Get(context.TODO(), "cm-a", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("创建后查询失败: %v", err)
	}
	if v, _, _ := unstructured.NestedString(got.Object, "data", "k"); v != "v" {
		t.Errorf("data.k = %q, want v", v)
	}
}

// TestApplyDocs_UpdateKeepsResourceVersion 已存在时回退 Update，携带现有 resourceVersion
func TestApplyDocs_UpdateKeepsResourceVersion(t *testing.T) {
	existing := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "dep-a",
			"namespace":       "ns1",
			"resourceVersion": "123",
		},
		"spec": map[string]interface{}{"replicas": int64(1)},
	}}
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t), existing)
	y := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: dep-a
  namespace: ns1
  labels:
    applied-by: kubea
spec:
  replicas: 2
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 1 {
		t.Fatalf("应有1条结果, got %d: %+v", len(results), results)
	}
	if results[0].Action != "updated" {
		t.Fatalf("action = %q, want updated (err=%s)", results[0].Action, results[0].Error)
	}
	got, err := dyn.Resource(deploymentGVR()).Namespace("ns1").Get(context.TODO(), "dep-a", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("更新后查询失败: %v", err)
	}
	if got.GetResourceVersion() != "123" {
		t.Errorf("resourceVersion = %q, want 123（应沿用现有对象）", got.GetResourceVersion())
	}
	if got.GetLabels()["applied-by"] != "kubea" {
		t.Errorf("label 未更新: %v", got.GetLabels())
	}
	if r, _, _ := unstructured.NestedInt64(got.Object, "spec", "replicas"); r != 2 {
		t.Errorf("spec.replicas = %d, want 2", r)
	}
}

// TestApplyDocs_SSASuccess SSA 成功时不走回退，action 按是否存在判定
func TestApplyDocs_SSASuccess(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t))
	var patchType types.PatchType
	var patchBytes []byte
	patchCalls := 0
	// fake 原生不支持 ApplyPatchType，用 reactor 模拟 apiserver 的 SSA 成功响应
	dyn.PrependReactor("patch", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		patchType = pa.GetPatchType()
		patchBytes = pa.GetPatch()
		patchCalls++
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(pa.GetPatch()); err != nil {
			t.Fatalf("patch 内容不是合法 JSON: %v", err)
		}
		return true, obj, nil
	})
	y := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ssa
  namespace: ns1
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 1 || results[0].Action != "created" {
		t.Fatalf("结果不符合预期: %+v", results)
	}
	if patchCalls != 1 {
		t.Fatalf("SSA patch 应调用1次, got %d", patchCalls)
	}
	if patchType != types.ApplyPatchType {
		t.Errorf("patchType = %q, want ApplyPatchType", patchType)
	}
	if len(patchBytes) == 0 {
		t.Errorf("patch 内容不应为空")
	}
	// SSA 成功 → 不应走回退 Create，tracker 中不应有该对象
	if _, err := dyn.Resource(configMapGVR()).Namespace("ns1").Get(context.TODO(), "cm-ssa", metav1.GetOptions{}); err == nil {
		t.Errorf("SSA 成功路径不应回退 Create")
	}
}

// TestApplyDocs_MultiDocMixed 多文档：合法 + 非法 YAML + 集群级资源混合，单文档失败不中断
func TestApplyDocs_MultiDocMixed(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t))
	y := `
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-1
---
kind: [unclosed
---
apiVersion: v1
kind: Secret
metadata:
  name: sec-1
  namespace: prod
data:
  password: cGFzcw==
---
apiVersion: v1
kind: Namespace
metadata:
  name: ns-new
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 4 {
		t.Fatalf("应有4条结果, got %d: %+v", len(results), results)
	}
	// 1) ConfigMap 创建成功，namespace 默认 default
	if results[0].Action != "created" || results[0].Namespace != "default" {
		t.Errorf("ConfigMap 结果异常: %+v", results[0])
	}
	// 2) 非法 YAML → failed 且带错误文案
	if results[1].Action != "failed" || results[1].Error == "" {
		t.Errorf("非法 YAML 应为 failed 且带 error: %+v", results[1])
	}
	// 3) Secret 创建成功，保留文档自带 namespace
	if results[2].Action != "created" || results[2].Kind != "Secret" || results[2].Namespace != "prod" {
		t.Errorf("Secret 结果异常: %+v", results[2])
	}
	// 4) 集群级资源不强行设 namespace
	if results[3].Action != "created" || results[3].Kind != "Namespace" || results[3].Namespace != "" {
		t.Errorf("Namespace 结果异常: %+v", results[3])
	}
	// 失败项之后的文档仍被执行
	if _, err := dyn.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}).Namespace("prod").Get(context.TODO(), "sec-1", metav1.GetOptions{}); err != nil {
		t.Errorf("非法文档之后的 Secret 应被创建: %v", err)
	}
}

// TestApplyDocs_EmptyDocsSkipped 空文档与仅注释文档跳过，不产生结果项
func TestApplyDocs_EmptyDocsSkipped(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t))
	y := `
---
# 仅注释的文档

---

apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-only
---
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 1 {
		t.Fatalf("空/注释文档应跳过, 应有1条结果, got %d: %+v", len(results), results)
	}
	if results[0].Action != "created" || results[0].Name != "cm-only" {
		t.Fatalf("结果不符合预期: %+v", results[0])
	}
}

// TestApplyDocs_NoGVK 能解析为 JSON 但无 apiVersion/kind 的文档记为 failed
func TestApplyDocs_NoGVK(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t))
	y := `
foo: bar
`
	results := Apply.ApplyDocs(context.TODO(), dyn, testRESTMapper(), "c1", "127.0.0.1", y, "default")
	if len(results) != 1 || results[0].Action != "failed" || results[0].Error == "" {
		t.Fatalf("无 GVK 文档应为 failed: %+v", results)
	}
}

// TestApplyDocs_BlocksHighRiskGroupsAndSelfProtectedObjects 验证通用 YAML 接口硬拦截 CRD/RBAC/Webhook/Node 及 kubea 自保护对象
func TestApplyDocs_BlocksHighRiskGroupsAndSelfProtectedObjects(t *testing.T) {
	existingProtected := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":            "kubea-existing-cm",
			"namespace":       "default",
			"resourceVersion": "50",
			"labels": map[string]interface{}{
				"app.kubernetes.io/name": "kubea",
			},
		},
		"data": map[string]interface{}{"mode": "prod"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClient(newApplyScheme(t), existingProtected)
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Node"}, meta.RESTScopeRoot)

	y := `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: evil.example.com
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: evil-admin-binding
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: evil-webhook
---
apiVersion: v1
kind: Node
metadata:
  name: worker-1
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: forged-kubea-cm
  namespace: default
  labels:
    app: kubea
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: kubea-existing-cm
  namespace: default
data:
  mode: tampered
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: safe-app-cm
  namespace: prod
data:
  ok: "true"
`
	results := Apply.ApplyDocs(context.TODO(), dyn, m, "c1", "127.0.0.1", y, "default")
	if len(results) != 7 {
		t.Fatalf("应有7条结果, got %d: %+v", len(results), results)
	}
	for i := 0; i < 6; i++ {
		if results[i].Action != "failed" || !strings.Contains(results[i].Error, "安全策略拦截") {
			t.Errorf("第 %d 项应被安全策略拦截, got: %+v", i, results[i])
		}
	}
	if results[6].Action != "created" || results[6].Name != "safe-app-cm" {
		t.Errorf("合法 ConfigMap 应正常创建, got: %+v", results[6])
	}
	gotProtected, err := dyn.Resource(configMapGVR()).Namespace("default").Get(context.TODO(), "kubea-existing-cm", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v, _, _ := unstructured.NestedString(gotProtected.Object, "data", "mode"); v != "prod" {
		t.Errorf("受保护对象的 data.mode 不应被篡改, got %q", v)
	}
}
