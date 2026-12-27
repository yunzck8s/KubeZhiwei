// 工作区检查点 Diff 与恢复弹窗（P3-5）。
// 始终显著提示：恢复仅限工作区文件，绝不撤销 K8s / 宿主机 / 企微通知 / 自愈操作。
import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertTriangle, Camera, FileDiff, RefreshCw, RotateCcw } from 'lucide-react'
import {
  createSessionCheckpoint,
  diffSessionCheckpoint,
  formatBytesCompact,
  formatSkippedItem,
  isHashConflictError,
  listSessionCheckpoints,
  resolveExpectedHashes,
  resolveProtectionCheckpointId,
  restoreSessionCheckpoint,
} from '../../api/aiSessionsP3.ts'
import type {
  CheckpointDiffResponse,
  CheckpointListResponse,
  CheckpointRestoreRequest,
  CheckpointRestoreResponse,
  WorkspaceCheckpoint,
} from '../../api/aiSessionsP3.ts'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '../../components/ui/dialog'
import { ZwButton } from './ui/primitives'

export interface CheckpointRestoreModalProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  sessionId: string
  readOnly?: boolean
  listFn?: (sessionId: string) => Promise<CheckpointListResponse>
  createFn?: (sessionId: string) => Promise<WorkspaceCheckpoint>
  diffFn?: (sessionId: string, checkpointId: string) => Promise<CheckpointDiffResponse>
  restoreFn?: (
    sessionId: string,
    checkpointId: string,
    body: CheckpointRestoreRequest,
  ) => Promise<CheckpointRestoreResponse>
}

export function CheckpointRestoreModal({
  open,
  onOpenChange,
  sessionId,
  readOnly = false,
  listFn = listSessionCheckpoints,
  createFn = createSessionCheckpoint,
  diffFn = diffSessionCheckpoint,
  restoreFn = restoreSessionCheckpoint,
}: CheckpointRestoreModalProps) {
  const [items, setItems] = useState<WorkspaceCheckpoint[]>([])
  const [caps, setCaps] = useState<{ maxCheckpoints?: number; maxBytes?: number }>({})
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [diff, setDiff] = useState<CheckpointDiffResponse | null>(null)
  const [diffLoading, setDiffLoading] = useState(false)
  const [creating, setCreating] = useState(false)
  const [restoring, setRestoring] = useState(false)
  const [confirmed, setConfirmed] = useState(false)
  const [actionError, setActionError] = useState<{ kind: 'hash_conflict' | 'other'; message: string } | null>(null)
  const [restoreResult, setRestoreResult] = useState<CheckpointRestoreResponse | null>(null)

  const latestSessionRef = useRef(sessionId)
  useEffect(() => {
    latestSessionRef.current = sessionId
  }, [sessionId])

  const loadList = useCallback(async (sid: string) => {
    if (!sid) return
    setLoading(true)
    setLoadError(null)
    try {
      const res = await listFn(sid)
      if (latestSessionRef.current !== sid) return
      setItems(res.items ?? [])
      setCaps({ maxCheckpoints: res.max_checkpoints, maxBytes: res.max_bytes })
    } catch (e) {
      if (latestSessionRef.current !== sid) return
      setLoadError((e as Error).message || '加载工作区检查点失败')
    } finally {
      if (latestSessionRef.current === sid) setLoading(false)
    }
  }, [listFn])

  useEffect(() => {
    if (!open || !sessionId) return
    let alive = true
    Promise.resolve().then(() => {
      if (!alive) return
      setSelectedId(null)
      setDiff(null)
      setConfirmed(false)
      setActionError(null)
      setRestoreResult(null)
      return loadList(sessionId)
    })
    return () => {
      alive = false
    }
  }, [open, sessionId, loadList])

  const handleCreate = async () => {
    if (!sessionId || readOnly || creating) return
    const reqSid = sessionId
    setCreating(true)
    setActionError(null)
    try {
      await createFn(reqSid)
      if (latestSessionRef.current !== reqSid) return
      await loadList(reqSid)
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      setActionError({ kind: 'other', message: (e as Error).message || '创建检查点失败' })
    } finally {
      if (latestSessionRef.current === reqSid) setCreating(false)
    }
  }

  const handlePreviewDiff = async (checkpointId: string) => {
    if (!sessionId || diffLoading) return
    const reqSid = sessionId
    setSelectedId(checkpointId)
    setDiff(null)
    setConfirmed(false)
    setActionError(null)
    setRestoreResult(null)
    setDiffLoading(true)
    try {
      const res = await diffFn(reqSid, checkpointId)
      if (latestSessionRef.current !== reqSid) return
      setDiff(res)
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      setActionError({ kind: 'other', message: (e as Error).message || '生成 Diff 预览失败' })
    } finally {
      if (latestSessionRef.current === reqSid) setDiffLoading(false)
    }
  }

  const handleRestore = async () => {
    if (!sessionId || !diff || !confirmed || readOnly || restoring) return
    const reqSid = sessionId
    const expectedHashes = resolveExpectedHashes(diff)
    setRestoring(true)
    setActionError(null)
    try {
      const res = await restoreFn(reqSid, diff.checkpoint_id, {
        confirm: true,
        expected_hashes: expectedHashes,
      })
      if (latestSessionRef.current !== reqSid) return
      setRestoreResult(res)
      setConfirmed(false)
      await loadList(reqSid)
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      if (isHashConflictError(e)) {
        setActionError({
          kind: 'hash_conflict',
          message: '409 文件哈希冲突（hash_conflict）：目标文件已被修改，已中止恢复。请重新预览 Diff 后确认。',
        })
      } else {
        setActionError({ kind: 'other', message: (e as Error).message || '恢复工作区文件失败' })
      }
    } finally {
      if (latestSessionRef.current === reqSid) setRestoring(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent width={720} data-cds="CheckpointRestoreModal" aria-label="工作区检查点">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-1.5">
            <FileDiff size={15} aria-hidden="true" className="text-[var(--cds-interact-text)]" />
            <span>工作区检查点与文件恢复</span>
          </DialogTitle>
          <DialogDescription>
            预览变更 Diff 并按哈希校验恢复工作区文件；恢复前会自动创建保护快照。
            {caps.maxCheckpoints ? ` 上限 ${caps.maxCheckpoints} 个` : ''}
            {caps.maxBytes ? ` / ${formatBytesCompact(caps.maxBytes)}` : ''}
          </DialogDescription>
        </DialogHeader>

        <DialogBody className="flex flex-col gap-3">
          <Alert
            tone="warning"
            showIcon
            data-cds="CheckpointNonRollbackBanner"
            title="外部操作不会随文件恢复撤销"
            description="此功能仅恢复会话工作区文件，不会回滚已执行的 K8s 变更、宿主机命令、企微通知或受控自愈操作。集群回滚请使用受审工具另行处理。"
          />

          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-footnote text-[var(--cds-text-tertiary)] tabular-nums">
              共 {items.length} 个检查点
            </span>
            <div className="flex items-center gap-2">
              <ZwButton
                size="xxs"
                variant="secondary"
                onClick={() => void loadList(sessionId)}
              >
                <RefreshCw size={12} aria-hidden="true" />
                刷新
              </ZwButton>
              <CdsButton
                size="xxs"
                variant="tinted"
                loading={creating}
                disabled={readOnly || creating || undefined}
                icon={<Camera size={12} aria-hidden="true" />}
                onClick={() => void handleCreate()}
              >
                创建快照
              </CdsButton>
            </div>
          </div>

          {loadError && <Alert tone="error" showIcon title={loadError} />}

          {actionError && (
            <Alert
              tone={actionError.kind === 'hash_conflict' ? 'error' : 'warning'}
              showIcon
              data-checkpoint-error={actionError.kind}
              title={actionError.message}
              action={
                actionError.kind === 'hash_conflict' && selectedId ? (
                  <ZwButton
                    size="xxs"
                    variant="secondary"
                    onClick={() => void handlePreviewDiff(selectedId)}
                  >
                    重新预览 Diff
                  </ZwButton>
                ) : undefined
              }
            />
          )}

          {restoreResult && (
            <Alert
              tone="success"
              showIcon
              title={`已恢复 ${restoreResult.restored_paths.length} 个文件`}
              description={
                <span>
                  {resolveProtectionCheckpointId(restoreResult) && (
                    <>保护快照：<Mono>{resolveProtectionCheckpointId(restoreResult)}</Mono> · </>
                  )}
                  提醒：外部 K8s / 宿主机 / 企微通知 / 自愈操作未被撤销。
                </span>
              }
            />
          )}

          {loading ? (
            <Loading label="加载检查点列表…" />
          ) : items.length === 0 ? (
            <EmptyState title="暂无检查点" hint="在工作区编辑或手动点击「创建快照」后将在此列出。" />
          ) : (
            <div className="flex flex-col gap-2 max-h-52 overflow-y-auto">
              {items.map((cp) => {
                const isSelected = selectedId === cp.checkpoint_id
                return (
                  <div
                    key={cp.checkpoint_id}
                    data-checkpoint-id={cp.checkpoint_id}
                    className={[
                      'flex flex-col gap-1.5 rounded-[var(--cds-radius)] px-3 py-2.5',
                      isSelected ? 'bg-[var(--cds-tint-interact)]' : 'bg-[var(--cds-surface-3)]',
                    ].join(' ')}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                        <Mono className="text-footnote font-semibold text-[var(--cds-text-primary)]">
                          {cp.checkpoint_id}
                        </Mono>
                        {cp.partial && (
                          <Badge tone="warning" size="sm" icon={<AlertTriangle size={10} aria-hidden="true" />}>
                            部分快照 (partial)
                          </Badge>
                        )}
                        {cp.source_tool && <Badge size="sm">{cp.source_tool}</Badge>}
                        <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">
                          {(cp.manifest ?? []).length} 个文件 · {formatBytesCompact(cp.total_bytes)}
                        </span>
                      </div>
                      <ZwButton
                        size="xxs"
                        variant={isSelected ? 'primary' : 'tinted'}
                        loading={diffLoading && isSelected}
                        onClick={() => void handlePreviewDiff(cp.checkpoint_id)}
                      >
                        预览 Diff
                      </ZwButton>
                    </div>
                    <div className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                      {cp.created_at}
                      {cp.entry_id ? <> · 条目 <Mono>{cp.entry_id}</Mono></> : null}
                    </div>
                    {cp.skipped && cp.skipped.length > 0 && (
                      <div className="rounded-[var(--cds-radius)] bg-[var(--cds-tint-warning)] px-2.5 py-1.5 text-caption text-[var(--cds-text-secondary)]">
                        <span className="font-medium text-[var(--cds-warning)]">已跳过 {cp.skipped.length} 项：</span>
                        {cp.skipped.map((sk) => {
                          const item = formatSkippedItem(sk)
                          return (
                            <span key={item.key} className="ml-2">
                              <Mono>{item.path}</Mono>{item.reason ? `（${item.reason}）` : ''}
                            </span>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          )}

          {diffLoading && <Loading label="正在计算文件 Diff…" />}

          {diff && (
            <div data-cds="CheckpointDiffPreview" className="flex flex-col gap-2 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">
                  Diff 预览：<Mono>{diff.checkpoint_id}</Mono>
                </span>
                {diff.partial && <Badge tone="warning" size="sm">部分快照</Badge>}
              </div>
              {diff.files.length === 0 ? (
                <div className="text-footnote text-[var(--cds-text-tertiary)]">当前工作区与该检查点无差异。</div>
              ) : (
                <div className="flex flex-col gap-2 max-h-56 overflow-y-auto">
                  {diff.files.map((f) => {
                    const fileAction = f.action || f.status || 'modify'
                    const isRedacted = Boolean(f.sensitive_redacted || f.redacted || diff.redacted)
                    return (
                      <div key={f.path} className="flex flex-col gap-1">
                        <div className="flex flex-wrap items-center gap-1.5 text-caption">
                          <Badge size="sm" tone={fileAction === 'delete' ? 'error' : fileAction === 'create' ? 'success' : 'info'}>
                            {fileAction}
                          </Badge>
                          <Mono className="text-[var(--cds-text-primary)]">{f.path}</Mono>
                          {f.conflict && <Badge size="sm" tone="error">哈希冲突</Badge>}
                          {isRedacted && <Badge size="sm" tone="warning">已脱敏</Badge>}
                        </div>
                        <pre className="m-0 max-h-32 overflow-auto rounded-[var(--cds-radius)] bg-[var(--cds-surface-0)] px-2.5 py-2 font-mono text-caption text-[var(--cds-text-secondary)] whitespace-pre-wrap break-all">
                          {f.diff || '（无文本差异）'}
                        </pre>
                      </div>
                    )
                  })}
                </div>
              )}

              {!readOnly && diff.files.length > 0 && (
                <label className="mt-1 flex cursor-pointer items-start gap-2 text-footnote text-[var(--cds-text-secondary)]">
                  <input
                    type="checkbox"
                    checked={confirmed}
                    onChange={(e) => setConfirmed(e.target.checked)}
                    className="mt-0.5"
                  />
                  <span>
                    我已核对以上 Diff，并知晓仅恢复工作区文件（外部 K8s / 宿主机 / 企微通知 / 自愈操作不会被撤销）。
                  </span>
                </label>
              )}
            </div>
          )}
        </DialogBody>

        <DialogFooter>
          <ZwButton variant="secondary" onClick={() => onOpenChange(false)}>
            关闭
          </ZwButton>
          <CdsButton
            variant="danger"
            loading={restoring}
            disabled={readOnly || !diff || diff.files.length === 0 || !confirmed || restoring || undefined}
            icon={<RotateCcw size={13} aria-hidden="true" />}
            onClick={() => void handleRestore()}
          >
            确认恢复文件
          </CdsButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
