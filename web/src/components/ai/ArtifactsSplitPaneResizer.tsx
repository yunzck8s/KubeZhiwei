// 4.3 双栏弹性分割与边缘折叠引擎 (ArtifactsSplitPaneResizer) · 复用全站通用 SplitWorkbench
import React, { useCallback, useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { SplitWorkbench } from '../cds/SplitWorkbench'

export interface ArtifactsSplitPaneResizerProps {
  leftPane: React.ReactNode
  rightPane: React.ReactNode
  rightOpen: boolean
  onRightOpenChange: (open: boolean) => void
  drawerWidth?: string
  rightExpanded?: boolean
  storageKey?: string
  defaultRightRatio?: number
  minLeftWidth?: number
  minRightWidth?: number
  collapseThreshold?: number
  seamless?: boolean
}

export function ArtifactsSplitPaneResizer({
  leftPane,
  rightPane,
  rightOpen,
  onRightOpenChange,
  drawerWidth,
  rightExpanded,
  storageKey = 'kubea_ai_cowork_split_ratio',
  defaultRightRatio = 0.38,
  minLeftWidth = 380,
  minRightWidth = 300,
  collapseThreshold = 0.16,
  seamless = false,
}: ArtifactsSplitPaneResizerProps): React.JSX.Element {
  // 两种布局的外壳各有挂载点。移动同一 DOM 容器，让 React 保留编辑草稿和标签。
  const [host] = useState(() => {
    if (typeof document === 'undefined') return null
    const el = document.createElement('div')
    el.className = 'flex flex-1 min-h-0 min-w-0 flex-col'
    return el
  })
  const attach = useCallback((slot: HTMLDivElement | null) => {
    if (slot && host) slot.appendChild(host)
  }, [host])

  useEffect(() => {
    if (!rightOpen || !drawerWidth) return
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing) return
      if (document.querySelector('[data-cds="ExpandableScreen"][data-expanded="true"], [data-slot="dialog-content"], [role="menu"], [data-slot="popover-content"]')) return
      onRightOpenChange(false)
    }
    window.addEventListener('keydown', onEscape)
    return () => window.removeEventListener('keydown', onEscape)
  }, [rightOpen, drawerWidth, onRightOpenChange])

  return (
    <>
      <SplitWorkbench
        leftPane={leftPane}
        rightPane={host ? <div className="contents" ref={attach} /> : rightPane}
        drawerWidth={drawerWidth}
        rightExpanded={rightExpanded}
        rightOpen={rightOpen}
        onRightOpenChange={onRightOpenChange}
        storageKey={storageKey}
        defaultRightRatio={defaultRightRatio}
        minLeftWidth={minLeftWidth}
        minRightWidth={minRightWidth}
        collapseThreshold={collapseThreshold}
        fullHeight
        seamless={seamless}
        rightBodyPadding={0}
      />
      {rightOpen && host && createPortal(rightPane, host)}
    </>
  )
}
