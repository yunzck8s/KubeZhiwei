package controller

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/wonderivan/logger"
	"github.com/yunzck8s/KubeZhiwei/service"
)

var LogWs logWs

type logWs struct{}

// 与终端 terminal.go 的 upgrader 同款配置
var logWsUpgrader = websocket.Upgrader{
	HandshakeTimeout: time.Second * 2,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

// 写 WS 帧的超时，防慢客户端卡死连接
const logWsWriteTimeout = 10 * time.Second

// Stream /ws/log：Pod 日志 WebSocket 流。
// 协议：服务端只发文本帧，内容为原始日志文本（一帧可含多行）；
// 流建立失败时发一帧 __KUBEA_LOG_ERROR__:<错误msg> 后关闭；
// 正常结束（follow=false 读完或流自然 EOF）直接 close(1000)，
// 前端据此显示「日志流已结束」。
func (l *logWs) Stream(c *gin.Context) {
	if !RequireNamespacePerm(c, c.Query("cluster"), c.Query("namespace"), "pod.log.read") {
		return
	}
	//升级 WS（仿照终端 WsHandler）
	conn, err := logWsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error("log ws upgrade failed: %v\n", err)
		return
	}
	defer conn.Close()

	//解析并校验参数，必填缺失/非法按协议发错误帧后关闭（WS 风格的 400）
	params, err := service.ParseLogStreamParams(c.Request.URL.Query())
	if err != nil {
		writeLogStreamErr(conn, err)
		return
	}
	//获取集群的client
	client, err := service.K8s.GetClient(params.Cluster)
	if err != nil {
		writeLogStreamErr(conn, err)
		return
	}

	//客户端断开检测：客户端不发业务消息，单独起 goroutine 读，
	//读出错即说明已断开，cancel 掉日志流的 ctx，防止 goroutine 泄漏。
	//连接关闭（含本函数返回时的 defer conn.Close()）也会让 ReadMessage 出错退出，
	//goroutine 不会残留。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				cancel()
				return
			}
		}
	}()

	//流式读取日志，每块立即写成 WS 文本帧（低延迟）
	err = service.LogStream.Stream(ctx, client, params, func(data []byte) error {
		_ = conn.SetWriteDeadline(time.Now().Add(logWsWriteTimeout))
		return conn.WriteMessage(websocket.TextMessage, data)
	})
	//ctx 取消是客户端断开的正常路径，不再发错误帧
	if err != nil && ctx.Err() == nil {
		writeLogStreamErr(conn, err)
		return
	}
	//正常结束：发送 close 帧（1000）
	_ = conn.SetWriteDeadline(time.Now().Add(logWsWriteTimeout))
	_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
}

// writeLogStreamErr 按协议发送错误帧（__KUBEA_LOG_ERROR__:<错误msg>）
func writeLogStreamErr(conn *websocket.Conn, err error) {
	_ = conn.SetWriteDeadline(time.Now().Add(logWsWriteTimeout))
	_ = conn.WriteMessage(websocket.TextMessage, []byte(service.LogStreamErrorPrefix+err.Error()))
}
