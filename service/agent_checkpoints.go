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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
)

const (
	// MaxSessionCheckpoints 单会话保留的最大快照数量。
	MaxSessionCheckpoints = 30
	// MaxSessionCheckpointBytes 单会话快照累计总字节上限（256 MiB）。
	MaxSessionCheckpointBytes int64 = 256 << 20
)

var (
	// ErrCheckpointValidation 表示快照创建/恢复参数非法（HTTP 400）。
	ErrCheckpointValidation = errors.New("checkpoint_validation_error")
	// ErrCheckpointNotFound 表示快照不存在或不属于该会话（HTTP 404）。
	ErrCheckpointNotFound = errors.New("checkpoint_not_found")
	// ErrCheckpointConfirmRequired 表示恢复工作区快照必须显式传入 confirm=true（HTTP 400）。
	ErrCheckpointConfirmRequired = errors.New("confirm_required")
	// ErrCheckpointExpectedHashesRequired 表示恢复工作区快照必须传入 expected_hashes 防止覆盖新修改（HTTP 400）。
	ErrCheckpointExpectedHashesRequired = errors.New("expected_hashes_required")
	// ErrCheckpointQuotaExceeded 表示单快照体积超过 256 MiB 上限（HTTP 413）。
	ErrCheckpointQuotaExceeded = errors.New("checkpoint_quota_exceeded")
)

var sensitiveDiffPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._\-+/=]{8,}`),
	regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|secret|password|passwd|client[_-]?secret)\s*[:=]\s*["']?)[A-Za-z0-9._\-+/=]{8,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
}

// CheckpointFileEntry 描述快照清单中的单个文件条目。
type CheckpointFileEntry struct {
	Kind         string `json:"kind,omitempty"`
	BeforeSHA256 string `json:"before_sha256,omitempty"`
	AfterSHA256  string `json:"after_sha256,omitempty"`
	BeforeSize   *int64 `json:"before_size,omitempty"`
	AfterSize    *int64 `json:"after_size,omitempty"`
	Path         string `json:"path"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	Mode         string `json:"mode,omitempty"`
}

// CheckpointCreateRequest 是用户主动创建快照（POST /api/agent/sessions/:id/checkpoints）的请求体。
type CheckpointCreateRequest struct {
	EntryID    string                `json:"entry_id,omitempty"`
	SourceTool string                `json:"source_tool,omitempty"`
	Partial    bool                  `json:"partial,omitempty"`
	Manifest   []CheckpointFileEntry `json:"manifest,omitempty"`
	Skipped    json.RawMessage       `json:"skipped,omitempty"`
	TotalBytes int64                 `json:"total_bytes,omitempty"`
}

// CheckpointInternalRequest 是 Sidecar 内部登记快照（POST /api/agent/internal/checkpoints）的请求体。
type CheckpointInternalRequest struct {
	CheckpointID string                `json:"checkpoint_id,omitempty"`
	SessionID    string                `json:"session_id"`
	OwnerUserID  string                `json:"owner_user_id,omitempty"`
	EntryID      string                `json:"entry_id,omitempty"`
	SourceTool   string                `json:"source_tool,omitempty"`
	Partial      bool                  `json:"partial,omitempty"`
	Manifest     []CheckpointFileEntry `json:"manifest,omitempty"`
	Skipped      json.RawMessage       `json:"skipped,omitempty"`
	TotalBytes   int64                 `json:"total_bytes,omitempty"`
}

// CheckpointRegisterResult 返回持久化后的快照元数据与因保留上限被淘汰的 ID。
type CheckpointRegisterResult struct {
	Checkpoint *store.AgentWorkspaceCheckpointRecord `json:"checkpoint"`
	EvictedIDs []string                              `json:"evicted_ids"`
}

// CheckpointDiffRequest 是 POST /api/agent/sessions/:id/checkpoints/:cid/diff 的请求体。
type CheckpointDiffRequest struct {
	Paths []string `json:"paths,omitempty"`
}

// CheckpointDiffResponse 是快照 diff 响应，内置敏感路径/内容脱敏标记。
type CheckpointDiffResponse struct {
	CheckpointID   string            `json:"checkpoint_id"`
	SessionID      string            `json:"session_id"`
	Files          []map[string]any  `json:"files"`
	ExpectedHashes map[string]string `json:"expected_hashes,omitempty"`
	Skipped        json.RawMessage   `json:"skipped,omitempty"`
	Partial        bool              `json:"partial,omitempty"`
	Redacted       bool              `json:"redacted"`
	Notice         string            `json:"notice,omitempty"`
}

// CheckpointRestoreRequest 是 POST /api/agent/sessions/:id/checkpoints/:cid/restore 的请求体。
type CheckpointRestoreRequest struct {
	Confirm        bool              `json:"confirm"`
	ExpectedHashes map[string]string `json:"expected_hashes"`
	Paths          []string          `json:"paths,omitempty"`
}

// CheckpointRestoreResponse 是快照恢复响应，显式声明外部操作不会回滚。
type CheckpointRestoreResponse struct {
	CheckpointID             string                                `json:"checkpoint_id"`
	SessionID                string                                `json:"session_id"`
	RestoredPaths            []string                              `json:"restored_paths"`
	PreRestoreCheckpoint     *store.AgentWorkspaceCheckpointRecord `json:"pre_restore_checkpoint,omitempty"`
	ExternalOpsNotRolledBack bool                                  `json:"external_ops_not_rolled_back"`
	Notice                   string                                `json:"notice"`
}

// AgentCheckpointService 管理会话工作区文件快照元数据、保留配额裁剪、脱敏 diff 与受控恢复。
type AgentCheckpointService struct {
	repo       store.AgentSessionTreeRepository
	sessions   *AgentSessionStore
	cfg        *config.AgentConfig
	httpClient *http.Client
	nowFn      func() time.Time

	mu         sync.Mutex
	standalone map[string][]*store.AgentWorkspaceCheckpointRecord
}

// NewAgentCheckpointService 创建工作区快照服务实例。
func NewAgentCheckpointService(repo store.AgentSessionTreeRepository, sessions *AgentSessionStore, cfg *config.AgentConfig) *AgentCheckpointService {
	return &AgentCheckpointService{
		repo:       repo,
		sessions:   sessions,
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		nowFn:      func() time.Time { return time.Now().UTC() },
		standalone: make(map[string][]*store.AgentWorkspaceCheckpointRecord),
	}
}

func (s *AgentCheckpointService) activeRepo() store.AgentSessionTreeRepository {
	if s == nil {
		return nil
	}
	if s.repo != nil {
		return s.repo
	}
	if rt := GetHARuntime(); rt != nil && rt.Postgres != nil && rt.Postgres.DB() != nil {
		return store.NewPostgresAgentSessionTreeRepo(rt.Postgres)
	}
	return nil
}

// ListCheckpoints 列出指定会话的快照记录（倒序，永不返回 nil 切片）。
func (s *AgentCheckpointService) ListCheckpoints(ctx context.Context, sessionID string, limit int) ([]store.AgentWorkspaceCheckpointRecord, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id 不能为空", ErrCheckpointValidation)
	}
	if limit <= 0 || limit > 200 {
		limit = MaxSessionCheckpoints
	}
	if repo := s.activeRepo(); repo != nil {
		return repo.ListCheckpointsBySession(ctx, sid, limit)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.standalone[sid]
	out := make([]store.AgentWorkspaceCheckpointRecord, 0, len(list))
	for _, rec := range list {
		out = append(out, cloneCheckpointRecord(*rec))
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// GetCheckpoint 获取指定会话下的单条快照元数据。
func (s *AgentCheckpointService) GetCheckpoint(ctx context.Context, sessionID, checkpointID string) (*store.AgentWorkspaceCheckpointRecord, error) {
	sid := strings.TrimSpace(sessionID)
	cid := strings.TrimSpace(checkpointID)
	if sid == "" || cid == "" {
		return nil, fmt.Errorf("%w: session_id 和 checkpoint_id 不能为空", ErrCheckpointValidation)
	}
	if repo := s.activeRepo(); repo != nil {
		rec, err := repo.GetCheckpoint(ctx, sid, cid)
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrCheckpointNotFound
		}
		return rec, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.standalone[sid] {
		if rec.CheckpointID == cid {
			cp := cloneCheckpointRecord(*rec)
			return &cp, nil
		}
	}
	return nil, ErrCheckpointNotFound
}

// CreateCheckpoint 为指定会话创建工作区快照；若已配置 SidecarURL 则先转发 sidecar 执行真实文件快照。
func (s *AgentCheckpointService) CreateCheckpoint(ctx context.Context, sess *AgentSession, actorUserID string, req CheckpointCreateRequest) (*store.AgentWorkspaceCheckpointRecord, error) {
	if sess == nil {
		return nil, ErrSessionNotFound
	}
	sourceTool := strings.TrimSpace(req.SourceTool)
	if sourceTool == "" {
		sourceTool = "manual"
	}
	manifest := req.Manifest
	skipped := req.Skipped
	partial := req.Partial
	totalBytes := req.TotalBytes
	checkpointID := "ck-" + uuid.NewString()[:12]

	if s.cfg != nil && strings.TrimSpace(s.cfg.SidecarURL) != "" {
		var sidecarResp struct {
			CheckpointID string                `json:"checkpoint_id"`
			Partial      bool                  `json:"partial"`
			Manifest     []CheckpointFileEntry `json:"manifest"`
			Skipped      json.RawMessage       `json:"skipped"`
			TotalBytes   int64                 `json:"total_bytes"`
		}
		ownerUID := firstNonEmptyAnyString(sess.OwnerUserID, actorUserID)
		if err := s.callSidecarJSON(ctx, sess.ID, http.MethodPost,
			"/session/"+url.PathEscape(sess.ID)+"/checkpoints/snapshot",
			map[string]any{
				"checkpoint_id": checkpointID,
				"session_id":    sess.ID,
				"user_id":       ownerUID,
				"owner_user_id": ownerUID,
				"workspace_id":  sess.WorkspaceID,
				"entry_id":      strings.TrimSpace(req.EntryID),
				"source_tool":   sourceTool,
			}, &sidecarResp); err != nil {
			return nil, err
		}
		if strings.TrimSpace(sidecarResp.CheckpointID) != "" {
			checkpointID = strings.TrimSpace(sidecarResp.CheckpointID)
		}
		manifest = sidecarResp.Manifest
		skipped = sidecarResp.Skipped
		partial = sidecarResp.Partial
		totalBytes = sidecarResp.TotalBytes
	}

	res, err := s.saveAndPrune(ctx, CheckpointInternalRequest{
		CheckpointID: checkpointID,
		SessionID:    sess.ID,
		OwnerUserID:  firstNonEmptyAnyString(sess.OwnerUserID, actorUserID),
		EntryID:      req.EntryID,
		SourceTool:   sourceTool,
		Partial:      partial,
		Manifest:     manifest,
		Skipped:      skipped,
		TotalBytes:   totalBytes,
	})
	if err != nil {
		return nil, err
	}
	return res.Checkpoint, nil
}

// RegisterInternalCheckpoint 由 Sidecar 内部回调登记每次写文件/Bash 产生的快照元数据，并强制执行保留配额。
func (s *AgentCheckpointService) RegisterInternalCheckpoint(ctx context.Context, req CheckpointInternalRequest) (*CheckpointRegisterResult, error) {
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id 不能为空", ErrCheckpointValidation)
	}
	owner := strings.TrimSpace(req.OwnerUserID)
	if s.sessions != nil {
		if sess := s.sessions.Get(sid); sess != nil {
			sessOwner := strings.TrimSpace(sess.OwnerUserID)
			if sessOwner != "" && owner != "" && sessOwner != owner {
				return nil, store.ErrSessionEntryOwnerMismatch
			}
			if owner == "" {
				owner = sessOwner
			}
		}
	}
	req.SessionID = sid
	req.OwnerUserID = owner
	return s.saveAndPrune(ctx, req)
}

func (s *AgentCheckpointService) saveAndPrune(ctx context.Context, req CheckpointInternalRequest) (*CheckpointRegisterResult, error) {
	cid := strings.TrimSpace(req.CheckpointID)
	if cid == "" {
		cid = "ck-" + uuid.NewString()[:12]
	}
	if len(cid) > 64 {
		return nil, fmt.Errorf("%w: checkpoint_id 超过 64 字符", ErrCheckpointValidation)
	}
	totalBytes := req.TotalBytes
	if totalBytes < 0 {
		return nil, fmt.Errorf("%w: total_bytes 不能为负数", ErrCheckpointValidation)
	}
	if totalBytes == 0 && len(req.Manifest) > 0 {
		for _, f := range req.Manifest {
			if f.SizeBytes > 0 {
				totalBytes += f.SizeBytes
			}
		}
	}
	if totalBytes > MaxSessionCheckpointBytes {
		return nil, fmt.Errorf("%w: 单次快照体积 %d 超过上限 %d 字节", ErrCheckpointQuotaExceeded, totalBytes, MaxSessionCheckpointBytes)
	}

	manifest := req.Manifest
	if manifest == nil {
		manifest = []CheckpointFileEntry{}
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	skippedJSON, err := normalizeCheckpointSkippedJSON(req.Skipped)
	if err != nil {
		return nil, err
	}

	rec := &store.AgentWorkspaceCheckpointRecord{
		CheckpointID: cid,
		SessionID:    req.SessionID,
		OwnerUserID:  req.OwnerUserID,
		EntryID:      strings.TrimSpace(req.EntryID),
		SourceTool:   strings.TrimSpace(req.SourceTool),
		Partial:      req.Partial,
		ManifestJSON: manifestJSON,
		SkippedJSON:  skippedJSON,
		TotalBytes:   totalBytes,
		CreatedAt:    s.nowFn(),
	}

	if repo := s.activeRepo(); repo != nil {
		saved, err := repo.CreateCheckpoint(ctx, rec)
		if err != nil {
			return nil, err
		}
		evicted, err := repo.PruneCheckpoints(ctx, rec.SessionID, MaxSessionCheckpoints, MaxSessionCheckpointBytes)
		if err != nil {
			return nil, err
		}
		if evicted == nil {
			evicted = []string{}
		}
		return &CheckpointRegisterResult{Checkpoint: saved, EvictedIDs: evicted}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	list := append([]*store.AgentWorkspaceCheckpointRecord{rec}, s.standalone[rec.SessionID]...)
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].CreatedAt.After(list[j].CreatedAt)
		}
		return list[i].CheckpointID > list[j].CheckpointID
	})
	kept := make([]*store.AgentWorkspaceCheckpointRecord, 0, len(list))
	evicted := make([]string, 0)
	var keptBytes int64
	for _, it := range list {
		if len(kept) == 0 {
			kept = append(kept, it)
			keptBytes += it.TotalBytes
			continue
		}
		if len(kept) >= MaxSessionCheckpoints || keptBytes+it.TotalBytes > MaxSessionCheckpointBytes {
			evicted = append(evicted, it.CheckpointID)
			continue
		}
		kept = append(kept, it)
		keptBytes += it.TotalBytes
	}
	s.standalone[rec.SessionID] = kept
	cp := cloneCheckpointRecord(*rec)
	return &CheckpointRegisterResult{Checkpoint: &cp, EvictedIDs: evicted}, nil
}

// DiffCheckpoint 转发 Sidecar 生成快照与当前工作区差异，并执行敏感路径与凭证内容脱敏守卫。
func (s *AgentCheckpointService) DiffCheckpoint(ctx context.Context, sess *AgentSession, checkpointID string, req CheckpointDiffRequest) (*CheckpointDiffResponse, error) {
	if sess == nil {
		return nil, ErrSessionNotFound
	}
	ck, err := s.GetCheckpoint(ctx, sess.ID, checkpointID)
	if err != nil {
		return nil, err
	}
	var rawResp struct {
		Files          []map[string]any  `json:"files"`
		ExpectedHashes map[string]string `json:"expected_hashes"`
		Skipped        json.RawMessage   `json:"skipped"`
		Partial        *bool             `json:"partial"`
	}
	if s.cfg != nil && strings.TrimSpace(s.cfg.SidecarURL) != "" {
		ownerUID := strings.TrimSpace(sess.OwnerUserID)
		if err := s.callSidecarJSON(ctx, sess.ID, http.MethodPost,
			"/session/"+url.PathEscape(sess.ID)+"/checkpoints/diff",
			map[string]any{
				"checkpoint_id": ck.CheckpointID,
				"user_id":       ownerUID,
				"owner_user_id": ownerUID,
				"workspace_id":  sess.WorkspaceID,
				"paths":         req.Paths,
			}, &rawResp); err != nil {
			return nil, err
		}
	} else {
		var manifest []CheckpointFileEntry
		_ = json.Unmarshal(ck.ManifestJSON, &manifest)
		rawResp.Files = make([]map[string]any, 0, len(manifest))
		for _, f := range manifest {
			rawResp.Files = append(rawResp.Files, map[string]any{
				"path":   f.Path,
				"sha256": f.SHA256,
				"status": "unknown_offline",
			})
		}
	}

	redacted := false
	files := make([]map[string]any, 0, len(rawResp.Files))
	for _, f := range rawResp.Files {
		item := make(map[string]any, len(f))
		for k, v := range f {
			item[k] = v
		}
		path := firstNonEmptyAnyString(item["path"])
		if isSensitiveCheckpointPath(path) {
			item["diff"] = "[REDACTED: sensitive file path]"
			item["redacted"] = true
			redacted = true
		} else if diffStr, ok := item["diff"].(string); ok && diffStr != "" {
			clean, hit := redactSensitiveDiffText(diffStr)
			if hit {
				item["diff"] = clean
				item["redacted"] = true
				redacted = true
			}
		}
		files = append(files, item)
	}
	partial := ck.Partial
	if rawResp.Partial != nil {
		partial = *rawResp.Partial
	}
	skipped := ck.SkippedJSON
	if len(bytes.TrimSpace(rawResp.Skipped)) > 0 {
		skipped = append(json.RawMessage(nil), bytes.TrimSpace(rawResp.Skipped)...)
	}
	resp := &CheckpointDiffResponse{
		CheckpointID:   ck.CheckpointID,
		SessionID:      sess.ID,
		Files:          files,
		ExpectedHashes: rawResp.ExpectedHashes,
		Skipped:        skipped,
		Partial:        partial,
		Redacted:       redacted,
	}
	if redacted {
		resp.Notice = "检测到潜在敏感路径或凭据内容，差异预览已自动脱敏"
	}
	return resp, nil
}

// RestoreCheckpoint 在显式 confirm + expected_hashes + 无活跃回合约束下转发 Sidecar 恢复工作区（先保存恢复前保护快照）。
func (s *AgentCheckpointService) RestoreCheckpoint(ctx context.Context, sess *AgentSession, checkpointID string, req CheckpointRestoreRequest) (*CheckpointRestoreResponse, error) {
	if sess == nil {
		return nil, ErrSessionNotFound
	}
	if !req.Confirm {
		return nil, fmt.Errorf("%w: 必须显式传 confirm=true 才能恢复工作区快照", ErrCheckpointConfirmRequired)
	}
	if len(req.ExpectedHashes) == 0 {
		return nil, fmt.Errorf("%w: 必须提供 expected_hashes 防止覆盖并发改动", ErrCheckpointExpectedHashesRequired)
	}
	if isSessionTurnActive(sess.ID) {
		return nil, fmt.Errorf("%w: 当前会话有正在执行的回合，禁止恢复快照", ErrBranchTurnActive)
	}
	ck, err := s.GetCheckpoint(ctx, sess.ID, checkpointID)
	if err != nil {
		return nil, err
	}

	var restoredPaths []string
	var preRestore *store.AgentWorkspaceCheckpointRecord
	if s.cfg != nil && strings.TrimSpace(s.cfg.SidecarURL) != "" {
		var scResp struct {
			RestoredPaths          []string                   `json:"restored_paths"`
			Restored               []string                   `json:"restored"`
			PreRestoreCheckpoint   *CheckpointInternalRequest `json:"pre_restore_checkpoint"`
			ProtectionCheckpointID string                     `json:"protection_checkpoint_id"`
		}
		ownerUID := strings.TrimSpace(sess.OwnerUserID)
		if err := s.callSidecarJSON(ctx, sess.ID, http.MethodPost,
			"/session/"+url.PathEscape(sess.ID)+"/checkpoints/restore",
			map[string]any{
				"checkpoint_id":             ck.CheckpointID,
				"user_id":                   ownerUID,
				"owner_user_id":             ownerUID,
				"workspace_id":              sess.WorkspaceID,
				"expected_hashes":           req.ExpectedHashes,
				"paths":                     req.Paths,
				"take_pre_restore_snapshot": true,
			}, &scResp); err != nil {
			return nil, err
		}
		restoredPaths = scResp.RestoredPaths
		if len(restoredPaths) == 0 && len(scResp.Restored) > 0 {
			restoredPaths = scResp.Restored
		}
		if scResp.PreRestoreCheckpoint != nil {
			pr := *scResp.PreRestoreCheckpoint
			pr.SessionID = sess.ID
			pr.OwnerUserID = sess.OwnerUserID
			if strings.TrimSpace(pr.SourceTool) == "" {
				pr.SourceTool = "pre_restore"
			}
			if res, rerr := s.saveAndPrune(ctx, pr); rerr == nil && res != nil {
				preRestore = res.Checkpoint
			}
		} else if protID := strings.TrimSpace(scResp.ProtectionCheckpointID); protID != "" {
			if res, rerr := s.saveAndPrune(ctx, CheckpointInternalRequest{
				CheckpointID: protID,
				SessionID:    sess.ID,
				OwnerUserID:  sess.OwnerUserID,
				SourceTool:   "pre_restore",
			}); rerr == nil && res != nil {
				preRestore = res.Checkpoint
			}
		}
	} else {
		for p := range req.ExpectedHashes {
			restoredPaths = append(restoredPaths, p)
		}
		sort.Strings(restoredPaths)
	}
	if restoredPaths == nil {
		restoredPaths = []string{}
	}

	return &CheckpointRestoreResponse{
		CheckpointID:             ck.CheckpointID,
		SessionID:                sess.ID,
		RestoredPaths:            restoredPaths,
		PreRestoreCheckpoint:     preRestore,
		ExternalOpsNotRolledBack: true,
		Notice:                   "仅恢复会话工作区文件，已执行的外部 K8s/SSH/通知等操作不会回滚",
	}, nil
}

func (s *AgentCheckpointService) callSidecarJSON(ctx context.Context, sessionID, method, path string, body any, out any) error {
	targetURL := ""
	if Turns != nil {
		if active := Turns.ActiveTurnID(sessionID); active != "" {
			targetURL = Turns.OwnerSidecarURLForTurn(sessionID, active)
		}
	}
	base, err := ValidateSidecarTargetURL(targetURL, s.cfg.SidecarURL)
	if err != nil {
		return err
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, method, base+path, bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(s.cfg.SidecarToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		return newSidecarHTTPError(resp.StatusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func isSensitiveCheckpointPath(raw string) bool {
	p := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/")))
	if p == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(p))
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == "kubeconfig" || base == "credentials" || base == "id_rsa" || base == "id_ed25519" {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".pfx", ".p12", ".jks", ".keystore"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return strings.Contains(p, "/secrets/") || strings.HasPrefix(p, "secrets/") || strings.Contains(p, "/.ssh/")
}

func redactSensitiveDiffText(raw string) (string, bool) {
	redacted := false
	out := raw
	for _, re := range sensitiveDiffPatterns {
		out = re.ReplaceAllStringFunc(out, func(m string) string {
			redacted = true
			if sub := re.FindStringSubmatch(m); len(sub) > 1 && sub[1] != "" {
				return sub[1] + "[REDACTED]"
			}
			return "[REDACTED]"
		})
	}
	return out, redacted
}

func normalizeCheckpointSkippedJSON(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`[]`), nil
	}
	if !json.Valid(trimmed) || trimmed[0] != '[' {
		return nil, fmt.Errorf("%w: skipped 必须为 JSON 数组（支持 string 或 {path, reason}）", ErrCheckpointValidation)
	}
	return append(json.RawMessage(nil), trimmed...), nil
}

func cloneCheckpointRecord(in store.AgentWorkspaceCheckpointRecord) store.AgentWorkspaceCheckpointRecord {
	cp := in
	if len(in.ManifestJSON) > 0 {
		cp.ManifestJSON = append(json.RawMessage(nil), in.ManifestJSON...)
	}
	if len(in.SkippedJSON) > 0 {
		cp.SkippedJSON = append(json.RawMessage(nil), in.SkippedJSON...)
	}
	return cp
}
