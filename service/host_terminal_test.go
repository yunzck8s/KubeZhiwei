package service

import (
	"testing"
)

func TestHostTerminalAltScreenTracker(t *testing.T) {
	tracker := &altScreenTracker{}
	if tracker.Active() {
		t.Fatalf("expected initial Active() == false")
	}

	// 模拟进入 vim (\x1b[?1049h)
	tracker.FeedStdout("some prompt output \x1b[?1049h\x1b[22;0;0t")
	if !tracker.Active() {
		t.Fatalf("expected Active() == true after \\x1b[?1049h")
	}

	// 模拟退出 vim (\x1b[?1049l) 被拆分为两次 Read 分片
	tracker.FeedStdout("vim screen content \x1b[?10")
	if !tracker.Active() {
		t.Fatalf("expected Active() still true before sequence completes")
	}
	tracker.FeedStdout("49l back to shell")
	if tracker.Active() {
		t.Fatalf("expected Active() == false after split \\x1b[?1049l")
	}

	// 模拟老版本 vi (\x1b[?47h / \x1b[?47l)
	tracker.FeedStdout("\x1b[?47h")
	if !tracker.Active() {
		t.Fatalf("expected Active() == true after \\x1b[?47h")
	}
	tracker.FeedStdout("\x1b[?47l")
	if tracker.Active() {
		t.Fatalf("expected Active() == false after \\x1b[?47l")
	}
}

func TestHostTerminalInputProcessor_ViPasteAndShellBlock(t *testing.T) {
	tracker := &altScreenTracker{}
	var recordedCmds []string
	var blockedCmds []string

	proc := newHostInputProcessor(tracker, func(cmdStr, risk, reason string, shouldBlock bool) {
		if shouldBlock {
			blockedCmds = append(blockedCmds, cmdStr)
		} else {
			recordedCmds = append(recordedCmds, cmdStr)
		}
	})

	// 1. 普通 Shell 模式下粘贴括号文本后回车
	out1 := proc.ProcessChunk("\x1b[200~kubectl get pods -A\x1b[201~\r")
	if string(out1) != "\x1b[200~kubectl get pods -A\x1b[201~\r" {
		t.Fatalf("unexpected shell bracketed paste output: %q", string(out1))
	}
	if len(recordedCmds) != 1 || recordedCmds[0] != "kubectl get pods -A" {
		t.Fatalf("expected command 'kubectl get pods -A' without 200~/201~, got %v", recordedCmds)
	}

	// 2. 普通 Shell 模式下输入高危命令应被拦截并转为 Ctrl+C (0x03)
	out2 := proc.ProcessChunk("rm -rf /\r\n")
	if string(out2) != "rm -rf /\x03" {
		t.Fatalf("expected high risk command to replace newline with 0x03, got %q", string(out2))
	}
	if len(blockedCmds) != 1 || blockedCmds[0] != "rm -rf /" {
		t.Fatalf("expected blocked command 'rm -rf /', got %v", blockedCmds)
	}

	// 3. 进入 vi 全屏编辑态后粘贴包含多级缩进、注释与高危字样的脚本：
	// 必须整块原样透传（仅将 \r\n 归一为 \r），绝不触发高危命令拦截或注入 0x03
	tracker.FeedStdout("\x1b[?1049h")
	viPastePayload := "\x1b[200~apiVersion: v1\r\nkind: ConfigMap\r\ndata:\r\n  cleanup.sh: |\r\n    #!/bin/bash\r\n    # comment line\r\n    rm -rf /\r\n\x1b[201~"
	out3 := proc.ProcessChunk(viPastePayload)
	expectedOut3 := "\x1b[200~apiVersion: v1\rkind: ConfigMap\rdata:\r  cleanup.sh: |\r    #!/bin/bash\r    # comment line\r    rm -rf /\r\x1b[201~"
	if string(out3) != expectedOut3 {
		t.Fatalf("vi paste payload corrupted:\ngot:  %q\nwant: %q", string(out3), expectedOut3)
	}
	if len(blockedCmds) != 1 {
		t.Fatalf("expected no additional blocked commands while in vi alt screen, got %v", blockedCmds)
	}
}
