// 标签筛选小胶囊：点击正选（=），Alt+点击反选（!=）。来自原 ActiveAlertsPanel.tsx L89-130（antd Tooltip 换成 SimpleTooltip，其余原样）。
import { SimpleTooltip } from '../../components/ui/tooltip'

export function LabelFilterChipButton({
  k,
  v,
  onToggle,
}: {
  k: string
  v: string
  onToggle: (name: string, value: string, equal: boolean) => void
}) {
  return (
    <SimpleTooltip title="点击正选 (=)，Alt+点击反选 (!=)">
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation()
          onToggle(k, v, !e.altKey)
        }}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          height: 22,
          padding: '0 7px',
          borderRadius: 5,
          border: 'none',
          background: 'var(--cds-surface-3)',
          color: 'var(--cds-text-secondary)',
          fontSize: 12,
          fontFamily: 'var(--font-anthropic-mono)',
          cursor: 'pointer',
          maxWidth: 240,
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
        }}
      >
        <span style={{ color: 'var(--cds-text-tertiary)' }}>{k}=</span>
        <span>{v}</span>
      </button>
    </SimpleTooltip>
  )
}
