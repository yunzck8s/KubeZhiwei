//go:build embed_ui

// 该文件仅在使用 `-tags embed_ui` 构建后端时编译，把前端构建产物 web/dist 内嵌进二进制。
// 构建流程：先 `cd web && npm run build` 生成 dist，再 `go build -tags embed_ui` 编译后端。
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// Enabled 表示前端已内嵌，可由 Go 直接托管。
const Enabled = true

// DistFS 返回去掉 dist 前缀后的前端静态文件系统。
func DistFS() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return distFS
	}
	return sub
}
