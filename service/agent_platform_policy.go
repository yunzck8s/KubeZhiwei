package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// Revision 是当前文件的 CAS 标识。故障时实际注入的是 EffectiveRevision 对应的完整正文。
type PlatformPolicySnapshot struct {
	Content           string `json:"content"`
	Revision          int64  `json:"revision"`
	EffectiveRevision int64  `json:"effective_revision"`
	PreviousRevision  int64  `json:"previous_revision,omitempty"`
	PreviousContent   string `json:"previous_claude_md,omitempty"`
	Warning           string `json:"warning,omitempty"`
	Degraded          bool   `json:"degraded"`
}

type PlatformPolicyUpdate struct {
	Content          *string `json:"content,omitempty"`
	ExpectedRevision int64   `json:"expected_revision"`
	RestorePrevious  bool    `json:"restore_previous,omitempty"`
	ConfirmClear     bool    `json:"confirm_clear,omitempty"`
}

const policyUnavailable = "平台规范不可用，已暂停依赖规范的模型写操作"
const policyFallback = "当前平台规范不可用，已回退至上一完整版本"
const policyLegacy = "规范中含旧版全局记忆写入说明，请管理员核对并移除"

var localPolicyMu sync.Mutex

type policyBackup struct {
	Content  string `json:"content"`
	Revision int64  `json:"revision"`
	Checksum string `json:"checksum"`
}

func validPolicyBody(body string) bool {
	return len(body) <= Layer1PolicyMaxBytes && utf8.ValidString(body)
}

func validatePolicyText(body string, confirmed bool) error {
	if !validPolicyBody(body) {
		return agentFileErr(http.StatusBadRequest, "平台规范必须为 UTF-8 且不超过 8192 字节")
	}
	if strings.TrimSpace(body) == "" && !confirmed {
		return agentFileErr(http.StatusBadRequest, "清空平台规范须显式确认")
	}
	return nil
}

// 与 Sidecar 对齐，取修改时间和文件内容的 52 位摘要，在 JSON 安全整数范围内。
// 管理员在文件系统替换存量文件也会使已打开的编辑器版本失效。
func policyRevision(body []byte, mtime int64) int64 {
	h := sha256.New()
	fmt.Fprintf(h, "%d\n", mtime)
	h.Write(body)
	return int64(binary.BigEndian.Uint64(h.Sum(nil))>>12) + 2
}

func policyDigest(rev int64, text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d\n%s", rev, text))))
}

func readPolicyFile(path string) ([]byte, int64, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, errors.New("invalid policy file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, 0, errors.New("policy file changed")
	}
	if st.Size() > 128<<10 {
		// 拒绝过大文件，不将其载入内存。管理员仍可按文件元数据确认替换。
		return nil, policyRevision([]byte(fmt.Sprint(st.Size())), st.ModTime().UnixNano()), errors.New("oversized policy file")
	}
	body, err := io.ReadAll(io.LimitReader(f, (128<<10)+1))
	if err != nil {
		return nil, 0, err
	}
	return body, policyRevision(body, st.ModTime().UnixNano()), nil
}

func readLocalPolicy(path string) PlatformPolicySnapshot {
	var snap PlatformPolicySnapshot
	raw, _, backupErr := readPolicyFile(path + ".previous.json")
	if backupErr == nil {
		var prev policyBackup
		if json.Unmarshal(raw, &prev) == nil && prev.Revision > 0 && validPolicyBody(prev.Content) && prev.Checksum == policyDigest(prev.Revision, prev.Content) {
			snap.PreviousRevision, snap.PreviousContent = prev.Revision, prev.Content
		} else {
			snap.Warning = "上一版平台规范校验失败"
		}
	} else if !errors.Is(backupErr, os.ErrNotExist) {
		snap.Warning = "上一版平台规范读取失败"
	}
	body, rev, err := readPolicyFile(path)
	if errors.Is(err, os.ErrNotExist) {
		rev, err = 1, nil
	}
	snap.Revision = rev
	if err == nil && validPolicyBody(string(body)) {
		snap.Content, snap.EffectiveRevision = string(body), rev
		if strings.Contains(snap.Content, "本文件由 AI 助手维护") {
			snap.Warning = policyLegacy
		}
		return snap
	}
	if snap.PreviousRevision > 0 {
		snap.Content, snap.EffectiveRevision, snap.Warning = snap.PreviousContent, snap.PreviousRevision, policyFallback
	} else {
		snap.Degraded, snap.Warning = true, policyUnavailable
	}
	return snap
}

// EffectivePlatformPolicy never falls back from the HA volume to a pod-local file.
func (s *AgentService) EffectivePlatformPolicy(ctx context.Context) PlatformPolicySnapshot {
	if c := s.remoteSidecarFS(); c != nil {
		snap, err := c.platformPolicy(ctx, nil)
		if err != nil {
			return PlatformPolicySnapshot{Degraded: true, Warning: policyUnavailable}
		}
		return snap
	}
	localPolicyMu.Lock()
	defer localPolicyMu.Unlock()
	return readLocalPolicy(s.ClaudeMdPath())
}

func replacePolicyFile(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".policy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *AgentService) SavePlatformPolicy(ctx context.Context, update PlatformPolicyUpdate) (PlatformPolicySnapshot, error) {
	var empty PlatformPolicySnapshot
	if update.ExpectedRevision < 1 || (update.Content != nil) == update.RestorePrevious {
		return empty, agentFileErr(http.StatusBadRequest, "须提供 expected_revision，并选择提交 content 或恢复上一版")
	}
	if update.Content != nil {
		if err := validatePolicyText(*update.Content, update.ConfirmClear); err != nil {
			return empty, err
		}
	}
	if c := s.remoteSidecarFS(); c != nil {
		return c.platformPolicy(ctx, &update)
	}
	localPolicyMu.Lock()
	defer localPolicyMu.Unlock()
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	path := s.ClaudeMdPath()
	current := readLocalPolicy(path)
	if current.Revision == 0 {
		return empty, errors.New("platform policy unavailable")
	}
	if current.Revision != update.ExpectedRevision {
		return empty, agentFileErr(http.StatusConflict, "平台规范版本已变化")
	}
	if update.RestorePrevious {
		if current.PreviousRevision == 0 {
			return empty, agentFileErr(http.StatusConflict, "无可用的上一版本")
		}
		update.Content = &current.PreviousContent
		if err := validatePolicyText(*update.Content, update.ConfirmClear); err != nil {
			return empty, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return empty, err
	}
	if current.EffectiveRevision > 0 && current.EffectiveRevision == current.Revision {
		backup := policyBackup{current.Content, current.Revision, policyDigest(current.Revision, current.Content)}
		raw, err := json.Marshal(backup)
		if err != nil {
			return empty, err
		}
		if err = replacePolicyFile(path+".previous.json", raw); err != nil {
			return empty, err
		}
	}
	if err := replacePolicyFile(path, []byte(*update.Content)); err != nil {
		return empty, err
	}
	saved := readLocalPolicy(path)
	if saved.Degraded || saved.EffectiveRevision != saved.Revision || saved.Content != *update.Content {
		return empty, errors.New("platform policy replacement not verified")
	}
	return saved, nil
}
