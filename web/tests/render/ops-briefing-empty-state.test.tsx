import test, { after, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { resolvePreset } from 'thinking-orbs'
import { cleanupDom, click, mount } from './harness.tsx'
import { TooltipProvider } from '../../src/components/ui/tooltip.tsx'

// Install a controllable matchMedia stub BEFORE motion/react initializes prefersReducedMotion
// so both normal and reduced-motion branches of ZhiweiPresenceOrb can be exercised cleanly.
const origMatchMedia = window.matchMedia
let reducedMotionMatches = false
const reducedMotionListeners = new Set<(ev: MediaQueryListEvent) => void>()

window.matchMedia = ((query: string): MediaQueryList => {
  const isReducedQuery = query.includes('prefers-reduced-motion')
  const mql: MediaQueryList = {
    get matches() {
      return isReducedQuery ? reducedMotionMatches : false
    },
    media: query,
    onchange: null,
    addEventListener(type: string, listener: EventListenerOrEventListenerObject | null) {
      if (isReducedQuery && type === 'change' && typeof listener === 'function') {
        reducedMotionListeners.add(listener as (ev: MediaQueryListEvent) => void)
      }
    },
    removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null) {
      if (isReducedQuery && type === 'change' && typeof listener === 'function') {
        reducedMotionListeners.delete(listener as (ev: MediaQueryListEvent) => void)
      }
    },
    addListener(listener: ((this: MediaQueryList, ev: MediaQueryListEvent) => unknown) | null) {
      if (isReducedQuery && typeof listener === 'function') {
        reducedMotionListeners.add(listener as (ev: MediaQueryListEvent) => void)
      }
    },
    removeListener(listener: ((this: MediaQueryList, ev: MediaQueryListEvent) => unknown) | null) {
      if (isReducedQuery && typeof listener === 'function') {
        reducedMotionListeners.delete(listener as (ev: MediaQueryListEvent) => void)
      }
    },
    dispatchEvent() {
      return true
    },
  }
  return mql
}) as typeof window.matchMedia

function setReducedMotion(next: boolean) {
  reducedMotionMatches = next
  const ev = { matches: next, media: '(prefers-reduced-motion)' } as MediaQueryListEvent
  for (const listener of reducedMotionListeners) {
    listener(ev)
  }
}

const { ZhiweiPresenceOrb } = await import('../../src/components/ai/ZhiweiPresenceOrb.tsx')
const { OpsBriefingHero, OpsBriefingTemplates } = await import(
  '../../src/features/zhiwei/OpsBriefingEmptyState.tsx'
)

afterEach(() => {
  cleanupDom()
  setReducedMotion(false)
})

after(() => {
  window.matchMedia = origMatchMedia
})

test('OpsBriefingHero renders enlarged 88px orb on safe 64px preset, 34px BotAvatar, and static clay halo', async () => {
  assert.ok(resolvePreset('breathing', 64), 'thinking-orbs preset 64 must resolve safely')

  const view = await mount(
    <OpsBriefingHero
      cluster="prod-cluster"
      hasAvailableModels={true}
      onOpenModels={() => {}}
    />,
  )

  const orb = view.container.querySelector<HTMLElement>('[data-cds="ZhiweiPresenceOrb"]')
  assert.ok(orb, 'OpsBriefingHero must render ZhiweiPresenceOrb')
  assert.equal(orb.getAttribute('data-orb-size'), '64')
  assert.equal(orb.getAttribute('data-display-size'), '88')
  assert.equal(orb.style.width, '88px')
  assert.equal(orb.style.height, '88px')

  const canvases = [...orb.querySelectorAll('canvas')]
  assert.equal(canvases.length, 2, 'Expected ThinkingOrb canvas and BotAvatar canvas')

  const [thinkingCanvas, botCanvas] = canvases
  const dpr = Math.min(2, window.devicePixelRatio || 1)
  assert.equal(thinkingCanvas.width, Math.round(64 * dpr), 'ThinkingOrb must use safe preset size=64')
  assert.equal(thinkingCanvas.style.width, '88px')
  assert.equal(thinkingCanvas.style.height, '88px')

  const avatarWrap = orb.querySelector<HTMLElement>('[data-cds="ZhiweiBotAvatar"]')
  assert.ok(avatarWrap, 'Hero orb must render BotAvatar wrapper')
  assert.equal(avatarWrap.getAttribute('data-avatar-size'), '34')
  assert.match(avatarWrap.className, /\bp-1\b/)
  assert.match(avatarWrap.className, /-right-1\.5/)
  assert.match(avatarWrap.className, /-bottom-1\b/)
  assert.equal(botCanvas.getAttribute('data-bot-avatar'), 'mech')
  // bot-avatars applies 1.5x overscan on CSS dimensions (34 * 1.5 = 51px)
  assert.equal(botCanvas.style.width, '51px')
  assert.equal(botCanvas.style.height, '51px')

  const halo = view.container.querySelector<HTMLElement>('[data-cds="OpsBriefingHeroHalo"]')
  assert.ok(halo, 'OpsBriefingHero must render static clay halo behind orb')
  assert.match(halo.className, /color-mix\(in_srgb,var\(--cds-clay\)_9%,transparent\)/)
  assert.doesNotMatch(halo.className, /animate-/)

  const heading = view.container.querySelector('h2')
  assert.ok(heading?.parentElement?.className.includes('mt-5'), 'Hero heading wrapper must use mt-5 spacing')
})

test('ZhiweiPresenceOrb preserves 24px BotAvatar at default 64px size and scales reduced-motion static ring proportionally', async () => {
  const standardView = await mount(
    <ZhiweiPresenceOrb phase="breathing" size={64} avatar="mech" ariaLabel="标准光环" />,
  )
  const standardAvatar = standardView.container.querySelector<HTMLElement>('[data-cds="ZhiweiBotAvatar"]')
  assert.ok(standardAvatar)
  assert.equal(standardAvatar.getAttribute('data-avatar-size'), '24')
  assert.match(standardAvatar.className, /\bp-0\.5\b/)
  assert.match(standardAvatar.className, /-right-2\b/)
  assert.match(standardAvatar.className, /-bottom-1\.5\b/)
  const standardBotCanvas = standardAvatar.querySelector('canvas')
  assert.equal(standardBotCanvas?.style.width, '36px')
  standardView.unmount()

  // Switch to prefers-reduced-motion and verify hero 88px static fallback geometry
  setReducedMotion(true)
  const reducedHeroView = await mount(
    <OpsBriefingHero hasAvailableModels={true} onOpenModels={() => {}} />,
  )
  const reducedOrb = reducedHeroView.container.querySelector<HTMLElement>('[data-cds="ZhiweiPresenceOrb"]')
  assert.ok(reducedOrb)
  assert.equal(reducedOrb.getAttribute('data-reduced-motion'), 'true')
  assert.equal(reducedOrb.style.width, '88px')
  assert.equal(reducedOrb.style.height, '88px')
  assert.equal(reducedOrb.querySelector('canvas'), null, 'Reduced-motion orb must render static fallback without canvas')

  const ring = reducedOrb.querySelector<HTMLElement>('[data-cds="ZhiweiPresenceOrbRing"]')
  assert.ok(ring)
  assert.equal(ring.style.width, '66px')
  assert.equal(ring.style.height, '66px')

  const reducedBadgeWrap = reducedOrb.querySelector<HTMLElement>('[data-cds="ZhiweiBotAvatar"]')
  assert.ok(reducedBadgeWrap)
  assert.equal(reducedBadgeWrap.getAttribute('data-avatar-size'), '22')
  const badgeDot = reducedBadgeWrap.querySelector<HTMLElement>('span')
  assert.equal(badgeDot?.style.width, '22px')
  assert.equal(badgeDot?.style.height, '22px')
  reducedHeroView.unmount()

  // Verify default 64px reduced-motion geometry (ring 48px, badge 16px)
  const reducedDefaultView = await mount(
    <ZhiweiPresenceOrb phase="breathing" size={64} avatar="mech" ariaLabel="静态标准环" />,
  )
  const defaultRing = reducedDefaultView.container.querySelector<HTMLElement>('[data-cds="ZhiweiPresenceOrbRing"]')
  assert.equal(defaultRing?.style.width, '48px')
  const defaultBadge = reducedDefaultView.container.querySelector<HTMLElement>('[data-cds="ZhiweiBotAvatar"]')
  assert.equal(defaultBadge?.getAttribute('data-avatar-size'), '16')
})

test('OpsBriefingTemplates renders Navis-style 2x2 ghost rows, rotates 2 sets via 换一组, adapts cluster label, and fires prompt callback', async () => {
  const picked: string[] = []
  const view = await mount(
    <TooltipProvider>
      <OpsBriefingTemplates onPickTemplate={(prompt) => picked.push(prompt)} />
    </TooltipProvider>,
  )

  const root = view.container.querySelector<HTMLElement>('[data-cds="OpsBriefingTemplates"]')
  assert.ok(root)
  assert.equal(view.container.querySelector('[data-cds="AgentSuggestCardStack"]'), null)
  assert.ok(root.textContent?.includes('为你推荐'))

  const set1Titles = [
    '活跃告警根因定位',
    '异常工作负载巡检',
    '接口延迟与 5xx 排查',
    '节点容量与 OOM 风险',
  ]
  const set2Titles = [
    '生成集群健康巡检报告',
    '排查近期变更引发异常',
    '聚合服务报错日志',
    '检查 Nginx 网关慢请求',
  ]

  const getRowButtons = () => [...root.querySelectorAll<HTMLButtonElement>('ul button[data-template-key]')]
  assert.equal(getRowButtons().length, 4)
  for (const title of set1Titles) {
    assert.ok(root.textContent?.includes(title), `Set 1 missing title: ${title}`)
  }

  // Click first template in Set 1
  await click(getRowButtons()[0])
  assert.equal(picked.length, 1)
  assert.match(picked[0], /活跃告警/)

  // Switch to Set 2 via 换一组
  const shuffleBtn = root.querySelector<HTMLButtonElement>('[data-cds="OpsBriefingShuffle"]')
  assert.ok(shuffleBtn)
  assert.equal(shuffleBtn.textContent?.trim(), '换一组')
  await click(shuffleBtn)

  assert.equal(root.getAttribute('data-template-set'), '1')
  assert.equal(getRowButtons().length, 4)
  for (const title of set2Titles) {
    assert.ok(root.textContent?.includes(title), `Set 2 missing title: ${title}`)
  }

  await click(getRowButtons()[3])
  assert.equal(picked.length, 2)
  assert.match(picked[1], /Nginx 网关/)

  // Rotate back to Set 1
  await click(shuffleBtn)
  assert.equal(root.getAttribute('data-template-set'), '0')
  assert.ok(root.textContent?.includes(set1Titles[0]))
  view.unmount()

  // With cluster context: label updates and clicked prompt includes cluster name
  const clusterPicked: string[] = []
  const clusterView = await mount(
    <TooltipProvider>
      <OpsBriefingTemplates
        cluster="prod-cluster"
        onPickTemplate={(prompt) => clusterPicked.push(prompt)}
      />
    </TooltipProvider>,
  )
  assert.ok(clusterView.container.textContent?.includes('基于 prod-cluster 推荐'))
  const clusterBtn = clusterView.container.querySelector<HTMLButtonElement>('ul button[data-template-key="alerts"]')
  await click(clusterBtn)
  assert.equal(clusterPicked.length, 1)
  assert.ok(clusterPicked[0].includes('prod-cluster'), 'Prompt must inject cluster context when cluster is set')
  assert.match(clusterPicked[0], /活跃告警/)
})

test('static contracts: OpsBriefingEmptyState preserves 6ms draftsById isolation & CDS 4.0 tokens, Login removes admin placeholder', () => {
  const srcRoot = new URL('../../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const emptyStateTsx = readFileSync(join(srcRoot, 'features', 'zhiwei', 'OpsBriefingEmptyState.tsx'), 'utf8')
  const loginTsx = readFileSync(join(srcRoot, 'views', 'Login.tsx'), 'utf8')

  assert.doesNotMatch(emptyStateTsx, /\bdraftsById\b/, 'OpsBriefingEmptyState.tsx must never reference draftsById')
  assert.doesNotMatch(emptyStateTsx, /AgentSuggestCardStack/, 'OpsBriefingEmptyState.tsx must not render AgentSuggestCardStack')
  assert.doesNotMatch(emptyStateTsx, /#[0-9a-fA-F]{3,8}\b/, 'OpsBriefingEmptyState.tsx must not hardcode #hex colors')
  assert.doesNotMatch(emptyStateTsx, /\brgba?\(/, 'OpsBriefingEmptyState.tsx must not hardcode rgb()/rgba()')
  assert.doesNotMatch(emptyStateTsx, /\bfont-bold\b/, 'OpsBriefingEmptyState.tsx must not use font-bold')
  assert.doesNotMatch(emptyStateTsx, /text-\[\d+\.5(px)?\]/, 'OpsBriefingEmptyState.tsx must not use .5px font sizes')

  assert.doesNotMatch(loginTsx, /placeholder="admin"/, 'Login.tsx must not expose placeholder="admin"')
  assert.match(loginTsx, /placeholder="请输入账号"/, 'Login.tsx username input must use placeholder="请输入账号"')
  assert.match(loginTsx, /setRole\(j\?\.data\?\.role \?\? 'admin'\)/, 'Login.tsx must preserve role fallback')
})
