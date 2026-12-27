package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestAgentK8sOpsEndpoints_RBACAndOOBFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	savedHA := service.GetHARuntime()
	savedK8s := service.K8s
	savedAgent := service.Agent
	savedOOB := service.AgentSecretOOB
	t.Cleanup(func() {
		service.SetHARuntime(savedHA)
		service.K8s = savedK8s
		service.K8s.SetDefaultClusterForTest("")
		service.Agent = savedAgent
		service.AgentSecretOOB = savedOOB
	})

	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/secrets/db-sec":
			_ = json.NewEncoder(w).Encode(corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "db-sec", Namespace: "prod"},
				Type:       corev1.SecretTypeOpaque,
				Data:       map[string][]byte{"DB_PASS": []byte("old-secret")},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/namespaces/prod/secrets/db-sec":
			_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1","metadata":{"name":"db-sec","namespace":"prod"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/configmaps/app-cm":
			_ = json.NewEncoder(w).Encode(corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "app-cm", Namespace: "prod"},
				Data:       map[string]string{"KEY": "old"},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/namespaces/prod/configmaps/app-cm":
			_, _ = w.Write([]byte(`{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"app-cm","namespace":"prod"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer k8sSrv.Close()

	cs, err := kubernetes.NewForConfig(&rest.Config{Host: k8sSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"TST-1": cs}
	service.K8s.RestConfigMap = map[string]*rest.Config{"TST-1": {Host: k8sSrv.URL}}
	service.K8s.KubeConfMap = map[string]string{"TST-1": "/fake/tst"}
	service.K8s.SetDefaultClusterForTest("TST-1")
	service.AgentSecretOOB = service.NewAgentSecretOOBStore()

	tmpDir := t.TempDir()
	holdChat := make(chan struct{})
	closedHold := false
	closeHold := func() {
		if !closedHold {
			closedHold = true
			close(holdChat)
		}
	}
	stubSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/chat" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				_, _ = w.Write([]byte("event: init\ndata: {\"sdk_session_id\":\"pi:k8s-ops-1\"}\n\n"))
				_, _ = w.Write([]byte("event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu1\",\"name\":\"mcp__kubea__k8s_prepare_secret_update\",\"input\":{\"cluster\":\"TST-1\",\"namespace\":\"prod\",\"name\":\"db-sec\"}}\n\n"))
				_, _ = w.Write([]byte("event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu2\",\"name\":\"mcp__kubea__k8s_prepare_secret_update\",\"input\":{\"cluster\":\"MISSING-CLUSTER\",\"namespace\":\"prod\",\"name\":\"db-sec\"}}\n\n"))
				fl.Flush()
			}
			<-holdChat
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	prevTurns := service.Turns
	service.Turns = nil
	t.Cleanup(func() { service.Turns = prevTurns })
	service.InitAgentService(&config.AgentConfig{
		Enabled:             true,
		SidecarURL:          stubSidecar.URL,
		MCPToken:            "k8s-ops-test-mcp-tok",
		ProvidersFile:       filepath.Join(tmpDir, "providers.json"),
		SessionsFile:        filepath.Join(tmpDir, "sessions.json"),
		AuditFile:           filepath.Join(tmpDir, "audit.jsonl"),
		SidecarSettingsFile: filepath.Join(tmpDir, "sidecar_settings.json"),
		SkillsStateFile:     filepath.Join(tmpDir, "skills_state.json"),
		SkillsDir:           filepath.Join(tmpDir, "skills"),
	})
	t.Cleanup(stubSidecar.Close)
	t.Cleanup(closeHold)
	prov, err := service.Agent.Providers.Create(service.AgentProvider{Template: service.AgentTemplateDeepseek, APIKey: "sk-k8s-ops-test"})
	if err != nil {
		t.Fatal(err)
	}
	sess1 := service.Agent.Sessions.CreateWithOwner("u-sec", "K8s Ops 1", "", prov.ID, "deepseek-v4-pro", "", "TST-1")
	sess2 := service.Agent.Sessions.CreateWithOwner("u-super", "K8s Ops 2", "", prov.ID, "deepseek-v4-pro", "", "")
	// Seed active turns with pending Secret OOB calls for strict turn_id binding
	turn1, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:   sess1.ID,
		Message:     "update secret",
		OwnerUserID: "u-sec",
		ProviderID:  prov.ID,
		ModelID:     "deepseek-v4-pro",
	}, "update secret")
	if err != nil {
		t.Fatal(err)
	}
	t1ID := turn1.TurnID()
	waitPending := func(sid, tid, toolUseID string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if gotTID, _, _, found, has := service.Turns.LookupPendingToolMeta(sid, toolUseID); has && found && gotTID == tid {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pending tool %s on %s/%s (turn=%v)", toolUseID, sid, tid, func() string {
			lt := service.Turns.Get(sid)
			if lt == nil {
				return "nil"
			}
			bl, _, u := lt.Subscribe()
			u()
			b, _ := json.Marshal(bl)
			return string(b)
		}())
	}
	waitPending(sess1.ID, t1ID, "tu1")

	repo := newCtrlMemIAMRepo()
	service.SetHARuntime(&service.HARuntime{IAM: repo, HAEnabled: true})

	// Seed users with tokens
	seedUser := func(id, username, tok string, grants map[string]*store.ClusterGrant) {
		ctx := context.Background()
		_ = repo.CreateUser(ctx, &store.UserRecord{
			UserSummary: store.UserSummary{ID: id, Username: username, DisplayName: username, Status: store.UserStatusActive},
		})
		var bindings []store.UserRoleBinding
		for cl, cg := range grants {
			if len(cg.ClusterPermissions) > 0 {
				rl := &store.Role{ID: "rc-" + id, Code: "rc-" + id, Name: "RC", ScopeLevel: store.ScopeCluster, Permissions: cg.ClusterPermissions}
				_ = repo.CreateRole(ctx, rl)
				bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopeCluster, Cluster: cl})
			}
			for ns, perms := range cg.NamespacePermissions {
				rl := &store.Role{ID: "rn-" + id + "-" + ns, Code: "rn-" + id + "-" + ns, Name: "RN", ScopeLevel: store.ScopeNamespace, Permissions: perms}
				_ = repo.CreateRole(ctx, rl)
				bindings = append(bindings, store.UserRoleBinding{UserID: id, RoleID: rl.ID, ScopeType: store.ScopeNamespace, Cluster: cl, Namespaces: []string{ns}})
			}
		}
		_ = repo.ReplaceUserBindings(ctx, id, bindings)
		_ = repo.CreateAPIToken(ctx, &store.APITokenRecord{ID: "pat-" + id, UserID: id, Name: "pat", TokenHash: store.HashToken(tok)})
	}

	const tokChatOnly = "kubea_pat_chatonly00000000000001"
	const tokSecWrite = "kubea_pat_secwrite00000000000002"
	const tokBobWrite = "kubea_pat_bobwrite00000000000003"
	seedUser("u-chat", "chatonly", tokChatOnly, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	seedUser("u-sec", "secuser", tokSecWrite, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write", "configmap.write"}},
		},
	})
	seedUser("u-bob", "bobuser", tokBobWrite, map[string]*store.ClusterGrant{
		"TST-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write"}},
		},
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	doPost := func(path, token string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. Unauthenticated -> 401
	if w := doPost("/api/agent/k8s/preview", "", map[string]any{"tool_name": "k8s_patch_configmap"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", w.Code)
	}

	// 2. Preview for authorized user returns standard {"msg","data"} envelope with diff
	wPrev := doPost("/api/agent/k8s/preview", tokSecWrite, map[string]any{
		"tool_name": "mcp__kubea__k8s_patch_configmap",
		"cluster":   "TST-1",
		"tool_input": map[string]any{
			"namespace": "prod",
			"name":      "app-cm",
			"set_keys":  map[string]any{"KEY": "new"},
		},
	})
	if wPrev.Code != http.StatusOK || !strings.Contains(wPrev.Body.String(), `"dry_run_ok":true`) {
		t.Fatalf("unexpected preview response: code=%d body=%s", wPrev.Code, wPrev.Body.String())
	}

	// 3. Prepare without secret.write -> 403
	if w := doPost("/api/agent/k8s/secret-changes/prepare", tokChatOnly, map[string]any{
		"session_id": sess1.ID, "turn_id": t1ID, "tool_use_id": "tu1", "cluster": "TST-1", "namespace": "prod", "name": "db-sec", "keys": []string{"DB_PASS"},
	}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without secret.write, got %d (%s)", w.Code, w.Body.String())
	}

	// 3b. Prepare without turn_id -> 400 turn_id_required
	if w := doPost("/api/agent/k8s/secret-changes/prepare", tokSecWrite, map[string]any{
		"session_id": sess1.ID, "tool_use_id": "tu1", "cluster": "TST-1", "namespace": "prod", "name": "db-sec", "keys": []string{"DB_PASS"},
	}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "turn_id_required") {
		t.Fatalf("expected 400 turn_id_required on missing turn_id, got %d (%s)", w.Code, w.Body.String())
	}

	// 4. Prepare with secret.write -> 200
	wPrep := doPost("/api/agent/k8s/secret-changes/prepare", tokSecWrite, map[string]any{
		"session_id": sess1.ID, "turn_id": t1ID, "tool_use_id": "tu1", "cluster": "TST-1", "namespace": "prod", "name": "db-sec", "keys": []string{"DB_PASS"},
	})
	if wPrep.Code != http.StatusOK {
		t.Fatalf("expected 200 on prepare, got %d (%s)", wPrep.Code, wPrep.Body.String())
	}
	var prepEnv struct {
		Msg  string                              `json:"msg"`
		Data service.PrepareSecretChangeResponse `json:"data"`
	}
	if err := json.Unmarshal(wPrep.Body.Bytes(), &prepEnv); err != nil || prepEnv.Data.TicketID == "" {
		t.Fatalf("failed to parse prepare envelope: err=%v body=%s", err, wPrep.Body.String())
	}

	// 5. Commit by another user -> 403
	if w := doPost("/api/agent/k8s/secret-changes/"+prepEnv.Data.TicketID+"/commit", tokBobWrite, map[string]any{
		"turn_id": t1ID, "values": map[string]string{"DB_PASS": "hijack"},
	}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user commit, got %d (%s)", w.Code, w.Body.String())
	}

	// 6. Commit by ticket owner -> 200 zero plaintext
	wCommit := doPost("/api/agent/k8s/secret-changes/"+prepEnv.Data.TicketID+"/commit", tokSecWrite, map[string]any{
		"turn_id": t1ID, "values": map[string]string{"DB_PASS": "FreshSecret#2026"},
	})
	if wCommit.Code != http.StatusOK {
		t.Fatalf("expected 200 on commit, got %d (%s)", wCommit.Code, wCommit.Body.String())
	}
	if strings.Contains(wCommit.Body.String(), "FreshSecret#2026") || !strings.Contains(wCommit.Body.String(), `"committed":true`) {
		t.Fatalf("unexpected commit response: %s", wCommit.Body.String())
	}

	// 7. Internal 500 error (e.g. broken/missing cluster client) must NOT expose raw internal error details
	seedUser("u-super", "superuser", "kubea_pat_super00000000000000004", nil)
	_ = repo.UpdateUser(context.Background(), "u-super", "superuser", "", store.UserStatusActive, true, false)
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{}
	service.K8s.SetDefaultClusterForTest("")
	turn2, err := service.Turns.Start(&service.AgentChatRequest{
		SessionID:      sess2.ID,
		Message:        "update secret 2",
		OwnerUserID:    "u-super",
		ProviderID:     prov.ID,
		ModelID:        "deepseek-v4-pro",
		ExecutionScope: service.BuildAgentExecutionScope(&store.Principal{User: store.UserSummary{ID: "u-super", Username: "superuser"}, IsSuperAdmin: true}, ""),
	}, "update secret 2")
	if err != nil {
		t.Fatal(err)
	}
	waitPending(sess2.ID, turn2.TurnID(), "tu2")
	w500 := doPost("/api/agent/k8s/secret-changes/prepare", "kubea_pat_super00000000000000004", map[string]any{
		"session_id": sess2.ID, "turn_id": turn2.TurnID(), "tool_use_id": "tu2", "cluster": "MISSING-CLUSTER", "namespace": "prod", "name": "db-sec", "keys": []string{"DB_PASS"},
	})
	if w500.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for missing cluster client, got %d (%s)", w500.Code, w500.Body.String())
	}
	if strings.Contains(w500.Body.String(), "MISSING-CLUSTER") || strings.Contains(w500.Body.String(), "获取集群客户端失败") {
		t.Fatalf("500 response leaked raw internal error: %s", w500.Body.String())
	}
	closeHold()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (!turn1.Done() || !turn2.Done()) {
		time.Sleep(10 * time.Millisecond)
	}
}
