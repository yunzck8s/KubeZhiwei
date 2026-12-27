package controller

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/yunzck8s/KubeZhiwei/middle"
	webui "github.com/yunzck8s/KubeZhiwei/web"
)

// RegisterUIRoutes 在根路径 / 下托管前端单页应用（SPA）。
// 前端构建产物通过 web 包内嵌（需使用 `-tags embed_ui` 构建，见 web/README.md）。
// 未内嵌时返回提示信息，不影响其它接口。
//
// 注意：全局 CORS 中间件（middle.Cors）会在每个响应上预设
// Content-Type: application/json。gin 的 c.Data 只在 Content-Type 未设置时才写入，
// 因此这里必须用 c.Header 显式覆盖为正确的 MIME 类型（c.Header 走 Set，会覆盖）。
//
// 缓存策略：assets/ 下的文件名带内容哈希（Vite 生成），内容变了文件名一定变，
// 可以放心长缓存；index.html 与根目录下的图标不带哈希，必须每次回源校验——
// 否则发新版后浏览器仍用旧 index.html，它引用的还是旧 bundle 文件名，
// 表现为「代码没生效」，只能靠用户硬刷新。
func RegisterUIRoutes(r *gin.Engine) {
	if !webui.Enabled {
		hint := func(c *gin.Context) {
			c.Header("Content-Type", "text/plain; charset=utf-8")
			c.String(http.StatusServiceUnavailable,
				"前端未内嵌：请先 `cd web && npm run build` 生成 dist，再用 `go build -tags embed_ui` 构建后端。")
		}
		r.GET("/", hint)
		r.NoRoute(func(c *gin.Context) {
			if middle.IsAPIPath(c.Request.URL.Path) || c.Request.Method != http.MethodGet {
				notFoundJSON(c)
				return
			}
			hint(c)
		})
		return
	}

	dist := webui.DistFS()
	index, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return
	}

	// 显式覆盖 Content-Type（绕过 CORS 预设的 application/json），写出 index.html。
	// no-cache = 允许缓存但每次必须回源校验（不是「不缓存」），保证发版后立即拿到新 bundle 引用
	serveIndex := func(c *gin.Context) {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Header("Cache-Control", "no-cache")
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write(index)
	}

	// 按扩展名推断 MIME 并显式覆盖，写出静态资源字节
	serveFile := func(c *gin.Context, rel string, content []byte) {
		ct := mime.TypeByExtension(path.Ext(rel))
		if ct == "" {
			ct = "application/octet-stream"
		}
		c.Header("Content-Type", ct)
		// assets/ 下由 Vite 生成、文件名含内容哈希 → 可长缓存且永不失效；
		// 其余（favicon.svg / icons.svg 等无哈希文件）同 index.html 走回源校验
		if strings.HasPrefix(rel, "assets/") {
			c.Header("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			c.Header("Cache-Control", "no-cache")
		}
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write(content)
	}

	r.GET("/", serveIndex)

	// SPA 兜底：前端路由（/overview、/nodes/:name…）与根目录下的静态文件都走这里。
	//
	// 必须显式排除 API 路径与非 GET，否则打错的 /api/xxx 会拿到 200 index.html
	// 而不是 404，调用方只能靠解析 HTML 才能发现自己写错了地址。
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		if middle.IsAPIPath(p) || c.Request.Method != http.MethodGet {
			notFoundJSON(c)
			return
		}
		if content, err := fs.ReadFile(dist, strings.TrimPrefix(p, "/")); err == nil {
			serveFile(c, strings.TrimPrefix(p, "/"), content)
			return
		}
		// assets/ 下未命中的带哈希静态资源（如发版后旧页面请求旧 chunk）及缺失的 favicon
		// 直接返 404，不得回退返回 200 index.html
		if strings.HasPrefix(p, "/assets/") || isMissingFaviconPath(p) {
			c.Header("Cache-Control", "no-store")
			c.Status(http.StatusNotFound)
			return
		}
		serveIndex(c)
	})
}

func isMissingFaviconPath(p string) bool {
	base := path.Base(p)
	return base == "favicon.ico" || base == "favicon.svg"
}

func notFoundJSON(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{"msg": "接口不存在", "data": nil})
}
