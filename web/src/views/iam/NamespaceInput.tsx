import { AutoComplete } from '../../components/ui/auto-complete'

/**
 * 命名空间输入框（替代 antd AutoComplete）：自由输入 + 候选下拉。
 * 与迁移前一致：每敲一个字符就回写（onChange），点选候选回写候选值；候选按「输入文字（trim、大小写不敏感）是否包含于候选」过滤；
 * 聚焦时通知外层按需拉取候选（onFocus）；禁用时（覆盖全部命名空间 / 只读）输入框不可编辑、下拉不展开。
 * 外观与键盘骨架来自 components/ui/auto-complete，这里只决定过滤与回写时机。
 */
export function NamespaceInput({
  value,
  options,
  disabled,
  placeholder,
  ariaLabel,
  onChange,
  onFocus,
}: {
  value: string
  options: readonly string[]
  disabled?: boolean
  placeholder?: string
  ariaLabel: string
  onChange: (next: string) => void
  onFocus?: () => void
}) {
  const needle = value.trim().toLowerCase()
  const items = options.filter((ns) => ns.toLowerCase().includes(needle)).map((ns) => ({ value: ns }))
  return (
    <AutoComplete
      items={items}
      inputValue={value}
      onInputValueChange={(v, reason) => {
        if (reason === 'input-change' || reason === 'item-press') onChange(v)
      }}
      onValueChange={(o) => onChange(o.value)}
      disabled={disabled}
      openOnInputClick
      inputProps={{ 'aria-label': ariaLabel, placeholder, autoComplete: 'off', onFocus }}
    />
  )
}
