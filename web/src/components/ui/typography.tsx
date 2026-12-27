import type { CSSProperties, HTMLAttributes, ReactNode } from 'react'
import { cva, type VariantProps } from 'class-variance-authority'

import { cn } from '@/lib/cn'
import { CopyButton } from '../cds/CopyButton'

/**
 * 替代 antd Typography.Text / Title / Paragraph（DESIGN.md mapping §5）。
 * type → 文本阶梯与语义色；strong → font-semibold（≤600）；ellipsis → truncate / 多行 line-clamp；copyable → CopyButton。
 * Link 直接用 <a> + react-router，不单独封装。
 */
// eslint-disable-next-line react-refresh/only-export-components
export const textVariants = cva('', {
  variants: {
    type: {
      default: 'text-foreground',
      secondary: 'text-[var(--cds-text-secondary)]',
      tertiary: 'text-[var(--cds-text-tertiary)]',
      muted: 'text-[var(--cds-text-muted)]',
      success: 'text-[var(--cds-success)]',
      warning: 'text-[var(--cds-warning)]',
      danger: 'text-[var(--cds-error)]',
    },
    size: { caption: 'text-caption', footnote: 'text-footnote', body: 'text-body', prose: 'text-prose' },
    strong: { true: 'font-semibold', false: '' },
    mono: { true: 'font-mono tabular-nums', false: '' },
  },
  defaultVariants: { type: 'default', strong: false, mono: false },
})

export interface TextProps extends Omit<HTMLAttributes<HTMLSpanElement>, 'color'>, VariantProps<typeof textVariants> {
  /** true：单行省略；数字：多行省略行数 */
  ellipsis?: boolean | number
  /** 传入字符串则渲染复制按钮；true 时复制 children（children 须为字符串） */
  copyable?: boolean | string
  /** 单行省略时的原生 title（需要 Tooltip 时由调用方包 <Tooltip>） */
  title?: string
  children?: ReactNode
}

function Text({ className, type, size, strong, mono, ellipsis, copyable, style, children, ...props }: TextProps) {
  const rows = typeof ellipsis === 'number' ? ellipsis : 0
  const clampStyle: CSSProperties | undefined =
    rows > 1 ? { display: '-webkit-box', WebkitLineClamp: rows, WebkitBoxOrient: 'vertical', overflow: 'hidden' } : undefined
  const copyText = typeof copyable === 'string' ? copyable : copyable && typeof children === 'string' ? children : null
  return (
    <span
      data-slot="text"
      className={cn(textVariants({ type, size, strong, mono }), ellipsis === true || rows === 1 ? 'block min-w-0 truncate' : '', className)}
      style={{ ...clampStyle, ...style }}
      {...props}
    >
      {children}
      {copyText ? <CopyButton text={copyText} iconOnly size="xxs" /> : null}
    </span>
  )
}

export interface ParagraphProps extends TextProps {
  /** 段落默认带 prose 行高 */
  as?: 'p' | 'div'
}

function Paragraph({ as: Tag = 'p', className, ...props }: ParagraphProps) {
  return (
    <Tag data-slot="paragraph" className={cn('m-0 text-prose', className)}>
      <Text {...props} />
    </Tag>
  )
}

const TITLE_LEVEL: Record<1 | 2 | 3 | 4, string> = {
  1: 'text-title',
  2: 'text-heading',
  3: 'text-body',
  4: 'text-footnote',
}

export interface TitleProps extends Omit<HTMLAttributes<HTMLHeadingElement>, 'color'> {
  level?: 1 | 2 | 3 | 4
}

function Title({ level = 2, className, ...props }: TitleProps) {
  const Tag = `h${level}` as 'h1' | 'h2' | 'h3' | 'h4'
  return <Tag data-slot="title" className={cn('m-0 font-semibold text-foreground', TITLE_LEVEL[level], className)} {...props} />
}

export { Text, Paragraph, Title }
