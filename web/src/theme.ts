/**
 * 全局主题常量与类型 —— KubeZhiwei Precision Atelier (CDS 4.0)。
 * 调色、表面阶梯与密度的唯一事实源是 styles/tokens.css（DESIGN §1）；本文件只保留类型、强调色元数据与图表字体。
 * 1. 四层正交色彩隔离（支持三主题色调循环切换，与固定遥测蓝 --cds-info 正交解耦）：
 *    - 品牌陶土橙（#D97757 / #C6613F）：收敛于非文本 AI 品牌触点；显式 brand 按钮底色用 --cds-cta-brand-bg；
 *    - 交互控制色（--cds-interact）：默认「精密青 Teal」（#1098AD / #0B7285），可选「赤陶橙 Terracotta」（#E07A59 / #B85030）与「墨韵黑 Ink」（#E2E8F0 / #0F172A）；
 *    - 主按钮 CTA（--cds-cta-bg + 顶部 1px 镜面高光 + --cds-cta-text）：遵循「单视口单主 CTA」纪律，5 级语义与图表色板保持独立不变。
 * 2. 双模感知等距表面阶梯：
 *    Dark  (Obsidian-Slate):  Surface 0 (#090B10) → Surface 1 (#0E1117) → Surface 2 (#151922) → Surface 3 (#1C222E) → Surface 4 (#252C3B) → Popover (#1E2432)
 *    Light (Alabaster-Paper): Surface 0 (#EFF2F6) → Surface 1 (#F7F8FA) → Surface 2 (#FFFFFF) → Surface 3 (#EEF1F5) → Surface 4 (#E3E7EE) → Popover (#FFFFFF)
 * 3. 舒适 / 紧凑双密度体系：字号 (13/12) 与控件高度 (32/28) 由 tokens.css 的 data-density 显式控制。
 */

export type ThemePreference = 'dark' | 'light' | 'system'
export type ResolvedTheme = 'dark' | 'light'
export type DensityMode = 'comfortable' | 'compact'
export type AccentTheme = 'teal' | 'terracotta' | 'ink'

export const ACCENT_THEME_ORDER: readonly AccentTheme[] = ['teal', 'terracotta', 'ink'] as const

export function isAccentTheme(v: unknown): v is AccentTheme {
  return v === 'teal' || v === 'terracotta' || v === 'ink'
}

/** 兼容迁移旧版 'cobalt' 偏好到默认 'teal'，非法值同样回落 'teal'。 */
export function normalizeAccentTheme(v: unknown): AccentTheme {
  if (v === 'cobalt') return 'teal'
  return isAccentTheme(v) ? v : 'teal'
}

export interface AccentThemeMeta {
  value: AccentTheme
  label: string
  enLabel: string
  dotLight: string
  dotDark: string
  description: string
}

export const ACCENT_THEME_META: Record<AccentTheme, AccentThemeMeta> = {
  teal: {
    value: 'teal',
    label: '精密青',
    enLabel: 'Teal',
    dotLight: '#0B7285',
    dotDark: '#1098AD',
    description: '正交于遥测蓝的精密仪器青',
  },
  terracotta: {
    value: 'terracotta',
    label: '赤陶橙',
    enLabel: 'Terracotta',
    dotLight: '#B85030',
    dotDark: '#E07A59',
    description: '温润经典的 CDS 陶土橙',
  },
  ink: {
    value: 'ink',
    label: '墨韵黑',
    enLabel: 'Ink',
    dotLight: '#0F172A',
    dotDark: '#E2E8F0',
    description: '极简高对比单色墨韵',
  },
}

/** 品牌陶土橙（tokens.css --cds-clay，用于非文本 AI 品牌触点） */
export const BRAND_PRIMARY = '#D97757'

/** 深色侧栏 / 顶栏基底色：Surface 0（tokens.css --cds-surface-0） */
export const SIDER_BG = '#090B10'

export const FONT_FAMILY =
  '"Geist Variable", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "PingFang TC", "Hiragino Sans GB", "Microsoft YaHei UI", "Microsoft YaHei", sans-serif'
