package controller

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strings"
	"time"
)

// Secret Secret 列表控制器（脱敏：只返回键名，不返回 value）
var Secret secret

type secret struct{}

// GetSecrets 获取 secret 列表（仅元数据+键名）
func (s *secret) GetSecrets(ctx *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(ctx, params.Cluster, params.Namespace, "secret.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(ctx, params.Cluster)
	if !ok {
		return
	}
	queryNS := params.Namespace
	qLimit, qPage := params.Limit, params.Page
	if restrict {
		if len(allowed) == 1 {
			queryNS = allowed[0]
		} else {
			queryNS, qLimit, qPage = "", 0, 0
		}
	}
	data, err := service.Secret.GetSecrets(client, params.FilterName, queryNS, qLimit, qPage)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(it service.SecretInfo) string { return it.Namespace }, params.Page, params.Limit)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Secret列表成功", "data": data})
}

// GetSecretDetail 获取 secret 详情（仅元数据+键名，同 GetSecrets 脱敏策略）
func (s *secret) GetSecretDetail(ctx *gin.Context) {
	params := new(struct {
		SecretName string `form:"secret_name"`
		Namespace  string `form:"namespace"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "secret.read") {
		return
	}
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	data, err := service.Secret.GetSecretDetail(client, params.SecretName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Secret详情成功", "data": data})
}

// GetSecretValue 获取 secret 明文（base64 解码后的值），每次调用记录审计日志
func (s *secret) GetSecretValue(ctx *gin.Context) {
	params := new(struct {
		SecretName string `form:"secret_name"`
		Namespace  string `form:"namespace"`
		Cluster    string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "secret.value.read") {
		return
	}
	// 审计：谁在查看哪个 Secret 的明文
	logger.Info(fmt.Sprintf("查看Secret明文: ip=%s 时间=%s 集群=%s ns=%s name=%s",
		ctx.ClientIP(), time.Now().Format("2006-01-02 15:04:05"), params.Cluster, params.Namespace, params.SecretName))
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	data, err := service.Secret.GetSecretValue(client, params.SecretName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取Secret明文成功", "data": data})
}

// DeleteSecret 删除 secret
func (s *secret) DeleteSecret(ctx *gin.Context) {
	params := new(struct {
		SecretName string `json:"secret_name"`
		Namespace  string `json:"namespace"`
		Cluster    string `json:"cluster"`
	})
	//DELETE请求，绑定参数方法改为ctx.ShouldBindJSON
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v\n", err), "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "secret.write") {
		return
	}
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if err := service.Secret.DeleteSecret(client, params.SecretName, params.Namespace); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除Secret成功", "data": nil})
}

// UpdateSecret 更新 secret 键值（记录审计日志）
func (s *secret) UpdateSecret(ctx *gin.Context) {
	params := new(struct {
		SecretName string            `json:"secret_name"`
		Namespace  string            `json:"namespace"`
		Cluster    string            `json:"cluster"`
		Data       map[string]string `json:"data"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.SecretName) == "" || strings.TrimSpace(params.Namespace) == "" || params.Data == nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "secret_name、namespace 与 data 不能为空", "data": nil})
		return
	}
	if !RequireNamespacePerm(ctx, params.Cluster, params.Namespace, "secret.write") {
		return
	}
	logger.Info(fmt.Sprintf("更新Secret审计: ip=%s 时间=%s 集群=%s ns=%s name=%s keys=%d",
		ctx.ClientIP(), time.Now().Format("2006-01-02 15:04:05"), params.Cluster, params.Namespace, params.SecretName, len(params.Data)))
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if err := service.Secret.UpdateSecretData(client, params.SecretName, params.Namespace, params.Data); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新Secret成功", "data": nil})
}
