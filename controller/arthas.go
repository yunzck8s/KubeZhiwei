package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/service"
)

var Arthas arthas

type arthas struct{}

// GetVersions 返回服务端预置的 Arthas 版本列表
// GET /api/k8s/pod/arthas/versions
func (a *arthas) GetVersions(ctx *gin.Context) {
	data, err := service.Arthas.ListVersions()
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": err.Error(), "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 Arthas 版本成功", "data": data})
}

// Upload 通过 SSE 把预置 Arthas 包推送进容器并实时上报进度
// GET /api/k8s/pod/arthas/upload?cluster&namespace&pod_name&container&version&target_dir
func (a *arthas) Upload(ctx *gin.Context) {
	params := struct {
		Cluster   string `form:"cluster"`
		Namespace string `form:"namespace"`
		PodName   string `form:"pod_name"`
		Container string `form:"container"`
		Version   string `form:"version"`
		TargetDir string `form:"target_dir"`
	}{}
	if err := ctx.ShouldBindQuery(&params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": fmt.Sprintf("绑定参数失败: %v", err), "data": nil})
		return
	}

	flusher, ok := ctx.Writer.(http.Flusher)
	if !ok {
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "当前服务不支持流式响应", "data": nil})
		return
	}
	h := ctx.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // 关闭 Nginx 缓冲，保证逐帧下发
	ctx.Writer.WriteHeader(http.StatusOK)

	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(ctx.Writer, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}

	start := time.Now()
	var lastEmit time.Time
	onProgress := func(sent, total int64) {
		now := time.Now()
		if sent < total && now.Sub(lastEmit) < 100*time.Millisecond {
			return // 节流：未完成时最多每 100ms 推一帧
		}
		lastEmit = now
		elapsed := now.Sub(start).Seconds()
		var speed float64 // MB/s
		if elapsed > 0 {
			speed = float64(sent) / elapsed / (1024 * 1024)
		}
		var eta float64
		if speed > 0 && total > sent {
			eta = float64(total-sent) / (1024 * 1024) / speed
		}
		percent := 0
		if total > 0 {
			percent = int(sent * 100 / total)
		}
		send("progress", gin.H{
			"percent": percent,
			"speed":   speed,
			"eta":     eta,
			"sent":    sent,
			"total":   total,
		})
	}

	if err := service.Arthas.UploadToPod(params.Cluster, params.Namespace, params.PodName,
		params.Container, params.TargetDir, params.Version, onProgress); err != nil {
		logger.Error(fmt.Sprintf("上传 Arthas 失败: %v", err))
		send("error", gin.H{"message": err.Error()})
		return
	}
	send("done", gin.H{
		"dir":     params.TargetDir,
		"command": service.Arthas.Command(params.TargetDir),
	})
}
