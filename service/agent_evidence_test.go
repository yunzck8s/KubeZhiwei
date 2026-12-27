package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func readAgentEvidence(t *testing.T, res *mcp.CallToolResult, budget int) map[string]any {
	t.Helper()
	raw := res.Content[0].(*mcp.TextContent).Text
	var row map[string]any
	if res.IsError || len(raw) > budget || !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &row) != nil {
		t.Fatalf("invalid evidence or exceeded %d bytes: %s", budget, raw)
	}
	return row
}

func TestAgentEvidenceMetricRank(t *testing.T) {
	s := &AgentService{}
	for _, tt := range []struct{ expr, want string }{
		{"sum(topk(10, up))", "promql_topk"},
		{"bottomk without (pod,job) (3, up)", "promql_bottomk"},
		{"topk BY (instance) (# Note\n 2, up)", "promql_topk"},
		{"up{foo=\"topk(10, up)\"} # bottomk(3, up)", ""},
		{"mytopk(10, up)", ""},
		{"increase(restarts[24h])", ""},
	} {
		res, _, _ := agentMetricResult(s, tt.expr, []int{1, 2})
		if tt.want == "" {
			if got := res.Content[0].(*mcp.TextContent).Text; got != "[1,2]" {
				t.Errorf("%s changed ordinary result: %s", tt.expr, got)
			}
			continue
		}
		row := readAgentEvidence(t, res, 8192)
		if row["selection"] != tt.want || row["total"] != nil || row["omitted"] != nil || row["shown"] != float64(2) || row["is_complete"] != false {
			t.Errorf("%s rank metadata: %v", tt.expr, row)
		}
	}
	res, _, _ := agentMetricResult(s, "topk(5,up)", []int(nil))
	row := readAgentEvidence(t, res, 8192)
	if row["is_complete"] != false || row["total"] != nil || len(row["items"].([]any)) != 0 {
		t.Fatalf("empty metrics must not assert global zero: %v", row)
	}
}

func TestAgentEvidenceArrayBudget(t *testing.T) {
	s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 512}}
	vals := make([]string, 20)
	for i := range vals {
		vals[i] = strings.Repeat("样本", 10)
	}
	for _, total := range []int{-1, 42} {
		res, _, _ := agentListResult(s, vals, total, "latest_event")
		row := readAgentEvidence(t, res, 512)
		n := len(row["items"].([]any))
		if n <= 0 || n >= len(vals) || row["shown"] != float64(n) || row["is_complete"] != false || row["truncated"] != true {
			t.Errorf("budget truncation lost coverage: %v", row)
		}
		if total < 0 && (row["total"] != nil || row["omitted"] != nil) || total >= 0 && (row["total"] != float64(total) || row["omitted"] != float64(total-n)) {
			t.Errorf("incorrect total after byte trimming: %v", row)
		}
	}
	res, _, _ := s.toolResult(vals)
	row := readAgentEvidence(t, res, 512)
	if row["total"] != float64(len(vals)) || row["omitted"] != float64(len(vals)-len(row["items"].([]any))) || row["selection"] != "byte_budget" {
		t.Fatalf("missing generic coverage: %v", row)
	}
	res, _, _ = agentListResult(s, vals[:1], 1, "dump_records")
	row = readAgentEvidence(t, res, 512)
	if row["is_complete"] != true || row["omitted"] != float64(0) || row["shown"] != float64(1) {
		t.Fatalf("full list: %v", row)
	}
}

func TestAgentEvidenceUTF8ObjectBudget(t *testing.T) {
	for _, budget := range []int{1, 4, 15, 20, 96, 117, 256, 512} {
		s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: budget}}
		res, _, _ := s.toolResult(map[string]string{"data": strings.Repeat("巡检⭐", 300)})
		raw := res.Content[0].(*mcp.TextContent).Text
		if len(raw) > budget || !utf8.ValidString(raw) || strings.Contains(raw, "�") {
			t.Fatalf("invalid UTF-8 budget %d: %q", budget, raw)
		}
		if budget >= 96 {
			row := readAgentEvidence(t, res, budget)
			if row["truncated"] != true || row["is_complete"] != false {
				t.Fatalf("missing truncation metadata: %v", row)
			}
		}
	}
}

func TestAgentEvidenceAggregateBudget(t *testing.T) {
	s := &AgentService{cfg: &config.AgentConfig{ToolResultMaxBytes: 1300}}
	raw := map[string]any{
		"events":    map[string]any{"total": 60, "items": make([]EventItem, 50), "items_coverage": evidenceCoverage(60, 50, "latest_event")},
		"top_paths": map[string]any{"slow_paths": make([]TopPathItem, 10), "slow_paths_coverage": evidenceCoverage(-1, 10, "top_slow")},
	}
	res, _, _ := s.agentAggregateResult(raw)
	row := readAgentEvidence(t, res, 1300)
	events := row["events"].(map[string]any)
	paths := row["top_paths"].(map[string]any)
	shown := len(events["items"].([]any))
	c := events["items_coverage"].(map[string]any)
	if shown < 1 || shown >= 50 || c["shown"] != float64(shown) || c["total"] != float64(60) || c["omitted"] != float64(60-shown) || c["is_complete"] != false {
		t.Errorf("miscounted events: %v", events)
	}
	pc := paths["slow_paths_coverage"].(map[string]any)
	if n := len(paths["slow_paths"].([]any)); n < 1 || n >= 10 || pc["shown"] != float64(n) || pc["total"] != nil || pc["omitted"] != nil || pc["is_complete"] != false {
		t.Errorf("miscounted top paths: %v", paths)
	}
}

type evidenceDumpRepo struct {
	store.OOMRepository
	total int
	err   error
	last  store.OOMDumpRecordFilter
	calls int
}

func (r *evidenceDumpRepo) ListRecords(ctx context.Context, filter store.OOMDumpRecordFilter) ([]store.OOMDumpRecord, int, error) {
	if ctx.Err() != nil || filter.Page != 1 || filter.PageSize != 200 {
		return nil, 0, errors.New("invalid HA request")
	}
	r.last = filter
	r.calls++
	return []store.OOMDumpRecord{{ID: "allowed", Namespace: "prod", Cluster: "c1"}, {ID: "hidden", Namespace: "dev", Cluster: "c1"}}, r.total, r.err
}

func TestAgentEvidenceOOMPageBeforeAuthorization(t *testing.T) {
	old := GetHARuntime()
	t.Cleanup(func() { SetHARuntime(old) })
	repo := &evidenceDumpRepo{total: 201}
	SetHARuntime(&HARuntime{OOM: repo})
	dec := &mcpAuthzDecision{EffCluster: "c1", Scope: &AgentExecutionScope{AllowedClusters: []string{"*"}, AllowedNamespaces: []string{"prod"}}}
	for _, total := range []int{201, 2} {
		repo.total = total
		rows, complete, err := agentOOMRecords(context.Background(), dec, "", "", "")
		if f := repo.last; f.Cluster != "c1" || f.IncludeUnattributed || len(f.AllowedNamespaces) != 1 || f.AllowedNamespaces[0] != "prod" {
			t.Fatalf("request must be scoped before count and pagination: %+v", f)
		}
		if err != nil || complete != (total == 2) || len(rows) != 1 || rows[0].ID != "allowed" {
			t.Fatalf("authorization or HA completeness lost: %v %v %v", rows, complete, err)
		}
	}
	dec.Scope.AllowedNamespaces = nil
	if _, _, err := agentOOMRecords(context.Background(), dec, "", "", ""); err == nil || repo.calls != 2 {
		t.Fatal("missing namespace grants must deny before query")
	}
	dec.IsSuperAdmin = true
	if _, _, err := agentOOMRecords(context.Background(), dec, "", "", ""); err != nil || !repo.last.IncludeUnattributed || repo.last.Cluster != "c1" || repo.last.AllowedNamespaces != nil {
		t.Fatalf("full administrator default scope must retain legacy records: %+v", repo.last)
	}
	if _, _, err := agentOOMRecords(context.Background(), dec, "c1", "", ""); err != nil || repo.last.IncludeUnattributed {
		t.Fatal("explicit cluster must exclude legacy records")
	}
	repo.err = errors.New("storage unavailable")
	if _, complete, err := agentOOMRecords(context.Background(), dec, "", "", ""); err == nil || complete {
		t.Fatal("failed HA lookup must not look like an empty success")
	}
}

func TestAgentEvidenceLogNamespace(t *testing.T) {
	d := &mcpAuthzDecision{Scope: &AgentExecutionScope{}}
	for _, tc := range []struct {
		allowed         []string
		requested, want string
		ok              bool
	}{
		{nil, "", "", false}, {[]string{"prod"}, "", "prod", true}, {[]string{"prod", "dev"}, "", "", false},
		{[]string{"prod", "dev"}, " dev ", "dev", true}, {[]string{"prod"}, "other", "", false}, {[]string{" "}, "", "", false},
	} {
		d.Scope.AllowedNamespaces = tc.allowed
		if got, err := agentLogNamespace(d, tc.requested); got != tc.want || (err == nil) != tc.ok {
			t.Errorf("requested %q allowed %v: %q, %v", tc.requested, tc.allowed, got, err)
		}
	}
	d.Scope.AllNamespaces = true
	if got, err := agentLogNamespace(d, ""); got != "" || err != nil {
		t.Fatal("unrestricted query changed")
	}
}
