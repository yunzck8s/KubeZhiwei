// 单层可搜索模型矩阵弹出面板 (ModelSwitcherPopover) · cmdk + @lobehub/icons-static-svg
// 顶部 cmdk 搜索过滤 + 按启用供应商分组的模型列表（上下文窗口徽标、订阅徽标、选中勾）+ 底部精简快捷键提示。
// 思考强度统一由外部内联 EffortQuickSwitcher 胶囊承载，避免同屏三重重复。
import { useEffect, useMemo, useRef, useState } from 'react'
import { Command } from 'cmdk'
import { ArrowLeft, Check, Search, X } from 'lucide-react'
import type { AiProvider, ContextUsageCategory } from '../../api/ai'
import { formatContextWindow, isSubscriptionTemplate } from '../../lib/providerTemplates'
import { filterProviderModels } from '../../lib/sessionListModel'
import { PickerDivider } from './PickerPrimitives'
import { ProviderLogo } from './ProviderLogo'

export interface TokenUsageMetrics {
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  /** 最近一次请求的上下文占用；undefined = 本页尚无实时轮次且历史会话未记录 */
  contextTokens?: number
  /** 服务端/SDK 上报的上下文窗口上限 */
  contextWindow?: number
  /** 自动压缩触发阈值（tokens） */
  autoCompactThreshold?: number
  /** 上下文占用百分比（0~100） */
  contextPercentage?: number
  /** 上下文分类构成（System / Tools / Messages 等） */
  contextCategories?: ContextUsageCategory[]
  /** 采集来源 */
  contextSource?: string
}

export function ModelSwitcherPopover({
  open,
  providers,
  providerId,
  modelId,
  onPickModel,
  onClose,
  backLabel,
  onBack,
  closeOnSelect = true,
}: {
  open: boolean
  providers: AiProvider[]
  providerId: string
  modelId: string
  onPickModel: (providerId: string, modelId: string) => void
  onClose: () => void
  backLabel?: string
  onBack?: () => void
  closeOnSelect?: boolean
}) {
  const [query, setQuery] = useState('')
  const searchInputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    if (!open) return
    const raf = requestAnimationFrame(() => {
      searchInputRef.current?.focus()
    })
    return () => cancelAnimationFrame(raf)
  }, [open])

  const grouped = useMemo(() => filterProviderModels(providers, query), [providers, query])
  const curProvider = providers.find((p) => p.id === providerId)
  const curModel = curProvider?.models.find((m) => m.id === modelId)
  const activeValue = providerId && modelId ? `${providerId}\0${modelId}` : ''
  const flatKeys = useMemo(
    () => grouped.flatMap((g) => g.models.map((m) => `${g.provider.id}\0${m.id}`)),
    [grouped],
  )
  const [cmdValue, setCmdValue] = useState(activeValue)
  const resolvedCmdValue = flatKeys.includes(cmdValue) ? cmdValue : (flatKeys[0] ?? '')

  const handleSelectModel = (pid: string, mid: string) => {
    onPickModel(pid, mid)
    setQuery('')
    if (closeOnSelect) onClose()
  }

  return (
    <div data-cds="ModelSwitcherPopover" className="cds-cmdk-root">
      {onBack && (
        <button type="button" className="cds-effort-back-btn" onClick={onBack}>
          <ArrowLeft size={13} aria-hidden="true" />
          <span>{backLabel ?? '返回思考强度'}</span>
        </button>
      )}
      <Command
        label="选择诊断模型"
        shouldFilter={false}
        loop
        value={resolvedCmdValue}
        onValueChange={setCmdValue}
      >
        <div
          data-cds-composite-input=""
          className="cds-composite-input"
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 7,
            height: 32,
            padding: '0 10px',
            borderRadius: 8,
            marginBottom: 6,
          }}
        >
          <Search size={13} style={{ color: 'var(--cds-text-muted)', flexShrink: 0 }} aria-hidden="true" />
          <Command.Input
            ref={searchInputRef}
            value={query}
            onValueChange={setQuery}
            aria-label="搜索模型或供应商"
            placeholder="搜索模型名称或供应商…"
            className="cds-cmdk-input"
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return
              if (e.key === 'Enter') return
              if (e.key === 'Escape') {
                e.preventDefault()
                e.stopPropagation()
                if (query) setQuery('')
                else onClose()
              }
            }}
          />
          {query && (
            <button
              type="button"
              aria-label="清空搜索"
              onClick={() => {
                setQuery('')
                searchInputRef.current?.focus()
              }}
              style={{
                border: 'none',
                background: 'transparent',
                padding: 0,
                cursor: 'pointer',
                color: 'var(--cds-text-muted)',
                display: 'inline-flex',
                alignItems: 'center',
              }}
            >
              <X size={13} />
            </button>
          )}
        </div>

        <Command.List className="cds-cmdk-list cds-scroll-mask-y" aria-label="可用模型列表">
          {grouped.length === 0 ? (
            <div className="cds-cmdk-empty">未找到匹配「{query}」的模型</div>
          ) : (
            grouped.map(({ provider: p, models }) => {
              const isSub = isSubscriptionTemplate(p.template)
              return (
                <Command.Group
                  key={p.id}
                  className="cds-cmdk-group"
                  heading={
                    <div
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        gap: 8,
                      }}
                    >
                      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                        <ProviderLogo provider={p} size={13} />
                        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                          {p.name}
                        </span>
                      </span>
                      {isSub && (
                        <span
                          style={{
                            fontSize: 11,
                            fontWeight: 500,
                            padding: '0 6px',
                            borderRadius: 999,
                            background: 'var(--cds-tint-interact)',
                            color: 'var(--cds-interact-text)',
                            flexShrink: 0,
                          }}
                        >
                          订阅
                        </span>
                      )}
                    </div>
                  }
                >
                  {models.map((m) => {
                    const rowKey = `${p.id}\0${m.id}`
                    const isSelected = p.id === providerId && m.id === modelId
                    return (
                      <Command.Item
                        key={rowKey}
                        value={rowKey}
                        keywords={[p.name, m.label || m.id, m.id]}
                        onSelect={() => handleSelectModel(p.id, m.id)}
                        data-active-model={isSelected ? 'true' : undefined}
                        className="cds-cmdk-item"
                        title={m.note ? `${m.label || m.id} · ${m.note}` : m.id}
                      >
                        <span
                          style={{
                            flex: 1,
                            minWidth: 0,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                            fontSize: 13,
                            fontWeight: isSelected ? 600 : 500,
                            color: isSelected ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)',
                          }}
                        >
                          {m.label || m.id}
                        </span>

                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
                          {m.context_window > 0 && (
                            <span
                              className="tabular-nums"
                              style={{
                                fontSize: 11,
                                fontWeight: 500,
                                padding: '1px 6px',
                                borderRadius: 4,
                                background: 'var(--cds-surface-3)',
                                color: 'var(--cds-text-secondary)',
                              }}
                            >
                              {formatContextWindow(m.context_window)}
                            </span>
                          )}
                          <span
                            style={{
                              width: 14,
                              display: 'inline-flex',
                              alignItems: 'center',
                              justifyContent: 'center',
                            }}
                          >
                            {isSelected && <Check size={13} style={{ color: 'var(--cds-interact-text)' }} />}
                          </span>
                        </span>
                      </Command.Item>
                    )
                  })}
                </Command.Group>
              )
            })
          )}
        </Command.List>
      </Command>

      <PickerDivider />

      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          padding: '3px 6px 1px',
          fontSize: 11,
          color: 'var(--cds-text-tertiary)',
        }}
      >
        <span className="tabular-nums">
          {(curModel?.context_window ?? 0) > 0
            ? `上下文上限 ${formatContextWindow(curModel!.context_window)}`
            : '选择模型即刻生效'}
        </span>
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
          <kbd
            style={{
              fontFamily: 'var(--cds-font-mono)',
              fontSize: 11,
              lineHeight: 1,
              padding: '2px 5px',
              borderRadius: 4,
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-secondary)',
            }}
          >
            ⌘/
          </kbd>
          <span>快速切换</span>
        </span>
      </div>
    </div>
  )
}
