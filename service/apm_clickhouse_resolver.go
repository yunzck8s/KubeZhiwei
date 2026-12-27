package service

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/wonderivan/logger"
	"golang.org/x/sync/singleflight"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	defaultApmClickHouseCacheTTL    = 10 * time.Minute
	defaultApmClickHouseNegCacheTTL = 60 * time.Second
	apmK8sProbeTimeout              = 5 * time.Second
)

type apmNegCacheEntry struct {
	err       error
	expiresAt time.Time
}

var validSQLIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func quoteCHIdent(ident string) (string, error) {
	s := strings.TrimSpace(ident)
	if !validSQLIdentRe.MatchString(s) {
		return "", fmt.Errorf("非法的 ClickHouse 标识符: %q", ident)
	}
	return "`" + s + "`", nil
}

// ApmClickHouseConn 抽象 ClickHouse 驱动连接（生产环境为 clickhouse.Conn，单测可无端口注入桩）
type ApmClickHouseConn interface {
	Query(ctx context.Context, query string, args ...any) (driver.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) driver.Row
	Exec(ctx context.Context, query string, args ...any) error
	PrepareBatch(ctx context.Context, query string, opts ...driver.PrepareBatchOption) (driver.Batch, error)
	Ping(ctx context.Context) error
	Close() error
}

type clickHouseServiceCandidate struct {
	Namespace string
	Name      string
}

var apmClickHouseCandidates = []clickHouseServiceCandidate{
	{Namespace: "coroot", Name: "coroot-clickhouse"},
	{Namespace: "vmks", Name: "clickhouse"},
	{Namespace: "otel", Name: "clickhouse"},
	{Namespace: "clickhouse", Name: "clickhouse"},
	{Namespace: "monitoring", Name: "clickhouse"},
}

// ResolvedApmClickHouse 已连通并完成库表识别的集群 APM ClickHouse 实例
type ResolvedApmClickHouse struct {
	Cluster            string
	Conn               ApmClickHouseConn
	Database           string
	Service            string // 如 "coroot/coroot-clickhouse" 或显式地址
	TransportTier      string // "explicit_tcp" | "explicit_http" | "in_cluster_native" | "nodeport" | "k8s_service_proxy"
	HasOtelTraces      bool
	HasHistogramMV     bool
	HasTraceIdTs       bool
	HasNetSockPeerAddr bool
	TracesDurationInt64 bool
	HasProfiling       bool

	existingTables map[string]bool
	resolvedAt     time.Time
}

// Table 返回考虑 *_distributed 分布式表优先级的完整表标识符（如 `coroot_8e40m1yv`.`otel_traces_distributed`）
func (r *ResolvedApmClickHouse) Table(baseName string) string {
	if r == nil {
		return baseName
	}
	dbIdent, err := quoteCHIdent(r.Database)
	if err != nil {
		dbIdent = "`" + config.DefaultApmDatabase + "`"
	}
	actual := baseName
	if r.existingTables != nil && r.existingTables[baseName+"_distributed"] {
		actual = baseName + "_distributed"
	}
	tblIdent, err := quoteCHIdent(actual)
	if err != nil {
		tblIdent = "`" + baseName + "`"
	}
	return dbIdent + "." + tblIdent
}

// WriteTable 返回适合写入的表名（若存在分布式表则写入分布式表，否则写本地表）
func (r *ResolvedApmClickHouse) WriteTable(baseName string) string {
	return r.Table(baseName)
}

// ApmClickHouseResolver 按集群隔离管理 APM ClickHouse 连接池与三级传输探测
type ApmClickHouseResolver struct {
	baseCfg      *config.ApmConfig
	store        *ApmDatasourceStore
	getK8sClient func(cluster string) (kubernetes.Interface, error)
	getRestCfg   func(cluster string) (*rest.Config, error)
	openConnFn   func(opt *clickhouse.Options) (ApmClickHouseConn, error)
	cacheTTL     time.Duration

	mu       sync.RWMutex
	cache    map[string]*ResolvedApmClickHouse
	negCache map[string]apmNegCacheEntry
	nowFn    func() time.Time
	sf       singleflight.Group
}

// NewApmClickHouseResolver 创建原生 APM ClickHouse 解析器
func NewApmClickHouseResolver(
	baseCfg *config.ApmConfig,
	store *ApmDatasourceStore,
	getK8sClient func(cluster string) (kubernetes.Interface, error),
	getRestCfg func(cluster string) (*rest.Config, error),
) *ApmClickHouseResolver {
	var cfgCopy config.ApmConfig
	if baseCfg != nil {
		cfgCopy = *baseCfg
	}
	cfgCopy.ApplyApmDefaults()

	if getK8sClient == nil {
		getK8sClient = func(cluster string) (kubernetes.Interface, error) {
			cs, err := K8s.GetClient(cluster)
			if err != nil || cs == nil {
				return nil, err
			}
			return cs, nil
		}
	}
	if getRestCfg == nil {
		getRestCfg = func(cluster string) (*rest.Config, error) {
			return K8s.GetRestConfig(cluster)
		}
	}

	r := &ApmClickHouseResolver{
		baseCfg:      &cfgCopy,
		store:        store,
		getK8sClient: getK8sClient,
		getRestCfg:   getRestCfg,
		openConnFn: func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
			return clickhouse.Open(opt)
		},
		cacheTTL: defaultApmClickHouseCacheTTL,
		cache:    make(map[string]*ResolvedApmClickHouse),
		negCache: make(map[string]apmNegCacheEntry),
		nowFn:    time.Now,
	}
	if store != nil {
		store.OnChange(r.InvalidateAll)
	}
	return r
}

// SetOpenConnForTest 仅供单测注入无网络连接的 ClickHouse 驱动桩
func (r *ApmClickHouseResolver) SetOpenConnForTest(fn func(opt *clickhouse.Options) (ApmClickHouseConn, error)) {
	if r == nil || fn == nil {
		return
	}
	r.mu.Lock()
	r.openConnFn = fn
	r.mu.Unlock()
	r.InvalidateAll()
}

// InvalidateAll 清空所有缓存连接与负向探测缓存（热重载数据源覆盖时调用）
func (r *ApmClickHouseResolver) InvalidateAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	old := r.cache
	r.cache = make(map[string]*ResolvedApmClickHouse)
	r.negCache = make(map[string]apmNegCacheEntry)
	r.mu.Unlock()

	for _, item := range old {
		if item != nil && item.Conn != nil {
			_ = item.Conn.Close()
		}
	}
}

func normalizeClusterKey(cluster string) string {
	norm := K8s.Normalize(strings.TrimSpace(cluster))
	if norm == "" {
		return config.DefaultAutoTriggerCluster
	}
	return norm
}

func (r *ApmClickHouseResolver) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

// Resolve 获取指定集群的可用 APM ClickHouse 连接（成功缓存 10m；供写入链路瞬断重试使用）
func (r *ApmClickHouseResolver) Resolve(ctx context.Context, cluster string) (*ResolvedApmClickHouse, error) {
	return r.resolve(ctx, cluster, false)
}

// ResolveReadOnly 获取指定集群的 APM ClickHouse 连接（启用 60s 负向缓存，避免无 ClickHouse 集群每次请求阻塞 3s）
func (r *ApmClickHouseResolver) ResolveReadOnly(ctx context.Context, cluster string) (*ResolvedApmClickHouse, error) {
	return r.resolve(ctx, cluster, true)
}

func (r *ApmClickHouseResolver) resolve(ctx context.Context, cluster string, useNegCache bool) (*ResolvedApmClickHouse, error) {
	if r == nil {
		return nil, errors.New("APM ClickHouse 解析器未初始化")
	}
	key := normalizeClusterKey(cluster)

	r.mu.RLock()
	cached, neg, hasNeg := r.cache[key], apmNegCacheEntry{}, false
	if useNegCache && r.negCache != nil {
		neg, hasNeg = r.negCache[key]
	}
	r.mu.RUnlock()
	if cached != nil && time.Since(cached.resolvedAt) < r.cacheTTL {
		return cached, nil
	}
	if hasNeg && r.now().Before(neg.expiresAt) && neg.err != nil {
		return nil, neg.err
	}

	v, err, _ := r.sf.Do(key, func() (any, error) {
		r.mu.RLock()
		again := r.cache[key]
		neg2, hasNeg2 := apmNegCacheEntry{}, false
		if useNegCache && r.negCache != nil {
			neg2, hasNeg2 = r.negCache[key]
		}
		r.mu.RUnlock()
		if again != nil && time.Since(again.resolvedAt) < r.cacheTTL {
			return again, nil
		}
		if hasNeg2 && r.now().Before(neg2.expiresAt) && neg2.err != nil {
			return nil, neg2.err
		}

		var dsEntry ApmDatasourceEntry
		if r.store != nil {
			dsEntry = r.store.Resolve(key, r.baseCfg).Entry
		} else {
			dsEntry = envDatasourceFallback(r.baseCfg)
		}

		probeCtx, cancel := context.WithTimeout(ctx, r.timeoutDuration())
		defer cancel()

		resolved, err := r.dialAndInspect(probeCtx, key, dsEntry, true)
		if err != nil {
			if useNegCache && (ctx == nil || ctx.Err() == nil) {
				r.mu.Lock()
				if r.negCache == nil {
					r.negCache = make(map[string]apmNegCacheEntry)
				}
				r.negCache[key] = apmNegCacheEntry{err: err, expiresAt: r.now().Add(defaultApmClickHouseNegCacheTTL)}
				r.mu.Unlock()
			}
			return nil, err
		}

		r.mu.Lock()
		delete(r.negCache, key)
		prev := r.cache[key]
		r.cache[key] = resolved
		r.mu.Unlock()
		if prev != nil && prev != resolved && prev.Conn != nil {
			_ = prev.Conn.Close()
		}
		return resolved, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*ResolvedApmClickHouse), nil
}

// ProbeWithOverride 在线测试候选数据源连通性（不写入缓存，测试完自动关闭临时连接）
func (r *ApmClickHouseResolver) ProbeWithOverride(ctx context.Context, cluster string, entry ApmDatasourceEntry) (*ResolvedApmClickHouse, error) {
	if r == nil {
		return nil, errors.New("APM ClickHouse 解析器未初始化")
	}
	key := normalizeClusterKey(cluster)
	probeCtx, cancel := context.WithTimeout(ctx, r.timeoutDuration())
	defer cancel()

	res, err := r.dialAndInspect(probeCtx, key, entry, false)
	if err != nil {
		return nil, err
	}
	if res.Conn != nil {
		_ = res.Conn.Close()
		res.Conn = nil
	}
	return res, nil
}

func (r *ApmClickHouseResolver) timeoutDuration() time.Duration {
	if r != nil && r.baseCfg != nil && r.baseCfg.TimeoutSeconds > 0 {
		return time.Duration(r.baseCfg.TimeoutSeconds) * time.Second
	}
	return time.Duration(config.DefaultApmTimeout) * time.Second
}

func (r *ApmClickHouseResolver) ttlSeconds() int {
	if r != nil && r.baseCfg != nil && r.baseCfg.ProfileTTLSeconds > 0 {
		return r.baseCfg.ProfileTTLSeconds
	}
	return config.DefaultApmProfileTTLSeconds
}

type discoveredCHService struct {
	Namespace      string
	Name           string
	NativePort     int32
	NativeNodePort int32
	HTTPPort       int32
	HTTPNodePort   int32
	Selector       map[string]string
}

func inspectCHServicePorts(svc *corev1.Service) *discoveredCHService {
	if svc == nil {
		return nil
	}
	d := &discoveredCHService{
		Namespace: svc.Namespace,
		Name:      svc.Name,
		Selector:  svc.Spec.Selector,
	}
	for _, p := range svc.Spec.Ports {
		if p.Protocol != "" && p.Protocol != corev1.ProtocolTCP {
			continue
		}
		pname := strings.ToLower(p.Name)
		switch {
		case p.Port == 9000 || strings.Contains(pname, "native") || strings.Contains(pname, "tcp"):
			if d.NativePort == 0 {
				d.NativePort = p.Port
				d.NativeNodePort = p.NodePort
			}
		case p.Port == 8123 || strings.Contains(pname, "http"):
			if d.HTTPPort == 0 {
				d.HTTPPort = p.Port
				d.HTTPNodePort = p.NodePort
			}
		}
	}
	if d.NativePort == 0 && d.HTTPPort == 0 {
		return nil
	}
	return d
}

func discoverClickHouseService(ctx context.Context, cs kubernetes.Interface) (*discoveredCHService, error) {
	if cs == nil {
		return nil, errors.New("Kubernetes client 未就绪")
	}
	for _, cand := range apmClickHouseCandidates {
		cCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
		svc, err := cs.CoreV1().Services(cand.Namespace).Get(cCtx, cand.Name, metav1.GetOptions{})
		cancel()
		if err == nil && svc != nil {
			if info := inspectCHServicePorts(svc); info != nil {
				return info, nil
			}
		}
	}

	// 兜底：在常见可观测性命名空间按名字包含 clickhouse 检索（排除 keeper / headless 无业务端口服务）
	for _, ns := range []string{"coroot", "vmks", "otel", "clickhouse", "monitoring"} {
		cCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
		list, err := cs.CoreV1().Services(ns).List(cCtx, metav1.ListOptions{})
		cancel()
		if err != nil || list == nil {
			continue
		}
		for i := range list.Items {
			svc := &list.Items[i]
			lname := strings.ToLower(svc.Name)
			if !strings.Contains(lname, "clickhouse") || strings.Contains(lname, "keeper") {
				continue
			}
			if info := inspectCHServicePorts(svc); info != nil {
				return info, nil
			}
		}
	}
	return nil, errors.New("未在目标集群发现可用 ClickHouse Service（coroot-clickhouse / clickhouse）")
}

func extractClickHouseCredsFromCluster(ctx context.Context, cs kubernetes.Interface, svc *discoveredCHService) (user, password string) {
	if cs == nil || svc == nil {
		return "default", ""
	}
	ns := svc.Namespace

	readSecretKey := func(secName, key string) string {
		if secName == "" || key == "" {
			return ""
		}
		sCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
		defer cancel()
		sec, err := cs.CoreV1().Secrets(ns).Get(sCtx, secName, metav1.GetOptions{})
		if err != nil || sec == nil {
			return ""
		}
		if raw, ok := sec.Data[key]; ok {
			return string(raw)
		}
		return ""
	}

	// 1. 从关联 StatefulSet 容器环境变量（含 secretKeyRef）提取凭据
	lCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
	stsList, err := cs.AppsV1().StatefulSets(ns).List(lCtx, metav1.ListOptions{})
	cancel()
	if err == nil && stsList != nil {
		var matched []appsv1.StatefulSet
		sel := labels.SelectorFromSet(svc.Selector)
		for _, sts := range stsList.Items {
			lname := strings.ToLower(sts.Name)
			if strings.Contains(lname, "keeper") {
				continue
			}
			if (len(svc.Selector) > 0 && sel.Matches(labels.Set(sts.Spec.Template.Labels))) ||
				strings.HasPrefix(sts.Name, svc.Name) ||
				strings.Contains(lname, "clickhouse") {
				matched = append(matched, sts)
			}
		}
		for _, sts := range matched {
			for _, c := range sts.Spec.Template.Spec.Containers {
				for _, env := range c.Env {
					ename := strings.ToUpper(strings.TrimSpace(env.Name))
					val := env.Value
					if val == "" && env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil {
						val = readSecretKey(env.ValueFrom.SecretKeyRef.Name, env.ValueFrom.SecretKeyRef.Key)
					}
					switch {
					case user == "" && (ename == "CLICKHOUSE_USER" || ename == "CH_USER"):
						user = strings.TrimSpace(val)
					case password == "" && (ename == "CLICKHOUSE_PASSWORD" || ename == "CH_PASSWORD" || ename == "CLICKHOUSE_ADMIN_PASSWORD"):
						password = val
					}
				}
			}
		}
	}

	// 2. 同名 Secret 兜底（如 coroot-clickhouse Secret）
	if password == "" {
		for _, secName := range []string{svc.Name, "coroot-clickhouse", "clickhouse"} {
			sCtx, scancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
			sec, serr := cs.CoreV1().Secrets(ns).Get(sCtx, secName, metav1.GetOptions{})
			scancel()
			if serr != nil || sec == nil {
				continue
			}
			if user == "" {
				for _, uk := range []string{"username", "user", "CLICKHOUSE_USER"} {
					if raw, ok := sec.Data[uk]; ok && len(strings.TrimSpace(string(raw))) > 0 {
						user = strings.TrimSpace(string(raw))
						break
					}
				}
			}
			for _, pk := range []string{"password", "admin-password", "CLICKHOUSE_PASSWORD", "default-password"} {
				if raw, ok := sec.Data[pk]; ok && len(raw) > 0 {
					password = string(raw)
					break
				}
			}
			if password != "" {
				break
			}
		}
	}

	if user == "" {
		user = "default"
	}
	return user, password
}

func firstReadyNodeInternalIP(ctx context.Context, cs kubernetes.Interface) string {
	if cs == nil {
		return ""
	}
	nCtx, cancel := context.WithTimeout(ctx, apmK8sProbeTimeout)
	defer cancel()
	nodes, err := cs.CoreV1().Nodes().List(nCtx, metav1.ListOptions{})
	if err != nil || nodes == nil {
		return ""
	}
	for _, n := range nodes.Items {
		ready := false
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				ready = true
				break
			}
		}
		if !ready {
			continue
		}
		for _, addr := range n.Status.Addresses {
			if addr.Type == corev1.NodeInternalIP && strings.TrimSpace(addr.Address) != "" {
				return strings.TrimSpace(addr.Address)
			}
		}
	}
	return ""
}

// BuildTier3ServiceProxyOptions 构造通过 K8s Apiserver Service Proxy 连接 ClickHouse `:8123` 的 Options。
// 关键防冲突设计：置空 opt.Auth.Username / Password（防止 clickhouse-go/v2 注入 Basic Auth 或 URL userinfo 干扰 apiserver 认证），
// 改由 X-ClickHouse-User / X-ClickHouse-Key 传递 ClickHouse 凭据，并保留 K8s TLS 客户端证书或 BearerToken。
func BuildTier3ServiceProxyOptions(
	restCfg *rest.Config,
	namespace, serviceName string,
	httpPort int32,
	database, chUser, chPassword string,
	dialTimeout time.Duration,
) (*clickhouse.Options, error) {
	if restCfg == nil || strings.TrimSpace(restCfg.Host) == "" {
		return nil, errors.New("缺少集群 RestConfig.Host，无法构建 K8s Service Proxy 传输")
	}
	rawHost := strings.TrimSpace(restCfg.Host)
	if !strings.Contains(rawHost, "://") {
		rawHost = "https://" + rawHost
	}
	u, err := url.Parse(rawHost)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("解析 K8s Apiserver 地址失败: %w", err)
	}

	var tlsCfg *tls.Config
	if strings.EqualFold(u.Scheme, "https") {
		tlsCfg, err = rest.TLSConfigFor(restCfg)
		if err != nil {
			return nil, fmt.Errorf("构建 K8s TLSClientConfig 失败: %w", err)
		}
		if tlsCfg == nil {
			tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
	}

	bearer := strings.TrimSpace(restCfg.BearerToken)
	if bearer == "" && strings.TrimSpace(restCfg.BearerTokenFile) != "" {
		if b, rErr := os.ReadFile(restCfg.BearerTokenFile); rErr == nil {
			bearer = strings.TrimSpace(string(b))
		}
	}

	if httpPort <= 0 {
		httpPort = 8123
	}
	user := strings.TrimSpace(chUser)
	if user == "" {
		user = "default"
	}

	headers := map[string]string{
		"X-ClickHouse-User":                 user,
		"X-ClickHouse-SSL-Certificate-Auth": "off",
	}
	if chPassword != "" {
		headers["X-ClickHouse-Key"] = chPassword
	}
	switch {
	case bearer != "":
		headers["Authorization"] = "Bearer " + bearer
	case strings.TrimSpace(restCfg.Username) != "":
		rawBasic := restCfg.Username + ":" + restCfg.Password
		headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(rawBasic))
	default:
		// 显式写入空 Authorization 键：防止 clickhouse.Open 将空 Auth.Username 默认回填为 "default" 后，
		// 在纯 HTTP 代理下被 conn_http.go + net/http 自动注入 Authorization: Basic ZGVmYXVsdDo= 干扰 K8s 代理认证。
		headers["Authorization"] = ""
	}

	basePath := strings.TrimRight(u.Path, "/")
	proxyPath := fmt.Sprintf("%s/api/v1/namespaces/%s/services/http:%s:%d/proxy/", basePath, namespace, serviceName, httpPort)

	if dialTimeout <= 0 {
		dialTimeout = 10 * time.Second
	}

	return &clickhouse.Options{
		Protocol:    clickhouse.HTTP,
		TLS:         tlsCfg,
		Addr:        []string{u.Host},
		HttpUrlPath: proxyPath,
		Auth: clickhouse.Auth{
			Database: strings.TrimSpace(database),
			// Username 与 Password 必须留空，严禁覆盖 K8s Bearer/ClientCert 鉴权
		},
		// clickhouse.Open 内部 setDefaults() 会强制把空 Auth.Username 填充为 "default"，
		// 在纯 HTTP 模式下触发 conn_http.go 写入 req.URL.User = url.User("default")，
		// 进而导致 Go net/http Transport（判定 req.Header.Get("Authorization") == ""）覆盖注入 Basic ZGVmYXVsdDo=。
		// 通过 DialStrategy 在拨号前清空副本上的默认 Username/Password，彻底阻断 URL User 泄漏。
		DialStrategy:    stripDefaultHTTPAuthDialStrategy,
		HttpHeaders:     headers,
		DialTimeout:     dialTimeout,
		ReadTimeout:     dialTimeout * 2,
		MaxOpenConns:    10,
		MaxIdleConns:    4,
		ConnMaxLifetime: 15 * time.Minute,
	}, nil
}

func stripDefaultHTTPAuthDialStrategy(ctx context.Context, connID int, options *clickhouse.Options, dial clickhouse.Dial) (clickhouse.DialResult, error) {
	cleanOpt := *options
	cleanOpt.Auth.Username = ""
	cleanOpt.Auth.Password = ""
	return clickhouse.DefaultDialStrategy(ctx, connID, &cleanOpt, dial)
}

func buildExplicitClickHouseOptions(addr, database, user, password string, timeout time.Duration) (*clickhouse.Options, string, error) {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return nil, "", errors.New("空的 ClickHouse 地址")
	}
	if user == "" {
		user = "default"
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return nil, "", fmt.Errorf("无效的 ClickHouse HTTP 地址 %q: %w", raw, err)
		}
		var tlsCfg *tls.Config
		if strings.EqualFold(u.Scheme, "https") {
			tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		headers := map[string]string{
			"X-ClickHouse-User":                 user,
			"X-ClickHouse-SSL-Certificate-Auth": "off",
		}
		if password != "" {
			headers["X-ClickHouse-Key"] = password
		}
		return &clickhouse.Options{
			Protocol:        clickhouse.HTTP,
			TLS:             tlsCfg,
			Addr:            []string{u.Host},
			HttpUrlPath:     u.Path,
			Auth:            clickhouse.Auth{Database: strings.TrimSpace(database)},
			DialStrategy:    stripDefaultHTTPAuthDialStrategy,
			HttpHeaders:     headers,
			DialTimeout:     timeout,
			ReadTimeout:     timeout * 2,
			MaxOpenConns:    10,
			MaxIdleConns:    4,
			ConnMaxLifetime: 15 * time.Minute,
		}, "explicit_http", nil
	}

	hostPort := raw
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		hostPort = net.JoinHostPort(hostPort, "9000")
	}
	return &clickhouse.Options{
		Protocol: clickhouse.Native,
		Addr:     []string{hostPort},
		Auth: clickhouse.Auth{
			Database: strings.TrimSpace(database),
			Username: user,
			Password: password,
		},
		Compression:     &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
		DialTimeout:     timeout,
		ReadTimeout:     timeout * 2,
		MaxOpenConns:    12,
		MaxIdleConns:    5,
		ConnMaxLifetime: 30 * time.Minute,
	}, "explicit_tcp", nil
}

type chDialCandidate struct {
	tier    string
	service string
	build   func(database string) (*clickhouse.Options, error)
}

func (r *ApmClickHouseResolver) dialAndInspect(ctx context.Context, cluster string, entry ApmDatasourceEntry, runMigrations bool) (*ResolvedApmClickHouse, error) {
	timeout := r.timeoutDuration()
	r.mu.RLock()
	openFn := r.openConnFn
	r.mu.RUnlock()

	var cs kubernetes.Interface
	if r.getK8sClient != nil {
		cs, _ = r.getK8sClient(cluster)
	}

	var candidates []chDialCandidate
	explicitAddr := strings.TrimSpace(entry.ClickHouseAddr)
	user := strings.TrimSpace(entry.ClickHouseUser)
	pass := entry.ClickHousePassword

	if explicitAddr != "" && !strings.EqualFold(explicitAddr, config.DefaultAlertmanagerAuto) {
		candidates = append(candidates, chDialCandidate{
			tier:    "explicit",
			service: explicitAddr,
			build: func(db string) (*clickhouse.Options, error) {
				opt, _, err := buildExplicitClickHouseOptions(explicitAddr, db, user, pass, timeout)
				return opt, err
			},
		})
	} else {
		svc, err := discoverClickHouseService(ctx, cs)
		if err != nil {
			return nil, err
		}
		autoUser, autoPass := extractClickHouseCredsFromCluster(ctx, cs, svc)
		if user == "" {
			user = autoUser
		}
		if pass == "" {
			pass = autoPass
		}
		svcLabel := svc.Namespace + "/" + svc.Name

		// Tier 1: In-Cluster Native TCP (:9000 + LZ4)
		if config.InClusterMode && svc.NativePort > 0 {
			dnsAddr := fmt.Sprintf("%s.%s.svc:%d", svc.Name, svc.Namespace, svc.NativePort)
			candidates = append(candidates, chDialCandidate{
				tier:    "in_cluster_native",
				service: svcLabel,
				build: func(db string) (*clickhouse.Options, error) {
					opt, _, bErr := buildExplicitClickHouseOptions(dnsAddr, db, user, pass, timeout)
					return opt, bErr
				},
			})
		}

		// Tier 2: NodePort 直连（若暴露 NodePort）
		if svc.NativeNodePort > 0 || svc.HTTPNodePort > 0 {
			if nodeIP := firstReadyNodeInternalIP(ctx, cs); nodeIP != "" {
				if svc.NativeNodePort > 0 {
					npAddr := net.JoinHostPort(nodeIP, strconv.Itoa(int(svc.NativeNodePort)))
					candidates = append(candidates, chDialCandidate{
						tier:    "nodeport",
						service: svcLabel,
						build: func(db string) (*clickhouse.Options, error) {
							opt, _, bErr := buildExplicitClickHouseOptions(npAddr, db, user, pass, timeout)
							return opt, bErr
						},
					})
				} else if svc.HTTPNodePort > 0 {
					httpNP := fmt.Sprintf("http://%s:%d", nodeIP, svc.HTTPNodePort)
					candidates = append(candidates, chDialCandidate{
						tier:    "nodeport",
						service: svcLabel,
						build: func(db string) (*clickhouse.Options, error) {
							opt, _, bErr := buildExplicitClickHouseOptions(httpNP, db, user, pass, timeout)
							return opt, bErr
						},
					})
				}
			}
		}

		// Tier 3: K8s Apiserver Service Proxy HTTP (:8123)
		if svc.HTTPPort > 0 && r.getRestCfg != nil {
			if restCfg, rErr := r.getRestCfg(cluster); rErr == nil && restCfg != nil {
				candidates = append(candidates, chDialCandidate{
					tier:    "k8s_service_proxy",
					service: svcLabel,
					build: func(db string) (*clickhouse.Options, error) {
						return BuildTier3ServiceProxyOptions(restCfg, svc.Namespace, svc.Name, svc.HTTPPort, db, user, pass, timeout)
					},
				})
			}
		}
	}

	if len(candidates) == 0 {
		return nil, errors.New("未找到任何可用的 ClickHouse 传输通道")
	}

	var dialErrs []string
	for _, cand := range candidates {
		// 第一阶段：使用 default 库建立初始连接以发现真实业务库
		initDB := strings.TrimSpace(entry.ClickHouseDatabase)
		probeDB := "default"
		if initDB != "" {
			probeDB = initDB
		}
		opt, err := cand.build(probeDB)
		if err != nil {
			dialErrs = append(dialErrs, fmt.Sprintf("%s: %v", cand.tier, err))
			continue
		}
		conn, err := openFn(opt)
		if err != nil {
			dialErrs = append(dialErrs, fmt.Sprintf("%s open: %v", cand.tier, err))
			continue
		}
		if pErr := conn.Ping(ctx); pErr != nil {
			_ = conn.Close()
			// 若显式库尚未创建导致 Ping 失败，回退 default 库建库后再重连
			if initDB != "" {
				defOpt, dErr := cand.build("default")
				if dErr == nil {
					if defConn, oErr := openFn(defOpt); oErr == nil {
						if defConn.Ping(ctx) == nil {
							conn = defConn
						} else {
							_ = defConn.Close()
						}
					}
				}
			}
			if conn == nil || conn.Ping(ctx) != nil {
				dialErrs = append(dialErrs, fmt.Sprintf("%s ping: %v", cand.tier, pErr))
				continue
			}
		}

		targetDB, err := discoverOrInitApmDatabase(ctx, conn, initDB, runMigrations)
		if err != nil {
			_ = conn.Close()
			dialErrs = append(dialErrs, fmt.Sprintf("%s db: %v", cand.tier, err))
			continue
		}

		// 若发现的目标业务库与初始连接库不一致，切换到目标数据库重开连接以保证默认库上下文一致
		if targetDB != probeDB {
			_ = conn.Close()
			dbOpt, bErr := cand.build(targetDB)
			if bErr != nil {
				dialErrs = append(dialErrs, fmt.Sprintf("%s target db opt: %v", cand.tier, bErr))
				continue
			}
			conn, err = openFn(dbOpt)
			if err != nil {
				dialErrs = append(dialErrs, fmt.Sprintf("%s target db open: %v", cand.tier, err))
				continue
			}
			if pErr := conn.Ping(ctx); pErr != nil {
				_ = conn.Close()
				dialErrs = append(dialErrs, fmt.Sprintf("%s target db ping: %v", cand.tier, pErr))
				continue
			}
		}

		tables, hasNetSockCol, tracesDurInt64 := inspectDatabaseSchema(ctx, conn, targetDB)
		if runMigrations {
			ensureApmSchemaIdempotent(ctx, conn, targetDB, tables, &hasNetSockCol, r.ttlSeconds())
		}

		actualTier := cand.tier
		if actualTier == "explicit" {
			if opt.Protocol == clickhouse.HTTP {
				actualTier = "explicit_http"
			} else {
				actualTier = "explicit_tcp"
			}
		}

		return &ResolvedApmClickHouse{
			Cluster:             cluster,
			Conn:                conn,
			Database:            targetDB,
			Service:             cand.service,
			TransportTier:       actualTier,
			HasOtelTraces:       tables["otel_traces"] || tables["otel_traces_distributed"],
			HasHistogramMV:      tables["otel_traces_histogram"] || tables["otel_traces_histogram_distributed"],
			HasTraceIdTs:        tables["otel_traces_trace_id_ts"] || tables["otel_traces_trace_id_ts_distributed"],
			HasNetSockPeerAddr:  hasNetSockCol,
			TracesDurationInt64: tracesDurInt64,
			HasProfiling:        tables["profiling_samples"] || tables["profiling_samples_distributed"],
			existingTables:      tables,
			resolvedAt:          time.Now(),
		}, nil
	}

	return nil, fmt.Errorf("连接集群 %s APM ClickHouse 失败: %s", cluster, strings.Join(dialErrs, "; "))
}

func discoverOrInitApmDatabase(ctx context.Context, conn ApmClickHouseConn, explicitDB string, allowCreate bool) (string, error) {
	if explicitDB != "" {
		dbIdent, err := quoteCHIdent(explicitDB)
		if err != nil {
			return "", err
		}
		if allowCreate {
			_ = conn.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+dbIdent)
		}
		return explicitDB, nil
	}

	// 自动定位存量含 otel_traces 或 profiling_samples 的业务库（如 coroot_8e40m1yv、otel），严格排除 nginxlogs 与系统库
	const qDiscover = `
SELECT database
FROM system.tables
WHERE name IN ('otel_traces', 'otel_traces_distributed', 'profiling_samples', 'profiling_samples_distributed')
  AND database NOT IN ('system', 'information_schema', 'INFORMATION_SCHEMA', 'nginxlogs')
ORDER BY coalesce(total_rows, 0) DESC, database ASC
LIMIT 1`
	var found string
	if row := conn.QueryRow(ctx, qDiscover); row != nil {
		if err := row.Scan(&found); err == nil && strings.TrimSpace(found) != "" {
			return strings.TrimSpace(found), nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			logger.Debug("扫描 system.tables 自动发现 APM 库提示: " + err.Error())
		}
	}

	target := config.DefaultApmDatabase
	if allowCreate {
		if dbIdent, err := quoteCHIdent(target); err == nil {
			if cErr := conn.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+dbIdent); cErr != nil {
				logger.Warn("创建默认 APM ClickHouse 库 " + target + " 失败: " + cErr.Error())
			}
		}
	}
	return target, nil
}

func inspectDatabaseSchema(ctx context.Context, conn ApmClickHouseConn, database string) (map[string]bool, bool, bool) {
	tables := make(map[string]bool)
	rows, err := conn.Query(ctx, "SELECT name FROM system.tables WHERE database = @db", clickhouse.Named("db", database))
	if err == nil && rows != nil {
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil && name != "" {
				tables[name] = true
			}
		}
		_ = rows.Close()
	}

	hasNetSockCol := false
	cRows, cErr := conn.Query(ctx,
		"SELECT name FROM system.columns WHERE database = @db AND table IN ('otel_traces', 'otel_traces_distributed') AND name = 'NetSockPeerAddr'",
		clickhouse.Named("db", database),
	)
	if cErr == nil && cRows != nil {
		for cRows.Next() {
			var col string
			if cRows.Scan(&col) == nil && col == "NetSockPeerAddr" {
				hasNetSockCol = true
			}
		}
		_ = cRows.Close()
	}

	tracesDurInt64 := false
	var durType string
	if row := conn.QueryRow(ctx,
		"SELECT type FROM system.columns WHERE database = @db AND table IN ('otel_traces_distributed', 'otel_traces') AND name = 'Duration' LIMIT 1",
		clickhouse.Named("db", database),
	); row != nil {
		if row.Scan(&durType) == nil && strings.TrimSpace(durType) == "Int64" {
			tracesDurInt64 = true
		}
	}
	return tables, hasNetSockCol, tracesDurInt64
}

func ensureApmSchemaIdempotent(ctx context.Context, conn ApmClickHouseConn, database string, tables map[string]bool, hasNetSockCol *bool, ttlSeconds int) {
	dbIdent, err := quoteCHIdent(database)
	if err != nil {
		return
	}
	if ttlSeconds <= 0 {
		ttlSeconds = config.DefaultApmProfileTTLSeconds
	}

	// 1. Profiling 三张核心表与物化视图（若尚不存在则初始化，兼容 coroot-node-agent 与原生 pprof ingester）
	type ddlEntry struct{ name, ddl string }
	profilingDDLs := []ddlEntry{
		{"profiling_stacks", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.profiling_stacks (
			ServiceName LowCardinality(String) CODEC(ZSTD(1)), Hash UInt64 CODEC(ZSTD(1)),
			LastSeen DateTime64(9) CODEC(Delta, ZSTD(1)), Stack Array(String) CODEC(ZSTD(1))
		) ENGINE = ReplacingMergeTree() PRIMARY KEY (ServiceName, Hash)
		TTL toDateTime(LastSeen) + toIntervalSecond(%d) ORDER BY (ServiceName, Hash)`, dbIdent, ttlSeconds)},
		{"profiling_samples", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.profiling_samples (
			ServiceName LowCardinality(String) CODEC(ZSTD(1)), Type LowCardinality(String) CODEC(ZSTD(1)),
			Start DateTime64(9) CODEC(Delta, ZSTD(1)), End DateTime64(9) CODEC(Delta, ZSTD(1)),
			Labels Map(LowCardinality(String), String) CODEC(ZSTD(1)), StackHash UInt64 CODEC(ZSTD(1)), Value Int64 CODEC(ZSTD(1))
		) ENGINE = MergeTree() PARTITION BY toDate(Start)
		TTL toDateTime(Start) + toIntervalSecond(%d) ORDER BY (ServiceName, Type, toUnixTimestamp(Start), toUnixTimestamp(End))`, dbIdent, ttlSeconds)},
		{"profiling_profiles", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.profiling_profiles (
			ServiceName LowCardinality(String) CODEC(ZSTD(1)), Type LowCardinality(String) CODEC(ZSTD(1)),
			LastSeen DateTime64(9) CODEC(Delta, ZSTD(1))
		) ENGINE = ReplacingMergeTree() PRIMARY KEY (ServiceName, Type)
		TTL toDateTime(LastSeen) + toIntervalSecond(%d) ORDER BY (ServiceName, Type)`, dbIdent, ttlSeconds)},
		{"profiling_profiles_mv", fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS %s.profiling_profiles_mv TO %s.profiling_profiles AS
		SELECT ServiceName, Type, max(End) AS LastSeen FROM %s.profiling_samples GROUP BY ServiceName, Type`, dbIdent, dbIdent, dbIdent)},
	}

	for _, item := range profilingDDLs {
		if tables[item.name] || tables[item.name+"_distributed"] {
			continue
		}
		if execErr := conn.Exec(ctx, item.ddl); execErr == nil {
			tables[item.name] = true
		}
	}

	// 2. OTel Traces 表及加速物化视图（仅当本地非分布式库缺失时幂等补建；若是已存在的分布式集群表则不强建单机 MV）
	hasDistributedTraces := tables["otel_traces_distributed"]
	if !tables["otel_traces"] && !hasDistributedTraces {
		otelDDL := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.otel_traces (
			Timestamp DateTime64(9) CODEC(Delta, ZSTD(1)),
			TraceId String CODEC(ZSTD(1)),
			SpanId String CODEC(ZSTD(1)),
			ParentSpanId String CODEC(ZSTD(1)),
			TraceState String CODEC(ZSTD(1)),
			SpanName LowCardinality(String) CODEC(ZSTD(1)),
			SpanKind LowCardinality(String) CODEC(ZSTD(1)),
			ServiceName LowCardinality(String) CODEC(ZSTD(1)),
			ResourceAttributes Map(LowCardinality(String), String) CODEC(ZSTD(1)),
			ScopeName String CODEC(ZSTD(1)),
			ScopeVersion String CODEC(ZSTD(1)),
			SpanAttributes Map(LowCardinality(String), String) CODEC(ZSTD(1)),
			Duration UInt64 CODEC(ZSTD(1)),
			StatusCode LowCardinality(String) CODEC(ZSTD(1)),
			StatusMessage String CODEC(ZSTD(1)),
			Events Nested (
				Timestamp DateTime64(9),
				Name LowCardinality(String),
				Attributes Map(LowCardinality(String), String)
			) CODEC(ZSTD(1)),
			Links Nested (
				TraceId String,
				SpanId String,
				TraceState String,
				Attributes Map(LowCardinality(String), String)
			) CODEC(ZSTD(1)),
			NetSockPeerAddr LowCardinality(String) MATERIALIZED SpanAttributes['net.sock.peer.addr'] CODEC(ZSTD(1)),
			INDEX idx_trace_id TraceId TYPE bloom_filter(0.001) GRANULARITY 1,
			INDEX idx_duration Duration TYPE minmax GRANULARITY 1
		) ENGINE = MergeTree()
		PARTITION BY toDate(Timestamp)
		TTL toDateTime(Timestamp) + toIntervalSecond(%d)
		ORDER BY (ServiceName, SpanName, toUnixTimestamp(Timestamp), TraceId)`, dbIdent, ttlSeconds)
		if conn.Exec(ctx, otelDDL) == nil {
			tables["otel_traces"] = true
			if hasNetSockCol != nil {
				*hasNetSockCol = true
			}
		}
	} else if tables["otel_traces"] {
		// 兼容旧版 Coroot 自建 otel_traces 缺少 ScopeName / ScopeVersion 列的场景，使标准 otel-collector clickhouseexporter 可直接写入
		_ = conn.Exec(ctx, fmt.Sprintf(
			"ALTER TABLE %s.otel_traces ADD COLUMN IF NOT EXISTS ScopeName String DEFAULT '' CODEC(ZSTD(1)), ADD COLUMN IF NOT EXISTS ScopeVersion String DEFAULT '' CODEC(ZSTD(1))",
			dbIdent,
		))
		if hasDistributedTraces {
			_ = conn.Exec(ctx, fmt.Sprintf(
				"ALTER TABLE %s.otel_traces_distributed ADD COLUMN IF NOT EXISTS ScopeName String DEFAULT '' CODEC(ZSTD(1)), ADD COLUMN IF NOT EXISTS ScopeVersion String DEFAULT '' CODEC(ZSTD(1))",
				dbIdent,
			))
		}
		if !hasDistributedTraces && hasNetSockCol != nil && !*hasNetSockCol {
			alterSQL := fmt.Sprintf(
				"ALTER TABLE %s.otel_traces ADD COLUMN IF NOT EXISTS NetSockPeerAddr LowCardinality(String) MATERIALIZED SpanAttributes['net.sock.peer.addr'] CODEC(ZSTD(1))",
				dbIdent,
			)
			if conn.Exec(ctx, alterSQL) == nil {
				*hasNetSockCol = true
			}
		}
	}

	if tables["otel_traces"] && !hasDistributedTraces {
		auxDDLs := []ddlEntry{
			{"otel_traces_trace_id_ts", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.otel_traces_trace_id_ts (
				TraceId String CODEC(ZSTD(1)),
				Start SimpleAggregateFunction(min, DateTime64(9)) CODEC(Delta, ZSTD(1)),
				End SimpleAggregateFunction(max, DateTime64(9)) CODEC(Delta, ZSTD(1)),
				INDEX idx_trace_id TraceId TYPE bloom_filter(0.01) GRANULARITY 1
			) ENGINE = AggregatingMergeTree() PRIMARY KEY (TraceId)
			TTL toDateTime(Start) + toIntervalSecond(%d) ORDER BY (TraceId, toUnixTimestamp(Start))`, dbIdent, ttlSeconds)},
			{"otel_traces_trace_id_ts_mv", fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS %s.otel_traces_trace_id_ts_mv TO %s.otel_traces_trace_id_ts AS
			SELECT TraceId, min(Timestamp) AS Start, max(Timestamp) AS End
			FROM %s.otel_traces WHERE TraceId != '' GROUP BY TraceId`, dbIdent, dbIdent, dbIdent)},
			{"otel_traces_histogram", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.otel_traces_histogram (
				ServiceName LowCardinality(String) CODEC(ZSTD(1)), SpanName LowCardinality(String) CODEC(ZSTD(1)),
				SpanKind LowCardinality(String) CODEC(ZSTD(1)), Root UInt8 CODEC(ZSTD(1)),
				NetSockPeerAddr LowCardinality(String) CODEC(ZSTD(1)), NetPeerName LowCardinality(String) CODEC(ZSTD(1)),
				NetPeerPort LowCardinality(String) CODEC(ZSTD(1)), Timestamp DateTime CODEC(Delta, ZSTD(1)),
				Bucket Float64 CODEC(ZSTD(1)), Total UInt64 CODEC(ZSTD(1)), Failed UInt64 CODEC(ZSTD(1))
			) ENGINE = SummingMergeTree() PARTITION BY toDate(Timestamp) TTL Timestamp + toIntervalSecond(%d)
			ORDER BY (ServiceName, SpanName, SpanKind, Root, Timestamp, NetSockPeerAddr, NetPeerName, NetPeerPort, Bucket)`, dbIdent, ttlSeconds)},
			{"otel_traces_histogram_mv", fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS %s.otel_traces_histogram_mv TO %s.otel_traces_histogram AS
			SELECT ServiceName, SpanName, SpanKind, ParentSpanId = '' AS Root,
				SpanAttributes['net.sock.peer.addr'] AS NetSockPeerAddr, SpanAttributes['net.peer.name'] AS NetPeerName,
				SpanAttributes['net.peer.port'] AS NetPeerPort, toDateTime(toStartOfMinute(Timestamp)) AS Timestamp,
				roundDown(Duration / 1000000, [0, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000]) AS Bucket,
				count(1) AS Total, countIf(StatusCode = 'STATUS_CODE_ERROR') AS Failed
			FROM %s.otel_traces
			GROUP BY ServiceName, SpanName, SpanKind, Root, NetSockPeerAddr, NetPeerName, NetPeerPort, Timestamp, Bucket`, dbIdent, dbIdent, dbIdent)},
			{"otel_traces_service_name", fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.otel_traces_service_name (
				ServiceName LowCardinality(String) CODEC(ZSTD(1)), LastSeen DateTime64(9) CODEC(Delta, ZSTD(1))
			) ENGINE = ReplacingMergeTree() PRIMARY KEY (ServiceName) PARTITION BY toDate(LastSeen)
			TTL toDateTime(LastSeen) + toIntervalSecond(%d) ORDER BY (ServiceName)`, dbIdent, ttlSeconds)},
			{"otel_traces_service_name_mv", fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS %s.otel_traces_service_name_mv TO %s.otel_traces_service_name AS
			SELECT ServiceName, max(Timestamp) AS LastSeen FROM %s.otel_traces GROUP BY ServiceName`, dbIdent, dbIdent, dbIdent)},
		}
		for _, item := range auxDDLs {
			if tables[item.name] {
				continue
			}
			if conn.Exec(ctx, item.ddl) == nil {
				tables[item.name] = true
			}
		}
	}
}
