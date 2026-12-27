import { useEffect, useRef, useState, type FocusEvent, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react'
import { Combobox as ComboboxPrimitive } from '@animate-ui/react/primitives/base-ui/combobox'
import { Check, ChevronDown, Loader2, X } from 'lucide-react'

import { cn } from '@/lib/cn'
import {
  createRemoteSearch,
  creatableOption,
  defaultFilterOption,
  filterOptions,
  resolveSelected,
  splitTokens,
  type FilterOption,
  type RemoteSearch,
  type SelectOption,
} from './combobox-model'
import {
  compositeShell,
  controlAttrs,
  controlHeight,
  popupItem,
  popupMotion,
  popupSurface,
  type ControlSize,
  type ControlStatus,
  type ControlVariant,
} from './control-styles'
import { useReadonly } from './readonly-context'

type V = string | number
type Opt = SelectOption<V>

interface BaseProps {
  options?: readonly Opt[]
  placeholder?: string
  size?: ControlSize
  status?: ControlStatus
  variant?: ControlVariant
  disabled?: boolean
  loading?: boolean
  allowClear?: boolean
  /** 本地过滤（默认大小写不敏感匹配 label / keywords / value）。远程搜索时忽略。 */
  filterOption?: FilterOption<V>
  /**
   * 远程搜索（antd onSearch + 远程加载）：传入后停用本地过滤，查询经防抖后调用；
   * 新请求中止旧请求，过期响应丢弃；已选项会缓存，不会因结果刷新而丢失标签。
   */
  onSearch?: (query: string, signal: AbortSignal) => Promise<Opt[]>
  debounceMs?: number
  /**
   * tags 模式：允许把输入内容创建为新选项（仅 string 值）。组词态回车不创建（门禁 #12）。
   * 多选的回车：没用方向键 / 鼠标挑过选项就按回车 = 创建输入的原文（antd tags）；挑过之后回车选高亮项。单选 allowCreate 沿用高亮项。
   * 不传 allowCreate：回车选第一个匹配项。
   */
  allowCreate?: boolean
  emptyText?: ReactNode
  className?: string
  id?: string
  'aria-label'?: string
  'aria-labelledby'?: string
  /** 转发到真正获得焦点的 input（FormField 的 controlProps 直接展开即可） */
  'aria-describedby'?: string
  'aria-invalid'?: boolean | 'true' | 'false'
}

export interface ComboboxSingleProps extends BaseProps {
  multiple?: false
  /** 受控值；undefined 表示非受控，用 defaultValue 起步 */
  value?: V | null
  defaultValue?: V | null
  onValueChange?: (value: V | null) => void
}
export interface ComboboxMultipleProps extends BaseProps {
  multiple: true
  value?: readonly V[]
  defaultValue?: readonly V[]
  onValueChange?: (value: V[]) => void
  /** antd maxTagCount：超出后折叠为 +N */
  maxTagCount?: number
  /** antd tokenSeparators：tags 模式下输入/粘贴含分隔符的文本时，按分隔符拆成多个标签（需 allowCreate） */
  tokenSeparators?: readonly string[]
}
export type ComboboxProps = ComboboxSingleProps | ComboboxMultipleProps

const sameOptions = (a: readonly Opt[], b: readonly Opt[]) => a.length === b.length && a.every((o, i) => o.value === b[i].value && o.label === b[i].label && o.disabled === b[i].disabled)

/** 汇总：本地过滤 / 远程结果 / 创建项 / 选中项缓存。 */
function useComboboxModel(props: BaseProps, selectedValues: readonly V[]) {
  const { options = [], filterOption = defaultFilterOption, onSearch, debounceMs, allowCreate } = props
  const [query, setQuery] = useState('')
  const [remote, setRemote] = useState<Opt[] | null>(null)
  const [remoteLoading, setRemoteLoading] = useState(false)
  // 已选项缓存：远程结果刷新后，已选项的标签仍可解析（仅在选择事件里写入，渲染期不改动）
  const [cache, setCache] = useState<ReadonlyMap<V, Opt>>(() => new Map())
  const onSearchRef = useRef(onSearch)
  const searcherRef = useRef<RemoteSearch | null>(null)
  const composingRef = useRef(false)
  useEffect(() => {
    onSearchRef.current = onSearch
  })
  useEffect(() => {
    const s = createRemoteSearch<Opt[]>({
      debounceMs,
      fetch: (q, signal) => onSearchRef.current?.(q, signal) ?? Promise.resolve([]),
      onStart: () => setRemoteLoading(true),
      onResult: (r) => {
        setRemote(r)
        setRemoteLoading(false)
      },
      onError: () => setRemoteLoading(false),
      onIdle: () => {
        setRemote(null)
        setRemoteLoading(false)
      },
    })
    searcherRef.current = s
    return () => s.cancel()
  }, [debounceMs])

  const base = onSearch ? (remote ?? options) : options
  const filtered = onSearch ? [...base] : filterOptions(base, query, filterOption)
  const create = allowCreate ? creatableOption(query, base as readonly SelectOption<string>[]) : null
  const items: Opt[] = create ? [...filtered, create] : filtered
  // 已选项标签：先查当前列表，再查初始 options（编辑场景：已选值的标签在初始 options 里），最后查选择缓存
  const resolved = resolveSelected(selectedValues, [...base, ...options], cache)
  // 受控值不在任何选项里时 resolveSelected 每次都造一个新对象；Base UI 见到「选中项换了」就把输入框还原成它的标签，键入的字会被吞（P0f-B3）。
  // 内容没变就沿用上一次的对象（渲染期调整 state 的写法）。
  const [selected, setSelected] = useState(resolved)
  if (!sameOptions(selected, resolved)) setSelected(resolved)

  const handleInput = (q: string, isTyping: boolean) => {
    const next = isTyping ? q : ''
    setQuery(next)
    if (!onSearch) return
    // 清空查询：取消在途请求并丢弃旧结果（回到初始 options）；输入法组词中不发请求，组词结束再发
    if (next === '') {
      searcherRef.current?.cancel()
      setRemote(null)
      setRemoteLoading(false)
    } else if (isTyping && !composingRef.current) {
      searcherRef.current?.search(next)
    }
  }
  const remember = (opts: readonly Opt[]) => setCache((prev) => new Map([...prev, ...opts.map((o) => [o.value, o] as const)]))
  /** 输入法组词事件：开始 → 暂停远程搜索；结束 → 以最终文本补发一次 */
  const compositionProps = {
    onCompositionStart: () => {
      composingRef.current = true
    },
    onCompositionEnd: (e: { currentTarget: { value: string } }) => {
      composingRef.current = false
      if (onSearch && e.currentTarget.value !== '') searcherRef.current?.search(e.currentTarget.value)
    },
  }
  return { items, selected, query, setQuery, handleInput, compositionProps, remember, busy: remoteLoading || Boolean(props.loading), create }
}

/**
 * 回车永远不隐式提交所在的 <form>（R3.5 R-1）：Base UI 在「弹窗已开、没有高亮项」时会放行回车，浏览器随即提交表单（命名空间会用旧值建出资源）。
 * 挂在外框的冒泡阶段：输入框自己的处理（选中高亮项 / 创建标签）先跑完，再统一拦掉默认动作。组词态回车由 <Form> 的捕获拦截处理，这里无需区分。
 * 只对 INPUT 目标生效：外框里的清除 / 展开 / 移除标签按钮上的回车默认动作（点击）必须保留。
 */
const blockEnterSubmit = (e: KeyboardEvent<HTMLElement>) => {
  if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') e.preventDefault()
}

/**
 * 弹层关闭时按 Esc：antd Select 什么也不做；Base UI 默认会清空输入、把已选值置空并吞掉事件（表单里第一次 Esc 就清空字段，
 * 也关不掉外层弹窗）。拦下 Base UI 自己的处理，保留已选值，事件照常冒泡给外层弹窗。弹层打开时 Esc 仍只关弹层。
 */
const keepValueOnEscape = (e: KeyboardEvent<HTMLInputElement> & { preventBaseUIHandler: () => void }) => {
  if (e.key === 'Escape' && e.currentTarget.getAttribute('aria-expanded') !== 'true') e.preventBaseUIHandler()
}

/**
 * 单选输入框聚焦时全选：输入框里显示的是当前选中项的标签，不全选的话键入会接在标签后面（`grafana` + `kaf` = `grafanakaf`），搜不到东西，得先手动清空（P0f-B3）。
 * 鼠标点击聚焦时，浏览器会在 mouseup 把选区收成光标；那一次 mouseup 拦掉，选区才保留。
 * 标记只在 mousedown 时、输入框尚未聚焦的情况下置上（P0g，P0f Y1）：Tab 或对话框自动聚焦没有 mouseup，标记会留着，吞掉之后第一次放光标的点击。
 * 每次 mousedown 都重置标记，拖出输入框后在别处松开留下的旧标记也不会拦后面的点击。
 */
const selectAllOnFocus = {
  onFocus: (e: FocusEvent<HTMLInputElement>) => {
    e.currentTarget.select()
  },
  onMouseDown: (e: MouseEvent<HTMLInputElement>) => {
    const el = e.currentTarget
    if (document.activeElement === el) delete el.dataset.selectOnMouseUp
    else el.dataset.selectOnMouseUp = ''
  },
  onMouseUp: (e: MouseEvent<HTMLInputElement>) => {
    if (e.currentTarget.dataset.selectOnMouseUp === undefined) return
    delete e.currentTarget.dataset.selectOnMouseUp
    e.preventDefault()
  },
  onBlur: (e: FocusEvent<HTMLInputElement>) => {
    delete e.currentTarget.dataset.selectOnMouseUp
  },
}

/** 多选外框与标签 / 输入框的高度：外框 min-h 随 size，标签与输入框 sm 用 xxs（20px），其余 xs（24px）。 */
const multiSize: Record<ControlSize, { shell: string; inner: string }> = {
  sm: { shell: 'min-h-[var(--cds-h-control--sm)] py-0.5', inner: 'h-[var(--cds-h-control-xxs)]' },
  md: { shell: 'min-h-[var(--cds-h-control)] py-1', inner: 'h-[var(--cds-h-control--xs)]' },
  lg: { shell: 'min-h-[var(--cds-h-control--lg)] py-1', inner: 'h-[var(--cds-h-control--xs)]' },
}

const rootCommon = {
  // 输入后自动高亮第一个匹配项，回车即选中（与 antd showSearch 一致）
  autoHighlight: true,
  itemToStringLabel: (o: Opt) => o.label,
  isItemEqualToValue: (a: Opt, b: Opt) => a.value === b.value,
  filter: null,
} as const

const itemText = (o: Opt, create: Opt | null) => (create && o.value === create.value ? `创建 “${o.label}”` : o.label)

function PopupList({ emptyText = '无匹配项', create, anchor }: { emptyText?: ReactNode; create: Opt | null; anchor?: HTMLElement | null }) {
  return (
    <ComboboxPrimitive.Portal>
      <ComboboxPrimitive.Positioner sideOffset={4} anchor={anchor} className="z-[1050]">
        <ComboboxPrimitive.Popup
          data-slot="combobox-content"
          data-cds-popup=""
          className={cn('max-h-[var(--available-height)] min-w-[var(--anchor-width)] max-w-[min(var(--available-width),max(var(--anchor-width),24rem))] overflow-y-auto p-1', popupSurface, popupMotion)}
        >
          <ComboboxPrimitive.Empty className="px-2 py-1.5 text-footnote text-[var(--cds-text-muted)] empty:hidden">{emptyText}</ComboboxPrimitive.Empty>
          <ComboboxPrimitive.List>
            {(o: Opt) => (
              <ComboboxPrimitive.Item key={o.value} value={o} disabled={o.disabled} data-slot="combobox-item" className={cn(popupItem, 'justify-between', o.description && 'py-1.5')}>
                {o.icon ? <span className="inline-flex shrink-0">{o.icon}</span> : null}
                {o.description || o.trailing ? (
                  <>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate" title={itemText(o, create)}>
                        {itemText(o, create)}
                      </span>
                      {o.description ? (
                        <span className="block truncate text-footnote text-[var(--cds-text-tertiary)]">
                          {o.description}
                        </span>
                      ) : null}
                    </span>
                    {o.trailing ? <span className="inline-flex shrink-0 items-center">{o.trailing}</span> : null}
                  </>
                ) : (
                  <span className="min-w-0 flex-1 truncate" title={itemText(o, create)}>
                    {itemText(o, create)}
                  </span>
                )}
                <ComboboxPrimitive.ItemIndicator className="inline-flex shrink-0 text-[var(--cds-interact)]">
                  <Check className="size-4" />
                </ComboboxPrimitive.ItemIndicator>
              </ComboboxPrimitive.Item>
            )}
          </ComboboxPrimitive.List>
        </ComboboxPrimitive.Popup>
      </ComboboxPrimitive.Positioner>
    </ComboboxPrimitive.Portal>
  )
}

/**
 * 替代 antd Select 的搜索 / 多选 / 远程加载形态（及 AutoComplete）。
 * 边框画在外层：单选为 `[data-slot="input-group"]`，多选为 `[data-slot="combobox-chips"]`；
 * 内层 `input-group-control` / `combobox-chip-input` 不画边框（DESIGN §1.3，没有 combobox-input 这个 slot）。
 * 读 ReadonlyContext（门禁 N5）。
 */
function Combobox(props: ComboboxProps) {
  const readonly = useReadonly()
  const locked = Boolean(props.disabled) || readonly
  const { size = 'md', status, variant, placeholder, allowClear, className, id } = props
  const single = props.multiple ? null : props
  const multi = props.multiple ? props : null
  // 受控 / 非受控：value 为 undefined 时由内部状态持有（defaultValue 起步）
  const [innerSingle, setInnerSingle] = useState<V | null>(single?.defaultValue ?? null)
  const [innerMulti, setInnerMulti] = useState<readonly V[]>(multi?.defaultValue ?? [])
  const singleValue = single ? (single.value !== undefined ? single.value : innerSingle) : null
  const multiValue = multi ? (multi.value !== undefined ? multi.value : innerMulti) : []
  const selectedValues: readonly V[] = multi ? multiValue : singleValue != null ? [singleValue] : []
  const model = useComboboxModel(props, selectedValues)
  // 单选触发器里的图标跟随当前选中项；有图标的选项时输入框文字窄宽省略、图标保留（对齐 ui/select 的 icon 槽）
  const hasIcons = model.items.some((o) => o.icon) || (props.options ?? []).some((o) => o.icon)
  const selectedIcon = singleValue != null ? (model.items.find((o) => o.value === singleValue) ?? props.options?.find((o) => o.value === singleValue))?.icon : undefined
  // 多选的弹层锚在 chips 外框上（宽度与字段一致），不锚在里面那个很窄的 <input> 上（AI-1E S4）
  const [chipsEl, setChipsEl] = useState<HTMLElement | null>(null)
  // allowCreate 回车模式：用户是否用方向键 / 鼠标挑过高亮项（autoHighlight 自动高亮的 reason 是 'none'，不算）。输入新文字或创建后清零
  const navigatedRef = useRef(false)
  const ariaProps = {
    'aria-label': props['aria-label'],
    'aria-labelledby': props['aria-labelledby'],
    'aria-describedby': props['aria-describedby'],
    'aria-invalid': props['aria-invalid'] ?? (status === 'error' ? (true as const) : undefined),
  }
  // 外框的 aria-invalid 与输入框同源：FormField 的 controlProps 只带 aria-invalid、不带 status，global.css 的红环只认外框
  const attrs = { ...controlAttrs(status, variant), 'aria-invalid': ariaProps['aria-invalid'], 'data-disabled': locked ? '' : undefined, 'data-cds-composite-input': '' }

  const trigger = (
    <>
      {model.busy ? <Loader2 className="size-4 shrink-0 animate-spin text-[var(--cds-text-tertiary)] motion-reduce:animate-none" aria-label="加载中" /> : null}
      {allowClear && selectedValues.length > 0 && !locked ? (
        <ComboboxPrimitive.Clear
          data-slot="combobox-clear"
          aria-label="清除"
          className="inline-flex size-4 shrink-0 items-center justify-center rounded-full text-[var(--cds-text-tertiary)] transition-[color,scale] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:text-foreground active:scale-90"
        >
          <X className="size-3" />
        </ComboboxPrimitive.Clear>
      ) : null}
      <ComboboxPrimitive.Trigger
        data-slot="combobox-trigger"
        aria-label="展开"
        className="group/trigger inline-flex shrink-0 text-[var(--cds-text-tertiary)] transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:text-foreground"
      >
        <ChevronDown className="size-4 transition-[rotate] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none group-data-[popup-open]/trigger:rotate-180" />
      </ComboboxPrimitive.Trigger>
    </>
  )

  if (multi) {
    const max = multi.maxTagCount
    const shown = max !== undefined ? model.selected.slice(0, max) : model.selected
    const rest = model.selected.length - shown.length
    const separators = multi.allowCreate ? (multi.tokenSeparators ?? []) : []

    /** 把新标签并入已选值（去重），清空输入 */
    const addTokens = (tokens: string[]) => {
      const fresh = tokens.filter((t) => !selectedValues.includes(t))
      model.setQuery('')
      navigatedRef.current = false
      if (fresh.length === 0) return
      model.remember(fresh.map((t) => ({ value: t, label: t })))
      const nextValues = [...selectedValues, ...fresh]
      if (multi.value === undefined) setInnerMulti(nextValues)
      multi.onValueChange?.(nextValues)
    }

    return (
      <ComboboxPrimitive.Root<Opt, true>
        multiple
        items={model.items}
        filteredItems={model.items}
        value={model.selected}
        onValueChange={(next) => {
          model.remember(next)
          const nextValues = next.map((o) => o.value)
          if (multi.value === undefined) setInnerMulti(nextValues)
          multi.onValueChange?.(nextValues)
        }}
        inputValue={model.query}
        onItemHighlighted={(_, d) => {
          if (d.reason !== 'none') navigatedRef.current = true
        }}
        onInputValueChange={(q, d) => {
          const typing = d.reason === 'input-change'
          if (typing) navigatedRef.current = false
          // 输入或粘贴了分隔符：按 tokenSeparators 拆成标签（组词中途不会含分隔符，不会提前拆）
          if (typing && separators.some((s) => q.includes(s))) {
            const tokens = splitTokens(q, separators)
            // 末尾若不是分隔符，最后一段仍在输入中，保留在输入框里
            const endsWithSep = separators.some((s) => q.endsWith(s))
            const pending = endsWithSep ? '' : (tokens.pop() ?? '')
            addTokens(tokens)
            model.setQuery(pending)
            return
          }
          model.handleInput(q, typing)
        }}
        disabled={locked}
        {...rootCommon}
      >
        <ComboboxPrimitive.Chips
          ref={setChipsEl}
          data-slot="combobox-chips"
          onKeyDown={blockEnterSubmit}
          {...attrs}
          className={cn(compositeShell, 'h-auto flex-wrap', multiSize[size].shell, className)}
        >
          {shown.map((o) => (
            <ComboboxPrimitive.Chip
              key={o.value}
              data-slot="combobox-chip"
              aria-label={o.label}
              className={cn(
                'inline-flex items-center gap-1 rounded-cds-sm bg-[var(--cds-fill-secondary)] pl-2 pr-1 text-footnote animate-[cds-chip-in_var(--cds-dur-base)_var(--cds-ease-enter)_both] motion-reduce:animate-none',
                multiSize[size].inner,
              )}
            >
              <span className="max-w-[12em] truncate" title={o.label}>{o.label}</span>
              <ComboboxPrimitive.ChipRemove
                data-slot="combobox-chip-remove"
                aria-label={`移除 ${o.label}`}
                className="inline-flex size-4 items-center justify-center rounded-full text-[var(--cds-text-tertiary)] transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:text-foreground"
              >
                <X className="size-3" />
              </ComboboxPrimitive.ChipRemove>
            </ComboboxPrimitive.Chip>
          ))}
          {rest > 0 ? <span className="text-footnote text-[var(--cds-text-tertiary)]">+{rest}</span> : null}
          <ComboboxPrimitive.Input
            id={id}
            data-slot="combobox-chip-input"
            {...ariaProps}
            {...model.compositionProps}
            placeholder={selectedValues.length === 0 ? placeholder : undefined}
            onKeyDown={(e) => {
              keepValueOnEscape(e)
              // 回车创建标签：中文输入法组词态（isComposing / keyCode 229）的回车是选词确认，不得创建
              if (e.key !== 'Enter' || e.nativeEvent.isComposing || e.keyCode === 229) return
              // 两种回车模式（antd tags 与普通多选的差别）：
              // allowCreate：没用方向键 / 鼠标挑过选项（navigatedRef 为假）就按回车，提交输入的原文（`regis` 不会选中 `registry-aliyun`）；
              //   输入与某选项的 value / label 完全相同时取该选项的 value。方向键挑过选项后回车仍选高亮项。
              // 非 allowCreate：不拦，autoHighlight 已高亮第一个匹配项，回车选它。
              const typed = model.query.trim()
              if (multi.allowCreate && typed !== '' && !navigatedRef.current) {
                e.preventDefault()
                const exact = model.items.find((o) => o.value === typed || o.label === typed)
                // 已在这里处理；autoHighlight 会让第一项成为高亮项，不拦下的话 Base UI 会再选一次，onValueChange 连发两次（AI-1E Y2）
                e.preventBaseUIHandler()
                // 完全匹配的是禁用项：什么也不加（也不当成新标签创建，否则同名值绕过了 disabled），输入留着（P0f-B1）
                if (exact?.disabled) return
                addTokens([String(exact?.value ?? typed)])
              }
            }}
            className={cn('min-w-16 flex-1 bg-transparent text-body outline-none placeholder:text-[var(--cds-text-muted)]', multiSize[size].inner)}
          />
          {trigger}
        </ComboboxPrimitive.Chips>
        <PopupList emptyText={props.emptyText} create={model.create} anchor={chipsEl} />
      </ComboboxPrimitive.Root>
    )
  }

  return (
    <ComboboxPrimitive.Root<Opt>
      items={model.items}
      filteredItems={model.items}
      value={model.selected[0] ?? null}
      onValueChange={(o) => {
        if (o) model.remember([o])
        if (single && single.value === undefined) setInnerSingle(o?.value ?? null)
        single?.onValueChange?.(o?.value ?? null)
      }}
      onInputValueChange={(q, d) => model.handleInput(q, d.reason === 'input-change')}
      disabled={locked}
      {...rootCommon}
    >
      <ComboboxPrimitive.InputGroup data-slot="input-group" onKeyDown={blockEnterSubmit} {...attrs} className={cn(compositeShell, controlHeight[size], className)}>
        {selectedIcon ? (
          <span data-slot="combobox-icon" className="inline-flex shrink-0">
            {selectedIcon}
          </span>
        ) : null}
        <ComboboxPrimitive.Input
          id={id}
          data-slot="input-group-control"
          {...ariaProps}
          {...model.compositionProps}
          placeholder={placeholder}
          onKeyDown={keepValueOnEscape}
          {...selectAllOnFocus}
          className={cn('h-full min-w-0 flex-1 bg-transparent text-body outline-none placeholder:text-[var(--cds-text-muted)]', hasIcons && 'text-ellipsis')}
        />
        {trigger}
      </ComboboxPrimitive.InputGroup>
      <PopupList emptyText={props.emptyText} create={model.create} />
    </ComboboxPrimitive.Root>
  )
}

export { Combobox }
