import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Ban, BookmarkCheck, CheckCircle2, Pencil, Plus, RefreshCw, ShieldAlert, Trash2 } from 'lucide-react'
import { quarantineTroubleshootingExperience, recordExperienceFeedback } from '../../../api/aiMemory.ts'
import {
  createTroubleshootingExperience,
  deleteTroubleshootingExperience,
  deprecateTroubleshootingExperience,
  listTroubleshootingExperiences,
  publishTroubleshootingExperience,
  updateTroubleshootingExperience,
} from '../../../api/ai'
import type { ExperienceStatus, TroubleshootingExperience } from '../../../api/ai'
import { ApiError } from '../../../api/client'
import {
  ConfirmationDialog,
  EmptyState,
  ErrorState,
  ReadonlyDisabled,
  SegmentedControl,
  useCdsConfirm,
  WriteOnly,
} from '../../../components/ui'
import { Combobox } from '../../../components/ui/combobox'
import { Input } from '../../../components/ui/input'
import { Select } from '../../../components/ui/select'
import { Textarea } from '../../../components/ui/textarea'
import { useMessage } from '../../../components/ui/use-message'
import { useDebouncedValue } from '../../../hooks/useDebouncedValue'
import { formatTime } from '../../../lib/format'
import {
  ZwBadge,
  ZwButton,
  ZwCard,
  ZwCardContent,
  ZwCardDescription,
  ZwCardHeader,
  ZwCardTitle,
  ZwSkeleton,
} from '../ui/primitives'
import { SearchBox } from './SearchBox'

const EXPERIENCE_STATUS_META: Record<ExperienceStatus, { label: string; tone: 'warning' | 'success' | 'neutral' | 'error' }> = {
  draft: { label: '待确认草稿', tone: 'warning' },
  published: { label: '已发布全局库', tone: 'success' },
  quarantined: { label: '已隔离', tone: 'error' },
  deprecated: { label: '已废弃', tone: 'neutral' },
}

/** 「全部分类」在 Select 里的选项值（categoryFilter 状态里仍是空字符串，请求参数不变） */
const ALL_CATEGORIES = '__all__'

const SUGGESTED_EXP_CATEGORIES = ['pod', 'network', 'storage', 'middleware', 'node', 'ingress', 'jvm', 'general']

const EXP_CATEGORY_LABEL: Record<string, string> = {
  pod: 'Pod 与容器',
  network: '网络与连通性',
  storage: '存储与持久卷',
  middleware: '中间件与数据库',
  node: '宿主机与节点',
  ingress: '入口与网关路由',
  jvm: 'JVM 与运行时',
  general: '通用排障',
  oom: 'OOM 内存溢出',
  scheduling: '调度与亲和性',
  database: '数据库',
  performance: '性能调优',
}

export function TroubleshootingExperienceSection({
  canManageAdmin,
  currentUserId = '',
  onRecordReference = recordExperienceFeedback,
}: {
  canManageAdmin: boolean
  currentUserId?: string
  onRecordReference?: typeof recordExperienceFeedback
}) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [items, setItems] = useState<TroubleshootingExperience[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [now, setNow] = useState(Date.now)
  const [loading, setLoading] = useState(true)
  const [reloadTick, setReloadTick] = useState(0)

  const [statusFilter, setStatusFilter] = useState<'all' | ExperienceStatus>('all')
  const [categoryFilter, setCategoryFilter] = useState<string>('')
  const [keyword, setKeyword] = useState('')
  const debouncedKw = useDebouncedValue(keyword, 220)

  const [editor, setEditor] = useState<{
    id?: string
    revision?: number
    title: string
    category: string
    cluster_scope: string
    namespace_scope: string
    applicability: string
    verification_steps: string
    symptoms: string
    root_cause: string
    resolution: string
    tags: string[]
    status: ExperienceStatus
  } | null>(null)
  const [saving, setSaving] = useState(false)
  const [quarantineTarget, setQuarantineTarget] = useState<TroubleshootingExperience | null>(null)
  const [quarantineReason, setQuarantineReason] = useState('')
  const [quarantineSubmitted, setQuarantineSubmitted] = useState(false)
  const reasonInvalid = quarantineSubmitted && !quarantineReason.trim()
  const reasonRef = useRef<HTMLTextAreaElement>(null)
  const reasonId = useId()
  const [quarantining, setQuarantining] = useState(false)
  const [citingId, setCitingId] = useState('')
  const pendingCitations = useRef(new Map<string, string>())

  const triggerReload = () => {
    setLoading(true)
    setError(null)
    setReloadTick((t) => t + 1)
  }

  useEffect(() => {
    let alive = true
    listTroubleshootingExperiences({
      status: statusFilter === 'all' ? undefined : statusFilter,
      category: categoryFilter || undefined,
      q: debouncedKw.trim() || undefined,
    })
      .then((res) => {
        if (!alive) return
        setItems(res ?? [])
        setNow(Date.now())
        setError(null)
        setLoading(false)
      })
      .catch((e: Error) => {
        if (!alive) return
        setError(e.message)
        setLoading(false)
      })
    return () => {
      alive = false
    }
  }, [statusFilter, categoryFilter, debouncedKw, reloadTick])

  const categoryOptions = useMemo(() => {
    const set = new Set<string>(SUGGESTED_EXP_CATEGORIES)
    for (const exp of items ?? []) {
      if (exp.category?.trim()) set.add(exp.category.trim())
    }
    return [
      { value: ALL_CATEGORIES, label: '全部分类' },
      ...Array.from(set).toSorted().map((c) => ({ value: c, label: EXP_CATEGORY_LABEL[c] ?? c })),
    ]
  }, [items])

  const openCreate = () => {
    setEditor({
      title: '',
      category: 'pod',
      cluster_scope: '',
      namespace_scope: '',
      applicability: '',
      verification_steps: '',
      symptoms: '',
      root_cause: '',
      resolution: '',
      tags: [],
      status: 'draft',
    })
  }

  const openEdit = (exp: TroubleshootingExperience) => {
    setEditor({
      id: exp.id,
      revision: exp.revision,
      title: exp.title,
      category: exp.category || 'general',
      cluster_scope: exp.cluster_scope || '',
      namespace_scope: exp.namespace_scope || '',
      applicability: exp.applicability || '',
      verification_steps: exp.verification_steps || '',
      symptoms: exp.symptoms || '',
      root_cause: exp.root_cause || '',
      resolution: exp.resolution || '',
      tags: exp.tags ?? [],
      status: exp.status,
    })
  }

  const editorStatus = editor ? (EXPERIENCE_STATUS_META[editor.status] ?? EXPERIENCE_STATUS_META.draft) : null

  const submitEditor = async () => {
    if (!editor) return
    if (!editor.title.trim()) {
      message.warning('请填写经验标题')
      return
    }
    if (editor.id && !editor.revision) return
    const content = {
      title: editor.title.trim(),
      category: editor.category.trim() || 'general',
      cluster_scope: editor.cluster_scope.trim(),
      namespace_scope: editor.namespace_scope.trim(),
      applicability: editor.applicability.trim(),
      verification_steps: editor.verification_steps.trim(),
      symptoms: editor.symptoms.trim(),
      root_cause: editor.root_cause.trim(),
      resolution: editor.resolution.trim(),
      tags: editor.tags,
    }
    setSaving(true)
    try {
      if (editor.id && editor.revision) {
        await updateTroubleshootingExperience(editor.id, { ...content, expected_revision: editor.revision })
        message.success('已更新排障经验')
      } else {
        await createTroubleshootingExperience(content)
        message.success('已保存排障经验草稿')
      }
      setEditor(null)
      triggerReload()
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        triggerReload()
        message.error('经验已变更，请关闭编辑框并打开最新版本')
      } else {
        message.error((e as Error).message)
      }
    } finally {
      setSaving(false)
    }
  }

  const handleTransitionError = (e: unknown) => {
    message.error((e as Error).message)
    if (e instanceof ApiError && e.status === 409) triggerReload()
  }

  const handlePublish = async (exp: TroubleshootingExperience) => {
    const revision = exp.revision
    if (!revision) return
    try {
      await publishTroubleshootingExperience(exp.id, revision)
      message.success(
        exp.status === 'quarantined'
          ? `已解除隔离并重新发布「${exp.title}」`
          : `已将「${exp.title}」发布到全局经验库`,
      )
      triggerReload()
    } catch (e) {
      handleTransitionError(e)
    }
  }

  const submitQuarantine = async () => {
    if (!quarantineTarget?.revision) return
    const reason = quarantineReason.trim()
    if (!reason) {
      setQuarantineSubmitted(true)
      reasonRef.current?.focus()
      return
    }
    setQuarantining(true)
    try {
      await quarantineTroubleshootingExperience(quarantineTarget.id, {
        expected_revision: quarantineTarget.revision,
        reason,
      })
      message.success(`已隔离经验「${quarantineTarget.title}」`)
      setQuarantineTarget(null)
      setQuarantineReason('')
      triggerReload()
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setQuarantineTarget(null)
        setQuarantineReason('')
      }
      handleTransitionError(e)
    } finally {
      setQuarantining(false)
    }
  }

  const handleMarkReference = async (exp: TroubleshootingExperience) => {
    if (citingId || !exp.revision) return
    const key = `${exp.id}:${exp.revision}`
    setCitingId(exp.id)
    try {
      // 只在一次手动操作结束后换 ID。响应丢失时重试沿用同一去重键，HTTP 环境也可用。
      const turnId = pendingCitations.current.get(key) ??
        `manual-${crypto.getRandomValues(new Uint32Array(4)).join('-')}`
      pendingCitations.current.set(key, turnId)
      const res = await onRecordReference(exp.id, { event_type: 'cite', turn_id: turnId, expected_revision: exp.revision })
      if (typeof res?.recorded !== 'boolean') throw new Error('无法确认引用是否生效，请重试')
      pendingCitations.current.delete(key)
      triggerReload()
      if (!res.recorded) {
        message.info(`「${exp.title}」的引用已记录，未重复计数`)
        return
      }
      message.success(`已标记引用${res.renewed ? '并续期' : ''}「${exp.title}」`)
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) triggerReload()
      message.error((e as Error).message || '标记引用失败')
    } finally {
      setCitingId('')
    }
  }

  const handleDeprecate = (exp: TroubleshootingExperience) => {
    const revision = exp.revision
    if (!revision) return
    confirm({
      title: `废弃经验「${exp.title}」？`,
      description: '废弃后智能体将停止召回此条目，但历史记录仍会保留。',
      confirmLabel: '确认废弃',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deprecateTroubleshootingExperience(exp.id, revision)
          message.success('已标记为废弃')
          triggerReload()
        } catch (e) {
          handleTransitionError(e)
        }
      },
    })
  }

  const handleDelete = (exp: TroubleshootingExperience) => {
    const revision = exp.revision
    if (!revision) return
    confirm({
      title: `删除排障经验「${exp.title}」？`,
      description: '删除后不可恢复，请确认是否彻底移除。',
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteTroubleshootingExperience(exp.id, revision)
          message.success('已删除')
          triggerReload()
        } catch (e) {
          handleTransitionError(e)
        }
      },
    })
  }

  if (error && !items) return <ErrorState message={error} retry={triggerReload} />

  return (
    <div className="flex flex-col gap-3 min-w-0">
      {error && <ErrorState message={error} retry={triggerReload} />}
      <ZwCard>
        <ZwCardHeader className="flex-wrap">
          <div className="min-w-0 flex-[1_1_18rem]">
            <div className="flex flex-wrap items-center gap-2">
              <ZwCardTitle>全局排障经验库</ZwCardTitle>
              <ZwBadge tone="info">自动脱敏 · 团队共享</ZwBadge>
            </div>
            <ZwCardDescription className="mt-1">
              发布前请复核现象、适用范围、根因、方案和验证步骤，并确认内容已脱敏。
            </ZwCardDescription>
          </div>
          <div className="flex items-center gap-2">
            <ZwButton variant="secondary" size="sm" disabled={loading} onClick={triggerReload}>
              <RefreshCw size={14} aria-hidden="true" className={loading ? 'animate-spin motion-reduce:animate-none' : undefined} />
              刷新
            </ZwButton>
            <WriteOnly perm={['agent.chat', 'agent.settings.manage']} namespace="">
            <ZwButton variant="primary" size="sm" onClick={openCreate}>
              <Plus size={14} aria-hidden="true" />
              新增经验
            </ZwButton>
            </WriteOnly>
          </div>
        </ZwCardHeader>
        <ZwCardContent className="flex flex-col gap-3">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="max-w-full overflow-x-auto">
            <SegmentedControl<'all' | ExperienceStatus>
              size="sm"
              value={statusFilter}
              onChange={(v) => {
                setLoading(true)
                setStatusFilter(v)
              }}
              options={[
                { value: 'all', label: '全部' },
                { value: 'draft', label: '待确认草稿' },
                { value: 'published', label: '已发布' },
                { value: 'quarantined', label: '已隔离' },
                { value: 'deprecated', label: '已废弃' },
              ]}
            />
            </div>
            <div className="flex items-center gap-2 flex-wrap">
              <div className="w-[130px]">
                <Select
                  size="sm"
                  aria-label="按分类筛选"
                  value={categoryFilter || ALL_CATEGORIES}
                  options={categoryOptions}
                  onValueChange={(v) => {
                    setLoading(true)
                    setCategoryFilter(!v || v === ALL_CATEGORIES ? '' : String(v))
                  }}
                />
              </div>
              <SearchBox placeholder="搜索症状、根因或解决方案…" width={220} value={keyword} onChange={setKeyword} />
            </div>
          </div>

          {!items ? (
            <div className="flex flex-col gap-2">
              <ZwSkeleton className="h-28 w-full" />
              <ZwSkeleton className="h-28 w-full" />
            </div>
          ) : items.length === 0 ? (
            <EmptyState
              title="暂无匹配的排障经验"
              hint="智能体定位复杂故障后会生成经验草稿，或由管理员手动录入并发布"
            />
          ) : (
            <div className="flex flex-col gap-2.5">
              {items.map((exp) => {
                const st = EXPERIENCE_STATUS_META[exp.status] ?? EXPERIENCE_STATUS_META.draft
                const expired = !!exp.expires_at && Date.parse(exp.expires_at) <= now
                const isAuthor = Boolean(currentUserId && exp.author_user_id && exp.author_user_id === currentUserId)
                const canEditExp = canManageAdmin || (isAuthor && exp.status === 'draft')
                const canDeleteExp = canManageAdmin || (isAuthor && exp.status === 'draft')
                return (
                  <div
                    key={exp.id}
                    className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3 flex flex-col gap-2"
                  >
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-2 min-w-0 flex-wrap">
                        <ZwBadge tone={st.tone}>{st.label}</ZwBadge>
                        {!!exp.revision && <ZwBadge tone="neutral">v{exp.revision}</ZwBadge>}
                        {expired && <ZwBadge tone="warning">已过期</ZwBadge>}
                        <span className="text-body font-semibold text-ink">{exp.title}</span>
                        {exp.category && <ZwBadge tone="neutral">{EXP_CATEGORY_LABEL[exp.category] ?? exp.category}</ZwBadge>}
                        {exp.cluster_scope && <ZwBadge tone="info">集群：{exp.cluster_scope}</ZwBadge>}
                        {exp.namespace_scope && <ZwBadge tone="info">命名空间：{exp.namespace_scope}</ZwBadge>}
                        {exp.verified_at && (
                          <ZwBadge tone="success" className="tabular-nums">
                            已验证 {formatTime(exp.verified_at)}
                          </ZwBadge>
                        )}
                        {exp.expires_at && (
                          <ZwBadge tone="warning" className="tabular-nums">
                            过期 {formatTime(exp.expires_at)}
                          </ZwBadge>
                        )}
                        <span className="text-caption text-ink-tertiary tabular-nums">
                          命中 {exp.hit_count ?? 0} 次 · 本版不相关 {exp.irrelevant_count ?? 0} 次
                        </span>
                      </div>
                      <div className="flex max-w-full flex-wrap items-center gap-1.5">
                        {exp.status === 'published' && !!exp.revision && !expired && (
                          <WriteOnly perm="agent.chat" namespace="">
                            <ZwButton
                              variant="tinted"
                              size="xs"
                              disabled={Boolean(citingId)}
                              loading={citingId === exp.id}
                              aria-label={`标记引用「${exp.title}」`}
                              onClick={() => void handleMarkReference(exp)}
                            >
                              <BookmarkCheck size={14} aria-hidden="true" />
                              标记引用
                            </ZwButton>
                          </WriteOnly>
                        )}
                        {canManageAdmin && (exp.status === 'draft' || (exp.status === 'published' && expired)) && !!exp.revision && (
                          <ZwButton
                            variant="tinted"
                            size="xs"
                            onClick={() => void handlePublish(exp)}
                          >
                            <CheckCircle2 size={14} aria-hidden="true" />
                            {expired && exp.status === 'published' ? '复核并发布' : '确认发布到全局库'}
                          </ZwButton>
                        )}
                        {canManageAdmin && exp.status === 'quarantined' && !!exp.revision && (
                          <WriteOnly perm="agent.settings.manage" scopeLevel="platform">
                            <ZwButton
                              variant="tinted"
                              size="xs"
                              onClick={() => void handlePublish(exp)}
                            >
                              <CheckCircle2 size={14} aria-hidden="true" />
                              解除隔离并发布
                            </ZwButton>
                          </WriteOnly>
                        )}
                        {canManageAdmin && exp.status === 'published' && !!exp.revision && (
                          <WriteOnly perm="agent.settings.manage" scopeLevel="platform">
                            <ZwButton
                              variant="secondary"
                              size="xs"
                              aria-label={`隔离「${exp.title}」`}
                              onClick={() => {
                                setQuarantineTarget(exp)
                                setQuarantineReason(exp.quarantine_reason ?? '')
                                setQuarantineSubmitted(false)
                              }}
                            >
                              <ShieldAlert size={14} aria-hidden="true" />
                              隔离
                            </ZwButton>
                          </WriteOnly>
                        )}
                        {canManageAdmin && exp.status === 'deprecated' && !!exp.revision && (
                          <ZwButton
                            variant="tinted"
                            size="xs"
                            onClick={() => void handlePublish(exp)}
                          >
                            <CheckCircle2 size={14} aria-hidden="true" />
                            恢复发布
                          </ZwButton>
                        )}
                        {canEditExp && !!exp.revision && (
                          <ZwButton variant="secondary" size="xs" onClick={() => openEdit(exp)}>
                            <Pencil size={14} aria-hidden="true" />
                            编辑
                          </ZwButton>
                        )}
                        {canManageAdmin && exp.status !== 'deprecated' && !!exp.revision && (
                          <ZwButton variant="secondary" size="xs" onClick={() => handleDeprecate(exp)}>
                            <Ban size={14} aria-hidden="true" />
                            废弃
                          </ZwButton>
                        )}
                        {canDeleteExp && !!exp.revision && (
                          <ZwButton variant="danger" size="xs" onClick={() => handleDelete(exp)}>
                            <Trash2 size={14} aria-hidden="true" />
                            删除
                          </ZwButton>
                        )}
                      </div>
                    </div>

                    {exp.status === 'quarantined' && (exp.quarantine_reason || exp.quarantined_at) && (
                      <div
                        role="alert"
                        className="flex items-start gap-2 rounded-cds-sm bg-[var(--cds-tint-error)] px-3 py-2 text-footnote text-[var(--cds-error)]"
                      >
                        <ShieldAlert size={14} aria-hidden="true" className="shrink-0 mt-0.5" />
                        <span className="min-w-0">
                          {exp.quarantine_reason ? `隔离原因：${exp.quarantine_reason}` : '该经验已隔离，暂不参与自动召回'}
                          {exp.quarantined_at ? (
                            <span className="ml-2 text-caption tabular-nums opacity-85">
                              {formatTime(exp.quarantined_at)}
                            </span>
                          ) : null}
                        </span>
                      </div>
                    )}

                    <div className="text-footnote text-ink-secondary">适用范围 · {exp.applicability || '未说明'}</div>
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-2 text-footnote [overflow-wrap:anywhere]">
                      <div className="rounded-cds-sm bg-[var(--cds-surface-2)] px-3 py-2">
                        <div className="text-caption text-ink-tertiary mb-0.5">故障现象</div>
                        <div className="text-ink-secondary whitespace-pre-wrap leading-relaxed">
                          {exp.symptoms || '—'}
                        </div>
                      </div>
                      <div className="rounded-cds-sm bg-[var(--cds-surface-2)] px-3 py-2">
                        <div className="text-caption text-ink-tertiary mb-0.5">根因结论</div>
                        <div className="text-ink-secondary whitespace-pre-wrap leading-relaxed">
                          {exp.root_cause || '—'}
                        </div>
                      </div>
                      <div className="rounded-cds-sm bg-[var(--cds-surface-2)] px-3 py-2">
                        <div className="text-caption text-ink-tertiary mb-0.5">处置方案</div>
                        <div className="text-ink-secondary whitespace-pre-wrap leading-relaxed">
                          {exp.resolution || '—'}
                        </div>
                      </div>
                      <div className="rounded-cds-sm bg-[var(--cds-surface-2)] px-3 py-2">
                        <div className="text-caption text-ink-tertiary mb-0.5">验证步骤</div>
                        <div className="text-ink-secondary whitespace-pre-wrap leading-relaxed">
                          {exp.verification_steps || '—'}
                        </div>
                      </div>
                    </div>

                    <div className="flex items-center justify-between gap-2 flex-wrap text-caption text-ink-muted">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        {(exp.tags ?? []).map((t) => (
                          <ZwBadge key={t} tone="neutral">
                            #{t}
                          </ZwBadge>
                        ))}
                      </div>
                      <span className="tabular-nums">
                        {exp.author_name ? `贡献者：${exp.author_name} · ` : ''}
                        更新于 {formatTime(exp.updated_at || exp.created_at)}
                      </span>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </ZwCardContent>
      </ZwCard>

      {editor && (
        <ConfirmationDialog
          open
          size="lg"
          title={editor.id ? '编辑全局排障经验' : '新增全局排障经验'}
          description={editor.status === 'published' ? '修改已发布内容后需要重新审核。' : undefined}
          confirmLabel="保存"
          cancelLabel="取消"
          confirmLoading={saving}
          onClose={() => setEditor(null)}
          onConfirm={() => void submitEditor()}
        >
          <div className="flex flex-col gap-3 pt-1">
            <div>
              <div className="text-caption text-ink-tertiary mb-1">经验标题</div>
              <Input
                aria-label="经验标题"
                value={editor.title}
                placeholder="例如：VictoriaMetrics 查询超时与时间分片调优"
                onValueChange={(v) => setEditor((prev) => (prev ? { ...prev, title: v } : prev))}
              />
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
              <div>
                <div className="text-caption text-ink-tertiary mb-1">分类</div>
                <Select
                  aria-label="分类"
                  value={editor.category}
                  options={SUGGESTED_EXP_CATEGORIES.map((c) => ({ value: c, label: EXP_CATEGORY_LABEL[c] ?? c }))}
                  onValueChange={(v) => v && setEditor((prev) => (prev ? { ...prev, category: v } : prev))}
                />
              </div>
              <div>
                <div className="text-caption text-ink-tertiary mb-1">适用集群（留空为全集群）</div>
                <Input
                  aria-label="适用集群"
                  value={editor.cluster_scope}
                  placeholder="例如：prod-cluster"
                  onValueChange={(v) => setEditor((prev) => (prev ? { ...prev, cluster_scope: v } : prev))}
                />
              </div>
              <div>
                <div className="text-caption text-ink-tertiary mb-1">状态</div>
                {editorStatus && <ZwBadge tone={editorStatus.tone}>{editorStatus.label}</ZwBadge>}
              </div>
            </div>
            <label className="text-caption text-ink-tertiary">
              适用命名空间
              <Input aria-label="适用命名空间" value={editor.namespace_scope} onValueChange={(namespace_scope) => setEditor({ ...editor, namespace_scope })} />
            </label>
            <label className="text-caption text-ink-tertiary">
              适用范围
              <Input aria-label="适用范围" value={editor.applicability} onValueChange={(applicability) => setEditor({ ...editor, applicability })} />
            </label>
            <div>
              <div className="text-caption text-ink-tertiary mb-1">故障现象</div>
              <Textarea
                aria-label="故障现象"
                rows={2}
                value={editor.symptoms}
                placeholder="可观测症状、报错日志或告警特征"
                onChange={(e) => setEditor((prev) => (prev ? { ...prev, symptoms: e.target.value } : prev))}
              />
            </div>
            <div>
              <div className="text-caption text-ink-tertiary mb-1">根因结论</div>
              <Textarea
                aria-label="根因结论"
                rows={3}
                value={editor.root_cause}
                placeholder="定位到的根本原因"
                onChange={(e) => setEditor((prev) => (prev ? { ...prev, root_cause: e.target.value } : prev))}
              />
            </div>
            <div>
              <div className="text-caption text-ink-tertiary mb-1">处置方案</div>
              <Textarea
                aria-label="处置方案"
                rows={3}
                value={editor.resolution}
                placeholder="经验证有效的修复步骤与注意事项"
                onChange={(e) => setEditor((prev) => (prev ? { ...prev, resolution: e.target.value } : prev))}
              />
            </div>
            <label className="text-caption text-ink-tertiary">
              验证步骤
              <Textarea aria-label="验证步骤" rows={2} value={editor.verification_steps} onChange={(e) => setEditor({ ...editor, verification_steps: e.target.value })} />
            </label>
            <div>
              <div className="text-caption text-ink-tertiary mb-1">标签</div>
              <Combobox
                multiple
                allowCreate
                aria-label="标签"
                value={editor.tags}
                placeholder="输入标签回车添加"
                onValueChange={(tags) => setEditor((prev) => (prev ? { ...prev, tags: tags.map(String) } : prev))}
              />
            </div>
          </div>
        </ConfirmationDialog>
      )}
      {quarantineTarget && (
        <WriteOnly perm="agent.settings.manage" scopeLevel="platform">
          <ReadonlyDisabled perm="agent.settings.manage" scopeLevel="platform">
            <ConfirmationDialog
              open
              size="md"
              variant="danger"
              title={`隔离经验「${quarantineTarget.title}」`}
              description="隔离后智能体将暂停召回该经验，管理员可在核实修订后解除隔离并重新发布。"
              confirmLabel="确认隔离"
              cancelLabel="取消"
              confirmLoading={quarantining}
              onClose={() => {
                setQuarantineTarget(null)
                setQuarantineReason('')
              }}
              onConfirm={() => void submitQuarantine()}
            >
              <div className="flex flex-col gap-2 pt-1">
                <label htmlFor={reasonId} className="text-caption text-ink-tertiary">隔离原因</label>
                <Textarea
                  id={reasonId}
                  ref={reasonRef}
                  aria-label="隔离原因"
                  aria-required="true"
                  aria-describedby={reasonInvalid ? `${reasonId}-error` : undefined}
                  status={reasonInvalid ? 'error' : undefined}
                  rows={3}
                  value={quarantineReason}
                  placeholder="例如：多次反馈与当前集群架构不符，或处置步骤已过时"
                  onChange={(e) => setQuarantineReason(e.target.value)}
                />
                {reasonInvalid && (
                  <div id={`${reasonId}-error`} role="alert" className="text-caption text-[var(--cds-error)]">
                    请填写隔离原因
                  </div>
                )}
              </div>
            </ConfirmationDialog>
          </ReadonlyDisabled>
        </WriteOnly>
      )}
    </div>
  )
}
