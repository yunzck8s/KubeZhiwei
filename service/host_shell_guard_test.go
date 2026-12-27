package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type shellGuardGoldenFile struct {
	SchemaVersion int                    `json:"schema_version"`
	Description   string                 `json:"description"`
	Cases         []shellGuardGoldenCase `json:"cases"`
}

type shellGuardGoldenCase struct {
	ID                    string `json:"id"`
	Description           string `json:"description"`
	Command               string `json:"command"`
	Target                string `json:"target"`
	IsSuperAdmin          bool   `json:"is_super_admin"`
	AllowAllNamespaces    bool   `json:"allow_all_namespaces"`
	ExpectedTier          int    `json:"expected_tier"`
	ExpectedDecision      string `json:"expected_decision"`
	ExpectedHardBlocked   bool   `json:"expected_hard_blocked"`
	ExpectedHostK8sBypass bool   `json:"expected_host_k8s_bypass"`
}

func TestHostShellGuardGoldenCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "shell_guard_cases.json"))
	if err != nil {
		t.Fatalf("read golden fixture failed: %v", err)
	}
	var fixture shellGuardGoldenFile
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal golden fixture failed: %v", err)
	}
	if len(fixture.Cases) != 146 {
		t.Fatalf("expected 146 golden cases, got %d", len(fixture.Cases))
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			report := ClassifyShellCommand(tc.Command, ShellGuardOptions{
				Target:             tc.Target,
				IsSuperAdmin:       tc.IsSuperAdmin,
				AllowAllNamespaces: tc.AllowAllNamespaces,
			})
			if report.Tier != tc.ExpectedTier {
				t.Errorf("tier mismatch: got %d want %d (cmd=%q reason=%q summary=%q)", report.Tier, tc.ExpectedTier, tc.Command, report.Reason, report.AstSummary)
			}
			if report.Decision != tc.ExpectedDecision {
				t.Errorf("decision mismatch: got %q want %q (cmd=%q reason=%q)", report.Decision, tc.ExpectedDecision, tc.Command, report.Reason)
			}
			if report.HardBlocked != tc.ExpectedHardBlocked {
				t.Errorf("hard_blocked mismatch: got %v want %v (cmd=%q reason=%q)", report.HardBlocked, tc.ExpectedHardBlocked, tc.Command, report.Reason)
			}
			if report.HostK8sBypass != tc.ExpectedHostK8sBypass {
				t.Errorf("host_k8s_bypass mismatch: got %v want %v (cmd=%q bypass_reason=%q)", report.HostK8sBypass, tc.ExpectedHostK8sBypass, tc.Command, report.HostK8sBypassReason)
			}
			if report.Binaries == nil || report.TouchedPaths == nil || report.Redirections == nil || report.Flags == nil {
				t.Errorf("report slices must be non-nil")
			}
			if report.Tier == 2 && !report.RequireHoldConfirm {
				t.Errorf("expected Tier 2 report to set RequireHoldConfirm=true")
			}
		})
	}
}

func TestHostShellGuardFailClosedAndEdgeCases(t *testing.T) {
	// Parse error -> fail-closed Tier 2 ask
	parseErr := ClassifyShellCommand("if [ 1 -eq 1 ; then echo broken", ShellGuardOptions{Target: ShellTargetHostExec})
	if parseErr.Tier != 2 || parseErr.Decision != ShellGuardDecisionAsk || parseErr.HardBlocked || !parseErr.IsGrayzone || !parseErr.RequireHoldConfirm {
		t.Fatalf("parse error must fail closed to Tier 2 ask, got %+v", parseErr)
	}

	// Oversized input -> fail-closed Tier 2 ask
	huge := "echo " + strings.Repeat("a", MaxShellGuardInputBytes+10)
	over := ClassifyShellCommand(huge, ShellGuardOptions{Target: ShellTargetHostExec})
	if over.Tier != 2 || over.Decision != ShellGuardDecisionAsk || !over.IsGrayzone {
		t.Fatalf("oversized input must fail closed to Tier 2 ask, got %+v", over)
	}

	// Fork bomb -> Tier 3 hard-blocked
	bomb := ClassifyShellCommand(":(){ :|:& };:", ShellGuardOptions{Target: ShellTargetHostExec, IsSuperAdmin: true})
	if bomb.Tier != 3 || bomb.Decision != ShellGuardDecisionDeny || !bomb.HardBlocked {
		t.Fatalf("fork bomb must be Tier 3 hard-blocked, got %+v", bomb)
	}

	// Empty command -> Tier 0 allow
	empty := ClassifyShellCommand("   ", ShellGuardOptions{Target: ShellTargetHostExec})
	if empty.Tier != 0 || empty.Decision != ShellGuardDecisionAllow {
		t.Fatalf("empty command should be Tier 0 allow, got %+v", empty)
	}
}

func TestIsSensitiveHostFilePath(t *testing.T) {
	blockedAlways := []string{
		"/etc/shadow",
		"/etc/../etc/shadow",
		"/etc/gshadow",
		"/etc/sudoers",
		"/etc/sudoers.d/wheel",
		"/root/.ssh/id_rsa",
		"/home/ops/.ssh/authorized_keys",
		"~/.ssh/id_ed25519",
		"/etc/kubernetes/admin.conf",
		"/etc/kubernetes/pki/ca.key",
		"/var/lib/kubelet/pki/kubelet.key",
		"/var/lib/etcd/member/snap/db",
		"/home/ops/.kube/config",
		"/proc/1/environ",
		"/proc/self/mem",
		"/proc/42/root/etc/passwd",
		"/var/run/secrets/kubernetes.io/serviceaccount/token",
	}
	for _, p := range blockedAlways {
		if blocked, reason := IsSensitiveHostFilePath(p, true); !blocked || reason == "" {
			t.Errorf("IsSensitiveHostFilePath(%q, true) = (%v, %q), want blocked", p, blocked, reason)
		}
		if blocked, reason := IsSensitiveHostFilePath(p, false); !blocked || reason == "" {
			t.Errorf("IsSensitiveHostFilePath(%q, false) = (%v, %q), want blocked", p, blocked, reason)
		}
	}

	podLogPaths := []string{
		"/var/log/pods/other-ns_api/0.log",
		"/var/log/containers/api_other-ns_app.log",
	}
	for _, p := range podLogPaths {
		if blocked, _ := IsSensitiveHostFilePath(p, false); !blocked {
			t.Errorf("IsSensitiveHostFilePath(%q, false) expected blocked", p)
		}
		if blocked, reason := IsSensitiveHostFilePath(p, true); blocked {
			t.Errorf("IsSensitiveHostFilePath(%q, true) expected allowed, got blocked (%s)", p, reason)
		}
	}

	safePaths := []string{
		"/var/log/nginx/error.log",
		"/etc/nginx/nginx.conf",
		"/var/log/messages",
		"/tmp/diag.txt",
	}
	for _, p := range safePaths {
		if blocked, reason := IsSensitiveHostFilePath(p, false); blocked {
			t.Errorf("IsSensitiveHostFilePath(%q, false) unexpected block: %s", p, reason)
		}
	}
}
