package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestPiControlR4CR01ActiveExpiredAndBlockedGetZeroWrites(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-CR-01 integration test")
	}

	const sentinel = "SUPER_SECRET_SENTINEL_R4_CR01"
	savedHA := GetHARuntime()
	savedTurns := Turns
	savedAgent := Agent
	savedOOB := AgentSecretOOB
	savedAudit := PlatformAudit
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
		Agent = savedAgent
		AgentSecretOOB = savedOOB
		PlatformAudit = savedAudit
	})

	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer sidecar.Close()
	svc := setupDualSidecarTestService(t, sidecar.URL, "tok-r4-cr01")
	mr, _, rs := setupR4Miniredis(t)
	iamRepo := newMemIAMRepo()
	SetHARuntime(&HARuntime{Redis: rs, IAM: iamRepo, HAEnabled: true, PodName: "pod-a"})
	auditPath := filepath.Join(t.TempDir(), "platform_audit.jsonl")
	PlatformAudit = NewPlatformAuditLog(auditPath)

	alice := seedIAMUserWithPerms(t, iamRepo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"CL-1": {
			ClusterPermissions:   []string{"agent.chat"},
			NamespacePermissions: map[string][]string{"prod": {"secret.write"}},
		},
	})
	Agent = svc
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker
	sess := svc.Sessions.CreateWithMeta("u-alice", "CR01", "", "CL-1", "prod", "", "", "", "", "")

	// Part 1: activeKey expired while metaKey retained -> LookupActivePendingForTurn false & CommitSecretChange 0 K8s writes.
	fcExpired := k8sfake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "sec-exp", Namespace: "prod"},
		Data:       map[string][]byte{"KEEP": []byte("1")},
	})
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fcExpired, nil }
	AgentSecretOOB = oob

	const expTID = "turn-r4-exp"
	expMeta := redisTurnMeta{
		SessionID:        sess.ID,
		TurnID:           expTID,
		OwnerPod:         "pod-b",
		OwnerUserID:      "u-alice",
		ActorUserID:      "u-alice",
		DefaultCluster:   "CL-1",
		PendingTools:     []string{"tu-exp"},
		PendingToolNames: map[string]string{"tu-exp": secretOOBMCPToolName},
		PendingToolMeta: map[string]PendingConfirmMeta{
			"tu-exp": {ToolName: secretOOBMCPToolName, Cluster: "CL-1", Namespace: "prod", SecretName: "sec-exp"},
		},
		StartedAtNs: time.Now().UnixNano(),
	}
	metaRaw, _ := json.Marshal(expMeta)
	_ = mr.Set(store.RedisKeyAgentTurnActive(sess.ID), expTID)
	_ = mr.Set(store.RedisKeyAgentTurnMeta(sess.ID), string(metaRaw))

	prepExp, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: sess.ID, TurnID: expTID, ToolUseID: "tu-exp", Namespace: "prod", Name: "sec-exp", Keys: []string{"API_KEY"},
	})
	if err != nil {
		t.Fatalf("PrepareSecretChange(active): %v", err)
	}
	mr.Del(store.RedisKeyAgentTurnActive(sess.ID))
	if _, _, err := broker.LookupActivePendingForTurn(context.Background(), sess.ID, expTID, "tu-exp"); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected ErrK8sOpsConflict when activeKey expired, got %v", err)
	}
	if _, err := oob.CommitSecretChange(context.Background(), alice, prepExp.TicketID, CommitSecretChangeRequest{
		TurnID: expTID, Values: map[string]string{"API_KEY": sentinel},
	}); !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected CommitSecretChange ErrK8sOpsConflict when activeKey expired, got %v", err)
	}
	for _, act := range fcExpired.Actions() {
		if act.GetVerb() == "create" || act.GetVerb() == "update" {
			t.Fatalf("expired activeKey must produce 0 K8s writes, got %s %s", act.GetVerb(), act.GetResource().Resource)
		}
	}

	// Part 2: blocked K8s Get during cancel/takeover for BOTH Create and Update paths -> 0 K8s writes.
	for _, tc := range []struct {
		name      string
		secName   string
		preCreate bool
	}{
		{name: "create_path", secName: "sec-create-blocked", preCreate: false},
		{name: "update_path", secName: "sec-update-blocked", preCreate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var objs []runtime.Object
			if tc.preCreate {
				objs = append(objs, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: tc.secName, Namespace: "prod"},
					Data:       map[string][]byte{"EXISTING": []byte("v1")},
				})
			}
			fc := k8sfake.NewSimpleClientset(objs...)
			oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }

			tid := "turn-r4-" + tc.name
			tuID := "tu-r4-" + tc.name
			meta := redisTurnMeta{
				SessionID:        sess.ID,
				TurnID:           tid,
				OwnerPod:         "pod-b",
				OwnerUserID:      "u-alice",
				ActorUserID:      "u-alice",
				DefaultCluster:   "CL-1",
				PendingTools:     []string{tuID},
				PendingToolNames: map[string]string{tuID: secretOOBMCPToolName},
				PendingToolMeta: map[string]PendingConfirmMeta{
					tuID: {ToolName: secretOOBMCPToolName, Cluster: "CL-1", Namespace: "prod", SecretName: tc.secName},
				},
				StartedAtNs: time.Now().UnixNano(),
			}
			rawMeta, _ := json.Marshal(meta)
			_ = mr.Set(store.RedisKeyAgentTurnActive(sess.ID), tid)
			_ = mr.Set(store.RedisKeyAgentTurnMeta(sess.ID), string(rawMeta))

			prep, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
				SessionID: sess.ID, TurnID: tid, ToolUseID: tuID, Namespace: "prod", Name: tc.secName, Keys: []string{"TOKEN"}, CreateIfMissing: !tc.preCreate,
			})
			if err != nil {
				t.Fatalf("PrepareSecretChange(%s): %v", tc.name, err)
			}
			// Attach blocking Get reactor only for CommitSecretChange so PrepareSecretChange does not stall.
			getEntered := make(chan struct{}, 1)
			releaseGet := make(chan struct{})
			fc.PrependReactor("get", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				select {
				case getEntered <- struct{}{}:
				default:
				}
				<-releaseGet
				if !tc.preCreate {
					return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), tc.secName)
				}
				return true, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: tc.secName, Namespace: "prod"},
					Data:       map[string][]byte{"EXISTING": []byte("v1")},
				}, nil
			})
			errCh := make(chan error, 1)
			go func() {
				_, cerr := oob.CommitSecretChange(context.Background(), alice, prep.TicketID, CommitSecretChangeRequest{
					TurnID: tid, Values: map[string]string{"TOKEN": sentinel},
				})
				errCh <- cerr
			}()
			select {
			case <-getEntered:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: timed out waiting for K8s Get", tc.name)
			}
			// Simulate concurrent turn takeover/cancel while K8s Get is blocked.
			_ = mr.Set(store.RedisKeyAgentTurnActive(sess.ID), "turn-takeover-other")
			close(releaseGet)

			cerr := <-errCh
			if !errors.Is(cerr, ErrK8sOpsConflict) {
				t.Fatalf("%s: expected ErrK8sOpsConflict after blocked Get takeover, got %v", tc.name, cerr)
			}
			if strings.Contains(cerr.Error(), sentinel) {
				t.Fatalf("%s: commit error leaked secret sentinel: %v", tc.name, cerr)
			}
			for _, act := range fc.Actions() {
				if act.GetVerb() == "create" || act.GetVerb() == "update" {
					t.Fatalf("%s: expected 0 K8s writes after blocked Get takeover, got %s", tc.name, act.GetVerb())
				}
			}
		})
	}

	if auditBytes, err := os.ReadFile(auditPath); err == nil && strings.Contains(string(auditBytes), sentinel) {
		t.Fatalf("platform audit leaked plaintext secret sentinel")
	}
}

func TestPiControlR4CR02UnifiedClusterAcrossSites(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-CR-02 integration test")
	}

	savedHA := GetHARuntime()
	savedTurns := Turns
	savedAgent := Agent
	savedOOB := AgentSecretOOB
	t.Cleanup(func() {
		SetHARuntime(savedHA)
		Turns = savedTurns
		Agent = savedAgent
		AgentSecretOOB = savedOOB
	})

	svc := setupDualSidecarTestService(t, "http://127.0.0.1:1", "tok-r4-cr02")
	iamRepo := newMemIAMRepo()
	SetHARuntime(&HARuntime{IAM: iamRepo})
	alice := seedIAMUserWithPerms(t, iamRepo, "u-alice", "alice", store.UserStatusActive, false, nil, map[string]*store.ClusterGrant{
		"CL-A": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"prod": {"secret.write"}}},
		"CL-B": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"prod": {"secret.write"}}},
	})

	// 1. Session CL-A / query CL-B / "default" alias all resolve to canonical CL-B.
	resolved, err := ResolveAuthoritativeTurnCluster(nil, alice, "CL-B", "CL-A")
	if err != nil || resolved != "CL-B" {
		t.Fatalf("ResolveAuthoritativeTurnCluster(CL-B over CL-A) = (%q, %v)", resolved, err)
	}
	aliasResolved, err := ResolveAuthoritativeTurnCluster(BuildAgentExecutionScope(alice, "CL-B"), alice, "default", "CL-A")
	if err != nil || aliasResolved != "CL-B" {
		t.Fatalf("ResolveAuthoritativeTurnCluster(default alias) = (%q, %v)", aliasResolved, err)
	}

	Agent = svc
	broker := &agentTurnBroker{turns: map[string]*LiveTurn{}, closeCh: make(chan struct{})}
	Turns = broker
	sess := svc.Sessions.CreateWithMeta("u-alice", "CR02", "", "CL-A", "prod", "", "", "", "", "")
	scope := BuildAgentExecutionScope(alice, resolved)
	defCl := resolveChatDefaultCluster(&AgentChatRequest{
		SessionID:      sess.ID,
		SourceCluster:  "CL-B",
		Context:        &AgentChatContext{Cluster: "default"},
		ExecutionScope: scope,
	}, sess, scope)
	if defCl != "CL-B" {
		t.Fatalf("resolveChatDefaultCluster = %q, want CL-B", defCl)
	}

	// 2. Omitted tool cluster uses turn defaultCluster (CL-B); explicit mismatch (CL-A) rejected before any K8s write.
	lt := &LiveTurn{
		sessionID:      sess.ID,
		turnID:         "turn-cr02",
		ownerUserID:    "u-alice",
		actorUserID:    "u-alice",
		defaultCluster: defCl,
		pending:        map[string]string{},
		pendingMeta:    map[string]PendingConfirmMeta{},
		broker:         broker,
	}
	broker.turns[sess.ID] = lt
	applyPendingDelta(lt.pending, lt.pendingMeta, "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-omitted","tool_name":"mcp__kubea__k8s_prepare_secret_update","input":{"namespace":"prod","name":"sec-b","keys":["K"]}}`), defCl)
	applyPendingDelta(lt.pending, lt.pendingMeta, "tool_confirm_request", json.RawMessage(`{"tool_use_id":"tu-alias","tool_name":"mcp__kubea__k8s_prepare_secret_update","input":{"cluster":"default","namespace":"prod","name":"sec-b","keys":["K"]}}`), defCl)

	_, metaOmitted, _, ok1, active1 := broker.LookupPendingToolMeta(sess.ID, "tu-omitted")
	_, metaAlias, _, ok2, active2 := broker.LookupPendingToolMeta(sess.ID, "tu-alias")
	if !ok1 || !active1 || metaOmitted.Cluster != "CL-B" {
		t.Fatalf("omitted cluster meta = %+v (ok=%v active=%v), want CL-B", metaOmitted, ok1, active1)
	}
	if !ok2 || !active2 || metaAlias.Cluster != "CL-B" {
		t.Fatalf("default-alias cluster meta = %+v (ok=%v active=%v), want CL-B", metaAlias, ok2, active2)
	}

	fc := k8sfake.NewSimpleClientset()
	oob := NewAgentSecretOOBStore()
	oob.clientFn = func(string) (kubernetes.Interface, error) { return fc, nil }
	AgentSecretOOB = oob

	if _, err := oob.PrepareSecretChange(context.Background(), alice, PrepareSecretChangeRequest{
		SessionID: sess.ID, TurnID: "turn-cr02", ToolUseID: "tu-omitted", Cluster: "CL-A", Namespace: "prod", Name: "sec-b", Keys: []string{"K"},
	}); !errors.Is(err, ErrK8sOpsBadRequest) && !errors.Is(err, ErrK8sOpsConflict) {
		t.Fatalf("expected cross-cluster PrepareSecretChange mismatch error, got %v", err)
	}
	if len(fc.Actions()) != 0 {
		t.Fatalf("expected 0 K8s actions on cluster mismatch, got %d", len(fc.Actions()))
	}

	// 3. authorizeMCPTool rejects mismatched explicit cluster (CL-A) on scope CL-B.
	scope.SessionID = sess.ID
	scope.TurnID = "turn-cr02"
	if _, err := authorizeMCPTool(withAgentExecutionScope(context.Background(), scope), "k8s_prepare_secret_update", "CL-A", "prod"); err == nil {
		t.Fatal("expected authorizeMCPTool to reject cross-cluster CL-A when scope is CL-B")
	}
	if _, err := authorizeMCPTool(withAgentExecutionScope(context.Background(), scope), "k8s_prepare_secret_update", "default", "prod"); err != nil {
		t.Fatalf("expected authorizeMCPTool to accept default alias normalized to CL-B, got %v", err)
	}
}

func TestPiControlR4H02UnattendedAutoDenyAndHumanFollowUpActor(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-H-02 integration test")
	}

	savedTurns := Turns
	savedAgent := Agent
	t.Cleanup(func() {
		Turns = savedTurns
		Agent = savedAgent
	})

	// Part 1: Real runUnattendedChatWithUsage (NO manual Turns pre-seeding!) auto-denies unexpected tool_confirm_request.
	var confirmDecision atomic.Value
	var confirmTurnID atomic.Value
	var stopHits atomic.Int32
	var hangConfirm atomic.Bool

	mockSidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/chat":
			var body struct {
				SessionID string `json:"session_id"`
				TurnID    string `json:"turn_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			fmt.Fprintf(w, "event: resolved\ndata: {\"session_id\":%q}\n\n", body.SessionID)
			fmt.Fprintf(w, "event: tool_confirm_request\ndata: {\"tool_use_id\":\"tu-unatt-1\",\"tool_name\":\"mcp__kubea__k8s_delete_pod\",\"turn_id\":%q,\"input\":{\"namespace\":\"prod\",\"name\":\"pod-a\"}}\n\n", body.TurnID)
			if fl != nil {
				fl.Flush()
			}
			if hangConfirm.Load() {
				<-r.Context().Done()
				return
			}
			deadline := time.Now().Add(3 * time.Second)
			for confirmDecision.Load() == nil && time.Now().Before(deadline) {
				time.Sleep(15 * time.Millisecond)
			}
			fmt.Fprintf(w, "event: message_delta\ndata: {\"text\":\"auto-denied-ok\"}\n\n")
			fmt.Fprintf(w, "event: done\ndata: {\"text\":\"auto-denied-ok\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/confirm"):
			if hangConfirm.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":"confirm failed"}`)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			confirmDecision.Store(body["decision"])
			confirmTurnID.Store(body["turn_id"])
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			stopHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSidecar.Close()

	svc := setupDualSidecarTestService(t, mockSidecar.URL, "tok-r4-h02")
	svc.Runner = NewClaudeSidecarRunner(mockSidecar.URL, "tok-r4-h02")
	Agent = svc
	broker := &agentTurnBroker{
		turns:   map[string]*LiveTurn{},
		closeCh: make(chan struct{}),
		stopUpstreamTurnAt: func(sessionID, turnID, _ string) error {
			stopHits.Add(1)
			return nil
		},
	}
	Turns = broker
	prov, err := svc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-r4-h02"})
	if err != nil {
		t.Fatal(err)
	}
	invSess := svc.Sessions.CreateWithMeta("system:investigate", "unattended", AgentSessionKindInvestigate, "CL-1", "prod", "", "", "", "", "")
	_, _, _, err = runUnattendedChatWithUsage(context.Background(), svc.Chat, svc.ConfirmTool, &AgentChatRequest{
		SessionID:      invSess.ID,
		Message:        "investigate alert",
		Kind:           AgentSessionKindInvestigate,
		OwnerUserID:    "system:investigate",
		ProviderID:     prov.ID,
		ModelID:        "deepseek-v4-pro",
		ExecutionScope: BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "CL-1", false, false),
	})
	if err != nil {
		t.Fatalf("runUnattendedChatWithUsage auto-deny: %v", err)
	}
	if confirmDecision.Load() != "deny" {
		t.Fatalf("expected unattended auto-deny decision='deny', got %v", confirmDecision.Load())
	}
	if tid, _ := confirmTurnID.Load().(string); tid == "" {
		t.Fatal("expected non-empty turn_id on unattended auto-deny")
	}

	// Confirm failure triggers bounded abort (StopTurn).
	hangConfirm.Store(true)
	abortCtx, abortCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer abortCancel()
	_, _, _, _ = runUnattendedChatWithUsage(abortCtx, svc.Chat, svc.ConfirmTool, &AgentChatRequest{
		SessionID:      invSess.ID,
		Message:        "investigate confirm fail",
		Kind:           AgentSessionKindInvestigate,
		OwnerUserID:    "system:investigate",
		ProviderID:     prov.ID,
		ModelID:        "deepseek-v4-pro",
		ExecutionScope: BuildSystemAgentExecutionScope(AgentSessionKindInvestigate, "CL-1", false, false),
	})
	if stopHits.Load() == 0 {
		t.Fatal("expected bounded abort StopTurn when unattended auto-deny confirm fails")
	}

	// Part 2: Human follow-up on system session -> initiator approves, other user 403, system owner preserved.
	followTurn := &LiveTurn{
		sessionID:   invSess.ID,
		turnID:      "turn-follow-1",
		ownerUserID: "system:investigate",
		actorUserID: "u-alice",
		kind:        AgentSessionKindInvestigate,
		pending:     map[string]string{"tu-follow-1": "mcp__kubea__k8s_delete_pod"},
		pendingMeta: map[string]PendingConfirmMeta{
			"tu-follow-1": {ToolName: "mcp__kubea__k8s_delete_pod", Cluster: "CL-1", Namespace: "prod"},
		},
		broker: broker,
	}
	broker.turns[invSess.ID] = followTurn

	if _, _, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-bob", invSess.ID, "turn-follow-1", "tu-follow-1", "allow", "", nil); err == nil {
		t.Fatal("expected other user u-bob denied on human follow-up confirm")
	} else if st, _, ok := ConfirmErrorHTTPStatus(err); !ok || st != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 for u-bob, got %v (status=%d ok=%v)", err, st, ok)
	}
	if _, _, _, err := broker.ValidateConfirmForTurn(context.Background(), "u-alice", invSess.ID, "turn-follow-1", "tu-follow-1", "allow", "", nil); err != nil {
		t.Fatalf("expected initiator u-alice allowed on human follow-up confirm, got %v", err)
	}
	if gotOwner := svc.Sessions.Get(invSess.ID).OwnerUserID; gotOwner != "system:investigate" {
		t.Fatalf("system session owner mutated: got %q, want %q", gotOwner, "system:investigate")
	}
}

func TestPiControlR4H04ProvisionalDoneToCostReconciledAndColdPodGuard(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-H-04 integration test")
	}

	// Part 1: Provisional done (cost_incomplete=true) -> late step reconciles -> TurnCostReconciledEvent matches Web contract.
	svc := setupDualSidecarTestService(t, "http://127.0.0.1:1", "tok-r4-h04")
	hub := NewAgentUserEventsHub(svc, nil)
	svc.UserEvents = hub
	sess := svc.Sessions.CreateWithOwner("u-alice", "R4 Cost", "", "CL-1", "prod", "", "")
	alice := &store.Principal{User: store.UserSummary{ID: "u-alice", Username: "alice", Status: store.UserStatusActive}}
	_, ch, unsub := hub.Subscribe(alice)
	defer unsub()

	acc := NewTurnUsageAccumulator()
	const turnID = "turn-r4-cost-1"
	attachChatUsageReconcilers(acc, context.Background(), svc.Sessions, sess.ID, turnID)
	attachChatTurnCostReconciledPublisher(acc, hub, sess, turnID)

	// Step 1 finishes on time ($0.10).
	acc.RecordStepResult(TurnStepRecord{
		TurnID: turnID, LedgerID: "led-1", StepKey: "step-1", RoleKind: "main",
		InputTokens: 100, OutputTokens: 20, CostAmount: 0.10, CostCurrency: "USD",
		Inserted: true, Priced: true,
	})
	// Step 2 is in-flight when terminal done arrives.
	releaseStep2, registered2 := acc.BeginStep()
	if !registered2 {
		t.Fatal("expected step 2 registered")
	}
	doneEv := AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"text":"partial"}`)}
	settleAndReconcileTerminalUsage(acc, &doneEv, "done", true)
	var donePayload map[string]any
	if err := json.Unmarshal(doneEv.Data, &donePayload); err != nil {
		t.Fatalf("unmarshal doneEv: %v", err)
	}
	if donePayload["cost_status"] != TurnCostStatusIncomplete || donePayload["cost_incomplete"] != true {
		t.Fatalf("expected provisional done incomplete, got %+v", donePayload)
	}

	// Step 2 completes late and reconciles!
	acc.RecordStepResult(TurnStepRecord{
		TurnID: turnID, LedgerID: "led-2", StepKey: "step-2", RoleKind: "main",
		InputTokens: 200, OutputTokens: 40, CostAmount: 0.25, CostCurrency: "USD",
		Inserted: true, Priced: true,
	})
	releaseStep2()

	// Read turn_cost_reconciled events until final reconciled event clears cost_incomplete (may receive interim update for step-1 while step-2 is in-flight).
	var finalWire map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-ch:
			if ev.Type != "turn_cost_reconciled" || ev.TurnCostReconciled == nil {
				t.Fatalf("expected turn_cost_reconciled event, got %+v", ev)
			}
			raw, err := json.Marshal(ev.TurnCostReconciled)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if inc, exists := wire["cost_incomplete"]; exists && inc == false {
				finalWire = wire
			}
		case <-time.After(time.Until(deadline)):
		}
		if finalWire != nil {
			break
		}
	}
	if finalWire == nil {
		t.Fatal("timed out waiting for final turn_cost_reconciled event with cost_incomplete=false")
	}
	finalRaw, _ := json.Marshal(finalWire)
	if finalWire["session_id"] != sess.ID || finalWire["turn_id"] != turnID {
		t.Fatalf("wrong identity in turn_cost_reconciled: %s", string(finalRaw))
	}
	if finalWire["cost_status"] != TurnCostStatusPriced {
		t.Fatalf("expected cost_status=priced, got %s", string(finalRaw))
	}
	gotTotal, _ := finalWire["total_cost_usd"].(float64)
	gotCost, _ := finalWire["cost_usd"].(float64)
	if gotTotal < 0.349 || gotTotal > 0.351 || gotCost != gotTotal {
		t.Fatalf("expected final cost 0.35, got total=%v cost=%v", gotTotal, gotCost)
	}
	usageMap, ok := finalWire["usage"].(map[string]any)
	if !ok || usageMap["input_tokens"] != float64(300) || usageMap["output_tokens"] != float64(60) {
		t.Fatalf("unexpected usage payload: %s", string(finalRaw))
	}

	// Part 2: ReconcileRecordedSteps failure marks done SSE cost_incomplete=true before emitting.
	failAcc := NewTurnUsageAccumulator()
	failAcc.AddReconcilerWithError("turn-fail-rec", func(_, _ string, _ TurnUsageDelta, _ TurnStepRecord) error {
		return errors.New("transient pg error")
	})
	failAcc.RecordStepResult(TurnStepRecord{
		TurnID: "turn-fail-rec", LedgerID: "led-f1", StepKey: "s-f1", RoleKind: "main",
		InputTokens: 50, OutputTokens: 10, CostAmount: 0.05, CostCurrency: "USD",
		Inserted: true, Priced: true,
	})
	failEv := AgentSSEEvent{Event: "done", Data: json.RawMessage(`{"text":"done"}`)}
	settleAndReconcileTerminalUsage(failAcc, &failEv, "done", true)
	var failPayload map[string]any
	_ = json.Unmarshal(failEv.Data, &failPayload)
	if failPayload["cost_status"] != TurnCostStatusIncomplete || failPayload["cost_incomplete"] != true {
		t.Fatalf("expected failed ReconcileRecordedSteps to mark done incomplete, got %+v", failPayload)
	}

	// Part 3: Cold HA pod with failing KV fails closed in Agent.Chat before calling Sidecar.
	prevHA := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(prevHA) })
	var sidecarHits atomic.Int32
	sc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sidecarHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sc.Close()
	coldSvc := setupDualSidecarTestService(t, sc.URL, "tok-cold")
	SetHARuntime(&HARuntime{KV: &stubGetErrKV{err: errors.New("pg kv unreachable")}, HAEnabled: true})
	coldSettings, err := NewAgentSidecarSettingsStore(filepath.Join(t.TempDir(), "cold.json"))
	if err != nil {
		t.Fatal(err)
	}
	coldSvc.SidecarSettings = coldSettings
	if coldSettings.HasValidatedCache() {
		t.Fatal("expected cold HA settings cache invalid")
	}
	prov, err := coldSvc.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-cold"})
	if err != nil {
		t.Fatal(err)
	}
	var gotErrCode string
	chatErr := coldSvc.Chat(context.Background(), &AgentChatRequest{
		Message: "hi", OwnerUserID: "u-alice", ProviderID: prov.ID, ModelID: "deepseek-v4-pro",
	}, func(ev string, data json.RawMessage) {
		if ev == "error" {
			var m map[string]string
			_ = json.Unmarshal(data, &m)
			gotErrCode = m["code"]
		}
	})
	if chatErr == nil || gotErrCode != "settings_unavailable" || sidecarHits.Load() != 0 {
		t.Fatalf("cold pod guard failed: err=%v code=%q sidecarHits=%d", chatErr, gotErrCode, sidecarHits.Load())
	}
}

func TestPiControlR4H05MainAndSubagentAuditFraming(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-H-05 integration test")
	}
	const (
		sidecarTok = "r4-audit-sidecar-tok"
		mcpTok     = "r4-audit-mcp-tok"
	)
	var mainStep atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		switch {
		case strings.Contains(bodyStr, "SUBAGENT_R4_SLASH") && !strings.Contains(bodyStr, `"role":"tool"`):
			// Subagent parent="a/b", raw="b|c#2" tests delimiter collision framing.
			writeOpenAIToolCallSSE(w, "b|c#2", "mcp__kubea__list_active_alerts", `{}`)
		case mainStep.Add(1) == 1:
			writeOpenAIToolCallSSE(w, "a/b", "Agent", `{"subagent_type":"obs-investigator","description":"r4 framing","prompt":"SUBAGENT_R4_SLASH"}`)
		default:
			writeOpenAITextSSE(w, "r4-audit-done")
		}
	}))
	defer mockLLM.Close()

	sc := startR3PiSidecar(t, sidecarTok, mcpTok)
	svc := setupDualSidecarTestService(t, sc.URL, sidecarTok)
	svc.cfg.MCPToken = mcpTok
	svc.cfg.LLMRouterBaseURL = sc.MockBFF.URL
	svc.Runner = NewClaudeSidecarRunner(sc.URL, sidecarTok)
	sc.SvcPtr.Store(svc)

	prov, err := svc.Providers.Create(AgentProvider{
		Template: AgentTemplateCustom, Name: "MockAuditR4", APIProtocol: AgentAPIProtocolOpenAICompletions,
		BaseURL: mockLLM.URL + "/v1", APIKey: "sk-mock-r4-audit",
		Models: []AgentModel{{ID: "mock-model", Label: "Mock Model", ContextWindow: 128000, EffortLevels: []string{"low"}}}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := svc.Sessions.CreateWithOwner("u-alice", "R4 Audit Framing", "", "", "", "", "")
	if err := svc.Chat(context.Background(), &AgentChatRequest{
		SessionID: sess.ID, Message: "run framing", ProviderID: prov.ID, ModelID: "mock-model", OwnerUserID: "u-alice",
		ExecutionScope: &AgentExecutionScope{UserID: "u-alice", Actor: "u-alice", AllowedMCPTools: []string{"mcp__kubea__list_active_alerts"}},
	}, func(string, json.RawMessage) {}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}

	got := sc.Audits()
	var mainAudit, subAudit *AgentAuditEntry
	seenIDs := map[string]struct{}{}
	for i := range got {
		a := &got[i]
		if a.AuditEventID != "" {
			if _, dup := seenIDs[a.AuditEventID]; dup {
				t.Fatalf("duplicate AuditEventID %q across audits: %+v", a.AuditEventID, got)
			}
			seenIDs[a.AuditEventID] = struct{}{}
		}
		if a.ToolName == "Agent" && a.ParentToolUseID == "" {
			mainAudit = a
		}
		if a.ToolName == "mcp__kubea__list_active_alerts" && a.ParentToolUseID == "a/b" {
			subAudit = a
		}
	}
	if mainAudit == nil || subAudit == nil {
		t.Fatalf("expected distinct main Agent(a/b) and subagent(parent=a/b, raw=b|c#2) audits, got %+v", got)
	}
	if subAudit.AuditEventID == "" || mainAudit.AuditEventID == "" || subAudit.AuditEventID == mainAudit.AuditEventID {
		t.Fatalf("expected distinct non-empty AuditEventIDs, main=%q sub=%q", mainAudit.AuditEventID, subAudit.AuditEventID)
	}
}

func TestPiControlR4H06TornTrailingJSONLAppendAndReadback(t *testing.T) {
	if os.Getenv("KUBEA_TEST_PI_SDK") != "1" {
		t.Skip("set KUBEA_TEST_PI_SDK=1 to run Round-4 R3-H-06 integration test")
	}

	tmpDir := t.TempDir()
	piBase := filepath.Join(tmpDir, "pi-sessions")
	userDir := filepath.Join(piBase, "users", "u-alice")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const sid = "pi:r4-torn-tail"
	jsonlPath := filepath.Join(userDir, "r4-torn-tail.jsonl")

	// Seed valid entry A + torn trailing line without trailing newline.
	entryA := `{"session_id":"pi:r4-torn-tail","user_id":"u-alice","entry_id":"e1","parent_id":"","seq":1,"entry_type":"message","payload":{"role":"user","content":"msg-A"},"created_at":"2026-12-22T00:00:00Z"}`
	if err := os.WriteFile(jsonlPath, []byte(entryA+"\n{\"broken_tail"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Start real Pi Sidecar pointing at piBase so we verify HTTP readback before AND after append.
	sc := startR3PiSidecar(t, "r4-jsonl-tok", "r4-jsonl-mcp", "PI_SESSIONS_BASE="+piBase)
	svc := setupDualSidecarTestService(t, sc.URL, "r4-jsonl-tok")
	sc.SvcPtr.Store(svc)
	sess := svc.Sessions.CreateWithOwner("u-alice", "R4 Torn JSONL", "", "", "", "", "")
	if err := svc.Sessions.touchAfterTurn(sess.ID, sid, "", "", "", "", 0, 0, 0, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-append readback recovers torn tail non-fatally (status="ok").
	rawPre, err := svc.SessionMessagesAuthorized(context.Background(), sess.ID, SessionMessagesAuth{})
	if err != nil {
		t.Fatalf("pre-append SessionMessagesAuthorized failed: %v", err)
	}
	_, hErrPre, _, statusPre, _ := ExtractSessionMessagesDetails(rawPre, true, false)
	if statusPre != "ok" || hErrPre != "" {
		t.Fatalf("expected non-fatal status=ok on torn tail, got status=%q herr=%q raw=%s", statusPre, hErrPre, string(rawPre))
	}

	// 2. Append B and C via real sessionStore.ts (repairs torn line before append).
	nodeScript := fmt.Sprintf(`
import { createLocalSessionStore } from './src/harness/pi/sessionStore.ts';
const store = createLocalSessionStore(%q);
const mk = (seq, text) => ({
  session_id: %q, user_id: 'u-alice', entry_id: 'e' + seq, parent_id: 'e' + (seq - 1),
  seq, entry_type: 'message', payload: seq %% 2 === 0 ? { role: 'assistant', content: [{ type: 'text', text }] } : { role: 'user', content: text },
  created_at: '2026-12-22T00:00:0' + seq + 'Z',
});
const wrote = await store.appendEntries(%q, 'u-alice', [mk(2, 'msg-B'), mk(3, 'msg-C')]);
if (wrote !== 2) throw new Error('expected wrote=2, got ' + wrote);
`, piBase, sid, sid)
	cmd := exec.Command("node", "--import", "tsx", "--input-type=module", "-e", nodeScript)
	cmd.Dir = filepath.Join("..", "agent-sidecar")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("sessionStore appendEntries failed: %v\n%s", err, out.String())
	}

	// 3. Post-append HTTP readback returns A, B, C cleanly with status="ok" and zero corrupt lines.
	rawPost, err := svc.SessionMessagesAuthorized(context.Background(), sess.ID, SessionMessagesAuth{})
	if err != nil {
		t.Fatalf("post-append SessionMessagesAuthorized failed: %v", err)
	}
	msgsRaw, hErrPost, _, statusPost, corruptLines := ExtractSessionMessagesDetails(rawPost, true, false)
	if statusPost != "ok" || hErrPost != "" || corruptLines != 0 {
		t.Fatalf("expected clean post-append readback, got status=%q herr=%q corrupt=%d raw=%s", statusPost, hErrPost, corruptLines, string(rawPost))
	}
	postStr := string(msgsRaw)
	for _, want := range []string{"msg-A", "msg-B", "msg-C"} {
		if !strings.Contains(postStr, want) {
			t.Fatalf("missing %q in post-append messages: %s", want, postStr)
		}
	}
}
