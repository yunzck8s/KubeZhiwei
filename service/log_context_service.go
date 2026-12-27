package service

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LogContextCursorDir 上下文查询的游标方向
type LogContextCursorDir string

const (
	CursorDirNone   LogContextCursorDir = ""       // 围绕锚点同时拉取前后行
	CursorDirBefore LogContextCursorDir = "before" // 向更早方向续拉
	CursorDirAfter  LogContextCursorDir = "after"  // 向更新方向续拉
)

const (
	defaultContextLines = 10
	maxContextLines     = 200
	sameTsSafetyBuffer  = 128
)

// K8sLogContextParams K8s 容器单流上下文查询参数
type K8sLogContextParams struct {
	Namespace        string
	Pod              string
	Container        string
	Stream           string // "" | "stdout" | "stderr"
	AnchorTs         time.Time
	AnchorMessage    string
	AnchorOccurrence int // 同纳秒重复相同消息时的匹配序号（0-based，默认 0）
	Before           int
	After            int
	CursorDir        LogContextCursorDir
	SkipAtCursor     int
}

// K8sLogContextResponse K8s 容器日志上下文返回结构（列表均按时间正序：最旧 → 最新）
type K8sLogContextResponse struct {
	Entries        []*LogEntry `json:"entries"`
	AnchorIndex    int         `json:"anchor_index"`
	BeforeEntries  []*LogEntry `json:"before_entries"`
	AnchorEntry    *LogEntry   `json:"anchor_entry,omitempty"`
	AfterEntries   []*LogEntry `json:"after_entries"`
	HasMoreBefore  bool        `json:"has_more_before"`
	HasMoreAfter   bool        `json:"has_more_after"`
	NextSkipBefore int         `json:"next_skip_before"`
	NextSkipAfter  int         `json:"next_skip_after"`
}

// QueryLogContext 查询指定 K8s 容器单流围绕锚点时间戳的精确前后行数上下文
func (s *LogQueryService) QueryLogContext(ctx context.Context, cluster string, params K8sLogContextParams) (*K8sLogContextResponse, error) {
	if s == nil || s.resolver == nil {
		return nil, fmt.Errorf("日志查询服务未初始化")
	}
	params.Namespace = strings.TrimSpace(params.Namespace)
	params.Pod = strings.TrimSpace(params.Pod)
	params.Container = strings.TrimSpace(params.Container)
	params.Stream = strings.TrimSpace(params.Stream)
	if params.Namespace == "" || params.Pod == "" {
		return nil, &KeywordValidationError{Msg: "namespace 与 pod 不能为空"}
	}
	if params.AnchorTs.IsZero() {
		return nil, &KeywordValidationError{Msg: "anchor_ts 不能为空"}
	}
	if params.Stream != "" && params.Stream != "stdout" && params.Stream != "stderr" {
		return nil, &KeywordValidationError{Msg: "stream 仅支持 stdout 或 stderr"}
	}
	if params.SkipAtCursor < 0 {
		params.SkipAtCursor = 0
	}
	if params.AnchorOccurrence < 0 {
		params.AnchorOccurrence = 0
	}

	switch params.CursorDir {
	case CursorDirNone:
		if params.Before < 0 {
			params.Before = 0
		}
		if params.After < 0 {
			params.After = 0
		}
		if params.Before > maxContextLines {
			params.Before = maxContextLines
		}
		if params.After > maxContextLines {
			params.After = maxContextLines
		}
	case CursorDirBefore:
		params.Before = clampContextCount(params.Before, 20)
		params.After = 0
	case CursorDirAfter:
		params.After = clampContextCount(params.After, 20)
		params.Before = 0
	default:
		return nil, &KeywordValidationError{Msg: fmt.Sprintf("不支持的 cursor_dir: %q", params.CursorDir)}
	}

	cluster = K8s.Normalize(strings.TrimSpace(cluster))
	backend, err := s.resolver.ResolveForCluster(ctx, cluster)
	if err != nil {
		return nil, err
	}

	switch b := backend.(type) {
	case *VLogClient:
		return queryVLogK8sContext(ctx, b, params)
	case *LokiClient:
		return queryLokiK8sContext(ctx, b, params)
	default:
		return nil, fmt.Errorf("当前日志后端 %T 不支持上下文查询", backend)
	}
}

// ===== VictoriaLogs 上下文拉取（渐进时间窗 + sort by (_time) [desc] limit N） =====

var progressiveContextWindows = []time.Duration{
	5 * time.Minute,
	6 * time.Hour,
}

func buildVLogK8sStreamSelector(p K8sLogContextParams) string {
	filters := []string{
		fmt.Sprintf(`kubernetes.pod_namespace=%q`, p.Namespace),
		fmt.Sprintf(`kubernetes.pod_name=%q`, p.Pod),
	}
	if p.Container != "" {
		filters = append(filters, fmt.Sprintf(`kubernetes.container_name=%q`, p.Container))
	}
	streamSel := "{" + strings.Join(filters, ",") + "}"
	if p.Stream != "" {
		streamSel = fmt.Sprintf(`%s stream:=%q`, streamSel, p.Stream)
	}
	return streamSel
}

func fetchVLogBeforeK8s(ctx context.Context, client *VLogClient, baseQuery string, anchorTs time.Time, fetchLimit int) ([]*LogEntry, bool, error) {
	end := anchorTs.Add(time.Nanosecond)
	q := fmt.Sprintf("%s | sort by (_time) desc limit %d", baseQuery, fetchLimit)
	var entries []*LogEntry
	for _, win := range progressiveContextWindows {
		start := anchorTs.Add(-win)
		raw, err := client.runQuery(ctx, q, start, end, 0)
		if err != nil {
			return nil, false, err
		}
		entries = raw
		if len(entries) >= fetchLimit {
			break
		}
	}
	hitLimit := len(entries) >= fetchLimit
	// VictoriaLogs `sort by (_time) desc` 跨时间组倒序，但同时间戳内部保持块内正序；
	// 使用 SliceStable 按 Timestamp.Before 排序即可得到严格时间正序且不翻转同纳秒多行堆栈。
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.Before(entries[j].Timestamp)
	})
	return entries, hitLimit, nil
}

func fetchVLogAfterK8s(ctx context.Context, client *VLogClient, baseQuery string, anchorTs time.Time, fetchLimit int) ([]*LogEntry, bool, error) {
	nowBound := time.Now().Add(time.Minute)
	q := fmt.Sprintf("%s | sort by (_time) limit %d", baseQuery, fetchLimit)
	var entries []*LogEntry
	for _, win := range progressiveContextWindows {
		end := anchorTs.Add(win)
		if end.After(nowBound) && anchorTs.Before(nowBound) {
			end = nowBound
		}
		if !end.After(anchorTs) {
			end = anchorTs.Add(win)
		}
		raw, err := client.runQuery(ctx, q, anchorTs, end, 0)
		if err != nil {
			return nil, false, err
		}
		entries = raw
		if len(entries) >= fetchLimit || !end.Before(nowBound) {
			break
		}
	}
	hitLimit := len(entries) >= fetchLimit
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.Before(entries[j].Timestamp)
	})
	return entries, hitLimit, nil
}

func queryVLogK8sContext(ctx context.Context, client *VLogClient, p K8sLogContextParams) (*K8sLogContextResponse, error) {
	baseQuery := buildVLogK8sStreamSelector(p)
	needBefore := p.CursorDir == CursorDirBefore || (p.CursorDir == CursorDirNone && p.Before > 0)
	needAfter := p.CursorDir == CursorDirAfter || p.CursorDir == CursorDirNone

	beforeLimit := p.Before + p.SkipAtCursor + sameTsSafetyBuffer
	afterLimit := p.After + p.SkipAtCursor + sameTsSafetyBuffer

	var (
		beforeList []*LogEntry
		afterList  []*LogEntry
		beforeHit  bool
		afterHit   bool
		errBefore  error
		errAfter   error
		wg         sync.WaitGroup
	)
	if needBefore {
		wg.Add(1)
		go func() {
			defer wg.Done()
			beforeList, beforeHit, errBefore = fetchVLogBeforeK8s(ctx, client, baseQuery, p.AnchorTs, beforeLimit)
		}()
	}
	if needAfter {
		wg.Add(1)
		go func() {
			defer wg.Done()
			afterList, afterHit, errAfter = fetchVLogAfterK8s(ctx, client, baseQuery, p.AnchorTs, afterLimit)
		}()
	}
	wg.Wait()
	if errBefore != nil {
		return nil, errBefore
	}
	if errAfter != nil {
		return nil, errAfter
	}

	fallback := &LogEntry{
		Timestamp: p.AnchorTs,
		Namespace: p.Namespace,
		Pod:       p.Pod,
		Container: p.Container,
		Stream:    p.Stream,
		Message:   p.AnchorMessage,
	}
	stitched := stitchContextEntriesWithOccurrence(
		beforeList, beforeHit,
		afterList, afterHit,
		p.AnchorTs, p.AnchorMessage, p.AnchorOccurrence,
		p.Before, p.After,
		p.CursorDir, p.SkipAtCursor,
		fallback,
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)
	return &K8sLogContextResponse{
		Entries:        stitched.entries,
		AnchorIndex:    stitched.anchorIndex,
		BeforeEntries:  stitched.beforeEntries,
		AnchorEntry:    stitched.anchorEntry,
		AfterEntries:   stitched.afterEntries,
		HasMoreBefore:  stitched.hasMoreBefore,
		HasMoreAfter:   stitched.hasMoreAfter,
		NextSkipBefore: stitched.nextSkipBefore,
		NextSkipAfter:  stitched.nextSkipAfter,
	}, nil
}

// ===== Grafana Loki 上下文拉取（BACKWARD + FORWARD） =====

func buildLokiContextSelector(p K8sLogContextParams, podLabel string) string {
	sel := []string{
		fmt.Sprintf(`namespace=%q`, p.Namespace),
		fmt.Sprintf(`%s=%q`, podLabel, p.Pod),
	}
	if p.Container != "" {
		sel = append(sel, fmt.Sprintf(`container=%q`, p.Container))
	}
	if p.Stream != "" {
		sel = append(sel, fmt.Sprintf(`stream=%q`, p.Stream))
	}
	return "{" + strings.Join(sel, ",") + "}"
}

// parseLokiChronologicalEntries 将 Loki 响应转为严格时间正序（最旧 → 最新）：
// 当 direction=="BACKWARD" 时，Loki 在每个流内部按最新到最旧逐行返回（含同纳秒内逆序），
// 因此先逐流反转还原文件原始写入顺序，再跨流做稳定归并。
func parseLokiChronologicalEntries(resp *LokiQueryResponse, direction string) []*LogEntry {
	entries := make([]*LogEntry, 0)
	if resp == nil {
		return entries
	}
	for _, result := range resp.Data.Result {
		stream := result.Stream
		namespace := stream["namespace"]
		podName := stream["pod"]
		if podName == "" {
			podName = stream["instance"]
		}
		appName := stream["app"]
		if appName == "" {
			appName = stream["app_kubernetes_io_name"]
		}
		container := stream["container"]
		nodeName := stream["node_name"]
		if nodeName == "" {
			nodeName = stream["node"]
		}
		streamType := stream["stream"]

		streamItems := make([]*LogEntry, 0, len(result.Values))
		for _, v := range result.Values {
			if len(v) < 2 {
				continue
			}
			tsNano, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			streamItems = append(streamItems, &LogEntry{
				Timestamp: time.Unix(0, tsNano).UTC(),
				Namespace: namespace,
				Pod:       podName,
				App:       appName,
				Container: container,
				Node:      nodeName,
				Stream:    streamType,
				Message:   v[1],
			})
		}
		if direction == "BACKWARD" {
			for l, r := 0, len(streamItems)-1; l < r; l, r = l+1, r-1 {
				streamItems[l], streamItems[r] = streamItems[r], streamItems[l]
			}
		}
		entries = append(entries, streamItems...)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.Before(entries[j].Timestamp)
	})
	return entries
}

func fetchLokiContextDir(ctx context.Context, client *LokiClient, p K8sLogContextParams, start, end time.Time, limit int, direction string) ([]*LogEntry, bool, error) {
	for _, podLabel := range []string{"pod", "instance"} {
		q := buildLokiContextSelector(p, podLabel)
		resp, err := client.queryRangeWithDirection(ctx, q, start, end, limit, direction)
		if err != nil {
			return nil, false, err
		}
		parsed := parseLokiChronologicalEntries(resp, direction)
		if len(parsed) > 0 || podLabel == "instance" {
			return parsed, len(parsed) >= limit, nil
		}
	}
	return []*LogEntry{}, false, nil
}

func queryLokiK8sContext(ctx context.Context, client *LokiClient, p K8sLogContextParams) (*K8sLogContextResponse, error) {
	needBefore := p.CursorDir == CursorDirBefore || (p.CursorDir == CursorDirNone && p.Before > 0)
	needAfter := p.CursorDir == CursorDirAfter || p.CursorDir == CursorDirNone

	beforeLimit := p.Before + p.SkipAtCursor + sameTsSafetyBuffer
	afterLimit := p.After + p.SkipAtCursor + sameTsSafetyBuffer

	var (
		beforeList []*LogEntry
		afterList  []*LogEntry
		beforeHit  bool
		afterHit   bool
		errBefore  error
		errAfter   error
		wg         sync.WaitGroup
	)
	if needBefore {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := p.AnchorTs.Add(-6 * time.Hour)
			end := p.AnchorTs.Add(time.Nanosecond)
			beforeList, beforeHit, errBefore = fetchLokiContextDir(ctx, client, p, start, end, beforeLimit, "BACKWARD")
		}()
	}
	if needAfter {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := p.AnchorTs.Add(6 * time.Hour)
			nowBound := time.Now().Add(time.Minute)
			if end.After(nowBound) && p.AnchorTs.Before(nowBound) {
				end = nowBound
			}
			if !end.After(p.AnchorTs) {
				end = p.AnchorTs.Add(6 * time.Hour)
			}
			afterList, afterHit, errAfter = fetchLokiContextDir(ctx, client, p, p.AnchorTs, end, afterLimit, "FORWARD")
		}()
	}
	wg.Wait()
	if errBefore != nil {
		return nil, errBefore
	}
	if errAfter != nil {
		return nil, errAfter
	}

	fallback := &LogEntry{
		Timestamp: p.AnchorTs,
		Namespace: p.Namespace,
		Pod:       p.Pod,
		Container: p.Container,
		Stream:    p.Stream,
		Message:   p.AnchorMessage,
	}
	stitched := stitchContextEntriesWithOccurrence(
		beforeList, beforeHit,
		afterList, afterHit,
		p.AnchorTs, p.AnchorMessage, p.AnchorOccurrence,
		p.Before, p.After,
		p.CursorDir, p.SkipAtCursor,
		fallback,
		func(e *LogEntry) time.Time { return e.Timestamp },
		func(e *LogEntry) string { return e.Message },
	)
	return &K8sLogContextResponse{
		Entries:        stitched.entries,
		AnchorIndex:    stitched.anchorIndex,
		BeforeEntries:  stitched.beforeEntries,
		AnchorEntry:    stitched.anchorEntry,
		AfterEntries:   stitched.afterEntries,
		HasMoreBefore:  stitched.hasMoreBefore,
		HasMoreAfter:   stitched.hasMoreAfter,
		NextSkipBefore: stitched.nextSkipBefore,
		NextSkipAfter:  stitched.nextSkipAfter,
	}, nil
}

// ===== 纯函数：同纳秒无损锚点定位与 skip_at_cursor 游标切分引擎 =====

type stitchedContextResult[T any] struct {
	entries        []T
	anchorIndex    int
	beforeEntries  []T
	anchorEntry    T
	afterEntries   []T
	hasMoreBefore  bool
	hasMoreAfter   bool
	nextSkipBefore int
	nextSkipAfter  int
}

func countLeadingSameTs[T any](items []T, ts time.Time, getTs func(T) time.Time) int {
	count := 0
	for _, item := range items {
		if getTs(item).Equal(ts) {
			count++
		} else {
			break
		}
	}
	return count
}

func countTrailingSameTs[T any](items []T, ts time.Time, getTs func(T) time.Time) int {
	count := 0
	for i := len(items) - 1; i >= 0; i-- {
		if getTs(items[i]).Equal(ts) {
			count++
		} else {
			break
		}
	}
	return count
}

func stitchContextEntries[T any](
	beforeCandidates []T,
	beforeHitLimit bool,
	afterCandidates []T,
	afterHitLimit bool,
	anchorTs time.Time,
	anchorMessage string,
	beforeCount int,
	afterCount int,
	cursorDir LogContextCursorDir,
	skipAtCursor int,
	fallbackAnchor T,
	getTs func(T) time.Time,
	getMsg func(T) string,
) stitchedContextResult[T] {
	return stitchContextEntriesWithOccurrence(
		beforeCandidates, beforeHitLimit,
		afterCandidates, afterHitLimit,
		anchorTs, anchorMessage, 0,
		beforeCount, afterCount,
		cursorDir, skipAtCursor,
		fallbackAnchor, getTs, getMsg,
	)
}

func stitchContextEntriesWithOccurrence[T any](
	beforeCandidates []T,
	beforeHitLimit bool,
	afterCandidates []T,
	afterHitLimit bool,
	anchorTs time.Time,
	anchorMessage string,
	anchorOccurrence int,
	beforeCount int,
	afterCount int,
	cursorDir LogContextCursorDir,
	skipAtCursor int,
	fallbackAnchor T,
	getTs func(T) time.Time,
	getMsg func(T) string,
) stitchedContextResult[T] {
	var zeroAnchor T

	switch cursorDir {
	case CursorDirBefore:
		strictlyBefore := make([]T, 0, len(beforeCandidates))
		atCursor := make([]T, 0)
		for _, item := range beforeCandidates {
			t := getTs(item)
			if t.After(anchorTs) {
				continue
			}
			if t.Equal(anchorTs) {
				atCursor = append(atCursor, item)
			} else {
				strictlyBefore = append(strictlyBefore, item)
			}
		}
		if skipAtCursor > 0 {
			if skipAtCursor >= len(atCursor) {
				atCursor = nil
			} else {
				atCursor = atCursor[:len(atCursor)-skipAtCursor]
			}
		}
		combined := make([]T, 0, len(strictlyBefore)+len(atCursor))
		combined = append(combined, strictlyBefore...)
		combined = append(combined, atCursor...)

		hasMore := beforeHitLimit
		if len(combined) > beforeCount {
			hasMore = true
			combined = combined[len(combined)-beforeCount:]
		}
		nextSkipBefore := 0
		if len(combined) > 0 {
			oldestTs := getTs(combined[0])
			if oldestTs.Equal(anchorTs) {
				nextSkipBefore = skipAtCursor + len(combined)
			} else {
				nextSkipBefore = countLeadingSameTs(combined, oldestTs, getTs)
			}
		}
		return stitchedContextResult[T]{
			entries:        combined,
			anchorIndex:    -1,
			beforeEntries:  combined,
			anchorEntry:    zeroAnchor,
			afterEntries:   []T{},
			hasMoreBefore:  hasMore,
			nextSkipBefore: nextSkipBefore,
		}

	case CursorDirAfter:
		atCursor := make([]T, 0)
		strictlyAfter := make([]T, 0, len(afterCandidates))
		for _, item := range afterCandidates {
			t := getTs(item)
			if t.Before(anchorTs) {
				continue
			}
			if t.Equal(anchorTs) {
				atCursor = append(atCursor, item)
			} else {
				strictlyAfter = append(strictlyAfter, item)
			}
		}
		if skipAtCursor > 0 {
			if skipAtCursor >= len(atCursor) {
				atCursor = nil
			} else {
				atCursor = atCursor[skipAtCursor:]
			}
		}
		combined := make([]T, 0, len(atCursor)+len(strictlyAfter))
		combined = append(combined, atCursor...)
		combined = append(combined, strictlyAfter...)

		hasMore := afterHitLimit
		if len(combined) > afterCount {
			hasMore = true
			combined = combined[:afterCount]
		}
		nextSkipAfter := 0
		if len(combined) > 0 {
			newestTs := getTs(combined[len(combined)-1])
			if newestTs.Equal(anchorTs) {
				nextSkipAfter = skipAtCursor + len(combined)
			} else {
				nextSkipAfter = countTrailingSameTs(combined, newestTs, getTs)
			}
		}
		return stitchedContextResult[T]{
			entries:       combined,
			anchorIndex:   -1,
			beforeEntries: []T{},
			anchorEntry:   zeroAnchor,
			afterEntries:  combined,
			hasMoreAfter:  hasMore,
			nextSkipAfter: nextSkipAfter,
		}
	}

	// CursorDirNone：首屏围绕锚点同时切分前后上下文与锚点自身
	strictlyBefore := make([]T, 0, len(beforeCandidates))
	beforeSameTs := make([]T, 0)
	for _, item := range beforeCandidates {
		t := getTs(item)
		if t.After(anchorTs) {
			continue
		}
		if t.Equal(anchorTs) {
			beforeSameTs = append(beforeSameTs, item)
		} else {
			strictlyBefore = append(strictlyBefore, item)
		}
	}

	afterSameTs := make([]T, 0)
	strictlyAfter := make([]T, 0, len(afterCandidates))
	for _, item := range afterCandidates {
		t := getTs(item)
		if t.Before(anchorTs) {
			continue
		}
		if t.Equal(anchorTs) {
			afterSameTs = append(afterSameTs, item)
		} else {
			strictlyAfter = append(strictlyAfter, item)
		}
	}

	// 优先采用正序查询（afterCandidates）完整拿到的同时间戳组；若 before 拿到更多则采用 beforeSameTs
	sameTs := afterSameTs
	if len(beforeSameTs) > len(sameTs) {
		sameTs = beforeSameTs
	}

	anchorIdx := -1
	if len(sameTs) > 0 {
		targetOcc := anchorOccurrence
		if targetOcc < 0 {
			targetOcc = 0
		}
		if anchorMessage != "" {
			exactMatches := make([]int, 0, 2)
			for i, item := range sameTs {
				if getMsg(item) == anchorMessage {
					exactMatches = append(exactMatches, i)
				}
			}
			if len(exactMatches) > 0 {
				if targetOcc >= len(exactMatches) {
					anchorIdx = exactMatches[len(exactMatches)-1]
				} else {
					anchorIdx = exactMatches[targetOcc]
				}
			} else {
				trimmedTarget := strings.TrimSpace(anchorMessage)
				fuzzyMatches := make([]int, 0, 2)
				for i, item := range sameTs {
					msg := getMsg(item)
					if strings.TrimSpace(msg) == trimmedTarget || (trimmedTarget != "" && strings.Contains(msg, trimmedTarget)) {
						fuzzyMatches = append(fuzzyMatches, i)
					}
				}
				if len(fuzzyMatches) > 0 {
					if targetOcc >= len(fuzzyMatches) {
						anchorIdx = fuzzyMatches[len(fuzzyMatches)-1]
					} else {
						anchorIdx = fuzzyMatches[targetOcc]
					}
				}
			}
		} else if targetOcc < len(sameTs) {
			anchorIdx = targetOcc
		} else {
			anchorIdx = 0
		}
	}

	var (
		sameTsBefore       []T
		sameTsAfter        []T
		anchor             = fallbackAnchor
		effectiveAnchorIdx = -1
	)
	if anchorIdx >= 0 && anchorIdx < len(sameTs) {
		effectiveAnchorIdx = anchorIdx
		sameTsBefore = sameTs[:anchorIdx]
		anchor = sameTs[anchorIdx]
		sameTsAfter = sameTs[anchorIdx+1:]
	} else if len(sameTs) > 0 {
		// 未能精确匹配消息文本时取同纳秒首条作为锚点，其余归入 after，避免丢失同行日志
		effectiveAnchorIdx = 0
		anchor = sameTs[0]
		sameTsAfter = sameTs[1:]
	}

	allBefore := make([]T, 0, len(strictlyBefore)+len(sameTsBefore))
	allBefore = append(allBefore, strictlyBefore...)
	allBefore = append(allBefore, sameTsBefore...)

	hasMoreBefore := beforeHitLimit
	if len(allBefore) > beforeCount {
		hasMoreBefore = true
		allBefore = allBefore[len(allBefore)-beforeCount:]
	}

	allAfter := make([]T, 0, len(sameTsAfter)+len(strictlyAfter))
	allAfter = append(allAfter, sameTsAfter...)
	allAfter = append(allAfter, strictlyAfter...)

	hasMoreAfter := afterHitLimit
	if len(allAfter) > afterCount {
		hasMoreAfter = true
		allAfter = allAfter[:afterCount]
	}

	entries := make([]T, 0, len(allBefore)+1+len(allAfter))
	entries = append(entries, allBefore...)
	anchorIndex := len(entries)
	entries = append(entries, anchor)
	entries = append(entries, allAfter...)

	nextSkipBefore := 0
	oldestTs := getTs(entries[0])
	if oldestTs.Equal(anchorTs) {
		if effectiveAnchorIdx >= 0 {
			startIdx := effectiveAnchorIdx - len(allBefore)
			nextSkipBefore = len(sameTs) - startIdx
		}
	} else {
		nextSkipBefore = countLeadingSameTs(entries, oldestTs, getTs)
	}

	nextSkipAfter := 0
	newestTs := getTs(entries[len(entries)-1])
	if newestTs.Equal(anchorTs) {
		if effectiveAnchorIdx >= 0 {
			endIdx := effectiveAnchorIdx + len(allAfter)
			nextSkipAfter = endIdx + 1
		}
	} else {
		nextSkipAfter = countTrailingSameTs(entries, newestTs, getTs)
	}

	return stitchedContextResult[T]{
		entries:        entries,
		anchorIndex:    anchorIndex,
		beforeEntries:  allBefore,
		anchorEntry:    anchor,
		afterEntries:   allAfter,
		hasMoreBefore:  hasMoreBefore,
		hasMoreAfter:   hasMoreAfter,
		nextSkipBefore: nextSkipBefore,
		nextSkipAfter:  nextSkipAfter,
	}
}

func clampContextCount(n, def int) int {
	if n < 0 {
		return 0
	}
	if n == 0 {
		return def
	}
	if n > maxContextLines {
		return maxContextLines
	}
	return n
}
