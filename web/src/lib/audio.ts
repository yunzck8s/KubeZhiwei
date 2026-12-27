// 5.4 Web Audio 30% 舒缓合成声学引擎 (ClaudeAudioPlayer) —— Open Claude UI (CDS 2.0)
// 纯 OscillatorNode + GainNode 指数包络合成，零外部音频文件依赖，峰值增益严格锁死 <= 0.30，
// 杜绝切断爆音 (exponentialRampToValueAtTime)，并持久化开关状态于 localStorage['kubea_sfx_enabled']。

export type ClaudeSfxName =
  | 'enter_mode'
  | 'task_complete'
  | 'tool_approval_needed'
  | 'disconnected'

const SFX_STORAGE_KEY = 'kubea_sfx_enabled'
const MAX_PEAK_GAIN = 0.28 // 严格锁死 <= 0.30 (30% 舒缓声学上限)
// 同名音效最小间隔：同页多个数据源同时熔断/断连时只响一次
const SAME_SFX_MIN_INTERVAL_MS = 1500

class ClaudeAudioEngine {
  private ctx: AudioContext | null = null
  private enabled: boolean = true
  private unlocked: boolean = false
  private lastPlayedAt: Partial<Record<ClaudeSfxName, number>> = {}
  private listeners = new Set<() => void>()

  constructor() {
    if (typeof window !== 'undefined') {
      try {
        const raw = window.localStorage.getItem(SFX_STORAGE_KEY)
        if (raw !== null) {
          this.enabled = raw !== 'false' && raw !== '0'
        }
      } catch {
        // ignore storage errors
      }
      this.bindUnlockListeners()
    }
  }

  private bindUnlockListeners(): void {
    if (typeof window === 'undefined') return
    const unlock = () => {
      this.unlocked = true
      if (this.ctx && this.ctx.state === 'suspended') {
        this.ctx.resume().catch(() => {})
      }
      window.removeEventListener('pointerdown', unlock, true)
      window.removeEventListener('keydown', unlock, true)
    }
    window.addEventListener('pointerdown', unlock, { capture: true, passive: true })
    window.addEventListener('keydown', unlock, { capture: true, passive: true })
  }

  private getContext(): AudioContext | null {
    if (typeof window === 'undefined' || !this.enabled) return null
    try {
      if (!this.ctx) {
        if (typeof window.AudioContext !== 'function') return null
        this.ctx = new window.AudioContext()
      }
      if (this.ctx.state === 'suspended') {
        if (this.unlocked) {
          this.ctx.resume().catch(() => {})
        } else {
          return null
        }
      }
      return this.ctx
    } catch {
      return null
    }
  }

  public isEnabled(): boolean {
    return this.enabled
  }

  public setEnabled(on: boolean): void {
    if (this.enabled === on) return
    this.enabled = on
    if (typeof window !== 'undefined') {
      try {
        window.localStorage.setItem(SFX_STORAGE_KEY, on ? 'true' : 'false')
      } catch {
        // ignore storage errors
      }
    }
    for (const fn of this.listeners) fn()
  }

  /** 订阅开关变化（供 useSyncExternalStore；同一标签页内多处开关保持一致） */
  public subscribe(fn: () => void): () => void {
    this.listeners.add(fn)
    return () => {
      this.listeners.delete(fn)
    }
  }

  public play(name: ClaudeSfxName): void {
    if (!this.enabled) return
    const nowMs = Date.now()
    const last = this.lastPlayedAt[name] ?? 0
    if (nowMs - last < SAME_SFX_MIN_INTERVAL_MS) return
    const ctx = this.getContext()
    if (!ctx) return
    this.lastPlayedAt[name] = nowMs

    try {
      const now = ctx.currentTime
      switch (name) {
        case 'enter_mode': {
          // sine 440Hz -> 880Hz (0.18s 上扬，用于启动 AI 巡检、开始诊断)
          const osc = ctx.createOscillator()
          const gain = ctx.createGain()
          osc.type = 'sine'
          osc.frequency.setValueAtTime(440, now)
          osc.frequency.exponentialRampToValueAtTime(880, now + 0.16)

          gain.gain.setValueAtTime(0.001, now)
          gain.gain.exponentialRampToValueAtTime(0.18, now + 0.025)
          gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.18)

          osc.connect(gain)
          gain.connect(ctx.destination)
          osc.start(now)
          osc.stop(now + 0.19)
          break
        }
        case 'task_complete': {
          // sine 587.33Hz (D5) -> 880Hz (A5) 双泛音柔和收束 (0.28s)
          const notes = [
            { freq: 587.33, start: 0, dur: 0.14, peak: 0.20 },
            { freq: 880.0, start: 0.09, dur: 0.19, peak: MAX_PEAK_GAIN },
          ]
          for (const n of notes) {
            const osc = ctx.createOscillator()
            const gain = ctx.createGain()
            osc.type = 'sine'
            osc.frequency.setValueAtTime(n.freq, now + n.start)

            gain.gain.setValueAtTime(0.001, now + n.start)
            gain.gain.exponentialRampToValueAtTime(n.peak, now + n.start + 0.02)
            gain.gain.exponentialRampToValueAtTime(0.0001, now + n.start + n.dur)

            osc.connect(gain)
            gain.connect(ctx.destination)
            osc.start(now + n.start)
            osc.stop(now + n.start + n.dur + 0.01)
          }
          break
        }
        case 'tool_approval_needed': {
          // triangle 520Hz 木质共振双敲击 (0.15s，用于工具待确认或高危弹窗唤起)
          const taps = [
            { freq: 520, start: 0, dur: 0.065, peak: 0.22 },
            { freq: 650, start: 0.075, dur: 0.075, peak: 0.25 },
          ]
          for (const t of taps) {
            const osc = ctx.createOscillator()
            const gain = ctx.createGain()
            osc.type = 'triangle'
            osc.frequency.setValueAtTime(t.freq, now + t.start)
            osc.frequency.exponentialRampToValueAtTime(t.freq * 0.92, now + t.start + t.dur)

            gain.gain.setValueAtTime(0.001, now + t.start)
            gain.gain.exponentialRampToValueAtTime(t.peak, now + t.start + 0.012)
            gain.gain.exponentialRampToValueAtTime(0.0001, now + t.start + t.dur)

            osc.connect(gain)
            gain.connect(ctx.destination)
            osc.start(now + t.start)
            osc.stop(now + t.start + t.dur + 0.01)
          }
          break
        }
        case 'disconnected': {
          // sine 320Hz -> 180Hz 平滑衰减 (0.30s，用于连接断开或重试熔断)
          const osc = ctx.createOscillator()
          const gain = ctx.createGain()
          osc.type = 'sine'
          osc.frequency.setValueAtTime(320, now)
          osc.frequency.exponentialRampToValueAtTime(180, now + 0.28)

          gain.gain.setValueAtTime(0.001, now)
          gain.gain.exponentialRampToValueAtTime(0.22, now + 0.03)
          gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.30)

          osc.connect(gain)
          gain.connect(ctx.destination)
          osc.start(now)
          osc.stop(now + 0.31)
          break
        }
      }
    } catch {
      // AudioContext 未解锁或受限策略拦截时静默忽略
    }
  }
}

export const ClaudeAudioPlayer = new ClaudeAudioEngine()

export function playSfx(name: ClaudeSfxName): void {
  ClaudeAudioPlayer.play(name)
}

export function isSfxEnabled(): boolean {
  return ClaudeAudioPlayer.isEnabled()
}

export function setSfxEnabled(on: boolean): void {
  ClaudeAudioPlayer.setEnabled(on)
}

export function subscribeSfx(fn: () => void): () => void {
  return ClaudeAudioPlayer.subscribe(fn)
}
