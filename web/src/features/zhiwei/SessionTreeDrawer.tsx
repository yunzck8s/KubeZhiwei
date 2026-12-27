// 会话树抽屉（P3-4）：查看分支祖先链，支持「派生新个人会话 (fork)」与带 CAS 的「原地切换 (switch)」。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ArrowRightLeft, Check, GitBranch, GitFork, RefreshCw } from 'lucide-react'
import {
  branchSession,
  getSessionTree,
  isBranchConflictError,
  isLegacyReadonlyError,
  isTurnActiveError,
  resolveForkedSessionId,
} from '../../api/aiSessionsP3.ts'
import type {
  SessionBranchRequest,
  SessionBranchResponse,
  SessionTreeNode,
  SessionTreeResponse,
} from '../../api/aiSessionsP3.ts'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { CdsButton, EmptyState, Loading, Mono } from '../../components/ui'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { ZwButton } from './ui/primitives'

interface TreeRow {
  node: SessionTreeNode
  depth: number
}

function buildOrderedTreeRows(nodes: ReadonlyArray<SessionTreeNode>): TreeRow[] {
  const byId = new Map<string, SessionTreeNode>()
  const childrenMap = new Map<string, SessionTreeNode[]>()
  for (const n of nodes) {
    byId.set(n.entry_id, n)
  }
  const roots: SessionTreeNode[] = []
  for (const n of nodes) {
    if (!n.parent_id || !byId.has(n.parent_id) || n.parent_id === n.entry_id) {
      roots.push(n)
    } else {
      const list = childrenMap.get(n.parent_id) ?? []
      list.push(n)
      childrenMap.set(n.parent_id, list)
    }
  }
  const sortBySeq = (a: SessionTreeNode, b: SessionTreeNode) => a.seq - b.seq
  const orderedRoots = roots.toSorted(sortBySeq)
  const out: TreeRow[] = []
  const visited = new Set<string>()
  const visit = (node: SessionTreeNode, depth: number) => {
    if (visited.has(node.entry_id)) return
    visited.add(node.entry_id)
    out.push({ node, depth })
    const children = (childrenMap.get(node.entry_id) ?? []).toSorted(sortBySeq)
    for (const child of children) {
      visit(child, Math.min(depth + 1, 6))
    }
  }
  for (const root of orderedRoots) visit(root, 0)
  for (const n of nodes.toSorted(sortBySeq)) visit(n, 0)
  return out
}

function roleLabel(node: SessionTreeNode): string {
  const raw = (node.role || node.entry_type || '').toLowerCase()
  if (raw === 'user') return '用户'
  if (raw === 'assistant') return '助手'
  if (raw === 'tool' || raw === 'tool_result') return '工具'
  if (raw === 'compaction') return '摘要'
  return node.role || node.entry_type || '条目'
}

export interface SessionTreeDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  sessionId: string
  readOnly?: boolean
  loadTreeFn?: (sessionId: string) => Promise<SessionTreeResponse>
  branchFn?: (sessionId: string, body: SessionBranchRequest) => Promise<SessionBranchResponse>
  onForked?: (newSessionId: string) => void
  onSwitched?: (res: SessionBranchResponse) => void
}

export function SessionTreeDrawer({
  open,
  onOpenChange,
  sessionId,
  readOnly = false,
  loadTreeFn = getSessionTree,
  branchFn = branchSession,
  onForked,
  onSwitched,
}: SessionTreeDrawerProps) {
  const [tree, setTree] = useState<SessionTreeResponse | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<{ kind: 'conflict' | 'turn_active' | 'other'; message: string } | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [confirmSwitchId, setConfirmSwitchId] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState<'fork' | 'switch' | null>(null)

  const latestSessionRef = useRef(sessionId)
  useEffect(() => {
    latestSessionRef.current = sessionId
  }, [sessionId])

  const loadTree = useCallback(async (sid: string) => {
    if (!sid) return
    setLoading(true)
    setError(null)
    try {
      const res = await loadTreeFn(sid)
      if (latestSessionRef.current !== sid) return
      setTree(res)
      setSelectedId((prev) =>
        prev && res.nodes.some((n) => n.entry_id === prev) ? prev : res.active_leaf_entry_id ?? res.nodes[0]?.entry_id ?? null,
      )
    } catch (e) {
      if (latestSessionRef.current !== sid) return
      setError((e as Error).message || '加载会话分支树失败')
    } finally {
      if (latestSessionRef.current === sid) setLoading(false)
    }
  }, [loadTreeFn])

  useEffect(() => {
    if (!open || !sessionId) return
    let alive = true
    Promise.resolve().then(() => {
      if (!alive) return
      setActionError(null)
      setNotice(null)
      setConfirmSwitchId(null)
      return loadTree(sessionId)
    })
    return () => {
      alive = false
    }
  }, [open, sessionId, loadTree])

  const rows = useMemo(() => buildOrderedTreeRows(tree?.nodes ?? []), [tree])
  const ancestorSet = useMemo(() => new Set(tree?.active_ancestor_ids ?? []), [tree])
  const selectedNode = useMemo(
    () => (tree?.nodes ?? []).find((n) => n.entry_id === selectedId) ?? null,
    [tree, selectedId],
  )

  const runBranch = async (mode: 'fork' | 'switch') => {
    if (!tree || !selectedNode || readOnly || submitting) return
    const reqSid = sessionId
    setSubmitting(mode)
    setActionError(null)
    setNotice(null)
    try {
      const body: SessionBranchRequest =
        mode === 'fork'
          ? { mode: 'fork', entry_id: selectedNode.entry_id }
          : {
              mode: 'switch',
              entry_id: selectedNode.entry_id,
              expected_leaf: tree.active_leaf_entry_id,
              revision: tree.branch_revision,
            }
      const res = await branchFn(reqSid, body)
      if (latestSessionRef.current !== reqSid) return
      setConfirmSwitchId(null)
      if (mode === 'fork') {
        const nextId = resolveForkedSessionId(res)
        setNotice(nextId ? `已派生新个人会话：${nextId}（原会话未修改）` : '已派生新个人会话（原会话未修改）')
        if (nextId) onForked?.(nextId)
      } else {
        setNotice('已切换活跃分支叶节点，工作区文件保持不变（如需恢复文件请打开「检查点」）')
        onSwitched?.(res)
        await loadTree(reqSid)
      }
    } catch (e) {
      if (latestSessionRef.current !== reqSid) return
      if (isTurnActiveError(e)) {
        setActionError({
          kind: 'turn_active',
          message: '409 当前回合仍在执行（turn_active），请先停止生成后再切换分支。',
        })
      } else if (isLegacyReadonlyError(e)) {
        setActionError({
          kind: 'other',
          message: '旧版 Claude 只读会话不支持分支操作。',
        })
      } else if (isBranchConflictError(e)) {
        setActionError({
          kind: 'conflict',
          message: '409 分支版本冲突（branch_conflict）：另一标签页已切换叶节点，请刷新后重试。',
        })
      } else {
        setActionError({ kind: 'other', message: (e as Error).message || '分支操作失败' })
      }
    } finally {
      if (latestSessionRef.current === reqSid) setSubmitting(null)
    }
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" width={520} data-cds="SessionTreeDrawer" aria-label="会话分支树">
        <SheetHeader
          extra={
            <ZwButton
              size="xxs"
              variant="ghost"
              onClick={() => void loadTree(sessionId)}
            >
              <RefreshCw size={12} aria-hidden="true" />
              刷新
            </ZwButton>
          }
        >
          <SheetTitle className="flex items-center gap-1.5">
            <GitBranch size={15} aria-hidden="true" className="text-[var(--cds-interact-text)]" />
            <span>会话分支树</span>
          </SheetTitle>
          <SheetDescription>
            分支切换仅更改对话上下文，不会回滚工作区文件或已执行的外部运维动作。
          </SheetDescription>
        </SheetHeader>

        <SheetBody className="flex flex-col gap-3">
          {tree && (
            <div className="flex flex-wrap items-center gap-2 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3 py-2 text-caption tabular-nums text-[var(--cds-text-secondary)]">
              <span>节点 {tree.nodes.length}</span>
              <span>·</span>
              <span>修订 v{tree.branch_revision}</span>
              {tree.branched ? <Badge tone="interact" size="sm">已分叉</Badge> : <Badge size="sm">线性</Badge>}
              {tree.active_leaf_entry_id && (
                <>
                  <span>·</span>
                  <span>
                    当前叶 <Mono>{tree.active_leaf_entry_id}</Mono>
                  </span>
                </>
              )}
            </div>
          )}

          {error && (
            <Alert
              tone="error"
              showIcon
              title={error}
              action={
                <ZwButton size="xxs" variant="secondary" onClick={() => void loadTree(sessionId)}>
                  重试
                </ZwButton>
              }
            />
          )}

          {actionError && (
            <Alert
              tone="warning"
              showIcon
              data-branch-error={actionError.kind}
              title={actionError.message}
              action={
                actionError.kind === 'conflict' ? (
                  <ZwButton
                    size="xxs"
                    variant="secondary"
                    onClick={() => {
                      setActionError(null)
                      void loadTree(sessionId)
                    }}
                  >
                    刷新分支树
                  </ZwButton>
                ) : undefined
              }
            />
          )}

          {notice && <Alert tone="success" showIcon title={notice} />}

          {loading ? (
            <Loading label="加载分支节点…" />
          ) : rows.length === 0 ? (
            <EmptyState title="暂无分支节点" hint="该会话尚未产生可分叉的持久化步骤。" />
          ) : (
            <div className="flex flex-col gap-1.5" role="listbox" aria-label="分支节点列表">
              {rows.map(({ node, depth }) => {
                const isLeaf = tree?.active_leaf_entry_id === node.entry_id
                const isAncestor = ancestorSet.has(node.entry_id)
                const isSelected = selectedId === node.entry_id
                return (
                  <button
                    key={node.entry_id}
                    type="button"
                    role="option"
                    aria-selected={isSelected}
                    onClick={() => {
                      setSelectedId(node.entry_id)
                      setConfirmSwitchId(null)
                    }}
                    style={{ marginLeft: depth * 16 }}
                    className={[
                      'flex flex-col gap-1 rounded-[var(--cds-radius)] px-3 py-2 text-left border-0 cursor-pointer transition-colors',
                      isSelected
                        ? 'bg-[var(--cds-tint-interact)] text-[var(--cds-text-primary)]'
                        : isAncestor
                          ? 'bg-[var(--cds-surface-3)] text-[var(--cds-text-primary)] hover:bg-[var(--cds-surface-4)]'
                          : 'bg-[var(--cds-surface-3)] opacity-75 text-[var(--cds-text-secondary)] hover:opacity-100',
                    ].join(' ')}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge tone={node.role === 'user' ? 'info' : 'neutral'} size="sm">
                          {roleLabel(node)}
                        </Badge>
                        <Mono className="text-caption">{node.entry_id}</Mono>
                        <span className="text-caption tabular-nums text-[var(--cds-text-muted)]">#{node.seq}</span>
                      </div>
                      <div className="flex items-center gap-1">
                        {isLeaf && (
                          <Badge tone="success" size="sm" icon={<Check size={10} aria-hidden="true" />}>
                            活跃叶
                          </Badge>
                        )}
                        {!isLeaf && isAncestor && (
                          <Badge tone="interact" size="sm">主链</Badge>
                        )}
                      </div>
                    </div>
                    {node.summary && (
                      <div className="text-footnote text-[var(--cds-text-secondary)] truncate">{node.summary}</div>
                    )}
                    {node.created_at && (
                      <div className="text-caption tabular-nums text-[var(--cds-text-muted)]">{node.created_at}</div>
                    )}
                  </button>
                )
              })}
            </div>
          )}

          {confirmSwitchId && selectedNode && confirmSwitchId === selectedNode.entry_id && (
            <Alert
              tone="warning"
              showIcon
              title={`确认将当前会话活跃叶切换至 ${selectedNode.entry_id}？`}
              description={`提交 expected_leaf=${tree?.active_leaf_entry_id ?? 'null'}、revision=${tree?.branch_revision ?? 1} 进行 CAS 校验；不回滚工作区文件。`}
              action={
                <div className="flex gap-1.5">
                  <CdsButton
                    size="xxs"
                    variant="primary"
                    loading={submitting === 'switch'}
                    onClick={() => void runBranch('switch')}
                  >
                    确认切换
                  </CdsButton>
                  <ZwButton size="xxs" variant="ghost" onClick={() => setConfirmSwitchId(null)}>
                    取消
                  </ZwButton>
                </div>
              }
            />
          )}
        </SheetBody>

        <SheetFooter>
          <ZwButton variant="secondary" onClick={() => onOpenChange(false)}>
            关闭
          </ZwButton>
          <CdsButton
            variant="tinted"
            loading={submitting === 'fork'}
            disabled={readOnly || !selectedNode || Boolean(submitting) || undefined}
            icon={<GitFork size={13} aria-hidden="true" />}
            onClick={() => void runBranch('fork')}
          >
            派生新会话
          </CdsButton>
          <CdsButton
            variant="primary"
            disabled={
              readOnly ||
              !selectedNode ||
              selectedNode.entry_id === tree?.active_leaf_entry_id ||
              Boolean(submitting) ||
              undefined
            }
            icon={<ArrowRightLeft size={13} aria-hidden="true" />}
            onClick={() => selectedNode && setConfirmSwitchId(selectedNode.entry_id)}
          >
            切换至此分支
          </CdsButton>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
