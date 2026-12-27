package service

import (
	"path/filepath"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// InstallExternalGatewayFixture exposes isolated services to the controller integration test.
func InstallExternalGatewayFixture(t *testing.T, token string) {
	t.Helper()
	prev, audit, loopback := Agent, PlatformAudit, externalMCPAllowLoopbackInTest
	approvals := ExtMCPApprovals
	t.Cleanup(func() { ExtMCPApprovals = approvals })
	ExtMCPApprovals = NewExtMCPApprovalStore(nil)
	t.Cleanup(func() { Agent, PlatformAudit, externalMCPAllowLoopbackInTest = prev, audit, loopback })
	externalMCPAllowLoopbackInTest = true
	PlatformAudit = NewPlatformAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	plugins, ext, web, _ := newP4TestServices(t)
	Agent = &AgentService{
		cfg:            &config.AgentConfig{Enabled: true, SidecarToken: token},
		PluginSettings: plugins, ExternalMCP: ext, WebAccess: web,
	}
}
