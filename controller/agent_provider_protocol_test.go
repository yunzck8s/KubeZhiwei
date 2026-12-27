package controller

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestUpdateProviderProtocolRoundTrip(t *testing.T) {
	setupZhiweiControllerTestService(t)
	owner := makeCtrlPrincipal("u-protocol", "tester", false, map[string]*store.ClusterGrant{
		"TST-1": {ClusterPermissions: []string{"agent.chat"}},
	})
	const path = "/api/agent/providers"
	w := performParamReq(owner, http.MethodPost, path, `{"template":"deepseek","name":"Provider","api_key":"mock-key"}`, Agent.CreateProvider)
	var created struct{ Data service.AgentProvider }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &created) != nil || created.Data.ID == "" {
		t.Fatalf("create provider: HTTP %d", w.Code)
	}
	edit := path + "?id=" + created.Data.ID
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"api_protocol":"openai-completions","auth_style":"auth_token","base_url":"https://api.deepseek.com/v1"}`, http.StatusOK},
		{`{"name":"Renamed"}`, http.StatusOK},
		{`{"api_protocol":"unsupported"}`, http.StatusBadRequest},
	} {
		w = performParamReq(owner, http.MethodPut, edit, tc.body, Agent.UpdateProvider)
		if w.Code != tc.status {
			t.Fatalf("update %s: HTTP %d, want %d", tc.body, w.Code, tc.status)
		}
		w = performParamReq(owner, http.MethodGet, path, "", Agent.ListProviders)
		var listed struct {
			Data struct{ Providers []service.AgentProvider }
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listed) != nil {
			t.Fatalf("list providers: HTTP %d", w.Code)
		}
		found := false
		for _, p := range listed.Data.Providers {
			if p.ID == created.Data.ID {
				found = p.APIProtocol == service.AgentAPIProtocolOpenAICompletions
			}
		}
		if !found {
			t.Fatalf("provider protocol lost after %s", tc.body)
		}
	}
}
