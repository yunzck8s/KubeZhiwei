package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func TestKeywordCompiler_MultiStageAndOr(t *testing.T) {
	// [ERROR | Exception(区分大小写)] AND ["connection refused"(phrase)] AND [timeout=[0-9]+(regex)]
	expr := &KeywordExprNode{
		Type: "group",
		Op:   "and",
		Children: []KeywordExprNode{
			{
				Type: "group",
				Op:   "or",
				Children: []KeywordExprNode{
					{Type: "term", Value: "ERROR", MatchMode: MatchContains, CaseSensitive: false},
					{Type: "term", Value: "Exception", MatchMode: MatchContains, CaseSensitive: true},
					{Type: "term", Value: "IgnoredDisabled", MatchMode: MatchContains, Enabled: boolPtr(false)},
				},
			},
			{
				Type:          "term",
				Value:         "connection refused",
				MatchMode:     MatchPhrase,
				CaseSensitive: false,
			},
			{
				Type:          "term",
				Value:         `timeout=[0-9]+`,
				MatchMode:     MatchRegex,
				CaseSensitive: false,
			},
		},
	}
	excludes := []string{"/actuator/prometheus", "kube-probe"}

	logsQL, err := CompileLogsQLFilter(expr, excludes, "", "")
	if err != nil {
		t.Fatalf("CompileLogsQLFilter() error = %v", err)
	}
	// 短语索引 i("connection refused") 应被优化排在正则/OR 组之前，且排除词编译为 NOT (... OR ...)
	wantLogsQL := `i("connection refused") AND (_msg:~"(?i:ERROR)" OR _msg:*"Exception"*) AND _msg:~"(?i:timeout=[0-9]+)" NOT (_msg:~"(?i:/actuator/prometheus)" OR _msg:~"(?i:kube-probe)")`
	if logsQL != wantLogsQL {
		t.Errorf("CompileLogsQLFilter() =\n  %s\nwant:\n  %s", logsQL, wantLogsQL)
	}

	logQL, err := CompileLogQLPipeline(expr, excludes, "", "")
	if err != nil {
		t.Fatalf("CompileLogQLPipeline() error = %v", err)
	}
	wantLogQL := ` |~ "(?:(?i:ERROR)|(?-i:Exception))" |~ "(?i:\\bconnection refused\\b)" |~ "(?i:timeout=[0-9]+)" !~ "(?:(?i:/actuator/prometheus)|(?i:kube-probe))"`
	if logQL != wantLogQL {
		t.Errorf("CompileLogQLPipeline() =\n  %s\nwant:\n  %s", logQL, wantLogQL)
	}
}

func TestKeywordCompiler_CaseScopeIsolationAndPhraseBoundaries(t *testing.T) {
	// 验证同一 OR 子句内：忽略大小写分支不污染区分大小写分支
	clauseNode := KeywordExprNode{
		Type: "group",
		Op:   "or",
		Children: []KeywordExprNode{
			{Type: "term", Value: "warn", MatchMode: MatchPhrase, CaseSensitive: false},
			{Type: "term", Value: " NullPointerException ", MatchMode: MatchContains, CaseSensitive: true},
			{Type: "term", Value: "[FATAL]", MatchMode: MatchPhrase, CaseSensitive: true},
			{Type: "term", Value: "连接超时", MatchMode: MatchPhrase, CaseSensitive: false},
		},
	}
	pipeline, err := CompileLogQLPipeline(&clauseNode, nil, "", "")
	if err != nil {
		t.Fatalf("CompileLogQLPipeline() error = %v", err)
	}
	// 提取 |~ "..." 中的正则串并用 Go RE2 真实匹配验证
	idx := strings.Index(pipeline, `"`)
	rawQuoted := strings.TrimSpace(pipeline[idx:])
	var pattern string
	if err := json.Unmarshal([]byte(rawQuoted), &pattern); err != nil {
		t.Fatalf("unquote regex failed: %v (raw=%s)", err, rawQuoted)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compiled LogQL regex invalid RE2: %v (pattern=%s)", err, pattern)
	}

	cases := []struct {
		line string
		want bool
	}{
		{"2026-11-02 WARN disk full", true},                   // warn 忽略大小写整词命中
		{"2026-11-02 warning disk", false},                    // warn 整词不误命中 warning
		{"caught  NullPointerException  here", true},          // 保留用户显式前后空格且区分大小写命中
		{"caught  nullpointerexception  here", false},         // 区分大小写分支不被前序 (?i:...) 污染
		{"2026-11-02 [FATAL] crash", true},                    // 非词字符边界 [FATAL] 正常命中
		{"2026-11-02 [fatal] crash", false},                   // [FATAL] 区分大小写不误命中 [fatal]
		{"下游数据库发生连接超时异常", true},                           // 中文短语不被 ASCII \b 阻断
	}
	for _, tc := range cases {
		if got := re.MatchString(tc.line); got != tc.want {
			t.Errorf("re.MatchString(%q) = %v, want %v (pattern=%s)", tc.line, got, tc.want, pattern)
		}
	}
}

func TestKeywordCompiler_PrunesAllDisabledAndEmpty(t *testing.T) {
	expr := &KeywordExprNode{
		Type: "group",
		Op:   "and",
		Children: []KeywordExprNode{
			{Type: "term", Value: "ERROR", Enabled: boolPtr(false)},
			{Type: "term", Value: ""},
		},
	}
	logsQL, err := CompileLogsQLFilter(expr, nil, "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if logsQL != "" {
		t.Errorf("expected empty LogsQL when all terms disabled/empty, got %q", logsQL)
	}
	logQL, err := CompileLogQLPipeline(expr, nil, "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if logQL != "" {
		t.Errorf("expected empty LogQL when all terms disabled/empty, got %q", logQL)
	}
}

func TestKeywordCompiler_ValidationErrors(t *testing.T) {
	// 1. 非法正则
	badRegex := &KeywordExprNode{
		Type:      "term",
		Value:     "[unclosed",
		MatchMode: MatchRegex,
	}
	if _, err := CompileLogsQLFilter(badRegex, nil, "", ""); !IsKeywordValidationError(err) {
		t.Errorf("expected KeywordValidationError for invalid regex, got %v", err)
	}

	// 2. CNF 展开超过 32 子句上限：(a1&b1) | (a2&b2) | (a3&b3) | (a4&b4) | (a5&b5) | (a6&b6) => 2^6 = 64 > 32
	orChildren := make([]KeywordExprNode, 0, 6)
	for i := 0; i < 6; i++ {
		orChildren = append(orChildren, KeywordExprNode{
			Type: "group",
			Op:   "and",
			Children: []KeywordExprNode{
				{Type: "term", Value: "a"},
				{Type: "term", Value: "b"},
			},
		})
	}
	explosive := &KeywordExprNode{Type: "group", Op: "or", Children: orChildren}
	if _, err := CompileLogQLPipeline(explosive, nil, "", ""); !IsKeywordValidationError(err) {
		t.Errorf("expected KeywordValidationError for CNF blowup, got %v", err)
	}

	// 3. ParseExcludesParam 支持 JSON 数组与重复参数去重
	ex, err := ParseExcludesParam([]string{`["health","kube-probe"]`, "HEALTH", "actuator"})
	if err != nil {
		t.Fatalf("ParseExcludesParam() error = %v", err)
	}
	if len(ex) != 3 || ex[0] != "health" || ex[1] != "kube-probe" || ex[2] != "actuator" {
		t.Errorf("ParseExcludesParam() = %v, want [health kube-probe actuator]", ex)
	}
}

func TestBuildK8sAppPodNameRegex(t *testing.T) {
	re := regexp.MustCompile(BuildK8sAppPodNameRegex("order"))
	shouldMatch := []string{
		"order",
		"order-0",
		"order-12",
		"order-x2k9p",
		"order-6b7f8d9c4-x2k9p",
		"order-28912345-x2k9p",
	}
	for _, pod := range shouldMatch {
		if !re.MatchString(pod) {
			t.Errorf("expected %q to match app=order pod regex", pod)
		}
	}
	shouldNotMatch := []string{
		"orders",
		"orders-0",
		"order-payment",
		"order-payment-6b7f8d9c4-x2k9p",
		"my-order-6b7f8d9c4-x2k9p",
	}
	for _, pod := range shouldNotMatch {
		if re.MatchString(pod) {
			t.Errorf("expected %q NOT to match app=order pod regex", pod)
		}
	}
}

func TestLokiClient_QueryLogs_AppFallbackByPodPrefix(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		w.Header().Set("Content-Type", "application/json")
		// 第一次按 app="order-svc" 查不到流；第二次回退 pod=~"^order-svc..." 命中标准 Deployment Pod
		if strings.Contains(q, `pod=~`) {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[{"stream":{"namespace":"prod","pod":"order-svc-7d8f9c6b5-k2m4n","container":"app"},"values":[["1720000000123456789","ERROR order timeout"]]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
	}))
	defer srv.Close()

	client, err := NewLokiClient(&config.LokiConfig{
		Endpoint: srv.URL,
		Mode:     "standalone",
		Timeout:  5,
	})
	if err != nil {
		t.Fatalf("NewLokiClient() error = %v", err)
	}

	entries, err := client.QueryLogs(context.Background(), LogQueryParams{
		Namespace: "prod",
		App:       "order-svc",
		KeywordExpr: &KeywordExprNode{
			Type:  "term",
			Value: "timeout",
		},
		Start: time.Unix(1720000000, 0),
		End:   time.Unix(1720000060, 0),
		Limit: 50,
	})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 1 || entries[0].Pod != "order-svc-7d8f9c6b5-k2m4n" {
		t.Fatalf("unexpected entries: %+v (queries=%v)", entries, queries)
	}
	if len(queries) != 2 {
		t.Errorf("expected 2 queries (primary app + pod prefix fallback), got %d: %v", len(queries), queries)
	}
}

func TestKeywordCompiler_FrontendCamelCaseAndOrWireContract(t *testing.T) {
	frontendJSON := `{
		"type": "and",
		"children": [
			{
				"type": "or",
				"children": [
					{"type": "term", "id": "t1", "value": "OutOfMemoryError", "matchMode": "phrase", "caseSensitive": true, "enabled": true},
					{"type": "term", "id": "t2", "value": "timeout=\\d+", "matchMode": "regex", "caseSensitive": false, "enabled": true},
					{"type": "term", "id": "t3", "value": "ignored", "matchMode": "contains", "caseSensitive": false, "enabled": false}
				]
			},
			{"type": "term", "id": "t4", "value": "OrderSvc", "matchMode": "contains", "caseSensitive": true}
		]
	}`

	expr, err := ParseKeywordExprJSON(frontendJSON)
	if err != nil {
		t.Fatalf("ParseKeywordExprJSON(frontendJSON) error = %v", err)
	}
	if expr == nil || expr.Type != "group" || expr.Op != "and" || len(expr.Children) != 2 {
		t.Fatalf("unexpected normalized AST: %+v", expr)
	}

	logsQL, err := CompileLogsQLFilter(expr, []string{"health", "kube-probe"}, "", "")
	if err != nil {
		t.Fatalf("CompileLogsQLFilter() error = %v", err)
	}
	// OutOfMemoryError 必须保留区分大小写短语（不含 i(...)），timeout=\d+ 走忽略大小写正则，OrderSvc 走区分大小写子串
	if !strings.Contains(logsQL, `"OutOfMemoryError"`) || strings.Contains(logsQL, `i("OutOfMemoryError")`) {
		t.Errorf("LogsQL lost phrase/caseSensitive semantics: %s", logsQL)
	}
	if !strings.Contains(logsQL, `_msg:~"(?i:timeout=\\d+)"`) {
		t.Errorf("LogsQL lost case-insensitive regex semantics: %s", logsQL)
	}
	if !strings.Contains(logsQL, `_msg:*"OrderSvc"*`) {
		t.Errorf("LogsQL lost case-sensitive contains semantics: %s", logsQL)
	}

	logQL, err := CompileLogQLPipeline(expr, []string{"health"}, "", "")
	if err != nil {
		t.Fatalf("CompileLogQLPipeline() error = %v", err)
	}
	if !strings.Contains(logQL, `(?-i:\\bOutOfMemoryError\\b)`) || !strings.Contains(logQL, `(?i:timeout=\\d+)`) || !strings.Contains(logQL, `|= "OrderSvc"`) {
		t.Errorf("LogQL lost matchMode/caseSensitive semantics: %s", logQL)
	}

	// 验证前端非法正则在 camelCase matchMode="regex" 下同样被服务端拦截（HTTP 400）
	badFrontendRegex := `{"type":"term","value":"[unclosed","matchMode":"regex","caseSensitive":false}`
	if _, err := ParseKeywordExprJSON(badFrontendRegex); !IsKeywordValidationError(err) {
		t.Errorf("expected KeywordValidationError for camelCase invalid regex, got: %v", err)
	}

	// 验证超长单关键词拦截
	tooLong := strings.Repeat("a", maxKeywordTermLen+1)
	if _, err := NormalizeKeywordExpr(&KeywordExprNode{Type: "term", Value: tooLong}); !IsKeywordValidationError(err) {
		t.Errorf("expected KeywordValidationError for >%d rune term, got: %v", maxKeywordTermLen, err)
	}
}

