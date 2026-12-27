package controller

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strings"
)

var StorageClass storageclass

type storageclass struct{}

// GetStorageClassesInfo 获取所有StorageClass的信息
func (s *storageclass) GetStorageClassesInfo(ctx *gin.Context) {
	// 获取client
	client, err := service.K8s.GetClient(ctx.Query("cluster"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	// 获取所有StorageClass信息
	data, err := service.StorageClass.GetStorageClassesInfo(client)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取StorageClass列表成功",
		"data": data,
	})
}

// GetDefaultStorageClass 获取默认StorageClass
func (s *storageclass) GetDefaultStorageClass(ctx *gin.Context) {
	// 获取client
	client, err := service.K8s.GetClient(ctx.Query("cluster"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	// 获取默认StorageClass
	data, err := service.StorageClass.GetDefaultStorageClass(client)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取默认StorageClass成功",
		"data": data,
	})
}

// GetStorageClassByName 根据名称获取特定StorageClass的信息
func (s *storageclass) GetStorageClassByName(ctx *gin.Context) {
	// 获取参数
	name := ctx.Query("name")
	if name == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "StorageClass名称不能为空",
			"data": nil,
		})
		return
	}

	// 获取client
	client, err := service.K8s.GetClient(ctx.Query("cluster"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	// 获取指定StorageClass
	data, err := service.StorageClass.GetStorageClassByName(client, name)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  fmt.Sprintf("获取StorageClass %s失败: %v", name, err),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  fmt.Sprintf("获取StorageClass %s成功", name),
		"data": data,
	})
}

// SetDefaultStorageClass 设置默认 StorageClass
func (s *storageclass) SetDefaultStorageClass(ctx *gin.Context) {
	params := new(struct {
		Name    string `json:"name"`
		Cluster string `json:"cluster"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败, %v", err), "data": nil})
		return
	}
	if strings.TrimSpace(params.Name) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "StorageClass名称不能为空", "data": nil})
		return
	}
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	if err := service.StorageClass.SetDefaultStorageClass(client, strings.TrimSpace(params.Name)); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "设置默认StorageClass成功", "data": nil})
}
