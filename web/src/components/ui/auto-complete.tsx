import { forwardRef, type InputHTMLAttributes, type ReactNode } from 'react'
import { Combobox as ComboboxPrimitive } from '@animate-ui/react/primitives/base-ui/combobox'
import { Check } from 'lucide-react'

import { cn } from '@/lib/cn'
import { compositeShell, controlHeight, popupItem, popupMotion, popupSurface } from './control-styles'
import { useReadonly } from './readonly-context'

export interface AutoCompleteOption {
  value: string
  label?: string
}

export interface AutoCompleteProps {
  /** 候选。调用方自己过滤好（本组件不过滤：自由输入的文字不一定在候选里） */
  items: readonly AutoCompleteOption[]
  /** 输入框里的文字（受控） */
  inputValue: string
  /** reason 原样透传 Base UI：'input-change'（敲键盘）、'item-press'（点候选）等；各页按迁移前的提交时机自己挑 */
  onInputValueChange: (value: string, reason: string) => void
  /** 选中候选（点击或有高亮时回车）。组件本身不持有选中值（value 恒为 null），所以同一个候选能被连续选中 */
  onValueChange?: (option: AutoCompleteOption) => void
  size?: 'sm' | 'md'
  className?: string
  /** 禁用。只读账号（ReadonlyDisabled 子树内）无论是否传入都禁用 */
  disabled?: boolean
  /** 弹层打开时自动高亮第一个候选 */
  autoHighlight?: boolean
  /** 点输入框就展开候选 */
  openOnInputClick?: boolean
  /** 输入框右侧的附件（如清除钮），放在输入组里 */
  endSlot?: ReactNode
  /** 透传给 <input>：aria-label、placeholder、onBlur、onKeyDown、onFocus、style、className 等 */
  inputProps?: Omit<InputHTMLAttributes<HTMLInputElement>, 'value' | 'defaultValue' | 'onChange' | 'disabled'>
}

/**
 * 自由输入 + 候选下拉（antd AutoComplete 的替代）。
 * 只提供外观与键盘骨架：输入框、候选弹层、选中勾；各页的提交时机（回车、失焦、点候选）由调用方通过 inputProps / 回调决定。
 * 回车约定：有高亮候选时 Base UI 自己选中并走 onValueChange，调用方的 onKeyDown 里用 aria-activedescendant 判断后不要重复提交；
 * 输入法组词中的回车（isComposing / keyCode 229）调用方自行忽略。
 * 候选为空时不渲染弹层。
 */
export const AutoComplete = forwardRef<HTMLInputElement, AutoCompleteProps>(function AutoComplete(
  { items, inputValue, onInputValueChange, onValueChange, size = 'md', className, disabled, autoHighlight, openOnInputClick, endSlot, inputProps },
  ref,
) {
  const readonly = useReadonly()
  const locked = Boolean(disabled) || readonly
  const { className: inputClassName, onKeyDown: userOnKeyDown, ...restInputProps } = inputProps ?? {}
  const list = items as AutoCompleteOption[]
  return (
    <ComboboxPrimitive.Root<AutoCompleteOption>
      items={list}
      filteredItems={list}
      value={null}
      onValueChange={(o) => {
        if (o) onValueChange?.(o)
      }}
      inputValue={inputValue}
      onInputValueChange={(v, d) => onInputValueChange(v, d.reason)}
      itemToStringLabel={(o) => o.label ?? o.value}
      isItemEqualToValue={(a, b) => a.value === b.value}
      autoHighlight={autoHighlight}
      openOnInputClick={openOnInputClick}
      filter={null}
      disabled={locked}
    >
      <ComboboxPrimitive.InputGroup
        data-slot="input-group"
        data-cds-composite-input=""
        aria-invalid={restInputProps['aria-invalid']}
        data-disabled={locked ? '' : undefined}
        className={cn(compositeShell, controlHeight[size], className)}
      >
        <ComboboxPrimitive.Input
          ref={ref}
          data-slot="input-group-control"
          className={cn(
            'h-full min-w-0 flex-1 bg-transparent text-body outline-none placeholder:text-[var(--cds-text-muted)] disabled:cursor-not-allowed',
            inputClassName,
          )}
          {...restInputProps}
          onKeyDown={(e) => {
            if (e.key === 'Escape' && e.currentTarget.getAttribute('aria-expanded') !== 'true') {
              e.preventBaseUIHandler()
            }
            userOnKeyDown?.(e)
          }}
        />
        {!locked ? endSlot : null}
      </ComboboxPrimitive.InputGroup>
      {list.length > 0 ? (
        <ComboboxPrimitive.Portal>
          <ComboboxPrimitive.Positioner sideOffset={4} className="z-[1050]">
            <ComboboxPrimitive.Popup
              data-slot="combobox-content"
              data-cds-popup=""
              className={cn('max-h-[var(--available-height)] min-w-[var(--anchor-width)] max-w-[min(var(--available-width),max(var(--anchor-width),24rem))] overflow-y-auto p-1', popupSurface, popupMotion)}
            >
              <ComboboxPrimitive.List>
                {(o: AutoCompleteOption) => (
                  <ComboboxPrimitive.Item key={o.value} value={o} data-slot="combobox-item" className={cn(popupItem, 'justify-between')}>
                    <span className="min-w-0 flex-1 truncate" title={o.label ?? o.value}>{o.label ?? o.value}</span>
                    <ComboboxPrimitive.ItemIndicator className="inline-flex text-[var(--cds-interact)]">
                      <Check className="size-4" />
                    </ComboboxPrimitive.ItemIndicator>
                  </ComboboxPrimitive.Item>
                )}
              </ComboboxPrimitive.List>
            </ComboboxPrimitive.Popup>
          </ComboboxPrimitive.Positioner>
        </ComboboxPrimitive.Portal>
      ) : null}
    </ComboboxPrimitive.Root>
  )
})
