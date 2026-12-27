import { useMemo, useRef } from 'react'
import { X } from 'lucide-react'
import { AutoComplete } from '../../components/ui/auto-complete'
import { useReadonly } from '../../components/ui/readonly-context'

/**
 * 自由输入 + 候选下拉（替代 antd AutoComplete + Input allowClear），供流量分析工具栏的「接口路径」「访客 IP」使用。
 * 与迁移前一致：候选按输入文字（大小写不敏感、包含）过滤、最多 50 条；点候选立即提交；
 * 回车：有高亮候选（弹层打开时自动高亮第一个）就提交该候选，否则提交 trim 后的输入；失焦提交 trim 后的输入；清空（含点清除钮）立即提交空值。
 * 外观与键盘骨架来自 components/ui/auto-complete。
 */
export function SuggestInput({
  draft,
  committed,
  options,
  placeholder,
  ariaLabel,
  className,
  onDraft,
  onCommit,
}: {
  draft: string
  committed: string
  options: readonly string[]
  placeholder: string
  ariaLabel: string
  className?: string
  /** 输入框文字变化（含清空） */
  onDraft: (v: string) => void
  /** 提交一个值；picked 为 true 表示点选 / 回车选中了候选（迁移前 onSelect），否则是回车、失焦、清空 */
  onCommit: (v: string, picked: boolean) => void
}) {
  const readonly = useReadonly()
  const inputRef = useRef<HTMLInputElement>(null)
  const items = useMemo<{ value: string }[]>(() => {
    const q = draft.trim().toLowerCase()
    return options
      .filter((p) => !q || p.toLowerCase().includes(q))
      .slice(0, 50)
      .map((value) => ({ value }))
  }, [options, draft])

  const commitDraft = () => {
    const trimmed = draft.trim()
    if (trimmed !== committed) onCommit(trimmed, false)
  }

  return (
    <AutoComplete
      size="sm"
      className={className}
      items={items}
      inputValue={draft}
      autoHighlight
      disabled={readonly}
      ref={inputRef}
      onInputValueChange={(v, reason) => {
        if (reason === 'input-change' || reason === 'item-press') onDraft(v)
        if (reason === 'input-change' && v === '' && committed !== '') onCommit('', false)
      }}
      onValueChange={(o) => {
        onDraft(o.value)
        onCommit(o.value.trim(), true)
      }}
      inputProps={{
        'aria-label': ariaLabel,
        placeholder,
        onBlur: commitDraft,
        onKeyDown: (e) => {
          if (e.key !== 'Enter' || e.nativeEvent.isComposing || e.keyCode === 229) return
          // 有高亮候选时回车由 Base UI 选中并走 onValueChange，这里不重复提交
          if (e.currentTarget.getAttribute('aria-activedescendant')) return
          commitDraft()
        },
      }}
      endSlot={
        draft !== '' && !readonly ? (
          <button
            type="button"
            data-slot="input-group-button"
            aria-label="清除"
            // 不让输入框失焦：失焦会先按旧文字提交一次
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => {
              onDraft('')
              if (committed !== '') onCommit('', false)
              inputRef.current?.focus()
            }}
            className="inline-flex size-4 shrink-0 items-center justify-center rounded-full text-[var(--cds-text-tertiary)] hover:text-foreground"
          >
            <X className="size-3" />
          </button>
        ) : null
      }
    />
  )
}
