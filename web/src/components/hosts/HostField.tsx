import { cloneElement, isValidElement, useId } from 'react'
import type { CSSProperties, ReactElement, ReactNode } from 'react'

/**
 * 主机家族表单的「标签 + 单控件」行：标签是 12px 次要色文字，用 useId 给唯一子控件注入 aria-labelledby。
 * 子控件是原生元素或自带 aria-label / aria-labelledby 时不注入。不用 <label> 包裹（行内有按钮，label 会转发点击）。
 * 迁移前是 antd Typography.Text + 同级输入框，没有可访问名称。
 */
export function HostField({
  label,
  extra,
  gap = 4,
  style,
  children,
}: {
  label: ReactNode
  /** 标签行右侧的附加内容（如「从本地上传私钥文件」按钮） */
  extra?: ReactNode
  gap?: number
  style?: CSSProperties
  children: ReactNode
}) {
  const labelId = useId()
  const child =
    isValidElement(children) && typeof children.type !== 'string' ? (children as ReactElement<Record<string, unknown>>) : null
  const labelled =
    child && !child.props['aria-label'] && !child.props['aria-labelledby']
      ? cloneElement(child, { 'aria-labelledby': labelId })
      : children
  const text = (
    <span id={labelId} style={{ fontSize: 12, color: 'var(--cds-text-secondary)', display: 'block' }}>
      {label}
    </span>
  )
  return (
    <div style={style}>
      {extra ? (
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: gap }}>
          {text}
          {extra}
        </div>
      ) : (
        <div style={{ marginBottom: gap }}>{text}</div>
      )}
      {labelled}
    </div>
  )
}
