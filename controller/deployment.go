package controller

import (
	stderrors "errors"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"k8s.io/apimachinery/pkg/api/errors"
)

var Deployment deployment

type deployment struct{}

// 获取版本
func (d *deployment) GetVersion(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		Cluster string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	clientset, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.read")
	if !ok {
		return
	}

	version, err := clientset.Discovery().ServerVersion()
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg": err.Error(),
		})
	}

	// 返回节点列表给前端界面
	ctx.JSON(http.StatusOK, gin.H{
		"data": version.GitVersion,
		"msg":  nil,
	})
}

type deploymentAffinityReq struct {
	DeployName     string   `form:"deployName" json:"deployName"`
	DeploymentName string   `form:"deployment_name" json:"deployment_name"`
	Namespace      string   `form:"namespace" json:"namespace"`
	Cluster        string   `form:"cluster" json:"cluster"`
	NodeName       string   `form:"nodename" json:"nodename"`
	NodeNameCamel  string   `form:"nodeName" json:"nodeName"`
	NodeNameSnake  string   `form:"node_name" json:"node_name"`
	NodeNames      []string `form:"nodeNames" json:"nodeNames"`
	NodeNamesSnake []string `form:"node_names" json:"node_names"`
}

func (r *deploymentAffinityReq) targetDeployName() string {
	if s := strings.TrimSpace(r.DeployName); s != "" {
		return s
	}
	return strings.TrimSpace(r.DeploymentName)
}

func (r *deploymentAffinityReq) collectNodes() []string {
	var raw []string
	raw = append(raw, r.NodeNames...)
	raw = append(raw, r.NodeNamesSnake...)
	if r.NodeName != "" {
		raw = append(raw, r.NodeName)
	}
	if r.NodeNameCamel != "" {
		raw = append(raw, r.NodeNameCamel)
	}
	if r.NodeNameSnake != "" {
		raw = append(raw, r.NodeNameSnake)
	}
	return raw
}

func bindDeploymentAffinityReq(ctx *gin.Context) (*deploymentAffinityReq, error) {
	req := new(deploymentAffinityReq)
	if err := ctx.ShouldBindQuery(req); err != nil {
		return nil, err
	}
	if ctx.Request.Body != nil && ctx.Request.ContentLength != 0 {
		ct := strings.ToLower(ctx.ContentType())
		if strings.Contains(ct, "application/json") {
			if err := ctx.ShouldBindJSON(req); err != nil && !stderrors.Is(err, io.EOF) {
				return nil, err
			}
		} else {
			if err := ctx.ShouldBind(req); err != nil && !stderrors.Is(err, io.EOF) {
				return nil, err
			}
		}
	}
	return req, nil
}

// 获取node列表
func (d *deployment) GetNodes(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		Cluster string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	clientset, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.node.read")
	if !ok {
		return
	}
	// 获取可调度节点列表（过滤暂停调度与带污点的节点）
	nodeNames, err := service.Deployment.GetSchedulableNodes(clientset)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 返回节点列表给前端界面
	ctx.JSON(http.StatusOK, gin.H{"nodes": nodeNames})
}

// 节点亲和
func (d *deployment) SetDeploymentNode(ctx *gin.Context) {
	req, err := bindDeploymentAffinityReq(ctx)
	if err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":   fmt.Sprintf("绑定参数失败, %v", err),
			"error": fmt.Sprintf("绑定参数失败, %v", err),
			"data":  nil,
		})
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "workload.write") {
		return
	}
	clientset, err := service.K8s.GetClient(req.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":   err.Error(),
			"error": err.Error(),
			"data":  nil,
		})
		return
	}

	deployName := req.targetDeployName()
	namespace := strings.TrimSpace(req.Namespace)
	appliedNodes, err := service.Deployment.SetDeploymentNodeAffinity(clientset, deployName, namespace, req.collectNodes())
	if err != nil {
		var valErr *service.AffinityValidationError
		if stderrors.As(err, &valErr) {
			ctx.JSON(http.StatusBadRequest, gin.H{
				"msg":   valErr.Error(),
				"error": valErr.Error(),
				"data":  nil,
			})
			return
		}
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{
				"msg":   "Deployment not found",
				"error": "Deployment not found",
				"data":  nil,
			})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":   err.Error(),
			"error": err.Error(),
			"data":  nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":     fmt.Sprintf("Deployment %s 节点亲和已更新", deployName),
		"message": fmt.Sprintf("Deployment %s updated", deployName),
		"data": gin.H{
			"deploymentName": deployName,
			"namespace":      namespace,
			"nodeNames":      appliedNodes,
		},
	})
}

// 去除节点亲和
func (d *deployment) RemoveDeploymentAffinity(ctx *gin.Context) {
	req, err := bindDeploymentAffinityReq(ctx)
	if err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":   fmt.Sprintf("绑定参数失败, %v", err),
			"error": fmt.Sprintf("绑定参数失败, %v", err),
			"data":  nil,
		})
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "workload.write") {
		return
	}
	clientset, err := service.K8s.GetClient(req.Cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":   err.Error(),
			"error": err.Error(),
			"data":  nil,
		})
		return
	}

	deployName := req.targetDeployName()
	namespace := strings.TrimSpace(req.Namespace)
	remainingNodes, err := service.Deployment.RemoveDeploymentNodeAffinity(clientset, deployName, namespace, req.collectNodes())
	if err != nil {
		var valErr *service.AffinityValidationError
		if stderrors.As(err, &valErr) {
			ctx.JSON(http.StatusBadRequest, gin.H{
				"msg":   valErr.Error(),
				"error": valErr.Error(),
				"data":  nil,
			})
			return
		}
		if errors.IsNotFound(err) {
			ctx.JSON(http.StatusNotFound, gin.H{
				"msg":   "Deployment not found",
				"error": "Deployment not found",
				"data":  nil,
			})
			return
		}
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":   err.Error(),
			"error": err.Error(),
			"data":  nil,
		})
		return
	}

	msg := fmt.Sprintf("Deployment %s 节点亲和已取消", deployName)
	if len(remainingNodes) > 0 {
		msg = fmt.Sprintf("Deployment %s 节点亲和已更新", deployName)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":     msg,
		"message": fmt.Sprintf("Deployment %s affinity removed", deployName),
		"data": gin.H{
			"deploymentName": deployName,
			"namespace":      namespace,
			"nodeNames":      remainingNodes,
		},
	})
}

// 获取deployment列表
// 获取deployment列表
func (d *deployment) GetDeployments(ctx *gin.Context) {
	ServeDeploymentsWithRBAC(ctx)
}

// 更新deployment 变量
func (d *deployment) UpdateDeploymentEnv(ctx *gin.Context) {
	params := new(struct {
		DeploymentName string `form:"deploymentName"`
		Namespace      string `form:"namespace"`
		Cluster        string `form:"cluster"`
		//Key            string            `form:"key"`
		//Value          string            `form:"value"`
		Env map[string]string `form:"env"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法
	err := service.Deployment.UpdateDeployEnv(client, params.Env, params.DeploymentName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Deployment变量成功",
		"data": nil,
	})
}

// 更新deployment hostAlias
func (d *deployment) UpdateDeploymentHostAlias(ctx *gin.Context) {
	// 修改参数结构以匹配请求格式
	params := new(struct {
		DeploymentName string `json:"deployment_name"`
		Namespace      string `json:"namespace"`
		Cluster        string `json:"Cluster"`
		HostAliasMap   []struct {
			IP        string   `json:"ip"`
			Hostnames []string `json:"hostnames"`
		} `json:"HostAliasMap"`
	})

	// 使用 ShouldBindJSON 因为请求是 JSON 格式
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}

	// 转换数据格式为 service 层期望的格式
	hostAliasMap := make(map[string][]string)
	for _, item := range params.HostAliasMap {
		hostAliasMap[item.IP] = item.Hostnames
	}

	// 归一化 Cluster/Namespace 后校验权限并获取 client
	clusterName := strings.TrimSpace(params.Cluster)
	targetNS := strings.TrimSpace(params.Namespace)
	client, ok := MustNamespaceClient(ctx, clusterName, targetNS, "workload.write")
	if !ok {
		return
	}

	// 调用service方法
	err := service.Deployment.AddHostAlias(client, hostAliasMap, params.DeploymentName, targetNS)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Deployment HostAlias成功",
		"data": nil,
	})
}

// 删除deployment 变量
func (d *deployment) DeleteDeploymentEnv(ctx *gin.Context) {
	// 绑定参数
	params := new(struct {
		DeploymentName string   `form:"deploymentName"`
		Namespace      string   `form:"namespace"`
		Cluster        string   `form:"cluster"`
		Env            []string `form:"env"` // 这里的 Env 传递要删除的环境变量名称列表
	})

	// 绑定请求参数
	if err := ctx.ShouldBind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}

	// 获取 Kubernetes 客户端
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}

	// 直接使用 params.Env 作为要删除的环境变量名称列表
	err := service.Deployment.DeleteDeployEnv(client, params.DeploymentName, params.Namespace, params.Env)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	// 返回成功响应
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "删除Deployment环境变量成功",
		"data": nil,
	})
}

// 更新deployment镜像
func (d *deployment) UpdateDeployImage(ctx *gin.Context) {
	params, ok := BindUpdateDeployImageReq(ctx)
	if !ok {
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	err := service.Deployment.UpdateDeployImage(client, params.DeploymentName, params.Namespace, params.ImageTag)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Deployment镜像成功",
		"data": nil,
	})
}

// // 更新deployment 资源
// func (d *deployment) UpdateDeploymentResources(ctx *gin.Context) {
// 	params := new(struct {
// 		DeploymentName string `form:"deploymentName"`
// 		Namespace      string `form:"namespace"`
// 		Cluster        string `form:"cluster"`
// 		Rcpu           string `form:"rcpu"`
// 		Rmem           string `form:"rmem"`
// 		Lcpu           string `form:"lcpu"`
// 		Lmem           string `form:"lmem"`
// 	})
// 	//绑定参数
// 	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
// 	if err := ctx.ShouldBindJSON(params); err != nil {
// 		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
// 		ctx.JSON(http.StatusBadRequest, gin.H{
// 			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
// 			"data": nil,
// 		})
// 		return
// 	}
// 	//获取client
// 	client, err := service.K8s.GetClient(params.Cluster)
// 	if err != nil {
// 		ctx.JSON(http.StatusInternalServerError, gin.H{
// 			"msg":  err.Error(),
// 			"data": nil,
// 		})
// 		return
// 	}
// 	//调用service方法
// 	err = service.Deployment.UpdateDeploymenResources(client, params.Rmem, params.Rcpu, params.Lmem, params.Lcpu, params.DeploymentName, params.Namespace)
// 	if err != nil {
// 		ctx.JSON(http.StatusInternalServerError, gin.H{
// 			"msg":  err.Error(),
// 			"data": nil,
// 			//"code": 90500, //业务状态
// 		})
// 		return
// 	}
// 	ctx.JSON(http.StatusOK, gin.H{
// 		"msg":  "更新Deployment资源成功",
// 		"data": nil,
// 	})
// }

// 获取deployment详情
func (d *deployment) GetDeploymentDetail(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		DeploymentName string `form:"deployment_name"`
		Namespace      string `form:"namespace"`
		Cluster        string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Deployment.GetDeploymentDetail(client, params.DeploymentName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	//测试更新pod使用
	//byte, _ := json.Marshal(data)
	//
	//ctx.JSON(http.StatusOK, gin.H{
	//	"msg": "获取Deployment详情成功",
	//	"data": string(byte),
	//})
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Deployment详情成功",
		"data": data,
	})
}

// 获取deployment状态
func (d *deployment) GetDeploymentStatus(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		DeploymentName string `form:"deployment_name"`
		Namespace      string `form:"namespace"`
		Cluster        string `form:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Deployment.GetDeploymentStatus(client, params.DeploymentName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	//测试更新pod使用
	//byte, _ := json.Marshal(data)
	//
	//ctx.JSON(http.StatusOK, gin.H{
	//	"msg": "获取Deployment详情成功",
	//	"data": string(byte),
	//})
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Deployment状态成功",
		"data": data,
	})
}

// GetDeploymentTagAndStatus 批量获取 Deployment 的镜像 Tag 与就绪状态
func (d *deployment) GetDeploymentTagAndStatus(ctx *gin.Context) {
	params := new(struct {
		Names     string `form:"names"`
		Namespace string `form:"namespace"`
		Cluster   string `form:"cluster"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.read")
	if !ok {
		return
	}
	data, err := service.Deployment.GetDeploymentTagAndStatus(client, params.Names, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取Deployment Tag与状态成功",
		"data": data,
	})
}

// 删除deployment
func (d *deployment) DeleteDeployment(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		DeploymentName string `json:"deployment_name"`
		Namespace      string `json:"namespace"`
		Cluster        string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err := service.Deployment.DeleteDeployment(client, params.DeploymentName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "删除Deployment成功",
		"data": nil,
	})
}

// 更新deployment
func (d *deployment) UpdateDeployment(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		Namespace string `json:"namespace"`
		Content   string `json:"content"`
		Cluster   string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err := service.Deployment.UpdateDeployment(client, params.Namespace, params.Content)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Deployment成功",
		"data": nil,
	})
}

// 调整deployment副本数
func (d *deployment) ScaleDeployment(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		DeploymentName string `json:"deployment_name"`
		ScaleNum       int    `json:"scale_num"`
		Namespace      string `json:"namespace"`
		Cluster        string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	data, err := service.Deployment.ScaleDeployment(client, params.DeploymentName, params.Namespace, params.ScaleNum)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "调整Deployment副本数成功",
		"data": data,
	})
}

// 重启deployment
func (d *deployment) RestartDeployment(ctx *gin.Context) {
	//接收参数,匿名结构体，get请求为form格式，其他请求为json格式
	params := new(struct {
		DeploymentName string `json:"deployment_name"`
		Namespace      string `json:"namespace"`
		Cluster        string `json:"cluster"`
	})
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err := service.Deployment.RestartDeployment(client, params.DeploymentName, params.Namespace)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "重启Deployment成功",
		"data": nil,
	})
}

// 更新deployment健康检查时间
func (d *deployment) UpdateDeploymentHealthCheck(ctx *gin.Context) {
	params := new(struct {
		DeploymentName      string `json:"deploymentName"`
		Namespace           string `json:"namespace"`
		Cluster             string `json:"cluster"`
		InitialDelaySeconds int32  `json:"initialDelaySeconds"`
		TimeoutSeconds      int32  `json:"timeoutSeconds"`
		PeriodSeconds       int32  `json:"periodSeconds"`
	})
	//绑定参数
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法
	err := service.Deployment.UpdateDeploymentHealthCheck(client, params.DeploymentName, params.Namespace, params.InitialDelaySeconds, params.TimeoutSeconds, params.PeriodSeconds)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新Deployment健康检查时间成功",
		"data": nil,
	})
}

// 批量更新deployment配置
func (d *deployment) BatchUpdateDeployment(ctx *gin.Context) {
	params := new(struct {
		DeploymentName string                 `json:"deployment_name"`
		Namespace      string                 `json:"namespace"`
		Cluster        string                 `json:"cluster"`
		Updates        map[string]interface{} `json:"updates"`
	})
	//绑定参数
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, params.Cluster, params.Namespace, "workload.write")
	if !ok {
		return
	}
	//调用service方法
	err := service.Deployment.BatchUpdateDeployment(client, params.DeploymentName, params.Namespace, params.Updates)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "批量更新Deployment配置成功",
		"data": nil,
	})
}

// 创建deployment
func (d *deployment) CreateDeployment(ctx *gin.Context) {
	var (
		deployCreate = new(service.DeployCreate)
		err          error
	)
	//绑定参数
	//form格式使用ctx.Bind方法，json格式使用ctx.ShouldBindJSON方法
	if err := ctx.ShouldBindJSON(deployCreate); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}
	//获取client
	client, ok := MustNamespaceClient(ctx, deployCreate.Cluster, FirstNonEmptyTrimmed(deployCreate.Namespace, "default"), "workload.write")
	if !ok {
		return
	}
	//调用service方法，获取列表
	err = service.Deployment.CreateDeployment(client, deployCreate)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
			//"code": 90500, //业务状态
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "创建Deployment成功",
		"data": nil,
	})
}

// 获取节点污点信息
func (d *deployment) GetNodeTaints(ctx *gin.Context) {
	params := new(struct {
		NodeName string `form:"node_name"`
		Cluster  string `form:"cluster"`
	})

	if err := ctx.Bind(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}

	clientset, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.node.read")
	if !ok {
		return
	}

	taints, err := service.GetNodeTaints(clientset, params.NodeName)
	if err != nil {
		writeNodeOpError(ctx, params.NodeName, "获取节点信息", err)
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取节点污点成功",
		"data": taints,
	})
}

// 去除节点污点
func (d *deployment) RemoveNodeTaint(ctx *gin.Context) {
	params := new(struct {
		NodeName string `json:"node_name"`
		Cluster  string `json:"cluster"`
		TaintKey string `json:"taint_key"` // 要删除的污点key，如果为空则删除所有非受保护污点
		Effect   string `json:"effect"`    // 可选：污点效果(NoSchedule/PreferNoSchedule/NoExecute)
	})

	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error(fmt.Sprintf("绑定参数失败, %v\n", err))
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  fmt.Sprintf("绑定参数失败, %v\n", err),
			"data": nil,
		})
		return
	}

	clientset, ok := MustClusterPermClient(ctx, params.Cluster, "cluster.node.write")
	if !ok {
		return
	}

	res, err := service.RemoveNodeTaint(clientset, params.NodeName, params.TaintKey, params.Effect)
	if err != nil {
		writeNodeOpError(ctx, params.NodeName, "更新节点", err)
		return
	}

	if res.Removed == 0 {
		msg := "未找到匹配的污点"
		if params.TaintKey != "" {
			msg = fmt.Sprintf("未找到匹配的污点 (Key=%s", params.TaintKey)
			if params.Effect != "" {
				msg += fmt.Sprintf(", Effect=%s", params.Effect)
			}
			msg += ")"
		}
		ctx.JSON(http.StatusOK, gin.H{
			"msg":  msg,
			"data": res,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  fmt.Sprintf("成功删除 %d 个污点", res.Removed),
		"data": res,
	})
}
