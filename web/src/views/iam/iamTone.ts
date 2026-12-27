// IAM 页面共用：作用域 → Badge 色调（唯一来源）。迁移前用 antd Tag 颜色名（purple / blue / cyan），
// 按手册 §3.3 映射：purple → neutral，blue / geekblue → info，cyan → interact。
import type { ScopeLevel } from '../../api/iam'

export type IamTone = 'neutral' | 'info' | 'interact' | 'warning'

export const SCOPE_TONE: Record<ScopeLevel, IamTone> = {
  platform: 'neutral',
  cluster: 'info',
  namespace: 'interact',
}

/** 未知作用域（后端新增枚举）回落成 neutral，与迁移前 `?? { color: 'default' }` 一致 */
export function scopeTone(scope: string): IamTone {
  return SCOPE_TONE[scope as ScopeLevel] ?? 'neutral'
}
