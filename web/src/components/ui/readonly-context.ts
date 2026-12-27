import { createContext, useContext } from 'react'

/**
 * 只读上下文（DESIGN.md §2 范式四 / 门禁 N5）。
 * 由 <ReadonlyDisabled> 在无写权限/只读账号时提供 true。
 * `components/ui/**` 的全部表单控件与 <CdsButton> / <Button> 必须读取它，并以 `disabled || readonly` 合并，
 * 不得被显式 disabled={false} 覆盖。默认 false；嵌套时内层不会把外层的 true 改回 false。
 *
 * 约定（R1）：
 * - ReadonlyContext 会穿过 Portal。取消、关闭、展开、复制、重试、翻页等「非写」按钮必须显式传 `ignoreReadonly`
 *   （CdsButton 与 Button 都支持），否则放进 <ReadonlyDisabled> 子树会被只读账号禁用而无法关闭弹窗。
 * - 禁止在 Dialog / Sheet / ConfirmationDialog 内容根上把它重置为 false：弹窗里的写表单必须继续对只读账号禁用。
 *   N5 契约测试断言 components/ui/** 里不存在 `ReadonlyContext.Provider value={false}`。
 */
export const ReadonlyContext = createContext(false)

export function useReadonly(): boolean {
  return useContext(ReadonlyContext)
}
