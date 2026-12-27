/**
 * 侧栏收起的两套状态：
 * - preferenceCollapsed：用户偏好，只在宽屏切换时写入 localStorage（kubea_sider_collapsed）
 * - narrowExpanded：窄屏（max-width: 899px）下的临时展开，跨断点必须复位
 * 窄屏展示态 = !narrowExpanded；宽屏展示态 = preferenceCollapsed。
 */

export const SIDER_COLLAPSED_STORAGE_KEY = 'kubea_sider_collapsed'

/** 与历史 `window.innerWidth < 900` 对齐的视口查询。 */
export const SIDER_NARROW_QUERY = '(max-width: 899px)'

export interface SidebarCollapseState {
  narrow: boolean
  preferenceCollapsed: boolean
  narrowExpanded: boolean
}

export interface SidebarToggleResult extends SidebarCollapseState {
  /** null 表示本次不得写 localStorage */
  persist: boolean | null
}

export function readSidebarPreference(stored: string | null): boolean {
  return stored === 'true'
}

export function sidebarCollapsed(state: SidebarCollapseState): boolean {
  if (state.narrow) return !state.narrowExpanded
  return state.preferenceCollapsed
}

export function toggleSidebarCollapsed(state: SidebarCollapseState): SidebarToggleResult {
  if (state.narrow) {
    return {
      narrow: true,
      preferenceCollapsed: state.preferenceCollapsed,
      narrowExpanded: !state.narrowExpanded,
      persist: null,
    }
  }
  const preferenceCollapsed = !state.preferenceCollapsed
  return {
    narrow: false,
    preferenceCollapsed,
    narrowExpanded: false,
    persist: preferenceCollapsed,
  }
}

/** 跨过窄屏断点时丢掉临时展开，偏好原样保留。断点未变则返回原对象。 */
export function sidebarStateAfterBreakpoint(
  state: SidebarCollapseState,
  nextNarrow: boolean,
): SidebarCollapseState {
  if (state.narrow === nextNarrow) return state
  return {
    narrow: nextNarrow,
    preferenceCollapsed: state.preferenceCollapsed,
    narrowExpanded: false,
  }
}

const NAV_CHIP_FADE_PX = 28
const NAV_CHIP_EDGE_PX = 8

/** 路由变化时把选中页签滚进滑轨，并让出右缘渐隐。只改容器 scrollLeft。 */
export function revealActiveNavChip(container: HTMLElement | null): void {
  if (!container) return
  const active = container.querySelector<HTMLElement>('[data-nav-active="true"]')
  if (!active) return
  const bounds = container.getBoundingClientRect()
  const chip = active.getBoundingClientRect()
  if (chip.width > bounds.width - NAV_CHIP_FADE_PX || chip.left < bounds.left + NAV_CHIP_EDGE_PX) {
    container.scrollLeft -= bounds.left + NAV_CHIP_EDGE_PX - chip.left
    return
  }
  if (chip.right > bounds.right - NAV_CHIP_FADE_PX) {
    container.scrollLeft += chip.right - (bounds.right - NAV_CHIP_FADE_PX)
  }
}
