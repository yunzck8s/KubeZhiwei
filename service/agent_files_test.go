package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// 构造一个不依赖全局单例的文件测试服务（data 目录用临时目录）
func newFileTestService(t *testing.T) (*AgentService, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.AgentConfig{SessionsFile: filepath.Join(dir, "agent_sessions.json")}
	store, err := NewAgentSessionStore(cfg.SessionsFile)
	if err != nil {
		t.Fatalf("创建 session store 失败: %v", err)
	}
	return &AgentService{cfg: cfg, Sessions: store}, dir
}

// 建会话（新会话应自动分配 workspace_id）并在磁盘上创建工作目录
func newWorkspaceSession(t *testing.T, s *AgentService, dataDir string) (*AgentSession, string) {
	t.Helper()
	sess := s.Sessions.Create("文件测试", "", "p1", "deepseek", "m", AgentEffortHigh)
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(sess.WorkspaceID) {
		t.Fatalf("新会话应分配 8 位小写十六进制 workspace_id: %q", sess.WorkspaceID)
	}
	ws := filepath.Join(dataDir, "workspaces", sess.WorkspaceID)
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatal(err)
	}
	return sess, ws
}

func writeWorkspaceFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
}

func assertFileErrStatus(t *testing.T, err error, status int) {
	t.Helper()
	var fe *AgentFileError
	if !errors.As(err, &fe) {
		t.Fatalf("应为 AgentFileError，实际: %v", err)
	}
	if fe.Status != status {
		t.Fatalf("状态码应为 %d，实际 %d（%v）", status, fe.Status, err)
	}
}

// 会话绑定 workspace_id：Chat 新建会话时生成并透传给 sidecar；旧会话（无 workspace_id）省略该字段
func TestAgentChatWorkspaceBinding(t *testing.T) {
	var gotPayload map[string]any
	sidecar := newMockSidecar(t, "test-token", func(p map[string]any) { gotPayload = p })
	defer sidecar.Close()
	s := setupChatTestService(t, sidecar.URL)
	p, _ := s.Providers.Create(AgentProvider{Template: AgentTemplateDeepseek, APIKey: "sk-key-1"})
	_ = s.Providers.UpdateSettings(AgentSceneSettings{
		ChatDefault: AgentModelRef{ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh},
	})

	if _, err := collectEvents(s, &AgentChatRequest{Message: "hi", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	sess := s.Sessions.List()[0]
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(sess.WorkspaceID) {
		t.Fatalf("workspace_id 应为 8 位小写十六进制: %q", sess.WorkspaceID)
	}
	if gotPayload["workspace_id"] != sess.WorkspaceID {
		t.Fatalf("sidecar payload 应带 workspace_id: %v", gotPayload)
	}

	// 第二轮复用同一会话，workspace_id 保持一致
	if _, err := collectEvents(s, &AgentChatRequest{SessionID: sess.ID, Message: "again", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	if gotPayload["workspace_id"] != sess.WorkspaceID {
		t.Fatalf("续聊应保持同一 workspace_id: %v", gotPayload["workspace_id"])
	}

	// 旧会话（无 workspace_id）：payload 省略该字段，sidecar 走旧行为
	s.Sessions.mu.Lock()
	s.Sessions.sessions[sess.ID].WorkspaceID = ""
	s.Sessions.mu.Unlock()
	if _, err := collectEvents(s, &AgentChatRequest{SessionID: sess.ID, Message: "old session", ProviderID: p.ID, ModelID: "deepseek-v4-pro", Effort: AgentEffortHigh}); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotPayload["workspace_id"]; ok {
		t.Fatalf("无 workspace_id 的旧会话不应下发该字段: %v", gotPayload)
	}
}

// 目录列表：目录在前、按名称排序；不存在的目录返回空列表
func TestAgentFilesList(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(ws, "b.txt"), []byte("b"))
	writeWorkspaceFile(t, filepath.Join(ws, "a.txt"), []byte("aa"))
	writeWorkspaceFile(t, filepath.Join(ws, "logs", "x.log"), []byte("x"))

	list, err := s.ListWorkspaceFiles(sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if list.Path != "" || len(list.Entries) != 3 {
		t.Fatalf("根目录列表错误: %+v", list)
	}
	// logs（目录）排最前，然后 a.txt / b.txt 按名称排序
	names := []string{list.Entries[0].Name, list.Entries[1].Name, list.Entries[2].Name}
	if names[0] != "logs" || !list.Entries[0].Dir {
		t.Fatalf("目录应排最前: %v", names)
	}
	if names[1] != "a.txt" || names[2] != "b.txt" {
		t.Fatalf("文件应按名称排序: %v", names)
	}
	if list.Entries[1].Dir || list.Entries[1].Size != 2 || list.Entries[1].Mtime == "" {
		t.Fatalf("条目字段错误: %+v", list.Entries[1])
	}

	sub, err := s.ListWorkspaceFiles(sess.ID, "logs")
	if err != nil || sub.Path != "logs" || len(sub.Entries) != 1 || sub.Entries[0].Name != "x.log" {
		t.Fatalf("子目录列表错误: %+v err=%v", sub, err)
	}

	// 不存在的目录 → 空列表，不报错
	empty, err := s.ListWorkspaceFiles(sess.ID, "no-such-dir")
	if err != nil || len(empty.Entries) != 0 {
		t.Fatalf("不存在的目录应返回空列表: %+v err=%v", empty, err)
	}
}

// 文本预览：正常读取 / 截断 / 二进制标记 / 目录与非存在路径报错
func TestAgentFilesRead(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(ws, "hello.txt"), []byte("你好，kubea"))
	writeWorkspaceFile(t, filepath.Join(ws, "bin.dat"), []byte{'P', 'K', 0x00, 0x01, 0xff})

	pv, err := s.ReadWorkspaceFile(sess.ID, "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Name != "hello.txt" || pv.Size != int64(len("你好，kubea")) || pv.Text != "你好，kubea" || pv.Truncated || pv.Binary {
		t.Fatalf("文本预览错误: %+v", pv)
	}

	// 超过 1 MiB 截断
	writeWorkspaceFile(t, filepath.Join(ws, "big.txt"), bytes.Repeat([]byte("x"), agentFilePreviewMax+100))
	pv, err = s.ReadWorkspaceFile(sess.ID, "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !pv.Truncated || len(pv.Text) != agentFilePreviewMax || pv.Binary {
		t.Fatalf("截断预览错误: truncated=%v len=%d", pv.Truncated, len(pv.Text))
	}

	// 含 NUL → 二进制，text 为空
	pv, err = s.ReadWorkspaceFile(sess.ID, "bin.dat")
	if err != nil {
		t.Fatal(err)
	}
	if !pv.Binary || pv.Text != "" {
		t.Fatalf("二进制文件应 text 为空: %+v", pv)
	}

	// 目录 → 400；不存在 → 404
	if _, err := s.ReadWorkspaceFile(sess.ID, ""); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("目录预览应报错")
	}
	if _, err := s.ReadWorkspaceFile(sess.ID, "nope.txt"); err != nil {
		assertFileErrStatus(t, err, http.StatusNotFound)
	} else {
		t.Fatal("不存在的文件应报错")
	}
}

// 下载：文件直接解析真实路径；目录流式打 tar.gz（条目带目录名前缀，符号链接跳过）
func TestAgentFilesDownload(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(ws, "report.md"), []byte("# 报告"))
	writeWorkspaceFile(t, filepath.Join(ws, "logs", "a.log"), []byte("aaa"))
	writeWorkspaceFile(t, filepath.Join(ws, "logs", "sub", "b.log"), []byte("bb"))
	// 指向根外的符号链接不应被打进包
	outside := t.TempDir()
	writeWorkspaceFile(t, filepath.Join(outside, "secret.txt"), []byte("top-secret"))
	if err := os.Symlink(outside, filepath.Join(ws, "logs", "evil")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}

	// 文件下载
	real, info, err := s.ResolveWorkspaceDownload(sess.ID, "report.md")
	if err != nil || info.IsDir() || info.Name() != "report.md" {
		t.Fatalf("文件下载解析错误: %v %v %v", real, info, err)
	}
	content, err := os.ReadFile(real)
	if err != nil || string(content) != "# 报告" {
		t.Fatalf("文件内容错误: %q err=%v", content, err)
	}

	// 目录下载 → tar.gz
	realDir, info, err := s.ResolveWorkspaceDownload(sess.ID, "logs")
	if err != nil || !info.IsDir() {
		t.Fatalf("目录下载解析错误: %v", err)
	}
	var buf bytes.Buffer
	if err := StreamWorkspaceTarGz(&buf, realDir); err != nil {
		t.Fatalf("tar.gz 打包失败: %v", err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			data, _ := io.ReadAll(tr)
			files[hdr.Name] = string(data)
		} else {
			files[hdr.Name] = "<non-regular>"
		}
	}
	if files["logs/a.log"] != "aaa" || files["logs/sub/b.log"] != "bb" {
		t.Fatalf("tar 条目错误: %v", files)
	}
	for name := range files {
		if strings.Contains(name, "evil") {
			t.Fatalf("符号链接不应打进包: %v", files)
		}
	}
}

// 路径安全：../ 与绝对路径收敛回根内（读不到根外文件）；符号链接逃逸一律拒绝
func TestAgentFilesPathTraversal(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	// 根外哨兵文件（data 目录下、workspaces 之外）
	writeWorkspaceFile(t, filepath.Join(dataDir, "secret.txt"), []byte("top-secret"))

	// ../ 与绝对路径经 Clean("/"+path) 收敛回根内 → 目标不存在，而非读到根外内容
	for _, p := range []string{"../../secret.txt", "../../../etc/passwd", "/../../secret.txt", "/etc/passwd"} {
		_, err := s.ReadWorkspaceFile(sess.ID, p)
		if err == nil {
			t.Fatalf("路径 %q 不应读取成功", p)
		}
		assertFileErrStatus(t, err, http.StatusNotFound)
	}

	// 符号链接逃逸：workspace 内 symlink → 根外目录/文件
	if err := os.Symlink(dataDir, filepath.Join(ws, "evil")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows 环境无符号链接权限，已验证词法穿越收敛，跳过 symlink 逃逸段: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dataDir, "secret.txt"), filepath.Join(ws, "evilfile")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListWorkspaceFiles(sess.ID, "evil"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("list 经符号链接越界应报错")
	}
	if _, err := s.ReadWorkspaceFile(sess.ID, "evil/secret.txt"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("read 经符号链接越界应报错")
	}
	if _, err := s.ReadWorkspaceFile(sess.ID, "evilfile"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("read 符号链接文件越界应报错")
	}
	if _, _, err := s.ResolveWorkspaceDownload(sess.ID, "evil"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("download 经符号链接越界应报错")
	}

	// 指向根内的符号链接是允许的
	if err := os.MkdirAll(filepath.Join(ws, "real"), 0755); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, filepath.Join(ws, "real", "in.txt"), []byte("in"))
	if err := os.Symlink("real", filepath.Join(ws, "link-in")); err != nil {
		t.Fatal(err)
	}
	if pv, err := s.ReadWorkspaceFile(sess.ID, "link-in/in.txt"); err != nil || pv.Text != "in" {
		t.Fatalf("根内符号链接应可读: %+v err=%v", pv, err)
	}
}

// 各种穿越写法：resolveWorkspace 要么报错，要么落在工作目录内；读取绝不成功
func TestAgentFilesResolveTraversalInputs(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, _ := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(dataDir, "secret.txt"), []byte("top-secret"))

	inputs := []string{
		"../", "../../secret.txt", "..\\..\\secret.txt", "/../../secret.txt", "//../../secret.txt",
		"\\..\\..\\secret.txt", "\\\\..\\..\\secret.txt", "%2e%2e%2f%2e%2e%2fsecret.txt", "%2e%2e%5c%2e%2e%5csecret.txt",
		"C:\\Windows\\win.ini", "C:/Windows/win.ini", "/etc/passwd", "\\\\host\\share\\x", "//host/share/x",
		"a/..\\../..\\secret.txt", "a\\../../../secret.txt", "..../secret.txt", "../secret.txt. ", "../../secret.txt.", "../../secret.txt ",
	}
	for _, p := range inputs {
		root, full, err := s.resolveWorkspace(sess.ID, p)
		if err == nil && full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
			t.Errorf("路径 %q 解析到根外: %s", p, full)
		}
		if pv, rErr := s.ReadWorkspaceFile(sess.ID, p); rErr == nil && strings.Contains(pv.Text, "top-secret") {
			t.Errorf("路径 %q 读到了根外内容", p)
		}
	}
}

// 重命名：裸文件名校验；同目录改名；目标已存在报错
func TestAgentFilesRename(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(ws, "sub", "old.txt"), []byte("data"))
	writeWorkspaceFile(t, filepath.Join(ws, "sub", "exist.txt"), []byte("x"))

	for _, bad := range []string{"", ".", "..", "a/b", "../x"} {
		if err := s.RenameWorkspaceFile(sess.ID, "sub/old.txt", bad); err != nil {
			assertFileErrStatus(t, err, http.StatusBadRequest)
		} else {
			t.Fatalf("非法 new_name %q 应报错", bad)
		}
	}
	if err := s.RenameWorkspaceFile(sess.ID, "sub/old.txt", "exist.txt"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("目标已存在应报错")
	}
	if err := s.RenameWorkspaceFile(sess.ID, "sub/old.txt", "new.txt"); err != nil {
		t.Fatalf("重命名失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "sub", "old.txt")); !os.IsNotExist(err) {
		t.Fatal("旧文件应不存在")
	}
	if data, err := os.ReadFile(filepath.Join(ws, "sub", "new.txt")); err != nil || string(data) != "data" {
		t.Fatalf("新文件内容错误: %q err=%v", data, err)
	}
	if err := s.RenameWorkspaceFile(sess.ID, "sub/nope.txt", "x.txt"); err != nil {
		assertFileErrStatus(t, err, http.StatusNotFound)
	} else {
		t.Fatal("重命名不存在的文件应报 404")
	}
}

// mkdir -p 与删除（RemoveAll 语义：不存在不报错；根目录拒绝删除）
func TestAgentFilesMkdirDelete(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)

	if err := s.MkdirWorkspace(sess.ID, "a/b/c"); err != nil {
		t.Fatalf("mkdir -p 失败: %v", err)
	}
	if info, err := os.Stat(filepath.Join(ws, "a", "b", "c")); err != nil || !info.IsDir() {
		t.Fatalf("目录应已创建: %v", err)
	}

	writeWorkspaceFile(t, filepath.Join(ws, "a", "b", "f.txt"), []byte("f"))
	if err := s.DeleteWorkspacePath(sess.ID, "a/b"); err != nil {
		t.Fatalf("删除目录失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "a", "b")); !os.IsNotExist(err) {
		t.Fatal("目录应已删除")
	}
	// 不存在 → 空操作不报错；根目录 → 400
	if err := s.DeleteWorkspacePath(sess.ID, "no-such"); err != nil {
		t.Fatalf("删除不存在路径应为空操作: %v", err)
	}
	if err := s.DeleteWorkspacePath(sess.ID, ""); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("删除工作目录根应报错")
	}
}

// 会话级校验：会话不存在 404；旧会话无 workspace_id 400
func TestAgentFilesSessionGuards(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, _ := newWorkspaceSession(t, s, dataDir)

	if _, err := s.ListWorkspaceFiles("s-not-exist", ""); err != nil {
		assertFileErrStatus(t, err, http.StatusNotFound)
	} else {
		t.Fatal("会话不存在应报 404")
	}

	// 模拟旧会话：抹掉 workspace_id
	s.Sessions.mu.Lock()
	s.Sessions.sessions[sess.ID].WorkspaceID = ""
	s.Sessions.mu.Unlock()
	if _, err := s.ListWorkspaceFiles(sess.ID, ""); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("无工作目录的会话应报 400")
	}
}

// 删除会话级联清理工作目录；无 workspace_id 的旧会话删除不报错
func TestAgentSessionDeleteCascadesWorkspace(t *testing.T) {
	dir := t.TempDir()
	store, err := NewAgentSessionStore(filepath.Join(dir, "agent_sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := store.Create("级联测试", "", "p1", "deepseek", "m", AgentEffortHigh)
	ws := filepath.Join(dir, "workspaces", sess.WorkspaceID)
	writeWorkspaceFile(t, filepath.Join(ws, "sub", "f.txt"), []byte("x"))

	store.Delete(sess.ID)
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("工作目录应被级联删除: %v", err)
	}
	if got := store.Get(sess.ID); got != nil {
		t.Fatal("会话记录应已删除")
	}

	// 旧会话（无 workspace_id）：删除不报错、不碰磁盘
	old := store.Create("旧会话", "", "p1", "deepseek", "m", AgentEffortHigh)
	store.mu.Lock()
	store.sessions[old.ID].WorkspaceID = ""
	store.mu.Unlock()
	store.Delete(old.ID)
	if got := store.Get(old.ID); got != nil {
		t.Fatal("旧会话记录应已删除")
	}
}

// 写入文本文件：创建/覆盖回读；父目录缺失 400；根目录拒绝；路径穿越收敛回根内；symlink 逃逸拒绝；超 1 MiB 拒绝
func TestAgentFilesWrite(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)

	// 创建 + 读回
	if err := s.WriteWorkspaceFile(sess.ID, "a.txt", "你好"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if pv, err := s.ReadWorkspaceFile(sess.ID, "a.txt"); err != nil || pv.Text != "你好" {
		t.Fatalf("读回内容错误: %+v err=%v", pv, err)
	}
	// 覆盖
	if err := s.WriteWorkspaceFile(sess.ID, "a.txt", "v2"); err != nil {
		t.Fatalf("覆盖失败: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(data) != "v2" {
		t.Fatalf("覆盖后内容错误: %q", data)
	}
	// 子目录写入（父目录已存在）
	if err := s.MkdirWorkspace(sess.ID, "sub"); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteWorkspaceFile(sess.ID, "sub/b.txt", "b"); err != nil {
		t.Fatalf("子目录写入失败: %v", err)
	}

	// 父目录不存在 → 400
	if err := s.WriteWorkspaceFile(sess.ID, "no-such-dir/c.txt", "c"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("父目录不存在应报错")
	}
	// 空路径/根目录 → 400
	for _, p := range []string{"", "."} {
		if err := s.WriteWorkspaceFile(sess.ID, p, "x"); err != nil {
			assertFileErrStatus(t, err, http.StatusBadRequest)
		} else {
			t.Fatalf("写入根目录 %q 应报错", p)
		}
	}
	// 目标是目录 → 400
	if err := s.WriteWorkspaceFile(sess.ID, "sub", "x"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("目标是目录应报错")
	}
	// 超 1 MiB → 400
	if err := s.WriteWorkspaceFile(sess.ID, "big.txt", strings.Repeat("x", agentFilePreviewMax+1)); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("超 1 MiB 应报错")
	}
	// ../ 与绝对路径收敛回根内：写到的仍是根内目标（不会落到根外）
	writeWorkspaceFile(t, filepath.Join(dataDir, "secret.txt"), []byte("top-secret"))
	if err := s.WriteWorkspaceFile(sess.ID, "../../secret.txt", "pwned"); err != nil {
		t.Fatalf("穿越路径应收敛回根内写入: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dataDir, "secret.txt")); string(data) != "top-secret" {
		t.Fatal("根外文件不应被改动")
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "secret.txt")); string(data) != "pwned" {
		t.Fatalf("根内收敛目标内容错误: %q", data)
	}
	// symlink 逃逸：workspace 内 symlink → 根外文件，写入拒绝
	outside := t.TempDir()
	writeWorkspaceFile(t, filepath.Join(outside, "evil.txt"), []byte("e"))
	if err := os.Symlink(filepath.Join(outside, "evil.txt"), filepath.Join(ws, "link-out")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows 环境无符号链接权限，已验证写入与词法穿越，跳过 symlink 逃逸段: %v", err)
		}
		t.Fatal(err)
	}
	if err := s.WriteWorkspaceFile(sess.ID, "link-out", "pwned"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("经符号链接越界写入应报错")
	}
	// 经 symlink 的中间目录逃逸也拒绝
	if err := os.Symlink(outside, filepath.Join(ws, "evil-dir")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows 环境无符号链接权限，已验证上传与词法穿越，跳过 symlink 逃逸段: %v", err)
		}
		t.Fatal(err)
	}
	if err := s.WriteWorkspaceFile(sess.ID, "evil-dir/new.txt", "x"); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("经符号链接目录越界写入应报错")
	}
}

// 上传：流式写入回读；裸文件名校验；目录缺失 400；目标是目录拒绝；路径穿越收敛
func TestAgentFilesUpload(t *testing.T) {
	s, dataDir := newFileTestService(t)
	sess, ws := newWorkspaceSession(t, s, dataDir)
	writeWorkspaceFile(t, filepath.Join(dataDir, "secret.txt"), []byte("top-secret"))

	// 上传到根目录 + 读回
	if err := s.SaveWorkspaceUpload(sess.ID, "", "up.txt", strings.NewReader("上传内容")); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if pv, err := s.ReadWorkspaceFile(sess.ID, "up.txt"); err != nil || pv.Text != "上传内容" {
		t.Fatalf("读回内容错误: %+v err=%v", pv, err)
	}
	// 覆盖已存在文件
	if err := s.SaveWorkspaceUpload(sess.ID, "", "up.txt", strings.NewReader("v2")); err != nil {
		t.Fatalf("覆盖上传失败: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "up.txt")); string(data) != "v2" {
		t.Fatalf("覆盖后内容错误: %q", data)
	}
	// 上传到子目录
	if err := s.MkdirWorkspace(sess.ID, "sub"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWorkspaceUpload(sess.ID, "sub", "f.bin", strings.NewReader("bin")); err != nil {
		t.Fatalf("子目录上传失败: %v", err)
	}

	// 非法文件名 → 400
	for _, name := range []string{"", ".", "..", "a/b", "../x"} {
		if err := s.SaveWorkspaceUpload(sess.ID, "", name, strings.NewReader("x")); err != nil {
			assertFileErrStatus(t, err, http.StatusBadRequest)
		} else {
			t.Fatalf("非法文件名 %q 应报错", name)
		}
	}
	// 目标目录不存在 → 400
	if err := s.SaveWorkspaceUpload(sess.ID, "no-such-dir", "f.txt", strings.NewReader("x")); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("目标目录不存在应报错")
	}
	// 目标是已存在目录 → 400
	if err := s.SaveWorkspaceUpload(sess.ID, "", "sub", strings.NewReader("x")); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("目标是目录应报错")
	}
	// 目录参数穿越：收敛回根内，写不到根外
	if err := s.SaveWorkspaceUpload(sess.ID, "../../..", "escape.txt", strings.NewReader("x")); err != nil {
		t.Fatalf("目录穿越应收敛回根内: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "escape.txt")); string(data) != "x" {
		t.Fatal("穿越收敛后应落在工作目录根")
	}
	// symlink 逃逸：dir 指向根外 → 400
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "evil-dir")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows 环境无符号链接权限，已验证上传与词法穿越，跳过 symlink 逃逸段: %v", err)
		}
		t.Fatal(err)
	}
	if err := s.SaveWorkspaceUpload(sess.ID, "evil-dir", "x.txt", strings.NewReader("x")); err != nil {
		assertFileErrStatus(t, err, http.StatusBadRequest)
	} else {
		t.Fatal("经符号链接目录越界上传应报错")
	}
}

func TestAgentUserWorkspaceIsolationLegacyFallbackAndDelete(t *testing.T) {
	// 1. sanitizeAgentUserID matches sidecar userConfigDir.ts
	if sanitizeAgentUserID("u-alice") != "u-alice" || sanitizeAgentUserID("") != "" {
		t.Fatalf("unexpected sanitizeAgentUserID basic output: %q", sanitizeAgentUserID("u-alice"))
	}
	if sanitizeAgentUserID("alice:ops") == sanitizeAgentUserID("alice_ops") {
		t.Fatalf("sanitizeAgentUserID must prevent delimiter collision")
	}
	if strings.Contains(sanitizeAgentUserID("../../etc/passwd"), "..") || strings.Contains(sanitizeAgentUserID("../../etc/passwd"), "/") {
		t.Fatalf("sanitizeAgentUserID must neutralize path traversal")
	}

	// 2. Per-user workspace isolation + legacy fallback
	s, dataDir := newFileTestService(t)
	aliceSess := s.Sessions.CreateWithOwner("u-alice", "alice ws", "", "p1", "deepseek", "m", AgentEffortHigh)
	bobSess := s.Sessions.CreateWithOwner("u-bob", "bob ws", "", "p1", "deepseek", "m", AgentEffortHigh)

	aliceUserWS := filepath.Join(dataDir, "workspaces", "users", "u-alice", aliceSess.WorkspaceID)
	writeWorkspaceFile(t, filepath.Join(aliceUserWS, "plan.md"), []byte("alice-only"))
	if pv, err := s.ReadWorkspaceFile(aliceSess.ID, "plan.md"); err != nil || pv.Text != "alice-only" {
		t.Fatalf("expected user-isolated workspace read, got %+v err=%v", pv, err)
	}
	// Legacy fallback when user dir does not exist yet
	bobLegacyWS := filepath.Join(dataDir, "workspaces", bobSess.WorkspaceID)
	writeWorkspaceFile(t, filepath.Join(bobLegacyWS, "legacy.txt"), []byte("old-data"))
	if pv, err := s.ReadWorkspaceFile(bobSess.ID, "legacy.txt"); err != nil || pv.Text != "old-data" {
		t.Fatalf("expected legacy workspace fallback read, got %+v err=%v", pv, err)
	}

	// Delete cleans up both user-isolated and legacy directories
	s.Sessions.Delete(aliceSess.ID)
	if _, err := os.Stat(aliceUserWS); !os.IsNotExist(err) {
		t.Fatalf("user-isolated workspace should be deleted: %v", err)
	}
	s.Sessions.Delete(bobSess.ID)
	if _, err := os.Stat(bobLegacyWS); !os.IsNotExist(err) {
		t.Fatalf("legacy workspace should be deleted: %v", err)
	}

	// 3. Remote SidecarFSClient attaches X-Kubea-User-Id header across workspace calls & DeleteSession
	var gotHeaders []string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = append(gotHeaders, r.Method+" "+r.URL.Path+" user="+r.Header.Get("X-Kubea-User-Id"))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/list") {
			_, _ = w.Write([]byte(`{"path":"","entries":[{"name":"a.txt","path":"a.txt","is_dir":false,"size":2,"mod_time":"2026-12-09T00:00:00Z"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer remoteSrv.Close()

	fsClient := NewSidecarFSClient(remoteSrv.URL, "test-tok")
	s.sidecarFS = fsClient
	remoteSess := s.Sessions.CreateWithOwner("alice:ops", "remote ws", "", "p1", "deepseek", "m", AgentEffortHigh)
	s.Sessions.SetSidecarFS(fsClient)

	list, err := s.ListWorkspaceFiles(remoteSess.ID, "")
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("remote ListWorkspaceFiles failed: %+v err=%v", list, err)
	}
	s.Sessions.Delete(remoteSess.ID)
	if len(gotHeaders) < 2 {
		t.Fatalf("expected >= 2 remote sidecar requests, got %v", gotHeaders)
	}
	for _, h := range gotHeaders {
		if !strings.HasSuffix(h, "user=alice:ops") {
			t.Fatalf("remote sidecar request missing X-Kubea-User-Id=alice:ops: %q", h)
		}
	}
}
