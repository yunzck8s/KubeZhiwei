import { useMemo } from 'react'
import { AutoComplete } from '../../components/ui/auto-complete'

/**
 * 域名输入框（替代 antd AutoComplete）：自由输入 + 候选下拉，候选不按输入过滤，输入每变一次就回写（与迁移前 onChange 一致）。
 * 外观与键盘骨架来自 components/ui/auto-complete。
 */
export function SlaDomainInput({
  value,
  options,
  onChange,
  placeholder,
  'aria-label': ariaLabel,
}: {
  value: string
  options: string[]
  onChange: (v: string) => void
  placeholder?: string
  'aria-label'?: string
}) {
  const items = useMemo(() => options.map((d) => ({ value: d })), [options])
  return (
    <AutoComplete
      items={items}
      inputValue={value}
      onInputValueChange={(v, reason) => {
        if (reason === 'input-change' || reason === 'item-press') onChange(v)
      }}
      onValueChange={(o) => onChange(o.value)}
      inputProps={{ 'aria-label': ariaLabel, placeholder, spellCheck: false, autoComplete: 'off', style: { fontFamily: 'var(--font-anthropic-mono)' } }}
    />
  )
}
