//go:build !embed_ui

// 默认构建（不带 embed_ui 标签）：不内嵌前端，保证 `go build ./...` 在未构建前端时也能通过。
package web

import "io/fs"

// Enabled 为 false 表示前端未内嵌。
const Enabled = false

// DistFS 在未内嵌时返回 nil。
func DistFS() fs.FS { return nil }
