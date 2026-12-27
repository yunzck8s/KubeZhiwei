package controller

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	webui "github.com/yunzck8s/KubeZhiwei/web"
)

// 缓存策略回归防护：index.html 必须回源校验，assets/ 下的哈希文件才可长缓存。
// 这条一旦退化，发新版后浏览器会继续用旧 index.html（引用旧 bundle 名），
// 表现为「代码没生效」，且只能靠用户硬刷新——历史上真实发生过。
//
// 未内嵌前端（默认构建，无 embed_ui 标签）时 RegisterUIRoutes 只注册提示路由，
// 此时跳过断言：本测试保护的是内嵌构建下的行为。
func TestUICacheHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterUIRoutes(r)

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	if w := get("/"); w.Code == http.StatusServiceUnavailable {
		t.Skip("前端未内嵌（无 embed_ui 标签），跳过缓存头断言")
	}

	// index.html 与 SPA 回退路径：no-cache（允许缓存但每次必须回源校验）
	for _, p := range []string{"/", "/index.html", "/ai-assistant", "/nodes/node-1", "/apm/applications", "/crds/applications.argoproj.io"} {
		w := get(p)
		if w.Code != http.StatusOK {
			t.Errorf("%s 应返回 200，实际 %d", p, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s 的 Cache-Control 应为 no-cache，实际 %q", p, got)
		}
	}

	// 内嵌 index.html 必须使用根绝对路径引用 favicon，不能用相对路径 ./favicon.svg（嵌套路由会请求成 /apm/favicon.svg）
	rootResp := get("/")
	if rootResp.Code != http.StatusOK {
		t.Fatalf("/ 应返回 200，实际 %d", rootResp.Code)
	}
	rootBody := rootResp.Body.String()
	if !strings.Contains(rootBody, `href="/favicon.svg`) || strings.Contains(rootBody, `href="./favicon.svg`) {
		t.Errorf("index.html 必须使用根绝对路径 href=\"/favicon.svg...\"，实际 HTML 片段:\n%s", rootBody)
	}

	// 无哈希的根文件同样要回源校验，且必须以 SVG MIME 返回
	favResp := get("/favicon.svg")
	if favResp.Code != http.StatusOK {
		t.Fatalf("/favicon.svg 应返回 200，实际 %d", favResp.Code)
	}
	if got := favResp.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("favicon.svg 的 Cache-Control 应为 no-cache，实际 %q", got)
	}
	if ct := favResp.Header().Get("Content-Type"); !strings.Contains(strings.ToLower(ct), "svg") {
		t.Errorf("favicon.svg 的 Content-Type 应包含 svg，实际 %q", ct)
	}

	// 缺失的 favicon 请求不得回退返回 200 index.html，必须 404 + no-store
	for _, p := range []string{"/favicon.ico", "/apm/favicon.svg"} {
		mw := get(p)
		if mw.Code != http.StatusNotFound {
			t.Errorf("缺失的 favicon %s 应 404，实际 %d", p, mw.Code)
		}
		if got := mw.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("缺失的 favicon %s 的 Cache-Control 应为 no-store，实际 %q", p, got)
		}
	}

	// assets/ 下文件名含内容哈希，必须长缓存——否则每次导航都白白回源拉几 MB bundle
	asset := firstAssetPath(t)
	w := get(asset)
	if w.Code != http.StatusOK {
		t.Fatalf("%s 应 200，实际 %d", asset, w.Code)
	}
	if got := w.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("%s 的 Cache-Control 应含 immutable，实际 %q", asset, got)
	}

	// 不存在的 assets/ 资源（如发版后旧页面懒加载旧哈希 chunk）必须返 404，不得回退返 200 index.html
	if w := get("/assets/nonexistent-chunk.js"); w.Code != http.StatusNotFound {
		t.Errorf("不存在的 /assets/ 资源应 404，实际 %d", w.Code)
	}
}

// firstAssetPath 从内嵌 dist 里取一个 assets/ 文件的请求路径
func firstAssetPath(t *testing.T) string {
	t.Helper()
	entries, err := fs.ReadDir(webui.DistFS(), "assets")
	if err != nil || len(entries) == 0 {
		t.Skip("内嵌产物无 assets 目录，跳过长缓存断言")
	}
	return "/assets/" + entries[0].Name()
}

// SPA 兜底不得吞掉接口 404：打错的 /api/xxx 必须拿到 404 JSON 而不是 200 index.html，
// 否则调用方只能靠解析 HTML 才能发现自己写错了地址。
// 该行为在「未内嵌前端」与「已内嵌」两种构建下都必须成立，故不 Skip。
func TestUIFallbackDoesNotSwallowAPI404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterUIRoutes(r)

	req := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}

	for _, p := range []string{"/api/k8s/nonexistent", "/api", "/ws", "/ws/log"} {
		w := req(http.MethodGet, p)
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s 应 404，实际 %d", p, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("GET %s 的 Content-Type 应为 JSON，实际 %q", p, ct)
		}
	}

	// 非 GET 一律 404，不返回前端外壳
	if w := req(http.MethodPost, "/overview"); w.Code != http.StatusNotFound {
		t.Errorf("POST /overview 应 404，实际 %d", w.Code)
	}
}
