package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	helmtime "helm.sh/helm/v3/pkg/time"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func buildTestNginxProxyChart() *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "nginx-proxy", Version: "0.5.1", AppVersion: "1.31.9"},
		Values:   sampleNginxProxyChartDefaults(),
		Templates: []*chart.File{
			{
				Name: "templates/configmap.yaml",
				Data: []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}-config
  namespace: {{ .Release.Namespace }}
data:
  nginx.conf: |
    worker_processes {{ .Values.nginx.worker.processes }};
    pid /var/run/nginx.pid;
    http {
        include /etc/nginx/conf.d/*.conf;
    }
  default.conf: |
{{- range $name, $site := .Values.sites }}
{{- if and $site $site.enabled }}
    server {
        listen {{ $site.http.port }};
        server_name {{ join " " $site.serverNames }};
{{- if $site.defaultLocations }}
        location / {
            proxy_pass http://backend;
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection $connection_upgrade;
            client_max_body_size 1024m;
        }
{{- end }}
{{ $site.extraConfig | indent 8 }}
    }
{{- end }}
{{- end }}
`),
			},
			{
				Name: "templates/service.yaml",
				Data: []byte(`apiVersion: v1
kind: Service
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
  labels:
    app.kubernetes.io/instance: {{ .Release.Name }}
spec:
  type: {{ .Values.service.type }}
  ports:
    - name: health
      port: {{ .Values.healthPort }}
`),
			},
		},
	}
}

func encodeTestHelmReleaseSecret(ns, relName, chartName string, rev int, cfg map[string]interface{}, manifest string) corev1.Secret {
	ch := buildTestNginxProxyChart()
	ch.Metadata.Name = chartName
	rel := &release.Release{
		Name:      relName,
		Namespace: ns,
		Version:   rev,
		Info:      &release.Info{Status: release.StatusDeployed, LastDeployed: mustHelmTime()},
		Chart:     ch,
		Config:    cfg,
		Manifest:  manifest,
	}
	rawJSON, _ := json.Marshal(rel)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write(rawJSON)
	_ = w.Close()
	b64 := base64.StdEncoding.EncodeToString(gz.Bytes())
	return corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1." + relName + ".v" + strconv.Itoa(rev),
			Namespace: ns,
			Labels:    map[string]string{"owner": "helm", "name": relName, "status": "deployed", "version": strconv.Itoa(rev)},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{"release": []byte(b64)},
	}
}

func mustHelmTime() helmtime.Time {
	var t helmtime.Time
	_ = t.UnmarshalJSON([]byte(`"2026-11-27T00:00:00Z"`))
	return t
}

func makeTestCertSecret(ns, name string, daysValid int) (corev1.Secret, []byte) {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(100),
		Subject:      pkix.Name{CommonName: name + ".example.com"},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(time.Duration(daysValid) * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{name + ".example.com"},
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	keyDER, _ := x509.MarshalECPrivateKey(priv)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM},
	}, keyPEM
}

func setupNginxGatewayTestCluster(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	restCfg := &rest.Config{Host: srv.URL}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		t.Fatalf("NewForConfig failed: %v", err)
	}
	prevClients, prevRest, prevDefault := K8s.ClientMap, K8s.RestConfigMap, K8s.defaultCluster
	K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs}
	K8s.RestConfigMap = map[string]*rest.Config{"TST-1": restCfg}
	K8s.defaultCluster = "TST-1"
	t.Cleanup(func() {
		K8s.ClientMap = prevClients
		K8s.RestConfigMap = prevRest
		K8s.defaultCluster = prevDefault
	})
}

func TestNginxGatewayService_DiscoveryAndDetail(t *testing.T) {
	manifest1 := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: gw-config\ndata:\n  nginx.conf: |\n    worker_processes 2;\n  default.conf: |\n    server { listen 80; }\n"
	sec1 := encodeTestHelmReleaseSecret("middle", "nginx-proxy", "nginx-proxy", 3, map[string]interface{}{}, manifest1)
	sec2 := encodeTestHelmReleaseSecret("edge", "edge-gw", "nginx-proxy", 1, map[string]interface{}{}, manifest1)
	secOther := encodeTestHelmReleaseSecret("middle", "redis-ha", "redis", 1, map[string]interface{}{}, "")
	certSec, _ := makeTestCertSecret("middle", "gateway-tls", 90)

	dsMiddle := `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"nginx-proxy","namespace":"middle","labels":{"app.kubernetes.io/instance":"nginx-proxy"},"annotations":{"kubea.io/tls-auto-reload":"false"}},"spec":{"template":{"spec":{"containers":[{"name":"nginx","image":"harbor.local/nginx-proxy:1.31.9"}]}}},"status":{"desiredNumberScheduled":3,"numberReady":3,"numberAvailable":3}}`

	setupNginxGatewayTestCluster(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/secrets":
			b, _ := json.Marshal(corev1.SecretList{Items: []corev1.Secret{sec1, sec2, secOther}})
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/namespaces/middle/secrets":
			b, _ := json.Marshal(corev1.SecretList{Items: []corev1.Secret{sec1, secOther}})
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/namespaces/middle/secrets/gateway-tls":
			b, _ := json.Marshal(certSec)
			_, _ = w.Write(b)
		case r.URL.Path == "/apis/apps/v1/daemonsets":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSetList","items":[` + dsMiddle + `]}`))
		case r.URL.Path == "/apis/apps/v1/namespaces/middle/daemonsets":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSetList","items":[` + dsMiddle + `]}`))
		case r.URL.Path == "/api/v1/namespaces/middle/pods":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		}
	})

	svc := NewNginxGatewayService()
	sa := &store.Principal{IsSuperAdmin: true}
	items, err := svc.ListInstances(context.Background(), "TST-1", sa)
	if err != nil {
		t.Fatalf("ListInstances failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 nginx-proxy instances (ignoring redis), got %d: %+v", len(items), items)
	}
	if items[0].Namespace != "edge" || items[1].Namespace != "middle" {
		t.Fatalf("unexpected instance ordering: %+v", items)
	}
	if items[1].AutoReloadEnabled || items[1].ReadyPods != 3 || items[1].Warnings == nil {
		t.Fatalf("unexpected middle instance summary: %+v", items[1])
	}

	// Namespace-scoped principal only sees "middle"
	scoped := &store.Principal{
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {NamespacePermissions: map[string][]string{"middle": {"helm.read"}}},
		},
	}
	scopedItems, err := svc.ListInstances(context.Background(), "TST-1", scoped)
	if err != nil || len(scopedItems) != 1 || scopedItems[0].Namespace != "middle" {
		t.Fatalf("expected only middle instance for scoped principal, got %+v err=%v", scopedItems, err)
	}

	// Unauthorized GetDetail returns ErrMarketForbidden
	if _, err := svc.GetDetail(context.Background(), "TST-1", "edge", "edge-gw", scoped); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for edge detail, got %v", err)
	}

	detail, err := svc.GetDetail(context.Background(), "TST-1", "middle", "nginx-proxy", scoped)
	if err != nil {
		t.Fatalf("GetDetail failed: %v", err)
	}
	if detail.CanWrite || !strings.Contains(detail.RenderedNginxConf, "worker_processes 2;") || detail.DriftWarnings == nil {
		t.Fatalf("unexpected detail: canWrite=%v nginxConf=%q drift=%v", detail.CanWrite, detail.RenderedNginxConf, detail.DriftWarnings)
	}
	if detail.ChartDefaultLocationsError != "" {
		t.Fatalf("unexpected chart default locations error: %s", detail.ChartDefaultLocationsError)
	}
	if detail.ChartDefaultLocationsWarnings == nil {
		t.Fatalf("chart_default_locations_warnings must be non-nil and independent from drift_warnings")
	}
	mainDefaults := detail.ChartDefaultLocations["main"]
	if len(mainDefaults) != 1 || mainDefaults[0].Rule.Path != "/" || mainDefaults[0].Rule.TargetType != "upstream" || mainDefaults[0].Rule.UpstreamName != "backend" || !mainDefaults[0].Rule.WebSocket {
		t.Fatalf("unexpected chart_default_locations for main: %+v", mainDefaults)
	}
	if mainDefaults[0].Rule.ClientMaxBodySize != "1024m" || !strings.Contains(mainDefaults[0].Raw, "location / {") {
		t.Fatalf("expected lossless root template, got %+v", mainDefaults[0])
	}
	// zot 用户值 defaultLocations=false，基线仍返回 Chart 默认模板
	if zotDefaults := detail.ChartDefaultLocations["zot"]; len(zotDefaults) != 1 || zotDefaults[0].Rule.Path != "/" {
		t.Fatalf("expected baseline template for zot despite defaultLocations=false: %+v", zotDefaults)
	}
}

func TestNginxGatewayService_PreflightAndSandbox(t *testing.T) {
	validCert, realKeyPEM := makeTestCertSecret("middle", "valid-tls", 90)
	expiringCert, _ := makeTestCertSecret("middle", "expiring-tls", 10)
	expiredCert, _ := makeTestCertSecret("middle", "expired-tls", -2)

	client := k8sfake.NewSimpleClientset(
		&validCert, &expiringCert, &expiredCert,
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "other-svc", Namespace: "other-ns"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Ports: []corev1.ServicePort{{Port: 443, NodePort: 30443}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "nginx-proxy", Namespace: "middle", Labels: map[string]string{"app.kubernetes.io/instance": "nginx-proxy"}},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Ports: []corev1.ServicePort{{Port: 80, NodePort: 30080}}},
		},
	)

	spec := NginxGatewayConfigSpec{
		Params: NginxGlobalParams{HealthPort: 8080, ServiceType: "NodePort"},
		Sites: []NginxSiteConfig{
			{
				Name: "s1", Enabled: true, DefaultLocations: true,
				HTTP:  NginxSiteEndpointPort{Enabled: true, Port: 8080, NodePort: 30080}, // collides with healthPort
				HTTPS: NginxSiteEndpointPort{Enabled: true, Port: 443, NodePort: 30443, SecretName: "expired-tls"},
			},
			{
				Name: "s2", Enabled: true,
				HTTP:  NginxSiteEndpointPort{Enabled: false, Port: 81},
				HTTPS: NginxSiteEndpointPort{Enabled: false, Port: 444, SecretName: "expiring-tls"}, // neither HTTP nor HTTPS enabled
			},
		},
		Upstreams: []NginxUpstreamConfig{{Name: "backend", Service: "api", Namespace: "middle", Port: 8080}}, // missing onlyoffice
	}

	checks := runNginxGatewayPreflight(context.Background(), client, "middle", "nginx-proxy", spec)
	byName := map[string]NginxPreflightItem{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	if byName["port_uniqueness"].Status != "fail" {
		t.Fatalf("expected port_uniqueness fail, got %+v", byName["port_uniqueness"])
	}
	if byName["upstream_dependencies"].Status != "fail" {
		t.Fatalf("expected upstream_dependencies fail (missing onlyoffice), got %+v", byName["upstream_dependencies"])
	}
	if byName["nodeport_conflict"].Status != "fail" {
		t.Fatalf("expected nodeport_conflict fail (30443 occupied by other-ns/other-svc), got %+v", byName["nodeport_conflict"])
	}
	if byName["tls_secret:expired-tls"].Status != "fail" {
		t.Fatalf("expected expired-tls fail, got %+v", byName["tls_secret:expired-tls"])
	}

	// Verify sandbox skips gracefully with warn when no pod is ready
	svc := NewNginxGatewayService()
	noPodRes := svc.runSandboxNginxTest(context.Background(), client, nil, "TST-1", "middle", "nginx-proxy", "http {}", "server {}")
	if noPodRes.Status != "warn" {
		t.Fatalf("expected sandbox warn when no running pod exists, got %+v", noPodRes)
	}

	// Add a Running+Ready pod and verify sandbox tar payload never contains realKeyPEM and includes trap cleanup
	_, _ = client.CoreV1().Pods("middle").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "nginx-proxy-abc", Namespace: "middle",
			Labels: map[string]string{"app.kubernetes.io/name": "nginx-proxy", "app.kubernetes.io/instance": "nginx-proxy"},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "nginx"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}, metav1.CreateOptions{})

	var capturedFiles map[string][]byte
	var capturedCmd string
	svc.execHook = func(_ interface{}, _, _, _, _ string, tarPayload []byte, command []string) (string, string, error) {
		capturedCmd = strings.Join(command, " ")
		capturedFiles = map[string][]byte{}
		tr := tar.NewReader(bytes.NewReader(tarPayload))
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", "", err
			}
			data, _ := io.ReadAll(tr)
			capturedFiles[hdr.Name] = data
		}
		return "", "nginx: configuration file /tmp/kubea-test/nginx.conf test is successful\n", nil
	}

	res := svc.runSandboxNginxTest(context.Background(), client, nil, "TST-1", "middle", "nginx-proxy",
		"worker_processes 1;\npid /var/run/nginx.pid;\nhttp { include /etc/nginx/config/conf.d/*.conf; }",
		"server { listen 443 ssl; ssl_certificate /etc/nginx/certs/valid-tls/tls.crt; ssl_certificate_key /etc/nginx/certs/valid-tls/tls.key; }",
	)
	if res.Status != "pass" {
		t.Fatalf("expected sandbox pass, got %+v", res)
	}
	if !strings.Contains(string(capturedFiles["nginx.conf"]), "/tmp/kubea-test-") || !strings.Contains(string(capturedFiles["nginx.conf"]), "/conf.d/*.conf;") || strings.Contains(string(capturedFiles["nginx.conf"]), "/etc/nginx/config/conf.d") {
		t.Fatalf("expected /etc/nginx/config/conf.d/*.conf rewritten to sandbox dir, got:\n%s", capturedFiles["nginx.conf"])
	}
	if !strings.Contains(capturedCmd, "trap 'rm -rf /tmp/kubea-test-") || !strings.Contains(capturedCmd, "nginx -t -c /tmp/kubea-test-") {
		t.Fatalf("unexpected sandbox command: %q", capturedCmd)
	}
	for _, reqFile := range []string{"nginx.conf", "conf.d/default.conf", "dummy.crt", "dummy.key"} {
		if len(capturedFiles[reqFile]) == 0 {
			t.Fatalf("missing %s in sandbox tar", reqFile)
		}
	}
	if bytes.Contains(capturedFiles["dummy.key"], realKeyPEM) {
		t.Fatalf("SECURITY VIOLATION: real tls.key leaked into sandbox dummy.key")
	}
	if !strings.Contains(string(capturedFiles["conf.d/default.conf"]), "dummy.key;") {
		t.Fatalf("expected ssl_certificate_key rewritten to dummy.key, got:\n%s", capturedFiles["conf.d/default.conf"])
	}
}

func TestNginxGatewayService_CrossNamespaceServiceRBAC(t *testing.T) {
	ctx := context.Background()
	p := &store.Principal{
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {
				NamespacePermissions: map[string][]string{
					"middle":     {"helm.write"},
					"backend-ns": {"service.write"},
				},
			},
		},
	}

	// Allowed: core/v1 Headless Service in backend-ns (has service.write + clusterIP: None)
	allowedYAML := `apiVersion: v1
kind: Service
metadata:
  name: ext-headless
  namespace: backend-ns
spec:
  clusterIP: None
  ports:
    - port: 8080
`
	if err := validateNginxGatewayManifest(ctx, "TST-1", p, "middle", allowedYAML); err != nil {
		t.Fatalf("expected cross-NS headless Service with service.write to be allowed, got %v", err)
	}

	// Blocked: non-headless ClusterIP Service in backend-ns
	nonHeadlessYAML := strings.ReplaceAll(allowedYAML, "  clusterIP: None\n", "  clusterIP: 10.96.0.10\n")
	if err := validateNginxGatewayManifest(ctx, "TST-1", p, "middle", nonHeadlessYAML); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for cross-NS ClusterIP Service, got %v", err)
	}

	// Blocked: core/v1 Service in other-ns (no service.write or helm.write)
	blockedSvcYAML := strings.ReplaceAll(allowedYAML, "backend-ns", "other-ns")
	if err := validateNginxGatewayManifest(ctx, "TST-1", p, "middle", blockedSvcYAML); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for unauthorized cross-NS Service, got %v", err)
	}

	// Blocked: ConfigMap in backend-ns (cross-NS non-Service always blocked)
	blockedCM := `apiVersion: v1
kind: ConfigMap
metadata:
  name: evil-cm
  namespace: backend-ns
data:
  a: b
`
	if err := validateNginxGatewayManifest(ctx, "TST-1", p, "middle", blockedCM); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for cross-NS ConfigMap, got %v", err)
	}

	// Blocked: forbidden GVK ClusterRole
	blockedCR := `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: evil-cr
`
	if err := validateNginxGatewayManifest(ctx, "TST-1", p, "middle", blockedCR); !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden for ClusterRole, got %v", err)
	}
}

func TestNginxGatewayService_PreviewAndReloadPatch(t *testing.T) {
	manifest := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-secret\ndata:\n  password: c2VjcmV0\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: nginx-proxy-config\ndata:\n  nginx.conf: |\n    worker_processes 2;\n  default.conf: |\n    server { listen 80; }\n"
	relSec := encodeTestHelmReleaseSecret("middle", "nginx-proxy", "nginx-proxy", 5, map[string]interface{}{}, manifest)
	certSec, _ := makeTestCertSecret("middle", "gateway-tls", 120)

	var mu sync.Mutex
	var patches []map[string]interface{}

	setupNginxGatewayTestCluster(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/namespaces/middle/secrets":
			b, _ := json.Marshal(corev1.SecretList{Items: []corev1.Secret{relSec}})
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/namespaces/middle/secrets/gateway-tls":
			b, _ := json.Marshal(certSec)
			_, _ = w.Write(b)
		case r.URL.Path == "/apis/apps/v1/namespaces/middle/daemonsets":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSetList","items":[{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"nginx-proxy","namespace":"middle","labels":{"app.kubernetes.io/instance":"nginx-proxy"}}}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/middle/daemonsets/nginx-proxy":
			body, _ := io.ReadAll(r.Body)
			var m map[string]interface{}
			_ = json.Unmarshal(body, &m)
			mu.Lock()
			patches = append(patches, m)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"nginx-proxy","namespace":"middle"}}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		}
	})

	svc := NewNginxGatewayService()
	sa := &store.Principal{IsSuperAdmin: true}

	// ExpectedRevision conflict check
	_, err := svc.Preview(context.Background(), NginxGatewayPreviewRequest{
		Cluster: "TST-1", Namespace: "middle", ReleaseName: "nginx-proxy", Mode: "raw_values", ValuesYAML: "healthPort: 8081\n", ExpectedRevision: 4, Principal: sa,
	})
	if !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict on revision mismatch, got %v", err)
	}

	// Raw values preview redacts secrets and computes diffs
	prevResp, err := svc.Preview(context.Background(), NginxGatewayPreviewRequest{
		Cluster: "TST-1", Namespace: "middle", ReleaseName: "nginx-proxy", Mode: "raw_values",
		ValuesYAML: "healthPort: 8080\nnginx:\n  worker:\n    processes: 4\n", ExpectedRevision: 5, Principal: sa,
	})
	if err != nil {
		t.Fatalf("Preview raw_values failed: %v", err)
	}
	if !strings.Contains(prevResp.NginxConfDiff, "worker_processes 4;") || strings.Contains(prevResp.ManifestDiff, "c2VjcmV0") {
		t.Fatalf("unexpected preview diffs: nginxDiff=%q manifestDiff=%q", prevResp.NginxConfDiff, prevResp.ManifestDiff)
	}
	if prevResp.PreflightChecks == nil || prevResp.DriftWarnings == nil {
		t.Fatalf("preview response slices must be non-nil")
	}

	// ReloadDaemonSet & SetAutoReload patches
	reloadResp, err := svc.ReloadDaemonSet(context.Background(), "TST-1", "middle", "nginx-proxy", sa)
	if err != nil {
		t.Fatalf("ReloadDaemonSet failed: %v", err)
	}
	if reloadResp.TLSFingerprint == "" || reloadResp.RestartedAt == "" {
		t.Fatalf("expected TLSFingerprint and RestartedAt, got %+v", reloadResp)
	}
	if err := svc.SetAutoReload(context.Background(), "TST-1", "middle", "nginx-proxy", false, sa); err != nil {
		t.Fatalf("SetAutoReload failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(patches) != 2 {
		t.Fatalf("expected 2 DaemonSet patches, got %d", len(patches))
	}
	rawP0, _ := json.Marshal(patches[0])
	if !strings.Contains(string(rawP0), "kubectl.kubernetes.io/restartedAt") || !strings.Contains(string(rawP0), NginxTLSFingerprintAnnotation) || !strings.Contains(string(rawP0), NginxTLSObservedFingerprintAnnotation) {
		t.Fatalf("reload patch missing expected annotations: %s", rawP0)
	}
	rawP1, _ := json.Marshal(patches[1])
	if !strings.Contains(string(rawP1), `"kubea.io/tls-auto-reload":"false"`) {
		t.Fatalf("auto-reload patch missing expected annotation: %s", rawP1)
	}
}

func TestNginxGatewayService_ApplyValidationAndHistoryRollback(t *testing.T) {
	relRev2 := encodeTestHelmReleaseSecret("middle", "nginx-proxy", "nginx-proxy", 2, map[string]interface{}{}, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: nginx-proxy-config\ndata:\n  nginx.conf: worker_processes 1;\n")
	relRev1Bad := encodeTestHelmReleaseSecret("middle", "nginx-proxy", "nginx-proxy", 1, map[string]interface{}{}, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: evil-cm\n  namespace: kube-system\ndata:\n  a: b\n")
	certSec, _ := makeTestCertSecret("middle", "gateway-tls", 90)

	setupNginxGatewayTestCluster(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/namespaces/middle/secrets":
			b, _ := json.Marshal(corev1.SecretList{Items: []corev1.Secret{relRev2, relRev1Bad}})
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/namespaces/middle/secrets/gateway-tls":
			b, _ := json.Marshal(certSec)
			_, _ = w.Write(b)
		case r.URL.Path == "/api/v1/namespaces/middle/pods":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"nginx-proxy-p1","namespace":"middle","labels":{"app.kubernetes.io/name":"nginx-proxy","app.kubernetes.io/instance":"nginx-proxy"}},"spec":{"containers":[{"name":"nginx"}]},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		}
	})

	svc := NewNginxGatewayService()
	svc.execHook = func(_ interface{}, _, _, _, _ string, _ []byte, _ []string) (string, string, error) {
		return "", `nginx: [emerg] unknown directive "bad_directive" in /tmp/kubea-test/nginx.conf:1`, errors.New("exit 1")
	}
	sa := &store.Principal{IsSuperAdmin: true}
	scoped := &store.Principal{
		ClusterGrants: map[string]*store.ClusterGrant{
			"TST-1": {NamespacePermissions: map[string][]string{"middle": {"helm.read", "helm.write"}}},
		},
	}

	// GetHistory returns descending revisions
	hist, err := svc.GetHistory(context.Background(), "TST-1", "middle", "nginx-proxy", scoped)
	if err != nil || len(hist) != 2 || hist[0].Revision != 2 || hist[1].Revision != 1 {
		t.Fatalf("unexpected GetHistory result: %+v err=%v", hist, err)
	}

	// Apply rejects expected_revision mismatch
	_, err = svc.Apply(context.Background(), NginxGatewayApplyRequest{
		Cluster: "TST-1", Namespace: "middle", ReleaseName: "nginx-proxy", Mode: "raw_values", ValuesYAML: "healthPort: 8080\n", ExpectedRevision: 1, Principal: sa,
	})
	if !errors.Is(err, ErrMarketConflict) {
		t.Fatalf("expected ErrMarketConflict on Apply revision mismatch, got %v", err)
	}

	// Apply rejects sandbox nginx -t failure
	_, err = svc.Apply(context.Background(), NginxGatewayApplyRequest{
		Cluster: "TST-1", Namespace: "middle", ReleaseName: "nginx-proxy", Mode: "raw_values", ValuesYAML: "healthPort: 8080\n", ExpectedRevision: 2, Principal: sa,
	})
	if !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "沙箱 nginx -t") {
		t.Fatalf("expected ErrBadRequest from sandbox failure, got %v", err)
	}

	// Rollback blocks non-super-admin rolling back to revision with cross-namespace ConfigMap
	_, err = svc.Rollback(context.Background(), NginxGatewayRollbackRequest{
		Cluster: "TST-1", Namespace: "middle", ReleaseName: "nginx-proxy", Revision: 1, ExpectedRevision: 2, Principal: scoped,
	})
	if !errors.Is(err, ErrMarketForbidden) {
		t.Fatalf("expected ErrMarketForbidden rolling back to cross-NS ConfigMap revision, got %v", err)
	}
}

func TestNginxGateway_SandboxDirectiveAllowlistAndSetAutoReloadGuard(t *testing.T) {
	// 1. Disallow dangerous directives in rendered confs, while ignoring comments and allowing standard nginx.conf + default.conf directives.
	badCases := []struct {
		name     string
		fileName string
		content  string
	}{
		{"load_module", "nginx.conf", "load_module modules/evil.so;\nworker_processes 1;"},
		{"unlisted include", "default.conf", "server {\n include /var/run/secrets/kubernetes.io/serviceaccount/token;\n}"},
		{"ssl_password_file", "nginx.conf", "ssl_password_file /etc/nginx/certs/pass;"},
		{"js_import", "nginx.conf", "js_import main.js;"},
	}
	for _, tc := range badCases {
		if err := validateSandboxConfDirectives(tc.fileName, tc.content); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest from validateSandboxConfDirectives, got %v", tc.name, err)
		}
	}
	goodNginx := "# load_module in comment should be ignored\nworker_processes 1;\nhttp {\n  include /etc/nginx/mime.types;\n  include /etc/nginx/conf.d/*.conf;\n  access_log \"/var/log/nginx/access.log\";\n}"
	goodDef := "server {\n  listen 443 ssl;\n  ssl_certificate /etc/nginx/certs/tls.crt;\n  ssl_certificate_key /etc/nginx/certs/tls.key;\n}"
	if err := validateSandboxConfDirectives("nginx.conf", goodNginx); err != nil {
		t.Fatalf("expected standard nginx.conf to pass validateSandboxConfDirectives, got %v", err)
	}
	if err := validateSandboxConfDirectives("default.conf", goodDef); err != nil {
		t.Fatalf("expected standard default.conf to pass validateSandboxConfDirectives, got %v", err)
	}
	if rewritten := rewriteNginxConfForSandbox("/tmp/sb", "http { ssl_certificate_key /etc/nginx/certs/tls.key; }"); !strings.Contains(rewritten, "/tmp/sb/dummy.key;") || strings.Contains(rewritten, "/etc/nginx/certs/tls.key") {
		t.Fatalf("expected inline ssl_certificate_key rewritten to sandbox dummy.key, got %q", rewritten)
	}

	// 2. SetAutoReload rejects DaemonSet that does not belong to release instance.
	setupNginxGatewayTestCluster(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/namespaces/middle/secrets":
			relSec := encodeTestHelmReleaseSecret("middle", "nginx-proxy", "nginx-proxy", 1, map[string]interface{}{}, "kind: ConfigMap")
			b, _ := json.Marshal(corev1.SecretList{Items: []corev1.Secret{relSec}})
			_, _ = w.Write(b)
		case r.URL.Path == "/apis/apps/v1/namespaces/middle/daemonsets":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DaemonSetList","items":[]}`))
		case r.URL.Path == "/apis/apps/v1/namespaces/middle/daemonsets/nginx-proxy":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
		}
	})
	svc := NewNginxGatewayService()
	sa := &store.Principal{IsSuperAdmin: true}
	if err := svc.SetAutoReload(context.Background(), "TST-1", "middle", "nginx-proxy", false, sa); !errors.Is(err, ErrWorkloadNotFound) {
		t.Fatalf("expected ErrWorkloadNotFound when DaemonSet absent, got %v", err)
	}
}
