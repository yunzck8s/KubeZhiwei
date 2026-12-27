package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"github.com/gorilla/websocket"
	"github.com/wonderivan/logger"
	v1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/kubernetes/scheme"
	"net/http"
	"sync"
	"time"
)

var Terminal terminal

type terminal struct{}

// wsHandler，定义ws接口要做的事情
func (t *terminal) WsHandler(w http.ResponseWriter, r *http.Request) {
	//解析form入参，其实就是GET请求，获取相关参数
	if err := r.ParseForm(); err != nil {
		return
	}
	namespace := r.Form.Get("namespace")
	podName := r.Form.Get("pod_name")
	containerName := r.Form.Get("container_name")
	cluster := r.Form.Get("cluster")
	//终端shell类型：仅允许 bash/sh，默认 bash，非法值回退 bash
	shell := r.Form.Get("shell")
	if shell != "bash" && shell != "sh" {
		shell = "bash"
	}
	logger.Info("exec pod: %s, container: %s, namespace: %s, cluster: %s \n", podName, containerName, namespace, cluster)
	//获取集群的client
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return
	}
	//获取集群的REST配置（Init() 时已按 inCluster/kubeconfig 两种模式建好缓存，
	//不能再用 KubeConfMap[cluster] 当文件路径重新加载——inCluster 模式下那只是个占位字符串 "in-cluster"）
	conf, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return
	}
	//实例化TerminalSession
	pty, err := NewTerminalSession(w, r, nil)
	if err != nil {
		logger.Error("get pty failed: %v\n", err)
		return
	}
	//处理关闭
	defer func() {
		logger.Info("close session.")
		pty.Done()
		_ = pty.Close()
	}()
	//定义POST请求的连接内容
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&v1.PodExecOptions{
			Container: containerName,
			//定义什么类型的shell（bash/sh，默认 /bin/bash）
			Command: []string{"/bin/" + shell},
			Stdin:   true,
			Stdout:  true,
			Stderr:  true,
			TTY:     true,
		}, scheme.ParameterCodec)
	logger.Info(req.URL())
	//remotecommand主要实现了http转SPDY协议， 添加X-Stream-Protocol-Version相关的header
	executor, err := remotecommand.NewSPDYExecutor(conf, "POST", req.URL())
	if err != nil {
		msg := fmt.Sprintf("Exec to pod error: %v \n", err)
		logger.Error(msg)
		_ = pty.WriteError(msg)
		pty.Done()
		return
	}
	//建立连接之后从请求的strem中发送、读取数据
	err = executor.StreamWithContext(r.Context(), remotecommand.StreamOptions{
		Stdin:             pty,
		Stdout:            pty,
		Stderr:            pty,
		TerminalSizeQueue: pty,
		Tty:               true,
	})
	if err != nil {
		msg := fmt.Sprintf("Exec to pod error: %v \n", err)
		logger.Error(msg)
		//将报错通过 operation="error" 发送给web终端，避免触发 stdout 标记阻塞 /bin/bash -> /bin/sh 自动回退
		_ = pty.WriteError(msg)
		//触发websocket的关闭
		pty.Done()
	}
}

// 定义TerminalSession结构体
// wsConn是websocket连接
// sizeChan用来定义终端的宽和高
// doneChan用于标记退出终端
type TerminalSession struct {
	wsConn   *websocket.Conn
	sizeChan chan remotecommand.TerminalSize
	doneChan chan struct{}
	doneOnce sync.Once
	writeMu  sync.Mutex
}

// 定义终端交互的内容格式，这个内容格式要遵循remotecommand规范
// Operation用于定义操作类型
// Data是具体的数据内容
// Rows和Cols也就是终端的行数和列数，也就是宽和高，组成sizeChan
type TerminalMessage struct {
	Operation string `json:"operation"`
	Data      string `json:"data"`
	Rows      uint16 `json:"rows"`
	Cols      uint16 `json:"cols"`
}

// 处理websocket的协议升级
var upgrader = func() websocket.Upgrader {
	upgrader := websocket.Upgrader{}
	upgrader.HandshakeTimeout = time.Second * 2
	upgrader.CheckOrigin = func(r *http.Request) bool {
		return true
	}
	return upgrader
}()

// 负责new一个TerminalSession实例，用于接管输入输出和升级ws协议
// 工厂模式
func NewTerminalSession(w http.ResponseWriter, r *http.Request, responseHeader http.Header) (*TerminalSession, error) {
	conn, err := upgrader.Upgrade(w, r, responseHeader)
	if err != nil {
		return nil, err
	}
	session := &TerminalSession{
		wsConn:   conn,
		sizeChan: make(chan remotecommand.TerminalSize),
		doneChan: make(chan struct{}),
	}
	return session, nil
}

// 关闭doneChan，关闭后触发退出终端（幂等）
func (t *TerminalSession) Done() {
	t.doneOnce.Do(func() {
		close(t.doneChan)
	})
}

// 定义调整终端的尺寸或退出终端
func (t *TerminalSession) Next() *remotecommand.TerminalSize {
	//监听两个channel，哪个有数据了，去做对应的操作
	select {
	case size := <-t.sizeChan:
		return &size
	case <-t.doneChan:
		return nil
	}
}

// 重写输入,输入的对象是web终端，接收web终端输入的内容
func (t *TerminalSession) Read(p []byte) (int, error) {
	_, message, err := t.wsConn.ReadMessage()
	if err != nil {
		logger.Error(fmt.Sprintf("read message err: %v\n", err))
		return 0, err
	}
	var msg TerminalMessage
	if err := json.Unmarshal([]byte(message), &msg); err != nil {
		logger.Error(fmt.Sprintf("read parse message err: %v\n", err))
		return 0, err
	}
	//做一层拦截
	//比如：取消自动补全 日志收集
	//...
	switch msg.Operation {
	case "stdin":
		return copy(p, msg.Data), nil
	case "resize":
		select {
		case t.sizeChan <- remotecommand.TerminalSize{
			Width:  msg.Cols,
			Height: msg.Rows,
		}:
		case <-t.doneChan:
			return 0, io.EOF
		}
		return 0, nil
	case "ping":
		return 0, nil
	default:
		logger.Error(fmt.Sprintf("unknown message type %s\n", msg.Operation))
		return 0, errors.New(fmt.Sprintf("unknown message type %s\n", msg.Operation))
	}
}

func (t *TerminalSession) writeOperation(operation, data string) error {
	msg, err := json.Marshal(TerminalMessage{
		Operation: operation,
		Data:      data,
	})
	if err != nil {
		logger.Error(fmt.Sprintf("write parse message err: %v\n", err))
		return err
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if err := t.wsConn.WriteMessage(websocket.TextMessage, msg); err != nil {
		logger.Error(fmt.Sprintf("write message err: %v\n", err))
		return err
	}
	return nil
}

// 重写输出，接收web端的指令后，将结果返回出去
func (t *TerminalSession) Write(p []byte) (int, error) {
	if err := t.writeOperation("stdout", string(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// WriteError 发送终端错误帧（operation: "error"），供前端区分终端异常与正常 stdout 输出
func (t *TerminalSession) WriteError(msg string) error {
	return t.writeOperation("error", msg)
}

// 用于关闭websocket连接
func (t *TerminalSession) Close() error {
	return t.wsConn.Close()
}
