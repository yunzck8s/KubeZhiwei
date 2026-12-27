package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// This fixture deliberately compiles against the shipped V3 and V4 implementations.
// The separate acceptance test asserts the V4 bounds against the identical inputs.
type memorySampleResult struct {
	expected, hits, selected, unrelated, bytes, violations, writes int
	p50, p95                                                       time.Duration
}

func runMemorySample(t *testing.T) memorySampleResult {
	t.Helper()
	ctx := context.Background()
	var calls atomic.Int64
	mock := memoryLLMFixture(t, `{"items":[]}`, func() { calls.Add(1) })
	svc, m, h, _, _ := setupMemoryV3TestAgent(t, mock.URL)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	m.nowFn = func() time.Time { return now }
	h.nowFn = m.nowFn
	const uid = "memory-fixture"
	for i := 0; i < 13; i++ {
		r := store.AgentPersonalMemoryRecord{ID: fmt.Sprintf("p-%03d", i), Title: "归档标签", Content: "other", Kind: "note", UserID: uid, Revision: 1, UpdatedAt: now.Add(time.Duration(i) * time.Minute).Format(time.RFC3339), CreatedAt: now.Format(time.RFC3339), SourceKind: "manual"}
		if i == 0 {
			r.Title = "订单中心"
			r.Content = "order-api"
			r.Tags = []string{"订单中心"}
		}
		m.personal[r.ID] = r
	}
	for i := 0; i < 501; i++ {
		e := store.AgentTroubleshootingExperienceRecord{ID: fmt.Sprintf("e-%03d", i), Title: "归档操作", Symptoms: "unrelated", RootCause: "other", Resolution: "check", Status: "published", Revision: 1, UpdatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(90 * 24 * time.Hour).Format(time.RFC3339), ClusterScope: "a"}
		if i == 0 {
			e.Title = "order-api"
			e.Symptoms = "order-api"
		}
		if i > 0 {
			e.HitCount = 100
		}
		m.experiences[e.ID] = e
	}
	queries := []struct {
		message, cluster string
		want             []string
	}{
		{"order-api", "a", []string{"p-000", "e-000"}},
		{"排查订单中心", "a", []string{"p-000"}},
		{"order-api", "b", []string{"p-000"}},
		{"zznomatch", "a", nil},
	}
	var result memorySampleResult
	var elapsed []time.Duration
	for round := -2; round < 25; round++ {
		for _, q := range queries {
			var ids []string
			start := time.Now()
			var prompt string
			const batch = 16
			for range batch {
				ids = ids[:0]
				prompt = svc.buildTurnMemoryPromptAndEmitRecalls(ctx, uid, q.cluster, q.message, "", "", false, func(_ string, data json.RawMessage) {
					var f struct {
						Items []store.TurnMemoryRecallItem `json:"items"`
					}
					if err := json.Unmarshal(data, &f); err != nil {
						t.Fatal(err)
					}
					for _, item := range f.Items {
						ids = append(ids, item.ID)
					}
				})
			}
			if round >= 0 {
				elapsed = append(elapsed, time.Since(start)/batch)
			}
			if round != 0 {
				continue
			}
			result.expected += len(q.want)
			result.bytes += len(prompt)
			for _, id := range ids {
				result.selected++
				matched := false
				for _, want := range q.want {
					if id == want {
						matched = true
						result.hits++
						break
					}
				}
				if !matched {
					result.unrelated++
				}
				if q.cluster == "b" && strings.HasPrefix(id, "e-") {
					result.violations++
				}
			}
		}
	}
	sort.Slice(elapsed, func(i, j int) bool { return elapsed[i] < elapsed[j] })
	result.p50, result.p95 = elapsed[49], elapsed[94]
	if len(m.personal) != 13 || len(m.experiences) != 501 {
		result.writes++
	}
	for id, e := range m.experiences {
		if e.LastReferencedAt != "" || e.Revision != 1 || id == "e-000" && e.HitCount != 0 {
			result.writes++
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected recall model calls=%d", calls.Load())
	}
	return result
}

func TestMemoryComparisonSample(t *testing.T) {
	r := runMemorySample(t)
	t.Logf("expected=%d hits=%d selected=%d unrelated=%d violations=%d bytes=%d writes=%d model_calls=0 p50=%s p95=%s", r.expected, r.hits, r.selected, r.unrelated, r.violations, r.bytes, r.writes, r.p50, r.p95)
	if r.writes != 0 || r.violations != 0 {
		t.Fatal("passive recall changed persistent state or crossed scopes")
	}
}
