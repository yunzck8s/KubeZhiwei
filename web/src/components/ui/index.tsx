// 通用 UI 原子组件 —— Open Claude UI (CDS 2.0) 封装层。
// 遵循 CDS 双环倒角高光 (--cds-panel-shadow)、单闭合边框原则与 7-Tier 清晰排版规范。
import type { CSSProperties, ReactNode } from 'react'
import { Progress as BaseProgressPrimitive } from '@base-ui/react/progress'
import { Progress as ProgressPrimitive } from '@animate-ui/react/primitives/base-ui/progress'
import { Inbox, Layers, Lock, Package, ScrollText, SearchX, Server, ShieldCheck, Sparkles } from 'lucide-react'
import { statusTagColor } from '../../lib/status'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { useOptionalApp } from '../../context/AppContext'
import { hasWriteAccess } from '../../lib/rbac'
import type { ScopeLevel } from '../../lib/rbac'
import {
  ClayBreatheDot,
  PulseRunningDot,
  QuietDotsWave,
  SkeletonBlock,
  SkeletonSweep,
  StatusDot,
} from '../cds/StatusIndicators'
import type { StatusDotKind } from '../cds/StatusIndicators'

import { CdsButton } from '../cds/CdsButton'
import { Badge as UiBadge, TAG_COLOR_TO_TONE } from './badge'
import { ReadonlyContext, useReadonly } from './readonly-context'
import { progressFill } from './progress-bar-model'
export { CdsButton } from '../cds/CdsButton'
export type { CdsButtonJoin, CdsButtonProps, CdsButtonSize, CdsButtonVariant } from '../cds/CdsButton'
export { SegmentedControl } from '../cds/SegmentedControl'
export type { SegmentedControlProps, SegmentedTabItem } from '../cds/SegmentedControl'
export {
  ClayBreatheDot,
  PulseRunningDot,
  QuietDotsWave,
  SkeletonBlock,
  SkeletonSweep,
  StatusDot,
}
export type { StatusDotKind }
// eslint-disable-next-line react-refresh/only-export-components
export { ConfirmationDialog, cdsConfirm, useCdsConfirm } from '../cds/ConfirmationDialog'
export type { ConfirmationDialogProps, DialogSize } from '../cds/ConfirmationDialog'
// eslint-disable-next-line react-refresh/only-export-components
export { AttachmentCard, isImageAttachmentName, truncateFileName } from '../cds/AttachmentCard'
export type { AttachmentCardProps, AttachmentCategory } from '../cds/AttachmentCard'
export { CopyButton } from '../cds/CopyButton'
export type { CopyButtonProps } from '../cds/CopyButton'
export { MiddleEllipsisMono } from '../cds/MiddleEllipsisMono'
export type { MiddleEllipsisMonoProps } from '../cds/MiddleEllipsisMono'
export { CodeBlock } from '../cds/CodeBlock'
export type { CodeBlockProps } from '../cds/CodeBlock'
export { StreamingDiffViewer } from '../cds/StreamingDiffViewer'
export type { StreamingDiffViewerProps } from '../cds/StreamingDiffViewer'
export { MermaidDiagram } from '../cds/MermaidDiagram'
export type { MermaidDiagramProps } from '../cds/MermaidDiagram'
export {
  MediaLightboxViewer,
  MediaLightboxProvider,
  // eslint-disable-next-line react-refresh/only-export-components
  useMediaLightbox,
} from '../cds/MediaLightboxViewer'
export type { MediaLightboxItem, MediaLightboxViewerProps } from '../cds/MediaLightboxViewer'
export { SplitWorkbench } from '../cds/SplitWorkbench'
export type { SplitWorkbenchProps } from '../cds/SplitWorkbench'
export { CdsMetaGrid } from '../cds/CdsMetaGrid'
export type { CdsMetaGridProps, CdsMetaItem } from '../cds/CdsMetaGrid'
export { CdsKpiCard } from '../cds/CdsKpiCard'
export type { CdsKpiCardProps } from '../cds/CdsKpiCard'
export { RollingNumber } from '../cds/RollingNumber'
export type { RollingNumberProps } from '../cds/RollingNumber'
export function Card({
  children,
  style,
  pad = 'var(--cds-card-pad)',
  onClick,
  className,
}: {
  children: ReactNode
  style?: CSSProperties
  pad?: string
  /** 整卡可点（总览态势带的下钻格用）；传入时自动挂载 CDS 物理悬浮抬升 (.cds-card-interactive) */
  onClick?: () => void
  className?: string
}) {
  const cls = [onClick ? 'cds-card-interactive' : '', className ?? ''].filter(Boolean).join(' ') || undefined
  return (
    <div
      data-cds="Card"
      onClick={onClick}
      className={cls}
      style={{
        background: 'var(--cds-surface-2)',
        borderRadius: 'var(--radius-card)',
        padding: pad,
        boxShadow: 'var(--cds-panel-shadow)',
        ...style,
      }}
    >
      {children}
    </div>
  )
}

export function CardTitle({ children, extra }: { children: ReactNode; extra?: ReactNode }) {
  return (
    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 14 }}>
      <span
        style={{
          fontSize: 'var(--cds-font-size-heading)',
          fontWeight: 'var(--cds-wght-semibold)',
          letterSpacing: '-0.01em',
          color: 'var(--cds-text-primary)',
        }}
      >
        {children}
      </span>
      {extra}
    </div>
  )
}

const TAG_MARGIN: CSSProperties = { marginInlineEnd: 8 }

export function Badge({
  children,
  status,
  c,
  bg,
}: {
  children: ReactNode
  status?: string
  c?: string
  bg?: string
}) {
  // antd Tag 自带 margin-inline-end: 8px，各页（仍是 antd 的旧页面）的行内排版依赖它，迁移期保持。
  if (status) return <UiBadge tone={TAG_COLOR_TO_TONE[statusTagColor(status)]} style={TAG_MARGIN}>{children}</UiBadge>
  // shortcut: bg / c 是 antd Tag 任意 color 的兜底（当前无调用方）；预设名（blue 等）不再映射，需要时改用 <UiBadge tone>。
  return (
    <UiBadge style={{ ...TAG_MARGIN, ...(bg ? { background: bg, color: c ?? 'var(--cds-on-dark)' } : c ? { color: c } : null) }}>
      {children}
    </UiBadge>
  )
}

export function ContainerRoleTag({
  isSidecar,
  isInit,
  fontSize,
}: {
  isSidecar?: boolean
  isInit?: boolean
  fontSize?: number
}) {
  if (!isSidecar && !isInit) return null
  return (
    <UiBadge tone={isSidecar ? 'info' : 'warning'} style={{ fontSize }}>
      {isSidecar ? 'Sidecar' : 'Init'}
    </UiBadge>
  )
}

export function Dot({
  color,
  pulse,
  kind,
  label,
  style,
  className,
}: {
  color?: string
  pulse?: boolean
  kind?: StatusDotKind
  label?: ReactNode
  style?: CSSProperties
  className?: string
}) {
  return <StatusDot kind={kind} color={color} pulse={pulse} label={label} style={style} className={className} />
}

export function Mono({ children, style, title, className }: { children: ReactNode; style?: CSSProperties; title?: string; className?: string }) {
  return (
    <span
      title={title}
      className={className ? `tabular-nums ${className}` : 'tabular-nums'}
      style={{
        fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
        fontVariantNumeric: 'tabular-nums',
        ...style,
      }}
    >
      {children}
    </span>
  )
}

export function Spinner({ size = 14, color = 'var(--cds-interact)' }: { size?: number; color?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 16 16"
      aria-label="加载中"
      style={{
        display: 'inline-block',
        verticalAlign: '-0.125em',
        animation: 'spin 0.78s linear infinite',
        flexShrink: 0,
      }}
    >
      <circle
        cx="8"
        cy="8"
        r="6"
        fill="none"
        stroke={color}
        strokeOpacity={0.2}
        strokeWidth="1.8"
      />
      <circle
        cx="8"
        cy="8"
        r="6"
        fill="none"
        stroke={color}
        strokeWidth="1.8"
        strokeLinecap="round"
        strokeDasharray="22 16"
      />
    </svg>
  )
}

export function Loading({ label = '加载中…', rows = 3 }: { label?: string; rows?: number }) {
  return (
    <div style={{ padding: '32px 24px', maxWidth: 680, margin: '0 auto', width: '100%' }}>
      <SkeletonBlock rows={rows} label={label} />
    </div>
  )
}

export function ErrorState({
  message,
  retry,
  retryingInSec = 0,
  retryAttempt = 0,
}: {
  message: string
  retry?: () => void
  retryingInSec?: number
  retryAttempt?: number
}) {
  return (
    <div
      data-cds="Card"
      style={{
        margin: '16px 0',
        padding: '18px 22px',
        borderRadius: 'var(--radius-card)',
        background: 'var(--cds-surface-2)',
        boxShadow: 'var(--cds-panel-shadow)',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 16,
        flexWrap: 'wrap',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'flex-start', gap: 12, minWidth: 0, flex: 1 }}>
        <span
          style={{
            width: 28,
            height: 28,
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            color: 'var(--cds-warning)',
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontWeight: 'var(--cds-wght-bold, 640)',
            flexShrink: 0,
          }}
        >
          !
        </span>
        <div style={{ minWidth: 0, flex: 1 }}>
          <div
            style={{
              fontSize: 14,
              fontWeight: 'var(--cds-wght-semibold, 580)',
              color: 'var(--cds-text-primary)',
            }}
          >
            数据请求暂不可用
          </div>
          <div
            className="overflow-wrap-anywhere"
            style={{
              marginTop: 4,
              fontSize: 13,
              color: 'var(--cds-text-secondary)',
              lineHeight: 1.5,
            }}
          >
            {message}
          </div>
        </div>
      </div>
      <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
        {retryingInSec > 0 && (
          <span
            className="tabular-nums"
            style={{
              fontSize: 12,
              padding: '3px 8px',
              borderRadius: 999,
              background: 'var(--cds-tint-warning)',
              color: 'var(--cds-warning)',
              fontFamily: 'var(--font-anthropic-mono)',
            }}
          >
            第 {retryAttempt} 次退避 · {retryingInSec}s 后自动重试
          </span>
        )}
        {retry && (
          <CdsButton ignoreReadonly size="sm" variant="secondary" onClick={retry}>
            立即重试
          </CdsButton>
        )}
      </div>
    </div>
  )
}

export type EmptyStateVariant =
  | 'default'
  | 'cluster'
  | 'workload'
  | 'logs'
  | 'alerts'
  | 'ai'
  | 'market'
  | 'search'
  | 'readonly'

const EMPTY_VARIANT_META: Record<
  EmptyStateVariant,
  { Icon: typeof Inbox; color: string; tint: string }
> = {
  default: { Icon: Inbox, color: 'var(--cds-text-muted)', tint: 'var(--cds-surface-3)' },
  cluster: { Icon: Server, color: 'var(--cds-info)', tint: 'var(--cds-tint-info)' },
  workload: { Icon: Layers, color: 'var(--cds-interact-text)', tint: 'var(--cds-tint-interact)' },
  logs: { Icon: ScrollText, color: 'var(--cds-info)', tint: 'var(--cds-tint-info)' },
  alerts: { Icon: ShieldCheck, color: 'var(--cds-success)', tint: 'var(--cds-tint-success)' },
  ai: { Icon: Sparkles, color: 'var(--cds-clay)', tint: 'color-mix(in srgb, var(--cds-clay) 14%, transparent)' },
  market: { Icon: Package, color: 'var(--cds-interact-text)', tint: 'var(--cds-tint-interact)' },
  search: { Icon: SearchX, color: 'var(--cds-text-secondary)', tint: 'var(--cds-surface-3)' },
  readonly: { Icon: Lock, color: 'var(--cds-warning)', tint: 'var(--cds-tint-warning)' },
}

/**
 * 空态。支持领域语义变体与 Lucide nonScalingStroke 同心环构图。
 */
export function EmptyState({
  title,
  hint,
  pending,
  action,
  variant = 'default',
}: {
  title: string
  hint?: string
  pending?: boolean
  action?: React.ReactNode
  variant?: EmptyStateVariant
}) {
  const { Icon, color, tint } = EMPTY_VARIANT_META[variant]
  return (
    <div
      data-empty-variant={variant}
      style={{
        position: 'relative',
        overflow: 'hidden',
        padding: '36px 24px',
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        textAlign: 'center',
      }}
    >
      <div aria-hidden="true" className="cds-dot-grid-ambient" />
      <div
        style={{
          position: 'relative',
          zIndex: 1,
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
        }}
      >
        <div
          aria-hidden="true"
          style={{
            position: 'relative',
            width: 68,
            height: 68,
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            marginBottom: 12,
          }}
        >
          {variant !== 'default' && (
            <>
              <span
                style={{
                  position: 'absolute',
                  inset: 0,
                  borderRadius: '9999px',
                  border: '1px solid var(--cds-border-subtle)',
                  opacity: 0.65,
                }}
              />
              <span
                style={{
                  position: 'absolute',
                  inset: 8,
                  borderRadius: '9999px',
                  border: `1px dashed color-mix(in srgb, ${color} 32%, transparent)`,
                }}
              />
            </>
          )}
          <span
            style={{
              position: 'relative',
              width: 44,
              height: 44,
              borderRadius: 'var(--cds-panel-radius)',
              background: tint,
              boxShadow: 'var(--cds-panel-shadow)',
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              color,
            }}
          >
            <Icon size={21} strokeWidth={1.35} nonScalingStroke aria-hidden="true" />
          </span>
        </div>
        <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>{title}</div>
        {hint && <div style={{ fontSize: 12, marginTop: 6, lineHeight: 1.6, color: 'var(--cds-text-tertiary)' }}>{hint}</div>}
        {pending && (
          <UiBadge tone="warning" style={{ marginTop: 14 }}>
            后端接口待提供
          </UiBadge>
        )}
        {action && <div style={{ marginTop: 14 }}>{action}</div>}
      </div>
    </div>
  )
}

export function ProgressBar({
  pct,
  color,
  height = 8,
  track,
  'aria-label': ariaLabel = '进度',
}: {
  pct: number
  color?: string
  height?: number
  track?: string
  /** 可访问名称；默认「进度」，页面能给出具体含义（CPU 使用率等）时请覆盖 */
  'aria-label'?: string
}) {
  void track
  const { value, scale, borderRadius } = progressFill(pct, height)
  // 只动合成器属性：进度用 scaleX 而不是 width（DESIGN §1.5）；轨道空底色 --cds-alpha-2（范式二.3 水位条）。
  return (
    <ProgressPrimitive.Root value={value} aria-label={ariaLabel} style={{ flex: 1, margin: 0, minWidth: 0 }}>
      <ProgressPrimitive.Track style={{ position: 'relative', height, overflow: 'hidden', borderRadius: 999, background: 'var(--cds-alpha-2)' }}>
        <BaseProgressPrimitive.Indicator
          style={{
            width: '100%',
            height: '100%',
            borderRadius,
            background: color ?? 'var(--cds-info)',
            transformOrigin: 'left',
            transform: `scaleX(${scale})`,
            transition: 'transform var(--cds-dur-base) var(--cds-ease-swift)',
          }}
          className="motion-reduce:transition-none"
        />
      </ProgressPrimitive.Track>
    </ProgressPrimitive.Root>
  )
}

export function PageHeader({
  title,
  subtitle,
  meta,
  badge,
  center,
  right,
}: {
  title: string
  subtitle?: ReactNode
  meta?: ReactNode
  badge?: ReactNode
  center?: ReactNode
  right?: ReactNode
}) {
  const inlineNote = meta ?? subtitle
  return (
    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 10, minHeight: 32, marginBottom: 10, flexShrink: 0 }}>
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8, minWidth: 0 }}>
        <h4
          style={{
            margin: 0,
            fontSize: 'var(--cds-font-size-heading)',
            lineHeight: '22px',
            fontWeight: 'var(--cds-wght-semibold)',
            letterSpacing: '-0.015em',
            whiteSpace: 'nowrap',
            color: 'var(--cds-text-primary)',
          }}
        >
          {title}
        </h4>
        {badge}
        {inlineNote != null && inlineNote !== false && (
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 6,
              flexWrap: 'wrap',
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
            }}
          >
            {inlineNote}
          </span>
        )}
      </div>
      {center != null && center !== false && <div style={{ marginLeft: 'auto', maxWidth: '100%' }}>{center}</div>}
      {right != null && right !== false && (
        <div style={{ marginLeft: 'auto', maxWidth: '100%' }}>{right}</div>
      )}
    </div>
  )
}

export interface GuardPermProps {
  perm?: string | string[]
  cluster?: string
  namespace?: string
  scopeLevel?: ScopeLevel
}

/**
 * 可编辑表单区：无对应权限或只读账号下整体禁用，只看不改（保存类按钮另用 WriteOnly 隐藏）。
 * Tabs / Segmented / Collapse 不读 ReadonlyContext，分区切换照常可用。
 */
export function ReadonlyDisabled({
  children,
  perm,
  cluster,
  namespace,
  scopeLevel,
}: { children: ReactNode } & GuardPermProps) {
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const outerReadonly = useReadonly()
  const effCluster = cluster !== undefined ? cluster : (app?.cluster ?? '')
  const effNs = namespace !== undefined ? namespace : (app?.namespace ?? '')
  const disabled = auth?.me
    ? perm
      ? !auth.canAccess(perm, { cluster: effCluster, namespace: effNs, scopeLevel })
      : !hasWriteAccess(auth.me, effCluster, effNs)
    : isReadonly()
  // shadcn 原语与 <CdsButton> 读 ReadonlyContext。
  // 始终渲染同一棵树（权限异步到达导致 disabled 翻转时子树不重挂、输入态不丢）；
  // ReadonlyContext 取 outer || disabled，内层永不把外层的 true 重置为 false。
  return <ReadonlyContext.Provider value={outerReadonly || disabled}>{children}</ReadonlyContext.Provider>
}

/** 写操作入口包裹：无对应权限或只读账号下不渲染 */
export function WriteOnly({
  children,
  perm,
  cluster,
  namespace,
  scopeLevel,
}: { children: ReactNode } & GuardPermProps) {
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const effCluster = cluster !== undefined ? cluster : (app?.cluster ?? '')
  const effNs = namespace !== undefined ? namespace : (app?.namespace ?? '')
  const allowed = auth?.me
    ? perm
      ? auth.canAccess(perm, { cluster: effCluster, namespace: effNs, scopeLevel })
      : hasWriteAccess(auth.me, effCluster, effNs)
    : !isReadonly()
  return allowed ? <>{children}</> : null
}
