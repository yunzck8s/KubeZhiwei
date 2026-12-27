package controller

import (
	"errors"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

var NginxMonitor nginxMonitor

type nginxMonitor struct {
	slaSettings    *service.SLASettingsManager
	releaseChecker *service.ReleaseChecker
}

func (n *nginxMonitor) settingsManager() *service.SLASettingsManager {
	if n != nil && n.slaSettings != nil {
		return n.slaSettings
	}
	return service.GlobalSLASettings()
}

func (n *nginxMonitor) checkerForRelease() *service.ReleaseChecker {
	if n != nil && n.releaseChecker != nil {
		return n.releaseChecker
	}
	return service.GlobalReleaseChecker()
}

func (*nginxMonitor) requireClickHouse(ctx *gin.Context) *service.ClickHouseService {
	ch := service.GetClickHouse()
	if ch == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"code": 500,
			"msg":  "ClickHouse 连接未建立，网站监控不可用",
			"data": nil,
		})
		return nil
	}
	return ch
}

// GetMonitorOverview 获取特定时间范围、域名、接口路径或微服务的监控概览
func (n *nginxMonitor) GetMonitorOverview(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	path := ctx.Query("path")
	serviceName := strings.TrimSpace(ctx.Query("service"))
	timeRange := ctx.DefaultQuery("time_range", "1h")
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))

	var (
		data *service.MonitorOverview
		err  error
	)
	if serviceName != "" && path == "" {
		reqCtx = service.WithSLAServiceHint(reqCtx, serviceName)
		var paths []string
		paths, err = ch.GetServicePaths(reqCtx, domain, serviceName, timeRange)
		if err == nil {
			data, err = ch.GetOverviewWithPathsContext(reqCtx, domain, "", paths, true, timeRange)
		}
	} else {
		data, err = ch.GetOverviewContext(reqCtx, domain, path, timeRange)
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取网站监控概览成功",
		"data": data,
	})
}

// GetMonitorTrend 获取特定时间范围、域名、接口路径或微服务的趋势图数据
func (n *nginxMonitor) GetMonitorTrend(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	path := ctx.Query("path")
	serviceName := strings.TrimSpace(ctx.Query("service"))
	timeRange := ctx.DefaultQuery("time_range", "1h")
	step := ctx.Query("step")
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))

	var (
		data []service.TrendDataPoint
		err  error
	)
	if serviceName != "" && path == "" {
		reqCtx = service.WithSLAServiceHint(reqCtx, serviceName)
		var paths []string
		paths, err = ch.GetServicePaths(reqCtx, domain, serviceName, timeRange)
		if err == nil {
			data, err = ch.GetTrendWithPathsContext(reqCtx, domain, "", paths, true, timeRange, step)
		}
	} else {
		data, err = ch.GetTrendContext(reqCtx, domain, path, timeRange, step)
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取网站监控趋势成功",
		"data": data,
	})
}

// GetMonitorTop 获取特定时间范围、域名和接口路径的 Slow / Error Top10 接口
func (n *nginxMonitor) GetMonitorTop(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	path := ctx.Query("path")
	timeRange := ctx.DefaultQuery("time_range", "1h")
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))

	data, err := ch.GetTopContext(reqCtx, domain, path, timeRange)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取网站监控 Top 接口成功",
		"data": data,
	})
}

// GetMonitorInterfaces 获取接口级 SLO 明细列表（支持按 domain、service 与精确 path 筛选）
func (n *nginxMonitor) GetMonitorInterfaces(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	serviceName := strings.TrimSpace(ctx.Query("service"))
	path := strings.TrimSpace(ctx.Query("path"))
	timeRange := ctx.DefaultQuery("time_range", "1h")
	limit, _ := strconv.Atoi(ctx.DefaultQuery("limit", "100"))
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))

	data, err := ch.GetInterfaceSLOsWithPathContext(reqCtx, domain, serviceName, path, timeRange, limit)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取接口 SLO 明细成功",
		"data": data,
	})
}

// GetMonitorServices 获取微服务级 SLA 明细列表（自动归属网关/Nacos/自定义前缀并反查 K8s Deployment）
func (n *nginxMonitor) GetMonitorServices(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	timeRange := ctx.DefaultQuery("time_range", "24h")
	limit, _ := strconv.Atoi(ctx.DefaultQuery("limit", "100"))
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))

	data, err := ch.GetServiceSLOsContext(reqCtx, domain, timeRange, limit)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取服务级 SLA 明细成功",
		"data": data,
	})
}

// GetMonitorServiceRelease 查询指定微服务在最近 N 小时（默认 24h）内是否有 K8s Deployment 发布变更
func (n *nginxMonitor) GetMonitorServiceRelease(ctx *gin.Context) {
	serviceName := strings.TrimSpace(ctx.Query("service"))
	if serviceName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "参数 service 不能为空",
			"data": nil,
		})
		return
	}
	namespace := strings.TrimSpace(ctx.Query("namespace"))
	deployment := strings.TrimSpace(ctx.Query("deployment"))
	hours, _ := strconv.Atoi(ctx.Query("hours"))
	if hours <= 0 {
		hours = n.settingsManager().Get().OpsReleaseLookbackHours
	}
	res := n.checkerForRelease().CheckRecentReleaseWithHint(ctx.Request.Context(), serviceName, deployment, namespace, hours)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取服务近期发布记录成功",
		"data": res,
	})
}

// GetMonitorBurnRate 获取多窗口多燃烧率评估结果
func (n *nginxMonitor) GetMonitorBurnRate(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	path := ctx.Query("path")

	data, err := ch.GetBurnRateWindowsContext(ctx.Request.Context(), domain, path)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取燃烧率窗口成功",
		"data": data,
	})
}

// GetMonitorAlertEval 获取 6 条新 SLA 告警规则的实时评估态势
func (n *nginxMonitor) GetMonitorAlertEval(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}
	domain := ctx.Query("domain")
	alertSvc := service.GetNginxAlert()
	if alertSvc == nil {
		alertSvc = service.NewNginxMonitorAlertService(ch, nil, nil, nil)
	}
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))
	data, err := alertSvc.EvaluateCurrentRules(reqCtx, domain)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 SLA 告警规则态势成功",
		"data": data,
	})
}

// GetMonitorRequests 分页查询单请求明细 (接口或微服务 SLA 下钻)
func (n *nginxMonitor) GetMonitorRequests(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	path := ctx.Query("path")
	serviceName := strings.TrimSpace(ctx.Query("service"))
	timeRange := ctx.DefaultQuery("time_range", "1h")
	onlyErrors := ctx.Query("errors") == "1" || ctx.Query("errors") == "true"
	page, _ := strconv.Atoi(ctx.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(ctx.DefaultQuery("limit", "20"))

	start, end, err := service.ParseTimeRange(timeRange)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	var data *service.RequestLogsResponse
	if serviceName != "" && path == "" {
		var paths []string
		paths, err = ch.GetServicePaths(ctx.Request.Context(), domain, serviceName, timeRange)
		if err == nil {
			data, err = ch.GetRequestLogsWithPathsContext(ctx.Request.Context(), domain, "", paths, true, start, end, onlyErrors, page, limit)
		}
	} else {
		data, err = ch.GetRequestLogsContext(ctx.Request.Context(), domain, path, start, end, onlyErrors, page, limit)
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取请求明细成功",
		"data": data,
	})
}

// GetMonitorDomains 获取可用域名列表 (只返回真实域名，排查扫描器噪声)
func (n *nginxMonitor) GetMonitorDomains(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))
	data, err := ch.GetMonitorDomainsContext(reqCtx)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取域名列表成功",
		"data": data,
	})
}

// GetMonitorPaths 获取可用接口路径列表 (支持按域名做级联筛选)
func (n *nginxMonitor) GetMonitorPaths(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	domain := ctx.Query("domain")
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))
	data, err := ch.GetMonitorPathsContext(reqCtx, domain)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取接口路径列表成功",
		"data": data,
	})
}

// GetMonitorDomainSummaries 获取全部域名在所选窗口的 SLO 健康度矩阵汇总
func (n *nginxMonitor) GetMonitorDomainSummaries(ctx *gin.Context) {
	ch := n.requireClickHouse(ctx)
	if ch == nil {
		return
	}

	timeRange := ctx.DefaultQuery("time_range", "24h")
	reqCtx := service.WithSLANoCache(ctx.Request.Context(), service.ParseNoCache(ctx.Query("nocache")))
	data, err := ch.GetDomainSLOSummariesContext(reqCtx, timeRange)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取域名 SLO 汇总成功",
		"data": data,
	})
}

// GetMonitorSLOConfig 获取当前 SLO 目标配置
func (*nginxMonitor) GetMonitorSLOConfig(ctx *gin.Context) {
	ch := service.GetClickHouse()
	if ch == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"msg": "success",
			"data": service.MonitorSLOConfig{
				DefaultSLO: 0.999,
				DomainSLOs: map[string]float64{},
			},
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 SLO 配置成功",
		"data": ch.GetSLOConfig(),
	})
}

// UpdateMonitorSLOConfig 在线更新默认 SLO 与各域名专属 SLO 目标
func (*nginxMonitor) UpdateMonitorSLOConfig(ctx *gin.Context) {
	var req service.MonitorSLOConfig
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "请求参数格式错误: " + err.Error(),
			"data": nil,
		})
		return
	}
	ch := service.GetClickHouse()
	if ch == nil {
		ch = &service.ClickHouseService{}
	}
	if err := ch.UpdateSLOConfigContext(ctx.Request.Context(), req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "更新 SLO 配置成功",
		"data": ch.GetSLOConfig(),
	})
}

// GetMonitorSLASettings 获取当前生效的 SLA 告警规则、时间窗口、WebSocket 过滤与服务映射配置
func (n *nginxMonitor) GetMonitorSLASettings(ctx *gin.Context) {
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 SLA 告警与过滤配置成功",
		"data": n.settingsManager().Get(),
	})
}

// UpdateMonitorSLASettings 在线更新并热生效 SLA 告警规则、时间窗口、WebSocket 过滤与服务映射配置
func (n *nginxMonitor) UpdateMonitorSLASettings(ctx *gin.Context) {
	var req service.MonitorSLASettings
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "请求参数格式错误: " + err.Error(),
			"data": nil,
		})
		return
	}
	updated, err := n.settingsManager().Update(req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, service.ErrSLASettingsPersistence) {
			status = http.StatusInternalServerError
		}
		ctx.JSON(status, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}
	service.BumpQueryCacheDomainVersion(ctx.Request.Context(), "sla")
	message := "保存 SLA 告警与过滤配置成功，已实时热生效"
	if updated.PersistenceWarning != "" {
		message = updated.PersistenceWarning
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  message,
		"data": updated,
	})
}
