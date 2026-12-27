import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Popover } from '@base-ui/react/popover'
import { Command } from 'cmdk'
import { Check, ChevronDown, Lock, Search, Sparkles, X } from 'lucide-react'
import type { AiProvider, Effort } from '../../api/ai'
import { EFFORT_LABEL } from '../../lib/effortLevels'
import { formatContextWindow, isSubscriptionTemplate } from '../../lib/providerTemplates'
import { ProviderLogo } from '../../components/ai/ProviderLogo'
import { Tooltip, TooltipContent, TooltipTrigger } from '../../components/ui/tooltip'
import { ZwBadge, ZwButton, ZwQuotaBar } from './ui/primitives'
import { formatQuotaDenyReason } from './settings/quotaUtils'
import {
  formatModelPriceHint,
  formatQuotaSummary,
  groupProvidersByOwnership,
  isRecommendedModel,
} from './workbenchModel'

interface ZhiweiModelPickerProps {
  providers: AiProvider[]
  providerId: string
  modelId: string
  effort: Effort
  onPickModel: (providerId: string, modelId: string) => void
  locked?: boolean
  onUnlockModelSwitch?: () => void
  disabled?: boolean
  placement?: 'bottomLeft' | 'bottomRight' | 'topLeft' | 'topRight'
  enableHotkey?: boolean
  externalOpen?: boolean
  onExternalOpenChange?: (open: boolean) => void
}

export function ZhiweiModelPicker({
  providers,
  providerId,
  modelId,
  effort,
  onPickModel,
  locked = false,
  onUnlockModelSwitch,
  disabled = false,
  placement = 'topLeft',
  enableHotkey = false,
  externalOpen,
  onExternalOpenChange,
}: ZhiweiModelPickerProps) {
  const [internalOpen, setInternalOpen] = useState(false)
  const open = externalOpen ?? internalOpen
  const setOpen = useCallback(
    (next: boolean) => {
      setInternalOpen(next)
      onExternalOpenChange?.(next)
    },
    [onExternalOpenChange],
  )

  const [query, setQuery] = useState('')
  const searchInputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    if (!enableHotkey || disabled) return
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key === '/') {
        e.preventDefault()
        setOpen(!open)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [enableHotkey, disabled, open, setOpen])

  useEffect(() => {
    if (!open) return
    const raf = requestAnimationFrame(() => searchInputRef.current?.focus())
    return () => cancelAnimationFrame(raf)
  }, [open])

  const ownershipGroups = useMemo(
    () => groupProvidersByOwnership(providers, query),
    [providers, query],
  )

  const flatKeys = useMemo(
    () =>
      ownershipGroups.flatMap((g) =>
        g.providers.flatMap((entry) => entry.models.map((m) => `${entry.provider.id}\0${m.id}`)),
      ),
    [ownershipGroups],
  )

  const activeValue = providerId && modelId ? `${providerId}\0${modelId}` : ''
  const [cmdValue, setCmdValue] = useState(activeValue)
  const resolvedCmdValue = flatKeys.includes(cmdValue) ? cmdValue : (flatKeys[0] ?? '')

  const curProvider = providers.find((p) => p.id === providerId)
  const curModel = (curProvider?.models ?? []).find((m) => m.id === modelId)
  const modelLabel = curModel ? curModel.label || curModel.id : modelId || '选择模型'

  const side = placement.startsWith('bottom') ? 'bottom' : 'top'
  const align = placement.endsWith('Right') ? 'end' : 'start'

  const tooltipTitle = locked
    ? `当前会话已绑定模型（${modelLabel}），点击可查看或切换模型`
    : curProvider
      ? `${curProvider.name} · ${modelLabel} · 思考强度 ${EFFORT_LABEL[effort]}${enableHotkey ? ' (⌘/)' : ''}`
      : '选择诊断模型 (⌘/)'

  const handleSelectModel = (pid: string, mid: string) => {
    if (locked) return
    onPickModel(pid, mid)
    setQuery('')
    setOpen(false)
  }

  return (
    <Popover.Root open={disabled ? false : open} onOpenChange={(next) => !disabled && setOpen(next)}>
      {/* 弹层展开时禁用提示（迁移前写法 title=undefined）；Tooltip 树保持稳定，避免 Popover.Trigger 在展开瞬间被重挂 */}
      <Tooltip disabled={open}>
        <TooltipTrigger
          delay={250}
          render={
            <span className="inline-flex min-w-0">
              <Popover.Trigger
                type="button"
                data-cds="ModelSwitcher"
                data-open={open ? 'true' : undefined}
                className="cds-model-switcher-trigger"
                disabled={disabled}
                aria-expanded={open}
                style={{
                  cursor: disabled ? 'not-allowed' : 'pointer',
                  opacity: disabled ? 0.55 : locked ? 0.9 : 1,
                }}
              >
                <ProviderLogo provider={curProvider} size={15} />
                <span className="cds-model-switcher-label">{modelLabel}</span>
                {locked ? (
                  <Lock size={12} className="text-[var(--cds-text-tertiary)] shrink-0" aria-hidden="true" />
                ) : (
                  <ChevronDown
                    size={13}
                    className="cds-picker-chevron"
                    style={{
                      color: 'var(--cds-text-tertiary)',
                      transform: open ? 'rotate(180deg)' : undefined,
                    }}
                    aria-hidden="true"
                  />
                )}
              </Popover.Trigger>
            </span>
          }
        />
        <TooltipContent side={side}>{tooltipTitle}</TooltipContent>
      </Tooltip>

      <Popover.Portal>
        <Popover.Positioner
          side={side}
          align={align}
          sideOffset={8}
          collisionPadding={10}
          collisionAvoidance={{ side: 'flip', align: 'shift', fallbackAxisSide: 'none' }}
          className="cds-base-positioner"
        >
          <Popover.Popup
            className="cds-base-popup w-[340px] max-w-[calc(100vw-24px)]"
            data-cds="ModelSwitcherPopover"
          >
            <div className="cds-cmdk-root">
              <Command
                label="选择诊断模型"
                shouldFilter={false}
                loop
                value={resolvedCmdValue}
                onValueChange={setCmdValue}
              >
                {locked && (
                  <div className="mb-1.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-2.5 py-2 flex items-center justify-between gap-2">
                    <div className="min-w-0">
                      <div className="text-caption font-medium text-[var(--cds-text-primary)] flex items-center gap-1">
                        <Lock size={11} aria-hidden="true" />
                        <span>当前会话已绑定模型</span>
                      </div>
                      <div className="text-caption text-[var(--cds-text-tertiary)] truncate">
                        切换不影响新会话个人默认偏好
                      </div>
                    </div>
                    {onUnlockModelSwitch && (
                      <ZwButton
                        variant="tinted"
                        size="xxs"
                        onClick={() => onUnlockModelSwitch()}
                      >
                        切换模型继续本会话
                      </ZwButton>
                    )}
                  </div>
                )}
                <div
                  data-cds-composite-input=""
                  className="cds-composite-input flex items-center gap-2 h-8 px-2.5 rounded-[var(--cds-radius)] mb-1.5"
                >
                  <Search size={13} className="text-[var(--cds-text-muted)] shrink-0" aria-hidden="true" />
                  <Command.Input
                    ref={searchInputRef}
                    value={query}
                    onValueChange={setQuery}
                    aria-label="搜索模型或供应商"
                    placeholder="搜索模型名称、供应商或共享人…"
                    className="cds-cmdk-input"
                    onKeyDown={(e) => {
                      if (e.nativeEvent.isComposing || e.keyCode === 229) return
                      if (e.key === 'Enter') return
                      if (e.key === 'Escape') {
                        e.preventDefault()
                        e.stopPropagation()
                        if (query) setQuery('')
                        else setOpen(false)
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
                      className="border-0 bg-transparent p-0 cursor-pointer text-[var(--cds-text-muted)] inline-flex items-center"
                    >
                      <X size={13} />
                    </button>
                  )}
                </div>

                <Command.List className="cds-cmdk-list cds-scroll-mask-y max-h-[340px]" aria-label="可用模型列表">
                  {ownershipGroups.length === 0 ? (
                    <div className="cds-cmdk-empty">
                      {query ? `未找到匹配「${query}」的模型` : '暂无可用模型，请前往「模型与额度」配置'}
                    </div>
                  ) : (
                    ownershipGroups.map((bucket) => (
                      <div key={bucket.ownership} className="mb-2 last:mb-0">
                        <div className="px-2 py-1 text-caption font-semibold text-[var(--cds-interact-text)] flex items-center justify-between">
                          <span>{bucket.label}</span>
                          <span className="tabular-nums text-[var(--cds-text-muted)]">
                            {bucket.providers.reduce((sum, x) => sum + x.models.length, 0)}
                          </span>
                        </div>

                        {bucket.providers.map(({ provider: p, models }) => {
                          const isSub = isSubscriptionTemplate(p.template)
                          const quota = formatQuotaSummary(p.my_quota)
                          return (
                            <Command.Group
                              key={p.id}
                              className="cds-cmdk-group"
                              heading={
                                <div className="flex flex-col gap-1">
                                  <div className="flex items-center justify-between gap-2">
                                    <span className="inline-flex items-center gap-1.5 min-w-0">
                                      <ProviderLogo provider={p} size={13} />
                                      <span className="truncate">{p.name}</span>
                                      {bucket.ownership === 'shared' && p.owner_name && (
                                        <span className="text-caption text-[var(--cds-text-muted)] truncate">
                                          · {p.owner_name}
                                        </span>
                                      )}
                                    </span>
                                    <span className="inline-flex items-center gap-1 shrink-0">
                                      {isSub && <ZwBadge tone="interact">订阅</ZwBadge>}
                                      {quota && (
                                        <ZwBadge tone={quota.exhausted ? 'error' : 'neutral'}>
                                          {!p.my_quota?.allowed && p.my_quota?.reason
                                            ? formatQuotaDenyReason(p.my_quota.reason, p.owner_scope)
                                            : quota.compactLabel}
                                        </ZwBadge>
                                      )}
                                    </span>
                                  </div>
                                  {quota && p.my_quota && p.my_quota.limit > 0 && (
                                    <ZwQuotaBar
                                      label={`${quota.modeLabel}${quota.periodLabel ? ` · ${quota.periodLabel}` : ''}`}
                                      used={Number(p.my_quota.used.toFixed(2))}
                                      limit={Number(p.my_quota.limit.toFixed(2))}
                                      unit={
                                        p.my_quota.quota_mode === 'cost'
                                          ? (p.my_quota.currency ?? 'CNY')
                                          : p.my_quota.quota_mode === 'weighted_tokens'
                                            ? 'wt'
                                            : p.my_quota.quota_mode === 'turns'
                                              ? '轮'
                                              : ''
                                      }
                                      className="pb-0.5"
                                    />
                                  )}
                                </div>
                              }
                            >
                              {models.map((m) => {
                                const rowKey = `${p.id}\0${m.id}`
                                const isSelected = p.id === providerId && m.id === modelId
                                const priceHint = formatModelPriceHint(p, m.id)
                                const recommended = isRecommendedModel(m)
                                return (
                                  <Command.Item
                                    key={rowKey}
                                    value={rowKey}
                                    keywords={[p.name, p.owner_name ?? '', m.label || m.id, m.id]}
                                    disabled={locked}
                                    onSelect={() => handleSelectModel(p.id, m.id)}
                                    data-active-model={isSelected ? 'true' : undefined}
                                    className="cds-cmdk-item"
                                    title={m.note ? `${m.label || m.id} · ${m.note}` : m.id}
                                  >
                                    <div className="flex-1 min-w-0 flex items-center gap-1.5">
                                      <span
                                        className={[
                                          'truncate text-body',
                                          isSelected
                                            ? 'font-semibold text-[var(--cds-interact-text)]'
                                            : 'font-medium text-[var(--cds-text-primary)]',
                                        ].join(' ')}
                                      >
                                        {m.label || m.id}
                                      </span>
                                      {recommended && (
                                        <ZwBadge tone="interact" className="shrink-0">
                                          <Sparkles size={10} aria-hidden="true" />
                                          <span>推荐</span>
                                        </ZwBadge>
                                      )}
                                    </div>

                                    <span className="inline-flex items-center gap-1.5 shrink-0">
                                      {priceHint && (
                                        <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
                                          {priceHint}
                                        </span>
                                      )}
                                      {m.context_window > 0 && (
                                        <span className="tabular-nums text-caption font-medium px-1.5 py-0.5 rounded bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]">
                                          {formatContextWindow(m.context_window)}
                                        </span>
                                      )}
                                      <span className="w-3.5 inline-flex items-center justify-center">
                                        {isSelected && (
                                          <Check size={13} className="text-[var(--cds-interact-text)]" />
                                        )}
                                      </span>
                                    </span>
                                  </Command.Item>
                                )
                              })}
                            </Command.Group>
                          )
                        })}
                      </div>
                    ))
                  )}
                </Command.List>
              </Command>
            </div>
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}
