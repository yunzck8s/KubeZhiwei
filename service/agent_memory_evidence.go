package service

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yunzck8s/KubeZhiwei/store"
)

var (
	memoryIntent             = regexp.MustCompile(`(?i)(以后|今后|一直|默认|长期|习惯|约定|别名|别称|简称|简写|代号|称呼|指代|指的是|称作|称为|偏好|喜欢|记住|请记|更正|纠正|改为|改成|变更为|调整为|更正为|改名为|换成|不再|叫做|叫作|prefer|remember|always|from now on|in the future|\balias\b|\bnickname\b)`)
	memoryExplicit           = regexp.MustCompile(`(?i)^(请|帮我|请帮我|麻烦|务必|please )?(记住|记下|记一下|保存为记忆|保存记忆|更正记忆|修改记忆|更新记忆|remember\b|save to memory\b)`)
	memoryQuery              = regexp.MustCompile(`(?i)^(请|帮我|请帮我|麻烦)?(查询|查一下|查下|查看|列出|显示|检查|介绍|解释|告诉我|为什么|什么|如何|怎么|哪个|show\b|list\b|what\b|how\b)|[吗么呢][。！! ]*$`)
	memoryForget             = regexp.MustCompile(`(?i)^(请|请帮我|帮我|please )?(忘记|删除记忆|忘掉|不用再记|forget\b)`)
	memoryReject             = regexp.MustCompile(`(?i)(密码|密钥|口令|凭据|令牌|验证码|apikey|api[_ -]?key|token[ =:]|authorization|bearer |password|secret[ =:]|sk-[a-z0-9]{6,}|-----BEGIN|日志[:：]|stacktrace|error[:：]|panic:|[a-z0-9]+-[a-f0-9]{8,10}-[a-z0-9]{5}\b|不要记|不要保存|不用记|别记住|do not remember|今天|明天|昨天|本周|上周|下周|下个月|后天|暂时|这一次|本次|这次|临时|刚才|助手说|模型说|当前版本|版本查询|告警触发|可能是|猜测|[?？])`)
	factKeyPattern           = regexp.MustCompile(`^[\p{L}\p{N}_.-]+(/[\p{L}\p{N}_.-]+){1,5}$`)
	k8sResourceKeyPattern    = regexp.MustCompile(`^[a-z0-9_.-]+(/[a-z0-9_.-]+){1,5}$`)
	evidenceAtoms            = regexp.MustCompile(`(?i)(不要|禁止|不能|不再|不|别|勿|莫|否|从未|无|未|仅|只|除非|如果|必须|避免|严禁|不得|\bnever\b|\bnot\b|\bno\b|v?[0-9]+(?:\.[0-9]+)*(?:[a-z]+|%|分钟|秒|天|小时|个|次)?)`)
	evidenceCompoundReplacer = strings.NewReplacer(
		"别名", "alias",
		"别称", "alias",
		"特别", "special",
		"分别", "each",
		"区别", "diff",
		"级别", "level",
		"类别", "category",
		"识别", "identify",
		"告别", "bye",
		"个别", "some",
	)
)

const evidenceWrapperPunctuation = "，。；,;：:！!、\"'“”‘’【】《》（）()"

func normalizedEvidence(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune(evidenceWrapperPunctuation, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

func normalizedEvidenceSpaced(s string) string {
	mapped := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune(evidenceWrapperPunctuation, r) {
			return ' '
		}
		return unicode.ToLower(r)
	}, s)
	return strings.Join(strings.Fields(mapped), " ")
}

func evidenceAtomsKey(s string) string {
	return strings.Join(evidenceAtoms.FindAllString(evidenceCompoundReplacer.Replace(strings.ToLower(s)), -1), "|")
}

func normalizeExtractedEntityKey(raw string) string {
	cleaned := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), "/")
	if cleaned == "" {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		fields := strings.Fields(p)
		if len(fields) == 0 {
			continue
		}
		out = append(out, strings.Join(fields, "-"))
	}
	return strings.Join(out, "/")
}

func safeMemoryMessage(msg string) bool {
	return utf8.RuneCountInString(msg) >= 4 && len(msg) <= 4096 && !memoryReject.MatchString(msg) && !memoryQuery.MatchString(msg) && !strings.Contains(msg, "\n") && SanitizeAuditText(msg) == msg
}

// User quotations must carry the same numbers, units and negation as the asserted text.
// Require a literal fact span to avoid admitting a paraphrase that changes its object.
func supportedFact(msg, quote, body string) bool {
	m, q, b := normalizedEvidence(msg), normalizedEvidence(quote), normalizedEvidence(body)
	if !safeMemoryMessage(msg) || utf8.RuneCountInString(b) < 3 || !strings.Contains(m, q) || !strings.Contains(q, b) || SanitizeAuditText(body) != body {
		return false
	}
	if evidenceAtomsKey(quote) != evidenceAtomsKey(body) {
		return false
	}
	// Do not drop a non-adjacent prohibition or condition from the same clause.
	matched := false
	for _, part := range strings.FieldsFunc(msg, func(r rune) bool { return strings.ContainsRune("。；;！!", r) }) {
		if strings.Contains(normalizedEvidence(part), q) {
			if matched || evidenceAtomsKey(part) != evidenceAtomsKey(quote) {
				return false
			}
			matched = true
		}
	}
	if !matched {
		return false
	}
	// Check atom boundaries and negation on word-separated text so spaces like "c1 api"
	// do not fuse into "6api" and words like "nano" do not false-match "no".
	ms, qs := normalizedEvidenceSpaced(msg), normalizedEvidenceSpaced(quote)
	if startS := strings.Index(ms, qs); startS >= 0 {
		endS := startS + len(qs)
		for _, span := range evidenceAtoms.FindAllStringIndex(ms, -1) {
			if span[0] < startS && span[1] > startS || span[0] < endS && span[1] > endS {
				return false
			}
		}
		prefixS := strings.TrimSpace(ms[:startS])
		for _, neg := range []string{"不要", "不再", "不能", "禁止", "从未", "不", "未", "无"} {
			if strings.HasSuffix(prefixS, neg) {
				return false
			}
		}
		for _, neg := range []string{"never", "not", "no"} {
			if prefixS == neg || strings.HasSuffix(prefixS, " "+neg) {
				return false
			}
		}
		return true
	}
	start := strings.Index(m, q)
	end := start + len(q)
	for _, span := range evidenceAtoms.FindAllStringIndex(m, -1) {
		if span[0] < start && span[1] > start || span[0] < end && span[1] > end {
			return false
		}
	}
	// Unspaced fallback: English word-boundary negations are already enforced by evidenceAtomsKey(part) == evidenceAtomsKey(quote).
	prefix := m[:start]
	for _, neg := range []string{"不要", "不再", "不能", "禁止", "从未", "不", "未", "无"} {
		if strings.HasSuffix(prefix, neg) {
			return false
		}
	}
	return true
}

type turnEvidence struct {
	userID, message string
	observations    sync.Map // positive observations only, keyed by trusted tool_use_id
}

type memoryObservation struct{ Cluster, Namespace, Key, Value string }

func (s *AgentService) localEvidence(sc *AgentExecutionScope) *turnEvidence {
	if sc == nil {
		return nil
	}
	raw, ok := s.memoryEvidence.Load(extractionKey{sc.SessionID, sc.TurnID})
	if !ok {
		return nil
	}
	t := raw.(*turnEvidence)
	if t.userID != sc.UserID {
		return nil
	}
	return t
}

// A Service UID is part of the selector fact key. A name reused after deletion cannot correct its predecessor.
func (s *AgentService) captureMemoryObservation(ctx context.Context, dec *mcpAuthzDecision, kind, ns, name string, d map[string]any) {
	tid := MCPToolUseIDFromContext(ctx)
	if kind != "service" || tid == "" || dec == nil || dec.Scope == nil || !dec.Scope.AutoMemoryEnabled {
		return
	}
	t := s.evidenceFor(ctx, dec.Scope, "")
	if t == nil {
		return
	}
	uid, _ := d["uid"].(string)
	selector, _ := d["selector"].(map[string]string)
	cluster, currentNS := memoryScope(dec.Scope, dec.Principal, dec.EffCluster)
	if cluster == "" || cluster != dec.EffCluster || ns != currentNS || ns == "" || uid == "" || len(selector) == 0 {
		return
	}
	value, _ := json.Marshal(selector)
	if len(value) > 1024 || SanitizeAuditText(string(value)) != string(value) {
		return
	}
	t.saveObservation(ctx, dec.Scope, tid, memoryObservation{cluster, ns, "service/" + name + "/" + uid + "/selector", string(value)})
}

func (s *AgentService) applyToolMemory(ctx context.Context, dec *mcpAuthzDecision, in agentPersonalMemoryWriteInput) (*mcp.CallToolResult, any, error) {
	sc := dec.Scope
	t := s.evidenceFor(ctx, sc, in.EvidenceToolUseID)
	if t == nil || !s.memoryPolicyCurrent(ctx, sc) {
		return agentToolError("当前回合无法核实记忆来源，请本人在记忆页操作")
	}
	msg := strings.TrimSpace(t.message)
	action := strings.TrimSpace(in.Action)
	if action == "" && in.ID == "" {
		action = "create"
	}
	if action != "create" && action != "correct" && action != "extend" && action != "invalidate" {
		return agentToolError("action 无效")
	}
	if action != "create" && (in.ID == "" || in.ExpectedRevision < 1 || strings.TrimSpace(in.Reason) == "") {
		return agentToolError("需要 ID、expected_revision 和 reason")
	}
	if action == "create" && in.ID != "" {
		return agentToolError("新建不能指定 ID")
	}
	c, n := memoryScope(sc, dec.Principal, dec.EffCluster)
	clusterScope := strings.TrimSpace(in.ClusterScope)
	namespaceScope := strings.TrimSpace(in.NamespaceScope)
	if c != "" && strings.EqualFold(clusterScope, c) {
		clusterScope = c
	}
	if n != "" && strings.EqualFold(namespaceScope, n) {
		namespaceScope = n
	}
	rec := store.AgentPersonalMemoryRecord{ID: in.ID, Kind: in.Kind, Title: strings.TrimSpace(in.Title), Content: strings.TrimSpace(in.Content), Tags: in.Tags, ClusterScope: clusterScope, NamespaceScope: namespaceScope, EntityKey: normalizeExtractedEntityKey(in.EntityKey)}
	var old *store.AgentPersonalMemoryRecord
	if in.ID != "" {
		var err error
		old, err = s.MemoryV2.GetPersonalMemoryV4(ctx, dec.UserID, in.ID)
		if err != nil || old == nil || !store.PersonalMemoryUsable(*old, time.Now()) || old.Revision != in.ExpectedRevision || !memoryScopeMatches(old.ClusterScope, old.NamespaceScope, c, n) {
			return agentToolError("stale_revision")
		}
		rec.ClusterScope, rec.NamespaceScope, rec.EntityKey, rec.Kind = old.ClusterScope, old.NamespaceScope, old.EntityKey, old.Kind
	}
	if !memoryScopeMatches(rec.ClusterScope, rec.NamespaceScope, c, n) {
		return agentToolError("记忆范围与本轮不符")
	}
	confirmed := memoryExplicit.MatchString(msg)
	verifiedByTool := false
	proof := strings.TrimSpace(in.EvidenceQuote)
	supported := supportedFact(msg, proof, rec.Content) && (confirmed || memoryIntent.MatchString(msg))
	if action == "invalidate" {
		confirmed = memoryForget.MatchString(msg)
		supported = confirmed && safeMemoryMessage(msg) && strings.Contains(msg, proof) && proof != "" && old != nil && s.uniqueMemoryTarget(ctx, sc, old, proof)
	}
	if !confirmed && in.EvidenceToolUseID != "" && old != nil && old.Kind == "note" && action == "correct" {
		if v, ok := t.observations.Load(in.EvidenceToolUseID); ok {
			o := v.(memoryObservation)
			supported = o.Key == old.EntityKey && o.Cluster == old.ClusterScope && o.Namespace == old.NamespaceScope && o.Value == rec.Content
			if supported {
				verifiedByTool = true
				rec.Title, rec.Tags = old.Title, old.Tags
				proof = "已核验 Service selector"
			}
		}
	}
	if !verifiedByTool && action != "invalidate" && action != "extend" && !supported && (confirmed || memoryIntent.MatchString(msg)) {
		if supportedFact(msg, proof, proof) && evidenceAtomsKey(proof) == evidenceAtomsKey(rec.Content) && contentAlignedWithQuote(rec.Content, proof) {
			rec.Content = proof
			supported = true
		}
	}
	if !confirmed && !sc.AutoMemoryEnabled {
		return agentToolError("自动记忆已关闭，仅在用户本轮明确要求时允许变更；请提供预览由本人确认")
	}
	if (!confirmed || rec.EntityKey != "") && !validFactScope(rec) {
		return agentToolError("entity_key 格式或作用域无效：全局偏好/约定用 preference/属性 或 workflow/属性（留空 cluster_scope/namespace_scope），项目别名用 project/标识/alias 或 alias/标识，K8s 服务别名用 service/服务名/alias（须含 cluster_scope 与 namespace_scope）")
	}
	if !verifiedByTool && (!confirmed || old == nil) && !memoryObjectInQuote(rec, proof) {
		return agentToolError("记忆对象与本轮依据不一致")
	}
	if !supported {
		return agentToolError("缺少可验证的同轮依据：evidence_quote 与正文必须逐字摘录自本轮用户原话中的同一完整事实，不得改写或省略数字与否定词")
	}
	if !safeMemoryMetadata(rec) {
		return agentToolError("标题、正文、事实键或标签包含受限内容或超长，请调整后重试")
	}
	if action == "create" {
		if _, change := store.PreferenceSubject(rec.Content); change {
			return agentToolError("更正已有约定请读取原条目并提交其 ID 和当前版本")
		}
	}
	if confirmed {
		rec.Confidence = 1
	}
	if confirmed && old != nil && !s.uniqueMemoryTarget(ctx, sc, old, msg) {
		return agentToolError("不能确定唯一目标，请在记忆页确认")
	}
	call := MCPToolUseIDFromContext(ctx)
	if call == "" {
		return agentToolError("缺少本轮操作标识")
	}
	saved, err := s.mutateTurnMemory(ctx, sc, store.PersonalMemoryMutation{Record: rec, Action: action, ActorKind: store.MemorySourceKindAgentTool, ExpectedRevision: in.ExpectedRevision, Reason: in.Reason, EvidenceSummary: proof, UserConfirmed: confirmed, VerifiedByTool: verifiedByTool, OperationID: store.HashToken(sc.SessionID + "/" + sc.TurnID + "/" + call)})
	if err != nil || saved == nil {
		return agentToolError("stale_revision 或受保护的记忆，请本人核对")
	}
	s.notifyPersonalChange(ctx, sc, saved, true)
	return s.toolResult(map[string]any{"id": saved.ID, "revision": saved.Revision, "operation": saved.Operation, "status": saved.Status})
}

func (s *AgentService) uniqueMemoryTarget(ctx context.Context, sc *AgentExecutionScope, old *store.AgentPersonalMemoryRecord, msg string) bool {
	if strings.Contains(msg, old.ID) {
		return true
	}
	if old.Title == "" || !strings.Contains(msg, old.Title) {
		return false
	}
	rows, err := s.MemoryV2.ListPersonalMemoriesV4(ctx, sc.UserID, "", "active")
	if err != nil {
		return false
	}
	count := 0
	for _, r := range rows {
		if r.Title != "" && strings.Contains(msg, r.Title) {
			count++
		}
	}
	return count == 1
}

// A service name must be a complete resource token in the cited fact.
func memoryObjectInQuote(r store.AgentPersonalMemoryRecord, quote string) bool {
	key, rest, _ := strings.Cut(r.EntityKey, "/")
	if key != "service" {
		return true
	}
	name, _, ok := strings.Cut(rest, "/")
	if !ok || name == "" {
		return false
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(quote), func(ch rune) bool {
		return !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.')
	}) {
		if strings.Trim(word, ".") == name {
			return true
		}
	}
	return false
}

func validFactScope(r store.AgentPersonalMemoryRecord) bool {
	if !factKeyPattern.MatchString(r.EntityKey) {
		return false
	}
	prefix, _, _ := strings.Cut(r.EntityKey, "/")
	switch prefix {
	case "cluster", "service", "deployment", "statefulset", "daemonset", "job", "ingress", "pod", "workload", "namespace":
		if !k8sResourceKeyPattern.MatchString(r.EntityKey) {
			return false
		}
	}
	return r.ValidFactScope(true)
}
func safeMemoryMetadata(r store.AgentPersonalMemoryRecord) bool {
	all := r.Title + " " + r.EntityKey + " " + strings.Join(r.Tags, " ")
	return !memoryReject.MatchString(all) && !strings.Contains(all, "\n") && SanitizeAuditText(all) == all && len(r.Content) <= Layer3PersonalItemMaxBytes
}
func (s *AgentService) notifyPersonalChange(ctx context.Context, sc *AgentExecutionScope, saved *store.AgentPersonalMemoryRecord, live bool) {
	if saved.Operation == "" || saved.Operation == "noop" {
		return
	}
	observeMemoryChange(saved.Operation)
	s.recordAndEmitTurnMemorySaved(ctx, sc.SessionID, sc.TurnID, sc.UserID, store.TurnMemorySavedItem{ID: saved.ID, Revision: saved.Revision, Operation: saved.Operation, Destination: "memory"}, live)
}
