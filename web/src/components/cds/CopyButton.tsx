// 5.1 2.5s 复制状态衰减芯片 (CopyButton) —— Open Claude UI (CDS 2.0)
// 点击写入剪贴板，切换为翡翠绿 ✓ 已复制 状态并施加 saved-check-decay (2.5s) 衰减动画，
// 2500ms 后自动复位；供代码块、K8s 资源名称、Pod IP、镜像地址、标签键值全站复用。
import React, { useCallback, useEffect, useRef, useState } from 'react'
import { copyTextToClipboard } from '../../lib/clipboard'
import { AnimatedCopy } from '../icons/animated'

export interface CopyButtonProps {
  text: string
  label?: string
  copiedLabel?: string
  size?: 'xxs' | 'xs' | 'sm'
  iconOnly?: boolean
  onDark?: boolean
  /** 行内悬停显现模式：默认隐藏（保留布局盒宽零抖动），在父级 .cds-copy-trigger 悬停/聚焦或已复制衰减期内平滑浮现 */
  revealOnHover?: boolean
  style?: React.CSSProperties
  className?: string
  title?: string
}

export function CopyButton({
  text,
  label = '复制',
  copiedLabel = '已复制',
  size = 'xs',
  iconOnly = false,
  onDark = false,
  revealOnHover = false,
  style,
  className,
  title = '复制到剪贴板',
}: CopyButtonProps): React.JSX.Element {
  const [copied, setCopied] = useState(false)
  const timerRef = useRef<number | null>(null)

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
      }
    }
  }, [])

  const handleCopy = useCallback(
    (e: React.MouseEvent<HTMLButtonElement>) => {
      e.stopPropagation()
      if (!text) return
      const done = () => {
        setCopied(true)
        if (timerRef.current !== null) {
          window.clearTimeout(timerRef.current)
        }
        timerRef.current = window.setTimeout(() => {
          setCopied(false)
          timerRef.current = null
        }, 2500)
      }
      void copyTextToClipboard(text).then((ok) => {
        if (ok) done()
      })
    },
    [text],
  )

  const height = size === 'xxs' ? 20 : size === 'xs' ? 24 : 28
  const fontSize = size === 'xxs' ? 11 : 12
  const padX = iconOnly ? (size === 'xxs' ? 4 : 6) : size === 'xxs' ? 6 : 8

  const fgColor = copied
    ? onDark
      ? '#3fb950'
      : 'var(--cds-success)'
    : onDark
      ? 'rgba(245, 245, 243, 0.78)'
      : 'var(--cds-text-secondary)'

  const bgColor = copied
    ? onDark
      ? 'rgba(63, 185, 80, 0.16)'
      : 'var(--cds-tint-success)'
    : onDark
      ? 'rgba(255, 255, 255, 0.07)'
      : 'transparent'

  const mergedClassName = [
    'cds-btn-squish',
    onDark ? '' : 'cds-hover-ghost',
    revealOnHover ? 'cds-copy-on-hover' : '',
    className ?? '',
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <button
      type="button"
      onClick={handleCopy}
      data-copied={copied ? 'true' : undefined}
      title={copied ? copiedLabel : title}
      aria-label={copied ? copiedLabel : title}
      className={mergedClassName}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        gap: 4,
        height,
        padding: `0 ${padX}px`,
        borderRadius: 'var(--radius-md, 6px)',
        border: 'none',
        background: bgColor,
        color: fgColor,
        fontSize,
        fontFamily: 'var(--font-anthropic-sans)',
        fontWeight: 'var(--cds-wght-medium, 500)',
        cursor: 'pointer',
        lineHeight: 1,
        flexShrink: 0,
        userSelect: 'none',
        ...style,
      }}
    >
      <span
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 4,
        }}
      >
        <span
          aria-hidden="true"
          style={{
            position: 'relative',
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            width: 12,
            height: 12,
            flexShrink: 0,
          }}
        >
          <span
            className={[
              'absolute inset-0 inline-flex items-center justify-center transition-[opacity,transform,filter] duration-[160ms] ease-[var(--cds-ease-swift)] motion-reduce:transition-none',
              copied ? 'scale-75 opacity-0 blur-[2px]' : 'scale-100 opacity-100 blur-0',
            ].join(' ')}
          >
            <AnimatedCopy size={12} strokeWidth={1.7} />
          </span>
          <span
            className={[
              'absolute inset-0 inline-flex items-center justify-center',
              copied
                ? 'scale-100 opacity-100 blur-0 transition-[opacity,transform,filter] duration-[160ms] ease-[var(--cds-ease-swift)] motion-reduce:transition-none'
                : 'scale-75 opacity-0 blur-[2px] transition-none',
            ].join(' ')}
          >
            <span
              className="inline-flex items-center justify-center motion-reduce:animate-none"
              style={{
                animation: copied ? 'saved-check-decay 2.5s var(--cds-ease-swift) forwards' : undefined,
              }}
            >
              <svg
                width={12}
                height={12}
                viewBox="0 0 16 16"
                fill="none"
                className="align-neg-125"
                aria-hidden="true"
              >
                <path
                  d="M3.5 8.5L6.5 11.5L12.5 4.5"
                  stroke="currentColor"
                  strokeWidth="1.8"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              </svg>
            </span>
          </span>
        </span>
        {!iconOnly && (
          <span
            key={copied ? 'copied-label' : 'copy-label'}
            className="motion-reduce:animate-none"
            style={{
              animation: copied ? 'saved-check-decay 2.5s var(--cds-ease-swift) forwards' : undefined,
            }}
          >
            {copied ? copiedLabel : label}
          </span>
        )}
      </span>
    </button>
  )
}
