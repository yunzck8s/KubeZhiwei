package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// memory 读写 + 路径校验；并锁定「记忆目录与 skill 目录同源于 sessions 文件所在目录」这一约定——
// sidecar 的 settings.json 把 autoMemoryDirectory 钉在 CLAUDE_CONFIG_DIR/memory，
// 两侧算出的路径必须是同一个，否则界面看到的记忆和 agent 实际用的不是一份
func TestAgentMemory(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.AgentConfig{Enabled: true, SessionsFile: filepath.Join(dir, "sessions.json")}
	config.ApplyAgentDefaults(cfg)
	s := &AgentService{cfg: cfg}

	wantClaudeDir := filepath.Join(dir, "claude")
	if got := s.ClaudeMdPath(); got != filepath.Join(wantClaudeDir, "CLAUDE.md") {
		t.Errorf("CLAUDE.md 路径不符: %s", got)
	}
	if got := s.MemoryDir(); got != filepath.Join(wantClaudeDir, "memory") {
		t.Errorf("记忆目录不符: %s", got)
	}
	// skill 目录必须与记忆目录同源（同一个 CLAUDE_CONFIG_DIR）
	if got := AgentSkillsDir(cfg.SessionsFile); got != filepath.Join(wantClaudeDir, "skills") {
		t.Errorf("skill 目录与记忆目录不同源: %s", got)
	}

	// CLAUDE.md：未写过时读空串而非报错
	if c, err := s.ReadClaudeMd(); err != nil || c != "" {
		t.Errorf("未写过的 CLAUDE.md 应读到空串: %q / %v", c, err)
	}
	if err := s.WriteClaudeMd("# 硬规则\n- 生产集群禁止 exec\n"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.ReadClaudeMd(); !strings.Contains(c, "禁止 exec") {
		t.Errorf("CLAUDE.md 回读不符: %q", c)
	}

	// 记忆目录不存在时列表返回空切片（不是 nil、不报错）
	if files := s.ListMemoryFiles(); len(files) != 0 {
		t.Errorf("空记忆目录应返回空列表: %+v", files)
	}
	if err := s.WriteMemoryFile("oom-app.md", "OOM 排查经验"); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteMemoryFile("MEMORY.md", "# 索引"); err != nil {
		t.Fatal(err)
	}
	files := s.ListMemoryFiles()
	if len(files) != 2 || files[0].Name != "MEMORY.md" || !files[0].Index {
		t.Fatalf("MEMORY.md 应排首位并标记为索引: %+v", files)
	}
	if c, err := s.ReadMemoryFile("oom-app.md"); err != nil || c != "OOM 排查经验" {
		t.Errorf("记忆文件回读不符: %q / %v", c, err)
	}
	if err := s.DeleteMemoryFile("oom-app.md"); err != nil {
		t.Errorf("删除失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.MemoryDir(), "oom-app.md")); !os.IsNotExist(err) {
		t.Error("删除后文件仍存在")
	}

	// 非法名：路径穿越 / 非 .md / 隐藏文件
	for _, bad := range []string{"", "../CLAUDE.md", "a/b.md", "note.txt", ".hidden.md"} {
		if _, err := s.ReadMemoryFile(bad); err == nil {
			t.Errorf("非法记忆文件名应被拒绝: %q", bad)
		}
	}
}

func TestR3_MemoryBackupStrictRemoteAndVersionGuard(t *testing.T) {
	// 1. Remote FS 422 corrupt JSON aborts backup without writing default snapshot
	var hits atomic.Int32
	srv422 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"corrupt settings.json"}`))
	}))
	defer srv422.Close()

	dir := t.TempDir()
	s := &AgentService{
		cfg:       &config.AgentConfig{SessionsFile: filepath.Join(dir, "sessions.json")},
		sidecarFS: NewSidecarFSClient(srv422.URL, "tok"),
	}
	if err := s.EnsureSettingsJSONLegacyBackup(); err == nil {
		t.Fatal("expected EnsureSettingsJSONLegacyBackup to fail on remote 422")
	}
	if _, err := os.Stat(s.ClaudeSettingsPath() + ".legacy-backup.json"); !os.IsNotExist(err) {
		t.Fatal("backup file must not be written when remote FS returns 422")
	}

	// 2. When backup already exists, remote FS is NOT queried again
	var existsHits atomic.Int32
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		existsHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exists":true,"raw_json":{"autoMemoryEnabled":false,"keep":"yes"},"auto_memory_enabled":false,"auto_dream_enabled":true}`))
	}))
	defer srvOK.Close()

	s.sidecarFS = NewSidecarFSClient(srvOK.URL, "tok")
	if err := s.EnsureSettingsJSONLegacyBackup(); err != nil {
		t.Fatalf("first backup failed: %v", err)
	}
	rawBk, err := os.ReadFile(s.ClaudeSettingsPath() + ".legacy-backup.json")
	if err != nil {
		t.Fatal(err)
	}
	var bk SettingsJSONLegacyBackup
	if err := json.Unmarshal(rawBk, &bk); err != nil {
		t.Fatal(err)
	}
	if bk.Missing || bk.AutoMemoryEnabled == nil || *bk.AutoMemoryEnabled || bk.AutoDreamEnabled == nil || !*bk.AutoDreamEnabled || !strings.Contains(string(bk.RawJSON), `"keep"`) || !strings.Contains(string(bk.RawJSON), `"yes"`) {
		t.Fatalf("unexpected remote backup snapshot: %+v", bk)
	}
	if err := s.EnsureSettingsJSONLegacyBackup(); err != nil {
		t.Fatalf("second backup call failed: %v", err)
	}
	if existsHits.Load() != 1 {
		t.Fatalf("expected remote FS called only once when backup exists, got %d", existsHits.Load())
	}

	// 3. Local version guard rejects older settingsVersion overwriting newer version
	localDir := t.TempDir()
	localSvc := &AgentService{cfg: &config.AgentConfig{SessionsFile: filepath.Join(localDir, "sessions.json")}}
	amTrue, amFalse := true, false
	if err := localSvc.ApplyMemorySettingsWithVersion(&amTrue, nil, 5); err != nil {
		t.Fatalf("ApplyMemorySettingsWithVersion(5) failed: %v", err)
	}
	if err := localSvc.ApplyMemorySettingsWithVersion(&amFalse, nil, 4); !errors.Is(err, ErrSettingsVersionConflict) {
		t.Fatalf("expected ErrSettingsVersionConflict for stale version 4 < 5, got %v", err)
	}
}
