import { useCallback, useLayoutEffect, useRef, type KeyboardEvent, type Ref, type TextareaHTMLAttributes } from 'react'

import { cn } from '@/lib/cn'
import { controlAttrs, controlSurface, controlText, type ControlStatus, type ControlVariant } from './control-styles'
import { useReadonly } from './readonly-context'

export interface TextareaProps extends TextareaHTMLAttributes<HTMLTextAreaElement> {
  status?: ControlStatus
  variant?: ControlVariant
  /** antd autoSize：随内容增高，行数限制在 [minRows, maxRows] */
  autoSize?: boolean | { minRows?: number; maxRows?: number }
  onPressEnter?: (e: KeyboardEvent<HTMLTextAreaElement>) => void
  /** 调用方拿 textarea 元素（React 19 的 ref 是普通 prop）；与内部 autoSize 用的 ref 合并，不互相覆盖 */
  ref?: Ref<HTMLTextAreaElement>
}

/** 替代 antd Input.TextArea。data-slot="textarea"
      data-cds-bare-input=""；读 ReadonlyContext；Enter 回调含 IME 拦截。 */
function Textarea({ className, status, variant, disabled, autoSize, rows = 3, value, onPressEnter, onKeyDown, onInput, style, ref: outerRef, ...props }: TextareaProps) {
  const readonly = useReadonly()
  const ref = useRef<HTMLTextAreaElement | null>(null)
  const setRef = useCallback(
    (el: HTMLTextAreaElement | null) => {
      ref.current = el
      if (typeof outerRef === 'function') outerRef(el)
      else if (outerRef) outerRef.current = el
    },
    [outerRef],
  )
  const minRows = typeof autoSize === 'object' ? (autoSize.minRows ?? 1) : rows
  const maxRows = typeof autoSize === 'object' ? autoSize.maxRows : undefined

  // 高度随内容变化属于布局读写，必须在绘制前同步完成，避免闪动；这是 autoSize 的固有需求。
  const auto = Boolean(autoSize)
  const fit = (el: HTMLTextAreaElement) => {
    const line = parseFloat(getComputedStyle(el).lineHeight) || 20
    el.style.height = 'auto'
    const max = maxRows ? line * maxRows + 12 : Infinity
    el.style.height = `${Math.min(el.scrollHeight, max)}px`
    el.style.overflowY = el.scrollHeight > max ? 'auto' : 'hidden'
  }
  // 依赖用布尔 / 数字，避免 autoSize 对象每次渲染换引用而反复执行；非受控输入由下面的 onInput 重算
  useLayoutEffect(() => {
    if (auto && ref.current) fit(ref.current)
    // eslint-disable-next-line react-hooks/exhaustive-deps -- fit 只依赖 maxRows
  }, [auto, value, maxRows])
  // 容器宽度变化（拖动分栏、侧栏开合）会改变折行，需重算高度；rc-textarea 同样靠 ResizeObserver。只看宽度：自己改高度触发的回调不再重算，避免循环。
  useLayoutEffect(() => {
    const el = ref.current
    if (!auto || !el || typeof ResizeObserver === 'undefined') return
    let lastWidth: number | undefined
    let raf = 0
    const ro = new ResizeObserver((entries) => {
      const width = entries[entries.length - 1]?.contentRect.width
      if (width === lastWidth) return
      lastWidth = width
      // 在回调里直接改被观察元素的高度，浏览器会报「ResizeObserver loop completed with undelivered notifications」（window error）；挪到下一帧
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(() => fit(el))
    })
    ro.observe(el)
    return () => {
      cancelAnimationFrame(raf)
      ro.disconnect()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- fit 只依赖 maxRows
  }, [auto, maxRows])

  return (
    <textarea
      ref={setRef}
      data-slot="textarea"
      data-cds-bare-input=""
      rows={autoSize ? minRows : rows}
      value={value}
      disabled={disabled || readonly}
      onInput={(e) => {
        if (auto) fit(e.currentTarget)
        onInput?.(e)
      }}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        if (e.key === 'Enter' && onPressEnter && !(e.nativeEvent.isComposing || e.keyCode === 229)) onPressEnter(e)
      }}
      {...controlAttrs(status, variant)}
      className={cn('block w-full min-w-0 resize-y py-1.5', controlText, controlSurface, className)}
      style={style}
      {...props}
    />
  )
}

export { Textarea }
