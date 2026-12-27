import { useEffect } from 'react'
import type { RefObject } from 'react'

/** 提交校验失败后聚焦容器里第一个 aria-invalid 的输入（手册 §1.2）；tick 每失败一次 +1 */
export function useFocusFirstInvalid(ref: RefObject<HTMLElement | null>, tick: number) {
  useEffect(() => {
    if (tick > 0) ref.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]')?.focus()
  }, [ref, tick])
}