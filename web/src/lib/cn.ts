import { clsx } from 'clsx'
import type { ClassValue } from 'clsx'
import { extendTailwindMerge } from 'tailwind-merge'

/**
 * 与 styles/zhiwei-tw.css 的 @theme 同步的自定义类名（tests/cn.test.ts 会解析该文件核对，新增 --text-* / --radius-* / --shadow-* 必须同步登记）。
 * twMerge 默认只认 Tailwind 内置刻度：不登记时 `text-body` 会被当成「文字颜色」，
 * 与 `text-primary-foreground` 等真正的颜色类互相覆盖，把按钮前景色吞掉。
 */
export const CUSTOM_FONT_SIZES = ['caption', 'footnote', 'code', 'body', 'prose', 'heading', 'title', 'kpi', 'hero'] as const
export const CUSTOM_RADII = ['cds', 'cds-xs', 'cds-sm', 'cds-lg', 'panel', 'bento', 'composer', 'cds-card'] as const
export const CUSTOM_SHADOWS = ['cta', 'cta-hover', 'panel', 'panel-hover', 'popover', 'sandbox', 'pill'] as const

// 用 extend.theme 登记：方向圆角（rounded-t-* / -tl-* / -s-* ...）与 font-size / shadow 一并识别（S17）。
const twMerge = extendTailwindMerge({
  extend: {
    theme: {
      text: [...CUSTOM_FONT_SIZES],
      radius: [...CUSTOM_RADII],
      shadow: [...CUSTOM_SHADOWS],
    },
  },
})

/** Merge conditional Tailwind CSS classes with CDS utility overrides cleanly. */
export function cn(...inputs: ClassValue[]): string {
  return twMerge(clsx(inputs))
}
