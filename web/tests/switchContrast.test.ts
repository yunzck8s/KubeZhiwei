import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

// CDS 4.0 WCAG 验证：
// 1. 开关关闭态轨道对全部 5 级表面 ≥ 3:1（WCAG 1.4.11 非文本对比度），滑块对关闭态轨道 ≥ 3:1；
// 2. 开关选中态轨道 (--cds-cta-bg) 对滑块 (--cds-cta-text) ≥ 4.5:1（WCAG AA），覆盖全部 6 组 {light,dark} × {teal,terracotta,ink}。

const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const tokensCss = readFileSync(`${root}/src/styles/tokens.css`, 'utf8')
const switchSrc = readFileSync(`${root}/src/components/ui/switch.tsx`, 'utf8')
const sliderSrc = readFileSync(`${root}/src/components/ui/slider.tsx`, 'utf8')
const holdBtnSrc = readFileSync(`${root}/src/components/motion/HoldButton.tsx`, 'utf8')
const slideCommitSrc = readFileSync(`${root}/src/components/motion/SlideCommit.tsx`, 'utf8')

/** 取某个选择器块的声明（选择器按整行精确匹配） */
function block(selector: string): Map<string, string> {
  const start = tokensCss.search(new RegExp(`^${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s*\\{`, 'm'))
  assert.ok(start >= 0, `tokens.css must contain a block for ${selector}`)
  const open = tokensCss.indexOf('{', start)
  const close = tokensCss.indexOf('\n}', open)
  const decls = new Map<string, string>()
  for (const m of tokensCss.slice(open + 1, close).matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) decls.set(m[1], m[2].trim())
  return decls
}

type Combo = { mode: 'light' | 'dark'; accent: 'teal' | 'terracotta' | 'ink' }
function resolveTokens({ mode, accent }: Combo): Map<string, string> {
  const layers = [block(':root')]
  if (accent === 'terracotta') layers.push(block(':root[data-accent="terracotta"]'))
  if (accent === 'ink') layers.push(block(':root[data-accent="ink"]'))
  if (mode === 'dark') layers.push(block('[data-mode="dark"],\n.dark'))
  if (mode === 'dark' && accent === 'terracotta') layers.push(block(':is([data-mode="dark"], .dark)[data-accent="terracotta"]'))
  if (mode === 'dark' && accent === 'ink') layers.push(block(':is([data-mode="dark"], .dark)[data-accent="ink"]'))
  const all = new Map<string, string>()
  for (const l of layers) for (const [k, v] of l) all.set(k, v)
  return all
}

function colorOf(tokens: Map<string, string>, name: string): [number, number, number] {
  let v = tokens.get(name)
  for (let i = 0; i < 5 && v?.startsWith('var('); i++) v = tokens.get(v.slice(4, -1).split(',')[0].trim())
  assert.ok(v && /^#[0-9a-f]{6}$/i.test(v), `${name} must resolve to a #rrggbb color (got ${v})`)
  const n = parseInt(v.slice(1), 16)
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
}

const lin = (c: number) => {
  const s = c / 255
  return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
}
const luminance = ([r, g, b]: [number, number, number]) => 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b)
function contrast(a: [number, number, number], b: [number, number, number]): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

const trackPair = /'bg-\[var\((--cds-[\w-]+)\)\] data-\[checked\]:bg-\[var\((--cds-[\w-]+)\)\]'/.exec(switchSrc)
const offTrackToken = trackPair?.[1]
const checkedTrackToken = trackPair?.[2]
const thumbToken = /bg-\[var\((--cds-[\w-]+)\)\] shadow-panel/.exec(switchSrc)?.[1]

const combos: Combo[] = [
  { mode: 'light', accent: 'teal' },
  { mode: 'dark', accent: 'teal' },
  { mode: 'light', accent: 'terracotta' },
  { mode: 'dark', accent: 'terracotta' },
  { mode: 'light', accent: 'ink' },
  { mode: 'dark', accent: 'ink' },
]

test('Switch: off-state track, checked-state track (--cds-cta-bg), and thumb tokens are discoverable in switch.tsx', () => {
  assert.ok(offTrackToken, 'off-state track class (bg-[var(--cds-…)] data-[checked]:bg-[var(--cds-cta-bg)]) not found')
  assert.equal(checkedTrackToken, '--cds-cta-bg', 'checked-state track must use --cds-cta-bg for AA contrast across all 6 combos')
  assert.ok(thumbToken, 'thumb class not found')
})

const SURFACES = ['--cds-surface-0', '--cds-surface-1', '--cds-surface-2', '--cds-surface-3', '--cds-surface-popover']

for (const combo of combos) {
  test(`Switch contrast (${combo.accent}, ${combo.mode}): off track vs every surface >= 3:1, thumb vs off track >= 3:1, thumb vs checked track >= 4.5:1`, () => {
    const tokens = resolveTokens(combo)
    const offTrack = colorOf(tokens, offTrackToken!)
    const checkedTrack = colorOf(tokens, checkedTrackToken!)
    const thumb = colorOf(tokens, thumbToken!)
    const thumbVsOffTrack = contrast(thumb, offTrack)
    const thumbVsCheckedTrack = contrast(thumb, checkedTrack)
    for (const surface of SURFACES) {
      const trackVsSurface = contrast(offTrack, colorOf(tokens, surface))
      console.log(`  [contrast] ${combo.accent}/${combo.mode}: off track ${offTrackToken} vs ${surface} = ${trackVsSurface.toFixed(2)}`)
      assert.ok(trackVsSurface >= 3, `off track vs ${surface} ${trackVsSurface.toFixed(2)} < 3`)
    }
    console.log(`  [contrast] ${combo.accent}/${combo.mode}: thumb ${thumbToken} vs off track = ${thumbVsOffTrack.toFixed(2)}, vs checked ${checkedTrackToken} = ${thumbVsCheckedTrack.toFixed(2)}`)
    assert.ok(thumbVsOffTrack >= 3, `thumb vs off track ${thumbVsOffTrack.toFixed(2)} < 3`)
    assert.ok(thumbVsCheckedTrack >= 4.5, `thumb vs checked track ${thumbVsCheckedTrack.toFixed(2)} < 4.5`)
  })
}

const sliderThumbMatch = /SliderPrimitive\.Thumb[\s\S]*?bg-\[var\((--cds-[\w-]+)\)\] shadow-\[0_0_0_2px_var\((--cds-[\w-]+)\)\]/.exec(sliderSrc)
const sliderThumbBgToken = sliderThumbMatch?.[1]
const sliderThumbRingToken = sliderThumbMatch?.[2]

test('Slider & Danger CTA tokens are discoverable and wired', () => {
  assert.equal(sliderThumbBgToken, '--cds-surface-2', 'Slider thumb must use --cds-surface-2')
  assert.equal(sliderThumbRingToken, '--cds-cta-bg', 'Slider thumb ring must use --cds-cta-bg')
  assert.ok(holdBtnSrc.includes('var(--cds-cta-danger-bg)'), 'HoldButton danger fill must use --cds-cta-danger-bg')
  assert.ok(slideCommitSrc.includes('var(--cds-cta-danger-bg)'), 'SlideCommit danger fill must use --cds-cta-danger-bg')
})

for (const combo of combos) {
  test(`Slider thumb ring & Danger CTA contrast (${combo.accent}, ${combo.mode})`, () => {
    const tokens = resolveTokens(combo)
    const thumbVsRing = contrast(colorOf(tokens, sliderThumbBgToken!), colorOf(tokens, sliderThumbRingToken!))
    console.log(`  [contrast] ${combo.accent}/${combo.mode}: slider thumb ${sliderThumbBgToken} vs ring ${sliderThumbRingToken} = ${thumbVsRing.toFixed(2)}`)
    assert.ok(thumbVsRing >= 3, `slider thumb vs ring ${thumbVsRing.toFixed(2)} < 3`)

    const dangerVsOnDark = contrast(colorOf(tokens, '--cds-cta-danger-bg'), colorOf(tokens, '--cds-on-dark'))
    console.log(`  [contrast] ${combo.accent}/${combo.mode}: --cds-cta-danger-bg vs --cds-on-dark = ${dangerVsOnDark.toFixed(2)}`)
    assert.ok(dangerVsOnDark >= 4.5, `danger CTA vs on-dark ${dangerVsOnDark.toFixed(2)} < 4.5`)
  })
}
