package service

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeAuditText(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantGone  []string
		wantKeep  []string
	}{
		{
			name: "ini_env_kv_secrets",
			in: strings.Join([]string{
				"aws_access_key_id = AKIAIOSFODNN7EXAMPLE",
				"aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
				"export MINIO_ROOT_PASSWORD=minioSuperSecret99",
				"kubea_admin_pwd: Admin@Secret123",
				"kubea_secret_key=signing-secret-xyz",
				"api_key=\"sk-live-998877\"",
				"access_token=eyJhbGciOiJIUzI1NiJ9.payload.sig",
				"refresh_token='rt-secret-val'",
				"private_key=my-priv-key-str",
				"secret_access_key=sa-val-1",
				"access_key_id=ak-val-1",
				"passwd=rootpass",
				"password=dbpass",
				"secret_key=sk-val",
			}, "\n"),
			wantGone: []string{
				"AKIAIOSFODNN7EXAMPLE",
				"wJalrXUtnFEMI",
				"minioSuperSecret99",
				"Admin@Secret123",
				"signing-secret-xyz",
				"sk-live-998877",
				"eyJhbGciOiJIUzI1NiJ9",
				"rt-secret-val",
				"my-priv-key-str",
				"sa-val-1",
				"ak-val-1",
				"rootpass",
				"dbpass",
				"sk-val",
			},
			wantKeep: []string{
				"aws_access_key_id = " + auditRedactedPlaceholder,
				"MINIO_ROOT_PASSWORD=" + auditRedactedPlaceholder,
				"kubea_admin_pwd: " + auditRedactedPlaceholder,
			},
		},
		{
			name:     "cli_flags_from_literal_sshpass_mysql_auth_header",
			in:       `kubectl create secret generic app --from-literal=db_pass=S3cr3t! --password=cliPass && sshpass -p 'sshSecret9' ssh root@10.0.0.1 && mysql -u root -pMysqlSecret -h 127.0.0.1 && curl -H "Authorization: Bearer jwt-secret-123" -H "Authorization: Basic dXNlcjpwYXNz" https://api.example.com`,
			wantGone: []string{"S3cr3t!", "cliPass", "sshSecret9", "MysqlSecret", "jwt-secret-123", "dXNlcjpwYXNz"},
			wantKeep: []string{"--from-literal=db_pass=" + auditRedactedPlaceholder, "--password=" + auditRedactedPlaceholder, "Authorization: Bearer " + auditRedactedPlaceholder, "Authorization: Basic " + auditRedactedPlaceholder},
		},
		{
			name:     "url_userinfo_and_query_secrets",
			in:       `curl "https://admin:TopSecretPW@harbor.local/api?token=tok123&api_key=ak99&page=1"`,
			wantGone: []string{"TopSecretPW", "tok123", "ak99"},
			wantKeep: []string{"https://admin:" + auditRedactedPlaceholder + "@harbor.local/api", "token=" + auditRedactedPlaceholder, "api_key=" + auditRedactedPlaceholder, "page=1"},
		},
		{
			name: "kubeconfig_and_etc_shadow_hashes",
			in: strings.Join([]string{
				"users:",
				"- name: kubernetes-admin",
				"  user:",
				"    client-certificate-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tQUJDMTIz",
				"    client-key-data: LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLVhZWjk4Nw==",
				"    token: eyJhbGciOiJSUzI1NiIsImtpZCI6InRlc3QifQ.secretpayload.sig",
				"root:$6$saltsalt1234$ABCDEF1234567890abcdef./ghijklmnop:19000:0:99999:7:::",
				"ops:$5$rounds=5000$mysalt$1234567890abcdefGHIJKLMN:19000:0:99999:7:::",
				"legacy:$1$md5salt$abcdefghijklmnop123456:19000:0:99999:7:::",
				"modern:$y$j9T$yescryptsalt$abcdef1234567890./xyz:19000:0:99999:7:::",
				"safe_line: echo $1 $2 status=ok",
			}, "\n"),
			wantGone: []string{
				"LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tQUJDMTIz",
				"LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLVhZWjk4Nw==",
				"secretpayload",
				"ABCDEF1234567890abcdef",
				"1234567890abcdefGHIJKLMN",
				"abcdefghijklmnop123456",
				"yescryptsalt",
			},
			wantKeep: []string{
				"client-certificate-data: " + auditRedactedPlaceholder,
				"client-key-data: " + auditRedactedPlaceholder,
				"token: " + auditRedactedPlaceholder,
				"root:" + auditRedactedPlaceholder + ":19000",
				"ops:" + auditRedactedPlaceholder + ":19000",
				"legacy:" + auditRedactedPlaceholder + ":19000",
				"modern:" + auditRedactedPlaceholder + ":19000",
				"safe_line: echo $1 $2 status=ok",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeAuditText(tc.in)
			for _, g := range tc.wantGone {
				if strings.Contains(got, g) {
					t.Fatalf("SanitizeAuditText leaked secret %q in output:\n%s", g, got)
				}
			}
			for _, k := range tc.wantKeep {
				if !strings.Contains(got, k) {
					t.Fatalf("SanitizeAuditText missing expected substring %q in output:\n%s", k, got)
				}
			}
		})
	}
}

func TestSanitizeAuditInput_RecursiveAndBenignFields(t *testing.T) {
	raw := map[string]any{
		"namespace":   "prod",
		"secret_name": "app-db-secret",
		"secret_type": "Opaque",
		"ticket_id":   "oob-1234",
		"password":    "plain-pw",
		"api_key":     "sk-test-123",
		"values": map[string]any{
			"DB_PASS": "super-secret",
		},
		"stringData": map[string]any{
			"JWT": "jwt-val",
		},
		"data": map[string]any{
			"RAW": "raw-val",
		},
		"nested": map[string]any{
			"access_token": "tok-abc",
			"command":      "curl -H 'Authorization: Bearer bear123' https://u:p123@host/x",
		},
		"items": []any{
			map[string]any{"secret": "s-1", "name": "ok-item"},
		},
	}

	sanitized, ok := SanitizeAuditInput(raw).(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", SanitizeAuditInput(raw))
	}
	if sanitized["secret_name"] != "app-db-secret" || sanitized["secret_type"] != "Opaque" || sanitized["ticket_id"] != "oob-1234" {
		t.Fatalf("benign fields unexpectedly modified: %+v", sanitized)
	}
	for _, k := range []string{"password", "api_key", "values", "stringData", "data"} {
		if sanitized[k] != auditRedactedPlaceholder {
			t.Fatalf("expected key %q redacted, got %#v", k, sanitized[k])
		}
	}
	nested := sanitized["nested"].(map[string]any)
	if nested["access_token"] != auditRedactedPlaceholder {
		t.Fatalf("expected nested access_token redacted, got %#v", nested["access_token"])
	}
	cmdStr := nested["command"].(string)
	if strings.Contains(cmdStr, "bear123") || strings.Contains(cmdStr, "p123") {
		t.Fatalf("expected nested command string sanitized, got %q", cmdStr)
	}
	items := sanitized["items"].([]any)
	item0 := items[0].(map[string]any)
	if item0["secret"] != auditRedactedPlaceholder || item0["name"] != "ok-item" {
		t.Fatalf("expected slice item sanitized properly, got %+v", item0)
	}
	// Ensure original input map was not mutated in place
	if raw["password"] != "plain-pw" {
		t.Fatal("SanitizeAuditInput mutated original input map")
	}
}

func TestHostAuditAppendClassifiesFirstThenSanitizes(t *testing.T) {
	auditLog := NewHostAuditLog(filepath.Join(t.TempDir(), "host_audit.jsonl"))
	auditLog.Append(HostAuditEntry{
		HostID:  "h-1",
		Action:  "ai_exec",
		Command: "mysql -u root -pMySecret99 -e 'show databases'",
	})
	auditLog.Append(HostAuditEntry{
		HostID:  "h-1",
		Action:  "ai_exec",
		Command: "rm -rf /* && echo password=leakme",
	})

	total, items := auditLog.List("", "h-1", "", "", 1, 10)
	if total != 2 || len(items) != 2 {
		t.Fatalf("expected 2 entries, got total=%d len=%d", total, len(items))
	}
	// Newest first
	if items[0].RiskLevel != "high_risk_blocked" {
		t.Fatalf("expected raw rm -rf / to classify as high_risk_blocked before sanitization, got %q", items[0].RiskLevel)
	}
	if strings.Contains(items[0].Command, "leakme") {
		t.Fatalf("expected stored command sanitized, got %q", items[0].Command)
	}
	if strings.Contains(items[1].Command, "MySecret99") || !strings.Contains(items[1].Command, auditRedactedPlaceholder) {
		t.Fatalf("expected mysql password redacted in stored command, got %q", items[1].Command)
	}
}

func TestDetectHostK8sBypassCommandAndClassifyRisk(t *testing.T) {
	bypassCases := []string{
		"kubectl apply -f deploy.yaml",
		"kubectl -n prod delete pod api-0",
		"kubectl --namespace=prod rollout restart deployment/api",
		"helm upgrade --install redis ./chart -n cache",
		"helm uninstall app -n prod",
		"cat /etc/kubernetes/admin.conf",
		"KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl get pods",
	}
	for _, cmd := range bypassCases {
		reason, matched := DetectHostK8sBypassCommand(cmd)
		if !matched || reason == "" {
			t.Fatalf("expected DetectHostK8sBypassCommand(%q) to match", cmd)
		}
		level, _, shouldBlock := ClassifyHostCommandRisk(cmd)
		if level != "warning" || shouldBlock {
			t.Fatalf("expected ClassifyHostCommandRisk(%q) = warning, shouldBlock=false, got level=%q shouldBlock=%v", cmd, level, shouldBlock)
		}
	}

	nonBypassCases := []string{
		"kubectl get pods -A",
		"kubectl rollout status deployment/api -n prod",
		"kubectl rollout history deployment/api -n prod",
		"helm list -A",
		"systemctl status kubelet",
	}
	for _, cmd := range nonBypassCases {
		if reason, matched := DetectHostK8sBypassCommand(cmd); matched {
			t.Fatalf("did not expect DetectHostK8sBypassCommand(%q) to match, got %q", cmd, reason)
		}
	}

	// Physical rules must still hard-block even when combined with kubectl/admin.conf
	level, _, shouldBlock := ClassifyHostCommandRisk("rm -rf /* && kubectl get pods")
	if level != "high_risk_blocked" || !shouldBlock {
		t.Fatalf("expected physical block to take precedence, got level=%q shouldBlock=%v", level, shouldBlock)
	}
}

func TestAgentAuditAppendSanitizesToolInput(t *testing.T) {
	audit := NewAgentAuditLog(filepath.Join(t.TempDir(), "agent_audit.jsonl"))
	audit.Append(AgentAuditEntry{
		SessionID: "s-1",
		ToolName:  "mcp__kubea__host_exec",
		ToolInput: map[string]any{
			"host":     "h-1",
			"command":  "export AWS_SECRET_ACCESS_KEY=secret123 && echo ok",
			"password": "secret-field",
		},
	})
	total, items := audit.List("s-1", "", "", 1, 10)
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected 1 agent audit entry, got %d", total)
	}
	inp, ok := items[0].ToolInput.(map[string]any)
	if !ok {
		t.Fatalf("expected map ToolInput, got %T", items[0].ToolInput)
	}
	if inp["password"] != auditRedactedPlaceholder {
		t.Fatalf("expected password redacted, got %#v", inp["password"])
	}
	cmd, _ := inp["command"].(string)
	if strings.Contains(cmd, "secret123") || !strings.Contains(cmd, auditRedactedPlaceholder) {
		t.Fatalf("expected command secret redacted, got %q", cmd)
	}
}
