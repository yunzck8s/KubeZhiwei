package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wonderivan/logger"
)

const (
	sidecarFSMetaTimeout   = 15 * time.Second
	sidecarFSStreamTimeout = 2 * time.Minute
	sidecarFSUploadMax     = 64 << 20
	remoteTmpCacheTTL      = 5 * time.Minute
)

// ShouldUseRemoteSidecarFS 判断是否应通过 Sidecar HTTP API 远程代理 workspace/memory/skills 文件操作。
// 显式配置 remote 时始终启用；配置为 local 或留空时，若 SidecarURL 指向非回环地址（如 K8s Service），自动切换为远程模式，
// 回环地址或未配置 URL 时保持本地文件直访（兼容单机部署与单元测试）。
func ShouldUseRemoteSidecarFS(sidecarURL, storageMode string) bool {
	trimmedURL := strings.TrimSpace(sidecarURL)
	if trimmedURL == "" {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(storageMode))
	switch mode {
	case "remote":
		return true
	case "", "local":
		return !isLoopbackURL(trimmedURL)
	default:
		return false
	}
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" || strings.EqualFold(host, "localhost") || host == "::1" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// SidecarFSClient 对接 decoupled agent-sidecar `/internal/{workspaces,memory,skills}/*` 的 HTTP 客户端
type SidecarFSClient struct {
	baseURL string
	token   string
	meta    *http.Client
	stream  *http.Client
}

// NewSidecarFSClient 创建 Sidecar 远程文件代理客户端
func NewSidecarFSClient(baseURL, token string) *SidecarFSClient {
	return &SidecarFSClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		meta:    &http.Client{Timeout: sidecarFSMetaTimeout},
		stream:  &http.Client{Timeout: sidecarFSStreamTimeout},
	}
}

func cleanSidecarRelPath(relPath string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	cleaned := path.Clean("/" + norm)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

type sidecarUserIDCtxKey struct{}

// withSidecarUserID 将会话归属 user_id 注入 context，供 SidecarFSClient 自动附加 X-Kubea-User-Id 请求头。
func withSidecarUserID(ctx context.Context, userID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return ctx
	}
	return context.WithValue(ctx, sidecarUserIDCtxKey{}, uid)
}

func sidecarUserIDFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	uid, _ := ctx.Value(sidecarUserIDCtxKey{}).(string)
	return strings.TrimSpace(uid)
}

func (c *SidecarFSClient) newRequest(ctx context.Context, method, reqPath string, body io.Reader) (*http.Request, error) {
	if c == nil || c.baseURL == "" {
		return nil, agentFileErr(http.StatusServiceUnavailable, "sidecar_url 未配置")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+reqPath, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if uid := sidecarUserIDFromCtx(ctx); uid != "" {
		req.Header.Set("X-Kubea-User-Id", uid)
	}
	return req, nil
}

func parseSidecarHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	msg := strings.TrimSpace(string(raw))
	var payload struct {
		Error string `json:"error"`
		Msg   string `json:"msg"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &payload) == nil {
		if strings.TrimSpace(payload.Error) != "" {
			msg = strings.TrimSpace(payload.Error)
		} else if strings.TrimSpace(payload.Msg) != "" {
			msg = strings.TrimSpace(payload.Msg)
		}
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &AgentFileError{Status: resp.StatusCode, Msg: msg}
}

func (c *SidecarFSClient) doJSON(ctx context.Context, method, reqPath string, reqBody, respBody any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSMetaTimeout)
	defer cancel()

	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := c.newRequest(cctx, method, reqPath, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.meta.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	if respBody != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(respBody)
	}
	return nil
}

// ----- Workspaces -----

type sidecarWorkspaceEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
}

func (c *SidecarFSClient) DeleteWorkspace(ctx context.Context, wid string) error {
	return c.doJSON(ctx, http.MethodDelete, "/internal/workspaces/"+url.PathEscape(wid), nil, nil)
}

func (c *SidecarFSClient) ListWorkspace(ctx context.Context, wid, relPath string) (*AgentFileList, error) {
	rel := cleanSidecarRelPath(relPath)
	reqPath := fmt.Sprintf("/internal/workspaces/%s/list?path=%s", url.PathEscape(wid), url.QueryEscape(rel))
	var out struct {
		Path    string                  `json:"path"`
		Entries []sidecarWorkspaceEntry `json:"entries"`
	}
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, &out); err != nil {
		return nil, err
	}
	entries := make([]AgentFileEntry, 0, len(out.Entries))
	for _, e := range out.Entries {
		entries = append(entries, AgentFileEntry{
			Name:  e.Name,
			Dir:   e.IsDir,
			Size:  e.Size,
			Mtime: e.ModTime,
		})
	}
	return &AgentFileList{Path: out.Path, Entries: entries}, nil
}

func (c *SidecarFSClient) ReadWorkspace(ctx context.Context, wid, relPath string) (*AgentFilePreview, error) {
	rel := cleanSidecarRelPath(relPath)
	reqPath := fmt.Sprintf("/internal/workspaces/%s/read?path=%s", url.PathEscape(wid), url.QueryEscape(rel))
	var out struct {
		Name      string `json:"name"`
		Content   string `json:"content"`
		Size      int64  `json:"size"`
		Truncated bool   `json:"truncated"`
		Binary    bool   `json:"binary"`
	}
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, &out); err != nil {
		return nil, err
	}
	return &AgentFilePreview{
		Name:      out.Name,
		Size:      out.Size,
		Text:      out.Content,
		Truncated: out.Truncated,
		Binary:    out.Binary,
	}, nil
}

func (c *SidecarFSClient) WriteWorkspace(ctx context.Context, wid, relPath, content string) error {
	rel := cleanSidecarRelPath(relPath)
	if rel == "" {
		return agentFileErr(http.StatusBadRequest, "文件路径不能为空")
	}
	return c.doJSON(ctx, http.MethodPut, "/internal/workspaces/"+url.PathEscape(wid)+"/write", map[string]string{
		"path":    rel,
		"content": content,
	}, nil)
}

func (c *SidecarFSClient) UploadWorkspaceFile(ctx context.Context, wid, dir, filename string, src io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSStreamTimeout)
	defer cancel()

	cleanDir := cleanSidecarRelPath(dir)
	cleanName := path.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		return agentFileErr(http.StatusBadRequest, "非法文件名: %s", filename)
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		var wErr error
		defer func() {
			if closeErr := mw.Close(); wErr == nil {
				wErr = closeErr
			}
			_ = pw.CloseWithError(wErr)
		}()
		if err := mw.WriteField("path", cleanDir); err != nil {
			wErr = err
			return
		}
		part, err := mw.CreateFormFile("file", cleanName)
		if err != nil {
			wErr = err
			return
		}
		if _, err := io.Copy(part, io.LimitReader(src, sidecarFSUploadMax)); err != nil {
			wErr = err
			return
		}
	}()

	req, err := c.newRequest(cctx, http.MethodPost, "/internal/workspaces/"+url.PathEscape(wid)+"/upload", pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	return nil
}

func (c *SidecarFSClient) MkdirWorkspace(ctx context.Context, wid, relPath string) error {
	rel := cleanSidecarRelPath(relPath)
	return c.doJSON(ctx, http.MethodPost, "/internal/workspaces/"+url.PathEscape(wid)+"/mkdir", map[string]string{
		"path": rel,
	}, nil)
}

func (c *SidecarFSClient) RenameWorkspace(ctx context.Context, wid, oldPath, newName string) error {
	rel := cleanSidecarRelPath(oldPath)
	if rel == "" {
		return agentFileErr(http.StatusBadRequest, "禁止重命名根目录")
	}
	if strings.ContainsAny(newName, `/\`) || newName == "" || newName == "." || newName == ".." {
		return agentFileErr(http.StatusBadRequest, "非法新文件名: %s", newName)
	}
	parent := path.Dir(rel)
	newPath := newName
	if parent != "." && parent != "" {
		newPath = parent + "/" + newName
	}
	return c.doJSON(ctx, http.MethodPost, "/internal/workspaces/"+url.PathEscape(wid)+"/rename", map[string]string{
		"old_path": rel,
		"new_path": newPath,
	}, nil)
}

func (c *SidecarFSClient) DeleteWorkspaceItem(ctx context.Context, wid, relPath string) error {
	rel := cleanSidecarRelPath(relPath)
	if rel == "" {
		return agentFileErr(http.StatusBadRequest, "禁止删除工作区根目录")
	}
	reqPath := fmt.Sprintf("/internal/workspaces/%s/item?path=%s", url.PathEscape(wid), url.QueryEscape(rel))
	return c.doJSON(ctx, http.MethodDelete, reqPath, nil, nil)
}

func (c *SidecarFSClient) StreamWorkspaceArchive(ctx context.Context, wid, relPath string, w io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSStreamTimeout)
	defer cancel()
	rel := cleanSidecarRelPath(relPath)
	reqPath := fmt.Sprintf("/internal/workspaces/%s/archive?path=%s", url.PathEscape(wid), url.QueryEscape(rel))
	req, err := c.newRequest(cctx, http.MethodGet, reqPath, nil)
	if err != nil {
		return err
	}
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

func (c *SidecarFSClient) DownloadWorkspaceToFile(ctx context.Context, wid, relPath, destPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSStreamTimeout)
	defer cancel()
	rel := cleanSidecarRelPath(relPath)
	reqPath := fmt.Sprintf("/internal/workspaces/%s/raw?path=%s", url.PathEscape(wid), url.QueryEscape(rel))
	req, err := c.newRequest(cctx, http.MethodGet, reqPath, nil)
	if err != nil {
		return err
	}
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.Body); err != nil {
		return err
	}
	return f.Close()
}

// 远程下载/预览临时缓存与目录打包注册表（确保 controller/agent_files.go 不改动即可兼容 ctx.File & StreamWorkspaceTarGz）
type remoteArchiveTarget struct {
	client       *SidecarFSClient
	wid          string
	userID       string
	relPath      string
	parentTmpDir string
	createdAt    time.Time
}

var (
	remoteDownloadMu        sync.Mutex
	remoteArchiveTargets    = make(map[string]remoteArchiveTarget)
	remoteDownloadCacheDirs = make(map[string]time.Time)
)

func cleanupRemoteDownloadTempDirs() {
	now := time.Now()
	remoteDownloadMu.Lock()
	var expired []string
	for dir, ts := range remoteDownloadCacheDirs {
		if now.Sub(ts) > remoteTmpCacheTTL {
			expired = append(expired, dir)
			delete(remoteDownloadCacheDirs, dir)
		}
	}
	for realDir, target := range remoteArchiveTargets {
		if now.Sub(target.createdAt) > remoteTmpCacheTTL {
			expired = append(expired, target.parentTmpDir)
			delete(remoteArchiveTargets, realDir)
		}
	}
	remoteDownloadMu.Unlock()
	for _, dir := range expired {
		_ = os.RemoveAll(dir)
	}
}

func (c *SidecarFSClient) prepareRemoteWorkspaceDownload(ctx context.Context, wid, relPath string) (string, fs.FileInfo, error) {
	cleanupRemoteDownloadTempDirs()
	rel := cleanSidecarRelPath(relPath)
	isDir := false
	baseName := wid
	if rel == "" {
		isDir = true
	} else {
		parent := path.Dir(rel)
		if parent == "." {
			parent = ""
		}
		targetName := path.Base(rel)
		list, err := c.ListWorkspace(ctx, wid, parent)
		if err != nil {
			return "", nil, err
		}
		found := false
		for _, entry := range list.Entries {
			if entry.Name == targetName {
				isDir = entry.Dir
				baseName = entry.Name
				found = true
				break
			}
		}
		if !found {
			return "", nil, agentFileErr(http.StatusNotFound, "文件不存在: %s", rel)
		}
	}

	safeName := filepath.Base(strings.ReplaceAll(baseName, "\\", "/"))
	if safeName == "" || safeName == "." || safeName == ".." {
		safeName = "download"
	}
	tmpDir, err := os.MkdirTemp("", "kubea-remote-ws-*")
	if err != nil {
		return "", nil, err
	}
	if isDir {
		targetDir := filepath.Join(tmpDir, safeName)
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", nil, err
		}
		info, err := os.Stat(targetDir)
		if err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", nil, err
		}
		remoteDownloadMu.Lock()
		remoteArchiveTargets[targetDir] = remoteArchiveTarget{
			client:       c,
			wid:          wid,
			userID:       sidecarUserIDFromCtx(ctx),
			relPath:      rel,
			parentTmpDir: tmpDir,
			createdAt:    time.Now(),
		}
		remoteDownloadMu.Unlock()
		return targetDir, info, nil
	}

	localFile := filepath.Join(tmpDir, safeName)
	if err := c.DownloadWorkspaceToFile(ctx, wid, rel, localFile); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", nil, err
	}
	info, err := os.Stat(localFile)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", nil, err
	}
	remoteDownloadMu.Lock()
	remoteDownloadCacheDirs[tmpDir] = time.Now()
	remoteDownloadMu.Unlock()
	return localFile, info, nil
}

func tryStreamRemoteWorkspaceTarGz(w io.Writer, dirPath string) (bool, error) {
	return tryStreamRemoteWorkspaceTarGzContext(context.Background(), w, dirPath)
}

func tryStreamRemoteWorkspaceTarGzContext(ctx context.Context, w io.Writer, dirPath string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	remoteDownloadMu.Lock()
	target, ok := remoteArchiveTargets[dirPath]
	if ok {
		delete(remoteArchiveTargets, dirPath)
	}
	remoteDownloadMu.Unlock()
	if !ok {
		return false, nil
	}
	defer func() {
		_ = os.RemoveAll(target.parentTmpDir)
	}()
	err := target.client.StreamWorkspaceArchive(withSidecarUserID(ctx, target.userID), target.wid, target.relPath, w)
	return true, err
}

// ----- Memory -----

type sidecarMemorySummary struct {
	ClaudeMd        string `json:"claude_md"`
	ClaudeMdExists  bool   `json:"claude_md_exists"`
	ClaudeMdPath    string `json:"claude_md_path"`
	MemoryDir       string `json:"memory_dir"`
	SettingsToggles struct {
		AutoMemoryEnabled bool `json:"auto_memory_enabled"`
		AutoDreamEnabled  bool `json:"auto_dream_enabled"`
	} `json:"settings_toggles"`
	Files []struct {
		Name    string `json:"name"`
		Size    int64  `json:"size"`
		ModTime string `json:"mod_time"`
		Index   bool   `json:"index"`
	} `json:"files"`
}

func (c *SidecarFSClient) GetMemorySummary(ctx context.Context) (*sidecarMemorySummary, error) {
	var out sidecarMemorySummary
	if err := c.doJSON(ctx, http.MethodGet, "/internal/memory/summary", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *SidecarFSClient) ReadClaudeMd(ctx context.Context) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/internal/memory/claude-md", nil, &out); err != nil {
		return "", err
	}
	return out.Content, nil
}

func (c *SidecarFSClient) WriteClaudeMd(ctx context.Context, content string) error {
	return c.doJSON(ctx, http.MethodPut, "/internal/memory/claude-md", map[string]string{
		"content": content,
	}, nil)
}

// The distinct endpoint prevents an older sidecar from treating a conditional write as a blind PUT.
func (c *SidecarFSClient) platformPolicy(ctx context.Context, update *PlatformPolicyUpdate) (PlatformPolicySnapshot, error) {
	var snap PlatformPolicySnapshot
	const path = "/internal/memory/platform-policy"
	var err error
	if update == nil {
		err = c.doJSON(ctx, http.MethodGet, path, nil, &snap)
	} else {
		err = c.doJSON(ctx, http.MethodPut, path, update, &snap)
	}
	if err != nil {
		return PlatformPolicySnapshot{}, err
	}
	if (!snap.Degraded && snap.EffectiveRevision < 1) || !validPolicyBody(snap.Content) || !validPolicyBody(snap.PreviousContent) {
		return PlatformPolicySnapshot{}, agentFileErr(http.StatusServiceUnavailable, "Sidecar 平台规范版本无效")
	}
	return snap, nil
}

func (c *SidecarFSClient) ReadMemoryFile(ctx context.Context, name string) (string, error) {
	var out struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/internal/memory/files/"+url.PathEscape(name), nil, &out); err != nil {
		return "", err
	}
	return out.Content, nil
}

func (c *SidecarFSClient) WriteMemoryFile(ctx context.Context, name, content string) error {
	return c.doJSON(ctx, http.MethodPut, "/internal/memory/files/"+url.PathEscape(name), map[string]string{
		"content": content,
	}, nil)
}

func (c *SidecarFSClient) DeleteMemoryFile(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/internal/memory/files/"+url.PathEscape(name), nil, nil)
}

type sidecarMemoryTogglesState struct {
	Exists            bool            `json:"exists"`
	RawJSON           json.RawMessage `json:"raw_json,omitempty"`
	AutoMemoryEnabled *bool           `json:"auto_memory_enabled"`
	AutoDreamEnabled  *bool           `json:"auto_dream_enabled"`
}

func (c *SidecarFSClient) ReadMemoryTogglesState(ctx context.Context) (*sidecarMemoryTogglesState, error) {
	var out struct {
		Exists            *bool           `json:"exists"`
		RawJSON           json.RawMessage `json:"raw_json,omitempty"`
		AutoMemoryEnabled *bool           `json:"auto_memory_enabled"`
		AutoDreamEnabled  *bool           `json:"auto_dream_enabled"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/internal/memory/settings-toggles", nil, &out); err != nil {
		return nil, err
	}
	exists := false
	if out.Exists != nil {
		exists = *out.Exists
	} else if len(bytes.TrimSpace(out.RawJSON)) > 0 || out.AutoMemoryEnabled != nil || out.AutoDreamEnabled != nil {
		exists = true
	}
	return &sidecarMemoryTogglesState{
		Exists:            exists,
		RawJSON:           append(json.RawMessage(nil), out.RawJSON...),
		AutoMemoryEnabled: out.AutoMemoryEnabled,
		AutoDreamEnabled:  out.AutoDreamEnabled,
	}, nil
}

func (c *SidecarFSClient) ReadMemoryToggles(ctx context.Context) (autoMemory, autoDream bool, err error) {
	st, err := c.ReadMemoryTogglesState(ctx)
	if err != nil {
		return false, false, err
	}
	autoMemory = true
	if st.AutoMemoryEnabled != nil {
		autoMemory = *st.AutoMemoryEnabled
	}
	if st.AutoDreamEnabled != nil {
		autoDream = *st.AutoDreamEnabled
	}
	return autoMemory, autoDream, nil
}

func (c *SidecarFSClient) WriteMemoryTogglesWithVersion(ctx context.Context, autoMemory, autoDream *bool, settingsVersion int64) error {
	body := map[string]any{}
	if autoMemory != nil {
		body["auto_memory_enabled"] = *autoMemory
	}
	if autoDream != nil {
		body["auto_dream_enabled"] = *autoDream
	}
	if settingsVersion > 0 {
		body["settings_version"] = settingsVersion
	}
	return c.doJSON(ctx, http.MethodPut, "/internal/memory/settings-toggles", body, nil)
}

func (c *SidecarFSClient) WriteMemoryToggles(ctx context.Context, autoMemory, autoDream *bool) error {
	return c.WriteMemoryTogglesWithVersion(ctx, autoMemory, autoDream, 0)
}

// ----- Skills -----

type sidecarSkillItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Files       []struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	} `json:"files"`
}

func (c *SidecarFSClient) SyncBuiltinSkills(ctx context.Context, files map[string]string, removeObsolete []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSStreamTimeout)
	defer cancel()
	if removeObsolete == nil {
		removeObsolete = []string{}
	}
	if files == nil {
		files = map[string]string{}
	}
	b, err := json.Marshal(map[string]any{
		"files":           files,
		"remove_obsolete": removeObsolete,
	})
	if err != nil {
		return err
	}
	req, err := c.newRequest(cctx, http.MethodPost, "/internal/skills/sync-builtin", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	return nil
}

func (c *SidecarFSClient) ListSkills(ctx context.Context) ([]sidecarSkillItem, error) {
	var out struct {
		Skills []sidecarSkillItem `json:"skills"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/internal/skills/list", nil, &out); err != nil {
		return nil, err
	}
	if out.Skills == nil {
		return []sidecarSkillItem{}, nil
	}
	return out.Skills, nil
}

func (c *SidecarFSClient) ReadSkillFile(ctx context.Context, name, rel string) (string, error) {
	cleanRel := cleanSidecarRelPath(rel)
	if cleanRel == "" {
		cleanRel = "SKILL.md"
	}
	reqPath := fmt.Sprintf("/internal/skills/%s/file?path=%s", url.PathEscape(name), url.QueryEscape(cleanRel))
	var out struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, &out); err != nil {
		return "", err
	}
	return out.Content, nil
}

func (c *SidecarFSClient) WriteSkillFile(ctx context.Context, name, rel, content string) error {
	cleanRel := cleanSidecarRelPath(rel)
	if cleanRel == "" {
		cleanRel = "SKILL.md"
	}
	reqPath := fmt.Sprintf("/internal/skills/%s/file", url.PathEscape(name))
	return c.doJSON(ctx, http.MethodPut, reqPath, map[string]string{
		"path":    cleanRel,
		"content": content,
	}, nil)
}

func (c *SidecarFSClient) DeleteSkill(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodDelete, "/internal/skills/"+url.PathEscape(name), nil, nil)
}

func (c *SidecarFSClient) UploadSkillFile(ctx context.Context, name, rel string, src io.Reader) error {
	cleanRel := cleanSidecarRelPath(rel)
	if cleanRel == "" {
		return agentFileErr(http.StatusBadRequest, "skill 文件相对路径不能为空")
	}
	data, err := io.ReadAll(io.LimitReader(src, sidecarFSUploadMax+1))
	if err != nil {
		return err
	}
	if len(data) > sidecarFSUploadMax {
		return agentFileErr(http.StatusBadRequest, "上传文件超过体积限制")
	}
	if utf8.Valid(data) {
		return c.WriteSkillFile(ctx, name, cleanRel, string(data))
	}
	// 非 UTF-8 二进制资源通过单条目 zip 调用 /internal/skills/upload，保持多级 rel 路径不变
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(cleanRel)
	if err != nil {
		return err
	}
	if _, err := fw.Write(data); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, sidecarFSStreamTimeout)
	defer cancel()

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		var wErr error
		defer func() {
			if closeErr := mw.Close(); wErr == nil {
				wErr = closeErr
			}
			_ = pw.CloseWithError(wErr)
		}()
		if err := mw.WriteField("name", name); err != nil {
			wErr = err
			return
		}
		if err := mw.WriteField("preserve_paths", "1"); err != nil {
			wErr = err
			return
		}
		part, err := mw.CreateFormFile("file", name+".zip")
		if err != nil {
			wErr = err
			return
		}
		if _, err := part.Write(buf.Bytes()); err != nil {
			wErr = err
			return
		}
	}()
	req, err := c.newRequest(cctx, http.MethodPost, "/internal/skills/upload", pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return parseSidecarHTTPError(resp)
	}
	logger.Debug("Sidecar 远程技能二进制资源已上传: " + name + "/" + cleanRel)
	return nil
}
