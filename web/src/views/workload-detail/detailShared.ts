// 不从 badge.tsx 引类型：本文件被 node 侧的 tests/*.ts 直接 import，其 tsconfig 没有 jsx 设置
type Tone = 'neutral' | 'interact' | 'success' | 'info' | 'warning' | 'high' | 'error'

// 详情页预设色名到 Badge tone 的映射：processing / blue → info；cyan → interact；purple → neutral；orange → warning；其余按语义同名。
const COLOR_TO_TONE: Record<string, Tone> = {
  default: 'neutral',
  processing: 'info',
  blue: 'info',
  geekblue: 'info',
  cyan: 'interact',
  purple: 'neutral',
  orange: 'warning',
  gold: 'warning',
  green: 'success',
  success: 'success',
  warning: 'warning',
  error: 'error',
}

export function tagTone(color?: string): Tone {
  return (color && COLOR_TO_TONE[color]) || 'neutral'
}

/** 详情页内的资源链接：info 色、无下划线；.cds-link 未分层，压得过 antd 注入的 a 规则 */
export const INFO_LINK = 'cds-link [--cds-link-color:var(--cds-info)]'
