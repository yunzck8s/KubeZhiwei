import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

// R3b 审查 J-16：日志高亮的 mark / 分层高亮是「tint 底 + 文字色」。tint 是半透明的 color-mix，必须按页面底色混合后再算对比度：
// 文字 ≥ 4.5:1（WCAG AA）。亮色下 --cds-warning / --cds-info 压在 12% tint 上只有 3.9-4.4:1，所以文字用 --cds-text-primary。
const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const tokensCss = readFileSync(`${root}/src/styles/tokens.css`, 'utf8')
const src = readFileSync(`${root}/src/lib/logHighlight.tsx`, 'utf8')

function block(selector: string): Map<string, string> {
  const start = tokensCss.search(new RegExp(`^${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s*\\{`, 'm'))
  assert.ok(start >= 0, `tokens.css must contain a block for ${selector}`)
  const open = tokensCss.indexOf('{', start)
  const close = tokensCss.indexOf('\n}', open)
  const decls = new Map<string, string>()
  for (const m of tokensCss.slice(open + 1, close).matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) decls.set(m[1], m[2].trim())
  return decls
}
const MODES = {
  light: () => new Map(block(':root')),
  dark: () => new Map([...block(':root'), ...block('[data-mode="dark"],\n.dark')]),
} as const

type RGB = [number, number, number]
const hex = (v: string): RGB => {
  assert.match(v, /^#[0-9a-f]{6}$/i, `expected #rrggbb, got ${v}`)
  const n = parseInt(v.slice(1), 16)
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
}
function resolve(tokens: Map<string, string>, name: string): string {
  let v = tokens.get(name)
  for (let i = 0; i < 5 && v?.startsWith('var('); i++) v = tokens.get(v.slice(4, -1).split(',')[0].trim())
  assert.ok(v, `${name} not found`)
  return v
}
/** 解析 var(--x) / #rrggbb / color-mix(in srgb, <色> N%, transparent)，压在 backdrop 上得到不透明色 */
function over(tokens: Map<string, string>, css: string, backdrop: RGB): RGB {
  const v = css.startsWith('var(') ? resolve(tokens, css.slice(4, -1).split(',')[0].trim()) : css
  const mix = /^color-mix\(in srgb,\s*(var\([^)]+\)|#[0-9a-f]{6})\s+(\d+)%,\s*transparent\)$/i.exec(v)
  if (!mix) return hex(v)
  const fg = hex(mix[1].startsWith('var(') ? resolve(tokens, mix[1].slice(4, -1)) : mix[1])
  const a = Number(mix[2]) / 100
  return fg.map((c, i) => c * a + backdrop[i] * (1 - a)) as RGB
}
const lin = (c: number) => ((c /= 255) <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
const lum = ([r, g, b]: RGB) => 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b)
const contrast = (a: RGB, b: RGB) => {
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

// 源码里每一对「background: '…', color: '…'」（stagePalette 与 mark 内联样式）
const pairs = [...src.matchAll(/background:\s*'([^']+)',\s*color:\s*'([^']+)'/g)].map((m) => ({ bg: m[1], fg: m[2] }))
// 日志视图可能落在这些底色上（页面画布 / 沙盒 / 卡片）
const SURFACES = ['--cds-surface-0', '--cds-surface-1', '--cds-surface-2']

test('logHighlight: the highlight palettes are discoverable (4 stages + the keyword mark)', () => {
  assert.equal(pairs.length, 5, `expected 5 background/color pairs, found ${pairs.length}`)
})

for (const mode of Object.keys(MODES) as Array<keyof typeof MODES>) {
  test(`logHighlight contrast (${mode}): every highlight text color >= 4.5:1 on its tint, over every surface`, () => {
    const tokens = MODES[mode]()
    for (const surface of SURFACES) {
      const backdrop = hex(resolve(tokens, surface))
      for (const { bg, fg } of pairs) {
        const ratio = contrast(over(tokens, fg, backdrop), over(tokens, bg, backdrop))
        assert.ok(ratio >= 4.5, `${mode} ${surface}: ${fg} on ${bg} = ${ratio.toFixed(2)} < 4.5`)
      }
    }
  })
}
