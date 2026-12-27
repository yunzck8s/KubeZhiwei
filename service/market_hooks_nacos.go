package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/config"
)

var (
	allowLoopbackForTest = false
	nacosHookReqTimeout  = 10 * time.Second
)

// ExecuteNacosConfigHook 将离线包 nacos/ 下的配置文件幂等导入目标 Nacos 注册/配置中心。
// 支持基于 SSRF 校验的显式服务器列表、集群 Nacos ConfigMap 自动回退、命名空间自动创建、
// skip_existing/overwrite 冲突策略与 YAML 数据库连接参数安全改写（全程脱敏日志）。
func ExecuteNacosConfigHook(
	ctx context.Context,
	client kubernetes.Interface,
	nacosFiles map[string][]byte,
	input MarketNacosHookInput,
	logFn func(string),
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	policy := strings.ToLower(strings.TrimSpace(input.OverwritePolicy))
	if policy == "" {
		policy = HooksOverwritePolicySkipExisting
	}
	if policy != HooksOverwritePolicySkipExisting && policy != HooksOverwritePolicyOverwrite {
		return fmt.Errorf("%w: 非法的 Nacos overwrite_policy %q（仅支持 skip_existing 或 overwrite）", ErrBadRequest, input.OverwritePolicy)
	}

	if len(nacosFiles) == 0 {
		if logFn != nil {
			logFn("Nacos 配置列表为空，跳过配置导入")
		}
		return nil
	}

	cfg, err := resolveNacosHookConfig(ctx, client, input)
	if err != nil {
		return err
	}

	cli := newNacosClient(cfg)
	cli.httpClient = &http.Client{
		Timeout:       nacosHookReqTimeout,
		Transport:     buildNacosHookTransport(allowLoopbackForTest),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	secretsToMask := []string{input.Password, input.DBPassword, cfg.Password}
	maskText := func(s string) string {
		cli.mu.Lock()
		tok := cli.token
		cli.mu.Unlock()
		return RedactSecretValues(s, append(secretsToMask, tok)...)
	}
	safeLog := func(format string, args ...interface{}) {
		if logFn != nil {
			logFn(maskText(fmt.Sprintf(format, args...)))
		}
	}

	targetNS := normalizeNacosNamespace(cfg.Namespace)
	displayNS := firstNonEmpty(targetNS, "public")
	group := firstNonEmptyTrimmed(input.Group, config.DefaultNacosGroup)

	if targetNS != "" {
		if err := ensureNacosNamespaceExists(ctx, cli, targetNS, safeLog); err != nil {
			return fmt.Errorf("创建 Nacos 命名空间 %s 失败: %s", targetNS, maskText(err.Error()))
		}
	}

	fileKeys := make([]string, 0, len(nacosFiles))
	for k := range nacosFiles {
		fileKeys = append(fileKeys, k)
	}
	sort.Strings(fileKeys)

	for _, relName := range fileKeys {
		slashRel := strings.ReplaceAll(strings.TrimSpace(relName), "\\", "/")
		dataID := path.Base(slashRel)
		if dataID == "" || dataID == "." || dataID == "/" {
			continue
		}

		reqCtx, cancel := context.WithTimeout(ctx, nacosHookReqTimeout)
		_, gerr := cli.GetConfigWithNamespace(reqCtx, dataID, group, targetNS)
		cancel()
		switch {
		case gerr == nil:
			if policy != HooksOverwritePolicyOverwrite {
				safeLog("跳过已存在的 Nacos 配置 dataId=%s group=%s namespace=%s", dataID, group, displayNS)
				continue
			}
		case errors.Is(gerr, errNacosConfigNotFound):
			// 配置尚不存在，继续发布
		default:
			return fmt.Errorf("检查 Nacos 配置 %s 是否存在失败: %s", dataID, maskText(gerr.Error()))
		}

		cfgType := detectNacosConfigType(dataID)
		contentBytes := nacosFiles[relName]
		if cfgType == "yaml" && shouldRewriteNacosDBConfig(input) {
			rewritten, rerr := rewriteNacosYAMLDBConfig(contentBytes, input)
			if rerr != nil {
				return fmt.Errorf("改写 Nacos YAML 配置 %s 数据库参数失败: %s", dataID, maskText(rerr.Error()))
			}
			contentBytes = rewritten
		}

		if err := publishNacosConfig(ctx, cli, dataID, group, targetNS, cfgType, string(contentBytes)); err != nil {
			return fmt.Errorf("发布 Nacos 配置 %s 失败: %s", dataID, maskText(err.Error()))
		}
		safeLog("已导入 Nacos 配置 dataId=%s group=%s namespace=%s type=%s", dataID, group, displayNS, cfgType)
	}
	return nil
}

func resolveNacosHookConfig(ctx context.Context, client kubernetes.Interface, input MarketNacosHookInput) (NacosConfig, error) {
	ns := normalizeNacosNamespace(input.Namespace)
	explicit := make([]string, 0, len(input.Servers))
	for _, raw := range input.Servers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if err := validateNacosServerEndpoint(trimmed, allowLoopbackForTest); err != nil {
			return NacosConfig{}, err
		}
		explicit = append(explicit, trimmed)
	}
	if len(explicit) > 0 {
		return NacosConfig{
			Servers:   explicit,
			Namespace: ns,
			Username:  strings.TrimSpace(input.Username),
			Password:  input.Password,
		}, nil
	}

	if !isNilK8sClient(client) {
		cmCtx, cancel := context.WithTimeout(ctx, nacosHookReqTimeout)
		cmCfg, err := loadNacosConfigFromClient(cmCtx, client)
		cancel()
		if err == nil && len(cmCfg.Servers) > 0 {
			return NacosConfig{
				Servers:   appendDeduplicatedServers(cmCfg.Servers, config.DefaultNacosServers()),
				Namespace: ns,
				Username:  firstNonEmptyTrimmed(input.Username, cmCfg.Username, config.DefaultNacosUsername),
				Password:  firstNonEmpty(input.Password, cmCfg.Password),
			}, nil
		}
	}

	return NacosConfig{
		Servers:   config.DefaultNacosServers(),
		Namespace: ns,
		Username:  firstNonEmptyTrimmed(input.Username, config.DefaultNacosUsername),
		Password:  firstNonEmpty(input.Password),
	}, nil
}

func validateNacosServerEndpoint(raw string, allowLoopback bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w: Nacos 服务地址不能为空", ErrBadRequest)
	}
	if strings.ContainsAny(trimmed, " \t\r\n\x00?#@") {
		return fmt.Errorf("%w: 非法的 Nacos 服务地址 %q", ErrBadRequest, raw)
	}
	hostPort := trimmed
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return fmt.Errorf("%w: 解析 Nacos 服务地址失败: %v", ErrBadRequest, err)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("%w: 不支持的 Nacos 地址协议 %q", ErrBadRequest, u.Scheme)
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%w: 非法的 Nacos 服务地址 %q", ErrBadRequest, raw)
		}
		cleanPath := strings.TrimRight(u.Path, "/")
		if cleanPath != "" && !strings.EqualFold(cleanPath, "/nacos") {
			return fmt.Errorf("%w: Nacos 服务地址包含非法路径 %q", ErrBadRequest, u.Path)
		}
		hostPort = u.Host
	}
	return validateRegistryEndpoint(hostPort, allowLoopback)
}

func buildNacosHookTransport(allowLoopback bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(strings.Trim(host, "[]"))
			return validateRegistryDialIP(ip, allowLoopback)
		},
	}
	return &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
}

func doNacosWriteWithAuth(
	ctx context.Context,
	cli *nacosClient,
	method string,
	apiPath string,
	body []byte,
	contentType string,
) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, nacosHookReqTimeout)
	defer cancel()

	if strings.TrimSpace(cli.cfg.Username) == "" {
		return cli.doRaw(reqCtx, method, apiPath, body, contentType, "")
	}
	token, err := cli.getToken(reqCtx)
	if err != nil {
		return nil, err
	}
	respBody, err := cli.doRaw(reqCtx, method, apiPath, body, contentType, token)
	if errors.Is(err, errNacosAuthExpired) {
		if lerr := cli.login(reqCtx); lerr != nil {
			return nil, lerr
		}
		cli.mu.Lock()
		token = cli.token
		cli.mu.Unlock()
		respBody, err = cli.doRaw(reqCtx, method, apiPath, body, contentType, token)
	}
	return respBody, err
}

func ensureNacosNamespaceExists(ctx context.Context, cli *nacosClient, namespace string, safeLog func(string, ...interface{})) error {
	form := url.Values{}
	form.Set("customNamespaceId", namespace)
	form.Set("namespaceName", namespace)
	form.Set("namespaceDesc", "Managed by KubeZhiwei App Market")

	body, err := doNacosWriteWithAuth(
		ctx,
		cli,
		http.MethodPost,
		"/nacos/v1/console/namespaces",
		[]byte(form.Encode()),
		"application/x-www-form-urlencoded",
	)
	if err != nil {
		lowerErr := strings.ToLower(err.Error())
		if strings.Contains(lowerErr, "already exist") || strings.Contains(lowerErr, "namespaceid is exist") || strings.Contains(lowerErr, "already exists") {
			safeLog("Nacos 命名空间 %s 已存在", namespace)
			return nil
		}
		return err
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "false" {
		safeLog("Nacos 命名空间 %s 已存在或无需重复创建", namespace)
		return nil
	}
	safeLog("已确认 Nacos 命名空间 %s 就绪", namespace)
	return nil
}

func publishNacosConfig(ctx context.Context, cli *nacosClient, dataID, group, namespace, cfgType, content string) error {
	form := url.Values{}
	form.Set("dataId", dataID)
	form.Set("group", group)
	form.Set("content", content)
	if cfgType != "" {
		form.Set("type", cfgType)
	}
	if namespace != "" {
		form.Set("tenant", namespace)
	}

	body, err := doNacosWriteWithAuth(
		ctx,
		cli,
		http.MethodPost,
		"/nacos/v1/cs/configs",
		[]byte(form.Encode()),
		"application/x-www-form-urlencoded",
	)
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(string(body)), "false") {
		return fmt.Errorf("Nacos 服务端拒绝保存配置 (dataId=%s, group=%s)", dataID, group)
	}
	return nil
}

func detectNacosConfigType(dataID string) string {
	switch strings.ToLower(path.Ext(dataID)) {
	case ".yaml", ".yml":
		return "yaml"
	case ".properties":
		return "properties"
	default:
		return "text"
	}
}

func shouldRewriteNacosDBConfig(input MarketNacosHookInput) bool {
	return strings.TrimSpace(input.DBHost) != "" || strings.TrimSpace(input.DBName) != ""
}

func rewriteNacosYAMLDBConfig(raw []byte, input MarketNacosHookInput) ([]byte, error) {
	var doc map[string]interface{}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if len(doc) == 0 {
		return raw, nil
	}
	storeMap, ok := doc["store"].(map[string]interface{})
	if !ok {
		return raw, nil
	}
	dbMap, ok := storeMap["db"].(map[string]interface{})
	if !ok {
		return raw, nil
	}

	dbHost := strings.TrimSpace(input.DBHost)
	dbName := strings.TrimSpace(input.DBName)
	dbUser := strings.TrimSpace(input.DBUser)

	curURL, _ := dbMap["url"].(string)
	dbMap["url"] = rewriteJDBCURL(curURL, dbHost, input.DBPort, dbName)
	if dbUser != "" {
		dbMap["user"] = dbUser
	}
	if input.DBPassword != "" {
		dbMap["password"] = input.DBPassword
	}
	return yaml.Marshal(doc)
}

func rewriteJDBCURL(rawURL, dbHost string, dbPort int, dbName string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		hostPort := dbHost
		if hostPort == "" {
			hostPort = "127.0.0.1"
		}
		port := dbPort
		if port <= 0 {
			port = 3306
		}
		hostPort = net.JoinHostPort(hostPort, strconv.Itoa(port))
		if dbName == "" {
			dbName = "seata"
		}
		return fmt.Sprintf("jdbc:mysql://%s/%s?useUnicode=true&rewriteBatchedStatements=true", hostPort, dbName)
	}
	schemeIdx := strings.Index(trimmed, "://")
	if schemeIdx < 0 {
		return trimmed
	}
	prefix := trimmed[:schemeIdx+3]
	rest := trimmed[schemeIdx+3:]

	queryPart := ""
	if qIdx := strings.IndexAny(rest, "?;"); qIdx >= 0 {
		queryPart = rest[qIdx:]
		rest = rest[:qIdx]
	}

	hostPort := rest
	curDB := ""
	if slashIdx := strings.IndexByte(rest, '/'); slashIdx >= 0 {
		hostPort = rest[:slashIdx]
		curDB = rest[slashIdx+1:]
	}

	oldHost, oldPort := splitLooseHostPort(hostPort)
	targetHost := oldHost
	if dbHost != "" {
		targetHost = dbHost
	}
	targetPort := oldPort
	if dbPort > 0 {
		targetPort = strconv.Itoa(dbPort)
	}
	if targetHost != "" {
		if targetPort != "" {
			hostPort = net.JoinHostPort(targetHost, targetPort)
		} else {
			hostPort = targetHost
		}
	}
	if dbName != "" {
		curDB = dbName
	}

	out := prefix + hostPort
	if curDB != "" {
		out += "/" + curDB
	}
	return out + queryPart
}

func splitLooseHostPort(hostPort string) (host string, port string) {
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		return strings.Trim(h, "[]"), p
	}
	return strings.Trim(hostPort, "[]"), ""
}
