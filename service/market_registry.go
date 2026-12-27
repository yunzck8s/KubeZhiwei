package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/wonderivan/logger"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	defaultHarborDomain      = "harbor.example.com"
	defaultSingleNodeRegPort = "30500"
	defaultMarketProject     = "kubernetes"
	registryProbeTimeout     = 5 * time.Second
	registryPushTimeout      = 10 * time.Minute
	pullRegistryNamePrefix   = "pull:"
)

// ClusterRegistryView 对外序列化的集群镜像仓库视图（绝不包含明文密码）
type ClusterRegistryView struct {
	ID            string `json:"id,omitempty"`
	Cluster       string `json:"cluster"`
	RegistryType  string `json:"registry_type"` // zot | docker_registry | harbor
	PushEndpoint  string `json:"push_endpoint"`
	PullRegistry  string `json:"pull_registry"`
	ResolveIP     string `json:"resolve_ip"`
	InsecureHTTP  bool   `json:"insecure_http"`
	Username      string `json:"username"`
	HasPassword   bool   `json:"has_password"`
	ProjectPrefix string `json:"project_prefix"`
	AutoDetected  bool   `json:"auto_detected"`
	Source        string `json:"source"`
}

// ClusterRegistryInput 更新或测试集群镜像仓库的请求入参
type ClusterRegistryInput struct {
	Cluster              string `json:"cluster"`
	RegistryType         string `json:"registry_type"`
	PushEndpoint         string `json:"push_endpoint"`
	PullRegistry         string `json:"pull_registry"`
	ResolveIP            string `json:"resolve_ip"`
	InsecureHTTP         bool   `json:"insecure_http"`
	Username             string `json:"username"`
	Password             string `json:"password"`
	KeepExistingPassword bool   `json:"keep_existing_password"`
	ProjectPrefix        string `json:"project_prefix"`
}

// RegistryTestResult 镜像仓库连通性测试结果
type RegistryTestResult struct {
	OK           bool   `json:"ok"`
	LatencyMs    int64  `json:"latency_ms"`
	RegistryType string `json:"registry_type"`
	ResolvedIP   string `json:"resolved_ip,omitempty"`
	Detail       string `json:"detail"`
}

type resolvedRegistry struct {
	ClusterRegistryView
	Password  string
	CACertPEM string
}

// MarketRegistryService 负责 4 级自动探测、HostAlias 定制传输层、连通性探测与镜像推送同步
type MarketRegistryService struct {
	repo                 store.MarketRepository
	s3                   *MarketS3Service
	kubeFn               func(cluster string) (kubernetes.Interface, error)
	tcpProbeFn           func(addr string, timeout time.Duration) bool
	dnsLookup            func(ctx context.Context, host string) ([]string, error)
	hostsPath            func() string
	allowLoopbackForTest bool
}

// NewMarketRegistryService 构造集群镜像仓库服务实例
func NewMarketRegistryService(repo store.MarketRepository, s3 *MarketS3Service) *MarketRegistryService {
	return &MarketRegistryService{
		repo: repo, s3: s3, tcpProbeFn: defaultTCPProbe, hostsPath: config.EffectiveHostEtcHostsPath,
		kubeFn: func(cluster string) (kubernetes.Interface, error) {
			cs, err := K8s.GetClient(cluster)
			if err != nil || cs == nil {
				return nil, fmt.Errorf("k8s client unavailable: %v", err)
			}
			return cs, nil
		},
		dnsLookup: func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		},
	}
}

func defaultTCPProbe(addr string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}

func normalizeRegistryType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "zot":
		return "zot"
	case "docker_registry", "docker", "registry":
		return "docker_registry"
	default:
		return "harbor"
	}
}

func stripSchemeAndSlash(raw string) (hostPort string, hasHTTP, hasHTTPS bool) {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") {
		hasHTTP, s = true, s[7:]
	} else if strings.HasPrefix(low, "https://") {
		hasHTTPS, s = true, s[8:]
	}
	s = strings.TrimRight(s, "/")
	if idx := strings.Index(s, "/"); idx > 0 {
		s = s[:idx]
	}
	return s, hasHTTP, hasHTTPS
}

func extractHostnameOnly(endpoint string) string {
	hp, _, _ := stripSchemeAndSlash(endpoint)
	if h, _, err := net.SplitHostPort(hp); err == nil {
		return h
	}
	return hp
}

func encodePullRegistryName(pullRegistry, cluster string) string {
	if pr := strings.TrimSpace(pullRegistry); pr != "" {
		return pullRegistryNamePrefix + pr
	}
	return strings.TrimSpace(cluster) + "-default"
}

func decodePullRegistryName(name, fallbackPush string) string {
	trimmed := strings.TrimSpace(name)
	if v := strings.TrimSpace(strings.TrimPrefix(trimmed, pullRegistryNamePrefix)); strings.HasPrefix(trimmed, pullRegistryNamePrefix) && v != "" {
		return v
	}
	if strings.ContainsAny(trimmed, ".:") && !strings.Contains(trimmed, " ") {
		return trimmed
	}
	return fallbackPush
}

// ResolveRegistry 按 4 级策略解析集群镜像仓库配置（不回传明文密码至 View）。
func (m *MarketRegistryService) ResolveRegistry(ctx context.Context, cluster string) (*resolvedRegistry, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	if m.repo != nil {
		if reg, err := m.repo.GetDefaultClusterRegistry(ctx, normCluster); err == nil && reg != nil {
			pushEP, _, _ := stripSchemeAndSlash(reg.Endpoint)
			return &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{ID: reg.ID, Cluster: firstNonEmpty(reg.Cluster, normCluster), RegistryType: normalizeRegistryType(reg.RegistryType), PushEndpoint: pushEP, PullRegistry: decodePullRegistryName(reg.Name, pushEP), ResolveIP: strings.TrimSpace(reg.HostAliasIP), InsecureHTTP: reg.InsecureTLS, Username: reg.Username, HasPassword: reg.HasPassword || reg.Password != "", ProjectPrefix: firstNonEmpty(reg.Project, defaultMarketProject), Source: "pg"}, Password: reg.Password, CACertPEM: reg.CACertPEM}, nil
		}
	}
	var kubeClient kubernetes.Interface
	if m.kubeFn != nil {
		kubeClient, _ = m.kubeFn(normCluster)
	}
	if kubeClient != nil {
		if reg := m.detectInClusterRegistryService(ctx, kubeClient, normCluster); reg != nil {
			return reg, nil
		}
	}
	if reg := m.detectFromHostEtcHosts(ctx, kubeClient, normCluster); reg != nil {
		return reg, nil
	}
	return m.dnsFallbackRegistry(ctx, normCluster), nil
}

func validateAndNormalizeRegistryDraft(input ClusterRegistryInput, allowLoopback bool) (pushEP, pullEP, resolveIP string, insecure bool, err error) {
	var hasHTTP, hasHTTPS bool
	pushEP, hasHTTP, hasHTTPS = stripSchemeAndSlash(input.PushEndpoint)
	if pushEP == "" {
		return "", "", "", false, fmt.Errorf("%w: push_endpoint 不能为空", ErrBadRequest)
	}
	pullEP, _, _ = stripSchemeAndSlash(input.PullRegistry)
	pullEP = firstNonEmpty(pullEP, pushEP)
	if err = validateRegistryTargets(pushEP, input.ResolveIP, allowLoopback); err != nil {
		return "", "", "", false, err
	}
	if err = validateRegistryEndpoint(pullEP, allowLoopback); err != nil {
		return "", "", "", false, err
	}
	if !allowLoopback && isClusterInternalServiceHost(pullEP) {
		return "", "", "", false, fmt.Errorf("%w: pull_registry (%s) 不能使用集群内部 *.svc / *.svc.cluster.local 域名（宿主机 containerd 无法解析 CoreDNS），请改用节点 IP:NodePort（如 <节点IP>:30500）或宿主机可解析的仓库域名", ErrBadRequest, pullEP)
	}
	resolveIP = strings.TrimSpace(input.ResolveIP)
	return pushEP, pullEP, resolveIP, input.InsecureHTTP || (hasHTTP && !hasHTTPS), nil
}

// UpsertRegistry 持久化集群镜像仓库配置（密码经 PG AES-256-GCM 加密，永不返回明文）。
func (m *MarketRegistryService) UpsertRegistry(ctx context.Context, input ClusterRegistryInput) (*ClusterRegistryView, error) {
	if m.repo == nil {
		return nil, ErrMarketNotReady
	}
	pushEP, pullEP, cleanResolveIP, insecure, err := validateAndNormalizeRegistryDraft(input, m.allowLoopbackForTest)
	if err != nil {
		return nil, err
	}
	normCluster, cleanUser := K8s.Normalize(strings.TrimSpace(input.Cluster)), strings.TrimSpace(input.Username)
	existingID := ""
	if prev, prevErr := m.repo.GetDefaultClusterRegistry(ctx, normCluster); prevErr == nil && prev != nil && prev.Cluster == normCluster {
		existingID = prev.ID
		if input.KeepExistingPassword && input.Password == "" {
			if !prev.HasPassword {
				return nil, fmt.Errorf("%w: 当前集群尚无已保存的仓库密码，请显式输入密码", ErrBadRequest)
			}
			if !registryCredentialsScopeMatches(prev, pushEP, pullEP, cleanResolveIP, cleanUser) {
				return nil, fmt.Errorf("%w: 修改仓库地址、拉取地址、定向解析 IP 或用户名时必须重新输入密码，禁止复用已保存密码", ErrBadRequest)
			}
		}
	} else if input.KeepExistingPassword && input.Password == "" {
		return nil, fmt.Errorf("%w: 当前集群尚无已保存的仓库密码，请显式输入密码", ErrBadRequest)
	}
	rec := &store.ClusterRegistry{ID: existingID, Cluster: normCluster, Name: encodePullRegistryName(pullEP, normCluster), RegistryType: normalizeRegistryType(input.RegistryType), Endpoint: pushEP, Project: firstNonEmpty(strings.TrimSpace(input.ProjectPrefix), defaultMarketProject), Username: cleanUser, Password: input.Password, InsecureTLS: insecure, HostAliasIP: cleanResolveIP, IsDefault: true, Status: "unknown", ClearPassword: input.Password == "" && !input.KeepExistingPassword}
	if err := m.repo.UpsertClusterRegistry(ctx, rec); err != nil {
		return nil, err
	}
	resolved, err := m.ResolveRegistry(ctx, normCluster)
	if err != nil {
		return nil, err
	}
	view := resolved.ClusterRegistryView
	return &view, nil
}

func registryCredentialsScopeMatches(prev *store.ClusterRegistry, pushEP, pullEP, resolveIP, username string) bool {
	if prev == nil {
		return false
	}
	prevPushEP, _, _ := stripSchemeAndSlash(prev.Endpoint)
	prevPullEP := decodePullRegistryName(prev.Name, prevPushEP)
	return strings.EqualFold(pushEP, prevPushEP) &&
		strings.EqualFold(pullEP, prevPullEP) &&
		strings.TrimSpace(resolveIP) == strings.TrimSpace(prev.HostAliasIP) &&
		strings.TrimSpace(username) == strings.TrimSpace(prev.Username)
}

var alibabaMetadataIP = net.ParseIP("100.100.100.200")

func validateRegistryDialIP(ip net.IP, allowLoopback bool) error {
	if ip == nil {
		return fmt.Errorf("%w: 非法的仓库 IP 地址", ErrBadRequest)
	}
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.Equal(alibabaMetadataIP) {
		return fmt.Errorf("%w: 禁止访问受限/链路本地或元数据 IP (%s)", ErrBadRequest, ip.String())
	}
	if ip.IsLoopback() && !allowLoopback {
		return fmt.Errorf("%w: 禁止访问本机回环地址 (%s)", ErrBadRequest, ip.String())
	}
	return nil
}

func validateRegistryEndpoint(ep string, allowLoopback bool) error {
	if strings.ContainsAny(ep, " \t\r\n\x00?#@") {
		return fmt.Errorf("%w: 非法的镜像仓库地址 %q", ErrBadRequest, ep)
	}
	host := ep
	if h, portStr, err := net.SplitHostPort(ep); err == nil {
		host = h
		if p, perr := strconv.Atoi(portStr); perr != nil || p < 1 || p > 65535 || strconv.Itoa(p) != portStr {
			return fmt.Errorf("%w: 非法的镜像仓库端口 %q", ErrBadRequest, portStr)
		}
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return fmt.Errorf("%w: 镜像仓库主机名不能为空", ErrBadRequest)
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "metadata.google.internal" || lowerHost == "metadata" || (lowerHost == "localhost" && !allowLoopback) {
		return fmt.Errorf("%w: 禁止访问受限主机名 %q", ErrBadRequest, host)
	}
	if ip := net.ParseIP(host); ip != nil {
		return validateRegistryDialIP(ip, allowLoopback)
	}
	return nil
}

func validateResolveIP(raw string, allowLoopback bool) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", nil
	}
	ip := net.ParseIP(clean)
	if ip == nil {
		return "", fmt.Errorf("%w: resolve_ip 必须是合法的 IPv4/IPv6 字面量", ErrBadRequest)
	}
	return clean, validateRegistryDialIP(ip, allowLoopback)
}

func validateRegistryTargets(pushEP, resolveIP string, allowLoopback bool) error {
	if err := validateRegistryEndpoint(pushEP, allowLoopback); err != nil {
		return err
	}
	_, err := validateResolveIP(resolveIP, allowLoopback)
	return err
}

// buildRegistryTransportWithOpts 构造支持 HostAlias 定向拨号（保持 HTTP Host 头不变）与拨号期 SSRF 防护的 http.Transport。
func buildRegistryTransportWithOpts(pushHost, resolveIP string, insecureHTTP bool, caCertPEM string, allowLoopback bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second, KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			return validateRegistryDialIP(net.ParseIP(strings.Trim(host, "[]")), allowLoopback)
		},
	}
	cleanHost, cleanIP := strings.ToLower(strings.TrimSpace(extractHostnameOnly(pushHost))), strings.TrimSpace(resolveIP)
	var tlsCfg *tls.Config
	if insecureHTTP {
		tlsCfg = &tls.Config{InsecureSkipVerify: true}
	} else if strings.TrimSpace(caCertPEM) != "" {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM([]byte(caCertPEM)) {
			tlsCfg = &tls.Config{RootCAs: pool}
		}
	}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if cleanIP != "" && cleanHost != "" {
				if host, port, err := net.SplitHostPort(addr); err == nil && strings.EqualFold(host, cleanHost) {
					addr = net.JoinHostPort(cleanIP, port)
				}
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig: tlsCfg, MaxIdleConns: 32, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
	}
}

func normalizeHostPortForScheme(hostPort, scheme string) string {
	hp := strings.ToLower(strings.TrimSpace(hostPort))
	if h, p, err := net.SplitHostPort(hp); err == nil {
		if (scheme == "http" && p == "80") || (scheme == "https" && p == "443") {
			return strings.Trim(h, "[]")
		}
		return hp
	}
	return strings.Trim(hp, "[]")
}

func registryCheckRedirect(targetScheme, targetHost string) func(*http.Request, []*http.Request) error {
	wantNorm := normalizeHostPortForScheme(targetHost, targetScheme)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向次数超出限制")
		}
		if !strings.EqualFold(req.URL.Scheme, targetScheme) || normalizeHostPortForScheme(req.URL.Host, strings.ToLower(req.URL.Scheme)) != wantNorm {
			req.Header.Del("Authorization")
			return fmt.Errorf("禁止跨源或降级重定向至 %s://%s", req.URL.Scheme, req.URL.Host)
		}
		return nil
	}
}

func (m *MarketRegistryService) loadMatchingStoredPassword(ctx context.Context, cluster, pushEP, pullEP, resolveIP, username string) (string, error) {
	if m.repo == nil {
		return "", fmt.Errorf("%w: 无法在未连接仓储时复用已保存密码", ErrBadRequest)
	}
	cur, err := m.repo.GetDefaultClusterRegistry(ctx, cluster)
	if err != nil || cur == nil || cur.Cluster != cluster || !cur.HasPassword {
		return "", fmt.Errorf("%w: 当前集群尚无已保存的仓库密码，请重新输入密码", ErrBadRequest)
	}
	if !registryCredentialsScopeMatches(cur, pushEP, pullEP, resolveIP, username) {
		return "", fmt.Errorf("%w: 修改仓库地址、拉取地址、定向解析 IP 或用户名时必须重新输入密码，禁止复用已保存密码", ErrBadRequest)
	}
	return cur.Password, nil
}

// TestRegistryConnection 探测 /v2/ 并在遇 401 Bearer 质询时完成 Harbor Token 鉴权闭环。
func (m *MarketRegistryService) TestRegistryConnection(ctx context.Context, draft *ClusterRegistryInput) (*RegistryTestResult, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
	}
	var target *resolvedRegistry
	if draft != nil && strings.TrimSpace(draft.PushEndpoint) != "" {
		normCluster, cleanUser := K8s.Normalize(strings.TrimSpace(draft.Cluster)), strings.TrimSpace(draft.Username)
		pushEP, effectivePull, cleanResolveIP, insecure, err := validateAndNormalizeRegistryDraft(*draft, m.allowLoopbackForTest)
		if err != nil {
			return nil, err
		}
		pw := draft.Password
		if pw == "" && draft.KeepExistingPassword {
			if pw, err = m.loadMatchingStoredPassword(ctx, normCluster, pushEP, effectivePull, cleanResolveIP, cleanUser); err != nil {
				return nil, err
			}
		}
		target = &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{Cluster: normCluster, RegistryType: normalizeRegistryType(draft.RegistryType), PushEndpoint: pushEP, PullRegistry: effectivePull, ResolveIP: cleanResolveIP, InsecureHTTP: insecure, Username: cleanUser, HasPassword: pw != "", ProjectPrefix: firstNonEmpty(strings.TrimSpace(draft.ProjectPrefix), defaultMarketProject), Source: "draft"}, Password: pw}
	} else {
		cluster := ""
		if draft != nil {
			cluster = draft.Cluster
		}
		var err error
		if target, err = m.ResolveRegistry(ctx, cluster); err != nil {
			return nil, err
		}
		if err := validateRegistryTargets(target.PushEndpoint, target.ResolveIP, m.allowLoopbackForTest); err != nil {
			return nil, err
		}
	}
	start := time.Now()
	tr := buildRegistryTransportWithOpts(target.PushEndpoint, target.ResolveIP, target.InsecureHTTP, target.CACertPEM, m.allowLoopbackForTest)
	schemes := []string{"https"}
	if target.InsecureHTTP {
		schemes = []string{"http", "https"}
	}
	var lastErr error
	for _, scheme := range schemes {
		client := &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: registryCheckRedirect(scheme, target.PushEndpoint)}
		ok, detail, err := probeRegistryV2(ctx, client, scheme, target)
		if err == nil && ok {
			if target.ID != "" && m.repo != nil {
				_ = m.repo.UpdateClusterRegistryHealth(ctx, target.ID, "healthy", "", time.Now().UTC())
			}
			return &RegistryTestResult{OK: true, LatencyMs: time.Since(start).Milliseconds(), RegistryType: target.RegistryType, ResolvedIP: target.ResolveIP, Detail: detail}, nil
		}
		lastErr = err
		if lastErr == nil {
			lastErr = errors.New(detail)
		}
	}
	detailMsg := "镜像仓库连接失败"
	if lastErr != nil {
		detailMsg = lastErr.Error()
	}
	if target.ID != "" && m.repo != nil {
		_ = m.repo.UpdateClusterRegistryHealth(ctx, target.ID, "unhealthy", detailMsg, time.Now().UTC())
	}
	return &RegistryTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), RegistryType: target.RegistryType, ResolvedIP: target.ResolveIP, Detail: detailMsg}, nil
}

func readAndCloseLimited(body io.ReadCloser, limit int64) []byte {
	if body == nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(body, limit))
	_ = body.Close()
	return b
}

func probeRegistryV2(ctx context.Context, client *http.Client, scheme string, reg *resolvedRegistry) (bool, string, error) {
	v2URL := fmt.Sprintf("%s://%s/v2/", scheme, reg.PushEndpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v2URL, nil)
	if err != nil {
		return false, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "", err
	}
	_ = readAndCloseLimited(resp.Body, 4096)
	if resp.StatusCode == http.StatusOK {
		return true, fmt.Sprintf("%s /v2/ 探活成功 (HTTP 200)", scheme), nil
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return false, fmt.Sprintf("%s /v2/ 返回非预期状态 HTTP %d", scheme, resp.StatusCode), nil
	}
	wwwAuth := resp.Header.Get("Www-Authenticate")
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, v2URL, nil)
	if err != nil {
		return false, "", err
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(wwwAuth)), "bearer ") {
		tok, terr := fetchBearerToken(ctx, client, wwwAuth, scheme, reg.PushEndpoint, reg.Username, reg.Password)
		if terr != nil {
			return false, "", fmt.Errorf("Bearer 鉴权换取令牌失败: %w", terr)
		}
		req2.Header.Set("Authorization", "Bearer "+tok)
	} else if reg.Username != "" {
		req2.SetBasicAuth(reg.Username, reg.Password)
	} else {
		return false, "镜像仓库要求认证 (HTTP 401) 但未配置凭据", nil
	}
	resp2, err := client.Do(req2)
	if err != nil {
		return false, "", err
	}
	_ = readAndCloseLimited(resp2.Body, 4096)
	if resp2.StatusCode == http.StatusOK {
		return true, fmt.Sprintf("%s 鉴权与 /v2/ 探活成功", scheme), nil
	}
	return false, fmt.Sprintf("鉴权访问 /v2/ 返回 HTTP %d", resp2.StatusCode), nil
}

func validateBearerRealmURL(realmRaw, expectedScheme, expectedHost string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(realmRaw))
	if err != nil {
		return nil, err
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "https" && scheme != "http") || (strings.EqualFold(expectedScheme, "https") && scheme != "https") {
		return nil, fmt.Errorf("realm 协议 %q 非法或存在降级风险", u.Scheme)
	}
	if u.User != nil || u.Host == "" || normalizeHostPortForScheme(u.Host, scheme) != normalizeHostPortForScheme(expectedHost, strings.ToLower(expectedScheme)) {
		return nil, fmt.Errorf("拒绝向跨源或非法 realm (%s) 发送仓库凭据", u.Host)
	}
	return u, nil
}

func fetchBearerToken(ctx context.Context, client *http.Client, wwwAuth, expectedScheme, expectedHost, username, password string) (string, error) {
	params := parseBearerChallenge(wwwAuth)
	if params["realm"] == "" {
		return "", errors.New("Www-Authenticate 缺少 realm 参数")
	}
	u, err := validateBearerRealmURL(params["realm"], expectedScheme, expectedHost)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for _, k := range []string{"service", "scope"} {
		if params[k] != "" {
			q.Set(k, params[k])
		}
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	if username != "" {
		req.SetBasicAuth(username, password)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	body := readAndCloseLimited(resp.Body, 64*1024)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("token endpoint 返回 HTTP %d", resp.StatusCode)
	}
	var tokResp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return "", err
	}
	if tok := firstNonEmpty(tokResp.Token, tokResp.AccessToken); tok != "" {
		return tok, nil
	}
	return "", errors.New("token endpoint 未返回 token")
}

func parseBearerChallenge(header string) map[string]string {
	out := make(map[string]string)
	s := strings.TrimSpace(header)
	if len(s) >= 7 && strings.EqualFold(s[:7], "Bearer ") {
		s = s[7:]
	}
	for _, part := range strings.Split(s, ",") {
		if kv := strings.SplitN(strings.TrimSpace(part), "=", 2); len(kv) == 2 {
			out[strings.ToLower(strings.TrimSpace(kv[0]))] = strings.Trim(strings.TrimSpace(kv[1]), `"`)
		}
	}
	return out
}

// BuildTargetImageRef 根据集群镜像仓库配置生成推送目标镜像路径与拉取引用（委托给保留项目路径的 BuildTargetImageRefSmart）。
func BuildTargetImageRef(reg *resolvedRegistry, art store.MarketImageArtifact) (pushRef, pullRef, repoPath string) {
	var pushEP, pullReg, projPrefix string
	if reg != nil {
		pushEP, pullReg, projPrefix = reg.PushEndpoint, reg.PullRegistry, reg.ProjectPrefix
	}
	pushRef, pullRef, repoPath, _ = BuildTargetImageRefSmart(pushEP, pullReg, projPrefix, art.SourceImage, art.ImageTag)
	return pushRef, pullRef, repoPath
}

// SyncImageToClusterRegistry 将 S3 托管的镜像 tar 推送到目标集群镜像仓库并落库同步记录。
func (m *MarketRegistryService) SyncImageToClusterRegistry(ctx context.Context, cluster string, art store.MarketImageArtifact) (*store.MarketImageSyncRecord, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), registryPushTimeout)
		defer cancel()
	}
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	reg, err := m.ResolveRegistry(ctx, normCluster)
	if err != nil {
		return nil, err
	}
	if m.kubeFn != nil {
		if client, kerr := m.kubeFn(normCluster); kerr == nil && client != nil {
			if archs := m.ClusterNodeArchs(ctx, client); len(archs) > 0 && art.Arch != "" && !containsStringCI(archs, art.Arch) {
				logger.Warn("[MarketRegistry] 镜像 %s 架构 (%s) 与集群 %s 节点架构 (%s) 不一致", art.SourceImage, art.Arch, normCluster, strings.Join(archs, ","))
			}
		}
	}
	if m.repo != nil && reg.ID == "" {
		if saved, serr := m.ensurePersistedRegistry(ctx, reg); serr == nil && saved != nil {
			reg.ID = saved.ID
		}
	}
	pushRefStr, pullRefStr, _, harborProj := BuildTargetImageRefSmart(reg.PushEndpoint, reg.PullRegistry, reg.ProjectPrefix, art.SourceImage, art.ImageTag)
	rec := &store.MarketImageSyncRecord{ArtifactID: art.ID, ChartVersionID: art.ChartVersionID, RegistryID: reg.ID, Cluster: normCluster, TargetImage: pullRefStr, Digest: art.Digest, Status: "syncing", ProgressPct: 10}
	upsertSync := func() {
		if m.repo != nil && reg.ID != "" {
			_ = m.repo.UpsertImageSyncRecord(ctx, rec)
		}
	}
	upsertSync()
	failRecord := func(syncErr error) (*store.MarketImageSyncRecord, error) {
		rec.Status, rec.ErrorText = "failed", syncErr.Error()
		upsertSync()
		return rec, syncErr
	}
	var nameOpts []name.Option
	if reg.InsecureHTTP {
		nameOpts = append(nameOpts, name.Insecure)
	}
	dstRef, err := name.ParseReference(pushRefStr, nameOpts...)
	if err != nil {
		return failRecord(fmt.Errorf("解析目标镜像地址 %q 失败: %w", pushRefStr, err))
	}
	if err := validateRegistryTargets(reg.PushEndpoint, reg.ResolveIP, m.allowLoopbackForTest); err != nil {
		return failRecord(err)
	}
	tr := buildRegistryTransportWithOpts(reg.PushEndpoint, reg.ResolveIP, reg.InsecureHTTP, reg.CACertPEM, m.allowLoopbackForTest)
	remoteOpts := []remote.Option{remote.WithContext(ctx), remote.WithTransport(tr)}
	if reg.Username != "" || reg.Password != "" {
		remoteOpts = append(remoteOpts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: reg.Username, Password: reg.Password})))
	}
	if reg.RegistryType == "harbor" && strings.TrimSpace(harborProj) != "" {
		if err := ensureHarborProject(ctx, tr, reg, harborProj); err != nil {
			logger.Warn("[MarketRegistry] 自动创建 Harbor 项目 %s 提示: %v", harborProj, err)
		}
	}
	return m.syncSingleArtifactToDst(ctx, normCluster, art, dstRef, pushRefStr, remoteOpts, rec, upsertSync)
}

func (m *MarketRegistryService) downloadArtifactTarToTemp(ctx context.Context, tarKey string) (string, error) {
	rc, _, err := m.s3.GetObject(ctx, tarKey)
	if err != nil {
		return "", fmt.Errorf("从 S3 读取镜像制品 %s 失败: %w", tarKey, err)
	}
	defer rc.Close()
	tmpTar, err := os.CreateTemp("", "kubea-sync-img-*.tar")
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(tmpTar, rc)
	if closeErr := tmpTar.Close(); copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpTar.Name())
		if copyErr == nil {
			copyErr = closeErr
		}
		return "", fmt.Errorf("缓存镜像 tar 到临时文件失败: %w", copyErr)
	}
	return tmpTar.Name(), nil
}

func loadImageFromTarForSync(tarPath, sourceImage string) (v1.Image, error) {
	return LoadImageFromTarSmart(tarPath, sourceImage)
}

func ensureHarborProject(ctx context.Context, tr *http.Transport, reg *resolvedRegistry, project string) error {
	scheme := "https"
	if reg.InsecureHTTP {
		scheme = "http"
	}
	client := &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: registryCheckRedirect(scheme, reg.PushEndpoint)}
	payload, _ := json.Marshal(map[string]interface{}{"project_name": strings.TrimSpace(project), "public": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s://%s/api/v2.0/projects", scheme, reg.PushEndpoint), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if reg.Username != "" {
		req.SetBasicAuth(reg.Username, reg.Password)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = readAndCloseLimited(resp.Body, 2048)
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusOK {
		return nil
	}
	return fmt.Errorf("Harbor 创建项目返回 HTTP %d", resp.StatusCode)
}

func (m *MarketRegistryService) ensurePersistedRegistry(ctx context.Context, reg *resolvedRegistry) (*store.ClusterRegistry, error) {
	if prev, err := m.repo.GetDefaultClusterRegistry(ctx, reg.Cluster); err == nil && prev != nil && prev.Cluster == reg.Cluster {
		return prev, nil
	}
	rec := &store.ClusterRegistry{Cluster: reg.Cluster, Name: encodePullRegistryName(reg.PullRegistry, reg.Cluster), RegistryType: reg.RegistryType, Endpoint: reg.PushEndpoint, Project: firstNonEmpty(reg.ProjectPrefix, defaultMarketProject), Username: reg.Username, Password: reg.Password, InsecureTLS: reg.InsecureHTTP, HostAliasIP: reg.ResolveIP, IsDefault: true, Status: "unknown"}
	return rec, m.repo.UpsertClusterRegistry(ctx, rec)
}

// ClusterNodeArchs 查询目标集群全部节点的 CPU 架构列表（去重排序）。
func (m *MarketRegistryService) ClusterNodeArchs(ctx context.Context, client kubernetes.Interface) []string {
	if client == nil {
		return []string{}
	}
	nCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	nodes, err := client.CoreV1().Nodes().List(nCtx, metav1.ListOptions{})
	if err != nil {
		return []string{}
	}
	seen, out := make(map[string]bool), make([]string, 0)
	for _, n := range nodes.Items {
		if arch := strings.TrimSpace(n.Status.NodeInfo.Architecture); arch != "" && !seen[arch] {
			seen[arch] = true
			out = append(out, arch)
		}
	}
	sort.Strings(out)
	return out
}

func containsStringCI(list []string, target string) bool {
	return slices.ContainsFunc(list, func(item string) bool {
		return strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(target))
	})
}

// ClassifyBundleUpload 对比已有应用/Chart/镜像记录，执行四态判定与 409 冲突检测。
func ClassifyBundleUpload(existingApp *store.MarketApp, existingCV *store.MarketChartVersion, existingAppImages, existingCVImages []store.MarketImageArtifact, parsed *ParsedMarketBundle) (*BundleClassificationResult, error) {
	res := &BundleClassificationResult{Warnings: nonNilStrings(append([]string{}, parsed.Warnings...))}
	for _, inc := range parsed.Images {
		for _, ex := range existingAppImages {
			exName, exTag := imageArtifactNameTag(ex)
			if exName == inc.ImageName && exTag == inc.ImageTag && strings.EqualFold(ex.Arch, inc.Arch) && ex.Digest != "" && inc.Digest != "" && ex.Digest != inc.Digest {
				return nil, fmt.Errorf("%w: 镜像 %s:%s (%s) 摘要冲突（已有 %s，新包 %s），IfNotPresent 策略下禁止覆盖同 Tag 镜像", ErrMarketConflict, inc.ImageName, inc.ImageTag, inc.Arch, ex.Digest, inc.Digest)
			}
		}
	}
	if parsed.IsImageOnly && parsed.RuntimeType != "tool_image" {
		if existingApp == nil || existingCV == nil {
			return nil, fmt.Errorf("%w: 上传纯镜像包必须指定有效的已有 app_id 及目标 Chart 版本", ErrBadRequest)
		}
		res.ExistingChartVersion = existingCV.Version
		if allImagesExistWithSameDigest(existingCVImages, parsed.Images) {
			if hasEvictedMatchingImage(existingCVImages, parsed.Images) {
				res.ChangeType, res.Outcome, res.AlreadyExists = "rehydrate", "rehydrated", false
				return res, nil
			}
			res.ChangeType, res.Outcome, res.AlreadyExists = "duplicate", "duplicate", true
			return res, nil
		}
		res.ChangeType, res.Outcome = "image_only", "image_only"
		return res, nil
	}
	if existingApp == nil {
		res.ChangeType, res.Outcome = "new_app", "chart_upgrade"
		return res, nil
	}
	if existingCV == nil {
		res.ChangeType, res.Outcome = "chart_upgrade", "chart_upgrade"
		return res, nil
	}
	var storedMeta ChartStoredMeta
	if len(existingCV.ChartMeta) > 0 {
		_ = json.Unmarshal(existingCV.ChartMeta, &storedMeta)
	}
	if storedMeta.TemplateDigest != parsed.TemplateDigest || storedMeta.NonImageValuesDigest != parsed.NonImageValuesDigest {
		return nil, fmt.Errorf("%w: Chart 版本 %s 的模板或非镜像 values 已变更，请先递增 Chart.yaml 中的 version 后再上传", ErrMarketConflict, existingCV.Version)
	}
	res.ExistingChartVersion = existingCV.Version
	if strings.TrimSpace(existingCV.AppVersion) == strings.TrimSpace(parsed.AppVersion) && allImagesExistWithSameDigest(existingCVImages, parsed.Images) {
		if hasEvictedMatchingImage(existingCVImages, parsed.Images) {
			res.ChangeType, res.Outcome, res.AlreadyExists = "rehydrate", "rehydrated", false
			return res, nil
		}
		res.ChangeType, res.Outcome, res.AlreadyExists = "duplicate", "duplicate", true
		return res, nil
	}
	res.ChangeType, res.Outcome = "image_only", "image_only"
	return res, nil
}

func imageArtifactMatchesParsed(ex store.MarketImageArtifact, inc ParsedMarketImage) bool {
	exName, exTag := imageArtifactNameTag(ex)
	return exName == inc.ImageName && exTag == inc.ImageTag && strings.EqualFold(ex.Arch, inc.Arch) && ex.Digest == inc.Digest
}

func allImagesExistWithSameDigest(existing []store.MarketImageArtifact, incoming []ParsedMarketImage) bool {
	for _, inc := range incoming {
		if !slices.ContainsFunc(existing, func(ex store.MarketImageArtifact) bool {
			return imageArtifactMatchesParsed(ex, inc)
		}) {
			return false
		}
	}
	return true
}

func hasEvictedMatchingImage(existing []store.MarketImageArtifact, incoming []ParsedMarketImage) bool {
	for _, inc := range incoming {
		if slices.ContainsFunc(existing, func(ex store.MarketImageArtifact) bool {
			return imageArtifactMatchesParsed(ex, inc) && strings.EqualFold(strings.TrimSpace(ex.TarStatus), "evicted")
		}) {
			return true
		}
	}
	return false
}
