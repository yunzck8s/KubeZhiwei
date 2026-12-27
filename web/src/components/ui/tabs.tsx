import { Tabs as TabsPrimitive } from '@animate-ui/react/primitives/base-ui/tabs'

import { cn } from '@/lib/cn'

/**
 * 替代 antd Tabs（线型）。分段胶囊用项目既有 <SegmentedControl>；本组件为下划线指示条，指示条用 --cds-interact。
 * 指示条位置与宽度由 Base UI 以 CSS 变量提供，只动 translate 与 width 并遵守 motion-reduce。
 */
function Tabs({ className, ...props }: TabsPrimitive.Root.Props) {
  return <TabsPrimitive.Root data-slot="tabs" className={cn('flex flex-col gap-2', className)} {...props} />
}

function TabsList({ className, children, ...props }: TabsPrimitive.List.Props) {
  return (
    <TabsPrimitive.List
      data-slot="tabs-list"
      className={cn('relative flex items-center gap-4 border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)]', className)}
      {...props}
    >
      {children}
      <TabsPrimitive.Indicator
        data-slot="tabs-indicator"
        className="absolute bottom-0 left-0 h-[var(--cds-h-indicator)] w-[var(--active-tab-width)] translate-x-[var(--active-tab-left)] rounded-full bg-[var(--cds-interact)] transition-[translate,width] duration-[var(--cds-dur-base)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none"
      />
    </TabsPrimitive.List>
  )
}

function TabsTrigger({ className, ...props }: TabsPrimitive.Tab.Props) {
  return (
    <TabsPrimitive.Tab
      data-slot="tabs-trigger"
      className={cn(
        'inline-flex h-[var(--cds-h-control)] items-center gap-1.5 whitespace-nowrap text-body font-medium text-[var(--cds-text-secondary)] outline-none transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:text-foreground data-[active]:text-[var(--cds-interact-text)] disabled:cursor-not-allowed disabled:opacity-[0.48]',
        className,
      )}
      {...props}
    />
  )
}

function TabsContent({ className, ...props }: TabsPrimitive.Panel.Props) {
  return <TabsPrimitive.Panel data-slot="tabs-content" className={cn('outline-none', className)} {...props} />
}

export { Tabs, TabsList, TabsTrigger, TabsContent }
