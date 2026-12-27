// 5.1 纯黑代码块与 CSS Grid 双列行号几何锁定 (CodeBlock) —— Open Claude UI (CDS 2.0)
// 外壳固定 12px 圆角、#0d0d0c 纯黑底、inset 0 0 0 1px rgba(255,255,255,0.09) 发丝边；
// 顶部 36px 工具栏 + 每一逻辑行渲染为独立 CSS Grid Row，左列 tabular-nums 行号与右列
// overflow-wrap: anywhere 代码共享同一网格行高，彻底解决长行折行错位。
import React, { useMemo } from 'react'
import { highlightLinesSafe } from '../../lib/hljs'
import { CopyButton } from './CopyButton'

export interface CodeBlockProps {
  code: string
  language?: string
  /** 顶栏标签，缺省显示 language。 */
  label?: string
  filename?: string
  showLineNumbers?: boolean
  /** 长行折行；示意图传 false，保持列宽并横向滚动。 */
  wrap?: boolean
  maxHeight?: number | string
  onPreviewMermaid?: () => void
  style?: React.CSSProperties
}

export function CodeBlock({
  code,
  language = 'plaintext',
  label,
  filename,
  showLineNumbers = true,
  wrap = true,
  maxHeight,
  onPreviewMermaid,
  style,
}: CodeBlockProps): React.JSX.Element {
  const cleanCode = useMemo(() => code.replace(/\n$/, ''), [code])
  const highlightedLines = useMemo(
    () => highlightLinesSafe(cleanCode, language),
    [cleanCode, language],
  )
  const lineCount = highlightedLines.length

  return (
    <div
      data-cds="CodeBlock"
      style={{
        borderRadius: 'var(--radius-xl, 12px)',
        background: '#0d0d0c',
        boxShadow: 'inset 0 0 0 1px rgba(255, 255, 255, 0.09)',
        overflow: 'hidden',
        color: '#f5f5f3',
        margin: '8px 0',
        ...style,
      }}
    >
      {/* 顶部 36px 工具栏 */}
      <div
        style={{
          height: 36,
          padding: '0 12px',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          background: 'rgba(255, 255, 255, 0.03)',
          borderBottom: '1px solid rgba(255, 255, 255, 0.07)',
          fontSize: 12,
          color: '#9c9a92',
          userSelect: 'none',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
          <span
            className="align-neg-125"
            style={{
              fontFamily: 'var(--font-anthropic-mono)',
              color: 'var(--cds-info)',
              fontWeight: 600,
              fontSize: 11,
            }}
          >
            {'</>'}
          </span>
          <span
            style={{
              fontFamily: 'var(--font-anthropic-mono)',
              color: '#c9c8be',
              fontWeight: 500,
            }}
          >
            {label ?? (language || 'text')}
          </span>
          {filename && (
            <span
              className="line-clamp-1"
              style={{
                fontFamily: 'var(--font-anthropic-mono)',
                color: '#f5f5f3',
                padding: '1px 6px',
                borderRadius: 4,
                background: 'rgba(255, 255, 255, 0.06)',
              }}
            >
              {filename}
            </span>
          )}
          <span className="tabular-nums" style={{ color: '#7d7b75', fontSize: 11 }}>
            {lineCount} 行
          </span>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          {onPreviewMermaid && (
            <button
              type="button"
              onClick={onPreviewMermaid}
              className="cds-btn-squish"
              style={{
                height: 24,
                padding: '0 8px',
                borderRadius: 6,
                border: 'none',
                background: 'rgba(217, 119, 87, 0.18)',
                color: '#f4ae94',
                fontSize: 12,
                cursor: 'pointer',
              }}
            >
              预览拓扑
            </button>
          )}
          <CopyButton text={cleanCode} onDark size="xs" />
        </div>
      </div>

      {/* 代码内容区：CSS Grid 双列同名行跨度锁定 */}
      <div
        data-mode="dark"
        className="cds-scroll-mask-y"
        style={{
          maxHeight: maxHeight ?? undefined,
          overflowY: maxHeight ? 'auto' : undefined,
          overflowX: 'auto',
          padding: '10px 0',
          fontFamily: 'var(--font-anthropic-mono)',
          fontSize: 'var(--cds-font-size-code, 12px)',
          lineHeight: 'var(--cds-leading-code, 1.55)',
        }}
      >
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: showLineNumbers ? '44px minmax(0, 1fr)' : 'minmax(0, 1fr)',
            width: wrap ? '100%' : 'max-content',
            minWidth: '100%',
          }}
        >
          {highlightedLines.map((lineHtml, idx) => (
            <React.Fragment key={idx}>
              {showLineNumbers && (
                <span
                  className="tabular-nums"
                  style={{
                    padding: '0 10px 0 12px',
                    textAlign: 'right',
                    color: 'rgba(156, 154, 146, 0.45)',
                    userSelect: 'none',
                    fontSize: 11,
                  }}
                >
                  {idx + 1}
                </span>
              )}
              <span
                className={wrap ? 'overflow-wrap-anywhere' : undefined}
                style={{
                  padding: showLineNumbers ? '0 16px 0 6px' : '0 16px',
                  whiteSpace: wrap ? 'pre-wrap' : 'pre',
                  color: '#e7e6e1',
                  minHeight: '1.35em',
                }}
                dangerouslySetInnerHTML={{ __html: lineHtml || ' ' }}
              />
            </React.Fragment>
          ))}
        </div>
      </div>
    </div>
  )
}
