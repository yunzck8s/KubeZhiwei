package service

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"github.com/yunzck8s/KubeZhiwei/config"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// AlertPipe 全局统一告警管道单例；未初始化时各发送方直接透传
var AlertPipe *AlertPipeline

// ReconcileDefaultGracePeriod AM 对账兜底恢复的默认宽限期：
// 告警在 AM 侧恢复后会立即从 /api/v2/alerts active 列表消失，但 AM 需等待 group_interval（默认 5m）
// 才会推送 resolved webhook。留出 6m 宽限期让原生 webhook 优先送达；超时仍未收到（推送丢失或
// AM 未开启 send_resolved）时，再由对账合成 resolved 并补发恢复通知。
const ReconcileDefaultGracePeriod = 6 * time.Minute

// stateMaxAge 启动加载持久化告警状态时的最大保留期，防止陈旧死信残留
const stateMaxAge = 7 * 24 * time.Hour

// inhibitRule 已编译的抑制规则
type inhibitRule struct {
	source []*LabelMatcher
	target []*LabelMatcher
	equal  []string
}

// alertState 单条告警（按指纹）的生命周期状态
type alertState struct {
	alert        template.Alert
	firstSeen    time.Time
	lastNotified time.Time
	notified     bool      // 至少成功进入过发送批次（静默/抑制期间为 false 则恢复时不发 resolved）
	missingSince time.Time // AM 对账连续缺席起始时间（用于宽限期防抢跑）
	pendingRetry bool      // 上一次通知存在渠道发送失败，允许重试放行且不被 repeat_interval 拦截

	deliveredChannels map[string]time.Time // 当前通知周期已成功送达的渠道集合

	// 最近一次进入发送批次前的快照（用于渠道全部/部分发送失败时回滚）
	prevNotified     bool
	prevLastNotified time.Time
	prevDelivered    map[string]time.Time
	hasPrev          bool
}

type persistedAlertState struct {
	Alert             template.Alert       `json:"alert"`
	FirstSeen         time.Time            `json:"first_seen"`
	LastNotified      time.Time            `json:"last_notified"`
	Notified          bool                 `json:"notified"`
	MissingSince      time.Time            `json:"missing_since,omitempty"`
	PendingRetry      bool                 `json:"pending_retry,omitempty"`
	DeliveredChannels map[string]time.Time `json:"delivered_channels,omitempty"`
}

type persistedPipelineFile struct {
	States    map[string]*persistedAlertState `json:"states"`
	CycleSets map[string][]string             `json:"cycle_sets,omitempty"`
}

// AlertPipeline 统一告警管道：静默 → 抑制 → 状态机（去重/重复间隔/恢复通知）
type AlertPipeline struct {
	mu               sync.Mutex
	states           map[string]*alertState
	cycleSets        map[string]map[string]struct{} // cycle 源上一轮 firing 指纹集
	recentlyResolved map[string]*alertState         // 最近恢复的状态与 AM 恢复通知独立重试队列
	statesFile       string
	silences         *SilenceStore
	inhibitRules     []*inhibitRule
	repeatInterval   time.Duration

	// 防抖异步落盘机制（Dirty Flag + 锁外写盘，解除主锁持有期间磁盘 I/O 阻塞）
	dirty       bool
	flushNotify chan struct{}
	stopCh      chan struct{}
	flushWg     sync.WaitGroup

	// onNewFiring 告警首次实际进入发送批次时的钩子（P2 自动分诊用）。
	// 在 p.mu 锁外异步/无锁调用，回调必须非阻塞。
	onNewFiring func(template.Alert)
	// onResolved 曾实际通知过的告警恢复时的钩子（P2 分诊报告标「已恢复」用）。
	// 在 p.mu 锁外调用，消除 cross-lock 嵌套。
	onResolved func(template.Alert)
	// onUnnotifiedResolved 从未发送过群通知（如被静默/抑制）的告警恢复时回调（仅用于内部标「已恢复」与使待批自愈失效，不发送外部恢复通知）。
	onUnnotifiedResolved func(template.Alert)
}

type resolvedHookEvent struct {
	alert    template.Alert
	notified bool
}

// InitAlertPipeline 初始化全局告警管道
func InitAlertPipeline(cfg *config.AppConfig) error {
	silences, err := NewSilenceStore(cfg.AlertPipeline.SilencesFile)
	if err != nil {
		return err
	}

	repeat, err := time.ParseDuration(cfg.AlertPipeline.RepeatInterval)
	if err != nil {
		return fmt.Errorf("解析 repeat_interval 失败: %w", err)
	}

	rules, err := compileInhibitRules(cfg.AlertPipeline.InhibitRules)
	if err != nil {
		return err
	}

	if AlertPipe != nil {
		AlertPipe.Stop()
	}

	p := &AlertPipeline{
		states:           make(map[string]*alertState),
		cycleSets:        make(map[string]map[string]struct{}),
		recentlyResolved: make(map[string]*alertState),
		statesFile:       cfg.AlertPipeline.StatesFile,
		silences:         silences,
		inhibitRules:     rules,
		repeatInterval:   repeat,
		flushNotify:      make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
	}
	p.loadStatesLocked(time.Now())
	p.flushWg.Add(1)
	go p.flusherLoop()

	AlertPipe = p
	log.Printf("统一告警管道已初始化：repeat_interval=%s，抑制规则 %d 条，已加载静默 %d 条，恢复运行态告警 %d 条",
		repeat, len(rules), len(silences.List()), len(p.states))
	return nil
}

func cloneDelivered(m map[string]time.Time) map[string]time.Time {
	if m == nil {
		return nil
	}
	cp := make(map[string]time.Time, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

// loadStatesLocked 从持久化文件恢复 states、AM 恢复通知重试与 cycleSets（文件不存在或损坏时从空启动，不阻断服务）
func (p *AlertPipeline) loadStatesLocked(now time.Time) {
	if loadAlertPipelineFromHALocked(p, now) {
		return
	}
	if p.statesFile == "" {
		return
	}
	raw, err := os.ReadFile(p.statesFile)
	if err != nil || len(raw) == 0 {
		return
	}
	var pf persistedPipelineFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		log.Printf("[AlertPipeline] 解析状态持久化文件 %s 失败，从空状态启动: %v", p.statesFile, err)
		return
	}
	cutoff := now.Add(-stateMaxAge)
	for k, ps := range pf.States {
		if ps == nil {
			continue
		}
		if ps.FirstSeen.Before(cutoff) && ps.LastNotified.Before(cutoff) {
			continue
		}
		state := &alertState{
			alert:             ps.Alert,
			firstSeen:         ps.FirstSeen,
			lastNotified:      ps.LastNotified,
			notified:          ps.Notified,
			missingSince:      ps.MissingSince,
			pendingRetry:      ps.PendingRetry,
			deliveredChannels: cloneDelivered(ps.DeliveredChannels),
		}
		if strings.HasPrefix(k, "am:") && state.alert.Status == "resolved" {
			state.pendingRetry = true
			state.missingSince = time.Time{}
			p.recentlyResolved[k] = state
			continue
		}
		p.states[k] = state
	}
	for src, keys := range pf.CycleSets {
		set := make(map[string]struct{}, len(keys))
		for _, k := range keys {
			if _, ok := p.states[k]; ok {
				set[k] = struct{}{}
			}
		}
		if len(set) > 0 {
			p.cycleSets[src] = set
		}
	}
}

// flusherLoop 后台防抖异步落盘循环
func (p *AlertPipeline) flusherLoop() {
	defer p.flushWg.Done()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-p.stopCh:
			p.FlushStates()
			return
		case <-p.flushNotify:
			select {
			case <-time.After(50 * time.Millisecond):
			case <-p.stopCh:
				p.FlushStates()
				return
			}
			p.flushOnce()
		case <-ticker.C:
			p.flushOnce()
		}
	}
}

func (p *AlertPipeline) hasStateBackingLocked() bool {
	return p.statesFile != "" || isHAAlertsRepoAvailable()
}

// flushOnce 执行单次落盘（锁内提取快照，锁外写盘）
func (p *AlertPipeline) flushOnce() { flushPipelineStatesInternal(p, true) }

// FlushStates 同步强制将当前告警管道状态落盘
func (p *AlertPipeline) FlushStates() { _ = flushPipelineStatesInternal(p, false) }

// Stop 停止后台落盘协程并同步落盘
func (p *AlertPipeline) Stop() {
	if p.stopCh == nil {
		p.FlushStates()
		return
	}
	select {
	case <-p.stopCh:
		return
	default:
		close(p.stopCh)
		p.flushWg.Wait()
	}
}

func (p *AlertPipeline) marshalStatesSnapshotLocked() (data []byte, tmpFile, destFile string) {
	pf := persistedPipelineFile{
		States:    make(map[string]*persistedAlertState, len(p.states)+len(p.recentlyResolved)),
		CycleSets: make(map[string][]string, len(p.cycleSets)),
	}
	addState := func(k string, s *alertState) {
		pf.States[k] = &persistedAlertState{
			Alert:             s.alert,
			FirstSeen:         s.firstSeen,
			LastNotified:      s.lastNotified,
			Notified:          s.notified,
			MissingSince:      s.missingSince,
			PendingRetry:      s.pendingRetry,
			DeliveredChannels: cloneDelivered(s.deliveredChannels),
		}
	}
	for k, s := range p.states {
		addState(k, s)
	}
	for k, s := range p.recentlyResolved {
		if !s.pendingRetry || !strings.HasPrefix(k, "am:") {
			continue
		}
		if _, active := p.states[k]; !active {
			addState(k, s)
		}
	}
	for src, set := range p.cycleSets {
		if len(set) == 0 {
			continue
		}
		keys := make([]string, 0, len(set))
		for k := range set {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pf.CycleSets[src] = keys
	}
	b, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		log.Printf("[AlertPipeline] 序列化告警状态失败: %v", err)
		return nil, "", ""
	}
	return b, p.statesFile + ".tmp", p.statesFile
}

func (p *AlertPipeline) writeSnapshotToFile(data []byte, tmp, dest string) {
	if len(data) == 0 || dest == "" {
		return
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Printf("[AlertPipeline] 创建状态持久化目录失败: %v", err)
			return
		}
	}
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		log.Printf("[AlertPipeline] 写入告警状态临时文件失败: %v", err)
		return
	}
	if err := os.Rename(tmp, dest); err != nil {
		log.Printf("[AlertPipeline] 替换告警状态持久化文件失败: %v", err)
	}
}

// persistStatesLocked 标记状态已脏并在有后台协程时异步通知落盘，无后台协程时同步兜底写盘
func (p *AlertPipeline) persistStatesLocked() {
	if !p.hasStateBackingLocked() || isHAAlertsFollower() {
		return
	}
	p.dirty = true
	if p.flushNotify != nil {
		select {
		case p.flushNotify <- struct{}{}:
		default:
		}
		return
	}
	// 无后台协程（如单测裸构造）时同步写盘兜底
	syncFlushPipelineLocked(p)
}

// Silences 暴露静默存储供 REST API 使用
func (p *AlertPipeline) Silences() *SilenceStore {
	return p.silences
}

// SetOnNewFiring 注册「首次实际通知」钩子（P2 自动分诊）；回调在锁内同步调用，必须非阻塞
func (p *AlertPipeline) SetOnNewFiring(fn func(template.Alert)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onNewFiring = fn
}

// ExpireRepeatWindows 让所有告警的重复间隔立即到期，下一次到达时重新发送。
// PulseHub 接管期间告警只记状态不发送，进入降级恢复直发时调用；
// 保留 notified 标记，因此不会再次触发首次通知钩子（AI 分诊），恢复时仍会发送 resolved。
func (p *AlertPipeline) ExpireRepeatWindows() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.states {
		s.lastNotified = time.Time{}
	}
	p.persistStatesLocked()
}

// SetOnResolved 注册「恢复」钩子（P2 分诊报告标记已恢复）；回调在锁外同步调用，必须非阻塞
func (p *AlertPipeline) SetOnResolved(fn func(template.Alert)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onResolved = fn
}

// SetOnUnnotifiedResolved 注册「未通知告警恢复」钩子（例如静默期间手动分析生成的待批自愈卡片随告警恢复自动失效）；不产生任何外部群通知
func (p *AlertPipeline) SetOnUnnotifiedResolved(fn func(template.Alert)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onUnnotifiedResolved = fn
}

// compileInhibitRules 编译内置分级抑制规则与用户自定义抑制规则。
func compileInhibitRules(cfgRules []config.InhibitRuleConfig) ([]*inhibitRule, error) {
	combined := make([]config.InhibitRuleConfig, 0, len(defaultBuiltinInhibitRules)+len(cfgRules))
	combined = append(combined, defaultBuiltinInhibitRules...)
	combined = append(combined, cfgRules...)

	rules := make([]*inhibitRule, 0, len(combined))
	for i, rc := range combined {
		src, err := ParseMatchers(rc.SourceMatchers)
		if err != nil {
			return nil, fmt.Errorf("抑制规则 #%d source_matchers 无效: %w", i+1, err)
		}
		tgt, err := ParseMatchers(rc.TargetMatchers)
		if err != nil {
			return nil, fmt.Errorf("抑制规则 #%d target_matchers 无效: %w", i+1, err)
		}
		rules = append(rules, &inhibitRule{source: src, target: tgt, equal: rc.Equal})
	}
	return rules, nil
}

// fingerprint 计算标签集指纹（与标签顺序无关）
func fingerprint(labels template.KV) uint64 {
	names := make([]string, 0, len(labels))
	for name := range labels {
		names = append(names, name)
	}
	sort.Strings(names)
	h := fnv.New64a()
	for _, name := range names {
		h.Write([]byte(name))
		h.Write([]byte{0xff})
		h.Write([]byte(labels[name]))
		h.Write([]byte{0xff})
	}
	return h.Sum64()
}

// runtimeInjectedLabels 进管道前由本进程注入的标签（如 wecom_handler 注入的 project）。
// 注入受外部缓存成败影响，firing/resolved 两次推送间可能变化，一律不参与告警键计算。
var runtimeInjectedLabels = map[string]struct{}{"project": {}}

// alertKey 告警状态键：AM 推送自带 fingerprint（firing/resolved 必然一致）时优先使用；
// 内部周期评估源（nginx/traffic）无 AM 指纹，退回剔除运行时注入标签后的 labels 哈希。
func alertKey(a template.Alert) string {
	if a.Fingerprint != "" {
		return "am:" + a.Fingerprint
	}
	labels := make(template.KV, len(a.Labels))
	for k, v := range a.Labels {
		if _, injected := runtimeInjectedLabels[k]; injected {
			continue
		}
		labels[k] = v
	}
	return fmt.Sprintf("lh:%016x", fingerprint(labels))
}

// Process 处理 push 型告警源（如 Alertmanager webhook 转发）：
// 输入含 firing 与 resolved，返回应实际发送的告警列表。
func (p *AlertPipeline) Process(alerts []template.Alert) []template.Alert {
	var hooksToFire []template.Alert
	var hooksToResolve []resolvedHookEvent
	var out []template.Alert

	p.mu.Lock()
	now := time.Now()
	var firing []template.Alert
	for _, a := range alerts {
		if a.Status == "resolved" {
			if resolved, ok := p.resolveLocked(a, now, &hooksToResolve); ok {
				out = append(out, resolved)
			}
			continue
		}
		firing = append(firing, a)
	}
	out = append(out, p.processFiringLocked(firing, now, &hooksToFire)...)
	p.persistStatesLocked()
	p.mu.Unlock()

	p.dispatchHooks(hooksToFire, hooksToResolve)
	return out
}

// ProcessCycle 处理周期评估型告警源（nginx、traffic）：
// firing 为本轮评估出的全部异常；上一轮存在而本轮消失的指纹自动生成 resolved。
// 若曾通知过的低级别告警（如 P3/P2）因故障恶化升级为同目标更高级别告警（如 P1/P2）而被高阶规则抑制，
// 挂起其恢复结算，严禁在故障升级期间误发「告警已恢复」绿灯通知。
func (p *AlertPipeline) ProcessCycle(source string, firing []template.Alert) []template.Alert {
	var hooksToFire []template.Alert
	var hooksToResolve []resolvedHookEvent
	var out []template.Alert

	p.mu.Lock()
	now := time.Now()
	current := make(map[string]struct{}, len(firing))
	firingSourceLabels := make([]template.KV, 0, len(firing))
	for _, a := range firing {
		current[alertKey(a)] = struct{}{}
		if !p.silences.IsAlertSilenced(a.Labels, a.Annotations, now) {
			firingSourceLabels = append(firingSourceLabels, a.Labels)
		}
	}

	for fp := range p.cycleSets[source] {
		if _, still := current[fp]; still {
			continue
		}
		state, ok := p.states[fp]
		if !ok {
			continue
		}
		if state.notified && p.inhibitedLocked(state.alert.Labels, firingSourceLabels) {
			current[fp] = struct{}{}
			continue
		}
		resolvedAlert := state.alert
		resolvedAlert.Status = "resolved"
		resolvedAlert.EndsAt = now
		if resolved, ok := p.resolveLocked(resolvedAlert, now, &hooksToResolve); ok {
			out = append(out, resolved)
		}
	}

	out = append(out, p.processFiringLocked(firing, now, &hooksToFire)...)
	p.cycleSets[source] = current
	p.persistStatesLocked()
	p.mu.Unlock()

	p.dispatchHooks(hooksToFire, hooksToResolve)
	return out
}

// resolveLocked 处理一条 resolved 告警：凡曾实际发送过 firing（state.notified=true）的告警恢复时均产出恢复通知
func (p *AlertPipeline) resolveLocked(a template.Alert, now time.Time, hooks *[]resolvedHookEvent) (template.Alert, bool) {
	return p.resolveKeyLocked(alertKey(a), a, now, hooks)
}

// resolveKeyLocked 按键处理恢复：状态总是删除；仅曾实际通知过 firing 的告警产出 resolved 通知。
// AM 通知重试直接读取 recentlyResolved，不重新占用活动状态，也不重复触发恢复钩子。
// 注意：若告警在 firing 通知发出后才被人工添加临时静默（用于压制持续期间的重复提醒），
// 恢复时仍正常发出 resolved 通知以实现群消息闭环；而自始至终处于静默/抑制中的告警因 state.notified=false 不会发送外部 resolved 通知，
// 但仍会通过 resolvedHookEvent{notified: false} 通知内部钩子（如将手动分析关联的待批自愈动作置为 expired）。
func (p *AlertPipeline) resolveKeyLocked(key string, a template.Alert, now time.Time, hooks *[]resolvedHookEvent) (template.Alert, bool) {
	state, ok := p.states[key]
	delete(p.states, key)
	if !ok {
		retry, pending := p.recentlyResolved[key]
		if !pending || !retry.pendingRetry {
			return template.Alert{}, false
		}
		if resolvedRetryExpired(retry, now) {
			delete(p.recentlyResolved, key)
			return template.Alert{}, false
		}
		retry.lastNotified = now
		a = retry.alert
		a.Status = "resolved"
		return a, true
	}
	delete(p.recentlyResolved, key)
	if len(a.Labels) == 0 {
		a.Labels = state.alert.Labels
	}
	if len(a.Annotations) == 0 {
		a.Annotations = state.alert.Annotations
	}
	a.Status = "resolved"
	a.StartsAt = state.firstSeen
	if a.EndsAt.IsZero() {
		a.EndsAt = now
	}
	if hooks != nil {
		*hooks = append(*hooks, resolvedHookEvent{alert: a, notified: state.notified})
	}
	if !state.notified {
		return template.Alert{}, false
	}
	if p.recentlyResolved == nil {
		p.recentlyResolved = make(map[string]*alertState)
	}
	retryingResolved := state.pendingRetry && state.alert.Status == "resolved"
	resolvedState := &alertState{
		alert:             a,
		firstSeen:         state.firstSeen,
		lastNotified:      now,
		notified:          state.notified,
		pendingRetry:      retryingResolved,
		deliveredChannels: make(map[string]time.Time),
	}
	// 仅 resolved 部分失败后的重试继承已送达渠道；普通 firing 周期的送达记录
	// 不属于本次恢复通知，不能据此跳过首次 resolved 投递。
	if retryingResolved {
		resolvedState.deliveredChannels = cloneDelivered(state.deliveredChannels)
	}
	p.cacheResolvedStateLocked(key, resolvedState)
	return a, true
}

// processFiringLocked 对 firing 告警执行 静默→抑制→状态机 过滤
func (p *AlertPipeline) processFiringLocked(firing []template.Alert, now time.Time, hooks *[]template.Alert) []template.Alert {
	// 抑制的 source 集合 = 已跟踪的非静默 firing 状态 + 本批非静默新告警
	// （已被静默的告警自身不通知，不应再作为抑制源暗中压制其他未静默告警）
	sourceLabels := make([]template.KV, 0, len(p.states)+len(firing))
	for _, s := range p.states {
		if !p.silences.IsAlertSilenced(s.alert.Labels, s.alert.Annotations, now) {
			sourceLabels = append(sourceLabels, s.alert.Labels)
		}
	}
	for _, a := range firing {
		if !p.silences.IsAlertSilenced(a.Labels, a.Annotations, now) {
			sourceLabels = append(sourceLabels, a.Labels)
		}
	}

	var out []template.Alert
	for _, a := range firing {
		key := alertKey(a)
		delete(p.recentlyResolved, key)
		state, exists := p.states[key]
		if !exists {
			state = &alertState{alert: a, firstSeen: now}
			if !a.StartsAt.IsZero() {
				state.firstSeen = a.StartsAt
			}
			p.states[key] = state
		}
		state.alert = a
		state.missingSince = time.Time{}

		if p.silences.IsAlertSilenced(a.Labels, a.Annotations, now) {
			continue
		}
		if p.inhibitedLocked(a.Labels, sourceLabels) {
			continue
		}

		// 检查 repeatInterval：若标记 pendingRetry（即上一批存在渠道发送失败需重试），放行重试
		if state.notified && !state.pendingRetry && now.Sub(state.lastNotified) < p.repeatInterval {
			continue
		}

		// 周期到期正常重发时，重置已送达渠道记录与重试标记
		if now.Sub(state.lastNotified) >= p.repeatInterval {
			state.deliveredChannels = make(map[string]time.Time)
			state.pendingRetry = false
		}

		state.prevNotified = state.notified
		state.prevLastNotified = state.lastNotified
		state.prevDelivered = cloneDelivered(state.deliveredChannels)
		state.hasPrev = true

		a.StartsAt = state.firstSeen
		firstNotify := !state.notified
		state.notified = true
		state.lastNotified = now
		out = append(out, a)
		if firstNotify && hooks != nil {
			*hooks = append(*hooks, a)
		}
	}
	return out
}

// dispatchHooks 在 p.mu 锁外派发首次通知与恢复回调，消除锁嵌套与 I/O 阻塞
func (p *AlertPipeline) dispatchHooks(firings []template.Alert, resolved []resolvedHookEvent) {
	if len(firings) == 0 && len(resolved) == 0 {
		return
	}
	p.mu.Lock()
	onNew := p.onNewFiring
	onRes := p.onResolved
	onUnnotifiedRes := p.onUnnotifiedResolved
	p.mu.Unlock()

	for _, a := range firings {
		if onNew != nil {
			onNew(a)
		}
	}
	for _, ev := range resolved {
		if ev.notified {
			if onRes != nil {
				onRes(ev.alert)
			}
		} else if onUnnotifiedRes != nil {
			onUnnotifiedRes(ev.alert)
		}
	}
}

// IsChannelDelivered 判断指定告警在当前周期是否已成功投递到指定渠道标识
func (p *AlertPipeline) IsChannelDelivered(key, channel string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.states[key]; ok && s.deliveredChannels != nil {
		if _, delivered := s.deliveredChannels[channel]; delivered {
			return true
		}
	}
	if s, ok := p.recentlyResolved[key]; ok && s.deliveredChannels != nil {
		if _, delivered := s.deliveredChannels[channel]; delivered {
			return true
		}
	}
	return false
}

// RecordDeliverySuccess 当某批次全部渠道发送成功时更新送达状态
func (p *AlertPipeline) RecordDeliverySuccess(alerts []template.Alert, channels []string) {
	if len(alerts) == 0 || len(channels) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	changed := false
	for _, a := range alerts {
		key := alertKey(a)
		if a.Status == "resolved" {
			if state, exists := p.states[key]; exists && state.alert.Status == "resolved" {
				delete(p.states, key)
				changed = true
			}
			if s, ok := p.recentlyResolved[key]; ok {
				if s.deliveredChannels == nil {
					s.deliveredChannels = make(map[string]time.Time)
				}
				for _, ch := range channels {
					s.deliveredChannels[ch] = now
				}
				delete(p.recentlyResolved, key)
				changed = true
			}
			continue
		}
		if s, exists := p.states[key]; exists {
			if s.deliveredChannels == nil {
				s.deliveredChannels = make(map[string]time.Time)
			}
			for _, ch := range channels {
				s.deliveredChannels[ch] = now
			}
			s.pendingRetry = false
			changed = true
		}
	}
	if changed {
		p.persistStatesLocked()
	}
}

// RecordPartialDelivery 当某批次告警部分渠道发送成功、部分失败时更新状态：
// 记录已成功渠道并标记 pendingRetry=true，确保 Alertmanager 重试时放行且不重复骚扰已成功渠道
func (p *AlertPipeline) RecordPartialDelivery(source string, alerts []template.Alert, succeededChannels []string, failedChannels []string) {
	if len(alerts) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	changed := false
	for _, a := range alerts {
		key := alertKey(a)
		if a.Status == "resolved" {
			if source == "" {
				if p.deferResolvedRetryLocked(key, a, succeededChannels) {
					changed = true
				}
				continue
			}
			st, exists := p.states[key]
			if !exists {
				if old, ok := p.recentlyResolved[key]; ok {
					st = old
					delete(p.recentlyResolved, key)
				} else {
					st = &alertState{
						alert:        a,
						firstSeen:    a.StartsAt,
						lastNotified: a.EndsAt,
						notified:     true,
					}
				}
				p.states[key] = st
			}
			if st.deliveredChannels == nil {
				st.deliveredChannels = make(map[string]time.Time)
			}
			for _, ch := range succeededChannels {
				st.deliveredChannels[ch] = now
			}
			st.pendingRetry = true
			if p.cycleSets[source] == nil {
				p.cycleSets[source] = make(map[string]struct{})
			}
			p.cycleSets[source][key] = struct{}{}
			changed = true
			continue
		}

		if s, exists := p.states[key]; exists {
			if s.deliveredChannels == nil {
				s.deliveredChannels = make(map[string]time.Time)
			}
			for _, ch := range succeededChannels {
				s.deliveredChannels[ch] = now
			}
			s.pendingRetry = true
			changed = true
		}
	}
	if changed {
		p.persistStatesLocked()
	}
}

// SilencedByInfo 命中当前告警的静默规则摘要（供告警中心内联展示）
type SilencedByInfo struct {
	ID        string    `json:"id"`
	CreatedBy string    `json:"created_by"`
	Comment   string    `json:"comment"`
	EndsAt    time.Time `json:"ends_at"`
}

// ActiveAlertView 当前 firing 告警的只读视图（供告警中心 API 使用）
type ActiveAlertView struct {
	Fingerprint  string          `json:"fingerprint"`
	Labels       template.KV     `json:"labels"`
	Annotations  template.KV     `json:"annotations"`
	Status       string          `json:"status"` // firing / silenced / inhibited
	StartsAt     time.Time       `json:"starts_at"`
	LastNotified time.Time       `json:"last_notified"`
	Notified     bool            `json:"notified"`
	SilencedBy   *SilencedByInfo `json:"silenced_by,omitempty"`
	InhibitedBy  []string        `json:"inhibited_by,omitempty"`
}

// severityRank 严重度排序权重（critical 最前，未知严重度最后）
func severityRank(sev string) int {
	switch sev {
	case "critical":
		return 0
	case "warning":
		return 1
	case "info":
		return 2
	}
	return 3
}

// ActiveAlerts 导出当前全部 firing 告警状态（按严重度、开始时间排序）
func (p *AlertPipeline) ActiveAlerts() []ActiveAlertView {
	refreshPipelineFromHAIfFollower(p)
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	sourceLabels := make([]template.KV, 0, len(p.states))
	for _, s := range p.states {
		if !p.silences.IsAlertSilenced(s.alert.Labels, s.alert.Annotations, now) {
			sourceLabels = append(sourceLabels, s.alert.Labels)
		}
	}

	out := make([]ActiveAlertView, 0, len(p.states))
	for key, s := range p.states {
		if s.alert.Status == "resolved" {
			continue
		}
		status := "firing"
		var silencedBy *SilencedByInfo
		var inhibitedBy []string
		if sil := p.silences.MatchAlert(s.alert.Labels, s.alert.Annotations, now); sil != nil {
			status = "silenced"
			silencedBy = &SilencedByInfo{
				ID:        sil.ID,
				CreatedBy: sil.CreatedBy,
				Comment:   sil.Comment,
				EndsAt:    sil.EndsAt,
			}
		} else if srcs := p.inhibitingSourcesLocked(s.alert.Labels, sourceLabels); len(srcs) > 0 {
			status = "inhibited"
			inhibitedBy = srcs
		}
		out = append(out, ActiveAlertView{
			Fingerprint:  key,
			Labels:       s.alert.Labels,
			Annotations:  s.alert.Annotations,
			Status:       status,
			StartsAt:     s.firstSeen,
			LastNotified: s.lastNotified,
			Notified:     s.notified,
			SilencedBy:   silencedBy,
			InhibitedBy:  inhibitedBy,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := severityRank(out[i].Labels["severity"]), severityRank(out[j].Labels["severity"])
		if ri != rj {
			return ri < rj
		}
		return out[i].StartsAt.After(out[j].StartsAt)
	})
	return out
}

// SplitAlertsByStatus 将管道输出按状态拆分（渠道格式化函数按整批 Status 渲染，混批会错渲染）
func SplitAlertsByStatus(alerts []template.Alert) (firing, resolved []template.Alert) {
	for _, a := range alerts {
		if a.Status == "resolved" {
			resolved = append(resolved, a)
		} else {
			firing = append(firing, a)
		}
	}
	return firing, resolved
}

// inhibitingSourcesLocked 返回抑制目标告警的所有源告警名称列表（源不能是它自身）
func (p *AlertPipeline) inhibitingSourcesLocked(target template.KV, sources []template.KV) []string {
	targetFp := fingerprint(target)
	var matched []string
	seen := make(map[string]struct{})
	for _, rule := range p.inhibitRules {
		if !matchAll(rule.target, target) {
			continue
		}
		for _, src := range sources {
			if fingerprint(src) == targetFp {
				continue
			}
			if !matchAll(rule.source, src) {
				continue
			}
			equalOK := true
			for _, name := range rule.equal {
				if src[name] != target[name] {
					equalOK = false
					break
				}
			}
			if equalOK {
				name := src["alertname"]
				if name == "" {
					name = "critical"
				}
				if _, exists := seen[name]; !exists {
					seen[name] = struct{}{}
					matched = append(matched, name)
				}
			}
		}
	}
	return matched
}

// inhibitedLocked 判断目标告警是否被任一抑制规则命中（源不能是它自身）
func (p *AlertPipeline) inhibitedLocked(target template.KV, sources []template.KV) bool {
	return len(p.inhibitingSourcesLocked(target, sources)) > 0
}

// ResolveByKey 手动恢复一条触发中告警：删除状态并触发恢复钩子，不产生渠道通知。
// 返回告警是否存在（用于 API 层 404）。支持容错传入无 am: 前缀的原生指纹。
func (p *AlertPipeline) ResolveByKey(key string) bool {
	var hooksToResolve []resolvedHookEvent
	refreshPipelineFromHAIfFollower(p)

	p.mu.Lock()
	state, ok := p.states[key]
	if !ok && !strings.HasPrefix(key, "am:") && !strings.HasPrefix(key, "lh:") {
		if st, found := p.states["am:"+key]; found {
			state = st
			key = "am:" + key
			ok = true
		}
	}
	if !ok {
		p.mu.Unlock()
		return false
	}
	a := state.alert
	a.Status = "resolved"
	p.resolveKeyLocked(key, a, time.Now(), &hooksToResolve)
	p.persistStatesLocked()
	p.mu.Unlock()

	notifyFollowerResolveIfNeeded([]string{key})
	p.dispatchHooks(nil, hooksToResolve)
	return true
}

// ResolveByKeys 批量手动恢复触发中告警：删除状态并触发恢复钩子，返回 (恢复成功数, 未找到数)
func (p *AlertPipeline) ResolveByKeys(keys []string) (int, int) {
	if len(keys) == 0 {
		return 0, 0
	}
	refreshPipelineFromHAIfFollower(p)
	var hooksToResolve []resolvedHookEvent
	resolvedKeys := make([]string, 0, len(keys))
	notFound := 0

	p.mu.Lock()
	now := time.Now()
	seen := make(map[string]struct{}, len(keys))
	for _, rawKey := range keys {
		normKey := rawKey
		if !strings.HasPrefix(normKey, "am:") && !strings.HasPrefix(normKey, "lh:") {
			normKey = "am:" + normKey
		}
		if _, already := seen[normKey]; already {
			continue
		}
		seen[normKey] = struct{}{}

		key := normKey
		state, ok := p.states[key]
		if !ok {
			if st, found := p.states[rawKey]; found {
				state = st
				key = rawKey
				ok = true
			}
		}
		if !ok {
			notFound++
			continue
		}
		a := state.alert
		a.Status = "resolved"
		p.resolveKeyLocked(key, a, now, &hooksToResolve)
		resolvedKeys = append(resolvedKeys, key)
	}
	if len(resolvedKeys) > 0 {
		p.persistStatesLocked()
	}
	p.mu.Unlock()

	notifyFollowerResolveIfNeeded(resolvedKeys)
	p.dispatchHooks(nil, hooksToResolve)
	return len(resolvedKeys), notFound
}

// SeedAMAlerts 将 Alertmanager 侧已处于 active 的存量告警预热到本地状态表（仅补齐本地缺失项）：
// 用于 KubeZhiwei Pod 重建/首次启动后立刻恢复告警中心视图，并确保这些存量告警随后恢复时能正常发送 resolved 通知。
// 预热不会触发重复的 firing 通知或 AI 分诊。
func (p *AlertPipeline) SeedAMAlerts(alerts []template.Alert, now time.Time) int {
	if len(alerts) == 0 {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	seeded := 0
	changed := false
	for _, a := range alerts {
		if a.Fingerprint == "" {
			continue
		}
		key := "am:" + a.Fingerprint
		if _, pending := p.recentlyResolved[key]; pending {
			delete(p.recentlyResolved, key)
			changed = true
		}
		if _, exists := p.states[key]; exists {
			continue
		}
		firstSeen := a.StartsAt
		if firstSeen.IsZero() {
			firstSeen = now
		}
		a.Status = "firing"
		notified := !p.silences.IsAlertSilenced(a.Labels, a.Annotations, now)
		p.states[key] = &alertState{
			alert:        a,
			firstSeen:    firstSeen,
			lastNotified: now,
			notified:     notified,
		}
		seeded++
		changed = true
	}
	if changed {
		p.persistStatesLocked()
	}
	return seeded
}

// ReconcileAMWithGrace 与 Alertmanager 的 active 告警集带宽限期对账：
//   - 若本地 am: 告警仍在 amFPs 中，清零 missingSince；
//   - 若不在 amFPs 中且 grace > 0，首次记录 missingSince=now，宽限期内不删除，让 AM 原生 resolved webhook 优先送达；
//   - 超过 grace 仍未收到 webhook（推送丢失或 AM 未开 send_resolved）时，合成 resolved 并返回需补发通知的告警列表；
//   - 此前投递失败的恢复通知按独立节奏重试，不重新进入活动告警状态，也不重复触发恢复钩子。
func (p *AlertPipeline) ReconcileAMWithGrace(amFPs map[string]struct{}, now time.Time, grace time.Duration) []template.Alert {
	var hooksToResolve []resolvedHookEvent
	var resolved []template.Alert

	p.mu.Lock()
	changed := false
	for key, s := range p.states {
		fp, ok := strings.CutPrefix(key, "am:")
		if !ok {
			continue
		}
		if _, alive := amFPs[fp]; alive {
			if !s.missingSince.IsZero() {
				s.missingSince = time.Time{}
				changed = true
			}
			continue
		}
		if grace > 0 {
			if s.missingSince.IsZero() {
				s.missingSince = now
				changed = true
				continue
			}
			if now.Sub(s.missingSince) < grace {
				continue
			}
		}
		a := s.alert
		a.Status = "resolved"
		a.EndsAt = now
		if r, ok := p.resolveKeyLocked(key, a, now, &hooksToResolve); ok {
			resolved = append(resolved, r)
		}
		changed = true
	}

	retries, retriesChanged := p.pendingResolvedRetriesLocked(now)
	resolved = append(resolved, retries...)
	if retriesChanged {
		changed = true
	}
	if changed {
		p.persistStatesLocked()
	}
	p.mu.Unlock()

	p.dispatchHooks(nil, hooksToResolve)
	return resolved
}

// ReconcileAM 立即与 Alertmanager 的 active 告警集对账（无宽限期，返回清理条数；供单测或强制同步使用）
func (p *AlertPipeline) ReconcileAM(amFPs map[string]struct{}, now time.Time) int {
	var hooksToResolve []resolvedHookEvent

	p.mu.Lock()
	removed := 0
	for key, s := range p.states {
		fp, ok := strings.CutPrefix(key, "am:")
		if !ok {
			continue
		}
		if _, alive := amFPs[fp]; alive {
			s.missingSince = time.Time{}
			continue
		}
		a := s.alert
		a.Status = "resolved"
		a.EndsAt = now
		p.resolveKeyLocked(key, a, now, &hooksToResolve)
		removed++
	}
	if removed > 0 {
		p.persistStatesLocked()
	}
	p.mu.Unlock()

	p.dispatchHooks(nil, hooksToResolve)
	return removed
}
