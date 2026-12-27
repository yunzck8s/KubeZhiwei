import { Component } from 'react'
import type { ErrorInfo, ReactNode } from 'react'
import { CircleX } from 'lucide-react'
import { CdsButton } from './cds/CdsButton'

interface Props {
  children: ReactNode
}
interface State {
  error: Error | null
}

const CHUNK_RELOAD_KEY = 'kubea_chunk_reload_at'
const CHUNK_RELOAD_COOLDOWN_MS = 15_000

function isChunkLoadError(err: unknown): boolean {
  const msg = err instanceof Error ? err.message : String(err ?? '')
  return /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module/i.test(msg)
}

// 发版后未刷新的旧页面触发 lazy import 时，旧哈希 chunk 已不存在；
// 用 sessionStorage 15s 冷却锁自动刷新一次拉取最新 index.html，避免直接弹红框且防死循环。
function reloadOnceForChunkError(): boolean {
  try {
    const last = Number(sessionStorage.getItem(CHUNK_RELOAD_KEY) || 0)
    const now = Date.now()
    if (now - last < CHUNK_RELOAD_COOLDOWN_MS) return false
    sessionStorage.setItem(CHUNK_RELOAD_KEY, String(now))
  } catch {
    return false
  }
  window.location.reload()
  return true
}

if (typeof window !== 'undefined') {
  window.addEventListener('vite:preloadError', (event) => {
    if (reloadOnceForChunkError()) {
      event.preventDefault()
    }
  })
}

/**
 * 顶层错误边界：捕获渲染期未处理异常，避免整页白屏。
 * React 错误边界必须是 class 组件（无对应 Hook API）。
 *
 * 本组件挂在所有 Provider 之外（main.tsx：ErrorBoundary > MotionConfig > AuthProvider > AppProvider > ThemedRoot），
 * 兜底页因此只能依赖 React 本身、lucide 图标与 <CdsButton>（它只读 ReadonlyContext 的默认值）：
 * 不得使用 Tooltip / toast / useApp / useAuth / ConfigProvider / 任何主题 Context。
 * 颜色一律直写 tokens.css 的 CSS 变量（`tests/render/shell.test.tsx` 断言无 Provider 时仍能渲染）。
 */
export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null }

  static getDerivedStateFromError(error: Error): State {
    return { error }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    if (isChunkLoadError(error) && reloadOnceForChunkError()) {
      return
    }
    // 保留控制台堆栈，便于线上排查
    console.error('[ErrorBoundary] 未捕获的渲染异常：', error, info.componentStack)
  }

  render() {
    const { error } = this.state
    if (!error) return this.props.children
    return (
      <div
        data-cds="ErrorBoundary"
        style={{
          minHeight: '100vh',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: 'var(--cds-surface-0)',
          color: 'var(--cds-text-primary)',
          fontFamily: 'var(--font-anthropic-sans)',
          padding: 24,
          boxSizing: 'border-box',
        }}
      >
        <div
          role="alert"
          style={{
            maxWidth: 560,
            width: '100%',
            boxSizing: 'border-box',
            padding: '48px 32px',
            textAlign: 'center',
            background: 'var(--cds-surface-2)',
            borderRadius: 'var(--radius-card)',
            boxShadow: 'var(--cds-panel-shadow)',
          }}
        >
          <CircleX size={64} strokeWidth={1.5} aria-hidden="true" style={{ color: 'var(--cds-error)' }} />
          <div
            style={{
              marginTop: 16,
              fontSize: 'var(--cds-font-size-title, 20px)',
              fontWeight: 'var(--cds-wght-semibold, 600)',
              lineHeight: 1.4,
            }}
          >
            页面出错了
          </div>
          <div
            style={{
              marginTop: 8,
              fontSize: 'var(--cds-font-size-prose, 14px)',
              color: 'var(--cds-text-secondary)',
              lineHeight: 1.6,
            }}
          >
            渲染时发生未处理的异常，已阻止整页白屏。可尝试刷新；若反复出现请反馈以下信息。
          </div>
          <div style={{ marginTop: 24 }}>
            <CdsButton variant="primary" onClick={() => window.location.reload()}>
              刷新页面
            </CdsButton>
          </div>
          <pre
            style={{
              margin: '24px 0 0',
              maxHeight: 200,
              overflow: 'auto',
              textAlign: 'left',
              background: 'var(--cds-tint-error)',
              color: 'var(--cds-error)',
              borderRadius: 8,
              padding: '12px 14px',
              fontSize: 12,
              fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
              lineHeight: 1.6,
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-all',
            }}
          >
            {error.message || String(error)}
          </pre>
        </div>
      </div>
    )
  }
}
