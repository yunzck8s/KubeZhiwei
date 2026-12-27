package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func genTestCertAndKey(t *testing.T, cn string, dnsNames []string, ipStrs []string, notBefore, notAfter time.Time, useRSA bool) ([]byte, []byte) {
	t.Helper()
	var ips []net.IP
	for _, s := range ipStrs {
		ips = append(ips, net.ParseIP(s))
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"Test Org"}},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	if useRSA {
		priv, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("rsa key: %v", err)
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
		if err != nil {
			t.Fatalf("create rsa cert: %v", err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa key: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create ecdsa cert: %v", err)
	}
	kder, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal ec key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

func makeNginxProxyRelease(ns, relName string, sites map[string]interface{}) *release.Release {
	return &release.Release{
		Name:      relName,
		Namespace: ns,
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{Name: nginxProxyChartName, Version: "0.5.1"},
			Values:   map[string]interface{}{"sites": sites},
		},
		Config: map[string]interface{}{},
	}
}

func newCertManagerFakeDyn(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		certManagerCertificateGVR: "CertificateList",
		certManagerIssuerGVR:      "IssuerList",
		certManagerClusterIssGVR:  "ClusterIssuerList",
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, objects...)
}

func withNginxCertHooks(
	t *testing.T,
	client kubernetes.Interface,
	dyn dynamic.Interface,
	dynInstalled bool,
	releases []*release.Release,
	reloadFn func(ctx context.Context, s *NginxGatewayService, cluster, namespace, releaseName, tlsFingerprint string) (string, error),
) {
	t.Helper()
	origClient := nginxCertClientFn
	origDyn := nginxCertDynamicFn
	origRel := nginxCertReleasesFn
	origReload := nginxCertReloadDSFn
	t.Cleanup(func() {
		nginxCertClientFn = origClient
		nginxCertDynamicFn = origDyn
		nginxCertReleasesFn = origRel
		nginxCertReloadDSFn = origReload
	})
	nginxCertClientFn = func(cluster string) (kubernetes.Interface, error) {
		return client, nil
	}
	nginxCertDynamicFn = func(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
		if !dynInstalled {
			return nil, nil, nil
		}
		return dyn, nil, nil
	}
	nginxCertReleasesFn = func(ctx context.Context, s *NginxGatewayService, cluster, namespace string) ([]*release.Release, error) {
		if namespace == "" {
			return releases, nil
		}
		var out []*release.Release
		for _, r := range releases {
			if r.Namespace == namespace {
				out = append(out, r)
			}
		}
		return out, nil
	}
	if reloadFn != nil {
		nginxCertReloadDSFn = reloadFn
	}
}

func TestNginxGatewayCerts_X509ParsingExpiryTiersAndKeyMismatch(t *testing.T) {
	now := time.Now().UTC()

	// Multi-cert chain (leaf RSA 2048 + intermediate) -> valid (>30d)
	leafCRT, leafKey := genTestCertAndKey(t, "api.example.com", []string{"api.example.com", "*.example.com"}, []string{"10.0.0.5"}, now.Add(-time.Hour), now.Add(90*24*time.Hour), true)
	interCRT, _ := genTestCertAndKey(t, "Intermediate CA", nil, nil, now.Add(-time.Hour), now.Add(365*24*time.Hour), false)
	chainCRT := append(append([]byte{}, leafCRT...), interCRT...)

	info, err := ValidateTLSSecretPair(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "api-tls", Namespace: "prod"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": chainCRT, "tls.key": leafKey},
	})
	if err != nil {
		t.Fatalf("ValidateTLSSecretPair valid chain: %v", err)
	}
	if info.SubjectCN != "api.example.com" || info.ChainLength != 2 || info.KeyAlgorithm != "RSA" || info.KeyBits != 2048 || info.Status != NginxCertStatusValid {
		t.Fatalf("unexpected x509 info: %+v", info)
	}
	if len(info.DNSNames) != 2 || len(info.IPSANs) != 1 || info.IPSANs[0] != "10.0.0.5" || info.SHA256Fingerprint == "" {
		t.Fatalf("unexpected SAN/fingerprint: %+v", info)
	}

	// Expiry tiers: expiring_soon (<=30d), critical (<=7d), expired, not-yet-valid (invalid)
	cases := []struct {
		name      string
		notBefore time.Time
		notAfter  time.Time
		want      string
	}{
		{"expiring_soon", now.Add(-time.Hour), now.Add(20 * 24 * time.Hour), NginxCertStatusExpiringSoon},
		{"critical", now.Add(-time.Hour), now.Add(5 * 24 * time.Hour), NginxCertStatusCritical},
		{"expired", now.Add(-48 * time.Hour), now.Add(-2 * time.Hour), NginxCertStatusExpired},
		{"not_yet_valid", now.Add(24 * time.Hour), now.Add(60 * 24 * time.Hour), NginxCertStatusInvalid},
	}
	for _, tc := range cases {
		crt, key := genTestCertAndKey(t, tc.name+".example.com", []string{tc.name + ".example.com"}, nil, tc.notBefore, tc.notAfter, false)
		got, err := ValidateTLSSecretPair(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: "prod"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{"tls.crt": crt, "tls.key": key},
		})
		if err != nil {
			t.Fatalf("%s ValidateTLSSecretPair: %v", tc.name, err)
		}
		if got.Status != tc.want {
			t.Fatalf("%s: want status=%s, got=%s (days=%d)", tc.name, tc.want, got.Status, got.DaysRemaining)
		}
	}

	// Mismatched key pair rejection
	_, otherKey := genTestCertAndKey(t, "other.example.com", nil, nil, now.Add(-time.Hour), now.Add(30*24*time.Hour), false)
	parsedInfo, mismatchErr := ValidateTLSSecretPair(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mismatch", Namespace: "prod"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": leafCRT, "tls.key": otherKey},
	})
	if mismatchErr == nil || parsedInfo == nil {
		t.Fatalf("expected mismatch error with x509 info, got info=%v err=%v", parsedInfo, mismatchErr)
	}
	if strings.Contains(mismatchErr.Error(), "PRIVATE KEY") {
		t.Fatalf("error message must never leak private key: %v", mismatchErr)
	}
}

func TestNginxGatewayCerts_ListMergeCertManagerAndNoKeyLeak(t *testing.T) {
	now := time.Now().UTC()
	crtA, keyA := genTestCertAndKey(t, "a.example.com", []string{"a.example.com"}, nil, now.Add(-time.Hour), now.Add(90*24*time.Hour), false)
	crtB, keyB := genTestCertAndKey(t, "b.example.com", []string{"b.example.com"}, nil, now.Add(-time.Hour), now.Add(90*24*time.Hour), false)

	cs := k8sfake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "cm-sec", Namespace: "gw"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{"tls.crt": crtA, "tls.key": keyA},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "manual-sec", Namespace: "other"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{"tls.crt": crtB, "tls.key": keyB},
		},
	)
	cmCertReady := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]interface{}{"name": "cm-cert", "namespace": "gw"},
		"spec": map[string]interface{}{
			"secretName": "cm-sec", "renewBefore": "360h",
			"issuerRef": map[string]interface{}{"name": "le-prod", "kind": "ClusterIssuer"},
		},
		"status": map[string]interface{}{
			"renewalTime": now.Add(60 * 24 * time.Hour).Format(time.RFC3339),
			"conditions": []interface{}{
				map[string]interface{}{"type": "Ready", "status": "True", "message": "Certificate is up to date"},
			},
		},
	}}
	cmCertIssuing := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]interface{}{"name": "issuing-cert", "namespace": "gw"},
		"spec": map[string]interface{}{
			"secretName": "pending-sec",
			"issuerRef":  map[string]interface{}{"name": "le-prod", "kind": "ClusterIssuer"},
		},
		"status": map[string]interface{}{
			"conditions": []interface{}{
				map[string]interface{}{"type": "Ready", "status": "False", "message": "Issuing certificate"},
			},
		},
	}}
	ci := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "ClusterIssuer",
		"metadata": map[string]interface{}{"name": "le-prod"},
		"spec":     map[string]interface{}{"acme": map[string]interface{}{}},
		"status":   map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "Ready", "status": "True", "message": "Registered"}}},
	}}
	dyn := newCertManagerFakeDyn(cmCertReady, cmCertIssuing, ci)
	rel := makeNginxProxyRelease("gw", "edge-gw", map[string]interface{}{
		"portal": map[string]interface{}{
			"enabled": true,
			"https":   map[string]interface{}{"enabled": true, "port": 443, "secretName": "cm-sec"},
		},
	})

	withNginxCertHooks(t, cs, dyn, true, []*release.Release{rel}, nil)
	svc := NewNginxGatewayService()

	// 1) Namespace scope
	resp, err := svc.ListCertificates(context.Background(), "TST-1", "gw", "namespace", nil)
	if err != nil {
		t.Fatalf("ListCertificates namespace: %v", err)
	}
	if !resp.CertManagerInstalled || resp.Total != 2 {
		t.Fatalf("want CertManagerInstalled=true Total=2, got %+v", resp)
	}
	var gotCM, gotIssuing *NginxCertSummary
	for i := range resp.Items {
		if resp.Items[i].SecretName == "cm-sec" {
			gotCM = &resp.Items[i]
		} else if resp.Items[i].SecretName == "pending-sec" {
			gotIssuing = &resp.Items[i]
		}
	}
	if gotCM == nil || !gotCM.AutoRenew || gotCM.CertManagerName != "cm-cert" || gotCM.IssuerName != "le-prod" || len(gotCM.BoundSites) != 1 || gotCM.BoundSites[0].SiteName != "portal" {
		t.Fatalf("unexpected cert-manager merged summary: %+v", gotCM)
	}
	if gotIssuing == nil || gotIssuing.Exists || gotIssuing.Status != NginxCertStatusIssuing || !gotIssuing.AutoRenew {
		t.Fatalf("unexpected issuing CR summary: %+v", gotIssuing)
	}

	// Private key must NEVER appear in JSON serialization
	rawJSON, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	jsonText := string(rawJSON)
	for _, forbidden := range []string{"PRIVATE KEY", "tls.key", "key_pem", string(keyA), string(keyB)} {
		if strings.Contains(jsonText, forbidden) {
			t.Fatalf("response JSON leaked %q", forbidden)
		}
	}

	// 2) Scope "all" RBAC filter: principal with only "gw" helm.read cannot see "other/manual-sec"
	scopedPrincipal := makeServiceTestPrincipal("u-gw", "gw-reader", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"gw": {"helm.read"}}},
	})
	allResp, err := svc.ListCertificates(context.Background(), "TST-1", "", "all", scopedPrincipal)
	if err != nil {
		t.Fatalf("ListCertificates all scoped: %v", err)
	}
	for _, item := range allResp.Items {
		if item.Namespace == "other" {
			t.Fatalf("RBAC leak: principal should not see namespace 'other': %+v", item)
		}
	}

	// 3) Graceful degradation when cert-manager CRD absent
	withNginxCertHooks(t, cs, nil, false, []*release.Release{rel}, nil)
	noCMResp, err := svc.ListCertificates(context.Background(), "TST-1", "other", "namespace", nil)
	if err != nil {
		t.Fatalf("ListCertificates without cert-manager: %v", err)
	}
	if noCMResp.CertManagerInstalled || noCMResp.Total != 1 || noCMResp.Items[0].AutoRenew || noCMResp.Items[0].Source != "manual" {
		t.Fatalf("unexpected fallback response: %+v", noCMResp)
	}
	issResp, err := svc.ListCertIssuers(context.Background(), "TST-1", "gw", nil)
	if err != nil || issResp.CertManagerInstalled || len(issResp.Items) != 0 {
		t.Fatalf("unexpected issuers fallback: %+v err=%v", issResp, err)
	}
}

func TestNginxGatewayCerts_UpsertRenewAndBoundDelete409(t *testing.T) {
	now := time.Now().UTC()
	cs := k8sfake.NewSimpleClientset()
	dyn := newCertManagerFakeDyn()
	rel := makeNginxProxyRelease("gw", "edge-gw", map[string]interface{}{
		"portal": map[string]interface{}{
			"enabled": true,
			"https":   map[string]interface{}{"enabled": true, "port": 443, "secretName": "site-tls"},
		},
	})
	var reloaded []string
	withNginxCertHooks(t, cs, dyn, true, []*release.Release{rel}, func(ctx context.Context, s *NginxGatewayService, cluster, ns, relName, fp string) (string, error) {
		reloaded = append(reloaded, ns+"/"+relName)
		return time.Now().UTC().Format(time.RFC3339), nil
	})
	svc := NewNginxGatewayService()
	gwWriter := makeServiceTestPrincipal("u-gw-w", "gw-writer", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"gw": {"helm.read", "helm.write", "secret.write"}}},
	})
	secretOnly := makeServiceTestPrincipal("u-sec", "sec-only", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"gw": {"helm.read", "secret.write"}}},
	})

	// 0) Fail-closed nil principal & secret.write-only reload_after guard
	if _, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "nil-sec", Mode: NginxCertModeSelfSigned, CommonName: "nil.local",
	}); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on nil principal upsert, got %v", err)
	}
	if err := svc.RenewCertificate(context.Background(), "TST-1", "gw", "any", nil); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on nil principal renew, got %v", err)
	}
	if err := svc.DeleteCertificate(context.Background(), "TST-1", "gw", "any", false, nil); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden on nil principal delete, got %v", err)
	}
	if _, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "site-tls", Mode: NginxCertModeSelfSigned,
		CommonName: "portal.local", ReloadAfter: true, Principal: secretOnly,
	}); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden when secret.write requests reload_after without helm/workload write, got %v", err)
	}

	// 1) Self-signed generation + validity clamp + reload_after
	upResp, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "site-tls", Mode: NginxCertModeSelfSigned,
		CommonName: "portal.local", DNSNames: []string{"portal.local"}, IPSANs: []string{"127.0.0.1"},
		ValidityDays: 9999, ReloadAfter: true, Principal: gwWriter,
	})
	if err != nil {
		t.Fatalf("UpsertCertificate self_signed: %v", err)
	}
	if upResp.Cert == nil || upResp.Cert.X509 == nil || upResp.Cert.X509.KeyAlgorithm != "ECDSA" || upResp.Cert.X509.DaysRemaining > 3650 {
		t.Fatalf("unexpected self-signed cert: %+v", upResp)
	}
	if len(reloaded) != 1 || reloaded[0] != "gw/edge-gw" || len(upResp.ReloadedReleases) != 1 {
		t.Fatalf("expected reload_after to trigger edge-gw reload, got reloaded=%v resp=%v", reloaded, upResp.ReloadedReleases)
	}

	// 2) Upload mismatch rejected (400 ErrBadRequest)
	crt1, _ := genTestCertAndKey(t, "u1.local", nil, nil, now.Add(-time.Hour), now.Add(30*24*time.Hour), false)
	_, key2 := genTestCertAndKey(t, "u2.local", nil, nil, now.Add(-time.Hour), now.Add(30*24*time.Hour), false)
	if _, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "bad-tls", Mode: NginxCertModeUpload,
		CertPEM: string(crt1), KeyPEM: string(key2), Principal: gwWriter,
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest on mismatched upload, got %v", err)
	}

	// 3) Bound cert 409 guard on DeleteCertificate + Opaque secret guard
	if err := svc.DeleteCertificate(context.Background(), "TST-1", "gw", "site-tls", false, gwWriter); !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict deleting bound cert, got %v", err)
	} else if !strings.Contains(err.Error(), "edge-gw/portal") {
		t.Fatalf("expected bound site in error, got %v", err)
	}
	_, _ = cs.CoreV1().Secrets("gw").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-opaque", Namespace: "gw"}, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"k": []byte("v")},
	}, metav1.CreateOptions{})
	if err := svc.DeleteCertificate(context.Background(), "TST-1", "gw", "app-opaque", false, gwWriter); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest deleting Opaque secret, got %v", err)
	}

	// 4) cert_manager CR upsert preserves unmanaged spec fields + RenewCertificate + unbound delete with delete_cr=true
	_, _ = dyn.Resource(certManagerCertificateGVR).Namespace("gw").Create(context.Background(), &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata":   map[string]interface{}{"name": "unbound-cm", "namespace": "gw", "generation": int64(3)},
		"spec": map[string]interface{}{
			"secretName": "unbound-cm-sec",
			"issuerRef":  map[string]interface{}{"name": "le-prod", "kind": "ClusterIssuer", "group": "cert-manager.io"},
			"privateKey": map[string]interface{}{"rotationPolicy": "Always"},
		},
	}}, metav1.CreateOptions{})
	if _, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "unbound-cm-sec", Mode: NginxCertModeCertManager,
		CertManagerName: "unbound-cm", IssuerName: "le-prod", IssuerKind: "ClusterIssuer", CommonName: "new.local", Principal: gwWriter,
	}); err != nil {
		t.Fatalf("UpsertCertificate cert_manager: %v", err)
	}
	if err := svc.RenewCertificate(context.Background(), "TST-1", "gw", "unbound-cm", gwWriter); err != nil {
		t.Fatalf("RenewCertificate: %v", err)
	}
	cr, err := dyn.Resource(certManagerCertificateGVR).Namespace("gw").Get(context.Background(), "unbound-cm", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get renewed CR: %v", err)
	}
	if pkPolicy, _, _ := unstructured.NestedString(cr.Object, "spec", "privateKey", "rotationPolicy"); pkPolicy != "Always" {
		t.Fatalf("expected unmanaged spec.privateKey preserved, got %q", pkPolicy)
	}
	conds, _, _ := unstructured.NestedSlice(cr.Object, "status", "conditions")
	if len(conds) == 0 || conds[0].(map[string]interface{})["reason"] != "ManuallyTriggered" || conds[0].(map[string]interface{})["observedGeneration"] != int64(3) {
		t.Fatalf("expected Issuing=True ManuallyTriggered condition with observedGeneration=3, got %+v", conds)
	}

	// Delete unbound secret + CR
	_, _ = cs.CoreV1().Secrets("gw").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "unbound-cm-sec", Namespace: "gw"}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{"tls.crt": crt1, "tls.key": key2},
	}, metav1.CreateOptions{})
	if err := svc.DeleteCertificate(context.Background(), "TST-1", "gw", "unbound-cm-sec", true, gwWriter); err != nil {
		t.Fatalf("DeleteCertificate unbound: %v", err)
	}
	if _, err := dyn.Resource(certManagerCertificateGVR).Namespace("gw").Get(context.Background(), "unbound-cm", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected Certificate CR deleted, got err=%v", err)
	}

	// 5) RBAC readonly check
	readonly := makeServiceTestPrincipal("u-ro", "ro", false, map[string]*store.ClusterGrant{
		"TST-1": {NamespacePermissions: map[string][]string{"gw": {"helm.read", "secret.read"}}},
	})
	if _, err := svc.UpsertCertificate(context.Background(), NginxCertUpsertRequest{
		Cluster: "TST-1", Namespace: "gw", SecretName: "x", Mode: NginxCertModeSelfSigned, CommonName: "x.local", Principal: readonly,
	}); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for readonly upsert, got %v", err)
	}
}

func TestNginxGatewayCertWatcher_SilentBaselineVsRotationReload(t *testing.T) {
	now := time.Now().UTC()
	crtOld, keyOld := genTestCertAndKey(t, "rot.local", []string{"rot.local"}, nil, now.Add(-2*time.Hour), now.Add(90*24*time.Hour), false)
	crtNew, keyNew := genTestCertAndKey(t, "rot.local", []string{"rot.local"}, nil, now.Add(-time.Minute), now.Add(90*24*time.Hour), false)

	podStart := metav1.NewTime(now.Add(-10 * time.Minute))
	secCreatedBeforePod := metav1.NewTime(now.Add(-20 * time.Minute))

	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "edge-gw-nginx-proxy", Namespace: "gw",
			Labels: map[string]string{"app.kubernetes.io/name": nginxProxyChartName, "app.kubernetes.io/instance": "edge-gw"},
		},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "edge-gw"}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-gw-pod-1", Namespace: "gw", Labels: map[string]string{"app": "edge-gw"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &podStart},
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "cm-tls", Namespace: "gw", CreationTimestamp: secCreatedBeforePod},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": crtOld, "tls.key": keyOld},
	}
	cmCR := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]interface{}{"name": "cm-tls-cr", "namespace": "gw"},
		"spec":     map[string]interface{}{"secretName": "cm-tls"},
	}}
	rel := makeNginxProxyRelease("gw", "edge-gw", map[string]interface{}{
		"site1": map[string]interface{}{"enabled": true, "https": map[string]interface{}{"enabled": true, "port": 443, "secretName": "cm-tls"}},
	})

	cs := k8sfake.NewSimpleClientset(ds, pod, sec)
	dyn := newCertManagerFakeDyn(cmCR)
	reloadCount := 0
	var lastReloadFP string
	withNginxCertHooks(t, cs, dyn, true, []*release.Release{rel}, func(ctx context.Context, s *NginxGatewayService, cluster, ns, relName, fp string) (string, error) {
		reloadCount++
		lastReloadFP = fp
		curDS, _ := cs.AppsV1().DaemonSets(ns).Get(ctx, "edge-gw-nginx-proxy", metav1.GetOptions{})
		if curDS.Annotations == nil {
			curDS.Annotations = map[string]string{}
		}
		curDS.Annotations[NginxTLSObservedFingerprintAnnotation] = fp
		_, _ = cs.AppsV1().DaemonSets(ns).Update(ctx, curDS, metav1.UpdateOptions{})
		return time.Now().UTC().Format(time.RFC3339), nil
	})

	// 1) First observation with cert older than pod start -> silent baseline seeding (0 reloads)
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	if reloadCount != 0 {
		t.Fatalf("expected silent baseline seeding without reload, got reloadCount=%d", reloadCount)
	}
	seededDS, _ := cs.AppsV1().DaemonSets("gw").Get(context.Background(), "edge-gw-nginx-proxy", metav1.GetOptions{})
	if seededDS.Annotations[NginxTLSObservedFingerprintAnnotation] == "" {
		t.Fatal("expected observed fingerprint annotation seeded on DaemonSet")
	}

	// 2) Mismatched rotation -> must NOT reload
	curSec, _ := cs.CoreV1().Secrets("gw").Get(context.Background(), "cm-tls", metav1.GetOptions{})
	curSec.Data["tls.crt"] = crtNew // key is still keyOld -> invalid pair!
	_, _ = cs.CoreV1().Secrets("gw").Update(context.Background(), curSec, metav1.UpdateOptions{})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	if reloadCount != 0 {
		t.Fatalf("expected invalid keypair to skip reload, got reloadCount=%d", reloadCount)
	}

	// 3) Valid rotation -> triggers 1 reload & updates observed fingerprint
	curSec.Data["tls.key"] = keyNew
	_, _ = cs.CoreV1().Secrets("gw").Update(context.Background(), curSec, metav1.UpdateOptions{})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	if reloadCount != 1 || lastReloadFP == "" {
		t.Fatalf("expected 1 reload on validated rotation, got reloadCount=%d fp=%q", reloadCount, lastReloadFP)
	}

	// 4) tls-auto-reload: "false" disables subsequent automatic reload
	curDS, _ := cs.AppsV1().DaemonSets("gw").Get(context.Background(), "edge-gw-nginx-proxy", metav1.GetOptions{})
	curDS.Annotations[NginxTLSAutoReloadAnnotation] = "false"
	_, _ = cs.AppsV1().DaemonSets("gw").Update(context.Background(), curDS, metav1.UpdateOptions{})
	curSec.Data["tls.crt"], curSec.Data["tls.key"] = crtOld, keyOld
	_, _ = cs.CoreV1().Secrets("gw").Update(context.Background(), curSec, metav1.UpdateOptions{})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	if reloadCount != 1 {
		t.Fatalf("expected auto-reload=false to skip reload, got reloadCount=%d", reloadCount)
	}
	syncStatus := EvaluateTLSSyncStatus(context.Background(), cs, "gw", "edge-gw", []string{"cm-tls"})
	if syncStatus.AutoReloadEnabled || !syncStatus.ReloadPending || syncStatus.InSync {
		t.Fatalf("expected AutoReloadEnabled=false ReloadPending=true InSync=false, got %+v", syncStatus)
	}
}

func TestNginxGatewayCertWatcher_ZeroPodDeferralAndMixedManualSafety(t *testing.T) {
	now := time.Now().UTC()
	crtCM, keyCM := genTestCertAndKey(t, "cm.local", []string{"cm.local"}, nil, now.Add(-time.Hour), now.Add(90*24*time.Hour), false)
	crtManual1, keyManual1 := genTestCertAndKey(t, "m1.local", []string{"m1.local"}, nil, now.Add(-time.Hour), now.Add(90*24*time.Hour), false)
	crtManual2, keyManual2 := genTestCertAndKey(t, "m2.local", []string{"m2.local"}, nil, now.Add(-time.Minute), now.Add(90*24*time.Hour), false)

	podStart := metav1.NewTime(now.Add(-10 * time.Minute))
	secTime := metav1.NewTime(now.Add(-20 * time.Minute))

	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "mix-gw-nginx-proxy", Namespace: "gw",
			Labels: map[string]string{"app.kubernetes.io/name": nginxProxyChartName, "app.kubernetes.io/instance": "mix-gw"},
		},
		Spec: appsv1.DaemonSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "mix-gw"}}},
	}
	cmSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "cm-tls", Namespace: "gw", CreationTimestamp: secTime},
		Type:       corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": crtCM, "tls.key": keyCM},
	}
	manualSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-tls", Namespace: "gw", CreationTimestamp: secTime},
		Type:       corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": crtManual1, "tls.key": keyManual1},
	}
	cmCR := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]interface{}{"name": "cm-tls-cr", "namespace": "gw"},
		"spec":     map[string]interface{}{"secretName": "cm-tls"},
	}}
	rel := makeNginxProxyRelease("gw", "mix-gw", map[string]interface{}{
		"s1": map[string]interface{}{"enabled": true, "https": map[string]interface{}{"enabled": true, "port": 443, "secretName": "cm-tls"}},
		"s2": map[string]interface{}{"enabled": true, "https": map[string]interface{}{"enabled": true, "port": 8443, "secretName": "manual-tls"}},
	})

	// 1) Zero running pods -> defer seeding (observed fingerprint remains empty, 0 reloads)
	cs := k8sfake.NewSimpleClientset(ds, cmSec, manualSec)
	dyn := newCertManagerFakeDyn(cmCR)
	reloads := 0
	withNginxCertHooks(t, cs, dyn, true, []*release.Release{rel}, func(ctx context.Context, s *NginxGatewayService, cluster, ns, relName, fp string) (string, error) {
		reloads++
		return time.Now().UTC().Format(time.RFC3339), nil
	})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	curDS, _ := cs.AppsV1().DaemonSets("gw").Get(context.Background(), "mix-gw-nginx-proxy", metav1.GetOptions{})
	if reloads != 0 || curDS.Annotations[NginxTLSObservedFingerprintAnnotation] != "" {
		t.Fatalf("expected 0-pod deferral without seeding, got reloads=%d anns=%+v", reloads, curDS.Annotations)
	}

	// 2) Add running pod -> baseline seeded using cm-tls time; updating manual-tls does NOT auto-reload
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "mix-gw-pod-1", Namespace: "gw", Labels: map[string]string{"app": "mix-gw"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &podStart},
	}
	_, _ = cs.CoreV1().Pods("gw").Create(context.Background(), pod, metav1.CreateOptions{})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	curDS, _ = cs.AppsV1().DaemonSets("gw").Get(context.Background(), "mix-gw-nginx-proxy", metav1.GetOptions{})
	if reloads != 0 || curDS.Annotations[NginxTLSObservedFingerprintAnnotation] == "" {
		t.Fatalf("expected baseline seeding once running pod exists, got reloads=%d anns=%+v", reloads, curDS.Annotations)
	}
	curManual, _ := cs.CoreV1().Secrets("gw").Get(context.Background(), "manual-tls", metav1.GetOptions{})
	curManual.Data["tls.crt"], curManual.Data["tls.key"] = crtManual2, keyManual2
	if curManual.Annotations == nil {
		curManual.Annotations = map[string]string{}
	}
	curManual.Annotations["kubea.io/cert-updated-at"] = now.Format(time.RFC3339)
	_, _ = cs.CoreV1().Secrets("gw").Update(context.Background(), curManual, metav1.UpdateOptions{})
	reconcileClusterNginxGatewayCerts(context.Background(), NewNginxGatewayService(), "TST-1")
	if reloads != 0 {
		t.Fatalf("expected manual Secret edit in mixed binding NOT to trigger auto-reload, got reloads=%d", reloads)
	}
}
