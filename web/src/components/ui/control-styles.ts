// 输入/选择类原语共用的样式片段（DESIGN.md §1.3 / §1.2）。全部引用 --cds-* 令牌，不写固定刻度与 #hex（门禁 N3 / N7）。
// 边界：Surface 3 底色 + 1px --cds-input-border，悬停 Surface 4 + --cds-border-strong，聚焦 Surface 2 + --cds-interact
// （聚焦光环由 global.css 的 :focus-visible 统一绘制）。豁免：错误 aria-invalid、警告 data-status="warning"、
// 无边框/下划线 data-variant="borderless|underlined"、禁用 disabled / data-disabled。

export type ControlSize = 'sm' | 'md' | 'lg'
/** 兼容 small / middle / large 别名 */
export type ControlSizeInput = ControlSize | 'small' | 'middle' | 'large'

export function normalizeSize(s: ControlSizeInput | undefined): ControlSize {
  return s === 'small' ? 'sm' : s === 'large' ? 'lg' : s === 'middle' || s === undefined ? 'md' : s
}
export type ControlStatus = 'error' | 'warning'
export type ControlVariant = 'outlined' | 'borderless' | 'underlined'

export const controlHeight: Record<ControlSize, string> = {
  sm: 'h-[var(--cds-h-control--sm)]',
  md: 'h-[var(--cds-h-control)]',
  lg: 'h-[var(--cds-h-control--lg)]',
}

const SURFACE = [
  'border border-[length:var(--cds-ring-hairline)] border-input bg-[var(--cds-surface-3)] text-foreground',
  'transition-[background-color,border-color,box-shadow] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)]',
  'hover:border-[var(--cds-border-strong)] hover:bg-[var(--cds-surface-4)]',
  'focus-visible:border-[var(--cds-interact)] focus-visible:bg-[var(--cds-surface-2)]',
  'data-[popup-open]:border-[var(--cds-interact)] data-[popup-open]:bg-[var(--cds-surface-2)]',
  // 错误 / 警告环只在「可用」时显示：禁用态（含只读）压住校验环，灰态不带红 / 橙边框（DESIGN §1.3：禁用态与校验态同时出现时禁用优先）。
  // SURFACE 只能用在原生 form 元素（input / textarea / button 等）上：`enabled:` 即 :enabled 伪类，对 span / div 根不成立；
  // 给 Select 触发器加 focusableWhenDisabled 会让它禁用时不输出 disabled 属性，`enabled:` 就整个失效。span 根的控件（Checkbox / Radio）用 data-[disabled]:aria-[invalid=true]: 压住。
  'enabled:aria-[invalid=true]:border-[var(--cds-error)] enabled:aria-[invalid=true]:hover:border-[var(--cds-error)]',
  'enabled:data-[status=warning]:border-[var(--cds-warning)] enabled:data-[status=warning]:hover:border-[var(--cds-warning)]',
  'data-[variant=borderless]:border-transparent data-[variant=borderless]:bg-transparent',
  'data-[variant=underlined]:rounded-none data-[variant=underlined]:border-x-transparent data-[variant=underlined]:border-t-transparent data-[variant=underlined]:bg-transparent',
  'disabled:cursor-not-allowed disabled:border-transparent disabled:bg-[var(--cds-surface-4)] disabled:opacity-[0.48] disabled:hover:bg-[var(--cds-surface-4)]',
  'data-[disabled]:cursor-not-allowed data-[disabled]:border-transparent data-[disabled]:bg-[var(--cds-surface-4)] data-[disabled]:opacity-[0.48]',
]

/** 文本类控件（input / textarea / select trigger / combobox / date trigger）共用外观 */
export const controlSurface = SURFACE.join(' ')

export const controlText = 'rounded-cds px-2.5 text-body outline-none placeholder:text-[var(--cds-text-muted)]'

/**
 * 复合外框（InputGroup / NumberInput / Combobox）：边框由外层经 .cds-composite-input 的 inset 环绘制，
 * 内层输入框不得再画边框（DESIGN §1.3 单闭合边框）。
 * 错误 / 警告 / 无边框 / 下划线 / 禁用的豁免样式写在 global.css（.cds-composite-input[...]）：
 * global.css 未分层，用分层的 Tailwind 工具类压不过它（B4），所以这里只放布局类。
 */
export const compositeShell = 'cds-composite-input flex w-full min-w-0 items-center gap-1.5 rounded-cds px-2.5 text-body'

/** 浮层（popover / select / combobox / menu / tooltip）共用外观：86% 半透明磨砂（--cds-surface-popover-glass）+ 浮层阴影，不叠边框（1-Border Rule） */
export const popupSurface =
  'cds-popup-glass rounded-cds text-popover-foreground shadow-popover outline-none'

/** 浮层进出场锚点与连续划过瞬切：具体 enter/exit 动效由 Animate UI v2 Motion 驱动（DESIGN §1.5） */
export const popupMotion = 'origin-[var(--transform-origin)] data-[instant]:duration-0 motion-reduce:transition-none'

export const popupItem =
  'flex min-h-[var(--cds-h-control--sm)] cursor-default select-none items-center gap-2 rounded-cds-sm px-2 text-body outline-none transition-colors duration-[var(--cds-dur-instant)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none data-[highlighted]:bg-[var(--cds-fill-ghost-hover)] data-[disabled]:pointer-events-none data-[disabled]:opacity-[0.48]'

/** 将 status / variant 转为 data 属性（§1.3 豁免依赖它们；错误态另由 aria-invalid 表达） */
export function controlAttrs(status?: ControlStatus, variant?: ControlVariant) {
  return {
    'aria-invalid': status === 'error' ? (true as const) : undefined,
    'data-status': status === 'warning' ? ('warning' as const) : undefined,
    'data-variant': variant && variant !== 'outlined' ? variant : undefined,
  }
}
