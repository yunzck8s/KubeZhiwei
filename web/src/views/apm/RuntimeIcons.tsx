// 离线内联矢量运行时与组件图标（零外部 CDN/网络请求，支持 CDS 2.0 深浅双模）。
import type { CSSProperties } from 'react'
import type { RuntimeIconKey } from './apmModel'

function renderIconBody(iconKey: RuntimeIconKey) {
  switch (iconKey) {
    case 'java':
      return (
        <>
          <path d="M5 11.5h10v3.5a4.5 4.5 0 0 1-4.5 4.5h-1A4.5 4.5 0 0 1 5 15v-3.5Z" fill="currentColor" fillOpacity="0.16" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M15 12.5h2a2 2 0 0 1 0 4h-2" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          <path d="M4 21h12" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          <path d="M8.5 8.5c0-1.4 1.5-1.6 1.5-3M12 8.5c0-1.4 1.5-1.6 1.5-3" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
        </>
      )
    case 'go':
      return (
        <>
          <path d="M3.5 9.5h4.5M2.5 12h4M4 14.5h3.5" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          <path d="M13 8.2a3.8 3.8 0 1 0 2.5 6.6H13v-2h4.2" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="19.3" cy="12" r="2.7" stroke="currentColor" strokeWidth="1.75" />
        </>
      )
    case 'python':
      return (
        <>
          <path d="M12 3.5c-3 0-3.2 1.3-3.2 2.7v1.8h3.4v1H6.8c-1.8 0-3.3 1.1-3.3 3.2 0 2.1 1.4 3.3 3.3 3.3h1.4v-1.8c0-1.6 1.3-2.9 3-2.9h3.4c1.3 0 2.4-1.1 2.4-2.4V6.2c0-1.5-1.3-2.7-5-2.7Z" fill="currentColor" fillOpacity="0.22" stroke="currentColor" strokeWidth="1.45" strokeLinejoin="round" />
          <path d="M12 20.5c3 0 3.2-1.3 3.2-2.7V16h-3.4v-1h5.4c1.8 0 3.3-1.1 3.3-3.2 0-2.1-1.4-3.3-3.3-3.3h-1.4v1.8c0 1.6-1.3 2.9-3 2.9H9.4c-1.3 0-2.4 1.1-2.4 2.4v2.2c0 1.5 1.3 2.7 5 2.7Z" stroke="currentColor" strokeWidth="1.45" strokeLinejoin="round" />
          <circle cx="10.4" cy="6" r="0.85" fill="currentColor" />
          <circle cx="13.6" cy="18" r="0.85" fill="currentColor" />
        </>
      )
    case 'nodejs':
      return (
        <>
          <polygon points="12,2.8 19.8,7.3 19.8,16.7 12,21.2 4.2,16.7 4.2,7.3" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M9.5 9v5.2a1.8 1.8 0 0 1-1.8 1.8 1.5 1.5 0 0 1-1.4-.9" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          <path d="M16.4 10.2c-.3-.8-1-1.2-1.9-1.2-1.1 0-1.8.6-1.8 1.4 0 .9.7 1.2 1.9 1.5 1.1.3 1.9.7 1.9 1.7 0 1-.9 1.7-2.1 1.7-1.1 0-1.9-.5-2.2-1.3" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" />
        </>
      )
    case 'rust':
      return (
        <>
          <circle cx="12" cy="12" r="6.3" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" strokeDasharray="2.2 1.6" />
          <path d="M9 16V8.5h3.5a2.1 2.1 0 0 1 0 4.2H9m3.2 0 2.6 3.3" stroke="currentColor" strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'dotnet':
      return (
        <>
          <rect x="3" y="4.5" width="18" height="15" rx="3.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <circle cx="7.2" cy="14.5" r="1.1" fill="currentColor" />
          <path d="M10.2 15.2V9l4.2 6.2V9M16.5 9.5h2.5M17.75 9.5v5.7" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'php':
      return (
        <>
          <ellipse cx="12" cy="12" rx="9" ry="5.5" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" />
          <path d="M6.8 14v-4h1.7a1.1 1.1 0 0 1 0 2.2H6.8M11 10v4m0-2h2v2M15.2 14v-4h1.7a1.1 1.1 0 0 1 0 2.2h-1.7" stroke="currentColor" strokeWidth="1.45" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'ruby':
      return (
        <>
          <polygon points="6.5,4.5 17.5,4.5 20.8,9.5 12,19.8 3.2,9.5" fill="currentColor" fillOpacity="0.16" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M3.2 9.5h17.6M8.5 4.5 7.5 9.5 12 19.8l4.5-10.3-1-5" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
        </>
      )
    case 'nginx':
      return (
        <>
          <polygon points="12,2.8 19.8,7.3 19.8,16.7 12,21.2 4.2,16.7 4.2,7.3" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M8.7 16V8l6.6 8V8" stroke="currentColor" strokeWidth="1.85" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'haproxy':
      return (
        <>
          <path d="M12 3.5 20 18.5H4L12 3.5Z" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M12 8.8v6.4M9.5 13l2.5-2.5L14.5 13" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'envoy':
      return (
        <>
          <path d="M12 3 19.5 7v10L12 21l-7.5-4V7L12 3Z" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M15 8.5H9.5v7H15M9.5 12h4.2" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'traefik':
      return (
        <>
          <rect x="4" y="4" width="16" height="16" rx="4" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <path d="M7.5 9h9M12 9v7.5M12 12.5l3.5 3M12 12.5l-3.5 3" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'mysql':
      return (
        <>
          <ellipse cx="12" cy="6.2" rx="6.8" ry="2.6" fill="currentColor" fillOpacity="0.18" stroke="currentColor" strokeWidth="1.55" />
          <path d="M5.2 6.2v11.2c0 1.4 3 2.6 6.8 2.6s6.8-1.2 6.8-2.6V6.2" stroke="currentColor" strokeWidth="1.55" />
          <path d="M7.5 13.8c1.5-2.2 4-2.8 6.4-1.3 1.2.7 2.2.7 2.8.2" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
        </>
      )
    case 'postgres':
      return (
        <>
          <path d="M6.5 9.2C6.5 5.8 9 4 12 4s5.5 1.8 5.5 5.2c0 3.3-1.4 5.5-2.5 7.4-.6 1-1.3 2.4-2.5 2.4-1.1 0-1.4-1.3-1.5-2.4-.2-1.8-.8-2.6-2-2.8-1.6-.3-2.5-2-2.5-4.6Z" fill="currentColor" fillOpacity="0.16" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <circle cx="10.2" cy="8.8" r="0.9" fill="currentColor" />
          <circle cx="13.8" cy="8.8" r="0.9" fill="currentColor" />
          <path d="M12 12.2v4.6" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
        </>
      )
    case 'redis':
      return (
        <>
          <path d="m12 4 8 3.6-8 3.6-8-3.6L12 4Z" fill="currentColor" fillOpacity="0.22" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" />
          <path d="m4 11.8 8 3.6 8-3.6M4 15.8l8 3.6 8-3.6" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'valkey':
      return (
        <>
          <polygon points="12,3 19.5,7.2 19.5,16.8 12,21 4.5,16.8 4.5,7.2" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M8.5 8.8 12 15.8l3.5-7" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'mongodb':
      return (
        <>
          <path d="M12 3.2c3.5 3.4 5.2 6.8 5.2 10.2 0 3.1-2 5.3-5.2 6.6-3.2-1.3-5.2-3.5-5.2-6.6 0-3.4 1.7-6.8 5.2-10.2Z" fill="currentColor" fillOpacity="0.2" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M12 7v14.2" stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" />
        </>
      )
    case 'clickhouse':
      return (
        <>
          <rect x="3.5" y="5.5" width="2.4" height="13" rx="1" fill="currentColor" />
          <rect x="7.3" y="5.5" width="2.4" height="13" rx="1" fill="currentColor" fillOpacity="0.82" />
          <rect x="11.1" y="5.5" width="2.4" height="13" rx="1" fill="currentColor" fillOpacity="0.65" />
          <rect x="14.9" y="5.5" width="2.4" height="13" rx="1" fill="currentColor" fillOpacity="0.48" />
          <rect x="18.7" y="9.5" width="2.2" height="5" rx="1" fill="currentColor" />
        </>
      )
    case 'influxdb':
      return (
        <>
          <polygon points="12,3 19.6,7.4 19.6,16.6 12,21 4.4,16.6 4.4,7.4" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M7.5 13.8c1.4-2.8 3-4.6 4.5-4.6s3.1 1.8 4.5 4.6" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" />
          <circle cx="12" cy="15.5" r="1.3" fill="currentColor" />
        </>
      )
    case 'elasticsearch':
      return (
        <>
          <path d="M6.2 8.2h10.5a4.5 4.5 0 0 0-8.6-2.7" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" />
          <path d="M4.5 12h11.5" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" />
          <path d="M6.2 15.8h10.5a4.5 4.5 0 0 1-8.6 2.7" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" />
        </>
      )
    case 'kafka':
      return (
        <>
          <circle cx="8.5" cy="12" r="2.7" fill="currentColor" fillOpacity="0.2" stroke="currentColor" strokeWidth="1.6" />
          <circle cx="16.5" cy="6.2" r="2.1" stroke="currentColor" strokeWidth="1.55" />
          <circle cx="16.5" cy="12" r="2.1" stroke="currentColor" strokeWidth="1.55" />
          <circle cx="16.5" cy="17.8" r="2.1" stroke="currentColor" strokeWidth="1.55" />
          <path d="M10.8 10.4 14.7 7.5M11.2 12h3.2M10.8 13.6l3.9 2.9" stroke="currentColor" strokeWidth="1.45" strokeLinecap="round" />
        </>
      )
    case 'rabbitmq':
      return (
        <>
          <path d="M6.5 4.5v6.5h2.8V4.5a1 1 0 0 0-1-1h-.8a1 1 0 0 0-1 1Zm5 0v6.5h2.8V4.5a1 1 0 0 0-1-1h-.8a1 1 0 0 0-1 1Z" fill="currentColor" fillOpacity="0.25" stroke="currentColor" strokeWidth="1.4" />
          <rect x="5.5" y="10.8" width="13" height="8.5" rx="2.2" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.6" />
          <rect x="13.5" y="13.5" width="2.4" height="2.4" rx="0.6" fill="currentColor" />
        </>
      )
    case 'nacos':
      return (
        <>
          <rect x="3.8" y="4.5" width="16.4" height="15" rx="3.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <path d="M7.5 15.5v-7l4.2 5.6 4.8-5.6v7" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'etcd':
      return (
        <>
          <path d="M8.5 5.5c-1.5 0-2 .8-2 2v2.7c0 .9-.7 1.5-1.5 1.8.8.3 1.5.9 1.5 1.8v2.7c0 1.2.5 2 2 2M15.5 5.5c1.5 0 2 .8 2 2v2.7c0 .9.7 1.5 1.5 1.8-.8.3-1.5.9-1.5 1.8v2.7c0 1.2-.5 2-2 2" stroke="currentColor" strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="12" cy="9.5" r="1.2" fill="currentColor" />
          <circle cx="12" cy="14.5" r="1.2" fill="currentColor" />
        </>
      )
    case 'prometheus':
      return (
        <>
          <circle cx="12" cy="11.5" r="7.2" stroke="currentColor" strokeWidth="1.6" />
          <path d="M12 6.8c1.5 1.8 2.2 3.1 2.2 4.5a2.2 2.2 0 1 1-4.4 0c0-1 .5-2 1.3-3 .2.9.6 1.3 1 1.4 0-1 .1-1.9-.1-2.9Z" fill="currentColor" />
          <path d="M8.5 20.5h7" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" />
        </>
      )
    case 'grafana':
      return (
        <>
          <circle cx="12" cy="12" r="4.2" fill="currentColor" fillOpacity="0.18" stroke="currentColor" strokeWidth="1.6" />
          <path d="M12 3.2v2.4M12 18.4v2.4M3.2 12h2.4M18.4 12h2.4M5.8 5.8l1.7 1.7M16.5 16.5l1.7 1.7M18.2 5.8l-1.7 1.7M7.5 16.5l-1.7 1.7" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" />
        </>
      )
    case 'victoriametrics':
      return (
        <>
          <rect x="3.5" y="4" width="17" height="16" rx="3.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <path d="M6.8 8.8 10.6 15.6 14.2 9.4l2.9 3.6" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'victorialogs':
      return (
        <>
          <rect x="3.5" y="4" width="17" height="16" rx="3.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <path d="M6.8 8.8 9.5 15.2 12.2 8.8" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M13.8 9.2h3.5M13.8 12h3.5M13.8 14.8h2.6" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
        </>
      )
    case 'coroot':
      return (
        <>
          <circle cx="12" cy="12" r="7.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" />
          <path d="M6 12.2h2.6l1.7-3.4 2.7 6.4 1.8-3h3.2" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'kubernetes':
      return (
        <>
          <polygon points="12,3 19.2,6.6 20.8,14.5 15.8,20.5 8.2,20.5 3.2,14.5 4.8,6.6" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.55" strokeLinejoin="round" />
          <circle cx="12" cy="12" r="2.2" stroke="currentColor" strokeWidth="1.55" />
          <path d="M12 4.8v4.8M12 14.4v4.8M5.8 9l4 2.2M14.2 12.8l4 2.2M18.2 9l-4 2.2M9.8 12.8l-4 2.2" stroke="currentColor" strokeWidth="1.35" strokeLinecap="round" />
        </>
      )
    case 'docker':
      return (
        <>
          <path d="M3.5 13.2h14.8c1.3 0 2.3-.7 2.8-1.9-.6-.4-1.5-.5-2.1-.1-.2-1-.8-1.7-1.6-2.1-.6.6-.9 1.6-.6 2.5H3.5v1.6Zm0 0c0 3.7 2.8 6 7 6 4.7 0 8-2.3 9.2-6" fill="currentColor" fillOpacity="0.15" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" />
          <rect x="6" y="9.2" width="2.5" height="2.4" rx="0.4" fill="currentColor" />
          <rect x="9.3" y="9.2" width="2.5" height="2.4" rx="0.4" fill="currentColor" />
          <rect x="12.6" y="9.2" width="2.5" height="2.4" rx="0.4" fill="currentColor" />
          <rect x="9.3" y="6" width="2.5" height="2.4" rx="0.4" fill="currentColor" />
        </>
      )
    case 'systemd':
      return (
        <>
          <path d="M7.5 6.5H5v11h2.5M16.5 6.5H19v11h-2.5" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="12" cy="12" r="2.6" fill="currentColor" />
        </>
      )
    case 'external':
      return (
        <>
          <circle cx="11" cy="13" r="6.8" fill="currentColor" fillOpacity="0.12" stroke="currentColor" strokeWidth="1.55" />
          <path d="M4.5 13h13M11 6.2c1.8 2 2.6 4.3 2.6 6.8s-.8 4.8-2.6 6.8M11 6.2c-1.8 2-2.6 4.3-2.6 6.8s.8 4.8 2.6 6.8" stroke="currentColor" strokeWidth="1.25" />
          <path d="M15.5 4.2H20v4.5M15 9.2l5-5" stroke="currentColor" strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'memcached':
      return (
        <>
          <rect x="4" y="5" width="16" height="14" rx="2.5" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.55" />
          <path d="M7.5 15V9l4.5 4.2L16.5 9v6" stroke="currentColor" strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'minio':
      return (
        <>
          <polygon points="12,3.2 19.8,7.6 19.8,16.4 12,20.8 4.2,16.4 4.2,7.6" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.55" strokeLinejoin="round" />
          <path d="M8.5 14.5v-5l3.5 3 3.5-3v5" stroke="currentColor" strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'nats':
      return (
        <>
          <path d="M4.5 5.5h15v10.5H13l-3.5 3v-3H4.5V5.5Z" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.55" strokeLinejoin="round" />
          <path d="M9 13.5V8l6 5.5V8" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </>
      )
    case 'k8s':
    default:
      return (
        <>
          <polygon points="12,3.5 19.2,7.7 19.2,16.3 12,20.5 4.8,16.3 4.8,7.7" fill="currentColor" fillOpacity="0.14" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
          <path d="M4.8 7.7 12 11.8l7.2-4.1M12 11.8v8.7" stroke="currentColor" strokeWidth="1.45" strokeLinejoin="round" />
        </>
      )
  }
}

export function RuntimeIcon({
  iconKey,
  size = 16,
  style,
}: {
  iconKey: RuntimeIconKey
  size?: number
  style?: CSSProperties
}) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      data-runtime-icon={iconKey}
      style={{
        display: 'block',
        flexShrink: 0,
        ...style,
      }}
    >
      {renderIconBody(iconKey)}
    </svg>
  )
}
