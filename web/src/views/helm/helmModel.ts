// Helm 页共用的纯函数：状态 / 应用市场标签颜色 → ui/badge 的 tone（手册 §3.3：processing → info，default → neutral）。
import type { BadgeProps } from '../../components/ui/badge'

type Tone = NonNullable<BadgeProps['tone']>

/** Helm release 状态 → 标签色调（来自原 Helm.tsx statusColor：deployed 绿、failed 红、superseded 灰、pending* 黄、其余蓝） */
export function statusTone(st?: string): Tone {
  const s = (st ?? '').toLowerCase()
  if (s === 'deployed') return 'success'
  if (s === 'failed') return 'error'
  if (s === 'superseded') return 'neutral'
  if (s.startsWith('pending')) return 'warning'
  return 'info'
}

/** marketModel 的 badge.tagColor（antd 颜色名）→ tone：blue → info，orange → warning，success → success，default → neutral */
export function marketTone(tagColor: 'blue' | 'orange' | 'success' | 'default'): Tone {
  if (tagColor === 'blue') return 'info'
  if (tagColor === 'orange') return 'warning'
  if (tagColor === 'success') return 'success'
  return 'neutral'
}
