import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { Terminal } from '@xterm/xterm'
import {
  bindTerminalClipboard,
  canUseDirectClipboardRead,
  classifyTerminalKeyEvent,
  isMacPlatform,
  pasteTextIntoTerminal,
  readSystemClipboard,
  resolveRightClickMode,
  writeTerminalClipboard,
} from '../src/lib/terminalClipboard.ts'
import type { TerminalKeyEventLike } from '../src/lib/terminalClipboard.ts'

function keyEvent(overrides: Partial<TerminalKeyEventLike> = {}): TerminalKeyEventLike {
  return {
    type: 'keydown',
    key: '',
    code: '',
    keyCode: 0,
    ctrlKey: false,
    shiftKey: false,
    altKey: false,
    metaKey: false,
    isComposing: false,
    ...overrides,
  }
}

type ListenerEntry = { handler: (ev: unknown) => void; capture: boolean }

class FakeEventTarget {
  private listeners = new Map<string, ListenerEntry[]>()

  addEventListener(type: string, handler: (ev: unknown) => void, options?: boolean | AddEventListenerOptions): void {
    const capture = typeof options === 'boolean' ? options : Boolean(options?.capture)
    const list = this.listeners.get(type) ?? []
    list.push({ handler, capture })
    this.listeners.set(type, list)
  }

  removeEventListener(
    type: string,
    handler: (ev: unknown) => void,
    options?: boolean | EventListenerOptions,
  ): void {
    const capture = typeof options === 'boolean' ? options : Boolean(options?.capture)
    const list = this.listeners.get(type) ?? []
    this.listeners.set(
      type,
      list.filter((item) => item.handler !== handler || item.capture !== capture),
    )
  }

  dispatch(type: string, ev: Record<string, unknown>, captureOnly?: boolean): void {
    const list = [...(this.listeners.get(type) ?? [])]
    for (const item of list) {
      if (captureOnly !== undefined && item.capture !== captureOnly) continue
      item.handler(ev)
    }
  }

  listenerCount(type: string): number {
    return (this.listeners.get(type) ?? []).length
  }
}

function flushMicrotasks(): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, 0))
}

async function withMockEnv(
  env: {
    isSecureContext: boolean
    platform?: string
    readText?: () => Promise<string>
    writeText?: (text: string) => Promise<void>
    execCommand?: (cmd: string) => boolean
    permissionState?: PermissionState
    permissionThrow?: boolean
  },
  fn: (ctx: { winTarget: FakeEventTarget; permListeners: Array<() => void> }) => Promise<void>,
): Promise<void> {
  const g = globalThis as Record<string, unknown>
  const origWindowDesc = Object.getOwnPropertyDescriptor(g, 'window')
  const origNavDesc = Object.getOwnPropertyDescriptor(g, 'navigator')
  const origDocDesc = Object.getOwnPropertyDescriptor(g, 'document')

  const winTarget = new FakeEventTarget()
  const permListeners: Array<() => void> = []

  const mockWindow = {
    isSecureContext: env.isSecureContext,
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    setTimeout: globalThis.setTimeout.bind(globalThis),
    clearTimeout: globalThis.clearTimeout.bind(globalThis),
  }

  const mockPermissions =
    env.permissionThrow
      ? {
          query: () => {
            throw new TypeError('not supported')
          },
        }
      : env.permissionState
        ? {
            query: async () => ({
              state: env.permissionState,
              addEventListener: (_: string, cb: () => void) => permListeners.push(cb),
              removeEventListener: (_: string, cb: () => void) => {
                const idx = permListeners.indexOf(cb)
                if (idx >= 0) permListeners.splice(idx, 1)
              },
            }),
          }
        : undefined

  const mockNavigator = {
    platform: env.platform ?? 'Win32',
    userAgent: env.platform ?? 'Win32',
    clipboard:
      env.readText || env.writeText
        ? {
            readText: env.readText,
            writeText: env.writeText,
          }
        : undefined,
    permissions: mockPermissions,
  }

  const createdNodes: Array<Record<string, unknown>> = []
  const mockDocument = {
    body: {
      appendChild: (node: Record<string, unknown>) => {
        createdNodes.push(node)
      },
    },
    createElement: () => {
      const node: Record<string, unknown> = {
        value: '',
        style: {},
        setAttribute: () => {},
        select: () => {},
        setSelectionRange: () => {},
        remove: () => {
          const i = createdNodes.indexOf(node)
          if (i >= 0) createdNodes.splice(i, 1)
        },
      }
      return node
    },
    execCommand: (cmd: string) => (env.execCommand ? env.execCommand(cmd) : true),
  }

  Object.defineProperty(g, 'window', { configurable: true, writable: true, value: mockWindow })
  Object.defineProperty(g, 'navigator', { configurable: true, writable: true, value: mockNavigator })
  Object.defineProperty(g, 'document', { configurable: true, writable: true, value: mockDocument })

  try {
    await fn({ winTarget, permListeners })
  } finally {
    if (origWindowDesc) Object.defineProperty(g, 'window', origWindowDesc)
    else delete g.window
    if (origNavDesc) Object.defineProperty(g, 'navigator', origNavDesc)
    else delete g.navigator
    if (origDocDesc) Object.defineProperty(g, 'document', origDocDesc)
    else delete g.document
  }
}

function createMockTerminal() {
  let selection = ''
  let customKeyHandler: ((e: KeyboardEvent) => boolean) | null = null
  const pastedTexts: string[] = []
  let focusCalls = 0
  let clearSelectionCalls = 0
  const classListSet = new Set<string>()

  const textareaTarget = new FakeEventTarget()
  const textarea = Object.assign(textareaTarget, {
    value: '',
    style: { width: '0px', height: '0px', left: '0px', top: '0px', zIndex: '-5' },
    focusCalls: 0,
    selectCalls: 0,
    focus: () => {
      textarea.focusCalls += 1
    },
    select: () => {
      textarea.selectCalls += 1
    },
    setSelectionRange: () => {},
  })

  const screenEl = {
    getBoundingClientRect: () => ({ left: 100, top: 200, width: 800, height: 400 }),
  }

  const containerTarget = new FakeEventTarget()
  const container = Object.assign(containerTarget, {
    querySelector: (sel: string) => (sel === '.xterm-screen' ? screenEl : null),
    getBoundingClientRect: () => ({ left: 100, top: 200, width: 800, height: 400 }),
  })

  const term = {
    textarea,
    element: {
      classList: {
        contains: (cls: string) => classListSet.has(cls),
      },
      getBoundingClientRect: () => ({ left: 100, top: 200, width: 800, height: 400 }),
    },
    hasSelection: () => selection.length > 0,
    getSelection: () => selection,
    clearSelection: () => {
      clearSelectionCalls += 1
      selection = ''
    },
    focus: () => {
      focusCalls += 1
    },
    paste: (text: string) => {
      pastedTexts.push(text)
    },
    attachCustomKeyEventHandler: (fn: (e: KeyboardEvent) => boolean) => {
      customKeyHandler = fn
    },
  }

  return {
    container: container as unknown as HTMLElement & FakeEventTarget,
    term: term as unknown as Terminal,
    textarea,
    classListSet,
    setSelection: (s: string) => {
      selection = s
    },
    getPastedTexts: () => pastedTexts,
    getFocusCalls: () => focusCalls,
    getClearSelectionCalls: () => clearSelectionCalls,
    runKeyHandler: (ev: Partial<TerminalKeyEventLike> & { preventDefault?: () => void }) => {
      assert.ok(customKeyHandler, 'customKeyHandler must be registered')
      const full = {
        preventDefault: () => {},
        ...keyEvent(ev),
      } as unknown as KeyboardEvent
      return customKeyHandler(full)
    },
  }
}

describe('isMacPlatform', () => {
  it('recognizes macOS / iPadOS platforms and excludes Windows/Linux', () => {
    assert.equal(isMacPlatform('MacIntel'), true)
    assert.equal(isMacPlatform('MacPPC'), true)
    assert.equal(isMacPlatform('iPad'), true)
    assert.equal(isMacPlatform('Win32'), false)
    assert.equal(isMacPlatform('Linux x86_64'), false)
  })
})

describe('classifyTerminalKeyEvent', () => {
  it('routes Ctrl+V / Ctrl+Shift+V / CapsLock / CN-IME-idle V to native-paste on Win/Linux', () => {
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'v', code: 'KeyV', keyCode: 86 }), {
        isMac: false,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ type: 'keyup', ctrlKey: true, key: 'V', code: 'KeyV', keyCode: 86 }), {
        isMac: false,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, shiftKey: true, key: 'V', code: 'KeyV', keyCode: 86 }), {
        isMac: false,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'Process', code: 'KeyV', keyCode: 229 }), {
        isMac: false,
        hasSelection: false,
      }),
      'native-paste',
    )
  })

  it('passes through active IME composition and non-paste control chords', () => {
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'v', code: 'KeyV', keyCode: 86, isComposing: true }), {
        isMac: false,
        hasSelection: false,
      }),
      'pass-to-xterm',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'd', code: 'KeyD', keyCode: 68 }), {
        isMac: false,
        hasSelection: false,
      }),
      'pass-to-xterm',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'k', code: 'KeyK', keyCode: 75 }), {
        isMac: false,
        hasSelection: false,
      }),
      'pass-to-xterm',
    )
  })

  it('supports Shift+Insert across platforms and Cmd+V on Mac while keeping Ctrl+V for readline on Mac', () => {
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ shiftKey: true, key: 'Insert', code: 'Insert', keyCode: 45 }), {
        isMac: false,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ shiftKey: true, key: 'Insert', code: 'Insert', keyCode: 45 }), {
        isMac: true,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ metaKey: true, key: 'v', code: 'KeyV', keyCode: 86 }), {
        isMac: true,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ metaKey: true, shiftKey: true, key: 'V', code: 'KeyV', keyCode: 86 }), {
        isMac: true,
        hasSelection: false,
      }),
      'native-paste',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'v', code: 'KeyV', keyCode: 86 }), {
        isMac: true,
        hasSelection: false,
      }),
      'pass-to-xterm',
    )
  })

  it('copies on Ctrl+C / Ctrl+Shift+C / Ctrl+Insert only when selection exists on non-Mac', () => {
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'c', code: 'KeyC', keyCode: 67 }), {
        isMac: false,
        hasSelection: true,
      }),
      'copy-selection',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ type: 'keyup', ctrlKey: true, key: 'c', code: 'KeyC', keyCode: 67 }), {
        isMac: false,
        hasSelection: true,
      }),
      'ignore-non-keydown',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'c', code: 'KeyC', keyCode: 67 }), {
        isMac: false,
        hasSelection: false,
      }),
      'pass-to-xterm',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, shiftKey: true, key: 'C', code: 'KeyC', keyCode: 67 }), {
        isMac: false,
        hasSelection: true,
      }),
      'copy-selection',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'Insert', code: 'Insert', keyCode: 45 }), {
        isMac: false,
        hasSelection: true,
      }),
      'copy-selection',
    )
    assert.equal(
      classifyTerminalKeyEvent(keyEvent({ ctrlKey: true, key: 'c', code: 'KeyC', keyCode: 67 }), {
        isMac: true,
        hasSelection: true,
      }),
      'pass-to-xterm',
    )
  })
})

describe('resolveRightClickMode', () => {
  it('chooses native-context-menu on HTTP, denied permission, missing API, or Shift+RightClick', () => {
    assert.equal(
      resolveRightClickMode({
        isSecureContext: false,
        hasAsyncClipboardRead: false,
        permissionState: 'unknown',
        shiftKey: false,
      }),
      'native-context-menu',
    )
    assert.equal(
      resolveRightClickMode({
        isSecureContext: true,
        hasAsyncClipboardRead: true,
        permissionState: 'denied',
        shiftKey: false,
      }),
      'native-context-menu',
    )
    assert.equal(
      resolveRightClickMode({
        isSecureContext: true,
        hasAsyncClipboardRead: true,
        permissionState: 'granted',
        shiftKey: true,
      }),
      'native-context-menu',
    )
  })

  it('chooses direct-async-paste on HTTPS with Clipboard readText when not denied', () => {
    assert.equal(
      resolveRightClickMode({
        isSecureContext: true,
        hasAsyncClipboardRead: true,
        permissionState: 'prompt',
        shiftKey: false,
      }),
      'direct-async-paste',
    )
    assert.equal(
      resolveRightClickMode({
        isSecureContext: true,
        hasAsyncClipboardRead: true,
        permissionState: 'granted',
        shiftKey: false,
      }),
      'direct-async-paste',
    )
  })

  it('respects mouse tracking apps unless Shift is held', () => {
    assert.equal(
      resolveRightClickMode({
        isSecureContext: true,
        hasAsyncClipboardRead: true,
        permissionState: 'granted',
        shiftKey: false,
        mouseTrackingActive: true,
      }),
      'pass-to-terminal-app',
    )
    assert.equal(
      resolveRightClickMode({
        isSecureContext: false,
        hasAsyncClipboardRead: false,
        permissionState: 'unknown',
        shiftKey: true,
        mouseTrackingActive: true,
      }),
      'native-context-menu',
    )
  })
})

describe('clipboard read/write and paste helpers', () => {
  it('normalizes CRLF before invoking term.paste', () => {
    const mock = createMockTerminal()
    pasteTextIntoTerminal(mock.term, 'line1\r\nline2\nline3')
    assert.deepEqual(mock.getPastedTexts(), ['line1\nline2\nline3'])
  })

  it('returns unavailable on HTTP without falling back to stale memory', async () => {
    await withMockEnv({ isSecureContext: false }, async () => {
      assert.equal(canUseDirectClipboardRead(), false)
      assert.deepEqual(await readSystemClipboard(), { status: 'unavailable' })
    })
  })

  it('distinguishes ok, empty, and denied on HTTPS clipboard read', async () => {
    await withMockEnv({ isSecureContext: true, readText: async () => 'kubectl get pods' }, async () => {
      assert.equal(canUseDirectClipboardRead(), true)
      assert.deepEqual(await readSystemClipboard(), { status: 'ok', text: 'kubectl get pods' })
    })
    await withMockEnv({ isSecureContext: true, readText: async () => '' }, async () => {
      assert.deepEqual(await readSystemClipboard(), { status: 'empty' })
    })
    await withMockEnv(
      {
        isSecureContext: true,
        readText: async () => {
          throw new Error('NotAllowedError')
        },
      },
      async () => {
        assert.deepEqual(await readSystemClipboard(), { status: 'denied' })
      },
    )
  })

  it('returns true/false accurately from writeTerminalClipboard across HTTP and HTTPS', async () => {
    let focusRestored = 0
    await withMockEnv({ isSecureContext: false, execCommand: () => false }, async () => {
      const ok = await writeTerminalClipboard('hello', () => {
        focusRestored += 1
      })
      assert.equal(ok, false)
      assert.equal(focusRestored, 1)
    })

    let written = ''
    await withMockEnv(
      {
        isSecureContext: true,
        writeText: async (text) => {
          written = text
        },
      },
      async () => {
        const ok = await writeTerminalClipboard('pod-xyz')
        assert.equal(ok, true)
        assert.equal(written, 'pod-xyz')
      },
    )
  })
})

describe('bindTerminalClipboard behavior', () => {
  it('allows native paste on Ctrl+V without preventDefault or double-pasting', async () => {
    await withMockEnv({ isSecureContext: false }, async () => {
      const mock = createMockTerminal()
      mock.setSelection('old-sel')
      const pastedEvents: number[] = []
      const unbind = bindTerminalClipboard(mock.container, mock.term, {
        onPasted: (n) => pastedEvents.push(n),
      })

      let prevented = false
      const allowXterm = mock.runKeyHandler({
        ctrlKey: true,
        key: 'v',
        code: 'KeyV',
        keyCode: 86,
        preventDefault: () => {
          prevented = true
        },
      })
      assert.equal(allowXterm, false)
      assert.equal(prevented, false)
      assert.deepEqual(mock.getPastedTexts(), [])

      mock.container.dispatch('paste', {
        clipboardData: { getData: (fmt: string) => (fmt === 'text/plain' ? 'external-cmd' : '') },
      })
      assert.deepEqual(pastedEvents, [12])
      assert.equal(mock.getClearSelectionCalls(), 1)
      // 绝不重复调用 term.paste（由 xterm 内置 handlePasteEvent 投递）
      assert.deepEqual(mock.getPastedTexts(), [])

      unbind()
    })
  })

  it('copies selection on Ctrl+C and restores SIGINT on the next Ctrl+C', async () => {
    let copiedText = ''
    await withMockEnv(
      {
        isSecureContext: true,
        writeText: async (t) => {
          copiedText = t
        },
      },
      async () => {
        const mock = createMockTerminal()
        mock.setSelection('kubectl logs')
        const copiedCounts: number[] = []
        const unbind = bindTerminalClipboard(mock.container, mock.term, {
          onCopied: (n) => copiedCounts.push(n),
        })

        let prevented = false
        const firstPass = mock.runKeyHandler({
          ctrlKey: true,
          key: 'c',
          code: 'KeyC',
          keyCode: 67,
          preventDefault: () => {
            prevented = true
          },
        })
        await flushMicrotasks()
        assert.equal(firstPass, false)
        assert.equal(prevented, true)
        assert.equal(copiedText, 'kubectl logs')
        assert.deepEqual(copiedCounts, [12])
        assert.equal(mock.getClearSelectionCalls(), 1)

        // 选区已清，再次 Ctrl+C 应交还 xterm 发送 SIGINT
        const secondPass = mock.runKeyHandler({
          ctrlKey: true,
          key: 'c',
          code: 'KeyC',
          keyCode: 67,
        })
        assert.equal(secondPass, true)

        unbind()
      },
    )
  })

  it('positions textarea and preserves native context menu under HTTP without stale fallback', async () => {
    await withMockEnv({ isSecureContext: false }, async () => {
      const mock = createMockTerminal()
      const deniedCalls: number[] = []
      const unbind = bindTerminalClipboard(mock.container, mock.term, {
        onPasteDenied: () => deniedCalls.push(1),
      })

      mock.container.dispatch('mousedown', { button: 2, clientX: 150, clientY: 260, shiftKey: false }, true)
      assert.equal(mock.textarea.style.width, '20px')
      assert.equal(mock.textarea.style.height, '20px')
      assert.equal(mock.textarea.style.zIndex, '1000')
      assert.equal(mock.textarea.style.left, '40px')
      assert.equal(mock.textarea.style.top, '50px')
      assert.equal(mock.textarea.focusCalls, 1)

      let prevented = false
      let stopped = false
      mock.container.dispatch(
        'contextmenu',
        {
          shiftKey: false,
          preventDefault: () => {
            prevented = true
          },
          stopPropagation: () => {
            stopped = true
          },
        },
        true,
      )
      assert.equal(prevented, false)
      assert.equal(stopped, false)
      assert.deepEqual(deniedCalls, [])

      // 粘贴后通过微任务自动复位 textarea
      mock.container.dispatch(
        'paste',
        { clipboardData: { getData: () => 'from-outside' } },
        true,
      )
      await flushMicrotasks()
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.style.width, '0px')

      unbind()
    })
  })

  it('direct-pastes fresh OS clipboard on HTTPS and downgrades to native menu if permission is denied', async () => {
    let clipboardVal = 'fresh-https-text'
    let shouldReject = false
    await withMockEnv(
      {
        isSecureContext: true,
        permissionState: 'prompt',
        readText: async () => {
          if (shouldReject) throw new Error('NotAllowedError')
          return clipboardVal
        },
      },
      async () => {
        const mock = createMockTerminal()
        const pasted: number[] = []
        const empties: number[] = []
        const denied: number[] = []
        const unbind = bindTerminalClipboard(mock.container, mock.term, {
          onPasted: (n) => pasted.push(n),
          onClipboardEmpty: () => empties.push(1),
          onPasteDenied: () => denied.push(1),
        })
        await flushMicrotasks()

        // 1. 首次 HTTPS 右键直接读取外部最新内容
        let prevented = false
        mock.container.dispatch(
          'contextmenu',
          {
            shiftKey: false,
            preventDefault: () => {
              prevented = true
            },
            stopPropagation: () => {},
          },
          true,
        )
        await flushMicrotasks()
        assert.equal(prevented, true)
        assert.deepEqual(mock.getPastedTexts(), ['fresh-https-text'])
        assert.deepEqual(pasted, [16])

        // 2. 剪贴板清空时触发 onClipboardEmpty，绝不回退旧内容
        clipboardVal = ''
        mock.container.dispatch(
          'contextmenu',
          { shiftKey: false, preventDefault: () => {}, stopPropagation: () => {} },
          true,
        )
        await flushMicrotasks()
        assert.deepEqual(empties, [1])
        assert.deepEqual(mock.getPastedTexts(), ['fresh-https-text'])

        // 3. 权限拒绝后触发 onPasteDenied 并自动将下次右键降级为原生菜单
        shouldReject = true
        mock.container.dispatch(
          'contextmenu',
          { shiftKey: false, preventDefault: () => {}, stopPropagation: () => {} },
          true,
        )
        await flushMicrotasks()
        assert.deepEqual(denied, [1])

        // 4. 下一次右键放行原生菜单并预定位 textarea
        mock.container.dispatch('mousedown', { button: 2, clientX: 120, clientY: 230, shiftKey: false }, true)
        assert.equal(mock.textarea.style.zIndex, '1000')
        let nextPrevented = false
        mock.container.dispatch(
          'contextmenu',
          {
            shiftKey: false,
            preventDefault: () => {
              nextPrevented = true
            },
            stopPropagation: () => {},
          },
          true,
        )
        assert.equal(nextPrevented, false)

        unbind()
      },
    )
  })

  it('cleans up all listeners and resets custom key handler on unbind', async () => {
    await withMockEnv({ isSecureContext: true, permissionThrow: true }, async ({ winTarget }) => {
      const mock = createMockTerminal()
      const unbind = bindTerminalClipboard(mock.container, mock.term)
      assert.equal(mock.container.listenerCount('mousedown'), 1)
      assert.equal(mock.container.listenerCount('keydown'), 1)
      assert.equal(mock.container.listenerCount('copy'), 1)
      assert.equal(mock.container.listenerCount('paste'), 1)
      assert.equal(mock.container.listenerCount('contextmenu'), 1)
      assert.equal(mock.textarea.listenerCount('blur'), 1)
      assert.equal(winTarget.listenerCount('mousedown'), 1)
      assert.equal(winTarget.listenerCount('mouseup'), 1)

      unbind()
      assert.equal(mock.container.listenerCount('mousedown'), 0)
      assert.equal(mock.container.listenerCount('keydown'), 0)
      assert.equal(mock.container.listenerCount('copy'), 0)
      assert.equal(mock.container.listenerCount('paste'), 0)
      assert.equal(mock.container.listenerCount('contextmenu'), 0)
      assert.equal(mock.textarea.listenerCount('blur'), 0)
      assert.equal(winTarget.listenerCount('mouseup'), 0)
      assert.equal(winTarget.listenerCount('mousedown'), 0)
      // customKeyHandler 已恢复为透传 true
      assert.equal(mock.runKeyHandler({ ctrlKey: true, key: 'v', code: 'KeyV', keyCode: 86 }), true)
    })
  })

  it('prevents and stops propagation in mouse-tracking mode unless Shift is held', async () => {
    await withMockEnv({ isSecureContext: true }, async () => {
      const mock = createMockTerminal()
      mock.classListSet.add('enable-mouse-events')
      const unbind = bindTerminalClipboard(mock.container, mock.term)

      // 未按 Shift：不预定位 textarea，contextmenu 阻止默认且截断冒泡给 xterm rightClickHandler
      mock.container.dispatch('mousedown', { button: 2, clientX: 140, clientY: 240, shiftKey: false }, true)
      assert.equal(mock.textarea.style.zIndex, '-5')

      let prevented = false
      let stopped = false
      mock.container.dispatch(
        'contextmenu',
        {
          shiftKey: false,
          preventDefault: () => {
            prevented = true
          },
          stopPropagation: () => {
            stopped = true
          },
        },
        true,
      )
      assert.equal(prevented, true)
      assert.equal(stopped, true)

      // 按住 Shift：强行放行原生右键菜单并预定位 textarea
      mock.container.dispatch('mousedown', { button: 2, clientX: 140, clientY: 240, shiftKey: true }, true)
      assert.equal(mock.textarea.style.zIndex, '1000')
      let shiftPrevented = false
      mock.container.dispatch(
        'contextmenu',
        {
          shiftKey: true,
          preventDefault: () => {
            shiftPrevented = true
          },
          stopPropagation: () => {},
        },
        true,
      )
      assert.equal(shiftPrevented, false)

      unbind()
    })
  })

  it('resets elevated textarea on copy, non-modifier keydown/Escape, blur, and capture mousedown', async () => {
    await withMockEnv({ isSecureContext: false }, async ({ winTarget }) => {
      const mock = createMockTerminal()
      const unbind = bindTerminalClipboard(mock.container, mock.term)

      const elevateWithSelection = () => {
        mock.setSelection('selected-pod-name')
        mock.container.dispatch('mousedown', { button: 2, clientX: 150, clientY: 250, shiftKey: false }, true)
        assert.equal(mock.textarea.style.zIndex, '1000')
        assert.equal(mock.textarea.value, 'selected-pod-name')
      }

      // 1. 原生菜单点「复制」触发 copy 事件后通过微任务复位
      elevateWithSelection()
      mock.container.dispatch('copy', {}, true)
      await flushMicrotasks()
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.value, '')

      // 2. 单独按 Shift 不复位；按 Escape 或中文 IME/普通键立即复位
      elevateWithSelection()
      mock.container.dispatch('keydown', { key: 'Shift' }, true)
      assert.equal(mock.textarea.style.zIndex, '1000')
      mock.container.dispatch('keydown', { key: 'Escape' }, true)
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.value, '')

      elevateWithSelection()
      mock.container.dispatch('keydown', { key: 'Process' }, true)
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.value, '')

      // 3. textarea blur 复位
      elevateWithSelection()
      mock.textarea.dispatch('blur', {})
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.value, '')

      // 4. 捕获阶段 window mousedown(button === 0) 复位（即使内层按钮 stopPropagation 也能清理）
      elevateWithSelection()
      winTarget.dispatch('mousedown', { button: 0 }, true)
      assert.equal(mock.textarea.style.zIndex, '-5')
      assert.equal(mock.textarea.value, '')

      unbind()
    })
  })

  it('supports left-drag auto-copy and guards restoreFocus after unbind', async () => {
    let copied = ''
    const resolvers: Array<() => void> = []
    await withMockEnv(
      {
        isSecureContext: true,
        writeText: (t) =>
          new Promise<void>((resolve) => {
            copied = t
            resolvers.push(resolve)
          }),
      },
      async ({ winTarget }) => {
        const mock = createMockTerminal()
        const copiedCounts: number[] = []
        const unbind = bindTerminalClipboard(mock.container, mock.term, {
          onCopied: (n) => copiedCounts.push(n),
        })

        // 1. 正常左键划选松开 16ms 后自动复制并聚焦终端
        mock.setSelection('auto-copied-line')
        mock.container.dispatch('mousedown', { button: 0, shiftKey: false }, true)
        winTarget.dispatch('mouseup', { button: 0 })
        await new Promise((r) => setTimeout(r, 30))
        assert.equal(copied, 'auto-copied-line')
        assert.equal(resolvers.length, 1)
        resolvers[0]()
        await flushMicrotasks()
        assert.deepEqual(copiedCounts, [16])
        assert.equal(mock.getFocusCalls(), 1)

        // 2. 异步 writeText 尚未 resolve 时触发 unbind：resolve 后不得调用 term.focus 或 onCopied
        mock.setSelection('late-copy')
        mock.container.dispatch('mousedown', { button: 0, shiftKey: false }, true)
        winTarget.dispatch('mouseup', { button: 0 })
        await new Promise((r) => setTimeout(r, 30))
        assert.equal(resolvers.length, 2)
        unbind()
        resolvers[1]()
        await flushMicrotasks()
        assert.deepEqual(copiedCounts, [16])
        assert.equal(mock.getFocusCalls(), 1)
      },
    )
  })
})
