import { Accordion as AccordionPrimitive } from '@animate-ui/react/primitives/base-ui/accordion'
import { Collapsible as CollapsiblePrimitive } from '@animate-ui/react/primitives/base-ui/collapsible'
import { ChevronDown } from 'lucide-react'

import { cn } from '@/lib/cn'

/**
 * 替代 antd Collapse。DESIGN §1.5 禁止动画 height：这里的面板只做 opacity 淡入淡出，不做高度过渡；
 * 需要平滑高度展开的场景改用项目的 .cds-grid-collapse（grid-template-rows 0fr→1fr）。
 */
function Collapsible(props: CollapsiblePrimitive.Root.Props) {
  return <CollapsiblePrimitive.Root data-slot="collapsible" {...props} />
}

function CollapsibleTrigger(props: CollapsiblePrimitive.Trigger.Props) {
  return <CollapsiblePrimitive.Trigger data-slot="collapsible-trigger" {...props} />
}

function CollapsibleContent({ className, ...props }: CollapsiblePrimitive.Panel.Props) {
  return (
    <CollapsiblePrimitive.Panel
      data-slot="collapsible-content"
      keepMounted
      className={cn('overflow-hidden transition-opacity duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none data-[closed]:opacity-0', className)}
      {...props}
    />
  )
}

function Accordion(props: AccordionPrimitive.Root.Props) {
  return <AccordionPrimitive.Root data-slot="accordion" {...props} />
}

function AccordionItem({ className, ...props }: AccordionPrimitive.Item.Props) {
  return (
    <AccordionPrimitive.Item
      data-slot="accordion-item"
      className={cn('border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border-subtle)] last:border-b-0', className)}
      {...props}
    />
  )
}

function AccordionTrigger({ className, children, ...props }: AccordionPrimitive.Trigger.Props) {
  return (
    <AccordionPrimitive.Header className="m-0 flex">
      <AccordionPrimitive.Trigger
        data-slot="accordion-trigger"
        className={cn(
          'group/trigger flex min-h-[var(--cds-h-control)] flex-1 items-center justify-between gap-2 text-left text-body font-medium text-foreground outline-none',
          className,
        )}
        {...props}
      >
        {children}
        <ChevronDown className="size-4 shrink-0 text-[var(--cds-text-tertiary)] transition-[rotate] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none group-data-[panel-open]/trigger:rotate-180" />
      </AccordionPrimitive.Trigger>
    </AccordionPrimitive.Header>
  )
}

function AccordionContent({ className, ...props }: AccordionPrimitive.Panel.Props) {
  return <AccordionPrimitive.Panel data-slot="accordion-content" className={cn('overflow-hidden pb-2 text-body', className)} {...props} />
}

export { Collapsible, CollapsibleTrigger, CollapsibleContent, Accordion, AccordionItem, AccordionTrigger, AccordionContent }
