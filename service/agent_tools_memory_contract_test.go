package service

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPersonalMemoryWriteSchemaDocumentsConstraints(t *testing.T) {
	typ := reflect.TypeOf(agentPersonalMemoryWriteInput{})
	wantSubstrings := map[string][]string{
		"Action":         {"create", "correct", "extend"},
		"EntityKey":      {"斜杠", "preference/", "project/", "service/", "cluster_scope"},
		"ClusterScope":   {"全局偏好"},
		"NamespaceScope": {"cluster_scope"},
		"EvidenceQuote":  {"逐字原话", "content"},
		"Content":        {"逐字一致"},
	}
	for fieldName, subs := range wantSubstrings {
		f, ok := typ.FieldByName(fieldName)
		if !ok {
			t.Fatalf("missing field %s on agentPersonalMemoryWriteInput", fieldName)
		}
		desc := f.Tag.Get("jsonschema")
		for _, sub := range subs {
			if !strings.Contains(desc, sub) {
				t.Errorf("field %s jsonschema tag %q missing required hint %q", fieldName, desc, sub)
			}
		}
	}
}

func TestPersonalMemoryWriteDistinctActionableErrors(t *testing.T) {
	svc := &AgentService{}
	svc.MemoryV2 = NewAgentMemoryV2Service(svc, nil, "")
	userScope := &AgentExecutionScope{
		ScopeVersion:      AgentScopeVersionV2,
		AuthMode:          AgentAuthModeInteractive,
		PermissionMode:    "default",
		UserID:            "u-test",
		Actor:             "tester",
		AutoMemoryEnabled: true,
		AllowedMCPTools: []string{
			"mcp__kubea__personal_memory_write",
			"mcp__kubea__personal_memory_delete",
		},
	}
	ctxWithUser := withAgentExecutionScope(context.Background(), userScope)

	extractText := func(res *mcp.CallToolResult) string {
		if res == nil || len(res.Content) == 0 {
			return ""
		}
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			return tc.Text
		}
		return ""
	}

	cases := []struct {
		name string
		ctx  context.Context
		in   agentPersonalMemoryWriteInput
	}{
		{
			name: "memory disabled blocks write",
			ctx: withAgentExecutionScope(context.Background(), &AgentExecutionScope{
				ScopeVersion:    AgentScopeVersionV2,
				AuthMode:        AgentAuthModeInteractive,
				PermissionMode:  "default",
				MemoryDisabled:  true,
				UserID:          "u-test",
				AllowedMCPTools: []string{"mcp__kubea__personal_memory_write"},
			}),
			in: agentPersonalMemoryWriteInput{Title: "t", Content: "c"},
		},
		{
			name: "plan mode blocks write",
			ctx: withAgentExecutionScope(context.Background(), &AgentExecutionScope{
				ScopeVersion:    AgentScopeVersionV2,
				AuthMode:        AgentAuthModeInteractive,
				PermissionMode:  "plan",
				UserID:          "u-test",
				AllowedMCPTools: []string{"mcp__kubea__personal_memory_write"},
			}),
			in: agentPersonalMemoryWriteInput{Title: "t", Content: "c"},
		},
		{
			name: "empty title and content",
			ctx:  ctxWithUser,
			in:   agentPersonalMemoryWriteInput{},
		},
		{
			name: "missing turn evidence",
			ctx:  ctxWithUser,
			in:   agentPersonalMemoryWriteInput{Title: "t", Content: "c"},
		},
	}

	seen := make(map[string]string)
	for _, tc := range cases {
		res, _, err := svc.toolPersonalMemoryWrite(tc.ctx, nil, tc.in)
		if err != nil {
			t.Fatalf("%s: unexpected transport error: %v", tc.name, err)
		}
		if res == nil || !res.IsError {
			t.Fatalf("%s: expected IsError=true result, got %#v", tc.name, res)
		}
		msg := strings.TrimSpace(extractText(res))
		if msg == "" {
			t.Fatalf("%s: empty error message", tc.name)
		}
		if prev, dup := seen[msg]; dup {
			t.Errorf("%s and %s returned identical error message %q", prev, tc.name, msg)
		}
		seen[msg] = tc.name
	}
}
