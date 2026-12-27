package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	logExportJSONMaxBytes = 1024

	logExportK8sRawReadLimitBytes = 128 << 20
	logExportSourceUnified        = "unified"
	logExportSourceK8sPod         = "k8s_pod"
	logExportModeArtifact         = "artifact"
	logExportModeLiveExport       = "live_export"
	logExportDefaultHint          = "日志已导出为可下载文件。请停止分页或重复查日志，直接引导用户点击下载卡片下载。"
	logExportLiveExportHint       = "HA 模式未配置对象存储，已生成实时流式导出参数。请停止重复查日志，引导用户点击下载卡片下载。"
)

var errLogExportByteLimitReached = errors.New("log export reached single-file byte limit")

// LogExportPutRequest 描述流式写入受管日志导出快照的请求参数。
type LogExportPutRequest struct {
	OwnerUserID     string
	SessionID       string
	BranchID        string
	TurnID          string
	TaskID          string
	SourceTool      string
	Filename        string
	Format          string
	ContentType     string
	SourceTruncated bool
	Scope           map[string]any
	MaxBytes        int64
	WriterFn        func(w io.Writer) error
}

// LogExportPutResponse 描述成功写入的日志导出快照元数据。
type LogExportPutResponse struct {
	RefID           string `json:"ref_id"`
	Filename        string `json:"filename"`
	Format          string `json:"format"`
	ContentType     string `json:"content_type"`
	SHA256          string `json:"sha256"`
	ArchivedBytes   int64  `json:"archived_bytes"`
	TruncatedByByte bool   `json:"truncated_by_byte"`
	SourceTruncated bool   `json:"source_truncated"`
	ExpiresAt       string `json:"expires_at"`
}

// OpenedLogExportStream 描述已打开的受管日志导出文件流（读取完触发 SHA-256 校验）。
type OpenedLogExportStream struct {
	Ref         *store.AgentArtifactRefRecord
	Filename    string
	Format      string
	ContentType string
	Size        int64
	Reader      io.ReadCloser
}

type cappedLogExportWriter struct {
	dst             io.Writer
	hasher          hash.Hash
	maxBytes        int64
	written         int64
	truncated       bool
	sourceTruncated bool
}

func (w *cappedLogExportWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	remain := w.maxBytes - w.written
	if remain <= 0 {
		w.truncated = true
		return 0, errLogExportByteLimitReached
	}
	if int64(len(p)) <= remain {
		n, err := w.dst.Write(p)
		if n > 0 {
			_, _ = w.hasher.Write(p[:n])
			w.written += int64(n)
		}
		return n, err
	}
	// 超限截断：优先回退到换行边界，否则回退到合法 UTF-8 字符边界。
	cut := int(remain)
	if nl := bytes.LastIndexByte(p[:cut], '\n'); nl >= 0 {
		cut = nl + 1
	} else {
		for cut > 0 && !utf8.RuneStart(p[cut]) {
			cut--
		}
	}
	if cut > 0 {
		n, err := w.dst.Write(p[:cut])
		if n > 0 {
			_, _ = w.hasher.Write(p[:n])
			w.written += int64(n)
		}
		if err != nil {
			return n, err
		}
	}
	w.truncated = true
	return cut, errLogExportByteLimitReached
}

type verifyingReadCloser struct {
	rc          io.ReadCloser
	hasher      hash.Hash
	expectedSHA string
	verified    bool
}

func (v *verifyingReadCloser) Read(p []byte) (int, error) {
	n, err := v.rc.Read(p)
	if n > 0 {
		_, _ = v.hasher.Write(p[:n])
	}
	if err == io.EOF && !v.verified {
		v.verified = true
		if got := hex.EncodeToString(v.hasher.Sum(nil)); v.expectedSHA != "" && got != v.expectedSHA {
			return n, ErrArtifactCorrupted
		}
	}
	return n, err
}

func (v *verifyingReadCloser) Close() error {
	return v.rc.Close()
}

// PutLogExportStream 流式写入 kind="log_export" 的日志导出快照（独立 200 MiB 配额、32 MiB 单文件上限）。
// HA 多副本模式未配置对象存储时直接返回 ErrLogExportS3RequiredInHA，禁止写入 Pod 本地盘。
func (s *AgentArtifactService) PutLogExportStream(ctx context.Context, req LogExportPutRequest) (*LogExportPutResponse, error) {
	if s == nil {
		return nil, errors.New("归档服务未初始化")
	}
	bs := s.activeBlobStore()
	if !s.isUsingCustomBlobStore() && GetHARuntime() != nil && bs == s.autoBlobStore {
		return nil, ErrLogExportS3RequiredInHA
	}
	sessionID := strings.TrimSpace(req.SessionID)
	sourceTool := strings.TrimSpace(req.SourceTool)
	if sourceTool == "" {
		sourceTool = "export_logs"
	}
	if sessionID == "" || req.WriterFn == nil {
		return nil, fmt.Errorf("%w: session_id 与 WriterFn 不能为空", ErrArtifactValidation)
	}
	if len(sessionID) > 128 || len(sourceTool) > 128 {
		return nil, fmt.Errorf("%w: session_id 或 source_tool 超出长度限制", ErrArtifactValidation)
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > MaxAgentLogExportSingleBytes {
		maxBytes = MaxAgentLogExportSingleBytes
	}
	quota := s.quotaForKind(AgentArtifactKindLogExport)
	if maxBytes > quota {
		maxBytes = quota
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = LogExportFormatLog
	}
	contentType := strings.TrimSpace(req.ContentType)
	if contentType == "" {
		contentType = ExportContentType(format)
	}
	refID := generateArtifactRefID()
	storageKey := artifactStorageKey(sessionID, refID, format)
	scopeMap := artifactScope(bs, req.Scope)
	if req.Filename != "" {
		scopeMap["filename"] = req.Filename
	}
	scopeMap["format"] = format
	scopeMap["content_type"] = contentType
	scopeBytes, err := json.Marshal(scopeMap)
	if err != nil {
		return nil, fmt.Errorf("%w: 无法保存归档作用域", ErrArtifactValidation)
	}

	pr, pw := io.Pipe()
	cw := &cappedLogExportWriter{
		dst:      pw,
		hasher:   sha256.New(),
		maxBytes: maxBytes,
	}
	done := make(chan error, 1)
	go func() {
		wErr := req.WriterFn(cw)
		if errors.Is(wErr, errLogExportByteLimitReached) {
			wErr = nil
		}
		if wErr != nil {
			_ = pw.CloseWithError(wErr)
		} else {
			_ = pw.Close()
		}
		done <- wErr
	}()

	putErr := bs.PutStream(ctx, storageKey, pr, -1, contentType)
	if putErr != nil {
		_ = pr.CloseWithError(putErr)
	} else {
		_ = pr.Close()
	}
	writerErr := <-done
	if putErr != nil {
		deleteArtifactBlobBounded(bs, storageKey)
		return nil, fmt.Errorf("流式写入日志导出快照失败: %w", putErr)
	}
	if writerErr != nil {
		deleteArtifactBlobBounded(bs, storageKey)
		return nil, writerErr
	}

	archivedBytes := cw.written
	shaHex := hex.EncodeToString(cw.hasher.Sum(nil))
	now := s.nowFn()

	ownerUID := s.resolveSessionOwner(sessionID, req.OwnerUserID)

	ttl := s.logExportTTL
	if ttl <= 0 {
		ttl = DefaultAgentLogExportTTL
	}
	expiresAt := now.Add(ttl)

	rec := store.AgentArtifactRefRecord{
		RefID:           refID,
		OwnerUserID:     ownerUID,
		SessionID:       sessionID,
		BranchID:        strings.TrimSpace(req.BranchID),
		TurnID:          strings.TrimSpace(req.TurnID),
		TaskID:          strings.TrimSpace(req.TaskID),
		SourceTool:      sourceTool,
		Kind:            AgentArtifactKindLogExport,
		StorageKey:      storageKey,
		SHA256:          shaHex,
		ArchivedBytes:   archivedBytes,
		SourceTruncated: req.SourceTruncated || cw.sourceTruncated || cw.truncated,
		ScopeJSON:       scopeBytes,
		ExpiresAt:       expiresAt,
		CreatedAt:       now,
	}
	if err := s.createRefRecord(ctx, &rec); err != nil {
		deleteArtifactBlobBounded(bs, storageKey)
		return nil, err
	}
	return &LogExportPutResponse{
		RefID:           rec.RefID,
		Filename:        req.Filename,
		Format:          format,
		ContentType:     contentType,
		SHA256:          rec.SHA256,
		ArchivedBytes:   rec.ArchivedBytes,
		TruncatedByByte: cw.truncated,
		SourceTruncated: rec.SourceTruncated,
		ExpiresAt:       rec.ExpiresAt.UTC().Format(time.RFC3339),
	}, nil
}

// LookupLogExportRef 校验引用存在、未过期、所属会话存活且 kind == "log_export"。
func (s *AgentArtifactService) LookupLogExportRef(ctx context.Context, sessionID, refID string) (*store.AgentArtifactRefRecord, error) {
	ref, err := s.lookupValidRef(ctx, sessionID, refID)
	if err != nil {
		return nil, err
	}
	if !isLogExportArtifactKind(ref.Kind) {
		return nil, ErrArtifactForbidden
	}
	if s.agent != nil && s.agent.Sessions != nil {
		if s.agent.Sessions.Get(ref.SessionID) == nil {
			return nil, ErrArtifactGone
		}
	}
	return ref, nil
}

// OpenLogExportStream 打开受管日志导出文件流（强制 ref.Kind == "log_export"，严禁用于原始 tool_output/Bash 归档）。
func (s *AgentArtifactService) OpenLogExportStream(ctx context.Context, sessionID, refID string) (*OpenedLogExportStream, error) {
	ref, err := s.LookupLogExportRef(ctx, sessionID, refID)
	if err != nil {
		return nil, err
	}
	bs, err := s.refBlobStore(ctx, ref)
	if err != nil {
		return nil, err
	}
	rc, size, err := bs.OpenStream(ctx, ref.StorageKey)
	if err != nil {
		return nil, err
	}
	if size <= 0 && ref.ArchivedBytes > 0 {
		size = ref.ArchivedBytes
	}

	var meta logExportScopeMeta
	_ = json.Unmarshal(ref.ScopeJSON, &meta)
	format := strings.ToLower(strings.TrimSpace(meta.Format))
	if format == "" {
		format = LogExportFormatLog
	}
	contentType := strings.TrimSpace(meta.ContentType)
	if contentType == "" {
		contentType = ExportContentType(format)
	}
	filename := strings.TrimSpace(meta.Filename)
	if filename == "" {
		filename = ResolveLogExportFilename("", meta.Cluster, format, ref.CreatedAt)
	}
	return &OpenedLogExportStream{
		Ref:         ref,
		Filename:    filename,
		Format:      format,
		ContentType: contentType,
		Size:        size,
		Reader: &verifyingReadCloser{
			rc:          rc,
			hasher:      sha256.New(),
			expectedSHA: ref.SHA256,
		},
	}, nil
}

// ===== export_logs Go MCP 工具 =====

type agentExportLogsInput struct {
	Cluster      string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群，单集群查询请直接留空勿填 default）"`
	Source       string `json:"source,omitempty" jsonschema:"导出源：unified（默认，统一日志后端 Loki/VictoriaLogs）或 k8s_pod（直连 K8s API 读取单 Pod 日志，支持 previous 为 true）"`
	Namespace    string `json:"namespace,omitempty" jsonschema:"命名空间；source 为 k8s_pod 时必填"`
	Pod          string `json:"pod,omitempty" jsonschema:"Pod 名称；source 为 k8s_pod 时必填"`
	Container    string `json:"container,omitempty" jsonschema:"容器名（单容器 Pod 可留空自动识别）"`
	Keyword      string `json:"keyword,omitempty" jsonschema:"关键字过滤（unified 拼入查询，k8s_pod 按行子串过滤）"`
	Query        string `json:"query,omitempty" jsonschema:"可选：source 为 unified 时的统一日志 DSL 查询表达式"`
	Previous     bool   `json:"previous,omitempty" jsonschema:"source 为 k8s_pod 且设为 true 时导出上一个已终止或崩溃容器的日志"`
	SinceSeconds int64  `json:"since_seconds,omitempty" jsonschema:"source 为 k8s_pod 时可选：仅导出最近 N 秒的日志"`
	TailLines    int64  `json:"tail_lines,omitempty" jsonschema:"source 为 k8s_pod 时可选：仅导出末尾 N 行日志"`
	Start        string `json:"start,omitempty" jsonschema:"source 为 unified 的起始时间：RFC3339 或相对时长（如 1h/30m），默认最近 1 小时"`
	End          string `json:"end,omitempty" jsonschema:"source 为 unified 的结束时间：RFC3339 或相对时长，默认现在"`
	Format       string `json:"format,omitempty" jsonschema:"导出格式：log（默认）| txt | csv | jsonl"`
	Order        string `json:"order,omitempty" jsonschema:"排序方向：asc（默认）| desc"`
	Limit        int    `json:"limit,omitempty" jsonschema:"导出条数上限，默认 10000，硬上限 100000"`
	Filename     string `json:"filename,omitempty" jsonschema:"可选自定义文件名（服务端自动清洗并补齐格式后缀）"`
	Redact       bool   `json:"redact,omitempty" jsonschema:"是否对导出正文执行敏感信息脱敏（默认 false，原样导出）"`
}

type agentExportLogsOutput struct {
	Source           string         `json:"source"`
	DownloadMode     string         `json:"download_mode"`
	RefID            string         `json:"ref_id,omitempty"`
	Filename         string         `json:"filename"`
	Format           string         `json:"format"`
	Rows             int            `json:"rows"`
	Bytes            int64          `json:"bytes"`
	Truncated        bool           `json:"truncated"`
	TruncateReason   string         `json:"truncate_reason,omitempty"`
	SHA256           string         `json:"sha256,omitempty"`
	ExpiresAt        string         `json:"expires_at,omitempty"`
	LiveExportParams map[string]any `json:"live_export_params,omitempty"`
	Warnings         []string       `json:"warnings,omitempty"`
	Hint             string         `json:"hint"`
}

func (s *AgentService) registerLogExportTool() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "export_logs",
		Description: "流式导出完整日志为可下载文件（不占用 8 KiB 对话上下文预算，单文件上限 32 MiB / 最多 100,000 行）。" +
			"source=unified（默认）导出统一日志后端，source=k8s_pod 直连导出单 Pod 日志（支持 previous=true，原始流上限 128 MiB，超限时升序标记截断，降序需缩小范围）。" +
			"仅交互式对话可用；成功后请直接引导用户点击下载卡片，不要再分页循环查日志。",
	}, s.toolExportLogs)
}

func isUnattendedLogExportScope(scope *AgentExecutionScope) bool {
	if scope == nil {
		return false
	}
	if strings.TrimSpace(scope.SystemKind) != "" {
		return true
	}
	switch strings.TrimSpace(scope.AuthMode) {
	case AgentAuthModeInvestigate, AgentAuthModeSchedule, AgentAuthModeWatch:
		return true
	}
	return strings.TrimSpace(scope.PermissionMode) == "dontAsk"
}

func parseExportLogsFormat(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return LogExportFormatLog, nil
	}
	return ParseLogExportFormat(raw)
}

func buildUnifiedExportQuery(in agentExportLogsInput) string {
	parts := make([]string, 0, 5)
	if ns := strings.TrimSpace(in.Namespace); ns != "" {
		parts = append(parts, "ns:"+quoteLogDSLFacetValue(ns))
	}
	if pod := strings.TrimSpace(in.Pod); pod != "" {
		parts = append(parts, "pod:"+quoteLogDSLFacetValue(pod))
	}
	if ctr := strings.TrimSpace(in.Container); ctr != "" {
		parts = append(parts, "container:"+quoteLogDSLFacetValue(ctr))
	}
	if q := strings.TrimSpace(in.Query); q != "" {
		parts = append(parts, "("+q+")")
	}
	if kw := strings.TrimSpace(in.Keyword); kw != "" {
		parts = append(parts, kw)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func (s *AgentService) toolExportLogs(ctx context.Context, _ *mcp.CallToolRequest, in agentExportLogsInput) (*mcp.CallToolResult, any, error) {
	startedAt := time.Now()
	in.Redact = in.Redact || ForceAgentLogExportRedaction()
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = logExportSourceUnified
	}
	if source != logExportSourceUnified && source != logExportSourceK8sPod {
		return agentToolError("不支持的导出源 %q，仅支持 unified 或 k8s_pod", in.Source)
	}
	format, err := parseExportLogsFormat(in.Format)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	order, err := ParseLogExportOrder(in.Order)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	limit, err := NormalizeLogExportLimit(in.Limit)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	in.Namespace = strings.TrimSpace(in.Namespace)
	if source == logExportSourceK8sPod && (in.Namespace == "" || strings.TrimSpace(in.Pod) == "") {
		return agentToolError("参数缺失：source=k8s_pod 时 namespace 与 pod 均为必填")
	}
	dec, authErr := authorizeMCPTool(ctx, "export_logs", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if isUnattendedLogExportScope(dec.Scope) {
		return agentToolError("权限不足: export_logs 仅允许在交互式对话中调用")
	}
	if dec.Principal != nil && !dec.IsSuperAdmin {
		if source == logExportSourceK8sPod {
			if !dec.CanNamespacePerm(in.Namespace, "pod.log.read") {
				return agentToolError("权限不足: 缺少集群 %s 命名空间 %s 的 pod.log.read 权限", dec.EffCluster, in.Namespace)
			}
		} else if err := requireNamespaceOrAnyMCPPerm(dec, in.Namespace, "log.read", "export_logs"); err != nil {
			return agentToolError("%s", err.Error())
		}
	}
	run := s.toolExportLogsUnified
	if source == logExportSourceK8sPod {
		run = s.toolExportLogsK8sPod
	}
	in.Format, in.Order, in.Limit = format, order, limit
	result, data, err := run(ctx, dec, in, startedAt)
	if err != nil || result == nil || result.IsError {
		// Pi writes the failed AgentAudit. The platform entry also covers failures before storage.
		recordMCPToolPlatformAudit(ctx, dec, "export_logs", "POST", "export_logs", AgentArtifactKindLogExport,
			in.Namespace, ResolveLogExportFilename(in.Filename, dec.queryCluster(), format, startedAt), 500, startedAt)
	}
	return result, data, err
}

func (s *AgentService) finishLogExportArtifact(
	ctx context.Context,
	dec *mcpAuthzDecision,
	source, cluster, ns string,
	putResp *LogExportPutResponse,
	rows int,
	rowTruncated bool,
	warnings []string,
	startedAt time.Time,
) (*mcp.CallToolResult, any, error) {
	truncated := rowTruncated || putResp.SourceTruncated || putResp.TruncatedByByte
	truncateReason := ""
	if rowTruncated {
		truncateReason = "row_limit"
	} else if putResp.SourceTruncated {
		truncateReason = "source_limit"
	}
	if putResp.TruncatedByByte {
		truncateReason = "byte_limit"
	}
	out := agentExportLogsOutput{
		Source:         source,
		DownloadMode:   logExportModeArtifact,
		RefID:          putResp.RefID,
		Filename:       putResp.Filename,
		Format:         putResp.Format,
		Rows:           rows,
		Bytes:          putResp.ArchivedBytes,
		Truncated:      truncated,
		TruncateReason: truncateReason,
		SHA256:         putResp.SHA256,
		ExpiresAt:      putResp.ExpiresAt,
		Warnings:       warnings,
		Hint:           logExportDefaultHint,
	}
	return s.completeLogExport(ctx, dec, cluster, ns, out, startedAt)
}

func (s *AgentService) liveExportFallback(ctx context.Context, dec *mcpAuthzDecision, cluster, ns string, plan *PreparedLogExport, scopedQ string, startedAt time.Time) (*mcp.CallToolResult, any, error) {
	q, err := saveLiveLogExport(ctx, dec.UserID, LogExportRequest{
		Cluster: plan.Cluster, Query: scopedQ, Start: plan.Start, End: plan.End, Format: plan.Format,
		Order: plan.Order, Limit: plan.Limit, Fields: plan.Fields, Filename: plan.Filename, Redact: plan.Redact,
	})
	if err != nil {
		return agentToolError("%s", err)
	}
	out := agentExportLogsOutput{
		Source:           logExportSourceUnified,
		DownloadMode:     logExportModeLiveExport,
		Filename:         plan.Filename,
		Format:           plan.Format,
		ExpiresAt:        time.Now().UTC().Add(DefaultAgentLogExportTTL).Format(time.RFC3339),
		LiveExportParams: map[string]any{"cluster": plan.Cluster, "q": q, "format": plan.Format},
		Warnings:         []string{"HA 模式未配置对象存储（S3/RustFS），已切换为实时流式导出"},
		Hint:             logExportLiveExportHint,
	}
	return s.completeLogExport(ctx, dec, cluster, ns, out, startedAt)
}

func (s *AgentService) toolExportLogsUnified(ctx context.Context, dec *mcpAuthzDecision, in agentExportLogsInput, startedAt time.Time) (*mcp.CallToolResult, any, error) {
	if LogUnified == nil {
		return agentToolError("统一日志服务未初始化")
	}

	start, end, err := agentParseTimeRange(in.Start, in.End, time.Hour)
	if err != nil {
		return agentToolError("时间参数错误: %v（支持 RFC3339 或相对时长如 1h/30m）", err)
	}
	rawQuery := buildUnifiedExportQuery(in)
	cluster := dec.queryCluster()

	scopedQ := rawQuery
	var exportedNS []string
	var allNS bool
	if dec.Principal != nil {
		var scopeErr error
		scopedQ, scopeErr = AuthorizeAndScopeLogDSL(cluster, rawQuery, dec.Principal)
		if scopeErr != nil {
			return agentToolError("%s", scopeErr.Error())
		}
		parsedCheck, _ := ParseUnifiedLogDSL(scopedQ, nil, nil)
		if parsedCheck != nil && len(parsedCheck.Facets["ns"]) > 0 {
			exportedNS = append(exportedNS, parsedCheck.Facets["ns"]...)
			allNS = false
		} else if PrincipalAllNamespacesAllowed(dec.Principal, cluster, "log.read") {
			allNS = true
		} else {
			exportedNS = PrincipalAllowedNamespaces(dec.Principal, cluster, "log.read")
		}
	} else if dec.Scope != nil && !dec.Scope.IsSuperAdmin {
		if !dec.Scope.AllNamespaces {
			if parsedCheck, pErr := ParseUnifiedLogDSL(rawQuery, nil, nil); pErr == nil && len(parsedCheck.Facets["ns"]) > 0 {
				for _, ns := range parsedCheck.Facets["ns"] {
					if !stringSliceContains(dec.Scope.AllowedNamespaces, ns) {
						return agentToolError("权限不足: 当前作用域未授权访问命名空间 %s", ns)
					}
				}
				exportedNS = append(exportedNS, parsedCheck.Facets["ns"]...)
			} else {
				exportedNS = append(exportedNS, dec.Scope.AllowedNamespaces...)
				scopedQ = BuildScopedLogDSL(rawQuery, exportedNS, true, false)
			}
		} else {
			allNS = true
		}
	} else {
		allNS = true
	}

	exportCtx, cancel := context.WithTimeout(ctx, LogExportTimeout)
	defer cancel()

	plan, err := LogUnified.PrepareLogExport(exportCtx, LogExportRequest{
		Cluster:  cluster,
		Query:    scopedQ,
		Start:    start,
		End:      end,
		Format:   in.Format,
		Order:    in.Order,
		Limit:    in.Limit,
		Filename: in.Filename,
		Redact:   in.Redact,
	})
	if err != nil {
		return agentToolError("准备日志导出失败: %v", err)
	}

	if s.Artifacts == nil {
		if GetHARuntime() != nil && currentMinIORawClient() == nil {
			return s.liveExportFallback(ctx, dec, plan.Cluster, in.Namespace, plan, scopedQ, startedAt)
		}
		return agentToolError("归档服务未初始化，无法保存日志导出快照")
	}

	var expRes *LogExportResult
	var streamErr error
	putResp, putErr := s.Artifacts.PutLogExportStream(exportCtx, LogExportPutRequest{
		OwnerUserID: dec.UserID,
		SessionID:   resolveLogExportSessionID(dec),
		TurnID:      scopeTurnID(dec.Scope),
		SourceTool:  "export_logs",
		Filename:    plan.Filename,
		Format:      plan.Format,
		ContentType: ExportContentType(plan.Format),
		Scope: map[string]any{
			"source":              logExportSourceUnified,
			"cluster":             plan.Cluster,
			"namespaces":          exportedNS,
			"all_namespaces":      allNS,
			"middleware_included": plan.IncludeMW,
			"query":               scopedQ,
			"redacted":            in.Redact,
		},
		WriterFn: func(w io.Writer) error {
			expRes, streamErr = LogUnified.StreamExport(exportCtx, plan, w)
			return streamErr
		},
	})
	if errors.Is(putErr, ErrLogExportS3RequiredInHA) {
		return s.liveExportFallback(ctx, dec, plan.Cluster, in.Namespace, plan, scopedQ, startedAt)
	}
	if putErr != nil {
		return agentToolError("导出日志失败: %v", putErr)
	}

	rows, rowTruncated := 0, false
	var warnings []string
	if expRes != nil {
		rows, warnings, rowTruncated = expRes.Exported, expRes.Warnings, expRes.Truncated
	}
	return s.finishLogExportArtifact(ctx, dec, logExportSourceUnified, plan.Cluster, in.Namespace, putResp, rows, rowTruncated, warnings, startedAt)
}

func (s *AgentService) toolExportLogsK8sPod(ctx context.Context, dec *mcpAuthzDecision, in agentExportLogsInput, startedAt time.Time) (*mcp.CallToolResult, any, error) {
	ns := in.Namespace
	podName := strings.TrimSpace(in.Pod)
	if s.Artifacts == nil || (!s.Artifacts.isUsingCustomBlobStore() && GetHARuntime() != nil && currentMinIORawClient() == nil) {
		if GetHARuntime() != nil && currentMinIORawClient() == nil {
			return agentToolError("HA 模式下导出 Pod 日志快照（source=k8s_pod）需要配置对象存储（S3/RustFS）；请配置对象存储或改用 source=unified")
		}
		return agentToolError("归档服务未初始化，无法保存日志导出快照")
	}

	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	exportCtx, cancel := context.WithTimeout(ctx, LogExportTimeout)
	defer cancel()

	container := strings.TrimSpace(in.Container)
	if container == "" {
		if podObj, pErr := client.CoreV1().Pods(ns).Get(exportCtx, podName, metav1.GetOptions{}); pErr == nil {
			if len(podObj.Spec.Containers) == 1 {
				container = podObj.Spec.Containers[0].Name
			} else if len(podObj.Spec.Containers) > 1 {
				names := make([]string, 0, len(podObj.Spec.Containers))
				for _, c := range podObj.Spec.Containers {
					names = append(names, c.Name)
				}
				return agentToolError("Pod %s/%s 包含多个容器 %v，请通过 container 参数指定", ns, podName, names)
			}
		}
	}

	// 多读一字节，区分恰好到达上限的完整流和被截断的流。
	rawLimitBytes := int64(logExportK8sRawReadLimitBytes + 1)
	opts := &corev1.PodLogOptions{
		Container:  container,
		Previous:   in.Previous,
		Timestamps: true,
		LimitBytes: &rawLimitBytes,
	}
	if in.SinceSeconds > 0 {
		sVal := in.SinceSeconds
		opts.SinceSeconds = &sVal
	}
	if in.TailLines > 0 {
		tVal := in.TailLines
		opts.TailLines = &tVal
	}
	if in.Order == LogExportOrderDesc && strings.TrimSpace(in.Keyword) == "" {
		// 无过滤时仅需最后 limit+1 行，额外的一行用于判断是否超过条数上限。
		tail := int64(in.Limit + 1)
		if opts.TailLines == nil || *opts.TailLines > tail {
			opts.TailLines = &tail
		}
	}

	stream, err := client.CoreV1().Pods(ns).GetLogs(podName, opts).Stream(exportCtx)
	if err != nil {
		return agentToolError("打开 Pod 日志流失败: %v", err)
	}
	defer stream.Close()

	cluster := dec.queryCluster()
	filename := ResolveLogExportFilename(in.Filename, cluster, in.Format, time.Now())
	in.Pod, in.Container = podName, container
	var result LogExportResult
	sessionID := resolveLogExportSessionID(dec)

	putResp, putErr := s.Artifacts.PutLogExportStream(exportCtx, LogExportPutRequest{
		OwnerUserID: dec.UserID,
		SessionID:   sessionID,
		TurnID:      scopeTurnID(dec.Scope),
		SourceTool:  "export_logs",
		Filename:    filename,
		Format:      in.Format,
		ContentType: ExportContentType(in.Format),
		Scope: map[string]any{
			"source":    logExportSourceK8sPod,
			"cluster":   cluster,
			"namespace": ns,
			"pod":       podName,
			"container": container,
			"redacted":  in.Redact,
		},
		WriterFn: func(w io.Writer) error {
			return streamPodLogExport(exportCtx, stream, w, in, logExportK8sRawReadLimitBytes, &result)
		},
	})
	if errors.Is(putErr, ErrLogExportS3RequiredInHA) {
		return agentToolError("HA 模式下导出 Pod 日志快照（source=k8s_pod）需要配置对象存储（S3/RustFS）；请配置对象存储或改用 source=unified")
	}
	if putErr != nil {
		return agentToolError("导出 Pod 日志失败: %v", putErr)
	}
	return s.finishLogExportArtifact(ctx, dec, logExportSourceK8sPod, cluster, ns, putResp, result.Exported, result.Truncated, result.Warnings, startedAt)
}

func splitK8sLogTimestampLine(line string) (time.Time, string) {
	if sp := strings.IndexByte(line, ' '); sp > 0 && sp <= 40 {
		if t, err := time.Parse(time.RFC3339Nano, line[:sp]); err == nil {
			return t.UTC(), line[sp+1:]
		}
	}
	return time.Now().UTC(), line
}

func resolveLogExportSessionID(dec *mcpAuthzDecision) string {
	if dec != nil && dec.Scope != nil && strings.TrimSpace(dec.Scope.SessionID) != "" {
		return strings.TrimSpace(dec.Scope.SessionID)
	}
	return "mcp-log-export"
}

func scopeTurnID(scope *AgentExecutionScope) string {
	if scope == nil {
		return ""
	}
	return strings.TrimSpace(scope.TurnID)
}

func compactLogExportResult(out agentExportLogsOutput) (*mcp.CallToolResult, any, error) {
	if len(out.Warnings) > 3 {
		out.Warnings = out.Warnings[:3]
	}
	for i, w := range out.Warnings {
		out.Warnings[i], _ = TruncateUTF8Bytes(w, 120)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return agentToolError("结果序列化失败: %v", err)
	}
	if len(data) > logExportJSONMaxBytes {
		out.Warnings = nil
		out.Hint = ""
		data, err = json.Marshal(out)
		if err != nil {
			return agentToolError("结果序列化失败: %v", err)
		}
	}
	if len(data) > logExportJSONMaxBytes {
		return agentToolError("导出结果超出大小限制，请缩短文件名后重试")
	}
	return agentText(string(data))
}

func (s *AgentService) completeLogExport(ctx context.Context, dec *mcpAuthzDecision, cluster, ns string, out agentExportLogsOutput, startedAt time.Time) (*mcp.CallToolResult, any, error) {
	result, data, err := compactLogExportResult(out)
	if err != nil || result == nil || result.IsError {
		return result, data, err
	}
	dur := time.Since(startedAt).Milliseconds()
	isErr := false
	actor, actorType, sessionID, turnID, toolUseID, clientIP := logExportAuditIdentity(ctx, dec)
	userID := ""
	if dec != nil {
		userID = dec.UserID
	}
	// Pi records failed calls and denials. Successful exports carry the final row and byte counts here.
	if s != nil && s.Audit != nil {
		s.Audit.Append(AgentAuditEntry{
			UserID: userID, Actor: actor, ActorType: actorType, ViaAgent: true,
			SessionID: sessionID, TurnID: turnID, ToolUseID: toolUseID, SourceIP: clientIP,
			Cluster: cluster, TargetKind: AgentArtifactKindLogExport, TargetNamespace: ns, TargetName: out.Filename,
			ToolName: mcpToolPrefix + "export_logs",
			ToolInput: map[string]any{
				"source": out.Source, "cluster": cluster, "namespace": ns, "filename": out.Filename,
				"format": out.Format, "rows": out.Rows, "bytes": out.Bytes, "truncated": out.Truncated, "download_mode": out.DownloadMode,
			},
			DurationMs: &dur, IsError: &isErr, Decision: "allow",
		})
	}
	auditDec := dec
	if dec != nil && strings.TrimSpace(dec.EffCluster) == "" && strings.TrimSpace(cluster) != "" {
		cp := *dec
		cp.EffCluster = cluster
		auditDec = &cp
	}
	if PlatformAudit != nil {
		recordMCPToolPlatformAudit(ctx, auditDec, "export_logs", "POST", "export_logs", AgentArtifactKindLogExport, ns, out.Filename, 200, startedAt)
	}
	return result, data, err
}

func logExportAuditIdentity(ctx context.Context, dec *mcpAuthzDecision) (actor, actorType, sessionID, turnID, toolUseID, clientIP string) {
	actorType = AuditActorTypeHumanViaAI
	if dec != nil {
		actor = firstNonEmptyTrimmed(dec.Actor, dec.UserID)
		if dec.isSystem() {
			actorType = AuditActorTypeSystem
		}
		if dec.Scope != nil {
			clientIP = strings.TrimSpace(dec.Scope.ClientIP)
			turnID = strings.TrimSpace(dec.Scope.TurnID)
			if strings.TrimSpace(dec.Scope.SystemKind) != "" {
				actorType = AuditActorTypeSystem
			}
		}
	}
	if actor == "" {
		actor = "service:unattributed"
		actorType = AuditActorTypeService
	}
	return actor, actorType, resolveLogExportSessionID(dec), turnID, MCPToolUseIDFromContext(ctx), clientIP
}
