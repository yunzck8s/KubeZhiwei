package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

// ===== 通知渠道地址管理 =====
// 配置文件 notifiers: 段为默认地址（平台内只读）；平台手动添加的地址持久化到 JSON。
// 扇出语义：配置文件渠道受 client: 启用列表门控；平台添加的地址始终生效。

// 支持的渠道类型（与 formatMessageForClient 对齐）
var NotifierTypes = []string{"wechat", "dingtalk", "feishu"}

// NotifyStore 全局通知渠道存储单例
var NotifyStore *NotifierStore

// NotifierEntry 平台手动添加的通知渠道地址
type NotifierEntry struct {
	ID        string `json:"id"`
	Type      string `json:"type"` // wechat / dingtalk / feishu
	URL       string `json:"url"`
	Remark    string `json:"remark,omitempty"`
	CreatedAt string `json:"created_at"`
}

// NotifierView API 展示用视图（URL 已掩码；Source=config 的条目只读，无 ID）
type NotifierView struct {
	ID        string `json:"id,omitempty"`
	Type      string `json:"type"`
	URL       string `json:"url"`
	Remark    string `json:"remark,omitempty"`
	Source    string `json:"source"`  // config / custom
	Enabled   bool   `json:"enabled"` // config 条目受 client: 列表门控；custom 恒为 true
	CreatedAt string `json:"created_at,omitempty"`
}

type notifierFile struct {
	Entries []NotifierEntry `json:"entries"`
}

// NotifierStore 自定义通知地址存储（线程安全）
type NotifierStore struct {
	filePath string
	mu       sync.RWMutex
	entries  []NotifierEntry
	haLoaded bool
}

// NewNotifierStore 加载或创建 store；文件损坏时备份为 .corrupt-<ts> 并从空启动
func NewNotifierStore(filePath string) (*NotifierStore, error) {
	s := &NotifierStore{filePath: filePath}
	trackHANotifierStore(s)
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		if err := s.reloadFromHARepo(rt.Alerts); err != nil {
			return nil, fmt.Errorf("从 MySQL 加载通知渠道失败: %w", err)
		}
		return s, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("读取通知渠道文件失败: %w", err)
	}
	if len(raw) == 0 {
		return s, nil
	}
	var f notifierFile
	if err := json.Unmarshal(raw, &f); err != nil {
		backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
		if rerr := os.Rename(filePath, backup); rerr != nil {
			return nil, fmt.Errorf("通知渠道文件损坏且备份失败: %w（原始错误: %v）", rerr, err)
		}
		logger.Error("通知渠道文件损坏，已备份到 " + backup + " 并从空启动")
		return s, nil
	}
	s.entries = f.Entries
	return s, nil
}

func (s *NotifierStore) saveLocked() error {
	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(notifierFile{Entries: s.entries}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return os.Rename(tmp, s.filePath)
}

// validNotifierType 渠道类型白名单
func validNotifierType(t string) bool {
	for _, x := range NotifierTypes {
		if x == t {
			return true
		}
	}
	return false
}

// MaskWebhookURL 掩码 webhook URL 的 query 参数（含 key/token 密钥），保留 scheme+host+path
func MaskWebhookURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "***"
	}
	if u.RawQuery != "" {
		return u.Scheme + "://" + u.Host + u.Path + "?***"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func (s *NotifierStore) reloadFromHARepo(repo store.AlertRepository) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := repo.ListNotifiers(ctx)
	if err != nil {
		return err
	}
	entries := make([]NotifierEntry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, NotifierEntry{
			ID:        r.ID,
			Type:      r.Type,
			URL:       r.URL,
			Remark:    r.Remark,
			CreatedAt: r.CreatedAt,
		})
	}
	s.mu.Lock()
	s.entries = entries
	s.haLoaded = true
	s.mu.Unlock()
	return nil
}

// ReloadFromHA 在收到 Redis 缓存失效广播后从 MySQL 刷新通知渠道缓存
func (s *NotifierStore) ReloadFromHA() {
	if s == nil {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return
	}
	if err := s.reloadFromHARepo(rt.Alerts); err != nil {
		logger.Warn("[HA] 刷新通知渠道缓存失败: %v", err)
	}
}

func (s *NotifierStore) ensureHALoaded() {
	if s == nil {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Alerts == nil {
		return
	}
	s.mu.RLock()
	loaded := s.haLoaded
	s.mu.RUnlock()
	if !loaded {
		if err := s.reloadFromHARepo(rt.Alerts); err != nil {
			logger.Warn("[HA] 延迟加载通知渠道失败: %v", err)
		}
	}
}

// Merged 合并视图（扇出用）：配置文件地址（受 client: 门控）+ 平台添加地址（始终生效）
func (s *NotifierStore) Merged() map[string][]string {
	s.ensureHALoaded()
	out := make(map[string][]string)
	if nc := config.GetNotificationConfig(); nc != nil {
		enabled := make(map[string]bool, len(nc.EnabledClients))
		for _, c := range nc.EnabledClients {
			enabled[c] = true
		}
		for client, urls := range nc.Notifiers {
			if !enabled[client] {
				continue
			}
			out[client] = append(out[client], urls...)
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		out[e.Type] = append(out[e.Type], e.URL)
	}
	return out
}

// List 全部地址视图（config 只读 + custom 可删），URL 掩码；按类型、来源排序
func (s *NotifierStore) List() []NotifierView {
	s.ensureHALoaded()
	out := make([]NotifierView, 0)
	if nc := config.GetNotificationConfig(); nc != nil {
		enabled := make(map[string]bool, len(nc.EnabledClients))
		for _, c := range nc.EnabledClients {
			enabled[c] = true
		}
		clients := make([]string, 0, len(nc.Notifiers))
		for client := range nc.Notifiers {
			clients = append(clients, client)
		}
		sort.Strings(clients)
		for _, client := range clients {
			for _, u := range nc.Notifiers[client] {
				out = append(out, NotifierView{Type: client, URL: MaskWebhookURL(u), Source: "config", Enabled: enabled[client]})
			}
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		out = append(out, NotifierView{
			ID: e.ID, Type: e.Type, URL: MaskWebhookURL(e.URL),
			Remark: e.Remark, Source: "custom", Enabled: true, CreatedAt: e.CreatedAt,
		})
	}
	return out
}

// Add 添加自定义地址；与现有地址（含配置文件）同 type+url 去重
func (s *NotifierStore) Add(typ, rawURL, remark string) (*NotifierEntry, error) {
	typ = strings.TrimSpace(typ)
	rawURL = strings.TrimSpace(rawURL)
	if !validNotifierType(typ) {
		return nil, errString("不支持的渠道类型: " + typ + "（支持 wechat/dingtalk/feishu）")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errString("URL 非法，需为 http(s) 地址")
	}
	rt := GetHARuntime()
	if rt != nil && rt.Alerts != nil {
		_ = s.reloadFromHARepo(rt.Alerts)
	}
	for client, urls := range s.Merged() {
		if client != typ {
			continue
		}
		for _, x := range urls {
			if x == rawURL {
				return nil, errString("该地址已存在（" + typ + "）")
			}
		}
	}
	e := NotifierEntry{
		ID:        "n-" + uuid.NewString()[:8],
		Type:      typ,
		URL:       rawURL,
		Remark:    strings.TrimSpace(remark),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if rt != nil && rt.Alerts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec := &store.NotifierEntry{
			ID:        e.ID,
			Type:      e.Type,
			URL:       e.URL,
			Remark:    e.Remark,
			CreatedAt: e.CreatedAt,
		}
		if err := rt.Alerts.UpsertNotifier(ctx, rec); err != nil {
			return nil, fmt.Errorf("保存通知渠道失败: %w", err)
		}
		e.CreatedAt = rec.CreatedAt
		s.mu.Lock()
		s.entries = append(s.entries, e)
		s.haLoaded = true
		s.mu.Unlock()
		publishHAInvalidate("notifiers")
		return &e, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, e)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return &e, nil
}

// Delete 删除自定义地址（配置文件的默认地址不在此 store，天然不可删）
func (s *NotifierStore) Delete(id string) error {
	if rt := GetHARuntime(); rt != nil && rt.Alerts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rt.Alerts.DeleteNotifier(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return errString("通知地址不存在: " + id)
			}
			return fmt.Errorf("删除通知渠道失败: %w", err)
		}
		s.mu.Lock()
		for i, e := range s.entries {
			if e.ID == id {
				s.entries = append(s.entries[:i], s.entries[i+1:]...)
				break
			}
		}
		s.haLoaded = true
		s.mu.Unlock()
		publishHAInvalidate("notifiers")
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.entries {
		if e.ID != id {
			continue
		}
		s.entries = append(s.entries[:i], s.entries[i+1:]...)
		return s.saveLocked()
	}
	return errString("通知地址不存在: " + id)
}

// WeComTarget 企微机器人目标视图（序列化时隐藏原始 URL，仅暴露脱敏地址）
type WeComTarget struct {
	ID        string `json:"id"`
	Remark    string `json:"remark"`
	Source    string `json:"source"`
	URL       string `json:"-"`
	MaskedURL string `json:"masked_url"`
}

// WeComTargets 合并返回全部已启用的默认配置企微机器人与平台自定义企微机器人（永不返回 nil 切片）
func (s *NotifierStore) WeComTargets() []WeComTarget {
	out := make([]WeComTarget, 0)
	if nc := config.GetNotificationConfig(); nc != nil {
		enabled := false
		for _, c := range nc.EnabledClients {
			if c == "wechat" {
				enabled = true
				break
			}
		}
		if enabled {
			idx := 0
			for _, rawURL := range nc.Notifiers["wechat"] {
				u := strings.TrimSpace(rawURL)
				if u == "" {
					continue
				}
				idx++
				out = append(out, WeComTarget{
					ID:        fmt.Sprintf("cfg-wechat-%d", idx),
					Remark:    fmt.Sprintf("默认企微机器人 #%d", idx),
					Source:    "config",
					URL:       u,
					MaskedURL: MaskWebhookURL(u),
				})
			}
		}
	}
	if s == nil {
		return out
	}
	s.ensureHALoaded()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if e.Type != "wechat" {
			continue
		}
		remark := strings.TrimSpace(e.Remark)
		if remark == "" {
			remark = "自定义企微机器人"
		}
		out = append(out, WeComTarget{
			ID:        e.ID,
			Remark:    remark,
			Source:    "custom",
			URL:       e.URL,
			MaskedURL: MaskWebhookURL(e.URL),
		})
	}
	return out
}

// ResolveWeComTargets 按 ID / 备注筛选企微发送目标；selectors 全空时返回全部已启用企微目标
func (s *NotifierStore) ResolveWeComTargets(selectors []string) ([]WeComTarget, error) {
	all := s.WeComTargets()
	cleaned := make([]string, 0, len(selectors))
	for _, sel := range selectors {
		if trimmed := strings.TrimSpace(sel); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		if len(all) == 0 {
			return nil, errString("未配置任何已启用的企业微信机器人，请先在「通知渠道」添加或配置 wechat webhook")
		}
		return all, nil
	}
	if len(all) == 0 {
		return nil, errString("未配置任何已启用的企业微信机器人，无法匹配目标: " + strings.Join(cleaned, ", "))
	}

	matched := make([]WeComTarget, 0, len(cleaned))
	seen := make(map[string]bool, len(all))
	addTarget := func(t WeComTarget) {
		key := t.ID + "\x00" + t.URL
		if seen[key] {
			return
		}
		seen[key] = true
		matched = append(matched, t)
	}

	for _, sel := range cleaned {
		var tierMatches []WeComTarget
		for _, t := range all {
			if t.ID == sel {
				tierMatches = append(tierMatches, t)
			}
		}
		if len(tierMatches) == 0 {
			for _, t := range all {
				if strings.EqualFold(t.Remark, sel) {
					tierMatches = append(tierMatches, t)
				}
			}
		}
		if len(tierMatches) == 0 {
			lowerSel := strings.ToLower(sel)
			for _, t := range all {
				if strings.Contains(strings.ToLower(t.Remark), lowerSel) {
					tierMatches = append(tierMatches, t)
				}
			}
		}
		for _, t := range tierMatches {
			addTarget(t)
		}
	}

	if len(matched) == 0 {
		avail := make([]string, 0, len(all))
		for _, t := range all {
			avail = append(avail, fmt.Sprintf("%s(%s)", t.ID, t.Remark))
		}
		return nil, fmt.Errorf("未匹配到企微机器人（条件: %s）。当前可用目标: %s", strings.Join(cleaned, ", "), strings.Join(avail, ", "))
	}
	return matched, nil
}
