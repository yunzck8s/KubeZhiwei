package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	metafake "k8s.io/client-go/metadata/fake"
)

func makeTestCRD(name, group, kind, listKind, plural, singular, scope string, versions []map[string]interface{}, shortNames, categories []string) *unstructured.Unstructured {
	sn := make([]interface{}, 0, len(shortNames))
	for _, s := range shortNames {
		sn = append(sn, s)
	}
	cats := make([]interface{}, 0, len(categories))
	for _, c := range categories {
		cats = append(cats, c)
	}
	vs := make([]interface{}, 0, len(versions))
	for _, v := range versions {
		vs = append(vs, v)
	}
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata": map[string]interface{}{
				"name":              name,
				"creationTimestamp": "2026-11-01T00:00:00Z",
			},
			"spec": map[string]interface{}{
				"group": group,
				"scope": scope,
				"names": map[string]interface{}{
					"kind":       kind,
					"listKind":   listKind,
					"plural":     plural,
					"singular":   singular,
					"shortNames": sn,
					"categories": cats,
				},
				"versions": vs,
			},
		},
	}
}

func makeCRDFakeClients(t *testing.T, objects ...runtime.Object) (*dynfake.FakeDynamicClient, *metafake.FakeMetadataClient) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = metav1.AddMetaToScheme(scheme)

	listKinds := map[schema.GroupVersionResource]string{
		crdDefinitionGVR: "CustomResourceDefinitionList",
		{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmrules"}:              "VMRuleList",
		{Group: "cilium.io", Version: "v2", Resource: "ciliumclusterwidenetworkpolicies"}:            "CiliumClusterwideNetworkPolicyList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:                  "HTTPRouteList",
		{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}:                "ClusterRoleList",
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, objects...)

	metaScheme := metafake.NewTestScheme()
	_ = metav1.AddMetaToScheme(metaScheme)
	metaObjs := make([]runtime.Object, 0)
	for _, o := range objects {
		u, ok := o.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		if u.GetKind() == "CustomResourceDefinition" {
			continue
		}
		metaObjs = append(metaObjs, &metav1.PartialObjectMetadata{
			TypeMeta: metav1.TypeMeta{
				APIVersion: u.GetAPIVersion(),
				Kind:       u.GetKind(),
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      u.GetName(),
				Namespace: u.GetNamespace(),
			},
		})
	}
	metaClient := metafake.NewSimpleMetadataClient(metaScheme, metaObjs...)
	return dyn, metaClient
}

func TestCRDService_ListAndBrandAndCounts(t *testing.T) {
	vmCRD := makeTestCRD(
		"vmrules.operator.victoriametrics.com",
		"operator.victoriametrics.com",
		"VMRule",
		"VMRuleList",
		"vmrules",
		"vmrule",
		"Namespaced",
		[]map[string]interface{}{
			{
				"name":    "v1alpha1",
				"served":  true,
				"storage": false,
			},
			{
				"name":    "v1beta1",
				"served":  true,
				"storage": true,
				"subresources": map[string]interface{}{
					"status": map[string]interface{}{},
				},
				"additionalPrinterColumns": []interface{}{
					map[string]interface{}{"name": "Status", "type": "string", "jsonPath": ".status.updateStatus"},
					map[string]interface{}{"name": "Age", "type": "date", "jsonPath": ".metadata.creationTimestamp"},
				},
				"schema": map[string]interface{}{
					"openAPIV3Schema": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"spec": map[string]interface{}{
								"type":     "object",
								"required": []interface{}{"groups"},
								"properties": map[string]interface{}{
									"groups": map[string]interface{}{"type": "array", "description": "告警规则组"},
								},
							},
						},
					},
				},
			},
		},
		[]string{"vmrule"},
		[]string{"all"},
	)

	ciliumCRD := makeTestCRD(
		"ciliumclusterwidenetworkpolicies.cilium.io",
		"cilium.io",
		"CiliumClusterwideNetworkPolicy",
		"CiliumClusterwideNetworkPolicyList",
		"ciliumclusterwidenetworkpolicies",
		"ciliumclusterwidenetworkpolicy",
		"Cluster",
		[]map[string]interface{}{
			{"name": "v2", "served": true, "storage": true},
		},
		[]string{"ccnp"},
		nil,
	)

	gwCRD := makeTestCRD(
		"httproutes.gateway.networking.k8s.io",
		"gateway.networking.k8s.io",
		"HTTPRoute",
		"HTTPRouteList",
		"httproutes",
		"httproute",
		"Namespaced",
		[]map[string]interface{}{
			{"name": "v1", "served": true, "storage": true},
		},
		[]string{"httproute"},
		nil,
	)

	vmRule1 := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "operator.victoriametrics.com/v1beta1",
			"kind":       "VMRule",
			"metadata": map[string]interface{}{
				"name":      "app-alerts",
				"namespace": "monitoring",
			},
			"status": map[string]interface{}{
				"updateStatus": "operational",
			},
		},
	}

	dyn, metaClient := makeCRDFakeClients(t, vmCRD, ciliumCRD, gwCRD, vmRule1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. 全命名空间列表：VMRule 计数为 1，StorageVersion 正确选取 v1beta1，重复 Age 列被过滤
	crds, err := CRD.listCRDsWithClients(ctx, dyn, metaClient, "")
	if err != nil {
		t.Fatalf("listCRDsWithClients failed: %v", err)
	}
	if len(crds) != 3 {
		t.Fatalf("expected 3 CRDs (including gateway.networking.k8s.io), got %d", len(crds))
	}
	var foundVM *CRDSummary
	for i := range crds {
		if crds[i].Name == "vmrules.operator.victoriametrics.com" {
			foundVM = &crds[i]
		}
	}
	if foundVM == nil {
		t.Fatal("missing vmrules CRD")
	}
	if foundVM.StorageVersion != "v1beta1" || foundVM.Ecosystem != "observability" || foundVM.BrandKey != "victoriametrics" {
		t.Errorf("unexpected vmrules metadata: %+v", foundVM)
	}
	if foundVM.InstanceCount != 1 {
		t.Errorf("expected vmrules instance_count=1, got %d", foundVM.InstanceCount)
	}
	if len(foundVM.PrinterColumns) != 1 || foundVM.PrinterColumns[0].Name != "Status" {
		t.Errorf("expected Age column filtered and Status preserved, got %+v", foundVM.PrinterColumns)
	}

	// 2. 按 namespace 过滤计数：default 下为 0
	crdsDefault, err := CRD.listCRDsWithClients(ctx, dyn, metaClient, "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range crdsDefault {
		if c.Name == "vmrules.operator.victoriametrics.com" && c.InstanceCount != 0 {
			t.Errorf("expected 0 vmrules in default namespace, got %d", c.InstanceCount)
		}
	}
}

func TestCRDService_SecurityAndCRUDLifecycle(t *testing.T) {
	vmCRD := makeTestCRD(
		"vmrules.operator.victoriametrics.com",
		"operator.victoriametrics.com",
		"VMRule",
		"VMRuleList",
		"vmrules",
		"vmrule",
		"Namespaced",
		[]map[string]interface{}{
			{
				"name":    "v1beta1",
				"served":  true,
				"storage": true,
				"subresources": map[string]interface{}{
					"status": map[string]interface{}{},
				},
				"additionalPrinterColumns": []interface{}{
					map[string]interface{}{"name": "Sync", "type": "string", "jsonPath": ".status.updateStatus"},
					map[string]interface{}{"name": "GroupCount", "type": "integer", "jsonPath": ".spec.groups[0].name"},
				},
			},
		},
		[]string{"vmrule"},
		nil,
	)

	// 恶意伪造一个指向 rbac.authorization.k8s.io 的 CRD 记录：必须被硬拦截
	evilCRD := makeTestCRD(
		"clusterroles.rbac.authorization.k8s.io",
		"rbac.authorization.k8s.io",
		"ClusterRole",
		"ClusterRoleList",
		"clusterroles",
		"clusterrole",
		"Cluster",
		[]map[string]interface{}{{"name": "v1", "served": true, "storage": true}},
		nil,
		nil,
	)

	protectedCR := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "operator.victoriametrics.com/v1beta1",
			"kind":       "VMRule",
			"metadata": map[string]interface{}{
				"name":            "kubea-self",
				"namespace":       "default",
				"generation":      int64(1),
				"resourceVersion": "10",
				"labels": map[string]interface{}{
					"app": "kubea",
				},
			},
		},
	}

	dyn, _ := makeCRDFakeClients(t, vmCRD, evilCRD, protectedCR)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. 禁止组硬拦截
	if _, err := CRD.getCRDDetailWithClient(ctx, dyn, "clusterroles.rbac.authorization.k8s.io"); !errors.Is(err, ErrCRDForbidden) {
		t.Fatalf("expected ErrCRDForbidden for rbac group, got %v", err)
	}
	if !isForbiddenNonCRDGroup("") || !isForbiddenNonCRDGroup("apiextensions.k8s.io") || isForbiddenNonCRDGroup("gateway.networking.k8s.io") {
		t.Fatal("isForbiddenNonCRDGroup classification mismatch")
	}

	// 2. 创建 CR（带 status 演示列求值）
	createYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMRule
metadata:
  name: order-rules
  namespace: prod
spec:
  groups:
    - name: http-5xx
      extraField: remove-me-later
`
	created, err := CRD.createCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "default", createYAML)
	if err != nil {
		t.Fatalf("createCRItemWithClient failed: %v", err)
	}
	if created.Name != "order-rules" || created.Namespace != "prod" {
		t.Fatalf("unexpected created summary: %+v", created)
	}

	// 模拟 Operator 在后台更新了 status 并递增 resourceVersion，但 spec.generation 保持 2
	gvr := schema.GroupVersionResource{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmrules"}
	liveObj, err := dyn.Resource(gvr).Namespace("prod").Get(ctx, "order-rules", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	liveObj.SetGeneration(2)
	liveObj.SetResourceVersion("100")
	liveObj.Object["status"] = map[string]interface{}{
		"updateStatus": "operational",
		"conditions": []interface{}{
			map[string]interface{}{
				"type":    "Ready",
				"status":  "True",
				"reason":  "Synced",
				"message": "Rules applied",
			},
		},
	}
	liveObj.Object["metadata"].(map[string]interface{})["managedFields"] = []interface{}{
		map[string]interface{}{"manager": "vm-operator"},
	}
	if _, err := dyn.Resource(gvr).Namespace("prod").Update(ctx, liveObj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	// 3. 列表动态列 & 状态统计验证
	listResp, err := CRD.listCRItemsWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "", "all", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 1 || listResp.StatusCounts.Ok != 1 {
		t.Fatalf("expected 1 ok item, got total=%d counts=%+v", listResp.Total, listResp.StatusCounts)
	}
	if listResp.Items[0].Columns["Sync"] != "operational" || listResp.Items[0].Columns["GroupCount"] != "http-5xx" {
		t.Errorf("unexpected printer column values: %+v", listResp.Items[0].Columns)
	}

	// 4. 详情剥离 managedFields 验证
	detail, err := CRD.getCRItemDetailWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "order-rules")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(detail.CleanYAML, "managedFields") {
		t.Errorf("CleanYAML must strip managedFields, got:\n%s", detail.CleanYAML)
	}

	// 5. 模拟 Operator 在用户打开编辑页后又刷了一次 status（resourceVersion 100 -> 105，generation 仍为 2）
	liveObj.SetResourceVersion("105")
	_, _ = dyn.Resource(gvr).Namespace("prod").Update(ctx, liveObj, metav1.UpdateOptions{})

	// 用户删除了 extraField 并保存（传入旧 baseGeneration=2, baseRV=100）：应无假冲突成功且 extraField 被删除！
	updatedYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMRule
metadata:
  name: order-rules
  namespace: prod
spec:
  groups:
    - name: http-5xx
`
	if _, err := CRD.updateCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "order-rules", updatedYAML, 2, "100"); err != nil {
		t.Fatalf("expected update to succeed when only RV changed while generation stayed 2, got: %v", err)
	}
	afterUpdate, _ := dyn.Resource(gvr).Namespace("prod").Get(ctx, "order-rules", metav1.GetOptions{})
	groups, _, _ := unstructured.NestedSlice(afterUpdate.Object, "spec", "groups")
	if len(groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(groups))
	}
	if _, hasExtra := groups[0].(map[string]interface{})["extraField"]; hasExtra {
		t.Fatal("expected removed YAML field extraField to be deleted after Update")
	}

	// 6. 模拟他人修改了 spec（generation 从 2 变成 3），此时携带 baseGeneration=2 必须报 409 ErrCRConflict
	afterUpdate.SetGeneration(3)
	_, _ = dyn.Resource(gvr).Namespace("prod").Update(ctx, afterUpdate, metav1.UpdateOptions{})
	if _, err := CRD.updateCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "order-rules", updatedYAML, 2, "105"); !errors.Is(err, ErrCRConflict) {
		t.Fatalf("expected ErrCRConflict when generation changed 2->3, got %v", err)
	}

	// 7. 快捷修改元数据
	metaUpdated, err := CRD.updateCRItemMetadataWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "order-rules",
		map[string]string{"team": "platform"}, map[string]string{"owner": "sre"})
	if err != nil {
		t.Fatalf("updateCRItemMetadataWithClient failed: %v", err)
	}
	if metaUpdated.Labels["team"] != "platform" {
		t.Errorf("expected label team=platform, got %+v", metaUpdated.Labels)
	}

	// 8. app=kubea 自保护对象禁止修改与删除
	if err := CRD.deleteCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "default", "kubea-self"); !errors.Is(err, ErrCRDForbidden) {
		t.Fatalf("expected ErrCRDForbidden deleting app=kubea object, got %v", err)
	}

	// 9. 正常删除
	if err := CRD.deleteCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "order-rules"); err != nil {
		t.Fatalf("deleteCRItemWithClient failed: %v", err)
	}

	// 10. 补充验证：无 generation 的 CRD 依据 resourceVersion 拦截并发冲突；并发新增 finalizer 与 status 时保留它们；校验错误包装 ErrCRDValidation
	noGenObj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "operator.victoriametrics.com/v1beta1",
			"kind":       "VMRule",
			"metadata": map[string]interface{}{
				"name":            "no-gen-rule",
				"namespace":       "prod",
				"resourceVersion": "20",
			},
			"spec": map[string]interface{}{
				"groups": []interface{}{map[string]interface{}{"name": "g1"}},
			},
		},
	}
	if _, err := dyn.Resource(gvr).Namespace("prod").Create(ctx, noGenObj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	noGenYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMRule
metadata:
  name: no-gen-rule
  namespace: prod
spec:
  groups:
    - name: g2
`
	if _, err := CRD.updateCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "no-gen-rule", noGenYAML, 0, "19"); !errors.Is(err, ErrCRConflict) {
		t.Fatalf("expected ErrCRConflict when generation==0 and RV mismatches, got %v", err)
	}

	finObj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "operator.victoriametrics.com/v1beta1",
			"kind":       "VMRule",
			"metadata": map[string]interface{}{
				"name":            "fin-rule",
				"namespace":       "prod",
				"generation":      int64(4),
				"resourceVersion": "42",
				"finalizers":      []interface{}{"vm.victoriametrics.com/finalizer"},
			},
			"spec": map[string]interface{}{
				"groups": []interface{}{map[string]interface{}{"name": "g1"}},
			},
			"status": map[string]interface{}{
				"updateStatus": "operational",
			},
		},
	}
	if _, err := dyn.Resource(gvr).Namespace("prod").Create(ctx, finObj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	finUpdateYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMRule
metadata:
  name: fin-rule
  namespace: prod
spec:
  groups:
    - name: g-updated
`
	if _, err := CRD.updateCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "fin-rule", finUpdateYAML, 4, "40"); err != nil {
		t.Fatalf("expected update to preserve concurrent finalizers when generation matches, got %v", err)
	}
	gotFin, err := dyn.Resource(gvr).Namespace("prod").Get(ctx, "fin-rule", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if fins := gotFin.GetFinalizers(); len(fins) != 1 || fins[0] != "vm.victoriametrics.com/finalizer" {
		t.Fatalf("expected concurrent finalizer preserved, got %v", fins)
	}
	if st, _, _ := unstructured.NestedString(gotFin.Object, "status", "updateStatus"); st != "operational" {
		t.Fatalf("expected status.updateStatus preserved, got %q", st)
	}

	// 校验错误应包装 ErrCRDValidation
	renameYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMRule
metadata:
  name: another-name
  namespace: prod
`
	if _, err := CRD.updateCRItemWithClient(ctx, dyn, "vmrules.operator.victoriametrics.com", "prod", "fin-rule", renameYAML, 4, "42"); !errors.Is(err, ErrCRDValidation) {
		t.Fatalf("expected ErrCRDValidation on name mismatch, got %v", err)
	}
}

func TestCRDService_JSONNonNullSlices(t *testing.T) {
	crd := CRDSummary{
		ShortNames:     make([]string, 0),
		Categories:     make([]string, 0),
		ServedVersions: make([]string, 0),
		PrinterColumns: make([]CRDPrinterColumn, 0),
	}
	raw, err := json.Marshal(crd)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"short_names":[]`, `"categories":[]`, `"served_versions":[]`, `"printer_columns":[]`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("expected %s in %s", field, raw)
		}
	}
}
