package service

import (
	"context"
	"slices"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// CurrentExperienceVisibility 将本次请求（包括受限 PAT）与当前 IAM 授权求交。
// 只有治理列表可以使用 agent.settings.manage 的管理范围。
func CurrentExperienceVisibility(ctx context.Context, uid string, management bool, principal ...*store.Principal) *store.ExperienceVisibility {
	denied := &store.ExperienceVisibility{DenyAll: true}
	if uid == "" {
		return denied
	}
	var scopes []*store.ExperienceVisibility
	if len(principal) > 0 && principal[0] != nil {
		if principal[0].User.ID != uid {
			return denied
		}
		scopes = append(scopes, principalExperienceVisibility(principal[0], management))
	}
	if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
		p, err := rt.IAM.ResolvePrincipal(ctx, uid)
		if err != nil || p == nil || p.User.ID != uid || (p.User.Status != "" && p.User.Status != store.UserStatusActive) {
			return denied
		}
		scopes = append(scopes, principalExperienceVisibility(p, management))
	}
	if len(scopes) == 0 {
		return &store.ExperienceVisibility{}
	}
	if len(scopes) == 1 || scopes[1] == nil {
		return scopes[0]
	}
	if scopes[0] == nil {
		return scopes[1]
	}
	v, live := scopes[0], scopes[1]
	if v.DenyAll || live.DenyAll {
		return denied
	}
	for cluster, ns := range v.Clusters {
		allowed, found := live.Clusters[cluster]
		if !found {
			delete(v.Clusters, cluster)
			continue
		}
		if ns == nil {
			v.Clusters[cluster] = allowed
			continue
		}
		if allowed != nil {
			v.Clusters[cluster] = slices.DeleteFunc(ns, func(n string) bool { return !slices.Contains(allowed, n) })
		}
	}
	return v
}

func principalExperienceVisibility(p *store.Principal, management bool) *store.ExperienceVisibility {
	if p.IsSuperAdmin || p.Breakglass || management && p.HasPlatformPerm("agent.settings.manage") {
		return nil
	}
	if !HasExplicitClusterAgentChatPerm(p, "") {
		return &store.ExperienceVisibility{DenyAll: true}
	}
	v := &store.ExperienceVisibility{Clusters: map[string][]string{}}
	for _, cluster := range append(authorizedAgentChatClusters(p), ResolveExplicitOrDefaultCluster("")) {
		if cluster == "" || !HasExplicitClusterAgentChatPerm(p, cluster) {
			continue
		}
		if PrincipalAllNamespacesAllowedExact(p, cluster, "") {
			v.Clusters[cluster] = nil
		} else {
			v.Clusters[cluster] = append([]string{}, PrincipalAllowedNamespacesExact(p, cluster, "")...)
		}
	}
	return v
}
