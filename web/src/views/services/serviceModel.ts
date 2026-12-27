// Services 页的纯函数与常量（无 antd 依赖）：URL 段 → 标签页、Service 展示文本。
import type { Service } from '../../api/types'

export type Tab = 'svc' | 'ing'
// URL 复数段（kubectl 官方资源名）→ 组件内既有短 key；同时充当非法值白名单
export const TAB_BY_SEG: Record<string, Tab> = { services: 'svc', ingresses: 'ing' }
export const LABEL: Record<Tab, string> = { svc: 'Services', ing: 'Ingresses' }

// Service 类型 → Badge tone（antd Tag：blue→info、orange→warning、purple→neutral、default→neutral）
export function svcTypeTone(t?: string): 'info' | 'warning' | 'neutral' {
  if (t === 'LoadBalancer') return 'info'
  if (t === 'NodePort') return 'warning'
  return 'neutral'
}

export function portsText(s: Service): string {
  const ps = s.spec?.ports ?? []
  if (ps.length === 0) return '—'
  return ps
    .map((p) => {
      const np = p.nodePort ? `:${p.nodePort}` : ''
      return `${p.port}${np}/${p.protocol ?? 'TCP'}`
    })
    .join(', ')
}

export function externalIpText(s: Service): string {
  const lb = (s.status?.loadBalancer?.ingress ?? []).map((i) => i.ip || i.hostname).filter(Boolean) as string[]
  if (lb.length > 0) return lb.join(', ')
  const ext = s.spec?.externalIPs ?? []
  if (ext.length > 0) return ext.join(', ')
  return s.spec?.type === 'LoadBalancer' ? '<pending>' : '<none>'
}

// Service spec.ports 的元素类型（抽屉端口表用）
export type SvcPort = NonNullable<NonNullable<Service['spec']>['ports']>[number]
