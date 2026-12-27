package service

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// evidenceCoverage 的 total 是授权范围内、裁剪前的对象数，负数表示来源未提供全量。
func evidenceCoverage(total, shown int, selection string) map[string]any {
	coverage := map[string]any{
		"total": nil, "shown": shown, "omitted": nil,
		"is_complete": false, "selection": selection,
	}
	if total >= shown {
		coverage["total"] = total
		coverage["omitted"] = total - shown
		coverage["is_complete"] = total == shown
	}
	return coverage
}

// agentOOMRecords 在 COUNT 和分页前限定授权范围，返回前再做权限过滤与脱敏。
func agentOOMRecords(ctx context.Context, dec *mcpAuthzDecision, cluster, namespace, service string) ([]*model.DumpRecord, bool, error) {
	allNS, allowed := dec.FilterNamespacesByPerm("oom.read")
	namespace = strings.TrimSpace(namespace)
	if !allNS && (len(allowed) == 0 || namespace != "" && !stringSliceContains(allowed, namespace)) {
		return nil, false, errors.New("权限不足: 缺少 oom.read 权限")
	}
	allowLegacy := cluster == "" && allNS && !dec.isClusterRestricted()
	if dec != nil && dec.EffCluster != "" {
		cluster = dec.EffCluster
	}
	if cluster != "" {
		cluster = ResolveExplicitOrDefaultCluster(cluster)
	}
	if cluster == "" && !allowLegacy {
		return nil, false, errors.New("未指定授权集群")
	}
	rt := GetHARuntime()
	if rt == nil || rt.OOM == nil {
		if allowLegacy && dec != nil && dec.Scope != nil {
			// 全量内存列表由 FilterOOMRecords 保留当前集群及未署名记录。
			cluster = ""
		}
		records := OOMDump.ListRecordsForCluster(cluster, namespace, service)
		return dec.FilterOOMRecords(records), true, nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, total, err := rt.OOM.ListRecords(queryCtx, store.OOMDumpRecordFilter{
		Cluster: cluster, IncludeUnattributed: allowLegacy, Namespace: namespace, AllowedNamespaces: allowed, ServiceName: strings.TrimSpace(service),
		Page: 1, PageSize: 200,
	})
	if err != nil {
		return nil, false, err
	}
	records := make([]*model.DumpRecord, len(rows))
	for i := range rows {
		records[i] = storeDumpRecordToModel(&rows[i])
	}
	return dec.FilterOOMRecords(records), len(rows) == total, nil
}

func (s *AgentService) toolBudget() int {
	if s != nil && s.cfg != nil && s.cfg.ToolResultMaxBytes > 0 {
		return s.cfg.ToolResultMaxBytes
	}
	return config.AgentDefaultToolResultMaxBytes
}

// 告警详情和 SLA 返回多个明细列表。仅裁剪明细，保留统计与每组证据的实际覆盖范围。
func (s *AgentService) agentAggregateResult(out map[string]any) (*mcp.CallToolResult, any, error) {
	for _, limit := range []int{10, 5, 3, 1, 0} {
		data, err := json.Marshal(out)
		if err != nil {
			return agentToolError("结果序列化失败: %v", err)
		}
		if len(data) <= s.toolBudget() {
			return agentText(string(data))
		}
		trimDomainMapSlices(out, limit)
	}
	return s.toolResult(out)
}

// 以最终序列化结果计算预算，防止裁剪后 items 和覆盖范围不一致。
func agentListResult[T any](s *AgentService, items []T, total int, selection string) (*mcp.CallToolResult, any, error) {
	if items == nil {
		items = []T{}
	}
	budget := s.toolBudget()
	lo, hi := 0, len(items)
	var best []byte
	for lo <= hi {
		shown := (lo + hi) / 2
		if hi == len(items) {
			// 未裁剪的响应没有截断提示，可能比仅少一项的响应还短。
			shown = hi
		}
		row := evidenceCoverage(total, shown, selection)
		row["items"] = items[:shown]
		if shown < len(items) {
			row["truncated"] = true
			row["hint"] = "已截断，请缩小范围重查"
		}
		data, err := json.Marshal(row)
		if err != nil {
			return agentToolError("结果序列化失败: %v", err)
		}
		if len(data) <= budget {
			best = data
			lo = shown + 1
		} else {
			hi = shown - 1
		}
	}
	if len(best) == 0 {
		return agentTruncatedText(nil, budget)
	}
	return agentText(string(best))
}

// 仅给出预览，不能让被切断的对象冒充完整 JSON。极小预算退化为安全标记。
func agentTruncatedText(data []byte, budget int) (*mcp.CallToolResult, any, error) {
	row := map[string]any{"truncated": true, "is_complete": false, "hint": "已截断，请缩小范围重查"}
	if len(data) > 0 {
		preview := string(data)
		for size := min(len(preview), budget); size > 0; {
			row["preview"] = truncateUTF8Head(preview, size)
			out, _ := json.Marshal(row)
			if len(out) <= budget {
				return agentText(string(out))
			}
			size -= len(out) - budget
		}
		delete(row, "preview")
	}
	if out, _ := json.Marshal(row); len(out) <= budget {
		return agentText(string(out))
	}
	return agentText(truncateUTF8Head("...已截断", budget))
}

// 跳过注释和字符串字面量，兼容 topk by(...) (...) 及嵌套聚合。
var promLiteral = regexp.MustCompile(`#[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "\x60[^\x60]*\x60")
var promRank = regexp.MustCompile(`(?i)\b(topk|bottomk)\s*(?:(?:by|without)\s*\([^)]*\)\s*)?\(`)

func agentMetricResult[T any](s *AgentService, expr string, items []T) (*mcp.CallToolResult, any, error) {
	if rank := promRank.FindStringSubmatch(promLiteral.ReplaceAllString(expr, " ")); rank != nil {
		return agentListResult(s, items, -1, "promql_"+strings.ToLower(rank[1]))
	}
	return s.toolResult(items)
}
