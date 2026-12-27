package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/wonderivan/logger"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// oomHookInjectedAnnotation 标记 Pod 已由 KubeZhiwei 准入注入 -XX:OnOutOfMemoryError；
	// hybrid 模式下日志轮询据此跳过该 Pod，设为 "disabled" 可显式豁免注入。
	oomHookInjectedAnnotation = "kubea.io/oom-hook"
	oomHookInjectedValue      = "injected"
	oomHookDisabledValue      = "disabled"

	envJavaToolOptions = "JAVA_TOOL_OPTIONS"

	// JDK 8 HotSpot arguments.cpp 硬编码 OPTION_BUFFER_SIZE = 1024（>=1024 整条变量静默失效）
	jdk8JavaToolOptionsMaxLen = 1024

	oomAdmissionPath       = "/mutate-oom-hook"
	oomWebhookEntryName    = "oom-hook.kubea.io"
	oomManagedByLabel      = "app.kubernetes.io/managed-by"
	oomManagedByValue      = "kubea"
	oomOwnerNamespaceLabel = "kubea.io/service-namespace"
	oomOwnerServiceLabel   = "kubea.io/service-name"
	tlsCertValidity        = 10 * 365 * 24 * time.Hour
	tlsCertRenewBefore     = 30 * 24 * time.Hour
	admissionReadBodyLimit = 2 << 20 // 2 MiB
)

// jsonPatchOp RFC 6902 JSON Patch 单步操作
type jsonPatchOp struct {
	Op    string      `json:"op"`
	Path  string      `json:"path"`
	Value interface{} `json:"value,omitempty"`
}

// OOMWebhookInjector 负责在 Pod CREATE 准入阶段无感注入 JAVA_TOOL_OPTIONS (-XX:OnOutOfMemoryError)，
// 并在 in-cluster 模式下自管理 TLS Secret 与 MutatingWebhookConfiguration。
type OOMWebhookInjector struct {
	cfg       *config.LogOOMAutoDumpConfig
	native    config.OOMNativeConfig
	inCluster bool

	mu      sync.Mutex
	running bool
	srv     *http.Server
}

// OOMInjector 全局实例
var OOMInjector *OOMWebhookInjector

// NewOOMWebhookInjector 创建注入器实例
func NewOOMWebhookInjector(cfg *config.LogOOMAutoDumpConfig, inCluster bool) *OOMWebhookInjector {
	if cfg != nil {
		config.ApplyLogOOMAutoDumpDefaults(cfg)
	}
	native, err := config.GetOOMNativeConfig()
	if err != nil {
		logger.Warn("OOM 原生采集配置无效，保留现有 Hook: %v", err)
	}
	return &OOMWebhookInjector{
		cfg:       cfg,
		native:    native,
		inCluster: inCluster,
	}
}

// InitOOMWebhookInjector 初始化全局 Pod 准入注入器
func InitOOMWebhookInjector(cfg *config.LogOOMAutoDumpConfig) {
	if cfg == nil {
		OOMInjector = nil
		return
	}
	OOMInjector = NewOOMWebhookInjector(cfg, config.InClusterMode)
}

// Start 在 in-cluster 模式下准备 TLS 证书、启动 HTTPS 准入监听并调和 MutatingWebhookConfiguration。
// 若配置关闭了 webhook，则尝试清理之前由 kubea 托管的 MutatingWebhookConfiguration。
func (w *OOMWebhookInjector) Start() error {
	if w == nil || w.cfg == nil {
		return nil
	}
	if !w.inCluster {
		logger.Info("当前非 in-cluster 模式，跳过 OOM MutatingWebhook 注册与监听")
		return nil
	}

	client, err := K8s.GetClient(w.cfg.AutoTrigger.DefaultCluster)
	if err != nil {
		return fmt.Errorf("获取K8s客户端失败: %w", err)
	}

	if !w.cfg.WebhookEnabled() {
		w.cleanupManagedWebhook(client)
		logger.Info("OOM MutatingWebhook 未启用（trigger_mode=%s）", w.cfg.EffectiveTriggerMode())
		return nil
	}

	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tlsCert, caPEM, err := w.ensureTLSCert(ctx, client)
	if err != nil {
		return fmt.Errorf("准备 OOM Webhook TLS 证书失败: %w", err)
	}

	ln, err := tls.Listen("tcp", w.cfg.Webhook.ListenAddr, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{tlsCert},
	})
	if err != nil {
		return fmt.Errorf("监听 OOM Admission 端口 %s 失败: %w", w.cfg.Webhook.ListenAddr, err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc(oomAdmissionPath, w.HandleAdmission)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	w.mu.Lock()
	w.srv = srv
	w.running = true
	w.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			logger.Error("OOM Admission HTTPS 服务异常退出: %v", serveErr)
		}
	}()

	// 先确保 HTTPS 端口就绪，再向 apiserver 注册 MutatingWebhookConfiguration
	if err := w.ensureMutatingWebhookConfig(ctx, client, caPEM); err != nil {
		_ = srv.Close()
		w.mu.Lock()
		w.srv = nil
		w.running = false
		w.mu.Unlock()
		return fmt.Errorf("注册 MutatingWebhookConfiguration 失败: %w", err)
	}

	logger.Info("OOM MutatingWebhook 已就绪: listen=%s, config=%s, namespaces=%v",
		w.cfg.Webhook.ListenAddr, w.cfg.Webhook.WebhookConfigName, w.targetNamespaces())
	return nil
}

// Stop 关闭 HTTPS 准入监听（保留集群内 MutatingWebhookConfiguration，failurePolicy=Ignore 不影响滚动升级期间 Pod 创建）
func (w *OOMWebhookInjector) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	srv := w.srv
	w.srv = nil
	w.running = false
	w.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// IsRunning 返回 HTTPS 准入监听是否运行中
func (w *OOMWebhookInjector) IsRunning() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// HandleAdmission 处理 Kubernetes AdmissionReview v1 请求；任何解码或内部错误均放行 Pod（Allowed=true）以恪守零阻塞红线。
func (w *OOMWebhookInjector) HandleAdmission(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, admissionReadBodyLimit))
	if err != nil || len(body) == 0 {
		http.Error(rw, "invalid request body", http.StatusBadRequest)
		return
	}

	var review admissionv1.AdmissionReview
	if err := json.Unmarshal(body, &review); err != nil || review.Request == nil {
		http.Error(rw, "invalid admission review", http.StatusBadRequest)
		return
	}

	resp := w.evaluateAdmission(review.Request)
	resp.UID = review.Request.UID

	out := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "admission.k8s.io/v1",
			Kind:       "AdmissionReview",
		},
		Response: resp,
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(out)
}

func (w *OOMWebhookInjector) evaluateAdmission(req *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	allow := func() *admissionv1.AdmissionResponse {
		return &admissionv1.AdmissionResponse{Allowed: true}
	}
	if w == nil || w.cfg == nil || req == nil {
		return allow()
	}
	if req.Operation != admissionv1.Create || req.Kind.Kind != "Pod" || req.SubResource != "" {
		return allow()
	}

	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		logger.Warn("OOM MutatingWebhook 解析 Pod 失败，直接放行: %v", err)
		return allow()
	}

	ns := pod.Namespace
	if ns == "" {
		ns = req.Namespace
	}

	ops := w.buildPodPatchOps(ns, &pod)
	if len(ops) == 0 {
		return allow()
	}

	patchBytes, err := json.Marshal(ops)
	if err != nil {
		logger.Warn("OOM MutatingWebhook 编码 JSONPatch 失败，直接放行: %v", err)
		return allow()
	}

	pt := admissionv1.PatchTypeJSONPatch
	return &admissionv1.AdmissionResponse{
		Allowed:   true,
		PatchType: &pt,
		Patch:     patchBytes,
	}
}

// buildPodPatchOps 生成针对目标业务容器的最小化 RFC 6902 JSONPatch 操作列表
func (w *OOMWebhookInjector) buildPodPatchOps(namespace string, pod *corev1.Pod) []jsonPatchOp {
	if pod == nil || !w.isTargetNamespace(namespace) {
		return nil
	}
	if pod.Annotations[oomHookInjectedAnnotation] == oomHookDisabledValue {
		return nil
	}
	if pod.Labels[oomDumpQuarantineLabel] != "" || pod.Spec.HostNetwork {
		return nil
	}

	appName := podAppName(pod)
	if isKubeaSelfWorkload(appName, pod.Labels) || (appName != "" && w.isAppExcluded(appName)) {
		return nil
	}
	if len(pod.Spec.Containers) == 0 {
		return nil
	}

	var ops []jsonPatchOp
	var nativeOps []jsonPatchOp
	businessContainers := 0
	hookedBusinessContainers := 0

	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		if isKnownSidecarContainer(c.Name) || w.isAppExcluded(c.Name) {
			continue
		}
		businessContainers++

		hookFlag, ok := buildOOMHookFlag(w.cfg.Webhook.CallbackURL, c.Name)
		if !ok {
			logger.Warn("OOM MutatingWebhook 跳过容器 %s：回调地址或容器名包含非法字符", c.Name)
			continue
		}

		idx := findEnvIndex(c.Env, envJavaToolOptions)
		key := namespace + "/" + appName
		_, root := w.native.RootBaselines[key]
		if w.native.Targets[key] == c.Name && c.Name != "" && (!root || w.native.RootReleaseAllowed(key, c.Image)) {
			if reason := nativeDumpConflict(pod, c, hookFlag, root); reason != "" {
				logger.Warn("跳过原生 Dump 注入 %s/%s/%s: %s", namespace, appName, c.Name, reason)
				if reason == "自定义 OOM Hook" {
					continue
				}
			} else {
				hookFlag += " " + nativeDumpFlags
				nativeOps = w.nativeDumpPatch(pod, i)
			}
		}
		switch {
		case idx < 0 && len(c.Env) == 0:
			ops = append(ops, jsonPatchOp{
				Op:    "add",
				Path:  fmt.Sprintf("/spec/containers/%d/env", i),
				Value: []corev1.EnvVar{{Name: envJavaToolOptions, Value: hookFlag}},
			})
			hookedBusinessContainers++

		case idx < 0:
			ops = append(ops, jsonPatchOp{
				Op:    "add",
				Path:  fmt.Sprintf("/spec/containers/%d/env/-", i),
				Value: corev1.EnvVar{Name: envJavaToolOptions, Value: hookFlag},
			})
			hookedBusinessContainers++

		default:
			existing := c.Env[idx]
			// ValueFrom != nil 时绝不改动：避免破坏外部引用或导致 OTel inject-java 放弃注入
			if existing.ValueFrom != nil {
				logger.Info("OOM MutatingWebhook 跳过容器 %s：JAVA_TOOL_OPTIONS 使用了 ValueFrom", c.Name)
				continue
			}
			// 幂等重入检查：已包含 /oom-hook 或用户已自定义 OnOutOfMemoryError
			if strings.Contains(existing.Value, "/oom-hook") {
				hookedBusinessContainers++
				continue
			}
			if strings.Contains(existing.Value, "-XX:OnOutOfMemoryError=") {
				logger.Info("OOM MutatingWebhook 跳过容器 %s：JAVA_TOOL_OPTIONS 已包含自定义 OnOutOfMemoryError", c.Name)
				continue
			}
			if !hasBalancedQuotes(existing.Value) {
				logger.Warn("OOM MutatingWebhook 跳过容器 %s：既有 JAVA_TOOL_OPTIONS 引号未闭合", c.Name)
				continue
			}

			trimmed := strings.TrimRight(existing.Value, " \t")
			combined := hookFlag
			if trimmed != "" {
				combined = trimmed + " " + hookFlag
			}
			if len(combined) >= jdk8JavaToolOptionsMaxLen {
				logger.Warn("OOM MutatingWebhook 跳过容器 %s：拼接后长度 %d 超过 JDK 8 的 %d 字节上限",
					c.Name, len(combined), jdk8JavaToolOptionsMaxLen)
				continue
			}

			// 注意：EnvVar.Value 带有 json:"value,omitempty"，当模板显式写了 value: "" 时序列化 JSON 中不存在 "value" 键；
			// 使用 RFC 6902 "add" 可同时兼容“键不存在时新增”与“键已存在时覆盖”，避免 "replace" 缺失路径报错阻断 Pod 创建。
			ops = append(ops, jsonPatchOp{
				Op:    "add",
				Path:  fmt.Sprintf("/spec/containers/%d/env/%d/value", i, idx),
				Value: combined,
			})
			hookedBusinessContainers++
		}
	}

	// 仅当全部非边车业务容器均已挂载 /oom-hook 时才打标 injected，避免多容器场景误屏蔽未注入容器的日志兜底
	allBusinessHooked := businessContainers > 0 && hookedBusinessContainers == businessContainers
	if allBusinessHooked && pod.Annotations[oomHookInjectedAnnotation] != oomHookInjectedValue {
		if len(pod.Annotations) == 0 {
			ops = append(ops, jsonPatchOp{
				Op:    "add",
				Path:  "/metadata/annotations",
				Value: map[string]string{oomHookInjectedAnnotation: oomHookInjectedValue},
			})
		} else {
			ops = append(ops, jsonPatchOp{
				Op:    "add",
				Path:  "/metadata/annotations/" + escapeJSONPointer(oomHookInjectedAnnotation),
				Value: oomHookInjectedValue,
			})
		}
	}

	if len(nativeOps) > 0 {
		if len(pod.Annotations) == 0 && !allBusinessHooked {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/metadata/annotations", Value: map[string]string{}})
		}
		ops = append(ops, nativeOps...)
	}
	return ops
}

func oomTargetNamespaces(cfg *config.LogOOMAutoDumpConfig) []string {
	if cfg != nil {
		var cleaned []string
		for _, ns := range cfg.Query.TargetNamespaces {
			if s := strings.TrimSpace(ns); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			return cleaned
		}
	}
	return []string{config.DefaultOOMServiceNamespace}
}

func isOOMAppExcluded(cfg *config.LogOOMAutoDumpConfig, app string) bool {
	target := strings.TrimSpace(app)
	if target == "" || cfg == nil {
		return false
	}
	for _, ex := range cfg.Query.ExcludeApps {
		if strings.TrimSpace(ex) == target {
			return true
		}
	}
	return false
}

func (w *OOMWebhookInjector) targetNamespaces() []string {
	return oomTargetNamespaces(w.cfg)
}

func (w *OOMWebhookInjector) isTargetNamespace(ns string) bool {
	if ns == "" {
		return false
	}
	for _, t := range w.targetNamespaces() {
		if t == ns {
			return true
		}
	}
	return false
}

func (w *OOMWebhookInjector) isAppExcluded(app string) bool {
	return isOOMAppExcluded(w.cfg, app)
}

// isPodOOMHookInjected 判断 Pod 是否带有 KubeZhiwei 准入注入标记
func isPodOOMHookInjected(pod *corev1.Pod) bool {
	return pod != nil && pod.Annotations[oomHookInjectedAnnotation] == oomHookInjectedValue
}

// isPodOOMHookForCallback 判断 Pod 是否已挂载当前实例的 /oom-hook 回调地址；
// 若仅带有旧实例注入的 /oom-hook 回调（如过渡期未重启的存量 Pod），返回 false 以便 hybrid 模式回落到日志检测。
func isPodOOMHookForCallback(pod *corev1.Pod, expectedCallbackURL string) bool {
	if !isPodOOMHookInjected(pod) {
		return false
	}
	wantBase := strings.TrimRight(strings.TrimSpace(expectedCallbackURL), "/")
	if wantBase == "" {
		return true
	}
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		if isKnownSidecarContainer(c.Name) {
			continue
		}
		idx := findEnvIndex(c.Env, envJavaToolOptions)
		if idx < 0 || c.Env[idx].ValueFrom != nil {
			continue
		}
		val := c.Env[idx].Value
		if !strings.Contains(val, "/oom-hook") {
			continue
		}
		if !javaToolOptionsTargetsCallback(val, wantBase) {
			logger.Info("存量 Pod %s/%s 的 /oom-hook 回调地址非当前实例 (%s)，自然重启前由日志兜底触发 OOM 检测",
				pod.Namespace, pod.Name, wantBase)
			return false
		}
	}
	return true
}

func javaToolOptionsTargetsCallback(val, wantBase string) bool {
	start := 0
	for {
		idx := strings.Index(val[start:], wantBase)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(wantBase)
		leftOK := pos == 0 || isHookURLBoundaryLeft(val[pos-1])
		rightOK := end == len(val) || isHookURLBoundaryRight(val[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isHookURLBoundaryLeft(b byte) bool {
	return b == ' ' || b == '\t' || b == '\'' || b == '"' || b == '='
}

func isHookURLBoundaryRight(b byte) bool {
	return b == '/' || b == '?' || b == ' ' || b == '\t' || b == '\'' || b == '"'
}

// isKnownSidecarContainer 识别常见边车容器（含 OpenTelemetry Collector otc-container），避免误注入或误选为 jmap 目标
func isKnownSidecarContainer(name string) bool {
	switch name {
	case "kubea-oom-collector", "otc-container",
		"opentelemetry-auto-instrumentation",
		"agent-sidecar",
		"istio-proxy",
		"envoy",
		"daprd",
		"filebeat",
		"fluent-bit",
		"vector",
		"promtail":
		return true
	}
	return strings.HasPrefix(name, "otc-") || strings.HasPrefix(name, "otel-collector")
}

// buildOOMHookFlag 构造注入 JAVA_TOOL_OPTIONS 的 -XX:OnOutOfMemoryError 参数片段。
// 严格禁止任何引号、空白或 Shell 元字符进入 URL，确保外层单引号严格闭合且不含 $ 变量展开。
func buildOOMHookFlag(callbackBaseURL, containerName string) (string, bool) {
	base := strings.TrimRight(strings.TrimSpace(callbackBaseURL), "/")
	cname := strings.TrimSpace(containerName)
	if base == "" || cname == "" {
		return "", false
	}
	fullURL := base + "/" + cname
	if !isSafeHookURL(fullURL) {
		return "", false
	}
	flag := fmt.Sprintf("-XX:OnOutOfMemoryError='curl -fsS -m 3 -X POST %s || true'", fullURL)
	if len(flag) >= jdk8JavaToolOptionsMaxLen {
		return "", false
	}
	return flag, true
}

func isSafeHookURL(u string) bool {
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return false
	}
	for _, r := range u {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == ':', r == '/', r == '.', r == '-', r == '_':
			continue
		default:
			return false
		}
	}
	return true
}

// hasBalancedQuotes 按 HotSpot arguments.cpp 的引号状态机检查单/双引号是否严格闭合
func hasBalancedQuotes(s string) bool {
	var quote rune
	for _, r := range s {
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
		}
	}
	return quote == 0
}

func findEnvIndex(envs []corev1.EnvVar, name string) int {
	for i := range envs {
		if envs[i].Name == name {
			return i
		}
	}
	return -1
}

// escapeJSONPointer 按 RFC 6901 转义 JSON Pointer 路径段（~ -> ~0, / -> ~1）
func escapeJSONPointer(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

// ensureTLSCert 读取或生成自签 CA 与服务端 TLS 证书并保存在 Secret 中，确保多副本/滚动升级期间证书一致
func (w *OOMWebhookInjector) ensureTLSCert(ctx context.Context, client kubernetes.Interface) (tls.Certificate, []byte, error) {
	ns := w.cfg.Webhook.ServiceNamespace
	secretName := w.cfg.Webhook.TLSSecretName
	svc := w.cfg.Webhook.ServiceName
	dnsNames := []string{
		svc,
		fmt.Sprintf("%s.%s", svc, ns),
		fmt.Sprintf("%s.%s.svc", svc, ns),
		fmt.Sprintf("%s.%s.svc.cluster.local", svc, ns),
	}

	caPEM, certPEM, keyPEM, genErr := generateSelfSignedWebhookTLS(dnsNames)
	if genErr != nil {
		return tls.Certificate{}, nil, genErr
	}

	for attempt := 0; attempt < 3; attempt++ {
		existing, err := client.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
		if err == nil {
			if cert, winnerCA, ok := parseValidWebhookSecret(existing, dnsNames[2]); ok {
				return cert, winnerCA, nil
			}
			existing.Data = map[string][]byte{
				"ca.crt":                caPEM,
				corev1.TLSCertKey:       certPEM,
				corev1.TLSPrivateKeyKey: keyPEM,
			}
			if existing.Labels == nil {
				existing.Labels = map[string]string{}
			}
			existing.Labels["app"] = "kubea"
			existing.Labels[oomManagedByLabel] = oomManagedByValue
			updated, uerr := client.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{})
			if apierrors.IsConflict(uerr) {
				continue
			}
			if uerr != nil {
				return tls.Certificate{}, nil, uerr
			}
			if cert, okCA, ok := parseValidWebhookSecret(updated, dnsNames[2]); ok {
				return cert, okCA, nil
			}
			break
		}
		if !apierrors.IsNotFound(err) {
			return tls.Certificate{}, nil, err
		}

		desired := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: ns,
				Labels: map[string]string{
					"app":             "kubea",
					oomManagedByLabel: oomManagedByValue,
				},
			},
			Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{
				"ca.crt":                caPEM,
				corev1.TLSCertKey:       certPEM,
				corev1.TLSPrivateKeyKey: keyPEM,
			},
		}
		created, cerr := client.CoreV1().Secrets(ns).Create(ctx, desired, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(cerr) {
			continue
		}
		if cerr != nil {
			return tls.Certificate{}, nil, cerr
		}
		if cert, okCA, ok := parseValidWebhookSecret(created, dnsNames[2]); ok {
			return cert, okCA, nil
		}
		break
	}

	return tls.Certificate{}, nil, fmt.Errorf("调和 Webhook TLS Secret %s/%s 失败", ns, secretName)
}

func parseValidWebhookSecret(sec *corev1.Secret, requiredDNS string) (tls.Certificate, []byte, bool) {
	if sec == nil {
		return tls.Certificate{}, nil, false
	}
	caPEM := sec.Data["ca.crt"]
	certPEM := sec.Data[corev1.TLSCertKey]
	keyPEM := sec.Data[corev1.TLSPrivateKeyKey]
	if len(caPEM) == 0 || len(certPEM) == 0 || len(keyPEM) == 0 {
		return tls.Certificate{}, nil, false
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil || len(pair.Certificate) == 0 {
		return tls.Certificate{}, nil, false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return tls.Certificate{}, nil, false
	}
	if time.Until(leaf.NotAfter) < tlsCertRenewBefore {
		return tls.Certificate{}, nil, false
	}
	if err := leaf.VerifyHostname(requiredDNS); err != nil {
		return tls.Certificate{}, nil, false
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return tls.Certificate{}, nil, false
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName: requiredDNS,
		Roots:   roots,
	}); err != nil {
		return tls.Certificate{}, nil, false
	}
	return pair, caPEM, true
}

func generateSelfSignedWebhookTLS(dnsNames []string) (caPEM, certPEM, keyPEM []byte, err error) {
	now := time.Now().Add(-5 * time.Minute)
	notAfter := now.Add(tlsCertValidity)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	caSerial, err := randSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "kubea-oom-webhook-ca"},
		NotBefore:             now,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	srvSerial, err := randSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: srvSerial,
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		NotBefore:    now,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caTmpl, &srvKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}

	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return nil, nil, nil, err
	}

	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER})
	return caPEM, certPEM, keyPEM, nil
}

func randSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

// ensureMutatingWebhookConfig 幂等创建或更新 MutatingWebhookConfiguration
func (w *OOMWebhookInjector) ensureMutatingWebhookConfig(ctx context.Context, client kubernetes.Interface, caBundle []byte) error {
	name := w.cfg.Webhook.WebhookConfigName
	path := oomAdmissionPath
	port := w.cfg.Webhook.ServicePort
	failurePolicy := admissionregv1.Ignore
	sideEffects := admissionregv1.SideEffectClassNone
	reinvocation := admissionregv1.IfNeededReinvocationPolicy
	matchPolicy := admissionregv1.Equivalent
	scope := admissionregv1.NamespacedScope
	timeoutSeconds := int32(3)

	nsSelector := &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      "kubernetes.io/metadata.name",
				Operator: metav1.LabelSelectorOpIn,
				Values:   w.targetNamespaces(),
			},
		},
	}

	var excluded []string
	for _, ex := range w.cfg.Query.ExcludeApps {
		if trimmed := strings.TrimSpace(ex); trimmed != "" {
			excluded = append(excluded, trimmed)
		}
	}
	objSelector := &metav1.LabelSelector{}
	if len(excluded) > 0 {
		objSelector.MatchExpressions = []metav1.LabelSelectorRequirement{
			{
				Key:      "app",
				Operator: metav1.LabelSelectorOpNotIn,
				Values:   excluded,
			},
		}
	}

	webhooks := []admissionregv1.MutatingWebhook{
		{
			Name:                    oomWebhookEntryName,
			AdmissionReviewVersions: []string{"v1"},
			SideEffects:             &sideEffects,
			FailurePolicy:           &failurePolicy,
			ReinvocationPolicy:      &reinvocation,
			MatchPolicy:             &matchPolicy,
			TimeoutSeconds:          &timeoutSeconds,
			NamespaceSelector:       nsSelector,
			ObjectSelector:          objSelector,
			ClientConfig: admissionregv1.WebhookClientConfig{
				CABundle: caBundle,
				Service: &admissionregv1.ServiceReference{
					Namespace: w.cfg.Webhook.ServiceNamespace,
					Name:      w.cfg.Webhook.ServiceName,
					Path:      &path,
					Port:      &port,
				},
			},
			Rules: []admissionregv1.RuleWithOperations{
				{
					Operations: []admissionregv1.OperationType{admissionregv1.Create},
					Rule: admissionregv1.Rule{
						APIGroups:   []string{""},
						APIVersions: []string{"v1"},
						Resources:   []string{"pods"},
						Scope:       &scope,
					},
				},
			},
		},
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		existing, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			desired := &admissionregv1.MutatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{
					Name: name,
					Labels: map[string]string{
						"app":                  "kubea",
						oomManagedByLabel:      oomManagedByValue,
						oomOwnerNamespaceLabel: w.cfg.Webhook.ServiceNamespace,
						oomOwnerServiceLabel:   w.cfg.Webhook.ServiceName,
					},
				},
				Webhooks: webhooks,
			}
			_, cerr := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(ctx, desired, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(cerr) {
				lastErr = cerr
				continue
			}
			return cerr
		}
		if err != nil {
			return err
		}

		if !w.isOwnedWebhookConfig(existing) {
			return fmt.Errorf("MutatingWebhookConfiguration %s 已存在且不属于当前实例 (%s/%s)，拒绝覆盖",
				name, w.cfg.Webhook.ServiceNamespace, w.cfg.Webhook.ServiceName)
		}

		existing.Webhooks = webhooks
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		existing.Labels["app"] = "kubea"
		existing.Labels[oomManagedByLabel] = oomManagedByValue
		existing.Labels[oomOwnerNamespaceLabel] = w.cfg.Webhook.ServiceNamespace
		existing.Labels[oomOwnerServiceLabel] = w.cfg.Webhook.ServiceName
		_, uerr := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Update(ctx, existing, metav1.UpdateOptions{})
		if apierrors.IsConflict(uerr) {
			lastErr = uerr
			continue
		}
		return uerr
	}
	return lastErr
}

// isOwnedWebhookConfig 判断现存 MutatingWebhookConfiguration 是否归属于当前 KubeZhiwei 实例（ServiceNamespace/ServiceName）。
// 优先校验 kubea.io/service-namespace 与 kubea.io/service-name 标签；对未携带上述归属标签的存量对象，回退校验全部 webhook 条目的 ClientConfig.Service。
func (w *OOMWebhookInjector) isOwnedWebhookConfig(existing *admissionregv1.MutatingWebhookConfiguration) bool {
	if existing == nil || w == nil || w.cfg == nil {
		return false
	}
	if existing.Labels[oomManagedByLabel] != oomManagedByValue {
		return false
	}
	wantNS := strings.TrimSpace(w.cfg.Webhook.ServiceNamespace)
	wantSvc := strings.TrimSpace(w.cfg.Webhook.ServiceName)
	if wantNS == "" || wantSvc == "" {
		return false
	}
	ownerNS, hasNS := existing.Labels[oomOwnerNamespaceLabel]
	ownerSvc, hasSvc := existing.Labels[oomOwnerServiceLabel]
	if hasNS || hasSvc {
		return strings.TrimSpace(ownerNS) == wantNS && strings.TrimSpace(ownerSvc) == wantSvc
	}
	if len(existing.Webhooks) == 0 {
		return false
	}
	for _, wh := range existing.Webhooks {
		svc := wh.ClientConfig.Service
		if svc == nil || strings.TrimSpace(svc.Namespace) != wantNS || strings.TrimSpace(svc.Name) != wantSvc {
			return false
		}
	}
	return true
}

func (w *OOMWebhookInjector) cleanupManagedWebhook(client kubernetes.Interface) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	name := w.cfg.Webhook.WebhookConfigName
	existing, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return
	}
	if !w.isOwnedWebhookConfig(existing) {
		logger.Warn("跳过清理 MutatingWebhookConfiguration %s：归属与当前实例 (%s/%s) 不匹配",
			name, w.cfg.Webhook.ServiceNamespace, w.cfg.Webhook.ServiceName)
		return
	}
	if derr := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Delete(ctx, name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
		logger.Warn("清理旧 MutatingWebhookConfiguration %s 失败: %v", name, derr)
		return
	}
	logger.Info("已清理已停用的 MutatingWebhookConfiguration: %s", name)
}
