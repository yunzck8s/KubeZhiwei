import { Mono } from './ui'
import { SimpleTooltip } from './ui/tooltip'
import { fmtHostPct, levelColor, pctOf } from '../lib/metrics'

export interface ResourceMeterProps {
  /** metrics-server 未返回该 Pod 数据时为 undefined */
  usage?: number
  request?: number
  limit?: number
  fmt: (v: number) => string
  trackBg?: string
  /** 开启后渲染第 3 行「占主机 X.X%」（节点详情 Pods 页签专用；无指标行同样保留次行高度防行高跳变） */
  showHostShare?: boolean
  /** 节点物理总容量（Node.status.capacity，与节点详情顶部利用率卡片分母一致） */
  hostCapacity?: number
  /** 节点可分配容量（Node.status.allocatable，仅在 Tooltip 中作为参考附带） */
  hostAllocatable?: number
}

/**
 * 全站共享 Pod CPU / 内存复合单元格（CDS 2.0）：
 * - 第 1 行：实时用量 + Pod 配额使用率%（未设 Request/Limit 标「未限」，无指标显示 —）
 * - 第 2 行：4px 水位条（无数据或未设配额时保持空轨道占位，确保表格行高严丝合缝）
 * - 第 3 行（可选 showHostShare）：占当前节点物理容量百分比（支持 <0.1% 精度保护）
 */
export function ResourceMeter({
  usage,
  request,
  limit,
  fmt,
  trackBg = 'var(--cds-alpha-2)',
  showHostShare = false,
  hostCapacity,
  hostAllocatable,
}: ResourceMeterProps) {
  const pct = usage != null ? pctOf(usage, request, limit) : undefined
  const color = pct != null ? levelColor(pct, limit != null) : undefined
  const hostPct = showHostShare ? fmtHostPct(usage, hostCapacity) : undefined
  const allocPct = showHostShare ? fmtHostPct(usage, hostAllocatable) : undefined

  const tooltipLines: string[] = []
  if (usage == null) {
    tooltipLines.push('metrics-server 未返回该 Pod 的实时用量数据')
  } else {
    tooltipLines.push(
      `实时用量 ${fmt(usage)}` +
        (pct != null ? `（配额使用率 ${pct}%，按${limit != null ? '上限 Limit' : '请求 Request'}计）` : '（未设置 Request / Limit）'),
    )
  }
  tooltipLines.push(
    `Pod 配额：请求 ${request != null ? fmt(request) : '未设置'} · 上限 ${limit != null ? fmt(limit) : '未设置'}`,
  )
  if (showHostShare) {
    const capText = hostCapacity != null && hostCapacity > 0 ? fmt(hostCapacity) : '未知'
    const allocText = hostAllocatable != null && hostAllocatable > 0 ? fmt(hostAllocatable) : '未知'
    tooltipLines.push(
      `主机物理容量：${capText}${hostPct ? `（当前占主机 ${hostPct}）` : ''}`,
    )
    tooltipLines.push(
      `主机可分配量：${allocText}${allocPct ? `（占可分配 ${allocPct}）` : ''}`,
    )
  }

  return (
    <SimpleTooltip
      title={
        <div style={{ display: 'flex', flexDirection: 'column', gap: 2, fontSize: 12 }}>
          {tooltipLines.map((line, i) => (
            <div key={i} className="tabular-nums">
              {line}
            </div>
          ))}
        </div>
      }
    >
      <div style={{ width: '100%' }}>
        <div
          style={{
            display: 'flex',
            alignItems: 'baseline',
            justifyContent: 'space-between',
            gap: 8,
            minHeight: 18,
            lineHeight: '18px',
            whiteSpace: 'nowrap',
          }}
        >
          <Mono style={{ fontWeight: 500 }}>{usage != null ? fmt(usage) : '—'}</Mono>
          {pct != null ? (
            <span className="tabular-nums" style={{ fontSize: 11, fontWeight: 600, color }}>
              {pct}%
            </span>
          ) : (
            usage != null && (
              <span style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-muted)' }}>未限</span>
            )
          )}
        </div>
        <div style={{ marginTop: 4, height: 4, borderRadius: 2, background: trackBg, overflow: 'hidden' }}>
          {pct != null && (
            <div
              style={{
                width: `${Math.min(100, pct)}%`,
                height: '100%',
                borderRadius: 2,
                background: color,
              }}
            />
          )}
        </div>
        {showHostShare && (
          <div
            className="tabular-nums"
            style={{
              marginTop: 4,
              fontSize: 11,
              lineHeight: '14px',
              color: 'var(--cds-text-tertiary)',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 6,
            }}
          >
            <span>占主机</span>
            <Mono
              style={{
                fontSize: 11,
                fontWeight: 500,
                color: hostPct ? 'var(--cds-text-secondary)' : 'var(--cds-text-muted)',
              }}
            >
              {hostPct ?? '—'}
            </Mono>
          </div>
        )}
      </div>
    </SimpleTooltip>
  )
}
