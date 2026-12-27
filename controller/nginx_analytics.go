package controller

import (
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// NginxAnalytics 原生 ClickHouse Nginx 流量深度分析只读控制器
var NginxAnalytics nginxAnalyticsController

type nginxAnalyticsController struct {
	svc *service.NginxAnalyticsService
}

func (n *nginxAnalyticsController) analyticsService() *service.NginxAnalyticsService {
	if n != nil && n.svc != nil {
		return n.svc
	}
	return service.GetDefaultNginxAnalyticsService()
}

// GetOptions GET /api/k8s/monitor/nginx-analytics/options
func (n *nginxAnalyticsController) GetOptions(ctx *gin.Context) {
	filter, ok := bindNginxAnalyticsFilter(ctx)
	if !ok {
		return
	}
	data, err := n.analyticsService().GetOptions(ctx.Request.Context(), filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取 Nginx 流量分析筛选项失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 Nginx 流量分析筛选项成功",
		"data": data,
	})
}

// GetOverview GET /api/k8s/monitor/nginx-analytics/overview
func (n *nginxAnalyticsController) GetOverview(ctx *gin.Context) {
	filter, ok := bindNginxAnalyticsFilter(ctx)
	if !ok {
		return
	}
	data, err := n.analyticsService().GetOverview(ctx.Request.Context(), filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取 Nginx 流量全景总览失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 Nginx 流量全景总览成功",
		"data": data,
	})
}

// GetUpstreams GET /api/k8s/monitor/nginx-analytics/upstreams
func (n *nginxAnalyticsController) GetUpstreams(ctx *gin.Context) {
	filter, ok := bindNginxAnalyticsFilter(ctx)
	if !ok {
		return
	}
	data, err := n.analyticsService().GetUpstreams(ctx.Request.Context(), filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取网关节点与后端上游统计失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取网关节点与后端上游统计成功",
		"data": data,
	})
}

// GetURIs GET /api/k8s/monitor/nginx-analytics/uris
func (n *nginxAnalyticsController) GetURIs(ctx *gin.Context) {
	filter, ok := bindNginxAnalyticsFilter(ctx)
	if !ok {
		return
	}
	data, err := n.analyticsService().GetURIs(ctx.Request.Context(), filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取接口排行与慢错样本失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取接口排行与慢错样本成功",
		"data": data,
	})
}

// GetClients GET /api/k8s/monitor/nginx-analytics/clients
func (n *nginxAnalyticsController) GetClients(ctx *gin.Context) {
	filter, ok := bindNginxAnalyticsFilter(ctx)
	if !ok {
		return
	}
	data, err := n.analyticsService().GetClients(ctx.Request.Context(), filter)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取访客 IP 与地域终端画像失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取访客 IP 与地域终端画像成功",
		"data": data,
	})
}

func bindNginxAnalyticsFilter(ctx *gin.Context) (service.NginxAnalyticsFilter, bool) {
	startSec, err := parseOptionalUnixSec(ctx.Query("start"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "start 参数格式错误: " + err.Error(), "data": nil})
		return service.NginxAnalyticsFilter{}, false
	}
	endSec, err := parseOptionalUnixSec(ctx.Query("end"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "end 参数格式错误: " + err.Error(), "data": nil})
		return service.NginxAnalyticsFilter{}, false
	}
	stepSec, err := parseAnalyticsStepParam(ctx.Query("step"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "step 参数格式错误: " + err.Error(), "data": nil})
		return service.NginxAnalyticsFilter{}, false
	}

	limit := 50
	if rawLimit := strings.TrimSpace(ctx.Query("limit")); rawLimit != "" {
		v, lErr := strconv.Atoi(rawLimit)
		if lErr != nil || v <= 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "limit 参数必须为正整数", "data": nil})
			return service.NginxAnalyticsFilter{}, false
		}
		limit = v
	}

	return service.NginxAnalyticsFilter{
		Start:     startSec,
		End:       endSec,
		TimeRange: ctx.DefaultQuery("time_range", "1h"),
		Step:      stepSec,
		ServerIP:  ctx.Query("server_ip"),
		Domain:    ctx.Query("domain"),
		Status:    ctx.Query("status"),
		Path:      ctx.Query("path"),
		URIMode:   ctx.DefaultQuery("uri_mode", "path"),
		ClientIP:  ctx.Query("client_ip"),
		GroupBy:   ctx.DefaultQuery("group_by", "path"),
		SortBy:    ctx.DefaultQuery("sort_by", "pv"),
		Limit:     limit,
		NoCache:   service.ParseNoCache(ctx.Query("nocache")),
	}, true
}

func parseAnalyticsStepParam(raw string) (int64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "0" || s == "auto" {
		return 0, nil
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil {
		if sec < 0 {
			return 0, strconv.ErrSyntax
		}
		return sec, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return int64(d.Seconds()), nil
	}
	return 0, strconv.ErrSyntax
}
