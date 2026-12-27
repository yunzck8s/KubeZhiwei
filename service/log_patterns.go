package service

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/wonderivan/logger"
)

const (
	defaultPatternSampleLimit = 2000
	maxPatternSampleLimit     = 5000
	defaultMaxPatterns        = 50
	maxAllowedPatterns        = 200
	maxPatternMessageTokens   = 64
	maxDrainChildrenPerNode   = 100
	maxSlotTrackedValues      = 512
	maxSlotTopValues          = 10
	drainSimilarityThreshold  = 0.5
)

// UnifiedPatternsRequest 统一日志模式聚类请求参数。
type UnifiedPatternsRequest struct {
	Query       string    `json:"q" form:"q"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	SampleLimit int       `json:"sample_limit"`
	MaxPatterns int       `json:"max_patterns"`
}

// LogPatternVarValue 模式变量槽位的高频原始取值及命中计数。
type LogPatternVarValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

// LogPatternToken 聚类模板中的单个词法槽位（静态文本或动态变量）。
type LogPatternToken struct {
	Text      string               `json:"text"`
	IsVar     bool                 `json:"is_var"`
	SlotIndex int                  `json:"slot_index"`
	TopValues []LogPatternVarValue `json:"top_values"`
}

// LogPatternItem Drain 聚簇产出的单条日志模板模式及样本统计。
type LogPatternItem struct {
	PatternID    string            `json:"pattern_id"`
	Template     string            `json:"template"`
	Tokens       []LogPatternToken `json:"tokens"`
	Count        int64             `json:"count"`
	Ratio        float64           `json:"ratio"`
	StatusCounts map[string]int64  `json:"status_counts"`
	Sample       *UnifiedLogEntry  `json:"sample"`
	FilterExpr   string            `json:"filter_expr"`
}

// UnifiedPatternsResponse 日志模式聚类结果响应。
type UnifiedPatternsResponse struct {
	TotalSampled int              `json:"total_sampled"`
	Truncated    bool             `json:"truncated"`
	Patterns     []LogPatternItem `json:"patterns"`
}

var (
	reMaskUUID        = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reMaskISODateTime = regexp.MustCompile(`^\d{4}[-/]\d{2}[-/]\d{2}(?:[T\s]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?$`)
	reMaskTimeOnly    = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?$`)
	reMaskHexLong     = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]+|[0-9a-fA-F]{8,})$`)
	reMaskNumDuration = regexp.MustCompile(`(?i)^#?[+-]?\d+(?:\.\d+)?(?:ns|us|µs|μs|ms|s|m|h|d|b|kb|mb|gb|tb|kib|mib|gib|%)?$`)
	reMaskKVIdent     = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	reMaskJSONNumKV   = regexp.MustCompile(`"([A-Za-z0-9_.-]+)"\s*:\s*(-?\d+(?:\.\d+)?)([,}\s]|$)`)
)

// Patterns 对匹配时间窗口与统一 DSL 的日志抽样执行 Drain 模板聚类。
func (s *LogUnifiedService) Patterns(ctx context.Context, cluster string, req UnifiedPatternsRequest) (*UnifiedPatternsResponse, error) {
	parsed, backend, start, end, err := s.prepareRequest(ctx, cluster, req.Query, nil, nil, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	sampleLimit := clampLimit(req.SampleLimit, defaultPatternSampleLimit, maxPatternSampleLimit)
	maxPatterns := clampLimit(req.MaxPatterns, defaultMaxPatterns, maxAllowedPatterns)
	logger.Debug("Unified logs patterns cluster=%s sampleLimit=%d maxPatterns=%d", cluster, sampleLimit, maxPatterns)

	resp := &UnifiedPatternsResponse{Patterns: make([]LogPatternItem, 0)}
	if !parsed.IncludesKubernetes() && !parsed.IncludesMiddleware() {
		return resp, nil
	}
	fetchLimit := sampleLimit + 1
	var entries []*UnifiedLogEntry
	switch b := backend.(type) {
	case *VLogClient:
		logsQL, qErr := parsed.BuildUnifiedVLogLogsQL()
		if qErr != nil {
			return nil, qErr
		}
		if entries, err = b.QueryUnified(ctx, fmt.Sprintf("%s | sort by (_time) desc limit %d", logsQL, fetchLimit), start, end, fetchLimit); err != nil {
			return nil, err
		}
	case *LokiClient:
		if entries, err = s.fetchLokiPatternsSample(ctx, b, parsed, start, end, fetchLimit); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
	if len(entries) > sampleLimit {
		resp.Truncated = true
		entries = entries[:sampleLimit]
	}
	resp.TotalSampled = len(entries)
	resp.Patterns = ClusterLogPatterns(entries, maxPatterns)
	return resp, nil
}

func (s *LogUnifiedService) fetchLokiPatternsSample(ctx context.Context, loki *LokiClient, parsed *UnifiedParsedQuery, start, end time.Time, fetchLimit int) ([]*UnifiedLogEntry, error) {
	var k8sEntries, mwEntries []*UnifiedLogEntry
	_, _, _, err := runDualLokiAndMW(parsed, s.mwVLog,
		func(lql string) (e error) {
			k8sEntries, e = loki.QueryUnifiedWithDir(ctx, lql, start, end, fetchLimit, "BACKWARD")
			return e
		},
		func(mwQL string) (e error) {
			mwEntries, e = s.mwVLog.QueryUnified(ctx, fmt.Sprintf("%s | sort by (_time) desc limit %d", mwQL, fetchLimit), start, end, fetchLimit)
			return e
		},
	)
	if err != nil {
		return nil, err
	}
	merged := append(append(make([]*UnifiedLogEntry, 0, len(k8sEntries)+len(mwEntries)), k8sEntries...), mwEntries...)
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Timestamp.After(merged[j].Timestamp) })
	return merged, nil
}

type drainCluster struct {
	tmplTokens, firstRaw []string
	slotValues           map[int]map[string]int64
	count                int64
	statusCounts         map[string]int64
	sample               *UnifiedLogEntry
}
type drainLeafNode struct{ clusters []*drainCluster }
type drainDepth2Node struct{ children map[string]*drainLeafNode }
type drainDepth1Node struct{ children map[string]*drainDepth2Node }
type drainTree struct {
	byLen    map[int]*drainDepth1Node
	clusters []*drainCluster
}

// ClusterLogPatterns 使用纯 Go Drain 树算法对日志样本聚类并产出按命中降序排列的模式列表。
func ClusterLogPatterns(entries []*UnifiedLogEntry, maxPatterns int) []LogPatternItem {
	maxPatterns = clampLimit(maxPatterns, defaultMaxPatterns, maxAllowedPatterns)
	tree, totalSampled := &drainTree{byLen: make(map[int]*drainDepth1Node)}, 0
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		rawTokens, maskedTokens := tokenizeAndMaskLogMessage(entry.Message)
		if len(maskedTokens) == 0 {
			continue
		}
		totalSampled++
		tree.ingest(entry, rawTokens, maskedTokens)
	}
	if totalSampled == 0 || len(tree.clusters) == 0 {
		return make([]LogPatternItem, 0)
	}
	sort.SliceStable(tree.clusters, func(i, j int) bool {
		if tree.clusters[i].count != tree.clusters[j].count {
			return tree.clusters[i].count > tree.clusters[j].count
		}
		return strings.Join(tree.clusters[i].tmplTokens, " ") < strings.Join(tree.clusters[j].tmplTokens, " ")
	})
	if len(tree.clusters) > maxPatterns {
		tree.clusters = tree.clusters[:maxPatterns]
	}
	out := make([]LogPatternItem, 0, len(tree.clusters))
	for _, cl := range tree.clusters {
		out = append(out, finalizeDrainCluster(cl, totalSampled))
	}
	return out
}

func (t *drainTree) ingest(entry *UnifiedLogEntry, rawTokens, maskedTokens []string) {
	n := len(maskedTokens)
	key1, key2 := pickDrainPrefixKeys(maskedTokens)
	d1 := t.byLen[n]
	if d1 == nil {
		d1 = &drainDepth1Node{children: make(map[string]*drainDepth2Node)}
		t.byLen[n] = d1
	}
	if best, bestLeaf := t.searchCluster(d1, key1, key2, maskedTokens); best != nil {
		updateDrainCluster(best, entry, rawTokens, maskedTokens)
	} else {
		cl := newDrainCluster(entry, rawTokens, maskedTokens)
		t.clusters = append(t.clusters, cl)
		if bestLeaf != nil {
			bestLeaf.clusters = append(bestLeaf.clusters, cl)
			return
		}
		d2 := ensureDrainChild(d1.children, key1, func() *drainDepth2Node { return &drainDepth2Node{children: make(map[string]*drainLeafNode)} })
		leaf := ensureDrainChild(d2.children, key2, func() *drainLeafNode { return &drainLeafNode{} })
		leaf.clusters = append(leaf.clusters, cl)
	}
}

func ensureDrainChild[T any](m map[string]*T, key string, mk func() *T) *T {
	if _, ok := m[key]; !ok && len(m) >= maxDrainChildrenPerNode {
		key = "<*>"
	}
	if m[key] == nil {
		m[key] = mk()
	}
	return m[key]
}

func (t *drainTree) searchCluster(d1 *drainDepth1Node, key1, key2 string, masked []string) (*drainCluster, *drainLeafNode) {
	var exactLeaf *drainLeafNode
	var candidateLeaves []*drainLeafNode
	for _, k1 := range uniquePatternKeys(key1, "<*>") {
		d2 := d1.children[k1]
		if d2 == nil {
			continue
		}
		for _, k2 := range uniquePatternKeys(key2, "<*>") {
			if leaf := d2.children[k2]; leaf != nil {
				if k1 == key1 && k2 == key2 {
					exactLeaf = leaf
				}
				candidateLeaves = append(candidateLeaves, leaf)
			}
		}
	}
	if best := matchLeafList(candidateLeaves, masked, drainSimilarityThreshold); best != nil {
		return best, exactLeaf
	}
	// 同首词下跨分支模糊兜底：若第二个静态词实为未预掩码变量，复用已有近似簇并推广到 "<*>"
	if d2 := d1.children[key1]; d2 != nil {
		var siblingLeaves []*drainLeafNode
		for k2, leaf := range d2.children {
			if k2 != key2 && k2 != "<*>" {
				siblingLeaves = append(siblingLeaves, leaf)
				if len(siblingLeaves) >= 16 {
					break
				}
			}
		}
		if sib := matchLeafList(siblingLeaves, masked, 0.6); sib != nil {
			wcLeaf := d2.children["<*>"]
			if wcLeaf == nil {
				wcLeaf = &drainLeafNode{}
				d2.children["<*>"] = wcLeaf
			}
			if !slices.Contains(wcLeaf.clusters, sib) {
				wcLeaf.clusters = append(wcLeaf.clusters, sib)
			}
			return sib, exactLeaf
		}
	}
	return nil, exactLeaf
}

func matchLeafList(leaves []*drainLeafNode, masked []string, minSim float64) *drainCluster {
	var best *drainCluster
	bestSim := -1.0
	for _, leaf := range leaves {
		for _, cl := range leaf.clusters {
			if sim, ok := computeDrainSimilarity(cl.tmplTokens, masked, minSim); ok && sim > bestSim {
				bestSim, best = sim, cl
			}
		}
	}
	return best
}

func computeDrainSimilarity(tmpl, seq []string, minSim float64) (float64, bool) {
	if len(tmpl) != len(seq) || len(tmpl) == 0 {
		return 0, false
	}
	staticMatched, comparable := 0, 0
	for i := range tmpl {
		if tmpl[i] == "<*>" && seq[i] == "<*>" {
			continue
		}
		comparable++
		if tmpl[i] == seq[i] {
			staticMatched++
		}
	}
	if comparable == 0 {
		return 1.0, true
	}
	if staticMatched == 0 {
		return 0, false
	}
	sim := float64(staticMatched) / float64(comparable)
	return sim, sim >= minSim
}

func entryPatternStatus(entry *UnifiedLogEntry) string {
	if st := strings.TrimSpace(entry.Status); st != "" {
		return st
	}
	return InferLogStatus(entry.Message, entry.Stream, entry.Fields)
}

func newDrainCluster(entry *UnifiedLogEntry, rawTokens, maskedTokens []string) *drainCluster {
	slots := make(map[int]map[string]int64)
	for i, m := range maskedTokens {
		if strings.Contains(m, "<*>") {
			slots[i] = map[string]int64{rawTokens[i]: 1}
		}
	}
	return &drainCluster{
		tmplTokens: append([]string(nil), maskedTokens...), firstRaw: append([]string(nil), rawTokens...),
		slotValues: slots, count: 1, statusCounts: map[string]int64{entryPatternStatus(entry): 1}, sample: entry,
	}
}

func updateDrainCluster(cl *drainCluster, entry *UnifiedLogEntry, rawTokens, maskedTokens []string) {
	prevCount := cl.count
	for i := range cl.tmplTokens {
		if cl.tmplTokens[i] != maskedTokens[i] {
			cl.tmplTokens[i] = "<*>"
			if cl.slotValues[i] == nil {
				cl.slotValues[i] = make(map[string]int64)
				if prevCount > 0 && cl.firstRaw[i] != "" {
					cl.slotValues[i][cl.firstRaw[i]] = prevCount
				}
			}
		}
		if strings.Contains(cl.tmplTokens[i], "<*>") && rawTokens[i] != "" {
			if cl.slotValues[i] == nil {
				cl.slotValues[i] = make(map[string]int64)
			}
			if _, exists := cl.slotValues[i][rawTokens[i]]; exists || len(cl.slotValues[i]) < maxSlotTrackedValues {
				cl.slotValues[i][rawTokens[i]]++
			}
		}
	}
	cl.count++
	cl.statusCounts[entryPatternStatus(entry)]++
}

func pickDrainPrefixKeys(masked []string) (string, string) {
	var statics []string
	for _, tok := range masked {
		if !strings.Contains(tok, "<*>") {
			statics = append(statics, tok)
			if len(statics) == 2 {
				break
			}
		}
	}
	k1 := masked[0]
	if strings.Contains(k1, "<*>") {
		k1 = "<*>"
	}
	if len(statics) >= 1 {
		k1 = statics[0]
	}
	k2 := "<*>"
	if len(statics) >= 2 {
		k2 = statics[1]
	} else if len(masked) >= 2 && !strings.Contains(masked[1], "<*>") && masked[1] != k1 {
		k2 = masked[1]
	}
	return k1, k2
}

func uniquePatternKeys(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func tokenizeAndMaskLogMessage(message string) ([]string, []string) {
	fields := strings.Fields(message)
	if len(fields) == 0 {
		return nil, nil
	}
	if len(fields) > maxPatternMessageTokens {
		fields = fields[:maxPatternMessageTokens]
	}
	raw, masked := make([]string, len(fields)), make([]string, len(fields))
	for i, tok := range fields {
		raw[i], masked[i] = tok, maskLogToken(tok)
	}
	return raw, masked
}

func maskLogToken(tok string) string {
	if tok == "" {
		return ""
	}
	if m, ok := maskScalarOrURL(tok); ok {
		return m
	}
	if trimmed, ok := stripBalancedOrTrailingPunct(tok); ok {
		if m, hit := maskScalarOrURL(trimmed); hit {
			return m
		}
	}
	for _, sep := range []byte{'=', ':'} {
		if idx := strings.IndexByte(tok, sep); idx > 0 && idx < len(tok)-1 {
			k, v := tok[:idx], tok[idx+1:]
			if reMaskKVIdent.MatchString(k) {
				if mv := maskLogToken(v); mv != v {
					return k + string(sep) + mv
				}
			}
			break
		}
	}
	if strings.HasPrefix(tok, "{") || strings.Contains(tok, `":`) {
		if replaced := reMaskJSONNumKV.ReplaceAllString(tok, `"$1":<*>$3`); replaced != tok {
			return replaced
		}
	}
	return tok
}

func maskScalarOrURL(tok string) (string, bool) {
	if isTimestampOrScalarToken(tok) {
		return "<*>", true
	}
	if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
		m := maskURLToken(tok)
		return m, m != tok
	}
	if strings.HasPrefix(tok, "/") && len(tok) > 1 {
		m := maskPathToken(tok)
		return m, m != tok
	}
	return tok, false
}

func isTimestampOrScalarToken(tok string) bool {
	return reMaskISODateTime.MatchString(tok) || reMaskTimeOnly.MatchString(tok) ||
		reMaskUUID.MatchString(tok) || isIPAddressOrHostPort(tok) ||
		reMaskNumDuration.MatchString(tok) || reMaskHexLong.MatchString(tok)
}

func stripBalancedOrTrailingPunct(tok string) (string, bool) {
	s := strings.TrimRight(tok, ",;.")
	for _, pair := range [][2]byte{{'[', ']'}, {'(', ')'}, {'"', '"'}, {'\'', '\''}} {
		if len(s) >= 2 && s[0] == pair[0] && s[len(s)-1] == pair[1] {
			s = s[1 : len(s)-1]
			return s, s != ""
		}
	}
	if strings.HasPrefix(s, "[") && !strings.Contains(s, "]") {
		s = s[1:]
	} else if strings.HasSuffix(s, "]") && !strings.Contains(s, "[") {
		s = s[:len(s)-1]
	}
	return s, s != tok && s != ""
}

func isIPAddressOrHostPort(tok string) bool {
	candidate := tok
	if idx := strings.IndexByte(candidate, '/'); idx > 0 {
		if _, cidr, err := net.ParseCIDR(candidate); err == nil && cidr != nil {
			return true
		}
		candidate = candidate[:idx]
	}
	if host, _, err := net.SplitHostPort(candidate); err == nil && host != "" {
		candidate = host
	}
	return net.ParseIP(strings.Trim(candidate, "[]")) != nil
}

func maskURLToken(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	host := u.Host
	if isIPAddressOrHostPort(host) {
		host = "<*>"
	}
	out := u.Scheme + "://" + host + maskPathOnly(u.Path)
	if u.RawQuery != "" {
		return out + "?<*>"
	}
	return out
}

func maskPathToken(raw string) string {
	pathPart, queryPart, hasQuery := strings.Cut(raw, "?")
	if masked := maskPathOnly(pathPart); hasQuery && queryPart != "" {
		return masked + "?<*>"
	} else {
		return masked
	}
}

func maskPathOnly(path string) string {
	if path == "" || path == "/" {
		return path
	}
	segs, changed := strings.Split(path, "/"), false
	for i, seg := range segs {
		clean := strings.TrimRight(seg, `,;"'`)
		if clean != "" && (reMaskUUID.MatchString(clean) || reMaskHexLong.MatchString(clean) || isAllDigits(clean)) {
			segs[i], changed = "<*>", true
		}
	}
	if !changed {
		return path
	}
	return strings.Join(segs, "/")
}

func isAllDigits(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) == -1
}

func finalizeDrainCluster(cl *drainCluster, totalSampled int) LogPatternItem {
	template := strings.Join(cl.tmplTokens, " ")
	sum := sha1.Sum([]byte(template))
	tokens, slotIdx := make([]LogPatternToken, 0, len(cl.tmplTokens)), 0
	for i, tok := range cl.tmplTokens {
		isVar := strings.Contains(tok, "<*>")
		item := LogPatternToken{Text: tok, IsVar: isVar, SlotIndex: -1, TopValues: make([]LogPatternVarValue, 0)}
		if isVar {
			item.SlotIndex, slotIdx = slotIdx, slotIdx+1
			item.TopValues = topSlotValues(cl.slotValues[i], maxSlotTopValues)
		}
		tokens = append(tokens, item)
	}
	statusCounts := make(map[string]int64, len(cl.statusCounts))
	for k, v := range cl.statusCounts {
		statusCounts[k] = v
	}
	ratio := 0.0
	if totalSampled > 0 {
		ratio = float64(cl.count) / float64(totalSampled)
	}
	return LogPatternItem{
		PatternID: hex.EncodeToString(sum[:8]), Template: template, Tokens: tokens, Count: cl.count,
		Ratio: ratio, StatusCounts: statusCounts, Sample: cl.sample, FilterExpr: buildPatternFilterExpr(cl.tmplTokens, cl.sample),
	}
}

func topSlotValues(m map[string]int64, limit int) []LogPatternVarValue {
	out := make([]LogPatternVarValue, 0, len(m))
	for k, v := range m {
		out = append(out, LogPatternVarValue{Value: k, Count: v})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}

func buildPatternFilterExpr(tmplTokens []string, sample *UnifiedLogEntry) string {
	var parts, curStatic []string
	hadWildcard := false
	flushStatic := func() {
		if len(curStatic) == 0 {
			return
		}
		seg := make([]string, len(curStatic))
		for i, s := range curStatic {
			seg[i] = strings.ReplaceAll(regexp.QuoteMeta(s), "/", `\/`)
		}
		parts, curStatic = append(parts, strings.Join(seg, `\s+`)), curStatic[:0]
	}
	pushWildcard := func() {
		hadWildcard = true
		if len(parts) > 0 && parts[len(parts)-1] != ".*" {
			parts = append(parts, ".*")
		}
	}
	for _, tok := range tmplTokens {
		if !strings.Contains(tok, "<*>") {
			curStatic = append(curStatic, tok)
		} else if tok == "<*>" {
			flushStatic()
			pushWildcard()
		} else {
			subParts := strings.Split(tok, "<*>")
			for idx, sub := range subParts {
				if sub != "" {
					curStatic = append(curStatic, sub)
				}
				if idx < len(subParts)-1 {
					flushStatic()
					pushWildcard()
				}
			}
		}
	}
	flushStatic()
	var selected []string
	for curLen, i := 0, 0; i < len(parts); i++ {
		if len(selected) > 0 && curLen+len(parts[i]) > 320 {
			break
		}
		selected, curLen = append(selected, parts[i]), curLen+len(parts[i])
	}
	for len(selected) > 0 && selected[len(selected)-1] == ".*" {
		selected = selected[:len(selected)-1]
	}
	if len(selected) > 0 {
		if expr := "/" + strings.Join(selected, "") + "/"; compileFilterOK(expr) {
			return expr
		}
	}
	if !hadWildcard && sample != nil && strings.TrimSpace(sample.Message) != "" {
		msg := truncateUTF8Bytes(strings.Fields(sample.Message)[0], 64)
		if expr := "/" + strings.ReplaceAll(regexp.QuoteMeta(msg), "/", `\/`) + "/"; compileFilterOK(expr) {
			return expr
		}
	}
	return "/.*/"
}

func compileFilterOK(expr string) bool {
	_, err := ParseUnifiedLogDSL(expr, nil, nil)
	return err == nil
}
