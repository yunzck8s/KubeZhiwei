import { ArrowDown, ArrowUp, GripVertical, LayoutGrid, RotateCcw } from 'lucide-react'
import { Reorder, useDragControls } from 'motion/react'
import { CdsButton } from '../../components/ui'
import { Popover, PopoverContent, PopoverTrigger } from '../../components/ui/popover'
import { BENTO_MODULE_LABELS, DEFAULT_BENTO_ORDER } from './bentoLayout'
import type { OverviewModuleId } from './bentoLayout'

function CustomizerRow({
  id,
  index,
  total,
  onMove,
}: {
  id: OverviewModuleId
  index: number
  total: number
  onMove: (from: number, to: number) => void
}) {
  const controls = useDragControls()

  return (
    <Reorder.Item
      value={id}
      dragListener={false}
      dragControls={controls}
      className="flex items-center justify-between gap-2 rounded-[10px] bg-[var(--cds-surface-3)] px-2.5 py-2 text-footnote text-[var(--cds-text-primary)] select-none"
    >
      <div className="flex min-w-0 items-center gap-2">
        <button
          type="button"
          aria-label={`拖拽排序 ${BENTO_MODULE_LABELS[id]}`}
          onPointerDown={(e) => controls.start(e)}
          className="inline-flex size-5 cursor-grab items-center justify-center rounded border-0 bg-transparent p-0 text-[var(--cds-text-muted)] active:cursor-grabbing hover:text-[var(--cds-text-primary)]"
        >
          <GripVertical size={13} aria-hidden="true" />
        </button>
        <span className="truncate">{BENTO_MODULE_LABELS[id]}</span>
      </div>

      <div className="flex shrink-0 items-center gap-0.5">
        <button
          type="button"
          aria-label={`上移 ${BENTO_MODULE_LABELS[id]}`}
          disabled={index === 0}
          onClick={() => onMove(index, index - 1)}
          className="inline-flex size-6 cursor-pointer items-center justify-center rounded border-0 bg-transparent p-0 text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] disabled:cursor-not-allowed disabled:opacity-35"
        >
          <ArrowUp size={12} aria-hidden="true" />
        </button>
        <button
          type="button"
          aria-label={`下移 ${BENTO_MODULE_LABELS[id]}`}
          disabled={index === total - 1}
          onClick={() => onMove(index, index + 1)}
          className="inline-flex size-6 cursor-pointer items-center justify-center rounded border-0 bg-transparent p-0 text-[var(--cds-text-tertiary)] hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)] disabled:cursor-not-allowed disabled:opacity-35"
        >
          <ArrowDown size={12} aria-hidden="true" />
        </button>
      </div>
    </Reorder.Item>
  )
}

export interface OverviewBentoCustomizerProps {
  order: OverviewModuleId[]
  onChange: (next: OverviewModuleId[]) => void
}

/**
 * Motion `<Reorder.Group>` layout customizer (`dragListener={false}` drag handle + keyboard Up/Down/Reset).
 * Persists user preference in `localStorage`.
 */
export function OverviewBentoCustomizer({ order, onChange }: OverviewBentoCustomizerProps) {
  const handleMove = (from: number, to: number) => {
    if (to < 0 || to >= order.length || from === to) return
    const next = [...order]
    const [moved] = next.splice(from, 1)
    next.splice(to, 0, moved)
    onChange(next)
  }

  const handleReset = () => {
    onChange([...DEFAULT_BENTO_ORDER])
  }

  return (
    <Popover>
      <PopoverTrigger
        aria-label="自定义总览布局"
        className="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-[10px] border-0 bg-[var(--cds-surface-3)] px-2.5 text-caption font-medium text-[var(--cds-text-secondary)] transition-colors duration-150 hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)]"
      >
        <LayoutGrid size={12} aria-hidden="true" />
        <span>布局</span>
      </PopoverTrigger>
      <PopoverContent align="end" sideOffset={8} className="w-[296px] p-3">
        <div className="mb-2.5 flex items-center justify-between gap-2">
          <div>
            <div className="text-footnote font-semibold text-[var(--cds-text-primary)]">自定义 Bento 排序</div>
            <div className="text-caption text-[var(--cds-text-muted)]">拖拽手柄或使用方向按钮调整</div>
          </div>
          <CdsButton variant="ghost" size="xs" onClick={handleReset} aria-label="重置默认布局">
            <RotateCcw size={12} aria-hidden="true" />
            <span>重置</span>
          </CdsButton>
        </div>
        <Reorder.Group axis="y" values={order} onReorder={onChange} className="m-0 flex list-none flex-col gap-1.5 p-0">
          {order.map((id, idx) => (
            <CustomizerRow
              key={id}
              id={id}
              index={idx}
              total={order.length}
              onMove={handleMove}
            />
          ))}
        </Reorder.Group>
      </PopoverContent>
    </Popover>
  )
}
