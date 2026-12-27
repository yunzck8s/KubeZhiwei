package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func patchHasPath(ops []jsonPatchOp, path string) (jsonPatchOp, bool) {
	for _, op := range ops {
		if op.Path == path {
			return op, true
		}
	}
	return jsonPatchOp{}, false
}

func newTestInjector() *OOMWebhookInjector {
	cfg := &config.LogOOMAutoDumpConfig{
		Enabled:     true,
		TriggerMode: config.OOMTriggerModeHybrid,
		Query: config.OOMQueryConfig{
			TargetNamespaces: []string{"default"},
			ExcludeApps:      []string{"kubea"},
		},
	}
	return NewOOMWebhookInjector(cfg, true)
}

func TestOOMWebhookInjector_EmptyEnvAndCollectorSidecarSkipped(t *testing.T) {
	inj := newTestInjector()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "app-frame-auth"},
			Annotations: map[string]string{
				"sidecar.opentelemetry.io/inject": "true",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "app-frame-auth"},
				{Name: "otc-container"},
			},
		},
	}

	ops := inj.buildPodPatchOps("default", pod)
	if len(ops) != 2 {
		t.Fatalf("ops count = %d, want 2 (container[0] env + annotation); ops=%+v", len(ops), ops)
	}

	envOp, ok := patchHasPath(ops, "/spec/containers/0/env")
	if !ok || envOp.Op != "add" {
		t.Fatalf("missing /spec/containers/0/env add op: %+v", ops)
	}
	envs, ok := envOp.Value.([]corev1.EnvVar)
	if !ok || len(envs) != 1 || envs[0].Name != envJavaToolOptions {
		t.Fatalf("unexpected env patch value: %#v", envOp.Value)
	}
	wantSub := "http://kubea-service.default.svc:19191/oom-hook/app-frame-auth"
	if !strings.Contains(envs[0].Value, wantSub) {
		t.Fatalf("hook value = %q, want substring %q", envs[0].Value, wantSub)
	}

	if _, sidecarTouched := patchHasPath(ops, "/spec/containers/1/env"); sidecarTouched {
		t.Fatal("otc-container sidecar must NOT be injected")
	}

	annOp, ok := patchHasPath(ops, "/metadata/annotations/kubea.io~1oom-hook")
	if !ok || annOp.Value != oomHookInjectedValue {
		t.Fatalf("missing escaped annotation patch: %+v", ops)
	}
}

func TestOOMWebhookInjector_CoexistsWithOTelJavaAgentAndIsIdempotent(t *testing.T) {
	inj := newTestInjector()
	otelVal := " -javaagent:/otel-auto-instrumentation-java-order/javaagent.jar"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "order"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "order",
					Env: []corev1.EnvVar{
						{Name: "TZ", Value: "Asia/Shanghai"},
						{Name: envJavaToolOptions, Value: otelVal},
					},
				},
			},
		},
	}

	ops := inj.buildPodPatchOps("default", pod)
	repOp, ok := patchHasPath(ops, "/spec/containers/0/env/1/value")
	if !ok || repOp.Op != "add" {
		t.Fatalf("expected RFC 6902 add on /spec/containers/0/env/1/value, got %+v", ops)
	}
	combined := repOp.Value.(string)
	if !strings.Contains(combined, otelVal) || !strings.Contains(combined, "-XX:OnOutOfMemoryError='curl ") {
		t.Fatalf("combined JAVA_TOOL_OPTIONS lost flag: %q", combined)
	}
	if !hasBalancedQuotes(combined) {
		t.Fatalf("combined JAVA_TOOL_OPTIONS has unbalanced quotes: %q", combined)
	}
	if len(combined) >= jdk8JavaToolOptionsMaxLen {
		t.Fatalf("combined length %d exceeds JDK 8 1024-byte limit", len(combined))
	}

	// 模拟 reinvocationPolicy=IfNeeded 二次重入：不应再产生任何 Patch
	pod.Spec.Containers[0].Env[1].Value = combined
	pod.Annotations = map[string]string{oomHookInjectedAnnotation: oomHookInjectedValue}
	if again := inj.buildPodPatchOps("default", pod); len(again) != 0 {
		t.Fatalf("reinvocation must be idempotent (0 ops), got %+v", again)
	}
}

func TestOOMWebhookInjector_SkipsValueFromExcludedNamespaceAndKubeaSelf(t *testing.T) {
	inj := newTestInjector()

	// 1. ValueFrom 绝不修改（保护 OTel 与 ConfigMap 引用）
	valueFromPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "order"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "order",
				Env: []corev1.EnvVar{{
					Name:      envJavaToolOptions,
					ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{Key: "opts"}},
				}},
			}},
		},
	}
	if ops := inj.buildPodPatchOps("default", valueFromPod); len(ops) != 0 {
		t.Fatalf("ValueFrom pod must be skipped, got %+v", ops)
	}

	// 2. 排除应用 kubea 自身不注入
	kubeaPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "kubea"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kubea"}}},
	}
	if ops := inj.buildPodPatchOps("default", kubeaPod); len(ops) != 0 {
		t.Fatalf("kubea pod must be excluded, got %+v", ops)
	}

	// 3. 非目标命名空间不注入
	otherNsPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "order"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "order"}}},
	}
	if ops := inj.buildPodPatchOps("vmks", otherNsPod); len(ops) != 0 {
		t.Fatalf("non-target namespace pod must be skipped, got %+v", ops)
	}

	// 4. 显式注解 disabled 豁免
	disabledPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{"app": "order"},
			Annotations: map[string]string{oomHookInjectedAnnotation: oomHookDisabledValue},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "order"}}},
	}
	if ops := inj.buildPodPatchOps("default", disabledPod); len(ops) != 0 {
		t.Fatalf("disabled pod must be skipped, got %+v", ops)
	}

	// 5. hostNetwork Pod 绝不注入（与 /oom-hook 拒绝 hostNetwork 对齐，防止 NodePort SNAT 伪造）
	hostNetPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "order"}},
		Spec: corev1.PodSpec{
			HostNetwork: true,
			Containers:  []corev1.Container{{Name: "order"}},
		},
	}
	if ops := inj.buildPodPatchOps("default", hostNetPod); len(ops) != 0 {
		t.Fatalf("hostNetwork pod must be skipped, got %+v", ops)
	}

	// 6. 空字符串 JAVA_TOOL_OPTIONS（value: "" 经 omitempty 省略 value 键）必须使用 op: "add"，避免 replace 报错阻断创建
	emptyValPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "order"}, Annotations: map[string]string{}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "order",
				Env:  []corev1.EnvVar{{Name: envJavaToolOptions, Value: ""}},
			}},
		},
	}
	emptyOps := inj.buildPodPatchOps("default", emptyValPod)
	valOp, ok := patchHasPath(emptyOps, "/spec/containers/0/env/0/value")
	if !ok || valOp.Op != "add" {
		t.Fatalf("empty EnvVar.Value must emit op=add on /spec/containers/0/env/0/value, got %+v", emptyOps)
	}
	if _, ok := patchHasPath(emptyOps, "/metadata/annotations"); !ok {
		t.Fatalf("empty non-nil Annotations map must emit op=add on /metadata/annotations, got %+v", emptyOps)
	}

	// 7. 多业务容器场景：若其中一个业务容器因 ValueFrom 跳过，则不能打标 injected（保留其日志兜底）
	partialPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "order"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "nginx-helper"},
				{
					Name: "order",
					Env: []corev1.EnvVar{{
						Name:      envJavaToolOptions,
						ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{Key: "opts"}},
					}},
				},
			},
		},
	}
	partialOps := inj.buildPodPatchOps("default", partialPod)
	if _, ok := patchHasPath(partialOps, "/metadata/annotations"); ok {
		t.Fatalf("partially hooked multi-container pod must NOT get injected annotation: %+v", partialOps)
	}
}

func TestOOMWebhookInjector_HandleAdmissionHTTPAndTLSReconcile(t *testing.T) {
	inj := newTestInjector()
	client := fake.NewSimpleClientset()
	ctx := context.Background()

	// 验证自签 TLS 生成、Secret 持久化与重读一致性
	_, ca1, err := inj.ensureTLSCert(ctx, client)
	if err != nil {
		t.Fatalf("ensureTLSCert first call failed: %v", err)
	}
	_, ca2, err := inj.ensureTLSCert(ctx, client)
	if err != nil {
		t.Fatalf("ensureTLSCert second call failed: %v", err)
	}
	if !bytes.Equal(ca1, ca2) {
		t.Fatal("CA bundle changed across restarts; expected stable persisted Secret")
	}

	// 验证 MutatingWebhookConfiguration 注册与幂等更新
	if err := inj.ensureMutatingWebhookConfig(ctx, client, ca1); err != nil {
		t.Fatalf("ensureMutatingWebhookConfig create failed: %v", err)
	}
	if err := inj.ensureMutatingWebhookConfig(ctx, client, ca1); err != nil {
		t.Fatalf("ensureMutatingWebhookConfig update failed: %v", err)
	}
	mwc, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, config.DefaultOOMWebhookConfigName, metav1.GetOptions{})
	if err != nil || len(mwc.Webhooks) != 1 || *mwc.Webhooks[0].FailurePolicy != admissionregv1.Ignore {
		t.Fatalf("unexpected MutatingWebhookConfiguration: %+v, err=%v", mwc, err)
	}

	// 验证 HTTP /mutate-oom-hook AdmissionReview v1 端到端（Pod.Namespace 为空、由 AdmissionRequest.Namespace 提供）
	podRaw, _ := json.Marshal(corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "app-ord-core"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app-ord-core"}}},
	})
	reqReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
		Request: &admissionv1.AdmissionRequest{
			UID:       "req-123",
			Kind:      metav1.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"},
			Namespace: "default",
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: podRaw},
		},
	}
	payload, _ := json.Marshal(reqReview)
	req := httptest.NewRequest(http.MethodPost, oomAdmissionPath, bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	inj.HandleAdmission(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", rec.Code)
	}
	var gotReview admissionv1.AdmissionReview
	if err := json.Unmarshal(rec.Body.Bytes(), &gotReview); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if gotReview.Response == nil || !gotReview.Response.Allowed || gotReview.Response.UID != "req-123" || len(gotReview.Response.Patch) == 0 {
		t.Fatalf("unexpected admission response: %+v", gotReview.Response)
	}
}

func TestOOMWebhookInjector_OwnershipCheckBlocksForeignOverwriteAndCleanup(t *testing.T) {
	ctx := context.Background()
	sharedName := "zz-kubea-oom-injector"

	// 1. 他命名空间已有带 managed-by=kubea 的 Webhook（指向 default/kubea-service）
	foreignMWC := &admissionregv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{
			Name: sharedName,
			Labels: map[string]string{
				"app":             "kubea",
				oomManagedByLabel: oomManagedByValue,
			},
		},
		Webhooks: []admissionregv1.MutatingWebhook{{
			Name: oomWebhookEntryName,
			ClientConfig: admissionregv1.WebhookClientConfig{
				CABundle: []byte("prod-ca"),
				Service: &admissionregv1.ServiceReference{
					Namespace: "default",
					Name:      "kubea-service",
				},
			},
		}},
	}
	client := fake.NewSimpleClientset(foreignMWC)

	otherCfg := &config.LogOOMAutoDumpConfig{
		Enabled:     true,
		TriggerMode: config.OOMTriggerModeHybrid,
		Webhook: config.OOMWebhookConfig{
			ServiceNamespace:  "kubea-ha-test",
			ServiceName:       "kubea-ha-service",
			WebhookConfigName: sharedName,
		},
	}
	otherInj := NewOOMWebhookInjector(otherCfg, true)

	// 开启注入时绝不能覆盖他命名空间的 Webhook
	if err := otherInj.ensureMutatingWebhookConfig(ctx, client, []byte("new-ca")); err == nil {
		t.Fatal("expected ownership mismatch error when overwriting foreign MutatingWebhookConfiguration")
	}
	got, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, sharedName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("foreign MutatingWebhookConfiguration should remain intact: %v", err)
	}
	if got.Webhooks[0].ClientConfig.Service.Namespace != "default" || string(got.Webhooks[0].ClientConfig.CABundle) != "prod-ca" {
		t.Fatalf("foreign MutatingWebhookConfiguration was modified: %+v", got.Webhooks[0])
	}

	// 关闭注入时绝不能按同名误删他命名空间的 Webhook
	otherInj.cleanupManagedWebhook(client)
	if _, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, sharedName, metav1.GetOptions{}); err != nil {
		t.Fatalf("foreign MutatingWebhookConfiguration must NOT be deleted on cleanup: %v", err)
	}

	// 2. 指向本实例（default/kubea-service）的存量无新标签对象可平滑更新并补齐归属标签，关闭后可安全删除
	ownerCfg := &config.LogOOMAutoDumpConfig{
		Enabled:     true,
		TriggerMode: config.OOMTriggerModeHybrid,
		Webhook: config.OOMWebhookConfig{
			ServiceNamespace:  "default",
			ServiceName:       "kubea-service",
			WebhookConfigName: sharedName,
		},
	}
	ownerInj := NewOOMWebhookInjector(ownerCfg, true)
	if err := ownerInj.ensureMutatingWebhookConfig(ctx, client, []byte("owner-ca")); err != nil {
		t.Fatalf("owner ensureMutatingWebhookConfig should succeed for legacy same-service object: %v", err)
	}
	updated, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, sharedName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get updated webhook failed: %v", err)
	}
	if updated.Labels[oomOwnerNamespaceLabel] != "default" || updated.Labels[oomOwnerServiceLabel] != "kubea-service" {
		t.Fatalf("expected ownership labels stamped, got %+v", updated.Labels)
	}
	if string(updated.Webhooks[0].ClientConfig.CABundle) != "owner-ca" {
		t.Fatalf("expected updated CABundle, got %q", string(updated.Webhooks[0].ClientConfig.CABundle))
	}

	// 另一实例即使同标签也不得删除已打新标签的本实例对象
	otherInj.cleanupManagedWebhook(client)
	if _, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, sharedName, metav1.GetOptions{}); err != nil {
		t.Fatalf("labeled owner MutatingWebhookConfiguration must NOT be deleted by foreign instance: %v", err)
	}

	// 真正所有者关闭注入时可以清理
	ownerInj.cleanupManagedWebhook(client)
	if _, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, sharedName, metav1.GetOptions{}); err == nil {
		t.Fatal("owner cleanupManagedWebhook should delete its own MutatingWebhookConfiguration")
	}
}

func TestIsPodOOMHookForCallback(t *testing.T) {
	const wantCB = "http://kubea.kubea-system.svc:19191/oom-hook"
	mkPod := func(injected bool, containers ...corev1.Container) *corev1.Pod {
		ann := map[string]string{}
		if injected {
			ann[oomHookInjectedAnnotation] = oomHookInjectedValue
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "order-1", Annotations: ann},
			Spec:       corev1.PodSpec{Containers: containers},
		}
	}
	javaEnv := func(v string) []corev1.EnvVar { return []corev1.EnvVar{{Name: envJavaToolOptions, Value: v}} }

	cases := []struct {
		name string
		pod  *corev1.Pod
		cb   string
		want bool
	}{
		{"uninjected", mkPod(false, corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST " + wantCB + "/order'")}), wantCB, false},
		{"emptyExpectedCallback", mkPod(true, corev1.Container{Name: "order"}), "", true},
		{"noJavaToolOptions", mkPod(true, corev1.Container{Name: "order"}), wantCB, true},
		{"matchesWithContainer", mkPod(true, corev1.Container{Name: "order", Env: javaEnv("-Xms1g -XX:OnOutOfMemoryError='curl -fsS -m 3 -X POST " + wantCB + "/order || true'")}), wantCB, true},
		{"matchesExactBase", mkPod(true, corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST " + wantCB + "?a=1'")}), wantCB, true},
		{"staleAppBackend", mkPod(true, corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -fsS -m 3 -X POST http://kubea-service.default.svc:19191/oom-hook/order || true'")}), wantCB, false},
		{"suffixMismatchV2", mkPod(true, corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST " + wantCB + "-v2/order'")}), wantCB, false},
		{"leftBoundarySpoof", mkPod(true, corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST http://evil.local/" + wantCB + "/order'")}), wantCB, false},
		{"multiContainerOneStale", mkPod(true,
			corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST " + wantCB + "/order'")},
			corev1.Container{Name: "worker", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST http://kubea-service.default.svc:19191/oom-hook/worker'")},
		), wantCB, false},
		{"sidecarStaleIgnored", mkPod(true,
			corev1.Container{Name: "order", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST " + wantCB + "/order'")},
			corev1.Container{Name: "otc-container", Env: javaEnv("-XX:OnOutOfMemoryError='curl -X POST http://old.svc/oom-hook/otc'")},
		), wantCB, true},
	}

	for _, tc := range cases {
		if got := isPodOOMHookForCallback(tc.pod, tc.cb); got != tc.want {
			t.Errorf("%s: isPodOOMHookForCallback() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOOMWebhookInjector_SkipsLegacyKubeaServerAndProtectedPartOf(t *testing.T) {
	inj := newTestInjector()
	legacyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "kubea-server"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "kubea-server"}}},
	}
	if ops := inj.buildPodPatchOps("default", legacyPod); len(ops) != 0 {
		t.Fatalf("legacy kubea-server pod must be skipped, got %+v", ops)
	}
	partOfPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "custom-pg", "app.kubernetes.io/part-of": "kubea"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres"}}},
	}
	if ops := inj.buildPodPatchOps("default", partOfPod); len(ops) != 0 {
		t.Fatalf("app.kubernetes.io/part-of=kubea pod must be skipped, got %+v", ops)
	}
}
