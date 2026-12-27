package controller

import (
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net/http"
	"strings"
	"testing"
)

func TestMemoryV4ExperienceListAndReferenceScope(t *testing.T) {
	setupZhiweiControllerTestService(t)
	admin := makeCtrlPrincipal("admin", "admin", false, nil)
	admin.PlatformPermissions = []string{"agent.settings.manage"}
	viewer := makeCtrlPrincipal("alice", "alice", false, map[string]*store.ClusterGrant{"prod": {ClusterPermissions: []string{"agent.chat"}, NamespacePermissions: map[string][]string{"apps": {"pod.read"}}}})
	const path = "/api/agent/experiences"
	ctx := t.Context()
	var denied string
	for _, ns := range []string{"apps", "finance"} {
		draft, err := service.Agent.MemoryV2.ProposeExperience(ctx, store.AgentTroubleshootingExperienceRecord{
			Title: "team-" + ns, ClusterScope: "prod", NamespaceScope: ns, Symptoms: "timeout", Applicability: "导出大报表",
			RootCause: "未建索引", Resolution: "建立索引", VerificationSteps: "检查执行计划", AuthorUserID: "admin",
		})
		if err != nil {
			t.Fatal(err)
		}
		pub, err := service.Agent.MemoryV2.PublishExperience(ctx, *draft)
		if err != nil {
			t.Fatal(err)
		}
		if ns == "finance" {
			denied = pub.ID
		}
	}
	for _, user := range []*store.Principal{admin, viewer} {
		res := performParamReq(user, http.MethodGet, path, "", Agent.ListExperiences)
		if res.Code != 200 || !strings.Contains(res.Body.String(), "team-apps") || strings.Contains(res.Body.String(), "team-finance") != (user == admin) {
			t.Fatalf("list for %s = %d %s", user.User.ID, res.Code, res.Body)
		}
	}
	res := performParamReq(viewer, http.MethodPost, fmt.Sprintf("%s/%s/reference", path, denied), `{"event_type":"detail_read"}`, Agent.RecordExperienceReference, "id", denied)
	if res.Code != 404 {
		t.Fatalf("cross namespace reference: %d %s", res.Code, res.Body)
	}
}
