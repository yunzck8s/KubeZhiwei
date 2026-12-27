import type { HTMLAttributes, KeyboardEvent } from 'react'

/**
 * 可点击行（原 antd onRow onClick + cursor:pointer）。
 * 迁移前只有鼠标入口；这里加 tabIndex=0 与 Enter / 空格，键盘也能打开详情抽屉，关闭后焦点回到这一行。
 */
export function openRowProps(onOpen: () => void, enabled = true): HTMLAttributes<HTMLTableRowElement> {
  if (!enabled) return {}
  return {
    onClick: onOpen,
    tabIndex: 0,
    style: { cursor: 'pointer' },
    onKeyDown: (e: KeyboardEvent<HTMLTableRowElement>) => {
      if (e.target !== e.currentTarget || (e.key !== 'Enter' && e.key !== ' ')) return
      e.preventDefault()
      onOpen()
    },
  }
}
