package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func (s *AgentMemoryInboxService) loadDreamHistory() error {
	b, err := os.ReadFile(s.prefsFile + ".runs")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &s.runs)
}

func (s *AgentMemoryInboxService) persistDreamHistory() error {
	if s.runsLoadErr != nil {
		return s.runsLoadErr
	}
	if s.prefsFile == "" {
		return nil
	}
	return writeAtomicJSON0600(s.prefsFile+".runs", s.runs)
}

func skipDreamRun(run *store.AgentMemoryDreamRunRecord, reason string) error {
	run.Status, run.ErrorMsg = store.DreamStatusSkipped, reason
	return nil
}

// 只选有明确自动来源的笔记。不能从空字段推断历史记忆允许整理。
func (s *AgentMemoryV2Service) hygieneNotes(ctx context.Context, uid string) ([]store.AgentPersonalMemoryRecord, error) {
	repo, err := s.personalRepository()
	if err != nil {
		return nil, err
	}
	if repo != nil {
		return repo.ListPersonalMemoriesV4(ctx, uid, store.PersonalMemoryKindNote, "hygiene")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var notes []store.AgentPersonalMemoryRecord
	for _, r := range s.personal {
		if r.UserID == uid && r.HygieneEligible() {
			notes = append(notes, r)
		}
	}
	return notes, nil
}

// 禁止读取个人会话。未部署获准的整理模型时只归档到期项、归并确认同源同值的重复写入。
// 缺少时区或原始日期依据时，不将相对日期按本次整理时间改写。
func (w *AgentMemoryDreamWorker) organizePersonal(ctx context.Context, run *store.AgentMemoryDreamRunRecord, force bool) error {
	uid := run.UserID
	if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
		p, err := ResolvePrincipalCached(ctx, uid)
		if err != nil {
			return err
		}
		if p == nil || p.User.Status != store.UserStatusActive || p.User.MustChangePassword {
			return skipDreamRun(run, "当前账号不可执行整理")
		}
	}
	prefs, err := w.inbox.GetUserMemoryPreferences(ctx, uid)
	if err != nil {
		return err
	}
	if !force && !prefs.HygieneEnabled {
		return skipDreamRun(run, "尚未开启定期整理")
	}
	if prefs.Revision <= 0 || w.memV2 == nil {
		return store.ErrConflict
	}
	now := w.nowFn().UTC()
	var success, checked time.Time
	if !force {
		history, err := w.inbox.ListDreamRuns(ctx, store.DreamScopePersonal, uid, 200)
		if err != nil {
			return err
		}
		for _, prior := range history {
			if prior.RunID == run.RunID || !prior.Checked {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, prior.StartedAt)
			if err != nil {
				return err
			}
			if at.After(checked) {
				checked = at
			}
			if prior.Status == store.DreamStatusSucceeded && at.After(success) {
				success = at
			}
		}
		if now.Sub(checked) < 10*time.Minute {
			return skipDreamRun(run, "距上次检查不足 10 分钟")
		}
		if now.Sub(success) < 24*time.Hour {
			return skipDreamRun(run, "距上次成功整理不足 24 小时")
		}
	}
	run.Checked = true
	notes, err := w.memV2.hygieneNotes(ctx, uid)
	if err != nil {
		return err
	}
	if len(notes) == 0 {
		return skipDreamRun(run, "没有可整理的自动笔记")
	}

	changes, due := 0, 0
	groups := make(map[string][]store.AgentPersonalMemoryRecord)
	keys := make([]string, 0, len(notes))
	for _, r := range notes {
		if r.UserID != uid || !r.HygieneEligible() {
			return store.ErrConflict
		}
		if !store.PersonalMemoryUsable(r, now) {
			due++
		}
		if at, err := time.Parse(time.RFC3339Nano, r.UpdatedAt); err == nil && at.After(success) {
			changes++
		}
		key := r.HygieneKey(now)
		if groups[key] == nil {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], r)
	}
	if !force && changes < 5 && due == 0 {
		return skipDreamRun(run, "不足 5 条变化且没有到期笔记")
	}
	sort.Strings(keys)
	cursor := store.RedisKeyAgentMemoryDreamProgress(dreamDigest("personal-hygiene-v4", uid))
	saved, err := w.readDreamProgress(ctx, []string{cursor})
	if err != nil {
		return err
	}
	start := sort.Search(len(keys), func(i int) bool { return keys[i] > saved[cursor] })
	keys = append(keys[start:], keys[:start]...)
	var failures []error
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		group := groups[key]
		rec := group[0]
		run.ScannedMemories += len(group)
		if len(group) == 1 && store.PersonalMemoryUsable(rec, now) {
			run.SkippedCount++
		} else {
			if err := w.checkDreamLock(ctx); err != nil {
				return errors.Join(append(failures, err)...)
			}
			m := store.PersonalMemoryMutation{ActorKind: "hygiene", PreferenceRevision: prefs.Revision}
			if len(group) == 1 {
				m.Action, m.Record.ID, m.ExpectedRevision = "hygiene_archive", rec.ID, rec.Revision
				m.Reason = "自动笔记已过期或超过 90 天复核期限"
				m.OperationID = dreamDigest("hygiene_archive", uid, rec.ID, strconv.FormatInt(rec.Revision, 10))
			} else {
				m.SetHygieneGroup(group)
			}
			after, err := w.memV2.MutatePersonalMemory(ctx, uid, m)
			if err != nil {
				if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound) {
					run.ConflictCount += len(group)
					curr, e := w.inbox.GetUserMemoryPreferences(ctx, uid)
					if e != nil || curr.Revision != prefs.Revision {
						return errors.Join(append(failures, e, store.ErrConflict)...)
					}
				} else {
					run.FailedCount += len(group)
				}
				failures = append(failures, err)
				continue
			}
			switch after.Operation {
			case "noop":
				run.DedupedCount += len(group)
			case "hygiene_archive":
				run.ArchivedCount++
			case "hygiene_merge":
				run.MergedCount += len(group) - 1
			}
		}
		// 只推进已检查的批次。失败组不写完成标记，绕回后会重新检查。
		if (i+1)%64 == 0 || i == len(keys)-1 || len(group) > 1 || !store.PersonalMemoryUsable(rec, now) {
			if err := w.advanceDreamCursor(ctx, cursor, key); err != nil {
				return errors.Join(append(failures, err)...)
			}
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if run.MergedCount+run.ArchivedCount == 0 {
		return skipDreamRun(run, "没有需要归档或合并的笔记")
	}
	return nil
}
