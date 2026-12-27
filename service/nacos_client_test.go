package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestBuildNacosRequestURL(t *testing.T) {
	tests := []struct {
		name   string
		server string
		path   string
		token  string
		want   string
	}{
		{
			name:   "bare host port",
			server: "nacos-hs.middle.svc.cluster.local:8848",
			path:   "/nacos/v1/cs/configs?dataId=a&group=DEFAULT_GROUP",
			token:  "",
			want:   "http://nacos-hs.middle.svc.cluster.local:8848/nacos/v1/cs/configs?dataId=a&group=DEFAULT_GROUP",
		},
		{
			name:   "http scheme with trailing slash",
			server: "http://127.0.0.1:8848/",
			path:   "/nacos/v1/auth/login",
			token:  "",
			want:   "http://127.0.0.1:8848/nacos/v1/auth/login",
		},
		{
			name:   "https scheme with nacos suffix and slash",
			server: "https://nacos.example.com/nacos/",
			path:   "/nacos/v1/cs/configs?dataId=a",
			token:  "tok+1",
			want:   "https://nacos.example.com/nacos/v1/cs/configs?dataId=a&accessToken=tok%2B1",
		},
		{
			name:   "bare host with nacos suffix",
			server: " 127.0.0.1:8848/nacos ",
			path:   "/nacos/v1/ns/service/list",
			token:  "abc",
			want:   "http://127.0.0.1:8848/nacos/v1/ns/service/list?accessToken=abc",
		},
		{
			name:   "hostname literally nacos without path",
			server: "http://nacos",
			path:   "/nacos/v1/cs/configs",
			token:  "",
			want:   "http://nacos/nacos/v1/cs/configs",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildNacosRequestURL(tc.server, tc.path, tc.token); got != tc.want {
				t.Fatalf("buildNacosRequestURL(%q, %q, %q) = %q, want %q", tc.server, tc.path, tc.token, got, tc.want)
			}
		})
	}
}

func TestNacosClientGetConfigWithNamespaceTenantHandling(t *testing.T) {
	type capturedReq struct {
		hasTenant bool
		tenant    string
		group     string
		dataID    string
	}
	var got capturedReq

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "tok-1"})
		case "/nacos/v1/cs/configs":
			q := r.URL.Query()
			_, hasTenant := q["tenant"]
			got = capturedReq{
				hasTenant: hasTenant,
				tenant:    q.Get("tenant"),
				group:     q.Get("group"),
				dataID:    q.Get("dataId"),
			}
			_, _ = w.Write([]byte("app:\n  feature:\n    enabled: false\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tests := []struct {
		name         string
		cfgNamespace string
		argNamespace string
		argGroup     string
		wantTenant   bool
		wantTenantID string
		wantGroup    string
	}{
		{
			name:         "empty namespace omits tenant and defaults group",
			cfgNamespace: "",
			argNamespace: "",
			argGroup:     "",
			wantTenant:   false,
			wantGroup:    "DEFAULT_GROUP",
		},
		{
			name:         "public namespace omits tenant",
			cfgNamespace: "",
			argNamespace: "public",
			argGroup:     "DEFAULT_GROUP",
			wantTenant:   false,
			wantGroup:    "DEFAULT_GROUP",
		},
		{
			name:         "case-insensitive PUBLIC omits tenant",
			cfgNamespace: "PUBLIC",
			argNamespace: "",
			argGroup:     "DEFAULT_GROUP",
			wantTenant:   false,
			wantGroup:    "DEFAULT_GROUP",
		},
		{
			name:         "custom arg namespace sends tenant",
			cfgNamespace: "public",
			argNamespace: "prod-tenant-id",
			argGroup:     "CUSTOM",
			wantTenant:   true,
			wantTenantID: "prod-tenant-id",
			wantGroup:    "CUSTOM",
		},
		{
			name:         "falls back to config namespace when arg empty",
			cfgNamespace: "cfg-tenant",
			argNamespace: "",
			argGroup:     "",
			wantTenant:   true,
			wantTenantID: "cfg-tenant",
			wantGroup:    "DEFAULT_GROUP",
		},
		{
			name:         "explicit public overrides config namespace",
			cfgNamespace: "cfg-tenant",
			argNamespace: " public ",
			argGroup:     "DEFAULT_GROUP",
			wantTenant:   false,
			wantGroup:    "DEFAULT_GROUP",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cli := newNacosClient(NacosConfig{
				Servers:   []string{srv.URL},
				Username:  "nacos",
				Password:  "NacosExample2024*-+",
				Namespace: tc.cfgNamespace,
			})
			raw, err := cli.GetConfigWithNamespace(context.Background(), "app-prod.yaml", tc.argGroup, tc.argNamespace)
			if err != nil {
				t.Fatalf("GetConfigWithNamespace 失败: %v", err)
			}
			if !strings.Contains(raw, "enabled: false") {
				t.Fatalf("返回配置文本不符: %q", raw)
			}
			if got.hasTenant != tc.wantTenant || got.tenant != tc.wantTenantID {
				t.Fatalf("tenant 参数不符: got (has=%v, val=%q), want (has=%v, val=%q)", got.hasTenant, got.tenant, tc.wantTenant, tc.wantTenantID)
			}
			if got.group != tc.wantGroup || got.dataID != "app-prod.yaml" {
				t.Fatalf("group/dataId 不符: %+v", got)
			}
		})
	}

	// 验证 GetConfig 委托给 GetConfigWithNamespace(..., "")
	cli := newNacosClient(NacosConfig{
		Servers:   []string{srv.URL},
		Username:  "nacos",
		Password:  "pwd",
		Namespace: "delegated-ns",
	})
	if _, err := cli.GetConfig(context.Background(), "app.yaml", ""); err != nil {
		t.Fatalf("GetConfig 失败: %v", err)
	}
	if !got.hasTenant || got.tenant != "delegated-ns" || got.group != "DEFAULT_GROUP" {
		t.Fatalf("GetConfig 应复用 config.Namespace 并默认 group, got %+v", got)
	}
}

func TestNacosClient404ReturnsNotFoundWithoutFailover(t *testing.T) {
	var srv1Hits, srv2Hits int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&srv1Hits, 1)
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "tok-1"})
		case "/nacos/v1/cs/configs":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("config data not exist"))
		}
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&srv2Hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv2.Close()

	cli := newNacosClient(NacosConfig{
		Servers:  []string{srv1.URL, srv2.URL},
		Username: "nacos",
		Password: "pwd",
	})
	_, err := cli.GetConfigWithNamespace(context.Background(), "missing.yaml", "DEFAULT_GROUP", "public")
	if !errors.Is(err, errNacosConfigNotFound) {
		t.Fatalf("404 应包装 errNacosConfigNotFound, got: %v", err)
	}
	if atomic.LoadInt32(&srv2Hits) != 0 {
		t.Fatalf("404 不应故障转移到后续节点, srv2Hits=%d", atomic.LoadInt32(&srv2Hits))
	}
	if atomic.LoadInt32(&srv1Hits) != 2 {
		t.Fatalf("srv1 应收到 login + getConfig 两次请求, got=%d", atomic.LoadInt32(&srv1Hits))
	}
}

func TestNacosClientLoginFailoverPreservesFormBodyWithPlusSign(t *testing.T) {
	var srv1LoginHits int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nacos/v1/auth/login" {
			atomic.AddInt32(&srv1LoginHits, 1)
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("node1 down"))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv1.Close()

	var srv2RawBody string
	var srv2ParsedUser, srv2ParsedPass string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			raw, _ := io.ReadAll(r.Body)
			srv2RawBody = string(raw)
			vals, err := url.ParseQuery(srv2RawBody)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			srv2ParsedUser = vals.Get("username")
			srv2ParsedPass = vals.Get("password")
			_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "tok-node2"})
		case "/nacos/v1/cs/configs":
			if r.URL.Query().Get("accessToken") != "tok-node2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("ok-from-node2"))
		}
	}))
	defer srv2.Close()

	cli := newNacosClient(NacosConfig{
		Servers:  []string{srv1.URL, srv2.URL},
		Username: "nacos",
		Password: "NacosExample2024*-+",
	})
	got, err := cli.GetConfigWithNamespace(context.Background(), "app-prod.yaml", "DEFAULT_GROUP", "public")
	if err != nil {
		t.Fatalf("多节点故障转移后 GetConfig 应成功: %v", err)
	}
	if got != "ok-from-node2" {
		t.Fatalf("返回内容不符: %q", got)
	}
	if atomic.LoadInt32(&srv1LoginHits) != 1 {
		t.Fatalf("srv1 应尝试登录 1 次, got=%d", atomic.LoadInt32(&srv1LoginHits))
	}
	if strings.Contains(srv2RawBody, "+") || !strings.Contains(srv2RawBody, "%2B") {
		t.Fatalf("node2 应收到完整且正确 URL 编码的 POST 表单体（+ 编码为 %%2B）, got=%q", srv2RawBody)
	}
	if srv2ParsedUser != "nacos" || srv2ParsedPass != "NacosExample2024*-+" {
		t.Fatalf("node2 解析出的凭据不符: user=%q pass=%q", srv2ParsedUser, srv2ParsedPass)
	}
}

func TestNacosClientReloginOn401And403AndUnauthWhenUsernameEmpty(t *testing.T) {
	for _, expireStatus := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("relogin_on_%d", expireStatus), func(t *testing.T) {
			var loginCount int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/nacos/v1/auth/login":
					n := atomic.AddInt32(&loginCount, 1)
					_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": fmt.Sprintf("tok-%d", n)})
				case "/nacos/v1/cs/configs":
					if r.URL.Query().Get("accessToken") == "tok-1" {
						w.WriteHeader(expireStatus)
						_, _ = w.Write([]byte("expired"))
						return
					}
					_, _ = w.Write([]byte("fresh-content"))
				}
			}))
			defer srv.Close()

			cli := newNacosClient(NacosConfig{
				Servers:  []string{srv.URL},
				Username: "nacos",
				Password: "pwd",
			})
			if err := cli.login(context.Background()); err != nil {
				t.Fatalf("初始登录失败: %v", err)
			}
			got, err := cli.GetConfigWithNamespace(context.Background(), "app.yaml", "", "")
			if err != nil {
				t.Fatalf("%d 后应重登并重试成功: %v", expireStatus, err)
			}
			if got != "fresh-content" {
				t.Fatalf("内容不符: %q", got)
			}
			if atomic.LoadInt32(&loginCount) != 2 {
				t.Fatalf("应重新登录一次, loginCount=%d", atomic.LoadInt32(&loginCount))
			}

			// 持续返回 401/403 时错误消息保留状态码并包装 errNacosAuthExpired
			alwaysExpired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/nacos/v1/auth/login" {
					_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "bad-tok"})
					return
				}
				w.WriteHeader(expireStatus)
				_, _ = w.Write([]byte("still expired"))
			}))
			defer alwaysExpired.Close()

			cli2 := newNacosClient(NacosConfig{
				Servers:  []string{alwaysExpired.URL},
				Username: "nacos",
				Password: "pwd",
			})
			_, err = cli2.GetConfigWithNamespace(context.Background(), "app.yaml", "", "")
			if !errors.Is(err, errNacosAuthExpired) || !strings.Contains(err.Error(), fmt.Sprintf("(%d)", expireStatus)) {
				t.Fatalf("持续 %d 应返回包含状态码且包装 errNacosAuthExpired 的错误, got: %v", expireStatus, err)
			}
		})
	}

	t.Run("empty_username_skips_login", func(t *testing.T) {
		var loginHits int32
		var sawAccessToken bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/nacos/v1/auth/login" {
				atomic.AddInt32(&loginHits, 1)
			}
			if _, ok := r.URL.Query()["accessToken"]; ok {
				sawAccessToken = true
			}
			_, _ = w.Write([]byte("unauth-ok"))
		}))
		defer srv.Close()

		cli := newNacosClient(NacosConfig{
			Servers:  []string{srv.URL},
			Username: "   ",
		})
		got, err := cli.GetConfigWithNamespace(context.Background(), "app.yaml", "", "")
		if err != nil {
			t.Fatalf("无用户名模式请求失败: %v", err)
		}
		if got != "unauth-ok" {
			t.Fatalf("内容不符: %q", got)
		}
		if atomic.LoadInt32(&loginHits) != 0 || sawAccessToken {
			t.Fatalf("空用户名不应发起登录或携带 accessToken: loginHits=%d sawToken=%v", loginHits, sawAccessToken)
		}
	})
}

func TestGetNacosClientCacheAndLoadFromClient(t *testing.T) {
	nacosCliMu.Lock()
	origClients := nacosClients
	nacosClients = make(map[string]*nacosClient)
	nacosCliMu.Unlock()
	defer func() {
		nacosCliMu.Lock()
		nacosClients = origClients
		nacosCliMu.Unlock()
	}()

	cEmpty := getNacosClient(NacosConfig{Servers: []string{" 10.0.0.1:8848 "}, Username: " nacos ", Password: "p", Namespace: ""})
	cPublic := getNacosClient(NacosConfig{Servers: []string{"10.0.0.1:8848"}, Username: "nacos", Password: "p", Namespace: " PUBLIC "})
	if cEmpty != cPublic {
		t.Fatal(`空命名空间与 "public" 应归一化为同一个缓存客户端`)
	}

	cCustom := getNacosClient(NacosConfig{Servers: []string{"10.0.0.1:8848"}, Username: "nacos", Password: "p", Namespace: "prod"})
	if cCustom == cEmpty {
		t.Fatal("不同命名空间不应复用同一个缓存客户端")
	}

	t.Setenv("KUBEA_NACOS_CONFIGMAP_NAMESPACE", "")
	t.Setenv("KUBEA_NACOS_CONFIGMAP_NAME", "")
	nacosCMNamespace, nacosCMName := nacosConfigMapRef()
	if nacosCMNamespace != "default" || nacosCMName != "nacos-config" {
		t.Fatalf("默认 Nacos ConfigMap 位置应为 default/nacos-config, got %s/%s", nacosCMNamespace, nacosCMName)
	}
	fakeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      nacosCMName,
			Namespace: nacosCMNamespace,
		},
		Data: map[string]string{
			nacosCMURLKey:  " 10.1.0.1:8848 , 10.1.0.2:8848 ",
			nacosCMUserKey: " nacos ",
			nacosCMPassKey: "NacosExample2024*-+",
		},
	})
	cfg, err := loadNacosConfigFromClient(context.Background(), fakeClient)
	if err != nil {
		t.Fatalf("loadNacosConfigFromClient 失败: %v", err)
	}
	if !reflect.DeepEqual(cfg.Servers, []string{"10.1.0.1:8848", "10.1.0.2:8848"}) ||
		cfg.Username != "nacos" || cfg.Password != "NacosExample2024*-+" {
		t.Fatalf("从 nacos-config 读取的 NacosConfig 不符: %+v", cfg)
	}

	var typedNil *kubernetes.Clientset
	if _, err := loadNacosConfigFromClient(context.Background(), typedNil); err == nil {
		t.Fatal("typed-nil kubernetes.Interface 应返回错误而非 panic")
	}
}
