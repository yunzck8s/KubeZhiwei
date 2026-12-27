package service

import (
	"context"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

const (
	apmWorldCacheTTL     = 30 * time.Second
	apmLastSeenPodIPTTL  = 15 * time.Minute
)

// ApmListenAddr 描述实例暴露的 IP:Port 监听端点
type ApmListenAddr struct {
	IP   string
	Port string
}

// ApmWorldNode 节点资源快照
type ApmWorldNode struct {
	Name          string
	MachineID     string
	SystemUUID    string
	PrimaryIP     string
	IPs           []string
	KernelVersion string
	CPUCores      float64
	CPUUsagePct   float64
	MemTotalBytes float64
	MemAvailBytes float64
	AgentReady    bool
}

// ApmInstanceSnapshot 应用下的单个实例（K8s Pod / HostService@node / DockerContainer）
type ApmInstanceSnapshot struct {
	ID              string
	Name            string
	PodName         string
	Namespace       string
	NodeName        string
	MachineID       string
	PodIP           string
	HostNetwork     bool
	Phase           string
	Ready           bool
	ReadyContainers int
	TotalContainers int
	Restarts        int64
	OOMKills        int64
	WaitingReason   string
	CPUUsageCores   float64
	CPULimitCores   float64
	CPUThrottledSec float64
	MemRSSBytes     float64
	MemLimitBytes   float64
	DiskUsedBytes   float64
	DiskSizeBytes   float64
	IOPressureSec   float64
	NetRTTSeconds   float64
	LogErrors       float64
	JVMVersion      string
	JVMHeapUsed     float64
	JVMHeapMax      float64
	JVMGCTimeSec    float64
	GoAllocBytesSec float64
	DotNetVersion   string
	Listens         []ApmListenAddr
	Containers      []string
	KubeaRef        *KubeaWorkloadRef

	partialMemLimits map[string]float64
	containerPeak    apmMemoryPeak
}

// ApmEdgeSnapshot 有向调用边聚合指标（Source -> Target）
type ApmEdgeSnapshot struct {
	ID            string
	SourceID      string
	TargetID      string
	Protocols     map[string]struct{}
	TotalRPS      float64
	ErrorRPS      float64
	LatencySumSec float64
	LatencyReqRPS float64
	P95LatencyMs  float64
	TCPConnectRPS float64
	TCPFailedRPS  float64
	TCPActiveConn float64
	TCPRetransRPS float64
	TxBytesPerSec float64
	RxBytesPerSec float64
	NetRTTSeconds float64
	IsInfraNoise  bool
}

// ApmAppSnapshot 合成后的应用实体（K8s Workload / HostService / Docker / ExternalService）
type ApmAppSnapshot struct {
	ID                string
	Cluster           string
	Namespace         string
	Kind              string
	Name              string
	Category          string
	TierHint          string
	Icon              string
	TechName          string
	TechSource        string
	External          bool
	IsBatchIsolated   bool
	DesiredReplicas   int
	ReadyInstances    int
	Labels            map[string]string
	ServiceVIPs       []string
	ListenPorts       []string
	Instances         []*ApmInstanceSnapshot
	KubeaRef          *KubeaWorkloadRef
	InboundRPS        float64
	InboundErrorRPS   float64
	InboundP95Ms      float64
	DNSRequestsRPS    float64
	DNSErrorRPS       float64
	DNSP95Ms          float64
	LogErrorCount     float64
	LogSamples        []CorootLogPattern
	HasMetrics        bool
	RuntimeKind       string // "jvm" | "go" | "dotnet" | ""
	RuntimeVersion    string
}

// ApmWorld 集群级拓扑与健康快照
type ApmWorld struct {
	Cluster         string
	BuiltAt         time.Time
	WindowFrom      time.Time
	WindowTo        time.Time
	PromRange       string
	MetricsReady    bool
	MetricsBackend  string
	MetricsError    string
	NodeAgentNodes  int
	Nodes           map[string]*ApmWorldNode
	Apps            map[string]*ApmAppSnapshot
	Edges           map[string]*ApmEdgeSnapshot
	PodIPToAppID    map[string]string
	PodIPToPodName  map[string]string
	PodIPToNS       map[string]string
	VIPToAppIDs     map[string][]string
	ListenToAppID   map[ApmListenAddr]string
	ContainerToApp  map[string]string
	IPToFQDN        map[string]string
	AuxPodIPs       []string
	AuxServiceNames []string
}

type apmWorldCacheEntry struct {
	world     *ApmWorld
	expiresAt time.Time
}

type lastSeenPodIPEntry struct {
	appID     string
	expiresAt time.Time
}

// ApmWorldBuilder 负责并发拉取 K8s 资源与 PromQL 指标并合成多集群拓扑快照
type ApmWorldBuilder struct {
	metricsResolver   *ApmMetricsResolver
	k8sClientProvider func(cluster string) (kubernetes.Interface, error)
	nowFn             func() time.Time

	sf            singleflight.Group
	mu            sync.RWMutex
	cache         map[string]apmWorldCacheEntry
	lastSeenMu    sync.RWMutex
	lastSeenPodIP map[string]lastSeenPodIPEntry
}

// NewApmWorldBuilder 创建拓扑快照构建器
func NewApmWorldBuilder(
	metricsResolver *ApmMetricsResolver,
	k8sClientProvider func(cluster string) (kubernetes.Interface, error),
) *ApmWorldBuilder {
	if k8sClientProvider == nil {
		k8sClientProvider = func(cluster string) (kubernetes.Interface, error) {
			cs, err := K8s.GetClient(cluster)
			if err != nil || cs == nil {
				return nil, err
			}
			return cs, nil
		}
	}
	return &ApmWorldBuilder{
		metricsResolver:   metricsResolver,
		k8sClientProvider: k8sClientProvider,
		nowFn:             time.Now,
		cache:             make(map[string]apmWorldCacheEntry),
		lastSeenPodIP:     make(map[string]lastSeenPodIPEntry),
	}
}

// InvalidateAll 清空全部集群快照缓存（数据源配置变更时调用）
func (b *ApmWorldBuilder) InvalidateAll() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.cache = make(map[string]apmWorldCacheEntry)
	b.mu.Unlock()
}

// ParseApmTimeWindow 解析前端传入的相对/绝对时间窗并返回 (from, to, promStep)
func ParseApmTimeWindow(fromRaw, toRaw string, now time.Time) (time.Time, time.Time, time.Duration) {
	to := parseSingleApmTime(toRaw, now, now)
	from := parseSingleApmTime(fromRaw, now, to.Add(-time.Hour))
	if !from.Before(to) {
		from = to.Add(-time.Hour)
	}
	span := to.Sub(from)
	if span < time.Minute {
		from = to.Add(-time.Minute)
		span = time.Minute
	}
	step := span / 60
	switch {
	case step <= 15*time.Second:
		step = 15 * time.Second
	case step <= 30*time.Second:
		step = 30 * time.Second
	case step <= time.Minute:
		step = time.Minute
	case step <= 5*time.Minute:
		step = 5 * time.Minute
	case step <= 15*time.Minute:
		step = 15 * time.Minute
	default:
		step = time.Hour
	}
	return from, to, step
}

func parseSingleApmTime(raw string, now, fallback time.Time) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "now") {
		return now
	}
	if strings.HasPrefix(strings.ToLower(s), "now-") {
		durStr := strings.TrimSpace(s[4:])
		if d, ok := parseFlexibleDuration(durStr); ok && d > 0 {
			return now.Add(-d)
		}
	}
	if d, ok := parseFlexibleDuration(s); ok && d > 0 {
		return now.Add(-d)
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n > 1e12 {
			return time.UnixMilli(n)
		}
		return time.Unix(n, 0)
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return fallback
}

func parseFlexibleDuration(raw string) (time.Duration, bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 0, false
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err == nil && days > 0 {
			return time.Duration(days * float64(24*time.Hour)), true
		}
	}
	if strings.HasSuffix(s, "w") {
		weeks, err := strconv.ParseFloat(strings.TrimSuffix(s, "w"), 64)
		if err == nil && weeks > 0 {
			return time.Duration(weeks * float64(7*24*time.Hour)), true
		}
	}
	d, err := time.ParseDuration(s)
	return d, err == nil && d > 0
}

func promRangeLiteral(from, to time.Time) string {
	span := to.Sub(from)
	switch {
	case span <= 20*time.Minute:
		return "3m"
	case span <= 6*time.Hour:
		return "5m"
	case span <= 24*time.Hour:
		return "15m"
	default:
		return "1h"
	}
}

// BuildWorld 获取或构建目标集群的完整拓扑与健康世界快照（内置 30s 缓存 + singleflight）
func (b *ApmWorldBuilder) BuildWorld(ctx context.Context, cluster, fromRaw, toRaw string, refresh bool) (*ApmWorld, error) {
	return b.buildWorld(ctx, cluster, fromRaw, toRaw, refresh, false)
}

// BuildWorldLite 获取或构建轻量拓扑与健康世界快照（供应用列表与服务地图使用，跳过高基数详情 PromQL）
func (b *ApmWorldBuilder) BuildWorldLite(ctx context.Context, cluster, fromRaw, toRaw string, refresh bool) (*ApmWorld, error) {
	return b.buildWorld(ctx, cluster, fromRaw, toRaw, refresh, true)
}

func (b *ApmWorldBuilder) buildWorld(ctx context.Context, cluster, fromRaw, toRaw string, refresh, lite bool) (*ApmWorld, error) {
	norm := normalizeApmCluster(cluster)
	now := b.nowFn()
	from, to, _ := ParseApmTimeWindow(fromRaw, toRaw, now)
	promRange := promRangeLiteral(from, to)
	// 若查询的是实时窗口（to 距 now < 2m），共享同一个实时缓存槽位，使 Applications / ServiceMap / Detail 30s 内零重复抓取
	timeBucket := "live"
	if now.Sub(to) > 2*time.Minute {
		timeBucket = strconv.FormatInt(to.Unix()/60, 10)
	}
	fullKey := norm + "|" + promRange + "|" + timeBucket
	cacheKey := fullKey
	if lite {
		cacheKey = fullKey + "|lite"
	}

	if !refresh {
		b.mu.RLock()
		if ent, ok := b.cache[fullKey]; ok && now.Before(ent.expiresAt) && ent.world != nil {
			b.mu.RUnlock()
			return ent.world, nil
		}
		if lite {
			if ent, ok := b.cache[cacheKey]; ok && now.Before(ent.expiresAt) && ent.world != nil {
				b.mu.RUnlock()
				return ent.world, nil
			}
		}
		b.mu.RUnlock()
	}

	sfKey := cacheKey
	if refresh {
		sfKey += "|refresh|" + strconv.FormatInt(now.UnixNano(), 10)
	}
	val, err, _ := b.sf.Do(sfKey, func() (any, error) {
		buildCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		w, buildErr := b.buildWorldUncached(buildCtx, norm, from, to, promRange, lite)
		if buildErr != nil {
			return nil, buildErr
		}
		b.mu.Lock()
		b.cache[cacheKey] = apmWorldCacheEntry{
			world:     w,
			expiresAt: b.nowFn().Add(apmWorldCacheTTL),
		}
		b.mu.Unlock()
		return w, nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*ApmWorld), nil
}

// GetCachedWorldOrLight 优先复用未过期的世界快照缓存；未命中时仅做轻量 K8s Pod/Service 名字反查（零 PromQL 阻塞）
func (b *ApmWorldBuilder) GetCachedWorldOrLight(ctx context.Context, cluster, fromRaw, toRaw string) *ApmWorld {
	if b == nil {
		return nil
	}
	norm := normalizeApmCluster(cluster)
	now := b.nowFn()
	from, to, _ := ParseApmTimeWindow(fromRaw, toRaw, now)
	promRange := promRangeLiteral(from, to)
	timeBucket := "live"
	if now.Sub(to) > 2*time.Minute {
		timeBucket = strconv.FormatInt(to.Unix()/60, 10)
	}
	fullKey := norm + "|" + promRange + "|" + timeBucket
	liteKey := fullKey + "|lite"

	b.mu.RLock()
	for _, k := range []string{fullKey, liteKey} {
		if ent, ok := b.cache[k]; ok && now.Before(ent.expiresAt) && ent.world != nil {
			b.mu.RUnlock()
			return ent.world
		}
	}
	for k, ent := range b.cache {
		if strings.HasPrefix(k, norm+"|") && !strings.HasSuffix(k, "|light") && now.Before(ent.expiresAt) && ent.world != nil {
			b.mu.RUnlock()
			return ent.world
		}
	}
	if ent, ok := b.cache[norm+"|light"]; ok && now.Before(ent.expiresAt) && ent.world != nil {
		b.mu.RUnlock()
		return ent.world
	}
	b.mu.RUnlock()

	val, _, _ := b.sf.Do(norm+"|light", func() (any, error) {
		lightCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		w := b.buildLightK8sWorld(lightCtx, norm, from, to)
		b.mu.Lock()
		b.cache[norm+"|light"] = apmWorldCacheEntry{
			world:     w,
			expiresAt: b.nowFn().Add(apmWorldCacheTTL),
		}
		b.mu.Unlock()
		return w, nil
	})
	if w, ok := val.(*ApmWorld); ok {
		return w
	}
	return nil
}

func (b *ApmWorldBuilder) buildLightK8sWorld(ctx context.Context, cluster string, from, to time.Time) *ApmWorld {
	w := &ApmWorld{
		Cluster:        cluster,
		BuiltAt:        b.nowFn(),
		WindowFrom:     from,
		WindowTo:       to,
		Apps:           make(map[string]*ApmAppSnapshot),
		Edges:          make(map[string]*ApmEdgeSnapshot),
		PodIPToAppID:   make(map[string]string),
		PodIPToPodName: make(map[string]string),
		PodIPToNS:      make(map[string]string),
		VIPToAppIDs:    make(map[string][]string),
		ListenToAppID:  make(map[ApmListenAddr]string),
		ContainerToApp: make(map[string]string),
		IPToFQDN:       make(map[string]string),
	}
	if b.metricsResolver != nil {
		if cached, ok := b.metricsResolver.PeekCached(cluster); ok {
			w.MetricsReady = true
			w.MetricsBackend = cached.EndpointLabel
		}
	}

	cs, _ := b.k8sClientProvider(cluster)
	var pods []corev1.Pod
	var services []corev1.Service
	if listers, ok := resolveSyncedListers(cluster, cs, InformerPods); ok {
		if ptrs, err := listers.Pods.List(labels.Everything()); err == nil {
			pods = make([]corev1.Pod, 0, len(ptrs))
			for _, p := range ptrs {
				if p != nil {
					pods = append(pods, *p)
				}
			}
		}
	} else if cs != nil {
		if list, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{}); err == nil && list != nil {
			pods = list.Items
		}
	}
	if listers, ok := resolveSyncedListers(cluster, cs, InformerServices); ok {
		if ptrs, err := listers.Services.List(labels.Everything()); err == nil {
			services = make([]corev1.Service, 0, len(ptrs))
			for _, s := range ptrs {
				if s != nil {
					services = append(services, *s)
				}
			}
		}
	} else if cs != nil {
		if list, err := cs.CoreV1().Services("").List(ctx, metav1.ListOptions{}); err == nil && list != nil {
			services = list.Items
		}
	}

	rsOwner := map[string]string{}
	jobOwner := map[string]string{}
	for i := range pods {
		pod := &pods[i]
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		kind, ownerName := resolvePodWorkloadOwner(pod, rsOwner, jobOwner)
		id := formatApmAppID(cluster, pod.Namespace, kind, ownerName)
		app := w.Apps[id]
		if app == nil {
			cat, tier, icon, tech := classifyAppCategoryAndTier(pod.Namespace, kind, ownerName, nil, false)
			app = &ApmAppSnapshot{
				ID:        id,
				Cluster:   cluster,
				Namespace: pod.Namespace,
				Kind:      kind,
				Name:      ownerName,
				Category:  cat,
				TierHint:  tier,
				Icon:      icon,
				TechName:  tech,
				Labels:    pod.Labels,
			}
			w.Apps[id] = app
		}
		podIP := strings.TrimSpace(pod.Status.PodIP)
		if podIP != "" && !pod.Spec.HostNetwork {
			w.PodIPToAppID[podIP] = id
			w.PodIPToPodName[podIP] = pod.Name
			w.PodIPToNS[podIP] = pod.Namespace
			if app.Category != "application" {
				w.AuxPodIPs = appendUniqueStr(w.AuxPodIPs, podIP)
			}
		}
		if app.Category != "application" {
			w.AuxServiceNames = appendUniqueStr(w.AuxServiceNames, app.Name)
		}
		for _, c := range PodRuntimeContainerSpecs(pod) {
			for _, cp := range c.Ports {
				if cp.ContainerPort > 0 && podIP != "" && !pod.Spec.HostNetwork {
					w.ListenToAppID[ApmListenAddr{IP: podIP, Port: strconv.Itoa(int(cp.ContainerPort))}] = id
				}
			}
		}
	}
	for i := range services {
		svc := &services[i]
		if len(svc.Spec.Selector) == 0 {
			continue
		}
		sel := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))
		var targets []string
		for _, app := range w.Apps {
			if app.Namespace == svc.Namespace && len(app.Labels) > 0 && sel.Matches(labels.Set(app.Labels)) {
				targets = appendUniqueStr(targets, app.ID)
			}
		}
		if len(targets) == 0 {
			continue
		}
		for _, cip := range append([]string{svc.Spec.ClusterIP}, svc.Spec.ClusterIPs...) {
			cip = strings.TrimSpace(cip)
			if cip == "" || cip == "None" {
				continue
			}
			w.VIPToAppIDs[cip] = appendUniqueSlice(w.VIPToAppIDs[cip], targets)
			for _, sp := range svc.Spec.Ports {
				if sp.Port > 0 {
					hp := net.JoinHostPort(cip, strconv.Itoa(int(sp.Port)))
					w.VIPToAppIDs[hp] = appendUniqueSlice(w.VIPToAppIDs[hp], targets)
				}
			}
		}
	}
	return w
}

type k8sRawInventory struct {
	nodes          []corev1.Node
	pods           []corev1.Pod
	replicaSets    []appsv1.ReplicaSet
	deployments    []appsv1.Deployment
	statefulSets   []appsv1.StatefulSet
	daemonSets     []appsv1.DaemonSet
	jobs           []batchv1.Job
	cronJobs       []batchv1.CronJob
	services       []corev1.Service
	endpointSlices []discoveryv1.EndpointSlice
	endpoints      []corev1.Endpoints
}

func loadSliceFromListerOrAPI[T any](
	ctx context.Context,
	cluster string,
	cs kubernetes.Interface,
	res InformerResource,
	listerFn func(*ClusterListers) ([]*T, error),
	apiFn func(context.Context) ([]T, error),
) ([]T, error) {
	if listers, ok := resolveSyncedListers(cluster, cs, res); ok {
		if ptrs, err := listerFn(listers); err == nil {
			items := make([]T, 0, len(ptrs))
			for _, p := range ptrs {
				if p != nil {
					items = append(items, *p)
				}
			}
			return items, nil
		}
	}
	if cs == nil {
		return nil, nil
	}
	return apiFn(ctx)
}

func goLoadInv[T any](
	g *errgroup.Group,
	ctx context.Context,
	cluster string,
	cs kubernetes.Interface,
	res InformerResource,
	dest *[]T,
	listerFn func(*ClusterListers) ([]*T, error),
	apiFn func(context.Context) ([]T, error),
	fatal bool,
) {
	g.Go(func() error {
		items, err := loadSliceFromListerOrAPI(ctx, cluster, cs, res, listerFn, apiFn)
		if err != nil {
			if fatal {
				return err
			}
			return nil
		}
		*dest = items
		return nil
	})
}

func (b *ApmWorldBuilder) loadK8sInventory(ctx context.Context, cluster string, cs kubernetes.Interface) (*k8sRawInventory, error) {
	inv := &k8sRawInventory{}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)

	goLoadInv(g, gctx, cluster, cs, InformerNodes, &inv.nodes,
		func(l *ClusterListers) ([]*corev1.Node, error) { return l.Nodes.List(labels.Everything()) },
		func(c context.Context) ([]corev1.Node, error) {
			l, err := cs.CoreV1().Nodes().List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerPods, &inv.pods,
		func(l *ClusterListers) ([]*corev1.Pod, error) { return l.Pods.List(labels.Everything()) },
		func(c context.Context) ([]corev1.Pod, error) {
			l, err := cs.CoreV1().Pods("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, true)
	goLoadInv(g, gctx, cluster, cs, InformerReplicaSets, &inv.replicaSets,
		func(l *ClusterListers) ([]*appsv1.ReplicaSet, error) { return l.ReplicaSets.List(labels.Everything()) },
		func(c context.Context) ([]appsv1.ReplicaSet, error) {
			l, err := cs.AppsV1().ReplicaSets("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerDeployments, &inv.deployments,
		func(l *ClusterListers) ([]*appsv1.Deployment, error) { return l.Deployments.List(labels.Everything()) },
		func(c context.Context) ([]appsv1.Deployment, error) {
			l, err := cs.AppsV1().Deployments("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerStatefulSets, &inv.statefulSets,
		func(l *ClusterListers) ([]*appsv1.StatefulSet, error) { return l.StatefulSets.List(labels.Everything()) },
		func(c context.Context) ([]appsv1.StatefulSet, error) {
			l, err := cs.AppsV1().StatefulSets("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerDaemonSets, &inv.daemonSets,
		func(l *ClusterListers) ([]*appsv1.DaemonSet, error) { return l.DaemonSets.List(labels.Everything()) },
		func(c context.Context) ([]appsv1.DaemonSet, error) {
			l, err := cs.AppsV1().DaemonSets("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerJobs, &inv.jobs,
		func(l *ClusterListers) ([]*batchv1.Job, error) { return l.Jobs.List(labels.Everything()) },
		func(c context.Context) ([]batchv1.Job, error) {
			l, err := cs.BatchV1().Jobs("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerCronJobs, &inv.cronJobs,
		func(l *ClusterListers) ([]*batchv1.CronJob, error) { return l.CronJobs.List(labels.Everything()) },
		func(c context.Context) ([]batchv1.CronJob, error) {
			l, err := cs.BatchV1().CronJobs("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	goLoadInv(g, gctx, cluster, cs, InformerServices, &inv.services,
		func(l *ClusterListers) ([]*corev1.Service, error) { return l.Services.List(labels.Everything()) },
		func(c context.Context) ([]corev1.Service, error) {
			l, err := cs.CoreV1().Services("").List(c, metav1.ListOptions{})
			if err != nil || l == nil {
				return nil, err
			}
			return l.Items, nil
		}, false)
	g.Go(func() error {
		if cs == nil {
			return nil
		}
		if list, err := cs.DiscoveryV1().EndpointSlices("").List(gctx, metav1.ListOptions{}); err == nil && list != nil && len(list.Items) > 0 {
			inv.endpointSlices = list.Items
			return nil
		}
		if list, err := cs.CoreV1().Endpoints("").List(gctx, metav1.ListOptions{}); err == nil && list != nil {
			inv.endpoints = list.Items
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}
	return inv, nil
}

func formatApmAppID(cluster, ns, kind, name string) string {
	if ns == "" {
		ns = "_"
	}
	return fmt.Sprintf("%s:%s:%s:%s", cluster, ns, kind, name)
}

func buildKubeaWorkloadRef(kind, ns, name string) *KubeaWorkloadRef {
	if name == "" {
		return nil
	}
	switch kind {
	case "Deployment":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: kind, Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/deployment/%s/%s", ns, name)}
		}
	case "StatefulSet":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: kind, Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/statefulset/%s/%s", ns, name)}
		}
	case "DaemonSet":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: kind, Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/daemonset/%s/%s", ns, name)}
		}
	case "CronJob":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: kind, Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/cronjob/%s/%s", ns, name)}
		}
	case "Job":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: kind, Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/job/%s/%s", ns, name)}
		}
	case "Pod", "StaticPod":
		if ns != "" && ns != "_" {
			return &KubeaWorkloadRef{Kind: "Pod", Namespace: ns, Name: name, Route: fmt.Sprintf("/workloads/pods?namespace=%s&keyword=%s", ns, name)}
		}
	}
	return nil
}

func (b *ApmWorldBuilder) buildWorldUncached(ctx context.Context, cluster string, from, to time.Time, promRange string, lite bool) (*ApmWorld, error) {
	w := &ApmWorld{
		Cluster:        cluster,
		BuiltAt:        b.nowFn(),
		WindowFrom:     from,
		WindowTo:       to,
		PromRange:      promRange,
		Nodes:          make(map[string]*ApmWorldNode),
		Apps:           make(map[string]*ApmAppSnapshot),
		Edges:          make(map[string]*ApmEdgeSnapshot),
		PodIPToAppID:   make(map[string]string),
		PodIPToPodName: make(map[string]string),
		PodIPToNS:      make(map[string]string),
		VIPToAppIDs:    make(map[string][]string),
		ListenToAppID:  make(map[ApmListenAddr]string),
		ContainerToApp: make(map[string]string),
		IPToFQDN:       make(map[string]string),
	}

	var (
		inv     *k8sRawInventory
		invErr  error
		batches *apmRawPromBatches
	)
	cs, csErr := b.k8sClientProvider(cluster)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		inv, invErr = b.loadK8sInventory(ctx, cluster, cs)
	}()
	go func() {
		defer wg.Done()
		batches = b.loadPromBatches(ctx, cluster, to, promRange, lite)
	}()
	wg.Wait()

	if csErr != nil && (inv == nil || len(inv.pods) == 0) && (batches == nil || !batches.ready) {
		return nil, fmt.Errorf("集群 %s 无法连接 K8s API (%v) 且指标后端不可用 (%s)", cluster, csErr, safeErrStr(batches))
	}
	if invErr != nil && (batches == nil || !batches.ready) {
		return nil, fmt.Errorf("拉取集群 %s K8s 资源失败: %w", cluster, invErr)
	}
	if inv == nil {
		inv = &k8sRawInventory{}
	}
	if batches != nil {
		w.MetricsReady = batches.ready
		w.MetricsBackend = batches.backendLabel
		w.MetricsError = batches.errMsg
	}

	// 1. 合成节点与 MachineID 索引
	machineToNode := make(map[string]*ApmWorldNode)
	sysUUIDToNode := make(map[string]*ApmWorldNode)
	for i := range inv.nodes {
		kn := &inv.nodes[i]
		nd := &ApmWorldNode{
			Name:          kn.Name,
			MachineID:     strings.TrimSpace(kn.Status.NodeInfo.MachineID),
			SystemUUID:    strings.TrimSpace(kn.Status.NodeInfo.SystemUUID),
			KernelVersion: kn.Status.NodeInfo.KernelVersion,
		}
		if qty, ok := kn.Status.Capacity[corev1.ResourceCPU]; ok {
			nd.CPUCores = float64(qty.MilliValue()) / 1000.0
		}
		if qty, ok := kn.Status.Capacity[corev1.ResourceMemory]; ok {
			nd.MemTotalBytes = float64(qty.Value())
		}
		var extIP string
		for _, addr := range kn.Status.Addresses {
			ip := strings.TrimSpace(addr.Address)
			if ip == "" {
				continue
			}
			if addr.Type == corev1.NodeInternalIP {
				nd.IPs = appendUniqueStr(nd.IPs, ip)
				if nd.PrimaryIP == "" {
					nd.PrimaryIP = ip
				}
			} else if addr.Type == corev1.NodeExternalIP {
				nd.IPs = appendUniqueStr(nd.IPs, ip)
				if extIP == "" {
					extIP = ip
				}
			}
		}
		if nd.PrimaryIP == "" && extIP != "" {
			nd.PrimaryIP = extIP
		}
		w.Nodes[nd.Name] = nd
		if nd.MachineID != "" {
			machineToNode[nd.MachineID] = nd
		}
		if nd.SystemUUID != "" {
			sysUUIDToNode[strings.ToLower(nd.SystemUUID)] = nd
		}
	}

	if batches != nil {
		for _, s := range batches.nodeInfo {
			mid := strings.TrimSpace(s.Metric["machine_id"])
			suuid := strings.ToLower(strings.TrimSpace(s.Metric["system_uuid"]))
			host := strings.TrimSpace(s.Metric["hostname"])
			var nd *ApmWorldNode
			if mid != "" {
				nd = machineToNode[mid]
			}
			if nd == nil && suuid != "" {
				nd = sysUUIDToNode[suuid]
			}
			if nd == nil && host != "" {
				nd = w.Nodes[host]
			}
			if nd == nil && (host != "" || mid != "") {
				name := host
				if name == "" {
					name = mid
				}
				nd = &ApmWorldNode{Name: name, MachineID: mid, SystemUUID: suuid}
				w.Nodes[name] = nd
			}
			if nd != nil {
				if mid != "" {
					nd.MachineID = mid
					machineToNode[mid] = nd
				}
				if kv := strings.TrimSpace(s.Metric["kernel_version"]); kv != "" {
					nd.KernelVersion = kv
				}
			}
		}
		agentMachines := make(map[string]struct{})
		for _, s := range batches.nodeAgentInfo {
			mid := strings.TrimSpace(s.Metric["machine_id"])
			if mid != "" {
				agentMachines[mid] = struct{}{}
				if nd := machineToNode[mid]; nd != nil {
					nd.AgentReady = true
				}
			}
		}
		w.NodeAgentNodes = len(agentMachines)
		standalonePrimaryScore := make(map[*ApmWorldNode]int)
		for _, s := range batches.nodeNetIP {
			mid := strings.TrimSpace(s.Metric["machine_id"])
			ip := strings.TrimSpace(s.Metric["ip"])
			iface := strings.TrimSpace(s.Metric["interface"])
			if iface == "" {
				iface = strings.TrimSpace(s.Metric["name"])
			}
			if iface == "" {
				iface = strings.TrimSpace(s.Metric["device"])
			}
			if nd := machineToNode[mid]; nd != nil && ip != "" && !isLoopbackIP(ip) {
				nd.IPs = appendUniqueStr(nd.IPs, ip)
				// 仅当 K8s Node 未提供权威 InternalIP/ExternalIP（如独立宿主机）时，从非虚拟物理网卡选举 PrimaryIP
				if standalonePrimaryScore[nd] == 0 && nd.PrimaryIP != "" {
					standalonePrimaryScore[nd] = 100 // 锁定 K8s 权威节点 IP，不被副网卡覆盖
				}
				if standalonePrimaryScore[nd] < 100 && !isVirtualHostInterface(iface) {
					score := 2
					if strings.Contains(iface, ".") || strings.Contains(ip, ":") {
						score = 1 // VLAN 子接口或 IPv6 优先级低于主物理 IPv4 网卡
					}
					if score > standalonePrimaryScore[nd] {
						standalonePrimaryScore[nd] = score
						nd.PrimaryIP = ip
					}
				}
			}
		}
		for _, s := range batches.nodeCPUPct {
			if nd := machineToNode[strings.TrimSpace(s.Metric["machine_id"])]; nd != nil {
				nd.CPUUsagePct = s.Value
			}
		}
		for _, s := range batches.nodeMemTotal {
			if nd := machineToNode[strings.TrimSpace(s.Metric["machine_id"])]; nd != nil {
				nd.MemTotalBytes = s.Value
			}
		}
		for _, s := range batches.nodeMemAvail {
			if nd := machineToNode[strings.TrimSpace(s.Metric["machine_id"])]; nd != nil {
				nd.MemAvailBytes = s.Value
			}
		}
		for _, s := range batches.ipToFQDN {
			ip := strings.TrimSpace(s.Metric["ip"])
			fqdn := strings.TrimSuffix(strings.TrimSpace(s.Metric["fqdn"]), ".")
			if ip != "" && fqdn != "" {
				w.IPToFQDN[ip] = fqdn
			}
		}
	}

	// 2. 构建 K8s Owner 索引与预创建控制面/业务 Workload（即使当前 0 Pod 也能识别 0/N 故障！）
	rsOwner := make(map[string]string) // ns/rsName -> deployName
	for i := range inv.replicaSets {
		rs := &inv.replicaSets[i]
		for _, ow := range rs.OwnerReferences {
			if ow.Kind == "Deployment" && ow.Name != "" {
				rsOwner[rs.Namespace+"/"+rs.Name] = ow.Name
				break
			}
		}
	}
	jobOwner := make(map[string]string) // ns/jobName -> cronJobName
	for i := range inv.jobs {
		jb := &inv.jobs[i]
		for _, ow := range jb.OwnerReferences {
			if ow.Kind == "CronJob" && ow.Name != "" {
				jobOwner[jb.Namespace+"/"+jb.Name] = ow.Name
				break
			}
		}
	}

	getOrCreateApp := func(ns, kind, name string, lbls map[string]string, images []string, external bool) *ApmAppSnapshot {
		id := formatApmAppID(cluster, ns, kind, name)
		if external {
			id = fmt.Sprintf("external:external:ExternalService:%s", name)
		}
		if existing, ok := w.Apps[id]; ok {
			if len(images) > 0 && existing.TechSource != "app_type" && (isGenericApmIcon(existing.Icon) || existing.TechName == "") {
				_, tier, icon, tech := classifyAppCategoryAndTier(ns, kind, name, images, external)
				if !isGenericApmIcon(icon) || tech != "" {
					if existing.Category == "application" && tier != "" && tier != "infra" {
						existing.TierHint = tier
					}
					existing.Icon = icon
					existing.TechName = tech
					existing.TechSource = "image"
				}
			}
			return existing
		}
		cat, tier, icon, tech := classifyAppCategoryAndTier(ns, kind, name, images, external)
		copiedLabels := make(map[string]string, len(lbls))
		for k, v := range lbls {
			copiedLabels[k] = v
		}
		app := &ApmAppSnapshot{
			ID:       id,
			Cluster:  cluster,
			Namespace: func() string {
				if external {
					return "external"
				}
				return ns
			}(),
			Kind:     kind,
			Name:     name,
			Category: cat,
			TierHint: tier,
			Icon:     icon,
			TechName: tech,
			External: external,
			Labels:   copiedLabels,
			KubeaRef: buildKubeaWorkloadRef(kind, ns, name),
		}
		w.Apps[id] = app
		return app
	}

	for i := range inv.deployments {
		d := &inv.deployments[i]
		replicas := 1
		if d.Spec.Replicas != nil {
			replicas = int(*d.Spec.Replicas)
		}
		if replicas == 0 {
			continue // 显式缩容至 0 的 Deployment 不计为活跃故障
		}
		imgs := collectSpecImages(d.Spec.Template.Spec.Containers)
		app := getOrCreateApp(d.Namespace, "Deployment", d.Name, d.Labels, imgs, false)
		app.DesiredReplicas = replicas
	}
	for i := range inv.statefulSets {
		st := &inv.statefulSets[i]
		replicas := 1
		if st.Spec.Replicas != nil {
			replicas = int(*st.Spec.Replicas)
		}
		if replicas == 0 {
			continue
		}
		imgs := collectSpecImages(st.Spec.Template.Spec.Containers)
		app := getOrCreateApp(st.Namespace, "StatefulSet", st.Name, st.Labels, imgs, false)
		app.DesiredReplicas = replicas
	}
	for i := range inv.daemonSets {
		ds := &inv.daemonSets[i]
		desired := int(ds.Status.DesiredNumberScheduled)
		if desired <= 0 {
			continue
		}
		imgs := collectSpecImages(ds.Spec.Template.Spec.Containers)
		app := getOrCreateApp(ds.Namespace, "DaemonSet", ds.Name, ds.Labels, imgs, false)
		app.DesiredReplicas = desired
	}

	// 3. 绑定 Pods 到父级应用与实例列表（兼容 K8s 1.28+ 原生 Sidecar）
	podInstMap := make(map[apmPodKey]*ApmInstanceSnapshot)
	podAppMap := make(map[apmPodKey]*ApmAppSnapshot)

	for i := range inv.pods {
		pod := &inv.pods[i]
		// 已成功结束的一次性 Job Pod 不作为常驻存活实例，但保留最近失败的 Pod 以便巡检发现
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		kind, ownerName := resolvePodWorkloadOwner(pod, rsOwner, jobOwner)
		specs := PodRuntimeContainerSpecs(pod)
		imgs := collectSpecImages(specs)
		app := getOrCreateApp(pod.Namespace, kind, ownerName, pod.Labels, imgs, false)

		readyCnt, totalCnt := PodReadyAndTotalCounts(pod)
		isReady := pod.Status.Phase == corev1.PodRunning && totalCnt > 0 && readyCnt == totalCnt
		if isReady {
			app.ReadyInstances++
		}

		var oomCount int64
		var waitingReason string
		allStatuses := append([]corev1.ContainerStatus{}, pod.Status.ContainerStatuses...)
		allStatuses = append(allStatuses, pod.Status.InitContainerStatuses...)
		for _, cs := range allStatuses {
			if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" && waitingReason == "" {
				waitingReason = cs.State.Waiting.Reason
			}
			if (cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled") ||
				(cs.State.Terminated != nil && cs.State.Terminated.Reason == "OOMKilled") {
				oomCount++
			}
		}

		var cpuLim float64
		containerNames := make([]string, 0, len(specs))
		for _, c := range specs {
			containerNames = append(containerNames, c.Name)
			if lim, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
				cpuLim += float64(lim.MilliValue()) / 1000.0
			}
			for _, cp := range c.Ports {
				if cp.ContainerPort > 0 {
					portStr := strconv.Itoa(int(cp.ContainerPort))
					app.ListenPorts = appendUniqueStr(app.ListenPorts, portStr)
					if pod.Status.PodIP != "" && !pod.Spec.HostNetwork {
						w.ListenToAppID[ApmListenAddr{IP: pod.Status.PodIP, Port: portStr}] = app.ID
					} else if pod.Spec.HostNetwork && pod.Spec.NodeName != "" {
						if nd := w.Nodes[pod.Spec.NodeName]; nd != nil {
							for _, nip := range nd.IPs {
								addr := ApmListenAddr{IP: nip, Port: portStr}
								if _, exists := w.ListenToAppID[addr]; !exists {
									w.ListenToAppID[addr] = app.ID
								}
							}
						}
					}
				}
			}
		}

		var machineID string
		if nd := w.Nodes[pod.Spec.NodeName]; nd != nil {
			machineID = nd.MachineID
		}
		inst := &ApmInstanceSnapshot{
			ID:              pod.Namespace + "/" + pod.Name,
			Name:            pod.Name,
			PodName:         pod.Name,
			Namespace:       pod.Namespace,
			NodeName:        pod.Spec.NodeName,
			MachineID:       machineID,
			PodIP:           strings.TrimSpace(pod.Status.PodIP),
			HostNetwork:     pod.Spec.HostNetwork,
			Phase:           string(pod.Status.Phase),
			Ready:           isReady,
			ReadyContainers: readyCnt,
			TotalContainers: totalCnt,
			Restarts:        int64(PodTotalRestarts(pod)),
			OOMKills:        oomCount,
			WaitingReason:   waitingReason,
			CPULimitCores:   cpuLim,
			Containers:      containerNames,
			KubeaRef:        buildKubeaWorkloadRef("Pod", pod.Namespace, pod.Name),
		}
		inst.setPodMemoryLimits(specs)
		app.Instances = append(app.Instances, inst)
		podInstMap[apmPodKey{ns: pod.Namespace, pod: pod.Name}] = inst
		podAppMap[apmPodKey{ns: pod.Namespace, pod: pod.Name}] = app

		if inst.PodIP != "" && !inst.HostNetwork {
			w.PodIPToAppID[inst.PodIP] = app.ID
			w.PodIPToPodName[inst.PodIP] = pod.Name
			w.PodIPToNS[inst.PodIP] = pod.Namespace
			if app.Category != "application" {
				w.AuxPodIPs = appendUniqueStr(w.AuxPodIPs, inst.PodIP)
			}
		}
		if app.Category != "application" {
			w.AuxServiceNames = appendUniqueStr(w.AuxServiceNames, app.Name)
		}
	}

	for _, app := range w.Apps {
		if app.DesiredReplicas == 0 && len(app.Instances) > 0 {
			app.DesiredReplicas = len(app.Instances)
		}
	}

	now := b.nowFn()
	stalePodIPToAppID := b.syncAndResolveLastSeenPodIPs(cluster, now, w)

	// 4. 构建 K8s Service ClusterIP/Port -> 目标应用映射（含 EndpointSlice / Endpoints + Selector 兜底）
	svcByNSName := make(map[string]*corev1.Service, len(inv.services))
	for i := range inv.services {
		svc := &inv.services[i]
		svcByNSName[svc.Namespace+"/"+svc.Name] = svc
	}
	svcTargetApps := make(map[string][]string) // ns/svcName -> []appID
	for i := range inv.endpointSlices {
		es := &inv.endpointSlices[i]
		svcName := strings.TrimSpace(es.Labels[discoveryv1.LabelServiceName])
		if svcName == "" {
			continue
		}
		key := es.Namespace + "/" + svcName
		for _, ep := range es.Endpoints {
			for _, addr := range ep.Addresses {
				if appID := w.PodIPToAppID[addr]; appID != "" {
					svcTargetApps[key] = appendUniqueStr(svcTargetApps[key], appID)
				}
			}
		}
	}
	for i := range inv.endpoints {
		ep := &inv.endpoints[i]
		key := ep.Namespace + "/" + ep.Name
		for _, sub := range ep.Subsets {
			for _, addr := range sub.Addresses {
				if appID := w.PodIPToAppID[addr.IP]; appID != "" {
					svcTargetApps[key] = appendUniqueStr(svcTargetApps[key], appID)
				}
			}
			for _, addr := range sub.NotReadyAddresses {
				if appID := w.PodIPToAppID[addr.IP]; appID != "" {
					svcTargetApps[key] = appendUniqueStr(svcTargetApps[key], appID)
				}
			}
		}
	}
	for i := range inv.services {
		svc := &inv.services[i]
		key := svc.Namespace + "/" + svc.Name
		targets := svcTargetApps[key]
		// 若 Service 当前 0 Endpoints（如后端 Pod 全部 Crash），按 Selector 匹配应用 Labels 兜底绑定拓扑边！
		if len(targets) == 0 && len(svc.Spec.Selector) > 0 {
			sel := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))
			for _, app := range w.Apps {
				if app.Namespace == svc.Namespace && len(app.Labels) > 0 && sel.Matches(labels.Set(app.Labels)) {
					targets = appendUniqueStr(targets, app.ID)
				}
			}
		}
		if len(targets) == 0 {
			continue
		}
		isHeadless := strings.EqualFold(strings.TrimSpace(svc.Spec.ClusterIP), "None")
		for _, sp := range svc.Spec.Ports {
			portNum := 0
			isNamedTarget := false
			if sp.TargetPort.IntVal > 0 {
				portNum = int(sp.TargetPort.IntVal)
			} else if sp.TargetPort.StrVal != "" {
				if parsed, err := strconv.Atoi(sp.TargetPort.StrVal); err == nil && parsed > 0 {
					portNum = parsed
				} else {
					isNamedTarget = true
					portNum = int(sp.Port)
				}
			} else if sp.Port > 0 {
				portNum = int(sp.Port)
			}
			if portNum <= 0 {
				continue
			}
			portStr := strconv.Itoa(portNum)
			for _, appID := range targets {
				app := w.Apps[appID]
				if app == nil {
					continue
				}
				// 对 Headless Service 或尚未声明容器端口的工作负载补充监听端口（避免命名端口 80->8080 污染已声明端口）
				if !isNamedTarget || isHeadless || len(app.ListenPorts) == 0 {
					app.ListenPorts = appendUniqueStr(app.ListenPorts, portStr)
				}
				if isHeadless {
					for _, inst := range app.Instances {
						if inst.PodIP != "" && !inst.HostNetwork {
							addr := ApmListenAddr{IP: inst.PodIP, Port: portStr}
							if _, exists := w.ListenToAppID[addr]; !exists {
								w.ListenToAppID[addr] = app.ID
							}
						}
					}
				}
			}
		}
		vips := make([]string, 0, 2)
		if cip := strings.TrimSpace(svc.Spec.ClusterIP); cip != "" && cip != "None" {
			vips = appendUniqueStr(vips, cip)
		}
		for _, cip := range svc.Spec.ClusterIPs {
			if cip != "" && cip != "None" {
				vips = appendUniqueStr(vips, cip)
			}
		}
		for _, vip := range vips {
			w.VIPToAppIDs[vip] = appendUniqueSlice(w.VIPToAppIDs[vip], targets)
			for _, sp := range svc.Spec.Ports {
				if sp.Port > 0 {
					portStr := strconv.Itoa(int(sp.Port))
					w.VIPToAppIDs[net.JoinHostPort(vip, portStr)] = appendUniqueSlice(w.VIPToAppIDs[net.JoinHostPort(vip, portStr)], targets)
				}
			}
			for _, appID := range targets {
				if app := w.Apps[appID]; app != nil {
					app.ServiceVIPs = appendUniqueStr(app.ServiceVIPs, vip)
				}
			}
		}
	}

	// 5. 绑定 PromQL 容器指标与非 K8s 宿主机服务（HostService / DockerContainer）
	if batches != nil && batches.ready {
		b.applyPromMetricsToWorld(w, batches, machineToNode, podInstMap, podAppMap, stalePodIPToAppID, getOrCreateApp)
	}

	// 标记无任何上下游连线的批处理 CronJob/Job，默认不在 Service Map 产生孤岛噪音
	connectedApps := make(map[string]bool, len(w.Edges)*2)
	for _, e := range w.Edges {
		connectedApps[e.SourceID] = true
		connectedApps[e.TargetID] = true
	}
	for _, app := range w.Apps {
		if (app.Kind == "CronJob" || app.Kind == "Job") && !connectedApps[app.ID] {
			app.IsBatchIsolated = true
		}
		sort.Slice(app.Instances, func(i, j int) bool {
			return app.Instances[i].Name < app.Instances[j].Name
		})
	}

	return w, nil
}

func resolvePodWorkloadOwner(pod *corev1.Pod, rsOwner, jobOwner map[string]string) (kind, name string) {
	if pod == nil {
		return "Pod", "unknown"
	}
	if _, isMirror := pod.Annotations[corev1.MirrorPodAnnotationKey]; isMirror {
		n := pod.Name
		if pod.Spec.NodeName != "" && strings.HasSuffix(n, "-"+pod.Spec.NodeName) {
			n = strings.TrimSuffix(n, "-"+pod.Spec.NodeName)
		}
		return "StaticPod", n
	}
	for _, ow := range pod.OwnerReferences {
		switch ow.Kind {
		case "ReplicaSet":
			if dep := rsOwner[pod.Namespace+"/"+ow.Name]; dep != "" {
				return "Deployment", dep
			}
			if trimmed := stripReplicaSetHash(ow.Name); trimmed != "" {
				return "Deployment", trimmed
			}
			return "ReplicaSet", ow.Name
		case "StatefulSet", "DaemonSet":
			return ow.Kind, ow.Name
		case "Job":
			if cj := jobOwner[pod.Namespace+"/"+ow.Name]; cj != "" {
				return "CronJob", cj
			}
			return "Job", ow.Name
		case "Node":
			n := pod.Name
			if pod.Spec.NodeName != "" && strings.HasSuffix(n, "-"+pod.Spec.NodeName) {
				n = strings.TrimSuffix(n, "-"+pod.Spec.NodeName)
			}
			return "StaticPod", n
		default:
			if ow.Kind != "" && ow.Name != "" {
				return ow.Kind, ow.Name
			}
		}
	}
	return "Pod", pod.Name
}

func stripReplicaSetHash(rsName string) string {
	idx := strings.LastIndexByte(rsName, '-')
	if idx <= 0 || idx == len(rsName)-1 {
		return ""
	}
	suffix := rsName[idx+1:]
	if len(suffix) < 5 || len(suffix) > 10 {
		return ""
	}
	for _, ch := range suffix {
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
			return ""
		}
	}
	return rsName[:idx]
}

func collectSpecImages(containers []corev1.Container) []string {
	out := make([]string, 0, len(containers))
	for _, c := range containers {
		if c.Image != "" {
			out = append(out, c.Image)
		}
	}
	return out
}

type apmPodKey struct {
	ns  string
	pod string
}

func apmRawAppKindRank(kind string, preferCronJob bool) int {
	if preferCronJob {
		switch kind {
		case "CronJob":
			return 0
		case "Job":
			return 1
		case "Deployment", "StatefulSet", "DaemonSet":
			return 2
		case "ReplicaSet":
			return 3
		case "Pod", "StaticPod":
			return 4
		default:
			return 5
		}
	}
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "CronJob":
		return 0
	case "ReplicaSet", "Job":
		return 1
	case "Pod", "StaticPod":
		return 2
	default:
		return 3
	}
}

func preferApmAppCandidate(cand, best *ApmAppSnapshot, preferCronJob bool) bool {
	if best == nil {
		return true
	}
	rc, rb := apmRawAppKindRank(cand.Kind, preferCronJob), apmRawAppKindRank(best.Kind, preferCronJob)
	if rc != rb {
		return rc < rb
	}
	return cand.ID < best.ID
}

func (b *ApmWorldBuilder) syncAndResolveLastSeenPodIPs(cluster string, now time.Time, w *ApmWorld) map[string]string {
	stale := make(map[string]string)
	if b == nil || w == nil {
		return stale
	}
	prefix := cluster + "|"
	b.lastSeenMu.Lock()
	if b.lastSeenPodIP == nil {
		b.lastSeenPodIP = make(map[string]lastSeenPodIPEntry)
	}
	for k, ent := range b.lastSeenPodIP {
		if now.After(ent.expiresAt) {
			delete(b.lastSeenPodIP, k)
		}
	}
	for ip, appID := range w.PodIPToAppID {
		if ip != "" && appID != "" {
			b.lastSeenPodIP[prefix+ip] = lastSeenPodIPEntry{
				appID:     appID,
				expiresAt: now.Add(apmLastSeenPodIPTTL),
			}
		}
	}
	for k, ent := range b.lastSeenPodIP {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		ip := strings.TrimPrefix(k, prefix)
		if w.PodIPToAppID[ip] == "" && w.Apps[ent.appID] != nil {
			stale[ip] = ent.appID
		}
	}
	b.lastSeenMu.Unlock()
	return stale
}

func (b *ApmWorldBuilder) applyPromMetricsToWorld(
	w *ApmWorld,
	batches *apmRawPromBatches,
	machineToNode map[string]*ApmWorldNode,
	podInstMap map[apmPodKey]*ApmInstanceSnapshot,
	podAppMap map[apmPodKey]*ApmAppSnapshot,
	stalePodIPToAppID map[string]string,
	getOrCreateApp func(ns, kind, name string, lbls map[string]string, images []string, external bool) *ApmAppSnapshot,
) {
	type containerKey struct {
		machineID   string
		containerID string
	}
	instByContainer := make(map[containerKey]*ApmInstanceSnapshot)
	appByContainer := make(map[containerKey]*ApmAppSnapshot)
	appByRawAppID := make(map[string]*ApmAppSnapshot) // "/k8s/<ns>/<name>" -> *ApmAppSnapshot

	for _, app := range w.Apps {
		if app.Namespace == "" || app.Namespace == "_" {
			continue
		}
		k8sKey := "/k8s/" + app.Namespace + "/" + app.Name
		if preferApmAppCandidate(app, appByRawAppID[k8sKey], false) {
			appByRawAppID[k8sKey] = app
		}
		if app.Kind == "CronJob" {
			cjKey := "/k8s-cronjob/" + app.Namespace + "/" + app.Name
			if preferApmAppCandidate(app, appByRawAppID[cjKey], true) {
				appByRawAppID[cjKey] = app
			}
		}
	}

	resolveContainer := func(mid, cid, img string) (*ApmAppSnapshot, *ApmInstanceSnapshot) {
		cid = strings.TrimSpace(cid)
		mid = strings.TrimSpace(mid)
		if cid == "" {
			return nil, nil
		}
		ck := containerKey{machineID: mid, containerID: cid}
		if inst, ok := instByContainer[ck]; ok {
			return appByContainer[ck], inst
		}

		parts := strings.Split(cid, "/")
		// /k8s/<ns>/<pod>/<container> 或 /k8s/<ns>/<pod>/<uid>/<container>
		if len(parts) >= 5 && parts[1] == "k8s" {
			ns, podName := parts[2], parts[3]
			if inst := podInstMap[apmPodKey{ns: ns, pod: podName}]; inst != nil {
				var ownerApp *ApmAppSnapshot
				if inst.PodIP != "" {
					if appID := w.PodIPToAppID[inst.PodIP]; appID != "" {
						ownerApp = w.Apps[appID]
					}
				}
				if ownerApp == nil {
					for _, cand := range w.Apps {
						if cand.Namespace == ns {
							for _, candInst := range cand.Instances {
								if candInst == inst {
									ownerApp = cand
									break
								}
							}
						}
						if ownerApp != nil {
							break
						}
					}
				}
				if ownerApp != nil {
					ownerApp.HasMetrics = true
					instByContainer[ck] = inst
					appByContainer[ck] = ownerApp
					w.ContainerToApp[cid] = ownerApp.ID
					return ownerApp, inst
				}
			}
			return nil, nil
		}

		var nodeName string
		if nd := machineToNode[mid]; nd != nil {
			nodeName = nd.Name
		}
		if nodeName == "" {
			nodeName = mid
		}

		// /k8s-cronjob/<ns>/<job>/<container>
		if len(parts) >= 5 && parts[1] == "k8s-cronjob" {
			ns, jobName := parts[2], parts[3]
			imgs := []string{}
			if img != "" {
				imgs = append(imgs, img)
			}
			app := getOrCreateApp(ns, "CronJob", jobName, nil, imgs, false)
			app.HasMetrics = true
			instID := fmt.Sprintf("%s@%s", jobName, nodeName)
			var inst *ApmInstanceSnapshot
			for _, ex := range app.Instances {
				if ex.ID == instID {
					inst = ex
					break
				}
			}
			if inst == nil {
				inst = &ApmInstanceSnapshot{
					ID:              instID,
					Name:            instID,
					Namespace:       ns,
					NodeName:        nodeName,
					MachineID:       mid,
					Phase:           "Running",
					Ready:           true,
					ReadyContainers: 1,
					TotalContainers: 1,
				}
				app.Instances = append(app.Instances, inst)
				app.DesiredReplicas = len(app.Instances)
				app.ReadyInstances = len(app.Instances)
			}
			instByContainer[ck] = inst
			appByContainer[ck] = app
			w.ContainerToApp[cid] = app.ID
			return app, inst
		}

		// /system.slice/<unit>.service 或 /docker/<id>
		rawLeaf := parts[len(parts)-1]
		isSystemd := strings.Contains(cid, "system.slice") || strings.HasSuffix(rawLeaf, ".service")
		isDocker := strings.Contains(cid, "/docker") || strings.HasPrefix(rawLeaf, "docker-")
		if !isSystemd && !isDocker {
			return nil, nil
		}

		kind := "HostService"
		unitName := strings.TrimSuffix(strings.TrimSuffix(rawLeaf, ".service"), ".scope")
		if isDocker {
			kind = "DockerContainer"
			unitName = strings.TrimPrefix(unitName, "docker-")
			if len(unitName) > 12 {
				unitName = unitName[:12]
			}
		} else if isIgnoredSystemdService(unitName) {
			return nil, nil
		}

		imgs := []string{}
		if img != "" {
			imgs = append(imgs, img)
		}
		app := getOrCreateApp("_", kind, unitName, nil, imgs, false)
		app.HasMetrics = true
		instName := unitName
		if nodeName != "" {
			instName = fmt.Sprintf("%s@%s", unitName, nodeName)
		}
		var inst *ApmInstanceSnapshot
		for _, ex := range app.Instances {
			if ex.ID == instName {
				inst = ex
				break
			}
		}
		if inst == nil {
			inst = &ApmInstanceSnapshot{
				ID:              instName,
				Name:            instName,
				Namespace:       "_",
				NodeName:        nodeName,
				MachineID:       mid,
				HostNetwork:     isSystemd,
				Phase:           "Running",
				Ready:           true,
				ReadyContainers: 1,
				TotalContainers: 1,
				Containers:      []string{unitName},
			}
			app.Instances = append(app.Instances, inst)
			app.DesiredReplicas = len(app.Instances)
			app.ReadyInstances = len(app.Instances)
		}
		instByContainer[ck] = inst
		appByContainer[ck] = app
		w.ContainerToApp[cid] = app.ID
		return app, inst
	}

	resolveCallerApp := func(m map[string]string) (*ApmAppSnapshot, *ApmInstanceSnapshot) {
		app, inst := resolveContainer(m["machine_id"], m["container_id"], "")
		if app != nil {
			return app, inst
		}
		rawAppID := strings.TrimSpace(m["app_id"])
		if rawAppID == "" {
			return nil, nil
		}
		if ex := appByRawAppID[rawAppID]; ex != nil {
			ex.HasMetrics = true
			return ex, nil
		}
		parts := strings.Split(rawAppID, "/")
		if len(parts) != 4 || (parts[1] != "k8s" && parts[1] != "k8s-cronjob") {
			return nil, nil
		}
		ns, name, isCronJob := parts[2], parts[3], parts[1] == "k8s-cronjob"
		if pa := podAppMap[apmPodKey{ns: ns, pod: name}]; pa != nil {
			appByRawAppID[rawAppID] = pa
			pa.HasMetrics = true
			return pa, nil
		}
		if base := stripReplicaSetHash(name); base != "" {
			var rsOwner *ApmAppSnapshot
			if isCronJob {
				rsOwner = appByRawAppID["/k8s-cronjob/"+ns+"/"+base]
			}
			if rsOwner == nil {
				rsOwner = appByRawAppID["/k8s/"+ns+"/"+base]
			}
			if rsOwner != nil {
				appByRawAppID[rawAppID] = rsOwner
				rsOwner.HasMetrics = true
				return rsOwner, nil
			}
		}
		var exactMatch, fwdPrefixMatch, revPrefixMatch *ApmAppSnapshot
		for _, cand := range w.Apps {
			if cand.Namespace != ns {
				continue
			}
			if cand.Name == name {
				if preferApmAppCandidate(cand, exactMatch, isCronJob) {
					exactMatch = cand
				}
				continue
			}
			if strings.HasPrefix(cand.Name, name+"-") {
				if fwdPrefixMatch == nil || cand.Name < fwdPrefixMatch.Name || (cand.Name == fwdPrefixMatch.Name && preferApmAppCandidate(cand, fwdPrefixMatch, isCronJob)) {
					fwdPrefixMatch = cand
				}
				continue
			}
			if strings.HasPrefix(name, cand.Name+"-") {
				if revPrefixMatch == nil || len(cand.Name) > len(revPrefixMatch.Name) || (len(cand.Name) == len(revPrefixMatch.Name) && preferApmAppCandidate(cand, revPrefixMatch, isCronJob)) {
					revPrefixMatch = cand
				}
			}
		}
		for _, chosen := range []*ApmAppSnapshot{exactMatch, fwdPrefixMatch, revPrefixMatch} {
			if chosen != nil {
				appByRawAppID[rawAppID] = chosen
				chosen.HasMetrics = true
				return chosen, nil
			}
		}
		return nil, nil
	}

	// 5.1 先注册 container_info 与 container_application_type
	for _, s := range batches.containerInfo {
		resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], s.Metric["image"])
	}
	for _, s := range batches.containerAppTyp {
		if app, _ := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			if at := strings.TrimSpace(s.Metric["application_type"]); at != "" {
				upgradeAppTechFromAppType(app, at)
			}
		}
	}

	// 5.2 资源指标填充（优先 coroot-node-agent container_resources_*，缺失时回退 cAdvisor）
	hasNodeAgentCPU := len(batches.cpuUsage) > 0
	for _, s := range batches.cpuUsage {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil {
			inst.CPUUsageCores += s.Value
		}
	}
	if !hasNodeAgentCPU {
		for _, s := range batches.cadvisorCPU {
			ns, pod := strings.TrimSpace(s.Metric["namespace"]), strings.TrimSpace(s.Metric["pod"])
			pk := apmPodKey{ns: ns, pod: pod}
			if inst := podInstMap[pk]; inst != nil {
				inst.CPUUsageCores += s.Value
				if app := podAppMap[pk]; app != nil {
					app.HasMetrics = true
				} else if appID := w.PodIPToAppID[inst.PodIP]; appID != "" && w.Apps[appID] != nil {
					w.Apps[appID].HasMetrics = true
				}
			}
		}
	}
	for _, s := range batches.cpuLimit {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && s.Value > 0 && inst.CPULimitCores == 0 {
			inst.CPULimitCores += s.Value
		}
	}
	for _, s := range batches.cpuThrottled {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil {
			inst.CPUThrottledSec += s.Value
		}
	}

	hasNodeAgentMem := len(batches.memRSS) > 0
	for _, s := range batches.memRSS {
		cid := s.Metric["container_id"]
		if _, inst := resolveContainer(s.Metric["machine_id"], cid, ""); inst != nil {
			inst.addMemoryUsage(cid[strings.LastIndexByte(cid, '/')+1:], s.Value)
		}
	}
	if !hasNodeAgentMem {
		for _, s := range batches.cadvisorMem {
			ns, pod := strings.TrimSpace(s.Metric["namespace"]), strings.TrimSpace(s.Metric["pod"])
			pk := apmPodKey{ns: ns, pod: pod}
			if inst := podInstMap[pk]; inst != nil {
				inst.addMemoryUsage(s.Metric["container"], s.Value)
				if app := podAppMap[pk]; app != nil {
					app.HasMetrics = true
				} else if appID := w.PodIPToAppID[inst.PodIP]; appID != "" && w.Apps[appID] != nil {
					w.Apps[appID].HasMetrics = true
				}
			}
		}
	}
	for _, s := range batches.memLimit {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil {
			inst.applyMemoryLimitFallback(s.Value)
		}
	}
	for _, s := range batches.oomKills {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && int64(s.Value) > inst.OOMKills {
			inst.OOMKills = int64(s.Value)
		}
	}
	for _, s := range batches.restarts {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && int64(s.Value) > inst.Restarts {
			inst.Restarts = int64(s.Value)
		}
	}
	for _, s := range batches.diskUsed {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && s.Value > inst.DiskUsedBytes {
			inst.DiskUsedBytes = s.Value
		}
	}
	for _, s := range batches.diskSize {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && s.Value > inst.DiskSizeBytes {
			inst.DiskSizeBytes = s.Value
		}
	}
	for _, s := range batches.ioPressure {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil {
			inst.IOPressureSec += s.Value
		}
	}
	for _, s := range batches.logErrors {
		if app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			cnt := math.Round(s.Value)
			if cnt <= 0 {
				cnt = 1
			}
			app.LogErrorCount += cnt
			if inst != nil {
				inst.LogErrors += cnt
			}
			sample := strings.TrimSpace(s.Metric["sample"])
			if sample != "" && len(app.LogSamples) < 10 {
				app.LogSamples = append(app.LogSamples, CorootLogPattern{
					Severity: strings.ToUpper(strings.TrimSpace(s.Metric["level"])),
					Sample:   sample,
					Messages: int(cnt),
				})
			}
		}
	}

	// 5.3 语言运行时（JVM / Go / .NET）
	for _, s := range batches.jvmInfo {
		if app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			ver := strings.TrimSpace(s.Metric["java_version"])
			upgradeAppTechFromRuntimeMetric(app, "jvm", ver, "java", "JVM")
			if inst != nil {
				inst.JVMVersion = ver
			}
		}
	}
	for _, s := range batches.jvmHeapUsed {
		if app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			upgradeAppTechFromRuntimeMetric(app, "jvm", "", "java", "JVM")
			if inst != nil {
				inst.JVMHeapUsed += s.Value
			}
		}
	}
	for _, s := range batches.jvmHeapMax {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil && s.Value > inst.JVMHeapMax {
			inst.JVMHeapMax = s.Value
		}
	}
	for _, s := range batches.jvmGCTime {
		if _, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); inst != nil {
			inst.JVMGCTimeSec += s.Value
		}
	}
	for _, s := range batches.goAllocBytes {
		if app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			upgradeAppTechFromRuntimeMetric(app, "go", "", "go", "Go")
			if inst != nil {
				inst.GoAllocBytesSec += s.Value
			}
		}
	}
	for _, s := range batches.dotnetInfo {
		if app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], ""); app != nil {
			ver := strings.TrimSpace(s.Metric["runtime_version"])
			upgradeAppTechFromRuntimeMetric(app, "dotnet", ver, "dotnet", ".NET")
			if inst != nil {
				inst.DotNetVersion = ver
			}
		}
	}

	// 5.4 构建实例监听端口字典（支持 0.0.0.0:[port] / [::]:[port] 展开到 PodIP 或 NodeIP）
	for _, s := range batches.tcpListens {
		app, inst := resolveContainer(s.Metric["machine_id"], s.Metric["container_id"], "")
		if app == nil || inst == nil {
			continue
		}
		host, port, err := splitHostPortLoose(s.Metric["listen_addr"])
		if err != nil || port == "" || port == "0" {
			continue
		}
		if host == "127.0.0.1" || host == "::1" || strings.HasPrefix(host, "127.") {
			continue
		}
		app.ListenPorts = appendUniqueStr(app.ListenPorts, port)
		if host == "0.0.0.0" || host == "::" || host == "*" || host == "" {
			if inst.PodIP != "" && !inst.HostNetwork {
				la := ApmListenAddr{IP: inst.PodIP, Port: port}
				inst.Listens = append(inst.Listens, la)
				w.ListenToAppID[la] = app.ID
			} else if nd := machineToNode[inst.MachineID]; nd != nil {
				for _, nip := range nd.IPs {
					la := ApmListenAddr{IP: nip, Port: port}
					inst.Listens = append(inst.Listens, la)
					w.ListenToAppID[la] = app.ID
				}
			}
		} else {
			la := ApmListenAddr{IP: host, Port: port}
			inst.Listens = append(inst.Listens, la)
			w.ListenToAppID[la] = app.ID
		}
	}

	// 5.4b 回填 HostService 与 DockerContainer 实例的 PodIP（保持宿主机网络隔离语义不污染 PodIPToAppID）
	b.backfillNonK8sInstanceIPs(w, batches, machineToNode)

	// 5.5 服务端入向 SLI 与 DNS 指标
	for _, s := range batches.l7InboundReq {
		if app, _ := resolveCallerApp(s.Metric); app != nil {
			app.InboundRPS += s.Value
			if isErrorStatusLabel(s.Metric["status"]) {
				app.InboundErrorRPS += s.Value
			}
		}
	}
	for _, s := range batches.l7InboundP95 {
		if app, _ := resolveCallerApp(s.Metric); app != nil && s.Value*1000.0 > app.InboundP95Ms {
			app.InboundP95Ms = s.Value * 1000.0
		}
	}
	for _, s := range batches.dnsReqs {
		if app, _ := resolveCallerApp(s.Metric); app != nil {
			app.DNSRequestsRPS += s.Value
			st := strings.ToLower(strings.TrimSpace(s.Metric["status"]))
			if st != "" && st != "ok" && st != "noerror" && st != "nxdomain" {
				app.DNSErrorRPS += s.Value
			}
		}
	}
	for _, s := range batches.dnsP95 {
		if app, _ := resolveCallerApp(s.Metric); app != nil && s.Value*1000.0 > app.DNSP95Ms {
			app.DNSP95Ms = s.Value * 1000.0
		}
	}

	// 5.6 合成出向 TCP 与 13 种 L7 协议有向拓扑边（Caller -> Callee）
	resolveKnownTargetIDs := func(caller *ApmAppSnapshot, destRaw, actualRaw string) (targets []string, extIP, extPort string, skip bool) {
		actualIP, actualPort, _ := splitHostPortLoose(actualRaw)
		destIP, destPort, _ := splitHostPortLoose(destRaw)
		if isLoopbackIP(actualIP) || (actualIP == "" && isLoopbackIP(destIP)) {
			return nil, "", "", true
		}
		if isCiliumHealthPort(destPort) || isCiliumHealthPort(actualPort) {
			return nil, "", "", true
		}
		if isMonitoringScraperApp(caller) && (isScraperMetricsPort(destPort) || isScraperMetricsPort(actualPort)) {
			return nil, "", "", true
		}

		// (a) actual_destination 精确命中监听套接字或 PodIP
		if actualIP != "" {
			if actualPort != "" {
				if appID := w.ListenToAppID[ApmListenAddr{IP: actualIP, Port: actualPort}]; appID != "" {
					return []string{appID}, "", "", false
				}
			}
			if appID := w.PodIPToAppID[actualIP]; appID != "" {
				return []string{appID}, "", "", false
			}
		}
		// (b) destination 命中 K8s Service ClusterIP:Port 或 ClusterIP
		if destIP != "" {
			if destPort != "" {
				if t := w.VIPToAppIDs[net.JoinHostPort(destIP, destPort)]; len(t) > 0 {
					return t, "", "", false
				}
			}
			if t := w.VIPToAppIDs[destIP]; len(t) > 0 {
				return t, "", "", false
			}
			// (c) destination 直接命中监听套接字或 PodIP（如直连 StatefulSet / HostService IP:Port）
			if destPort != "" {
				if appID := w.ListenToAppID[ApmListenAddr{IP: destIP, Port: destPort}]; appID != "" {
					return []string{appID}, "", "", false
				}
			}
			if appID := w.PodIPToAppID[destIP]; appID != "" {
				return []string{appID}, "", "", false
			}
		}
		if actualIP != "" && actualPort != "" {
			if t := w.VIPToAppIDs[net.JoinHostPort(actualIP, actualPort)]; len(t) > 0 {
				return t, "", "", false
			}
		}
		// (c2) 命中近期终止/重启的 15m PodIP 记忆缓存，防止短暂 Pod 重建被误判为 ExternalService
		if actualIP != "" {
			if appID := stalePodIPToAppID[actualIP]; appID != "" {
				return []string{appID}, "", "", false
			}
		}
		if destIP != "" {
			if appID := stalePodIPToAppID[destIP]; appID != "" {
				return []string{appID}, "", "", false
			}
		}

		extIP = destIP
		extPort = destPort
		if extIP == "" {
			extIP = actualIP
			extPort = actualPort
		}
		if extIP == "" || isIgnorableEphemeralDest(extIP, extPort) {
			return nil, "", "", true
		}
		for _, nd := range w.Nodes {
			for _, nip := range nd.IPs {
				if nip == extIP && (extPort == "10250" || extPort == "10255" || extPort == "6443") {
					return nil, "", "", true
				}
			}
		}
		return nil, extIP, extPort, false
	}

	resolveTargetIDs := func(caller *ApmAppSnapshot, destRaw, actualRaw string, allowCreateExternal bool) []string {
		targets, extIP, extPort, skip := resolveKnownTargetIDs(caller, destRaw, actualRaw)
		if skip {
			return nil
		}
		if len(targets) > 0 {
			return targets
		}
		if !allowCreateExternal {
			return nil
		}
		extName := w.IPToFQDN[extIP]
		if extName == "" {
			if extPort != "" {
				extName = net.JoinHostPort(extIP, extPort)
			} else {
				extName = extIP
			}
		}
		extApp := getOrCreateApp("external", "ExternalService", extName, nil, nil, true)
		return []string{extApp.ID}
	}

	getOrCreateEdge := func(srcID, dstID string) *ApmEdgeSnapshot {
		if srcID == "" || dstID == "" || srcID == dstID {
			return nil
		}
		edgeID := srcID + "->" + dstID
		if ex, ok := w.Edges[edgeID]; ok {
			return ex
		}
		ed := &ApmEdgeSnapshot{
			ID:        edgeID,
			SourceID:  srcID,
			TargetID:  dstID,
			Protocols: make(map[string]struct{}),
		}
		w.Edges[edgeID] = ed
		return ed
	}

	// 网络 RTT 映射（按 caller + destination_ip）
	rttBySrcIP := make(map[string]float64)
	for _, s := range batches.netLatency {
		app, inst := resolveCallerApp(s.Metric)
		dip := strings.TrimSpace(s.Metric["destination_ip"])
		if app == nil || dip == "" || s.Value <= 0 {
			continue
		}
		if inst != nil && s.Value > inst.NetRTTSeconds {
			inst.NetRTTSeconds = s.Value
		}
		k := app.ID + "|" + dip
		if s.Value > rttBySrcIP[k] {
			rttBySrcIP[k] = s.Value
		}
	}

	attachEdgeRTT := func(ed *ApmEdgeSnapshot, destRaw, actualRaw string) {
		if ed == nil {
			return
		}
		actualIP, _, _ := splitHostPortLoose(actualRaw)
		destIP, _, _ := splitHostPortLoose(destRaw)
		for _, ip := range []string{actualIP, destIP} {
			if ip != "" {
				if rtt := rttBySrcIP[ed.SourceID+"|"+ip]; rtt > ed.NetRTTSeconds {
					ed.NetRTTSeconds = rtt
				}
			}
		}
	}

	// L7 出向协议请求、错误率与延迟聚合（优先构建，使后续微弱 TCP 字节仍可挂载到既有 L7 边）
	for _, s := range batches.l7OutboundReq {
		if s.Value <= 0 {
			continue
		}
		caller, _ := resolveCallerApp(s.Metric)
		if caller == nil {
			continue
		}
		proto := strings.TrimSpace(s.Metric["proto"])
		isErr := isErrorStatusLabel(s.Metric["status"])
		targets := resolveTargetIDs(caller, s.Metric["destination"], s.Metric["actual_destination"], true)
		share := float64(len(targets))
		for _, tid := range targets {
			if ed := getOrCreateEdge(caller.ID, tid); ed != nil {
				ed.TotalRPS += s.Value / share
				ed.LatencyReqRPS += s.Value / share
				if isErr {
					ed.ErrorRPS += s.Value / share
				}
				if proto != "" {
					ed.Protocols[proto] = struct{}{}
				}
				attachEdgeRTT(ed, s.Metric["destination"], s.Metric["actual_destination"])
			}
		}
	}
	for _, s := range batches.l7OutboundSum {
		if s.Value <= 0 {
			continue
		}
		caller, _ := resolveCallerApp(s.Metric)
		if caller == nil {
			continue
		}
		targets := resolveTargetIDs(caller, s.Metric["destination"], s.Metric["actual_destination"], true)
		share := float64(len(targets))
		for _, tid := range targets {
			if ed := getOrCreateEdge(caller.ID, tid); ed != nil {
				ed.LatencySumSec += s.Value / share
			}
		}
	}
	for _, s := range batches.l7OutboundP95 {
		if s.Value <= 0 {
			continue
		}
		caller, _ := resolveCallerApp(s.Metric)
		if caller == nil {
			continue
		}
		targets := resolveTargetIDs(caller, s.Metric["destination"], s.Metric["actual_destination"], true)
		for _, tid := range targets {
			if ed := getOrCreateEdge(caller.ID, tid); ed != nil && s.Value*1000.0 > ed.P95LatencyMs {
				ed.P95LatencyMs = s.Value * 1000.0
			}
		}
	}

	// 聚合出向 TCP 连接与吞吐：要求非噪音最小流量/连接阈值后才新建纯 TCP 边（防止偶发保活包制造外部节点噪音）
	type tcpEdgeKey struct {
		callerID string
		dest     string
		actual   string
	}
	type tcpEdgeAcc struct {
		caller     *ApmAppSnapshot
		dest       string
		actual     string
		connectRPS float64
		failedRPS  float64
		activeConn float64
		txBytes    float64
		rxBytes    float64
		retransRPS float64
	}
	tcpAccum := make(map[tcpEdgeKey]*tcpEdgeAcc)
	getTCPAcc := func(m map[string]string) *tcpEdgeAcc {
		caller, _ := resolveCallerApp(m)
		if caller == nil {
			return nil
		}
		k := tcpEdgeKey{callerID: caller.ID, dest: m["destination"], actual: m["actual_destination"]}
		if ex, ok := tcpAccum[k]; ok {
			return ex
		}
		acc := &tcpEdgeAcc{caller: caller, dest: k.dest, actual: k.actual}
		tcpAccum[k] = acc
		return acc
	}
	for _, s := range batches.tcpSuccess {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.connectRPS += s.Value
			}
		}
	}
	for _, s := range batches.tcpFailed {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.failedRPS += s.Value
			}
		}
	}
	for _, s := range batches.tcpActive {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.activeConn += s.Value
			}
		}
	}
	for _, s := range batches.tcpTxBytes {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.txBytes += s.Value
			}
		}
	}
	for _, s := range batches.tcpRxBytes {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.rxBytes += s.Value
			}
		}
	}
	for _, s := range batches.tcpRetrans {
		if s.Value > 0 {
			if acc := getTCPAcc(s.Metric); acc != nil {
				acc.retransRPS += s.Value
			}
		}
	}

	for _, acc := range tcpAccum {
		hasTCPSignal := acc.connectRPS >= 0.005 || acc.failedRPS >= 0.001 || acc.activeConn >= 0.5 ||
			(acc.txBytes+acc.rxBytes) >= 128 || acc.retransRPS >= 0.01
		targets := resolveTargetIDs(acc.caller, acc.dest, acc.actual, hasTCPSignal)
		if len(targets) == 0 {
			continue
		}
		share := float64(len(targets))
		for _, tid := range targets {
			if tid == "" || tid == acc.caller.ID {
				continue
			}
			edgeID := acc.caller.ID + "->" + tid
			if !hasTCPSignal && w.Edges[edgeID] == nil {
				continue
			}
			ed := getOrCreateEdge(acc.caller.ID, tid)
			if ed == nil {
				continue
			}
			if acc.connectRPS > 0 || acc.failedRPS > 0 || acc.activeConn > 0 {
				ed.Protocols["tcp"] = struct{}{}
				attachEdgeRTT(ed, acc.dest, acc.actual)
			}
			ed.TCPConnectRPS += acc.connectRPS / share
			ed.TCPFailedRPS += acc.failedRPS / share
			ed.TCPActiveConn += acc.activeConn / share
			ed.TxBytesPerSec += acc.txBytes / share
			ed.RxBytesPerSec += acc.rxBytes / share
			ed.TCPRetransRPS += acc.retransRPS / share
		}
	}

	for _, ed := range w.Edges {
		if isInfraNoiseEdge(w.Apps[ed.SourceID], w.Apps[ed.TargetID], ed) {
			ed.IsInfraNoise = true
		}
	}

	// 若被调应用本身没有 container_http_inbound_* 指标（例如外部 DB 或仅采集了客户端侧出向 L7），用入边聚合为其兜底填充 Inbound SLI！
	inboundFallbackRPS := make(map[string]float64)
	inboundFallbackErr := make(map[string]float64)
	inboundFallbackP95 := make(map[string]float64)
	for _, ed := range w.Edges {
		inboundFallbackRPS[ed.TargetID] += ed.TotalRPS
		inboundFallbackErr[ed.TargetID] += ed.ErrorRPS
		if ed.P95LatencyMs > inboundFallbackP95[ed.TargetID] {
			inboundFallbackP95[ed.TargetID] = ed.P95LatencyMs
		} else if ed.LatencyReqRPS > 0 && (ed.LatencySumSec/ed.LatencyReqRPS)*1000.0 > inboundFallbackP95[ed.TargetID] {
			inboundFallbackP95[ed.TargetID] = (ed.LatencySumSec / ed.LatencyReqRPS) * 1000.0
		}
	}
	for id, app := range w.Apps {
		if app.InboundRPS == 0 && inboundFallbackRPS[id] > 0 {
			app.InboundRPS = inboundFallbackRPS[id]
			app.InboundErrorRPS = inboundFallbackErr[id]
			if app.InboundP95Ms == 0 {
				app.InboundP95Ms = inboundFallbackP95[id]
			}
		}
	}
}
