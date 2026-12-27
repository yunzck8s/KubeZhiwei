// <Form> 的纯函数模型（antd Form 的 rules/validateStatus/回车提交语义），便于单测。

export interface FieldErrorLike {
  message?: string
}

/** RHF 的 FieldError 带 DOM `ref`（含循环引用），遍历时必须跳过这些键 */
const SKIP_KEYS = new Set(['ref', 'type', 'types', 'root'])

/** 取字段错误文案（RHF 的 FieldError 或嵌套对象的首个 message）。无错误返回 undefined。带环检测。 */
export function errorMessageOf(error: unknown, seen: WeakSet<object> = new WeakSet()): string | undefined {
  if (!error || typeof error !== 'object') return undefined
  if (seen.has(error)) return undefined
  seen.add(error)
  const e = error as FieldErrorLike & Record<string, unknown>
  if (typeof e.message === 'string' && e.message !== '') return e.message
  // useFieldArray 的整体错误（如 min(1)）落在 errors.<数组名>.root.message，字段自身没有 message 时取它（先于各行错误）
  const root = e.root
  if (root && typeof root === 'object') {
    const m = (root as FieldErrorLike).message
    if (typeof m === 'string' && m !== '') return m
  }
  for (const [k, v] of Object.entries(e)) {
    if (SKIP_KEYS.has(k)) continue
    const m = errorMessageOf(v, seen)
    if (m) return m
  }
  return undefined
}
/**
 * 回车是否应被拦截而不触发表单隐式提交：中文输入法组词态（isComposing 或 keyCode 229）下的回车是「选词确认」，
 * 不是提交（DESIGN §4.2 门禁 #12 对 <Form> 的延伸）。多行 textarea 内的回车换行也不应提交（浏览器本就不会）。
 */
export function shouldBlockEnterSubmit(e: { key: string; keyCode?: number; nativeEvent?: { isComposing?: boolean } }): boolean {
  return e.key === 'Enter' && (Boolean(e.nativeEvent?.isComposing) || e.keyCode === 229)
}

/** antd `required` 星标：schema 里该字段是否必填由调用方显式传，这里只给统一的 label 装饰规则。 */
export function labelWithRequired(label: string, required?: boolean): string {
  return required ? `${label} *` : label
}
