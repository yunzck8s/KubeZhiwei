package service

import "encoding/json"

// 先裁剪明细，保留完整统计。每次重算元数据后再测量 JSON 实际字节数。
func trimInspectionSnapshotToBudget(resp *inspectionSnapshotResponse, budget int) bool {
	if resp == nil || budget <= 0 {
		return false
	}
	fits := func() bool { data, err := json.Marshal(resp); return err == nil && len(data) <= budget }
	if fits() {
		return true
	}
	for _, limit := range []int{5, 3, 2, 1, 0} {
		for _, domain := range resp.Domains {
			trimDomainMapSlices(domain, limit)
		}
		if fits() {
			return true
		}
		if limit == 1 {
			// 非常大的日期分布宁可明确省略，不能裁成几个日期后仍称为全量。
			pods, _ := resp.Domains[InspectionDomainWorkloads]["pods"].(map[string]any)
			if s, ok := pods["high_restart"].(*highRestartStats); ok && len(s.Dates) > 0 {
				s.Dates = nil
				s.DatesOmitted = true
				if fits() {
					return true
				}
			}
		}
	}
	return false
}

func trimDomainMapSlices(m map[string]any, limit int) {
	for k, v := range m {
		switch data := v.(type) {
		case map[string]any:
			trimDomainMapSlices(data, limit)
		case []map[string]any:
			trimInspectionList(m, k, data, limit)
		case []NodeMetric:
			trimInspectionList(m, k, data, limit)
		case []NodeUsage:
			trimInspectionList(m, k, data, limit)
		case []string:
			trimInspectionList(m, k, data, limit)
		case []TopPathItem:
			trimInspectionList(m, k, data, limit)
		case []agentInterfaceSLOView:
			trimInspectionList(m, k, data, limit)
		case []InspectionSLA5xxPath:
			trimInspectionList(m, k, data, limit)
		case []EventItem:
			trimInspectionList(m, k, data, limit)
		}
	}
}

func trimInspectionList[T any](m map[string]any, key string, rows []T, limit int) {
	if len(rows) <= limit {
		return
	}
	total, selection := len(rows), "byte_budget"
	if prev, ok := m[key+"_coverage"].(map[string]any); ok {
		if n, known := prev["total"].(int); known {
			total = n
		} else {
			total = -1
		}
		selection, _ = prev["selection"].(string)
	}
	m[key] = rows[:limit]
	m[key+"_coverage"] = evidenceCoverage(total, limit, selection)
}
