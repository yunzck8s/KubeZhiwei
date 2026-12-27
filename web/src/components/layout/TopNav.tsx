import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type RefObject,
} from 'react'
import { flushSync } from 'react-dom'
import { useLocation, useNavigate } from 'react-router-dom'
import { ChevronDown, LogOut, Search } from 'lucide-react'
import {
  AnimatedMoon,
  AnimatedRefreshCw,
  AnimatedShieldCheck,
  AnimatedSlidersHorizontal,
  AnimatedSun,
} from '../icons/animated'
import { motion, useScroll, useTransform } from 'motion/react'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import { canAccess } from '../../lib/rbac'
import { ACCENT_THEME_META } from '../../theme'
import type { AccentTheme, DensityMode, ResolvedTheme, ThemePreference } from '../../theme'
import { useApi } from '../../hooks/useApi'
import { useVisibilityPoll } from '../../hooks/useVisibilityPoll'
import { getActiveAlerts } from '../../api/alerts'
import { ClusterNsPicker } from './ClusterNsPicker'
import { DynamicIslandStatus } from './DynamicIslandStatus'
import { activeModule, useFilteredNavModules } from './nav'
import { CdsButton, Mono, SegmentedControl } from '../ui'
import { Badge, CountBadge } from '../ui/badge'
import { Popover, PopoverContent, PopoverTrigger } from '../ui/popover'
import { AnimatedBackground } from '../motion/AnimatedBackground'
import { PLATFORM_NAME, BrandLogo } from '../BrandLogo'
import { isSfxEnabled, setSfxEnabled, subscribeSfx } from '../../lib/audio'
import { publishSyncEvent, useSyncChannel } from '../../lib/broadcast'
import { revealActiveNavChip } from '../../lib/sidebarState'
import { openCommandPalette } from './CommandPalette'
import {
  useGlobalAgentTelemetry,
  selectTotalPendingConfirms,
} from '../../stores/useGlobalAgentTelemetry'

const ACCOUNT_ACTION_STYLE = {
  display: 'flex',
  alignItems: 'center',
  gap: 8,
  width: '100%',
  padding: '6px 8px',
  border: 'none',
  background: 'transparent',
  borderRadius: 'var(--cds-radius)',
  cursor: 'pointer',
  fontFamily: 'inherit',
  fontSize: 13,
  fontWeight: 500,
  textAlign: 'left',
  color: 'var(--cds-text-primary)',
} as const

function resolvePrefMode(pref: ThemePreference): ResolvedTheme {
  if (pref === 'system') {
    return typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-color-scheme: dark)').matches
      ? 'dark'
      : 'light'
  }
  return pref
}

function runThemeReveal(
  applyTheme: () => void,
  nextMode: ResolvedTheme,
  triggerEl?: HTMLElement | null,
): void {
  if (typeof document === 'undefined' || typeof window === 'undefined') {
    applyTheme()
    return
  }
  const root = document.documentElement
  const reduced =
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  const calm = root.dataset.motion === 'calm'
  const startVt = 'startViewTransition' in document ? document.startViewTransition : undefined
  if (typeof startVt !== 'function' || reduced || calm) {
    applyTheme()
    return
  }
  const rect = triggerEl?.getBoundingClientRect()
  const x = rect && rect.width > 0 ? rect.left + rect.width / 2 : window.innerWidth / 2
  const y = rect && rect.height > 0 ? rect.top + rect.height / 2 : window.innerHeight / 2
  const r = Math.hypot(
    Math.max(x, window.innerWidth - x),
    Math.max(y, window.innerHeight - y),
  )
  root.style.setProperty('--cds-vt-x', `${x}px`)
  root.style.setProperty('--cds-vt-y', `${y}px`)
  root.style.setProperty('--cds-vt-r', `${r}px`)
  try {
    startVt.call(document, () => {
      flushSync(() => {
        applyTheme()
      })
      // AppContext 通过 useEffect 同步 dataset.mode；提前同步落位确保 View Transitions 新帧快照即刻生效
      root.dataset.mode = nextMode
      root.classList.toggle('dark', nextMode === 'dark')
      root.style.colorScheme = nextMode
    })
  } catch {
    applyTheme()
  }
}

/** Scroll-linked single-layer glass backing driven by MotionValue (zero React re-renders). */
function TopNavScrollGlass({
  scrollContainerRef,
}: {
  scrollContainerRef: RefObject<HTMLElement | null>
}) {
  const { scrollY } = useScroll({ container: scrollContainerRef })
  const opacity = useTransform(scrollY, [0, 32], [0, 1])
  return <motion.div aria-hidden="true" className="cds-topnav-glass-layer" style={{ opacity }} />
}

export interface TopNavProps {
  canReadSchedules?: boolean
  /** Optional main scroll container ref from AppLayout for zero-rerender scroll-linked glass depth. */
  scrollContainerRef?: RefObject<HTMLElement | null>
}

/**
 * 顶部主导航（CDS 4.0：48px、Surface 0 + 滚动渐入单层玻璃、动态岛态势胶囊、聚合外观 Popover）。
 */
export function TopNav({ scrollContainerRef, canReadSchedules }: TopNavProps = {}) {
  const {
    cluster,
    refresh,
    refreshToken,
    themePreference,
    resolvedTheme,
    accentTheme,
    density,
    setThemePreference,
    setAccentTheme,
    setDensity,
  } = useApp()
  const auth = useAuth()
  const filteredModules = useFilteredNavModules()
  const location = useLocation()
  const navigate = useNavigate()
  const [spinning, setSpinning] = useState(false)
  const [appearanceOpen, setAppearanceOpen] = useState(false)
  const [userMenuOpen, setUserMenuOpen] = useState(false)
  const sfxOn = useSyncExternalStore(subscribeSfx, isSfxEnabled)
  const [alertsTick, setAlertsTick] = useState(0)

  const canChat = auth.authenticated && canAccess(auth.me, 'agent.chat', { cluster })
  const canReadAlerts = auth.authenticated && canAccess(auth.me, 'alert.read', { cluster, scopeLevel: 'cluster' })

  useSyncChannel(
    useCallback((evt) => {
      if (evt.type === 'sfx_changed') {
        setSfxEnabled(evt.enabled)
      }
    }, []),
  )

  // 触发中告警计数徽标与动态岛数据源；30s 可见性感知轮询，仅在具备 alert.read 权限时拉取
  useVisibilityPoll(() => setAlertsTick((n) => n + 1), 30_000, { enabled: canReadAlerts })
  const active = useApi(
    () => getActiveAlerts(cluster),
    [cluster, refreshToken, alertsTick],
    { enabled: canReadAlerts, resetKey: `topnav-alerts/${cluster}` },
  )
  const firing = canReadAlerts ? (active.data?.items ?? []).filter((alert) => alert.status === 'firing') : []
  const firingCount = firing.length

  // 知微后台待确认计数直接读取全局跨路由遥测 Store（由 AppLayout 统一托管 /api/agent/events SSE）
  const pendingConfirms = useGlobalAgentTelemetry((s) =>
    canChat ? selectTotalPendingConfirms(s) : 0,
  )

  const current = activeModule(location.pathname, location.search, [], filteredModules)
  const modulesRef = useRef<HTMLElement>(null)
  const appearanceBtnRef = useRef<HTMLButtonElement>(null)
  const userBtnRef = useRef<HTMLButtonElement>(null)
  const spinTimerRef = useRef<number | null>(null)

  useLayoutEffect(() => {
    revealActiveNavChip(modulesRef.current)
  }, [location.pathname, location.search])

  useEffect(() => {
    return () => {
      if (spinTimerRef.current !== null) window.clearTimeout(spinTimerRef.current)
    }
  }, [])

  const onRefresh = () => {
    refresh()
    if (spinTimerRef.current !== null) window.clearTimeout(spinTimerRef.current)
    setSpinning(true)
    spinTimerRef.current = window.setTimeout(() => {
      setSpinning(false)
      spinTimerRef.current = null
    }, 480)
  }

  const onLogout = () => {
    setUserMenuOpen(false)
    void auth.logout()
  }

  const userSummary = auth.me?.user
  const displayName = userSummary?.display_name || userSummary?.username || '已登录用户'
  const username = userSummary?.username || ''
  const avatarInitial = (displayName || 'A').trim().slice(0, 1).toUpperCase()
  const roleLabel = auth.isBreakglass
    ? 'Break-glass 应急凭证'
    : auth.isSuperAdmin
      ? '超级管理员'
      : auth.me?.roles && auth.me.roles.length > 0
        ? auth.me.roles.length > 1
          ? `${auth.me.roles[0].role_name || auth.me.roles[0].role_code || '授权角色'} 等 ${auth.me.roles.length} 项`
          : auth.me.roles[0].role_name || auth.me.roles[0].role_code || '授权角色'
        : auth.isReadonly
          ? '只读观测'
          : '已认证用户'

  const appearancePopover = (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <div>
        <div
          style={{
            fontSize: 11,
            fontWeight: 500,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 6,
            padding: '0 2px',
          }}
        >
          主题模式
        </div>
        <SegmentedControl<ThemePreference>
          block
          size="sm"
          value={themePreference}
          onChange={(v) => {
            if (v === themePreference) return
            const nextMode = resolvePrefMode(v)
            if (nextMode === resolvedTheme) {
              setThemePreference(v)
            } else {
              runThemeReveal(() => setThemePreference(v), nextMode, appearanceBtnRef.current)
            }
          }}
          options={[
            { label: '深色', value: 'dark', icon: <AnimatedMoon size={12} /> },
            { label: '浅色', value: 'light', icon: <AnimatedSun size={12} /> },
            { label: '系统', value: 'system' },
          ]}
        />
      </div>

      <div>
        <div
          style={{
            fontSize: 11,
            fontWeight: 500,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 6,
            padding: '0 2px',
          }}
        >
          主题色调
        </div>
        <SegmentedControl<AccentTheme>
          block
          size="sm"
          value={accentTheme}
          onChange={(v) => setAccentTheme(v)}
          options={(['teal', 'terracotta', 'ink'] as const).map((key) => {
            const meta = ACCENT_THEME_META[key]
            return {
              value: key,
              label: meta.label,
              icon: (
                <span
                  aria-hidden="true"
                  style={{
                    width: 8,
                    height: 8,
                    borderRadius: '50%',
                    display: 'inline-block',
                    background: resolvedTheme === 'dark' ? meta.dotDark : meta.dotLight,
                    boxShadow: 'inset 0 0 0 1px rgba(255,255,255,0.18)',
                  }}
                />
              ),
            }
          })}
        />
      </div>

      <div>
        <div
          style={{
            fontSize: 11,
            fontWeight: 500,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 6,
            padding: '0 2px',
          }}
        >
          界面密度
        </div>
        <SegmentedControl<DensityMode>
          block
          size="sm"
          value={density}
          onChange={(v) => setDensity(v)}
          options={[
            { label: '舒适', value: 'comfortable' },
            { label: '紧凑', value: 'compact' },
          ]}
        />
      </div>

      <div>
        <div
          style={{
            fontSize: 11,
            fontWeight: 500,
            color: 'var(--cds-text-tertiary)',
            marginBottom: 6,
            padding: '0 2px',
          }}
        >
          交互声效 (30% 舒缓合成)
        </div>
        <SegmentedControl<'on' | 'off'>
          block
          size="sm"
          value={sfxOn ? 'on' : 'off'}
          onChange={(v) => {
            const next = v === 'on'
            setSfxEnabled(next)
            publishSyncEvent({ type: 'sfx_changed', enabled: next })
          }}
          options={[
            { label: '开启', value: 'on' },
            { label: '静音', value: 'off' },
          ]}
        />
      </div>
    </div>
  )

  const userPopover = (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      <div
        style={{
          padding: '8px 10px',
          borderRadius: 'var(--cds-radius)',
          background: 'var(--cds-surface-3)',
          display: 'flex',
          flexDirection: 'column',
          gap: 3,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
          <span
            style={{
              fontSize: 13,
              fontWeight: 600,
              color: 'var(--cds-text-primary)',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {displayName}
          </span>
          <Badge size="sm" tone={auth.isBreakglass ? 'warning' : auth.isSuperAdmin ? 'neutral' : auth.isReadonly ? 'neutral' : 'info'}>
            {auth.isReadonly ? '只读' : auth.isSuperAdmin ? '超管' : 'RBAC'}
          </Badge>
        </div>
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
          {username && <Mono style={{ fontSize: 11 }}>@{username}</Mono>}
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{roleLabel}</span>
        </div>
      </div>

      <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
        <button
          type="button"
          onClick={() => {
            setUserMenuOpen(false)
            navigate('/profile')
          }}
          className="cds-hover-ghost"
          style={ACCOUNT_ACTION_STYLE}
        >
          <AnimatedShieldCheck size={13} style={{ color: 'var(--cds-interact-text)' }} />
          <span>个人设置与安全</span>
        </button>

        <button
          type="button"
          onClick={onLogout}
          className="cds-hover-ghost"
          style={{ ...ACCOUNT_ACTION_STYLE, color: 'var(--cds-error)' }}
        >
          <LogOut size={13} />
          <span>退出登录</span>
        </button>
      </div>
    </div>
  )

  return (
    <header
      className="cds-topnav-header"
      style={{
        position: 'relative',
        height: 'var(--cds-topnav-h, 48px)',
        flex: 'none',
        background: 'var(--cds-surface-0)',
        borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border)',
        display: 'flex',
        alignItems: 'center',
        gap: 8,
        padding: '0 20px',
        zIndex: 10,
      }}
    >
      {scrollContainerRef ? <TopNavScrollGlass scrollContainerRef={scrollContainerRef} /> : null}

      {/* 品牌标 */}
      <div
        onClick={() => navigate('/overview')}
        className="cds-topnav-brand"
        style={{ display: 'flex', alignItems: 'center', gap: 10, cursor: 'pointer', marginRight: 18, flexShrink: 0 }}
      >
        <BrandLogo height={22} />
        <span
          className="cds-topnav-wordmark"
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: 10,
            fontSize: 14,
            fontWeight: 'var(--cds-wght-semibold, 580)',
            color: 'var(--cds-text-primary)',
            letterSpacing: '-0.01em',
            whiteSpace: 'nowrap',
          }}
        >
          <span>{PLATFORM_NAME}</span>
        </span>
      </div>

      {/* 模块 tab — Motion Primitives AnimatedBackground (scoped LayoutGroup id="topnav") */}
      <nav
        ref={modulesRef}
        className="cds-topnav-modules cds-hscroll-fade"
        aria-label="模块"
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: 2,
          flex: 1,
          minWidth: 0,
          height: '100%',
        }}
      >
        <AnimatedBackground
          layoutGroupId="topnav"
          value={current.title}
          className="shadow-[var(--cds-pill-active-shadow)]"
        >
          {filteredModules.map((m) => {
            const selected = m.title === current.title
            const badge =
              m.title === '可观测性' ? firingCount : m.title === '知微台' ? pendingConfirms : 0
            return (
              <button
                key={m.title}
                type="button"
                data-id={m.title}
                data-nav-active={selected ? 'true' : undefined}
                onClick={() => navigate(m.items[0].to)}
                className={selected ? undefined : 'cds-hover-ghost'}
                title={m.title === '知微台' && badge > 0 ? `${badge} 项工具调用等待确认` : undefined}
                style={{
                  position: 'relative',
                  padding: '5px 12px',
                  border: 'none',
                  background: 'transparent',
                  borderRadius: 'var(--df-radius-pill)',
                  fontSize: 13,
                  fontFamily: 'inherit',
                  fontWeight: selected ? 'var(--cds-wght-semibold, 580)' : 400,
                  whiteSpace: 'nowrap',
                  cursor: 'pointer',
                  flexShrink: 0,
                  color: selected ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                  transition: 'color var(--cds-dur-snap) var(--cds-ease-swift)',
                }}
              >
                {badge > 0 ? (
                  <CountBadge count={badge} size="small" offset={[6, -2]}>
                    <span>{m.title}</span>
                  </CountBadge>
                ) : (
                  <span>{m.title}</span>
                )}
              </button>
            )
          })}
        </AnimatedBackground>
      </nav>

      <div
        className="cds-topnav-actions"
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'flex-end',
          gap: 8,
          flexShrink: 0,
          minWidth: 0,
        }}
      >
        {/* 全局动态岛（实时后台知微诊断 / 定时巡检 / 待审批 / 活跃告警） */}
        <DynamicIslandStatus
          canReadSchedules={canReadSchedules}
          firingCount={firing.filter((alert) => alert.labels.severity === 'critical').length}
          alertsStatus={canReadAlerts && active.error ? '告警数据不可用' : canReadAlerts && !active.data ? '告警加载中' : undefined}
          canChat={canChat}
          canReadAlerts={canReadAlerts}
        />

        {/* 全局命令与资源秒级跃迁触发胶囊 (Cmd/Ctrl+K) */}
        <button
          type="button"
          onClick={() => openCommandPalette()}
          title="搜索或跳转 (Ctrl/⌘ + K)"
          aria-label="搜索或跳转"
          className="cds-btn-squish cds-hover-ghost cds-topnav-search"
          style={{
            height: 30,
            padding: '0 10px',
            borderRadius: 'var(--df-radius-pill)',
            border: 'none',
            background: 'var(--cds-surface-3)',
            color: 'var(--cds-text-tertiary)',
            fontSize: 12,
            fontFamily: 'inherit',
            display: 'inline-flex',
            alignItems: 'center',
            gap: 8,
            cursor: 'pointer',
            flexShrink: 0,
          }}
        >
          <Search size={12} />
          <span className="cds-btn-label-collapsible">搜索或跳转…</span>
          <span
            className="cds-aux-shortcut"
            style={{
              fontSize: 11,
              fontFamily: 'var(--font-anthropic-mono)',
              padding: '1px 5px',
              borderRadius: 4,
              background: 'var(--cds-surface-2)',
              color: 'var(--cds-text-muted)',
            }}
          >
            ⌘K
          </span>
        </button>

        {!location.pathname.startsWith('/ai-assistant') &&
          !location.pathname.startsWith('/ai-settings') && <ClusterNsPicker />}

        <div className="cds-topnav-tools" role="group" aria-label="全局工具">
          <CdsButton
            size="icon"
            variant="ghost"
            aria-label="全局刷新"
            icon={<AnimatedRefreshCw size={14} active={spinning} />}
            onClick={onRefresh}
            title="刷新"
          />
          <Popover open={appearanceOpen} onOpenChange={setAppearanceOpen}>
            <PopoverTrigger
              ref={appearanceBtnRef}
              title="外观与偏好"
              aria-label="外观与偏好"
              className="cds-btn-squish cds-hover-ghost cds-topnav-theme inline-flex cursor-pointer items-center justify-center border-0 bg-transparent text-[var(--cds-text-secondary)]"
            >
              <AnimatedSlidersHorizontal size={14} />
            </PopoverTrigger>
            <PopoverContent align="end" className="w-[248px] min-w-0 rounded-[14px] p-3">
              {appearancePopover}
            </PopoverContent>
          </Popover>
        </div>

        {auth.isReadonly && (
          <Badge title="只读账号：可查看，不能执行任何修改操作">只读</Badge>
        )}

        <Popover open={userMenuOpen} onOpenChange={setUserMenuOpen}>
          <PopoverTrigger
            ref={userBtnRef}
            title="账号菜单"
            aria-label={`账号菜单：${displayName}`}
            className="cds-topnav-user"
          >
            <span className="cds-topnav-avatar" aria-hidden="true" style={{ background: 'var(--cds-cta-bg)' }}>
              {avatarInitial}
            </span>
            <span className="cds-topnav-user-name">{displayName}</span>
            <ChevronDown className="cds-topnav-user-caret" size="1em" aria-hidden="true" />
          </PopoverTrigger>
          <PopoverContent align="end" className="w-[232px] min-w-0 rounded-[14px] p-3">
            {userPopover}
          </PopoverContent>
        </Popover>
      </div>
    </header>
  )
}
