package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
)

// Grafana 多集群异构版本 Grafana（9.4.7 / 11.1.5 / 13.0.1）只读控制器
var Grafana grafanaController

type grafanaController struct{}

// Status GET /api/k8s/grafana/status
func (g *grafanaController) Status(ctx *gin.Context) {
	cluster := service.K8s.Normalize(ctx.Query("cluster"))
	status := service.GetGrafanaService().GetStatus(ctx.Request.Context(), cluster)
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取 Grafana 状态成功",
		"data": status,
	})
}

// ListDashboards GET /api/k8s/grafana/dashboards
func (g *grafanaController) ListDashboards(ctx *gin.Context) {
	cluster := service.K8s.Normalize(ctx.Query("cluster"))
	catalog, err := service.GetGrafanaService().GetCatalog(ctx.Request.Context(), cluster)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"msg":  "获取监控大盘目录失败: " + err.Error(),
			"data": nil,
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取监控大盘目录成功",
		"data": catalog,
	})
}

// GetDashboard GET /api/k8s/grafana/dashboard
func (g *grafanaController) GetDashboard(ctx *gin.Context) {
	cluster := service.K8s.Normalize(ctx.Query("cluster"))
	uid := strings.TrimSpace(ctx.Query("uid"))
	if uid == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "uid 参数不能为空",
			"data": nil,
		})
		return
	}

	noCache := parseGrafanaNoCache(ctx)
	dash, err := service.GetGrafanaService().GetDashboardWithOptions(ctx.Request.Context(), cluster, uid, noCache)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "未找到监控大盘") {
			code = http.StatusNotFound
		} else if strings.Contains(err.Error(), "非法的 uid") {
			code = http.StatusBadRequest
		}
		ctx.JSON(code, gin.H{
			"msg":  err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取监控大盘成功",
		"data": dash,
	})
}

// GetVarValues GET /api/k8s/grafana/var-values
func (g *grafanaController) GetVarValues(ctx *gin.Context) {
	cluster := service.K8s.Normalize(ctx.Query("cluster"))
	uid := strings.TrimSpace(ctx.Query("uid"))
	varName := strings.TrimSpace(ctx.Query("var"))
	if uid == "" || varName == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "uid 与 var 参数不能为空",
			"data": nil,
		})
		return
	}

	startSec, err := parseOptionalUnixSec(ctx.Query("start"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "start 参数格式错误: " + err.Error(), "data": nil})
		return
	}
	endSec, err := parseOptionalUnixSec(ctx.Query("end"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "end 参数格式错误: " + err.Error(), "data": nil})
		return
	}
	varsMap, err := parseGrafanaVarsParams(ctx)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "vars 参数格式错误: " + err.Error(), "data": nil})
		return
	}

	noCache := parseGrafanaNoCache(ctx)
	res, err := service.GetGrafanaService().ResolveVarValuesWithOptions(
		ctx.Request.Context(),
		cluster,
		uid,
		varName,
		startSec,
		endSec,
		varsMap,
		noCache,
	)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "未找到监控大盘") {
			code = http.StatusNotFound
		}
		ctx.JSON(code, gin.H{
			"msg":  "获取模板变量候选值失败: " + err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "获取模板变量候选值成功",
		"data": res,
	})
}

// QueryPanel GET /api/k8s/grafana/panel-query
func (g *grafanaController) QueryPanel(ctx *gin.Context) {
	cluster := service.K8s.Normalize(ctx.Query("cluster"))
	uid := strings.TrimSpace(ctx.Query("uid"))
	panelIDRaw := strings.TrimSpace(ctx.Query("panel_id"))
	if uid == "" || panelIDRaw == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "uid 与 panel_id 参数不能为空",
			"data": nil,
		})
		return
	}

	panelID, err := strconv.ParseInt(panelIDRaw, 10, 64)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"msg":  "panel_id 必须为整数",
			"data": nil,
		})
		return
	}

	startSec, err := parseOptionalUnixSec(ctx.Query("start"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "start 参数格式错误: " + err.Error(), "data": nil})
		return
	}
	endSec, err := parseOptionalUnixSec(ctx.Query("end"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "end 参数格式错误: " + err.Error(), "data": nil})
		return
	}
	stepSec, err := parseOptionalUnixSec(ctx.Query("step"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "step 参数格式错误: " + err.Error(), "data": nil})
		return
	}
	varsMap, err := parseGrafanaVarsParams(ctx)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "vars 参数格式错误: " + err.Error(), "data": nil})
		return
	}

	noCache := parseGrafanaNoCache(ctx)
	res, err := service.GetGrafanaService().QueryPanelWithOptions(
		ctx.Request.Context(),
		cluster,
		uid,
		panelID,
		startSec,
		endSec,
		stepSec,
		varsMap,
		noCache,
	)
	if err != nil {
		code := http.StatusInternalServerError
		if strings.Contains(err.Error(), "未找到监控大盘") || strings.Contains(err.Error(), "不存在 panel_id") {
			code = http.StatusNotFound
		}
		ctx.JSON(code, gin.H{
			"msg":  "查询监控面板数据失败: " + err.Error(),
			"data": nil,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"msg":  "查询监控面板数据成功",
		"data": res,
	})
}

func parseOptionalUnixSec(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	// 若调用方传入毫秒级时间戳，自动归一为秒
	if v > 1e12 {
		v /= 1000
	}
	return v, nil
}

func parseGrafanaVarsParams(ctx *gin.Context) (map[string][]string, error) {
	out := make(map[string][]string)

	// 兼容 var-<name>=... 形式参数作为基底
	for k, vals := range ctx.Request.URL.Query() {
		if strings.HasPrefix(k, "var-") && len(k) > 4 {
			out[k[4:]] = vals
		}
	}

	rawJSON := strings.TrimSpace(ctx.Query("vars"))
	if rawJSON == "" {
		return out, nil
	}

	var strictMap map[string][]string
	if err := json.Unmarshal([]byte(rawJSON), &strictMap); err == nil {
		for k, v := range strictMap {
			out[k] = v
		}
		return out, nil
	}

	var looseMap map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &looseMap); err != nil {
		return nil, err
	}
	for k, rawVal := range looseMap {
		switch tv := rawVal.(type) {
		case string:
			out[k] = []string{tv}
		case []any:
			arr := make([]string, 0, len(tv))
			for _, item := range tv {
				if item != nil {
					arr = append(arr, fmt.Sprint(item))
				}
			}
			out[k] = arr
		case nil:
			out[k] = []string{}
		default:
			out[k] = []string{fmt.Sprint(tv)}
		}
	}
	return out, nil
}

func parseGrafanaNoCache(ctx *gin.Context) bool {
	if ctx == nil {
		return false
	}
	if service.ParseNoCache(ctx.Query("nocache")) {
		return true
	}
	if ctx.Request == nil || ctx.Request.Method != http.MethodPost || ctx.Request.Body == nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(ctx.Request.Body, 1<<20))
	if err != nil {
		return false
	}
	ctx.Request.Body = io.NopCloser(bytes.NewReader(raw))
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var payload struct {
		NoCache any `json:"nocache"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.NoCache == nil {
		return false
	}
	switch v := payload.NoCache.(type) {
	case bool:
		return v
	case string:
		return service.ParseNoCache(v)
	case float64:
		return v == 1
	default:
		return service.ParseNoCache(fmt.Sprint(v))
	}
}
