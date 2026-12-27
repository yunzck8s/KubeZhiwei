import { cva } from 'class-variance-authority'

/**
 * Button 的 cva 变体表。独立成无 JSX 的 .ts，使 node --test 可以直接加载并断言合并结果（tests/cn.test.ts）。
 * 变体与 <CdsButton> 对应：primary / secondary / outline / ghost / link / tinted / danger / brand / onContent；
 * 颜色全部来自 --cds-* 令牌；固定刻度一律换成 --cds-h-control* / --cds-font-size-* / --cds-radius（门禁 N7）。
 */
export const buttonVariants = cva(
  [
    'inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap select-none font-medium',
    'transition-[background-color,box-shadow,color,transform,scale] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
    'not-disabled:active:scale-[0.975] motion-reduce:active:scale-100',
    'disabled:cursor-not-allowed disabled:opacity-[0.48]',
    "[&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-[1em]",
  ].join(' '),
  {
    variants: {
      variant: {
        primary:
          'bg-primary text-primary-foreground shadow-cta hover:bg-[var(--cds-cta-hover)] hover:shadow-cta-hover active:bg-[var(--cds-cta-active)]',
        secondary: 'bg-[var(--cds-fill-secondary)] text-foreground hover:bg-[var(--cds-fill-secondary-hover)]',
        outline:
          'bg-card text-foreground shadow-[inset_0_0_0_var(--cds-ring-hairline)_var(--cds-border-strong)] hover:bg-[var(--cds-fill-ghost-hover)]',
        ghost: 'bg-transparent text-[var(--cds-text-secondary)] hover:bg-[var(--cds-fill-ghost-hover)] hover:text-foreground',
        link: 'bg-transparent text-[var(--cds-interact-text)] hover:text-[color-mix(in_srgb,var(--cds-interact-text)_78%,var(--cds-text-primary))] hover:underline',
        tinted:
          'bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)] shadow-[inset_0_0_0_var(--cds-ring-hairline)_color-mix(in_srgb,var(--cds-interact)_32%,transparent)] hover:bg-[color-mix(in_srgb,var(--cds-interact)_22%,transparent)] hover:shadow-[inset_0_0_0_var(--cds-ring-hairline)_color-mix(in_srgb,var(--cds-interact)_52%,transparent)]',
        danger:
          'bg-[var(--cds-tint-error)] text-destructive shadow-[inset_0_0_0_var(--cds-ring-hairline)_color-mix(in_srgb,var(--cds-error)_35%,transparent)] hover:bg-[color-mix(in_srgb,var(--cds-error)_22%,transparent)]',
        brand:
          'bg-[var(--cds-cta-brand-bg)] text-[var(--cds-on-dark)] shadow-[0_1px_3px_color-mix(in_srgb,var(--cds-cta-brand-bg)_24%,transparent),inset_0_1px_0_color-mix(in_srgb,var(--cds-on-dark)_14%,transparent)] hover:bg-[var(--cds-cta-brand-hover)] hover:shadow-[0_2px_8px_color-mix(in_srgb,var(--cds-cta-brand-bg)_36%,transparent),inset_0_1px_0_color-mix(in_srgb,var(--cds-on-dark)_18%,transparent)] active:bg-[var(--cds-cta-brand-active)]',
        onContent:
          'bg-[var(--cds-button-on-content)] text-[var(--cds-on-dark)] shadow-[inset_0_0_0_1px_var(--cds-button-on-content-ring)] backdrop-blur-[8px]',
      },
      size: {
        xxs: 'h-[var(--cds-h-control-xxs)] rounded-cds-sm px-[7px] text-caption',
        xs: 'h-[var(--cds-h-control--xs)] rounded-cds-sm px-[9px] text-footnote',
        sm: 'h-[var(--cds-h-control--sm)] rounded-cds px-[11px] text-footnote',
        md: 'h-[var(--cds-h-control)] rounded-cds px-3.5 text-body',
        lg: 'h-[var(--cds-h-control--lg)] rounded-cds-lg px-[18px] gap-2 text-prose',
        icon: 'size-[var(--cds-h-control--sm)] rounded-cds p-0 text-body',
      },
    },
    defaultVariants: { variant: 'secondary', size: 'md' },
  },
)
