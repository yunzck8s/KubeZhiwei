package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/release"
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

const (
	nginxCertListTimeout = 10 * time.Second
	nginxCertOpTimeout   = 5 * time.Second
)

var (
	certManagerCertificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	certManagerIssuerGVR      = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "issuers"}
	certManagerClusterIssGVR  = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}

	// 测试注入钩子，生产直连 K8s / Helm（显式解包防止 *kubernetes.Clientset typed-nil 逃逸 nil 检查）
	nginxCertClientFn = func(cluster string) (kubernetes.Interface, error) {
		c, err := K8s.GetClient(cluster)
		if err != nil {
			return nil, fmt.Errorf("获取集群客户端失败: %w", err)
		}
		if c == nil {
			return nil, errors.New("获取集群客户端失败: client 不可用")
		}
		return c, nil
	}
	nginxCertDynamicFn = func(cluster string) (dynamic.Interface, meta.RESTMapper, error) { return Helm.GetDynamicAndMapper(cluster) }
	nginxCertReleasesFn = func(ctx context.Context, s *NginxGatewayService, cluster, namespace string) ([]*release.Release, error) {
		return s.listNginxProxyReleasesInNamespace(ctx, cluster, namespace)
	}
	nginxCertReloadDSFn = func(ctx context.Context, s *NginxGatewayService, cluster, namespace, releaseName, tlsFingerprint string) (string, error) {
		return s.reloadDaemonSetInternal(ctx, cluster, namespace, releaseName, tlsFingerprint)
	}
)

type certManagerCRMeta struct {
	Name, Namespace, SecretName, IssuerName, IssuerKind, RenewBefore, RenewalTime, ReadyMessage string
	Ready                                                                                       *bool
}

// ListCertificates 聚合 kubernetes.io/tls Secret 与 cert-manager Certificate CR，并关联站点绑定与待重载状态。
func (s *NginxGatewayService) ListCertificates(ctx context.Context, cluster, namespace, scope string, principal *store.Principal) (*NginxCertListResp, error) {
	scope = firstNonEmpty(strings.TrimSpace(scope), "namespace")
	if scope != "namespace" && scope != "all" {
		return nil, fmt.Errorf("%w: scope 仅支持 namespace 或 all", ErrBadRequest)
	}
	ns := strings.TrimSpace(namespace)
	var allowedNSSet map[string]bool
	if scope == "namespace" {
		if err := requireCertNamespacePerm(principal, cluster, ns, false, "helm.read"); err != nil {
			return nil, err
		}
	} else if principal != nil && !PrincipalAllNamespacesAllowed(principal, cluster, "helm.read") {
		allowed := PrincipalAllowedNamespaces(principal, cluster, "helm.read")
		if len(allowed) == 0 {
			return nil, fmt.Errorf("%w: 缺少任意命名空间的 helm.read 权限", ErrMarketForbidden)
		}
		allowedNSSet = make(map[string]bool, len(allowed))
		for _, item := range allowed {
			allowedNSSet[item] = true
		}
	}

	client, err := nginxCertClientFn(cluster)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	listNS := ns
	if scope == "all" {
		listNS = ""
	}
	lCtx, lCancel := context.WithTimeout(ctx, nginxCertListTimeout)
	secList, err := client.CoreV1().Secrets(listNS).List(lCtx, metav1.ListOptions{FieldSelector: "type=kubernetes.io/tls"})
	lCancel()
	if err != nil {
		return nil, fmt.Errorf("查询 TLS Secret 失败: %w", err)
	}
	cmInstalled, cmBySecret, err := listCertManagerCertificates(ctx, cluster, listNS)
	if err != nil {
		return nil, err
	}
	releases, _ := nginxCertReleasesFn(ctx, s, cluster, listNS)
	bindingsByKey, pendingByKey := collectCertBindingsAndPending(ctx, client, releases)

	byKey := make(map[string]*NginxCertSummary)
	for i := range secList.Items {
		sec := &secList.Items[i]
		if sec.Type != corev1.SecretTypeTLS || (allowedNSSet != nil && !allowedNSSet[sec.Namespace]) {
			continue
		}
		key := sec.Namespace + "/" + sec.Name
		item := buildCertSummaryFromSecret(cluster, sec, cmBySecret[key])
		if b := bindingsByKey[key]; len(b) > 0 {
			item.BoundSites = b
		}
		item.ReloadPending = pendingByKey[key]
		byKey[key] = item
	}
	for key, cr := range cmBySecret {
		if (allowedNSSet != nil && !allowedNSSet[cr.Namespace]) || byKey[key] != nil {
			continue
		}
		item := &NginxCertSummary{
			SecretName: cr.SecretName, Namespace: cr.Namespace, Cluster: cluster, Exists: false,
			Status: NginxCertStatusIssuing, BoundSites: make([]NginxCertSiteBinding, 0), ReloadPending: pendingByKey[key],
		}
		applyCertManagerMeta(item, cr)
		if b := bindingsByKey[key]; len(b) > 0 {
			item.BoundSites = b
		}
		byKey[key] = item
	}

	items := make([]NginxCertSummary, 0, len(byKey))
	for _, item := range byKey {
		items = append(items, *item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Namespace != items[j].Namespace {
			return items[i].Namespace < items[j].Namespace
		}
		return items[i].SecretName < items[j].SecretName
	})
	return &NginxCertListResp{Items: items, CertManagerInstalled: cmInstalled, Scope: scope, Total: len(items)}, nil
}

// ListCertIssuers 发现集群内 cert-manager ClusterIssuer 与当前命名空间 Issuer；CRD 缺失时优雅降级。
func (s *NginxGatewayService) ListCertIssuers(ctx context.Context, cluster, namespace string, principal *store.Principal) (*NginxCertIssuersResp, error) {
	ns := strings.TrimSpace(namespace)
	if err := requireCertNamespacePerm(principal, cluster, ns, false, "helm.read"); err != nil {
		return nil, err
	}
	dyn, installed, err := resolveCertManagerDynamic(ctx, cluster)
	if err != nil {
		return nil, err
	}
	resp := &NginxCertIssuersResp{CertManagerInstalled: installed, Items: make([]NginxCertIssuerOption, 0)}
	if !installed || dyn == nil {
		return resp, nil
	}
	cCtx, cCancel := context.WithTimeout(ctx, nginxCertListTimeout)
	list, lErr := dyn.Resource(certManagerClusterIssGVR).List(cCtx, metav1.ListOptions{})
	cCancel()
	if lErr == nil {
		for i := range list.Items {
			resp.Items = append(resp.Items, parseIssuerOption(&list.Items[i], "ClusterIssuer"))
		}
	} else if isCertManagerAbsentErr(lErr) {
		resp.CertManagerInstalled = false
		return resp, nil
	} else {
		return nil, fmt.Errorf("查询 ClusterIssuer 失败: %w", lErr)
	}
	iCtx, iCancel := context.WithTimeout(ctx, nginxCertListTimeout)
	nsList, nsErr := dyn.Resource(certManagerIssuerGVR).Namespace(ns).List(iCtx, metav1.ListOptions{})
	iCancel()
	if nsErr == nil {
		for i := range nsList.Items {
			resp.Items = append(resp.Items, parseIssuerOption(&nsList.Items[i], "Issuer"))
		}
	} else if !isCertManagerAbsentErr(nsErr) {
		return nil, fmt.Errorf("查询命名空间 Issuer 失败: %w", nsErr)
	}
	sort.Slice(resp.Items, func(i, j int) bool {
		if resp.Items[i].Kind != resp.Items[j].Kind {
			return resp.Items[i].Kind < resp.Items[j].Kind
		}
		return resp.Items[i].Name < resp.Items[j].Name
	})
	return resp, nil
}

// UpsertCertificate 创建或替换 TLS 证书（支持 upload / self_signed / cert_manager），并按需触发关联实例重载。
func (s *NginxGatewayService) UpsertCertificate(ctx context.Context, req NginxCertUpsertRequest) (*NginxCertUpsertResponse, error) {
	ns, secName, mode := strings.TrimSpace(req.Namespace), strings.TrimSpace(req.SecretName), strings.TrimSpace(req.Mode)
	if secName == "" {
		return nil, fmt.Errorf("%w: namespace 与 secret_name 不能为空", ErrBadRequest)
	}
	if err := validateDNS1123Subdomain("secret_name", secName); err != nil {
		return nil, err
	}
	if err := requireCertNamespacePerm(req.Principal, req.Cluster, ns, true, "secret.write"); err != nil {
		return nil, err
	}
	if req.ReloadAfter && (mode == NginxCertModeUpload || mode == NginxCertModeSelfSigned) {
		if !principalCanWriteNginxGateway(req.Principal, NormalizeClusterForRBAC(req.Cluster), ns, "helm.write", "workload.write") {
			return nil, fmt.Errorf("%w: 证书更新后自动重载 DaemonSet 需要命名空间 %s 的 helm.write 或 workload.write 权限", ErrMarketForbidden, ns)
		}
	}
	client, err := nginxCertClientFn(req.Cluster)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("获取集群客户端失败: client 不可用")
	}
	resp := &NginxCertUpsertResponse{SecretName: secName, Namespace: ns, Mode: mode, ReloadedReleases: make([]string, 0)}
	switch mode {
	case NginxCertModeUpload:
		certBytes, keyBytes := []byte(strings.TrimSpace(req.CertPEM)), []byte(strings.TrimSpace(req.KeyPEM))
		if len(certBytes) == 0 || len(keyBytes) == 0 {
			return nil, fmt.Errorf("%w: cert_pem 与 key_pem 不能为空", ErrBadRequest)
		}
		if _, err := parseX509CertChain(certBytes, time.Now().UTC()); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		if _, err := tls.X509KeyPair(certBytes, keyBytes); err != nil {
			return nil, fmt.Errorf("%w: 证书与私钥不匹配: %v", ErrBadRequest, err)
		}
		sec, err := upsertTLSSecret(ctx, client, ns, secName, certBytes, keyBytes, req.Principal)
		if err != nil {
			return nil, err
		}
		resp.Cert = buildCertSummaryFromSecret(req.Cluster, sec, nil)
	case NginxCertModeSelfSigned:
		ipList := req.IPSANs
		if len(ipList) == 0 {
			ipList = req.IPAddresses
		}
		certBytes, keyBytes, err := generateSelfSignedCertPEM(req.CommonName, req.DNSNames, ipList, req.ValidityDays)
		if err != nil {
			return nil, err
		}
		sec, err := upsertTLSSecret(ctx, client, ns, secName, certBytes, keyBytes, req.Principal)
		if err != nil {
			return nil, err
		}
		resp.Cert = buildCertSummaryFromSecret(req.Cluster, sec, nil)
	case NginxCertModeCertManager:
		cmName, err := upsertCertManagerCR(ctx, req, ns, secName)
		if err != nil {
			return nil, err
		}
		resp.CertManagerName = cmName
	default:
		return nil, fmt.Errorf("%w: 不支持的证书模式 %q", ErrBadRequest, mode)
	}

	if req.ReloadAfter && (mode == NginxCertModeUpload || mode == NginxCertModeSelfSigned) {
		releases, _ := nginxCertReleasesFn(ctx, s, req.Cluster, ns)
		for _, rel := range releases {
			activeBindings := CollectSiteCertBindings(rel.Namespace, rel.Name, extractSitesFromHelmRelease(rel), true)
			if _, ok := activeBindings[secName]; !ok {
				continue
			}
			fp, _, _ := ComputeBoundCertsFingerprint(ctx, client, ns, ExtractBoundSecretNames(activeBindings))
			if _, rErr := nginxCertReloadDSFn(ctx, s, req.Cluster, ns, rel.Name, fp); rErr != nil {
				resp.ReloadErrors = append(resp.ReloadErrors, fmt.Sprintf("%s: %v", rel.Name, rErr))
			} else {
				resp.ReloadedReleases = append(resp.ReloadedReleases, rel.Name)
			}
		}
	}
	return resp, nil
}

// RenewCertificate 手动触发 cert-manager Certificate 立即续签（Patch /status Issuing=True）。
func (s *NginxGatewayService) RenewCertificate(ctx context.Context, cluster, namespace, certName string, principal *store.Principal) error {
	ns, name := strings.TrimSpace(namespace), strings.TrimSpace(certName)
	if name == "" {
		return fmt.Errorf("%w: namespace 与 name 不能为空", ErrBadRequest)
	}
	if err := requireCertNamespacePerm(principal, cluster, ns, true, "secret.write"); err != nil {
		return err
	}
	dyn, installed, err := resolveCertManagerDynamic(ctx, cluster)
	if err != nil {
		return err
	}
	if !installed || dyn == nil {
		return fmt.Errorf("%w: 集群未安装 cert-manager.io/v1 Certificate CRD", ErrBadRequest)
	}
	gCtx, gCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	cur, err := dyn.Resource(certManagerCertificateGVR).Namespace(ns).Get(gCtx, name, metav1.GetOptions{})
	gCancel()
	if err != nil {
		return wrapCertK8sError("查询 Certificate", err)
	}
	if isSelfProtectedKubeaObject(cur) && !isCertSuperAdmin(principal) {
		return fmt.Errorf("%w: 禁止操作带 kubea 自保护标签的 Certificate", ErrMarketForbidden)
	}
	conds, _, _ := unstructured.NestedSlice(cur.Object, "status", "conditions")
	newCond := map[string]interface{}{
		"type": "Issuing", "status": "True", "reason": "ManuallyTriggered",
		"message": "Manually triggered issuance via KubeZhiwei", "lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
	}
	if gen := cur.GetGeneration(); gen > 0 {
		newCond["observedGeneration"] = gen
	}
	updated, replaced := make([]interface{}, 0, len(conds)+1), false
	for _, raw := range conds {
		if m, ok := raw.(map[string]interface{}); ok && m["type"] == "Issuing" {
			updated, replaced = append(updated, newCond), true
			continue
		}
		updated = append(updated, raw)
	}
	if !replaced {
		updated = append(updated, newCond)
	}
	patchDoc := map[string]interface{}{"status": map[string]interface{}{"conditions": updated}}
	if rv := cur.GetResourceVersion(); rv != "" {
		patchDoc["metadata"] = map[string]interface{}{"resourceVersion": rv}
	}
	patchPayload, err := json.Marshal(patchDoc)
	if err != nil {
		return err
	}
	pCtx, pCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	_, err = dyn.Resource(certManagerCertificateGVR).Namespace(ns).Patch(pCtx, name, types.MergePatchType, patchPayload, metav1.PatchOptions{}, "status")
	pCancel()
	if err != nil {
		return wrapCertK8sError("触发 Certificate 续签", err)
	}
	return nil
}

// DeleteCertificate 删除未绑定到任何 nginx-proxy 站点的 TLS Secret（可选优先删除关联 Certificate CR 防重签竞态）。
func (s *NginxGatewayService) DeleteCertificate(ctx context.Context, cluster, namespace, secretName string, deleteCR bool, principal *store.Principal) error {
	ns, secName := strings.TrimSpace(namespace), strings.TrimSpace(secretName)
	if secName == "" {
		return fmt.Errorf("%w: namespace 与 secret_name 不能为空", ErrBadRequest)
	}
	if err := requireCertNamespacePerm(principal, cluster, ns, true, "secret.write"); err != nil {
		return err
	}
	releases, err := nginxCertReleasesFn(ctx, s, cluster, ns)
	if err != nil {
		return err
	}
	var boundRefs []string
	for _, rel := range releases {
		for _, b := range CollectSiteCertBindings(rel.Namespace, rel.Name, extractSitesFromHelmRelease(rel), false)[secName] {
			boundRefs = append(boundRefs, b.ReleaseName+"/"+b.SiteName)
		}
	}
	if len(boundRefs) > 0 {
		sort.Strings(boundRefs)
		return fmt.Errorf("%w: 证书 %s 正被以下站点引用，无法删除: %s", ErrMarketConflict, secName, strings.Join(boundRefs, ", "))
	}
	client, err := nginxCertClientFn(cluster)
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("获取集群客户端失败: client 不可用")
	}

	gCtx, gCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	secObj, secGetErr := client.CoreV1().Secrets(ns).Get(gCtx, secName, metav1.GetOptions{})
	gCancel()
	if secGetErr == nil && secObj != nil {
		if secObj.Type != corev1.SecretTypeTLS {
			return fmt.Errorf("%w: Secret %s/%s 类型为 %s，仅允许通过证书管理删除 kubernetes.io/tls 证书", ErrBadRequest, ns, secName, secObj.Type)
		}
		if isProtectedKubeaLabels(secObj.Labels) && !isCertSuperAdmin(principal) {
			return fmt.Errorf("%w: 禁止删除带 kubea 自保护标签的平台证书 Secret", ErrMarketForbidden)
		}
	} else if secGetErr != nil && !apierrors.IsNotFound(secGetErr) {
		return wrapCertK8sError("读取 TLS Secret", secGetErr)
	}

	deletedCR := false
	var crErrs []error
	if deleteCR {
		dyn, installed, dErr := resolveCertManagerDynamic(ctx, cluster)
		if dErr != nil {
			crErrs = append(crErrs, dErr)
		} else if installed && dyn != nil {
			lCtx, lCancel := context.WithTimeout(ctx, nginxCertListTimeout)
			list, lErr := dyn.Resource(certManagerCertificateGVR).Namespace(ns).List(lCtx, metav1.ListOptions{})
			lCancel()
			if lErr != nil && !isCertManagerAbsentErr(lErr) {
				crErrs = append(crErrs, fmt.Errorf("列举 Certificate CR 失败: %w", lErr))
			} else if lErr == nil && list != nil {
				for i := range list.Items {
					item := &list.Items[i]
					if sn, _, _ := unstructured.NestedString(item.Object, "spec", "secretName"); sn == secName {
						if isSelfProtectedKubeaObject(item) && !isCertSuperAdmin(principal) {
							crErrs = append(crErrs, fmt.Errorf("%w: 禁止删除带 kubea 自保护标签的 Certificate CR %s", ErrMarketForbidden, item.GetName()))
							continue
						}
						dCtx, dCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
						err := dyn.Resource(certManagerCertificateGVR).Namespace(ns).Delete(dCtx, item.GetName(), metav1.DeleteOptions{})
						dCancel()
						if err == nil {
							deletedCR = true
						} else if !apierrors.IsNotFound(err) {
							crErrs = append(crErrs, wrapCertK8sError("删除 Certificate CR "+item.GetName(), err))
						}
					}
				}
			}
		}
	}
	if len(crErrs) > 0 {
		return errors.Join(crErrs...)
	}

	var delErr error
	if !apierrors.IsNotFound(secGetErr) {
		dCtx, dCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
		delErr = client.CoreV1().Secrets(ns).Delete(dCtx, secName, metav1.DeleteOptions{})
		dCancel()
		if delErr != nil && !apierrors.IsNotFound(delErr) {
			return wrapCertK8sError("删除 TLS Secret", delErr)
		}
	} else {
		delErr = secGetErr
	}
	if apierrors.IsNotFound(delErr) && !deletedCR {
		return fmt.Errorf("%w: Secret %s/%s 不存在", ErrMarketNotFound, ns, secName)
	}
	return nil
}

func isCertSuperAdmin(p *store.Principal) bool {
	return p != nil && (p.IsSuperAdmin || p.Breakglass)
}

func requireCertNamespacePerm(p *store.Principal, cluster, ns string, requireWriteAuth bool, perms ...string) error {
	if strings.TrimSpace(ns) == "" {
		return fmt.Errorf("%w: namespace 不能为空", ErrBadRequest)
	}
	if p == nil {
		if requireWriteAuth {
			return fmt.Errorf("%w: 未认证主体禁止执行证书写操作", ErrMarketForbidden)
		}
		return nil
	}
	for _, perm := range perms {
		if PrincipalHasNamespacePerm(p, cluster, ns, perm) {
			return nil
		}
	}
	return fmt.Errorf("%w: 缺少命名空间 %s 的 %s 权限", ErrMarketForbidden, ns, strings.Join(perms, " 或 "))
}

func wrapCertK8sError(op string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: %s失败: %v", ErrMarketNotFound, op, err)
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		return fmt.Errorf("%w: %s失败: %v", ErrMarketConflict, op, err)
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return fmt.Errorf("%w: %s失败: %v", ErrBadRequest, op, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w: %s失败: %v", ErrMarketForbidden, op, err)
	default:
		return fmt.Errorf("%s失败: %w", op, err)
	}
}

func upsertCertManagerCR(ctx context.Context, req NginxCertUpsertRequest, ns, secName string) (string, error) {
	issuerName, issuerKind := strings.TrimSpace(req.IssuerName), firstNonEmpty(strings.TrimSpace(req.IssuerKind), "ClusterIssuer")
	if issuerName == "" || (issuerKind != "ClusterIssuer" && issuerKind != "Issuer") {
		return "", fmt.Errorf("%w: issuer_name 必填且 issuer_kind 仅支持 ClusterIssuer 或 Issuer", ErrBadRequest)
	}
	certName := firstNonEmpty(strings.TrimSpace(req.CertManagerName), strings.TrimSpace(req.CertName), secName)
	if err := validateDNS1123Subdomain("cert_manager_name", certName); err != nil {
		return "", err
	}
	ipList := req.IPSANs
	if len(ipList) == 0 {
		ipList = req.IPAddresses
	}
	cleanIPSANs := normalizeUniqueStrings(ipList)
	for _, rawIP := range cleanIPSANs {
		if net.ParseIP(rawIP) == nil {
			return "", fmt.Errorf("%w: 非法 IP SAN: %s", ErrBadRequest, rawIP)
		}
	}
	cn, cleanDNS := strings.TrimSpace(req.CommonName), normalizeUniqueStrings(req.DNSNames)
	if cn == "" && len(cleanDNS) == 0 && len(cleanIPSANs) == 0 {
		return "", fmt.Errorf("%w: common_name、dns_names 或 ip_sans 至少填写一项", ErrBadRequest)
	}
	if dur := strings.TrimSpace(req.Duration); dur != "" {
		if d, dErr := time.ParseDuration(dur); dErr != nil || d <= 0 {
			return "", fmt.Errorf("%w: duration=%q 格式非法", ErrBadRequest, dur)
		}
	}
	if rb := strings.TrimSpace(req.RenewBefore); rb != "" {
		if d, dErr := time.ParseDuration(rb); dErr != nil || d <= 0 {
			return "", fmt.Errorf("%w: renew_before=%q 格式非法", ErrBadRequest, rb)
		}
	}

	dyn, installed, err := resolveCertManagerDynamic(ctx, req.Cluster)
	if err != nil {
		return "", err
	}
	if !installed || dyn == nil {
		return "", fmt.Errorf("%w: 集群未安装 cert-manager.io/v1 Certificate CRD", ErrBadRequest)
	}

	gCtx, gCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	cur, gErr := dyn.Resource(certManagerCertificateGVR).Namespace(ns).Get(gCtx, certName, metav1.GetOptions{})
	gCancel()
	if apierrors.IsNotFound(gErr) {
		spec := map[string]interface{}{
			"secretName": secName,
			"issuerRef":  map[string]interface{}{"name": issuerName, "kind": issuerKind, "group": "cert-manager.io"},
		}
		applyCertManagerManagedSpecFields(spec, cn, cleanDNS, cleanIPSANs, req.Duration, req.RenewBefore)
		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
			"metadata": map[string]interface{}{"name": certName, "namespace": ns}, "spec": spec,
		}}
		cCtx, cCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
		_, cErr := dyn.Resource(certManagerCertificateGVR).Namespace(ns).Create(cCtx, obj, metav1.CreateOptions{})
		cCancel()
		return certName, wrapCertK8sError("创建 Certificate CR", cErr)
	}
	if gErr != nil {
		return "", wrapCertK8sError("查询 Certificate CR", gErr)
	}
	if isSelfProtectedKubeaObject(cur) && !isCertSuperAdmin(req.Principal) {
		return "", fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的 Certificate CR", ErrMarketForbidden)
	}
	existingSpec, _ := cur.Object["spec"].(map[string]interface{})
	if existingSpec == nil {
		existingSpec = map[string]interface{}{}
	}
	existingSpec["secretName"] = secName
	existingSpec["issuerRef"] = map[string]interface{}{"name": issuerName, "kind": issuerKind, "group": "cert-manager.io"}
	applyCertManagerManagedSpecFields(existingSpec, cn, cleanDNS, cleanIPSANs, req.Duration, req.RenewBefore)
	cur.Object["spec"] = existingSpec
	uCtx, uCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	_, uErr := dyn.Resource(certManagerCertificateGVR).Namespace(ns).Update(uCtx, cur, metav1.UpdateOptions{})
	uCancel()
	return certName, wrapCertK8sError("更新 Certificate CR", uErr)
}

func applyCertManagerManagedSpecFields(spec map[string]interface{}, cn string, dns, ips []string, duration, renewBefore string) {
	if cn != "" {
		spec["commonName"] = cn
	} else {
		delete(spec, "commonName")
	}
	if len(dns) > 0 {
		spec["dnsNames"] = dns
	} else {
		delete(spec, "dnsNames")
	}
	if len(ips) > 0 {
		spec["ipAddresses"] = ips
	} else {
		delete(spec, "ipAddresses")
	}
	if dur := strings.TrimSpace(duration); dur != "" {
		spec["duration"] = dur
	} else {
		delete(spec, "duration")
	}
	if rb := strings.TrimSpace(renewBefore); rb != "" {
		spec["renewBefore"] = rb
	} else {
		delete(spec, "renewBefore")
	}
}

func upsertTLSSecret(ctx context.Context, client kubernetes.Interface, ns, name string, certPEM, keyPEM []byte, principal *store.Principal) (*corev1.Secret, error) {
	nowAnn := time.Now().UTC().Format(time.RFC3339)
	gCtx, gCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	cur, err := client.CoreV1().Secrets(ns).Get(gCtx, name, metav1.GetOptions{})
	gCancel()
	if apierrors.IsNotFound(err) {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: map[string]string{"kubea.io/cert-updated-at": nowAnn}},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM},
		}
		cCtx, cCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
		created, cErr := client.CoreV1().Secrets(ns).Create(cCtx, sec, metav1.CreateOptions{})
		cCancel()
		if cErr != nil {
			return nil, wrapCertK8sError("创建 TLS Secret", cErr)
		}
		return created, nil
	}
	if err != nil {
		return nil, wrapCertK8sError("读取 TLS Secret", err)
	}
	if cur.Type != corev1.SecretTypeTLS {
		return nil, fmt.Errorf("%w: Secret %s/%s 类型为 %s，禁止以 TLS 证书覆盖非 TLS Secret", ErrBadRequest, ns, name, cur.Type)
	}
	if cur.Immutable != nil && *cur.Immutable {
		return nil, fmt.Errorf("%w: Secret %s/%s 为 Immutable Secret，禁止原地替换", ErrBadRequest, ns, name)
	}
	if isProtectedKubeaLabels(cur.Labels) && !isCertSuperAdmin(principal) {
		return nil, fmt.Errorf("%w: 禁止修改带 kubea 自保护标签的平台证书 Secret", ErrMarketForbidden)
	}
	updated := cur.DeepCopy()
	if updated.Data == nil {
		updated.Data = make(map[string][]byte, 2)
	}
	updated.Data["tls.crt"], updated.Data["tls.key"] = certPEM, keyPEM
	if updated.Annotations == nil {
		updated.Annotations = make(map[string]string, 1)
	}
	updated.Annotations["kubea.io/cert-updated-at"] = nowAnn
	uCtx, uCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	saved, uErr := client.CoreV1().Secrets(ns).Update(uCtx, updated, metav1.UpdateOptions{})
	uCancel()
	if uErr != nil {
		return nil, wrapCertK8sError("更新 TLS Secret", uErr)
	}
	return saved, nil
}

// resolveCertManagerDynamic 探测集群 cert-manager.io/v1 Certificate CRD 是否可用，仅对明确不存在的错误静默降级。
func resolveCertManagerDynamic(ctx context.Context, cluster string) (dynamic.Interface, bool, error) {
	dyn, mapper, err := nginxCertDynamicFn(cluster)
	if err != nil || dyn == nil {
		return nil, false, err
	}
	if mapper != nil {
		_, mErr := mapper.RESTMapping(schema.GroupKind{Group: "cert-manager.io", Kind: "Certificate"}, "v1")
		if mErr == nil {
			return dyn, true, nil
		}
		if isCertManagerAbsentErr(mErr) {
			return dyn, false, nil
		}
		return dyn, false, mErr
	}
	lCtx, lCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	_, lErr := dyn.Resource(certManagerCertificateGVR).List(lCtx, metav1.ListOptions{Limit: 1})
	lCancel()
	if lErr != nil {
		if isCertManagerAbsentErr(lErr) {
			return dyn, false, nil
		}
		return dyn, false, lErr
	}
	return dyn, true, nil
}

func isCertManagerAbsentErr(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "could not find the requested resource") || strings.Contains(msg, "no matches for kind") || strings.Contains(msg, "the server could not find")
}

func listCertManagerCertificates(ctx context.Context, cluster, namespace string) (bool, map[string]*certManagerCRMeta, error) {
	out := make(map[string]*certManagerCRMeta)
	dyn, installed, err := resolveCertManagerDynamic(ctx, cluster)
	if err != nil || !installed || dyn == nil {
		return false, out, err
	}
	lCtx, lCancel := context.WithTimeout(ctx, nginxCertListTimeout)
	var list *unstructured.UnstructuredList
	if strings.TrimSpace(namespace) == "" {
		list, err = dyn.Resource(certManagerCertificateGVR).List(lCtx, metav1.ListOptions{})
	} else {
		list, err = dyn.Resource(certManagerCertificateGVR).Namespace(namespace).List(lCtx, metav1.ListOptions{})
	}
	lCancel()
	if err != nil {
		if isCertManagerAbsentErr(err) {
			return false, out, nil
		}
		return true, out, fmt.Errorf("查询 Certificate CR 失败: %w", err)
	}
	for i := range list.Items {
		m := parseCertManagerCR(&list.Items[i])
		if m.SecretName != "" {
			out[m.Namespace+"/"+m.SecretName] = m
		}
	}
	return true, out, nil
}

func parseCertManagerCR(obj *unstructured.Unstructured) *certManagerCRMeta {
	sn, _, _ := unstructured.NestedString(obj.Object, "spec", "secretName")
	in, _, _ := unstructured.NestedString(obj.Object, "spec", "issuerRef", "name")
	ik, _, _ := unstructured.NestedString(obj.Object, "spec", "issuerRef", "kind")
	rb, _, _ := unstructured.NestedString(obj.Object, "spec", "renewBefore")
	rt, _, _ := unstructured.NestedString(obj.Object, "status", "renewalTime")
	readyPtr, readyMsg := extractConditionReady(obj.Object)
	return &certManagerCRMeta{
		Name: obj.GetName(), Namespace: obj.GetNamespace(), SecretName: strings.TrimSpace(sn),
		IssuerName: strings.TrimSpace(in), IssuerKind: strings.TrimSpace(ik),
		RenewBefore: strings.TrimSpace(rb), RenewalTime: strings.TrimSpace(rt), Ready: readyPtr, ReadyMessage: readyMsg,
	}
}

func extractConditionReady(obj map[string]interface{}) (*bool, string) {
	conds, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	for _, raw := range conds {
		if m, ok := raw.(map[string]interface{}); ok && m["type"] == "Ready" {
			val := strings.EqualFold(fmt.Sprint(m["status"]), "True")
			return &val, strings.TrimSpace(fmt.Sprint(m["message"]))
		}
	}
	return nil, ""
}

func parseIssuerOption(obj *unstructured.Unstructured, kind string) NginxCertIssuerOption {
	readyPtr, msg := extractConditionReady(obj.Object)
	issuerType := ""
	if specMap, ok, _ := unstructured.NestedMap(obj.Object, "spec"); ok {
		for k := range specMap {
			issuerType = k
			break
		}
	}
	return NginxCertIssuerOption{
		Name: obj.GetName(), Kind: kind, Namespace: obj.GetNamespace(),
		Ready: readyPtr != nil && *readyPtr, Message: msg, IssuerType: issuerType,
	}
}

func applyCertManagerMeta(item *NginxCertSummary, cr *certManagerCRMeta) {
	if cr == nil {
		return
	}
	item.Source, item.AutoRenew = "cert_manager", true
	item.CertManagerName, item.IssuerName, item.IssuerKind = cr.Name, cr.IssuerName, cr.IssuerKind
	item.RenewBefore, item.RenewalTime, item.Ready, item.ReadyMessage = cr.RenewBefore, cr.RenewalTime, cr.Ready, cr.ReadyMessage
}

func buildCertSummaryFromSecret(cluster string, sec *corev1.Secret, cr *certManagerCRMeta) *NginxCertSummary {
	info, valErr := ValidateTLSSecretPair(sec)
	status, valMsg := NginxCertStatusInvalid, ""
	if valErr != nil {
		valMsg = valErr.Error()
		if info != nil {
			info.Status = NginxCertStatusInvalid
		}
	} else if info != nil {
		status = info.Status
	}
	updatedAt := ""
	if ts := secretLatestUpdatedTime(sec); !ts.IsZero() {
		updatedAt = ts.UTC().Format(time.RFC3339)
	}
	item := &NginxCertSummary{
		SecretName: sec.Name, Namespace: sec.Namespace, Cluster: cluster, Exists: true, Source: "manual",
		X509: info, Status: status, BoundSites: make([]NginxCertSiteBinding, 0), UpdatedAt: updatedAt, ValidationError: valMsg,
	}
	applyCertManagerMeta(item, cr)
	return item
}
