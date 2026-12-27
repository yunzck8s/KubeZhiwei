package service

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

const maxSandboxOutputBytes = 16 * 1024

var (
	reSandboxConfInclude = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(include[ \t]+)["']?/etc/nginx(?:/config)?/conf\.d/([^;\r\n"']+)["']?;`)
	reSandboxPid         = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(pid[ \t]+)[^;\r\n]+;`)
	reSandboxSSLCert     = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(ssl_certificate[ \t]+)[^;\r\n]+;`)
	reSandboxSSLCertKey  = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(ssl_certificate_key[ \t]+)[^;\r\n]+;`)
	reSandboxSSLTrusted  = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(ssl_trusted_certificate[ \t]+)[^;\r\n]+;`)
	reSandboxErrorLog    = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(error_log[ \t]+)[^;\r\n]+;`)
	reSandboxAccessLog   = regexp.MustCompile(`(?m)(^|[{;])([ \t]*)(access_log[ \t]+)[^;\r\n]+;`)
	reSandboxPathToken   = regexp.MustCompile(`(?i)(?:^|\s|["'])(/(?:var|etc|proc|sys|root|home|opt|usr|run)/[^\s"';:]+)`)
)

func runNginxGatewayPreflight(
	ctx context.Context,
	client kubernetes.Interface,
	ns, releaseName string,
	spec NginxGatewayConfigSpec,
) []NginxPreflightItem {
	checks := make([]NginxPreflightItem, 0, 7)
	checks = append(checks, checkSiteListenersAndPorts(spec)...)
	checks = append(checks, checkSiteUpstreamDeps(spec))
	if strings.EqualFold(strings.TrimSpace(spec.Params.ServiceType), "NodePort") {
		checks = append(checks, checkClusterNodePortConflicts(ctx, client, ns, releaseName, spec))
	}
	checks = append(checks, checkBoundTLSSecrets(ctx, client, ns, releaseName, spec)...)
	return checks
}

func checkSiteListenersAndPorts(spec NginxGatewayConfigSpec) []NginxPreflightItem {
	portOwners := map[int][]string{}
	if spec.Params.HealthPort > 0 {
		portOwners[spec.Params.HealthPort] = append(portOwners[spec.Params.HealthPort], "healthPort")
	}
	var noProtocol []string
	for _, s := range spec.Sites {
		if !s.Enabled {
			continue
		}
		if !s.HTTP.Enabled && !s.HTTPS.Enabled {
			noProtocol = append(noProtocol, s.Name)
		}
		if s.HTTP.Enabled && s.HTTP.Port > 0 {
			portOwners[s.HTTP.Port] = append(portOwners[s.HTTP.Port], fmt.Sprintf("site:%s(http)", s.Name))
		}
		if s.HTTPS.Enabled && s.HTTPS.Port > 0 {
			portOwners[s.HTTPS.Port] = append(portOwners[s.HTTPS.Port], fmt.Sprintf("site:%s(https)", s.Name))
		}
	}
	items := make([]NginxPreflightItem, 0, 2)
	if len(noProtocol) > 0 {
		items = append(items, NginxPreflightItem{
			Name: "site_listeners", Status: "fail", Category: "site",
			Message: fmt.Sprintf("已启用站点必须至少开启 HTTP 或 HTTPS 之一: %s", strings.Join(noProtocol, ", ")),
		})
	}
	var conflicts []string
	for port, owners := range portOwners {
		if len(owners) > 1 {
			sort.Strings(owners)
			conflicts = append(conflicts, fmt.Sprintf("端口 %d 冲突 (%s)", port, strings.Join(owners, ", ")))
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		items = append(items, NginxPreflightItem{Name: "port_uniqueness", Status: "fail", Category: "port", Message: strings.Join(conflicts, "; ")})
	} else {
		items = append(items, NginxPreflightItem{Name: "port_uniqueness", Status: "pass", Category: "port", Message: "站点监听端口与 healthPort 无冲突"})
	}
	return items
}

func checkSiteUpstreamDeps(spec NginxGatewayConfigSpec) NginxPreflightItem {
	upNames := make(map[string]bool, len(spec.Upstreams))
	for _, u := range spec.Upstreams {
		upNames[u.Name] = true
	}
	var missing []string
	for _, s := range spec.Sites {
		if !s.Enabled {
			continue
		}
		if s.DefaultLocations {
			for _, reqUp := range []string{"backend", "onlyoffice"} {
				if !upNames[reqUp] {
					missing = append(missing, fmt.Sprintf("站点 %s 启用了 defaultLocations，但缺少 upstream %q", s.Name, reqUp))
				}
			}
		}
		for _, loc := range s.Locations {
			if loc.TargetType == "upstream" && !upNames[loc.UpstreamName] {
				missing = append(missing, fmt.Sprintf("站点 %s 路径 %s 引用了不存在的 upstream %q", s.Name, loc.Path, loc.UpstreamName))
			}
		}
	}
	if len(missing) > 0 {
		return NginxPreflightItem{Name: "upstream_dependencies", Status: "fail", Category: "upstream", Message: strings.Join(missing, "; ")}
	}
	return NginxPreflightItem{Name: "upstream_dependencies", Status: "pass", Category: "upstream", Message: "所有站点路由与 defaultLocations 依赖的 Upstream 均已定义"}
}

func checkClusterNodePortConflicts(ctx context.Context, client kubernetes.Interface, ns, releaseName string, spec NginxGatewayConfigSpec) NginxPreflightItem {
	desired := map[int32][]string{}
	for _, s := range spec.Sites {
		if !s.Enabled {
			continue
		}
		if s.HTTP.Enabled && s.HTTP.NodePort > 0 {
			np := int32(s.HTTP.NodePort)
			desired[np] = append(desired[np], s.Name+"/http")
		}
		if s.HTTPS.Enabled && s.HTTPS.NodePort > 0 {
			np := int32(s.HTTPS.NodePort)
			desired[np] = append(desired[np], s.Name+"/https")
		}
	}
	var internalDup []string
	for np, owners := range desired {
		if len(owners) > 1 {
			internalDup = append(internalDup, fmt.Sprintf("NodePort %d 在站点间重复 (%s)", np, strings.Join(owners, ", ")))
		}
	}
	if len(internalDup) > 0 {
		return NginxPreflightItem{Name: "nodeport_conflict", Status: "fail", Category: "network", Message: strings.Join(internalDup, "; ")}
	}
	if client == nil || len(desired) == 0 {
		return NginxPreflightItem{Name: "nodeport_conflict", Status: "pass", Category: "network", Message: "未发现 NodePort 冲突"}
	}
	lCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	svcList, err := client.CoreV1().Services("").List(lCtx, metav1.ListOptions{})
	if err != nil {
		return NginxPreflightItem{Name: "nodeport_conflict", Status: "warn", Category: "network", Message: fmt.Sprintf("扫描全集群 Service NodePort 失败: %v", err)}
	}
	var conflicts []string
	for _, svc := range svcList.Items {
		if svc.Namespace == ns && (svc.Labels["app.kubernetes.io/instance"] == releaseName || svc.Name == releaseName) {
			continue
		}
		for _, p := range svc.Spec.Ports {
			if p.NodePort > 0 && len(desired[p.NodePort]) > 0 {
				conflicts = append(conflicts, fmt.Sprintf("NodePort %d 已被 %s/%s 占用", p.NodePort, svc.Namespace, svc.Name))
			}
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return NginxPreflightItem{Name: "nodeport_conflict", Status: "fail", Category: "network", Message: strings.Join(conflicts, "; ")}
	}
	return NginxPreflightItem{Name: "nodeport_conflict", Status: "pass", Category: "network", Message: "全集群 NodePort 无冲突"}
}

func checkBoundTLSSecrets(ctx context.Context, client kubernetes.Interface, ns, releaseName string, spec NginxGatewayConfigSpec) []NginxPreflightItem {
	var items []NginxPreflightItem
	var emptySecretSites []string
	for _, s := range spec.Sites {
		if s.Enabled && s.HTTPS.Enabled && strings.TrimSpace(s.HTTPS.SecretName) == "" {
			emptySecretSites = append(emptySecretSites, s.Name)
		}
	}
	if len(emptySecretSites) > 0 {
		items = append(items, NginxPreflightItem{
			Name: "tls_secret_binding", Status: "fail", Category: "tls",
			Message: fmt.Sprintf("启用了 HTTPS 的站点未指定 secretName: %s", strings.Join(emptySecretSites, ", ")),
		})
	}
	bindings := CollectSiteCertBindings(ns, releaseName, spec.Sites, true)
	if len(bindings) == 0 {
		return items
	}
	if client == nil {
		items = append(items, NginxPreflightItem{Name: "tls_secrets", Status: "warn", Category: "tls", Message: "集群客户端不可用，跳过 TLS Secret 校验"})
		return items
	}
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, sn := range ExtractBoundSecretNames(bindings) {
		sec, err := client.CoreV1().Secrets(ns).Get(sCtx, sn, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "fail", Category: "tls", Message: fmt.Sprintf("TLS Secret %s/%s 不存在", ns, sn)})
			continue
		}
		if err != nil {
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "warn", Category: "tls", Message: fmt.Sprintf("读取 TLS Secret %s 失败: %v", sn, err)})
			continue
		}
		info, verr := ValidateTLSSecretPair(sec)
		if verr != nil {
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "fail", Category: "tls", Message: fmt.Sprintf("TLS Secret %s 公私钥校验失败: %v", sn, verr)})
			continue
		}
		switch info.Status {
		case NginxCertStatusExpired, NginxCertStatusInvalid:
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "fail", Category: "tls", Message: fmt.Sprintf("证书 %s 已过期或无效 (剩余 %d 天)", sn, info.DaysRemaining)})
		case NginxCertStatusCritical, NginxCertStatusExpiringSoon:
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "warn", Category: "tls", Message: fmt.Sprintf("证书 %s 即将过期 (剩余 %d 天)", sn, info.DaysRemaining)})
		default:
			items = append(items, NginxPreflightItem{Name: "tls_secret:" + sn, Status: "pass", Category: "tls", Message: fmt.Sprintf("证书 %s 有效 (CN=%s, 剩余 %d 天)", sn, info.SubjectCN, info.DaysRemaining)})
		}
	}
	return items
}

func (s *NginxGatewayService) runSandboxNginxTest(
	ctx context.Context,
	client kubernetes.Interface,
	restConfig *rest.Config,
	cluster, ns, releaseName, nginxConf, defaultConf string,
) NginxPreflightItem {
	if strings.TrimSpace(nginxConf) == "" || strings.TrimSpace(defaultConf) == "" {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "warn", Category: "sandbox", Message: "渲染清单缺少 nginx.conf 或 default.conf，已跳过沙箱校验"}
	}
	if client == nil {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "warn", Category: "sandbox", Message: "集群客户端不可用，已跳过沙箱 nginx -t"}
	}
	podName, containerName := pickReadyNginxProxyPod(ctx, client, ns, releaseName)
	if podName == "" {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "warn", Category: "sandbox", Message: "未找到 Running 且 Ready 的 nginx-proxy Pod，已跳过沙箱 nginx -t"}
	}
	sandboxID := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	sandboxDir := "/tmp/kubea-test-" + sandboxID
	if err := validateSandboxConfDirectives("nginx.conf", nginxConf); err != nil {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "fail", Category: "sandbox", Message: err.Error()}
	}
	if err := validateSandboxConfDirectives("default.conf", defaultConf); err != nil {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "fail", Category: "sandbox", Message: err.Error()}
	}
	tarBytes, err := buildSandboxNginxTar(sandboxDir, nginxConf, defaultConf)
	if err != nil {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "fail", Category: "sandbox", Message: fmt.Sprintf("构造沙箱配置包失败: %v", err)}
	}
	cmd := []string{
		"sh", "-c",
		fmt.Sprintf("mkdir -p %s/conf.d && trap 'rm -rf %s' EXIT && tar -xf - -C %s && nginx -t -c %s/nginx.conf", sandboxDir, sandboxDir, sandboxDir, sandboxDir),
	}
	execCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var stdout, stderr string
	if s != nil && s.execHook != nil {
		stdout, stderr, err = s.execHook(execCtx, cluster, ns, podName, containerName, tarBytes, cmd)
	} else {
		if restConfig == nil {
			return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "warn", Category: "sandbox", Message: "缺少集群 RestConfig，已跳过 Pod 内 SPDY nginx -t"}
		}
		stdout, stderr, err = spdyExecTarAndRun(execCtx, client, restConfig, ns, podName, containerName, tarBytes, cmd)
	}
	combined := sanitizeSandboxExecOutput(sandboxDir, strings.TrimSpace(strings.TrimSpace(stderr)+"\n"+strings.TrimSpace(stdout)))
	if err != nil {
		if strings.Contains(combined, "nginx:") || strings.Contains(combined, "test failed") || strings.Contains(combined, "emerg") {
			return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "fail", Category: "sandbox", Message: combined}
		}
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "warn", Category: "sandbox", Message: fmt.Sprintf("Pod %s 沙箱执行不可用 (%v): %s", podName, err, combined)}
	}
	if strings.Contains(combined, "test is successful") || combined == "" {
		return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "pass", Category: "sandbox", Message: fmt.Sprintf("Pod %s 沙箱 nginx -t 校验通过", podName)}
	}
	return NginxPreflightItem{Name: "sandbox_nginx_test", Status: "pass", Category: "sandbox", Message: combined}
}

func pickReadyNginxProxyPod(ctx context.Context, client kubernetes.Interface, ns, releaseName string) (podName, containerName string) {
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	selectors := []string{
		labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": nginxProxyChartName, "app.kubernetes.io/instance": releaseName}).String(),
		labels.SelectorFromSet(labels.Set{"app.kubernetes.io/instance": releaseName}).String(),
	}
	for _, sel := range selectors {
		list, err := client.CoreV1().Pods(ns).List(pCtx, metav1.ListOptions{LabelSelector: sel})
		if err != nil || len(list.Items) == 0 {
			continue
		}
		for i := range list.Items {
			p := &list.Items[i]
			if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning || !isNginxGatewayPodReady(p) {
				continue
			}
			cName := "nginx"
			if len(p.Spec.Containers) > 0 {
				cName = p.Spec.Containers[0].Name
			}
			return p.Name, cName
		}
	}
	return "", ""
}

func isNginxGatewayPodReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func buildSandboxNginxTar(sandboxDir, nginxConf, defaultConf string) ([]byte, error) {
	if err := validateSandboxConfDirectives("nginx.conf", nginxConf); err != nil {
		return nil, err
	}
	if err := validateSandboxConfDirectives("default.conf", defaultConf); err != nil {
		return nil, err
	}
	dummyCertPEM, dummyKeyPEM, err := generateEphemeralDummyCertPair()
	if err != nil {
		return nil, err
	}
	rewrittenNginx := rewriteNginxConfForSandbox(sandboxDir, nginxConf)
	rewrittenDefault := rewriteServerConfForSandbox(sandboxDir, defaultConf)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	files := []struct {
		name string
		mode int64
		data []byte
	}{
		{"nginx.conf", 0o644, []byte(rewrittenNginx)},
		{"conf.d/default.conf", 0o644, []byte(rewrittenDefault)},
		{"dummy.crt", 0o644, dummyCertPEM},
		{"dummy.key", 0o600, dummyKeyPEM},
	}
	for _, f := range files {
		hdr := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data))}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func validateSandboxConfDirectives(fileName, content string) error {
	cleaned := stripNginxCommentsForValidation(content)
	stmts := strings.FieldsFunc(cleaned, func(r rune) bool { return r == ';' || r == '{' || r == '}' || r == '\n' })
	for _, rawStmt := range stmts {
		stmt := strings.TrimSpace(rawStmt)
		if stmt == "" {
			continue
		}
		fields := strings.Fields(stmt)
		if len(fields) == 0 {
			continue
		}
		dir := strings.ToLower(fields[0])
		switch {
		case dir == "load_module":
			if len(fields) < 2 || strings.Trim(fields[1], `"'`) != "modules/ngx_otel_module.so" {
				return fmt.Errorf("%w: 沙箱校验禁止加载自定义模块 %s (%s)", ErrBadRequest, stmt, fileName)
			}
		case dir == "js_import" || dir == "js_include" ||
			strings.HasPrefix(dir, "init_by_lua") || strings.HasPrefix(dir, "init_worker_by_lua") ||
			strings.HasPrefix(dir, "content_by_lua") || strings.HasPrefix(dir, "access_by_lua") ||
			strings.HasPrefix(dir, "rewrite_by_lua") || strings.HasPrefix(dir, "header_filter_by_lua") ||
			strings.HasPrefix(dir, "body_filter_by_lua") || strings.HasPrefix(dir, "log_by_lua") ||
			strings.HasPrefix(dir, "perl_") ||
			dir == "ssl_password_file" || dir == "ssl_session_ticket_key" ||
			dir == "ssl_client_certificate" || dir == "ssl_crl" || dir == "ssl_dhparam" ||
			dir == "auth_basic_user_file" ||
			strings.HasSuffix(dir, "_temp_path") || strings.HasSuffix(dir, "_cache_path"):
			return fmt.Errorf("%w: 沙箱校验拦截高危文件系统/脚本指令 %q (%s)", ErrBadRequest, dir, fileName)
		case dir == "include":
			if len(fields) < 2 {
				return fmt.Errorf("%w: 沙箱校验发现无效 include 指令 (%s)", ErrBadRequest, fileName)
			}
			incPath := strings.Trim(fields[1], `"'`)
			if !isAllowedSandboxIncludePath(incPath) {
				return fmt.Errorf("%w: 沙箱校验禁止 include 非白名单路径 %q (%s)", ErrBadRequest, incPath, fileName)
			}
		}
	}
	return nil
}

func stripNginxCommentsForValidation(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		inSingle, inDouble, escaped := false, false, false
		cutIdx := -1
		for i := 0; i < len(line); i++ {
			ch := line[i]
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' && (inSingle || inDouble) {
				escaped = true
				continue
			}
			if ch == '\'' && !inDouble {
				inSingle = !inSingle
			} else if ch == '"' && !inSingle {
				inDouble = !inDouble
			} else if ch == '#' && !inSingle && !inDouble {
				cutIdx = i
				break
			}
		}
		if cutIdx >= 0 {
			out = append(out, line[:cutIdx])
		} else {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func isAllowedSandboxIncludePath(p string) bool {
	if p == "" || strings.Contains(p, "..") {
		return false
	}
	return p == "/etc/nginx/mime.types" ||
		p == "mime.types" ||
		strings.HasPrefix(p, "/etc/nginx/conf.d/") ||
		strings.HasPrefix(p, "/etc/nginx/config/conf.d/")
}

func sanitizeSandboxExecOutput(sandboxDir, raw string) string {
	if len(raw) > maxSandboxOutputBytes {
		raw = raw[:maxSandboxOutputBytes] + "\n...[truncated]"
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if reSandboxPathToken.MatchString(line) && !strings.Contains(line, sandboxDir) {
			out = append(out, "[redacted: 沙箱外部路径输出已屏蔽]")
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func rewriteSandboxSSLAndLogs(sandboxDir, raw string) string {
	s := reSandboxSSLCert.ReplaceAllString(raw, "${1}${2}${3}"+sandboxDir+"/dummy.crt;")
	s = reSandboxSSLCertKey.ReplaceAllString(s, "${1}${2}${3}"+sandboxDir+"/dummy.key;")
	s = reSandboxSSLTrusted.ReplaceAllString(s, "${1}${2}${3}"+sandboxDir+"/dummy.crt;")
	s = reSandboxErrorLog.ReplaceAllString(s, "${1}${2}${3}"+sandboxDir+"/error.log warn;")
	s = reSandboxAccessLog.ReplaceAllString(s, "${1}${2}${3}off;")
	return s
}

func rewriteNginxConfForSandbox(sandboxDir, raw string) string {
	s := reSandboxConfInclude.ReplaceAllString(raw, "${1}${2}${3}"+sandboxDir+"/conf.d/${4};")
	s = reSandboxPid.ReplaceAllString(s, "${1}${2}${3}"+sandboxDir+"/nginx.pid;")
	return rewriteSandboxSSLAndLogs(sandboxDir, s)
}

func rewriteServerConfForSandbox(sandboxDir, raw string) string {
	return rewriteSandboxSSLAndLogs(sandboxDir, raw)
}

func generateEphemeralDummyCertPair() (certPEM, keyPEM []byte, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "kubea-sandbox-dummy.local"},
		NotBefore:    now.Add(-1 * time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"kubea-sandbox-dummy.local"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, nil
}

func spdyExecTarAndRun(
	ctx context.Context,
	client kubernetes.Interface,
	restConfig *rest.Config,
	namespace, podName, containerName string,
	tarPayload []byte,
	command []string,
) (string, string, error) {
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   command,
			Stdin:     true,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		return "", "", err
	}
	stdout, stderr := &limitedSandboxBuffer{limit: maxSandboxOutputBytes}, &limitedSandboxBuffer{limit: maxSandboxOutputBytes}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:  bytes.NewReader(tarPayload),
		Stdout: stdout,
		Stderr: stderr,
	})
	return stdout.String(), stderr.String(), err
}

type limitedSandboxBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedSandboxBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 || b.buf.Len() >= b.limit {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if len(p) > remain {
		_, _ = b.buf.Write(p[:remain])
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedSandboxBuffer) String() string {
	return b.buf.String()
}

func ensureSubMap(parent map[string]interface{}, key string) map[string]interface{} {
	if cur, ok := parent[key].(map[string]interface{}); ok && cur != nil {
		return cur
	}
	m := map[string]interface{}{}
	parent[key] = m
	return m
}

func readMapPath(m map[string]interface{}, keys ...string) map[string]interface{} {
	cur := m
	for _, k := range keys {
		if cur == nil {
			return map[string]interface{}{}
		}
		next, ok := cur[k].(map[string]interface{})
		if !ok || next == nil {
			return map[string]interface{}{}
		}
		cur = next
	}
	return cur
}

func readAnyPath(m map[string]interface{}, keys ...string) interface{} {
	var cur interface{} = m
	for _, k := range keys {
		cm, ok := cur.(map[string]interface{})
		if !ok || cm == nil {
			return nil
		}
		cur = cm[k]
	}
	return cur
}

func readStringPath(m map[string]interface{}, keys ...string) string { return anyToString(readAnyPath(m, keys...)) }
func readIntPath(m map[string]interface{}, keys ...string) int {
	switch n := readAnyPath(m, keys...).(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	}
	return 0
}
func readFloatPath(m map[string]interface{}, keys ...string) float64 {
	switch n := readAnyPath(m, keys...).(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	}
	return 0
}
func readBoolPath(m map[string]interface{}, defVal bool, keys ...string) bool {
	if b, ok := parseAnyBool(readAnyPath(m, keys...)); ok {
		return b
	}
	return defVal
}
func parseAnyBool(v interface{}) (bool, bool) {
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "on", "yes", "1":
			return true, true
		case "false", "off", "no", "0":
			return false, true
		}
	}
	return false, false
}
func readStringSlicePath(m map[string]interface{}, keys ...string) []string {
	switch s := readAnyPath(m, keys...).(type) {
	case []string:
		return append([]string{}, s...)
	case []interface{}:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str := anyToString(item); str != "" {
				out = append(out, str)
			}
		}
		return out
	case string:
		return strings.Fields(s)
	}
	return nil
}
func anyToString(v interface{}) string {
	switch s := v.(type) {
	case string:
		return s
	case int:
		return strconv.Itoa(s)
	case int64:
		return strconv.FormatInt(s, 10)
	case float64:
		if s == float64(int64(s)) {
			return strconv.FormatInt(int64(s), 10)
		}
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	}
	return ""
}
func formatStringOrSlice(v interface{}) string {
	switch t := v.(type) {
	case string:
		return t
	case []interface{}:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			if s := anyToString(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}
func formatSelectorString(v interface{}) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]interface{}:
		parts := make([]string, 0, len(t))
		for _, k := range sortedMapKeys(t) {
			parts = append(parts, fmt.Sprintf("%s=%s", k, anyToString(t[k])))
		}
		return strings.Join(parts, ",")
	}
	return ""
}
func encodeSelectorValue(s string, prevVal, defVal interface{}) interface{} {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	m := map[string]interface{}{}
	for _, part := range strings.Split(trimmed, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) != "" {
			m[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
		}
	}
	if defMap, ok := defVal.(map[string]interface{}); ok {
		for k := range defMap {
			if _, exists := m[k]; !exists {
				m[k] = nil
			}
		}
	}
	if prevMap, ok := prevVal.(map[string]interface{}); ok {
		for k := range prevMap {
			if _, exists := m[k]; !exists {
				m[k] = nil
			}
		}
	}
	return m
}
func sortedMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
