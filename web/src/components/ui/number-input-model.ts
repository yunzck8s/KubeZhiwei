// NumberInput 的纯函数模型（antd InputNumber 的 min/max/step/precision/formatter/parser 语义），便于单测。

export interface NumberRules {
  min?: number
  max?: number
  step?: number
  /** 小数位数。**只有显式给出才取整**（antd 未设 precision 时保留输入的小数，B5） */
  precision?: number
}

export function clampNumber(v: number, min?: number, max?: number): number {
  let r = v
  if (typeof min === 'number' && r < min) r = min
  if (typeof max === 'number' && r > max) r = max
  return r
}

export function decimalsOf(n: number): number {
  if (!Number.isFinite(n)) return 0
  const s = String(n)
  if (s.includes('e-')) return Number(s.split('e-')[1]) + (s.split('e-')[0].split('.')[1]?.length ?? 0)
  return s.split('.')[1]?.length ?? 0
}

/** 显式 precision；没有则 undefined（解析与展示都不取整）。 */
export function effectivePrecision(rules: NumberRules): number | undefined {
  return typeof rules.precision === 'number' ? Math.min(100, Math.max(0, Math.floor(rules.precision))) : undefined
}

export function roundToPrecision(v: number, precision: number): number {
  const f = 10 ** precision
  return Math.round((v + Number.EPSILON * Math.sign(v)) * f) / f
}

export type NumberParser = (text: string) => number | null

// 只接受 [+-]整数或小数；仅「千分位逗号」（后跟恰好三位数字）被去掉，因此 '1,5'（欧式小数）与 '1 2' 都是非法输入，
// 0x10 / 1e3 同样拒绝。需要别的写法（带单位、百分号）请传 parser。
// 千分位写法必须是「1-3 位非 0 开头 + 每组恰好 3 位」：',123' 与 '0,500' 都不是合法数字（建议 1）
const PLAIN_NUMBER = /^[+-]?(\d+(\.\d*)?|\.\d+)$/
const GROUPED_NUMBER = /^[+-]?[1-9]\d{0,2}(,\d{3})+(\.\d*)?$/
const DEFAULT_PARSER: NumberParser = (text) => {
  const raw = text.trim()
  const t = GROUPED_NUMBER.test(raw) ? raw.replace(/,/g, '') : raw
  if (!PLAIN_NUMBER.test(t)) return null
  const n = Number(t)
  return Number.isFinite(n) ? n : null
}

/** 文本 → 数值：空串/非法返回 null；合法值夹到 [min,max]，仅在显式 precision 时取整。 */
export function parseNumberText(text: string, rules: NumberRules, parser: NumberParser = DEFAULT_PARSER): number | null {
  const n = parser(text)
  if (n === null || !Number.isFinite(n)) return null
  const p = effectivePrecision(rules)
  return clampNumber(p === undefined ? n : roundToPrecision(n, p), rules.min, rules.max)
}

/**
 * 输入过程中的「实时值」：文本能解析且本来就在 [min,max] 内才返回（不夹取、不取整以外的修正）；解析不了或越界返回 null，由失焦时再规整。
 * antd InputNumber 在值合法时每次按键都触发 onChange，派生 UI（开关可用、告警文案）靠它实时更新。
 */
export function parseLiveNumber(text: string, rules: NumberRules, parser: NumberParser = DEFAULT_PARSER): number | null {
  const n = parseNumberText(text, { ...rules, min: undefined, max: undefined }, parser)
  if (n === null) return null
  if (typeof rules.min === 'number' && n < rules.min) return null
  if (typeof rules.max === 'number' && n > rules.max) return null
  return n
}

/** 数值 → 展示文本：有 formatter 用 formatter，否则显式 precision 时固定小数位，否则原样。 */
export function formatNumberText(v: number | null | undefined, rules: NumberRules, formatter?: (v: number) => string): string {
  if (v === null || v === undefined || Number.isNaN(v)) return ''
  if (formatter) return formatter(v)
  const p = effectivePrecision(rules)
  return p === undefined ? String(v) : v.toFixed(p)
}

/** 步进（方向键 / 上下按钮）：空值或非有限值以 0（夹到 [min,max]）为起点再步进；结果夹到范围并去浮点误差。 */
export function stepNumber(current: number | null, dir: 1 | -1, rules: NumberRules, multiplier = 1): number {
  const step = (rules.step ?? 1) * multiplier
  const base = current !== null && Number.isFinite(current) ? current : clampNumber(0, rules.min, rules.max)
  const digits = Math.max(effectivePrecision(rules) ?? 0, decimalsOf(step), decimalsOf(base))
  return clampNumber(roundToPrecision(base + dir * step, digits), rules.min, rules.max)
}
