package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func TestAgentReliabilityInternalEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rs := store.NewRedisStoreFromClient(rdb, 2*time.Second)
	defer rs.Close()

	prevRT := service.GetHARuntime()
	prevAgent := service.Agent
	prevTurns := service.Turns
	service.SetHARuntime(&service.HARuntime{Redis: rs, PodName: "pod-ctrl-test"})
	t.Cleanup(func() {
		if service.Turns != nil && service.Turns != prevTurns {
			service.Turns.Close()
		}
		service.Turns = prevTurns
		service.Agent = prevAgent
		service.SetHARuntime(prevRT)
	})

	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/replay") {
			active := true
			_ = json.NewEncoder(w).Encode(service.SidecarReplayResponse{
				TurnID:    "t-ctrl-1",
				Truncated: false,
				OldestSeq: 1,
				LatestSeq: 1,
				Active:    &active,
				Events: []service.SidecarReplayEvent{
					{EventSeq: 1, Event: "message_delta", Data: json.RawMessage(`{"text":"caught up"}`)},
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecarSrv.Close()

	service.InitAgentService(&config.AgentConfig{
		Enabled:      true,
		SidecarURL:   sidecarSrv.URL,
		SidecarToken: "p3-secret-sidecar-tok",
	})

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// 1. Fail-closed auth: missing/wrong SIDECAR_TOKEN returns 401
	wUnauth := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "wrong-tok", `{"session_id":"s-1","turn_id":"t-1","step_id":"step-1"}`)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong sidecar token, got %d (%s)", wUnauth.Code, wUnauth.Body.String())
	}

	// 2. Step commit: 200 fresh -> 200 idempotent retry -> 409 step_payload_conflict -> 409 stale_generation
	stepBody := `{"session_id":"s-c1","turn_id":"t-c1","step_id":"step-1","lease_generation":2,"status":"committed","last_entry_seq":4,"payload":{"text":"ok"}}`
	withoutLease := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "p3-secret-sidecar-tok", stepBody)
	if withoutLease.Code != http.StatusConflict || !strings.Contains(withoutLease.Body.String(), `"stale_generation"`) {
		t.Fatalf("step without active lease must be rejected: %d", withoutLease.Code)
	}
	if err := rdb.MSet(t.Context(), store.RedisKeyAgentTurnActive("s-c1"), "t-c1", store.RedisKeyAgentTurnLeaseGen("s-c1"), "2").Err(); err != nil {
		t.Fatal(err)
	}
	w1 := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "p3-secret-sidecar-tok", stepBody)
	if w1.Code != http.StatusOK || !strings.Contains(w1.Body.String(), `"replayed":false`) {
		t.Fatalf("fresh step-commit failed: %d %s", w1.Code, w1.Body.String())
	}
	w2 := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "p3-secret-sidecar-tok", stepBody)
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"replayed":true`) {
		t.Fatalf("idempotent step-commit retry failed: %d %s", w2.Code, w2.Body.String())
	}
	wConflict := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "p3-secret-sidecar-tok",
		`{"session_id":"s-c1","turn_id":"t-c1","step_id":"step-1","lease_generation":2,"status":"committed","last_entry_seq":4,"payload":{"text":"tampered"}}`)
	if wConflict.Code != http.StatusConflict || !strings.Contains(wConflict.Body.String(), `"step_payload_conflict"`) {
		t.Fatalf("expected 409 step_payload_conflict, got %d %s", wConflict.Code, wConflict.Body.String())
	}
	wStale := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/step-commit", "p3-secret-sidecar-tok",
		`{"session_id":"s-c1","turn_id":"t-c1","step_id":"step-2","lease_generation":1,"status":"committed","last_entry_seq":5,"payload":{"text":"late"}}`)
	if wStale.Code != http.StatusConflict || !strings.Contains(wStale.Body.String(), `"stale_generation"`) {
		t.Fatalf("expected 409 stale_generation, got %d %s", wStale.Code, wStale.Body.String())
	}

	// 3. Action ledger prepare -> transition -> invalid transition -> list
	wPrep := doJSONReq(r, http.MethodPost, "/api/agent/internal/actions/prepare", "p3-secret-sidecar-tok",
		`{"action_id":"act-c1","session_id":"s-c1","turn_id":"t-c1","action_kind":"k8s_write","target_summary":"Deployment/app/web","params_sha256":"`+strings.Repeat("a", 64)+`"}`)
	if wPrep.Code != http.StatusOK || !strings.Contains(wPrep.Body.String(), `"created":true`) {
		t.Fatalf("action prepare failed: %d %s", wPrep.Code, wPrep.Body.String())
	}
	wExec := doJSONReq(r, http.MethodPost, "/api/agent/internal/actions/act-c1/transition", "p3-secret-sidecar-tok", `{"status":"executing"}`)
	if wExec.Code != http.StatusOK || !strings.Contains(wExec.Body.String(), `"executing"`) {
		t.Fatalf("action transition to executing failed: %d %s", wExec.Code, wExec.Body.String())
	}
	wBadTrans := doJSONReq(r, http.MethodPost, "/api/agent/internal/actions/act-c1/transition", "p3-secret-sidecar-tok", `{"status":"reconciled"}`)
	if wBadTrans.Code != http.StatusConflict || !strings.Contains(wBadTrans.Body.String(), `"invalid_action_transition"`) {
		t.Fatalf("expected 409 invalid_action_transition, got %d %s", wBadTrans.Code, wBadTrans.Body.String())
	}
	wList := doJSONReq(r, http.MethodGet, "/api/agent/internal/actions?session_id=s-c1&turn_id=t-c1", "p3-secret-sidecar-tok", "")
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"act-c1"`) {
		t.Fatalf("action list failed: %d %s", wList.Code, wList.Body.String())
	}

	// 4. Takeover endpoint via Valkey + Sidecar replay
	ctx := context.Background()
	metaRaw, _ := json.Marshal(map[string]any{
		"session_id":        "s-ctrl-takeover",
		"turn_id":           "t-ctrl-1",
		"owner_pod":         "pod-dead",
		"owner_sidecar_url": sidecarSrv.URL,
		"owner_user_id":     "u-1",
		"started_at_ns":     time.Now().UnixNano(),
		"lease_generation":  1,
	})
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnActive("s-ctrl-takeover"), "t-ctrl-1", time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnMeta("s-ctrl-takeover"), string(metaRaw), 10*time.Minute).Err()
	_ = rs.Client().Set(ctx, store.RedisKeyAgentTurnLeaseGen("s-ctrl-takeover"), "1", time.Hour).Err()

	wTakeover := doJSONReq(r, http.MethodPost, "/api/agent/internal/turns/takeover", "p3-secret-sidecar-tok", `{"session_id":"s-ctrl-takeover","turn_id":"t-ctrl-1"}`)
	if wTakeover.Code != http.StatusOK || !strings.Contains(wTakeover.Body.String(), `"taken_over"`) || !strings.Contains(wTakeover.Body.String(), `"lease_generation":2`) {
		t.Fatalf("internal takeover failed: %d %s", wTakeover.Code, wTakeover.Body.String())
	}
}
