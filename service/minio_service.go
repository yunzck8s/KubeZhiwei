package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/config"
	"maps"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"
	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// MinIOService S3 兼容对象存储客户端服务（RustFS / MinIO / 外部 S3）
type MinIOService struct {
	client        *minio.Client
	presignClient *minio.Client // 可选：绑定 external_endpoint 离线签名预签名 URL，保证替换域名后 SigV4 仍有效
	bucketName    string
	configured    bool

	retentionDays int             // dump 保留天数，同步为 bucket 生命周期规则
	lifecycleMu   sync.Mutex      // 串行化生命周期规则的读改写与 bucket 就绪状态
	lifecycleNS   map[string]bool // 已有过期规则的命名空间
	bucketEnsured bool            // bucket 是否已确认存在
	stopOnce      sync.Once
	stopRetry     chan struct{}
}

// DumpFileInfo dump文件信息
type DumpFileInfo struct {
	ObjectName   string    `json:"object_name"`   // S3 对象存储中的对象名
	FileName     string    `json:"file_name"`     // 原始文件名
	Size         int64     `json:"size"`          // 文件大小（字节）
	LastModified time.Time `json:"last_modified"` // 最后修改时间
	Cluster      string    `json:"cluster"`       // 集群名称
	Namespace    string    `json:"namespace"`     // 命名空间
	PodName      string    `json:"pod_name"`      // Pod名称
	ServiceName  string    `json:"service_name"`  // 服务名称
	DownloadURL  string    `json:"download_url"`  // 预签名下载URL
}

var (
	MinIO                *MinIOService
	minIOServiceMu       sync.RWMutex
	dumpRetentionMu      sync.Mutex
	lastDumpRetentionRun time.Time
)

func currentMinIORawClient() *minio.Client {
	minIOServiceMu.RLock()
	defer minIOServiceMu.RUnlock()
	return MinIO.RawClient()
}

func replaceMinIOService(next *MinIOService) {
	minIOServiceMu.Lock()
	prev := MinIO
	MinIO = next
	minIOServiceMu.Unlock()
	prev.stopInitRetry()
}

// ErrDumpNotFound dump 对象不存在（如已按生命周期过期）
var ErrDumpNotFound = errors.New("dump文件不存在（可能已过期删除）")

// ErrPresignedURLUnavailable 集群内对象存储未配置外部可访问端点时拒绝签发不可达直链
var ErrPresignedURLUnavailable = errors.New("当前对象存储使用集群内端点且未配置外部下载端点，请使用应用代理下载")

// parseS3Endpoint 解析 S3 Endpoint（兼容 host:port 与 http(s)://host:port），返回标准化 host 与是否启用 TLS
func parseS3Endpoint(raw string, defaultSecure bool) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", defaultSecure
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if u, err := url.Parse(s); err == nil && strings.TrimSpace(u.Host) != "" {
			return u.Host, strings.EqualFold(u.Scheme, "https")
		}
	}
	return strings.TrimRight(s, "/"), defaultSecure
}

// InitMinIOService 初始化 S3 兼容对象存储服务（RustFS / MinIO / 外部 S3）
func InitMinIOService() error {
	cfg := config.GetDumpConfig()

	if !config.IsMinIOConfigured() {
		logger.Warn("对象存储 (S3) 未配置，dump上传功能将不可用")
		replaceMinIOService(&MinIOService{configured: false})
		return nil
	}

	endpoint, useSSL := parseS3Endpoint(cfg.MinIO.Endpoint, cfg.MinIO.UseSSL)
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.MinIO.AccessKeyID, cfg.MinIO.SecretAccessKey, ""),
		Secure: useSSL,
		Region: cfg.MinIO.Region,
	})
	if err != nil {
		return fmt.Errorf("创建对象存储 (S3) 客户端失败: %v", err)
	}

	var presignClient *minio.Client
	if extRaw := strings.TrimSpace(cfg.MinIO.ExternalEndpoint); extRaw != "" {
		extHost, extSecure := parseS3Endpoint(extRaw, useSSL)
		presignRegion := firstNonEmptyString(strings.TrimSpace(cfg.MinIO.Region), "us-east-1")
		pc, pErr := minio.New(extHost, &minio.Options{
			Creds:        credentials.NewStaticV4(cfg.MinIO.AccessKeyID, cfg.MinIO.SecretAccessKey, ""),
			Secure:       extSecure,
			Region:       presignRegion,
			BucketLookup: minio.BucketLookupPath,
		})
		if pErr != nil {
			logger.Warn("创建对象存储外部预签名客户端失败 (%s): %v", extRaw, pErr)
		} else {
			presignClient = pc
		}
	}

	svc := &MinIOService{
		client:        client,
		presignClient: presignClient,
		bucketName:    cfg.MinIO.BucketName,
		configured:    true,
		retentionDays: cfg.RetentionDays,
		lifecycleNS:   map[string]bool{},
		stopRetry:     make(chan struct{}),
	}
	replaceMinIOService(svc)

	// 冷启动容错：内置 RustFS StatefulSet 尚未就绪时不阻塞 KubeZhiwei 进程启动，转入后台退避重试建桶
	initCtx, initCancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = svc.ensureBucket(initCtx)
	initCancel()
	if err != nil {
		logger.Warn("对象存储 (S3) 初始化阶段暂未就绪，将在后台重试建桶 (%s): %v", cfg.MinIO.BucketName, err)
		go svc.retryInitBucket()
		return nil
	}

	// 按保留天数同步 dump 过期规则（界面修改配置后会重新 Init，规则随之更新）
	lCtx, lCancel := context.WithTimeout(context.Background(), 30*time.Second)
	svc.syncDumpLifecycle(lCtx)
	lCancel()

	logger.Info("对象存储 (S3) 服务初始化成功，bucket: %s", cfg.MinIO.BucketName)
	return nil
}

func (m *MinIOService) stopInitRetry() {
	if m == nil || m.stopRetry == nil {
		return
	}
	m.stopOnce.Do(func() { close(m.stopRetry) })
}

func (m *MinIOService) retryInitBucket() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for attempt := 0; attempt < 60; attempt++ {
		select {
		case <-m.stopRetry:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := m.ensureBucket(ctx)
		cancel()
		if err == nil {
			lCtx, lCancel := context.WithTimeout(context.Background(), 30*time.Second)
			m.syncDumpLifecycle(lCtx)
			lCancel()
			logger.Info("对象存储 (S3) 后台建桶就绪，bucket: %s", m.bucketName)
			return
		}
		if attempt == 59 {
			logger.Warn("对象存储 (S3) 后台建桶重试达到上限（后续上传时仍将自动重连）: %v", err)
		}
	}
}

// runDailyObjectStorageRetention 由 HA Leader 每 24 小时触发一次，作为对象存储 Bucket Lifecycle 的应用层清理兜底
func runDailyObjectStorageRetention(ctx context.Context) {
	svc := MinIO
	if svc == nil || !svc.IsConfigured() {
		return
	}
	dumpRetentionMu.Lock()
	recentlyRan := !lastDumpRetentionRun.IsZero() && time.Since(lastDumpRetentionRun) < 24*time.Hour
	dumpRetentionMu.Unlock()
	if recentlyRan {
		return
	}

	days := config.GetDumpConfig().RetentionDays
	if days <= 0 {
		days = 30
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	deleted, err := svc.DeleteOldDumps(rCtx, days)
	if err != nil {
		logger.Warn("[Leader] 对象存储 (S3) 每日过期清理失败: %v", err)
		return
	}
	dumpRetentionMu.Lock()
	lastDumpRetentionRun = time.Now()
	dumpRetentionMu.Unlock()
	if deleted > 0 {
		logger.Info("[Leader] 对象存储 (S3) 每日过期清理完成，删除 %d 个超过 %d 天的 dump 文件", deleted, days)
	}
}

// IsConfigured 检查MinIO是否已配置
func (m *MinIOService) IsConfigured() bool {
	return m != nil && m.configured
}

// RawClient 返回底层 S3 兼容客户端指针（供应用市场等独立桶服务复用连接池与凭据）
func (m *MinIOService) RawClient() *minio.Client {
	if m == nil {
		return nil
	}
	return m.client
}

// ensureBucket 确保bucket存在（成功后标记 bucketEnsured，支持启动时存储未就绪、后续上传时自动补建）
func (m *MinIOService) ensureBucket(ctx context.Context) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	if m.bucketEnsured {
		return nil
	}

	exists, err := m.client.BucketExists(ctx, m.bucketName)
	if err != nil {
		return err
	}
	if !exists {
		err = m.client.MakeBucket(ctx, m.bucketName, minio.MakeBucketOptions{})
		if err != nil {
			resp := minio.ToErrorResponse(err)
			if resp.Code != "BucketAlreadyOwnedByYou" && resp.Code != "BucketAlreadyExists" {
				return err
			}
		} else {
			logger.Info("创建bucket成功: %s", m.bucketName)
		}
	}

	m.bucketEnsured = true
	return nil
}

func withClusterMetadata(objectName string, metadata map[string]string) map[string]string {
	out := make(map[string]string, len(metadata)+1)
	for k, v := range metadata {
		out[k] = v
	}
	if strings.TrimSpace(out["cluster"]) == "" {
		if c, _, _, _, isLegacy := ParseDumpObjectKey(objectName); !isLegacy && c != "" {
			out["cluster"] = c
		}
	}
	return out
}

// UploadDump 上传dump文件到对象存储 (S3)
// objectName格式: clusters/<cluster>/namespace/service/podname/timestamp_filename.hprof (或兼容旧格式 namespace/...)
func (m *MinIOService) UploadDump(ctx context.Context, objectName string, reader io.Reader, size int64, metadata map[string]string) (*minio.UploadInfo, error) {
	if !m.IsConfigured() {
		return nil, fmt.Errorf("对象存储 (S3) 未配置")
	}
	if err := m.ensureBucket(ctx); err != nil {
		return nil, fmt.Errorf("确保bucket存在失败: %v", err)
	}

	opts := minio.PutObjectOptions{
		ContentType:  "application/octet-stream",
		UserMetadata: withClusterMetadata(objectName, metadata),
	}

	info, err := m.client.PutObject(ctx, m.bucketName, objectName, reader, size, opts)
	if err != nil {
		return nil, fmt.Errorf("上传文件失败: %v", err)
	}

	logger.Info("dump文件上传成功: %s, 大小: %d bytes", objectName, info.Size)
	m.ensureDumpLifecycle(ctx, objectName)
	return &info, nil
}

// UploadDumpFromFile 从文件路径上传dump
func (m *MinIOService) UploadDumpFromFile(ctx context.Context, objectName, filePath string, metadata map[string]string) (*minio.UploadInfo, error) {
	if !m.IsConfigured() {
		return nil, fmt.Errorf("对象存储 (S3) 未配置")
	}
	if err := m.ensureBucket(ctx); err != nil {
		return nil, fmt.Errorf("确保bucket存在失败: %v", err)
	}

	opts := minio.PutObjectOptions{
		ContentType:  "application/octet-stream",
		UserMetadata: withClusterMetadata(objectName, metadata),
	}

	info, err := m.client.FPutObject(ctx, m.bucketName, objectName, filePath, opts)
	if err != nil {
		return nil, fmt.Errorf("上传文件失败: %v", err)
	}

	logger.Info("dump文件上传成功: %s, 大小: %d bytes", objectName, info.Size)
	m.ensureDumpLifecycle(ctx, objectName)
	return &info, nil
}

// SupportsExternalPresignedURL 判断当前对象存储配置是否可生成集群外可访问的预签名直链。
// 内置 RustFS 默认仅配集群内 Service 地址且未配 external_endpoint 时返回 false，应走应用代理下载。
func (m *MinIOService) SupportsExternalPresignedURL() bool {
	if !m.IsConfigured() {
		return false
	}
	if m.presignClient != nil {
		return true
	}
	if m.client == nil || m.client.EndpointURL() == nil {
		return false
	}
	host := m.client.EndpointURL().Hostname()
	if isInClusterMinIOHost(host) {
		return true
	}
	return !isClusterLocalS3Host(host)
}

// GetPresignedURL 获取预签名下载URL
func (m *MinIOService) GetPresignedURL(ctx context.Context, objectName string, expires time.Duration) (string, error) {
	if !m.IsConfigured() {
		return "", fmt.Errorf("对象存储 (S3) 未配置")
	}

	reqParams := make(url.Values)
	if m.presignClient != nil {
		presignedURL, err := m.presignClient.PresignedGetObject(ctx, m.bucketName, objectName, expires, reqParams)
		if err != nil {
			return "", fmt.Errorf("生成外部预签名URL失败: %v", err)
		}
		return presignedURL.String(), nil
	}

	if !m.SupportsExternalPresignedURL() {
		return "", ErrPresignedURLUnavailable
	}

	presignedURL, err := m.client.PresignedGetObject(ctx, m.bucketName, objectName, expires, reqParams)
	if err != nil {
		return "", fmt.Errorf("生成预签名URL失败: %v", err)
	}

	// 仅当配置的 Endpoint 为集群内 middle/minio Service 域名时，才查询 K8s NodePort 替换为外部地址；
	// 若为外部主机二进制部署（RustFS / 独立 MinIO，已是外部可达 IP:Port 或域名），直接返回原预签名 URL，
	// 避免查不到 Service 刷告警日志，或误用集群内残留 Service 覆盖 Host 导致 S3 V4 签名失效。
	if !isInClusterMinIOHost(presignedURL.Hostname()) {
		return presignedURL.String(), nil
	}

	// 替换为外部可访问的地址
	finalURL, err := m.replaceWithExternalEndpoint(ctx, presignedURL.String())
	if err != nil {
		logger.Warn("获取外部访问地址失败: %v，使用原始URL", err)
		return presignedURL.String(), nil
	}

	return finalURL, nil
}

// isClusterLocalS3Host 判断主机名是否为仅集群内部可解析的 S3 Service 域名（无点单段名或 .svc / .cluster.local 后缀）
func isClusterLocalS3Host(host string) bool {
	h := strings.TrimSpace(host)
	if hostName, _, err := net.SplitHostPort(h); err == nil {
		h = hostName
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "" || h == "localhost" || net.ParseIP(h) != nil {
		return false
	}
	if !strings.Contains(h, ".") {
		return true
	}
	return strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".svc.cluster.local") ||
		strings.HasSuffix(h, ".cluster.local")
}

// isInClusterMinIOHost 判断主机名是否为集群内 middle/minio Service 内部域名
func isInClusterMinIOHost(host string) bool {
	h := strings.TrimSpace(host)
	if hostName, _, err := net.SplitHostPort(h); err == nil {
		h = hostName
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "" || net.ParseIP(h) != nil {
		return false
	}
	return h == "minio" || h == "minio.middle" || strings.HasPrefix(h, "minio.middle.")
}

// replaceWithExternalEndpoint 替换URL中的host为外部可访问的地址
func (m *MinIOService) replaceWithExternalEndpoint(ctx context.Context, originalURL string) (string, error) {
	// 获取默认集群的K8s客户端
	client, err := K8s.GetClient("TST-1")
	if err != nil {
		return "", fmt.Errorf("获取K8s客户端失败: %v", err)
	}

	// 获取MinIO Service
	svc, err := client.CoreV1().Services("middle").Get(ctx, "minio", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("获取MinIO Service失败: %v", err)
	}

	// 检查是否是NodePort类型
	if svc.Spec.Type != "NodePort" {
		return "", fmt.Errorf("MinIO Service不是NodePort类型，请开启NodePort以支持外部访问")
	}

	// 获取NodePort端口
	var nodePort int32
	for _, port := range svc.Spec.Ports {
		if port.Port == 9000 {
			nodePort = port.NodePort
			break
		}
	}
	if nodePort == 0 {
		return "", fmt.Errorf("未找到MinIO的NodePort端口")
	}

	// 获取Master节点IP
	masterIP, err := m.getMasterNodeIP(ctx, client)
	if err != nil {
		return "", fmt.Errorf("获取Master节点IP失败: %v", err)
	}

	// 替换URL中的host
	parsedURL, err := url.Parse(originalURL)
	if err != nil {
		return "", fmt.Errorf("解析URL失败: %v", err)
	}

	parsedURL.Host = fmt.Sprintf("%s:%d", masterIP, nodePort)
	return parsedURL.String(), nil
}

// getMasterNodeIP 获取Master节点的IP地址
func (m *MinIOService) getMasterNodeIP(ctx context.Context, client *kubernetes.Clientset) (string, error) {
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{
		LabelSelector: "node-role.kubernetes.io/control-plane",
	})
	if err != nil {
		return "", err
	}

	// 如果没有找到control-plane标签，尝试master标签
	if len(nodes.Items) == 0 {
		nodes, err = client.CoreV1().Nodes().List(ctx, metav1.ListOptions{
			LabelSelector: "node-role.kubernetes.io/master",
		})
		if err != nil {
			return "", err
		}
	}

	if len(nodes.Items) == 0 {
		return "", fmt.Errorf("未找到Master节点")
	}

	// 获取第一个Master节点的IP
	for _, addr := range nodes.Items[0].Status.Addresses {
		if addr.Type == "InternalIP" {
			return addr.Address, nil
		}
	}

	return "", fmt.Errorf("未找到Master节点的IP地址")
}

// DownloadDump 下载dump文件；返回的对象可 Seek，供 http.ServeContent 支持 Range（断点续传）
func (m *MinIOService) DownloadDump(ctx context.Context, objectName string) (io.ReadSeekCloser, *minio.ObjectInfo, error) {
	if !m.IsConfigured() {
		return nil, nil, fmt.Errorf("对象存储 (S3) 未配置")
	}

	obj, err := m.client.GetObject(ctx, m.bucketName, objectName, minio.GetObjectOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("获取对象失败: %v", err)
	}

	info, err := obj.Stat()
	if err != nil {
		obj.Close()
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, nil, ErrDumpNotFound
		}
		return nil, nil, fmt.Errorf("获取对象信息失败: %v", err)
	}

	return obj, &info, nil
}

// ListDumps 列出dump文件
// prefix格式: clusters/<cluster>/ 或 clusters/<cluster>/namespace/ 或 legacy namespace/
func (m *MinIOService) ListDumps(ctx context.Context, prefix string) ([]DumpFileInfo, error) {
	if !m.IsConfigured() {
		return nil, fmt.Errorf("对象存储 (S3) 未配置")
	}

	dumps := make([]DumpFileInfo, 0)

	opts := minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}

	for obj := range m.client.ListObjects(ctx, m.bucketName, opts) {
		if obj.Err != nil {
			return nil, obj.Err
		}

		// 只列出.hprof文件
		if !strings.HasSuffix(obj.Key, ".hprof") {
			continue
		}

		cluster, ns, svc, pod, _ := ParseDumpObjectKey(obj.Key)
		if cluster == "" {
			if c := strings.TrimSpace(obj.UserMetadata["cluster"]); c != "" {
				cluster = c
			} else if c := strings.TrimSpace(obj.UserMetadata["Cluster"]); c != "" {
				cluster = c
			} else if obj.Metadata != nil {
				if c := strings.TrimSpace(obj.Metadata.Get("X-Amz-Meta-Cluster")); c != "" {
					cluster = c
				}
			}
		}

		info := DumpFileInfo{
			ObjectName:   obj.Key,
			FileName:     path.Base(obj.Key),
			Size:         obj.Size,
			LastModified: obj.LastModified,
			Cluster:      cluster,
			Namespace:    ns,
			ServiceName:  svc,
			PodName:      pod,
		}

		// 生成1小时有效的下载URL
		if downloadURL, err := m.GetPresignedURL(ctx, obj.Key, time.Hour); err == nil {
			info.DownloadURL = downloadURL
		}

		dumps = append(dumps, info)
	}

	return dumps, nil
}

// DeleteDump 删除dump文件
func (m *MinIOService) DeleteDump(ctx context.Context, objectName string) error {
	if !m.IsConfigured() {
		return fmt.Errorf("对象存储 (S3) 未配置")
	}

	err := m.client.RemoveObject(ctx, m.bucketName, objectName, minio.RemoveObjectOptions{})
	if err != nil {
		return fmt.Errorf("删除对象失败: %v", err)
	}

	logger.Info("dump文件删除成功: %s", objectName)
	return nil
}

// DeleteOldDumps 删除过期的dump文件
func (m *MinIOService) DeleteOldDumps(ctx context.Context, retentionDays int) (int, error) {
	if !m.IsConfigured() {
		return 0, fmt.Errorf("对象存储 (S3) 未配置")
	}

	cutoffTime := time.Now().AddDate(0, 0, -retentionDays)
	deleted := 0
	var deleteErrs []error

	opts := minio.ListObjectsOptions{
		Recursive: true,
	}

	for obj := range m.client.ListObjects(ctx, m.bucketName, opts) {
		if obj.Err != nil {
			logger.Warn("列举过期dump对象失败 (%s): %v", obj.Key, obj.Err)
			return deleted, fmt.Errorf("列举对象存储过期dump失败: %w", obj.Err)
		}

		// 只清理 kubea 生成的 dump，bucket 里手动放入的文件不动
		if isKubeaDumpKey(obj.Key) && obj.LastModified.Before(cutoffTime) {
			if err := m.DeleteDump(ctx, obj.Key); err != nil {
				logger.Warn("删除过期dump对象失败 (%s): %v", obj.Key, err)
				deleteErrs = append(deleteErrs, fmt.Errorf("%s: %w", obj.Key, err))
			} else {
				deleted++
			}
		}
	}

	if len(deleteErrs) > 0 {
		return deleted, fmt.Errorf("清理过期dump文件部分失败（已删除 %d 个，失败 %d 个）: %w", deleted, len(deleteErrs), errors.Join(deleteErrs...))
	}

	logger.Info("清理过期dump文件完成，删除 %d 个文件", deleted)
	return deleted, nil
}

// dumpLifecycleRulePrefix kubea 管理的生命周期规则 ID 前缀；其他规则（人工配置）原样保留
const dumpLifecycleRulePrefix = "kubea-dump-"

// ParseDumpObjectKey 解析 OOM Dump 对象键：
//   - 新集群维度键: clusters/<cluster>/<namespace>/<service>/<pod>/<file> -> (cluster, ns, svc, pod, isLegacy=false)
//   - 历史遗留键:   <namespace>/<service>/<pod>/<file> -> ("", ns, svc, pod, isLegacy=true)
func ParseDumpObjectKey(key string) (cluster, namespace, serviceName, podName string, isLegacy bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(key), "/")
	if trimmed == "" {
		return "", "", "", "", false
	}
	parts := strings.Split(trimmed, "/")
	if parts[0] == "clusters" {
		if len(parts) >= 6 && parts[1] != "" && parts[2] != "" && parts[3] != "" && parts[4] != "" && parts[5] != "" {
			return parts[1], parts[2], parts[3], parts[4], false
		}
		return "", "", "", "", false
	}
	if len(parts) >= 4 && parts[0] != "" && parts[1] != "" && parts[2] != "" && parts[3] != "" {
		return "", parts[0], parts[1], parts[2], true
	}
	return "", "", "", "", true
}

// isKubeaDumpKey 是否为 kubea 生成的 dump 对象：clusters/<c>/<ns>/<svc>/<pod>/<file>.hprof 或历史 <ns>/<svc>/<pod>/<file>.hprof
func isKubeaDumpKey(key string) bool {
	if !strings.HasSuffix(key, ".hprof") {
		return false
	}
	_, ns, svc, pod, _ := ParseDumpObjectKey(key)
	return ns != "" && svc != "" && pod != ""
}

func dumpLifecycleScopeKey(objectName string) string {
	cluster, ns, _, _, isLegacy := ParseDumpObjectKey(objectName)
	if !isLegacy && cluster != "" && ns != "" {
		return "clusters/" + cluster + "/" + ns
	}
	return ns
}

// buildDumpLifecycle 在现有配置上重建 kubea 规则：每个作用域一条，按 "<scopeKey>/" 前缀 days 天后过期
func buildDumpLifecycle(existing *lifecycle.Configuration, namespaces map[string]bool, days int) *lifecycle.Configuration {
	cfg := lifecycle.NewConfiguration()
	if existing != nil {
		for _, r := range existing.Rules {
			if !strings.HasPrefix(r.ID, dumpLifecycleRulePrefix) {
				cfg.Rules = append(cfg.Rules, r)
			}
		}
	}
	for _, scopeKey := range slices.Sorted(maps.Keys(namespaces)) {
		ruleID := dumpLifecycleRulePrefix + strings.ReplaceAll(scopeKey, "/", "-")
		cfg.Rules = append(cfg.Rules, lifecycle.Rule{
			ID:         ruleID,
			Status:     "Enabled",
			RuleFilter: lifecycle.Filter{Prefix: scopeKey + "/"},
			Expiration: lifecycle.Expiration{Days: lifecycle.ExpirationDays(days)},
		})
	}
	return cfg
}

// syncDumpLifecycle 全量同步 dump 过期规则：覆盖 bucket 中已有 dump 的作用域与已有 kubea 规则。
// 失败只记日志，不影响 dump 功能
func (m *MinIOService) syncDumpLifecycle(ctx context.Context) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	existing, err := m.getLifecycle(ctx)
	if err != nil {
		logger.Error("读取bucket生命周期失败，跳过同步: %v", err)
		return
	}
	for _, r := range existing.Rules {
		if !strings.HasPrefix(r.ID, dumpLifecycleRulePrefix) {
			continue
		}
		if p := strings.TrimSuffix(strings.TrimSpace(r.RuleFilter.Prefix), "/"); p != "" {
			m.lifecycleNS[p] = true
		} else if ns, ok := strings.CutPrefix(r.ID, dumpLifecycleRulePrefix); ok && ns != "" {
			m.lifecycleNS[ns] = true
		}
	}
	for obj := range m.client.ListObjects(ctx, m.bucketName, minio.ListObjectsOptions{Recursive: true}) {
		if obj.Err != nil {
			logger.Error("列举dump对象失败，跳过同步: %v", obj.Err)
			return
		}
		if isKubeaDumpKey(obj.Key) {
			if sk := dumpLifecycleScopeKey(obj.Key); sk != "" {
				m.lifecycleNS[sk] = true
			}
		}
	}
	m.applyLifecycleLocked(ctx, existing)
}

// ensureDumpLifecycle 上传后确保该 dump 所在作用域已有过期规则
func (m *MinIOService) ensureDumpLifecycle(ctx context.Context, objectName string) {
	if !isKubeaDumpKey(objectName) {
		return
	}
	ns := dumpLifecycleScopeKey(objectName)
	if ns == "" {
		return
	}

	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	if m.lifecycleNS[ns] {
		return
	}
	existing, err := m.getLifecycle(ctx)
	if err != nil {
		logger.Error("读取bucket生命周期失败，命名空间%s暂无过期规则: %v", ns, err)
		return
	}
	m.lifecycleNS[ns] = true
	if !m.applyLifecycleLocked(ctx, existing) {
		delete(m.lifecycleNS, ns) // 下次上传重试
	}
}

// getLifecycle 读取 bucket 生命周期，未配置时返回空配置
func (m *MinIOService) getLifecycle(ctx context.Context) (*lifecycle.Configuration, error) {
	cfg, err := m.client.GetBucketLifecycle(ctx, m.bucketName)
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchLifecycleConfiguration" {
			return lifecycle.NewConfiguration(), nil
		}
		return nil, err
	}
	return cfg, nil
}

// applyLifecycleLocked 写入生命周期（调用方须持 lifecycleMu），返回是否成功
func (m *MinIOService) applyLifecycleLocked(ctx context.Context, existing *lifecycle.Configuration) bool {
	if len(m.lifecycleNS) == 0 {
		return true
	}
	cfg := buildDumpLifecycle(existing, m.lifecycleNS, m.retentionDays)
	if err := m.client.SetBucketLifecycle(ctx, m.bucketName, cfg); err != nil {
		logger.Error("设置bucket生命周期失败: %v", err)
		return false
	}
	logger.Info("bucket生命周期已同步: bucket=%s, 保留%d天, 命名空间=%v",
		m.bucketName, m.retentionDays, slices.Sorted(maps.Keys(m.lifecycleNS)))
	return true
}

// GetObjectName 生成兼容历史格式的对象名称
// 格式: namespace/service/podname/20060102_150405_filename.hprof
func GetObjectName(namespace, serviceName, podName, fileName string) string {
	timestamp := time.Now().Format("20060102_150405")
	return fmt.Sprintf("%s/%s/%s/%s_%s", namespace, serviceName, podName, timestamp, fileName)
}

// GetObjectNameWithCluster 生成集群维度的 MinIO 对象名称
// 格式: clusters/<normCluster>/namespace/service/podname/20060102_150405_filename.hprof
func GetObjectNameWithCluster(cluster, namespace, serviceName, podName, fileName string) string {
	normCluster := strings.ReplaceAll(ResolveExplicitOrDefaultCluster(cluster), "/", "-")
	if normCluster == "" {
		return GetObjectName(namespace, serviceName, podName, fileName)
	}
	timestamp := time.Now().Format("20060102_150405")
	return fmt.Sprintf("clusters/%s/%s/%s/%s/%s_%s", normCluster, namespace, serviceName, podName, timestamp, fileName)
}

// TestConnection 测试对象存储 (S3) 连接
func (m *MinIOService) TestConnection(ctx context.Context) error {
	if !m.IsConfigured() {
		return fmt.Errorf("对象存储 (S3) 未配置")
	}

	_, err := m.client.BucketExists(ctx, m.bucketName)
	if err != nil {
		return fmt.Errorf("连接测试失败: %v", err)
	}

	return nil
}
