package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// SFTPFileEntry 远程主机目录文件项
type SFTPFileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
}

// SFTPListResponse 目录列表响应
type SFTPListResponse struct {
	Path  string          `json:"path"`
	Items []SFTPFileEntry `json:"items"`
}

// SFTPReadResponse 在线读取文件响应
type SFTPReadResponse struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
	Content   string `json:"content"`
}

// HostSFTPService 基于 SSH 会话通道的远程主机文件管理服务（兼容无 sftp-server 子系统的精简节点/容器主机）
type HostSFTPService struct{}

var HostSFTP = &HostSFTPService{}

// ForbiddenRemovePaths 严禁通过远程文件管理器删除的系统级根目录
var ForbiddenRemovePaths = map[string]bool{
	"/":      true,
	"/bin":   true,
	"/boot":  true,
	"/dev":   true,
	"/etc":   true,
	"/home":  true,
	"/lib":   true,
	"/lib64": true,
	"/proc":  true,
	"/root":  true,
	"/run":   true,
	"/sbin":  true,
	"/sys":   true,
	"/tmp":   true,
	"/usr":   true,
	"/var":   true,
}

func normalizeRemotePath(p string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if trimmed == "" {
		return "/"
	}
	cleaned := path.Clean(trimmed)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned
}

// shellSingleQuote 使用 POSIX 单引号安全转义任意路径参数，杜绝命令注入
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (s *HostSFTPService) runSSHCommand(ctx context.Context, hostID string, cmd string, stdin io.Reader) ([]byte, *ResolvedHostAuth, error) {
	sshClient, resolved, _, err := HostSSH.DialHost(ctx, hostID)
	if err != nil {
		return nil, resolved, err
	}
	defer sshClient.Close()

	session, err := sshClient.NewSession()
	if err != nil {
		return nil, resolved, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer session.Close()

	if stdin != nil {
		session.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr

	if err := session.Run(cmd); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return nil, resolved, fmt.Errorf("%s", errMsg)
		}
		return nil, resolved, err
	}
	return stdout.Bytes(), resolved, nil
}

func (s *HostSFTPService) recordAudit(resolved *ResolvedHostAuth, userID, actor, clientIP, action, cmd, risk string) {
	if HostAudit == nil || resolved == nil {
		return
	}
	if risk == "" {
		risk = "normal"
	}
	uid, act := normalizeHostAuditActor(userID, actor)
	HostAudit.Append(HostAuditEntry{
		UserID:    uid,
		Actor:     act,
		ClientIP:  clientIP,
		HostID:    resolved.Host.ID,
		HostName:  resolved.Host.Name,
		HostIP:    resolved.Host.IP,
		SSHUser:   resolved.Username,
		Action:    action,
		Command:   cmd,
		RiskLevel: risk,
	})
}

// ListDir 列出远程目录下的全部文件与子目录（目录优先，按名称字母序排列）
func (s *HostSFTPService) ListDir(ctx context.Context, hostID, dirPath string) (*SFTPListResponse, error) {
	cleanDir := normalizeRemotePath(dirPath)
	quotedDir := shellSingleQuote(cleanDir)

	// 使用 GNU/BusyBox stat 输出 type|size|mtime|mode|name（将文件名置于第 5 段末尾，避免文件名含 | 破坏切分），
	// 并提供 BSD stat -f 与纯 POSIX sh 兜底，兼容精简容器与 BusyBox 节点。
	script := fmt.Sprintf(
		`cd %s || exit 1; for f in * .[!.]* ..?*; do [ -e "$f" ] || [ -L "$f" ] || continue; stat -c '%%F|%%s|%%Y|%%A|%%n' "$f" 2>/dev/null || stat -f '%%HT|%%z|%%m|%%Sp|%%N' "$f" 2>/dev/null || { if [ -d "$f" ]; then t="directory"; m="drwxr-xr-x"; s=0; else t="regular file"; m="-rw-r--r--"; s=$(wc -c < "$f" 2>/dev/null | tr -d ' ' || echo 0); fi; printf '%%s|%%s|0|%%s|%%s\n' "$t" "$s" "$m" "$f"; }; done`,
		quotedDir,
	)
	out, _, err := s.runSSHCommand(ctx, hostID, script, nil)
	if err != nil {
		return nil, fmt.Errorf("读取目录 %s 失败: %w", cleanDir, err)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	entries := make([]SFTPFileEntry, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 5)
		if len(parts) < 5 {
			continue
		}
		fileType := strings.ToLower(strings.TrimSpace(parts[0]))
		size, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		mtimeSec, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		mode := strings.TrimSpace(parts[3])
		name := parts[4]
		if name == "." || name == ".." || name == "" {
			continue
		}
		isDir := strings.Contains(fileType, "directory") || strings.HasPrefix(mode, "d")

		entries = append(entries, SFTPFileEntry{
			Name:    name,
			Path:    path.Join(cleanDir, name),
			IsDir:   isDir,
			Size:    size,
			Mode:    mode,
			ModTime: time.Unix(mtimeSec, 0).Format(time.RFC3339),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[i].Name)
	})
	return &SFTPListResponse{
		Path:  cleanDir,
		Items: entries,
	}, nil
}

// ReadFile 读取远程文本文件内容（支持 maxBytes 与 tailLines，拒绝二进制文件）
func (s *HostSFTPService) ReadFile(ctx context.Context, hostID, filePath string, maxBytes int64, tailLines int) (*SFTPReadResponse, error) {
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	cleanPath := normalizeRemotePath(filePath)
	quotedPath := shellSingleQuote(cleanPath)

	metaCmd := fmt.Sprintf(`if [ -d %s ]; then echo "IS_DIR"; exit 0; fi; if [ ! -e %s ]; then echo "NOT_FOUND"; exit 0; fi; wc -c < %s`, quotedPath, quotedPath, quotedPath)
	metaOut, _, err := s.runSSHCommand(ctx, hostID, metaCmd, nil)
	if err != nil {
		return nil, fmt.Errorf("读取文件信息失败: %w", err)
	}
	metaStr := strings.TrimSpace(string(metaOut))
	if metaStr == "IS_DIR" {
		return nil, fmt.Errorf("路径 %s 是目录而非文件", cleanPath)
	}
	if metaStr == "NOT_FOUND" {
		return nil, fmt.Errorf("打开文件 %s 失败: %w", cleanPath, os.ErrNotExist)
	}
	fileSize, _ := strconv.ParseInt(metaStr, 10, 64)

	var readCmd string
	truncated := false
	if tailLines > 0 {
		readCmd = fmt.Sprintf("tail -n %d < %s | head -c %d", tailLines, quotedPath, maxBytes)
	} else if fileSize > maxBytes {
		truncated = true
		readCmd = fmt.Sprintf("head -c %d < %s", maxBytes, quotedPath)
	} else {
		readCmd = fmt.Sprintf("cat < %s", quotedPath)
	}

	data, _, err := s.runSSHCommand(ctx, hostID, readCmd, nil)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}
	if int64(len(data)) > maxBytes {
		data = data[:maxBytes]
		truncated = true
	}
	if fileSize > int64(len(data)) {
		truncated = true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("检测到二进制文件，不支持在线文本预览与编辑")
	}
	if !utf8.Valid(data) {
		// 若因按字节截断恰巧切在多字节 UTF-8 字符中间，剥离末尾不完整字节后再校验
		for len(data) > 0 && !utf8.Valid(data) {
			data = data[:len(data)-1]
		}
		if len(data) == 0 && fileSize > 0 {
			return nil, fmt.Errorf("检测到非 UTF-8 文本编码文件，不支持在线文本编辑")
		}
	}
	if fileSize == 0 && len(data) > 0 {
		fileSize = int64(len(data))
	}
	return &SFTPReadResponse{
		Path:      cleanPath,
		Size:      fileSize,
		Truncated: truncated,
		Content:   string(data),
	}, nil
}

// WriteFile 在线保存文本内容到远程文件
func (s *HostSFTPService) WriteFile(ctx context.Context, hostID, filePath, content, clientIP string) error {
	return s.WriteFileWithActor(ctx, hostID, filePath, content, "", "", clientIP)
}

// WriteFileWithActor 在线保存文本内容到远程文件并记录真实操作者审计信息
func (s *HostSFTPService) WriteFileWithActor(ctx context.Context, hostID, filePath, content, userID, actor, clientIP string) error {
	cleanPath := normalizeRemotePath(filePath)
	if ForbiddenRemovePaths[cleanPath] {
		return fmt.Errorf("禁止覆盖系统级路径 %s", cleanPath)
	}
	quotedPath := shellSingleQuote(cleanPath)
	_, resolved, err := s.runSSHCommand(ctx, hostID, fmt.Sprintf("cat > %s", quotedPath), strings.NewReader(content))
	if err != nil {
		return fmt.Errorf("写入文件 %s 失败: %w", cleanPath, err)
	}
	s.recordAudit(resolved, userID, actor, clientIP, "sftp_write", fmt.Sprintf("write %s (%d bytes)", cleanPath, len(content)), "normal")
	return nil
}

// UploadFile 上传文件流到远程目录
func (s *HostSFTPService) UploadFile(ctx context.Context, hostID, destDir, fileName string, r io.Reader, size int64, clientIP string) (string, error) {
	return s.UploadFileWithActor(ctx, hostID, destDir, fileName, r, size, "", "", clientIP)
}

// UploadFileWithActor 上传文件流到远程目录并记录真实操作者审计信息
func (s *HostSFTPService) UploadFileWithActor(ctx context.Context, hostID, destDir, fileName string, r io.Reader, size int64, userID, actor, clientIP string) (string, error) {
	cleanDir := normalizeRemotePath(destDir)
	baseName := path.Base(strings.TrimSpace(strings.ReplaceAll(fileName, "\\", "/")))
	if baseName == "" || baseName == "." || baseName == "/" {
		return "", fmt.Errorf("文件名非法")
	}
	targetPath := path.Join(cleanDir, baseName)
	quotedTarget := shellSingleQuote(targetPath)

	_, resolved, err := s.runSSHCommand(ctx, hostID, fmt.Sprintf("cat > %s", quotedTarget), r)
	if err != nil {
		return "", fmt.Errorf("上传文件失败: %w", err)
	}
	s.recordAudit(resolved, userID, actor, clientIP, "sftp_upload", fmt.Sprintf("upload %s (%d bytes)", targetPath, size), "normal")
	return targetPath, nil
}

// DownloadFile 将远程文件直接流式写入 w
func (s *HostSFTPService) DownloadFile(ctx context.Context, hostID, filePath string, w io.Writer) error {
	cleanPath := normalizeRemotePath(filePath)
	quotedPath := shellSingleQuote(cleanPath)

	metaCmd := fmt.Sprintf(`if [ -d %s ]; then echo "IS_DIR"; exit 0; fi; if [ ! -e %s ]; then echo "NOT_FOUND"; exit 0; fi; wc -c < %s`, quotedPath, quotedPath, quotedPath)
	metaOut, _, err := s.runSSHCommand(ctx, hostID, metaCmd, nil)
	if err != nil {
		return fmt.Errorf("读取文件信息失败: %w", err)
	}
	metaStr := strings.TrimSpace(string(metaOut))
	if metaStr == "IS_DIR" {
		return fmt.Errorf("不支持直接下载文件夹，请选择具体文件")
	}
	if metaStr == "NOT_FOUND" {
		return os.ErrNotExist
	}

	sshClient, _, _, err := HostSSH.DialHost(ctx, hostID)
	if err != nil {
		return err
	}
	defer sshClient.Close()

	session, err := sshClient.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	session.Stdout = w
	return session.Run(fmt.Sprintf("cat -- %s", quotedPath))
}

// Mkdir 创建远程目录（含父目录）
func (s *HostSFTPService) Mkdir(ctx context.Context, hostID, dirPath, clientIP string) error {
	return s.MkdirWithActor(ctx, hostID, dirPath, "", "", clientIP)
}

// MkdirWithActor 创建远程目录并记录真实操作者审计信息
func (s *HostSFTPService) MkdirWithActor(ctx context.Context, hostID, dirPath, userID, actor, clientIP string) error {
	cleanPath := normalizeRemotePath(dirPath)
	_, resolved, err := s.runSSHCommand(ctx, hostID, fmt.Sprintf("mkdir -p -- %s", shellSingleQuote(cleanPath)), nil)
	if err != nil {
		return err
	}
	s.recordAudit(resolved, userID, actor, clientIP, "sftp_mkdir", "mkdir -p "+cleanPath, "normal")
	return nil
}

// Rename 重命名或移动远程文件/目录
func (s *HostSFTPService) Rename(ctx context.Context, hostID, oldPath, newPath, clientIP string) error {
	return s.RenameWithActor(ctx, hostID, oldPath, newPath, "", "", clientIP)
}

// RenameWithActor 重命名或移动远程文件/目录并记录真实操作者审计信息
func (s *HostSFTPService) RenameWithActor(ctx context.Context, hostID, oldPath, newPath, userID, actor, clientIP string) error {
	cleanOld := normalizeRemotePath(oldPath)
	cleanNew := normalizeRemotePath(newPath)
	if ForbiddenRemovePaths[cleanOld] || ForbiddenRemovePaths[cleanNew] {
		return fmt.Errorf("禁止移动系统关键目录")
	}
	_, resolved, err := s.runSSHCommand(ctx, hostID, fmt.Sprintf("mv -- %s %s", shellSingleQuote(cleanOld), shellSingleQuote(cleanNew)), nil)
	if err != nil {
		return err
	}
	s.recordAudit(resolved, userID, actor, clientIP, "sftp_rename", fmt.Sprintf("mv %s -> %s", cleanOld, cleanNew), "normal")
	return nil
}

// Remove 删除远程文件或目录（严禁删除系统级根目录）
func (s *HostSFTPService) Remove(ctx context.Context, hostID, targetPath, clientIP string) error {
	return s.RemoveWithActor(ctx, hostID, targetPath, "", "", clientIP)
}

// RemoveWithActor 删除远程文件或目录并记录真实操作者审计信息
func (s *HostSFTPService) RemoveWithActor(ctx context.Context, hostID, targetPath, userID, actor, clientIP string) error {
	cleanPath := normalizeRemotePath(targetPath)
	if ForbiddenRemovePaths[cleanPath] {
		return fmt.Errorf("安全策略拦截：严禁删除系统关键目录 %s", cleanPath)
	}
	_, resolved, err := s.runSSHCommand(ctx, hostID, fmt.Sprintf("rm -rf -- %s", shellSingleQuote(cleanPath)), nil)
	if err != nil {
		return err
	}
	s.recordAudit(resolved, userID, actor, clientIP, "sftp_delete", "rm -rf "+cleanPath, "warning")
	return nil
}
