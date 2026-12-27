import { useState, type KeyboardEvent, type MouseEvent } from 'react'
import type { GrafanaSeries } from '../../api/grafana'
import { formatGrafanaValue, reduceSeriesValue } from './grafanaModel'
import { resolveLegendCalcs } from './grafanaOverrides'

export interface GrafanaLegendSeriesItem {
  key: string
  label: string
  color: string
  unit: string
  decimals?: number | null
  series: GrafanaSeries
}

export interface GrafanaLegendProps {
  items: GrafanaLegendSeriesItem[]
  legendCalcs?: string[]
  isTable: boolean
  height: number
  hiddenKeys: ReadonlySet<string>
  onToggleSeries: (key: string, multiToggle: boolean) => void
  onExpandChange?: (expanded: boolean) => void
}

export function GrafanaLegend({
  items,
  legendCalcs,
  isTable,
  height,
  hiddenKeys,
  onToggleSeries,
  onExpandChange,
}: GrafanaLegendProps) {
  const [expanded, setExpanded] = useState(false)
  const calcCols = resolveLegendCalcs(legendCalcs)

  const handleItemClick = (key: string, e: MouseEvent) => {
    onToggleSeries(key, e.ctrlKey || e.metaKey)
  }

  const handleItemKeyDown = (key: string, e: KeyboardEvent) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      onToggleSeries(key, e.ctrlKey || e.metaKey)
    }
  }

  if (!isTable) {
    const canExpand = items.length > 4
    const toggleExpand = () => {
      const next = !expanded
      setExpanded(next)
      onExpandChange?.(next)
    }

    return (
      <div
        style={{
          display: 'flex',
          alignItems: expanded ? 'flex-start' : 'center',
          gap: 6,
          minHeight: height,
          maxHeight: expanded ? 88 : height,
          paddingTop: 4,
          flexShrink: 0,
        }}
      >
        <div
          style={{
            flex: 1,
            minWidth: 0,
            height: expanded ? 'auto' : Math.max(22, height - 4),
            maxHeight: expanded ? 84 : Math.max(22, height - 4),
            overflowX: expanded ? 'hidden' : 'auto',
            overflowY: expanded ? 'auto' : 'hidden',
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            flexWrap: expanded ? 'wrap' : 'nowrap',
            scrollbarWidth: 'thin',
          }}
        >
          {items.map((item) => {
            const isHidden = hiddenKeys.has(item.key)
            const lastVal = reduceSeriesValue(item.series, 'lastNotNull')
            return (
              <span
                key={item.key}
                role="button"
                tabIndex={0}
                title={`${item.label}（点击仅看此序列，Ctrl+点击切换）`}
                onClick={(e) => handleItemClick(item.key, e)}
                onKeyDown={(e) => handleItemKeyDown(item.key, e)}
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 5,
                  fontSize: 11,
                  lineHeight: '18px',
                  color: 'var(--cds-text-secondary)',
                  maxWidth: 220,
                  flexShrink: 0,
                  cursor: 'pointer',
                  userSelect: 'none',
                  opacity: isHidden ? 0.42 : 1,
                }}
              >
                <span
                  style={{
                    width: 7,
                    height: 7,
                    borderRadius: '50%',
                    background: isHidden ? 'var(--cds-text-muted)' : item.color,
                    flexShrink: 0,
                  }}
                />
                <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {item.label}
                </span>
                {lastVal != null && (
                  <span
                    className="tabular-nums"
                    style={{ color: 'var(--cds-text-tertiary)', whiteSpace: 'nowrap', flexShrink: 0 }}
                  >
                    {formatGrafanaValue(lastVal, item.unit, item.decimals)}
                  </span>
                )}
              </span>
            )
          })}
        </div>
        {canExpand && (
          <button
            type="button"
            onClick={toggleExpand}
            aria-label={expanded ? '收起图例' : '展开全部图例'}
            style={{
              flexShrink: 0,
              border: 'none',
              background: 'var(--cds-surface-3)',
              color: 'var(--cds-text-secondary)',
              fontSize: 11,
              lineHeight: '18px',
              padding: '1px 6px',
              borderRadius: 4,
              cursor: 'pointer',
              whiteSpace: 'nowrap',
            }}
          >
            {expanded ? '收起' : `共${items.length}`}
          </button>
        )}
      </div>
    )
  }

  const gridTemplateColumns = `minmax(0, 1fr) repeat(${calcCols.length}, minmax(max-content, auto))`

  return (
    <div
      className="cds-scroll-mask-y"
      style={{
        height,
        overflowY: 'auto',
        overflowX: 'auto',
        paddingTop: 2,
        fontSize: 11,
        flexShrink: 0,
      }}
    >
      <div
        style={{
          display: 'grid',
          gridTemplateColumns,
          alignItems: 'center',
          columnGap: 10,
          padding: '2px 4px',
          position: 'sticky',
          top: 0,
          zIndex: 1,
          background: 'var(--cds-surface-2)',
          borderBottom: '1px solid var(--cds-border-subtle)',
          color: 'var(--cds-text-tertiary)',
          fontWeight: 500,
        }}
      >
        <span style={{ whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
          序列
        </span>
        {calcCols.map((col) => (
          <span
            key={col.key}
            style={{ textAlign: 'right', whiteSpace: 'nowrap', overflow: 'hidden' }}
          >
            {col.label}
          </span>
        ))}
      </div>

      {items.map((item) => {
        const isHidden = hiddenKeys.has(item.key)
        return (
          <div
            key={item.key}
            role="button"
            tabIndex={0}
            title={`${item.label}（点击仅看此序列，Ctrl+点击切换）`}
            onClick={(e) => handleItemClick(item.key, e)}
            onKeyDown={(e) => handleItemKeyDown(item.key, e)}
            style={{
              display: 'grid',
              gridTemplateColumns,
              alignItems: 'center',
              columnGap: 10,
              padding: '2px 4px',
              color: 'var(--cds-text-secondary)',
              cursor: 'pointer',
              userSelect: 'none',
              opacity: isHidden ? 0.42 : 1,
            }}
          >
            <span
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 5,
                minWidth: 0,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              <span
                style={{
                  width: 7,
                  height: 7,
                  borderRadius: '50%',
                  background: isHidden ? 'var(--cds-text-muted)' : item.color,
                  flexShrink: 0,
                }}
              />
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {item.label}
              </span>
            </span>
            {calcCols.map((col, colIdx) => {
              const val = reduceSeriesValue(item.series, col.reducer)
              const isLastCol = colIdx === calcCols.length - 1
              return (
                <span
                  key={col.key}
                  className="tabular-nums"
                  style={{
                    textAlign: 'right',
                    whiteSpace: 'nowrap',
                    overflow: 'hidden',
                    color: isLastCol ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                    fontWeight: isLastCol ? 600 : 400,
                  }}
                >
                  {formatGrafanaValue(val, item.unit, item.decimals)}
                </span>
              )
            })}
          </div>
        )
      })}
    </div>
  )
}
