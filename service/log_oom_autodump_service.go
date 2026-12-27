package service

import (
	"context"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

const (
	// 被自动 dump 摘出 ReplicaSet 的 Pod 打此标签；dump 结束（无论成败）或 kubea 重启后删除
	oomDumpQuarantineLabel = "kubea.io/oom-dump"
	oomDumpQuarantineValue = "quarantined"
	oomDumpAtAnnotation    = "kubea.io/oom-dump-at"
	podTemplateHashLabel   = "pod-template-hash"

	// 单条 OOM 日志处理（查 Pod、隔离、下线、创建 dump 任务）的超时，每条独立计时
	oomEntryProcessTimeout = 30 * time.Second
)

// 等待 dump 进入终态的轮询参数（变量形式便于测试缩短）；等待上限必须大于 dump 自身的超时
var (
	autoDumpPollInterval = 5 * time.Second
	autoDumpWaitTimeout  = dumpExecTimeout + 5*time.Minute
)

// LogOOMAutoDumpService 日志OOM自动Dump服务
type LogOOMAutoDumpService struct {
	legacyQuarantine map[types.UID]time.Time
	logBackend       LogQueryBackend
	resolver         *LogBackendResolver
	deduplicator     *DumpDeduplicator
	config           *config.LogOOMAutoDumpConfig
	httpClient       *http.Client
	initErr          error

	// 后端识别与版本展示信息（Start 后填充，版本不参与日志路由）
	k8sVersion    string // major.minor，如 1.30
	k8sGitVersion string
	detection     string // auto | force | legacy
	backendType   BackendType

	mu       sync.RWMutex
	running  bool
	stopChan chan struct{}
	wg       sync.WaitGroup
	finishWg sync.WaitGroup
	// entryMu 串行化 handleOOMEntry（涵盖 monitorLoop 与并发 /oom-hook 异步协程），
	// 保证同一 Deployment 同时 OOM 时冷却窗去重与 maxUnavailable=1 副本保护严格成立
	entryMu sync.Mutex
	// 已处理过的日志（ns/pod/时间戳 -> 日志时间），仅由 monitorLoop 协程访问
	seen map[string]time.Time
	// pendingRestarts 因同 Deployment 其他副本未就绪而推迟重启的 OOM 日志（ns/pod → entry），每轮检查重试；
	// 由 pendingMu 保护（monitorLoop 与 /oom-hook 异步协程均可读写）
	pendingMu       sync.Mutex
	pendingRestarts map[string]*OOMLogEntry
	// hookSeen 按 Pod UID 对 /oom-hook 回调做短期幂等防重入
	hookSeenMu sync.Mutex
	hookSeen   map[string]time.Time
	// dumpTrigger 触发 Heap Dump（默认调用 OOMDump.TriggerDump，测试替换）
	dumpTrigger func(ctx context.Context, cluster string, req *model.TriggerDumpRequest) (*model.TriggerDumpResponse, error)
	// 避免并发对账隔离 Pod 的原子标志
	reconciling atomic.Bool

	// 统计信息
	stats struct {
		StartTime         time.Time
		TotalChecks       int64
		TotalOOMFound     int64
		TotalHookReceived int64
		TotalTriggered    int64
		TotalSkipped      int64
		TotalRestarted    int64
		LastCheckTime     time.Time
		LastOOMTime       *time.Time
		LastTriggerTime   *time.Time
	}
}

// LogOOMAutoDump 全局服务实例
var LogOOMAutoDump *LogOOMAutoDumpService

// InitLogOOMAutoDumpService 初始化日志OOM自动Dump服务
func InitLogOOMAutoDumpService(cfg *config.LogOOMAutoDumpConfig) {
	if cfg == nil {
		LogOOMAutoDump = nil
		logger.Warn("日志OOM自动Dump服务配置为空")
		return
	}
	if !cfg.Enabled {
		LogOOMAutoDump = nil
		logger.Info("日志OOM自动Dump服务未启用")
		return
	}

	// 补齐固定默认地址（Loki 单机/集群等），仅填充空字段
	config.ApplyLogOOMAutoDumpDefaults(cfg)

	deduplicator := NewDumpDeduplicator(time.Duration(cfg.Dedup.DumpWindowHours)*time.Hour, cfg.Dedup.StateFile)

	service := &LogOOMAutoDumpService{
		deduplicator:    deduplicator,
		config:          cfg,
		httpClient:      &http.Client{Timeout: 10 * time.Second},
		stopChan:        make(chan struct{}),
		seen:            make(map[string]time.Time),
		pendingRestarts: make(map[string]*OOMLogEntry),
		hookSeen:        make(map[string]time.Time),
	}

	if !cfg.NeedsLogPolling() {
		service.detection = "hook_only"
		logger.Info("OOM自动Dump服务初始化成功（纯回调模式 trigger_mode=hook，已跳过日志后端初始化）")
		LogOOMAutoDump = service
		return
	}
	service.resolver = NewLogBackendResolver(cfg)

	// 兼容路径：未配置 backends / force_backend 时，直接用旧 loki 配置建客户端
	// 注意：ApplyLogOOMAutoDumpDefaults 后通常已启用 Service 识别
	if !cfg.UseBackendDetection() {
		service.detection = "legacy"
		lokiClient, err := NewLokiClient(&cfg.Loki)
		if err != nil {
			service.initErr = fmt.Errorf("Loki配置校验失败: %w", err)
			logger.Error("日志OOM自动Dump服务初始化失败: %v", service.initErr)
		} else {
			service.logBackend = lokiClient
			service.backendType = lokiClient.Type()
			logger.Info("日志OOM自动Dump服务初始化成功（legacy Loki模式: %s）", service.backendType)
		}
	} else {
		// 客户端在 Start 时按所在集群的日志 Service 创建
		service.detection = "auto"
		if strings.TrimSpace(cfg.ForceBackend) != "" {
			service.detection = "force"
		}
		logger.Info("日志OOM自动Dump服务初始化成功（将按集群内Service识别日志后端, detection=%s）", service.detection)
	}

	LogOOMAutoDump = service
}

// Start 启动服务
func (s *LogOOMAutoDumpService) Start() error {
	s.mu.Lock()
	if s.initErr != nil {
		err := s.initErr
		s.mu.Unlock()
		return err
	}
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	if s.config.NeedsLogPolling() {
		// Service 识别路径：解析 backend 并创建客户端
		if s.config.UseBackendDetection() {
			if err := s.resolveAndCreateBackend(context.Background()); err != nil {
				return err
			}
		}

		s.mu.RLock()
		backend := s.logBackend
		s.mu.RUnlock()
		if backend == nil {
			return fmt.Errorf("日志查询后端未初始化")
		}

		// 测试连接
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := backend.TestConnection(ctx); err != nil {
			return err
		}
	}

	// 清理可能无活跃 dump 心跳的遗留隔离 Pod（安全跳过正在 dump 中的隔离 Pod）
	s.reconcileQuarantined()

	s.mu.Lock()
	s.running = true
	s.stats.StartTime = time.Now()
	s.stopChan = make(chan struct{})
	s.mu.Unlock()

	logger.Info("OOM自动Dump服务启动，mode=%s, backend=%s, detection=%s, k8s=%s, 轮询间隔: %d秒",
		s.config.EffectiveTriggerMode(), s.backendType, s.detection, s.k8sVersion, s.config.Query.PollInterval)

	s.wg.Add(1)
	go s.monitorLoop()

	return nil
}

// resolveAndCreateBackend 与通用日志查询共用 Service 发现，版本信息仅用于展示。
func (s *LogOOMAutoDumpService) resolveAndCreateBackend(ctx context.Context) error {
	var majorMinor, gitVersion string
	cluster := K8s.Normalize(strings.TrimSpace(s.config.AutoTrigger.DefaultCluster))
	backend, err := s.resolver.ResolveForCluster(ctx, cluster)
	if err != nil {
		return err
	}
	detection := "auto"
	if strings.TrimSpace(s.config.ForceBackend) != "" {
		detection = "force"
	}
	// 展示信息最多等待两秒，获取失败不影响已成功的后端识别。
	versionCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	if ver, gerr := s.fetchClusterVersion(versionCtx); gerr == nil {
		majorMinor, gitVersion = ver.majorMinor, ver.gitVersion
	}
	cancel()

	s.mu.Lock()
	s.logBackend = backend
	s.backendType = backend.Type()
	s.detection = detection
	s.k8sVersion = majorMinor
	s.k8sGitVersion = gitVersion
	s.mu.Unlock()

	logger.Info("OOM日志后端已选择: type=%s, detection=%s, k8s_version=%s (%s)",
		backend.Type(), detection, majorMinor, gitVersion)
	return nil
}

type clusterVersionInfo struct {
	majorMinor string
	gitVersion string
}

// fetchClusterVersion 从 auto_trigger.default_cluster 读取 ServerVersion
func (s *LogOOMAutoDumpService) fetchClusterVersion(ctx context.Context) (*clusterVersionInfo, error) {
	// 未配置 default_cluster 时归一到唯一注册集群，不再硬失败
	cluster := K8s.Normalize(strings.TrimSpace(s.config.AutoTrigger.DefaultCluster))
	if cluster == "" {
		return nil, fmt.Errorf("尚无已注册集群，无法识别K8s版本")
	}

	majorMinor, gitVersion, err := fetchClusterVersionContext(ctx, cluster)
	if err != nil {
		return nil, err
	}

	return &clusterVersionInfo{
		majorMinor: majorMinor,
		gitVersion: gitVersion,
	}, nil
}

// Stop 停止服务
func (s *LogOOMAutoDumpService) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	s.running = false
	s.mu.Unlock()

	logger.Info("正在停止日志OOM自动Dump服务...")
	close(s.stopChan)
	s.wg.Wait()
	logger.Info("日志OOM自动Dump服务已停止")
}

// IsRunning 检查服务是否运行中
func (s *LogOOMAutoDumpService) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// monitorLoop 监控主循环
func (s *LogOOMAutoDumpService) monitorLoop() {
	defer s.wg.Done()

	pollSec := s.config.Query.PollInterval
	if pollSec <= 0 {
		pollSec = 30
	}
	ticker := time.NewTicker(time.Duration(pollSec) * time.Second)
	defer ticker.Stop()

	// 立即执行一次检查
	s.checkOOMLogs()

	for {
		select {
		case <-ticker.C:
			s.checkOOMLogs()
		case <-s.stopChan:
			return
		}
	}
}

// checkOOMLogs 检查OOM日志
func (s *LogOOMAutoDumpService) checkOOMLogs() {
	s.mu.Lock()
	s.stats.TotalChecks++
	s.stats.LastCheckTime = time.Now()
	s.mu.Unlock()

	// 先重试上轮推迟的重启（这些 Pod 不一定会再打 OOM 日志）
	if retry := s.drainPendingRestarts(); len(retry) > 0 {
		for _, entry := range retry {
			s.processOOMEntry(entry)
		}
	}

	// 纯回调模式不查询日志后端，仅保留上面的推迟重启重试
	if s.config != nil && !s.config.NeedsLogPolling() {
		return
	}

	timeoutSec := s.config.Loki.Timeout
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	// backends 配置的 timeout 优先在客户端 http.Client 上；context 用合理上限
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	// 构建时间范围
	end := time.Now()
	start := end.Add(-time.Duration(s.config.Query.LookbackWindow) * time.Second)

	s.mu.RLock()
	backend := s.logBackend
	s.mu.RUnlock()
	if backend == nil {
		logger.Error("日志查询后端未初始化，跳过本次检查")
		return
	}

	// 查询 OOM 日志（Loki / VLog）
	entries, err := backend.QueryOOMLogs(ctx, start, end,
		s.config.Query.TargetNamespaces,
		s.config.Query.Patterns)
	if err != nil {
		logger.Error("查询OOM日志失败(backend=%s): %v", backend.Type(), err)
		return
	}

	fresh := s.filterNewEntries(entries, end)
	if len(fresh) == 0 {
		logger.Debug("未发现新的OOM日志")
		return
	}

	logger.Info("发现 %d 条新的候选内存不足日志", len(fresh))

	s.mu.Lock()
	s.stats.TotalOOMFound += int64(len(fresh))
	now := time.Now()
	s.stats.LastOOMTime = &now
	s.mu.Unlock()

	for _, entry := range fresh {
		s.processOOMEntry(entry)
	}
}

// filterNewEntries 返回本轮首次出现的日志。
// 相邻两轮的回溯窗口有重叠，按 ns/pod/时间戳 去重，而不是按上次查询结束时间截断：
// 入库有延迟的日志（时间戳早于上一轮查询结束、但上一轮还查不到）在下一轮仍会被处理。
func (s *LogOOMAutoDumpService) filterNewEntries(entries []*OOMLogEntry, end time.Time) []*OOMLogEntry {
	// 早于两倍回溯窗口的记录不会再被查到，清理掉
	expire := end.Add(-2 * time.Duration(s.config.Query.LookbackWindow) * time.Second)
	for key, ts := range s.seen {
		if ts.Before(expire) {
			delete(s.seen, key)
		}
	}

	var fresh []*OOMLogEntry
	for _, entry := range entries {
		key := fmt.Sprintf("%s/%s/%d", entry.Namespace, entry.PodName, entry.Timestamp.UnixNano())
		if _, ok := s.seen[key]; ok {
			continue
		}
		s.seen[key] = entry.Timestamp
		fresh = append(fresh, entry)
	}
	return fresh
}

// processOOMEntry 处理单条OOM日志（独立超时，避免多条日志共享一个 ctx 导致后面的超时）
func (s *LogOOMAutoDumpService) processOOMEntry(entry *OOMLogEntry) {
	// 检查必要字段
	if entry.Namespace == "" || entry.PodName == "" {
		logger.Warn("OOM日志缺少必要字段，跳过: namespace=%s, pod=%s", entry.Namespace, entry.PodName)
		s.incrementSkipped()
		return
	}

	// 检查是否在排除列表中（静默跳过，不输出日志）
	if s.isAppExcluded(entry.AppName) || isKubeaSelfWorkload(entry.AppName) {
		s.incrementSkipped()
		return
	}

	logger.Info("处理OOM日志: namespace=%s, pod=%s, app=%s, time=%s",
		entry.Namespace, entry.PodName, entry.AppName, entry.Timestamp.Format(time.RFC3339))

	ctx, cancel := context.WithTimeout(context.Background(), oomEntryProcessTimeout)
	defer cancel()

	client, err := K8s.GetClient(s.config.AutoTrigger.DefaultCluster)
	if err != nil {
		logger.Error("获取集群客户端失败: %v", err)
		s.incrementSkipped()
		return
	}
	s.handleOOMEntry(ctx, client, entry)
}

// handleOOMEntry 取 Pod 后依次判断：是否值得 dump → 空窗期（窗内转重启）→ 触发 dump
func (s *LogOOMAutoDumpService) handleOOMEntry(ctx context.Context, client kubernetes.Interface, entry *OOMLogEntry) {
	s.entryMu.Lock()
	defer s.entryMu.Unlock()

	pod, err := client.CoreV1().Pods(entry.Namespace).Get(ctx, entry.PodName, metav1.GetOptions{})
	if err != nil {
		logger.Info("跳过dump: 获取Pod %s 失败: %v", entry.PodName, err)
		s.incrementSkipped()
		return
	}

	// hybrid 模式下：仅当 Pod 挂载了当前实例的 /oom-hook 时才屏蔽日志触发，过渡期旧回调 Pod 仍由日志兜底
	if !entry.FromHook && s.config != nil && s.config.EffectiveTriggerMode() != config.OOMTriggerModeLog && isPodOOMHookForCallback(pod, s.config.Webhook.CallbackURL) {
		logger.Debug("跳过日志OOM候选: pod=%s 已挂载当前实例 /oom-hook 钩子，仅响应真实JVM回调", entry.PodName)
		s.incrementSkipped()
		return
	}

	if reason := podNotDumpableReason(pod, entry); reason != "" && !nativeHookTarget(pod, entry) {
		logger.Info("跳过dump: pod=%s, 原因=%s", entry.PodName, reason)
		s.incrementSkipped()
		return
	}

	releaseOOMLock, lerr := s.acquireOOMDeployLock(ctx, pod, entry)
	if lerr != nil {
		logger.Warn("跳过dump: 获取分布式OOM锁超时: %v", lerr)
		s.incrementSkipped()
		return
	}
	defer releaseOOMLock()

	// 锁等待期间同一 Pod 可能已经被其他副本隔离或替换。
	latest, err := client.CoreV1().Pods(entry.Namespace).Get(ctx, entry.PodName, metav1.GetOptions{})
	if err != nil || latest.UID != pod.UID || !validDumpSource(ctx, latest, entry, s.config) {
		if nativeHookTarget(pod, entry) {
			// 采集容器可能还未启动。让文件扫描的下一次通知重新核验来源。
			s.releaseHookClaim(pod.UID, entry.Timestamp)
		}
		s.incrementSkipped()
		return
	}
	pod = latest
	if ok, reason := s.deduplicator.ShouldTriggerDump(pod, entry); !ok {
		if cs, found := FindPodContainerStatus(pod, entry.Container); nativeHookTarget(pod, entry) && found && (cs.RestartCount > 0 || cs.State.Running == nil || cs.ContainerID != entry.HookContainerID) {
			// 文件可以属于上一轮 JVM，空窗期内不得再重启替补 JVM。
			s.incrementSkipped()
			return
		}
		s.restartSkippedPod(ctx, client, pod, entry, reason)
		return
	}

	s.triggerDump(ctx, client, pod, entry)
}

// podNotDumpableReason 判断 Pod 当前是否值得 dump，返回跳过原因（空串表示可以 dump）。
// OOM 日志之后容器若已重启（如被 cgroup OOMKilled），Pod 仍是 Running，但 jmap 抓到的是新 JVM，没有分析价值。
func podNotDumpableReason(pod *corev1.Pod, entry *OOMLogEntry) string {
	if pod.DeletionTimestamp != nil {
		return "Pod正在删除"
	}
	if _, ok := pod.Labels[oomDumpQuarantineLabel]; ok {
		return "Pod已被隔离（dump进行中或待清理）"
	}
	if pod.Status.Phase != corev1.PodRunning {
		return fmt.Sprintf("Pod状态不是Running: %s", pod.Status.Phase)
	}

	container := oomContainerName(pod, entry)
	cs, ok := FindPodContainerStatus(pod, container)
	if !ok {
		return fmt.Sprintf("未找到容器%s的状态", container)
	}
	if cs.State.Running == nil {
		return fmt.Sprintf("容器%s未在运行", container)
	}
	// 来自 /oom-hook 回调且记录了初始 ContainerID 时，用精确 ContainerID 比对替代秒级 StartedAt 比较，
	// 彻底规避同秒内重启漏检与跨节点 NTP 时钟偏差误判
	if entry != nil && entry.FromHook && entry.HookContainerID != "" {
		if cs.ContainerID != "" && cs.ContainerID != entry.HookContainerID {
			return fmt.Sprintf("容器%s在OOM回调后已重启重建", container)
		}
		return ""
	}
	// StartedAt 精度为秒，只会早于真实启动时间，不会误判
	if startedAt := cs.State.Running.StartedAt.Time; startedAt.After(entry.Timestamp) {
		return fmt.Sprintf("容器%s在OOM之后已重启（启动于%s）", container, startedAt.Format(time.RFC3339))
	}
	return ""
}

// oomContainerName OOM 的目标容器：优先取显式指定的非边车容器，否则自动排除 otc-container 等边车取业务主容器
func oomContainerName(pod *corev1.Pod, entry *OOMLogEntry) string {
	var requested string
	if entry != nil {
		requested = entry.Container
	}
	return selectBusinessContainerName(pod, requested)
}


// restartSkippedPod 空窗期内不 dump 的 OOM Pod 改为重启（OOM 后的 JVM 留着只会带病运行）。
// 安全闸：Pod 有进行中的 dump（隔离失败的只读 dump / 手动 dump）不动；非 ReplicaSet 托管不动；
// 同一 Deployment 最多一个副本不可用（含正在 dump 的被隔离 Pod）——不满足就推迟，下轮检查重试。
func (s *LogOOMAutoDumpService) restartSkippedPod(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod, entry *OOMLogEntry, reason string) {
	key := pod.Namespace + "/" + pod.Name
	s.deletePendingRestart(key)

	if OOMDump != nil && OOMDump.HasActiveDump(pod.Namespace, pod.Name) {
		logger.Info("跳过dump与重启: pod=%s 有进行中的dump, 原因=%s", pod.Name, reason)
		s.incrementSkipped()
		return
	}
	if !replicaSetManaged(pod) {
		logger.Info("跳过dump: pod=%s, 原因=%s；非ReplicaSet托管，不重启", pod.Name, reason)
		s.incrementSkipped()
		return
	}
	if blocked, err := restartBlockedReason(ctx, client, pod); err != nil || blocked != "" {
		if err != nil {
			blocked = err.Error()
		}
		logger.Info("跳过dump，推迟重启: pod=%s, 原因=%s；%s", pod.Name, reason, blocked)
		s.putPendingRestart(key, entry)
		s.incrementSkipped()
		return
	}

	logger.Info("跳过dump，重启Pod: pod=%s, 原因=%s", pod.Name, reason)
	if err := restartOOMPod(ctx, client, pod); err != nil {
		logger.Error("重启OOM Pod失败，下轮重试: %s, err=%v", key, err)
		s.putPendingRestart(key, entry)
		s.incrementSkipped()
		return
	}
	logger.Info("OOM Pod已删除，ReplicaSet将重建: %s", key)
	s.mu.Lock()
	s.stats.TotalRestarted++
	s.mu.Unlock()
}

// replicaSetManaged Pod 是否由 ReplicaSet 托管（隔离与重启共用同一判定：删除/摘出后有人补副本）
func replicaSetManaged(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	return owner != nil && owner.Kind == "ReplicaSet" && pod.Labels[podTemplateHashLabel] != ""
}

// restartBlockedReason 重启会让同一 Deployment（独立 RS 则同一 RS）同时不可用的副本超过一个时，返回推迟原因
func restartBlockedReason(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod) (string, error) {
	rs, err := client.AppsV1().ReplicaSets(pod.Namespace).Get(ctx, metav1.GetControllerOf(pod).Name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("获取ReplicaSet失败: %w", err)
	}
	selector, desired := rs.Spec.Selector, rs.Spec.Replicas
	if owner := metav1.GetControllerOf(rs); owner != nil && owner.Kind == "Deployment" {
		dep, err := client.AppsV1().Deployments(pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("获取Deployment失败: %w", err)
		}
		selector, desired = dep.Spec.Selector, dep.Spec.Replicas
	}
	sel, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil {
		return "", fmt.Errorf("解析选择器失败: %w", err)
	}
	pods, err := client.CoreV1().Pods(pod.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return "", fmt.Errorf("列出副本失败: %w", err)
	}
	want := int32(1)
	if desired != nil {
		want = *desired
	}
	return availabilityBlockReason(pod, pods.Items, want), nil
}

// availabilityBlockReason 按期望副本数判断（等价 maxUnavailable=1，且始终至少留 1 个可用副本）：
// 除自身外的可用副本须不少于 max(desired-1, 1)，否则返回推迟原因。单副本因此不会被重启（重启即无副本可用）。
// 按期望数而非「看其他副本状态」：被隔离 Pod 的替补可能还没被 RS 创建出来，列表里根本看不到。
// 可用 = 就绪、未在删除、未被隔离（被隔离的已摘出流量）
func availabilityBlockReason(self *corev1.Pod, pods []corev1.Pod, desired int32) string {
	available := int32(0)
	for i := range pods {
		p := &pods[i]
		if p.UID == self.UID || p.Labels[oomDumpQuarantineLabel] != "" || p.DeletionTimestamp != nil || !isPodReady(p) {
			continue
		}
		available++
	}
	if need := max(desired-1, 1); available < need {
		return fmt.Sprintf("其他可用副本%d个（期望副本%d个），重启需至少%d个", available, desired, need)
	}
	return ""
}

// restartOOMPod 删除 Pod，由 ReplicaSet 重建；删除走正常的 terminationGracePeriod / preStop。
func restartOOMPod(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod) error {
	// 独立 ctx：调用方 ctx 可能已被前置查询耗去大半
	delCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pods := client.CoreV1().Pods(pod.Namespace)
	live, err := pods.Get(delCtx, pod.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if live.UID != pod.UID || live.DeletionTimestamp != nil || live.Labels[oomDumpQuarantineLabel] != "" {
		return nil
	}
	if live.ResourceVersion == "" || live.UID == "" {
		return fmt.Errorf("重启 Pod 缺少身份信息")
	}
	err = pods.Delete(delCtx, pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}})
	if err == nil || apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (s *LogOOMAutoDumpService) triggerDump(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod, entry *OOMLogEntry) {
	resp, quarantined, err := s.prepareAndStart(ctx, client, pod, entry)
	if err != nil {
		if entry.FromHook {
			s.releaseHookClaim(pod.UID, entry.Timestamp)
		}
		logger.Error("触发dump失败: %v", err)
		return
	}

	// 记录去重，开启空窗期（立即记录，挡住同轮其他副本与 dump 进行中的后续 OOM）
	token := s.deduplicator.RecordDump(pod, entry)

	// 更新统计
	s.mu.Lock()
	s.stats.TotalTriggered++
	now := time.Now()
	s.stats.LastTriggerTime = &now
	s.mu.Unlock()

	logger.Info("Dump任务已创建: dumpID=%s, status=%s", resp.DumpID, resp.Status)

	// ===== 步骤4: 等待 dump 结束：失败则缩短空窗期，隔离过的 Pod 一律删除 =====
	waitCfg := dumpWaitConfig{
		dumpSvc:      OOMDump,
		pollInterval: autoDumpPollInterval,
		waitTimeout:  autoDumpWaitTimeout,
	}
	s.finishWg.Add(1)
	go func() {
		defer s.finishWg.Done()
		s.finishDumpWithConfig(client, pod, entry, resp.DumpID, token, quarantined, waitCfg)
	}()
}

type dumpWaitConfig struct {
	dumpSvc      *OOMDumpService
	pollInterval time.Duration
	waitTimeout  time.Duration
}

// finishDump 等待 dump 进入终态。
// 未成功（失败、超时、记录丢失）时把空窗期缩短为失败重试冷却；
// 仅在执行确实停止且归属未变时删除：它已摘出流量且不归 RS 管理，留着只会残留。
func (s *LogOOMAutoDumpService) finishDump(client kubernetes.Interface, pod *corev1.Pod, entry *OOMLogEntry, dumpID string, token time.Time, quarantined bool) {
	s.finishDumpWithConfig(client, pod, entry, dumpID, token, quarantined, dumpWaitConfig{
		dumpSvc:      OOMDump,
		pollInterval: autoDumpPollInterval,
		waitTimeout:  autoDumpWaitTimeout,
	})
}

func (s *LogOOMAutoDumpService) finishDumpWithConfig(client kubernetes.Interface, pod *corev1.Pod, entry *OOMLogEntry, dumpID string, token time.Time, quarantined bool, cfg dumpWaitConfig) {
	if !waitDumpResultWith(cfg, dumpID) {
		s.deduplicator.MarkFailed(pod, entry, token)
	}
	if quarantined && cfg.dumpSvc != nil && cfg.dumpSvc.executionStopped(dumpID) {
		safeDeleteQuarantined(context.Background(), client, K8s.Normalize(oomDefaultCluster(s.config)), pod, dumpID)
	}
}

func waitDumpResultWith(cfg dumpWaitConfig, dumpID string) bool {
	if cfg.dumpSvc == nil {
		logger.Warn("OOMDump服务未初始化，无法等待Dump结果: %s", dumpID)
		return false
	}
	timeout := time.After(cfg.waitTimeout)
	ticker := time.NewTicker(cfg.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			logger.Warn("等待Dump完成超时: %s", dumpID)
			cfg.dumpSvc.cancelLocalOnly(dumpID)
			return false
		case <-ticker.C:
			status, errMsg, ok := cfg.dumpSvc.recordStatus(dumpID)
			switch {
			case !ok:
				logger.Warn("未找到Dump记录: %s", dumpID)
				return false
			case status == model.DumpStatusCompleted:
				logger.Info("Dump已完成: %s", dumpID)
				return true
			case status == model.DumpStatusFailed:
				logger.Warn("Dump失败: %s, 错误: %s", dumpID, errMsg)
				return false
			}
		}
	}
}

// incrementSkipped 增加跳过计数
func (s *LogOOMAutoDumpService) incrementSkipped() {
	s.mu.Lock()
	s.stats.TotalSkipped++
	s.mu.Unlock()
}

// GinOOMHookHandler 接收业务容器 JVM -XX:OnOutOfMemoryError 发来的内网 HTTP 回调（挂载于 :19191/oom-hook）
func GinOOMHookHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		svc := LogOOMAutoDump
		if svc == nil || svc.config == nil || !svc.config.Enabled || (!svc.IsRunning() && !isHAEnabled()) || svc.config.EffectiveTriggerMode() == config.OOMTriggerModeLog {
			c.JSON(http.StatusOK, gin.H{"status": "ignored", "reason": "oom hook disabled"})
			return
		}

		remoteIP := extractRemoteIP(c.Request.RemoteAddr)
		if remoteIP == "" {
			c.JSON(http.StatusBadRequest, gin.H{"status": "rejected", "reason": "empty remote ip"})
			return
		}

		requestedContainer := strings.TrimSpace(c.Param("container"))
		if requestedContainer == "" {
			requestedContainer = strings.TrimSpace(c.Query("container"))
		}

		client, err := K8s.GetClient(svc.config.AutoTrigger.DefaultCluster)
		if err != nil {
			logger.Error("/oom-hook 获取集群客户端失败: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "reason": "k8s client unavailable"})
			return
		}

		// 使用独立于 HTTP 连接的上下文：由于 HotSpot OnOutOfMemoryError 每个进程只触发一次，
		// 即使客户端 curl -m 3 超时先断开 TCP，服务端也必须完成一次性的 Pod 查找与 Dump 编排。
		code, body := svc.HandleOOMHook(context.Background(), client, remoteIP, requestedContainer, true)
		c.JSON(code, body)
	}
}

// extractRemoteIP 从 HTTP 请求 RemoteAddr 提取纯客户端 IP（刻意忽略 X-Forwarded-For 防止伪造）
func extractRemoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return strings.TrimSpace(remoteAddr)
	}
	return host
}

// HandleOOMHook 根据真实 TCP 源 IP 反查目标命名空间的 Running Pod 并触发自动隔离 + Dump。
// async=true 时立即返回 202 并在后台协程执行，确保濒死 JVM 内的 curl 毫秒级退出。
func (s *LogOOMAutoDumpService) HandleOOMHook(ctx context.Context, client kubernetes.Interface, remoteIP, requestedContainer string, async bool) (int, map[string]interface{}) {
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	pod, err := s.findRunningPodByIP(lookupCtx, client, remoteIP)
	if err != nil {
		logger.Error("/oom-hook 按源IP查找Pod失败: ip=%s, err=%v", remoteIP, err)
		return http.StatusInternalServerError, map[string]interface{}{"status": "error", "reason": "pod lookup failed"}
	}
	if pod == nil {
		logger.Warn("拒绝未知源IP的 /oom-hook 请求: ip=%s", remoteIP)
		return http.StatusForbidden, map[string]interface{}{"status": "rejected", "reason": "unrecognized pod ip"}
	}

	appName := podAppName(pod)
	if s.isAppExcluded(appName) || isKubeaSelfWorkload(appName, pod.Labels) {
		s.incrementSkipped()
		return http.StatusOK, map[string]interface{}{"status": "skipped", "reason": "excluded app"}
	}

	containerName := selectBusinessContainerName(pod, requestedContainer)
	if !validNativeHookContainer(pod, requestedContainer, containerName) {
		return http.StatusForbidden, map[string]interface{}{"status": "rejected", "reason": "invalid native target"}
	}
	now := time.Now()
	if !s.claimHookPodUID(pod.UID, now) {
		return http.StatusOK, map[string]interface{}{"status": "duplicate", "pod": pod.Name}
	}
	var hookContainerID string
	if cs, ok := FindPodContainerStatus(pod, containerName); ok {
		hookContainerID = cs.ContainerID
	}
	entry := &OOMLogEntry{
		Timestamp:       now,
		Namespace:       pod.Namespace,
		PodName:         pod.Name,
		AppName:         appName,
		Container:       containerName,
		NodeName:        pod.Spec.NodeName,
		LogContent:      "JVM -XX:OnOutOfMemoryError callback",
		FromHook:        true,
		HookContainerID: hookContainerID,
	}

	s.mu.Lock()
	s.stats.TotalOOMFound++
	s.stats.TotalHookReceived++
	s.stats.LastOOMTime = &now
	s.mu.Unlock()

	logger.Info("收到JVM OOM精准回调: namespace=%s, pod=%s, container=%s, app=%s, ip=%s",
		pod.Namespace, pod.Name, containerName, appName, remoteIP)

	run := func() {
		execCtx, execCancel := context.WithTimeout(context.Background(), oomEntryProcessTimeout)
		defer execCancel()
		s.handleOOMEntry(context.WithValue(execCtx, oomHookSourceKey{}, oomHookSource{pod.UID, remoteIP}), client, entry)
	}
	if async {
		go run()
	} else {
		run()
	}

	return http.StatusAccepted, map[string]interface{}{
		"status":    "accepted",
		"namespace": pod.Namespace,
		"pod":       pod.Name,
		"container": containerName,
	}
}

func isEligibleHookPod(p *corev1.Pod, remoteIP string) bool {
	if p == nil || p.Spec.HostNetwork {
		return false
	}
	if p.Status.PodIP != remoteIP {
		return false
	}
	if p.DeletionTimestamp != nil || p.Labels[oomDumpQuarantineLabel] != "" {
		return false
	}
	return p.Status.Phase == corev1.PodRunning
}

func (s *LogOOMAutoDumpService) findRunningPodByIP(ctx context.Context, client kubernetes.Interface, remoteIP string) (*corev1.Pod, error) {
	namespaces := oomTargetNamespaces(s.config)

	// 优先走内存 Informer 缓存（微秒级返回，杜绝 NodePort 外部噪音流量放大 apiserver List QPS）
	if InformerMgr != nil && s.config != nil {
		cluster := K8s.Normalize(strings.TrimSpace(s.config.AutoTrigger.DefaultCluster))
		if cluster != "" && InformerMgr.IsSynced(cluster) {
			if listers, err := InformerMgr.GetListers(cluster); err == nil && listers != nil && listers.Pods != nil {
				for _, ns := range namespaces {
					cachedPods, lerr := listers.Pods.Pods(ns).List(labels.Everything())
					if lerr != nil {
						continue
					}
					for _, p := range cachedPods {
						if isEligibleHookPod(p, remoteIP) {
							return p.DeepCopy(), nil
						}
					}
				}
				return nil, nil
			}
		}
	}

	for _, ns := range namespaces {
		pods, err := client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
			FieldSelector: "status.podIP=" + remoteIP,
		})
		if err != nil {
			return nil, err
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if isEligibleHookPod(p, remoteIP) {
				return p, nil
			}
		}
	}
	return nil, nil
}

// isAppExcluded 检查应用是否在排除列表中
func (s *LogOOMAutoDumpService) isAppExcluded(appName string) bool {
	if s == nil {
		return false
	}
	return isOOMAppExcluded(s.config, appName)
}

// GetStatus 获取服务状态
func (s *LogOOMAutoDumpService) GetStatus() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status := "stopped"
	if s.running {
		status = "running"
	}

	result := map[string]interface{}{
		"status":          status,
		"enabled":         s.config.Enabled,
		"trigger_mode":    s.config.EffectiveTriggerMode(),
		"webhook_enabled": s.config.WebhookEnabled(),
		"webhook_running": OOMInjector != nil && OOMInjector.IsRunning(),
		"poll_interval":   s.config.Query.PollInterval,
		"namespaces":      s.config.Query.TargetNamespaces,
		"detection":       s.detection,
		"backend":         string(s.backendType),
		// 兼容旧字段
		"loki_endpoint":     s.config.Loki.Endpoint,
		"loki_mode":         normalizeLokiMode(s.config.Loki.Mode),
		"tenant_configured": strings.TrimSpace(s.config.Loki.TenantID) != "",
	}
	if s.k8sVersion != "" {
		result["k8s_version"] = s.k8sVersion
	}
	if s.k8sGitVersion != "" {
		result["k8s_git_version"] = s.k8sGitVersion
	}
	if s.config.AutoTrigger.DefaultCluster != "" {
		result["cluster"] = s.config.AutoTrigger.DefaultCluster
	}
	if s.config.ForceBackend != "" {
		result["force_backend"] = s.config.ForceBackend
	}

	// 从实际 backend 覆盖展示字段
	if s.logBackend != nil {
		result["backend"] = string(s.logBackend.Type())
		if lc, ok := s.logBackend.(*LokiClient); ok {
			result["loki_mode"] = lc.mode
			result["loki_endpoint"] = lc.endpoint
			result["tenant_configured"] = lc.tenantID != ""
		}
		if vc, ok := s.logBackend.(*VLogClient); ok {
			result["vlog_endpoint"] = vc.endpoint
			result["tenant_configured"] = vc.authToken != ""
		}
	}
	if s.initErr != nil {
		result["init_error"] = s.initErr.Error()
	}

	if s.running {
		result["uptime"] = time.Since(s.stats.StartTime).String()
		result["start_time"] = s.stats.StartTime.Format(time.RFC3339)
	}

	return result
}

// GetStats 获取统计信息
func (s *LogOOMAutoDumpService) GetStats() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := map[string]interface{}{
		"total_checks":        s.stats.TotalChecks,
		"total_oom_found":     s.stats.TotalOOMFound,
		"total_hook_received": s.stats.TotalHookReceived,
		"total_triggered":     s.stats.TotalTriggered,
		"total_skipped":       s.stats.TotalSkipped,
		"total_restarted":     s.stats.TotalRestarted,
	}

	if !s.stats.LastCheckTime.IsZero() {
		result["last_check_time"] = s.stats.LastCheckTime.Format(time.RFC3339)
	}
	if s.stats.LastOOMTime != nil {
		result["last_oom_time"] = s.stats.LastOOMTime.Format(time.RFC3339)
	}
	if s.stats.LastTriggerTime != nil {
		result["last_trigger_time"] = s.stats.LastTriggerTime.Format(time.RFC3339)
	}

	// 合并去重统计
	dedupStats := s.deduplicator.GetStats()
	result["dedup"] = dedupStats

	return result
}

// TestLokiConnection 测试日志后端连接（兼容旧 API 名）
func (s *LogOOMAutoDumpService) TestLokiConnection(ctx context.Context) error {
	if s.initErr != nil {
		return s.initErr
	}
	if !s.config.NeedsLogPolling() {
		return fmt.Errorf("纯 hook 模式未启用日志查询后端")
	}

	s.mu.RLock()
	backend := s.logBackend
	s.mu.RUnlock()

	// Service 识别路径且尚未 Start：临时解析并探测
	if backend == nil && s.config.UseBackendDetection() {
		if err := s.resolveAndCreateBackend(ctx); err != nil {
			return err
		}
		s.mu.RLock()
		backend = s.logBackend
		s.mu.RUnlock()
	}
	if backend == nil {
		return fmt.Errorf("日志查询后端未初始化")
	}
	return backend.TestConnection(ctx)
}

// GetLokiLabels 获取日志后端 Labels（用于调试，兼容旧 API 名）
func (s *LogOOMAutoDumpService) GetLokiLabels(ctx context.Context) ([]string, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}
	if !s.config.NeedsLogPolling() {
		return nil, fmt.Errorf("纯 hook 模式未启用日志查询后端")
	}

	s.mu.RLock()
	backend := s.logBackend
	s.mu.RUnlock()

	if backend == nil && s.config.UseBackendDetection() {
		if err := s.resolveAndCreateBackend(ctx); err != nil {
			return nil, err
		}
		s.mu.RLock()
		backend = s.logBackend
		s.mu.RUnlock()
	}
	if backend == nil {
		return nil, fmt.Errorf("日志查询后端未初始化")
	}
	return backend.GetLabels(ctx)
}
