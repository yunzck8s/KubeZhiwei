// 日志探索器 Saved Views 团队共享视图下拉菜单（内置预设 + 集群持久化共享视图）
import { useMemo, useRef, useState, type CSSProperties } from 'react'
import { Check, ChevronDown, CircleAlert, FolderOpen, Pencil, Plus, Save, Trash2 } from 'lucide-react'
import type { LogSavedView, LogSavedViewInput, LogTimePreset, LogViewMode } from '../../api/logsTypes'
import { CdsButton, ReadonlyDisabled, WriteOnly, useCdsConfirm } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { DialogModal } from '../../components/ui/dialog'
import { Input } from '../../components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { Textarea } from '../../components/ui/textarea'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { useMessage } from '../../components/ui/use-message'

export interface LogSavedViewsMenuProps {
  views: LogSavedView[]
  loading?: boolean
  persistenceWarning?: string
  activeViewId?: string
  currentState: {
    query: string
    time_range: LogTimePreset
    view_mode: LogViewMode
    columns: string[]
  }
  onApplyView: (view: LogSavedView) => void
  onCreateView: (input: LogSavedViewInput) => Promise<void>
  onUpdateView: (id: string, input: LogSavedViewInput) => Promise<void>
  onDeleteView: (id: string) => Promise<void>
}

const VIEW_MODE_LABEL: Record<LogViewMode, string> = { list: '列表', patterns: '模式聚类', analytics: '聚合分析' }
const SECTION_TITLE_STYLE: CSSProperties = { padding: '2px 8px 4px', fontSize: 11, fontWeight: 600, color: 'var(--cds-text-muted)' }
const ELLIPSIS_STYLE: CSSProperties = { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }
const ROW_ICON_BTN_STYLE: CSSProperties = { width: 'var(--cds-h-control-nested)', paddingInline: 0 }

export function LogSavedViewsMenu({
  views, loading = false, persistenceWarning, activeViewId, currentState,
  onApplyView, onCreateView, onUpdateView, onDeleteView,
}: LogSavedViewsMenuProps) {
  const message = useMessage()
  const confirm = useCdsConfirm()

  const triggerRef = useRef<HTMLButtonElement>(null)
  const [dropdownOpen, setDropdownOpen] = useState(false)
  const [modalOpen, setModalOpen] = useState(false)
  const [editingView, setEditingView] = useState<LogSavedView | null>(null)
  const [nameInput, setNameInput] = useState('')
  const [descInput, setDescInput] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [updatingActive, setUpdatingActive] = useState(false)

  const activeView = useMemo(() => views.find((v) => v.id === activeViewId) ?? null, [views, activeViewId])
  const builtinViews = useMemo(() => views.filter((v) => v.builtin), [views])
  const sharedViews = useMemo(() => views.filter((v) => !v.builtin), [views])
  const canMutateActive = Boolean(activeView && !activeView.builtin)

  const openCreateModal = () => {
    setDropdownOpen(false); setEditingView(null); setNameInput(''); setDescInput(''); setModalOpen(true)
  }
  const openEditModal = (view: LogSavedView) => {
    setDropdownOpen(false); setEditingView(view); setNameInput(view.name); setDescInput(view.description ?? ''); setModalOpen(true)
  }

  const handleModalSubmit = async () => {
    const trimmedName = nameInput.trim()
    if (!trimmedName) { message.warning('请输入视图名称'); return }
    setSubmitting(true)
    try {
      const targetState = editingView && editingView.id !== activeViewId
        ? { query: editingView.query, time_range: editingView.time_range, view_mode: editingView.view_mode, columns: editingView.columns }
        : currentState
      const payload: LogSavedViewInput = { name: trimmedName, description: descInput.trim() || undefined, ...targetState }
      if (editingView) {
        await onUpdateView(editingView.id, payload)
        message.success(`已更新共享视图「${trimmedName}」`)
      } else {
        await onCreateView(payload)
        message.success(`已保存为共享视图「${trimmedName}」`)
      }
      setModalOpen(false)
    } catch (err) {
      message.error(err instanceof Error ? err.message : '保存视图失败')
    } finally {
      setSubmitting(false)
    }
  }

  const handleQuickUpdateActive = async () => {
    if (!activeView || activeView.builtin) return
    setUpdatingActive(true)
    try {
      await onUpdateView(activeView.id, {
        name: activeView.name, description: activeView.description,
        query: currentState.query, time_range: currentState.time_range,
        view_mode: currentState.view_mode, columns: currentState.columns,
      })
      message.success(`已覆盖更新「${activeView.name}」`)
      setDropdownOpen(false)
    } catch (err) {
      message.error(err instanceof Error ? err.message : '更新视图失败')
    } finally {
      setUpdatingActive(false)
    }
  }

  const handleDeleteTarget = (target: LogSavedView) => {
    if (target.builtin) return
    setDropdownOpen(false)
    confirm({
      variant: 'danger',
      finalFocus: triggerRef,
      title: '删除团队共享视图',
      description: `确定删除共享视图「${target.name}」吗？删除后所有团队成员将不再看到此快捷视图。`,
      confirmLabel: '确认删除',
      onConfirm: async () => {
        await onDeleteView(target.id)
        message.success(`已删除共享视图「${target.name}」`)
      },
    })
  }

  const renderViewRow = (view: LogSavedView) => {
    const isActive = view.id === activeViewId
    return (
      <div
        key={view.id}
        role="button"
        tabIndex={0}
        onClick={() => { onApplyView(view); setDropdownOpen(false) }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onApplyView(view); setDropdownOpen(false) }
        }}
        onMouseEnter={(e) => { if (!isActive) e.currentTarget.style.background = 'var(--cds-fill-ghost-hover)' }}
        onMouseLeave={(e) => { if (!isActive) e.currentTarget.style.background = 'transparent' }}
        style={{
          display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8,
          padding: '6px 8px', borderRadius: 'var(--radius-md)', cursor: 'pointer',
          background: isActive ? 'var(--cds-tint-interact)' : 'transparent',
          color: isActive ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)',
          transition: 'background-color var(--cds-dur-fast) var(--cds-ease-swift)',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 7, minWidth: 0, flex: 1 }}>
          <span style={{ width: 14, display: 'inline-flex', justifyContent: 'center', flexShrink: 0 }}>
            {isActive ? <Check size={12} aria-hidden="true" /> : null}
          </span>
          <div style={{ minWidth: 0, flex: 1 }}>
            <div style={{ fontSize: 12, fontWeight: isActive ? 600 : 500, ...ELLIPSIS_STYLE }}>{view.name}</div>
            {(view.description || view.query) && (
              <div style={{ fontSize: 11, color: 'var(--cds-text-muted)', fontFamily: view.description ? undefined : 'var(--font-anthropic-mono)', ...ELLIPSIS_STYLE }}>
                {view.description || view.query}
              </div>
            )}
          </div>
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 4, flexShrink: 0 }}>
          <Badge size="sm">{VIEW_MODE_LABEL[view.view_mode] ?? view.view_mode}</Badge>
          {!view.builtin && (
            <WriteOnly>
              <CdsButton
                variant="ghost" nested aria-label={`编辑视图 ${view.name}`}
                icon={<Pencil size={12} aria-hidden="true" />}
                onClick={(e) => { e.stopPropagation(); openEditModal(view) }}
                style={ROW_ICON_BTN_STYLE}
              />
              <CdsButton
                variant="ghost" nested aria-label={`删除视图 ${view.name}`}
                icon={<Trash2 size={12} aria-hidden="true" />}
                onClick={(e) => { e.stopPropagation(); handleDeleteTarget(view) }}
                style={{ ...ROW_ICON_BTN_STYLE, color: 'var(--cds-error)' }}
              />
            </WriteOnly>
          )}
        </div>
      </div>
    )
  }

  const mutateHint = !activeView
    ? '请先选择一个团队共享视图'
    : activeView.builtin
      ? '内置预设视图为只读，不可修改或删除'
      : `操作当前视图「${activeView.name}」`

  return (
    <>
      <Popover open={dropdownOpen} onOpenChange={setDropdownOpen}>
        <PopoverTrigger
          render={
            <CdsButton
              ref={triggerRef}
              loading={loading}
              icon={<FolderOpen size={14} aria-hidden="true" />}
              indicator={
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                  {persistenceWarning && (
                    <SimpleTooltip title={persistenceWarning}>
                      <span style={{ display: 'inline-flex', color: 'var(--cds-warning)' }}>
                        <CircleAlert size={12} aria-hidden="true" />
                      </span>
                    </SimpleTooltip>
                  )}
                  <ChevronDown size={12} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
                </span>
              }
            >
              <span style={{ display: 'inline-block', maxWidth: 132, verticalAlign: 'middle', ...ELLIPSIS_STYLE }}>
                {activeView ? activeView.name : 'Saved Views'}
              </span>
            </CdsButton>
          }
        />
        <PopoverContent align="start" style={{ width: 336, maxWidth: '92vw' }}>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
            {persistenceWarning && (
              <div style={{ display: 'flex', alignItems: 'flex-start', gap: 6, padding: '6px 8px', borderRadius: 'var(--radius-md)', background: 'var(--cds-tint-warning)', color: 'var(--cds-warning)', fontSize: 11, lineHeight: 1.45 }}>
                <CircleAlert size={12} aria-hidden="true" style={{ marginTop: 2, flexShrink: 0 }} />
                <span>{persistenceWarning}</span>
              </div>
            )}

            <div style={{ maxHeight: 300, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 8 }}>
              <div>
                <div style={SECTION_TITLE_STYLE}>内置预设</div>
                {builtinViews.length === 0
                  ? <div style={{ padding: '4px 8px', fontSize: 12, color: 'var(--cds-text-tertiary)' }}>暂无内置预设</div>
                  : builtinViews.map(renderViewRow)}
              </div>
              <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', paddingTop: 6 }}>
                <div style={SECTION_TITLE_STYLE}>团队共享</div>
                {sharedViews.length === 0
                  ? <div style={{ padding: '4px 8px', fontSize: 12, color: 'var(--cds-text-tertiary)' }}>暂无团队共享视图，点击下方保存当前条件</div>
                  : sharedViews.map(renderViewRow)}
              </div>
            </div>

            <WriteOnly>
              <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', paddingTop: 8, display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6, flexWrap: 'wrap' }}>
                <CdsButton variant="tinted" size="xs" icon={<Plus size={14} aria-hidden="true" />} onClick={openCreateModal}>保存为新视图</CdsButton>
                <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                  <SimpleTooltip title={mutateHint}>
                    <span>
                      <CdsButton variant="ghost" size="xs" icon={<Save size={14} aria-hidden="true" />} loading={updatingActive} disabled={!canMutateActive || undefined} onClick={() => void handleQuickUpdateActive()}>
                        更新当前视图
                      </CdsButton>
                    </span>
                  </SimpleTooltip>
                  <SimpleTooltip title={mutateHint}>
                    <span>
                      <CdsButton variant="danger" size="xs" icon={<Trash2 size={14} aria-hidden="true" />} disabled={!canMutateActive || undefined} onClick={() => activeView && handleDeleteTarget(activeView)}>
                        删除
                      </CdsButton>
                    </span>
                  </SimpleTooltip>
                </div>
              </div>
            </WriteOnly>
          </div>
        </PopoverContent>
      </Popover>

      <DialogModal
        open={modalOpen}
        onOpenChange={(next) => { if (!next && submitting) return; setModalOpen(next) }}
        title={editingView ? '编辑团队共享视图' : '保存为团队共享视图'}
        width={460}
        footer={
          <>
            <CdsButton variant="secondary" size="md" disabled={submitting} onClick={() => setModalOpen(false)}>取消</CdsButton>
            <WriteOnly>
              <CdsButton variant="tinted" size="md" loading={submitting} disabled={!nameInput.trim() || undefined} onClick={() => void handleModalSubmit()}>
                {editingView ? '保存修改' : '保存视图'}
              </CdsButton>
            </WriteOnly>
          </>
        }
      >
        <ReadonlyDisabled>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 12, paddingTop: 6 }}>
            <div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', marginBottom: 4 }}>视图名称</div>
              <Input
                aria-label="视图名称"
                placeholder="例如：订单服务 5xx 告警排查"
                maxLength={60}
                value={nameInput}
                onChange={(e) => setNameInput(e.target.value)}
                onPressEnter={(e) => { e.preventDefault(); void handleModalSubmit() }}
              />
            </div>
            <div>
              <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', marginBottom: 4 }}>说明备注（可选）</div>
              <Textarea aria-label="说明备注" rows={2} maxLength={160} placeholder="简要说明适用排查场景" value={descInput} onChange={(e) => setDescInput(e.target.value)} />
            </div>
            <div style={{ padding: '8px 10px', borderRadius: 'var(--radius-md)', background: 'var(--cds-surface-3)', fontSize: 12, color: 'var(--cds-text-secondary)', display: 'flex', flexDirection: 'column', gap: 4 }}>
              <div>
                查询语句：
                <span style={{ fontFamily: 'var(--font-anthropic-mono)', color: 'var(--cds-text-primary)' }}>
                  {currentState.query || '（全部日志）'}
                </span>
              </div>
              <div style={{ display: 'flex', gap: 12, fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                <span>时间窗：{currentState.time_range}</span>
                <span>视图：{VIEW_MODE_LABEL[currentState.view_mode]}</span>
                <span className="tabular-nums">列：{currentState.columns.length} 项</span>
              </div>
            </div>
          </div>
        </ReadonlyDisabled>
      </DialogModal>
    </>
  )
}
