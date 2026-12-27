import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { cleanupDom, flush, mount, q } from './harness.tsx'
import { Switch } from '../../src/components/ui/switch.tsx'

afterEach(() => cleanupDom())

/**
 * R2.7：Switch 选中态滑块右缘不得超出轨道。
 * happy-dom 不算 Tailwind，所以从类名里读出轨道宽（--switch-w）、滑块宽、选中位移的 calc，按 px 手算右缘：
 * 选中右缘 = 位移 + 滑块宽，必须等于轨道宽 − 2px（与未选中的 translate-x-0.5 左右对称）。
 * 滑块宽取自 tokens.css 里该令牌的每一个密度取值。
 */
const tokens = readFileSync(join(import.meta.dirname, '..', '..', 'src', 'styles', 'tokens.css'), 'utf8')
const tokenPx = (name: string): number[] => [...tokens.matchAll(new RegExp(`${name}:\\s*(\\d+(?:\\.\\d+)?)px`, 'g'))].map((m) => Number(m[1]))
const remPx = (v: string) => (v.endsWith('rem') ? Number(v.slice(0, -3)) * 16 : Number(v.replace('px', '')))

/** 滑块宽（可能因密度有多个取值）：size-N（N*4px）或 size-[var(--token)] */
function thumbWidths(cls: string): number[] {
  const tok = cls.match(/(?:^|\s)size-\[var\((--[\w-]+)\)\]/)
  if (tok) return tokenPx(tok[1])
  const n = cls.match(/(?:^|\s)size-(\d+(?:\.\d+)?)(?:\s|$)/)
  assert.ok(n, `thumb has a size-* class: ${cls}`)
  return [Number(n![1]) * 4]
}

/** 选中位移 = calc(var(--switch-w)_-_100%_-_Npx)，100% 是滑块自身宽 */
function checkedShift(cls: string, trackW: number, thumbW: number): number {
  const m = cls.match(/data-\[checked\]:translate-x-\[calc\(([^\]]+)\)\]/)
  assert.ok(m, `thumb has a data-[checked] translate calc: ${cls}`)
  const expr = m![1].replace(/_/g, ' ').replace(/var\(--switch-w\)/g, `${trackW}px`).replace(/100%/g, `${thumbW}px`)
  // 只支持 "a - b - c"（px）与 "a + b"：足够表达这里的写法
  const terms = expr.match(/[+-]?\s*[\d.]+px/g)
  assert.ok(terms && terms.join('').replace(/\s/g, '') === expr.replace(/\s/g, ''), `calc is plain px arithmetic after substitution: ${expr}`)
  return terms!.reduce((sum, t) => sum + Number(t.replace(/\s/g, '').replace('px', '')), 0)
}

for (const size of ['md', 'sm'] as const) {
  test(`R2.7: ${size} Switch checked thumb stays inside the track with a symmetric 2px gap, for every density`, async () => {
    const m = await mount(<Switch size={size} aria-label="s" defaultChecked />)
    await flush()
    const root = q('[data-slot="switch"]')!.getAttribute('class') ?? ''
    const thumb = q('[data-slot="switch-thumb"]')!.getAttribute('class') ?? ''
    const w = root.match(/\[--switch-w:([\d.]+(?:rem|px))\]/)
    assert.ok(w, `track width is defined once as --switch-w: ${root}`)
    assert.match(root, /(^|\s)w-\[var\(--switch-w\)\]/, 'track width reads the same variable')
    const trackW = remPx(w![1])
    const widths = thumbWidths(thumb)
    assert.ok(widths.length > 0, 'thumb width resolved')
    for (const thumbW of widths) {
      const right = checkedShift(thumb, trackW, thumbW) + thumbW
      assert.ok(right <= trackW, `${size}: checked right edge ${right}px must be <= track ${trackW}px (thumb ${thumbW}px)`)
      assert.equal(right, trackW - 2, `${size}: right gap must be 2px, same as the left gap (translate-x-0.5)`)
    }
    assert.match(thumb, /(^|\s)translate-x-0\.5(\s|$)/, 'unchecked left gap is 2px')
    m.unmount()
  })
}
