package service

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// ValidateTLSSecretPair 校验 Secret 中 tls.crt 与 tls.key 配对及证书链有效性（绝不返回或记录私钥）。
func ValidateTLSSecretPair(sec *corev1.Secret) (*NginxCertX509Info, error) {
	if sec == nil {
		return nil, errors.New("TLS Secret 不能为空")
	}
	certPEM, keyPEM := sec.Data["tls.crt"], sec.Data["tls.key"]
	if len(bytes.TrimSpace(certPEM)) == 0 {
		return nil, fmt.Errorf("Secret %s 缺少 tls.crt", sec.Name)
	}
	info, parseErr := parseX509CertChain(certPEM, time.Now().UTC())
	if parseErr != nil {
		return nil, parseErr
	}
	if len(bytes.TrimSpace(keyPEM)) == 0 {
		return info, fmt.Errorf("Secret %s 缺少 tls.key", sec.Name)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return info, fmt.Errorf("Secret %s 证书与私钥不匹配或格式无效: %w", sec.Name, err)
	}
	return info, nil
}

func parseX509CertChain(certPEM []byte, now time.Time) (*NginxCertX509Info, error) {
	var certs []*x509.Certificate
	for rest := certPEM; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("解析 X.509 证书失败: %w", err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("未找到有效的 CERTIFICATE PEM 块")
	}
	leaf := certs[0]
	dnsNames := make([]string, len(leaf.DNSNames))
	copy(dnsNames, leaf.DNSNames)
	ipSANs := make([]string, 0, len(leaf.IPAddresses))
	for _, ip := range leaf.IPAddresses {
		ipSANs = append(ipSANs, ip.String())
	}
	issuerOrg := make([]string, len(leaf.Issuer.Organization))
	copy(issuerOrg, leaf.Issuer.Organization)
	fpSum := sha256.Sum256(leaf.Raw)
	keyAlg, keyBits := extractCertPublicKeyInfo(leaf)
	status, days := classifyCertStatus(leaf.NotBefore, leaf.NotAfter, now)
	return &NginxCertX509Info{
		SubjectCN: leaf.Subject.CommonName, DNSNames: dnsNames, IPSANs: ipSANs,
		IssuerCN: leaf.Issuer.CommonName, IssuerOrg: issuerOrg,
		SerialNumber: strings.ToUpper(leaf.SerialNumber.Text(16)), SHA256Fingerprint: strings.ToUpper(hex.EncodeToString(fpSum[:])),
		KeyAlgorithm: keyAlg, KeyBits: keyBits,
		NotBefore: leaf.NotBefore.UTC().Format(time.RFC3339), NotAfter: leaf.NotAfter.UTC().Format(time.RFC3339),
		DaysRemaining: days, Status: status, ChainLength: len(certs),
		IsSelfSigned: leaf.Issuer.String() == leaf.Subject.String() && leaf.CheckSignatureFrom(leaf) == nil,
	}, nil
}

func classifyCertStatus(notBefore, notAfter, now time.Time) (string, int) {
	days := int(math.Floor(notAfter.Sub(now).Hours() / 24))
	switch {
	case now.After(notAfter):
		return NginxCertStatusExpired, days
	case now.Before(notBefore):
		return NginxCertStatusInvalid, days
	case notAfter.Sub(now) <= 7*24*time.Hour:
		return NginxCertStatusCritical, days
	case notAfter.Sub(now) <= 30*24*time.Hour:
		return NginxCertStatusExpiringSoon, days
	default:
		return NginxCertStatusValid, days
	}
}

func extractCertPublicKeyInfo(cert *x509.Certificate) (string, int) {
	switch pub := cert.PublicKey.(type) {
	case *rsa.PublicKey:
		return "RSA", pub.N.BitLen()
	case *ecdsa.PublicKey:
		return "ECDSA", pub.Curve.Params().BitSize
	case ed25519.PublicKey:
		return "Ed25519", 256
	default:
		return cert.PublicKeyAlgorithm.String(), 0
	}
}

// ComputeBoundCertsFingerprint 计算一组绑定 TLS Secret 的确定性聚合 SHA-256 指纹与最近更新时间。
func ComputeBoundCertsFingerprint(ctx context.Context, client kubernetes.Interface, namespace string, secretNames []string) (string, time.Time, error) {
	names := normalizeUniqueStrings(secretNames)
	if len(names) == 0 {
		return "", time.Time{}, nil
	}
	if client == nil {
		return "", time.Time{}, errors.New("k8s client 不可用")
	}
	h := sha256.New()
	var latest time.Time
	gCtx, cancel := context.WithTimeout(ctx, nginxCertListTimeout)
	defer cancel()
	for _, name := range names {
		sec, err := client.CoreV1().Secrets(namespace).Get(gCtx, name, metav1.GetOptions{})
		if err != nil {
			return "", time.Time{}, err
		}
		fmt.Fprintf(h, "%s:%x:%x\n", name, sha256.Sum256(sec.Data["tls.crt"]), sha256.Sum256(sec.Data["tls.key"]))
		if ts := secretLatestUpdatedTime(sec); ts.After(latest) {
			latest = ts
		}
	}
	return hex.EncodeToString(h.Sum(nil)), latest, nil
}

// EvaluateTLSSyncStatus 评估指定 nginx-proxy 实例的关联证书指纹与 DaemonSet 运行态是否一致。
func EvaluateTLSSyncStatus(ctx context.Context, client kubernetes.Interface, namespace, releaseName string, boundSecrets []string) NginxTLSSyncStatus {
	ds, _ := findNginxProxyDaemonSet(ctx, client, namespace, releaseName)
	return EvaluateTLSSyncStatusWithDS(ctx, client, namespace, releaseName, boundSecrets, ds)
}

// EvaluateTLSSyncStatusWithDS 复用已查询的 DaemonSet 对象评估 TLS 证书指纹同步状态，避免重复 API 查询。
func EvaluateTLSSyncStatusWithDS(ctx context.Context, client kubernetes.Interface, namespace, releaseName string, boundSecrets []string, ds *appsv1.DaemonSet) NginxTLSSyncStatus {
	names := normalizeUniqueStrings(boundSecrets)
	autoReload, observedFP := true, ""
	if ds != nil {
		if ds.Annotations != nil {
			autoReload = ds.Annotations[NginxTLSAutoReloadAnnotation] != "false"
			observedFP = strings.TrimSpace(ds.Annotations[NginxTLSObservedFingerprintAnnotation])
		}
		if observedFP == "" && ds.Spec.Template.Annotations != nil {
			observedFP = strings.TrimSpace(ds.Spec.Template.Annotations[NginxTLSFingerprintAnnotation])
		}
	}
	if len(names) == 0 {
		return NginxTLSSyncStatus{InSync: true, AutoReloadEnabled: autoReload, ObservedFingerprint: observedFP, PendingSecrets: []string{}}
	}
	currentFP, latestUpdatedAt, err := ComputeBoundCertsFingerprint(ctx, client, namespace, names)
	if err != nil {
		return NginxTLSSyncStatus{InSync: false, AutoReloadEnabled: autoReload, ObservedFingerprint: observedFP, PendingSecrets: []string{}, Message: err.Error()}
	}
	if observedFP != "" {
		inSync := observedFP == currentFP
		pending, msg := []string{}, ""
		if !inSync {
			pending, msg = names, "TLS 证书指纹已变更，需滚动重启 DaemonSet 加载新证书"
		}
		return NginxTLSSyncStatus{
			InSync: inSync, ReloadPending: !inSync, AutoReloadEnabled: autoReload,
			ObservedFingerprint: observedFP, CurrentFingerprint: currentFP, PendingSecrets: pending, Message: msg,
		}
	}
	if oldest, ok := findOldestRunningPodStartTime(ctx, client, namespace, releaseName, ds); ok && !latestUpdatedAt.IsZero() && latestUpdatedAt.After(oldest.Add(30*time.Second)) {
		return NginxTLSSyncStatus{
			InSync: false, ReloadPending: true, AutoReloadEnabled: autoReload, CurrentFingerprint: currentFP,
			PendingSecrets: names, Message: "检测到证书更新晚于运行中 Pod 启动时间，需滚动重启 DaemonSet 生效",
		}
	}
	return NginxTLSSyncStatus{InSync: true, AutoReloadEnabled: autoReload, CurrentFingerprint: currentFP, PendingSecrets: []string{}}
}

func generateSelfSignedCertPEM(commonName string, dnsNames, ipSANs []string, validityDays int) ([]byte, []byte, error) {
	if validityDays <= 0 {
		validityDays = 365
	} else if validityDays > 3650 {
		validityDays = 3650
	}
	cn, cleanDNS := strings.TrimSpace(commonName), normalizeUniqueStrings(dnsNames)
	var ips []net.IP
	for _, raw := range normalizeUniqueStrings(ipSANs) {
		ip := net.ParseIP(raw)
		if ip == nil {
			return nil, nil, fmt.Errorf("%w: 非法 IP SAN: %s", ErrBadRequest, raw)
		}
		ips = append(ips, ip)
	}
	if cn == "" && len(cleanDNS) > 0 {
		cn = cleanDNS[0]
	} else if cn == "" && len(ips) > 0 {
		cn = ips[0].String()
	}
	if cn == "" {
		return nil, nil, fmt.Errorf("%w: common_name、dns_names 或 ip_sans 至少填写一项", ErrBadRequest)
	}
	if len(cleanDNS) == 0 && len(ips) == 0 {
		if ip := net.ParseIP(cn); ip != nil {
			ips = append(ips, ip)
		} else {
			cleanDNS = append(cleanDNS, cn)
		}
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("生成 ECDSA P-256 密钥失败: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn, Organization: []string{"KubeZhiwei Self-Signed"}},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(time.Duration(validityDays) * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: cleanDNS, IPAddresses: ips,
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, fmt.Errorf("签发自签名证书失败: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

func collectCertBindingsAndPending(ctx context.Context, client kubernetes.Interface, releases []*release.Release) (map[string][]NginxCertSiteBinding, map[string]bool) {
	bindingsByKey, pendingByKey := make(map[string][]NginxCertSiteBinding), make(map[string]bool)
	for _, rel := range releases {
		if rel == nil {
			continue
		}
		sites := extractSitesFromHelmRelease(rel)
		for secName, list := range CollectSiteCertBindings(rel.Namespace, rel.Name, sites, false) {
			bindingsByKey[rel.Namespace+"/"+secName] = append(bindingsByKey[rel.Namespace+"/"+secName], list...)
		}
		activeSecrets := ExtractBoundSecretNames(CollectSiteCertBindings(rel.Namespace, rel.Name, sites, true))
		if len(activeSecrets) > 0 && EvaluateTLSSyncStatus(ctx, client, rel.Namespace, rel.Name, activeSecrets).ReloadPending {
			for _, secName := range activeSecrets {
				pendingByKey[rel.Namespace+"/"+secName] = true
			}
		}
	}
	return bindingsByKey, pendingByKey
}

func extractSitesFromHelmRelease(rel *release.Release) []NginxSiteConfig {
	if rel == nil {
		return nil
	}
	var defaults map[string]interface{}
	if rel.Chart != nil {
		defaults = rel.Chart.Values
	}
	return DecodeNginxGatewayConfig(CoalesceHelmValues(defaults, rel.Config)).Sites
}

func findOldestRunningPodStartTime(ctx context.Context, client kubernetes.Interface, namespace, releaseName string, ds *appsv1.DaemonSet) (time.Time, bool) {
	if client == nil {
		return time.Time{}, false
	}
	selector := labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": nginxProxyChartName, "app.kubernetes.io/instance": releaseName}).String()
	if ds != nil && ds.Spec.Selector != nil && len(ds.Spec.Selector.MatchLabels) > 0 {
		selector = metav1.FormatLabelSelector(ds.Spec.Selector)
	}
	lCtx, lCancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	pods, err := client.CoreV1().Pods(namespace).List(lCtx, metav1.ListOptions{LabelSelector: selector})
	lCancel()
	if err != nil {
		return time.Time{}, false
	}
	var oldest time.Time
	found := false
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == corev1.PodRunning && p.Status.StartTime != nil {
			if !found || p.Status.StartTime.Time.Before(oldest) {
				oldest, found = p.Status.StartTime.Time, true
			}
		}
	}
	return oldest, found
}

func secretLatestUpdatedTime(sec *corev1.Secret) time.Time {
	if sec == nil {
		return time.Time{}
	}
	latest := sec.CreationTimestamp.Time
	for _, mf := range sec.ManagedFields {
		if mf.Time != nil && mf.Time.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	if sec.Annotations != nil {
		if raw := strings.TrimSpace(sec.Annotations["kubea.io/cert-updated-at"]); raw != "" {
			if t, err := time.Parse(time.RFC3339, raw); err == nil && t.After(latest) {
				latest = t
			}
		}
	}
	return latest
}

func normalizeUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; !ok {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	sort.Strings(out)
	return out
}
