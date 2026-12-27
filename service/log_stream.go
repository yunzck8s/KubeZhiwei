package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"github.com/yunzck8s/KubeZhiwei/config"
)

// LogStreamErrorPrefix 日志流错误帧前缀（与前端逐字一致）：
// 失败时服务端发一帧 前缀+错误msg 的文本帧，随后关闭连接
const LogStreamErrorPrefix = "__KUBEA_LOG_ERROR__:"

// tail_lines 相关常量
const (
	// /ws/log 的 tail_lines 默认值与上限
	DefaultLogStreamTailLines = 200
	MaxLogStreamTailLines     = 5000
	// /api/k8s/pod/log 的 tail_lines 上限（默认值沿用 config.PodLogTailLine=5000）
	MaxPodLogTailLines = 10000
)

var LogStream logStream

type logStream struct{}

// LogStreamParams /ws/log 的解析结果
type LogStreamParams struct {
	Cluster       string
	Namespace     string
	PodName       string
	ContainerName string
	TailLines     int64
	Previous      bool
	Follow        bool
}

// ParseLogStreamParams 解析并校验 /ws/log 的 query 参数。
// 规则：namespace/pod_name/container_name 必填；cluster 可省略（前端不携带，由 K8s.GetClient 归一）；
// tail_lines 默认 200、上限 5000（超过截断，非正整数报错）；
// previous 仅 "true" 为真；follow 仅 "false" 为假（默认 follow）；
// previous 时强制 follow=false（k8s 不允许 previous+follow 持续跟踪，
// 旧容器已终止，follow 无意义，读完即关闭）。
func ParseLogStreamParams(q url.Values) (*LogStreamParams, error) {
	params := &LogStreamParams{
		Cluster:       q.Get("cluster"),
		Namespace:     q.Get("namespace"),
		PodName:       q.Get("pod_name"),
		ContainerName: q.Get("container_name"),
	}
	if params.Namespace == "" || params.PodName == "" || params.ContainerName == "" {
		return nil, errors.New("缺少必填参数：namespace/pod_name/container_name 均不能为空")
	}
	tailLines, err := parseTailLines(q.Get("tail_lines"), DefaultLogStreamTailLines, MaxLogStreamTailLines)
	if err != nil {
		return nil, err
	}
	params.TailLines = tailLines
	params.Previous = q.Get("previous") == "true"
	params.Follow = q.Get("follow") != "false"
	if params.Previous {
		params.Follow = false
	}
	return params, nil
}

// ParsePodLogOptions 解析 /api/k8s/pod/log 的增强参数 previous/tail_lines。
// 不带参时行为与旧版完全一致：previous=false，tail_lines=config.PodLogTailLine(5000)。
func ParsePodLogOptions(previousRaw, tailLinesRaw string) (previous bool, tailLines int64, err error) {
	tailLines, err = parseTailLines(tailLinesRaw, int64(config.PodLogTailLine), MaxPodLogTailLines)
	if err != nil {
		return false, 0, err
	}
	previous = previousRaw == "true"
	return previous, tailLines, nil
}

// parseTailLines 解析 tail_lines：空串取默认值，必须为正整数，超过上限则截断到上限
func parseTailLines(raw string, def, max int64) (int64, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, errors.New(fmt.Sprintf("tail_lines 必须为正整数, 当前值: %q", raw))
	}
	if n > max {
		n = max
	}
	return n, nil
}

// Stream 建立 k8s 日志流并逐块写出（每读到一个块立即调用 write，保证低延迟）。
// ctx 取消（如客户端断开）或流自然 EOF 视为正常结束返回 nil；其余错误原样返回。
func (l *logStream) Stream(ctx context.Context, client *kubernetes.Clientset, params *LogStreamParams, write func(data []byte) error) error {
	//设置日志的配置：容器名、是否follow、是否取前一个容器的日志、tail行数
	options := &corev1.PodLogOptions{
		Container: params.ContainerName,
		Follow:    params.Follow,
		Previous:  params.Previous,
		TailLines: &params.TailLines,
	}
	//获取request实例
	req := client.CoreV1().Pods(params.Namespace).GetLogs(params.PodName, options)
	//发起request请求，返回一个ioReadCloser类型（等同于response.body），ctx取消时流随之断开
	stream, err := req.Stream(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()

	//按块读，每批立即写出（一帧可含多行），避免按帧聚合带来的延迟
	reader := bufio.NewReader(stream)
	buf := make([]byte, 4096)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if err := write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr != nil {
			//流自然EOF或客户端断开导致的ctx取消，都属于正常结束
			if readErr == io.EOF || ctx.Err() != nil {
				return nil
			}
			return readErr
		}
	}
}
