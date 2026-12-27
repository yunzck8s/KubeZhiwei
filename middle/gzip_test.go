package middle

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newGzipTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Gzip())
	return r
}

func gunzipBytes(t *testing.T, data []byte) string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("io.ReadAll(gzip) failed: %v", err)
	}
	return string(out)
}

func TestGzipCompressesLargeJSONAndSetsVary(t *testing.T) {
	r := newGzipTestRouter()
	large := strings.Repeat("kubea-overview-payload-", 120)
	r.GET("/api/k8s/large", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"payload": large})
	})

	req := httptest.NewRequest(http.MethodGet, "/api/k8s/large", nil)
	req.Header.Set("Accept-Encoding", "deflate, gzip;q=0.9")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if got := w.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", got)
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary to contain Accept-Encoding, got %q", w.Header().Get("Vary"))
	}
	decoded := gunzipBytes(t, w.Body.Bytes())
	if !strings.Contains(decoded, large) {
		t.Fatalf("decompressed payload mismatch")
	}
}

func TestGzipSkipsWhenClientDoesNotAcceptOrQZero(t *testing.T) {
	r := newGzipTestRouter()
	large := strings.Repeat("x", 2048)
	r.GET("/api/k8s/data", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})

	for _, ae := range []string{"", "br, deflate", "gzip;q=0"} {
		req := httptest.NewRequest(http.MethodGet, "/api/k8s/data", nil)
		if ae != "" {
			req.Header.Set("Accept-Encoding", ae)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("Accept-Encoding=%q should not gzip, got %q", ae, w.Header().Get("Content-Encoding"))
		}
		if w.Body.String() != large {
			t.Fatalf("Accept-Encoding=%q body mismatch", ae)
		}
	}
}

func TestGzipSkipsSmallPayloadsAndSpecialStatuses(t *testing.T) {
	r := newGzipTestRouter()
	r.GET("/api/small", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	r.HEAD("/api/large-head", func(c *gin.Context) {
		c.String(http.StatusOK, strings.Repeat("h", 2048))
	})
	r.GET("/api/empty", func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	r.GET("/api/notmod", func(c *gin.Context) {
		c.Status(http.StatusNotModified)
	})

	for _, tc := range []struct {
		method string
		path   string
		code   int
	}{
		{http.MethodGet, "/api/small", http.StatusOK},
		{http.MethodGet, "/api/empty", http.StatusNoContent},
		{http.MethodGet, "/api/notmod", http.StatusNotModified},
		{http.MethodHead, "/api/large-head", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s %s code=%d want %d", tc.method, tc.path, w.Code, tc.code)
		}
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s %s should not be gzipped", tc.method, tc.path)
		}
	}
}

func TestGzipBypassesStreamingDownloadAndBinaryEndpoints(t *testing.T) {
	r := newGzipTestRouter()
	large := strings.Repeat("stream-data-", 200)

	r.POST("/api/agent/chat", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString("data: " + large + "\n\n")
		c.Writer.Flush()
	})
	r.GET("/api/k8s/hosts/h1/sftp/download", func(c *gin.Context) {
		c.Header("Content-Type", "application/octet-stream")
		c.String(http.StatusOK, large)
	})
	r.GET("/api/k8s/dump/download", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})
	r.GET("/api/k8s/logs/export", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})
	r.GET("/api/agent/files/raw", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})
	r.GET("/ws/log", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})
	r.GET("/api/preencoded", func(c *gin.Context) {
		c.Header("Content-Encoding", "br")
		c.String(http.StatusOK, large)
	})
	r.GET("/api/image", func(c *gin.Context) {
		c.Data(http.StatusOK, "image/png", []byte(large))
	})
	r.GET("/api/sse-accept", func(c *gin.Context) {
		c.String(http.StatusOK, large)
	})

	cases := []struct {
		method string
		path   string
		accept string
		wantCE string
	}{
		{http.MethodPost, "/api/agent/chat", "", ""},
		{http.MethodGet, "/api/k8s/hosts/h1/sftp/download", "", ""},
		{http.MethodGet, "/api/k8s/dump/download", "", ""},
		{http.MethodGet, "/api/k8s/logs/export", "", ""},
		{http.MethodGet, "/api/agent/files/raw", "", ""},
		{http.MethodGet, "/ws/log", "", ""},
		{http.MethodGet, "/api/preencoded", "", "br"},
		{http.MethodGet, "/api/image", "", ""},
		{http.MethodGet, "/api/sse-accept", "text/event-stream", ""},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Content-Encoding"); got != tc.wantCE {
			t.Fatalf("%s %s Content-Encoding=%q want %q", tc.method, tc.path, got, tc.wantCE)
		}
		if !strings.Contains(w.Body.String(), large) {
			t.Fatalf("%s %s body was altered unexpectedly", tc.method, tc.path)
		}
	}
}

func TestGzipMultiChunkWriteAndFlusher(t *testing.T) {
	r := newGzipTestRouter()
	chunk := strings.Repeat("chunk-", 100) // 600 bytes per write
	r.GET("/api/chunked", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		_, _ = c.Writer.WriteString(chunk)
		_, _ = c.Writer.WriteString(chunk)
		c.Writer.(http.Flusher).Flush()
		_, _ = c.Writer.WriteString(chunk)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/chunked", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", w.Header().Get("Content-Encoding"))
	}
	if !w.Flushed {
		t.Fatalf("expected underlying ResponseWriter.Flush to be called")
	}
	decoded := gunzipBytes(t, w.Body.Bytes())
	if decoded != chunk+chunk+chunk {
		t.Fatalf("decoded length=%d want %d", len(decoded), 3*len(chunk))
	}
}

type hijackTestWriter struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackTestWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

func (h *hijackTestWriter) CloseNotify() <-chan bool {
	return make(chan bool)
}

func (h *hijackTestWriter) Flush() {
	h.ResponseRecorder.Flush()
}

func TestGzipHijackerPassthrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Gzip())
	r.GET("/api/hijack", func(c *gin.Context) {
		hj, ok := c.Writer.(http.Hijacker)
		if !ok {
			t.Fatal("c.Writer does not implement http.Hijacker")
		}
		_, _, _ = hj.Hijack()
	})

	rec := &hijackTestWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/api/hijack", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	r.ServeHTTP(rec, req)

	if !rec.hijacked {
		t.Fatalf("expected underlying Hijack to be invoked")
	}
}
