import { cloneElement, isValidElement, useLayoutEffect, useMemo, useRef, useState, type ReactElement, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { PanelLeftClose, PanelLeftOpen } from 'lucide-react'
import { LayoutGroup, motion } from 'motion/react'
import { SPRING_NAV } from '../../lib/motion'
import { AnimatedBackground } from '../motion/AnimatedBackground'
import { ProgressiveBlur } from '../motion/ProgressiveBlur'
import { useMediaQuery } from '../../hooks/useMediaQuery'
import {
  SIDER_COLLAPSED_STORAGE_KEY,
  SIDER_NARROW_QUERY,
  readSidebarPreference,
  revealActiveNavChip,
  sidebarCollapsed,
  sidebarStateAfterBreakpoint,
  toggleSidebarCollapsed,
} from '../../lib/sidebarState'
import type { SidebarCollapseState } from '../../lib/sidebarState'
import { activeModule, activeNavItem, useFilteredNavModules } from './nav'
import type { NavItem } from './nav'
import { CdsButton } from '../ui'
import { SimpleTooltip } from '../ui/tooltip'
import { CrdBrandLogo } from '../CrdBrandLogo'
import { useCrdFavorites, type CrdFavoriteItem } from '../../lib/crdFavorites'

function buildFavoriteCrdLeaves(favorites: CrdFavoriteItem[], withIcon: boolean): NavItem[] {
  return favorites.map((fav) => ({
    to: `/crds/${encodeURIComponent(fav.name)}`,
    label: fav.kind,
    icon: withIcon ? (
      <CrdBrandLogo
        group={fav.group}
        kind={fav.kind}
        brandKey={fav.brandKey}
        ecosystem={fav.ecosystem}
        size={15}
        bare
      />
    ) : undefined,
    group: '扩展资源',
  }))
}

function renderNavIcon(icon: ReactNode, selected: boolean): ReactNode {
  if (!selected || !isValidElement<{ fill?: string; fillOpacity?: number }>(icon)) return icon
  if (icon.type === CrdBrandLogo) return icon
  return cloneElement(icon as ReactElement<{ fill?: string; fillOpacity?: number }>, {
    fill: 'currentColor',
    fillOpacity: 0.14,
  })
}

function readInitialPreference(): boolean {
  try {
    return readSidebarPreference(localStorage.getItem(SIDER_COLLAPSED_STORAGE_KEY))
  } catch {
    return false
  }
}

interface NavGroup {
  title?: string
  items: NavItem[]
}

/**
 * 模块二级侧栏（Open Claude UI / Linear 扁平分组风格）：
 * - 去掉折叠箭头与 48px 深缩进，采用 11px 静态分组小标题（基础设施 / 工作负载 / 服务与网络 / 存储 / 配置与密钥）
 * - 所有菜单项统一左对齐 + 语义图标 + 32px 紧凑胶囊行高
 * - 支持 208px <-> 52px 图标态折叠切换。宽屏写入 localStorage；窄屏只改临时展开，回到宽屏恢复偏好
 */
export function Sidebar() {
  const filteredModules = useFilteredNavModules()
  const location = useLocation()
  const navigate = useNavigate()
  const { favorites } = useCrdFavorites()
  const extraCrdLeaves: NavItem[] = useMemo(
    () => buildFavoriteCrdLeaves(favorites, true),
    [favorites],
  )
  const module = activeModule(location.pathname, location.search, extraCrdLeaves, filteredModules)
  const narrow = useMediaQuery(SIDER_NARROW_QUERY)
  const [preferenceCollapsed, setPreferenceCollapsed] = useState(readInitialPreference)
  const [trackedNarrow, setTrackedNarrow] = useState(narrow)
  const [narrowExpanded, setNarrowExpanded] = useState(false)
  const stored: SidebarCollapseState = {
    narrow: trackedNarrow,
    preferenceCollapsed,
    narrowExpanded,
  }
  const view = sidebarStateAfterBreakpoint(stored, narrow)
  if (view.narrow !== trackedNarrow || view.narrowExpanded !== narrowExpanded) {
    setTrackedNarrow(view.narrow)
    setNarrowExpanded(view.narrowExpanded)
  }
  const collapsed = sidebarCollapsed(view)

  const toggleCollapsed = () => {
    const next = toggleSidebarCollapsed(view)
    setPreferenceCollapsed(next.preferenceCollapsed)
    setNarrowExpanded(next.narrowExpanded)
    if (next.persist === null) return
    try {
      localStorage.setItem(SIDER_COLLAPSED_STORAGE_KEY, String(next.persist))
    } catch {
      // 隐私模式或存储配额不足时仅保留本次内存态
    }
  }

  const groups: NavGroup[] = useMemo(() => {
    const out: NavGroup[] = []
    const pushLeaf = (leaf: NavItem, fallbackGrp?: string) => {
      const grp = leaf.group ?? fallbackGrp
      const last = out[out.length - 1]
      if (!last || last.title !== grp) {
        out.push({ title: grp, items: [leaf] })
      } else {
        last.items.push(leaf)
      }
    }
    for (const it of module.items) {
      const leafList = it.children ?? [it]
      for (const leaf of leafList) {
        pushLeaf(leaf, it.children ? it.label : undefined)
      }
    }
    if (module.title === '资源管理' && extraCrdLeaves.length > 0) {
      for (const crdLeaf of extraCrdLeaves) {
        pushLeaf(crdLeaf, '扩展资源')
      }
    }
    return out
  }, [module, extraCrdLeaves])

  // 选中项由 nav.tsx 统一裁决（含详情页 / 新建页回落到所属列表）
  const selectedKey = activeNavItem(
    location.pathname,
    location.search,
    module.title === '资源管理' ? extraCrdLeaves : [],
    filteredModules,
  ).to

  return (
    <aside
      className="cds-app-sider motion-reduce:transition-none"
      data-collapsed={collapsed ? 'true' : 'false'}
      style={{
        flex: 'none',
        width: collapsed ? 52 : 208,
        minWidth: collapsed ? 52 : 208,
        maxWidth: collapsed ? 52 : 208,
        background: 'var(--cds-surface-0)',
        borderRight: 'var(--cds-ring-hairline) solid var(--cds-border)',
        height: 'calc(100vh - var(--cds-topnav-h, 48px))',
        position: 'sticky',
        top: 'var(--cds-topnav-h, 48px)',
        overflow: 'hidden',
        transition:
          'width var(--cds-dur-base) var(--cds-ease-expand), min-width var(--cds-dur-base) var(--cds-ease-expand), max-width var(--cds-dur-base) var(--cds-ease-expand)',
      }}
    >
      <div style={{ display: 'flex', flexDirection: 'column', height: '100%' }}>
        <div style={{ position: 'relative', flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' }}>
          <ProgressiveBlur
            direction="top"
            blurLayers={4}
            blurIntensity={0.45}
            style={{
              position: 'absolute',
              top: 0,
              left: 0,
              right: 0,
              height: 18,
              zIndex: 2,
              background: 'linear-gradient(to bottom, var(--cds-surface-0), transparent)',
            }}
          />
          <LayoutGroup id="sidebar">
          <nav
            aria-label={`${module.title}导航`}
            style={{
              flex: 1,
              minHeight: 0,
              overflowY: 'auto',
              overflowX: 'hidden',
              overscrollBehavior: 'contain',
              scrollbarWidth: 'thin',
              padding: collapsed ? '8px 6px 16px' : '8px 8px 18px',
            }}
          >
          {groups.map((grp, gIdx) => (
            <div key={grp.title ?? `__grp_${gIdx}`} style={{ marginBottom: grp.title ? 4 : 0 }}>
              {grp.title && (
                <>
                  {gIdx > 0 && (
                    <div
                      className="cds-grid-collapse motion-reduce:transition-none"
                      data-open={collapsed ? 'true' : 'false'}
                    >
                      <div className="cds-grid-collapse-inner">
                        <div
                          style={{
                            height: 'var(--cds-ring-hairline, 1px)',
                            background: 'var(--cds-border-subtle)',
                            margin: '6px 6px',
                          }}
                        />
                      </div>
                    </div>
                  )}
                  <div
                    className="cds-grid-collapse motion-reduce:transition-none"
                    data-open={collapsed ? 'false' : 'true'}
                  >
                    <div className="cds-grid-collapse-inner">
                      <div
                        className="transition-transform duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none"
                        style={{
                          fontSize: 11,
                          fontWeight: 'var(--cds-wght-semibold, 580)',
                          color: 'var(--cds-text-muted)',
                          letterSpacing: '0.03em',
                          lineHeight: '16px',
                          padding: gIdx === 0 ? '4px 10px 4px' : '10px 10px 4px',
                          userSelect: 'none',
                          whiteSpace: 'nowrap',
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          transform: collapsed ? 'translateX(-4px)' : 'translateX(0)',
                        }}
                      >
                        {grp.title}
                      </div>
                    </div>
                  </div>
                </>
              )}
              <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
                {grp.items.map((item) => {
                  const selected = item.to === selectedKey
                  const btn = (
                    <button
                      key={item.to}
                      type="button"
                      onClick={() => navigate(item.to)}
                      aria-current={selected ? 'page' : undefined}
                      className={selected ? 'cds-btn-squish' : 'cds-btn-squish cds-hover-ghost'}
                      style={{
                        position: 'relative',
                        isolation: 'isolate',
                        overflow: 'hidden',
                        width: '100%',
                        height: 32,
                        // 折叠时 nav 左右 padding=6px、button 左 padding=12px → 图标左沿恒在 18px（52px 居中：18+16+18），
                        // 与展开时（nav 8px + button 10px = 18px）零像素偏移对齐，折叠/展开期间图标稳定不动
                        padding: collapsed ? '0 0 0 12px' : '0 10px',
                        borderRadius: 'var(--cds-radius, 8px)',
                        border: 'none',
                        background: 'transparent',
                        color: selected ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                        fontWeight: selected
                          ? 'var(--cds-wght-semibold, 580)'
                          : 'var(--cds-wght-regular, 400)',
                        fontSize: 13,
                        fontFamily: 'var(--font-anthropic-sans)',
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'flex-start',
                        gap: 9,
                        cursor: 'pointer',
                        textAlign: 'left',
                      }}
                    >
                      {selected && (
                        <motion.span
                          layoutId="sidebar-active-pill"
                          transition={SPRING_NAV}
                          style={{
                            position: 'absolute',
                            inset: 0,
                            zIndex: -1,
                            borderRadius: 'var(--cds-radius, 8px)',
                            background: 'var(--cds-surface-3)',
                            boxShadow: 'var(--cds-pill-active-shadow)',
                          }}
                        />
                      )}
                      {item.icon && (
                        <span
                          style={{
                            fontSize: 14,
                            width: 16,
                            height: 16,
                            display: 'inline-flex',
                            alignItems: 'center',
                            justifyContent: 'center',
                            flexShrink: 0,
                            color: selected ? 'var(--cds-interact)' : 'var(--cds-text-tertiary)',
                            transition: 'color var(--cds-dur-snap) ease',
                          }}
                        >
                          {renderNavIcon(item.icon, selected)}
                        </span>
                      )}
                      <span
                        className="transition-[opacity,transform] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none"
                        style={{
                          flex: 1,
                          minWidth: 0,
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                          opacity: collapsed ? 0 : 1,
                          transform: collapsed ? 'translateX(-4px)' : 'translateX(0)',
                          pointerEvents: collapsed ? 'none' : undefined,
                        }}
                      >
                        {item.label}
                      </span>
                    </button>
                  )
                  return collapsed ? (
                    <SimpleTooltip
                      key={item.to}
                      side="right"
                      title={grp.title ? `${grp.title} · ${item.label}` : item.label}
                      delay={80}
                    >
                      {btn}
                    </SimpleTooltip>
                  ) : (
                    btn
                  )
                })}
              </div>
            </div>
          ))}
          </nav>
          </LayoutGroup>
          <ProgressiveBlur
            direction="bottom"
            blurLayers={4}
            blurIntensity={0.45}
            style={{
              position: 'absolute',
              bottom: 0,
              left: 0,
              right: 0,
              height: 22,
              zIndex: 2,
              background: 'linear-gradient(to top, var(--cds-surface-0), transparent)',
            }}
          />
        </div>
        <div
          style={{
            flex: 'none',
            padding: '6px 8px',
            borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            display: 'flex',
            justifyContent: collapsed ? 'center' : 'flex-end',
          }}
        >
          <CdsButton
            size="icon"
            variant="ghost"
            aria-label={collapsed ? '展开侧栏' : '收起侧栏'}
            onClick={toggleCollapsed}
            title={collapsed ? '展开侧栏' : '收起侧栏'}
            icon={
              collapsed ? (
                <PanelLeftOpen size={14} />
              ) : (
                <PanelLeftClose size={14} />
              )
            }
          />
        </div>
      </div>
    </aside>
  )
}

/** 窄屏 (<640px) 横向模块子导航条：当左侧栏在手机端自动收起时保持二级页面一键可达 */
export function MobileSubNav() {
  const location = useLocation()
  const navigate = useNavigate()
  const filteredModules = useFilteredNavModules()
  const { favorites } = useCrdFavorites()
  const extraCrdLeaves: NavItem[] = useMemo(
    () => buildFavoriteCrdLeaves(favorites, false),
    [favorites],
  )
  const module = activeModule(location.pathname, location.search, extraCrdLeaves, filteredModules)
  const activeExtra = module.title === '资源管理' ? extraCrdLeaves : []
  const selectedKey = activeNavItem(location.pathname, location.search, activeExtra, filteredModules).to
  const scrollerRef = useRef<HTMLElement>(null)

  const leaves = useMemo(() => {
    const out: NavItem[] = []
    for (const it of module.items) {
      if (it.children) out.push(...it.children)
      else out.push(it)
    }
    if (module.title === '资源管理' && extraCrdLeaves.length > 0) {
      out.push(...extraCrdLeaves)
    }
    return out
  }, [module, extraCrdLeaves])

  useLayoutEffect(() => {
    revealActiveNavChip(scrollerRef.current)
  }, [location.pathname, location.search])

  if (leaves.length <= 1) return null

  return (
    <nav
      ref={scrollerRef}
      className="cds-mobile-subnav cds-hscroll-fade"
      aria-label={`${module.title}子页面导航`}
    >
      <AnimatedBackground
        layoutGroupId="sidebar-mobile"
        value={selectedKey}
        className="rounded-full shadow-[var(--cds-pill-active-shadow)]"
      >
        {leaves.map((item) => {
          const selected = item.to === selectedKey
          return (
            <button
              key={item.to}
              type="button"
              data-id={item.to}
              data-nav-active={selected ? 'true' : undefined}
              onClick={() => navigate(item.to)}
              aria-current={selected ? 'page' : undefined}
              style={{
                position: 'relative',
                height: 28,
                padding: '0 11px',
                borderRadius: 999,
                border: 'none',
                background: 'transparent',
                color: selected ? 'var(--cds-text-primary)' : 'var(--cds-text-tertiary)',
                fontWeight: selected ? 600 : 400,
                fontSize: 13,
                fontFamily: 'inherit',
                whiteSpace: 'nowrap',
                cursor: 'pointer',
                flexShrink: 0,
                transition: 'color var(--cds-dur-snap) var(--cds-ease-swift)',
              }}
            >
              {item.label}
            </button>
          )
        })}
      </AnimatedBackground>
    </nav>
  )
}

