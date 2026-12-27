package service

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostStore_CreateHostWithCloneAndLatestChangeSummary(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "hosts.json")
	hs, err := NewHostStore(storePath)
	if err != nil {
		t.Fatalf("NewHostStore: %v", err)
	}

	cred, err := hs.CreateCredential(HostCredential{
		Name:     "prod-ssh",
		Username: "ops",
		AuthType: "password",
		Password: "cred-secret-password",
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	// 1. 源主机（inline 密码）
	srcPass, err := hs.CreateHost(HostAsset{
		Name:     "node-a",
		IP:       "10.0.0.10",
		Port:     22,
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
		Password: "inline-password-123",
	})
	if err != nil {
		t.Fatalf("CreateHost inline password: %v", err)
	}

	// 2. 克隆 inline 密码主机（不返回明文密码，但服务端内部成功继承）
	clonedPass, err := hs.CreateHostWithClone(HostAsset{
		Name:     "node-a-copy",
		IP:       "10.0.0.11",
		Port:     22,
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
		Password: "",
	}, srcPass.ID)
	if err != nil {
		t.Fatalf("CreateHostWithClone inline password: %v", err)
	}
	if clonedPass.Password != "" {
		t.Fatalf("CreateHostWithClone returned plaintext password: %q", clonedPass.Password)
	}
	if !clonedPass.HasSecret {
		t.Fatalf("expected cloned host HasSecret=true")
	}
	resolvedPass, err := hs.ResolveHostAuth(clonedPass.ID)
	if err != nil {
		t.Fatalf("ResolveHostAuth(clonedPass): %v", err)
	}
	if resolvedPass.Password != "inline-password-123" || resolvedPass.Username != "root" {
		t.Fatalf("unexpected resolved inline password auth: %+v", resolvedPass)
	}

	// 3. 克隆并覆盖新密码
	clonedOverride, err := hs.CreateHostWithClone(HostAsset{
		Name:     "node-a-override",
		IP:       "10.0.0.12",
		Port:     22,
		AuthMode: "inline",
		Username: "admin",
		AuthType: "password",
		Password: "new-password-456",
	}, srcPass.ID)
	if err != nil {
		t.Fatalf("CreateHostWithClone override: %v", err)
	}
	resolvedOverride, err := hs.ResolveHostAuth(clonedOverride.ID)
	if err != nil {
		t.Fatalf("ResolveHostAuth(clonedOverride): %v", err)
	}
	if resolvedOverride.Password != "new-password-456" || resolvedOverride.Username != "admin" {
		t.Fatalf("expected overridden credentials, got %+v", resolvedOverride)
	}

	// 4. 克隆 inline 私钥 + passphrase 主机
	srcKey, err := hs.CreateHost(HostAsset{
		Name:       "node-key",
		IP:         "10.0.0.20",
		Port:       2222,
		AuthMode:   "inline",
		Username:   "ubuntu",
		AuthType:   "private_key",
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nFAKEKEY\n-----END OPENSSH PRIVATE KEY-----",
		Passphrase: "key-passphrase",
	})
	if err != nil {
		t.Fatalf("CreateHost inline key: %v", err)
	}
	clonedKey, err := hs.CreateHostWithClone(HostAsset{
		Name:     "node-key-copy",
		IP:       "10.0.0.21",
		Port:     2222,
		AuthMode: "inline",
		AuthType: "private_key",
	}, srcKey.ID)
	if err != nil {
		t.Fatalf("CreateHostWithClone inline key: %v", err)
	}
	resolvedKey, err := hs.ResolveHostAuth(clonedKey.ID)
	if err != nil {
		t.Fatalf("ResolveHostAuth(clonedKey): %v", err)
	}
	if resolvedKey.PrivateKey == "" || resolvedKey.Passphrase != "key-passphrase" || resolvedKey.Username != "ubuntu" {
		t.Fatalf("unexpected cloned private key resolution: %+v", resolvedKey)
	}

	// 5. credential 模式克隆
	clonedCred, err := hs.CreateHostWithClone(HostAsset{
		Name:         "node-cred-copy",
		IP:           "10.0.0.30",
		Port:         22,
		AuthMode:     "credential",
		CredentialID: cred.ID,
	}, srcPass.ID)
	if err != nil {
		t.Fatalf("CreateHostWithClone credential mode: %v", err)
	}
	if clonedCred.CredentialID != cred.ID || !clonedCred.HasSecret {
		t.Fatalf("expected credential host clone, got %+v", clonedCred)
	}

	// 6. 源主机不存在时报错
	if _, err := hs.CreateHostWithClone(HostAsset{
		Name:     "bad-clone",
		IP:       "10.0.0.99",
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
	}, "nonexistent-host-id"); err == nil {
		t.Fatalf("expected error cloning from nonexistent host")
	}

	// 7. LatestChangeSummary & ListHostsFresh 反映最新变更
	cnt, latest := hs.LatestChangeSummary()
	if cnt != 6 || latest.IsZero() {
		t.Fatalf("unexpected LatestChangeSummary: count=%d latest=%v", cnt, latest)
	}
	prevLatest := latest
	time.Sleep(5 * time.Millisecond)
	if err := hs.DeleteHost(clonedCred.ID); err != nil {
		t.Fatalf("DeleteHost: %v", err)
	}
	cntAfterDelete, latestAfterDelete := hs.LatestChangeSummary()
	if cntAfterDelete != 5 || !latestAfterDelete.After(prevLatest) {
		t.Fatalf("expected LatestChangeSummary advance after DeleteHost: count=%d latest=%v prev=%v", cntAfterDelete, latestAfterDelete, prevLatest)
	}
	if got := len(hs.ListHostsFresh()); got != 5 {
		t.Fatalf("ListHostsFresh count = %d, want 5", got)
	}
}

func TestBuildHostInventoryRefreshHint(t *testing.T) {
	origHosts := Hosts
	t.Cleanup(func() { Hosts = origHosts })

	hs, err := NewHostStore(filepath.Join(t.TempDir(), "hosts.json"))
	if err != nil {
		t.Fatalf("NewHostStore: %v", err)
	}
	Hosts = hs

	sessBase := time.Now().UTC().Add(-2 * time.Minute)
	if _, err := hs.CreateHost(HostAsset{
		Name:     "node-fresh",
		IP:       "10.1.0.10",
		Port:     22,
		AuthMode: "inline",
		Username: "root",
		AuthType: "password",
		Password: "pw",
	}); err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	// 非续聊会话不注入提示
	if hint := buildHostInventoryRefreshHint(&AgentSession{UpdatedAtTime: sessBase}, nil); hint != "" {
		t.Fatalf("expected empty hint when SdkSessionID is empty, got %q", hint)
	}

	// 主机变更早于会话更新时间时不注入提示
	futureSess := &AgentSession{
		SdkSessionID:  "sdk-1",
		UpdatedAtTime: time.Now().UTC().Add(2 * time.Minute),
	}
	if hint := buildHostInventoryRefreshHint(futureSess, nil); hint != "" {
		t.Fatalf("expected empty hint when session is newer than host mutation, got %q", hint)
	}

	// 无 list_hosts 权限时不注入提示
	restrictedScope := &AgentExecutionScope{
		IsSuperAdmin:    false,
		AllowedMCPTools: []string{"mcp__kubea__list_clusters"},
	}
	resumedSess := &AgentSession{
		SdkSessionID:  "sdk-1",
		UpdatedAtTime: sessBase,
	}
	if hint := buildHostInventoryRefreshHint(resumedSess, restrictedScope); hint != "" {
		t.Fatalf("expected empty hint when scope disallows list_hosts, got %q", hint)
	}

	// 具备 list_hosts 权限且主机晚于会话更新时间时注入提示
	allowedScope := &AgentExecutionScope{
		IsSuperAdmin:    false,
		AllowedMCPTools: []string{"mcp__kubea__list_hosts"},
	}
	hint := buildHostInventoryRefreshHint(resumedSess, allowedScope)
	if !strings.Contains(hint, "list_hosts") || !strings.Contains(hint, "1 台主机") {
		t.Fatalf("unexpected refresh hint: %q", hint)
	}

	// 超级管理员同样注入提示
	adminHint := buildHostInventoryRefreshHint(resumedSess, &AgentExecutionScope{IsSuperAdmin: true})
	if !strings.Contains(adminHint, "list_hosts") {
		t.Fatalf("expected refresh hint for superadmin, got %q", adminHint)
	}

	// HA 切片差异检测（覆盖跨副本删除场景）
	a := []HostAsset{{ID: "h1", UpdatedAt: "2026-11-27T00:00:00Z"}, {ID: "h2", UpdatedAt: "2026-11-27T00:00:00Z"}}
	if hostsSliceChanged(a, []HostAsset{{ID: "h1", UpdatedAt: "2026-11-27T00:00:00Z"}, {ID: "h2", UpdatedAt: "2026-11-27T00:00:00Z"}}) {
		t.Fatalf("expected identical host slices to report unchanged")
	}
	if !hostsSliceChanged(a, []HostAsset{{ID: "h1", UpdatedAt: "2026-11-27T00:00:00Z"}}) {
		t.Fatalf("expected deleted host in HA reload to report changed")
	}
}
