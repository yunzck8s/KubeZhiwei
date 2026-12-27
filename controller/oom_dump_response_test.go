package controller

import (
	"github.com/yunzck8s/KubeZhiwei/model"
	"strings"
	"testing"
)

func TestDumpResponseRedactsFailures(t *testing.T) {
	const secret = " stderr: curl -H Authorization:Bearer-secret https://s3/?X-Amz-Signature=hidden"
	for _, tc := range []struct{ msg, stage, code string }{
		{"执行jmap失败: jmap执行失败: command terminated with exit code 1, stderr: 7: Unable to open socket file: target process not responding or HotSpot VM not loaded", "attach", "attach_unresponsive"},
		{"执行jmap失败: jmap执行失败: command terminated with exit code 137, stderr: ", "jmap", "killed_137"},
		{"执行jmap失败: command terminated with exit code 1370,", "jmap", "jmap_failed"},
		{"获取Java PID失败: ", "pid", "pid_failed"},
		{"Pod隔离失败: ", "isolation", "isolation_failed"},
		{"原生Dump失败: ", "native", "native_failed"},
		{"原生Dump失败: 容器已重启或文件丢失", "native", "source_changed"},
		{"原生Dump失败: Pod 已替换或正在终止", "native", "pod_terminating"},
		{"复制dump文件失败: 暂存磁盘空间不足", "copy", "disk_full"},
		{"HPROF校验失败: HPROF 文件头、记录边界或结束标记不完整", "validation", "incomplete"},
		{"HPROF校验失败: ", "validation", "validation_failed"},
		{"复制dump文件失败: ", "copy", "copy_failed"},
		{"等待dump完成失败: 等待dump文件超时", "write", "timeout"},
		{"上传到对象存储 (S3) 失败: context deadline exceeded", "upload", "timeout"},
		{"上传到对象存储 (S3) 失败: ", "upload", "upload_failed"},
		{"执行节点心跳超时，任务已被回收", "owner", "owner_lost"},
		{strings.Repeat("x", 8192), "unknown", "unknown"},
		{"", "unknown", "unknown"},
	} {
		r := &model.DumpRecord{ID: "test", Status: model.DumpStatusFailed, DownloadURL: secret}
		if tc.msg != "" {
			r.ErrorMessage = tc.msg + secret
		}
		before := *r
		got := dumpResponse(r, true)
		if *r != before || got.FailureStage != tc.stage || got.FailureCode != tc.code || got.DownloadURL != "" || got.ErrorMessage == "" || strings.Contains(got.ErrorMessage, "stderr") || strings.Contains(got.ErrorMessage, "OOMKilled") || len(got.ErrorMessage) > 160 {
			t.Errorf("unexpected %s response: %+v", tc.code, got)
		}
	}
	r := &model.DumpRecord{Status: model.DumpStatusCompleted, DownloadURL: "signed", ErrorMessage: secret}
	if dumpResponse(r, true).DownloadURL != "signed" || dumpResponse(r, false).DownloadURL != "" || dumpResponse(r, true).ErrorMessage != "" {
		t.Fatal("completed response permission or redaction mismatch")
	}
}
