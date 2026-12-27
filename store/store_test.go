package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSecretCipherV2AndLegacyV1Compat(t *testing.T) {
	if _, err := NewSecretCipher("   "); !errors.Is(err, ErrSecretKeyMissing) {
		t.Fatalf("expected ErrSecretKeyMissing for blank secret key, got %v", err)
	}

	c, err := NewSecretCipher("prod-v2-secret-key")
	if err != nil {
		t.Fatalf("NewSecretCipher failed: %v", err)
	}

	enc1, err := c.Encrypt("super-secret-password")
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	enc2, err := c.Encrypt("super-secret-password")
	if err != nil {
		t.Fatalf("Encrypt 2 failed: %v", err)
	}
	if !strings.HasPrefix(enc1, EncPrefixV2) || enc1 == enc2 {
		t.Fatalf("expected enc:v2: prefix with random nonces, got %q and %q", enc1, enc2)
	}

	dec, err := c.Decrypt(enc1)
	if err != nil || dec != "super-secret-password" {
		t.Fatalf("Decrypt = (%q, %v), want super-secret-password", dec, err)
	}

	// Tampered ciphertext must fail closed
	if _, err := c.Decrypt(enc1[:len(enc1)-2] + "AA"); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed on tampered payload, got %v", err)
	}

	// Empty string stays empty
	if emptyEnc, err := c.Encrypt(""); err != nil || emptyEnc != "" {
		t.Fatalf("empty Encrypt = (%q, %v)", emptyEnc, err)
	}

	// Legacy enc:v1: encrypted under old .host_master_key
	v1Cipher, err := EncryptLegacyV1ForTest("legacy-host-master-key-hex", "ssh-pass-123")
	if err != nil {
		t.Fatalf("EncryptLegacyV1ForTest failed: %v", err)
	}
	if _, err := c.Decrypt(v1Cipher); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed before adding legacy key, got %v", err)
	}
	c.AddLegacySecret("legacy-host-master-key-hex")
	reenc, changed, err := c.ReencryptToV2(v1Cipher)
	if err != nil || !changed || !strings.HasPrefix(reenc, EncPrefixV2) {
		t.Fatalf("ReencryptToV2(v1) = (%q, %v, %v)", reenc, changed, err)
	}
	if plain, err := c.Decrypt(reenc); err != nil || plain != "ssh-pass-123" {
		t.Fatalf("Decrypt reencrypted = (%q, %v)", plain, err)
	}
	if same, changed, err := c.ReencryptToV2(reenc); err != nil || changed || same != reenc {
		t.Fatalf("ReencryptToV2(v2) should be no-op, got (%v, %v)", changed, err)
	}
}

func TestIAMCatalogAndPrincipalRBAC(t *testing.T) {
	perms := BuiltinPermissionCatalog()
	if len(perms) != 61 {
		t.Fatalf("expected 61 builtin permissions, got %d", len(perms))
	}
	permSet := make(map[string]PermissionMeta, len(perms))
	for _, p := range perms {
		if _, dup := permSet[p.Code]; dup {
			t.Fatalf("duplicate permission code: %s", p.Code)
		}
		if p.ScopeLevel != ScopePlatform && p.ScopeLevel != ScopeCluster && p.ScopeLevel != ScopeNamespace {
			t.Fatalf("invalid scope level %q on perm %s", p.ScopeLevel, p.Code)
		}
		permSet[p.Code] = p
	}

	roles := BuiltinRoleCatalog()
	if len(roles) != 8 {
		t.Fatalf("expected 8 builtin roles, got %d", len(roles))
	}
	rolePermMap := make(map[string][]string, len(roles))
	for _, rl := range roles {
		rolePermMap[rl.ID] = rl.Permissions
		for _, pc := range rl.Permissions {
			if _, ok := permSet[pc]; !ok {
				t.Fatalf("role %s references unknown permission %q", rl.Code, pc)
			}
		}
	}

	// Build scoped user: cluster-viewer on TST-1 + namespace-operator on qatest/(app,jobs) + platform-viewer
	user := UserSummary{ID: "u-1", Username: "dev1", Status: UserStatusActive}
	bindings := []UserRoleBinding{
		{ID: "b1", UserID: "u-1", RoleID: "role-platform-viewer", RoleCode: "platform-viewer", RoleName: "平台只读观测员", ScopeType: ScopePlatform},
		{ID: "b2", UserID: "u-1", RoleID: "role-cluster-viewer", RoleCode: "cluster-viewer", RoleName: "集群只读观测员", ScopeType: ScopeCluster, Cluster: "TST-1", AllNamespaces: true},
		{ID: "b3", UserID: "u-1", RoleID: "role-namespace-operator", RoleCode: "namespace-operator", RoleName: "命名空间运维开发", ScopeType: ScopeNamespace, Cluster: "qatest", Namespaces: []string{"jobs", "app"}},
	}
	p := BuildPrincipalFromBindings(user, bindings, rolePermMap)

	if !p.HasPlatformPerm("host.read") || !p.HasPlatformPerm("market.read") || p.HasPlatformPerm("host.write") || p.HasPlatformPerm("market.write") {
		t.Fatalf("unexpected platform perms: %+v", p.PlatformPermissions)
	}
	if !p.HasClusterPerm("TST-1", "cluster.node.read") || p.HasClusterPerm("TST-1", "cluster.node.write") {
		t.Fatalf("unexpected TST-1 cluster perms: %+v", p.ClusterGrants["TST-1"])
	}
	if !p.AllNamespacesAllowed("TST-1", "pod.read") || p.HasNamespacePerm("TST-1", "default", "secret.value.read") {
		t.Fatalf("TST-1 cluster-viewer should read pods in all NS but not secret values")
	}
	if !p.HasNamespacePerm("qatest", "app", "pod.exec") || p.HasNamespacePerm("qatest", "kube-system", "pod.read") {
		t.Fatalf("qatest namespace scoping broken: %+v", p.ClusterGrants["qatest"])
	}
	if !p.IsClusterScopedOrSuper("TST-1") || p.IsClusterScopedOrSuper("qatest") {
		t.Fatalf("IsClusterScopedOrSuper mismatch for TST-1 / qatest")
	}
	if got := p.AllowedClusters("pod.read"); strings.Join(got, ",") != "TST-1,qatest" {
		t.Fatalf("AllowedClusters = %v, want [TST-1 qatest]", got)
	}
	if got := p.AllowedNamespaces("qatest", "workload.write"); strings.Join(got, ",") != "app,jobs" {
		t.Fatalf("AllowedNamespaces = %v, want [app jobs]", got)
	}
	if p.CompatRole() != CompatRoleAdmin {
		t.Fatalf("user with pod.exec/workload.write should map CompatRole=admin, got %s", p.CompatRole())
	}

	// Pure viewer maps to readonly
	roPrincipal := BuildPrincipalFromBindings(user, []UserRoleBinding{bindings[1]}, rolePermMap)
	if roPrincipal.CompatRole() != CompatRoleReadonly {
		t.Fatalf("cluster-viewer should map CompatRole=readonly, got %s", roPrincipal.CompatRole())
	}

	// Super admin bypasses everything
	sa := BuildPrincipalFromBindings(UserSummary{ID: "u-sa", IsSuperAdmin: true}, nil, nil)
	if !sa.AllClustersAllowed() || !sa.HasPlatformPerm("anything") || !sa.HasClusterPerm("any", "any") || !sa.HasNamespacePerm("any", "ns", "any") || !sa.IsClusterScopedOrSuper("any") {
		t.Fatalf("super-admin privilege check failed")
	}
	if sa.AllowedClusters("") == nil || sa.AllowedNamespaces("TST-1", "") == nil {
		t.Fatalf("AllowedClusters/AllowedNamespaces must never return nil slice")
	}
}

func TestRedisKeysAndMiniredisOperations(t *testing.T) {
	// Verify frozen {hash_tag} key formats and brace sanitization
	cases := map[string]string{
		RedisKeyAuthSession("abc"):                             "kubea:auth:sess:{abc}",
		RedisKeyAuthUserVersion("u-1"):                         "kubea:auth:userver:{u-1}",
		RedisKeyAuthRBAC("u-1"):                                "kubea:auth:rbac:{u-1}",
		RedisKeyAuthRateLimit("login:1.2.3.4"):                 "kubea:auth:ratelimit:{login:1.2.3.4}",
		RedisKeyAuthTicket("t1"):                               "kubea:auth:ticket:{t1}",
		RedisKeyAlertIngestQueue:                               "kubea:alert:{ingest}:queue",
		RedisKeyAlertStateLock:                                 "kubea:alert:{state}:lock",
		RedisKeyOOMLock("TST-1", "prod", "web"):                "kubea:oom:lock:{TST-1:prod:web}",
		RedisKeyOOMHookSeen("uid-1"):                           "kubea:oom:hookseen:{uid-1}",
		RedisKeyOOMPending("TST-1", "prod", "web"):             "kubea:oom:pending:{TST-1:prod:web}",
		RedisKeyAgentRemediateToken("tok1"):                    "kubea:agent:remediate_tok:{tok1}",
		RedisKeyAgentNotifyToken("tok2"):                       "kubea:agent:notify_tok:{tok2}",
		RedisKeyAgentTriageCooldown("HighErr"):                 "kubea:agent:triage_cd:{HighErr}",
		RedisKeyAgentRemediateLock("TST-1", "ns", "Dep", "ap"): "kubea:agent:remediate_lock:{TST-1:ns:Dep:ap}",
		RedisKeyAgentTitleBackfillLock():                       "kubea:agent:{title_backfill}:lock",
		RedisKeyAuditHostCount("summary"):                      "kubea:audit:{host_cnt}:summary",
		RedisKeyAgentTurnMeta("s-1"):                           "kubea:agent:turn:{s-1}:meta:v4",
		RedisKeyAgentTurnMetaV3("s-1"):                         "kubea:agent:turn:{s-1}:meta:v3",
		RedisKeyAgentTurnEvents("s-1"):                         "kubea:agent:turn:{s-1}:events",
		RedisKeyAgentTurnLeaseGen("s-1"):                       "kubea:agent:turn:{s-1}:lease_gen:v1",
		RedisKeyAgentTurnReplayCursor("s-1", "t-1"):            "kubea:agent:turn:{s-1}:replay_cursor:t-1:v1",
		RedisKeyAgentTurnLLMToken("s-1", "t-1"):                "kubea:agent:turn:{s-1}:llm_token:t-1:v1",
		RedisKeyAgentLLMRoute("tok-xyz"):                       "kubea:agent:llm_route:{tok-xyz}:v1",
		RedisKeyApmPprofDelta("TST-1", "api", "cpu"):           "kubea:apm:pprof_delta:{TST-1:api:cpu}",
		RedisKeyPulseHubState:                                  "kubea:pulsehub:{state}",
		RedisChannelInvalidate:                                 "kubea:pubsub:invalidate",
		RedisChannelAgentTurn("s-1"):                           "kubea:pubsub:turn:s-1",
		RedisChannelAgentTurnCtrl("pod-0"):                     "kubea:pubsub:turn_ctrl:v2:pod-0",
		RedisChannelOOMCancel:                                  "kubea:pubsub:oom_cancel",
		RedisKeyMarketStackLock("TST-1", "prod", "app-stack"):  "kubea:market:stack_lock:{TST-1:prod:app-stack}",
		RedisKeyMarketStorageGCLock():                          "kubea:market:{storage_gc}:lock",
		RedisKeyAgentHostExecApproval("s-1", "t-1", "tu-1"):    "kubea:agent:turn:{s-1}:host_exec_approval:t-1:tu-1:v1",
		RedisKeyAgentHostExecTier0Session("s-1", "u-1"):        "kubea:agent:turn:{s-1}:host_exec_tier0:u-1:v1",
		RedisKeyAgentHostExecConc("u-1"):                       "kubea:agent:{agent_conc}:host_exec:u-1:v1",
		RedisKeyAuditIngestStreamV2:                            "kubea:audit:{ingest_v2}:stream",
		RedisKeyAuditIngestDLQV2:                               "kubea:audit:{ingest_v2}:dlq",
		RedisKeyAgentPromptSuggestion("s-1", "u-1"):            "kubea:agent:prompt_sugg:{s-1}:u-1:v1",
		RedisKeyAuditStreamAgentV3:                             "kubea:audit:{agent_v3}:stream",
		RedisKeyAuditDLQAgentV3:                                "kubea:audit:{agent_v3}:dlq",
		RedisKeyAgentMemoryDreamProgress("digest"):             "kubea:agent:{memory_dream}:progress:v1:digest",
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("redis key mismatch: got %q, want %q", got, want)
		}
	}
	if got := RedisKeyAuthSession("a{b}c"); got != "kubea:auth:sess:{a_b_c}" {
		t.Fatalf("brace sanitization failed: %q", got)
	}
	if got := RedisKeyMarketStackLock("a{b}", "n}s", "inst"); got != "kubea:market:stack_lock:{a_b_:n_s:inst}" {
		t.Fatalf("stack lock brace sanitization failed: %q", got)
	}
	if got := RedisKeyAgentPromptSuggestion("s{1}", "u}2"); got != "kubea:agent:prompt_sugg:{s_1_}:u_2:v1" {
		t.Fatalf("prompt suggestion brace sanitization failed: %q", got)
	}
	if !RedisKeyHasSameHashTag(RedisKeyAgentTurnActive("s-1"), RedisKeyAgentPromptSuggestion("s-1", "u-1")) {
		t.Fatalf("expected prompt suggestion key to share hash tag with turn active key")
	}

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()
	ctx := context.Background()

	if err := rs.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	// Distributed lock SET NX PX + Lua DEL
	lockKey := RedisKeyOOMLock("TST-1", "prod", "svc")
	ok, err := rs.AcquireLock(ctx, lockKey, "pod-a", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock failed: ok=%v err=%v", ok, err)
	}
	ok2, err := rs.AcquireLock(ctx, lockKey, "pod-b", 10*time.Second)
	if err != nil || ok2 {
		t.Fatalf("second AcquireLock should fail while held: ok=%v err=%v", ok2, err)
	}
	releasedWrong, err := rs.ReleaseLock(ctx, lockKey, "pod-b")
	if err != nil || releasedWrong {
		t.Fatalf("wrong holder must not release lock: released=%v err=%v", releasedWrong, err)
	}
	renewed, err := rs.RenewLock(ctx, lockKey, "pod-a", 20*time.Second)
	if err != nil || !renewed {
		t.Fatalf("RenewLock failed: %v %v", renewed, err)
	}
	releasedRight, err := rs.ReleaseLock(ctx, lockKey, "pod-a")
	if err != nil || !releasedRight {
		t.Fatalf("ReleaseLock failed: %v %v", releasedRight, err)
	}

	// Ticket GETDEL one-time consume
	tKey := RedisKeyAuthTicket("tk-1")
	if err := rs.IssueTicket(ctx, tKey, `{"uid":"u-1"}`, 30*time.Second); err != nil {
		t.Fatalf("IssueTicket failed: %v", err)
	}
	val, err := rs.ConsumeTicket(ctx, tKey)
	if err != nil || val != `{"uid":"u-1"}` {
		t.Fatalf("ConsumeTicket = (%q, %v)", val, err)
	}
	if _, err := rs.ConsumeTicket(ctx, tKey); !errors.Is(err, ErrRedisTicketNotFound) {
		t.Fatalf("second ConsumeTicket should fail with ErrRedisTicketNotFound, got %v", err)
	}

	// Fixed-window and sliding-window rate limiters
	fwKey := RedisKeyAuthRateLimit("fw:ip1")
	for i := 0; i < 2; i++ {
		allowed, _, _, err := rs.AllowFixedWindow(ctx, fwKey, 2, time.Minute)
		if err != nil || !allowed {
			t.Fatalf("AllowFixedWindow %d failed: allowed=%v err=%v", i, allowed, err)
		}
	}
	allowed, rem, reset, err := rs.AllowFixedWindow(ctx, fwKey, 2, time.Minute)
	if err != nil || allowed || rem != 0 || reset <= 0 {
		t.Fatalf("AllowFixedWindow 3rd should block: allowed=%v rem=%d reset=%v err=%v", allowed, rem, reset, err)
	}

	swKey := RedisKeyAuthRateLimit("sw:ip1")
	if ok, _, _, err := rs.AllowSlidingWindow(ctx, swKey, 1, time.Minute, "m1"); err != nil || !ok {
		t.Fatalf("AllowSlidingWindow 1st failed: ok=%v err=%v", ok, err)
	}
	if ok, _, _, err := rs.AllowSlidingWindow(ctx, swKey, 1, time.Minute, "m2"); err != nil || ok {
		t.Fatalf("AllowSlidingWindow 2nd should block: ok=%v err=%v", ok, err)
	}

	// PubSub round-trip
	ps := rs.Subscribe(ctx, RedisChannelInvalidate)
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		t.Fatalf("PubSub subscribe ack failed: %v", err)
	}
	if err := rs.Publish(ctx, RedisChannelInvalidate, map[string]string{"kind": "rbac", "user_id": "u-1"}); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	ch := ps.Channel()
	select {
	case msg := <-ch:
		if !strings.Contains(msg.Payload, `"user_id":"u-1"`) {
			t.Fatalf("unexpected PubSub payload: %q", msg.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PubSub message")
	}
}

func TestResolveSentinelAuth(t *testing.T) {
	// Default / nil SentinelAuth falls back to main Username/Password
	u, p := resolveSentinelAuth(config.RedisConfig{Username: "u1", Password: "p1"})
	if u != "u1" || p != "p1" {
		t.Fatalf("fallback sentinel auth = (%q, %q), want (u1, p1)", u, p)
	}
	// Explicit Sentinel credentials override main credentials
	u, p = resolveSentinelAuth(config.RedisConfig{
		Username: "u1", Password: "p1", SentinelUsername: "su", SentinelPassword: "sp",
	})
	if u != "su" || p != "sp" {
		t.Fatalf("explicit sentinel auth = (%q, %q), want (su, sp)", u, p)
	}
	// SentinelAuth=false clears sentinel credentials for unauthenticated sentinels
	noAuth := false
	u, p = resolveSentinelAuth(config.RedisConfig{
		Username: "u1", Password: "p1", SentinelUsername: "su", SentinelPassword: "sp", SentinelAuth: &noAuth,
	})
	if u != "" || p != "" {
		t.Fatalf("disabled sentinel auth = (%q, %q), want empty", u, p)
	}
}

const experienceReviewVersion = "014_zhiwei_experience_review.sql"
const sessionSubagentFlagVersion = "015_zhiwei_session_subagent_flag.sql"
const providerProtocolVersion = "016_agent_provider_protocol.sql"
const sessionEntriesVersion = "017_agent_session_entries.sql"
const auditAgentResultVersion = "018_audit_agent_result.sql"
const turnUsageAndFencingVersion = "019_agent_turn_usage_and_fencing.sql"
const turnCostStatesVersion = "021_agent_turn_cost_states.sql"
const pluginSettingsAndArtifactsVersion = "022_agent_plugin_settings_and_artifacts.sql"
const memorySearchAndLifecycleVersion = "023_agent_memory_search_and_lifecycle.sql"
const subagentTasksAndReviewsVersion = "024_agent_subagent_tasks_and_reviews.sql"
const stepsAndActionLedgerVersion = "025_agent_steps_and_action_ledger.sql"
const sessionTreeAndCheckpointsVersion = "026_agent_session_tree_and_checkpoints.sql"
const sessionWatchesVersion = "027_agent_session_watches.sql"
const externalMCPServersVersion = "028_agent_external_mcp_servers.sql"
const turnDurationsVersion = "029_agent_turn_durations.sql"
const auditActorAttributionVersion = "030_audit_actor_attribution.sql"
const hostExecScopingVersion = "031_host_exec_scoping.sql"
const memoryUpgradeVersion = "032_agent_memory_upgrade.sql"
const memoryIntegrityVersion = "033_agent_memory_integrity.sql"
const memoryV4Version = "034_agent_memory_self_correction.sql"
const shipped020Checksum = "8ed6a5f25887959d0409ad4e1f62abf19701cac1b5cfa31804e779599cc3ce85"
const shipped021Checksum = "4ae3aa0a32e0e2bf180b05e4f866c31f9627784c6b5c30337d60c6fc05cec687"
const shipped022Checksum = "c4e7a8b6f62e105d039e64266dcebb835c3d274744893dd018814d91af22f037"
const shipped023Checksum = "cda34568308d0c547d2448650c8aed7cd307cfdf9cd0befeead44e173600501e"
const shipped024Checksum = "0bce366ac78d15c08f5e96f7f2e1538e35315536a8998cd795e55c27fde640e3"
const shipped025Checksum = "850a1495b6e8b01c70714d59c9aadbfbbfe480d7a749097ac0b0cdcb3f827cbc"
const shipped026Checksum = "1f355d53ef724228e09e7d1e583a850102fcbaba33825aa39b2a6012068c3d9b"
const shipped027Checksum = "b2886ab107830c94a88a2f4e16fab68f2f50183f4cd63defe7933295495248ad"
const shipped028Checksum = "101a624afba33fa64f0a06cf17f38e184789502552c46b13b9445f8a38dd314d"
const shipped029Checksum = "17d79a518f36e13d2c4639b41a0d33f25eda6124ee7c2920e570a0e612af311b"
const shipped030Checksum = "110f28a56baa8b1ea1e79451483d2b1bcd9d4512773d699e5c1ddf507200de8e"
const shipped031Checksum = "13299436eb961b5d6f2e559b72ce6ac1f8727754e1c5d6ff5d9be73ddd49954b"
const shipped032Checksum = "21dbc4467061805d8c880a424aa962a408aa588acde9a0b66dc433d2a2d957e2"
const shipped033Checksum = "bd7396ce12fd9d87251d36e595950aa95980b4c0531fcaa8c6f13c85dd25cbf8"
const shipped034Checksum = "7cdb5308c1b022ba98dbbfd14ee66cf99ed158a2a6fd45c44a46bcd89d1df8f2"
const usageReconcileOutboxVersion = "020_agent_usage_reconcile_outbox.sql"
const shipped013Checksum = "09b98dcf22193e4a1a5b77e4c3d9804b19a4b43a0c60d0d4fe4e05e9d26619df"
const shipped014Checksum = "10c64c158ddf6033f5b74596199566b7a1dcfdeaaf04b1521b7be1ed3c770c04"
const shipped015Checksum = "a40f4714267b4ab09e758daa1efd8f72b7a63f046b69bc02a1efc49aed6471bb"
const shipped016Checksum = "43ec27b285d81d4fd1dc9b1c9d022214bc4494a2b52d1ec760fe7892d48737b1"
const shipped017Checksum = "42eb8ed8270a068fbb04b4b82b4f9700cbbce6fc046eddad793c3b9010adce52"
const shipped018Checksum = "e138022aca183e80f970aeff2c27394ef2d3b512fce8f10f84e65039883fb105"
const shipped019Checksum = "615ae99842661ad6aaa572d2ca5a323a60e5af6c17d1e98b824b7d6348b4df43"

func TestMigrationsEmbeddedDDLAndSqlmock(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatalf("ListEmbeddedMigrations failed: %v", err)
	}
	if len(migs) != 34 || migs[0].Version != "001_initial_schema.sql" || migs[1].Version != "002_perf_indexes.sql" || migs[2].Version != "003_audit_event_id.sql" || migs[3].Version != "004_trim_agent_cluster_columns.sql" || migs[4].Version != "005_trim_agent_cluster_unicode.sql" || migs[5].Version != "006_index_agent_session_owner_scope.sql" || migs[6].Version != "007_app_market.sql" || migs[7].Version != "008_app_market_task_heartbeat.sql" || migs[8].Version != "009_market_variants_and_runtime.sql" || migs[9].Version != "010_market_stack_and_async_parse.sql" || migs[10].Version != "011_market_storage_and_lifecycle.sql" || migs[11].Version != "012_agent_session_context_usage.sql" || migs[12].Version != "013_zhiwei_multiuser_quota_memory.sql" || migs[13].Version != experienceReviewVersion || migs[14].Version != sessionSubagentFlagVersion || migs[15].Version != providerProtocolVersion || migs[16].Version != sessionEntriesVersion || migs[17].Version != auditAgentResultVersion || migs[18].Version != turnUsageAndFencingVersion || migs[19].Version != usageReconcileOutboxVersion || migs[20].Version != turnCostStatesVersion || migs[21].Version != pluginSettingsAndArtifactsVersion || migs[22].Version != memorySearchAndLifecycleVersion || migs[23].Version != subagentTasksAndReviewsVersion || migs[24].Version != stepsAndActionLedgerVersion || migs[25].Version != sessionTreeAndCheckpointsVersion || migs[26].Version != sessionWatchesVersion || migs[27].Version != externalMCPServersVersion || migs[28].Version != turnDurationsVersion || migs[29].Version != auditActorAttributionVersion || migs[30].Version != hostExecScopingVersion || migs[31].Version != memoryUpgradeVersion || migs[32].Version != memoryIntegrityVersion || migs[33].Version != memoryV4Version {
		t.Fatalf("expected migrations 001..035, got %v", migs)
	}
	if !strings.Contains(migs[22].SQL, "agent_memory_reference_events") || !strings.Contains(migs[22].SQL, "agent_personal_memory_inbox") || !strings.Contains(migs[22].SQL, "agent_memory_dream_runs") || !strings.Contains(migs[22].SQL, "pg_trgm") || !strings.Contains(migs[22].SQL, "dream_enabled") {
		t.Fatalf("%s missing hybrid search/lifecycle tables or guarded pg_trgm/dream_enabled", memorySearchAndLifecycleVersion)
	}
	if stmts022 := splitSQLStatements(migs[21].SQL); len(stmts022) != 5 {
		t.Fatalf("expected 5 statements in %s, got %d", pluginSettingsAndArtifactsVersion, len(stmts022))
	}
	if !strings.Contains(migs[21].SQL, "agent_plugin_settings") || !strings.Contains(migs[21].SQL, "agent_artifact_refs") || !strings.Contains(migs[21].SQL, "idx_aar_session_created") || !strings.Contains(migs[21].SQL, "idx_aar_owner_session") || !strings.Contains(migs[21].SQL, "idx_aar_expires_at") {
		t.Fatalf("%s missing plugin settings or artifact refs table/indexes", pluginSettingsAndArtifactsVersion)
	}
	if stmts020 := splitSQLStatements(migs[19].SQL); len(stmts020) != 3 {
		t.Fatalf("expected 3 statements in %s, got %d", usageReconcileOutboxVersion, len(stmts020))
	}
	if !strings.Contains(migs[19].SQL, "agent_usage_pending_reconciliations") || !strings.Contains(migs[19].SQL, "idx_aupr_status_created") || !strings.Contains(migs[19].SQL, "idx_aupr_turn") {
		t.Fatalf("%s missing pending reconciliation outbox table or indexes", usageReconcileOutboxVersion)
	}
	if stmts019 := splitSQLStatements(migs[18].SQL); len(stmts019) != 4 {
		t.Fatalf("expected 4 statements in %s, got %d", turnUsageAndFencingVersion, len(stmts019))
	}
	if !strings.Contains(migs[18].SQL, "agent_usage_reconciliations") || !strings.Contains(migs[18].SQL, "last_turn_id") || !strings.Contains(migs[18].SQL, "last_turn_started_at") {
		t.Fatalf("%s missing reconciliation table or session fencing columns", turnUsageAndFencingVersion)
	}
	if stmts018 := splitSQLStatements(migs[17].SQL); len(stmts018) != 5 {
		t.Fatalf("expected 5 statements in %s, got %d", auditAgentResultVersion, len(stmts018))
	}
	if !strings.Contains(migs[17].SQL, "parent_tool_use_id TEXT NOT NULL DEFAULT ''") {
		t.Fatalf("%s must store parent_tool_use_id as unbounded TEXT to avoid truncating original parent IDs", auditAgentResultVersion)
	}
	if !strings.Contains(migs[17].SQL, "audit_event_id VARCHAR(128) NOT NULL DEFAULT ''") {
		t.Fatalf("%s must keep audit_event_id as VARCHAR(128) for bounded deterministic keys", auditAgentResultVersion)
	}
	if stmts016 := splitSQLStatements(migs[15].SQL); len(stmts016) != 1 {
		t.Fatalf("expected 1 statement in %s, got %d", providerProtocolVersion, len(stmts016))
	}
	if stmts017 := splitSQLStatements(migs[16].SQL); len(stmts017) != 2 {
		t.Fatalf("expected 2 statements in %s, got %d", sessionEntriesVersion, len(stmts017))
	}
	if stmts013 := splitSQLStatements(migs[12].SQL); len(stmts013) != 15 {
		t.Fatalf("expected 15 statements in 013_zhiwei_multiuser_quota_memory.sql, got %d", len(stmts013))
	}
	if stmts009 := splitSQLStatements(migs[8].SQL); len(stmts009) != 7 {
		t.Fatalf("expected 7 statements in 009_market_variants_and_runtime.sql (DO $$ block kept intact), got %d", len(stmts009))
	}
	if stmts010 := splitSQLStatements(migs[9].SQL); len(stmts010) != 13 {
		t.Fatalf("expected 13 statements in 010_market_stack_and_async_parse.sql, got %d", len(stmts010))
	}
	if stmts011 := splitSQLStatements(migs[10].SQL); len(stmts011) != 3 {
		t.Fatalf("expected 3 statements in 011_market_storage_and_lifecycle.sql, got %d", len(stmts011))
	}
	if stmts012 := splitSQLStatements(migs[11].SQL); len(stmts012) != 1 {
		t.Fatalf("expected 1 statement in 012_agent_session_context_usage.sql, got %d", len(stmts012))
	}
	if stmts002 := splitSQLStatements(migs[1].SQL); len(stmts002) != 5 {
		t.Fatalf("expected 5 CREATE INDEX statements in 002_perf_indexes.sql, got %d", len(stmts002))
	}
	if stmts003 := splitSQLStatements(migs[2].SQL); len(stmts003) != 4 {
		t.Fatalf("expected 4 statements in 003_audit_event_id.sql, got %d", len(stmts003))
	}
	if stmts004 := splitSQLStatements(migs[3].SQL); len(stmts004) != 2 {
		t.Fatalf("expected 2 UPDATE statements in 004_trim_agent_cluster_columns.sql, got %d", len(stmts004))
	}
	marketCreateCount := 0
	for _, stmt := range splitSQLStatements(migs[6].SQL) {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stmt)), "CREATE TABLE") {
			marketCreateCount++
		}
	}
	if marketCreateCount != 9 {
		t.Fatalf("expected 9 CREATE TABLE statements in 007_app_market.sql, got %d", marketCreateCount)
	}
	for _, mig := range migs {
		if strings.Contains(strings.ToUpper(mig.SQL), "CONCURRENTLY") {
			t.Fatalf("%s must NOT use CONCURRENTLY inside RunMigrations transaction", mig.Version)
		}
	}
	createCount := 0
	timestamptzCount := 0
	for _, stmt := range splitSQLStatements(migs[0].SQL) {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stmt)), "CREATE TABLE") {
			createCount++
			if strings.Contains(stmt, "AUTO_INCREMENT") || strings.Contains(stmt, "utf8mb4") || strings.Contains(stmt, "DATETIME(") {
				t.Fatalf("table DDL in %s still contains MySQL syntax: %s", migs[0].Version, stmt)
			}
			if strings.Contains(stmt, "TIMESTAMPTZ(3)") {
				timestamptzCount++
			}
		}
	}
	if createCount != 28 {
		t.Fatalf("expected 28 CREATE TABLE statements in %s, got %d", migs[0].Version, createCount)
	}
	if timestamptzCount < 25 {
		t.Fatalf("expected >= 25 tables using TIMESTAMPTZ(3), got %d", timestamptzCount)
	}
	if !strings.Contains(migs[0].SQL, "uniq_srun_active_sched") || !strings.Contains(migs[0].SQL, "WHERE status = 'running'") {
		t.Fatalf("001_initial_schema.sql missing partial unique index uniq_srun_active_sched")
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout = '60s'").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout = '30s'").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).
		WithArgs(advisoryLockKey(migrationLockName)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").
		WillReturnRows(sqlmock.NewRows([]string{"version", "checksum"}))

	for _, m := range migs {
		for _, stmt := range splitSQLStatements(m.SQL) {
			mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec("INSERT INTO schema_migrations").
			WithArgs(m.Version, m.Checksum, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
	}
	mock.ExpectCommit()

	applied, err := RunMigrations(context.Background(), db)
	if err != nil {
		t.Fatalf("RunMigrations failed: %v", err)
	}
	if len(applied) != 34 || applied[0] != "001_initial_schema.sql" || applied[1] != "002_perf_indexes.sql" || applied[2] != "003_audit_event_id.sql" || applied[3] != "004_trim_agent_cluster_columns.sql" || applied[4] != "005_trim_agent_cluster_unicode.sql" || applied[5] != "006_index_agent_session_owner_scope.sql" || applied[6] != "007_app_market.sql" || applied[7] != "008_app_market_task_heartbeat.sql" || applied[8] != "009_market_variants_and_runtime.sql" || applied[9] != "010_market_stack_and_async_parse.sql" || applied[10] != "011_market_storage_and_lifecycle.sql" || applied[11] != "012_agent_session_context_usage.sql" || applied[12] != "013_zhiwei_multiuser_quota_memory.sql" || applied[13] != experienceReviewVersion || applied[14] != sessionSubagentFlagVersion || applied[15] != providerProtocolVersion || applied[16] != sessionEntriesVersion || applied[17] != auditAgentResultVersion || applied[18] != turnUsageAndFencingVersion || applied[19] != usageReconcileOutboxVersion || applied[20] != turnCostStatesVersion || applied[21] != pluginSettingsAndArtifactsVersion || applied[22] != memorySearchAndLifecycleVersion || applied[23] != subagentTasksAndReviewsVersion || applied[24] != stepsAndActionLedgerVersion || applied[25] != sessionTreeAndCheckpointsVersion || applied[26] != sessionWatchesVersion || applied[27] != externalMCPServersVersion || applied[28] != turnDurationsVersion || applied[29] != auditActorAttributionVersion || applied[30] != hostExecScopingVersion || applied[31] != memoryUpgradeVersion || applied[32] != memoryIntegrityVersion || applied[33] != memoryV4Version {
		t.Fatalf("unexpected applied migrations: %v", applied)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestMigrationsUpgradeFrom004(t *testing.T) {
	const old004Checksum = "67c0bbbb7c93ce463f4bf02fde4c212f1ebc39d8ee3ee2f317540c0ba33232ac"
	const upgradeVersion = "005_trim_agent_cluster_unicode.sql"
	const scopeIndexVersion = "006_index_agent_session_owner_scope.sql"
	const marketVersion = "007_app_market.sql"
	const marketHeartbeatVersion = "008_app_market_task_heartbeat.sql"
	const marketVariantVersion = "009_market_variants_and_runtime.sql"
	const marketStackVersion = "010_market_stack_and_async_parse.sql"
	const marketStorageVersion = "011_market_storage_and_lifecycle.sql"
	const agentContextUsageVersion = "012_agent_session_context_usage.sql"
	const zhiweiQuotaMemoryVersion = "013_zhiwei_multiuser_quota_memory.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var upgrades []MigrationInfo
	for _, migration := range migrations {
		switch migration.Version {
		case "004_trim_agent_cluster_columns.sql":
			applied.AddRow(migration.Version, old004Checksum)
		case upgradeVersion, scopeIndexVersion, marketVersion, marketHeartbeatVersion, marketVariantVersion, marketStackVersion, marketStorageVersion, agentContextUsageVersion, zhiweiQuotaMemoryVersion, experienceReviewVersion, sessionSubagentFlagVersion, providerProtocolVersion, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version:
			upgrades = append(upgrades, migration)
		default:
			if migration.Version < upgradeVersion {
				applied.AddRow(migration.Version, migration.Checksum)
			}
		}
	}
	if len(upgrades) != 30 {
		t.Fatal("missing migrations after 004")
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, upgrade := range upgrades {
		for _, stmt := range splitSQLStatements(upgrade.SQL) {
			mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec("INSERT INTO schema_migrations").
			WithArgs(upgrade.Version, upgrade.Checksum, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
	}
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 30 || versions[0] != upgradeVersion || versions[1] != scopeIndexVersion || versions[2] != marketVersion || versions[3] != marketHeartbeatVersion || versions[4] != marketVariantVersion || versions[5] != marketStackVersion || versions[6] != marketStorageVersion || versions[7] != agentContextUsageVersion || versions[8] != zhiweiQuotaMemoryVersion || versions[9] != experienceReviewVersion || versions[10] != sessionSubagentFlagVersion || versions[11] != providerProtocolVersion || versions[12] != sessionEntriesVersion || versions[13] != auditAgentResultVersion || versions[14] != turnUsageAndFencingVersion || versions[15] != usageReconcileOutboxVersion || versions[16] != turnCostStatesVersion || versions[17] != pluginSettingsAndArtifactsVersion || versions[18] != memorySearchAndLifecycleVersion || versions[19] != subagentTasksAndReviewsVersion || versions[20] != stepsAndActionLedgerVersion || versions[21] != sessionTreeAndCheckpointsVersion || versions[22] != sessionWatchesVersion || versions[23] != externalMCPServersVersion || versions[24] != turnDurationsVersion || versions[25] != auditActorAttributionVersion || versions[26] != hostExecScopingVersion || versions[27] != memoryUpgradeVersion || versions[28] != memoryIntegrityVersion || versions[29] != memoryV4Version {
		t.Fatalf("upgrade from 004: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom006(t *testing.T) {
	const marketVersion = "007_app_market.sql"
	const marketHeartbeatVersion = "008_app_market_task_heartbeat.sql"
	const marketVariantVersion = "009_market_variants_and_runtime.sql"
	const marketStackVersion = "010_market_stack_and_async_parse.sql"
	const marketStorageVersion = "011_market_storage_and_lifecycle.sql"
	const agentContextUsageVersion = "012_agent_session_context_usage.sql"
	const zhiweiQuotaMemoryVersion = "013_zhiwei_multiuser_quota_memory.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var targets []MigrationInfo
	for _, m := range migrations {
		if m.Version > "006_index_agent_session_owner_scope.sql" {
			targets = append(targets, m)
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if len(targets) != 28 || targets[0].Version != marketVersion || targets[1].Version != marketHeartbeatVersion || targets[2].Version != marketVariantVersion || targets[3].Version != marketStackVersion || targets[4].Version != marketStorageVersion || targets[5].Version != agentContextUsageVersion || targets[6].Version != zhiweiQuotaMemoryVersion || targets[7].Version != experienceReviewVersion || targets[8].Version != sessionSubagentFlagVersion || targets[9].Version != providerProtocolVersion || targets[10].Version != sessionEntriesVersion || targets[11].Version != auditAgentResultVersion || targets[12].Version != turnUsageAndFencingVersion || targets[13].Version != usageReconcileOutboxVersion || targets[14].Version != turnCostStatesVersion || targets[15].Version != pluginSettingsAndArtifactsVersion || targets[16].Version != memorySearchAndLifecycleVersion || targets[17].Version != subagentTasksAndReviewsVersion || targets[18].Version != stepsAndActionLedgerVersion || targets[19].Version != sessionTreeAndCheckpointsVersion || targets[20].Version != sessionWatchesVersion || targets[21].Version != externalMCPServersVersion || targets[22].Version != turnDurationsVersion || targets[23].Version != auditActorAttributionVersion || targets[24].Version != hostExecScopingVersion || targets[25].Version != memoryUpgradeVersion || targets[26].Version != memoryIntegrityVersion || targets[27].Version != memoryV4Version {
		t.Fatalf("unexpected pending migrations after 006: %v", targets)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, target := range targets {
		for _, stmt := range splitSQLStatements(target.SQL) {
			mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec("INSERT INTO schema_migrations").
			WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
	}
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 28 || versions[0] != marketVersion || versions[1] != marketHeartbeatVersion || versions[2] != marketVariantVersion || versions[3] != marketStackVersion || versions[4] != marketStorageVersion || versions[5] != agentContextUsageVersion || versions[6] != zhiweiQuotaMemoryVersion || versions[7] != experienceReviewVersion || versions[8] != sessionSubagentFlagVersion || versions[9] != providerProtocolVersion || versions[10] != sessionEntriesVersion || versions[11] != auditAgentResultVersion || versions[12] != turnUsageAndFencingVersion || versions[13] != usageReconcileOutboxVersion || versions[14] != turnCostStatesVersion || versions[15] != pluginSettingsAndArtifactsVersion || versions[16] != memorySearchAndLifecycleVersion || versions[17] != subagentTasksAndReviewsVersion || versions[18] != stepsAndActionLedgerVersion || versions[19] != sessionTreeAndCheckpointsVersion || versions[20] != sessionWatchesVersion || versions[21] != externalMCPServersVersion || versions[22] != turnDurationsVersion || versions[23] != auditActorAttributionVersion || versions[24] != hostExecScopingVersion || versions[25] != memoryUpgradeVersion || versions[26] != memoryIntegrityVersion || versions[27] != memoryV4Version {
		t.Fatalf("upgrade from 006: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom005(t *testing.T) {
	const scopeIndexVersion = "006_index_agent_session_owner_scope.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == scopeIndexVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", scopeIndexVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != scopeIndexVersion {
		t.Fatalf("upgrade from 005: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom008(t *testing.T) {
	const shipped008Checksum = "52a346e364e52e9588f8df451745bd40131ac58e99dc0e247ec36a8205642e5e"
	const targetVersion = "009_market_variants_and_runtime.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == "008_app_market_task_heartbeat.sql" && m.Checksum != shipped008Checksum {
			t.Fatalf("008_app_market_task_heartbeat.sql checksum drifted: got %s, want %s", m.Checksum, shipped008Checksum)
		}
		if m.Version == targetVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", targetVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != targetVersion {
		t.Fatalf("upgrade from 008: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom009(t *testing.T) {
	const shipped009Checksum = "d675a04aaedf7fadd62cc956c6a64647bf27eeb24cf5cb8e800083af62a3f190"
	const targetVersion = "010_market_stack_and_async_parse.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == "009_market_variants_and_runtime.sql" && m.Checksum != shipped009Checksum {
			t.Fatalf("009_market_variants_and_runtime.sql checksum drifted: got %s, want %s", m.Checksum, shipped009Checksum)
		}
		if m.Version == targetVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", targetVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != targetVersion {
		t.Fatalf("upgrade from 009: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom010(t *testing.T) {
	const shipped010Checksum = "55f05e0e6526becfc9e2a30181e52e5ebe8d112a889837fa7aad99eb7316cfcd"
	const targetVersion = "011_market_storage_and_lifecycle.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == "010_market_stack_and_async_parse.sql" && m.Checksum != shipped010Checksum {
			t.Fatalf("010_market_stack_and_async_parse.sql checksum drifted: got %s, want %s", m.Checksum, shipped010Checksum)
		}
		if m.Version == targetVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", targetVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != targetVersion {
		t.Fatalf("upgrade from 010: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom011(t *testing.T) {
	const shipped011Checksum = "7332c58f57dbc2c3648b24c6be0433052a83c77dd4a622c1db5d971f496fb4bc"
	const targetVersion = "012_agent_session_context_usage.sql"

	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var target *MigrationInfo
	for i := range migrations {
		m := &migrations[i]
		if m.Version == "011_market_storage_and_lifecycle.sql" && m.Checksum != shipped011Checksum {
			t.Fatalf("011_market_storage_and_lifecycle.sql checksum drifted: got %s, want %s", m.Checksum, shipped011Checksum)
		}
		if m.Version == targetVersion {
			target = m
			continue
		}
		applied.AddRow(m.Version, m.Checksum)
	}
	if target == nil {
		t.Fatalf("missing migration %s", targetVersion)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, stmt := range splitSQLStatements(target.SQL) {
		mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO schema_migrations").
		WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || len(versions) != 1 || versions[0] != targetVersion {
		t.Fatalf("upgrade from 011: versions=%v err=%v", versions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsUpgradeFrom012(t *testing.T) {
	const shipped012Checksum = "9933429c093e9bc2c54a5db0d9b279d1df6a5e75e7b19ef6895ba80105791cd2"
	testZhiweiMigrationUpgrade(t, "012_agent_session_context_usage.sql", shipped012Checksum, "013_zhiwei_multiuser_quota_memory.sql", experienceReviewVersion, sessionSubagentFlagVersion, providerProtocolVersion, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom013(t *testing.T) {
	testZhiweiMigrationUpgrade(t, "013_zhiwei_multiuser_quota_memory.sql", shipped013Checksum, experienceReviewVersion, sessionSubagentFlagVersion, providerProtocolVersion, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom014(t *testing.T) {
	testZhiweiMigrationUpgrade(t, experienceReviewVersion, shipped014Checksum, sessionSubagentFlagVersion, providerProtocolVersion, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom015(t *testing.T) {
	testZhiweiMigrationUpgrade(t, sessionSubagentFlagVersion, shipped015Checksum, providerProtocolVersion, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom016(t *testing.T) {
	testZhiweiMigrationUpgrade(t, providerProtocolVersion, shipped016Checksum, sessionEntriesVersion, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom017(t *testing.T) {
	testZhiweiMigrationUpgrade(t, sessionEntriesVersion, shipped017Checksum, auditAgentResultVersion, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom018(t *testing.T) {
	testZhiweiMigrationUpgrade(t, auditAgentResultVersion, shipped018Checksum, turnUsageAndFencingVersion, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom019(t *testing.T) {
	testZhiweiMigrationUpgrade(t, turnUsageAndFencingVersion, shipped019Checksum, usageReconcileOutboxVersion, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom020(t *testing.T) {
	testZhiweiMigrationUpgrade(t, usageReconcileOutboxVersion, shipped020Checksum, turnCostStatesVersion, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom021(t *testing.T) {
	testZhiweiMigrationUpgrade(t, turnCostStatesVersion, shipped021Checksum, pluginSettingsAndArtifactsVersion, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom022(t *testing.T) {
	testZhiweiMigrationUpgrade(t, pluginSettingsAndArtifactsVersion, shipped022Checksum, memorySearchAndLifecycleVersion, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom023(t *testing.T) {
	testZhiweiMigrationUpgrade(t, memorySearchAndLifecycleVersion, shipped023Checksum, subagentTasksAndReviewsVersion, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom024(t *testing.T) {
	testZhiweiMigrationUpgrade(t, subagentTasksAndReviewsVersion, shipped024Checksum, stepsAndActionLedgerVersion, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom025(t *testing.T) {
	testZhiweiMigrationUpgrade(t, stepsAndActionLedgerVersion, shipped025Checksum, sessionTreeAndCheckpointsVersion, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom026(t *testing.T) {
	testZhiweiMigrationUpgrade(t, sessionTreeAndCheckpointsVersion, shipped026Checksum, sessionWatchesVersion, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom027(t *testing.T) {
	testZhiweiMigrationUpgrade(t, sessionWatchesVersion, shipped027Checksum, externalMCPServersVersion, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom028(t *testing.T) {
	testZhiweiMigrationUpgrade(t, externalMCPServersVersion, shipped028Checksum, turnDurationsVersion, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom029(t *testing.T) {
	testZhiweiMigrationUpgrade(t, turnDurationsVersion, shipped029Checksum, auditActorAttributionVersion, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom030(t *testing.T) {
	testZhiweiMigrationUpgrade(t, auditActorAttributionVersion, shipped030Checksum, hostExecScopingVersion, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom031(t *testing.T) {
	testZhiweiMigrationUpgrade(t, hostExecScopingVersion, shipped031Checksum, memoryUpgradeVersion, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom032(t *testing.T) {
	testZhiweiMigrationUpgrade(t, memoryUpgradeVersion, shipped032Checksum, memoryIntegrityVersion, memoryV4Version)
}

func TestMigrationsUpgradeFrom033(t *testing.T) {
	testZhiweiMigrationUpgrade(t, memoryIntegrityVersion, shipped033Checksum, memoryV4Version)
}

func TestMigrations033DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig033 *MigrationInfo
	for i := range migs {
		if migs[i].Version == memoryUpgradeVersion {
			mig033 = &migs[i]
			break
		}
	}
	if mig033 == nil {
		t.Fatalf("missing embedded migration %s", memoryUpgradeVersion)
	}
	if stmts := splitSQLStatements(mig033.SQL); len(stmts) != 4 {
		t.Fatalf("expected 4 statements in %s, got %d", memoryUpgradeVersion, len(stmts))
	}
	for _, want := range []string{
		"ALTER TABLE user_ai_preferences",
		"memory_auto_write BOOLEAN NOT NULL DEFAULT FALSE",
		"post_turn_extract_enabled BOOLEAN NOT NULL DEFAULT TRUE",
		"ALTER TABLE agent_troubleshooting_experiences",
		"verified_at TIMESTAMPTZ(3)",
		"quarantined_at TIMESTAMPTZ(3)",
		"quarantine_reason TEXT NOT NULL DEFAULT ''",
		"CREATE TABLE IF NOT EXISTS agent_turn_memory_recalls",
		"recalls_json JSONB NOT NULL DEFAULT '[]'::jsonb",
		"saved_json JSONB NOT NULL DEFAULT '[]'::jsonb",
		"PRIMARY KEY (session_id, turn_id)",
		"idx_atmr_session_created",
		"TIMESTAMPTZ(3)",
	} {
		if !strings.Contains(mig033.SQL, want) {
			t.Fatalf("%s missing %q", memoryUpgradeVersion, want)
		}
	}
	upper := strings.ToUpper(mig033.SQL)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("%s must not use CONCURRENTLY", memoryUpgradeVersion)
	}
	if strings.Contains(upper, "AUTO_INCREMENT") || strings.Contains(upper, "UTF8MB4") || strings.Contains(upper, "DATETIME(") {
		t.Fatalf("%s contains MySQL syntax", memoryUpgradeVersion)
	}
}

func TestMigrations031And032DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	byVer := make(map[string]MigrationInfo, len(migs))
	for _, m := range migs {
		byVer[m.Version] = m
	}
	mig031, ok := byVer[auditActorAttributionVersion]
	if !ok {
		t.Fatalf("missing embedded migration %s", auditActorAttributionVersion)
	}
	if stmts := splitSQLStatements(mig031.SQL); len(stmts) != 8 {
		t.Fatalf("expected 8 statements in %s, got %d", auditActorAttributionVersion, len(stmts))
	}
	for _, want := range []string{
		"ALTER TABLE audit_platform_logs",
		"actor_type", "via_agent", "session_id", "turn_id", "tool_use_id", "tool_name",
		"idx_audit_platform_session_ts", "idx_audit_platform_user_via_ts",
		"ALTER TABLE audit_agent_logs",
		"source_ip", "target_kind", "target_namespace", "target_name",
		"idx_audit_agent_turn_ts", "idx_audit_agent_tool_use",
		"ALTER TABLE audit_host_logs",
		"risk_tier", "approval_mode", "idx_audit_host_session_ts",
	} {
		if !strings.Contains(mig031.SQL, want) {
			t.Fatalf("%s missing %q", auditActorAttributionVersion, want)
		}
	}

	mig032, ok := byVer[hostExecScopingVersion]
	if !ok {
		t.Fatalf("missing embedded migration %s", hostExecScopingVersion)
	}
	if stmts := splitSQLStatements(mig032.SQL); len(stmts) != 3 {
		t.Fatalf("expected 3 statements in %s, got %d", hostExecScopingVersion, len(stmts))
	}
	for _, want := range []string{
		"ALTER TABLE host_assets",
		"cluster_name", "sensitivity", "readonly_credential_id",
		"idx_host_assets_cluster",
		"ALTER TABLE user_role_bindings",
		"host_scope_json JSONB NOT NULL DEFAULT '{}'::jsonb",
	} {
		if !strings.Contains(mig032.SQL, want) {
			t.Fatalf("%s missing %q", hostExecScopingVersion, want)
		}
	}
}

func TestMigrations028DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig028 *MigrationInfo
	for i := range migs {
		if migs[i].Version == externalMCPServersVersion {
			mig028 = &migs[i]
			break
		}
	}
	if mig028 == nil {
		t.Fatalf("missing embedded migration %s", externalMCPServersVersion)
	}
	if stmts := splitSQLStatements(mig028.SQL); len(stmts) != 3 {
		t.Fatalf("expected 3 statements in %s, got %d", externalMCPServersVersion, len(stmts))
	}
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS agent_external_mcp_servers",
		"auth_secret_enc",
		"command_template_id",
		"direct_tools_mode",
		"approved_readonly_tools_json",
		"catalog_schema_sha256",
		"idle_timeout_sec",
		"TIMESTAMPTZ(3)",
		"idx_agent_external_mcp_servers_enabled",
		"idx_agent_external_mcp_servers_namespace",
	} {
		if !strings.Contains(mig028.SQL, want) {
			t.Fatalf("%s missing %q", externalMCPServersVersion, want)
		}
	}
	upper := strings.ToUpper(mig028.SQL)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("%s must not use CONCURRENTLY", externalMCPServersVersion)
	}
}

func TestMigrations029DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig *MigrationInfo
	for i := range migs {
		if migs[i].Version == turnDurationsVersion {
			mig = &migs[i]
		}
	}
	if mig == nil {
		t.Fatalf("missing embedded migration %s", turnDurationsVersion)
	}
	if stmts := splitSQLStatements(mig.SQL); len(stmts) != 1 {
		t.Fatalf("expected 1 statement in %s, got %d", turnDurationsVersion, len(stmts))
	}
	for _, want := range []string{"CREATE TABLE IF NOT EXISTS agent_turn_durations", "duration_ms BIGINT NOT NULL", "TIMESTAMPTZ(3)", "PRIMARY KEY (session_id, turn_id)"} {
		if !strings.Contains(mig.SQL, want) {
			t.Fatalf("%s missing %q", turnDurationsVersion, want)
		}
	}
}

func TestMigrations025DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig025 *MigrationInfo
	for i := range migs {
		if migs[i].Version == stepsAndActionLedgerVersion {
			mig025 = &migs[i]
			break
		}
	}
	if mig025 == nil {
		t.Fatalf("missing embedded migration %s", stepsAndActionLedgerVersion)
	}
	stmts := splitSQLStatements(mig025.SQL)
	if len(stmts) != 7 {
		t.Fatalf("expected 7 statements in %s, got %d", stepsAndActionLedgerVersion, len(stmts))
	}
	for _, want := range []string{
		"agent_turn_steps",
		"PRIMARY KEY (session_id, turn_id, step_id)",
		"idx_atsteps_sdk_session_turn",
		"agent_model_requests",
		"idx_amreq_turn_task",
		"agent_external_actions",
		"idx_aea_session_turn_created",
		"uniq_aea_run_dedup",
		"WHERE run_id <> ''",
		"TIMESTAMPTZ(3)",
	} {
		if !strings.Contains(mig025.SQL, want) {
			t.Fatalf("%s missing %q", stepsAndActionLedgerVersion, want)
		}
	}
	upper := strings.ToUpper(mig025.SQL)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("%s must not use CONCURRENTLY", stepsAndActionLedgerVersion)
	}
	if strings.Contains(upper, "AUTO_INCREMENT") || strings.Contains(upper, "UTF8MB4") || strings.Contains(upper, "DATETIME(") {
		t.Fatalf("%s contains MySQL syntax", stepsAndActionLedgerVersion)
	}
}

func TestMigrations024DDL(t *testing.T) {
	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var mig024 *MigrationInfo
	for i := range migs {
		if migs[i].Version == subagentTasksAndReviewsVersion {
			mig024 = &migs[i]
			break
		}
	}
	if mig024 == nil {
		t.Fatalf("missing embedded migration %s", subagentTasksAndReviewsVersion)
	}
	stmts := splitSQLStatements(mig024.SQL)
	if len(stmts) != 7 {
		t.Fatalf("expected 7 statements in %s, got %d", subagentTasksAndReviewsVersion, len(stmts))
	}
	for _, want := range []string{
		"agent_subagent_tasks",
		"idx_ast_session_turn",
		"idx_ast_owner_session",
		"agent_evidence_reviews",
		"idx_aer_session_turn_created",
		"ADD COLUMN IF NOT EXISTS task_id VARCHAR(128) NOT NULL DEFAULT ''",
		"idx_agusage_turn_task",
	} {
		if !strings.Contains(mig024.SQL, want) {
			t.Fatalf("%s missing %q", subagentTasksAndReviewsVersion, want)
		}
	}
	upper := strings.ToUpper(mig024.SQL)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("%s must not use CONCURRENTLY", subagentTasksAndReviewsVersion)
	}
	if strings.Contains(upper, "AUTO_INCREMENT") || strings.Contains(upper, "UTF8MB4") || strings.Contains(upper, "DATETIME(") {
		t.Fatalf("%s contains MySQL syntax", subagentTasksAndReviewsVersion)
	}
}

func testZhiweiMigrationUpgrade(t *testing.T, shippedVersion, shippedChecksum string, wantVersions ...string) {
	t.Helper()
	migrations, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied := sqlmock.NewRows([]string{"version", "checksum"})
	var targets []MigrationInfo
	for _, m := range migrations {
		if m.Version > shippedVersion {
			targets = append(targets, m)
			continue
		}
		checksum := m.Checksum
		if m.Version == shippedVersion {
			checksum = shippedChecksum
		}
		applied.AddRow(m.Version, checksum)
	}

	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL statement_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS schema_migrations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT version, checksum FROM schema_migrations").WillReturnRows(applied)
	for _, target := range targets {
		for _, stmt := range splitSQLStatements(target.SQL) {
			mock.ExpectExec(regexp.QuoteMeta(stmt)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec("INSERT INTO schema_migrations").
			WithArgs(target.Version, target.Checksum, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
	}
	mock.ExpectCommit()

	versions, err := RunMigrations(context.Background(), db)
	if err != nil || !slices.Equal(versions, wantVersions) {
		t.Fatalf("upgrade from %s: versions=%v want=%v err=%v", shippedVersion, versions, wantVersions, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsImmutabilityAndLint(t *testing.T) {
	// 已合入/已发布迁移文件 SHA-256 冻结基线：修改既有 SQL 会导致在线库启动校验失败，新增变更必须追加新编号文件。
	shippedChecksums := map[string]string{
		"001_initial_schema.sql":                  "00bfdab25a67cc9f368ca0de1adc68c263373b177e054f448978cbadc770100b",
		"002_perf_indexes.sql":                    "472ea72bd8b6493597f1a5fda1fea89ebc90a9d6eac186b8560d2c045813fc10",
		"003_audit_event_id.sql":                  "6e01f5b087f6573b2b9a033111289cacc1c44165a4a62eba7e3076ceb202df57",
		"004_trim_agent_cluster_columns.sql":      "67c0bbbb7c93ce463f4bf02fde4c212f1ebc39d8ee3ee2f317540c0ba33232ac",
		"005_trim_agent_cluster_unicode.sql":      "6e634f48dbb5d25876e0d5dcaf3ef00a62c136a40e83abf187396d9d7b99dbc4",
		"006_index_agent_session_owner_scope.sql": "2bb5d81b48c24034831b7bb12c3d7a0482ad17c05052df59525c7a242b520bb8",
		"007_app_market.sql":                      "5b8486b8f86b683d9d7ee1f46864b8c39b026c8b35045d1b8dae9841de4e880d",
		"008_app_market_task_heartbeat.sql":       "52a346e364e52e9588f8df451745bd40131ac58e99dc0e247ec36a8205642e5e",
		"009_market_variants_and_runtime.sql":     "d675a04aaedf7fadd62cc956c6a64647bf27eeb24cf5cb8e800083af62a3f190",
		"010_market_stack_and_async_parse.sql":    "55f05e0e6526becfc9e2a30181e52e5ebe8d112a889837fa7aad99eb7316cfcd",
		"011_market_storage_and_lifecycle.sql":    "7332c58f57dbc2c3648b24c6be0433052a83c77dd4a622c1db5d971f496fb4bc",
		"012_agent_session_context_usage.sql":     "9933429c093e9bc2c54a5db0d9b279d1df6a5e75e7b19ef6895ba80105791cd2",
		"013_zhiwei_multiuser_quota_memory.sql":   shipped013Checksum,
		"014_zhiwei_experience_review.sql":        shipped014Checksum,
		"015_zhiwei_session_subagent_flag.sql":    shipped015Checksum,
		"016_agent_provider_protocol.sql":         shipped016Checksum,
		"017_agent_session_entries.sql":           shipped017Checksum,
		auditAgentResultVersion:                   shipped018Checksum,
		turnUsageAndFencingVersion:                shipped019Checksum,
		usageReconcileOutboxVersion:               shipped020Checksum,
		turnCostStatesVersion:                     shipped021Checksum,
		pluginSettingsAndArtifactsVersion:         shipped022Checksum,
		memorySearchAndLifecycleVersion:           shipped023Checksum,
		subagentTasksAndReviewsVersion:            shipped024Checksum,
		stepsAndActionLedgerVersion:               shipped025Checksum,
		sessionTreeAndCheckpointsVersion:          shipped026Checksum,
		sessionWatchesVersion:                     shipped027Checksum,
		externalMCPServersVersion:                 shipped028Checksum,
		turnDurationsVersion:                      shipped029Checksum,
		auditActorAttributionVersion:              shipped030Checksum,
		hostExecScopingVersion:                    shipped031Checksum,
		memoryUpgradeVersion:                      shipped032Checksum,
		memoryIntegrityVersion:                    shipped033Checksum,
		memoryV4Version:                           shipped034Checksum,
	}

	migs, err := ListEmbeddedMigrations()
	if err != nil {
		t.Fatalf("ListEmbeddedMigrations failed: %v", err)
	}
	actualByVersion := make(map[string]MigrationInfo, len(migs))
	for i, mig := range migs {
		actualByVersion[mig.Version] = mig
		prefix, _, ok := strings.Cut(mig.Version, "_")
		if !ok || len(prefix) != 3 {
			t.Fatalf("migration %s must use NNN_<slug>.sql naming", mig.Version)
		}
		num, convErr := strconv.Atoi(prefix)
		if convErr != nil || num != i+1 {
			t.Fatalf("migration %s out of sequence: expected %03d_*", mig.Version, i+1)
		}
		upperSQL := strings.ToUpper(mig.SQL)
		if strings.Contains(upperSQL, "CONCURRENTLY") {
			t.Fatalf("%s must NOT use CONCURRENTLY inside RunMigrations transaction", mig.Version)
		}
		if strings.Contains(upperSQL, "AUTO_INCREMENT") || strings.Contains(upperSQL, "UTF8MB4") || strings.Contains(upperSQL, "DATETIME(") {
			t.Fatalf("%s contains MySQL syntax; PostgreSQL DDL required", mig.Version)
		}
	}
	for version, expectedSum := range shippedChecksums {
		mig, exists := actualByVersion[version]
		if !exists {
			t.Fatalf("shipped migration %s was removed; append a new NNN_*.sql instead", version)
		}
		if mig.Checksum != expectedSum {
			t.Fatalf("shipped migration %s was modified in place (checksum=%s, want=%s); revert it and append %s",
				version, mig.Checksum, expectedSum, fmt.Sprintf("%03d_<slug>.sql", len(migs)+1))
		}
	}
}

func TestRepositoriesHermeticSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("unit-test-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. HostRepo encrypts secrets before INSERT and decrypts on SELECT
	hostRepo := NewPostgresHostRepo(pg, cipher)
	cred := &HostCredential{ID: "hc-1", Name: "prod-ssh", Username: "root", AuthType: "password", Password: "plain-ssh-password"}
	mock.ExpectExec("INSERT INTO host_credentials").
		WithArgs("hc-1", "prod-ssh", "root", "password", encV2Matcher{}, "", "", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := hostRepo.UpsertCredential(ctx, cred); err != nil {
		t.Fatalf("UpsertCredential failed: %v", err)
	}
	encPass, _ := cipher.Encrypt("plain-ssh-password")
	now := time.Now().UTC()
	mock.ExpectQuery("SELECT id, name, username, auth_type, password_enc").
		WithArgs("hc-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "username", "auth_type", "password_enc", "private_key_enc", "passphrase_enc", "description", "created_at", "updated_at"}).
			AddRow("hc-1", "prod-ssh", "root", "password", encPass, "", "", "", now, now))
	gotCred, err := hostRepo.GetCredential(ctx, "hc-1")
	if err != nil || gotCred.Password != "plain-ssh-password" {
		t.Fatalf("GetCredential = (%+v, %v)", gotCred, err)
	}

	// 2. AlertRepo encrypts notifier URL and returns non-nil empty slices
	alertRepo := NewPostgresAlertRepo(pg, cipher)
	mock.ExpectExec("INSERT INTO notifiers").
		WithArgs("n-1", "wechat", encV2Matcher{}, "ops", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := alertRepo.UpsertNotifier(ctx, &NotifierEntry{ID: "n-1", Type: "wechat", URL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=secret", Remark: "ops"}); err != nil {
		t.Fatalf("UpsertNotifier failed: %v", err)
	}
	mock.ExpectQuery("SELECT id, matchers_json").
		WillReturnRows(sqlmock.NewRows([]string{"id", "matchers_json", "starts_at", "ends_at", "created_by", "comment_text", "created_at"}))
	silences, err := alertRepo.ListSilences(ctx)
	if err != nil || silences == nil || len(silences) != 0 {
		t.Fatalf("ListSilences empty should be non-nil: (%#v, %v)", silences, err)
	}

	// 3. IAMRepo rejects deleting builtin role with ErrBuiltinImmutable
	iamRepo := NewPostgresIAMRepo(pg)
	mock.ExpectQuery("SELECT builtin FROM roles WHERE id = \\$1").
		WithArgs("role-super-admin").
		WillReturnRows(sqlmock.NewRows([]string{"builtin"}).AddRow(true))
	if err := iamRepo.DeleteRole(ctx, "role-super-admin"); !errors.Is(err, ErrBuiltinImmutable) {
		t.Fatalf("expected ErrBuiltinImmutable, got %v", err)
	}

	// 4. OOMRepo stale running record reclamation
	oomRepo := NewPostgresOOMRepo(pg)
	mock.ExpectExec("UPDATE oom_dump_records").
		WithArgs("heartbeat timeout", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 2))
	reclaimed, err := oomRepo.ReclaimStaleRecords(ctx, now.Add(-2*time.Minute), "heartbeat timeout")
	if err != nil || reclaimed != 2 {
		t.Fatalf("ReclaimStaleRecords = (%d, %v)", reclaimed, err)
	}

	// 5. AuditRepo filters cleanly
	auditRepo := NewPostgresAuditRepo(pg)
	mock.ExpectQuery("SELECT COUNT\\(1\\) FROM audit_platform_logs WHERE LOWER\\(actor\\) = LOWER\\(\\$1\\) AND cluster = \\$2").
		WithArgs("alice", "TST-1").
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
	mock.ExpectQuery("SELECT id, ts, user_id").
		WithArgs("alice", "TST-1", 50, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id", "ts", "user_id", "actor", "actor_type", "via_agent", "session_id", "turn_id", "tool_use_id", "tool_name", "client_ip", "method", "path", "action", "cluster", "kind", "namespace", "name", "status", "duration_ms"}))
	items, total, err := auditRepo.ListPlatformLogs(ctx, AuditPlatformFilter{Actor: "alice", Cluster: "TST-1"})
	if err != nil || total != 0 || items == nil || len(items) != 0 {
		t.Fatalf("ListPlatformLogs = (%#v, %d, %v)", items, total, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestLegacyImportReencryptsAndIsIdempotent(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(filepath.Join(dataDir, "schedule_reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	legacyKey := "deadbeef0123456789abcdef01234567"
	v1Pass, err := EncryptLegacyV1ForTest(legacyKey, "root-ssh-pw")
	if err != nil {
		t.Fatal(err)
	}
	hostsJSON, _ := json.Marshal(map[string]any{
		"credentials": []map[string]any{{
			"id": "hc-legacy", "name": "node-cred", "username": "root", "auth_type": "password", "password": v1Pass,
		}},
	})
	_ = os.WriteFile(filepath.Join(dataDir, "hosts.json"), hostsJSON, 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "agent_providers.json"), []byte(`{"providers":[{"id":"p-1","name":"DeepSeek","template":"deepseek","base_url":"https://api.deepseek.com/anthropic","auth_style":"api_key","api_key":"sk-plain-key-1234","models":[],"enabled":true}]}`), 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "notifiers.json"), []byte(`{"entries":[{"id":"n-1","type":"wechat","url":"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=wk123"}]}`), 0o600)

	kube := fake.NewSimpleClientset(
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "kubea-runtime-state", Namespace: "default"},
			Data: map[string]string{
				"host_master_key": legacyKey,
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kubea-apm-datasources", Namespace: "default"},
			Data: map[string][]byte{
				"datasources.json": []byte(`{"default":{"clickhouseAddr":"ch:9000","clickhousePassword":"plain-ch-password"}}`),
			},
		},
	)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("new-v2-master-secret")
	if err != nil {
		t.Fatal(err)
	}

	// Lock + hosts + notifiers + agent_providers + apm_datasources + unlock
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))

	// Check each of 20 steps: return no rows for the 5 present sources and completed for remaining 15
	present := map[string]bool{
		"hosts":           true,
		"notifiers":       true,
		"agent_providers": true,
		"apm_datasources": true,
	}
	allKeys := []string{
		"hosts", "notifiers", "log_saved_views", "alert_silences", "alert_states",
		"monitor_slo", "monitor_sla_settings", "oom_dump_windows",
		"agent_providers", "agent_sidecar_settings", "agent_skills", "agent_sessions",
		"agent_alert_reports", "agent_schedules", "agent_schedule_runs", "apm_datasources",
		"audit_platform_logs", "audit_host_logs", "audit_agent_logs",
	}
	for _, k := range allKeys {
		if present[k] {
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).
				WillReturnRows(sqlmock.NewRows([]string{"status"}))
			mock.ExpectBegin()
			switch k {
			case "hosts":
				mock.ExpectExec("INSERT INTO host_credentials").
					WithArgs("hc-legacy", "node-cred", "root", "password", encV2Matcher{}, "", "", "", sqlmock.AnyArg(), sqlmock.AnyArg()).
					WillReturnResult(sqlmock.NewResult(1, 1))
			case "notifiers":
				mock.ExpectExec("INSERT INTO notifiers").
					WithArgs("n-1", "wechat", encV2Matcher{}, "", sqlmock.AnyArg()).
					WillReturnResult(sqlmock.NewResult(1, 1))
			case "agent_providers":
				mock.ExpectExec("INSERT INTO agent_providers").
					WithArgs("p-1", "DeepSeek", "deepseek", "", "https://api.deepseek.com/anthropic", "anthropic-messages", "api_key", encV2Matcher{}, "[]", true, "", "platform", "all_users", "[]", "{}", sqlmock.AnyArg(), sqlmock.AnyArg()).
					WillReturnResult(sqlmock.NewResult(1, 1))
			case "apm_datasources":
				mock.ExpectQuery("INSERT INTO platform_kv_configs").
					WithArgs(PlatformKVKeyApmDatasources, apmEncryptedJSONMatcher{}, "legacy-import", sqlmock.AnyArg()).
					WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(1))
			}
			mock.ExpectExec("INSERT INTO legacy_import_state").
				WithArgs(k, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
		} else {
			mock.ExpectQuery(regexp.QuoteMeta("SELECT status FROM legacy_import_state WHERE import_key = $1")).
				WithArgs(k).
				WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("completed"))
		}
	}
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(advisoryLockKey(legacyImportLockName)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	res, err := RunLegacyImport(context.Background(), pg, cipher, LegacyImportOptions{
		DataDir:    dataDir,
		WorkDir:    workDir,
		KubeClient: kube,
		Namespace:  "default",
	})
	if err != nil {
		t.Fatalf("RunLegacyImport failed: %v", err)
	}
	if res.Imported["hosts"] != 1 || res.Imported["agent_providers"] != 1 || res.Imported["apm_datasources"] != 1 {
		t.Fatalf("unexpected import counts: %+v", res.Imported)
	}
	if m := res.StepMetrics["hosts"]; m.SourceCount != 1 || m.ImportedCount != 1 || m.Status != "completed" {
		t.Fatalf("unexpected StepMetrics[hosts]: %+v", m)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
	// Ensure sha256Hex sanity
	sum := sha256.Sum256([]byte("test"))
	if sha256Hex([]byte("test")) != hex.EncodeToString(sum[:]) {
		t.Fatal("sha256Hex mismatch")
	}
}

func TestIAMTokensKVAndAgentReposSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, err := NewSecretCipher("iam-kv-agent-test-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. IAM ResolvePrincipal + Session + APIToken
	iamRepo := NewPostgresIAMRepo(pg)
	mock.ExpectQuery("SELECT id, username, display_name").
		WithArgs("u-42").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "username", "display_name", "email", "password_hash", "status",
			"is_super_admin", "must_change_password", "token_version", "failed_login_count",
			"locked_until", "last_login_at", "last_login_ip", "created_at", "updated_at",
		}).AddRow("u-42", "ops", "Ops User", "ops@kubea.local", "hash", UserStatusActive, false, false, 2, 0, nil, nil, "", now, now))
	mock.ExpectQuery("SELECT b\\.id, b\\.user_id, b\\.role_id").
		WithArgs("u-42").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "role_id", "role_code", "role_name", "scope_type", "cluster", "all_namespaces", "namespaces_json", "host_scope_json", "created_at",
		}).AddRow("b-1", "u-42", "role-namespace-operator", "namespace-operator", "命名空间运维开发", ScopeNamespace, "TST-1", false, `["default"]`, `{}`, now))
	mock.ExpectQuery("SELECT perm_code FROM role_permissions WHERE role_id = \\$1").
		WithArgs("role-namespace-operator").
		WillReturnRows(sqlmock.NewRows([]string{"perm_code"}).AddRow("pod.read").AddRow("pod.exec"))

	principal, err := iamRepo.ResolvePrincipal(ctx, "u-42")
	if err != nil {
		t.Fatalf("ResolvePrincipal failed: %v", err)
	}
	if !principal.HasNamespacePerm("TST-1", "default", "pod.exec") || principal.HasNamespacePerm("TST-1", "kube-system", "pod.read") {
		t.Fatalf("unexpected resolved principal: %+v", principal)
	}

	tokHash := HashToken("raw-session-token")
	mock.ExpectExec("INSERT INTO sessions").
		WithArgs("sess-1", "u-42", tokHash, "10.0.0.1", "curl/8", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := iamRepo.CreateSession(ctx, &SessionRecord{
		ID: "sess-1", UserID: "u-42", TokenHash: tokHash, ClientIP: "10.0.0.1", UserAgent: "curl/8", ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	mock.ExpectQuery("SELECT id, user_id, token_hash, client_ip, user_agent").
		WithArgs(tokHash).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "token_hash", "client_ip", "user_agent", "expires_at", "last_seen_at", "revoked_at", "created_at",
		}).AddRow("sess-1", "u-42", tokHash, "10.0.0.1", "curl/8", now.Add(time.Hour), now, nil, now))
	gotSess, err := iamRepo.GetSessionByTokenHash(ctx, tokHash)
	if err != nil || gotSess.ID != "sess-1" || gotSess.RevokedAt != nil {
		t.Fatalf("GetSessionByTokenHash = (%+v, %v)", gotSess, err)
	}

	patHash := HashToken("kubea_pat_123456")
	mock.ExpectExec("INSERT INTO api_tokens").
		WithArgs("pat-1", "u-42", "ci-bot", "kubea_pat_", patHash, sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	exp := now.Add(24 * time.Hour)
	if err := iamRepo.CreateAPIToken(ctx, &APITokenRecord{
		ID: "pat-1", UserID: "u-42", Name: "ci-bot", TokenPrefix: "kubea_pat_", TokenHash: patHash, ExpiresAt: &exp,
	}); err != nil {
		t.Fatalf("CreateAPIToken failed: %v", err)
	}

	// 2. KVConfigRepo GetKVJSON / SetKVJSON
	kvRepo := NewPostgresKVConfigRepo(pg)
	mock.ExpectQuery("INSERT INTO platform_kv_configs").
		WithArgs("monitor_slo", `{"default_slo":0.999}`, "admin", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(3))
	ver, err := SetKVJSON(ctx, kvRepo, "monitor_slo", map[string]float64{"default_slo": 0.999}, "admin")
	if err != nil || ver != 3 {
		t.Fatalf("SetKVJSON = (%d, %v)", ver, err)
	}
	mock.ExpectQuery("SELECT config_key, config_value, version, updated_by, updated_at FROM platform_kv_configs").
		WithArgs("monitor_slo").
		WillReturnRows(sqlmock.NewRows([]string{"config_key", "config_value", "version", "updated_by", "updated_at"}).
			AddRow("monitor_slo", `{"default_slo":0.999}`, 3, "admin", now))
	kvObj, found, err := GetKVJSON[map[string]float64](ctx, kvRepo, "monitor_slo")
	if err != nil || !found || kvObj["default_slo"] != 0.999 {
		t.Fatalf("GetKVJSON = (%v, %v, %v)", kvObj, found, err)
	}

	// 3. AgentRepo & AgentScheduleRepo scan/exec alignment
	agentRepo := NewPostgresAgentRepo(pg, cipher)
	encAPIKey, _ := cipher.Encrypt("sk-live-secret")
	mock.ExpectQuery("SELECT id, name, template, logo, base_url, api_protocol, auth_style, api_key_enc").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "name", "template", "logo", "base_url", "api_protocol", "auth_style", "api_key_enc", "models_json", "enabled",
			"owner_user_id", "owner_scope", "share_mode", "shared_models_json", "model_pricing_json", "created_at", "updated_at",
		}).AddRow("p-1", "DeepSeek", "deepseek", "", "https://api.deepseek.com/anthropic", "anthropic-messages", "api_key", encAPIKey, "[]", true, "", "platform", "all_users", "[]", "{}", now, now))
	provs, err := agentRepo.ListProviders(ctx)
	if err != nil || len(provs) != 1 || provs[0].APIKey != "sk-live-secret" || provs[0].Models == nil {
		t.Fatalf("ListProviders = (%+v, %v)", provs, err)
	}

	mock.ExpectQuery("SELECT id, owner_user_id, sdk_session_id").
		WithArgs("u-42").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "owner_user_id", "sdk_session_id", "title", "title_source", "kind",
			"source_cluster", "source_namespace", "source_ref", "workspace_id",
			"provider_id", "provider_name", "model_id", "effort",
			"subagent_enabled", "subagent_provider_id", "subagent_provider_name", "subagent_model_id", "subagent_effort",
			"provider_owner_id", "model_label", "forked_from_session_id",
			"total_input_tokens", "total_output_tokens", "total_cost_usd", "created_at", "updated_at",
		}).AddRow("s-1", "u-42", "sdk-1", "Pod crash check", "rule", "", "TST-1", "default", "alert-1", "ws1234", "p-1", "DeepSeek", "deepseek-chat", "high", nil, "", "", "", "", "", "", "", 10, 20, 0.01, now, now))
	sessions, err := agentRepo.ListSessions(ctx, "u-42")
	if err != nil || len(sessions) != 1 || sessions[0].OwnerUserID != "u-42" || sessions[0].SourceCluster != "TST-1" || sessions[0].SourceNamespace != "default" || sessions[0].SourceRef != "alert-1" {
		t.Fatalf("ListSessions = (%+v, %v)", sessions, err)
	}

	mock.ExpectQuery("SELECT id, user_id, token_hash, client_ip, user_agent").
		WithArgs("sess-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "token_hash", "client_ip", "user_agent", "expires_at", "last_seen_at", "revoked_at", "created_at",
		}).AddRow("sess-1", "u-42", tokHash, "10.0.0.1", "curl/8", now.Add(time.Hour), now, nil, now))
	gotSessByID, err := iamRepo.GetSessionByID(ctx, "sess-1")
	if err != nil || gotSessByID.ID != "sess-1" {
		t.Fatalf("GetSessionByID = (%+v, %v)", gotSessByID, err)
	}

	mock.ExpectQuery("SELECT id, user_id, name, token_prefix, token_hash").
		WithArgs("pat-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "user_id", "name", "token_prefix", "token_hash", "expires_at", "last_used_at", "revoked_at", "created_at",
		}).AddRow("pat-1", "u-42", "ci-bot", "kubea_pat_", patHash, exp, nil, nil, now))
	gotPATByID, err := iamRepo.GetAPITokenByID(ctx, "pat-1")
	if err != nil || gotPATByID.ID != "pat-1" || gotPATByID.Name != "ci-bot" {
		t.Fatalf("GetAPITokenByID = (%+v, %v)", gotPATByID, err)
	}

	mock.ExpectQuery("SELECT id, schedule_id, schedule_name, trigger_type").
		WithArgs("sr-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "schedule_id", "schedule_name", "trigger_type", "status", "health_level", "session_id",
			"report_file", "report_object_key", "report_html", "has_html_report", "summary_markdown",
			"wecom_status", "wecom_detail", "provider_name", "model_id", "input_tokens", "output_tokens", "cost_usd",
			"error_text", "owner_pod", "heartbeat_at", "started_at", "finished_at", "duration_ms",
		}).AddRow("sr-1", "sched-1", "Daily", "cron", "succeeded", "healthy", "s-2", "sr-1.html", "reports/sr-1.html", "<html></html>", true, "# ok", "sent", "ok", "DeepSeek", "m", 1, 2, 0.0, "", "kubea-0", now, now, now, 1200))
	runRec, err := agentRepo.GetScheduleRun(ctx, "sr-1")
	if err != nil || runRec.ReportObjectKey != "reports/sr-1.html" || runRec.OwnerPod != "kubea-0" {
		t.Fatalf("GetScheduleRun = (%+v, %v)", runRec, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

type encV2Matcher struct{}

func (encV2Matcher) Match(v driver.Value) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(s, EncPrefixV2)
}

type apmEncryptedJSONMatcher struct{}

func (apmEncryptedJSONMatcher) Match(v driver.Value) bool {
	s, ok := v.(string)
	return ok && strings.Contains(s, EncPrefixV2) && !strings.Contains(s, "plain-ch-password")
}

func TestRedisKeysReviewHardeningHashTags(t *testing.T) {
	if RedisAlertIngestGroup != "kubea-alert-leaders" {
		t.Fatalf("unexpected RedisAlertIngestGroup: %q", RedisAlertIngestGroup)
	}
	if RedisKeyAlertIngestStream != "kubea:alert:{ingest}:stream" || RedisKeyAlertIngestDLQ != "kubea:alert:{ingest}:dlq" {
		t.Fatalf("unexpected alert ingest keys: stream=%q dlq=%q", RedisKeyAlertIngestStream, RedisKeyAlertIngestDLQ)
	}
	if got := RedisKeyAuthRBACVersion("u:1{x}"); got != "kubea:auth:rbac_ver:{u:1_x_}" {
		t.Fatalf("unexpected RedisKeyAuthRBACVersion: %q", got)
	}
	activeKey := RedisKeyAgentTurnActive("sess-abc")
	eventsKey := RedisKeyAgentTurnEventsForTurn("sess-abc", "turn-9")
	if activeKey != "kubea:agent:turn:{sess-abc}:active:v2" {
		t.Fatalf("unexpected RedisKeyAgentTurnActive: %q", activeKey)
	}
	if eventsKey != "kubea:agent:turn:{sess-abc}:events:turn-9" {
		t.Fatalf("unexpected RedisKeyAgentTurnEventsForTurn: %q", eventsKey)
	}
	if !strings.Contains(activeKey, "{sess-abc}") || !strings.Contains(eventsKey, "{sess-abc}") {
		t.Fatalf("agent turn keys must share {sess-abc} hash tag: active=%q events=%q", activeKey, eventsKey)
	}
	if !RedisKeyHasSameHashTag(RedisKeyAgentPoolConcurrency("interactive"), RedisKeyAgentUserConcurrency("u-alice")) {
		t.Fatalf("agent concurrency keys must share {agent_conc} hash tag")
	}
	if RedisKeyHasSameHashTag(RedisKeyAgentPoolConcurrency("interactive"), RedisKeyAgentQuotaPoolReserve("p-1")) {
		t.Fatalf("unrelated key families should not report same hash tag")
	}
}

func TestIAMCatalog_ClusterBindingAllNamespacesSemantics(t *testing.T) {
	pNoNS := &Principal{ClusterGrants: make(map[string]*ClusterGrant)}
	applyBindingPermsToPrincipal(pNoNS, map[string]struct{}{}, UserRoleBinding{
		RoleID:        "r-cluster-no-ns",
		ScopeType:     ScopeCluster,
		Cluster:       "TST-1",
		AllNamespaces: false,
	}, []string{"cluster.read", "pod.read", "pod.exec"})
	pNoNS.Normalize()

	cgNoNS := pNoNS.ClusterGrants["TST-1"]
	if cgNoNS == nil {
		t.Fatal("expected ClusterGrant registered even when AllNamespaces=false")
	}
	if !pNoNS.HasClusterPerm("TST-1", "cluster.read") {
		t.Fatal("expected cluster.read granted on TST-1")
	}
	if cgNoNS.AllNamespaces || len(cgNoNS.AllNamespacePermissions) != 0 {
		t.Fatalf("expected no all-namespace expansion when AllNamespaces=false, got %+v", cgNoNS)
	}
	if pNoNS.HasNamespacePerm("TST-1", "default", "pod.read") {
		t.Fatal("did not expect pod.read on default namespace when AllNamespaces=false")
	}

	pAllNS := &Principal{ClusterGrants: make(map[string]*ClusterGrant)}
	applyBindingPermsToPrincipal(pAllNS, map[string]struct{}{}, UserRoleBinding{
		RoleID:        "r-cluster-all-ns",
		ScopeType:     ScopeCluster,
		Cluster:       "TST-1",
		AllNamespaces: true,
	}, []string{"cluster.read", "pod.read", "pod.exec"})
	pAllNS.Normalize()

	if !pAllNS.HasClusterPerm("TST-1", "cluster.read") ||
		!pAllNS.HasNamespacePerm("TST-1", "default", "pod.read") ||
		!pAllNS.HasNamespacePerm("TST-1", "kube-system", "pod.exec") {
		t.Fatalf("expected cluster + all-namespace perms when AllNamespaces=true, got %+v", pAllNS.ClusterGrants["TST-1"])
	}
}

func TestPrincipal_CloneFreezeAndConcurrentReads(t *testing.T) {
	orig := &Principal{ClusterGrants: make(map[string]*ClusterGrant)}
	orig.User = UserSummary{ID: "u-9", Username: "alice", Status: UserStatusActive}
	orig.AuthSource = "pat"
	orig.SessionID = "sess-x"
	orig.APITokenID = "pat-9"
	orig.PlatformPermissions = []string{"platform.audit.read"}
	orig.Roles = []RoleBindingSummary{{
		BindingID:     "b-1",
		RoleID:        "r-1",
		ScopeType:     ScopeNamespace,
		Cluster:       "TST-1",
		AllNamespaces: false,
		Namespaces:    []string{"default", "prod"},
	}}
	orig.ClusterGrants["TST-1"] = &ClusterGrant{
		ClusterPermissions:   []string{"cluster.read"},
		NamespacePermissions: map[string][]string{"default": {"pod.read"}},
	}
	orig.Freeze()

	// Normalize on frozen principal is a strict read-only no-op
	orig.Normalize()

	// Clone is unfrozen and isolated from mutations
	cp := orig.Clone()
	if cp.APITokenID != "pat-9" || cp.SessionID != "sess-x" || cp.AuthSource != "pat" {
		t.Fatalf("cloned metadata mismatch: %+v", cp)
	}
	cp.PlatformPermissions = append(cp.PlatformPermissions, "platform.iam.write")
	cp.Roles[0].Namespaces[0] = "mutated-ns"
	cp.ClusterGrants["TST-1"].NamespacePermissions["default"][0] = "pod.exec"
	cp.ClusterGrants["TST-1"].NamespacePermissions["extra"] = []string{"secret.write"}
	cp.Normalize()

	if orig.HasPlatformPerm("platform.iam.write") ||
		orig.Roles[0].Namespaces[0] != "default" ||
		orig.HasNamespacePerm("TST-1", "default", "pod.exec") ||
		orig.HasNamespacePerm("TST-1", "extra", "secret.write") {
		t.Fatalf("mutating clone affected frozen original: %+v", orig)
	}

	var wg sync.WaitGroup
	for g := 0; g < 100; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				orig.Normalize()
				_ = orig.HasPlatformPerm("platform.audit.read")
				_ = orig.HasClusterPerm("TST-1", "cluster.read")
				_ = orig.HasNamespacePerm("TST-1", "default", "pod.read")
				c := orig.Clone()
				c.ClusterGrants["TST-1"].NamespacePermissions["extra"] = []string{"pod.read"}
				c.Normalize()
				if !c.HasNamespacePerm("TST-1", "extra", "pod.read") {
					t.Errorf("goroutine %d clone missing extra perm", idx)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestHostRepo_UpdateHostProbeStatusAndVersion(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, _ := NewSecretCipher("host-probe-test-key")
	repo := NewPostgresHostRepo(pg, cipher)
	ctx := context.Background()
	now := time.Now().UTC()

	// UpsertHost writes version=1 on insert and increments on duplicate
	mock.ExpectQuery("INSERT INTO host_assets .* version, created_at, updated_at.*VALUES .* 1, \\$24, \\$25\\).*ON CONFLICT \\(id\\) DO UPDATE .* version=host_assets\\.version\\+1.*RETURNING version").
		WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(1))
	if err := repo.UpsertHost(ctx, &HostAsset{ID: "h-1", Name: "n1", IP: "10.0.0.1", ClusterName: "TST-1", Sensitivity: "control_plane", ReadonlyCredentialID: "hc-ro"}); err != nil {
		t.Fatalf("UpsertHost failed: %v", err)
	}

	// GetHost scans version and scoping columns
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, ip, port, host_group, tags_json, description, k8s_node_name, cluster_name, sensitivity, readonly_credential_id, auth_mode, credential_id, username, auth_type, password_enc, private_key_enc, passphrase_enc, status, last_checked_at, latency_ms, error_msg, system_info_json, version, created_at, updated_at FROM host_assets WHERE id = $1")).
		WithArgs("h-1").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "name", "ip", "port", "host_group", "tags_json", "description", "k8s_node_name",
			"cluster_name", "sensitivity", "readonly_credential_id",
			"auth_mode", "credential_id", "username", "auth_type", "password_enc", "private_key_enc", "passphrase_enc",
			"status", "last_checked_at", "latency_ms", "error_msg", "system_info_json", "version", "created_at", "updated_at",
		}).AddRow("h-1", "n1", "10.0.0.1", 22, "", "[]", "", "", "TST-1", "control_plane", "hc-ro", "", "", "", "", "", "", "", "online", now.Format(time.RFC3339), 10, "", "{}", 4, now, now))
	got, err := repo.GetHost(ctx, "h-1")
	if err != nil || got.Version != 4 || got.ClusterName != "TST-1" || got.Sensitivity != "control_plane" || got.ReadonlyCredentialID != "hc-ro" {
		t.Fatalf("GetHost = (%+v, %v)", got, err)
	}

	// UpdateHostProbeStatus updates strictly with AND version=$7 and defaults empty system_info_json to "{}"
	mock.ExpectExec(regexp.QuoteMeta("UPDATE host_assets SET status=$1, last_checked_at=$2, latency_ms=$3, error_msg=$4, system_info_json=$5 WHERE id=$6 AND version=$7")).
		WithArgs("online", formatRFC3339UTC(now), int64(15), "", "{}", "h-1", int64(4)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	updated, err := repo.UpdateHostProbeStatus(ctx, "h-1", 4, "online", &now, 15, "", "")
	if err != nil || !updated {
		t.Fatalf("UpdateHostProbeStatus(match) = (%v, %v)", updated, err)
	}

	// 0 rows affected on stale version / deleted host returns (false, nil)
	mock.ExpectExec(regexp.QuoteMeta("UPDATE host_assets SET status=$1, last_checked_at=$2, latency_ms=$3, error_msg=$4, system_info_json=$5 WHERE id=$6 AND version=$7")).
		WithArgs("offline", "", int64(0), "timeout", `{"os":"linux"}`, "h-1", int64(3)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	updated, err = repo.UpdateHostProbeStatus(ctx, "h-1", 3, "offline", nil, 0, "timeout", `{"os":"linux"}`)
	if err != nil || updated {
		t.Fatalf("UpdateHostProbeStatus(stale) = (%v, %v), want (false, nil)", updated, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAlertRepo_FencingAndDeleteAlertStateByKey(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, _ := NewSecretCipher("alert-fencing-test-key")
	repo := NewPostgresAlertRepo(pg, cipher)
	ctx := context.Background()

	// 1. AcquireFencingEpoch (atomic RETURNING epoch)
	mock.ExpectQuery("INSERT INTO ha_fencing_epochs").
		WithArgs("leader", "pod-0", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"epoch"}).AddRow(7))
	epoch, err := repo.AcquireFencingEpoch(ctx, "leader", "pod-0")
	if err != nil || epoch != 7 {
		t.Fatalf("AcquireFencingEpoch = (%d, %v)", epoch, err)
	}

	// 2. Stale epoch rejected without DELETE
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT epoch FROM ha_fencing_epochs WHERE scope = 'leader' FOR UPDATE")).
		WillReturnRows(sqlmock.NewRows([]string{"epoch"}).AddRow(7))
	mock.ExpectRollback()
	if err := repo.ReplaceAlertStatesSnapshotFenced(ctx, 6, nil, nil); !errors.Is(err, ErrFencingStale) {
		t.Fatalf("expected ErrFencingStale on stale epoch, got %v", err)
	}

	// 3. Missing row rejected without DELETE
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT epoch FROM ha_fencing_epochs WHERE scope = 'leader' FOR UPDATE")).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()
	if err := repo.ReplaceAlertStatesSnapshotFenced(ctx, 7, nil, nil); !errors.Is(err, ErrFencingStale) {
		t.Fatalf("expected ErrFencingStale on missing epoch row, got %v", err)
	}

	// 4. Matching epoch replaces snapshot and commits
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT epoch FROM ha_fencing_epochs WHERE scope = 'leader' FOR UPDATE")).
		WillReturnRows(sqlmock.NewRows([]string{"epoch"}).AddRow(7))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM alert_states")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM alert_cycle_sets")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := repo.ReplaceAlertStatesSnapshotFenced(ctx, 7, nil, nil); err != nil {
		t.Fatalf("ReplaceAlertStatesSnapshotFenced(matching) failed: %v", err)
	}

	// 5. DeleteAlertStateByKey
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM alert_states WHERE fingerprint = $1")).
		WithArgs("fp-deadbeef").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteAlertStateByKey(ctx, "fp-deadbeef"); err != nil {
		t.Fatalf("DeleteAlertStateByKey failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestAgentRepo_ReviewHardeningMethods(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, _ := NewSecretCipher("agent-hardening-test-key")
	repo := NewPostgresAgentRepo(pg, cipher)
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. UpdateSessionOwnerIfEmpty guards AND kind = ''
	mock.ExpectExec(regexp.QuoteMeta("UPDATE agent_sessions SET owner_user_id = $1, updated_at = $2 WHERE id = $3 AND owner_user_id = '' AND kind = ''")).
		WithArgs("u-42", sqlmock.AnyArg(), "s-sys").
		WillReturnResult(sqlmock.NewResult(0, 0))
	if err := repo.UpdateSessionOwnerIfEmpty(ctx, "s-sys", "u-42"); err != nil {
		t.Fatalf("UpdateSessionOwnerIfEmpty failed: %v", err)
	}

	// 2. TryReserveRemediationQuota: hourly limit hit (pg_advisory_xact_lock auto-releases on rollback)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SET LOCAL lock_timeout = '10s'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).
		WithArgs(advisoryLockKey(remediationQuotaLockName)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_remediation_exec_log WHERE executed_at >= $1")).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(5))
	mock.ExpectRollback()
	execID, reason, err := repo.TryReserveRemediationQuota(ctx, "Deployment/ns/app", "TST-1", "ns", 5, 10*time.Minute, now)
	if err != nil || execID != 0 || reason != "hourly_limit" {
		t.Fatalf("TryReserveRemediationQuota(hourly) = (%d, %q, %v)", execID, reason, err)
	}

	// 3. TryReserveRemediationQuota: workload cooldown hit
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SET LOCAL lock_timeout = '10s'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).
		WithArgs(advisoryLockKey(remediationQuotaLockName)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_remediation_exec_log WHERE executed_at >= $1")).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_remediation_exec_log WHERE owner_key = $1 AND executed_at >= $2")).
		WithArgs("Deployment/ns/app", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
	mock.ExpectRollback()
	execID, reason, err = repo.TryReserveRemediationQuota(ctx, "Deployment/ns/app", "TST-1", "ns", 5, 10*time.Minute, now)
	if err != nil || execID != 0 || reason != "workload_cooldown" {
		t.Fatalf("TryReserveRemediationQuota(cooldown) = (%d, %q, %v)", execID, reason, err)
	}

	// 4. TryReserveRemediationQuota: reserved + DeleteRemediationExecByID
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SET LOCAL lock_timeout = '10s'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock($1)")).
		WithArgs(advisoryLockKey(remediationQuotaLockName)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_remediation_exec_log WHERE executed_at >= $1")).
		WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_remediation_exec_log WHERE owner_key = $1 AND executed_at >= $2")).
		WithArgs("Deployment/ns/app", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO agent_remediation_exec_log (owner_key, cluster, namespace, executed_at) VALUES ($1, $2, $3, $4) RETURNING id")).
		WithArgs("Deployment/ns/app", "TST-1", "ns", now.UTC()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(55)))
	mock.ExpectCommit()
	execID, reason, err = repo.TryReserveRemediationQuota(ctx, "Deployment/ns/app", "TST-1", "ns", 5, 10*time.Minute, now)
	if err != nil || execID != 55 || reason != "" {
		t.Fatalf("TryReserveRemediationQuota(ok) = (%d, %q, %v)", execID, reason, err)
	}
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_remediation_exec_log WHERE id = $1")).
		WithArgs(int64(55)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.DeleteRemediationExecByID(ctx, 55); err != nil {
		t.Fatalf("DeleteRemediationExecByID failed: %v", err)
	}

	// 5. UpdateReportTx locks row FOR UPDATE, transforms, updates, and commits
	reportCols := []string{
		"id", "fingerprint", "starts_at", "alertname", "severity", "cluster", "namespace",
		"labels_json", "annotations_json", "status", "report_md", "session_id", "provider_name", "model", "effort",
		"input_tokens", "output_tokens", "cost_usd", "error_text", "occurrences", "last_occur_at", "resolved_at",
		"follow_ups_json", "remediation_actions_json", "owner_pod", "heartbeat_at", "created_at", "finished_at",
	}
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(reportSelectColumns + " WHERE id = $1 FOR UPDATE")).
		WithArgs("rep-1").
		WillReturnRows(sqlmock.NewRows(reportCols).AddRow(
			"rep-1", "fp-1", "2026-11-23T00:00:00Z", "HighErr", "critical", "TST-1", "prod",
			"{}", "{}", "done", "# ok", "s-1", "DeepSeek", "m", "high",
			10, 20, 0.01, "", 1, "", "", "[]", "[]", "pod-0", now, now, now,
		))
	mock.ExpectExec("UPDATE agent_alert_reports").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	updatedRep, err := repo.UpdateReportTx(ctx, "rep-1", func(rec *AgentAlertReportRecord) error {
		rec.FollowUps = append(rec.FollowUps, AgentFollowUp{Ts: "2026-11-24T00:00:00Z", Text: "checked"})
		return nil
	})
	if err != nil || len(updatedRep.FollowUps) != 1 || updatedRep.FollowUps[0].Text != "checked" {
		t.Fatalf("UpdateReportTx = (%+v, %v)", updatedRep, err)
	}

	// 6. CreateScheduleRunIfIdle: conflict on running > 0, PG 23505 -> ErrConflict, idle -> commit
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM agent_schedules WHERE id = $1 FOR UPDATE")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("sched-1"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_schedule_runs WHERE schedule_id = $1 AND status = 'running'")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
	mock.ExpectRollback()
	if err := repo.CreateScheduleRunIfIdle(ctx, &AgentScheduleRunRecord{ID: "sr-1", ScheduleID: "sched-1", Status: "running"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when active run exists, got %v", err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM agent_schedules WHERE id = $1 FOR UPDATE")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("sched-1"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_schedule_runs WHERE schedule_id = $1 AND status = 'running'")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
	mock.ExpectExec("INSERT INTO agent_schedule_runs").
		WillReturnError(&pgconn.PgError{Code: "23505", Message: `duplicate key value violates unique constraint "uniq_srun_active_sched"`})
	mock.ExpectRollback()
	if err := repo.CreateScheduleRunIfIdle(ctx, &AgentScheduleRunRecord{ID: "sr-2", ScheduleID: "sched-1", Status: "running"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on PG 23505 uniq_srun_active_sched, got %v", err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM agent_schedules WHERE id = $1 FOR UPDATE")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("sched-1"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(1) FROM agent_schedule_runs WHERE schedule_id = $1 AND status = 'running'")).
		WithArgs("sched-1").
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
	mock.ExpectExec("INSERT INTO agent_schedule_runs").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	if err := repo.CreateScheduleRunIfIdle(ctx, &AgentScheduleRunRecord{ID: "sr-3", ScheduleID: "sched-1", Status: "running"}); err != nil {
		t.Fatalf("CreateScheduleRunIfIdle(idle) failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestOOMRepo_GetRecordByObjectName(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresOOMRepo(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	cols := []string{
		"id", "cluster", "namespace", "pod_name", "pod_uid", "container_name", "service_name", "node_name",
		"dump_type", "status", "file_name", "object_name", "file_size", "download_url", "error_message",
		"owner_pod", "heartbeat_at", "occurred_at", "created_at", "completed_at",
	}
	mock.ExpectQuery(regexp.QuoteMeta(oomRecordSelectColumns + " WHERE object_name = $1 ORDER BY created_at DESC LIMIT 1")).
		WithArgs("oom/TST-1/default/pod-1.hprof").
		WillReturnRows(sqlmock.NewRows(cols).AddRow(
			"oom-1", "TST-1", "default", "pod-1", "uid-1", "app", "svc", "node-1",
			"jmap", "completed", "pod-1.hprof", "oom/TST-1/default/pod-1.hprof", int64(2048), "/api/oom/download/oom-1", "",
			"kubea-0", now, now, now, now,
		))
	rec, err := repo.GetRecordByObjectName(ctx, "oom/TST-1/default/pod-1.hprof")
	if err != nil || rec.ID != "oom-1" || rec.ObjectName != "oom/TST-1/default/pod-1.hprof" {
		t.Fatalf("GetRecordByObjectName = (%+v, %v)", rec, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestParseAndNormalizePGConfig_RedactsSecretsOnInvalidDSN(t *testing.T) {
	cases := []struct {
		name    string
		dsn     string
		secrets []string
	}{
		{
			name:    "invalid sslmode with query password",
			dsn:     "postgres://kubea:DummyUserPass01@pg-host:5432/kubea?sslmode=bogus-mode&password=DummyQuerySecret02&sslpassword=DummyTlsSecret03",
			secrets: []string{"DummyUserPass01", "DummyQuerySecret02", "DummyTlsSecret03"},
		},
		{
			name:    "invalid port in URL",
			dsn:     "postgres://kubea:DummyPortPass04@pg-host:notaport/kubea?password=DummyQuerySecret05",
			secrets: []string{"DummyPortPass04", "DummyQuerySecret05"},
		},
		{
			name:    "malformed URL control char",
			dsn:     "postgres://kubea:DummyBadUrl06@pg host:5432/kubea?password=DummyQuerySecret07",
			secrets: []string{"DummyBadUrl06", "DummyQuerySecret07"},
		},
		{
			name:    "keyword value invalid port",
			dsn:     "host=pg-host port=badport user=kubea password=DummyKeywordPass08 dbname=kubea",
			secrets: []string{"DummyKeywordPass08"},
		},
		{
			name:    "opaque scheme missing double slash",
			dsn:     "postgres:kubea:DummyOpaquePass09@pg-host:5432/kubea",
			secrets: []string{"DummyOpaquePass09"},
		},
		{
			name:    "trailing hash without fragment",
			dsn:     "postgres://kubea:DummyTrailingHash10#",
			secrets: []string{"DummyTrailingHash10"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseAndNormalizePGConfig(tc.dsn, 5*time.Second); err == nil {
				t.Fatal("expected parse error for invalid DSN, got nil")
			} else {
				for _, sec := range tc.secrets {
					if strings.Contains(err.Error(), sec) {
						t.Fatalf("parseAndNormalizePGConfig error leaked secret %q: %v", sec, err)
					}
				}
			}

			if _, err := OpenPostgres(context.Background(), config.PostgresConfig{DSN: tc.dsn}); err == nil {
				t.Fatal("expected OpenPostgres error for invalid DSN, got nil")
			} else {
				for _, sec := range tc.secrets {
					if strings.Contains(err.Error(), sec) {
						t.Fatalf("OpenPostgres error leaked secret %q: %v", sec, err)
					}
				}
			}
		})
	}
}

func TestAgentRepo_PerfSQLSlimmingAndPaginationSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	cipher, _ := NewSecretCipher("agent-perf-sql-test-key")
	repo := NewPostgresAgentRepo(pg, cipher)
	ctx := context.Background()
	now := time.Now().UTC()

	schedSummaryCols := []string{
		"id", "schedule_id", "schedule_name", "trigger_type", "status", "health_level", "session_id",
		"report_file", "report_object_key", "has_html_report", "summary_markdown",
		"wecom_status", "wecom_detail", "provider_name", "model_id", "input_tokens", "output_tokens", "cost_usd",
		"error_text", "owner_pod", "heartbeat_at", "started_at", "finished_at", "duration_ms",
	}
	mock.ExpectQuery(regexp.QuoteMeta(scheduleRunSummaryColumns+" WHERE schedule_id = $1 AND status = $2 ORDER BY started_at DESC, id ASC LIMIT $3")).
		WithArgs("sched-1", "succeeded", 10).
		WillReturnRows(sqlmock.NewRows(schedSummaryCols).AddRow(
			"sr-1", "sched-1", "Daily", "cron", "succeeded", "healthy", "s-1",
			"sr-1.html", "", true, "# ok", "sent", "ok", "DeepSeek", "m", 1, 2, 0.0, "", "pod-0", now, now, now, 1000,
		))
	runs, err := repo.ListScheduleRuns(ctx, "sched-1", "succeeded", 10)
	if err != nil || len(runs) != 1 || runs[0].ReportHTML != "" || runs[0].ID != "sr-1" {
		t.Fatalf("ListScheduleRuns = (%+v, %v)", runs, err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT DISTINCT ON (schedule_id) " + scheduleRunSummaryColumnList + " FROM agent_schedule_runs ORDER BY schedule_id, started_at DESC")).
		WillReturnRows(sqlmock.NewRows(schedSummaryCols).AddRow(
			"sr-2", "sched-1", "Daily", "cron", "succeeded", "healthy", "s-2",
			"", "", false, "# ok", "skipped", "", "DeepSeek", "m", 1, 2, 0.0, "", "pod-0", now, now, now, 500,
		))
	latestRuns, err := repo.LatestRunBySchedule(ctx)
	if err != nil || len(latestRuns) != 1 || latestRuns[0].ID != "sr-2" {
		t.Fatalf("LatestRunBySchedule = (%+v, %v)", latestRuns, err)
	}

	repSummaryCols := []string{
		"id", "fingerprint", "starts_at", "alertname", "severity", "cluster", "namespace",
		"labels_json", "annotations_json", "status", "session_id", "provider_name", "model", "effort",
		"input_tokens", "output_tokens", "cost_usd", "error_text", "occurrences", "last_occur_at", "resolved_at",
		"follow_up_count", "remediation_actions_json", "owner_pod", "heartbeat_at", "created_at", "finished_at",
	}
	mock.ExpectQuery(regexp.QuoteMeta(reportSummarySelectColumns+" WHERE status = $1 AND ("+pgTrimSQL("cluster")+" = $2 OR "+pgTrimSQL("cluster")+" = '') ORDER BY created_at DESC, id ASC LIMIT $3")).
		WithArgs("done", "TST-1", 20).
		WillReturnRows(sqlmock.NewRows(repSummaryCols).AddRow(
			"rep-1", "fp-1", "2026-11-25T00:00:00Z", "HighErr", "critical", "TST-1", "prod",
			`{"cluster":"TST-1"}`, `{}`, "done", "s-1", "DeepSeek", "m", "high",
			10, 20, 0.01, "", 3, "2026-11-25T01:00:00Z", "",
			4, `[{"id":"act-1","status":"executed"}]`, "pod-0", now, now, now,
		))
	repSums, err := repo.ListReportSummaries(ctx, ReportSummaryFilter{
		Status: "done", Cluster: "TST-1", IncludeEmptyCluster: true, Limit: 20,
	})
	if err != nil || len(repSums) != 1 || repSums[0].FollowUpCount != 4 || repSums[0].ReportMD != "" || len(repSums[0].FollowUps) != 0 {
		t.Fatalf("ListReportSummaries = (%+v, %v)", repSums, err)
	}

	repFullCols := []string{
		"id", "fingerprint", "starts_at", "alertname", "severity", "cluster", "namespace",
		"labels_json", "annotations_json", "status", "report_md", "session_id", "provider_name", "model", "effort",
		"input_tokens", "output_tokens", "cost_usd", "error_text", "occurrences", "last_occur_at", "resolved_at",
		"follow_ups_json", "remediation_actions_json", "owner_pod", "heartbeat_at", "created_at", "finished_at",
	}
	mock.ExpectQuery(regexp.QuoteMeta(reportSelectColumns + " WHERE alertname = $1 ORDER BY created_at DESC LIMIT 1")).
		WithArgs("HighErr").
		WillReturnRows(sqlmock.NewRows(repFullCols).AddRow(
			"rep-1", "fp-1", "2026-11-25T00:00:00Z", "HighErr", "critical", "TST-1", "prod",
			`{}`, `{}`, "done", "# md", "s-1", "DeepSeek", "m", "high",
			10, 20, 0.01, "", 1, "", "", `[]`, `[]`, "pod-0", now, now, now,
		))
	if got, err := repo.GetLatestReportByAlertName(ctx, "HighErr"); err != nil || got.ID != "rep-1" {
		t.Fatalf("GetLatestReportByAlertName = (%+v, %v)", got, err)
	}

	mock.ExpectQuery(regexp.QuoteMeta(reportSelectColumns + " WHERE session_id = $1 ORDER BY created_at DESC LIMIT 1")).
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows(repFullCols).AddRow(
			"rep-1", "fp-1", "2026-11-25T00:00:00Z", "HighErr", "critical", "TST-1", "prod",
			`{}`, `{}`, "done", "# md", "s-1", "DeepSeek", "m", "high",
			10, 20, 0.01, "", 1, "", "", `[]`, `[]`, "pod-0", now, now, now,
		))
	if got, err := repo.GetReportBySessionID(ctx, "s-1"); err != nil || got.ID != "rep-1" {
		t.Fatalf("GetReportBySessionID = (%+v, %v)", got, err)
	}

	mock.ExpectExec(regexp.QuoteMeta("UPDATE agent_alert_reports SET occurrences = occurrences + 1, last_occur_at = $1 WHERE id = $2")).
		WithArgs("2026-11-25T02:00:00Z", "rep-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.IncrementReportOccurrence(ctx, "rep-1", "2026-11-25T02:00:00Z"); err != nil {
		t.Fatalf("IncrementReportOccurrence failed: %v", err)
	}

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_alert_reports WHERE status = $1 AND status <> 'running' AND NOT (" + executingRemediationJSONClause + ")")).
		WithArgs("failed").
		WillReturnResult(sqlmock.NewResult(0, 2))
	if n, err := repo.DeleteReportsByStatusSQL(ctx, "failed"); err != nil || n != 2 {
		t.Fatalf("DeleteReportsByStatusSQL = (%d, %v)", n, err)
	}

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_alert_reports WHERE status <> 'running' AND finished_at IS NOT NULL AND finished_at < $1 AND NOT (" + executingRemediationJSONClause + ")")).
		WithArgs(now.UTC()).
		WillReturnResult(sqlmock.NewResult(0, 3))
	if n, err := repo.SweepExpiredReportsSQL(ctx, now); err != nil || n != 3 {
		t.Fatalf("SweepExpiredReportsSQL = (%d, %v)", n, err)
	}

	sessCols := []string{
		"id", "owner_user_id", "sdk_session_id", "title", "title_source", "kind",
		"source_cluster", "source_namespace", "source_ref", "workspace_id",
		"provider_id", "provider_name", "model_id", "effort",
		"subagent_enabled", "subagent_provider_id", "subagent_provider_name", "subagent_model_id", "subagent_effort",
		"provider_owner_id", "model_label", "forked_from_session_id",
		"total_input_tokens", "total_output_tokens", "total_cost_usd", "created_at", "updated_at",
	}
	mock.ExpectQuery(regexp.QuoteMeta(agentSessionSelectColumns+" WHERE (owner_user_id = $1 OR kind IN ('schedule','investigate')) AND updated_at < $2 ORDER BY updated_at DESC, id ASC LIMIT $3")).
		WithArgs("u-1", now.UTC(), 3).
		WillReturnRows(sqlmock.NewRows(sessCols).
			AddRow("s-1", "u-1", "sdk-1", "t1", "", "", "", "", "", "w1", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, now, now).
			AddRow("s-2", "system:schedule", "sdk-2", "t2", "rule", "schedule", "", "", "", "w2", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, now, now).
			AddRow("s-3", "u-1", "sdk-3", "t3", "ai", "", "", "", "", "w3", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, now, now))
	page, hasMore, err := repo.ListSessionsPage(ctx, SessionListFilter{
		OwnerUserID: "u-1", IncludeSystemKinds: true, Before: &now, Limit: 2,
	})
	if err != nil || !hasMore || len(page) != 2 {
		t.Fatalf("ListSessionsPage = (%d, hasMore=%v, %v)", len(page), hasMore, err)
	}

	mock.ExpectQuery(regexp.QuoteMeta(agentSessionSelectColumns + " WHERE kind = '' AND title <> '' AND title_source = '' ORDER BY updated_at DESC LIMIT $1")).
		WithArgs(50).
		WillReturnRows(sqlmock.NewRows(sessCols).
			AddRow("s-1", "u-1", "sdk-1", "raw title", "", "", "", "", "", "w1", "p1", "DS", "m", "high", nil, "", "", "", "", "", "", "", 1, 2, 0.0, now, now))
	pending, err := repo.ListPendingTitleSessions(ctx, 50)
	if err != nil || len(pending) != 1 || pending[0].ID != "s-1" {
		t.Fatalf("ListPendingTitleSessions = (%+v, %v)", pending, err)
	}

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM agent_sessions WHERE kind IN ('investigate','schedule') AND updated_at < $1")).
		WithArgs(now.UTC()).
		WillReturnResult(sqlmock.NewResult(0, 5))
	if n, err := repo.DeleteExpiredSystemSessions(ctx, now); err != nil || n != 5 {
		t.Fatalf("DeleteExpiredSystemSessions = (%d, %v)", n, err)
	}

	detailCols := append(append([]string{}, sessCols...), "last_context_tokens", "last_context_window", "last_context_usage_json")
	mock.ExpectQuery(regexp.QuoteMeta(agentSessionDetailSelectColumns + " WHERE id = $1")).
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows(detailCols).
			AddRow("s-1", "u-1", "sdk-1", "t1", "", "", "", "", "", "w1", "p1", "DS", "m", "high", true, "p2", "DS2", "m2", "low", "u-1", "DeepSeek V4", "s-inv-0", 100, 20, 0.01, now, now, int64(31120), 200000, `{"total_context_tokens":31120,"context_window":200000}`))
	sessDetail, err := repo.GetSession(ctx, "s-1")
	if err != nil || sessDetail.LastContextTokens != 31120 || sessDetail.LastContextWindow != 200000 || !strings.Contains(string(sessDetail.LastContextUsage), `"total_context_tokens":31120`) {
		t.Fatalf("GetSession context usage = (%+v, %v)", sessDetail, err)
	}

	mock.ExpectExec("UPDATE agent_sessions").
		WithArgs(int64(42000), 200000, 200000, `{"total_context_tokens":42000}`, "s-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.UpdateSessionContextUsage(ctx, "s-1", 42000, 200000, json.RawMessage(`{"total_context_tokens":42000}`)); err != nil {
		t.Fatalf("UpdateSessionContextUsage failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}

	for _, invalid := range []json.RawMessage{nil, []byte(""), []byte("   "), []byte(" null "), []byte("{bad")} {
		if got := normalizeOptionalJSONB(invalid); got != nil {
			t.Fatalf("normalizeOptionalJSONB(%q) = %v, want nil", string(invalid), got)
		}
	}
	if got := normalizeOptionalJSONB([]byte(`  {"ok":true}  `)); got != `{"ok":true}` {
		t.Fatalf("normalizeOptionalJSONB(valid) = %v, want {\"ok\":true}", got)
	}
}

func TestR3_TurnFencingAndUsageReconciliationSqlmock(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pg := NewPostgresStoreFromDB(db, 5*time.Second)
	repo := NewPostgresAgentRepo(pg, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. MarkSessionActiveTurn: success then superseded (ErrConflict)
	mock.ExpectExec("UPDATE agent_sessions").
		WithArgs("s-1", "turn-b", now).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.MarkSessionActiveTurn(ctx, "s-1", "turn-b", now); err != nil {
		t.Fatalf("MarkSessionActiveTurn failed: %v", err)
	}
	mock.ExpectExec("UPDATE agent_sessions").
		WithArgs("s-1", "turn-a", now.Add(-time.Minute)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	if err := repo.MarkSessionActiveTurn(ctx, "s-1", "turn-a", now.Add(-time.Minute)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for stale MarkSessionActiveTurn, got %v", err)
	}

	// 2. TouchSessionAfterTurnIfOwned: stale returns (false, nil), owner returns (true, nil)
	mock.ExpectExec("UPDATE agent_sessions .* AND \\(last_turn_id = '' OR last_turn_id = \\$16\\)").
		WithArgs("sdk-a", "sdk-a", "p-a", "p-a", "p-a", "PA", "p-a", "m-a", "p-a", "high", int64(10), int64(5), 0.1, sqlmock.AnyArg(), "s-1", "turn-a").
		WillReturnResult(sqlmock.NewResult(0, 0))
	ok, err := repo.TouchSessionAfterTurnIfOwned(ctx, "s-1", "sdk-a", "p-a", "PA", "m-a", "high", 10, 5, 0.1, "turn-a")
	if err != nil || ok {
		t.Fatalf("stale TouchSessionAfterTurnIfOwned = (%v, %v), want (false, nil)", ok, err)
	}
	mock.ExpectExec("UPDATE agent_sessions .* AND \\(last_turn_id = '' OR last_turn_id = \\$16\\)").
		WithArgs("sdk-b", "sdk-b", "p-b", "p-b", "p-b", "PB", "p-b", "m-b", "p-b", "low", int64(20), int64(8), 0.2, sqlmock.AnyArg(), "s-1", "turn-b").
		WillReturnResult(sqlmock.NewResult(0, 1))
	ok, err = repo.TouchSessionAfterTurnIfOwned(ctx, "s-1", "sdk-b", "p-b", "PB", "m-b", "low", 20, 8, 0.2, "turn-b")
	if err != nil || !ok {
		t.Fatalf("owned TouchSessionAfterTurnIfOwned = (%v, %v), want (true, nil)", ok, err)
	}

	// 3. CommitSessionBindingIfOwned with subagent binding
	enabled := true
	sub := &AgentSessionSubagentBinding{Enabled: &enabled, ProviderID: "ps", ProviderName: "Sub", ModelID: "sm", Effort: "low"}
	mock.ExpectExec("UPDATE agent_sessions .* AND \\(last_turn_id = '' OR last_turn_id = \\$19\\)").
		WithArgs("sdk-a", "p-a", "PA", "m-a", "high", int64(1), int64(2), 0.01, sqlmock.AnyArg(), "ps", "Sub", "sm", "low", false, "", "", sqlmock.AnyArg(), "s-1", "turn-a").
		WillReturnResult(sqlmock.NewResult(0, 0))
	ok, err = repo.CommitSessionBindingIfOwned(ctx, "s-1", "sdk-a", "p-a", "PA", "m-a", "high", 1, 2, 0.01, sub, "turn-a")
	if err != nil || ok {
		t.Fatalf("stale CommitSessionBindingIfOwned = (%v, %v), want (false, nil)", ok, err)
	}

	// 4. ApplyUsageLedgerDeltaTx: first inserts + updates target + marks outbox applied; duplicate skips target update
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").
		WithArgs(AgentUsageTargetReport, "rep-1", "turn-1", "led-1", int64(150), int64(30), 0.5, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_alert_reports SET input_tokens = input_tokens \\+ \\$1").
		WithArgs(int64(150), int64(30), 0.5, "rep-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations").
		WithArgs(sqlmock.AnyArg(), AgentUsageTargetReport, "rep-1", "led-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	applied, err := repo.ApplyUsageLedgerDeltaTx(ctx, AgentUsageTargetReport, "rep-1", "turn-1", "led-1", 150, 30, 0.5)
	if err != nil || !applied {
		t.Fatalf("first ApplyUsageLedgerDeltaTx = (%v, %v), want (true, nil)", applied, err)
	}

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").
		WithArgs(AgentUsageTargetReport, "rep-1", "turn-1", "led-1", int64(150), int64(30), 0.5, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	applied, err = repo.ApplyUsageLedgerDeltaTx(ctx, AgentUsageTargetReport, "rep-1", "turn-1", "led-1", 150, 30, 0.5)
	if err != nil || applied {
		t.Fatalf("duplicate ApplyUsageLedgerDeltaTx = (%v, %v), want (false, nil)", applied, err)
	}

	// 5. ReconcileUnappliedLedgerForTurn replays CNY row converted to USD
	mock.ExpectQuery("SELECT id, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, cost_amount, cost_currency FROM agent_usage_ledger WHERE turn_id = \\$1").
		WithArgs("turn-r").
		WillReturnRows(sqlmock.NewRows([]string{"id", "input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens", "cost_amount", "cost_currency"}).
			AddRow("led-r1", int64(100), int64(20), int64(5), int64(40), 7.2, "CNY"))
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").
		WithArgs(AgentUsageTargetScheduleRun, "sr-1", "turn-r", "led-r1", int64(125), int64(40), 1.0, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_schedule_runs SET input_tokens = input_tokens \\+ \\$1").
		WithArgs(int64(125), int64(40), 1.0, "sr-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations").
		WithArgs(sqlmock.AnyArg(), AgentUsageTargetScheduleRun, "sr-1", "led-r1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	count, err := repo.ReconcileUnappliedLedgerForTurn(ctx, AgentUsageTargetScheduleRun, "sr-1", "turn-r")
	if err != nil || count != 1 {
		t.Fatalf("ReconcileUnappliedLedgerForTurn = (%d, %v), want (1, nil)", count, err)
	}

	// 6. Preserving usage updates omit usage columns
	mock.ExpectExec("UPDATE agent_alert_reports SET status=\\$1, report_md=\\$2").
		WithArgs("done", "# ok", "s-1", "DS", "m1", "high", "", &now, "rep-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.UpdateReportPreservingUsage(ctx, &AgentAlertReportRecord{ID: "rep-1", Status: "done", ReportMD: "# ok", SessionID: "s-1", ProviderName: "DS", Model: "m1", Effort: "high", FinishedAt: &now}); err != nil {
		t.Fatalf("UpdateReportPreservingUsage failed: %v", err)
	}
	mock.ExpectExec("UPDATE agent_schedule_runs SET status=\\$1, health_level=\\$2").
		WithArgs("succeeded", "healthy", "s-1", "", "", "", false, "# ok", "skipped", "", "DS", "m1", "", "pod-0", nil, &now, int64(100), "sr-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.UpdateScheduleRunPreservingUsage(ctx, &AgentScheduleRunRecord{ID: "sr-1", Status: "succeeded", HealthLevel: "healthy", SessionID: "s-1", SummaryMarkdown: "# ok", WeComStatus: "skipped", ProviderName: "DS", ModelID: "m1", OwnerPod: "pod-0", FinishedAt: &now, DurationMs: 100}); err != nil {
		t.Fatalf("UpdateScheduleRunPreservingUsage failed: %v", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}

func TestUsageOutboxInsertZeroRowGuardAndSweep(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pg := &PostgresStore{db: db, queryTimeout: 5 * time.Second}
	agentRepo := NewPostgresAgentRepo(pg, nil)
	quotaRepo := NewPostgresAgentQuotaRepo(pg)
	ctx := context.Background()

	// 1. InsertUsageLedgerWithOutboxTx inserts ledger + deduped targets in one tx
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_ledger").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("INSERT INTO agent_usage_pending_reconciliations").
		WithArgs(AgentUsageTargetSession, "s-1", "t-1", "led-o1", int64(120), int64(30), 0.25, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("INSERT INTO agent_usage_pending_reconciliations").
		WithArgs(AgentUsageTargetReport, "r-1", "t-1", "led-o1", int64(120), int64(30), 0.25, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	inserted, err := quotaRepo.InsertUsageLedgerWithOutboxTx(ctx, &AgentUsageLedgerRecord{
		ID: "led-o1", ProviderID: "p-1", SessionID: "s-1", TurnID: "t-1",
		InputTokens: 100, CacheReadTokens: 20, OutputTokens: 30, CostAmount: 0.25, CostCurrency: "USD",
	}, []AgentUsageReconcileTarget{
		{Kind: AgentUsageTargetSession, ID: "s-1"},
		{Kind: AgentUsageTargetSession, ID: "s-1"}, // duplicate skipped
		{Kind: AgentUsageTargetReport, ID: "r-1"},
		{Kind: "unknown", ID: "x-1"}, // invalid skipped
	}, 120, 30, 0.25)
	if err != nil || !inserted {
		t.Fatalf("InsertUsageLedgerWithOutboxTx = (%v, %v), want (true, nil)", inserted, err)
	}

	// Duplicate ledger skips outbox rows
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_ledger").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	inserted, err = quotaRepo.InsertUsageLedgerWithOutboxTx(ctx, &AgentUsageLedgerRecord{
		ID: "led-o1", ProviderID: "p-1", SessionID: "s-1", TurnID: "t-1",
	}, []AgentUsageReconcileTarget{{Kind: AgentUsageTargetSession, ID: "s-1"}}, 120, 30, 0.25)
	if err != nil || inserted {
		t.Fatalf("duplicate InsertUsageLedgerWithOutboxTx = (%v, %v), want (false, nil)", inserted, err)
	}

	// 2. Zero-row guard rolls back dedupe row when target does not exist yet; retry after create succeeds 1x
	for _, tc := range []struct {
		kind  string
		table string
	}{
		{AgentUsageTargetSession, "agent_sessions"},
		{AgentUsageTargetReport, "agent_alert_reports"},
		{AgentUsageTargetScheduleRun, "agent_schedule_runs"},
	} {
		mock.ExpectBegin()
		mock.ExpectExec("INSERT INTO agent_usage_reconciliations").
			WithArgs(tc.kind, "missing-1", "t-1", "led-z1", int64(50), int64(10), 0.1, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectExec("UPDATE " + tc.table).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectRollback()
		applied, err := agentRepo.ApplyUsageLedgerDeltaTx(ctx, tc.kind, "missing-1", "t-1", "led-z1", 50, 10, 0.1)
		if applied || !errors.Is(err, ErrReconcileTargetNotFound) {
			t.Fatalf("%s zero-row = (%v, %v), want (false, ErrReconcileTargetNotFound)", tc.kind, applied, err)
		}
	}

	// Retry once target exists succeeds and marks outbox applied
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").
		WithArgs(AgentUsageTargetReport, "rep-later", "t-1", "led-z1", int64(50), int64(10), 0.1, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_alert_reports").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations").
		WithArgs(sqlmock.AnyArg(), AgentUsageTargetReport, "rep-later", "led-z1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	applied, err := agentRepo.ApplyUsageLedgerDeltaTx(ctx, AgentUsageTargetReport, "rep-later", "t-1", "led-z1", 50, 10, 0.1)
	if err != nil || !applied {
		t.Fatalf("retry after create = (%v, %v), want (true, nil)", applied, err)
	}

	// 3. SweepPendingUsageReconciliations applies 1 row, records error on 1 missing row, marks 1 already-deduped row applied
	mock.ExpectQuery("SELECT target_kind, target_id, turn_id, ledger_id, input_tokens, output_tokens, cost_usd FROM agent_usage_pending_reconciliations").
		WithArgs(10).
		WillReturnRows(sqlmock.NewRows([]string{"target_kind", "target_id", "turn_id", "ledger_id", "input_tokens", "output_tokens", "cost_usd"}).
			AddRow(AgentUsageTargetSession, "s-ok", "t-1", "l-1", int64(10), int64(2), 0.05).
			AddRow(AgentUsageTargetReport, "r-miss", "t-2", "l-2", int64(20), int64(3), 0.08).
			AddRow(AgentUsageTargetScheduleRun, "sr-dup", "t-3", "l-3", int64(30), int64(4), 0.09))

	// row 1: succeeds
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_sessions").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	// row 2: missing target -> rollback + increment attempts
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE agent_alert_reports").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations SET attempts = attempts \\+ 1, last_error = \\$1").
		WithArgs(sqlmock.AnyArg(), AgentUsageTargetReport, "r-miss", "l-2").
		WillReturnResult(sqlmock.NewResult(0, 1))

	// row 3: dedupe already exists -> mark outbox applied
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO agent_usage_reconciliations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	mock.ExpectExec("UPDATE agent_usage_pending_reconciliations SET status = 'applied'").
		WithArgs(sqlmock.AnyArg(), AgentUsageTargetScheduleRun, "sr-dup", "l-3").
		WillReturnResult(sqlmock.NewResult(0, 1))

	appliedCount, failedCount, err := agentRepo.SweepPendingUsageReconciliations(ctx, 10)
	if err != nil || appliedCount != 1 || failedCount != 1 {
		t.Fatalf("SweepPendingUsageReconciliations = (%d, %d, %v), want (1, 1, nil)", appliedCount, failedCount, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
