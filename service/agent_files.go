package service

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// ===== 会话工作目录文件管理（list/read/download/rename/mkdir/delete）=====
// 工作目录根 = <sessions 文件所在目录>/workspaces/<workspace_id>，与 sidecar 落文件的 cwd 相对应。

// agentFilePreviewMax 文本预览读取上限（1 MiB）
const agentFilePreviewMax = 1 << 20

// 与 sidecar 的 workspace_id 校验规则一致（sessions.json 可能被手工篡改，拼接路径/RemoveAll 前必须校验）
var agentWorkspaceIDPattern = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)

// AgentFileError 带 HTTP 状态码的文件 API 错误（controller 按 Status 写响应）
type AgentFileError struct {
	Status int
	Msg    string
}

func (e *AgentFileError) Error() string { return e.Msg }

func agentFileErr(status int, format string, args ...any) *AgentFileError {
	return &AgentFileError{Status: status, Msg: fmt.Sprintf(format, args...)}
}

// AgentFileEntry 目录项
type AgentFileEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
}

// AgentFileList 目录列表响应
type AgentFileList struct {
	Path    string           `json:"path"`
	Entries []AgentFileEntry `json:"entries"`
}

// AgentFilePreview 文本预览响应（二进制文件 text 为空、binary=true）
type AgentFilePreview struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`
}

// agentWorkspaceRoot 工作目录根 = sessions 文件所在目录/workspaces
func agentWorkspaceRoot(sessionsFile string) string {
	return filepath.Join(filepath.Dir(sessionsFile), "workspaces")
}

var agentSafeUserIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// sanitizeAgentUserID 将 user_id 规范化为无路径穿越风险的单段安全目录名（与 agent-sidecar/src/userConfigDir.ts 完全一致）。
func sanitizeAgentUserID(userID string) string {
	raw := strings.TrimSpace(userID)
	if raw == "" {
		return ""
	}
	if agentSafeUserIDPattern.MatchString(raw) && raw != "." && raw != ".." {
		return raw
	}
	mapped := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, raw)
	stem := strings.Trim(mapped, "_")
	if stem == "" {
		stem = "user"
	}
	if len(stem) > 48 {
		stem = stem[:48]
	}
	sum := sha256.Sum256([]byte(raw))
	return stem + "-" + hex.EncodeToString(sum[:])[:8]
}

// agentUserWorkspaceDir 解析按 user_id 隔离的工作目录路径；
// 若 user_id 非空，优先使用 <root>/users/<safeUserID>/<wid>，仅当用户目录不存在而旧 <root>/<wid> 存在时向后兼容回退旧路径。
func agentUserWorkspaceDir(sessionsFile, userID, wid string) string {
	base := agentWorkspaceRoot(sessionsFile)
	safeID := sanitizeAgentUserID(userID)
	legacyPath := filepath.Join(base, wid)
	if safeID == "" {
		return legacyPath
	}
	userPath := filepath.Join(base, "users", safeID, wid)
	if _, err := os.Stat(userPath); err == nil {
		return userPath
	}
	if _, err := os.Stat(legacyPath); err == nil {
		return legacyPath
	}
	return userPath
}

func (s *AgentService) validateWorkspaceSession(sessionID string) (string, string, error) {
	if s == nil || s.Sessions == nil {
		return "", "", agentFileErr(http.StatusServiceUnavailable, "session store 未初始化")
	}
	sess := s.Sessions.Get(sessionID)
	if sess == nil {
		return "", "", agentFileErr(http.StatusNotFound, "会话不存在: %s", sessionID)
	}
	if sess.WorkspaceID == "" {
		return "", "", agentFileErr(http.StatusBadRequest, "会话 %s 没有工作目录（旧会话未绑定）", sessionID)
	}
	if !agentWorkspaceIDPattern.MatchString(sess.WorkspaceID) {
		return "", "", agentFileErr(http.StatusBadRequest, "会话 %s 的 workspace_id 非法", sessionID)
	}
	return sess.WorkspaceID, strings.TrimSpace(sess.OwnerUserID), nil
}

func (s *AgentService) remoteWorkspace(sessionID string) (*SidecarFSClient, context.Context, string, error) {
	fsClient := s.remoteSidecarFS()
	if fsClient == nil {
		return nil, nil, "", nil
	}
	wid, ownerUserID, err := s.validateWorkspaceSession(sessionID)
	if err != nil {
		return nil, nil, "", err
	}
	return fsClient, withSidecarUserID(context.Background(), ownerUserID), wid, nil
}

// resolveWorkspace 校验会话并词法解析工作目录内路径：
// "../" 与绝对路径经 filepath.Clean("/"+path) 收敛回根内，再以前缀校验兜底。
func (s *AgentService) resolveWorkspace(sessionID, relPath string) (root, full string, err error) {
	wid, ownerUserID, err := s.validateWorkspaceSession(sessionID)
	if err != nil {
		return "", "", err
	}
	root = agentUserWorkspaceDir(s.cfg.SessionsFile, ownerUserID, wid)
	// 先去掉前导分隔符：Windows 上 "/"+"/../x" 会被 Clean 当成 UNC 前缀（\\..\..\x）而非收敛；
	// Linux 下 Clean("//x") 本就等于 "/x"，行为不变。
	full = filepath.Join(root, filepath.Clean("/"+strings.TrimLeft(filepath.ToSlash(relPath), "/")))
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", "", agentFileErr(http.StatusBadRequest, "路径越出工作目录: %s", relPath)
	}
	return root, full, nil
}

// evalUnderRoot 解析符号链接后重校验，确保真实路径仍在工作目录内（防 symlink 逃逸）
func evalUnderRoot(root, full string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if os.IsNotExist(err) {
			return "", agentFileErr(http.StatusNotFound, "路径不存在: %s", full)
		}
		return "", err
	}
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		if os.IsNotExist(err) {
			return "", agentFileErr(http.StatusNotFound, "路径不存在: %s", full)
		}
		return "", err
	}
	if realFull != realRoot && !strings.HasPrefix(realFull, realRoot+string(os.PathSeparator)) {
		return "", agentFileErr(http.StatusBadRequest, "路径经符号链接越出工作目录: %s", full)
	}
	return realFull, nil
}

// ListWorkspaceFiles 列目录（目录在前、按名称排序；目录不存在返回空列表而非报错）
func (s *AgentService) ListWorkspaceFiles(sessionID, relPath string) (*AgentFileList, error) {
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return nil, err
	} else if fsClient != nil {
		list, rErr := fsClient.ListWorkspace(wsCtx, wid, relPath)
		if rErr != nil {
			var fe *AgentFileError
			if errors.As(rErr, &fe) && fe.Status == http.StatusNotFound {
				return &AgentFileList{Path: cleanSidecarRelPath(relPath), Entries: []AgentFileEntry{}}, nil
			}
			return nil, rErr
		}
		return list, nil
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return nil, err
	}
	result := &AgentFileList{
		Path:    strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+relPath)), "/"),
		Entries: []AgentFileEntry{},
	}
	real, err := evalUnderRoot(root, full)
	if err != nil {
		var fe *AgentFileError
		if errors.As(err, &fe) && fe.Status == http.StatusNotFound {
			return result, nil // 工作目录尚未创建/子目录不存在 → 空列表
		}
		return nil, err
	}
	dirents, err := os.ReadDir(real)
	if err != nil {
		return nil, fmt.Errorf("读取目录失败: %w", err)
	}
	for _, d := range dirents {
		if d.Name() == ".kubea-shell-history.jsonl" {
			continue
		}
		info, err := d.Info()
		if err != nil {
			continue // 竞争删除的条目跳过
		}
		result.Entries = append(result.Entries, AgentFileEntry{
			Name:  d.Name(),
			Dir:   d.IsDir(),
			Size:  info.Size(),
			Mtime: info.ModTime().Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	sort.Slice(result.Entries, func(i, j int) bool {
		if result.Entries[i].Dir != result.Entries[j].Dir {
			return result.Entries[i].Dir
		}
		return result.Entries[i].Name < result.Entries[j].Name
	})
	return result, nil
}

// ReadWorkspaceFile 读取文本预览（至多 1 MiB；非 UTF-8 或含 NUL 视为二进制，text 返回空）
func (s *AgentService) ReadWorkspaceFile(sessionID, relPath string) (*AgentFilePreview, error) {
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return nil, err
	} else if fsClient != nil {
		return fsClient.ReadWorkspace(wsCtx, wid, relPath)
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return nil, err
	}
	real, err := evalUnderRoot(root, full)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, fmt.Errorf("读取文件信息失败: %w", err)
	}
	if info.IsDir() {
		return nil, agentFileErr(http.StatusBadRequest, "路径是目录，无法预览: %s", relPath)
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, fmt.Errorf("打开文件失败: %w", err)
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, agentFilePreviewMax+1))
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}
	preview := &AgentFilePreview{Name: info.Name(), Size: info.Size()}
	if len(buf) > agentFilePreviewMax {
		preview.Truncated = true
		buf = buf[:agentFilePreviewMax]
		// 截断可能落在 UTF-8 序列中间：去掉尾部不完整字节，避免误判为二进制
		for i := 0; i < utf8.UTFMax && len(buf) > 0 && !utf8.Valid(buf); i++ {
			buf = buf[:len(buf)-1]
		}
	}
	if !utf8.Valid(buf) || strings.ContainsRune(string(buf), 0) {
		preview.Binary = true
		return preview, nil
	}
	preview.Text = string(buf)
	return preview, nil
}

// ResolveWorkspaceDownload 解析下载目标（文件或目录的真实路径 + 文件信息）
func (s *AgentService) ResolveWorkspaceDownload(sessionID, relPath string) (string, fs.FileInfo, error) {
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return "", nil, err
	} else if fsClient != nil {
		return fsClient.prepareRemoteWorkspaceDownload(wsCtx, wid, relPath)
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return "", nil, err
	}
	real, err := evalUnderRoot(root, full)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", nil, fmt.Errorf("读取文件信息失败: %w", err)
	}
	return real, info, nil
}

// StreamWorkspaceTarGz 把目录流式打包为 tar.gz 写入 w（条目以目录名为前缀；跳过符号链接）
func StreamWorkspaceTarGz(w io.Writer, dirPath string) error {
	return StreamWorkspaceTarGzContext(context.Background(), w, dirPath)
}

// StreamWorkspaceTarGzContext 在 ctx 取消边界内流式打包目录为 tar.gz，客户端断开时中止读取与传输。
func StreamWorkspaceTarGzContext(ctx context.Context, w io.Writer, dirPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if handled, err := tryStreamRemoteWorkspaceTarGzContext(ctx, w, dirPath); handled {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	base := filepath.Dir(dirPath)
	buf := make([]byte, 32*1024)
	err := filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if d.Name() == ".kubea-shell-history.jsonl" {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil // 跳过符号链接，防止把根外内容打进包
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		for {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			n, rerr := f.Read(buf)
			if n > 0 {
				if _, werr := tw.Write(buf[:n]); werr != nil {
					return werr
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return rerr
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// RenameWorkspaceFile 同目录内重命名（new_name 必须是不含 / 的裸文件名；目标已存在则报错）
func (s *AgentService) RenameWorkspaceFile(sessionID, relPath, newName string) error {
	if newName == "" || newName == "." || newName == ".." || strings.ContainsRune(newName, '/') {
		return agentFileErr(http.StatusBadRequest, "new_name 必须是不含 / 的裸文件名（不能是 . 或 ..）: %q", newName)
	}
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return err
	} else if fsClient != nil {
		return fsClient.RenameWorkspace(wsCtx, wid, relPath, newName)
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return err
	}
	if full == root {
		return agentFileErr(http.StatusBadRequest, "不能重命名工作目录根")
	}
	real, err := evalUnderRoot(root, full)
	if err != nil {
		return err
	}
	dest := filepath.Join(filepath.Dir(real), newName)
	if _, err := os.Lstat(dest); err == nil {
		return agentFileErr(http.StatusBadRequest, "目标已存在: %s", newName)
	}
	return os.Rename(real, dest)
}

// MkdirWorkspace 在工作目录内递归创建目录（mkdir -p）
func (s *AgentService) MkdirWorkspace(sessionID, relPath string) error {
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return err
	} else if fsClient != nil {
		return fsClient.MkdirWorkspace(wsCtx, wid, relPath)
	}
	_, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return err
	}
	return os.MkdirAll(full, 0755)
}

// DeleteWorkspacePath 删除文件或目录（RemoveAll 语义：不存在不报错；拒绝删除工作目录根本身）
func (s *AgentService) DeleteWorkspacePath(sessionID, relPath string) error {
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return err
	} else if fsClient != nil {
		if cleanSidecarRelPath(relPath) == "" {
			return agentFileErr(http.StatusBadRequest, "不能删除工作目录根")
		}
		return fsClient.DeleteWorkspaceItem(wsCtx, wid, relPath)
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return err
	}
	if full == root {
		return agentFileErr(http.StatusBadRequest, "不能删除工作目录根")
	}
	// 末段不做符号链接解析（删 symlink 本身而非目标）；父目录解析后重校验防中间 symlink 逃逸
	parent, err := evalUnderRoot(root, filepath.Dir(full))
	if err != nil {
		var fe *AgentFileError
		if errors.As(err, &fe) && fe.Status == http.StatusNotFound {
			return nil // 父目录不存在 → 目标必然不存在，RemoveAll 语义为空操作
		}
		return err
	}
	return os.RemoveAll(filepath.Join(parent, filepath.Base(full)))
}

// WriteWorkspaceFile 创建或覆盖文本文件（父目录必须已存在；内容上限 1 MiB，与预览读取上限一致）
func (s *AgentService) WriteWorkspaceFile(sessionID, relPath, content string) error {
	if len(content) > agentFilePreviewMax {
		return agentFileErr(http.StatusBadRequest, "内容超过 1 MiB 上限")
	}
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return err
	} else if fsClient != nil {
		if cleanSidecarRelPath(relPath) == "" {
			return agentFileErr(http.StatusBadRequest, "path 不能为空（不能写入工作目录根本身）")
		}
		return fsClient.WriteWorkspace(wsCtx, wid, relPath, content)
	}
	root, full, err := s.resolveWorkspace(sessionID, relPath)
	if err != nil {
		return err
	}
	if full == root {
		return agentFileErr(http.StatusBadRequest, "path 不能为空（不能写入工作目录根本身）")
	}
	// 父目录必须已存在且解析后不越界（防中间 symlink 逃逸）；缺失按 400 提示先建目录
	parent, err := evalUnderRoot(root, filepath.Dir(full))
	if err != nil {
		var fe *AgentFileError
		if errors.As(err, &fe) && fe.Status == http.StatusNotFound {
			return agentFileErr(http.StatusBadRequest, "父目录不存在，请先创建: %s", filepath.Dir(relPath))
		}
		return err
	}
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return agentFileErr(http.StatusBadRequest, "父路径不是目录: %s", filepath.Dir(relPath))
	}
	target := filepath.Join(parent, filepath.Base(full))
	// 末段是符号链接时须解析重校验（Lstat 不跟随），防写到根外；目录则拒绝覆盖
	if fi, err := os.Lstat(target); err == nil {
		if fi.IsDir() {
			return agentFileErr(http.StatusBadRequest, "路径是目录，无法写入: %s", relPath)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if _, err := evalUnderRoot(root, full); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(target, []byte(content), 0644)
}

// SaveWorkspaceUpload 把上传内容流式写入 <dir>/<filename>（dir 空 = 工作目录根；
// filename 必须是不含路径分隔符的裸文件名；允许覆盖已有文件，目标是目录则拒绝）
func (s *AgentService) SaveWorkspaceUpload(sessionID, dir, filename string, src io.Reader) error {
	if filename == "" || filename == "." || filename == ".." || strings.ContainsRune(filename, '/') {
		return agentFileErr(http.StatusBadRequest, "filename 必须是不含 / 的裸文件名（不能是 . 或 ..）: %q", filename)
	}
	if fsClient, wsCtx, wid, err := s.remoteWorkspace(sessionID); err != nil {
		return err
	} else if fsClient != nil {
		return fsClient.UploadWorkspaceFile(wsCtx, wid, dir, filename, src)
	}
	root, full, err := s.resolveWorkspace(sessionID, dir)
	if err != nil {
		return err
	}
	real, err := evalUnderRoot(root, full)
	if err != nil {
		var fe *AgentFileError
		if errors.As(err, &fe) && fe.Status == http.StatusNotFound {
			return agentFileErr(http.StatusBadRequest, "目标目录不存在: %s", dir)
		}
		return err
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return agentFileErr(http.StatusBadRequest, "目标路径不是目录: %s", dir)
	}
	target := filepath.Join(real, filename)
	// 末段是符号链接时须解析重校验，防写到根外；目录则拒绝覆盖
	if fi, err := os.Lstat(target); err == nil {
		if fi.IsDir() {
			return agentFileErr(http.StatusBadRequest, "目标是目录，无法覆盖: %s", filename)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if _, err := evalUnderRoot(root, filepath.Join(full, filename)); err != nil {
				return err
			}
		}
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("创建文件失败: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(f, src); err != nil {
		return fmt.Errorf("写入文件失败: %w", err)
	}
	return nil
}
