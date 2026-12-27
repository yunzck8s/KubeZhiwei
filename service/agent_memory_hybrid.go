package service

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	// DefaultMemoryMinRelevanceScore 混合检索最小相关性阈值（低于阈值的条目绝不返回，避免噪音倾倒）。
	DefaultMemoryMinRelevanceScore = 0.30
	defaultMemoryRecencyHalfLife   = 30 * 24 * time.Hour
	defaultRRFK                    = 60
)

var (
	hybridErrorTokenRe = regexp.MustCompile(`(?i)\b(?:OOMKilled|CrashLoopBackOff|ImagePullBackOff|ErrImagePull|CreateContainerConfigError|NodeNotReady|Evicted|Pending|Terminating|Deadlock|Timeout|Refused|x509|TLS|SSL|DNS|OOM|GC|500|502|503|504|499|429|404|403|401)\b`)
	hybridK8sNameRe    = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:-[a-z0-9]+)+\b`)
	hybridNSNameRe     = regexp.MustCompile(`\b([a-z][a-z0-9-]{1,40})/([a-z][a-z0-9._-]{1,62})\b`)
	hybridTechWordRe   = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9_]{3,31}\b`)
	hybridShortASCIIRe = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9_]{1,2}\b`)
	hybridCJKPhraseRe  = regexp.MustCompile(`[\p{Han}]{2,24}`)
)

// Fixed Chinese ops lexicon + common middleware terms shared by query & index normalization.
var hybridChineseOpsLexicon = []string{
	"连接泄露", "连接池", "数据库连接", "内存溢出", "慢查询", "响应慢", "高延迟", "超时",
	"证书过期", "证书", "重启", "告警", "网关", "磁盘", "句柄", "扩容", "回滚",
	"死锁", "限流", "熔断", "丢包", "负载均衡", "线程池", "队列堆积", "积压",
	"调度失败", "探针", "拉取镜像", "权限不足", "崩溃", "网络", "异常", "泄露",
	"kafka", "redis", "mysql", "postgres", "nginx", "nacos", "rabbitmq", "clickhouse",
	"elasticsearch", "milvus", "velero", "coredns", "ingress", "harbor", "grafana",
}

var hybridStopWords = map[string]struct{}{
	"help": {}, "please": {}, "check": {}, "what": {}, "when": {}, "where": {}, "which": {},
	"with": {}, "from": {}, "this": {}, "that": {}, "have": {}, "does": {}, "will": {},
	"would": {}, "could": {}, "should": {}, "about": {}, "into": {}, "show": {}, "list": {},
	"tell": {}, "look": {}, "find": {}, "give": {}, "make": {}, "some": {}, "many": {},
	"more": {}, "very": {}, "just": {}, "like": {}, "then": {}, "than": {}, "also": {},
	"been": {}, "were": {}, "they": {}, "them": {}, "their": {}, "there": {}, "here": {},
	"hello": {}, "thanks": {}, "thank": {}, "good": {}, "morning": {}, "afternoon": {},
	"default": {}, "cluster": {}, "status": {}, "info": {}, "test": {}, "ping": {},
}

// MemoryQueryPlan 保存统一规范化后的检索词、TSQuery 文本与标签候选。
type MemoryQueryPlan struct {
	Raw        string
	SearchText string
	Terms      []string
	Tags       []string
}

// MemoryEmbeddingProvider 可选本地向量嵌入扩展接口（离线默认禁用，不引入 PG vector 列）。
type MemoryEmbeddingProvider interface {
	Name() string
	Embed(ctx context.Context, text string) ([]float32, error)
}

// ScoredExperience 携带混合检索各项信号分与生命周期元数据的排障经验结果。
type ScoredExperience struct {
	Record           store.AgentTroubleshootingExperienceRecord
	Score            float64
	FTSRank          float64
	TrgmSim          float64
	TagOverlap       int
	TermHits         int
	ClusterMatch     bool
	LastReferencedAt string
	ExpiresAt        string
	Confidence       float64
	SourceKind       string
}

// NormalizeMemoryQuery 对用户输入执行统一的实体/错误码/连字符 K8s 名称/中文运维词表规范化。
func NormalizeMemoryQuery(message string) MemoryQueryPlan {
	return normalizeMemoryQuery(message, false)
}

// NormalizeExplicitMemoryQuery 面向显式检索工具（如 search_troubleshooting_experience）的规范化器：
// 在严格实体/错误码/词表基础上保留 2-3 字符英文技术词（如 PVC/CPU/HPA/JVM）与显式中文短语（如 镜像仓库/节点污点），
// 仍过滤停用词并由相关性阈值拦截无关查询。
func NormalizeExplicitMemoryQuery(keyword string) MemoryQueryPlan {
	return normalizeMemoryQuery(keyword, true)
}

func normalizeMemoryQuery(message string, explicit bool) MemoryQueryPlan {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return MemoryQueryPlan{}
	}
	const maxTerms = 10
	seen := make(map[string]struct{}, maxTerms)
	terms := make([]string, 0, maxTerms)
	tags := make([]string, 0, maxTerms)
	add := func(raw string, asTag bool) {
		if len(terms) >= maxTerms {
			return
		}
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return
		}
		key := strings.ToLower(tok)
		if _, isStop := hybridStopWords[key]; isStop {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		terms = append(terms, tok)
		if asTag {
			tags = append(tags, key)
		}
	}

	// 1. 错误码与异常状态词（保留 OOMKilled / CrashLoopBackOff / 502 / 499 等）
	for _, m := range hybridErrorTokenRe.FindAllString(msg, -1) {
		add(m, true)
	}
	// 2. namespace/resource 组合
	for _, sm := range hybridNSNameRe.FindAllStringSubmatch(msg, -1) {
		if len(sm) == 3 {
			add(sm[1], true)
			add(sm[2], true)
		}
	}
	// 3. 连字符形态的 K8s 资源名（kube-system / order-api 等）
	for _, m := range hybridK8sNameRe.FindAllString(msg, -1) {
		add(m, true)
	}
	// 4. 固定中文运维词表与常见中间件名称
	lowerMsg := strings.ToLower(msg)
	for _, kw := range hybridChineseOpsLexicon {
		if strings.Contains(lowerMsg, kw) {
			add(kw, true)
		}
	}
	// 5. 其他英文技术词（长度 >= 4，过滤停用词）
	for _, m := range hybridTechWordRe.FindAllString(msg, -1) {
		if len(terms) >= maxTerms {
			break
		}
		add(m, false)
	}
	// 6. 显式查询补充：2-3 字符英文缩略词与词表外中文短语
	if explicit {
		for _, m := range hybridCJKPhraseRe.FindAllString(msg, -1) {
			if len(terms) >= maxTerms {
				break
			}
			add(m, true)
		}
		for _, m := range hybridShortASCIIRe.FindAllString(msg, -1) {
			if len(terms) >= maxTerms {
				break
			}
			add(m, true)
		}
	}

	quoted := make([]string, 0, len(terms))
	for _, t := range terms {
		safe := strings.ReplaceAll(t, `"`, "")
		if safe != "" {
			quoted = append(quoted, `"`+safe+`"`)
		}
	}
	return MemoryQueryPlan{
		Raw:        msg,
		SearchText: strings.Join(quoted, " OR "),
		Terms:      terms,
		Tags:       tags,
	}
}

// FuseReciprocalRank 实现可选的 RRF 倒排融合（k 默认 60），仅在启用本地 Embedding Hook 时调用。
func FuseReciprocalRank(lexicalIDs, vectorIDs []string, k int) map[string]float64 {
	if k <= 0 {
		k = defaultRRFK
	}
	scores := make(map[string]float64, len(lexicalIDs)+len(vectorIDs))
	for rank, id := range lexicalIDs {
		if id != "" {
			scores[id] += 1.0 / float64(k+rank+1)
		}
	}
	for rank, id := range vectorIDs {
		if id != "" {
			scores[id] += 1.0 / float64(k+rank+1)
		}
	}
	return scores
}

// AgentMemoryHybridService 提供 PG 18 混合检索（含单机 JSON 等价回退）、生命周期元数据与幂等引用计数。
type AgentMemoryHybridService struct {
	memV2    *AgentMemoryV2Service
	repo     store.AgentMemoryHybridRepository
	embedder MemoryEmbeddingProvider // 默认 nil（离线禁用）
	minScore float64
	nowFn    func() time.Time

	mu        sync.Mutex
	lifecycle map[string]standaloneExperienceLifecycle
}

type standaloneExperienceLifecycle struct {
	ExpiresAt  string
	Confidence float64
	SourceKind string
}

// NewAgentMemoryHybridService 创建混合记忆检索服务（repo 为 nil 时若全局 HA 启用 PG 则自动挂载）。
func NewAgentMemoryHybridService(memV2 *AgentMemoryV2Service, repo store.AgentMemoryHybridRepository) *AgentMemoryHybridService {
	return &AgentMemoryHybridService{
		memV2:     memV2,
		repo:      repo,
		minScore:  DefaultMemoryMinRelevanceScore,
		nowFn:     func() time.Time { return time.Now().UTC() },
		lifecycle: make(map[string]standaloneExperienceLifecycle),
	}
}

// SetEmbeddingProvider 挂载可选本地 Embedding Provider（传入 nil 保持纯词法/PG 混合检索）。
func (s *AgentMemoryHybridService) SetEmbeddingProvider(p MemoryEmbeddingProvider) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.embedder = p
	s.mu.Unlock()
}

func (s *AgentMemoryHybridService) activeRepo() store.AgentMemoryHybridRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentMemoryHybridRepo(rt.Postgres)
	}
	return nil
}

// SearchExperiencesHybrid 执行过滤前置、最小相关性阈值保护的混合检索（绝不盲目回退静态热门条目）。
func (s *AgentMemoryHybridService) SearchExperiencesHybrid(ctx context.Context, filter store.ExperienceListFilter) ([]store.AgentTroubleshootingExperienceRecord, error) {
	return s.searchExperiencesHybridWithMode(ctx, filter, false)
}

// SearchExperiencesHybridExplicit 面向显式检索工具（如 MCP search_troubleshooting_experience）执行混合检索，
// 保留 2-3 字符英文技术词与词表外中文短语，同时继续执行过滤前置与最小相关性阈值保护。
func (s *AgentMemoryHybridService) SearchExperiencesHybridExplicit(ctx context.Context, filter store.ExperienceListFilter) ([]store.AgentTroubleshootingExperienceRecord, error) {
	return s.searchExperiencesHybridWithMode(ctx, filter, true)
}

func (s *AgentMemoryHybridService) searchExperiencesHybridWithMode(ctx context.Context, filter store.ExperienceListFilter, explicit bool) ([]store.AgentTroubleshootingExperienceRecord, error) {
	scored, err := s.searchExperiencesHybridScored(ctx, filter, explicit)
	if err != nil {
		return []store.AgentTroubleshootingExperienceRecord{}, err
	}
	out := make([]store.AgentTroubleshootingExperienceRecord, len(scored))
	for i, item := range scored {
		out[i] = item.Record
	}
	return out, nil
}

// SearchExperiencesHybridScored 返回带相关性评分的混合检索结果；无关查询严格返回空切片。
func (s *AgentMemoryHybridService) SearchExperiencesHybridScored(ctx context.Context, filter store.ExperienceListFilter) ([]ScoredExperience, error) {
	return s.searchExperiencesHybridScored(ctx, filter, false)
}

func (s *AgentMemoryHybridService) searchExperiencesHybridScored(ctx context.Context, filter store.ExperienceListFilter, explicit bool) ([]ScoredExperience, error) {
	if s == nil {
		return []ScoredExperience{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = Layer2ExperiencesMaxItems
	} else if limit > 50 {
		limit = 50
	}
	var plan MemoryQueryPlan
	if explicit {
		plan = NormalizeExplicitMemoryQuery(filter.Keyword)
	} else {
		plan = NormalizeMemoryQuery(filter.Keyword)
	}
	if len(plan.Terms) == 0 {
		return []ScoredExperience{}, nil
	}
	now := s.nowFn()
	minScore := s.minScore
	if minScore <= 0 {
		minScore = DefaultMemoryMinRelevanceScore
	}

	var candidates []store.ExperienceHybridCandidate
	if repo := s.activeRepo(); repo != nil {
		var err error
		candidates, err = repo.SearchExperienceCandidates(ctx, store.ExperienceHybridQuery{
			Diagnostic: filter.Diagnostic, NamespaceScope: filter.NamespaceScope,
			Status:            strings.TrimSpace(filter.Status),
			Category:          strings.TrimSpace(filter.Category),
			ClusterScope:      strings.TrimSpace(filter.ClusterScope),
			EnforceVisibility: filter.EnforceVisibility,
			ViewerUserID:      strings.TrimSpace(filter.ViewerUserID),
			SearchText:        plan.SearchText,
			RawTerms:          plan.Terms,
			Tags:              plan.Tags,
			Limit:             limit,
		})
		if err != nil {
			return []ScoredExperience{}, err
		}
	} else {
		candidates = s.searchStandaloneCandidates(ctx, filter, plan, now)
	}

	ranked := make([]ScoredExperience, 0, len(candidates))
	for _, c := range candidates {
		score := computeHybridScore(c, now)
		if score < minScore {
			continue
		}
		ranked = append(ranked, ScoredExperience{
			Record:           c.Record,
			Score:            score,
			FTSRank:          c.FTSRank,
			TrgmSim:          c.TrgmSim,
			TagOverlap:       c.TagOverlap,
			TermHits:         c.TermHits,
			ClusterMatch:     c.ClusterMatch,
			LastReferencedAt: c.LastReferencedAt,
			ExpiresAt:        c.ExpiresAt,
			Confidence:       c.Confidence,
			SourceKind:       c.SourceKind,
		})
	}

	sort.Slice(ranked, func(i, j int) bool {
		if math.Abs(ranked[i].Score-ranked[j].Score) > 1e-6 {
			return ranked[i].Score > ranked[j].Score
		}
		if ranked[i].Record.HitCount != ranked[j].Record.HitCount {
			return ranked[i].Record.HitCount > ranked[j].Record.HitCount
		}
		if ranked[i].Record.UpdatedAt != ranked[j].Record.UpdatedAt {
			return ranked[i].Record.UpdatedAt > ranked[j].Record.UpdatedAt
		}
		return ranked[i].Record.ID < ranked[j].Record.ID
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked, nil
}

func computeHybridScore(c store.ExperienceHybridCandidate, now time.Time) float64 {
	// Irrelevant entries (no lexical/trigram/tag/term match) NEVER pass the threshold.
	relevance := c.FTSRank*2.5 + c.TrgmSim*1.6 + float64(c.TagOverlap)*0.9 + float64(c.TermHits)*0.7
	if relevance <= 0 {
		return 0
	}
	bonus := 0.0
	if c.ClusterMatch {
		bonus += 0.35
	}
	refTime := parseTimeFallback(c.LastReferencedAt, c.Record.UpdatedAt)
	if !refTime.IsZero() {
		age := now.Sub(refTime)
		if age < 0 {
			age = 0
		}
		decay := math.Exp(-float64(age) * math.Ln2 / float64(defaultMemoryRecencyHalfLife))
		bonus += 0.30 * decay
	}
	// Very small tiebreaker from explicit reference hits so relevant low-hit records outrank irrelevant popular ones.
	if c.Record.HitCount > 0 {
		bonus += math.Min(math.Log1p(float64(c.Record.HitCount))*0.05, 0.15)
	}
	conf := c.Confidence
	if conf <= 0 {
		conf = 1.0
	} else if conf < 0.5 {
		conf = 0.5
	} else if conf > 1.2 {
		conf = 1.2
	}
	return (relevance + bonus) * conf
}

func (s *AgentMemoryHybridService) searchStandaloneCandidates(ctx context.Context, filter store.ExperienceListFilter, plan MemoryQueryPlan, now time.Time) []store.ExperienceHybridCandidate {
	if s.memV2 == nil {
		return []store.ExperienceHybridCandidate{}
	}
	// Apply lexical relevance before any popularity or result limit.
	s.memV2.mu.RLock()
	all := make([]store.AgentTroubleshootingExperienceRecord, 0, len(s.memV2.experiences))
	for _, e := range s.memV2.experiences {
		if filter.Status != "" && filter.Status != e.Status || filter.Category != "" && filter.Category != e.Category {
			continue
		}
		if filter.EnforceVisibility && e.Status != store.ExperienceStatusPublished && (filter.ViewerUserID == "" || filter.ViewerUserID != e.AuthorUserID) {
			continue
		}
		if filter.ClusterScope != "" && e.ClusterScope != "" && !strings.EqualFold(filter.ClusterScope, e.ClusterScope) {
			continue
		}
		if filter.Diagnostic && !experienceApplicable(e, filter.ClusterScope, filter.NamespaceScope, now) {
			continue
		}
		all = append(all, e)
	}
	s.memV2.mu.RUnlock()
	if ctx.Err() != nil || len(all) == 0 {
		return []store.ExperienceHybridCandidate{}
	}
	wantCluster := strings.ToLower(strings.TrimSpace(filter.ClusterScope))
	tagSet := make(map[string]struct{}, len(plan.Tags))
	for _, t := range plan.Tags {
		tagSet[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}

	s.mu.Lock()
	lcCopy := make(map[string]standaloneExperienceLifecycle, len(s.lifecycle))
	for k, v := range s.lifecycle {
		lcCopy[k] = v
	}
	s.mu.Unlock()

	out := make([]store.ExperienceHybridCandidate, 0)
	for _, exp := range all {
		lc := lcCopy[exp.ID]
		effExpiresAt := exp.ExpiresAt
		if lc.ExpiresAt != "" {
			effExpiresAt = lc.ExpiresAt
		}
		if effExpiresAt != "" {
			if expTime := parseTimeFallback(effExpiresAt, ""); !expTime.IsZero() && !expTime.After(now) {
				continue
			}
		}
		hayTitle := strings.ToLower(exp.Title)
		hayMeta := strings.ToLower(exp.ClusterScope + " " + exp.Category + " " + strings.Join(exp.Tags, " "))
		hayBody := strings.ToLower(exp.Symptoms + " " + exp.RootCause + " " + exp.Resolution)

		termHits := 0
		weightedFTS := 0.0
		for _, term := range plan.Terms {
			lt := strings.ToLower(term)
			matched := false
			if strings.Contains(hayTitle, lt) {
				weightedFTS += 0.35
				matched = true
			}
			if strings.Contains(hayMeta, lt) {
				weightedFTS += 0.20
				matched = true
			}
			if strings.Contains(hayBody, lt) {
				weightedFTS += 0.12
				matched = true
			}
			if matched {
				termHits++
			}
		}
		tagOverlap := 0
		for _, t := range exp.Tags {
			if _, ok := tagSet[strings.ToLower(strings.TrimSpace(t))]; ok {
				tagOverlap++
			}
		}
		if termHits == 0 && tagOverlap == 0 {
			continue
		}
		conf := exp.Confidence
		if lc.Confidence > 0 {
			conf = lc.Confidence
		}
		if conf <= 0 {
			conf = 1.0
		}
		sk := exp.SourceKind
		if lc.SourceKind != "" {
			sk = lc.SourceKind
		}
		if sk == "" {
			sk = store.MemorySourceKindManual
		}
		out = append(out, store.ExperienceHybridCandidate{
			Record:           exp,
			ContentHash:      store.ComputeMemoryContentHash(exp.Title, exp.Symptoms, exp.RootCause, exp.Resolution),
			VerifiedAt:       exp.VerifiedAt,
			LastReferencedAt: exp.LastReferencedAt,
			ExpiresAt:        effExpiresAt,
			Confidence:       conf,
			SourceKind:       sk,
			FTSRank:          weightedFTS,
			TagOverlap:       tagOverlap,
			TermHits:         termHits,
			ClusterMatch:     wantCluster != "" && strings.EqualFold(exp.ClusterScope, wantCluster),
		})
	}
	return out
}

// RecordReference 幂等记录显式引用或详情读取事件，仅首次记录时累加 hit_count 并刷新 last_referenced_at。
func (s *AgentMemoryHybridService) RecordReference(ctx context.Context, ev store.ExperienceReferenceEvent) (ok bool, result error) {
	var renewed bool
	if ev.Renewed == nil {
		ev.Renewed = &renewed
	}
	*ev.Renewed = false
	defer func() {
		if result == nil && ok {
			if *ev.Renewed {
				memoryStats.renewals.Add(1)
			}
			if ev.EventType == store.MemoryRefEventIrrelevant {
				memoryStats.irrelevant.Add(1)
			}
		}
	}()
	if s == nil {
		return false, nil
	}
	expID := strings.TrimSpace(ev.ExperienceID)
	uid := strings.TrimSpace(ev.UserID)
	evType := strings.TrimSpace(ev.EventType)
	if expID == "" || uid == "" {
		return false, fmt.Errorf("%w: experience_id and user_id are required", store.ErrValidation)
	}
	if evType == "" {
		evType = store.MemoryRefEventExplicit
	}
	switch evType {
	case store.MemoryRefEventDetailRead, store.MemoryRefEventExplicit, store.MemoryRefEventCite, store.MemoryRefEventAdopt, store.MemoryRefEventIrrelevant:
	default:
		return false, fmt.Errorf("%w: invalid experience reference event_type %q", store.ErrValidation, evType)
	}
	ev.ExperienceID = expID
	ev.UserID = uid
	ev.EventType = evType
	ev.SessionID = strings.TrimSpace(ev.SessionID)
	ev.TurnID = strings.TrimSpace(ev.TurnID)

	if repo := s.activeRepo(); repo != nil {
		return repo.RecordExperienceReferenceEvent(ctx, ev)
	}
	if s.memV2 == nil {
		return false, store.ErrNotFound
	}
	// 先持有记忆库锁，保存成功后再更新检索元数据，锁序与发布流程一致。
	s.memV2.mu.Lock()
	defer s.memV2.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now := s.nowFn().UTC()
	if ev.Renewed != nil {
		*ev.Renewed = false
	}
	current := s.memV2.experiences[expID]
	renew := (evType == store.MemoryRefEventCite || evType == store.MemoryRefEventAdopt) && ev.TurnID != "" && ev.Revision > 0 && ev.Revision == current.Revision && experienceApplicable(current, current.ClusterScope, current.NamespaceScope, now)
	recorded, err := s.memV2.recordExperienceReferenceLocked(ev, now, renew)
	if err == nil && recorded && renew {
		if ev.Renewed != nil {
			*ev.Renewed = true
		}
		expires := now.Add(90 * 24 * time.Hour)
		s.SetStandaloneLifecycle(expID, &expires, 0, "")
	}
	return recorded, err
}

// SetStandaloneLifecycle 供单测/单机模式设置过期时间、置信度或来源标识。
func (s *AgentMemoryHybridService) SetStandaloneLifecycle(expID string, expiresAt *time.Time, confidence float64, sourceKind string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	lc := s.lifecycle[expID]
	if expiresAt != nil {
		lc.ExpiresAt = expiresAt.UTC().Format(time.RFC3339)
	}
	if confidence > 0 {
		lc.Confidence = confidence
	}
	if sourceKind != "" {
		lc.SourceKind = sourceKind
	}
	s.lifecycle[expID] = lc
	s.mu.Unlock()
}

func parseTimeFallback(primary, fallback string) time.Time {
	for _, raw := range []string{primary, fallback} {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
