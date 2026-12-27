import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { copyTextToClipboard, legacyCopyToClipboard } from '../src/lib/clipboard.ts'

async function withMockDomEnv(
  env: {
    isSecureContext: boolean
    writeText?: (text: string) => Promise<void>
    execCommand?: (cmd: string) => boolean
  },
  fn: (state: { copiedText: string[]; execCalls: number; removed: boolean }) => Promise<void>,
): Promise<void> {
  const g = globalThis as Record<string, unknown>
  const origWindow = Object.getOwnPropertyDescriptor(g, 'window')
  const origNavigator = Object.getOwnPropertyDescriptor(g, 'navigator')
  const origDocument = Object.getOwnPropertyDescriptor(g, 'document')

  const state = { copiedText: [] as string[], execCalls: 0, removed: false }
  const createdTextarea = {
    value: '',
    style: {} as Record<string, string>,
    setAttribute: () => {},
    focus: () => {},
    select: () => {},
    setSelectionRange: () => {},
    remove: () => {
      state.removed = true
    },
  }

  Object.defineProperty(g, 'window', {
    configurable: true,
    value: { isSecureContext: env.isSecureContext },
  })
  Object.defineProperty(g, 'navigator', {
    configurable: true,
    value: env.writeText ? { clipboard: { writeText: env.writeText } } : {},
  })
  Object.defineProperty(g, 'document', {
    configurable: true,
    value: {
      activeElement: null,
      body: {
        appendChild: () => {},
      },
      createElement: () => createdTextarea,
      execCommand: (cmd: string) => {
        state.execCalls += 1
        state.copiedText.push(createdTextarea.value)
        return env.execCommand ? env.execCommand(cmd) : true
      },
    },
  })

  try {
    await fn(state)
  } finally {
    const restore = (key: string, desc?: PropertyDescriptor) => {
      if (desc) Object.defineProperty(g, key, desc)
      else delete g[key]
    }
    restore('window', origWindow)
    restore('navigator', origNavigator)
    restore('document', origDocument)
  }
}

describe('clipboard HTTP & secure context helper', () => {
  it('returns false immediately for empty text', async () => {
    const ok = await copyTextToClipboard('')
    assert.equal(ok, false)
    assert.equal(legacyCopyToClipboard(''), false)
  })

  it('uses navigator.clipboard.writeText in secure context', async () => {
    const written: string[] = []
    await withMockDomEnv(
      {
        isSecureContext: true,
        writeText: async (txt) => {
          written.push(txt)
        },
      },
      async (state) => {
        const ok = await copyTextToClipboard('kubectl get pods -A')
        assert.equal(ok, true)
        assert.deepEqual(written, ['kubectl get pods -A'])
        assert.equal(state.execCalls, 0)
      },
    )
  })

  it('falls back to execCommand when navigator.clipboard.writeText rejects', async () => {
    await withMockDomEnv(
      {
        isSecureContext: true,
        writeText: async () => {
          throw new DOMException('NotAllowedError')
        },
        execCommand: () => true,
      },
      async (state) => {
        const ok = await copyTextToClipboard('fallback-text')
        assert.equal(ok, true)
        assert.equal(state.execCalls, 1)
        assert.deepEqual(state.copiedText, ['fallback-text'])
        assert.equal(state.removed, true)
      },
    )
  })

  it('uses execCommand synchronously in non-secure HTTP context where navigator.clipboard is undefined', async () => {
    await withMockDomEnv(
      {
        isSecureContext: false,
        execCommand: () => true,
      },
      async (state) => {
        const ok = await copyTextToClipboard('10.0.0.11')
        assert.equal(ok, true)
        assert.equal(state.execCalls, 1)
        assert.deepEqual(state.copiedText, ['10.0.0.11'])
      },
    )
  })

  it('returns false when execCommand fails in HTTP context', async () => {
    await withMockDomEnv(
      {
        isSecureContext: false,
        execCommand: () => false,
      },
      async (state) => {
        const ok = await copyTextToClipboard('10.0.0.11')
        assert.equal(ok, false)
        assert.equal(state.execCalls, 1)
      },
    )
  })
})
