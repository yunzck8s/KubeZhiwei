import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  SIDER_COLLAPSED_STORAGE_KEY,
  SIDER_NARROW_QUERY,
  readSidebarPreference,
  sidebarCollapsed,
  sidebarStateAfterBreakpoint,
  toggleSidebarCollapsed,
} from '../src/lib/sidebarState.ts'

describe('sidebar collapse: viewport force vs user preference', () => {
  it('forces the sider collapsed on a narrow viewport', () => {
    assert.equal(SIDER_NARROW_QUERY, '(max-width: 899px)')
    assert.equal(SIDER_COLLAPSED_STORAGE_KEY, 'kubea_sider_collapsed')
    assert.equal(readSidebarPreference('true'), true)
    assert.equal(readSidebarPreference('false'), false)
    assert.equal(readSidebarPreference(null), false)

    assert.equal(
      sidebarCollapsed({ narrow: true, preferenceCollapsed: false, narrowExpanded: false }),
      true,
    )
    assert.equal(
      sidebarCollapsed({ narrow: true, preferenceCollapsed: true, narrowExpanded: false }),
      true,
    )
  })

  it('expands temporarily while the viewport stays narrow', () => {
    const opened = toggleSidebarCollapsed({
      narrow: true,
      preferenceCollapsed: true,
      narrowExpanded: false,
    })
    assert.equal(opened.narrowExpanded, true)
    assert.equal(opened.preferenceCollapsed, true)
    assert.equal(opened.persist, null)
    assert.equal(sidebarCollapsed(opened), false)

    const closed = toggleSidebarCollapsed(opened)
    assert.equal(closed.narrowExpanded, false)
    assert.equal(closed.preferenceCollapsed, true)
    assert.equal(closed.persist, null)
    assert.equal(sidebarCollapsed(closed), true)
  })

  it('restores the user preference when the viewport becomes wide and resets the temporary expand', () => {
    const opened = toggleSidebarCollapsed({
      narrow: true,
      preferenceCollapsed: false,
      narrowExpanded: false,
    })
    const wideOpen = sidebarStateAfterBreakpoint(opened, false)
    assert.equal(wideOpen.narrow, false)
    assert.equal(wideOpen.narrowExpanded, false)
    assert.equal(wideOpen.preferenceCollapsed, false)
    assert.equal(sidebarCollapsed(wideOpen), false)

    const wideClosed = sidebarStateAfterBreakpoint(
      { narrow: true, preferenceCollapsed: true, narrowExpanded: true },
      false,
    )
    assert.equal(wideClosed.preferenceCollapsed, true)
    assert.equal(wideClosed.narrowExpanded, false)
    assert.equal(sidebarCollapsed(wideClosed), true)

    const narrowAgain = sidebarStateAfterBreakpoint(wideOpen, true)
    assert.equal(narrowAgain.narrowExpanded, false)
    assert.equal(narrowAgain.preferenceCollapsed, false)
    assert.equal(sidebarCollapsed(narrowAgain), true)

    assert.equal(sidebarStateAfterBreakpoint(wideOpen, false), wideOpen)
  })

  it('does not emit a preference write when toggling on a narrow viewport', () => {
    const preferOpen = toggleSidebarCollapsed({
      narrow: true,
      preferenceCollapsed: false,
      narrowExpanded: false,
    })
    const preferClosed = toggleSidebarCollapsed({
      narrow: true,
      preferenceCollapsed: true,
      narrowExpanded: true,
    })
    assert.equal(preferOpen.persist, null)
    assert.equal(preferOpen.preferenceCollapsed, false)
    assert.equal(preferClosed.persist, null)
    assert.equal(preferClosed.preferenceCollapsed, true)

    const collapseWide = toggleSidebarCollapsed({
      narrow: false,
      preferenceCollapsed: false,
      narrowExpanded: false,
    })
    assert.equal(collapseWide.persist, true)
    assert.equal(collapseWide.preferenceCollapsed, true)
    assert.equal(sidebarCollapsed(collapseWide), true)

    const expandWide = toggleSidebarCollapsed(collapseWide)
    assert.equal(expandWide.persist, false)
    assert.equal(expandWide.preferenceCollapsed, false)
    assert.equal(String(expandWide.persist), 'false')
  })
})
