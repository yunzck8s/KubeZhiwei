package controller

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	nwv1 "k8s.io/api/networking/v1"
)

// 本文件仅为 ingress 控制器追加 GetIngresses，不改动 controller/ingress.go 的 CheckIngress。

// GetIngresses 获取 ingress 列表
func (i *ingress) GetIngresses(c *gin.Context) {
	params := new(struct {
		FilterName string `form:"filter_name"`
		Namespace  string `form:"namespace"`
		Page       int    `form:"page"`
		Limit      int    `form:"limit"`
		Cluster    string `form:"cluster"`
	})
	if err := c.Bind(params); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("参数绑定失败: %v", err), "data": nil})
		return
	}
	allowed, restrict, ok := ResolveAllowedNamespaces(c, params.Cluster, params.Namespace, "service.read")
	if !ok {
		return
	}
	client, ok := MustClusterClient(c, params.Cluster)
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
	data, err := service.Ingress.GetIngresses(client, params.FilterName, queryNS, qLimit, qPage)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if restrict && len(allowed) > 1 && data != nil {
		data.Items, data.Total = FilterAndPaginateItems(data.Items, allowed, func(it nwv1.Ingress) string { return it.Namespace }, params.Page, params.Limit)
	}
	c.JSON(http.StatusOK, gin.H{"msg": "获取Ingress列表成功", "data": data})
}

// GetIngressDetail 获取单个 Ingress 详情
func (i *ingress) GetIngressDetail(c *gin.Context) {
	params := new(struct {
		IngressName string `form:"ingress_name"`
		Namespace   string `form:"namespace"`
		Cluster     string `form:"cluster"`
	})
	if err := c.Bind(params); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("参数绑定失败: %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.IngressName) == "" || strings.TrimSpace(params.Namespace) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "ingress_name 与 namespace 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(c, params.Cluster, params.Namespace, "service.read")
	if !ok {
		return
	}
	data, err := service.Ingress.GetIngressDetail(client, params.IngressName, params.Namespace)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "获取Ingress详情成功", "data": data})
}

// DeleteIngress 删除指定 Ingress
func (i *ingress) DeleteIngress(c *gin.Context) {
	params := new(struct {
		IngressName string `json:"ingress_name"`
		Namespace   string `json:"namespace"`
		Cluster     string `json:"cluster"`
	})
	if err := c.ShouldBindJSON(params); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("参数绑定失败: %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.IngressName) == "" || strings.TrimSpace(params.Namespace) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "ingress_name 与 namespace 不能为空", "data": nil})
		return
	}
	client, ok := MustNamespaceClient(c, params.Cluster, params.Namespace, "service.write")
	if !ok {
		return
	}
	if err := service.Ingress.DeleteIngress(client, params.IngressName, params.Namespace); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"msg": "删除Ingress成功", "data": nil})
}
