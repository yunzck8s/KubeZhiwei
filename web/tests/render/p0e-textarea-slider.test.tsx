// R4-P0e C 组：Textarea autoSize 的 ResizeObserver 重算与 ref 合并；Slider 键盘聚焦把手的焦点环。
import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { createRef } from 'react'
import { act, cleanupDom, flush, mount, q } from './harness.tsx'
import { Textarea } from '../../src/components/ui/textarea.tsx'
import { Slider } from '../../src/components/ui/slider.tsx'

const g = globalThis as unknown as { ResizeObserver: unknown }
const realRO = g.ResizeObserver

class FakeRO {
  static all: FakeRO[] = []
  observed: Element[] = []
  disconnected = false
  constructor(private cb: (entries: { contentRect: { width: number } }[]) => void) {
    FakeRO.all.push(this)
  }
  observe(el: Element) {
    this.observed.push(el)
  }
  unobserve() {}
  disconnect() {
    this.disconnected = true
  }
  fire(width: number) {
    this.cb([{ contentRect: { width } }])
  }
}

afterEach(() => {
  cleanupDom()
  g.ResizeObserver = realRO
  FakeRO.all = []
})

function scrollHeightOf(el: HTMLElement, h: () => number) {
  Object.defineProperty(el, 'scrollHeight', { configurable: true, get: h })
}

// ───────── M-1：容器宽度变化后重算高度 ─────────
test('P0e-6a: autoSize Textarea re-fits when the width changes (ResizeObserver), ignores height-only callbacks, disconnects on unmount', async () => {
  g.ResizeObserver = FakeRO
  const m = await mount(<Textarea autoSize defaultValue="hello" />)
  const el = q('textarea[data-slot="textarea"]') as HTMLTextAreaElement
  assert.equal(FakeRO.all.length, 1)
  assert.ok(FakeRO.all[0].observed.length === 1 && FakeRO.all[0].observed[0] === el, 'observes the textarea')

  let sh = 100
  scrollHeightOf(el, () => sh)
  const heightBefore = el.style.height
  FakeRO.all[0].fire(300) // 不放进 act：happy-dom 的 requestAnimationFrame 会在 act 的异步等待里先跑掉
  assert.equal(el.style.height, heightBefore, 'the callback itself must not touch the height (browser reports "ResizeObserver loop" otherwise); it is deferred to the next frame')
  await flush(50)
  assert.equal(el.style.height, '100px', 'first width reading fits')

  sh = 200 // 内容变高，但宽度没变（例如自己改高度触发的回调）：不重算
  await act(async () => FakeRO.all[0].fire(300))
  await flush(50) // 重算在下一帧（requestAnimationFrame），避免 ResizeObserver 回调里改高度触发 loop 报错
  assert.equal(el.style.height, '100px', 'same width must not refit')

  await act(async () => FakeRO.all[0].fire(180)) // 变窄，折行变多
  await flush(50)
  assert.equal(el.style.height, '200px', 'new width refits to the new scrollHeight')

  m.unmount()
  assert.equal(FakeRO.all[0].disconnected, true)
})

test('P0e-6a2: a pending refit is cancelled when the Textarea unmounts', async () => {
  g.ResizeObserver = FakeRO
  const m = await mount(<Textarea autoSize defaultValue="hello" />)
  const el = q('textarea[data-slot="textarea"]') as HTMLTextAreaElement
  scrollHeightOf(el, () => 77)
  const heightBefore = el.style.height
  FakeRO.all[0].fire(250)
  m.unmount()
  await flush(50)
  assert.equal(el.style.height, heightBefore, 'no fit after unmount')
})

test('P0e-6b: a Textarea without autoSize does not observe', async () => {
  g.ResizeObserver = FakeRO
  await mount(<Textarea defaultValue="x" />)
  assert.equal(FakeRO.all.length, 0)
})

// ───────── S-1：ref 合并 ─────────
test('P0e-6c: caller ref (object and callback) receives the textarea, and autoSize still uses its own ref', async () => {
  g.ResizeObserver = FakeRO
  const objRef = createRef<HTMLTextAreaElement>()
  const m = await mount(<Textarea ref={objRef} autoSize defaultValue="a" />)
  const el = q('textarea[data-slot="textarea"]') as HTMLTextAreaElement
  assert.ok(objRef.current === el, 'object ref gets the textarea')
  assert.ok(FakeRO.all[0].observed[0] === el, 'internal ref still set, so the observer attaches')
  m.unmount()
  assert.ok(objRef.current === null, 'object ref cleared on unmount')

  const seen: (HTMLTextAreaElement | null)[] = []
  FakeRO.all = []
  const m2 = await mount(<Textarea ref={(n) => void seen.push(n)} autoSize defaultValue="b" />)
  const el2 = q('textarea[data-slot="textarea"]') as HTMLTextAreaElement
  assert.ok(seen[0] === el2, 'callback ref gets the textarea')
  assert.ok(FakeRO.all[0].observed[0] === el2, 'observer attached')
  m2.unmount()
  assert.ok(seen[seen.length - 1] === null, 'callback ref called with null on unmount')
})

// ───────── S4：键盘聚焦的把手有看得出的焦点环 ─────────
test('P0e-7: Slider thumb carries a focus-visible ring outside the ::after fill', async () => {
  await mount(<Slider defaultValue={30} />)
  const thumb = q('[data-slot="slider"] [class*="group/thumb"]') as HTMLElement
  assert.ok(thumb, 'thumb rendered')
  const cls = thumb.className
  // 4px 的外圈（surface 间隙）加 6px 的 interact 环，在 thumb 盒子之外，::after（inset-px）盖不到
  assert.match(cls, /has-\[input:focus-visible\]:shadow-\[[^\]]*0_0_0_6px_var\(--cds-interact\)\]/)
  assert.match(cls, /has-\[input:focus-visible\]:shadow-\[[^\]]*0_0_0_4px_var\(--cds-surface-1\)/)
  assert.match(cls, /after:inset-px/)
})
