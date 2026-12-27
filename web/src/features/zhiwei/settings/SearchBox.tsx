// 知微设置里的搜索框（带清除钮）：输入法组词期间不向外汇报搜索词，compositionend 时一次性提交最终文本。
// 与 components/list.tsx 的 ResourceToolbar 同一做法（审查 J-16）：搜索词会被接到过滤 / 接口上，组词每个字母都汇报会白发请求。
import { useState, type KeyboardEvent } from 'react'
import { Search } from 'lucide-react'
import { Input } from '../../../components/ui/input'

export function SearchBox({
  value,
  onChange,
  placeholder,
  width,
  onKeyDown,
}: {
  value: string
  onChange: (v: string) => void
  placeholder: string
  width: number
  onKeyDown?: (e: KeyboardEvent<HTMLInputElement>) => void
}) {
  const [draft, setDraft] = useState<string | null>(null)
  return (
    <div style={{ width, maxWidth: '100%' }}>
      <Input
        allowClear
        size="small"
        prefix={<Search size={14} aria-hidden="true" />}
        placeholder={placeholder}
        aria-label={placeholder}
        value={draft ?? value}
        onValueChange={(v) => (draft === null ? onChange(v) : setDraft(v))}
        onCompositionStart={(e) => setDraft(e.currentTarget.value)}
        onCompositionEnd={(e) => {
          setDraft(null)
          onChange(e.currentTarget.value)
        }}
        onKeyDown={onKeyDown}
        onClear={() => onChange('')}
      />
    </div>
  )
}
