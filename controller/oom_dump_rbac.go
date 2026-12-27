package controller

import (
	"context"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

func requireExactClusterPerm(c *gin.Context, cluster, perm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	if !service.PrincipalHasExactClusterPerm(p, cluster, perm) {
		RespondForbidden(c, "当前用户缺少集群权限: "+perm)
		return false
	}
	return true
}

func requireExactNamespacePerm(c *gin.Context, cluster, ns, perm string) bool {
	p := middle.GetPrincipal(c)
	if p == nil {
		return true
	}
	if !service.PrincipalHasExactNamespacePerm(p, cluster, ns, perm) {
		RespondForbidden(c, "当前用户无权对目标命名空间执行操作: "+perm)
		return false
	}
	return true
}

func resolveExactAllowedNamespaces(c *gin.Context, cluster, requestedNS, perm string) ([]string, bool, bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return nil, false, true
	}
	target := service.ResolveExplicitOrDefaultCluster(cluster)
	reqNS := strings.TrimSpace(requestedNS)
	if reqNS != "" {
		if !service.PrincipalHasExactNamespacePerm(p, target, reqNS, perm) {
			RespondForbidden(c, "当前用户无权访问命名空间 "+reqNS+" ("+perm+")")
			return nil, false, false
		}
		return nil, false, true
	}
	if service.PrincipalAllNamespacesAllowedExact(p, target, perm) {
		return nil, false, true
	}
	allowed := service.PrincipalAllowedNamespacesExact(p, target, perm)
	if len(allowed) == 0 {
		RespondForbidden(c, "当前用户在集群中缺少权限: "+perm)
		return nil, false, false
	}
	return allowed, true, true
}

func resolveExactAllowedNamespacesOrClusterPerm(c *gin.Context, cluster, requestedNS, clusterPerm, nsPerm string) ([]string, bool, bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return nil, false, true
	}
	target := service.ResolveExplicitOrDefaultCluster(cluster)
	if service.PrincipalHasExactClusterPerm(p, target, clusterPerm) {
		return nil, false, true
	}
	return resolveExactAllowedNamespaces(c, target, requestedNS, nsPerm)
}

func resolveOOMQueryCluster(c *gin.Context) string {
	return service.ResolveExplicitOrDefaultCluster(c.Query("cluster"))
}

func canDownloadOOMExact(c *gin.Context, cluster, ns string) bool {
	if middle.IsReadonly(c) {
		return false
	}
	p := middle.GetPrincipal(c)
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	cleanCluster := strings.TrimSpace(cluster)
	if cleanCluster == "" {
		return false
	}
	targetNS := strings.TrimSpace(ns)
	if targetNS == "" {
		return service.PrincipalHasExactClusterPerm(p, cleanCluster, "oom.download") ||
			(service.PrincipalAllNamespacesAllowedExact(p, cleanCluster, "oom.download") &&
				service.PrincipalHasExactNamespacePerm(p, cleanCluster, "*", "oom.download"))
	}
	return service.PrincipalHasExactNamespacePerm(p, cleanCluster, targetNS, "oom.download")
}

func hasOOMClusterOrAllNSPerm(p *store.Principal, cluster, perm string) bool {
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	cleanCluster := strings.TrimSpace(cluster)
	if cleanCluster == "" {
		return false
	}
	if service.PrincipalHasExactClusterPerm(p, cleanCluster, perm) {
		return true
	}
	return service.PrincipalAllNamespacesAllowedExact(p, cleanCluster, perm) &&
		service.PrincipalHasExactNamespacePerm(p, cleanCluster, "*", perm)
}

func requireOOMClusterOrAllNSPerm(c *gin.Context, cluster string, perms ...string) bool {
	p := middle.GetPrincipal(c)
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	target := service.ResolveExplicitOrDefaultCluster(cluster)
	for _, perm := range perms {
		if hasOOMClusterOrAllNSPerm(p, target, perm) {
			return true
		}
	}
	RespondForbidden(c, "当前用户缺少集群级 OOM Dump 权限")
	return false
}

func requireGlobalOOMManage(c *gin.Context) bool {
	p := middle.GetPrincipal(c)
	if p == nil || p.AllClustersAllowed() {
		return true
	}
	defaultCluster := service.NormalizeClusterForRBAC("")
	if qCluster := strings.TrimSpace(c.Query("cluster")); qCluster != "" && !service.SameRBACCluster(qCluster, defaultCluster) {
		RespondForbidden(c, "全局 OOM Dump 配置与任务控制仅限默认集群或超级管理员执行")
		return false
	}
	if !hasOOMClusterOrAllNSPerm(p, defaultCluster, "oom.manage") {
		RespondForbidden(c, "全局 OOM Dump 配置与任务控制需要默认集群全命名空间 oom.manage 或超级管理员权限")
		return false
	}
	return true
}

func authorizeOOMObjectTarget(c *gin.Context, cluster, ns, perm string) bool {
	if perm == "oom.download" {
		if !canDownloadOOMExact(c, cluster, ns) {
			RespondForbidden(c, "当前用户无权下载该 OOM Dump")
			return false
		}
		return true
	}
	return requireExactNamespacePerm(c, cluster, ns, perm)
}

// resolveAuthorizedDumpObjectScope 按「DB/内存权威记录 -> 对象键集群前缀 -> 遗留无归属拒绝」三级规则解析并鉴权 OOM 对象。
func resolveAuthorizedDumpObjectScope(c *gin.Context, objectName, perm string) (cluster, ns string, ok bool) {
	p := middle.GetPrincipal(c)
	if p == nil {
		return "", "", true
	}
	qCluster := strings.TrimSpace(c.Query("cluster"))

	var rec *model.DumpRecord
	if service.OOMDump != nil {
		var reqCtx context.Context
		if c.Request != nil {
			reqCtx = c.Request.Context()
		}
		rec = service.OOMDump.GetRecordByObjectName(reqCtx, objectName)
	}
	if rec != nil {
		recCluster := strings.TrimSpace(rec.Cluster)
		recNS := strings.TrimSpace(rec.Namespace)
		if qCluster != "" && recCluster != "" && !service.SameRBACCluster(qCluster, recCluster) {
			RespondForbidden(c, "请求 cluster 与 OOM Dump 记录所属集群不一致")
			return "", "", false
		}
		if recCluster == "" {
			if !p.AllClustersAllowed() {
				RespondForbidden(c, "历史未归属集群的 OOM Dump 仅限超级管理员访问")
				return "", "", false
			}
			if perm == "oom.download" && middle.IsReadonly(c) {
				RespondForbidden(c, "只读账号无权下载 OOM Dump")
				return "", "", false
			}
			return "", recNS, true
		}
		if !authorizeOOMObjectTarget(c, recCluster, recNS, perm) {
			return "", "", false
		}
		return recCluster, recNS, true
	}

	keyCluster, keyNS, _, _, isLegacy := service.ParseDumpObjectKey(objectName)
	if !isLegacy && keyCluster != "" {
		if qCluster != "" && !service.SameRBACCluster(qCluster, keyCluster) {
			RespondForbidden(c, "请求 cluster 与 OOM Dump 对象集群前缀不一致")
			return "", "", false
		}
		if !authorizeOOMObjectTarget(c, keyCluster, keyNS, perm) {
			return "", "", false
		}
		return keyCluster, keyNS, true
	}

	if !p.AllClustersAllowed() {
		RespondForbidden(c, "历史未归属集群的 OOM Dump 仅限超级管理员操作")
		return "", "", false
	}
	if perm == "oom.download" && middle.IsReadonly(c) {
		RespondForbidden(c, "只读账号无权下载 OOM Dump")
		return "", "", false
	}
	return "", keyNS, true
}

func authorizeAndNormalizeDumpCallback(c *gin.Context, req *model.DumpCallbackRequest) bool {
	if req == nil {
		return false
	}
	keyCluster, keyNS, _, _, isLegacy := service.ParseDumpObjectKey(req.ObjectName)
	reqNS := strings.TrimSpace(req.Namespace)
	if reqNS != "" && keyNS != "" && reqNS != keyNS {
		RespondForbidden(c, "回调 namespace 与 object_name 命名空间前缀不一致")
		return false
	}
	targetNS := FirstNonEmptyTrimmed(reqNS, keyNS)

	qCluster := strings.TrimSpace(c.Query("cluster"))
	bCluster := strings.TrimSpace(req.Cluster)
	if qCluster != "" && bCluster != "" && !service.SameRBACCluster(qCluster, bCluster) {
		RespondForbidden(c, "请求 query cluster 与 body cluster 不一致")
		return false
	}
	reqCluster := FirstNonEmptyTrimmed(qCluster, bCluster)
	if reqCluster != "" && !isLegacy && keyCluster != "" && !service.SameRBACCluster(reqCluster, keyCluster) {
		RespondForbidden(c, "回调 cluster 与 object_name 集群前缀不一致")
		return false
	}
	targetCluster := FirstNonEmptyTrimmed(reqCluster, keyCluster)

	p := middle.GetPrincipal(c)
	if p != nil {
		if targetNS == "" {
			RespondForbidden(c, "OOM Dump 回调必须提供有效的命名空间")
			return false
		}
		if targetCluster == "" {
			if !p.AllClustersAllowed() {
				RespondForbidden(c, "OOM Dump 回调必须提供有效的集群标识")
				return false
			}
			targetCluster = NormalizeClusterForRBAC("")
		} else if !requireExactNamespacePerm(c, targetCluster, targetNS, "oom.manage") {
			return false
		}
		if reqNS == "" {
			req.Namespace = targetNS
		}
	}
	if targetCluster != "" {
		req.Cluster = service.ResolveExplicitOrDefaultCluster(targetCluster)
	}
	return true
}

func fetchListDumpsWithRBAC(
	ctx *gin.Context,
	rawCluster, targetCluster, namespace, serviceName string,
	allowed []string,
	restrict bool,
) ([]service.DumpFileInfo, error) {
	reqCtx := context.Background()
	if ctx.Request != nil {
		reqCtx = ctx.Request.Context()
	}
	p := middle.GetPrincipal(ctx)
	restricted := p != nil && !p.AllClustersAllowed()
	allowSet := NamespaceListSet(allowed)

	var raw []service.DumpFileInfo
	seen := make(map[string]struct{})
	appendUnique := func(part []service.DumpFileInfo) {
		for _, item := range part {
			if _, ok := seen[item.ObjectName]; ok {
				continue
			}
			seen[item.ObjectName] = struct{}{}
			raw = append(raw, item)
		}
	}

	if restricted {
		if strings.TrimSpace(targetCluster) == "" {
			return make([]service.DumpFileInfo, 0), nil
		}
		if restrict && len(allowed) > 1 {
			for _, ns := range allowed {
				pfx := "clusters/" + targetCluster + "/" + ns + "/"
				if serviceName != "" {
					pfx += serviceName + "/"
				}
				part, err := service.MinIO.ListDumps(reqCtx, pfx)
				if err != nil {
					return nil, err
				}
				appendUnique(part)
			}
		} else {
			qNS := strings.TrimSpace(namespace)
			if restrict && len(allowed) == 1 {
				qNS = allowed[0]
			}
			pfx := "clusters/" + targetCluster + "/"
			if qNS != "" {
				pfx += qNS + "/"
				if serviceName != "" {
					pfx += serviceName + "/"
				}
			}
			part, err := service.MinIO.ListDumps(reqCtx, pfx)
			if err != nil {
				return nil, err
			}
			appendUnique(part)
		}
	} else {
		if strings.TrimSpace(targetCluster) != "" && strings.TrimSpace(namespace) != "" {
			clusterPfx := "clusters/" + targetCluster + "/" + namespace + "/"
			legacyPfx := namespace + "/"
			if serviceName != "" {
				clusterPfx += serviceName + "/"
				legacyPfx += serviceName + "/"
			}
			p1, err := service.MinIO.ListDumps(reqCtx, clusterPfx)
			if err != nil {
				return nil, err
			}
			p2, err := service.MinIO.ListDumps(reqCtx, legacyPfx)
			if err != nil {
				return nil, err
			}
			appendUnique(p1)
			appendUnique(p2)
		} else {
			pfx := ""
			if strings.TrimSpace(namespace) != "" {
				pfx = namespace + "/"
				if serviceName != "" {
					pfx += serviceName + "/"
				}
			}
			part, err := service.MinIO.ListDumps(reqCtx, pfx)
			if err != nil {
				return nil, err
			}
			appendUnique(part)
		}
	}

	out := make([]service.DumpFileInfo, 0, len(raw))
	for _, d := range raw {
		dCluster := strings.TrimSpace(d.Cluster)
		if restricted {
			if dCluster == "" || !service.SameRBACCluster(dCluster, targetCluster) {
				continue
			}
		} else if strings.TrimSpace(rawCluster) != "" && targetCluster != "" {
			if dCluster != "" && !service.SameRBACCluster(dCluster, targetCluster) {
				continue
			}
		}
		if strings.TrimSpace(namespace) != "" && d.Namespace != strings.TrimSpace(namespace) {
			continue
		}
		if strings.TrimSpace(serviceName) != "" && d.ServiceName != strings.TrimSpace(serviceName) {
			continue
		}
		if restrict && !allowSet[d.Namespace] {
			continue
		}
		if !canDownloadOOMExact(ctx, dCluster, d.Namespace) {
			d.DownloadURL = ""
		}
		out = append(out, d)
	}
	return out, nil
}
