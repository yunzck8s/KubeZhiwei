import type { ApmDatasourceView } from '../../api/coroot'

export function hasDatasourceFields(v?: ApmDatasourceView | null): boolean {
  if (!v) return false
  return Boolean(
    v.clickhouseAddr ||
      v.clickhouseDatabase ||
      v.clickhouseUser ||
      v.passwordSet ||
      v.metricsEndpoint,
  )
}

// antd Tag color → Badge tone：orange→warning、processing→info、success→success、无色→neutral
export function sourceLabel(src?: string): { text: string; tone: 'neutral' | 'info' | 'success' | 'warning' } {
  switch (src) {
    case 'cluster_secret':
      return { text: '集群覆盖 Secret 生效', tone: 'warning' }
    case 'default_secret':
      return { text: '全局默认 Secret 生效', tone: 'info' }
    case 'env_config':
      return { text: '环境变量 / 配置文件生效', tone: 'neutral' }
    case 'auto':
      return { text: '集群内服务自动发现', tone: 'success' }
    default:
      return { text: '自动发现模式', tone: 'neutral' }
  }
}

export function formatIsoShort(ts?: string): string {
  if (!ts) return ''
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ts
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export interface ModalState {
  mode: 'create' | 'edit'
  initialScope: 'default' | 'cluster'
  existing?: ApmDatasourceView
}
