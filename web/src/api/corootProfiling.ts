import { apiGet } from './client'
import type { CorootChart } from './coroot'

export interface CorootProfileFrame {
  name: string
  total: number
  self: number
  base?: number
  comp?: number
  colorBy?: string
  children?: CorootProfileFrame[]
}

export interface ApmProfileTypeOption {
  type: string
  name: string
  category?: string
  unit?: string
}

export interface CorootApplicationProfile {
  clickhouseReady: boolean
  profiles: ApmProfileTypeOption[]
  instances: string[]
  profileType?: string
  diff?: boolean
  timeline?: CorootChart
  flamegraph?: CorootProfileFrame
}

export function getCorootApplicationProfile(params: {
  cluster: string
  appId: string
  from: string
  to?: string
  type: string
  instance: string
  zoomFrom?: number
  zoomTo?: number
  diff?: boolean
}): Promise<CorootApplicationProfile> {
  return apiGet<CorootApplicationProfile>('/apm/application/profiling', {
    cluster: params.cluster,
    app_id: params.appId,
    from: params.from,
    to: params.to || undefined,
    type: params.type || undefined,
    instance: params.instance || undefined,
    zoom_from: params.zoomFrom && params.zoomFrom > 0 ? params.zoomFrom : undefined,
    zoom_to: params.zoomTo && params.zoomTo > 0 ? params.zoomTo : undefined,
    diff: params.diff ? 'true' : undefined,
  })
}
