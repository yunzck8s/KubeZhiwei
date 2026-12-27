package controller

import (
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"

	"github.com/gin-gonic/gin"
)

type ingress struct{}

var Ingress ingress

func (i *ingress) CheckIngress(c *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
	})

	if err := c.Bind(params); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("参数绑定失败: %v", err),
			"data": false,
		})
		return
	}

	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": false,
		})
		return
	}

	hasIngress, err := service.HasIngressResource(client)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg":  fmt.Sprintf("检查ingress失败: %v", err),
			"data": false,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"msg":  "检查ingress成功",
		"data": hasIngress,
	})
}
