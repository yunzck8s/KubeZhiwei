import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, createElement, flush, mount, q, qa } from './harness.tsx'
import { MediaLightboxProvider } from '../../src/components/cds/MediaLightboxViewer.tsx'
import { MermaidDiagram } from '../../src/components/cds/MermaidDiagram.tsx'

const FLOWCHART_CODE = `flowchart LR
  A[Gateway] -->|HTTP| B[Service]
  B -.-> C{Health}`

const SEQUENCE_CODE = `sequenceDiagram
  participant U as User
  participant A as API
  U->>A: Request
  A-->>U: Response`

const DARK_VARS: Record<string, string> = {
  '--cds-surface-1': '#0E1117',
  '--cds-surface-2': '#151922',
  '--cds-surface-3': '#1C222E',
  '--cds-border': '#262E3D',
  '--cds-border-strong': '#384256',
  '--cds-text-primary': '#E8EDF5',
  '--cds-text-secondary': '#B2BCCB',
  '--cds-text-tertiary': '#8B96AA',
  '--cds-clay': '#D97757',
  '--font-cjk-sans-fallback': '"PingFang SC", "Microsoft YaHei"',
  '--font-anthropic-sans': '"Geist Variable", var(--font-cjk-sans-fallback), sans-serif',
}

const LIGHT_VARS: Record<string, string> = {
  '--cds-surface-1': '#F7F8FA',
  '--cds-surface-2': '#FFFFFF',
  '--cds-surface-3': '#EEF1F5',
  '--cds-border': '#DCE1E9',
  '--cds-border-strong': '#C4CCD9',
  '--cds-text-primary': '#0F172A',
  '--cds-text-secondary': '#334155',
  '--cds-text-tertiary': '#526074',
  '--cds-clay': '#c6613f',
  '--font-cjk-sans-fallback': '"PingFang SC", "Microsoft YaHei"',
  '--font-anthropic-sans': '"Geist Variable", var(--font-cjk-sans-fallback), sans-serif',
}

function applyRootVars(mode: 'dark' | 'light', vars: Record<string, string>): void {
  const root = document.documentElement
  root.setAttribute('data-mode', mode)
  for (const [k, v] of Object.entries(vars)) {
    root.style.setProperty(k, v)
  }
}

function resetRootVars(): void {
  const root = document.documentElement
  root.removeAttribute('data-mode')
  for (const k of Object.keys(DARK_VARS)) {
    root.style.removeProperty(k)
  }
}

function decodeSvgDataUrl(dataUrl: string): { raw: string; svg: SVGSVGElement } {
  const prefix = 'data:image/svg+xml;charset=utf-8,'
  assert.ok(dataUrl.startsWith(prefix), `expected utf-8 svg data url prefix, got: ${dataUrl.slice(0, 64)}`)
  const raw = decodeURIComponent(dataUrl.slice(prefix.length))
  const parsed = new DOMParser().parseFromString(raw, 'image/svg+xml')
  const svg = parsed.documentElement as unknown as SVGSVGElement
  assert.equal(svg.tagName.toLowerCase(), 'svg')
  return { raw, svg }
}

function findButtonByText(text: string): HTMLButtonElement | null {
  return (qa('button').find((el) => el.textContent?.trim() === text) as HTMLButtonElement | undefined) ?? null
}

afterEach(() => {
  resetRootVars()
  cleanupDom()
})

for (const sample of [
  { name: 'flowchart LR', code: FLOWCHART_CODE },
  { name: 'sequenceDiagram', code: SEQUENCE_CODE },
]) {
  test(`MermaidDiagram lightbox exports standalone themed SVG for ${sample.name}`, async () => {
    applyRootVars('dark', DARK_VARS)
    const { container } = await mount(
      createElement(MediaLightboxProvider, null, createElement(MermaidDiagram, { code: sample.code })),
    )

    const inlineSvg = container.querySelector('[data-cds="MermaidDiagram"] > div:last-child svg') as SVGSVGElement | null
    assert.ok(inlineSvg, 'inline SVG should be rendered')
    const viewBox = inlineSvg.getAttribute('viewBox')
    assert.ok(viewBox, 'inline SVG must have viewBox')
    const [, , vbW, vbH] = viewBox.trim().split(/[\s,]+/).map(Number)

    await click(findButtonByText('放大检视 ⤢'))
    await flush(10)

    const dialog = q('[role="dialog"]')
    assert.ok(dialog, 'lightbox dialog should open')
    const img = dialog.querySelector('img') as HTMLImageElement | null
    assert.ok(img, 'lightbox should render an <img>')

    const { raw, svg: darkSvg } = decodeSvgDataUrl(img.src)
    assert.equal(darkSvg.getAttribute('width'), String(Math.ceil(vbW)))
    assert.equal(darkSvg.getAttribute('height'), String(Math.ceil(vbH)))
    assert.equal(darkSvg.getAttribute('viewBox'), viewBox)
    assert.equal(darkSvg.style.width, '')
    assert.equal(darkSvg.style.maxWidth, '')
    assert.equal(darkSvg.style.height, '')
    assert.equal(darkSvg.style.cursor, '')
    assert.doesNotMatch(raw, /var\(--/, 'exported SVG must not contain unresolved var(--...)')
    assert.match(darkSvg.style.fontFamily, /Geist Variable/)
    assert.match(darkSvg.style.fontFamily, /PingFang SC/)

    const darkBg = darkSvg.querySelector('[data-mermaid-export-bg="true"]')
    assert.ok(darkBg, 'exported SVG must include background rect')
    assert.equal(darkBg.getAttribute('fill'), DARK_VARS['--cds-surface-1'])
    assert.equal(darkSvg.firstElementChild, darkBg, 'background rect must be inserted first')

    const markerPath = darkSvg.querySelector('defs marker path')
    assert.ok(markerPath, 'marker path should exist')
    assert.doesNotMatch(markerPath.getAttribute('fill') ?? '', /var\(--/)

    // Original inline SVG must remain untouched (responsive & CSS-variable driven)
    assert.equal(inlineSvg.style.width, '100%')
    assert.equal(inlineSvg.style.height, 'auto')
    assert.match(inlineSvg.innerHTML, /var\(--cds-/)

    // Single-image zoom controls operate on dedicated zoom layer
    const zoomLayer = dialog.querySelector('[data-lightbox-zoom-layer]') as HTMLElement | null
    assert.ok(zoomLayer, 'zoom layer wrapper should exist')
    assert.equal(zoomLayer.style.transform, 'translate3d(0px, 0px, 0) scale(1)')

    await click(findButtonByText('放大 +'))
    await flush(10)
    assert.match(dialog.textContent ?? '', /125%/)
    assert.equal(zoomLayer.style.transform, 'translate3d(0px, 0px, 0) scale(1.25)')

    await click(findButtonByText('重置 1:1'))
    await flush(10)
    assert.match(dialog.textContent ?? '', /100%/)
    assert.equal(zoomLayer.style.transform, 'translate3d(0px, 0px, 0) scale(1)')

    // Close and reopen in light mode to confirm distinct theme resolution
    await click(findButtonByText('关闭 Esc'))
    await flush(10)
    applyRootVars('light', LIGHT_VARS)
    await click(findButtonByText('放大检视 ⤢'))
    await flush(10)

    const lightImg = q('[role="dialog"] img') as HTMLImageElement | null
    assert.ok(lightImg, 'light mode lightbox should render an <img>')
    const { raw: lightRaw, svg: lightSvg } = decodeSvgDataUrl(lightImg.src)
    assert.doesNotMatch(lightRaw, /var\(--/)
    const lightBg = lightSvg.querySelector('[data-mermaid-export-bg="true"]')
    assert.equal(lightBg?.getAttribute('fill'), LIGHT_VARS['--cds-surface-1'])
    assert.notEqual(lightBg?.getAttribute('fill'), darkBg.getAttribute('fill'))
  })
}
