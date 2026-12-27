import { Suspense, useRef } from 'react'
import { Outlet, useLocation } from 'react-router-dom'
import { MobileSubNav, Sidebar } from './Sidebar'
import { TopNav } from './TopNav'
import { activeModule, useFilteredNavModules } from './nav'
import { MediaLightboxProvider } from '../cds/MediaLightboxViewer'
import { CommandPaletteHost } from './CommandPalette'
import { Loading } from '../ui'
import { useOptionalAuth } from '../../context/AuthContext'
import { useOptionalApp } from '../../context/AppContext'
import { canAccess } from '../../lib/rbac'
import { useGlobalAgentTelemetryBridge } from '../../stores/useGlobalAgentTelemetry'
import { useZhiweiMemorySync } from '../../features/zhiwei/useZhiweiMemorySync'

// 原 antd Layout 的等价盒模型：外层纵向（顶栏 + 主体），主体有二级侧栏时横向；底色取 colorBgLayout（surface-1）。
const SHELL_STYLE = {
  height: '100dvh',
  overflow: 'hidden',
  display: 'flex',
  flexDirection: 'column',
  background: 'var(--cds-surface-1)',
} as const
const BODY_STYLE = { flex: 'auto', minWidth: 0, minHeight: 0, display: 'flex' } as const

export function AppLayout() {
  const location = useLocation()
  const filteredModules = useFilteredNavModules()
  const scrollContainerRef = useRef<HTMLElement>(null)
  const auth = useOptionalAuth()
  const app = useOptionalApp()
  const cluster = app?.cluster ?? ''
  const canChat = Boolean(
    auth?.authenticated && canAccess(auth.me, 'agent.chat', { cluster }),
  )

  const canReadSchedules = canChat && canAccess(auth?.me, 'agent.schedule.read', { scopeLevel: 'platform' })
  const userId = auth?.me?.user?.id || auth?.me?.user?.username || ''
  useZhiweiMemorySync(userId)
  useGlobalAgentTelemetryBridge({ enabled: canChat, cluster, userId, canReadSchedules })

  // 单页模块（概览）不出二级侧栏
  const hasSider = activeModule(location.pathname, location.search, [], filteredModules).items.length > 1
  const isFullBleedWorkspace =
    location.pathname.startsWith('/ai-assistant') ||
    location.pathname === '/logs' ||
    location.pathname.startsWith('/logs/')

  return (
    <MediaLightboxProvider>
      <CommandPaletteHost />
      <div style={SHELL_STYLE}>
        <TopNav scrollContainerRef={scrollContainerRef} canReadSchedules={canReadSchedules} />
        <div style={{ ...BODY_STYLE, flexDirection: hasSider ? 'row' : 'column' }}>
          {hasSider && <Sidebar />}
          <main
            ref={scrollContainerRef}
            data-cds="AppContentScroll"
            style={{
              flex: 'auto',
              minWidth: 0,
              minHeight: 0,
              overflowY: isFullBleedWorkspace ? 'hidden' : 'auto',
              overflowX: 'hidden',
              display: 'flex',
              flexDirection: 'column',
            }}
          >
            <div
              data-cds="AppContentInner"
              data-full-bleed={isFullBleedWorkspace ? 'true' : undefined}
              style={{
                padding: isFullBleedWorkspace ? 0 : '12px 18px 0',
                flex: 1,
                minHeight: 0,
                display: 'flex',
                flexDirection: 'column',
              }}
            >
              {/* 路由级代码分割的挂起点：边界刻意放在壳体内侧，
                  切路由加载 chunk 时顶栏 / 侧栏 / 命令面板保持挂载（DESIGN.md 范式四「壳体恒定」） */}
              {hasSider && <MobileSubNav />}
              <Suspense fallback={<Loading label="加载页面…" rows={6} />}>
                <Outlet />
              </Suspense>
              {!isFullBleedWorkspace && <div data-cds="AppContentSpacer" style={{ flex: 'none', height: 24 }} />}
            </div>
          </main>
        </div>
      </div>
    </MediaLightboxProvider>
  )
}
