// 日志高亮共享工具 —— 日志查询页（views/Logs.tsx）与 Pod 日志查看器（components/LogViewer.tsx）复用。
// highlight：搜索关键词按空格切分多词，逐词子串高亮（不区分大小写，<mark> 包裹，重叠/相邻命中合并）；
// parseLogLevel：从日志文本解析级别词（FATAL/PANIC 归 error，WARNING 归 warn，TRACE 归 debug）；
// levelMark：行首级别词标记（固定宽度，无级别时渲染空占位，行高/列对齐不抖动）。
// 配色全部走 --cds-* 语义令牌（mark=warning 系，级别词=error/warning/info/三级文本色），随 data-mode / data-accent 自动翻转。
import type { HighlightMatcher } from './keywordExpr'

/** 日志级别（由 message 文本解析） */
export type LogLevel = 'error' | 'warn' | 'info' | 'debug'

const LEVEL_RE = /\b(ERROR|WARN(?:ING)?|INFO|DEBUG|TRACE|FATAL|PANIC)\b/i
// 行首展示词：归一到大写四档（TRACE→DEBUG、WARNING→WARN、FATAL/PANIC→ERROR）
const LEVEL_LABEL: Record<LogLevel, string> = { error: 'ERROR', warn: 'WARN', info: 'INFO', debug: 'DEBUG' }

/** 从日志文本解析级别词；识别不到返回 null（不区分大小写，要求完整单词） */
export function parseLogLevel(message: string): LogLevel | null {
  const m = LEVEL_RE.exec(message)
  if (!m) return null
  switch (m[1].toUpperCase()) {
    case 'ERROR':
    case 'FATAL':
    case 'PANIC':
      return 'error'
    case 'WARN':
    case 'WARNING':
      return 'warn'
    case 'INFO':
      return 'info'
    default:
      return 'debug' // DEBUG / TRACE
  }
}

/**
 * 日志高亮工具 hook：mark 与级别词配色取 CDS 语义令牌（CSS 变量，不依赖 antd ConfigProvider）。
 * 返回 highlight（多关键词子串高亮，供 LogViewer 复用）、highlightExpr（多级 AND/OR 阶段分层高亮）、levelMark、errorColor。
 */
export function useLogHighlight() {
  const levelColor: Record<LogLevel, string> = {
    error: 'var(--cds-error)',
    warn: 'var(--cds-warning)',
    info: 'var(--cds-info)',
    debug: 'var(--cds-text-tertiary)',
  }

  const stagePalette: Array<{ background: string; color: string; boxShadow: string }> = [
    {
      background: 'color-mix(in srgb, var(--cds-clay) 24%, transparent)',
      color: 'var(--cds-text-primary)',
      boxShadow: 'inset 0 -1px 0 var(--cds-clay)',
    },
    {
      background: 'var(--cds-tint-warning)',
      color: 'var(--cds-text-primary)', // 彩色字压在 12% tint 上，亮色下只有 3.9-4.3:1（< AA 4.5）；颜色由底下的下划线承载
      boxShadow: 'inset 0 -1px 0 var(--cds-series-amber)',
    },
    {
      background: 'var(--cds-tint-info)',
      color: 'var(--cds-text-primary)',
      boxShadow: 'inset 0 -1px 0 var(--cds-series-cyan)',
    },
    {
      background: 'var(--cds-tint-purple)',
      color: 'var(--cds-text-primary)',
      boxShadow: 'inset 0 -1px 0 var(--cds-series-purple)',
    },
  ]

  /** message 中关键词（空格切分多词）子串高亮（不区分大小写） */
  function highlight(msg: string, kw: string): React.ReactNode {
    const words = kw.toLowerCase().split(/\s+/).filter(Boolean)
    if (words.length === 0) return msg
    // 收集全部命中区间，按起点排序后合并重叠/相邻区间，避免嵌套 <mark>
    const lower = msg.toLowerCase()
    const hits: [number, number][] = []
    for (const w of words) {
      let idx = lower.indexOf(w)
      while (idx !== -1) {
        hits.push([idx, idx + w.length])
        idx = lower.indexOf(w, idx + w.length)
      }
    }
    if (hits.length === 0) return msg
    hits.sort((a, b) => a[0] - b[0])
    const merged: [number, number][] = []
    for (const [s, e] of hits) {
      const last = merged[merged.length - 1]
      if (last && s <= last[1]) last[1] = Math.max(last[1], e)
      else merged.push([s, e])
    }
    const out: React.ReactNode[] = []
    let i = 0
    for (const [s, e] of merged) {
      if (s > i) out.push(msg.slice(i, s))
      out.push(
        <mark key={s} style={{ background: 'var(--cds-tint-warning)', color: 'var(--cds-text-primary)', boxShadow: 'inset 0 -1px 0 var(--cds-series-amber)', borderRadius: 3, padding: '0 1px' }}>
          {msg.slice(s, e)}
        </mark>,
      )
      i = e
    }
    out.push(msg.slice(i))
    return out
  }

  /** 按多级布尔语法树（AND 阶段分层设色 + 包含/短语/RE2 正则）高亮日志文本 */
  function highlightExpr(msg: string, matchers: HighlightMatcher[]): React.ReactNode {
    if (!msg || matchers.length === 0) return msg
    const hits: Array<{ start: number; end: number; stageIndex: number }> = []

    for (const matcher of matchers) {
      const re = matcher.regex
      re.lastIndex = 0
      let guard = 0
      let m: RegExpExecArray | null
      while ((m = re.exec(msg)) !== null && guard < 200) {
        guard += 1
        if (m[0].length === 0) {
          re.lastIndex += 1
          if (re.lastIndex > msg.length) break
          continue
        }
        hits.push({
          start: m.index,
          end: m.index + m[0].length,
          stageIndex: matcher.stageIndex,
        })
      }
    }

    if (hits.length === 0) return msg
    hits.sort(
      (a, b) =>
        a.start - b.start ||
        b.end - b.start - (a.end - a.start) ||
        a.stageIndex - b.stageIndex,
    )

    const merged: Array<{ start: number; end: number; stageIndex: number }> = []
    for (const h of hits) {
      const last = merged[merged.length - 1]
      if (last && h.start < last.end) {
        last.end = Math.max(last.end, h.end)
      } else if (last && h.start === last.end && h.stageIndex === last.stageIndex) {
        last.end = h.end
      } else {
        merged.push({ ...h })
      }
    }

    const out: React.ReactNode[] = []
    let cursor = 0
    for (const seg of merged) {
      if (seg.start > cursor) out.push(msg.slice(cursor, seg.start))
      const pal = stagePalette[seg.stageIndex % stagePalette.length]
      out.push(
        <mark
          key={`${seg.start}-${seg.end}`}
          style={{
            background: pal.background,
            color: pal.color,
            boxShadow: pal.boxShadow,
            borderRadius: 3,
            padding: '0 2px',
          }}
        >
          {msg.slice(seg.start, seg.end)}
        </mark>,
      )
      cursor = seg.end
    }
    if (cursor < msg.length) out.push(msg.slice(cursor))
    return out
  }

  /**
   * 行首级别词标记：固定宽度 + paddingTop 对齐时间列；无级别时渲染等宽空 span 占位，布局不抖动。
   * inline-block 高度（2 + 10.5×1.65 ≈ 19.3px）小于 12px/1.65 行高（19.8px），内嵌文本行不会撑高行盒。
   * darkOverride：深色面板（如 LogViewer）的级别词配色覆盖——info/debug 的语义色在内凹沙盒（Surface 0）深底上对比度不足。
   */
  function levelMark(level: LogLevel | null, darkOverride?: Partial<Record<LogLevel, string>>): React.ReactNode {
    return (
      <span
        style={{
          flex: 'none',
          display: 'inline-block',
          width: 40,
          paddingTop: 2,
          fontSize: 11,
          fontWeight: 600,
          lineHeight: 1.65,
          fontFamily: "'JetBrains Mono', monospace",
          color: level ? (darkOverride?.[level] ?? levelColor[level]) : undefined,
        }}
      >
        {level ? LEVEL_LABEL[level] : ''}
      </span>
    )
  }

  return { highlight, highlightExpr, levelMark, errorColor: 'var(--cds-error)' }
}
