/**
 * 读取 CSS 变量的当前值（DESIGN §1.1 / mapping 的 `theme.useToken` 行）。Canvas / ECharts 等不能写 var(--x) 的地方用它取令牌色，
 * 值随 <html data-mode / data-accent / data-density> 变化，所以调用方必须订阅变化（见 hooks/useCssVar.ts），不能只在模块加载时读一次。
 */
export function readCssVar(name: string, el: Element | null = typeof document === 'undefined' ? null : document.documentElement, fallback = ''): string {
  if (!el || typeof getComputedStyle === 'undefined') return fallback
  const key = name.startsWith('--') ? name : `--${name}`
  const v = getComputedStyle(el).getPropertyValue(key).trim()
  return v === '' ? fallback : v
}

/** 会让令牌值翻转的 <html> 属性；订阅它们即可在主题 / 强调色 / 密度切换时重读。 */
export const CSS_VAR_ATTRIBUTES = ['data-mode', 'data-accent', 'data-density', 'class', 'style'] as const

/** 订阅 <html> 上令牌相关属性的变化；返回取消订阅函数。 */
export function subscribeCssVars(onChange: () => void, el: Element | null = typeof document === 'undefined' ? null : document.documentElement): () => void {
  if (!el || typeof MutationObserver === 'undefined') return () => {}
  const mo = new MutationObserver(onChange)
  mo.observe(el, { attributes: true, attributeFilter: [...CSS_VAR_ATTRIBUTES] })
  return () => mo.disconnect()
}
