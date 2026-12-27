package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type authzMatrixFixture struct {
	Version int               `json:"version"`
	Cases   []authzMatrixCase `json:"cases"`
}

type authzMatrixCase struct {
	Name          string              `json:"name"`
	Scope         AgentExecutionScope `json:"scope"`
	Tool          string              `json:"tool"`
	ExpectedAllow bool                `json:"expected_allow"`
}

func TestSharedAgentAuthzMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "agent_authz_matrix.json"))
	if err != nil {
		t.Fatalf("read shared authz matrix: %v", err)
	}
	var fixture authzMatrixFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse shared authz matrix: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("shared authz matrix must contain cases")
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			sc := tc.Scope
			dec := &mcpAuthzDecision{
				Scope:        &sc,
				SystemKind:   sc.SystemKind,
				IsSuperAdmin: sc.IsSuperAdmin,
				UserID:       sc.UserID,
				Actor:        sc.UserID,
			}
			err := checkMCPToolPolicy(context.Background(), dec, stripMCPToolPrefix(tc.Tool), "")
			allowed := err == nil
			if allowed != tc.ExpectedAllow {
				t.Fatalf("tool=%s allow=%v want=%v (err=%v)", tc.Tool, allowed, tc.ExpectedAllow, err)
			}
		})
	}
}
