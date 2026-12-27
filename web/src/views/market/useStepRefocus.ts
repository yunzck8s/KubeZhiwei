import { useEffect, useRef } from 'react'

/**
 * 向导换步后，如果焦点因为刚点过的按钮被换掉而丢了（落到 body 或对话框根节点），把它移到步骤内容容器（tabIndex={-1}），
 * 再按 Tab 直接进入新步骤的第一个控件。焦点仍在某个控件上（如「上一步」没被换掉）时不动，不抢键盘用户的位置。
 */
export function useStepRefocus(step: number, open: boolean) {
  const ref = useRef<HTMLDivElement>(null)
  const prev = useRef(step)
  useEffect(() => {
    if (prev.current === step) return
    prev.current = step
    if (!open) return
    const a = document.activeElement
    if (!a || a === document.body || a.getAttribute('role') === 'dialog') ref.current?.focus()
  }, [step, open])
  return ref
}
