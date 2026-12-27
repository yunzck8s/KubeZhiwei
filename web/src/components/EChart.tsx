// ECharts 薄封装：原生 echarts 实例 + ResizeObserver 实时尺寸同步 + CDS 2.0 明暗双模主题自动切换。
// 采用外层 relative 容器 + 内层 absolute 画布双层隔离结构，防止 ECharts 内部固定像素节点撑死 CSS Grid/Flex 最小宽度，
// 并彻底解决 echarts-for-react + size-sensor 在 SplitWorkbench 分栏展开动画期间吞掉首次 resize 导致画布溢出重叠的问题。
import { useEffect, useRef } from 'react'
import * as echarts from 'echarts'
import type { EChartsOption, EChartsType } from 'echarts'
import type { CSSProperties } from 'react'
import { useApp } from '../context/AppContext'
import './echartTheme'

const groupRefCounts = new Map<string, number>()

export function EChart({
  option,
  height = 260,
  style,
  onEvents,
  connectGroup,
  suppressConnectedTooltip = true,
  onReady,
}: {
  option: EChartsOption
  height?: number
  style?: CSSProperties
  onEvents?: Record<string, (params: unknown) => void>
  /** 同屏多图表十字准星同步分组名（如监控大盘内共享同一 uid） */
  connectGroup?: string
  /** 联动分组时仅允许当前鼠标悬停的图表弹出悬浮 Tooltip，避免全屏 Tooltip 风暴 */
  suppressConnectedTooltip?: boolean
  /** 实例就绪回调（供热力图等需要激活 2D brush 选区光标的组件使用） */
  onReady?: (instance: EChartsType) => void
}) {
  const { resolvedTheme } = useApp()
  const wrapperRef = useRef<HTMLDivElement | null>(null)
  const chartDomRef = useRef<HTMLDivElement | null>(null)
  const chartRef = useRef<EChartsType | null>(null)
  const onReadyRef = useRef(onReady)
  const isHoveredRef = useRef(false)
  const tooltipAllowsContentRef = useRef(true)

  useEffect(() => {
    onReadyRef.current = onReady
  }, [onReady])

  useEffect(() => {
    const wrapper = wrapperRef.current
    const dom = chartDomRef.current
    if (!wrapper || !dom) return

    const themeName = resolvedTheme === 'light' ? 'cds-light' : 'cds-dark'
    const instance = echarts.init(dom, themeName, { renderer: 'canvas' })
    chartRef.current = instance
    onReadyRef.current?.(instance)

    let rafId = 0
    const syncSize = () => {
      if (instance.isDisposed()) return
      const w = wrapper.clientWidth
      const h = wrapper.clientHeight
      if (
        w > 0 &&
        h > 0 &&
        (Math.abs(instance.getWidth() - w) > 0.5 || Math.abs(instance.getHeight() - h) > 0.5)
      ) {
        instance.resize({ width: w, height: h })
      }
    }

    const ro = new ResizeObserver(() => {
      if (rafId) cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(syncSize)
    })
    ro.observe(wrapper)

    return () => {
      if (rafId) cancelAnimationFrame(rafId)
      ro.disconnect()
      instance.dispose()
      if (chartRef.current === instance) {
        chartRef.current = null
      }
    }
  }, [resolvedTheme])

  const renderedInstanceRef = useRef<EChartsType | null>(null)
  const prevStructSigRef = useRef<string>('')

  useEffect(() => {
    const instance = chartRef.current
    const wrapper = wrapperRef.current
    if (!instance || instance.isDisposed()) return

    const seriesArr = Array.isArray(option.series)
      ? option.series
      : option.series
        ? [option.series]
        : []
    const structSig = [
      seriesArr.map((s) => `${(s as { type?: string })?.type ?? ''}:${(s as { name?: string })?.name ?? ''}`).join('|'),
      `g:${Boolean(option.graphic)}`,
      `xa:${Array.isArray(option.xAxis) ? option.xAxis.length : option.xAxis ? 1 : 0}`,
      `ya:${Array.isArray(option.yAxis) ? option.yAxis.length : option.yAxis ? 1 : 0}`,
    ].join(';')

    const isFreshInstance = renderedInstanceRef.current !== instance
    const guardTooltip = Boolean(connectGroup) && suppressConnectedTooltip
    let effectiveOption = option
    if (option.tooltip && !Array.isArray(option.tooltip)) {
      const explicitDisabled =
        option.tooltip.show === false || option.tooltip.showContent === false
      tooltipAllowsContentRef.current = !explicitDisabled
      if (guardTooltip && !explicitDisabled) {
        effectiveOption = {
          ...option,
          tooltip: {
            ...option.tooltip,
            showContent: isHoveredRef.current,
          },
        }
      }
    } else if (Array.isArray(option.tooltip)) {
      const anyAllowed = option.tooltip.some(
        (t) => t.show !== false && t.showContent !== false,
      )
      tooltipAllowsContentRef.current = anyAllowed
      if (guardTooltip && anyAllowed) {
        effectiveOption = {
          ...option,
          tooltip: option.tooltip.map((t) =>
            t.show === false || t.showContent === false
              ? t
              : { ...t, showContent: isHoveredRef.current },
          ),
        }
      }
    } else {
      tooltipAllowsContentRef.current = false
    }

    if (isFreshInstance || prevStructSigRef.current !== structSig) {
      renderedInstanceRef.current = instance
      prevStructSigRef.current = structSig
      instance.setOption(
        isFreshInstance
          ? effectiveOption
          : { ...effectiveOption, animation: effectiveOption.animation ?? false },
        { notMerge: true },
      )
    } else {
      instance.setOption(
        { ...effectiveOption, animation: effectiveOption.animation ?? false },
        { notMerge: false, replaceMerge: ['series'], lazyUpdate: true },
      )
    }

    if (wrapper) {
      const w = wrapper.clientWidth
      const h = wrapper.clientHeight
      if (
        w > 0 &&
        h > 0 &&
        (Math.abs(instance.getWidth() - w) > 0.5 || Math.abs(instance.getHeight() - h) > 0.5)
      ) {
        instance.resize({ width: w, height: h })
      }
    }
  }, [option, resolvedTheme, connectGroup, suppressConnectedTooltip])

  useEffect(() => {
    const wrapper = wrapperRef.current
    const instance = chartRef.current
    if (!wrapper || !instance || instance.isDisposed()) return
    if (!connectGroup || !suppressConnectedTooltip) return

    const onEnter = () => {
      isHoveredRef.current = true
      if (!instance.isDisposed() && tooltipAllowsContentRef.current) {
        instance.setOption({ tooltip: { showContent: true } })
      }
    }
    const onLeave = () => {
      isHoveredRef.current = false
      if (!instance.isDisposed()) {
        if (tooltipAllowsContentRef.current) {
          instance.setOption({ tooltip: { showContent: false } })
        }
        instance.dispatchAction({ type: 'hideTip' })
      }
    }
    wrapper.addEventListener('pointerenter', onEnter)
    wrapper.addEventListener('pointerleave', onLeave)
    return () => {
      wrapper.removeEventListener('pointerenter', onEnter)
      wrapper.removeEventListener('pointerleave', onLeave)
    }
  }, [connectGroup, suppressConnectedTooltip, resolvedTheme])

  useEffect(() => {
    const instance = chartRef.current
    if (!instance || instance.isDisposed()) return
    if (!connectGroup) {
      instance.group = ''
      return
    }
    instance.group = connectGroup
    groupRefCounts.set(connectGroup, (groupRefCounts.get(connectGroup) ?? 0) + 1)
    echarts.connect(connectGroup)
    return () => {
      if (!instance.isDisposed()) {
        instance.group = ''
      }
      const next = (groupRefCounts.get(connectGroup) ?? 1) - 1
      if (next <= 0) {
        groupRefCounts.delete(connectGroup)
        echarts.disconnect(connectGroup)
      } else {
        groupRefCounts.set(connectGroup, next)
      }
    }
  }, [connectGroup, resolvedTheme])

  useEffect(() => {
    const instance = chartRef.current
    if (!instance || instance.isDisposed() || !onEvents) return
    const entries = Object.entries(onEvents)
    for (const [evt, handler] of entries) {
      if (typeof handler === 'function') {
        instance.on(evt, handler as (params: unknown) => void)
      }
    }
    return () => {
      if (instance.isDisposed()) return
      for (const [evt, handler] of entries) {
        if (typeof handler === 'function') {
          instance.off(evt, handler as (params: unknown) => void)
        }
      }
    }
  }, [onEvents, resolvedTheme])

  return (
    <div
      ref={wrapperRef}
      style={{
        position: 'relative',
        height,
        width: '100%',
        minWidth: 0,
        overflow: 'hidden',
        ...style,
      }}
    >
      <div
        ref={chartDomRef}
        style={{
          position: 'absolute',
          inset: 0,
          width: '100%',
          height: '100%',
        }}
      />
    </div>
  )
}
