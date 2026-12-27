// 渲染级测试的最小 DOM 环境：happy-dom + react-dom/client，不引入 testing-library。
// 运行方式：`node --import tsx --test "tests/render/**/*.test.tsx"`（见 package.json 的 test 脚本）。
import { GlobalRegistrator } from '@happy-dom/global-registrator'
import { MotionGlobalConfig } from 'motion/react'

if (!('document' in globalThis)) {
  GlobalRegistrator.register({ url: 'http://localhost/', width: 1280, height: 800 })
}
const g = globalThis as Record<string, unknown>
g.IS_REACT_ACT_ENVIRONMENT = true
// Base UI / floating-ui 在 happy-dom 里需要的最小补丁
g.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
}
g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} })
// 跨窗口同步总线（lib/broadcast.ts）在测试里没有意义，且 BroadcastChannel 会让 node:test 进程不退出；去掉后 getChannel() 返回 null
// 注意：这对本进程里全部渲染测试生效。以后要测跨窗口同步，在那个测试里自己装一个假的 BroadcastChannel，别在这里去掉这一行。
g.BroadcastChannel = undefined
// Skip Motion JS/AnimatePresence exit waits inside headless happy-dom unit DOM tests so
// portals unmount immediately on close (production animation behavior is unchanged).
MotionGlobalConfig.skipAnimations = true
const el = Element.prototype as unknown as Record<string, unknown>
el.getAnimations ??= () => []
// happy-dom@21 ships a buggy Web Animations API whose Animation.finish/cancel throws AbortError
// unhandled rejections and breaks motion-dom@15 MultiValueAnimation.onNativeFinish, while
// @animate-ui/react calls element.animate() directly. Provide a clean instant no-op WAAPI stub.
el.animate = function animateStub() {
  const listeners = new Map<string, Set<EventListenerOrEventListenerObject>>()
  const anim: {
    playState: AnimationPlayState
    currentTime: number
    startTime: number
    playbackRate: number
    pending: boolean
    id: string
    effect: null
    timeline: null
    onfinish: ((ev: Event) => void) | null
    oncancel: ((ev: Event) => void) | null
    onremove: ((ev: Event) => void) | null
    finished: Promise<Animation>
    ready: Promise<Animation>
    cancel: () => void
    finish: () => void
    pause: () => void
    play: () => void
    reverse: () => void
    persist: () => void
    commitStyles: () => void
    updatePlaybackRate: () => void
    addEventListener: (type: string, cb: EventListenerOrEventListenerObject) => void
    removeEventListener: (type: string, cb: EventListenerOrEventListenerObject) => void
    dispatchEvent: () => boolean
  } = {
    playState: 'finished',
    currentTime: 0,
    startTime: 0,
    playbackRate: 1,
    pending: false,
    id: '',
    effect: null,
    timeline: null,
    onfinish: null,
    oncancel: null,
    onremove: null,
    finished: undefined as unknown as Promise<Animation>,
    ready: undefined as unknown as Promise<Animation>,
    cancel() {
      anim.playState = 'idle'
    },
    finish() {
      anim.playState = 'finished'
    },
    pause() {
      anim.playState = 'paused'
    },
    play() {
      anim.playState = 'running'
    },
    reverse() {},
    persist() {},
    commitStyles() {},
    updatePlaybackRate() {},
    addEventListener(type: string, cb: EventListenerOrEventListenerObject) {
      let set = listeners.get(type)
      if (!set) {
        set = new Set()
        listeners.set(type, set)
      }
      set.add(cb)
    },
    removeEventListener(type: string, cb: EventListenerOrEventListenerObject) {
      listeners.get(type)?.delete(cb)
    },
    dispatchEvent() {
      return true
    },
  }
  anim.finished = Promise.resolve(anim as unknown as Animation)
  anim.ready = Promise.resolve(anim as unknown as Animation)
  return anim
}
