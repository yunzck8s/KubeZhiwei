import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

// R3b 审查 B-1：窗口 < 1024px 时 SplitWorkbench 的右栏变成固定浮层。它的 z-index 一旦高于 shadcn Dialog，
// 右栏里 useCdsConfirm() 弹出的确认弹窗就被浮层盖住，「取消 / 确认」点不到。渲染测试算不出叠放，这里钉住源码里的数值。
const root = new URL('..', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const read = (p: string) => readFileSync(`${root}/${p}`, 'utf8')

const dialogZ = [...read('src/components/ui/dialog.tsx').matchAll(/z-\[(\d+)\]/g)].map((m) => Number(m[1]))
const sheetZ = [...read('src/components/ui/sheet.tsx').matchAll(/z-\[(\d+)\]/g)].map((m) => Number(m[1]))
const splitSrc = read('src/components/cds/SplitWorkbench.tsx')
const splitZ = [...splitSrc.matchAll(/position: 'fixed',\s+inset: 0,\s+(?:\/\/[^\n]*\n\s+)*zIndex: (\d+)/g)].map((m) => Number(m[1]))

test('overlay layers: Dialog and Sheet use one z-index; the SplitWorkbench compact overlay is found', () => {
  assert.ok(dialogZ.length >= 2, 'dialog.tsx backdrop + viewport carry z-[n]')
  assert.equal(new Set([...dialogZ, ...sheetZ]).size, 1, `Dialog and Sheet must share one layer, got ${[...dialogZ, ...sheetZ].join(',')}`)
  assert.equal(splitZ.length, 1, 'exactly one fixed full-screen overlay (compact right pane) in SplitWorkbench.tsx')
})

test('overlay layers (B-1): the SplitWorkbench compact overlay is not above the shadcn Dialog', () => {
  assert.ok(splitZ[0] <= Math.min(...dialogZ), `SplitWorkbench overlay z-index ${splitZ[0]} must be <= Dialog ${Math.min(...dialogZ)}: a cdsConfirm() opened from the right pane would be covered`)
})

// 审查 B-9：手册写「固定浮层 ≤ 1000」。全仓内联样式里 position: 'fixed' 且 zIndex > 1000 的，必须登记在这里并写明理由；
// 新写的固定浮层不在表里就会变红（要么降到 1000 以内，要么走 Sheet，要么确认过里面不会弹 Dialog 后登记）。
// 覆盖范围：内联 style 里的字面量 zIndex（含三元），以及同一个字符串里既有 fixed 又有 z-[四位数] 的 className；`zIndex: Z` 这类变量、spread 看不到（P0c 建议 1）。
const ABOVE_DIALOG: Record<string, string> = {
  'components/cds/MediaLightboxViewer.tsx': '图片 / 视频灯箱，全屏看图，里面没有 Dialog',
  'components/layout/CommandPalette.tsx': '命令面板，设计上盖在一切之上（手册 §六点五表里的 1200）',
  'views/apm/AppProfilingPanel.tsx': '火焰图全屏面板，里面没有 Dialog（审查 B-9 查过）',
}

function walkTsx(dir: string, out: string[] = []): string[] {
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = `${dir}/${e.name}`
    if (e.isDirectory()) walkTsx(p, out)
    else if (/\.tsx$/.test(e.name)) out.push(p)
  }
  return out
}

test('overlay layers (B-9): fixed overlays above the shadcn Dialog layer are exactly the registered ones', () => {
  const found = new Map<string, number>()
  for (const f of walkTsx(`${root}/src`)) {
    const src = readFileSync(f, 'utf8')
    for (const m of src.matchAll(/["'`]([^"'`\n]*)["'`]/g)) {
      const cz = /\bz-\[(\d{4,})\]/.exec(m[1])
      if (cz && /(?:^|\s)fixed(?:\s|$)/.test(m[1]) && Number(cz[1]) > Math.min(...dialogZ)) found.set(f.slice(`${root}/src/`.length), Number(cz[1]))
    }
    for (const m of src.matchAll(/\{[^{}]*\}/g)) {
      const fixed = /position:\s*[^,\n]*'fixed'/.test(m[0])
      const z = /zIndex:\s*(?:[^,\n]*\?\s*)?(\d+)/.exec(m[0])
      if (fixed && z && Number(z[1]) > Math.min(...dialogZ)) found.set(f.slice(`${root}/src/`.length), Number(z[1]))
    }
  }
  assert.deepEqual([...found.keys()].toSorted(), Object.keys(ABOVE_DIALOG).toSorted(), `fixed overlay above Dialog (z > ${Math.min(...dialogZ)}): ${JSON.stringify([...found])}`)
})
