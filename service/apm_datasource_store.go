package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	DefaultApmDatasourcesSecretName = "kubea-apm-datasources"
	apmDatasourcesSecretKey         = "datasources.json"
	defaultApmDatasourcesLocalFile  = "./data/apm_datasources.json"
	apmSecretOpTimeout              = 5 * time.Second
)

// ApmDatasourceEntry 服务端私有的 APM 数据源配置条目（禁止直接 JSON 序列化返回前端）
type ApmDatasourceEntry struct {
	ClickHouseAddr     string `json:"clickhouseAddr,omitempty"`
	ClickHouseDatabase string `json:"clickhouseDatabase,omitempty"`
	ClickHouseUser     string `json:"clickhouseUser,omitempty"`
	ClickHousePassword string `json:"clickhousePassword,omitempty"`
	MetricsEndpoint    string `json:"metricsEndpoint,omitempty"`
	UpdatedAt          string `json:"updatedAt,omitempty"`
}

func (e ApmDatasourceEntry) isEmpty() bool {
	return strings.TrimSpace(e.ClickHouseAddr) == "" &&
		strings.TrimSpace(e.ClickHouseDatabase) == "" &&
		strings.TrimSpace(e.ClickHouseUser) == "" &&
		e.ClickHousePassword == "" &&
		strings.TrimSpace(e.MetricsEndpoint) == ""
}

type apmDatasourcesPersistedDoc struct {
	Default  ApmDatasourceEntry            `json:"default"`
	Clusters map[string]ApmDatasourceEntry `json:"clusters,omitempty"`
}

// ApmDatasourceView 返回给前端的脱敏数据源视图（绝不包含明文密码）
type ApmDatasourceView struct {
	Scope              string `json:"scope"` // "default" | "cluster" | "env"
	Cluster            string `json:"cluster,omitempty"`
	ClickHouseAddr     string `json:"clickhouseAddr"`
	ClickHouseDatabase string `json:"clickhouseDatabase"`
	ClickHouseUser     string `json:"clickhouseUser"`
	PasswordSet        bool   `json:"passwordSet"`
	MetricsEndpoint    string `json:"metricsEndpoint"`
	UpdatedAt          string `json:"updatedAt,omitempty"`
}

func toDatasourceView(scope, cluster string, e ApmDatasourceEntry) ApmDatasourceView {
	return ApmDatasourceView{
		Scope:              scope,
		Cluster:            cluster,
		ClickHouseAddr:     strings.TrimSpace(e.ClickHouseAddr),
		ClickHouseDatabase: strings.TrimSpace(e.ClickHouseDatabase),
		ClickHouseUser:     strings.TrimSpace(e.ClickHouseUser),
		PasswordSet:        e.ClickHousePassword != "",
		MetricsEndpoint:    strings.TrimSpace(e.MetricsEndpoint),
		UpdatedAt:          e.UpdatedAt,
	}
}

// UpsertApmDatasourceInput 保存/更新 APM 数据源覆盖请求体
type UpsertApmDatasourceInput struct {
	Scope              string `json:"scope"` // "default" | "cluster"
	Cluster            string `json:"cluster,omitempty"`
	ClickHouseAddr     string `json:"clickhouseAddr"`
	ClickHouseDatabase string `json:"clickhouseDatabase"`
	ClickHouseUser     string `json:"clickhouseUser"`
	ClickHousePassword string `json:"clickhousePassword,omitempty"`
	ClearPassword      bool   `json:"clearPassword,omitempty"`
	MetricsEndpoint    string `json:"metricsEndpoint"`
}

// TestApmDatasourceInput 在线测试 APM 数据源连通性请求体（不落盘污染缓存）
type TestApmDatasourceInput struct {
	UpsertApmDatasourceInput
	TargetCluster string `json:"targetCluster,omitempty"`
}

// ResolvedApmDatasource 合并优先级后的集群有效数据源配置
type ResolvedApmDatasource struct {
	Entry  ApmDatasourceEntry
	Source string // "cluster_secret" | "default_secret" | "env_config" | "auto"
}

// ApmDatasourcesSnapshot 脱敏快照
type ApmDatasourcesSnapshot struct {
	SecretNamespace   string              `json:"secretNamespace"`
	SecretName        string              `json:"secretName"`
	PersistedInSecret bool                `json:"persistedInSecret"`
	EnvFallback       ApmDatasourceView   `json:"envFallback"`
	Default           ApmDatasourceView   `json:"default"`
	Clusters          []ApmDatasourceView `json:"clusters"`
	EffectiveSource   string              `json:"effectiveSource"`
}

// ApmDatasourceStore 管理可变 Secret `kubea-apm-datasources` 与本地恢复缓存
type ApmDatasourceStore struct {
	homeClientFn    func() kubernetes.Interface
	secretNamespace string
	secretName      string
	localFilePath   string

	mu            sync.RWMutex
	loaded        bool
	inSecret      bool
	doc           apmDatasourcesPersistedDoc
	onChangeHooks []func()
}

// detectExplicitSelfNamespace 仅在显式配置 POD_NAMESPACE 或 InCluster SA namespace 时返回当前运行命名空间（无默认回退）。
func detectExplicitSelfNamespace() string {
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(data)); ns != "" {
			return ns
		}
	}
	return ""
}

func detectKubeaSelfNamespace() string {
	if ns := detectExplicitSelfNamespace(); ns != "" {
		return ns
	}
	return config.DefaultOOMServiceNamespace
}

var (
	apmDatasourceStoresMu sync.RWMutex
	apmDatasourceStores   = make(map[*ApmDatasourceStore]struct{})
)

func registerApmDatasourceStore(s *ApmDatasourceStore) {
	if s == nil {
		return
	}
	apmDatasourceStoresMu.Lock()
	apmDatasourceStores[s] = struct{}{}
	apmDatasourceStoresMu.Unlock()
}

// UnregisterHA 注销 APM 数据源存储实例（供测试清理使用）
func (s *ApmDatasourceStore) UnregisterHA() {
	if s == nil {
		return
	}
	apmDatasourceStoresMu.Lock()
	delete(apmDatasourceStores, s)
	apmDatasourceStoresMu.Unlock()
}

// ReloadAllApmDatasourceStoresFromHA 重载所有已注册的 APM 数据源存储并触发 OnChange 回调
func ReloadAllApmDatasourceStoresFromHA() error {
	apmDatasourceStoresMu.RLock()
	targets := make([]*ApmDatasourceStore, 0, len(apmDatasourceStores))
	for s := range apmDatasourceStores {
		targets = append(targets, s)
	}
	apmDatasourceStoresMu.RUnlock()
	var firstErr error
	for _, s := range targets {
		if err := s.ReloadFromHA(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// NewApmDatasourceStore 创建数据源配置持久化实例
func NewApmDatasourceStore(homeClientFn func() kubernetes.Interface, secretNamespace, localFilePath string) *ApmDatasourceStore {
	ns := strings.TrimSpace(secretNamespace)
	if ns == "" {
		ns = detectKubeaSelfNamespace()
	}
	fp := strings.TrimSpace(localFilePath)
	if fp == "" {
		fp = defaultApmDatasourcesLocalFile
	}
	s := &ApmDatasourceStore{
		homeClientFn:    homeClientFn,
		secretNamespace: ns,
		secretName:      DefaultApmDatasourcesSecretName,
		localFilePath:   fp,
		doc: apmDatasourcesPersistedDoc{
			Clusters: make(map[string]ApmDatasourceEntry),
		},
	}
	registerApmDatasourceStore(s)
	return s
}

// DefaultHomeK8sClient 获取 KubeZhiwei 宿主集群 client（优先 TST-1 / 默认集群）
func DefaultHomeK8sClient() kubernetes.Interface {
	if K8s.ClientMap == nil {
		return nil
	}
	if cs, err := K8s.GetClient(config.DefaultAutoTriggerCluster); err == nil && cs != nil {
		return cs
	}
	if cs, err := K8s.GetClient(""); err == nil && cs != nil {
		return cs
	}
	return nil
}

// OnChange 注册配置变更回调（用于清空 ClickHouse 与指标探测缓存）
func (s *ApmDatasourceStore) OnChange(fn func()) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	s.onChangeHooks = append(s.onChangeHooks, fn)
	s.mu.Unlock()
}

func (s *ApmDatasourceStore) fireOnChange() {
	s.mu.RLock()
	hooks := append([]func(){}, s.onChangeHooks...)
	s.mu.RUnlock()
	for _, fn := range hooks {
		fn()
	}
}

func encryptApmDatasourcesDoc(doc apmDatasourcesPersistedDoc, cipher *store.SecretCipher) (apmDatasourcesPersistedDoc, error) {
	out := apmDatasourcesPersistedDoc{
		Default:  doc.Default,
		Clusters: make(map[string]ApmDatasourceEntry, len(doc.Clusters)),
	}
	encryptEntry := func(e *ApmDatasourceEntry) error {
		if e.ClickHousePassword == "" || cipher == nil {
			return nil
		}
		enc, err := cipher.EncryptIfPlain(e.ClickHousePassword)
		if err != nil {
			return err
		}
		e.ClickHousePassword = enc
		return nil
	}
	if err := encryptEntry(&out.Default); err != nil {
		return out, err
	}
	for k, e := range doc.Clusters {
		if err := encryptEntry(&e); err != nil {
			return out, err
		}
		out.Clusters[k] = e
	}
	return out, nil
}

func decryptApmDatasourcesDoc(doc apmDatasourcesPersistedDoc, cipher *store.SecretCipher) apmDatasourcesPersistedDoc {
	out := apmDatasourcesPersistedDoc{
		Default:  doc.Default,
		Clusters: make(map[string]ApmDatasourceEntry, len(doc.Clusters)),
	}
	decryptEntry := func(e *ApmDatasourceEntry) {
		if e.ClickHousePassword == "" || cipher == nil {
			return
		}
		if plain, _, err := cipher.DecryptCompat(e.ClickHousePassword); err == nil {
			e.ClickHousePassword = plain
		}
	}
	decryptEntry(&out.Default)
	for k, e := range doc.Clusters {
		decryptEntry(&e)
		out.Clusters[k] = e
	}
	return out
}

func loadApmDatasourcesDocFromHA(rt *HARuntime) (apmDatasourcesPersistedDoc, bool, error) {
	doc := apmDatasourcesPersistedDoc{Clusters: make(map[string]ApmDatasourceEntry)}
	if rt == nil || rt.KV == nil {
		return doc, false, errors.New("HA KV repo unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), apmSecretOpTimeout)
	defer cancel()
	entry, err := rt.KV.Get(ctx, store.PlatformKVKeyApmDatasources)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return doc, true, nil
		}
		return doc, false, err
	}
	if entry == nil || strings.TrimSpace(entry.Value) == "" {
		return doc, true, nil
	}
	var parsed apmDatasourcesPersistedDoc
	if err := json.Unmarshal([]byte(entry.Value), &parsed); err != nil {
		return doc, false, err
	}
	if parsed.Clusters == nil {
		parsed.Clusters = make(map[string]ApmDatasourceEntry)
	}
	return decryptApmDatasourcesDoc(parsed, rt.Cipher), true, nil
}

// ReloadFromHA 从 MySQL KV 重新加载 APM 数据源配置并通知订阅方
func (s *ApmDatasourceStore) ReloadFromHA() error {
	if s == nil {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.KV == nil {
		return nil
	}
	doc, ok, err := loadApmDatasourcesDocFromHA(rt)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.doc = doc
	s.loaded = true
	s.inSecret = ok
	s.mu.Unlock()
	s.fireOnChange()
	return nil
}

func (s *ApmDatasourceStore) ensureLoadedLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.doc.Clusters == nil {
		s.doc.Clusters = make(map[string]ApmDatasourceEntry)
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		if doc, ok, err := loadApmDatasourcesDocFromHA(rt); err == nil {
			s.doc = doc
			s.inSecret = ok
		} else {
			s.loaded = false
		}
		return
	}

	if s.homeClientFn != nil {
		if cs := s.homeClientFn(); cs != nil {
			ctx, cancel := context.WithTimeout(context.Background(), apmSecretOpTimeout)
			sec, err := cs.CoreV1().Secrets(s.secretNamespace).Get(ctx, s.secretName, metav1.GetOptions{})
			cancel()
			if err == nil && sec != nil {
				s.inSecret = true
				if raw, ok := sec.Data[apmDatasourcesSecretKey]; ok && len(raw) > 0 {
					var parsed apmDatasourcesPersistedDoc
					if json.Unmarshal(raw, &parsed) == nil {
						if parsed.Clusters == nil {
							parsed.Clusters = make(map[string]ApmDatasourceEntry)
						}
						s.doc = parsed
						return
					}
				}
				return
			}
		}
	}

	if raw, err := os.ReadFile(s.localFilePath); err == nil && len(raw) > 0 {
		var parsed apmDatasourcesPersistedDoc
		if json.Unmarshal(raw, &parsed) == nil {
			if parsed.Clusters == nil {
				parsed.Clusters = make(map[string]ApmDatasourceEntry)
			}
			s.doc = parsed
		}
	}
}

func (s *ApmDatasourceStore) persistDocLocked(doc apmDatasourcesPersistedDoc) (bool, error) {
	if doc.Clusters == nil {
		doc.Clusters = make(map[string]ApmDatasourceEntry)
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		encDoc, err := encryptApmDatasourcesDoc(doc, rt.Cipher)
		if err != nil {
			return false, fmt.Errorf("加密 APM 数据源密码失败: %w", err)
		}
		payload, err := json.MarshalIndent(encDoc, "", "  ")
		if err != nil {
			return false, fmt.Errorf("序列化 APM 数据源配置失败: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), apmSecretOpTimeout)
		defer cancel()
		if _, err := rt.KV.Set(ctx, store.PlatformKVKeyApmDatasources, string(payload), "system"); err != nil {
			return false, fmt.Errorf("持久化 APM 数据源到数据库失败: %w", err)
		}
		return true, nil
	}
	payload, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, fmt.Errorf("序列化 APM 数据源配置失败: %w", err)
	}

	wroteSecret := false
	if s.homeClientFn != nil {
		if cs := s.homeClientFn(); cs != nil {
			ctx, cancel := context.WithTimeout(context.Background(), apmSecretOpTimeout)
			defer cancel()

			existing, getErr := cs.CoreV1().Secrets(s.secretNamespace).Get(ctx, s.secretName, metav1.GetOptions{})
			if getErr != nil {
				if !apierrors.IsNotFound(getErr) {
					return false, fmt.Errorf("读取 Secret %s/%s 失败: %w", s.secretNamespace, s.secretName, getErr)
				}
				newSec := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      s.secretName,
						Namespace: s.secretNamespace,
						Labels: map[string]string{
							"app":                          "kubea",
							"app.kubernetes.io/managed-by": "kubea",
						},
					},
					Type: corev1.SecretTypeOpaque,
					Data: map[string][]byte{
						apmDatasourcesSecretKey: payload,
					},
				}
				if _, createErr := cs.CoreV1().Secrets(s.secretNamespace).Create(ctx, newSec, metav1.CreateOptions{}); createErr != nil {
					return false, fmt.Errorf("创建 Secret %s/%s 失败: %w", s.secretNamespace, s.secretName, createErr)
				}
				wroteSecret = true
			} else {
				cp := existing.DeepCopy()
				if cp.Data == nil {
					cp.Data = make(map[string][]byte)
				}
				cp.Data[apmDatasourcesSecretKey] = payload
				if _, updErr := cs.CoreV1().Secrets(s.secretNamespace).Update(ctx, cp, metav1.UpdateOptions{}); updErr != nil {
					return false, fmt.Errorf("更新 Secret %s/%s 失败: %w", s.secretNamespace, s.secretName, updErr)
				}
				wroteSecret = true
			}
		}
	}

	if dir := filepath.Dir(s.localFilePath); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0700)
	}
	if err := os.WriteFile(s.localFilePath, payload, 0600); err != nil && !wroteSecret {
		return false, fmt.Errorf("写入本地数据源缓存 %s 失败: %w", s.localFilePath, err)
	}
	return wroteSecret, nil
}

// NormalizeApmScope 将外部传入的 scope（""/"default"/"global"/"cluster"）统一归一化为 "default" 或 "cluster"。
func NormalizeApmScope(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "global":
		return "default", nil
	case "cluster":
		return "cluster", nil
	default:
		return "", fmt.Errorf("无效的 scope=%q（仅支持 default 或 cluster）", raw)
	}
}

// NormalizeClickHouseEndpoint 归一化 ClickHouse 地址（scheme/host/默认端口/末尾斜杠），用于同源凭据继承判定。
func NormalizeClickHouseEndpoint(addr string) string {
	raw := strings.TrimSpace(addr)
	if raw == "" || strings.EqualFold(raw, config.DefaultAlertmanagerAuto) {
		return ""
	}
	low := strings.ToLower(raw)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		u, err := url.Parse(raw)
		if err != nil || strings.TrimSpace(u.Host) == "" {
			return low
		}
		scheme := strings.ToLower(u.Scheme)
		host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
		port := strings.TrimSpace(u.Port())
		if port == "" {
			if scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		cleanPath := strings.TrimRight(u.Path, "/")
		return scheme + "://" + net.JoinHostPort(host, port) + cleanPath
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		host = strings.Trim(raw, "[]")
		port = "9000"
	} else {
		host = strings.Trim(host, "[]")
		if port == "" {
			port = "9000"
		}
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

func isSameClickHouseEndpointForInherit(newAddr, refAddr string) bool {
	cleanNew := strings.TrimSpace(newAddr)
	if cleanNew == "" {
		return true
	}
	normRef := NormalizeClickHouseEndpoint(refAddr)
	if normRef == "" {
		return false
	}
	return NormalizeClickHouseEndpoint(cleanNew) == normRef
}

func mergeDatasourceEntry(high, low ApmDatasourceEntry) ApmDatasourceEntry {
	out := high
	highAddr := strings.TrimSpace(out.ClickHouseAddr)
	sameCH := isSameClickHouseEndpointForInherit(highAddr, low.ClickHouseAddr)
	if highAddr == "" {
		out.ClickHouseAddr = low.ClickHouseAddr
	}
	if strings.TrimSpace(out.ClickHouseDatabase) == "" {
		out.ClickHouseDatabase = low.ClickHouseDatabase
	}
	if sameCH {
		if strings.TrimSpace(out.ClickHouseUser) == "" {
			out.ClickHouseUser = low.ClickHouseUser
		}
		if out.ClickHousePassword == "" {
			out.ClickHousePassword = low.ClickHousePassword
		}
	}
	if strings.TrimSpace(out.MetricsEndpoint) == "" {
		out.MetricsEndpoint = low.MetricsEndpoint
	}
	return out
}

func envDatasourceFallback(baseCfg *config.ApmConfig) ApmDatasourceEntry {
	var e ApmDatasourceEntry
	if baseCfg != nil {
		e.ClickHouseAddr = strings.TrimSpace(baseCfg.ClickHouseAddr)
		e.ClickHouseDatabase = strings.TrimSpace(baseCfg.ClickHouseDatabase)
		e.ClickHouseUser = strings.TrimSpace(baseCfg.ClickHouseUser)
		e.ClickHousePassword = baseCfg.ClickHousePassword
		e.MetricsEndpoint = strings.TrimSpace(baseCfg.MetricsEndpoint)
	}
	if e.ClickHouseAddr == "" && config.HasExplicitApmClickHouseAddr() {
		e.ClickHouseAddr = strings.TrimSpace(config.ApmClickHouseAddr)
	}
	if e.ClickHouseDatabase == "" && strings.TrimSpace(config.ApmClickHouseDatabase) != "" {
		e.ClickHouseDatabase = strings.TrimSpace(config.ApmClickHouseDatabase)
	}
	if e.MetricsEndpoint == "" && config.HasExplicitApmMetricsEndpoint() {
		e.MetricsEndpoint = strings.TrimSpace(config.ApmMetricsEndpoint)
	}
	return e
}

// Resolve 计算指定集群的有效 APM 数据源配置（优先级：cluster_secret > default_secret > env_config > auto）
func (s *ApmDatasourceStore) Resolve(cluster string, baseCfg *config.ApmConfig) ResolvedApmDatasource {
	envEntry := envDatasourceFallback(baseCfg)
	if s == nil {
		src := "auto"
		if !envEntry.isEmpty() {
			src = "env_config"
		}
		return ResolvedApmDatasource{Entry: envEntry, Source: src}
	}

	s.mu.Lock()
	s.ensureLoadedLocked()
	defEntry := s.doc.Default
	clsEntry, hasCls := s.doc.Clusters[strings.TrimSpace(cluster)]
	s.mu.Unlock()

	merged := envEntry
	source := "auto"
	if !envEntry.isEmpty() {
		source = "env_config"
	}
	if !defEntry.isEmpty() {
		merged = mergeDatasourceEntry(defEntry, merged)
		source = "default_secret"
	}
	if hasCls && !clsEntry.isEmpty() {
		merged = mergeDatasourceEntry(clsEntry, merged)
		source = "cluster_secret"
	}
	return ResolvedApmDatasource{Entry: merged, Source: source}
}

// BuildCandidateEntry 将在线测试表单与已保存凭据合并（仅地址未变化时继承密码与用户名，绝不向异构地址泄漏凭据）
func (s *ApmDatasourceStore) BuildCandidateEntry(in TestApmDatasourceInput, baseCfg *config.ApmConfig) ApmDatasourceEntry {
	scope, err := NormalizeApmScope(in.Scope)
	if err != nil {
		scope = "default"
	}
	targetCluster := strings.TrimSpace(in.TargetCluster)
	if targetCluster == "" {
		targetCluster = strings.TrimSpace(in.Cluster)
	}
	base := s.Resolve(targetCluster, baseCfg).Entry

	var existingEntry ApmDatasourceEntry
	if s != nil {
		s.mu.Lock()
		s.ensureLoadedLocked()
		if scope == "cluster" {
			clsKey := strings.TrimSpace(in.Cluster)
			if clsKey == "" {
				clsKey = targetCluster
			}
			existingEntry = s.doc.Clusters[clsKey]
		} else {
			existingEntry = s.doc.Default
		}
		s.mu.Unlock()
	}

	refAddr := strings.TrimSpace(existingEntry.ClickHouseAddr)
	if refAddr == "" {
		refAddr = strings.TrimSpace(base.ClickHouseAddr)
	}
	sameEndpoint := isSameClickHouseEndpointForInherit(in.ClickHouseAddr, refAddr)

	pw := in.ClickHousePassword
	user := strings.TrimSpace(in.ClickHouseUser)
	if in.ClearPassword {
		pw = ""
	} else if sameEndpoint {
		if pw == "" {
			if existingEntry.ClickHousePassword != "" {
				pw = existingEntry.ClickHousePassword
			} else {
				pw = base.ClickHousePassword
			}
		}
		if user == "" {
			if strings.TrimSpace(existingEntry.ClickHouseUser) != "" {
				user = strings.TrimSpace(existingEntry.ClickHouseUser)
			} else {
				user = strings.TrimSpace(base.ClickHouseUser)
			}
		}
	}

	candidate := ApmDatasourceEntry{
		ClickHouseAddr:     strings.TrimSpace(in.ClickHouseAddr),
		ClickHouseDatabase: strings.TrimSpace(in.ClickHouseDatabase),
		ClickHouseUser:     user,
		ClickHousePassword: pw,
		MetricsEndpoint:    strings.TrimSpace(in.MetricsEndpoint),
	}
	res := mergeDatasourceEntry(candidate, base)
	if in.ClearPassword {
		res.ClickHousePassword = ""
	}
	return res
}

// Upsert 保存或更新全局默认或指定集群的数据源覆盖
func (s *ApmDatasourceStore) Upsert(in UpsertApmDatasourceInput) error {
	if s == nil {
		return fmt.Errorf("APM 数据源存储未初始化")
	}
	scope, err := NormalizeApmScope(in.Scope)
	if err != nil {
		return err
	}
	clusterName := strings.TrimSpace(in.Cluster)
	if scope == "cluster" && clusterName == "" {
		return fmt.Errorf("scope=cluster 时必须指定目标集群名称")
	}

	s.mu.Lock()
	s.ensureLoadedLocked()

	nextDoc := apmDatasourcesPersistedDoc{
		Default:  s.doc.Default,
		Clusters: make(map[string]ApmDatasourceEntry, len(s.doc.Clusters)+1),
	}
	for k, v := range s.doc.Clusters {
		nextDoc.Clusters[k] = v
	}

	var prev ApmDatasourceEntry
	if scope == "cluster" {
		prev = nextDoc.Clusters[clusterName]
	} else {
		prev = nextDoc.Default
	}
	inAddr := strings.TrimSpace(in.ClickHouseAddr)
	prevAddr := strings.TrimSpace(prev.ClickHouseAddr)
	sameEndpoint := false
	if inAddr == "" {
		// 仅当原条目本身未绑定独立 ClickHouse 地址（或集群覆盖地址与全局默认一致）时保留原密码，
		// 防止清空 ClickHouseAddr 后把旧地址密码带给回退目标地址。
		if prevAddr == "" {
			sameEndpoint = true
		} else if scope == "cluster" && NormalizeClickHouseEndpoint(prevAddr) == NormalizeClickHouseEndpoint(nextDoc.Default.ClickHouseAddr) {
			sameEndpoint = true
		}
	} else {
		refAddr := prevAddr
		if refAddr == "" && scope == "cluster" {
			refAddr = strings.TrimSpace(nextDoc.Default.ClickHouseAddr)
		}
		sameEndpoint = isSameClickHouseEndpointForInherit(inAddr, refAddr)
	}

	pw := in.ClickHousePassword
	user := strings.TrimSpace(in.ClickHouseUser)
	if in.ClearPassword {
		pw = ""
	} else if sameEndpoint {
		if pw == "" {
			pw = prev.ClickHousePassword
		}
		if user == "" && inAddr != "" {
			user = strings.TrimSpace(prev.ClickHouseUser)
		}
	}

	updated := ApmDatasourceEntry{
		ClickHouseAddr:     strings.TrimSpace(in.ClickHouseAddr),
		ClickHouseDatabase: strings.TrimSpace(in.ClickHouseDatabase),
		ClickHouseUser:     user,
		ClickHousePassword: pw,
		MetricsEndpoint:    strings.TrimSpace(in.MetricsEndpoint),
		UpdatedAt:          time.Now().UTC().Format(time.RFC3339),
	}

	if scope == "cluster" {
		if updated.isEmpty() {
			delete(nextDoc.Clusters, clusterName)
		} else {
			nextDoc.Clusters[clusterName] = updated
		}
	} else {
		if updated.isEmpty() {
			nextDoc.Default = ApmDatasourceEntry{}
		} else {
			nextDoc.Default = updated
		}
	}

	wroteSecret, err := s.persistDocLocked(nextDoc)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.doc = nextDoc
	s.inSecret = wroteSecret
	s.mu.Unlock()

	publishHAInvalidate("apm_datasources")
	s.fireOnChange()
	return nil
}

// Delete 删除全局默认或指定集群的数据源覆盖
func (s *ApmDatasourceStore) Delete(scope, cluster string) error {
	if s == nil {
		return fmt.Errorf("APM 数据源存储未初始化")
	}
	sc, err := NormalizeApmScope(scope)
	if err != nil {
		return err
	}
	cls := strings.TrimSpace(cluster)
	if sc == "cluster" && cls == "" {
		return fmt.Errorf("删除集群覆盖时必须指定 cluster 参数")
	}

	s.mu.Lock()
	s.ensureLoadedLocked()

	nextDoc := apmDatasourcesPersistedDoc{
		Default:  s.doc.Default,
		Clusters: make(map[string]ApmDatasourceEntry, len(s.doc.Clusters)),
	}
	for k, v := range s.doc.Clusters {
		nextDoc.Clusters[k] = v
	}

	if sc == "cluster" {
		delete(nextDoc.Clusters, cls)
	} else {
		nextDoc.Default = ApmDatasourceEntry{}
	}

	wroteSecret, err := s.persistDocLocked(nextDoc)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.doc = nextDoc
	s.inSecret = wroteSecret
	s.mu.Unlock()

	publishHAInvalidate("apm_datasources")
	s.fireOnChange()
	return nil
}

// Snapshot 返回脱敏后的设置快照
func (s *ApmDatasourceStore) Snapshot(activeCluster string, baseCfg *config.ApmConfig) ApmDatasourcesSnapshot {
	envView := toDatasourceView("env", "", envDatasourceFallback(baseCfg))
	resolved := s.Resolve(activeCluster, baseCfg)
	if s == nil {
		return ApmDatasourcesSnapshot{
			SecretNamespace: config.DefaultOOMServiceNamespace,
			SecretName:      DefaultApmDatasourcesSecretName,
			EnvFallback:     envView,
			Default:         ApmDatasourceView{Scope: "default"},
			Clusters:        []ApmDatasourceView{},
			EffectiveSource: resolved.Source,
		}
	}

	s.mu.Lock()
	s.ensureLoadedLocked()
	inSecret := s.inSecret
	defView := toDatasourceView("default", "", s.doc.Default)
	names := make([]string, 0, len(s.doc.Clusters))
	for k := range s.doc.Clusters {
		names = append(names, k)
	}
	sort.Strings(names)
	clsViews := make([]ApmDatasourceView, 0, len(names))
	for _, k := range names {
		clsViews = append(clsViews, toDatasourceView("cluster", k, s.doc.Clusters[k]))
	}
	ns := s.secretNamespace
	secName := s.secretName
	s.mu.Unlock()

	return ApmDatasourcesSnapshot{
		SecretNamespace:   ns,
		SecretName:        secName,
		PersistedInSecret: inSecret,
		EnvFallback:       envView,
		Default:           defView,
		Clusters:          clsViews,
		EffectiveSource:   resolved.Source,
	}
}
