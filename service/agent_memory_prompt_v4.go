package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// JSON lines delimit untrusted text. Count the actual UTF-8 representation including headings.
func appendMemorySections(m *ThreeLayerMemoryContext, scores map[string]ScoredExperience, sections *[]string, recalls *[]store.TurnMemoryRecallItem) {
	budget := Layer3PersonalMaxBytes
	personal := func(heading string, rows []store.AgentPersonalMemoryRecord, limit int) {
		var lines []string
		for _, raw := range rows {
			if limit > 0 && len(lines) >= limit {
				break
			}
			r := SanitizePersonalMemoryRecord(raw)
			reason := "固定指令"
			if r.Kind == "note" {
				reason = "本轮关键词匹配"
			}
			checked, _ := time.Parse(time.RFC3339Nano, r.LastVerifiedAt)
			if r.Kind == "note" && (checked.IsZero() || time.Since(checked) > 24*time.Hour) {
				reason += "，需实时复查"
			}
			line, _ := json.Marshal(map[string]any{"id": r.ID, "revision": r.Revision, "kind": r.Kind, "scope": []string{r.ClusterScope, r.NamespaceScope}, "source": r.SourceKind, "verified_at": r.LastVerifiedAt, "title": r.Title, "content": r.Content, "reason": reason})
			cost := len(line) + 1
			if len(lines) == 0 {
				cost += len(heading) + 2
			}
			if len(line) > Layer3PersonalItemMaxBytes || cost > budget {
				continue
			}
			budget -= cost
			lines = append(lines, string(line))
			*recalls = append(*recalls, store.TurnMemoryRecallItem{ID: r.ID, Revision: r.Revision, Layer: "personal", Kind: r.Kind, Title: r.Title, Tags: r.Tags, ClusterScope: r.ClusterScope, NamespaceScope: r.NamespaceScope, VerifiedAt: r.LastVerifiedAt, Reason: reason, ExpiresAt: r.ExpiresAt})
		}
		if len(lines) > 0 {
			*sections = append(*sections, heading+"\n"+strings.Join(lines, "\n"))
		}
	}
	personal("## Layer 3：个人偏好与固定指令", m.PersonalInstructions, 0)
	personal("## Layer 3：个人笔记与术语", m.PersonalNotes, 12)
	heading := "## Layer 2：已发布的团队排障经验"
	budget = Layer2ExperiencesMaxBytes - len(heading) - 2
	var lines []string
	for _, e := range m.Experiences {
		if len(lines) >= Layer2ExperiencesMaxItems {
			break
		}
		line, _ := json.Marshal(map[string]any{"id": e.ID, "revision": e.Revision, "kind": "experience", "scope": []string{e.ClusterScope, e.NamespaceScope}, "source": e.SourceKind, "verified_at": e.VerifiedAt, "title": e.Title, "category": e.Category, "适用条件": e.Applicability, "现象": e.Symptoms, "根因": e.RootCause, "方案": e.Resolution, "验证": e.VerificationSteps})
		if len(line)+1 > budget {
			continue
		}
		budget -= len(line) + 1
		lines = append(lines, string(line))
		sc := scores[e.ID]
		*recalls = append(*recalls, store.TurnMemoryRecallItem{ID: e.ID, Revision: e.Revision, Layer: "experience", Kind: "experience", Title: e.Title, Category: e.Category, ClusterScope: e.ClusterScope, NamespaceScope: e.NamespaceScope, Tags: e.Tags, VerifiedAt: e.VerifiedAt, ExpiresAt: firstNonEmptyTrimmed(e.ExpiresAt, sc.ExpiresAt), Score: sc.Score, Reason: "混合检索匹配"})
	}
	if len(lines) > 0 {
		*sections = append(*sections, heading+"\n"+strings.Join(lines, "\n"))
	}
}

func (s *AgentService) filterCurrentRecalls(ctx context.Context, uid string, records map[string]*store.AgentTurnMemoryRecallRecord, principal ...*store.Principal) {
	if s.MemoryV2 == nil {
		for _, rec := range records {
			rec.Recalls = []store.TurnMemoryRecallItem{}
		}
		return
	}
	var personal map[string]int64
	visibility := CurrentExperienceVisibility(ctx, uid, false, principal...)
	checked := map[string]bool{}
	for _, rec := range records {
		keep := rec.Recalls[:0]
		for _, it := range rec.Recalls {
			switch it.Layer {
			case "personal":
				if personal == nil {
					personal = map[string]int64{}
					if rows, err := s.MemoryV2.ListPersonalMemoriesV4(ctx, uid, "", "active"); err == nil {
						for _, r := range rows {
							if visibility.Allows(r.ClusterScope, r.NamespaceScope) {
								personal[r.ID] = r.Revision
							}
						}
					}
				}
				if rev, ok := personal[it.ID]; !ok || it.Revision > 0 && rev != it.Revision {
					continue
				}
			case "experience":
				if !visibility.Allows(it.ClusterScope, it.NamespaceScope) {
					continue
				}
				key := fmt.Sprintf("%s/%d/%s/%s", it.ID, it.Revision, it.ClusterScope, it.NamespaceScope)
				if _, ok := checked[key]; !ok {
					e, err := s.MemoryV2.GetExperience(ctx, it.ID)
					checked[key] = err == nil && e != nil && visibility.Allows(e.ClusterScope, e.NamespaceScope) && (it.Revision == 0 || it.Revision == e.Revision) && experienceApplicable(*e, it.ClusterScope, it.NamespaceScope, time.Now())
				}
				if !checked[key] {
					continue
				}
			default:
				continue
			}
			keep = append(keep, it)
		}
		rec.Recalls = keep
	}
}
