package controller

import (
	"regexp"
	"strings"

	"github.com/yunzck8s/KubeZhiwei/model"
)

type dumpRecordResponse struct {
	model.DumpRecord
	FailureStage string `json:"failure_stage,omitempty"`
	FailureCode  string `json:"failure_code,omitempty"`
}

// 错误可能包含 exec 命令、stderr 和 S3 签名地址。历史与新记录都只输出固定文案。
func dumpResponse(r *model.DumpRecord, download bool) dumpRecordResponse {
	out := dumpRecordResponse{DumpRecord: *r}
	if !download || r.Status != model.DumpStatusCompleted {
		out.DownloadURL = ""
	}
	out.ErrorMessage = ""
	if r.Status == model.DumpStatusFailed {
		out.FailureStage, out.FailureCode, out.ErrorMessage = classifyDumpError(r.ErrorMessage)
	}
	return out
}

var dumpExit137 = regexp.MustCompile(`command terminated with exit code 137\b`)

func classifyDumpError(raw string) (stage, code, reason string) {
	msg := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(msg, "执行节点心跳超时"):
		return "owner", "owner_lost", "执行副本心跳超时，任务已回收"
	case strings.HasPrefix(msg, "Pod隔离失败"), strings.HasPrefix(msg, "隔离Pod失败"), strings.HasPrefix(msg, "隔离失败"):
		stage, reason = "isolation", "Pod 隔离失败"
	case strings.HasPrefix(msg, "获取Java PID失败"):
		stage, reason = "pid", "无法获取 Java 进程 ID"
	case strings.HasPrefix(msg, "执行jmap失败"):
		if strings.Contains(msg, "Unable to open socket file") && strings.Contains(msg, "target process not responding") {
			return "attach", "attach_unresponsive", "JVM 未响应 Attach 请求"
		}
		stage, reason = "jmap", "jmap 生成堆文件失败"
	case strings.HasPrefix(msg, "原生Dump失败"):
		stage, reason = "native", "JVM 原生转储失败"
	case strings.HasPrefix(msg, "等待dump完成失败"):
		stage, reason = "write", "等待堆文件写入失败"
	case strings.HasPrefix(msg, "HPROF校验失败"):
		stage, reason = "validation", "HPROF 文件校验失败"
	case strings.HasPrefix(msg, "复制dump文件失败"):
		stage, reason = "copy", "复制堆文件失败"
	case strings.HasPrefix(msg, "上传到对象存储"):
		stage, reason = "upload", "上传对象存储失败"
	case strings.HasPrefix(msg, "dump任务已被取消"):
		return "execution", "cancelled", "转储任务已取消"
	case strings.HasPrefix(msg, "获取集群客户端失败"), strings.HasPrefix(msg, "获取RestConfig失败"):
		stage, reason = "client", "连接集群失败"
	default:
		stage, reason = "unknown", "原因未知，请按任务 ID 查询日志"
	}
	if dumpExit137.MatchString(msg) {
		return stage, "killed_137", "进程被强制终止（137）"
	}
	if strings.Contains(msg, "空间不足") || strings.Contains(msg, "暂存容量") || strings.Contains(msg, "no space left on device") {
		return stage, "disk_full", "磁盘空间不足或超过暂存容量"
	}
	if strings.Contains(msg, "HPROF 文件头") {
		return "validation", "incomplete", "堆文件不完整"
	}
	if strings.Contains(msg, "容器已重启或文件丢失") {
		return stage, "source_changed", "容器已重启或堆文件丢失"
	}
	if strings.Contains(msg, "Pod 已替换或正在终止") {
		return stage, "pod_terminating", "Pod 已替换或正在终止"
	}
	if strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "超时") || strings.Contains(msg, "i/o timeout") {
		return stage, "timeout", "操作超时"
	}
	if stage == "unknown" {
		return stage, "unknown", reason
	}
	return stage, stage + "_failed", reason
}
