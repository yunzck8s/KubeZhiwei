package service

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// OOMDumpService OOM Dump服务
type OOMDumpService struct {
	records   map[string]*model.DumpRecord
	cancels   map[string]context.CancelFunc
	recordsMu sync.RWMutex
	execWg    sync.WaitGroup

	// 测试注入钩子（生产环境下均为 nil）
	k8sClientFn   func(cluster string) (kubernetes.Interface, error)
	captureDumpFn func(ctx context.Context, cluster string, record *model.DumpRecord, dumpFileName, localPath string) (int64, error)
	uploadDumpFn  func(ctx context.Context, objectName, localPath string, metadata map[string]string) (int64, string, error)
}

var OOMDump *OOMDumpService

// dumpExecTimeout 单次 dump（jmap、等待写盘、拷贝、上传）的整体超时
const dumpExecTimeout = 30 * time.Minute

// InitOOMDumpService 初始化OOM Dump服务
func InitOOMDumpService() {
	OOMDump = &OOMDumpService{
		records: make(map[string]*model.DumpRecord),
		cancels: make(map[string]context.CancelFunc),
	}
	logger.Info("OOM Dump服务初始化成功")
}

func (o *OOMDumpService) getK8sClient(cluster string) (kubernetes.Interface, error) {
	if o.k8sClientFn != nil {
		client, err := o.k8sClientFn(cluster)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, fmt.Errorf("集群客户端为空")
		}
		return client, nil
	}
	cs, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, fmt.Errorf("集群客户端为空")
	}
	return cs, nil
}

// TriggerDump 手动触发dump
func (o *OOMDumpService) TriggerDump(ctx context.Context, cluster string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error) {
	cluster = K8s.Normalize(cluster)

	// 获取K8s客户端
	client, err := o.getK8sClient(cluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	// 获取Pod信息
	pod, err := client.CoreV1().Pods(req.Namespace).Get(ctx, req.PodName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取Pod信息失败: %v", err)
	}

	job, err := o.prepareDump(cluster, pod, req)
	if err != nil {
		return nil, err
	}
	return job.launch()
}

// executeDump 执行dump操作
func (o *OOMDumpService) executeDump(ctx context.Context, cluster string, record *model.DumpRecord) {
	logger.Info("开始执行dump: cluster=%s, namespace=%s, pod=%s, container=%s",
		cluster, record.Namespace, record.PodName, record.ContainerName)

	dumpFileName := fmt.Sprintf("heapdump_%.180s_%s.hprof", record.PodName, time.Now().Format("20060102_150405"))
	localPath := filepath.Join("/tmp", record.ID+".hprof")
	var native heapStatus
	var expected int64
	var client *kubernetes.Clientset
	var restConfig *rest.Config
	var dumpPath string

	if o.captureDumpFn != nil {
		fileSize, err := o.captureDumpFn(ctx, cluster, record, dumpFileName, localPath)
		if err != nil {
			logger.Error("执行dump失败: %v", err)
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("执行dump失败: %v", err))
			return
		}
		expected = fileSize
		o.updateRecordFields(record.ID, func(r *model.DumpRecord) {
			r.FileName = dumpFileName
			r.FileSize = fileSize
		})
	} else {
		var err error
		client, err = K8s.GetClient(cluster)
		if err != nil {
			logger.Error("获取集群客户端失败: %v", err)
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("获取集群客户端失败: %v", err))
			return
		}

		restConfig, err = K8s.GetRestConfig(cluster)
		if err != nil {
			logger.Error("获取RestConfig失败: %v", err)
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("获取RestConfig失败: %v", err))
			return
		}

		native, err = awaitNative(ctx, client, restConfig, record)
		if err != nil {
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, "原生Dump失败: "+err.Error())
			return
		}
		if native.state == "ready" {
			expected = native.size
			o.updateRecordFields(record.ID, func(r *model.DumpRecord) { r.FileName = dumpFileName; r.FileSize = expected })
		} else {
			// 1. 获取Java进程PID
			logger.Info("正在获取Java进程PID...")
			pid, err := o.getJavaPID(ctx, client, restConfig, record.Namespace, record.PodName, record.ContainerName)
			if err != nil {
				logger.Error("获取Java PID失败: %v", err)
				o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("获取Java PID失败: %v", err))
				return
			}
			logger.Info("找到Java进程PID: %s", pid)

			// 2. 执行jmap生成dump - 使用/tmp目录（大多数容器都有）
			dumpPath = filepath.Join("/tmp", dumpFileName)
			logger.Info("正在执行jmap生成dump文件: %s", dumpPath)
			err = o.executeJmap(ctx, client, restConfig, record.Namespace, record.PodName, record.ContainerName, pid, dumpPath)
			if err != nil {
				logger.Error("执行jmap失败: %v", err)
				o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("执行jmap失败: %v", err))
				return
			}
			logger.Info("jmap命令执行完成")

			o.updateRecordFields(record.ID, func(r *model.DumpRecord) {
				r.FileName = dumpFileName
			})

			// 3. 等待dump文件生成完成
			logger.Info("等待dump文件写入完成...")
			fileSize, err := o.waitForDumpComplete(ctx, client, restConfig, record.Namespace, record.PodName, record.ContainerName, dumpPath)
			if err != nil {
				logger.Error("等待dump完成失败: %v", err)
				o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("等待dump完成失败: %v", err))
				return
			}
			logger.Info("dump文件写入完成，大小: %d bytes", fileSize)

			o.updateRecordFields(record.ID, func(r *model.DumpRecord) {
				r.FileSize = fileSize
			})

			expected = fileSize
		}
		// 4. 复制dump文件到本地
		release, err := reserveDumpSpace(ctx, expected)
		if err != nil {
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, "复制dump文件失败: "+err.Error())
			return
		}
		defer release()
		o.updateRecordStatusOnly(record.ID, model.DumpStatusUploading)

		logger.Info("正在从容器复制dump文件到本地: %s", localPath)

		if native.state == "ready" {
			err = o.copyHeapArchive(ctx, client, restConfig, record.Namespace, record.PodName, heapCollector, []string{heapTool, "export", native.key}, localPath, expected)
		} else {
			cmd := []string{"tar", "cf", "-", "-C", "/tmp", dumpFileName}
			err = o.copyHeapArchive(ctx, client, restConfig, record.Namespace, record.PodName, record.ContainerName, cmd, localPath, expected)
		}
		if err != nil {
			os.Remove(localPath) // 中途失败/超时会留下半截文件
			logger.Error("复制dump文件失败: %v", err)
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("复制dump文件失败: %v", err))
			return
		}
		logger.Info("dump文件复制完成")
		defer os.Remove(localPath)
		if err := verifyLocalHeap(localPath, expected); err != nil {
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, "HPROF校验失败: "+err.Error())
			return
		}
	}

	// 5. 上传到MinIO
	{
		objectName := GetObjectNameWithCluster(record.Cluster, record.Namespace, record.ServiceName, record.PodName, dumpFileName)
		metadata := map[string]string{
			"cluster":    record.Cluster,
			"namespace":  record.Namespace,
			"pod":        record.PodName,
			"container":  record.ContainerName,
			"service":    record.ServiceName,
			"dump_type":  string(record.DumpType),
			"created_at": record.CreatedAt.Format(time.RFC3339),
		}

		logger.Info("正在上传dump文件到对象存储 (S3): %s", objectName)
		downloadURL, uploadErr := o.uploadChecked(ctx, objectName, localPath, metadata, expected)
		if uploadErr != nil {
			logger.Error("上传到对象存储 (S3) 失败: %v", uploadErr)
			o.updateRecordStatus(record.ID, model.DumpStatusFailed, fmt.Sprintf("上传到对象存储 (S3) 失败: %v", uploadErr))
			return
		}
		logger.Info("dump文件上传对象存储 (S3) 成功")

		o.updateRecordFields(record.ID, func(r *model.DumpRecord) {
			r.ObjectName = objectName
			r.DownloadURL = downloadURL
			r.FileSize = expected
		})
	}
	if client != nil {
		if _, err := currentDumpPod(ctx, client, record); err == nil {
			container, cmd := record.ContainerName, []string{"rm", "-f", dumpPath}
			if native.state == "ready" {
				container, cmd = heapCollector, []string{heapTool, "clean", native.key}
			}
			if _, _, err := o.execInPod(ctx, client, restConfig, record.Namespace, record.PodName, container, cmd); err != nil {
				logger.Warn("清理已上传堆文件失败: %v", err)
			}
		}
	}
	// 7. 更新状态为完成
	now := time.Now()
	o.updateRecordFields(record.ID, func(r *model.DumpRecord) {
		r.CompletedAt = &now
		r.Status = model.DumpStatusCompleted
	})

	// 8. 发送通知
	snap, snapOK := o.snapshotRecord(record.ID)
	notifyRec := record
	if snapOK {
		notifyRec = &snap
	}
	logger.Info("检查是否发送通知, EnableNotification: %v", config.GetDumpConfig().EnableNotification)
	if config.GetDumpConfig().EnableNotification {
		logger.Info("开始发送dump完成通知...")
		o.sendNotification(notifyRec)
	}

	logger.Info("dump任务完成: %s, 文件大小: %d bytes", record.ID, notifyRec.FileSize)
}

// javaPIDProbeCommands 构造查找容器内主 Java 进程 PID 的探测命令链：
// 1. pgrep -x java：精确匹配进程名 java，避免 pgrep -f java 误命中参数含 java 的 PID 1 启动脚本；
// 2. jps -l：预先 unset JAVA_TOOL_OPTIONS 等环境变量（防止子进程继承 -XX:OnOutOfMemoryError 或 OTel -javaagent），并排除 jps 自身；
// 3. ps / awk：兼容 procps 与 BusyBox，精确按 comm == "java" 兜底。
func javaPIDProbeCommands() [][]string {
	return [][]string{
		{"pgrep", "-x", "java"},
		{"sh", "-c", "unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS; jps -l | awk '$2 != \"sun.tools.jps.Jps\" && $2 != \"jdk.jcmd/sun.tools.jps.Jps\" {print $1; exit}'"},
		{"sh", "-c", "(ps -eo pid,comm 2>/dev/null || ps -o pid,comm) | awk '$2 == \"java\" {print $1; exit}'"},
	}
}

// buildJmapCommand 构造剥离了 JAVA_TOOL_OPTIONS / JDK_JAVA_OPTIONS / _JAVA_OPTIONS 的 jmap 执行命令，
// 防止 jmap 子进程继承业务容器的 -XX:OnOutOfMemoryError 钩子或 OTel Java Agent。
func buildJmapCommand(dumpPath, pid string) []string {
	return []string{
		"sh", "-c",
		`unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS; exec jmap "$1" "$2"`,
		"kubea-jmap",
		fmt.Sprintf("-dump:format=b,file=%s", dumpPath),
		pid,
	}
}

// getJavaPID 获取容器中的Java进程PID
func (o *OOMDumpService) getJavaPID(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config,
	namespace, podName, containerName string) (string, error) {

	for _, cmd := range javaPIDProbeCommands() {
		stdout, _, err := o.execInPod(ctx, client, restConfig, namespace, podName, containerName, cmd)
		if err == nil && strings.TrimSpace(stdout) != "" {
			pid := strings.TrimSpace(strings.Split(stdout, "\n")[0])
			if pid != "" {
				return pid, nil
			}
		}
	}

	return "", fmt.Errorf("未找到Java进程")
}

// executeJmap 执行jmap命令生成dump
func (o *OOMDumpService) executeJmap(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config,
	namespace, podName, containerName, pid, dumpPath string) error {

	cmd := buildJmapCommand(dumpPath, pid)
	_, stderr, err := o.execInPod(ctx, client, restConfig, namespace, podName, containerName, cmd)
	if err != nil {
		return fmt.Errorf("jmap执行失败: %v, stderr: %s", err, stderr)
	}

	return nil
}

// waitForDumpComplete 等待dump文件生成完成
func (o *OOMDumpService) waitForDumpComplete(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config,
	namespace, podName, containerName, dumpPath string) (int64, error) {

	var lastSize int64 = -1
	stableCount := 0

	for i := 0; i < 60; i++ { // 最多等待5分钟
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		cmd := []string{"stat", "-c", "%s", dumpPath}
		stdout, _, err := o.execInPod(ctx, client, restConfig, namespace, podName, containerName, cmd)
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}

		var currentSize int64
		fmt.Sscanf(strings.TrimSpace(stdout), "%d", &currentSize)

		if currentSize == lastSize && currentSize > 0 {
			stableCount++
			if stableCount >= 2 { // 连续2次大小相同，认为写入完成
				return currentSize, nil
			}
		} else {
			stableCount = 0
		}

		lastSize = currentSize
		time.Sleep(5 * time.Second)
	}

	return 0, fmt.Errorf("等待dump文件超时")
}

// copyHeapArchive 只接收一份已知长度的普通文件，写入固定的任务暂存路径。
func (o *OOMDumpService) copyHeapArchive(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config, namespace, podName, containerName string, cmd []string, localPath string, expected int64) error {
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   cmd,
			Stdin:     false,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		return fmt.Errorf("创建exec失败: %v", err)
	}

	// 用 pipe 连接 SPDY stdout 和 tar reader，全程流式，不缓存文件内容到内存
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stderr := dumpOutput{cancel: cancel}
	streamDone := make(chan error, 1)

	go func() {
		err := executor.StreamWithContext(ctx, remotecommand.StreamOptions{
			Stdout: pw,
			Stderr: &stderr,
		})
		pw.CloseWithError(err)
		streamDone <- err
	}()

	// 同时关闭管道，解除已阻塞在本地写入的流复制。
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
	defer stop()

	// 从 tar 流中提取目标文件
	tr := tar.NewReader(pr)
	extracted := false
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			pr.CloseWithError(err)
			return fmt.Errorf("读取tar头失败: %w", err)
		}

		if header.Typeflag != tar.TypeReg || header.Size != expected {
			pr.Close()
			return fmt.Errorf("无效堆文件或长度不符")
		}
		localFile, err := os.OpenFile(localPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			pr.CloseWithError(err)
			return fmt.Errorf("创建本地文件失败: %v", err)
		}

		if _, err = io.Copy(localFile, tr); err != nil {
			localFile.Close()
			pr.CloseWithError(err)
			return fmt.Errorf("写入本地文件失败: %v", err)
		}
		if err := localFile.Close(); err != nil {
			pr.CloseWithError(err)
			return err
		}
		extracted = true
		break
	}

	// 排空 pipe 确保 goroutine 退出
	io.Copy(io.Discard, pr)
	pr.Close()

	var streamErr error
	select {
	case streamErr = <-streamDone:
	case <-ctx.Done():
		return ctx.Err()
	}
	if streamErr != nil {
		return fmt.Errorf("SPDY流错误: %v, stderr: %s", streamErr, stderr.data)
	}
	if !extracted {
		return fmt.Errorf("tar包中未找到堆文件")
	}

	return nil
}

// execInPod 在Pod中执行命令
func (o *OOMDumpService) execInPod(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config,
	namespace, podName, containerName string, command []string) (string, string, error) {

	stdout, stderr, err := o.execInPodRaw(ctx, client, restConfig, namespace, podName, containerName, command)
	return string(stdout), string(stderr), err
}

// execInPodRaw 在Pod中执行命令（返回原始字节）
func (o *OOMDumpService) execInPodRaw(ctx context.Context, client *kubernetes.Clientset, restConfig *rest.Config,
	namespace, podName, containerName string, command []string) ([]byte, []byte, error) {

	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   command,
			Stdin:     false,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		return nil, nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdout, stderr := dumpOutput{cancel: cancel}, dumpOutput{cancel: cancel}
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr})
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return stdout.data, stderr.data, err
}

type dumpOutput struct {
	data   []byte
	cancel context.CancelFunc
}

func (b *dumpOutput) Write(p []byte) (int, error) {
	if len(p) > 65536-len(b.data) {
		b.cancel()
		return 0, fmt.Errorf("容器诊断输出超过 64 KiB")
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

// recordStatus 在锁内读取 dump 记录状态，避免与执行协程的写入竞争
func (o *OOMDumpService) recordStatus(id string) (model.DumpStatus, string, bool) {
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()
	r, ok := o.records[id]
	if !ok {
		return "", "", false
	}
	return r.Status, r.ErrorMessage, true
}

// snapshotRecord 在读锁保护下返回 DumpRecord 值拷贝，供异步推送安全读取
func (o *OOMDumpService) snapshotRecord(id string) (model.DumpRecord, bool) {
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()
	r, ok := o.records[id]
	if !ok || r == nil {
		return model.DumpRecord{}, false
	}
	return *r, true
}

func (o *OOMDumpService) waitExecForTest() {
	o.execWg.Wait()
}

func (o *OOMDumpService) mutateRecord(id string, updates func(*model.DumpRecord)) {
	o.recordsMu.Lock()
	var snap *model.DumpRecord
	if record, ok := o.records[id]; ok {
		updates(record)
		cp := *record
		snap = &cp
	}
	o.recordsMu.Unlock()
	if snap != nil {
		syncOOMRecordUpdateToHA(snap)
	}
}

// updateRecordStatus 更新记录状态和错误信息
func (o *OOMDumpService) updateRecordStatus(id string, status model.DumpStatus, errMsg string) {
	o.mutateRecord(id, func(r *model.DumpRecord) {
		r.Status, r.ErrorMessage = status, errMsg
		if status == model.DumpStatusFailed || status == model.DumpStatusCompleted {
			now := time.Now()
			r.CompletedAt = &now
		}
	})
}

// updateRecordStatusOnly 仅更新记录状态
func (o *OOMDumpService) updateRecordStatusOnly(id string, status model.DumpStatus) {
	o.mutateRecord(id, func(r *model.DumpRecord) { r.Status = status })
}

// updateRecordFields 安全地更新record字段
func (o *OOMDumpService) updateRecordFields(id string, updates func(*model.DumpRecord)) {
	o.mutateRecord(id, updates)
}

// GetRecord 获取dump记录
func (o *OOMDumpService) GetRecord(id string) *model.DumpRecord {
	if dbRec := getOOMRecordFromHA(o, id); dbRec != nil {
		return dbRec
	}
	o.recordsMu.RLock()
	defer o.recordsMu.RUnlock()
	return o.records[id]
}

// formatFileSize 格式化文件大小显示
func formatFileSize(bytes int64) string {
	const (
		KB = 1024
		MB = 1024 * KB
		GB = 1024 * MB
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(GB))
	case bytes >= MB:
		return fmt.Sprintf("%.2f MB", float64(bytes)/float64(MB))
	case bytes >= KB:
		return fmt.Sprintf("%.2f KB", float64(bytes)/float64(KB))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// sendNotification 发送通知
func (o *OOMDumpService) sendNotification(record *model.DumpRecord) {
	logger.Info("sendNotification 被调用, record: %s", record.ID)

	// 获取通知配置
	notifyConfig := config.GetNotificationConfig()
	if notifyConfig == nil {
		logger.Warn("通知配置未初始化，跳过发送通知")
		return
	}

	logger.Info("通知配置: EnabledClients=%v", notifyConfig.EnabledClients)

	// 格式化文件大小
	fileSize := formatFileSize(record.FileSize)
	dumpCfg := config.GetDumpConfig()
	bucketName := strings.TrimSpace(dumpCfg.MinIO.BucketName)
	objectPath := strings.TrimPrefix(strings.TrimSpace(record.ObjectName), "/")

	// 获取项目名
	projectName := ProjectName()
	if projectName != "" {
		logger.Info("获取到项目名: %s", projectName)
	} else {
		logger.Info("未配置 KUBEA_PROJECT_NAME，通知不带项目名")
	}

	// 通知字段只定义一次，各渠道按自身语法渲染：
	// 企业微信单 \n 换行、钉钉需 \n\n 分段、飞书 text 不渲染 Markdown 只能纯文本
	type notifyField struct {
		key   string
		value string
		code  bool // Markdown 渠道以行内代码渲染
	}
	fields := []notifyField{
		{key: "服务", value: record.ServiceName},
		{key: "Pod", value: fmt.Sprintf("%s (%s)", record.PodName, record.Namespace)},
		{key: "文件大小", value: fileSize},
	}
	if projectName != "" {
		fields = append(fields, notifyField{key: "项目名", value: projectName})
	}
	if objectPath != "" {
		if bucketName != "" {
			fields = append(fields, notifyField{key: "对象存储 Bucket", value: bucketName, code: true})
		}
		fields = append(fields, notifyField{key: "对象存储路径", value: objectPath, code: true})
	} else {
		fields = append(fields, notifyField{key: "对象存储路径", value: "未生成（可能未上传到对象存储）"})
	}

	const notifyTitle = "OOM自动Dump完成"

	wechatContent := fmt.Sprintf("**🔔 %s**", notifyTitle)
	dingtalkContent := fmt.Sprintf("### 🔔 %s", notifyTitle)
	feishuContent := notifyTitle
	for _, f := range fields {
		v := f.value
		if f.code {
			v = fmt.Sprintf("`%s`", f.value)
		}
		wechatContent += fmt.Sprintf("\n> **%s**: %s", f.key, v)
		dingtalkContent += fmt.Sprintf("\n\n**%s**: %s", f.key, v)
		feishuContent += fmt.Sprintf("\n%s: %s", f.key, f.value)
	}

	// 遍历所有启用的客户端发送通知
	for _, client := range notifyConfig.EnabledClients {
		urls, ok := notifyConfig.Notifiers[client]
		if !ok || len(urls) == 0 {
			logger.Warn("客户端 %s 未配置webhook URL", client)
			continue
		}

		var message interface{}
		switch client {
		case "wechat":
			message = WeChatMessage{
				MsgType: "markdown",
				Markdown: MarkdownMessage{
					Content: wechatContent,
				},
			}
		case "dingtalk":
			message = DingTalkMessage{
				MsgType: "markdown",
				Markdown: DingTalkMarkdown{
					Title: notifyTitle,
					Text:  dingtalkContent,
				},
			}
		case "feishu":
			message = FeishuMessage{
				MsgType: "text",
				Content: FeishuContent{
					Text: feishuContent,
				},
			}
		default:
			logger.Warn("未知客户端类型: %s", client)
			continue
		}

		// 同一渠道配置多个 webhook 时逐个发送，用序号区分（与告警扇出保持一致）
		multi := len(urls) > 1
		for i, webhookURL := range urls {
			label := client
			if multi {
				label = fmt.Sprintf("%s#%d", client, i+1)
			}
			if err := SendAlert(client, webhookURL, message); err != nil {
				logger.Error("[%s] 发送dump通知失败: %v", label, err)
			} else {
				logger.Info("[%s] dump通知发送成功", label)
			}
		}
	}
}

// HandleOOMEvent 处理OOM事件
func (o *OOMDumpService) HandleOOMEvent(ctx context.Context, event *model.OOMEventInfo) {
	logger.Info("处理OOM事件: namespace=%s, pod=%s, service=%s",
		event.Namespace, event.PodName, event.ServiceName)

	cfg := config.GetDumpConfig()
	if !cfg.EnableAutoUpload {
		logger.Info("自动上传已禁用，跳过dump处理")
		return
	}

	// 记录OOM事件
	dumpID := uuid.New().String()
	record := &model.DumpRecord{
		ID:          dumpID,
		Cluster:     event.Cluster,
		Namespace:   event.Namespace,
		PodName:     event.PodName,
		ServiceName: event.ServiceName,
		NodeName:    event.NodeName,
		DumpType:    model.DumpTypeAuto,
		Status:      model.DumpStatusPending,
		CreatedAt:   event.Time,
	}

	o.recordsMu.Lock()
	o.records[dumpID] = record
	o.recordsMu.Unlock()
	createOOMRecordInHA(record)

	// 尝试从Pod中获取已存在的dump文件
	// 注意：OOMKilled后容器可能已重启，这里主要用于Sidecar上传完成后的记录
	logger.Info("OOM事件已记录: %s", dumpID)
}

// HandleDumpCallback 处理Sidecar上传完成的回调
func (o *OOMDumpService) HandleDumpCallback(ctx context.Context, callback *model.DumpCallbackRequest) error {
	logger.Info("收到dump回调: namespace=%s, pod=%s, file=%s",
		callback.Namespace, callback.PodName, callback.FileName)

	// 创建记录
	dumpID := uuid.New().String()
	now := time.Now()
	occurredAt := now
	if callback.Timestamp > 0 {
		occurredAt = time.Unix(callback.Timestamp, 0)
	}

	dumpType := model.DumpTypeAuto
	if strings.EqualFold(strings.TrimSpace(callback.DumpType), string(model.DumpTypeManual)) {
		dumpType = model.DumpTypeManual
	}

	cbCluster := strings.TrimSpace(callback.Cluster)
	if cbCluster == "" {
		if parsedCluster, _, _, _, isLegacy := ParseDumpObjectKey(callback.ObjectName); !isLegacy && parsedCluster != "" {
			cbCluster = parsedCluster
		}
	}
	cbCluster = ResolveExplicitOrDefaultCluster(cbCluster)

	record := &model.DumpRecord{
		ID:          dumpID,
		Cluster:     cbCluster,
		Namespace:   callback.Namespace,
		PodName:     callback.PodName,
		ServiceName: callback.ServiceName,
		DumpType:    dumpType,
		Status:      model.DumpStatusCompleted,
		FileName:    callback.FileName,
		ObjectName:  callback.ObjectName,
		FileSize:    callback.FileSize,
		OccurredAt:  occurredAt,
		CreatedAt:   time.Unix(callback.Timestamp, 0),
		CompletedAt: &now,
	}

	// 生成下载URL
	if MinIO != nil && MinIO.IsConfigured() {
		downloadURL, err := MinIO.GetPresignedURL(ctx, callback.ObjectName, 24*time.Hour)
		if err == nil {
			record.DownloadURL = downloadURL
		}
	}

	o.recordsMu.Lock()
	o.records[dumpID] = record
	o.recordsMu.Unlock()
	createOOMRecordInHA(record)

	// 发送通知
	if config.GetDumpConfig().EnableNotification {
		o.sendNotification(record)
	}

	return nil
}

// ListRecords 列出dump记录
func (o *OOMDumpService) ListRecords(namespace, serviceName string) []*model.DumpRecord {
	return o.ListRecordsForCluster("", namespace, serviceName)
}

// HasActiveDump 该 Pod 是否有尚未结束（pending/dumping/uploading）的 dump，含手动 dump
func (o *OOMDumpService) HasActiveDump(namespace, podName string) bool {
	return o.HasActiveDumpForCluster("", namespace, podName)
}

// StreamDumpFile 流式传输dump文件（用于Web界面下载），返回可 Seek 的对象与修改时间
func (o *OOMDumpService) StreamDumpFile(ctx context.Context, objectName string) (io.ReadSeekCloser, time.Time, error) {
	if MinIO == nil || !MinIO.IsConfigured() {
		return nil, time.Time{}, fmt.Errorf("对象存储 (S3) 未配置")
	}

	reader, info, err := MinIO.DownloadDump(ctx, objectName)
	if err != nil {
		return nil, time.Time{}, err
	}

	return reader, info.LastModified, nil
}

// GetNamespaces 获取集群的所有命名空间
func (o *OOMDumpService) GetNamespaces(ctx context.Context, cluster string) ([]string, error) {
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	nsList, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取命名空间列表失败: %v", err)
	}

	var namespaces []string
	for _, ns := range nsList.Items {
		namespaces = append(namespaces, ns.Name)
	}

	return namespaces, nil
}

// PodInfo Pod基本信息
type PodInfo struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Ready      string `json:"ready"`
	Restarts   int32  `json:"restarts"`
	Age        string `json:"age"`
	Containers int    `json:"containers"`
}

// GetPodsByNamespace 获取指定命名空间的Pod列表
func (o *OOMDumpService) GetPodsByNamespace(ctx context.Context, cluster, namespace string) ([]PodInfo, error) {
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	podList, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取Pod列表失败: %v", err)
	}

	var pods []PodInfo
	for _, pod := range podList.Items {
		// 计算Ready容器数与重启数（含 K8s 1.28+ 原生常驻 Sidecar）
		readyContainers, totalContainers := PodReadyAndTotalCounts(&pod)
		restarts := PodTotalRestarts(&pod)

		// 计算Age
		age := time.Since(pod.CreationTimestamp.Time)
		ageStr := formatDuration(age)

		pods = append(pods, PodInfo{
			Name:       pod.Name,
			Status:     string(pod.Status.Phase),
			Ready:      fmt.Sprintf("%d/%d", readyContainers, totalContainers),
			Restarts:   restarts,
			Age:        ageStr,
			Containers: totalContainers,
		})
	}

	return pods, nil
}

// formatDuration 格式化时间间隔
func formatDuration(d time.Duration) string {
	if d.Hours() >= 24 {
		days := int(d.Hours() / 24)
		return fmt.Sprintf("%dd", days)
	}
	if d.Hours() >= 1 {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	if d.Minutes() >= 1 {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// ContainerInfo 容器信息
type ContainerInfo struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Ready bool   `json:"ready"`
	State string `json:"state"`
}

// GetContainersByPod 获取指定Pod的容器列表
func (o *OOMDumpService) GetContainersByPod(ctx context.Context, cluster, namespace, podName string) ([]ContainerInfo, error) {
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取Pod信息失败: %v", err)
	}

	// 创建容器状态map（覆盖主容器与原生 Sidecar 所在的 InitContainerStatuses）
	statusMap := make(map[string]corev1.ContainerStatus)
	for _, cs := range pod.Status.InitContainerStatuses {
		statusMap[cs.Name] = cs
	}
	for _, cs := range pod.Status.ContainerStatuses {
		statusMap[cs.Name] = cs
	}

	var containers []ContainerInfo
	for _, c := range PodRuntimeContainerSpecs(pod) {
		state := "unknown"
		ready := false

		if cs, ok := statusMap[c.Name]; ok {
			ready = cs.Ready
			if cs.State.Running != nil {
				state = "running"
			} else if cs.State.Waiting != nil {
				state = "waiting"
			} else if cs.State.Terminated != nil {
				state = "terminated"
			}
		}

		containers = append(containers, ContainerInfo{
			Name:  c.Name,
			Image: c.Image,
			Ready: ready,
			State: state,
		})
	}

	return containers, nil
}
