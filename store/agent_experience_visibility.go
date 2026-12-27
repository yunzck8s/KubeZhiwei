package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ExperienceVisibility 为 nil 表示不限范围。非 nil 时默认只含通用经验，
// 每个集群的 nil 切片表示全命名空间，空切片仅允许无命名空间的集群级条目。
type ExperienceVisibility struct {
	DenyAll  bool
	Clusters map[string][]string
}

func (v *ExperienceVisibility) Allows(cluster, namespace string) bool {
	if v == nil {
		return true
	}
	if v.DenyAll {
		return false
	}
	if cluster == "" {
		return namespace == ""
	}
	ns, ok := v.Clusters[cluster]
	return ok && (namespace == "" || ns == nil || slices.Contains(ns, namespace))
}

func (v *ExperienceVisibility) where(args *[]any) string {
	if v.DenyAll {
		return "FALSE"
	}
	parts := []string{"(cluster_scope = '' AND namespace_scope = '')"}
	for _, c := range slices.Sorted(maps.Keys(v.Clusters)) {
		*args = append(*args, c)
		predicate := fmt.Sprintf("cluster_scope = $%d", len(*args))
		if ns := v.Clusters[c]; ns != nil {
			*args = append(*args, ns)
			predicate += fmt.Sprintf(" AND (namespace_scope = '' OR namespace_scope = ANY($%d::text[]))", len(*args))
		}
		parts = append(parts, "("+predicate+")")
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}
