package service

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestParseUnifiedLogDSL_SourcesAliasesAndFilters(t *testing.T) {
	q := `source:k8s level:warning app:order node:worker-1 namespace:prod pod:order-0 container:app stream:stderr trace_id:4bf92f3577b34da6 @http.status:500 -@env:dev -pod:canary NOT container:init`
	parsed, err := ParseUnifiedLogDSL(q, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if !parsed.IncludesKubernetes() || parsed.IncludesMiddleware() {
		t.Fatalf("sources mismatch: k8s=%v mw=%v", parsed.IncludesKubernetes(), parsed.IncludesMiddleware())
	}
	if got := parsed.Facets["status"]; len(got) != 1 || got[0] != LogStatusWarn {
		t.Fatalf("status = %v, want [warn]", got)
	}
	if got := parsed.Facets["service"]; len(got) != 1 || got[0] != "order" {
		t.Fatalf("service = %v, want [order]", got)
	}
	if got := parsed.Facets["host"]; len(got) != 1 || got[0] != "worker-1" {
		t.Fatalf("host = %v, want [worker-1]", got)
	}
	if got := parsed.Facets["ns"]; len(got) != 1 || got[0] != "prod" {
		t.Fatalf("ns = %v, want [prod]", got)
	}
	if got := parsed.Attrs["http.status"]; len(got) != 1 || got[0] != "500" {
		t.Fatalf("Attrs[http.status] = %v, want [500]", got)
	}
	if got := parsed.ExcludedAttrs["env"]; len(got) != 1 || got[0] != "dev" {
		t.Fatalf("ExcludedAttrs[env] = %v, want [dev]", got)
	}
	if got := parsed.ExcludedFacets["pod"]; len(got) != 1 || got[0] != "canary" {
		t.Fatalf("ExcludedFacets[pod] = %v, want [canary]", got)
	}
	if got := parsed.ExcludedFacets["container"]; len(got) != 1 || got[0] != "init" {
		t.Fatalf("ExcludedFacets[container] = %v, want [init]", got)
	}
}

func TestParseUnifiedLogDSL_SourceInferenceAndMultiValOr(t *testing.T) {
	// ns: 隐含排除 middleware
	pK8s, err := ParseUnifiedLogDSL(`ns:(prod OR staging) service:("order svc" OR payment)`, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if !pK8s.IncludesKubernetes() || pK8s.IncludesMiddleware() {
		t.Fatalf("ns should restrict to k8s: k8s=%v mw=%v", pK8s.IncludesKubernetes(), pK8s.IncludesMiddleware())
	}
	if len(pK8s.Facets["ns"]) != 2 || len(pK8s.Facets["service"]) != 2 {
		t.Fatalf("unexpected multi-val facets: %+v", pK8s.Facets)
	}

	// log_type / file 隐含排除 kubernetes；本版本没有其他日志来源，结果为空
	pMW, err := ParseUnifiedLogDSL(`mw_app:mysql log_type:slow file:/var/log/mysql/slow.log`, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if pMW.IncludesKubernetes() || pMW.IncludesMiddleware() {
		t.Fatalf("log_type/file should match no source: k8s=%v mw=%v", pMW.IncludesKubernetes(), pMW.IncludesMiddleware())
	}
	if got, err := pMW.BuildUnifiedVLogLogsQL(); err != nil || got != `service_type:="__kubea_never_match__"` {
		t.Fatalf("log_type/file BuildUnifiedVLogLogsQL() = %q, err=%v", got, err)
	}

	// -source:middleware 仅查 K8s
	pNegMW, err := ParseUnifiedLogDSL(`-source:mw timeout`, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if !pNegMW.IncludesKubernetes() || pNegMW.IncludesMiddleware() {
		t.Fatalf("-source:mw mismatch: k8s=%v mw=%v", pNegMW.IncludesKubernetes(), pNegMW.IncludesMiddleware())
	}

	// 同字段 OR + 显式 AND 连接
	pOr, err := ParseUnifiedLogDSL(`(status:error OR status:warn) AND (timeout OR "connection refused") AND -healthcheck NOT /debug_[0-9]+/i`, nil, []string{"kube-probe"})
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if len(pOr.Facets["status"]) != 2 || len(pOr.Excludes) != 2 || len(pOr.ExcludedRegexes) != 1 {
		t.Fatalf("unexpected parsed OR query: facets=%+v excludes=%v exRe=%v", pOr.Facets, pOr.Excludes, pOr.ExcludedRegexes)
	}
}

func TestParseUnifiedLogDSL_ColonsInFreeTextAndDeMorganNot(t *testing.T) {
	parsed, err := ParseUnifiedLogDSL(`http://localhost:8080/api 10:30:00 "service: unavailable" NOT (healthcheck OR actuator)`, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	if len(parsed.Facets) != 0 {
		t.Fatalf("free text colons misparsed as facets: %+v", parsed.Facets)
	}
	if len(parsed.Excludes) != 2 || parsed.Excludes[0] != "healthcheck" || parsed.Excludes[1] != "actuator" {
		t.Fatalf("De Morgan NOT(a OR b) excludes = %v, want [healthcheck actuator]", parsed.Excludes)
	}
	if parsed.KeywordExpr == nil || parsed.KeywordExpr.Type != "group" || parsed.KeywordExpr.Op != "and" || len(parsed.KeywordExpr.Children) != 3 {
		t.Fatalf("unexpected KeywordExpr: %+v", parsed.KeywordExpr)
	}
}

func TestParseUnifiedLogDSL_ValidationErrors(t *testing.T) {
	badInputs := []string{
		`"unclosed quote`,
		`ns:"prod`,
		`(timeout OR panic`,
		`timeout)`,
		`()`,
		`ns:()`,
		`/[unclosed/`,
		`/foo/z`,
		`ns:prod OR pod:web-0`,
		`status:error OR timeout`,
		`AND timeout`,
		`timeout OR`,
		strings.Repeat("a", maxKeywordTermLen+1),
	}
	for _, q := range badInputs {
		if _, err := ParseUnifiedLogDSL(q, nil, nil); !IsKeywordValidationError(err) {
			t.Errorf("ParseUnifiedLogDSL(%q) error = %v, want KeywordValidationError", q, err)
		}
	}
}

func TestUnifiedDSL_Compilers(t *testing.T) {
	// 1. 空查询双引擎输出
	empty, err := ParseUnifiedLogDSL("", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := empty.BuildUnifiedVLogLogsQL(); err != nil || got != `NOT service_type:="middleware-binary"` {
		t.Fatalf("empty BuildUnifiedVLogLogsQL() = %q, err=%v", got, err)
	}
	if got, err := empty.BuildK8sLogQL(); err != nil || got != `{namespace=~".+"}` {
		t.Fatalf("empty BuildK8sLogQL() = %q, err=%v", got, err)
	}

	// 2. service + status + @attr + regex 编译
	q, err := ParseUnifiedLogDSL(`service:mysql status:error @http.status:500 (/timeout=\d+/i OR "connection refused") -healthcheck`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	unifiedLogsQL, err := q.BuildUnifiedVLogLogsQL()
	if err != nil {
		t.Fatalf("BuildUnifiedVLogLogsQL() error = %v", err)
	}
	if strings.Contains(unifiedLogsQL, `app:="mysql" AND`) ||
		!strings.Contains(unifiedLogsQL, `kubernetes.pod_labels.app:="mysql"`) ||
		!strings.Contains(unifiedLogsQL, `"http.status":="500"`) ||
		!strings.Contains(unifiedLogsQL, `i("connection refused")`) ||
		!strings.Contains(unifiedLogsQL, `NOT _msg:~"(?i:healthcheck)"`) {
		t.Fatalf("unexpected BuildUnifiedVLogLogsQL() = %s", unifiedLogsQL)
	}

	// 3. 中间件专属 LogsQL
	mwParsed, err := ParseUnifiedLogDSL(`source:mw service:redis host:master1 instance:redis-6379 log_type:server "OOM"`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mwQL, err := mwParsed.BuildMiddlewareLogsQL()
	if err != nil {
		t.Fatalf("BuildMiddlewareLogsQL() error = %v", err)
	}
	if !strings.HasPrefix(mwQL, `{service_type="middleware-binary",app="redis",host="master1",instance="redis-6379",log_type="server"}`) {
		t.Fatalf("unexpected BuildMiddlewareLogsQL() = %s", mwQL)
	}

	// 4. K8s LogQL 编译（非空 selector + 行过滤在前、标签过滤在后）
	k8sParsed, err := ParseUnifiedLogDSL(`ns:(prod OR staging) -pod:canary service:order status:error @env:prod "OutOfMemoryError"`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	logQL, err := k8sParsed.BuildK8sLogQL()
	if err != nil {
		t.Fatalf("BuildK8sLogQL() error = %v", err)
	}
	if !strings.HasPrefix(logQL, `{namespace=~"^(?:prod|staging)$",pod!="canary"}`) {
		t.Fatalf("unexpected LogQL selector: %s", logQL)
	}
	if !strings.Contains(logQL, `|~ "(?i:\\bOutOfMemoryError\\b)"`) || !strings.Contains(logQL, ` | (app="order"`) {
		t.Fatalf("unexpected LogQL pipeline ordering: %s", logQL)
	}
	// 验证生成的正则片段均为合法 RE2
	if _, err := regexp.Compile(buildAttrRegex("http.status", "500")); err != nil {
		t.Fatalf("buildAttrRegex invalid RE2: %v", err)
	}
	if _, err := regexp.Compile(buildLogQLStatusRegex(LogStatusError)); err != nil {
		t.Fatalf("buildLogQLStatusRegex invalid RE2: %v", err)
	}
}

func TestBuildK8sLogsQL_PreservesSharedFiltersAndKeywordExpr(t *testing.T) {
	extraExpr := &KeywordExprNode{
		Type: "term", Value: "OutOfMemoryError", MatchMode: MatchContains,
	}
	q, err := ParseUnifiedLogDSL(
		`ns:prod pod:order-0 status:error trace_id:4bf92f3577b34da6 @http.status:500 "connection reset" -healthcheck`,
		extraExpr,
		[]string{"kube-probe"},
	)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	got, err := q.BuildK8sLogsQL()
	if err != nil {
		t.Fatalf("BuildK8sLogsQL() error = %v", err)
	}
	for _, want := range []string{
		`{kubernetes.pod_namespace="prod",kubernetes.pod_name="order-0"}`,
		logsQLStatusFilters[LogStatusError],
		`trace_id:="4bf92f3577b34da6"`,
		`"http.status":="500"`,
		`i("connection reset")`,
		`_msg:~"(?i:OutOfMemoryError)"`,
		`NOT (_msg:~"(?i:healthcheck)" OR _msg:~"(?i:kube-probe)")`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("BuildK8sLogsQL() missing %q in %s", want, got)
		}
	}

	// 非法 KeywordExpr 应返回错误与空字符串
	bad := &UnifiedParsedQuery{
		Facets:      map[string][]string{"ns": {"prod"}},
		KeywordExpr: &KeywordExprNode{Type: "term", Value: "[unclosed", MatchMode: MatchRegex},
	}
	if out, err := bad.BuildK8sLogsQL(); err == nil || out != "" {
		t.Fatalf("expected error and empty query for invalid KeywordExpr, got out=%q err=%v", out, err)
	}
}

func TestBuildUnifiedVLogLogsQL_MultiServiceOrPrecedence(t *testing.T) {
	parsed, err := ParseUnifiedLogDSL(`service:(svc-a OR svc-b) host:node-1`, nil, nil)
	if err != nil {
		t.Fatalf("ParseUnifiedLogDSL() error = %v", err)
	}
	got, err := parsed.BuildUnifiedVLogLogsQL()
	if err != nil {
		t.Fatalf("BuildUnifiedVLogLogsQL() error = %v", err)
	}
	wantK8s := fmt.Sprintf("{kubernetes.pod_node_name=%q} (%s OR %s)",
		"node-1", logsQLK8sServiceSingle("svc-a"), logsQLK8sServiceSingle("svc-b"))
	if !strings.Contains(got, wantK8s) {
		t.Fatalf("BuildUnifiedVLogLogsQL() missing parenthesized service OR precedence %q in: %s", wantK8s, got)
	}
}

func TestLogsQLStatusFilters_UseWordIndexWithoutMsgRegex(t *testing.T) {
	for _, st := range []string{LogStatusError, LogStatusWarn, LogStatusInfo, LogStatusDebug, LogStatusOK} {
		expr, ok := logsQLStatusFilters[st]
		if !ok || strings.TrimSpace(expr) == "" {
			t.Fatalf("logsQLStatusFilters missing status %q", st)
		}
		if strings.Contains(expr, "_msg:~") || strings.Contains(expr, "level:~") || strings.Contains(expr, "severity:~") {
			t.Fatalf("status %q must not use full-scan regex filter (~): %s", st, expr)
		}
		if !strings.Contains(expr, "level:in(") {
			t.Fatalf("status %q should use level:in(...) exact word filter: %s", st, expr)
		}
	}
	// Warn 必须复用完整 Error 排除约束（含 severity / CRITICAL / OOMKilled），避免直接筛选 status:warn 漏入 Error
	warnExpr := logsQLStatusFilters[LogStatusWarn]
	for _, want := range []string{`severity:in(`, `OOMKilled`, `CRITICAL`, `AND NOT ` + logsQLErrorExpr} {
		if !strings.Contains(warnExpr, want) {
			t.Fatalf("LogStatusWarn missing %q in: %s", want, warnExpr)
		}
	}
	// Info 非 stderr 兜底必须严格排除 Error / Warn / Debug 常量表达式
	infoExpr := logsQLStatusFilters[LogStatusInfo]
	for _, want := range []string{`severity:in(`, logsQLErrorExpr, logsQLWarnBaseExpr, logsQLDebugExpr} {
		if !strings.Contains(infoExpr, want) {
			t.Fatalf("LogStatusInfo missing %q in: %s", want, infoExpr)
		}
	}
	if !strings.Contains(logsQLStatusFilters[LogStatusOK], `status:in("ok","OK","Ok")`) {
		t.Fatalf("LogStatusOK missing case-tolerant status:in filter: %s", logsQLStatusFilters[LogStatusOK])
	}
}
