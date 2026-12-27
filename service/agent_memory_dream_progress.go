package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// 进度只是可淘汰的优化。过期后重扫，正式库、收件箱与墓碑的内容去重仍独立生效。
const dreamProgressTTL = 30 * 24 * time.Hour

func dreamDigest(parts ...string) string {
	raw, _ := json.Marshal(parts)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (w *AgentMemoryDreamWorker) readDreamProgress(ctx context.Context, keys []string) (map[string]string, error) {
	if rs := w.activeRedis(); rs != nil {
		return rs.MGetClusterSafe(ctx, keys)
	}
	progress := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := w.localProgress.Get(k); ok {
			progress[k] = v.(string)
		}
	}
	return progress, nil
}

// 全量扫描命中已处理版本时只推进游标，不延长版本的有效期。
// 读取历史本身也可能耗尽本轮预算，下一轮必须能越过这些已检查的会话。
func (w *AgentMemoryDreamWorker) advanceDreamCursor(ctx context.Context, cursor, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if rs := w.activeRedis(); rs != nil {
		writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return rs.Client().Set(writeCtx, cursor, key, dreamProgressTTL).Err()
	}
	w.localProgress.Add(cursor, key)
	return nil
}

// 同槽事务记录已完成会话及全量扫描位置。指定会话的手动整理不移动全量游标。
func (w *AgentMemoryDreamWorker) saveDreamProgress(ctx context.Context, cursor, key, version string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if rs := w.activeRedis(); rs != nil {
		writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		pipe := rs.Client().TxPipeline()
		pipe.Set(writeCtx, key, version, dreamProgressTTL)
		if cursor != "" {
			pipe.Set(writeCtx, cursor, key, dreamProgressTTL)
		}
		_, err := pipe.Exec(writeCtx)
		return err
	}
	w.localProgress.Add(key, version)
	if cursor != "" {
		w.localProgress.Add(cursor, key)
	}
	return nil
}

// 按稳定会话键从上次完成的位置之后开始，绕回后也检查之前处理过的会话是否已有新内容。
// 仅保存摘要，不记录用户或会话明文。失败、取消、会话重新活跃时不标记为完成。
func (w *AgentMemoryDreamWorker) scanDreamSessions(ctx context.Context, run *store.AgentMemoryDreamRunRecord, sessions []DreamSessionCandidate, targeted bool, propose func(DreamSessionCandidate) (bool, error)) error {
	if run.Scope != store.DreamScopeSystem {
		return store.ErrValidation
	}
	candidates := make(map[string]*DreamSessionCandidate, len(sessions))
	keys := make([]string, 0, len(sessions))
	for i := range sessions {
		sess := &sessions[i]
		if !dreamMatchesScope(run, sess.Kind, sess.OwnerUserID) {
			continue
		}
		key := store.RedisKeyAgentMemoryDreamProgress(dreamDigest(run.Scope, sess.OwnerUserID, sess.SessionID))
		keys = append(keys, key)
		candidates[key] = sess
	}
	if len(keys) == 0 {
		return nil
	}
	var cursor string
	if !targeted {
		cursor = store.RedisKeyAgentMemoryDreamProgress(dreamDigest(run.Scope, run.UserID))
		saved, err := w.readDreamProgress(ctx, []string{cursor})
		if err != nil {
			return err
		}
		sort.Strings(keys)
		start := sort.Search(len(keys), func(i int) bool { return keys[i] > saved[cursor] })
		keys = append(keys[start:], keys[:start]...)
	}

	var errs []error
	var progress map[string]string
	const batchSize = 256
	for i, key := range keys {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if !targeted && i%batchSize == 0 {
			var err error
			progress, err = w.readDreamProgress(ctx, keys[i:min(i+batchSize, len(keys))])
			if err != nil {
				return errors.Join(append(errs, err)...)
			}
		}
		sess := *candidates[key]
		if !w.canConsolidate(ctx, sess.SessionID) {
			run.SkippedCount++
			continue
		}
		if w.sessionIsActive(sess.SessionID) {
			run.SkippedCount++
			if targeted {
				return store.ErrConflict
			}
			continue
		}
		summary, err := w.dreamSummary(ctx, sess)
		if err != nil {
			run.FailedCount++
			errs = append(errs, err)
			continue
		}
		run.ScannedSessions++
		sess.Title = strings.TrimSpace(SanitizeAuditText(sess.Title))
		sess.SummaryText = strings.TrimSpace(SanitizeAuditText(summary))
		version := dreamDigest(sess.Kind, sess.SourceCluster, sess.UpdatedAt.UTC().Format(time.RFC3339Nano), sess.Title, sess.SummaryText)
		if !targeted && progress[key] == version {
			if err := w.advanceDreamCursor(ctx, cursor, key); err != nil {
				return errors.Join(append(errs, err)...)
			}
			run.DedupedCount++
			continue
		}
		// 拉取历史期间可能已开始新回合，调用模型前再检查一次。
		if w.sessionIsActive(sess.SessionID) || !w.canConsolidate(ctx, sess.SessionID) {
			run.SkippedCount++
			if targeted {
				return store.ErrConflict
			}
			continue
		}
		if err := w.checkDreamLock(ctx); err != nil {
			return errors.Join(append(errs, err)...)
		}
		done, err := propose(sess)
		if err != nil {
			run.FailedCount++
			errs = append(errs, err)
			continue
		}
		if done {
			if err := w.saveDreamProgress(ctx, cursor, key, version); err != nil {
				return errors.Join(append(errs, err)...)
			}
		}
	}
	return errors.Join(append(errs, ctx.Err())...)
}
