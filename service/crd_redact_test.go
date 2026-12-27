package service

import (
	"strings"
	"testing"
)

func TestRedactSensitiveCRDetail_VMAlertmanagerConfigAndVMAuth(t *testing.T) {
	vmAlertCfgYAML := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAlertmanagerConfig
metadata:
  name: prod-notify
  namespace: monitoring
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: '{"spec":{"receivers":[{"wecom_configs":[{"api_secret":"super-secret-in-annotation"}]}]}}'
    custom.io/webhook-token: "ann-token-999"
    custom.io/owner: "sre-team"
spec:
  receivers:
    - name: wecom-ops
      wecom_configs:
        - corp_id: ww123456
          agent_id: "1000002"
          api_secret: "wecom-secret-xyz"
          webhook_url: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc"
    - name: secret-ref-only
      webhook_configs:
        - url_file: /etc/alertmanager/secrets/hook-url
          http_config:
            bearer_token_file: /var/run/secrets/tok
            basic_auth:
              username: alertbot
              password_file: /etc/pass
            authorization:
              credentials:
                name: my-auth-secret
                key: auth-token
`
	orig := &CRItemDetail{
		Name:      "prod-notify",
		Namespace: "monitoring",
		Kind:      "VMAlertmanagerConfig",
		Annotations: map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"leak"}`,
			"custom.io/webhook-token":                          "ann-token-999",
			"custom.io/owner":                                  "sre-team",
		},
		CleanYAML: vmAlertCfgYAML,
		RawYAML:   vmAlertCfgYAML,
	}

	redacted := RedactSensitiveCRDetail(orig)
	if redacted == orig {
		t.Fatal("RedactSensitiveCRDetail 必须返回副本，不得原地修改入参")
	}
	if _, exists := redacted.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; exists {
		t.Fatal("应移除 last-applied-configuration 注解")
	}
	if redacted.Annotations["custom.io/webhook-token"] != RedactedSecretPlaceholder {
		t.Fatalf("敏感注解未脱敏: %q", redacted.Annotations["custom.io/webhook-token"])
	}
	if redacted.Annotations["custom.io/owner"] != "sre-team" {
		t.Fatalf("非敏感注解不应被误伤: %q", redacted.Annotations["custom.io/owner"])
	}
	if !strings.Contains(orig.CleanYAML, "wecom-secret-xyz") {
		t.Fatal("原始详情不应被原地修改")
	}

	for _, leaked := range []string{"wecom-secret-xyz", "qyapi.weixin.qq.com", "ann-token-999", "super-secret-in-annotation"} {
		if strings.Contains(redacted.CleanYAML, leaked) || strings.Contains(redacted.RawYAML, leaked) {
			t.Fatalf("脱敏后 YAML 仍泄露敏感内容 %q:\n%s", leaked, redacted.CleanYAML)
		}
	}
	if !strings.Contains(redacted.CleanYAML, "ww123456") || !strings.Contains(redacted.CleanYAML, "alertbot") {
		t.Fatalf("非敏感字段应保留:\n%s", redacted.CleanYAML)
	}
	if !strings.Contains(redacted.CleanYAML, "key: auth-token") {
		t.Fatalf("引用选择器 key 字段不应被误脱敏:\n%s", redacted.CleanYAML)
	}
}

func TestRedactSensitiveCRDetail_VMAuthAndSecretKeyRefAndApisix(t *testing.T) {
	yamlDoc := `apiVersion: operator.victoriametrics.com/v1beta1
kind: VMAuth
metadata:
  name: tenant-auth
spec:
  users:
    - username: reader
      password: "plain-vm-password"
      bearer_token: "plain-vm-bearer"
      passwordSecret:
        name: vm-user-secret
        key: password-key-name
  auth:
    keyAuth:
      key: "apisix-keyauth-secret"
`
	redacted := RedactSensitiveCRDetail(&CRItemDetail{
		Name:      "tenant-auth",
		Kind:      "VMAuth",
		CleanYAML: yamlDoc,
		RawYAML:   yamlDoc,
	})
	for _, leaked := range []string{"plain-vm-password", "plain-vm-bearer", "apisix-keyauth-secret"} {
		if strings.Contains(redacted.CleanYAML, leaked) {
			t.Fatalf("VMAuth/KeyAuth 凭据未脱敏 %q:\n%s", leaked, redacted.CleanYAML)
		}
	}
	if !strings.Contains(redacted.CleanYAML, "key: password-key-name") {
		t.Fatalf("secretKeyRef/passwordSecret 中的引用键名不应被误脱敏:\n%s", redacted.CleanYAML)
	}
	if RedactSensitiveCRDetail(nil) != nil {
		t.Fatal("nil 入参应返回 nil")
	}
}

func TestRedactSensitiveCRDetail_NumericRootAndWebhookURL(t *testing.T) {
	yamlDoc := `apiVersion: custom.example.io/v1
kind: IntegrationConfig
metadata:
  name: ext-cfg
config:
  secretName: keep-my-secret-ref
  password: 123456
  accessToken: tok-plain-abc
  jwtSecret: jwt-plain-xyz
  webhook_configs:
    - url: https://hooks.example.com/services/secret-path
credentials: raw-inline-creds
`
	redacted := RedactSensitiveCRDetail(&CRItemDetail{
		Name:      "ext-cfg",
		Kind:      "IntegrationConfig",
		CleanYAML: yamlDoc,
		RawYAML:   yamlDoc,
	})
	for _, leaked := range []string{"123456", "tok-plain-abc", "jwt-plain-xyz", "hooks.example.com", "raw-inline-creds"} {
		if strings.Contains(redacted.CleanYAML, leaked) {
			t.Fatalf("扩展 CR 凭据/数值密码/顶层 credentials 未脱敏 %q:\n%s", leaked, redacted.CleanYAML)
		}
	}
	if !strings.Contains(redacted.CleanYAML, "secretName: keep-my-secret-ref") {
		t.Fatalf("secretName 引用的名称不应被误脱敏:\n%s", redacted.CleanYAML)
	}
}
