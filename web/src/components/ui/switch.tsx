import type { ReactNode } from 'react'
import { Switch as SwitchPrimitive } from '@animate-ui/react/primitives/base-ui/switch'

import { cn } from '@/lib/cn'
import { useReadonly } from './readonly-context'

export interface SwitchProps extends Omit<SwitchPrimitive.Root.Props, 'onCheckedChange'> {
  /** antd onChange(checked) → onCheckedChange(checked) */
  onCheckedChange?: (checked: boolean) => void
  size?: 'sm' | 'md'
  /** antd loading：显示忙态并禁用切换 */
  loading?: boolean
  /** antd checkedChildren / unCheckedChildren */
  checkedChildren?: ReactNode
  unCheckedChildren?: ReactNode
}

/** 替代 antd Switch。读 ReadonlyContext（门禁 N5）；轨道 md 40×24（高取 --cds-h-control--xs，滑块 --cds-h-control-nested，随密度 22/20）、sm 28×16（滑块 12），滑块只做 translate，两端各留 2px。 */
function Switch({ className, size = 'md', loading, disabled, checkedChildren, unCheckedChildren, onCheckedChange, ...props }: SwitchProps) {
  const readonly = useReadonly()
  return (
    <SwitchPrimitive.Root
      data-slot="switch"
      data-size={size}
      disabled={disabled || readonly || loading}
      onCheckedChange={(checked) => onCheckedChange?.(checked)}
      className={cn(
        'group/switch relative inline-flex shrink-0 items-center rounded-full outline-none transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)]',
        // 关闭态轨道用 --cds-text-muted：对卡片（--cds-surface-2）≥ 3:1（WCAG 1.4.11），6 组 {light,dark} × {teal,terracotta,ink} 由 tests/switchContrast.test.ts 从 tokens.css 算出并断言
        'bg-[var(--cds-text-muted)] data-[checked]:bg-[var(--cds-cta-bg)]',
        // Base UI 的 Switch 根是 <span>，禁用时只带 data-disabled（A6）
        'data-[disabled]:cursor-not-allowed data-[disabled]:opacity-[0.48] data-[loading=true]:cursor-progress',
        // 轨道宽只在这里定义一次（--switch-w），滑块选中位移从它推出，改宽度不会再溢出
        size === 'sm' ? 'h-[var(--cds-h-switch-sm)] w-[var(--switch-w)] [--switch-w:1.75rem]' : 'h-[var(--cds-h-control--xs)] w-[var(--switch-w)] [--switch-w:2.5rem]',
        className,
      )}
      data-loading={loading ? 'true' : undefined}
      {...props}
    >
      {checkedChildren || unCheckedChildren ? (
        <span aria-hidden="true" className="pointer-events-none absolute inset-x-1.5 flex items-center justify-between text-caption text-[var(--cds-cta-text)]">
          <span className="opacity-0 group-data-[checked]/switch:opacity-100">{checkedChildren}</span>
          <span className="opacity-100 group-data-[checked]/switch:opacity-0">{unCheckedChildren}</span>
        </span>
      ) : null}
      <SwitchPrimitive.Thumb
        data-slot="switch-thumb"
        className={cn(
          'pointer-events-none block rounded-full bg-[var(--cds-cta-text)] shadow-panel transition-[translate] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
          // 未选中左留 2px（translate-x-0.5）；选中位移 = 轨道宽 − 滑块宽 − 2px（translate 的 100% 是滑块自身宽），右留 2px，左右对称
          size === 'sm' ? 'size-3' : 'size-[var(--cds-h-control-nested)]',
          'translate-x-0.5 data-[checked]:translate-x-[calc(var(--switch-w)_-_100%_-_2px)]',
        )}
      />
    </SwitchPrimitive.Root>
  )
}

export { Switch }
