// 6.1 150ms 冷却防抢夺视口图钉 Hook (useClaudeScrollPinning) —— Open Claude UI (CDS 2.0)
// 监听 wheel、touchmove、keydown (ArrowUp/PageUp/Home) 与非程序触发的向上 scroll，
// 记录 lastUserInputAt = performance.now() 并解除图钉；
// 流式新内容到达调用 onItemAppended(deltaCount) 时，仅当 isPinned && performance.now() - lastUserInputAt > cooldownMs
// 才执行 scrollTo({ top: scrollHeight, behavior: 'auto' })，否则累加 unreadCount 供底部「回到最新 ↓」胶囊展示。
import { useCallback, useEffect, useRef, useState } from 'react'
import type React from 'react'

export interface UseClaudeScrollPinningOptions {
  threshold?: number
  cooldownMs?: number
  listenForKeys?: boolean
}

export interface UseClaudeScrollPinningResult<T extends HTMLElement = HTMLDivElement> {
  containerRef: React.RefObject<T | null>
  isPinned: boolean
  unreadCount: number
  scrollToBottom: (smooth?: boolean) => void
  onItemAppended: (deltaCount?: number) => void
  containerProps: {
    ref: React.RefObject<T | null>
    onScroll: () => void
    onWheel: (e: React.WheelEvent<T>) => void
    onTouchMove: () => void
  }
}

export function useClaudeScrollPinning<T extends HTMLElement = HTMLDivElement>(
  options?: UseClaudeScrollPinningOptions,
): UseClaudeScrollPinningResult<T> {
  const threshold = options?.threshold ?? 40
  const cooldownMs = options?.cooldownMs ?? 150
  const listenForKeys = options?.listenForKeys ?? true

  const containerRef = useRef<T | null>(null)
  const [isPinned, setIsPinned] = useState(true)
  const [unreadCount, setUnreadCount] = useState(0)

  const pinnedRef = useRef(true)
  const lastUserInputAtRef = useRef(0)
  const programmaticScrollRef = useRef(false)
  const lastScrollTopRef = useRef(0)

  const updatePinnedState = useCallback((next: boolean) => {
    pinnedRef.current = next
    setIsPinned(next)
    if (next) {
      setUnreadCount(0)
    }
  }, [])

  const scrollToBottom = useCallback(
    (smooth = false) => {
      const el = containerRef.current
      if (!el) return
      programmaticScrollRef.current = true
      updatePinnedState(true)
      el.scrollTo({
        top: el.scrollHeight,
        behavior: smooth ? 'smooth' : 'auto',
      })
      window.setTimeout(() => {
        programmaticScrollRef.current = false
        if (containerRef.current) {
          lastScrollTopRef.current = containerRef.current.scrollTop
        }
      }, 60)
    },
    [updatePinnedState],
  )

  const onScroll = useCallback(() => {
    const el = containerRef.current
    if (!el) return
    const { scrollTop, scrollHeight, clientHeight } = el
    const distanceFromBottom = scrollHeight - scrollTop - clientHeight

    if (!programmaticScrollRef.current && scrollTop < lastScrollTopRef.current - 2) {
      lastUserInputAtRef.current = performance.now()
      if (distanceFromBottom > threshold) {
        updatePinnedState(false)
      }
    } else if (distanceFromBottom <= threshold) {
      updatePinnedState(true)
    }
    // 其余情况（非上滚且离底较远）不解除图钉：贴底状态下用户无法再往下滚，这类事件只会来自
    // 内容增长后迟到的程序滚动事件（后台标签页 rAF 节流时常晚于 programmatic 标记的复位）
    lastScrollTopRef.current = scrollTop
  }, [threshold, updatePinnedState])

  const onWheel = useCallback(
    (e: React.WheelEvent<T>) => {
      lastUserInputAtRef.current = performance.now()
      if (e.deltaY < 0) {
        updatePinnedState(false)
      }
    },
    [updatePinnedState],
  )

  const onTouchMove = useCallback(() => {
    lastUserInputAtRef.current = performance.now()
  }, [])

  useEffect(() => {
    if (!listenForKeys) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'ArrowUp' || e.key === 'PageUp' || e.key === 'Home') {
        const el = containerRef.current
        if (el && (el === document.activeElement || el.contains(document.activeElement))) {
          lastUserInputAtRef.current = performance.now()
          updatePinnedState(false)
        }
      }
    }
    window.addEventListener('keydown', onKeyDown, { passive: true })
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [listenForKeys, updatePinnedState])

  const onItemAppended = useCallback(
    (deltaCount = 1) => {
      const el = containerRef.current
      if (!el) return
      const now = performance.now()
      if (pinnedRef.current && now - lastUserInputAtRef.current > cooldownMs) {
        programmaticScrollRef.current = true
        el.scrollTo({ top: el.scrollHeight, behavior: 'auto' })
        lastScrollTopRef.current = el.scrollTop
        window.setTimeout(() => {
          programmaticScrollRef.current = false
        }, 32)
      } else if (!pinnedRef.current && deltaCount > 0) {
        setUnreadCount((c) => c + Math.max(1, deltaCount))
      }
    },
    [cooldownMs],
  )

  return {
    containerRef,
    isPinned,
    unreadCount,
    scrollToBottom,
    onItemAppended,
    containerProps: {
      ref: containerRef,
      onScroll,
      onWheel,
      onTouchMove,
    },
  }
}
