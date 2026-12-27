import type { ReactNode } from 'react'
import { Slider as SliderPrimitive } from '@animate-ui/react/primitives/base-ui/slider'

import { cn } from '@/lib/cn'
import { useReadonly } from './readonly-context'

export type SliderProps = SliderPrimitive.Root.Props & {
  /** 每个把手各自的可访问名（range 时区分「起点 / 终点」）；单个 `aria-label` 只能给整组命名。转发到每个 Thumb */
  getAriaLabel?: (index: number) => string
  /** 读屏读出的值文字（如「时间窗 20%」）。转发到每个 Thumb */
  getAriaValueText?: (formattedValue: string, value: number, index: number) => string
  /** antd tooltip.formatter：键盘聚焦（:focus-visible），或正在拖动且该把手持有焦点时，在它上方显示数值气泡（Base UI 的 data-dragging 会同时点亮 range 的所有把手，所以拖动态要再叠加焦点；鼠标松开后气泡随之收起）。true 显示原值；传函数自定义文字 */
  valueTooltip?: boolean | ((value: number, index: number) => ReactNode)
}

/**
 * 替代 antd Slider（单值与 range：value 传数组即为 range）。读 ReadonlyContext（门禁 N5）。
 * marks 未封装：shortcut: 使用方在 Slider 外自行渲染刻度，第二个使用者出现再抽取。
 */
function Slider({ className, disabled, value, defaultValue, getAriaLabel, getAriaValueText, valueTooltip, ...props }: SliderProps) {
  const readonly = useReadonly()
  const thumbs = Array.isArray(value) ? value.length : Array.isArray(defaultValue) ? defaultValue.length : 1
  return (
    <SliderPrimitive.Root
      data-slot="slider"
      value={value}
      defaultValue={defaultValue}
      disabled={disabled || readonly}
      className={cn('w-full data-[disabled]:cursor-not-allowed data-[disabled]:opacity-[0.48]', className)}
      {...props}
    >
      <SliderPrimitive.Control className="flex h-[var(--cds-h-control--sm)] w-full touch-none items-center select-none">
        <SliderPrimitive.Track className="relative h-[var(--cds-h-track-sm)] w-full rounded-full bg-[var(--cds-surface-4)]">
          <SliderPrimitive.Indicator className="rounded-full bg-[var(--cds-interact)]" />
          {Array.from({ length: thumbs }, (_, i) => (
            <SliderPrimitive.Thumb
              key={i}
              index={thumbs > 1 ? i : undefined}
              getAriaLabel={getAriaLabel}
              getAriaValueText={getAriaValueText}
              className="group/thumb size-3.5 rounded-full bg-[var(--cds-surface-2)] shadow-[0_0_0_2px_var(--cds-cta-bg)] outline-none has-[input:focus-visible]:shadow-[0_0_0_2px_var(--cds-cta-bg),0_0_0_4px_var(--cds-surface-1),0_0_0_6px_var(--cds-interact)] after:pointer-events-none after:absolute after:inset-px after:z-20 after:rounded-full after:bg-[var(--cds-surface-2)]"
            >
              {valueTooltip ? (
                <span
                  data-slot="slider-value-tooltip"
                  aria-hidden
                  className="pointer-events-none absolute bottom-full left-1/2 z-10 mb-2 -translate-x-1/2 whitespace-nowrap rounded-cds-sm bg-[var(--cds-surface-popover)] px-2 py-1 text-footnote text-popover-foreground opacity-0 shadow-popover transition-opacity group-has-[input:focus-visible]/thumb:opacity-100 group-[[data-dragging]:has(input:focus)]/thumb:opacity-100 motion-reduce:transition-none"
                >
                  <SliderPrimitive.Value>
                    {(formatted, values) => (typeof valueTooltip === 'function' ? valueTooltip(values[thumbs > 1 ? i : 0], i) : formatted[thumbs > 1 ? i : 0])}
                  </SliderPrimitive.Value>
                </span>
              ) : null}
            </SliderPrimitive.Thumb>
          ))}
        </SliderPrimitive.Track>
      </SliderPrimitive.Control>
    </SliderPrimitive.Root>
  )
}

export { Slider }
