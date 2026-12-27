package controller

import (
	"net/http"
	"sort"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

var Cluster cluster

type cluster struct{}

func (*cluster) GetClusters(ctx *gin.Context) {
	list := make([]string, 0)
	for key := range service.K8s.ClientMap {
		list = append(list, key)
	}
	sort.Strings(list)
	if p := middle.GetPrincipal(ctx); p != nil && !p.AllClustersAllowed() {
		list = service.FilterClustersForPrincipal(list, p)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取集群信息成功",
		"data": list,
	})
}
