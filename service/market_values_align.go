package service

import (
	"context"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
)

// AlignValuesForCluster 深拷贝 Helm values，按需对齐目标命名空间并递归替换字符串值中的源仓库前缀。
func AlignValuesForCluster(values map[string]interface{}, namespaceValueKey string, targetNS string, sourceRegistries []string, targetPullRegistry string, rewriteValuesRegistry bool) (aligned map[string]interface{}, changed bool) {
	aligned = nonNilValuesMap(deepCopyMap(values))
	ns := strings.TrimSpace(targetNS)
	nsKey := strings.TrimSpace(namespaceValueKey)
	if ns != "" {
		if nsKey != "" {
			if setNestedStringValue(aligned, nsKey, ns) {
				changed = true
			}
		} else if cur, exists := aligned["namespace"]; exists {
			if curStr, ok := cur.(string); ok && curStr != ns {
				aligned["namespace"] = ns
				changed = true
			}
		}
	}

	targetReg := trimRegistryBase(targetPullRegistry)
	if rewriteValuesRegistry && targetReg != "" {
		regs := normalizeSourceRegistries(sourceRegistries)
		if replaceRegistryPrefixesInMap(aligned, regs, targetReg) {
			changed = true
		}
	}
	return aligned, changed
}

func setNestedStringValue(root map[string]interface{}, dottedKey, value string) bool {
	parts := strings.Split(dottedKey, ".")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		part := strings.TrimSpace(parts[i])
		if part == "" {
			return false
		}
		next, ok := cur[part].(map[string]interface{})
		if !ok || next == nil {
			next = make(map[string]interface{})
			cur[part] = next
		}
		cur = next
	}
	leaf := strings.TrimSpace(parts[len(parts)-1])
	if leaf == "" {
		return false
	}
	if prev, ok := cur[leaf].(string); ok && prev == value {
		return false
	}
	cur[leaf] = value
	return true
}

func replaceRegistryPrefixesInMap(m map[string]interface{}, sourceRegs []string, targetReg string) bool {
	changed := false
	for k, v := range m {
		switch tv := v.(type) {
		case string:
			if next, ok := rewriteRegistryStringPrefix(tv, sourceRegs, targetReg); ok {
				m[k] = next
				changed = true
			}
		case map[string]interface{}:
			if replaceRegistryPrefixesInMap(tv, sourceRegs, targetReg) {
				changed = true
			}
		case []interface{}:
			if replaceRegistryPrefixesInSlice(tv, sourceRegs, targetReg) {
				changed = true
			}
		}
	}
	return changed
}

func replaceRegistryPrefixesInSlice(s []interface{}, sourceRegs []string, targetReg string) bool {
	changed := false
	for i, v := range s {
		switch tv := v.(type) {
		case string:
			if next, ok := rewriteRegistryStringPrefix(tv, sourceRegs, targetReg); ok {
				s[i] = next
				changed = true
			}
		case map[string]interface{}:
			if replaceRegistryPrefixesInMap(tv, sourceRegs, targetReg) {
				changed = true
			}
		case []interface{}:
			if replaceRegistryPrefixesInSlice(tv, sourceRegs, targetReg) {
				changed = true
			}
		}
	}
	return changed
}

func rewriteRegistryStringPrefix(val string, sourceRegs []string, targetReg string) (string, bool) {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return val, false
	}
	for _, sr := range sourceRegs {
		if strings.EqualFold(sr, targetReg) {
			continue
		}
		if strings.EqualFold(trimmed, sr) {
			return targetReg, true
		}
		if len(trimmed) > len(sr) && strings.EqualFold(trimmed[:len(sr)], sr) && trimmed[len(sr)] == '/' {
			return targetReg + trimmed[len(sr):], true
		}
	}
	return val, false
}

func deepCopyValue(v interface{}) interface{} {
	switch tv := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(tv))
		for k, item := range tv {
			out[k] = deepCopyValue(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(tv))
		for i, item := range tv {
			out[i] = deepCopyValue(item)
		}
		return out
	default:
		return v
	}
}

func extractRegistryOverridesFromSlice(s []interface{}, sourceRegs []string, targetReg string) ([]interface{}, bool) {
	if len(s) == 0 {
		return nil, false
	}
	copied, _ := deepCopyValue(s).([]interface{})
	if !replaceRegistryPrefixesInSlice(copied, sourceRegs, targetReg) {
		return nil, false
	}
	return copied, true
}

func extractRegistryOverridesFromMap(m map[string]interface{}, sourceRegs []string, targetReg string) map[string]interface{} {
	if len(m) == 0 {
		return nil
	}
	var out map[string]interface{}
	for k, v := range m {
		switch tv := v.(type) {
		case string:
			if next, ok := rewriteRegistryStringPrefix(tv, sourceRegs, targetReg); ok {
				if out == nil {
					out = make(map[string]interface{})
				}
				out[k] = next
			}
		case map[string]interface{}:
			if sub := extractRegistryOverridesFromMap(tv, sourceRegs, targetReg); len(sub) > 0 {
				if out == nil {
					out = make(map[string]interface{})
				}
				out[k] = sub
			}
		case []interface{}:
			if subSlice, changed := extractRegistryOverridesFromSlice(tv, sourceRegs, targetReg); changed {
				if out == nil {
					out = make(map[string]interface{})
				}
				out[k] = subSlice
			}
		}
	}
	return out
}

func mergeMissingOverrides(dst, existing, overrides map[string]interface{}) bool {
	if dst == nil || len(overrides) == 0 {
		return false
	}
	changed := false
	for k, ov := range overrides {
		exVal, exists := existing[k]
		if !exists {
			if dstVal, dstExists := dst[k]; dstExists {
				if dstMap, ok1 := dstVal.(map[string]interface{}); ok1 && dstMap != nil {
					if ovMap, ok2 := ov.(map[string]interface{}); ok2 {
						if mergeMissingOverrides(dstMap, nil, ovMap) {
							changed = true
						}
					}
				}
				continue
			}
			dst[k] = deepCopyValue(ov)
			changed = true
			continue
		}
		ovMap, ovIsMap := ov.(map[string]interface{})
		exMap, exIsMap := exVal.(map[string]interface{})
		if !ovIsMap || !exIsMap {
			continue
		}
		var subDst map[string]interface{}
		createdSub := false
		if existingSub, ok := dst[k].(map[string]interface{}); ok && existingSub != nil {
			subDst = existingSub
		} else if _, alreadyInDst := dst[k]; alreadyInDst {
			continue
		} else {
			subDst = make(map[string]interface{})
			createdSub = true
		}
		if mergeMissingOverrides(subDst, exMap, ovMap) {
			if createdSub {
				dst[k] = subDst
			}
			changed = true
		}
	}
	return changed
}

// extractChartDefaultRegistryOverrides 非破坏性地从 Chart（及子 Chart）默认 values 中提取命中源仓库前缀的最小覆写映射，
// 确保 Helm PostRenderer 不会触及的 Hook 资源（如 cert-manager-startupapicheck）与命令参数也能对齐目标 pull_registry。
func extractChartDefaultRegistryOverrides(ch *chart.Chart, sourceRegs []string, targetReg string) map[string]interface{} {
	return extractChartDefaultRegistryOverridesVisited(ch, sourceRegs, targetReg, make(map[*chart.Chart]bool))
}

func extractChartDefaultRegistryOverridesVisited(ch *chart.Chart, sourceRegs []string, targetReg string, visited map[*chart.Chart]bool) map[string]interface{} {
	if ch == nil || targetReg == "" || len(sourceRegs) == 0 || visited[ch] {
		return nil
	}
	visited[ch] = true
	out := extractRegistryOverridesFromMap(ch.Values, sourceRegs, targetReg)
	for _, dep := range ch.Dependencies() {
		if dep == nil || strings.TrimSpace(dep.Name()) == "" {
			continue
		}
		depOverrides := extractChartDefaultRegistryOverridesVisited(dep, sourceRegs, targetReg, visited)
		if len(depOverrides) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]interface{})
		}
		mergeMissingOverrides(out, ch.Values, map[string]interface{}{dep.Name(): depOverrides})
	}
	return out
}

func (e *MarketHelmEngine) alignChartValuesForCluster(
	ctx context.Context,
	cluster, targetNS string,
	ch *chart.Chart,
	meta *ChartStoredMeta,
	values map[string]interface{},
	rewriteValuesRegistry *bool,
) (map[string]interface{}, bool) {
	pullReg, _ := e.resolveRegistryPullCoords(ctx, cluster)
	nsValueKey, sourceRegs := resolveChartAlignmentHints(ch, meta)
	rewriteReg := rewriteValuesRegistry == nil || *rewriteValuesRegistry
	aligned, changed := AlignValuesForCluster(values, nsValueKey, targetNS, sourceRegs, pullReg, rewriteReg)
	targetReg := trimRegistryBase(pullReg)
	if rewriteReg && targetReg != "" && ch != nil {
		regs := normalizeSourceRegistries(sourceRegs)
		if defaultOverrides := extractChartDefaultRegistryOverrides(ch, regs, targetReg); len(defaultOverrides) > 0 {
			if mergeMissingOverrides(aligned, aligned, defaultOverrides) {
				changed = true
			}
		}
	}
	return aligned, changed
}
