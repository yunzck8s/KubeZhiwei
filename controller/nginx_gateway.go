package controller

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"
)

// NginxGateway 提供多集群 Nginx 网关配置编排与 TLS 证书管理 HTTP 处理器。
var NginxGateway nginxGatewayAPI

type nginxGatewayAPI struct{}

type ngwTargetReq struct {
	Cluster     string `form:"cluster" json:"cluster"`
	Namespace   string `form:"namespace" json:"namespace"`
	ReleaseName string `form:"release_name" json:"release_name"`
	Name        string `form:"name" json:"name"`
	CertName    string `form:"cert_name" json:"cert_name"`
	SecretName  string `form:"secret_name" json:"secret_name"`
	Enabled     *bool  `json:"enabled"`
	DeleteCR    *bool  `form:"delete_cr" json:"delete_cr"`
}

func respondNGWBadRequest(ctx *gin.Context, msg string) {
	ctx.JSON(http.StatusBadRequest, gin.H{"msg": msg, "data": nil})
}

func respondNGWResult(ctx *gin.Context, msg string, data any, err error) {
	if err != nil {
		respondMarketError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": msg, "data": data})
}

func bindNGWReleaseQuery(ctx *gin.Context, perm string) (*store.Principal, string, string, string, bool) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return nil, "", "", "", false
	}
	cl, ns := strings.TrimSpace(ctx.Query("cluster")), strings.TrimSpace(ctx.Query("namespace"))
	rel := FirstNonEmptyTrimmed(ctx.Query("release_name"), ctx.Query("name"))
	if ns == "" || rel == "" {
		respondNGWBadRequest(ctx, "namespace 与 release_name 不能为空")
		return nil, "", "", "", false
	}
	if !RequireNamespacePerm(ctx, cl, ns, perm) {
		return nil, "", "", "", false
	}
	return p, cl, ns, rel, true
}

func requireNGWReleaseWrite(ctx *gin.Context, cluster, ns, rel string) (string, string, string, bool) {
	cl, nsp, relName := strings.TrimSpace(cluster), strings.TrimSpace(ns), strings.TrimSpace(rel)
	if nsp == "" || relName == "" {
		respondNGWBadRequest(ctx, "namespace 与 release_name 不能为空")
		return "", "", "", false
	}
	if !RequireNamespacePerm(ctx, cl, nsp, "helm.write") {
		return "", "", "", false
	}
	return cl, nsp, relName, true
}

func bindNGWJSONTarget(ctx *gin.Context, perms ...string) (*store.Principal, ngwTargetReq, bool) {
	var req ngwTargetReq
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok || !bindMarketJSON(ctx, &req, false) {
		return nil, req, false
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Namespace = strings.TrimSpace(req.Namespace)
	req.ReleaseName = FirstNonEmptyTrimmed(req.ReleaseName, req.Name)
	if req.Namespace == "" {
		respondNGWBadRequest(ctx, "namespace 不能为空")
		return nil, req, false
	}
	if len(perms) > 0 && !RequireNamespaceAnyPerm(ctx, req.Cluster, req.Namespace, perms...) {
		return nil, req, false
	}
	return p, req, true
}

// ListInstances GET /api/k8s/nginx-gateway/instances
func (n *nginxGatewayAPI) ListInstances(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	items, err := service.NginxGateway.ListInstances(ctx.Request.Context(), strings.TrimSpace(ctx.Query("cluster")), p)
	if err == nil && items == nil {
		items = make([]service.NginxGatewayInstanceSummary, 0)
	}
	respondNGWResult(ctx, "获取 Nginx 网关实例列表成功", items, err)
}

// GetDetail GET /api/k8s/nginx-gateway/detail
func (n *nginxGatewayAPI) GetDetail(ctx *gin.Context) {
	p, cl, ns, rel, ok := bindNGWReleaseQuery(ctx, "helm.read")
	if !ok {
		return
	}
	detail, err := service.NginxGateway.GetDetail(ctx.Request.Context(), cl, ns, rel, p)
	respondNGWResult(ctx, "获取 Nginx 网关详情成功", detail, err)
}

// Preview POST /api/k8s/nginx-gateway/preview
func (n *nginxGatewayAPI) Preview(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.NginxGatewayPreviewRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if req.Cluster, req.Namespace, req.ReleaseName, ok = requireNGWReleaseWrite(ctx, req.Cluster, req.Namespace, req.ReleaseName); !ok {
		return
	}
	req.Principal = p
	res, err := service.NginxGateway.Preview(ctx.Request.Context(), req)
	respondNGWResult(ctx, "生成 Nginx 网关配置预览成功", res, err)
}

// Apply POST /api/k8s/nginx-gateway/apply
func (n *nginxGatewayAPI) Apply(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.NginxGatewayApplyRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if req.Cluster, req.Namespace, req.ReleaseName, ok = requireNGWReleaseWrite(ctx, req.Cluster, req.Namespace, req.ReleaseName); !ok {
		return
	}
	req.Principal = p
	res, err := service.NginxGateway.Apply(ctx.Request.Context(), req)
	respondNGWResult(ctx, "应用 Nginx 网关配置成功", res, err)
}

// GetHistory GET /api/k8s/nginx-gateway/history
func (n *nginxGatewayAPI) GetHistory(ctx *gin.Context) {
	p, cl, ns, rel, ok := bindNGWReleaseQuery(ctx, "helm.read")
	if !ok {
		return
	}
	items, err := service.NginxGateway.GetHistory(ctx.Request.Context(), cl, ns, rel, p)
	if err == nil && items == nil {
		items = make([]service.HelmReleaseSummary, 0)
	}
	respondNGWResult(ctx, "获取 Nginx 网关发布历史成功", items, err)
}

// Rollback POST /api/k8s/nginx-gateway/rollback
func (n *nginxGatewayAPI) Rollback(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.NginxGatewayRollbackRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	if req.Revision <= 0 {
		respondNGWBadRequest(ctx, "namespace、release_name 必填且 revision > 0")
		return
	}
	if req.Cluster, req.Namespace, req.ReleaseName, ok = requireNGWReleaseWrite(ctx, req.Cluster, req.Namespace, req.ReleaseName); !ok {
		return
	}
	req.Principal = p
	res, err := service.NginxGateway.Rollback(ctx.Request.Context(), req)
	respondNGWResult(ctx, "回滚 Nginx 网关配置成功", res, err)
}

// ReloadDaemonSet POST /api/k8s/nginx-gateway/reload
func (n *nginxGatewayAPI) ReloadDaemonSet(ctx *gin.Context) {
	p, req, ok := bindNGWJSONTarget(ctx, "helm.write", "workload.write")
	if !ok {
		return
	}
	if req.ReleaseName == "" {
		respondNGWBadRequest(ctx, "namespace 与 release_name 不能为空")
		return
	}
	res, err := service.NginxGateway.ReloadDaemonSet(ctx.Request.Context(), req.Cluster, req.Namespace, req.ReleaseName, p)
	respondNGWResult(ctx, "已触发 Nginx 网关 DaemonSet 零中断重载", res, err)
}

// SetAutoReload PUT /api/k8s/nginx-gateway/auto-reload
func (n *nginxGatewayAPI) SetAutoReload(ctx *gin.Context) {
	p, req, ok := bindNGWJSONTarget(ctx, "helm.write", "workload.write")
	if !ok {
		return
	}
	if req.ReleaseName == "" || req.Enabled == nil {
		respondNGWBadRequest(ctx, "namespace、release_name 与 enabled 不能为空")
		return
	}
	err := service.NginxGateway.SetAutoReload(ctx.Request.Context(), req.Cluster, req.Namespace, req.ReleaseName, *req.Enabled, p)
	respondNGWResult(ctx, "更新证书自动重载开关成功", gin.H{"enabled": *req.Enabled}, err)
}

// ListCertificates GET /api/k8s/nginx-gateway/certificates
func (n *nginxGatewayAPI) ListCertificates(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cl, ns, scope := strings.TrimSpace(ctx.Query("cluster")), strings.TrimSpace(ctx.Query("namespace")), strings.TrimSpace(ctx.Query("scope"))
	if scope != "all" && ns != "" && !RequireNamespacePerm(ctx, cl, ns, "helm.read") {
		return
	}
	res, err := service.NginxGateway.ListCertificates(ctx.Request.Context(), cl, ns, scope, p)
	respondNGWResult(ctx, "获取 TLS 证书列表成功", res, err)
}

// ListCertIssuers GET /api/k8s/nginx-gateway/cert-issuers
func (n *nginxGatewayAPI) ListCertIssuers(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	cl, ns := strings.TrimSpace(ctx.Query("cluster")), strings.TrimSpace(ctx.Query("namespace"))
	if ns == "" {
		respondNGWBadRequest(ctx, "namespace 不能为空")
		return
	}
	if !RequireNamespacePerm(ctx, cl, ns, "helm.read") {
		return
	}
	res, err := service.NginxGateway.ListCertIssuers(ctx.Request.Context(), cl, ns, p)
	respondNGWResult(ctx, "获取证书发行者列表成功", res, err)
}

// UpsertCertificate POST /api/k8s/nginx-gateway/certificates
func (n *nginxGatewayAPI) UpsertCertificate(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req service.NginxCertUpsertRequest
	if !bindMarketJSON(ctx, &req, false) {
		return
	}
	req.Cluster, req.Namespace, req.SecretName = strings.TrimSpace(req.Cluster), strings.TrimSpace(req.Namespace), strings.TrimSpace(req.SecretName)
	if req.Namespace == "" || req.SecretName == "" {
		respondNGWBadRequest(ctx, "namespace 与 secret_name 不能为空")
		return
	}
	if !RequireNamespacePerm(ctx, req.Cluster, req.Namespace, "secret.write") {
		return
	}
	req.Principal = p
	res, err := service.NginxGateway.UpsertCertificate(ctx.Request.Context(), req)
	respondNGWResult(ctx, "保存 TLS 证书成功", res, err)
}

// RenewCertificate POST /api/k8s/nginx-gateway/certificates/renew
func (n *nginxGatewayAPI) RenewCertificate(ctx *gin.Context) {
	p, req, ok := bindNGWJSONTarget(ctx, "secret.write")
	if !ok {
		return
	}
	certName := FirstNonEmptyTrimmed(req.Name, req.CertName)
	if certName == "" {
		respondNGWBadRequest(ctx, "namespace 与 name 不能为空")
		return
	}
	err := service.NginxGateway.RenewCertificate(ctx.Request.Context(), req.Cluster, req.Namespace, certName, p)
	respondNGWResult(ctx, "已触发证书续签", gin.H{"renewed": true, "name": certName}, err)
}

// DeleteCertificate DELETE /api/k8s/nginx-gateway/certificates
func (n *nginxGatewayAPI) DeleteCertificate(ctx *gin.Context) {
	p, ok := requireAuthenticatedPrincipal(ctx)
	if !ok {
		return
	}
	var req ngwTargetReq
	if err := ctx.ShouldBindQuery(&req); err != nil {
		respondNGWBadRequest(ctx, fmt.Sprintf("参数解析失败: %v", err))
		return
	}
	if ctx.Request != nil && ctx.Request.Body != nil && ctx.Request.ContentLength != 0 {
		var body ngwTargetReq
		if !bindMarketJSON(ctx, &body, true) {
			return
		}
		req.Cluster = FirstNonEmptyTrimmed(req.Cluster, body.Cluster)
		req.Namespace = FirstNonEmptyTrimmed(req.Namespace, body.Namespace)
		req.SecretName = FirstNonEmptyTrimmed(req.SecretName, body.SecretName)
		req.Name = FirstNonEmptyTrimmed(req.Name, body.Name)
		if body.DeleteCR != nil {
			req.DeleteCR = body.DeleteCR
		}
	}
	cl, ns, secName := strings.TrimSpace(req.Cluster), strings.TrimSpace(req.Namespace), FirstNonEmptyTrimmed(req.SecretName, req.Name)
	if ns == "" || secName == "" {
		respondNGWBadRequest(ctx, "namespace 与 secret_name 不能为空")
		return
	}
	if !RequireNamespacePerm(ctx, cl, ns, "secret.write") {
		return
	}
	deleteCR := req.DeleteCR != nil && *req.DeleteCR
	err := service.NginxGateway.DeleteCertificate(ctx.Request.Context(), cl, ns, secName, deleteCR, p)
	respondNGWResult(ctx, "删除 TLS 证书成功", gin.H{"deleted": true, "secret_name": secName}, err)
}
