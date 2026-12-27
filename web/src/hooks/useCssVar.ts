import { useSyncExternalStore } from 'react'

import { readCssVar, subscribeCssVars } from '../lib/cssVar'

/** 读取 CSS 变量并在 data-mode / data-accent / data-density 变化时重渲染（Canvas、ECharts 取令牌色用）。 */
export function useCssVar(name: string, fallback = ''): string {
  return useSyncExternalStore(
    (cb) => subscribeCssVars(cb),
    () => readCssVar(name, undefined, fallback),
    () => fallback,
  )
}
