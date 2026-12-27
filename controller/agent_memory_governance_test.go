package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestMemoryV4PlatformPolicyHTTP(t *testing.T) {
	setupZhiweiControllerTestService(t)
	admin := makeCtrlPrincipal("admin", "admin", false, nil)
	admin.PlatformPermissions = []string{"agent.settings.manage"}
	reader := makeCtrlPrincipal("alice", "alice", false, map[string]*store.ClusterGrant{
		"test": {ClusterPermissions: []string{"agent.chat"}},
	})
	const path = "/api/agent/memory/claude-md"
	put := func(body string, status int) int64 {
		t.Helper()
		res := performParamReq(admin, http.MethodPut, path, body, Agent.PutClaudeMd)
		if res.Code != status {
			t.Fatalf("policy status = %d, want %d (%s)", res.Code, status, res.Body)
		}
		var got struct {
			Data struct {
				Revision int64 `json:"revision"`
			} `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Data.Revision
	}
	put(`{"expected_revision":1}`, 400)
	put(`{"content":"policy"}`, 400)
	put(`{"content":"","expected_revision":1}`, 400)
	first := put(`{"content":"previous rule","expected_revision":1}`, 200)
	if first <= 1 {
		t.Fatal("missing CAS revision")
	}
	put(`{"content":"stale","expected_revision":1}`, 409)
	next := put(fmt.Sprintf(`{"content":"active rule","expected_revision":%d}`, first), 200)
	res := performParamReq(reader, http.MethodGet, "/api/agent/memory", "", Agent.GetMemory)
	if !strings.Contains(res.Body.String(), "active rule") || strings.Contains(res.Body.String(), "previous") {
		t.Fatalf("ordinary reader saw incorrect policy: %s", res.Body)
	}
	restore := put(fmt.Sprintf(`{"restore_previous":true,"expected_revision":%d}`, next), 200)
	res = performParamReq(reader, http.MethodGet, "/api/agent/memory", "", Agent.GetMemory)
	if !strings.Contains(res.Body.String(), "previous rule") || strings.Contains(res.Body.String(), "active rule") {
		t.Fatalf("restore failed: %s", res.Body)
	}
	put(fmt.Sprintf(`{"content":"","confirm_clear":true,"expected_revision":%d}`, restore), 200)
}

func TestMemoryV4ExperienceHTTPGovernance(t *testing.T) {
	setupZhiweiControllerTestService(t)
	admin := makeCtrlPrincipal("admin", "admin", false, nil)
	admin.PlatformPermissions = []string{"agent.settings.manage"}
	alice := makeCtrlPrincipal("alice", "alice", false, map[string]*store.ClusterGrant{
		"test": {ClusterPermissions: []string{"agent.chat"}},
	})
	const path = "/api/agent/experiences"
	draft := readExperienceResponse(t, performParamReq(alice, http.MethodPost, path, `{
		"title":"Pending", "symptoms":"Pod Pending","root_cause":"PVC 未绑定","resolution":"修复存储类型",
		"cluster_scope":"test","namespace_scope":"apps","applicability":"使用动态卷"
	}`, Agent.CreateExperience))
	item := path + "/" + draft.ID
	publish := item + "/publish"
	if res := performParamReq(admin, http.MethodPost, publish, experienceRevisionJSON(draft.Revision), Agent.PublishExperience, "id", draft.ID); res.Code != 400 {
		t.Fatalf("publish incomplete item: %d", res.Code)
	}
	edited := readExperienceResponse(t, performParamReq(alice, http.MethodPut, item,
		fmt.Sprintf(`{"expected_revision":%d,"verification_steps":"检查 PVC Bound"}`, draft.Revision), Agent.UpdateExperience, "id", draft.ID))
	if edited.NamespaceScope != "apps" || edited.Applicability != "使用动态卷" || edited.VerificationSteps == "" {
		t.Fatalf("partial edit lost fields: %+v", edited)
	}
	pub := readExperienceResponse(t, performParamReq(admin, http.MethodPost, publish, experienceRevisionJSON(edited.Revision), Agent.PublishExperience, "id", draft.ID))
	body := fmt.Sprintf(`{"expected_revision":%d,"namespace_scope":"other"}`, pub.Revision)
	if res := performParamReq(alice, http.MethodPut, item, body, Agent.UpdateExperience, "id", draft.ID); res.Code != 403 {
		t.Fatalf("author edited published experience: %d", res.Code)
	}
	review := readExperienceResponse(t, performParamReq(admin, http.MethodPut, item, body, Agent.UpdateExperience, "id", draft.ID))
	if review.Status != store.ExperienceStatusDraft || review.NamespaceScope != "other" || review.ExpiresAt != "" || review.VerifiedAt != "" {
		t.Fatalf("review not invalidated: %+v", review)
	}
}
