// 思考强度档位的展示口径（单一定义）。
// 档位枚举映射 Claude Agent SDK 的 effort 参数（low | medium | high | max），
// 对应暖色递进色彩令牌（碧青 → 钴蓝 → 琥珀金 → 陶土橙）。
import type { Effort } from '../api/ai.ts'

export const EFFORTS: Effort[] = ['low', 'medium', 'high', 'max']

export const DEFAULT_EFFORT: Effort = 'high'

export const EFFORT_LABEL: Record<Effort, string> = {
  low: '低',
  medium: '中',
  high: '高',
  max: '极高',
}

export const EFFORT_DESC: Record<Effort, string> = {
  low: '轻量思考 · 响应最快，适合快速查询',
  medium: '标准思考 · 兼顾质量与速度，日常排障',
  high: '深度推理 · 默认推荐，充分排查根因',
  max: '极限深度 · 多步假设验证，复杂根因',
}

export const EFFORT_TONE: Record<Effort, { track: string; text: string; tint: string }> = {
  low: {
    track: 'var(--cds-effort-low)',
    text: 'var(--cds-effort-low-text)',
    tint: 'var(--cds-effort-low-tint)',
  },
  medium: {
    track: 'var(--cds-effort-medium)',
    text: 'var(--cds-effort-medium-text)',
    tint: 'var(--cds-effort-medium-tint)',
  },
  high: {
    track: 'var(--cds-effort-high)',
    text: 'var(--cds-effort-high-text)',
    tint: 'var(--cds-effort-high-tint)',
  },
  max: {
    track: 'var(--cds-effort-max)',
    text: 'var(--cds-effort-max-text)',
    tint: 'var(--cds-effort-max-tint)',
  },
}

/** 按 low -> medium -> high -> max 规范序去重排序（缺省返回全部 4 档） */
export function sortEfforts(levels?: readonly Effort[]): Effort[] {
  if (!levels || levels.length === 0) return [...EFFORTS]
  const set = new Set<Effort>(levels)
  const sorted = EFFORTS.filter((e) => set.has(e))
  return sorted.length > 0 ? sorted : [...EFFORTS]
}

/** 未知档位（如后端返回了平台未登记的值）回落原样显示，不编造 */
export const effortLabel = (v: string): string => EFFORT_LABEL[v as Effort] ?? v
