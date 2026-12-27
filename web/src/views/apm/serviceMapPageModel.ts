// 服务地图页面的类型与常量（从 views/ServiceMap.tsx 拆出，R4-APM-ML2）
export type MapViewMode = 'columns' | 'canvas2d'
export type MapScopeMode = 'business' | 'all'
export interface EgoState { centerId: string; hops: 1 | 2; history: string[] }

export const MIN_RPS_OPTIONS = [
  { value: 0, label: '全部流量' },
  { value: 0.1, label: '≥ 0.1 rps' },
  { value: 1, label: '≥ 1 rps' },
  { value: 10, label: '≥ 10 rps' },
  { value: 50, label: '≥ 50 rps' },
]

export const GROUP_ARROW_DEFS = [
  { id: 'cds-grp-arrow-muted', fill: 'var(--cds-border-strong)' },
  { id: 'cds-grp-arrow-interact', fill: 'var(--cds-interact)' },
  { id: 'cds-grp-arrow-warn', fill: 'var(--cds-warning)' },
  { id: 'cds-grp-arrow-err', fill: 'var(--cds-error)' },
] as const
