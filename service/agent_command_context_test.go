package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestSessionCommandForwardsBoundHistoryAndWorkspace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req["sdk_session_id"] != "sdk" || req["user_id"] != "alice" || req["workspace_id"] != "ws" || req["command"] != "/context" || req["execution_scope"] == nil || req["credentials"] != nil {
			t.Error("invalid idle command context")
		}
		info, ok := req["model_info"].(map[string]any)
		if !ok || info["model"] != "test-model" || info["context_window"] != float64(262144) || req["llm_router_token"] != nil {
			t.Error("expected session window without routing credentials")
		}
		_, _ = w.Write([]byte(`{"summary":"ok","data":{}}`))
	}))
	defer server.Close()
	s := &AgentService{cfg: &config.AgentConfig{SidecarURL: server.URL}}
	sess := &AgentSession{ID: "sess", OwnerUserID: "alice", SdkSessionID: "sdk", WorkspaceID: "ws", ModelID: "test-model", LastContextWindow: 262144}
	_, msg, err := s.forwardSessionCommandToSidecar(t.Context(), sess, &store.Principal{}, "/context", AgentSessionCommandRequest{})
	if err != nil || msg != "ok" {
		t.Fatal(err, msg)
	}
}

func TestExternalWriteNeverReplaysUncertainOrCompletedCalls(t *testing.T) {
	for _, kind := range []string{ActionKindRemediation, ActionKindHostExec, ActionKindK8sWrite} {
		for _, executionErr := range []error{nil, context.DeadlineExceeded} {
			s := &AgentService{ActionLedger: NewAgentActionLedgerService(nil)}
			in := PrepareExternalActionInput{ActionID: "act", ActionKind: kind, SessionID: "sid", TurnID: "tid", ParamsSHA256: ComputeParamsSHA256("digest-only")}
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			execute := func() error { calls++; cancel(); return executionErr }
			if err := s.runExternalWrite(ctx, in, execute); !errors.Is(err, executionErr) {
				t.Fatal(err)
			}
			if err := s.runExternalWrite(t.Context(), in, execute); err == nil || calls != 1 {
				t.Fatal("duplicate executed", err, calls)
			}
			rec, err := s.ActionLedger.Get(t.Context(), "act")
			want := store.AgentExternalActionStatusSucceeded
			if executionErr != nil {
				want = store.AgentExternalActionStatusUnknown
			}
			if err != nil || rec == nil || rec.Status != want {
				t.Fatal(rec, err)
			}
		}
	}
}

func TestRemediationWriteRejectsMissingLedgerAndNewCardReplay(t *testing.T) {
	inv := &AgentInvestigator{agent: &AgentService{}}
	calls := 0
	write := func() error { calls++; return nil }
	req := remediationToolRequest{Tool: "restart", Namespace: "ns", TargetName: "app"}
	if err := inv.runRemediationWrite(t.Context(), "report", "card1", req, write); err == nil || calls != 0 {
		t.Fatal("missing ledger allowed execution")
	}
	inv.agent.ActionLedger = NewAgentActionLedgerService(nil)
	if err := inv.runRemediationWrite(t.Context(), "report", "card1", req, write); err != nil {
		t.Fatal(err)
	}
	req.Reason = "same request, new wording"
	if err := inv.runRemediationWrite(t.Context(), "report", "card2", req, write); err == nil || calls != 1 {
		t.Fatal("same effect executed twice")
	}
}

func TestCheckpointManifestPreservesZeroSizeAndHashes(t *testing.T) {
	var entry CheckpointFileEntry
	if err := json.Unmarshal([]byte(`{"path":"empty","kind":"modified","before_sha256":"first","after_sha256":"next","before_size":0,"after_size":1}`), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.BeforeSize == nil || *entry.BeforeSize != 0 || entry.BeforeSHA256 != "first" || entry.AfterSHA256 != "next" || entry.Kind != "modified" {
		t.Fatal(entry)
	}
}
