// 6.2 W3C Roving TabIndex 二维键盘焦点漫游 (useClaudeRovingFocus) —— Open Claude UI (CDS 2.0)
// 支持 ArrowUp/Down/Left/Right、Home/End、Enter 激活当前项、Escape 收起分栏、Tab 立即跳出漫游组防止键盘陷阱；
// 仅当前激活项 tabIndex={0}，其余为 -1。
import { useCallback, useEffect, useRef, useState } from 'react'
import type React from 'react'

export interface UseClaudeRovingFocusOptions {
  orientation?: 'vertical' | 'horizontal' | 'both'
  cols?: number
  loop?: boolean
  initialIndex?: number
  onSelect?: (index: number) => void
  onEscape?: () => void
  onActiveChange?: (index: number) => void
}

export interface RovingItemProps {
  tabIndex: number
  'data-roving-active': 'true' | 'false'
  onKeyDown: (e: React.KeyboardEvent<HTMLElement>) => void
  onFocus: () => void
  ref: (el: HTMLElement | null) => void
}

export interface UseClaudeRovingFocusResult {
  activeIndex: number
  setActiveIndex: (index: number) => void
  focusItem: (index: number) => void
  getItemProps: (index: number) => RovingItemProps
  handleContainerKeyDown: (e: React.KeyboardEvent<HTMLElement>) => void
}

export function useClaudeRovingFocus(
  itemCount: number,
  options?: UseClaudeRovingFocusOptions,
): UseClaudeRovingFocusResult {
  const orientation = options?.orientation ?? 'vertical'
  const cols = Math.max(1, options?.cols ?? 1)
  const loop = options?.loop ?? true
  const onSelect = options?.onSelect
  const onEscape = options?.onEscape
  const onActiveChange = options?.onActiveChange

  const [activeIndex, setActiveIndexState] = useState<number>(() =>
    Math.max(0, Math.min(Math.max(0, itemCount - 1), options?.initialIndex ?? 0)),
  )
  const itemRefs = useRef<Array<HTMLElement | null>>([])

  useEffect(() => {
    if (itemCount > 0 && activeIndex >= itemCount) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setActiveIndexState(itemCount - 1)
    }
  }, [itemCount, activeIndex])

  const focusItem = useCallback(
    (index: number) => {
      if (itemCount <= 0) return
      const next = loop
        ? ((index % itemCount) + itemCount) % itemCount
        : Math.max(0, Math.min(itemCount - 1, index))
      setActiveIndexState(next)
      onActiveChange?.(next)
      const target = itemRefs.current[next]
      if (target && typeof target.focus === 'function') {
        target.focus({ preventScroll: false })
      }
    },
    [itemCount, loop, onActiveChange],
  )

  const handleKeyDownAt = useCallback(
    (index: number, e: React.KeyboardEvent<HTMLElement>) => {
      if (itemCount <= 0) return
      // Tab 键绝不拦截，立即跳出漫游组防止键盘陷阱
      if (e.key === 'Tab') return

      if (e.key === 'Escape') {
        if (onEscape) {
          e.preventDefault()
          e.stopPropagation()
          onEscape()
        }
        return
      }

      if (e.key === 'Enter' || e.key === ' ') {
        if (onSelect && e.key === 'Enter') {
          e.preventDefault()
          onSelect(index)
        }
        return
      }

      if (e.key === 'Home') {
        e.preventDefault()
        focusItem(0)
        return
      }
      if (e.key === 'End') {
        e.preventDefault()
        focusItem(itemCount - 1)
        return
      }

      const allowVert = orientation === 'vertical' || orientation === 'both'
      const allowHoriz = orientation === 'horizontal' || orientation === 'both'

      if (e.key === 'ArrowDown' && allowVert) {
        e.preventDefault()
        focusItem(index + (orientation === 'both' ? cols : 1))
      } else if (e.key === 'ArrowUp' && allowVert) {
        e.preventDefault()
        focusItem(index - (orientation === 'both' ? cols : 1))
      } else if (e.key === 'ArrowRight' && allowHoriz) {
        e.preventDefault()
        focusItem(index + 1)
      } else if (e.key === 'ArrowLeft' && allowHoriz) {
        e.preventDefault()
        focusItem(index - 1)
      }
    },
    [itemCount, orientation, cols, onEscape, onSelect, focusItem],
  )

  const handleContainerKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLElement>) => {
      handleKeyDownAt(activeIndex, e)
    },
    [activeIndex, handleKeyDownAt],
  )

  const getItemProps = useCallback(
    (index: number): RovingItemProps => {
      const isActive = index === activeIndex
      return {
        tabIndex: isActive ? 0 : -1,
        'data-roving-active': isActive ? 'true' : 'false',
        onKeyDown: (e) => handleKeyDownAt(index, e),
        onFocus: () => {
          if (activeIndex !== index) {
            setActiveIndexState(index)
            onActiveChange?.(index)
          }
        },
        ref: (el: HTMLElement | null) => {
          itemRefs.current[index] = el
        },
      }
    },
    [activeIndex, handleKeyDownAt, onActiveChange],
  )

  return {
    activeIndex,
    setActiveIndex: setActiveIndexState,
    focusItem,
    getItemProps,
    handleContainerKeyDown,
  }
}
