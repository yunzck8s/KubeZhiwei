package third

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestClientsConnection_TestsAllWebhooks 验证：同一渠道配置多个 webhook 时，
// 连通性测试应逐个发送，而非只测第一个。
func TestClientsConnection_TestsAllWebhooks(t *testing.T) {
	var hits1, hits2 int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits1, 1)
	}))
	defer srv1.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits2, 1)
	}))
	defer srv2.Close()

	// 备份并恢复包级全局状态
	oldClients, oldNotifiers := EnabledClients, Notifiers
	defer func() { EnabledClients, Notifiers = oldClients, oldNotifiers }()

	EnabledClients = []string{"wechat"}
	Notifiers = map[string][]string{"wechat": {srv1.URL, srv2.URL}}

	TestClientsConnection()

	if got := atomic.LoadInt32(&hits1); got != 1 {
		t.Errorf("第一个 webhook 期望收到 1 次测试请求，实际 %d", got)
	}
	if got := atomic.LoadInt32(&hits2); got != 1 {
		t.Errorf("第二个 webhook 期望收到 1 次测试请求，实际 %d（多 webhook 未全部测试）", got)
	}
}
