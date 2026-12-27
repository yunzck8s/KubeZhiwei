package controller

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// Apply 通用 YAML 应用控制器（任意 K8s 资源，多文档，SSA + create/update 回退）
var Apply apply

type apply struct{}

// ApplyYaml 应用多文档 YAML（--- 分隔）到指定集群。
// 单文档失败不中断后续文档；全部失败也返回 200，逐条结果在 data.results 中体现。
func (a *apply) ApplyYaml(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `json:"cluster"`
		Namespace string `json:"namespace"`
		Yaml      string `json:"yaml"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	results, err := service.Apply.ApplyYamlWithAuth(params.Cluster, params.Yaml, params.Namespace, ctx.ClientIP(), middle.GetPrincipal(ctx))
	if err != nil {
		if errors.Is(err, service.ErrApplyForbidden) {
			RespondForbidden(ctx, err.Error())
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "YAML应用完成", "data": gin.H{"results": results}})
}
