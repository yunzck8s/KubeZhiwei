package service

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestRuntimeStateConfigMap_DefaultAndCustomNamespace(t *testing.T) {
	t.Run("default namespace", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", "")
		if got := resolveRuntimeStateNamespace(); got != "default" {
			t.Fatalf("resolveRuntimeStateNamespace() = %q, want default", got)
		}
		client := kubefake.NewSimpleClientset()
		payload := []byte(`[]`)
		if err := writeRuntimeStateToConfigMap(client, RuntimeStateKeySilences, payload); err != nil {
			t.Fatalf("writeRuntimeStateToConfigMap failed: %v", err)
		}
		cm, err := client.CoreV1().ConfigMaps("default").Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("expected ConfigMap in default: %v", err)
		}
		if cm.Data[RuntimeStateKeySilences] != string(payload) {
			t.Fatalf("unexpected ConfigMap data: %q", cm.Data[RuntimeStateKeySilences])
		}
		got, ok := readRuntimeStateFromConfigMap(client, RuntimeStateKeySilences)
		if !ok || string(got) != string(payload) {
			t.Fatalf("readRuntimeStateFromConfigMap = (%q, %v), want (%q, true)", string(got), ok, string(payload))
		}
	})

	t.Run("custom POD_NAMESPACE", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", "kubea-ops")
		if got := resolveRuntimeStateNamespace(); got != "kubea-ops" {
			t.Fatalf("resolveRuntimeStateNamespace() = %q, want kubea-ops", got)
		}
		client := kubefake.NewSimpleClientset()
		payload := []byte(`{"alert_enabled":true}`)
		if err := writeRuntimeStateToConfigMap(client, RuntimeStateKeyMonitorSLASettings, payload); err != nil {
			t.Fatalf("writeRuntimeStateToConfigMap failed: %v", err)
		}
		if _, err := client.CoreV1().ConfigMaps("default").Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{}); err == nil {
			t.Fatal("ConfigMap should not be created in default when POD_NAMESPACE=kubea-ops")
		}
		cm, err := client.CoreV1().ConfigMaps("kubea-ops").Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("expected ConfigMap in kubea-ops: %v", err)
		}
		if cm.Data[RuntimeStateKeyMonitorSLASettings] != string(payload) {
			t.Fatalf("unexpected ConfigMap data: %q", cm.Data[RuntimeStateKeyMonitorSLASettings])
		}
		got, ok := readRuntimeStateFromConfigMap(client, RuntimeStateKeyMonitorSLASettings)
		if !ok || string(got) != string(payload) {
			t.Fatalf("readRuntimeStateFromConfigMap = (%q, %v), want (%q, true)", string(got), ok, string(payload))
		}
	})
}

func TestResolveApmIngestURLs(t *testing.T) {
	origWH := config.GetWebhookConfig()
	t.Cleanup(func() { config.SetWebhookConfig(origWH) })

	t.Run("defaults", func(t *testing.T) {
		config.SetWebhookConfig(&config.AppConfig{})
		t.Setenv("POD_NAMESPACE", "")
		t.Setenv("KUBEA_SERVICE_NAME", "")
		t.Setenv("KUBEA_WEBHOOK_PORT", "")
		traceURL, profileURL := resolveApmIngestURLs()
		if traceURL != DefaultApmTraceIngestURL {
			t.Fatalf("traceURL = %q, want %q", traceURL, DefaultApmTraceIngestURL)
		}
		if profileURL != DefaultApmProfileIngestURL {
			t.Fatalf("profileURL = %q, want %q", profileURL, DefaultApmProfileIngestURL)
		}
	})

	t.Run("custom POD_NAMESPACE and KUBEA_SERVICE_NAME", func(t *testing.T) {
		config.SetWebhookConfig(&config.AppConfig{})
		t.Setenv("POD_NAMESPACE", "kubea-ops")
		t.Setenv("KUBEA_SERVICE_NAME", "kubea-release-svc")
		t.Setenv("KUBEA_WEBHOOK_PORT", "")
		traceURL, profileURL := resolveApmIngestURLs()
		wantTrace := "http://kubea-release-svc.kubea-ops.svc:19191/v1/traces"
		wantProfile := "http://kubea-release-svc.kubea-ops.svc:19191/v1/profiles"
		if traceURL != wantTrace || profileURL != wantProfile {
			t.Fatalf("got (%q, %q), want (%q, %q)", traceURL, profileURL, wantTrace, wantProfile)
		}
	})

	t.Run("custom KUBEA_WEBHOOK_PORT host:port and :port", func(t *testing.T) {
		config.SetWebhookConfig(&config.AppConfig{})
		t.Setenv("POD_NAMESPACE", "kubea-ops")
		t.Setenv("KUBEA_SERVICE_NAME", "kubea-release-svc")
		t.Setenv("KUBEA_WEBHOOK_PORT", "0.0.0.0:29191")
		traceURL, profileURL := resolveApmIngestURLs()
		if traceURL != "http://kubea-release-svc.kubea-ops.svc:29191/v1/traces" ||
			profileURL != "http://kubea-release-svc.kubea-ops.svc:29191/v1/profiles" {
			t.Fatalf("unexpected custom host:port URLs: (%q, %q)", traceURL, profileURL)
		}

		t.Setenv("KUBEA_WEBHOOK_PORT", ":19292")
		traceURL, profileURL = resolveApmIngestURLs()
		if traceURL != "http://kubea-release-svc.kubea-ops.svc:19292/v1/traces" ||
			profileURL != "http://kubea-release-svc.kubea-ops.svc:19292/v1/profiles" {
			t.Fatalf("unexpected custom :port URLs: (%q, %q)", traceURL, profileURL)
		}
	})

	t.Run("fallback to Server.Port and invalid port fallback to 19191", func(t *testing.T) {
		t.Setenv("POD_NAMESPACE", "kubea-ops")
		t.Setenv("KUBEA_SERVICE_NAME", "kubea-release-svc")
		t.Setenv("KUBEA_WEBHOOK_PORT", "")
		config.SetWebhookConfig(&config.AppConfig{
			Server: config.ServerConfig{Port: "0.0.0.0:19393"},
		})
		traceURL, profileURL := resolveApmIngestURLs()
		if traceURL != "http://kubea-release-svc.kubea-ops.svc:19393/v1/traces" ||
			profileURL != "http://kubea-release-svc.kubea-ops.svc:19393/v1/profiles" {
			t.Fatalf("unexpected Server.Port fallback URLs: (%q, %q)", traceURL, profileURL)
		}

		t.Setenv("KUBEA_WEBHOOK_PORT", "not-a-port")
		config.SetWebhookConfig(&config.AppConfig{
			Server: config.ServerConfig{Port: ":99999"},
		})
		traceURL, profileURL = resolveApmIngestURLs()
		if traceURL != "http://kubea-release-svc.kubea-ops.svc:19191/v1/traces" ||
			profileURL != "http://kubea-release-svc.kubea-ops.svc:19191/v1/profiles" {
			t.Fatalf("invalid port should fallback to 19191, got (%q, %q)", traceURL, profileURL)
		}
	})
}

func TestInClusterRegisterAndClusterNormalization(t *testing.T) {
	origK8s := K8s
	t.Cleanup(func() { K8s = origK8s })

	K8s = k8s{}
	reg := K8s.RegisterInClusterClient("PROD-1", &rest.Config{}, nil)
	if reg != "PROD-1" {
		t.Fatalf("RegisterInClusterClient = %q, want PROD-1", reg)
	}
	if _, ok := K8s.ClientMap["PROD-1"]; !ok {
		t.Fatal("ClientMap must contain PROD-1")
	}
	if got := K8s.Normalize("TST-1"); got != "PROD-1" {
		t.Fatalf("Normalize(TST-1) = %q, want PROD-1", got)
	}

	K8s = k8s{}
	if regDefault := K8s.RegisterInClusterClient("", &rest.Config{}, nil); regDefault != "TST-1" {
		t.Fatalf("empty RegisterInClusterClient = %q, want TST-1", regDefault)
	}
	if got := K8s.Normalize("PROD-1"); got != "TST-1" {
		t.Fatalf("Normalize(PROD-1) with TST-1 registered = %q, want TST-1", got)
	}
}
