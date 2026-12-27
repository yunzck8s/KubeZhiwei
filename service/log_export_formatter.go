package service

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

type logExportFormatter struct {
	redact bool
	bw     *bufio.Writer
	cap    *cappedLogExportWriter
	csvW   *csv.Writer
	csvRow bytes.Buffer
	format string
	fields []string
}

func newLogExportFormatter(dst io.Writer, format string, fields []string) *logExportFormatter {
	bw, ok := dst.(*bufio.Writer)
	if !ok {
		bw = bufio.NewWriterSize(dst, 32*1024)
	}
	capped, _ := dst.(*cappedLogExportWriter)
	f := &logExportFormatter{bw: bw, cap: capped, format: format, fields: fields}
	if format == LogExportFormatCSV {
		f.csvW = csv.NewWriter(&f.csvRow)
	}
	return f
}

// 一次只接纳完整记录。计算余量时包含已接纳但尚未刷出的记录，超限前先写完这些记录。
func (f *logExportFormatter) checkRecordSize(n int) error {
	if f.cap == nil || int64(n)+int64(f.bw.Buffered()) <= f.cap.maxBytes-f.cap.written {
		return nil
	}
	if err := f.bw.Flush(); err != nil {
		return err
	}
	f.cap.truncated = true
	return errLogExportByteLimitReached
}

func (f *logExportFormatter) writeCSVRow(row []string) error {
	if err := f.csvW.Write(row); err != nil {
		return err
	}
	f.csvW.Flush()
	if err := f.csvW.Error(); err != nil {
		return err
	}
	if err := f.checkRecordSize(f.csvRow.Len()); err != nil {
		return err
	}
	_, err := f.bw.Write(f.csvRow.Bytes())
	f.csvRow.Reset()
	return err
}

func (f *logExportFormatter) writeJSONLine(raw []byte) error {
	if err := f.checkRecordSize(len(raw) + 1); err != nil {
		return err
	}
	if _, err := f.bw.Write(raw); err != nil {
		return err
	}
	return f.bw.WriteByte('\n')
}

func (f *logExportFormatter) csvColumns() []string {
	if len(f.fields) > 0 {
		return f.fields
	}
	return defaultCSVExportColumns
}

func sanitizeCSVFormulaCell(val string) string {
	if val == "" {
		return val
	}
	isFormulaPrefix := func(b byte) bool {
		return b == '=' || b == '+' || b == '-' || b == '@' || b == '\t' || b == '\r'
	}
	trimmed := strings.TrimLeft(val, " \t\r\n\v\f")
	if isFormulaPrefix(val[0]) || (trimmed != "" && isFormulaPrefix(trimmed[0])) {
		return "'" + val
	}
	return val
}

func (f *logExportFormatter) WriteHeader() error {
	if f.format != LogExportFormatCSV {
		return nil
	}
	// UTF-8 BOM 确保 Excel 打开中文无乱码
	f.csvRow.WriteString("\uFEFF")
	cols := f.csvColumns()
	safeCols := make([]string, len(cols))
	for i, c := range cols {
		safeCols[i] = sanitizeCSVFormulaCell(c)
	}
	return f.writeCSVRow(safeCols)
}

func (f *logExportFormatter) WriteEntry(e *UnifiedLogEntry) error {
	if e == nil {
		return nil
	}
	if f.redact {
		e = redactedLogExportEntry(*e)
	}
	switch f.format {
	case LogExportFormatCSV:
		cols := f.csvColumns()
		row := make([]string, len(cols))
		for i, col := range cols {
			row[i] = sanitizeCSVFormulaCell(extractExportFieldValue(e, col))
		}
		return f.writeCSVRow(row)
	case LogExportFormatJSONL:
		var raw []byte
		var err error
		if len(f.fields) > 0 {
			obj := make(map[string]any, len(f.fields))
			for _, col := range f.fields {
				obj[col] = extractExportFieldValue(e, col)
			}
			raw, err = json.Marshal(obj)
		} else {
			raw, err = json.Marshal(e)
		}
		if err != nil {
			return err
		}
		return f.writeJSONLine(raw)
	default:
		line := formatLogEntryTextLine(e, f.fields)
		if err := f.checkRecordSize(len(line) + 1); err != nil {
			return err
		}
		if _, err := f.bw.WriteString(line); err != nil {
			return err
		}
		return f.bw.WriteByte('\n')
	}
}

func (f *logExportFormatter) WriteFooter(exported, limit int, truncated bool, warnings []string) error {
	return f.writeFooter(exported, limit, truncated, false, warnings)
}

func (f *logExportFormatter) writeFooter(exported, limit int, rowTruncated, sourceTruncated bool, warnings []string) error {
	truncated := rowTruncated || sourceTruncated
	if truncated && f.cap != nil {
		f.cap.sourceTruncated = true
	}
	if !truncated && len(warnings) == 0 {
		return nil
	}
	var notes []string
	for _, w := range warnings {
		if strings.TrimSpace(w) != "" {
			notes = append(notes, w)
		}
	}
	if rowTruncated {
		notes = append(notes, fmt.Sprintf("日志导出已达到条数上限（%d 条），更多日志请缩小查询时间窗或补充过滤条件", limit))
	}
	joined := strings.Join(notes, "；")
	if f.redact {
		joined = SanitizeAuditText(joined)
	}
	switch f.format {
	case LogExportFormatCSV:
		cols := f.csvColumns()
		row := make([]string, len(cols))
		if len(cols) > 0 {
			row[len(cols)-1] = "[KubeZhiwei] " + joined
		}
		return f.writeCSVRow(row)
	case LogExportFormatJSONL:
		raw, err := json.Marshal(map[string]any{
			"_kubea_notice":    joined,
			"_kubea_truncated": truncated,
			"_kubea_exported":  exported,
			"_kubea_limit":     limit,
		})
		if err != nil {
			return err
		}
		return f.writeJSONLine(raw)
	default:
		notice := "\n# [KubeZhiwei] " + joined + "\n"
		if err := f.checkRecordSize(len(notice)); err != nil {
			return err
		}
		_, err := f.bw.WriteString(notice)
		return err
	}
}

func formatLogEntryTextLine(e *UnifiedLogEntry, extraFields []string) string {
	ts := e.Timestamp.UTC().Format("2006-01-02 15:04:05.000")
	lvl := strings.ToUpper(firstNonEmptyString(e.Status, LogStatusInfo))
	scope := formatTextScope(e)
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] [%s] [%s] %s", ts, lvl, scope, e.Message)
	if len(extraFields) > 0 {
		var extras []string
		for _, col := range extraFields {
			if slices.Contains([]string{"timestamp", "status", "message"}, col) {
				continue
			}
			if val := extractExportFieldValue(e, col); val != "" {
				extras = append(extras, col+"="+val)
			}
		}
		if len(extras) > 0 {
			sb.WriteString(" | ")
			sb.WriteString(strings.Join(extras, " "))
		}
	}
	return sb.String()
}

func formatTextScope(e *UnifiedLogEntry) string {
	if e.Source == LogSourceMiddleware {
		parts := make([]string, 0, 3)
		for _, p := range []string{LogSourceMiddleware, e.Service, firstNonEmptyString(e.Target, e.Host)} {
			if strings.TrimSpace(p) != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "/")
		}
	}
	parts := make([]string, 0, 3)
	for _, p := range []string{e.Namespace, e.Service, e.Pod} {
		if strings.TrimSpace(p) != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "/")
	}
	return firstNonEmptyString(e.Target, e.Host, e.Source, "-")
}

func extractExportFieldValue(e *UnifiedLogEntry, col string) string {
	clean := strings.TrimSpace(col)
	switch strings.ToLower(clean) {
	case "timestamp":
		return e.Timestamp.UTC().Format(time.RFC3339Nano)
	case "target":
		return e.Target
	case "message":
		return e.Message
	}
	if strings.HasPrefix(clean, "@") {
		k := strings.TrimPrefix(clean, "@")
		return firstNonEmptyString(e.Fields[k], e.Fields[clean])
	}
	if v := extractEntryFieldValue(e, clean); v != "" {
		return v
	}
	return e.Fields[clean]
}
