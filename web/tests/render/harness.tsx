import './setup.ts'
import { act, createElement, type ReactElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

export interface Mounted {
  container: HTMLElement
  root: Root
  unmount: () => void
}

const activeRoots = new Set<Root>()

/** 挂载并等待 effect 与 Base UI 的异步定位（全部包在 act 里）。 */
export async function mount(ui: ReactElement): Promise<Mounted> {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  activeRoots.add(root)
  await act(async () => {
    root.render(ui)
  })
  return {
    container,
    root,
    unmount: () => {
      if (activeRoots.delete(root)) {
        act(() => root.unmount())
      }
      container.remove()
    },
  }
}

/** 每个测试结束（含失败）后卸载遗留 React 根节点并清空 document.body，防止后台定时器泄漏与 DOM 污染。 */
export function cleanupDom(): void {
  const roots = [...activeRoots]
  activeRoots.clear()
  if (roots.length > 0) {
    act(() => {
      for (const root of roots) {
        try {
          root.unmount()
        } catch {
          // Ignore teardown errors for already-detached roots during cleanup.
        }
      }
    })
  }
  document.body.innerHTML = ''
}

export async function flush(ms = 0): Promise<void> {
  await act(async () => {
    await new Promise((r) => setTimeout(r, ms))
  })
}

export async function click(el: Element | null): Promise<void> {
  if (!el) throw new Error('click: element not found')
  await act(async () => {
    el.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('pointerup', { bubbles: true }))
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
    ;(el as HTMLElement).click()
  })
}

export async function key(el: Element | Document, k: string, init: KeyboardEventInit = {}): Promise<void> {
  await act(async () => {
    el.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }))
    el.dispatchEvent(new KeyboardEvent('keyup', { key: k, bubbles: true, cancelable: true, ...init }))
  })
}

/** 在 document（含 Portal）里按 CSS 选择器取元素 */
export const q = (sel: string) => document.querySelector(sel)
export const qa = (sel: string) => [...document.querySelectorAll(sel)]
export { act, createElement }
