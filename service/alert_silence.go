package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// LabelMatcher 单个标签匹配器，语义与 Alertmanager 一致：
// IsEqual=true 表示 = / =~，false 表示 != / !~；IsRegex 区分精确与正则。
type LabelMatcher struct {
	Name    string `json:"name" yaml:"name"`
	Value   string `json:"value" yaml:"value"`
	IsRegex bool   `json:"is_regex" yaml:"is_regex"`
	IsEqual bool   `json:"is_equal" yaml:"is_equal"`

	re *regexp.Regexp
}

// Init 编译正则（正则匹配器使用前必须调用）
func (m *LabelMatcher) Init() error {
	if m.Name == "" {
		return fmt.Errorf("匹配器标签名不能为空")
	}
	if m.IsRegex {
		// 与 Alertmanager 一致：正则做全串锚定
		re, err := regexp.Compile("^(?:" + m.Value + ")$")
		if err != nil {
			return fmt.Errorf("匹配器 %s 的正则 %q 编译失败: %w", m.Name, m.Value, err)
		}
		m.re = re
	}
	return nil
}

// Matches 判断标签集是否满足该匹配器（标签缺失按空串处理）
func (m *LabelMatcher) Matches(labels map[string]string) bool {
	v := labels[m.Name]
	var matched bool
	if m.IsRegex {
		matched = m.re.MatchString(v)
	} else {
		matched = v == m.Value
	}
	return matched == m.IsEqual
}

// ParseMatcher 解析 "name=value"、"name!=value"、"name=~regex"、"name!~regex" 形式的匹配器
func ParseMatcher(s string) (*LabelMatcher, error) {
	var m *LabelMatcher
	for _, op := range []struct {
		token   string
		isRegex bool
		isEqual bool
	}{
		{"=~", true, true},
		{"!~", true, false},
		{"!=", false, false},
		{"=", false, true},
	} {
		if idx := strings.Index(s, op.token); idx > 0 {
			m = &LabelMatcher{
				Name:    strings.TrimSpace(s[:idx]),
				Value:   strings.TrimSpace(s[idx+len(op.token):]),
				IsRegex: op.isRegex,
				IsEqual: op.isEqual,
			}
			break
		}
	}
	if m == nil {
		return nil, fmt.Errorf("无法解析匹配器 %q，支持 =、!=、=~、!~", s)
	}
	if err := m.Init(); err != nil {
		return nil, err
	}
	return m, nil
}

// ParseMatchers 批量解析匹配器表达式
func ParseMatchers(exprs []string) ([]*LabelMatcher, error) {
	matchers := make([]*LabelMatcher, 0, len(exprs))
	for _, e := range exprs {
		m, err := ParseMatcher(e)
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, m)
	}
	return matchers, nil
}

// matchAll 判断标签集是否满足全部匹配器（AND 语义；空匹配器列表视为不匹配，防止误伤全部告警）
func matchAll(matchers []*LabelMatcher, labels map[string]string) bool {
	if len(matchers) == 0 {
		return false
	}
	for _, m := range matchers {
		if !m.Matches(labels) {
			return false
		}
	}
	return true
}

// Silence 一条静默规则
type Silence struct {
	ID        string          `json:"id"`
	Matchers  []*LabelMatcher `json:"matchers"`
	StartsAt  time.Time       `json:"starts_at"`
	EndsAt    time.Time       `json:"ends_at"`
	CreatedBy string          `json:"created_by"`
	Comment   string          `json:"comment"`
	CreatedAt time.Time       `json:"created_at"`
	target    *silenceServiceTarget
}

// Active 判断静默在指定时刻是否生效
func (s *Silence) Active(now time.Time) bool {
	return !now.Before(s.StartsAt) && now.Before(s.EndsAt)
}

// SilenceStore 静默规则存储：内存匹配 + JSON 文件持久化
type SilenceStore struct {
	mu       sync.RWMutex
	silences map[string]*Silence
	filePath string
}

var (
	silenceStoresMu sync.RWMutex
	silenceStores   = make(map[*SilenceStore]struct{})
)

func registerSilenceStore(st *SilenceStore) {
	if st == nil {
		return
	}
	silenceStoresMu.Lock()
	silenceStores[st] = struct{}{}
	silenceStoresMu.Unlock()
}

// UnregisterHA 注销静默存储实例（供测试清理使用）
func (s *SilenceStore) UnregisterHA() {
	if s == nil {
		return
	}
	silenceStoresMu.Lock()
	delete(silenceStores, s)
	silenceStoresMu.Unlock()
}

// ReloadAllSilenceStoresFromHA 从 MySQL 重载全部已注册的静默规则缓存
func ReloadAllSilenceStoresFromHA() error {
	silenceStoresMu.RLock()
	targets := make([]*SilenceStore, 0, len(silenceStores))
	for st := range silenceStores {
		targets = append(targets, st)
	}
	silenceStoresMu.RUnlock()
	if AlertPipe != nil && AlertPipe.silences != nil {
		seen := false
		for _, st := range targets {
			if st == AlertPipe.silences {
				seen = true
				break
			}
		}
		if !seen {
			targets = append(targets, AlertPipe.silences)
		}
	}
	var firstErr error
	for _, st := range targets {
		if err := st.ReloadFromHA(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func silenceRecordToModel(rec store.AlertSilenceRecord) (*Silence, bool) {
	matchers := make([]*LabelMatcher, 0, len(rec.Matchers))
	for _, rm := range rec.Matchers {
		m := &LabelMatcher{
			Name:    rm.Name,
			Value:   rm.Value,
			IsRegex: rm.IsRegex,
			IsEqual: rm.IsEqual,
		}
		matchers = append(matchers, m)
	}
	sil := &Silence{
		ID:        rec.ID,
		Matchers:  matchers,
		StartsAt:  rec.StartsAt,
		EndsAt:    rec.EndsAt,
		CreatedBy: rec.CreatedBy,
		Comment:   rec.Comment,
		CreatedAt: rec.CreatedAt,
	}
	if err := sil.InitMatchers(); err != nil {
		return nil, false
	}
	return sil, true
}

func silenceModelToRecord(sil *Silence) *store.AlertSilenceRecord {
	matchers := make([]store.AlertLabelMatcher, 0, len(sil.Matchers))
	for _, m := range sil.Matchers {
		if m == nil {
			continue
		}
		matchers = append(matchers, store.AlertLabelMatcher{
			Name:    m.Name,
			Value:   m.Value,
			IsRegex: m.IsRegex,
			IsEqual: m.IsEqual,
		})
	}
	return &store.AlertSilenceRecord{
		ID:        sil.ID,
		Matchers:  matchers,
		StartsAt:  sil.StartsAt,
		EndsAt:    sil.EndsAt,
		CreatedBy: sil.CreatedBy,
		Comment:   sil.Comment,
		CreatedAt: sil.CreatedAt,
	}
}

// ReloadFromHA 从 MySQL 重载全部静默规则到内存缓存
func (s *SilenceStore) ReloadFromHA() error {
	if s == nil {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recs, err := rt.Alerts.ListSilences(ctx)
	if err != nil {
		return err
	}
	next := make(map[string]*Silence, len(recs))
	for _, rec := range recs {
		if sil, ok := silenceRecordToModel(rec); ok {
			next[sil.ID] = sil
		}
	}
	s.mu.Lock()
	s.silences = next
	s.mu.Unlock()
	return nil
}

// NewSilenceStore 创建静默存储并加载持久化状态（HA 模式读取 MySQL，非 HA 读取 ConfigMap/本地文件）
func NewSilenceStore(filePath string) (*SilenceStore, error) {
	st := &SilenceStore{
		silences: make(map[string]*Silence),
		filePath: filePath,
	}
	registerSilenceStore(st)
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		if err := st.ReloadFromHA(); err != nil {
			return nil, fmt.Errorf("从数据库加载静默规则失败: %w", err)
		}
		st.GC(24 * time.Hour)
		go func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				st.GC(24 * time.Hour)
			}
		}()
		return st, nil
	}
	var data []byte
	var fromCM bool
	if cmData, ok := readRuntimeStateFromConfigMap(nil, RuntimeStateKeySilences); ok {
		data = cmData
		fromCM = true
	} else {
		var err error
		data, err = os.ReadFile(filePath)
		if err != nil {
			if os.IsNotExist(err) {
				return st, nil
			}
			return nil, fmt.Errorf("读取静默持久化文件失败: %w", err)
		}
	}
	var list []*Silence
	if err := json.Unmarshal(data, &list); err != nil {
		if fromCM {
			// ConfigMap 损坏时回退本地文件
			if fdata, ferr := os.ReadFile(filePath); ferr == nil {
				if jerr := json.Unmarshal(fdata, &list); jerr != nil {
					return nil, fmt.Errorf("解析静默持久化文件失败: %w", jerr)
				}
			} else {
				return st, nil
			}
		} else {
			return nil, fmt.Errorf("解析静默持久化文件失败: %w", err)
		}
	}
	for _, s := range list {
		if s != nil && s.InitMatchers() == nil {
			st.silences[s.ID] = s
		}
	}
	if !fromCM && len(data) > 0 {
		_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeySilences, data)
	}
	st.GC(24 * time.Hour)
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			st.GC(24 * time.Hour)
		}
	}()
	return st, nil
}

// List 返回全部静默（含已过期，由调用方按需过滤），按创建时间倒序
func (s *SilenceStore) List() []*Silence {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]*Silence, 0, len(s.silences))
	for _, sil := range s.silences {
		list = append(list, sil)
	}
	return list
}

// Add 新增静默（校验匹配器与时间窗），返回生成的 ID
func (s *SilenceStore) Add(sil *Silence) (string, error) {
	if err := sil.InitMatchers(); err != nil {
		return "", err
	}
	now := time.Now()
	if sil.StartsAt.IsZero() {
		sil.StartsAt = now
	}
	if !sil.EndsAt.After(sil.StartsAt) {
		return "", fmt.Errorf("静默结束时间必须晚于开始时间")
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成静默 ID 失败: %w", err)
	}
	sil.ID = hex.EncodeToString(buf)
	sil.CreatedAt = now

	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := rt.Alerts.UpsertSilence(ctx, silenceModelToRecord(sil))
		cancel()
		if err != nil {
			return "", fmt.Errorf("保存静默规则到数据库失败: %w", err)
		}
		s.mu.Lock()
		s.silences[sil.ID] = sil
		s.mu.Unlock()
		publishHAInvalidate("silences")
		return sil.ID, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.silences[sil.ID] = sil
	if err := s.persistLocked(); err != nil {
		delete(s.silences, sil.ID)
		return "", err
	}
	return sil.ID, nil
}

// Get 根据 ID 获取单条静默（副本）
func (s *SilenceStore) Get(id string) (*Silence, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sil, ok := s.silences[id]
	if !ok {
		return nil, false
	}
	cp := *sil
	return &cp, true
}

// Update 更新已有静默（支持修改匹配器、起止时间窗、备注等）
func (s *SilenceStore) Update(sil *Silence) error {
	if sil.ID == "" {
		return fmt.Errorf("静默 ID 不能为空")
	}
	if err := sil.InitMatchers(); err != nil {
		return err
	}

	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		_ = s.ReloadFromHA()
	}

	s.mu.Lock()
	existing, ok := s.silences[sil.ID]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("静默 %s 不存在", sil.ID)
	}
	if sil.CreatedAt.IsZero() {
		sil.CreatedAt = existing.CreatedAt
	}
	if sil.StartsAt.IsZero() {
		sil.StartsAt = existing.StartsAt
	}
	if sil.EndsAt.IsZero() {
		sil.EndsAt = existing.EndsAt
	}
	if sil.CreatedBy == "" {
		sil.CreatedBy = existing.CreatedBy
	}
	if sil.Comment == "" {
		sil.Comment = existing.Comment
	}
	if !sil.EndsAt.After(sil.StartsAt) {
		s.mu.Unlock()
		return fmt.Errorf("静默结束时间必须晚于开始时间")
	}
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := rt.Alerts.UpsertSilence(ctx, silenceModelToRecord(sil))
		cancel()
		if err != nil {
			return fmt.Errorf("更新数据库静默规则失败: %w", err)
		}
		s.mu.Lock()
		s.silences[sil.ID] = sil
		s.mu.Unlock()
		publishHAInvalidate("silences")
		return nil
	}

	s.silences[sil.ID] = sil
	err := s.persistLocked()
	if err != nil {
		s.silences[sil.ID] = existing
	}
	s.mu.Unlock()
	return err
}

// GC 定时清理过期超过 maxAge 的历史静默并返回清理条数
func (s *SilenceStore) GC(maxAge time.Duration) int {
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		s.mu.Lock()
		cutoff := time.Now().Add(-maxAge)
		expired := make([]string, 0)
		for id, sil := range s.silences {
			if sil.EndsAt.Before(cutoff) {
				expired = append(expired, id)
			}
		}
		s.mu.Unlock()
		removed := 0
		for _, id := range expired {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := rt.Alerts.DeleteSilence(ctx, id)
			cancel()
			if err == nil || errors.Is(err, store.ErrNotFound) {
				s.mu.Lock()
				delete(s.silences, id)
				s.mu.Unlock()
				if err == nil {
					removed++
				}
			}
		}
		if removed > 0 {
			publishHAInvalidate("silences")
		}
		return removed
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for id, sil := range s.silences {
		if sil.EndsAt.Before(cutoff) {
			delete(s.silences, id)
			removed++
		}
	}
	if removed > 0 {
		_ = s.persistLocked()
	}
	return removed
}

// Delete 删除（提前解除）静默
func (s *SilenceStore) Delete(id string) error {
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := rt.Alerts.DeleteSilence(ctx, id)
		cancel()
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("静默 %s 不存在", id)
			}
			return fmt.Errorf("删除数据库静默规则失败: %w", err)
		}
		s.mu.Lock()
		delete(s.silences, id)
		s.mu.Unlock()
		publishHAInvalidate("silences")
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sil, ok := s.silences[id]
	if !ok {
		return fmt.Errorf("静默 %s 不存在", id)
	}
	delete(s.silences, id)
	if err := s.persistLocked(); err != nil {
		s.silences[id] = sil
		return err
	}
	return nil
}

// MatchAlert 返回当前命中标签与注解的第一条生效静默规则副本（未命中返回 nil）
func (s *SilenceStore) MatchAlert(labels, annotations map[string]string, now time.Time) *Silence {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sil := range s.silences {
		if sil.Active(now) && sil.MatchesAlertData(labels, annotations) {
			cp := *sil
			return &cp
		}
	}
	return nil
}

// MatchSilence 返回当前命中标签集的第一条生效静默规则副本（未命中返回 nil）
func (s *SilenceStore) MatchSilence(labels map[string]string, now time.Time) *Silence {
	return s.MatchAlert(labels, nil, now)
}

// IsAlertSilenced 判断标签与注解当前是否被任一生效静默命中
func (s *SilenceStore) IsAlertSilenced(labels, annotations map[string]string, now time.Time) bool {
	return s.MatchAlert(labels, annotations, now) != nil
}

// IsSilenced 判断标签集当前是否被任一生效静默命中
func (s *SilenceStore) IsSilenced(labels map[string]string, now time.Time) bool {
	return s.IsAlertSilenced(labels, nil, now)
}

// MatchesAlertData 判断指定标签与注解是否满足该静默规则（无论该静默当前是否已生效或已过期）
func (s *Silence) MatchesAlertData(labels, annotations map[string]string) bool {
	if s.target != nil {
		return s.target.matches(labels, annotations)
	}
	return matchAll(s.Matchers, labels)
}

// MatchesAlert 判断指定标签集是否满足该静默规则的所有匹配器（无论该静默当前是否已生效或已过期）
func (s *Silence) MatchesAlert(labels map[string]string) bool {
	return s.MatchesAlertData(labels, nil)
}

// persistLocked 持久化到 JSON 文件并同步写入 ConfigMap（调用方需持有写锁）；顺带清理过期超 24h 的静默
func (s *SilenceStore) persistLocked() error {
	cutoff := time.Now().Add(-24 * time.Hour)
	list := make([]*Silence, 0, len(s.silences))
	for id, sil := range s.silences {
		if sil.EndsAt.Before(cutoff) {
			delete(s.silences, id)
			continue
		}
		list = append(list, sil)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化静默列表失败: %w", err)
	}
	_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeySilences, data)
	if s.filePath == "" {
		return nil
	}
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0755)
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("写入静默持久化文件失败: %w", err)
	}
	return os.Rename(tmp, s.filePath)
}
