// 自适应首尾保留（中间省略）等宽标识符组件 —— Open Claude UI (CDS 2.0)
// - 宽屏空间充裕时无缝完整显示全名；
// - 窄屏或分栏受限时自动在 head 段末尾省略并始终露出末尾区分段（如 `-bdcg5`）；
// - 支持内置行内悬停显现复制按钮（零布局抖动）与全名 Tooltip。
import React from 'react'
import { splitMiddleIdentifier } from '../../lib/nameDisplay'
import { SimpleTooltip } from '../ui/tooltip'
import { CopyButton } from './CopyButton'

export interface MiddleEllipsisMonoProps {
  text?: string | null
  /** 是否附带悬停显现的行内复制按钮 */
  copyable?: boolean
  /** 复制内容覆盖（默认复制 text） */
  copyText?: string
  copySize?: 'xxs' | 'xs'
  copyTitle?: string
  /** 是否包裹 Tooltip 显示完整文本（默认 true） */
  tooltip?: boolean
  /** 点击文本本身时的回调（如打开抽屉或跳转详情） */
  onClick?: (e: React.MouseEvent<HTMLSpanElement>) => void
  /** 紧跟在名称之后、复制按钮之前的附加节点（如状态小标签） */
  suffix?: React.ReactNode
  minSplitLen?: number
  style?: React.CSSProperties
  wrapperStyle?: React.CSSProperties
  className?: string
}

export function MiddleEllipsisMono({
  text,
  copyable = false,
  copyText,
  copySize = 'xxs',
  copyTitle,
  tooltip = true,
  onClick,
  suffix,
  minSplitLen = 16,
  style,
  wrapperStyle,
  className,
}: MiddleEllipsisMonoProps): React.JSX.Element {
  const val = text ?? ''
  if (!val || val === '—') {
    return (
      <span className="tabular-nums" style={{ fontFamily: 'var(--font-anthropic-mono)', ...style }}>
        —
      </span>
    )
  }

  const { head, tail } = splitMiddleIdentifier(val, minSplitLen)
  const effectiveCopy = copyText ?? val
  const showCopy = copyable && Boolean(effectiveCopy)

  const nameSpan = (
    <span
      onClick={onClick}
      className={`cds-middle-ellipsis tabular-nums ${className ?? ''}`.trim()}
      style={{
        cursor: onClick ? 'pointer' : undefined,
        ...style,
      }}
    >
      <span className="cds-middle-ellipsis__head">{head}</span>
      {tail && <span className="cds-middle-ellipsis__tail">{tail}</span>}
    </span>
  )

  // 超长无空格标识符（K8s 名）在 max-w 浮层内要能折行（antd Tooltip 自带 word-wrap: break-word）
  const content = tooltip ? <SimpleTooltip title={<span className="break-all">{val}</span>}>{nameSpan}</SimpleTooltip> : nameSpan

  if (!showCopy && !suffix) {
    return content
  }

  return (
    <span className={showCopy ? 'cds-copy-trigger' : undefined} style={wrapperStyle}>
      {content}
      {suffix}
      {showCopy && (
        <CopyButton
          text={effectiveCopy}
          size={copySize}
          iconOnly
          revealOnHover
          title={copyTitle}
        />
      )}
    </span>
  )
}
