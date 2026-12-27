import { useState, type ReactNode } from 'react'
import { Select as SelectPrimitive } from '@animate-ui/react/primitives/base-ui/select'
import { Check, ChevronDown, Loader2, X } from 'lucide-react'

import { cn } from '@/lib/cn'
import type { SelectOption } from './combobox-model'
import {
  controlAttrs,
  controlHeight,
  controlSurface,
  controlText,
  popupItem,
  popupMotion,
  popupSurface,
  type ControlSize,
  type ControlStatus,
  type ControlVariant,
} from './control-styles'
import { useReadonly } from './readonly-context'

/** 选项可带图标（如供应商 Logo）；label 仍是纯字符串，选项过滤、title 与无障碍文字都用它。 */
export type SelectItem<V extends string | number = string> = SelectOption<V> & { icon?: ReactNode }

export interface SelectProps<V extends string | number = string> {
  options: readonly SelectItem<V>[]
  /** 受控值；传入（含 null）即受控。undefined 表示非受控，用 defaultValue 起步 */
  value?: V | null
  defaultValue?: V | null
  onValueChange?: (value: V | null) => void
  placeholder?: string
  /** antd allowClear */
  allowClear?: boolean
  size?: ControlSize
  status?: ControlStatus
  variant?: ControlVariant
  disabled?: boolean
  /** antd loading：触发器右侧显示旋转图标（animate-spin，reduce-motion 停转），不禁用 */
  loading?: boolean
  /** 非写操作（如分页「每页条数」）：不受只读约束 */
  ignoreReadonly?: boolean
  /** antd popupMatchSelectWidth：false 时下拉按内容宽度 */
  popupMatchWidth?: boolean
  /** options 为空时下拉里显示的文字（antd notFoundContent），默认「暂无数据」；样式与 Combobox 的空态一致 */
  emptyText?: ReactNode
  /** 触发器的 className（边框、宽度等落在触发器上） */
  className?: string
  /** 根节点（包着触发器与清除钮的 div）的 className，需要改外层宽度 / flex 占位时用 */
  rootClassName?: string
  id?: string
  name?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  /** 转发到真正获得焦点的触发器（FormField 的 controlProps 直接展开即可） */
  'aria-describedby'?: string
  'aria-invalid'?: boolean | 'true' | 'false'
}

/** 触发器里的选中项：图标在前，文字截断（只在有选项带图标时用；没有图标的 Select 仍走 Base UI 默认的纯文字）。 */
function OptionText<V extends string | number>({ o, fallback }: { o: SelectItem<V> | undefined; fallback: string }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      {o?.icon ? <span className="inline-flex shrink-0">{o.icon}</span> : null}
      <span className="truncate">{o?.label ?? fallback}</span>
    </span>
  )
}

/**
 * 替代 antd Select（无搜索、单选）。有搜索 / 多选 / 远程加载用 <Combobox>。
 * options 形态与 antd 一致（{ value, label, disabled }）；data-slot="select-trigger" 是 §1.3 的边界锚点。
 * 受控与非受控都支持（value / defaultValue）。清除钮是触发器的兄弟节点（不嵌套在 <button> 里，键盘可达）。
 * 读 ReadonlyContext（门禁 N5）。
 */
function Select<V extends string | number = string>({
  options,
  value,
  defaultValue,
  onValueChange,
  placeholder,
  allowClear,
  size = 'md',
  status,
  variant,
  disabled,
  loading,
  ignoreReadonly = false,
  popupMatchWidth = true,
  emptyText = '暂无数据',
  className,
  rootClassName,
  'aria-invalid': ariaInvalid,
  ...rest
}: SelectProps<V>) {
  const readonly = useReadonly()
  const locked = Boolean(disabled) || (readonly && !ignoreReadonly)
  const [inner, setInner] = useState<V | null>(defaultValue ?? null)
  const current = value !== undefined ? value : inner
  const items = options.map((o) => ({ value: o.value, label: o.label }))
  const set = (v: V | null) => {
    if (value === undefined) setInner(v)
    onValueChange?.(v)
  }
  const optionOf = new Map(options.map((o) => [o.value, o]))
  const clearable = allowClear && current !== null && current !== undefined && !locked
  return (
    <div className={cn('relative w-full min-w-0', rootClassName)} data-slot="select">
      <SelectPrimitive.Root<V> items={items} value={current ?? null} onValueChange={(v) => set(v ?? null)} disabled={locked}>
        <SelectPrimitive.Trigger
          data-slot="select-trigger"
          data-size={size}
          data-loading={loading ? 'true' : undefined}
          {...controlAttrs(status, variant)}
          {...(ariaInvalid ? { 'aria-invalid': ariaInvalid } : {})}
          className={cn(
            'group/select flex w-full min-w-0 items-center justify-between gap-1.5 text-left',
            controlHeight[size],
            controlText,
            controlSurface,
            clearable && 'pr-14',
            className,
          )}
          {...rest}
        >
          <SelectPrimitive.Value
            placeholder={placeholder}
            className="min-w-0 flex-1 truncate data-[placeholder]:text-[var(--cds-text-muted)]"
          >
            {options.some((o) => o.icon) ? (v: V | null) => (v == null ? placeholder : <OptionText o={optionOf.get(v)} fallback={String(v)} />) : undefined}
          </SelectPrimitive.Value>
          {loading ? <Loader2 aria-label="加载中" className="size-4 shrink-0 animate-spin text-[var(--cds-text-tertiary)] motion-reduce:animate-none" /> : null}
          <SelectPrimitive.Icon className="inline-flex shrink-0 text-[var(--cds-text-tertiary)] transition-[rotate] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none group-data-[popup-open]/select:rotate-180">
            <ChevronDown className="size-4" />
          </SelectPrimitive.Icon>
        </SelectPrimitive.Trigger>
        <SelectPrimitive.Portal>
          <SelectPrimitive.Positioner sideOffset={4} alignItemWithTrigger={false} className="z-[1050]">
            <SelectPrimitive.Popup
              data-slot="select-content"
              data-cds-popup=""
              className={cn(
                'max-h-[var(--available-height)] overflow-y-auto p-1',
                popupMatchWidth ? 'min-w-[var(--anchor-width)]' : 'min-w-[8rem]',
                popupSurface,
                popupMotion,
              )}
            >
              {options.length === 0 ? (
                <div data-slot="select-empty" className="px-2 py-1.5 text-footnote text-[var(--cds-text-muted)]">{emptyText}</div>
              ) : null}
              <SelectPrimitive.List>
                {options.map((o) => (
                  <SelectPrimitive.Item key={o.value} value={o.value} disabled={o.disabled} data-slot="select-item" className={cn(popupItem, 'justify-between')}>
                    {o.icon ? <span className="inline-flex shrink-0">{o.icon}</span> : null}
                    <SelectPrimitive.ItemText className="min-w-0 flex-1 truncate">{o.label}</SelectPrimitive.ItemText>
                    <SelectPrimitive.ItemIndicator className="inline-flex text-[var(--cds-interact)]">
                      <Check className="size-4" />
                    </SelectPrimitive.ItemIndicator>
                  </SelectPrimitive.Item>
                ))}
              </SelectPrimitive.List>
            </SelectPrimitive.Popup>
          </SelectPrimitive.Positioner>
        </SelectPrimitive.Portal>
      </SelectPrimitive.Root>
      {clearable ? (
        <button
          type="button"
          data-slot="select-clear"
          aria-label="清除"
          onClick={() => set(null)}
          className="absolute right-9 top-1/2 inline-flex size-4 -translate-y-1/2 items-center justify-center rounded-full text-[var(--cds-text-tertiary)] transition-[color,scale] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:text-foreground active:scale-90"
        >
          <X className="size-3" />
        </button>
      ) : null}
    </div>
  )
}

export { Select }
