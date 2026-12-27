package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	LogTailTypeStatus    = "status"
	LogTailTypeEntries   = "entries"
	LogTailTypeHeartbeat = "heartbeat"
	LogTailTypeError     = "error"

	LogTailModeK8sPod       = "k8s_pod"
	LogTailModeVLogTail     = "vlog_tail"
	LogTailModeLokiTail     = "loki_tail"
	LogTailModePollFallback = "poll_fallback"

	tailDefaultLines = 100
	tailMaxLines     = 500
	tailBatchSize    = 50
	tailPollDedupCap = 2048
)

var (
	tailBatchWindow       = 200 * time.Millisecond
	tailHeartbeatInterval = 15 * time.Second
	tailPollInterval      = 2 * time.Second
	tailK8sGetTimeout     = 5 * time.Second
	tailWSDialTimeout     = 5 * time.Second
)

// UnifiedTailRequest 统一实时日志流（Live Tail）订阅参数。
type UnifiedTailRequest struct {
	Query     string `json:"q" form:"q"`
	TailLines int    `json:"tail_lines" form:"tail_lines"`
}

// LogTailFrame Live Tail WebSocket 推送的统一事件帧。
type LogTailFrame struct {
	Type    string             `json:"type"`
	Mode    string             `json:"mode,omitempty"`
	Entries []*UnifiedLogEntry `json:"entries,omitempty"`
	Message string             `json:"message,omitempty"`
	TS      string             `json:"ts,omitempty"`
}

func nowTailTS() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// StreamTail 启动跨源/跨后端的统一实时日志流：
// 单 Pod K8s 快路径直连 Kubelet -> VictoriaLogs /select/logsql/tail -> Loki /loki/api/v1/tail WS（失败或混合源降级 2s 轮询）。
func (s *LogUnifiedService) StreamTail(ctx context.Context, cluster, rawQuery string, tailLines int, emit func(LogTailFrame) error) error {
	if s == nil || s.resolver == nil || emit == nil {
		return fmt.Errorf("统一日志实时流参数或服务未就绪")
	}
	parsed, err := ParseUnifiedLogDSL(rawQuery, nil, nil)
	if err != nil {
		return err
	}
	tailLines = clampLimit(tailLines, tailDefaultLines, tailMaxLines)
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))

	var emitMu sync.Mutex
	safeEmit := func(f LogTailFrame) error { emitMu.Lock(); defer emitMu.Unlock(); return emit(f) }
	logger.Debug("StreamTail start cluster=%s tail_lines=%d", normCluster, tailLines)

	if isEligibleK8sPodTailFastPath(parsed) {
		if handled, podErr := s.tryStreamK8sPodTail(ctx, normCluster, parsed, tailLines, safeEmit); handled {
			return podErr
		}
	}

	backend, err := s.resolver.ResolveForCluster(ctx, normCluster)
	if err != nil {
		if ctx.Err() == nil {
			_ = safeEmit(LogTailFrame{Type: LogTailTypeError, Message: err.Error(), TS: nowTailTS()})
		}
		return err
	}

	incK8s, incMW := parsed.IncludesKubernetes(), parsed.IncludesMiddleware()
	if !incK8s && !incMW {
		return safeEmit(LogTailFrame{Type: LogTailTypeStatus, Mode: LogTailModePollFallback, Message: "当前筛选条件排除了全部日志来源", TS: nowTailTS()})
	}

	switch b := backend.(type) {
	case *VLogClient:
		logsQL, qErr := parsed.BuildUnifiedVLogLogsQL()
		if qErr != nil {
			return qErr
		}
		return streamVLogTail(ctx, b, logsQL, safeEmit)
	case *LokiClient:
		if !incK8s && incMW {
			if s.mwVLog == nil {
				err := fmt.Errorf("当前集群未配置中间件 VictoriaLogs 后端")
				_ = safeEmit(LogTailFrame{Type: LogTailTypeError, Message: err.Error(), TS: nowTailTS()})
				return err
			}
			mwQL, mErr := parsed.BuildMiddlewareLogsQL()
			if mErr != nil {
				return mErr
			}
			return streamVLogTail(ctx, s.mwVLog, mwQL, safeEmit)
		}
		if incK8s && incMW && s.mwVLog != nil {
			return s.streamPollFallback(ctx, normCluster, rawQuery, tailLines, "当前为 Loki + 中间件双源混合流，已启用 2s 受控增量轮询", safeEmit)
		}
		return s.streamLokiTailOrFallback(ctx, normCluster, rawQuery, parsed, b, tailLines, safeEmit)
	default:
		return fmt.Errorf("不支持的日志后端类型 %T", backend)
	}
}

// ===== Mode 1: 单 K8s Pod 直连快路径 =====

func isEligibleK8sPodTailFastPath(parsed *UnifiedParsedQuery) bool {
	return parsed != nil && parsed.IncludesKubernetes() && !parsed.IncludesMiddleware() &&
		len(parsed.Facets["ns"]) == 1 && len(parsed.Facets["pod"]) == 1 && len(parsed.Facets["container"]) <= 1 &&
		len(parsed.ExcludedFacets["ns"]) == 0 && len(parsed.ExcludedFacets["pod"]) == 0 &&
		len(parsed.Facets["stream"]) == 0 && len(parsed.ExcludedFacets["stream"]) == 0
}

func (s *LogUnifiedService) resolveTailK8sClient(cluster string) kubernetes.Interface {
	var client kubernetes.Interface
	if s != nil && s.resolver != nil && s.resolver.getClient != nil {
		client, _ = s.resolver.getClient(cluster)
	}
	if client == nil {
		client, _ = K8s.GetClient(cluster)
	}
	if cs, ok := client.(*kubernetes.Clientset); ok && (cs == nil || cs.CoreV1().RESTClient() == nil) {
		return nil
	}
	return client
}

func resolveSinglePodTailContainer(pod *corev1.Pod, requested []string) (string, bool) {
	if pod == nil {
		return "", false
	}
	if len(requested) == 1 {
		return requested[0], true
	}
	if rc := PodRuntimeContainerSpecs(pod); len(rc) == 1 {
		return rc[0].Name, true
	} else if len(rc) == 0 && len(pod.Spec.InitContainers) == 1 {
		return pod.Spec.InitContainers[0].Name, true
	}
	return "", false
}

func (s *LogUnifiedService) tryStreamK8sPodTail(
	ctx context.Context, cluster string, parsed *UnifiedParsedQuery, tailLines int, emit func(LogTailFrame) error,
) (bool, error) {
	kc := s.resolveTailK8sClient(cluster)
	if kc == nil {
		return false, nil
	}
	ns, podName := parsed.Facets["ns"][0], parsed.Facets["pod"][0]
	getCtx, cancelGet := context.WithTimeout(ctx, tailK8sGetTimeout)
	podObj, err := kc.CoreV1().Pods(ns).Get(getCtx, podName, metav1.GetOptions{})
	cancelGet()
	if err != nil || podObj == nil {
		return false, nil
	}
	containerName, ok := resolveSinglePodTailContainer(podObj, parsed.Facets["container"])
	if !ok || containerName == "" || slices.Contains(parsed.ExcludedFacets["container"], containerName) {
		return false, nil
	}
	matcher, err := compileTailDSLMatcher(parsed)
	if err != nil {
		return false, nil
	}

	tailCtx, cancelTail := context.WithCancel(ctx)
	tail64 := int64(tailLines)
	stream, err := kc.CoreV1().Pods(ns).GetLogs(podName, &corev1.PodLogOptions{
		Container: containerName, Follow: true, TailLines: &tail64, Timestamps: true,
	}).Stream(tailCtx)
	if err != nil {
		cancelTail()
		return false, nil
	}
	if err := emit(LogTailFrame{Type: LogTailTypeStatus, Mode: LogTailModeK8sPod, TS: nowTailTS()}); err != nil {
		cancelTail()
		_ = stream.Close()
		return true, err
	}

	podSvc := firstNonEmptyString(podObj.Labels["app"], podObj.Labels["app.kubernetes.io/name"], podObj.Labels["k8s-app"])
	podTarget := formatUnifiedTarget(LogSourceKubernetes, ns, podName, containerName, "", podObj.Spec.NodeName, podSvc)

	return true, runStreamWithBatcher(tailCtx, cancelTail, func() { _ = stream.Close() }, func(push func(*UnifiedLogEntry) bool) error {
		return scanStreamLines(tailCtx, stream, func(line string) (*UnifiedLogEntry, bool) {
			ts, msg := time.Now().UTC(), line
			if tsStr, rest, found := strings.Cut(line, " "); found {
				if parsedTS, pErr := time.Parse(time.RFC3339Nano, tsStr); pErr == nil {
					ts, msg = parsedTS.UTC(), rest
				}
			}
			fields, traceID := ExtractStructuredFields(podObj.Labels, msg)
			e := &UnifiedLogEntry{Timestamp: ts, Status: InferLogStatus(msg, "", fields), Source: LogSourceKubernetes, Service: podSvc, Host: podObj.Spec.NodeName, Target: podTarget, Namespace: ns, Pod: podName, Container: containerName, Message: msg, Fields: fields, TraceID: traceID}
			return e, matcher.match(e)
		}, push)
	}, emit)
}

func scanStreamLines(ctx context.Context, r io.Reader, parseLine func(string) (*UnifiedLogEntry, bool), push func(*UnifiedLogEntry) bool) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		if e, ok := parseLine(scanner.Text()); ok && !push(e) {
			return nil
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// ===== Mode 2: VictoriaLogs /select/logsql/tail =====

func streamVLogTail(ctx context.Context, vc *VLogClient, logsQL string, emit func(LogTailFrame) error) error {
	tailCtx, cancelTail := context.WithCancel(ctx)
	rc, err := vc.OpenTailStream(tailCtx, logsQL)
	if err != nil {
		cancelTail()
		if ctx.Err() == nil {
			_ = emit(LogTailFrame{Type: LogTailTypeError, Message: err.Error(), TS: nowTailTS()})
		}
		return err
	}
	if err := emit(LogTailFrame{Type: LogTailTypeStatus, Mode: LogTailModeVLogTail, TS: nowTailTS()}); err != nil {
		cancelTail()
		_ = rc.Close()
		return err
	}
	return runStreamWithBatcher(tailCtx, cancelTail, func() { _ = rc.Close() }, func(push func(*UnifiedLogEntry) bool) error {
		return scanStreamLines(tailCtx, rc, func(line string) (*UnifiedLogEntry, bool) {
			if t := strings.TrimSpace(line); t != "" {
				return ParseVLogUnifiedLine(t)
			}
			return nil, false
		}, push)
	}, emit)
}

// ===== Mode 3: Loki /loki/api/v1/tail WS -> Controlled Polling Fallback =====

func dialLokiTailWS(ctx context.Context, lc *LokiClient, logql string, tailLines int) (*websocket.Conn, error) {
	u, err := url.Parse(strings.TrimSpace(lc.Endpoint()))
	if err != nil {
		return nil, err
	}
	u.Scheme = map[bool]string{true: "wss", false: "ws"}[strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "wss")]
	u.Path = strings.TrimSuffix(u.Path, "/") + "/loki/api/v1/tail"
	u.RawQuery = url.Values{"query": {logql}, "start": {strconv.FormatInt(time.Now().UTC().Add(-2*time.Minute).UnixNano(), 10)}, "limit": {strconv.Itoa(tailLines)}}.Encode()

	hdr := http.Header{}
	if hk, hv := lc.TenantHeader(); hk != "" && hv != "" {
		hdr.Set(hk, hv)
	}
	var tlsCfg *tls.Config
	if lc.httpClient != nil {
		if tr, ok := lc.httpClient.Transport.(*http.Transport); ok && tr != nil {
			tlsCfg = tr.TLSClientConfig
		}
	}
	dialer := websocket.Dialer{HandshakeTimeout: tailWSDialTimeout, Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsCfg}
	conn, resp, err := dialer.DialContext(ctx, u.String(), hdr)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	return conn, err
}

func (s *LogUnifiedService) streamLokiTailOrFallback(
	ctx context.Context, cluster, rawQuery string, parsed *UnifiedParsedQuery, lc *LokiClient, tailLines int, emit func(LogTailFrame) error,
) error {
	logql, err := parsed.BuildK8sLogQL()
	if err != nil {
		return err
	}
	conn, dialErr := dialLokiTailWS(ctx, lc, logql, tailLines)
	if dialErr != nil {
		logger.Debug("Loki tail WS 不可用，降级受控轮询: %v", dialErr)
		return s.streamPollFallback(ctx, cluster, rawQuery, tailLines, "Loki 原生实时流不可用，已降级为 2s 受控增量轮询", emit)
	}
	tailCtx, cancelTail := context.WithCancel(ctx)
	if err := emit(LogTailFrame{Type: LogTailTypeStatus, Mode: LogTailModeLokiTail, TS: nowTailTS()}); err != nil {
		cancelTail()
		_ = conn.Close()
		return err
	}
	return runStreamWithBatcher(tailCtx, cancelTail, func() { _ = conn.Close() }, func(push func(*UnifiedLogEntry) bool) error {
		for {
			_, payload, rErr := conn.ReadMessage()
			if rErr != nil {
				if tailCtx.Err() != nil || errors.Is(rErr, io.EOF) || websocket.IsCloseError(rErr, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
					return nil
				}
				return rErr
			}
			var msg struct {
				Streams []struct {
					Stream map[string]string `json:"stream"`
					Values [][]string        `json:"values"`
				} `json:"streams"`
			}
			if json.Unmarshal(payload, &msg) != nil || len(msg.Streams) == 0 {
				continue
			}
			var lResp LokiQueryResponse
			lResp.Status, lResp.Data.ResultType, lResp.Data.Result = "success", "streams", msg.Streams
			entries := lc.parseUnifiedLokiEntries(&lResp)
			sort.SliceStable(entries, func(i, j int) bool { return entries[i].Timestamp.Before(entries[j].Timestamp) })
			for _, e := range entries {
				if !push(e) {
					return nil
				}
			}
		}
	}, emit)
}

func (s *LogUnifiedService) streamPollFallback(
	ctx context.Context, cluster, rawQuery string, tailLines int, reason string, emit func(LogTailFrame) error,
) error {
	if err := emit(LogTailFrame{Type: LogTailTypeStatus, Mode: LogTailModePollFallback, Message: reason, TS: nowTailTS()}); err != nil {
		return err
	}
	ring, seen := make([]string, 0, tailPollDedupCap), make(map[string]struct{}, tailPollDedupCap)
	var maxTS time.Time
	lastActivity, pollLimit := time.Now(), max(tailLines, 200)
	ticker := time.NewTicker(tailPollInterval)
	defer ticker.Stop()

	for isFirst := true; ; isFirst = false {
		now := time.Now().UTC()
		start := now.Add(-30 * time.Second)
		if !isFirst && !maxTS.IsZero() {
			start = maxTS.Add(-time.Second)
		}
		resp, err := s.Query(ctx, cluster, UnifiedQueryRequest{Query: rawQuery, Start: start, End: now, Limit: pollLimit})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if eErr := emit(LogTailFrame{Type: LogTailTypeError, Message: err.Error(), TS: nowTailTS()}); eErr != nil {
				return eErr
			}
		} else {
			entries := resp.Entries
			sort.SliceStable(entries, func(i, j int) bool { return entries[i].Timestamp.Before(entries[j].Timestamp) })
			if isFirst && len(entries) > tailLines {
				entries = entries[len(entries)-tailLines:]
			}
			fresh := make([]*UnifiedLogEntry, 0, len(entries))
			for _, e := range entries {
				if e == nil {
					continue
				}
				if e.Timestamp.After(maxTS) {
					maxTS = e.Timestamp
				}
				key := fmt.Sprintf("%d|%s|%s|%s", e.Timestamp.UnixNano(), e.Source, e.Target, e.Message)
				if _, ok := seen[key]; ok {
					continue
				}
				if len(ring) >= tailPollDedupCap {
					delete(seen, ring[0])
					ring = ring[1:]
				}
				ring, seen[key] = append(ring, key), struct{}{}
				fresh = append(fresh, e)
			}
			if len(fresh) > 0 {
				lastActivity = time.Now()
				if eErr := emit(LogTailFrame{Type: LogTailTypeEntries, Entries: fresh, TS: nowTailTS()}); eErr != nil {
					return eErr
				}
			} else {
				if maxTS.IsZero() {
					maxTS = now
				}
				if time.Since(lastActivity) >= tailHeartbeatInterval {
					lastActivity = time.Now()
					if eErr := emit(LogTailFrame{Type: LogTailTypeHeartbeat, TS: nowTailTS()}); eErr != nil {
						return eErr
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// ===== 共享微批聚合、心跳与无泄漏流调度 =====

func runStreamWithBatcher(
	ctx context.Context, cancelStream context.CancelFunc, closeStream func(),
	readLoop func(push func(*UnifiedLogEntry) bool) error, emit func(LogTailFrame) error,
) error {
	var closeOnceMu sync.Once
	closeOnce := func() { closeOnceMu.Do(closeStream) }
	entryCh, readErrCh := make(chan *UnifiedLogEntry, 128), make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-ctx.Done(); closeOnce() }()
	go func() {
		defer wg.Done()
		defer close(entryCh)
		readErrCh <- readLoop(func(e *UnifiedLogEntry) bool {
			if e == nil {
				return true
			}
			select {
			case entryCh <- e:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	defer func() { cancelStream(); closeOnce(); wg.Wait() }()

	flushTimer := time.NewTimer(tailBatchWindow)
	if !flushTimer.Stop() {
		select {
		case <-flushTimer.C:
		default:
		}
	}
	defer flushTimer.Stop()
	hbTicker := time.NewTicker(tailHeartbeatInterval)
	defer hbTicker.Stop()

	var buf []*UnifiedLogEntry
	timerActive, lastActivity := false, time.Now()
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		batch := buf
		buf, lastActivity = nil, time.Now()
		return emit(LogTailFrame{Type: LogTailTypeEntries, Entries: batch, TS: nowTailTS()})
	}

	for {
		var flushCh <-chan time.Time
		if timerActive {
			flushCh = flushTimer.C
		}
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-entryCh:
			if !ok {
				if err := flush(); err != nil {
					return err
				}
				if readErr := <-readErrCh; readErr != nil && ctx.Err() == nil {
					_ = emit(LogTailFrame{Type: LogTailTypeError, Message: readErr.Error(), TS: nowTailTS()})
					return readErr
				}
				return nil
			}
			buf = append(buf, e)
			if len(buf) >= tailBatchSize {
				if timerActive && !flushTimer.Stop() {
					select {
					case <-flushTimer.C:
					default:
					}
				}
				timerActive = false
				if err := flush(); err != nil {
					return err
				}
			} else if !timerActive {
				flushTimer.Reset(tailBatchWindow)
				timerActive = true
			}
		case <-flushCh:
			timerActive = false
			if err := flush(); err != nil {
				return err
			}
		case <-hbTicker.C:
			if len(buf) == 0 && time.Since(lastActivity) >= tailHeartbeatInterval {
				lastActivity = time.Now()
				if err := emit(LogTailFrame{Type: LogTailTypeHeartbeat, TS: nowTailTS()}); err != nil {
					return err
				}
			}
		}
	}
}

// ===== Go 内存侧 DSL 行匹配器（供单 Pod K8s 快路径复用） =====

type tailDSLMatcher struct {
	parsed                             *UnifiedParsedQuery
	svcRegexes, attrRegexes, kwRegexes map[string]*regexp.Regexp
	exclRegexes                        []*regexp.Regexp
}

func compileTailDSLMatcher(parsed *UnifiedParsedQuery) (*tailDSLMatcher, error) {
	m := &tailDSLMatcher{parsed: parsed, svcRegexes: map[string]*regexp.Regexp{}, attrRegexes: map[string]*regexp.Regexp{}, kwRegexes: map[string]*regexp.Regexp{}}
	if parsed == nil {
		return m, nil
	}
	compilePattern := func(dst map[string]*regexp.Regexp, key, pat string) {
		if dst[key] == nil {
			if re, err := regexp.Compile(pat); err == nil {
				dst[key] = re
			}
		}
	}
	for _, list := range [][]string{parsed.Facets["service"], parsed.ExcludedFacets["service"]} {
		for _, svc := range list {
			compilePattern(m.svcRegexes, svc, BuildK8sAppPodNameRegex(svc))
		}
	}
	for _, attrMap := range []map[string][]string{parsed.Attrs, parsed.ExcludedAttrs} {
		for k, vals := range attrMap {
			for _, v := range vals {
				compilePattern(m.attrRegexes, k+"\x00"+v, buildAttrRegex(k, v))
			}
		}
	}
	for _, raw := range parsed.ExcludedRegexes {
		re, err := regexp.Compile(raw)
		if err != nil {
			return nil, err
		}
		m.exclRegexes = append(m.exclRegexes, re)
	}
	var compileKW func(*KeywordExprNode) error
	compileKW = func(n *KeywordExprNode) error {
		if n == nil {
			return nil
		}
		if n.Type == "term" && (n.MatchMode == MatchRegex || n.MatchMode == MatchPhrase) {
			if key := fmt.Sprintf("%s|%v|%s", n.MatchMode, n.CaseSensitive, n.Value); m.kwRegexes[key] == nil {
				re, err := regexp.Compile(termScopedRegex(*n))
				if err != nil {
					return err
				}
				m.kwRegexes[key] = re
			}
		}
		for i := range n.Children {
			if err := compileKW(&n.Children[i]); err != nil {
				return err
			}
		}
		return nil
	}
	return m, compileKW(parsed.KeywordExpr)
}

func (m *tailDSLMatcher) match(e *UnifiedLogEntry) bool {
	p := m.parsed
	if p == nil || e == nil {
		return true
	}
	for _, d := range []struct{ k, v string }{{"status", e.Status}, {"host", e.Host}} {
		if (len(p.Facets[d.k]) > 0 && !slices.Contains(p.Facets[d.k], d.v)) || slices.Contains(p.ExcludedFacets[d.k], d.v) {
			return false
		}
	}
	matchSvc := func(s string) bool { return e.Service == s || (m.svcRegexes[s] != nil && m.svcRegexes[s].MatchString(e.Pod)) }
	matchTrace := func(t string) bool { return strings.EqualFold(e.TraceID, t) || strings.Contains(strings.ToLower(e.Message), strings.ToLower(t)) }
	if (len(p.Facets["service"]) > 0 && !slices.ContainsFunc(p.Facets["service"], matchSvc)) || slices.ContainsFunc(p.ExcludedFacets["service"], matchSvc) ||
		(len(p.Facets["trace_id"]) > 0 && !slices.ContainsFunc(p.Facets["trace_id"], matchTrace)) || slices.ContainsFunc(p.ExcludedFacets["trace_id"], matchTrace) {
		return false
	}
	matchAttr := func(k, v string) bool {
		return (e.Fields != nil && strings.EqualFold(e.Fields[k], v)) || (m.attrRegexes[k+"\x00"+v] != nil && m.attrRegexes[k+"\x00"+v].MatchString(e.Message))
	}
	for k, vals := range p.Attrs {
		if !slices.ContainsFunc(vals, func(v string) bool { return matchAttr(k, v) }) {
			return false
		}
	}
	for k, vals := range p.ExcludedAttrs {
		if slices.ContainsFunc(vals, func(v string) bool { return matchAttr(k, v) }) {
			return false
		}
	}
	if p.KeywordExpr != nil && !m.matchKeywordNode(p.KeywordExpr, e.Message) {
		return false
	}
	lowerMsg := strings.ToLower(e.Message)
	return !slices.ContainsFunc(p.Excludes, func(ex string) bool { return strings.Contains(lowerMsg, strings.ToLower(ex)) }) &&
		!slices.ContainsFunc(m.exclRegexes, func(re *regexp.Regexp) bool { return re.MatchString(e.Message) })
}

func (m *tailDSLMatcher) matchKeywordNode(n *KeywordExprNode, msg string) bool {
	if n == nil {
		return true
	}
	if n.Type == "term" {
		if n.MatchMode == MatchRegex || n.MatchMode == MatchPhrase {
			if re := m.kwRegexes[fmt.Sprintf("%s|%v|%s", n.MatchMode, n.CaseSensitive, n.Value)]; re != nil {
				return re.MatchString(msg)
			}
		}
		if n.CaseSensitive {
			return strings.Contains(msg, n.Value)
		}
		return strings.Contains(strings.ToLower(msg), strings.ToLower(n.Value))
	}
	if n.Op == "or" {
		return slices.ContainsFunc(n.Children, func(ch KeywordExprNode) bool { return m.matchKeywordNode(&ch, msg) })
	}
	return !slices.ContainsFunc(n.Children, func(ch KeywordExprNode) bool { return !m.matchKeywordNode(&ch, msg) })
}
