package controller

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
)

// CRD 自定义资源（CRD / CR）发现与全生命周期管理控制器
var CRD crdController

type crdController struct{}

func crdErrorStatus(err error) int {
	switch {
	case errors.Is(err, service.ErrCRConflict) || apierrors.IsConflict(err):
		return http.StatusConflict
	case errors.Is(err, service.ErrCRDForbidden) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		return http.StatusForbidden
	case apierrors.IsNotFound(err):
		return http.StatusNotFound
	case errors.Is(err, service.ErrCRDValidation) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// ListCRDs 列出集群全部自定义资源定义及实例计数
func (c *crdController) ListCRDs(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster"`
		Namespace string `form:"namespace"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	items, err := service.CRD.ListCRDsWithAuth(params.Cluster, params.Namespace, middle.GetPrincipal(ctx))
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取自定义资源定义列表成功", "data": items})
}

// GetCRDDetail 获取单个 CRD 详情、OpenAPIV3Schema 与骨架模板 YAML
func (c *crdController) GetCRDDetail(ctx *gin.Context) {
	params := new(struct {
		Cluster string `form:"cluster"`
		CRD     string `form:"crd"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	detail, err := service.CRD.GetCRDDetailWithAuth(params.Cluster, params.CRD, middle.GetPrincipal(ctx))
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取自定义资源定义详情成功", "data": detail})
}

// ListCRItems 列出某 CRD 下的实例，含动态列、归一化状态与全量状态分布统计
func (c *crdController) ListCRItems(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster"`
		CRD       string `form:"crd"`
		Namespace string `form:"namespace"`
		Keyword   string `form:"keyword"`
		Status    string `form:"status"`
		Page      int    `form:"page"`
		Limit     int    `form:"limit"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	resp, err := service.CRD.ListCRItemsWithAuth(
		params.Cluster,
		params.CRD,
		params.Namespace,
		params.Keyword,
		params.Status,
		params.Page,
		params.Limit,
		middle.GetPrincipal(ctx),
	)
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取自定义资源实例列表成功", "data": resp})
}

// GetCRItemDetail 获取单个 CR 实例详情（含剥离 managedFields 的 CleanYAML 与 RawYAML）
func (c *crdController) GetCRItemDetail(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster"`
		CRD       string `form:"crd"`
		Namespace string `form:"namespace"`
		Name      string `form:"name"`
	})
	if err := ctx.Bind(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	detail, err := service.CRD.GetCRItemDetailWithAuth(params.Cluster, params.CRD, params.Namespace, params.Name, middle.GetPrincipal(ctx))
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	p := middle.GetPrincipal(ctx)
	if middle.IsReadonly(ctx) || (p != nil && !service.PrincipalHasNamespacePerm(p, params.Cluster, detail.Namespace, "secret.value.read")) {
		detail = service.RedactSensitiveCRDetail(detail)
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取自定义资源实例详情成功", "data": detail})
}

// CreateCRItem 创建单个 CR 实例
func (c *crdController) CreateCRItem(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `json:"cluster"`
		CRD       string `json:"crd"`
		Namespace string `json:"namespace"`
		Yaml      string `json:"yaml"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	created, err := service.CRD.CreateCRItemWithAuth(params.Cluster, params.CRD, params.Namespace, params.Yaml, middle.GetPrincipal(ctx))
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "创建自定义资源成功", "data": created})
}

// UpdateCRItem 在线修改 CR 实例 YAML（含 generation 乐观锁防假 409）
func (c *crdController) UpdateCRItem(ctx *gin.Context) {
	params := new(struct {
		Cluster             string `json:"cluster"`
		CRD                 string `json:"crd"`
		Namespace           string `json:"namespace"`
		Name                string `json:"name"`
		Yaml                string `json:"yaml"`
		BaseGeneration      int64  `json:"base_generation"`
		BaseResourceVersion string `json:"base_resource_version"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	updated, err := service.CRD.UpdateCRItemWithAuth(
		params.Cluster,
		params.CRD,
		params.Namespace,
		params.Name,
		params.Yaml,
		params.BaseGeneration,
		params.BaseResourceVersion,
		middle.GetPrincipal(ctx),
	)
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新自定义资源成功", "data": updated})
}

// UpdateCRItemMetadata 快捷修改 CR 实例的 Labels 与 Annotations
func (c *crdController) UpdateCRItemMetadata(ctx *gin.Context) {
	params := new(struct {
		Cluster     string            `json:"cluster"`
		CRD         string            `json:"crd"`
		Namespace   string            `json:"namespace"`
		Name        string            `json:"name"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	})
	if err := ctx.ShouldBindJSON(params); err != nil {
		logger.Error("Bind请求参数失败, " + err.Error())
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	updated, err := service.CRD.UpdateCRItemMetadataWithAuth(
		params.Cluster,
		params.CRD,
		params.Namespace,
		params.Name,
		params.Labels,
		params.Annotations,
		middle.GetPrincipal(ctx),
	)
	if err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "更新自定义资源元数据成功", "data": updated})
}

// DeleteCRItem 删除单个 CR 实例
func (c *crdController) DeleteCRItem(ctx *gin.Context) {
	params := new(struct {
		Cluster   string `form:"cluster" json:"cluster"`
		CRD       string `form:"crd" json:"crd"`
		Namespace string `form:"namespace" json:"namespace"`
		Name      string `form:"name" json:"name"`
	})
	if ctx.Request.ContentLength > 0 {
		_ = ctx.ShouldBindJSON(params)
	}
	if params.CRD == "" {
		params.CRD = ctx.Query("crd")
	}
	if params.Cluster == "" {
		params.Cluster = ctx.Query("cluster")
	}
	if params.Namespace == "" {
		params.Namespace = ctx.Query("namespace")
	}
	if params.Name == "" {
		params.Name = ctx.Query("name")
	}
	if err := service.CRD.DeleteCRItemWithAuth(params.Cluster, params.CRD, params.Namespace, params.Name, middle.GetPrincipal(ctx)); err != nil {
		ctx.JSON(crdErrorStatus(err), gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "删除自定义资源成功", "data": nil})
}
