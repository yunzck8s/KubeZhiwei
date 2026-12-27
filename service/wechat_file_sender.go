package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/wonderivan/logger"
)

const (
	// MinWeChatFileBytes 企业微信上传临时文件最小字节数
	MinWeChatFileBytes = 5
	// MaxWeChatFileBytes 企业微信上传临时文件最大字节数（20 MiB）
	MaxWeChatFileBytes       = 20 * 1024 * 1024
	maxWeChatUploadRespBytes = 1024 * 1024
)

// wechatUploadHTTPClient 企业微信文件上传专用客户端（30s 超时）
var wechatUploadHTTPClient = &http.Client{Timeout: 30 * time.Second}

// WeChatFileSender 企业微信文件发送服务
var WeChatFileSender weChatFileSender

type weChatFileSender struct{}

// ExtractWebhookKey 从 webhook URL 中提取 key
// 示例: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx -> xxx
func (w *weChatFileSender) ExtractWebhookKey(webhookURL string) (string, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(webhookURL))
	if err != nil {
		return "", fmt.Errorf("解析 webhook URL 失败: %w", err)
	}

	key := strings.TrimSpace(parsedURL.Query().Get("key"))
	if key == "" {
		return "", fmt.Errorf("webhook URL 中未找到 key 参数")
	}

	return key, nil
}

// UploadFile 上传文件到企业微信，返回 media_id
func (w *weChatFileSender) UploadFile(webhookKey, filename string, content []byte) (string, error) {
	return w.UploadFileWithContext(context.Background(), webhookKey, filename, content)
}

// UploadFileWithContext 携带上下文上传文件到企业微信，返回 media_id
func (w *weChatFileSender) UploadFileWithContext(ctx context.Context, webhookKey, filename string, content []byte) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	webhookKey = strings.TrimSpace(webhookKey)
	if webhookKey == "" {
		return "", fmt.Errorf("webhook key 不能为空")
	}
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "", fmt.Errorf("上传文件名不能为空")
	}
	if len(content) < MinWeChatFileBytes {
		return "", fmt.Errorf("文件内容过小（%d 字节），企业微信要求至少 %d 字节", len(content), MinWeChatFileBytes)
	}
	if len(content) > MaxWeChatFileBytes {
		return "", fmt.Errorf("文件大小超出企业微信限制（%d 字节 > %d 字节）", len(content), MaxWeChatFileBytes)
	}

	uploadURL := fmt.Sprintf("https://qyapi.weixin.qq.com/cgi-bin/webhook/upload_media?key=%s&type=file", url.QueryEscape(webhookKey))

	// 创建 multipart form
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	// 添加文件字段
	part, err := writer.CreateFormFile("media", filename)
	if err != nil {
		return "", fmt.Errorf("创建 form file 失败: %w", err)
	}

	if _, err := part.Write(content); err != nil {
		return "", fmt.Errorf("写入文件内容失败: %w", err)
	}

	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("关闭 multipart writer 失败: %w", err)
	}

	// 发送请求
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, &buf)
	if err != nil {
		return "", fmt.Errorf("创建请求失败: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := wechatUploadHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("上传文件请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 读取响应
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWeChatUploadRespBytes))
	if err != nil {
		return "", fmt.Errorf("读取响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("上传文件返回错误状态码: %d, 响应: %s", resp.StatusCode, string(body))
	}

	// 解析响应
	var uploadResp WeChatUploadResponse
	if err := json.Unmarshal(body, &uploadResp); err != nil {
		return "", fmt.Errorf("解析响应失败: %w, body: %s", err, string(body))
	}

	if uploadResp.ErrCode != 0 {
		return "", fmt.Errorf("上传文件失败, errcode: %d, errmsg: %s", uploadResp.ErrCode, uploadResp.ErrMsg)
	}

	logger.Info("文件上传成功, media_id: %s, type: %s", uploadResp.MediaID, uploadResp.Type)
	return uploadResp.MediaID, nil
}

// SendFileMessage 发送文件消息到企业微信群
func (w *weChatFileSender) SendFileMessage(webhookURL, mediaID string) error {
	return w.SendFileMessageWithContext(context.Background(), webhookURL, mediaID)
}

// SendFileMessageWithContext 携带上下文发送文件消息到企业微信群
func (w *weChatFileSender) SendFileMessageWithContext(ctx context.Context, webhookURL, mediaID string) error {
	if strings.TrimSpace(mediaID) == "" {
		return fmt.Errorf("media_id 不能为空")
	}
	message := WeChatFileMessage{
		MsgType: "file",
		File: WeChatFileInfo{
			MediaID: mediaID,
		},
	}

	return SendAlertWithContext(ctx, "wechat", webhookURL, message)
}

// SanitizeReportFilename 清理报告文件名中的路径穿越与不安全字符，并确保以 .html 结尾
func SanitizeReportFilename(raw string) string {
	return SanitizeReportFilenameWithExt(raw, ".html")
}

// SanitizeReportFilenameWithExt 清理报告文件名中的路径穿越与不安全字符，并确保以指定扩展名结尾（默认 .html）
func SanitizeReportFilenameWithExt(raw, ext string) string {
	const fallbackName = "kubea-report"
	normExt := strings.ToLower(strings.TrimSpace(ext))
	if normExt == "" || normExt == "." {
		normExt = ".html"
	} else if !strings.HasPrefix(normExt, ".") {
		normExt = "." + normExt
	}

	s := strings.TrimSpace(raw)
	if s == "" {
		return fallbackName + normExt
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = path.Base(s)
	if s == "." || s == ".." || s == "/" || s == "" {
		return fallbackName + normExt
	}
	for _, suf := range []string{normExt, ".html", ".htm", ".pdf"} {
		if len(s) >= len(suf) && strings.EqualFold(s[len(s)-len(suf):], suf) {
			s = s[:len(s)-len(suf)]
			break
		}
	}

	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		if unicode.IsControl(r) || r == '/' || r == '\\' || r == ':' || r == '*' ||
			r == '?' || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>' ||
			r == '|' || r == ';' {
			if !lastUnderscore && b.Len() > 0 {
				b.WriteByte('_')
				lastUnderscore = true
			}
			continue
		}
		b.WriteRune(r)
		lastUnderscore = (r == '_')
	}

	cleaned := strings.Trim(b.String(), " ._-\t")
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", ".")
	}
	cleaned = strings.Trim(cleaned, " ._-\t")
	if cleaned == "" {
		cleaned = fallbackName
	}
	runes := []rune(cleaned)
	if len(runes) > 120 {
		cleaned = strings.TrimRight(string(runes[:120]), " ._-")
		if cleaned == "" {
			cleaned = fallbackName
		}
	}
	return cleaned + normExt
}

// SendHTMLReportWithContext 先推送可选 Markdown 摘要卡片，再上传自包含 HTML 报告并发送文件消息
func (w *weChatFileSender) SendHTMLReportWithContext(ctx context.Context, webhookURL, title, summaryMd, htmlContent, filename string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := w.ExtractWebhookKey(webhookURL)
	if err != nil {
		return fmt.Errorf("提取 webhook key 失败: %w", err)
	}
	if len(htmlContent) < MinWeChatFileBytes {
		return fmt.Errorf("HTML 报告内容过小（%d 字节），无法作为企微文件发送", len(htmlContent))
	}
	if len(htmlContent) > MaxWeChatFileBytes {
		return fmt.Errorf("HTML 报告内容过大（%d 字节），超出企微 20MiB 文件限制", len(htmlContent))
	}

	if trimmedSummary := strings.TrimSpace(summaryMd); trimmedSummary != "" {
		card := WeChatMessage{
			MsgType: "markdown",
			Markdown: MarkdownMessage{
				Content: TruncateByBytes(trimmedSummary, MaxWeChatMessageBytes-64),
			},
		}
		if err := SendAlertWithContext(ctx, "wechat", webhookURL, card); err != nil {
			return fmt.Errorf("发送企微摘要卡片失败: %w", err)
		}
	}

	safeFilename := SanitizeReportFilename(firstNonEmptyTrimmed(filename, title))
	mediaID, err := w.UploadFileWithContext(ctx, key, safeFilename, []byte(htmlContent))
	if err != nil {
		return fmt.Errorf("上传 HTML 报告文件失败: %w", err)
	}

	if err := w.SendFileMessageWithContext(ctx, webhookURL, mediaID); err != nil {
		return fmt.Errorf("发送 HTML 报告文件消息失败: %w", err)
	}

	logger.Info("HTML 报告发送成功, filename: %s", safeFilename)
	return nil
}

// SendPDFReportWithContext 上传 PDF 报告文件并发送至企业微信群；仅当 optionalCardMd 非空时追加一条 markdown 卡片
func (w *weChatFileSender) SendPDFReportWithContext(ctx context.Context, webhookURL, filename string, pdfBytes []byte, optionalCardMd string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := w.ExtractWebhookKey(webhookURL)
	if err != nil {
		return fmt.Errorf("提取 webhook key 失败: %w", err)
	}
	if len(pdfBytes) < MinWeChatFileBytes {
		return fmt.Errorf("PDF 报告内容过小（%d 字节），无法作为企微文件发送", len(pdfBytes))
	}
	if len(pdfBytes) > MaxWeChatFileBytes {
		return fmt.Errorf("PDF 报告内容过大（%d 字节），超出企微 20MiB 文件限制", len(pdfBytes))
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return fmt.Errorf("PDF 内容无效：缺少 %%PDF- 文件头")
	}

	safeFilename := SanitizeReportFilenameWithExt(filename, ".pdf")
	mediaID, err := w.UploadFileWithContext(ctx, key, safeFilename, pdfBytes)
	if err != nil {
		return fmt.Errorf("上传 PDF 报告文件失败: %w", err)
	}
	if err := w.SendFileMessageWithContext(ctx, webhookURL, mediaID); err != nil {
		return fmt.Errorf("发送 PDF 报告文件消息失败: %w", err)
	}

	if trimmedCard := strings.TrimSpace(optionalCardMd); trimmedCard != "" {
		card := WeChatMessage{
			MsgType: "markdown",
			Markdown: MarkdownMessage{
				Content: TruncateByBytes(trimmedCard, MaxWeChatMessageBytes-64),
			},
		}
		if err := SendAlertWithContext(ctx, "wechat", webhookURL, card); err != nil {
			return fmt.Errorf("发送企微提示卡片失败: %w", err)
		}
	}

	logger.Info("PDF 报告发送成功, filename: %s", safeFilename)
	return nil
}

// SendReportAsFile 便捷方法：生成 HTML 报告并发送到企业微信
// webhookURL: 企业微信 webhook 地址
// title: 报告标题
// markdownContent: Markdown 格式的报告内容
// filename: 文件名（不含扩展名）
func (w *weChatFileSender) SendReportAsFile(webhookURL, title, markdownContent, filename string) error {
	htmlContent := HTMLReportGenerator.GenerateReport(title, markdownContent)
	return w.SendHTMLReportWithContext(context.Background(), webhookURL, title, "", htmlContent, filename)
}

// ShouldUseFileUpload 判断是否应该使用文件上传方式
// content: 消息内容
// 返回: 是否使用文件上传
func ShouldUseFileUpload(content string) bool {
	// 条件1: 内容超过 8KB
	if len(content) > FileUploadBytesThreshold {
		return true
	}

	// 条件2: 分页超过 2 页
	chunks := SplitMessageByBytes(content, MaxWeChatMessageBytes)
	if len(chunks) > FileUploadPagesThreshold {
		return true
	}

	return false
}

// GenerateReportFilename 生成报告文件名
// 格式: 集群巡检报告_20240128_150405
func GenerateReportFilename(prefix string, timestamp string) string {
	// 移除时间戳中的特殊字符
	timestamp = strings.ReplaceAll(timestamp, "-", "")
	timestamp = strings.ReplaceAll(timestamp, ":", "")
	timestamp = strings.ReplaceAll(timestamp, " ", "_")

	return fmt.Sprintf("%s_%s", prefix, timestamp)
}
