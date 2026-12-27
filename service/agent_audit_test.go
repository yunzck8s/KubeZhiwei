package service

import (
	"os"
	"path/filepath"
	"testing"
)

// 往临时审计文件写入一批记录（含一条坏行），返回 audit log 实例
func newAuditFixture(t *testing.T) *AgentAuditLog {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	a := NewAgentAuditLog(path)
	d100, d200 := int64(100), int64(200)
	entries := []AgentAuditEntry{
		{Ts: "2026-08-19T10:00:00+08:00", SessionID: "s-1", ToolName: "Bash", ToolInput: map[string]any{"command": "ls"}, DurationMs: &d100},
		{Ts: "2026-08-19T10:01:00+08:00", SessionID: "s-1", ToolName: "Bash", Decision: "allow"},
		{Ts: "2026-08-19T10:02:00+08:00", SessionID: "s-2", ToolName: "Write", Decision: "deny", Reason: "太危险"},
		{Ts: "2026-08-19T10:03:00+08:00", SessionID: "s-2", ToolName: "Write", ToolInput: map[string]any{"path": "/tmp/x"}, DurationMs: &d200},
	}
	for _, e := range entries {
		a.Append(e)
	}
	// 追加一条坏行，验证容错
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not-json\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return a
}

func TestAgentAuditLogListAll(t *testing.T) {
	a := newAuditFixture(t)
	total, items := a.List("", "", "", 1, 50)
	if total != 4 {
		t.Fatalf("total 应为 4（坏行跳过）, 实际 %d", total)
	}
	// 写入顺序倒序：最新在前
	if items[0].Ts != "2026-08-19T10:03:00+08:00" || items[3].Ts != "2026-08-19T10:00:00+08:00" {
		t.Fatalf("顺序应为倒序: %+v", items)
	}
}

func TestAgentAuditLogListFilters(t *testing.T) {
	a := newAuditFixture(t)

	// 按 session 过滤
	if total, _ := a.List("s-1", "", "", 1, 50); total != 2 {
		t.Fatalf("session_id=s-1 应有 2 条, 实际 %d", total)
	}
	// 按工具过滤
	if total, _ := a.List("", "Write", "", 1, 50); total != 2 {
		t.Fatalf("tool_name=Write 应有 2 条, 实际 %d", total)
	}
	// decision 精确匹配
	total, items := a.List("", "", "deny", 1, 50)
	if total != 1 || items[0].Reason != "太危险" {
		t.Fatalf("decision=deny 应有 1 条, 实际 %d", total)
	}
	// confirm=全部确认决策记录
	if total, _ := a.List("", "", "confirm", 1, 50); total != 2 {
		t.Fatalf("decision=confirm 应有 2 条, 实际 %d", total)
	}
	// exec=全部执行记录（无 decision）
	if total, _ := a.List("", "", "exec", 1, 50); total != 2 {
		t.Fatalf("decision=exec 应有 2 条, 实际 %d", total)
	}
	// 组合过滤
	if total, _ := a.List("s-1", "Bash", "confirm", 1, 50); total != 1 {
		t.Fatalf("组合过滤应有 1 条, 实际 %d", total)
	}
}

func TestAgentAuditLogListPagination(t *testing.T) {
	a := newAuditFixture(t)

	total, items := a.List("", "", "", 1, 3)
	if total != 4 || len(items) != 3 {
		t.Fatalf("page=1,size=3 应返回 3 条(total=4), 实际 total=%d len=%d", total, len(items))
	}
	_, items = a.List("", "", "", 2, 3)
	if len(items) != 1 {
		t.Fatalf("page=2,size=3 应返回 1 条, 实际 %d", len(items))
	}
	// 超出页码返回空
	_, items = a.List("", "", "", 3, 3)
	if len(items) != 0 {
		t.Fatalf("page=3,size=3 应返回 0 条, 实际 %d", len(items))
	}
}

func TestAgentAuditLogListMissingFile(t *testing.T) {
	a := NewAgentAuditLog(filepath.Join(t.TempDir(), "not-exist.jsonl"))
	total, items := a.List("", "", "", 1, 50)
	if total != 0 || len(items) != 0 {
		t.Fatalf("文件不存在应返回空, 实际 total=%d len=%d", total, len(items))
	}
}
