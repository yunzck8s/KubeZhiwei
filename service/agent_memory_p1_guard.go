package service

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	// Layer1PolicyMaxBytes Layer 1 CLAUDE.md 注入字节上限（8 KiB）。
	Layer1PolicyMaxBytes = 8 * 1024
	// Layer2ExperiencesMaxBytes Layer 2 已发布排障经验注入字节上限（6 KiB）。
	Layer2ExperiencesMaxBytes = 6 * 1024
	// Layer2ExperiencesMaxItems Layer 2 已发布排障经验注入条数上限。
	Layer2ExperiencesMaxItems = 5
	// Layer3PersonalMaxBytes Layer 3 个人记忆注入总字节上限（6 KiB）。
	Layer3PersonalMaxBytes = 6 * 1024
	// Layer3PersonalItemMaxBytes Layer 3 单条个人记忆注入字节上限（2 KiB）。
	Layer3PersonalItemMaxBytes = 2 * 1024
)

// ExtractMemorySearchTerms 委托统一混合检索规范化器提取实体、错误码、连字符 K8s 资源名与中文运维术语。
// 无有效实体或术语时返回空切片。
func ExtractMemorySearchTerms(message string) []string {
	plan := NormalizeMemoryQuery(message)
	if len(plan.Terms) == 0 {
		return nil
	}
	return plan.Terms
}

// SearchExperiencesByMessage 基于统一混合检索（过滤前置 + 相关性阈值保护）召回 Layer 2 已发布排障经验；
// 无匹配或无有效关键词时直接返回空切片，严禁回退倾倒全局 top-5 静态经验，也不累加 hit_count。
func SearchExperiencesByMessage(ctx context.Context, memSvc *AgentMemoryV2Service, cluster, message string, limit int) []store.AgentTroubleshootingExperienceRecord {
	if memSvc == nil || strings.TrimSpace(message) == "" {
		return []store.AgentTroubleshootingExperienceRecord{}
	}
	if limit <= 0 || limit > Layer2ExperiencesMaxItems {
		limit = Layer2ExperiencesMaxItems
	}
	hybrid := memSvc.hybrid
	if hybrid == nil {
		hybrid = NewAgentMemoryHybridService(memSvc, nil)
	}
	out, err := hybrid.SearchExperiencesHybrid(ctx, store.ExperienceListFilter{
		Status:            store.ExperienceStatusPublished,
		Keyword:           message,
		ClusterScope:      strings.TrimSpace(cluster),
		EnforceVisibility: true, Diagnostic: true,
		Limit: limit,
	})
	if err != nil || out == nil {
		return []store.AgentTroubleshootingExperienceRecord{}
	}
	return out
}

// SanitizePersonalMemoryRecord 对 Layer 3 个人记忆执行凭据脱敏（写入与读取投影双重防护）。
func SanitizePersonalMemoryRecord(in store.AgentPersonalMemoryRecord) store.AgentPersonalMemoryRecord {
	in.Title = strings.TrimSpace(SanitizeAuditText(in.Title))
	in.Content = strings.TrimSpace(SanitizeAuditText(in.Content))
	tags := make([]string, 0, len(in.Tags))
	seen := make(map[string]struct{}, len(in.Tags))
	for _, t := range in.Tags {
		clean := strings.TrimSpace(SanitizeAuditText(t))
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		tags = append(tags, clean)
	}
	in.Tags = tags
	return in
}

// ShouldAccumulateRoundText 判断 message_delta 事件是否属于主代理文本（排除带 parent_id / parent_tool_use_id 的子代理流）。
func ShouldAccumulateRoundText(data json.RawMessage) (string, bool) {
	var d struct {
		Text            string `json:"text"`
		ParentID        string `json:"parent_id"`
		ParentToolUseID string `json:"parent_tool_use_id"`
	}
	if json.Unmarshal(data, &d) != nil {
		return "", false
	}
	if strings.TrimSpace(d.ParentID) != "" || strings.TrimSpace(d.ParentToolUseID) != "" {
		return "", false
	}
	return d.Text, true
}

// TruncateUTF8Bytes 按 UTF-8 字符边界安全截断文本至 maxBytes 字节以内，并返回是否发生了截断。
func TruncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// FilterPersonalMemories 按可选关键词与标签过滤个人记忆（永不返回 nil 切片）。
func FilterPersonalMemories(items []store.AgentPersonalMemoryRecord, keyword string, tags []string) []store.AgentPersonalMemoryRecord {
	kwLower := strings.ToLower(strings.TrimSpace(keyword))
	wantTags := make([]string, 0, len(tags))
	for _, t := range tags {
		if clean := strings.ToLower(strings.TrimSpace(t)); clean != "" {
			wantTags = append(wantTags, clean)
		}
	}
	out := make([]store.AgentPersonalMemoryRecord, 0, len(items))
	for _, item := range items {
		if kwLower != "" && !personalMemoryMatchesKeyword(item, kwLower) {
			continue
		}
		if len(wantTags) > 0 && !personalMemoryHasAllTags(item, wantTags) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func personalMemoryMatchesKeyword(item store.AgentPersonalMemoryRecord, kwLower string) bool {
	if strings.Contains(strings.ToLower(item.Title), kwLower) ||
		strings.Contains(strings.ToLower(item.Content), kwLower) {
		return true
	}
	for _, t := range item.Tags {
		if strings.Contains(strings.ToLower(t), kwLower) {
			return true
		}
	}
	return false
}

func personalMemoryHasAllTags(item store.AgentPersonalMemoryRecord, wantTags []string) bool {
	if len(item.Tags) == 0 {
		return false
	}
	have := make(map[string]struct{}, len(item.Tags))
	for _, t := range item.Tags {
		have[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	for _, wt := range wantTags {
		if _, ok := have[wt]; !ok {
			return false
		}
	}
	return true
}
