import { useState } from 'react'
import { StatusDot } from '../../components/ui'
import type {
  AffectedServiceStat,
  AlertPipelineCounts,
  AlertTab,
  KpiFilter,
} from './alertModel'

export interface AlertPostureStripProps {
  tab: AlertTab
  kpiFilter: KpiFilter
  serviceFilter: string
  counts: AlertPipelineCounts
  affectedServices: AffectedServiceStat[]
  activeSilenceCount: number
  pendingSilenceCount: number
  reportStats: {
    total: number
    running: number
    done: number
    failed: number
  }
  loading?: boolean
  onSelectFiring: () => void
  onSelectBlastRadius: () => void
  onSelectSilences: () => void
  onSelectReports: () => void
  onToggleServiceFilter: (entityKey: string) => void
}

const HOTSPOT_COLLAPSED_LIMIT = 8

export function AlertPostureStrip({
  tab,
  kpiFilter,
  serviceFilter,
  counts,
  affectedServices,
  activeSilenceCount,
  pendingSilenceCount,
  reportStats,
  onSelectFiring,
  onSelectBlastRadius,
  onSelectSilences,
  onSelectReports,
  onToggleServiceFilter,
}: AlertPostureStripProps) {
  const [showAllHotspots, setShowAllHotspots] = useState(false)

  const firingServices = affectedServices.filter((s) => s.firingCount > 0)
  const topHotspot = firingServices[0] ?? affectedServices[0]
  const visibleHotspots = showAllHotspots
    ? affectedServices
    : affectedServices.slice(0, HOTSPOT_COLLAPSED_LIMIT)
  const hiddenHotspotCount = Math.max(0, affectedServices.length - HOTSPOT_COLLAPSED_LIMIT)

  const firingNumberColor =
    counts.critical > 0
      ? 'var(--cds-error)'
      : counts.firing > 0
        ? 'var(--cds-warning)'
        : 'var(--cds-text-primary)'

  const handleKeyActivate = (fn: () => void) => (e: React.KeyboardEvent) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      fn()
    }
  }

  const isFiringActive = tab === 'active' && (kpiFilter === 'firing' || kpiFilter === 'critical')
  const isSilenceActive = tab === 'silence'
  const isReportActive = tab === 'reports'

  return (
    <section
      aria-label="告警管道态势"
      data-cds="Card"
      style={{
        background: 'var(--cds-surface-2)',
        borderRadius: 'var(--radius-card)',
        boxShadow: 'var(--cds-panel-shadow)',
        overflow: 'hidden',
        marginBottom: 14,
      }}
    >
      <div className="cds-alerts-posture-grid">
        {/* Cell 1: 触发中告警（主数字 26px，其余 22px，构建明确字号阶梯） */}
        <div
          role="button"
          tabIndex={0}
          onClick={onSelectFiring}
          onKeyDown={handleKeyActivate(onSelectFiring)}
          className="cds-alerts-posture-cell"
          data-active={isFiringActive ? 'true' : undefined}
        >
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
            <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>
              触发中告警
            </span>
            <StatusDot
              kind={counts.critical > 0 ? 'error' : counts.firing > 0 ? 'running' : 'ready'}
            />
          </div>
          <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginTop: 6 }}>
            <span
              className="tabular-nums"
              style={{
                fontSize: 26,
                lineHeight: 1.15,
                fontWeight: 'var(--cds-wght-semibold)',
                letterSpacing: '-0.02em',
                color: firingNumberColor,
              }}
            >
              {counts.firing}
            </span>
            <span
              className="tabular-nums"
              style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}
            >
              / {counts.total} 活跃记录
            </span>
          </div>
          <div
            className="tabular-nums"
            style={{
              marginTop: 6,
              fontSize: 12,
              color: 'var(--cds-text-tertiary)',
              display: 'flex',
              alignItems: 'center',
              gap: 10,
              flexWrap: 'wrap',
            }}
          >
            {counts.firing > 0 ? (
              <>
                <span style={{ color: counts.critical > 0 ? 'var(--cds-error)' : 'var(--cds-text-tertiary)' }}>
                  严重 {counts.critical}
                </span>
                <span style={{ color: counts.warning > 0 ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>
                  警告 {counts.warning}
                </span>
                <span>提示 {counts.info}</span>
              </>
            ) : (
              <span>当前管道无未拦截触发告警</span>
            )}
          </div>
        </div>

        {/* Cell 2: 波及服务与入口 */}
        <div
          role="button"
          tabIndex={0}
          onClick={onSelectBlastRadius}
          onKeyDown={handleKeyActivate(onSelectBlastRadius)}
          className="cds-alerts-posture-cell"
        >
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
            <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>
              波及服务与入口
            </span>
            <span className="cds-posture-aux" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              按服务聚合
            </span>
          </div>
          <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginTop: 8 }}>
            <span
              className="tabular-nums"
              style={{
                fontSize: 22,
                lineHeight: 1.2,
                fontWeight: 'var(--cds-wght-semibold)',
                letterSpacing: '-0.02em',
                color: 'var(--cds-text-primary)',
              }}
            >
              {firingServices.length}
            </span>
            <span
              className="tabular-nums"
              style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}
            >
              个故障对象
            </span>
          </div>
          <div
            className="line-clamp-1 tabular-nums"
            style={{ marginTop: 7, fontSize: 12, color: 'var(--cds-text-tertiary)' }}
            title={topHotspot ? `${topHotspot.entityKey} (${topHotspot.count})` : undefined}
          >
            {topHotspot
              ? `首要焦点：${topHotspot.service}（${topHotspot.firingCount || topHotspot.count} 条）`
              : '全集群服务与网关入口运行正常'}
          </div>
        </div>

        {/* Cell 3: 静默与抑制拦截 */}
        <div
          role="button"
          tabIndex={0}
          onClick={onSelectSilences}
          onKeyDown={handleKeyActivate(onSelectSilences)}
          className="cds-alerts-posture-cell"
          data-active={isSilenceActive ? 'true' : undefined}
        >
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
            <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>
              静默与抑制拦截
            </span>
            <span
              className="tabular-nums cds-posture-aux"
              style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
            >
              生效规则 {activeSilenceCount}
            </span>
          </div>
          <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginTop: 8 }}>
            <span
              className="tabular-nums"
              style={{
                fontSize: 22,
                lineHeight: 1.2,
                fontWeight: 'var(--cds-wght-semibold)',
                letterSpacing: '-0.02em',
                color: 'var(--cds-text-primary)',
              }}
            >
              {counts.suppressed}
            </span>
            <span style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>条降噪拦截</span>
          </div>
          <div
            className="tabular-nums"
            style={{ marginTop: 7, fontSize: 12, color: 'var(--cds-text-tertiary)' }}
          >
            静默 {counts.silenced} · 抑制 {counts.inhibited}
            {pendingSilenceCount > 0 ? ` · 待生效 ${pendingSilenceCount}` : ''}
          </div>
        </div>

        {/* Cell 4: AI 根因分诊 */}
        <div
          role="button"
          tabIndex={0}
          onClick={onSelectReports}
          onKeyDown={handleKeyActivate(onSelectReports)}
          className="cds-alerts-posture-cell"
          data-active={isReportActive ? 'true' : undefined}
        >
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
            <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>
              AI 根因分诊
            </span>
            {reportStats.running > 0 ? (
              <span
                className="tabular-nums"
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 5,
                  fontSize: 12,
                  color: 'var(--cds-warning)',
                }}
              >
                <StatusDot kind="running" />
                分析中 {reportStats.running}
              </span>
            ) : (
              <span
                className="tabular-nums cds-posture-aux"
                style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}
              >
                归档 {reportStats.total}
              </span>
            )}
          </div>
          <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, marginTop: 8 }}>
            <span
              className="tabular-nums"
              style={{
                fontSize: 22,
                lineHeight: 1.2,
                fontWeight: 'var(--cds-wght-semibold)',
                letterSpacing: '-0.02em',
                color: 'var(--cds-text-primary)',
              }}
            >
              {reportStats.done}
            </span>
            <span style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>份报告就绪</span>
          </div>
          <div
            className="tabular-nums"
            style={{ marginTop: 7, fontSize: 12, color: 'var(--cds-text-tertiary)' }}
          >
            {reportStats.failed > 0
              ? `异常 ${reportStats.failed} 份 · 点击检视根因结论`
              : reportStats.total > 0
                ? '点击检视根因报告与追问记录'
                : '触发告警时自动调用大模型诊断'}
          </div>
        </div>
      </div>

      {/* 底部停靠式爆炸半径故障热点搁板（仅在触发中视图且有受影响对象时渲染） */}
      {tab === 'active' && affectedServices.length > 0 && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 8,
            flexWrap: 'wrap',
            padding: '9px 16px',
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            background: 'var(--cds-surface-2)',
          }}
        >
          <span
            style={{
              fontSize: 12,
              fontWeight: 500,
              color: 'var(--cds-text-tertiary)',
              marginRight: 2,
              flexShrink: 0,
            }}
          >
            故障热点
          </span>
          {visibleHotspots.map((svc) => {
            const active = serviceFilter === svc.entityKey
            return (
              <button
                key={svc.entityKey}
                type="button"
                onClick={() => onToggleServiceFilter(svc.entityKey)}
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 6,
                  height: 26,
                  // 描边用 border 而不是行内 box-shadow：行内阴影会压住 :focus-visible 的焦点环
                  padding: '0 calc(10px - var(--cds-ring-hairline, 1px))',
                  borderRadius: 6,
                  border: `var(--cds-ring-hairline, 1px) solid ${active ? 'var(--cds-border-strong)' : 'var(--cds-border-subtle)'}`,
                  background: active ? 'var(--cds-surface-3)' : 'transparent',
                  color: 'var(--cds-text-primary)',
                  fontSize: 13,
                  fontFamily: 'inherit',
                  cursor: 'pointer',
                  transition: 'background 140ms var(--cds-ease-swift)',
                }}
              >
                <span
                  style={{
                    width: 6,
                    height: 6,
                    borderRadius: '50%',
                    background: svc.worstColor,
                    flexShrink: 0,
                  }}
                />
                {svc.scope && (
                  <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                    {svc.scope}/
                  </span>
                )}
                <span style={{ fontWeight: active ? 600 : 500 }}>{svc.service}</span>
                <span
                  className="tabular-nums"
                  style={{
                    fontSize: 12,
                    color: active ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                    fontWeight: 500,
                  }}
                >
                  {svc.firingCount > 0 ? svc.firingCount : svc.count}
                </span>
              </button>
            )
          })}
          {hiddenHotspotCount > 0 && (
            <button
              type="button"
              onClick={() => setShowAllHotspots((v) => !v)}
              className="tabular-nums"
              style={{
                height: 26,
                padding: '0 9px',
                borderRadius: 6,
                border: 'none',
                background: 'transparent',
                color: 'var(--cds-text-tertiary)',
                fontSize: 12,
                fontFamily: 'inherit',
                cursor: 'pointer',
              }}
            >
              {showAllHotspots ? '收起' : `展开其余 ${hiddenHotspotCount} 个`}
            </button>
          )}
        </div>
      )}
    </section>
  )
}
