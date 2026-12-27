package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestStackSpecUnmarshalVMKSExampleAndRedactSecrets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "examples", "vmks-bundle.yaml"))
	if err != nil {
		t.Fatalf("read vmks-bundle.yaml: %v", err)
	}

	var spec MarketStackSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("unmarshal vmks-bundle.yaml: %v", err)
	}
	spec.EnsureNonNilSlices()

	if spec.SchemaVersion != "2.0" || spec.Kind != "stack" || spec.RuntimeType != "k8s" {
		t.Fatalf("unexpected header: %+v", spec)
	}
	if spec.Metadata.AppSlug != "vmks-stack" || spec.Metadata.Version != "1.0.0" || spec.Metadata.DefaultNamespace != "vmks" {
		t.Fatalf("unexpected metadata: %+v", spec.Metadata)
	}
	if spec.Preflight == nil || spec.Preflight.MinNodes != 1 || spec.Preflight.RecommendedNodes != 2 || len(spec.Preflight.Conflicts) != 1 {
		t.Fatalf("unexpected preflight: %+v", spec.Preflight)
	}
	if spec.Preflight.Conflicts[0].Action != "block" || !spec.Preflight.Conflicts[0].AllowGuidedCleanup || spec.Preflight.Conflicts[0].Namespace != "prometheus" || len(spec.Preflight.Conflicts[0].ReleaseNames) != 5 || !containsString(spec.Preflight.Conflicts[0].ReleaseNames, "opentelemetry-operator") {
		t.Fatalf("unexpected conflict spec: %+v", spec.Preflight.Conflicts[0])
	}
	if len(spec.Parameters) != 5 || spec.Parameters[4].When != "${params.enable_otel_java}" {
		t.Fatalf("unexpected parameters: %+v", spec.Parameters)
	}
	if spec.Images == nil || len(spec.Images.SourceRegistries) != 1 || len(spec.Images.Archives) != 9 {
		t.Fatalf("unexpected images: %+v", spec.Images)
	}
	if len(spec.Steps) != 13 {
		t.Fatalf("expected 13 steps, got %d", len(spec.Steps))
	}

	// 验证 step[1] cert-manager-pki 的 apiVersion 与 wait condition
	pki := spec.Steps[1]
	if pki.ID != "cert-manager-pki" || pki.Type != "kustomize" || pki.Wait == nil || len(pki.Wait.Conditions) != 1 {
		t.Fatalf("unexpected pki step: %+v", pki)
	}
	if pki.Wait.Conditions[0].APIVersion != "cert-manager.io/v1" || pki.Wait.Conditions[0].Kind != "Certificate" || pki.Wait.Conditions[0].Condition != "Ready=True" {
		t.Fatalf("unexpected pki wait condition: %+v", pki.Wait.Conditions[0])
	}

	// 验证 step[3] vmks 的 conditional_values、value_bindings、upgrade_crds 与 Pod wait 门控
	vmks := spec.Steps[3]
	if vmks.ID != "vmks" || !vmks.UpgradeCRDs || len(vmks.ConditionalValues) != 2 || vmks.ValueBindings["global.imageRegistry"] != "${cluster.pull_registry}" {
		t.Fatalf("unexpected vmks step: %+v", vmks)
	}
	if vmks.ConditionalValues[0].When != "${cluster.node_count} <= 1" {
		t.Fatalf("unexpected conditional when: %q", vmks.ConditionalValues[0].When)
	}
	if vmks.Wait == nil || vmks.Wait.Timeout != "300s" || len(vmks.Wait.Conditions) != 1 ||
		vmks.Wait.Conditions[0].Kind != "Pod" || !vmks.Wait.Conditions[0].AllPods || vmks.Wait.Conditions[0].Status != "Ready" {
		t.Fatalf("unexpected vmks wait spec: %+v", vmks.Wait)
	}

	// 验证 DTO 非 nil 切片契约
	inst := MarketStackInstanceView{ID: "inst-1"}
	inst.EnsureNonNilSlices()
	rawInst, err := json.Marshal(inst)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawInst), `"steps":null`) || !strings.Contains(string(rawInst), `"steps":[]`) {
		t.Fatalf("expected non-nil steps array in JSON: %s", rawInst)
	}

	prev := MarketStackPreviewResponse{}
	prev.EnsureNonNilSlices()
	rawPrev, err := json.Marshal(prev)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawPrev), `:null`) {
		t.Fatalf("preview response marshaled nil slice as null: %s", rawPrev)
	}

	stepRun := MarketStackStepRunView{ID: "run-1", StepID: "cert-manager"}
	stepRun.EnsureNonNilSlices()
	rawRun, err := json.Marshal(stepRun)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawRun), `"applied_objects":null`) || !strings.Contains(string(rawRun), `"applied_objects":[]`) {
		t.Fatalf("expected non-nil applied_objects array in JSON: %s", rawRun)
	}

	// 验证 secret 参数脱敏且不原地篡改入参
	specWithSecret := spec
	specWithSecret.Parameters = append(specWithSecret.Parameters,
		MarketStackParamSpec{Name: "db_password", Type: "secret"},
		MarketStackParamSpec{Name: "empty_secret", Type: "secret"},
	)
	origParams := map[string]interface{}{
		"webhook_host_ip": "10.0.0.10",
		"db_password":     "s3cr3t-value",
		"empty_secret":    "",
	}
	redacted := RedactStackParams(&specWithSecret, origParams)
	if origParams["db_password"] != "s3cr3t-value" {
		t.Fatal("RedactStackParams mutated input map")
	}
	if redacted["db_password"] != RedactedSecretPlaceholder || redacted["empty_secret"] != "" || redacted["webhook_host_ip"] != "10.0.0.10" {
		t.Fatalf("unexpected redacted params: %+v", redacted)
	}
}

func TestStackExprTemplateAndBoolEval(t *testing.T) {
	ctx := StackEvalContext{
		NodeCount:           3,
		MasterIP:            "192.168.10.11",
		DefaultStorageClass: "openebs-hostpath",
		PullRegistry:        "harbor.local:5000",
		ReleaseNamespace:    "vmks",
		Params: map[string]interface{}{
			"enable_otel_java":          true,
			"enable_external_exporters": false,
			"webhook_host_ip":           "192.168.10.11",
			"replicas":                  float64(2),
		},
	}

	// 单表达式保留原始标量类型
	vBool, err := EvalStackTemplateString("${params.enable_otel_java}", ctx)
	if err != nil || vBool != true {
		t.Fatalf("expected bool true, got %#v (err=%v)", vBool, err)
	}
	vInt, err := EvalStackTemplateString("${cluster.node_count}", ctx)
	if err != nil || vInt != 3 {
		t.Fatalf("expected int 3, got %#v (err=%v)", vInt, err)
	}
	// 嵌入文本格式化为字符串
	vStr, err := EvalStackTemplateString("http://${cluster.master_ip}:18880/${release.namespace}", ctx)
	if err != nil || vStr != "http://192.168.10.11:18880/vmks" {
		t.Fatalf("unexpected embedded template result: %#v (err=%v)", vStr, err)
	}
	// 未知命名空间/字段必须报错
	for _, bad := range []string{"${cluster.unknown}", "${release.name}", "${env.PATH}", "${}", "${params.unclosed"} {
		if _, err := EvalStackTemplateString(bad, ctx); err == nil {
			t.Fatalf("expected error for invalid template %q", bad)
		}
	}

	// 布尔表达式
	cases := []struct {
		expr string
		want bool
	}{
		{"", true},
		{"   ", true},
		{"${cluster.node_count} <= 1", false},
		{"${cluster.node_count} > 1", true},
		{"${params.enable_otel_java}", true},
		{"${params.enable_external_exporters}", false},
		{"!${params.enable_external_exporters}", true},
		{"(${cluster.node_count} >= 3 && ${params.enable_otel_java}) || false", true},
		{"${params.replicas} == 2 && ${release.namespace} == 'vmks'", true},
		{"${params.missing_opt} == ''", true},
		{"!${params.missing_opt}", true},
	}
	for _, tc := range cases {
		got, err := EvalStackBoolExpr(tc.expr, ctx)
		if err != nil {
			t.Fatalf("EvalStackBoolExpr(%q) unexpected err: %v", tc.expr, err)
		}
		if got != tc.want {
			t.Fatalf("EvalStackBoolExpr(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}

	// 非法语法与注入企图拒绝
	for _, badExpr := range []string{
		"$(whoami)",
		"true; false",
		"${cluster.node_count} = 1",
		"(${params.enable_otel_java}",
		"unknown_ident == 1",
		"${cluster.secret} == 'x'",
	} {
		if _, err := EvalStackBoolExpr(badExpr, ctx); err == nil {
			t.Fatalf("expected error for invalid bool expr %q", badExpr)
		}
	}

	// Dotted Set 与模板变量替换
	target := map[string]interface{}{
		"grafana": map[string]interface{}{
			"enabled": true,
		},
	}
	ApplyStackDottedSet(target, "vmcluster.strictAntiAffinity", false)
	ApplyStackDottedSet(target, "grafana.persistence.storageClassName", "openebs-hostpath")
	graf := target["grafana"].(map[string]interface{})
	if graf["enabled"] != true || graf["persistence"].(map[string]interface{})["storageClassName"] != "openebs-hostpath" {
		t.Fatalf("unexpected dotted set result: %+v", target)
	}

	manifest := "ip: ${MASTER_IP}\nkeep: ${UNDECLARED_VAR}\n"
	replaced := ApplyStackManifestTemplateVars(manifest, map[string]string{"MASTER_IP": "10.1.2.3"})
	if replaced != "ip: 10.1.2.3\nkeep: ${UNDECLARED_VAR}\n" {
		t.Fatalf("unexpected manifest template var output: %q", replaced)
	}
}

func TestRenderKustomizeInMemoryAndSecurityChecks(t *testing.T) {
	validFiles := map[string][]byte{
		"kustomize/app/kustomization.yaml": []byte(`apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: vmks
resources:
  - cm.yaml
`),
		"kustomize/app/cm.yaml": []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: test-cm
data:
  key: value
`),
	}

	rendered, err := RenderKustomizeInMemory(validFiles, "kustomize/app")
	if err != nil {
		t.Fatalf("RenderKustomizeInMemory failed: %v", err)
	}
	if !strings.Contains(rendered, "name: test-cm") || !strings.Contains(rendered, "namespace: vmks") {
		t.Fatalf("unexpected rendered kustomize YAML:\n%s", rendered)
	}

	// CollectDirFilesMap 端到端测试
	tmpDir := t.TempDir()
	subDir := filepath.Join(tmpDir, "kustomize", "app")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range validFiles {
		if err := os.WriteFile(filepath.Join(tmpDir, filepath.FromSlash(k)), v, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	collected, err := CollectDirFilesMap(tmpDir, "kustomize/app")
	if err != nil {
		t.Fatalf("CollectDirFilesMap failed: %v", err)
	}
	renderedFromDisk, err := RenderKustomizeInMemory(collected, "kustomize/app")
	if err != nil || !strings.Contains(renderedFromDisk, "name: test-cm") {
		t.Fatalf("RenderKustomizeInMemory from collected dir failed: %v\n%s", err, renderedFromDisk)
	}

	// 安全拦截测试用例
	badCases := []struct {
		name   string
		relDir string
		files  map[string][]byte
	}{
		{
			name:   "remote https url",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("resources:\n  - https://evil.example.com/a.yaml\n"),
			},
		},
		{
			name:   "git url",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("resources:\n  - git::https://github.com/org/repo\n"),
			},
		},
		{
			name:   "oci url",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("resources:\n  - oci://registry.example.com/pkg:v1\n"),
			},
		},
		{
			name:   "path traversal in kustomization",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("resources:\n  - ../secret.yaml\n"),
			},
		},
		{
			name:   "path traversal in file key",
			relDir: "app",
			files: map[string][]byte{
				"app/../secret.yaml":     []byte("a: b\n"),
				"app/kustomization.yaml": []byte("resources: []\n"),
			},
		},
		{
			name:   "helmCharts generator",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("helmCharts:\n  - name: foo\n"),
			},
		},
		{
			name:   "exec generator",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("exec:\n  path: /bin/sh\n"),
			},
		},
		{
			name:   "exec KRM function annotation",
			relDir: "app",
			files: map[string][]byte{
				"app/kustomization.yaml": []byte("resources:\n  - fn.yaml\n"),
				"app/fn.yaml":            []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: fn\n  annotations:\n    config.kubernetes.io/function: \"exec: {path: /bin/sh}\"\n"),
			},
		},
	}

	for _, tc := range badCases {
		_, err := RenderKustomizeInMemory(tc.files, tc.relDir)
		if err == nil || !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest, got %v", tc.name, err)
		}
	}

	if _, err := CollectDirFilesMap(tmpDir, "../escape"); err == nil || !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for traversal relDir, got %v", err)
	}
}

func TestWaitStackConditions(t *testing.T) {
	origInterval := stackWaitPollInterval
	stackWaitPollInterval = 15 * time.Millisecond
	defer func() { stackWaitPollInterval = origInterval }()

	// 1. Deployment 就绪轮询（从未就绪变为 Available=True）
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "cert-manager", Namespace: "vmks"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
	client := fake.NewSimpleClientset(dep)

	go func() {
		time.Sleep(45 * time.Millisecond)
		updated := dep.DeepCopy()
		updated.Status.ReadyReplicas = 1
		updated.Status.Conditions = []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
		}
		_, _ = client.AppsV1().Deployments("vmks").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
	}()

	var logs []string
	err := WaitStackConditions(context.Background(), client, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "2s",
		Conditions: []MarketStackWaitCondition{
			{Kind: "Deployment", Names: []string{"cert-manager"}, Status: "Available"},
		},
	}, func(s string) { logs = append(logs, s) })
	if err != nil {
		t.Fatalf("WaitStackConditions Deployment failed: %v", err)
	}
	if len(logs) == 0 {
		t.Fatal("expected wait logs to be emitted")
	}

	// 2. CRD Established=True 与 Certificate Ready=True
	crdObj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata": map[string]interface{}{
				"name": "servicemonitors.monitoring.coreos.com",
			},
			"status": map[string]interface{}{
				"conditions": []interface{}{
					map[string]interface{}{
						"type":   "Established",
						"status": "True",
					},
				},
			},
		},
	}
	certObj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "cert-manager.io/v1",
			"kind":       "Certificate",
			"metadata": map[string]interface{}{
				"name":      "prometheus-node-exporter-tls",
				"namespace": "vmks",
			},
			"status": map[string]interface{}{
				"conditions": []interface{}{
					map[string]interface{}{
						"type":   "Ready",
						"status": "True",
					},
				},
			},
		},
	}

	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, crdObj, certObj)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{
		{Group: "cert-manager.io", Version: "v1"},
	})
	mapper.Add(schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"}, meta.RESTScopeNamespace)

	err = WaitStackConditions(context.Background(), client, dyn, mapper, "vmks", &MarketStackWaitSpec{
		Timeout: "1s",
		Conditions: []MarketStackWaitCondition{
			{Kind: "CustomResourceDefinition", Name: "servicemonitors.monitoring.coreos.com", Condition: "Established=True"},
			{APIVersion: "cert-manager.io/v1", Kind: "Certificate", Name: "prometheus-node-exporter-tls", Condition: "Ready=True"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("WaitStackConditions CRD & Certificate failed: %v", err)
	}

	// 3. StatefulSet & DaemonSet 就绪校验
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "vmstorage", Namespace: "vmks"},
		Spec:       appsv1.StatefulSetSpec{Replicas: &replicas},
		Status:     appsv1.StatefulSetStatus{ReadyReplicas: 1},
	}
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "node-exporter", Namespace: "vmks"},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, NumberReady: 3},
	}
	clientWorkloads := fake.NewSimpleClientset(sts, ds)
	if err := WaitStackConditions(context.Background(), clientWorkloads, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "1s",
		Conditions: []MarketStackWaitCondition{
			{Kind: "StatefulSet", Name: "vmstorage"},
			{Kind: "DaemonSet", Name: "node-exporter"},
		},
	}, nil); err != nil {
		t.Fatalf("WaitStackConditions StatefulSet & DaemonSet failed: %v", err)
	}

	// 4. 超时失败分支
	unreadyDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "never-ready", Namespace: "vmks"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
	clientTimeout := fake.NewSimpleClientset(unreadyDep)
	err = WaitStackConditions(context.Background(), clientTimeout, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "60ms",
		Conditions: []MarketStackWaitCondition{
			{Kind: "Deployment", Name: "never-ready", Status: "Available"},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestWaitStackConditions_PodWait(t *testing.T) {
	origInterval := stackWaitPollInterval
	stackWaitPollInterval = 15 * time.Millisecond
	defer func() { stackWaitPollInterval = origInterval }()

	// 1. all_pods: true 等待 Pod Ready（允许 Succeeded Job Pod）
	podApp := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vmks-app-0", Namespace: "vmks", Labels: map[string]string{"app": "vmks"}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	podHook := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vmks-init-job", Namespace: "vmks"},
		Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
	client := fake.NewSimpleClientset(podApp, podHook)
	go func() {
		time.Sleep(45 * time.Millisecond)
		updated := podApp.DeepCopy()
		updated.Status.Phase = corev1.PodRunning
		updated.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		_, _ = client.CoreV1().Pods("vmks").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
	}()
	if err := WaitStackConditions(context.Background(), client, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "2s",
		Conditions: []MarketStackWaitCondition{
			{Kind: "Pod", AllPods: true, Status: "Ready"},
		},
	}, nil); err != nil {
		t.Fatalf("WaitStackConditions all_pods failed: %v", err)
	}

	// 2. label_selector 过滤：忽略不匹配标签的未就绪 Pod
	unmatched := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "other-pod", Namespace: "vmks", Labels: map[string]string{"app": "other"}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	matched := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "target-pod", Namespace: "vmks", Labels: map[string]string{"app": "vmks"}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	selClient := fake.NewSimpleClientset(unmatched, matched)
	if err := WaitStackConditions(context.Background(), selClient, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "1s",
		Conditions: []MarketStackWaitCondition{
			{Kind: "Pod", LabelSelector: "app=vmks", Status: "Ready"},
		},
	}, nil); err != nil {
		t.Fatalf("WaitStackConditions label_selector failed: %v", err)
	}

	// 3. 正在终止的 Pod 不算就绪
	now := metav1.Now()
	termPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "terminating-pod", Namespace: "vmks", DeletionTimestamp: &now},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	termClient := fake.NewSimpleClientset(termPod)
	err := WaitStackConditions(context.Background(), termClient, nil, nil, "vmks", &MarketStackWaitSpec{
		Timeout: "60ms",
		Conditions: []MarketStackWaitCondition{
			{Kind: "Pod", AllPods: true, Status: "Ready"},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "正在终止中") {
		t.Fatalf("expected terminating pod timeout error, got %v", err)
	}
}

func TestStackSSAPartialPersistenceAndOwnershipGuard(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme)

	uidSeq := 0
	dyn.PrependReactor("create", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		ca := action.(k8stesting.CreateAction)
		u := ca.GetObject().(*unstructured.Unstructured).DeepCopy()
		uidSeq++
		u.SetUID(types.UID(strings.ReplaceAll("uid-obj-"+u.GetName(), " ", "")))
		_ = dyn.Tracker().Add(u)
		return true, u, nil
	})

	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)

	sa := &store.Principal{IsSuperAdmin: true, User: store.UserSummary{Username: "admin"}}
	manifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ok-1
data:
  a: "1"
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ok-2
data:
  b: "2"
---
apiVersion: v1
kind: UnknownBadKind
metadata:
  name: bad-3
`
	applied, err := applyStackManifestSSA(ctx, dyn, mapper, nil, sa, "default", "vmks", "msi-1", "step-1", manifest, false)
	if err == nil {
		t.Fatal("expected error on 3rd invalid kind object")
	}
	if len(applied) != 2 {
		t.Fatalf("expected 2 partial applied objects returned on 3rd failure, got %d (%+v)", len(applied), applied)
	}
	if applied[0].UID != "uid-obj-cm-ok-1" || applied[1].UID != "uid-obj-cm-ok-2" {
		t.Fatalf("expected live UIDs captured on applied objects, got %+v", applied)
	}

	// 验证 mergeStackAppliedObjects 去重与更新 UID
	merged := mergeStackAppliedObjects(
		[]MarketStackAppliedObject{
			{APIVersion: "v1", Kind: "ConfigMap", Namespace: "vmks", Name: "cm-ok-1", UID: "old-uid"},
		},
		applied,
	)
	if len(merged) != 2 || merged[0].UID != "uid-obj-cm-ok-1" || merged[1].Name != "cm-ok-2" {
		t.Fatalf("unexpected mergeStackAppliedObjects result: %+v", merged)
	}

	// 验证 deleteStackAppliedObjectsReverse：
	// - cm-ok-1: 标签与 UID 匹配 -> 携带 Preconditions.UID 删除
	// - cm-ok-2: 模拟被外部替换（UID 不匹配）-> 跳过删除
	// - cm-other: 标签属于其他实例 -> 跳过删除
	cm2, gerr := dyn.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("vmks").Get(ctx, "cm-ok-2", metav1.GetOptions{})
	if gerr != nil {
		t.Fatal(gerr)
	}
	cm2.SetUID("uid-replaced-externally")
	_ = dyn.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), cm2, "vmks")

	otherCM := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      "cm-other-inst",
				"namespace": "vmks",
				"uid":       "uid-other",
				"labels":    map[string]interface{}{stackLabelInstance: "msi-other"},
			},
		},
	}
	_ = dyn.Tracker().Add(otherCM)

	var deletedPrecondUIDs []string
	spyDyn := &deleteOptsSpyDynamicClient{
		Interface: dyn,
		onDelete: func(name string, opts metav1.DeleteOptions) {
			if opts.Preconditions != nil && opts.Preconditions.UID != nil {
				deletedPrecondUIDs = append(deletedPrecondUIDs, name+":"+string(*opts.Preconditions.UID))
			}
		},
	}

	toDelete := append(applied,
		MarketStackAppliedObject{APIVersion: "v1", Kind: "ConfigMap", Namespace: "vmks", Name: "cm-other-inst", UID: "uid-other"},
		MarketStackAppliedObject{APIVersion: "v1", Kind: "ConfigMap", Namespace: "vmks", Name: "cm-not-found", UID: "uid-404"},
	)
	if derr := deleteStackAppliedObjectsReverse(ctx, spyDyn, mapper, "vmks", "msi-1", toDelete); derr != nil {
		t.Fatalf("deleteStackAppliedObjectsReverse failed: %v", derr)
	}
	if len(deletedPrecondUIDs) != 1 || deletedPrecondUIDs[0] != "cm-ok-1:uid-obj-cm-ok-1" {
		t.Fatalf("expected only cm-ok-1 deleted with Preconditions.UID, got %v", deletedPrecondUIDs)
	}
	if _, err := dyn.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("vmks").Get(ctx, "cm-ok-1", metav1.GetOptions{}); err == nil {
		t.Fatal("expected cm-ok-1 to be deleted")
	}
	if _, err := dyn.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("vmks").Get(ctx, "cm-ok-2", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected externally replaced cm-ok-2 to be preserved, got %v", err)
	}
	if _, err := dyn.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("vmks").Get(ctx, "cm-other-inst", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected cm-other-inst owned by another stack instance to be preserved, got %v", err)
	}
}

type deleteOptsSpyDynamicClient struct {
	dynamic.Interface
	onDelete func(name string, opts metav1.DeleteOptions)
}

func (c *deleteOptsSpyDynamicClient) Resource(resource schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return &deleteOptsSpyNamespaceable{
		NamespaceableResourceInterface: c.Interface.Resource(resource),
		onDelete:                       c.onDelete,
	}
}

type deleteOptsSpyNamespaceable struct {
	dynamic.NamespaceableResourceInterface
	onDelete func(name string, opts metav1.DeleteOptions)
}

func (n *deleteOptsSpyNamespaceable) Namespace(ns string) dynamic.ResourceInterface {
	return &deleteOptsSpyResource{
		ResourceInterface: n.NamespaceableResourceInterface.Namespace(ns),
		onDelete:          n.onDelete,
	}
}

func (n *deleteOptsSpyNamespaceable) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	if n.onDelete != nil {
		n.onDelete(name, opts)
	}
	return n.NamespaceableResourceInterface.Delete(ctx, name, opts, subresources...)
}

type deleteOptsSpyResource struct {
	dynamic.ResourceInterface
	onDelete func(name string, opts metav1.DeleteOptions)
}

func (r *deleteOptsSpyResource) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	if r.onDelete != nil {
		r.onDelete(name, opts)
	}
	return r.ResourceInterface.Delete(ctx, name, opts, subresources...)
}
