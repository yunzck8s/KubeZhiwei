// Package pulsehub 把本现场的告警转发给 PulseHub（中心告警系统）。
//
// 接口约定见 PulseHub 仓库 api/ingest.yaml。要点：
//   - 用统一密钥首次接入，纳管后 PulseHub 在响应里下发专属凭证，持久化到本命名空间的 Secret；
//   - 每个响应都带模式：shadow（kubea 照常直发）或 takeover（只由 PulseHub 推送）；
//   - takeover 下 PulseHub 连续不可达超过 DegradeAfter 即降级：kubea 恢复直发，
//     降级期间直发过的报文补报时带 X-PulseHub-Direct-Delivered，PulseHub 只记录不重复推送；
//   - 每个快照周期上报 Alertmanager 全量告警，兼作心跳。
//
// 未配置 URL 时 Default 为 nil，所有包级函数都退化为「照常直发」，行为与接入前完全一致。
package pulsehub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/prometheus/alertmanager/template"
	"github.com/prometheus/common/model"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// 报文来源（X-PulseHub-Source）
const (
	OriginAlertmanager = "alertmanager"
	OriginNginx        = "kubea-nginx"
	OriginTraffic      = "kubea-traffic"
)

const (
	modeShadow   = "shadow"
	modeTakeover = "takeover"
	secretKey    = "credential"
)

// Config PulseHub 接入配置
type Config struct {
	URL                    string
	EnrollmentKey          string
	Namespace              string // 凭证 Secret 所在命名空间（kubea 自身所在命名空间）
	SecretName             string
	AgentVersion           string
	AlertmanagerAPI        string                       // 快照来源；为空且提供 ResolveAlertmanagerAPI 时按需懒解析
	ResolveAlertmanagerAPI func(context.Context) string // 可选懒解析器（避免启动时解析失败导致快照永久停摆）
	SnapshotInterval       time.Duration                // 默认 60s
	DegradeAfter           time.Duration                // 默认 3m
	QueueSize              int                          // 默认 1000
	Redis                  *store.RedisStore            // 可选 Redis 共享状态存储（HA 主备切换续传 mode/degraded/cycles/queue）
}

type item struct {
	origin string
	body   []byte
	direct bool // kubea 已自行直发过
}

// Forwarder 维护到 PulseHub 的转发队列、模式与凭证
type Forwarder struct {
	cfg        Config
	client     *http.Client
	kube       kubernetes.Interface
	clusterUID string
	project    func() string

	mu           sync.Mutex
	queue        []*item
	mode         string // "" 表示尚未与 PulseHub 成功通信
	credential   string
	failingSince time.Time
	degraded     bool
	cycles       map[string]map[string]template.Alert // 周期型来源：指纹 → 首次出现时的告警
	redirect     func(raw []byte)
	onDegrade    func()
	wake         chan struct{}

	sendMu    sync.Mutex     // 同一时刻只发一个请求，保证补报先于快照
	persistMu sync.Mutex     // 严格锁序 persistMu -> mu，避免 HA Redis 状态乱序覆盖
	wg        sync.WaitGroup // 跟踪 run 与 snapshotLoop 生命周期，供 HALeaderManager 退出前排空
}

// Wait 阻塞至 Forwarder 后台投递与快照协程退出并完成 Redis 状态落盘
func (f *Forwarder) Wait() {
	if f == nil {
		return
	}
	f.wg.Wait()
}

var (
	defaultMu sync.RWMutex
	// Default 全局转发器；未接入 PulseHub 时为 nil
	Default *Forwarder
)

// GetDefault 并发安全获取全局转发器实例
func GetDefault() *Forwarder {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return Default
}

// SetDefault 并发安全设置全局转发器实例
func SetDefault(f *Forwarder) {
	defaultMu.Lock()
	Default = f
	defaultMu.Unlock()
}

// StartWithRetry 尝试接入 PulseHub；若读取集群 UID 等启动期依赖暂未就绪，则在后台指数退避重试直至成功或 ctx 取消。
func StartWithRetry(
	ctx context.Context,
	cfg Config,
	kube kubernetes.Interface,
	project func() string,
	onReady func(*Forwarder),
) {
	startWithRetryAndInterval(ctx, cfg, kube, project, onReady, 5*time.Second, 30*time.Second)
}

// RunWithRetry 同步阻塞运行 PulseHub 接入与重试，直到 ctx 取消并等待内部 Forwarder 协程退出及持久化 Redis 状态。
func RunWithRetry(
	ctx context.Context,
	cfg Config,
	kube kubernetes.Interface,
	project func() string,
	onReady func(*Forwarder),
) {
	runWithRetryAndInterval(ctx, cfg, kube, project, onReady, 5*time.Second, 30*time.Second)
}

func runWithRetryAndInterval(
	ctx context.Context,
	cfg Config,
	kube kubernetes.Interface,
	project func() string,
	onReady func(*Forwarder),
	initialBackoff time.Duration,
	maxBackoff time.Duration,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	if initialBackoff <= 0 {
		initialBackoff = 5 * time.Second
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	var active *Forwarder
	tryStart := func() bool {
		forwarder, err := Start(ctx, cfg, kube, project)
		if err != nil {
			log.Printf("[PulseHub] 接入初始化失败（将继续直发并后台重试）: %v", err)
			return false
		}
		active = forwarder
		if onReady != nil {
			onReady(forwarder)
		}
		SetDefault(forwarder)
		return true
	}
	if !tryStart() {
		delay := initialBackoff
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if tryStart() {
				break
			}
			delay *= 2
			if delay > maxBackoff {
				delay = maxBackoff
			}
			timer.Reset(delay)
		}
	}
	<-ctx.Done()
	if active != nil {
		active.Wait()
	}
	SetDefault(nil)
}

func startWithRetryAndInterval(
	ctx context.Context,
	cfg Config,
	kube kubernetes.Interface,
	project func() string,
	onReady func(*Forwarder),
	initialBackoff time.Duration,
	maxBackoff time.Duration,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	if initialBackoff <= 0 {
		initialBackoff = 5 * time.Second
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	tryStart := func() bool {
		forwarder, err := Start(ctx, cfg, kube, project)
		if err != nil {
			log.Printf("[PulseHub] 接入初始化失败（将继续直发并后台重试）: %v", err)
			return false
		}
		if onReady != nil {
			onReady(forwarder)
		}
		SetDefault(forwarder)
		return true
	}
	if tryStart() {
		return
	}
	go func() {
		delay := initialBackoff
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if tryStart() {
				return
			}
			delay *= 2
			if delay > maxBackoff {
				delay = maxBackoff
			}
			timer.Reset(delay)
		}
	}()
}

// Start 读取集群身份与已保存的凭证，做一次同步握手拿到模式，然后启动后台转发与快照。
func Start(ctx context.Context, cfg Config, kube kubernetes.Interface, project func() string) (*Forwarder, error) {
	if cfg.SnapshotInterval <= 0 {
		cfg.SnapshotInterval = time.Minute
	}
	if cfg.DegradeAfter <= 0 {
		cfg.DegradeAfter = 3 * time.Minute
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 1000
	}
	if cfg.SecretName == "" {
		cfg.SecretName = "kubea-pulsehub-credential"
	}
	ns, err := kube.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("读取集群 UID 失败: %w", err)
	}
	f := &Forwarder{
		cfg:        cfg,
		client:     &http.Client{Timeout: 15 * time.Second},
		kube:       kube,
		clusterUID: string(ns.UID),
		project:    project,
		cycles:     map[string]map[string]template.Alert{},
		wake:       make(chan struct{}, 1),
	}
	f.credential = f.loadCredential(ctx)
	f.loadState(ctx)

	// 握手：尽早拿到模式，避免启动后的首批告警重复推送
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	f.snapshotOnce(hctx)
	cancel()

	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		f.run(ctx)
	}()
	if cfg.AlertmanagerAPI != "" || cfg.ResolveAlertmanagerAPI != nil {
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			f.snapshotLoop(ctx)
		}()
	}
	log.Printf("[PulseHub] 已启用：url=%s cluster_uid=%s mode=%s", cfg.URL, f.clusterUID, f.Mode())
	return f, nil
}

// SetRedirect 注册降级时补发队列中未送达 Alertmanager 报文的回调（走 kubea 原有直发链路）
func (f *Forwarder) SetRedirect(fn func(raw []byte)) {
	f.mu.Lock()
	f.redirect = fn
	f.mu.Unlock()
}

// SetOnDegrade 注册进入降级时的回调（例如让告警管道忘记「已通知」状态）
func (f *Forwarder) SetOnDegrade(fn func()) {
	f.mu.Lock()
	f.onDegrade = fn
	f.mu.Unlock()
}

// Mode 当前模式；空串表示尚未与 PulseHub 成功通信
func (f *Forwarder) Mode() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mode
}

// directLocked kubea 是否应自行发送到群机器人
func (f *Forwarder) directLocked() bool {
	return f.mode != modeTakeover || f.degraded
}

// DirectSend kubea 是否应自行发送到群机器人（未接入 PulseHub 时恒为 true）
func DirectSend() bool {
	f := GetDefault()
	if f == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.directLocked()
}

// Forward 转发一份原始 Alertmanager webhook 报文，返回 kubea 是否仍需自行直发。
func Forward(origin string, raw []byte) bool {
	f := GetDefault()
	if f == nil {
		return true
	}
	return f.enqueue(origin, raw)
}

func (f *Forwarder) enqueue(origin string, raw []byte) bool {
	f.mu.Lock()
	direct := f.directLocked()
	// 影子模式下直发是常态，不标记；只有「本该由 PulseHub 推送却由 kubea 发了」才标记
	it := &item{origin: origin, body: raw, direct: direct && f.mode != modeShadow}
	if len(f.queue) >= f.cfg.QueueSize {
		log.Printf("[PulseHub] 转发队列已满（%d），丢弃最旧一条", f.cfg.QueueSize)
		f.queue = f.queue[1:]
	}
	f.queue = append(f.queue, it)
	f.mu.Unlock()
	f.persistState()
	select {
	case f.wake <- struct{}{}:
	default:
	}
	return direct
}

// ForwardCycle 转发周期评估型来源（nginx、traffic）本轮的全部异常，返回 kubea 是否仍需自行直发。
// 这类告警每轮都以当前时间作为 StartsAt，这里改成首次出现的时间，
// 上一轮存在而本轮消失的告警补一条 resolved，使 PulseHub 能按同一事件追踪。
func ForwardCycle(origin string, firing []template.Alert) bool {
	f := GetDefault()
	if f == nil {
		return true
	}
	now := time.Now()
	f.mu.Lock()
	prev := f.cycles[origin]
	cur := make(map[string]template.Alert, len(firing))
	var out, resolved []template.Alert
	for _, a := range firing {
		fp := fingerprint(a.Labels)
		if old, ok := prev[fp]; ok {
			a.StartsAt = old.StartsAt
		} else if a.StartsAt.IsZero() {
			a.StartsAt = now
		}
		a.Status, a.Fingerprint, a.EndsAt = "firing", fp, time.Time{}
		cur[fp] = a
		out = append(out, a)
	}
	for fp, a := range prev {
		if _, still := cur[fp]; !still {
			a.Status, a.EndsAt = "resolved", now
			resolved = append(resolved, a)
		}
	}
	f.cycles[origin] = cur
	f.mu.Unlock()
	f.persistState()

	direct := DirectSend()
	if len(out) > 0 {
		direct = f.enqueue(origin, mustJSON(template.Data{Status: "firing", Alerts: out}))
	}
	if len(resolved) > 0 {
		direct = f.enqueue(origin, mustJSON(template.Data{Status: "resolved", Alerts: resolved}))
	}
	return direct
}

func fingerprint(kv template.KV) string {
	ls := make(model.LabelSet, len(kv))
	for k, v := range kv {
		if k == "project" {
			continue
		}
		ls[model.LabelName(k)] = model.LabelValue(v)
	}
	return ls.Fingerprint().String()
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// run 依次投递队列；失败指数退避，持续失败超过阈值即降级
func (f *Forwarder) run(ctx context.Context) {
	defer f.persistState()
	backoff := time.Second
	for {
		f.mu.Lock()
		var head *item
		if len(f.queue) > 0 {
			head = f.queue[0]
		}
		f.mu.Unlock()

		if head == nil {
			select {
			case <-ctx.Done():
				return
			case <-f.wake:
			case <-time.After(5 * time.Second):
			}
			continue
		}

		status, err := f.post(ctx, "/api/ingest/v1/alerts", head.origin, head.body, head.direct)
		switch {
		case err == nil:
			f.pop(head)
			backoff = time.Second
			continue
		case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge:
			log.Printf("[PulseHub] 报文被拒绝，丢弃: %v", err)
			f.pop(head)
			continue
		}
		log.Printf("[PulseHub] 投递失败（%s 后重试）: %v", backoff, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (f *Forwarder) pop(it *item) {
	f.mu.Lock()
	popped := false
	if len(f.queue) > 0 && f.queue[0] == it {
		f.queue = f.queue[1:]
		popped = true
	}
	f.mu.Unlock()
	if popped {
		f.persistState()
	}
}

type ingestResponse struct {
	Mode       string `json:"mode"`
	Credential string `json:"credential"`
	Error      string `json:"error"`
}

// post 发送一次请求并根据结果更新模式、凭证与降级状态
func (f *Forwarder) post(ctx context.Context, path, origin string, body []byte, direct bool) (int, error) {
	f.sendMu.Lock()
	defer f.sendMu.Unlock()

	f.mu.Lock()
	token := f.credential
	usingCredential := token != ""
	if !usingCredential {
		token = f.cfg.EnrollmentKey
	}
	f.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(f.cfg.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-PulseHub-Cluster-UID", f.clusterUID)
	req.Header.Set("X-PulseHub-Agent-Version", f.cfg.AgentVersion)
	if f.project != nil {
		if p := f.project(); p != "" {
			req.Header.Set("X-PulseHub-Reported-Project", url.QueryEscape(p))
		}
	}
	if origin != "" {
		req.Header.Set("X-PulseHub-Source", origin)
	}
	if direct {
		req.Header.Set("X-PulseHub-Direct-Delivered", "true")
	}

	resp, err := f.client.Do(req)
	if err != nil {
		f.failed()
		return 0, err
	}
	defer resp.Body.Close()
	var out ingestResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized && usingCredential {
			// 凭证已被管理员重置：回到统一密钥，下次响应里会领到新凭证
			log.Printf("[PulseHub] 专属凭证已失效，改用统一密钥重新领取")
			f.setCredential(ctx, "")
		}
		if resp.StatusCode == http.StatusConflict {
			log.Printf("[PulseHub] 该集群已纳管但本地没有专属凭证，请在 PulseHub 接入点页面重置凭证")
		}
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusTooManyRequests {
			f.failed()
		}
		return resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, out.Error)
	}
	f.succeeded(ctx, out)
	return resp.StatusCode, nil
}

func (f *Forwarder) succeeded(ctx context.Context, out ingestResponse) {
	f.mu.Lock()
	changed := f.degraded || !f.failingSince.IsZero()
	if f.degraded {
		log.Printf("[PulseHub] 已恢复连接，结束降级")
	}
	if out.Mode != "" && out.Mode != f.mode {
		log.Printf("[PulseHub] 模式：%q → %q", f.mode, out.Mode)
		f.mode = out.Mode
		changed = true
	}
	f.failingSince, f.degraded = time.Time{}, false
	newCred := out.Credential != "" && out.Credential != f.credential
	f.mu.Unlock()
	if changed {
		f.persistState()
	}
	if newCred {
		f.setCredential(ctx, out.Credential)
	}
}

// failed 记录一次失败；takeover 下持续失败超过 DegradeAfter 时进入降级：
// 先让调用方忘记「已通知」状态，再把队列中尚未送达、也未直发过的 Alertmanager 报文补发到群机器人。
func (f *Forwarder) failed() {
	now := time.Now()
	f.mu.Lock()
	firstFailure := f.failingSince.IsZero()
	if firstFailure {
		f.failingSince = now
	}
	if f.degraded || f.mode != modeTakeover || now.Sub(f.failingSince) < f.cfg.DegradeAfter {
		f.mu.Unlock()
		if firstFailure {
			f.persistState()
		}
		return
	}
	f.degraded = true
	var pending [][]byte
	for _, it := range f.queue {
		if !it.direct {
			it.direct = true
			if it.origin == OriginAlertmanager || it.origin == OriginNginx || it.origin == OriginTraffic {
				pending = append(pending, it.body)
			}
		}
	}
	redirect, onDegrade := f.redirect, f.onDegrade
	f.mu.Unlock()
	f.persistState()

	log.Printf("[PulseHub] 连续 %s 无法送达，进入降级：恢复直发，补发 %d 份未送达报文", f.cfg.DegradeAfter, len(pending))
	if onDegrade != nil {
		onDegrade()
	}
	if redirect != nil {
		for _, raw := range pending {
			go redirect(raw)
		}
	}
}

// snapshotLoop 定期上报 Alertmanager 全量告警；队列有积压时先让补报跑完
func (f *Forwarder) snapshotLoop(ctx context.Context) {
	t := time.NewTicker(f.cfg.SnapshotInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.mu.Lock()
		backlog := len(f.queue)
		f.mu.Unlock()
		if backlog > 0 {
			continue
		}
		f.snapshotOnce(ctx)
	}
}

func (f *Forwarder) snapshotOnce(ctx context.Context) {
	f.mu.Lock()
	amAPI := f.cfg.AlertmanagerAPI
	resolver := f.cfg.ResolveAlertmanagerAPI
	f.mu.Unlock()
	if amAPI == "" && resolver != nil {
		if resolved := strings.TrimSpace(resolver(ctx)); resolved != "" {
			amAPI = resolved
			f.mu.Lock()
			f.cfg.AlertmanagerAPI = resolved
			f.mu.Unlock()
		}
	}
	if amAPI == "" {
		return
	}
	alerts, err := f.fetchAlertmanager(ctx, amAPI)
	if err != nil {
		// 拉不到就不报：空快照会让 PulseHub 把所有告警判为已恢复
		log.Printf("[PulseHub] 拉取 Alertmanager 告警失败，本轮不上报快照: %v", err)
		return
	}
	body := mustJSON(struct {
		CollectedAt time.Time       `json:"collectedAt"`
		Alerts      json.RawMessage `json:"alerts"`
	}{time.Now(), alerts})
	if _, err := f.post(ctx, "/api/ingest/v1/snapshot", "", body, false); err != nil {
		log.Printf("[PulseHub] 快照上报失败: %v", err)
	}
}

// fetchAlertmanager 返回 /api/v2/alerts 的原始数组（默认参数已包含被静默、抑制的告警）
func (f *Forwarder) fetchAlertmanager(ctx context.Context, amAPI string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(amAPI, "/")+"/api/v2/alerts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Alertmanager 返回 %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return nil, fmt.Errorf("Alertmanager 返回的不是告警数组")
	}
	return raw, nil
}

func (f *Forwarder) loadCredential(ctx context.Context) string {
	s, err := f.kube.CoreV1().Secrets(f.cfg.Namespace).Get(ctx, f.cfg.SecretName, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			log.Printf("[PulseHub] 读取凭证 Secret 失败: %v", err)
		}
		return ""
	}
	return string(s.Data[secretKey])
}

// setCredential 更新内存中的凭证并持久化；写 Secret 失败只记日志，本次运行仍可用
func (f *Forwarder) setCredential(ctx context.Context, cred string) {
	f.mu.Lock()
	f.credential = cred
	f.mu.Unlock()

	secrets := f.kube.CoreV1().Secrets(f.cfg.Namespace)
	s, err := secrets.Get(ctx, f.cfg.SecretName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: f.cfg.SecretName, Namespace: f.cfg.Namespace, Labels: map[string]string{"app": "kubea"}},
			Data:       map[string][]byte{secretKey: []byte(cred)},
		}, metav1.CreateOptions{})
	case err == nil:
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		s.Data[secretKey] = []byte(cred)
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
	}
	if err != nil {
		log.Printf("[PulseHub] 保存凭证到 Secret %s/%s 失败（重启后需重置凭证）: %v", f.cfg.Namespace, f.cfg.SecretName, err)
		return
	}
	if cred != "" {
		log.Printf("[PulseHub] 已保存专属凭证到 Secret %s/%s", f.cfg.Namespace, f.cfg.SecretName)
	}
}

// SelfNamespace kubea 所在命名空间：POD_NAMESPACE → ServiceAccount 挂载 → 默认 default
func SelfNamespace() string {
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	if b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(b)); ns != "" {
			return ns
		}
	}
	return "default"
}

const (
	pulseHubStateRedisTTL = 24 * time.Hour
	pulseHubStateOpWait   = 2 * time.Second
)

type persistedItem struct {
	Origin string `json:"origin"`
	Body   []byte `json:"body"`
	Direct bool   `json:"direct"`
}

type persistedState struct {
	Mode         string                                `json:"mode,omitempty"`
	Degraded     bool                                  `json:"degraded,omitempty"`
	FailingSince int64                                 `json:"failing_since_unix_ns,omitempty"`
	Cycles       map[string]map[string]template.Alert `json:"cycles,omitempty"`
	Queue        []persistedItem                       `json:"queue,omitempty"`
	UpdatedAt    int64                                 `json:"updated_at"`
}

func (f *Forwarder) loadState(ctx context.Context) {
	if f.cfg.Redis == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, pulseHubStateOpWait)
	defer cancel()
	raw, err := f.cfg.Redis.Client().Get(cctx, store.RedisKeyPulseHubState).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			log.Printf("[PulseHub] 读取 Redis 共享状态失败: %v", err)
		}
		return
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		log.Printf("[PulseHub] 解析 Redis 共享状态失败: %v", err)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if st.Mode != "" {
		f.mode = st.Mode
	}
	f.degraded = st.Degraded
	if st.FailingSince > 0 {
		f.failingSince = time.Unix(0, st.FailingSince)
	}
	if len(st.Cycles) > 0 {
		f.cycles = st.Cycles
	}
	if len(st.Queue) > 0 {
		start := 0
		if f.cfg.QueueSize > 0 && len(st.Queue) > f.cfg.QueueSize {
			start = len(st.Queue) - f.cfg.QueueSize
		}
		f.queue = make([]*item, 0, len(st.Queue)-start)
		for _, q := range st.Queue[start:] {
			f.queue = append(f.queue, &item{origin: q.Origin, body: q.Body, direct: q.Direct})
		}
	}
}

func (f *Forwarder) persistState() {
	if f.cfg.Redis == nil {
		return
	}
	f.persistMu.Lock()
	defer f.persistMu.Unlock()

	f.mu.Lock()
	st := persistedState{
		Mode:      f.mode,
		Degraded:  f.degraded,
		UpdatedAt: time.Now().UnixNano(),
	}
	if !f.failingSince.IsZero() {
		st.FailingSince = f.failingSince.UnixNano()
	}
	if len(f.cycles) > 0 {
		st.Cycles = make(map[string]map[string]template.Alert, len(f.cycles))
		for origin, m := range f.cycles {
			cp := make(map[string]template.Alert, len(m))
			for k, v := range m {
				cp[k] = v
			}
			st.Cycles[origin] = cp
		}
	}
	if len(f.queue) > 0 {
		st.Queue = make([]persistedItem, 0, len(f.queue))
		for _, it := range f.queue {
			st.Queue = append(st.Queue, persistedItem{
				Origin: it.origin,
				Body:   it.body,
				Direct: it.direct,
			})
		}
	}
	f.mu.Unlock()

	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), pulseHubStateOpWait)
	defer cancel()
	if err := f.cfg.Redis.Client().Set(cctx, store.RedisKeyPulseHubState, raw, pulseHubStateRedisTTL).Err(); err != nil {
		log.Printf("[PulseHub] 写入 Redis 共享状态失败: %v", err)
	}
}
