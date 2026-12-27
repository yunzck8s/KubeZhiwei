package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	postTurnExtractTimeout    = 45 * time.Second
	postTurnExtractLLMTimeout = 30 * time.Second
	postTurnExtractMaxTokens  = 4096
	autoWriteMinConfidence    = 0.80
	inboxProposeMinConfidence = 0.55
	postTurnDedupMaxEntries   = 4096
)

type extractedExperienceCandidate struct {
	Title      string   `json:"title"`
	Category   string   `json:"category"`
	Symptoms   string   `json:"symptoms"`
	RootCause  string   `json:"root_cause"`
	Resolution string   `json:"resolution"`
	Tags       []string `json:"tags"`
	Confidence float64  `json:"confidence"`
}

func extractMemoryJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if start := strings.Index(s, "```"); start >= 0 {
		rest := s[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			s = strings.TrimSpace(rest[:end])
		}
	}
	first := strings.IndexByte(s, '{')
	last := strings.LastIndexByte(s, '}')
	if first < 0 || last <= first {
		return ""
	}
	return s[first : last+1]
}

func callDirectLLMWithCreds(ctx context.Context, credsList []*AgentCredentials, sysPrompt, userPrompt string) (string, error) {
	var lastErr error
	for _, creds := range credsList {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if creds == nil {
			continue
		}
		text, err := CallAnthropicDirect(ctx, creds, DirectLLMRequest{
			SystemPrompt: sysPrompt,
			UserPrompt:   userPrompt,
			MaxTokens:    postTurnExtractMaxTokens,
			Timeout:      postTurnExtractLLMTimeout,
		})
		if err == nil && strings.TrimSpace(text) != "" {
			return text, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// resolvePlatformOnlyDirectLLMCredentials 仅解析平台级直连凭据，绝不使用任何用户的个人私有 BYOK 供应商。
func resolvePlatformOnlyDirectLLMCredentials(s *AgentService) []*AgentCredentials {
	all := ResolveDirectLLMCredentials(s, nil)
	out := make([]*AgentCredentials, 0, len(all))
	for _, c := range all {
		if c == nil || c.OwnerScope == AgentProviderOwnerScopePersonal {
			continue
		}
		out = append(out, c)
	}
	return out
}

// extractSystemExperienceViaLLM 在系统梦境整理中仅使用平台级凭据归纳排障经验草稿（绝不使用个人 BYOK）。
func extractSystemExperienceViaLLM(ctx context.Context, w *AgentMemoryDreamWorker, sess DreamSessionCandidate, cleanTitle, cleanBody string) (extractedExperienceCandidate, bool) {
	if w == nil || w.agent == nil {
		return extractedExperienceCandidate{}, false
	}
	credsList := resolvePlatformOnlyDirectLLMCredentials(w.agent)
	if len(credsList) == 0 {
		return extractedExperienceCandidate{}, false
	}
	sysPrompt := fmt.Sprintf(`你是 KubeZhiwei 排障经验归纳器。当前日期：%s。
任务：从系统告警分诊或定时巡检会话摘要中，归纳一条可复用的排障经验草稿（仅输出合法 JSON，严禁编造或包含任何密钥/Token/密码/PII）：
{"title":"标题","category":"kubernetes|network|database|operations","symptoms":"故障现象","root_cause":"根因结论","resolution":"处置与验证步骤","tags":["tag"],"confidence":0.75}
若信息不足以形成有价值的排障经验，返回 {"title":""}。`, time.Now().UTC().Format("2006-01-02"))
	userPrompt := fmt.Sprintf("会话标题：%s\n集群：%s\n内容摘要：\n%s",
		truncateRunes(cleanTitle, 200),
		truncateRunes(strings.TrimSpace(SanitizeAuditText(sess.SourceCluster)), 100),
		truncateRunes(cleanBody, 2400),
	)
	raw, err := callDirectLLMWithCreds(ctx, credsList, sysPrompt, userPrompt)
	if err != nil || strings.TrimSpace(raw) == "" {
		return extractedExperienceCandidate{}, false
	}
	obj := extractMemoryJSONObject(raw)
	if obj == "" {
		return extractedExperienceCandidate{}, false
	}
	var parsed extractedExperienceCandidate
	if err := json.Unmarshal([]byte(obj), &parsed); err != nil {
		return extractedExperienceCandidate{}, false
	}
	sanitized := sanitizeExperienceRecord(store.AgentTroubleshootingExperienceRecord{
		Title:      parsed.Title,
		Category:   parsed.Category,
		Symptoms:   parsed.Symptoms,
		RootCause:  parsed.RootCause,
		Resolution: parsed.Resolution,
		Tags:       parsed.Tags,
	})
	if sanitized.Title == "" || sanitized.Symptoms == "" || sanitized.RootCause == "" || sanitized.Resolution == "" {
		return extractedExperienceCandidate{}, true
	}
	conf := parsed.Confidence
	if conf <= 0 {
		conf = 0.65
	} else if conf > 1 {
		conf = 1
	}
	tags := sanitized.Tags
	if len(tags) > 10 {
		tags = tags[:10]
	}
	return extractedExperienceCandidate{
		Title:      truncateRunes(sanitized.Title, 200),
		Category:   truncateRunes(sanitized.Category, 64),
		Symptoms:   truncateRunes(sanitized.Symptoms, 800),
		RootCause:  truncateRunes(sanitized.RootCause, 800),
		Resolution: truncateRunes(sanitized.Resolution, 800),
		Tags:       tags,
		Confidence: conf,
	}, true
}

// IsContentHashSuppressed 判断指定用户的 content_hash 是否命中 rejected 墓碑。
func (s *AgentMemoryInboxService) IsContentHashSuppressed(ctx context.Context, userID, contentHash string) (bool, error) {
	uid := strings.TrimSpace(userID)
	h := strings.TrimSpace(contentHash)
	if uid == "" || h == "" {
		return false, nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.IsContentHashSuppressed(ctx, uid, h)
	}
	key := uid + "\x00" + h
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.memV2 != nil {
		s.memV2.mu.RLock()
		defer s.memV2.mu.RUnlock()
		if s.memV2.rejectedHashes[uid][h] {
			return true, nil
		}
	}
	id, ok := s.byUserHash[key]
	if !ok {
		return false, nil
	}
	rec, exists := s.items[id]
	return exists && rec.Status == store.MemoryInboxStatusRejected, nil
}

// PersonalMemoryHashExists 判断用户正式个人记忆中是否已存在相同 content_hash。
func (s *AgentMemoryInboxService) PersonalMemoryHashExists(ctx context.Context, userID, contentHash string) (bool, error) {
	uid := strings.TrimSpace(userID)
	h := strings.TrimSpace(contentHash)
	if uid == "" || h == "" {
		return false, nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.PersonalMemoryHashExists(ctx, uid, h)
	}
	if s.memV2 == nil {
		return false, nil
	}
	existing, err := s.memV2.ListPersonalMemories(ctx, uid, "")
	if err != nil {
		return false, err
	}
	for _, pm := range existing {
		if store.ComputeMemoryContentHash(pm.Title, pm.Content) == h {
			return true, nil
		}
	}
	return false, nil
}

func dreamMatchesScope(run *store.AgentMemoryDreamRunRecord, kind, owner string) bool {
	system := kind == AgentSessionKindInvestigate || kind == AgentSessionKindSchedule
	if run.Scope == store.DreamScopeSystem {
		return system
	}
	return !system && owner == run.UserID
}

// RunPersonalWithOptions 执行个人范围梦境整理；force=true 时跳过 dream_enabled 检查，仍强制本人隔离/活动回合跳过/锁/墓碑。
func (w *AgentMemoryDreamWorker) RunPersonalWithOptions(ctx context.Context, userID, sessionID string, force bool) (*store.AgentMemoryDreamRunRecord, error) {
	uid := strings.TrimSpace(userID)
	sid := strings.TrimSpace(sessionID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if sid != "" {
		return nil, fmt.Errorf("%w: personal hygiene does not accept session_id", store.ErrValidation)
	}
	return w.runDream(ctx, store.DreamScopePersonal, uid, nil, force)
}

func buildSystemDreamDraft(ctx context.Context, w *AgentMemoryDreamWorker, sess DreamSessionCandidate, cleanTitle, cleanBody string) (store.AgentTroubleshootingExperienceRecord, bool) {
	if cand, handled := extractSystemExperienceViaLLM(ctx, w, sess, cleanTitle, cleanBody); handled {
		if cand.Title == "" || cand.Confidence < inboxProposeMinConfidence {
			return store.AgentTroubleshootingExperienceRecord{}, false
		}
		return store.AgentTroubleshootingExperienceRecord{
			Title:           cand.Title,
			Category:        cand.Category,
			Symptoms:        cand.Symptoms,
			RootCause:       cand.RootCause,
			Resolution:      cand.Resolution,
			ClusterScope:    strings.TrimSpace(SanitizeAuditText(sess.SourceCluster)),
			Tags:            cand.Tags,
			Status:          store.ExperienceStatusDraft,
			AuthorUserID:    dreamSystemAuthorID,
			AuthorName:      dreamSystemAuthorName,
			SourceSessionID: sess.SessionID,
			Confidence:      cand.Confidence,
			SourceKind:      store.MemorySourceKindDream,
		}, true
	}
	plan := NormalizeMemoryQuery(cleanTitle + " " + cleanBody)
	if len(plan.Terms) == 0 {
		return store.AgentTroubleshootingExperienceRecord{}, false
	}
	return store.AgentTroubleshootingExperienceRecord{
		Title:           truncateRunes(cleanTitle, 200),
		Category:        inferExperienceCategory(plan.Terms),
		Symptoms:        truncateRunes(cleanBody, 800),
		RootCause:       "待人工复核确认根因（由 Dream Worker 自动归纳草稿）",
		Resolution:      "待人工复核处置步骤后发布",
		ClusterScope:    strings.TrimSpace(SanitizeAuditText(sess.SourceCluster)),
		Tags:            plan.Tags,
		Status:          store.ExperienceStatusDraft,
		AuthorUserID:    dreamSystemAuthorID,
		AuthorName:      dreamSystemAuthorName,
		SourceSessionID: sess.SessionID,
		Confidence:      0.65,
		SourceKind:      store.MemorySourceKindDream,
	}, true
}
