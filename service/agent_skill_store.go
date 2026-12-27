package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// ===== Skill 管理（原生目录发现）=====
//
// 把 SKILL.md 放到 Pi Agent 侧车自动发现的目录（<data>/claude/skills/），
// 由侧车运行时按启用清单加载（目录路径沿用既有卷布局以保持升级兼容）。
//
// 内置 vs 用户装：仓库自带的 skills/（随镜像发布）在每次启动时强制同步进该目录并登记为内置——
// 内置只读、可停用不可删（告警分诊无人值守链路依赖手册，
// 被删会静默降级成没有手册的裸诊断）。用户上传/安装的落同一目录，不在内置清单里，不受同步影响。

// AgentSkillInfo 一个 skill 的展示信息
type AgentSkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Builtin 随镜像发布、每次启动强制覆盖同步；界面上只读、不可删
	Builtin bool `json:"builtin"`
	Enabled bool `json:"enabled"`
	// Files skill 目录内的文件名（SKILL.md 及其附带资源）
	Files []string `json:"files"`
}

// AgentSkillStore skill 目录管理 + 启用状态持久化
type AgentSkillStore struct {
	mu sync.RWMutex
	// dir 是 SDK 发现 skill 的 user 级目录（<data>/claude/skills）
	dir string
	// stateFile 启用状态 JSON（只记停用名单：新装的 skill 默认启用，符合直觉）
	stateFile    string
	builtinDir   string
	sidecarFS    *SidecarFSClient
	builtin      map[string]bool
	disabled     map[string]bool
	haCacheValid bool
	haCachedAt   time.Time
	haCachedRT   *HARuntime
	haCacheTTL   time.Duration
}

type agentSkillState struct {
	Disabled []string `json:"disabled"`
}

// AgentSkillsDir 由 sessions 文件位置推导 SDK 的 user 级 skill 目录。
// sessionsFile 默认 ./data/agent_sessions.json → ./data/claude/skills
func AgentSkillsDir(sessionsFile string) string {
	return filepath.Join(filepath.Dir(sessionsFile), "claude", "skills")
}

// NewAgentSkillStore 建立 skill 目录、同步内置 skill、载入启用状态。
// builtinDir 为仓库自带目录（cfg.SkillsDir，随镜像发布）；为空或不存在时跳过同步（不视为错误）。
func NewAgentSkillStore(dir, stateFile, builtinDir string) (*AgentSkillStore, error) {
	return NewAgentSkillStoreWithSidecarFS(dir, stateFile, builtinDir, nil)
}

// NewAgentSkillStoreWithSidecarFS 支持远程 Sidecar FS 代理模式的 skill store 构造器。
func NewAgentSkillStoreWithSidecarFS(dir, stateFile, builtinDir string, fsClient *SidecarFSClient) (*AgentSkillStore, error) {
	s := &AgentSkillStore{
		dir:        dir,
		stateFile:  stateFile,
		builtinDir: builtinDir,
		sidecarFS:  fsClient,
		builtin:    map[string]bool{},
		disabled:   map[string]bool{},
		haCacheTTL: aiConfigLocalCacheTTL,
	}
	s.loadState()
	if fsClient != nil {
		s.registerBuiltinsFromDir(builtinDir)
		if err := s.SyncRemoteBuiltin(context.Background()); err != nil {
			logger.Warn("启动期远程同步内置 skills 失败（将在 Leader/后续重试）: " + err.Error())
		}
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s.syncBuiltin(builtinDir)
	// 升级后移除持久卷里已退役的内置巡检手册，避免 SDK 继续自动发现。
	if err := os.RemoveAll(filepath.Join(dir, "env-inspection")); err != nil {
		return nil, fmt.Errorf("清理已退役巡检手册失败: %w", err)
	}
	delete(s.builtin, "env-inspection")
	return s, nil
}

// SetSidecarFS 切换或注入远程 Sidecar FS 客户端
func (s *AgentSkillStore) SetSidecarFS(fsClient *SidecarFSClient, builtinDir string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sidecarFS = fsClient
	if strings.TrimSpace(builtinDir) != "" {
		s.builtinDir = builtinDir
	}
	s.mu.Unlock()
	if fsClient != nil {
		s.registerBuiltinsFromDir(s.builtinDir)
	}
}

// Dir SDK 发现 skill 的目录
func (s *AgentSkillStore) Dir() string { return s.dir }

func (s *AgentSkillStore) effectiveCacheTTL() time.Duration {
	if s != nil && s.haCacheTTL > 0 {
		return s.haCacheTTL
	}
	return aiConfigLocalCacheTTL
}

// InvalidateHACache 使本副本技能禁用状态内存缓存失效（由跨副本 Pub/Sub 或运行时切换调用）。
func (s *AgentSkillStore) InvalidateHACache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.haCacheValid = false
	s.haCachedAt = time.Time{}
	s.mu.Unlock()
}

func (s *AgentSkillStore) ensureDisabledRefreshed(rt *HARuntime) {
	if rt == nil || rt.KV == nil {
		return
	}
	trackHAAgentSkillStore(s)
	ttl := s.effectiveCacheTTL()
	s.mu.RLock()
	fresh := s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl
	s.mu.RUnlock()
	if fresh {
		return
	}
	s.mu.Lock()
	if !(s.haCacheValid && s.haCachedRT == rt && time.Since(s.haCachedAt) < ttl) {
		s.refreshDisabledFromKVLocked(rt)
	}
	s.mu.Unlock()
}

func (s *AgentSkillStore) loadState() {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSkillStore(s)
		s.refreshDisabledFromKVLocked(rt)
		return
	}
	data, err := os.ReadFile(s.stateFile)
	if err != nil {
		return // 文件不存在 = 全部启用
	}
	var st agentSkillState
	if json.Unmarshal(data, &st) != nil {
		logger.Warn("agent skill 启用状态解析失败，按全部启用处理: " + s.stateFile)
		return
	}
	for _, n := range st.Disabled {
		s.disabled[n] = true
	}
}

func (s *AgentSkillStore) refreshDisabledFromKVLocked(rt *HARuntime) {
	if rt == nil || rt.KV == nil {
		return
	}
	trackHAAgentSkillStore(s)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	st, found, err := store.GetKVJSON[agentSkillState](ctx, rt.KV, store.PlatformKVKeyAgentSkillsDisabled)
	cancel()
	if err != nil {
		logger.Warn("读取 KV agent_skills_disabled 失败（保留内存缓存）: " + err.Error())
		return
	}
	next := make(map[string]bool, len(st.Disabled))
	if found {
		for _, n := range st.Disabled {
			if strings.TrimSpace(n) != "" {
				next[n] = true
			}
		}
	}
	s.disabled = next
	s.haCacheValid = true
	s.haCachedAt = time.Now()
	s.haCachedRT = rt
}

func (s *AgentSkillStore) saveStateLocked() error {
	names := make([]string, 0, len(s.disabled))
	for n := range s.disabled {
		names = append(names, n)
	}
	sort.Strings(names)
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		trackHAAgentSkillStore(s)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := store.SetKVJSON(ctx, rt.KV, store.PlatformKVKeyAgentSkillsDisabled, agentSkillState{Disabled: names}, "agent-skill-store")
		if err == nil {
			s.haCacheValid = true
			s.haCachedAt = time.Now()
			s.haCachedRT = rt
			PublishInvalidate(ctx, topicAgentSkills)
		}
		cancel()
		return err
	}
	data, err := json.MarshalIndent(agentSkillState{Disabled: names}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.stateFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.stateFile)
}

func (s *AgentSkillStore) registerBuiltinsFromDir(builtinDir string) {
	if strings.TrimSpace(builtinDir) == "" {
		return
	}
	entries, err := os.ReadDir(builtinDir)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		src := filepath.Join(builtinDir, e.Name())
		if _, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil {
			continue
		}
		s.builtin[e.Name()] = true
	}
	delete(s.builtin, "env-inspection")
}

// SyncRemoteBuiltin 把内置 skills（含多级附件）通过 Sidecar FS API 同步到远程 sidecar 容器。
func (s *AgentSkillStore) SyncRemoteBuiltin(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	fsClient := s.sidecarFS
	builtinDir := s.builtinDir
	s.mu.RUnlock()
	if fsClient == nil || strings.TrimSpace(builtinDir) == "" {
		return nil
	}
	entries, err := os.ReadDir(builtinDir)
	if err != nil {
		return nil // 目录不存在视为跳过
	}
	files := make(map[string]string)
	s.mu.Lock()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		skillName := e.Name()
		if skillName == "env-inspection" {
			continue
		}
		srcDir := filepath.Join(builtinDir, skillName)
		if _, err := os.Stat(filepath.Join(srcDir, "SKILL.md")); err != nil {
			continue
		}
		s.builtin[skillName] = true
		_ = filepath.WalkDir(srcDir, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, rErr := filepath.Rel(srcDir, p)
			if rErr != nil {
				return nil
			}
			data, fErr := os.ReadFile(p)
			if fErr != nil {
				return nil
			}
			files[skillName+"/"+filepath.ToSlash(rel)] = string(data)
			return nil
		})
	}
	delete(s.builtin, "env-inspection")
	s.mu.Unlock()
	return fsClient.SyncBuiltinSkills(ctx, files, []string{"env-inspection"})
}

// syncBuiltin 把随镜像发布的 skill 强制覆盖同步到 SDK 目录，并登记为内置。
// 强制覆盖（而非仅在缺失时复制）是为了让内置手册跟随镜像升级；用户装的 skill 名字不在
// builtinDir 里，不受影响。
func (s *AgentSkillStore) syncBuiltin(builtinDir string) {
	if strings.TrimSpace(builtinDir) == "" {
		return
	}
	entries, err := os.ReadDir(builtinDir)
	if err != nil {
		return // 目录不存在（如本地未带 skills/）：不是错误
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		src := filepath.Join(builtinDir, e.Name())
		if _, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil {
			continue // 不含 SKILL.md 的目录不是 skill
		}
		dst := filepath.Join(s.dir, e.Name())
		if err := copyDirContents(src, dst); err != nil {
			logger.Error(fmt.Sprintf("内置 skill 同步失败 %s: %v", e.Name(), err))
			continue
		}
		s.builtin[e.Name()] = true
	}
	if len(s.builtin) > 0 {
		logger.Info(fmt.Sprintf("内置诊断手册已同步到 %s（%d 个）", s.dir, len(s.builtin)))
	}
}

// copyDirContents 递归复制目录内容（覆盖同名文件；不删除目标里的多余文件）
func copyDirContents(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		sp, dp := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyDirContents(sp, dp); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(sp)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dp, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// 旧卷可能保留已退役的内置手册。仅停止发现和下发，保留卷上的原文件。
const retiredOpsSkill = "a2ui-ops-cards"

// List 列出全部 skill（内置在前，其余按名排序）
func (s *AgentSkillStore) List() []AgentSkillInfo {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		s.ensureDisabledRefreshed(rt)
	}
	s.mu.RLock()
	fsClient := s.sidecarFS
	s.mu.RUnlock()
	if fsClient != nil {
		items, err := fsClient.ListSkills(context.Background())
		if err != nil {
			logger.Warn("远程读取 sidecar skills 失败: " + err.Error())
			return []AgentSkillInfo{}
		}
		s.mu.RLock()
		out := make([]AgentSkillInfo, 0, len(items))
		for _, item := range items {
			if item.Name == retiredOpsSkill {
				continue
			}
			files := make([]string, 0, len(item.Files))
			for _, f := range item.Files {
				files = append(files, f.Path)
			}
			sort.Strings(files)
			out = append(out, AgentSkillInfo{
				Name:        item.Name,
				Description: item.Description,
				Builtin:     s.builtin[item.Name],
				Enabled:     !s.disabled[item.Name],
				Files:       files,
			})
		}
		s.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool {
			if out[i].Builtin != out[j].Builtin {
				return out[i].Builtin
			}
			return out[i].Name < out[j].Name
		})
		return out
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AgentSkillInfo, 0, 8)
	for _, sk := range ScanAgentSkills(s.dir) {
		if sk.Name == retiredOpsSkill {
			continue
		}
		out = append(out, AgentSkillInfo{
			Name:        sk.Name,
			Description: sk.Description,
			Builtin:     s.builtin[sk.Name],
			Enabled:     !s.disabled[sk.Name],
			Files:       listSkillFiles(filepath.Dir(sk.path)),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Builtin != out[j].Builtin {
			return out[i].Builtin
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func listSkillFiles(dir string) []string {
	files := make([]string, 0)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, e := filepath.Rel(dir, p); e == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// EnabledNames 启用中的 skill 名单，直接作为 sidecar 的 options.skills 下发。
// 返回 nil 表示「目录里一个 skill 都没有」——调用方据此省略该选项、走 CLI 默认。
func (s *AgentSkillStore) EnabledNames() []string {
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		s.ensureDisabledRefreshed(rt)
	}
	s.mu.RLock()
	fsClient := s.sidecarFS
	s.mu.RUnlock()
	if fsClient != nil {
		items, err := fsClient.ListSkills(context.Background())
		if err != nil {
			logger.Warn("远程读取 sidecar enabled skills 失败: " + err.Error())
			return nil
		}
		s.mu.RLock()
		var names []string
		for _, item := range items {
			if item.Name != retiredOpsSkill && !s.disabled[item.Name] {
				names = append(names, item.Name)
			}
		}
		s.mu.RUnlock()
		sort.Strings(names)
		return names
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for _, sk := range ScanAgentSkills(s.dir) {
		if sk.Name != retiredOpsSkill && !s.disabled[sk.Name] {
			names = append(names, sk.Name)
		}
	}
	sort.Strings(names)
	return names
}

// SetEnabled 启用/停用一个 skill（内置也可停用，只是不可删）
func (s *AgentSkillStore) SetEnabled(name string, enabled bool) error {
	if err := validSkillName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		s.refreshDisabledFromKVLocked(rt)
	}
	if enabled {
		delete(s.disabled, name)
	} else {
		s.disabled[name] = true
	}
	return s.saveStateLocked()
}

// Delete 删除一个 skill 目录；内置拒绝（无人值守链路依赖，且重启会被同步回来，删了也是假象）
func (s *AgentSkillStore) Delete(name string) error {
	if err := validSkillName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.builtin[name] {
		return agentFileErr(http.StatusBadRequest, "内置手册不可删除（可停用）: %s", name)
	}
	if rt := GetHARuntime(); rt != nil && rt.KV != nil {
		s.refreshDisabledFromKVLocked(rt)
	}
	if s.sidecarFS != nil {
		if err := s.sidecarFS.DeleteSkill(context.Background(), name); err != nil {
			return err
		}
	} else {
		if err := os.RemoveAll(filepath.Join(s.dir, name)); err != nil {
			return err
		}
	}
	delete(s.disabled, name)
	return s.saveStateLocked()
}

func validateSkillRelPath(rel string) (string, error) {
	cleaned := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")), "/")
	if cleaned == "" || cleaned == "." {
		return "", agentFileErr(http.StatusBadRequest, "非法路径: %s", rel)
	}
	return cleaned, nil
}

// ReadFile 读取 skill 目录内某个文件（相对路径）
func (s *AgentSkillStore) ReadFile(name, rel string) (string, error) {
	s.mu.RLock()
	fsClient := s.sidecarFS
	s.mu.RUnlock()
	if fsClient != nil {
		if err := validSkillName(name); err != nil {
			return "", err
		}
		cleanRel, err := validateSkillRelPath(rel)
		if err != nil {
			return "", err
		}
		return fsClient.ReadSkillFile(context.Background(), name, cleanRel)
	}
	full, err := s.resolve(name, rel)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", agentFileErr(http.StatusNotFound, "文件不存在: %s/%s", name, rel)
	}
	return string(data), nil
}

// WriteFile 写入 skill 目录内某个文件；内置只读
func (s *AgentSkillStore) WriteFile(name, rel, content string) error {
	s.mu.RLock()
	isBuiltin := s.builtin[name]
	fsClient := s.sidecarFS
	s.mu.RUnlock()
	if isBuiltin {
		return agentFileErr(http.StatusBadRequest, "内置手册只读: %s", name)
	}
	if fsClient != nil {
		if err := validSkillName(name); err != nil {
			return err
		}
		cleanRel, err := validateSkillRelPath(rel)
		if err != nil {
			return err
		}
		if err := fsClient.WriteSkillFile(context.Background(), name, cleanRel, content); err != nil {
			return err
		}
		publishHAInvalidate(topicAgentSkills)
		return nil
	}
	full, err := s.resolve(name, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return err
	}
	publishHAInvalidate(topicAgentSkills)
	return nil
}

// SaveUpload 保存上传文件到 <skills>/<name>/<rel>；用于 zip 解包后的逐文件写入与单文件上传
func (s *AgentSkillStore) SaveUpload(name, rel string, src io.Reader) error {
	s.mu.RLock()
	isBuiltin := s.builtin[name]
	fsClient := s.sidecarFS
	s.mu.RUnlock()
	if isBuiltin {
		return agentFileErr(http.StatusBadRequest, "内置手册只读: %s", name)
	}
	if fsClient != nil {
		if err := validSkillName(name); err != nil {
			return err
		}
		cleanRel, err := validateSkillRelPath(rel)
		if err != nil {
			return err
		}
		if err := fsClient.UploadSkillFile(context.Background(), name, cleanRel, src); err != nil {
			return err
		}
		publishHAInvalidate(topicAgentSkills)
		return nil
	}
	full, err := s.resolve(name, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.Create(full)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	publishHAInvalidate(topicAgentSkills)
	return nil
}

// resolve 校验 skill 名与相对路径，返回绝对路径（防路径穿越）
func (s *AgentSkillStore) resolve(name, rel string) (string, error) {
	if err := validSkillName(name); err != nil {
		return "", err
	}
	root := filepath.Join(s.dir, name)
	// 与工作区文件同款收敛：先 Clean("/"+rel) 把 ../ 折掉，再以前缀校验兜底
	clean := filepath.Clean("/" + strings.TrimSpace(rel))
	full := filepath.Join(root, clean)
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", agentFileErr(http.StatusBadRequest, "非法路径: %s", rel)
	}
	return full, nil
}

// validSkillName skill 名即目录名：只允许字母数字与 -_.，且不能以点开头（防 ../ 与隐藏目录）
func validSkillName(name string) error {
	n := strings.TrimSpace(name)
	if n == "" || strings.HasPrefix(n, ".") {
		return agentFileErr(http.StatusBadRequest, "非法 skill 名: %q", name)
	}
	for _, r := range n {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.'
		if !ok {
			return agentFileErr(http.StatusBadRequest, "非法 skill 名（只允许字母数字与 -_.）: %q", name)
		}
	}
	return nil
}

// InstallSkill 把安装命令转发给 sidecar 执行（skill 目录在 sidecar 容器里），逐行 SSE 回传。
// 执行体必须是 sidecar：它才有 node/npm/git，且 CLAUDE_CONFIG_DIR 指向共享卷上的 skill 目录。
func (s *AgentService) InstallSkill(ctx context.Context, command string, emit func(event string, data []byte)) error {
	if strings.TrimSpace(s.cfg.SidecarURL) == "" {
		return fmt.Errorf("未配置 agent.sidecar_url（Node sidecar 地址）")
	}
	body, _ := json.Marshal(map[string]string{"command": command})
	installURL := strings.TrimSuffix(s.cfg.SidecarURL, "/") + "/skills/install"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, installURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.cfg.SidecarToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.SidecarToken)
	}
	resp, err := agentSidecarHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("调用 sidecar 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("sidecar 返回 %d: %s", resp.StatusCode, string(errBody))
	}
	return proxySSE(resp.Body, emit)
}
