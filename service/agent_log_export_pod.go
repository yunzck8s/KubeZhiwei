package service

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
)

// Pod 日志按源顺序返回。倒序导出只保留文件预算内的最后 N 条匹配记录。
// 缓存已经脱敏和编码的整条记录，确保多行 CSV 和转义后的 JSONL 也按实际字节数计费。
type podLogTail struct {
	row       bytes.Buffer
	encoder   *logExportFormatter
	records   [][]byte
	matches   int
	remaining int64
}

func (t *podLogTail) push(entry *UnifiedLogEntry, limit int) error {
	t.row.Reset()
	if err := t.encoder.WriteEntry(entry); err != nil {
		return err
	}
	if err := t.encoder.bw.Flush(); err != nil {
		return err
	}
	t.matches++
	size := int64(t.row.Len())
	for len(t.records) > 0 && (len(t.records) == limit || size > t.remaining) {
		t.remaining += int64(len(t.records[0]))
		t.records[0] = nil
		t.records = t.records[1:]
	}
	if size <= t.remaining {
		t.records = append(t.records, bytes.Clone(t.row.Bytes()))
		t.remaining -= size
	}
	return nil
}

func streamPodLogExport(ctx context.Context, src io.Reader, dst io.Writer, in agentExportLogsInput, rawLimit int64, result *LogExportResult) error {
	entry := UnifiedLogEntry{Status: LogStatusInfo, Source: "k8s", Namespace: in.Namespace, Pod: in.Pod, Container: in.Container}
	order, limit := in.Order, in.Limit
	out := newLogExportFormatter(dst, in.Format, nil)
	out.redact = in.Redact
	if err := out.WriteHeader(); err != nil {
		return err
	}
	var tail podLogTail
	if order == LogExportOrderDesc {
		tail.encoder = newLogExportFormatter(&tail.row, in.Format, nil)
		tail.encoder.redact = in.Redact
		tail.remaining = MaxAgentLogExportSingleBytes
		if out.cap != nil {
			tail.remaining = out.cap.maxBytes - out.cap.written
		}
		tail.remaining -= int64(out.bw.Buffered())
	}
	keyword := strings.ToLower(strings.TrimSpace(in.Keyword))
	reader := bufio.NewReaderSize(io.LimitReader(src, rawLimit+1), 32*1024)
	sourceTruncated := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		rawLimit -= int64(len(line))
		if rawLimit < 0 {
			if order == LogExportOrderDesc {
				return fmt.Errorf("Pod 原始日志超过读取上限，无法确定最新记录，请缩小 since_seconds 或 tail_lines")
			}
			sourceTruncated = true
			result.Warnings = append(result.Warnings, "Pod 原始日志超过读取上限，仅导出范围内的完整记录，请缩小 since_seconds 或 tail_lines")
			break
		}
		if len(line) == 0 {
			break
		}
		entry.Timestamp, entry.Message = splitK8sLogTimestampLine(strings.TrimRight(line, "\r\n"))
		if keyword != "" && !strings.Contains(strings.ToLower(entry.Message), keyword) {
			continue
		}
		if order == LogExportOrderDesc {
			if err := tail.push(&entry, limit); err != nil {
				return err
			}
			continue
		}
		if result.Exported >= limit {
			result.Truncated = true
			break
		}
		if err := out.WriteEntry(&entry); err != nil {
			return err
		}
		result.Exported++
	}
	if order == LogExportOrderDesc {
		for i := len(tail.records) - 1; i >= 0; i-- {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := out.bw.Write(tail.records[i]); err != nil {
				return err
			}
			result.Exported++
		}
		if result.Exported < min(limit, tail.matches) {
			if err := out.bw.Flush(); err != nil {
				return err
			}
			if out.cap != nil {
				out.cap.truncated = true
			}
			return errLogExportByteLimitReached
		}
		result.Truncated = tail.matches > limit
	}
	if err := out.writeFooter(result.Exported, limit, result.Truncated, sourceTruncated, result.Warnings); err != nil {
		return err
	}
	return out.bw.Flush()
}
