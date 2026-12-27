package controller

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"sigs.k8s.io/yaml"
)

// 只解析本组接口使用的 OpenAPI 节点，沿响应引用核对实际暴露的 JSON 字段。
type agentAPINode struct {
	Ref         string                  `json:"$ref"`
	Name        string                  `json:"name"`
	In          string                  `json:"in"`
	Parameters  []agentAPINode          `json:"parameters"`
	Responses   map[string]agentAPINode `json:"responses"`
	RequestBody *agentAPINode           `json:"requestBody"`
	Content     map[string]agentAPINode `json:"content"`
	Schema      *agentAPINode           `json:"schema"`
	AllOf       []agentAPINode          `json:"allOf"`
	Properties  map[string]agentAPINode `json:"properties"`
	Items       *agentAPINode           `json:"items"`
}

func TestAgentOpenAPIContract(t *testing.T) {
	raw, err := os.ReadFile("../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type pathItem struct {
		Get    agentAPINode `json:"get"`
		Put    agentAPINode `json:"put"`
		Post   agentAPINode `json:"post"`
		Delete agentAPINode `json:"delete"`
	}
	var doc struct {
		Paths      map[string]pathItem                `json:"paths"`
		Components map[string]map[string]agentAPINode `json:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	resolve := func(n agentAPINode) agentAPINode {
		if section, name, ok := strings.Cut(strings.TrimPrefix(n.Ref, "#/components/"), "/"); ok {
			return doc.Components[section][name]
		}
		return n
	}
	fields := func(n *agentAPINode) map[string]agentAPINode {
		props := make(map[string]agentAPINode)
		if n != nil {
			s := resolve(*n)
			for _, part := range append(s.AllOf, s) {
				for name, value := range resolve(part).Properties {
					props[name] = resolve(value)
				}
			}
		}
		return props
	}
	var checkType func(t *testing.T, props map[string]agentAPINode, typ reflect.Type)
	checkType = func(t *testing.T, props map[string]agentAPINode, typ reflect.Type) {
		t.Helper()
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := f.Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			if name == "-" {
				continue
			}
			if f.Anonymous && name == "" {
				checkType(t, props, f.Type)
				continue
			}
			if name == "" {
				name = f.Name
			}
			if _, ok := props[name]; !ok {
				t.Errorf("missing %s.%s", typ, name)
			}
		}
	}
	checkFields := func(t *testing.T, schema *agentAPINode, dto any) {
		t.Helper()
		checkType(t, fields(schema), reflect.TypeOf(dto))
	}
	data := func(op agentAPINode) agentAPINode {
		return fields(resolve(op.Responses["200"]).Content["application/json"].Schema)["data"]
	}
	const audit = "source actor actor_type via_agent session_id turn_id tool_use_id keyword page page_size "
	for _, tc := range []struct {
		path, query string
		entry       any
	}{
		{"/api/agent/capabilities", "cluster", nil},
		{"/api/agent/sessions/{id}/capabilities", "cluster", nil},
		{"/api/audit/platform", audit + "cluster kind method tool_name", service.PlatformAuditEntry{}},
		{"/api/agent/audit", audit + "cluster tool_name decision", service.AgentAuditEntry{}},
		{"/api/k8s/hosts/audit", audit + "host_id risk_level risk_tier", service.HostAuditEntry{}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			op := doc.Paths[tc.path].Get
			query := make(map[string]bool)
			for _, param := range op.Parameters {
				if p := resolve(param); p.In == "query" {
					query[p.Name] = true
				}
			}
			for _, name := range strings.Fields(tc.query) {
				if !query[name] {
					t.Errorf("missing query parameter %s", name)
				}
			}
			body := data(op)
			if tc.entry != nil {
				checkFields(t, body.Properties["items"].Items, tc.entry)
			} else {
				checkFields(t, &body, service.AgentSessionCapabilitiesResponse{})
				checkFields(t, body.Properties["plugins"].Items, service.AgentVisiblePluginInfo{})
				checkFields(t, body.Properties["slash_commands"].Items, service.AgentSlashCommandInfo{})
			}
		})
	}
	t.Run("host scopes", func(t *testing.T) {
		me := data(doc.Paths["/api/auth/me"].Get)
		checkFields(t, &me, service.AuthMeDTO{})
		checkFields(t, me.Properties["host_scopes"].Items, store.HostScope{})
		bindings := doc.Paths["/api/iam/users/{id}/bindings"]
		for _, op := range []agentAPINode{bindings.Get, bindings.Put} {
			items := data(op).Properties["items"].Items
			checkFields(t, items, service.RoleBindingDTO{})
			scope := fields(items)["host_scope"]
			checkFields(t, &scope, store.HostScope{})
		}
		req := bindings.Put.RequestBody
		if req == nil {
			t.Fatal("missing PUT bindings body")
		}
		input := fields(req.Content["application/json"].Schema)["bindings"].Items
		checkFields(t, input, service.UserBindingInput{})
		scope := fields(input)["host_scope"]
		checkFields(t, &scope, store.HostScope{})
	})

	t.Run("memory dream experience and log export contracts", func(t *testing.T) {
		for _, p := range []string{
			"/api/agent/memory",
			"/api/agent/sessions/{id}/memory",
			"/api/agent/memories/personal",
			"/api/agent/memories/personal/{id}",
			"/api/agent/memories/personal/{id}/revisions",
			"/api/agent/memories/personal/{id}/rollback",
			"/api/agent/memories/personal/{id}/restore",
			"/api/agent/memories/personal/{id}/resolve-conflict",
			"/api/agent/memories/undo",
			"/api/agent/experiences",
			"/api/agent/experiences/{id}",
			"/api/agent/experiences/{id}/quarantine",
			"/api/agent/memories/dream/preference",
			"/api/agent/memories/dream/run",
			"/api/agent/memories/dream/runs",
			"/api/agent/sessions/{id}/log-exports/{refId}/download",
		} {
			if _, ok := doc.Paths[p]; !ok {
				t.Errorf("missing OpenAPI path %s", p)
			}
		}

		schemas := doc.Components["schemas"]
		checkSchema := func(name string, dto any) {
			t.Helper()
			s, ok := schemas[name]
			if !ok {
				t.Errorf("missing OpenAPI schema %s", name)
				return
			}
			checkFields(t, &s, dto)
		}

		checkSchema("PersonalMemory", store.AgentPersonalMemoryRecord{})
		personalSchema := schemas["PersonalMemory"]
		conflictSchema := fields(&personalSchema)["conflict_note"]
		checkFields(t, &conflictSchema, store.PersonalMemoryConflict{})
		checkSchema("PersonalMemoryRevision", store.PersonalMemoryRevision{})
		checkSchema("TroubleshootingExperience", store.AgentTroubleshootingExperienceRecord{})
		checkSchema("DreamPreference", store.PersonalMemoryPreferences{})
		checkSchema("MemoryDreamRun", store.AgentMemoryDreamRunRecord{})
		dreamSchema := schemas["MemoryDreamRun"]
		govItem := fields(&dreamSchema)["governance_suggestions"].Items
		checkFields(t, govItem, store.DreamGovernanceSuggestion{})
		checkSchema("SessionMemoryPolicy", store.MemorySessionPolicy{})

		turnMemSchema := schemas["TurnMemoryRecord"]
		turnMemProps := fields(&turnMemSchema)
		checkFields(t, turnMemProps["recalls"].Items, store.TurnMemoryRecallItem{})
		checkFields(t, turnMemProps["saved"].Items, store.TurnMemorySavedItem{})

		quarantineResp := data(doc.Paths["/api/agent/experiences/{id}/quarantine"].Post)
		checkFields(t, &quarantineResp, store.AgentTroubleshootingExperienceRecord{})

		undoBody := doc.Paths["/api/agent/memories/undo"].Post.RequestBody
		if undoBody == nil {
			t.Fatal("missing POST /api/agent/memories/undo requestBody")
		}
		checkFields(t, undoBody.Content["application/json"].Schema, store.MemoryUndoRequest{})

		if _, ok := schemas["LogExportToolResult"]; !ok {
			t.Error("missing OpenAPI schema LogExportToolResult")
		}
	})
}
