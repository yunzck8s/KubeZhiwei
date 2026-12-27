package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	errNacosConfigNotFound = errors.New("nacos config not found")
	errNacosAuthExpired    = errors.New("nacos auth expired")
)

// nacosClient Nacos Open API 最小封装：登录 token 进程内缓存 + 服务/实例列表/配置中心查询。
// 不引入 Nacos SDK，仅用 net/http（与优雅上下线调用风格一致）。
type nacosClient struct {
	cfg        NacosConfig
	httpClient *http.Client
	mu         sync.Mutex
	token      string
	tokenExpAt time.Time
}

// NacosConfig Nacos 接入配置（来源：目标集群中的 Nacos ConfigMap）
type NacosConfig struct {
	Servers   []string // host:port 或 URL 列表，请求时顺序尝试，第一个可用即可
	Username  string
	Password  string
	Namespace string
}

// NacosInstance 实例列表中关注的字段（其余忽略）
type NacosInstance struct {
	IP      string `json:"ip"`
	Healthy bool   `json:"healthy"`
	Enabled bool   `json:"enabled"`
}

// nacos 单请求超时
const nacosReqTimeout = 2 * time.Second

// token TTL 8h，缓存 7h 留余量
const nacosTokenCacheTTL = 7 * time.Hour

func newNacosClient(cfg NacosConfig) *nacosClient {
	return &nacosClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: nacosReqTimeout},
	}
}

// buildNacosRequestURL 规范化 Nacos 节点地址并拼接请求路径与可选 accessToken 参数
func buildNacosRequestURL(server, path, token string) string {
	base := strings.TrimSpace(server)
	lower := strings.ToLower(base)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		base = "http://" + base
	}
	base = strings.TrimRight(base, "/")

	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasPrefix(path, "/nacos/") || path == "/nacos" {
		if schemeIdx := strings.Index(base, "://"); schemeIdx >= 0 {
			rest := base[schemeIdx+3:]
			if strings.Contains(rest, "/") && strings.HasSuffix(strings.ToLower(base), "/nacos") {
				base = strings.TrimRight(base[:len(base)-len("/nacos")], "/")
			}
		}
	}

	reqURL := base + path
	if token != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		reqURL += sep + "accessToken=" + url.QueryEscape(token)
	}
	return reqURL
}

// login 登录获取 accessToken
func (c *nacosClient) login(ctx context.Context) error {
	form := url.Values{}
	form.Set("username", c.cfg.Username)
	form.Set("password", c.cfg.Password)
	body, err := c.doRaw(ctx, http.MethodPost, "/nacos/v1/auth/login", []byte(form.Encode()),
		"application/x-www-form-urlencoded", "")
	if err != nil {
		return err
	}
	var resp struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.AccessToken == "" {
		return fmt.Errorf("Nacos登录响应解析失败: %v, body=%s", err, string(body))
	}
	c.mu.Lock()
	c.token = resp.AccessToken
	c.tokenExpAt = time.Now().Add(nacosTokenCacheTTL)
	c.mu.Unlock()
	return nil
}

// getToken 取缓存 token，过期则重新登录
func (c *nacosClient) getToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	token, valid := c.token, time.Now().Before(c.tokenExpAt)
	c.mu.Unlock()
	if valid && token != "" {
		return token, nil
	}
	if err := c.login(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token, nil
}

// doRaw 向首个可用 server 发起请求，全部失败返回最后一次错误
func (c *nacosClient) doRaw(ctx context.Context, method, path string, bodyBytes []byte, contentType, token string) ([]byte, error) {
	if len(c.cfg.Servers) == 0 {
		return nil, fmt.Errorf("所有Nacos节点不可用: 未配置服务器地址")
	}
	var lastErr error
	for _, server := range c.cfg.Servers {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, fmt.Errorf("所有Nacos节点不可用: %v", lastErr)
			}
			return nil, err
		}
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		reqURL := buildNacosRequestURL(server, path, token)
		var bodyReader io.Reader
		if bodyBytes != nil {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
		if err != nil {
			return nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		respBody, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode == http.StatusForbidden && token != "") {
			// token 失效：清缓存后由调用方重试，不重试其他 server（凭证错误同理）
			c.mu.Lock()
			c.token = ""
			c.tokenExpAt = time.Time{}
			c.mu.Unlock()
			return nil, fmt.Errorf("%w: Nacos认证失败(%d): %s", errNacosAuthExpired, resp.StatusCode, string(respBody))
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: server=%s, body=%s", errNacosConfigNotFound, server, string(respBody))
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("Nacos返回错误: server=%s, status=%d, body=%s", server, resp.StatusCode, string(respBody))
			continue
		}
		return respBody, nil
	}
	if lastErr == nil {
		return nil, fmt.Errorf("所有Nacos节点不可用: 未配置有效服务器地址")
	}
	return nil, fmt.Errorf("所有Nacos节点不可用: %v", lastErr)
}

// doWithAuth 带 token 请求，401/403 时强制重登并重试一次；未配置用户名时直接发无鉴权请求
func (c *nacosClient) doWithAuth(ctx context.Context, path string) ([]byte, error) {
	if strings.TrimSpace(c.cfg.Username) == "" {
		return c.doRaw(ctx, http.MethodGet, path, nil, "", "")
	}
	token, err := c.getToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("Nacos登录失败: %v", err)
	}
	body, err := c.doRaw(ctx, http.MethodGet, path, nil, "", token)
	if errors.Is(err, errNacosAuthExpired) {
		if err := c.login(ctx); err != nil {
			return nil, fmt.Errorf("Nacos重新登录失败: %v", err)
		}
		c.mu.Lock()
		token = c.token
		c.mu.Unlock()
		body, err = c.doRaw(ctx, http.MethodGet, path, nil, "", token)
	}
	return body, err
}

// ListServices 获取全部服务名（public namespace，DEFAULT_GROUP）
func (c *nacosClient) ListServices(ctx context.Context) ([]string, error) {
	body, err := c.doWithAuth(ctx, "/nacos/v1/ns/service/list?pageNo=1&pageSize=500")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Doms []string `json:"doms"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("服务列表解析失败: %v, body=%s", err, string(body))
	}
	return resp.Doms, nil
}

// ListInstances 获取指定服务的实例列表
func (c *nacosClient) ListInstances(ctx context.Context, serviceName string) ([]NacosInstance, error) {
	body, err := c.doWithAuth(ctx, "/nacos/v1/ns/instance/list?serviceName="+url.QueryEscape(serviceName))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Hosts []NacosInstance `json:"hosts"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("实例列表解析失败: service=%s, %v, body=%s", serviceName, err, string(body))
	}
	return resp.Hosts, nil
}

// NacosConfigItem Nacos 配置中心条目摘要
type NacosConfigItem struct {
	DataID  string `json:"dataId"`
	Group   string `json:"group"`
	Content string `json:"content"`
}

// SearchConfigs 在 Nacos 配置中心按 dataId 通配符模糊搜索配置（例如 *gateway* 或 *route*）
func (c *nacosClient) SearchConfigs(ctx context.Context, dataIDPattern string) ([]NacosConfigItem, error) {
	q := fmt.Sprintf("/nacos/v1/cs/configs?search=blur&dataId=%s&group=*&pageNo=1&pageSize=50", url.QueryEscape(dataIDPattern))
	body, err := c.doWithAuth(ctx, q)
	if err != nil {
		return nil, err
	}
	var resp struct {
		PageItems []NacosConfigItem `json:"pageItems"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("Nacos配置检索解析失败: %v", err)
	}
	for i := range resp.PageItems {
		if strings.TrimSpace(resp.PageItems[i].Content) == "" && resp.PageItems[i].DataID != "" {
			if raw, err := c.GetConfig(ctx, resp.PageItems[i].DataID, resp.PageItems[i].Group); err == nil {
				resp.PageItems[i].Content = raw
			}
		}
	}
	return resp.PageItems, nil
}

// GetConfigWithNamespace 获取指定命名空间、dataId 与 group 的完整配置文本；public 或空命名空间省略 tenant 参数
func (c *nacosClient) GetConfigWithNamespace(ctx context.Context, dataID, group, namespace string) (string, error) {
	group = strings.TrimSpace(group)
	if group == "" {
		group = "DEFAULT_GROUP"
	}
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		ns = strings.TrimSpace(c.cfg.Namespace)
	}
	q := fmt.Sprintf("/nacos/v1/cs/configs?dataId=%s&group=%s", url.QueryEscape(dataID), url.QueryEscape(group))
	if ns != "" && !strings.EqualFold(ns, "public") {
		q += "&tenant=" + url.QueryEscape(ns)
	}
	body, err := c.doWithAuth(ctx, q)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// GetConfig 获取指定 dataId 与 group 的完整配置文本
func (c *nacosClient) GetConfig(ctx context.Context, dataID, group string) (string, error) {
	return c.GetConfigWithNamespace(ctx, dataID, group, "")
}
