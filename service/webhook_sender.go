package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// WeChatMessage 企业微信消息结构 (markdown 类型)
type WeChatMessage struct {
	MsgType  string          `json:"msgtype"`
	Markdown MarkdownMessage `json:"markdown"`
}

type MarkdownMessage struct {
	Content string `json:"content"`
}

// WeChatMarkdownV2Message 企业微信 markdown_v2 消息结构
// 支持更丰富的 Markdown 格式：表格、列表、代码块等
// 内容限制：4096 字节
type WeChatMarkdownV2Message struct {
	MsgType    string            `json:"msgtype"`
	MarkdownV2 MarkdownV2Content `json:"markdown_v2"`
}

type MarkdownV2Content struct {
	Content        string          `json:"content"`
	AttachmentIDs  []string        `json:"attachment_ids,omitempty"`  // 可选：附件ID列表
	ClickableLinks []ClickableLink `json:"clickable_links,omitempty"` // 可选：可点击链接
}

type ClickableLink struct {
	URL  string `json:"url"`
	Text string `json:"text"`
}

// MaxWeChatMessageBytes 企业微信消息内容最大字节数
const MaxWeChatMessageBytes = 4096

// 文件上传阈值
const (
	FileUploadBytesThreshold = 8192 // 超过8KB使用文件发送
	FileUploadPagesThreshold = 2    // 超过2页使用文件发送
)

// WeChatFileMessage 企业微信文件消息结构
type WeChatFileMessage struct {
	MsgType string         `json:"msgtype"`
	File    WeChatFileInfo `json:"file"`
}

// WeChatFileInfo 文件信息
type WeChatFileInfo struct {
	MediaID string `json:"media_id"`
}

// WeChatUploadResponse 企业微信文件上传响应
type WeChatUploadResponse struct {
	ErrCode   int    `json:"errcode"`
	ErrMsg    string `json:"errmsg"`
	Type      string `json:"type"`
	MediaID   string `json:"media_id"`
	CreatedAt string `json:"created_at"`
}

// 钉钉消息结构
type DingTalkMessage struct {
	MsgType  string           `json:"msgtype"`
	Markdown DingTalkMarkdown `json:"markdown"`
}

type DingTalkMarkdown struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// 飞书消息结构
type FeishuMessage struct {
	MsgType string        `json:"msg_type"`
	Content FeishuContent `json:"content"`
}

type FeishuContent struct {
	Text string `json:"text"`
}

// alertHTTPClient 告警推送专用 HTTP 客户端（强制 10s 超时，防止远端连接半开永久卡死检测协程）
var alertHTTPClient = &http.Client{Timeout: 10 * time.Second}

const maxAlertResponseBytes = 64 * 1024

// SendAlert 发送告警到指定客户端
func SendAlert(client, webhookURL string, message interface{}) error {
	return SendAlertWithContext(context.Background(), client, webhookURL, message)
}

// SendAlertWithContext 携带上下文发送告警到指定客户端；校验 HTTP 2xx，并对企业微信响应体检查 errcode != 0
func SendAlertWithContext(ctx context.Context, client, webhookURL string, message interface{}) error {
	if ctx == nil {
		ctx = context.Background()
	}
	jsonData, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("[%s] JSON编码失败: %w", client, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(jsonData))
	if err != nil {
		return fmt.Errorf("[%s] 创建HTTP请求失败: %w", client, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := alertHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("[%s] HTTP请求失败: %w", client, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			log.Printf("[%s] 关闭响应体失败: %v", client, err)
		}
	}()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAlertResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("[%s] 返回错误状态码: %d, 响应: %s",
			client, resp.StatusCode, string(body))
	}

	// 企业微信 Webhook 业务报错经常仍返回 HTTP 200，需要解析 JSON errcode
	if client == "wechat" && readErr == nil && len(bytes.TrimSpace(body)) > 0 {
		var wecomResp struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(body, &wecomResp) == nil && wecomResp.ErrCode != 0 {
			return fmt.Errorf("[%s] 企业微信返回错误: errcode=%d, errmsg=%s",
				client, wecomResp.ErrCode, wecomResp.ErrMsg)
		}
	}

	return nil
}

// SplitMessageByBytes 将消息内容按字节数分割（按行分割，保持 Markdown 结构完整）
// 用于处理企业微信 4096 字节限制
// 特性：
//   - 按行分割，不会在行中间截断
//   - 表格跨页时自动补充表头
//   - 返回分割后的消息块列表
func SplitMessageByBytes(content string, maxBytes int) []string {
	if len(content) <= maxBytes {
		return []string{content}
	}

	lines := strings.Split(content, "\n")
	var chunks []string
	var currentChunk strings.Builder
	currentBytes := 0

	// 表格状态跟踪
	var tableHeader string    // 当前表格的表头行
	var tableSeparator string // 当前表格的分隔行 (|---|---|)
	inTable := false

	// 预留字节用于分页标记
	reserveBytes := 50

	for _, line := range lines {
		lineBytes := len(line) + 1 // +1 for newline

		// 检测是否是表格行
		trimmedLine := strings.TrimSpace(line)
		isTableRow := strings.HasPrefix(trimmedLine, "|") && strings.HasSuffix(trimmedLine, "|")
		isTableSeparator := isTableRow && strings.Contains(trimmedLine, "---")

		// 更新表格状态
		if isTableRow {
			if !inTable {
				// 进入表格，记录表头
				inTable = true
				tableHeader = line
				tableSeparator = "" // 等待下一行的分隔符
			} else if tableSeparator == "" && isTableSeparator {
				// 记录分隔行
				tableSeparator = line
			}
		} else if inTable && trimmedLine == "" {
			// 空行表示表格结束
			inTable = false
			tableHeader = ""
			tableSeparator = ""
		}

		// 检查添加此行是否会超过限制
		if currentBytes+lineBytes > maxBytes-reserveBytes {
			// 保存当前块
			if currentChunk.Len() > 0 {
				chunks = append(chunks, currentChunk.String())
			}

			// 开始新块
			currentChunk.Reset()
			currentBytes = 0

			// 如果在表格中间分割，需要在新块开头补充表头
			if inTable && tableHeader != "" && tableSeparator != "" {
				// 不是表头行或分隔行时才补充
				if line != tableHeader && line != tableSeparator {
					currentChunk.WriteString(tableHeader)
					currentChunk.WriteString("\n")
					currentChunk.WriteString(tableSeparator)
					currentChunk.WriteString("\n")
					currentBytes = len(tableHeader) + len(tableSeparator) + 2
				}
			}
		}

		// 添加当前行
		currentChunk.WriteString(line)
		currentChunk.WriteString("\n")
		currentBytes += lineBytes
	}

	// 添加最后一块
	if currentChunk.Len() > 0 {
		chunks = append(chunks, strings.TrimSuffix(currentChunk.String(), "\n"))
	}

	// 为每块添加分页标记（末尾）
	total := len(chunks)
	if total > 1 {
		for i := range chunks {
			pageFooter := fmt.Sprintf("\n\n---\n📄 第 %d/%d 页", i+1, total)
			chunks[i] = chunks[i] + pageFooter
		}
	}

	return chunks
}

// TruncateByBytes 截断消息到指定字节数
// 用于单条消息不需要分页的场景
func TruncateByBytes(content string, maxBytes int) string {
	if len(content) <= maxBytes {
		return content
	}

	runes := []rune(content)
	result := ""
	currentBytes := 0
	truncateNotice := "\n\n...(内容过长，已截断)"
	reserveBytes := len(truncateNotice)

	for _, r := range runes {
		runeBytes := len(string(r))
		if currentBytes+runeBytes > maxBytes-reserveBytes {
			break
		}
		result += string(r)
		currentBytes += runeBytes
	}

	return result + truncateNotice
}
