// 4.1 通用双栏弹性分割工作台 (SplitWorkbench) —— Open Claude UI (CDS 2.0)
// - 完整实现 4px 指针移动死区（Math.hypot(dx, dy) < 4 不进入拖拽态）
// - 拖拽中注入 html[data-pane-dragging="true"] 激活全局防吞噬护盾
// - 双击中缝胶囊握把触发 50% / 50% 弹簧居中吸附
// - 右栏宽度 < 18% 或 < 260px 自动吸附收起；拖拽途中按 Escape 立即回滚至拖拽前比例
// - 左侧容器自动附加 .cds-workbench-list（< 680px 时通过 @container 隐藏 .cds-col-optional 次要列）
// - 当窗口总视口 < 1024px 时，右栏自动平滑切换为右侧固定浮层面板，兼顾大屏并排对比与小屏可用性。
import React, { useCallback, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { X } from 'lucide-react'
import { AnimatePresence, motion } from 'motion/react'
import { EASE, fasterExit } from '../../lib/motion'
import { CdsButton } from './CdsButton'

export interface SplitWorkbenchProps {
  leftPane: React.ReactNode
  rightPane: React.ReactNode
  rightOpen: boolean
  onRightOpenChange: (open: boolean) => void
  /** 指定宽度时即使是桌面也采用同一个侧滑抽屉。 */
  drawerWidth?: string
  /** 临时铺满左栏最小宽度以外的空间，不修改用户比例。 */
  rightExpanded?: boolean
  rightTitle?: React.ReactNode
  rightExtra?: React.ReactNode
  storageKey?: string
  defaultRightRatio?: number
  minLeftWidth?: number
  minRightWidth?: number
  collapseThreshold?: number
  fullHeight?: boolean
  /** 右栏内容区内边距（默认 16；当右栏组件自带完整布局与滚动条如 SFTP 面板时可传 0） */
  rightBodyPadding?: number | string
  /** 无缝画布模式（隐藏静态分割线与胶囊握把，右栏与主画布共享 --cds-surface-1 底色，供悬浮卡片式右栏使用） */
  seamless?: boolean
  style?: React.CSSProperties
}

function loadSavedRatio(storageKey: string, defaultRatio: number): number {
  try {
    const raw = Number(localStorage.getItem(storageKey))
    if (Number.isFinite(raw) && raw >= 0.2 && raw <= 0.72) return raw
  } catch {
    // ignore
  }
  return defaultRatio
}

export function SplitWorkbench({
  leftPane,
  rightPane,
  rightOpen,
  onRightOpenChange,
  drawerWidth,
  rightExpanded = false,
  rightTitle,
  rightExtra,
  storageKey = 'kubea_split_workbench_ratio',
  defaultRightRatio = 0.42,
  minLeftWidth = 360,
  minRightWidth = 280,
  collapseThreshold = 0.18,
  fullHeight = false,
  rightBodyPadding = 16,
  seamless = false,
  style,
}: SplitWorkbenchProps): React.JSX.Element {
  const containerRef = useRef<HTMLDivElement | null>(null)
  const drawerRef = useRef<HTMLDivElement | null>(null)
  const [rightRatio, setRightRatio] = useState<number>(() =>
    loadSavedRatio(storageKey, defaultRightRatio),
  )
  const [prevStorageKey, setPrevStorageKey] = useState(storageKey)
  const [dragging, setDragging] = useState(false)
  const [handleHovered, setHandleHovered] = useState(false)
  const [handleFocused, setHandleFocused] = useState(false)
  const [narrow, setNarrow] = useState<boolean>(() =>
    typeof window !== 'undefined' ? window.innerWidth < 1024 : false,
  )

  const isDrawer = narrow || !!drawerWidth
  const drawerOpen = isDrawer && rightOpen

  // 抽屉通过 Portal 挂在 body。隔离背景工作台，但保留同层菜单、确认框的焦点管理。
  useEffect(() => {
    const drawer = drawerRef.current
    const workbench = containerRef.current
    if (!drawerOpen || !drawer || !workbench) return
    const previous = document.activeElement
    const background = workbench.closest<HTMLElement>('#root') ?? workbench
    const wasInert = background.inert
    background.inert = true
    if (!drawer.contains(previous)) drawer.focus({ preventScroll: true })

    const containTab = (event: KeyboardEvent) => {
      if (event.key !== 'Tab' || event.defaultPrevented || !drawer.contains(document.activeElement)) return
      const targets = Array.from(drawer.querySelectorAll<HTMLElement>(
        'button, a[href], input, textarea, select, iframe, [tabindex], [contenteditable="true"]',
      )).filter((el) => el.tabIndex >= 0 && !el.matches(':disabled') &&
        !el.closest('[inert], [hidden]') && el.getClientRects().length > 0)
      const edge = event.shiftKey ? targets[0] : targets.at(-1)
      if (document.activeElement !== edge && document.activeElement !== drawer) return
      event.preventDefault()
      const next = event.shiftKey ? targets.at(-1) : targets[0]
      next?.focus()
    }
    document.addEventListener('keydown', containTab)
    return () => {
      document.removeEventListener('keydown', containTab)
      background.inert = wasInert
      if (previous instanceof HTMLElement && previous.isConnected && previous !== document.body) {
        previous.focus({ preventScroll: true })
      } else {
        // 动态入口可能在展开时卸载，此时回到同一工作台的常驻开关。
        workbench.querySelector<HTMLElement>('[data-split-trigger]')?.focus({ preventScroll: true })
      }
    }
  }, [drawerOpen])

  // storageKey 切换时在渲染期同步加载对应比例（不卸载 leftPane）；
  // 若用户正在拖拽分栏握把则暂缓同步，待拖拽结束后再加载，避免打断当前拖拽。
  if (prevStorageKey !== storageKey && !dragging) {
    setPrevStorageKey(storageKey)
    setRightRatio(loadSavedRatio(storageKey, defaultRightRatio))
  }

  const previousRatioRef = useRef<number>(rightRatio)
  const pointerDownInfoRef = useRef<{
    pointerId: number
    startX: number
    startY: number
    active: boolean
  } | null>(null)

  useEffect(() => {
    if (typeof window === 'undefined') return
    const onResize = () => {
      setNarrow(window.innerWidth < 1024)
    }
    window.addEventListener('resize', onResize, { passive: true })
    return () => window.removeEventListener('resize', onResize)
  }, [])

  const persistRatio = useCallback(
    (r: number, targetKey: string = storageKey) => {
      try {
        localStorage.setItem(targetKey, r.toFixed(4))
      } catch {
        // ignore
      }
    },
    [storageKey],
  )

  const stopDragging = useCallback((restoreRatio?: number) => {
    setDragging(false)
    pointerDownInfoRef.current = null
    document.documentElement.removeAttribute('data-pane-dragging')
    if (restoreRatio !== undefined) {
      setRightRatio(restoreRatio)
    }
  }, [])

  // 切到抽屉时握把会卸载，不能依赖 pointerup 清除全页防拖拽遮罩。
  useEffect(() => {
    if (dragging && (isDrawer || !rightOpen || rightExpanded)) {
      stopDragging(previousRatioRef.current)
    }
  }, [dragging, isDrawer, rightOpen, rightExpanded, stopDragging])

  // 拖拽途中按 Escape 回滚至拖拽前比例。
  useEffect(() => {
    if (!rightOpen) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (dragging) {
          e.preventDefault()
          e.stopPropagation()
          stopDragging(previousRatioRef.current)
        }
      }
    }
    window.addEventListener('keydown', onKeyDown, true)
    return () => window.removeEventListener('keydown', onKeyDown, true)
  }, [dragging, rightOpen, stopDragging])

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return
    e.preventDefault()
    previousRatioRef.current = rightRatio
    pointerDownInfoRef.current = {
      pointerId: e.pointerId,
      startX: e.clientX,
      startY: e.clientY,
      active: false,
    }
    e.currentTarget.setPointerCapture(e.pointerId)
  }

  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const info = pointerDownInfoRef.current
    if (!info || info.pointerId !== e.pointerId) return

    if (!info.active) {
      const dist = Math.hypot(e.clientX - info.startX, e.clientY - info.startY)
      // 4px 指针移动死区
      if (dist < 4) return
      info.active = true
      setDragging(true)
      document.documentElement.setAttribute('data-pane-dragging', 'true')
    }

    const container = containerRef.current
    if (!container) return
    const rect = container.getBoundingClientRect()
    const totalW = rect.width
    if (totalW <= 0) return

    const rawRightW = rect.right - e.clientX
    const rawRightRatio = rawRightW / totalW

    // 右栏占比 < collapseThreshold (18%) 或 < 260px 时自动吸附折叠
    if (rawRightRatio < collapseThreshold || rawRightW < 260) {
      stopDragging(previousRatioRef.current)
      onRightOpenChange(false)
      return
    }

    const maxRightW = Math.max(minRightWidth, totalW - minLeftWidth)
    const clampedRightW = Math.max(minRightWidth, Math.min(maxRightW, rawRightW))
    const nextRatio = Math.max(0.2, Math.min(0.72, clampedRightW / totalW))
    setRightRatio(nextRatio)
  }

  const onPointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    const info = pointerDownInfoRef.current
    if (!info || info.pointerId !== e.pointerId) return
    try {
      e.currentTarget.releasePointerCapture(e.pointerId)
    } catch {
      // ignore
    }
    if (info.active) {
      persistRatio(rightRatio, prevStorageKey)
    }
    stopDragging()
  }

  const onDoubleClick = () => {
    const half = 0.5
    setRightRatio(half)
    persistRatio(half)
  }

  const hasHeader = rightTitle !== undefined || rightExtra !== undefined

  const renderedRightContent = hasHeader ? (
    <div
      data-cds="SplitInspector"
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: '100%',
        minHeight: 0,
        background: 'var(--cds-surface-2)',
        borderRadius: fullHeight || isDrawer ? 0 : 'var(--radius-card)',
        boxShadow: fullHeight || isDrawer ? 'none' : 'var(--cds-panel-shadow)',
        overflow: 'hidden',
      }}
    >
      <div
        style={{
          minHeight: 46,
          padding: '8px 16px',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 10,
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          flexShrink: 0,
        }}
      >
        <div
          style={{
            fontSize: 14,
            fontWeight: 'var(--cds-wght-semibold, 580)',
            color: 'var(--cds-text-primary)',
            minWidth: 0,
            flex: 1,
          }}
        >
          {rightTitle}
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
          {rightExtra}
          <CdsButton ignoreReadonly
            size="xs"
            variant="ghost"
            icon={<X size={12} aria-hidden="true" />}
            aria-label="收起分栏"
            onClick={() => onRightOpenChange(false)}
            title="收起分栏 (Esc)"
          />
        </div>
      </div>
      <div
        className={rightBodyPadding === 0 ? undefined : 'cds-scroll-mask-y'}
        style={{
          flex: 1,
          minHeight: 0,
          overflowY: rightBodyPadding === 0 ? 'hidden' : 'auto',
          display: rightBodyPadding === 0 ? 'flex' : undefined,
          flexDirection: rightBodyPadding === 0 ? 'column' : undefined,
          padding: rightBodyPadding,
        }}
      >
        {rightPane}
      </div>
    </div>
  ) : (
    rightPane
  )

  return (
    <div
      ref={containerRef}
      data-cds="SplitWorkbench"
      style={{
        flex: 1,
        minWidth: 0,
        minHeight: 0,
        height: fullHeight ? '100%' : undefined,
        display: 'flex',
        alignItems: fullHeight ? 'stretch' : 'flex-start',
        position: 'relative',
        overflow: fullHeight ? 'hidden' : 'visible',
        ...style,
      }}
    >
      {/* 左栏：附加 .cds-workbench-list 容器查询 */}
      <div
        className="cds-workbench-list"
        style={{
          flex: 1,
          minWidth: isDrawer ? 0 : minLeftWidth,
          minHeight: 0,
          height: fullHeight ? '100%' : undefined,
          display: 'flex',
          flexDirection: 'column',
          overflow: fullHeight ? 'hidden' : 'visible',
        }}
      >
        {leftPane}
      </div>

      {/* 大屏并排分栏模式 */}
      {!isDrawer && rightOpen && !rightExpanded && (
        <div
          role="separator"
          tabIndex={0}
          aria-orientation="vertical"
          aria-label="调节右侧面板宽度"
          aria-valuenow={Math.round(rightRatio * 100)}
          aria-valuemin={20}
          aria-valuemax={72}
          title="拖拽或按 ←/→ 调节宽度 · 双击 50/50 归位 · Home/End 最值 · Enter 收起 (Esc 取消拖拽)"
          onPointerDown={onPointerDown}
          onPointerMove={onPointerMove}
          onPointerUp={onPointerUp}
          onPointerCancel={onPointerUp}
          onDoubleClick={onDoubleClick}
          onMouseEnter={() => setHandleHovered(true)}
          onMouseLeave={() => setHandleHovered(false)}
          onFocus={() => setHandleFocused(true)}
          onBlur={() => setHandleFocused(false)}
          onKeyDown={(e) => {
            const totalW = containerRef.current?.getBoundingClientRect().width ?? 0
            const maxRatio = totalW > 0 ? Math.min(0.72, Math.max(0.2, (totalW - minLeftWidth) / totalW)) : 0.72
            const minRatio = totalW > 0 ? Math.max(0.2, Math.min(maxRatio, minRightWidth / totalW)) : 0.2
            const clamp = (val: number) => Math.min(maxRatio, Math.max(minRatio, Number(val.toFixed(4))))
            if (e.key === 'ArrowLeft') {
              e.preventDefault()
              const next = clamp(rightRatio + 0.04)
              setRightRatio(next)
              persistRatio(next)
            } else if (e.key === 'ArrowRight') {
              e.preventDefault()
              const next = clamp(rightRatio - 0.04)
              setRightRatio(next)
              persistRatio(next)
            } else if (e.key === 'Home') {
              e.preventDefault()
              const next = clamp(0.72)
              setRightRatio(next)
              persistRatio(next)
            } else if (e.key === 'End') {
              e.preventDefault()
              const next = clamp(0.2)
              setRightRatio(next)
              persistRatio(next)
            } else if (e.key === 'Enter') {
              e.preventDefault()
              onRightOpenChange(false)
            }
          }}
          style={{
            position: 'relative',
            width: fullHeight ? 9 : 14,
            marginInline: fullHeight ? -4 : 2,
            alignSelf: 'stretch',
            zIndex: 20,
            cursor: 'col-resize',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            flexShrink: 0,
            userSelect: 'none',
            outline: 'none',
          }}
        >
          <div
            style={{
              width: dragging || handleHovered || handleFocused ? 2 : 'var(--cds-ring-hairline, 1px)',
              height: '100%',
              background:
                dragging || handleHovered || handleFocused
                  ? 'var(--cds-interact)'
                  : seamless
                    ? 'transparent'
                    : 'var(--cds-border)',
              opacity: dragging ? 1 : handleHovered || handleFocused ? 0.85 : 1,
              transition:
                'background-color var(--cds-dur-snap) var(--cds-ease-swift), width var(--cds-dur-fast) var(--cds-ease-swift), opacity var(--cds-dur-snap) var(--cds-ease-swift)',
            }}
          />
          <div
            style={{
              position: 'absolute',
              width: 4,
              height: 28,
              borderRadius: 99,
              background:
                dragging || handleHovered || handleFocused ? 'var(--cds-interact)' : 'var(--cds-border-strong)',
              opacity: dragging || handleHovered || handleFocused ? 1 : seamless ? 0 : 0.55,
              transform: dragging ? 'scaleY(1.25)' : handleHovered || handleFocused ? 'scaleY(1.12)' : 'scaleY(1)',
              boxShadow:
                dragging || handleFocused
                  ? '0 0 0 2px color-mix(in srgb, var(--cds-interact) 24%, transparent)'
                  : undefined,
              transition:
                'background-color var(--cds-dur-snap) var(--cds-ease-swift), opacity var(--cds-dur-snap) var(--cds-ease-swift), transform var(--cds-dur-snap) var(--cds-ease-swift), box-shadow var(--cds-dur-snap) var(--cds-ease-swift)',
            }}
          />
        </div>
      )}

      {!isDrawer && (
        <div
          data-cds="SplitInspector"
          style={{
            position: fullHeight ? 'relative' : 'sticky',
            top: fullHeight ? undefined : 16,
            flexShrink: 0,
            width: !rightOpen ? 0 : rightExpanded ? `calc(100% - ${minLeftWidth}px)` : `${(rightRatio * 100).toFixed(2)}%`,
            minWidth: rightOpen ? minRightWidth : 0,
            maxWidth: rightOpen ? `calc(100% - ${minLeftWidth}px)` : 0,
            height: fullHeight ? '100%' : rightOpen ? 'calc(100vh - 96px)' : 0,
            background: seamless || fullHeight ? 'var(--cds-surface-1)' : 'transparent',
            display: 'flex',
            flexDirection: 'column',
            overflow: 'hidden',
            opacity: rightOpen ? 1 : 0,
            pointerEvents: rightOpen ? undefined : 'none',
            transition: dragging
              ? 'none'
              : 'width var(--cds-dur-base) var(--cds-ease-expand), min-width var(--cds-dur-base) var(--cds-ease-expand), max-width var(--cds-dur-base) var(--cds-ease-expand), opacity var(--cds-dur-snap) var(--cds-ease-swift)',
          }}
        >
          {dragging && (
            <div
              aria-hidden="true"
              style={{
                position: 'absolute',
                inset: 0,
                zIndex: 30,
                background: 'transparent',
              }}
            />
          )}
          {rightOpen && renderedRightContent}
        </div>
      )}

      {/* 回到停靠态时立即销毁旧抽屉，防止快速跨断点时复用已失去内容的退场容器。 */}
      {typeof document !== 'undefined' && (isDrawer || !rightOpen) &&
        createPortal(
          <AnimatePresence>
            {isDrawer && rightOpen ? (
              <motion.div
                key="split-compact-overlay"
                className="backdrop-blur-[3px]"
                initial={{ opacity: 0 }}
                animate={{ opacity: 1, transition: { duration: 0.3, ease: EASE } }}
                exit={{ opacity: 0, transition: { duration: fasterExit(0.3), ease: EASE } }}
                onMouseDown={(e) => {
                  if (e.target === e.currentTarget) onRightOpenChange(false)
                }}
                style={{
                  position: 'fixed',
                  inset: 0,
                  // 与 ui/dialog.tsx、ui/sheet.tsx 同层（1000）：后打开者在上。必须不高于弹窗，否则窗口 < 1024px 时
                  // 右栏里 cdsConfirm() 的确认弹窗会被它盖住、按钮点不到（R3b 审查 B-1；tests/overlayLayersContract.test.ts 钉住）
                  zIndex: 1000,
                  background: 'color-mix(in srgb, var(--cds-overlay) 50%, transparent)',
                  display: 'flex',
                  justifyContent: 'flex-end',
                }}
              >
                <motion.div
                  ref={drawerRef}
                  tabIndex={-1}
                  role="dialog"
                  aria-modal="true"
                  aria-label="详情分栏"
                  data-cds="SplitInspector"
                  initial={{ x: '100%', opacity: 0 }}
                  animate={{ x: 0, opacity: 1, transition: { duration: 0.3, ease: EASE } }}
                  exit={{ x: '100%', opacity: 0, transition: { duration: fasterExit(0.3), ease: EASE } }}
                  style={{
                    width: drawerWidth ?? (seamless ? 'min(360px, 90vw)' : 'min(560px, 92vw)'),
                    height: '100%',
                    background: seamless ? 'var(--cds-surface-1)' : 'var(--cds-surface-2)',
                    borderLeft: 'var(--cds-ring-hairline) solid var(--cds-border)',
                    boxShadow: 'var(--cds-panel-shadow)',
                    display: 'flex',
                    flexDirection: 'column',
                    overflow: 'hidden',
                  }}
                >
                  {renderedRightContent}
                </motion.div>
              </motion.div>
            ) : null}
          </AnimatePresence>,
          document.body,
        )}
    </div>
  )
}
