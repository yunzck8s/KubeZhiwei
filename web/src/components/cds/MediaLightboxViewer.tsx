// 5.2 光标锚点仿射 Pan/Zoom 画廊与 View Transitions (MediaLightboxViewer) —— Precision Atelier (CDS 4.0)
// 仿射方程：c = targetScale / current.scale, idealTx = offsetX - (offsetX - current.idealTx) * c, tx = clamp(idealTx, maxTx)
// 支持滚轮指数平滑缩放 Math.exp(-e.deltaY * 0.01)、scale <= 1.05 自动吸附 1.0、双击光标锚点切换、
// 4px 手部微抖拖拽死区、多图 75vw 跑道视口与前后 2 帧虚拟预加载，以及 startViewTransition 平滑形变。
import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { createPortal } from 'react-dom'
import { AnimatePresence, motion } from 'motion/react'
import { createLightboxBlobCache } from '../../lib/lightboxBlobCache'
import { SPRING_GENTLE } from '../../lib/motion'
import { CdsButton } from './CdsButton'
import { LensZoom } from '../motion/LensZoom'

export interface MediaLightboxItem {
  src?: string
  loadSrc?: () => Promise<string>
  alt?: string
  title?: string
}

export interface MediaLightboxViewerProps {
  open: boolean
  items: MediaLightboxItem[]
  initialIndex?: number
  maxScale?: number
  onClose: () => void
}

interface TransformState {
  scale: number
  tx: number
  ty: number
  idealTx: number
  idealTy: number
}

const INITIAL_TRANSFORM: TransformState = {
  scale: 1,
  tx: 0,
  ty: 0,
  idealTx: 0,
  idealTy: 0,
}

function clampSym(val: number, maxAbs: number): number {
  if (maxAbs <= 0) return 0
  return Math.max(-maxAbs, Math.min(maxAbs, val))
}

function runWithViewTransition(fn: () => void): void {
  if (typeof document !== 'undefined' && 'startViewTransition' in document) {
    const startVt = document.startViewTransition
    if (typeof startVt === 'function') {
      try {
        startVt.call(document, fn)
        return
      } catch {
        // fallback
      }
    }
  }
  fn()
}

export function MediaLightboxViewer({
  open,
  items,
  initialIndex = 0,
  maxScale = 4,
  onClose,
}: MediaLightboxViewerProps): React.JSX.Element {
  const [currentIndex, setCurrentIndex] = useState(initialIndex)
  const [tf, setTf] = useState<TransformState>(INITIAL_TRANSFORM)
  const [isDragging, setIsDragging] = useState(false)
  const [lensEnabled, setLensEnabled] = useState(false)
  const stageRef = useRef<HTMLDivElement | null>(null)
  const dragRef = useRef<{
    pointerId: number
    startX: number
    startY: number
    originTx: number
    originTy: number
    dragging: boolean
  } | null>(null)

  const syncKey = `${open}|${initialIndex}|${items.length}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)
  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    if (open) {
      setCurrentIndex(Math.max(0, Math.min(items.length - 1, initialIndex)))
      setTf(INITIAL_TRANSFORM)
      setIsDragging(false)
    }
  }

  const cache = useMemo(() => (open ? createLightboxBlobCache(items) : null), [open, items])

  useEffect(() => {
    if (!cache) return
    cache.activate()
    return () => {
      cache.dispose()
    }
  }, [cache])

  useEffect(() => {
    if (!cache || !open) return
    void cache.syncWindow(currentIndex)
  }, [cache, open, currentIndex])

  const subscribeCache = useCallback(
    (listener: () => void) => (cache ? cache.subscribe(listener) : () => {}),
    [cache],
  )
  const getCacheSnapshot = useCallback(() => (cache ? cache.getVersion() : 0), [cache])
  useSyncExternalStore(subscribeCache, getCacheSnapshot, getCacheSnapshot)
  const applyZoomAtOffset = useCallback(
    (nextScaleRaw: number, offsetX: number, offsetY: number) => {
      setTf((current) => {
        const clamped = Math.max(1, Math.min(maxScale, nextScaleRaw))
        const targetScale = clamped <= 1.05 ? 1 : clamped
        if (targetScale === 1) {
          return INITIAL_TRANSFORM
        }
        const c = targetScale / current.scale
        const idealTx = offsetX - (offsetX - current.idealTx) * c
        const idealTy = offsetY - (offsetY - current.idealTy) * c

        const rect = stageRef.current?.getBoundingClientRect()
        const maxTx = rect ? ((rect.width * (targetScale - 1)) / 2) * 1.15 : 800
        const maxTy = rect ? ((rect.height * (targetScale - 1)) / 2) * 1.15 : 600

        return {
          scale: targetScale,
          idealTx,
          idealTy,
          tx: clampSym(idealTx, maxTx),
          ty: clampSym(idealTy, maxTy),
        }
      })
    },
    [maxScale],
  )

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        runWithViewTransition(onClose)
      } else if (e.key === 'ArrowLeft' && items.length > 1) {
        setTf(INITIAL_TRANSFORM)
        setCurrentIndex((i) => Math.max(0, i - 1))
      } else if (e.key === 'ArrowRight' && items.length > 1) {
        setTf(INITIAL_TRANSFORM)
        setCurrentIndex((i) => Math.min(items.length - 1, i + 1))
      } else if (e.key === '+' || e.key === '=') {
        applyZoomAtOffset(tf.scale * 1.25, 0, 0)
      } else if (e.key === '-') {
        applyZoomAtOffset(tf.scale / 1.25, 0, 0)
      } else if (e.key === '0') {
        setTf(INITIAL_TRANSFORM)
      }
    }
    window.addEventListener('keydown', onKeyDown, true)
    return () => window.removeEventListener('keydown', onKeyDown, true)
  }, [open, items.length, onClose, applyZoomAtOffset, tf.scale])

  const handleWheel = useCallback(
    (e: React.WheelEvent<HTMLDivElement>) => {
      e.preventDefault()
      const rect = e.currentTarget.getBoundingClientRect()
      const offsetX = e.clientX - (rect.left + rect.width / 2)
      const offsetY = e.clientY - (rect.top + rect.height / 2)
      const factor = Math.exp(-e.deltaY * 0.01)
      applyZoomAtOffset(tf.scale * factor, offsetX, offsetY)
    },
    [applyZoomAtOffset, tf.scale],
  )

  const handleDoubleClick = useCallback(
    (e: React.MouseEvent<HTMLDivElement>) => {
      e.stopPropagation()
      const rect = e.currentTarget.getBoundingClientRect()
      const offsetX = e.clientX - (rect.left + rect.width / 2)
      const offsetY = e.clientY - (rect.top + rect.height / 2)
      const next = tf.scale > 1.05 ? 1 : Math.min(2.5, maxScale)
      applyZoomAtOffset(next, offsetX, offsetY)
    },
    [applyZoomAtOffset, maxScale, tf.scale],
  )

  const handlePointerDown = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      if (tf.scale <= 1) return
      e.currentTarget.setPointerCapture(e.pointerId)
      dragRef.current = {
        pointerId: e.pointerId,
        startX: e.clientX,
        startY: e.clientY,
        originTx: tf.tx,
        originTy: tf.ty,
        dragging: false,
      }
    },
    [tf.scale, tf.tx, tf.ty],
  )

  const handlePointerMove = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    const dx = e.clientX - d.startX
    const dy = e.clientY - d.startY
    // 4px 手部微抖死区
    if (!d.dragging && Math.hypot(dx, dy) < 4) return
    if (!d.dragging) {
      d.dragging = true
      setIsDragging(true)
    }
    setTf((cur) => {
      const rect = stageRef.current?.getBoundingClientRect()
      const maxTx = rect ? ((rect.width * (cur.scale - 1)) / 2) * 1.15 : 800
      const maxTy = rect ? ((rect.height * (cur.scale - 1)) / 2) * 1.15 : 600
      const nextTx = clampSym(d.originTx + dx, maxTx)
      const nextTy = clampSym(d.originTy + dy, maxTy)
      return {
        ...cur,
        tx: nextTx,
        ty: nextTy,
        idealTx: nextTx,
        idealTy: nextTy,
      }
    })
  }, [])

  const handlePointerUp = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    if (dragRef.current?.pointerId === e.pointerId) {
      dragRef.current = null
      setIsDragging(false)
    }
  }, [])

  if (typeof document === 'undefined') return <></>

  const currentItem = items[currentIndex]
  const isMulti = items.length > 1
  const singleSlideState =
    !isMulti && currentItem
      ? currentItem.src
        ? { src: currentItem.src, loading: false, error: undefined }
        : (cache?.getSlideState(currentIndex) ?? { loading: Boolean(currentItem.loadSrc) })
      : null

  return createPortal(
    <AnimatePresence>
      {open && currentItem && (
        <motion.div
          key="cds-media-lightbox"
          data-mode="dark"
          role="dialog"
          aria-modal="true"
          aria-label={currentItem.title ?? currentItem.alt ?? '媒体画廊检视'}
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          exit={{ opacity: 0 }}
          transition={SPRING_GENTLE}
          onClick={(e) => {
            if (e.target === e.currentTarget) {
              runWithViewTransition(onClose)
            }
          }}
          style={{
            position: 'fixed',
            inset: 0,
            zIndex: 1250,
            background: 'color-mix(in srgb, var(--cds-overlay) 86%, transparent)',
            backdropFilter: 'blur(8px)',
            display: 'flex',
            flexDirection: 'column',
            userSelect: 'none',
          }}
        >
          {/* 顶部浮动控制栏 */}
          <div
            style={{
              height: 54,
              padding: '0 20px',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              color: 'var(--cds-on-dark)',
              zIndex: 2,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
              <span style={{ fontWeight: 'var(--cds-wght-semibold)', fontSize: 14 }}>
                {currentItem.title ?? currentItem.alt ?? '图像检视'}
              </span>
              {isMulti && (
                <span
                  className="tabular-nums"
                  style={{
                    fontSize: 12,
                    color: 'color-mix(in srgb, var(--cds-on-dark) 62%, transparent)',
                    padding: '2px 8px',
                    borderRadius: 999,
                    background: 'rgba(255, 255, 255, 0.08)',
                  }}
                >
                  {currentIndex + 1} / {items.length}
                </span>
              )}
            </div>

            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <span
                className="tabular-nums"
                style={{
                  fontSize: 12,
                  fontFamily: 'var(--font-anthropic-mono)',
                  color: 'color-mix(in srgb, var(--cds-on-dark) 78%, transparent)',
                  minWidth: 48,
                  textAlign: 'right',
                }}
              >
                {Math.round(tf.scale * 100)}%
              </span>
              <CdsButton
                ignoreReadonly
                variant={lensEnabled ? 'tinted' : 'secondary'}
                size="sm"
                onClick={() => setLensEnabled((v) => !v)}
              >
                {lensEnabled ? '放大镜：开' : '放大镜'}
              </CdsButton>
              <CdsButton ignoreReadonly
                variant="secondary"
                size="sm"
                onClick={() => applyZoomAtOffset(tf.scale / 1.25, 0, 0)}
              >
                缩小 -
              </CdsButton>
              <CdsButton ignoreReadonly
                variant="secondary"
                size="sm"
                onClick={() => setTf(INITIAL_TRANSFORM)}
              >
                重置 1:1
              </CdsButton>
              <CdsButton ignoreReadonly
                variant="secondary"
                size="sm"
                onClick={() => applyZoomAtOffset(tf.scale * 1.25, 0, 0)}
              >
                放大 +
              </CdsButton>
              <CdsButton ignoreReadonly
                variant="secondary"
                size="sm"
                onClick={() => runWithViewTransition(onClose)}
              >
                关闭 Esc
              </CdsButton>
            </div>
          </div>

          {/* 画廊主视口 */}
          <div
            ref={stageRef}
            onWheel={handleWheel}
            onDoubleClick={handleDoubleClick}
            onPointerDown={handlePointerDown}
            onPointerMove={handlePointerMove}
            onPointerUp={handlePointerUp}
            style={{
              flex: 1,
              position: 'relative',
              overflow: 'hidden',
              display: 'flex',
              alignItems: 'center',
              justifyContent: isMulti ? 'flex-start' : 'center',
              cursor: tf.scale > 1 ? 'grab' : 'zoom-in',
            }}
          >
            {isMulti ? (
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  gap: 32,
                  transform: `translateX(calc(12.5vw - ${currentIndex} * 75vw - ${currentIndex} * 32px))`,
                  transition: 'transform 320ms var(--cds-ease-snap)',
                  height: '100%',
                }}
              >
                {items.map((item, idx) => {
                  const shouldMount = Math.abs(idx - currentIndex) <= 2
                  const isActive = idx === currentIndex
                  const slideState = item.src
                    ? { src: item.src, loading: false, error: undefined }
                    : (cache?.getSlideState(idx) ?? { loading: Boolean(item.loadSrc) })
                  return (
                    <div
                      key={idx}
                      style={{
                        width: '75vw',
                        height: '82vh',
                        flexShrink: 0,
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        opacity: isActive ? 1 : 0.45,
                        transition: 'opacity 220ms ease',
                      }}
                    >
                      {shouldMount &&
                        (slideState.src ? (
                          <img
                            src={slideState.src}
                            alt={item.alt ?? item.title ?? ''}
                            draggable={false}
                            style={{
                              maxWidth: '100%',
                              maxHeight: '100%',
                              objectFit: 'contain',
                              borderRadius: 10,
                              transform: isActive
                                ? `translate3d(${tf.tx}px, ${tf.ty}px, 0) scale(${tf.scale})`
                                : 'scale(0.95)',
                              transition: isDragging
                                ? 'none'
                                : 'transform 140ms var(--cds-ease-swift)',
                            }}
                          />
                        ) : slideState.error ? (
                          <div
                            onClick={(e) => e.stopPropagation()}
                            onDoubleClick={(e) => e.stopPropagation()}
                            style={{
                              display: 'flex',
                              flexDirection: 'column',
                              alignItems: 'center',
                              gap: 10,
                              padding: '18px 24px',
                              borderRadius: 10,
                              background: 'color-mix(in srgb, var(--cds-surface-popover) 92%, transparent)',
                              color: 'var(--cds-on-dark)',
                              fontSize: 13,
                            }}
                          >
                            <span style={{ color: 'var(--cds-error)' }}>图片加载失败：{slideState.error}</span>
                            <CdsButton ignoreReadonly
                              variant="secondary"
                              size="sm"
                              onClick={(e) => {
                                e.stopPropagation()
                                void cache?.retry(idx)
                              }}
                            >
                              重试加载
                            </CdsButton>
                          </div>
                        ) : (
                          <div
                            style={{
                              padding: '12px 18px',
                              borderRadius: 10,
                              background: 'color-mix(in srgb, var(--cds-surface-popover) 72%, transparent)',
                              color: 'color-mix(in srgb, var(--cds-on-dark) 78%, transparent)',
                              fontSize: 13,
                            }}
                          >
                            正在加载图片…
                          </div>
                        ))}
                    </div>
                  )
                })}
              </div>
            ) : singleSlideState?.src ? (
              <motion.div
                initial={{ scale: 0.92, opacity: 0 }}
                animate={{ scale: 1, opacity: 1 }}
                exit={{ scale: 0.94, opacity: 0 }}
                transition={SPRING_GENTLE}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  maxWidth: '100%',
                  maxHeight: '100%',
                }}
              >
                <div
                  data-lightbox-zoom-layer=""
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    borderRadius: 10,
                    boxShadow: '0 16px 48px rgba(0, 0, 0, 0.55)',
                    transform: `translate3d(${tf.tx}px, ${tf.ty}px, 0) scale(${tf.scale})`,
                    transition: isDragging
                      ? 'none'
                      : 'transform 120ms var(--cds-ease-swift)',
                  }}
                >
                  <LensZoom
                    enabled={lensEnabled && tf.scale <= 1.05 && !isDragging}
                    zoomFactor={2}
                    lensSize={164}
                    className="rounded-[10px]"
                  >
                    <img
                      src={singleSlideState.src}
                      alt={currentItem.alt ?? currentItem.title ?? ''}
                      draggable={false}
                      style={{
                        display: 'block',
                        maxWidth: '88vw',
                        maxHeight: '82vh',
                        objectFit: 'contain',
                        borderRadius: 10,
                      }}
                    />
                  </LensZoom>
                </div>
              </motion.div>
            ) : singleSlideState?.error ? (
              <div
                onClick={(e) => e.stopPropagation()}
                onDoubleClick={(e) => e.stopPropagation()}
                style={{
                  display: 'flex',
                  flexDirection: 'column',
                  alignItems: 'center',
                  gap: 10,
                  padding: '18px 24px',
                  borderRadius: 10,
                  background: 'color-mix(in srgb, var(--cds-surface-popover) 92%, transparent)',
                  color: 'var(--cds-on-dark)',
                  fontSize: 13,
                }}
              >
                <span style={{ color: 'var(--cds-error)' }}>图片加载失败：{singleSlideState.error}</span>
                <CdsButton
                  variant="secondary"
                  size="sm"
                  onClick={(e) => {
                    e.stopPropagation()
                    void cache?.retry(currentIndex)
                  }}
                >
                  重试加载
                </CdsButton>
              </div>
            ) : (
              <div
                style={{
                  padding: '12px 18px',
                  borderRadius: 10,
                  background: 'color-mix(in srgb, var(--cds-surface-popover) 72%, transparent)',
                  color: 'color-mix(in srgb, var(--cds-on-dark) 78%, transparent)',
                  fontSize: 13,
                }}
              >
                正在加载图片…
              </div>
            )}

            {isMulti && (
              <>
                <button
                  type="button"
                  disabled={currentIndex <= 0}
                  onClick={(e) => {
                    e.stopPropagation()
                    setTf(INITIAL_TRANSFORM)
                    setCurrentIndex((i) => Math.max(0, i - 1))
                  }}
                  style={{
                    position: 'absolute',
                    left: 20,
                    top: '50%',
                    transform: 'translateY(-50%)',
                    width: 40,
                    height: 40,
                    borderRadius: 999,
                    border: 'none',
                    background: 'var(--cds-button-on-content)',
                    boxShadow: '0 0 0 1px var(--cds-button-on-content-ring)',
                    color: 'var(--cds-on-dark)',
                    cursor: currentIndex <= 0 ? 'not-allowed' : 'pointer',
                    opacity: currentIndex <= 0 ? 0.35 : 1,
                  }}
                >
                  ←
                </button>
                <button
                  type="button"
                  disabled={currentIndex >= items.length - 1}
                  onClick={(e) => {
                    e.stopPropagation()
                    setTf(INITIAL_TRANSFORM)
                    setCurrentIndex((i) => Math.min(items.length - 1, i + 1))
                  }}
                  style={{
                    position: 'absolute',
                    right: 20,
                    top: '50%',
                    transform: 'translateY(-50%)',
                    width: 40,
                    height: 40,
                    borderRadius: 999,
                    border: 'none',
                    background: 'var(--cds-button-on-content)',
                    boxShadow: '0 0 0 1px var(--cds-button-on-content-ring)',
                    color: 'var(--cds-on-dark)',
                    cursor: currentIndex >= items.length - 1 ? 'not-allowed' : 'pointer',
                    opacity: currentIndex >= items.length - 1 ? 0.35 : 1,
                  }}
                >
                  →
                </button>
              </>
            )}
          </div>
        </motion.div>
      )}
    </AnimatePresence>,
    document.body,
  )
}

interface MediaLightboxContextValue {
  openLightbox: (items: MediaLightboxItem[] | MediaLightboxItem, initialIndex?: number) => void
  closeLightbox: () => void
}

const MediaLightboxContext = createContext<MediaLightboxContextValue>({
  openLightbox: () => {},
  closeLightbox: () => {},
})

export function MediaLightboxProvider({
  children,
}: {
  children: React.ReactNode
}): React.JSX.Element {
  const [state, setState] = useState<{
    open: boolean
    items: MediaLightboxItem[]
    initialIndex: number
  }>({
    open: false,
    items: [],
    initialIndex: 0,
  })

  const openLightbox = useCallback(
    (itemsOrSingle: MediaLightboxItem[] | MediaLightboxItem, initialIndex = 0) => {
      const list = Array.isArray(itemsOrSingle) ? itemsOrSingle : [itemsOrSingle]
      if (list.length === 0) return
      runWithViewTransition(() => {
        setState({ open: true, items: list, initialIndex })
      })
    },
    [],
  )

  const closeLightbox = useCallback(() => {
    setState((s) => ({ ...s, open: false }))
  }, [])

  return (
    <MediaLightboxContext.Provider value={{ openLightbox, closeLightbox }}>
      {children}
      <MediaLightboxViewer
        open={state.open}
        items={state.items}
        initialIndex={state.initialIndex}
        onClose={closeLightbox}
      />
    </MediaLightboxContext.Provider>
  )
}

// eslint-disable-next-line react-refresh/only-export-components
export function useMediaLightbox(): MediaLightboxContextValue {
  return useContext(MediaLightboxContext)
}
