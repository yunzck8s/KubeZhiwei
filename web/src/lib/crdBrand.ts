// CRD 生态归类与离线品牌视觉元数据（与后端 service/crd_brand.go 保持同源规则）。
// 本模块仅依赖纯 TypeScript 与 CSS 设计令牌变量名，不引入 React / AntD 运行时，供单元测试与组件共用。

export type CrdEcosystem =
  | 'observability'
  | 'networking'
  | 'storage'
  | 'security'
  | 'delivery'
  | 'middleware'
  | 'custom'

export type CrdBrandKey =
  | 'victoriametrics'
  | 'prometheus'
  | 'grafana'
  | 'opentelemetry'
  | 'deepflow'
  | 'cilium'
  | 'calico'
  | 'istio'
  | 'traefik'
  | 'apisix'
  | 'nginx'
  | 'gateway-api'
  | 'metallb'
  | 'envoy'
  | 'velero'
  | 'longhorn'
  | 'rook-ceph'
  | 'minio'
  | 'cert-manager'
  | 'kyverno'
  | 'external-secrets'
  | 'sealed-secrets'
  | 'argo'
  | 'flux'
  | 'kubevirt'
  | 'clickhouse'
  | 'redis'
  | 'mysql'
  | 'postgresql'
  | 'kafka'
  | 'rabbitmq'
  | 'elasticsearch'
  | 'custom'

export interface CrdBrandMeta {
  brandKey: CrdBrandKey
  ecosystem: CrdEcosystem
  ecosystemLabel: string
  brandLabel: string
  accentVar: string
  bgTintVar: string
  monogram: string
}

export const CRD_ECOSYSTEM_ORDER: CrdEcosystem[] = [
  'observability',
  'networking',
  'storage',
  'security',
  'delivery',
  'middleware',
  'custom',
]

export const CRD_ECOSYSTEM_LABELS: Record<CrdEcosystem, string> = {
  observability: '可观测与监控',
  networking: '网络与服务网格',
  storage: '存储与灾备',
  security: '安全与证书治理',
  delivery: '应用交付与虚拟化',
  middleware: '数据与中间件',
  custom: '其他扩展资源',
}

interface BrandSpec {
  ecosystem: CrdEcosystem
  brandLabel: string
  accentVar: string
  bgTintVar: string
}

const BRAND_SPECS: Record<Exclude<CrdBrandKey, 'custom'>, BrandSpec> = {
  victoriametrics: {
    ecosystem: 'observability',
    brandLabel: 'VictoriaMetrics',
    accentVar: 'var(--cds-clay)',
    bgTintVar: 'var(--cds-tint-brand)',
  },
  prometheus: {
    ecosystem: 'observability',
    brandLabel: 'Prometheus',
    accentVar: 'var(--cds-warning)',
    bgTintVar: 'var(--cds-tint-warning)',
  },
  grafana: {
    ecosystem: 'observability',
    brandLabel: 'Grafana Stack',
    accentVar: 'var(--cds-warning)',
    bgTintVar: 'var(--cds-tint-warning)',
  },
  opentelemetry: {
    ecosystem: 'observability',
    brandLabel: 'OpenTelemetry',
    accentVar: 'var(--cds-series-purple)',
    bgTintVar: 'var(--cds-tint-purple)',
  },
  deepflow: {
    ecosystem: 'observability',
    brandLabel: 'DeepFlow',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  cilium: {
    ecosystem: 'networking',
    brandLabel: 'Cilium eBPF',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  calico: {
    ecosystem: 'networking',
    brandLabel: 'Calico',
    accentVar: 'var(--cds-warning)',
    bgTintVar: 'var(--cds-tint-warning)',
  },
  istio: {
    ecosystem: 'networking',
    brandLabel: 'Istio',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  traefik: {
    ecosystem: 'networking',
    brandLabel: 'Traefik',
    accentVar: 'var(--cds-series-cyan)',
    bgTintVar: 'var(--cds-tint-cyan)',
  },
  apisix: {
    ecosystem: 'networking',
    brandLabel: 'APISIX',
    accentVar: 'var(--cds-clay)',
    bgTintVar: 'var(--cds-tint-brand)',
  },
  nginx: {
    ecosystem: 'networking',
    brandLabel: 'NGINX',
    accentVar: 'var(--cds-success)',
    bgTintVar: 'var(--cds-tint-success)',
  },
  'gateway-api': {
    ecosystem: 'networking',
    brandLabel: 'Gateway API',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  metallb: {
    ecosystem: 'networking',
    brandLabel: 'MetalLB',
    accentVar: 'var(--cds-series-purple)',
    bgTintVar: 'var(--cds-tint-purple)',
  },
  envoy: {
    ecosystem: 'networking',
    brandLabel: 'Envoy / Contour',
    accentVar: 'var(--cds-series-purple)',
    bgTintVar: 'var(--cds-tint-purple)',
  },
  velero: {
    ecosystem: 'storage',
    brandLabel: 'Velero',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  longhorn: {
    ecosystem: 'storage',
    brandLabel: 'Longhorn',
    accentVar: 'var(--cds-clay)',
    bgTintVar: 'var(--cds-tint-brand)',
  },
  'rook-ceph': {
    ecosystem: 'storage',
    brandLabel: 'Rook Ceph',
    accentVar: 'var(--cds-error)',
    bgTintVar: 'var(--cds-tint-error)',
  },
  minio: {
    ecosystem: 'storage',
    brandLabel: 'MinIO',
    accentVar: 'var(--cds-error)',
    bgTintVar: 'var(--cds-tint-error)',
  },
  'cert-manager': {
    ecosystem: 'security',
    brandLabel: 'Cert-Manager',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  kyverno: {
    ecosystem: 'security',
    brandLabel: 'Kyverno',
    accentVar: 'var(--cds-success)',
    bgTintVar: 'var(--cds-tint-success)',
  },
  'external-secrets': {
    ecosystem: 'security',
    brandLabel: 'External Secrets',
    accentVar: 'var(--cds-warning)',
    bgTintVar: 'var(--cds-tint-warning)',
  },
  'sealed-secrets': {
    ecosystem: 'security',
    brandLabel: 'Sealed Secrets',
    accentVar: 'var(--cds-series-purple)',
    bgTintVar: 'var(--cds-tint-purple)',
  },
  argo: {
    ecosystem: 'delivery',
    brandLabel: 'Argo',
    accentVar: 'var(--cds-clay)',
    bgTintVar: 'var(--cds-tint-brand)',
  },
  flux: {
    ecosystem: 'delivery',
    brandLabel: 'FluxCD',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  kubevirt: {
    ecosystem: 'delivery',
    brandLabel: 'KubeVirt',
    accentVar: 'var(--cds-series-cyan)',
    bgTintVar: 'var(--cds-tint-cyan)',
  },
  clickhouse: {
    ecosystem: 'middleware',
    brandLabel: 'ClickHouse',
    accentVar: 'var(--cds-warning)',
    bgTintVar: 'var(--cds-tint-warning)',
  },
  redis: {
    ecosystem: 'middleware',
    brandLabel: 'Redis',
    accentVar: 'var(--cds-error)',
    bgTintVar: 'var(--cds-tint-error)',
  },
  mysql: {
    ecosystem: 'middleware',
    brandLabel: 'MySQL',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  postgresql: {
    ecosystem: 'middleware',
    brandLabel: 'PostgreSQL',
    accentVar: 'var(--cds-info)',
    bgTintVar: 'var(--cds-tint-info)',
  },
  kafka: {
    ecosystem: 'middleware',
    brandLabel: 'Kafka',
    accentVar: 'var(--cds-series-purple)',
    bgTintVar: 'var(--cds-tint-purple)',
  },
  rabbitmq: {
    ecosystem: 'middleware',
    brandLabel: 'RabbitMQ',
    accentVar: 'var(--cds-clay)',
    bgTintVar: 'var(--cds-tint-brand)',
  },
  elasticsearch: {
    ecosystem: 'middleware',
    brandLabel: 'Elasticsearch',
    accentVar: 'var(--cds-series-cyan)',
    bgTintVar: 'var(--cds-tint-cyan)',
  },
}

// 自定义兜底 Monogram 的调色板：严格仅使用 web/src/styles/tokens.css 已声明的变量
const FALLBACK_PALETTE: ReadonlyArray<{ accentVar: string; bgTintVar: string }> = [
  { accentVar: 'var(--cds-clay)', bgTintVar: 'var(--cds-tint-brand)' },
  { accentVar: 'var(--cds-info)', bgTintVar: 'var(--cds-tint-info)' },
  { accentVar: 'var(--cds-success)', bgTintVar: 'var(--cds-tint-success)' },
  { accentVar: 'var(--cds-warning)', bgTintVar: 'var(--cds-tint-warning)' },
  { accentVar: 'var(--cds-series-purple)', bgTintVar: 'var(--cds-tint-purple)' },
  { accentVar: 'var(--cds-series-cyan)', bgTintVar: 'var(--cds-tint-cyan)' },
]

function detectByGroupAndKind(
  group: string,
  kind: string,
  categories?: string[],
): { brandKey: CrdBrandKey; ecosystem: CrdEcosystem } {
  const g = group.trim().toLowerCase()
  const k = kind.trim().toLowerCase()
  const cats = (categories ?? []).join(',').toLowerCase()

  if (g.includes('victoriametrics')) return { ecosystem: 'observability', brandKey: 'victoriametrics' }
  if (g === 'monitoring.coreos.com' || g.includes('prometheus')) {
    return { ecosystem: 'observability', brandKey: 'prometheus' }
  }
  if (g.includes('grafana.com') || g.includes('loki') || g.includes('tempo')) {
    return { ecosystem: 'observability', brandKey: 'grafana' }
  }
  if (g.includes('opentelemetry')) return { ecosystem: 'observability', brandKey: 'opentelemetry' }
  if (g.includes('deepflow')) return { ecosystem: 'observability', brandKey: 'deepflow' }

  if (g.includes('cilium.io')) return { ecosystem: 'networking', brandKey: 'cilium' }
  if (g.includes('calico') || g.includes('projectcalico')) return { ecosystem: 'networking', brandKey: 'calico' }
  if (g.includes('istio.io')) return { ecosystem: 'networking', brandKey: 'istio' }
  if (g.includes('traefik')) return { ecosystem: 'networking', brandKey: 'traefik' }
  if (g.includes('apisix')) return { ecosystem: 'networking', brandKey: 'apisix' }
  if (g.includes('nginx')) return { ecosystem: 'networking', brandKey: 'nginx' }
  if (g === 'gateway.networking.k8s.io') return { ecosystem: 'networking', brandKey: 'gateway-api' }
  if (g.includes('metallb')) return { ecosystem: 'networking', brandKey: 'metallb' }
  if (g.includes('envoyproxy') || g.includes('projectcontour')) {
    return { ecosystem: 'networking', brandKey: 'envoy' }
  }

  if (g.includes('velero.io')) return { ecosystem: 'storage', brandKey: 'velero' }
  if (g.includes('longhorn.io')) return { ecosystem: 'storage', brandKey: 'longhorn' }
  if (g.includes('rook.io')) return { ecosystem: 'storage', brandKey: 'rook-ceph' }
  if (g.includes('min.io') || g.includes('minio')) return { ecosystem: 'storage', brandKey: 'minio' }

  if (g.includes('cert-manager.io')) return { ecosystem: 'security', brandKey: 'cert-manager' }
  if (g.includes('kyverno.io') || g.includes('wgpolicyk8s.io')) return { ecosystem: 'security', brandKey: 'kyverno' }
  if (g.includes('external-secrets.io')) return { ecosystem: 'security', brandKey: 'external-secrets' }
  if (g.includes('bitnami.com') && k.includes('sealedsecret')) {
    return { ecosystem: 'security', brandKey: 'sealed-secrets' }
  }

  if (g.includes('argoproj.io')) return { ecosystem: 'delivery', brandKey: 'argo' }
  if (g.includes('fluxcd.io')) return { ecosystem: 'delivery', brandKey: 'flux' }
  if (g.includes('kubevirt.io')) return { ecosystem: 'delivery', brandKey: 'kubevirt' }

  if (g.includes('clickhouse')) return { ecosystem: 'middleware', brandKey: 'clickhouse' }
  if (g.includes('redis') || g.includes('valkey')) return { ecosystem: 'middleware', brandKey: 'redis' }
  if (g.includes('mysql') || g.includes('mariadb')) return { ecosystem: 'middleware', brandKey: 'mysql' }
  if (g.includes('postgres') || g.includes('cnpg.io') || g === 'acid.zalan.do') {
    return { ecosystem: 'middleware', brandKey: 'postgresql' }
  }
  if (g.includes('strimzi.io') || g.includes('kafka')) return { ecosystem: 'middleware', brandKey: 'kafka' }
  if (g.includes('rabbitmq')) return { ecosystem: 'middleware', brandKey: 'rabbitmq' }
  if (g.includes('elastic.co') || g.includes('opensearch')) {
    return { ecosystem: 'middleware', brandKey: 'elasticsearch' }
  }

  if (cats.includes('observability') || cats.includes('monitoring')) {
    return { ecosystem: 'observability', brandKey: 'custom' }
  }
  if (cats.includes('network')) return { ecosystem: 'networking', brandKey: 'custom' }
  if (cats.includes('storage') || cats.includes('backup')) return { ecosystem: 'storage', brandKey: 'custom' }
  return { ecosystem: 'custom', brandKey: 'custom' }
}

/** 从 Kind 的驼峰首字母或前两个字符生成确定性 2 位缩写，例如 VirtualMachineInstance -> VM */
export function buildKindMonogram(kind: string, group = ''): string {
  const cleanKind = kind.replace(/[^a-zA-Z0-9]/g, '')
  if (cleanKind.length > 0) {
    const capitals = cleanKind.match(/[A-Z]/g)
    if (capitals && capitals.length >= 2) {
      return `${capitals[0]}${capitals[1]}`
    }
    return cleanKind.slice(0, 2).toUpperCase()
  }
  const cleanGroup = group.replace(/[^a-zA-Z0-9]/g, '')
  return (cleanGroup.slice(0, 2) || 'CR').toUpperCase()
}

function hashSeed(seed: string): number {
  let h = 2166136261
  for (let i = 0; i < seed.length; i++) {
    h ^= seed.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return h >>> 0
}

function isKnownEcosystem(v?: string): v is CrdEcosystem {
  return Boolean(v && v in CRD_ECOSYSTEM_LABELS)
}

function isKnownBrandKey(v?: string): v is Exclude<CrdBrandKey, 'custom'> {
  return Boolean(v && v in BRAND_SPECS)
}

export function resolveCrdBrand(input: {
  group: string
  kind: string
  categories?: string[]
  brandKey?: string
  ecosystem?: string
}): CrdBrandMeta {
  const detected = detectByGroupAndKind(input.group, input.kind, input.categories)
  const resolvedKey: CrdBrandKey = isKnownBrandKey(input.brandKey) ? input.brandKey : detected.brandKey
  const monogram = buildKindMonogram(input.kind, input.group)

  if (resolvedKey !== 'custom') {
    const spec = BRAND_SPECS[resolvedKey]
    const ecosystem = isKnownEcosystem(input.ecosystem) ? input.ecosystem : spec.ecosystem
    return {
      brandKey: resolvedKey,
      ecosystem,
      ecosystemLabel: CRD_ECOSYSTEM_LABELS[ecosystem],
      brandLabel: spec.brandLabel,
      accentVar: spec.accentVar,
      bgTintVar: spec.bgTintVar,
      monogram,
    }
  }

  const ecosystem = isKnownEcosystem(input.ecosystem) ? input.ecosystem : detected.ecosystem
  const colorPair = FALLBACK_PALETTE[hashSeed(`${input.group}|${input.kind}`) % FALLBACK_PALETTE.length]
  const domainTag = input.group ? input.group.split('.')[0] : '扩展资源'

  return {
    brandKey: 'custom',
    ecosystem,
    ecosystemLabel: CRD_ECOSYSTEM_LABELS[ecosystem],
    brandLabel: domainTag,
    accentVar: colorPair.accentVar,
    bgTintVar: colorPair.bgTintVar,
    monogram,
  }
}

export const CLUSTER_SCOPE_SENTINEL = '_cluster'

export function encodeCrNsScope(namespace?: string): string {
  const ns = namespace?.trim()
  return ns ? ns : CLUSTER_SCOPE_SENTINEL
}

export function decodeCrNsScope(nsScope?: string): string {
  if (!nsScope) return ''
  const decoded = decodeURIComponent(nsScope)
  return decoded === CLUSTER_SCOPE_SENTINEL ? '' : decoded
}

export function buildCrDetailPath(crdName: string, namespace: string | undefined, name: string): string {
  return `/crds/${encodeURIComponent(crdName)}/${encodeURIComponent(encodeCrNsScope(namespace))}/${encodeURIComponent(name)}`
}

export function resolveCrdSummaryBrand(
  crd:
    | {
        group?: string
        kind?: string
        categories?: string[]
        brand_key?: string
        ecosystem?: string
      }
    | null
    | undefined,
  fallbackKind = '',
): CrdBrandMeta {
  return resolveCrdBrand({
    group: crd?.group ?? '',
    kind: crd?.kind ?? fallbackKind,
    categories: crd?.categories,
    brandKey: crd?.brand_key,
    ecosystem: crd?.ecosystem,
  })
}

export function crStatusDotProps(tone?: string): { kind: 'ready' | 'running' | 'error'; color?: string } {
  if (tone === 'ok') return { kind: 'ready' }
  if (tone === 'err') return { kind: 'error' }
  if (tone === 'warn') return { kind: 'running', color: 'var(--cds-warning)' }
  if (tone === 'info') return { kind: 'running' }
  return { kind: 'ready', color: 'var(--cds-text-muted)' }
}
