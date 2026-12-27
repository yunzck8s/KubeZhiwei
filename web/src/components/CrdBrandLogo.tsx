import type { CSSProperties } from 'react'
import { resolveCrdBrand, type CrdBrandKey } from '../lib/crdBrand'

export interface CrdBrandLogoProps {
  group: string
  kind: string
  categories?: string[]
  brandKey?: string
  ecosystem?: string
  size?: number
  /** 为 true 时仅渲染纯净矢量图标（用于侧边栏 52px 窄态或紧凑标签），不包裹方框底座 */
  bare?: boolean
  style?: CSSProperties
}

function renderBrandGlyph(key: CrdBrandKey, monogram: string, fg: string) {
  switch (key) {
    case 'victoriametrics':
      return (
        <>
          <path d="M4 6.5L8.6 17.5L12 10.5L15.4 17.5L20 6.5" stroke={fg} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="12" cy="5.5" r="1.4" fill={fg} />
        </>
      )
    case 'cilium':
      return (
        <>
          <polygon points="12,3 19.5,7.2 19.5,16.8 12,21 4.5,16.8 4.5,7.2" fill="none" stroke={fg} strokeWidth="1.8" strokeLinejoin="round" />
          <polygon points="12,7.5 15.8,9.7 15.8,14.3 12,16.5 8.2,14.3 8.2,9.7" fill={fg} opacity="0.88" />
        </>
      )
    case 'prometheus':
      return (
        <>
          <path d="M12 3.5C9.4 6.8 7.5 9.2 7.5 12.2a4.5 4.5 0 0 0 9 0c0-3-1.9-5.4-4.5-8.7z" fill="none" stroke={fg} strokeWidth="1.8" strokeLinejoin="round" />
          <path d="M10.2 13.8a1.8 1.8 0 0 0 3.6 0c0-1.2-.8-2.2-1.8-3.4-1 1.2-1.8 2.2-1.8 3.4z" fill={fg} />
          <line x1="7" y1="19.5" x2="17" y2="19.5" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
        </>
      )
    case 'grafana':
      return (
        <>
          <circle cx="12" cy="12" r="7.5" fill="none" stroke={fg} strokeWidth="1.8" strokeDasharray="32 10" />
          <circle cx="12" cy="12" r="3.4" fill="none" stroke={fg} strokeWidth="1.8" />
          <line x1="12" y1="12" x2="17.2" y2="8.2" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
        </>
      )
    case 'opentelemetry':
      return (
        <>
          <line x1="6.5" y1="17.5" x2="17.5" y2="6.5" stroke={fg} strokeWidth="1.9" strokeLinecap="round" />
          <circle cx="17.5" cy="6.5" r="2.6" fill={fg} />
          <circle cx="7" cy="17" r="2.2" fill="none" stroke={fg} strokeWidth="1.8" />
          <line x1="9" y1="9" x2="15" y2="15" stroke={fg} strokeWidth="1.6" strokeLinecap="round" />
        </>
      )
    case 'deepflow':
      return (
        <>
          <path d="M4.5 8.5c2.5-2 5-2 7.5 0s5 2 7.5 0" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
          <path d="M4.5 12.5c2.5-2 5-2 7.5 0s5 2 7.5 0" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
          <path d="M4.5 16.5c2.5-2 5-2 7.5 0s5 2 7.5 0" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
        </>
      )
    case 'istio':
      return (
        <>
          <polygon points="12,3.5 12,16.5 5.5,16.5" fill={fg} opacity="0.85" />
          <polygon points="13.5,6.5 18.5,16.5 13.5,16.5" fill={fg} />
          <path d="M5 19.2h14" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
        </>
      )
    case 'calico':
    case 'traefik':
    case 'apisix':
    case 'gateway-api':
    case 'metallb':
    case 'envoy':
      return (
        <>
          <circle cx="6.5" cy="7" r="2.1" fill={fg} />
          <circle cx="17.5" cy="7" r="2.1" fill={fg} />
          <circle cx="12" cy="17.5" r="2.4" fill="none" stroke={fg} strokeWidth="1.8" />
          <path d="M8.3 8.4L12 15.1M15.7 8.4L12 15.1M8.6 7h6.8" stroke={fg} strokeWidth="1.6" strokeLinecap="round" />
        </>
      )
    case 'nginx':
      return (
        <>
          <polygon points="12,3.5 19,7.5 19,16.5 12,20.5 5,16.5 5,7.5" fill="none" stroke={fg} strokeWidth="1.8" strokeLinejoin="round" />
          <path d="M9 15.5V8.5L15 15.5V8.5" fill="none" stroke={fg} strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'velero':
    case 'longhorn':
    case 'rook-ceph':
    case 'minio':
      return (
        <>
          <ellipse cx="12" cy="6.8" rx="6.5" ry="2.5" fill="none" stroke={fg} strokeWidth="1.8" />
          <path d="M5.5 6.8v10.4c0 1.4 2.9 2.5 6.5 2.5s6.5-1.1 6.5-2.5V6.8" fill="none" stroke={fg} strokeWidth="1.8" />
          <path d="M5.5 12c0 1.4 2.9 2.5 6.5 2.5s6.5-1.1 6.5-2.5" fill="none" stroke={fg} strokeWidth="1.6" />
        </>
      )
    case 'cert-manager':
    case 'kyverno':
    case 'external-secrets':
    case 'sealed-secrets':
      return (
        <>
          <path d="M12 3.5L18.5 6.2v5.4c0 4.4-2.8 7.6-6.5 9-3.7-1.4-6.5-4.6-6.5-9V6.2L12 3.5z" fill="none" stroke={fg} strokeWidth="1.8" strokeLinejoin="round" />
          <path d="M9.2 12l2 2 3.8-3.8" fill="none" stroke={fg} strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'argo':
    case 'flux':
    case 'kubevirt':
      return (
        <>
          <path d="M6.5 9.5A6 6 0 0 1 17.2 7" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
          <polyline points="15.2,4.5 17.8,7.2 14.5,8.2" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M17.5 14.5A6 6 0 0 1 6.8 17" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" />
          <polyline points="8.8,19.5 6.2,16.8 9.5,15.8" fill="none" stroke={fg} strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'clickhouse':
      return (
        <>
          <rect x="4.5" y="5.5" width="2.4" height="13" rx="0.8" fill={fg} />
          <rect x="8.7" y="5.5" width="2.4" height="13" rx="0.8" fill={fg} opacity="0.88" />
          <rect x="12.9" y="5.5" width="2.4" height="13" rx="0.8" fill={fg} opacity="0.72" />
          <rect x="17.1" y="9.5" width="2.4" height="5" rx="0.8" fill={fg} />
        </>
      )
    case 'redis':
    case 'mysql':
    case 'postgresql':
    case 'kafka':
    case 'rabbitmq':
    case 'elasticsearch':
      return (
        <>
          <polygon points="12,4 19,7.8 12,11.6 5,7.8" fill="none" stroke={fg} strokeWidth="1.7" strokeLinejoin="round" />
          <path d="M5 12l7 3.8 7-3.8" fill="none" stroke={fg} strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M5 16.2L12 20l7-3.8" fill="none" stroke={fg} strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    default:
      return (
        <>
          <rect x="3.5" y="3.5" width="17" height="17" rx="4.5" fill="none" stroke={fg} strokeWidth="1.5" opacity="0.45" />
          <text
            x="12"
            y="15.2"
            textAnchor="middle"
            fill={fg}
            fontSize="11"
            fontWeight="600"
            fontFamily="var(--font-anthropic-mono, monospace)"
          >
            {monogram}
          </text>
        </>
      )
  }
}

/**
 * 离线原生矢量 CRD 品牌识别图标（零外部请求，全套基于 tokens.css 语义色板自动适配深浅主题）。
 */
export function CrdBrandLogo({
  group,
  kind,
  categories,
  brandKey,
  ecosystem,
  size = 28,
  bare = false,
  style,
}: CrdBrandLogoProps) {
  const meta = resolveCrdBrand({ group, kind, categories, brandKey, ecosystem })
  const svgSize = bare ? size : Math.max(16, Math.round(size * 0.64))

  const svg = (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 24 24"
      width={svgSize}
      height={svgSize}
      fill="none"
      role="img"
      aria-label={meta.brandLabel}
      focusable="false"
      style={{ display: 'block', flexShrink: 0, ...(bare ? style : undefined) }}
    >
      {renderBrandGlyph(meta.brandKey, meta.monogram, meta.accentVar)}
    </svg>
  )

  if (bare) return svg

  return (
    <span
      title={`${meta.ecosystemLabel} · ${meta.brandLabel}`}
      style={{
        width: size,
        height: size,
        borderRadius: Math.max(6, Math.round(size * 0.25)),
        background: meta.bgTintVar,
        color: meta.accentVar,
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        flexShrink: 0,
        ...style,
      }}
    >
      {svg}
    </span>
  )
}
