// Pod 日志查看器 —— 跟随开：GET /ws/log 文本帧流式渲染（一帧可含多行、行可跨帧；
// 完整行去掉 ANSI 颜色码后再展示，半行里被帧切开的 ESC 序列先保留；
// 错误帧 __KUBEA_LOG_ERROR__:<msg> 红色横幅展示；正常结束服务端以 1000 关闭）。
// 跟随关 / previous 开：GET /api/k8s/pod/log 一次性拉取（带当前 tail/previous 参数）。
// 行数上限 5000（超出从头部丢弃并提示一次）；「暂停」仅冻结 UI，数据进 ref 缓冲，恢复时补齐。
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { Search } from 'lucide-react'
import { getPodLog } from '../api/k8s'
import { withAuthTicket } from '../api/auth'
import { parseLogLevel, useLogHighlight } from '../lib/logHighlight'
import { consumeLogChunk, flushLogPartial, stripAnsi } from '../lib/stripAnsi'
import type { LogLevel } from '../lib/logHighlight'
import { Spinner, StatusDot } from './ui'
import { MorphSurface } from './motion/MorphSurface'
import { CdsButton } from './cds/CdsButton'
import { Alert } from './ui/alert'
import { Input } from './ui/input'
import { Select } from './ui/select'
import { useClaudeScrollPinning } from '../hooks/useClaudeScrollPinning'
import { useRateLimitBackoff } from '../hooks/useRateLimitBackoff'
import { playSfx } from '../lib/audio'

const ERROR_PREFIX = '__KUBEA_LOG_ERROR__:'
const MAX_LINES = 5000 // 渲染上限（超出丢弃最旧）
const TAIL_OPTIONS = [100, 500, 1000, 5000]
// 无 stream 字段可用，按错误关键字标红（配色对齐 Logs.tsx 的 stderr 行）
const ERR_RE = /(error|exception|fatal|panic|stderr)/i
// 沙盒面板的级别词配色：采用 CDS 语义色保证明暗双模对比度
const LEVEL_COLOR: Partial<Record<LogLevel, string>> = {
  warn: 'var(--cds-warning)',
  info: 'var(--cds-info)',
  debug: 'var(--cds-text-muted)',
}

type StreamStatus = 'connecting' | 'streaming' | 'ended' | 'error'

/** 行集合封顶：超出 MAX_LINES 从头部丢弃 */
function capLines(arr: string[]): { out: string[]; dropped: boolean } {
  if (arr.length <= MAX_LINES) return { out: arr, dropped: false }
  return { out: arr.slice(arr.length - MAX_LINES), dropped: true }
}

export function LogViewer({
  cluster,
  namespace,
  podName,
  container,
  defaultPrevious,
  triggerKey,
  fillHeight = false,
}: {
  cluster: string
  namespace: string
  podName: string
  container: string
  defaultPrevious?: boolean
  triggerKey?: number
  fillHeight?: boolean
}) {
  // 关键词高亮 / 级别词标记 / 错误红（CDS 令牌），与 Logs.tsx 共享实现
  const { highlight, levelMark, errorColor } = useLogHighlight()
  // ===== 控制条 =====
  const tailLabelId = useId()
  const [follow, setFollow] = useState(true)
  const [tail, setTail] = useState(500)
  const [previous, setPrevious] = useState(Boolean(defaultPrevious))
  const [kwInput, setKwInput] = useState('')
  const [kw, setKw] = useState('') // 防抖后的生效关键词
  const [paused, setPaused] = useState(false)
  const targetKey = [cluster, namespace, podName, container].join('|')
  const [prevTargetKey, setPrevTargetKey] = useState(targetKey)
  const [prevTriggerKey, setPrevTriggerKey] = useState(triggerKey)
  if (triggerKey !== prevTriggerKey || prevTargetKey !== targetKey) {
    const triggerChanged = triggerKey !== prevTriggerKey
    if (triggerChanged) setPrevTriggerKey(triggerKey)
    if (prevTargetKey !== targetKey) setPrevTargetKey(targetKey)
    if (triggerChanged && defaultPrevious !== undefined) {
      setPrevious(Boolean(defaultPrevious))
    } else if (!triggerChanged) {
      setPrevious(false)
    }
    setKwInput('')
    setKw('')
    setPaused(false)
  }
  // previous 开启时强制非跟随（后端语义：previous=true 时 follow 强制 false）
  const effectiveFollow = follow && !previous

  // ===== 流状态 =====
  const [status, setStatus] = useState<StreamStatus>('connecting')
  const [errMsg, setErrMsg] = useState<string | null>(null)
  const [lines, setLines] = useState<string[]>([])
  const [truncated, setTruncated] = useState(false)
  const [buffered, setBuffered] = useState(0) // 暂停期间缓存行数（仅展示用）
  // 手动重连信号：+1 触发重建连接/重新拉取
  const [nonce, setNonce] = useState(0)

  const {
    isPinned,
    unreadCount,
    scrollToBottom,
    onItemAppended,
    containerProps,
  } = useClaudeScrollPinning<HTMLDivElement>({ threshold: 40, cooldownMs: 150 })

  const bumpNonce = useCallback(() => setNonce((n) => n + 1), [])
  const { retryingInSec, retryAttempt, scheduleErrorBackoff, resetBackoff } =
    useRateLimitBackoff(bumpNonce)

  // 数据层镜像（setLines 的同时维护，供追加/下载 imperative 访问；渲染只读 lines state）
  const linesRef = useRef<string[]>([])
  const bufferRef = useRef<string[]>([]) // 暂停期间到达的行
  const partialRef = useRef('') // 跨帧未换行收尾的半行
  const truncatedRef = useRef(false)
  const pausedRef = useRef(false)
  // 已 setLines 但尚未提交渲染的新增行数：贴底滚动须等提交后按新 scrollHeight 计算
  const pendingAppendRef = useRef(0)
  // 视口贴底由 useClaudeScrollPinning 150ms 冷却图钉接管
  // 追加新行：暂停时进 ref 缓冲（恢复时一次性补齐），否则并入渲染集合并封顶
  const appendRaw = useCallback((fresh: string[]) => {
    if (fresh.length === 0) return
    if (pausedRef.current) {
      const buf = bufferRef.current
      buf.push(...fresh)
      if (buf.length > MAX_LINES) buf.splice(0, buf.length - MAX_LINES)
      setBuffered(buf.length)
      return
    }
    const { out, dropped } = capLines(linesRef.current.concat(fresh))
    linesRef.current = out
    if (dropped && !truncatedRef.current) {
      truncatedRef.current = true
      setTruncated(true)
    }
    pendingAppendRef.current += fresh.length
    setLines(out)
  }, [])

  // 连接参数变化 → 渲染期同步重置展示状态（对齐本项目 compare-then-set 模式）；
  // ref 复位与建连/拉取在下方 effect 中完成
  const connKey = [cluster, namespace, podName, container, tail, previous, effectiveFollow, nonce].join('|')
  const [appliedKey, setAppliedKey] = useState(connKey)
  if (appliedKey !== connKey) {
    setAppliedKey(connKey)
    setLines([])
    setStatus('connecting')
    setErrMsg(null)
    setTruncated(false)
    setBuffered(0)
    setPaused(false)
  }

  // 连接生命周期：跟随 → WS 流式；非跟随/previous → 一次性拉取。卸载/参数变化先摘回调再关闭。
  useEffect(() => {
    pausedRef.current = false
    if (!podName || !container) return
    linesRef.current = []
    bufferRef.current = []
    partialRef.current = ''
    truncatedRef.current = false
    pendingAppendRef.current = 0
    if (!effectiveFollow) {
      let alive = true
      getPodLog(podName, container, namespace, cluster, { previous, tailLines: tail })
        .then((text) => {
          if (!alive) return
          const rows = text ? text.replace(/\n+$/, '').split('\n').map(stripAnsi) : []
          const { out, dropped } = capLines(rows)
          linesRef.current = out
          if (dropped && !truncatedRef.current) {
            truncatedRef.current = true
            setTruncated(true)
          }
          setLines(out)
          setStatus('ended')
        })
        .catch((e) => {
          if (!alive) return
          setErrMsg((e as Error).message)
          setStatus('error')
        })
      return () => {
        alive = false
      }
    }

    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const q = new URLSearchParams({
      cluster,
      namespace,
      pod_name: podName,
      container_name: container,
      tail_lines: String(tail),
      previous: 'false', // effectiveFollow 为真时 previous 必为 false
      follow: 'true',
    })
    let disposed = false
    let ws: WebSocket | null = null
    let gotErrorFrame = false

    void (async () => {
      const rawUrl = `${proto}//${location.host}/ws/log?${q.toString()}`
      let wsUrl: string
      try {
        wsUrl = await withAuthTicket(rawUrl)
      } catch (err) {
        if (disposed) return
        setErrMsg((err as Error).message || '日志流鉴权失败')
        setStatus('error')
        return
      }
      if (disposed) return
      ws = new WebSocket(wsUrl)

      ws.onopen = () => {
        resetBackoff()
        setStatus('streaming')
      }
      ws.onmessage = (e) => {
        if (typeof e.data !== 'string') return
        if (e.data.startsWith(ERROR_PREFIX)) {
          // 协议错误帧：红幅展示 msg，服务端随后关闭连接
          gotErrorFrame = true
          setErrMsg(e.data.slice(ERROR_PREFIX.length))
          setStatus('error')
          return
        }
        const consumed = consumeLogChunk(partialRef.current, e.data)
        partialRef.current = consumed.partial
        appendRaw(consumed.lines)
      }
      ws.onclose = (e) => {
        // 流结束：把未换行的尾巴补成最后一行
        if (partialRef.current) {
          const rest = flushLogPartial(partialRef.current)
          partialRef.current = ''
          appendRaw(rest)
        }
        if (gotErrorFrame) return // 错误帧已置 error 态，保留横幅
        if (e.wasClean || e.code === 1000) {
          setStatus('ended')
        } else {
          const closeErr = `日志流连接异常关闭（code ${e.code}）`
          setErrMsg(closeErr)
          setStatus('error')
          playSfx('disconnected')
          scheduleErrorBackoff(closeErr, { transient: true })
        }
      }
      ws.onerror = () => {
        /* 错误统一由随后的 onclose 处理（CloseEvent 携带 code） */
      }
    })()

    return () => {
      disposed = true
      if (!ws) return
      ws.onopen = null
      ws.onmessage = null
      ws.onclose = null
      ws.onerror = null
      try {
        ws.close()
      } catch {
        /* noop */
      }
    }
  }, [cluster, namespace, podName, container, tail, previous, effectiveFollow, nonce, appendRaw, resetBackoff, scheduleErrorBackoff])

  // 退避计数只随连接目标变化复位（不随 nonce：自动重试也走 nonce，复位会让重试上限永远达不到）；
  // 手动重连在按钮处单独复位
  useEffect(() => {
    resetBackoff()
  }, [cluster, namespace, podName, container, tail, previous, effectiveFollow, resetBackoff])

  // 关键词防抖（300ms）
  useEffect(() => {
    const t = window.setTimeout(() => setKw(kwInput.trim()), 300)
    return () => window.clearTimeout(t)
  }, [kwInput])

  // 新行提交渲染后再通知图钉（此时 scrollHeight 已含新行）；依赖 lines 引用而非长度——
  // 达到 MAX_LINES 上限后长度恒定，按长度触发会漏掉后续批次。非跟随一次性加载同样在此贴底
  useEffect(() => {
    const appended = pendingAppendRef.current
    pendingAppendRef.current = 0
    if (appended > 0) {
      onItemAppended(appended)
    } else if (isPinned && lines.length > 0) {
      onItemAppended(0)
    }
  }, [lines, isPinned, onItemAppended])
  function togglePause() {
    if (paused) {
      // 恢复：先把缓冲清空计数再一次性并入渲染集合
      pausedRef.current = false
      setPaused(false)
      const buf = bufferRef.current
      bufferRef.current = []
      setBuffered(0)
      appendRaw(buf)
    } else {
      pausedRef.current = true
      setPaused(true)
    }
  }

  function download() {
    const all = linesRef.current.concat(bufferRef.current)
    if (all.length === 0) return
    const blob = new Blob([all.join('\n')], { type: 'text/plain;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${podName}_${container}${previous ? '_previous' : ''}.log`
    a.click()
    URL.revokeObjectURL(url)
  }

  const view = useMemo(() => {
    if (!kw) return lines
    const k = kw.toLowerCase()
    return lines.filter((l) => l.toLowerCase().includes(k))
  }, [lines, kw])

  return (
    <div style={fillHeight ? { display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, overflow: 'hidden' } : undefined}>
      {/* 控制条（样式对齐 Logs.tsx 筛选区） */}
      <div className="cds-toolbar-container" style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap', flexShrink: 0 }}>
        {/* 开关态：开 = primary；关 = 默认。图标槽放脉动点（有宽高的装饰块放 icon 槽，不放 children） */}
        <CdsButton
          variant={effectiveFollow ? 'tinted' : 'secondary'}
          disabled={previous}
          aria-pressed={effectiveFollow}
          title={previous ? '崩溃前日志（previous）模式下不可用：后端强制 follow=false' : '开 = WebSocket 流式跟随；关 = 一次性拉取'}
          icon={effectiveFollow ? <StatusDot kind="running" color="var(--cds-interact)" /> : undefined}
          onClick={() => setFollow((f) => !f)}
        >
          跟随
        </CdsButton>
        <CdsButton
          aria-pressed={previous}
          style={previous ? { color: 'var(--cds-warning)' } : undefined}
          title="查看容器上一次退出（崩溃）前的日志；开启后强制关闭跟随"
          icon={previous ? <StatusDot kind="warning" /> : undefined}
          onClick={() => setPrevious((p) => !p)}
        >
          崩溃前日志 (previous)
        </CdsButton>
        <span id={tailLabelId} className="flex-none text-footnote font-medium text-[var(--cds-text-tertiary)]">tail 行数</span>
        <div className="w-[100px]">
          <Select
            aria-labelledby={tailLabelId}
            value={String(tail)}
            onValueChange={(v) => v != null && setTail(Number(v))}
            options={TAIL_OPTIONS.map((n) => ({ value: String(n), label: String(n) }))}
          />
        </div>
        <Input
          className="w-[200px]"
          allowClear
          aria-label="关键词过滤"
          prefix={<Search size={14} style={{ color: 'var(--cds-text-muted)' }} />}
          value={kwInput}
          onChange={(e) => setKwInput(e.target.value)}
          onClear={() => setKwInput('')}
          placeholder="关键词过滤…"
        />
        <div style={{ flex: 1 }} />
        <CdsButton
          style={paused ? { color: 'var(--cds-warning)' } : undefined}
          disabled={status !== 'streaming'}
          title={status !== 'streaming' ? '仅流式跟随时可暂停' : paused ? '恢复追加并补齐暂停期间的日志' : '暂停 UI 追加（数据继续接收）'}
          onClick={togglePause}
        >
          {paused ? '继续' : '暂停'}
        </CdsButton>
        <CdsButton onClick={download} disabled={lines.length === 0 && buffered === 0}>
          下载
        </CdsButton>
        {(status === 'ended' || status === 'error') && (
          <CdsButton
            variant="primary"
            onClick={() => {
              resetBackoff()
              setNonce((n) => n + 1)
            }}
          >
            {effectiveFollow ? '重新连接' : '重新加载'}
          </CdsButton>
        )}
      </div>

      {/* 状态行 */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 10, margin: '10px 0', fontSize: 12, fontWeight: 500, color: 'var(--cds-text-tertiary)', flexWrap: 'wrap', flexShrink: 0 }}>
        {status === 'connecting' && (
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 7 }}>
            <Spinner size={12} />
            {effectiveFollow ? '连接日志流中…' : '加载日志中…'}
          </span>
        )}
        {status === 'streaming' && (
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, color: 'var(--cds-success)' }}>
            <StatusDot kind="running" color="var(--cds-success)" />
            流式跟随中
          </span>
        )}
        {status === 'ended' && <span>{effectiveFollow ? '日志流已结束' : '静态日志（非跟随模式）'}</span>}
        {status === 'error' && (
          <span style={{ color: 'var(--cds-error)' }}>
            连接失败{retryingInSec > 0 ? `（第 ${retryAttempt} 次退避，${retryingInSec}s 后重连）` : ''}
          </span>
        )}
        <span style={{ marginLeft: 'auto' }}>
          共 {lines.length} 行
          {truncated && ` · 已达 ${MAX_LINES} 行上限，旧日志已从头部丢弃`}
          {paused && buffered > 0 && ` · 暂停中，已缓存 ${buffered} 行`}
        </span>
      </div>

      {/* 协议错误帧 / 连接异常横幅 */}
      {errMsg && (
        <Alert tone="error" showIcon className="mb-2.5 shrink-0">
          {errMsg}
        </Alert>
      )}

      {/* 日志区（CDS 沙盒面板 + Scroll-Driven 28px 渐隐遮罩 + MorphSurface 全屏专注） */}
      <MorphSurface
        title={`${podName}${container ? ` / ${container}` : ''} · 实时日志`}
        className={fillHeight ? 'flex flex-1 min-h-0 flex-col' : undefined}
        expandedClassName="p-3"
      >
      <div style={fillHeight ? { position: 'relative', flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' } : { position: 'relative' }}>
        <div
          {...containerProps}
          className="cds-sandbox cds-scroll-mask-y"
          style={
            fillHeight
              ? { flex: 1, minHeight: 0, overflowY: 'auto', padding: '10px 0' }
              : { height: 'calc(100vh - 360px)', minHeight: 360, overflowY: 'auto', padding: '10px 0' }
          }
        >
          {view.length === 0 ? (
            <div style={{ padding: '28px 14px', textAlign: 'center', color: 'var(--cds-text-tertiary)', fontSize: 12, fontWeight: 500 }}>
              {lines.length > 0 && kw ? '无匹配行' : status === 'connecting' ? '等待日志…' : '（无日志输出）'}
            </div>
          ) : (
            view.map((line, i) => {
              const isErr = ERR_RE.test(line)
              return (
                <div
                  key={i}
                  style={{
                    padding: '1px 14px',
                    borderLeft: `3px solid ${isErr ? errorColor : 'transparent'}`,
                    fontSize: 12,
                    fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
                    lineHeight: 1.65,
                    color: isErr ? errorColor : 'var(--cds-text-secondary)',
                    whiteSpace: 'pre-wrap',
                    wordBreak: 'break-all',
                  }}
                >
                  {levelMark(parseLogLevel(line), LEVEL_COLOR)}
                  {highlight(line, kw)}
                </div>
              )
            })
          )}
        </div>
        {!isPinned && (
          <button
            type="button"
            onClick={() => scrollToBottom(true)}
            className="cds-btn-squish"
            style={{
              position: 'absolute',
              right: 16,
              bottom: 14,
              height: 28,
              padding: '0 12px',
              borderRadius: 999,
              border: 'none',
              background: 'var(--cds-cta-bg)',
              color: 'var(--cds-cta-text)',
              fontSize: 12,
              fontWeight: 580,
              cursor: 'pointer',
              boxShadow: 'var(--cds-shadow-md)',
            }}
          >
            回到最新 ↓{unreadCount > 0 ? `（新增 ${unreadCount} 行）` : ''}
          </button>
        )}
      </div>
      </MorphSurface>
    </div>
  )
}
