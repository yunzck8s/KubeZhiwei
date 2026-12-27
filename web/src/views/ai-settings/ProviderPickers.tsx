// 供应商添加/编辑弹层的选择器区块：一级供应商网格（仅添加模式）、自定义供应商图标池，以及无输入框的字段组外壳。
// 来自迁移前 ProviderModal.tsx 的「选择供应商」「供应商图标」两个 Form.Item；antd Form.Item 换成 role="group" 外壳。
import { useId, type ReactNode } from 'react'
import type { AiTemplate, ProviderOwnerScope } from '../../api/ai'
import { ProviderLogo } from '../../components/ai/ProviderLogo'
import { cn } from '../../lib/cn'
import { PROVIDER_LOGO_OPTIONS, type VendorGroup } from '../../lib/providerTemplates'

/** 没有单个输入控件的字段（卡片网格、分段控件、按钮组）：标签用 aria-labelledby 关联整组。 */
export function GroupField({ label, className, children }: { label: ReactNode; className?: string; children: ReactNode }) {
  const labelId = useId()
  return (
    <div role="group" aria-labelledby={labelId} className={cn('flex w-full flex-col gap-1.5', className)}>
      <div id={labelId} className="text-body font-medium text-foreground">
        {label}
      </div>
      {children}
    </div>
  )
}

const RING = 'shadow-[inset_0_0_0_1.5px_var(--cds-interact)]'

export function VendorGrid({
  vendorGroups,
  currentVendor,
  scope,
  onPick,
}: {
  vendorGroups: readonly VendorGroup[]
  currentVendor?: string
  scope: ProviderOwnerScope
  onPick: (t: AiTemplate) => void
}) {
  return (
    <GroupField label="选择供应商" className="mb-3">
      <div className="grid gap-2 [grid-template-columns:repeat(auto-fill,minmax(185px,1fr))]">
        {vendorGroups.map((g) => {
          const sel = g.vendor === currentVendor
          return (
            <button
              key={g.vendor}
              type="button"
              aria-pressed={sel}
              onClick={() => onPick(g.plans[0])}
              className={cn(
                'min-w-0 cursor-pointer rounded-cds border-0 px-3 py-2.5 text-left outline-none',
                sel ? cn(RING, 'bg-[var(--cds-tint-interact)]') : 'bg-[var(--cds-surface-3)]',
              )}
            >
              <span className="mb-1 flex items-center gap-2">
                <ProviderLogo logo={g.defaultLogo} size={20} />
                <span className="truncate text-body font-semibold text-[var(--cds-text-primary)]">{g.vendorName}</span>
              </span>
              <span title={g.vendorSummary} className="block truncate text-footnote text-[var(--cds-text-tertiary)]">
                {g.vendorSummary}
              </span>
            </button>
          )
        })}
      </div>
      {scope === 'personal' && (
        <div className="mt-1.5 text-footnote text-[var(--cds-text-tertiary)]">
          注：本地/内网 Ollama 服务仅支持在「知微治理」由管理员作为平台供应商接入
        </div>
      )}
    </GroupField>
  )
}

export function CustomLogoPicker({ logo, onChange }: { logo: string; onChange: (key: string) => void }) {
  const noLogo = !logo || logo === 'none'
  const selectedLabel = noLogo ? '无图标' : (PROVIDER_LOGO_OPTIONS.find((o) => o.key === logo)?.label ?? '无图标')
  return (
    <GroupField
      className="mb-3.5"
      label={
        <span className="inline-flex items-center gap-2">
          <span>供应商图标</span>
          <span className="text-footnote font-normal text-[var(--cds-text-tertiary)]">当前：{selectedLabel}</span>
        </span>
      }
    >
      <div className="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          aria-pressed={noLogo}
          onClick={() => onChange('none')}
          className={cn(
            'h-[var(--cds-h-control)] cursor-pointer rounded-cds border-0 px-2.5 text-footnote font-medium outline-none',
            noLogo ? cn(RING, 'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]') : 'bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]',
          )}
        >
          无图标
        </button>
        {PROVIDER_LOGO_OPTIONS.map((opt) => {
          const active = logo === opt.key
          return (
            <button
              key={opt.key}
              type="button"
              title={opt.label}
              aria-label={opt.label}
              aria-pressed={active}
              onClick={() => onChange(opt.key)}
              className={cn(
                'inline-flex size-[var(--cds-h-control)] cursor-pointer items-center justify-center rounded-cds border-0 p-0 outline-none',
                active ? cn(RING, 'bg-[var(--cds-tint-interact)]') : 'bg-[var(--cds-surface-3)]',
              )}
            >
              <ProviderLogo logo={opt.key} size={18} />
            </button>
          )
        })}
      </div>
    </GroupField>
  )
}
