package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ErrSettingsFileCorrupt 表示 settings.json 内容为空、损坏或不是合法 JSON 对象（HTTP 422）。
var ErrSettingsFileCorrupt = errors.New("settings.json 文件损坏或格式无效")

// ===== Memory 管理 =====
//
// Go 每轮按权限注入平台规范。旧版 memory/ 和 settings.json 仅保留文件管理兼容性。

// AgentMemoryFile memory/ 目录下的一个记忆文件
type AgentMemoryFile struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
	// Index MEMORY.md 是自动加载的索引，其余为按需召回的话题文件
	Index bool `json:"index"`
}

// agentClaudeDir sidecar 的 CLAUDE_CONFIG_DIR（由 sessions 文件位置推导，与 AgentSkillsDir 同源）
func agentClaudeDir(sessionsFile string) string {
	return filepath.Join(filepath.Dir(sessionsFile), "claude")
}

// ClaudeMdPath 全局硬规则文件路径
func (s *AgentService) ClaudeMdPath() string {
	return filepath.Join(agentClaudeDir(s.cfg.SessionsFile), "CLAUDE.md")
}

// MemoryDir auto-memory 目录（与 sidecar settings.json 里的 autoMemoryDirectory 必须一致）
func (s *AgentService) MemoryDir() string {
	return filepath.Join(agentClaudeDir(s.cfg.SessionsFile), "memory")
}

// ClaudeSettingsPath CLI 的 user 级 settings.json（auto-memory 三项在此）
func (s *AgentService) ClaudeSettingsPath() string {
	return filepath.Join(agentClaudeDir(s.cfg.SessionsFile), "settings.json")
}

// ApplyMemorySettings 把 auto-memory 开关写进 CLI 的 settings.json。
//
// 为什么不像其它参数那样随 /chat 请求体下发：这两项是 CLI 进程启动时读的文件字段，
// 不是 query() 的 Options，只能落盘。CLI 子进程每轮对话新建，所以改动下一轮即生效。
//
// 合并写而非覆盖：该文件同时承载 sidecar 写入的 autoMemoryDirectory 与 CLI 自身状态，
// 只改传入的键。nil = 不改动该键（保持现状）。
// PlatformKVKeyAgentSettingsJSONLegacyBackup 首次变更前独立保存的 settings.json（auto-memory 开关）快照键。
const PlatformKVKeyAgentSettingsJSONLegacyBackup = "agent_settings_json_legacy_backup"

// SettingsJSONLegacyBackup 记录首次修改 settings.json 前的本地或远程 FS 原始真值快照。
type SettingsJSONLegacyBackup struct {
	CapturedAt        string          `json:"captured_at"`
	Source            string          `json:"source"`
	Missing           bool            `json:"missing,omitempty"`
	AutoMemoryEnabled *bool           `json:"auto_memory_enabled,omitempty"`
	AutoDreamEnabled  *bool           `json:"auto_dream_enabled,omitempty"`
	RawJSON           json.RawMessage `json:"raw_json,omitempty"`
}

func (s *AgentService) writeLocalSettingsJSONBackupOnce(snap SettingsJSONLegacyBackup) error {
	bp := s.ClaudeSettingsPath() + ".legacy-backup.json"
	if dir := filepath.Dir(bp); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(bp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil
		}
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(bp)
		return werr
	}
	return cerr
}

var (
	localSettingsJSONMu       sync.Mutex
	localSettingsJSONVersions = map[string]int64{}
)

func (s *AgentService) hasSettingsJSONLegacyBackup() (bool, error) {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		entry, err := rt.KV.Get(ctx, PlatformKVKeyAgentSettingsJSONLegacyBackup)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, fmt.Errorf("检查 settings.json 备份失败，已中止写入: %w", err)
		}
		return entry != nil, nil
	}
	_, err := os.Stat(s.ClaudeSettingsPath() + ".legacy-backup.json")
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("检查本地 settings.json 备份失败，已中止写入: %w", err)
}

func parseLocalSettingsJSONVersion(cur map[string]any) (int64, bool) {
	raw, ok := cur["_kubea_settings_version"]
	if !ok || raw == nil {
		return -1, false
	}
	switch v := raw.(type) {
	case float64:
		if v >= 0 && v == float64(int64(v)) {
			return int64(v), true
		}
	case int64:
		if v >= 0 {
			return v, true
		}
	case int:
		if v >= 0 {
			return int64(v), true
		}
	case json.Number:
		if i, err := v.Int64(); err == nil && i >= 0 {
			return i, true
		}
	}
	return -1, false
}

func localSettingsJSONTogglesMatch(cur map[string]any, autoMemory, autoDream *bool) bool {
	if autoMemory != nil {
		val, ok := cur["autoMemoryEnabled"].(bool)
		if !ok || val != *autoMemory {
			return false
		}
	}
	if autoDream != nil {
		val, ok := cur["autoDreamEnabled"].(bool)
		if !ok || val != *autoDream {
			return false
		}
	}
	return true
}

func (s *AgentService) ensureLocalSettingsJSONLegacyBackupLocked(now string) error {
	bp := s.ClaudeSettingsPath() + ".legacy-backup.json"
	if _, err := os.Stat(bp); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查本地 settings.json 备份失败，已中止写入: %w", err)
	}
	p := s.ClaudeSettingsPath()
	var snap SettingsJSONLegacyBackup
	raw, rerr := os.ReadFile(p)
	if rerr != nil {
		if !os.IsNotExist(rerr) {
			return fmt.Errorf("读取本地 settings.json 失败，已中止写入: %w", rerr)
		}
		snap = SettingsJSONLegacyBackup{CapturedAt: now, Source: "local_fs", Missing: true}
	} else if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("%w: %s 内容为空，已中止备份与写入", ErrSettingsFileCorrupt, p)
	} else {
		var cur struct {
			AutoMemoryEnabled *bool `json:"autoMemoryEnabled"`
			AutoDreamEnabled  *bool `json:"autoDreamEnabled"`
		}
		if jerr := json.Unmarshal(raw, &cur); jerr != nil {
			return fmt.Errorf("%w: %s 解析失败，已中止备份与写入: %v", ErrSettingsFileCorrupt, p, jerr)
		}
		snap = SettingsJSONLegacyBackup{
			CapturedAt:        now,
			Source:            "local_fs",
			AutoMemoryEnabled: cur.AutoMemoryEnabled,
			AutoDreamEnabled:  cur.AutoDreamEnabled,
			RawJSON:           append(json.RawMessage(nil), raw...),
		}
	}
	return s.writeLocalSettingsJSONBackupOnce(snap)
}

// EnsureSettingsJSONLegacyBackup 独立且原子地快照首次变更前的 settings.json 真值（支持本地与远程 FS）；
// 若备份已存在则直接返回，避免无谓读取远程；读取/解析失败时立即中止写入。
func (s *AgentService) EnsureSettingsJSONLegacyBackup() error {
	now := time.Now().UTC().Format(time.RFC3339)
	rt := GetHARuntime()
	useKV := rt != nil && rt.KV != nil
	fsClient := s.remoteSidecarFS()
	if !useKV && fsClient == nil {
		localSettingsJSONMu.Lock()
		defer localSettingsJSONMu.Unlock()
		return s.ensureLocalSettingsJSONLegacyBackupLocked(now)
	}
	exists, err := s.hasSettingsJSONLegacyBackup()
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	var snap SettingsJSONLegacyBackup
	if fsClient != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		st, rerr := fsClient.ReadMemoryTogglesState(ctx)
		cancel()
		if rerr != nil {
			return fmt.Errorf("读取远程 settings.json 开关失败，已中止写入: %w", rerr)
		}
		snap = SettingsJSONLegacyBackup{
			CapturedAt:        now,
			Source:            "remote_sidecar_fs",
			Missing:           !st.Exists,
			AutoMemoryEnabled: st.AutoMemoryEnabled,
			AutoDreamEnabled:  st.AutoDreamEnabled,
			RawJSON:           append(json.RawMessage(nil), st.RawJSON...),
		}
	} else {
		localSettingsJSONMu.Lock()
		p := s.ClaudeSettingsPath()
		raw, rerr := os.ReadFile(p)
		localSettingsJSONMu.Unlock()
		if rerr != nil {
			if !os.IsNotExist(rerr) {
				return fmt.Errorf("读取本地 settings.json 失败，已中止写入: %w", rerr)
			}
			snap = SettingsJSONLegacyBackup{CapturedAt: now, Source: "local_fs", Missing: true}
		} else if len(bytes.TrimSpace(raw)) == 0 {
			return fmt.Errorf("%w: %s 内容为空，已中止备份与写入", ErrSettingsFileCorrupt, p)
		} else {
			var cur struct {
				AutoMemoryEnabled *bool `json:"autoMemoryEnabled"`
				AutoDreamEnabled  *bool `json:"autoDreamEnabled"`
			}
			if jerr := json.Unmarshal(raw, &cur); jerr != nil {
				return fmt.Errorf("%w: %s 解析失败，已中止备份与写入: %v", ErrSettingsFileCorrupt, p, jerr)
			}
			snap = SettingsJSONLegacyBackup{
				CapturedAt:        now,
				Source:            "local_fs",
				AutoMemoryEnabled: cur.AutoMemoryEnabled,
				AutoDreamEnabled:  cur.AutoDreamEnabled,
				RawJSON:           append(json.RawMessage(nil), raw...),
			}
		}
	}
	if useKV {
		b, merr := json.Marshal(snap)
		if merr != nil {
			return merr
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, serr := rt.KV.SetIfAbsent(ctx, PlatformKVKeyAgentSettingsJSONLegacyBackup, string(b), "agent-settings-json-backup"); serr != nil {
			return fmt.Errorf("原子写入 settings.json 备份失败: %w", serr)
		}
		return nil
	}
	localSettingsJSONMu.Lock()
	defer localSettingsJSONMu.Unlock()
	return s.writeLocalSettingsJSONBackupOnce(snap)
}

func (s *AgentService) ApplyMemorySettings(autoMemory, autoDream *bool) error {
	return s.ApplyMemorySettingsWithVersion(autoMemory, autoDream, 0)
}

func (s *AgentService) ApplyMemorySettingsWithVersion(autoMemory, autoDream *bool, settingsVersion int64) error {
	if autoMemory == nil && autoDream == nil {
		return nil
	}
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		if err := s.EnsureSettingsJSONLegacyBackup(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := fsClient.WriteMemoryTogglesWithVersion(ctx, autoMemory, autoDream, settingsVersion); err != nil {
			var afe *AgentFileError
			if errors.As(err, &afe) && afe.Status == http.StatusConflict {
				return fmt.Errorf("%w: %s", ErrSettingsVersionConflict, afe.Msg)
			}
			return err
		}
		return nil
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		if err := s.EnsureSettingsJSONLegacyBackup(); err != nil {
			return err
		}
	}
	p := s.ClaudeSettingsPath()
	localSettingsJSONMu.Lock()
	defer localSettingsJSONMu.Unlock()
	if rt := GetHARuntime(); rt == nil || rt.KV == nil {
		if err := s.ensureLocalSettingsJSONLegacyBackupLocked(time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	cur := map[string]any{}
	if data, err := os.ReadFile(p); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("读取 %s 失败，已中止写入: %w", p, err)
		}
	} else if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("%w: %s 内容为空，已中止写入以免覆盖 CLI 状态", ErrSettingsFileCorrupt, p)
	} else {
		if err := json.Unmarshal(data, &cur); err != nil {
			// 文件被写坏时不静默覆盖：宁可报错让用户看见，也不丢掉 CLI 自身的状态
			return fmt.Errorf("%w: %s 解析失败，已中止写入以免覆盖 CLI 状态: %v", ErrSettingsFileCorrupt, p, err)
		}
		if cur == nil {
			return fmt.Errorf("%w: %s 必须为 JSON 对象", ErrSettingsFileCorrupt, p)
		}
	}
	fileVer, hasFileVer := parseLocalSettingsJSONVersion(cur)
	memVer, hasMemVer := localSettingsJSONVersions[p]
	highWater := int64(-1)
	if hasFileVer && fileVer > highWater {
		highWater = fileVer
	}
	if hasMemVer && memVer > highWater {
		highWater = memVer
	}
	if highWater >= 0 {
		if settingsVersion < highWater {
			return fmt.Errorf("%w (settings.json 已应用版本 %d，拒绝回退至 %d)", ErrSettingsVersionConflict, highWater, settingsVersion)
		}
		if settingsVersion == highWater {
			// 同版本重试：开关内容完全一致则幂等成功，否则按内容冲突返回 409。
			if localSettingsJSONTogglesMatch(cur, autoMemory, autoDream) {
				if hasFileVer {
					localSettingsJSONVersions[p] = highWater
				}
				return nil
			}
			return fmt.Errorf("%w (settings.json 版本 %d 已存在不同开关内容)", ErrSettingsVersionConflict, highWater)
		}
	}
	if autoMemory != nil {
		cur["autoMemoryEnabled"] = *autoMemory
	}
	if autoDream != nil {
		cur["autoDreamEnabled"] = *autoDream
	}
	if settingsVersion > 0 || highWater >= 0 {
		cur["_kubea_settings_version"] = settingsVersion
	}
	data, err := json.MarshalIndent(cur, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if settingsVersion > 0 || highWater >= 0 {
		localSettingsJSONVersions[p] = settingsVersion
	}
	return nil
}

// ReadMemoryTogglesStrict 严格读取 settings.json 开关（失败时返回 error，不回退默认值）。
func (s *AgentService) ReadMemoryTogglesStrict() (autoMemory, autoDream bool, err error) {
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.ReadMemoryToggles(context.Background())
	}
	autoMemory, autoDream = true, false
	localSettingsJSONMu.Lock()
	data, err := os.ReadFile(s.ClaudeSettingsPath())
	localSettingsJSONMu.Unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return autoMemory, autoDream, nil
		}
		return false, false, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return false, false, fmt.Errorf("%w: 文件为空", ErrSettingsFileCorrupt)
	}
	var curMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &curMap); err != nil || curMap == nil {
		return false, false, fmt.Errorf("%w: %v", ErrSettingsFileCorrupt, err)
	}
	var cur struct {
		AutoMemoryEnabled *bool `json:"autoMemoryEnabled"`
		AutoDreamEnabled  *bool `json:"autoDreamEnabled"`
	}
	if err := json.Unmarshal(data, &cur); err != nil {
		return false, false, fmt.Errorf("%w: %v", ErrSettingsFileCorrupt, err)
	}
	if cur.AutoMemoryEnabled != nil {
		autoMemory = *cur.AutoMemoryEnabled
	}
	if cur.AutoDreamEnabled != nil {
		autoDream = *cur.AutoDreamEnabled
	}
	return autoMemory, autoDream, nil
}

// ReadMemoryToggles 从 settings.json 读回 auto-memory 开关（缺失时按 SDK 默认：记忆开、固化关）
func (s *AgentService) ReadMemoryToggles() (autoMemory, autoDream bool) {
	if am, ad, err := s.ReadMemoryTogglesStrict(); err == nil {
		return am, ad
	}
	return true, false
}

// ReadClaudeMd 读取全局硬规则；文件不存在返回空串（不是错误——尚未写过而已）
func (s *AgentService) ReadClaudeMd() (string, error) {
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.ReadClaudeMd(context.Background())
	}
	data, err := os.ReadFile(s.ClaudeMdPath())
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// WriteClaudeMd 仅供旧版内部调用。管理接口必须通过 SavePlatformPolicy 校验调用者审阅的版本。
func (s *AgentService) WriteClaudeMd(content string) error {
	if err := validatePolicyText(content, false); err != nil {
		return err
	}
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.WriteClaudeMd(context.Background(), content)
	}
	ctx := context.Background()
	_, err := s.SavePlatformPolicy(ctx, PlatformPolicyUpdate{
		Content: &content, ExpectedRevision: s.EffectivePlatformPolicy(ctx).Revision,
	})
	return err
}

// ListMemoryFiles 列出 auto-memory 目录下的 .md（MEMORY.md 排首位）
func (s *AgentService) ListMemoryFiles() []AgentMemoryFile {
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		sum, err := fsClient.GetMemorySummary(context.Background())
		if err != nil {
			return []AgentMemoryFile{}
		}
		out := make([]AgentMemoryFile, 0, len(sum.Files))
		for _, f := range sum.Files {
			out = append(out, AgentMemoryFile{
				Name:  f.Name,
				Size:  f.Size,
				Mtime: f.ModTime,
				Index: f.Index || f.Name == "MEMORY.md",
			})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Index != out[j].Index {
				return out[i].Index
			}
			return out[i].Name < out[j].Name
		})
		return out
	}
	entries, err := os.ReadDir(s.MemoryDir())
	if err != nil {
		return []AgentMemoryFile{} // 目录不存在 = 还没沉淀过记忆
	}
	out := make([]AgentMemoryFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, AgentMemoryFile{
			Name:  e.Name(),
			Size:  info.Size(),
			Mtime: info.ModTime().Format("2006-01-02T15:04:05Z07:00"),
			Index: e.Name() == "MEMORY.md",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Index != out[j].Index {
			return out[i].Index
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// resolveMemoryFile 校验文件名并返回绝对路径（只允许目录内的 .md 裸文件名）
func (s *AgentService) resolveMemoryFile(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" || strings.ContainsAny(n, `/\`) || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".md") {
		return "", agentFileErr(http.StatusBadRequest, "非法记忆文件名（须为目录内的 .md 裸文件名）: %q", name)
	}
	return filepath.Join(s.MemoryDir(), n), nil
}

// ReadMemoryFile 读取一个记忆文件
func (s *AgentService) ReadMemoryFile(name string) (string, error) {
	p, err := s.resolveMemoryFile(name)
	if err != nil {
		return "", err
	}
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.ReadMemoryFile(context.Background(), filepath.Base(p))
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", agentFileErr(http.StatusNotFound, "记忆文件不存在: %s", name)
	}
	return string(data), nil
}

// WriteMemoryFile 写入一个记忆文件
func (s *AgentService) WriteMemoryFile(name, content string) error {
	p, err := s.resolveMemoryFile(name)
	if err != nil {
		return err
	}
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.WriteMemoryFile(context.Background(), filepath.Base(p), content)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

// DeleteMemoryFile 删除一个记忆文件（agent 之后可能再写回来，这是正常的）
func (s *AgentService) DeleteMemoryFile(name string) error {
	p, err := s.resolveMemoryFile(name)
	if err != nil {
		return err
	}
	if fsClient := s.remoteSidecarFS(); fsClient != nil {
		return fsClient.DeleteMemoryFile(context.Background(), filepath.Base(p))
	}
	return os.Remove(p)
}
