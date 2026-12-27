package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// ErrArtifactStorageUnavailable 表示写入时的后端暂不可用，恢复后可重试。
var ErrArtifactStorageUnavailable = errors.New("原归档存储暂不可用，请稍后重试")

func artifactBackend(bs ArtifactBlobStore) string {
	switch b := bs.(type) {
	case *localArtifactBlobStore:
		// HA 下普通工具归档仍可降级到本地盘。其他副本看不到该文件，不能代删其索引。
		if GetHARuntime() != nil {
			host, _ := os.Hostname()
			root, _ := filepath.Abs(b.rootDir)
			sum := sha256.Sum256([]byte(host + "\x00" + root))
			return "local:" + hex.EncodeToString(sum[:])
		}
		return "local"
	case *s3ArtifactBlobStore:
		// 仅记录端点与桶的指纹，凭据轮换和副本切换不改变后端标识。
		sum := sha256.Sum256([]byte(b.endpoint + "/" + b.s3.BucketName()))
		return "s3:" + hex.EncodeToString(sum[:])
	default:
		return "custom"
	}
}

func artifactScope(bs ArtifactBlobStore, scope map[string]any) map[string]any {
	out := make(map[string]any, len(scope)+1)
	maps.Copy(out, scope)
	out["_artifact_backend"] = artifactBackend(bs)
	return out
}

func artifactStorageKey(sessionID, refID, format string) string {
	prefix := "agent-artifacts/" + sanitizeArtifactSegment(sessionID) + "/"
	if format == "" {
		return prefix + refID + ".txt"
	}
	return prefix + "log-exports/" + refID + "." + sanitizeArtifactSegment(format)
}

// standalone 旧索引复用了对外 JSON 结构，未持久化 storage_key。按原写入规则重建。
func restoreArtifactStorageKey(ref store.AgentArtifactRefRecord) string {
	if !artifactRefIDPattern.MatchString(ref.RefID) {
		return ""
	}
	var format string
	if isLogExportArtifactKind(ref.Kind) {
		var meta logExportScopeMeta
		if json.Unmarshal(ref.ScopeJSON, &meta) != nil || meta.Format == "" {
			return ""
		}
		format = meta.Format
	}
	return artifactStorageKey(ref.SessionID, ref.RefID, format)
}

type artifactStorageMeta struct {
	Backend string `json:"_artifact_backend"`
}

func (s *AgentArtifactService) refBlobStore(ctx context.Context, ref *store.AgentArtifactRefRecord) (ArtifactBlobStore, error) {
	var meta artifactStorageMeta
	if ref.StorageKey == "" || (len(ref.ScopeJSON) != 0 && json.Unmarshal(ref.ScopeJSON, &meta) != nil) {
		return nil, ErrArtifactStorageUnavailable
	}
	if s.autoBlobStore != nil && meta.Backend == artifactBackend(s.autoBlobStore) {
		return s.blobStore, nil
	}
	active := s.activeBlobStore()
	if meta.Backend == "" {
		return s.legacyBlobStore(ctx, ref, active)
	}
	if artifactBackend(active) != meta.Backend {
		return nil, ErrArtifactStorageUnavailable
	}
	return active, nil
}

// 旧索引没有后端标识。S3 的删除即使对象不存在也可能成功，必须先核对原内容。
func (s *AgentArtifactService) legacyBlobStore(ctx context.Context, ref *store.AgentArtifactRefRecord, active ArtifactBlobStore) (ArtifactBlobStore, error) {
	if ref.ArchivedBytes < 0 || ref.ArchivedBytes > MaxAgentLogExportSingleBytes {
		return nil, ErrArtifactCorrupted
	}
	candidates := []ArtifactBlobStore{active}
	if s.autoBlobStore != nil && active != s.autoBlobStore {
		candidates = append([]ArtifactBlobStore{s.autoBlobStore}, candidates...)
	}
	for _, bs := range candidates {
		rc, _, err := bs.OpenStream(ctx, ref.StorageKey)
		if errors.Is(err, ErrArtifactGone) {
			continue
		}
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(rc, ref.ArchivedBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if n == ref.ArchivedBytes && hex.EncodeToString(h.Sum(nil)) == ref.SHA256 {
			return bs, nil
		}
	}
	return nil, ErrArtifactStorageUnavailable
}

func (s *AgentArtifactService) deleteArtifactBlob(ctx context.Context, ref *store.AgentArtifactRefRecord) error {
	bs, err := s.refBlobStore(ctx, ref)
	if err != nil {
		return err
	}
	return bs.Delete(ctx, ref.StorageKey)
}
