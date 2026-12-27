package service

import (
	"math"
	"sort"
	"strings"
)

func normalizeAllowedNSSet(allowedNS map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(allowedNS))
	for k := range allowedNS {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

func isNSInAllowedSet(ns string, allowed map[string]struct{}) bool {
	trimmed := strings.TrimSpace(ns)
	if trimmed == "" || len(allowed) == 0 {
		return false
	}
	_, ok := allowed[trimmed]
	return ok
}

func traceSpanNamespaceAllowed(sp CorootTraceSpan, allowed map[string]struct{}) bool {
	if len(allowed) == 0 {
		return false
	}
	candidates := make([]string, 0, 3)
	if ns := strings.TrimSpace(sp.K8sNamespace); ns != "" {
		candidates = append(candidates, ns)
	}
	if sp.KubeaRef != nil {
		if ns := strings.TrimSpace(sp.KubeaRef.Namespace); ns != "" {
			candidates = append(candidates, ns)
		}
	}
	if len(sp.ResourceAttrs) > 0 {
		if ns := strings.TrimSpace(sp.ResourceAttrs["k8s.namespace.name"]); ns != "" {
			candidates = append(candidates, ns)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	for _, ns := range candidates {
		if !isNSInAllowedSet(ns, allowed) {
			return false
		}
	}
	return true
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	cp := make(map[string]string, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

// FilterTraceDetailByNamespaces 按允许命名空间严格裁剪单条调用链瀑布树：
// 仅保留归属命名空间在 allowedNS 内的 Span（彻底剥离跨命名空间 Span 及其属性/事件/资源标签），
// 重连父子树深度与服务统计摘要；若无任何 Span 留存则返回 false。
func FilterTraceDetailByNamespaces(data *CorootTraceDetailResponse, allowedNS map[string]struct{}) (*CorootTraceDetailResponse, bool) {
	if data == nil {
		return nil, false
	}
	allowed := normalizeAllowedNSSet(allowedNS)
	if len(allowed) == 0 {
		return nil, false
	}

	keptPtrs := make([]*CorootTraceSpan, 0, len(data.Spans))
	keptByID := make(map[string]*CorootTraceSpan, len(data.Spans))
	for _, sp := range data.Spans {
		if !traceSpanNamespaceAllowed(sp, allowed) {
			continue
		}
		cp := sp
		cp.Attributes = cloneStringMap(sp.Attributes)
		if sp.ResourceAttrs != nil {
			cp.ResourceAttrs = cloneStringMap(sp.ResourceAttrs)
		}
		if len(sp.Events) > 0 {
			cp.Events = make([]CorootSpanEvent, len(sp.Events))
			for i, ev := range sp.Events {
				ev.Attributes = cloneStringMap(ev.Attributes)
				cp.Events[i] = ev
			}
		} else {
			cp.Events = []CorootSpanEvent{}
		}
		if sp.KubeaRef != nil {
			refCopy := *sp.KubeaRef
			cp.KubeaRef = &refCopy
		}
		cp.ChildIDs = []string{}
		cp.OnCriticalPath = false
		cp.IsLeafError = false
		keptPtrs = append(keptPtrs, &cp)
		if cp.ID != "" {
			keptByID[cp.ID] = &cp
		}
	}
	if len(keptPtrs) == 0 {
		return nil, false
	}

	childrenMap := make(map[string][]string, len(keptPtrs))
	var roots []*CorootTraceSpan
	for _, sp := range keptPtrs {
		if sp.ParentID != "" && sp.ParentID != sp.ID {
			if _, ok := keptByID[sp.ParentID]; ok {
				childrenMap[sp.ParentID] = append(childrenMap[sp.ParentID], sp.ID)
				continue
			}
		}
		sp.ParentID = ""
		roots = append(roots, sp)
	}

	minStartOffset := keptPtrs[0].StartOffsetMs
	maxEndOffset := keptPtrs[0].StartOffsetMs + keptPtrs[0].DurationMs
	minTimestampMs := keptPtrs[0].TimestampMs
	for _, sp := range keptPtrs[1:] {
		if sp.StartOffsetMs < minStartOffset {
			minStartOffset = sp.StartOffsetMs
		}
		if end := sp.StartOffsetMs + sp.DurationMs; end > maxEndOffset {
			maxEndOffset = end
		}
		if sp.TimestampMs > 0 && (minTimestampMs == 0 || sp.TimestampMs < minTimestampMs) {
			minTimestampMs = sp.TimestampMs
		}
	}
	for _, sp := range keptPtrs {
		sp.StartOffsetMs = round3(math.Max(0, sp.StartOffsetMs-minStartOffset))
		cids := childrenMap[sp.ID]
		if len(cids) > 0 {
			sort.Slice(cids, func(i, j int) bool {
				return keptByID[cids[i]].StartOffsetMs < keptByID[cids[j]].StartOffsetMs
			})
			sp.ChildIDs = cids
		}
	}

	var hasErrorDescendant func(id string, visited map[string]bool) bool
	hasErrorDescendant = func(id string, visited map[string]bool) bool {
		if visited[id] {
			return false
		}
		visited[id] = true
		for _, cid := range childrenMap[id] {
			ch := keptByID[cid]
			if ch != nil && (ch.Error || hasErrorDescendant(cid, visited)) {
				return true
			}
		}
		return false
	}
	for _, sp := range keptPtrs {
		if sp.Error && !hasErrorDescendant(sp.ID, map[string]bool{}) {
			sp.IsLeafError = true
		}
	}

	ordered := make([]CorootTraceSpan, 0, len(keptPtrs))
	visitedDFS := make(map[string]bool, len(keptPtrs))
	var dfs func(sp *CorootTraceSpan, depth int)
	dfs = func(sp *CorootTraceSpan, depth int) {
		if sp == nil {
			return
		}
		if sp.ID != "" {
			if visitedDFS[sp.ID] {
				return
			}
			visitedDFS[sp.ID] = true
		}
		sp.Depth = depth
		ordered = append(ordered, *sp)
		for _, cid := range sp.ChildIDs {
			dfs(keptByID[cid], depth+1)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].StartOffsetMs < roots[j].StartOffsetMs })
	for _, r := range roots {
		dfs(r, 0)
	}
	for _, sp := range keptPtrs {
		if sp.ID == "" || !visitedDFS[sp.ID] {
			dfs(sp, 0)
		}
	}

	svcStatMap := make(map[string]*CorootTraceServiceStat)
	errCount := 0
	for _, sp := range ordered {
		if sp.Error {
			errCount++
		}
		st := svcStatMap[sp.Service]
		if st == nil {
			st = &CorootTraceServiceStat{
				Name:       sp.Service,
				ColorIndex: sp.ServiceColorIndex,
			}
			svcStatMap[sp.Service] = st
		}
		st.SpanCount++
		if sp.Error {
			st.ErrorCount++
		}
		st.SelfDurationMs = round2(st.SelfDurationMs + sp.SelfDurationMs)
	}
	svcList := make([]CorootTraceServiceStat, 0, len(svcStatMap))
	for _, st := range svcStatMap {
		svcList = append(svcList, *st)
	}
	sort.Slice(svcList, func(i, j int) bool { return svcList[i].SelfDurationMs > svcList[j].SelfDurationMs })

	out := *data
	out.RootService = ordered[0].Service
	out.RootSpanName = ordered[0].Name
	if minTimestampMs > 0 {
		out.StartedAtMs = minTimestampMs
	}
	out.TotalDurationMs = round2(math.Max(0, maxEndOffset-minStartOffset))
	out.SpanCount = len(ordered)
	out.ServiceCount = len(svcList)
	out.ErrorCount = errCount
	out.Services = svcList
	out.Spans = ordered
	return &out, true
}

func apmMapNodeNamespace(nd CorootMapNode) string {
	if ns := strings.TrimSpace(nd.Namespace); ns != "" {
		return ns
	}
	if nd.KubeaRef != nil {
		return strings.TrimSpace(nd.KubeaRef.Namespace)
	}
	return ""
}

// FilterApmApplicationDetailByNamespaces 裁剪单应用详情中跨命名空间的上游/下游拓扑节点、关联边与诊断表格对端引用。
func FilterApmApplicationDetailByNamespaces(data *CorootAppDetailResponse, allowedNS map[string]struct{}) {
	if data == nil {
		return
	}
	allowed := normalizeAllowedNSSet(allowedNS)
	keptNodes := make([]CorootMapNode, 0, len(data.Nodes))
	keptIDs := make(map[string]bool, len(data.Nodes))
	for _, nd := range data.Nodes {
		if !isNSInAllowedSet(apmMapNodeNamespace(nd), allowed) {
			continue
		}
		keptNodes = append(keptNodes, nd)
		keptIDs[nd.ID] = true
	}
	keptEdges := make([]CorootMapEdge, 0, len(data.Edges))
	for _, ed := range data.Edges {
		if keptIDs[ed.Source] && keptIDs[ed.Target] {
			keptEdges = append(keptEdges, ed)
		}
	}
	data.Nodes = keptNodes
	data.Edges = keptEdges

	for ri := range data.Reports {
		for wi := range data.Reports[ri].Widgets {
			tbl := data.Reports[ri].Widgets[wi].Table
			if tbl == nil || len(tbl.Rows) == 0 {
				continue
			}
			keptRows := make([]CorootTableRow, 0, len(tbl.Rows))
			for _, row := range tbl.Rows {
				rowAllowed := true
				for _, cell := range row.Cells {
					if appID := strings.TrimSpace(cell.AppID); appID != "" {
						parts := strings.Split(appID, ":")
						if len(parts) >= 2 && !isNSInAllowedSet(parts[1], allowed) {
							rowAllowed = false
							break
						}
					}
				}
				if rowAllowed {
					keptRows = append(keptRows, row)
				}
			}
			tbl.Rows = keptRows
		}
	}
}

func extractNamespaceFromContainerID(cid string) string {
	trimmed := strings.TrimSpace(cid)
	parts := strings.Split(trimmed, "/")
	if len(parts) >= 4 && parts[1] == "k8s" {
		return strings.TrimSpace(parts[2])
	}
	return ""
}

func isForeignScopedServiceLabel(svc string, allowed map[string]struct{}) bool {
	trimmed := strings.TrimSpace(svc)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "/k8s/") || strings.HasPrefix(trimmed, "/k8s-cronjob/") {
		parts := strings.Split(trimmed, "/")
		if len(parts) >= 4 && parts[2] != "" && !isNSInAllowedSet(parts[2], allowed) {
			return true
		}
		return false
	}
	if idx := strings.IndexByte(trimmed, '/'); idx > 0 {
		prefix := trimmed[:idx]
		if !strings.ContainsAny(prefix, " \t.:") && !isNSInAllowedSet(prefix, allowed) {
			return true
		}
	}
	return false
}

// FilterApmTracingByNamespaces 严格按允许命名空间过滤单应用 Tracing 列表与服务/属性字段，
// 丢弃归属非授权命名空间的条目并清洗跨命名空间服务与容器标签。
func FilterApmTracingByNamespaces(data *CorootAppTracingResponse, appNS string, allowedNS map[string]struct{}) {
	if data == nil {
		return
	}
	allowed := normalizeAllowedNSSet(allowedNS)
	_ = appNS
	origLen := len(data.Items)
	keptItems := make([]CorootTraceListItem, 0, origLen)

	for _, item := range data.Items {
		itemNS := strings.TrimSpace(item.K8sNamespace)
		attrNS := ""
		cidNS := ""
		if len(item.Attributes) > 0 {
			attrNS = strings.TrimSpace(item.Attributes["k8s.namespace.name"])
			cidNS = extractNamespaceFromContainerID(item.Attributes["container.id"])
		}
		if itemNS != "" && !isNSInAllowedSet(itemNS, allowed) {
			continue
		}
		if attrNS != "" && !isNSInAllowedSet(attrNS, allowed) {
			continue
		}
		if cidNS != "" && !isNSInAllowedSet(cidNS, allowed) {
			continue
		}
		if itemNS == "" && attrNS == "" && cidNS == "" && isForeignScopedServiceLabel(item.Service, allowed) {
			continue
		}

		cp := item
		cp.Attributes = cloneStringMap(item.Attributes)
		if isForeignScopedServiceLabel(cp.Client, allowed) {
			cp.Client = ""
		}
		if isForeignScopedServiceLabel(cp.TargetService, allowed) {
			cp.TargetService = ""
		}
		if len(item.Services) > 0 {
			svcs := make([]string, 0, len(item.Services))
			for _, s := range item.Services {
				if !isForeignScopedServiceLabel(s, allowed) {
					svcs = append(svcs, s)
				}
			}
			cp.Services = svcs
		}
		keptItems = append(keptItems, cp)
	}

	if len(data.Services) > 0 {
		keptSvcs := make([]string, 0, len(data.Services))
		for _, s := range data.Services {
			if !isForeignScopedServiceLabel(s, allowed) {
				keptSvcs = append(keptSvcs, s)
			}
		}
		data.Services = keptSvcs
	} else if data.Services == nil {
		data.Services = []string{}
	}

	if dropped := origLen - len(keptItems); dropped > 0 {
		data.Total -= dropped
		if data.Total < len(keptItems) {
			data.Total = len(keptItems)
		}
	}
	data.Items = keptItems
}
