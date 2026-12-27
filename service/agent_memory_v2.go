package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ThreeLayerMemoryContext 知微台三层记忆上下文（Layer 1 平台硬规则 + Layer 2 已发布排障经验 + Layer 3 个人指令/笔记）
type ThreeLayerMemoryContext struct {
	PlatformPolicy       string                                       `json:"platform_policy"`
	PersonalInstructions []store.AgentPersonalMemoryRecord            `json:"personal_instructions"`
	PersonalNotes        []store.AgentPersonalMemoryRecord            `json:"personal_notes"`
	Experiences          []store.AgentTroubleshootingExperienceRecord `json:"experiences"`
}

type standaloneMemoryV2File struct {
	Journal          personalJournal                                       `json:"personal_journal,omitempty"`
	PersonalRevision int64                                                 `json:"personal_revision,omitempty"`
	Personal         map[string]store.AgentPersonalMemoryRecord            `json:"personal"`
	Experiences      map[string]store.AgentTroubleshootingExperienceRecord `json:"experiences"`
	RejectedHashes   map[string]map[string]bool                            `json:"rejected_hashes,omitempty"`
	ReferenceKeys    map[string]map[string]bool                            `json:"reference_keys,omitempty"`
}

// AgentMemoryV2Service 三层记忆与经验库管理服务（Layer 1 CLAUDE.md + Layer 2 全局排障经验 + Layer 3 个人记忆；HA PG + 单机 JSON 回退）
type AgentMemoryV2Service struct {
	agent    *AgentService
	repo     store.AgentMemoryRepository
	hybrid   *AgentMemoryHybridService
	inbox    *AgentMemoryInboxService
	filePath string
	nowFn    func() time.Time

	mu               sync.RWMutex
	personal         map[string]store.AgentPersonalMemoryRecord
	personalRevision int64
	journal          personalJournal
	snapshotErr      error
	rejectedHashes   map[string]map[string]bool
	referenceKeys    map[string]map[string]bool
	experiences      map[string]store.AgentTroubleshootingExperienceRecord
}

// SetHybridService 注入混合检索与显式引用记录服务。
func (s *AgentMemoryV2Service) SetHybridService(h *AgentMemoryHybridService) {
	if s == nil {
		return
	}
	s.hybrid = h
}

// SetInboxService 注入个人记忆收件箱服务（用于在删除个人记忆时登记防重提墓碑）。
func (s *AgentMemoryV2Service) SetInboxService(in *AgentMemoryInboxService) {
	if s == nil {
		return
	}
	s.inbox = in
}

// RecordExperienceReference 幂等记录显式引用事件（不递增 business revision）。
func (s *AgentMemoryV2Service) RecordExperienceReference(ctx context.Context, ev store.ExperienceReferenceEvent) (bool, error) {
	if s == nil {
		return false, nil
	}
	h := s.hybrid
	if h == nil {
		h = NewAgentMemoryHybridService(s, nil)
	}
	return h.RecordReference(ctx, ev)
}

// NewAgentMemoryV2Service 创建三层记忆服务（repo 为 nil 时若全局 HA 未启用则回退 standalone JSON 文件）
func NewAgentMemoryV2Service(agent *AgentService, repo store.AgentMemoryRepository, standaloneFile string) *AgentMemoryV2Service {
	s := &AgentMemoryV2Service{
		agent:          agent,
		repo:           repo,
		filePath:       strings.TrimSpace(standaloneFile),
		nowFn:          func() time.Time { return time.Now().UTC() },
		personal:       make(map[string]store.AgentPersonalMemoryRecord),
		journal:        newPersonalJournal(),
		rejectedHashes: make(map[string]map[string]bool),
		referenceKeys:  make(map[string]map[string]bool),
		experiences:    make(map[string]store.AgentTroubleshootingExperienceRecord),
	}
	if s.filePath != "" && s.activeRepo() == nil {
		s.loadStandaloneFile()
	}
	return s
}

func (s *AgentMemoryV2Service) activeRepo() store.AgentMemoryRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil {
		return store.NewPostgresAgentMemoryRepo(rt.Postgres)
	}
	return nil
}

func (s *AgentMemoryV2Service) loadStandaloneFile() {
	raw, err := os.ReadFile(s.filePath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		s.snapshotErr = err
		return
	}
	var snap standaloneMemoryV2File
	if err := json.Unmarshal(raw, &snap); err != nil {
		s.snapshotErr = err
		logger.Warn("读取个人记忆快照失败，暂停写入")
		return
	}
	s.personalRevision = snap.PersonalRevision
	s.journal = snap.Journal
	s.journal.init()
	cutoff := s.nowFn().UTC().Add(90 * 24 * time.Hour)
	legacyDeadline := cutoff.Format(time.RFC3339)
	migrated := false
	if snap.Personal != nil {
		s.personal = snap.Personal
		for _, rec := range s.personal {
			s.personalRevision = max(s.personalRevision, rec.Revision)
		}
		for id, rec := range s.personal {
			if rec.Status == "" && rec.Kind == store.PersonalMemoryKindNote && rec.SourceKind == store.MemorySourceKindAutoExtract {
				rec.Status, rec.UserEdited = store.PersonalMemoryActive, true
				deadline := cutoff
				if at, err := time.Parse(time.RFC3339Nano, rec.LastVerifiedAt); err == nil {
					deadline = at.Add(90 * 24 * time.Hour)
				}
				if expiry, _ := time.Parse(time.RFC3339Nano, rec.ExpiresAt); rec.ExpiresAt == "" || expiry.After(deadline) {
					rec.ExpiresAt = deadline.Format(time.RFC3339)
				}
				migrated = true
				s.personal[id] = rec
			}
			if rec.Revision <= 0 {
				s.personalRevision++
				rec.Revision = s.personalRevision
				s.personal[id] = rec
				migrated = true
			}
		}
	}
	if snap.RejectedHashes != nil {
		s.rejectedHashes = snap.RejectedHashes
	}
	if snap.ReferenceKeys != nil {
		s.referenceKeys = snap.ReferenceKeys
	}
	if snap.Experiences != nil {
		for id, experience := range snap.Experiences {
			if experience.Revision <= 0 {
				experience.Revision = 1
			}
			if experience.Status == store.ExperienceStatusPublished && experience.ExpiresAt == "" {
				experience.ExpiresAt = legacyDeadline
				migrated = true
			}
			snap.Experiences[id] = experience
		}
		s.experiences = snap.Experiences
	}
	// 统一切换时只落盘一次，重启不能续期或改变存量条目的修订号。
	if migrated {
		if err := s.saveStandaloneLocked(); err != nil {
			s.snapshotErr = err
			logger.Warn("保存历史记忆复核期限失败，暂停写入")
		}
	}
}

func (s *AgentMemoryV2Service) saveStandaloneLocked() error {
	if s.snapshotErr != nil {
		return s.snapshotErr
	}
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	snap := standaloneMemoryV2File{
		Journal:          s.journal,
		PersonalRevision: s.personalRevision,
		Personal:         s.personal,
		Experiences:      s.experiences,
		RejectedHashes:   s.rejectedHashes,
		ReferenceKeys:    s.referenceKeys,
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

// ===== Layer 1: Platform Policy (global CLAUDE.md) =====

// ReadPlatformPolicy 读取 Layer 1 全局平台规范（CLAUDE.md）
func (s *AgentMemoryV2Service) ReadPlatformPolicy() (string, error) {
	if s != nil && s.agent != nil {
		snap := s.agent.EffectivePlatformPolicy(context.Background())
		if snap.Degraded {
			return "", errors.New(policyUnavailable)
		}
		return snap.Content, nil
	}
	return "", nil
}

// WritePlatformPolicy 更新 Layer 1 全局平台规范（CLAUDE.md）
func (s *AgentMemoryV2Service) WritePlatformPolicy(content string) error {
	if s != nil && s.agent != nil {
		return s.agent.WriteClaudeMd(content)
	}
	return fmt.Errorf("agent service 未初始化")
}

// ===== Layer 2: Global Troubleshooting Experiences (SanitizeAuditText redacted) =====

func sanitizeExperienceRecord(in store.AgentTroubleshootingExperienceRecord) store.AgentTroubleshootingExperienceRecord {
	in.Title = strings.TrimSpace(SanitizeAuditText(in.Title))
	in.Category = strings.TrimSpace(SanitizeAuditText(in.Category))
	in.Symptoms = SanitizeAuditText(in.Symptoms)
	in.RootCause = SanitizeAuditText(in.RootCause)
	in.Resolution = SanitizeAuditText(in.Resolution)
	in.ClusterScope = strings.TrimSpace(SanitizeAuditText(in.ClusterScope))
	in.NamespaceScope = strings.TrimSpace(SanitizeAuditText(in.NamespaceScope))
	in.Applicability = strings.TrimSpace(SanitizeAuditText(in.Applicability))
	in.VerificationSteps = strings.TrimSpace(SanitizeAuditText(in.VerificationSteps))
	in.AuthorUserID = strings.TrimSpace(in.AuthorUserID)
	in.AuthorName = strings.TrimSpace(in.AuthorName)
	in.SourceSessionID = strings.TrimSpace(in.SourceSessionID)
	tags := make([]string, 0, len(in.Tags))
	seen := make(map[string]struct{}, len(in.Tags))
	for _, t := range in.Tags {
		clean := strings.TrimSpace(SanitizeAuditText(t))
		if clean == "" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		tags = append(tags, clean)
	}
	in.Tags = tags
	return in
}

// SearchExperiences 检索全局排障经验（支持按 status/category/keyword 过滤；永不返回 nil 切片）
func (s *AgentMemoryV2Service) SearchExperiences(ctx context.Context, status, category, keyword string, limit int) ([]store.AgentTroubleshootingExperienceRecord, error) {
	return s.SearchExperiencesFiltered(ctx, store.ExperienceListFilter{
		Status:   status,
		Category: category,
		Keyword:  keyword,
		Limit:    limit,
	})
}

// SearchExperiencesFiltered 按完整过滤条件检索全局排障经验（可见性与集群范围下推至 SQL LIMIT 之前）
func (s *AgentMemoryV2Service) SearchExperiencesFiltered(ctx context.Context, filter store.ExperienceListFilter) ([]store.AgentTroubleshootingExperienceRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	filter.Limit = limit
	if repo := s.activeRepo(); repo != nil {
		out, err := repo.ListExperiencesFiltered(ctx, filter)
		if out == nil {
			out = []store.AgentTroubleshootingExperienceRecord{}
		}
		return out, err
	}

	stFilter := strings.TrimSpace(filter.Status)
	catFilter := strings.TrimSpace(filter.Category)
	kwFilter := strings.ToLower(strings.TrimSpace(filter.Keyword))
	clusterFilter := strings.TrimSpace(filter.ClusterScope)
	namespaceFilter := strings.TrimSpace(filter.NamespaceScope)
	now := s.nowFn()
	viewerUID := strings.TrimSpace(filter.ViewerUserID)

	s.mu.RLock()
	out := make([]store.AgentTroubleshootingExperienceRecord, 0)
	for _, exp := range s.experiences {
		if !filter.Visibility.Allows(exp.ClusterScope, exp.NamespaceScope) {
			continue
		}
		if stFilter != "" && exp.Status != stFilter {
			continue
		}
		if catFilter != "" && exp.Category != catFilter {
			continue
		}
		if filter.Diagnostic && !experienceApplicable(exp, clusterFilter, namespaceFilter, now) {
			continue
		}
		if clusterFilter != "" && exp.ClusterScope != "" && !strings.EqualFold(exp.ClusterScope, clusterFilter) {
			continue
		}
		if namespaceFilter != "" && exp.NamespaceScope != "" && !strings.EqualFold(exp.NamespaceScope, namespaceFilter) {
			continue
		}
		if filter.EnforceVisibility {
			if exp.Status != store.ExperienceStatusPublished && (viewerUID == "" || exp.AuthorUserID != viewerUID) {
				continue
			}
		}
		if kwFilter != "" && !experienceMatchesKeyword(exp, kwFilter) {
			continue
		}
		cp := exp
		cp.Tags = append([]string{}, exp.Tags...)
		out = append(out, cp)
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].HitCount != out[j].HitCount {
			return out[i].HitCount > out[j].HitCount
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func experienceMatchesKeyword(exp store.AgentTroubleshootingExperienceRecord, kwLower string) bool {
	if strings.Contains(strings.ToLower(exp.Title), kwLower) ||
		strings.Contains(strings.ToLower(exp.Symptoms), kwLower) ||
		strings.Contains(strings.ToLower(exp.RootCause), kwLower) ||
		strings.Contains(strings.ToLower(exp.Resolution), kwLower) ||
		strings.Contains(strings.ToLower(exp.ClusterScope), kwLower) ||
		strings.Contains(strings.ToLower(exp.NamespaceScope), kwLower) ||
		strings.Contains(strings.ToLower(exp.Applicability), kwLower) ||
		strings.Contains(strings.ToLower(exp.VerificationSteps), kwLower) ||
		strings.Contains(strings.ToLower(exp.Category), kwLower) {
		return true
	}
	for _, tag := range exp.Tags {
		if strings.Contains(strings.ToLower(tag), kwLower) {
			return true
		}
	}
	return false
}

// GetExperience 获取单条排障经验详情
func (s *AgentMemoryV2Service) GetExperience(ctx context.Context, id string) (*store.AgentTroubleshootingExperienceRecord, error) {
	eid := strings.TrimSpace(id)
	if eid == "" {
		return nil, fmt.Errorf("%w: experience id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.GetExperience(ctx, eid)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.experiences[eid]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := rec
	cp.Tags = append([]string{}, rec.Tags...)
	return &cp, nil
}

// ProposeExperience 提议新的排障经验草稿（强制 status=draft，入库前自动脱敏全部敏感凭据）
func (s *AgentMemoryV2Service) ProposeExperience(ctx context.Context, in store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	rec := sanitizeExperienceRecord(in)
	if rec.Title == "" {
		return nil, fmt.Errorf("%w: experience title is required", store.ErrValidation)
	}
	rec.ID = "exp-" + uuid.NewString()[:8]
	rec.Status = store.ExperienceStatusDraft
	rec.HitCount = 0
	rec.IrrelevantCount = 0
	rec.VerifiedAt, rec.ExpiresAt, rec.LastReferencedAt = "", "", ""
	rec.QuarantinedAt, rec.QuarantineReason = "", ""
	if rec.Confidence <= 0 {
		rec.Confidence = 1.0
	}
	rec.SourceKind = strings.TrimSpace(rec.SourceKind)
	if rec.SourceKind == "" {
		rec.SourceKind = store.MemorySourceKindManual
	}
	if rec.AuthorName == "" && rec.AuthorUserID != "" {
		rec.AuthorName = ResolveOwnerDisplayName(rec.AuthorUserID)
	}

	if repo := s.activeRepo(); repo != nil {
		if err := repo.CreateExperience(ctx, &rec); err != nil {
			return nil, err
		}
		return &rec, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.experiences[rec.ID]; exists {
		return nil, store.ErrConflict
	}
	rec.CreatedAt = s.nowFn().Format(time.RFC3339)
	rec.Revision = 1
	return s.saveExperienceLocked(rec)
}

func sameExperienceContent(a, b store.AgentTroubleshootingExperienceRecord) bool {
	return a.Title == b.Title && a.Category == b.Category && a.Symptoms == b.Symptoms &&
		a.RootCause == b.RootCause && a.Resolution == b.Resolution && a.ClusterScope == b.ClusterScope &&
		a.NamespaceScope == b.NamespaceScope && a.Applicability == b.Applicability &&
		a.VerificationSteps == b.VerificationSteps && slices.Equal(a.Tags, b.Tags)
}

// UpdateExperience 实质修改已发布经验后重新进入审核，未修改的提交保留原核验和版本。
func (s *AgentMemoryV2Service) UpdateExperience(ctx context.Context, in store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	rec := sanitizeExperienceRecord(in)
	if rec.Title == "" {
		return nil, fmt.Errorf("%w: experience title is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		current, err := s.reviewedExperience(ctx, rec)
		if err != nil {
			return nil, err
		}
		if sameExperienceContent(*current, rec) {
			return current, nil
		}
		return repo.UpdateExperience(ctx, rec)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.matchExperienceVersionLocked(in)
	if err != nil {
		return nil, err
	}
	if sameExperienceContent(current, rec) {
		current.Tags = slices.Clone(current.Tags)
		return &current, nil
	}
	current.Title, current.Category = rec.Title, rec.Category
	current.Symptoms, current.RootCause, current.Resolution = rec.Symptoms, rec.RootCause, rec.Resolution
	current.ClusterScope, current.Tags = rec.ClusterScope, rec.Tags
	current.NamespaceScope, current.Applicability, current.VerificationSteps = rec.NamespaceScope, rec.Applicability, rec.VerificationSteps
	if current.Status == store.ExperienceStatusPublished {
		current.Status = store.ExperienceStatusDraft
	}
	current.VerifiedAt, current.ExpiresAt = "", ""
	current.Revision++
	return s.saveExperienceLocked(current)
}

func (s *AgentMemoryV2Service) reviewedExperience(ctx context.Context, expected store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	current, err := s.GetExperience(ctx, expected.ID)
	if err != nil {
		return nil, err
	}
	if current.Revision != expected.Revision || current.Status != expected.Status || current.AuthorUserID != expected.AuthorUserID {
		return nil, store.ErrConflict
	}
	return current, nil
}

// PublishExperience 核验实际持久化的审阅版本，不能用调用方提供的字段绕开草稿校验。
func (s *AgentMemoryV2Service) PublishExperience(ctx context.Context, expected store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	current, err := s.reviewedExperience(ctx, expected)
	if err != nil {
		return nil, err
	}
	if !sameExperienceContent(*current, sanitizeExperienceRecord(*current)) {
		return nil, fmt.Errorf("%w: 经验内容须先完成脱敏", store.ErrValidation)
	}
	for _, v := range []string{current.Title, current.Symptoms, current.Applicability, current.RootCause, current.Resolution, current.VerificationSteps} {
		field := strings.ToLower(strings.TrimSpace(v))
		switch field {
		case "", "-", "todo", "tbd", "n/a", "待补充", "待确认", "待复核", "占位", "未知", strings.ToLower(auditRedactedPlaceholder):
			return nil, fmt.Errorf("%w: 发布前请填写现象、适用条件、根因、处理方法和验证步骤", store.ErrValidation)
		}
		if strings.HasPrefix(field, "待人工复核") {
			return nil, fmt.Errorf("%w: 请复核并补全自动草稿", store.ErrValidation)
		}
	}
	if current.NamespaceScope != "" && current.ClusterScope == "" {
		return nil, fmt.Errorf("%w: 指定命名空间时请同时指定集群", store.ErrValidation)
	}
	return s.setExperienceStatus(ctx, *current, store.ExperienceStatusPublished)
}

// DeprecateExperience 废弃指定版本的排障经验
func (s *AgentMemoryV2Service) DeprecateExperience(ctx context.Context, expected store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	return s.setExperienceStatus(ctx, expected, store.ExperienceStatusDeprecated)
}

// QuarantineExperience 将排障经验置为 quarantined 隔离态并记录脱敏隔离原因（基于 expectedRevision 乐观并发校验）。
func (s *AgentMemoryV2Service) QuarantineExperience(ctx context.Context, id string, expectedRevision int64, reason string) (*store.AgentTroubleshootingExperienceRecord, error) {
	eid := strings.TrimSpace(id)
	if eid == "" {
		return nil, fmt.Errorf("%w: experience id is required", store.ErrValidation)
	}
	if expectedRevision <= 0 {
		return nil, fmt.Errorf("%w: expected_revision must be > 0", store.ErrValidation)
	}
	cleanReason := truncatePlainRunes(strings.TrimSpace(SanitizeAuditText(reason)), 500)
	if cleanReason == "" {
		return nil, fmt.Errorf("%w: 请填写隔离原因", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.QuarantineExperience(ctx, eid, expectedRevision, cleanReason)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.experiences[eid]
	if !ok {
		return nil, store.ErrNotFound
	}
	if rec.Revision != expectedRevision || rec.Status == store.ExperienceStatusQuarantined {
		return nil, store.ErrConflict
	}
	rec.Status = store.ExperienceStatusQuarantined
	rec.QuarantinedAt = s.nowFn().Format(time.RFC3339)
	rec.QuarantineReason = cleanReason
	rec.Revision++
	return s.saveExperienceLocked(rec)
}

func (s *AgentMemoryV2Service) setExperienceStatus(ctx context.Context, expected store.AgentTroubleshootingExperienceRecord, status string) (*store.AgentTroubleshootingExperienceRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		return repo.UpdateExperienceStatus(ctx, expected, status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.matchExperienceVersionLocked(expected)
	if err != nil {
		return nil, err
	}
	now := s.nowFn()
	if rec.Status == store.ExperienceStatusPublished && status == store.ExperienceStatusPublished {
		if expires := parseTimeFallback(rec.ExpiresAt, ""); expires.IsZero() || expires.After(now) {
			return nil, store.ErrConflict
		}
	} else if err := store.ValidateExperienceTransition(rec.Status, status); err != nil {
		return nil, err
	}
	nowStr := now.Format(time.RFC3339)
	switch status {
	case store.ExperienceStatusPublished:
		rec.VerifiedAt = nowStr
		rec.ExpiresAt = now.Add(90 * 24 * time.Hour).Format(time.RFC3339)
		rec.QuarantinedAt = ""
		rec.QuarantineReason = ""
	case store.ExperienceStatusQuarantined:
		rec.QuarantinedAt = nowStr
		rec.QuarantineReason = truncatePlainRunes(strings.TrimSpace(SanitizeAuditText(expected.QuarantineReason)), 500)
	}
	rec.Status = status
	rec.Revision++
	saved, err := s.saveExperienceLocked(rec)
	if err == nil && status == store.ExperienceStatusPublished && s.hybrid != nil {
		expires := parseTimeFallback(rec.ExpiresAt, "")
		s.hybrid.SetStandaloneLifecycle(rec.ID, &expires, rec.Confidence, rec.SourceKind)
	}
	return saved, err
}

func (s *AgentMemoryV2Service) matchExperienceVersionLocked(expected store.AgentTroubleshootingExperienceRecord) (store.AgentTroubleshootingExperienceRecord, error) {
	current, ok := s.experiences[expected.ID]
	if !ok || current.Revision != expected.Revision || current.Status != expected.Status || current.AuthorUserID != expected.AuthorUserID {
		return store.AgentTroubleshootingExperienceRecord{}, store.ErrConflict
	}
	return current, nil
}

func (s *AgentMemoryV2Service) saveExperienceLocked(rec store.AgentTroubleshootingExperienceRecord) (*store.AgentTroubleshootingExperienceRecord, error) {
	rec.IrrelevantCount = 0
	rec.UpdatedAt = s.nowFn().Format(time.RFC3339)
	if err := s.persistExperienceLocked(rec); err != nil {
		return nil, err
	}
	cp := rec
	cp.Tags = append([]string{}, rec.Tags...)
	return &cp, nil
}

// persistExperienceLocked 仅负责原子保存，引用计数不改变业务版本和编辑时间。
func (s *AgentMemoryV2Service) persistExperienceLocked(rec store.AgentTroubleshootingExperienceRecord) error {
	old, exists := s.experiences[rec.ID]
	s.experiences[rec.ID] = rec
	if err := s.saveStandaloneLocked(); err != nil {
		if exists {
			s.experiences[rec.ID] = old
		} else {
			delete(s.experiences, rec.ID)
		}
		return err
	}
	return nil
}

// IncrementExperienceHit 累加排障经验命中次数
func (s *AgentMemoryV2Service) IncrementExperienceHit(ctx context.Context, id string) error {
	eid := strings.TrimSpace(id)
	if eid == "" {
		return nil
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.IncrementExperienceHit(ctx, eid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.experiences[eid]
	if !ok {
		return store.ErrNotFound
	}
	rec.HitCount++
	return s.persistExperienceLocked(rec)
}

// recordExperienceReferenceLocked 将去重键和引用计数写入同一快照，重启后仍保持幂等。
func (s *AgentMemoryV2Service) recordExperienceReferenceLocked(ev store.ExperienceReferenceEvent, now time.Time, renew bool) (bool, error) {
	id := ev.ExperienceID
	rec, ok := s.experiences[id]
	if !ok {
		return false, store.ErrNotFound
	}
	keys := s.referenceKeys[id]
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(ev.UserID+"\x00"+ev.TurnID+"\x00"+ev.EventType)))
	if keys[key] {
		return false, nil
	}
	if keys == nil {
		keys = make(map[string]bool)
		s.referenceKeys[id] = keys
	}
	keys[key] = true
	matched := rec.Revision == ev.Revision && ev.Revision > 0
	if ev.EventType == store.MemoryRefEventIrrelevant && matched {
		rec.IrrelevantCount++
	}
	if renew || ((ev.EventType == store.MemoryRefEventDetailRead || ev.EventType == store.MemoryRefEventExplicit) && (matched || ev.Revision == 0) && experienceApplicable(rec, rec.ClusterScope, rec.NamespaceScope, now)) {
		rec.HitCount++
		rec.LastReferencedAt = now.Format(time.RFC3339)
		if renew {
			rec.VerifiedAt = rec.LastReferencedAt
			rec.ExpiresAt = now.Add(90 * 24 * time.Hour).Format(time.RFC3339)
		}
	}
	if err := s.persistExperienceLocked(rec); err != nil {
		delete(keys, key)
		if len(keys) == 0 {
			delete(s.referenceKeys, id)
		}
		return false, err
	}
	return true, nil
}

// DeleteExperience 删除指定版本的排障经验
func (s *AgentMemoryV2Service) DeleteExperience(ctx context.Context, expected store.AgentTroubleshootingExperienceRecord) error {
	if repo := s.activeRepo(); repo != nil {
		return repo.DeleteExperience(ctx, expected)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.matchExperienceVersionLocked(expected)
	if err != nil {
		return err
	}
	keys := s.referenceKeys[expected.ID]
	delete(s.referenceKeys, expected.ID)
	delete(s.experiences, expected.ID)
	if err := s.saveStandaloneLocked(); err != nil {
		if keys != nil {
			s.referenceKeys[expected.ID] = keys
		}
		s.experiences[expected.ID] = current
		return err
	}
	return nil
}

// ===== Layer 3: Personal Memories (strictly scoped by user_id) =====

// ListPersonalMemories 列出当前用户的个人记忆（按 user_id 严格隔离；永不返回 nil 切片）
func (s *AgentMemoryV2Service) ListPersonalMemories(ctx context.Context, userID, kind string) ([]store.AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return []store.AgentPersonalMemoryRecord{}, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		out, err := repo.ListPersonalMemories(ctx, uid, kind)
		if out == nil {
			out = []store.AgentPersonalMemoryRecord{}
		}
		for i := range out {
			out[i] = SanitizePersonalMemoryRecord(out[i])
		}
		return out, err
	}
	kFilter := strings.TrimSpace(kind)
	s.mu.RLock()
	out := make([]store.AgentPersonalMemoryRecord, 0)
	for _, rec := range s.personal {
		if rec.UserID != uid {
			continue
		}
		if kFilter != "" && rec.Kind != kFilter {
			continue
		}
		cp := SanitizePersonalMemoryRecord(rec)
		out = append(out, cp)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// GetPersonalMemory 读取当前用户的单条个人记忆（禁止跨用户读取）
func (s *AgentMemoryV2Service) GetPersonalMemory(ctx context.Context, userID, id string) (*store.AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(id)
	if uid == "" || mid == "" {
		return nil, fmt.Errorf("%w: user_id and id are required", store.ErrValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		got, err := repo.GetPersonalMemory(ctx, uid, mid)
		if err != nil || got == nil {
			return got, err
		}
		clean := SanitizePersonalMemoryRecord(*got)
		return &clean, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.personal[mid]
	if !ok || rec.UserID != uid {
		return nil, store.ErrNotFound
	}
	cp := SanitizePersonalMemoryRecord(rec)
	return &cp, nil
}

// WritePersonalMemory 创建或更新当前用户的个人记忆（禁止修改其他用户的记忆条目）
func (s *AgentMemoryV2Service) WritePersonalMemory(ctx context.Context, userID string, in store.AgentPersonalMemoryRecord) (*store.AgentPersonalMemoryRecord, error) {
	if repo := s.activeRepo(); repo != nil {
		rec, err := normalizePersonalMemory(userID, in)
		if err != nil {
			return nil, err
		}
		// 普通写入由仓储生成时间，避免 PUT 合并的旧时间戳使新内容排在注入窗口之外。
		rec.CreatedAt, rec.UpdatedAt = "", ""
		if err := repo.UpsertPersonalMemory(ctx, rec); err != nil {
			return nil, err
		}
		return rec, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writePersonalMemoryLocked(userID, in, false)
}

func normalizePersonalMemory(userID string, rec store.AgentPersonalMemoryRecord) (*store.AgentPersonalMemoryRecord, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", store.ErrValidation)
	}
	rec.UserID = uid
	rec.Operation, rec.Revision = "", 0
	rec.ID = strings.TrimSpace(rec.ID)
	if rec.ID == "" {
		rec.ID = "pm-" + uuid.NewString()[:8]
	}
	rec.Kind = strings.TrimSpace(rec.Kind)
	if rec.Kind == "" {
		rec.Kind = store.PersonalMemoryKindNote
	}
	if rec.Kind != store.PersonalMemoryKindInstruction && rec.Kind != store.PersonalMemoryKindNote {
		return nil, fmt.Errorf("%w: invalid personal memory kind %q", store.ErrValidation, rec.Kind)
	}
	rec = SanitizePersonalMemoryRecord(rec)
	if rec.Content == "" {
		return nil, fmt.Errorf("%w: content is required", store.ErrValidation)
	}
	rec.Tags = normalizeStringSlice(rec.Tags)
	if rec.Confidence <= 0 {
		rec.Confidence = 1.0
	}
	rec.SourceKind = strings.TrimSpace(rec.SourceKind)
	if rec.SourceKind == "" {
		rec.SourceKind = store.MemorySourceKindManual
	}

	return &rec, nil
}

// writePersonalMemoryLocked 调用方已持有 s.mu。自动更新目标消失时禁止将其重新创建。
func (s *AgentMemoryV2Service) writePersonalMemoryLocked(userID string, in store.AgentPersonalMemoryRecord, updateOnly bool) (*store.AgentPersonalMemoryRecord, error) {
	if updateOnly && strings.TrimSpace(in.ID) == "" {
		return nil, store.ErrNotFound
	}
	rec, err := normalizePersonalMemory(userID, in)
	if err != nil {
		return nil, err
	}
	now := s.nowFn().Format(time.RFC3339)
	old, exists := s.personal[rec.ID]
	if exists {
		if old.UserID != rec.UserID {
			return nil, store.ErrNotFound
		}
		rec.CreatedAt = old.CreatedAt
	} else {
		if updateOnly {
			return nil, store.ErrNotFound
		}
		rec.CreatedAt = now
	}
	s.personalRevision++
	rec.Revision = s.personalRevision
	rec.UpdatedAt = now
	s.personal[rec.ID] = *rec
	if err := s.saveStandaloneLocked(); err != nil {
		if exists {
			s.personal[rec.ID] = old
		} else {
			delete(s.personal, rec.ID)
		}
		return nil, err
	}
	rec.Operation = store.MemoryOperationCreate
	if exists {
		rec.Operation = store.MemoryOperationUpdate
	}
	rec.Tags = append([]string{}, rec.Tags...)
	return rec, nil
}

// DeletePersonalMemory 删除当前用户的个人记忆（禁止跨用户删除），并写入防重提墓碑阻止梦境整理重新提议。
func (s *AgentMemoryV2Service) DeletePersonalMemory(ctx context.Context, userID, id string) error {
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(id)
	if uid == "" || mid == "" {
		return fmt.Errorf("%w: user_id and id are required", store.ErrValidation)
	}
	// 兼容内部调用方时也按最新版本校验，避免删除正式行后仍能读取其修订和事件。
	if _, ok := s.activeRepo().(store.PersonalMemoryV4Repository); ok || s.hasPersonalJournal(mid) {
		current, err := s.GetPersonalMemoryV4(ctx, uid, mid)
		if err != nil {
			return err
		}
		_, err = s.MutatePersonalMemory(ctx, uid, store.PersonalMemoryMutation{Action: "delete", ActorKind: "user", ExpectedRevision: current.Revision, Record: store.AgentPersonalMemoryRecord{ID: mid}})
		return err
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.DeletePersonalMemory(ctx, uid, mid)
	}
	return s.deleteStandalonePersonalMemory(uid, mid, 0)
}

func (s *AgentMemoryV2Service) deleteStandalonePersonalMemory(uid, mid string, expectedRevision int64) error {
	// 与采纳和自动写入统一锁序，删除与墓碑之间不允许同内容重新入箱。
	if s.inbox != nil {
		s.inbox.mu.Lock()
		defer s.inbox.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.personal[mid]
	if !ok || rec.UserID != uid {
		return store.ErrNotFound
	}
	if expectedRevision > 0 && rec.Revision != expectedRevision {
		return store.ErrConflict
	}
	delete(s.personal, mid)
	hash := store.ComputeMemoryContentHash(rec.Title, rec.Content)
	if err := s.saveWithRejectedHashLocked(uid, hash); err != nil {
		s.personal[mid] = rec
		return err
	}
	if s.inbox != nil {
		s.inbox.suppressDeletedMemoryHashLocked(uid, hash, rec.Title)
	}
	return nil
}

// BuildThreeLayerContextForUser 组装指定用户的三层记忆注入上下文（Layer 1 规范 + Layer 2 已发布经验 + Layer 3 个人指令/笔记）
func (s *AgentMemoryV2Service) BuildThreeLayerContextForUser(ctx context.Context, userID, cluster, query string) (*ThreeLayerMemoryContext, error) {
	policy, err := s.ReadPlatformPolicy()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Warn("读取平台硬规则 CLAUDE.md 失败: " + err.Error())
	}
	out := &ThreeLayerMemoryContext{
		PlatformPolicy:       policy,
		PersonalInstructions: []store.AgentPersonalMemoryRecord{},
		PersonalNotes:        []store.AgentPersonalMemoryRecord{},
		Experiences:          []store.AgentTroubleshootingExperienceRecord{},
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		allPersonal, lerr := s.ListPersonalMemoriesV4(ctx, uid, "", "active")
		if lerr != nil {
			return nil, lerr
		}
		selectPersonal(personalForScope(allPersonal, strings.TrimSpace(cluster), "", s.nowFn()), strings.TrimSpace(query), out)
	}
	if strings.TrimSpace(query) != "" {
		out.Experiences = SearchExperiencesByMessage(ctx, s, strings.TrimSpace(cluster), query, Layer2ExperiencesMaxItems)
	}
	return out, nil
}
