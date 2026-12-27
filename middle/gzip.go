package middle

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

const gzipMinSize = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

// Gzip 为满足条件的 HTTP 响应启用透明 gzip 压缩（< 1024B、WS/SSE/下载流、预压缩与 204/304/HEAD 自动跳过）。
func Gzip() gin.HandlerFunc {
	return func(c *gin.Context) {
		if shouldBypassGzipRequest(c) {
			c.Next()
			return
		}
		if !acceptsGzipEncoding(c.GetHeader("Accept-Encoding")) {
			ensureVaryAcceptEncoding(c.Writer.Header())
			c.Next()
			return
		}

		origWriter := c.Writer
		gw := &gzipResponseWriter{
			ResponseWriter: origWriter,
			method:         c.Request.Method,
		}
		c.Writer = gw
		defer func() {
			gw.finish()
			c.Writer = origWriter
		}()

		c.Next()
	}
}

func shouldBypassGzipRequest(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return true
	}
	if c.Request.Method == http.MethodHead {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(c.GetHeader("Upgrade")), "websocket") {
		return true
	}
	p := c.Request.URL.Path
	if p == "/ws" || strings.HasPrefix(p, "/ws/") {
		return true
	}
	if strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/event-stream") {
		return true
	}
	if isStreamingOrDownloadPath(p) {
		return true
	}
	return false
}

func isStreamingOrDownloadPath(p string) bool {
	switch p {
	case "/api/agent/chat",
		"/api/agent/chat/attach",
		"/api/agent/skills/install",
		"/api/agent/files/download",
		"/api/agent/files/raw",
		"/api/k8s/pod/arthas/upload",
		"/api/k8s/dump/download",
		"/api/k8s/logs/export":
		return true
	}
	if strings.HasPrefix(p, "/api/k8s/hosts/") && strings.HasSuffix(p, "/sftp/download") {
		return true
	}
	return false
}

func acceptsGzipEncoding(header string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		encoding := part
		qVal := 1.0
		if idx := strings.IndexByte(part, ';'); idx >= 0 {
			encoding = strings.TrimSpace(part[:idx])
			params := part[idx+1:]
			for _, param := range strings.Split(params, ";") {
				kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
				if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64); err == nil {
						qVal = parsed
					}
				}
			}
		}
		if strings.EqualFold(encoding, "gzip") && qVal > 0 {
			return true
		}
	}
	return false
}

func ensureVaryAcceptEncoding(h http.Header) {
	for _, v := range h.Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

func isBypassedContentType(ct string) bool {
	if ct == "" {
		return false
	}
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = ct[:idx]
	}
	ct = strings.ToLower(strings.TrimSpace(ct))
	switch ct {
	case "text/event-stream",
		"application/octet-stream",
		"application/gzip",
		"application/x-gzip",
		"application/zip",
		"application/x-zip-compressed":
		return true
	}
	return strings.HasPrefix(ct, "image/") ||
		strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "audio/")
}

type gzipResponseWriter struct {
	gin.ResponseWriter
	method     string
	statusCode int
	buf        []byte
	gz         *gzip.Writer
	decided    bool
	compressed bool
	bypassed   bool
	headerSent bool
}

func (w *gzipResponseWriter) Status() int {
	if w.statusCode != 0 {
		return w.statusCode
	}
	return w.ResponseWriter.Status()
}

func (w *gzipResponseWriter) Size() int {
	if w.decided {
		return w.ResponseWriter.Size()
	}
	if len(w.buf) > 0 {
		return len(w.buf)
	}
	return w.ResponseWriter.Size()
}

func (w *gzipResponseWriter) Written() bool {
	return len(w.buf) > 0 || w.compressed || w.headerSent || w.ResponseWriter.Written()
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.decided {
		if !w.headerSent {
			w.statusCode = code
			w.ResponseWriter.WriteHeader(code)
			w.headerSent = true
		}
		return
	}
	w.statusCode = code
	if code == http.StatusNoContent || code == http.StatusNotModified || (code >= 100 && code < 200) {
		_ = w.bypass()
	}
}

func (w *gzipResponseWriter) WriteHeaderNow() {
	if !w.decided {
		if !w.shouldBypassHeaders() && len(w.buf) >= gzipMinSize {
			_ = w.startGzip()
		} else {
			_ = w.bypass()
		}
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *gzipResponseWriter) Write(data []byte) (int, error) {
	if w.bypassed {
		return w.ResponseWriter.Write(data)
	}
	if w.compressed {
		return w.gz.Write(data)
	}

	if w.shouldBypassHeaders() {
		if err := w.bypass(); err != nil {
			return 0, err
		}
		return w.ResponseWriter.Write(data)
	}

	if len(w.buf)+len(data) < gzipMinSize {
		w.buf = append(w.buf, data...)
		return len(data), nil
	}

	if err := w.startGzip(); err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return 0, nil
	}
	return w.gz.Write(data)
}

func (w *gzipResponseWriter) WriteString(s string) (int, error) {
	if w.bypassed {
		return w.ResponseWriter.WriteString(s)
	}
	return w.Write([]byte(s))
}

func (w *gzipResponseWriter) Flush() {
	if w.compressed {
		if w.gz != nil {
			_ = w.gz.Flush()
		}
		w.ResponseWriter.Flush()
		return
	}
	if w.bypassed {
		w.ResponseWriter.Flush()
		return
	}
	if !w.shouldBypassHeaders() && len(w.buf) >= gzipMinSize {
		if err := w.startGzip(); err == nil && w.gz != nil {
			_ = w.gz.Flush()
		}
		w.ResponseWriter.Flush()
		return
	}
	_ = w.bypass()
	w.ResponseWriter.Flush()
}

func (w *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.decided = true
	w.bypassed = true
	return w.ResponseWriter.Hijack()
}

func (w *gzipResponseWriter) shouldBypassHeaders() bool {
	if w.method == http.MethodHead {
		return true
	}
	code := w.Status()
	if code == http.StatusNoContent || code == http.StatusNotModified || (code >= 100 && code < 200) {
		return true
	}
	h := w.ResponseWriter.Header()
	if strings.TrimSpace(h.Get("Content-Encoding")) != "" {
		return true
	}
	return isBypassedContentType(h.Get("Content-Type"))
}

func (w *gzipResponseWriter) startGzip() error {
	if w.decided {
		return nil
	}
	w.decided = true
	w.compressed = true

	h := w.ResponseWriter.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	ensureVaryAcceptEncoding(h)

	code := w.statusCode
	if code == 0 {
		code = http.StatusOK
		w.statusCode = code
	}
	if !w.headerSent {
		w.ResponseWriter.WriteHeader(code)
		w.headerSent = true
	}

	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz

	if len(w.buf) > 0 {
		buf := w.buf
		w.buf = nil
		if _, err := w.gz.Write(buf); err != nil {
			return err
		}
	}
	return nil
}

func (w *gzipResponseWriter) bypass() error {
	if w.decided {
		return nil
	}
	w.decided = true
	w.bypassed = true

	if w.statusCode != 0 && !w.headerSent {
		w.ResponseWriter.WriteHeader(w.statusCode)
		w.headerSent = true
	}
	if len(w.buf) > 0 {
		buf := w.buf
		w.buf = nil
		if _, err := w.ResponseWriter.Write(buf); err != nil {
			return err
		}
	}
	return nil
}

func (w *gzipResponseWriter) finish() {
	if w.compressed {
		if w.gz != nil {
			_ = w.gz.Close()
			w.gz.Reset(io.Discard)
			gzipWriterPool.Put(w.gz)
			w.gz = nil
		}
		return
	}
	if !w.decided {
		_ = w.bypass()
	}
}
